package content

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/rancher/apiserver/pkg/apierror"
	v1 "github.com/rancher/rancher/pkg/apis/catalog.cattle.io/v1"
	"github.com/rancher/rancher/pkg/catalogv2/git"
	"github.com/rancher/rancher/pkg/catalogv2/internal/cache"
	catalogcontrollers "github.com/rancher/rancher/pkg/generated/controllers/catalog.cattle.io/v1"
	"github.com/rancher/rancher/pkg/settings"
	corecontrollers "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
	"github.com/rancher/wrangler/v3/pkg/schemas/validation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	repo "helm.sh/helm/v4/pkg/repo/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func TestFilterReleasesSemver(t *testing.T) {
	tests := []struct {
		testName               string
		chartVersionAnnotation string
		rancherVersion         string
		expectedPass           bool
	}{
		{
			"rancher version in range comparison with `>= <`style comparison",
			">= 2.5.0-alpha3 <2.6.0",
			"v2.5.0+123",
			true,
		},
		{
			"rancher version in range comparison with `> <`style comparison",
			">2.5.0 <2.6.0",
			"v2.5.7",
			true,
		},
		{
			"rancher version in range comparison with `> <=`style comparison",
			">2.5.0-rc1 <=2.6.0-0",
			"v2.5.0-rc2", //SemVer comparisons using constraints with prerelease will be evaluated using an ASCII sort order, per the spec
			true,
		},
		{
			"rancher version in range comparison with `>= <=`style comparison",
			">=2.5.0-alpha2 <=2.6.0",
			"v2.5.0", //Pre-release versions would be skipped with this comparison
			true,
		},
		{
			"rancher version in range comparison with `~` style comparison",
			"~2.5.x", //equivalent to ">= 2.5.0 < 2.6.0"
			"v2.5.7",
			true,
		},
		{
			"rancher version in range comparison with `<` style comparison",
			"<2.6.001",
			"v2.6.000",
			true,
		},
		{
			"rancher version in range comparison with `<=` style comparison",
			"<=2.5.8-rc7",
			"v2.5.8-rc2+123", //SemVer comparisons using constraints with prerelease will be evaluated using an ASCII sort order, per the spec
			true,
		},
		{
			"rancher version in range comparison with `>=` style comparison",
			">= 2.4.3-r8",
			"v2.4.3-r9",
			true,
		},
		{
			"rancher version in range comparison with `>` style comparison",
			">2.4.3",
			"v2.4.4",
			true,
		},
		{
			"rancher version in range comparison with `-` style comparison",
			"2.5 - 2.6.3", //equivalent to ">= 2.5 <= 2.6.3"
			"v2.5.9",
			true,
		},
		{
			"rancher version in range comparison with `^` style comparison",
			"^2.7.5", //equivalent to ">= 2.7.5, < 2.8.0"
			"v2.7.8",
			true,
		},
		{
			"rancher version out of range comparison with `>= <`style comparison",
			">= 2.5.0-alpha3 <2.6.0-0",
			"v2.5.0-alpha2", //SemVer comparisons using constraints with prerelease will be evaluated using an ASCII sort order, per the spec
			false,
		},
		{
			"rancher prerelease version in range comparison with `>= <`style comparison",
			">= 2.5.0-alpha3 <2.6.0-0",
			"v2.5.0-alpha4", //SemVer comparisons using constraints with prerelease will be evaluated using an ASCII sort order, per the spec
			true,
		},
		{
			"rancher version out of range comparison with `> <`style comparison",
			">2.5.0 <2.6.0",
			"v2.5.3-alpha3",
			true,
		},
		{
			"rancher version out of range comparison with `> <=`style comparison",
			"> 2.5.0-alpha <=2.6.0",
			"v2.5.1-alpha",
			true,
		},
		{
			"rancher version out of range comparison with `>= <=`style comparison",
			">=2.5.0-rc1 <=2.6.0",
			"v2.4.2", //Pre-release versions would be skipped with this comparison
			false,
		},
		{
			"rancher version out of range comparison with `~` style comparison",
			"~2.5.040", //equivalent to >= 2.5.0, < 2.6.0
			"v2.5.039",
			false,
		},
		{
			"rancher version out of range comparison with `<` style comparison",
			"<2.6.0-alpha",
			"v2.7.3",
			false,
		},
		{
			"rancher version out of range comparison with `<=` style comparison",
			"<=2.6.0",
			"v2.6.1",
			false,
		},
		{
			"rancher version out of range comparison with `>=` style comparison",
			">= 2.4.3",
			"v2.4.2-alpha1",
			false,
		},
		{
			"rancher version out of range comparison with `>` style comparison",
			">2.4.3",
			"v2.4.3",
			false,
		},
		{
			"rancher version out range comparison with `-` style comparison",
			"2.5 - 2.6.3", //equivalent to ">= 2.5 <= 2.6.3"
			"v2.4.9",
			false,
		},
		{
			"rancher version out range comparison with `^` style comparison",
			"^2.7.x", //equivalent to ">= 2.7.0 < 3.0.0"
			"v3.0.0",
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			indexFile := repo.IndexFile{
				Entries: map[string]repo.ChartVersions{
					"test-chart": {
						{
							Metadata: &chart.Metadata{
								Name:    "test-chart",
								Version: "1.0.0",
								Annotations: map[string]string{
									"catalog.cattle.io/rancher-version": tt.chartVersionAnnotation,
								},
							},
							URLs:    nil,
							Created: time.Time{},
							Removed: false,
							Digest:  "",
						},
					},
				},
			}
			filteredIndexFile := repo.IndexFile{
				Entries: map[string]repo.ChartVersions{
					"test-chart": {
						{
							Metadata: &chart.Metadata{
								Name:    "test-chart",
								Version: "1.0.0",
								Annotations: map[string]string{
									"catalog.cattle.io/rancher-version": tt.chartVersionAnnotation,
								},
							},
							URLs:    nil,
							Created: time.Time{},
							Removed: false,
							Digest:  "",
						},
					},
				},
			}
			contentManager := Manager{}
			settings.ServerVersion.Set(tt.rancherVersion)
			contentManager.filterReleases(&filteredIndexFile, nil, false)
			result := reflect.DeepEqual(indexFile, filteredIndexFile)
			assert.Equal(t, tt.expectedPass, result)
			if result != tt.expectedPass {
				t.Logf("Expected %v, got %v for %s with rancher version %s", tt.expectedPass, result, tt.chartVersionAnnotation, tt.rancherVersion)
			}
		})
	}
}

