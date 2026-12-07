package clusterconnected

import (
	"testing"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/features"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func setMCM(t *testing.T, mcm, mcmAgent bool) {
	previousMCM := features.MCM.Enabled()
	previousMCMAgent := features.MCMAgent.Enabled()
	features.MCM.Set(mcm)
	features.MCMAgent.Set(mcmAgent)
	t.Cleanup(func() {
		features.MCM.Set(previousMCM)
		features.MCMAgent.Set(previousMCMAgent)
	})
}

func newConnectedTestChecker(t *testing.T, cluster *v3.Cluster) (*checker, **v3.Cluster) {
	clusters := fake.NewMockNonNamespacedClientInterface[*v3.Cluster, *v3.ClusterList](gomock.NewController(t))
	clusters.EXPECT().Get(cluster.Name, gomock.Any()).Return(cluster.DeepCopy(), nil)

	updated := new(*v3.Cluster)
	clusters.EXPECT().UpdateStatus(gomock.Any()).DoAndReturn(func(c *v3.Cluster) (*v3.Cluster, error) {
		*updated = c.DeepCopy()
		return c, nil
	})

	return &checker{clusters: clusters}, updated
}

func newLenientConnectedTestChecker(t *testing.T, cluster *v3.Cluster) (*checker, **v3.Cluster) {
	clusters := fake.NewMockNonNamespacedClientInterface[*v3.Cluster, *v3.ClusterList](gomock.NewController(t))
	clusters.EXPECT().Get(cluster.Name, gomock.Any()).Return(cluster, nil).AnyTimes()

	updated := new(*v3.Cluster)
	clusters.EXPECT().UpdateStatus(gomock.Any()).DoAndReturn(func(c *v3.Cluster) (*v3.Cluster, error) {
		*updated = c.DeepCopy()
		return c, nil
	}).AnyTimes()

	return &checker{clusters: clusters}, updated
}

func newLocalCluster() *v3.Cluster {
	cluster := &v3.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "local"},
		Spec:       v3.ClusterSpec{Internal: true},
	}
	v3.ClusterConditionReady.True(cluster)
	v3.ClusterConditionPreBootstrapped.Unknown(cluster)
	return cluster
}

func TestUpdateClusterConnectedConditionKeepsLocalReadyWithoutMCM(t *testing.T) {
	setMCM(t, false, false)
	cluster := newLocalCluster()
	c, updated := newConnectedTestChecker(t, cluster)

	require.NoError(t, c.checkCluster(cluster))

	require.NotNil(t, *updated)
	assert.True(t, v3.ClusterConditionConnected.IsTrue(*updated))
	assert.True(t, v3.ClusterConditionReady.IsTrue(*updated), "the local cluster must stay Ready when MCM controllers do not run")
	assert.Equal(t, "ClusterReady", v3.ClusterConditionReady.GetReason(*updated))
	assert.Empty(t, v3.ClusterConditionPreBootstrapped.GetStatus(*updated), "PreBootstrapped is not managed without MCM")
	assert.Empty(t, v3.ClusterConditionProbeSucceeded.GetStatus(*updated), "ProbeSucceeded is not managed without MCM")
	assert.Empty(t, v3.ClusterConditionControllersRunning.GetStatus(*updated), "ControllersRunning is not managed without MCM")
}

func TestUpdateClusterConnectedConditionWaitsForControllersWithMCM(t *testing.T) {
	setMCM(t, true, false)
	cluster := newLocalCluster()
	c, updated := newConnectedTestChecker(t, cluster)

	require.NoError(t, c.checkCluster(cluster))

	require.NotNil(t, *updated)
	assert.True(t, v3.ClusterConditionProbeSucceeded.IsUnknown(*updated))
	assert.True(t, v3.ClusterConditionControllersRunning.IsUnknown(*updated))
	assert.True(t, v3.ClusterConditionReady.IsUnknown(*updated))
}

func TestCheckClusterRecoversLocalWithStaleMCMConditions(t *testing.T) {
	setMCM(t, false, false)
	cluster := newLocalCluster()
	v3.ClusterConditionConnected.True(cluster)
	v3.ClusterConditionReady.Unknown(cluster)
	v3.ClusterConditionReady.Reason(cluster, "ClusterProgressing")
	v3.ClusterConditionProbeSucceeded.Unknown(cluster)
	v3.ClusterConditionControllersRunning.Unknown(cluster)
	c, updated := newLenientConnectedTestChecker(t, cluster)

	require.NoError(t, c.checkCluster(cluster))

	assert.True(t, v3.ClusterConditionReady.IsTrue(cluster), "stale MCM conditions must not leave the local cluster stuck")
	require.NotNil(t, *updated)
	assert.Equal(t, "ClusterReady", v3.ClusterConditionReady.GetReason(*updated))
	assert.Empty(t, v3.ClusterConditionPreBootstrapped.GetStatus(cluster))
	assert.Empty(t, v3.ClusterConditionProbeSucceeded.GetStatus(cluster))
	assert.Empty(t, v3.ClusterConditionControllersRunning.GetStatus(cluster))
}
