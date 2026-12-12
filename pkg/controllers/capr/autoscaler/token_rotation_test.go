package autoscaler

import (
	"fmt"
	"time"

	fleet "github.com/rancher/fleet/pkg/apis/fleet.cattle.io/v1alpha1"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/providers/common"
	"github.com/rancher/rancher/pkg/auth/tokens"
	"github.com/rancher/rancher/pkg/capr"
	"github.com/rancher/wrangler/v3/pkg/generic"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"
	capi "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// Test cases for findAutoscalerTokens method

func (s *autoscalerSuite) TestFindAutoscalerTokens_HappyPath_SuccessfulTokenListing() {
	// Create test tokens with autoscaler label
	testTokens := []v3.Token{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "token-1",
				Labels: map[string]string{tokens.TokenKindLabel: "autoscaler"},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "token-2",
				Labels: map[string]string{tokens.TokenKindLabel: "autoscaler"},
			},
		},
	}

	tokenList := &v3.TokenList{
		Items: testTokens,
	}

	// Mock token client to return successful response
	s.tokenClient.EXPECT().List(gomock.Any()).Return(tokenList, nil)

	// Call the method
	tokens, err := s.h.findAutoscalerTokens()

	// Assert the results
	s.NoError(err, "Expected no error when listing tokens successfully")
	s.Len(tokens, 2, "Expected to find 2 autoscaler tokens")
	s.Equal("token-1", tokens[0].Name)
	s.Equal("token-2", tokens[1].Name)
}

func (s *autoscalerSuite) TestFindAutoscalerTokens_Error_FailedToListTokens() {
	// Mock token client to return error
	expectedError := fmt.Errorf("failed to list tokens: connection timeout")
	s.tokenClient.EXPECT().List(gomock.Any()).Return(nil, expectedError)

	// Call the method
	tokens, err := s.h.findAutoscalerTokens()

	// Assert the results
	s.Error(err, "Expected error when token listing fails")
	s.Nil(tokens, "Expected no tokens when listing fails")
	s.Contains(err.Error(), "failed to list autoscaler token", "Error should be wrapped with context")
	s.Contains(err.Error(), "connection timeout", "Original error should be preserved")
}

func (s *autoscalerSuite) TestFindAutoscalerTokens_EdgeCase_EmptyTokenList() {
	// Create empty token list
	tokenList := &v3.TokenList{
		Items: []v3.Token{},
	}

	// Mock token client to return empty list
	s.tokenClient.EXPECT().List(gomock.Any()).Return(tokenList, nil)

	// Call the method
	tokens, err := s.h.findAutoscalerTokens()

	// Assert the results
	s.NoError(err, "Expected no error when listing empty tokens")
	s.Len(tokens, 0, "Expected to find 0 tokens in empty list")
}

func (s *autoscalerSuite) TestFindAutoscalerTokens_EdgeCase_TokensWithoutAutoscalerLabel() {
	// Create test tokens without autoscaler label
	testTokens := []v3.Token{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "token-1",
				Labels: map[string]string{tokens.TokenKindLabel: "user"},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "token-2",
				Labels: map[string]string{tokens.TokenKindLabel: "system"},
			},
		},
	}

	tokenList := &v3.TokenList{
		Items: testTokens,
	}

	// Mock token client to return tokens without autoscaler label
	s.tokenClient.EXPECT().List(gomock.Any()).Return(tokenList, nil)

	// Call the method
	tokens, err := s.h.findAutoscalerTokens()

	// Assert the results
	s.NoError(err, "Expected no error when listing non-autoscaler tokens")
	s.Len(tokens, 2, "Expected to find all tokens regardless of label (filtering is done by API)")
}

// Test cases for renewToken method

func (s *autoscalerSuite) cacheRenewalClusters(clusters ...*capi.Cluster) {
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	s.h.capiClusterCache = generic.NewCache[*capi.Cluster](indexer, schema.GroupResource{Resource: "clusters"})
	s.h.capiClusterCache.AddIndexer(clusterByUID, clusterByUIDIndex)
	for _, cluster := range clusters {
		s.Require().NoError(indexer.Add(cluster))
	}
}

