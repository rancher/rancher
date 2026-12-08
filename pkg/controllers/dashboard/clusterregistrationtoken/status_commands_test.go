package clusterregistrationtoken

import (
	"testing"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The API layers must render valid commands from the Secret-backed token; the
// controller deliberately leaves the stored status command fields empty.
func TestAssignCommandsWithTokenRendersSecretToken(t *testing.T) {
	originalServerURL := settings.ServerURL.Get()
	require.NoError(t, settings.ServerURL.Set("https://rancher.example.com"))
	t.Cleanup(func() {
		_ = settings.ServerURL.Set(originalServerURL)
	})

	cluster := &v3.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c-abc"}}
	status, err := AssignCommandsWithToken(&v3.ClusterRegistrationTokenStatus{}, cluster, "secret-token")
	require.NoError(t, err)

	require.Contains(t, status.Command, "/v3/import/secret-token_c-abc.yaml")
	require.Contains(t, status.InsecureCommand, "/v3/import/secret-token_c-abc.yaml")
	require.Equal(t, "https://rancher.example.com/v3/import/secret-token_c-abc.yaml", status.ManifestURL)
	require.Contains(t, status.NodeCommand, "--token secret-token")
	require.Contains(t, status.InsecureNodeCommand, "--token secret-token")
	require.Contains(t, status.WindowsNodeCommand, "-Token secret-token")
	require.Contains(t, status.InsecureWindowsNodeCommand, "-Token secret-token")
	for _, value := range []string{
		status.Command,
		status.InsecureCommand,
		status.ManifestURL,
		status.NodeCommand,
		status.InsecureNodeCommand,
		status.WindowsNodeCommand,
		status.InsecureWindowsNodeCommand,
	} {
		require.NotContains(t, value, tokenPlaceholder)
	}
}
