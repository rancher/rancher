package auth_test

import (
	"encoding/json"
	"reflect"
	"sort"
	"testing"

	apisv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/webhook/auth"
	v3 "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	wranglerv1 "github.com/rancher/wrangler/v3/pkg/generated/controllers/rbac/v1"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/suite"
	"go.uber.org/mock/gomock"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const invalidName = "bad-template-name"

type Rules []rbacv1.PolicyRule

func (r Rules) Len() int      { return len(r) }
func (r Rules) Swap(i, j int) { r[i], r[j] = r[j], r[i] }
func (r Rules) Less(i, j int) bool {
	iData, _ := json.Marshal(r[i])
	jData, _ := json.Marshal(r[j])
	return string(iData) < string(jData)
}

// Equal check if to list of policy rules are equal ignoring rule order, but not duplicates.
func (r Rules) Equal(r2 Rules) bool {
	if r == nil && r2 == nil {
		return true
	}
	if r == nil || r2 == nil {
		return false
	}
	if r.Len() != r2.Len() {
		return false
	}
	// sort the list since we don't care about rule order
	sort.Stable(r)
	sort.Stable(r2)

	for i := range r {
		if !reflect.DeepEqual(r[i], r2[i]) {
			return false
		}
	}
	return true
}

type RoleTemplateResolverSuite struct {
	suite.Suite
	adminRT                *apisv3.RoleTemplate
	readNodesRT            *apisv3.RoleTemplate
	writeNodesRT           *apisv3.RoleTemplate
	inheritedRT            *apisv3.RoleTemplate
	externalRulesClusterRT *apisv3.RoleTemplate
	externalRulesProjectRT *apisv3.RoleTemplate
	externalClusterRT      *apisv3.RoleTemplate
	externalProjectRT      *apisv3.RoleTemplate
	invalidInhertedRT      *apisv3.RoleTemplate

	readServiceCR *rbacv1.ClusterRole
	writeNodesCR  *rbacv1.ClusterRole
}

func TestRoleTemplateResolver(t *testing.T) {
	suite.Run(t, new(RoleTemplateResolverSuite))
}

func (r *RoleTemplateResolverSuite) SetupSuite() {
	ruleReadPods := rbacv1.PolicyRule{
		Verbs:     []string{"GET", "WATCH"},
		APIGroups: []string{"v1"},
		Resources: []string{"pods"},
	}
	ruleReadServices := rbacv1.PolicyRule{
		Verbs:     []string{"GET", "WATCH"},
		APIGroups: []string{"v1"},
		Resources: []string{"services"},
	}
	ruleWriteNodes := rbacv1.PolicyRule{
		Verbs:     []string{"PUT", "CREATE", "UPDATE"},
		APIGroups: []string{"v1"},
		Resources: []string{"nodes"},
	}
	ruleAdmin := rbacv1.PolicyRule{
		Verbs:     []string{"*"},
		APIGroups: []string{"*"},
		Resources: []string{"*"},
	}
	r.readServiceCR = &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "read-services"},
		Rules:      []rbacv1.PolicyRule{ruleReadServices},
	}
	r.writeNodesCR = &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "write-nodes"},
		Rules:      []rbacv1.PolicyRule{ruleWriteNodes},
	}

	r.readNodesRT = &apisv3.RoleTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name: "read-role",
		},
		DisplayName: "Read Role",
		Rules:       []rbacv1.PolicyRule{ruleReadPods},
		Context:     "cluster",
	}
	r.writeNodesRT = &apisv3.RoleTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name: "write-role",
		},
		DisplayName:       "Read Role",
		Rules:             []rbacv1.PolicyRule{ruleWriteNodes},
		RoleTemplateNames: []string{r.readNodesRT.Name},
		Context:           "cluster",
	}
	r.adminRT = &apisv3.RoleTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name: "admin-role",
		},
		DisplayName:    "Admin Role",
		Rules:          []rbacv1.PolicyRule{ruleAdmin},
		Builtin:        true,
		Administrative: true,
		Context:        "cluster",
	}
	r.externalRulesClusterRT = &apisv3.RoleTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name: r.readServiceCR.Name,
		},
		DisplayName:   "External Role",
		Context:       "cluster",
		External:      true,
		ExternalRules: []rbacv1.PolicyRule{ruleWriteNodes},
	}
	r.externalRulesProjectRT = &apisv3.RoleTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name: r.readServiceCR.Name,
		},
		DisplayName:   "External Role",
		Context:       "project",
		External:      true,
		ExternalRules: []rbacv1.PolicyRule{ruleWriteNodes},
	}
	r.externalClusterRT = &apisv3.RoleTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name: r.readServiceCR.Name,
		},
		DisplayName: "External Role",
		Context:     "cluster",
		External:    true,
	}
	r.externalProjectRT = &apisv3.RoleTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name: r.readServiceCR.Name,
		},
		DisplayName: "External Role",
		Context:     "project",
		External:    true,
	}
	r.inheritedRT = &apisv3.RoleTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name: "inherited-role",
		},
		DisplayName:       "Inherited Role",
		Locked:            true,
		Context:           "cluster",
		RoleTemplateNames: []string{r.writeNodesRT.Name},
	}
	r.invalidInhertedRT = &apisv3.RoleTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name: "invalid-inherited-role",
		},
		DisplayName:       "Inherited Role",
		Locked:            true,
		Context:           "cluster",
		RoleTemplateNames: []string{invalidName},
	}
}

