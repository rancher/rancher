package cluster

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	mgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	v1 "github.com/rancher/rancher/pkg/apis/provisioning.cattle.io/v1"
	"github.com/rancher/rancher/pkg/apis/provisioning.cattle.io/v1/snapshotutil"
	rkev1 "github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1"
	"github.com/rancher/rancher/pkg/webhook/admission"
	"github.com/rancher/rancher/pkg/webhook/clients"
	v3 "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	provcontrollers "github.com/rancher/rancher/pkg/generated/controllers/provisioning.cattle.io/v1"
	rkecontrollers "github.com/rancher/rancher/pkg/generated/controllers/rke.cattle.io/v1"
	psa "github.com/rancher/rancher/pkg/webhook/podsecurityadmission"
	"github.com/rancher/rancher/pkg/webhook/resources/common"
	corev1controller "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
	"github.com/rancher/wrangler/v3/pkg/kv"
	admissionv1 "k8s.io/api/admission/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	authv1 "k8s.io/api/authorization/v1"
	k8sv1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	authorizationv1 "k8s.io/client-go/kubernetes/typed/authorization/v1"
	"k8s.io/utils/trace"
)

const (
	globalNamespace         = "cattle-global-data"
	systemAgentVarDirEnvVar = "CATTLE_AGENT_VAR_DIR"
	failureStatus           = "Failure"
	localCluster            = "local"

	// mgmtClusterNameAnn is the annotation that a user sets on a provisioning cluster to choose the name of the
	// management cluster that Rancher generates for it.
	mgmtClusterNameAnn = "provisioning.cattle.io/management-cluster-name"

	// mgmtClusterNameIndex is the name of the provisioning cluster cache index. It maps a management cluster name
	// to the provisioning clusters that request it in mgmtClusterNameAnn or use it in status.clusterName.
	mgmtClusterNameIndex = "mgmt-cluster-name"

	// authorizedObjectSelectorAnnotation mirrors capr.AuthorizedObjectSelectorAnnotation in rancher/rancher.
	authorizedObjectSelectorAnnotation = "rke.cattle.io/object-authorized-for-clusters-selector"
)

var (
	mgmtNameRegex  = regexp.MustCompile("^c-[a-z0-9]{5}$")
	fleetNameRegex = regexp.MustCompile("^[^-][-a-z0-9]+$")

	// requestedMgmtNameRegex matches the format `c-m-<8-char>`, where the 8-character string contains only
	// lowercase letters and numbers.
	requestedMgmtNameRegex = regexp.MustCompile("^c-m-[a-z0-9]{8}$")

	annotationsFieldPath = field.NewPath("metadata", "annotations")
)

// NewProvisioningClusterValidator returns a new validator for provisioning clusters
func NewProvisioningClusterValidator(client *clients.Clients) *ProvisioningClusterValidator {
	client.Provisioning.Cluster().Cache().AddIndexer(mgmtClusterNameIndex, provClusterByMgmtClusterName)
	return &ProvisioningClusterValidator{
		admitter: provisioningAdmitter{
			sar:               client.K8s.AuthorizationV1().SubjectAccessReviews(),
			sourceAuthorizer:  client.Authorizer,
			mgmtClusterClient: client.Management.Cluster(),
			provClusterCache:  client.Provisioning.Cluster().Cache(),
			secretClient:      client.Core.Secret(),
			configMapClient:   client.Core.ConfigMap(),
			secretCache:       client.Core.Secret().Cache(),
			psactCache:        client.Management.PodSecurityAdmissionConfigurationTemplate().Cache(),
			featureCache:      client.Management.Feature().Cache(),
			etcdSnapshotCache: client.RKE.ETCDSnapshot().Cache(),
		},
	}
}

type ProvisioningClusterValidator struct {
	admitter provisioningAdmitter
}

// GVR returns the GroupVersionKind for this CRD.
func (p *ProvisioningClusterValidator) GVR() schema.GroupVersionResource {
	return gvr
}

// Operations returns list of operations handled by this validator.
func (p *ProvisioningClusterValidator) Operations() []admissionregistrationv1.OperationType {
	return []admissionregistrationv1.OperationType{admissionregistrationv1.Update, admissionregistrationv1.Create, admissionregistrationv1.Delete}
}

// ValidatingWebhook returns the ValidatingWebhook used for this CRD.
func (p *ProvisioningClusterValidator) ValidatingWebhook(clientConfig admissionregistrationv1.WebhookClientConfig) []admissionregistrationv1.ValidatingWebhook {
	return []admissionregistrationv1.ValidatingWebhook{*admission.NewDefaultValidatingWebhook(p, clientConfig, admissionregistrationv1.NamespacedScope, p.Operations())}
}

// Admitters returns the admitter objects used to validate provisioning clusters.
func (p *ProvisioningClusterValidator) Admitters() []admission.Admitter {
	return []admission.Admitter{&p.admitter}
}

type provisioningAdmitter struct {
	sar               authorizationv1.SubjectAccessReviewInterface
	sourceAuthorizer  authorizer.Authorizer
	mgmtClusterClient v3.ClusterClient
	provClusterCache  provcontrollers.ClusterCache
	secretClient      corev1controller.SecretController
	configMapClient   corev1controller.ConfigMapController
	secretCache       corev1controller.SecretCache
	psactCache        v3.PodSecurityAdmissionConfigurationTemplateCache
	featureCache      v3.FeatureCache
	etcdSnapshotCache rkecontrollers.ETCDSnapshotCache
}

