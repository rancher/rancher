package requests

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	v3api "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/steve/pkg/auth"
	wranglerfake "github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	v1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// TestServiceAccountAuthChainAuthenticationFailure runs the middlewares the downstream proxy
// routes use, with the real ServiceAccountAuth, because the status a request ends with depends on
// how they combine: the tests of each middleware alone don't show it. The main authenticator has
// either failed or accepted a user.
func TestServiceAccountAuthChainAuthenticationFailure(t *testing.T) {
	t.Parallel()

	saToken := makeJWT(jwtv5.MapClaims{
		"sub": "system:serviceaccount:vault:token-reviewer",
		"exp": time.Now().Add(time.Hour).Unix(),
	})

	tests := []struct {
		name string
		// mainUser is the user the main authenticator accepts, nil if it rejects the request.
		mainUser         user.Info
		proxyConfigs     []*v3api.ClusterProxyConfig
		token            string
		tokenReviewAuthn bool
		listError        bool
		clientError      bool
		tokenReviewError bool
		wantStatus       int
		wantNextUser     string
	}{
		{
			name:       "no credentials without proxy config",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:         "no credentials with enabled proxy config",
			proxyConfigs: []*v3api.ClusterProxyConfig{{Enabled: true}},
			wantStatus:   http.StatusUnauthorized,
		},
		{
			name:         "no credentials with disabled proxy config",
			proxyConfigs: []*v3api.ClusterProxyConfig{{Enabled: false}},
			wantStatus:   http.StatusUnauthorized,
		},
		{
			name:       "invalid rancher token without proxy config",
			token:      "token-abcde:0123456789abcdefghijklmnopqrstuvwxyz",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:         "invalid rancher token with enabled proxy config",
			token:        "token-abcde:0123456789abcdefghijklmnopqrstuvwxyz",
			proxyConfigs: []*v3api.ClusterProxyConfig{{Enabled: true}},
			wantStatus:   http.StatusUnauthorized,
		},
		{
			name:       "service account token without proxy config",
			token:      saToken,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:         "service account token with disabled proxy config",
			token:        saToken,
			proxyConfigs: []*v3api.ClusterProxyConfig{{Enabled: false}},
			wantStatus:   http.StatusUnauthorized,
		},
		{
			name:         "service account token rejected by the downstream cluster",
			token:        saToken,
			proxyConfigs: []*v3api.ClusterProxyConfig{{Enabled: true}},
			wantStatus:   http.StatusUnauthorized,
		},
		{
			name:         "service account token with multiple proxy configs",
			token:        saToken,
			proxyConfigs: []*v3api.ClusterProxyConfig{{Enabled: true}, {Enabled: true}},
			wantStatus:   http.StatusUnauthorized,
		},
		{
			name:       "service account token when the proxy config lookup fails",
			token:      saToken,
			listError:  true,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:         "service account token when the downstream client cannot be created",
			token:        saToken,
			proxyConfigs: []*v3api.ClusterProxyConfig{{Enabled: true}},
			clientError:  true,
			wantStatus:   http.StatusUnauthorized,
		},
		{
			name:             "service account token when the token review request fails",
			token:            saToken,
			proxyConfigs:     []*v3api.ClusterProxyConfig{{Enabled: true}},
			tokenReviewError: true,
			wantStatus:       http.StatusUnauthorized,
		},
		{
			name:             "service account token accepted by the downstream cluster",
			token:            saToken,
			proxyConfigs:     []*v3api.ClusterProxyConfig{{Enabled: true}},
			tokenReviewAuthn: true,
			wantStatus:       http.StatusNoContent,
			wantNextUser:     "system:serviceaccount:vault:token-reviewer",
		},
		{
			name:         "authenticated user without proxy config",
			mainUser:     &user.DefaultInfo{Name: "u-abcde", Groups: []string{"system:authenticated"}},
			token:        "token-abcde:0123456789abcdefghijklmnopqrstuvwxyz",
			wantStatus:   http.StatusNoContent,
			wantNextUser: "u-abcde",
		},
		{
			name:         "authenticated user with enabled proxy config",
			mainUser:     &user.DefaultInfo{Name: "u-abcde", Groups: []string{"system:authenticated"}},
			token:        "token-abcde:0123456789abcdefghijklmnopqrstuvwxyz",
			proxyConfigs: []*v3api.ClusterProxyConfig{{Enabled: true}},
			wantStatus:   http.StatusNoContent,
			wantNextUser: "u-abcde",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			ctrl := gomock.NewController(t)
			proxyConfigs := wranglerfake.NewMockCacheInterface[*v3api.ClusterProxyConfig](ctrl)
			proxyConfigs.EXPECT().List("testclusterid", gomock.Any()).DoAndReturn(
				func(string, labels.Selector) ([]*v3api.ClusterProxyConfig, error) {
					if test.listError {
						return nil, errors.New("cache failure")
					}
					return test.proxyConfigs, nil
				}).AnyTimes()

			saAuth := &ServiceAccountAuth{
				clusterProxyConfigsGetter: proxyConfigs,
				authClientCreator: func(string) (kubernetes.Interface, error) {
					if test.clientError {
						return nil, errors.New("no downstream client")
					}
					client := fake.NewSimpleClientset()
					client.Fake.PrependReactor("create", "tokenreviews",
						func(k8stesting.Action) (bool, runtime.Object, error) {
							if test.tokenReviewError {
								return true, nil, errors.New("downstream unreachable")
							}
							return true, &v1.TokenReview{
								Status: v1.TokenReviewStatus{
									Authenticated: test.tokenReviewAuthn,
									User: v1.UserInfo{
										Username: "system:serviceaccount:vault:token-reviewer",
									},
								},
							}, nil
						})
					return client, nil
				},
			}

			mainAuth := auth.ToMiddleware(auth.AuthenticatorFunc(
				func(*http.Request) (user.Info, bool, error) {
					if test.mainUser == nil {
						return nil, false, ErrMustAuthenticate
					}
					return test.mainUser, true, nil
				}))

			var nextUser string
			next := http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				info, _ := request.UserFrom(req.Context())
				nextUser = info.GetName()
				rw.WriteHeader(http.StatusNoContent)
			})

			handler := mainAuth.Chain(auth.ToMiddleware(saAuth).Chain(
				NewAuthenticationRequiredFilter("Bearer")))(NewAuthenticatedFilter(next))

			mux := http.NewServeMux()
			mux.Handle("/k8s/clusters/{clusterID}/", handler)
			req := httptest.NewRequest(http.MethodGet, "/k8s/clusters/testclusterid/api", nil)
			if test.token != "" {
				req.Header.Set("Authorization", "Bearer "+test.token)
			}
			rw := httptest.NewRecorder()

			mux.ServeHTTP(rw, req)

			assert.Equal(t, test.wantStatus, rw.Code)
			assert.Equal(t, test.wantNextUser, nextUser)
			if test.wantStatus == http.StatusUnauthorized {
				assert.Equal(t, []string{"Bearer"}, rw.Header().Values("WWW-Authenticate"))
			} else {
				assert.Empty(t, rw.Header().Values("WWW-Authenticate"))
			}
		})
	}
}
