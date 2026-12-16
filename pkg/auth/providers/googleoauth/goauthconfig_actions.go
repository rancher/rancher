package googleoauth

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	apiv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/providers/common"
	client "github.com/rancher/rancher/pkg/client/generated/management/v3"
	"github.com/rancher/rancher/pkg/norman/httperror"
	"github.com/rancher/rancher/pkg/norman/types"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"k8s.io/client-go/util/retry"
)

func (g *googleOauthProvider) formatter(apiContext *types.APIContext, resource *types.RawResource) {
	common.AddCommonActions(apiContext, resource)
	resource.AddAction(apiContext, "configureTest")
	resource.AddAction(apiContext, "testAndApply")
}

func (g *googleOauthProvider) actionHandler(actionName string, action *types.Action, request *types.APIContext) error {
	handled, err := common.HandleCommonAction(actionName, action, request, ProviderName, g.authConfigs)
	if err != nil {
		return err
	}
	if handled {
		return nil
	}

	switch actionName {
	case "configureTest":
		return g.configureTest(request)
	case "testAndApply":
		return g.testAndApply(request)
	default:
		return httperror.NewAPIError(httperror.ActionNotAvailable, "")
	}
}

func (g *googleOauthProvider) configureTest(request *types.APIContext) error {
	goauthConfig := &apiv3.GoogleOauthConfig{}
	if err := json.NewDecoder(request.Request.Body).Decode(goauthConfig); err != nil {
		return httperror.NewAPIError(httperror.InvalidBodyContent,
			fmt.Sprintf("[Google OAuth] configureTest: Failed to parse body: %v", err))
	}

	redirectURL, err := g.formGoogleOAuthRedirectURL(goauthConfig)
	if err != nil {
		return httperror.NewAPIError(httperror.InvalidBodyContent,
			fmt.Sprintf("[Google OAuth] configureTest: Failed to form redirect URL with error: %v", err))
	}
	data := map[string]any{
		"redirectUrl": redirectURL,
		"type":        "googleOAuthConfigTestOutput",
	}
	request.WriteResponse(http.StatusOK, data)
	return nil
}

func (g *googleOauthProvider) testAndApply(request *types.APIContext) error {
	googleOAuthConfigApplyInput := &apiv3.GoogleOauthConfigApplyInput{}
	if err := json.NewDecoder(request.Request.Body).Decode(googleOAuthConfigApplyInput); err != nil {
		return httperror.NewAPIError(httperror.InvalidBodyContent,
			fmt.Sprintf("[Google OAuth] testAndApply: Failed to parse body: %v", err))
	}

	googleOAuthConfig := googleOAuthConfigApplyInput.GoogleOauthConfig
	// TODO: Fix this when we're receiving the configName
	configName := cmp.Or(googleOAuthConfigApplyInput.ConfigName, strings.ToLower(strings.TrimSuffix(googleOAuthConfigApplyInput.GoogleOauthConfig.AuthConfig.Type, "Config")))
	googleOAuthConfig.ObjectMeta.Name = configName

	googleLogin := &apiv3.GoogleOauthLogin{
		Code: googleOAuthConfigApplyInput.Code,
	}

	if googleOAuthConfig.OauthCredential != "" {
		value, err := common.ReadFromSecret(g.secrets, googleOAuthConfig.OauthCredential,
			strings.ToLower(client.GoogleOauthConfigFieldOauthCredential))
		if err != nil {
			return err
		}
		googleOAuthConfig.OauthCredential = value
	}

	if googleOAuthConfig.ServiceAccountCredential != "" {
		value, err := common.ReadFromSecret(g.secrets, googleOAuthConfig.ServiceAccountCredential,
			strings.ToLower(client.GoogleOauthConfigFieldServiceAccountCredential))
		if err != nil {
			return err
		}
		googleOAuthConfig.ServiceAccountCredential = value
	}

	// Call provider to testLogin
	userPrincipal, groupPrincipals, providerInfo, err := g.loginUser(request.Request.Context(), googleLogin, &googleOAuthConfig, true)
	if err != nil {
		if httperror.IsAPIError(err) {
			return err
		}
		return fmt.Errorf("[Google OAuth] testAndApply: server error while authenticating: %v", err)
	}
	// if this works, save google oauth CR adding enabled flag
	user, err := g.userMGR.SetPrincipalOnCurrentUser(request.Request, userPrincipal)
	if err != nil {
		return err
	}

	googleOAuthConfig.Enabled = googleOAuthConfigApplyInput.Enabled
	err = g.saveGoogleOAuthConfigCR(&googleOAuthConfig)
	if err != nil {
		return httperror.NewAPIError(httperror.ServerError, fmt.Sprintf("testAndApply: Failed to save google oauth config: %v", err))
	}

	userExtraInfo := g.GetUserExtraAttributes(userPrincipal)
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		return g.userMGR.UserAttributeCreateOrUpdate(user.Name, common.ConfigNameFromPrincipal(userPrincipal), groupPrincipals, userExtraInfo)
	}); err != nil {
		return httperror.NewAPIError(httperror.ServerError, fmt.Sprintf("Failed to create or update userAttribute: %v", err))
	}

	return g.tokenMGR.CreateTokenAndSetCookie(user.Name, userPrincipal, groupPrincipals, providerInfo, "Token via Google OAuth Configuration", request)

}

func (g *googleOauthProvider) formGoogleOAuthRedirectURL(goauthConfig *apiv3.GoogleOauthConfig) (string, error) {
	return g.getRedirectURL([]byte(goauthConfig.OauthCredential))
}

func (g *googleOauthProvider) formGoogleOAuthRedirectURLFromMap(config map[string]any) (string, error) {
	clientCreds, ok := config[client.GoogleOauthConfigFieldOauthCredential].(string)
	if !ok {
		return "", fmt.Errorf("[Google OAuth] formGoogleOAuthRedirectURLFromMap: no creds file present")
	}
	value, err := common.ReadFromSecret(g.secrets, clientCreds, strings.ToLower(client.GoogleOauthConfigFieldOauthCredential))
	if err != nil {
		return "", err
	}

	return g.getRedirectURL([]byte(value))
}

func (g *googleOauthProvider) getRedirectURL(configFile []byte) (string, error) {
	oauth2Config, err := google.ConfigFromJSON(configFile)
	if err != nil {
		return "", err
	}
	// Removing redirectURL from config because UI will set it
	oauth2Config.RedirectURL = ""
	// access type=offline and prompt=consent (approval force), return a refresh token
	// UI will generate and validate the state
	consentPageURL := oauth2Config.AuthCodeURL("", oauth2.AccessTypeOffline, oauth2.ApprovalForce)
	return consentPageURL, nil
}
