// Package selfnamespace implements the read-only ext store for SelfNamespace. The store serves a
// fixed set of fields from the Namespace cache of each downstream cluster, and returns only the
// namespaces the caller may get or list.
package selfnamespace

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/clustermanager"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread"
	mgmtcontrollers "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	"github.com/rancher/steve/pkg/accesscontrol"
	wranglercorev1 "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/apiserver/pkg/registry/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/kubernetes/pkg/printers"
	printerstorage "k8s.io/kubernetes/pkg/printers/storage"
)

const (
	// PluralName is the resource name of SelfNamespace.
	PluralName = "selfnamespaces"
	// SingularName is the singular resource name of SelfNamespace.
	SingularName = "selfnamespace"

	projectIDKey       = "field.cattle.io/projectId"
	systemNamespaceKey = "management.cattle.io/system-namespace"
	fleetManagedKey    = "fleet.cattle.io/managed"
	creatorIDKey       = "field.cattle.io/creatorId"
)

var (
	// GVK is the group, version and kind of SelfNamespace.
	GVK         = ext.SchemeGroupVersion.WithKind("SelfNamespace")
	namespaceGR = ext.Resource(PluralName)
)

var (
	_ rest.Getter                   = &Store{}
	_ rest.Lister                   = &Store{}
	_ rest.Scoper                   = &Store{}
	_ rest.Storage                  = &Store{}
	_ rest.SingularNameProvider     = &Store{}
	_ rest.GroupVersionKindProvider = &Store{}
)

// FieldLabelConversion is the field label conversion function of SelfNamespace. It accepts
// metadata.name and metadata.namespace.
func FieldLabelConversion(label, value string) (string, string, error) {
	return selfread.ConvertFieldLabel(label, value)
}

// DownstreamGetter returns the caches of a cluster whose controllers run on this replica.
type DownstreamGetter interface {
	Downstream(cluster *apimgmtv3.Cluster) (*clustermanager.Downstream, clustermanager.ControllersState)
}

// Store serves SelfNamespace from the Namespace cache of each downstream cluster. Items are
// namespaced by the ID of their cluster.
type Store struct {
	clusters       mgmtcontrollers.ClusterCache
	asl            accesscontrol.AccessSetLookup
	managers       func() DownstreamGetter
	synced         []cache.InformerSynced
	tableConvertor rest.TableConvertor
}

// New returns a SelfNamespace store. It answers 503 until every function in synced reports true and
// managers returns a cluster manager.
func New(clusters mgmtcontrollers.ClusterCache, asl accesscontrol.AccessSetLookup,
	managers func() DownstreamGetter, synced []cache.InformerSynced) *Store {
	return &Store{
		clusters: clusters,
		asl:      asl,
		managers: managers,
		synced:   synced,
		tableConvertor: printerstorage.TableConvertor{
			TableGenerator: printers.NewTableGenerator().With(namespacePrintHandler),
		},
	}
}

// GroupVersionKind implements [rest.GroupVersionKindProvider].
func (s *Store) GroupVersionKind(_ schema.GroupVersion) schema.GroupVersionKind {
	return GVK
}

// NamespaceScoped implements [rest.Scoper].
func (s *Store) NamespaceScoped() bool {
	return true
}

// GetSingularName implements [rest.SingularNameProvider].
func (s *Store) GetSingularName() string {
	return SingularName
}

// New implements [rest.Storage].
func (s *Store) New() runtime.Object {
	return &ext.SelfNamespace{}
}

// Destroy implements [rest.Storage].
func (s *Store) Destroy() {}

// NewList implements [rest.Lister].
func (s *Store) NewList() runtime.Object {
	return &ext.SelfNamespaceList{}
}

// ConvertToTable implements [rest.TableConvertor].
func (s *Store) ConvertToTable(ctx context.Context, object runtime.Object,
	tableOptions runtime.Object) (*metav1.Table, error) {
	return s.tableConvertor.ConvertToTable(ctx, object, tableOptions)
}

// downstreamRequest is a request on the namespaces of one cluster the caller can see.
type downstreamRequest struct {
	clusterID string
	// visible holds the namespaces the caller sees, gettable those the caller may get.
	visible    *selfread.Grants
	gettable   *selfread.Grants
	namespaces wranglercorev1.NamespaceCache
}

