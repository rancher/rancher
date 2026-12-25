package capr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/rancher/channelserver/pkg/model"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	provv1 "github.com/rancher/rancher/pkg/apis/provisioning.cattle.io/v1"
	rkev1 "github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1"
	"github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1/plan"
	"github.com/rancher/rancher/pkg/channelserver"
	capicontrollers "github.com/rancher/rancher/pkg/generated/controllers/cluster.x-k8s.io/v1beta2"
	provcontrollers "github.com/rancher/rancher/pkg/generated/controllers/provisioning.cattle.io/v1"
	rkecontroller "github.com/rancher/rancher/pkg/generated/controllers/rke.cattle.io/v1"
	"github.com/rancher/rancher/pkg/serviceaccounttoken"
	"github.com/rancher/wrangler/v3/pkg/condition"
	"github.com/rancher/wrangler/v3/pkg/data"
	"github.com/rancher/wrangler/v3/pkg/data/convert"
	corecontrollers "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
	"github.com/rancher/wrangler/v3/pkg/generic"
	"github.com/rancher/wrangler/v3/pkg/name"
	"github.com/rancher/wrangler/v3/pkg/summary"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	capi "sigs.k8s.io/cluster-api/api/core/v1beta2"
	capiutils "sigs.k8s.io/cluster-api/util"
	capiconditions "sigs.k8s.io/cluster-api/util/conditions"
	capiconditionsv1beta1 "sigs.k8s.io/cluster-api/util/conditions/deprecated/v1beta1"
)

