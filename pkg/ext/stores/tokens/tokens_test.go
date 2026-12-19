package tokens

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	registry "k8s.io/apiserver/pkg/registry/generic/registry"
	"k8s.io/apiserver/pkg/registry/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/structured-merge-diff/v6/fieldpath"
)

var (
	enabledUser = &v3.User{
		Enabled: ptr.To(true),
	}
	// use for disabled tokens

	// properSecret is the backend secret matching the properToken
	properPrincipal = ext.TokenPrincipal{
		Name:        "world",
		Provider:    "somebody",
		DisplayName: "myself",
		LoginName:   "hello",
	}
	properPrincipalBytes, _ = json.Marshal(properPrincipal)
	properUser              = "lkajdlksjlkds"
	properSecret            = corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "bogus",
			Labels: map[string]string{
				UserIDLabel:     properUser,
				SecretKindLabel: SecretKindLabelValue,
			},
			UID: "bombastic",
		},
		Data: map[string][]byte{
			FieldDescription:    []byte(""),
			FieldEnabled:        []byte("false"),
			FieldHash:           []byte("kla9jkdmj"),
			FieldKind:           []byte(KindSession),
			FieldLastUpdateTime: []byte("13:00:05"),
			FieldPrincipal:      properPrincipalBytes,
			FieldTTL:            []byte("4000"),
			FieldUID:            []byte("2905498-kafld-lkad"),
			FieldUserID:         []byte(properUser),
		},
	}
	// missing user-id - for list tests
	badSecret = corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "bogus",
			Labels: map[string]string{
				UserIDLabel:     properUser,
				SecretKindLabel: SecretKindLabelValue,
			},
		},
		Data: map[string][]byte{
			FieldDescription:    []byte(""),
			FieldEnabled:        []byte("false"),
			FieldHash:           []byte("kla9jkdmj"),
			FieldKind:           []byte(KindSession),
			FieldLastUpdateTime: []byte("13:00:05"),
			FieldPrincipal:      properPrincipalBytes,
			FieldTTL:            []byte("4000"),
			FieldUID:            []byte("2905498-kafld-lkad"),
		},
	}
	// properToken is the token matching what is stored in the properSecret
	properToken = ext.Token{
		TypeMeta: metav1.TypeMeta{
			Kind:       "Token",
			APIVersion: "ext.cattle.io/v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:   "bogus",
			UID:    types.UID("2905498-kafld-lkad"),
			Labels: map[string]string{UserIDLabel: properUser},
		},
		Spec: ext.TokenSpec{
			UserID:        properUser,
			Description:   "",
			TTL:           4000,
			Enabled:       ptr.To(false),
			Kind:          "session",
			UserPrincipal: properPrincipal,
		},
		Status: ext.TokenStatus{
			Value: "",
			// Hash is intentionally empty: every API read path (get, list,
			// watch, update response) strips the stored hash. properToken
			// models a token as returned to a client. The backing secret in
			// properSecret still carries the hash in its data.
			Hash:           "",
			Expired:        true,
			ExpiresAt:      "0001-01-01T00:00:04Z",
			LastUpdateTime: "13:00:05",
		},
	}

	// Note: Setup is done in `init()` below.
	properTokenCurrent ext.Token

	// ttlPlusSecret is the properSecret with extended ttl
	ttlPlusSecret = corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "bogus",
			Labels: map[string]string{
				UserIDLabel:     properUser,
				SecretKindLabel: SecretKindLabelValue,
			},
		},
		Data: map[string][]byte{
			FieldEnabled:        []byte("false"),
			FieldHash:           []byte("kla9jkdmj"),
			FieldKind:           []byte(KindSession),
			FieldLastUpdateTime: []byte("this is a fake now"),
			FieldPrincipal:      properPrincipalBytes,
			FieldTTL:            []byte("5000"),
			FieldUID:            []byte("2905498-kafld-lkad"),
			FieldUserID:         []byte(properUser),
		},
	}
	// ttlSubSecret is the properSecret with reduced ttl
	ttlSubSecret = corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "bogus",
			Labels: map[string]string{
				UserIDLabel:     properUser,
				SecretKindLabel: SecretKindLabelValue,
			},
		},
		Data: map[string][]byte{
			FieldEnabled:        []byte("false"),
			FieldHash:           []byte("kla9jkdmj"),
			FieldKind:           []byte(KindSession),
			FieldLastUpdateTime: []byte("this is a fake now"),
			FieldPrincipal:      properPrincipalBytes,
			FieldTTL:            []byte("3000"),
			FieldUID:            []byte("2905498-kafld-lkad"),
			FieldUserID:         []byte(properUser),
		},
	}

	errSomeError           = fmt.Errorf("bogus")
	errAuthProviderMissing = fmt.Errorf("auth provider missing")
	errHashMissing         = fmt.Errorf("token hash missing")
	errKubeIDMissing       = fmt.Errorf("kube uid missing")
	errLastUpdateMissing   = fmt.Errorf("last update time missing")
	errPrincipalIDMissing  = fmt.Errorf("principal id missing")
	errUserIDMissing       = fmt.Errorf("user id missing")
	errInvalidContext      = fmt.Errorf("context has no user info")

	bogusNotFoundError      = apierrors.NewNotFound(GVR.GroupResource(), "bogus")
	sessionNotFoundError    = apierrors.NewNotFound(GVR.GroupResource(), "session-token")
	emptyNotFoundError      = apierrors.NewNotFound(GVR.GroupResource(), "")
	createUserMismatch      = apierrors.NewBadRequest("unable to create token for other user")
	createSessionKind       = apierrors.NewBadRequest("unable to create token of kind session")
	helloAlreadyExistsError = apierrors.NewAlreadyExists(GVR.GroupResource(), "hello")
	admissionDenialMessage  = "ValidatingAdmissionPolicy 'block' denied request: blocked"

	parseBoolError error
	parseIntError  error
)

func init() {
	_, parseBoolError = strconv.ParseBool("")
	_, parseIntError = strconv.ParseInt("", 10, 64)

	properTokenCurrent = properToken
	properTokenCurrent.Status.Current = true
}

func TestTTLGreater(t *testing.T) {
	tests := []struct {
		name string
		a    int64
		b    int64
		want bool
	}{
		{
			name: "infinities",
			a:    -1,
			b:    -2,
			want: false,
		},
		{
			name: "left infinite",
			a:    -3,
			b:    40,
			want: true,
		},
		{
			name: "right infinite",
			a:    40,
			b:    -2,
			want: false,
		},
		{
			name: "plain left > right",
			a:    10,
			b:    1,
			want: true,
		},
		{
			name: "plain left <= right",
			a:    10,
			b:    11,
			want: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			have := ttlGreater(test.a, test.b)
			assert.Equal(t, have, test.want)
		})
	}
}

func TestStoreNew(t *testing.T) {
	t.Parallel()

	store := &Store{}
	obj := store.New()
	require.NotNil(t, obj)
	assert.IsType(t, &ext.Token{}, obj)
}

func TestStoreNewList(t *testing.T) {
	store := &Store{}
	obj := store.NewList()
	require.NotNil(t, obj)
	require.IsType(t, &ext.TokenList{}, obj)

	list := obj.(*ext.TokenList)
	assert.Nil(t, list.Items)
}

func TestStoreGetSingularName(t *testing.T) {
	store := &Store{}
	assert.Equal(t, SingularName, store.GetSingularName())
}

func TestStoreNamespaceScoped(t *testing.T) {
	store := &Store{}
	assert.False(t, store.NamespaceScoped())
}

func TestStoreGroupVersionKind(t *testing.T) {
	store := &Store{}
	assert.Equal(t, GVK, store.GroupVersionKind(ext.SchemeGroupVersion))
}

func TestStoreDeleteCollection(t *testing.T) {
	t.Parallel()

	t.Run("ignore not found errors due to concurrent other delete", func(t *testing.T) {
		ctrl := gomock.NewController(t)

		var deleteValidationCalledTimes int
		deleteValidation := func(ctx context.Context, obj runtime.Object) error {
			deleteValidationCalledTimes++
			return nil
		}
		deleteOptions := &metav1.DeleteOptions{
			GracePeriodSeconds: ptr.To(int64(60)),
		}
		listOptions := &metainternalversion.ListOptions{
			LabelSelector: labels.Set{
				UserIDLabel: properUser,
				"custom":    "label",
			}.AsSelector(),
		}

		secretClient := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		secretClient.EXPECT().List(TokenNamespace, gomock.Any()).
			DoAndReturn(func(namespace string, options metav1.ListOptions) (*corev1.SecretList, error) {
				labelSet, err := labels.ConvertSelectorToLabelsMap(options.LabelSelector)
				require.NoError(t, err)
				assert.Equal(t, properUser, labelSet[UserIDLabel])
				assert.Equal(t, "label", labelSet["custom"])

				return &corev1.SecretList{
					ListMeta: metav1.ListMeta{
						ResourceVersion: "1",
					},
					Items: []corev1.Secret{*properSecret.DeepCopy()},
				}, nil
			}).Times(1)
		secretClient.EXPECT().Delete(TokenNamespace, "bogus", gomock.Any()).
			DoAndReturn(func(namespace, name string, options *metav1.DeleteOptions) error {
				assert.Equal(t, deleteOptions, options)
				// report concurrent deletion of listed resource
				return apierrors.NewNotFound(GVR.GroupResource(), name)
			}).Times(1)
		secretClient.EXPECT().Cache().Return(nil)
		userClient := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		userClient.EXPECT().Cache().Return(nil)
		auth := NewMockauthHandler(ctrl)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)

		store := New(nil, nil, nil, secretClient, userClient, nil, nil, nil, nil, auth)

		obj, err := store.DeleteCollection(t.Context(), deleteValidation,
			deleteOptions, listOptions)

		require.NoError(t, err)
		require.NotNil(t, obj)
		require.IsType(t, &ext.TokenList{}, obj)

		list := obj.(*ext.TokenList)
		// len == 0, not listing the concurrently deleted object
		require.Len(t, list.Items, 0)
		assert.Equal(t, "1", list.ResourceVersion)

		assert.Equal(t, deleteValidationCalledTimes, 1)

	})

	t.Run("admin deletes a user's tokens with a label", func(t *testing.T) {
		ctrl := gomock.NewController(t)

		var deleteValidationCalledTimes int
		deleteValidation := func(ctx context.Context, obj runtime.Object) error {
			deleteValidationCalledTimes++
			return nil
		}
		deleteOptions := &metav1.DeleteOptions{
			GracePeriodSeconds: ptr.To(int64(60)),
		}
		listOptions := &metainternalversion.ListOptions{
			LabelSelector: labels.Set{
				UserIDLabel: properUser,
				"custom":    "label",
			}.AsSelector(),
		}

		secretClient := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		secretClient.EXPECT().List(TokenNamespace, gomock.Any()).
			DoAndReturn(func(namespace string, options metav1.ListOptions) (*corev1.SecretList, error) {
				labelSet, err := labels.ConvertSelectorToLabelsMap(options.LabelSelector)
				require.NoError(t, err)
				assert.Equal(t, properUser, labelSet[UserIDLabel])
				assert.Equal(t, "label", labelSet["custom"])

				return &corev1.SecretList{
					ListMeta: metav1.ListMeta{
						ResourceVersion: "1",
					},
					Items: []corev1.Secret{*properSecret.DeepCopy()},
				}, nil
			}).Times(1)
		secretClient.EXPECT().Delete(TokenNamespace, "bogus", gomock.Any()).
			DoAndReturn(func(namespace, name string, options *metav1.DeleteOptions) error {
				assert.Equal(t, deleteOptions, options)
				return nil
			}).Times(1)
		secretClient.EXPECT().Cache().Return(nil)
		userClient := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		userClient.EXPECT().Cache().Return(nil)
		auth := NewMockauthHandler(ctrl)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)

		store := New(nil, nil, nil, secretClient, userClient, nil, nil, nil, nil, auth)

		obj, err := store.DeleteCollection(t.Context(), deleteValidation,
			deleteOptions, listOptions)

		require.NoError(t, err)
		require.NotNil(t, obj)
		require.IsType(t, &ext.TokenList{}, obj)

		list := obj.(*ext.TokenList)
		require.Len(t, list.Items, 1)
		assert.Equal(t, "1", list.ResourceVersion)

		assert.Equal(t, deleteValidationCalledTimes, 1)
	})
}

func TestStoreDeleteCollectionKeepsItemStatusCode(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)

	secretClient := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
	secretClient.EXPECT().List(TokenNamespace, gomock.Any()).
		Return(&corev1.SecretList{
			ListMeta: metav1.ListMeta{ResourceVersion: "1"},
			Items:    []corev1.Secret{*properSecret.DeepCopy()},
		}, nil)
	denied := apierrors.NewInvalid(schema.GroupKind{Kind: "Secret"}, "bogus", nil)
	denied.ErrStatus.Details.Causes = []metav1.StatusCause{{Message: admissionDenialMessage}}
	secretClient.EXPECT().Delete(TokenNamespace, "bogus", gomock.Any()).Return(denied)
	secretClient.EXPECT().Cache().Return(nil)
	userClient := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
	userClient.EXPECT().Cache().Return(nil)
	auth := NewMockauthHandler(ctrl)
	auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
		Return(&mockUser{name: properUser}, false, true, nil)

	store := New(nil, nil, nil, secretClient, userClient, nil, nil, nil, nil, auth)

	obj, err := store.DeleteCollection(t.Context(), nil, &metav1.DeleteOptions{}, &metainternalversion.ListOptions{})
	require.Error(t, err)
	assert.Nil(t, obj)
	assert.True(t, apierrors.IsInvalid(err), "admission denial must stay 422, got %v", err)
	assert.Contains(t, err.Error(), admissionDenialMessage)
	assert.NotContains(t, err.Error(), "secret")
}

type fakeUpdatedObjectInfo struct {
	obj runtime.Object
	err error
}

func (i *fakeUpdatedObjectInfo) Preconditions() *metav1.Preconditions {
	return nil
}

func (i *fakeUpdatedObjectInfo) UpdatedObject(ctx context.Context, oldObj runtime.Object) (runtime.Object, error) {
	return i.obj, i.err
}

var _ rest.UpdatedObjectInfo = &fakeUpdatedObjectInfo{}

func TestStoreUpdate(t *testing.T) {
	t.Parallel()

	t.Run("forbidden secret keeps its status code", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, true, true, nil)
		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(scache)
		scache.EXPECT().Get(TokenNamespace, "bogus").
			Return(nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "bogus", errors.New("denied")))

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		obj, created, err := store.Update(context.TODO(), "bogus", &fakeUpdatedObjectInfo{}, nil, nil, false, &metav1.UpdateOptions{})

		require.Error(t, err)
		assert.Nil(t, obj)
		assert.False(t, created)
		assert.True(t, apierrors.IsForbidden(err), "backing 403 must stay 403, got %v", err)
		assert.NotContains(t, err.Error(), "secret")
	})

	t.Run("status error from updated object keeps its status code", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, true, true, nil)
		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(scache)
		scache.EXPECT().Get(TokenNamespace, "bogus").Return(properSecret.DeepCopy(), nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		objInfo := &fakeUpdatedObjectInfo{err: apierrors.NewBadRequest("malformed patch")}
		obj, created, err := store.Update(context.TODO(), "bogus", objInfo, nil, nil, false, &metav1.UpdateOptions{})

		require.Error(t, err)
		assert.Nil(t, obj)
		assert.False(t, created)
		assert.True(t, apierrors.IsBadRequest(err), "patch 400 must stay 400, got %v", err)
	})
}

