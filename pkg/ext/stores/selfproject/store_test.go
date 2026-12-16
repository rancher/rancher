package selfproject

import (
	"net/http"
	"testing"

	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread/selfreadtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/cache"
)

func projectIDs(t *testing.T, obj runtime.Object) []string {
	t.Helper()
	list, ok := obj.(*ext.SelfProjectList)
	require.True(t, ok, "got %T", obj)
	ids := []string{}
	for _, item := range list.Items {
		ids = append(ids, item.Namespace+"/"+item.Name)
	}
	return ids
}

func TestProjectStoreListVisibility(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")

	tests := []struct {
		name      string
		groups    []string
		namespace string
		rbac      []runtime.Object
		want      []string
	}{
		{
			name: "AdminSeesEveryProject",
			rbac: selfreadtest.AdminGrants(alice),
			want: []string{"c-a/p-1", "c-a/p-2", "c-b/p-3", "local/p-local"},
		},
		{
			name:      "AdminListsTheProjectsOfOneCluster",
			namespace: "c-a",
			rbac:      selfreadtest.AdminGrants(alice),
			want:      []string{"c-a/p-1", "c-a/p-2"},
		},
		{
			name: "ClusterOwnerSeesEveryProjectOfTheirCluster",
			rbac: selfreadtest.ClusterOwnerGrants("c-a", alice),
			want: []string{"c-a/p-1", "c-a/p-2"},
		},
		{
			name: "ClusterMemberSeesNoProjects",
			rbac: selfreadtest.ClusterMemberGrants("c-a", alice),
			want: []string{},
		},
		{
			name: "ClusterMemberWithProjectsViewSeesTheProjects",
			rbac: selfreadtest.Join(selfreadtest.ClusterMemberGrants("c-b", alice), projectsViewGrants("c-b", alice)),
			want: []string{"c-b/p-3"},
		},
		{
			name: "ProjectMemberSeesOnlyTheirProject",
			rbac: selfreadtest.ProjectMemberGrants("c-a", "p-1", alice),
			want: []string{"c-a/p-1"},
		},
		{
			name:      "ProjectMemberListingAnotherClusterSeesNothing",
			namespace: "c-b",
			rbac:      selfreadtest.ProjectMemberGrants("c-a", "p-1", alice),
			want:      []string{},
		},
		{
			name:   "GroupBoundProjectMemberSeesTheProject",
			groups: []string{"okta_group://devs"},
			rbac:   selfreadtest.ProjectMemberGrants("c-b", "p-3", selfreadtest.GroupSubject("okta_group://devs")),
			want:   []string{"c-b/p-3"},
		},
		{
			name: "UserWithoutBindingsSeesNothing",
			want: []string{},
		},
		{
			name: "UnnamedGetInAClusterNamespaceShowsItsProjects",
			rbac: selfreadtest.GrantNamespace("c-b", "projects-get", alice, selfreadtest.Rule("management.cattle.io", "projects", nil, "get")),
			want: []string{"c-b/p-3"},
		},
		{
			name: "SameProjectNameInAnotherClusterStaysHidden",
			rbac: selfreadtest.GrantNamespace("c-b", "p-1-projectmember", alice, selfreadtest.Rule("management.cattle.io", "projects", []string{"p-1"}, "get")),
			want: []string{},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			store := New(selfreadtest.NewProjectCache(t, selfreadtest.Projects()...), selfreadtest.NewAccessStore(t, test.rbac...), selfreadtest.Synced())

			got, err := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice", test.groups...), test.namespace), nil)
			require.NoError(t, err)
			assert.Equal(t, test.want, projectIDs(t, got))
		})
	}
}

func TestProjectStoreGet(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	member := selfreadtest.ProjectMemberGrants("c-a", "p-1", alice)

	t.Run("VisibleProjectIsReturned", func(t *testing.T) {
		t.Parallel()
		store := New(selfreadtest.NewProjectCache(t, selfreadtest.Projects()...), selfreadtest.NewAccessStore(t, member...), selfreadtest.Synced())

		got, err := store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a"), "p-1", &metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, "Project 1", got.(*ext.SelfProject).Spec.DisplayName)
	})

	t.Run("HiddenAndMissingProjectsGetTheSameNotFound", func(t *testing.T) {
		t.Parallel()
		withHidden := New(selfreadtest.NewProjectCache(t, selfreadtest.Projects()...), selfreadtest.NewAccessStore(t, member...), selfreadtest.Synced())
		withoutIt := New(selfreadtest.NewProjectCache(t, selfreadtest.Project("c-a", "p-1", "Project 1")), selfreadtest.NewAccessStore(t, member...), selfreadtest.Synced())
		ctx := selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a")

		_, hiddenErr := withHidden.Get(ctx, "p-2", &metav1.GetOptions{})
		_, missingErr := withoutIt.Get(ctx, "p-2", &metav1.GetOptions{})

		require.True(t, apierrors.IsNotFound(hiddenErr), "got %v", hiddenErr)
		assert.Equal(t, missingErr, hiddenErr)
		assert.Equal(t, `selfprojects.ext.cattle.io "p-2" not found`, hiddenErr.Error())
	})

	t.Run("ProjectNameInTheWrongClusterIsNotFound", func(t *testing.T) {
		t.Parallel()
		store := New(selfreadtest.NewProjectCache(t, selfreadtest.Projects()...), selfreadtest.NewAccessStore(t, selfreadtest.AdminGrants(alice)...), selfreadtest.Synced())

		_, err := store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-b"), "p-1", &metav1.GetOptions{})
		assert.True(t, apierrors.IsNotFound(err), "got %v", err)
	})
}

