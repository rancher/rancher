package users

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/webhook/admission"
	controllerv3 "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/webhook/resources/common"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	authorizationFake "k8s.io/client-go/kubernetes/typed/authorization/v1/fake"
	k8testing "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
)

const (
	managerUserName   = "manage-user"
	defaultUserName   = "test-user"
	sarErrorUser      = "sar-error-user"
	requesterUserName = "requester-user"
)

var (
	defaultUser = v3.User{
		ObjectMeta: metav1.ObjectMeta{
			Name: defaultUserName,
		},
		Username: defaultUserName,
	}
	getPods = []rbacv1.PolicyRule{
		{
			APIGroups: []string{""},
			Resources: []string{"pods"},
			Verbs:     []string{"get"},
		},
	}
	starPods = []rbacv1.PolicyRule{
		{
			APIGroups: []string{""},
			Resources: []string{"pods"},
			Verbs:     []string{"*"},
		},
	}
)

func Test_CheckUsernameUniqueness(t *testing.T) {
	ctrl := gomock.NewController(t)

	tests := map[string]struct {
		userCache      func() controllerv3.UserCache
		expectResponse *admissionv1.AdmissionResponse
		expectErr      bool
		userName       string
	}{
		"empty user name, ok": {
			userCache:      func() controllerv3.UserCache { return nil },
			expectResponse: nil,
			expectErr:      false,
		},
		"user list error passes": {
			userCache: func() controllerv3.UserCache {
				uc := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
				uc.EXPECT().List(gomock.Any()).Return(nil, fmt.Errorf("some error"))
				return uc
			},
			expectResponse: nil,
			expectErr:      true,
			userName:       "this-user",
		},
		"empty user list, ok": {
			userCache: func() controllerv3.UserCache {
				uc := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
				uc.EXPECT().List(gomock.Any()).Return([]*v3.User{}, nil)
				return uc
			},
			expectResponse: nil,
			expectErr:      false,
			userName:       "this-user",
		},
		"non-empty user list, no match, ok": {
			userCache: func() controllerv3.UserCache {
				uc := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
				uc.EXPECT().List(gomock.Any()).Return([]*v3.User{
					{Username: "other-user"},
				}, nil)
				return uc
			},
			expectResponse: nil,
			expectErr:      false,
			userName:       "this-user",
		},
		"non-empty user list, match, reject": {
			userCache: func() controllerv3.UserCache {
				uc := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
				uc.EXPECT().List(gomock.Any()).Return([]*v3.User{
					{Username: "this-user"},
				}, nil)
				return uc
			},
			expectResponse: admission.ResponseBadRequest("username already exists"),
			expectErr:      false,
			userName:       "this-user",
		},
	}

	for name, spec := range tests {
		t.Run(name, func(t *testing.T) {
			a := &admitter{
				userCache: spec.userCache(),
			}
			response, err := a.checkUsernameUniqueness(spec.userName)
			if spec.expectErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, spec.expectResponse, response)
			}
		})
	}
}

