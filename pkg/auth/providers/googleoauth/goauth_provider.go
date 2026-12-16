package googleoauth

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/rancher/apiserver/pkg/apierror"
	apiv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/accessor"
	"github.com/rancher/rancher/pkg/auth/providers/common"
	"github.com/rancher/rancher/pkg/auth/tokens"
	client "github.com/rancher/rancher/pkg/client/generated/management/v3"
	publicclient "github.com/rancher/rancher/pkg/client/generated/management/v3public"
	v3 "github.com/rancher/rancher/pkg/generated/norman/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/norman/types"
	"github.com/rancher/rancher/pkg/norman/types/convert"
	"github.com/rancher/rancher/pkg/types/config"
	"github.com/rancher/rancher/pkg/user"
	wcorev1 "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
	"github.com/rancher/wrangler/v3/pkg/schemas/validation"
	"github.com/sirupsen/logrus"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	admin "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

const (
	ProviderName         = "googleoauth"
	userType             = "user"
	groupType            = "group"
	domainPublicViewType = "domain_public"
)

var scopes = []string{"openid", "profile", "email", admin.AdminDirectoryUserReadonlyScope, admin.AdminDirectoryGroupReadonlyScope}

type googleOauthProvider struct {
	authConfigs      v3.AuthConfigInterface
	authConfigLister v3.AuthConfigLister
	secrets          wcorev1.SecretController
	goauthClient     *GClient
	userMGR          user.Manager
	tokenMGR         *tokens.Manager
	// getConfig loads a GoogleOauthConfig by name; injectable for testing.
	getConfig func(string) (*apiv3.GoogleOauthConfig, error)
}

func Configure(mgmtCtx *config.ScaledContext, userMGR user.Manager, tokenMGR *tokens.Manager) common.AuthProvider {
	gClient := GClient{
		httpClient: &http.Client{
			Timeout: time.Second * 30,
		},
	}
	p := &googleOauthProvider{
		authConfigs:      mgmtCtx.Management.AuthConfigs(""),
		authConfigLister: mgmtCtx.Management.AuthConfigs("").Controller().Lister(),
		secrets:          mgmtCtx.Wrangler.Core.Secret(),
		goauthClient:     &gClient,
		userMGR:          userMGR,
		tokenMGR:         tokenMGR,
	}
	p.getConfig = p.getGoogleOAuthConfigCR
	return p
}

func (g *googleOauthProvider) AuthenticateUser(_ http.ResponseWriter, req *http.Request, input any) (apiv3.Principal, []apiv3.Principal, string, error) {
	login, ok := input.(*apiv3.GoogleOauthLogin)
	if !ok {
		return apiv3.Principal{}, nil, "", fmt.Errorf("unexpected input type")
	}

	return g.loginUser(req.Context(), login, nil, false)
}

