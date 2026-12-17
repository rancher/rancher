package rancher

import (
	"fmt"
	"testing"

	apiv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/tokens"
	exttokenstore "github.com/rancher/rancher/pkg/ext/stores/tokens"
	rancherversion "github.com/rancher/rancher/pkg/version"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

func TestLegacyClusterAutoscalerSettingValues(t *testing.T) {
	tests := map[string]struct {
		value      string
		chartMatch bool
		imageMatch bool
	}{
		"registry host": {
			value:      "registry.example.com/rancher/appco-kubernetes-cluster-autoscaler",
			imageMatch: true,
		},
		"registry port": {
			value:      "registry.example.com:5000/rancher/appco-kubernetes-cluster-autoscaler",
			imageMatch: true,
		},
		"chart repository": {
			value:      "oci://registry.example.com/rancher/charts/appco-kubernetes-cluster-autoscaler",
			chartMatch: true,
		},
		"custom repository": {
			value: "oci://registry.example.com/custom/cluster-autoscaler",
		},
		"tagged image": {
			value: "registry.example.com/rancher/appco-kubernetes-cluster-autoscaler:v1",
		},
		"extra path": {
			value: "registry.example.com/rancher/appco-kubernetes-cluster-autoscaler/extra",
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			if got := legacyClusterAutoscalerChartRepositoryRegexp.MatchString(test.value); got != test.chartMatch {
				t.Fatalf("chart match = %v, want %v", got, test.chartMatch)
			}
			if got := legacyClusterAutoscalerImageRegexp.MatchString(test.value); got != test.imageMatch {
				t.Fatalf("image match = %v, want %v", got, test.imageMatch)
			}
		})
	}
}