// Admit handles the webhook admission request sent to this webhook.
func (p *provisioningAdmitter) Admit(request *admission.Request) (*admissionv1.AdmissionResponse, error) {
	listTrace := trace.New("provisioningClusterValidator Admit", trace.Field{Key: "user", Value: request.UserInfo.Username})
	defer listTrace.LogIfLong(admission.SlowTraceDuration)

	oldCluster, cluster, err := common.OldAndNewFromRequest[v1.Cluster](&request.AdmissionRequest)
	if err != nil {
		return nil, err
	}

	if request.Operation == admissionv1.Delete && oldCluster.Name == localCluster {
		// deleting "local" cluster could corrupt the cluster Rancher is deployed in
		return admission.ResponseBadRequest("local cluster may not be deleted"), nil
	}

	response := &admissionv1.AdmissionResponse{}
	if request.Operation == admissionv1.Create || request.Operation == admissionv1.Update {
		if err := p.validateClusterName(request, response, cluster); err != nil || response.Result != nil {
			return response, err
		}

		if response, err := p.validateManagementClusterName(request, oldCluster, cluster); err != nil || !response.Allowed {
			return response, err
		}

		if response := p.validateRKEConfigChanged(request, oldCluster, cluster); !response.Allowed {
			return response, nil
		}

		if err := p.validateMachinePoolNames(request, response, cluster); err != nil || response.Result != nil {
			return response, err
		}

		if response.Result = common.CheckCreatorID(request, oldCluster, cluster); response.Result != nil {
			return response, nil
		}

		if response.Result = validateACEConfig(cluster); response.Result != nil {
			return response, nil
		}

		if response.Result = common.ErrorListToStatus(validateAgentDeploymentCustomization(cluster.Spec.ClusterAgentDeploymentCustomization,
			field.NewPath("spec", "clusterAgentDeploymentCustomization"))); response.Result != nil {
			return response, nil
		}

		if response.Result = common.ErrorListToStatus(validateAgentDeploymentCustomization(cluster.Spec.FleetAgentDeploymentCustomization,
			field.NewPath("spec", "fleetAgentDeploymentCustomization"))); response.Result != nil {
			return response, nil
		}

		if response.Result = validateWebhookDeploymentCustomization(cluster); response.Result != nil {
			return response, nil
		}

		if err := p.validateCloudCredentialAccess(request, response, oldCluster, cluster); err != nil || response.Result != nil {
			return response, err
		}

		if err := p.validateMachineSelectorFilesAccess(request, response, oldCluster, cluster); err != nil || response.Result != nil {
			return response, err
		}

		if response = validateHTTPNoProxyVariable(request, oldCluster, cluster); !response.Allowed {
			return response, nil
		}

		if response = p.validateDataDirectories(request, oldCluster, cluster); !response.Allowed {
			return response, err
		}

		if response, err = p.validatePodDisruptionBudget(oldCluster, cluster); err != nil || !response.Allowed {
			return response, err
		}

		if response, err = p.validatePriorityClass(oldCluster, cluster); err != nil || !response.Allowed {
			return response, err
		}

		if response, err = p.validateS3Secret(oldCluster, cluster); err != nil || !response.Allowed {
			return response, err
		}

		if response, err = p.validateETCDSnapshotRestore(request, oldCluster, cluster); err != nil || !response.Allowed {
			return response, err
		}
	}

	if err := p.validatePSACT(request, response, cluster); err != nil || response.Result != nil {
		return response, err
	}

	response.Allowed = true
	return response, nil
}

func getEnvVar(name string, envVars []rkev1.EnvVar) *rkev1.EnvVar {
	var envVar *rkev1.EnvVar
	for _, e := range envVars {
		if e.Name == name {
			envVar = &e
		}
	}
	return envVar
}

// validateRKEConfigChanged validates that after creation, the `spec.rkeConfig` cannot be set to a non-nil value if it
// was nil, and likewise cannot be set to a nil value if it was not. The local cluster is explicitly exempted from
// setting rkeConfig from nil to not nil, as it is a valid usecase to do so for rancherd in harvester environments.
func (p *provisioningAdmitter) validateRKEConfigChanged(request *admission.Request, oldCluster, newCluster *v1.Cluster) *admissionv1.AdmissionResponse {
	if request.Operation != admissionv1.Update {
		return admission.ResponseAllowed()
	}
	if oldCluster.Spec.RKEConfig == nil && newCluster.Spec.RKEConfig != nil && oldCluster.Name != localCluster {
		return admission.ResponseBadRequest("RKEConfig cannot be changed from null after cluster creation")
	} else if oldCluster.Spec.RKEConfig != nil && newCluster.Spec.RKEConfig == nil {
		return admission.ResponseBadRequest("RKEConfig cannot be made null after cluster creation")
	}

	return admission.ResponseAllowed()
}

// validateSystemAgentDataDirectory validates the effective system agent data directory, ensuring that the intended
// previously configured "CATTLE_AGENT_VAR_DIR" is used during and post migration to the SystemAgent data directory
// field. Once this migration is performed and the field is set, the existing of the env var is completely disallowed.
func (p *provisioningAdmitter) validateSystemAgentDataDirectory(oldCluster, newCluster *v1.Cluster) *admissionv1.AdmissionResponse {
	oldSystemAgentVarDirEnvVar := getEnvVar(systemAgentVarDirEnvVar, oldCluster.Spec.AgentEnvVars)
	newSystemAgentVarDirEnvVar := getEnvVar(systemAgentVarDirEnvVar, newCluster.Spec.AgentEnvVars)
	if oldSystemAgentVarDirEnvVar != nil && oldSystemAgentVarDirEnvVar.Value != "" {
		if newCluster.Spec.RKEConfig.DataDirectories.SystemAgent != "" {
			// new envs vars must be empty and new and old must be equal in order to perform migration
			if newSystemAgentVarDirEnvVar != nil {
				return admission.ResponseBadRequest(fmt.Sprintf(`"%s" env var in "cluster.Spec.AgentEnvVars" must be removed when migrating SystemAgent data directory"`, systemAgentVarDirEnvVar))
			}
			if newCluster.Spec.RKEConfig.DataDirectories.SystemAgent != oldSystemAgentVarDirEnvVar.Value {
				return admission.ResponseBadRequest(fmt.Sprintf(`System Agent data directory must be identical to previous "%s" env var in "cluster.Spec.AgentEnvVars" during migration`, systemAgentVarDirEnvVar))
			}
			// env var was removed or changed
		} else if newSystemAgentVarDirEnvVar == nil || newSystemAgentVarDirEnvVar.Value != oldSystemAgentVarDirEnvVar.Value {
			return admission.ResponseBadRequest(fmt.Sprintf(`"%s" env var in "cluster.Spec.AgentEnvVars" cannot be changed after cluster creation"`, systemAgentVarDirEnvVar))
		}
	} else {
		// post migration
		if newCluster.Spec.RKEConfig.DataDirectories.SystemAgent != oldCluster.Spec.RKEConfig.DataDirectories.SystemAgent {
			return admission.ResponseBadRequest("System Agent data directory cannot be changed after cluster creation")
		}
		if newSystemAgentVarDirEnvVar != nil && newSystemAgentVarDirEnvVar.Value != "" {
			return admission.ResponseBadRequest(fmt.Sprintf(`"%s" env var in "cluster.Spec.AgentEnvVars" cannot be set after cluster creation"`, systemAgentVarDirEnvVar))
		}
	}

	return admission.ResponseAllowed()
}