func TestStoreValidationCallbackErrors(t *testing.T) {
	t.Parallel()

	wrappedForbidden := fmt.Errorf("admission: %w", apierrors.NewForbidden(GVR.GroupResource(), "bogus", errors.New("denied")))

	newStore := func(t *testing.T, cachedSecret *corev1.Secret) *Store {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, true, true, nil).AnyTimes()
		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(scache)
		if cachedSecret != nil {
			// Update reads through the cache, Delete bypasses it.
			scache.EXPECT().Get(TokenNamespace, "bogus").Return(cachedSecret, nil).AnyTimes()
			secrets.EXPECT().Get(TokenNamespace, "bogus", gomock.Any()).Return(cachedSecret, nil).AnyTimes()
		}
		return New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
	}

	t.Run("create keeps a wrapped status code", func(t *testing.T) {
		store := newStore(t, nil)
		validation := func(ctx context.Context, obj runtime.Object) error { return wrappedForbidden }

		_, err := store.Create(context.TODO(), properToken.DeepCopy(), validation, &metav1.CreateOptions{})
		assert.True(t, apierrors.IsForbidden(err), "wrapped 403 must stay 403, got %v", err)
		assert.IsType(t, &apierrors.StatusError{}, err, "status error must be returned unwrapped")
	})

	t.Run("create turns a plain error into a bad request", func(t *testing.T) {
		store := newStore(t, nil)
		validation := func(ctx context.Context, obj runtime.Object) error { return errors.New("nope") }

		_, err := store.Create(context.TODO(), properToken.DeepCopy(), validation, &metav1.CreateOptions{})
		assert.True(t, apierrors.IsBadRequest(err), "plain validation error must be 400, got %v", err)
	})

	t.Run("delete keeps a wrapped status code", func(t *testing.T) {
		store := newStore(t, properSecret.DeepCopy())
		validation := func(ctx context.Context, obj runtime.Object) error { return wrappedForbidden }

		_, _, err := store.Delete(context.TODO(), "bogus", validation, &metav1.DeleteOptions{})
		assert.True(t, apierrors.IsForbidden(err), "wrapped 403 must stay 403, got %v", err)
		assert.IsType(t, &apierrors.StatusError{}, err, "status error must be returned unwrapped")
	})

	t.Run("delete turns a plain error into a bad request", func(t *testing.T) {
		store := newStore(t, properSecret.DeepCopy())
		validation := func(ctx context.Context, obj runtime.Object) error { return errors.New("nope") }

		_, _, err := store.Delete(context.TODO(), "bogus", validation, &metav1.DeleteOptions{})
		assert.True(t, apierrors.IsBadRequest(err), "plain validation error must be 400, got %v", err)
	})

	t.Run("update keeps a wrapped status code", func(t *testing.T) {
		store := newStore(t, properSecret.DeepCopy())
		validation := func(ctx context.Context, obj, old runtime.Object) error { return wrappedForbidden }

		_, _, err := store.Update(context.TODO(), "bogus", &fakeUpdatedObjectInfo{obj: properToken.DeepCopy()}, nil, validation, false, &metav1.UpdateOptions{})
		assert.True(t, apierrors.IsForbidden(err), "wrapped 403 must stay 403, got %v", err)
		assert.IsType(t, &apierrors.StatusError{}, err, "status error must be returned unwrapped")
	})
}

func TestStoreDelete(t *testing.T) {
	// The majority of the code is tested later, in Test_SystemStore_Delete
	// Here we test the actions and checks done before delegation to the
	// embedded system store
	t.Run("failed to get secret, arbitrary error", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: "laber"}, false, true, nil)
		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Get(TokenNamespace, "bogus", gomock.Any()).
			Return(nil, errSomeError)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		_, ok, err := store.Delete(context.TODO(), "bogus", nil, &metav1.DeleteOptions{})

		assert.False(t, ok)
		assert.Equal(t, apierrors.NewInternalError(errors.New("error accessing backing object for token bogus")), err)
	})

	t.Run("failed to get secret, not found", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: "laber"}, false, true, nil)
		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Get(TokenNamespace, "bogus", gomock.Any()).
			Return(nil, apierrors.NewNotFound(GVR.GroupResource(), "bogus"))

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		_, ok, err := store.Delete(context.TODO(), "bogus", nil, &metav1.DeleteOptions{})

		assert.False(t, ok)
		assert.Equal(t, apierrors.NewNotFound(GVR.GroupResource(), "bogus"), err)
	})

	t.Run("user info missing from context", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		users.EXPECT().Cache().Return(nil)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: ""}, false, false, apierrors.NewInternalError(errInvalidContext))
		secrets.EXPECT().Cache().Return(nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		_, ok, err := store.Delete(context.TODO(), "bogus", nil, &metav1.DeleteOptions{})

		assert.False(t, ok)
		assert.Equal(t, apierrors.NewInternalError(errInvalidContext), err)
	})

	t.Run("not owned, no permission, not found", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: "lkajdl/ksjlkds"}, false, true, nil)
		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Get(TokenNamespace, "bogus", gomock.Any()).
			Return(&properSecret, nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		_, ok, err := store.Delete(context.TODO(), "bogus", nil, &metav1.DeleteOptions{})

		assert.False(t, ok)
		assert.Equal(t, bogusNotFoundError, err)
	})

	t.Run("ok", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), "delete").
			Return(&mockUser{name: properUser}, false, true, nil)
		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Get(TokenNamespace, "bogus", gomock.Any()).
			Return(&properSecret, nil)
		secrets.EXPECT().
			Delete(TokenNamespace, "bogus", gomock.Any()).
			Return(nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		_, ok, err := store.Delete(context.TODO(), "bogus", nil, &metav1.DeleteOptions{})

		assert.True(t, ok)
		assert.Nil(t, err)
	})

	t.Run("ok with uid precondition", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), "delete").
			Return(&mockUser{name: properUser}, false, true, nil)
		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Get(TokenNamespace, "bogus", gomock.Any()).
			Return(&properSecret, nil)
		secrets.EXPECT().
			Delete(TokenNamespace, "bogus", gomock.Any()).
			DoAndReturn(func(namespace, name string, options *metav1.DeleteOptions) error {
				// verify that the delete option data was properly translated
				assert.Equal(t, options.Preconditions, metav1.NewUIDPreconditions("bombastic"))
				return nil
			})

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		_, ok, err := store.Delete(context.TODO(), "bogus", nil,
			&metav1.DeleteOptions{
				Preconditions: metav1.NewUIDPreconditions("2905498-kafld-lkad"),
			})

		assert.True(t, ok)
		assert.Nil(t, err)
	})
}

func TestStoreGet(t *testing.T) {
	// The majority of the code is tested later, in Test_SystemStore_Get
	// Here we only test the permission checks done after delegation to the
	// embedded system store
	t.Run("not owned, no permission, not found", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: "lkajdl/ksjlkds"}, false, true, nil)
		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(scache)
		scache.EXPECT().
			Get(TokenNamespace, "bogus").
			Return(&properSecret, nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		tok, err := store.Get(context.TODO(), "bogus", &metav1.GetOptions{})

		assert.Equal(t, bogusNotFoundError, err)
		assert.Nil(t, tok)
	})

	t.Run("ok, not current", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		auth.EXPECT().SessionID(gomock.Any()).Return("", nil)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)
		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(scache)
		scache.EXPECT().
			Get(TokenNamespace, "bogus").
			Return(&properSecret, nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		tok, err := store.Get(context.TODO(), "bogus", &metav1.GetOptions{})

		assert.Nil(t, err)
		assert.Equal(t, &properToken, tok)
	})

	t.Run("ok, current", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		auth.EXPECT().SessionID(gomock.Any()).Return("bogus", nil)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)
		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(scache)
		scache.EXPECT().
			Get(TokenNamespace, "bogus").
			Return(&properSecret, nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		tok, err := store.Get(context.TODO(), "bogus", &metav1.GetOptions{})

		assert.Nil(t, err)
		assert.Equal(t, &properTokenCurrent, tok)
	})

	t.Run("ok, current, managed fields", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		fieldSecretJSON, err := fieldpath.NewSet(
			pathSecData,
			pathSecDescription,
			pathSecEnabled,
			pathSecHash,
			pathSecKind,
			pathSecUID,
			pathSecLAS,
			pathSecLUT,
			pathSecLUA,
			pathSecPrincipal,
			pathSecTTL,
			pathSecUserID,
			fieldpath.MakePathOrDie("metadata"),
			fieldpath.MakePathOrDie("type"),
		).ToJSON()
		assert.Nil(t, err)

		now := metav1.Now()

		fieldSecret := properSecret.DeepCopy()
		fieldSecret.ObjectMeta.ManagedFields = []metav1.ManagedFieldsEntry{
			{
				Manager:    "token",
				Operation:  "something",
				Time:       &now,
				FieldsType: "v1",
				FieldsV1: &metav1.FieldsV1{
					Raw: fieldSecretJSON,
				},
			},
		}

		fieldTokenJSON, err := fieldpath.NewSet(
			pathTokDescription,
			pathTokEnabled,
			pathTokKind,
			pathTokPrincipal,
			pathTokTTL,
			pathTokUserID,
			fieldpath.MakePathOrDie("metadata"),
			fieldpath.MakePathOrDie("type"),
		).ToJSON()
		assert.Nil(t, err)

		fieldToken := properTokenCurrent.DeepCopy()
		fieldToken.ObjectMeta.ManagedFields = []metav1.ManagedFieldsEntry{
			{
				Manager:    "token",
				Operation:  "something",
				Time:       &now,
				FieldsType: "v1",
				FieldsV1: &metav1.FieldsV1{
					Raw: fieldTokenJSON,
				},
			},
		}

		auth.EXPECT().SessionID(gomock.Any()).Return("bogus", nil)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)
		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(scache)
		scache.EXPECT().
			Get(TokenNamespace, "bogus").
			Return(fieldSecret, nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		tok, err := store.Get(context.TODO(), "bogus", &metav1.GetOptions{})

		assert.Nil(t, err)
		assert.Equal(t, fieldToken, tok)
	})
}

// This test suite is a bit special, as it is not table driven like all other suites coming
// after it.  This is done because we need stronger control about the environment the
// various store calls are in, i.e. the channels involved, the context, and the goroutine
// internal to `Watch`.
func TestStoreWatch(t *testing.T) {
	t.Run("backend watch creation error fails early", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Watch(TokenNamespace, gomock.Any()).
			Return(nil, errSomeError)

		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)

		todo, cancel := context.WithCancel(context.TODO())
		defer cancel()

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		consumer, err := store.watch(todo, &metav1.ListOptions{})
		assert.Error(t, err)
		assert.Nil(t, consumer)
	})

	t.Run("context cancellation does not close watch channel", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)

		watcher := NewWatcherFor(watch.Event{Object: &properSecret, Type: watch.Bookmark})
		secrets.EXPECT().Watch(TokenNamespace, gomock.Any()).
			Return(watcher, nil)

		auth.EXPECT().SessionID(gomock.Any()).Return("", nil)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)

		todo, cancel := context.WithCancel(context.TODO())

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		consumer, err := store.watch(todo, &metav1.ListOptions{})
		assert.Nil(t, err)

		// receive bookmark event
		event, more := (<-consumer.ResultChan())
		assert.True(t, more)
		assert.Equal(t, watch.Bookmark, event.Type)
		assert.Equal(t, &ext.Token{ObjectMeta: metav1.ObjectMeta{ResourceVersion: ""}}, event.Object)

		cancel()
		consumer.Stop()
	})

	t.Run("closing backend channel does not close watch channel", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)

		watcher := NewWatcherFor(watch.Event{Object: &properSecret, Type: watch.Bookmark})
		secrets.EXPECT().Watch(TokenNamespace, gomock.Any()).
			Return(watcher, nil)

		auth.EXPECT().SessionID(gomock.Any()).Return("", nil)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		consumer, err := store.watch(context.TODO(), &metav1.ListOptions{})
		assert.Nil(t, err)

		watcher.Done() // close backend channel

		// still receive bookmark event
		event, more := (<-consumer.ResultChan())
		assert.True(t, more)
		assert.Equal(t, watch.Bookmark, event.Type)
		assert.Equal(t, &ext.Token{ObjectMeta: metav1.ObjectMeta{ResourceVersion: ""}}, event.Object)

		consumer.Stop()
	})

	t.Run("event for non-secret is ignored", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)

		// bad event to ignore, plus bookmark to see
		watcher := NewWatcherFor(
			watch.Event{Object: &corev1.Namespace{}, Type: watch.Added},
			watch.Event{Object: &properSecret, Type: watch.Bookmark},
		)
		secrets.EXPECT().Watch(TokenNamespace, gomock.Any()).
			Return(watcher, nil)

		auth.EXPECT().SessionID(gomock.Any()).Return("", nil)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		consumer, err := store.watch(context.TODO(), &metav1.ListOptions{})
		assert.Nil(t, err)

		// receive bookmark event, preceding bad event is swallowed
		event, more := (<-consumer.ResultChan())
		assert.True(t, more)
		assert.Equal(t, watch.Bookmark, event.Type)
		assert.Equal(t, &ext.Token{ObjectMeta: metav1.ObjectMeta{ResourceVersion: ""}}, event.Object)

		watcher.Done() // close backend channel - no further events
		consumer.Stop()
	})

	t.Run("event for broken secret is ignored", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)

		// bad event to ignore, plus bookmark to see
		watcher := NewWatcherFor(
			watch.Event{Object: &corev1.Secret{}, Type: watch.Added},
			watch.Event{Object: &properSecret, Type: watch.Bookmark},
		)
		secrets.EXPECT().Watch(TokenNamespace, gomock.Any()).
			Return(watcher, nil)

		auth.EXPECT().SessionID(gomock.Any()).Return("", nil)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		consumer, err := store.watch(context.TODO(), &metav1.ListOptions{})
		assert.Nil(t, err)

		// receive bookmark event, preceding bad event is swallowed
		event, more := (<-consumer.ResultChan())
		assert.True(t, more)
		assert.Equal(t, watch.Bookmark, event.Type)
		assert.Equal(t, &ext.Token{ObjectMeta: metav1.ObjectMeta{ResourceVersion: ""}}, event.Object)

		watcher.Done() // close backend channel - no further events
		consumer.Stop()
	})

	t.Run("no events for non-owned secret", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)

		// return fake bookmark for easy channel management
		watcher := NewWatcherFor(watch.Event{Object: &properSecret, Type: watch.Bookmark})
		// Expect a watch() call with filter for user
		secrets.EXPECT().Watch(TokenNamespace, metav1.ListOptions{
			LabelSelector: UserIDLabel + "=" + properUser,
		}).Return(watcher, nil)

		auth.EXPECT().SessionID(gomock.Any()).Return("", nil)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		consumer, err := store.watch(context.TODO(), &metav1.ListOptions{})
		assert.Nil(t, err)

		// receive fake bookmark event for easy channel management
		event, more := (<-consumer.ResultChan())
		assert.True(t, more)
		assert.Equal(t, watch.Bookmark, event.Type)
		assert.Equal(t, &ext.Token{ObjectMeta: metav1.ObjectMeta{ResourceVersion: ""}}, event.Object)

		watcher.Done() // close backend channel
		consumer.Stop()
	})

	t.Run("receive event for owned secret, not current", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)

		watcher := NewWatcherFor(watch.Event{Object: &properSecret, Type: watch.Modified})
		secrets.EXPECT().Watch(TokenNamespace, gomock.Any()).
			Return(watcher, nil)

		auth.EXPECT().SessionID(gomock.Any()).Return("", nil)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		consumer, err := store.watch(context.TODO(), &metav1.ListOptions{})
		assert.Nil(t, err)

		event, more := (<-consumer.ResultChan()) // receive update event
		assert.True(t, more)
		assert.Equal(t, watch.Modified, event.Type)
		assert.Equal(t, &properToken, event.Object)

		watcher.Done() // close backend channel
		consumer.Stop()
	})

	t.Run("receive event for owned secret, current", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)

		watcher := NewWatcherFor(watch.Event{Object: &properSecret, Type: watch.Modified})
		secrets.EXPECT().Watch(TokenNamespace, gomock.Any()).
			Return(watcher, nil)

		auth.EXPECT().SessionID(gomock.Any()).Return("bogus", nil)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		consumer, err := store.watch(context.TODO(), &metav1.ListOptions{})
		assert.Nil(t, err)

		event, more := (<-consumer.ResultChan()) // receive update event
		assert.True(t, more)
		assert.Equal(t, watch.Modified, event.Type)
		assert.Equal(t, &properTokenCurrent, event.Object)

		watcher.Done() // close backend channel
		consumer.Stop()
	})

	t.Run("event for error is passed as-is", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)

		// error event to see
		watcher := NewWatcherFor(
			watch.Event{Object: &corev1.Namespace{}, Type: watch.Error},
		)
		secrets.EXPECT().Watch(TokenNamespace, gomock.Any()).
			Return(watcher, nil)

		auth.EXPECT().SessionID(gomock.Any()).Return("", nil)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		consumer, err := store.watch(context.TODO(), &metav1.ListOptions{})
		assert.Nil(t, err)

		// receive error event
		event, more := (<-consumer.ResultChan())
		assert.True(t, more)
		assert.Equal(t, watch.Error, event.Type)
		assert.Equal(t, &corev1.Namespace{}, event.Object)

		watcher.Done() // close backend channel - no further events
		consumer.Stop()
	})

	t.Run("event for bad bookmark is ignored", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)

		// bad event to ignore, plus bookmark to see
		watcher := NewWatcherFor(
			watch.Event{Object: &corev1.Namespace{}, Type: watch.Bookmark},
			watch.Event{Object: &properSecret, Type: watch.Bookmark},
		)
		secrets.EXPECT().Watch(TokenNamespace, gomock.Any()).
			Return(watcher, nil)

		auth.EXPECT().SessionID(gomock.Any()).Return("", nil)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		consumer, err := store.watch(context.TODO(), &metav1.ListOptions{})
		assert.Nil(t, err)

		// receive bookmark event, preceding bad event is swallowed
		event, more := (<-consumer.ResultChan())
		assert.True(t, more)
		assert.Equal(t, watch.Bookmark, event.Type)
		assert.Equal(t, &ext.Token{ObjectMeta: metav1.ObjectMeta{ResourceVersion: ""}}, event.Object)

		watcher.Done() // close backend channel - no further events
		consumer.Stop()
	})

	t.Run("receive event for bookmark", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		auth := NewMockauthHandler(ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)

		watcher := NewWatcherFor(watch.Event{
			Object: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					ResourceVersion: "1",
					Annotations: map[string]string{
						"k8s.io/initial-events-end": "true",
					},
				},
			},
			Type: watch.Bookmark,
		})
		secrets.EXPECT().Watch(TokenNamespace, gomock.Any()).
			Return(watcher, nil)

		auth.EXPECT().SessionID(gomock.Any()).Return("", nil)
		auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(&mockUser{name: properUser}, false, true, nil)

		store := New(nil, nil, nil, secrets, users, nil, nil, nil, nil, auth)
		consumer, err := store.watch(context.TODO(), &metav1.ListOptions{})
		assert.Nil(t, err)

		event, more := (<-consumer.ResultChan()) // receive bookmark event
		assert.True(t, more)
		assert.Equal(t, watch.Bookmark, event.Type)
		token, ok := event.Object.(*ext.Token)
		require.True(t, ok)
		assert.Equal(t, "1", token.ResourceVersion)
		assert.Equal(t, "true", token.Annotations["k8s.io/initial-events-end"])

		watcher.Done() // close backend channel
		consumer.Stop()
	})
}

