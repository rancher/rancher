package capr

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/rancher/rancher/pkg/taints"
	"github.com/sirupsen/logrus"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/validate/content"
	"k8s.io/apimachinery/pkg/labels"
	capi "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// Keys for the DefaultTaints map.
const (
	DefaultTaintControlPlane = "control-plane"
	DefaultTaintEtcd         = "etcd"
)

// DefaultTaints are the taints automatically managed by Rancher for RKE2/K3s clusters.
// These taints are added/removed based on machine roles.
var DefaultTaints = map[string]corev1.Taint{
	DefaultTaintControlPlane: {
		Key:    "node-role.kubernetes.io/control-plane",
		Effect: corev1.TaintEffectNoSchedule,
	},
	DefaultTaintEtcd: {
		Key:    "node-role.kubernetes.io/etcd",
		Effect: corev1.TaintEffectNoExecute,
	},
}

// GetExpectedDefaultTaints calculates the expected default taints for a machine
// based on its role labels and the cluster runtime (K3s/RKE2).
//
// Rules:
// - If machine has worker role: no default taints
// - If machine has control plane role: add control-plane taint
// - If machine has etcd role: add etcd taint (except for K3s when also control-plane)
func GetExpectedDefaultTaints(machine *capi.Machine, runtime string) []corev1.Taint {
	if machine == nil || machine.Labels == nil {
		return nil
	}

	var result []corev1.Taint

	hasWorker := machine.Labels[WorkerRoleLabel] == "true"
	hasControlPlane := machine.Labels[ControlPlaneRoleLabel] == "true"
	hasEtcd := machine.Labels[EtcdRoleLabel] == "true"

	// If node has worker role, it should not have default taints
	if hasWorker {
		return result
	}

	// Add etcd taint if:
	// - Node has etcd role AND
	// - (Node doesn't have control plane role OR runtime is not K3s)
	//
	// K3s special case: when a node is both control-plane and etcd,
	// don't add the etcd taint because K3s charts don't have correct
	// tolerations for this scenario.
	if hasEtcd && (!hasControlPlane || runtime != RuntimeK3S) {
		result = append(result, DefaultTaints[DefaultTaintEtcd])
	}

	// Add control-plane taint if node has control plane role
	if hasControlPlane {
		result = append(result, DefaultTaints[DefaultTaintControlPlane])
	}

	return result
}

// IsDefaultTaint checks if a taint is one of the default managed taints.
func IsDefaultTaint(taint corev1.Taint) bool {
	for _, dt := range DefaultTaints {
		if taint.Key == dt.Key && taint.Effect == dt.Effect {
			return true
		}
	}
	return false
}

// ParseTaintsAnnotation parses the taints annotation from a machine.
// Returns nil if the annotation is not present or empty.
func ParseTaintsAnnotation(annotations map[string]string) ([]corev1.Taint, error) {
	if annotations == nil {
		return nil, nil
	}

	data := annotations[TaintsAnnotation]
	if data == "" {
		return nil, nil
	}

	var taints []corev1.Taint
	if err := json.Unmarshal([]byte(data), &taints); err != nil {
		return nil, err
	}
	return taints, nil
}

// BootstrapTaints returns the declared taints of the cluster's server machines.
// The plan secrets are available before the downstream cluster-agent can connect,
// unlike the synchronized downstream Nodes. Every server and clusterDeploy must
// use the same set when rendering the shared pre-bootstrap deployment.
func BootstrapTaints(secrets interface {
	List(namespace string, selector labels.Selector) ([]*corev1.Secret, error)
}, namespace, clusterName string) ([]corev1.Taint, error) {
	if namespace == "" || clusterName == "" {
		return nil, fmt.Errorf("cannot get bootstrap taints without a cluster namespace and name")
	}
	planSecrets, err := secrets.List(namespace, labels.SelectorFromSet(map[string]string{ClusterNameLabel: clusterName}))
	if err != nil {
		return nil, err
	}

	type taintKey struct {
		key, value string
		effect     corev1.TaintEffect
	}
	seen := map[taintKey]bool{}
	var result []corev1.Taint
	for _, secret := range planSecrets {
		if secret.Type != SecretTypeMachinePlan || secret.DeletionTimestamp != nil ||
			(secret.Labels[ControlPlaneRoleLabel] != "true" && secret.Labels[EtcdRoleLabel] != "true") {
			continue
		}
		declared, err := ParseTaintsAnnotation(secret.Annotations)
		if err != nil {
			return nil, fmt.Errorf("parsing taints on plan secret %s/%s: %w", secret.Namespace, secret.Name, err)
		}
		for _, taint := range declared {
			// Do not make the bootstrap agent tolerate transient node health taints.
			if taints.IsTransient(taint) {
				continue
			}
			if err := validateBootstrapTaint(taint); err != nil {
				logrus.Warnf("[pre-bootstrap] invalid taint on plan secret %s/%s (key %q): %v", secret.Namespace, secret.Name, taint.Key, err)
			}
			key := taintKey{taint.Key, taint.Value, taint.Effect}
			if !seen[key] {
				seen[key] = true
				result = append(result, taint)
			}
		}
	}
	taints.Sort(result)
	return result, nil
}

func validateBootstrapTaint(taint corev1.Taint) error {
	if errs := content.IsLabelKey(taint.Key); len(errs) > 0 {
		return fmt.Errorf("invalid key: %s", strings.Join(errs, "; "))
	}
	if errs := content.IsLabelValue(taint.Value); len(errs) > 0 {
		return fmt.Errorf("invalid value %q: %s", taint.Value, strings.Join(errs, "; "))
	}
	switch taint.Effect {
	case corev1.TaintEffectNoSchedule, corev1.TaintEffectPreferNoSchedule, corev1.TaintEffectNoExecute:
		return nil
	default:
		return fmt.Errorf("invalid effect %q: expected NoSchedule, PreferNoSchedule or NoExecute", taint.Effect)
	}
}