// validateDataDirectories will ensure that data directories are properly formatted on creation, not duplicated or embed
// each other, and will also validate updates to the cluster object to ensure the data directories are not changed.
// The only exception when a data directory is allowed to be changed is if cluster.Spec.AgentEnvVars has an env var with
// a name of "CATTLE_AGENT_VAR_DIR", which Rancher will perform a one-time migration to set the
// cluster.Spec.RKEConfig.DataDirectories.SystemAgent field for the cluster. validateAgentEnvVars will ensure
// "CATTLE_AGENT_VAR_DIR" is not added, so this exception only applies to the one-time Rancher migration.
func (p *provisioningAdmitter) validateDataDirectories(request *admission.Request, oldCluster, newCluster *v1.Cluster) *admissionv1.AdmissionResponse {
	if newCluster.Spec.RKEConfig == nil {
		return admission.ResponseAllowed()
	}
	distro := newCluster.Spec.RKEConfig.DataDirectories.K8sDistro
	provisioning := newCluster.Spec.RKEConfig.DataDirectories.Provisioning
	systemAgent := newCluster.Spec.RKEConfig.DataDirectories.SystemAgent
	// cannot set "CATTLE_AGENT_VAR_DIR" on create anymore, but still valid as a field until cluster is migrated.
	if request.Operation == admissionv1.Create {
		if slices.ContainsFunc(newCluster.Spec.AgentEnvVars, func(envVar rkev1.EnvVar) bool {
			return envVar.Name == systemAgentVarDirEnvVar
		}) {
			return admission.ResponseBadRequest(
				fmt.Sprintf(`"%s" cannot be set within "cluster.Spec.RKEConfig.AgentEnvVars": use "cluster.Spec.RKEConfig.DataDirectories.SystemAgent"`, systemAgentVarDirEnvVar))
		}
		dataDirectories := map[string]string{
			"Distro":       distro,
			"Provisioning": provisioning,
			"System Agent": systemAgent,
		}
		for name, dir := range dataDirectories {
			response := common.ValidateDataDirectoryFormat(dir, name)
			if !response.Allowed {
				return response
			}
		}
		response := common.ValidateDataDirectoryHierarchy(dataDirectories)
		if !response.Allowed {
			return response
		}
		return admission.ResponseAllowed()
	}
	if request.Operation != admissionv1.Update {
		return admission.ResponseAllowed()
	}
	// possible in the harvester case, as rkeConfig is patched to be non-nil.
	if oldCluster.Spec.RKEConfig == nil {
		return admission.ResponseAllowed()
	}

	if response := p.validateSystemAgentDataDirectory(oldCluster, newCluster); !response.Allowed {
		return response
	}
	if oldCluster.Spec.RKEConfig.DataDirectories.K8sDistro != distro {
		return admission.ResponseBadRequest("Distro data directory cannot be changed after cluster creation")
	}
	if oldCluster.Spec.RKEConfig.DataDirectories.Provisioning != provisioning {
		return admission.ResponseBadRequest("Provisioning data directory cannot be changed after cluster creation")
	}

	return admission.ResponseAllowed()
}

func (p *provisioningAdmitter) validateCloudCredentialAccess(request *admission.Request, response *admissionv1.AdmissionResponse, oldCluster, newCluster *v1.Cluster) error {
	if newCluster.Spec.CloudCredentialSecretName == "" ||
		oldCluster.Spec.CloudCredentialSecretName == newCluster.Spec.CloudCredentialSecretName {
		return nil
	}

	secretNamespace, secretName := getCloudCredentialSecretInfo(newCluster.Namespace, newCluster.Spec.CloudCredentialSecretName)

	resp, err := p.sar.Create(request.Context, &authv1.SubjectAccessReview{
		Spec: authv1.SubjectAccessReviewSpec{
			ResourceAttributes: &authv1.ResourceAttributes{
				Verb:      "get",
				Version:   "v1",
				Resource:  "secrets",
				Group:     "",
				Name:      secretName,
				Namespace: secretNamespace,
			},
			User:   request.UserInfo.Username,
			Groups: request.UserInfo.Groups,
			Extra:  common.ConvertAuthnExtras(request.UserInfo.Extra),
			UID:    request.UserInfo.UID,
		},
	}, metav1.CreateOptions{})
	if err != nil {
		return err
	}

	if resp.Status.Allowed {
		return nil
	}

	response.Result = &metav1.Status{
		Status:  failureStatus,
		Message: resp.Status.Reason,
		Reason:  metav1.StatusReasonUnauthorized,
		Code:    http.StatusUnauthorized,
	}
	return nil
}

// machineSelectorFileSource identifies a source by resource type and name.
// Adding fields changes map-key equality and deduplication.
type machineSelectorFileSource struct {
	resource string
	name     string
}

// validateMachineSelectorFilesAccess requires get permission for new or changed entries and,
// when cluster labels change, unchanged sources carrying the cluster selector annotation.
func (p *provisioningAdmitter) validateMachineSelectorFilesAccess(request *admission.Request, response *admissionv1.AdmissionResponse, oldCluster, newCluster *v1.Cluster) error {
	changed, unchanged := splitMachineSelectorFiles(oldCluster, newCluster)
	labelsChanged := request.Operation == admissionv1.Update &&
		!equality.Semantic.DeepEqual(oldCluster.Labels, newCluster.Labels)
	seen := make(map[machineSelectorFileSource]struct{})
	// Changed sources come first so deduplication preserves their required check.
	sources := appendDistinctSources(nil, seen, changed)
	numChanged := len(sources)
	// Label changes also require examining unchanged sources for the selector annotation.
	if labelsChanged {
		sources = appendDistinctSources(sources, seen, unchanged)
	}
	// Check sources from new or changed entries directly with SAR. On label changes,
	// read unchanged sources and check only those with the selector annotation.
	// Stop at the first error or denial.
	for i, source := range sources {
		fromChangedEntry := i < numChanged
		hasSelector := false
		if labelsChanged && !fromChangedEntry {
			var err error
			hasSelector, err = p.sourceHasClusterSelector(newCluster.Namespace, source)
			if err != nil {
				return err
			}
		}
		// Keep unchanged sources without the selector annotation usable without a new access check.
		if !fromChangedEntry && !hasSelector {
			continue
		}
		decision, _, err := p.sourceAuthorizer.Authorize(request.Context, authorizer.AttributesRecord{
			User:            request.User(),
			Verb:            "get",
			APIVersion:      "v1",
			Resource:        source.resource,
			Name:            source.name,
			Namespace:       newCluster.Namespace, // The planner only reads sources from the cluster's namespace.
			ResourceRequest: true,
		})
		if err != nil {
			return err
		}
		if decision == authorizer.DecisionAllow {
			continue
		}
		message := fmt.Sprintf("user %q does not have GET access to %s %s/%s referenced by machineSelectorFiles",
			request.UserInfo.Username, source.resource, newCluster.Namespace, source.name)
		if !fromChangedEntry && hasSelector {
			message += "; changing cluster labels requires GET access to sources shared by cluster selector"
		}
		response.Result = &metav1.Status{
			Status:  failureStatus,
			Message: message,
			Reason:  metav1.StatusReasonForbidden,
			Code:    http.StatusForbidden,
		}
		return nil
	}
	return nil
}

