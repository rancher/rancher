// Package selfreadtest holds the test fixtures shared by the tests of the SelfCluster, SelfProject
// and SelfNamespace stores.
package selfreadtest

import (
	"context"
	"errors"
	"strings"
	"testing"

	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/clustermanager"
	"github.com/rancher/steve/pkg/accesscontrol"
	rbaccontrollers "github.com/rancher/wrangler/v3/pkg/generated/controllers/rbac/v1"
	"github.com/rancher/wrangler/v3/pkg/generic"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/tools/cache"
)

// The fakes below give steve's access store real in-memory RBAC caches, so tests build access sets
// from the roles and bindings Rancher creates.

type clusterRoles struct {
	rbaccontrollers.ClusterRoleController
	cache generic.NonNamespacedCacheInterface[*rbacv1.ClusterRole]
	// Unsynced makes the informer report that it hasn't synced.
	Unsynced bool
}

func (c clusterRoles) Cache() generic.NonNamespacedCacheInterface[*rbacv1.ClusterRole] {
	return c.cache
}

type clusterRoleBindings struct {
	rbaccontrollers.ClusterRoleBindingController
	cache generic.NonNamespacedCacheInterface[*rbacv1.ClusterRoleBinding]
	// Unsynced makes the informer report that it hasn't synced.
	Unsynced bool
}

func (c clusterRoleBindings) Cache() generic.NonNamespacedCacheInterface[*rbacv1.ClusterRoleBinding] {
	return c.cache
}

type roles struct {
	rbaccontrollers.RoleController
	cache generic.CacheInterface[*rbacv1.Role]
	// Unsynced makes the informer report that it hasn't synced.
	Unsynced bool
}

func (c roles) Cache() generic.CacheInterface[*rbacv1.Role] { return c.cache }

type roleBindings struct {
	rbaccontrollers.RoleBindingController
	cache generic.CacheInterface[*rbacv1.RoleBinding]
	// Unsynced makes the informer report that it hasn't synced.
	Unsynced bool
}

func (c roleBindings) Cache() generic.CacheInterface[*rbacv1.RoleBinding] { return c.cache }

// SyncedInformer is an informer that reports whether it has synced.
type SyncedInformer struct {
	cache.SharedIndexInformer
	Synced bool
}

// HasSynced implements [cache.SharedIndexInformer].
func (i SyncedInformer) HasSynced() bool { return i.Synced }

func (c clusterRoles) Informer() cache.SharedIndexInformer {
	return SyncedInformer{Synced: !c.Unsynced}
}
func (c clusterRoleBindings) Informer() cache.SharedIndexInformer {
	return SyncedInformer{Synced: !c.Unsynced}
}
func (c roles) Informer() cache.SharedIndexInformer { return SyncedInformer{Synced: !c.Unsynced} }
func (c roleBindings) Informer() cache.SharedIndexInformer {
	return SyncedInformer{Synced: !c.Unsynced}
}

// FakeRBAC holds the fake RBAC controllers an access store reads.
type FakeRBAC struct {
	ClusterRoles        clusterRoles
	ClusterRoleBindings clusterRoleBindings
	Roles               roles
	RoleBindings        roleBindings
}

func (f *FakeRBAC) ClusterRole() rbaccontrollers.ClusterRoleController { return f.ClusterRoles }
func (f *FakeRBAC) ClusterRoleBinding() rbaccontrollers.ClusterRoleBindingController {
	return f.ClusterRoleBindings
}
func (f *FakeRBAC) Role() rbaccontrollers.RoleController               { return f.Roles }
func (f *FakeRBAC) RoleBinding() rbaccontrollers.RoleBindingController { return f.RoleBindings }

func newIndexer() cache.Indexer {
	return cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
}

// NewAccessStore returns a steve access store over the RBAC objects in objs.
func NewAccessStore(t testing.TB, objs ...runtime.Object) accesscontrol.AccessSetLookup {
	t.Helper()
	asl, _ := NewAccessStoreAndRBAC(t, objs...)
	return asl
}

