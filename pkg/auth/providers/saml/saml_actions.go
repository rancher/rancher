package saml

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"

	apiv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/providers/common"
	"github.com/rancher/rancher/pkg/norman/httperror"
	"github.com/rancher/rancher/pkg/norman/types"
	"github.com/sirupsen/logrus"
)

func (s *Provider) formatter(apiContext *types.APIContext, resource *types.RawResource) {
	common.AddCommonActions(apiContext, resource)
	resource.AddAction(apiContext, "testAndEnable")
}

func (s *Provider) actionHandler(actionName string, action *types.Action, request *types.APIContext) error {
	handled, err := common.HandleCommonAction(actionName, action, request, s.name, s.authConfigs)
	if err != nil {
		return err
	}
	if handled {
		return nil
	}

	switch actionName {
	case "testAndEnable":
		return s.testAndEnable(request)
	default:
		return httperror.NewAPIError(httperror.ActionNotAvailable, "")
	}
}

func (s *Provider) testAndEnable(request *types.APIContext) error {
	samlLogin := &apiv3.SamlConfigTestInput{}
	if err := json.NewDecoder(request.Request.Body).Decode(samlLogin); err != nil {
		return httperror.NewAPIError(httperror.InvalidBodyContent,
			fmt.Sprintf("SAML: Failed to parse body: %v", err))
	}

	// The action is performed on the AuthConfig resource being enabled.
	configName := cmp.Or(request.ID, s.name)
	samlConfig, err := s.getSamlConfig(configName)
	if err != nil {
		return err
	}

	logrus.Debug("SAML [testAndEnable]: Initializing SAML service provider")
	err = InitializeSamlServiceProvider(samlConfig, configName)
	if err != nil {
		return err
	}

	provider, ok := getSamlProvider(configName)
	if !ok {
		return fmt.Errorf("SAML [testAndEnable]: Provider %v not configured", configName)
	}

	logrus.Debugf("SAML [testAndEnable]: Setting clientState for SAML service provider %v", configName)

	finalRedirectURL, err := validateFinalRedirectURL(samlLogin.FinalRedirectURL, provider.serviceProvider.MetadataURL.String())
	if err != nil {
		logrus.Errorf("SAML: testAndEnable validating redirect URL: %v", err)
		return newInvalidURLError("failed to validate final redirection URL")
	}
	logrus.Debugf("SAML [testAndEnable]: Final redirect will be (%v)", finalRedirectURL)

	provider.clientState.SetPath(provider.serviceProvider.AcsURL.Path)
	provider.clientState.SetState(request.Response, request.Request, "Rancher_FinalRedirectURL", finalRedirectURL)
	provider.clientState.SetState(request.Response, request.Request, "Rancher_Action", testAndEnableAction)

	idpRedirectURL, err := provider.HandleSamlLogin(request.Response, request.Request, provider.userMGR.GetUser(request.Request))
	if err != nil {
		return err
	}
	logrus.Debugf("SAML [testAndEnable]: Redirecting to the identity provider login page at %v", idpRedirectURL)
	data := map[string]any{
		"idpRedirectUrl": idpRedirectURL,
		"type":           "samlConfigTestOutput",
	}

	request.WriteResponse(http.StatusOK, data)
	return nil
}
