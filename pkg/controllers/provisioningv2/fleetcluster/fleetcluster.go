package fleetcluster

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	fleet "github.com/rancher/fleet/pkg/apis/fleet.cattle.io/v1alpha1"
	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	provv1 "github.com/rancher/rancher/pkg/apis/provisioning.cattle.io/v1"
	pkgcluster "github.com/rancher/rancher/pkg/cluster"
	fleetpkg "github.com/rancher/rancher/pkg/fleet"
	fleetcontrollers "github.com/rancher/rancher/pkg/generated/controllers/fleet.cattle.io/v1alpha1"
	v3 "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	provcontrollers "github.com/rancher/rancher/pkg/generated/controllers/provisioning.cattle.io/v1"
	"github.com/rancher/rancher/pkg/provisioningv2/image"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/rancher/pkg/taints"
	"github.com/rancher/rancher/pkg/wrangler"
	corecontrollers "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
	"github.com/rancher/wrangler/v3/pkg/generic"
	"github.com/rancher/wrangler/v3/pkg/relatedresource"
	"github.com/rancher/wrangler/v3/pkg/yaml"
	"github.com/sirupsen/logrus"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	externallyManagedAnn = "provisioning.cattle.io/externally-managed"
)

// ClusterHostGetter provides cluster API server URL retrieval.
type ClusterHostGetter interface {
	GetClusterHost(clientcmd.ClientConfig) (string, []byte, error)
}

type fleetHostGetter struct{}

// GetClusterHost enables fleetHostGetter to implement interface ClusterHostGetter.
func (g fleetHostGetter) GetClusterHost(cfg clientcmd.ClientConfig) (string, []byte, error) {
	return fleetpkg.GetClusterHost(cfg)
}

type handler struct {
	clientConfig              clientcmd.ClientConfig
	clusters                  v3.ClusterClient
	clustersCache             v3.ClusterCache
	hostGetter                ClusterHostGetter
	secretsController         corecontrollers.SecretController
	namespacesClient          corecontrollers.NamespaceClient
	namespacesCache           corecontrollers.NamespaceCache
	nodesController           corecontrollers.NodeController
	fleetClusters             fleetcontrollers.ClusterController
	getPrivateRepoURL         func(*provv1.Cluster, *apimgmtv3.Cluster) string
	getPrivateRepoPullSecrets func(*apimgmtv3.Cluster) *[]corev1.LocalObjectReference
}

// Register registers the fleetcluster controller, which is responsible for creating fleet cluster objects.
// When fleet cluster objects are created, Fleet uses the object to deploy the fleet-agent into the cluster. Notably,
// the fleetcluster operates on both provisioning and management clusters in Rancher, by way of transformation logic
// in the provisioningcluster rke2 controller (a clusters.provisioning.cattle.io/v1 object is generated for every
// corresponding clusters.management.cattle.io/v3 object, if one does not already exist, and vice-versa)
func Register(ctx context.Context, clients *wrangler.Context) {
	h := &handler{
		clientConfig:              clients.ClientConfig,
		clusters:                  clients.Mgmt.Cluster(),
		clustersCache:             clients.Mgmt.Cluster().Cache(),
		hostGetter:                fleetHostGetter{},
		secretsController:         clients.Core.Secret(),
		namespacesClient:          clients.Core.Namespace(),
		namespacesCache:           clients.Core.Namespace().Cache(),
		nodesController:           clients.Core.Node(),
		fleetClusters:             clients.Fleet.Cluster(),
		getPrivateRepoPullSecrets: getPrivateRepoSecrets,
	}

	h.getPrivateRepoURL = func(cluster *provv1.Cluster, mgmtCluster *apimgmtv3.Cluster) string {
		if cluster.Spec.RKEConfig == nil {
			// If the RKEConfig is nil, we are likely dealing with
			// a legacy (v3/mgmt) cluster, and need to check the v3
			// cluster for the cluster level registry.
			return pkgcluster.GetPrivateRegistryURL(mgmtCluster)
		}
		url, _ := image.GetPrivateRepoURLFromCluster(cluster)
		return url
	}

	provcontrollers.RegisterClusterGeneratingHandler(ctx,
		clients.Provisioning.Cluster(),
		clients.Apply.
			WithCacheTypes(clients.Fleet.Cluster(),
				clients.Fleet.ClusterGroup()),
		"",
		"fleet-cluster",
		h.createCluster,
		nil,
	)

	clients.Mgmt.Cluster().OnChange(ctx, "fleet-cluster-assign", h.assignWorkspace)
	clients.Fleet.Cluster().OnChange(ctx, "fleet-local-agent-migration", h.ensureAgentMigrated)
	relatedresource.Watch(ctx, "fleet-cluster-kubeconfig-secret", kubeConfigSecretOwner,
		clients.Provisioning.Cluster(), clients.Core.Secret())
}

