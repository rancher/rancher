package planner

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/moby/locker"
	"github.com/rancher/channelserver/pkg/model"
	apisv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	apisv1 "github.com/rancher/rancher/pkg/apis/provisioning.cattle.io/v1"
	rkev1 "github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1"
	"github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1/plan"
	"github.com/rancher/rancher/pkg/capr"
	"github.com/rancher/rancher/pkg/provisioningv2/image"
	"github.com/rancher/wrangler/v3/pkg/generic"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	capi "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func TestProcessProtectsLastDeletingEtcdWithoutForceRemoval(t *testing.T) {
	const protectedMessage = "last etcd member is protected"
	tests := []struct {
		name        string
		joinURL     string
		wantMessage string
	}{
		{name: "with join URL", joinURL: "https://old:9345", wantMessage: protectedMessage},
		{name: "without join URL", wantMessage: "waiting for at least one control plane, etcd, and worker node to be registered"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mp := newMockPlanner(t, InfoFunctions{ReleaseData: func(context.Context, *rkev1.RKEControlPlane) *model.Release { return &model.Release{} }})
			mp.planner.locker = *locker.New()
			controlPlane := &rkev1.RKEControlPlane{
				ObjectMeta: metav1.ObjectMeta{Name: "cp", Namespace: "ns", UID: types.UID("cp-uid"), OwnerReferences: []metav1.OwnerReference{{APIVersion: capi.GroupVersion.String(), Kind: "Cluster", Name: "cluster"}}},
				Spec:       rkev1.RKEControlPlaneSpec{KubernetesVersion: "v1.28.4+k3s1"},
			}
			cluster := &capi.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "ns"}, Status: capi.ClusterStatus{Initialization: capi.ClusterInitializationStatus{InfrastructureProvisioned: ptr.To(true)}}}
			capr.SetCAPIResourceCondition(cluster, metav1.Condition{Type: capi.ClusterControlPlaneInitializedCondition, Status: metav1.ConditionFalse, Reason: capi.ClusterControlPlaneNotInitializedReason})
			old := &capi.Machine{ObjectMeta: metav1.ObjectMeta{Name: "old", Namespace: "ns", Labels: map[string]string{capi.ClusterNameLabel: "cluster"}, UID: types.UID("old-uid"), DeletionTimestamp: &metav1.Time{Time: time.Now()}}, Spec: capi.MachineSpec{Bootstrap: capi.Bootstrap{ConfigRef: capi.ContractVersionedObjectReference{APIGroup: capr.RKEAPIGroup, Kind: capr.RKEBootstrapKind, Name: "old"}}}}
			secret := &v1.Secret{ObjectMeta: metav1.ObjectMeta{Name: capr.PlanSecretFromBootstrapName("old"), Namespace: "ns", Labels: map[string]string{capr.EtcdRoleLabel: "true", capr.InitNodeLabel: "true"}}, Type: capr.SecretTypeMachinePlan, Data: map[string][]byte{"plan": []byte("{}")}}
			if tt.joinURL != "" {
				secret.Annotations = map[string]string{capr.JoinURLAnnotation: tt.joinURL}
			}
			mp.capiClusters.EXPECT().Get("ns", "cluster").Return(cluster, nil).AnyTimes()
			mp.machinesCache.EXPECT().List("ns", gomock.Any()).Return([]*capi.Machine{old}, nil)
			mp.secretClient.EXPECT().Get("ns", capr.PlanSecretFromBootstrapName("old"), gomock.Any()).Return(secret, nil)

			status, err := mp.planner.Process(controlPlane, rkev1.RKEControlPlaneStatus{})
			require.Error(t, err)
			require.True(t, IsErrWaiting(err))
			require.Contains(t, err.Error(), tt.wantMessage)
			if tt.joinURL == "" {
				require.NotContains(t, err.Error(), protectedMessage)
			}
			require.False(t, ptr.Deref(status.Initialization.ControlPlaneInitialized, false))
		})
	}
}

func TestProcessWaitsForRestoreWhenOnlyDeletingEtcdHasPlan(t *testing.T) {
	mp := newMockPlanner(t, InfoFunctions{ReleaseData: func(context.Context, *rkev1.RKEControlPlane) *model.Release { return &model.Release{} }})
	mp.planner.locker = *locker.New()
	controlPlane := &rkev1.RKEControlPlane{
		ObjectMeta: metav1.ObjectMeta{Name: "cp", Namespace: "ns", UID: types.UID("cp-uid"), OwnerReferences: []metav1.OwnerReference{{APIVersion: capi.GroupVersion.String(), Kind: "Cluster", Name: "cluster"}}},
		Spec:       rkev1.RKEControlPlaneSpec{KubernetesVersion: "v1.28.4+k3s1", UnmanagedConfig: true},
	}
	cluster := &capi.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "ns"}, Status: capi.ClusterStatus{Initialization: capi.ClusterInitializationStatus{InfrastructureProvisioned: ptr.To(true)}}}
	makeMachine := func(name string, roles map[string]string, deleting bool) *capi.Machine {
		machine := &capi.Machine{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: map[string]string{capi.ClusterNameLabel: "cluster"}, UID: types.UID(name + "-uid")},
			Spec:       capi.MachineSpec{Bootstrap: capi.Bootstrap{ConfigRef: capi.ContractVersionedObjectReference{APIGroup: capr.RKEAPIGroup, Kind: capr.RKEBootstrapKind, Name: name}}},
		}
		if deleting {
			machine.DeletionTimestamp = &metav1.Time{Time: time.Now()}
		}
		secret := &v1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: capr.PlanSecretFromBootstrapName(name), Namespace: "ns", Labels: roles},
			Type:       capr.SecretTypeMachinePlan,
			Data:       map[string][]byte{},
		}
		if deleting {
			secret.Data["plan"] = []byte("{}")
		}
		mp.secretClient.EXPECT().Get("ns", capr.PlanSecretFromBootstrapName(name), gomock.Any()).Return(secret, nil)
		return machine
	}
	oldEtcd := makeMachine("old", map[string]string{capr.EtcdRoleLabel: "true"}, true)
	newEtcd := makeMachine("new-etcd", map[string]string{capr.EtcdRoleLabel: "true"}, false)
	controlPlaneMachine := makeMachine("control-plane", map[string]string{capr.ControlPlaneRoleLabel: "true"}, false)
	worker := makeMachine("worker", map[string]string{capr.WorkerRoleLabel: "true"}, false)
	mp.capiClusters.EXPECT().Get("ns", "cluster").Return(cluster, nil)
	mp.machinesCache.EXPECT().List("ns", gomock.Any()).Return([]*capi.Machine{oldEtcd, newEtcd, controlPlaneMachine, worker}, nil)

	status := rkev1.RKEControlPlaneStatus{}
	capr.Bootstrapped.True(&status)
	_, err := mp.planner.Process(controlPlane, status)
	require.Error(t, err)
	require.True(t, IsErrWaiting(err))
	require.Contains(t, err.Error(), "Restoration from etcd snapshot is required")
}