func TestFilteringReleases(t *testing.T) {
	tests := []struct {
		testName                    string
		chartVersionAnnotation      string
		rancherVersion              string
		kubernetesVersionAnnotation string
		kubernetesVersion           string
		skipFiltering               bool
		expectedPass                bool
	}{
		{
			"Index with chart that has no filters and skips filtering",
			"",
			"",
			"",
			"",
			true,
			true,
		},
		{
			"Index with chart that has rancher-version annotation filter and skips filtering",
			">= 2.5.0-alpha3 <2.6.0",
			"v2.5.0+123",
			"",
			"v1.21.0",
			true,
			true,
		},
		{
			"Index with chart that has kubernetes version filter and skips filtering",
			"",
			"v2.5.7",
			"v1.20.0",
			"v1.21.0",
			true,
			true,
		},
		{
			"Index with chart that has kubernetes version and rancher-version annotation filter and skips filtering",
			">2.5.0-rc1 <=2.6.0-0",
			"v2.5.0-rc2",
			"v1.20.0",
			"v1.21.0",
			true,
			true,
		},
		{
			"Index with chart that has no filters and applies filters",
			"",
			"",
			"",
			"",
			false,
			true,
		},
		{
			"Index with chart that has rancher-version annotation filter and applies filtering",
			">= 2.5.0-alpha3 <2.6.0",
			"v2.5.0+123",
			"",
			"v1.21.0",
			false,
			true,
		},
		{
			"Index with chart that has kubernetes version filter and applies filtering",
			"",
			"v2.5.7",
			"v1.20.0",
			"v1.21.0",
			false,
			false,
		},
		{
			"Index with chart that has kubernetes version and rancher-version annotation filter and applies filtering",
			">2.5.0-rc1 <=2.6.0-0",
			"v2.5.0-rc2",
			"v1.20.0",
			"v1.21.0",
			false,
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			indexFile := repo.IndexFile{
				Entries: map[string]repo.ChartVersions{
					"test-chart": {
						{
							Metadata: &chart.Metadata{
								Name:    "test-chart",
								Version: "1.0.0",
								Annotations: map[string]string{
									"catalog.cattle.io/rancher-version": tt.chartVersionAnnotation,
								},
								KubeVersion: tt.kubernetesVersionAnnotation,
							},
							URLs:    nil,
							Created: time.Time{},
							Removed: false,
							Digest:  "",
						},
					},
				},
			}
			filteredIndexFile := repo.IndexFile{
				Entries: map[string]repo.ChartVersions{
					"test-chart": {
						{
							Metadata: &chart.Metadata{
								Name:    "test-chart",
								Version: "1.0.0",
								Annotations: map[string]string{
									"catalog.cattle.io/rancher-version": tt.chartVersionAnnotation,
								},
								KubeVersion: tt.kubernetesVersionAnnotation,
							},
							URLs:    nil,
							Created: time.Time{},
							Removed: false,
							Digest:  "",
						},
					},
				},
			}
			contentManager := Manager{}
			settings.ServerVersion.Set(tt.rancherVersion)
			kubeVersion, _ := semver.NewVersion(tt.kubernetesVersion)
			contentManager.filterReleases(&filteredIndexFile, kubeVersion, tt.skipFiltering)
			result := reflect.DeepEqual(indexFile, filteredIndexFile)
			assert.Equal(t, tt.expectedPass, result)
			if result != tt.expectedPass {
				t.Logf("Expected %v, got %v for %s with rancher version %s", tt.expectedPass, result, tt.chartVersionAnnotation, tt.rancherVersion)
			}
		})
	}
}
func TestFilteringReleaseKubeVersionAnnotation(t *testing.T) {
	tests := []struct {
		testName                   string
		chartVersionAnnotation     string
		rancherVersion             string
		ChartKubeVersionAnnotation string
		kubernetesVersion          string
		skipFiltering              bool
		expectedPass               bool
	}{
		{
			"Index with chart that has no filters and skips filtering",
			"",
			"",
			"",
			"",
			true,
			true,
		},
		{
			"Index with chart that has kube-version annotation filter and skips filtering",
			"",
			"v2.5.0+123",
			"1.18 - 1.20",
			"v1.21.0",
			true,
			true,
		},
		{
			"Index with chart that has kube-version annotation filter - case 1",
			"",
			"v2.5.0+123",
			"1.18 - 1.20",
			"v1.21.0",
			false,
			false,
		},
		{
			"Index with chart that has kube-version annotation filter - case 2",
			"",
			"v2.5.0+123",
			"1.18 - 1.21",
			"v1.21.0",
			false,
			true,
		},
		{
			"Index with chart that has kube-version annotation filter - case 3",
			"",
			"v2.5.0+123",
			" = 1.20",
			"v1.21.0",
			false,
			false,
		},
		{
			"Index with chart that has kube-version annotation filter - case 4",
			"",
			"v2.5.0+123",
			" = 1.21.1",
			"v1.21.0",
			false,
			false,
		},
		{
			"Index with chart that has kube-version annotation filter - case 5",
			"",
			"v2.5.0+123",
			" >= 1.21",
			"v1.21.0",
			false,
			true,
		},
		{
			"Index with chart that has kube-version annotation filter - case 6",
			"",
			"v2.5.0+123",
			" <= 1.22",
			"v1.21.0",
			false,
			true,
		},
		{
			"Index with chart that has kube-version annotation filter - case 7",
			"",
			"v2.5.0+123",
			" < 1.22.0-0",
			"v1.21.0",
			false,
			true,
		},
		{
			"Index with chart that has kube-version annotation filter - case 7",
			"",
			"v2.5.0+123",
			">= 1.19, <= 1.21",
			"v1.21.0",
			false,
			true,
		},
		{
			"Index with chart that has kube-version annotation filter - case 8",
			"",
			"v2.5.0+123",
			" >= 1.19, <= 1.20",
			"v1.21.0",
			false,
			false,
		},
		{
			"Index with chart that has kube-version annotation filter - case 9",
			"",
			"v2.5.0+123",
			" >= 1.19.0-0 < 1.22.0",
			"v1.21.0",
			false,
			true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			indexFile := repo.IndexFile{
				Entries: map[string]repo.ChartVersions{
					"test-chart": {
						{
							Metadata: &chart.Metadata{
								Name:    "test-chart",
								Version: "1.0.0",
								Annotations: map[string]string{
									"catalog.cattle.io/rancher-version": tt.chartVersionAnnotation,
									"catalog.cattle.io/kube-version":    tt.ChartKubeVersionAnnotation,
								},
							},
							URLs:    nil,
							Created: time.Time{},
							Removed: false,
							Digest:  "",
						},
					},
				},
			}
			filteredIndexFile := repo.IndexFile{
				Entries: map[string]repo.ChartVersions{
					"test-chart": {
						{
							Metadata: &chart.Metadata{
								Name:    "test-chart",
								Version: "1.0.0",
								Annotations: map[string]string{
									"catalog.cattle.io/rancher-version": tt.chartVersionAnnotation,
									"catalog.cattle.io/kube-version":    tt.ChartKubeVersionAnnotation,
								},
							},
							URLs:    nil,
							Created: time.Time{},
							Removed: false,
							Digest:  "",
						},
					},
				},
			}
			contentManager := Manager{}
			settings.ServerVersion.Set(tt.rancherVersion)
			kubeVersion, _ := semver.NewVersion(tt.kubernetesVersion)
			contentManager.filterReleases(&filteredIndexFile, kubeVersion, tt.skipFiltering)
			result := reflect.DeepEqual(indexFile, filteredIndexFile)
			assert.Equal(t, tt.expectedPass, result)
			if result != tt.expectedPass {
				t.Logf("Expected %v, got %v for %s with chart kubeVersion annotation %s", tt.expectedPass, result, kubeVersion, tt.ChartKubeVersionAnnotation)
			}
		})
	}
}

