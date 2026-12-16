package catalog

import (
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
)

func TestProxyRequest_content_type(t *testing.T) {
	response := "var http = require('http');\n        var url = require('url');\n        var number = 0;"

	tests := []struct {
		name                string
		path                string
		upstreamContentType string
		wantContentType     string
	}{
		{
			name:            "known extension",
			path:            "/testing.js",
			wantContentType: mime.TypeByExtension(".js"),
		},
		{
			name:                "known extension overrides upstream content type",
			path:                "/testing.js",
			upstreamContentType: "text/html",
			wantContentType:     mime.TypeByExtension(".js"),
		},
		{
			name:            "unknown extension",
			path:            "/testing",
			wantContentType: http.DetectContentType([]byte(response)),
		},
		{
			name:                "unknown extension overrides upstream content type",
			path:                "/testing",
			upstreamContentType: "text/html",
			wantContentType:     http.DetectContentType([]byte(response)),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Disposition", "attachment; filename=testing.js")
				if tt.upstreamContentType != "" {
					w.Header().Set("Content-Type", tt.upstreamContentType)
				}
				if _, err := w.Write([]byte(response)); err != nil {
					t.Fatal(err)
				}
			}))
			defer ts.Close()

			denyFunc := func(string) (bool, []netip.Addr) {
				return false, []netip.Addr{netip.MustParseAddr("127.0.0.1")}
			}

			req := httptest.NewRequest(http.MethodGet, "https://example.com"+tt.path, nil)
			w := httptest.NewRecorder()

			proxyRequest(ts.URL, tt.path, w, req, denyFunc, ts.Client().Transport)

			resp := w.Result()
			body, _ := io.ReadAll(resp.Body)

			if resp.StatusCode != http.StatusOK {
				t.Errorf("got StatusCode %v, want %v", resp.StatusCode, http.StatusOK)
			}
			// Compare the full slice rather than using Header.Get, which only
			// returns the first value and would hide a duplicated header.
			if ct := resp.Header.Values("Content-Type"); len(ct) != 1 || ct[0] != tt.wantContentType {
				t.Errorf("got Content-Type %q, want [%q]", ct, tt.wantContentType)
			}
			if string(body) != response {
				t.Errorf("read body: %s", body)
			}
		})
	}
}

type pluginUpstream struct {
	io.Reader
	closed bool
}

func (u *pluginUpstream) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: u}, nil
}

func (u *pluginUpstream) Close() error {
	u.closed = true
	return nil
}

type pluginRecorder struct {
	*httptest.ResponseRecorder
	onHeader func()
}

func (r *pluginRecorder) WriteHeader(code int) {
	r.onHeader()
	r.ResponseRecorder.WriteHeader(code)
}

func TestProxyRequest_unknownExtension(t *testing.T) {
	proxy := func(w http.ResponseWriter, upstream *pluginUpstream) {
		req := httptest.NewRequest(http.MethodGet, "https://example.com/asset", nil)
		allow := func(string) (bool, []netip.Addr) { return false, nil }
		proxyRequest("https://plugins.example.com", "/asset", w, req, allow, upstream)
	}

	t.Run("streams after detecting the content type", func(t *testing.T) {
		content := strings.Repeat("x", 8192)
		body := strings.NewReader(content)
		upstream := &pluginUpstream{Reader: body}
		w := &pluginRecorder{ResponseRecorder: httptest.NewRecorder(), onHeader: func() {
			assert.Equal(t, 512, len(content)-body.Len())
		}}

		proxy(w, upstream)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "text/plain; charset=utf-8", w.Header().Get("Content-Type"))
		assert.Equal(t, content, w.Body.String())
		assert.True(t, upstream.closed)
	})

	t.Run("fails on a truncated prefix", func(t *testing.T) {
		upstream := &pluginUpstream{Reader: io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(io.ErrUnexpectedEOF))}
		w := httptest.NewRecorder()

		proxy(w, upstream)

		assert.Equal(t, http.StatusBadGateway, w.Code)
		assert.NotContains(t, w.Body.String(), "partial")
		assert.True(t, upstream.closed)
	})
}
