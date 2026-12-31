package management

import (
	"testing"

	"github.com/stretchr/testify/assert"
	rbacv1 "k8s.io/api/rbac/v1"
)

func TestUserRoleGrantsGetAndListOnSelfClustersProjectsAndNamespaces(t *testing.T) {
	t.Parallel()
	want := rbacv1.PolicyRule{
		APIGroups: []string{"ext.cattle.io"},
		Resources: []string{"selfclusters", "selfprojects", "selfnamespaces"},
		Verbs:     []string{"get", "list"},
	}

	role := addUserRules(newRoleBuilder().addRole("User", "user"))
	assert.Contains(t, role.policyRules(), want)
}
