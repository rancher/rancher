package planner

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rancher/channelserver/pkg/model"
	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	provv1 "github.com/rancher/rancher/pkg/apis/provisioning.cattle.io/v1"
	rkev1 "github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1"
	"github.com/rancher/rancher/pkg/capr"
	caprplanner "github.com/rancher/rancher/pkg/capr/planner"
	capicontrollers "github.com/rancher/rancher/pkg/generated/controllers/cluster.x-k8s.io/v1beta2"
	mgmtcontrollers "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	provcontrollers "github.com/rancher/rancher/pkg/generated/controllers/provisioning.cattle.io/v1"
	rkecontrollers "github.com/rancher/rancher/pkg/generated/controllers/rke.cattle.io/v1"
	planv1alpha1 "github.com/rancher/rancher/pkg/plan/api/plan.cattle.io/v1alpha1"
	"github.com/rancher/rancher/pkg/wrangler"
	corecontrollers "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
	wfake "github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/rancher/wrangler/v3/pkg/genericcondition"
	"github.com/rancher/wrangler/v3/pkg/relatedresource"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	capi "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func TestMachineSelectorFileSourceIndexer(t *testing.T) {
	tests := []struct {
		name         string
		controlPlane *rkev1.RKEControlPlane
		want         []string
	}{
		{
			name: "indexes secret and configmap sources across entries",
			controlPlane: &rkev1.RKEControlPlane{
				ObjectMeta: metav1.ObjectMeta{Namespace: "fleet-default"},
				Spec: rkev1.RKEControlPlaneSpec{ClusterConfiguration: rkev1.ClusterConfiguration{
					MachineSelectorFiles: []rkev1.RKEProvisioningFiles{
						{FileSources: []rkev1.ProvisioningFileSource{
							{Secret: rkev1.K8sObjectFileSource{Name: "credentials"}, ConfigMap: rkev1.K8sObjectFileSource{Name: "settings"}},
							{}, // Empty source names are skipped.
						}},
						{FileSources: []rkev1.ProvisioningFileSource{
							{Secret: rkev1.K8sObjectFileSource{Name: "other"}},
						}},
					},
				}},
			},
			want: []string{
				"secret/fleet-default/credentials",
				"configmap/fleet-default/settings",
				"secret/fleet-default/other",
			},
		},
		{
			name: "no machine selector files",
			controlPlane: &rkev1.RKEControlPlane{
				ObjectMeta: metav1.ObjectMeta{Namespace: "fleet-default"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := machineSelectorFileSourceIndexer(tt.controlPlane)
			assert.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

type testControlPlaneCache struct {
	rkecontrollers.RKEControlPlaneCache
	indexName string
	key       string
	results   []*rkev1.RKEControlPlane
	err       error
}

func (c *testControlPlaneCache) GetByIndex(indexName, key string) ([]*rkev1.RKEControlPlane, error) {
	c.indexName, c.key = indexName, key
	return c.results, c.err
}

func TestResolvePlannerKeys(t *testing.T) {
	referencingControlPlanes := []*rkev1.RKEControlPlane{
		{ObjectMeta: metav1.ObjectMeta{Namespace: "fleet-default", Name: "referencing-a"}},
		{ObjectMeta: metav1.ObjectMeta{Namespace: "fleet-default", Name: "referencing-b"}},
	}

	t.Run("secret includes cluster label, name list, and references", func(t *testing.T) {
		cache := &testControlPlaneCache{results: referencingControlPlanes}
		h := &handler{controlPlaneCache: cache}
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Namespace: "fleet-default",
			Name:      "shared",
			Labels:    map[string]string{capr.ClusterNameLabel: "label-cluster"},
			Annotations: map[string]string{
				capr.AuthorizedObjectAnnotation: "named-a, named-b ",
			},
		}}

		got, err := h.resolvePlannerKeys(secret.Namespace, secret.Name, secret)
		assert.NoError(t, err)
		assert.Equal(t, []relatedresource.Key{
			{Namespace: "fleet-default", Name: "label-cluster"},
			{Namespace: "fleet-default", Name: "named-a"},
			{Namespace: "fleet-default", Name: "named-b"},
			{Namespace: "fleet-default", Name: "referencing-a"},
			{Namespace: "fleet-default", Name: "referencing-b"},
		}, got)
		assert.Equal(t, byMachineSelectorFileSource, cache.indexName)
		assert.Equal(t, "secret/fleet-default/shared", cache.key)
	})

	t.Run("configmap references requeue with or without selector annotation", func(t *testing.T) {
		for _, tt := range []struct {
			name        string
			annotations map[string]string
		}{
			{name: "annotation absent"},
			{
				name: "selector annotation present",
				annotations: map[string]string{
					capr.AuthorizedObjectSelectorAnnotation: "env=dev",
				},
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				cache := &testControlPlaneCache{results: referencingControlPlanes}
				h := &handler{controlPlaneCache: cache}
				configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
					Namespace:   "fleet-default",
					Name:        "shared",
					Annotations: tt.annotations,
				}}

				got, err := h.resolvePlannerKeys(configMap.Namespace, configMap.Name, configMap)
				assert.NoError(t, err)
				assert.Equal(t, []relatedresource.Key{
					{Namespace: "fleet-default", Name: "referencing-a"},
					{Namespace: "fleet-default", Name: "referencing-b"},
				}, got)
				assert.Equal(t, byMachineSelectorFileSource, cache.indexName)
				assert.Equal(t, "configmap/fleet-default/shared", cache.key)
			})
		}
	})

	t.Run("configmap name list is resolved without references", func(t *testing.T) {
		cache := &testControlPlaneCache{}
		h := &handler{controlPlaneCache: cache}
		configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
			Namespace: "fleet-default",
			Name:      "shared",
			Annotations: map[string]string{
				capr.AuthorizedObjectAnnotation: "named-a, named-b ",
			},
		}}

		got, err := h.resolvePlannerKeys(configMap.Namespace, configMap.Name, configMap)
		assert.NoError(t, err)
		assert.Equal(t, []relatedresource.Key{
			{Namespace: "fleet-default", Name: "named-a"},
			{Namespace: "fleet-default", Name: "named-b"},
		}, got)
		assert.Equal(t, "configmap/fleet-default/shared", cache.key)
	})
}

