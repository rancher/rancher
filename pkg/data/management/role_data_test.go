package management

import (
	"testing"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	managementv3 "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	normanmanagementv3 "github.com/rancher/rancher/pkg/generated/norman/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/generated/norman/management.cattle.io/v3/fakes"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/rancher/pkg/types/config"
	"github.com/rancher/rancher/pkg/wrangler"
	wranglerrbacv1 "github.com/rancher/wrangler/v3/pkg/generated/controllers/rbac/v1"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type mockWranglerManagementInterface struct {
	managementv3.Interface
	globalRole   managementv3.GlobalRoleController
	roleTemplate managementv3.RoleTemplateController
}

func (m *mockWranglerManagementInterface) GlobalRole() managementv3.GlobalRoleController {
	return m.globalRole
}

func (m *mockWranglerManagementInterface) RoleTemplate() managementv3.RoleTemplateController {
	return m.roleTemplate
}

type mockWranglerRBACInterface struct {
	wranglerrbacv1.Interface
	clusterRole wranglerrbacv1.ClusterRoleController
}

func (m *mockWranglerRBACInterface) ClusterRole() wranglerrbacv1.ClusterRoleController {
	return m.clusterRole
}

type mockNormanManagementInterface struct {
	normanmanagementv3.Interface
	globalRoles   normanmanagementv3.GlobalRoleInterface
	roleTemplates normanmanagementv3.RoleTemplateInterface
}

func (m *mockNormanManagementInterface) GlobalRoles(string) normanmanagementv3.GlobalRoleInterface {
	return m.globalRoles
}

func (m *mockNormanManagementInterface) RoleTemplates(string) normanmanagementv3.RoleTemplateInterface {
	return m.roleTemplates
}

func ruleAllowsVerbOnResource(rules []rbacv1.PolicyRule, apiGroup, resource, verb string) bool {
	for _, rule := range rules {
		groupMatches := false
		for _, g := range rule.APIGroups {
			if g == apiGroup || g == rbacv1.APIGroupAll {
				groupMatches = true
				break
			}
		}
		resourceMatches := false
		for _, r := range rule.Resources {
			if r == resource || r == rbacv1.ResourceAll {
				resourceMatches = true
				break
			}
		}
		verbMatches := false
		for _, v := range rule.Verbs {
			if v == verb || v == rbacv1.VerbAll {
				verbMatches = true
				break
			}
		}
		if groupMatches && resourceMatches && verbMatches {
			return true
		}
	}
	return false
}

func TestDefaultRoleTemplatesAllowEphemeralContainers(t *testing.T) {
	oldNoDefaultAdmin := settings.NoDefaultAdmin.Get()
	require.NoError(t, settings.NoDefaultAdmin.Set("true"))
	t.Cleanup(func() {
		_ = settings.NoDefaultAdmin.Set(oldNoDefaultAdmin)
	})

	ctrl := gomock.NewController(t)
	globalRoleController := fake.NewMockNonNamespacedControllerInterface[*v3.GlobalRole, *v3.GlobalRoleList](ctrl)
	globalRoleClient := fake.NewMockNonNamespacedClientInterface[*v3.GlobalRole, *v3.GlobalRoleList](ctrl)
	roleTemplateController := fake.NewMockNonNamespacedControllerInterface[*v3.RoleTemplate, *v3.RoleTemplateList](ctrl)
	roleTemplateClient := fake.NewMockNonNamespacedClientInterface[*v3.RoleTemplate, *v3.RoleTemplateList](ctrl)
	clusterRoleController := fake.NewMockNonNamespacedControllerInterface[*rbacv1.ClusterRole, *rbacv1.ClusterRoleList](ctrl)

	createdRoleTemplates := map[string]*v3.RoleTemplate{}

	globalRoleController.EXPECT().WithImpersonation(gomock.Any()).Return(globalRoleClient, nil)
	globalRoleController.EXPECT().List(gomock.Any()).Return(&v3.GlobalRoleList{}, nil)
	globalRoleClient.EXPECT().Create(gomock.Any()).AnyTimes().DoAndReturn(
		func(role *v3.GlobalRole) (*v3.GlobalRole, error) {
			return role, nil
		})

	roleTemplateController.EXPECT().WithImpersonation(gomock.Any()).Return(roleTemplateClient, nil)
	roleTemplateController.EXPECT().List(gomock.Any()).Return(&v3.RoleTemplateList{}, nil)
	roleTemplateClient.EXPECT().Create(gomock.Any()).AnyTimes().DoAndReturn(
		func(role *v3.RoleTemplate) (*v3.RoleTemplate, error) {
			createdRoleTemplates[role.Name] = role.DeepCopy()
			return role, nil
		})

	clusterRoleController.EXPECT().Get(gomock.Any(), gomock.Any()).Return(
		(*rbacv1.ClusterRole)(nil),
		apierrors.NewNotFound(schema.GroupResource{Group: "rbac.authorization.k8s.io", Resource: "clusterroles"}, "cattle-helm-provisioning-reader"),
	)
	clusterRoleController.EXPECT().Create(gomock.Any()).Return(&rbacv1.ClusterRole{}, nil)

	globalRolesClient := &fakes.GlobalRoleInterfaceMock{
		GetFunc: func(name string, opts metav1.GetOptions) (*v3.GlobalRole, error) {
			return &v3.GlobalRole{
				ObjectMeta: metav1.ObjectMeta{
					Name:        name,
					Annotations: map[string]string{bootstrappedRole: "true"},
				},
			}, nil
		},
	}
	roleTemplatesClient := &fakes.RoleTemplateInterfaceMock{
		GetFunc: func(name string, opts metav1.GetOptions) (*v3.RoleTemplate, error) {
			return nil, apierrors.NewNotFound(schema.GroupResource{Group: "management.cattle.io", Resource: "roletemplates"}, name)
		},
	}

	ctx := &wrangler.Context{
		Mgmt: &mockWranglerManagementInterface{
			globalRole:   globalRoleController,
			roleTemplate: roleTemplateController,
		},
		RBAC: &mockWranglerRBACInterface{
			clusterRole: clusterRoleController,
		},
	}
	management := &config.ManagementContext{
		Management: &mockNormanManagementInterface{
			globalRoles:   globalRolesClient,
			roleTemplates: roleTemplatesClient,
		},
	}

	_, err := addRoles(ctx, management)
	require.NoError(t, err)

	for _, roleName := range []string{"project-owner", "project-member", "workloads-manage"} {
		role, ok := createdRoleTemplates[roleName]
		require.True(t, ok, "expected default role template %q to be created", roleName)
		require.True(t, ruleAllowsVerbOnResource(role.Rules, "", "pods/ephemeralcontainers", "patch"),
			"role template %q should allow patching pods/ephemeralcontainers", roleName)
	}

	require.True(t, ruleAllowsVerbOnResource(createdRoleTemplates["workloads-manage"].Rules, "", "pods", "patch"),
		"workloads-manage should retain its existing pod patch permission")
	require.True(t, ruleAllowsVerbOnResource(createdRoleTemplates["workloads-manage"].Rules, "", "pods/exec", "create"),
		"workloads-manage should retain its existing pods/exec permission")

	for _, roleName := range []string{"read-only", "workloads-view"} {
		role, ok := createdRoleTemplates[roleName]
		require.True(t, ok, "expected default role template %q to be created", roleName)
		require.False(t, ruleAllowsVerbOnResource(role.Rules, "", "pods/ephemeralcontainers", "patch"),
			"role template %q must not allow patching pods/ephemeralcontainers", roleName)
	}
}