func TestAirgappedAndBundledIcons(t *testing.T) {
	// TODO: This test is not complete, it needs to be updated after issue #43958 is resolved
	// by adding a check for repo.spec.GitRepo
	changeDefaultRepo := func(name, namespace string) *repoDef {
		repo := repoDef{
			typedata: &metav1.TypeMeta{
				Kind:       "ClusterRepo",
				APIVersion: "catalog.cattle.io/v1",
			},
			metadata: &metav1.ObjectMeta{
				Name: "rancher-charts",
			},
			spec: &v1.RepoSpec{
				GitRepo:   "https://git.rancher.io/charts",
				GitBranch: "master",
			},
			status: &v1.RepoStatus{
				URL:                     "https://git.rancher.io/charts",
				Branch:                  "main",
				IndexConfigMapNamespace: "cattle-system",
				Commit:                  "8ecc234c3b2cf1adfeeb36f33ee4679c8c44fd4c",
			},
		}
		if name != "" {
			repo.metadata.Name = name
		}
		if namespace != "" {
			repo.metadata.Namespace = namespace
		}
		return &repo
	}

	testCases := []struct {
		// input
		test                 string
		repo                 *repoDef
		settingSystemCatalog string
		// output
		expectedResult bool
	}{
		{test: "#1.0: pass bundled-mode", repo: changeDefaultRepo("", ""), settingSystemCatalog: "bundled", expectedResult: true},
		{test: "#1.1: pass bundled-mode", repo: changeDefaultRepo("rancher-partner-charts", ""), settingSystemCatalog: "bundled", expectedResult: true},
		{test: "#1.2: pass bundled-mode", repo: changeDefaultRepo("rancher-rke2-charts", ""), settingSystemCatalog: "bundled", expectedResult: true},
		{test: "#1.3: block bundled-mode", repo: changeDefaultRepo("", "some-namespace"), settingSystemCatalog: "bundled", expectedResult: false},
		{test: "#1.4: block bundled-mode", repo: changeDefaultRepo("not-any-rancher-charts", ""), settingSystemCatalog: "bundled", expectedResult: false},
		{test: "#2.0: block external-mode", repo: changeDefaultRepo("not-any-rancher-charts", ""), settingSystemCatalog: "external", expectedResult: false},
		{test: "#2.1: block external-mode", repo: changeDefaultRepo("rancher-charts", ""), settingSystemCatalog: "external", expectedResult: false},
	}

	assert := assert.New(t)
	for _, tc := range testCases {
		settings.SystemCatalog.Set(tc.settingSystemCatalog)
		var dir string
		// Rancher does not allow to change the name of the official rancher charts(charts, partner, rke2)
		if tc.repo.metadata.Name == "rancher-charts" ||
			tc.repo.metadata.Name == "rancher-partner-charts" ||
			tc.repo.metadata.Name == "rancher-rke2-charts" {

			dir = fmt.Sprintf("../rancher-data/local-catalogs/v2/%s/%s", tc.repo.metadata.Name, git.Hash(tc.repo.spec.GitRepo))
			err := createDir(dir)
			assert.Nil(err, tc.test)
			defer deleteDir(dir)
		}
		result := isRancherAndBundledCatalog(*tc.repo)
		assert.Equal(tc.expectedResult, result, tc.test)
	}

	deleteDir("../rancher-data")
}