// loginUser takes as input the code; gets access_token and refresh_token in exhange; uses access_token to get user info
// and groups (if allowed); and returns the user and group principals and oauth token
func (g *googleOauthProvider) loginUser(c context.Context, googleOAuthCredential *apiv3.GoogleOauthLogin, config *apiv3.GoogleOauthConfig, testAndEnableAction bool) (apiv3.Principal, []apiv3.Principal, string, error) {
	var groupPrincipals []apiv3.Principal
	var userPrincipal apiv3.Principal
	var err error

	configName := googleOAuthCredential.ConfigName
	if config != nil {
		configName = cmp.Or(configName, config.Name)
	}
	if config == nil {
		configName, err = common.LoginConfigName(g.authConfigLister, configName, ProviderName)
		if err != nil {
			return userPrincipal, groupPrincipals, "", err
		}
		logrus.Debugf("Loading GoogleOAuth config %s", configName)
		config, err = g.getConfig(configName)
		if err != nil {
			return userPrincipal, groupPrincipals, "", err
		}
	}

	logrus.Debugf("[Google OAuth] loginuser: Using code to get oauth token")
	securityCode := googleOAuthCredential.Code
	oauth2Config, err := google.ConfigFromJSON([]byte(config.OauthCredential), scopes...)
	if err != nil {
		return userPrincipal, groupPrincipals, "", err
	}
	// Exchange the code for oauthToken
	gOAuthToken, err := oauth2Config.Exchange(c, securityCode)
	if err != nil {
		return userPrincipal, groupPrincipals, "", err
	}
	logrus.Debugf("[Google OAuth] loginuser: Exchanged code for oauth token")

	// init the admin directory service
	adminSvc, err := g.getDirectoryService(c, config.AdminEmail, []byte(config.ServiceAccountCredential), oauth2Config.TokenSource(c, gOAuthToken))
	if err != nil {
		return userPrincipal, groupPrincipals, "", err
	}
	userPrincipal, groupPrincipals, err = g.getUserInfoAndGroups(adminSvc, gOAuthToken, config, testAndEnableAction)
	if err != nil {
		return userPrincipal, groupPrincipals, "", err
	}

	logrus.Debugf("[Google OAuth] loginuser: Checking user's access to Rancher")
	allowed, err := g.userMGR.CheckAccess(config.AccessMode, config.AllowedPrincipalIDs, userPrincipal.Name, groupPrincipals)
	if err != nil {
		return userPrincipal, groupPrincipals, "", err
	}
	if !allowed {
		return userPrincipal, groupPrincipals, "", apierror.NewAPIError(validation.Unauthorized, "unauthorized")
	}

	// save entire oauthToken because it contains refresh_token and token expiry time
	// oauth2.TokenSource used in getDirectoryService uses all these fields to auto renew the access token (Ref: https://github.com/golang/oauth2/blob/aaccbc9213b0974828f81aaac109d194880e3014/oauth2.go#L235)
	oauthToken, err := json.Marshal(gOAuthToken)
	if err != nil {
		return userPrincipal, groupPrincipals, "", err
	}

	logrus.Debugf("[Google OAuth] loginuser: Returning principals and marshaled oauth token")
	return userPrincipal, groupPrincipals, string(oauthToken), nil
}

func (g *googleOauthProvider) SearchPrincipals(searchKey, principalType string, token accessor.TokenAccessor) ([]apiv3.Principal, error) {
	principalID := token.GetUserPrincipal().Name
	configName, _, _, err := common.SplitPrincipalID(principalID)
	if err != nil {
		return nil, err
	}

	var principals []apiv3.Principal
	config, err := g.getGoogleOAuthConfigCR(configName)
	if err != nil {
		return principals, err
	}

	storedOauthToken, err := g.tokenMGR.GetSecret(token.GetUserID(), configName, []accessor.TokenAccessor{token})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	logrus.Debugf("[Google OAuth] SearchPrincipals: Retrieved stored oauth token")
	adminSvc, err := g.getdirectoryServiceFromStoredToken(storedOauthToken, config)
	if err != nil {
		return principals, err
	}

	logrus.Debugf("[Google OAuth] SearchPrincipals: Initialized dir svc with stored oauth token")
	accounts, err := g.searchPrincipals(adminSvc, searchKey, principalType, config)
	if err != nil {
		return principals, err
	}
	for _, acc := range accounts {
		principals = append(principals, g.toPrincipal(acc.Type, acc, config.GetName(), token))
	}
	logrus.Debugf("[Google OAuth] SearchPrincipals: Returning principals")
	return principals, nil
}

