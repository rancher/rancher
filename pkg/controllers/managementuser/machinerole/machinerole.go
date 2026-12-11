package machinerole

import (
	"context"
	"fmt"
	"reflect"

	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/capr"
	pkgcluster "github.com/rancher/rancher/pkg/cluster"
	provcluster "github.com/rancher/rancher/pkg/controllers/provisioningv2/cluster"
	capicontrollers "github.com/rancher/rancher/pkg/generated/controllers/cluster.x-k8s.io/v1beta2"
	mgmtcontrollers "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	provcontrollers "github.com/rancher/rancher/pkg/generated/controllers/provisioning.cattle.io/v1"
	nodepkg "github.com/rancher/rancher/pkg/node"
	planv1alpha1 "github.com/rancher/rancher/pkg/plan/api/plan.cattle.io/v1alpha1"
	"github.com/rancher/rancher/pkg/types/config"
	"github.com/rancher/rancher/pkg/wrangler"
	corecontrollers "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
	"github.com/rancher/wrangler/v3/pkg/relatedresource"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	capi "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

type handler struct {
	clusterName      string
	clusterUID       types.UID
	nodes            corecontrollers.NodeClient
	clusterCache     mgmtcontrollers.ClusterCache
	mgmtNodeCache    mgmtcontrollers.NodeCache
	provClusterCache provcontrollers.ClusterCache
	capiClusterCache capicontrollers.ClusterCache
	capiMachineCache capicontrollers.MachineCache
}

func Register(ctx context.Context, userCtx *config.UserContext, capiCtx *wrangler.CAPIContext) {
	h := handler{
		clusterName:      userCtx.ClusterName,
		clusterUID:       userCtx.ClusterUID,
		nodes:            userCtx.Corew.Node(),
		clusterCache:     userCtx.Management.Wrangler.Mgmt.Cluster().Cache(),
		mgmtNodeCache:    userCtx.Management.Wrangler.Mgmt.Node().Cache(),
		provClusterCache: userCtx.Management.Wrangler.Provisioning.Cluster().Cache(),
		capiClusterCache: capiCtx.CAPI.Cluster().Cache(),
		capiMachineCache: capiCtx.CAPI.Machine().Cache(),
	}
	userCtx.Corew.Node().OnChange(ctx, "machine-lifecycle-label", h.lifecycleLabelSync)
	// A downstream Node can be observed before its CAPI Machine has a Status.NodeRef, so
	// lifecycleObjectsForNode returns (nil,nil,nil) and waits. Re-enqueue the Node when the Machine
	// later claims it, instead of relying on an unrelated Node update to retry (rancher/rancher#58320).
	relatedresource.WatchClusterScoped(ctx, "machine-lifecycle-label-machine", h.nodeKeysForMachine,
		userCtx.Corew.Node(), capiCtx.CAPI.Machine())
	// Plain imported clusters have no CAPI Machine; their mgmt v3 Node can likewise appear after the
	// downstream Node, so re-enqueue the downstream Node when its mgmt v3 Node changes (#58320).
	relatedresource.WatchClusterScoped(ctx, "machine-lifecycle-label-mgmt-node", h.nodeKeysForMgmtNode,
		userCtx.Corew.Node(), userCtx.Management.Wrangler.Mgmt.Node())
}

// nodeKeysForMachine is the relatedresource resolver that re-enqueues the downstream Node a CAPI
// Machine has claimed, so lifecycleLabelSync stamps the lifecycle labels once the Status.NodeRef is
// set rather than waiting for the Node's next unrelated update. jakefhyde recommended a relatedresource
// trigger over returning an error (which would quickly back off) on PR #58851.
func (h *handler) nodeKeysForMachine(_ string, _ string, obj runtime.Object) ([]relatedresource.Key, error) {
	machine, ok := obj.(*capi.Machine)
	if !ok || machine == nil {
		return nil, nil
	}
	if !machine.Status.NodeRef.IsDefined() {
		// No Node claimed yet; nothing to re-enqueue until the NodeRef is set.
		return nil, nil
	}

	cluster, err := h.clusterCache.Get(h.clusterName)
	if err != nil {
		return nil, err
	}
	capiRef, err := h.capiClusterRef(cluster)
	if err != nil {
		return nil, err
	}
	if capiRef == nil {
		// Plain imported RKE2/K3s is not CAPI-backed, so its Nodes are not driven by CAPI Machines.
		return nil, nil
	}
	if machine.Namespace != capiRef.Namespace || machine.Labels[capi.ClusterNameLabel] != capiRef.Name {
		// A Machine from another cluster: do not enqueue this cluster's Node controller.
		return nil, nil
	}

	// The downstream Node is cluster-scoped, so the key carries only a name.
	return []relatedresource.Key{{Name: machine.Status.NodeRef.Name}}, nil
}

// nodeKeysForMgmtNode is the relatedresource resolver for the plain-imported path: when a management
// v3 Node changes, re-enqueue the downstream Node it represents so lifecycleLabelSync stamps the labels
// once the mgmt v3 Node exists, rather than waiting for an unrelated downstream Node update (#58320).
// A mgmt v3 Node lives in a namespace equal to the cluster name and carries the downstream node name
// in its LabelNodeName label, so we only enqueue nodes that belong to this controller's cluster.
func (h *handler) nodeKeysForMgmtNode(_ string, _ string, obj runtime.Object) ([]relatedresource.Key, error) {
	mgmtNode, ok := obj.(*apimgmtv3.Node)
	if !ok || mgmtNode == nil {
		return nil, nil
	}
	if mgmtNode.Namespace != h.clusterName {
		// A mgmt v3 Node from another cluster: do not enqueue this cluster's Node controller.
		return nil, nil
	}
	nodeName := mgmtNode.Labels[nodepkg.LabelNodeName]
	if nodeName == "" {
		return nil, nil
	}
	// The downstream Node is cluster-scoped, so the key carries only a name.
	return []relatedresource.Key{{Name: nodeName}}, nil
}

// lifecycleLabelSync stamps the plan.cattle.io/* lifecycle labels onto the downstream Node over the
// API for rke2/k3s clusters (plain imported, turtles and v2prov), so the planner can keep them out
// of node-label without restarting rke2 (rancher/rancher#58320).
func (h *handler) lifecycleLabelSync(_ string, node *corev1.Node) (*corev1.Node, error) {
	if node == nil || node.DeletionTimestamp != nil || node.Labels == nil || node.Annotations == nil {
		return node, nil
	}

	cluster, err := h.clusterCache.Get(h.clusterName)
	if err != nil {
		return node, err
	}
	if !config.MatchesClusterUID(h.clusterUID, cluster) {
		// A cluster created again under the same name is not this controller's.
		return node, nil
	}

	// Only stamp rke2/k3s clusters. v2prov clusters report Driver "imported", so IsAdministrated is
	// needed to catch them; without it the controller leaves v2prov nodes unlabelled (#58320).
	if cluster.Status.Driver != apimgmtv3.ClusterDriverK3s &&
		cluster.Status.Driver != apimgmtv3.ClusterDriverRke2 &&
		!pkgcluster.IsAdministrated(cluster) {
		return node, err
	}

	clusterObj, machineObj, err := h.lifecycleObjectsForNode(cluster, node)
	if err != nil {
		return node, err
	}
	if clusterObj == nil || machineObj == nil {
		return node, nil
	}

	// node.Labels is non-nil here (guarded above), and DeepCopy preserves that.
	newMgmtNode := node.DeepCopy()

	lifecycleLabels, err := planv1alpha1.ObjToClusterLifecycleLabels(clusterObj)
	if err != nil {
		return node, err
	}
	for k, v := range lifecycleLabels {
		newMgmtNode.Labels[k] = v
	}

	lifecycleLabels, err = planv1alpha1.ObjToMachineLifecycleLabels(machineObj)
	if err != nil {
		return node, err
	}
	for k, v := range lifecycleLabels {
		newMgmtNode.Labels[k] = v
	}

	if !reflect.DeepEqual(node.Labels, newMgmtNode.Labels) {
		return h.nodes.Update(newMgmtNode)
	}

	return node, nil
}

// lifecycleObjectsForNode returns the cluster and machine objects whose lifecycle labels should be
// stamped on the downstream node. capiClusterRef tells CAPI-backed clusters (turtles-imported and
// v2prov) apart from plain imported RKE2/K3s. For CAPI-backed clusters we stamp the CAPI Cluster and
// CAPI Machine, matching what the planner bakes into node-label at boot (pkg/capr/planner/config.go
// addLabels). That match is what lets the planner stop writing those labels to node-label on
// steady-state reconciles without restarting rke2 (rancher/rancher#58320). Plain imported clusters
// have no CAPI objects, so we fall back to the mgmt v3 Cluster and mgmt v3 Node.
//
// Returns (nil, nil, nil) when there is nothing to label.
func (h *handler) lifecycleObjectsForNode(mgmtCluster *apimgmtv3.Cluster, node *corev1.Node) (runtime.Object, runtime.Object, error) {
	capiRef, err := h.capiClusterRef(mgmtCluster)
	if err != nil {
		return nil, nil, err
	}

	if capiRef != nil {
		capiCluster, err := h.capiClusterCache.Get(capiRef.Namespace, capiRef.Name)
		if err != nil {
			return nil, nil, err
		}
		capiClusterTyped := capiCluster.DeepCopy()
		capiClusterTyped.TypeMeta = metav1.TypeMeta{Kind: "Cluster", APIVersion: capi.GroupVersion.String()}

		machines, err := h.capiMachineCache.List(capiCluster.Namespace, labels.SelectorFromSet(labels.Set{
			capi.ClusterNameLabel: capiCluster.Name,
		}))
		if err != nil {
			return nil, nil, err
		}
		for _, m := range machines {
			if m.Status.NodeRef.IsDefined() && m.Status.NodeRef.Name == node.Name {
				machineTyped := m.DeepCopy()
				machineTyped.TypeMeta = metav1.TypeMeta{Kind: "Machine", APIVersion: capi.GroupVersion.String()}
				return capiClusterTyped, machineTyped, nil
			}
		}
		// Machine has not claimed this node yet: wait for the NodeRef instead of stamping mgmt v3 labels.
		return nil, nil, nil
	}

	// Harvester's embedded Rancher owns the lifecycle labels on its nodes.
	if !mgmtCluster.Spec.Internal && mgmtCluster.Status.Info != nil && mgmtCluster.Status.Info.MachineProvider == "harvester" {
		return nil, nil, nil
	}

	mgmtNodes, err := h.mgmtNodeCache.List(h.clusterName, labels.SelectorFromSet(labels.Set{
		nodepkg.LabelNodeName: node.Name,
	}))
	if err != nil {
		return nil, nil, err
	}
	if len(mgmtNodes) == 0 {
		return nil, nil, nil
	}
	return mgmtCluster, mgmtNodes[0], nil
}

// capiClusterRef resolves the CAPI Cluster backing the given management cluster, or nil for plain
// imported RKE2/K3s. Turtles-imported clusters carry the CAPIClusterOwner labels. v2prov clusters do
// not, so we key off IsAdministrated and resolve the CAPI Cluster through the provisioning.cattle.io
// Cluster that owns the mgmt cluster (the mgmt name c-m-xxxxx is never the CAPI cluster name).
func (h *handler) capiClusterRef(mgmtCluster *apimgmtv3.Cluster) (*types.NamespacedName, error) {
	ownerName := mgmtCluster.Labels[capr.CAPIClusterOwnerLabel]
	ownerNS := mgmtCluster.Labels[capr.CAPIClusterOwnerNSLabel]

	if (ownerName == "") != (ownerNS == "") {
		return nil, fmt.Errorf(
			"mgmt cluster %s carries only one of %s/%s; both must be set for a CAPI-native cluster",
			mgmtCluster.Name, capr.CAPIClusterOwnerLabel, capr.CAPIClusterOwnerNSLabel)
	}

	if ownerName != "" {
		return &types.NamespacedName{Namespace: ownerNS, Name: ownerName}, nil
	}

	// Plain imported RKE2/K3s is not CAPI-backed. Only v2prov (administrated) clusters resolve to a
	// provisioning Cluster, so decide on IsAdministrated rather than on the cache lookup below.
	if !pkgcluster.IsAdministrated(mgmtCluster) {
		return nil, nil
	}

	provClusters, err := h.provClusterCache.GetByIndex(provcluster.ByCluster, mgmtCluster.Name)
	if err != nil {
		return nil, fmt.Errorf("failed to get provisioning cluster for %s: %w", mgmtCluster.Name, err)
	}
	// An administrated cluster must have exactly one provisioning Cluster.
	if len(provClusters) != 1 {
		return nil, fmt.Errorf("expected 1 provisioning cluster for administrated cluster %s, got %d", mgmtCluster.Name, len(provClusters))
	}
	return &types.NamespacedName{Namespace: provClusters[0].Namespace, Name: provClusters[0].Name}, nil
}
