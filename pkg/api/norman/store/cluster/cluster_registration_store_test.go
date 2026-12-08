package cluster

import (
	"errors"
	"testing"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The Norman /v3 response must render usable commands from the token Secret even
// though the command fields are no longer stored in the CRD status.
func TestPopulateCommandsRendersSecretTokenFromCluster(t *testing.T) {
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

	store := &RegistrationTokenStore{
		SecretCache:  secretCache,
		ClusterCache: clusterCache,
	}
	data := map[string]interface{}{
		"clusterId":       "c-abc",
		"tokenSecretName": "crt-token-default-token",
	}

	data = store.populateCommands(data)

	require.Equal(t, "secret-token", data["token"])
	require.Contains(t, data["command"], "/v3/import/secret-token_c-abc.yaml")
	require.Contains(t, data["insecureCommand"], "/v3/import/secret-token_c-abc.yaml")
	require.Equal(t, "https://rancher.example.com/v3/import/secret-token_c-abc.yaml", data["manifestUrl"])
	require.Contains(t, data["nodeCommand"], "--token secret-token")
	require.Contains(t, data["insecureNodeCommand"], "--token secret-token")
	require.Contains(t, data["windowsNodeCommand"], "-Token secret-token")
	require.Contains(t, data["insecureWindowsNodeCommand"], "-Token secret-token")
	for _, field := range commandFields {
		require.NotContains(t, data[field], "{token}", field)
	}
}

// When the Secret or cluster cannot be read, the response must not leak a
// placeholder command either.
func TestPopulateCommandsClearsCommandsWithoutCluster(t *testing.T) {
	ctrl := gomock.NewController(t)
	secretCache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
	secretCache.EXPECT().Get("c-abc", "crt-token-default-token").Return(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "c-abc", Name: "crt-token-default-token"},
		Data:       map[string][]byte{"token": []byte("secret-token")},
	}, nil)
	clusterCache := fake.NewMockNonNamespacedCacheInterface[*v3.Cluster](ctrl)
	clusterCache.EXPECT().Get("c-abc").Return(nil, errors.New("cluster not found"))

	store := &RegistrationTokenStore{
		SecretCache:  secretCache,
		ClusterCache: clusterCache,
	}

	data := store.populateCommands(map[string]interface{}{
		"clusterId":       "c-abc",
		"tokenSecretName": "crt-token-default-token",
		"nodeCommand":     "curl --token {token}",
	})

	require.Empty(t, data["nodeCommand"])
}