func (s *autoscalerSuite) expectRenewalCluster(token *v3.Token) {
	cluster := s.createTestCluster(token.Labels[capi.ClusterNameLabel], "default")
	cluster.UID = types.UID(cluster.Name + "-uid")
	token.OwnerReferences = ownerReference(cluster)
	s.capiClusterCache.EXPECT().GetByIndex(clusterByUID, string(cluster.UID)).Return([]*capi.Cluster{cluster}, nil)
}

func (s *autoscalerSuite) TestRenewToken_HappyPath_SuccessfulTokenRenewal() {
	s.checkRenewal(false, 1)
}

func (s *autoscalerSuite) TestRenewToken_KeepsAutoscalerPaused() {
	s.checkRenewal(true, 0)
}

func (s *autoscalerSuite) checkRenewal(paused bool, replicas int) {
	cluster := s.createTestCluster("test-cluster", "fleet-default")
	cluster.UID = "owner"
	if paused {
		cluster.Annotations = map[string]string{capr.ClusterAutoscalerPausedAnnotation: "true"}
	}
	other := s.createTestCluster(cluster.Name, "other")
	other.UID = "other"
	s.cacheRenewalClusters(other, cluster)
	username := autoscalerUserName(cluster)
	token, err := generateToken(username, cluster.Name, ownerReference(cluster))
	s.Require().NoError(err)

	var renewed string
	s.tokenClient.EXPECT().Delete(token.Name, gomock.Any()).Return(nil)
	s.tokenClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(next *v3.Token) (*v3.Token, error) {
		s.Equal(username, next.UserID)
		s.Equal(cluster.Name, next.Labels[capi.ClusterNameLabel])
		s.Equal("autoscaler", next.Labels[tokens.TokenKindLabel])
		s.Equal(token.OwnerReferences, next.OwnerReferences)
		s.Equal(autoscalerUserPrincipal(username), next.UserPrincipal)
		configName, err := common.ConfigNameFromToken(next)
		s.Require().NoError(err)
		s.Equal("local", configName)
		s.NotEqual(token.Token, next.Token)
		renewed = username + ":" + next.Token
		return next, nil
	})
	s.secretCache.EXPECT().Get(cluster.Namespace, kubeconfigSecretName(cluster)).Return(&corev1.Secret{Data: map[string][]byte{}}, nil)
	s.secretClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(secret *corev1.Secret) (*corev1.Secret, error) {
		config, err := clientcmd.Load(secret.Data["value"])
		s.Require().NoError(err)
		s.Require().Contains(config.AuthInfos, "user")
		s.Equal(renewed, config.AuthInfos["user"].Token)
		s.Equal(renewed, string(secret.Data["token"]))
		secret.ResourceVersion = "42"
		return secret, nil
	})
	s.expectManageHelmOpSecrets(cluster.Name, cluster.Namespace)
	s.helmOpCache.EXPECT().Get(cluster.Namespace, helmOpName(cluster)).Return(nil, errors.NewNotFound(corev1.Resource("helmops"), ""))
	s.helmOp.EXPECT().Create(gomock.Any()).DoAndReturn(func(op *fleet.HelmOp) (*fleet.HelmOp, error) {
		s.Equal(cluster.Namespace, op.Namespace)
		s.Equal(replicas, op.Spec.Helm.Values.Data["replicaCount"])
		s.Subset(op.Spec.Helm.Values.Data["extraEnv"], map[string]any{"RANCHER_AUTOSCALER_KUBECONFIG_VERSION": "42"})
		return op, nil
	})

	s.NoError(s.h.renewToken(token))
}

func (s *autoscalerSuite) TestRenewToken_Error_FailedToDeleteOldToken() {
	// Create test token
	testToken := &v3.Token{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "test-token",
			Labels: map[string]string{capi.ClusterNameLabel: "test-cluster"},
		},
	}

	s.expectRenewalCluster(testToken)

	// Mock token client to return error on delete
	expectedError := fmt.Errorf("failed to delete token: not found")
	s.tokenClient.EXPECT().Delete("test-token", gomock.Any()).Return(expectedError)

	// Call the method
	err := s.h.renewToken(testToken)

	// Assert the results
	s.Error(err, "Expected error when deleting old token fails")
	s.Contains(err.Error(), "failed to delete old token test-token", "Error should be wrapped with context")
	s.Contains(err.Error(), "not found", "Original error should be preserved")
}