func (g *googleOauthProvider) GetPrincipal(principalID string, token accessor.TokenAccessor) (apiv3.Principal, error) {
	configName, err := common.ConfigNameForPrincipalLookup(principalID, token)
	var principal apiv3.Principal
	if err != nil {
		return principal, err
	}
	config, err := g.getGoogleOAuthConfigCR(configName)
	if err != nil {
		return principal, err
	}

	storedOauthToken, err := g.tokenMGR.GetSecret(token.GetUserID(), configName, []accessor.TokenAccessor{token})
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return principal, err
		}
	}
	logrus.Debugf("[Google OAuth] GetPrincipal: Retrieved stored oauth token")
	adminSvc, err := g.getdirectoryServiceFromStoredToken(storedOauthToken, config)
	if err != nil {
		return principal, err
	}

	logrus.Debugf("[Google OAuth] GetPrincipal: Initialized dir svc with stored oauth token")
	externalID, principalType, err := getUIDFromPrincipalID(principalID)
	if err != nil {
		return principal, err
	}
	logrus.Debugf("[Google OAuth] GetPrincipal: Parsed principalID")
	switch principalType {
	case userType:
		user, err := adminSvc.Users.Get(externalID).Do()
		if err != nil {
			if config.ServiceAccountCredential == "" {
				// used client creds, try get again with viewType=domain_public
				var gErr *googleapi.Error
				if errors.As(err, &gErr) && gErr.Code == http.StatusForbidden {
					user, err = adminSvc.Users.Get(externalID).ViewType(domainPublicViewType).Do()
					if err != nil {
						return principal, wrapGoogleNonTransient(err)
					}
				} else {
					return principal, wrapGoogleNonTransient(err)
				}
			} else {
				return principal, wrapGoogleNonTransient(err)
			}
		}
		acc := Account{
			SubjectUniqueID: user.Id,
			Email:           user.PrimaryEmail,
			PictureURL:      user.ThumbnailPhotoUrl,
			Type:            userType,
		}
		if user.Name != nil {
			acc.Name = user.Name.FullName
			acc.GivenName = user.Name.GivenName
			acc.FamilyName = user.Name.FamilyName
		}
		return g.toPrincipal(userType, acc, configName, token), nil
	case groupType:
		group, err := adminSvc.Groups.Get(externalID).Do()
		if err != nil {
			if config.ServiceAccountCredential == "" {
				// used client creds, getting group for non-admin might fail with forbidden, if that's the case don't throw
				// error
				var gErr *googleapi.Error
				if errors.As(err, &gErr) && gErr.Code == http.StatusForbidden {
					return principal, nil
				}
			}
			return principal, wrapGoogleNonTransient(err)
		}
		return g.toPrincipal(groupType, Account{SubjectUniqueID: group.Id, Email: group.Email, Name: group.Name}, configName, token), nil
	default:
		return principal, fmt.Errorf("cannot get the google account due to invalid externalIDType %v", principalType)
	}
}

func (g *googleOauthProvider) LogoutAll(w http.ResponseWriter, r *http.Request, token accessor.TokenAccessor) error {
	return nil
}

func (g *googleOauthProvider) Logout(w http.ResponseWriter, r *http.Request, token accessor.TokenAccessor) error {
	return nil
}

func (g *googleOauthProvider) GetName() string {
	return ProviderName
}

func (g *googleOauthProvider) CustomizeSchema(schema *types.Schema) {
	schema.ActionHandler = g.actionHandler
	schema.Formatter = g.formatter
}

func (g *googleOauthProvider) TransformToAuthProvider(authConfig map[string]any) (map[string]any, error) {
	p := common.TransformToAuthProvider(authConfig)
	val, err := g.formGoogleOAuthRedirectURLFromMap(authConfig)
	if err != nil {
		return nil, err
	}
	p[publicclient.GoogleOAuthProviderFieldRedirectURL] = val
	return p, nil
}

func (g *googleOauthProvider) RefetchGroupPrincipals(principalID, secret string) ([]apiv3.Principal, error) {
	configName, _, _, err := common.SplitPrincipalID(principalID)
	if err != nil {
		return nil, err
	}
	config, err := g.getGoogleOAuthConfigCR(configName)
	if err != nil {
		return nil, err
	}

	adminSvc, err := g.getdirectoryServiceFromStoredToken(secret, config)
	if err != nil {
		return nil, err
	}
	logrus.Debugf("[Google OAuth] RefetchGroupPrincipals: Initialized dir svc with stored oauth token")
	externalID, _, err := getUIDFromPrincipalID(principalID)
	if err != nil {
		return nil, err
	}
	logrus.Debugf("[Google OAuth] GetPrincipal: Parsed principalID")
	groupPrincipals, err := g.getGroupsUserBelongsTo(adminSvc, externalID, config.Hostname, config)
	if err != nil {
		return nil, wrapGoogleNonTransient(err)
	}
	if !config.NestedGroupMembershipEnabled {
		return groupPrincipals, nil
	}
	nested, err := g.fetchParentGroups(config, groupPrincipals, adminSvc, config.Hostname)
	if err != nil {
		return nil, wrapGoogleNonTransient(err)
	}

	return nested, nil
}