func TestSkipIndexFiltering(t *testing.T) {
	tests := []struct {
		testName               string
		serverVersion          string
		skipHelmIndexFiltering bool
		expected               bool
	}{
		{
			"Should NOT skip if version is release and setting is true",
			"v2.13.0",
			true,
			false,
		},
		{
			"Should NOT skip if version is release and setting is false",
			"v2.13.0",
			false,
			false,
		},
		{
			"Should NOT skip if version is rc and setting is true",
			"v2.13.0-rc.1",
			true,
			false,
		},
		{
			"Should NOT skip if version is rc and setting is false",
			"v2.13.0-rc.1",
			false,
			false,
		},
		{
			"Should skip if version is dev and setting is true",
			"dev",
			true,
			true,
		},
		{
			"Should NOT skip if version is dev and setting is false",
			"dev",
			false,
			false,
		},
		{
			"Should skip if version is head and setting is true",
			"v2.13.0-head",
			true,
			true,
		},
		{
			"Should NOT skip if version is head and setting is false",
			"v2.13.0-head",
			false,
			false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			_ = settings.SkipHelmIndexFiltering.Set(strconv.FormatBool(tt.skipHelmIndexFiltering))
			_ = settings.ServerVersion.Set(tt.serverVersion)
			result := skipIndexFiltering()
			assert.Equal(t, tt.expected, result)
		})
	}
}

