package generator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rancher/rancher/pkg/norman/types"
)

func TestGeneratedImportsUseConsolidatedModule(t *testing.T) {
	schema := &types.Schema{
		ID:                "widget",
		CodeName:          "Widget",
		PluralName:        "widgets",
		Version:           types.APIVersion{Version: "v1"},
		CollectionMethods: []string{"GET"},
	}
	schemas := []*types.Schema{schema}
	tests := []struct {
		name     string
		file     string
		imports  []string
		generate func(string) error
	}{
		{"client", "zz_generated_client.go", []string{"clientbase"}, func(dir string) error {
			return generateClient(dir, schemas)
		}},
		{"type", "zz_generated_widget.go", []string{"types"}, func(dir string) error {
			return generateType(dir, schema, nil)
		}},
		{"controller", "zz_generated_widget_controller.go", []string{"objectclient", "controller", "resource"}, func(dir string) error {
			return generateController(false, dir, schema, nil)
		}},
		{"lifecycle", "zz_generated_widget_lifecycle_adapter.go", []string{"lifecycle", "resource"}, func(dir string) error {
			return generateLifecycle(false, dir, schema, nil)
		}},
		{"k8s client", "zz_generated_k8s_client.go", []string{"objectclient", "generator"}, func(dir string) error {
			return generateK8sClient(false, dir, &schema.Version, schemas)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := tt.generate(dir); err != nil {
				t.Fatal(err)
			}
			content, err := os.ReadFile(filepath.Join(dir, tt.file))
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range tt.imports {
				want := `"github.com/rancher/rancher/pkg/norman/` + name + `"`
				if !strings.Contains(string(content), want) {
					t.Errorf("generated output does not contain %s", want)
				}
			}
			if strings.Contains(string(content), `"github.com/rancher/norman/`) {
				t.Error("generated output contains the legacy Norman import path")
			}
		})
	}
}