func Test_CheckLocalUser(t *testing.T) {
	ctrl := gomock.NewController(t)
	feature := common.HideLocalAuthProvider

	policyOn := func() controllerv3.FeatureCache {
		fc := fake.NewMockNonNamespacedCacheInterface[*v3.Feature](ctrl)
		fc.EXPECT().Get(feature).Return(&v3.Feature{
			Spec:   v3.FeatureSpec{Value: ptr.To(true)},
			Status: v3.FeatureStatus{Default: false},
		}, nil)
		return fc
	}

	eapActive := func() controllerv3.AuthConfigCache {
		ac := fake.NewMockNonNamespacedCacheInterface[*v3.AuthConfig](ctrl)
		ac.EXPECT().List(labels.Everything()).Return([]*v3.AuthConfig{
			{ObjectMeta: metav1.ObjectMeta{Name: "oidc"}, Enabled: true},
		}, nil)
		return ac
	}

	rejectResponse := admission.ResponseBadRequest("can't dummy ops user '' for disabled local provider")

	tests := map[string]struct {
		featureCache    func() controllerv3.FeatureCache
		authConfigCache func() controllerv3.AuthConfigCache
		user            *v3.User
		expectResponse  *admissionv1.AdmissionResponse
		expectErr       bool
	}{
		"policy query error, passed up": {
			featureCache: func() controllerv3.FeatureCache {
				fc := fake.NewMockNonNamespacedCacheInterface[*v3.Feature](ctrl)
				fc.EXPECT().Get(feature).Return(nil, fmt.Errorf("some error"))
				return fc
			},
			authConfigCache: func() controllerv3.AuthConfigCache { return nil },
			expectResponse:  nil,
			expectErr:       true,
		},
		"local auth provider visible, no checks, ok": {
			featureCache: func() controllerv3.FeatureCache {
				fc := fake.NewMockNonNamespacedCacheInterface[*v3.Feature](ctrl)
				fc.EXPECT().Get(feature).Return(&v3.Feature{
					Spec:   v3.FeatureSpec{Value: ptr.To(false)},
					Status: v3.FeatureStatus{Default: false},
				}, nil)
				return fc
			},
			authConfigCache: func() controllerv3.AuthConfigCache { return nil },
			expectResponse:  nil,
			expectErr:       false,
		},
		"local auth provider hidden, user without principals, is local, rejected": {
			featureCache:    policyOn,
			authConfigCache: eapActive,
			expectResponse:  rejectResponse,
			expectErr:       false,
			user:            &v3.User{},
		},
		"local auth provider hidden, user with single principal id `local://*`, is local, rejected": {
			featureCache:    policyOn,
			authConfigCache: eapActive,
			expectResponse:  rejectResponse,
			expectErr:       false,
			user:            &v3.User{PrincipalIDs: []string{"local://..."}},
		},
		"local auth provider hidden, user with multiple principal ids, not local, accepted": {
			featureCache:    policyOn,
			authConfigCache: eapActive,
			expectResponse:  nil,
			expectErr:       false,
			user:            &v3.User{PrincipalIDs: []string{"local://...", "oidc://..."}},
		},
		"local auth provider hidden, user with single principal id not matching `local://*`, not local, accepted": {
			featureCache:    policyOn,
			authConfigCache: eapActive,
			expectResponse:  nil,
			expectErr:       false,
			user:            &v3.User{PrincipalIDs: []string{"oidc://..."}},
		},
	}

	for name, spec := range tests {
		t.Run(name, func(t *testing.T) {
			a := &admitter{
				featureCache:    spec.featureCache(),
				authConfigCache: spec.authConfigCache(),
			}
			response, err := a.checkLocalUser("dummy ops", spec.user)
			if spec.expectErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, spec.expectResponse, response)
			}
		})
	}
}