const (
	AddressAnnotation                      = "rke.cattle.io/address"
	BootstrapTokenLastAccessTimeAnnotation = "rke.cattle.io/last-access-timestamp"
	BootstrapTokenAnnotation               = "rke.cattle.io/bootstrap-token"
	ClusterNameLabel                       = "rke.cattle.io/cluster-name"
	// ClusterSpecAnnotation is used to define the cluster spec used to generate the rkecontrolplane object as an annotation on the object
	ClusterSpecAnnotation                      = "rke.cattle.io/cluster-spec"
	ControlPlaneRoleLabel                      = "rke.cattle.io/control-plane-role"
	DrainAnnotation                            = "rke.cattle.io/drain-options"
	DrainDoneAnnotation                        = "rke.cattle.io/drain-done"
	DrainErrorAnnotation                       = "rke.cattle.io/drain-error"
	EtcdRoleLabel                              = "rke.cattle.io/etcd-role"
	EtcdIsVoterCondition                       = corev1.NodeConditionType("EtcdIsVoter")
	ForceRemoveEtcdAnnotation                  = "rke.cattle.io/etcd-force-remove"
	HostnameLengthLimitAnnotation              = "rke.cattle.io/hostname-length-limit"
	InitNodeLabel                              = "rke.cattle.io/init-node"
	InitNodeMachineIDLabel                     = "rke.cattle.io/init-node-machine-id"
	InternalAddressAnnotation                  = "rke.cattle.io/internal-address"
	InvalidatedBootstrapTokenAnnotation        = "rke.cattle.io/bootstrap-token-invalidated"
	JoinURLAutosetDisabled                     = "rke.cattle.io/join-url-autoset-disabled"
	JoinURLAnnotation                          = "rke.cattle.io/join-url"
	JoinedToAnnotation                         = "rke.cattle.io/joined-to"
	LabelsAnnotation                           = "rke.cattle.io/labels"
	MachineIDLabel                             = "rke.cattle.io/machine-id"
	MachineNameLabel                           = "rke.cattle.io/machine-name"
	MachineTemplateHashLabel                   = "rke.cattle.io/machine-template-hash"
	RKEMachinePoolNameLabel                    = "rke.cattle.io/rke-machine-pool-name"
	MachineNamespaceLabel                      = "rke.cattle.io/machine-namespace"
	MachineRequestType                         = "rke.cattle.io/machine-request"
	MachineUIDLabel                            = "rke.cattle.io/machine"
	NodeNameLabel                              = "rke.cattle.io/node-name"
	PlanSecret                                 = "rke.cattle.io/plan-secret-name"
	PostDrainAnnotation                        = "rke.cattle.io/post-drain"
	PreDrainAnnotation                         = "rke.cattle.io/pre-drain"
	RoleLabel                                  = "rke.cattle.io/service-account-role"
	TaintsAnnotation                           = "rke.cattle.io/taints"
	UnCordonAnnotation                         = "rke.cattle.io/uncordon"
	WorkerRoleLabel                            = "rke.cattle.io/worker-role"
	AuthorizedObjectAnnotation                 = "rke.cattle.io/object-authorized-for-clusters"
	AuthorizedObjectSelectorAnnotation         = "rke.cattle.io/object-authorized-for-clusters-selector"
	DeleteMissingCustomMachinesAfterAnnotation = "rke.cattle.io/delete-missing-custom-machines-after"

	SnapshotNameAnnotation      = "etcdsnapshot.rke.io/snapshot-name"
	SnapshotTokenHashAnnotation = "rke.cattle.io/snapshot-token-hash"

	// RestoreModeOptionsAnnotation holds the comma-joined list of restore modes a snapshot can be
	// restored with. It is written by the snapshotbackpopulate controller, which resolves each mode's
	// selector against the resources captured in the snapshot's metadata, and read by the
	// etcdsnapshotrestore operations controller to validate a requested mode.
	RestoreModeOptionsAnnotation = "etcdsnapshot.rke.io/restore-mode-options"

	JoinServerImplausible = "implausible"

	SecretTypeMachinePlan  = "rke.cattle.io/machine-plan"
	SecretTypeClusterState = "rke.cattle.io/cluster-state"
	SecretTypeBootstrap    = "rke.cattle.io/bootstrap"

	// CAPIClusterOwnerLabel and CAPIClusterOwnerNSLabel are stamped by rancher-turtles on the
	// mgmtv3.Cluster shell that represents an imported CAPI cluster. Presence of both labels
	// (with non-empty values) identifies a CAPI-native caller; the values point at the real
	// CAPI Cluster.
	CAPIClusterOwnerLabel   = "cluster-api.cattle.io/capi-cluster-owner"
	CAPIClusterOwnerNSLabel = "cluster-api.cattle.io/capi-cluster-owner-ns"

	MachineTemplateClonedFromGroupVersionAnn = "rke.cattle.io/cloned-from-group-version"
	MachineTemplateClonedFromKindAnn         = "rke.cattle.io/cloned-from-kind"
	MachineTemplateClonedFromNameAnn         = "rke.cattle.io/cloned-from-name"

	// BackupLabel is added to secrets to make sure they are included in backups when created in a namespace other than fleet-default
	BackupLabel = "resources.cattle.io/backup"

	CattleOSLabel    = "cattle.io/os"
	DefaultMachineOS = "linux"
	WindowsMachineOS = "windows"

	// API Groups and Versions

	DefaultMachineConfigAPIVersion = "rke-machine-config.cattle.io/v1"

	// RKEMachineAPIGroup contains kinds for rancher-provisioned, aka node-driver, machine and machineTemplate
	RKEMachineAPIGroup   = "rke-machine.cattle.io"
	RKEMachineAPIVersion = "rke-machine.cattle.io/v1"

	RKEAPIGroup   = "rke.cattle.io"
	RKEAPIVersion = "rke.cattle.io/v1"

	// Kinds

	RKEBootstrapKind = "RKEBootstrap"

	// Conditions

	// Provisioned indicates whether the cluster or control plane has been provisioned.
	// Used on: provisioning.cattle.io/v1 Cluster, rke.cattle.io/v1 RKEControlPlane
	Provisioned = condition.Cond("Provisioned")

	// Stable indicates whether we can safely copy the Ready condition to the management.cluster.cattle.io/v3 cluster.
	// Used on: rke.cattle.io/v1 RKEControlPlane
	Stable = condition.Cond("Stable")

	// Updated indicates whether the cluster or control plane has been updated to the desired state.
	// Used on: provisioning.cattle.io/v1 Cluster, rke.cattle.io/v1 RKEControlPlane
	Updated = condition.Cond("Updated")

	// Reconciled indicates whether the resource has been successfully reconciled by its controller.
	// Used on: cluster.x-k8s.io/v1beta2 Machine, rke.cattle.io/v1 RKEControlPlane
	Reconciled = condition.Cond("Reconciled")

	// Ready indicates whether the resource is ready to serve its purpose.
	// Used on: rke.cattle.io/v1 RKEControlPlane, rke.cattle.io/v1 CustomMachine
	Ready = condition.Cond("Ready")

	// Waiting indicates that a removal operation is waiting for dependents to be cleaned up.
	// Used on: provisioning.cattle.io/v1 Cluster, rke.cattle.io/v1 RKEControlPlane
	Waiting = condition.Cond("Waiting")

	// Pending indicates that a removal operation is pending.
	// Used on: provisioning.cattle.io/v1 Cluster, rke.cattle.io/v1 RKEControlPlane
	Pending = condition.Cond("Pending")

	// Removed indicates that the resource has been successfully removed.
	// Used on: provisioning.cattle.io/v1 Cluster, rke.cattle.io/v1 RKEControlPlane
	Removed = condition.Cond("Removed")

	// PlanApplied indicates whether the assigned plan has been applied to the machine.
	// Used on: cluster.x-k8s.io/v1beta2 Machine
	PlanApplied = condition.Cond("PlanApplied")

	// InfrastructureReady indicates whether the machine's infrastructure provider has completed provisioning.
	// Read-only in Rancher; set by CAPI infrastructure provider controllers.
	// Used on: cluster.x-k8s.io/v1beta2 Machine
	InfrastructureReady = condition.Cond(capi.InfrastructureReadyCondition)

	// SystemUpgradeControllerReady indicates whether the system-upgrade-controller is deployed and ready.
	// Used on: rke.cattle.io/v1 RKEControlPlane
	SystemUpgradeControllerReady = condition.Cond("SystemUpgradeControllerReady")

	// Bootstrapped indicates whether the control plane has completed its bootstrap process.
	// Used on: rke.cattle.io/v1 RKEControlPlane
	Bootstrapped = condition.Cond("Bootstrapped")

	// MachineDeploymentMachinesReadyCondition indicates whether all machines in the deployment are ready.
	// Read-only in Rancher; set by CAPI controllers.
	// Used on: cluster.x-k8s.io/v1beta2 MachineDeployment
	MachineDeploymentMachinesReadyCondition = condition.Cond(capi.MachineDeploymentMachinesReadyCondition)

	// ClusterAutoscalerDeploymentReady indicates whether the cluster autoscaler deployment is ready.
	// Used on: provisioning.cattle.io/v1 Cluster
	ClusterAutoscalerDeploymentReady = condition.Cond("ClusterAutoscalerDeploymentReady")

	// ClusterAutoscalerEnabledAnnotation is an annotation used to enable cluster autoscaling for a cluster.
	// this is set on the CAPI Cluster object in order to trigger the controllers to set up the autoscaler
	// dependencies and install the chart.
	ClusterAutoscalerEnabledAnnotation = "provisioning.cattle.io/cluster-autoscaler-enabled"

	// ClusterAutoscalerPausedAnnotation is an annotation used to pause cluster autoscaling for a cluster
	// it triggers a scale-down of the cluster-autoscaler chart in the downstream cluster
	ClusterAutoscalerPausedAnnotation = "provisioning.cattle.io/cluster-autoscaler-paused"

	// RKE2PrimeEnabledAnnotation is a per-cluster annotation that overrides the global
	// rke2-provisioning-prime-default setting. When explicitly set to "true" or "false", it takes
	// precedence over the global setting. If absent, the global setting applies.
	// On upgrade, existing RKE2 clusters receive this annotation set to "false" so their behavior
	// is unchanged.
	RKE2PrimeEnabledAnnotation = "provisioning.cattle.io/rke2-prime-enabled"

	RuntimeK3S  = "k3s"
	RuntimeRKE2 = "rke2"

	K3sKubectlPath          = "/usr/local/bin/kubectl"
	K3sKubeconfigPath       = "/etc/rancher/k3s/k3s.yaml"
	RKE2RelativeKubectlPath = "bin/kubectl"
	RKE2KubeconfigPath      = "/etc/rancher/rke2/rke2.yaml"

	RoleBootstrap = "bootstrap"
	RolePlan      = "plan"

	MaxHelmReleaseNameLength = 53

	MinimumHostnameLengthLimit = 10
	MaximumHostnameLengthLimit = 63

	SystemAgentDataDirEnvVar = "CATTLE_AGENT_VAR_DIR"

	// various sync-related annotations for the secret-sync mechanism
	SyncAnnotation             = "provisioning.cattle.io/sync"
	SyncPreBootstrapAnnotation = "provisioning.cattle.io/sync-bootstrap"
	SyncNamespaceAnnotation    = "provisioning.cattle.io/sync-target-namespace"
	SyncNameAnnotation         = "provisioning.cattle.io/sync-target-name"
	SyncedAtAnnotation         = "provisioning.cattle.io/synced-at"
)

