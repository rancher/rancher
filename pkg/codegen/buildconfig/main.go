// This program generates a Go file containing a set of exported constants that represent
// configuration variables of Rancher at build-time.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"text/template"

	"go.yaml.in/yaml/v4"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	chartDir, repoFiles := chartTarget(os.Getenv)
	if !repoFiles {
		if err := validateChartDir(chartDir); err != nil {
			return err
		}
	}

	fmt.Println("Reading build.yaml")
	cfg, err := loadBuildConfig()
	if err != nil {
		return err
	}

	for _, step := range generationSteps(cfg, chartDir) {
		if step.repoOnly && !repoFiles {
			continue
		}
		fmt.Println(step.name)
		if err := step.run(); err != nil {
			return err
		}
	}
	fmt.Println("Done")
	return nil
}

// step is one file (or group of files) generated from build.yaml.
type step struct {
	name string
	// repoOnly steps write files of the repository outside the chart, so they are skipped
	// when generating for a copy of the chart, see chartTarget.
	repoOnly bool
	run      func() error
}

// generationSteps lists, in order, everything that is generated from build.yaml.
func generationSteps(cfg map[string]string, chartDir string) []step {
	return []step{
		{
			name:     "Updating Go constants",
			repoOnly: true,
			run:      func() error { return generateGoConstantsFile(cfg) },
		},
		{
			name: "Updating " + filepath.Join(chartDir, "values.yaml"),
			run:  func() error { return updateChartValues(cfg, chartDir) },
		},
		{
			name: "Updating " + filepath.Join(chartDir, "Chart.yaml"),
			run:  func() error { return updateChartYaml(cfg, chartDir) },
		},
		{
			name:     "Updating tools system images",
			repoOnly: true,
			run:      func() error { return updateToolsSystemImages(cfg) },
		},
		{
			name:     "Updating Dockerfiles",
			repoOnly: true,
			run:      func() error { return updateDockerfiles(cfg) },
		},
	}
}

// dockerfileTargets lists the Dockerfiles that carry build.yaml-managed ENV lines.
var dockerfileTargets = []struct {
	path     string
	mappings []DockerfileEnvMapping
}{
	{
		path: "package/Dockerfile",
		mappings: []DockerfileEnvMapping{
			{Env: "CATTLE_MACHINE_VERSION", Key: "machineVersion"},
			{Env: "CATTLE_SYSTEM_AGENT_VERSION", Key: "systemAgentVersion"},
			{Env: "CATTLE_WINS_AGENT_VERSION", Key: "winsAgentVersion"},
			{Env: "CATTLE_SYSTEM_UPGRADE_CONTROLLER_CHART_VERSION", Key: "systemUpgradeControllerVersion"},
		},
	},
	{
		path: "Dockerfile.runtime",
		mappings: []DockerfileEnvMapping{
			{Env: "CATTLE_MACHINE_VERSION", Key: "machineVersion"},
		},
	},
}

func updateDockerfiles(cfg map[string]string) error {
	// The Dockerfiles carry the machine version, which is the tag of machineProvisionImage.
	_, machineVersion, ok := strings.Cut(cfg["machineProvisionImage"], ":")
	if !ok || machineVersion == "" {
		return fmt.Errorf("machineProvisionImage %q has no image tag", cfg["machineProvisionImage"])
	}
	cfg = maps.Clone(cfg)
	cfg["machineVersion"] = machineVersion

	for _, target := range dockerfileTargets {
		in, err := os.ReadFile(target.path)
		if err != nil {
			return err
		}
		// Render in memory first so a failure never truncates the existing file.
		buf := new(bytes.Buffer)
		writer := DockerfileWriter{
			Config:     cfg,
			Mappings:   target.mappings,
			Dockerfile: bytes.NewReader(in),
			Output:     buf,
		}
		if err := writer.Run(); err != nil {
			return fmt.Errorf("%s: %w", target.path, err)
		}
		if err := os.WriteFile(target.path, buf.Bytes(), 0644); err != nil {
			return err
		}
	}
	return nil
}

const (
	// primeEnv is the env var Rancher uses to tell Prime builds apart, see pkg/version.
	primeEnv = "RANCHER_VERSION_TYPE"
	// chartDirEnv overrides the directory of the chart to update. It is used to generate
	// for a build copy of the chart (e.g. Prime) without touching the repository.
	chartDirEnv = "CHART_DIR"
	// defaultChartDir is the chart of the repository.
	defaultChartDir = "chart"
)

// chartTarget returns the chart directory to update and whether the files of the
// repository (outside the chart) must be generated too. Only the default chart is
// generated along with the repository files.
func chartTarget(getenv func(string) string) (chartDir string, repoFiles bool) {
	if dir := getenv(chartDirEnv); dir != "" {
		return filepath.Clean(dir), false
	}
	return defaultChartDir, true
}

