package selfread

import (
	"encoding/base64"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
)

type item struct{ namespace, name string }

func itemKey(i item) Key { return Key{Namespace: i.namespace, Name: i.name} }

func TestPageSortsByNamespaceThenName(t *testing.T) {
	t.Parallel()
	items := []item{{"c-b", "p-1"}, {"c-a", "p-2"}, {"", "z"}, {"c-a", "p-1"}}

	page, token, err := Page(items, itemKey, ListOptions{})
	require.NoError(t, err)
	assert.Equal(t, []item{{"", "z"}, {"c-a", "p-1"}, {"c-a", "p-2"}, {"c-b", "p-1"}}, page)
	assert.Empty(t, token)
}

func TestPageTokenRoundTrip(t *testing.T) {
	t.Parallel()
	items := []item{{"c-a", "p-1"}, {"c-a", "p-2"}, {"c-b", "p-1"}}

	page, token, err := Page(items, itemKey, ListOptions{Limit: 2})
	require.NoError(t, err)
	assert.Equal(t, []item{{"c-a", "p-1"}, {"c-a", "p-2"}}, page)

	raw, err := base64.RawURLEncoding.DecodeString(token)
	require.NoError(t, err, "the token is base64url without padding")
	assert.JSONEq(t, `{"v":1,"namespace":"c-a","name":"p-2"}`, string(raw))

	opts, err := ParseListOptions(&metainternalversion.ListOptions{Limit: 2, Continue: token}, true, "")
	require.NoError(t, err)
	assert.Equal(t, &Key{Namespace: "c-a", Name: "p-2"}, opts.After)
	page, token, err = Page(items, itemKey, opts)
	require.NoError(t, err)
	assert.Equal(t, []item{{"c-b", "p-1"}}, page)
	assert.Empty(t, token)
}

func TestPageSetsNoTokenWhenNoItemFollows(t *testing.T) {
	t.Parallel()
	items := []item{{"", "a"}, {"", "b"}}

	for _, limit := range []int64{2, 3} {
		page, token, err := Page(items, itemKey, ListOptions{Limit: limit})
		require.NoError(t, err)
		assert.Len(t, page, 2)
		assert.Empty(t, token, "limit %d", limit)
	}
}

func TestParseListOptionsContinueKeys(t *testing.T) {
	t.Parallel()
	token := func(raw string) string { return base64.RawURLEncoding.EncodeToString([]byte(raw)) }

	tests := []struct {
		name       string
		token      string
		namespaced bool
		namespace  string
		want       *Key
	}{
		{name: "ClusterScopedName", token: token(`{"v":1,"name":"c-1"}`), want: &Key{Name: "c-1"}},
		{name: "ClusterScopedWithANamespace", token: token(`{"v":1,"namespace":"c-a","name":"c-1"}`)},
		{name: "NamespacedInEveryNamespace", token: token(`{"v":1,"namespace":"c-a","name":"p-1"}`), namespaced: true,
			want: &Key{Namespace: "c-a", Name: "p-1"}},
		{name: "NamespacedInTheRequestNamespace", token: token(`{"v":1,"namespace":"c-a","name":"p-1"}`), namespaced: true,
			namespace: "c-a", want: &Key{Namespace: "c-a", Name: "p-1"}},
		{name: "NamespacedInAnotherNamespace", token: token(`{"v":1,"namespace":"c-b","name":"p-1"}`), namespaced: true, namespace: "c-a"},
		{name: "NamespacedWithoutANamespace", token: token(`{"v":1,"name":"p-1"}`), namespaced: true},
		{name: "NamespacedWithAnInvalidNamespace", token: token(`{"v":1,"namespace":"C_A","name":"p-1"}`), namespaced: true},
		{name: "InvalidName", token: token(`{"v":1,"name":"-c"}`)},
		{name: "EmptyName", token: token(`{"v":1,"name":""}`)},
		{name: "UnknownVersion", token: token(`{"v":0,"name":"c-1"}`)},
		{name: "NotJSON", token: token(`{"v":1,`)},
		{name: "NotBase64URL", token: "+/=="},
		{name: "PaddedBase64URL", token: token(`{"v":1,"name":"c-1"}`) + "="},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			opts, err := ParseListOptions(&metainternalversion.ListOptions{Continue: test.token}, test.namespaced, test.namespace)
			if test.want == nil {
				require.Error(t, err)
				var status apierrors.APIStatus
				require.ErrorAs(t, err, &status)
				assert.Equal(t, int32(http.StatusBadRequest), status.Status().Code)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.want, opts.After)
		})
	}
}
