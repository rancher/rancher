package image

import (
	"testing"

	v1 "github.com/rancher/rancher/pkg/apis/provisioning.cattle.io/v1"
	rkev1 "github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/stretchr/testify/assert"
)

// TestResolveAssetsImageWithCluster covers the assets image of a v2 cluster. The Rancher chart writes the system
// default registry into the charts-image setting (CATTLE_CHARTS_IMAGE), unlike the agent image, so the setting can
// already start with a registry. The image of a cluster must then use the registry of the cluster, and never the two
// of them one after the other (rancher/rancher#59168).
func TestResolveAssetsImageWithCluster(t *testing.T) {
	const assets = "rancher/rancher-assets:v2.16-20261126T1714Z"

	withRegistry := func(registry string) *v1.Cluster {
		return &v1.Cluster{
			Spec: v1.ClusterSpec{
				RKEConfig: &v1.RKEConfig{
					ClusterConfiguration: rkev1.ClusterConfiguration{
						MachineGlobalConfig: rkev1.GenericMap{
							Data: map[string]any{"system-default-registry": registry},
						},
					},
				},
			},
		}
	}
	withoutRegistry := &v1.Cluster{Spec: v1.ClusterSpec{RKEConfig: nil}}

	tests := []struct {
		name        string
		global      string
		chartsImage string
		cluster     *v1.Cluster
		want        string
	}{
		{
			name:        "the registry of the cluster replaces the system default one that the setting has",
			global:      "r1.com",
			chartsImage: "r1.com/" + assets,
			cluster:     withRegistry("r2.com"),
			want:        "r2.com/" + assets,
		},
		{
			name:        "a cluster without a registry of its own keeps the system default one",
			global:      "r1.com",
			chartsImage: "r1.com/" + assets,
			cluster:     withoutRegistry,
			want:        "r1.com/" + assets,
		},
		{
			name:        "a system default registry with a port",
			global:      "r1.local:5000",
			chartsImage: "r1.local:5000/" + assets,
			cluster:     withRegistry("r2.com"),
			want:        "r2.com/" + assets,
		},
		{
			name:        "a system default registry with a path",
			global:      "harbor.local/proxy",
			chartsImage: "harbor.local/proxy/" + assets,
			cluster:     withRegistry("r2.com"),
			want:        "r2.com/" + assets,
		},
		{
			name:        "a system default registry with no dot and no port",
			global:      "custom-registry",
			chartsImage: "custom-registry/" + assets,
			cluster:     withRegistry("r2.com"),
			want:        "r2.com/" + assets,
		},
		{
			name:        "no system default registry and a setting without one (an install without the chart)",
			global:      "",
			chartsImage: assets,
			cluster:     withRegistry("r2.com"),
			want:        "r2.com/" + assets,
		},
		{
			name:        "no registry anywhere",
			global:      "",
			chartsImage: assets,
			cluster:     withoutRegistry,
			want:        assets,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withGlobalRegistry(t, tt.global)
			withChartsImage(t, tt.chartsImage)

			assert.Equal(t, tt.want, ResolveAssetsImageWithCluster(tt.cluster))
		})
	}
}

// withChartsImage sets the charts-image setting for the test and puts its previous value back after it.
func withChartsImage(t *testing.T, image string) {
	t.Helper()
	orig := settings.AssetsImage.Get()
	if err := settings.AssetsImage.Set(image); err != nil {
		t.Fatalf("failed to set AssetsImage: %v", err)
	}
	t.Cleanup(func() {
		if err := settings.AssetsImage.Set(orig); err != nil {
			t.Logf("failed to restore AssetsImage: %v", err)
		}
	})
}
