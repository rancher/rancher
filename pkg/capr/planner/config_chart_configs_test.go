package planner

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strings"
	"testing"

	rkev1 "github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1"
	"github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1/plan"
	"github.com/rancher/rancher/pkg/capr"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

const (
	testKubernetesVersion    = "v1.36.6+rke2r1"
	testOldKubernetesVersion = "v1.28.8+rke2r1"
	testK3sKubernetesVersion = "v1.36.6+k3s1"
)

func setupTestReleaseData(t *testing.T) {
	t.Helper()

	releaseData := fmt.Sprintf(`{
		"rke2": {
			"releases": [{
				"version": %q,
				"minChannelServerVersion": "v2.0.0",
				"maxChannelServerVersion": "v2.99.99",
				"serverArgs": {"server-arg": {"type": "string"}},
				"agentArgs": {"agent-arg": {"type": "string"}}
			}, {
				"version": %q,
				"minChannelServerVersion": "v2.0.0",
				"maxChannelServerVersion": "v2.99.99",
				"serverArgs": {"server-arg": {"type": "string"}},
				"agentArgs": {"agent-arg": {"type": "string"}}
			}]
		},
		"k3s": {
			"releases": [{
				"version": %q,
				"minChannelServerVersion": "v2.0.0",
				"maxChannelServerVersion": "v2.99.99",
				"serverArgs": {"server-arg": {"type": "string"}},
				"agentArgs": {"agent-arg": {"type": "string"}}
			}]
		}
	}`, testKubernetesVersion, testOldKubernetesVersion, testK3sKubernetesVersion)

	dataFile := path.Join(t.TempDir(), "data.json")
	require.NoError(t, os.WriteFile(dataFile, []byte(releaseData), 0o600))

	oldMetadataConfig := settings.RkeMetadataConfig.Get()
	oldServerVersion := settings.ServerVersion.Get()
	t.Cleanup(func() {
		_ = settings.RkeMetadataConfig.Set(oldMetadataConfig)
		_ = settings.ServerVersion.Set(oldServerVersion)
	})
	require.NoError(t, settings.RkeMetadataConfig.Set(fmt.Sprintf(`{"url":%q}`, dataFile)))
	require.NoError(t, settings.ServerVersion.Set("v2.15.0"))
}

type testHelmChartConfig struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		ValuesContent string `json:"valuesContent"`
		FailurePolicy string `json:"failurePolicy"`
	} `json:"spec"`
}

type wantHelmChartConfig struct {
	name          string
	failurePolicy string
	values        map[string]any
}

// newChartConfigControlPlane builds the control plane through JSON so that the
// chartConfigs field is exercised the same way it is read from the API. This
// keeps the regression focused on the planner rather than on the Go API type.
func newChartConfigControlPlane(t *testing.T, kubernetesVersion string, chartValues, chartConfigs map[string]any) *rkev1.RKEControlPlane {
	t.Helper()

	if kubernetesVersion == "" {
		kubernetesVersion = testKubernetesVersion
	}
	spec := map[string]any{
		"kubernetesVersion":     kubernetesVersion,
		"managementClusterName": "local",
	}
	if chartValues != nil {
		spec["chartValues"] = chartValues
	}
	if chartConfigs != nil {
		spec["chartConfigs"] = chartConfigs
	}

	raw := map[string]any{
		"apiVersion": "rke.cattle.io/v1",
		"kind":       "RKEControlPlane",
		"metadata": map[string]any{
			"name":      "test",
			"namespace": "fleet-default",
		},
		"spec": spec,
	}
	b, err := json.Marshal(raw)
	require.NoError(t, err)

	var controlPlane rkev1.RKEControlPlane
	require.NoError(t, json.Unmarshal(b, &controlPlane))
	return &controlPlane
}

func renderedChartConfigs(t *testing.T, nodePlan plan.NodePlan, controlPlane *rkev1.RKEControlPlane) []testHelmChartConfig {
	t.Helper()

	require.Len(t, nodePlan.Files, 1)
	expectedPath := path.Join(capr.GetDistroDataDir(controlPlane), "server/manifests/rancher/managed-chart-config.yaml")
	require.Equal(t, expectedPath, nodePlan.Files[0].Path)

	contents, err := base64.StdEncoding.DecodeString(nodePlan.Files[0].Content)
	require.NoError(t, err)

	var chartConfigs []testHelmChartConfig
	for _, document := range strings.Split(string(contents), "\n---\n") {
		if strings.TrimSpace(document) == "" {
			continue
		}
		var chartConfig testHelmChartConfig
		require.NoError(t, yaml.Unmarshal([]byte(document), &chartConfig))
		chartConfigs = append(chartConfigs, chartConfig)
	}
	return chartConfigs
}

