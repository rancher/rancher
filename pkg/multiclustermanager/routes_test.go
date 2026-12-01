package multiclustermanager

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rancher/steve/pkg/auth"
	"github.com/stretchr/testify/assert"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
)

// TestReadOnlyStripsMethodOverride guards against the unauthenticated
// _method/action=remove override that let an anonymous GET be reinterpreted
// as a write against public settings (ui-pl, first-login, ...).
func TestReadOnlyStripsMethodOverride(t *testing.T) {
	tests := []struct {
		name      string
		rawQuery  string
		wantQuery string
	}{
		{
			name:      "strips _method override",
			rawQuery:  "_method=PUT",
			wantQuery: "",
		},
		{
			name:      "strips action=remove override",
			rawQuery:  "action=remove",
			wantQuery: "",
		},
		{
			name:      "strips both overrides together",
			rawQuery:  "_method=DELETE&action=remove",
			wantQuery: "",
		},
		{
			name:      "leaves unrelated query params untouched",
			rawQuery:  "foo=bar",
			wantQuery: "foo=bar",
		},
		{
			name:      "leaves requests with no query untouched",
			rawQuery:  "",
			wantQuery: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotQuery string
			inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotQuery = r.URL.RawQuery
				w.WriteHeader(http.StatusOK)
			})

			req := httptest.NewRequest(http.MethodGet, "/v3/settings/ui-pl?"+tt.rawQuery, nil)
			rec := httptest.NewRecorder()

			readOnly(inner).ServeHTTP(rec, req)

			if gotQuery != tt.wantQuery {
				t.Fatalf("readOnly() passed query %q to handler, want %q", gotQuery, tt.wantQuery)
			}
		})
	}
}

func TestNewSAAuthedMiddleware(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		saAuthUser       user.Info
		wantStatus       int
		wantImpersonated bool
		wantChallenge    []string
	}{
		{
			name:          "authentication failed",
			wantStatus:    http.StatusUnauthorized,
			wantChallenge: []string{"Bearer"},
		},
		{
			name:             "authenticated user",
			saAuthUser:       &user.DefaultInfo{Name: "u-abcde"},
			wantStatus:       http.StatusNoContent,
			wantImpersonated: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			saAuth := auth.ToMiddleware(auth.AuthenticatorFunc(
				func(*http.Request) (user.Info, bool, error) {
					if test.saAuthUser == nil {
						return nil, false, assert.AnError
					}
					return test.saAuthUser, true, nil
				}))
			var impersonationCalled bool
			impersonation := func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
					impersonationCalled = true
					next.ServeHTTP(rw, req)
				})
			}
			accessControl := func(next http.Handler) http.Handler { return next }
			next := http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				if _, ok := request.UserFrom(req.Context()); !ok {
					t.Error("no user in the request context")
				}
				rw.WriteHeader(http.StatusNoContent)
			})

			handler := newSAAuthedMiddleware(saAuth, impersonation, accessControl)(next)
			req := httptest.NewRequest(http.MethodGet, "/k8s/clusters/c-abcde/api", nil)
			req.Header.Set("Impersonate-User", "u-other")
			rw := httptest.NewRecorder()

			handler.ServeHTTP(rw, req)

			assert.Equal(t, test.wantStatus, rw.Code)
			assert.Equal(t, test.wantImpersonated, impersonationCalled)
			assert.Equal(t, test.wantChallenge, rw.Header().Values("WWW-Authenticate"))
		})
	}
}
