package local

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/rancher/apiserver/pkg/apierror"
	"github.com/rancher/norman/httperror"
	"github.com/rancher/norman/types"
	apiv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/accessor"
	"github.com/rancher/rancher/pkg/auth/providers/common"
	"github.com/rancher/rancher/pkg/auth/providers/local/pbkdf2"
	"github.com/rancher/rancher/pkg/features"
	v3 "github.com/rancher/rancher/pkg/generated/norman/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/types/config"
	"github.com/rancher/rancher/pkg/user"
	"github.com/rancher/wrangler/v3/pkg/schemas/validation"
	"github.com/sirupsen/logrus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/cache"
)

const (
	Name                  = "local"
	userNameIndex         = "authn.management.cattle.io/user-username-index"
	userSearchIndex       = "authn.management.cattle.io/user-search-index"
	searchIndexDefaultLen = 6
)

var invalidHash = make([]byte, 32)

type PasswordVerifier interface {
	VerifyPassword(user *apiv3.User, password string) error
	ComparePassword(password string, hashedPassword, salt []byte) error
}

type Provider struct {
	userLister  v3.UserLister
	userIndexer cache.Indexer
	pwdVerifier PasswordVerifier
	// authConfigLister is used to find the provider for the principals of
	// external users. If nil, the AuthConfig name is used as the provider.
	authConfigLister v3.AuthConfigLister
	// users finds the users of principals for GetKnownPrincipal.
	users userByPrincipalGetter
}

// userByPrincipalGetter finds the user who has a principal, returning nil if
// there is none.
type userByPrincipalGetter interface {
	GetUserByPrincipalID(principalID string) (*apiv3.User, error)
}

func Configure(ctx context.Context, mgmtCtx *config.ScaledContext, userMGR user.Manager) common.AuthProvider {
	provider := NewProvider(
		mgmtCtx.Management.Users("").Controller().Informer(),
		mgmtCtx.Management.Users("").Controller().Lister(),
		pbkdf2.New(mgmtCtx.Wrangler.Core.Secret().Cache(), mgmtCtx.Wrangler.Core.Secret()),
	)
	provider.authConfigLister = mgmtCtx.Management.AuthConfigs("").Controller().Lister()
	if userMGR != nil {
		provider.users = userMGR
	}

	return provider
}

// NewProvider returns a Provider backed by informer's user cache. It registers
// the indexers the provider's lookups need, so it has to be called before the
// informer starts.
//
// A registration failure is ignored on purpose. Configure runs more than once
// per startup, since providers.Configure is called from both the principals
// handler and the RTB store, and AddIndexers reports a conflict for names
// already registered on the shared informer, so the second call always fails
// with nothing wrong.
func NewProvider(informer cache.SharedIndexInformer, userLister v3.UserLister, pwdVerifier PasswordVerifier) *Provider {
	_ = informer.AddIndexers(cache.Indexers{
		userNameIndex:   userNameIndexer,
		userSearchIndex: userSearchIndexer,
	})

	return &Provider{
		userLister:  userLister,
		userIndexer: informer.GetIndexer(),
		pwdVerifier: pwdVerifier,
	}
}

func (l *Provider) LogoutAll(w http.ResponseWriter, r *http.Request, token accessor.TokenAccessor) error {
	return nil
}

func (l *Provider) Logout(w http.ResponseWriter, r *http.Request, token accessor.TokenAccessor) error {
	return nil
}

func (l *Provider) GetName() string {
	return Name
}

func (l *Provider) CustomizeSchema(schema *types.Schema) {
	schema.ActionHandler = l.actionHandler
}

func (l *Provider) TransformToAuthProvider(authConfig map[string]any) (map[string]any, error) {
	return common.TransformToAuthProvider(authConfig), nil
}

func (l *Provider) getUser(username string) (*apiv3.User, error) {
	objs, err := l.userIndexer.ByIndex(userNameIndex, username)

	if err != nil {
		return nil, err
	}
	if len(objs) == 0 {
		return nil, httperror.WrapAPIError(err, httperror.Unauthorized, "authentication failed")
	}
	if len(objs) > 1 {
		return nil, fmt.Errorf("found more than one users with username %v", username)
	}

	user, ok := objs[0].(*apiv3.User)

	if !ok {
		return nil, fmt.Errorf("fatal error. %v is not a user", objs[0])
	}
	return user, nil
}