func TestAddChartConfigsFailurePolicy(t *testing.T) {
	setupTestReleaseData(t)

	tests := []struct {
		name              string
		kubernetesVersion string
		chartValues       map[string]any
		chartConfigs      map[string]any
		want              []wantHelmChartConfig
	}{
		{
			name: "failure policy without chart values",
			chartConfigs: map[string]any{
				"rke2-cilium": map[string]any{"failurePolicy": "abort"},
			},
			want: []wantHelmChartConfig{
				{name: "rke2-cilium", failurePolicy: "abort"},
			},
		},
		{
			name: "failure policy merged with chart values",
			chartValues: map[string]any{
				"rke2-cilium": map[string]any{"kubeProxyReplacement": true},
			},
			chartConfigs: map[string]any{
				"rke2-cilium": map[string]any{"failurePolicy": "abort"},
			},
			want: []wantHelmChartConfig{
				{
					name:          "rke2-cilium",
					failurePolicy: "abort",
					values: map[string]any{
						"kubeProxyReplacement": true,
						"global": map[string]any{
							"cattle": map[string]any{"clusterId": "local"},
						},
					},
				},
			},
		},
		{
			name: "chart values keep the bundled retry policy",
			chartValues: map[string]any{
				"rke2-coredns": map[string]any{"replicas": float64(2)},
			},
			want: []wantHelmChartConfig{
				{
					name:          "rke2-coredns",
					failurePolicy: "retry",
					values: map[string]any{
						"replicas": float64(2),
						"global": map[string]any{
							"cattle": map[string]any{"clusterId": "local"},
						},
					},
				},
			},
		},
		{
			name:              "k3s keeps the bundled retry policy",
			kubernetesVersion: testK3sKubernetesVersion,
			chartValues: map[string]any{
				"rke2-coredns": map[string]any{"replicas": float64(2)},
			},
			want: []wantHelmChartConfig{
				{
					name:          "rke2-coredns",
					failurePolicy: "retry",
					values: map[string]any{
						"replicas": float64(2),
						"global": map[string]any{
							"cattle": map[string]any{"clusterId": "local"},
						},
					},
				},
			},
		},
		{
			name:              "older releases keep the existing output",
			kubernetesVersion: testOldKubernetesVersion,
			chartValues: map[string]any{
				"rke2-coredns": map[string]any{"replicas": float64(2)},
			},
			want: []wantHelmChartConfig{
				{
					name: "rke2-coredns",
					values: map[string]any{
						"replicas": float64(2),
						"global": map[string]any{
							"cattle": map[string]any{"clusterId": "local"},
						},
					},
				},
			},
		},
		{
			name: "charts are the union of both maps",
			chartValues: map[string]any{
				"rke2-cilium":  map[string]any{},
				"rke2-coredns": map[string]any{"replicas": float64(2)},
			},
			chartConfigs: map[string]any{
				"rke2-canal":  map[string]any{"failurePolicy": "reinstall"},
				"rke2-cilium": map[string]any{"failurePolicy": "abort"},
			},
			want: []wantHelmChartConfig{
				{name: "rke2-canal", failurePolicy: "reinstall"},
				{
					name:          "rke2-cilium",
					failurePolicy: "abort",
					values: map[string]any{
						"global": map[string]any{
							"cattle": map[string]any{"clusterId": "local"},
						},
					},
				},
				{
					name:          "rke2-coredns",
					failurePolicy: "retry",
					values: map[string]any{
						"replicas": float64(2),
						"global": map[string]any{
							"cattle": map[string]any{"clusterId": "local"},
						},
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			controlPlane := newChartConfigControlPlane(t, tt.kubernetesVersion, tt.chartValues, tt.chartConfigs)

			nodePlan, err := (&Planner{}).addChartConfigs(plan.NodePlan{}, controlPlane, &planEntry{})
			require.NoError(t, err)

			got := renderedChartConfigs(t, nodePlan, controlPlane)
			require.Len(t, got, len(tt.want))
			for i := range tt.want {
				assert.Equal(t, tt.want[i].name, got[i].Metadata.Name, "chart config %d name", i)
				assert.Equal(t, tt.want[i].failurePolicy, got[i].Spec.FailurePolicy, "chart config %d failure policy", i)

				if tt.want[i].values == nil {
					assert.Empty(t, got[i].Spec.ValuesContent, "chart config %d values content", i)
					continue
				}
				var values map[string]any
				require.NoError(t, json.Unmarshal([]byte(got[i].Spec.ValuesContent), &values))
				assert.Equal(t, tt.want[i].values, values, "chart config %d values content", i)
			}
		})
	}
}
