package plugin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	v1 "github.com/rancher/rancher/pkg/apis/catalog.cattle.io/v1"
	plugincontroller "github.com/rancher/rancher/pkg/generated/controllers/catalog.cattle.io/v1"
	"github.com/rancher/rancher/pkg/namespace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/labels"
)

func TestOnPluginChangeCacheEndpoints(t *testing.T) {
	const (
		version        = "2.1.8"
		bundle         = "plugin/main.js"
		catalogContent = "console.log('offline catalog');"
		archiveBundle  = version + "/" + bundle
	)

	oldRoot := FSCacheRootDir
	oldEntries, oldAnonymousEntries := Index.Entries, AnonymousIndex.Entries
	t.Cleanup(func() {
		FSCacheRootDir = oldRoot
		Index.Entries, AnonymousIndex.Entries = oldEntries, oldAnonymousEntries
	})

	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/plugin/neuvector-ui-ext-2.1.8/" + PackageJSONFilename:
			fmt.Fprintf(w, `{"version":%q}`, version)
		case "/plugin/neuvector-ui-ext-2.1.8/" + FilesTxtFilename:
			fmt.Fprintln(w, bundle)
		case "/plugin/neuvector-ui-ext-2.1.8/" + bundle:
			fmt.Fprint(w, catalogContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer catalog.Close()
	endpoint := catalog.URL + "/plugin/neuvector-ui-ext-2.1.8"

	archive := createTarGz(t, []string{archiveBundle})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/available.tgz" {
			w.Write(archive)
			return
		}
		http.Error(w, "archive unavailable", http.StatusServiceUnavailable)
	}))
	defer upstream.Close()
	compressedEndpoint := upstream.URL + "/available.tgz"
	unavailableArchive := upstream.URL + "/unavailable.tgz"

	tests := []struct {
		name               string
		endpoint           string
		compressedEndpoint string
		wantContent        string
	}{
		{"offline_catalog_fallback", endpoint, unavailableArchive, catalogContent},
		{"endpoint_only", endpoint, "", catalogContent},
		{"compressed_only", "", compressedEndpoint, archiveBundle},
		{"compressed_preferred", endpoint, compressedEndpoint, archiveBundle},
		{"both_unavailable", catalog.URL + "/missing", unavailableArchive, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			FSCacheRootDir = t.TempDir()
			var plugin v1.UIPlugin
			require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{
				"metadata":{"name":"neuvector-ui-ext","namespace":%q,"generation":3},
				"spec":{"plugin":{"name":"neuvector-ui-ext","version":%q,"endpoint":%q,"compressedEndpoint":%q}}
			}`, namespace.UIPluginNamespace, version, tt.endpoint, tt.compressedEndpoint)), &plugin))
			controller := &cacheTestController{}
			h := &handler{
				systemNamespace: namespace.UIPluginNamespace,
				plugin:          controller,
				pluginCache:     cacheTestLister{plugin: plugin.DeepCopy()},
			}
			_, err := h.OnPluginChange(plugin.Namespace+"/"+plugin.Name, &plugin)
			require.NoError(t, err)
			require.NotNil(t, controller.updated)
			assert.Equal(t, plugin.Spec, controller.updated.Spec)
			assert.Equal(t, plugin.Generation, controller.updated.Status.ObservedGeneration)
			entry := Index.Entries[plugin.Name]
			require.NotNil(t, entry)

			bundlePath := filepath.Join(FSCacheRootDir, plugin.Name, version, bundle)
			if tt.wantContent == "" {
				assert.Equal(t, Pending, controller.updated.Status.CacheState)
				assert.False(t, controller.updated.Status.Ready)
				assert.Equal(t, "Failed to cache plugin", controller.updated.Status.Error)
				assert.Equal(t, 1, controller.updated.Status.RetryNumber)
				assert.True(t, controller.retryScheduled)
				assert.Equal(t, Pending, entry.CacheState)
				assert.NoFileExists(t, bundlePath)
				return
			}

			assert.Equal(t, Cached, controller.updated.Status.CacheState)
			assert.True(t, controller.updated.Status.Ready)
			assert.Empty(t, controller.updated.Status.Error)
			assert.Zero(t, controller.updated.Status.RetryNumber)
			assert.False(t, controller.retryScheduled)
			assert.Equal(t, Cached, entry.CacheState)
			assert.True(t, entry.Ready)
			content, err := os.ReadFile(bundlePath)
			require.NoError(t, err)
			assert.Equal(t, tt.wantContent, string(content))
		})
	}
}

type cacheTestController struct {
	plugincontroller.UIPluginController
	updated        *v1.UIPlugin
	retryScheduled bool
}

func (c *cacheTestController) UpdateStatus(plugin *v1.UIPlugin) (*v1.UIPlugin, error) {
	c.updated = plugin.DeepCopy()
	return c.updated, nil
}

func (c *cacheTestController) EnqueueAfter(string, string, time.Duration) {
	c.retryScheduled = true
}

type cacheTestLister struct {
	plugincontroller.UIPluginCache
	plugin *v1.UIPlugin
}

func (c cacheTestLister) List(string, labels.Selector) ([]*v1.UIPlugin, error) {
	return []*v1.UIPlugin{c.plugin}, nil
}
