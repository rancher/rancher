package local

import (
	"errors"
	"sort"
	"testing"

	"github.com/rancher/norman/httperror"
	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/providers/authconfigtest"
	client "github.com/rancher/rancher/pkg/client/generated/management/v3"
	"github.com/rancher/rancher/pkg/features"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/tools/cache"
)

func TestProviderSearchPrincipal(t *testing.T) {
	testUsers := []*v3.User{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "u-12345",
			},
			Username:    "test",
			DisplayName: "Test User",
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "u-23456",
			},
			Username:    "other",
			DisplayName: "Other User",
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "u-34567",
			},
			Username:    "otter",
			DisplayName: "Significant Otter",
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "u-45678",
			},
			Username:    "johns",
			DisplayName: "John Smith",
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "u-56789",
			},
			Username:    "edubois",
			DisplayName: "Émile Dubois",
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "u-67890",
			},
			Username:    "jalicia",
			DisplayName: "Alicia Johns",
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "u-7890a",
			},
			Username:    "jalice",
			DisplayName: "Alice Johnson",
		},
		{
			// SCIM-provisioned external user: no Username, only an external
			// provider principal ID. Must not surface as a local principal.
			ObjectMeta: metav1.ObjectMeta{
				Name: "u-scim1",
			},
			DisplayName:  "testuser2@example.com",
			PrincipalIDs: []string{"okta_user://abc-uuid-1"},
		},
		{
			// SCIM-provisioned external user after the user lifecycle controller
			// appended a self-referential local:// principal. The user also
			// carries an external provider principal, so it must still not
			// surface as a local principal. Issue rancher/rancher#54022.
			ObjectMeta: metav1.ObjectMeta{
				Name: "u-scim2",
			},
			DisplayName:  "testuser3@example.com",
			PrincipalIDs: []string{"okta_user://abc-uuid-2", "local://u-scim2"},
		},
		{
			// Local user with only a self-referential local:// principal and no
			// username still counts as local.
			ObjectMeta: metav1.ObjectMeta{
				Name: "u-local1",
			},
			DisplayName:  "Local Only",
			PrincipalIDs: []string{"local://u-local1"},
		},
	}

	provider := Provider{
		userLister:  fakeUserLister{users: testUsers},
		userIndexer: newTestUserIndexer(testUsers...),
	}

	principalSearchTests := []struct {
		searchKey string
		want      []string
	}{
		{
			searchKey: "tes",
			want:      []string{"local://u-12345"},
		},
		{
			searchKey: "Tes",
			want:      []string{"local://u-12345"},
		},
		{
			searchKey: "Test U",
			want:      []string{"local://u-12345"},
		},
		{
			searchKey: "test U",
			want:      []string{"local://u-12345"},
		},
		{
			searchKey: "test u",
			want:      []string{"local://u-12345"},
		},
		{
			searchKey: "oth",
			want:      []string{"local://u-23456"},
		},
		{
			searchKey: "ot",
			want:      []string{"local://u-23456", "local://u-34567"},
		},
		{
			searchKey: "Smith",
			want:      []string{"local://u-45678"},
		},
		{
			searchKey: "smith",
			want:      []string{"local://u-45678"},
		},
		{
			searchKey: "John",
			want:      []string{"local://u-45678"},
		},
		{
			searchKey: "john",
			want:      []string{"local://u-45678"},
		},
		{
			searchKey: "émile",
			want:      []string{"local://u-56789"},
		},
		{
			searchKey: "Emile",
			want:      []string{"local://u-56789"},
		},
		{
			searchKey: "emile",
			want:      []string{"local://u-56789"},
		},
		{
			searchKey: "Émile Dubois",
			want:      []string{"local://u-56789"},
		},
		{
			searchKey: "émile dubois",
			want:      []string{"local://u-56789"},
		},

		{
			searchKey: "test user",
			want:      []string{"local://u-12345"},
		},
		{
			searchKey: "testuser",
			want:      []string{"local://u-12345"},
		},
		{
			searchKey: "Emile Dubois",
			want:      []string{"local://u-56789"},
		},
		{
			// SCIM-provisioned user must not appear in local search results
			// even though they exist as a v3.User. Issue rancher/rancher#54022.
			searchKey: "testuser2",
			want:      nil,
		},
		{
			searchKey: "testuser2@example.com",
			want:      nil,
		},
		{
			// SCIM user carrying both an external and a self-referential
			// local:// principal must not surface as local.
			// Issue rancher/rancher#54022.
			searchKey: "testuser3",
			want:      nil,
		},
		{
			searchKey: "testuser3@example.com",
			want:      nil,
		},
		{
			// Local-only user (single local:// principal, no username) still
			// surfaces as a local principal.
			searchKey: "Local Only",
			want:      []string{"local://u-local1"},
		},
	}

	for _, tt := range principalSearchTests {
		t.Run("searchKey "+tt.searchKey, func(t *testing.T) {
			principals, err := provider.SearchPrincipals(tt.searchKey, "user", &v3.Token{})
			require.NoError(t, err)

			var names []string
			for _, p := range principals {
				names = append(names, p.Name)
			}

			sort.Strings(names)
			sort.Strings(tt.want)

			require.Equal(t, tt.want, names)
		})

		// and the same behaviour for ext tokens
		t.Run("searchKey "+tt.searchKey+", ext ", func(t *testing.T) {
			principals, err := provider.SearchPrincipals(tt.searchKey, "user", &ext.Token{})
			require.NoError(t, err)

			var names []string
			for _, p := range principals {
				names = append(names, p.Name)
			}

			sort.Strings(names)
			sort.Strings(tt.want)

			require.Equal(t, tt.want, names)
		})
	}

	// The local provider does not own any groups; v3.Group resources are
	// SCIM-provisioned and belong to their external provider. A group-typed
	// search must never return a local principal.
	groupSearchKeys := []string{"", "test", "Engineering", "Test User", "scim"}
	for _, key := range groupSearchKeys {
		t.Run("group search "+key, func(t *testing.T) {
			principals, err := provider.SearchPrincipals(key, "group", &v3.Token{})
			require.NoError(t, err)
			require.Empty(t, principals)
		})
	}
}