func Test_HiddenLocalAuthProvider(t *testing.T) {
	ctrl := gomock.NewController(t)
	feature := common.HideLocalAuthProvider

	policyOff := func() controllerv3.FeatureCache {
		fc := fake.NewMockNonNamespacedCacheInterface[*v3.Feature](ctrl)
		fc.EXPECT().Get(feature).Return(&v3.Feature{
			Spec:   v3.FeatureSpec{Value: ptr.To(false)},
			Status: v3.FeatureStatus{Default: false},
		}, nil)
		return fc
	}

	policyOn := func() controllerv3.FeatureCache {
		fc := fake.NewMockNonNamespacedCacheInterface[*v3.Feature](ctrl)
		fc.EXPECT().Get(feature).Return(&v3.Feature{
			Spec:   v3.FeatureSpec{Value: ptr.To(true)},
			Status: v3.FeatureStatus{Default: false},
		}, nil)
		return fc
	}

	policyError := func() controllerv3.FeatureCache {
		fc := fake.NewMockNonNamespacedCacheInterface[*v3.Feature](ctrl)
		fc.EXPECT().Get(feature).Return(nil, fmt.Errorf("some error"))
		return fc
	}

	tests := map[string]struct {
		featureCache    func() controllerv3.FeatureCache
		authConfigCache func() controllerv3.AuthConfigCache
		hide            bool
		expectErr       bool
	}{
		"policy error passes": {
			featureCache:    policyError,
			authConfigCache: func() controllerv3.AuthConfigCache { return nil },
			hide:            false,
			expectErr:       true,
		},
		"policy is off, local auth not hidden": {
			featureCache:    policyOff,
			authConfigCache: func() controllerv3.AuthConfigCache { return nil },
			hide:            false,
			expectErr:       false,
		},
		"policy on, authconfig list error passes": {
			featureCache: policyOn,
			authConfigCache: func() controllerv3.AuthConfigCache {
				ac := fake.NewMockNonNamespacedCacheInterface[*v3.AuthConfig](ctrl)
				ac.EXPECT().List(labels.Everything()).Return(nil, fmt.Errorf("some error"))
				return ac
			},
			hide:      false,
			expectErr: true,
		},
		"policy on, no authconfigs, local auth not hidden": {
			featureCache: policyOn,
			authConfigCache: func() controllerv3.AuthConfigCache {
				ac := fake.NewMockNonNamespacedCacheInterface[*v3.AuthConfig](ctrl)
				ac.EXPECT().List(labels.Everything()).Return([]*v3.AuthConfig{}, nil)
				return ac
			},
			hide:      false,
			expectErr: false,
		},
		"policy on, just enabled local authconfig, local auth not hidden": {
			featureCache: policyOn,
			authConfigCache: func() controllerv3.AuthConfigCache {
				ac := fake.NewMockNonNamespacedCacheInterface[*v3.AuthConfig](ctrl)
				ac.EXPECT().List(labels.Everything()).Return([]*v3.AuthConfig{
					{ObjectMeta: metav1.ObjectMeta{Name: "local"}, Enabled: true},
				}, nil)
				return ac
			},
			hide:      false,
			expectErr: false,
		},
		"policy on, no enabled authconfig, local auth not hidden": {
			featureCache: policyOn,
			authConfigCache: func() controllerv3.AuthConfigCache {
				ac := fake.NewMockNonNamespacedCacheInterface[*v3.AuthConfig](ctrl)
				ac.EXPECT().List(labels.Everything()).Return([]*v3.AuthConfig{
					{ObjectMeta: metav1.ObjectMeta{Name: "oidc"}, Enabled: false},
				}, nil)
				return ac
			},
			hide:      false,
			expectErr: false,
		},
		"policy on, enabled non-local authconfig, local auth hidden": {
			featureCache: policyOn,
			authConfigCache: func() controllerv3.AuthConfigCache {
				ac := fake.NewMockNonNamespacedCacheInterface[*v3.AuthConfig](ctrl)
				ac.EXPECT().List(labels.Everything()).Return([]*v3.AuthConfig{
					{ObjectMeta: metav1.ObjectMeta{Name: "local"}, Enabled: true},
					{ObjectMeta: metav1.ObjectMeta{Name: "oidc"}, Enabled: true},
				}, nil)
				return ac
			},
			hide:      true,
			expectErr: false,
		},
	}

	for name, spec := range tests {
		t.Run(name, func(t *testing.T) {
			a := &admitter{
				featureCache:    spec.featureCache(),
				authConfigCache: spec.authConfigCache(),
			}
			hide, err := a.isLocalAuthProviderHidden()
			if spec.expectErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, spec.hide, hide)
			}
		})
	}
}

