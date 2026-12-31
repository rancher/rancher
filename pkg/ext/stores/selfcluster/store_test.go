package selfcluster

import (
	"net/http"
	"testing"

	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread/selfreadtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/cache"
)

func clusterNames(t *testing.T, obj runtime.Object) []string {
	t.Helper()
	list, ok := obj.(*ext.SelfClusterList)
	require.True(t, ok, "got %T", obj)
	names := []string{}
	for _, item := range list.Items {
		names = append(names, item.Name)
	}
	return names
}

func TestClusterStoreListVisibility(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")

	tests := []struct {
		name   string
		user   string
		groups []string
		rbac   []runtime.Object
		want   []string
	}{
		{
			name: "AdminSeesEveryCluster",
			user: "u-alice",
			rbac: selfreadtest.AdminGrants(alice),
			want: []string{"c-a", "c-b", "local"},
		},
		{
			name: "ClusterOwnerSeesOnlyTheirCluster",
			user: "u-alice",
			rbac: selfreadtest.ClusterOwnerGrants("c-a", alice),
			want: []string{"c-a"},
		},
		{
			name: "ClusterMemberSeesOnlyTheirCluster",
			user: "u-alice",
			rbac: selfreadtest.ClusterMemberGrants("c-b", alice),
			want: []string{"c-b"},
		},
		{
			name: "ProjectMemberSeesTheProjectCluster",
			user: "u-alice",
			rbac: selfreadtest.ProjectMemberGrants("c-a", "p-1", alice),
			want: []string{"c-a"},
		},
		{
			name:   "GroupBoundOwnerSeesTheCluster",
			user:   "u-alice",
			groups: []string{"okta_group://devs"},
			rbac:   selfreadtest.ClusterOwnerGrants("c-b", selfreadtest.GroupSubject("okta_group://devs")),
			want:   []string{"c-b"},
		},
		{
			name: "UserWithoutBindingsSeesNothing",
			user: "u-alice",
			want: []string{},
		},
		{
			name: "BindingsOfAnotherUserAreIgnored",
			user: "u-bob",
			rbac: selfreadtest.ClusterOwnerGrants("c-a", alice),
			want: []string{},
		},
		{
			name: "UnnamedGetShowsEveryCluster",
			user: "u-alice",
			rbac: selfreadtest.GrantCluster("clusters-get", alice, selfreadtest.Rule("management.cattle.io", "clusters", nil, "get")),
			want: []string{"c-a", "c-b", "local"},
		},
		{
			name: "NamedListShowsTheCluster",
			user: "u-alice",
			rbac: selfreadtest.GrantCluster("clusters-list", alice, selfreadtest.Rule("management.cattle.io", "clusters", []string{"local"}, "list")),
			want: []string{"local"},
		},
		{
			name: "OtherVerbsShowNothing",
			user: "u-alice",
			rbac: selfreadtest.GrantCluster("clusters-update", alice, selfreadtest.Rule("management.cattle.io", "clusters", nil, "update")),
			want: []string{},
		},
		{
			name: "NamespacedGrantOnClustersShowsNothing",
			user: "u-alice",
			rbac: selfreadtest.GrantNamespace("c-a", "clusters-in-namespace", alice, selfreadtest.Rule("management.cattle.io", "clusters", nil, "get", "list")),
			want: []string{},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			store := New(selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...), selfreadtest.NewAccessStore(t, test.rbac...), selfreadtest.Synced())

			got, err := store.List(selfreadtest.UserContext(selfreadtest.User(test.user, test.groups...), ""), nil)
			require.NoError(t, err)
			assert.Equal(t, test.want, clusterNames(t, got))
		})
	}
}

func TestClusterStoreGet(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	owner := selfreadtest.ClusterOwnerGrants("c-a", alice)

	t.Run("VisibleClusterIsReturned", func(t *testing.T) {
		t.Parallel()
		store := New(selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...), selfreadtest.NewAccessStore(t, owner...), selfreadtest.Synced())

		got, err := store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), ""), "c-a", &metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, "Cluster A", got.(*ext.SelfCluster).Spec.DisplayName)
	})

	t.Run("HiddenAndMissingClustersGetTheSameNotFound", func(t *testing.T) {
		t.Parallel()
		withHidden := New(selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...), selfreadtest.NewAccessStore(t, owner...), selfreadtest.Synced())
		withoutIt := New(selfreadtest.NewClusterCache(t, selfreadtest.Cluster("c-a", "Cluster A")), selfreadtest.NewAccessStore(t, owner...), selfreadtest.Synced())
		ctx := selfreadtest.UserContext(selfreadtest.User("u-alice"), "")

		_, hiddenErr := withHidden.Get(ctx, "c-b", &metav1.GetOptions{})
		_, missingErr := withoutIt.Get(ctx, "c-b", &metav1.GetOptions{})

		require.True(t, apierrors.IsNotFound(hiddenErr), "got %v", hiddenErr)
		assert.Equal(t, missingErr, hiddenErr)
		assert.Equal(t, `selfclusters.ext.cattle.io "c-b" not found`, hiddenErr.Error())
	})

	t.Run("MissingClusterOfAnAdminIsNotFound", func(t *testing.T) {
		t.Parallel()
		store := New(selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...), selfreadtest.NewAccessStore(t, selfreadtest.AdminGrants(alice)...), selfreadtest.Synced())

		_, err := store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), ""), "c-zzz", &metav1.GetOptions{})
		assert.True(t, apierrors.IsNotFound(err), "got %v", err)
	})
}

