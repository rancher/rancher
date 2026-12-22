package main

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChartVersionFor(t *testing.T) {
	for in, want := range map[string]string{
		"v2.17.0":                      "2.17.0",
		"v2.17.0-rc.1":                 "2.17.0-rc.1",
		"v2.17.0-alpha1+build.5":       "2.17.0-alpha1+build.5",
		"webhook-spike-1a2b3c4d-head":  "0.0.0-webhook-spike-1a2b3c4d-head",
		"v2.17-head":                   "0.0.0-v2.17-head",
		"head":                         "0.0.0-head",
		"my_task/branch-1a2b3c4d-head": "0.0.0-my-task-branch-1a2b3c4d-head",
	} {
		if got := chartVersionFor(in); got != want {
			t.Errorf("chartVersionFor(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPackageLocalChart(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "templates"), 0755)
	os.MkdirAll(filepath.Join(dir, "tests"), 0755)
	os.WriteFile(filepath.Join(dir, "Chart.yaml"), []byte("apiVersion: v2\nname: foo\nversion: 0.0.0-VERSION\nappVersion: \"%APP_VERSION%\"\n"), 0644)
	os.WriteFile(filepath.Join(dir, "values.yaml"), []byte("a: b\n"), 0644)
	os.WriteFile(filepath.Join(dir, "templates", "x.yaml"), []byte("x"), 0644)
	os.WriteFile(filepath.Join(dir, "tests", "t.yaml"), []byte("t"), 0644)

	out := t.TempDir()
	p, err := packageLocalChart(dir, "v2.17.0", out)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(p) != "local-foo-2.17.0.tgz" {
		t.Fatalf("unexpected file name %s", p)
	}
	f, _ := os.Open(p)
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	files := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		files[h.Name] = string(b)
	}
	if len(files) != 3 || files["foo/values.yaml"] == "" || files["foo/templates/x.yaml"] == "" {
		t.Fatalf("unexpected files %v", files)
	}
	c := files["foo/Chart.yaml"]
	if !strings.Contains(c, "version: 2.17.0") || !strings.Contains(c, `appVersion: "v2.17.0"`) {
		t.Fatalf("placeholders not substituted:\n%s", c)
	}

	// a chart without placeholders is refused
	os.WriteFile(filepath.Join(dir, "Chart.yaml"), []byte("name: foo\nversion: 1\n"), 0644)
	if _, err := packageLocalChart(dir, "v2.17.0", out); err == nil {
		t.Fatal("expected error")
	}
}