// splitMachineSelectorFiles compares whole entries, including hashes, regardless of list position.
// On create every entry is changed; the generated PSACT entry is excluded from both lists.
func splitMachineSelectorFiles(oldCluster, newCluster *v1.Cluster) (changed, unchanged []rkev1.RKEProvisioningFiles) {
	if newCluster.Spec.RKEConfig == nil || len(newCluster.Spec.RKEConfig.MachineSelectorFiles) == 0 {
		return nil, nil
	}

	var oldFiles []rkev1.RKEProvisioningFiles
	if oldCluster.Spec.RKEConfig != nil {
		oldFiles = oldCluster.Spec.RKEConfig.MachineSelectorFiles
	}

	for _, file := range newCluster.Spec.RKEConfig.MachineSelectorFiles {
		if isPSACTMachineSelectorFile(newCluster, &file) {
			continue
		}
		if slices.ContainsFunc(oldFiles, func(oldFile rkev1.RKEProvisioningFiles) bool {
			return equality.Semantic.DeepEqual(oldFile, file)
		}) {
			unchanged = append(unchanged, file)
		} else {
			changed = append(changed, file)
		}
	}
	return changed, unchanged
}

// appendDistinctSources preserves first-seen order and deduplicates by resource type and name.
func appendDistinctSources(sources []machineSelectorFileSource, seen map[machineSelectorFileSource]struct{}, files []rkev1.RKEProvisioningFiles) []machineSelectorFileSource {
	for _, file := range files {
		for _, source := range file.FileSources {
			refs := []machineSelectorFileSource{
				{resource: "secrets", name: source.Secret.Name},
				{resource: "configmaps", name: source.ConfigMap.Name},
			}
			for _, ref := range refs {
				if ref.name == "" {
					continue
				}
				if _, ok := seen[ref]; ok {
					continue
				}
				seen[ref] = struct{}{}
				sources = append(sources, ref)
			}
		}
	}
	return sources
}

// sourceHasClusterSelector reports whether the source has the cluster selector annotation.
// A missing source returns false without an error.
func (p *provisioningAdmitter) sourceHasClusterSelector(namespace string, source machineSelectorFileSource) (bool, error) {
	var object metav1.Object
	var err error
	// Read directly so stale cached annotations cannot cause an access check to be skipped.
	switch source.resource {
	case "secrets":
		object, err = p.secretClient.Get(namespace, source.name, metav1.GetOptions{})
	case "configmaps":
		object, err = p.configMapClient.Get(namespace, source.name, metav1.GetOptions{})
	default:
		return false, fmt.Errorf("unsupported machineSelectorFiles resource %q", source.resource)
	}
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to read %s %s/%s: %w", source.resource, namespace, source.name, err)
	}
	_, present := object.GetAnnotations()[authorizedObjectSelectorAnnotation]
	return present, nil
}

// isPSACTMachineSelectorFile matches the complete generated PSACT entry, ignoring
// only hashes. A matching secret name alone must not exempt user-defined files.
// The mutator manages this entry and its Secret, so users do not need read access to it.
func isPSACTMachineSelectorFile(cluster *v1.Cluster, file *rkev1.RKEProvisioningFiles) bool {
	if cluster.Spec.DefaultPodSecurityAdmissionConfigurationTemplateName == "" {
		return false
	}

	expected := machineSelectorFileForPSA(fmt.Sprintf(secretName, cluster.Name),
		fmt.Sprintf(mountPath, getRuntime(cluster.Spec.KubernetesVersion)), "")
	file = file.DeepCopy()
	cleanupHash(file)
	return equality.Semantic.DeepEqual(expected, file)
}

// getCloudCredentialSecretInfo returns the namespace and name of the secret based off the old cloud cred or new style
// cloud cred
func getCloudCredentialSecretInfo(namespace, name string) (string, string) {
	globalNS, globalName := kv.Split(name, ":")
	if globalName != "" && globalNS == globalNamespace {
		return globalNS, globalName
	}
	return namespace, name
}