func TestProcessWaitsForRestoreWhenEtcdJoinServerMissing(t *testing.T) {
	const oldURL = "https://old:9345"
	bootstrapTierReached := errors.New("bootstrap tier reached")
	tests := []struct {
		name           string
		bURL           string
		voters         []*apisv3.Node
		voterLookups   int
		addC           bool
		deletingOwner  bool
		oldMarked      bool
		existingInit   bool
		fixedInit      bool
		restoreRestart bool
		pending        string
		wantInit       string
		wantWrites     []string
	}{
		{name: "lone replacement never joined"},
		{name: "join URL without voter proof", bURL: "https://b:9345", voterLookups: 1},
		{name: "earlier joiner cannot beat a voter", bURL: "https://b:9345", addC: true,
			voters: []*apisv3.Node{voterNode("c-uid", true)}, voterLookups: 2,
			wantInit: "c", wantWrites: []string{"c-machine-plan"}},
		{name: "first surviving voter wins", bURL: "https://b:9345", addC: true,
			voters: []*apisv3.Node{voterNode("b-uid", true), voterNode("c-uid", true)}, voterLookups: 1,
			wantInit: "b", wantWrites: []string{"b-machine-plan"}},
		{name: "protected deleting owner uses normal handoff", bURL: "https://b:9345", deletingOwner: true, oldMarked: true,
			voters: []*apisv3.Node{voterNode("b-uid", true)}, voterLookups: 1,
			wantInit: "b", wantWrites: []string{"b-machine-plan", "old-machine-plan"}},
		{name: "deleting owner without init mark waits for restore", bURL: "https://b:9345", deletingOwner: true, voterLookups: 1},
		{name: "deleting owner without init mark promotes only proven voter", bURL: "https://b:9345", addC: true, deletingOwner: true,
			voters: []*apisv3.Node{voterNode("c-uid", true)}, voterLookups: 2,
			wantInit: "c", wantWrites: []string{"c-machine-plan"}},
		{name: "existing init keeps its mark despite stale joined-to", bURL: "https://b:9345", existingInit: true, wantInit: "b"},
		{name: "fixed init keeps designated selection", bURL: "https://b:9345", addC: true, fixedInit: true,
			wantInit: "c", wantWrites: []string{"c-machine-plan"}},
		{name: "restore restart uses ordinary election", bURL: "https://b:9345", addC: true, restoreRestart: true,
			wantInit: "b", wantWrites: []string{"b-machine-plan"}},
		{name: "pending snapshot promotes proven voter", pending: "snapshot", bURL: "https://b:9345", addC: true,
			voters: []*apisv3.Node{voterNode("c-uid", true)}, voterLookups: 2,
			wantInit: "c", wantWrites: []string{"c-machine-plan"}},
		{name: "pending snapshot waits for restore", pending: "snapshot", bURL: "https://b:9345", voterLookups: 1},
		{name: "pending certificate rotation promotes proven voter", pending: "certificate rotation", bURL: "https://b:9345", addC: true,
			voters: []*apisv3.Node{voterNode("c-uid", true)}, voterLookups: 2,
			wantInit: "c", wantWrites: []string{"c-machine-plan"}},
		{name: "pending certificate rotation waits for restore", pending: "certificate rotation", bURL: "https://b:9345", voterLookups: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mp := newMockPlanner(t, InfoFunctions{
				ReleaseData:           func(context.Context, *rkev1.RKEControlPlane) *model.Release { return &model.Release{} },
				GetBootstrapManifests: func(*rkev1.RKEControlPlane) ([]plan.File, error) { return nil, bootstrapTierReached },
				SystemAgentImage:      func() string { return "system-agent" },
				ImageResolver:         image.ResolveWithControlPlane,
			})
			mp.planner.locker = *locker.New()
			controlPlane := &rkev1.RKEControlPlane{
				ObjectMeta: metav1.ObjectMeta{Name: "cp", Namespace: "ns", UID: types.UID("cp-uid"), OwnerReferences: []metav1.OwnerReference{{APIVersion: capi.GroupVersion.String(), Kind: "Cluster", Name: "cluster"}}},
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.4+k3s1", UnmanagedConfig: true, ManagementClusterName: "management",
				},
			}
			cluster := &capi.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "ns"},
				Status:     capi.ClusterStatus{Initialization: capi.ClusterInitializationStatus{InfrastructureProvisioned: ptr.To(true)}},
			}
			clusterPlan := &plan.Plan{Metadata: map[string]*plan.Metadata{}}
			var machines []*capi.Machine
			addMachine := func(name, role string) *capi.Machine {
				machine := &capi.Machine{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: map[string]string{capi.ClusterNameLabel: "cluster"}, UID: types.UID(name + "-uid")},
					Spec: capi.MachineSpec{Bootstrap: capi.Bootstrap{ConfigRef: capi.ContractVersionedObjectReference{
						APIGroup: capr.RKEAPIGroup, Kind: capr.RKEBootstrapKind, Name: name,
					}}},
					Status: capi.MachineStatus{Conditions: []metav1.Condition{{Type: capi.InfrastructureReadyCondition, Status: metav1.ConditionTrue}}},
				}
				machines = append(machines, machine)
				clusterPlan.Metadata[name] = &plan.Metadata{
					Labels:      map[string]string{role: "true"},
					Annotations: map[string]string{},
				}
				return machine
			}

			addMachine("b", capr.EtcdRoleLabel)
			clusterPlan.Metadata["b"].Annotations[capr.JoinedToAnnotation] = oldURL
			if tt.bURL != "" {
				clusterPlan.Metadata["b"].Annotations[capr.JoinURLAnnotation] = tt.bURL
			}
			if tt.existingInit {
				clusterPlan.Metadata["b"].Labels[capr.InitNodeLabel] = "true"
			}
			if tt.addC {
				addMachine("c", capr.EtcdRoleLabel)
				clusterPlan.Metadata["c"].Annotations[capr.JoinedToAnnotation] = oldURL
				clusterPlan.Metadata["c"].Annotations[capr.JoinURLAnnotation] = "https://c:9345"
			}
			if tt.deletingOwner {
				old := addMachine("old", capr.EtcdRoleLabel)
				deleted := metav1.Now()
				old.DeletionTimestamp = &deleted
				clusterPlan.Metadata["old"].Annotations[capr.JoinURLAnnotation] = oldURL
				if tt.oldMarked {
					clusterPlan.Metadata["old"].Labels[capr.InitNodeLabel] = "true"
				}
			}
			if tt.fixedInit {
				controlPlane.Labels = map[string]string{capr.InitNodeMachineIDLabel: "fixed-id"}
				clusterPlan.Metadata["c"].Labels[capr.MachineIDLabel] = "fixed-id"
			}
			addMachine("control-plane", capr.ControlPlaneRoleLabel)
			addMachine("worker", capr.WorkerRoleLabel)

			secrets, updates := configureRecordedPlanSecretWrites(mp, clusterPlan, "", 0)
			joinPlan, err := json.Marshal(plan.NodePlan{Files: []plan.File{{
				Path:    fmt.Sprintf(ConfigYamlFileName, "k3s"),
				Content: base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf(`{"server":%q}`, oldURL))),
			}}})
			require.NoError(t, err)
			secrets["b-machine-plan"].Data["plan"] = joinPlan
			if tt.addC {
				secrets["c-machine-plan"].Data["plan"] = joinPlan
			}
			delete(secrets["control-plane-machine-plan"].Data, "plan")
			delete(secrets["worker-machine-plan"].Data, "plan")

			mp.machinesCache.EXPECT().List("ns", gomock.Any()).Return(machines, nil)
			if tt.voterLookups != 0 {
				mp.managementNodes.EXPECT().List("management", labels.Everything()).Return(tt.voters, nil).Times(tt.voterLookups)
			}
			status := rkev1.RKEControlPlaneStatus{}
			capr.Bootstrapped.True(&status)
			capr.Stable.True(&status)
			if tt.pending != "" {
				// The previous pass waited for the hand-off, so Ready is Unknown and the pending request is in spec and status.
				status.Initialization.ControlPlaneInitialized = ptr.To(true)
				capr.Ready.SetStatus(&status, "Unknown")
				switch tt.pending {
				case "snapshot":
					snapshot := &rkev1.ETCDSnapshotCreate{Generation: 1}
					controlPlane.Spec.ETCDSnapshotCreate = snapshot
					status.ETCDSnapshotCreate = snapshot.DeepCopy()
					status.ETCDSnapshotCreatePhase = rkev1.ETCDSnapshotPhaseStarted
				case "certificate rotation":
					controlPlane.Spec.RotateCertificates = &rkev1.RotateCertificates{Generation: 1}
				}
				// The snapshot and certificate paths read controlPlane.Status, so keep it in sync with the Process argument.
				controlPlane.Status = *status.DeepCopy()
			}
			if tt.restoreRestart {
				loaded, _, err := mp.planner.store.Load(cluster, controlPlane)
				require.NoError(t, err)
				_, err = mp.planner.fullReconcile(controlPlane, status, cluster, plan.Secret{}, loaded, true)
				require.ErrorIs(t, err, generic.ErrSkip)
			} else {
				mp.capiClusters.EXPECT().Get("ns", "cluster").Return(cluster, nil)
				if tt.wantInit == "" {
					mp.rkeControlPlanes.EXPECT().EnqueueAfter("ns", "cp", 5*time.Second)
				}
				status, err = mp.planner.Process(controlPlane, status)
				switch {
				case tt.wantInit == "":
					require.True(t, IsErrWaiting(err), "expected restore-required wait, got %v", err)
					require.Contains(t, err.Error(), "Restoration from etcd snapshot is required")
					require.True(t, capr.Stable.IsFalse(&status))
				case tt.existingInit:
					require.ErrorIs(t, err, bootstrapTierReached)
				default:
					require.ErrorIs(t, err, generic.ErrSkip)
				}
			}
			switch tt.pending {
			case "snapshot":
				require.Equal(t, rkev1.ETCDSnapshotPhaseStarted, status.ETCDSnapshotCreatePhase, "pending snapshot request must stay in Started")
				require.NotNil(t, controlPlane.Spec.ETCDSnapshotCreate, "pending snapshot request must be kept")
			case "certificate rotation":
				require.NotNil(t, controlPlane.Spec.RotateCertificates, "pending certificate rotation request must be kept")
				require.Zero(t, status.CertificateRotationGeneration, "pending certificate rotation must not record its generation as complete")
			}
			require.Equal(t, tt.wantWrites, append([]string(nil), (*updates)...))
			for _, machine := range machines {
				secretName := capr.PlanSecretFromBootstrapName(machine.Name)
				require.Equal(t, machine.Name == tt.wantInit, secrets[secretName].Labels[capr.InitNodeLabel] == "true", secretName)
			}
		})
	}
}

