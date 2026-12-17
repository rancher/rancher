package userpreferences

import (
	"context"
	"net/http"
	"testing"

	"github.com/rancher/apiserver/pkg/types"
	steveclient "github.com/rancher/steve/pkg/client"
	"github.com/rancher/wrangler/v3/pkg/schemas"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"
)

var namespaceGVR = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}

type fakeClientGetter struct {
	steveclient.ClientGetter
	client dynamic.ResourceInterface
}

func (f *fakeClientGetter) AdminClient(_ *types.APIRequest, _ *types.APISchema, _ string, _ rest.WarningHandler) (dynamic.ResourceInterface, error) {
	return f.client, nil
}

func newNamespaceAPIRequest(t *testing.T) *types.APIRequest {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPut, "/", nil)
	require.NoError(t, err)
	return &types.APIRequest{
		Request: req,
		Schemas: types.EmptyAPISchemas().MustAddSchema(types.APISchema{Schema: &schemas.Schema{ID: "namespace"}}),
	}
}

func TestCreateNamespace(t *testing.T) {
	const nsName = "u-abc12"

	t.Run("creates namespace annotated as system namespace", func(t *testing.T) {
		dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
		store := &rancherPrefStore{cg: &fakeClientGetter{client: dyn.Resource(namespaceGVR)}}

		require.NoError(t, store.createNamespace(newNamespaceAPIRequest(t), nsName))

		ns, err := dyn.Resource(namespaceGVR).Get(context.Background(), nsName, metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, "true", ns.GetAnnotations()["management.cattle.io/system-namespace"])
	})

	t.Run("existing namespace is left untouched", func(t *testing.T) {
		existing := &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Namespace",
			"metadata":   map[string]interface{}{"name": nsName},
		}}
		dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), existing)
		store := &rancherPrefStore{cg: &fakeClientGetter{client: dyn.Resource(namespaceGVR)}}

		require.NoError(t, store.createNamespace(newNamespaceAPIRequest(t), nsName))

		ns, err := dyn.Resource(namespaceGVR).Get(context.Background(), nsName, metav1.GetOptions{})
		require.NoError(t, err)
		assert.Empty(t, ns.GetAnnotations())
		for _, action := range dyn.Actions() {
			assert.NotEqual(t, "create", action.GetVerb(), "unexpected create action")
		}
	})
}