func (r *RoleTemplateResolverSuite) TestRoleTemplateResolver() {
	type args struct {
		name   string
		caches func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache)
	}
	tests := []struct {
		name    string
		args    args
		want    Rules
		wantErr bool
	}{
		// Base Get simple role
		{
			name: "Test simple Role Template",
			args: args{
				caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
					ctrl := gomock.NewController(r.T())
					roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
					roleTemplateCache.EXPECT().Get(r.adminRT.Name).Return(r.adminRT, nil).AnyTimes()
					clusterRoleCache := fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)

					return roleTemplateCache, clusterRoleCache
				},
				name: r.adminRT.Name,
			},
			want:    r.adminRT.Rules,
			wantErr: false,
		},
		// Get double inherited
		{
			name: "Test inherited Role Templates",
			args: args{
				caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
					ctrl := gomock.NewController(r.T())
					roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
					roleTemplateCache.EXPECT().Get(r.inheritedRT.Name).Return(r.inheritedRT, nil)
					roleTemplateCache.EXPECT().Get(r.readNodesRT.Name).Return(r.readNodesRT, nil)
					roleTemplateCache.EXPECT().Get(r.writeNodesRT.Name).Return(r.writeNodesRT, nil)
					clusterRoleCache := fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)

					return roleTemplateCache, clusterRoleCache
				},
				name: r.inheritedRT.Name,
			},
			want:    append(r.inheritedRT.Rules, append(r.readNodesRT.Rules, r.writeNodesRT.Rules...)...),
			wantErr: false,
		},
		{
			name: "Test externalRules (context=cluster) ",
			args: args{
				caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
					ctrl := gomock.NewController(r.T())
					roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
					roleTemplateCache.EXPECT().Get(r.externalRulesClusterRT.Name).Return(r.externalRulesClusterRT, nil)
					clusterRoleCache := fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)
					return roleTemplateCache, clusterRoleCache
				},
				name: r.externalRulesClusterRT.Name,
			},
			want:    r.writeNodesCR.Rules,
			wantErr: false,
		},
		{
			name: "Test externalRules (context=project)",
			args: args{
				caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
					ctrl := gomock.NewController(r.T())
					roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
					roleTemplateCache.EXPECT().Get(r.externalRulesProjectRT.Name).Return(r.externalRulesProjectRT, nil)
					clusterRoleCache := fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)
					return roleTemplateCache, clusterRoleCache
				},
				name: r.externalRulesProjectRT.Name,
			},
			want:    r.writeNodesCR.Rules,
			wantErr: false,
		},
		{
			name: "Test external cluster role (context=cluster)",
			args: args{
				caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
					ctrl := gomock.NewController(r.T())
					roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
					roleTemplateCache.EXPECT().Get(r.externalClusterRT.Name).Return(r.externalClusterRT, nil)
					clusterRoleCache := fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)
					clusterRoleCache.EXPECT().Get(r.readServiceCR.Name).Return(r.readServiceCR, nil)

					return roleTemplateCache, clusterRoleCache
				},
				name: r.externalClusterRT.Name,
			},
			want:    r.readServiceCR.Rules,
			wantErr: false,
		},
		{
			name: "Test external cluster role (context=project)",
			args: args{
				caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
					ctrl := gomock.NewController(r.T())
					roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
					roleTemplateCache.EXPECT().Get(r.externalProjectRT.Name).Return(r.externalProjectRT, nil)
					clusterRoleCache := fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)
					clusterRoleCache.EXPECT().Get(r.readServiceCR.Name).Return(r.readServiceCR, nil)

					return roleTemplateCache, clusterRoleCache
				},
				name: r.externalProjectRT.Name,
			},
			want:    r.readServiceCR.Rules,
			wantErr: false,
		},
		{
			name: "Test non-existing external cluster role (context=cluster)",
			args: args{
				caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
					ctrl := gomock.NewController(r.T())
					roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
					roleTemplateCache.EXPECT().Get(r.externalClusterRT.Name).Return(r.externalClusterRT, nil)
					clusterRoleCache := fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)
					clusterRoleCache.EXPECT().Get(r.readServiceCR.Name).Return(nil, errExpected)

					return roleTemplateCache, clusterRoleCache
				},
				name: r.externalClusterRT.Name,
			},
			wantErr: true,
		},
		{
			name: "Test non-existing external cluster role (context=project)",
			args: args{
				caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
					ctrl := gomock.NewController(r.T())
					roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
					roleTemplateCache.EXPECT().Get(r.externalProjectRT.Name).Return(r.externalProjectRT, nil)
					clusterRoleCache := fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)
					clusterRoleCache.EXPECT().Get(r.readServiceCR.Name).Return(nil, errExpected)

					return roleTemplateCache, clusterRoleCache
				},
				name: r.externalProjectRT.Name,
			},
			wantErr: true,
		},
		// Get unknown role
		{
			name: "Test invalid template name",
			args: args{
				caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
					ctrl := gomock.NewController(r.T())
					roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
					roleTemplateCache.EXPECT().Get(invalidName).Return(nil, errExpected)
					clusterRoleCache := fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)

					return roleTemplateCache, clusterRoleCache
				},
				name: invalidName,
			},
			want:    nil,
			wantErr: true,
		},
		// get unknown inherited role
		{
			name: "Test invalid inherted template name",
			args: args{
				caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
					ctrl := gomock.NewController(r.T())
					roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
					roleTemplateCache.EXPECT().Get(r.invalidInhertedRT.Name).Return(r.invalidInhertedRT, nil)
					roleTemplateCache.EXPECT().Get(invalidName).Return(nil, errExpected)
					clusterRoleCache := fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)

					return roleTemplateCache, clusterRoleCache
				},
				name: r.invalidInhertedRT.Name,
			},
			want:    nil,
			wantErr: true,
		},
	}
	for i := range tests {
		test := tests[i]
		r.Run(test.name, func() {
			r.T().Parallel()
			resolver := auth.NewRoleTemplateResolver(test.args.caches())

			got, err := resolver.RulesFromTemplateName(test.args.name)
			if test.wantErr {
				r.Error(err, "expected tests to have error.")
			} else {
				r.NoError(err, "unexpected err in test.")
			}
			if !test.want.Equal(got) {
				r.Fail("List of rules did not match", "wanted=%+v got=%+v", test.want, got)
			}
		})
	}
}

