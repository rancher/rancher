package webhookchart

import (
	"errors"
	"testing"
	"time"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/controllers/dashboard/chart"
	chartfake "github.com/rancher/rancher/pkg/controllers/dashboard/chart/fake"
	"github.com/rancher/rancher/pkg/features"
	"github.com/rancher/rancher/pkg/namespace"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/rancher/wrangler/v3/pkg/relatedresource"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	testChartVersion = "2.17.0"

	priorityClassName = "rancher-critical"
	priorityConfig    = &v1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: chart.CustomValueMapName, Namespace: namespace.System},
		Data:       map[string]string{"priorityClassName": priorityClassName},
	}

	localCluster = &v3.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "local"},
	}

	originalWebhookVersion                   = settings.RancherWebhookVersion.Get()
	originalSystemDefaultRegistry            = settings.SystemDefaultRegistry.Get()
	originalSystemDefaultRegistryPullSecrets = settings.SystemDefaultRegistryPullSecrets.Get()
	originalMCM                              = features.MCM.Enabled()
	originalMCMAgent                         = features.MCMAgent.Enabled()
)

type testMocks struct {
	manager      *chartfake.MockManager
	configCache  *fake.MockCacheInterface[*v1.ConfigMap]
	clusterCache *fake.MockNonNamespacedCacheInterface[*v3.Cluster]
	clusters     *fake.MockNonNamespacedControllerInterface[*v3.Cluster, *v3.ClusterList]
}

func (m *testMocks) Handler() *handler {
	return &handler{
		manager:      m.manager,
		chartsConfig: chart.RancherConfigGetter{ConfigCache: m.configCache},
		clusterCache: m.clusterCache,
		clusters:     m.clusters,
		version:      testChartVersion,

		imageRepository: "rancher/rancher-webhook",
	}
}

func newTestMocks(t *testing.T) testMocks {
	t.Helper()
	_ = settings.RancherWebhookVersion.Set(originalWebhookVersion)
	_ = settings.SystemDefaultRegistry.Set(originalSystemDefaultRegistry)
	_ = settings.SystemDefaultRegistryPullSecrets.Set(originalSystemDefaultRegistryPullSecrets)
	features.MCM.Set(originalMCM)
	features.MCMAgent.Set(originalMCMAgent)
	t.Cleanup(func() {
		_ = settings.RancherWebhookVersion.Set(originalWebhookVersion)
		_ = settings.SystemDefaultRegistry.Set(originalSystemDefaultRegistry)
		_ = settings.SystemDefaultRegistryPullSecrets.Set(originalSystemDefaultRegistryPullSecrets)
		features.MCM.Set(originalMCM)
		features.MCMAgent.Set(originalMCMAgent)
	})

	ctrl := gomock.NewController(t)
	return testMocks{
		manager:      chartfake.NewMockManager(ctrl),
		configCache:  fake.NewMockCacheInterface[*v1.ConfigMap](ctrl),
		clusterCache: fake.NewMockNonNamespacedCacheInterface[*v3.Cluster](ctrl),
		clusters:     fake.NewMockNonNamespacedControllerInterface[*v3.Cluster, *v3.ClusterList](ctrl),
	}
}

func TestOnCluster_IgnoresOtherClusters(t *testing.T) {
	mocks := newTestMocks(t)
	h := mocks.Handler()

	// No expectations set on manager/configCache/clusterCache/clusters: any call fails the test.
	_, err := h.onCluster("", &v3.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c-m-1234"}})
	require.NoError(t, err)
	_, err = h.onCluster("", nil)
	require.NoError(t, err)
	_, err = h.onCluster("", &v3.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "local", DeletionTimestamp: &metav1.Time{Time: time.Now()}}})
	require.NoError(t, err)
}