// addCpTaintsToTolerations gets the list of control plane nodes and adds their taints to the given tolerations.
func (h *handler) addCpTaintsToTolerations(tolerations []corev1.Toleration) ([]corev1.Toleration, error) {
	cpList, err := h.nodesController.List(metav1.ListOptions{LabelSelector: "node-role.kubernetes.io/control-plane=true"})
	if err != nil {
		return nil, fmt.Errorf("failed to list control plane nodes: %w", err)
	}
	if len(cpList.Items) == 0 {
		cpList, err = h.nodesController.List(metav1.ListOptions{LabelSelector: "node-role.kubernetes.io/controlplane=true"})
		if err != nil {
			return nil, fmt.Errorf("failed to list control plane nodes: %w", err)
		}
	}
	var allTaints []corev1.Taint
	for _, cp := range cpList.Items {
		toAdd, _ := taints.GetToDiffTaints(allTaints, cp.Spec.Taints)
		for _, taint := range toAdd {
			allTaints = append(allTaints, taint)
		}
	}

	for _, taint := range allTaints {
		tolerations = append(tolerations, corev1.Toleration{
			Key:      taint.Key,
			Operator: corev1.TolerationOpEqual,
			Effect:   taint.Effect,
			Value:    taint.Value,
		})
	}
	return tolerations, nil
}

func (h *handler) assignWorkspace(key string, cluster *apimgmtv3.Cluster) (*apimgmtv3.Cluster, error) {
	if cluster == nil {
		return cluster, nil
	}

	if cluster.Spec.Internal && cluster.Spec.FleetWorkspaceName == "" {
		newCluster := cluster.DeepCopy()
		newCluster.Spec.FleetWorkspaceName = fleetpkg.ClustersLocalNamespace
		return h.clusters.Update(newCluster)
	} else if cluster.Spec.Internal {
		return cluster, nil
	}

	// Clusters annotated with "provisioning.cattle.io/externally-managed": "true" to manage fleet deployment externally
	var clusterExternallyManaged bool
	// For legacy purposes of the way our API generally works, make sure the value is not set to "false"
	if ann := cluster.Annotations[externallyManagedAnn]; ann != "" && (strings.ToLower(ann) != "false") {
		clusterExternallyManaged = true
	}

	if cluster.Spec.FleetWorkspaceName == "" && !clusterExternallyManaged {
		def := settings.FleetDefaultWorkspaceName.Get()
		if def == "" {
			return cluster, nil
		}

		if err := h.ensureNamespace(def); err != nil {
			return cluster, err
		}
		newCluster := cluster.DeepCopy()
		newCluster.Spec.FleetWorkspaceName = def
		return h.clusters.Update(newCluster)
	}

	if cluster.Spec.FleetWorkspaceName != "" {
		if err := h.ensureNamespace(cluster.Spec.FleetWorkspaceName); err != nil {
			return cluster, err
		}
	}

	return cluster, nil
}