func (s *autoscalerSuite) TestRenewToken_Error_FailedToGenerateNewToken() {
	// Create test token
	testToken := &v3.Token{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "test-token",
			Labels: map[string]string{capi.ClusterNameLabel: "test-cluster"},
		},
		UserID: "user-123",
	}

	s.expectRenewalCluster(testToken)

	// Mock token client to succeed on delete but fail on create
	s.tokenClient.EXPECT().Delete("test-token", gomock.Any()).Return(nil)
	s.tokenClient.EXPECT().Create(gomock.Any()).Return(nil, fmt.Errorf("failed to generate token"))

	// Call the method
	err := s.h.renewToken(testToken)

	// Assert the results
	s.Error(err, "Expected error when generating new token fails")
	s.Contains(err.Error(), "failed to generate token", "Error should be preserved")
}

func (s *autoscalerSuite) TestRenewToken_Error_FailedToCreateNewToken() {
	// Create test token
	testToken := &v3.Token{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "test-token",
			Labels: map[string]string{capi.ClusterNameLabel: "test-cluster"},
		},
		UserID: "user-123",
	}

	s.expectRenewalCluster(testToken)

	// Mock token client to succeed on delete but fail on create
	s.tokenClient.EXPECT().Delete("test-token", gomock.Any()).Return(nil)
	s.tokenClient.EXPECT().Create(gomock.Any()).Return(nil, fmt.Errorf("failed to create token"))

	// Call the method
	err := s.h.renewToken(testToken)

	// Assert the results
	s.Error(err, "Expected error when creating new token fails")
	s.Contains(err.Error(), "failed to create renewed token", "Error should be wrapped with context")
	s.Contains(err.Error(), "failed to create token", "Original error should be preserved")
}

func (s *autoscalerSuite) TestRenewToken_ClusterLookupError() {
	cluster := s.createTestCluster("test-cluster", "default")
	cluster.UID = "owner"
	token, err := generateToken(autoscalerUserName(cluster), cluster.Name, ownerReference(cluster))
	s.Require().NoError(err)
	lookupErr := fmt.Errorf("index unavailable")
	s.capiClusterCache.EXPECT().GetByIndex(clusterByUID, string(cluster.UID)).Return(nil, lookupErr)

	s.ErrorIs(s.h.renewToken(token), lookupErr)
}

func (s *autoscalerSuite) TestRenewToken_DoesNotRevokeTokenWithoutMatchingOwner() {
	cluster := s.createTestCluster("test-cluster", "default")
	cluster.UID = "original"
	token, err := generateToken(autoscalerUserName(cluster), cluster.Name, ownerReference(cluster))
	s.Require().NoError(err)

	replacement := cluster.DeepCopy()
	replacement.UID = "replacement"
	replacement.Labels = map[string]string{capi.ClusterNameLabel: cluster.Name}
	s.cacheRenewalClusters(replacement)

	s.ErrorContains(s.h.renewToken(token), "could not identify cluster")
	s.cacheRenewalClusters(cluster)
	token.Labels[capi.ClusterNameLabel] = "different"
	s.ErrorContains(s.h.renewToken(token), "does not match owner")
	token.OwnerReferences = nil
	s.ErrorContains(s.h.renewToken(token), "no controller UID")
}

func (s *autoscalerSuite) TestRenewToken_Error_FailedToUpdateSecret() {
	// Create test token and cluster
	testToken := &v3.Token{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-token",
			Labels: map[string]string{
				capi.ClusterNameLabel: "test-cluster",
			},
		},
	}
	s.expectRenewalCluster(testToken)

	// Mock expectations
	s.tokenClient.EXPECT().Delete("test-token", gomock.Any()).Return(nil)
	s.tokenClient.EXPECT().Create(gomock.Any()).Return(&v3.Token{}, nil)
	s.secretCache.EXPECT().Get("default", gomock.Any()).Return(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kubeconfig-secret",
			Namespace: "default",
		},
		Data: map[string][]byte{
			"value": []byte("test-kubeconfig"),
		},
	}, nil)
	s.secretClient.EXPECT().Update(gomock.Any()).Return(nil, fmt.Errorf("failed to update secret"))

	// Call the method
	err := s.h.renewToken(testToken)

	// Assert the results
	s.Error(err, "Expected error when updating secret fails")
	s.Contains(err.Error(), "failed to update kubeconfig secret for cluster default/test-cluster", "Error should be wrapped with context")
	s.Contains(err.Error(), "failed to update secret", "Original error should be preserved")
}