func (l *Provider) AuthenticateUser(_ http.ResponseWriter, _ *http.Request, input any) (apiv3.Principal, []apiv3.Principal, string, error) {
	localInput, ok := input.(*apiv3.BasicLogin)
	if !ok {
		return apiv3.Principal{}, nil, "", apierror.NewAPIError(validation.ServerError, "Unexpected input type")
	}

	username := localInput.Username
	pwd := localInput.Password

	authFailedError := apierror.NewAPIError(validation.Unauthorized, "authentication failed")
	user, err := l.getUser(username)
	if err != nil {
		// If the user don't exist the password is evaluated
		// to avoid user enumeration via timing attack (time based side-channel).
		_ = l.pwdVerifier.ComparePassword(pwd, invalidHash, invalidHash)
		logrus.Debugf("Get User [%s] failed during Authentication: %v", username, err)
		return apiv3.Principal{}, nil, "", authFailedError
	}

	if err := l.pwdVerifier.VerifyPassword(user, pwd); err != nil {
		logrus.Debugf("Authentication failed for User [%s]: %v", username, err)
		return apiv3.Principal{}, nil, "", authFailedError
	}

	principalID := getLocalPrincipalID(user)

	userPrincipal := l.toPrincipal("user", user.DisplayName, user.Username, principalID, nil, Name)
	userPrincipal.Me = true

	return userPrincipal, []apiv3.Principal{}, "", nil
}

// isLocalUser reports whether a User resource represents a user that can log
// in locally. A user is local if it has a local login username, or if its only
// principal is a local:// one. External-auth users (SAML, OAuth, SCIM) always
// carry an external provider principal such as okta_user://<uid> in addition to
// the self-referential local://<uid> that the user lifecycle controller appends
// to every user, so they have more than one principal and are excluded — they
// must not surface in local principal search results.
func isLocalUser(user *apiv3.User) bool {
	return user.Username != "" ||
		(len(user.PrincipalIDs) == 1 && strings.HasPrefix(user.PrincipalIDs[0], Name+"://"))
}

func getLocalPrincipalID(user *apiv3.User) string {
	// TODO error condition handling: no principal, more than one that would match
	var principalID string
	for _, p := range user.PrincipalIDs {
		if strings.HasPrefix(p, Name+"://") {
			principalID = p
		}
	}
	if principalID == "" {
		return Name + "://" + user.Name
	}
	return principalID
}

func (l *Provider) UsesUserSecrets() bool { return false }

// CanRefreshPrincipals reports whether the local provider can refetch group
// principals at refresh time. It cannot, because the local provider does not
// own any groups: v3.Group resources are SCIM-provisioned and owned by the
// external identity provider that created them.
func (l *Provider) CanRefreshPrincipals() bool { return false }

// RefetchGroupPrincipals is a no-op for the local provider; it is never
// invoked because CanRefreshPrincipals returns false.
func (l *Provider) RefetchGroupPrincipals(principalID string, secret string) ([]apiv3.Principal, error) {
	return []apiv3.Principal{}, nil
}

// SearchPrincipals returns a local principal for every user matching searchKey
// that can log in locally. Only user principals are returned; the local provider
// does not own any groups.
//
// Results are not deduplicated against the principals other providers returned
// for the same search. Every user here can log in locally, and a binding on an
// external principal grants nothing when the user logs in locally, so the local
// principal is never redundant. Users that cannot log in locally are left out by
// isLocalUser instead.
func (l *Provider) SearchPrincipals(searchKey, principalType string, token accessor.TokenAccessor) ([]apiv3.Principal, error) {
	if principalType == "group" {
		return nil, nil
	}

	return l.searchUsers(searchKey, token, features.MultiAuthProviderCross.Enabled())
}

func (l *Provider) searchUsers(searchKey string, token accessor.TokenAccessor, searchAll bool) ([]apiv3.Principal, error) {
	queryKey := strings.ToLower(searchKey)
	matched, err := l.searchUserResources(searchKey, queryKey)
	if err != nil {
		logrus.Infof("Failed to search User resources for %v: %v", searchKey, err)
		return nil, err
	}

	var principals []apiv3.Principal
	for _, user := range matched {
		principalID, providerName, ok := l.searchPrincipalID(user, searchAll)
		if !ok {
			continue
		}

		principals = append(principals, l.toPrincipal("user", user.DisplayName, user.Username, principalID, token, providerName))
	}

	return principals, nil
}

