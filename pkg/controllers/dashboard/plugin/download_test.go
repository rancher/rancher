package plugin

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/rancher/rancher/pkg/apis/catalog.cattle.io/v1"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func setupPluginDownload(t *testing.T, endpoint, compressedEndpoint string) (*handler, *downloadPluginController, func()) {
	t.Helper()
	root, clock := FSCacheRootDir, timeNow
	FSCacheRootDir = filepath.Join(t.TempDir(), "cache")
	now := time.Now()
	timeNow = func() time.Time { return now }
	t.Cleanup(func() {
		FSCacheRootDir, timeNow = root, clock
	})
	client := &downloadPluginController{stored: &v1.UIPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "test-plugin", Namespace: "test", Generation: 1},
		Spec: v1.UIPluginSpec{Plugin: v1.UIPluginEntry{
			Name: "test-plugin", Version: "1.0.0", Endpoint: endpoint, CompressedEndpoint: compressedEndpoint,
		}},
	}}
	h := &handler{systemNamespace: "test", plugin: client, pluginCache: downloadPluginCache{controller: client}}
	return h, client, func() {
		now = client.stored.Status.RetryAt.Add(time.Second)
	}
}

func TestPluginDownloadChangedBundle(t *testing.T) {
	archive := createTarGz(t, []string{"1.0.0/plugin.js"})
	for _, test := range []struct {
		name   string
		status int
	}{
		{name: "uses replacement representation when the server returns 200", status: http.StatusOK},
		{name: "retries from zero when the range is unsatisfiable", status: http.StatusRequestedRangeNotSatisfiable},
		{name: "rejects partial content with the wrong offset", status: http.StatusPartialContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch requests.Add(1) {
				case 1:
					w.Header().Set("ETag", `"original"`)
					w.Header().Set("Content-Length", strconv.Itoa(len(archive)))
					_, _ = w.Write(archive[:len(archive)/2])
				case 2:
					assert.Equal(t, `"original"`, r.Header.Get("If-Range"))
					assert.Equal(t, fmt.Sprintf("bytes=%d-", len(archive)/2), r.Header.Get("Range"))
					switch test.status {
					case http.StatusOK:
						w.Header().Set("ETag", `"replacement"`)
					case http.StatusPartialContent:
						w.Header().Set("ETag", `"original"`)
						w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(archive)-1, len(archive)))
					case http.StatusRequestedRangeNotSatisfiable:
						w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(archive)))
					}
					w.WriteHeader(test.status)
					if test.status != http.StatusRequestedRangeNotSatisfiable {
						_, _ = w.Write(archive)
					}
				case 3:
					assert.Empty(t, r.Header.Get("Range"))
					_, _ = w.Write(archive)
				default:
					t.Error("unexpected download of an already cached plugin")
				}
			}))
			defer server.Close()
			h, client, advance := setupPluginDownload(t, "", server.URL)

			_, err := h.OnPluginChange("test/test-plugin", client.stored.DeepCopy())
			require.NoError(t, err)
			assert.Equal(t, Pending, client.stored.Status.CacheState)
			advance()
			_, err = h.OnPluginChange("test/test-plugin", client.stored.DeepCopy())
			require.NoError(t, err)
			if test.status != http.StatusOK {
				assert.Equal(t, Pending, client.stored.Status.CacheState)
				assert.NoDirExists(t, filepath.Join(FSCacheRootDir, "test-plugin", "1.0.0"))
				advance()
				_, err = h.OnPluginChange("test/test-plugin", client.stored.DeepCopy())
				require.NoError(t, err)
			}
			assert.Equal(t, Cached, client.stored.Status.CacheState)
			assert.True(t, client.stored.Status.Ready)
			data, err := os.ReadFile(filepath.Join(FSCacheRootDir, "test-plugin", "1.0.0", "plugin.js"))
			require.NoError(t, err)
			assert.Equal(t, "1.0.0/plugin.js", string(data))
			_, err = h.OnPluginChange("test/test-plugin", client.stored.DeepCopy())
			require.NoError(t, err)
		})
	}
}