func TestResolvePlannerKeysOtherEvents(t *testing.T) {
	t.Run("machine maps to its cluster", func(t *testing.T) {
		cache := &testControlPlaneCache{}
		h := &handler{controlPlaneCache: cache}
		machine := &capi.Machine{ObjectMeta: metav1.ObjectMeta{
			Namespace: "fleet-default",
			Name:      "machine",
			Labels:    map[string]string{capi.ClusterNameLabel: "cluster"},
		}}

		got, err := h.resolvePlannerKeys(machine.Namespace, machine.Name, machine)
		assert.NoError(t, err)
		assert.Equal(t, []relatedresource.Key{{Namespace: "fleet-default", Name: "cluster"}}, got)
		assert.Empty(t, cache.indexName)
	})

	t.Run("nil object has no keys", func(t *testing.T) {
		cache := &testControlPlaneCache{}
		h := &handler{controlPlaneCache: cache}

		got, err := h.resolvePlannerKeys("", "", nil)
		assert.NoError(t, err)
		assert.Empty(t, got)
		assert.Empty(t, cache.indexName)
	})

	t.Run("index error is returned", func(t *testing.T) {
		cache := &testControlPlaneCache{err: errors.New("index unavailable")}
		h := &handler{controlPlaneCache: cache}
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "fleet-default", Name: "shared"}}

		_, err := h.resolvePlannerKeys(secret.Namespace, secret.Name, secret)
		assert.ErrorIs(t, err, cache.err)
	})
}

type testCoreInterface struct {
	corecontrollers.Interface
	secret    corecontrollers.SecretController
	configMap corecontrollers.ConfigMapController
}

func (i *testCoreInterface) Secret() corecontrollers.SecretController       { return i.secret }
func (i *testCoreInterface) ConfigMap() corecontrollers.ConfigMapController { return i.configMap }