func TestOnRepo_BasicInstall(t *testing.T) {
	mocks := newTestMocks(t)
	_ = settings.SystemDefaultRegistry.Set("")
	features.MCM.Set(true)
	features.MCMAgent.Set(false)

	mocks.configCache.EXPECT().Get(namespace.System, chart.CustomValueMapName).
		Return(priorityConfig, nil).AnyTimes()
	mocks.clusterCache.EXPECT().Get("local").Return(localCluster, nil).Times(2)
	mocks.clusters.EXPECT().UpdateStatus(gomock.Any()).Return(localCluster, nil).Times(1)

	expected := map[string]interface{}{
		"global": map[string]interface{}{
			"cattle": map[string]interface{}{
				"systemDefaultRegistry": "",
				"imagePullSecrets":      ([]string)(nil),
			},
		},
		"capi":                nil,
		"mcm":                 map[string]interface{}{"enabled": true},
		"priorityClassName":   priorityClassName,
		"replicaCount":        1,
		"tolerations":         []interface{}{},
		"affinity":            nil,
		"resources":           map[string]interface{}{},
		"podDisruptionBudget": map[string]interface{}{"enabled": false},
	}
	mocks.manager.EXPECT().EnsureEmbedded(
		namespace.System,
		chart.WebhookChartName,
		chart.WebhookChartName,
		testChartVersion,
		expected,
		true,
		"",
	).Return(nil)

	h := mocks.Handler()
	_, err := h.onCluster("", localCluster)
	require.NoError(t, err)
}

func TestOnRepo_RegistryOverride(t *testing.T) {
	mocks := newTestMocks(t)
	_ = settings.SystemDefaultRegistry.Set("registry.example.com")
	features.MCM.Set(false)
	features.MCMAgent.Set(false)

	mocks.configCache.EXPECT().Get(namespace.System, chart.CustomValueMapName).
		Return(nil, apierrors.NewNotFound(schema.GroupResource{Group: "", Resource: "configmaps"}, chart.CustomValueMapName)).
		AnyTimes()
	mocks.clusterCache.EXPECT().Get("local").Return(localCluster, nil).Times(2)
	mocks.clusters.EXPECT().UpdateStatus(gomock.Any()).Return(localCluster, nil).Times(1)

	mocks.manager.EXPECT().EnsureEmbedded(
		namespace.System,
		chart.WebhookChartName,
		chart.WebhookChartName,
		gomock.Any(),
		gomock.Any(),
		true,
		"my.registry.io/"+settings.ShellImage.Get(),
	).DoAndReturn(func(_, _, _, _ string, values map[string]interface{}, _ bool, _ string) error {
		global, ok := values["global"].(map[string]interface{})
		require.True(t, ok, "expected global values map")
		cattle, ok := global["cattle"].(map[string]interface{})
		require.True(t, ok, "expected global.cattle values map")
		require.Equal(t, "", cattle["systemDefaultRegistry"],
			"systemDefaultRegistry should be blanked to avoid double-prefixing when registryOverride is set")

		image, ok := values["image"].(map[string]interface{})
		require.True(t, ok, "expected image values map")
		require.Equal(t, "my.registry.io/rancher/rancher-webhook", image["repository"])
		return nil
	})

	h := mocks.Handler()
	h.registryOverride = "my.registry.io"
	_, err := h.onCluster("", localCluster)
	require.NoError(t, err)
}

func TestOnRepo_WebhookDeploymentCustomizationApplied(t *testing.T) {
	mocks := newTestMocks(t)
	features.MCM.Set(true)
	features.MCMAgent.Set(false)

	replicas := int32(3)
	customized := &v3.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "local"},
		Spec: v3.ClusterSpec{
			ClusterSpecBase: v3.ClusterSpecBase{
				WebhookDeploymentCustomization: &v3.WebhookDeploymentCustomization{
					ReplicaCount: &replicas,
				},
			},
		},
	}

	mocks.configCache.EXPECT().Get(namespace.System, chart.CustomValueMapName).
		Return(nil, apierrors.NewNotFound(schema.GroupResource{Group: "", Resource: "configmaps"}, chart.CustomValueMapName)).
		AnyTimes()
	mocks.clusterCache.EXPECT().Get("local").Return(customized, nil).Times(2)
	mocks.clusters.EXPECT().UpdateStatus(gomock.Any()).DoAndReturn(func(c *v3.Cluster) (*v3.Cluster, error) {
		require.NotNil(t, c.Status.AppliedWebhookDeploymentCustomization,
			"applied customization status should be populated from spec")
		require.Equal(t, replicas, *c.Status.AppliedWebhookDeploymentCustomization.ReplicaCount)
		return c, nil
	}).Times(1)

	mocks.manager.EXPECT().EnsureEmbedded(
		namespace.System, chart.WebhookChartName, chart.WebhookChartName, gomock.Any(), gomock.Any(), true, "",
	).DoAndReturn(func(_, _, _, _ string, values map[string]interface{}, _ bool, _ string) error {
		require.Equal(t, int32(3), values["replicaCount"],
			"WebhookDeploymentCustomization.ReplicaCount should override the chart default")
		return nil
	})

	h := mocks.Handler()
	_, err := h.onCluster("", localCluster)
	require.NoError(t, err)
}