func createDir(dir string) error {
	err := os.MkdirAll(dir, 0755)
	if err != nil {
		fmt.Println("Error:", err)
		return err
	}
	return nil
}

func deleteDir(dir string) error {
	err := os.RemoveAll(dir)
	if err != nil {
		fmt.Println("Error:", err)
		return err
	}
	return nil
}

func TestNotReady(t *testing.T) {
	other := fmt.Errorf("boom")

	assert.NoError(t, notReady(nil))
	assert.Same(t, other, notReady(other))
	assert.False(t, IsNotReady(other))
	assert.False(t, IsNotReady(apierror.NewAPIError(validation.ClusterUnavailable, "unrelated 503")))

	err := notReady(fmt.Errorf("wrapped: %w", git.ErrNotCheckedOut))
	var apiErr *apierror.APIError
	assert.ErrorAs(t, err, &apiErr)
	assert.Equal(t, 503, apiErr.Code.Status)
	assert.True(t, IsNotReady(err))
}

type fakeClusterRepoCache struct {
	catalogcontrollers.ClusterRepoCache
	repo *v1.ClusterRepo
}

func (f fakeClusterRepoCache) Get(string) (*v1.ClusterRepo, error) { return f.repo, nil }

type fakeConfigMapCache struct {
	corecontrollers.ConfigMapCache
	cm *corev1.ConfigMap
}