func (p *provisioningAdmitter) validateClusterName(request *admission.Request, response *admissionv1.AdmissionResponse, cluster *v1.Cluster) error {
	if request.Operation != admissionv1.Create {
		return nil
	}

	// Look for an existing management cluster with the same name. If a management cluster with the given name does not
	// exist, then it should be checked that the provisioning cluster the user is trying to create is not of the form
	// "c-xxxxx" because names of that form are reserved for "legacy" management clusters.
	_, err := p.mgmtClusterClient.Get(cluster.Name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if !isValidName(cluster.Name, cluster.Namespace, err == nil) {
		response.Result = &metav1.Status{
			Status:  failureStatus,
			Message: "cluster name must be between 2 and 63 characters, must not begin with a hyphen, cannot be \"local\" nor of the form \"c-xxxxx\", and can only contain lowercase alphanumeric characters or ' - '",
			Reason:  metav1.StatusReasonInvalid,
			Code:    http.StatusUnprocessableEntity,
		}
	}

	return nil
}

// validateManagementClusterName validates the provisioning.cattle.io/management-cluster-name annotation.
// On create, the value must be a valid and unused management cluster name.
// On update, the annotation must not change.
func (p *provisioningAdmitter) validateManagementClusterName(request *admission.Request, oldCluster, cluster *v1.Cluster) (*admissionv1.AdmissionResponse, error) {
	switch request.Operation {
	case admissionv1.Create:
		return p.validateManagementClusterNameOnCreate(cluster)
	case admissionv1.Update:
		return validateManagementClusterNameUnchanged(oldCluster, cluster), nil
	}
	return admission.ResponseAllowed(), nil
}

func (p *provisioningAdmitter) validateManagementClusterNameOnCreate(cluster *v1.Cluster) (*admissionv1.AdmissionResponse, error) {
	name := cluster.Annotations[mgmtClusterNameAnn]
	if name == "" {
		return admission.ResponseAllowed(), nil
	}

	invalid := func(detail string) *admissionv1.AdmissionResponse {
		return admission.ResponseBadRequest(field.Invalid(annotationsFieldPath, name, detail).Error())
	}

	if !requestedMgmtNameRegex.MatchString(name) {
		return invalid("Management cluster names must use the format `c-m-<8-char>`, " +
			"where the 8-character string contains only lowercase letters and numbers"), nil
	}

	// Management clusters are cluster-scoped, so the name must be unique.
	mgmtCluster, err := p.mgmtClusterClient.Get(name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("failed to get management cluster %s: %w", name, err)
	}
	if err == nil {
		// Restoring a backup creates the management cluster before the provisioning cluster. Allow the name if the
		// management cluster already belongs to this provisioning cluster.
		if !isManagementClusterOwnedBy(mgmtCluster, cluster) {
			return invalid("a management cluster with this name already exists"), nil
		}
		if mgmtCluster.DeletionTimestamp != nil {
			return invalid("the management cluster with this name is being deleted"), nil
		}
	}

	// Another provisioning cluster must not request the name in its annotation or already use it in its status.
	// Only clusters that set one of these values are in the index.
	provClusters, err := p.provClusterCache.GetByIndex(mgmtClusterNameIndex, name)
	if err != nil {
		return nil, fmt.Errorf("failed to get provisioning clusters by management cluster name %s: %w", name, err)
	}
	for _, other := range provClusters {
		if other.Namespace != cluster.Namespace || other.Name != cluster.Name {
			return invalid("this management cluster name is already requested or used by another provisioning cluster"), nil
		}
	}

	return admission.ResponseAllowed(), nil
}

// provClusterByMgmtClusterName indexes a provisioning cluster by the management cluster name that it requests in the
// annotation and by the one that it uses in the status. It skips empty values. The status covers a cluster whose
// management cluster is gone, because Rancher recreates the management cluster with the name from the status.
func provClusterByMgmtClusterName(cluster *v1.Cluster) ([]string, error) {
	var names []string
	annotationName := cluster.Annotations[mgmtClusterNameAnn]
	if annotationName != "" {
		names = append(names, annotationName)
	}
	if statusName := cluster.Status.ClusterName; statusName != "" && statusName != annotationName {
		names = append(names, statusName)
	}
	return names, nil
}

// isManagementClusterOwnedBy returns true if the owner annotations of the management cluster point to the
// provisioning cluster.
func isManagementClusterOwnedBy(mgmtCluster *mgmtv3.Cluster, cluster *v1.Cluster) bool {
	annotations := mgmtCluster.Annotations
	return annotations["objectset.rio.cattle.io/owner-gvk"] == gvr.GroupVersion().WithKind("Cluster").String() &&
		annotations["objectset.rio.cattle.io/owner-namespace"] == cluster.Namespace &&
		annotations["objectset.rio.cattle.io/owner-name"] == cluster.Name
}

// validateManagementClusterNameUnchanged rejects any change to the management cluster name annotation, including
// adding and removing it, on updating a provisioning cluster.
func validateManagementClusterNameUnchanged(oldCluster, cluster *v1.Cluster) *admissionv1.AdmissionResponse {
	oldValue, oldSet := oldCluster.Annotations[mgmtClusterNameAnn]
	newValue, newSet := cluster.Annotations[mgmtClusterNameAnn]
	if oldSet == newSet && oldValue == newValue {
		return admission.ResponseAllowed()
	}
	return admission.ResponseBadRequest(field.Invalid(annotationsFieldPath, mgmtClusterNameAnn, "annotation is immutable").Error())
}

func validateHTTPNoProxyVariable(request *admission.Request, oldCluster, newCluster *v1.Cluster) *admissionv1.AdmissionResponse {
	switch request.Operation {
	case admissionv1.Create:
		proxyValue := retrieveNoProxy(newCluster)
		if proxyValue != "" && strings.Contains(proxyValue, " ") {
			return admission.ResponseBadRequest("Malformed NO_PROXY environment variable value format: detected whitespace in value. Value must be a comma-delimited string with no spaces containing one or more IP address prefixes (1.2.3.4, 1.2.3.4:80), IP address prefixes in CIDR notation (1.2.3.4/8), domain names, or special DNS labels (*)")
		}
	case admissionv1.Update:
		// Block updating existing clusters with a malformed NO_PROXY, but
		// don't block existing clusters which already have a malformed value.
		oldProxyValue := retrieveNoProxy(oldCluster)
		newProxyValue := retrieveNoProxy(newCluster)

		alreadyHadSpaces := oldProxyValue != "" && strings.Contains(oldProxyValue, " ")
		currentlyContainsSpaces := newProxyValue != "" && strings.Contains(newProxyValue, " ")
		if !alreadyHadSpaces && currentlyContainsSpaces {
			return admission.ResponseBadRequest("Malformed NO_PROXY environment variable value format: detected whitespace in value. Value must be a comma-delimited string with no spaces containing one or more IP address prefixes (1.2.3.4, 1.2.3.4:80), IP address prefixes in CIDR notation (1.2.3.4/8), domain names, or special DNS labels (*)")
		}
	}

	return admission.ResponseAllowed()
}

func (p *provisioningAdmitter) validateMachinePoolNames(request *admission.Request, response *admissionv1.AdmissionResponse, cluster *v1.Cluster) error {
	if request.Operation != admissionv1.Create {
		return nil
	}

	if cluster.Spec.RKEConfig == nil {
		return nil
	}

	for _, pool := range cluster.Spec.RKEConfig.MachinePools {
		if len(pool.Name) > 63 {
			response.Result = &metav1.Status{
				Status:  failureStatus,
				Message: "pool name must be 63 characters or fewer",
				Reason:  metav1.StatusReasonInvalid,
				Code:    http.StatusUnprocessableEntity,
			}
			break
		}
	}

	return nil
}

// validatePSACT validate if the cluster and underlying secret are configured properly when PSACT is enabled or disabled
func (p *provisioningAdmitter) validatePSACT(request *admission.Request, response *admissionv1.AdmissionResponse, cluster *v1.Cluster) error {
	if cluster.Name == localCluster || cluster.Spec.RKEConfig == nil {
		return nil
	}

	// The mutating webhook skips its PSACT side effects on dry-run: the
	// admission-config secret is not written or deleted, and the cluster
	// fields derived from it are not set or dropped. Checks against that
	// mutator-produced state therefore skip on dry-run too (see the dryRun
	// gates below), while the pure input checks (kubernetes version floor,
	// template existence) still run, so invalid input is denied in the
	// preview exactly as it would be on a real request.
	dryRun := request.DryRun != nil && *request.DryRun

	name := fmt.Sprintf(secretName, cluster.Name)
	mountPath := fmt.Sprintf(mountPath, getRuntime(cluster.Spec.KubernetesVersion))
	templateName := cluster.Spec.DefaultPodSecurityAdmissionConfigurationTemplateName

	switch request.Operation {
	case admissionv1.Delete:
		if dryRun {
			// The only check below is that the mutator deleted the
			// admission-config secret, which it does not do on dry-run.
			return nil
		}
		_, err := p.secretCache.Get(cluster.Namespace, name)
		if err == nil {
			return fmt.Errorf("[provisioning cluster validator] the secret %s still exists in the cluster", name)
		}
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("[provisioning cluster validator] failed to validate if the secret exists: %w", err)
		}
		return nil
	case admissionv1.Create, admissionv1.Update:
		if cluster.DeletionTimestamp != nil {
			return nil
		}
		if templateName == "" {
			if dryRun {
				// Every check below verifies the mutator's cleanup for a
				// cluster without a template — secret deleted, PSA fields
				// dropped — none of which happens on dry-run.
				return nil
			}
			// validate that the secret does not exist
			_, err := p.secretCache.Get(cluster.Namespace, name)
			if err == nil {
				return fmt.Errorf("[provisioning cluster validator] the secret %s still exists in the cluster", name)
			}
			if !apierrors.IsNotFound(err) {
				return fmt.Errorf("[provisioning cluster validator] failed to validate if the secret exists: %w", err)
			}
			// validate that the machineSelectorFile for PSA does not exist
			if machineSelectorFileExists(machineSelectorFileForPSA(name, mountPath, ""), cluster, true) {
				return fmt.Errorf("[provisioning cluster validator] machineSelectorFile for PSA should not be in the cluster Spec")
			}
			// validate that the flags are not set
			args, err := getKubeAPIServerArgs(cluster)
			if err != nil {
				return fmt.Errorf("[provisioning cluster validator] failed to get the kube-apiserver arguments: %w", err)
			}
			if keyHasValue(args, kubeAPIAdmissionConfigOption, mountPath) {
				return fmt.Errorf("[provisioning cluster validator] admission-control-config-file under kube-apiserver-arg should not be set to %s", mountPath)
			}
		} else {
			parsedVersion, err := psa.GetClusterVersion(cluster.Spec.KubernetesVersion)
			if err != nil {
				return fmt.Errorf("[provisioning cluster validator] failed to parse cluster version: %w", err)
			}
			if parsedRangeLessThan123(parsedVersion) {
				response.Result = &metav1.Status{
					Status:  failureStatus,
					Message: "PodSecurityAdmissionConfigurationTemplate(PSACT) is only supported in k8s version 1.23 and above",
					Reason:  metav1.StatusReasonBadRequest,
					Code:    http.StatusBadRequest,
				}
				return nil
			}

			// validate that the psact exists
			if _, err := p.psactCache.Get(templateName); err != nil {
				if apierrors.IsNotFound(err) {
					response.Result = &metav1.Status{
						Status:  failureStatus,
						Message: err.Error(),
						Reason:  metav1.StatusReasonBadRequest,
						Code:    http.StatusBadRequest,
					}
					return nil
				}
				return fmt.Errorf("[provisioning cluster validator] failed to get PodSecurityAdmissionConfigurationTemplate: %w", err)
			}
			if dryRun {
				// The secret and the cluster fields checked below are the
				// mutator's work, skipped on dry-run.
				return nil
			}
			// validate that the secret for PSA exists
			secret, err := p.secretCache.Get(cluster.Namespace, name)
			if err != nil {
				return fmt.Errorf("[provisioning cluster validator] failed to get secret: %w", err)
			}
			// validate that the machineSelectorFile for PSA is set
			hash := sha256.Sum256(secret.Data[secretKey])
			if !machineSelectorFileExists(machineSelectorFileForPSA(name, mountPath, base64.StdEncoding.EncodeToString(hash[:])), cluster, false) {
				return fmt.Errorf("[provisioning cluster validator] machineSelectorFile for PSA should be in the cluster Spec")
			}
			// validate that the flags are set
			args, err := getKubeAPIServerArgs(cluster)
			if err != nil {
				return fmt.Errorf("[provisioning cluster validator] failed to get the kube-apiserver arguments: %w", err)
			}
			if !keyHasValue(args, kubeAPIAdmissionConfigOption, mountPath) {
				return fmt.Errorf("[provisioning cluster validator] admission-control-config-file under kube-apiserver-arg should be set to %s", mountPath)
			}
		}
	}
	return nil
}

