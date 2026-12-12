package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rancher/apiserver/pkg/apierror"
	"github.com/rancher/apiserver/pkg/handlers"
	"github.com/rancher/apiserver/pkg/types"
	"github.com/rancher/apiserver/pkg/writer"
	"github.com/rancher/lasso/pkg/controller"
	"github.com/rancher/rancher/pkg/catalogv2/helmop"
	catalogcontrollers "github.com/rancher/rancher/pkg/generated/controllers/catalog.cattle.io/v1"
	steveclient "github.com/rancher/steve/pkg/client"
	corecontrollers "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
	rbaccontrollers "github.com/rancher/wrangler/v3/pkg/generated/controllers/rbac/v1"
	"github.com/rancher/wrangler/v3/pkg/schemas"
	"github.com/rancher/wrangler/v3/pkg/schemas/validation"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"
)

func TestOperationServeHTTPError(t *testing.T) {
	denied := apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "helm-operation-example", errors.New("operation pods are refused"))
	denied.ErrStatus.Kind = "Status"
	denied.ErrStatus.APIVersion = "v1"
	// Let Helm prepare the operation, then reject only the Pod create request.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch path := req.URL.Path; {
		case req.Method == http.MethodPost && path == "/api/v1/namespaces/cattle-system/pods":
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(denied.Status())
		case strings.HasSuffix(path, "/clusterrepos/example"):
			fmt.Fprint(w, `{"apiVersion":"catalog.cattle.io/v1","kind":"ClusterRepo","metadata":{"name":"example"}}`)
		case strings.HasSuffix(path, "/apps/example"):
			fmt.Fprint(w, `{"apiVersion":"catalog.cattle.io/v1","kind":"App","metadata":{"name":"example","namespace":"default"},"spec":{"name":"example"}}`)
		case strings.HasSuffix(path, "/secrets"):
			// Steve waits for the service account token before creating the Pod.
			fmt.Fprint(w, `{"metadata":{"name":"test-secret"},"data":{"token":"dGVzdA=="}}`)
		default:
			fmt.Fprint(w, `{"metadata":{"name":"test","namespace":"cattle-system"}}`)
		}
	}))
	defer server.Close()

	cfg := &rest.Config{Host: server.URL}
	factory, err := controller.NewSharedControllerFactoryFromConfig(cfg, nil)
	require.NoError(t, err)
	client, err := steveclient.NewFactory(cfg, false)
	require.NoError(t, err)
	core := corecontrollers.New(factory)
	ops := helmop.NewOperations(client, catalogcontrollers.New(factory), rbaccontrollers.New(factory), nil, core.Pod(), core.Node(), core.Secret())
	handler := newOperation(ops, "")

	tests := []struct {
		name, resource, action, body string
		status                       int
		code, message                string
	}{
		{"install", "clusterrepo", "install", "{}", http.StatusForbidden, "Forbidden", denied.Error()},
		{"upgrade", "clusterrepo", "upgrade", "{}", http.StatusForbidden, "Forbidden", denied.Error()},
		{"uninstall", "app", "uninstall", "{}", http.StatusForbidden, "Forbidden", denied.Error()},
		{"internal error", "clusterrepo", "install", "", http.StatusInternalServerError, "ServerError", "EOF"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := request.WithUser(t.Context(), &user.DefaultInfo{Name: "test-user"})
			response := httptest.NewRecorder()
			apiRequest := types.StoreAPIContext(&types.APIRequest{
				Request:      httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(tt.body)),
				Response:     response,
				Type:         "catalog.cattle.io." + tt.resource,
				Namespace:    "default",
				Name:         "example",
				Action:       tt.action,
				Schema:       &types.APISchema{Schema: &schemas.Schema{ID: "error"}},
				Schemas:      &types.APISchemas{},
				ErrorHandler: handlers.ErrorHandler,
				ResponseWriter: &writer.EncodingResponseWriter{
					ContentType: "application/json",
					Encoder:     func(w io.Writer, value any) error { return json.NewEncoder(w).Encode(value) },
				},
			})

			handler.ServeHTTP(response, apiRequest.Request)

			require.Equal(t, tt.status, response.Code, response.Body.String())
			var payload struct {
				Status        int
				Code, Message string
			}
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
			require.Equal(t, tt.status, payload.Status)
			require.Equal(t, tt.code, payload.Code)
			require.Equal(t, tt.message, payload.Message)
		})
	}
}

func TestChartActionError(t *testing.T) {
	conflict := apierrors.NewConflict(schema.GroupResource{Resource: "pods"}, "helm-operation-example", errors.New("object has changed"))
	err := chartActionError(fmt.Errorf("create operation: %w", conflict))
	require.Equal(t, apierror.NewAPIError(validation.ErrorCode{Status: http.StatusConflict, Code: "Conflict"}, conflict.Error()), err)

	existing := apierror.NewAPIError(validation.InvalidBodyContent, "invalid action")
	require.Same(t, existing, chartActionError(existing))
	for _, code := range []int32{0, http.StatusOK, 600} {
		invalid := &apierrors.StatusError{}
		invalid.ErrStatus.Code = code
		require.Same(t, invalid, chartActionError(invalid))
	}
}