type testCAPIInterface struct {
	capicontrollers.Interface
	cluster capicontrollers.ClusterController
	machine capicontrollers.MachineController
}

func (i *testCAPIInterface) Cluster() capicontrollers.ClusterController { return i.cluster }
func (i *testCAPIInterface) Machine() capicontrollers.MachineController { return i.machine }

type testMgmtInterface struct {
	mgmtcontrollers.Interface
	cluster mgmtcontrollers.ClusterController
	crt     mgmtcontrollers.ClusterRegistrationTokenController
}

func (i *testMgmtInterface) Cluster() mgmtcontrollers.ClusterController { return i.cluster }
func (i *testMgmtInterface) ClusterRegistrationToken() mgmtcontrollers.ClusterRegistrationTokenController {
	return i.crt
}

type testProvInterface struct {
	provcontrollers.Interface
	cluster provcontrollers.ClusterController
}

func (i *testProvInterface) Cluster() provcontrollers.ClusterController { return i.cluster }

type testRKEInterface struct {
	rkecontrollers.Interface
	controlPlane rkecontrollers.RKEControlPlaneController
	bootstrap    rkecontrollers.RKEBootstrapController
	snapshot     rkecontrollers.ETCDSnapshotController
}

func (i *testRKEInterface) RKEControlPlane() rkecontrollers.RKEControlPlaneController {
	return i.controlPlane
}
func (i *testRKEInterface) RKEBootstrap() rkecontrollers.RKEBootstrapController { return i.bootstrap }
func (i *testRKEInterface) ETCDSnapshot() rkecontrollers.ETCDSnapshotController { return i.snapshot }