func TestStoreCreate(t *testing.T) {
	tests := []struct {
		name       string                // test name
		err        error                 // expected op result, error
		tok        *ext.Token            // token input
		rtok       *ext.Token            // expected op result, created token
		opts       *metav1.CreateOptions // create options
		defaultmin string                // not empty --> use as modified default ttl setting
		storeSetup func(                 // configure store backend clients
			space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
			secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
			scache *fake.MockCacheInterface[*corev1.Secret],
			users *fake.MockNonNamespacedCacheInterface[*v3.User],
			token *fake.MockNonNamespacedCacheInterface[*v3.Token],
			cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
			timer *MocktimeHandler,
			hasher *MockhashHandler,
			auth *MockauthHandler)
	}{
		{
			name: "user name mismatch",
			err:  createUserMismatch,
			tok:  &ext.Token{Spec: ext.TokenSpec{UserID: "other"}},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: properUser}, false, true, nil)
			},
		},
		{
			name: "session kind",
			err:  createSessionKind,
			tok:  &ext.Token{Spec: ext.TokenSpec{UserID: "world", Kind: KindSession}},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)
			},
		},
		{
			name: "session kind, dry run",
			err:  createSessionKind,
			tok:  &ext.Token{Spec: ext.TokenSpec{UserID: "world", Kind: KindSession}},
			opts: &metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)
			},
		},
		{
			name: "session kind, full access",
			err:  createSessionKind,
			tok:  &ext.Token{Spec: ext.TokenSpec{UserID: "world", Kind: KindSession}},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, true, true, nil)
			},
		},
		// token generation and hash errors -- no mocking -- unable to induce and test
		{
			name: "user retrieval error",
			err:  apierrors.NewInternalError(fmt.Errorf("failed to retrieve user world: %w", errSomeError)),
			tok: &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
				},
			},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)

				users.EXPECT().Get("world").
					Return(nil, errSomeError)
			},
		},
		{
			name: "user disabled",
			err:  apierrors.NewBadRequest("operation references a disabled user"),
			tok: &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
				},
			},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)

				users.EXPECT().Get("world").
					Return(&v3.User{
						Enabled: ptr.To(false),
					}, nil)
			},
		},
		{
			name: "provider/principal retrieval error",
			err:  fmt.Errorf("unable to fetch token \"session-token\": %w", sessionNotFoundError),
			tok: &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
				},
			},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)

				// fail fetch of session token, v3 and ext, neither is found
				auth.EXPECT().SessionID(gomock.Any()).
					Return("session-token", nil)
				token.EXPECT().Get("session-token").
					Return(nil, sessionNotFoundError)
				scache.EXPECT().Get("cattle-tokens", "session-token").
					Return(nil, sessionNotFoundError)

				users.EXPECT().Get("world").
					Return(enabledUser, nil)
			},
		},
		{
			name: "provider/principal retrieval error, not found",
			err: fmt.Errorf("unable to fetch token \"session-token\": %w",
				apierrors.NewNotFound(GVR.GroupResource(), "session-token")),
			tok: &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
				},
			},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)

				// fail fetch of session token, v3 and ext
				auth.EXPECT().SessionID(gomock.Any()).
					Return("session-token", nil)
				token.EXPECT().Get("session-token").
					Return(nil, apierrors.NewNotFound(GVR.GroupResource(), "session-token"))
				scache.EXPECT().Get("cattle-tokens", "session-token").
					Return(nil, sessionNotFoundError)

				users.EXPECT().Get("world").
					Return(enabledUser, nil)
			},
		},
		{
			name: "generation or hash error",
			err:  errSomeError,
			tok: &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
				},
			},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)

				// session token fetch for user principal
				auth.EXPECT().SessionID(gomock.Any()).
					Return("session-token", nil)
				token.EXPECT().Get("session-token").Return(&v3.Token{
					UserPrincipal: v3.Principal{
						ObjectMeta: metav1.ObjectMeta{Name: "local://world"},
						Provider:   "local",
					}}, nil)

				users.EXPECT().Get("world").
					Return(enabledUser, nil)

				hasher.EXPECT().MakeAndHashSecret().
					Return("", "", errSomeError)
			},
		},
		{
			name: "failed to create secret - some error",
			err:  apierrors.NewInternalError(errors.New("error accessing backing object for token " + GeneratePrefix)),
			tok: &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
				},
			},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)

				// session token fetch for user principal
				auth.EXPECT().SessionID(gomock.Any()).
					Return("session-token", nil)
				token.EXPECT().Get("session-token").Return(&v3.Token{
					UserPrincipal: v3.Principal{
						ObjectMeta: metav1.ObjectMeta{Name: "local://world"},
						Provider:   "local",
					}}, nil)

				users.EXPECT().Get("world").
					Return(&v3.User{
						DisplayName: "worldwide",
						Username:    "wide",
						Enabled:     ptr.To(true),
					}, nil)

				// Fake value and hash
				hasher.EXPECT().MakeAndHashSecret().Return("", "", nil)

				// Fake current time
				timer.EXPECT().Now().Return("this is a fake now")

				secrets.EXPECT().Create(gomock.Any()).
					Return(nil, errSomeError)
			},
		},
		{
			name: "failed to create secret - admission denied",
			err: func() error {
				denied := apierrors.NewInvalid(GVK.GroupKind(), GeneratePrefix, nil)
				denied.ErrStatus.Details.Causes = []metav1.StatusCause{{Message: admissionDenialMessage}}
				denied.ErrStatus.Message += ": " + admissionDenialMessage
				return denied
			}(),
			tok: &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
				},
			},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)
				auth.EXPECT().SessionID(gomock.Any()).
					Return("session-token", nil)
				token.EXPECT().Get("session-token").Return(&v3.Token{
					UserPrincipal: v3.Principal{
						ObjectMeta: metav1.ObjectMeta{Name: "local://world"},
						Provider:   "local",
					}}, nil)
				users.EXPECT().Get("world").
					Return(&v3.User{
						DisplayName: "worldwide",
						Username:    "wide",
						Enabled:     ptr.To(true),
					}, nil)
				hasher.EXPECT().MakeAndHashSecret().Return("", "", nil)
				timer.EXPECT().Now().Return("this is a fake now")

				denied := apierrors.NewInvalid(schema.GroupKind{Kind: "Secret"}, "", nil)
				denied.ErrStatus.Details.Causes = []metav1.StatusCause{{Message: admissionDenialMessage}}
				secrets.EXPECT().Create(gomock.Any()).
					Return(nil, denied)
			},
		},
		{
			name: "failed to create secret - already exists",
			err:  apierrors.NewAlreadyExists(GVR.GroupResource(), GeneratePrefix),
			tok: &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
				},
			},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)

				// session token fetch for user principal
				auth.EXPECT().SessionID(gomock.Any()).
					Return("session-token", nil)
				token.EXPECT().Get("session-token").Return(&v3.Token{
					UserPrincipal: v3.Principal{
						ObjectMeta: metav1.ObjectMeta{Name: "local://world"},
						Provider:   "local",
					}}, nil)

				users.EXPECT().Get("world").
					Return(&v3.User{
						DisplayName: "worldwide",
						Username:    "wide",
						Enabled:     ptr.To(true),
					}, nil)

				// Fake value and hash
				hasher.EXPECT().MakeAndHashSecret().Return("", "", nil)

				// Fake current time
				timer.EXPECT().Now().Return("this is a fake now")

				secrets.EXPECT().Create(gomock.Any()).
					Return(nil, helloAlreadyExistsError)
			},
		},
		{
			name: "created secret reads back as bogus",
			err:  apierrors.NewInternalError(fmt.Errorf("failed to regenerate token bogus: %w", errUserIDMissing)),
			tok: &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
				},
			},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)

				// session token fetch for user principal
				auth.EXPECT().SessionID(gomock.Any()).
					Return("session-token", nil)
				token.EXPECT().Get("session-token").Return(&v3.Token{
					UserPrincipal: v3.Principal{
						ObjectMeta: metav1.ObjectMeta{Name: "local://world"},
						Provider:   "local",
					}}, nil)

				users.EXPECT().Get("world").
					Return(&v3.User{
						DisplayName: "worldwide",
						Username:    "wide",
						Enabled:     ptr.To(true),
					}, nil)

				// Fake value and hash
				hasher.EXPECT().MakeAndHashSecret().Return("", "", nil)

				// Fake current time
				timer.EXPECT().Now().Return("this is a fake now")

				// note: returning an arbitrary bad secret here.
				// no connection to the token spec which went into create
				secrets.EXPECT().Create(gomock.Any()).
					Return(&badSecret, nil)

				// on failure to read back the secret is deleted again
				secrets.EXPECT().
					Delete(TokenNamespace, "bogus", gomock.Any()).
					Return(nil)

			},
		},
		{
			name: "created secret ok, ttl == default == max",
			err:  nil,
			tok: &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
				},
			},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)

				// session token fetch for user principal
				auth.EXPECT().SessionID(gomock.Any()).
					Return("session-token", nil)
				token.EXPECT().Get("session-token").Return(&v3.Token{
					UserPrincipal: v3.Principal{
						ObjectMeta: metav1.ObjectMeta{Name: "local://world"},
						Provider:   "local",
					}}, nil)

				users.EXPECT().Get("world").
					Return(&v3.User{
						DisplayName: "worldwide",
						Username:    "wide",
						Enabled:     ptr.To(true),
					}, nil)

				// Fake value and hash -- See rtok below
				hasher.EXPECT().MakeAndHashSecret().Return("94084kdlafj43", "", nil)

				// Fake current time
				timer.EXPECT().Now().Return("this is a fake now")

				secrets.EXPECT().Create(gomock.Any()).
					DoAndReturn(func(have *corev1.Secret) (*corev1.Secret, error) {
						// the uid of the input is not fixed, and we cannot use
						// Any() on the field. as solution we simply copy this
						// field from have to want, ensuring that this particular
						// comparison is a no-op, effectively any.
						want := &corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:    TokenNamespace,
								GenerateName: GeneratePrefix,
								Labels: map[string]string{
									KindLabel:       "",
									SecretKindLabel: SecretKindLabelValue,
									UserIDLabel:     "world",
								},
							},
							StringData: map[string]string{
								FieldClusterName:      "",
								FieldDescription:      "",
								FieldEnabled:          "true",
								FieldHash:             "",
								FieldKind:             "",
								FieldLastActivitySeen: "",
								FieldLastUpdateTime:   "this is a fake now",
								FieldLastUsedAt:       "",
								FieldPrincipal:        `{"name":"local://world","provider":"local"}`,
								FieldTTL:              "7776000000",
								FieldUID:              have.StringData[FieldUID],
								FieldUserID:           "world",
							},
						}

						assert.Equal(t, want, have)
						// note: returning an arbitrary good secret here.
						// no connection to the token spec which went into create
						return &properSecret, nil
					})
			},
			rtok: func() *ext.Token {
				copy := properToken.DeepCopy()
				copy.Status.Hash = ""
				copy.Status.Value = "94084kdlafj43"
				copy.Status.BearerToken = fmt.Sprintf("ext/%s:%s", copy.Name, copy.Status.Value)
				return copy
			}(),
		},
		{
			name: "created secret ok, ttl > max, clamped",
			err:  nil,
			tok: &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
					TTL:    8776000000,
				},
			},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)

				// session token fetch for user principal
				auth.EXPECT().SessionID(gomock.Any()).
					Return("session-token", nil)
				token.EXPECT().Get("session-token").Return(&v3.Token{
					UserPrincipal: v3.Principal{
						ObjectMeta: metav1.ObjectMeta{Name: "local://world"},
						Provider:   "local",
					}}, nil)

				users.EXPECT().Get("world").
					Return(&v3.User{
						DisplayName: "worldwide",
						Username:    "wide",
						Enabled:     ptr.To(true),
					}, nil)

				// Fake value and hash -- See rtok below
				hasher.EXPECT().MakeAndHashSecret().Return("94084kdlafj43", "", nil)

				// Fake current time
				timer.EXPECT().Now().Return("this is a fake now")

				secrets.EXPECT().Create(gomock.Any()).
					DoAndReturn(func(have *corev1.Secret) (*corev1.Secret, error) {
						// the uid of the input is not fixed, and we cannot use
						// Any() on the field. as solution we simply copy this
						// field from have to want, ensuring that this particular
						// comparison is a no-op, effectively any.
						want := &corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:    TokenNamespace,
								GenerateName: GeneratePrefix,
								Labels: map[string]string{
									KindLabel:       "",
									SecretKindLabel: SecretKindLabelValue,
									UserIDLabel:     "world",
								},
							},
							StringData: map[string]string{
								FieldClusterName:      "",
								FieldDescription:      "",
								FieldEnabled:          "true",
								FieldHash:             "",
								FieldKind:             "",
								FieldLastActivitySeen: "",
								FieldLastUpdateTime:   "this is a fake now",
								FieldLastUsedAt:       "",
								FieldPrincipal:        `{"name":"local://world","provider":"local"}`,
								FieldTTL:              "7776000000",
								FieldUID:              have.StringData[FieldUID],
								FieldUserID:           "world",
							},
						}

						assert.Equal(t, want, have)
						// note: returning an arbitrary good secret here.
						// no connection to the token spec which went into create
						return &properSecret, nil
					})
			},
			rtok: func() *ext.Token {
				copy := properToken.DeepCopy()
				copy.Status.Hash = ""
				copy.Status.Value = "94084kdlafj43"
				copy.Status.BearerToken = fmt.Sprintf("ext/%s:%s", copy.Name, copy.Status.Value)
				return copy
			}(),
		},
		{
			name:       "created secret ok, ttl == default > max, clamped",
			err:        nil,
			defaultmin: "146266",
			tok: &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
				},
			},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)

				// session token fetch for user principal
				auth.EXPECT().SessionID(gomock.Any()).
					Return("session-token", nil)
				token.EXPECT().Get("session-token").Return(&v3.Token{
					UserPrincipal: v3.Principal{
						ObjectMeta: metav1.ObjectMeta{Name: "local://world"},
						Provider:   "local",
					}}, nil)

				users.EXPECT().Get("world").
					Return(&v3.User{
						DisplayName: "worldwide",
						Username:    "wide",
						Enabled:     ptr.To(true),
					}, nil)

				// Fake value and hash -- See rtok below
				hasher.EXPECT().MakeAndHashSecret().Return("94084kdlafj43", "", nil)

				// Fake current time
				timer.EXPECT().Now().Return("this is a fake now")

				secrets.EXPECT().Create(gomock.Any()).
					DoAndReturn(func(have *corev1.Secret) (*corev1.Secret, error) {
						// the uid of the input is not fixed, and we cannot use
						// Any() on the field. as solution we simply copy this
						// field from have to want, ensuring that this particular
						// comparison is a no-op, effectively any.
						want := &corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:    TokenNamespace,
								GenerateName: GeneratePrefix,
								Labels: map[string]string{
									KindLabel:       "",
									SecretKindLabel: SecretKindLabelValue,
									UserIDLabel:     "world",
								},
							},
							StringData: map[string]string{
								FieldClusterName:      "",
								FieldDescription:      "",
								FieldEnabled:          "true",
								FieldHash:             "",
								FieldKind:             "",
								FieldLastActivitySeen: "",
								FieldLastUpdateTime:   "this is a fake now",
								FieldLastUsedAt:       "",
								FieldPrincipal:        `{"name":"local://world","provider":"local"}`,
								FieldTTL:              "7776000000",
								FieldUID:              have.StringData[FieldUID],
								FieldUserID:           "world",
							},
						}

						assert.Equal(t, want, have)
						// note: returning an arbitrary good secret here.
						// no connection to the token spec which went into create
						return &properSecret, nil
					})
			},
			rtok: func() *ext.Token {
				copy := properToken.DeepCopy()
				copy.Status.Hash = ""
				copy.Status.Value = "94084kdlafj43"
				copy.Status.BearerToken = fmt.Sprintf("ext/%s:%s", copy.Name, copy.Status.Value)
				return copy
			}(),
		},
		{
			name:       "created secret ok, ttl == default < max",
			err:        nil,
			defaultmin: "112933",
			tok: &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
				},
			},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)

				// session token fetch for user principal
				auth.EXPECT().SessionID(gomock.Any()).
					Return("session-token", nil)
				token.EXPECT().Get("session-token").Return(&v3.Token{
					UserPrincipal: v3.Principal{
						ObjectMeta: metav1.ObjectMeta{Name: "local://world"},
						Provider:   "local",
					}}, nil)

				users.EXPECT().Get("world").
					Return(&v3.User{
						DisplayName: "worldwide",
						Username:    "wide",
						Enabled:     ptr.To(true),
					}, nil)

				// Fake value and hash -- See rtok below
				hasher.EXPECT().MakeAndHashSecret().Return("94084kdlafj43", "", nil)

				// Fake current time
				timer.EXPECT().Now().Return("this is a fake now")

				secrets.EXPECT().Create(gomock.Any()).
					DoAndReturn(func(have *corev1.Secret) (*corev1.Secret, error) {
						// the uid of the input is not fixed, and we cannot use
						// Any() on the field. as solution we simply copy this
						// field from have to want, ensuring that this particular
						// comparison is a no-op, effectively any.
						want := &corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:    TokenNamespace,
								GenerateName: GeneratePrefix,
								Labels: map[string]string{
									KindLabel:       "",
									SecretKindLabel: SecretKindLabelValue,
									UserIDLabel:     "world",
								},
							},
							StringData: map[string]string{
								FieldClusterName:      "",
								FieldDescription:      "",
								FieldEnabled:          "true",
								FieldHash:             "",
								FieldKind:             "",
								FieldLastActivitySeen: "",
								FieldLastUpdateTime:   "this is a fake now",
								FieldLastUsedAt:       "",
								FieldPrincipal:        `{"name":"local://world","provider":"local"}`,
								FieldTTL:              "6775980000",
								FieldUID:              have.StringData[FieldUID],
								FieldUserID:           "world",
							},
						}

						assert.Equal(t, want, have)
						// note: returning an arbitrary good secret here.
						// no connection to the token spec which went into create
						return &properSecret, nil
					})
			},
			rtok: func() *ext.Token {
				copy := properToken.DeepCopy()
				copy.Status.Hash = ""
				copy.Status.Value = "94084kdlafj43"
				copy.Status.BearerToken = fmt.Sprintf("ext/%s:%s", copy.Name, copy.Status.Value)
				return copy
			}(),
		},
		{
			name: "created secret ok, kind other than session",
			err:  nil,
			tok: &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
					Kind:   "kubeconfig",
				},
			},
			opts: &metav1.CreateOptions{},
			storeSetup: func( // configure store backend clients
				space *fake.MockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList],
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				users *fake.MockNonNamespacedCacheInterface[*v3.User],
				token *fake.MockNonNamespacedCacheInterface[*v3.Token],
				cluster *fake.MockNonNamespacedCacheInterface[*v3.Cluster],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				auth.EXPECT().UserName(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&mockUser{name: "world"}, false, true, nil)

				// session token fetch for user principal
				auth.EXPECT().SessionID(gomock.Any()).
					Return("session-token", nil)
				token.EXPECT().Get("session-token").Return(&v3.Token{
					UserPrincipal: v3.Principal{
						ObjectMeta: metav1.ObjectMeta{Name: "local://world"},
						Provider:   "local",
					}}, nil)

				users.EXPECT().Get("world").
					Return(&v3.User{
						DisplayName: "worldwide",
						Username:    "wide",
						Enabled:     ptr.To(true),
					}, nil)

				// Fake value and hash -- See rtok below
				hasher.EXPECT().MakeAndHashSecret().Return("94084kdlafj43", "", nil)

				// Fake current time
				timer.EXPECT().Now().Return("this is a fake now")

				secrets.EXPECT().Create(gomock.Any()).
					DoAndReturn(func(have *corev1.Secret) (*corev1.Secret, error) {
						// the uid of the input is not fixed, and we cannot use
						// Any() on the field. as solution we simply copy this
						// field from have to want, ensuring that this particular
						// comparison is a no-op, effectively any.
						want := &corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:    TokenNamespace,
								GenerateName: GeneratePrefix,
								Labels: map[string]string{
									KindLabel:       "kubeconfig",
									SecretKindLabel: SecretKindLabelValue,
									UserIDLabel:     "world",
								},
							},
							StringData: map[string]string{
								FieldClusterName:      "",
								FieldDescription:      "",
								FieldEnabled:          "true",
								FieldHash:             "",
								FieldKind:             "kubeconfig",
								FieldLastActivitySeen: "",
								FieldLastUpdateTime:   "this is a fake now",
								FieldLastUsedAt:       "",
								FieldPrincipal:        `{"name":"local://world","provider":"local"}`,
								FieldTTL:              "2592000000", // the kubeconfig default, 30 days
								FieldUID:              have.StringData[FieldUID],
								FieldUserID:           "world",
							},
						}

						assert.Equal(t, want, have)
						// note: returning an arbitrary good secret here.
						// no connection to the token spec which went into create
						return &properSecret, nil
					})
			},
			rtok: func() *ext.Token {
				copy := properToken.DeepCopy()
				copy.Status.Hash = ""
				copy.Status.Value = "94084kdlafj43"
				copy.Status.BearerToken = fmt.Sprintf("ext/%s:%s", copy.Name, copy.Status.Value)
				return copy
			}(),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			// assemble and configure a store from mock clients ...
			nsCache := fake.NewMockNonNamespacedCacheInterface[*corev1.Namespace](ctrl)
			nsCache.EXPECT().Get(TokenNamespace).AnyTimes()

			scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
			ucache := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
			tcache := fake.NewMockNonNamespacedCacheInterface[*v3.Token](ctrl)
			ccache := fake.NewMockNonNamespacedCacheInterface[*v3.Cluster](ctrl)
			timer := NewMocktimeHandler(ctrl)
			hasher := NewMockhashHandler(ctrl)
			auth := NewMockauthHandler(ctrl)

			users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
			users.EXPECT().Cache().Return(ucache)

			secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			secrets.EXPECT().Cache().Return(scache)

			store := New(nil, nil, nsCache, secrets, users, tcache, ccache, timer, hasher, auth)
			test.storeSetup(nil, secrets, scache, ucache, tcache, ccache, timer, hasher, auth)

			// inject a modified auth-token-default-ttl-minutes setting
			if test.defaultmin != "" {
				prior := settings.AuthTokenDefaultTTLMinutes.Get()
				assert.NoError(t, settings.AuthTokenDefaultTTLMinutes.Set(test.defaultmin))
				t.Cleanup(func() {
					assert.NoError(t, settings.AuthTokenDefaultTTLMinutes.Set(prior))
				})
			}

			// perform test and validate results
			tok, err := store.create(context.TODO(), test.tok, test.opts)
			if test.err != nil {
				assert.Equal(t, test.err, err)
				assert.Nil(t, tok)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, test.rtok, tok)
			}
		})
	}
}