var (
	ErrNoMachineOwnerRef            = errors.New("no machine owner ref")
	ErrNoMatchingControllerOwnerRef = errors.New("no matching controller owner ref")
	labelAnnotationMatch            = regexp.MustCompile(`^((rke\.cattle\.io)|((?:machine\.)?cluster\.x-k8s\.io))/`)
	windowsDrivers                  = map[string]struct{}{
		"vmwarevsphere": {},
	}
)

// WindowsCheck return a bool based on if the driver is marked as
// supporting Windows
func WindowsCheck(driver string) bool {
	_, ok := windowsDrivers[driver]
	return ok
}

func MachineStateSecretName(machineName string) string {
	return name.SafeConcatName(machineName, "machine", "state")
}

func GetMachineByOwner(machineCache capicontrollers.MachineCache, obj metav1.Object) (*capi.Machine, error) {
	for _, owner := range obj.GetOwnerReferences() {
		if owner.APIVersion == capi.GroupVersion.String() && owner.Kind == "Machine" {
			return machineCache.Get(obj.GetNamespace(), owner.Name)
		}
	}

	return nil, ErrNoMachineOwnerRef
}

// GetKubectlAndKubeconfigPaths returns the corresponding kubectl/kubeconfig paths for a downstream node for the given
// RKEControlPlane.
func GetKubectlAndKubeconfigPaths(controlPlane *rkev1.RKEControlPlane) (string, string) {
	switch GetRuntime(controlPlane.Spec.KubernetesVersion) {
	case RuntimeK3S:
		return K3sKubectlPath, K3sKubeconfigPath
	case RuntimeRKE2:
		return path.Join(GetDistroDataDir(controlPlane), RKE2RelativeKubectlPath), RKE2KubeconfigPath
	}
	return "", ""
}

func GetRuntimeCommand(kubernetesVersion string) string {
	return strings.ToLower(GetRuntime(kubernetesVersion))
}

func GetRuntimeServerUnit(kubernetesVersion string) string {
	if GetRuntime(kubernetesVersion) == RuntimeK3S {
		return RuntimeK3S
	}
	return RuntimeRKE2 + "-server"
}

func GetRuntimeAgentUnit(kubernetesVersion string) string {
	return GetRuntimeCommand(kubernetesVersion) + "-agent"
}

