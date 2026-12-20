package node_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rancher/norman/api"
	"github.com/rancher/norman/types"
	"github.com/rancher/rancher/pkg/api/norman/customization/node"
	nodestore "github.com/rancher/rancher/pkg/api/norman/store/node"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	managementschema "github.com/rancher/rancher/pkg/schemas/management.cattle.io/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDrainActionAvailability(t *testing.T) {
	for _, tt := range []struct {
		name, action, state                 string
		worker, controlPlane, unschedulable bool
		condition                           map[string]interface{}
		allowed                             bool
	}{
		{name: "control plane only", action: "drain", state: "active", controlPlane: true},
		{name: "worker active", action: "drain", state: "active", worker: true, allowed: true},
		{name: "roleless node", action: "drain", state: "active", allowed: true},
		{name: "worker cordoned", action: "drain", state: "active", worker: true, unschedulable: true, allowed: true},
		{name: "worker drained", action: "drain", state: "active", worker: true, unschedulable: true,
			condition: map[string]interface{}{"type": "Drained", "status": "True"}},
		{name: "worker provisioning", action: "drain", state: "provisioning", worker: true},
		{name: "worker already draining", action: "drain", state: "draining", worker: true},
		{name: "stop current drain", action: "stopDrain", state: "draining", worker: true, allowed: true},
		{name: "stop stale drain", action: "stopDrain", state: "active", worker: true},
		{name: "retry with override", action: "drain", state: "draining", worker: true, allowed: true,
			condition: map[string]interface{}{"type": "Drained", "status": "False", "message": "use --force"}},
		{name: "stop after overridable failure", action: "stopDrain", state: "draining", worker: true,
			condition: map[string]interface{}{"type": "Drained", "status": "False", "message": "use --force"}},
		{name: "cordon worker", action: "cordon", state: "active", worker: true, allowed: true},
		{name: "uncordon worker", action: "uncordon", state: "active", worker: true, unschedulable: true, allowed: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const path = "/v3/nodes/c-test:m-test"
			store := &recordingNodeStore{node: map[string]interface{}{
				"id": "c-test:m-test", "type": "node", "state": tt.state, "worker": tt.worker,
				"controlPlane": tt.controlPlane, "unschedulable": tt.unschedulable,
			}}
			if tt.condition != nil {
				store.node["conditions"] = []interface{}{tt.condition}
			}
			server := api.NewAPIServer()
			require.NoError(t, server.AddSchemas(managementschema.Schemas))
			schema := server.Schemas.Schema(&managementschema.Version, "node")
			schema.Store = store
			nodestore.SetupStore(schema)
			schema.Formatter = node.Formatter
			schema.ActionHandler = node.ActionWrapper{}.ActionHandler

			response := httptest.NewRecorder()
			server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			var resource struct{ Actions map[string]string }
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &resource))
			_, advertised := resource.Actions[tt.action]
			require.Equal(t, tt.allowed, advertised, "advertised actions: %v", resource.Actions)

			response = httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, path+"?action="+tt.action, strings.NewReader(`{"force":true}`))
			request.Header.Set("Content-Type", "application/json")
			server.ServeHTTP(response, request)
			if !tt.allowed {
				assert.Equal(t, http.StatusUnprocessableEntity, response.Code, "unadvertised %s returned %d: %s", tt.action, response.Code, response.Body.String())
				assert.Contains(t, response.Body.String(), `"code":"InvalidAction"`)
				assert.Nil(t, store.updated, "unadvertised action must not update the node")
				return
			}
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			want := tt.action
			switch tt.action {
			case "cordon":
				want = "true"
			case "uncordon":
				want = "false"
			}
			assert.Equal(t, want, store.updated["desiredNodeUnschedulable"])
			if tt.action == "drain" {
				input, ok := store.updated["nodeDrainInput"].(*v3.NodeDrainInput)
				require.True(t, ok)
				assert.True(t, input.Force)
				require.NotNil(t, input.IgnoreDaemonSets)
				assert.True(t, *input.IgnoreDaemonSets)
			} else {
				assert.NotContains(t, store.updated, "nodeDrainInput")
			}
		})
	}
}

type recordingNodeStore struct {
	types.Store
	node, updated map[string]interface{}
}

func (s *recordingNodeStore) ByID(_ *types.APIContext, _ *types.Schema, _ string) (map[string]interface{}, error) {
	return maps.Clone(s.node), nil
}

func (s *recordingNodeStore) Update(_ *types.APIContext, _ *types.Schema, data map[string]interface{}, _ string) (map[string]interface{}, error) {
	s.updated = data
	return data, nil
}