func TestSystemStoreCreateClusterScoped(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		authorizer authorizer.Authorizer
		cluster    *v3.Cluster
		clusterErr error
		err        string
	}{
		{
			name:       "nil authorizer returns error",
			authorizer: nil,
			cluster:    &v3.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c-m-test"}},
			err:        "authorizer is required for cluster-scoped tokens",
		},
		{
			name:       "cluster not found",
			authorizer: nil,
			clusterErr: apierrors.NewNotFound(GVR.GroupResource(), "c-m-missing"),
			err:        "cluster c-m-missing not found",
		},
		{
			name: "authorizer denies access",
			authorizer: authorizer.AuthorizerFunc(func(_ context.Context, _ authorizer.Attributes) (authorizer.Decision, string, error) {
				return authorizer.DecisionDeny, "denied", nil
			}),
			cluster: &v3.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c-m-test"}},
			err:     "is not allowed to access cluster",
		},
		{
			name: "authorizer allows access",
			authorizer: authorizer.AuthorizerFunc(func(_ context.Context, _ authorizer.Attributes) (authorizer.Decision, string, error) {
				return authorizer.DecisionAllow, "", nil
			}),
			cluster: &v3.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c-m-test"}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctrl := gomock.NewController(t)

			secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
			secrets.EXPECT().Cache().Return(scache)

			users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
			ucache := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
			users.EXPECT().Cache().Return(ucache)

			nsCache := fake.NewMockNonNamespacedCacheInterface[*corev1.Namespace](ctrl)
			nsCache.EXPECT().Get(TokenNamespace).AnyTimes()

			tcache := fake.NewMockNonNamespacedCacheInterface[*v3.Token](ctrl)
			ccache := fake.NewMockNonNamespacedCacheInterface[*v3.Cluster](ctrl)

			timer := NewMocktimeHandler(ctrl)
			hasher := NewMockhashHandler(ctrl)
			auth := NewMockauthHandler(ctrl)

			store := NewSystem(nil, nsCache, secrets, users, tcache, ccache, timer, hasher, auth, test.authorizer)

			ucache.EXPECT().Get("world").Return(&v3.User{Enabled: ptr.To(true)}, nil)

			auth.EXPECT().SessionID(gomock.Any()).Return("session-token", nil)
			tcache.EXPECT().Get("session-token").Return(&v3.Token{
				UserPrincipal: v3.Principal{
					ObjectMeta: metav1.ObjectMeta{Name: "local://world"},
					Provider:   "local",
				},
			}, nil)

			if test.clusterErr != nil {
				ccache.EXPECT().Get("c-m-missing").Return(nil, test.clusterErr)
			} else {
				ccache.EXPECT().Get(test.cluster.Name).Return(test.cluster, nil)
			}

			if test.err == "" {
				hasher.EXPECT().MakeAndHashSecret().Return("secretval", "hashval", nil)
				timer.EXPECT().Now().Return("fake-now")

				secrets.EXPECT().Create(gomock.Any()).Return(&properSecret, nil)
			}

			token := &ext.Token{
				Spec: ext.TokenSpec{
					UserID:      "world",
					ClusterName: "c-m-test",
				},
			}
			if test.clusterErr != nil {
				token.Spec.ClusterName = "c-m-missing"
			}

			userInfo := &mockUser{name: "world"}
			_, err := store.Create(t.Context(), GVR.GroupResource(), token, &metav1.CreateOptions{}, userInfo)

			if test.err != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), test.err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestSystemStoreCreateRejectsIncompleteRequestPrincipal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		principal v3.Principal
	}{
		{
			name:      "empty principal",
			principal: v3.Principal{},
		},
		{
			name:      "missing provider",
			principal: v3.Principal{ObjectMeta: metav1.ObjectMeta{Name: "local://world"}},
		},
		{
			name:      "missing name",
			principal: v3.Principal{Provider: "local"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctrl := gomock.NewController(t)

			// No secret is expected to be created.
			secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
			secrets.EXPECT().Cache().Return(scache)

			users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
			ucache := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
			users.EXPECT().Cache().Return(ucache)

			nsCache := fake.NewMockNonNamespacedCacheInterface[*corev1.Namespace](ctrl)
			tcache := fake.NewMockNonNamespacedCacheInterface[*v3.Token](ctrl)
			ccache := fake.NewMockNonNamespacedCacheInterface[*v3.Cluster](ctrl)

			timer := NewMocktimeHandler(ctrl)
			hasher := NewMockhashHandler(ctrl)
			auth := NewMockauthHandler(ctrl)

			store := NewSystem(nil, nsCache, secrets, users, tcache, ccache, timer, hasher, auth, nil)

			ucache.EXPECT().Get("world").Return(&v3.User{Enabled: ptr.To(true)}, nil)
			auth.EXPECT().SessionID(gomock.Any()).Return("session-token", nil)
			tcache.EXPECT().Get("session-token").Return(&v3.Token{
				UserPrincipal: test.principal,
			}, nil)

			token := &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
				},
			}

			_, err := store.Create(t.Context(), GVR.GroupResource(), token, &metav1.CreateOptions{}, &mockUser{name: "world"})
			require.Error(t, err)
			assert.True(t, apierrors.IsForbidden(err), "expected forbidden, got %v", err)
			assert.Contains(t, err.Error(), "authentication token session-token has no user principal")
		})
	}
}