// NewAccessStoreAndRBAC returns a steve access store over the RBAC objects in objs, and the RBAC
// controllers it reads.
func NewAccessStoreAndRBAC(t testing.TB, objs ...runtime.Object) (accesscontrol.AccessSetLookup, *FakeRBAC) {
	t.Helper()
	crs, crbs, rs, rbs := newIndexer(), newIndexer(), newIndexer(), newIndexer()
	rbac := &FakeRBAC{
		ClusterRoles:        clusterRoles{cache: generic.NewNonNamespacedCache[*rbacv1.ClusterRole](crs, rbacv1.Resource("clusterroles"))},
		ClusterRoleBindings: clusterRoleBindings{cache: generic.NewNonNamespacedCache[*rbacv1.ClusterRoleBinding](crbs, rbacv1.Resource("clusterrolebindings"))},
		Roles:               roles{cache: generic.NewCache[*rbacv1.Role](rs, rbacv1.Resource("roles"))},
		RoleBindings:        roleBindings{cache: generic.NewCache[*rbacv1.RoleBinding](rbs, rbacv1.Resource("rolebindings"))},
	}
	// The store adds its indexers when it is built, before the caches hold objects.
	asl := accesscontrol.NewAccessStore(context.Background(), false, rbac)
	for _, obj := range objs {
		var err error
		switch o := obj.(type) {
		case *rbacv1.ClusterRole:
			err = crs.Add(o)
		case *rbacv1.ClusterRoleBinding:
			err = crbs.Add(o)
		case *rbacv1.Role:
			err = rs.Add(o)
		case *rbacv1.RoleBinding:
			err = rbs.Add(o)
		default:
			t.Fatalf("unexpected RBAC object %T", obj)
		}
		require.NoError(t, err)
	}
	return asl, rbac
}

// UserSubject returns an RBAC subject for the user name.
func UserSubject(name string) rbacv1.Subject {
	return rbacv1.Subject{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: name}
}

// GroupSubject returns an RBAC subject for the group name.
func GroupSubject(name string) rbacv1.Subject {
	return rbacv1.Subject{Kind: rbacv1.GroupKind, APIGroup: rbacv1.GroupName, Name: name}
}

// Rule returns a policy rule that grants verbs on the named objects of resource in group.
func Rule(group, resource string, names []string, verbs ...string) rbacv1.PolicyRule {
	return rbacv1.PolicyRule{APIGroups: []string{group}, Resources: []string{resource}, ResourceNames: names, Verbs: verbs}
}

// GrantCluster returns a ClusterRole with rules and its binding to subject.
func GrantCluster(name string, subject rbacv1.Subject, rules ...rbacv1.PolicyRule) []runtime.Object {
	return []runtime.Object{
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}, Rules: rules},
		&rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-" + subject.Name},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name},
			Subjects:   []rbacv1.Subject{subject},
		},
	}
}

// GrantNamespace returns a Role in namespace with rules and its binding to subject.
func GrantNamespace(namespace, name string, subject rbacv1.Subject, rules ...rbacv1.PolicyRule) []runtime.Object {
	return []runtime.Object{
		&rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}, Rules: rules},
		&rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name + "-" + subject.Name},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: name},
			Subjects:   []rbacv1.Subject{subject},
		},
	}
}

// Join returns the objects of every group in one list.
func Join(groups ...[]runtime.Object) []runtime.Object {
	var result []runtime.Object
	for _, group := range groups {
		result = append(result, group...)
	}
	return result
}

// AdminGrants is what the admin global role grants.
func AdminGrants(subject rbacv1.Subject) []runtime.Object {
	return GrantCluster("admin-"+subject.Name, subject, Rule("*", "*", nil, "*"),
		rbacv1.PolicyRule{NonResourceURLs: []string{"*"}, Verbs: []string{"*"}})
}

// ClusterMemberGrants is what a cluster member binding grants, also bound for project members.
func ClusterMemberGrants(cluster string, subject rbacv1.Subject) []runtime.Object {
	return GrantCluster(cluster+"-clustermember", subject,
		Rule("management.cattle.io", "clusters", []string{cluster}, "get"))
}

// ClusterOwnerGrants is what a cluster owner binding grants: the cluster, and the projects in the
// cluster's namespace through the management plane role.
func ClusterOwnerGrants(cluster string, subject rbacv1.Subject) []runtime.Object {
	return Join(
		GrantCluster(cluster+"-clusterowner", subject,
			Rule("management.cattle.io", "clusters", []string{cluster}, "*")),
		GrantNamespace(cluster, "cluster-owner", subject,
			Rule("management.cattle.io", "projects", nil, "get", "list", "watch")),
	)
}