// begin starts a request on the namespaces of the cluster clusterID. It returns nil, with no error,
// when the caller can't see the cluster or it doesn't exist.
func (s *Store) begin(ctx context.Context, clusterID string) (*downstreamRequest, error) {
	req, err := selfread.Begin(ctx, namespaceGR, s.synced, s.asl)
	if err != nil {
		return nil, err
	}
	manager := s.managers()
	if manager == nil {
		return nil, selfread.Unavailable(fmt.Sprintf("%s: cluster data is not available yet, try again shortly",
			namespaceGR.String()), true)
	}

	if !selfread.ReadGrants(req.AccessSet, selfread.ClustersGR, false).Allows("", clusterID) {
		return nil, nil
	}
	cluster, err := s.clusters.Get(clusterID)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, apierrors.NewInternalError(fmt.Errorf("reading cluster %s: %w", clusterID, err))
	}

	downstream, state := manager.Downstream(cluster)
	if downstream == nil {
		return nil, selfread.Unavailable(fmt.Sprintf("cluster %s is unavailable", clusterID),
			retryable(cluster, state, time.Now()))
	}

	accessSet := downstream.AccessSetLookup.AccessFor(req.User)
	return &downstreamRequest{
		clusterID:  clusterID,
		visible:    selfread.VisibleNamespaces(accessSet),
		gettable:   selfread.GettableNamespaces(accessSet),
		namespaces: downstream.Namespaces,
	}, nil
}

// retryable reports whether a cluster whose caches aren't available is expected to become
// available on its own soon.
func retryable(cluster *apimgmtv3.Cluster, state clustermanager.ControllersState, now time.Time) bool {
	switch state.Phase {
	case clustermanager.ControllersStarting, clustermanager.ControllersRunning:
		return true
	case clustermanager.ControllersStopped:
		return cluster.DeletionTimestamp == nil && apimgmtv3.ClusterConditionProvisioned.IsTrue(cluster)
	case clustermanager.ControllersFailed:
		return cluster.DeletionTimestamp == nil && !state.RetryAt.After(now)
	}
	return false
}

// Get implements [rest.Getter]. A namespace the caller can't see, or in a cluster the caller can't
// see, gets the same NotFound error as a namespace that doesn't exist.
func (s *Store) Get(ctx context.Context, name string, options *metav1.GetOptions) (runtime.Object, error) {
	if err := selfread.CheckGetOptions(options); err != nil {
		return nil, err
	}
	req, err := s.begin(ctx, request.NamespaceValue(ctx))
	if err != nil {
		return nil, err
	}
	notFound := apierrors.NewNotFound(namespaceGR, name)
	if req == nil {
		return nil, notFound
	}
	namespace, err := req.namespaces.Get(name)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, apierrors.NewInternalError(fmt.Errorf("reading namespace %s of cluster %s: %w", name, req.clusterID, err))
	}
	if namespace == nil || !req.visible.Allows("", name) {
		return nil, notFound
	}
	return toSelfNamespace(req.clusterID, namespace, req.gettable.Allows("", name)), nil
}

// List implements [rest.Lister]. It lists the namespaces of one cluster and requires the cluster's
// namespace. It returns the visible namespaces that match the selectors, sorted by name, one page at
// a time when the request has a limit. Label selectors match the labels the items return, so the
// labels are computed for each visible namespace; the full item is built only for the page.
func (s *Store) List(ctx context.Context, options *metainternalversion.ListOptions) (runtime.Object, error) {
	clusterID := request.NamespaceValue(ctx)
	if clusterID == "" {
		return nil, apierrors.NewBadRequest(fmt.Sprintf("%s can only be listed in the namespace of a cluster",
			namespaceGR.String()))
	}
	opts, err := selfread.ParseListOptions(options, true, clusterID)
	if err != nil {
		return nil, err
	}
	req, err := s.begin(ctx, clusterID)
	if err != nil {
		return nil, err
	}

	if req == nil {
		return &ext.SelfNamespaceList{Items: []ext.SelfNamespace{}}, nil
	}
	namespaces, err := req.namespaces.List(labels.Everything())
	if err != nil {
		return nil, apierrors.NewInternalError(fmt.Errorf("listing namespaces of cluster %s: %w", clusterID, err))
	}
	matched := make([]*corev1.Namespace, 0, len(namespaces))
	for _, namespace := range namespaces {
		if !req.visible.Allows("", namespace.Name) {
			continue
		}
		itemLabels := namespaceLabels(clusterID, namespace, req.gettable.Allows("", namespace.Name))
		if !opts.Labels.Matches(labels.Set(itemLabels)) || !opts.Fields.Matches(namespaceFields(clusterID, namespace.Name)) {
			continue
		}
		matched = append(matched, namespace)
	}
	page, next, err := selfread.Page(matched, func(namespace *corev1.Namespace) selfread.Key {
		return selfread.Key{Namespace: clusterID, Name: namespace.Name}
	}, opts)
	if err != nil {
		return nil, err
	}

	list := &ext.SelfNamespaceList{ListMeta: metav1.ListMeta{Continue: next}, Items: make([]ext.SelfNamespace, 0, len(page))}
	for _, namespace := range page {
		list.Items = append(list.Items, *toSelfNamespace(clusterID, namespace, req.gettable.Allows("", namespace.Name)))
	}
	return list, nil
}

