package image

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/pkg/errors"
	apisv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/buildconfig"
	pkgcluster "github.com/rancher/rancher/pkg/cluster"
	"github.com/rancher/rancher/pkg/settings"
)

var Mirrors = map[string]string{}

// ExportConfig provides parameters you can define to configure image exporting for Rancher components
type ExportConfig struct {
	RancherVersion   string
	ChartsPath       string
	OCIChartsGitPath string
	GithubEndpoints  []GithubEndpoint
	OsType           OSType
}

type OSType int

const (
	Linux OSType = iota
	Windows
)

// Image source types.
const (
	imageSourceCore   = "core"
	imageSourceSystem = "system"
)

// Resolve calls ResolveWithCluster passing nil into the cluster argument.
// returns the image concatenated with the URL of the system default registry.
// if there is no system default registry it will return the image
func Resolve(image string) string {
	return ResolveWithCluster(image, nil)
}

// ResolveWithCluster returns the image concatenated with the URL of the private registry specified, adding rancher/ if is a private repo.
// It will use the cluster level registry if one is found, or the system default registry if no cluster level registry is found.
// If either is not found, it returns the image.
func ResolveWithCluster(image string, cluster *apisv3.Cluster) string {
	reg := pkgcluster.GetPrivateRegistryURL(cluster)
	if reg == "" {
		return image
	}
	if image == reg || strings.HasPrefix(image, reg+"/") {
		return image
	}

	image, hadRegistry := trimRegistry(image)
	if !hadRegistry && !strings.Contains(image, "/") {
		// Images from Dockerhub Library repo, we add rancher prefix when using private registry
		image = "rancher/" + image
	}
	return path.Join(reg, image)
}

func trimRegistry(image string) (string, bool) {
	slash := strings.IndexByte(image, '/')
	if slash == -1 {
		return image, false
	}
	first := image[:slash]
	if strings.ContainsAny(first, ".:") || first == "localhost" {
		return image[slash+1:], true
	}
	return image, false
}

// GetArtifacts fetches the list of container images/oci chart urls used in the sources provided in the chartsPath,
// ociChartsGitPaths and extensionendpoints. Rancher/Prime charts, system images and extension images of Rancher
// are fetched. GetArtifacts is called during runtime by Rancher catalog package which is deprecated.
// It is actually used for generation rancher-images.txt for airgap scenarios.
func GetArtifacts(
	chartsPath string,
	ociChartsGitPaths string,
	osType OSType,
	rancherVersion string,
	extensionEndpoints []GithubEndpoint,
	externalImages map[string][]string,
	imagesFromArgs []string,
	ociRepository string,
) ([]string, []string, error) {
	imagesSet := make(map[string]map[string]struct{})

	exportConfig := ExportConfig{
		OsType:         osType,
		RancherVersion: rancherVersion,
	}

	chartsPathList := strings.Split(chartsPath, ",")
	for _, chartPath := range chartsPathList {
		chartExportConfig := exportConfig
		chartExportConfig.ChartsPath = chartPath

		charts := Charts{chartExportConfig}
		// Only rancher/charts is the catalog of the new system. Any other directory, prime-charts for one, is in the
		// old format and is read as it always was. To go back to the old system for all of them, call FetchImages here.
		fetch := charts.FetchImages
		if isCatalogPath(charts.Config.ChartsPath) {
			fetch = charts.FetchImagesV2
		} else if err := checkNotACatalog(charts.Config.ChartsPath); err != nil {
			return nil, nil, err
		}
		if err := fetch(imagesSet); err != nil {
			return nil, nil, errors.Wrap(err, "failed to fetch images from charts")
		}
	}

	if ociChartsGitPaths != "" {
		ociChartPaths := strings.Split(ociChartsGitPaths, ",")
		for _, ociChartPath := range ociChartPaths {
			exportConfig := ExportConfig{
				OCIChartsGitPath: ociChartPath,
				RancherVersion:   rancherVersion,
			}

			charts := Charts{exportConfig}
			if err := charts.FetchOCICharts(imagesSet, ociRepository); err != nil {
				return nil, nil, errors.Wrap(err, "failed to fetch OCI charts")
			}
		}
	}

	// fetch images from extension catalog images
	extExportConfig := exportConfig
	extExportConfig.GithubEndpoints = extensionEndpoints
	extensions := ExtensionsConfig{extExportConfig}
	if err := extensions.FetchExtensionImages(imagesSet); err != nil {
		return nil, nil, errors.Wrap(err, "failed to fetch images from extensions")
	}

	setRequiredImages(exportConfig.OsType, imagesSet)

	// set rancher images from args
	setImages("rancher", imagesFromArgs, imagesSet)

	for source, sourceImages := range externalImages {
		setImages(source, sourceImages, imagesSet)
	}

	convertMirroredImages(imagesSet)

	imagesList, imagesAndSourcesList := generateImageAndSourceLists(imagesSet)

	return imagesList, imagesAndSourcesList, nil
}