// validatePriorityClass validates that the Priority Class defined in the cluster SchedulingCustomization field is properly
// configured. The cluster-agent-scheduling-customization feature must be enabled to configure a Priority Class, however an existing
// Priority Class may be deleted even if the feature is disabled.
func (p *provisioningAdmitter) validatePriorityClass(oldCluster, cluster *v1.Cluster) (*admissionv1.AdmissionResponse, error) {
	for _, agentType := range common.AllAgentTypes {
		admissionResponse, err := p.validateSinglePriorityClass(oldCluster, cluster, agentType)
		if err != nil || !admissionResponse.Allowed {
			return admissionResponse, err
		}
	}
	return admission.ResponseAllowed(), nil
}

func (p *provisioningAdmitter) validateSinglePriorityClass(oldCluster, cluster *v1.Cluster, agentType common.AgentType) (*admissionv1.AdmissionResponse, error) {
	newClusterScheduling := getSchedulingCustomization(cluster, agentType)
	oldClusterScheduling := getSchedulingCustomization(oldCluster, agentType)

	var newPC, oldPC *v1.PriorityClassSpec
	if newClusterScheduling != nil {
		newPC = newClusterScheduling.PriorityClass
	}

	if oldClusterScheduling != nil {
		oldPC = oldClusterScheduling.PriorityClass
	}

	if newPC == nil {
		return admission.ResponseAllowed(), nil
	}

	featuredEnabled, err := p.featureCache.Get(common.SchedulingCustomizationFeatureName)
	if err != nil {
		return nil, fmt.Errorf("failed to determine status of '%s' feature", common.SchedulingCustomizationFeatureName)
	}

	enabled := featuredEnabled.Status.Default
	if featuredEnabled.Spec.Value != nil {
		enabled = *featuredEnabled.Spec.Value
	}

	// if the feature is disabled then we should not permit any changes between the old and new clusters other than deletion
	if !enabled && oldPC != nil {
		if reflect.DeepEqual(*oldPC, *newPC) {
			return admission.ResponseAllowed(), nil
		}
		return admission.ResponseBadRequest(fmt.Sprintf("'%s' feature is disabled, will only permit removal of Scheduling Customization fields until reenabled", common.SchedulingCustomizationFeatureName)), nil
	}

	if !enabled && oldPC == nil {
		return admission.ResponseBadRequest(fmt.Sprintf("the '%s' feature must be enabled in order to configure a Priority Class or Pod Disruption Budget", common.SchedulingCustomizationFeatureName)), nil
	}

	if newPC.PreemptionPolicy != nil && *newPC.PreemptionPolicy != k8sv1.PreemptNever && *newPC.PreemptionPolicy != k8sv1.PreemptLowerPriority && *newPC.PreemptionPolicy != "" {
		return admission.ResponseBadRequest("Priority Class Preemption value must be 'Never', 'PreemptLowerPriority', or omitted"), nil
	}

	if newPC.Value > 1000000000 {
		return admission.ResponseBadRequest("Priority Class value cannot be greater than 1 billion"), nil
	}

	if newPC.Value < -1000000000 {
		return admission.ResponseBadRequest("Priority Class value cannot be less than negative 1 billion"), nil
	}

	return admission.ResponseAllowed(), nil
}