func (f fakeConfigMapCache) Get(string, string) (*corev1.ConfigMap, error) { return f.cm, nil }

func TestGetRepoDisabled(t *testing.T) {
	enabled, disabled := true, false

	tests := []struct {
		name        string
		enabled     *bool
		expectFound bool
	}{
		{name: "enabled unset", enabled: nil, expectFound: true},
		{name: "enabled", enabled: &enabled, expectFound: true},
		{name: "disabled", enabled: &disabled, expectFound: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := NewManager(nil, nil, nil, fakeClusterRepoCache{repo: &v1.ClusterRepo{
				Spec: v1.RepoSpec{Enabled: tt.enabled},
			}})
			require.NoError(t, err)

			_, err = m.getRepo("", "repo")
			if tt.expectFound {
				assert.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, validation.NotFound)
			}
		})
	}
}

func TestIsLocalChart(t *testing.T) {
	const gitURL = "https://git.rancher.io/charts"
	tests := []struct {
		name     string
		chartURL string
		gitURL   string
		want     bool
	}{
		{name: "relative path", chartURL: "assets/fleet/fleet-108.0.0.tgz", gitURL: gitURL, want: true},
		{name: "file URL", chartURL: "file://assets/fleet/fleet-108.0.0.tgz", gitURL: gitURL, want: true},
		{name: "git repo URL", chartURL: "https://git.rancher.io/charts/assets/fleet/fleet-108.0.0.tgz", gitURL: gitURL, want: true},
		{name: "different git repo URL", chartURL: "https://git.other.io/charts/assets/fleet/fleet-108.0.0.tgz", gitURL: gitURL, want: false},
		{name: "other http URL", chartURL: "https://charts.example.com/fleet-108.0.0.tgz", gitURL: gitURL, want: false},
		{name: "OCI URL", chartURL: "oci://registry.rancher.com/rancher/charts/fleet:108.0.0", gitURL: gitURL, want: false},
		{name: "OCI URL with digest", chartURL: "oci://registry.rancher.com/rancher/charts/fleet:108.0.0@sha256:abc", gitURL: gitURL, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isLocalChart(tt.chartURL, tt.gitURL))
		})
	}
}

