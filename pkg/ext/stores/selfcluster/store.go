// Package selfcluster implements the read-only ext store for SelfCluster. The store serves a fixed
// set of fields from the management cluster cache, and returns only the clusters the caller may get
// or list.
package selfcluster

import (
	"context"
	"fmt"
	"maps"

	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread"
	mgmtcontrollers "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	"github.com/rancher/steve/pkg/accesscontrol"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/registry/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/kubernetes/pkg/printers"
	printerstorage "k8s.io/kubernetes/pkg/printers/storage"
)

const (
	// PluralName is the resource name of SelfCluster.
	PluralName = "selfclusters"
	// SingularName is the singular resource name of SelfCluster.
	SingularName = "selfcluster"
)

var (
	// GVK is the group, version and kind of SelfCluster.
	GVK       = ext.SchemeGroupVersion.WithKind("SelfCluster")
	clusterGR = ext.Resource(PluralName)
	// sourceGVK is the kind of the objects SelfCluster is served from.
	sourceGVK = apimgmtv3.SchemeGroupVersion.WithKind("Cluster")
)

var (
	_ rest.Getter                   = &Store{}
	_ rest.Lister                   = &Store{}
	_ rest.Scoper                   = &Store{}
	_ rest.Storage                  = &Store{}
	_ rest.SingularNameProvider     = &Store{}
	_ rest.GroupVersionKindProvider = &Store{}
)

// FieldLabelConversion is the field label conversion function of SelfCluster. It accepts
// metadata.name, metadata.namespace and spec.displayName.
func FieldLabelConversion(label, value string) (string, string, error) {
	return selfread.ConvertFieldLabel(label, value, selfread.FieldDisplayName)
}

// Store serves SelfCluster from the management cluster cache.
type Store struct {
	clusters       mgmtcontrollers.ClusterCache
	asl            accesscontrol.AccessSetLookup
	synced         []cache.InformerSynced
	tableConvertor rest.TableConvertor
}

// New returns a SelfCluster store. It answers 503 until every function in synced reports true.
func New(clusters mgmtcontrollers.ClusterCache, asl accesscontrol.AccessSetLookup,
	synced []cache.InformerSynced) *Store {
	return &Store{
		clusters: clusters,
		asl:      asl,
		synced:   synced,
		tableConvertor: printerstorage.TableConvertor{
			TableGenerator: printers.NewTableGenerator().With(clusterPrintHandler),
		},
	}
}

// GroupVersionKind implements [rest.GroupVersionKindProvider].
func (s *Store) GroupVersionKind(_ schema.GroupVersion) schema.GroupVersionKind {
	return GVK
}

// NamespaceScoped implements [rest.Scoper].
func (s *Store) NamespaceScoped() bool {
	return false
}

// GetSingularName implements [rest.SingularNameProvider].
func (s *Store) GetSingularName() string {
	return SingularName
}

// New implements [rest.Storage].
func (s *Store) New() runtime.Object {
	return &ext.SelfCluster{}
}

// Destroy implements [rest.Storage].
func (s *Store) Destroy() {}

// NewList implements [rest.Lister].
func (s *Store) NewList() runtime.Object {
	return &ext.SelfClusterList{}
}

// ConvertToTable implements [rest.TableConvertor].
func (s *Store) ConvertToTable(ctx context.Context, object runtime.Object,
	tableOptions runtime.Object) (*metav1.Table, error) {
	return s.tableConvertor.ConvertToTable(ctx, object, tableOptions)
}

// Get implements [rest.Getter]. A cluster the caller can't see gets the same NotFound error as a
// cluster that doesn't exist.
func (s *Store) Get(ctx context.Context, name string, options *metav1.GetOptions) (runtime.Object, error) {
	if err := selfread.CheckGetOptions(options); err != nil {
		return nil, err
	}
	req, err := selfread.Begin(ctx, clusterGR, s.synced, s.asl)
	if err != nil {
		return nil, err
	}

	notFound := apierrors.NewNotFound(clusterGR, name)
	if !selfread.ReadGrants(req.AccessSet, selfread.ClustersGR, false).Allows("", name) {
		return nil, notFound
	}
	cluster, err := s.clusters.Get(name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, notFound
		}
		return nil, apierrors.NewInternalError(fmt.Errorf("reading cluster %s: %w", name, err))
	}
	return toSelfCluster(cluster), nil
}