func (s *autoscalerSuite) TestRenewToken_Error_FailedToCreateHelmOp() {
	// Create test token and cluster
	testToken := &v3.Token{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-token",
			Labels: map[string]string{
				capi.ClusterNameLabel: "test-cluster",
			},
		},
	}
	s.expectRenewalCluster(testToken)

	// Mock expectations
	s.tokenClient.EXPECT().Delete("test-token", gomock.Any()).Return(nil)
	s.tokenClient.EXPECT().Create(gomock.Any()).Return(&v3.Token{}, nil)
	s.secretCache.EXPECT().Get("default", gomock.Any()).Return(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kubeconfig-secret",
			Namespace: "default",
		},
		Data: map[string][]byte{
			"value": []byte("test-kubeconfig"),
		},
	}, nil)
	s.secretClient.EXPECT().Update(gomock.Any()).Return(&corev1.Secret{}, nil)
	s.expectManageHelmOpSecrets("test-cluster", "default")
	s.helmOpCache.EXPECT().Get("default", gomock.Any()).Return(nil, errors.NewNotFound(corev1.Resource("helmops"), ""))
	s.helmOp.EXPECT().Create(gomock.Any()).Return(nil, fmt.Errorf("failed to create helm op"))

	// Call the method
	err := s.h.renewToken(testToken)

	// Assert the results
	s.Error(err, "Expected error when creating HelmOp fails")
	s.Contains(err.Error(), "failed to create helm op", "Error should be preserved")
}

// Test cases for updateKubeConfigSecretWithToken method

func (s *autoscalerSuite) TestUpdateKubeConfigSecretWithToken_HappyPath_SuccessfulSecretUpdate() {
	// Create test cluster and token
	testCluster := &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: "default",
		},
	}
	testToken := "new-token-value"

	// Create existing secret
	existingSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "kubeconfig-secret",
			Namespace:       "default",
			ResourceVersion: "v1",
		},
		Data: map[string][]byte{
			"old-value": []byte("old-kubeconfig"),
			"old-token": []byte("old-token"),
		},
	}

	// Mock expectations
	s.secretCache.EXPECT().Get("default", gomock.Any()).Return(existingSecret, nil)
	s.secretClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(secret *corev1.Secret) (*corev1.Secret, error) {
		// Verify the secret was updated correctly
		s.Contains(string(secret.Data["value"]), "apiVersion: v1")
		s.Contains(string(secret.Data["value"]), "clusters:")
		s.Contains(string(secret.Data["value"]), "contexts:")
		s.Contains(string(secret.Data["value"]), "users:")
		s.Equal([]byte(testToken), secret.Data["token"], "Token field should be updated")
		s.Equal("v1", secret.ResourceVersion, "Resource version should be preserved")
		return secret, nil
	})

	// Call the method
	updatedSecret, err := s.h.updateKubeConfigSecretWithToken(testCluster, testToken)

	// Assert the results
	s.NoError(err, "Expected no error when updating secret successfully")
	s.NotNil(updatedSecret, "Expected updated secret to be returned")
	s.Equal("kubeconfig-secret", updatedSecret.Name)
	s.Equal("default", updatedSecret.Namespace)
}

func (s *autoscalerSuite) TestUpdateKubeConfigSecretWithToken_Error_FailedToGetSecret() {
	// Create test cluster
	testCluster := &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: "default",
		},
	}

	// Mock secret cache to return error
	expectedError := fmt.Errorf("failed to get secret: not found")
	s.secretCache.EXPECT().Get("default", gomock.Any()).Return(nil, expectedError)

	// Call the method
	updatedSecret, err := s.h.updateKubeConfigSecretWithToken(testCluster, "test-token")

	// Assert the results
	s.Error(err, "Expected error when getting secret fails")
	s.Nil(updatedSecret, "Expected no secret when getting fails")
	s.Contains(err.Error(), "failed to get existing kubeconfig secret default/default-test-cluster-autoscaler-kubeconfig", "Error should be wrapped with context")
	s.Contains(err.Error(), "not found", "Original error should be preserved")
}

