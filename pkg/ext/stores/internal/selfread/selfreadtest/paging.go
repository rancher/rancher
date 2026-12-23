package selfreadtest

import (
	"context"
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/registry/rest"
)

// maxPages bounds ListPages, so a store that never ends a list fails the test instead of looping.
const maxPages = 100

// ContinueToken returns a continue token holding raw, encoded as the stores encode their tokens:
// base64url without padding. Tests use it to build valid, forged and malformed tokens.
func ContinueToken(raw string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// Keys returns the key of each item in list: namespace/name, or name for an item with no namespace.
func Keys(t *testing.T, list runtime.Object) []string {
	t.Helper()
	items, err := meta.ExtractList(list)
	require.NoError(t, err)
	keys := []string{}
	for _, item := range items {
		accessor, err := meta.Accessor(item)
		require.NoError(t, err)
		key := accessor.GetName()
		if accessor.GetNamespace() != "" {
			key = accessor.GetNamespace() + "/" + key
		}
		keys = append(keys, key)
	}
	return keys
}

// Continue returns the continue token of list.
func Continue(t *testing.T, list runtime.Object) string {
	t.Helper()
	accessor, err := meta.ListAccessor(list)
	require.NoError(t, err)
	return accessor.GetContinue()
}

// ListPages lists from store as the caller in ctx with limit, following each continue token until a
// page has none, and returns the keys of the items of each page. It fails the test when a page holds
// more than limit items.
func ListPages(ctx context.Context, t *testing.T, store rest.Lister, limit int64) [][]string {
	t.Helper()
	var pages [][]string
	token := ""
	for range maxPages {
		list, err := store.List(ctx, &metainternalversion.ListOptions{Limit: limit, Continue: token})
		require.NoError(t, err)
		keys := Keys(t, list)
		require.LessOrEqual(t, int64(len(keys)), limit, "page %d", len(pages)+1)
		pages = append(pages, keys)
		if token = Continue(t, list); token == "" {
			return pages
		}
	}
	t.Fatalf("the list didn't end after %d pages", maxPages)
	return nil
}
