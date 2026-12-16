package provider

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rancher/rancher/pkg/oidc/provider/session"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/golang-jwt/jwt/v5"
	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/providers/local"
	"github.com/rancher/rancher/pkg/auth/tokens"
	"github.com/rancher/rancher/pkg/auth/tokens/hashers"
	exttokenstore "github.com/rancher/rancher/pkg/ext/stores/tokens"
	"github.com/rancher/rancher/pkg/oidc/mocks"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	"golang.org/x/oauth2"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

func TestTokenEndpoint(t *testing.T) {
	ctrl := gomock.NewController(t)
	type mockParams struct {
		extTokenStore      *exttokenstore.SystemStore
		extSecrets         *fake.MockCacheInterface[*v1.Secret]
		extSecretsClient   *fake.MockControllerInterface[*v1.Secret, *v1.SecretList]
		tokenCache         *fake.MockNonNamespacedCacheInterface[*v3.Token]
		tokenClient        *fake.MockNonNamespacedClientInterface[*v3.Token, *v3.TokenList]
		secretCache        *fake.MockCacheInterface[*v1.Secret]
		oidcClientCache    *fake.MockNonNamespacedCacheInterface[*v3.OIDCClient]
		oidcClient         *fake.MockNonNamespacedClientInterface[*v3.OIDCClient, *v3.OIDCClientList]
		userLister         *fake.MockNonNamespacedCacheInterface[*v3.User]
		useAttributeLister *fake.MockNonNamespacedCacheInterface[*v3.UserAttribute]
		sessionClient      *mocks.MocksessionGetterRemover
		signingKeyGetter   *mocks.MocksigningKeyGetter
	}
	const (
		fakeCode                 = "code123"
		fakeClientID             = "client-id"
		fakeClientName           = "client-name"
		fakeClientSecret         = "client-secret"
		fakeCodeVerifier         = "code-verifier"
		fakeTokenName            = "token-name"
		fakeUserID               = "user-id"
		fakeAuthProvider         = "auth-provider"
		fakeUsername             = "username"
		fakeGroup                = "github-eu_team://10"
		fakeSigningKey           = "key"
		fakeClientSecretID       = "client-secret-1"
		fakeTokenLifespan        = 600
		fakeRefreshTokenLifespan = 3600
		fakeRedirectURI          = "https://example.com/callback"
	)

	fakeTokenValue := "this-is-a-test"
	fakeScopes := []any{"openid", "profile"}
	fakeScopesOfflineAccess := []any{"openid", "profile", "offline_access"}
	now := time.Now()
	fakeTime := func() time.Time {
		return now
	}
	var privateKey *rsa.PrivateKey
	fakeSession := &session.Session{
		ClientID:      fakeClientID,
		TokenName:     fakeTokenName,
		Scope:         []string{"openid", "profile"},
		CodeChallenge: oauth2.S256ChallengeFromVerifier(fakeCodeVerifier),
		RedirectURI:   fakeRedirectURI,
	}
	fakeExtSession := &session.Session{
		ClientID:      fakeClientID,
		TokenName:     "ext/" + fakeTokenName,
		Scope:         []string{"openid", "profile"},
		CodeChallenge: oauth2.S256ChallengeFromVerifier(fakeCodeVerifier),
		RedirectURI:   fakeRedirectURI,
	}
	fakeSessionOfflineAccess := &session.Session{
		ClientID:      fakeClientID,
		TokenName:     fakeTokenName,
		Scope:         []string{"openid", "profile", "offline_access"},
		CodeChallenge: oauth2.S256ChallengeFromVerifier(fakeCodeVerifier),
		RedirectURI:   fakeRedirectURI,
	}
	fakeExtSessionOfflineAccess := &session.Session{
		ClientID:      fakeClientID,
		TokenName:     "ext/" + fakeTokenName,
		Scope:         []string{"openid", "profile", "offline_access"},
		CodeChallenge: oauth2.S256ChallengeFromVerifier(fakeCodeVerifier),
		RedirectURI:   fakeRedirectURI,
	}
	fakeOIDCClient := &v3.OIDCClient{
		ObjectMeta: metav1.ObjectMeta{
			Name: fakeClientName,
		},
		Spec: v3.OIDCClientSpec{
			TokenExpirationSeconds:        fakeTokenLifespan,
			RefreshTokenExpirationSeconds: fakeRefreshTokenLifespan,
		},
		Status: v3.OIDCClientStatus{
			ClientID: fakeClientID,
		},
	}
	fakeToken := &v3.Token{
		ObjectMeta: metav1.ObjectMeta{
			Name: fakeTokenName,
		},
		UserPrincipal: v3.Principal{
			ObjectMeta: metav1.ObjectMeta{
				Name: "local://u-1234a",
			},
		},
		Token:   fakeTokenValue,
		UserID:  fakeUserID,
		Enabled: ptr.To(true),
	}
	// Tokens issued by non-local AuthConfigs, see registerTestAuthProviders.
	fakeGithubEUToken := newTestTokenWithPrincipal(fakeTokenName, fakeTokenValue, fakeUserID, "github-eu_user://1")
	fakeGithubEUToken.Enabled = ptr.To(true)
	fakeGithubOffToken := newTestTokenWithPrincipal(fakeTokenName, fakeTokenValue, fakeUserID, "github-off_user://1")
	fakeGithubOffToken.Enabled = ptr.To(true)
	fakeGithubMissingToken := newTestTokenWithPrincipal(fakeTokenName, fakeTokenValue, fakeUserID, "github-missing_user://1")
	fakeGithubMissingToken.Enabled = ptr.To(true)
	fakeGithubErrToken := newTestTokenWithPrincipal(fakeTokenName, fakeTokenValue, fakeUserID, "github-err_user://1")
	fakeGithubErrToken.Enabled = ptr.To(true)
	// A login token with no user principal, which belongs to no AuthConfig.
	// It isn't derived, so that it is refused for having no principal.
	fakeNoPrincipalToken := &v3.Token{
		ObjectMeta: metav1.ObjectMeta{
			Name: fakeTokenName,
		},
		Token:   fakeTokenValue,
		UserID:  fakeUserID,
		Enabled: ptr.To(true),
	}
	fakeUnparseablePrincipalToken := &v3.Token{
		ObjectMeta: metav1.ObjectMeta{
			Name: fakeTokenName,
		},
		Token:         fakeTokenValue,
		UserID:        fakeUserID,
		UserPrincipal: v3.Principal{ObjectMeta: metav1.ObjectMeta{Name: "not-a-principal"}},
		Enabled:       ptr.To(true),
	}
	// A derived token with a user principal, like the ones Rancher issues for
	// the cluster autoscaler.
	fakeDerivedToken := fakeToken.DeepCopy()
	fakeDerivedToken.IsDerived = true
	fakeDerivedToken.Labels = map[string]string{tokens.TokenKindLabel: "autoscaler"}
	fakeExpiredToken := &v3.Token{
		ObjectMeta: metav1.ObjectMeta{
			Name: fakeTokenName,
			CreationTimestamp: metav1.Time{
				Time: time.Unix(10, 0),
			},
		},
		UserPrincipal: v3.Principal{
			ObjectMeta: metav1.ObjectMeta{
				Name: "local://u-1234a",
			},
		},
		Token:     fakeTokenValue,
		UserID:    fakeUserID,
		Enabled:   ptr.To(true),
		TTLMillis: 1,
	}
	fakeUnrelatedToken := &v3.Token{
		ObjectMeta: metav1.ObjectMeta{
			Name: "unrelated-token-name",
		},
		UserID:  fakeUserID,
		Enabled: ptr.To(true),
	}
	fakePrincipal := ext.TokenPrincipal{
		Name:        "local://u-1234a",
		Provider:    fakeAuthProvider,
		DisplayName: "myself",
		LoginName:   "hello",
	}
	fakePrincipalBytes, _ := json.Marshal(fakePrincipal)
	fakeTokenHash, _ := hashers.GetHasher().CreateHash(fakeTokenValue)
	fakeSecret := v1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			CreationTimestamp: metav1.NewTime(time.Now()), // required for ex token expiration check
			Name:              fakeTokenName,
			Labels: map[string]string{
				exttokenstore.UserIDLabel:     fakeUserID,
				exttokenstore.SecretKindLabel: exttokenstore.SecretKindLabelValue,
			},
			UID: "bombastic",
		},
		Data: map[string][]byte{
			exttokenstore.FieldDescription:    []byte(""),
			exttokenstore.FieldEnabled:        []byte("true"),
			exttokenstore.FieldHash:           []byte(fakeTokenHash),
			exttokenstore.FieldKind:           []byte(exttokenstore.KindSession),
			exttokenstore.FieldLastUpdateTime: []byte("13:00:05"),
			exttokenstore.FieldPrincipal:      fakePrincipalBytes,
			exttokenstore.FieldTTL:            []byte("4000"),
			exttokenstore.FieldUID:            []byte("2905498-kafld-lkad"),
			exttokenstore.FieldUserID:         []byte(fakeUserID),
		},
	}
	// An ext token that isn't a login token, e.g. an API key.
	fakeDerivedSecret := fakeSecret.DeepCopy()
	fakeDerivedSecret.Data[exttokenstore.FieldKind] = []byte("")
	fakeExpiredSecret := v1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			CreationTimestamp: metav1.NewTime(time.Now().Add(-2 * time.Hour)), // required for ex token expiration check
			Name:              fakeTokenName,
			Labels: map[string]string{
				exttokenstore.UserIDLabel:     fakeUserID,
				exttokenstore.SecretKindLabel: exttokenstore.SecretKindLabelValue,
			},
			UID: "bombastic",
		},
		Data: map[string][]byte{
			exttokenstore.FieldDescription:    []byte(""),
			exttokenstore.FieldEnabled:        []byte("true"),
			exttokenstore.FieldHash:           []byte(fakeTokenHash),
			exttokenstore.FieldKind:           []byte(exttokenstore.KindSession),
			exttokenstore.FieldLastUpdateTime: []byte("13:00:05"),
			exttokenstore.FieldPrincipal:      fakePrincipalBytes,
			exttokenstore.FieldTTL:            []byte("60"),
			exttokenstore.FieldUID:            []byte("2905498-kafld-lkad"),
			exttokenstore.FieldUserID:         []byte(fakeUserID),
		},
	}
	fakeUser := &v3.User{
		DisplayName: fakeUsername,
		Enabled:     ptr.To(true),
	}
	fakeUserAttributes := &v3.UserAttribute{
		GroupPrincipals: map[string]v3.Principals{
			"github-eu": {
				Items: []v3.Principal{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: fakeGroup,
						},
					},
				},
			},
		},
	}
	fakeTokenList := []*v3.Token{fakeToken}
	fakeTokenExpiredList := []*v3.Token{fakeExpiredToken}
	fakeSecretList := []*v1.Secret{&fakeSecret}
	fakeSecretExpiredList := []*v1.Secret{&fakeExpiredSecret}
	hash := sha256.Sum256([]byte(fakeTokenName))
	rancherTokenHash := hex.EncodeToString(hash[:])
	fakeRefreshToken := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"aud":                []string{fakeClientID},
		"exp":                now.Add(10 * time.Hour).Unix(),
		"iat":                now.Unix(),
		"sub":                fakeUserID,
		"rancher_token_hash": rancherTokenHash,
		"scope":              fakeScopesOfflineAccess,
	})
	fakeRefreshToken.Header["kid"] = fakeSigningKey
	privateKey, _ = rsa.GenerateKey(rand.Reader, 2048)
	fakeRefreshTokenString, _ := fakeRefreshToken.SignedString(privateKey)
	fakeClientk8sSecret := &v1.Secret{
		Data: map[string][]byte{
			fakeClientSecretID: []byte(fakeClientSecret),
		},
	}
	clientSecretIDPatch, _ := json.Marshal([]exttokenstore.JsonPatch{{
		Op:   "add",
		Path: "/metadata/annotations",
		Value: map[string]string{
			"cattle.io.oidc-client-secret-used-" + fakeClientSecretID: fmt.Sprintf("%d", fakeTime().Unix()),
		},
	}})
	tokenPatch, _ := json.Marshal([]exttokenstore.JsonPatch{{
		Op:   "add",
		Path: "/metadata/labels",
		Value: map[string]string{
			"cattle.io.oidc-client-" + fakeClientName: "true",
		},
	}})
	tokenPatchExt, _ := json.Marshal([]exttokenstore.JsonPatch{{
		Op:    "add",
		Path:  "/metadata/labels/cattle.io.oidc-client-" + fakeClientName,
		Value: "true",
	}})
	tests := map[string]struct {
		req                    func() *http.Request
		mockSetup              func(mockParams)
		wantIdTokenClaims      *jwt.MapClaims
		wantAccessTokenClaims  *jwt.MapClaims
		wantRefreshTokenClaims *jwt.MapClaims
		wantExpiresIn          *int64
		wantError              string
		wantStatus             int
		wantHeaders            map[string]string
	}{
		"authorization_code returns an id_token and access_token": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeToken, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"name":          fakeUsername,
				"sub":           fakeUserID,
				"auth_provider": local.Name,
				"config_name":   "local",
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       fakeScopes,
				"token":       fakeToken.Name,
				"token_kind":  "v3",
				"config_name": "local",
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
		"authorization_code is refused for a token with no principal": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeNoPrincipalToken, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantError:  `{"error":"access_denied","error_description":"token can't be used to log in to OIDC clients"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code is refused for a derived token": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeDerivedToken, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantError:  `{"error":"access_denied","error_description":"token can't be used to log in to OIDC clients"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code is refused for a derived ext token": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeExtSession, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.extSecrets.EXPECT().Get(exttokenstore.TokenNamespace, fakeTokenName).Return(fakeDerivedSecret, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantError:  `{"error":"access_denied","error_description":"token can't be used to log in to OIDC clients"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code is refused for a token whose principal can't be parsed": {
			// The token isn't treated as one with no principal, which would
			// fall back to the local config.
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeUnparseablePrincipalToken, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantError:  `{"error":"access_denied","error_description":"parsing auth provider: invalid principal: not-a-principal"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code returns an id_token and access_token, ext token, slow path, no ext/ prefix": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(nil, errors.NewNotFound(schema.GroupResource{}, "token not found"))
				m.extSecrets.EXPECT().Get(exttokenstore.TokenNamespace, fakeTokenName).Return(&fakeSecret, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"name":          fakeUsername,
				"sub":           fakeUserID,
				"auth_provider": local.Name,
				"config_name":   "local",
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       fakeScopes,
				"token":       fakeToken.Name,
				"token_kind":  "ext",
				"config_name": "local",
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
		"authorization_code returns an id_token and access_token, ext token, slow path, no ext/ prefix, offline access": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSessionOfflineAccess, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(nil, errors.NewNotFound(schema.GroupResource{}, "token not found"))
				m.extSecrets.EXPECT().Get(exttokenstore.TokenNamespace, fakeTokenName).Return(&fakeSecret, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
				m.extSecretsClient.EXPECT().Patch(exttokenstore.TokenNamespace, fakeTokenName, types.JSONPatchType, tokenPatchExt).
					Return(&fakeSecret, nil)
			},
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"name":          fakeUsername,
				"sub":           fakeUserID,
				"auth_provider": local.Name,
				"config_name":   "local",
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       fakeScopesOfflineAccess,
				"token":       fakeToken.Name,
				"token_kind":  "ext",
				"config_name": "local",
			},
			wantRefreshTokenClaims: &jwt.MapClaims{
				"aud":                []any{fakeClientID},
				"exp":                float64(fakeTime().Add(fakeRefreshTokenLifespan * time.Second).Unix()),
				"iat":                float64(fakeTime().Unix()),
				"sub":                fakeUserID,
				"scope":              []any{"openid", "profile", "offline_access"},
				"rancher_token_hash": rancherTokenHash,
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
		"authorization_code returns an id_token and access_token, ext token, fast path, ext/ prefix": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeExtSession, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.extSecrets.EXPECT().Get(exttokenstore.TokenNamespace, fakeTokenName).Return(&fakeSecret, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"name":          fakeUsername,
				"sub":           fakeUserID,
				"auth_provider": local.Name,
				"config_name":   "local",
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       fakeScopes,
				"token":       fakeToken.Name,
				"token_kind":  "ext",
				"config_name": "local",
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
		"authorization_code fails for an invalid code": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(nil, errors.NewNotFound(schema.GroupResource{}, "secret not found"))
			},
			wantError:  `{"error":"invalid_request","error_description":"invalid code"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code returns an id_token and access_token, ext token, fast path, ext/ prefix, offline access": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s",
					base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeExtSessionOfflineAccess, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).
					Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.extSecrets.EXPECT().Get(exttokenstore.TokenNamespace, fakeTokenName).Return(&fakeSecret, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
				m.extSecretsClient.EXPECT().Patch(exttokenstore.TokenNamespace, fakeTokenName, types.JSONPatchType, tokenPatchExt).
					Return(&fakeSecret, nil)
			},
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"name":          fakeUsername,
				"sub":           fakeUserID,
				"auth_provider": local.Name,
				"config_name":   "local",
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       fakeScopesOfflineAccess,
				"token":       fakeToken.Name,
				"token_kind":  "ext",
				"config_name": "local",
			},
			wantRefreshTokenClaims: &jwt.MapClaims{
				"aud":                []any{fakeClientID},
				"exp":                float64(fakeTime().Add(fakeRefreshTokenLifespan * time.Second).Unix()),
				"iat":                float64(fakeTime().Unix()),
				"sub":                fakeUserID,
				"scope":              []any{"openid", "profile", "offline_access"},
				"rancher_token_hash": rancherTokenHash,
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
		"authorization_code fails for an invalid client secret": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(&v1.Secret{
					Data: map[string][]byte{
						fakeClientSecretID: []byte("invalid"),
					},
				}, nil)
			},
			wantError:  `{"error":"invalid_request","error_description":"invalid client_secret"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code fails for an invalid code verifier (PKCE)": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(&session.Session{
					ClientID:      fakeClientID,
					TokenName:     fakeTokenName,
					Scope:         []string{"openid", "profile"},
					CodeChallenge: "invalid",
					RedirectURI:   fakeRedirectURI,
				}, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantError:  `{"error":"invalid_request","error_description":"failed to verify PKCE code challenge"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code fails when redirect_uri does not match another registered session redirect_uri": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", "http://127.0.0.1:1111/callback")
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(&session.Session{
					ClientID:      fakeClientID,
					TokenName:     fakeTokenName,
					Scope:         []string{"openid", "profile"},
					CodeChallenge: oauth2.S256ChallengeFromVerifier(fakeCodeVerifier),
					RedirectURI:   "http://127.0.0.1:53712/callback",
				}, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantError:  `{"error":"invalid_grant","error_description":"invalid redirect_uri"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code fails when redirect_uri is missing": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantError:  `{"error":"invalid_grant","error_description":"invalid redirect_uri"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code fails when session has empty redirect_uri": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(&session.Session{
					ClientID:      fakeClientID,
					TokenName:     fakeTokenName,
					Scope:         []string{"openid", "profile"},
					CodeChallenge: oauth2.S256ChallengeFromVerifier(fakeCodeVerifier),
				}, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantError:  `{"error":"invalid_grant","error_description":"invalid redirect_uri"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code fails for a disabled token": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(&v3.Token{
					ObjectMeta: metav1.ObjectMeta{
						Name: fakeTokenName,
					},
					UserID:  fakeUserID,
					Enabled: ptr.To(false),
				}, nil)

			},
			wantError:  `{"error":"access_denied","error_description":"Rancher token is disabled"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code fails for a disabled ext token": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(nil, errors.NewNotFound(schema.GroupResource{}, "token not found"))
				disabledSecret := fakeSecret.DeepCopy()
				disabledSecret.Data[exttokenstore.FieldEnabled] = []byte("false")
				m.extSecrets.EXPECT().
					Get(exttokenstore.TokenNamespace, fakeTokenName).
					Return(disabledSecret, nil)
			},
			wantError:  `{"error":"access_denied","error_description":"Rancher token is disabled"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code fails for a disabled user": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeToken, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(&v3.User{
					DisplayName: fakeUsername,
					Enabled:     ptr.To(false),
				}, nil)

			},
			wantError:  `{"error":"access_denied","error_description":"user is disabled"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code is refused for a system user": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeToken, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(&v3.User{
					DisplayName:  fakeUsername,
					Enabled:      ptr.To(true),
					PrincipalIDs: []string{"system://c-1", "local://" + fakeUserID},
				}, nil)
			},
			wantError:  `{"error":"access_denied","error_description":"token can't be used to log in to OIDC clients"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code returns an id_token and access_token for a token issued by an enabled non-local AuthConfig": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeGithubEUToken, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			// config_name holds the AuthConfig name "github-eu". The deprecated auth_provider claim,
			// kept only in the id_token, holds the provider name.
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"name":          fakeUsername,
				"sub":           fakeUserID,
				"auth_provider": "github",
				"config_name":   "github-eu",
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       fakeScopes,
				"token":       fakeGithubEUToken.Name,
				"token_kind":  "v3",
				"config_name": "github-eu",
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
		"authorization_code fails for a token issued by an AuthConfig that doesn't exist": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
				// The token is otherwise valid, the user must not be looked up.
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeGithubMissingToken, nil)
			},
			wantError:  `{"error":"server_error","error_description":"can't check if auth provider is disabled: getting auth config 'github-missing': authconfigs.management.cattle.io \"github-missing\" not found"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code fails for a token issued by a disabled AuthConfig": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
				// The token is otherwise valid, the user must not be looked up.
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeGithubOffToken, nil)
			},
			wantError:  `{"error":"access_denied","error_description":"auth provider is disabled"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code fails for a token issued by an AuthConfig that can't be checked": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
				// The token is otherwise valid, the user must not be looked up.
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeGithubErrToken, nil)
			},
			wantError:  `{"error":"server_error","error_description":"can't check if auth provider is disabled: can't get auth config"}`,
			wantStatus: http.StatusBadRequest,
		},
		"authorization_code returns a refresh_token when offline_token scope is provided": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSessionOfflineAccess, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeToken, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.tokenClient.EXPECT().Patch(fakeTokenName, types.JSONPatchType, tokenPatch).Return(fakeToken, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"name":          fakeUsername,
				"sub":           fakeUserID,
				"auth_provider": local.Name,
				"config_name":   "local",
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       fakeScopesOfflineAccess,
				"token":       fakeToken.Name,
				"token_kind":  "v3",
				"config_name": "local",
			},
			wantRefreshTokenClaims: &jwt.MapClaims{
				"aud":                []any{fakeClientID},
				"exp":                float64(fakeTime().Add(fakeRefreshTokenLifespan * time.Second).Unix()),
				"iat":                float64(fakeTime().Unix()),
				"sub":                fakeUserID,
				"scope":              fakeScopesOfflineAccess,
				"rancher_token_hash": rancherTokenHash,
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
		"refresh_token returns new refresh token": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "refresh_token")
				data.Set("refresh_token", fakeRefreshTokenString)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().List(labels.SelectorFromSet(map[string]string{
					tokens.UserIDLabel: fakeUserID,
				})).Return(fakeTokenList, nil)
				m.tokenClient.EXPECT().Patch(fakeTokenName, types.JSONPatchType, tokenPatch).Return(fakeToken, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
				m.signingKeyGetter.EXPECT().GetPublicKey(fakeSigningKey).Return(&privateKey.PublicKey, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"name":          fakeUsername,
				"sub":           fakeUserID,
				"auth_provider": local.Name,
				"config_name":   "local",
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       fakeScopesOfflineAccess,
				"token":       fakeToken.Name,
				"token_kind":  "v3",
				"config_name": "local",
			},
			wantRefreshTokenClaims: &jwt.MapClaims{
				"aud":                []any{fakeClientID},
				"exp":                float64(fakeTime().Add(fakeRefreshTokenLifespan * time.Second).Unix()),
				"iat":                float64(fakeTime().Unix()),
				"sub":                fakeUserID,
				"scope":              fakeScopesOfflineAccess,
				"rancher_token_hash": rancherTokenHash,
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
		"refresh_token returns new refresh token, ext token": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "refresh_token")
				data.Set("refresh_token", fakeRefreshTokenString)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().List(labels.SelectorFromSet(map[string]string{
					tokens.UserIDLabel: fakeUserID,
				})).Return([]*v3.Token{}, nil)
				m.extSecrets.EXPECT().List(exttokenstore.TokenNamespace, labels.SelectorFromSet(map[string]string{
					exttokenstore.UserIDLabel: fakeUserID,
				})).Return(fakeSecretList, nil)
				m.extSecretsClient.EXPECT().Patch(exttokenstore.TokenNamespace, fakeTokenName, types.JSONPatchType, tokenPatchExt).Return(&fakeSecret, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
				m.signingKeyGetter.EXPECT().GetPublicKey(fakeSigningKey).Return(&privateKey.PublicKey, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"name":          fakeUsername,
				"sub":           fakeUserID,
				"auth_provider": local.Name,
				"config_name":   "local",
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       fakeScopesOfflineAccess,
				"token":       fakeToken.Name,
				"token_kind":  "ext",
				"config_name": "local",
			},
			wantRefreshTokenClaims: &jwt.MapClaims{
				"aud":                []any{fakeClientID},
				"exp":                float64(fakeTime().Add(fakeRefreshTokenLifespan * time.Second).Unix()),
				"iat":                float64(fakeTime().Unix()),
				"sub":                fakeUserID,
				"scope":              fakeScopesOfflineAccess,
				"rancher_token_hash": rancherTokenHash,
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
		"refresh_token returns new refresh token, ext token when user also has unrelated legacy token(s)": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "refresh_token")
				data.Set("refresh_token", fakeRefreshTokenString)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				// user has legacy tokens, but none of them match the refresh token hash (which was minted for an ext token)
				m.tokenCache.EXPECT().List(labels.SelectorFromSet(map[string]string{
					tokens.UserIDLabel: fakeUserID,
				})).Return([]*v3.Token{fakeUnrelatedToken}, nil)
				m.extSecrets.EXPECT().List(exttokenstore.TokenNamespace, labels.SelectorFromSet(map[string]string{
					exttokenstore.UserIDLabel: fakeUserID,
				})).Return(fakeSecretList, nil)
				m.extSecretsClient.EXPECT().Patch(exttokenstore.TokenNamespace, fakeTokenName, types.JSONPatchType, tokenPatchExt).Return(&fakeSecret, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
				m.signingKeyGetter.EXPECT().GetPublicKey(fakeSigningKey).Return(&privateKey.PublicKey, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"name":          fakeUsername,
				"sub":           fakeUserID,
				"auth_provider": local.Name,
				"config_name":   "local",
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       fakeScopesOfflineAccess,
				"token":       fakeToken.Name,
				"token_kind":  "ext",
				"config_name": "local",
			},
			wantRefreshTokenClaims: &jwt.MapClaims{
				"aud":                []any{fakeClientID},
				"exp":                float64(fakeTime().Add(fakeRefreshTokenLifespan * time.Second).Unix()),
				"iat":                float64(fakeTime().Unix()),
				"sub":                fakeUserID,
				"scope":              fakeScopesOfflineAccess,
				"rancher_token_hash": rancherTokenHash,
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
		"refresh_token fails to validate signature": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "refresh_token")
				data.Set("refresh_token", fakeRefreshTokenString)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				anotherKey, _ := rsa.GenerateKey(rand.Reader, 2048)
				m.signingKeyGetter.EXPECT().GetPublicKey(fakeSigningKey).Return(&anotherKey.PublicKey, nil)
			},
			wantError:  `{"error":"server_error","error_description":"failed to parse refresh token: token signature is invalid: crypto/rsa: verification error"}`,
			wantStatus: http.StatusBadRequest,
		},
		"refresh_token fails when the associated Rancher token is no longer present": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "refresh_token")
				data.Set("refresh_token", fakeRefreshTokenString)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.signingKeyGetter.EXPECT().GetPublicKey(fakeSigningKey).Return(&privateKey.PublicKey, nil)
				m.tokenCache.EXPECT().List(labels.SelectorFromSet(map[string]string{
					tokens.UserIDLabel: fakeUserID,
				})).Return([]*v3.Token{}, nil)
				m.extSecrets.EXPECT().List(exttokenstore.TokenNamespace, labels.SelectorFromSet(map[string]string{
					exttokenstore.UserIDLabel: fakeUserID,
				})).Return([]*v1.Secret{}, nil)
			},
			wantError:  `{"error":"access_denied","error_description":"Rancher token no longer present."}`,
			wantStatus: http.StatusBadRequest,
		},
		"refresh_token fails when the associated Rancher token has expired": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "refresh_token")
				data.Set("refresh_token", fakeRefreshTokenString)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().List(labels.SelectorFromSet(map[string]string{
					tokens.UserIDLabel: fakeUserID,
				})).Return(fakeTokenExpiredList, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.signingKeyGetter.EXPECT().GetPublicKey(fakeSigningKey).Return(&privateKey.PublicKey, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantError:  `{"error":"access_denied","error_description":"Rancher token has expired"}`,
			wantStatus: http.StatusBadRequest,
		},
		"refresh_token fails when the associated ext token has expired": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "refresh_token")
				data.Set("refresh_token", fakeRefreshTokenString)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().List(labels.SelectorFromSet(map[string]string{
					tokens.UserIDLabel: fakeUserID,
				})).Return([]*v3.Token{}, nil)
				m.extSecrets.EXPECT().List(exttokenstore.TokenNamespace, labels.SelectorFromSet(map[string]string{
					exttokenstore.UserIDLabel: fakeUserID,
				})).Return(fakeSecretExpiredList, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.signingKeyGetter.EXPECT().GetPublicKey(fakeSigningKey).Return(&privateKey.PublicKey, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantError:  `{"error":"access_denied","error_description":"Rancher token has expired"}`,
			wantStatus: http.StatusBadRequest,
		},
		"refresh_token fails when the OIDC client doesn't exist": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "refresh_token")
				data.Set("refresh_token", fakeRefreshTokenString)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.signingKeyGetter.EXPECT().GetPublicKey(fakeSigningKey).Return(&privateKey.PublicKey, nil)
				m.tokenCache.EXPECT().List(labels.SelectorFromSet(map[string]string{
					tokens.UserIDLabel: fakeUserID,
				})).Return(fakeTokenList, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{}, nil)
			},
			wantError:  `{"error":"server_error","error_description":"failed to get oidc client: no OIDC clients found"}`,
			wantStatus: http.StatusBadRequest,
		},
		"refresh_token fails when it is expired": {
			req: func() *http.Request {
				refreshTokenExpired := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
					"aud":                []string{fakeClientID},
					"exp":                time.Unix(0, 0).Unix(),
					"iat":                now.Unix(),
					"sub":                fakeUserID,
					"rancher_token_hash": rancherTokenHash,
					"scope":              fakeScopesOfflineAccess,
				})
				refreshTokenExpired.Header["kid"] = fakeSigningKey
				refreshTokenExpiredString, _ := refreshTokenExpired.SignedString(privateKey)

				data := url.Values{}
				data.Set("grant_type", "refresh_token")
				data.Set("refresh_token", refreshTokenExpiredString)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.signingKeyGetter.EXPECT().GetPublicKey(fakeSigningKey).Return(&privateKey.PublicKey, nil)
			},
			wantError:  `{"error":"server_error","error_description":"failed to parse refresh token: token has invalid claims: token is expired"}`,
			wantStatus: http.StatusBadRequest,
		},
		"token endpoint sets cache-control headers": {
			// https://openid.net/specs/openid-connect-core-1_0.html#rfc.section.3.1.3.3
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))
				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeToken, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantHeaders: map[string]string{
				"Cache-Control": "no-store",
				"Pragma":        "no-cache",
			},
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"name":          fakeUsername,
				"sub":           fakeUserID,
				"auth_provider": local.Name,
				"config_name":   "local",
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       fakeScopes,
				"token":       fakeToken.Name,
				"token_kind":  "v3",
				"config_name": "local",
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
		"authorization_code does not return an id token if the openid scope is not provided": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				fakeSession := &session.Session{
					ClientID:      fakeClientID,
					TokenName:     fakeTokenName,
					Scope:         []string{"profile", "offline_access", "testing:scope"},
					CodeChallenge: oauth2.S256ChallengeFromVerifier(fakeCodeVerifier),
					RedirectURI:   fakeRedirectURI,
				}
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeToken, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.tokenClient.EXPECT().Patch(fakeTokenName, types.JSONPatchType, tokenPatch).Return(fakeToken, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       []any{"profile", "offline_access", "testing:scope"},
				"token":       fakeToken.Name,
				"token_kind":  "v3",
				"config_name": "local",
			},
			wantRefreshTokenClaims: &jwt.MapClaims{
				"aud":                []any{fakeClientID},
				"exp":                float64(fakeTime().Add(fakeRefreshTokenLifespan * time.Second).Unix()),
				"iat":                float64(fakeTime().Unix()),
				"sub":                fakeUserID,
				"scope":              []any{"profile", "offline_access", "testing:scope"},
				"rancher_token_hash": rancherTokenHash,
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
		"authorization_code id_token does not include groups when no groups scope is requested": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(&session.Session{
					ClientID:      fakeClientID,
					TokenName:     fakeTokenName,
					Scope:         []string{"openid"},
					CodeChallenge: oauth2.S256ChallengeFromVerifier(fakeCodeVerifier),
					RedirectURI:   fakeRedirectURI,
				}, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeToken, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				// User has groups — they must not appear in the ID token without an explicit scope.
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
			},
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"sub":           fakeUserID,
				"auth_provider": local.Name,
				"config_name":   "local",
				// "name" is absent — profile scope was not requested.
				// "groups" must be absent — groups scope was not requested.
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       []any{"openid"},
				"token":       fakeToken.Name,
				"token_kind":  "v3",
				"config_name": "local",
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
		"authorization_code expires_in is 3600 for a one-hour token lifespan": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				oneHourOIDCClient := &v3.OIDCClient{
					ObjectMeta: metav1.ObjectMeta{Name: fakeClientName},
					Spec: v3.OIDCClientSpec{
						TokenExpirationSeconds:        3600, // One hour
						RefreshTokenExpirationSeconds: fakeRefreshTokenLifespan,
					},
					Status: v3.OIDCClientStatus{ClientID: fakeClientID},
				}
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(fakeSession, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{oneHourOIDCClient}, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeToken, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(oneHourOIDCClient, nil)
			},
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(3600 * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"name":          fakeUsername,
				"sub":           fakeUserID,
				"auth_provider": local.Name,
				"config_name":   "local",
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(3600 * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       fakeScopes,
				"token":       fakeToken.Name,
				"token_kind":  "v3",
				"config_name": "local",
			},
			wantExpiresIn: ptr.To(int64(3600)),
		},
		"authorization_code id_token includes groups when groups scope is requested": {
			req: func() *http.Request {
				data := url.Values{}
				data.Set("grant_type", "authorization_code")
				data.Set("code", fakeCode)
				data.Set("code_verifier", fakeCodeVerifier)
				data.Set("redirect_uri", fakeRedirectURI)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.sessionClient.EXPECT().GetAndRemove(fakeCode).Return(&session.Session{
					ClientID:      fakeClientID,
					TokenName:     fakeTokenName,
					Scope:         []string{"openid", "profile", "groups"},
					CodeChallenge: oauth2.S256ChallengeFromVerifier(fakeCodeVerifier),
					RedirectURI:   fakeRedirectURI,
				}, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
				m.tokenCache.EXPECT().Get(fakeTokenName).Return(fakeGithubEUToken, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
			},
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"name":          fakeUsername,
				"sub":           fakeUserID,
				"auth_provider": "github",
				"config_name":   "github-eu",
				"groups":        []any{fakeGroup},
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       []any{"openid", "profile", "groups"},
				"token":       fakeGithubEUToken.Name,
				"token_kind":  "v3",
				"config_name": "github-eu",
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
		"refresh_token id_token includes groups when groups scope is requested": {
			req: func() *http.Request {
				refreshTokenWithGroups := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
					"aud":                []string{fakeClientID},
					"exp":                now.Add(10 * time.Hour).Unix(),
					"iat":                now.Unix(),
					"sub":                fakeUserID,
					"rancher_token_hash": rancherTokenHash,
					"scope":              []any{"openid", "profile", "groups", "offline_access"},
				})
				refreshTokenWithGroups.Header["kid"] = fakeSigningKey
				refreshTokenWithGroupsString, _ := refreshTokenWithGroups.SignedString(privateKey)

				data := url.Values{}
				data.Set("grant_type", "refresh_token")
				data.Set("refresh_token", refreshTokenWithGroupsString)
				req, _ := http.NewRequest("POST", "https://rancher.com", bytes.NewBufferString(data.Encode()))
				req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Add("Authorization", fmt.Sprintf("Basic %s", base64.StdEncoding.EncodeToString([]byte(fakeClientID+":"+fakeClientSecret))))

				return req
			},
			mockSetup: func(m mockParams) {
				m.signingKeyGetter.EXPECT().GetPublicKey(fakeSigningKey).Return(&privateKey.PublicKey, nil)
				m.oidcClientCache.EXPECT().GetByIndex("oidc.management.cattle.io/oidcclient-by-id", fakeClientID).Return([]*v3.OIDCClient{fakeOIDCClient}, nil)
				m.tokenCache.EXPECT().List(labels.SelectorFromSet(map[string]string{
					tokens.UserIDLabel: fakeUserID,
				})).Return([]*v3.Token{fakeGithubEUToken}, nil)
				m.tokenClient.EXPECT().Patch(fakeTokenName, types.JSONPatchType, tokenPatch).Return(fakeGithubEUToken, nil)
				m.userLister.EXPECT().Get(fakeUserID).Return(fakeUser, nil)
				m.useAttributeLister.EXPECT().Get(fakeUserID).Return(fakeUserAttributes, nil)
				m.signingKeyGetter.EXPECT().GetSigningKey().Return(privateKey, fakeSigningKey, nil)
				m.secretCache.EXPECT().Get("cattle-oidc-client-secrets", fakeClientID).Return(fakeClientk8sSecret, nil)
				m.oidcClient.EXPECT().Patch(fakeClientName, types.JSONPatchType, clientSecretIDPatch).Return(fakeOIDCClient, nil)
			},
			wantIdTokenClaims: &jwt.MapClaims{
				"aud":           []any{fakeClientID},
				"exp":           float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":           settings.ServerURL.Get() + "/oidc",
				"iat":           float64(fakeTime().Unix()),
				"name":          fakeUsername,
				"sub":           fakeUserID,
				"auth_provider": "github",
				"config_name":   "github-eu",
				"groups":        []any{fakeGroup},
			},
			wantAccessTokenClaims: &jwt.MapClaims{
				"aud":         []any{fakeClientID},
				"exp":         float64(fakeTime().Add(fakeTokenLifespan * time.Second).Unix()),
				"iss":         settings.ServerURL.Get() + "/oidc",
				"iat":         float64(fakeTime().Unix()),
				"sub":         fakeUserID,
				"scope":       []any{"openid", "profile", "groups", "offline_access"},
				"token":       fakeGithubEUToken.Name,
				"token_kind":  "v3",
				"config_name": "github-eu",
			},
			wantRefreshTokenClaims: &jwt.MapClaims{
				"aud":                []any{fakeClientID},
				"exp":                float64(fakeTime().Add(fakeRefreshTokenLifespan * time.Second).Unix()),
				"iat":                float64(fakeTime().Unix()),
				"sub":                fakeUserID,
				"scope":              []any{"openid", "profile", "groups", "offline_access"},
				"rancher_token_hash": rancherTokenHash,
			},
			wantExpiresIn: ptr.To(int64(fakeTokenLifespan)),
		},
	}

	// register auth providers. The tokens' local principals are checked against
	// the local provider, the github-* principals against the github provider.
	registerTestAuthProviders(t, ctrl)

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			// no t.Parallel() because of shared controller, provider map
			tc := fake.NewMockNonNamespacedCacheInterface[*v3.Token](ctrl)
			sc := fake.NewMockControllerInterface[*v1.Secret, *v1.SecretList](ctrl)
			scc := fake.NewMockCacheInterface[*v1.Secret](ctrl)
			uc := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
			sc.EXPECT().Cache().Return(scc)
			uc.EXPECT().Cache().Return(nil)
			ets := exttokenstore.NewSystem(nil, nil, sc, uc, tc, nil, nil, nil, nil, nil)
			m := mockParams{
				tokenCache:         tc,
				extTokenStore:      ets,
				extSecrets:         scc,
				extSecretsClient:   sc,
				tokenClient:        fake.NewMockNonNamespacedClientInterface[*v3.Token, *v3.TokenList](ctrl),
				secretCache:        fake.NewMockCacheInterface[*v1.Secret](ctrl),
				userLister:         fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl),
				useAttributeLister: fake.NewMockNonNamespacedCacheInterface[*v3.UserAttribute](ctrl),
				oidcClientCache:    fake.NewMockNonNamespacedCacheInterface[*v3.OIDCClient](ctrl),
				oidcClient:         fake.NewMockNonNamespacedClientInterface[*v3.OIDCClient, *v3.OIDCClientList](ctrl),
				sessionClient:      mocks.NewMocksessionGetterRemover(ctrl),
				signingKeyGetter:   mocks.NewMocksigningKeyGetter(ctrl),
			}
			if test.mockSetup != nil {
				test.mockSetup(m)
			}
			h := newTokenHandler(m.extTokenStore, m.tokenCache, m.userLister, m.useAttributeLister, m.sessionClient, m.signingKeyGetter, m.oidcClientCache, m.oidcClient, m.secretCache, m.tokenClient)
			h.now = fakeTime
			rec := httptest.NewRecorder()

			h.tokenEndpoint(rec, test.req())

			for k, v := range test.wantHeaders {
				assert.Equal(t, v, rec.Header().Get(k), "response header %s", k)
			}
			if test.wantError != "" {
				assert.Equal(t, test.wantStatus, rec.Code, "unexpected status code")
				assert.JSONEq(t, test.wantError, strings.TrimSpace(rec.Body.String()))
			} else {
				var tokenResponse TokenResponse
				err := json.Unmarshal(rec.Body.Bytes(), &tokenResponse)
				assert.NoError(t, err)
				assert.Equal(t, tokenResponse.TokenType, bearerTokenType)
				if test.wantExpiresIn != nil {
					assert.Equal(t, *test.wantExpiresIn, tokenResponse.ExpiresIn, "expires_in does not match")
				}
				if test.wantIdTokenClaims != nil {
					claims := jwt.MapClaims{}
					_, err := jwt.ParseWithClaims(tokenResponse.IDToken, &claims, func(token *jwt.Token) (any, error) {
						return &privateKey.PublicKey, nil
					})
					assert.NoError(t, err)
					assert.Equal(t, test.wantIdTokenClaims, &claims, "id token does not match")
				} else {
					assert.Empty(t, tokenResponse.IDToken)
				}
				if test.wantAccessTokenClaims != nil {
					claims := jwt.MapClaims{}
					_, err := jwt.ParseWithClaims(tokenResponse.AccessToken, &claims, func(token *jwt.Token) (any, error) {
						return &privateKey.PublicKey, nil
					})
					assert.NoError(t, err)
					assert.Equal(t, test.wantAccessTokenClaims, &claims, "access token does not match")
				} else {
					assert.Empty(t, tokenResponse.AccessToken)
				}
				if test.wantRefreshTokenClaims != nil {
					claims := jwt.MapClaims{}
					_, err := jwt.ParseWithClaims(tokenResponse.RefreshToken, &claims, func(token *jwt.Token) (any, error) {
						return &privateKey.PublicKey, nil
					})
					assert.NoError(t, err)
					assert.Equal(t, test.wantRefreshTokenClaims, &claims, "refresh token does not match")
				} else {
					assert.Empty(t, tokenResponse.RefreshToken)
				}
			}
		})
	}
}