func (s *autoscalerSuite) TestUpdateKubeConfigSecretWithToken_Error_FailedToGenerateKubeconfig() {
	// Create test cluster
	testCluster := &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: "default",
		},
	}

	// Create existing secret
	existingSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kubeconfig-secret",
			Namespace: "default",
		},
		Data: map[string][]byte{},
	}

	// Mock expectations
	s.secretCache.EXPECT().Get("default", gomock.Any()).Return(existingSecret, nil)
	s.secretClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(secret *corev1.Secret) (*corev1.Secret, error) {
		// Verify the secret was updated correctly even with empty token
		s.Contains(string(secret.Data["value"]), "apiVersion: v1")
		s.Contains(string(secret.Data["value"]), "clusters:")
		s.Contains(string(secret.Data["value"]), "contexts:")
		s.Contains(string(secret.Data["value"]), "users:")
		s.Equal([]byte(""), secret.Data["token"], "Token field should be empty")
		return secret, nil
	})

	// Call the method with empty token (this doesn't actually fail, but creates a kubeconfig with empty token)
	updatedSecret, err := s.h.updateKubeConfigSecretWithToken(testCluster, "")

	// Assert the results
	s.NoError(err, "Expected no error when generating kubeconfig with empty token")
	s.NotNil(updatedSecret, "Expected updated secret to be returned")
}

func (s *autoscalerSuite) TestUpdateKubeConfigSecretWithToken_Error_FailedToUpdateSecret() {
	// Create test cluster and token
	testCluster := &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: "default",
		},
	}
	testToken := "new-token-value"

	// Create existing secret
	existingSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kubeconfig-secret",
			Namespace: "default",
		},
		Data: map[string][]byte{},
	}

	// Mock expectations
	s.secretCache.EXPECT().Get("default", gomock.Any()).Return(existingSecret, nil)
	s.secretClient.EXPECT().Update(gomock.Any()).Return(nil, fmt.Errorf("failed to update secret"))

	// Call the method
	updatedSecret, err := s.h.updateKubeConfigSecretWithToken(testCluster, testToken)

	// Assert the results
	s.Error(err, "Expected error when updating secret fails")
	s.Nil(updatedSecret, "Expected no secret when update fails")
	s.Contains(err.Error(), "failed to update kubeconfig secret default/default-test-cluster-autoscaler-kubeconfig", "Error should be wrapped with context")
	s.Contains(err.Error(), "failed to update secret", "Original error should be preserved")
}

func (s *autoscalerSuite) TestUpdateKubeConfigSecretWithToken_EdgeCase_EmptySecretData() {
	// Create test cluster and token
	testCluster := &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: "default",
		},
	}
	testToken := "new-token-value"

	// Create existing secret with empty data
	existingSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kubeconfig-secret",
			Namespace: "default",
		},
		Data: map[string][]byte{},
	}

	// Mock expectations
	s.secretCache.EXPECT().Get("default", gomock.Any()).Return(existingSecret, nil)
	s.secretClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(secret *corev1.Secret) (*corev1.Secret, error) {
		// Verify the secret was updated correctly even with empty initial data
		// The actual kubeconfig will be a full YAML, not just "new-kubeconfig"
		s.Contains(string(secret.Data["value"]), "apiVersion: v1")
		s.Contains(string(secret.Data["value"]), "clusters:")
		s.Contains(string(secret.Data["value"]), "contexts:")
		s.Contains(string(secret.Data["value"]), "users:")
		s.Equal([]byte(testToken), secret.Data["token"], "Token field should be set")
		return secret, nil
	})

	// Call the method
	updatedSecret, err := s.h.updateKubeConfigSecretWithToken(testCluster, testToken)

	// Assert the results
	s.NoError(err, "Expected no error when updating empty secret")
	s.NotNil(updatedSecret, "Expected updated secret to be returned")
}

