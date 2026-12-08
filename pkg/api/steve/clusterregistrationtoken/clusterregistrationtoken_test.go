package clusterregistrationtoken

import (
	"testing"

	"github.com/rancher/apiserver/pkg/types"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// The Steve response must render usable commands from the token Secret even
// though the command fields are no longer stored in the CRD status.
func TestFormatterRendersSecretTokenFromCluster(t *testing.T) {
	originalServerURL := settings.ServerURL.Get()
	require.NoError(t, settings.ServerURL.Set("https://rancher.example.com"))
	t.Cleanup(func() {
		_ = settings.ServerURL.Set(originalServerURL)
	})

	ctrl := gomock.NewController(t)
	secretCache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
	secretCache.EXPECT().Get("c-abc", "crt-token-default-token").Return(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "c-abc", Name: "crt-token-default-token"},
		Data:       map[string][]byte{"token": []byte("secret-token")},
	}, nil)
	clusterCache := fake.NewMockNonNamespacedCacheInterface[*v3.Cluster](ctrl)
	clusterCache.EXPECT().Get("c-abc").Return(&v3.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "c-abc"},
	}, nil)

	resource := &types.RawResource{
		APIObject: types.APIObject{
			Object: &unstructured.Unstructured{Object: map[string]interface{}{
				"metadata": map[string]interface{}{"namespace": "c-abc"},
				"spec":     map[string]interface{}{"clusterName": "c-abc"},
				"status":   map[string]interface{}{"tokenSecretName": "crt-token-default-token"},
			}},
		},
	}

	formatter(secretCache, clusterCache)(nil, resource)

	data := resource.APIObject.Data()
	require.Equal(t, "secret-token", data.String("status", "token"))
	require.Contains(t, data.String("status", "command"), "/v3/import/secret-token_c-abc.yaml")
	require.Contains(t, data.String("status", "insecureCommand"), "/v3/import/secret-token_c-abc.yaml")
	require.Equal(t, "https://rancher.example.com/v3/import/secret-token_c-abc.yaml", data.String("status", "manifestUrl"))
	require.Contains(t, data.String("status", "nodeCommand"), "--token secret-token")
	require.Contains(t, data.String("status", "insecureNodeCommand"), "--token secret-token")
	require.Contains(t, data.String("status", "windowsNodeCommand"), "-Token secret-token")
	require.Contains(t, data.String("status", "insecureWindowsNodeCommand"), "-Token secret-token")
	for _, field := range commandFields {
		require.NotContains(t, data.String("status", field), "{token}", field)
	}
}