// validatePodDisruptionBudget validates that the Pod Disruption Budget defined in the cluster SchedulingCustomization field is properly
// configured. The cluster-agent-scheduling-customization feature must be enabled to configure a Pod Disruption Budget, however an existing
// Pod Disruption Budget may be deleted even if the feature is disabled.
func (p *provisioningAdmitter) validatePodDisruptionBudget(oldCluster, cluster *v1.Cluster) (*admissionv1.AdmissionResponse, error) {
	for _, agentType := range common.AllAgentTypes {
		admissionResponse, err := p.validateSinglePodDisruptionBudget(oldCluster, cluster, agentType)
		if err != nil || !admissionResponse.Allowed {
			return admissionResponse, err
		}
	}
	return admission.ResponseAllowed(), nil
}

func (p *provisioningAdmitter) validateSinglePodDisruptionBudget(oldCluster, cluster *v1.Cluster, agentType common.AgentType) (*admissionv1.AdmissionResponse, error) {
	newClusterScheduling := getSchedulingCustomization(cluster, agentType)
	oldClusterScheduling := getSchedulingCustomization(oldCluster, agentType)

	var newPDB, oldPDB *v1.PodDisruptionBudgetSpec
	if newClusterScheduling != nil {
		newPDB = newClusterScheduling.PodDisruptionBudget
	}

	if oldClusterScheduling != nil {
		oldPDB = oldClusterScheduling.PodDisruptionBudget
	}

	if newPDB == nil {
		return admission.ResponseAllowed(), nil
	}

	featuredEnabled, err := p.featureCache.Get(common.SchedulingCustomizationFeatureName)
	if err != nil {
		return nil, fmt.Errorf("failed to determine status of '%s' feature", common.SchedulingCustomizationFeatureName)
	}

	enabled := featuredEnabled.Status.Default
	if featuredEnabled.Spec.Value != nil {
		enabled = *featuredEnabled.Spec.Value
	}

	// if the feature is disabled then we should not permit any changes between the old and new clusters other than deletion
	if !enabled && oldPDB != nil {
		if reflect.DeepEqual(*oldPDB, *newPDB) {
			return admission.ResponseAllowed(), nil
		}

		return admission.ResponseBadRequest(fmt.Sprintf("'%s' feature is disabled, will only permit removal of Scheduling Customization fields until reenabled", common.SchedulingCustomizationFeatureName)), nil
	}

	if !enabled && oldPDB == nil {
		return admission.ResponseBadRequest(fmt.Sprintf("the '%s' feature must be enabled in order to configure a Priority Class or Pod Disruption Budget", common.SchedulingCustomizationFeatureName)), nil
	}

	minAvailStr := newPDB.MinAvailable
	maxUnavailStr := newPDB.MaxUnavailable

	if (minAvailStr == "" && maxUnavailStr == "") ||
		(minAvailStr == "0" && maxUnavailStr == "0") ||
		(minAvailStr != "" && minAvailStr != "0") && (maxUnavailStr != "" && maxUnavailStr != "0") {

		return admission.ResponseBadRequest("both minAvailable and maxUnavailable cannot be set to a non zero value, at least one must be omitted or set to zero"), nil
	}

	minAvailIsString := false
	maxUnavailIsString := false

	minAvailInt, err := strconv.Atoi(minAvailStr)
	if err != nil {
		minAvailIsString = minAvailStr != ""
	}

	maxUnavailInt, err := strconv.Atoi(maxUnavailStr)
	if err != nil {
		maxUnavailIsString = maxUnavailStr != ""
	}

	if !minAvailIsString && minAvailInt < 0 {
		return admission.ResponseBadRequest("minAvailable cannot be set to a negative integer"), nil
	}

	if !maxUnavailIsString && maxUnavailInt < 0 {
		return admission.ResponseBadRequest("maxUnavailable cannot be set to a negative integer"), nil
	}

	if minAvailIsString && !common.PdbPercentageRegex.Match([]byte(minAvailStr)) {
		return admission.ResponseBadRequest("minAvailable must be a whole integer or a percentage value between 1 and 100, regex used is '^([1-9]|[1-9][0-9]|100)%$'"), nil
	}

	if maxUnavailIsString && maxUnavailStr != "" && !common.PdbPercentageRegex.Match([]byte(maxUnavailStr)) {
		return admission.ResponseBadRequest("minAvailable must be a whole integer or a percentage value between 1 and 100, regex used is '^([1-9]|[1-9][0-9]|100)%$'"), nil
	}

	return admission.ResponseAllowed(), nil
}

// validateS3Secret checks if the S3 cloud credential secret referenced in the cluster exists.
func (p *provisioningAdmitter) validateS3Secret(oldCluster, cluster *v1.Cluster) (*admissionv1.AdmissionResponse, error) {
	if cluster.Name == localCluster {
		return admission.ResponseAllowed(), nil
	}

	rkeConfig := cluster.Spec.RKEConfig
	if rkeConfig == nil || rkeConfig.ETCD == nil || rkeConfig.ETCD.S3 == nil || rkeConfig.ETCD.S3.CloudCredentialName == "" {
		return admission.ResponseAllowed(), nil
	}

	var (
		oldSecret string
		newSecret string
	)
	if oldCluster.Spec.RKEConfig != nil &&
		oldCluster.Spec.RKEConfig.ETCD != nil &&
		oldCluster.Spec.RKEConfig.ETCD.S3 != nil {
		oldSecret = oldCluster.Spec.RKEConfig.ETCD.S3.CloudCredentialName
	}
	newSecret = cluster.Spec.RKEConfig.ETCD.S3.CloudCredentialName

	// Skip if the credential names remain the same
	if oldSecret == newSecret {
		return admission.ResponseAllowed(), nil
	}

	// check if the secret exists
	namespace, name := getCloudCredentialSecretInfo(cluster.Namespace, newSecret)
	_, err := p.secretCache.Get(namespace, name)
	if apierrors.IsNotFound(err) {
		// Since the secret can be created alongside the cluster via the UI, there's a chance it's not yet present in the cache.
		// Therefore, we perform an additional check directly against the API server.
		_, err = p.secretClient.Get(namespace, name, metav1.GetOptions{})
	}
	if apierrors.IsNotFound(err) {
		msg := fmt.Sprintf("etcd s3 cloud credential secret %s/%s is not found", namespace, name)
		return admission.ResponseBadRequest(msg), nil
	} else if err != nil {
		return nil, fmt.Errorf("failed to get etcd s3 cloud credential secret %s/%s: %w", namespace, name, err)
	}

	return admission.ResponseAllowed(), nil
}

