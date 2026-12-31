package management

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	rbacv1 "k8s.io/api/rbac/v1"
)

func TestReadOnlyRoleTemplatePermissions(t *testing.T) {
	rb := buildRoleTemplates()

	var readOnlyRole *roleBuilder
	for current := rb.first(); current != nil; current = current.next {
		if current.name == "read-only" {
			readOnlyRole = current
			break
		}
	}
	require.NotNil(t, readOnlyRole, "expected read-only role template to exist")
	assert.Equal(t, "project", readOnlyRole.context)
	assert.Equal(t, []string{"view"}, readOnlyRole.roleTemplateNames)

	rules := readOnlyRole.policyRules()

	expectedRules := []rbacv1.PolicyRule{
		{
			APIGroups: []string{"security.istio.io"},
			Resources: []string{"authorizationpolicies", "requestauthentications"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"telemetry.istio.io"},
			Resources: []string{"telemetries"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"gateway.networking.k8s.io"},
			Resources: []string{"httproutes", "grpcroutes", "tcproutes", "tlsroutes", "udproutes"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"traefik.io"},
			Resources: []string{
				"ingressroutes",
				"ingressroutetcps",
				"ingressrouteudps",
				"middlewares",
				"middlewaretcps",
				"tlsoptions",
				"tlsstores",
				"serverstransports",
				"serverstransporttcps",
			},
			Verbs: []string{"get", "list", "watch"},
		},
	}

	for _, expected := range expectedRules {
		assert.Contains(t, rules, expected)
	}

	readOnlyVerbs := []string{"get", "list", "watch"}
	for _, rule := range rules {
		for _, verb := range rule.Verbs {
			assert.Contains(t, readOnlyVerbs, verb, "read-only role must not grant non-read verb %q on %v", verb, rule.Resources)
		}
	}
}