func TestOnRepo_ConfigMapValuesWinOverWebhookDeploymentCustomization(t *testing.T) {
	mocks := newTestMocks(t)
	features.MCM.Set(true)
	features.MCMAgent.Set(false)

	replicas := int32(3)
	customized := &v3.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "local"},
		Spec: v3.ClusterSpec{
			ClusterSpecBase: v3.ClusterSpecBase{
				WebhookDeploymentCustomization: &v3.WebhookDeploymentCustomization{
					ReplicaCount: &replicas,
				},
			},
		},
	}
	overrideConfig := &v1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: chart.CustomValueMapName, Namespace: namespace.System},
		Data:       map[string]string{chart.WebhookChartName: "replicaCount: 7\n"},
	}

	mocks.configCache.EXPECT().Get(namespace.System, chart.CustomValueMapName).
		Return(overrideConfig, nil).AnyTimes()
	mocks.clusterCache.EXPECT().Get("local").Return(customized, nil).Times(2)
	mocks.clusters.EXPECT().UpdateStatus(gomock.Any()).Return(customized, nil).Times(1)

	mocks.manager.EXPECT().EnsureEmbedded(
		namespace.System, chart.WebhookChartName, chart.WebhookChartName, gomock.Any(), gomock.Any(), true, "",
	).DoAndReturn(func(_, _, _, _ string, values map[string]interface{}, _ bool, _ string) error {
		// the rancher-config ConfigMap is merged in last, so it must win over both the chart
		// default and the WebhookDeploymentCustomization value.
		require.Equal(t, float64(7), values["replicaCount"])
		return nil
	})

	h := mocks.Handler()
	_, err := h.onCluster("", localCluster)
	require.NoError(t, err)
}

func TestOnRepo_PriorityClassNotFoundIsNotFatal(t *testing.T) {
	mocks := newTestMocks(t)
	features.MCM.Set(true)
	features.MCMAgent.Set(false)

	mocks.configCache.EXPECT().Get(namespace.System, chart.CustomValueMapName).
		Return(nil, apierrors.NewNotFound(schema.GroupResource{Group: "", Resource: "configmaps"}, chart.CustomValueMapName)).
		AnyTimes()
	mocks.clusterCache.EXPECT().Get("local").Return(localCluster, nil).Times(2)
	mocks.clusters.EXPECT().UpdateStatus(gomock.Any()).Return(localCluster, nil).Times(1)

	mocks.manager.EXPECT().EnsureEmbedded(
		namespace.System, chart.WebhookChartName, chart.WebhookChartName, gomock.Any(), gomock.Any(), true, "",
	).DoAndReturn(func(_, _, _, _ string, values map[string]interface{}, _ bool, _ string) error {
		_, ok := values["priorityClassName"]
		require.False(t, ok, "priorityClassName should be absent, not zero-valued, when the ConfigMap lookup 404s")
		return nil
	})

	h := mocks.Handler()
	_, err := h.onCluster("", localCluster)
	require.NoError(t, err)
}

func TestRelatedConfigMaps(t *testing.T) {
	cm := func(ns, name string) *v1.ConfigMap {
		return &v1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	}
	keys, err := relatedConfigMaps("", "", cm(namespace.System, settings.ConfigMapName.Get()))
	require.NoError(t, err)
	require.Equal(t, []relatedresource.Key{{Name: "local"}}, keys)

	keys, err = relatedConfigMaps("", "", cm(namespace.System, chart.CustomValueMapName))
	require.NoError(t, err)
	require.Equal(t, []relatedresource.Key{{Name: "local"}}, keys)

	keys, err = relatedConfigMaps("", "", cm("other", settings.ConfigMapName.Get()))
	require.NoError(t, err)
	require.Empty(t, keys)
}

