package kubernetesprovider

import (
	"context"
	"testing"

	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

// harvesterNode is a node the provider detector takes as Harvester's.
func harvesterNode() *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node1", Labels: map[string]string{"harvesterhci.io/managed": "true"}}}
}

func TestOnChangeDetectsTheInternalClusterWithoutProbeSucceeded(t *testing.T) {
	// Without MCM, nothing probes clusters, so the local cluster has no ProbeSucceeded condition. It is reachable
	// through the local client regardless, so its provider must still be detected.
	ctrl := gomock.NewController(t)
	clusters := fake.NewMockNonNamespacedClientInterface[*apimgmtv3.Cluster, *apimgmtv3.ClusterList](ctrl)
	clusters.EXPECT().Update(gomock.Any()).DoAndReturn(func(c *apimgmtv3.Cluster) (*apimgmtv3.Cluster, error) { return c, nil })
	clusters.EXPECT().UpdateStatus(gomock.Any()).DoAndReturn(func(c *apimgmtv3.Cluster) (*apimgmtv3.Cluster, error) { return c, nil })

	h := &handler{ctx: context.Background(), clusters: clusters, localClusterClient: k8sfake.NewClientset(harvesterNode())}
	local := &apimgmtv3.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "local"},
		Spec:       apimgmtv3.ClusterSpec{Internal: true},
		// The provisioningv2 status handler's fallback from the Kubernetes version, without the label.
		Status: apimgmtv3.ClusterStatus{Provider: "rke2"},
	}

	got, err := h.OnChange("local", local)

	require.NoError(t, err)
	assert.Equal(t, "harvester", got.Status.Provider)
	assert.Equal(t, "harvester", got.Labels[ProviderKey])
}

func TestOnChangeWaitsForProbeSucceededOnDownstreamClusters(t *testing.T) {
	// A downstream cluster is only reachable once probed. The client mock has no expectations, so updating the
	// cluster would fail the test, and the handler has no cluster manager to get a downstream client from.
	ctrl := gomock.NewController(t)
	h := &handler{
		ctx:                context.Background(),
		clusters:           fake.NewMockNonNamespacedClientInterface[*apimgmtv3.Cluster, *apimgmtv3.ClusterList](ctrl),
		localClusterClient: k8sfake.NewClientset(harvesterNode()),
	}
	downstream := &apimgmtv3.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c-abcde"}}

	got, err := h.OnChange("c-abcde", downstream)

	require.NoError(t, err)
	assert.Same(t, downstream, got)
	assert.Empty(t, got.Status.Provider)
}