func GetRuntimeEnv(kubernetesVersion string) string {
	return strings.ToUpper(GetRuntime(kubernetesVersion))
}

func GetRuntime(kubernetesVersion string) string {
	if strings.Contains(kubernetesVersion, RuntimeK3S) {
		return RuntimeK3S
	}
	return RuntimeRKE2
}

func GetKDMReleaseData(ctx context.Context, controlPlane *rkev1.RKEControlPlane) *model.Release {
	if controlPlane == nil || controlPlane.Spec.KubernetesVersion == "" {
		return nil
	}
	release := channelserver.GetReleaseConfigByRuntimeAndVersion(ctx, GetRuntime(controlPlane.Spec.KubernetesVersion), controlPlane.Spec.KubernetesVersion)
	if len(release.ServerArgs) == 0 || len(release.AgentArgs) == 0 {
		return nil
	}
	return &release
}

// GetProvisioningClusterFromCAPICluster finds the provisioning cluster associated with a CAPI cluster by checking its owner references.
func GetProvisioningClusterFromCAPICluster(cluster *capi.Cluster, clusterCache provcontrollers.ClusterCache) (*provv1.Cluster, error) {
	var (
		target *provv1.Cluster
		err    error
	)

	for _, owner := range cluster.OwnerReferences {
		if owner.APIVersion != "provisioning.cattle.io/v1" && owner.Kind != "Cluster" {
			continue
		}
		target, err = clusterCache.Get(cluster.Namespace, owner.Name)
		break
	}
	if err != nil {
		return nil, err
	}

	return target, nil
}

// GetFeatureVersion retrieves a feature version (string) for a given controlPlane based on the version/runtime of the project. It will return 0.0.0 (semver) if the KDM data is valid, but the featureVersion isn't defined.
func GetFeatureVersion(ctx context.Context, controlPlane *rkev1.RKEControlPlane, featureKey string) (string, error) {
	if controlPlane == nil {
		return "", fmt.Errorf("error retrieving feature version as controlPlane was nil")
	}

	release := GetKDMReleaseData(ctx, controlPlane)
	if release == nil {
		return "", fmt.Errorf("KDM release data was nil for controlplane %s/%s", controlPlane.Namespace, controlPlane.Name)
	}

	version := release.FeatureVersions[featureKey]
	if version == "" {
		version = "0.0.0"
	}

	return version, nil
}

func GetRuntimeSupervisorPort(kubernetesVersion string) int {
	if GetRuntime(kubernetesVersion) == RuntimeRKE2 {
		return 9345
	}
	return 6443
}

func GetLoopbackAddress(controlPlane *rkev1.RKEControlPlane) string {
	stackPreference := rkev1.DefaultStackPreference
	if networking := controlPlane.Spec.Networking; networking != nil && networking.StackPreference != "" {
		stackPreference = networking.StackPreference
	}
	if stackPreference == rkev1.SingleStackIPv6Preference {
		return "[::1]"
	}
	if stackPreference == rkev1.DualStackPreference {
		return "localhost"
	}
	return "127.0.0.1"
}

func GetDistroDataDir(controlPlane *rkev1.RKEControlPlane) string {
	if controlPlane.Spec.DataDirectories.K8sDistro != "" {
		return controlPlane.Spec.DataDirectories.K8sDistro
	}
	return fmt.Sprintf("/var/lib/rancher/%s", GetRuntime(controlPlane.Spec.KubernetesVersion))
}

func GetProvisioningDataDir(spec *rkev1.ClusterConfiguration) string {
	if spec.DataDirectories.Provisioning != "" {
		return spec.DataDirectories.Provisioning
	}
	return "/var/lib/rancher/capr"
}

func GetSystemAgentDataDir(spec *rkev1.ClusterConfiguration) string {
	if spec.DataDirectories.SystemAgent != "" {
		return spec.DataDirectories.SystemAgent
	}
	return "/var/lib/rancher/agent"
}

// ShellQuote returns s as one literal word for a POSIX shell. It returns s unchanged when every
// character is a letter, a digit, or one of "_@+:,./-", so existing plans for normal paths keep
// the same bytes. Otherwise, it wraps s in single quotes and escapes each single quote.
func ShellQuote(s string) string {
	safe := s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !strings.ContainsRune("_@+:,./-", r)
	})
	if safe {
		return s
	}
	return ShellSingleQuote(s)
}

// ShellSingleQuote returns s as one literal word for a POSIX shell. It always wraps s in single quotes
// and escapes each single quote.
func ShellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var validEnvVarName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// IsValidEnvVarName reports whether name is a valid POSIX shell identifier. It is also a valid name for
// the "$env:NAME=" form in PowerShell. A leading "$env:" prefix is not part of the name.
func IsValidEnvVarName(name string) bool {
	return validEnvVarName.MatchString(name)
}