func TestMigrateLegacyClusterAutoscalerSettings(t *testing.T) {
	originalVersion := rancherversion.Version
	rancherversion.Version = "v1.0.0"
	t.Cleanup(func() {
		rancherversion.Version = originalVersion
	})

	newConfigMapController := func(ctrl *gomock.Controller) (*fake.MockControllerInterface[*corev1.ConfigMap, *corev1.ConfigMapList], *fake.MockCacheInterface[*corev1.ConfigMap]) {
		configMaps := fake.NewMockControllerInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		cache := fake.NewMockCacheInterface[*corev1.ConfigMap](ctrl)
		configMaps.EXPECT().Cache().Return(cache)
		return configMaps, cache
	}

	t.Run("skips a completed migration", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		configMaps, cache := newConfigMapController(ctrl)
		settings := fake.NewMockNonNamespacedControllerInterface[*apiv3.Setting, *apiv3.SettingList](ctrl)
		cache.EXPECT().Get(cattleNamespace, migrateLegacyClusterAutoscalerSettingsConfig).Return(&corev1.ConfigMap{
			Data: map[string]string{legacyClusterAutoscalerSettingsMigratedKey: "true"},
		}, nil)

		require.NoError(t, migrateLegacyClusterAutoscalerSettings(configMaps, settings))
	})

	t.Run("clears legacy settings and records completion", func(t *testing.T) {
		t.Setenv("CATTLE_BASE_CLUSTER_AUTOSCALER_CHART_REPOSITORY", "")
		t.Setenv("CATTLE_BASE_CLUSTER_AUTOSCALER_IMAGE", "")

		ctrl := gomock.NewController(t)
		configMaps, cache := newConfigMapController(ctrl)
		settings := fake.NewMockNonNamespacedControllerInterface[*apiv3.Setting, *apiv3.SettingList](ctrl)
		cache.EXPECT().Get(cattleNamespace, migrateLegacyClusterAutoscalerSettingsConfig).Return(nil, nil)

		chart := &apiv3.Setting{
			ObjectMeta: metav1.ObjectMeta{Name: clusterAutoscalerChartRepository},
			Value:      "oci://registry.example.com/rancher/charts/appco-kubernetes-cluster-autoscaler",
			Source:     "env",
		}
		image := &apiv3.Setting{
			ObjectMeta: metav1.ObjectMeta{Name: clusterAutoscalerImage},
			Value:      "registry.example.com/rancher/appco-kubernetes-cluster-autoscaler",
		}
		settings.EXPECT().Get(clusterAutoscalerChartRepository, metav1.GetOptions{}).Return(chart, nil)
		settings.EXPECT().Update(&apiv3.Setting{
			ObjectMeta: metav1.ObjectMeta{Name: clusterAutoscalerChartRepository},
		})
		settings.EXPECT().Get(clusterAutoscalerImage, metav1.GetOptions{}).Return(image, nil)
		settings.EXPECT().Update(&apiv3.Setting{
			ObjectMeta: metav1.ObjectMeta{Name: clusterAutoscalerImage},
		})
		configMaps.EXPECT().Create(&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      migrateLegacyClusterAutoscalerSettingsConfig,
				Namespace: cattleNamespace,
			},
			Data: map[string]string{legacyClusterAutoscalerSettingsMigratedKey: "true"},
		})

		require.NoError(t, migrateLegacyClusterAutoscalerSettings(configMaps, settings))
	})

	t.Run("retains custom and environment-configured settings", func(t *testing.T) {
		t.Setenv("CATTLE_BASE_CLUSTER_AUTOSCALER_CHART_REPOSITORY", "oci://configured.example.com/charts")
		t.Setenv("CATTLE_BASE_CLUSTER_AUTOSCALER_IMAGE", "")

		ctrl := gomock.NewController(t)
		configMaps, cache := newConfigMapController(ctrl)
		settings := fake.NewMockNonNamespacedControllerInterface[*apiv3.Setting, *apiv3.SettingList](ctrl)
		cache.EXPECT().Get(cattleNamespace, migrateLegacyClusterAutoscalerSettingsConfig).Return(nil, nil)
		settings.EXPECT().Get(clusterAutoscalerImage, metav1.GetOptions{}).Return(&apiv3.Setting{
			ObjectMeta: metav1.ObjectMeta{Name: clusterAutoscalerImage},
			Value:      "registry.example.com/custom/autoscaler",
		}, nil)
		configMaps.EXPECT().Create(gomock.Any())

		require.NoError(t, migrateLegacyClusterAutoscalerSettings(configMaps, settings))
	})

	t.Run("does not record completion when updating a setting fails", func(t *testing.T) {
		t.Setenv("CATTLE_BASE_CLUSTER_AUTOSCALER_CHART_REPOSITORY", "")
		t.Setenv("CATTLE_BASE_CLUSTER_AUTOSCALER_IMAGE", "")

		ctrl := gomock.NewController(t)
		configMaps, cache := newConfigMapController(ctrl)
		settings := fake.NewMockNonNamespacedControllerInterface[*apiv3.Setting, *apiv3.SettingList](ctrl)
		cache.EXPECT().Get(cattleNamespace, migrateLegacyClusterAutoscalerSettingsConfig).Return(nil, nil)
		settings.EXPECT().Get(clusterAutoscalerChartRepository, metav1.GetOptions{}).Return(&apiv3.Setting{
			ObjectMeta: metav1.ObjectMeta{Name: clusterAutoscalerChartRepository},
			Value:      "oci://registry.example.com/rancher/charts/appco-kubernetes-cluster-autoscaler",
		}, nil).AnyTimes()
		settings.EXPECT().Update(gomock.Any()).Return(nil, fmt.Errorf("update failed")).AnyTimes()

		require.Error(t, migrateLegacyClusterAutoscalerSettings(configMaps, settings))
	})
}

