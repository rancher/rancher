package plugin

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	v1 "github.com/rancher/rancher/pkg/apis/catalog.cattle.io/v1"
	plugincontroller "github.com/rancher/rancher/pkg/generated/controllers/catalog.cattle.io/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

type downloadPluginController struct {
	plugincontroller.UIPluginController
	stored *v1.UIPlugin
}

func (c *downloadPluginController) UpdateStatus(p *v1.UIPlugin) (*v1.UIPlugin, error) {
	c.stored = p.DeepCopy()
	return c.stored, nil
}

func (*downloadPluginController) EnqueueAfter(string, string, time.Duration) {}

type downloadPluginCache struct {
	plugincontroller.UIPluginCache
	controller *downloadPluginController
}

func (c downloadPluginCache) List(string, labels.Selector) ([]*v1.UIPlugin, error) {
	return []*v1.UIPlugin{c.controller.stored}, nil
}

func TestOnPluginChangeDownload(t *testing.T) {
	originalRoot := FSCacheRootDir
	originalNow := timeNow
	t.Cleanup(func() {
		FSCacheRootDir = originalRoot
		timeNow = originalNow
	})

	t.Run("reports HTTP failures from both endpoints", func(t *testing.T) {
		FSCacheRootDir = t.TempDir()
		server := httptest.NewServer(http.NotFoundHandler())
		defer server.Close()

		client := &downloadPluginController{stored: &v1.UIPlugin{
			ObjectMeta: metav1.ObjectMeta{Name: "test-plugin", Namespace: "test", Generation: 1},
			Spec: v1.UIPluginSpec{Plugin: v1.UIPluginEntry{
				Name: "test-plugin", Version: "1.0.0",
				CompressedEndpoint: server.URL + "/bundle.tar.gz",
				Endpoint:           server.URL + "/assets",
			}},
		}}
		h := handler{systemNamespace: "test", plugin: client, pluginCache: downloadPluginCache{controller: client}}
		_, err := h.OnPluginChange("test/test-plugin", client.stored.DeepCopy())
		require.NoError(t, err)
		status := client.stored.Status
		assert.Contains(t, status.Error, server.URL+"/bundle.tar.gz")
		assert.Contains(t, status.Error, server.URL+"/assets/plugin/package.json")
		assert.Contains(t, status.Error, "404")
		assert.Equal(t, Pending, status.CacheState)
		assert.False(t, status.Ready)
		assert.Equal(t, 1, status.RetryNumber)
	})

	t.Run("resumes an interrupted compressed download", func(t *testing.T) {
		FSCacheRootDir = t.TempDir()
		now := time.Now()
		timeNow = func() time.Time { return now }
		archive := createTarGz(t, []string{"1.0.0/plugin.js"})
		offset := len(archive) / 2
		const etag = `"plugin-v1"`
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", etag)
			if r.Header.Get("Range") == "" {
				w.Header().Set("Content-Length", strconv.Itoa(len(archive)))
				_, _ = w.Write(archive[:offset])
				return
			}
			assert.Equal(t, fmt.Sprintf("bytes=%d-", offset), r.Header.Get("Range"))
			assert.Equal(t, etag, r.Header.Get("If-Range"))
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, len(archive)-1, len(archive)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(archive[offset:])
		}))
		defer server.Close()

		client := &downloadPluginController{stored: &v1.UIPlugin{
			ObjectMeta: metav1.ObjectMeta{Name: "test-plugin", Namespace: "test", Generation: 1},
			Spec: v1.UIPluginSpec{Plugin: v1.UIPluginEntry{
				Name: "test-plugin", Version: "1.0.0", CompressedEndpoint: server.URL + "/bundle.tar.gz",
			}},
		}}
		h := handler{systemNamespace: "test", plugin: client, pluginCache: downloadPluginCache{controller: client}}
		_, err := h.OnPluginChange("test/test-plugin", client.stored.DeepCopy())
		require.NoError(t, err)
		status := client.stored.Status
		assert.Equal(t, Pending, status.CacheState)
		assert.False(t, status.Ready)
		assert.Contains(t, status.Error, fmt.Sprintf("%d bytes downloaded", offset))
		assert.Contains(t, status.Error, client.stored.Spec.Plugin.CompressedEndpoint)
		assert.Contains(t, status.Error, "unexpected EOF")
		assert.NoFileExists(t, filepath.Join(FSCacheRootDir, "test-plugin", "1.0.0", "plugin.js"))

		now = status.RetryAt.Add(time.Second)
		_, err = h.OnPluginChange("test/test-plugin", client.stored.DeepCopy())
		require.NoError(t, err)
		assert.Equal(t, Cached, client.stored.Status.CacheState)
		assert.True(t, client.stored.Status.Ready)
		assert.Empty(t, client.stored.Status.Error)
		assert.Zero(t, client.stored.Status.RetryNumber)
		data, err := os.ReadFile(filepath.Join(FSCacheRootDir, "test-plugin", "1.0.0", "plugin.js"))
		if assert.NoError(t, err) {
			assert.Equal(t, "1.0.0/plugin.js", string(data))
		}
	})
}

func Test_calculateBackoff(t *testing.T) {
	tests := []struct {
		name            string
		numberOfRetries int
	}{
		{
			name:            "initial retry",
			numberOfRetries: 0,
		},
		{
			name:            "second retry",
			numberOfRetries: 1,
		},
		{
			name:            "third retry",
			numberOfRetries: 2,
		},
		{
			name:            "large number of retries",
			numberOfRetries: 100,
		},
		{
			name:            "very large number of retries",
			numberOfRetries: 10000,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := calculateBackoff(tt.numberOfRetries)
			assert.GreaterOrEqual(t, got, 10*time.Second, "calculateBackoff() = %v, want greater than or equal to 10 seconds", got)
			assert.LessOrEqual(t, got, 30*time.Minute, "calculateBackoff() = %v, want less than or equal to 30 minutes", got)
		})
	}
}
