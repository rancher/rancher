package nodes

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/rancher/apiserver/pkg/apierror"
	"github.com/rancher/apiserver/pkg/types"
	normantypes "github.com/rancher/norman/types"
	"github.com/rancher/rancher/pkg/api/norman/customization/node"
	nodestore "github.com/rancher/rancher/pkg/api/norman/store/node"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	managementschema "github.com/rancher/rancher/pkg/schemas/management.cattle.io/v3"
	"github.com/rancher/steve/pkg/client"
	"github.com/rancher/steve/pkg/schema"
	"github.com/rancher/steve/pkg/server"
	"github.com/rancher/wrangler/v3/pkg/schemas"
	"github.com/rancher/wrangler/v3/pkg/schemas/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

const resource = "management.cattle.io/nodes"

func Register(server *server.Server) {
	server.BaseSchemas.MustImportAndCustomize(v3.NodeDrainInput{}, nil)
	server.SchemaFactory.AddTemplate(template(server.ClientFactory))
}

func template(clients client.ClientGetter) schema.Template {
	handler := drainHandler{clients: clients}
	return schema.Template{
		Group: managementschema.Version.Group,
		Kind:  "Node",
		Customize: func(s *types.APISchema) {
			s.ActionHandlers = map[string]http.Handler{"drain": handler, "stopDrain": handler}
			s.ResourceActions = map[string]schemas.Action{"drain": {Input: "nodeDrainInput"}, "stopDrain": {}}
		},
		Formatter: func(request *types.APIRequest, obj *types.RawResource) {
			available := ""
			if request.AccessControl.CanDo(request, resource, "update", obj.APIObject.Namespace(), obj.APIObject.Name()) == nil {
				available = availableAction(obj.APIObject.Data())
			}
			for _, action := range []string{"drain", "stopDrain"} {
				if action != available {
					delete(obj.Actions, action)
				}
			}
		},
	}
}

type drainHandler struct {
	clients client.ClientGetter
}

func (h drainHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	request := types.GetAPIContext(r.Context())
	if err := h.drain(request); err != nil {
		request.WriteError(err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h drainHandler) drain(request *types.APIRequest) error {
	if request.Namespace == "" || request.Name == "" {
		return apierror.NewAPIError(validation.InvalidAction, "drain actions require a namespaced node")
	}
	if err := request.AccessControl.CanDo(request, resource, "update", request.Namespace, request.Name); err != nil {
		return err
	}

	// Use the requesting user's client so Kubernetes also enforces RBAC on the write.
	client, err := h.clients.Client(request, request.Schema, request.Namespace, nil)
	if err != nil {
		return err
	}
	ctx := request.Context()
	current, err := client.Get(ctx, request.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if availableAction(current.Object) != request.Action {
		return apierror.NewAPIError(validation.InvalidAction, fmt.Sprintf("Node %s does not offer %s", request.Name, request.Action))
	}
	if request.Action == "drain" {
		r := request.Request
		if r.ContentLength == 0 {
			r = r.Clone(r.Context())
			r.Body = io.NopCloser(strings.NewReader("{}"))
		}
		body := normantypes.NewAPIContext(r, request.Response, managementschema.Schemas)
		body.Version = &managementschema.Version
		input, err := node.ParseDrainInput(body)
		if err != nil {
			return apierror.NewAPIError(validation.InvalidBodyContent, err.Error())
		}
		options, err := runtime.DefaultUnstructuredConverter.ToUnstructured(input)
		if err != nil {
			return err
		}
		if err := unstructured.SetNestedMap(current.Object, options, "spec", "nodeDrainInput"); err != nil {
			return err
		}
	}
	if err := unstructured.SetNestedField(current.Object, request.Action, "spec", "desiredNodeUnschedulable"); err != nil {
		return err
	}
	_, err = client.Update(ctx, current, metav1.UpdateOptions{})
	return err
}

func availableAction(obj map[string]interface{}) string {
	schema := managementschema.Schemas.Schema(&managementschema.Version, "node")
	// The Norman mapper mutates its input, including nested fields.
	normalized := runtime.DeepCopyJSON(obj)
	schema.Mapper.FromInternal(normalized)
	nodestore.SetState(normalized)
	return node.DrainAction(normalized)
}