func (r *RoleTemplateResolverSuite) TestGetCache() {
	ctrl := gomock.NewController(r.T())
	roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
	clusterRoleCache := fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)
	resolver := auth.NewRoleTemplateResolver(roleTemplateCache, clusterRoleCache)
	r.Equal(resolver.RoleTemplateCache(), roleTemplateCache, "Resolver did not correctly return cache")
}

func (r *RoleTemplateResolverSuite) TestClusterScopedRulesFromTemplate() {
	ruleReadPods := rbacv1.PolicyRule{
		Verbs:     []string{"GET", "WATCH"},
		APIGroups: []string{"v1"},
		Resources: []string{"pods"},
	}
	ruleClusterSecrets := rbacv1.PolicyRule{
		Verbs:     []string{"GET"},
		APIGroups: []string{"v1"},
		Resources: []string{"secrets"},
	}
	ruleClusterNodes := rbacv1.PolicyRule{
		Verbs:     []string{"LIST"},
		APIGroups: []string{"v1"},
		Resources: []string{"nodes"},
	}

	childRT := &apisv3.RoleTemplate{
		ObjectMeta:         metav1.ObjectMeta{Name: "child-cluster-scoped"},
		Context:            "project",
		Rules:              []rbacv1.PolicyRule{ruleReadPods},
		ClusterScopedRules: []rbacv1.PolicyRule{ruleClusterNodes},
	}
	parentRT := &apisv3.RoleTemplate{
		ObjectMeta:         metav1.ObjectMeta{Name: "parent-cluster-scoped"},
		Context:            "project",
		Rules:              []rbacv1.PolicyRule{ruleReadPods},
		ClusterScopedRules: []rbacv1.PolicyRule{ruleClusterSecrets},
		RoleTemplateNames:  []string{childRT.Name},
	}
	noClusterScopedRT := &apisv3.RoleTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "no-cluster-scoped"},
		Context:    "project",
		Rules:      []rbacv1.PolicyRule{ruleReadPods},
	}
	invalidInheritRT := &apisv3.RoleTemplate{
		ObjectMeta:         metav1.ObjectMeta{Name: "invalid-inherit-cluster-scoped"},
		Context:            "project",
		ClusterScopedRules: []rbacv1.PolicyRule{ruleClusterSecrets},
		RoleTemplateNames:  []string{invalidName},
	}

	tests := []struct {
		name     string
		template *apisv3.RoleTemplate
		caches   func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache)
		want     Rules
		wantErr  bool
	}{
		{
			name:     "nil template returns no rules",
			template: nil,
			caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
				ctrl := gomock.NewController(r.T())
				return fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl),
					fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)
			},
			want: nil,
		},
		{
			name:     "template with no cluster-scoped rules returns no rules",
			template: noClusterScopedRT,
			caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
				ctrl := gomock.NewController(r.T())
				return fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl),
					fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)
			},
			want: nil,
		},
		{
			name:     "returns only cluster-scoped rules and excludes regular rules",
			template: childRT,
			caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
				ctrl := gomock.NewController(r.T())
				return fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl),
					fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)
			},
			want: Rules{ruleClusterNodes},
		},
		{
			name:     "gathers cluster-scoped rules from inherited templates",
			template: parentRT,
			caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
				ctrl := gomock.NewController(r.T())
				roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
				roleTemplateCache.EXPECT().Get(childRT.Name).Return(childRT, nil)
				return roleTemplateCache, fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)
			},
			want: Rules{ruleClusterSecrets, ruleClusterNodes},
		},
		{
			name:     "returns error when inherited template cannot be found",
			template: invalidInheritRT,
			caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
				ctrl := gomock.NewController(r.T())
				roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
				roleTemplateCache.EXPECT().Get(invalidName).Return(nil, errExpected)
				return roleTemplateCache, fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)
			},
			want:    nil,
			wantErr: true,
		},
	}

	for i := range tests {
		test := tests[i]
		r.Run(test.name, func() {
			r.T().Parallel()
			resolver := auth.NewRoleTemplateResolver(test.caches())
			got, err := resolver.ClusterScopedRulesFromTemplate(test.template)
			if test.wantErr {
				r.Error(err, "expected test to have error.")
			} else {
				r.NoError(err, "unexpected err in test.")
			}
			if !test.want.Equal(got) {
				r.Fail("List of rules did not match", "wanted=%+v got=%+v", test.want, got)
			}
		})
	}
}