func TestPluginDownloadRawFallback(t *testing.T) {
	var lastAssetRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bundle.tar.gz":
			http.NotFound(w, r)
		case "/assets/plugin/package.json":
			_, _ = fmt.Fprint(w, `{"version":"1.0.0"}`)
		case "/assets/files.txt":
			_, _ = fmt.Fprint(w, "first.js\nlast.js\n")
		case "/assets/first.js":
			_, _ = fmt.Fprint(w, "first file")
		case "/assets/last.js":
			if lastAssetRequests.Add(1) == 1 {
				http.NotFound(w, r)
				return
			}
			_, _ = fmt.Fprint(w, "last file")
		default:
			t.Errorf("unexpected request for %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	h, client, advance := setupPluginDownload(t, server.URL+"/assets", server.URL+"/bundle.tar.gz")

	_, err := h.OnPluginChange("test/test-plugin", client.stored.DeepCopy())
	require.NoError(t, err)
	assert.Equal(t, Pending, client.stored.Status.CacheState)
	assert.Contains(t, client.stored.Status.Error, server.URL+"/assets/last.js")
	target := filepath.Join(FSCacheRootDir, "test-plugin", "1.0.0")
	assert.NoDirExists(t, target)

	advance()
	_, err = h.OnPluginChange("test/test-plugin", client.stored.DeepCopy())
	require.NoError(t, err)
	assert.Equal(t, Cached, client.stored.Status.CacheState)
	assert.True(t, client.stored.Status.Ready)
	assert.Empty(t, client.stored.Status.Error)
	data, err := os.ReadFile(filepath.Join(target, "last.js"))
	require.NoError(t, err)
	assert.Equal(t, "last file", string(data))
	assert.FileExists(t, filepath.Join(target, "first.js"))
}

func TestPluginDownloadReplacesLegacyPartialCache(t *testing.T) {
	archive := createTarGz(t, []string{"1.0.0/plugin.js"})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Range"))
		_, _ = w.Write(archive)
	}))
	defer server.Close()
	h, client, _ := setupPluginDownload(t, "", server.URL)
	client.stored.Status = v1.UIPluginStatus{
		ObservedGeneration: client.stored.Generation,
		CacheState:         Pending,
		Error:              "Failed to cache plugin",
		RetryNumber:        1,
	}
	target := filepath.Join(FSCacheRootDir, "test-plugin", "1.0.0")
	require.NoError(t, os.MkdirAll(target, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(target, "plugin.js"), []byte("partial"), 0600))

	_, err := h.OnPluginChange("test/test-plugin", client.stored.DeepCopy())
	require.NoError(t, err)
	assert.Equal(t, Cached, client.stored.Status.CacheState)
	assert.True(t, client.stored.Status.Ready)
	data, err := os.ReadFile(filepath.Join(target, "plugin.js"))
	require.NoError(t, err)
	assert.Equal(t, "1.0.0/plugin.js", string(data))
}

func TestPluginDownloadTimeout(t *testing.T) {
	setting := settings.UIPluginDownloadTimeout
	original := setting.Get()
	t.Cleanup(func() { assert.NoError(t, setting.Set(original)) })
	require.NoError(t, setting.Set("150ms"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "10")
		_, _ = fmt.Fprint(w, "123")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	h, client, _ := setupPluginDownload(t, "", server.URL+"/bundle.tar.gz?token=secret")

	start := time.Now()
	_, err := h.OnPluginChange("test/test-plugin", client.stored.DeepCopy())
	t.Logf("150ms timeout returned after %s", time.Since(start))
	require.NoError(t, err)
	assert.Equal(t, Pending, client.stored.Status.CacheState)
	assert.Contains(t, client.stored.Status.Error, server.URL+"/bundle.tar.gz")
	assert.NotContains(t, client.stored.Status.Error, "token=secret")
	assert.Contains(t, client.stored.Status.Error, "3 bytes downloaded")
	assert.Contains(t, client.stored.Status.Error, "Client.Timeout")
}