func TestSystemStoreList(t *testing.T) {
	tests := []struct {
		name       string              // test name
		user       string              // user making request
		isadmin    bool                // flag, user is admin
		session    string              // name of authenticating token
		opts       *metav1.ListOptions // list options
		err        error               // expected op result, error
		toks       *ext.TokenList      // expected op result, token list
		storeSetup func(               // configure store backend clients
			secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList])
	}{
		{
			name: "some arbitrary error",
			user: "",
			opts: &metav1.ListOptions{},
			err:  apierrors.NewInternalError(fmt.Errorf("failed to list tokens: %w", errSomeError)),
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					List(TokenNamespace, gomock.Any()).
					Return(nil, errSomeError)
			},
		},
		{
			name: "ok, empty",
			user: "",
			opts: &metav1.ListOptions{},
			err:  nil,
			toks: &ext.TokenList{Items: []ext.Token{}},
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					List(TokenNamespace, gomock.Any()).
					Return(&corev1.SecretList{}, nil)
			},
		},
		{
			name: "ok, empty, nil options",
			user: "",
			opts: nil,
			err:  nil,
			toks: &ext.TokenList{Items: []ext.Token{}},
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					List(TokenNamespace, gomock.Any()).
					Return(&corev1.SecretList{}, nil)
			},
		},
		{
			name: "ok, not empty, not current",
			user: properUser,
			opts: &metav1.ListOptions{},
			err:  nil,
			toks: &ext.TokenList{
				ListMeta: metav1.ListMeta{
					ResourceVersion:    "1",
					Continue:           "true",
					RemainingItemCount: ptr.To(int64(2)),
				},
				Items: []ext.Token{
					properToken,
				},
			},
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					List(TokenNamespace, gomock.Any()).
					Return(&corev1.SecretList{
						ListMeta: metav1.ListMeta{
							ResourceVersion:    "1",
							Continue:           "true",
							RemainingItemCount: ptr.To(int64(2)),
						},
						Items: []corev1.Secret{
							properSecret,
						},
					}, nil)
			},
		},
		{
			name:    "ok, not empty, current",
			user:    properUser,
			session: "bogus",
			opts:    &metav1.ListOptions{},
			err:     nil,
			toks: &ext.TokenList{
				ListMeta: metav1.ListMeta{
					ResourceVersion:    "",
					Continue:           "",
					RemainingItemCount: nil,
				},
				Items: []ext.Token{
					properTokenCurrent,
				},
			},
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					List(TokenNamespace, gomock.Any()).
					Return(&corev1.SecretList{
						Items: []corev1.Secret{
							properSecret,
						},
					}, nil)
			},
		},
		{
			name: "ok, ignore broken secrets",
			user: properUser,
			opts: &metav1.ListOptions{},
			err:  nil,
			toks: &ext.TokenList{
				ListMeta: metav1.ListMeta{
					ResourceVersion:    "",
					Continue:           "",
					RemainingItemCount: nil,
				},
				Items: []ext.Token{
					properToken,
				},
			},
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					List(TokenNamespace, gomock.Any()).
					Return(&corev1.SecretList{
						Items: []corev1.Secret{
							properSecret,
							badSecret,
						},
					}, nil)
			},
		},
		{
			name: "ok, ignore non-owned results",
			user: "other",
			opts: &metav1.ListOptions{},
			err:  nil,
			toks: &ext.TokenList{Items: []ext.Token{}},
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					List(TokenNamespace, metav1.ListOptions{
						LabelSelector: UserIDLabel + "=other",
					}).Return(&corev1.SecretList{Items: []corev1.Secret{}}, nil)
			},
		},
		{
			// A non-admin selector that pins the owner label to a different
			// value gains a second, conflicting owner requirement when the
			// requesting user's own owner requirement is ANDed on. The combined
			// selector is unsatisfiable, so the backing store matches nothing.
			name: "non-admin selector is scoped to the requesting user",
			user: "alice",
			opts: &metav1.ListOptions{LabelSelector: UserIDLabel + "=otheruser"},
			err:  nil,
			toks: &ext.TokenList{Items: []ext.Token{}},
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					List(TokenNamespace, gomock.Any()).
					DoAndReturn(func(_ string, o metav1.ListOptions) (*corev1.SecretList, error) {
						sel, err := labels.Parse(o.LabelSelector)
						require.NoError(t, err)
						reqs, _ := sel.Requirements()
						var userIDValues []string
						for _, r := range reqs {
							if r.Key() == UserIDLabel {
								userIDValues = append(userIDValues, r.Values().List()...)
							}
						}
						// Both the caller's value and the requesting user's own
						// value are present, so the selector is unsatisfiable
						// rather than reduced to the caller's value alone.
						assert.ElementsMatch(t, []string{"alice", "otheruser"}, userIDValues)
						return &corev1.SecretList{Items: []corev1.Secret{}}, nil
					})
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			// assemble and configure store from mock clients ...
			secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)

			users.EXPECT().Cache().Return(nil)
			secrets.EXPECT().Cache().Return(nil)

			store := NewSystem(nil, nil, secrets, users, nil, nil, nil, nil, nil)
			test.storeSetup(secrets)

			// perform test and validate results
			toks, err := store.list(test.isadmin, test.user, test.session, test.opts)
			if test.err != nil {
				assert.Equal(t, test.err, err)
				assert.Nil(t, toks)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, test.toks, toks)
			}
		})
	}
}

func TestSystemStoreDeleteCollection(t *testing.T) {
	tests := []struct {
		name       string              // test name
		opts       *metav1.ListOptions // list options
		err        error               // expected op result, error
		storeSetup func(               // configure store backend clients
			secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList])
	}{
		{
			name: "some arbitrary error",
			opts: &metav1.ListOptions{},
			err:  apierrors.NewInternalError(fmt.Errorf("failed to delete tokens: %w", errSomeError)),
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					DeleteCollection(TokenNamespace, metav1.DeleteOptions{}, gomock.Any()).
					Return(errSomeError)
			},
		},
		{
			name: "namespace not found error, ignored",
			opts: &metav1.ListOptions{},
			err:  nil,
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					DeleteCollection(TokenNamespace, metav1.DeleteOptions{}, metav1.ListOptions{}).
					Return(apierrors.NewNotFound(GVR.GroupResource(), TokenNamespace))
			},
		},
		{
			name: "empty options",
			opts: &metav1.ListOptions{},
			err:  nil,
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					DeleteCollection(TokenNamespace, metav1.DeleteOptions{}, metav1.ListOptions{}).
					Return(nil)
			},
		},
		{
			name: "nil options",
			opts: nil,
			err:  nil,
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					DeleteCollection(TokenNamespace, metav1.DeleteOptions{}, metav1.ListOptions{}).
					Return(nil)
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			// assemble and configure store from mock clients ...
			secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)

			users.EXPECT().Cache().Return(nil)
			secrets.EXPECT().Cache().Return(nil)

			store := NewSystem(nil, nil, secrets, users, nil, nil, nil, nil, nil)
			test.storeSetup(secrets)

			// perform test and validate results
			err := store.DeleteCollection(test.opts)
			if test.err != nil {
				assert.Equal(t, test.err, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestSystemStoreDelete(t *testing.T) {
	tests := []struct {
		name       string                // test name
		token      string                // name of token to delete
		opts       *metav1.DeleteOptions // delete options
		err        error                 // expected op result, error
		check      func(t *testing.T, err error)
		storeSetup func( // configure store backend clients
			secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList])
	}{
		{
			name:  "secret not found is ok",
			token: "bogus",
			opts:  &metav1.DeleteOptions{},
			err:   apierrors.NewNotFound(GVR.GroupResource(), "bogus"),
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					Delete(TokenNamespace, "bogus", gomock.Any()).
					Return(emptyNotFoundError)

			},
		},
		{
			name:  "secret other error is fail",
			token: "bogus",
			opts:  &metav1.DeleteOptions{},
			err:   apierrors.NewInternalError(errors.New("error accessing backing object for token bogus")),
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					Delete(TokenNamespace, "bogus", gomock.Any()).
					Return(errSomeError)
			},
		},
		{
			name:  "secret deleted is ok",
			token: "bogus",
			opts:  &metav1.DeleteOptions{},
			err:   nil,
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					Delete(TokenNamespace, "bogus", gomock.Any()).
					Return(nil)
			},
		},
		{
			name:  "admission denial on secret keeps its status code",
			token: "bogus",
			opts:  &metav1.DeleteOptions{},
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				denied := apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "bogus",
					errors.New("ValidatingAdmissionPolicy 'block' denied request: blocked"))
				denied.ErrStatus.Reason = metav1.StatusReasonInvalid
				denied.ErrStatus.Code = 422
				denied.ErrStatus.Details.Causes = []metav1.StatusCause{{Message: "ValidatingAdmissionPolicy 'block' denied request: blocked"}}
				secrets.EXPECT().
					Delete(TokenNamespace, "bogus", gomock.Any()).
					Return(denied)
			},
			check: func(t *testing.T, err error) {
				require.True(t, apierrors.IsInvalid(err), "expected 422, got %v", err)
				status, ok := err.(apierrors.APIStatus)
				require.True(t, ok)
				details := status.Status().Details
				require.NotNil(t, details)
				assert.Equal(t, GVR.Group, details.Group)
				assert.Equal(t, GVK.Kind, details.Kind)
				assert.Equal(t, "bogus", details.Name)
				require.Len(t, details.Causes, 1)
				assert.Equal(t, "ValidatingAdmissionPolicy 'block' denied request: blocked", details.Causes[0].Message)
				assert.Contains(t, err.Error(), "ValidatingAdmissionPolicy 'block' denied request: blocked")
				assert.NotContains(t, err.Error(), "secret")
				assert.NotContains(t, err.Error(), "unhandled error code")
			},
		},
		{
			name:  "conflict on secret keeps its status code",
			token: "bogus",
			opts:  &metav1.DeleteOptions{},
			storeSetup: func(secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList]) {
				secrets.EXPECT().
					Delete(TokenNamespace, "bogus", gomock.Any()).
					Return(apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, "bogus", errors.New("uid mismatch")))
			},
			check: func(t *testing.T, err error) {
				require.True(t, apierrors.IsConflict(err), "expected 409, got %v", err)
				assert.NotContains(t, err.Error(), "secret")
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			// assemble and configure store from mock clients ...
			secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)

			users.EXPECT().Cache().Return(nil)
			secrets.EXPECT().Cache().Return(nil)

			store := NewSystem(nil, nil, secrets, users, nil, nil, nil, nil, nil)
			test.storeSetup(secrets)

			// perform test and validate results
			err := store.Delete(test.token, test.opts)
			switch {
			case test.check != nil:
				test.check(t, err)
			case test.err != nil:
				assert.Equal(t, test.err, err)
			default:
				assert.NoError(t, err)
			}
		})
	}
}

func TestAPIStatusOrInternalError(t *testing.T) {
	t.Parallel()

	bad := apierrors.NewBadRequest("malformed")
	assert.Same(t, bad, apiStatusOrInternalError(bad))

	// A wrapped status error must come back unwrapped: the apiserver derives
	// the HTTP code with a type switch and would treat the wrapper as a 500.
	got := apiStatusOrInternalError(fmt.Errorf("validation: %w", bad))
	assert.True(t, apierrors.IsBadRequest(got), "wrapped 400 must stay 400, got %v", got)
	assert.IsType(t, &apierrors.StatusError{}, got)

	// Any APIStatus implementation counts, not only *StatusError, since the
	// apiserver matches on the interface.
	custom := &customStatusError{code: 409}
	assert.Same(t, custom, apiStatusOrInternalError(fmt.Errorf("wrapped: %w", custom)))

	assert.True(t, apierrors.IsInternalError(apiStatusOrInternalError(errors.New("boom"))))
}

type customStatusError struct{ code int32 }

func (e *customStatusError) Error() string { return "custom" }
func (e *customStatusError) Status() metav1.Status {
	return metav1.Status{Status: metav1.StatusFailure, Code: e.code, Reason: metav1.StatusReasonConflict}
}

func TestMapBackingErrorForbiddenCauseReachesMessage(t *testing.T) {
	t.Parallel()

	denied := apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "bogus", errors.New("denied"))
	denied.ErrStatus.Details.Causes = []metav1.StatusCause{{Message: admissionDenialMessage}}

	got := mapBackingError(denied, "bogus")
	require.True(t, apierrors.IsForbidden(got))
	assert.Contains(t, got.Error(), admissionDenialMessage)
	assert.NotContains(t, got.Error(), "secret")
	status, ok := got.(apierrors.APIStatus)
	require.True(t, ok)
	require.Len(t, status.Status().Details.Causes, 1)
	assert.Equal(t, admissionDenialMessage, status.Status().Details.Causes[0].Message)
}

func TestSystemStoreAddLabel(t *testing.T) {
	t.Run("add label", func(t *testing.T) {
		ctrl := gomock.NewController(t)

		// assemble and configure store from mock clients ...
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)

		store := NewSystem(nil, nil, secrets, users, nil, nil, nil, nil, nil)

		patch, err := json.Marshal([]JsonPatch{{
			Op:    "add",
			Path:  "/metadata/labels/cattle.io.oidc-client-placeholder",
			Value: "true",
		}})
		assert.NoError(t, err)
		secrets.EXPECT().Patch("cattle-tokens", "atoken", types.JSONPatchType, patch).
			Return(nil, nil).Times(1)

		err = store.AddLabel("atoken", "cattle.io.oidc-client-placeholder", "true")
		assert.NoError(t, err)
		// note that the main check, that the patch is correct, is done
		// by the test framework itself, as it matches the call, or
		// misses the match
	})

	t.Run("add label with special characters", func(t *testing.T) {
		ctrl := gomock.NewController(t)

		// assemble and configure store from mock clients ...
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)

		store := NewSystem(nil, nil, secrets, users, nil, nil, nil, nil, nil)

		patch, err := json.Marshal([]JsonPatch{{
			Op:    "add",
			Path:  "/metadata/labels/cattle.io~1test",
			Value: "true",
		}})
		assert.NoError(t, err)
		secrets.EXPECT().Patch("cattle-tokens", "atoken", types.JSONPatchType, patch).
			Return(nil, nil).Times(1)

		err = store.AddLabel("atoken", "cattle.io/test", "true")
		assert.NoError(t, err)
		// note that the main check, that the patch is correct, is done
		// by the test framework itself, as it matches the call, or
		// misses the match
	})
}