// searchPrincipalID returns the ID and provider name of the principal to
// return in search results for user.
//
// When searching all users, this is the user's first principal that has a
// parseable ID, so principals such as system:// are skipped. It returns false
// if the user has no such principal and can't log in locally.
func (l *Provider) searchPrincipalID(user *apiv3.User, searchAll bool) (string, string, bool) {
	if searchAll {
		for _, principalID := range user.PrincipalIDs {
			configName, _, _, err := common.SplitPrincipalID(principalID)
			if err != nil {
				logrus.Debugf("SearchPrincipals local skipping principal %q of user %s: %v", principalID, user.Name, err)
				continue
			}

			return principalID, l.providerNameForConfig(configName), true
		}
	}

	if !isLocalUser(user) {
		return "", "", false
	}

	return getLocalPrincipalID(user), Name, true
}

// providerNameForConfig returns the name of the provider for the AuthConfig
// with the given name, falling back to the AuthConfig name if it can't be found.
func (l *Provider) providerNameForConfig(configName string) string {
	if configName == Name || l.authConfigLister == nil {
		return configName
	}

	providerName, err := common.LookupProviderNameForConfig(l.authConfigLister, configName)
	if err != nil {
		logrus.Debugf("SearchPrincipals local: %v", err)
		return configName
	}

	return providerName
}

func (l *Provider) searchUserResources(searchKey string, queryKey string) ([]*apiv3.User, error) {
	if len(searchKey) > searchIndexDefaultLen {
		return l.listAllUsers(queryKey)
	}

	return l.listUsersByIndex(queryKey)
}

func (l *Provider) toPrincipal(principalType, displayName, loginName, id string, token accessor.TokenAccessor, providerName string) apiv3.Principal {
	if displayName == "" {
		displayName = loginName
	}

	princ := apiv3.Principal{
		ObjectMeta:    metav1.ObjectMeta{Name: id},
		DisplayName:   displayName,
		LoginName:     loginName,
		Provider:      providerName,
		PrincipalType: principalType,
	}
	if token != nil {
		princ.Me = common.SamePrincipal(token.GetUserPrincipal(), princ)
	}

	return princ
}

func (l *Provider) GetPrincipal(principalID string, token accessor.TokenAccessor) (apiv3.Principal, error) {
	// id looks like local://u-12345
	configName, _, name, err := common.SplitPrincipalID(principalID)
	if err != nil {
		return apiv3.Principal{}, err
	}
	if configName != Name {
		// The local provider only knows local:// principals. Refuse
		// principals of other auth configs instead of stripping the
		// config and looking a user up by the bare name part, which
		// can match an unrelated local user (rancher/rancher#59424).
		return apiv3.Principal{}, httperror.NewAPIError(httperror.NotFound, fmt.Sprintf("principal %s not found", principalID))
	}

	user, err := l.userLister.Get("", name)
	if err != nil {
		return apiv3.Principal{}, err
	}

	princID := getLocalPrincipalID(user)
	princ := l.toPrincipal("user", user.DisplayName, user.Username, princID, token, Name)
	return princ, nil
}

// GetKnownPrincipal returns the principal with the given ID of a user Rancher
// knows, built from the User object. The principal's identity provider is
// never queried. It returns a NotFound error if no user has the principal,
// which is always the case for group principals.
//
// It resolves the principals of other AuthConfigs when MultiAuthProviderCross
// is enabled, the same principals that SearchPrincipals returns then.
func (l *Provider) GetKnownPrincipal(principalID string, token accessor.TokenAccessor) (apiv3.Principal, error) {
	configName, _, _, err := common.SplitPrincipalID(principalID)
	if err != nil {
		return apiv3.Principal{}, err
	}
	if l.users == nil {
		return apiv3.Principal{}, fmt.Errorf("can't look up the user of principal %s", principalID)
	}

	user, err := l.users.GetUserByPrincipalID(principalID)
	if err != nil {
		return apiv3.Principal{}, fmt.Errorf("looking up the user of principal %s: %w", principalID, err)
	}
	if user == nil {
		return apiv3.Principal{}, httperror.NewAPIError(httperror.NotFound, fmt.Sprintf("principal %s not found", principalID))
	}

	return l.toPrincipal("user", user.DisplayName, user.Username, principalID, token, l.providerNameForConfig(configName)), nil
}

