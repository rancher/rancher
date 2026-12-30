// Package webhook holds the rancher-webhook chart, built into the Rancher binary.
package webhook

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"embed"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
	"time"
)

// ChartName is the name of the webhook chart, and of its Helm release.
const ChartName = "rancher-webhook"

// chartFS holds the chart as it is in the repository. "all:" includes the files starting with "_" (templates/_helpers.tpl).
//
//go:embed all:chart
var chartFS embed.FS

const (
	versionPlaceholder    = "0.0.0-VERSION"
	appVersionPlaceholder = "%APP_VERSION%"
	imagePlaceholder      = "%IMAGE%"

	defaultRepositoryLine = "  repository: rancher/rancher-webhook\n"
	defaultTagLine        = "  tag: \"\"\n"
)

// BuildVersion is the version of Rancher the chart and the webhook image belong to, when the binary is not the Rancher
// server. The agent is built with it (-X) instead of pkg/version.Version, which also decides whether the embedded Rancher
// runs its migrations ("dev" skips them): setting it in the agent would start running them downstream.
var BuildVersion string

var (
	// semverRegexp is the official semver 2.0 regular expression.
	semverRegexp  = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-((?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?(?:\+([0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*))?$`)
	nonSemverChar = regexp.MustCompile(`[^0-9A-Za-z.-]`)
)

// ChartVersion derives the chart version from the Rancher version, which is also the image tag: "v2.17.0" becomes
// "2.17.0". Builds that are not tagged releases (dev builds are tagged like "mytask-1a2b3c4d-head", a plain `go run` is
// "dev") are not valid semver: they become "0.0.0-<tag>", which is unique per build and parses, like the 0.0.0-VERSION
// of the Rancher chart.
func ChartVersion(rancherVersion string) string {
	v := strings.TrimPrefix(rancherVersion, "v")
	if semverRegexp.MatchString(v) {
		return v
	}
	return "0.0.0-" + strings.Trim(nonSemverChar.ReplaceAllString(rancherVersion, "-"), "-.")
}

// SplitImage splits the "repository:tag" image of the webhook; an empty image is rancher/rancher-webhook tagged with
// rancherVersion.
func SplitImage(rancherVersion, image string) (repository, tag string) {
	if image == "" {
		image = "rancher/rancher-webhook:" + rancherVersion
	}
	repository, tag = image, rancherVersion
	if i := strings.LastIndex(image, ":"); i >= 0 && !strings.Contains(image[i+1:], "/") {
		repository, tag = image[:i], image[i+1:]
	}
	return repository, tag
}

// Package returns the chart packaged as a .tgz, with the version and the image filled in. rancherVersion is the version
// of Rancher, it becomes the chart version (see ChartVersion) and the appVersion. image is the "repository:tag" of the
// webhook image; if empty it is rancher/rancher-webhook tagged with rancherVersion. The image is part of the chart, not of
// the values Rancher passes when installing it, so that the values of one Rancher version do not carry over to the release
// of another one on a rollback.
func Package(rancherVersion, image string) (name, version string, tgz []byte, err error) {
	version = ChartVersion(rancherVersion)
	repository, tag := SplitImage(rancherVersion, image)

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	err = fs.WalkDir(chartFS, "chart", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if d != nil && d.IsDir() && p == "chart/tests" {
				// unit tests of the chart are not part of the package
				return fs.SkipDir
			}
			return err
		}
		data, err := chartFS.ReadFile(p)
		if err != nil {
			return err
		}
		switch p {
		case "chart/Chart.yaml":
			s := string(data)
			if !strings.Contains(s, versionPlaceholder) || !strings.Contains(s, appVersionPlaceholder) || !strings.Contains(s, imagePlaceholder) {
				return fmt.Errorf("Chart.yaml is missing a placeholder")
			}
			s = strings.ReplaceAll(s, versionPlaceholder, version)
			s = strings.ReplaceAll(s, appVersionPlaceholder, rancherVersion)
			s = strings.ReplaceAll(s, imagePlaceholder, repository+":"+tag)
			data = []byte(s)
		case "chart/values.yaml":
			s := string(data)
			if !strings.Contains(s, defaultRepositoryLine) || !strings.Contains(s, defaultTagLine) {
				return fmt.Errorf("values.yaml does not have the default image repository and tag")
			}
			s = strings.Replace(s, defaultRepositoryLine, "  repository: "+repository+"\n", 1)
			s = strings.Replace(s, defaultTagLine, "  tag: "+tag+"\n", 1)
			data = []byte(s)
		}
		// the chart is rooted at a directory named after it
		hdr := &tar.Header{Name: ChartName + strings.TrimPrefix(p, "chart"), Mode: 0o644, Size: int64(len(data)), ModTime: time.Unix(0, 0)}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err != nil {
		return "", "", nil, err
	}
	if err := tw.Close(); err != nil {
		return "", "", nil, err
	}
	if err := gz.Close(); err != nil {
		return "", "", nil, err
	}
	return ChartName, version, buf.Bytes(), nil
}
