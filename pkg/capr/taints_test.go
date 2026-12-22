package capr

import (
	"fmt"
	"testing"

	corefakes "github.com/rancher/rancher/pkg/generated/norman/core/v1/fakes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	capi "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func TestBootstrapTaints(t *testing.T) {
	server := func(name, cluster, role, annotation string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "fleet-default", Name: name,
				Labels:      map[string]string{ClusterNameLabel: cluster, role: "true"},
				Annotations: map[string]string{TaintsAnnotation: annotation},
			},
			Type: SecretTypeMachinePlan,
		}
	}
	items := []*corev1.Secret{
		server("cp", "test", ControlPlaneRoleLabel, `[{"key":"z","value":"one","effect":"NoExecute"},{"key":"node.kubernetes.io/not-ready","effect":"NoSchedule"}]`),
		server("etcd", "test", EtcdRoleLabel, `[{"key":"a","effect":"NoSchedule"},{"key":"z","value":"one","effect":"NoExecute"},{"key":"z","value":"two","effect":"NoExecute"}]`),
		server("worker", "test", WorkerRoleLabel, `[{"key":"worker","effect":"NoSchedule"}]`),
		server("other", "other", ControlPlaneRoleLabel, `[{"key":"other","effect":"NoSchedule"}]`),
		server("unrelated-secret", "test", ControlPlaneRoleLabel, `not json`),
	}
	items[4].Type = corev1.SecretTypeOpaque
	lister := &corefakes.SecretListerMock{ListFunc: func(namespace string, selector labels.Selector) ([]*corev1.Secret, error) {
		var result []*corev1.Secret
		for _, secret := range items {
			if secret.Namespace == namespace && selector.Matches(labels.Set(secret.Labels)) {
				result = append(result, secret)
			}
		}
		return result, nil
	}}
	want := []corev1.Taint{
		{Key: "a", Effect: corev1.TaintEffectNoSchedule},
		{Key: "z", Value: "one", Effect: corev1.TaintEffectNoExecute},
		{Key: "z", Value: "two", Effect: corev1.TaintEffectNoExecute},
	}
	for i := 0; i < 10; i++ {
		got, err := BootstrapTaints(lister, "fleet-default", "test")
		require.NoError(t, err)
		assert.Equal(t, want, got)
		items[0], items[1] = items[1], items[0]
	}

	items = append(items, server("typo", "test", ControlPlaneRoleLabel, `[{"key":"dedicated","value":"infra","effect":"NoExcute"}]`))
	got, err := BootstrapTaints(lister, "fleet-default", "test")
	require.NoError(t, err)
	assert.Contains(t, got, corev1.Taint{Key: "dedicated", Value: "infra", Effect: "NoExcute"})

	items[len(items)-1] = server("invalid", "test", ControlPlaneRoleLabel, "invalid")
	_, err = BootstrapTaints(lister, "fleet-default", "test")
	require.ErrorContains(t, err, "plan secret fleet-default/invalid")

	_, err = BootstrapTaints(lister, "", "test")
	require.Error(t, err)
	lister.ListFunc = func(string, labels.Selector) ([]*corev1.Secret, error) { return nil, fmt.Errorf("list failed") }
	_, err = BootstrapTaints(lister, "fleet-default", "test")
	require.ErrorContains(t, err, "list failed")
}