func TestAuthenticateUserComparesPasswordWhenUserDoesNotExist(t *testing.T) {
	verifier := &mockPasswordVerifier{}
	provider := Provider{
		userIndexer: cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{
			userNameIndex: userNameIndexer,
		}),
		pwdVerifier: verifier,
	}
	password := "submitted-password"

	_, _, _, err := provider.AuthenticateUser(nil, nil, &v3.BasicLogin{
		Username: "missing-user",
		Password: password,
	})

	require.Error(t, err)
	assert.Equal(t, verifier.comparisons, []passwordComparison{
		{
			password:       password,
			hashedPassword: invalidHash,
			salt:           invalidHash,
		},
	})
}

func TestProviderSearchPrincipalsMultiAuthProviderCrossSearchesAllUsers(t *testing.T) {
	t.Setenv("RANCHER_VERSION_TYPE", "prime")
	previousMultiAuthProviderCross := features.MultiAuthProviderCross.Enabled()
	features.MultiAuthProviderCross.Set(true)
	t.Cleanup(func() {
		features.MultiAuthProviderCross.Set(previousMultiAuthProviderCross)
	})

	testUsers := []*v3.User{
		{
			ObjectMeta:   metav1.ObjectMeta{Name: "u-local"},
			Username:     "local-user",
			DisplayName:  "Local User",
			PrincipalIDs: []string{"local://u-local"},
		},
		{
			ObjectMeta:   metav1.ObjectMeta{Name: "u-okta"},
			DisplayName:  "Okta User",
			PrincipalIDs: []string{"okta_user://indexed", "local://u-indexed"},
		},
		{
			ObjectMeta:   metav1.ObjectMeta{Name: "u-genericoidc"},
			DisplayName:  "GenericOIDC User",
			PrincipalIDs: []string{"genericoidc_user://distinctive", "local://u-distinctive"},
		},
	}

	provider := Provider{
		userLister:  fakeUserLister{users: testUsers},
		userIndexer: newTestUserIndexer(testUsers...),
	}
	token := &v3.Token{
		UserPrincipal: v3.Principal{
			ObjectMeta:    metav1.ObjectMeta{Name: "okta_user://indexed"},
			PrincipalType: "user",
		},
	}

	tests := []struct {
		name      string
		searchKey string
		want      []v3.Principal
	}{
		{
			name:      "short search uses index and includes external user",
			searchKey: "okta",
			want: []v3.Principal{
				{
					ObjectMeta:    metav1.ObjectMeta{Name: "okta_user://indexed"},
					DisplayName:   "Okta User",
					Provider:      "okta",
					PrincipalType: "user",
					Me:            true,
				},
			},
		},
		{
			name:      "long search scans lister and includes external user",
			searchKey: "genericoidc user",
			want: []v3.Principal{
				{
					ObjectMeta:    metav1.ObjectMeta{Name: "genericoidc_user://distinctive"},
					DisplayName:   "GenericOIDC User",
					Provider:      "genericoidc",
					PrincipalType: "user",
				},
			},
		},
		{
			name:      "local users remain searchable",
			searchKey: "local",
			want: []v3.Principal{
				{
					ObjectMeta:    metav1.ObjectMeta{Name: "local://u-local"},
					DisplayName:   "Local User",
					LoginName:     "local-user",
					Provider:      Name,
					PrincipalType: "user",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := provider.SearchPrincipals(tt.searchKey, "user", token)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestUserSearchIndexer(t *testing.T) {
	indexerTests := []struct {
		user        *v3.User
		wantIndexed []string
	}{
		{
			user: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: "u-12345",
				},
				Username:    "test",
				DisplayName: "Test User",
			},
			wantIndexed: []string{
				"te", "tes", "test", "test ", "test u",
				"u-", "u-1", "u-12", "u-123", "u-1234", "user",
			},
		},
		{
			user: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: "u-56789",
				},
				Username:    "edubois",
				DisplayName: "Émile Dubois",
			},
			wantIndexed: []string{
				"dubois", "ed", "edu", "edub", "edubo",
				"eduboi", "em", "emi", "emil", "emile", "emile ", "u-",
				"u-5", "u-56", "u-567", "u-5678", "émile",
			},
		},
		{
			user: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: "u-67890",
				},
				Username:    "jalicia",
				DisplayName: "Alicia Johns",
			},
			wantIndexed: []string{
				"al", "ali", "alic", "alici", "alicia",
				"ja", "jal", "jali", "jalic", "jalici", "johns", "u-",
				"u-6", "u-67", "u-678", "u-6789",
			},
		},
		{
			// Non-Unicode string lower-cased to ASCII.
			user: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: "u-99900",
				},
				Username:    "\u212ael",
				DisplayName: "\u212aelvin Smith",
			},
			wantIndexed: []string{"ke", "kel", "kelv", "kelvi", "kelvin", "smith", "u-", "u-9", "u-99", "u-999", "u-9990"},
		},
	}

	for _, tt := range indexerTests {
		t.Run(tt.user.Name, func(t *testing.T) {
			indexed, err := userSearchIndexer(tt.user)
			require.NoError(t, err)

			sort.Strings(indexed)
			sort.Strings(tt.wantIndexed)

			require.Equal(t, tt.wantIndexed, indexed)
		})
	}
}