// PowerShellQuote returns s as one literal string for PowerShell. It uses single quotes and doubles
// every character that PowerShell treats as a single quote, including the Unicode curly quotes.
func PowerShellQuote(s string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for _, r := range s {
		b.WriteRune(r)
		switch r {
		case '\'', '\u2018', '\u2019', '\u201A', '\u201B':
			// PowerShell escapes a quote inside a single-quoted string by doubling it.
			// For example, it's becomes it''s.
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

func IsOwnedByMachine(bootstrapCache rkecontroller.RKEBootstrapCache, machineName string, sa *corev1.ServiceAccount) (bool, error) {
	for _, owner := range sa.OwnerReferences {
		// CAPI-native path (turtles-imported clusters): the plan SA is owned directly by the
		// CAPI Machine — there is no RKEBootstrap in the chain.
		if owner.Kind == "Machine" && owner.Name == machineName {
			return true, nil
		}
		// v2prov path: planSA → RKEBootstrap → CAPI Machine.
		if owner.Kind == RKEBootstrapKind {
			bootstrap, err := bootstrapCache.Get(sa.Namespace, owner.Name)
			if err != nil {
				return false, err
			}
			for _, owner := range bootstrap.OwnerReferences {
				if owner.Kind == "Machine" && owner.Name == machineName {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

// PlanSACheck checks the given plan service account to ensure that it matches the machine that is passed,
// and makes sure that the plan service account is owned by the machine in question.
func PlanSACheck(bootstrapCache rkecontroller.RKEBootstrapCache, machineName string, planSA *corev1.ServiceAccount) error {
	if planSA == nil {
		return fmt.Errorf("planSA was nil during planSA check for machineName %s", machineName)
	}
	if machineName == "" {
		return fmt.Errorf("planSA %s/%s compared machine name was blank", planSA.Namespace, planSA.Name)
	}
	if planSA.Labels[MachineNameLabel] != machineName ||
		planSA.Labels[RoleLabel] != RolePlan ||
		planSA.Labels[PlanSecret] == "" {
		return fmt.Errorf("planSA %s/%s does not have correct labels", planSA.Namespace, planSA.Name)
	}
	if foundParent, err := IsOwnedByMachine(bootstrapCache, machineName, planSA); err != nil {
		return err
	} else if !foundParent {
		return fmt.Errorf("planSA %s/%s no parent found for planSA, was not owned by machine %s", planSA.Namespace, planSA.Name, machineName)
	}
	return nil
}

// GetPlanSecretName will return the plan secret name that is assigned to the plan service account
func GetPlanSecretName(planSA *corev1.ServiceAccount) (string, error) {
	if planSA == nil {
		return "", fmt.Errorf("planSA was nil")
	}
	if planSA.Labels[PlanSecret] == "" {
		return "", fmt.Errorf("planSA %s/%s plan secret label was not set", planSA.Namespace, planSA.Name)
	}
	return planSA.Labels[PlanSecret], nil
}

// GetPlanServiceAccountTokenSecret retrieves the secret that corresponds to the plan service account that is passed in. It will create a secret if one does not
// already exist for the plan service account.
func GetPlanServiceAccountTokenSecret(secretClient corecontrollers.SecretController, k8s kubernetes.Interface, planSA *corev1.ServiceAccount) (*corev1.Secret, bool, error) {
	if planSA == nil {
		return nil, false, fmt.Errorf("planSA was nil")
	}
	secret, err := serviceaccounttoken.EnsureSecretForServiceAccount(context.Background(), secretClient.Cache(), k8s.CoreV1(), k8s.CoreV1(), planSA)
	if err != nil {
		return nil, false, fmt.Errorf("error ensuring secret for service account [%s:%s]: %w", planSA.Namespace, planSA.Name, err)
	}
	return secret, true, nil
}

func PlanSecretFromBootstrapName(bootstrapName string) string {
	return name.SafeConcatName(bootstrapName, "machine", "plan")
}

func DoRemoveAndUpdateStatus(obj metav1.Object, doRemove func() (string, error), enqueueAfter func(string, string, time.Duration)) error {
	if !Provisioned.IsTrue(obj) || !Waiting.IsTrue(obj) || !Pending.IsTrue(obj) || !Updated.IsTrue(obj) {
		// Ensure the Removed obj appears in the UI.
		Provisioned.SetStatus(obj, "True")
		Waiting.SetStatus(obj, "True")
		Pending.SetStatus(obj, "True")
		Updated.SetStatus(obj, "True")
	}
	message, err := doRemove()
	if errors.Is(err, generic.ErrSkip) {
		// If generic.ErrSkip is returned, we don't want to update the status.
		return err
	}

	if err != nil {
		Removed.SetError(obj, "", err)
	} else if message == "" {
		Removed.SetStatusBool(obj, true)
		Removed.Reason(obj, "")
		Removed.Message(obj, "")
	} else {
		Removed.SetStatus(obj, "Unknown")
		Removed.Reason(obj, "Waiting")
		Removed.Message(obj, message)
		enqueueAfter(obj.GetNamespace(), obj.GetName(), 5*time.Second)
		// generic.ErrSkip will mark the cluster as reconciled, but not remove the finalizer.
		// The finalizer shouldn't be removed until other objects have all been removed.
		err = generic.ErrSkip
	}

	return err
}

func GetMachineDeletionStatus(machines []*capi.Machine) (string, error) {
	sort.Slice(machines, func(i, j int) bool {
		return machines[i].Name < machines[j].Name
	})
	for _, machine := range machines {
		cond := capiconditions.Get(machine, capi.MachineDeletingCondition)
		if cond != nil && cond.Status == metav1.ConditionTrue && cond.Reason == capi.MachineDeletingInternalErrorReason {
			return "", fmt.Errorf("error deleting machine [%s], machine must be deleted manually", machine.Name)
		}
		return fmt.Sprintf("waiting for machine [%s] to delete", machine.Name), nil
	}

	return "", nil
}

func CopyPlanMetadataToSecret(secret *corev1.Secret, metadata *plan.Metadata) {
	if metadata == nil {
		return
	}
	if secret.Labels == nil {
		secret.Labels = map[string]string{}
	}
	if secret.Annotations == nil {
		secret.Annotations = map[string]string{}
	}

	CopyMap(secret.Labels, metadata.Labels)
	CopyMap(secret.Annotations, metadata.Annotations)
}

// CopyMap will copy the items from source to destination. It will only copy items that have keys that start with
// rke.cattle.io/, cluster.x-k8s.io/. or machine.cluster.x-k8s.io/.
func CopyMap(destination map[string]string, source map[string]string) {
	CopyMapWithExcludes(destination, source, nil)
}

// CopyMapWithExcludes will copy the items from source to destination, excluding all items whose keys are in excludes.
// It will only copy items that have keys that start with rke.cattle.io/, cluster.x-k8s.io/. or
// machine.cluster.x-k8s.io/.
func CopyMapWithExcludes(destination map[string]string, source map[string]string, excludes map[string]struct{}) {
	for k, v := range source {
		if !labelAnnotationMatch.MatchString(k) {
			continue
		}
		if _, ok := excludes[k]; !ok {
			destination[k] = v
		}
	}
}

func SortedKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

var errNilObject = errors.New("cannot get capi cluster for nil object")

// GetCAPIClusterFromLabel takes a runtime.Object and will attempt to find the label denoting which capi cluster it
// belongs to.
// If the object is nil, it cannot access to object or type metas, or the label is not present, it returns an error.
// If the object has the expected label, it will return the capi cluster object.
func GetCAPIClusterFromLabel(obj runtime.Object, cache capicontrollers.ClusterCache) (*capi.Cluster, error) {
	if obj == nil {
		return nil, errNilObject
	}
	data, err := data.Convert(obj)
	if err != nil {
		return nil, err
	}
	clusterName := data.String("metadata", "labels", capi.ClusterNameLabel)
	if clusterName != "" {
		return cache.Get(data.String("metadata", "namespace"), clusterName)
	}
	return nil, fmt.Errorf("%s label not present on %s: %s/%s", capi.ClusterNameLabel, obj.GetObjectKind().GroupVersionKind().Kind, data.String("metadata", "namespace"), data.String("metadata", "name"))
}

// GetOwnerCAPICluster takes an obj and will attempt to find the capi cluster owner reference.
// If the object is nil, it cannot access to object or type metas, the owner reference Kind or APIVersion do not match,
// or the object could not be found, it returns an error.
// If the owner reference exists and is valid, it will return the owning capi cluster object.
func GetOwnerCAPICluster(obj runtime.Object, cache capicontrollers.ClusterCache) (*capi.Cluster, error) {
	ref, namespace, err := GetOwnerFromGVK(capi.GroupVersion.String(), "Cluster", obj)
	if err != nil {
		return nil, err
	}
	return cache.Get(namespace, ref.Name)
}

// GetOwnerCAPIMachine takes an obj and will attempt to find the capi machine owner reference.
// If the object is nil, it cannot access to object or type metas, the owner reference Kind or APIVersion do not match,
// or the object could not be found, it returns an error.
// If the owner reference exists and is valid, it will return the owning capi machine object.
func GetOwnerCAPIMachine(obj runtime.Object, cache capicontrollers.MachineCache) (*capi.Machine, error) {
	ref, namespace, err := GetOwnerFromGVK(capi.GroupVersion.String(), "Machine", obj)
	if err != nil {
		return nil, err
	}
	return cache.Get(namespace, ref.Name)
}

// GetOwnerCAPIMachineSet takes an obj and will attempt to find the capi machine set owner reference.
// If the object is nil, it cannot access to object or type metas, the owner reference Kind or APIVersion do not match,
// or the object could not be found, it returns an error.
// If the owner reference exists and is valid, it will return the owning capi machine object.
func GetOwnerCAPIMachineSet(obj runtime.Object, cache capicontrollers.MachineSetCache) (*capi.MachineSet, error) {
	ref, namespace, err := GetOwnerFromGVK(capi.GroupVersion.String(), "MachineSet", obj)
	if err != nil {
		return nil, err
	}
	return cache.Get(namespace, ref.Name)
}

// GetOwnerFromGVK takes a runtime.Object, and will search for a controlling owner reference of kind apiVersion.
// If the object is nil, it cannot access to object or type metas, the owner reference Kind or APIVersion do not match,
// or the object could not be found, it returns an ErrNoMatchingControllerOwnerRef error.
// If the owner reference exists and is valid, it will return the owner reference and the namespace it belongs to.
// This function is resilient to CAPI v1.13.1+ changes where the controller flag may not be set on owner references.
// It will first try to find a controller-flagged owner reference, and if that fails, fall back to matching by kind and apiVersion.
func GetOwnerFromGVK(groupVersion, kind string, obj runtime.Object) (*metav1.OwnerReference, string, error) {
	if obj == nil {
		return nil, "", errNilObject
	}
	objMeta, err := meta.Accessor(obj)
	if err != nil {
		return nil, "", err
	}

	// find the controller-flagged owner reference
	ref := metav1.GetControllerOf(objMeta)
	if ref != nil && ref.Kind == kind && ref.APIVersion == groupVersion {
		return ref, objMeta.GetNamespace(), nil
	}

	// Fallback: search for an owner reference that matches by kind and apiVersion
	for _, owner := range objMeta.GetOwnerReferences() {
		if owner.Kind == kind &&
			owner.APIVersion == groupVersion {
			ownerCopy := owner
			return &ownerCopy, objMeta.GetNamespace(), nil
		}
	}

	return nil, "", ErrNoMatchingControllerOwnerRef
}

// SafeConcatName takes a maximum length and set of strings, it returns a string
// representing the concatenation of the given strings which is at most maxLength long.
// If a given set of strings exceeds the maxLength parameter, the concatenated string will be truncated and
// a hash will be prepended so that the result is at most maxLength long.
// If the maxLength parameter is equal to or less than 5, the string will simply be shortened with no additional hash added.
// TODO; move this updated logic into wrangler, where it belongs.
func SafeConcatName(maxLength int, name ...string) string {

	hashLength := 6

	fullPath := strings.Join(name, "-")
	if len(fullPath) <= maxLength {
		return fullPath
	}

	if maxLength == 0 {
		return ""
	}

	if maxLength <= 5 {
		return fullPath[:maxLength]
	}

	digest := sha256.Sum256([]byte(fullPath))

	// since we trailingCharacterIndex the string in the middle, the last char may not be compatible with what is expected in k8s
	// we are checking and if necessary removing the last char
	trailingCharacterIndex := maxLength - (hashLength + 1)
	if trailingCharacterIndex < 0 {
		trailingCharacterIndex = 0
	}
	c := fullPath[trailingCharacterIndex]

	if 'a' <= c && c <= 'z' || '0' <= c && c <= '9' {
		remainingString := fullPath[0 : maxLength-(hashLength)]
		hash := hex.EncodeToString(digest[0:])[0 : hashLength-1]
		if remainingString == "" {
			// if we've completely converted the input into a hash don't append '-'
			return hash
		}
		return remainingString + "-" + hash
	}

	return fullPath[0:maxLength-(hashLength+1)] + "-" + hex.EncodeToString(digest[0:])[0:hashLength]
}

// ShouldPreBootstrap determines whether the given cluster should enter the pre-bootstrap flow.
// Until the cluster is marked pre-bootstrapped, always run the flow so every pre-bootstrap controller
// gets a chance to do its work.
func ShouldPreBootstrap(cluster *v3.Cluster) bool {
	if v3.ClusterConditionPreBootstrapped.IsTrue(cluster) {
		return false
	}

	if cluster.Spec.FleetWorkspaceName == "" {
		return false
	}

	return true
}

// AuthorizedClusterNames returns the authorized cluster names from a comma-separated annotation value.
func AuthorizedClusterNames(authorizedClusters string) []string {
	if authorizedClusters == "" {
		return nil
	}

	var clusterNames []string
	for _, authorizedCluster := range strings.Split(authorizedClusters, ",") {
		clusterName := strings.TrimSpace(authorizedCluster)
		if clusterName == "" {
			continue
		}
		clusterNames = append(clusterNames, clusterName)
	}

	return clusterNames
}

// ClusterAuthorizedForSecret checks whether a cluster name appears in a comma-separated list of authorized clusters.
func ClusterAuthorizedForSecret(authorizedClusters, clusterName string) bool {
	if clusterName == "" {
		return false
	}

	for _, authorizedCluster := range AuthorizedClusterNames(authorizedClusters) {
		if authorizedCluster == clusterName {
			return true
		}
	}

	return false
}

// AutoscalerEnabledByCAPI looks at the cluster object for the ClusterAutoscalerEnabledAnnotation, and
// then checks each MachineDeployment for the capi autoscaler min/max size annotations. It returns true if
// the cluster has autoscaling enabled + one of the machineDeployments has the min/max annotations.
func AutoscalerEnabledByCAPI(cluster *capi.Cluster, mds []*capi.MachineDeployment) bool {
	// first see if the autoscaling is "on" for the capi cluster
	if cluster.Annotations[ClusterAutoscalerEnabledAnnotation] != "true" {
		return false
	}

	// then check to see if there are actually any of the appropriate annotations on the machineDeployments
	for _, md := range mds {
		if md.Annotations[capi.AutoscalerMinSizeAnnotation] != "" &&
			md.Annotations[capi.AutoscalerMaxSizeAnnotation] != "" {
			return true
		}
	}

	return false
}

// AutoscalerEnabledByProvisioningCluster returns true if the autoscaling fields are set on any of the RKEMachinePools
func AutoscalerEnabledByProvisioningCluster(cluster *provv1.Cluster) bool {
	if cluster.Spec.RKEConfig == nil || len(cluster.Spec.RKEConfig.MachinePools) == 0 {
		return false
	}

	for _, pool := range cluster.Spec.RKEConfig.MachinePools {
		if pool.AutoscalingMinSize != nil && pool.AutoscalingMaxSize != nil {
			return true
		}
	}

	return false
}

// FormatWindowsEnvVar accepts a corev1.EnvVar and returns a string to be used in either
// a Powershell script or the Rancher planner, indicated by the isPlanVariable parameter.
// This function automatically configures the '$env:' prefix for a given environment variable,
// automatically prefixes boolean values with '$', and writes string variables for a PowerShell script as
// single-quoted literals, so PowerShell never expands the value. Plan variables are not quoted, because the
// system-agent sets them as literal environment entries, and their surrounding double quotes are removed.
// If the provided variable name incorrectly uses either '$env:' or '$' for the given isPlanVariable
// value, it will be removed. The caller must check the name with IsValidEnvVarName.
func FormatWindowsEnvVar(envVar corev1.EnvVar, isPlanVariable bool) string {
	lowerValue := strings.ToLower(envVar.Value)
	isBool := lowerValue == "$true" || lowerValue == "$false" ||
		lowerValue == "true" || lowerValue == "false"

	// remove any user provided prefixes
	envVar.Name = strings.TrimPrefix(envVar.Name, "$env:")

	if !isBool {
		// Non-boolean variables are always treated as strings,
		// even numbers
		if isPlanVariable {
			return fmt.Sprintf("%s=%s", envVar.Name, strings.Trim(envVar.Value, "\""))
		}

		return fmt.Sprintf("$env:%s=%s", envVar.Name, PowerShellQuote(envVar.Value))
	}

	if !isPlanVariable {
		if !strings.HasPrefix(envVar.Value, "$") {
			envVar.Value = "$" + envVar.Value
		}
		return fmt.Sprintf("$env:%s=%s", envVar.Name, envVar.Value)
	}

	envVar.Value = strings.Trim(envVar.Value, "$")

	return fmt.Sprintf("%s=%s", envVar.Name, envVar.Value)
}

func ToOwnerReference(typeMeta metav1.TypeMeta, objectMeta metav1.ObjectMeta) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion:         typeMeta.APIVersion,
		Kind:               typeMeta.Kind,
		Name:               objectMeta.Name,
		UID:                objectMeta.UID,
		Controller:         &[]bool{true}[0],
		BlockOwnerDeletion: &[]bool{true}[0],
	}
}

func GetCondition(d data.Object, conditionType string) *summary.Condition {
	for _, cond := range summary.GetUnstructuredConditions(d) {
		if cond.Type() == conditionType {
			return &cond
		}
	}

	return nil
}

func InsertOrUpdateCondition(d data.Object, desiredCondition summary.Condition) (bool, error) {
	for _, cond := range summary.GetUnstructuredConditions(d) {
		if desiredCondition.Equals(cond) {
			return false, nil
		}
	}

	// The conditions must be converted to a map so that DeepCopyJSONValue will
	// recognize it as a map instead of a data.Object.
	newCond, err := convert.EncodeToMap(desiredCondition.Object)
	if err != nil {
		return false, err
	}

	dConditions := d.Slice("status", "conditions")
	conditions := make([]interface{}, len(dConditions))
	found := false
	for i, cond := range dConditions {
		if cond.String("type") == desiredCondition.Type() {
			conditions[i] = newCond
			found = true
		} else {
			conditions[i], err = convert.EncodeToMap(cond)
			if err != nil {
				return false, err
			}
		}
	}

	if !found {
		conditions = append(conditions, newCond)
	}
	d.SetNested(conditions, "status", "conditions")

	return true, nil
}

// CAPIConditionSetter is an interface satisfied by all CAPI resource types (e.g., Machine, Cluster,
// MachineDeployment, MachineSet) that support both v1beta2 and deprecated v1beta1 conditions.
type CAPIConditionSetter interface {
	capiconditions.Setter
	capiconditionsv1beta1.Setter
}

// SetCAPIResourceCondition sets the given metav1.Condition on a CAPI resource's .status.conditions (v1beta2)
// and syncs it to .status.deprecated.v1beta1.conditions for backward compatibility.
func SetCAPIResourceCondition(obj CAPIConditionSetter, condition metav1.Condition) {
	if capiutils.IsNil(obj) {
		return
	}

	// Set the condition on the v1beta2 status.conditions
	capiconditions.Set(obj, condition)

	// Sync the condition to .status.deprecated.v1beta1.conditions
	v1beta1Cond := capi.Condition{
		Type:               capi.ConditionType(condition.Type),
		Status:             corev1.ConditionStatus(condition.Status),
		LastTransitionTime: condition.LastTransitionTime,
		Reason:             condition.Reason,
		Message:            condition.Message,
	}

	capiconditionsv1beta1.Set(obj, &v1beta1Cond)
}
