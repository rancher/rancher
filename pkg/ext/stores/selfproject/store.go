// Package selfproject implements the read-only ext store for SelfProject. The store serves a fixed
// set of fields from the management project cache, and returns only the projects the caller may get
// or list.
package selfproject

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
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/apiserver/pkg/registry/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/kubernetes/pkg/printers"
	printerstorage "k8s.io/kubernetes/pkg/printers/storage"
)

const (
	// PluralName is the resource name of SelfProject.
	PluralName = "selfprojects"
	// SingularName is the singular resource name of SelfProject.
	SingularName = "selfproject"
)

var (
	// GVK is the group, version and kind of SelfProject.
	GVK       = ext.SchemeGroupVersion.WithKind("SelfProject")
	projectGR = ext.Resource(PluralName)
	// sourceGVK is the kind of the objects SelfProject is served from.
	sourceGVK = apimgmtv3.SchemeGroupVersion.WithKind("Project")
)

var (
	_ rest.Getter                   = &Store{}
	_ rest.Lister                   = &Store{}
	_ rest.Scoper                   = &Store{}
	_ rest.Storage                  = &Store{}
	_ rest.SingularNameProvider     = &Store{}
	_ rest.GroupVersionKindProvider = &Store{}
)

// FieldLabelConversion is the field label conversion function of SelfProject. It accepts
// metadata.name, metadata.namespace, spec.displayName and spec.clusterName.
func FieldLabelConversion(label, value string) (string, string, error) {
	return selfread.ConvertFieldLabel(label, value, selfread.FieldDisplayName, selfread.FieldClusterName)
}

// Store serves SelfProject from the management project cache. Projects are namespaced by the ID of
// their cluster.
type Store struct {
	projects       mgmtcontrollers.ProjectCache
	asl            accesscontrol.AccessSetLookup
	synced         []cache.InformerSynced
	tableConvertor rest.TableConvertor
}