func TestProjectStoreGetResourceVersion(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	member := selfreadtest.ProjectMemberGrants("c-a", "p-1", alice)
	store := New(selfreadtest.NewProjectCache(t, selfreadtest.Projects()...), selfreadtest.NewAccessStore(t, member...), selfreadtest.Synced())
	ctx := selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a")

	t.Run("OtherVersionIsTheSameBadRequestForVisibleHiddenAndMissingProjects", func(t *testing.T) {
		t.Parallel()
		want := apierrors.NewBadRequest(`get requests support only resourceVersion "" or "0", not "5"`)
		for _, name := range []string{"p-1", "p-2", "p-zzz"} {
			_, err := store.Get(ctx, name, &metav1.GetOptions{ResourceVersion: "5"})
			assert.Equal(t, want, err, name)
		}
	})

	t.Run("OtherVersionIsABadRequestBeforeTheCachesHaveSynced", func(t *testing.T) {
		t.Parallel()
		notSynced := []cache.InformerSynced{func() bool { return false }}
		store := New(selfreadtest.NewProjectCache(t, selfreadtest.Projects()...), selfreadtest.NewAccessStore(t, member...), notSynced)

		_, err := store.Get(ctx, "p-1", &metav1.GetOptions{ResourceVersion: "5"})
		assert.Equal(t, int32(http.StatusBadRequest), selfreadtest.StatusCode(err))
	})
}

func TestProjectStoreListOptions(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")

	tests := []struct {
		name     string
		options  *metainternalversion.ListOptions
		want     []string
		wantCode int32
	}{
		{
			name:    "ClusterNameFieldSelectorReturnsOnlyVisibleProjects",
			options: &metainternalversion.ListOptions{FieldSelector: fields.OneTermEqualSelector(selfread.FieldClusterName, "c-a")},
			want:    []string{"c-a/p-1"},
		},
		{
			name:    "DisplayNameFieldSelectorOnAHiddenProjectReturnsNothing",
			options: &metainternalversion.ListOptions{FieldSelector: fields.OneTermEqualSelector(selfread.FieldDisplayName, "Project 2")},
			want:    []string{},
		},
		{
			name:    "NamespaceFieldSelectorReturnsOnlyVisibleProjects",
			options: &metainternalversion.ListOptions{FieldSelector: fields.OneTermEqualSelector(selfread.FieldNamespace, "c-b")},
			want:    []string{"c-b/p-3"},
		},
		{
			name:     "ResourceVersionWithoutAMatchIsABadRequest",
			options:  &metainternalversion.ListOptions{ResourceVersion: "5"},
			wantCode: http.StatusBadRequest,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rbac := selfreadtest.Join(selfreadtest.ProjectMemberGrants("c-a", "p-1", alice), selfreadtest.ClusterOwnerGrants("c-b", alice))
			store := New(selfreadtest.NewProjectCache(t, selfreadtest.Projects()...), selfreadtest.NewAccessStore(t, rbac...), selfreadtest.Synced())

			got, err := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice"), ""), test.options)
			if test.wantCode != 0 {
				require.Error(t, err)
				assert.Equal(t, test.wantCode, selfreadtest.StatusCode(err))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.want, projectIDs(t, got))
		})
	}
}

func TestProjectStoreReadiness(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	notSynced := []cache.InformerSynced{func() bool { return false }}
	store := New(selfreadtest.NewProjectCache(t, selfreadtest.Projects()...), selfreadtest.NewAccessStore(t, selfreadtest.AdminGrants(alice)...), notSynced)

	_, listErr := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice"), ""), nil)
	_, getErr := store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a"), "p-1", &metav1.GetOptions{})

	for _, err := range []error{listErr, getErr} {
		assert.Equal(t, int32(http.StatusServiceUnavailable), selfreadtest.StatusCode(err))
		assert.Equal(t, int32(selfread.RetryAfterSeconds), selfreadtest.RetryAfter(err))
	}
}

// projectsViewGrants is what the projects-view role grants in a cluster's namespace.
func projectsViewGrants(cluster string, subject rbacv1.Subject) []runtime.Object {
	return selfreadtest.GrantNamespace(cluster, "projects-view", subject,
		selfreadtest.Rule("management.cattle.io", "projects", nil, "get", "list", "watch"))
}