// ProjectMemberGrants is what a project member binding grants in the local cluster.
func ProjectMemberGrants(cluster, project string, subject rbacv1.Subject) []runtime.Object {
	return Join(
		ClusterMemberGrants(cluster, subject),
		GrantNamespace(cluster, project+"-projectmember", subject,
			Rule("management.cattle.io", "projects", []string{project}, "get")),
	)
}

// User returns an authenticated user with name and groups.
func User(name string, groups ...string) user.Info {
	return &user.DefaultInfo{Name: name, Groups: append([]string{"system:authenticated"}, groups...)}
}

// UserContext returns a request context of userInfo, in namespace when it isn't empty.
func UserContext(userInfo user.Info, namespace string) context.Context {
	ctx := request.WithUser(context.Background(), userInfo)
	if namespace != "" {
		ctx = request.WithNamespace(ctx, namespace)
	}
	return ctx
}

// NewClusterCache returns a cluster cache holding clusters.
func NewClusterCache(t testing.TB, clusters ...*apimgmtv3.Cluster) *generic.NonNamespacedCache[*apimgmtv3.Cluster] {
	t.Helper()
	clusterCache, _ := NewClusterCacheAndIndexer(t, clusters...)
	return clusterCache
}

// NewClusterCacheAndIndexer returns a cluster cache holding clusters, and the indexer it reads, for
// tests that change the cache between requests.
func NewClusterCacheAndIndexer(t testing.TB, clusters ...*apimgmtv3.Cluster) (*generic.NonNamespacedCache[*apimgmtv3.Cluster], cache.Indexer) {
	t.Helper()
	indexer := newIndexer()
	for _, cluster := range clusters {
		require.NoError(t, indexer.Add(cluster))
	}
	return generic.NewNonNamespacedCache[*apimgmtv3.Cluster](indexer, schema.GroupResource{Group: "management.cattle.io", Resource: "clusters"}), indexer
}

// NewProjectCache returns a project cache holding projects.
func NewProjectCache(t testing.TB, projects ...*apimgmtv3.Project) *generic.Cache[*apimgmtv3.Project] {
	t.Helper()
	projectCache, _ := NewProjectCacheAndIndexer(t, projects...)
	return projectCache
}

// NewProjectCacheAndIndexer returns a project cache holding projects, and the indexer it reads, for
// tests that change the cache between requests.
func NewProjectCacheAndIndexer(t testing.TB, projects ...*apimgmtv3.Project) (*generic.Cache[*apimgmtv3.Project], cache.Indexer) {
	t.Helper()
	indexer := newIndexer()
	for _, project := range projects {
		require.NoError(t, indexer.Add(project))
	}
	return generic.NewCache[*apimgmtv3.Project](indexer, schema.GroupResource{Group: "management.cattle.io", Resource: "projects"}), indexer
}

// NewNamespaceCache returns a namespace cache holding namespaces.
func NewNamespaceCache(t testing.TB, namespaces ...*corev1.Namespace) *generic.NonNamespacedCache[*corev1.Namespace] {
	t.Helper()
	namespaceCache, _ := NewNamespaceCacheAndIndexer(t, namespaces...)
	return namespaceCache
}

// NewNamespaceCacheAndIndexer returns a namespace cache holding namespaces, and the indexer it
// reads, for tests that change the cache between requests.
func NewNamespaceCacheAndIndexer(t testing.TB, namespaces ...*corev1.Namespace) (*generic.NonNamespacedCache[*corev1.Namespace], cache.Indexer) {
	t.Helper()
	indexer := newIndexer()
	for _, namespace := range namespaces {
		require.NoError(t, indexer.Add(namespace))
	}
	return generic.NewNonNamespacedCache[*corev1.Namespace](indexer, corev1.Resource("namespaces")), indexer
}

// Cluster returns a provisioned cluster.
func Cluster(name, displayName string) *apimgmtv3.Cluster {
	cluster := &apimgmtv3.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name), ResourceVersion: "10"},
		Spec:       apimgmtv3.ClusterSpec{DisplayName: displayName},
	}
	apimgmtv3.ClusterConditionProvisioned.True(cluster)
	return cluster
}

