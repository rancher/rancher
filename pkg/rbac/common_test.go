package rbac

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/rancher/norman/types"
	mgmt "github.com/rancher/rancher/pkg/apis/management.cattle.io"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func Test_BuildSubjectFromRTB(t *testing.T) {
	type testCase struct {
		from  metav1.Object
		to    rbacv1.Subject
		iserr bool
	}

	userSubject := rbacv1.Subject{
		Kind:     "User",
		Name:     "tmp-user",
		APIGroup: "rbac.authorization.k8s.io",
	}

	groupSubject := rbacv1.Subject{
		Kind:     "Group",
		Name:     "tmp-group",
		APIGroup: "rbac.authorization.k8s.io",
	}

	saSubject := rbacv1.Subject{
		Kind:      "ServiceAccount",
		Name:      "tmp-sa",
		Namespace: "tmp-namespace",
		APIGroup:  "",
	}

	testCases := []testCase{
		{
			from:  nil,
			iserr: true,
		},
		{
			from: &v3.ProjectRoleTemplateBinding{
				UserName: userSubject.Name,
			},
			to: userSubject,
		},
		{
			from: &v3.ProjectRoleTemplateBinding{
				GroupName: groupSubject.Name,
			},
			to: groupSubject,
		},
		{
			from: &v3.ProjectRoleTemplateBinding{
				ServiceAccount: fmt.Sprintf("%s:%s", saSubject.Namespace, saSubject.Name),
			},
			to: saSubject,
		},
		{
			from: &v3.ClusterRoleTemplateBinding{
				UserName: userSubject.Name,
			},
			to: userSubject,
		},
		{
			from: &v3.ClusterRoleTemplateBinding{
				GroupName: groupSubject.Name,
			},
			to: groupSubject,
		},
		{
			from: &v3.ProjectRoleTemplateBinding{
				ServiceAccount: "wrong-format",
			},
			iserr: true,
		},
	}

	for _, tcase := range testCases {
		output, err := BuildSubjectFromRTB(tcase.from)
		if tcase.iserr && err == nil {
			t.Errorf("roletemplatebinding %v should return error", tcase.from)
		} else if !tcase.iserr && !reflect.DeepEqual(tcase.to, output) {
			t.Errorf("the subject %v from roletemplatebinding %v is mismatched, expect %v", output, tcase.from, tcase.to)
		}
	}
}