func Test_HideLocalAuthProvider(t *testing.T) {
	ctrl := gomock.NewController(t)
	feature := common.HideLocalAuthProvider

	tests := map[string]struct {
		featureCache func() controllerv3.FeatureCache
		hide         bool
		expectErr    bool
	}{
		"feature access error is error": {
			featureCache: func() controllerv3.FeatureCache {
				fc := fake.NewMockNonNamespacedCacheInterface[*v3.Feature](ctrl)
				fc.EXPECT().Get(feature).Return(nil, fmt.Errorf("some error"))
				return fc
			},
			hide:      false,
			expectErr: true,
		},
		"feature not found error is treated as present and off": {
			featureCache: func() controllerv3.FeatureCache {
				fc := fake.NewMockNonNamespacedCacheInterface[*v3.Feature](ctrl)
				fc.EXPECT().Get(feature).
					Return(nil, apierrors.NewNotFound(schema.GroupResource{}, feature))
				return fc
			},
			hide:      false,
			expectErr: false,
		},
		"feature without value is default (on for this test)": {
			featureCache: func() controllerv3.FeatureCache {
				fc := fake.NewMockNonNamespacedCacheInterface[*v3.Feature](ctrl)
				fc.EXPECT().Get(feature).Return(&v3.Feature{
					Status: v3.FeatureStatus{Default: true},
				}, nil)
				return fc
			},
			hide:      true,
			expectErr: false,
		},
		"feature is active": {
			featureCache: func() controllerv3.FeatureCache {
				fc := fake.NewMockNonNamespacedCacheInterface[*v3.Feature](ctrl)
				// note: value and default have different values
				// to ensure that we can distinguish value from
				// default in the return.
				fc.EXPECT().Get(feature).Return(&v3.Feature{
					Spec:   v3.FeatureSpec{Value: ptr.To(true)},
					Status: v3.FeatureStatus{Default: false},
				}, nil)
				return fc
			},
			hide:      true,
			expectErr: false,
		},
		"feature is off": {
			featureCache: func() controllerv3.FeatureCache {
				fc := fake.NewMockNonNamespacedCacheInterface[*v3.Feature](ctrl)
				// note: value and default have different values
				// to ensure that we can distinguish value from
				// default in the return.
				fc.EXPECT().Get(feature).Return(&v3.Feature{
					Spec:   v3.FeatureSpec{Value: ptr.To(false)},
					Status: v3.FeatureStatus{Default: true},
				}, nil)
				return fc
			},
			hide:      false,
			expectErr: false,
		},
	}

	for name, spec := range tests {
		t.Run(name, func(t *testing.T) {
			a := &admitter{
				featureCache: spec.featureCache(),
			}
			hide, err := a.isHideLocalAuthProviderPolicyEnabled()
			if spec.expectErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, spec.hide, hide)
			}
		})
	}
}