func TestSystemStoreUpdateLastUsedAt(t *testing.T) {
	t.Run("patch last-used-at, ok", func(t *testing.T) {
		ctrl := gomock.NewController(t)

		// assemble and configure store from mock clients ...
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)

		store := NewSystem(nil, nil, secrets, users, nil, nil, nil, nil, nil)

		var patchData []byte
		secrets.EXPECT().Patch(TokenNamespace, "atoken", types.JSONPatchType, gomock.Any()).
			DoAndReturn(func(space, name string, pt types.PatchType, data []byte, subresources ...any) (*ext.Token, error) {
				patchData = data
				return nil, nil
			}).Times(1)

		now, nerr := time.Parse(time.RFC3339, "2024-12-06T03:02:01Z")
		assert.NoError(t, nerr)

		err := store.UpdateLastUsedAt("atoken", now)
		assert.NoError(t, err)
		require.NotEmpty(t, patchData)
		require.Equal(t,
			`[{"op":"replace","path":"/data/last-used-at","value":"MjAyNC0xMi0wNlQwMzowMjowMVo="}]`,
			string(patchData))
	})

	t.Run("patch last-used-at, error", func(t *testing.T) {
		ctrl := gomock.NewController(t)

		// assemble and configure store from mock clients ...
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)

		users.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Cache().Return(nil)

		store := NewSystem(nil, nil, secrets, users, nil, nil, nil, nil, nil)

		secrets.EXPECT().Patch(TokenNamespace, "atoken", types.JSONPatchType, gomock.Any()).
			Return(nil, fmt.Errorf("some error")).
			Times(1)

		now, _ := time.Parse(time.RFC3339, "2024-12-06T03:00:00")
		err := store.UpdateLastUsedAt("atoken", now)
		assert.Equal(t, fmt.Errorf("some error"), err)
	})
}

func TestSystemStoreUpdateLastActivitySeen(t *testing.T) {
	tokenID := "token-psc9k"
	secretUID := types.UID("cc965dfc-1d39-485c-ab12-40b0adf78d0b")
	tokenUID := types.UID("07306f53-a3df-4608-ae02-d6595a24c17d")

	t.Run("patch last-activity-seen, ok", func(t *testing.T) {
		ctrl := gomock.NewController(t)

		now := time.Now().UTC()
		var patchData []byte

		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		users.EXPECT().Cache().Return(nil)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		secrets.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Patch(TokenNamespace, tokenID, types.JSONPatchType, gomock.Any()).
			DoAndReturn(func(space, name string, pt types.PatchType, data []byte, subresources ...any) (*corev1.Secret, error) {
				patchData = data
				return &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{
						CreationTimestamp: metav1.NewTime(now.Add(-2 * time.Hour)),
						Name:              tokenID,
						Labels: map[string]string{
							UserIDLabel:     properUser,
							SecretKindLabel: SecretKindLabelValue,
						},
						ResourceVersion: "1",
						UID:             secretUID,
					},
					Data: map[string][]byte{
						FieldDescription:      []byte(""),
						FieldEnabled:          []byte("true"),
						FieldHash:             []byte("kla9jkdmj"),
						FieldKind:             []byte(KindSession),
						FieldLastUpdateTime:   []byte(now.Add(-time.Hour).Format(time.RFC3339)),
						FieldPrincipal:        properPrincipalBytes,
						FieldTTL:              []byte("4000"),
						FieldUID:              []byte(tokenUID),
						FieldUserID:           []byte(properUser),
						FieldLastActivitySeen: []byte(now.Add(-10 * time.Minute).Format(time.RFC3339)),
					},
				}, nil
			}).Times(1)

		store := NewSystem(nil, nil, secrets, users, nil, nil, nil, nil, nil)

		token, err := store.UpdateLastActivitySeen(tokenID, now)
		require.NoError(t, err)
		require.NotNil(t, token)

		require.NotEmpty(t, patchData)
		patch := []struct {
			Op    string `json:"op"`
			Path  string `json:"path"`
			Value any    `json:"value"`
		}{}
		require.NoError(t, json.Unmarshal(patchData, &patch))
		require.Len(t, patch, 1)
		assert.Equal(t, "replace", patch[0].Op)
		assert.Equal(t, "/data/last-activity-seen", patch[0].Path)
		assert.Equal(t, base64.StdEncoding.EncodeToString([]byte(now.Format(time.RFC3339))), patch[0].Value)
	})

	t.Run("patch last-activity-seen, error", func(t *testing.T) {
		ctrl := gomock.NewController(t)

		users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
		users.EXPECT().Cache().Return(nil)
		secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
		secrets.EXPECT().Cache().Return(nil)
		secrets.EXPECT().Patch(TokenNamespace, tokenID, types.JSONPatchType, gomock.Any()).
			Return(nil, fmt.Errorf("some error")).
			Times(1)

		store := NewSystem(nil, nil, secrets, users, nil, nil, nil, nil, nil)

		token, err := store.UpdateLastActivitySeen(tokenID, time.Now().UTC())
		require.Error(t, err)
		require.Nil(t, token)
		assert.Contains(t, err.Error(), "some error")
	})
}

func TestSystemStoreUpdate(t *testing.T) {
	tests := []struct {
		name       string                // test name
		fullPerm   bool                  // permission level: full or not
		old        *ext.Token            // token to update, state before changes
		token      *ext.Token            // token to update, with changed fields
		opts       *metav1.UpdateOptions // update options
		rtok       *ext.Token            // expected op result, token
		err        error                 // expected op result, error
		storeSetup func(                 // configure store backend clients
			secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
			scache *fake.MockCacheInterface[*corev1.Secret],
			timer *MocktimeHandler,
			hasher *MockhashHandler,
			auth *MockauthHandler)
	}{
		// Tests comparing inbound token against stored token, and rejecting changes to immutable fields
		{
			name:     "reject user id change",
			fullPerm: true,
			opts:     &metav1.UpdateOptions{},
			old:      &properToken,
			token: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.UserID = "dummy"
				return changed
			}(),
			err: apierrors.NewBadRequest("spec.userID is immutable"),
		},
		{
			name:     "reject principal change",
			fullPerm: true,
			opts:     &metav1.UpdateOptions{},
			old:      &properToken,
			token: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.UserPrincipal.DisplayName = "dummy"
				return changed
			}(),
			err: apierrors.NewBadRequest("spec.userprincipal is immutable"),
		},
		{
			name:     "reject kind change",
			fullPerm: true,
			opts:     &metav1.UpdateOptions{},
			old:      &properToken,
			token: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.Kind = ""
				return changed
			}(),
			err: apierrors.NewBadRequest("spec.kind is immutable"),
		},
		{
			name:     "reject cluster name change",
			fullPerm: true,
			opts:     &metav1.UpdateOptions{},
			old:      &properToken,
			token: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.ClusterName = "foo"
				return changed
			}(),
			err: apierrors.NewBadRequest("spec.clusterName is immutable"),
		},
		// Tests comparing inbound token against stored token, acceptable changes, and other errors
		{
			name:     "accept ttl extension (full permission)",
			fullPerm: true,
			opts:     &metav1.UpdateOptions{},
			old:      &properToken,
			token: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.TTL = 5000
				return changed
			}(),
			rtok: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.TTL = 5000
				changed.Status.LastUpdateTime = "this is a fake now"
				changed.Status.ExpiresAt = "0001-01-01T00:00:05Z"
				return changed
			}(),
			storeSetup: func(
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				// Fake current time
				timer.EXPECT().Now().Return("this is a fake now")

				// Update: Return changed stored token
				secrets.EXPECT().
					Update(gomock.Any()).
					Return(&ttlPlusSecret, nil)
			},
			err: nil,
		},
		{
			name:     "accept ttl reduction (full permission)",
			fullPerm: true,
			opts:     &metav1.UpdateOptions{},
			old:      &properToken,
			token: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.TTL = 3000
				return changed
			}(),
			rtok: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.TTL = 3000
				changed.Status.LastUpdateTime = "this is a fake now"
				changed.Status.ExpiresAt = "0001-01-01T00:00:03Z"
				return changed
			}(),
			storeSetup: func(
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				// Fake current time
				timer.EXPECT().Now().Return("this is a fake now")

				// Update: Return changed stored token
				secrets.EXPECT().
					Update(gomock.Any()).
					Return(&ttlSubSecret, nil)
			},
			err: nil,
		},
		{
			name:     "reject ttl extension (limited permission)",
			fullPerm: false,
			opts:     &metav1.UpdateOptions{},
			old:      &properToken,
			token: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.TTL = 5000
				return changed
			}(),
			err: apierrors.NewBadRequest("forbidden to extend time-to-live"),
		},
		{
			name:     "accept ttl reduction (limited permission)",
			fullPerm: false,
			opts:     &metav1.UpdateOptions{},
			old:      &properToken,
			token: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.TTL = 3000
				return changed
			}(),
			rtok: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.TTL = 3000
				changed.Status.LastUpdateTime = "this is a fake now"
				changed.Status.ExpiresAt = "0001-01-01T00:00:03Z"
				return changed
			}(),
			storeSetup: func(
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				// Fake current time
				timer.EXPECT().Now().Return("this is a fake now")

				// Update: Return changed stored token
				secrets.EXPECT().
					Update(gomock.Any()).
					Return(&ttlSubSecret, nil)
			},
			err: nil,
		},
		{
			name:     "fail to save changes",
			fullPerm: true,
			opts:     &metav1.UpdateOptions{},
			old:      &properToken,
			token: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.TTL = 2000
				return changed
			}(),
			storeSetup: func(
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				// Fake current time
				timer.EXPECT().Now().Return("this is a fake now")

				// Update: Fail
				secrets.EXPECT().
					Update(gomock.Any()).
					Return(nil, errSomeError)
			},
			err: apierrors.NewInternalError(errors.New("error accessing backing object for token bogus")),
		},
		{
			name:     "update conflict keeps its status code",
			fullPerm: true,
			opts:     &metav1.UpdateOptions{},
			old:      &properToken,
			token: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.TTL = 2000
				return changed
			}(),
			storeSetup: func(
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				timer.EXPECT().Now().Return("this is a fake now")

				secrets.EXPECT().
					Update(gomock.Any()).
					Return(nil, apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, "bogus", errors.New("stale")))
			},
			err: apierrors.NewConflict(GVR.GroupResource(), "bogus", errors.New(registry.OptimisticLockErrorMsg)),
		},
		{
			name:     "read back broken data after update",
			fullPerm: true,
			opts:     &metav1.UpdateOptions{},
			old:      &properToken,
			token: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.TTL = 2000
				return changed
			}(),
			storeSetup: func(
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				reduced := properSecret.DeepCopy()
				delete(reduced.Data, "user-id")

				// Fake current time
				timer.EXPECT().Now().Return("this is a fake now")

				// Update: Return broken data (piece missing)
				secrets.EXPECT().
					Update(gomock.Any()).
					Return(reduced, nil)
			},
			err: apierrors.NewInternalError(fmt.Errorf("failed to regenerate token: %w", errUserIDMissing)),
		},
		{
			name:     "ok",
			fullPerm: true,
			opts:     &metav1.UpdateOptions{},
			old:      &properToken,
			token: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.TTL = 2000
				return changed
			}(),
			rtok: func() *ext.Token {
				changed := properToken.DeepCopy()
				changed.Spec.TTL = 2000
				changed.Status.LastUpdateTime = "this is a fake now"
				changed.Status.ExpiresAt = "0001-01-01T00:00:02Z"
				return changed
			}(),
			storeSetup: func(
				secrets *fake.MockControllerInterface[*corev1.Secret, *corev1.SecretList],
				scache *fake.MockCacheInterface[*corev1.Secret],
				timer *MocktimeHandler,
				hasher *MockhashHandler,
				auth *MockauthHandler) {

				// Fake current time
				timer.EXPECT().Now().Return("this is a fake now")

				changed := properSecret.DeepCopy()
				changed.Data["ttl"] = []byte("2000")
				changed.Data["last-update-time"] = []byte("this is a fake now")

				// Update: Return modified data
				secrets.EXPECT().
					Update(gomock.Any()).
					Return(changed, nil)
			},
			err: nil,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			// assemble and configure store from mock clients ...
			secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
			users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)

			users.EXPECT().Cache().Return(nil)
			secrets.EXPECT().Cache().Return(scache)

			timer := NewMocktimeHandler(ctrl)
			hasher := NewMockhashHandler(ctrl)
			auth := NewMockauthHandler(ctrl)

			store := NewSystem(nil, nil, secrets, users, nil, nil, timer, hasher, auth)
			if test.storeSetup != nil {
				test.storeSetup(secrets, scache, timer, hasher, auth)
			}

			// perform test and validate results
			tok, err := store.update("", test.fullPerm, test.old, test.token, test.opts)

			if test.err != nil {
				assert.Equal(t, test.err, err)
				assert.Nil(t, tok)
			} else {
				assert.NoError(t, err)

				// Force equality on the fields update changes on semi-unpredictably on us
				// (ExpiresAt) -- Can we do this better ?
				// rtok.Status.ExpiresAt = test.token.Status.ExpiresAt

				assert.Equal(t, test.rtok, tok)
			}
		})
	}
}