func (s *autoscalerSuite) TestUpdateKubeConfigSecretWithToken_EdgeCase_SecretWithMultipleDataFields() {
	// Create test cluster and token
	testCluster := &capi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster",
			Namespace: "default",
		},
	}
	testToken := "new-token-value"

	// Create existing secret with multiple data fields
	existingSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kubeconfig-secret",
			Namespace: "default",
		},
		Data: map[string][]byte{
			"old-value":  []byte("old-kubeconfig"),
			"old-token":  []byte("old-token"),
			"other-data": []byte("other-value"),
			"more-data":  []byte("more-content"),
		},
	}

	// Mock expectations
	s.secretCache.EXPECT().Get("default", gomock.Any()).Return(existingSecret, nil)
	s.secretClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(secret *corev1.Secret) (*corev1.Secret, error) {
		// Verify only the relevant fields were updated, others preserved
		s.Contains(string(secret.Data["value"]), "apiVersion: v1")
		s.Contains(string(secret.Data["value"]), "clusters:")
		s.Contains(string(secret.Data["value"]), "contexts:")
		s.Contains(string(secret.Data["value"]), "users:")
		s.Equal([]byte(testToken), secret.Data["token"], "Token field should be updated")
		s.Equal([]byte("other-value"), secret.Data["other-data"], "Other data should be preserved")
		s.Equal([]byte("more-content"), secret.Data["more-data"], "More data should be preserved")
		return secret, nil
	})

	// Call the method
	updatedSecret, err := s.h.updateKubeConfigSecretWithToken(testCluster, testToken)

	// Assert the results
	s.NoError(err, "Expected no error when updating secret with multiple fields")
	s.NotNil(updatedSecret, "Expected updated secret to be returned")
}

// Test cases for checkAndRenewTokens method

func (s *autoscalerSuite) TestCheckAndRenewTokens_NoTokensFound() {
	// Mock token client to return empty list
	tokenList := &v3.TokenList{
		Items: []v3.Token{},
	}
	s.tokenClient.EXPECT().List(gomock.Any()).Return(tokenList, nil)

	// Call the method
	err := s.h.checkAndRenewTokens()

	// Assert the results
	s.NoError(err, "Expected no error when no tokens are found")
}

func (s *autoscalerSuite) TestCheckAndRenewTokens_TokensFoundNoneExpiring() {
	// Create test tokens that are not expiring (TTLMillis = 0)
	testTokens := []v3.Token{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "token-1",
				Labels: map[string]string{tokens.TokenKindLabel: "autoscaler"},
			},
			TTLMillis: 0, // Non-expiring token
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "token-2",
				Labels: map[string]string{tokens.TokenKindLabel: "autoscaler"},
			},
			TTLMillis: 0, // Non-expiring token
		},
	}

	tokenList := &v3.TokenList{
		Items: testTokens,
	}
	s.tokenClient.EXPECT().List(gomock.Any()).Return(tokenList, nil)

	// Call the method
	err := s.h.checkAndRenewTokens()

	// Assert the results
	s.NoError(err, "Expected no error when tokens are found but none are expiring")
}

func (s *autoscalerSuite) TestCheckAndRenewTokens_SingleTokenExpiringSuccessfullyRenewed() {
	// Create a test token that is expiring
	expiredTime := time.Now().Add(-24 * time.Hour).Format(time.RFC3339) // Expired 1 day ago
	testToken := &v3.Token{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "expiring-token",
			Labels:      map[string]string{tokens.TokenKindLabel: "autoscaler", capi.ClusterNameLabel: "test-cluster"},
			Annotations: map[string]string{},
		},
		ExpiresAt: expiredTime,
		TTLMillis: 7 * 24 * time.Hour.Milliseconds(), // Expires in 7 days
		UserID:    "user-123",
	}

	tokenList := &v3.TokenList{
		Items: []v3.Token{*testToken},
	}
	s.expectRenewalCluster(&tokenList.Items[0])
	s.tokenClient.EXPECT().List(gomock.Any()).Return(tokenList, nil)

	// Mock expectations for token renewal
	s.tokenClient.EXPECT().Delete("expiring-token", gomock.Any()).Return(nil)
	s.tokenClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(token *v3.Token) (*v3.Token, error) {
		s.Equal("user-123", token.UserID)
		s.Equal("test-cluster", token.Labels[capi.ClusterNameLabel])
		s.Equal("autoscaler", token.Labels[tokens.TokenKindLabel])
		return token, nil
	})
	s.secretCache.EXPECT().Get("default", gomock.Any()).Return(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kubeconfig-secret",
			Namespace: "default",
		},
		Data: map[string][]byte{
			"value": []byte("test-kubeconfig"),
		},
	}, nil)
	s.secretClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(secret *corev1.Secret) (*corev1.Secret, error) {
		secret.Data["value"] = []byte("updated-kubeconfig")
		secret.Data["token"] = []byte("new-token-value")
		return secret, nil
	})
	s.expectManageHelmOpSecrets("test-cluster", "default")
	s.helmOpCache.EXPECT().Get("default", gomock.Any()).Return(nil, errors.NewNotFound(corev1.Resource("helmops"), ""))
	s.helmOp.EXPECT().Create(gomock.Any()).Return(&fleet.HelmOp{}, nil)

	// Call the method
	err := s.h.checkAndRenewTokens()

	// Assert the results
	s.NoError(err, "Expected no error when token is successfully renewed")
}