func TestGetGRBSubject(t *testing.T) {
	tests := []struct {
		name string
		grb  *v3.GlobalRoleBinding
		want rbacv1.Subject
	}{
		{
			name: "get based on username",
			grb: &v3.GlobalRoleBinding{
				UserName: "test-user",
			},
			want: rbacv1.Subject{
				Kind:     "User",
				Name:     "test-user",
				APIGroup: "rbac.authorization.k8s.io",
			},
		},
		{
			name: "get based on group principal name",
			grb: &v3.GlobalRoleBinding{
				GroupPrincipalName: "test-group",
			},
			want: rbacv1.Subject{
				Kind:     "Group",
				Name:     "test-group",
				APIGroup: "rbac.authorization.k8s.io",
			},
		},
		{
			name: "get prioritizes username over group principal name",
			grb: &v3.GlobalRoleBinding{
				UserName:           "test-user",
				GroupPrincipalName: "test-group",
			},
			want: rbacv1.Subject{
				Kind:     "User",
				Name:     "test-user",
				APIGroup: "rbac.authorization.k8s.io",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := GetGRBSubject(tt.grb); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("GetGRBSubject() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_TypeFromContext(t *testing.T) {
	type testCase struct {
		apiContext   *types.APIContext
		resource     *types.RawResource
		expectedType string
	}

	testCases := []testCase{
		{
			apiContext: &types.APIContext{
				Type: "catalog",
			},
			resource:     nil,
			expectedType: "catalog",
		},
		{
			apiContext: &types.APIContext{
				Type: "subscribe",
			},
			resource: &types.RawResource{
				Type: "catalog",
			},
			expectedType: "catalog",
		},
	}

	for _, tcase := range testCases {
		outputType := TypeFromContext(tcase.apiContext, tcase.resource)
		if tcase.expectedType != outputType {
			t.Errorf("resource type %s is mismatched, expect %s", outputType, tcase.expectedType)
		}
	}
}

func Test_RuleGivesResourceAccess(t *testing.T) {
	type testCase struct {
		rule         rbacv1.PolicyRule
		resourceName string
		expected     bool
	}
	createTestCase := func(apiGroup string, ruleResource string, requestResource string, outcome bool) testCase {
		return testCase{
			rule: rbacv1.PolicyRule{
				APIGroups: []string{
					apiGroup,
				},
				Verbs: []string{
					"*",
				},
				Resources: []string{
					ruleResource,
				},
			},
			resourceName: requestResource,
			expected:     outcome,
		}
	}

	createMultiGroupResourceTestCase := func(apiGroups []string, resources []string, requestResource string, outcome bool) testCase {
		return testCase{
			rule: rbacv1.PolicyRule{
				APIGroups: apiGroups,
				Verbs: []string{
					"*",
				},
				Resources: resources,
			},
			resourceName: requestResource,
			expected:     outcome,
		}
	}

	testCases := []testCase{
		createTestCase("*", "test", "test", true),
		createTestCase("*", "test", "nottest", false),
		createTestCase("*", "*", "test", true),
		createTestCase(mgmt.GroupName, "test", "test", true),
		createTestCase(mgmt.GroupName, "test", "nottest", false),
		createTestCase(mgmt.GroupName, "*", "test", true),
		createTestCase("fake.company.io", "test", "test", false),
		createTestCase("fake.company.io", "test", "nottest", false),
		createTestCase("fake.company.io", "*", "nottest", false),
		createMultiGroupResourceTestCase([]string{"fake.company.io", mgmt.GroupName}, []string{"test"}, "test", true),
		createMultiGroupResourceTestCase([]string{"fake.company.io", mgmt.GroupName}, []string{"test"}, "nottest", false),
		createMultiGroupResourceTestCase([]string{"fake.company.io", mgmt.GroupName}, []string{"*"}, "test", true),
		createMultiGroupResourceTestCase([]string{"fake.company.io", mgmt.GroupName}, []string{"nottest", "test"}, "test", true),
		createMultiGroupResourceTestCase([]string{"fake.company.io", "*"}, []string{"nottest", "test"}, "test", true),
		createMultiGroupResourceTestCase([]string{"fake.company.io", "*"}, []string{"nottest", "test"}, "supertest", false),
		createMultiGroupResourceTestCase([]string{"fake.company.io", "faker.company.io"}, []string{"nottest", "test"}, "test", false),
	}

	for _, tcase := range testCases {
		givesAccess := RuleGivesResourceAccess(tcase.rule, tcase.resourceName)
		if tcase.expected != givesAccess {
			t.Errorf("got %t, expected %t, for rule %v resource %v", givesAccess, tcase.expected, tcase.rule, tcase.resourceName)
		}
	}
}

func TestGetRTBLabel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		metadata metav1.ObjectMeta
		output   string
	}{
		{
			name: "empty strings for name and namespace",
			metadata: metav1.ObjectMeta{
				Name:      "",
				Namespace: "",
			},
			output: "_",
		},
		{
			name: "short name and namespace",
			metadata: metav1.ObjectMeta{
				Name:      "foo",
				Namespace: "default",
			},
			output: "default_foo",
		},
		{
			name: "longer name with whole string being shorter than 63 characters",
			metadata: metav1.ObjectMeta{
				Name:      strings.Repeat("rottweiler", 5),
				Namespace: "default",
			},
			output: "default_rottweilerrottweilerrottweilerrottweilerrottweiler",
		},
		{
			name: "longer name with whole string being longer than 63 characters",
			metadata: metav1.ObjectMeta{
				Name:      strings.Repeat("rottweiler", 10),
				Namespace: "default",
			},
			output: "default_rottweilerrottweilerrottweilerrottweilerrottweile-c4636",
		},
		{
			name: "longer namespace with whole string being shorter than 63 characters",
			metadata: metav1.ObjectMeta{
				Name:      "rottweiler",
				Namespace: strings.Repeat("default", 5),
			},
			output: "defaultdefaultdefaultdefaultdefault_rottweiler",
		},
		{
			name: "longer namespace with whole string being longer than 63 characters",
			metadata: metav1.ObjectMeta{
				Name:      "rottweiler",
				Namespace: strings.Repeat("default", 8),
			},
			output: "defaultdefaultdefaultdefaultdefaultdefaultdefaultdefault-829c4a",
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := GetRTBLabel(test.metadata); got != test.output {
				t.Errorf("expected %s, but got %s", test.output, got)
			}
		})
	}
}

func TestIsAdminGlobalRole(t *testing.T) {
	tests := map[string]struct {
		obj        *v3.GlobalRole
		wantResult bool
	}{
		"is builtin admin role": {
			obj: &v3.GlobalRole{
				ObjectMeta: metav1.ObjectMeta{
					Name: GlobalAdmin,
				},
				Builtin: true,
			},
			wantResult: true,
		},
		"is admin role": {
			obj: &v3.GlobalRole{
				ObjectMeta: metav1.ObjectMeta{
					Name: "gr",
				},
				Rules: []rbacv1.PolicyRule{
					{
						Verbs:     []string{"*"},
						APIGroups: []string{"*"},
						Resources: []string{"*"},
					},
					{
						Verbs:           []string{"*"},
						NonResourceURLs: []string{"*"},
					},
				},
			},
			wantResult: true,
		},
		"is not admin role": {
			obj: &v3.GlobalRole{
				ObjectMeta: metav1.ObjectMeta{
					Name: "gr",
				},
				Rules: []rbacv1.PolicyRule{
					{
						Verbs:     []string{"get"},
						APIGroups: []string{""},
						Resources: []string{"pods"},
					},
				},
			},
			wantResult: false,
		},
		"is not admin role- has admin for NonResourceURLs, but not for Resources": {
			obj: &v3.GlobalRole{
				ObjectMeta: metav1.ObjectMeta{
					Name: "gr",
				},
				Rules: []rbacv1.PolicyRule{
					{
						Verbs:           []string{"*"},
						NonResourceURLs: []string{"*"},
					},
				},
			},
			wantResult: false,
		},
		"is not admin role- has admin for Resources, but not for NonResourceURLs": {
			obj: &v3.GlobalRole{
				ObjectMeta: metav1.ObjectMeta{
					Name: "gr",
				},
				Rules: []rbacv1.PolicyRule{
					{
						Verbs:     []string{"*"},
						APIGroups: []string{"*"},
						Resources: []string{"*"},
					},
				},
			},
		},
		"error getting GlobalRole": {
			wantResult: false,
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, test.wantResult, IsAdminGlobalRole(test.obj))
		})
	}
}