func (h *handler) ensureNamespace(name string) error {
	// Skip the Create call when the namespace already exists in the cache to
	// avoid a no-op Create (409 AlreadyExists) on every reconcile (#59372).
	// The cache may be nil in tests that only wire namespacesClient.
	if h.namespacesCache != nil {
		_, err := h.namespacesCache.Get(name)
		if err == nil {
			return nil
		}
		if !apierrors.IsNotFound(err) {
			return err
		}
	}

	_, err := h.namespacesClient.Create(&corev1.Namespace{
		Name: name,
	})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

func (h *handler) ensureAgentMigrated(key string, cluster *fleet.Cluster) (*fleet.Cluster, error) {
	if cluster != nil && cluster.Name == "local" && cluster.Namespace == fleetpkg.ClustersLocalNamespace &&
		cluster.Spec.AgentNamespace == "" {
		// keep re-enqueueing until agentNamespace is set. This happens before the fleet
		// CRD is upgraded to include the new agentNamespace field
		h.fleetClusters.EnqueueAfter(cluster.Namespace, cluster.Name, 5*time.Second)
	}
	return cluster, nil
}

func (h *handler) createCluster(cluster *provv1.Cluster, status provv1.ClusterStatus) ([]runtime.Object, provv1.ClusterStatus, error) {
	if status.ClusterName == "" || status.ClientSecretName == "" {
		return nil, status, nil
	}

	mgmtCluster, err := h.clustersCache.Get(status.ClusterName)
	if err != nil {
		return nil, status, err
	}

	// Synchronized before the readiness gate, so that unassigning a workspace
	// revokes access to the secret even while the cluster is not ready.
	if err := h.syncKubeConfigSecretLabel(cluster.Namespace, status.ClientSecretName, mgmtCluster.Spec.FleetWorkspaceName); err != nil {
		return nil, status, err
	}

	if !apimgmtv3.ClusterConditionReady.IsTrue(mgmtCluster) {
		return nil, status, generic.ErrSkip
	}

	if mgmtCluster.Spec.FleetWorkspaceName == "" {
		// Only create a cluster if the fleet workspace name is set on the management cluster object, otherwise, apply an empty set of objects.
		return nil, status, nil
	}

	// this removes any annotations containing "cattle.io" or starting with "kubectl.kubernetes.io"
	labels := yaml.CleanAnnotationsForExport(mgmtCluster.Labels)
	labels["management.cattle.io/cluster-name"] = mgmtCluster.Name
	if errs := validation.IsValidLabelValue(mgmtCluster.Spec.DisplayName); len(errs) == 0 {
		labels["management.cattle.io/cluster-display-name"] = mgmtCluster.Spec.DisplayName
	}

	annotations := yaml.CleanAnnotationsForExport(mgmtCluster.Annotations)

	agentNamespace := ""
	clientSecret := status.ClientSecretName

	tolerations := pkgcluster.GetFleetAgentTolerations(mgmtCluster)
	objs := []runtime.Object{}
	if mgmtCluster.Spec.Internal {
		// When not running inside a cluster (which may happen in local dev setups), do not populate API server
		// host and CA information which then comes from the local host
		if os.Getenv("KUBERNETES_PORT") != "" {
			h.addAPIServer(clientSecret)
		}

		agentNamespace = fleetpkg.ReleaseLocalNamespace
		// restore fleet's hardcoded name label for the local cluster
		labels["name"] = "local"
		// default cluster group, used if fleet bundle has no targets, uses hardcoded name label
		objs = append(objs, &fleet.ClusterGroup{
			Name:      "default",
			Namespace: cluster.Namespace,
			Spec: fleet.ClusterGroupSpec{
				Selector: &metav1.LabelSelector{
					MatchLabels: map[string]string{"name": "local"},
				},
			},
		})

		// adds control plane tains to tolerations to local cluster
		tolerations, err = h.addCpTaintsToTolerations(tolerations)
		if err != nil {
			return nil, status, err
		}
	}

	agentAffinity, err := pkgcluster.GetFleetAgentAffinity(mgmtCluster)
	if err != nil {
		return nil, status, err
	}

	// sort tolerations for consistent ordering to avoid unnecessary updates
	sortTolerations(tolerations)

	var schedulingCustomization *fleet.AgentSchedulingCustomization
	if cluster.Spec.FleetAgentDeploymentCustomization != nil && cluster.Spec.FleetAgentDeploymentCustomization.SchedulingCustomization != nil {
		sc := cluster.Spec.FleetAgentDeploymentCustomization.SchedulingCustomization
		schedulingCustomization = &fleet.AgentSchedulingCustomization{}
		if sc.PodDisruptionBudget != nil {
			schedulingCustomization.PodDisruptionBudget = &fleet.PodDisruptionBudgetSpec{}
			schedulingCustomization.PodDisruptionBudget.MaxUnavailable = sc.PodDisruptionBudget.MaxUnavailable
			schedulingCustomization.PodDisruptionBudget.MinAvailable = sc.PodDisruptionBudget.MinAvailable
		}
		if sc.PriorityClass != nil {
			schedulingCustomization.PriorityClass = &fleet.PriorityClassSpec{}
			schedulingCustomization.PriorityClass.PreemptionPolicy = sc.PriorityClass.PreemptionPolicy
			schedulingCustomization.PriorityClass.Value = sc.PriorityClass.Value
		}
		if schedulingCustomization.PodDisruptionBudget == nil && schedulingCustomization.PriorityClass == nil {
			schedulingCustomization = nil
		}
	}

	return append(objs, &fleet.Cluster{
		Name:        cluster.Name,
		Namespace:   mgmtCluster.Spec.FleetWorkspaceName,
		Labels:      labels,
		Annotations: annotations,
		Spec: fleet.ClusterSpec{
			KubeConfigSecret:             clientSecret,
			KubeConfigSecretNamespace:    cluster.Namespace,
			AgentEnvVars:                 mgmtCluster.Spec.AgentEnvVars,
			AgentNamespace:               agentNamespace,
			PrivateRepoURL:               h.getPrivateRepoURL(cluster, mgmtCluster),
			AgentTolerations:             tolerations,
			AgentAffinity:                agentAffinity,
			AgentResources:               pkgcluster.GetFleetAgentResourceRequirements(mgmtCluster),
			AgentSchedulingCustomization: schedulingCustomization,
			AgentPullSecrets:             h.getPrivateRepoPullSecrets(mgmtCluster),
		},
	}), status, nil
}

// addAPIServer populates the internal API server URL and CA into the provided secret, which should be used as the
// KubeConfig secret in the local cluster.
func (h *handler) addAPIServer(clientSecret string) {
	secret, err := h.secretsController.Cache().Get(fleetpkg.ClustersLocalNamespace, clientSecret)
	if err != nil {
		logrus.Warnf("local cluster provisioning: failed to get client secret: %v", err)
		return
	}

	host, ca, err := h.hostGetter.GetClusterHost(h.clientConfig)
	if err != nil {
		logrus.Warnf("local cluster provisioning: failed to get internal API server URL: %v", err)
		return
	}

	// Skip the update when the cached secret already carries the current
	// values, avoiding a no-op Update on every reconcile (#59372). Compare
	// before mutating, and update a copy: secret comes from the cache, so
	// writing into it directly would corrupt the cached object and make the
	// comparison above always see its own change.
	if bytes.Equal(secret.Data["apiServerURL"], []byte(host)) && bytes.Equal(secret.Data["apiServerCA"], ca) {
		return
	}

	secret = secret.DeepCopy()
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	secret.Data["apiServerURL"] = []byte(host)
	secret.Data["apiServerCA"] = ca

	if _, err := h.secretsController.Update(secret); err != nil {
		logrus.Warnf("local cluster provisioning: failed to update client secret: %v", err)
	}
}

// syncKubeConfigSecretLabel lets the Fleet Cluster in workspace use the
// kubeconfig secret, which stays in the provisioning cluster's namespace when
// the cluster is assigned to another workspace. Fleet only uses a secret from
// another namespace if its KubeConfigReferenceableFromLabel names the Fleet
// Cluster's namespace. The label is removed when no other namespace needs it.
func (h *handler) syncKubeConfigSecretLabel(namespace, name, workspace string) error {
	secret, err := h.secretsController.Cache().Get(namespace, name)
	if apierrors.IsNotFound(err) {
		// kubeConfigSecretOwner requeues the cluster once the secret exists.
		return nil
	}
	if err != nil {
		return err
	}

	want := workspace
	if workspace == namespace {
		want = ""
	}
	current, present := secret.Labels[fleetpkg.KubeConfigReferenceableFromLabel]
	if (want == "" && !present) || (want != "" && current == want) {
		return nil
	}

	secret = secret.DeepCopy()
	if want == "" {
		delete(secret.Labels, fleetpkg.KubeConfigReferenceableFromLabel)
	} else {
		if secret.Labels == nil {
			secret.Labels = map[string]string{}
		}
		secret.Labels[fleetpkg.KubeConfigReferenceableFromLabel] = want
	}
	_, err = h.secretsController.Update(secret)
	return err
}

// kubeConfigSecretOwner resolves a kubeconfig secret to the provisioning
// cluster owning it, so that a recreated secret is labeled again.
func kubeConfigSecretOwner(namespace, _ string, obj runtime.Object) ([]relatedresource.Key, error) {
	secret, ok := obj.(*corev1.Secret)
	if !ok {
		return nil, nil
	}
	for _, owner := range secret.OwnerReferences {
		if owner.APIVersion == provv1.SchemeGroupVersion.String() && owner.Kind == "Cluster" &&
			secret.Name == owner.Name+"-kubeconfig" {
			return []relatedresource.Key{{Namespace: namespace, Name: owner.Name}}, nil
		}
	}
	return nil, nil
}

func getPrivateRepoSecrets(mgmtCluster *apimgmtv3.Cluster) *[]corev1.LocalObjectReference {
	if !pkgcluster.MgmtNameRegexp.MatchString(mgmtCluster.Name) {
		return &[]corev1.LocalObjectReference{}
	}
	registry, _ := pkgcluster.GetPrivateRegistry(mgmtCluster)
	if registry == nil {
		return &[]corev1.LocalObjectReference{}
	}
	if mgmtCluster.Name == "local" {
		return new(registry.PullSecretsAsObjectReferences())
	}
	return new(registry.DownstreamPullSecretsAsObjectReferences())
}

func sortTolerations(tols []corev1.Toleration) {
	sort.Slice(tols, func(i, j int) bool {
		a := tols[i]
		b := tols[j]

		// 1. Key
		if a.Key != b.Key {
			return a.Key < b.Key
		}

		// 2. Value
		if a.Value != b.Value {
			return a.Value < b.Value
		}

		// 3. Operator
		if a.Operator != b.Operator {
			return a.Operator < b.Operator
		}

		// 4. Effect
		if a.Effect != b.Effect {
			return a.Effect < b.Effect
		}

		// 5. TolerationSeconds (nil-safe)
		if a.TolerationSeconds == nil && b.TolerationSeconds != nil {
			return true // nil sorts first
		}
		if a.TolerationSeconds != nil && b.TolerationSeconds == nil {
			return false
		}
		if a.TolerationSeconds == nil && b.TolerationSeconds == nil {
			return false
		}

		return *a.TolerationSeconds < *b.TolerationSeconds
	})
}
