package systemtemplate

import (
	"testing"

	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGetDesiredAssetsImage covers the assets image of a downstream cluster. The Rancher chart writes the system
// default registry into the charts-image setting (CATTLE_CHARTS_IMAGE), unlike the agent image, so the setting can
// already start with a registry. The image of a cluster must then use the registry of the cluster, and never the two
// of them one after the other (rancher/rancher#59168).
func TestGetDesiredAssetsImage(t *testing.T) {
	const assets = "rancher/rancher-assets:v2.16-20261126T1714Z"

	imported := func(registry string) *apimgmtv3.Cluster {
		cluster := &apimgmtv3.Cluster{}
		cluster.Name = "c-test"
		if registry != "" {
			cluster.Spec.ImportedConfig = &apimgmtv3.ImportedConfig{PrivateRegistryURL: registry}
		}
		return cluster
	}

	tests := []struct {
		name                  string
		systemDefaultRegistry string
		chartsImage           string
		cluster               *apimgmtv3.Cluster
		want                  string
	}{
		{
			name:                  "the registry of the cluster replaces the system default one that the setting has",
			systemDefaultRegistry: "r1.com",
			chartsImage:           "r1.com/" + assets,
			cluster:               imported("r2.com"),
			want:                  "r2.com/" + assets,
		},
		{
			name:                  "a cluster without a registry of its own keeps the system default one",
			systemDefaultRegistry: "r1.com",
			chartsImage:           "r1.com/" + assets,
			cluster:               imported(""),
			want:                  "r1.com/" + assets,
		},
		{
			name:                  "a system default registry with a port",
			systemDefaultRegistry: "r1.local:5000",
			chartsImage:           "r1.local:5000/" + assets,
			cluster:               imported("r2.com"),
			want:                  "r2.com/" + assets,
		},
		{
			name:                  "a system default registry with a path",
			systemDefaultRegistry: "harbor.local/proxy",
			chartsImage:           "harbor.local/proxy/" + assets,
			cluster:               imported("r2.com"),
			want:                  "r2.com/" + assets,
		},
		{
			name:                  "a system default registry with no dot and no port",
			systemDefaultRegistry: "custom-registry",
			chartsImage:           "custom-registry/" + assets,
			cluster:               imported("r2.com"),
			want:                  "r2.com/" + assets,
		},
		{
			name:                  "no system default registry and a setting without one (an install without the chart)",
			systemDefaultRegistry: "",
			chartsImage:           assets,
			cluster:               imported("r2.com"),
			want:                  "r2.com/" + assets,
		},
		{
			name:                  "no registry anywhere",
			systemDefaultRegistry: "",
			chartsImage:           assets,
			cluster:               imported(""),
			want:                  assets,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setSetting(t, settings.SystemDefaultRegistry, tt.systemDefaultRegistry)
			setSetting(t, settings.AssetsImage, tt.chartsImage)

			assert.Equal(t, tt.want, GetDesiredAssetsImage(tt.cluster))
		})
	}
}

// TestGetDesiredAssetsImageThatTheClusterNames covers the images that the cluster names itself: they are used as they
// are, whatever the registries.
func TestGetDesiredAssetsImageThatTheClusterNames(t *testing.T) {
	setSetting(t, settings.SystemDefaultRegistry, "r1.com")
	setSetting(t, settings.AssetsImage, "r1.com/rancher/rancher-assets:v2.16-20261126T1714Z")

	desired := &apimgmtv3.Cluster{}
	desired.Spec.ImportedConfig = &apimgmtv3.ImportedConfig{PrivateRegistryURL: "r2.com"}
	desired.Spec.DesiredAssetsImage = "mine.io/rancher/rancher-assets:custom"
	assert.Equal(t, "mine.io/rancher/rancher-assets:custom", GetDesiredAssetsImage(desired), "a desired image is used as it is")

	override := desired.DeepCopy()
	override.Spec.AssetsImageOverride = "override.io/rancher/rancher-assets:custom"
	assert.Equal(t, "override.io/rancher/rancher-assets:custom", GetDesiredAssetsImage(override), "the override wins")

	fixed := desired.DeepCopy()
	fixed.Spec.DesiredAssetsImage = "fixed"
	assert.Equal(t, "r2.com/rancher/rancher-assets:v2.16-20261126T1714Z", GetDesiredAssetsImage(fixed), "fixed is resolved like an empty one")
}

// setSetting sets a setting for the test and puts its previous value back after it.
func setSetting(t *testing.T, setting settings.Setting, value string) {
	t.Helper()
	previous := setting.Get()
	require.NoError(t, setting.Set(value))
	t.Cleanup(func() { require.NoError(t, setting.Set(previous)) })
}
