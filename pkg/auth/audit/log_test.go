package audit

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	auditlogv1 "github.com/rancher/rancher/pkg/apis/auditlog.cattle.io/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// defaultBodyLimit matches the default value of settings.APIBodyLimit ("1Mi").
const defaultBodyLimit = 1024 * 1024

func TestCopyReqBodyLoginBodyLimit(t *testing.T) {
	tests := []struct {
		name         string
		url          string
		bodySize     int
		keepBody     bool
		wantBodySize int
	}{
		{
			name:         "login endpoint: body under limit is fully preserved",
			url:          "/v3-public/localProviders/local?action=login",
			bodySize:     512,
			keepBody:     false,
			wantBodySize: 512,
		},
		{
			name:         "login endpoint: body over limit is capped to prevent DoS",
			url:          "/v3-public/localProviders/local?action=login",
			bodySize:     defaultBodyLimit + 1,
			keepBody:     false,
			wantBodySize: defaultBodyLimit,
		},
		{
			name:         "non-login endpoint at LevelRequest: large body is not truncated",
			url:          "/v3/clusters",
			bodySize:     defaultBodyLimit + 1,
			keepBody:     true,
			wantBodySize: defaultBodyLimit + 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rawBody := bytes.Repeat([]byte("a"), tt.bodySize)
			req := httptest.NewRequest(http.MethodPost, tt.url, bytes.NewReader(rawBody))
			req.Header.Set("Content-Type", "application/json")

			copyReqBody(req, tt.keepBody)

			restored, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			assert.Len(t, restored, tt.wantBodySize)
		})
	}
}

func testWrapWriter(rw *httptest.ResponseRecorder) *wrapWriter {
	rw.WriteHeader(http.StatusOK)
	return &wrapWriter{
		ResponseWriter: rw,
		statusCode:   http.StatusOK,
		headerWrote:  true,
	}
}

func TestNewLogForwardedFor(t *testing.T) {
	t.Run("omitted when header absent", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/v1/clusters", nil)
		rw := httptest.NewRecorder()
		rw.WriteHeader(http.StatusOK)

		entry := newLog(auditlogv1.LogVerbosity{}, nil, req, testWrapWriter(rw), "", "", nil, "", &scimRecord{})

		raw, err := json.Marshal(entry)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "forwardedFor")
		assert.Equal(t, req.RemoteAddr, entry.RemoteAddr)
	})

	t.Run("set from X-Forwarded-For", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/v1/clusters", nil)
		req.Header.Set("X-Forwarded-For", "203.0.113.10, 198.51.100.1")
		rw := httptest.NewRecorder()
		rw.WriteHeader(http.StatusOK)

		entry := newLog(auditlogv1.LogVerbosity{}, nil, req, testWrapWriter(rw), "", "", nil, "", &scimRecord{})

		assert.Equal(t, "203.0.113.10, 198.51.100.1", entry.ForwardedFor)

		raw, err := json.Marshal(entry)
		require.NoError(t, err)
		assert.Contains(t, string(raw), `"forwardedFor":"203.0.113.10, 198.51.100.1"`)
	})
}
