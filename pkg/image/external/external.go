package external

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/coreos/go-semver/semver"
	"github.com/rancher/rancher/pkg/image"
	"github.com/sirupsen/logrus"
)

type Source string

const (
	K3S  Source = "k3s"
	RKE2 Source = "rke2"
)

const (
	// RKE2ImagesBaseURLEnv is the optional env var that overrides defaultRKE2ImagesBaseURL.
	RKE2ImagesBaseURLEnv     = "RKE2_IMAGES_BASE_URL"
	defaultRKE2ImagesBaseURL = "https://github.com/rancher/rke2/releases/download"
)

func GetExternalImages(rancherVersion string, externalData map[string]interface{}, source Source, minimumKubernetesVersion *semver.Version, osType image.OSType) ([]string, error) {
	if source != K3S && source != RKE2 {
		return nil, fmt.Errorf("invalid source provided: %s", source)
	}

	logrus.Infof("generating %s image list...", source)
	externalImagesMap := make(map[string]bool)
	releases, _ := externalData["releases"].([]interface{})

	var compatibleReleases []string

	for _, release := range releases {
		releaseMap, _ := release.(map[string]interface{})
		version, _ := releaseMap["version"].(string)
		if version == "" {
			continue
		}

		// Skip the release if a minimum Kubernetes version is provided and is not met.
		if minimumKubernetesVersion != nil {
			versionSemVer, err := semver.NewVersion(strings.TrimPrefix(version, "v"))
			if err != nil {
				continue
			}
			if versionSemVer.LessThan(*minimumKubernetesVersion) {
				continue
			}
		}

		if rancherVersion != "dev" {
			maxVersion, _ := releaseMap["maxChannelServerVersion"].(string)
			maxVersion = strings.TrimPrefix(maxVersion, "v")
			if maxVersion == "" {
				continue
			}
			minVersion, _ := releaseMap["minChannelServerVersion"].(string)
			minVersion = strings.Trim(minVersion, "v")
			if minVersion == "" {
				continue
			}

			versionGTMin, err := isNewerVersion(minVersion, rancherVersion)
			if err != nil {
				continue
			}
			if rancherVersion != minVersion && !versionGTMin {
				// Rancher version not equal to or greater than minimum supported rancher version.
				continue
			}

			versionLTMax, err := isNewerVersion(rancherVersion, maxVersion)
			if err != nil {
				continue
			}
			if rancherVersion != maxVersion && !versionLTMax {
				// Rancher version not equal to or greater than maximum supported rancher version.
				continue
			}
		}

		logrus.Debugf("[%s] adding compatible release: %s", source, version)
		compatibleReleases = append(compatibleReleases, version)
	}

	if len(compatibleReleases) < 1 {
		logrus.Infof("skipping image generation since no compatible releases were found for version: %s", rancherVersion)
		return nil, nil
	}

	compatibleReleases = filterLatestPatchReleases(compatibleReleases)

	for _, release := range compatibleReleases {
		// Registries don't allow "+", so image names will have these substituted.
		upgradeImage := fmt.Sprintf("rancher/%s-upgrade:%s", source, strings.ReplaceAll(release, "+", "-"))
		externalImagesMap[upgradeImage] = true
		systemAgentInstallerImage := fmt.Sprintf("%s%s:%s", "rancher/system-agent-installer-", source, strings.ReplaceAll(release, "+", "-"))
		externalImagesMap[systemAgentInstallerImage] = true

		images, err := downloadExternalSupportingImages(release, source, osType)
		if err != nil {
			logrus.Infof("could not find supporting images for %s release [%s]: %v", source, release, err)
			continue
		}

		supportingImages := strings.Split(images, "\n")
		if supportingImages[len(supportingImages)-1] == "" {
			supportingImages = supportingImages[:len(supportingImages)-1]
		}

		for _, imageName := range supportingImages {
			// Drop any registry (docker.io in the default lists, a different one in the Prime lists) so every image is
			// rancher/<name>:<tag>, as the rest of the generator expects. A registry is a first segment with a "." or ":".
			if host, rest, ok := strings.Cut(imageName, "/"); ok && strings.ContainsAny(host, ".:") {
				imageName = rest
			}
			externalImagesMap[imageName] = true
		}
	}

	var externalImages []string
	for imageName := range externalImagesMap {
		logrus.Debugf("[%s] adding image: %s", source, imageName)
		externalImages = append(externalImages, imageName)
	}

	sort.Strings(externalImages)
	logrus.Infof("finished generating %s image list...", source)
	return externalImages, nil
}

// isNewerVersion returns true if updated versions semver is newer and false if its
// semver is older. If semver is equal then metadata is alphanumerically compared.
func isNewerVersion(prevVersion, updatedVersion string) (bool, error) {
	parseErrMsg := "failed to parse version: %v"
	prevVer, err := semver.NewVersion(strings.TrimPrefix(prevVersion, "v"))
	if err != nil {
		return false, fmt.Errorf(parseErrMsg, err)
	}

	updatedVer, err := semver.NewVersion(strings.TrimPrefix(updatedVersion, "v"))
	if err != nil {
		return false, fmt.Errorf(parseErrMsg, err)
	}

	switch updatedVer.Compare(*prevVer) {
	case -1:
		return false, nil
	case 1:
		return true, nil
	default:
		// using metadata to determine precedence is against semver standards
		// this is ignored because because k3s uses it to precedence between
		// two versions based on same k8s version
		return updatedVer.Metadata > prevVer.Metadata, nil
	}
}