func TestAreClusterRolesSame(t *testing.T) {
	type args struct {
		current  *rbacv1.ClusterRole
		modified *rbacv1.ClusterRole
	}
	tests := []struct {
		name        string
		args        args
		wantSame    bool
		wantUpdated *rbacv1.ClusterRole
	}{
		{
			name: "clusterrole is up to date",
			args: args{
				current: &rbacv1.ClusterRole{
					Rules: []rbacv1.PolicyRule{
						{
							Verbs:         []string{"get"},
							APIGroups:     []string{""},
							Resources:     []string{"configmaps"},
							ResourceNames: []string{"my-cm"},
						},
					},
				},
				modified: &rbacv1.ClusterRole{
					Rules: []rbacv1.PolicyRule{
						{
							Verbs:         []string{"get"},
							APIGroups:     []string{""},
							Resources:     []string{"configmaps"},
							ResourceNames: []string{"my-cm"},
						},
					},
				},
			},
			wantSame: true,
		},
		{
			name: "aggregated clusterrole is up to date",
			args: args{
				current: &rbacv1.ClusterRole{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							"otherannotation": "foobar",
						},
						Labels: map[string]string{
							"otherlabel":          "foobar",
							AggregationLabel:      "AggregationLabel",
							ClusterRoleOwnerLabel: "owner",
						},
					},
					AggregationRule: &rbacv1.AggregationRule{
						ClusterRoleSelectors: []metav1.LabelSelector{
							{MatchLabels: map[string]string{"myselector": "true"}},
						},
					},
				},
				modified: &rbacv1.ClusterRole{
					ObjectMeta: metav1.ObjectMeta{
						Labels: map[string]string{
							AggregationLabel:      "AggregationLabel",
							ClusterRoleOwnerLabel: "owner",
						},
					},
					AggregationRule: &rbacv1.AggregationRule{
						ClusterRoleSelectors: []metav1.LabelSelector{
							{MatchLabels: map[string]string{"myselector": "true"}},
						},
					},
				},
			},
			wantSame: true,
		},
		{
			name: "clusterrole needs update",
			args: args{
				current: &rbacv1.ClusterRole{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							"otherannotation": "foobar",
						},
					},
					// misses Rules
				},
				modified: &rbacv1.ClusterRole{
					Rules: []rbacv1.PolicyRule{
						{
							Verbs:         []string{"get"},
							APIGroups:     []string{""},
							Resources:     []string{"configmaps"},
							ResourceNames: []string{"my-cm"},
						},
					},
				},
			},
			wantSame: false,
			wantUpdated: &rbacv1.ClusterRole{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						"otherannotation": "foobar",
					},
				},
				Rules: []rbacv1.PolicyRule{
					{
						Verbs:         []string{"get"},
						APIGroups:     []string{""},
						Resources:     []string{"configmaps"},
						ResourceNames: []string{"my-cm"},
					},
				},
			},
		},
		{
			name: "aggregated clusterrole needs update",
			args: args{
				current: &rbacv1.ClusterRole{
					ObjectMeta: metav1.ObjectMeta{
						// Missing aggregation annotations and labels
						Annotations: map[string]string{
							"otherannotation": "foobar",
						},
					},
					// Rules should be replaced by AggregationRules
					Rules: []rbacv1.PolicyRule{
						{
							Verbs:         []string{"get"},
							APIGroups:     []string{""},
							Resources:     []string{"configmaps"},
							ResourceNames: []string{"my-cm"},
						},
					},
				},
				modified: &rbacv1.ClusterRole{
					ObjectMeta: metav1.ObjectMeta{
						Labels: map[string]string{
							AggregationLabel:      "AggregationLabel",
							ClusterRoleOwnerLabel: "owner",
						},
					},
					AggregationRule: &rbacv1.AggregationRule{
						ClusterRoleSelectors: []metav1.LabelSelector{
							{MatchLabels: map[string]string{"myselector": "true"}},
						},
					},
				},
			},
			wantSame: false,
			wantUpdated: &rbacv1.ClusterRole{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						"otherannotation": "foobar",
					},
					Labels: map[string]string{
						AggregationLabel:      "AggregationLabel",
						ClusterRoleOwnerLabel: "owner",
					},
				},
				AggregationRule: &rbacv1.AggregationRule{
					ClusterRoleSelectors: []metav1.LabelSelector{
						{MatchLabels: map[string]string{"myselector": "true"}},
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := AreClusterRolesSame(tt.args.current, tt.args.modified)
			if got != tt.wantSame {
				t.Errorf("AreClusterRolesSame() got = %v, wantSame %v", got, tt.wantSame)
			}
		})
	}
}

