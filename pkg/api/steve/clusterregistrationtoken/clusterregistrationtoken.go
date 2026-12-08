package clusterregistrationtoken

import (
	"github.com/rancher/apiserver/pkg/types"
	v32 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	crtcontroller "github.com/rancher/rancher/pkg/controllers/dashboard/clusterregistrationtoken"
	mgmtcontrollers "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/wrangler"
	schema2 "github.com/rancher/steve/pkg/schema"
	steve "github.com/rancher/steve/pkg/server"
	corecontrollers "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
	"github.com/sirupsen/logrus"
)

func Register(server *steve.Server, clients *wrangler.Context) {
	secretCache := clients.Core.Secret().Cache()
	clusterCache := clients.Mgmt.Cluster().Cache()

	server.SchemaFactory.AddTemplate(schema2.Template{
		Group:     "management.cattle.io",
		Kind:      "ClusterRegistrationToken",
		Formatter: formatter(secretCache, clusterCache), // Formatter applies to all operations: GET, List, Watch
	})
}

var commandFields = []string{
	"command",
	"insecureCommand",
	"manifestUrl",
	"nodeCommand",
	"insecureNodeCommand",
	"windowsNodeCommand",
	"insecureWindowsNodeCommand",
}

func formatter(secretCache corecontrollers.SecretCache, clusterCache mgmtcontrollers.ClusterCache) types.Formatter {
	return func(request *types.APIRequest, resource *types.RawResource) {
		tokenSecretName := resource.APIObject.Data().String("status", "tokenSecretName")
		if tokenSecretName == "" {
			logrus.Tracef("[CRT steve] no tokenSecretName, clearing commands")
			clearCommands(resource)
			return
		}

		ns := resource.APIObject.Namespace()
		secret, err := secretCache.Get(ns, tokenSecretName)
		if err != nil {
			logrus.Tracef("[CRT steve] failed to get token secret %s: %v", tokenSecretName, err)
			clearCommands(resource)
			return
		}

		token := string(secret.Data["token"])
		if token == "" {
			logrus.Tracef("[CRT steve] empty token in secret %s, clearing commands", tokenSecretName)
			clearCommands(resource)
			return
		}

		clusterName := resource.APIObject.Data().String("spec", "clusterName")
		if clusterName == "" {
			clusterName = ns
		}
		cluster, err := clusterCache.Get(clusterName)
		if err != nil {
			logrus.Tracef("[CRT steve] failed to get cluster %s: %v", clusterName, err)
			clearCommands(resource)
			return
		}

		status, err := crtcontroller.AssignCommandsWithToken(&v32.ClusterRegistrationTokenStatus{}, cluster, token)
		if err != nil {
			logrus.Tracef("[CRT steve] failed to assign commands for cluster %s: %v", clusterName, err)
			clearCommands(resource)
			return
		}

		resource.APIObject.Data().SetNested(token, "status", "token")
		setCommands(resource, &status)
	}
}

func setCommands(resource *types.RawResource, status *v32.ClusterRegistrationTokenStatus) {
	resource.APIObject.Data().SetNested(status.Command, "status", "command")
	resource.APIObject.Data().SetNested(status.InsecureCommand, "status", "insecureCommand")
	resource.APIObject.Data().SetNested(status.ManifestURL, "status", "manifestUrl")
	resource.APIObject.Data().SetNested(status.NodeCommand, "status", "nodeCommand")
	resource.APIObject.Data().SetNested(status.InsecureNodeCommand, "status", "insecureNodeCommand")
	resource.APIObject.Data().SetNested(status.WindowsNodeCommand, "status", "windowsNodeCommand")
	resource.APIObject.Data().SetNested(status.InsecureWindowsNodeCommand, "status", "insecureWindowsNodeCommand")
}

func clearCommands(resource *types.RawResource) {
	for _, field := range commandFields {
		if resource.APIObject.Data().String("status", field) != "" {
			resource.APIObject.Data().SetNested("", "status", field)
		}
	}
}