func TestMinorPlanChangeDetectedForPreBootstrapClusterAgentManifest(t *testing.T) {
	manifestPath := "/var/lib/rancher/rke2/server/manifests/rancher/cluster-agent.yaml"

	oldPlan := plan.NodePlan{
		Files: []plan.File{{
			Content: base64.StdEncoding.EncodeToString([]byte("kind: Deployment\nmetadata:\n  name: cattle-cluster-agent\n")),
			Path:    manifestPath,
			Dynamic: true,
			Minor:   true,
		}},
	}
	newPlan := plan.NodePlan{
		Files: []plan.File{{
			Content: base64.StdEncoding.EncodeToString([]byte("kind: Deployment\nmetadata:\n  name: cattle-cluster-agent-bootstrap\nspec:\n  template:\n    spec:\n      containers:\n      - env:\n        - name: CATTLE_PREBOOTSTRAP\n")),
			Path:    manifestPath,
			Dynamic: true,
			Minor:   true,
		}},
	}

	assert.True(t, minorPlanChangeDetected(oldPlan, newPlan))
}

func TestAddManifestsUsesPreBootstrapManifest(t *testing.T) {
	controlPlane := &rkev1.RKEControlPlane{
		Spec: rkev1.RKEControlPlaneSpec{
			KubernetesVersion: "v1.28.8+rke2r1",
		},
	}
	bootstrapManifest := plan.File{
		Content: base64.StdEncoding.EncodeToString([]byte("prebootstrap manifest")),
		Path:    path.Join(capr.GetDistroDataDir(controlPlane), "server/manifests/rancher/cluster-agent.yaml"),
		Dynamic: true,
		Minor:   true,
	}
	planner := Planner{
		retrievalFunctions: InfoFunctions{
			GetBootstrapManifests: func(plane *rkev1.RKEControlPlane) ([]plan.File, error) {
				return []plan.File{bootstrapManifest}, nil
			},
		},
	}

	nodePlan, err := planner.addManifests(plan.NodePlan{}, controlPlane, createTestPlanEntry("linux"))

	assert.NoError(t, err)
	assert.Equal(t, []plan.File{bootstrapManifest}, nodePlan.Files)
}