func TestBuildAggregatingClusterRole(t *testing.T) {
	nameTransformer := func(s string) string { return s + "-transform" }
	tests := []struct {
		name string
		rt   *v3.RoleTemplate
		want *rbacv1.ClusterRole
	}{
		{
			name: "no inheritance",
			rt: &v3.RoleTemplate{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-rt",
				},
			},
			want: &rbacv1.ClusterRole{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-rt-transform-aggregator",
					Labels: map[string]string{
						"management.cattle.io/aggregates":           "test-rt-transform-aggregator",
						"authz.cluster.cattle.io/clusterrole-owner": "test-rt",
					},
				},
				AggregationRule: &rbacv1.AggregationRule{
					ClusterRoleSelectors: []metav1.LabelSelector{
						{
							MatchLabels: map[string]string{"management.cattle.io/aggregates": "test-rt-transform"},
						},
					},
				},
			},
		},
		{
			name: "with inheritance",
			rt: &v3.RoleTemplate{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-rt",
				},
				RoleTemplateNames: []string{"rt1", "rt2"},
			},
			want: &rbacv1.ClusterRole{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-rt-transform-aggregator",
					Labels: map[string]string{
						"management.cattle.io/aggregates":           "test-rt-transform-aggregator",
						"authz.cluster.cattle.io/clusterrole-owner": "test-rt",
					},
				},
				AggregationRule: &rbacv1.AggregationRule{
					ClusterRoleSelectors: []metav1.LabelSelector{
						{MatchLabels: map[string]string{"management.cattle.io/aggregates": "test-rt-transform"}},
						{MatchLabels: map[string]string{"management.cattle.io/aggregates": "rt1-transform-aggregator"}},
						{MatchLabels: map[string]string{"management.cattle.io/aggregates": "rt2-transform-aggregator"}},
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := BuildAggregatingClusterRole(tt.rt, nameTransformer)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCreateOrUpdateClusterRole(t *testing.T) {
	t.Parallel()

	const installUUID = "own-install-uuid"

	desired := func() *rbacv1.ClusterRole {
		return &rbacv1.ClusterRole{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "test-rt",
				Labels: map[string]string{ClusterRoleOwnerLabel: "test-rt"},
			},
			Rules: []rbacv1.PolicyRule{{Verbs: []string{"get"}, Resources: []string{"pods"}, APIGroups: []string{""}}},
		}
	}
	existing := func(labels map[string]string) *rbacv1.ClusterRole {
		cr := desired()
		cr.Rules = []rbacv1.PolicyRule{{Verbs: []string{"list"}, Resources: []string{"pods"}, APIGroups: []string{""}}}
		cr.Labels = labels
		return cr
	}

	t.Run("only adds the aggregation label to a ClusterRole owned by a different install with the same rules", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		client := fake.NewMockNonNamespacedControllerInterface[*rbacv1.ClusterRole, *rbacv1.ClusterRoleList](ctrl)
		foreign := existing(map[string]string{
			ClusterRoleOwnerLabel:            "other-rt",
			ClusterRoleOwnerInstallUUIDLabel: "foreign-install-uuid",
		})
		foreign.Rules = desired().Rules
		client.EXPECT().Get("test-rt", metav1.GetOptions{}).Return(foreign.DeepCopy(), nil)
		want := foreign.DeepCopy()
		want.Labels[AggregationLabel] = "test-rt"
		client.EXPECT().Update(want).Return(want, nil)

		d := desired()
		d.Labels[AggregationLabel] = "test-rt"
		assert.NoError(t, CreateOrUpdateClusterRole(d, client, installUUID))
	})

	t.Run("does not aggregate a ClusterRole owned by a different install with different rules", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		client := fake.NewMockNonNamespacedControllerInterface[*rbacv1.ClusterRole, *rbacv1.ClusterRoleList](ctrl)
		client.EXPECT().Get("test-rt", metav1.GetOptions{}).Return(existing(map[string]string{
			ClusterRoleOwnerLabel:            "test-rt",
			ClusterRoleOwnerInstallUUIDLabel: "foreign-install-uuid",
		}), nil)

		d := desired()
		d.Labels[AggregationLabel] = "test-rt"
		assert.NoError(t, CreateOrUpdateClusterRole(d, client, installUUID))
	})

	t.Run("removes the aggregation label from a ClusterRole owned by a different install whose rules no longer match", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		client := fake.NewMockNonNamespacedControllerInterface[*rbacv1.ClusterRole, *rbacv1.ClusterRoleList](ctrl)
		foreign := existing(map[string]string{
			ClusterRoleOwnerLabel:            "test-rt",
			AggregationLabel:                 "test-rt",
			ClusterRoleOwnerInstallUUIDLabel: "foreign-install-uuid",
		})
		client.EXPECT().Get("test-rt", metav1.GetOptions{}).Return(foreign.DeepCopy(), nil)
		want := foreign.DeepCopy()
		delete(want.Labels, AggregationLabel)
		client.EXPECT().Update(want).Return(want, nil)

		d := desired()
		d.Labels[AggregationLabel] = "test-rt"
		assert.NoError(t, CreateOrUpdateClusterRole(d, client, installUUID))
	})

	t.Run("does not update a ClusterRole owned by a different install that already aggregates", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		client := fake.NewMockNonNamespacedControllerInterface[*rbacv1.ClusterRole, *rbacv1.ClusterRoleList](ctrl)
		foreign := existing(map[string]string{
			ClusterRoleOwnerLabel:            "test-rt",
			AggregationLabel:                 "test-rt",
			ClusterRoleOwnerInstallUUIDLabel: "foreign-install-uuid",
		})
		foreign.Rules = desired().Rules
		client.EXPECT().Get("test-rt", metav1.GetOptions{}).Return(foreign, nil)

		d := desired()
		d.Labels[AggregationLabel] = "test-rt"
		assert.NoError(t, CreateOrUpdateClusterRole(d, client, installUUID))
	})

	t.Run("does not update a ClusterRole owned by a different install when no aggregation label is desired", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		client := fake.NewMockNonNamespacedControllerInterface[*rbacv1.ClusterRole, *rbacv1.ClusterRoleList](ctrl)
		client.EXPECT().Get("test-rt", metav1.GetOptions{}).Return(existing(map[string]string{
			ClusterRoleOwnerLabel:            "test-rt",
			ClusterRoleOwnerInstallUUIDLabel: "foreign-install-uuid",
		}), nil)

		assert.NoError(t, CreateOrUpdateClusterRole(desired(), client, installUUID))
	})

	t.Run("keeps the UUID when the desired ClusterRole has no labels", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		client := fake.NewMockNonNamespacedControllerInterface[*rbacv1.ClusterRole, *rbacv1.ClusterRoleList](ctrl)
		client.EXPECT().Get("test-rt", metav1.GetOptions{}).Return(existing(map[string]string{
			ClusterRoleOwnerInstallUUIDLabel: installUUID,
		}), nil)
		d := desired()
		d.Labels = nil
		want := desired()
		want.Labels = map[string]string{ClusterRoleOwnerInstallUUIDLabel: installUUID}
		client.EXPECT().Update(want).Return(want, nil)

		assert.NoError(t, CreateOrUpdateClusterRole(d, client, installUUID))
	})

	t.Run("wraps a Get error", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		client := fake.NewMockNonNamespacedControllerInterface[*rbacv1.ClusterRole, *rbacv1.ClusterRoleList](ctrl)
		getErr := errors.New("get failed")
		client.EXPECT().Get("test-rt", metav1.GetOptions{}).Return(nil, getErr)

		assert.ErrorIs(t, CreateOrUpdateClusterRole(desired(), client, installUUID), getErr)
	})

	t.Run("wraps a Create error", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		client := fake.NewMockNonNamespacedControllerInterface[*rbacv1.ClusterRole, *rbacv1.ClusterRoleList](ctrl)
		createErr := errors.New("create failed")
		client.EXPECT().Get("test-rt", metav1.GetOptions{}).Return(nil, apierrors.NewNotFound(schema.GroupResource{Group: "rbac.authorization.k8s.io", Resource: "clusterroles"}, "test-rt"))
		client.EXPECT().Create(desired()).Return(nil, createErr)

		assert.ErrorIs(t, CreateOrUpdateClusterRole(desired(), client, installUUID), createErr)
	})

	t.Run("wraps an Update error", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		client := fake.NewMockNonNamespacedControllerInterface[*rbacv1.ClusterRole, *rbacv1.ClusterRoleList](ctrl)
		updateErr := errors.New("update failed")
		client.EXPECT().Get("test-rt", metav1.GetOptions{}).Return(existing(map[string]string{ClusterRoleOwnerLabel: "test-rt"}), nil)
		client.EXPECT().Update(desired()).Return(nil, updateErr)

		assert.ErrorIs(t, CreateOrUpdateClusterRole(desired(), client, installUUID), updateErr)
	})

	t.Run("keeps the UUID when updating a ClusterRole owned by this install", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		client := fake.NewMockNonNamespacedControllerInterface[*rbacv1.ClusterRole, *rbacv1.ClusterRoleList](ctrl)
		client.EXPECT().Get("test-rt", metav1.GetOptions{}).Return(existing(map[string]string{
			ClusterRoleOwnerLabel:            "test-rt",
			ClusterRoleOwnerInstallUUIDLabel: installUUID,
		}), nil)
		want := desired()
		want.Labels[ClusterRoleOwnerInstallUUIDLabel] = installUUID
		client.EXPECT().Update(want).Return(want, nil)

		assert.NoError(t, CreateOrUpdateClusterRole(desired(), client, installUUID))
	})

	t.Run("does not stamp a UUID on a ClusterRole without one", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		client := fake.NewMockNonNamespacedControllerInterface[*rbacv1.ClusterRole, *rbacv1.ClusterRoleList](ctrl)
		client.EXPECT().Get("test-rt", metav1.GetOptions{}).Return(existing(map[string]string{ClusterRoleOwnerLabel: "test-rt"}), nil)
		client.EXPECT().Update(desired()).Return(desired(), nil)

		assert.NoError(t, CreateOrUpdateClusterRole(desired(), client, installUUID))
	})

	t.Run("does not update an identical ClusterRole", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		client := fake.NewMockNonNamespacedControllerInterface[*rbacv1.ClusterRole, *rbacv1.ClusterRoleList](ctrl)
		same := desired()
		same.Labels[ClusterRoleOwnerInstallUUIDLabel] = installUUID
		client.EXPECT().Get("test-rt", metav1.GetOptions{}).Return(same, nil)

		assert.NoError(t, CreateOrUpdateClusterRole(desired(), client, installUUID))
	})

	t.Run("creates a missing ClusterRole", func(t *testing.T) {
		t.Parallel()
		ctrl := gomock.NewController(t)
		client := fake.NewMockNonNamespacedControllerInterface[*rbacv1.ClusterRole, *rbacv1.ClusterRoleList](ctrl)
		client.EXPECT().Get("test-rt", metav1.GetOptions{}).Return(nil, apierrors.NewNotFound(schema.GroupResource{Group: "rbac.authorization.k8s.io", Resource: "clusterroles"}, "test-rt"))
		client.EXPECT().Create(desired()).Return(desired(), nil)

		assert.NoError(t, CreateOrUpdateClusterRole(desired(), client, installUUID))
	})
}
