package server

import (
	"github.com/rancher/rancher/pkg/webhook/admission"
	"github.com/rancher/rancher/pkg/webhook/clients"
	v3 "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/webhook/resolvers"
	"github.com/rancher/rancher/pkg/webhook/resources/auditlog.cattle.io/v1/auditpolicy"
	"github.com/rancher/rancher/pkg/webhook/resources/catalog.cattle.io/v1/clusterrepo"
	"github.com/rancher/rancher/pkg/webhook/resources/cluster.cattle.io/v3/clusterauthtoken"
	"github.com/rancher/rancher/pkg/webhook/resources/cluster.x-k8s.io/v1beta2/machinedeployment"
	"github.com/rancher/rancher/pkg/webhook/resources/core/v1/limitrange"
	nshandler "github.com/rancher/rancher/pkg/webhook/resources/core/v1/namespace"
	"github.com/rancher/rancher/pkg/webhook/resources/core/v1/resourcequota"
	"github.com/rancher/rancher/pkg/webhook/resources/core/v1/secret"
	"github.com/rancher/rancher/pkg/webhook/resources/infrastructure.cluster.x-k8s.io/v1beta2/awscluster"
	"github.com/rancher/rancher/pkg/webhook/resources/infrastructure.cluster.x-k8s.io/v1beta2/awsclusterstaticidentity"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/authconfig"
	managementCluster "github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/cluster"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/clusterproxyconfig"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/clusterroletemplatebinding"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/feature"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/globalrole"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/globalrolebinding"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/nodedriver"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/podsecurityadmissionconfigurationtemplate"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/project"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/projectroletemplatebinding"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/proxyendpoint"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/roletemplate"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/setting"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/token"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/userattribute"
	"github.com/rancher/rancher/pkg/webhook/resources/management.cattle.io/v3/users"
	provisioningCluster "github.com/rancher/rancher/pkg/webhook/resources/provisioning.cattle.io/v1/cluster"
	"github.com/rancher/rancher/pkg/webhook/resources/rbac.authorization.k8s.io/v1/clusterrole"
	"github.com/rancher/rancher/pkg/webhook/resources/rbac.authorization.k8s.io/v1/clusterrolebinding"
	"github.com/rancher/rancher/pkg/webhook/resources/rbac.authorization.k8s.io/v1/role"
	"github.com/rancher/rancher/pkg/webhook/resources/rbac.authorization.k8s.io/v1/rolebinding"
	"github.com/rancher/rancher/pkg/webhook/resources/rke-machine-config.cattle.io/v1/machineconfig"
	"github.com/rancher/rancher/pkg/webhook/resources/rke.cattle.io/v1/controlplane"
)

