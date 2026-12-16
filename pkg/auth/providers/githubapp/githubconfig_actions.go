package githubapp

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
	"github.com/rancher/rancher/pkg/norman/types/convert"
	"k8s.io/client-go/util/retry"
)

func (g *Provider) formatter(apiContext *types.APIContext, resource *types.RawResource) {
	common.AddCommonActions(apiContext, resource)
	resource.AddAction(apiContext, "configureTest")
	resource.AddAction(apiContext, "testAndApply")
}

func (g *Provider) actionHandler(actionName string, action *types.Action, request *types.APIContext) error {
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

func (g *Provider) configureTest(request *types.APIContext) error {
	githubConfig := &apiv3.GithubConfig{}
	if err := json.NewDecoder(request.Request.Body).Decode(githubConfig); err != nil {
		return httperror.NewAPIError(httperror.InvalidBodyContent,
			fmt.Sprintf("Failed to parse body: %v", err))
	}
	redirectURL := formGithubRedirectURL(githubConfig)

	data := map[string]any{
		"redirectUrl": redirectURL,
		"type":        "githubConfigTestOutput",
	}

	request.WriteResponse(http.StatusOK, data)
	return nil
}

func formGithubRedirectURL(githubConfig *apiv3.GithubConfig) string {
	return githubRedirectURL(githubConfig.Hostname, githubConfig.ClientID, githubConfig.TLS)
}

func formGithubRedirectURLFromMap(config map[string]any) string {
	hostname, _ := config[client.GithubConfigFieldHostname].(string)
	clientID, _ := config[client.GithubConfigFieldClientID].(string)
	tls, _ := config[client.GithubConfigFieldTLS].(bool)

	requestHostname := convert.ToString(config[".host"])
	clientIDs := convert.ToMapInterface(config["hostnameToClientId"])

	if otherID, ok := clientIDs[requestHostname]; ok {
		clientID = convert.ToString(otherID)
	}
	return githubRedirectURL(hostname, clientID, tls)
}

func githubRedirectURL(hostname, clientID string, tls bool) string {
	redirect := ""
	if hostname != "" {
		scheme := "http://"
		if tls {
			scheme = "https://"
		}
		redirect = scheme + hostname
	} else {
		redirect = githubDefaultHostName
	}
	redirect = redirect + "/login/oauth/authorize?client_id=" + clientID
	return redirect
}

func (g *Provider) testAndApply(request *types.APIContext) error {
	githubAppConfigApplyInput := &apiv3.GithubAppConfigApplyInput{}
	if err := json.NewDecoder(request.Request.Body).Decode(githubAppConfigApplyInput); err != nil {
		return httperror.NewAPIError(httperror.InvalidBodyContent,
			fmt.Sprintf("Failed to parse body: %v", err))
	}
	githubAppConfig := githubAppConfigApplyInput.GithubConfig
	githubAppConfig.Name = applyConfigName(githubAppConfigApplyInput.ConfigName, githubAppConfig.Name)
	githubLogin := &apiv3.GithubLogin{
		Code: githubAppConfigApplyInput.Code,
	}

	if githubAppConfig.ClientSecret != "" {
		value, err := common.ReadFromSecret(g.secrets, githubAppConfig.ClientSecret,
			strings.ToLower(client.GithubConfigFieldClientSecret))
		if err != nil {
			return err
		}
		githubAppConfig.ClientSecret = value
	}

	// Call provider to testLogin
	userPrincipal, groupPrincipals, providerInfo, err := g.LoginUser("", githubLogin, &githubAppConfig, true)
	if err != nil {
		if httperror.IsAPIError(err) {
			return err
		}
		return fmt.Errorf("server error while authenticating: %w", err)
	}

	// if this works, save githubConfig CR adding enabled flag
	user, err := g.userManager.SetPrincipalOnCurrentUser(request.Request, userPrincipal)
	if err != nil {
		return err
	}

	githubAppConfig.Enabled = githubAppConfigApplyInput.Enabled
	err = g.saveGithubAppConfig(&githubAppConfig)
	if err != nil {
		return httperror.NewAPIError(httperror.ServerError, fmt.Sprintf("Failed to save github app config: %v", err))
	}

	userExtraInfo := g.GetUserExtraAttributes(userPrincipal)
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		return g.userManager.UserAttributeCreateOrUpdate(user.Name, common.ConfigNameFromPrincipal(userPrincipal), groupPrincipals, userExtraInfo)
	}); err != nil {
		return httperror.NewAPIError(httperror.ServerError, fmt.Sprintf("Failed to create or update userAttribute: %v", err))
	}

	return g.tokenMGR.CreateTokenAndSetCookie(user.Name, userPrincipal, groupPrincipals, providerInfo, "Token via Github Configuration", request)
}

// applyConfigName returns the name of the config to apply. Clients that don't
// send a configName fall back to the name in the config, and then to the
// default config for the provider.
func applyConfigName(inputConfigName, configName string) string {
	return cmp.Or(inputConfigName, configName, ProviderName)
}