type mockPlanner struct {
	planner                       *Planner
	rkeBootstrap                  *fake.MockClientInterface[*rkev1.RKEBootstrap, *rkev1.RKEBootstrapList]
	rkeBootstrapCache             *fake.MockCacheInterface[*rkev1.RKEBootstrap]
	rkeControlPlanes              *fake.MockControllerInterface[*rkev1.RKEControlPlane, *rkev1.RKEControlPlaneList]
	etcdSnapshotCache             *fake.MockCacheInterface[*rkev1.ETCDSnapshot]
	secretClient                  *fake.MockClientInterface[*v1.Secret, *v1.SecretList]
	secretCache                   *fake.MockCacheInterface[*v1.Secret]
	configMapCache                *fake.MockCacheInterface[*v1.ConfigMap]
	machines                      *fake.MockClientInterface[*capi.Machine, *capi.MachineList]
	machinesCache                 *fake.MockCacheInterface[*capi.Machine]
	clusterRegistrationTokenCache *fake.MockCacheInterface[*apisv3.ClusterRegistrationToken]
	capiClient                    *fake.MockClientInterface[*capi.Cluster, *capi.ClusterList]
	capiClusters                  *fake.MockCacheInterface[*capi.Cluster]
	managementClusters            *fake.MockNonNamespacedCacheInterface[*apisv3.Cluster]
	managementNodes               *fake.MockCacheInterface[*apisv3.Node]
	rancherClusterCache           *fake.MockCacheInterface[*apisv1.Cluster]
}

// newMockPlanner creates a new mockPlanner that can be used for simulating a functional Planner.
func newMockPlanner(t *testing.T, functions InfoFunctions) *mockPlanner {
	ctrl := gomock.NewController(t)
	mp := mockPlanner{
		rkeBootstrap:                  fake.NewMockClientInterface[*rkev1.RKEBootstrap, *rkev1.RKEBootstrapList](ctrl),
		rkeBootstrapCache:             fake.NewMockCacheInterface[*rkev1.RKEBootstrap](ctrl),
		rkeControlPlanes:              fake.NewMockControllerInterface[*rkev1.RKEControlPlane, *rkev1.RKEControlPlaneList](ctrl),
		etcdSnapshotCache:             fake.NewMockCacheInterface[*rkev1.ETCDSnapshot](ctrl),
		secretClient:                  fake.NewMockClientInterface[*v1.Secret, *v1.SecretList](ctrl),
		secretCache:                   fake.NewMockCacheInterface[*v1.Secret](ctrl),
		configMapCache:                fake.NewMockCacheInterface[*v1.ConfigMap](ctrl),
		machines:                      fake.NewMockClientInterface[*capi.Machine, *capi.MachineList](ctrl),
		machinesCache:                 fake.NewMockCacheInterface[*capi.Machine](ctrl),
		clusterRegistrationTokenCache: fake.NewMockCacheInterface[*apisv3.ClusterRegistrationToken](ctrl),
		capiClient:                    fake.NewMockClientInterface[*capi.Cluster, *capi.ClusterList](ctrl),
		capiClusters:                  fake.NewMockCacheInterface[*capi.Cluster](ctrl),
		managementClusters:            fake.NewMockNonNamespacedCacheInterface[*apisv3.Cluster](ctrl),
		managementNodes:               fake.NewMockCacheInterface[*apisv3.Node](ctrl),
		rancherClusterCache:           fake.NewMockCacheInterface[*apisv1.Cluster](ctrl),
	}
	store := PlanStore{
		secrets:      mp.secretClient,
		secretsCache: mp.secretCache,
		machineCache: mp.machinesCache,
	}
	p := Planner{
		ctx:                           context.TODO(),
		store:                         &store,
		machines:                      mp.machines,
		machinesCache:                 mp.machinesCache,
		secretClient:                  mp.secretClient,
		secretCache:                   mp.secretCache,
		configMapCache:                mp.configMapCache,
		clusterRegistrationTokenCache: mp.clusterRegistrationTokenCache,
		capiClient:                    mp.capiClient,
		capiClusters:                  mp.capiClusters,
		managementClusters:            mp.managementClusters,
		managementNodes:               mp.managementNodes,
		rancherClusterCache:           mp.rancherClusterCache,
		rkeControlPlanes:              mp.rkeControlPlanes,
		rkeBootstrap:                  mp.rkeBootstrap,
		rkeBootstrapCache:             mp.rkeBootstrapCache,
		etcdSnapshotCache:             mp.etcdSnapshotCache,
		etcdS3Args: s3Args{
			secretCache: mp.secretCache,
		},
		retrievalFunctions: functions,
	}
	mp.planner = &p
	return &mp
}

