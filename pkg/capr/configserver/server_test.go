package configserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
)

// alwaysSyncedInformer only needs HasSynced for ServeHTTP; the request path is rejected before
// any other informer method is used.
type alwaysSyncedInformer struct {
	cache.SharedIndexInformer
}

func (alwaysSyncedInformer) HasSynced() bool {
	return true
}

// TestServeHTTPRejectsInvalidClusterTokenWithUnauthorized reproduces the install script error
// "500 received while downloading Rancher connection information": an unknown or outdated
// ClusterRegistrationToken must be treated as an authentication failure, not an internal error.
func TestServeHTTPRejectsInvalidClusterTokenWithUnauthorized(t *testing.T) {
	tests := []struct {
		name         string
		token        string
		tokenSecrets []*corev1.Secret
	}{
		{
			name:  "unknown token",
			token: "not-a-registration-token",
		},
		{
			name:  "token from a previous cluster with the same name",
			token: "old-token",
			tokenSecrets: []*corev1.Secret{
				{ObjectMeta: metav1.ObjectMeta{Namespace: "c-old", Name: "crt-token-default-token"}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			secretsCache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
			secretsCache.EXPECT().GetByIndex(tokenIndex, tt.token).Return(nil, nil)
			secretsCache.EXPECT().GetByIndex(crtTokenIndex, tt.token).Return(tt.tokenSecrets, nil)

			secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			secrets.EXPECT().Informer().Return(alwaysSyncedInformer{})

			clusterTokens := fake.NewMockControllerInterface[*apimgmtv3.ClusterRegistrationToken, *apimgmtv3.ClusterRegistrationTokenList](ctrl)
			clusterTokens.EXPECT().Informer().Return(alwaysSyncedInformer{})

			r := &RKE2ConfigServer{
				capiAvailable:    true,
				secretsCache:     secretsCache,
				secrets:          secrets,
				clusterTokens:    clusterTokens,
				namespaceCache:   newTestNamespaceCache(ctrl),
				mgmtClusterCache: fake.NewMockNonNamespacedCacheInterface[*apimgmtv3.Cluster](ctrl),
			}

			req := httptest.NewRequest(http.MethodGet, ConnectAgent, nil)
			req.Header.Set("Authorization", "Bearer "+tt.token)
			req.Header.Set(machineIDHeader, "machine-1")

			rw := httptest.NewRecorder()
			r.ServeHTTP(rw, req)

			require.Equal(t, http.StatusUnauthorized, rw.Code,
				"expected 401 Unauthorized for an invalid cluster registration token, got %d", rw.Code)
			assert.Empty(t, rw.Body.String(), "an authentication failure must not return a payload")
		})
	}
}