// Project returns a project of cluster.
func Project(cluster, name, displayName string) *apimgmtv3.Project {
	return &apimgmtv3.Project{
		ObjectMeta: metav1.ObjectMeta{Namespace: cluster, Name: name, ResourceVersion: "20"},
		Spec:       apimgmtv3.ProjectSpec{DisplayName: displayName, ClusterName: cluster},
	}
}

// Namespace returns an active namespace with labels and, when projectAnnotation isn't empty, the
// field.cattle.io/projectId annotation.
func Namespace(name, projectAnnotation string, labels map[string]string) *corev1.Namespace {
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: name, ResourceVersion: "30", Labels: map[string]string{
			corev1.LabelMetadataName: name,
		}},
		Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
	}
	for k, v := range labels {
		namespace.Labels[k] = v
	}
	if projectAnnotation != "" {
		namespace.Annotations = map[string]string{projectIDKey: projectAnnotation}
	}
	return namespace
}

// FakeManager returns fixed downstream caches and states by cluster name.
type FakeManager struct {
	Downstreams map[string]*clustermanager.Downstream
	States      map[string]clustermanager.ControllersState
}

// Downstream implements the DownstreamGetter of the SelfNamespace store.
func (m *FakeManager) Downstream(cluster *apimgmtv3.Cluster) (*clustermanager.Downstream, clustermanager.ControllersState) {
	if downstream, ok := m.Downstreams[cluster.Name]; ok {
		return downstream, clustermanager.ControllersState{}
	}
	if state, ok := m.States[cluster.Name]; ok {
		return nil, state
	}
	return nil, clustermanager.ControllersState{Phase: clustermanager.ControllersStopped}
}

// Synced returns informer sync functions that report true.
func Synced() []cache.InformerSynced {
	return []cache.InformerSynced{func() bool { return true }}
}

// The annotation and label keys the SelfNamespace store reads.
const (
	projectIDKey       = "field.cattle.io/projectId"
	systemNamespaceKey = "management.cattle.io/system-namespace"
	fleetManagedKey    = "fleet.cattle.io/managed"
	creatorIDKey       = "field.cattle.io/creatorId"
)

// Clusters returns the clusters local, c-a and c-b.
func Clusters() []*apimgmtv3.Cluster {
	return []*apimgmtv3.Cluster{
		Cluster("local", "local"),
		Cluster("c-a", "Cluster A"),
		Cluster("c-b", "Cluster B"),
	}
}

// Projects returns the projects p-1 and p-2 of c-a, p-3 of c-b and p-local of local.
func Projects() []*apimgmtv3.Project {
	return []*apimgmtv3.Project{
		Project("c-a", "p-1", "Project 1"),
		Project("c-a", "p-2", "Project 2"),
		Project("c-b", "p-3", "Project 3"),
		Project("local", "p-local", "System"),
	}
}

var longProjectName = "p-" + strings.Repeat("x", 70)

// Namespaces returns the namespaces of a downstream cluster. ns-1 carries every label and
// annotation the SelfNamespace store reads, and some it leaves out.
func Namespaces() []*corev1.Namespace {
	ns1 := Namespace("ns-1", "c-a:p-1", map[string]string{
		"team":          "x",
		fleetManagedKey: "true",
		projectIDKey:    "set-downstream",
	})
	ns1.Annotations[creatorIDKey] = "u-alice"
	ns1.Annotations[systemNamespaceKey] = "false"
	ns1.Annotations["other.io/annotation"] = "hidden"
	return []*corev1.Namespace{
		ns1,
		Namespace("ns-2", "c-a:p-1", map[string]string{"team": "x"}),
		Namespace("ns-3", "c-a:p-2", nil),
		Namespace("ns-other", "c-b:p-3", map[string]string{projectIDKey: "set-downstream"}),
		Namespace("ns-long", "c-a:"+longProjectName, map[string]string{projectIDKey: "set-downstream"}),
		Namespace("kube-public", "", nil),
		Namespace("x", "", nil),
		Namespace("y", "", nil),
	}
}

// StatusCode returns the HTTP status code of err, or 0 for no error.
func StatusCode(err error) int32 {
	if err == nil {
		return 0
	}
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		return status.Status().Code
	}
	return -1
}

// RetryAfter returns the Retry-After seconds err carries.
func RetryAfter(err error) int32 {
	var status apierrors.APIStatus
	if errors.As(err, &status) && status.Status().Details != nil {
		return status.Status().Details.RetryAfterSeconds
	}
	return 0
}