func TestGetExpectedDefaultTaints(t *testing.T) {
	tests := []struct {
		name           string
		machineLabels  map[string]string
		runtime        string
		expectedTaints []corev1.Taint
	}{
		{
			name: "worker role only - no taints",
			machineLabels: map[string]string{
				WorkerRoleLabel: "true",
			},
			runtime:        RuntimeRKE2,
			expectedTaints: nil,
		},
		{
			name: "control plane + worker - no taints",
			machineLabels: map[string]string{
				ControlPlaneRoleLabel: "true",
				WorkerRoleLabel:       "true",
			},
			runtime:        RuntimeRKE2,
			expectedTaints: nil,
		},
		{
			name: "control plane only (RKE2) - control-plane taint",
			machineLabels: map[string]string{
				ControlPlaneRoleLabel: "true",
			},
			runtime: RuntimeRKE2,
			expectedTaints: []corev1.Taint{
				{
					Key:    "node-role.kubernetes.io/control-plane",
					Effect: corev1.TaintEffectNoSchedule,
				},
			},
		},
		{
			name: "etcd only (RKE2) - etcd taint",
			machineLabels: map[string]string{
				EtcdRoleLabel: "true",
			},
			runtime: RuntimeRKE2,
			expectedTaints: []corev1.Taint{
				{
					Key:    "node-role.kubernetes.io/etcd",
					Effect: corev1.TaintEffectNoExecute,
				},
			},
		},
		{
			name: "control plane + etcd (RKE2) - both taints",
			machineLabels: map[string]string{
				ControlPlaneRoleLabel: "true",
				EtcdRoleLabel:         "true",
			},
			runtime: RuntimeRKE2,
			expectedTaints: []corev1.Taint{
				{
					Key:    "node-role.kubernetes.io/etcd",
					Effect: corev1.TaintEffectNoExecute,
				},
				{
					Key:    "node-role.kubernetes.io/control-plane",
					Effect: corev1.TaintEffectNoSchedule,
				},
			},
		},
		{
			name: "control plane + etcd (K3s) - only control-plane taint",
			machineLabels: map[string]string{
				ControlPlaneRoleLabel: "true",
				EtcdRoleLabel:         "true",
			},
			runtime: RuntimeK3S,
			expectedTaints: []corev1.Taint{
				{
					Key:    "node-role.kubernetes.io/control-plane",
					Effect: corev1.TaintEffectNoSchedule,
				},
			},
		},
		{
			name: "etcd only (K3s split roles) - etcd taint",
			machineLabels: map[string]string{
				EtcdRoleLabel: "true",
			},
			runtime: RuntimeK3S,
			expectedTaints: []corev1.Taint{
				{
					Key:    "node-role.kubernetes.io/etcd",
					Effect: corev1.TaintEffectNoExecute,
				},
			},
		},
		{
			name: "control plane only (K3s split roles) - control-plane taint",
			machineLabels: map[string]string{
				ControlPlaneRoleLabel: "true",
			},
			runtime: RuntimeK3S,
			expectedTaints: []corev1.Taint{
				{
					Key:    "node-role.kubernetes.io/control-plane",
					Effect: corev1.TaintEffectNoSchedule,
				},
			},
		},
		{
			name: "all roles - no taints (worker role present)",
			machineLabels: map[string]string{
				ControlPlaneRoleLabel: "true",
				EtcdRoleLabel:         "true",
				WorkerRoleLabel:       "true",
			},
			runtime:        RuntimeRKE2,
			expectedTaints: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			machine := &capi.Machine{
				ObjectMeta: metav1.ObjectMeta{
					Labels: tt.machineLabels,
				},
			}

			taints := GetExpectedDefaultTaints(machine, tt.runtime)

			assert.Equal(t, len(tt.expectedTaints), len(taints), "taint count mismatch")

			// Check that all expected taints are present
			for _, expectedTaint := range tt.expectedTaints {
				found := false
				for _, taint := range taints {
					if taint.Key == expectedTaint.Key && taint.Effect == expectedTaint.Effect {
						found = true
						break
					}
				}
				assert.True(t, found, "expected taint not found: %s:%s", expectedTaint.Key, expectedTaint.Effect)
			}
		})
	}
}

func TestIsDefaultTaint(t *testing.T) {
	tests := []struct {
		name      string
		taint     corev1.Taint
		isDefault bool
	}{
		{
			name: "control-plane taint is default",
			taint: corev1.Taint{
				Key:    "node-role.kubernetes.io/control-plane",
				Effect: corev1.TaintEffectNoSchedule,
			},
			isDefault: true,
		},
		{
			name: "etcd taint is default",
			taint: corev1.Taint{
				Key:    "node-role.kubernetes.io/etcd",
				Effect: corev1.TaintEffectNoExecute,
			},
			isDefault: true,
		},
		{
			name: "custom taint is not default",
			taint: corev1.Taint{
				Key:    "custom-taint",
				Effect: corev1.TaintEffectNoSchedule,
			},
			isDefault: false,
		},
		{
			name: "control-plane with wrong effect is not default",
			taint: corev1.Taint{
				Key:    "node-role.kubernetes.io/control-plane",
				Effect: corev1.TaintEffectNoExecute,
			},
			isDefault: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsDefaultTaint(tt.taint)
			assert.Equal(t, tt.isDefault, result)
		})
	}
}

func TestParseTaintsAnnotation(t *testing.T) {
	tests := []struct {
		name        string
		annotations map[string]string
		expected    []corev1.Taint
		expectError bool
	}{
		{
			name:        "no annotation",
			annotations: map[string]string{},
			expected:    nil,
			expectError: false,
		},
		{
			name: "empty annotation",
			annotations: map[string]string{
				TaintsAnnotation: "",
			},
			expected:    nil,
			expectError: false,
		},
		{
			name: "valid taints",
			annotations: map[string]string{
				TaintsAnnotation: `[{"key":"custom-taint","effect":"NoSchedule"}]`,
			},
			expected: []corev1.Taint{
				{
					Key:    "custom-taint",
					Effect: corev1.TaintEffectNoSchedule,
				},
			},
			expectError: false,
		},
		{
			name: "invalid json",
			annotations: map[string]string{
				TaintsAnnotation: "invalid-json",
			},
			expected:    nil,
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			taints, err := ParseTaintsAnnotation(tt.annotations)

			if tt.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expected, taints)
			}
		})
	}
}
