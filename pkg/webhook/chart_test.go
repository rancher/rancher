package webhook

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v4/pkg/chart"
	"helm.sh/helm/v4/pkg/chart/loader"
)

func TestChartVersion(t *testing.T) {
	for in, want := range map[string]string{
		"v2.17.0":                      "2.17.0",
		"v2.17.0-rc.1":                 "2.17.0-rc.1",
		"v2.17.0-alpha1+build.5":       "2.17.0-alpha1+build.5",
		"webhook-spike-1a2b3c4d-head":  "0.0.0-webhook-spike-1a2b3c4d-head",
		"v2.17-head":                   "0.0.0-v2.17-head",
		"dev":                          "0.0.0-dev",
		"my_task/branch-1a2b3c4d-head": "0.0.0-my-task-branch-1a2b3c4d-head",
	} {
		assert.Equal(t, want, ChartVersion(in), in)
	}
}

func files(t *testing.T, tgz []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(tgz))
	require.NoError(t, err)
	tr := tar.NewReader(gz)
	res := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return res
		}
		require.NoError(t, err)
		b, _ := io.ReadAll(tr)
		res[h.Name] = string(b)
	}
}

func TestPackage(t *testing.T) {
	name, version, tgz, err := Package("v2.17.0", "")
	require.NoError(t, err)
	assert.Equal(t, "rancher-webhook", name)
	assert.Equal(t, "2.17.0", version)

	f := files(t, tgz)
	assert.Contains(t, f["rancher-webhook/Chart.yaml"], "version: 2.17.0\n")
	assert.Contains(t, f["rancher-webhook/Chart.yaml"], `appVersion: "v2.17.0"`)
	assert.Contains(t, f["rancher-webhook/Chart.yaml"], "image: rancher/rancher-webhook:v2.17.0")
	assert.Contains(t, f["rancher-webhook/values.yaml"], "  repository: rancher/rancher-webhook\n")
	assert.Contains(t, f["rancher-webhook/values.yaml"], "  tag: v2.17.0\n")
	// underscore files are embedded, tests are not
	assert.Contains(t, f, "rancher-webhook/templates/_helpers.tpl")
	for p := range f {
		assert.False(t, strings.HasPrefix(p, "rancher-webhook/tests"), p)
	}
	for _, c := range []string{"Chart.yaml", "values.yaml"} {
		assert.NotContains(t, f["rancher-webhook/"+c], "%")
		assert.NotContains(t, f["rancher-webhook/"+c], "0.0.0-VERSION")
	}

	// it is a chart helm can load
	c, err := loader.LoadArchive(bytes.NewReader(tgz))
	require.NoError(t, err)
	acc, err := chart.NewAccessor(c)
	require.NoError(t, err)
	assert.Equal(t, "rancher-webhook", acc.Name())
}

func TestPackageImage(t *testing.T) {
	_, version, tgz, err := Package("my-task-1a2b-head", "k3d-registry:5000/rancher/rancher-webhook:my-task-1a2b-head")
	require.NoError(t, err)
	assert.Equal(t, "0.0.0-my-task-1a2b-head", version)
	f := files(t, tgz)
	assert.Contains(t, f["rancher-webhook/values.yaml"], "  repository: k3d-registry:5000/rancher/rancher-webhook\n")
	assert.Contains(t, f["rancher-webhook/values.yaml"], "  tag: my-task-1a2b-head\n")
	assert.Contains(t, f["rancher-webhook/Chart.yaml"], "image: k3d-registry:5000/rancher/rancher-webhook:my-task-1a2b-head")
}
