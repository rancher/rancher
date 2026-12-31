package selfcluster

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

// pagingStore returns a store with the clusters c-1 to c-6 and local, of which u-alice can see c-1,
// c-3, c-4, c-6 and local, and the indexer of its cluster cache.
func pagingStore(t *testing.T) (*Store, cache.Indexer) {
	t.Helper()
	alice := selfreadtest.UserSubject("u-alice")
	var clusters []*apimgmtv3.Cluster
	for _, name := range []string{"c-1", "c-2", "c-3", "c-4", "c-5", "c-6", "local"} {
		clusters = append(clusters, selfreadtest.Cluster(name, name))
	}
	var rbac []runtime.Object
	for _, name := range []string{"c-1", "c-3", "c-4", "c-6", "local"} {
		rbac = append(rbac, selfreadtest.ClusterMemberGrants(name, alice)...)
	}
	clusterCache, indexer := selfreadtest.NewClusterCacheAndIndexer(t, clusters...)
	return New(clusterCache, selfreadtest.NewAccessStore(t, rbac...), selfreadtest.Synced()), indexer
}

func TestClusterStoreListPaging(t *testing.T) {
	t.Parallel()
	ctx := selfreadtest.UserContext(selfreadtest.User("u-alice"), "")
	visible := []string{"c-1", "c-3", "c-4", "c-6", "local"}

	t.Run("PagesReturnEveryVisibleClusterOnceInOrder", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		pages := selfreadtest.ListPages(ctx, t, store, 2)
		assert.Equal(t, [][]string{{"c-1", "c-3"}, {"c-4", "c-6"}, {"local"}}, pages)
	})

	t.Run("HiddenClustersDontCountTowardTheLimit", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		pages := selfreadtest.ListPages(ctx, t, store, 1)
		assert.Equal(t, [][]string{{"c-1"}, {"c-3"}, {"c-4"}, {"c-6"}, {"local"}}, pages)
	})

	t.Run("LastFullPageHasNoContinue", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		pages := selfreadtest.ListPages(ctx, t, store, 5)
		assert.Equal(t, [][]string{visible}, pages)
	})

	t.Run("NoLimitAndLimitZeroReturnEveryVisibleCluster", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		for _, options := range []*metainternalversion.ListOptions{nil, {}, {Limit: 0}} {
			list, err := store.List(ctx, options)
			require.NoError(t, err)
			assert.Equal(t, visible, selfreadtest.Keys(t, list), "options %v", options)
			assert.Empty(t, selfreadtest.Continue(t, list), "options %v", options)
		}
	})

	t.Run("ValidTokenStartsAfterItsKey", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		list, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2, Continue: selfreadtest.ContinueToken(`{"v":1,"name":"c-1"}`)})
		require.NoError(t, err)
		assert.Equal(t, []string{"c-3", "c-4"}, selfreadtest.Keys(t, list))
		assert.NotEmpty(t, selfreadtest.Continue(t, list))
	})

	t.Run("ContinueWithoutALimitReturnsEveryVisibleClusterAfterTheToken", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		list, err := store.List(ctx, &metainternalversion.ListOptions{Continue: selfreadtest.ContinueToken(`{"v":1,"name":"c-3"}`)})
		require.NoError(t, err)
		assert.Equal(t, []string{"c-4", "c-6", "local"}, selfreadtest.Keys(t, list))
		assert.Empty(t, selfreadtest.Continue(t, list))
	})

	t.Run("TokenPastTheLastClusterReturnsAnEmptyList", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		list, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2, Continue: selfreadtest.ContinueToken(`{"v":1,"name":"zzz"}`)})
		require.NoError(t, err)
		assert.Equal(t, []string{}, selfreadtest.Keys(t, list))
		assert.Empty(t, selfreadtest.Continue(t, list))
	})

	t.Run("InvalidTokensAreBadRequests", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		for name, token := range map[string]string{
			"NotBase64":         "%%%",
			"NamespaceInTheKey": selfreadtest.ContinueToken(`{"v":1,"namespace":"c-a","name":"c-1"}`),
		} {
			_, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2, Continue: token})
			assert.Equal(t, int32(http.StatusBadRequest), selfreadtest.StatusCode(err), "%s: %v", name, err)
		}
	})

	t.Run("ForgedTokenForAHiddenClusterGivesTheSamePageAsAMissingKey", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		// c-2 is hidden; c-2x doesn't exist. Both sort between c-1 and c-3.
		hidden, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2, Continue: selfreadtest.ContinueToken(`{"v":1,"name":"c-2"}`)})
		require.NoError(t, err)
		missing, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2, Continue: selfreadtest.ContinueToken(`{"v":1,"name":"c-2x"}`)})
		require.NoError(t, err)
		assert.Equal(t, []string{"c-3", "c-4"}, selfreadtest.Keys(t, hidden))
		assert.Equal(t, missing, hidden)
	})

	t.Run("DeletedClusterDropsOutAndNoClusterAppearsTwice", func(t *testing.T) {
		t.Parallel()
		store, indexer := pagingStore(t)

		first, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2})
		require.NoError(t, err)
		require.Equal(t, []string{"c-1", "c-3"}, selfreadtest.Keys(t, first))
		// c-3 was returned on the first page, c-4 would have been on the second.
		for _, name := range []string{"c-3", "c-4"} {
			obj, exists, err := indexer.GetByKey(name)
			require.NoError(t, err)
			require.True(t, exists)
			require.NoError(t, indexer.Delete(obj))
		}

		second, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2, Continue: selfreadtest.Continue(t, first)})
		require.NoError(t, err)
		assert.Equal(t, []string{"c-6", "local"}, selfreadtest.Keys(t, second))
		assert.Empty(t, selfreadtest.Continue(t, second))
	})

	t.Run("ContinueWithResourceVersionZeroIsServed", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		list, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2, ResourceVersion: "0", Continue: selfreadtest.ContinueToken(`{"v":1,"name":"c-1"}`)})
		require.NoError(t, err)
		assert.Equal(t, []string{"c-3", "c-4"}, selfreadtest.Keys(t, list))
	})

	t.Run("ContinueWithAnotherResourceVersionIsABadRequest", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		_, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2, ResourceVersion: "5", Continue: selfreadtest.ContinueToken(`{"v":1,"name":"c-1"}`)})
		assert.Equal(t, int32(http.StatusBadRequest), selfreadtest.StatusCode(err))
	})
}
