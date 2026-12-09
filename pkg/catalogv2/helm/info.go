package helm

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"strings"

	"github.com/rancher/rancher/pkg/api/steve/catalog/types"
	"github.com/rancher/rancher/pkg/catalogv2/internal/sizelimit"
	"github.com/rancher/rancher/pkg/settings"

	"sigs.k8s.io/yaml"
)

// decodeYAML reads YAML data from input and decodes it into target
func decodeYAML(input io.Reader, target interface{}) error {
	data, err := sizelimit.ReadAll(input, settings.CatalogChartFileMaxSize)
	if err != nil {
		return err
	}
	return yaml.Unmarshal(data, target)
}

// InfoFromTarball receives an input containing a tarball file with chart-data
// Returns a pointer to a types.ChartInfo struct containing the chart-data
func InfoFromTarball(input io.Reader) (*types.ChartInfo, error) {
	result := &types.ChartInfo{
		Values:    map[string]interface{}{},
		Questions: map[string]interface{}{},
		Chart:     map[string]interface{}{},
	}

	gz, err := gzip.NewReader(input)
	if err != nil {
		return nil, err
	}

	tarball := tar.NewReader(gz)
	for {
		file, err := tarball.Next()
		if err == io.EOF {
			break
		}

		parts := strings.SplitN(file.Name, "/", 2)
		if len(parts) == 1 {
			continue
		}

		switch strings.ToLower(parts[1]) {
		case "values.yml":
			fallthrough
		case "values.yaml":
			if err := decodeYAML(tarball, &result.Values); err != nil {
				return nil, err
			}
		case "questions.yml":
			fallthrough
		case "questions.yaml":
			if err := decodeYAML(tarball, &result.Questions); err != nil {
				return nil, err
			}
		case "chart.yml":
			fallthrough
		case "chart.yaml":
			if err := decodeYAML(tarball, &result.Chart); err != nil {
				return nil, err
			}
		case "app-readme.md":
			bytes, err := sizelimit.ReadAll(tarball, settings.CatalogChartReadmeMaxSize)
			if err != nil {
				return nil, err
			}
			result.APPReadme = string(bytes)
		case "readme.md":
			bytes, err := sizelimit.ReadAll(tarball, settings.CatalogChartReadmeMaxSize)
			if err != nil {
				return nil, err
			}
			result.Readme = string(bytes)
		}
	}

	return result, nil
}