// TestOnCluster_DownstreamSkipsAppliedStatus: in the cluster agent the customization comes from the rancher-config
// ConfigMap, the status of the local Cluster is not touched.
func TestOnCluster_DownstreamSkipsAppliedStatus(t *testing.T) {
	m := newTestMocks(t)
	features.MCMAgent.Set(true)
	m.clusterCache.EXPECT().Get("local").Return(localCluster, nil).AnyTimes()
	m.configCache.EXPECT().Get(gomock.Any(), gomock.Any()).Return(nil, apierrors.NewNotFound(schema.GroupResource{}, "")).AnyTimes()
	m.manager.EXPECT().EnsureEmbedded(namespace.System, chart.WebhookChartName, chart.WebhookChartName, testChartVersion, gomock.Any(), true, "").Return(nil)
	// no UpdateStatus expected: gomock fails on an unexpected call
	_, err := m.Handler().onCluster("", localCluster)
	require.NoError(t, err)
}

func TestOnRepo_EnsureErrorIsPropagated(t *testing.T) {
	mocks := newTestMocks(t)
	features.MCM.Set(true)
	features.MCMAgent.Set(false)

	mocks.configCache.EXPECT().Get(namespace.System, chart.CustomValueMapName).
		Return(priorityConfig, nil).AnyTimes()
	mocks.clusterCache.EXPECT().Get("local").Return(localCluster, nil).AnyTimes()
	mocks.manager.EXPECT().EnsureEmbedded(
		namespace.System, chart.WebhookChartName, chart.WebhookChartName, gomock.Any(), gomock.Any(), true, "",
	).Return(errors.New("ensure failed"))

	h := mocks.Handler()
	_, err := h.onCluster("", localCluster)
	require.Error(t, err)
}

func TestOnRepo_UpdateAppliedCustomizationErrorDoesNotFailInstall(t *testing.T) {
	mocks := newTestMocks(t)
	features.MCM.Set(true)
	features.MCMAgent.Set(false)

	mocks.configCache.EXPECT().Get(namespace.System, chart.CustomValueMapName).
		Return(priorityConfig, nil).AnyTimes()
	mocks.clusterCache.EXPECT().Get("local").Return(localCluster, nil).Times(2)
	mocks.clusters.EXPECT().UpdateStatus(gomock.Any()).
		Return(nil, errors.New("boom")).Times(1)
	mocks.manager.EXPECT().EnsureEmbedded(
		namespace.System, chart.WebhookChartName, chart.WebhookChartName, gomock.Any(), gomock.Any(), true, "",
	).Return(nil)

	h := mocks.Handler()
	// Status update failure is logged, not returned — chart install already succeeded.
	_, err := h.onCluster("", localCluster)
	require.NoError(t, err)
}

func TestOnRepo_ImagePullSecrets(t *testing.T) {
	tests := []struct {
		name             string
		registry         string
		pullSecrets      string
		registryOverride string
		wantPullSecrets  []string
	}{
		{
			name:            "no registry and no pull secrets",
			wantPullSecrets: nil,
		},
		{
			name:            "pull secrets ignored without a system default registry",
			pullSecrets:     "pull-secret-a",
			wantPullSecrets: nil,
		},
		{
			name:            "registry without pull secrets",
			registry:        "registry.example.com",
			wantPullSecrets: nil,
		},
		{
			name:            "single pull secret",
			registry:        "registry.example.com",
			pullSecrets:     "pull-secret-a",
			wantPullSecrets: []string{"pull-secret-a"},
		},
		{
			name:            "multiple pull secrets are trimmed and empty entries dropped",
			registry:        "registry.example.com",
			pullSecrets:     " pull-secret-a, ,pull-secret-b ",
			wantPullSecrets: []string{"pull-secret-a", "pull-secret-b"},
		},
		{
			name:             "pull secrets still set when registryOverride is in effect",
			registry:         "registry.example.com",
			pullSecrets:      "pull-secret-a",
			registryOverride: "my.registry.io",
			wantPullSecrets:  []string{"pull-secret-a"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mocks := newTestMocks(t)
			_ = settings.SystemDefaultRegistry.Set(tt.registry)
			_ = settings.SystemDefaultRegistryPullSecrets.Set(tt.pullSecrets)
			features.MCM.Set(true)
			features.MCMAgent.Set(false)

			mocks.configCache.EXPECT().Get(namespace.System, chart.CustomValueMapName).
				Return(nil, apierrors.NewNotFound(schema.GroupResource{Group: "", Resource: "configmaps"}, chart.CustomValueMapName)).
				AnyTimes()
			mocks.clusterCache.EXPECT().Get("local").Return(localCluster, nil).Times(2)
			mocks.clusters.EXPECT().UpdateStatus(gomock.Any()).Return(localCluster, nil).Times(1)

			mocks.manager.EXPECT().EnsureEmbedded(
				namespace.System, chart.WebhookChartName, chart.WebhookChartName, gomock.Any(), gomock.Any(), true, gomock.Any(),
			).DoAndReturn(func(_, _, _, _ string, values map[string]interface{}, _ bool, _ string) error {
				global, ok := values["global"].(map[string]interface{})
				require.True(t, ok, "expected global values map")
				cattle, ok := global["cattle"].(map[string]interface{})
				require.True(t, ok, "expected global.cattle values map")
				require.Contains(t, cattle, "imagePullSecrets",
					"imagePullSecrets should always be set so stale values are cleared on upgrade")
				require.Equal(t, tt.wantPullSecrets, cattle["imagePullSecrets"])
				return nil
			})

			h := mocks.Handler()
			h.registryOverride = tt.registryOverride
			_, err := h.onCluster("", localCluster)
			require.NoError(t, err)
		})
	}
}