func namespaceFields(clusterID, name string) fields.Set {
	return fields.Set{
		selfread.FieldName:      name,
		selfread.FieldNamespace: clusterID,
	}
}

// projectOf returns the project in the field.cattle.io/projectId annotation, when the annotation is
// set to a project of the cluster clusterID.
func projectOf(clusterID string, annotations map[string]string) string {
	cluster, project, ok := strings.Cut(annotations[projectIDKey], ":")
	if !ok || cluster != clusterID {
		return ""
	}
	return project
}

// namespaceLabels returns the labels the SelfNamespace item of namespace, of the cluster clusterID,
// returns, or nil when there are none. With gettable, every downstream label is copied; otherwise
// only fleet.cattle.io/managed. The project label comes from the project annotation.
func namespaceLabels(clusterID string, namespace *corev1.Namespace, gettable bool) map[string]string {
	itemLabels := map[string]string{}
	if gettable {
		maps.Copy(itemLabels, namespace.Labels)
	} else if value, ok := namespace.Labels[fleetManagedKey]; ok {
		itemLabels[fleetManagedKey] = value
	}
	// The downstream label of this key is set by the downstream cluster; the store sets it from the
	// annotation instead.
	delete(itemLabels, projectIDKey)
	if project := projectOf(clusterID, namespace.Annotations); project != "" && len(validation.IsValidLabelValue(project)) == 0 {
		itemLabels[projectIDKey] = project
	}
	if len(itemLabels) == 0 {
		return nil
	}
	return itemLabels
}

// toSelfNamespace copies the fields SelfNamespace returns from namespace of the cluster clusterID.
// With gettable, every label and the creator annotation are copied too.
func toSelfNamespace(clusterID string, namespace *corev1.Namespace, gettable bool) *ext.SelfNamespace {
	result := &ext.SelfNamespace{
		TypeMeta: metav1.TypeMeta{APIVersion: ext.SchemeGroupVersion.String(), Kind: GVK.Kind},
		ObjectMeta: metav1.ObjectMeta{
			Name:            namespace.Name,
			Namespace:       clusterID,
			ResourceVersion: namespace.ResourceVersion,
			Labels:          namespaceLabels(clusterID, namespace, gettable),
		},
		Status: ext.SelfNamespaceStatus{Phase: string(namespace.Status.Phase)},
	}

	annotationKeys := []string{projectIDKey, systemNamespaceKey}
	if gettable {
		annotationKeys = append(annotationKeys, creatorIDKey)
	}
	for _, key := range annotationKeys {
		if value, ok := namespace.Annotations[key]; ok {
			if result.Annotations == nil {
				result.Annotations = map[string]string{}
			}
			result.Annotations[key] = value
		}
	}
	return result
}

func namespacePrintHandler(h printers.PrintHandler) {
	columns := []metav1.TableColumnDefinition{
		{Name: "Name", Type: "string", Format: "name", Description: metav1.ObjectMeta{}.SwaggerDoc()["name"]},
		{Name: "Project", Type: "string", Description: "Project the namespace belongs to"},
		{Name: "Status", Type: "string", Description: "Phase of the namespace"},
	}
	_ = h.TableHandler(columns, printNamespaceList)
	_ = h.TableHandler(columns, printNamespace)
}

func printNamespace(namespace *ext.SelfNamespace, _ printers.GenerateOptions) ([]metav1.TableRow, error) {
	return []metav1.TableRow{{
		Object: runtime.RawExtension{Object: namespace},
		Cells:  []any{namespace.Name, projectOf(namespace.Namespace, namespace.Annotations), namespace.Status.Phase},
	}}, nil
}

func printNamespaceList(list *ext.SelfNamespaceList, options printers.GenerateOptions) ([]metav1.TableRow, error) {
	rows := make([]metav1.TableRow, 0, len(list.Items))
	for i := range list.Items {
		row, err := printNamespace(&list.Items[i], options)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row...)
	}
	return rows, nil
}