func (g *googleOauthProvider) UsesUserSecrets() bool      { return true }
func (g *googleOauthProvider) CanRefreshPrincipals() bool { return true }

func (g *googleOauthProvider) CanAccessWithGroupProviders(userPrincipalID string, groupPrincipals []apiv3.Principal) (bool, error) {
	configName, _, _, err := common.SplitPrincipalID(userPrincipalID)
	if err != nil {
		return false, err
	}
	config, err := g.getGoogleOAuthConfigCR(configName)
	if err != nil {
		logrus.Errorf("Error fetching google OAuth config: %v", err)
		return false, err
	}

	allowed, err := g.userMGR.CheckAccess(config.AccessMode, config.AllowedPrincipalIDs, userPrincipalID, groupPrincipals)
	if err != nil {
		return false, err
	}

	return allowed, nil
}

func (g *googleOauthProvider) getGoogleOAuthConfigCR(configName string) (*apiv3.GoogleOauthConfig, error) {
	authConfigObj, err := g.authConfigs.ObjectClient().UnstructuredClient().Get(configName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to retrieve GoogleOAuthConfig, error: %v", err)
	}
	u, ok := authConfigObj.(runtime.Unstructured)
	if !ok {
		return nil, fmt.Errorf("failed to retrieve GoogleOAuthConfig, cannot read k8s Unstructured data")
	}
	storedGoogleOAuthConfigMap := u.UnstructuredContent()

	storedGoogleOAuthConfig := &apiv3.GoogleOauthConfig{}
	err = common.Decode(storedGoogleOAuthConfigMap, storedGoogleOAuthConfig)
	if err != nil {
		return nil, fmt.Errorf("unable to decode Google Oauth Config: %w", err)
	}

	if storedGoogleOAuthConfig.OauthCredential != "" {
		value, err := common.ReadFromSecret(g.secrets, storedGoogleOAuthConfig.OauthCredential, strings.ToLower(client.GoogleOauthConfigFieldOauthCredential))
		if err != nil {
			return nil, err
		}
		storedGoogleOAuthConfig.OauthCredential = value
	}

	if storedGoogleOAuthConfig.ServiceAccountCredential != "" {
		value, err := common.ReadFromSecret(g.secrets, storedGoogleOAuthConfig.ServiceAccountCredential, strings.ToLower(client.GoogleOauthConfigFieldServiceAccountCredential))
		if err != nil {
			return nil, err
		}
		storedGoogleOAuthConfig.ServiceAccountCredential = value
	}
	return storedGoogleOAuthConfig, nil
}

func (g *googleOauthProvider) saveGoogleOAuthConfigCR(config *apiv3.GoogleOauthConfig) error {
	getStoredMeta := func() (metav1.ObjectMeta, error) {
		storedGoogleOAuthConfig, err := g.getGoogleOAuthConfigCR(config.GetName())
		if err != nil {
			return metav1.ObjectMeta{}, err
		}
		return storedGoogleOAuthConfig.ObjectMeta, nil
	}

	storedMeta, err := getStoredMeta()
	if err != nil {
		return err
	}
	config.APIVersion = "management.cattle.io/v3"
	config.Kind = v3.AuthConfigGroupVersionKind.Kind
	config.Type = client.GoogleOauthConfigType
	config.ObjectMeta = storedMeta

	secretInfo := convert.ToString(config.OauthCredential)
	field := strings.ToLower(client.GoogleOauthConfigFieldOauthCredential)
	name, err := common.CreateOrUpdateSecrets(g.secrets, secretInfo, field, common.SecretNamePrefix(config.Name, config.Type))
	if err != nil {
		return err
	}
	config.OauthCredential = name

	if config.ServiceAccountCredential != "" {
		secretInfo = convert.ToString(config.ServiceAccountCredential)
		field = strings.ToLower(client.GoogleOauthConfigFieldServiceAccountCredential)
		name, err := common.CreateOrUpdateSecrets(g.secrets, secretInfo, field, common.SecretNamePrefix(config.Name, config.Type))
		if err != nil {
			return err
		}
		config.ServiceAccountCredential = name
	}

	return common.UpdateAuthConfig(g.authConfigs, config, &config.ObjectMeta, getStoredMeta)
}