// New returns a SelfProject store. It answers 503 until every function in synced reports true.
func New(projects mgmtcontrollers.ProjectCache, asl accesscontrol.AccessSetLookup,
	synced []cache.InformerSynced) *Store {
	return &Store{
		projects: projects,
		asl:      asl,
		synced:   synced,
		tableConvertor: printerstorage.TableConvertor{
			TableGenerator: printers.NewTableGenerator().With(projectPrintHandler),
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
	return &ext.SelfProject{}
}

// Destroy implements [rest.Storage].
func (s *Store) Destroy() {}

// NewList implements [rest.Lister].
func (s *Store) NewList() runtime.Object {
	return &ext.SelfProjectList{}
}

// ConvertToTable implements [rest.TableConvertor].
func (s *Store) ConvertToTable(ctx context.Context, object runtime.Object,
	tableOptions runtime.Object) (*metav1.Table, error) {
	return s.tableConvertor.ConvertToTable(ctx, object, tableOptions)
}

// Get implements [rest.Getter]. A project the caller can't see gets the same NotFound error as a
// project that doesn't exist.
func (s *Store) Get(ctx context.Context, name string, options *metav1.GetOptions) (runtime.Object, error) {
	if err := selfread.CheckGetOptions(options); err != nil {
		return nil, err
	}
	req, err := selfread.Begin(ctx, projectGR, s.synced, s.asl)
	if err != nil {
		return nil, err
	}

	clusterID := request.NamespaceValue(ctx)
	notFound := apierrors.NewNotFound(projectGR, name)
	if !selfread.ReadGrants(req.AccessSet, selfread.ProjectsGR, true).Allows(clusterID, name) {
		return nil, notFound
	}
	project, err := s.projects.Get(clusterID, name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, notFound
		}
		return nil, apierrors.NewInternalError(fmt.Errorf("reading project %s/%s: %w", clusterID, name, err))
	}
	return toSelfProject(project), nil
}

// List implements [rest.Lister]. Without a namespace it lists the projects of every cluster. It
// returns the visible projects that match the selectors, sorted by cluster, then name, one page at a
// time when the request has a limit.
func (s *Store) List(ctx context.Context, options *metainternalversion.ListOptions) (runtime.Object, error) {
	req, err := selfread.Begin(ctx, projectGR, s.synced, s.asl)
	if err != nil {
		return nil, err
	}
	namespace := request.NamespaceValue(ctx)
	opts, err := selfread.ParseListOptions(options, true, namespace)
	if err != nil {
		return nil, err
	}

	projects, err := s.projects.List(namespace, opts.Labels)
	if err != nil {
		return nil, apierrors.NewInternalError(fmt.Errorf("listing projects: %w", err))
	}

	visible := selfread.ReadGrants(req.AccessSet, selfread.ProjectsGR, true)
	matched := make([]*apimgmtv3.Project, 0, len(projects))
	for _, project := range projects {
		if visible.Allows(project.Namespace, project.Name) && opts.Fields.Matches(projectFields(project)) {
			matched = append(matched, project)
		}
	}
	page, next, err := selfread.Page(matched, selfread.ObjectKey[*apimgmtv3.Project], opts)
	if err != nil {
		return nil, err
	}

	list := &ext.SelfProjectList{ListMeta: metav1.ListMeta{Continue: next}, Items: make([]ext.SelfProject, 0, len(page))}
	for _, project := range page {
		list.Items = append(list.Items, *toSelfProject(project))
	}
	return list, nil
}

func projectFields(project *apimgmtv3.Project) fields.Set {
	return fields.Set{
		selfread.FieldName:        project.Name,
		selfread.FieldNamespace:   project.Namespace,
		selfread.FieldDisplayName: project.Spec.DisplayName,
		selfread.FieldClusterName: project.Spec.ClusterName,
	}
}

// toSelfProject copies the fields SelfProject returns from project.
func toSelfProject(project *apimgmtv3.Project) *ext.SelfProject {
	result := &ext.SelfProject{
		TypeMeta: metav1.TypeMeta{APIVersion: ext.SchemeGroupVersion.String(), Kind: GVK.Kind},
		ObjectMeta: metav1.ObjectMeta{
			Name:              project.Name,
			Namespace:         project.Namespace,
			UID:               project.UID,
			ResourceVersion:   project.ResourceVersion,
			CreationTimestamp: project.CreationTimestamp,
			Labels:            maps.Clone(project.Labels),
		},
		Spec: ext.SelfProjectSpec{
			DisplayName: project.Spec.DisplayName,
			Description: project.Spec.Description,
			ClusterName: project.Spec.ClusterName,
		},
		Status: ext.SelfProjectStatus{
			BackingNamespace: project.GetProjectBackingNamespace(),
		},
	}
	for _, condition := range project.Status.Conditions {
		result.Status.Conditions = append(result.Status.Conditions, ext.SelfCondition{
			Type:               condition.Type,
			Status:             string(condition.Status),
			Reason:             condition.Reason,
			Message:            condition.Message,
			LastUpdateTime:     condition.LastUpdateTime,
			LastTransitionTime: condition.LastTransitionTime,
		})
	}

	result.Status.Summary = selfread.Summary(sourceGVK, &project.ObjectMeta, result.Status.Conditions)
	return result
}

func projectPrintHandler(h printers.PrintHandler) {
	columns := []metav1.TableColumnDefinition{
		{Name: "Name", Type: "string", Format: "name", Description: metav1.ObjectMeta{}.SwaggerDoc()["name"]},
		{Name: "Display Name", Type: "string", Description: "Human-readable name of the project"},
		{Name: "Cluster", Type: "string", Description: "ID of the cluster the project belongs to"},
		{Name: "Age", Type: "string", Description: metav1.ObjectMeta{}.SwaggerDoc()["creationTimestamp"]},
		{Name: "Backing Namespace", Type: "string", Priority: 1, Description: "Namespace that holds the project's resources"},
		{Name: "Description", Type: "string", Priority: 1, Description: "Human-readable description of the project"},
	}
	_ = h.TableHandler(columns, printProjectList)
	_ = h.TableHandler(columns, printProject)
}

func printProject(project *ext.SelfProject, _ printers.GenerateOptions) ([]metav1.TableRow, error) {
	return []metav1.TableRow{{
		Object: runtime.RawExtension{Object: project},
		Cells: []any{
			project.Name,
			project.Spec.DisplayName,
			project.Spec.ClusterName,
			selfread.Age(project.CreationTimestamp),
			project.Status.BackingNamespace,
			project.Spec.Description,
		},
	}}, nil
}

func printProjectList(list *ext.SelfProjectList, options printers.GenerateOptions) ([]metav1.TableRow, error) {
	rows := make([]metav1.TableRow, 0, len(list.Items))
	for i := range list.Items {
		row, err := printProject(&list.Items[i], options)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row...)
	}
	return rows, nil
}