func TestPlanner_addInstruction(t *testing.T) {
	type args struct {
		version         string
		expectedVersion string
		os              string
		command         string
		scriptName      string
		envs            []string
	}

	tests := []struct {
		name string
		args args
	}{
		{
			name: "Checking Linux Instructions",
			args: args{
				version:         "v1.21.5+rke2r2",
				expectedVersion: "v1.21.5-rke2r2",
				os:              "linux",
				command:         "sh",
				scriptName:      "run.sh",
				envs:            []string{"INSTALL_RKE2_EXEC"},
			},
		},
		{
			name: "Checking Windows Instructions",
			args: args{
				version:         "v1.21.5+rke2r2",
				expectedVersion: "v1.21.5-rke2r2",
				os:              "windows",
				command:         "powershell.exe",
				scriptName:      "run.ps1",
				envs:            []string{"WINS_RESTART_STAMP", "INSTALL_RKE2_EXEC"},
			},
		},
		{
			name: "Checking K3s Instructions",
			args: args{
				version:         "v1.21.5+k3s2",
				expectedVersion: "v1.21.5-k3s2",
				os:              "linux",
				command:         "sh",
				scriptName:      "run.sh",
				envs:            []string{"INSTALL_K3S_EXEC"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// arrange
			a := assert.New(t)
			var planner Planner
			controlPlane := createTestControlPlane(tt.args.version)
			entry := createTestPlanEntry(tt.args.os)
			planner.retrievalFunctions.SystemAgentImage = func() string { return "system-agent" }
			planner.retrievalFunctions.ImageResolver = image.ResolveWithControlPlane
			planner.retrievalFunctions.GetBootstrapManifests = func(cp *rkev1.RKEControlPlane) ([]plan.File, error) { return nil, nil }
			// act
			p, err := planner.addInstallInstructionWithRestartStamp(plan.NodePlan{}, controlPlane, entry)

			// assert
			a.Nil(err)
			a.NotNil(p)
			a.Equal(entry.Metadata.Labels[capr.CattleOSLabel], tt.args.os)
			a.NotZero(len(p.Instructions))
			instruction := p.Instructions[0]
			a.Contains(instruction.Command, tt.args.command)
			a.Contains(instruction.Image, tt.args.expectedVersion)
			a.Contains(instruction.Args, tt.args.scriptName)
			for _, e := range tt.args.envs {
				a.True(findEnvName(instruction.Env, e), "couldn't find %s in environment", e)
			}
		})
	}
}

func createTestControlPlane(version string) *rkev1.RKEControlPlane {
	return &rkev1.RKEControlPlane{
		Spec: rkev1.RKEControlPlaneSpec{
			KubernetesVersion: version,
		},
	}
}

func createTestPlanEntry(os string) *planEntry {
	return &planEntry{
		Machine: &capi.Machine{
			TypeMeta: metav1.TypeMeta{},
			ObjectMeta: metav1.ObjectMeta{
				Labels: map[string]string{
					capr.ControlPlaneRoleLabel: "false",
					capr.EtcdRoleLabel:         "false",
					capr.WorkerRoleLabel:       "true",
				},
			},
			Spec: capi.MachineSpec{},
			Status: capi.MachineStatus{
				NodeInfo: &v1.NodeSystemInfo{
					OperatingSystem: os,
				},
			},
		},
		Metadata: &plan.Metadata{
			Labels: map[string]string{
				capr.CattleOSLabel:         os,
				capr.ControlPlaneRoleLabel: "false",
				capr.EtcdRoleLabel:         "false",
				capr.WorkerRoleLabel:       "true",
			},
		},
	}
}

func createTestPlanEntryWithoutRoles(os string) *planEntry {
	entry := createTestPlanEntry(os)
	entry.Metadata.Labels = map[string]string{
		capr.CattleOSLabel: os,
	}
	return entry
}

func findEnvName(s []string, v string) bool {
	for _, item := range s {
		split := strings.Split(item, "=")
		if len(split) != 2 {
			return false
		}
		if split[0] == v {
			return true
		}
	}
	return false
}

func Test_IsWindows(t *testing.T) {
	a := assert.New(t)
	data := map[string]bool{
		"windows": true,
		"linux":   false,
		"":        false,
	}
	for k, v := range data {
		a.Equal(v, windows(&planEntry{
			Metadata: &plan.Metadata{
				Labels: map[string]string{
					capr.CattleOSLabel: k,
				},
			},
		}))
	}
}

func Test_notWindows(t *testing.T) {
	type args struct {
		entry    *planEntry
		expected bool
	}

	tests := []struct {
		name string
		args args
	}{
		{
			name: "Checking that linux isn't windows",
			args: args{
				entry:    createTestPlanEntry("linux"),
				expected: true,
			},
		},
		{
			name: "Checking that windows is windows",
			args: args{
				entry:    createTestPlanEntry("windows"),
				expected: false,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// arrange
			a := assert.New(t)

			// act
			result := roleNot(windows)(tt.args.entry)

			// assert
			a.Equal(result, tt.args.expected)
		})
	}
}

func Test_anyRoleWithoutWindows(t *testing.T) {
	type args struct {
		entry    *planEntry
		expected bool
	}

	tests := []struct {
		name string
		args args
	}{
		{
			name: "Should return linux node with roles",
			args: args{
				entry:    createTestPlanEntry("linux"),
				expected: true,
			},
		},
		{
			name: "Shouldn't return windows node.",
			args: args{
				entry:    createTestPlanEntry("windows"),
				expected: false,
			},
		},
		{
			name: "Shouldn't return node without any roles.",
			args: args{
				entry:    createTestPlanEntryWithoutRoles("linux"),
				expected: false,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// arrange
			a := assert.New(t)

			// act
			result := anyRoleWithoutWindows(tt.args.entry)

			// assert
			a.Equal(result, tt.args.expected)
		})
	}
}

func TestPlanner_getLowestMachineKubeletVersion(t *testing.T) {
	type args struct {
		versions       []string
		expectedLowest string
	}

	tests := []struct {
		name string
		args args
	}{
		{
			name: "Check lowest RKE2 version within minor release",
			args: args{
				versions: []string{
					"v1.25.5+rke2r1",
					"v1.25.6+rke2r1",
					"v1.25.7+rke2r1",
				},
				expectedLowest: "v1.25.5+rke2r1",
			},
		},
		{
			name: "Check lowest K3s version within minor release",
			args: args{
				versions: []string{
					"v1.25.5+k3s1",
					"v1.25.6+k3s1",
					"v1.25.7+k3s1",
				},
				expectedLowest: "v1.25.5+k3s1",
			},
		},
		{
			name: "Check lowest RKE2 version across any change in release",
			args: args{
				versions: []string{
					"v1.25.4+rke2r1",
					"v2.21.6+rke2r1",
					"v1.26.7+rke2r1",
				},
				expectedLowest: "v1.25.4+rke2r1",
			},
		},
		{
			name: "Check lowest K3s version across any change in release",
			args: args{
				versions: []string{
					"v1.25.4+k3s1",
					"v2.21.6+k3s1",
					"v1.26.7+k3s1",
				},
				expectedLowest: "v1.25.4+k3s1",
			},
		},
		{
			name: "Check lowest version across mixed K3s/RKE2 cluster",
			args: args{
				versions: []string{
					"v1.25.4+k3s1",
					"v2.21.6+k3s1",
					"v1.26.7+k3s1",
					"v1.21.5+rke2r1",
				},
				expectedLowest: "v1.21.5+rke2r1",
			},
		},
		{
			name: "Check lowest K3s version with RCs",
			args: args{
				versions: []string{
					"v1.21.4+k3s1",
					"v1.21.3-rc1+k3s1",
					"v1.23.7+k3s1",
				},
				expectedLowest: "v1.21.3-rc1+k3s1",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			a := assert.New(t)
			var plan = &plan.Plan{
				Machines: map[string]*capi.Machine{},
			}
			rand.Seed(time.Now().UnixNano())
			versions := test.args.versions
			// Shuffle the versions to really test the function.
			rand.Shuffle(len(versions), func(i, j int) { versions[i], versions[j] = versions[j], versions[i] })
			for i, v := range versions {
				plan.Machines[fmt.Sprintf("machine%d", i)] = &capi.Machine{
					Status: capi.MachineStatus{
						NodeInfo: &v1.NodeSystemInfo{
							KubeletVersion: v,
						},
					},
				}
			}
			lowestV := getLowestMachineKubeletVersion(plan)
			if len(test.args.versions) > 0 {
				a.NotNil(lowestV)
				expectedLowest, err := semver.NewVersion(test.args.expectedLowest)
				if a.NoError(err) {
					a.Equal(lowestV.String(), expectedLowest.String())
				}
			} else {
				a.Nil(lowestV)
			}
		})
	}
}

func Test_getInstallerImage(t *testing.T) {
	tests := []struct {
		name         string
		expected     string
		controlPlane *rkev1.RKEControlPlane
	}{
		{
			name:     "default",
			expected: "rancher/system-agent-installer-rke2:v1.25.7-rke2r1",
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.25.7+rke2r1",
				},
			},
		},
		{
			name:     "cluster private registry - machine global",
			expected: "test.rancher.io/rancher/system-agent-installer-rke2:v1.25.7-rke2r1",
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					ClusterConfiguration: rkev1.ClusterConfiguration{
						MachineGlobalConfig: rkev1.GenericMap{
							Data: map[string]any{
								"system-default-registry": "test.rancher.io",
							},
						},
					},
					KubernetesVersion: "v1.25.7+rke2r1",
				},
			},
		},
		{
			name:     "cluster private registry - machine selector",
			expected: "test.rancher.io/rancher/system-agent-installer-rke2:v1.25.7-rke2r1",
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					ClusterConfiguration: rkev1.ClusterConfiguration{
						MachineSelectorConfig: []rkev1.RKESystemConfig{
							{
								Config: rkev1.GenericMap{
									Data: map[string]any{
										"system-default-registry": "test.rancher.io",
									},
								},
							},
						},
					},
					KubernetesVersion: "v1.25.7+rke2r1",
				},
			},
		},
		{
			name:     "cluster private registry - prefer machine global",
			expected: "test.rancher.io/rancher/system-agent-installer-rke2:v1.25.7-rke2r1",
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					ClusterConfiguration: rkev1.ClusterConfiguration{
						MachineGlobalConfig: rkev1.GenericMap{
							Data: map[string]any{
								"system-default-registry": "test.rancher.io",
							},
						},
						MachineSelectorConfig: []rkev1.RKESystemConfig{
							{
								Config: rkev1.GenericMap{
									Data: map[string]any{
										"system-default-registry": "test2.rancher.io",
									},
								},
							},
						},
					},
					KubernetesVersion: "v1.25.7+rke2r1",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var planner Planner
			planner.retrievalFunctions.ImageResolver = image.ResolveWithControlPlane
			planner.retrievalFunctions.SystemAgentImage = func() string { return "rancher/system-agent-installer-" }
			planner.retrievalFunctions.GetBootstrapManifests = func(cp *rkev1.RKEControlPlane) ([]plan.File, error) { return nil, nil }

			assert.Equal(t, tt.expected, planner.getInstallerImage(tt.controlPlane))
		})
	}
}

