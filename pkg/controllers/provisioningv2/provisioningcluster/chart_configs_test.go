package provisioningcluster

import (
	"encoding/json"
	"testing"

	provv1 "github.com/rancher/rancher/pkg/apis/provisioning.cattle.io/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func clusterSpecFromJSON(t *testing.T, raw map[string]any) provv1.ClusterSpec {
	t.Helper()

	b, err := json.Marshal(raw)
	require.NoError(t, err)

	var spec provv1.ClusterSpec
	require.NoError(t, json.Unmarshal(b, &spec))
	return spec
}

func chartConfigsFromSpec(t *testing.T, spec provv1.ClusterSpec) map[string]any {
	t.Helper()

	b, err := json.Marshal(spec)
	require.NoError(t, err)

	var raw map[string]any
	require.NoError(t, json.Unmarshal(b, &raw))
	if raw["rkeConfig"] == nil {
		return nil
	}
	chartConfigs, _ := raw["rkeConfig"].(map[string]any)["chartConfigs"].(map[string]any)
	return chartConfigs
}

func TestReconcileClusterSpecEtcdRestoreChartConfigs(t *testing.T) {
	tests := []struct {
		name           string
		current        map[string]any
		desired        map[string]any
		expectedChange bool
		expected       map[string]any
	}{
		{
			name:    "adds chart configs",
			current: map[string]any{"rkeConfig": map[string]any{}},
			desired: map[string]any{
				"rkeConfig": map[string]any{
					"chartConfigs": map[string]any{
						"rke2-cilium": map[string]any{"failurePolicy": "abort"},
					},
				},
			},
			expectedChange: true,
			expected: map[string]any{
				"rke2-cilium": map[string]any{"failurePolicy": "abort"},
			},
		},
		{
			name: "updates chart configs",
			current: map[string]any{
				"rkeConfig": map[string]any{
					"chartConfigs": map[string]any{
						"rke2-cilium": map[string]any{"failurePolicy": "reinstall"},
					},
				},
			},
			desired: map[string]any{
				"rkeConfig": map[string]any{
					"chartConfigs": map[string]any{
						"rke2-cilium": map[string]any{"failurePolicy": "abort"},
					},
				},
			},
			expectedChange: true,
			expected: map[string]any{
				"rke2-cilium": map[string]any{"failurePolicy": "abort"},
			},
		},
		{
			name: "removes chart configs",
			current: map[string]any{
				"rkeConfig": map[string]any{
					"chartConfigs": map[string]any{
						"rke2-cilium": map[string]any{"failurePolicy": "abort"},
					},
				},
			},
			desired:        map[string]any{"rkeConfig": map[string]any{}},
			expectedChange: true,
		},
		{
			name: "unchanged chart configs",
			current: map[string]any{
				"rkeConfig": map[string]any{
					"chartConfigs": map[string]any{
						"rke2-cilium": map[string]any{"failurePolicy": "abort"},
					},
				},
			},
			desired: map[string]any{
				"rkeConfig": map[string]any{
					"chartConfigs": map[string]any{
						"rke2-cilium": map[string]any{"failurePolicy": "abort"},
					},
				},
			},
			expectedChange: false,
			expected: map[string]any{
				"rke2-cilium": map[string]any{"failurePolicy": "abort"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cluster := &provv1.Cluster{Spec: clusterSpecFromJSON(t, tt.current)}
			desired := clusterSpecFromJSON(t, tt.desired)

			changed := reconcileClusterSpecEtcdRestore(cluster, desired)
			assert.Equal(t, tt.expectedChange, changed)
			assert.Equal(t, tt.expected, chartConfigsFromSpec(t, cluster.Spec))
		})
	}
}
