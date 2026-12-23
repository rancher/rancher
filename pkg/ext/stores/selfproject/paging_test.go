package selfproject

import (
	"net/http"
	"testing"

	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread/selfreadtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/cache"
)

// pagingStore returns a store with the projects p-1 to p-4 of c-a and p-1 and p-5 of c-b, of which
// u-alice can see c-a/p-1, c-a/p-3, c-a/p-4 and c-b/p-1, and the indexer of its project cache.
func pagingStore(t *testing.T) (*Store, cache.Indexer) {
	t.Helper()
	alice := selfreadtest.UserSubject("u-alice")
	var projects []*apimgmtv3.Project
	for _, id := range [][2]string{{"c-a", "p-1"}, {"c-a", "p-2"}, {"c-a", "p-3"}, {"c-a", "p-4"}, {"c-b", "p-1"}, {"c-b", "p-5"}} {
		projects = append(projects, selfreadtest.Project(id[0], id[1], id[1]))
	}
	var rbac []runtime.Object
	for _, id := range [][2]string{{"c-a", "p-1"}, {"c-a", "p-3"}, {"c-a", "p-4"}, {"c-b", "p-1"}} {
		rbac = append(rbac, selfreadtest.ProjectMemberGrants(id[0], id[1], alice)...)
	}
	projectCache, indexer := selfreadtest.NewProjectCacheAndIndexer(t, projects...)
	return New(projectCache, selfreadtest.NewAccessStore(t, rbac...), selfreadtest.Synced()), indexer
}

func TestProjectStoreListPaging(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.User("u-alice")
	everyCluster := selfreadtest.UserContext(alice, "")
	clusterA := selfreadtest.UserContext(alice, "c-a")
	visible := []string{"c-a/p-1", "c-a/p-3", "c-a/p-4", "c-b/p-1"}

	t.Run("PagesReturnEveryVisibleProjectOnceInOrder", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		assert.Equal(t, [][]string{{"c-a/p-1", "c-a/p-3"}, {"c-a/p-4", "c-b/p-1"}},
			selfreadtest.ListPages(everyCluster, t, store, 2))
		assert.Equal(t, [][]string{{"c-a/p-1", "c-a/p-3"}, {"c-a/p-4"}},
			selfreadtest.ListPages(clusterA, t, store, 2))
	})

	t.Run("HiddenProjectsDontCountTowardTheLimit", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		assert.Equal(t, [][]string{{"c-a/p-1"}, {"c-a/p-3"}, {"c-a/p-4"}, {"c-b/p-1"}},
			selfreadtest.ListPages(everyCluster, t, store, 1))
	})

	t.Run("NoLimitAndLimitZeroReturnEveryVisibleProject", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		for _, options := range []*metainternalversion.ListOptions{nil, {}, {Limit: 0}} {
			list, err := store.List(everyCluster, options)
			require.NoError(t, err)
			assert.Equal(t, visible, selfreadtest.Keys(t, list), "options %v", options)
			assert.Empty(t, selfreadtest.Continue(t, list), "options %v", options)
		}
	})

	t.Run("ValidTokenOfAnotherClusterContinuesAcrossClusters", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		list, err := store.List(everyCluster, &metainternalversion.ListOptions{Limit: 2,
			Continue: selfreadtest.ContinueToken(`{"v":1,"namespace":"c-a","name":"p-3"}`)})
		require.NoError(t, err)
		assert.Equal(t, []string{"c-a/p-4", "c-b/p-1"}, selfreadtest.Keys(t, list))
		assert.Empty(t, selfreadtest.Continue(t, list))
	})

	t.Run("ContinueWithoutALimitReturnsEveryVisibleProjectAfterTheToken", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		list, err := store.List(everyCluster, &metainternalversion.ListOptions{
			Continue: selfreadtest.ContinueToken(`{"v":1,"namespace":"c-a","name":"p-1"}`)})
		require.NoError(t, err)
		assert.Equal(t, []string{"c-a/p-3", "c-a/p-4", "c-b/p-1"}, selfreadtest.Keys(t, list))
		assert.Empty(t, selfreadtest.Continue(t, list))
	})

	t.Run("TokenPastTheLastProjectReturnsAnEmptyList", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		list, err := store.List(clusterA, &metainternalversion.ListOptions{Limit: 2,
			Continue: selfreadtest.ContinueToken(`{"v":1,"namespace":"c-a","name":"p-9"}`)})
		require.NoError(t, err)
		assert.Equal(t, []string{}, selfreadtest.Keys(t, list))
		assert.Empty(t, selfreadtest.Continue(t, list))
	})

	t.Run("InvalidTokensAreBadRequests", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		for _, test := range []struct {
			name  string
			token string
			all   bool
		}{
			{name: "NotBase64", token: "%%%"},
			{name: "NamespaceOfAnotherCluster", token: selfreadtest.ContinueToken(`{"v":1,"namespace":"c-b","name":"p-1"}`)},
			{name: "NoNamespace", token: selfreadtest.ContinueToken(`{"v":1,"name":"p-1"}`)},
			{name: "NoNamespaceInEveryCluster", token: selfreadtest.ContinueToken(`{"v":1,"name":"p-1"}`), all: true},
			{name: "InvalidNamespaceInEveryCluster", token: selfreadtest.ContinueToken(`{"v":1,"namespace":"C_A","name":"p-1"}`), all: true},
		} {
			ctx := clusterA
			if test.all {
				ctx = everyCluster
			}
			_, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2, Continue: test.token})
			assert.Equal(t, int32(http.StatusBadRequest), selfreadtest.StatusCode(err), "%s: %v", test.name, err)
		}
	})

	t.Run("ForgedTokenForAHiddenProjectGivesTheSamePageAsAMissingKey", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		// c-a/p-2 is hidden; c-a/p-2x doesn't exist. Both sort between c-a/p-1 and c-a/p-3.
		hidden, err := store.List(clusterA, &metainternalversion.ListOptions{Limit: 2,
			Continue: selfreadtest.ContinueToken(`{"v":1,"namespace":"c-a","name":"p-2"}`)})
		require.NoError(t, err)
		missing, err := store.List(clusterA, &metainternalversion.ListOptions{Limit: 2,
			Continue: selfreadtest.ContinueToken(`{"v":1,"namespace":"c-a","name":"p-2x"}`)})
		require.NoError(t, err)
		assert.Equal(t, []string{"c-a/p-3", "c-a/p-4"}, selfreadtest.Keys(t, hidden))
		assert.Equal(t, missing, hidden)
	})

	t.Run("DeletedProjectDropsOutAndNoProjectAppearsTwice", func(t *testing.T) {
		t.Parallel()
		store, indexer := pagingStore(t)

		first, err := store.List(everyCluster, &metainternalversion.ListOptions{Limit: 2})
		require.NoError(t, err)
		require.Equal(t, []string{"c-a/p-1", "c-a/p-3"}, selfreadtest.Keys(t, first))
		for _, key := range []string{"c-a/p-3", "c-a/p-4"} {
			obj, exists, err := indexer.GetByKey(key)
			require.NoError(t, err)
			require.True(t, exists)
			require.NoError(t, indexer.Delete(obj))
		}

		second, err := store.List(everyCluster, &metainternalversion.ListOptions{Limit: 2, Continue: selfreadtest.Continue(t, first)})
		require.NoError(t, err)
		assert.Equal(t, []string{"c-b/p-1"}, selfreadtest.Keys(t, second))
		assert.Empty(t, selfreadtest.Continue(t, second))
	})
}