// Validation returns a list of all ValidatingAdmissionHandlers used by the webhook.
func Validation(clients *clients.Clients) ([]admission.ValidatingAdmissionHandler, error) {
	var userCache v3.UserCache
	var settingCache v3.SettingCache
	if clients.MultiClusterManagement {
		userCache = clients.Management.User().Cache()
		settingCache = clients.Management.Setting().Cache()
	}

	clusters := managementCluster.NewValidator(
		clients.K8s.AuthorizationV1().SubjectAccessReviews(),
		clients.Management.PodSecurityAdmissionConfigurationTemplate().Cache(),
		userCache,
		clients.Management.Feature().Cache(),
		settingCache,
	)

	handlers := []admission.ValidatingAdmissionHandler{
		feature.NewValidator(),
		clusters,
		machineconfig.NewValidator(),
		nshandler.NewValidator(clients.K8s.AuthorizationV1().SubjectAccessReviews(), clients.MultiClusterManagement),
		clusterrepo.NewValidator(),
		auditpolicy.NewValidator(),
		resourcequota.NewValidator(),
		limitrange.NewValidator(),
	}

	if clients.MultiClusterManagement {
		crtbResolver := resolvers.NewCRTBRuleResolver(clients.Management.ClusterRoleTemplateBinding().Cache(), clients.RoleTemplateResolver)
		prtbResolver := resolvers.NewPRTBRuleResolver(clients.Management.ProjectRoleTemplateBinding().Cache(), clients.RoleTemplateResolver)
		prtbClusterScopedResolver := resolvers.NewPRTBClusterScopedRuleResolver(clients.Management.ProjectRoleTemplateBinding().Cache(), clients.RoleTemplateResolver)
		grbResolvers := resolvers.NewGRBRuleResolvers(clients.Management.GlobalRoleBinding().Cache(), clients.GlobalRoleResolver)

		handlers = append(
			handlers,
			provisioningCluster.NewProvisioningClusterValidator(clients),
			clusterproxyconfig.NewValidator(clients.Management.ClusterProxyConfig().Cache()),
			podsecurityadmissionconfigurationtemplate.NewValidator(clients.Management.Cluster().Cache(), clients.Provisioning.Cluster().Cache()),
			globalrole.NewValidator(clients.DefaultResolver, grbResolvers, clients.K8s.AuthorizationV1().SubjectAccessReviews(), clients.GlobalRoleResolver),
			globalrolebinding.NewValidator(clients.DefaultResolver, grbResolvers, clients.K8s.AuthorizationV1().SubjectAccessReviews(), clients.GlobalRoleResolver),
			projectroletemplatebinding.NewValidator(prtbResolver, crtbResolver, prtbClusterScopedResolver, clients.DefaultResolver, clients.RoleTemplateResolver, clients.Management.Cluster().Cache(), clients.Management.Project().Cache(), clients.Management.ProjectRoleTemplateBinding().Cache()),
			clusterroletemplatebinding.NewValidator(crtbResolver, clients.DefaultResolver, clients.RoleTemplateResolver, clients.Management.GlobalRoleBinding().Cache(), clients.Management.Cluster().Cache(), clients.Management.ClusterRoleTemplateBinding().Cache()),
			roletemplate.NewValidator(clients.DefaultResolver, clients.RoleTemplateResolver, clients.K8s.AuthorizationV1().SubjectAccessReviews(), clients.Management.GlobalRole().Cache()),
			secret.NewValidator(clients.RBAC.Role().Cache(), clients.RBAC.RoleBinding().Cache()),
			nodedriver.NewValidator(clients.Dynamic),
			project.NewValidator(clients.Management.Cluster().Cache(), clients.Management.User().Cache()),
			role.NewValidator(),
			rolebinding.NewValidator(),
			setting.NewValidator(clients.Management.Cluster().Cache(), clients.Management.Setting().Cache()),
			token.NewValidator(),
			userattribute.NewValidator(),
			clusterrole.NewValidator(),
			clusterrolebinding.NewValidator(),
			authconfig.NewValidator(
				clients.Management.Feature().Cache(),
				clients.Management.AuthConfig().Cache(),
			),
			users.NewValidator(
				clients.Management.UserAttribute().Cache(),
				clients.K8s.AuthorizationV1().SubjectAccessReviews(),
				clients.DefaultResolver,
				clients.Management.User().Cache(),
				clients.Management.Feature().Cache(),
				clients.Management.AuthConfig().Cache(),
			),
			machinedeployment.NewValidator(clients.Provisioning.Cluster().Cache(), clients.Provisioning.Cluster(), clients.Dynamic),
			proxyendpoint.NewValidator(),
			awscluster.NewValidator(clients.Dynamic, clients.Core.Secret(), clients.K8s.AuthorizationV1().SubjectAccessReviews()),
			awsclusterstaticidentity.NewValidator(clients.Core.Secret(), clients.K8s.AuthorizationV1().SubjectAccessReviews()),
			controlplane.NewValidator(),
		)
	} else {
		handlers = append(handlers, clusterauthtoken.NewValidator())
	}

	return handlers, nil
}

// Mutation returns a list of all MutatingAdmissionHandlers used by the webhook.
func Mutation(clients *clients.Clients) ([]admission.MutatingAdmissionHandler, error) {
	mutators := []admission.MutatingAdmissionHandler{
		provisioningCluster.NewProvisioningClusterMutator(clients.Core.Secret(), clients.Management.PodSecurityAdmissionConfigurationTemplate().Cache()),
		managementCluster.NewManagementClusterMutator(),
		&machineconfig.Mutator{},
	}

	if clients.MultiClusterManagement {
		secrets := secret.NewMutator(clients.RBAC.Role(), clients.RBAC.RoleBinding(), clients.Management.Setting().Cache(), clients.Management.User().Cache())
		projects := project.NewMutator(clients.Core.Namespace().Cache(), clients.Management.RoleTemplate().Cache(), clients.Management.Project().Cache())
		grbs := globalrolebinding.NewMutator(clients.Management.GlobalRole().Cache())
		prtbs := projectroletemplatebinding.NewMutator()
		crtbs := clusterroletemplatebinding.NewMutator()
		mutators = append(mutators, secrets, projects, grbs, prtbs, crtbs)
	}

	return mutators, nil
}