func TestForceUpgradeLogout(t *testing.T) {

	const (
		lastMigrationBeforeTarget string = "v2.0.0"
		migrationTarget           string = "v3.0.0"
		lastMigrationBeyondTarget string = "v4.0.0"
	)
	rancherversion.Version = migrationTarget

	commonMigrationSetup := func(
		ctrl *gomock.Controller,
		configmaps *fake.MockCacheInterface[*corev1.ConfigMap],
		v3tokens *fake.MockNonNamespacedControllerInterface[*apiv3.Token, *apiv3.TokenList],
		extDeleter *extDeletionStub,
	) {
		// legacy tokens
		tCache := fake.NewMockNonNamespacedCacheInterface[*apiv3.Token](ctrl)
		v3tokens.EXPECT().Cache().
			Return(tCache)
		tCache.EXPECT().List(labels.SelectorFromSet(labels.Set{tokens.TokenKindLabel: "session"})).
			Return([]*apiv3.Token{
				&apiv3.Token{ObjectMeta: metav1.ObjectMeta{Name: "v3session"}},
			}, nil)
		v3tokens.EXPECT().Delete("v3session", gomock.Any()).
			Return(nil)
	}

	tests := map[string]struct {
		err   error
		setup func(
			ctrl *gomock.Controller,
			configmaps *fake.MockControllerInterface[*corev1.ConfigMap, *corev1.ConfigMapList],
			cmCache *fake.MockCacheInterface[*corev1.ConfigMap],
			tokens *fake.MockNonNamespacedControllerInterface[*apiv3.Token, *apiv3.TokenList],
			extDeleter *extDeletionStub,
		)
		extCount int
	}{
		"config map retrieval error": {
			err: fmt.Errorf("some transient issue"),
			setup: func(
				ctrl *gomock.Controller,
				configmaps *fake.MockControllerInterface[*corev1.ConfigMap, *corev1.ConfigMapList],
				cmCache *fake.MockCacheInterface[*corev1.ConfigMap],
				tokens *fake.MockNonNamespacedControllerInterface[*apiv3.Token, *apiv3.TokenList],
				extDeleter *extDeletionStub,
			) {
				cmCache.EXPECT().Get("cattle-system", "forceupgradelogout").
					Return(nil, fmt.Errorf("some transient issue"))
			},
		},
		"no migration for last migration >= target version": {
			setup: func(
				ctrl *gomock.Controller,
				configmaps *fake.MockControllerInterface[*corev1.ConfigMap, *corev1.ConfigMapList],
				cmCache *fake.MockCacheInterface[*corev1.ConfigMap],
				tokens *fake.MockNonNamespacedControllerInterface[*apiv3.Token, *apiv3.TokenList],
				extDeleter *extDeletionStub,
			) {
				cmCache.EXPECT().Get(cattleNamespace, forceUpgradeLogoutConfig).
					Return(&corev1.ConfigMap{
						Data: map[string]string{
							rancherVersionKey: lastMigrationBeyondTarget,
						},
					}, nil)
			},
		},
		"no migration for last migration == target version": {
			setup: func(
				ctrl *gomock.Controller,
				configmaps *fake.MockControllerInterface[*corev1.ConfigMap, *corev1.ConfigMapList],
				cmCache *fake.MockCacheInterface[*corev1.ConfigMap],
				tokens *fake.MockNonNamespacedControllerInterface[*apiv3.Token, *apiv3.TokenList],
				extDeleter *extDeletionStub,
			) {
				cmCache.EXPECT().Get(cattleNamespace, forceUpgradeLogoutConfig).
					Return(&corev1.ConfigMap{
						Data: map[string]string{
							rancherVersionKey: migrationTarget,
						},
					}, nil)
			},
		},
		"migration triggered for last migration <= target version": {
			extCount: 1,
			setup: func(
				ctrl *gomock.Controller,
				configmaps *fake.MockControllerInterface[*corev1.ConfigMap, *corev1.ConfigMapList],
				cmCache *fake.MockCacheInterface[*corev1.ConfigMap],
				tokens *fake.MockNonNamespacedControllerInterface[*apiv3.Token, *apiv3.TokenList],
				extDeleter *extDeletionStub,
			) {
				cmCache.EXPECT().Get(cattleNamespace, forceUpgradeLogoutConfig).
					Return(&corev1.ConfigMap{
						Data: map[string]string{
							rancherVersionKey: lastMigrationBeforeTarget,
						},
					}, nil)

				commonMigrationSetup(ctrl, cmCache, tokens, extDeleter)

				configmaps.EXPECT().Create(&corev1.ConfigMap{
					Data: map[string]string{
						rancherVersionKey: migrationTarget,
					},
				})
			},
		},
		"migration triggered when config map not present": {
			extCount: 1,
			setup: func(
				ctrl *gomock.Controller,
				configmaps *fake.MockControllerInterface[*corev1.ConfigMap, *corev1.ConfigMapList],
				cmCache *fake.MockCacheInterface[*corev1.ConfigMap],
				tokens *fake.MockNonNamespacedControllerInterface[*apiv3.Token, *apiv3.TokenList],
				extDeleter *extDeletionStub,
			) {
				cmCache.EXPECT().Get(cattleNamespace, forceUpgradeLogoutConfig).Return(nil, nil)

				commonMigrationSetup(ctrl, cmCache, tokens, extDeleter)

				configmaps.EXPECT().Create(&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name:      forceUpgradeLogoutConfig,
						Namespace: cattleNamespace,
					},
					Data: map[string]string{
						rancherVersionKey: migrationTarget,
					},
				})
			},
		},
		"migration triggered when no last migration available": {
			extCount: 1,
			setup: func(
				ctrl *gomock.Controller,
				configmaps *fake.MockControllerInterface[*corev1.ConfigMap, *corev1.ConfigMapList],
				cmCache *fake.MockCacheInterface[*corev1.ConfigMap],
				tokens *fake.MockNonNamespacedControllerInterface[*apiv3.Token, *apiv3.TokenList],
				extDeleter *extDeletionStub,
			) {
				cmCache.EXPECT().Get(cattleNamespace, forceUpgradeLogoutConfig).
					Return(&corev1.ConfigMap{Data: map[string]string{}}, nil)

				commonMigrationSetup(ctrl, cmCache, tokens, extDeleter)

				configmaps.EXPECT().Create(&corev1.ConfigMap{
					Data: map[string]string{
						rancherVersionKey: migrationTarget,
					},
				})
			},
		},
		"migration ignores ext bulk deletion errors": {
			extCount: 1,
			setup: func(
				ctrl *gomock.Controller,
				configmaps *fake.MockControllerInterface[*corev1.ConfigMap, *corev1.ConfigMapList],
				cmCache *fake.MockCacheInterface[*corev1.ConfigMap],
				tokens *fake.MockNonNamespacedControllerInterface[*apiv3.Token, *apiv3.TokenList],
				extDeleter *extDeletionStub,
			) {
				cmCache.EXPECT().Get(cattleNamespace, forceUpgradeLogoutConfig).
					Return(&corev1.ConfigMap{Data: map[string]string{}}, nil)

				commonMigrationSetup(ctrl, cmCache, tokens, extDeleter)
				extDeleter.err = fmt.Errorf("some error")

				configmaps.EXPECT().Create(&corev1.ConfigMap{
					Data: map[string]string{
						rancherVersionKey: migrationTarget,
					},
				})
			},
		},
	}

	for name, spec := range tests {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			configmaps := fake.NewMockControllerInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
			cmCache := fake.NewMockCacheInterface[*corev1.ConfigMap](ctrl)
			configmaps.EXPECT().Cache().Return(cmCache)

			tokens := fake.NewMockNonNamespacedControllerInterface[*apiv3.Token, *apiv3.TokenList](ctrl)

			eDeleter := &extDeletionStub{t: t}

			if spec.setup != nil {
				spec.setup(ctrl, configmaps, cmCache, tokens, eDeleter)
			}

			err := forceUpgradeLogout(configmaps, tokens, eDeleter, migrationTarget)

			require.Equal(t, eDeleter.count, spec.extCount)
			if spec.err != nil {
				require.Error(t, err)
				assert.Contains(t, err.Error(), spec.err.Error())
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// extDeletionStub implements [tokenCollectionDeleter]
type extDeletionStub struct {
	count int
	t     *testing.T
	err   error
}

func (e *extDeletionStub) DeleteCollection(options *metav1.ListOptions) error {
	require.Equal(e.t, options, &metav1.ListOptions{
		LabelSelector: labels.Set{
			exttokenstore.KindLabel: exttokenstore.KindSession,
		}.AsSelector().String(),
	})
	e.count = e.count + 1
	return e.err
}

func TestMigrateUserNamespaceSystemAnnotation(t *testing.T) {
	originalVersion := rancherversion.Version
	rancherversion.Version = "v1.0.0"
	t.Cleanup(func() {
		rancherversion.Version = originalVersion
	})

	type mocks struct {
		configMaps *fake.MockControllerInterface[*corev1.ConfigMap, *corev1.ConfigMapList]
		cmCache    *fake.MockCacheInterface[*corev1.ConfigMap]
		users      *fake.MockNonNamespacedControllerInterface[*apiv3.User, *apiv3.UserList]
		namespaces *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList]
	}
	newMocks := func(t *testing.T) mocks {
		ctrl := gomock.NewController(t)
		m := mocks{
			configMaps: fake.NewMockControllerInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl),
			cmCache:    fake.NewMockCacheInterface[*corev1.ConfigMap](ctrl),
			users:      fake.NewMockNonNamespacedControllerInterface[*apiv3.User, *apiv3.UserList](ctrl),
			namespaces: fake.NewMockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList](ctrl),
		}
		m.configMaps.EXPECT().Cache().Return(m.cmCache)
		return m
	}
	userList := func(names ...string) *apiv3.UserList {
		list := &apiv3.UserList{}
		for _, name := range names {
			list.Items = append(list.Items, apiv3.User{ObjectMeta: metav1.ObjectMeta{Name: name}})
		}
		return list
	}
	namespace := func(name string, annotations map[string]string, phase corev1.NamespacePhase) corev1.Namespace {
		return corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: annotations},
			Status:     corev1.NamespaceStatus{Phase: phase},
		}
	}
	completedConfigMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      migrateUserNamespaceSystemAnnotationConfig,
			Namespace: cattleNamespace,
		},
		Data: map[string]string{userNamespaceSystemAnnotationMigratedKey: "true"},
	}

	t.Run("skips a completed migration", func(t *testing.T) {
		m := newMocks(t)
		m.cmCache.EXPECT().Get(cattleNamespace, migrateUserNamespaceSystemAnnotationConfig).Return(completedConfigMap.DeepCopy(), nil)
		// no List/Update expectations: gomock fails the test if users or namespaces are touched

		require.NoError(t, migrateUserNamespaceSystemAnnotation(m.configMaps, m.users, m.namespaces))
	})

	t.Run("annotates only non-terminating, unannotated user namespaces", func(t *testing.T) {
		m := newMocks(t)
		m.cmCache.EXPECT().Get(cattleNamespace, migrateUserNamespaceSystemAnnotationConfig).Return(nil, nil)
		m.users.EXPECT().List(metav1.ListOptions{}).Return(userList("u-backfill", "u-terminating", "u-annotated", "user-abcde", "u-gone"), nil)

		backfill := namespace("u-backfill", map[string]string{"keep": "me"}, corev1.NamespaceActive)
		noAnnotations := namespace("user-abcde", nil, corev1.NamespaceActive)
		m.namespaces.EXPECT().List(metav1.ListOptions{}).Return(&corev1.NamespaceList{Items: []corev1.Namespace{
			backfill,
			noAnnotations,
			namespace("u-gone", nil, corev1.NamespaceActive),
			namespace("u-terminating", nil, corev1.NamespaceTerminating),
			namespace("u-annotated", map[string]string{systemNamespaceAnnotation: "true"}, corev1.NamespaceActive),
			namespace("u-custom-app", nil, corev1.NamespaceActive),
			namespace("default", nil, corev1.NamespaceActive),
		}}, nil)

		m.namespaces.EXPECT().Get("u-backfill", metav1.GetOptions{}).Return(backfill.DeepCopy(), nil)
		m.namespaces.EXPECT().Update(&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "u-backfill", Annotations: map[string]string{"keep": "me", systemNamespaceAnnotation: "true"}},
			Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		}).Return(nil, nil)
		m.namespaces.EXPECT().Get("user-abcde", metav1.GetOptions{}).Return(noAnnotations.DeepCopy(), nil)
		m.namespaces.EXPECT().Update(&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "user-abcde", Annotations: map[string]string{systemNamespaceAnnotation: "true"}},
			Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		}).Return(nil, nil)
		// deleted between List and Get: skipped without error
		m.namespaces.EXPECT().Get("u-gone", metav1.GetOptions{}).Return(nil, apierrors.NewNotFound(corev1.Resource("namespaces"), "u-gone"))

		m.configMaps.EXPECT().Create(completedConfigMap.DeepCopy()).Return(nil, nil)

		require.NoError(t, migrateUserNamespaceSystemAnnotation(m.configMaps, m.users, m.namespaces))
	})

	t.Run("retries on conflict and re-checks the latest namespace", func(t *testing.T) {
		m := newMocks(t)
		m.cmCache.EXPECT().Get(cattleNamespace, migrateUserNamespaceSystemAnnotationConfig).Return(nil, nil)
		m.users.EXPECT().List(metav1.ListOptions{}).Return(userList("u-conflict"), nil)
		ns := namespace("u-conflict", nil, corev1.NamespaceActive)
		m.namespaces.EXPECT().List(metav1.ListOptions{}).Return(&corev1.NamespaceList{Items: []corev1.Namespace{ns}}, nil)

		gomock.InOrder(
			m.namespaces.EXPECT().Get("u-conflict", metav1.GetOptions{}).Return(ns.DeepCopy(), nil),
			m.namespaces.EXPECT().Update(gomock.Any()).Return(nil, apierrors.NewConflict(corev1.Resource("namespaces"), "u-conflict", fmt.Errorf("conflict"))),
			// someone else annotated it in the meantime: no further update
			m.namespaces.EXPECT().Get("u-conflict", metav1.GetOptions{}).Return(&corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{Name: "u-conflict", Annotations: map[string]string{systemNamespaceAnnotation: "true"}},
			}, nil),
		)
		m.configMaps.EXPECT().Create(completedConfigMap.DeepCopy()).Return(nil, nil)

		require.NoError(t, migrateUserNamespaceSystemAnnotation(m.configMaps, m.users, m.namespaces))
	})

	t.Run("does not record completion when updating a namespace fails", func(t *testing.T) {
		m := newMocks(t)
		m.cmCache.EXPECT().Get(cattleNamespace, migrateUserNamespaceSystemAnnotationConfig).Return(nil, nil)
		m.users.EXPECT().List(metav1.ListOptions{}).Return(userList("u-fail"), nil)
		ns := namespace("u-fail", nil, corev1.NamespaceActive)
		m.namespaces.EXPECT().List(metav1.ListOptions{}).Return(&corev1.NamespaceList{Items: []corev1.Namespace{ns}}, nil)
		m.namespaces.EXPECT().Get("u-fail", metav1.GetOptions{}).Return(ns.DeepCopy(), nil)
		m.namespaces.EXPECT().Update(gomock.Any()).Return(nil, fmt.Errorf("boom"))

		assert.ErrorContains(t, migrateUserNamespaceSystemAnnotation(m.configMaps, m.users, m.namespaces), "boom")
	})
}