func TestOnChangePersistsLocalSnapshotRestoreErrorInStatus(t *testing.T) {
	for _, tc := range []struct {
		name      string
		etcdCount int
	}{
		{name: "two etcd role nodes", etcdCount: 2},
		{name: "three etcd role nodes", etcdCount: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			secretController := wfake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			secretCache := wfake.NewMockCacheInterface[*corev1.Secret](ctrl)
			secretController.EXPECT().Cache().Return(secretCache).AnyTimes()
			configMapController := wfake.NewMockControllerInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
			configMapCache := wfake.NewMockCacheInterface[*corev1.ConfigMap](ctrl)
			configMapController.EXPECT().Cache().Return(configMapCache).AnyTimes()

			machineController := wfake.NewMockControllerInterface[*capi.Machine, *capi.MachineList](ctrl)
			machineCache := wfake.NewMockCacheInterface[*capi.Machine](ctrl)
			machineController.EXPECT().Cache().Return(machineCache).AnyTimes()
			capiClusterController := wfake.NewMockControllerInterface[*capi.Cluster, *capi.ClusterList](ctrl)
			capiClusterCache := wfake.NewMockCacheInterface[*capi.Cluster](ctrl)
			capiClusterController.EXPECT().Cache().Return(capiClusterCache).AnyTimes()

			mgmtClusterController := wfake.NewMockNonNamespacedControllerInterface[*apimgmtv3.Cluster, *apimgmtv3.ClusterList](ctrl)
			mgmtClusterCache := wfake.NewMockNonNamespacedCacheInterface[*apimgmtv3.Cluster](ctrl)
			mgmtClusterController.EXPECT().Cache().Return(mgmtClusterCache).AnyTimes()
			crtController := wfake.NewMockControllerInterface[*apimgmtv3.ClusterRegistrationToken, *apimgmtv3.ClusterRegistrationTokenList](ctrl)
			crtCache := wfake.NewMockCacheInterface[*apimgmtv3.ClusterRegistrationToken](ctrl)
			crtController.EXPECT().Cache().Return(crtCache).AnyTimes()
			crtCache.EXPECT().AddIndexer(gomock.Any(), gomock.Any()).AnyTimes()

			provClusterController := wfake.NewMockControllerInterface[*provv1.Cluster, *provv1.ClusterList](ctrl)
			provClusterCache := wfake.NewMockCacheInterface[*provv1.Cluster](ctrl)
			provClusterController.EXPECT().Cache().Return(provClusterCache).AnyTimes()

			controlPlaneController := wfake.NewMockControllerInterface[*rkev1.RKEControlPlane, *rkev1.RKEControlPlaneList](ctrl)
			enqueued := false
			controlPlaneController.EXPECT().EnqueueAfter("fleet-default", "test-cluster", 5*time.Second).DoAndReturn(func(string, string, time.Duration) {
				enqueued = true
			}).AnyTimes()
			bootstrapController := wfake.NewMockControllerInterface[*rkev1.RKEBootstrap, *rkev1.RKEBootstrapList](ctrl)
			bootstrapCache := wfake.NewMockCacheInterface[*rkev1.RKEBootstrap](ctrl)
			bootstrapController.EXPECT().Cache().Return(bootstrapCache).AnyTimes()
			snapshotController := wfake.NewMockControllerInterface[*rkev1.ETCDSnapshot, *rkev1.ETCDSnapshotList](ctrl)
			snapshotCache := wfake.NewMockCacheInterface[*rkev1.ETCDSnapshot](ctrl)
			snapshotController.EXPECT().Cache().Return(snapshotCache).AnyTimes()

			beaconController := wfake.NewMockControllerInterface[*planv1alpha1.Beacon, *planv1alpha1.BeaconList](ctrl)
			beaconController.EXPECT().Get("fleet-default", "test-cluster", gomock.Any()).Return(&planv1alpha1.Beacon{
				ObjectMeta: metav1.ObjectMeta{Namespace: "fleet-default", Name: "test-cluster"},
				Status:     planv1alpha1.BeaconStatus{Owner: PlannerOwnerKey},
			}, nil).AnyTimes()

			clients := &wrangler.CAPIContext{
				Context: &wrangler.Context{
					Core:         &testCoreInterface{secret: secretController, configMap: configMapController},
					Mgmt:         &testMgmtInterface{cluster: mgmtClusterController, crt: crtController},
					Provisioning: &testProvInterface{cluster: provClusterController},
					RKE:          &testRKEInterface{controlPlane: controlPlaneController, bootstrap: bootstrapController, snapshot: snapshotController},
				},
				CAPI: &testCAPIInterface{cluster: capiClusterController, machine: machineController},
			}

			restore := &rkev1.ETCDSnapshotRestore{Name: "local-snapshot"}
			cp := &rkev1.RKEControlPlane{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:  "fleet-default",
					Name:       "test-cluster",
					UID:        "test-cluster-uid",
					Generation: 1,
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: capi.GroupVersion.String(),
						Kind:       "Cluster",
						Name:       "test-cluster",
					}},
				},
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion:   "v1.30.0+rke2r1",
					ClusterName:         "test-cluster",
					UnmanagedConfig:     true,
					ETCDSnapshotRestore: restore,
				},
				Status: rkev1.RKEControlPlaneStatus{
					ETCDSnapshotRestore:      restore,
					ETCDSnapshotRestorePhase: rkev1.ETCDSnapshotPhaseShutdown,
					Conditions: []genericcondition.GenericCondition{
						{Type: "ScalingUp", Status: corev1.ConditionFalse},
						{Type: "ScalingDown", Status: corev1.ConditionFalse},
						{Type: "RollingOut", Status: corev1.ConditionFalse},
					},
				},
			}

			capiCluster := &capi.Cluster{
				ObjectMeta: metav1.ObjectMeta{Namespace: "fleet-default", Name: "test-cluster"},
				Status: capi.ClusterStatus{
					Initialization: capi.ClusterInitializationStatus{InfrastructureProvisioned: ptr.To(true)},
				},
			}
			capiClusterCache.EXPECT().Get("fleet-default", "test-cluster").Return(capiCluster, nil)

			machines := make([]*capi.Machine, 0, tc.etcdCount+1)
			secretByBootstrap := map[string]*corev1.Secret{}
			for i := 0; i < tc.etcdCount; i++ {
				bootstrapName := "bootstrap-etcd-" + string(rune('a'+i))
				machineName := "machine-etcd-" + string(rune('a'+i))
				machines = append(machines, &capi.Machine{
					ObjectMeta: metav1.ObjectMeta{Namespace: "fleet-default", Name: machineName},
					Spec: capi.MachineSpec{
						ClusterName: "test-cluster",
						Bootstrap: capi.Bootstrap{
							ConfigRef: capi.ContractVersionedObjectReference{
								APIGroup: capr.RKEAPIGroup,
								Kind:     capr.RKEBootstrapKind,
								Name:     bootstrapName,
							},
						},
					},
					Status: capi.MachineStatus{
						Conditions: []metav1.Condition{{
							Type:   capi.InfrastructureReadyCondition,
							Status: metav1.ConditionTrue,
						}},
					},
				})
				secretByBootstrap[bootstrapName] = &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "fleet-default",
						Name:      capr.PlanSecretFromBootstrapName(bootstrapName),
						Labels: map[string]string{
							capr.ClusterNameLabel:      "test-cluster",
							capr.EtcdRoleLabel:         "true",
							capr.ControlPlaneRoleLabel: "true",
						},
					},
					Type: capr.SecretTypeMachinePlan,
				}
			}
			workerBootstrap := "bootstrap-worker"
			machines = append(machines, &capi.Machine{
				ObjectMeta: metav1.ObjectMeta{Namespace: "fleet-default", Name: "machine-worker"},
				Spec: capi.MachineSpec{
					ClusterName: "test-cluster",
					Bootstrap: capi.Bootstrap{
						ConfigRef: capi.ContractVersionedObjectReference{
							APIGroup: capr.RKEAPIGroup,
							Kind:     capr.RKEBootstrapKind,
							Name:     workerBootstrap,
						},
					},
				},
				Status: capi.MachineStatus{
					Conditions: []metav1.Condition{{
						Type:   capi.InfrastructureReadyCondition,
						Status: metav1.ConditionTrue,
					}},
				},
			})
			secretByBootstrap[workerBootstrap] = &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "fleet-default",
					Name:      capr.PlanSecretFromBootstrapName(workerBootstrap),
					Labels: map[string]string{
						capr.ClusterNameLabel: "test-cluster",
						capr.WorkerRoleLabel:  "true",
					},
				},
				Type: capr.SecretTypeMachinePlan,
			}

			machineCache.EXPECT().List("fleet-default", gomock.Any()).Return(machines, nil)
			secretController.EXPECT().Get("fleet-default", gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ string, secretName string, _ metav1.GetOptions) (*corev1.Secret, error) {
					for _, secret := range secretByBootstrap {
						if secret.Name == secretName {
							return secret.DeepCopy(), nil
						}
					}
					return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, secretName)
				},
			).Times(len(machines))
			snapshotCache.EXPECT().Get("fleet-default", "local-snapshot").Return(nil,
				apierrors.NewNotFound(schema.GroupResource{Group: "rke.cattle.io", Resource: "etcdsnapshots"}, "local-snapshot"))

			p := caprplanner.New(context.Background(), clients, caprplanner.InfoFunctions{
				ReleaseData: func(context.Context, *rkev1.RKEControlPlane) *model.Release {
					return &model.Release{}
				},
			})
			h := &handler{
				planner:       p,
				controlPlanes: controlPlaneController,
				beacons:       beaconController,
			}

			updated, err := h.OnChange(cp, *cp.Status.DeepCopy())
			assert.NoError(t, err, "OnChange must not return an error that causes the status handler to discard the failure condition")
			assert.True(t, enqueued, "OnChange must enqueue a retry when planner processing fails")
			assert.True(t, capr.Ready.IsFalse(&updated))
			assert.Equal(t, "Error", capr.Ready.GetReason(&updated))
			assert.Contains(t, capr.Ready.GetMessage(&updated), "no corresponding etcd snapshot CR found")
			assert.True(t, capr.Reconciled.IsFalse(&updated))
		})
	}
}