func IsValidSemver(version string) bool {
	_, err := semver.NewVersion(version)
	return err == nil
}

func setRequiredImages(osType OSType, imagesSet map[string]map[string]struct{}) {
	if osType == Linux {
		addSourceToImage(imagesSet, buildconfig.DefaultAssetsImage, imageSourceCore)
		addSourceToImage(imagesSet, buildconfig.DefaultSccOperatorImage, imageSourceCore)
		addSourceToImage(imagesSet, buildconfig.DefaultShellVersion, imageSourceCore)
		addSourceToImage(imagesSet, settings.MachineProvisionImage.Get(), imageSourceCore)
		// Used by Audit Log feature - sourced from build.yaml
		addSourceToImage(imagesSet, buildconfig.ChartAuditLogImage, imageSourceCore)
		// kube-api-auth is required for ACE.
		addSourceToImage(imagesSet, buildconfig.DefaultKubeAPIAuthImage, imageSourceSystem)
	}
}

func setImages(source string, imagesFromArgs []string, imagesSet map[string]map[string]struct{}) {
	for _, image := range imagesFromArgs {
		addSourceToImage(imagesSet, image, source)
	}
}

func addSourceToImage(imagesSet map[string]map[string]struct{}, image string, sources ...string) {
	if image == "" {
		return
	}
	if imagesSet[image] == nil {
		imagesSet[image] = make(map[string]struct{})
	}
	for _, source := range sources {
		imagesSet[image][source] = struct{}{}
	}
}

func convertMirroredImages(imagesSet map[string]map[string]struct{}) {
	for image := range imagesSet {
		convertedImage := mirror(image)
		if image == convertedImage {
			continue
		}
		for source := range imagesSet[image] {
			addSourceToImage(imagesSet, convertedImage, source)
		}
		delete(imagesSet, image)
	}
}

func generateImageAndSourceLists(imagesSet map[string]map[string]struct{}) ([]string, []string) {
	var images, imagesAndSources []string
	// unique
	for image := range imagesSet {
		images = append(images, image)
	}

	// sort
	sort.Slice(images, func(i, j int) bool {
		return images[i] < images[j]
	})

	for _, image := range images {
		imagesAndSources = append(imagesAndSources, fmt.Sprintf("%s %s", image, getSourcesList(imagesSet[image])))
	}

	return images, imagesAndSources
}

func getSourcesList(imageSources map[string]struct{}) string {
	var sources []string

	for source := range imageSources {
		sources = append(sources, source)
	}
	sort.Strings(sources)
	return strings.Join(sources, ",")
}

func mirror(image string) string {
	orig := image
	if strings.HasPrefix(image, "weaveworks") || strings.HasPrefix(image, "noiro") {
		return image
	}

	image = strings.Replace(image, "gcr.io/google_containers", "rancher", 1)
	image = strings.Replace(image, "quay.io/coreos/", "rancher/coreos-", 1)
	image = strings.Replace(image, "quay.io/calico/", "rancher/calico-", 1)
	image = strings.Replace(image, "plugins/docker", "rancher/plugins-docker", 1)
	image = strings.Replace(image, "k8s.gcr.io/defaultbackend", "rancher/nginx-ingress-controller-defaultbackend", 1)
	image = strings.Replace(image, "k8s.gcr.io/k8s-dns-node-cache", "rancher/k8s-dns-node-cache", 1)
	image = strings.Replace(image, "plugins/docker", "rancher/plugins-docker", 1)
	image = strings.Replace(image, "kibana", "rancher/kibana", 1)
	image = strings.Replace(image, "jenkins/", "rancher/jenkins-", 1)
	image = strings.Replace(image, "alpine/git", "rancher/alpine-git", 1)
	image = strings.Replace(image, "prom/", "rancher/prom-", 1)
	image = strings.Replace(image, "quay.io/pires", "rancher", 1)
	image = strings.Replace(image, "coredns/", "rancher/coredns-", 1)
	image = strings.Replace(image, "minio/", "rancher/minio-", 1)

	Mirrors[image] = orig
	return image
}