func (l *Provider) listAllUsers(searchKey string) ([]*apiv3.User, error) {
	logrus.Debugf("SearchPrincipals local listing all users and matching %s", searchKey)
	allUsers, err := l.userLister.List("", labels.NewSelector())
	if err != nil {
		return nil, fmt.Errorf("listing users for search %q: %w", searchKey, err)
	}

	var matched []*apiv3.User
	for _, user := range allUsers {
		if !common.UserMatchesSearchKey(user, searchKey) {
			continue
		}
		matched = append(matched, user)
	}
	return matched, nil
}

func (l *Provider) listUsersByIndex(searchKey string) ([]*apiv3.User, error) {
	logrus.Debugf("SearchPrincipals local searching user index for %s", searchKey)
	objs, err := l.userIndexer.ByIndex(userSearchIndex, searchKey)
	if err != nil {
		return nil, fmt.Errorf("indexing users for search %q: %w", searchKey, err)
	}

	matched := make([]*apiv3.User, 0, len(objs))
	for _, obj := range objs {
		user, ok := obj.(*apiv3.User)
		if !ok {
			return nil, fmt.Errorf("user index returned non-User object: %T", obj)
		}
		matched = append(matched, user)
	}

	return matched, nil
}

func (l *Provider) actionHandler(actionName string, action *types.Action, request *types.APIContext) error {
	return httperror.NewAPIError(httperror.ActionNotAvailable, "")
}

func userNameIndexer(obj any) ([]string, error) {
	user, ok := obj.(*apiv3.User)
	if !ok {
		return []string{}, nil
	}
	return []string{user.Username}, nil
}

func userSearchIndexer(obj any) ([]string, error) {
	user, ok := obj.(*apiv3.User)
	if !ok {
		return []string{}, nil
	}
	fieldIndexes := sets.New[string]()

	fieldIndexes.Insert(indexField(user.Username, min(len(user.Username), searchIndexDefaultLen))...)
	fieldIndexes.Insert(indexField(user.DisplayName, min(len(user.DisplayName), searchIndexDefaultLen))...)
	fieldIndexes.Insert(indexField(user.ObjectMeta.Name, min(len(user.ObjectMeta.Name), searchIndexDefaultLen))...)

	splitToLower := func(s string, limit int) []string {
		var lowers []string
		for _, v := range strings.Fields(s) {
			lv := strings.ToLower(v)
			lowers = append(lowers, lv[:min(limit, len(lv))])
		}

		return lowers
	}

	fieldIndexes.Insert(splitToLower(user.Username, min(len(user.Username), searchIndexDefaultLen))...)
	fieldIndexes.Insert(splitToLower(user.DisplayName, min(len(user.DisplayName), searchIndexDefaultLen))...)
	fieldIndexes.Insert(splitToLower(user.ObjectMeta.Name, min(len(user.ObjectMeta.Name), searchIndexDefaultLen))...)

	return fieldIndexes.UnsortedList(), nil
}

func indexField(field string, maxIndex int) []string {
	var fieldIndexes []string
	for i := 2; i <= maxIndex; i++ {
		simplified := []rune(common.SimplifyString(field))

		// This calculates the string to be indexed after it has been
		// simplified because it may now be shorter than it was when maxIndex
		// was calculated for the call to indexField.
		fi := string(simplified)[0:min(len(simplified), i)]

		fieldIndexes = append(fieldIndexes, strings.ToLower(fi))
	}

	return fieldIndexes
}

func (l *Provider) CanAccessWithGroupProviders(userPrincipalID string, groupPrincipals []apiv3.Principal) (bool, error) {
	userID := strings.TrimPrefix(userPrincipalID, Name+"://")
	user, err := l.userLister.Get("", userID)
	if err != nil {
		return false, err
	}

	if user.Username != "" {
		return true, nil
	}

	for _, principalID := range user.PrincipalIDs {
		if strings.HasPrefix(principalID, "system://") {
			return true, nil
		}
	}

	return false, nil
}

func (l *Provider) GetUserExtraAttributes(userPrincipal apiv3.Principal) map[string][]string {
	return common.GetCommonUserExtraAttributes(userPrincipal)
}

// IsDisabledProvider checks if the local auth provider is currently disabled in Rancher.
// As of now, local provider can't be disabled, so this method always returns false and nil for the error.
func (l *Provider) IsDisabledProvider(_ string) (bool, error) {
	return false, nil
}

// CleanupResources deletes resources associated with the local auth provider.
func (l *Provider) CleanupResources(*apiv3.AuthConfig) error {
	return nil
}
