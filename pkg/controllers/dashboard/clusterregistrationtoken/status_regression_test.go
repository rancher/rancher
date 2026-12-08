package clusterregistrationtoken

import (
	"testing"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Reading a CRT straight from the Kubernetes API must never yield a command with
// an unresolved "{token}" placeholder: only the Rancher API layers can substitute
// the Secret-backed token, so any other reader would run an invalid command.
func TestAssignStatusDoesNotStoreTokenPlaceholder(t *testing.T) {
	originalServerURL := settings.ServerURL.Get()
	require.NoError(t, settings.ServerURL.Set("https://rancher.example.com"))
	t.Cleanup(func() {
		_ = settings.ServerURL.Set(originalServerURL)
	})

	ctrl := gomock.NewController(t)
	clusterCache := fake.NewMockNonNamespacedCacheInterface[*v3.Cluster](ctrl)
	clusterCache.EXPECT().Get("c-abc").Return(&v3.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "c-abc"},
	}, nil).AnyTimes()

	h := &handler{clustersCache: clusterCache}
	crt := &v3.ClusterRegistrationToken{
		ObjectMeta: metav1.ObjectMeta{Namespace: "c-abc", Name: "default-token"},
		Spec:       v3.ClusterRegistrationTokenSpec{ClusterName: "c-abc"},
		Status: v3.ClusterRegistrationTokenStatus{
			TokenSecretName:            "crt-token-default-token",
			Command:                    "kubectl apply -f https://rancher.example.com/v3/import/{token}_c-abc.yaml",
			InsecureCommand:            "curl --insecure -sfL https://rancher.example.com/v3/import/{token}_c-abc.yaml | kubectl apply -f -",
			ManifestURL:                "https://rancher.example.com/v3/import/{token}_c-abc.yaml",
			NodeCommand:                "curl -fL https://rancher.example.com/system-agent-install.sh | sudo sh -s - --server https://rancher.example.com --label 'cattle.io/os=linux' --token {token}",
			InsecureNodeCommand:        "curl --insecure -fL https://rancher.example.com/system-agent-install.sh | sudo sh -s - --server https://rancher.example.com --label 'cattle.io/os=linux' --token {token}",
			WindowsNodeCommand:         "curl.exe -fL https://rancher.example.com/wins-agent-install.ps1 -o install.ps1; ./install.ps1 -Server https://rancher.example.com -Label 'cattle.io/os=windows' -Token {token} -Worker",
			InsecureWindowsNodeCommand: "curl.exe --insecure -fL https://rancher.example.com/wins-agent-install.ps1 -o install.ps1; ./install.ps1 -Server https://rancher.example.com -Label 'cattle.io/os=windows' -Token {token} -Worker",
		},
	}

	status, err := h.assignStatus(crt)
	require.NoError(t, err)

	for _, field := range []struct {
		name  string
		value string
	}{
		{"nodeCommand", status.NodeCommand},
		{"insecureNodeCommand", status.InsecureNodeCommand},
		{"windowsNodeCommand", status.WindowsNodeCommand},
		{"insecureWindowsNodeCommand", status.InsecureWindowsNodeCommand},
		{"command", status.Command},
		{"insecureCommand", status.InsecureCommand},
		{"manifestUrl", status.ManifestURL},
	} {
		require.NotContains(t, field.value, tokenPlaceholder, "%s must not expose the unresolved token placeholder", field.name)
		require.Empty(t, field.value, "%s must not be persisted in the CRD status", field.name)
	}
}