func newTestUserIndexer(indexed ...*v3.User) cache.Indexer {
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{
		userSearchIndex: userSearchIndexer,
	})

	for i := range indexed {
		indexer.Add(indexed[i])
	}

	return indexer
}

type fakeUserLister struct {
	users []*v3.User
}

func (f fakeUserLister) List(namespace string, selector labels.Selector) ([]*v3.User, error) {
	return f.users, nil
}
func (f fakeUserLister) Get(namespace, name string) (*v3.User, error) {
	return nil, nil
}

func TestProviderSearchPrincipalHybridUser(t *testing.T) {
	t.Parallel()

	testUsers := []*v3.User{
		{
			// Hybrid user: keeps a local login after an external provider was
			// enabled, so a binding on its local:// principal still grants
			// access when it logs in locally. It has to stay findable under
			// local even though the external provider returns a principal for
			// the same person.
			ObjectMeta:   metav1.ObjectMeta{Name: "u-admin"},
			Username:     "admin",
			DisplayName:  "Default Admin",
			PrincipalIDs: []string{"genericoidc_user://sub-0009", "local://u-admin"},
		},
		{
			// External user with no local login. Must not surface as local.
			ObjectMeta:   metav1.ObjectMeta{Name: "u-oidc1"},
			DisplayName:  "Admin Assistant",
			PrincipalIDs: []string{"genericoidc_user://sub-0001", "local://u-oidc1"},
		},
	}

	provider := Provider{
		userLister:  fakeUserLister{users: testUsers},
		userIndexer: newTestUserIndexer(testUsers...),
	}

	got, err := provider.SearchPrincipals("admin", "", nil)
	require.NoError(t, err)

	var ids []string
	for _, principal := range got {
		ids = append(ids, principal.Name)
	}

	require.Equal(t, []string{"local://u-admin"}, ids)
}