// List implements [rest.Lister]. It returns the visible clusters that match the selectors, sorted by
// name, one page at a time when the request has a limit.
func (s *Store) List(ctx context.Context, options *metainternalversion.ListOptions) (runtime.Object, error) {
	req, err := selfread.Begin(ctx, clusterGR, s.synced, s.asl)
	if err != nil {
		return nil, err
	}
	opts, err := selfread.ParseListOptions(options, false, "")
	if err != nil {
		return nil, err
	}

	clusters, err := s.clusters.List(opts.Labels)
	if err != nil {
		return nil, apierrors.NewInternalError(fmt.Errorf("listing clusters: %w", err))
	}

	visible := selfread.ReadGrants(req.AccessSet, selfread.ClustersGR, false)
	matched := make([]*apimgmtv3.Cluster, 0, len(clusters))
	for _, cluster := range clusters {
		if visible.Allows("", cluster.Name) && opts.Fields.Matches(clusterFields(cluster)) {
			matched = append(matched, cluster)
		}
	}
	page, next, err := selfread.Page(matched, selfread.ObjectKey[*apimgmtv3.Cluster], opts)
	if err != nil {
		return nil, err
	}

	list := &ext.SelfClusterList{ListMeta: metav1.ListMeta{Continue: next}, Items: make([]ext.SelfCluster, 0, len(page))}
	for _, cluster := range page {
		list.Items = append(list.Items, *toSelfCluster(cluster))
	}
	return list, nil
}

func clusterFields(cluster *apimgmtv3.Cluster) fields.Set {
	return fields.Set{
		selfread.FieldName:        cluster.Name,
		selfread.FieldNamespace:   "",
		selfread.FieldDisplayName: cluster.Spec.DisplayName,
	}
}

// toSelfCluster copies the fields SelfCluster returns from cluster. Each field is copied on its
// own: a field added to the management types isn't returned until it is added here.
func toSelfCluster(cluster *apimgmtv3.Cluster) *ext.SelfCluster {
	result := &ext.SelfCluster{
		TypeMeta: metav1.TypeMeta{APIVersion: ext.SchemeGroupVersion.String(), Kind: GVK.Kind},
		ObjectMeta: metav1.ObjectMeta{
			Name:              cluster.Name,
			UID:               cluster.UID,
			ResourceVersion:   cluster.ResourceVersion,
			CreationTimestamp: cluster.CreationTimestamp,
			Labels:            maps.Clone(cluster.Labels),
		},
		Spec: ext.SelfClusterSpec{
			DisplayName:        cluster.Spec.DisplayName,
			Description:        cluster.Spec.Description,
			FleetWorkspaceName: cluster.Spec.FleetWorkspaceName,
			Internal:           cluster.Spec.Internal,
			LocalClusterAuthEndpoint: ext.SelfClusterAuthEndpoint{
				Enabled: cluster.Spec.LocalClusterAuthEndpoint.Enabled,
				FQDN:    cluster.Spec.LocalClusterAuthEndpoint.FQDN,
				CACerts: cluster.Spec.LocalClusterAuthEndpoint.CACerts,
			},
		},
		Status: ext.SelfClusterStatus{
			Driver:             cluster.Status.Driver,
			Provider:           cluster.Status.Provider,
			NodeCount:          cluster.Status.NodeCount,
			LinuxWorkerCount:   cluster.Status.LinuxWorkerCount,
			WindowsWorkerCount: cluster.Status.WindowsWorkerCount,
			Capacity:           cluster.Status.Capacity.DeepCopy(),
			Allocatable:        cluster.Status.Allocatable.DeepCopy(),
			Requested:          cluster.Status.Requested.DeepCopy(),
			Limits:             cluster.Status.Limits.DeepCopy(),
			CACert:             cluster.Status.CACert,
		},
	}
	if cluster.Spec.ImportedConfig != nil && cluster.Spec.ImportedConfig.PrivateRegistryURL != "" {
		result.Spec.ImportedConfig = &ext.SelfClusterImportedConfig{
			PrivateRegistryURL: cluster.Spec.ImportedConfig.PrivateRegistryURL,
		}
	}
	if cluster.Spec.ClusterSecrets.PrivateRegistryURL != "" {
		result.Spec.ClusterSecrets = &ext.SelfClusterSecrets{
			PrivateRegistryURL: cluster.Spec.ClusterSecrets.PrivateRegistryURL,
		}
	}
	if version := cluster.Status.Version; version != nil {
		result.Status.Version = &ext.SelfClusterVersion{
			GitVersion: version.GitVersion,
			Major:      version.Major,
			Minor:      version.Minor,
			Platform:   version.Platform,
		}
	}
	if info := cluster.Status.Info; info != nil {
		result.Status.Info = &ext.SelfClusterInfo{
			MachineProvider:   info.MachineProvider,
			KubernetesVersion: info.KubernetesVersion,
			NodeCount:         info.NodeCount,
			Arch:              info.Arch,
		}
		if ref := info.ProvisioningClusterRef; ref != nil {
			result.Status.Info.ProvisioningClusterRef = &ext.SelfObjectReference{
				APIVersion: ref.APIVersion,
				Kind:       ref.Kind,
				Namespace:  ref.Namespace,
				Name:       ref.Name,
			}
		}
	}
	for _, condition := range cluster.Status.Conditions {
		result.Status.Conditions = append(result.Status.Conditions, ext.SelfCondition{
			Type:               string(condition.Type),
			Status:             string(condition.Status),
			Reason:             condition.Reason,
			Message:            condition.Message,
			LastUpdateTime:     condition.LastUpdateTime,
			LastTransitionTime: condition.LastTransitionTime,
		})
	}

	result.Status.Summary = selfread.Summary(sourceGVK, &cluster.ObjectMeta, result.Status.Conditions)
	return result
}

