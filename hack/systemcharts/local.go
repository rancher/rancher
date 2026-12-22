package main

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"sigs.k8s.io/yaml"
)

const (
	// localPrefix must match embedded.LocalPrefix: it tells the runtime that the tarball was built from a chart
	// directory of this repository, as opposed to downloaded from rancher-charts.
	localPrefix = "local-"

	versionPlaceholder    = "0.0.0-VERSION"
	appVersionPlaceholder = "%APP_VERSION%"
)

var (
	// semverRegexp is the official semver 2.0 regular expression.
	semverRegexp  = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-((?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?(?:\+([0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*))?$`)
	nonSemverChar = regexp.MustCompile(`[^0-9A-Za-z.-]`)
)

// chartVersionFor derives the chart version from the Rancher version (the image tag): "v2.17.0" becomes "2.17.0".
// Builds that are not tagged releases (dev builds are tagged like "mytask-1a2b3c4d-head") are not valid semver, they
// become "0.0.0-<tag>" so that they are unique per build and parse, like the 0.0.0-VERSION of the Rancher chart.
func chartVersionFor(rancherVersion string) string {
	v := strings.TrimPrefix(rancherVersion, "v")
	if semverRegexp.MatchString(v) {
		return v
	}
	return "0.0.0-" + strings.Trim(nonSemverChar.ReplaceAllString(rancherVersion, "-"), "-.")
}

// packageLocalChart packages the chart in dir into outDir with version derived from rancherVersion and appVersion
// set to rancherVersion (the image tag), substituted for the placeholders in Chart.yaml. Returns the tarball path.
func packageLocalChart(dir, rancherVersion, outDir string) (string, error) {
	chartYAML, err := os.ReadFile(filepath.Join(dir, "Chart.yaml"))
	if err != nil {
		return "", err
	}
	if !strings.Contains(string(chartYAML), versionPlaceholder) || !strings.Contains(string(chartYAML), appVersionPlaceholder) {
		return "", fmt.Errorf("%s/Chart.yaml must contain the %s and %s placeholders", dir, versionPlaceholder, appVersionPlaceholder)
	}
	version := chartVersionFor(rancherVersion)
	chartYAML = []byte(strings.ReplaceAll(string(chartYAML), versionPlaceholder, version))
	chartYAML = []byte(strings.ReplaceAll(string(chartYAML), appVersionPlaceholder, rancherVersion))

	var meta struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := yaml.Unmarshal(chartYAML, &meta); err != nil {
		return "", fmt.Errorf("parsing Chart.yaml: %w", err)
	}
	if meta.Name == "" || meta.Version != version {
		return "", fmt.Errorf("unexpected Chart.yaml after substitution: name %q version %q", meta.Name, meta.Version)
	}

	out := filepath.Join(outDir, fmt.Sprintf("%s%s-%s.tgz", localPrefix, meta.Name, version))
	f, err := os.Create(out)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)

	write := func(name string, mode int64, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: meta.Name + "/" + name, Mode: mode, Size: int64(len(data)), ModTime: time.Unix(0, 0)}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := write("Chart.yaml", 0644, chartYAML); err != nil {
		return "", err
	}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		// unit tests of the chart are not part of the package
		if d.IsDir() {
			if rel == "tests" {
				return fs.SkipDir
			}
			return nil
		}
		if rel == "Chart.yaml" {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return write(filepath.ToSlash(rel), 0644, data)
	})
	if err != nil {
		return "", err
	}
	if err := tw.Close(); err != nil {
		return "", err
	}
	if err := gz.Close(); err != nil {
		return "", err
	}
	return out, nil
}
