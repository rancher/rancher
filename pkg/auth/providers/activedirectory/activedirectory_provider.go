package activedirectory

import (
	"cmp"
	"crypto/x509"
	"fmt"
	"net/http"
	"strings"

	"github.com/pkg/errors"
	"github.com/rancher/apiserver/pkg/apierror"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/accessor"
	"github.com/rancher/rancher/pkg/auth/providers/common"
	"github.com/rancher/rancher/pkg/auth/tokens"
	v3client "github.com/rancher/rancher/pkg/client/generated/management/v3"
	client "github.com/rancher/rancher/pkg/client/generated/management/v3public"
	mgmtv3 "github.com/rancher/rancher/pkg/generated/norman/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/norman/types"
	"github.com/rancher/rancher/pkg/types/config"
	"github.com/rancher/rancher/pkg/user"
	wcorev1 "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
	"github.com/rancher/wrangler/v3/pkg/schemas/validation"
	"github.com/sirupsen/logrus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

const (
	ProviderName = "activedirectory"
	// UserScope and GroupScope are the principal ID scopes of the default
	// ActiveDirectory AuthConfig, see userScope and groupScope.
	UserScope                          = ProviderName + "_user"
	GroupScope                         = ProviderName + "_group"
	ObjectClass                        = "objectClass"
	ObjectGUIDAttribute                = "objectGUID"
	MemberOfAttribute                  = "memberOf"
	StatusConfigMapName                = "ad-guid-migration"
	StatusConfigMapNamespace           = "cattle-system"
	StatusMigrationField               = "ad-guid-migration-status"
	StatusMigrationFinished            = "Finished"
	StatusMigrationRunning             = "Running"
	StatusMigrationFinishedWithSkipped = "FinishedWithSkipped"
	StatusMigrationFinishedWithMissing = "FinishedWithMissing"
	StatusMigrationFailed              = "Failed"
	StatusLoginDisabled                = "login is disabled while migration is running"
	StatusACMigrationRunning           = "migration-ad-guid-migration-status"
)

// userScope returns the scope of user principal IDs issued by the config,
// e.g. "corp-ad_user".
func userScope(config *v3.ActiveDirectoryConfig) string {
	return cmp.Or(config.Name, ProviderName) + "_" + common.UserPrincipalType
}

// groupScope returns the scope of group principal IDs issued by the config,
// e.g. "corp-ad_group".
func groupScope(config *v3.ActiveDirectoryConfig) string {
	return cmp.Or(config.Name, ProviderName) + "_" + common.GroupPrincipalType
}

func isValidScope(config *v3.ActiveDirectoryConfig, scope string) bool {
	return strings.EqualFold(userScope(config), scope) || strings.EqualFold(groupScope(config), scope)
}

type adProvider struct {
	authConfigs      mgmtv3.AuthConfigInterface
	authConfigLister mgmtv3.AuthConfigLister
	configMaps       wcorev1.ConfigMapCache
	secrets          wcorev1.SecretController
	userMGR          user.Manager
	tokenMGR         *tokens.Manager
}

func Configure(mgmtCtx *config.ScaledContext, userMGR user.Manager, tokenMGR *tokens.Manager) common.AuthProvider {
	return &adProvider{
		authConfigs:      mgmtCtx.Management.AuthConfigs(""),
		authConfigLister: mgmtCtx.Management.AuthConfigs("").Controller().Lister(),
		configMaps:       mgmtCtx.Wrangler.Core.ConfigMap().Cache(),
		secrets:          mgmtCtx.Wrangler.Core.Secret(),
		userMGR:          userMGR,
		tokenMGR:         tokenMGR,
	}
}

func (p *adProvider) LogoutAll(w http.ResponseWriter, r *http.Request, token accessor.TokenAccessor) error {
	return nil
}

func (p *adProvider) Logout(w http.ResponseWriter, r *http.Request, token accessor.TokenAccessor) error {
	return nil
}

func (p *adProvider) GetName() string {
	return ProviderName
}

func (p *adProvider) CustomizeSchema(schema *types.Schema) {
	schema.ActionHandler = p.actionHandler
	schema.Formatter = p.formatter
}

func (p *adProvider) TransformToAuthProvider(authConfig map[string]any) (map[string]any, error) {
	ap := common.TransformToAuthProvider(authConfig)
	defaultDomain := ""
	if dld, ok := authConfig[client.ActiveDirectoryProviderFieldDefaultLoginDomain].(string); ok {
		defaultDomain = dld
	}
	ap[client.ActiveDirectoryProviderFieldDefaultLoginDomain] = defaultDomain
	return ap, nil
}

func (p *adProvider) AuthenticateUser(_ http.ResponseWriter, _ *http.Request, input any) (v3.Principal, []v3.Principal, string, error) {
	login, ok := input.(*v3.BasicLogin)
	if !ok {
		return v3.Principal{}, nil, "", errors.New("unexpected input type")
	}
	configName, err := common.LoginConfigName(p.authConfigLister, login.ConfigName, ProviderName)
	if err != nil {
		return v3.Principal{}, nil, "", err
	}
	logrus.Debugf("Loading ActiveDirectory config %s", configName)
	config, caPool, err := p.getActiveDirectoryConfig(configName)
	if err != nil {
		return v3.Principal{}, nil, "", fmt.Errorf("getting ActiveDirectory config %s: %w", configName, err)
	}

	// If a migration is running, we need to block logins and indicate why we are doing so
	if config.Annotations != nil && config.Annotations[StatusACMigrationRunning] == StatusMigrationRunning {
		return v3.Principal{}, nil, "", apierror.WrapAPIError(err, validation.ClusterUnavailable, StatusLoginDisabled)
	}

	lConn, err := p.ldapConnection(config, caPool)
	if err != nil {
		return v3.Principal{}, nil, "", err
	}
	defer lConn.Close()

	principal, groupPrincipal, err := p.loginUser(lConn, login, config)
	if err != nil {
		return v3.Principal{}, nil, "", err
	}

	return principal, groupPrincipal, "", err
}

func (p *adProvider) SearchPrincipals(searchKey, principalType string, token accessor.TokenAccessor) ([]v3.Principal, error) {
	var principals []v3.Principal
	configName, err := common.ConfigNameFromToken(token)
	if err != nil {
		return nil, err
	}

	config, caPool, err := p.getActiveDirectoryConfig(configName)
	if err != nil {
		return principals, nil
	}

	lConn, err := p.ldapConnection(config, caPool)
	if err != nil {
		return principals, nil
	}
	defer lConn.Close()

	principals, err = p.searchPrincipals(searchKey, principalType, config, lConn)
	if err == nil {
		for _, principal := range principals {
			if principal.PrincipalType == "user" {
				if common.SamePrincipal(token.GetUserPrincipal(), principal) {
					principal.Me = true
				}
			} else if principal.PrincipalType == "group" {
				principal.MemberOf = p.userMGR.IsMemberOf(token, principal)
			}
		}
	}

	return principals, nil
}

func (p *adProvider) GetPrincipal(principalID string, token accessor.TokenAccessor) (v3.Principal, error) {
	configName, err := common.ConfigNameForPrincipalLookup(principalID, token)
	if err != nil {
		return v3.Principal{}, err
	}

	config, caPool, err := p.getActiveDirectoryConfig(configName)
	if err != nil {
		return v3.Principal{}, nil
	}

	externalID, scope, err := p.getDNAndScopeFromPrincipalID(principalID)
	if err != nil {
		return v3.Principal{}, err
	}

	principal, err := p.getPrincipal(externalID, scope, config, caPool)
	if err != nil {
		return v3.Principal{}, err
	}
	if common.SamePrincipal(token.GetUserPrincipal(), *principal) {
		principal.Me = true
	}
	return *principal, err
}

func (p *adProvider) getActiveDirectoryConfig(configName string) (*v3.ActiveDirectoryConfig, *x509.CertPool, error) {
	// TODO See if this can be simplified. also, this makes an api call everytime. find a better way
	authConfigObj, err := p.authConfigs.ObjectClient().UnstructuredClient().Get(configName, metav1.GetOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("failed to retrieve ActiveDirectoryConfig, error: %v", err)
	}

	u, ok := authConfigObj.(runtime.Unstructured)
	if !ok {
		return nil, nil, fmt.Errorf("failed to retrieve ActiveDirectoryConfig, cannot read k8s Unstructured data")
	}
	storedADConfigMap := u.UnstructuredContent()

	storedADConfig := &v3.ActiveDirectoryConfig{}
	err = common.Decode(storedADConfigMap, storedADConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("unable to decode Active Directory Config: %w", err)
	}

	// The pool is built per call, as AuthConfigs can have different
	// certificates and the provider is shared by all of them.
	caPool, err := newCAPool(storedADConfig.Certificate)
	if err != nil {
		return nil, nil, err
	}

	if storedADConfig.ServiceAccountPassword != "" {
		value, err := common.ReadFromSecret(p.secrets, storedADConfig.ServiceAccountPassword,
			strings.ToLower(v3client.ActiveDirectoryConfigFieldServiceAccountPassword))
		if err != nil {
			return nil, nil, err
		}
		storedADConfig.ServiceAccountPassword = value
	}

	return storedADConfig, caPool, nil
}

func newCAPool(cert string) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, err
	}
	pool.AppendCertsFromPEM([]byte(cert))
	return pool, nil
}