func (g *googleOauthProvider) toPrincipal(principalType string, acct Account, configName string, token accessor.TokenAccessor) apiv3.Principal {
	displayName := acct.Name
	if displayName == "" {
		displayName = acct.Email
	}

	princ := apiv3.Principal{
		ObjectMeta:     metav1.ObjectMeta{Name: configName + "_" + principalType + "://" + acct.SubjectUniqueID},
		DisplayName:    displayName,
		LoginName:      acct.Email,
		Provider:       ProviderName,
		Me:             false,
		ProfilePicture: acct.PictureURL,
	}

	if principalType == userType {
		princ.PrincipalType = "user"
		if token != nil {
			princ.Me = common.SamePrincipal(token.GetUserPrincipal(), princ)
		}
	} else {
		princ.PrincipalType = "group"
		if token != nil {
			princ.MemberOf = g.userMGR.IsMemberOf(token, princ)
		}
	}
	return princ
}

func (g *googleOauthProvider) getDirectoryService(ctx context.Context, userEmail string, jsonCredentials []byte, accessTokenSource oauth2.TokenSource) (*admin.Service, error) {
	if userEmail != "" && len(jsonCredentials) > 0 {
		// oauth golang library performs all these steps: https://developers.google.com/identity/protocols/OAuth2ServiceAccount#jwt-auth
		// using JWTConfigFromJSON method
		config, err := google.JWTConfigFromJSON(jsonCredentials, admin.AdminDirectoryUserReadonlyScope, admin.AdminDirectoryGroupReadonlyScope)
		if err != nil {
			logrus.Errorf("[Google OAuth] error unmarshaling service account creds: %v", err)
			return nil, fmt.Errorf("invalid Service Account Credentials provided")
		}
		config.Subject = userEmail
		srv, err := admin.NewService(ctx, option.WithTokenSource(config.TokenSource(ctx)))
		if err != nil {
			logrus.Errorf("[Google OAuth] error generating tokenSource for service account creds: %v", err)
			return nil, fmt.Errorf("invalid Service Account Credentials provided")
		}
		return srv, nil
	}
	// client oauth creds are used
	srv, err := admin.NewService(ctx, option.WithTokenSource(accessTokenSource))
	if err != nil {
		return nil, err
	}
	return srv, nil
}

func (g *googleOauthProvider) GetUserExtraAttributes(userPrincipal apiv3.Principal) map[string][]string {
	return common.GetCommonUserExtraAttributes(userPrincipal)
}

// IsDisabledProvider checks if the Google auth provider is currently disabled in Rancher.
func (g *googleOauthProvider) IsDisabledProvider(configName string) (bool, error) {
	googleOauthConfig, err := g.getGoogleOAuthConfigCR(configName)
	if err != nil {
		return false, err
	}
	return !googleOauthConfig.Enabled, nil
}

func wrapGoogleNonTransient(err error) error {
	var gErr *googleapi.Error
	if errors.As(err, &gErr) && gErr.Code == http.StatusNotFound {
		return &common.NonTransientError{Err: err}
	}
	// invalid_grant means the per-user refresh token was revoked at Google
	// (user deleted in Workspace, OAuth consent withdrawn). The TokenSource
	// surfaces this when an API call drives a token refresh, so it can also
	// reach us wrapped inside a googleapi request error.
	var retrieveErr *oauth2.RetrieveError
	if errors.As(err, &retrieveErr) && retrieveErr.ErrorCode == "invalid_grant" {
		return &common.NonTransientError{Err: err}
	}
	return err
}