func Test_renderArgAndMount(t *testing.T) {
	tests := []struct {
		name            string
		inputArg        interface{}
		inputMount      interface{}
		inputSecurePort string
		inputCertDir    string
		controlPlane    *rkev1.RKEControlPlane
		expectedArgs    []string
		expectedMount   []string
	}{
		{
			name:            "test default K3s KCM rendering",
			inputSecurePort: DefaultKubeControllerManagerDefaultSecurePort,
			inputCertDir:    DefaultKubeControllerManagerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+k3s1",
				},
			},
			expectedArgs:  []string{CertDirArgument + "=" + fmt.Sprintf("%s/%s", "/var/lib/rancher/k3s", DefaultKubeControllerManagerCertDir), SecurePortArgument + "=" + DefaultKubeControllerManagerDefaultSecurePort},
			expectedMount: []string{},
		},
		{
			name:            "test custom K3s KCM cert-dir",
			inputArg:        "cert-dir=/tmp",
			inputSecurePort: DefaultKubeControllerManagerDefaultSecurePort,
			inputCertDir:    DefaultKubeControllerManagerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+k3s1",
				},
			},
			expectedArgs:  []string{"cert-dir=/tmp", SecurePortArgument + "=" + DefaultKubeControllerManagerDefaultSecurePort},
			expectedMount: []string{},
		},
		{
			name:            "test custom K3s KCM tls-cert-file",
			inputArg:        "tls-cert-file=/mycustomfile.crt",
			inputSecurePort: DefaultKubeControllerManagerDefaultSecurePort,
			inputCertDir:    DefaultKubeControllerManagerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+k3s1",
				},
			},
			expectedArgs:  []string{"tls-cert-file=/mycustomfile.crt", SecurePortArgument + "=" + DefaultKubeControllerManagerDefaultSecurePort},
			expectedMount: []string{},
		},
		{
			name:            "test custom K3s KCM cert-dir with surrounding bogus data in input args",
			inputArg:        []string{"bogus", "cert-dir=/tmp", "data:"},
			inputSecurePort: DefaultKubeControllerManagerDefaultSecurePort,
			inputCertDir:    DefaultKubeControllerManagerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+k3s1",
				},
			},
			expectedArgs:  []string{"bogus", "cert-dir=/tmp", "data:", SecurePortArgument + "=" + DefaultKubeControllerManagerDefaultSecurePort},
			expectedMount: []string{},
		},
		{
			name:            "test custom K3s KCM tls-cert-file with surrounding bogus data in input args",
			inputArg:        []string{"bogus=", "tls-cert-file=/mycustomfile.crt", "data"},
			inputSecurePort: DefaultKubeControllerManagerDefaultSecurePort,
			inputCertDir:    DefaultKubeControllerManagerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+k3s1",
				},
			},
			expectedArgs:  []string{"bogus=", "tls-cert-file=/mycustomfile.crt", "data", SecurePortArgument + "=" + DefaultKubeControllerManagerDefaultSecurePort},
			expectedMount: []string{},
		},
		{
			name:            "test default RKE2 KCM rendering",
			inputSecurePort: DefaultKubeControllerManagerDefaultSecurePort,
			inputCertDir:    DefaultKubeControllerManagerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+rke2r1",
				},
			},
			expectedArgs:  []string{CertDirArgument + "=" + fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeControllerManagerCertDir), SecurePortArgument + "=" + DefaultKubeControllerManagerDefaultSecurePort},
			expectedMount: []string{fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeControllerManagerCertDir) + ":" + fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeControllerManagerCertDir)},
		},
		{
			name:            "test custom RKE2 KCM cert-dir",
			inputArg:        "cert-dir=/tmp",
			inputSecurePort: DefaultKubeControllerManagerDefaultSecurePort,
			inputCertDir:    DefaultKubeControllerManagerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+rke2r1",
				},
			},
			expectedArgs:  []string{"cert-dir=/tmp", SecurePortArgument + "=" + DefaultKubeControllerManagerDefaultSecurePort},
			expectedMount: []string{"/tmp:/tmp"},
		},
		{
			name:            "test custom RKE2 KCM tls-cert-file",
			inputArg:        "tls-cert-file=/somedir/mycustomfile.crt",
			inputSecurePort: DefaultKubeControllerManagerDefaultSecurePort,
			inputCertDir:    DefaultKubeControllerManagerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+rke2r1",
				},
			},
			expectedArgs:  []string{"tls-cert-file=/somedir/mycustomfile.crt", SecurePortArgument + "=" + DefaultKubeControllerManagerDefaultSecurePort},
			expectedMount: []string{"/somedir:/somedir"},
		},
		{
			name:            "test custom RKE2 KCM cert-dir with surrounding bogus data in input args",
			inputArg:        []string{"bogus", "cert-dir=/tmp", "data:"},
			inputSecurePort: DefaultKubeControllerManagerDefaultSecurePort,
			inputCertDir:    DefaultKubeControllerManagerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+rke2r1",
				},
			},
			expectedArgs:  []string{"bogus", "cert-dir=/tmp", "data:", SecurePortArgument + "=" + DefaultKubeControllerManagerDefaultSecurePort},
			expectedMount: []string{"/tmp:/tmp"},
		},
		{
			name:            "test custom RKE2 KCM tls-cert-file with surrounding bogus data in input args",
			inputArg:        []string{"bogus=", "tls-cert-file=/mycustomfile.crt", "data"},
			inputSecurePort: DefaultKubeControllerManagerDefaultSecurePort,
			inputCertDir:    DefaultKubeControllerManagerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+rke2r1",
				},
			},
			expectedArgs:  []string{"bogus=", "tls-cert-file=/mycustomfile.crt", "data", SecurePortArgument + "=" + DefaultKubeControllerManagerDefaultSecurePort},
			expectedMount: []string{"/:/"}, // this is notably going to break things but it's still a good demonstration of expected value. If we ever add a validation for this in the future we need to change this test.
		},
		{
			name:            "test custom RKE2 KCM empty tls-cert-file with surrounding bogus data in input args",
			inputArg:        []string{"tls-cert-file=", "data"},
			inputSecurePort: DefaultKubeControllerManagerDefaultSecurePort,
			inputCertDir:    DefaultKubeControllerManagerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+rke2r1",
				},
			},
			expectedArgs:  []string{"tls-cert-file=", "data", CertDirArgument + "=" + fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeControllerManagerCertDir), SecurePortArgument + "=" + DefaultKubeControllerManagerDefaultSecurePort},
			expectedMount: []string{fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeControllerManagerCertDir) + ":" + fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeControllerManagerCertDir)},
		},
		{
			name:            "test custom RKE2 KCM empty cert-dir with surrounding bogus data in input args",
			inputArg:        []string{"cert-dir=", "data"},
			inputSecurePort: DefaultKubeControllerManagerDefaultSecurePort,
			inputCertDir:    DefaultKubeControllerManagerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+rke2r1",
				},
			},
			expectedArgs:  []string{"cert-dir=", "data", CertDirArgument + "=" + fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeControllerManagerCertDir), SecurePortArgument + "=" + DefaultKubeControllerManagerDefaultSecurePort},
			expectedMount: []string{fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeControllerManagerCertDir) + ":" + fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeControllerManagerCertDir)},
		},
		{
			name:            "test default K3s kube-scheduler rendering",
			inputSecurePort: DefaultKubeSchedulerDefaultSecurePort,
			inputCertDir:    DefaultKubeSchedulerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+k3s1",
				},
			},
			expectedArgs:  []string{CertDirArgument + "=" + fmt.Sprintf("%s/%s", "/var/lib/rancher/k3s", DefaultKubeSchedulerCertDir), SecurePortArgument + "=" + DefaultKubeSchedulerDefaultSecurePort},
			expectedMount: []string{},
		},
		{
			name:            "test custom K3s kube-scheduler cert-dir",
			inputArg:        "cert-dir=/tmp",
			inputSecurePort: DefaultKubeSchedulerDefaultSecurePort,
			inputCertDir:    DefaultKubeSchedulerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+k3s1",
				},
			},
			expectedArgs:  []string{"cert-dir=/tmp", SecurePortArgument + "=" + DefaultKubeSchedulerDefaultSecurePort},
			expectedMount: []string{},
		},
		{
			name:            "test custom K3s kube-scheduler tls-cert-file",
			inputArg:        "tls-cert-file=/mycustomfile.crt",
			inputSecurePort: DefaultKubeSchedulerDefaultSecurePort,
			inputCertDir:    DefaultKubeSchedulerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+k3s1",
				},
			},
			expectedArgs:  []string{"tls-cert-file=/mycustomfile.crt", SecurePortArgument + "=" + DefaultKubeSchedulerDefaultSecurePort},
			expectedMount: []string{},
		},
		{
			name:            "test custom K3s kube-scheduler cert-dir with surrounding bogus data in input args",
			inputArg:        []string{"bogus", "cert-dir=/tmp", "data:"},
			inputSecurePort: DefaultKubeSchedulerDefaultSecurePort,
			inputCertDir:    DefaultKubeSchedulerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+k3s1",
				},
			},
			expectedArgs:  []string{"bogus", "cert-dir=/tmp", "data:", SecurePortArgument + "=" + DefaultKubeSchedulerDefaultSecurePort},
			expectedMount: []string{},
		},
		{
			name:            "test custom K3s kube-scheduler tls-cert-file with surrounding bogus data in input args",
			inputArg:        []string{"bogus=", "tls-cert-file=/mycustomfile.crt", "data"},
			inputSecurePort: DefaultKubeSchedulerDefaultSecurePort,
			inputCertDir:    DefaultKubeSchedulerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+k3s1",
				},
			},
			expectedArgs:  []string{"bogus=", "tls-cert-file=/mycustomfile.crt", "data", SecurePortArgument + "=" + DefaultKubeSchedulerDefaultSecurePort},
			expectedMount: []string{},
		},
		{
			name:            "test default RKE2 kube-scheduler rendering",
			inputSecurePort: DefaultKubeSchedulerDefaultSecurePort,
			inputCertDir:    DefaultKubeSchedulerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+rke2r1",
				},
			},
			expectedArgs:  []string{CertDirArgument + "=" + fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeSchedulerCertDir), SecurePortArgument + "=" + DefaultKubeSchedulerDefaultSecurePort},
			expectedMount: []string{fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeSchedulerCertDir) + ":" + fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeSchedulerCertDir)},
		},
		{
			name:            "test custom RKE2 kube-scheduler cert-dir",
			inputArg:        "cert-dir=/tmp",
			inputSecurePort: DefaultKubeSchedulerDefaultSecurePort,
			inputCertDir:    DefaultKubeSchedulerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+rke2r1",
				},
			},
			expectedArgs:  []string{"cert-dir=/tmp", SecurePortArgument + "=" + DefaultKubeSchedulerDefaultSecurePort},
			expectedMount: []string{"/tmp:/tmp"},
		},
		{
			name:            "test custom RKE2 kube-scheduler tls-cert-file",
			inputArg:        "tls-cert-file=/somedir/mycustomfile.crt",
			inputSecurePort: DefaultKubeSchedulerDefaultSecurePort,
			inputCertDir:    DefaultKubeSchedulerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+rke2r1",
				},
			},
			expectedArgs:  []string{"tls-cert-file=/somedir/mycustomfile.crt", SecurePortArgument + "=" + DefaultKubeSchedulerDefaultSecurePort},
			expectedMount: []string{"/somedir:/somedir"},
		},
		{
			name:            "test custom RKE2 kube-scheduler cert-dir with surrounding bogus data in input args",
			inputArg:        []string{"bogus", "cert-dir=/tmp", "data:"},
			inputSecurePort: DefaultKubeSchedulerDefaultSecurePort,
			inputCertDir:    DefaultKubeSchedulerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+rke2r1",
				},
			},
			expectedArgs:  []string{"bogus", "cert-dir=/tmp", "data:", SecurePortArgument + "=" + DefaultKubeSchedulerDefaultSecurePort},
			expectedMount: []string{"/tmp:/tmp"},
		},
		{
			name:            "test custom RKE2 kube-scheduler tls-cert-file with surrounding bogus data in input args",
			inputArg:        []string{"bogus=", "tls-cert-file=/mycustomfile.crt", "data"},
			inputSecurePort: DefaultKubeSchedulerDefaultSecurePort,
			inputCertDir:    DefaultKubeSchedulerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+rke2r1",
				},
			},
			expectedArgs:  []string{"bogus=", "tls-cert-file=/mycustomfile.crt", "data", SecurePortArgument + "=" + DefaultKubeSchedulerDefaultSecurePort},
			expectedMount: []string{"/:/"}, // this is notably going to break things but it's still a good demonstration of expected value. If we ever add a validation for this in the future we need to change this test.
		},
		{
			name:            "test custom RKE2 kube-scheduler empty tls-cert-file with surrounding bogus data in input args",
			inputArg:        []string{"tls-cert-file=", "data"},
			inputSecurePort: DefaultKubeSchedulerDefaultSecurePort,
			inputCertDir:    DefaultKubeSchedulerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+rke2r1",
				},
			},
			expectedArgs:  []string{"tls-cert-file=", "data", CertDirArgument + "=" + fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeSchedulerCertDir), SecurePortArgument + "=" + DefaultKubeSchedulerDefaultSecurePort},
			expectedMount: []string{fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeSchedulerCertDir) + ":" + fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeSchedulerCertDir)},
		},
		{
			name:            "test custom RKE2 kube-scheduler empty cert-dir with surrounding bogus data in input args",
			inputArg:        []string{"cert-dir=", "data"},
			inputSecurePort: DefaultKubeSchedulerDefaultSecurePort,
			inputCertDir:    DefaultKubeSchedulerCertDir,
			controlPlane: &rkev1.RKEControlPlane{
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion: "v1.28.8+rke2r1",
				},
			},
			expectedArgs:  []string{"cert-dir=", "data", CertDirArgument + "=" + fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeSchedulerCertDir), SecurePortArgument + "=" + DefaultKubeSchedulerDefaultSecurePort},
			expectedMount: []string{fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeSchedulerCertDir) + ":" + fmt.Sprintf("%s/%s", "/var/lib/rancher/rke2", DefaultKubeSchedulerCertDir)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args, mounts := renderArgAndMount(tt.inputArg, tt.inputMount, tt.controlPlane, tt.inputSecurePort, tt.inputCertDir)
			assert.Equal(t, tt.expectedArgs, args, tt.name)
			assert.Equal(t, tt.expectedMount, mounts, tt.name)
		})
	}
}
