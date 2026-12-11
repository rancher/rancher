package clusterconnected

import (
	"testing"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A cluster that reconnects after an upgrade can already have Connected=True while Ready is still
// the stale False condition written by the previous version. checkCluster must summarize Ready even
// when the connectivity state did not change, otherwise the healthy cluster stays Unavailable.
func TestCheckClusterRepairsStaleReadyCondition(t *testing.T) {
	ctrl := gomock.NewController(t)
	clusters := fake.NewMockNonNamespacedClientInterface[*v3.Cluster, *v3.ClusterList](ctrl)

	cluster := &v3.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "c-m-eks"},
		Spec:       v3.ClusterSpec{Internal: true},
		Status: v3.ClusterStatus{
			Conditions: []v3.ClusterCondition{
				{
					Type:   v3.ClusterConditionType(v3.ClusterConditionConnected),
					Status: corev1.ConditionTrue,
				},
				{
					Type:   v3.ClusterConditionType(v3.ClusterConditionProvisioned),
					Status: corev1.ConditionTrue,
				},
				{
					Type:   v3.ClusterConditionType(v3.ClusterConditionAgentDeployed),
					Status: corev1.ConditionTrue,
				},
				{
					Type:   v3.ClusterConditionType(v3.ClusterConditionReady),
					Status: corev1.ConditionFalse,
				},
			},
		},
	}

	clusters.EXPECT().Get(cluster.Name, metav1.GetOptions{}).Return(cluster.DeepCopy(), nil)
	clusters.EXPECT().UpdateStatus(gomock.Any()).DoAndReturn(func(updated *v3.Cluster) (*v3.Cluster, error) {
		cluster = updated.DeepCopy()
		return updated, nil
	})

	c := checker{clusters: clusters}
	require.NoError(t, c.checkCluster(cluster))

	assert.True(t, v3.ClusterConditionReady.IsTrue(cluster))
}

// A cluster that is genuinely not Ready must not have its Ready condition updated on every check.
func TestCheckClusterLeavesAValidReadyConditionAlone(t *testing.T) {
	ctrl := gomock.NewController(t)
	clusters := fake.NewMockNonNamespacedClientInterface[*v3.Cluster, *v3.ClusterList](ctrl)

	cluster := &v3.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "c-m-eks"},
		Spec:       v3.ClusterSpec{Internal: true},
		Status: v3.ClusterStatus{
			Conditions: []v3.ClusterCondition{
				{
					Type:   v3.ClusterConditionType(v3.ClusterConditionConnected),
					Status: corev1.ConditionTrue,
				},
				{
					Type:    v3.ClusterConditionType(v3.ClusterConditionWaiting),
					Status:  corev1.ConditionFalse,
					Message: "Cluster is not ready",
				},
				{
					Type:    v3.ClusterConditionType(v3.ClusterConditionReady),
					Status:  corev1.ConditionFalse,
					Reason:  "ClusterNotReady",
					Message: "Cluster is not ready",
				},
			},
		},
	}

	clusters.EXPECT().Get(cluster.Name, metav1.GetOptions{}).Return(cluster.DeepCopy(), nil).AnyTimes()
	updated := false
	clusters.EXPECT().UpdateStatus(gomock.Any()).DoAndReturn(func(updatedCluster *v3.Cluster) (*v3.Cluster, error) {
		updated = true
		return updatedCluster, nil
	}).AnyTimes()

	c := checker{clusters: clusters}
	require.NoError(t, c.checkCluster(cluster))

	assert.False(t, updated)
	assert.False(t, v3.ClusterConditionReady.IsTrue(cluster))
	assert.Equal(t, "Cluster is not ready", v3.ClusterConditionReady.GetMessage(cluster))
}