func TestProviderSearchPrincipalMultiAuthProviderCrossFeature(t *testing.T) {
	t.Setenv("RANCHER_VERSION_TYPE", "prime")
	previousMultiAuthProviderCross := features.MultiAuthProviderCross.Enabled()
	t.Cleanup(func() {
		features.MultiAuthProviderCross.Set(previousMultiAuthProviderCross)
	})

	testUsers := []*v3.User{
		{
			ObjectMeta:  metav1.ObjectMeta{Name: "u-local"},
			Username:    "local-user",
			DisplayName: "Local User",
		},
		{
			ObjectMeta:   metav1.ObjectMeta{Name: "u-okta"},
			DisplayName:  "Okta User",
			PrincipalIDs: []string{"okta_user://indexed", "local://u-okta"},
		},
	}

	provider := Provider{
		userLister:  fakeUserLister{users: testUsers},
		userIndexer: newTestUserIndexer(testUsers...),
	}

	t.Run("disabled", func(t *testing.T) {
		features.MultiAuthProviderCross.Set(false)

		got, err := provider.SearchPrincipals("okta", "user", nil)
		require.NoError(t, err)
		require.Empty(t, got)
	})

	t.Run("enabled", func(t *testing.T) {
		features.MultiAuthProviderCross.Set(true)

		got, err := provider.SearchPrincipals("okta", "user", nil)
		require.NoError(t, err)
		require.Equal(t, []v3.Principal{
			{
				ObjectMeta:    metav1.ObjectMeta{Name: "okta_user://indexed"},
				DisplayName:   "Okta User",
				Provider:      "okta",
				PrincipalType: "user",
			},
		}, got)
	})
}

func TestProviderSearchPrincipalWhitespaceSearchKey(t *testing.T) {
	t.Parallel()

	testUsers := []*v3.User{
		{
			ObjectMeta:  metav1.ObjectMeta{Name: "u-12345"},
			Username:    "test",
			DisplayName: "Test User",
		},
		{
			ObjectMeta:  metav1.ObjectMeta{Name: "u-23456"},
			Username:    "other",
			DisplayName: "Other User",
		},
	}

	provider := Provider{
		userLister:  fakeUserLister{users: testUsers},
		userIndexer: newTestUserIndexer(testUsers...),
	}

	// A key of only whitespace normalizes to nothing, which every user would
	// otherwise contain. Keys longer than searchIndexDefaultLen take the
	// full-scan path, where that would return every user.
	for _, searchKey := range []string{"", " ", "   ", "          "} {
		got, err := provider.SearchPrincipals(searchKey, "", nil)
		require.NoError(t, err)
		require.Empty(t, got, "search key %q", searchKey)
	}
}

