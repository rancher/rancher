package nodes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rancher/apiserver/pkg/types"
	"github.com/rancher/rancher/pkg/api/steve/disallow"
	"github.com/rancher/rancher/pkg/api/steve/nodes"
	"github.com/rancher/steve/pkg/accesscontrol"
	"github.com/rancher/steve/pkg/attributes"
	"github.com/rancher/steve/pkg/client"
	"github.com/rancher/steve/pkg/schema"
	"github.com/rancher/steve/pkg/server"
	"github.com/rancher/steve/pkg/server/handler"
	"github.com/rancher/wrangler/v3/pkg/schemas"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kschema "k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"
)

func TestSteveNodeDrainActions(t *testing.T) {
	const (
		apiPath  = "/v1/management.cattle.io.nodes/"
		identity = "node-operator"
		nodeName = "m-test"
	)
	for _, tt := range []struct {
		name, action, input string
		namespace           string
		worker, draining    bool
		canUpdate           bool
		advertised          string
		status              int
	}{
		{name: "drain worker", action: "drain", worker: true, canUpdate: true, advertised: "drain", status: http.StatusNoContent},
		{name: "explicit options", action: "drain", input: `{"ignoreDaemonSets":false,"timeout":60}`, worker: true, canUpdate: true, advertised: "drain", status: http.StatusNoContent},
		{name: "stop drain", action: "stopDrain", worker: true, draining: true, canUpdate: true, advertised: "stopDrain", status: http.StatusNoContent},
		{name: "stale stop", action: "stopDrain", worker: true, canUpdate: true, advertised: "drain", status: http.StatusUnprocessableEntity},
		{name: "non-worker", action: "drain", canUpdate: true, status: http.StatusUnprocessableEntity},
		{name: "invalid timeout", action: "drain", input: `{"timeout":10801}`, worker: true, canUpdate: true, advertised: "drain", status: http.StatusUnprocessableEntity},
		{name: "read-only user", action: "drain", worker: true, status: http.StatusForbidden},
		{name: "different cluster", action: "drain", worker: true, canUpdate: true, namespace: "c-other", status: http.StatusForbidden},
	} {
		t.Run(tt.name, func(t *testing.T) {
			namespace := tt.namespace
			if namespace == "" {
				namespace = "c-test"
			}
			gvr := kschema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "nodes"}
			gvk := gvr.GroupVersion().WithKind("Node")
			obj := &unstructured.Unstructured{Object: map[string]interface{}{
				"spec": map[string]interface{}{
					"worker": tt.worker, "controlPlane": !tt.worker, "description": "preserve me",
				},
			}}
			obj.SetGroupVersionKind(gvk)
			obj.SetNamespace(namespace)
			obj.SetName(nodeName)
			obj.SetResourceVersion("42")
			if tt.draining {
				require.NoError(t, unstructured.SetNestedSlice(obj.Object, []interface{}{
					map[string]interface{}{"type": "Drained", "status": "Unknown"},
				}, "status", "conditions"))
				require.NoError(t, unstructured.SetNestedMap(obj.Object, map[string]interface{}{"timeout": int64(60)}, "spec", "nodeDrainInput"))
			}

			updates := make(chan *unstructured.Unstructured, 1)
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, identity, r.Header.Get("Impersonate-User"))
				assert.Equal(t, "/apis/management.cattle.io/v3/namespaces/"+namespace+"/nodes/"+nodeName, r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPut {
					var update unstructured.Unstructured
					if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&update)) {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					updates <- &update
				}
				assert.NoError(t, json.NewEncoder(w).Encode(obj))
			}))
			defer backend.Close()

			config := &rest.Config{Host: backend.URL}
			clients, err := client.NewFactory(config, true)
			require.NoError(t, err)
			access := &accesscontrol.AccessSet{ID: "node-access"}
			access.Add("get", gvr.GroupResource(), accesscontrol.Access{Namespace: accesscontrol.All, ResourceName: nodeName})
			if tt.canUpdate {
				access.Add("update", gvr.GroupResource(), accesscontrol.Access{Namespace: "c-test", ResourceName: nodeName})
			}

			baseSchemas := types.EmptyAPISchemas()
			factory := schema.NewCollection(t.Context(), baseSchemas, fixedAccess{access})
			steve := &server.Server{SchemaFactory: factory, BaseSchemas: baseSchemas, ClientFactory: clients}
			nodes.Register(steve)
			disallow.Register(steve)
			nodeSchema := &types.APISchema{Schema: &schemas.Schema{ID: "management.cattle.io.node", PluralName: "management.cattle.io.nodes"}}
			attributes.SetGVK(nodeSchema, gvk)
			attributes.SetGVR(nodeSchema, gvr)
			attributes.SetNamespaced(nodeSchema, true)
			attributes.SetVerbs(nodeSchema, []string{"get", "update", "patch"})
			nodeSchema.ByIDHandler = func(_ *types.APIRequest) (types.APIObject, error) {
				return types.APIObject{ID: namespace + "/" + nodeName, Type: nodeSchema.ID, Object: obj}, nil
			}
			factory.Reset(map[string]*types.APISchema{nodeSchema.ID: nodeSchema})

			_, router, err := handler.New(config, factory, func(next http.Handler) http.Handler { return next }, http.NotFoundHandler(), nil, nil)
			require.NoError(t, err)
			send := func(method, query, body string) *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				req := httptest.NewRequest(method, apiPath+namespace+"/"+nodeName+query, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(response, req.WithContext(request.WithUser(req.Context(), &user.DefaultInfo{Name: identity})))
				return response
			}

			before := obj.DeepCopy()
			for range 2 {
				response := send(http.MethodGet, "", "")
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				var responseNode struct{ Actions map[string]string }
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &responseNode))
				for _, action := range []string{"drain", "stopDrain"} {
					assert.Equal(t, action == tt.advertised, responseNode.Actions[action] != "")
				}
			}
			assert.Equal(t, before, obj, "formatting must not mutate the resource")
			response := send(http.MethodPost, "?action="+tt.action, tt.input)
			require.Equal(t, tt.status, response.Code, response.Body.String())
			if tt.status != http.StatusNoContent {
				assert.Empty(t, updates)
				return
			}
			require.Len(t, updates, 1)
			updated := <-updates
			expected := obj.DeepCopy()
			require.NoError(t, unstructured.SetNestedField(expected.Object, tt.action, "spec", "desiredNodeUnschedulable"))
			if tt.action == "drain" {
				timeout, ignoreDaemonSets := int64(120), true
				if tt.input != "" {
					timeout, ignoreDaemonSets = 60, false
				}
				require.NoError(t, unstructured.SetNestedMap(expected.Object, map[string]interface{}{
					"timeout": timeout, "gracePeriod": int64(-1), "ignoreDaemonSets": ignoreDaemonSets,
				}, "spec", "nodeDrainInput"))
			}
			assert.Equal(t, expected, updated)
			assert.Equal(t, http.StatusForbidden, send(http.MethodPatch, "", `{}`).Code)
		})
	}
}

type fixedAccess struct {
	access *accesscontrol.AccessSet
}

func (a fixedAccess) AccessFor(user.Info) *accesscontrol.AccessSet { return a.access }
func (fixedAccess) PurgeUserData(string)                           {}