// validateChartDir checks that a CHART_DIR override is a chart directory other than the
// repository's own chart, so mistakes fail early with a clear message.
func validateChartDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("%s %q: %w", chartDirEnv, dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s %q is not a directory", chartDirEnv, dir)
	}
	for _, name := range []string{"Chart.yaml", "values.yaml"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("%s %q is not a chart directory: %w", chartDirEnv, dir, err)
		}
	}
	// Also catches the repository chart reached through an unclean path or a symlink.
	repoChart, err := os.Stat(defaultChartDir)
	if err != nil {
		return err
	}
	if os.SameFile(info, repoChart) {
		return fmt.Errorf("%s %q is the repository chart, unset it to generate the repository files", chartDirEnv, dir)
	}
	return nil
}

func updateChartYaml(cfg map[string]string, chartDir string) error {
	path := filepath.Join(chartDir, "Chart.yaml")
	in, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// Render in memory first so a failure never truncates the existing file.
	buf := new(bytes.Buffer)
	writer := ChartYamlWriter{
		Config: cfg,
		Prime:  os.Getenv(primeEnv) == "prime",
		Chart:  bytes.NewReader(in),
		Output: buf,
	}
	if err := writer.Run(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return os.WriteFile(path, buf.Bytes(), 0644)
}

const toolsSystemImagesPath = "pkg/apis/management.cattle.io/v3/tools_system_images.go"

func updateToolsSystemImages(cfg map[string]string) error {
	// Render in memory first so a failure never truncates the existing file.
	buf := new(bytes.Buffer)
	writer := ToolsSystemImagesWriter{
		Config: cfg,
		Output: buf,
	}
	if err := writer.Run(); err != nil {
		return err
	}
	return os.WriteFile(toolsSystemImagesPath, buf.Bytes(), 0644)
}

func loadBuildConfig() (map[string]string, error) {
	f, err := os.Open("build.yaml")
	if err != nil {
		return nil, fmt.Errorf("failed to open build.yaml: %w", err)
	}
	defer f.Close()

	b, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("failed to read build.yaml: %w", err)
	}
	if len(b) == 0 {
		return nil, fmt.Errorf("build.yaml is empty")
	}

	var cfg map[string]string
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("failed to unmarshal build.yaml: %w", err)
	}

	return cfg, nil
}

func generateGoConstantsFile(cfg map[string]string) error {
	out, err := os.OpenFile("pkg/buildconfig/constants.go", os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer out.Close()
	const raw = `// Code generated by pkg/codegen/buildconfig/main.go. DO NOT EDIT.
// Package buildconfig contains a set of exported constants that represent configuration variables of Rancher at build-time.
package buildconfig

const (
{{ . }})
`
	tmpl, err := template.New("").Parse(raw)
	if err != nil {
		return err
	}
	writer := GoConstantsWriter{
		Tmpl:   tmpl,
		Config: cfg,
		Output: out,
	}
	return writer.Run()
}

func updateChartValues(cfg map[string]string, chartDir string) error {
	path := filepath.Join(chartDir, "values.yaml")
	chartValues, err := os.Open(path)
	if err != nil {
		return err
	}
	defer chartValues.Close()

	// Create temp file for output
	tempFile, err := os.CreateTemp("", "values-*.yaml")
	if err != nil {
		return err
	}
	tempPath := tempFile.Name()
	defer os.Remove(tempPath) // Clean up temp file on error

	// Update chart values
	writer := ChartValuesWriter{
		Config: cfg,
		Chart:  chartValues,
		Output: tempFile,
	}
	if err := writer.Run(); err != nil {
		tempFile.Close()
		return err
	}
	if err := tempFile.Close(); err != nil {
		return err
	}

	// Replace original using the safe cross-device rename helper
	if err := safeRename(tempPath, path); err != nil {
		return err
	}

	return nil
}

// safeRename attempts a fast OS rename. If it detects a cross-device
// link error (EXDEV), it falls back to a copy-and-delete strategy.
func safeRename(src, dst string) error {
	// Only works on the same partition
	err := os.Rename(src, dst)
	if err == nil {
		return nil
	}

	// Check if the error is specifically an "invalid cross-device link"
	if linkErr, ok := errors.AsType[*os.LinkError](err); ok && errors.Is(linkErr.Err, syscall.EXDEV) {
		// Different partitions detected, execute copy-and-delete fallback
		return copyAndDelete(src, dst)
	}

	// Return any other legitimate error (e.g., Permission Denied)
	return err
}

func copyAndDelete(src, dst string) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	dstFile, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer dstFile.Close()

	// Stream the data from /tmp to the destination
	if _, err = io.Copy(dstFile, srcFile); err != nil {
		return err
	}

	// Safely flush memory to disk before deleting the source
	if err = dstFile.Sync(); err != nil {
		return err
	}

	// Close files explicitly before removing the source
	srcFile.Close()
	dstFile.Close()

	// Remove the temporary file from /tmp
	return os.Remove(src)
}