func clusterPrintHandler(h printers.PrintHandler) {
	columns := []metav1.TableColumnDefinition{
		{Name: "Name", Type: "string", Format: "name", Description: metav1.ObjectMeta{}.SwaggerDoc()["name"]},
		{Name: "Display Name", Type: "string", Description: "Human-readable name of the cluster"},
		{Name: "State", Type: "string", Description: "State of the cluster"},
		{Name: "Provider", Type: "string", Description: "Kubernetes distribution of the cluster"},
		{Name: "Version", Type: "string", Description: "Kubernetes version of the cluster"},
		{Name: "Age", Type: "string", Description: metav1.ObjectMeta{}.SwaggerDoc()["creationTimestamp"]},
		{Name: "Driver", Type: "string", Priority: 1, Description: "Driver of the cluster"},
		{Name: "Nodes", Type: "integer", Priority: 1, Description: "Number of nodes"},
		{Name: "Connected", Type: "string", Priority: 1, Description: "Status of the Connected condition"},
	}
	_ = h.TableHandler(columns, printClusterList)
	_ = h.TableHandler(columns, printCluster)
}

func printCluster(cluster *ext.SelfCluster, _ printers.GenerateOptions) ([]metav1.TableRow, error) {
	version := ""
	if cluster.Status.Version != nil {
		version = cluster.Status.Version.GitVersion
	}
	nodes := cluster.Status.NodeCount
	if cluster.Status.Info != nil {
		if version == "" {
			version = cluster.Status.Info.KubernetesVersion
		}
		nodes = cluster.Status.Info.NodeCount
	}
	return []metav1.TableRow{{
		Object: runtime.RawExtension{Object: cluster},
		Cells: []any{
			cluster.Name,
			cluster.Spec.DisplayName,
			cluster.Status.Summary.State,
			cluster.Status.Provider,
			version,
			selfread.Age(cluster.CreationTimestamp),
			cluster.Status.Driver,
			int64(nodes),
			conditionStatus(cluster.Status.Conditions, string(apimgmtv3.ClusterConditionConnected)),
		},
	}}, nil
}

func printClusterList(list *ext.SelfClusterList, options printers.GenerateOptions) ([]metav1.TableRow, error) {
	rows := make([]metav1.TableRow, 0, len(list.Items))
	for i := range list.Items {
		row, err := printCluster(&list.Items[i], options)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row...)
	}
	return rows, nil
}

func conditionStatus(conditions []ext.SelfCondition, conditionType string) string {
	for _, condition := range conditions {
		if condition.Type == conditionType {
			return condition.Status
		}
	}
	return ""
}