func Test_Admit(t *testing.T) {
	k8Fake := &k8testing.Fake{}
	fakeAuthz := &authorizationFake.FakeAuthorizationV1{Fake: k8Fake}
	fakeSAR := fakeAuthz.SubjectAccessReviews()
	k8Fake.AddReactor("create", "subjectaccessreviews", func(action k8testing.Action) (handled bool, ret runtime.Object, err error) {
		createAction := action.(k8testing.CreateActionImpl)
		review := createAction.GetObject().(*authorizationv1.SubjectAccessReview)
		spec := review.Spec
		if spec.User == sarErrorUser {
			return true, nil, fmt.Errorf("expected error")
		}
		review.Status.Allowed = spec.User == managerUserName &&
			spec.ResourceAttributes.Verb == "manage-users"
		return true, review, nil
	})

	ctrl := gomock.NewController(t)

	tests := []struct {
		name             string
		oldUser          *v3.User
		newUser          *v3.User
		resolverRulesFor func(string) ([]rbacv1.PolicyRule, error)
		requestUserName  string
		allowed          bool
		mockUserCache    func() controllerv3.UserCache
		wantErr          bool
		lapHidden        bool
		// skipLocalUserCheck indicates that checkLocalUser will not be called for
		// this test case (e.g. manage-users bypass, or SAR error before the check).
		// When true, no featureCache mock expectations are set up.
		skipLocalUserCheck bool
	}{
		{
			name:               "User has manage-users verb. delete operation",
			oldUser:            defaultUser.DeepCopy(),
			requestUserName:    managerUserName,
			allowed:            true,
			skipLocalUserCheck: true,
		},
		{
			name:               "User has manage-users verb. update operation",
			requestUserName:    managerUserName,
			oldUser:            defaultUser.DeepCopy(),
			newUser:            defaultUser.DeepCopy(),
			allowed:            true,
			skipLocalUserCheck: true,
		},
		{
			name:               "error checking manage-users verb",
			requestUserName:    sarErrorUser,
			oldUser:            defaultUser.DeepCopy(),
			allowed:            false,
			wantErr:            true,
			skipLocalUserCheck: true,
		},
		{
			name:            "error getting rules for User",
			oldUser:         defaultUser.DeepCopy(),
			requestUserName: requesterUserName,
			resolverRulesFor: func(_ string) ([]rbacv1.PolicyRule, error) {
				return nil, fmt.Errorf("expected error")
			},
			allowed: false,
			wantErr: true,
		},
		{
			name:            "users have same level of privileges. delete operation",
			oldUser:         defaultUser.DeepCopy(),
			requestUserName: requesterUserName,
			resolverRulesFor: func(s string) ([]rbacv1.PolicyRule, error) {
				switch s {
				case requesterUserName, defaultUserName:
					return getPods, nil
				default:
					return nil, fmt.Errorf("unexpected error")
				}
			},
			allowed: true,
		},
		{
			name:            "users have same level of privileges. update operation",
			oldUser:         defaultUser.DeepCopy(),
			newUser:         defaultUser.DeepCopy(),
			requestUserName: requesterUserName,
			resolverRulesFor: func(s string) ([]rbacv1.PolicyRule, error) {
				switch s {
				case requesterUserName, defaultUserName:
					return getPods, nil
				default:
					return nil, fmt.Errorf("unexpected error")
				}
			},
			allowed: true,
		},
		{
			name:            "requester has more privileges than user. delete operation",
			oldUser:         defaultUser.DeepCopy(),
			requestUserName: requesterUserName,
			resolverRulesFor: func(s string) ([]rbacv1.PolicyRule, error) {
				switch s {
				case requesterUserName:
					return starPods, nil
				case defaultUserName:
					return getPods, nil
				default:
					return nil, fmt.Errorf("unexpected error")
				}
			},
			allowed: true,
		},
		{
			name:            "requester has more privileges than user. update operation",
			oldUser:         defaultUser.DeepCopy(),
			newUser:         defaultUser.DeepCopy(),
			requestUserName: requesterUserName,
			resolverRulesFor: func(s string) ([]rbacv1.PolicyRule, error) {
				switch s {
				case requesterUserName:
					return starPods, nil
				case defaultUserName:
					return getPods, nil
				default:
					return nil, fmt.Errorf("unexpected error")
				}
			},
			allowed: true,
		},
		{
			name:            "user has more privileges than requester. delete operation",
			oldUser:         defaultUser.DeepCopy(),
			requestUserName: requesterUserName,
			resolverRulesFor: func(s string) ([]rbacv1.PolicyRule, error) {
				switch s {
				case requesterUserName:
					return getPods, nil
				case defaultUserName:
					return starPods, nil
				default:
					return nil, fmt.Errorf("unexpected error")
				}
			},
			allowed: false,
		},
		{
			name:            "user has more privileges than requester. update operation",
			oldUser:         defaultUser.DeepCopy(),
			newUser:         defaultUser.DeepCopy(),
			requestUserName: requesterUserName,
			resolverRulesFor: func(s string) ([]rbacv1.PolicyRule, error) {
				switch s {
				case requesterUserName:
					return getPods, nil
				case defaultUserName:
					return starPods, nil
				default:
					return nil, fmt.Errorf("unexpected error")
				}
			},
			allowed: false,
		},
		{
			name:    "changing the username not allowed",
			oldUser: defaultUser.DeepCopy(),
			newUser: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: defaultUserName,
				},
				Username: "new-username",
			},
			requestUserName: requesterUserName,
			allowed:         false,
		},
		{
			name:    "removing username not allowed",
			oldUser: defaultUser.DeepCopy(),
			newUser: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: defaultUserName,
				},
			},
			requestUserName: requesterUserName,
			allowed:         false,
		},
		{
			name:    "changing an user password is not allowed",
			oldUser: defaultUser.DeepCopy(),
			newUser: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: defaultUserName,
				},
				Password: "new-password",
			},
			requestUserName: requesterUserName,
			allowed:         false,
		},
		{
			name:            "user can't delete himself",
			oldUser:         defaultUser.DeepCopy(),
			requestUserName: defaultUserName,
			allowed:         false,
		},
		{
			name: "user can't deactivate himself",
			oldUser: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: defaultUserName,
				},
				Username: defaultUserName,
				Enabled:  ptr.To(true),
			},
			newUser: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: defaultUserName,
				},
				Username: defaultUserName,
				Enabled:  ptr.To(false),
			},
			requestUserName: defaultUserName,
			allowed:         false,
		},
		{
			name:            "username already exists",
			newUser:         defaultUser.DeepCopy(),
			requestUserName: defaultUserName,
			mockUserCache: func() controllerv3.UserCache {
				mock := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
				mock.EXPECT().List(labels.Everything()).Return([]*v3.User{
					{
						Username: defaultUserName,
					},
				}, nil)

				return mock
			},

			allowed: false,
		},
		{
			name:            "failed to get users",
			newUser:         defaultUser.DeepCopy(),
			requestUserName: defaultUserName,
			mockUserCache: func() controllerv3.UserCache {
				mock := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
				mock.EXPECT().List(labels.Everything()).Return(nil, errors.New("some error"))

				return mock
			},
			allowed: false,
			wantErr: true,
		},
		{
			name: "username already exists on update",
			oldUser: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: "another-user",
				},
			},
			newUser: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: "another-user",
				},
				Username: defaultUserName,
			},
			requestUserName: managerUserName,
			mockUserCache: func() controllerv3.UserCache {
				mock := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
				mock.EXPECT().List(labels.Everything()).Return([]*v3.User{
					&defaultUser,
				}, nil)
				return mock
			},
			allowed:            false,
			skipLocalUserCheck: true,
		},
		{
			name: "setting a unique username on update is allowed",
			oldUser: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: "another-user",
				},
			},
			newUser: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: "another-user",
				},
				Username: "a-different-username",
			},
			requestUserName: managerUserName,
			mockUserCache: func() controllerv3.UserCache {
				mock := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
				mock.EXPECT().List(labels.Everything()).Return([]*v3.User{
					&defaultUser,
				}, nil)
				return mock
			},
			allowed:            true,
			skipLocalUserCheck: true,
		},
		{
			name: "changing principalIds not allowed for non-system user",
			oldUser: &v3.User{
				ObjectMeta:   metav1.ObjectMeta{Name: defaultUserName},
				Username:     defaultUserName,
				PrincipalIDs: []string{"local://u-abc"},
			},
			newUser: &v3.User{
				ObjectMeta:   metav1.ObjectMeta{Name: defaultUserName},
				Username:     defaultUserName,
				PrincipalIDs: []string{"local://u-abc", "openldap_user://CN=Admin,DC=corp"},
			},
			requestUserName: requesterUserName,
			allowed:         false,
		},
		{
			name: "changing principalIds not allowed even for manage-users holder",
			oldUser: &v3.User{
				ObjectMeta:   metav1.ObjectMeta{Name: defaultUserName},
				Username:     defaultUserName,
				PrincipalIDs: []string{"local://u-abc"},
			},
			newUser: &v3.User{
				ObjectMeta:   metav1.ObjectMeta{Name: defaultUserName},
				Username:     defaultUserName,
				PrincipalIDs: []string{"local://u-abc", "oidc_user://alice@example.com"},
			},
			requestUserName:    managerUserName,
			allowed:            false,
			skipLocalUserCheck: true,
		},
		{
			name: "removing principalIds not allowed",
			oldUser: &v3.User{
				ObjectMeta:   metav1.ObjectMeta{Name: defaultUserName},
				Username:     defaultUserName,
				PrincipalIDs: []string{"local://u-abc", "github_user://12345"},
			},
			newUser: &v3.User{
				ObjectMeta:   metav1.ObjectMeta{Name: defaultUserName},
				Username:     defaultUserName,
				PrincipalIDs: []string{"local://u-abc"},
			},
			requestUserName: requesterUserName,
			allowed:         false,
		},
		{
			name: "unchanged principalIds allowed for any user",
			oldUser: &v3.User{
				ObjectMeta:   metav1.ObjectMeta{Name: defaultUserName},
				Username:     defaultUserName,
				PrincipalIDs: []string{"local://u-abc"},
			},
			newUser: &v3.User{
				ObjectMeta:   metav1.ObjectMeta{Name: defaultUserName},
				Username:     defaultUserName,
				PrincipalIDs: []string{"local://u-abc"},
			},
			requestUserName: requesterUserName,
			resolverRulesFor: func(s string) ([]rbacv1.PolicyRule, error) {
				switch s {
				case requesterUserName, defaultUserName:
					return getPods, nil
				default:
					return nil, fmt.Errorf("unexpected error")
				}
			},
			allowed: true,
		},
		{
			name: "create rejects new local user (no principal ids) for hidden local auth provider",
			newUser: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: "a-local-user",
				},
			},
			lapHidden: true,
			allowed:   false,
		},
		{
			name: "update rejects change to local user (no principal ids) for hidden local auth provider",
			oldUser: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: "a-local-user",
				},
				PrincipalIDs: []string{"system://...", "local://..."},
			},
			newUser: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: "a-local-user",
				},
			},
			lapHidden: true,
			allowed:   false,
		},
		{
			name: "delete rejects removal of local user (no principal ids) for hidden local auth provider",
			oldUser: &v3.User{
				ObjectMeta: metav1.ObjectMeta{
					Name: "a-local-user",
				},
			},
			lapHidden: true,
			allowed:   false,
		},
		// verify manage-users bypass: update and delete are allowed, create is still blocked.
		{
			name:               "manage-users allows delete of local user when feature is on",
			oldUser:            &v3.User{ObjectMeta: metav1.ObjectMeta{Name: "a-local-user"}},
			requestUserName:    managerUserName,
			allowed:            true,
			skipLocalUserCheck: true,
		},
		{
			name:               "manage-users allows update of local user when feature is on",
			oldUser:            &v3.User{ObjectMeta: metav1.ObjectMeta{Name: "a-local-user"}},
			newUser:            &v3.User{ObjectMeta: metav1.ObjectMeta{Name: "a-local-user"}},
			requestUserName:    managerUserName,
			allowed:            true,
			skipLocalUserCheck: true,
		},
		{
			name:            "create is still blocked with manage-users when feature is on",
			newUser:         &v3.User{ObjectMeta: metav1.ObjectMeta{Name: "a-local-user"}},
			requestUserName: managerUserName,
			lapHidden:       true,
			allowed:         false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &admitter{
				sar: fakeSAR,
			}
			if !tt.skipLocalUserCheck {
				if tt.lapHidden {
					// policy on, eap active, hiding local auth provider
					mockFeature := fake.NewMockNonNamespacedCacheInterface[*v3.Feature](ctrl)
					mockFeature.EXPECT().Get(common.HideLocalAuthProvider).Return(&v3.Feature{
						Status: v3.FeatureStatus{Default: true},
					}, nil)
					mockAuthConfig := fake.NewMockNonNamespacedCacheInterface[*v3.AuthConfig](ctrl)
					mockAuthConfig.EXPECT().List(labels.Everything()).Return([]*v3.AuthConfig{
						{ObjectMeta: metav1.ObjectMeta{Name: "oidc"}, Enabled: true},
					}, nil)
					a.featureCache = mockFeature
					a.authConfigCache = mockAuthConfig
				} else {
					// policy off, authconfigs not queried, visible local auth provider
					mockFeature := fake.NewMockNonNamespacedCacheInterface[*v3.Feature](ctrl)
					mockFeature.EXPECT().Get(common.HideLocalAuthProvider).Return(&v3.Feature{
						Status: v3.FeatureStatus{Default: false},
					}, nil)
					a.featureCache = mockFeature
					a.authConfigCache = nil
				}
			}

			// Handle fake resolver
			if tt.resolverRulesFor != nil {
				userAttributeCache := fake.NewMockNonNamespacedCacheInterface[*v3.UserAttribute](ctrl)
				userAttributeCache.EXPECT().Get(tt.oldUser.Name).Return(&v3.UserAttribute{}, nil)
				a.userAttributeCache = userAttributeCache

				a.resolver = &fakeResolver{
					rulesFor: tt.resolverRulesFor,
				}
			}
			if tt.mockUserCache != nil {
				a.userCache = tt.mockUserCache()
			}

			req := createUserRequest(t, tt.oldUser, tt.newUser, tt.requestUserName)
			got, err := a.Admit(req)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, tt.allowed, got.Allowed)
		})
	}
}