func (s *autoscalerSuite) TestCheckAndRenewTokens_MultipleTokensOnlyOneExpiring() {
	// Create test tokens - only one is expiring
	expiredTime := time.Now().Add(-24 * time.Hour).Format(time.RFC3339) // Expired 1 day ago
	testTokens := []v3.Token{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "non-expiring-token-1",
				Labels:      map[string]string{tokens.TokenKindLabel: "autoscaler", capi.ClusterNameLabel: "cluster-1"},
				Annotations: map[string]string{},
			},
			ExpiresAt: expiredTime,
			TTLMillis: 0, // Non-expiring token
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "expiring-token",
				Labels:      map[string]string{tokens.TokenKindLabel: "autoscaler", capi.ClusterNameLabel: "cluster-2"},
				Annotations: map[string]string{},
			},
			ExpiresAt: expiredTime,
			TTLMillis: 7 * 24 * time.Hour.Milliseconds(), // Expires in 7 days
			UserID:    "user-123",
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "non-expiring-token-2",
				Labels:      map[string]string{tokens.TokenKindLabel: "autoscaler", capi.ClusterNameLabel: "cluster-3"},
				Annotations: map[string]string{},
			},
			ExpiresAt: expiredTime,
			TTLMillis: 0, // Non-expiring token
		},
	}

	tokenList := &v3.TokenList{
		Items: testTokens,
	}
	s.expectRenewalCluster(&tokenList.Items[1])
	s.tokenClient.EXPECT().List(gomock.Any()).Return(tokenList, nil)

	// Mock expectations for token renewal (only for the expiring token)
	s.tokenClient.EXPECT().Delete("expiring-token", gomock.Any()).Return(nil)
	s.tokenClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(token *v3.Token) (*v3.Token, error) {
		s.Equal("user-123", token.UserID)
		s.Equal("cluster-2", token.Labels[capi.ClusterNameLabel])
		s.Equal("autoscaler", token.Labels[tokens.TokenKindLabel])
		return token, nil
	})
	s.secretCache.EXPECT().Get("default", gomock.Any()).Return(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kubeconfig-secret",
			Namespace: "default",
		},
		Data: map[string][]byte{
			"value": []byte("test-kubeconfig"),
		},
	}, nil)
	s.secretClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(secret *corev1.Secret) (*corev1.Secret, error) {
		secret.Data["value"] = []byte("updated-kubeconfig")
		secret.Data["token"] = []byte("new-token-value")
		return secret, nil
	})
	s.expectManageHelmOpSecrets("cluster-2", "default")
	s.helmOpCache.EXPECT().Get("default", gomock.Any()).Return(nil, errors.NewNotFound(corev1.Resource("helmops"), ""))
	s.helmOp.EXPECT().Create(gomock.Any()).Return(&fleet.HelmOp{}, nil)

	// Call the method
	err := s.h.checkAndRenewTokens()

	// Assert the results
	s.NoError(err, "Expected no error when only one token out of multiple is expiring and successfully renewed")
}