// validateETCDSnapshotRestore ensures that any requested ETCD restore
// (a) references an existing ETCDSnapshot, and
// (b) contains decodable metadata with a valid "provisioning-cluster-spec".
func (p *provisioningAdmitter) validateETCDSnapshotRestore(request *admission.Request, oldCluster, newCluster *v1.Cluster) (*admissionv1.AdmissionResponse, error) {
	if request.Operation != admissionv1.Update {
		return admission.ResponseAllowed(), nil
	}

	// No RKEConfig means no restore spec.
	if newCluster.Spec.RKEConfig == nil {
		return admission.ResponseAllowed(), nil
	}

	newRestore := newCluster.Spec.RKEConfig.ETCDSnapshotRestore

	// Allow if restore spec is being cleared or is empty.
	if newRestore == nil || newRestore.Name == "" || newRestore.RestoreRKEConfig == "" {
		return admission.ResponseAllowed(), nil
	}

	var oldRestore *rkev1.ETCDSnapshotRestore
	if oldCluster.Spec.RKEConfig != nil {
		oldRestore = oldCluster.Spec.RKEConfig.ETCDSnapshotRestore
	}

	// Allow if spec is unchanged, to avoid blocking unrelated cluster updates.
	if equality.Semantic.DeepEqual(oldRestore, newRestore) {
		return admission.ResponseAllowed(), nil
	}

	// For "none" restore mode, the snapshot metadata isn't needed,
	// so we can allow restores using just the snapshot file name
	if newRestore.RestoreRKEConfig == "none" {
		return admission.ResponseAllowed(), nil
	}

	snap, err := p.etcdSnapshotCache.Get(newCluster.Namespace, newRestore.Name)
	if apierrors.IsNotFound(err) {
		return admission.ResponseBadRequest(
			fmt.Sprintf("etcd restore references missing snapshot %s in namespace %s", newRestore.Name, newCluster.Namespace)), nil
	} else if err != nil {
		return nil, fmt.Errorf("failed to get etcd snapshot %s/%s: %w", newCluster.Namespace, newRestore.Name, err)
	}

	clusterSpec, decodeErr := snapshotutil.ParseSnapshotClusterSpecOrError(snap)
	if decodeErr != nil {
		return admission.ResponseBadRequest(
			fmt.Sprintf("invalid ETCD snapshot metadata for %s/%s: %v", snap.Namespace, snap.Name, decodeErr)), nil
	}

	switch newRestore.RestoreRKEConfig {
	case "kubernetesVersion":
		if clusterSpec.KubernetesVersion == "" {
			return admission.ResponseBadRequest("snapshot metadata missing KubernetesVersion for kubernetesVersion restore"), nil
		}
		return admission.ResponseAllowed(), nil

	case "all":
		if clusterSpec.RKEConfig == nil || clusterSpec.KubernetesVersion == "" {
			return admission.ResponseBadRequest("snapshot metadata must include RKEConfig and KubernetesVersion for 'all' restore"), nil
		}
		return admission.ResponseAllowed(), nil

	default:
		return admission.ResponseBadRequest(fmt.Sprintf("unsupported restore mode %s", newRestore.RestoreRKEConfig)), nil
	}
}

func validateAgentDeploymentCustomization(customization *v1.AgentDeploymentCustomization, path *field.Path) field.ErrorList {
	if customization == nil {
		return nil
	}
	var errList field.ErrorList

	errList = append(errList, common.ValidateAppendTolerations(customization.AppendTolerations, path.Child("appendTolerations"))...)
	errList = append(errList, common.ValidateAffinity(customization.OverrideAffinity, path.Child("overrideAffinity"))...)

	return errList
}

func getSchedulingCustomization(cluster *v1.Cluster, agentType common.AgentType) *v1.AgentSchedulingCustomization {
	if cluster == nil {
		return nil
	}

	switch agentType {
	case common.AgentTypeCluster:
		if cluster.Spec.ClusterAgentDeploymentCustomization == nil {
			return nil
		}

		if cluster.Spec.ClusterAgentDeploymentCustomization.SchedulingCustomization == nil {
			return nil
		}

		return cluster.Spec.ClusterAgentDeploymentCustomization.SchedulingCustomization
	case common.AgentTypeFleet:
		if cluster.Spec.FleetAgentDeploymentCustomization == nil {
			return nil
		}

		if cluster.Spec.FleetAgentDeploymentCustomization.SchedulingCustomization == nil {
			return nil
		}

		return cluster.Spec.FleetAgentDeploymentCustomization.SchedulingCustomization
	}

	return nil
}

func validateWebhookDeploymentCustomization(cluster *v1.Cluster) *metav1.Status {
	wdc := cluster.Spec.WebhookDeploymentCustomization
	if wdc == nil {
		return nil
	}

	var pdb *common.PDB
	if wdc.PodDisruptionBudget != nil {
		pdb = &common.PDB{MinAvailable: wdc.PodDisruptionBudget.MinAvailable, MaxUnavailable: wdc.PodDisruptionBudget.MaxUnavailable}
	}

	return common.ErrorListToStatus(common.ValidateWebhookDeploymentCustomization(
		wdc.ReplicaCount, wdc.AppendTolerations, wdc.OverrideAffinity, pdb,
		field.NewPath("spec", "webhookDeploymentCustomization")))
}

func validateACEConfig(cluster *v1.Cluster) *metav1.Status {
	if cluster.Spec.RKEConfig != nil && cluster.Spec.LocalClusterAuthEndpoint.Enabled && cluster.Spec.LocalClusterAuthEndpoint.CACerts != "" && cluster.Spec.LocalClusterAuthEndpoint.FQDN == "" {
		return &metav1.Status{
			Status:  failureStatus,
			Message: "CACerts defined but FQDN is not defined",
			Reason:  metav1.StatusReasonInvalid,
			Code:    http.StatusUnprocessableEntity,
		}
	}

	return nil
}

func isValidName(clusterName, clusterNamespace string, clusterExists bool) bool {
	// A provisioning cluster with name "local" is only expected to be created in the "fleet-local" namespace.
	if clusterName == localCluster {
		return clusterNamespace == "fleet-local"
	}

	if mgmtNameRegex.MatchString(clusterName) {
		// A provisioning cluster with a name of the form "c-xxxxx" is expected to be created if a management cluster
		// of the same name already exists because Rancher will create such a provisioning cluster.
		// Therefore, a provisioning cluster with a name of the form "c-xxxxx" is only valid if its management cluster was found under the same name.
		return clusterExists
	}

	// Even though the name of the provisioning cluster object can be 253 characters, the name of the cluster is put in
	// various labels, by Rancher controllers and CAPI controllers. Because of this, the name of the cluster object should
	// be limited to 63 characters instead. Additionally, a provisioning cluster with a name that does not conform to
	// RFC-1123 will fail to deploy required fleet components and should not be accepted.
	return len(clusterName) <= 63 && fleetNameRegex.MatchString(clusterName)
}

func retrieveNoProxy(cluster *v1.Cluster) string {
	if cluster == nil {
		return ""
	}
	for _, envVar := range cluster.Spec.AgentEnvVars {
		if strings.ToLower(envVar.Name) == "no_proxy" {
			return envVar.Value
		}
	}
	return ""
}