func TestOnCluster_Install_ImageComesFromTheChart(t *testing.T) {
	// The image is not part of the values Rancher passes on the server: it is in the chart. Values of this version would
	// otherwise stay in the release when rolling back to an older Rancher. Downstream only the repository is passed, to
	// replace the one an older build left in the release; never the tag.
	for _, agent := range []bool{false, true} {
		mocks := newTestMocks(t)
		_ = settings.SystemDefaultRegistry.Set("")
		features.MCMAgent.Set(agent)
		mocks.configCache.EXPECT().Get(namespace.System, chart.CustomValueMapName).Return(nil, apierrors.NewNotFound(schema.GroupResource{}, "x")).AnyTimes()
		mocks.clusterCache.EXPECT().Get("local").Return(localCluster, nil).AnyTimes()
		mocks.clusters.EXPECT().UpdateStatus(gomock.Any()).Return(localCluster, nil).AnyTimes()
		mocks.manager.EXPECT().EnsureEmbedded(namespace.System, chart.WebhookChartName, chart.WebhookChartName, testChartVersion, gomock.Any(), true, "").
			DoAndReturn(func(_, _, _, _ string, values map[string]interface{}, _ bool, _ string) error {
				if agent {
					require.Equal(t, map[string]interface{}{"repository": "rancher/rancher-webhook"}, values["image"])
				} else {
					require.NotContains(t, values, "image")
				}
				return nil
			})
		_, err := mocks.Handler().onCluster("", localCluster)
		require.NoError(t, err)
	}
}

func TestRelatedSettings(t *testing.T) {
	tests := []struct {
		name    string
		obj     runtime.Object
		wantKey bool
	}{
		{name: "watched setting: system-default-registry", obj: &v3.Setting{ObjectMeta: metav1.ObjectMeta{Name: settings.SystemDefaultRegistry.Name}}, wantKey: true},
		{name: "watched setting: system-default-registry-pull-secrets", obj: &v3.Setting{ObjectMeta: metav1.ObjectMeta{Name: settings.SystemDefaultRegistryPullSecrets.Name}}, wantKey: true},
		{name: "unwatched setting", obj: &v3.Setting{ObjectMeta: metav1.ObjectMeta{Name: "some-other-setting"}}, wantKey: false},
		{name: "non-setting object", obj: &v3.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "local"}}, wantKey: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			keys, err := relatedSettings("", "", tt.obj)
			require.NoError(t, err)
			if tt.wantKey {
				require.Equal(t, []relatedresource.Key{{Name: "local"}}, keys)
			} else {
				require.Nil(t, keys)
			}
		})
	}
}

func TestRelatedFeatures(t *testing.T) {
	keys, err := relatedFeatures("", "", &v3.Feature{ObjectMeta: metav1.ObjectMeta{Name: "mcm"}})
	require.NoError(t, err)
	require.Equal(t, []relatedresource.Key{{Name: "local"}}, keys)

	keys, err = relatedFeatures("", "", &v3.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "local"}})
	require.NoError(t, err)
	require.Nil(t, keys)
}
