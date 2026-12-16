package selfproject

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread/selfreadtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite the golden files in testdata")

// TestFieldAllowList fails when a type gains a field. Each new field needs a review of what it can
// hold before it is added to the lists below.
func TestFieldAllowList(t *testing.T) {
	t.Parallel()
	condition := []string{"type", "status", "reason", "message", "lastUpdateTime", "lastTransitionTime"}
	summary := []string{"state", "error", "transitioning", "message"}

	tests := []struct {
		name string
		obj  any
		want []string
	}{
		{
			name: "SelfProject",
			obj:  ext.SelfProject{},
			want: selfreadtest.Concat(
				[]string{"spec.displayName", "spec.description", "spec.clusterName", "status.backingNamespace"},
				selfreadtest.Prefixed("status.conditions[].", condition),
				selfreadtest.Prefixed("status.summary.", summary),
			),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got := selfreadtest.FieldPaths(reflect.TypeOf(test.obj), "")
			want := append([]string(nil), test.want...)
			sort.Strings(got)
			sort.Strings(want)
			assert.Equal(t, want, got)
		})
	}
}

func fullProject() *apimgmtv3.Project {
	return &apimgmtv3.Project{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:         "c-full",
			Name:              "p-full",
			UID:               "uid-p-full",
			ResourceVersion:   "43",
			CreationTimestamp: metav1.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC),
			Labels:            map[string]string{"authz.management.cattle.io/default-project": "true"},
			Annotations:       map[string]string{"x": selfreadtest.SecretValue},
			Finalizers:        []string{selfreadtest.SecretValue},
		},
		Spec: apimgmtv3.ProjectSpec{
			DisplayName:   "Default",
			Description:   "Default project",
			ClusterName:   "c-full",
			ResourceQuota: &apimgmtv3.ProjectResourceQuota{UsedLimit: apimgmtv3.ResourceQuotaLimit{Pods: selfreadtest.SecretValue}},
		},
		Status: apimgmtv3.ProjectStatus{
			Conditions: []apimgmtv3.ProjectCondition{{Type: "BackingNamespaceCreated", Status: "True"}},
		},
	}
}

func TestGoldenJSON(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		obj  any
	}{
		{name: "selfproject", obj: toSelfProject(fullProject())},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := json.MarshalIndent(test.obj, "", "  ")
			require.NoError(t, err)
			got = append(got, '\n')
			assert.NotContains(t, string(got), selfreadtest.SecretValue)

			path := filepath.Join("testdata", test.name+".json")
			if *updateGolden {
				require.NoError(t, os.WriteFile(path, got, 0o644))
			}
			want, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, string(want), string(got))
		})
	}
}