// downloadExternalSupportingImages downloads the list of images used by a Source from GitHub releases.
// The osType parameter is only used by RKE2 since K3s is not currently available for Windows containers.
func downloadExternalSupportingImages(release string, source Source, osType image.OSType) (string, error) {
	switch source {
	case RKE2:
		// FIXME: Support s390x and arm64 images lists.
		// rke2 publishes a list of images for s390x but not for arm64 at the moment.
		// RKE2_IMAGES_BASE_URL optionally overrides where the image lists are pulled from
		base := strings.TrimSuffix(os.Getenv(RKE2ImagesBaseURLEnv), "/")
		if base == "" {
			base = defaultRKE2ImagesBaseURL
		}
		// QueryEscape (not PathEscape) because it encodes "+" as %2B, which the Prime layout uses. Fine for release names,
		// which have no spaces.
		escapedRelease := url.QueryEscape(release)
		var externalImageURL string
		switch osType {
		case image.Linux:
			externalImageURL = fmt.Sprintf("%s/%s/rke2-images-all.linux-amd64.txt", base, escapedRelease)
		case image.Windows:
			externalImageURL = fmt.Sprintf("%s/%s/rke2-images.windows-amd64.txt", base, escapedRelease)
		default:
			return "", fmt.Errorf("could not download external supporting images: unsupported os type %v", osType)
		}
		images, err := downloadExternalImageListFromURL(externalImageURL)
		if err != nil {
			return "", err
		}
		return images, nil
	case K3S:
		// k3s does not support Windows containers at the moment.
		return downloadExternalImageListFromURL(fmt.Sprintf("https://github.com/k3s-io/k3s/releases/download/%s/k3s-images.txt", release))
	default:
		// This function should never be called with an invalid source, but we will anticipate this
		// error for safety.
		return "", fmt.Errorf("invalid source provided for download: %s", source)
	}
}

func downloadExternalImageListFromURL(url string) (string, error) {
	resp, err := http.Get(url)
	if err != nil {
		return "", err
	}

	body, err := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("failed to get url: %v", string(body))
	}
	defer resp.Body.Close()

	if err != nil {
		return "", err
	}

	return string(body), nil
}

// filterLatestPatchReleases returns only the latest patch release for each minor version.
// For example, given [v1.28.1+k3s1, v1.28.2+k3s1, v1.28.3+k3s1, v1.29.0+k3s1] it returns
// [v1.28.3+k3s1, v1.29.0+k3s1]. Comparison order for same major.minor:
//  1. RC pre-release versions (e.g. v1.28.3-rc.1+k3s1) are skipped entirely.
//  2. Higher patch wins (v1.28.3 > v1.28.2).
//  3. For equal patches, the higher build number wins (k3s2 > k3s1, rke2r2 > rke2r1).
//
// Releases whose versions cannot be parsed are logged as warnings and dropped.
func filterLatestPatchReleases(releases []string) []string {
	type entry struct {
		original string
		sv       *semver.Version
	}

	latestByMinor := make(map[string]entry)

	for _, release := range releases {
		trimmed := strings.TrimPrefix(release, "v")
		sv, err := semver.NewVersion(trimmed)
		if err != nil {
			logrus.Warnf("filterLatestPatchReleases: skipping unparseable release %q: %v", release, err)
			continue
		}

		if sv.PreRelease != "" {
			logrus.Debugf("filterLatestPatchReleases: skipping RC release %q", release)
			continue
		}

		key := fmt.Sprintf("%d.%d", sv.Major, sv.Minor)
		existing, ok := latestByMinor[key]
		if !ok {
			latestByMinor[key] = entry{original: release, sv: sv}
			continue
		}

		if sv.Patch > existing.sv.Patch {
			latestByMinor[key] = entry{original: release, sv: sv}
			continue
		}
		if sv.Patch < existing.sv.Patch {
			continue
		}
		// Same patch: higher build number wins (k3s2 > k3s1, rke2r2 > rke2r1).
		if extractBuildNumber(sv.Metadata) > extractBuildNumber(existing.sv.Metadata) {
			latestByMinor[key] = entry{original: release, sv: sv}
		}
	}

	result := make([]string, 0, len(latestByMinor))
	for _, e := range latestByMinor {
		result = append(result, e.original)
	}
	sort.Strings(result)
	return result
}

// extractBuildNumber returns the numeric suffix from a build metadata string.
// For example: "k3s1" -> 1, "k3s2" -> 2, "rke2r1" -> 1, "rke2r2" -> 2.
// Returns 0 if no numeric suffix is found.
func extractBuildNumber(metadata string) int {
	i := len(metadata) - 1
	for i >= 0 && metadata[i] >= '0' && metadata[i] <= '9' {
		i--
	}
	if i == len(metadata)-1 {
		return 0
	}
	n, _ := strconv.Atoi(metadata[i+1:])
	return n
}