func TestProviderSearchPrincipalsMultiAuthProviderCrossAdditionalConfigs(t *testing.T) {
	t.Setenv("RANCHER_VERSION_TYPE", "prime")
	previousMultiAuthProviderCross := features.MultiAuthProviderCross.Enabled()
	features.MultiAuthProviderCross.Set(true)
	t.Cleanup(func() {
		features.MultiAuthProviderCross.Set(previousMultiAuthProviderCross)
	})

	testUsers := []*v3.User{
		{
			ObjectMeta:   metav1.ObjectMeta{Name: "u-github-eu"},
			DisplayName:  "Search EU",
			PrincipalIDs: []string{"github-eu_user://42", "local://u-github-eu"},
		},
		{
			// System users have principals that can't be parsed, these must
			// not fail the search.
			ObjectMeta:   metav1.ObjectMeta{Name: "u-system"},
			DisplayName:  "Search System",
			PrincipalIDs: []string{"system://c-12345"},
		},
		{
			ObjectMeta:   metav1.ObjectMeta{Name: "u-system-local"},
			DisplayName:  "Search System Local",
			PrincipalIDs: []string{"system://c-23456", "local://u-system-local"},
		},
		{
			ObjectMeta:   metav1.ObjectMeta{Name: "u-unknown"},
			DisplayName:  "Search Unknown",
			PrincipalIDs: []string{"removed_user://99"},
		},
	}

	provider := Provider{
		userLister:  fakeUserLister{users: testUsers},
		userIndexer: newTestUserIndexer(testUsers...),
		authConfigLister: fakeAuthConfigLister{configs: map[string]*v3.AuthConfig{
			"github-eu": {ObjectMeta: metav1.ObjectMeta{Name: "github-eu"}, Type: "githubConfig"},
		}},
	}

	got, err := provider.SearchPrincipals("search", "user", nil)
	require.NoError(t, err)

	sort.Slice(got, func(i, j int) bool { return got[i].Name < got[j].Name })
	require.Equal(t, []v3.Principal{
		{
			ObjectMeta:    metav1.ObjectMeta{Name: "github-eu_user://42"},
			DisplayName:   "Search EU",
			Provider:      "github",
			PrincipalType: "user",
		},
		{
			ObjectMeta:    metav1.ObjectMeta{Name: "local://u-system-local"},
			DisplayName:   "Search System Local",
			Provider:      Name,
			PrincipalType: "user",
		},
		{
			ObjectMeta:    metav1.ObjectMeta{Name: "removed_user://99"},
			DisplayName:   "Search Unknown",
			Provider:      "removed",
			PrincipalType: "user",
		},
	}, got)
}

type fakeAuthConfigLister struct {
	configs map[string]*v3.AuthConfig
}

func (f fakeAuthConfigLister) List(namespace string, selector labels.Selector) ([]*v3.AuthConfig, error) {
	return nil, nil
}

func (f fakeAuthConfigLister) Get(namespace, name string) (*v3.AuthConfig, error) {
	if config, ok := f.configs[name]; ok {
		return config, nil
	}

	return nil, errors.New("not found")
}

type passwordComparison struct {
	password       string
	hashedPassword []byte
	salt           []byte
}

type mockPasswordVerifier struct {
	comparisons []passwordComparison
}

func (r *mockPasswordVerifier) VerifyPassword(*v3.User, string) error {
	return errors.New("not implemented")
}

func (r *mockPasswordVerifier) ComparePassword(password string, hashedPassword, salt []byte) error {
	r.comparisons = append(r.comparisons, passwordComparison{
		password:       password,
		hashedPassword: hashedPassword,
		salt:           salt,
	})

	return nil
}

// fakeUsersByPrincipal finds users by principal ID in a map.
type fakeUsersByPrincipal struct {
	users map[string]*v3.User
	err   error
}

func (f fakeUsersByPrincipal) GetUserByPrincipalID(principalID string) (*v3.User, error) {
	return f.users[principalID], f.err
}