func (s *autoscalerSuite) TestCheckAndRenewTokens_MultipleTokensOnlyOneNotExpiring() {
	// Create test tokens - only one is NOT expiring (all others are expiring)
	expiredTime := time.Now().Add(-24 * time.Hour).Format(time.RFC3339) // Expired 1 day ago
	testTokens := []v3.Token{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "expiring-token-1",
				Labels:      map[string]string{tokens.TokenKindLabel: "autoscaler", capi.ClusterNameLabel: "cluster-1"},
				Annotations: map[string]string{},
			},
			ExpiresAt: expiredTime,
			TTLMillis: 7 * 24 * time.Hour.Milliseconds(), // Expires in 7 days
			UserID:    "user-123",
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "non-expiring-token",
				Labels:      map[string]string{tokens.TokenKindLabel: "autoscaler", capi.ClusterNameLabel: "cluster-2"},
				Annotations: map[string]string{},
			},
			ExpiresAt: expiredTime,
			TTLMillis: 0, // Non-expiring token
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "expiring-token-2",
				Labels:      map[string]string{tokens.TokenKindLabel: "autoscaler", capi.ClusterNameLabel: "cluster-3"},
				Annotations: map[string]string{},
			},
			ExpiresAt: expiredTime,
			TTLMillis: 7 * 24 * time.Hour.Milliseconds(), // Expires in 7 days
			UserID:    "user-456",
		},
	}

	tokenList := &v3.TokenList{
		Items: testTokens,
	}
	s.expectRenewalCluster(&tokenList.Items[0])
	s.expectRenewalCluster(&tokenList.Items[2])
	s.tokenClient.EXPECT().List(gomock.Any()).Return(tokenList, nil)

	// Mock expectations for token renewal (for both expiring tokens)
	s.tokenClient.EXPECT().Delete("expiring-token-1", gomock.Any()).Return(nil)
	s.tokenClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(token *v3.Token) (*v3.Token, error) {
		s.Equal("user-123", token.UserID)
		s.Equal("cluster-1", token.Labels[capi.ClusterNameLabel])
		return token, nil
	})
	s.tokenClient.EXPECT().Delete("expiring-token-2", gomock.Any()).Return(nil)
	s.tokenClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(token *v3.Token) (*v3.Token, error) {
		s.Equal("user-456", token.UserID)
		s.Equal("cluster-3", token.Labels[capi.ClusterNameLabel])
		return token, nil
	})
	s.secretCache.EXPECT().Get("default", gomock.Any()).Return(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kubeconfig-secret",
			Namespace: "default",
		},
		Data: map[string][]byte{
			"value": []byte("test-kubeconfig"),
		},
	}, nil).Times(2)
	s.secretClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(secret *corev1.Secret) (*corev1.Secret, error) {
		secret.Data["value"] = []byte("updated-kubeconfig")
		secret.Data["token"] = []byte("new-token-value")
		return secret, nil
	}).Times(2)
	s.expectManageHelmOpSecrets("cluster-1", "default")
	s.expectManageHelmOpSecrets("cluster-3", "default")
	s.helmOpCache.EXPECT().Get("default", gomock.Any()).Return(nil, errors.NewNotFound(corev1.Resource("helmops"), "")).Times(2)
	s.helmOp.EXPECT().Create(gomock.Any()).Return(&fleet.HelmOp{}, nil).Times(2)

	// Call the method
	err := s.h.checkAndRenewTokens()

	// Assert the results
	s.NoError(err, "Expected no error when multiple tokens are expiring and successfully renewed")
}

func (s *autoscalerSuite) TestCheckAndRenewTokens_TokenRenewalFails() {
	// Create a test token that is expiring
	expiredTime := time.Now().Add(-24 * time.Hour).Format(time.RFC3339) // Expired 1 day ago
	testToken := &v3.Token{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "expiring-token",
			Labels:      map[string]string{tokens.TokenKindLabel: "autoscaler", capi.ClusterNameLabel: "test-cluster"},
			Annotations: map[string]string{},
		},
		ExpiresAt: expiredTime,
		TTLMillis: 7 * 24 * time.Hour.Milliseconds(), // Expires in 7 days
		UserID:    "user-123",
	}

	tokenList := &v3.TokenList{
		Items: []v3.Token{*testToken},
	}
	s.expectRenewalCluster(&tokenList.Items[0])
	s.tokenClient.EXPECT().List(gomock.Any()).Return(tokenList, nil)

	// Mock expectations for token renewal that fails
	expectedError := fmt.Errorf("failed to delete old token")
	s.tokenClient.EXPECT().Delete("expiring-token", gomock.Any()).Return(expectedError)

	// Call the method
	err := s.h.checkAndRenewTokens()

	// Assert the results
	s.Error(err, "Expected error when token renewal fails")
	s.Contains(err.Error(), "failed to delete old token expiring-token: failed to delete old token", "Error should mention failed token deletion")
}