func cachedChartManager(t testing.TB) (*Manager, []byte) {
	t.Helper()
	dir := t.TempDir()
	cas, err := cache.NewDiskCAS(dir)
	require.NoError(t, err)

	content := []byte("cached chart archive content")
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])

	err = cas.Put(digest, bytes.NewReader(content))
	require.NoError(t, err)

	indexFile := &repo.IndexFile{
		Entries: map[string]repo.ChartVersions{
			"fleet": {
				{
					Metadata: &chart.Metadata{Name: "fleet", Version: "108.0.0"},
					URLs:     []string{"oci://registry.example.com/rancher/charts/fleet:108.0.0"},
					Digest:   digest,
				},
			},
		},
	}

	cm := &corev1.ConfigMap{
		ResourceVersion: "1",
		OwnerReferences: []metav1.OwnerReference{
			{UID: "test-repo-uid"},
		},
	}

	cr := &v1.ClusterRepo{
		Name: "test-repo",
		UID:  "test-repo-uid",
		Status: v1.RepoStatus{
			IndexConfigMapNamespace: "cattle-system",
			IndexConfigMapName:      "test-repo-index",
		},
	}

	fakeDiscovery := fake.NewSimpleClientset().Discovery().(*fakediscovery.FakeDiscovery)
	fakeDiscovery.FakedServerVersion = &version.Info{
		GitVersion: "v1.38.0",
	}
	m, err := NewManager(fakeDiscovery, fakeConfigMapCache{cm: cm}, nil, fakeClusterRepoCache{repo: cr})
	require.NoError(t, err)

	m.SetChartCache(cas)
	m.IndexCache["cattle-system/test-repo-index"] = indexCache{
		index:    indexFile,
		revision: "1",
	}

	return m, content
}

func TestManager_Chart_CASCacheHit(t *testing.T) {
	m, content := cachedChartManager(t)
	// Request the chart. It should hit the CAS cache directly.
	chartReader, err := m.Chart("", "test-repo", "fleet", "108.0.0", true)
	require.NoError(t, err)
	defer chartReader.Close()

	readBytes, err := io.ReadAll(chartReader)
	require.NoError(t, err)
	assert.Equal(t, content, readBytes)
}

func TestSingleChartIndex(t *testing.T) {
	oldVersion := settings.ServerVersion.Get()
	t.Cleanup(func() { _ = settings.ServerVersion.Set(oldVersion) })
	require.NoError(t, settings.ServerVersion.Set("v2.15.0"))

	m, _ := cachedChartManager(t)
	cm, err := m.configMaps.Get("cattle-system", "test-repo-index")
	require.NoError(t, err)
	var data bytes.Buffer
	w := gzip.NewWriter(&data)
	_, err = io.WriteString(w, `{"apiVersion":"v1","entries":{
		"fleet":[
			{"name":"fleet","version":"2.0.0","kubeVersion":">=1.40.0"},
			{"name":"fleet","version":"1.0.0","urls":["fleet.tgz"]}
		],
		"other":[{"name":"other","version":"1.0.0"}]
	}}`)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	cm.BinaryData = map[string][]byte{"content": data.Bytes()}
	cm.ResourceVersion = "2"

	// A refresh and a cache hit must select the same compatible release.
	for range 2 {
		index, err := m.index("", "test-repo", "fleet", "v1.38.0", false)
		require.NoError(t, err)
		require.Len(t, index.Entries, 1)
		v, err := index.Get("fleet", "")
		require.NoError(t, err)
		require.Equal(t, "1.0.0", v.Version)
		require.Equal(t, []string{"fleet.tgz"}, v.URLs)
		v.Version = "changed"
		v.URLs[0] = "changed"
	}

	full, err := m.Index("", "test-repo", "", true)
	require.NoError(t, err)
	require.Contains(t, full.Entries, "other")
	require.Len(t, full.Entries["fleet"], 2)
	require.Equal(t, []string{"fleet.tgz"}, full.Entries["fleet"][1].URLs)

	_, _, err = m.Icon("", "test-repo", "missing", "")
	require.ErrorIs(t, err, repo.ErrNoChartName)
}

// Avoid recording a discovery action for every benchmark iteration.
type benchmarkDiscovery struct {
	*fakediscovery.FakeDiscovery
}

func (d benchmarkDiscovery) ServerVersion() (*version.Info, error) {
	return d.FakedServerVersion, nil
}