func TestSystemStoreGet(t *testing.T) {
	tests := []struct {
		name       string             // test name
		tokname    string             // name of token to retrieve
		session    string             // name of authenticating token
		opts       *metav1.GetOptions // retrieval options
		err        error              // expected op result, error
		tok        *ext.Token         // expected op result, token
		storeSetup func(              // configure store backend clients
			secrets *fake.MockCacheInterface[*corev1.Secret])
	}{
		{
			name: "backing secret not found",
			storeSetup: func(secrets *fake.MockCacheInterface[*corev1.Secret]) {
				secrets.EXPECT().
					Get(TokenNamespace, "bogus").
					Return(nil, bogusNotFoundError)
			},
			tokname: "bogus",
			opts:    &metav1.GetOptions{},
			err:     bogusNotFoundError,
			tok:     nil,
		},
		{
			name: "some other error",
			storeSetup: func(secrets *fake.MockCacheInterface[*corev1.Secret]) {
				secrets.EXPECT().
					Get(TokenNamespace, "bogus").
					Return(nil, errSomeError)
			},
			tokname: "bogus",
			opts:    &metav1.GetOptions{},
			err:     apierrors.NewInternalError(errors.New("error accessing backing object for token bogus")),
			tok:     nil,
		},
		{
			name: "forbidden secret keeps its status code",
			storeSetup: func(secrets *fake.MockCacheInterface[*corev1.Secret]) {
				secrets.EXPECT().
					Get(TokenNamespace, "bogus").
					Return(nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "bogus", errors.New("denied")))
			},
			tokname: "bogus",
			opts:    &metav1.GetOptions{},
			err:     apierrors.NewForbidden(GVR.GroupResource(), "bogus", errors.New("backing store denied the request")),
			tok:     nil,
		},
		{
			name: "empty secret (not found)",
			storeSetup: func(secrets *fake.MockCacheInterface[*corev1.Secret]) {
				secrets.EXPECT().
					Get(TokenNamespace, "bogus").
					Return(&corev1.Secret{}, nil)
			},
			tokname: "bogus",
			opts:    &metav1.GetOptions{},
			err:     bogusNotFoundError,
			tok:     nil,
		},
		{
			name: "part-filled secret (no enabled)",
			storeSetup: func(secrets *fake.MockCacheInterface[*corev1.Secret]) {
				reduced := properSecret.DeepCopy()
				delete(reduced.Data, FieldEnabled)

				secrets.EXPECT().
					Get(TokenNamespace, "bogus").
					Return(reduced, nil)
			},
			tokname: "bogus",
			opts:    &metav1.GetOptions{},
			err:     apierrors.NewInternalError(fmt.Errorf("failed to extract token %s: %w", "bogus", parseBoolError)),
			tok:     nil,
		},
		{
			name: "part-filled secret (no ttl)",
			storeSetup: func(secrets *fake.MockCacheInterface[*corev1.Secret]) {
				reduced := properSecret.DeepCopy()
				delete(reduced.Data, FieldTTL)

				secrets.EXPECT().
					Get(TokenNamespace, "bogus").
					Return(reduced, nil)
			},
			tokname: "bogus",
			opts:    &metav1.GetOptions{},
			err:     apierrors.NewInternalError(fmt.Errorf("failed to extract token %s: %w", "bogus", parseIntError)),
			tok:     nil,
		},
		{
			name: "part-filled secret (no hash)",
			storeSetup: func(secrets *fake.MockCacheInterface[*corev1.Secret]) {
				reduced := properSecret.DeepCopy()
				delete(reduced.Data, FieldHash)

				secrets.EXPECT().
					Get(TokenNamespace, "bogus").
					Return(reduced, nil)
			},
			tokname: "bogus",
			opts:    &metav1.GetOptions{},
			err:     apierrors.NewInternalError(fmt.Errorf("failed to extract token %s: %w", "bogus", errHashMissing)),
			tok:     nil,
		},
		{
			name: "part-filled secret (no auth provider)",
			storeSetup: func(secrets *fake.MockCacheInterface[*corev1.Secret]) {
				reduced := properSecret.DeepCopy()
				var up ext.TokenPrincipal
				json.Unmarshal(reduced.Data[FieldPrincipal], &up)
				up.Provider = ""
				reduced.Data[FieldPrincipal], _ = json.Marshal(up)

				secrets.EXPECT().
					Get(TokenNamespace, "bogus").
					Return(reduced, nil)
			},
			tokname: "bogus",
			opts:    &metav1.GetOptions{},
			err:     apierrors.NewInternalError(fmt.Errorf("failed to extract token %s: %w", "bogus", errAuthProviderMissing)),
			tok:     nil,
		},
		{
			name: "part-filled secret (no last update)",
			storeSetup: func(secrets *fake.MockCacheInterface[*corev1.Secret]) {

				reduced := properSecret.DeepCopy()
				delete(reduced.Data, FieldLastUpdateTime)

				secrets.EXPECT().
					Get(TokenNamespace, "bogus").
					Return(reduced, nil)
			},
			tokname: "bogus",
			opts:    &metav1.GetOptions{},
			err:     apierrors.NewInternalError(fmt.Errorf("failed to extract token %s: %w", "bogus", errLastUpdateMissing)),
			tok:     nil,
		},
		{
			name: "part-filled secret (no principal id)",
			storeSetup: func(secrets *fake.MockCacheInterface[*corev1.Secret]) {
				reduced := properSecret.DeepCopy()
				var up ext.TokenPrincipal
				json.Unmarshal(reduced.Data[FieldPrincipal], &up)
				up.Name = ""
				reduced.Data[FieldPrincipal], _ = json.Marshal(up)

				secrets.EXPECT().
					Get(TokenNamespace, "bogus").
					Return(reduced, nil)
			},
			tokname: "bogus",
			opts:    &metav1.GetOptions{},
			err:     apierrors.NewInternalError(fmt.Errorf("failed to extract token %s: %w", "bogus", errPrincipalIDMissing)),
			tok:     nil,
		},
		{
			name: "part-filled secret (no kube id)",
			storeSetup: func(secrets *fake.MockCacheInterface[*corev1.Secret]) {
				reduced := properSecret.DeepCopy()
				delete(reduced.Data, FieldUID)

				secrets.EXPECT().
					Get(TokenNamespace, "bogus").
					Return(reduced, nil)
			},
			tokname: "bogus",
			opts:    &metav1.GetOptions{},
			err:     apierrors.NewInternalError(fmt.Errorf("failed to extract token %s: %w", "bogus", errKubeIDMissing)),
			tok:     nil,
		},
		{
			name: "filled secret",
			storeSetup: func(secrets *fake.MockCacheInterface[*corev1.Secret]) {
				secrets.EXPECT().
					Get(TokenNamespace, "bogus").
					Return(&properSecret, nil)
			},
			tokname: "bogus",
			opts:    &metav1.GetOptions{},
			err:     nil,
			tok: &ext.Token{
				TypeMeta: metav1.TypeMeta{
					Kind:       "Token",
					APIVersion: "ext.cattle.io/v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:   "bogus",
					UID:    types.UID("2905498-kafld-lkad"),
					Labels: map[string]string{UserIDLabel: properUser},
				},
				Spec: ext.TokenSpec{
					UserID:        properUser,
					Description:   "",
					TTL:           4000,
					Enabled:       ptr.To(false),
					Kind:          "session",
					UserPrincipal: properPrincipal,
				},
				Status: ext.TokenStatus{
					Value: "",
					// SystemStore.Get is an internal accessor, not the public
					// get verb (that is Store.Get, which strips the hash). It
					// intentionally returns the stored hash for internal
					// verification callers.
					Hash:           "kla9jkdmj",
					Expired:        true,
					ExpiresAt:      "0001-01-01T00:00:04Z",
					LastUpdateTime: "13:00:05",
				},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			// assemble and configure store from mock clients ...
			secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
			users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)

			users.EXPECT().Cache().Return(nil)
			secrets.EXPECT().Cache().Return(scache)

			store := NewSystem(nil, nil, secrets, users, nil, nil, nil, nil, nil)
			test.storeSetup(scache)

			// perform test and validate results
			tok, err := store.Get(test.tokname, test.session, test.opts)
			if test.err != nil {
				assert.Equal(t, test.err, err)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, test.tok, tok)
		})
	}
}

type mockUser struct {
	name string
}

func (u *mockUser) GetName() string {
	return u.name
}

func (u *mockUser) GetUID() string {
	return ""
}

func (u *mockUser) GetGroups() []string {
	return []string{}
}

func (u *mockUser) GetExtra() map[string][]string {
	return map[string][]string{}
}

func NewWatcherFor(e ...watch.Event) *mockWatch {
	ch := make(chan watch.Event, len(e))
	for _, ev := range e {
		ch <- ev
	}
	return &mockWatch{
		ch: ch,
	}
}

type mockWatch struct {
	ch chan watch.Event
}

func (w *mockWatch) Done() {
	close(w.ch)
}

func (w *mockWatch) ResultChan() <-chan watch.Event {
	return w.ch
}

func (w *mockWatch) Stop() {}

func TestSystemStoreListForConfig(t *testing.T) {
	t.Parallel()

	newSecret := func(name, principalID string) *corev1.Secret {
		principalBytes, _ := json.Marshal(ext.TokenPrincipal{
			Name:     principalID,
			Provider: "github",
		})
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: name,
				Labels: map[string]string{
					UserIDLabel:     name + "-user",
					SecretKindLabel: SecretKindLabelValue,
				},
				UID: types.UID(name + "-uid"),
			},
			Data: map[string][]byte{
				FieldDescription:    []byte(""),
				FieldEnabled:        []byte("true"),
				FieldHash:           []byte("somehash"),
				FieldKind:           []byte(KindSession),
				FieldLastUpdateTime: []byte("14:00:00"),
				FieldPrincipal:      principalBytes,
				FieldTTL:            []byte("5000"),
				FieldUID:            []byte(name + "-kube-uid"),
				FieldUserID:         []byte(name + "-user"),
			},
		}
	}

	// Both configs have the provider type github.
	githubSecret := newSecret("token-github", "github_user://1")
	githubEUSecret := newSecret("token-github-eu", "github-eu_user://2")

	tests := []struct {
		name       string
		configName string
		err        error
		wantTokens []string
		storeSetup func(scache *fake.MockCacheInterface[*corev1.Secret])
	}{
		{
			name:       "cache error propagates",
			configName: "github",
			err:        apierrors.NewInternalError(fmt.Errorf("failed to list tokens for auth config github: %w", errSomeError)),
			storeSetup: func(scache *fake.MockCacheInterface[*corev1.Secret]) {
				scache.EXPECT().
					List(TokenNamespace, gomock.Any()).
					Return(nil, errSomeError)
			},
		},
		{
			name:       "empty result",
			configName: "github",
			storeSetup: func(scache *fake.MockCacheInterface[*corev1.Secret]) {
				scache.EXPECT().
					List(TokenNamespace, gomock.Any()).
					Return(nil, nil)
			},
		},
		{
			name:       "returns only the default config's tokens",
			configName: "github",
			wantTokens: []string{"token-github"},
			storeSetup: func(scache *fake.MockCacheInterface[*corev1.Secret]) {
				scache.EXPECT().
					List(TokenNamespace, gomock.Any()).
					Return([]*corev1.Secret{githubSecret, githubEUSecret}, nil)
			},
		},
		{
			name:       "returns only the named config's tokens",
			configName: "github-eu",
			wantTokens: []string{"token-github-eu"},
			storeSetup: func(scache *fake.MockCacheInterface[*corev1.Secret]) {
				scache.EXPECT().
					List(TokenNamespace, gomock.Any()).
					Return([]*corev1.Secret{githubSecret, githubEUSecret}, nil)
			},
		},
		{
			name:       "does not match by provider type",
			configName: "somebody",
			storeSetup: func(scache *fake.MockCacheInterface[*corev1.Secret]) {
				scache.EXPECT().
					List(TokenNamespace, gomock.Any()).
					// properSecret has the provider somebody but an
					// unparseable principal ID.
					Return([]*corev1.Secret{&properSecret, githubSecret}, nil)
			},
		},
		{
			name:       "skips broken secrets",
			configName: "github",
			wantTokens: []string{"token-github"},
			storeSetup: func(scache *fake.MockCacheInterface[*corev1.Secret]) {
				scache.EXPECT().
					List(TokenNamespace, gomock.Any()).
					Return([]*corev1.Secret{githubSecret, &badSecret}, nil)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctrl := gomock.NewController(t)
			secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
			users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)

			users.EXPECT().Cache().Return(nil)
			secrets.EXPECT().Cache().Return(scache)

			store := NewSystem(nil, nil, secrets, users, nil, nil, nil, nil, nil)
			tt.storeSetup(scache)

			toks, err := store.ListForConfig(tt.configName)
			if tt.err != nil {
				assert.Equal(t, tt.err, err)
				assert.Nil(t, toks)
				return
			}

			require.NoError(t, err)
			var names []string
			for _, tok := range toks.Items {
				names = append(names, tok.Name)
			}
			assert.ElementsMatch(t, tt.wantTokens, names)
		})
	}
}

// setTTLSettings sets the token and session TTL settings, in minutes, for the duration of the test.
func setTTLSettings(t *testing.T, maxMinutes, defaultMinutes, sessionMinutes string) {
	t.Helper()

	for setting, value := range map[*settings.Setting]string{
		&settings.AuthTokenMaxTTLMinutes:     maxMinutes,
		&settings.AuthTokenDefaultTTLMinutes: defaultMinutes,
		&settings.AuthUserSessionTTLMinutes:  sessionMinutes,
	} {
		prior := setting.Get()
		require.NoError(t, setting.Set(value))
		t.Cleanup(func() {
			assert.NoError(t, setting.Set(prior))
		})
	}
}

// setKubeconfigTTLSettings sets the kubeconfig TTL settings, in minutes, for the duration of the test.
func setKubeconfigTTLSettings(t *testing.T, maxMinutes, defaultMinutes string) {
	t.Helper()

	for setting, value := range map[*settings.Setting]string{
		&settings.KubeconfigMaxTokenTTLMinutes:     maxMinutes,
		&settings.KubeconfigDefaultTokenTTLMinutes: defaultMinutes,
	} {
		prior := setting.Get()
		require.NoError(t, setting.Set(value))
		t.Cleanup(func() {
			assert.NoError(t, setting.Set(prior))
		})
	}
}

func TestTTLLimits(t *testing.T) {
	const (
		hour  = int64(time.Hour / time.Millisecond)
		day   = 24 * hour
		never = int64(-1)
	)

	tests := []struct {
		name                     string
		kind                     string
		maxMinutes               string
		defaultMinutes           string
		sessionMinutes           string
		kubeconfigMaxMinutes     string
		kubeconfigDefaultMinutes string
		wantDefault              int64
		wantMax                  int64
	}{
		{
			name:        "session",
			kind:        KindSession,
			wantDefault: 16 * hour,
			wantMax:     16 * hour,
		},
		{
			name:           "session, no session ttl limit",
			kind:           KindSession,
			sessionMinutes: "0",
			wantDefault:    never,
			wantMax:        never,
		},
		{
			name:        "session ignores the token max",
			kind:        KindSession,
			maxMinutes:  "60",
			wantDefault: 16 * hour,
			wantMax:     16 * hour,
		},
		{
			name:        "derived",
			kind:        "",
			wantDefault: 90 * day,
			wantMax:     90 * day,
		},
		{
			name:           "derived, default below the max",
			kind:           "",
			defaultMinutes: "43200",
			wantDefault:    30 * day,
			wantMax:        90 * day,
		},
		{
			name:           "derived, default above the max",
			kind:           "",
			defaultMinutes: "144000",
			wantDefault:    90 * day,
			wantMax:        90 * day,
		},
		{
			name:           "derived, default 0",
			kind:           "",
			defaultMinutes: "0",
			wantDefault:    90 * day,
			wantMax:        90 * day,
		},
		{
			name:           "derived, no max",
			kind:           "",
			maxMinutes:     "0",
			defaultMinutes: "43200",
			wantDefault:    30 * day,
			wantMax:        never,
		},
		{
			name:           "derived, no max, default 0",
			kind:           "",
			maxMinutes:     "0",
			defaultMinutes: "0",
			wantDefault:    never,
			wantMax:        never,
		},
		{
			name:        "derived, negative max",
			kind:        "",
			maxMinutes:  "-5",
			wantDefault: 90 * day,
			wantMax:     never,
		},
		{
			name:        "kubeconfig",
			kind:        KindKubeconfig,
			wantDefault: 30 * day,
			wantMax:     90 * day,
		},
		{
			name:           "kubeconfig ignores the token default",
			kind:           KindKubeconfig,
			defaultMinutes: "1440",
			wantDefault:    30 * day,
			wantMax:        90 * day,
		},
		{
			name:                 "kubeconfig, kubeconfig max above the max",
			kind:                 KindKubeconfig,
			kubeconfigMaxMinutes: "259200",
			wantDefault:          30 * day,
			wantMax:              90 * day,
		},
		{
			name:                     "kubeconfig, kubeconfig max below the max",
			kind:                     KindKubeconfig,
			kubeconfigMaxMinutes:     "28800",
			kubeconfigDefaultMinutes: "86400",
			wantDefault:              20 * day,
			wantMax:                  20 * day,
		},
		{
			name:                     "kubeconfig, default above the max",
			kind:                     KindKubeconfig,
			kubeconfigMaxMinutes:     "259200",
			kubeconfigDefaultMinutes: "259200",
			wantDefault:              90 * day,
			wantMax:                  90 * day,
		},
		{
			name:                 "kubeconfig, no kubeconfig max",
			kind:                 KindKubeconfig,
			kubeconfigMaxMinutes: "0",
			wantDefault:          30 * day,
			wantMax:              90 * day,
		},
		{
			name:                 "kubeconfig, no max",
			kind:                 KindKubeconfig,
			maxMinutes:           "0",
			kubeconfigMaxMinutes: "86400",
			wantDefault:          30 * day,
			wantMax:              60 * day,
		},
		{
			name:                     "kubeconfig, both kubeconfig settings 0",
			kind:                     KindKubeconfig,
			kubeconfigMaxMinutes:     "0",
			kubeconfigDefaultMinutes: "0",
			wantDefault:              90 * day,
			wantMax:                  90 * day,
		},
		{
			name:                     "kubeconfig, no max at any level",
			kind:                     KindKubeconfig,
			maxMinutes:               "0",
			kubeconfigMaxMinutes:     "0",
			kubeconfigDefaultMinutes: "0",
			wantDefault:              never,
			wantMax:                  never,
		},
		{
			name:           "derived, no max, default above the hard limit is capped to it",
			kind:           "",
			maxMinutes:     "0",
			defaultMinutes: "6000000", // about 11.4 years
			wantDefault:    MaxTTL,
			wantMax:        never,
		},
		{
			name:           "derived, max above the hard limit, default above the hard limit is capped to it",
			kind:           "",
			maxMinutes:     "7000000",
			defaultMinutes: "6000000",
			wantDefault:    MaxTTL,
			wantMax:        MaxTTL, // a finite max is capped to the hard limit
		},
		{
			name:                     "kubeconfig, no max, default above the hard limit is capped to it",
			kind:                     KindKubeconfig,
			maxMinutes:               "0",
			kubeconfigMaxMinutes:     "0",
			kubeconfigDefaultMinutes: "6000000",
			wantDefault:              MaxTTL,
			wantMax:                  never,
		},
		{
			// time.ParseDuration fails above about 292 years (153 million minutes).
			name:           "derived, default above the range of time.Duration is capped",
			kind:           "",
			maxMinutes:     "0",
			defaultMinutes: "200000000",
			wantDefault:    MaxTTL,
			wantMax:        never,
		},
		{
			name:           "session, above the hard limit is not capped",
			kind:           KindSession,
			sessionMinutes: "6000000", // about 11.4 years
			wantDefault:    6000000 * int64(time.Minute/time.Millisecond),
			wantMax:        6000000 * int64(time.Minute/time.Millisecond),
		},
		{
			name:           "derived, no max, never expiring default is kept",
			kind:           "",
			maxMinutes:     "0",
			defaultMinutes: "-1",
			wantDefault:    -int64(time.Minute / time.Millisecond),
			wantMax:        never,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			orDefault := func(value, fallback string) string {
				if value == "" {
					return fallback
				}
				return value
			}
			setTTLSettings(t,
				orDefault(test.maxMinutes, "129600"),
				orDefault(test.defaultMinutes, "129600"),
				orDefault(test.sessionMinutes, "960"))
			setKubeconfigTTLSettings(t,
				orDefault(test.kubeconfigMaxMinutes, "129600"),
				orDefault(test.kubeconfigDefaultMinutes, "43200"))

			defaultTTL, maxTTL, err := TTLLimits(test.kind)
			require.NoError(t, err)
			assert.Equal(t, test.wantDefault, defaultTTL, "default")
			assert.Equal(t, test.wantMax, maxTTL, "max")
		})
	}
}

