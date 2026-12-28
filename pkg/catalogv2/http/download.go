package http

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/rancher/wrangler/v3/pkg/schemas/validation"

	"sigs.k8s.io/yaml"

	"github.com/rancher/rancher/pkg/catalogv2/internal/sizelimit"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/sirupsen/logrus"
	"helm.sh/helm/v4/pkg/repo/v1"
	corev1 "k8s.io/api/core/v1"
)

func Icon(secret *corev1.Secret, repoURL string, caBundle []byte, insecureSkipTLSVerify bool, disableSameOriginCheck bool, chart *repo.ChartVersion) (io.ReadCloser, string, error) {
	if len(chart.URLs) == 0 {
		return nil, "", fmt.Errorf("failed to find chartName %s version %s: %w", chart.Name, chart.Version, validation.NotFound)
	}

	client, err := HelmClient(secret, caBundle, insecureSkipTLSVerify, disableSameOriginCheck, repoURL)
	if err != nil {
		return nil, "", err
	}
	client.Timeout = 2 * time.Second

	u, err := url.Parse(chart.Icon)
	if err != nil {
		return nil, "", err
	}
	if !u.IsAbs() {
		base, err := url.Parse(repoURL)
		if err != nil {
			return nil, "", err
		}
		base.Path = strings.TrimSuffix(base.Path, "/") + "/"
		u = base.ResolveReference(u)
		u.RawQuery = base.RawQuery
	}

	resp, err := client.Get(u.String())
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, "", validation.ErrorCode{
			Status: resp.StatusCode,
		}
	}

	data, err := sizelimit.ReadAll(resp.Body, settings.CatalogIconMaxSize)
	if err != nil {
		return nil, "", fmt.Errorf("failed to download icon for chart %s version %s: %w", chart.Name, chart.Version, err)
	}
	return io.NopCloser(bytes.NewBuffer(data)), path.Ext(u.Path), nil
}

func Chart(secret *corev1.Secret, repoURL string, caBundle []byte, insecureSkipTLSVerify bool, disableSameOriginCheck bool, chart *repo.ChartVersion) (io.ReadCloser, error) {
	if len(chart.URLs) == 0 {
		return nil, fmt.Errorf("failed to find chartName %s version %s: %w", chart.Name, chart.Version, validation.NotFound)
	}

	client, err := HelmClient(secret, caBundle, insecureSkipTLSVerify, disableSameOriginCheck, repoURL)
	if err != nil {
		return nil, err
	}

	u, err := url.Parse(chart.URLs[0])
	if err != nil {
		return nil, err
	}
	if !u.IsAbs() {
		base, err := url.Parse(repoURL)
		if err != nil {
			return nil, err
		}
		// Prevent ResolveReference from stripping the last element
		// of the path by ensuring it has a trailing slash
		base.Path = strings.TrimSuffix(base.Path, "/") + "/"
		u = base.ResolveReference(u)
		// Retain the query string of the repository URL as it might
		// contain an access credential.
		u.RawQuery = base.RawQuery
	}

	resp, err := client.Get(u.String())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, validation.ErrorCode{
			Status: resp.StatusCode,
		}
	}

	data, err := sizelimit.ReadAll(resp.Body, settings.CatalogChartMaxSize)
	if err != nil {
		return nil, fmt.Errorf("failed to download chart %s version %s: %w", chart.Name, chart.Version, err)
	}
	return io.NopCloser(bytes.NewBuffer(data)), err
}

func DownloadIndex(secret *corev1.Secret, repoURL string, caBundle []byte, insecureSkipTLSVerify bool, disableSameOriginCheck bool) (*repo.IndexFile, error) {
	client, err := HelmClient(secret, caBundle, insecureSkipTLSVerify, disableSameOriginCheck, repoURL)
	if err != nil {
		return nil, err
	}

	parsedURL, err := url.Parse(repoURL)
	if err != nil {
		return nil, err
	}

	parsedURL.RawPath = path.Join(parsedURL.RawPath, "index.yaml")
	parsedURL.Path = path.Join(parsedURL.Path, "index.yaml")

	url := parsedURL.String()
	logrus.Infof("Downloading repo index from %s", url)

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Install-Uuid", settings.InstallUUID.Get())

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, validation.ErrorCode{
			Status: resp.StatusCode,
		}
	}

	b, err := sizelimit.ReadAll(resp.Body, settings.CatalogIndexMaxSize)
	if err != nil {
		return nil, fmt.Errorf("failed to download %s: %w", url, err)
	}

	// Marshall to file to ensure it matches the schema and this component doesn't just
	// become a "fetch any file" service.
	index := &repo.IndexFile{}
	if err := yaml.Unmarshal(b, index); err != nil {
		logrus.Errorf("failed to unmarshal %s: %v", url, err)
		return nil, fmt.Errorf("failed to parse response from %s", url)
	}

	if index.APIVersion == "" {
		return nil, repo.ErrNoAPIVersion
	}

	// Unlike Helm's LoadIndexFile, unmarshalling directly leaves empty
	// entries in the index. SortEntries requires each version to have metadata.
	for name, versions := range index.Entries {
		valid := slices.DeleteFunc(versions, func(v *repo.ChartVersion) bool {
			return v == nil || v.Metadata == nil
		})
		if len(valid) == len(versions) {
			continue
		}
		logrus.Warnf("Skipping %d empty chart version(s) for %q", len(versions)-len(valid), name)
		if len(valid) == 0 {
			delete(index.Entries, name)
		} else {
			index.Entries[name] = valid
		}
	}

	return index, nil
}