// TestRulesFromTemplateExcludesClusterScopedRules ensures RulesFromTemplate never includes ClusterScopedRules, including
// those inherited by cluster templates: Rancher does not aggregate them into the role bound by a CRTB or GlobalRole.
func (r *RoleTemplateResolverSuite) TestRulesFromTemplateExcludesClusterScopedRules() {
	ruleReadPods := rbacv1.PolicyRule{
		Verbs:     []string{"GET", "WATCH"},
		APIGroups: []string{"v1"},
		Resources: []string{"pods"},
	}
	ruleWriteConfigMaps := rbacv1.PolicyRule{
		Verbs:     []string{"CREATE", "UPDATE"},
		APIGroups: []string{"v1"},
		Resources: []string{"configmaps"},
	}
	ruleClusterSecrets := rbacv1.PolicyRule{
		Verbs:     []string{"GET"},
		APIGroups: []string{"v1"},
		Resources: []string{"secrets"},
	}
	ruleClusterNodes := rbacv1.PolicyRule{
		Verbs:     []string{"LIST"},
		APIGroups: []string{"v1"},
		Resources: []string{"nodes"},
	}

	nestedProjectRT := &apisv3.RoleTemplate{
		ObjectMeta:         metav1.ObjectMeta{Name: "nested-project-cluster-scoped"},
		Context:            "project",
		ClusterScopedRules: []rbacv1.PolicyRule{ruleClusterNodes},
	}
	projectRT := &apisv3.RoleTemplate{
		ObjectMeta:         metav1.ObjectMeta{Name: "project-cluster-scoped"},
		Context:            "project",
		Rules:              []rbacv1.PolicyRule{ruleWriteConfigMaps},
		ClusterScopedRules: []rbacv1.PolicyRule{ruleClusterSecrets},
		RoleTemplateNames:  []string{nestedProjectRT.Name},
	}
	// Cluster RoleTemplates can't set clusterScopedRules directly, but can inherit them from project RoleTemplates.
	clusterRT := &apisv3.RoleTemplate{
		ObjectMeta:        metav1.ObjectMeta{Name: "cluster-inherits-cluster-scoped"},
		Context:           "cluster",
		Rules:             []rbacv1.PolicyRule{ruleReadPods},
		RoleTemplateNames: []string{projectRT.Name},
	}

	tests := []struct {
		name     string
		template *apisv3.RoleTemplate
		caches   func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache)
		want     Rules
	}{
		{
			name:     "project template excludes its own and inherited cluster-scoped rules",
			template: projectRT,
			caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
				ctrl := gomock.NewController(r.T())
				roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
				roleTemplateCache.EXPECT().Get(nestedProjectRT.Name).Return(nestedProjectRT, nil)
				return roleTemplateCache, fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)
			},
			want: Rules{ruleWriteConfigMaps},
		},
		{
			name:     "cluster template excludes cluster-scoped rules inherited from project templates",
			template: clusterRT,
			caches: func() (v3.RoleTemplateCache, wranglerv1.ClusterRoleCache) {
				ctrl := gomock.NewController(r.T())
				roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
				roleTemplateCache.EXPECT().Get(projectRT.Name).Return(projectRT, nil)
				roleTemplateCache.EXPECT().Get(nestedProjectRT.Name).Return(nestedProjectRT, nil)
				return roleTemplateCache, fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl)
			},
			want: Rules{ruleReadPods, ruleWriteConfigMaps},
		},
	}

	for i := range tests {
		test := tests[i]
		r.Run(test.name, func() {
			r.T().Parallel()
			resolver := auth.NewRoleTemplateResolver(test.caches())
			got, err := resolver.RulesFromTemplate(test.template)
			r.NoError(err, "unexpected err in test.")
			if !test.want.Equal(got) {
				r.Fail("List of rules did not match", "wanted=%+v got=%+v", test.want, got)
			}
		})
	}
}

