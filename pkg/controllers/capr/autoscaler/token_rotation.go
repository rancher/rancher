package autoscaler

import (
	"context"
	"errors"
	"fmt"
	"time"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/tokens"
	"github.com/rancher/wrangler/v3/pkg/ticker"
	"github.com/sirupsen/logrus"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	capi "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	clusterByUID         = "autoscaler.clusterByUID"
	renewalCheckInterval = 24 * time.Hour
	renewalThreshold     = 7 * 24 * time.Hour
)

var (
	// Label selector to identify tokens created by the autoscaler controller
	autoscalerTokenSelector = labels.Set{tokens.TokenKindLabel: autoscalerTokenKind}.AsSelector().String()
)

// startTokenRenewal begins the background token renewal process.
// It starts a goroutine that periodically checks for expiring tokens and renews them.
// The renewal check runs every 24 hours and renews tokens that expire within 7 days.
func (h *autoscalerHandler) startTokenRenewal(ctx context.Context) {
	go func() {
		for range ticker.Context(ctx, renewalCheckInterval) {
			if err := h.checkAndRenewTokens(); err != nil {
				logrus.Errorf("[autoscaler] Failed to check and renew token: %v", err)
			}
		}
	}()
}

// checkAndRenewTokens finds and renews expiring autoscaler tokens.
// It lists all tokens with the "autoscaler" label, checks their expiration dates,
// and renews any tokens that are within the renewal threshold (7 days from now).
// Returns an error if the token listing or renewal process fails.
func (h *autoscalerHandler) checkAndRenewTokens() error {
	tokens, err := h.findAutoscalerTokens()
	if err != nil {
		return err
	}

	expiringCount := 0

	processingErrs := make([]error, 0, len(tokens))

	for _, token := range tokens {
		if token.TTLMillis == 0 {
			continue // Skip non-expiring token
		}

		expiresAt, err := time.Parse(time.RFC3339, token.ExpiresAt)
		if err != nil {
			logrus.Warnf("[autoscaler] invalid token expires at on token %v: %v", token.Name, err)
			processingErrs = append(processingErrs, err)
		}

		if expiresAt.Before(time.Now().Add(renewalThreshold)) {
			expiringCount++
			if err := h.renewToken(&token); err != nil {
				logrus.Errorf("[autoscaler] Failed to renew token %s: %v", token.Name, err)
				processingErrs = append(processingErrs, err)
			}
		}
	}

	logrus.Infof("[autoscaler] Processed %d expiring autoscaler tokens, renewed %d", len(tokens), expiringCount)
	return errors.Join(processingErrs...)
}

// findAutoscalerTokens retrieves all tokens created by the autoscaler controller.
// It uses a label selector to filter tokens with the "autoscaler" token kind.
// Returns a slice of tokens or an error if the listing operation fails.
func (h *autoscalerHandler) findAutoscalerTokens() ([]v3.Token, error) {
	tokenList, err := h.tokenClient.List(metav1.ListOptions{LabelSelector: autoscalerTokenSelector})
	if err != nil {
		return nil, fmt.Errorf("failed to list autoscaler token: %w", err)
	}

	return tokenList.Items, nil
}

func clusterByUIDIndex(cluster *capi.Cluster) ([]string, error) {
	return []string{string(cluster.UID)}, nil
}

// Resolve the owner before revoking the token. CAPI Clusters need not carry
// the cluster-name label and their names are only unique within a namespace.
func (h *autoscalerHandler) renewalCluster(token *v3.Token) (*capi.Cluster, error) {
	owner := metav1.GetControllerOf(token)
	if owner == nil || owner.UID == "" {
		return nil, fmt.Errorf("autoscaler token %s has no controller UID", token.Name)
	}
	clusters, err := h.capiClusterCache.GetByIndex(clusterByUID, string(owner.UID))
	if err != nil {
		return nil, fmt.Errorf("failed to look up cluster for token %s: %w", token.Name, err)
	}
	if len(clusters) != 1 || clusters[0].Name != owner.Name {
		return nil, fmt.Errorf("could not identify cluster %s (UID %s) for token %s", owner.Name, owner.UID, token.Name)
	}
	if owner.Name != token.Labels[capi.ClusterNameLabel] {
		return nil, fmt.Errorf("cluster name label on token %s does not match owner %s", token.Name, owner.Name)
	}
	return clusters[0], nil
}

func (h *autoscalerHandler) renewToken(token *v3.Token) error {
	capiCluster, err := h.renewalCluster(token)
	if err != nil {
		return err
	}
	newToken, err := generateToken(token.UserID, capiCluster.Name, token.OwnerReferences)
	if err != nil {
		return err
	}

	// The replacement token reuses the old token's name.
	err = h.tokenClient.Delete(token.Name, &metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to delete old token %s: %w", token.Name, err)
	}

	newToken, err = h.tokenClient.Create(newToken)
	if err != nil {
		return fmt.Errorf("failed to create renewed token: %w", err)
	}

	kubeconfig, err := h.updateKubeConfigSecretWithToken(capiCluster, fmt.Sprintf("%s:%s", token.UserID, newToken.Token))
	if err != nil {
		logrus.Errorf("[autoscaler] Failed to update kubeconfig secret for cluster %s/%s: %v", capiCluster.Namespace, capiCluster.Name, err)
		return fmt.Errorf("failed to update kubeconfig secret for cluster %s/%s: %v", capiCluster.Namespace, capiCluster.Name, err)
	}

	// Rolling out the new kubeconfig must not resume a paused autoscaler.
	replicas := 1
	if autoscalingPaused(capiCluster) {
		replicas = 0
	}
	err = h.ensureFleetHelmOp(capiCluster, kubeconfig.ResourceVersion, replicas)
	if err != nil {
		return err
	}

	logrus.Infof("[autoscaler] Successfully renewed token %s and updated associated kubeconfig secret", newToken.Name)
	return nil
}

// updateKubeConfigSecretWithToken updates an existing kubeconfig secret with a new token.
// It retrieves the existing kubeconfig secret for the cluster, generates a new kubeconfig
// with the provided token, and updates both the full kubeconfig and the token field in the secret.
// Returns the updated secret or an error if the retrieval or update fails.
func (h *autoscalerHandler) updateKubeConfigSecretWithToken(cluster *capi.Cluster, token string) (*corev1.Secret, error) {
	secretName := kubeconfigSecretName(cluster)

	// Get the existing secret
	secret, err := h.secretCache.Get(cluster.Namespace, secretName)
	if err != nil {
		return nil, fmt.Errorf("failed to get existing kubeconfig secret %s/%s: %w", cluster.Namespace, secretName, err)
	}

	data, err := generateKubeconfig(token)
	if err != nil {
		return nil, err
	}

	// Update both the full kubeconfig and the token field
	secret = secret.DeepCopy()
	secret.Data["value"] = data
	secret.Data["token"] = []byte(token)

	// Update the secret
	kubeconfig, err := h.secretClient.Update(secret)
	if err != nil {
		return nil, fmt.Errorf("failed to update kubeconfig secret %s/%s: %w", cluster.Namespace, secretName, err)
	}

	logrus.Infof("[autoscaler] Successfully updated kubeconfig secret %s/%s with new token", cluster.Namespace, secretName)
	return kubeconfig, nil
}