func TestTTLLimitsInvalidSetting(t *testing.T) {
	setTTLSettings(t, "90d", "129600", "960")

	_, _, err := TTLLimits("")
	assert.ErrorContains(t, err, "auth-token-max-ttl-minutes")
}

func TestToSecretTTL(t *testing.T) {
	const (
		hour  = int64(time.Hour / time.Millisecond)
		day   = 24 * hour
		never = int64(-1)
	)

	tests := []struct {
		name                 string
		kind                 string
		ttl                  int64
		maxMinutes           string
		sessionMinutes       string
		kubeconfigMaxMinutes string
		want                 int64
	}{
		{
			name: "session, default",
			kind: KindSession,
			want: 16 * hour,
		},
		{
			name: "session, shorter than the session ttl",
			kind: KindSession,
			ttl:  hour,
			want: hour,
		},
		{
			name: "session, longer than the session ttl",
			kind: KindSession,
			ttl:  30 * day,
			want: 16 * hour,
		},
		{
			name: "session, never expires",
			kind: KindSession,
			ttl:  never,
			want: 16 * hour,
		},
		{
			name:           "session, no session ttl limit",
			kind:           KindSession,
			sessionMinutes: "0",
			want:           never,
		},
		{
			name:       "session, never expires, no max",
			kind:       KindSession,
			ttl:        never,
			maxMinutes: "0",
			want:       16 * hour,
		},
		{
			name:       "session, default, no max",
			kind:       KindSession,
			maxMinutes: "0",
			want:       16 * hour,
		},
		{
			name: "derived, default",
			kind: "",
			want: 90 * day,
		},
		{
			name:       "derived, never expires, no max",
			kind:       "",
			ttl:        never,
			maxMinutes: "0",
			want:       never,
		},
		{
			name: "derived, longer than the session ttl",
			kind: "",
			ttl:  30 * day,
			want: 30 * day,
		},
		{
			name: "derived, longer than the max",
			kind: "",
			ttl:  100 * day,
			want: 90 * day,
		},
		{
			name: "kubeconfig, default",
			kind: KindKubeconfig,
			want: 30 * day,
		},
		{
			name:                 "kubeconfig, kubeconfig max above the max",
			kind:                 KindKubeconfig,
			ttl:                  150 * day,
			kubeconfigMaxMinutes: "259200", // 180 days
			want:                 90 * day,
		},
		{
			name:                 "kubeconfig, kubeconfig max below the max",
			kind:                 KindKubeconfig,
			ttl:                  60 * day,
			kubeconfigMaxMinutes: "28800", // 20 days
			want:                 20 * day,
		},
		{
			name:       "kubeconfig, never expires, no max, kubeconfig max",
			kind:       KindKubeconfig,
			ttl:        never,
			maxMinutes: "0",
			want:       90 * day,
		},
		{
			name:                 "kubeconfig, never expires, no max at either level",
			kind:                 KindKubeconfig,
			ttl:                  never,
			maxMinutes:           "0",
			kubeconfigMaxMinutes: "0",
			want:                 never,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			maxMinutes := "129600"
			if test.maxMinutes != "" {
				maxMinutes = test.maxMinutes
			}
			sessionMinutes := "960"
			if test.sessionMinutes != "" {
				sessionMinutes = test.sessionMinutes
			}
			kubeconfigMaxMinutes := "129600"
			if test.kubeconfigMaxMinutes != "" {
				kubeconfigMaxMinutes = test.kubeconfigMaxMinutes
			}
			setTTLSettings(t, maxMinutes, "129600", sessionMinutes)
			setKubeconfigTTLSettings(t, kubeconfigMaxMinutes, "43200")

			token := &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
					Kind:   test.kind,
					TTL:    test.ttl,
				},
			}

			secret, err := toSecret(token)
			require.NoError(t, err)

			assert.Equal(t, test.want, token.Spec.TTL)
			assert.Equal(t, strconv.FormatInt(test.want, 10), secret.StringData[FieldTTL])
		})
	}
}

func TestSystemStoreUpdateTTL(t *testing.T) {
	const (
		hour = int64(time.Hour / time.Millisecond)
		day  = 24 * hour
	)

	tests := []struct {
		name   string
		kind   string
		oldTTL int64
		ttl    int64
		want   int64
	}{
		{
			name:   "session, default is the session ttl",
			kind:   KindSession,
			oldTTL: 16 * hour,
			ttl:    0,
			want:   16 * hour,
		},
		{
			name:   "session, longer ttl is limited to the session ttl",
			kind:   KindSession,
			oldTTL: 90 * day,
			ttl:    90 * day,
			want:   16 * hour,
		},
		{
			name:   "session, shorter ttl is kept",
			kind:   KindSession,
			oldTTL: 16 * hour,
			ttl:    hour,
			want:   hour,
		},
		{
			name:   "kubeconfig, default is capped to the kubeconfig max",
			kind:   KindKubeconfig,
			oldTTL: 30 * day,
			ttl:    0,
			want:   20 * day,
		},
		{
			name:   "kubeconfig, longer ttl is limited to the kubeconfig max",
			kind:   KindKubeconfig,
			oldTTL: 90 * day,
			ttl:    90 * day,
			want:   20 * day,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setTTLSettings(t, "129600", "129600", "960")
			setKubeconfigTTLSettings(t, "28800", "43200") // 20 days, 30 days

			ctrl := gomock.NewController(t)

			secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
			users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)

			users.EXPECT().Cache().Return(nil)
			secrets.EXPECT().Cache().Return(scache)

			timer := NewMocktimeHandler(ctrl)
			timer.EXPECT().Now().Return("this is a fake now")

			secrets.EXPECT().Update(gomock.Any()).
				DoAndReturn(func(secret *corev1.Secret) (*corev1.Secret, error) {
					assert.Equal(t, strconv.FormatInt(test.want, 10), secret.StringData[FieldTTL])
					return &properSecret, nil
				})

			store := NewSystem(nil, nil, secrets, users, nil, nil, timer, NewMockhashHandler(ctrl), NewMockauthHandler(ctrl))

			old := properToken.DeepCopy()
			old.Spec.Kind = test.kind
			old.Spec.TTL = test.oldTTL
			token := old.DeepCopy()
			token.Spec.TTL = test.ttl

			_, err := store.update("", false, old, token, &metav1.UpdateOptions{})
			require.NoError(t, err)
		})
	}
}

func TestSystemStoreUpdateTTLAboveMax(t *testing.T) {
	const day = int64(24 * time.Hour / time.Millisecond)

	tests := []struct {
		name       string
		maxMinutes string // "0" (no max) when empty
		oldTTL     int64
		ttl        int64
		wantStored int64
		wantErr    bool
	}{
		{
			// only enabled changes, but ingest clamps both TTLs to the max.
			name:       "unchanged never-expiring ttl, max above the hard limit",
			maxMinutes: "7000000", // about 13.3 years
			oldTTL:     -1,
			ttl:        -1,
			wantStored: MaxTTL,
		},
		{
			name:       "unchanged ttl above the hard limit, max above the hard limit",
			maxMinutes: "7000000",
			oldTTL:     10_000_000_000_000,
			ttl:        10_000_000_000_000,
			wantStored: MaxTTL,
		},
		{
			name:    "changed ttl above the hard limit is rejected",
			oldTTL:  30 * day,
			ttl:     MaxTTL + 1,
			wantErr: true,
		},
		{
			name:       "changed ttl at the hard limit is kept",
			oldTTL:     30 * day,
			ttl:        MaxTTL,
			wantStored: MaxTTL,
		},
		{
			// A token stored before the limit existed can still be updated, e.g. disabled.
			name:       "unchanged ttl above the hard limit is kept",
			oldTTL:     10_000_000_000_000,
			ttl:        10_000_000_000_000,
			wantStored: 10_000_000_000_000,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			maxMinutes := test.maxMinutes
			if maxMinutes == "" {
				maxMinutes = "0"
			}
			setTTLSettings(t, maxMinutes, "129600", "960")

			ctrl := gomock.NewController(t)

			secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
			users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)

			users.EXPECT().Cache().Return(nil)
			secrets.EXPECT().Cache().Return(scache)

			timer := NewMocktimeHandler(ctrl)
			timer.EXPECT().Now().Return("this is a fake now")

			if !test.wantErr {
				secrets.EXPECT().Update(gomock.Any()).
					DoAndReturn(func(secret *corev1.Secret) (*corev1.Secret, error) {
						assert.Equal(t, strconv.FormatInt(test.wantStored, 10), secret.StringData[FieldTTL])
						return &properSecret, nil
					})
			}

			store := NewSystem(nil, nil, secrets, users, nil, nil, timer, NewMockhashHandler(ctrl), NewMockauthHandler(ctrl))

			old := properToken.DeepCopy()
			old.Spec.Kind = "" // derived, limited by auth-token-max-ttl-minutes
			old.Spec.TTL = test.oldTTL
			token := old.DeepCopy()
			token.Spec.TTL = test.ttl

			_, err := store.update("", true, old, token, &metav1.UpdateOptions{})
			if test.wantErr {
				require.Error(t, err)
				assert.True(t, apierrors.IsBadRequest(err), "expected a bad request, got %v", err)
				assert.ErrorContains(t, err, ErrTTLExceedsMax.Error())
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestSystemStoreCreateDryRun(t *testing.T) {
	const (
		hour = int64(time.Hour / time.Millisecond)
		day  = 24 * hour
	)

	tests := []struct {
		name       string
		kind       string
		maxMinutes string
		ttl        int64
		want       int64
		wantErr    bool
	}{
		{
			name: "default",
			want: 90 * day,
		},
		{
			name:       "no max, at the hard limit",
			maxMinutes: "0",
			ttl:        MaxTTL,
			want:       MaxTTL,
		},
		{
			name:       "no max, above the hard limit",
			maxMinutes: "0",
			ttl:        MaxTTL + 1,
			wantErr:    true,
		},
		{
			name:       "no max, above the range of time.Duration",
			maxMinutes: "0",
			ttl:        10_000_000_000_000, // about 317 years
			wantErr:    true,
		},
		{
			name:       "no max, never expires",
			maxMinutes: "0",
			ttl:        -1,
			want:       -1,
		},
		{
			// never expires is clamped to the max, which is above the hard limit.
			name:       "max above the hard limit, never expires",
			maxMinutes: "7000000", // about 13.3 years
			ttl:        -1,
			want:       MaxTTL,
		},
		{
			name: "longer than the max",
			ttl:  100 * day,
			want: 90 * day,
		},
		{
			name: "session, default",
			kind: KindSession,
			want: 16 * hour,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			maxMinutes := test.maxMinutes
			if maxMinutes == "" {
				maxMinutes = "129600"
			}
			setTTLSettings(t, maxMinutes, "129600", "960")

			ctrl := gomock.NewController(t)

			// No secret is created on a dry run.
			secrets := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
			scache := fake.NewMockCacheInterface[*corev1.Secret](ctrl)
			secrets.EXPECT().Cache().Return(scache)
			if !test.wantErr {
				// The TTL is checked before the name is.
				scache.EXPECT().Get(TokenNamespace, gomock.Any()).
					Return(nil, apierrors.NewNotFound(GVR.GroupResource(), "token"))
			}

			users := fake.NewMockNonNamespacedControllerInterface[*v3.User, *v3.UserList](ctrl)
			ucache := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
			users.EXPECT().Cache().Return(ucache)
			ucache.EXPECT().Get("world").Return(&v3.User{Enabled: ptr.To(true)}, nil)

			tcache := fake.NewMockNonNamespacedCacheInterface[*v3.Token](ctrl)
			tcache.EXPECT().Get("session-token").Return(&v3.Token{
				UserPrincipal: v3.Principal{
					ObjectMeta: metav1.ObjectMeta{Name: "local://world"},
					Provider:   "local",
				},
			}, nil)

			auth := NewMockauthHandler(ctrl)
			auth.EXPECT().SessionID(gomock.Any()).Return("session-token", nil)

			hasher := NewMockhashHandler(ctrl)
			hasher.EXPECT().MakeAndHashSecret().Return("secretval", "hashval", nil)

			timer := NewMocktimeHandler(ctrl)
			timer.EXPECT().Now().Return("fake-now")

			store := NewSystem(nil, nil, secrets, users, tcache, nil, timer, hasher, auth)

			token := &ext.Token{
				Spec: ext.TokenSpec{
					UserID: "world",
					Kind:   test.kind,
					TTL:    test.ttl,
				},
			}

			opts := &metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}
			created, err := store.Create(t.Context(), GVR.GroupResource(), token, opts, &mockUser{name: "world"})
			if test.wantErr {
				require.Error(t, err)
				assert.True(t, apierrors.IsBadRequest(err), "expected a bad request, got %v", err)
				assert.ErrorContains(t, err, ErrTTLExceedsMax.Error())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.want, created.Spec.TTL)
			assert.Empty(t, created.Status.Hash)
		})
	}
}