func (r *RoleTemplateResolverSuite) TestClusterScopedRulesFromTemplateName() {
	ruleReadPods := rbacv1.PolicyRule{
		Verbs:     []string{"GET", "WATCH"},
		APIGroups: []string{"v1"},
		Resources: []string{"pods"},
	}
	ruleClusterSecrets := rbacv1.PolicyRule{
		Verbs:     []string{"GET"},
		APIGroups: []string{"v1"},
		Resources: []string{"secrets"},
	}
	ruleClusterNodes := rbacv1.PolicyRule{
		Verbs:     []string{"LIST"},
		APIGroups: []string{"v1"},
		Resources: []string{"nodes"},
	}
	ruleClusterNamespaces := rbacv1.PolicyRule{
		Verbs:     []string{"GET"},
		APIGroups: []string{"v1"},
		Resources: []string{"namespaces"},
	}

	nestedProjectRT := &apisv3.RoleTemplate{
		ObjectMeta:         metav1.ObjectMeta{Name: "nested-project-cluster-scoped"},
		Context:            "project",
		ClusterScopedRules: []rbacv1.PolicyRule{ruleClusterNodes},
	}
	// project RoleTemplate reached only through a cluster RoleTemplate, so its cluster-scoped rules are not counted.
	// It is never fetched: the mock cache has no expectation for it, so traversing past clusterRT fails the test.
	behindClusterRT := &apisv3.RoleTemplate{
		ObjectMeta:         metav1.ObjectMeta{Name: "behind-cluster-cluster-scoped"},
		Context:            "project",
		ClusterScopedRules: []rbacv1.PolicyRule{ruleClusterNamespaces},
	}
	clusterRT := &apisv3.RoleTemplate{
		ObjectMeta:        metav1.ObjectMeta{Name: "cluster-inherits-cluster-scoped"},
		Context:           "cluster",
		Rules:             []rbacv1.PolicyRule{ruleReadPods},
		RoleTemplateNames: []string{behindClusterRT.Name},
	}
	projectRT := &apisv3.RoleTemplate{
		ObjectMeta:         metav1.ObjectMeta{Name: "project-cluster-scoped"},
		Context:            "project",
		Rules:              []rbacv1.PolicyRule{ruleReadPods},
		ClusterScopedRules: []rbacv1.PolicyRule{ruleClusterSecrets},
		RoleTemplateNames:  []string{nestedProjectRT.Name, clusterRT.Name},
	}

	tests := []struct {
		name         string
		templateName string
		setup        func(*fake.MockNonNamespacedCacheInterface[*apisv3.RoleTemplate])
		want         Rules
		wantErr      bool
	}{
		{
			name:         "includes cluster-scoped rules from the template and inherited project templates only",
			templateName: projectRT.Name,
			setup: func(cache *fake.MockNonNamespacedCacheInterface[*apisv3.RoleTemplate]) {
				cache.EXPECT().Get(projectRT.Name).Return(projectRT, nil)
				cache.EXPECT().Get(nestedProjectRT.Name).Return(nestedProjectRT, nil)
				cache.EXPECT().Get(clusterRT.Name).Return(clusterRT, nil)
			},
			want: Rules{ruleClusterSecrets, ruleClusterNodes},
		},
		{
			name:         "cluster template grants no cluster-scoped rules",
			templateName: clusterRT.Name,
			setup: func(cache *fake.MockNonNamespacedCacheInterface[*apisv3.RoleTemplate]) {
				cache.EXPECT().Get(clusterRT.Name).Return(clusterRT, nil)
			},
			want: nil,
		},
		{
			name:         "returns error when the template cannot be found",
			templateName: invalidName,
			setup: func(cache *fake.MockNonNamespacedCacheInterface[*apisv3.RoleTemplate]) {
				cache.EXPECT().Get(invalidName).Return(nil, errExpected)
			},
			want:    nil,
			wantErr: true,
		},
	}

	for i := range tests {
		test := tests[i]
		r.Run(test.name, func() {
			r.T().Parallel()
			ctrl := gomock.NewController(r.T())
			roleTemplateCache := fake.NewMockNonNamespacedCacheInterface[*apisv3.RoleTemplate](ctrl)
			test.setup(roleTemplateCache)
			resolver := auth.NewRoleTemplateResolver(roleTemplateCache, fake.NewMockNonNamespacedCacheInterface[*rbacv1.ClusterRole](ctrl))
			got, err := resolver.ClusterScopedRulesFromTemplateName(test.templateName)
			if test.wantErr {
				r.Error(err, "expected test to have error.")
			} else {
				r.NoError(err, "unexpected err in test.")
			}
			if !test.want.Equal(got) {
				r.Fail("List of rules did not match", "wanted=%+v got=%+v", test.want, got)
			}
		})
	}
}