func TestGetKnownPrincipal(t *testing.T) {
	bob := &v3.User{
		ObjectMeta:   metav1.ObjectMeta{Name: "u-bob"},
		Username:     "bob",
		DisplayName:  "Bob",
		PrincipalIDs: []string{"okta-eu_user://bob", "local://u-bob"},
	}
	lister := authconfigtest.NewLister(t, map[string]any{
		"metadata": map[string]any{"name": "okta-eu"},
		"type":     client.OKTAConfigType,
	}, map[string]any{
		"metadata": map[string]any{"name": "localsaml"},
		"type":     client.OKTAConfigType,
	})

	t.Run("principal of a config named like local gets the config's provider", func(t *testing.T) {
		frank := &v3.User{
			ObjectMeta:   metav1.ObjectMeta{Name: "u-frank"},
			Username:     "frank",
			DisplayName:  "Frank",
			PrincipalIDs: []string{"localsaml_user://frank", "local://u-frank"},
		}
		provider := &Provider{
			users:            fakeUsersByPrincipal{users: map[string]*v3.User{"localsaml_user://frank": frank}},
			authConfigLister: lister,
		}

		got, err := provider.GetKnownPrincipal("localsaml_user://frank", nil)
		require.NoError(t, err)
		assert.Equal(t, "okta", got.Provider)
	})

	t.Run("principal of a known user", func(t *testing.T) {
		provider := &Provider{
			users:            fakeUsersByPrincipal{users: map[string]*v3.User{"okta-eu_user://bob": bob}},
			authConfigLister: lister,
		}

		got, err := provider.GetKnownPrincipal("okta-eu_user://bob", nil)
		require.NoError(t, err)
		assert.Equal(t, v3.Principal{
			ObjectMeta:    metav1.ObjectMeta{Name: "okta-eu_user://bob"},
			DisplayName:   "Bob",
			LoginName:     "bob",
			Provider:      "okta",
			PrincipalType: "user",
		}, got)
	})

	t.Run("principal of no user", func(t *testing.T) {
		provider := &Provider{users: fakeUsersByPrincipal{}, authConfigLister: lister}

		_, err := provider.GetKnownPrincipal("okta-eu_user://alice", nil)
		assert.True(t, httperror.IsNotFound(err), "expected a not found error, got %v", err)
	})

	t.Run("group principal", func(t *testing.T) {
		// Users only have user principals, so no user has a group principal.
		provider := &Provider{users: fakeUsersByPrincipal{users: map[string]*v3.User{"okta-eu_user://bob": bob}}, authConfigLister: lister}

		_, err := provider.GetKnownPrincipal("okta-eu_group://admins", nil)
		assert.True(t, httperror.IsNotFound(err), "expected a not found error, got %v", err)
	})

	t.Run("error looking up the user", func(t *testing.T) {
		provider := &Provider{users: fakeUsersByPrincipal{err: errors.New("unavailable")}, authConfigLister: lister}

		_, err := provider.GetKnownPrincipal("okta-eu_user://bob", nil)
		assert.ErrorContains(t, err, "unavailable")
	})

	t.Run("no way to look up users", func(t *testing.T) {
		provider := &Provider{authConfigLister: lister}

		_, err := provider.GetKnownPrincipal("okta-eu_user://bob", nil)
		assert.Error(t, err)
	})

	t.Run("principal that can't be parsed", func(t *testing.T) {
		provider := &Provider{users: fakeUsersByPrincipal{}, authConfigLister: lister}

		_, err := provider.GetKnownPrincipal("not-a-principal", nil)
		assert.ErrorContains(t, err, "invalid principal id")
	})
}

// stubUserLister looks users up by name, unlike fakeUserLister whose Get is
// a nil stub. GetPrincipal tests need a lister that can find (or miss) a
// user by the name part of a principal ID.
type stubUserLister struct {
	users map[string]*v3.User
}

func (s stubUserLister) List(namespace string, selector labels.Selector) ([]*v3.User, error) {
	var users []*v3.User
	for _, user := range s.users {
		users = append(users, user)
	}
	return users, nil
}

func (s stubUserLister) Get(namespace, name string) (*v3.User, error) {
	if user, ok := s.users[name]; ok {
		return user, nil
	}
	return nil, errors.New("user " + name + " not found")
}

func TestGetPrincipalRefusesOtherConfigPrincipal(t *testing.T) {
	// rancher/rancher#59424: with a local token, looking up an external
	// principal (github_user://12345) must not resolve to a local user
	// named "12345". The local provider only knows local:// principals;
	// anything else is refused with an error naming the principal.
	provider := &Provider{
		userLister: stubUserLister{users: map[string]*v3.User{
			"u-12345": {
				ObjectMeta:  metav1.ObjectMeta{Name: "u-12345"},
				Username:    "test",
				DisplayName: "Test User",
			},
			// A local user whose name happens to equal the numeric ID
			// of an external principal.
			"12345": {
				ObjectMeta:  metav1.ObjectMeta{Name: "12345"},
				Username:    "someone-else",
				DisplayName: "Unrelated User",
			},
		}},
	}

	t.Run("external principal is refused, not matched to a same-named user", func(t *testing.T) {
		principal, err := provider.GetPrincipal("github_user://12345", nil)
		require.Error(t, err)
		assert.ErrorContains(t, err, "github_user://12345")
		assert.Empty(t, principal.Name)
	})

	t.Run("unknown external principal is refused by principal ID", func(t *testing.T) {
		_, err := provider.GetPrincipal("github_user://99999", nil)
		require.Error(t, err)
		assert.ErrorContains(t, err, "github_user://99999")
	})

	t.Run("local principal still resolves", func(t *testing.T) {
		principal, err := provider.GetPrincipal("local://u-12345", nil)
		require.NoError(t, err)
		assert.Equal(t, "local://u-12345", principal.Name)
		assert.Equal(t, "test", principal.LoginName)
	})
}