func TestClusterStoreGetResourceVersion(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	owner := selfreadtest.ClusterOwnerGrants("c-a", alice)
	store := New(selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...), selfreadtest.NewAccessStore(t, owner...), selfreadtest.Synced())
	ctx := selfreadtest.UserContext(selfreadtest.User("u-alice"), "")

	t.Run("OtherVersionIsTheSameBadRequestForVisibleHiddenAndMissingClusters", func(t *testing.T) {
		t.Parallel()
		want := apierrors.NewBadRequest(`get requests support only resourceVersion "" or "0", not "5"`)
		for _, name := range []string{"c-a", "c-b", "c-zzz"} {
			_, err := store.Get(ctx, name, &metav1.GetOptions{ResourceVersion: "5"})
			assert.Equal(t, want, err, name)
		}
	})

	t.Run("OtherVersionIsABadRequestBeforeTheCachesHaveSynced", func(t *testing.T) {
		t.Parallel()
		notSynced := []cache.InformerSynced{func() bool { return false }}
		store := New(selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...), selfreadtest.NewAccessStore(t, owner...), notSynced)

		_, err := store.Get(ctx, "c-a", &metav1.GetOptions{ResourceVersion: "5"})
		assert.Equal(t, int32(http.StatusBadRequest), selfreadtest.StatusCode(err))
	})
}

func TestClusterStoreListOptions(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	clusters := selfreadtest.Clusters()
	for _, cluster := range clusters {
		cluster.Labels = map[string]string{"env": "prod"}
	}

	tests := []struct {
		name     string
		options  *metainternalversion.ListOptions
		want     []string
		wantCode int32
	}{
		{
			name:    "LabelSelectorReturnsOnlyVisibleClusters",
			options: &metainternalversion.ListOptions{LabelSelector: labels.SelectorFromSet(labels.Set{"env": "prod"})},
			want:    []string{"c-a", "local"},
		},
		{
			name:    "FieldSelectorOnAHiddenClusterReturnsNothing",
			options: &metainternalversion.ListOptions{FieldSelector: fields.OneTermEqualSelector(selfread.FieldDisplayName, "Cluster B")},
			want:    []string{},
		},
		{
			name:    "FieldSelectorOnAVisibleClusterReturnsIt",
			options: &metainternalversion.ListOptions{FieldSelector: fields.OneTermEqualSelector(selfread.FieldDisplayName, "Cluster A")},
			want:    []string{"c-a"},
		},
		{
			name:    "NameFieldSelectorOnAHiddenClusterReturnsNothing",
			options: &metainternalversion.ListOptions{FieldSelector: fields.OneTermEqualSelector(selfread.FieldName, "c-b")},
			want:    []string{},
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
			rbac := selfreadtest.Join(selfreadtest.ClusterOwnerGrants("c-a", alice), selfreadtest.ClusterMemberGrants("local", alice))
			store := New(selfreadtest.NewClusterCache(t, clusters...), selfreadtest.NewAccessStore(t, rbac...), selfreadtest.Synced())

			got, err := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice"), ""), test.options)
			if test.wantCode != 0 {
				require.Error(t, err)
				assert.Equal(t, test.wantCode, selfreadtest.StatusCode(err))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.want, clusterNames(t, got))
			assert.Empty(t, got.(*ext.SelfClusterList).Continue)
			assert.Nil(t, got.(*ext.SelfClusterList).RemainingItemCount)
			assert.Empty(t, got.(*ext.SelfClusterList).ResourceVersion)
		})
	}
}

func TestClusterStoreReadiness(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	notSynced := []cache.InformerSynced{func() bool { return true }, func() bool { return false }}
	store := New(selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...), selfreadtest.NewAccessStore(t, selfreadtest.AdminGrants(alice)...), notSynced)
	ctx := selfreadtest.UserContext(selfreadtest.User("u-alice"), "")

	_, listErr := store.List(ctx, nil)
	_, getErr := store.Get(ctx, "c-a", &metav1.GetOptions{})
	_, missingErr := store.Get(ctx, "c-zzz", &metav1.GetOptions{})

	for _, err := range []error{listErr, getErr, missingErr} {
		assert.Equal(t, int32(http.StatusServiceUnavailable), selfreadtest.StatusCode(err))
		assert.Equal(t, int32(selfread.RetryAfterSeconds), selfreadtest.RetryAfter(err))
	}
	assert.Equal(t, getErr, missingErr)
}
