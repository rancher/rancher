package http

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDownloadIndexSkipsEmptyChartVersions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `apiVersion: v1
entries:
  example:
    - name: example
      version: 1.0.0
    - null
    - {}
    - name: example
      version: 2.0.0
      urls: [example-2.0.0.tgz]
  empty:
    - null
`)
	}))
	defer server.Close()

	index, err := DownloadIndex(nil, server.URL, nil, false, false)
	require.NoError(t, err)
	index.SortEntries()

	require.NotContains(t, index.Entries, "empty")
	versions := index.Entries["example"]
	require.Len(t, versions, 2)
	require.Equal(t, "2.0.0", versions[0].Version)
	require.Equal(t, []string{"example-2.0.0.tgz"}, versions[0].URLs)
	require.Equal(t, "1.0.0", versions[1].Version)
}
