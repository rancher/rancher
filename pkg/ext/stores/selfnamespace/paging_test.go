package selfnamespace

import (
	"net/http"
	"testing"

	"github.com/rancher/rancher/pkg/clustermanager"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread/selfreadtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/tools/cache"
)

// pagingStore returns a store whose cluster c-a has the namespaces a to f, of which u-alice can list
// a, c, d and f, and the indexer of the cluster's namespace cache. The project label of a, c and f
// comes only from the project annotation.
func pagingStore(t *testing.T) (*Store, cache.Indexer) {
	t.Helper()
	alice := selfreadtest.UserSubject("u-alice")
	namespaces := []*corev1.Namespace{
		selfreadtest.Namespace("a", "c-a:p-1", nil),
		selfreadtest.Namespace("b", "c-a:p-1", nil),
		selfreadtest.Namespace("c", "c-a:p-1", nil),
		selfreadtest.Namespace("d", "c-a:p-2", nil),
		selfreadtest.Namespace("e", "c-a:p-1", nil),
		selfreadtest.Namespace("f", "c-a:p-1", nil),
	}
	namespaceCache, indexer := selfreadtest.NewNamespaceCacheAndIndexer(t, namespaces...)
	caches := &clustermanager.Downstream{
		Namespaces: namespaceCache,
		AccessSetLookup: selfreadtest.NewAccessStore(t, selfreadtest.GrantCluster("namespaces-list", alice,
			selfreadtest.Rule("", "namespaces", []string{"a", "c", "d", "f"}, "list"))...),
	}
	manager := &selfreadtest.FakeManager{Downstreams: map[string]*clustermanager.Downstream{"c-a": caches}}
	store := New(selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...),
		selfreadtest.NewAccessStore(t, selfreadtest.ClusterOwnerGrants("c-a", alice)...),
		func() DownstreamGetter { return manager }, selfreadtest.Synced())
	return store, indexer
}

func TestNamespaceStoreListPaging(t *testing.T) {
	t.Parallel()
	ctx := selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a")
	visible := []string{"c-a/a", "c-a/c", "c-a/d", "c-a/f"}

	t.Run("PagesReturnEveryVisibleNamespaceOnceInOrder", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		assert.Equal(t, [][]string{{"c-a/a", "c-a/c", "c-a/d"}, {"c-a/f"}}, selfreadtest.ListPages(ctx, t, store, 3))
		assert.Equal(t, [][]string{{"c-a/a", "c-a/c"}, {"c-a/d", "c-a/f"}}, selfreadtest.ListPages(ctx, t, store, 2))
	})

	t.Run("HiddenNamespacesDontCountTowardTheLimit", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		assert.Equal(t, [][]string{{"c-a/a"}, {"c-a/c"}, {"c-a/d"}, {"c-a/f"}}, selfreadtest.ListPages(ctx, t, store, 1))
	})

	t.Run("ProjectLabelSelectorMatchesTheLabelBuiltFromTheAnnotationOnEveryPage", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)
		selector := labels.SelectorFromSet(labels.Set{projectIDKey: "p-1"})

		var pages [][]string
		token := ""
		for {
			list, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 1, Continue: token, LabelSelector: selector})
			require.NoError(t, err)
			pages = append(pages, selfreadtest.Keys(t, list))
			if token = selfreadtest.Continue(t, list); token == "" {
				break
			}
		}
		assert.Equal(t, [][]string{{"c-a/a"}, {"c-a/c"}, {"c-a/f"}}, pages)
	})

	t.Run("NoLimitAndLimitZeroReturnEveryVisibleNamespace", func(t *testing.T) {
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

		list, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 1,
			Continue: selfreadtest.ContinueToken(`{"v":1,"namespace":"c-a","name":"a"}`)})
		require.NoError(t, err)
		assert.Equal(t, []string{"c-a/c"}, selfreadtest.Keys(t, list))
		assert.NotEmpty(t, selfreadtest.Continue(t, list))
	})

	t.Run("ContinueWithoutALimitReturnsEveryVisibleNamespaceAfterTheToken", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		list, err := store.List(ctx, &metainternalversion.ListOptions{
			Continue: selfreadtest.ContinueToken(`{"v":1,"namespace":"c-a","name":"c"}`)})
		require.NoError(t, err)
		assert.Equal(t, []string{"c-a/d", "c-a/f"}, selfreadtest.Keys(t, list))
		assert.Empty(t, selfreadtest.Continue(t, list))
	})

	t.Run("TokenPastTheLastNamespaceReturnsAnEmptyList", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		list, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2,
			Continue: selfreadtest.ContinueToken(`{"v":1,"namespace":"c-a","name":"z"}`)})
		require.NoError(t, err)
		assert.Equal(t, []string{}, selfreadtest.Keys(t, list))
		assert.Empty(t, selfreadtest.Continue(t, list))
	})

	t.Run("InvalidTokensAreBadRequests", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		for name, token := range map[string]string{
			"NotBase64":                 "%%%",
			"NamespaceOfAnotherCluster": selfreadtest.ContinueToken(`{"v":1,"namespace":"c-b","name":"a"}`),
			"NoNamespace":               selfreadtest.ContinueToken(`{"v":1,"name":"a"}`),
		} {
			_, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2, Continue: token})
			assert.Equal(t, int32(http.StatusBadRequest), selfreadtest.StatusCode(err), "%s: %v", name, err)
		}
	})

	t.Run("ForgedTokenForAHiddenNamespaceGivesTheSamePageAsAMissingKey", func(t *testing.T) {
		t.Parallel()
		store, _ := pagingStore(t)

		// b is hidden; bb doesn't exist. Both sort between a and c.
		hidden, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2,
			Continue: selfreadtest.ContinueToken(`{"v":1,"namespace":"c-a","name":"b"}`)})
		require.NoError(t, err)
		missing, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2,
			Continue: selfreadtest.ContinueToken(`{"v":1,"namespace":"c-a","name":"bb"}`)})
		require.NoError(t, err)
		assert.Equal(t, []string{"c-a/c", "c-a/d"}, selfreadtest.Keys(t, hidden))
		assert.Equal(t, missing, hidden)
	})

	t.Run("DeletedNamespaceDropsOutAndNoNamespaceAppearsTwice", func(t *testing.T) {
		t.Parallel()
		store, indexer := pagingStore(t)

		first, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2})
		require.NoError(t, err)
		require.Equal(t, []string{"c-a/a", "c-a/c"}, selfreadtest.Keys(t, first))
		for _, name := range []string{"c", "d"} {
			obj, exists, err := indexer.GetByKey(name)
			require.NoError(t, err)
			require.True(t, exists)
			require.NoError(t, indexer.Delete(obj))
		}

		second, err := store.List(ctx, &metainternalversion.ListOptions{Limit: 2, Continue: selfreadtest.Continue(t, first)})
		require.NoError(t, err)
		assert.Equal(t, []string{"c-a/f"}, selfreadtest.Keys(t, second))
		assert.Empty(t, selfreadtest.Continue(t, second))
	})
}
