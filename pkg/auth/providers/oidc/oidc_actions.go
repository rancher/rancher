package oidc

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/pkg/errors"
	apiv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/providers/common"
	client "github.com/rancher/rancher/pkg/client/generated/management/v3"
	"github.com/rancher/rancher/pkg/norman/api/handler"
	"github.com/rancher/rancher/pkg/norman/httperror"
	"github.com/rancher/rancher/pkg/norman/types"
	managementschema "github.com/rancher/rancher/pkg/schemas/management.cattle.io/v3"
	"github.com/sirupsen/logrus"
	"golang.org/x/oauth2"
	"k8s.io/client-go/util/retry"
)

const cognitoGroupsClaim = "cognito:groups"

func (o *OpenIDCProvider) Formatter(apiContext *types.APIContext, resource *types.RawResource) {
	common.AddCommonActions(apiContext, resource)
	resource.AddAction(apiContext, "configureTest")
	resource.AddAction(apiContext, "testAndApply")
}

func (o *OpenIDCProvider) ActionHandler(actionName string, action *types.Action, request *types.APIContext) error {
	handled, err := common.HandleCommonAction(actionName, action, request, o.Name, o.AuthConfigs)
	if err != nil {
		return err
	}
	if handled {
		return nil
	}

	switch actionName {
	case "configureTest":
		return o.ConfigureTest(request)
	case "testAndApply":
		return o.TestAndApply(request)
	default:
		return httperror.NewAPIError(httperror.ActionNotAvailable, "")
	}
}

func (o *OpenIDCProvider) ConfigureTest(request *types.APIContext) error {
	//verify body has all required fields
	input, err := handler.ParseAndValidateActionBody(request, request.Schemas.Schema(&managementschema.Version,
		o.Type))
	if err != nil {
		return err
	}

	pkceMethod := input[client.GenericOIDCConfigFieldPKCEMethod]
	if pkceMethod != "" {
		logrus.Debugf("OpenIDCProvider: PKCE enabled: %v", pkceMethod)
	}

	var pkceVerifier string
	if pkceMethod != "" {
		pkceVerifier = oauth2.GenerateVerifier()
		SetPKCEVerifier(request.Request, request.Response, pkceVerifier)
	}

	values := &orderedValues{}
	scopeValue, ok := input[client.GenericOIDCConfigFieldScopes]
	if ok {
		values.Add("scope", scopeValue.(string))
	}

	data := map[string]any{
		"redirectUrl": GetOIDCRedirectionURL(input, pkceVerifier, values),
		"type":        "OIDCTestOutput",
	}

	request.WriteResponse(http.StatusOK, data)

	return nil
}

// TestAndApply validates the correctness of the OIDC configuration
// provided in the request.
// If the verification succeed, creates a Token to access the provider.
// It returns an error in case of failure.
func (o *OpenIDCProvider) TestAndApply(request *types.APIContext) error {
	oidcConfigApplyInput := &apiv3.OIDCApplyInput{}

	if err := json.NewDecoder(request.Request.Body).Decode(oidcConfigApplyInput); err != nil {
		return httperror.NewAPIError(httperror.InvalidBodyContent,
			fmt.Sprintf("[generic oidc] testAndApply: failed to parse body: %v", err))
	}

	oidcConfig, oidcLogin := o.configFromApplyInput(oidcConfigApplyInput)

	if !validateScopes(oidcConfig.Scopes) {
		return fmt.Errorf("scopes are invalid: scopes must be space delimited and openid is a required scope. %s", oidcConfig.Scopes)
	}

	// encode url to ensure path is escaped properly
	// the issuer url is used to get all the other urls for the provider
	// so its the only one that needs encoded
	issuerURL, err := url.Parse(oidcConfig.Issuer)
	if err != nil {
		if httperror.IsAPIError(err) {
			return err
		}
		return errors.Wrap(err, "[generic oidc]: failed to parse the issuer URL while authenticating")
	}
	oidcConfig.Issuer = issuerURL.String()

	// call provider
	userPrincipal, groupPrincipals, providerToken, _, err := o.LoginUser(
		request.Response, request.Request,
		oidcLogin, &oidcConfig)
	if err != nil {
		if httperror.IsAPIError(err) {
			return err
		}
		return errors.Wrap(err, "[generic oidc]: server error while authenticating")
	}
	user, err := o.UserMGR.SetPrincipalOnCurrentUser(request.Request, userPrincipal)
	if err != nil {
		return err
	}

	err = o.saveOIDCConfig(&oidcConfig)
	if err != nil {
		return httperror.NewAPIError(httperror.ServerError, fmt.Sprintf("[generic oidc]: failed to save oidc config: %v", err))
	}

	userExtraInfo := o.GetUserExtraAttributes(userPrincipal)
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		return o.UserMGR.UserAttributeCreateOrUpdate(user.Name, common.ConfigNameFromPrincipal(userPrincipal), groupPrincipals, userExtraInfo)
	}); err != nil {
		return httperror.NewAPIError(httperror.ServerError, fmt.Sprintf("[generic oidc]: Failed to create or update userAttribute: %v", err))
	}

	return o.TokenMgr.CreateTokenAndSetCookie(user.Name, userPrincipal, groupPrincipals, providerToken, "Token via OIDC Configuration", request)
}

// configFromApplyInput returns the OIDCConfig to apply and the OIDCLogin to
// test it with from the testAndApply input.
func (o *OpenIDCProvider) configFromApplyInput(input *apiv3.OIDCApplyInput) (apiv3.OIDCConfig, *apiv3.OIDCLogin) {
	oidcConfig := input.OIDCConfig

	// Clients that predate multiple AuthConfigs per provider don't send a
	// configName, these configure the default AuthConfig for the provider.
	oidcConfig.Name = cmp.Or(input.ConfigName, oidcConfig.Name, o.Name)

	// set a default value for GroupSearchEnabled
	// in case user input is nil for some reasons.
	if oidcConfig.GroupSearchEnabled == nil {
		oidcConfig.GroupSearchEnabled = new(false)
	}
	// we need to set cognito:groups as GroupsClaim in order to be able to fetch groups from aws cognito
	if oidcConfig.Type == client.CognitoConfigType {
		oidcConfig.GroupsClaim = cognitoGroupsClaim
	}

	oidcLogin := &apiv3.OIDCLogin{
		GenericLogin: apiv3.GenericLogin{ConfigName: oidcConfig.Name},
		Code:         input.Code,
	}

	return oidcConfig, oidcLogin
}

// validateScopes returns true if there are no commas in the scopes string and openid is included as a scope.
// Otherwise, the scopes are invalid and we return false.
func validateScopes(input string) bool {
	if strings.Contains(input, ",") {
		return false
	}
	values := strings.Fields(input)
	return slices.Contains(values, "openid")
}
