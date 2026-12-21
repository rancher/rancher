package authn

import (
	"net/http"
	"strings"
	"testing"

	"github.com/rancher/norman/types"
	"github.com/rancher/norman/types/values"
	apiv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/accessor"
	"github.com/rancher/rancher/pkg/auth/providers"
	"github.com/rancher/rancher/pkg/auth/providers/common"
	"github.com/rancher/rancher/pkg/auth/providers/local"
	client "github.com/rancher/rancher/pkg/client/generated/management/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// fakeLocalProvider embeds the AuthProvider interface and only implements the
// principal lookups the RTB store uses, mimicking the local provider.
type fakeLocalProvider struct {
	common.AuthProvider
	users map[string]apiv3.Principal
	calls []string
}

func (p *fakeLocalProvider) GetPrincipal(principalID string, _ accessor.TokenAccessor) (apiv3.Principal, error) {
	if !strings.HasPrefix(principalID, local.Name+"://") {
		return apiv3.Principal{}, apierrors.NewNotFound(schema.GroupResource{Group: "management.cattle.io", Resource: "users"}, strings.TrimPrefix(principalID, "github_user://"))
	}
	user, ok := p.users[principalID]
	if !ok {
		return apiv3.Principal{}, apierrors.NewNotFound(schema.GroupResource{Group: "management.cattle.io", Resource: "users"}, principalID)
	}
	return user, nil
}

func (p *fakeLocalProvider) GetKnownPrincipal(principalID string, _ accessor.TokenAccessor) (apiv3.Principal, error) {
	p.calls = append(p.calls, principalID)
	user, ok := p.users[principalID]
	if !ok {
		return apiv3.Principal{}, apierrors.NewNotFound(schema.GroupResource{Group: "management.cattle.io", Resource: "users"}, principalID)
	}
	return user, nil
}

type fakeAuthTokenGetter struct {
	token accessor.TokenAccessor
}

func (g fakeAuthTokenGetter) TokenFromRequest(*http.Request) (accessor.TokenAccessor, error) {
	return g.token, nil
}

type recordingStore struct {
	types.Store
	created map[string]interface{}
}

func (s *recordingStore) Create(_ *types.APIContext, _ *types.Schema, data map[string]interface{}) (map[string]interface{}, error) {
	s.created = data
	return data, nil
}

// TestStoreCreateResolvesExternalUserPrincipalWithLocalToken reproduces
// rancher/rancher#59424: creating a role template binding with an external
// user principal using a local token must resolve the principal through the
// user Rancher already knows instead of looking up a user named after the
// external id.
func TestStoreCreateResolvesExternalUserPrincipalWithLocalToken(t *testing.T) {
	principalID := "github_user://42"
	known := apiv3.Principal{
		ObjectMeta:  metav1.ObjectMeta{Name: principalID},
		DisplayName: "Octocat",
	}
	lp := &fakeLocalProvider{users: map[string]apiv3.Principal{principalID: known}}
	providers.SetProviders(map[string]common.AuthProvider{local.Name: lp})
	t.Cleanup(func() { providers.SetProviders(nil) })

	underlying := &recordingStore{}
	store := &Store{
		Store: underlying,
		authToken: fakeAuthTokenGetter{token: &apiv3.Token{
			UserPrincipal: apiv3.Principal{ObjectMeta: metav1.ObjectMeta{Name: "local://u-admin"}},
		}},
	}
	data := map[string]interface{}{
		client.ClusterRoleTemplateBindingFieldUserPrincipalID: principalID,
	}

	created, err := store.Create(&types.APIContext{}, &types.Schema{}, data)
	require.NoError(t, err)
	assert.Equal(t, data, underlying.created, "the binding must reach the underlying store")

	displayName, ok := values.GetValue(created, "annotations", "auth.cattle.io/principal-display-name")
	require.True(t, ok, "the principal display name annotation is missing")
	assert.Equal(t, "Octocat", displayName)
	assert.Equal(t, []string{principalID}, lp.calls)
}

// TestStoreCreateKeepsLocalAndGroupPrincipalsWorking covers the sibling paths
// the store already handled: a local user principal is passed through without
// a lookup, and a group principal never triggers a principal lookup.
func TestStoreCreateKeepsLocalAndGroupPrincipalsWorking(t *testing.T) {
	localPrincipalID := "local://u-octocat"
	known := apiv3.Principal{
		ObjectMeta:  metav1.ObjectMeta{Name: localPrincipalID},
		DisplayName: "Octocat",
	}
	lp := &fakeLocalProvider{users: map[string]apiv3.Principal{localPrincipalID: known}}
	providers.SetProviders(map[string]common.AuthProvider{local.Name: lp})
	t.Cleanup(func() { providers.SetProviders(nil) })

	newStore := func() (*Store, *recordingStore) {
		underlying := &recordingStore{}
		return &Store{
			Store: underlying,
			authToken: fakeAuthTokenGetter{token: &apiv3.Token{
				UserPrincipal: apiv3.Principal{ObjectMeta: metav1.ObjectMeta{Name: "local://u-admin"}},
			}},
		}, underlying
	}

	t.Run("local user principal", func(t *testing.T) {
		store, underlying := newStore()
		data := map[string]interface{}{
			client.ClusterRoleTemplateBindingFieldUserPrincipalID: localPrincipalID,
		}

		created, err := store.Create(&types.APIContext{}, &types.Schema{}, data)
		require.NoError(t, err)
		assert.Equal(t, data, underlying.created)
		assert.Equal(t, data, created)
		assert.Empty(t, lp.calls, "a local principal must not be looked up by the store")
	})

	t.Run("group principal", func(t *testing.T) {
		store, underlying := newStore()
		data := map[string]interface{}{
			client.ClusterRoleTemplateBindingFieldGroupPrincipalID: "github_team://42",
		}

		created, err := store.Create(&types.APIContext{}, &types.Schema{}, data)
		require.NoError(t, err)
		assert.Equal(t, data, underlying.created)
		assert.Equal(t, data, created)
		assert.Empty(t, lp.calls, "a group principal must not be looked up")
	})
}