func createUserRequest(t *testing.T, oldUser, newUser *v3.User, username string) *admission.Request {
	t.Helper()

	gvk := metav1.GroupVersionKind{Group: "management.cattle.io", Version: "v3", Kind: "User"}
	gvr := metav1.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "users"}

	req := &admission.Request{
		AdmissionRequest: admissionv1.AdmissionRequest{
			UID:             "1",
			Kind:            gvk,
			Resource:        gvr,
			RequestKind:     &gvk,
			RequestResource: &gvr,
			Operation:       admissionv1.Create,
			UserInfo:        authenticationv1.UserInfo{Username: username, UID: ""},
			Object:          runtime.RawExtension{},
			OldObject:       runtime.RawExtension{},
		},
		Context: context.Background(),
	}
	var err error
	if oldUser != nil {
		req.Operation = admissionv1.Update
		req.Name = oldUser.Name
		req.Namespace = oldUser.Namespace
		req.OldObject.Raw, err = json.Marshal(oldUser)
		assert.NoError(t, err, "Failed to marshal User while creating request")
	}
	if newUser != nil {
		req.Name = newUser.Name
		req.Namespace = newUser.Namespace
		req.Object.Raw, err = json.Marshal(newUser)
		assert.NoError(t, err, "Failed to marshal User while creating request")
	} else {
		req.Operation = admissionv1.Delete
	}
	return req
}

type fakeResolver struct {
	rulesFor func(string) ([]rbacv1.PolicyRule, error)
}

func (f *fakeResolver) GetRoleReferenceRules(_ context.Context, _ rbacv1.RoleRef, _ string) ([]rbacv1.PolicyRule, error) {
	return nil, nil
}

func (f *fakeResolver) RulesFor(_ context.Context, u user.Info, _ string) ([]rbacv1.PolicyRule, error) {
	return f.rulesFor(u.GetName())
}

func (f *fakeResolver) VisitRulesFor(_ context.Context, _ user.Info, _ string, _ func(fmt.Stringer, *rbacv1.PolicyRule, error) bool) {
}
