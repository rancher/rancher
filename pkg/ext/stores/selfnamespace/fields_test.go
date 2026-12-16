package selfnamespace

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
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread/selfreadtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite the golden files in testdata")

// TestFieldAllowList fails when a type gains a field. Each new field needs a review of what it can
// hold before it is added to the lists below.
func TestFieldAllowList(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		obj  any
		want []string
	}{
		{
			name: "SelfNamespace",
			obj:  ext.SelfNamespace{},
			want: []string{"status.phase"},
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

func TestGoldenJSON(t *testing.T) {
	t.Parallel()
	namespace := selfreadtest.Namespaces()[0]
	namespace.UID = selfreadtest.SecretValue
	namespace.CreationTimestamp = metav1.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	namespace.Finalizers = []string{selfreadtest.SecretValue}
	namespace.Spec.Finalizers = []corev1.FinalizerName{selfreadtest.SecretValue}

	tests := []struct {
		name string
		obj  any
	}{
		{name: "selfnamespace-gettable", obj: toSelfNamespace("c-a", namespace, true)},
		{name: "selfnamespace-base", obj: toSelfNamespace("c-a", namespace, false)},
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