func (p *adProvider) CanAccessWithGroupProviders(userPrincipalID string, groupPrincipals []v3.Principal) (bool, error) {
	configName, _, _, err := common.SplitPrincipalID(userPrincipalID)
	if err != nil {
		return false, err
	}

	config, _, err := p.getActiveDirectoryConfig(configName)
	if err != nil {
		logrus.Errorf("Error fetching AD config: %v", err)
		return false, err
	}
	allowed, err := p.userMGR.CheckAccess(config.AccessMode, config.AllowedPrincipalIDs, userPrincipalID, groupPrincipals)
	if err != nil {
		return false, err
	}
	return allowed, nil
}

func (p *adProvider) getDNAndScopeFromPrincipalID(principalID string) (string, string, error) {
	parts := strings.SplitN(principalID, ":", 2)
	if len(parts) != 2 {
		return "", "", errors.Errorf("invalid id %v", principalID)
	}
	scope := parts[0]
	externalID := strings.TrimPrefix(parts[1], "//")
	return externalID, scope, nil
}

func (p *adProvider) GetUserExtraAttributes(userPrincipal v3.Principal) map[string][]string {
	return common.GetCommonUserExtraAttributes(userPrincipal)
}

type LoginDisabledError struct{}

// Error provides a string representation of an LdapErrorNotFound
func (e LoginDisabledError) Error() string {
	return StatusLoginDisabled
}

// IsDisabledProvider checks if the Azure Active Directory provider is currently disabled in Rancher.
func (p *adProvider) IsDisabledProvider(configName string) (bool, error) {
	adConfig, _, err := p.getActiveDirectoryConfig(configName)
	if err != nil {
		return false, err
	}
	return !adConfig.Enabled, nil
}