func BenchmarkChartCacheHit(b *testing.B) {
	for _, size := range []int{1, 100, 1000} {
		b.Run(fmt.Sprintf("%d-charts", size), func(b *testing.B) {
			m, _ := cachedChartManager(b)
			m.discovery = benchmarkDiscovery{m.discovery.(*fakediscovery.FakeDiscovery)}
			index := m.IndexCache["cattle-system/test-repo-index"].index
			for i := 1; i < size; i++ {
				name := fmt.Sprintf("chart-%d", i)
				for v := range 10 {
					index.Entries[name] = append(index.Entries[name], &repo.ChartVersion{
						Metadata: &chart.Metadata{Name: name, Version: fmt.Sprintf("1.0.%d", v)},
						URLs:     []string{name + ".tgz"},
					})
				}
			}

			b.ReportAllocs()
			for b.Loop() {
				r, err := m.Chart("", "test-repo", "fleet", "108.0.0", true)
				if err != nil {
					b.Fatal(err)
				}
				r.Close()
			}
		})
	}
}

func TestManager_Chart_CacheMissAndPopulate(t *testing.T) {
	content := []byte("remote chart archive content")
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])

	var remoteCalls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&remoteCalls, 1)
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(content)
	}))
	defer server.Close()

	dir := t.TempDir()
	cas, err := cache.NewDiskCAS(dir)
	require.NoError(t, err)

	indexFile := &repo.IndexFile{
		Entries: map[string]repo.ChartVersions{
			"fleet": {
				{
					Metadata: &chart.Metadata{Name: "fleet", Version: "108.0.0"},
					URLs:     []string{server.URL + "/fleet-108.0.0.tgz"},
					Digest:   digest,
				},
			},
		},
	}

	cm := &corev1.ConfigMap{
		ResourceVersion: "1",
		OwnerReferences: []metav1.OwnerReference{
			{UID: "test-repo-uid"},
		},
	}

	cr := &v1.ClusterRepo{
		Name: "test-repo",
		UID:  "test-repo-uid",
		Status: v1.RepoStatus{
			IndexConfigMapNamespace: "cattle-system",
			IndexConfigMapName:      "test-repo-index",
		},
	}

	fakeDiscovery := fake.NewSimpleClientset().Discovery().(*fakediscovery.FakeDiscovery)
	fakeDiscovery.FakedServerVersion = &version.Info{
		GitVersion: "v1.38.0",
	}

	m, err := NewManager(fakeDiscovery, fakeConfigMapCache{cm: cm}, nil, fakeClusterRepoCache{repo: cr})
	require.NoError(t, err)
	m.SetChartCache(cas)
	m.IndexCache["cattle-system/test-repo-index"] = indexCache{
		index:    indexFile,
		revision: "1",
	}

	cacheHas := func(digest string) bool {
		r, err := cas.Get(digest)
		if r != nil {
			_ = r.Close()
		}
		return err == nil
	}

	// 1. First call: Cache miss -> fetches from HTTP server -> populates CAS cache
	assert.False(t, cacheHas(digest))
	rc1, err := m.Chart("", "test-repo", "fleet", "108.0.0", true)
	require.NoError(t, err)
	data1, err := io.ReadAll(rc1)
	_ = rc1.Close()
	require.NoError(t, err)
	assert.Equal(t, content, data1)
	assert.Equal(t, int32(1), atomic.LoadInt32(&remoteCalls))
	assert.True(t, cacheHas(digest), "chart should now be stored in CAS cache")

	// 2. Second call: Cache hit -> served from CAS cache without hitting HTTP server
	rc2, err := m.Chart("", "test-repo", "fleet", "108.0.0", true)
	require.NoError(t, err)
	data2, err := io.ReadAll(rc2)
	_ = rc2.Close()
	require.NoError(t, err)
	assert.Equal(t, content, data2)
	assert.Equal(t, int32(1), atomic.LoadInt32(&remoteCalls), "remote server should not be called again")
}
