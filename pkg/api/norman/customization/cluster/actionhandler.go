package cluster

import (
	"fmt"
	"net/http"

	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	v32 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/providers/common"
	"github.com/rancher/rancher/pkg/auth/requests"
	"github.com/rancher/rancher/pkg/auth/tokens"
	mgmtclient "github.com/rancher/rancher/pkg/client/generated/management/v3"
	"github.com/rancher/rancher/pkg/clustermanager"
	exttokenstore "github.com/rancher/rancher/pkg/ext/stores/tokens"
	v3 "github.com/rancher/rancher/pkg/generated/norman/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/kubeconfig"
	"github.com/rancher/rancher/pkg/norman/httperror"
	"github.com/rancher/rancher/pkg/norman/types"
	"github.com/rancher/rancher/pkg/user"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8suser "k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

type userManager interface {
	GetUser(r *http.Request) string
}

type tokenManager interface {
	EnsureToken(input user.TokenInput) (string, runtime.Object, error)
	EnsureClusterToken(clusterName string, input user.TokenInput) (string, runtime.Object, error)
}

// ActionHandler used for performing various cluster actions.
type ActionHandler struct {
	NodeLister     v3.NodeLister
	UserMgr        userManager
	TokenMgr       tokenManager
	ClusterManager *clustermanager.Manager
	AuthToken      requests.AuthTokenGetter
	ExtTokenStore  *exttokenstore.SystemStore
}

// ClusterActionHandler runs the handler for the provided cluster action in the given context.
func (a ActionHandler) ClusterActionHandler(actionName string, action *types.Action, apiContext *types.APIContext) error {
	switch actionName {
	case v32.ClusterActionGenerateKubeconfig:
		return a.GenerateKubeconfigActionHandler(actionName, action, apiContext)
	case v32.ClusterActionImportYaml:
		return a.ImportYamlHandler(actionName, action, apiContext)
	}
	return httperror.NewAPIError(httperror.NotFound, "not found")
}

// ensureClusterToken will create a new kubeconfig token for the user in the provided context with the default TTL.
func (a ActionHandler) ensureClusterToken(clusterID string, apiContext *types.APIContext) (string, error) {
	input, err := a.createTokenInput(apiContext)
	if err != nil {
		return "", err
	}

	tokenKey, _, err := a.TokenMgr.EnsureClusterToken(clusterID, input)
	if err != nil {
		return "", err
	}

	return tokenKey, nil
}

// ensureToken will create a new kubeconfig token for the user in the provided context with the default TTL.
func (a ActionHandler) ensureToken(apiContext *types.APIContext) (string, error) {
	input, err := a.createTokenInput(apiContext)
	if err != nil {
		return "", err
	}

	tokenKey, _, err := a.TokenMgr.EnsureToken(input)
	if err != nil {
		return "", err
	}

	return tokenKey, nil
}

// createTokenInput will create the input for a new kubeconfig token with the default TTL.
func (a ActionHandler) createTokenInput(apiContext *types.APIContext) (user.TokenInput, error) {
	userName := a.UserMgr.GetUser(apiContext.Request)
	tokenNamePrefix := fmt.Sprintf("kubeconfig-%s", userName)

	authToken, err := a.AuthToken.TokenFromRequest(apiContext.Request)
	if err != nil {
		return user.TokenInput{}, err
	}

	defaultTokenTTL, err := tokens.GetKubeconfigDefaultTokenTTLInMilliSeconds()
	if err != nil {
		return user.TokenInput{}, fmt.Errorf("failed to get default token TTL: %w", err)
	}

	return user.TokenInput{
		TokenName:     tokenNamePrefix,
		Description:   "Kubeconfig token",
		Kind:          "kubeconfig",
		UserName:      userName,
		TTL:           defaultTokenTTL,
		Randomize:     true,
		UserPrincipal: authToken.GetUserPrincipal(),
	}, nil
}

// execUser returns the requesting user and the AuthConfig that issued their
// token for the exec entry of a kubeconfig without a token.
func (a ActionHandler) execUser(apiContext *types.APIContext) (*kubeconfig.ExecUser, error) {
	authToken, err := a.AuthToken.TokenFromRequest(apiContext.Request)
	if err != nil {
		return nil, err
	}

	// Tokens that belong to no AuthConfig leave the CLI to ask for one.
	configName, _ := common.ConfigNameFromToken(authToken)

	return &kubeconfig.ExecUser{
		ID:         a.UserMgr.GetUser(apiContext.Request),
		ConfigName: configName,
	}, nil
}

// generateKubeConfigBearer is the core of generateKubeConfig providing the
// bearer token to place into the final clientcmdapi.Config
func (a ActionHandler) generateKubeConfigBearer(apiContext *types.APIContext) (string, error) {
	if a.ExtTokenStore == nil {
		return "", fmt.Errorf("ext token store is not configured")
	}

	authToken, err := a.AuthToken.TokenFromRequest(apiContext.Request)
	if err != nil {
		return "", fmt.Errorf("failed to get session token: %w", err)
	}

	defaultTokenTTL, err := tokens.GetKubeconfigDefaultTokenTTLInMilliSeconds()
	if err != nil {
		return "", fmt.Errorf("failed to get default token TTL: %w", err)
	}

	userID := a.UserMgr.GetUser(apiContext.Request)
	tokenName := authToken.GetFullName()

	// Create a proper ext token, commit it to kubernetes, and pass the
	// resulting bearer token on.
	//
	// The ability to set a custom generateName prefix (kubeconfig-<user>-...)
	// is lost for ext tokens. The ext token store internally forces the
	// prefix `token-`.

	kcToken := &ext.Token{
		Spec: ext.TokenSpec{
			UserID:      userID,
			Kind:        exttokenstore.KindKubeconfig,
			Description: "Kubeconfig token",
			TTL:         *defaultTokenTTL,
		},
	}

	// Note that `userinfo == nil` would have been ok as the argument is
	// only used when the token refers to a cluster by name, requiring a
	// permission check. Which is not the case here, we are asking for an
	// unscoped token. Still, providing an empty user, just in case.
	kcNewToken, err := a.ExtTokenStore.Create(
		// Make the auth token available to `Create`, via reference by
		// name, through a local [user.Info] interface implementation.
		// This enables `Create` to retrieve it and the principal
		// information it needs.
		request.WithUser(apiContext.Request.Context(), &k8suser.DefaultInfo{
			Extra: map[string][]string{common.ExtraRequestTokenID: {tokenName}},
		}),
		exttokenstore.GVR.GroupResource(),
		kcToken,
		&metav1.CreateOptions{},
		&k8suser.DefaultInfo{})
	if err != nil {
		return "", err
	}

	return kcNewToken.Status.BearerToken, nil
}

// generateKubeConfig is only used by ImportYamlHandler, to provide a cluster kube config
func (a ActionHandler) generateKubeConfig(apiContext *types.APIContext, cluster *mgmtclient.Cluster) (*clientcmdapi.Config, error) {
	bearer, err := a.generateKubeConfigBearer(apiContext)
	if err != nil {
		return nil, err
	}
	return a.ClusterManager.KubeConfig(cluster.ID, bearer), nil
}
