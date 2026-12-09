package kubeconfig

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/auth/accessor"
	"github.com/rancher/rancher/pkg/auth/providers/common"
	"github.com/rancher/rancher/pkg/auth/tokens"
	exttokens "github.com/rancher/rancher/pkg/ext/stores/tokens"
	"github.com/rancher/rancher/pkg/settings"
	v1 "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/rancher/wrangler/v3/pkg/randomtoken"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apimachinery/pkg/watch"
	k8suser "k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/apiserver/pkg/storage/names"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/kubernetes/pkg/printers"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/structured-merge-diff/v6/fieldpath"
)

var (
	adminID = "user-2p7w6"
	adminSA = "system:admin"
	userID  = "u-w7drc"
)

var commonAuthorizer = authorizer.AuthorizerFunc(func(ctx context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
	switch a.GetUser().GetName() {
	case adminSA, adminID:
		return authorizer.DecisionAllow, "", nil
	default:
		return authorizer.DecisionDeny, "", nil
	}
})

// allowAllAuthorizer lets every request through, for tests that are about
// something other than authorization.
var allowAllAuthorizer = authorizer.AuthorizerFunc(func(ctx context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
	return authorizer.DecisionAllow, "", nil
})

// userContext returns a request context for the named user. A non-empty tokenID
// is attached as the token the request was authenticated with.
func userContext(name, tokenID string) context.Context {
	info := &k8suser.DefaultInfo{Name: name}
	if tokenID != "" {
		info.Extra = map[string][]string{common.ExtraRequestTokenID: {tokenID}}
	}

	return request.WithUser(context.Background(), info)
}

type fakeTokenManager struct {
	sharedTokenKeys  []string
	clusterTokenKeys []string
	createTokenFunc  func(ctx context.Context, token *ext.Token, userInfo k8suser.Info) (*ext.Token, error)
}

func (f *fakeTokenManager) CreateToken(ctx context.Context, token *ext.Token, userInfo k8suser.Info) (*ext.Token, error) {
	if f.createTokenFunc != nil {
		return f.createTokenFunc(ctx, token, userInfo)
	}
	return f.generate(token)
}

func (f *fakeTokenManager) generate(token *ext.Token) (*ext.Token, error) {
	key, err := randomtoken.Generate()
	if err != nil {
		return nil, err
	}
	name := names.SimpleNameGenerator.GenerateName("token-")
	result := token.DeepCopy()
	result.Name = name
	result.UID = uuid.NewUUID()
	result.Status.BearerToken = "ext/" + name + ":" + key
	if token.Spec.ClusterName != "" {
		f.clusterTokenKeys = append(f.clusterTokenKeys, result.Status.BearerToken)
	} else {
		f.sharedTokenKeys = append(f.sharedTokenKeys, result.Status.BearerToken)
	}
	return result, nil
}

type fakeTokenStore struct {
	fetchFunc     func(tokenID string) (accessor.TokenAccessor, error)
	getSecretFunc func(name string, options *metav1.GetOptions, useCache bool) (*corev1.Secret, error)
	deleteFunc    func(name string, options *metav1.DeleteOptions) error
}

func (f *fakeTokenStore) Fetch(tokenID string) (accessor.TokenAccessor, error) {
	if f.fetchFunc != nil {
		return f.fetchFunc(tokenID)
	}
	return nil, apierrors.NewNotFound(gvr.GroupResource(), tokenID)
}

func (f *fakeTokenStore) GetSecret(name string, options *metav1.GetOptions, useCache bool) (*corev1.Secret, error) {
	if f.getSecretFunc != nil {
		return f.getSecretFunc(name, options, useCache)
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			UID:  uuid.NewUUID(),
		},
	}, nil
}

func (f *fakeTokenStore) Delete(name string, options *metav1.DeleteOptions) error {
	if f.deleteFunc != nil {
		return f.deleteFunc(name, options)
	}
	return nil
}

func TestIsUnique(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		ids    []string
		unique bool
	}{
		{
			name:   "unique IDs",
			ids:    []string{"id1", "id2", "id3"},
			unique: true,
		},
		{
			name: "duplicate IDs",
			ids:  []string{"id1", "id2", "id1"},
		},
		{
			name:   "empty list",
			ids:    []string{},
			unique: true,
		},
		{
			name:   "single ID",
			ids:    []string{"id1"},
			unique: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.unique, isUnique(tt.ids))
		})
	}
}
func TestStoreNew(t *testing.T) {
	t.Parallel()

	store := &Store{}
	obj := store.New()
	require.NotNil(t, obj)
	assert.IsType(t, &ext.Kubeconfig{}, obj)
}

func TestStoreNewList(t *testing.T) {
	store := &Store{}
	obj := store.NewList()
	require.NotNil(t, obj)
	require.IsType(t, &ext.KubeconfigList{}, obj)

	list := obj.(*ext.KubeconfigList)
	assert.Nil(t, list.Items)
}

func TestStoreGetSingularName(t *testing.T) {
	store := &Store{}
	assert.Equal(t, Singular, store.GetSingularName())
}

func TestStoreNamespaceScoped(t *testing.T) {
	store := &Store{}
	assert.False(t, store.NamespaceScoped())
}

func TestStoreGroupVersionKind(t *testing.T) {
	store := &Store{}
	assert.Equal(t, Kind, store.GroupVersionKind(ext.SchemeGroupVersion).Kind)
}

func TestStoreUserFrom(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	existingUserID := "user-2p7w6"
	userCache := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
	userCache.EXPECT().Get(gomock.Any()).DoAndReturn(func(name string) (*v3.User, error) {
		switch name {
		case existingUserID:
			return &v3.User{}, nil
		case "error":
			return nil, fmt.Errorf("some error")
		default:
			return nil, apierrors.NewNotFound(gvr.GroupResource(), name)
		}
	}).AnyTimes()

	store := &Store{
		authorizer: commonAuthorizer,
		userCache:  userCache,
	}

	t.Run("valid authenticated user", func(t *testing.T) {
		t.Parallel()

		userInfo, _, _, err := store.userFrom(request.WithUser(context.Background(), &k8suser.DefaultInfo{
			Name: existingUserID,
		}), "get")
		require.NoError(t, err)
		assert.NotNil(t, userInfo)
		assert.Equal(t, existingUserID, userInfo.GetName())
	})

	t.Run("no user info", func(t *testing.T) {
		t.Parallel()

		userInfo, _, _, err := store.userFrom(context.Background(), "get")
		require.Error(t, err)
		assert.Nil(t, userInfo)
	})

	t.Run("admin service account", func(t *testing.T) {
		t.Parallel()

		_, isAdmin, isRancherUser, err := store.userFrom(request.WithUser(context.Background(), &k8suser.DefaultInfo{
			Name: "system:admin",
		}), "get")
		require.NoError(t, err)
		assert.True(t, isAdmin)
		assert.False(t, isRancherUser)
	})

	t.Run("user not found", func(t *testing.T) {
		t.Parallel()

		_, isAdmin, isRancherUser, err := store.userFrom(request.WithUser(context.Background(), &k8suser.DefaultInfo{
			Name: "non-existent",
		}), "get")
		require.NoError(t, err)
		assert.False(t, isAdmin)
		assert.False(t, isRancherUser)
	})

	t.Run("error retrieving user", func(t *testing.T) {
		t.Parallel()

		_, _, _, err := store.userFrom(request.WithUser(context.Background(), &k8suser.DefaultInfo{
			Name: "error",
		}), "get")
		require.Error(t, err)
	})
}

func TestUserFromAdminScoping(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	userCache := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
	userCache.EXPECT().Get(gomock.Any()).Return(nil, apierrors.NewNotFound(gvr.GroupResource(), "")).AnyTimes()

	ctxSomeUser := request.WithUser(context.Background(), &k8suser.DefaultInfo{
		Name: userID,
	})

	t.Run("star resource grants admin", func(t *testing.T) {
		t.Parallel()

		starAuthorizer := authorizer.AuthorizerFunc(func(_ context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
			if a.GetResource() == "*" {
				return authorizer.DecisionAllow, "", nil
			}
			return authorizer.DecisionDeny, "", nil
		})
		s := &Store{authorizer: starAuthorizer, userCache: userCache}
		_, isAdmin, _, err := s.userFrom(ctxSomeUser, "get")
		require.NoError(t, err)
		assert.True(t, isAdmin)
	})

	t.Run("kubeconfigs resource does not grant admin", func(t *testing.T) {
		t.Parallel()

		// Simulates the built-in User/User Base GlobalRoles, which grant all verbs
		// on ext.cattle.io/kubeconfigs. This must never result in isAdmin=true, or
		// every default Rancher user would bypass per-user scoping.
		kcAuthorizer := authorizer.AuthorizerFunc(func(_ context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
			if a.GetResource() == ext.KubeconfigResourceName && a.GetAPIGroup() == gvr.Group {
				return authorizer.DecisionAllow, "", nil
			}
			return authorizer.DecisionDeny, "", nil
		})
		s := &Store{authorizer: kcAuthorizer, userCache: userCache}
		_, isAdmin, _, err := s.userFrom(ctxSomeUser, "get")
		require.NoError(t, err)
		assert.False(t, isAdmin)
	})

	t.Run("deny everything results in no admin and no error", func(t *testing.T) {
		t.Parallel()

		denyAuthorizer := authorizer.AuthorizerFunc(func(_ context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
			return authorizer.DecisionDeny, "", nil
		})
		s := &Store{authorizer: denyAuthorizer, userCache: userCache}
		_, isAdmin, _, err := s.userFrom(ctxSomeUser, "get")
		require.NoError(t, err)
		assert.False(t, isAdmin)
	})
}

func TestStoreCreate(t *testing.T) {
	authTokenID := "token-nh98r"
	serverURL := "https://rancher.example.com"
	getServerURL := func() string { return serverURL }
	downstream1 := "c-m-tbgzfbgf"
	downstream2 := "c-m-bxn2p7w6" // ACE enabled.

	_, rancherCACert, err := generateCAKeyAndCert()
	require.NoError(t, err)
	_, localCACert, err := generateCAKeyAndCert()
	require.NoError(t, err)
	_, downstream1CACert, err := generateCAKeyAndCert()
	require.NoError(t, err)
	_, downstream2CACert, err := generateCAKeyAndCert()
	require.NoError(t, err)

	localCluster := &v3.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "local"},
		Spec:       v3.ClusterSpec{DisplayName: "local"},
		Status:     v3.ClusterStatus{CACert: base64.StdEncoding.EncodeToString([]byte(localCACert))},
	}
	downstream1Cluster := &v3.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: downstream1},
		Spec:       v3.ClusterSpec{DisplayName: "downstream1"},
		Status:     v3.ClusterStatus{CACert: base64.StdEncoding.EncodeToString([]byte(downstream1CACert))},
	}
	downstream2Cluster := &v3.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: downstream2},
		Spec: v3.ClusterSpec{
			DisplayName: "downstream2",
			ClusterSpecBase: v3.ClusterSpecBase{
				LocalClusterAuthEndpoint: v3.LocalClusterAuthEndpoint{
					Enabled: true,
				},
			},
		},
		Status: v3.ClusterStatus{CACert: base64.StdEncoding.EncodeToString([]byte(downstream2CACert))},
	}

	ctrl := gomock.NewController(t)
	userCache := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
	userCache.EXPECT().Get(gomock.Any()).DoAndReturn(func(name string) (*v3.User, error) {
		switch name {
		case userID, adminID:
			return &v3.User{}, nil
		case "error":
			return nil, fmt.Errorf("some error")
		default:
			return nil, apierrors.NewNotFound(gvr.GroupResource(), name)
		}
	}).AnyTimes()

	tokenStore := &fakeTokenStore{
		fetchFunc: func(tokenID string) (accessor.TokenAccessor, error) {
			switch tokenID {
			case authTokenID:
				return &v3.Token{
					ObjectMeta:    metav1.ObjectMeta{Name: tokenID},
					UserID:        userID,
					UserPrincipal: v3.Principal{ObjectMeta: metav1.ObjectMeta{Name: "local://" + userID}, Provider: "local"},
				}, nil
			default:
				return nil, apierrors.NewNotFound(gvr.GroupResource(), tokenID)
			}
		},
	}

	clusterCache := fake.NewMockNonNamespacedCacheInterface[*v3.Cluster](ctrl)
	clusterCache.EXPECT().Get(gomock.Any()).DoAndReturn(func(name string) (*v3.Cluster, error) {
		switch name {
		case "local":
			return localCluster.DeepCopy(), nil
		case downstream1:
			return downstream1Cluster.DeepCopy(), nil
		case downstream2:
			return downstream2Cluster.DeepCopy(), nil
		default:
			return nil, apierrors.NewNotFound(gvr.GroupResource(), name)
		}
	}).AnyTimes()
	clusterCache.EXPECT().List(labels.Everything()).DoAndReturn(func(selector labels.Selector) ([]*v3.Cluster, error) {
		return []*v3.Cluster{
			localCluster.DeepCopy(),
			downstream1Cluster.DeepCopy(),
			downstream2Cluster.DeepCopy(),
		}, nil
	}).AnyTimes()

	nodeCache := fake.NewMockCacheInterface[*v3.Node](ctrl)
	nodeCache.EXPECT().List(gomock.Any(), labels.Everything()).DoAndReturn(func(namespace string, selector labels.Selector) ([]*v3.Node, error) {
		switch namespace {
		case downstream1:
			return nil, nil
		case downstream2:
			return []*v3.Node{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "cp"},
					Spec: v3.NodeSpec{
						RequestedHostname: "cp",
						ControlPlane:      true,
					},
					Status: v3.NodeStatus{
						InternalNodeStatus: corev1.NodeStatus{
							Addresses: []corev1.NodeAddress{
								{Type: corev1.NodeExternalIP, Address: "172.20.0.3"},
							},
							Conditions: []corev1.NodeCondition{
								{
									Type:   corev1.NodeReady,
									Status: corev1.ConditionTrue,
								},
							},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "worker"},
					Spec:       v3.NodeSpec{RequestedHostname: "worker"},
					Status: v3.NodeStatus{
						InternalNodeStatus: corev1.NodeStatus{
							Addresses: []corev1.NodeAddress{
								{Type: corev1.NodeExternalIP, Address: "172.20.0.4"},
							},
						},
					},
				},
			}, nil
		default:
			require.Fail(t, "unexpected call")
			return nil, nil
		}
	}).AnyTimes()

	nsCache := fake.NewMockNonNamespacedCacheInterface[*corev1.Namespace](ctrl)
	nsCache.EXPECT().Get(namespace).AnyTimes()

	defaultTTLSeconds := int64(43200)
	getDefaultTTL := func() (*int64, error) {
		millis := defaultTTLSeconds * 1000
		return &millis, nil
	}
	maxTTLSeconds := int64(41760)
	getMaxTTL := func() (int64, error) {
		millis := maxTTLSeconds * 1000
		return millis, nil
	}
	shouldGenerateToken := func() bool { return true }
	shouldPreferRancherProxy := func() bool { return false }
	options := &metav1.CreateOptions{}
	tokenManager := &fakeTokenManager{}

	// newStore builds a store on the fixtures above, with authorization allowing
	// everything. The three arguments are what the subtests below vary most; each
	// opts function gets to change anything else.
	newStore := func(configMapClient v1.ConfigMapClient, tokenStore tokenFetcher, tokenMgr tokenCreator, opts ...func(*Store)) *Store {
		store := &Store{
			mcmEnabled:               true,
			authorizer:               allowAllAuthorizer,
			nsCache:                  nsCache,
			configMapClient:          configMapClient,
			userCache:                userCache,
			tokenStore:               tokenStore,
			clusterCache:             clusterCache,
			nodeCache:                nodeCache,
			tokenMgr:                 tokenMgr,
			getCACert:                func() string { return rancherCACert },
			getDefaultTTL:            getDefaultTTL,
			getMaxTTL:                getMaxTTL,
			getServerURL:             getServerURL,
			shouldGenerateToken:      shouldGenerateToken,
			shouldExecGetToken:       func() bool { return false },
			shouldPreferRancherProxy: shouldPreferRancherProxy,
		}
		for _, opt := range opts {
			opt(store)
		}

		return store
	}

	t.Run("user creates a kubeconfig", func(t *testing.T) {
		var configMap *corev1.ConfigMap
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			require.Equal(t, namePrefix, obj.GenerateName)

			configMap = obj.DeepCopy()
			loc, err := time.LoadLocation("Europe/London") // This is to ensure we don't use html encoding e.g. "+01:00" -> "&#43;01:00"
			require.NoError(t, err)
			configMap.CreationTimestamp = metav1.NewTime(time.Now().In(loc))
			configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
			return configMap, nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			return configMap, nil
		}).Times(1)

		var createdTokens []*ext.Token
		tokenManager := &fakeTokenManager{}
		tokenManager.createTokenFunc = func(ctx context.Context, token *ext.Token, userInfo k8suser.Info) (*ext.Token, error) {
			createdTokens = append(createdTokens, token.DeepCopy())
			return tokenManager.generate(token)
		}

		store := newStore(configMapClient, tokenStore, tokenManager)

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:       []string{downstream1, downstream2},
				CurrentContext: downstream1,
			},
		}
		var createValidationCalled bool
		createValidation := func(ctx context.Context, obj runtime.Object) error {
			createValidationCalled = true
			return nil
		}

		obj, err := store.Create(ctx, kubeconfig, createValidation, options)
		require.NoError(t, err)
		assert.NotNil(t, obj)
		assert.IsType(t, &ext.Kubeconfig{}, obj)

		assert.True(t, createValidationCalled)

		created := obj.(*ext.Kubeconfig)
		assert.NotEmpty(t, created.Name)
		assert.Empty(t, created.Namespace) // Kubeconfig is a cluster scoped resource.
		assert.Equal(t, maxTTLSeconds, created.Spec.TTL)
		assert.Equal(t, kubeconfig.Spec.Description, created.Spec.Description)
		assert.NotEmpty(t, created.Spec.CurrentContext)
		assert.Equal(t, kubeconfig.Spec.Clusters, created.Spec.Clusters)

		require.NotNil(t, configMap)
		assert.Equal(t, created.Name, configMap.Name) // Check against the created Kubeconfig instance.
		assert.Equal(t, namespace, configMap.Namespace)
		require.NotNil(t, configMap.Labels)
		assert.Equal(t, userID, configMap.Labels[UserIDLabel])
		assert.Equal(t, KindLabelValue, configMap.Labels[KindLabel])
		require.NotNil(t, configMap.Annotations)
		assert.NotEmpty(t, configMap.Annotations[UIDAnnotation])
		require.NotNil(t, configMap.Data)
		assert.Equal(t, strconv.FormatInt(maxTTLSeconds, 10), configMap.Data[TTLField])
		assert.Equal(t, kubeconfig.Spec.Description, configMap.Data[DescriptionField])
		assert.Equal(t, created.Spec.CurrentContext, configMap.Data[CurrentContextField]) // Check against the created Kubeconfig instance.
		clustersValue, err := json.Marshal(kubeconfig.Spec.Clusters)
		require.NoError(t, err)
		assert.Equal(t, string(clustersValue), configMap.Data[ClustersField])

		require.NotNil(t, created.Status)
		assert.NotEmpty(t, created.Status.Value)
		assert.Equal(t, StatusSummaryComplete, created.Status.Summary)
		require.Len(t, created.Status.Conditions, 2)
		require.Len(t, created.Status.Tokens, 2)

		scanner := bufio.NewScanner(strings.NewReader(created.Status.Value))
		var lines int
		for scanner.Scan() && lines < 4 {
			line := scanner.Text()

			switch lines {
			case 0:
				assert.Equal(t, "# Generated by Rancher", line)
			case 1:
				assert.Equal(t, "# name: "+created.Name, line)
			case 2:
				assert.Equal(t, "# createdTimestamp: "+configMap.CreationTimestamp.Time.Format(time.RFC3339), line)
			case 3:
				assert.Equal(t, "# ttl: "+strconv.FormatInt(maxTTLSeconds, 10), line)
			default:
			}
			lines++
		}
		require.NoError(t, scanner.Err())

		config, err := clientcmd.Load([]byte(created.Status.Value))
		require.NoError(t, err)
		require.Len(t, config.Clusters, 4)
		assert.Equal(t, serverURL, config.Clusters[defaultClusterName].Server)
		assert.Equal(t, rancherCACert, string(config.Clusters[defaultClusterName].CertificateAuthorityData))
		assert.Equal(t, fmt.Sprintf("%s/k8s/clusters/%s", serverURL, downstream1), config.Clusters["downstream1"].Server)
		assert.Equal(t, fmt.Sprintf("%s/k8s/clusters/%s", serverURL, downstream2), config.Clusters["downstream2"].Server)
		assert.Equal(t, "https://172.20.0.3:6443", config.Clusters["downstream2-cp"].Server)
		assert.Equal(t, downstream2CACert, string(config.Clusters["downstream2-cp"].CertificateAuthorityData))

		require.Len(t, config.Contexts, 4)
		assert.Equal(t, defaultClusterName, config.Contexts[defaultClusterName].Cluster)
		assert.Equal(t, defaultClusterName, config.Contexts[defaultClusterName].AuthInfo)
		assert.Equal(t, "downstream1", config.Contexts["downstream1"].Cluster)
		assert.Equal(t, defaultClusterName, config.Contexts["downstream1"].AuthInfo)
		assert.Equal(t, "downstream2", config.Contexts["downstream2"].Cluster)
		assert.Equal(t, "downstream2", config.Contexts["downstream2"].AuthInfo)
		assert.Equal(t, "downstream2-cp", config.Contexts["downstream2-cp"].Cluster)
		assert.Equal(t, "downstream2", config.Contexts["downstream2-cp"].AuthInfo)

		require.Len(t, config.AuthInfos, 2)
		require.Len(t, tokenManager.sharedTokenKeys, 1)
		assert.Equal(t, tokenManager.sharedTokenKeys[0], config.AuthInfos[defaultClusterName].Token)
		require.Len(t, tokenManager.clusterTokenKeys, 1)
		assert.Equal(t, tokenManager.clusterTokenKeys[0], config.AuthInfos["downstream2"].Token)

		require.Len(t, createdTokens, 2)
		for _, tok := range createdTokens {
			assert.Equal(t, created.Name, tok.Labels["authn.management.cattle.io/kubeconfig-id"])
		}

		assert.Equal(t, "downstream1", config.CurrentContext)
	})
	t.Run("no cluster specified", func(t *testing.T) {
		var configMap *corev1.ConfigMap
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			require.Equal(t, namePrefix, obj.GenerateName)

			configMap = obj.DeepCopy()
			configMap.CreationTimestamp = metav1.Now()
			configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
			return configMap, nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			return configMap, nil
		}).Times(1)

		tokenManager := &fakeTokenManager{} // Subtest specific instance.

		store := &Store{
			mcmEnabled:               true,
			authorizer:               commonAuthorizer,
			nsCache:                  nsCache,
			configMapClient:          configMapClient,
			userCache:                userCache,
			tokenStore:               tokenStore,
			clusterCache:             clusterCache,
			tokenMgr:                 tokenManager,
			getCACert:                func() string { return "" },
			getDefaultTTL:            getDefaultTTL,
			getMaxTTL:                getMaxTTL,
			getServerURL:             getServerURL,
			shouldGenerateToken:      shouldGenerateToken,
			shouldExecGetToken:       func() bool { return false },
			shouldPreferRancherProxy: shouldPreferRancherProxy,
		}

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Description: "Test Kubeconfig",
			},
		}
		var createValidationCalled bool
		createValidation := func(ctx context.Context, obj runtime.Object) error {
			createValidationCalled = true
			return nil
		}

		obj, err := store.Create(ctx, kubeconfig, createValidation, options)
		require.NoError(t, err)
		assert.NotNil(t, obj)
		assert.IsType(t, &ext.Kubeconfig{}, obj)

		assert.True(t, createValidationCalled)

		created := obj.(*ext.Kubeconfig)
		assert.NotEmpty(t, created.Name)
		assert.Empty(t, created.Namespace) // Kubeconfig is a cluster scoped resource.
		assert.Equal(t, maxTTLSeconds, created.Spec.TTL)
		assert.Equal(t, kubeconfig.Spec.Description, created.Spec.Description)
		assert.Empty(t, kubeconfig.Spec.CurrentContext)
		assert.Len(t, created.Spec.Clusters, 0)

		require.NotNil(t, configMap)
		assert.Equal(t, created.Name, configMap.Name) // Check against the created Kubeconfig instance.
		assert.Equal(t, namespace, configMap.Namespace)
		require.NotNil(t, configMap.Labels)
		assert.Equal(t, userID, configMap.Labels[UserIDLabel])
		assert.Equal(t, KindLabelValue, configMap.Labels[KindLabel])
		require.NotNil(t, configMap.Annotations)
		assert.NotEmpty(t, configMap.Annotations[UIDAnnotation])
		require.NotNil(t, configMap.Data)
		assert.Equal(t, strconv.FormatInt(maxTTLSeconds, 10), configMap.Data[TTLField])
		assert.Equal(t, kubeconfig.Spec.Description, configMap.Data[DescriptionField])
		assert.Equal(t, created.Spec.CurrentContext, configMap.Data[CurrentContextField]) // Check against the created Kubeconfig instance.
		assert.Empty(t, configMap.Data[ClustersField])

		require.NotNil(t, created.Status)
		assert.NotEmpty(t, created.Status.Value)
		assert.Equal(t, StatusSummaryComplete, created.Status.Summary)
		require.Len(t, created.Status.Conditions, 1)
		require.Len(t, created.Status.Tokens, 1)

		config, err := clientcmd.Load([]byte(created.Status.Value))
		require.NoError(t, err)
		require.Len(t, config.Clusters, 1)
		assert.Equal(t, serverURL, config.Clusters["rancher"].Server)
		assert.Empty(t, config.Clusters["rancher"].CertificateAuthorityData)

		require.Len(t, config.Contexts, 1)
		assert.Equal(t, "rancher", config.Contexts["rancher"].Cluster)
		assert.Equal(t, "rancher", config.Contexts["rancher"].AuthInfo)

		require.Len(t, config.AuthInfos, 1)
		require.Len(t, tokenManager.sharedTokenKeys, 1)
		assert.Equal(t, tokenManager.sharedTokenKeys[0], config.AuthInfos["rancher"].Token)
		require.Len(t, tokenManager.clusterTokenKeys, 0)

		assert.Equal(t, "rancher", config.CurrentContext)
	})
	t.Run("dry run", func(t *testing.T) {
		tokenManager := &fakeTokenManager{} // Subtest specific instance.

		store := &Store{
			mcmEnabled:               true,
			authorizer:               commonAuthorizer,
			userCache:                userCache,
			tokenStore:               tokenStore,
			clusterCache:             clusterCache,
			nodeCache:                nodeCache,
			tokenMgr:                 tokenManager,
			getCACert:                func() string { return "" },
			getDefaultTTL:            getDefaultTTL,
			getMaxTTL:                getMaxTTL,
			getServerURL:             getServerURL,
			shouldGenerateToken:      shouldGenerateToken,
			shouldExecGetToken:       func() bool { return false },
			shouldPreferRancherProxy: shouldPreferRancherProxy,
		}

		ctx := userContext(adminID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:       []string{downstream1, downstream2},
				CurrentContext: downstream1,
				Description:    "Test Kubeconfig",
			},
		}
		var createValidationCalled bool
		createValidation := func(ctx context.Context, obj runtime.Object) error {
			createValidationCalled = true
			return nil
		}

		options := &metav1.CreateOptions{
			DryRun: []string{"All"},
		}

		obj, err := store.Create(ctx, kubeconfig, createValidation, options)
		require.NoError(t, err)
		assert.NotNil(t, obj)
		assert.IsType(t, &ext.Kubeconfig{}, obj)

		assert.True(t, createValidationCalled)

		created := obj.(*ext.Kubeconfig)
		assert.NotEmpty(t, created.Name)
		assert.Empty(t, created.Namespace) // Kubeconfig is a cluster scoped resource.
		assert.Equal(t, maxTTLSeconds, created.Spec.TTL)
		assert.Equal(t, kubeconfig.Spec.Description, created.Spec.Description)
		assert.Equal(t, downstream1, kubeconfig.Spec.CurrentContext)
		require.Len(t, created.Spec.Clusters, 2)
		assert.Equal(t, downstream1, created.Spec.Clusters[0])
		assert.Equal(t, downstream2, created.Spec.Clusters[1])

		require.NotNil(t, created.Status)
		assert.NotEmpty(t, created.Status.Value)
		assert.Equal(t, StatusSummaryComplete, created.Status.Summary)
		require.Len(t, created.Status.Conditions, 0) // No tokens created.
		require.Len(t, created.Status.Tokens, 0)     // No tokens created.

		config, err := clientcmd.Load([]byte(created.Status.Value))
		require.NoError(t, err)
		require.Len(t, config.Clusters, 4)
		assert.Equal(t, serverURL, config.Clusters["rancher"].Server)
		assert.Equal(t, fmt.Sprintf("%s/k8s/clusters/%s", serverURL, downstream1), config.Clusters["downstream1"].Server)
		assert.Equal(t, fmt.Sprintf("%s/k8s/clusters/%s", serverURL, downstream2), config.Clusters["downstream2"].Server)
		assert.Equal(t, "https://172.20.0.3:6443", config.Clusters["downstream2-cp"].Server)

		require.Len(t, config.Contexts, 4)
		assert.Equal(t, defaultClusterName, config.Contexts[defaultClusterName].Cluster)
		assert.Equal(t, defaultClusterName, config.Contexts[defaultClusterName].AuthInfo)
		assert.Equal(t, "downstream1", config.Contexts["downstream1"].Cluster)
		assert.Equal(t, defaultClusterName, config.Contexts["downstream1"].AuthInfo)
		assert.Equal(t, "downstream2", config.Contexts["downstream2"].Cluster)
		assert.Equal(t, "downstream2", config.Contexts["downstream2"].AuthInfo)
		assert.Equal(t, "downstream2-cp", config.Contexts["downstream2-cp"].Cluster)
		assert.Equal(t, "downstream2", config.Contexts["downstream2-cp"].AuthInfo)

		require.Len(t, config.AuthInfos, 2)
		require.Len(t, tokenManager.sharedTokenKeys, 0)
		assert.Equal(t, "", config.AuthInfos[defaultClusterName].Token)
		require.Len(t, tokenManager.clusterTokenKeys, 0)
		assert.Equal(t, "", config.AuthInfos["downstream2"].Token)

		rancherExec := config.AuthInfos[defaultClusterName].Exec
		require.NotNil(t, rancherExec)
		assert.Equal(t, "client.authentication.k8s.io/v1beta1", rancherExec.APIVersion)
		assert.Equal(t, "rancher", rancherExec.Command)
		assert.Contains(t, rancherExec.Args, "--server=rancher.example.com")

		downstream2Exec := config.AuthInfos["downstream2"].Exec
		require.NotNil(t, downstream2Exec)
		assert.Equal(t, "rancher", downstream2Exec.Command)
		assert.Contains(t, downstream2Exec.Args, "--server=rancher.example.com")
		assert.Contains(t, downstream2Exec.Args, "--cluster="+downstream2)

		assert.Equal(t, "downstream1", config.CurrentContext)
	})
	t.Run("token generation disabled", func(t *testing.T) {
		var configMap *corev1.ConfigMap
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			configMap.CreationTimestamp = metav1.Now()
			configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
			return configMap, nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			return configMap, nil
		}).Times(1)

		tokenManager := &fakeTokenManager{}

		store := &Store{
			mcmEnabled:               true,
			authorizer:               allowAllAuthorizer,
			nsCache:                  nsCache,
			configMapClient:          configMapClient,
			userCache:                userCache,
			tokenStore:               tokenStore,
			clusterCache:             clusterCache,
			nodeCache:                nodeCache,
			tokenMgr:                 tokenManager,
			getCACert:                func() string { return rancherCACert },
			getDefaultTTL:            getDefaultTTL,
			getMaxTTL:                getMaxTTL,
			getServerURL:             getServerURL,
			shouldGenerateToken:      func() bool { return false },
			shouldExecGetToken:       func() bool { return false },
			shouldPreferRancherProxy: shouldPreferRancherProxy,
		}

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:       []string{downstream1, downstream2},
				CurrentContext: downstream1,
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.NoError(t, err)
		require.IsType(t, &ext.Kubeconfig{}, obj)

		created := obj.(*ext.Kubeconfig)
		config, err := clientcmd.Load([]byte(created.Status.Value))
		require.NoError(t, err)

		require.Len(t, config.AuthInfos, 2)
		assert.Empty(t, tokenManager.sharedTokenKeys)
		assert.Empty(t, tokenManager.clusterTokenKeys)

		rancherExec := config.AuthInfos[defaultClusterName].Exec
		require.NotNil(t, rancherExec, "exec credential block should be present when token generation is disabled")
		assert.Equal(t, "rancher", rancherExec.Command)
		assert.Contains(t, rancherExec.Args, "--server=rancher.example.com")
		assert.Contains(t, rancherExec.Args, "--user="+defaultClusterName)

		downstream2Exec := config.AuthInfos["downstream2"].Exec
		require.NotNil(t, downstream2Exec)
		assert.Equal(t, "rancher", downstream2Exec.Command)
		assert.Contains(t, downstream2Exec.Args, "--server=rancher.example.com")
		assert.Contains(t, downstream2Exec.Args, "--user=downstream2")
		assert.Contains(t, downstream2Exec.Args, "--cluster="+downstream2)
	})
	t.Run("exec command with the get-token setting", func(t *testing.T) {
		newTokenStore := func(token accessor.TokenAccessor) tokenFetcher {
			return &fakeTokenStore{
				fetchFunc: func(tokenID string) (accessor.TokenAccessor, error) {
					if tokenID != authTokenID {
						return nil, apierrors.NewNotFound(gvr.GroupResource(), tokenID)
					}
					return token, nil
				},
			}
		}
		githubToken := newTokenStore(&v3.Token{
			ObjectMeta:    metav1.ObjectMeta{Name: authTokenID},
			UserID:        "u-tokenuser", // The user id must come from the request user, not the token.
			UserPrincipal: v3.Principal{ObjectMeta: metav1.ObjectMeta{Name: "github_user://12345"}, Provider: "github"},
		})
		githubEUToken := newTokenStore(&v3.Token{
			ObjectMeta:    metav1.ObjectMeta{Name: authTokenID},
			UserID:        "u-tokenuser",
			UserPrincipal: v3.Principal{ObjectMeta: metav1.ObjectMeta{Name: "github-eu_user://12345"}, Provider: "github"},
		})
		noPrincipalToken := newTokenStore(&v3.Token{
			ObjectMeta: metav1.ObjectMeta{Name: authTokenID},
			UserID:     "u-tokenuser",
		})
		openldapEUExtToken := newTokenStore(&ext.Token{
			ObjectMeta: metav1.ObjectMeta{Name: authTokenID},
			Spec: ext.TokenSpec{
				UserID:        "u-tokenuser",
				UserPrincipal: ext.TokenPrincipal{Name: "openldap-eu_user://cn=user", Provider: "openldap"},
			},
		})
		openldapExtToken := newTokenStore(&ext.Token{
			ObjectMeta: metav1.ObjectMeta{Name: authTokenID},
			Spec: ext.TokenSpec{
				UserID:        "u-tokenuser",
				UserPrincipal: ext.TokenPrincipal{Name: "openldap_user://cn=user", Provider: "openldap"},
			},
		})

		server := "--server=rancher.example.com"
		getToken := func(args ...string) []string {
			return append([]string{"auth", "get-token", server}, args...)
		}

		tests := []struct {
			name           string
			execGetToken   bool
			generateToken  bool
			dryRun         bool
			excludeDefault bool
			tokenStore     tokenFetcher

			wantTokens      bool
			wantRancherArgs []string
			wantACEArgs     []string
		}{
			{
				name:            "token command with setting off",
				tokenStore:      githubToken,
				wantRancherArgs: []string{"token", server, "--user=" + defaultClusterName},
				wantACEArgs:     []string{"token", server, "--user=downstream2", "--cluster=" + downstream2},
			},
			{
				name:            "get-token command",
				execGetToken:    true,
				tokenStore:      githubToken,
				wantRancherArgs: getToken("--user-id="+userID, "--auth-provider=github"),
				wantACEArgs:     getToken("--cluster="+downstream2, "--user-id="+userID, "--auth-provider=github"),
			},
			{
				name:            "get-token command without default entry",
				execGetToken:    true,
				excludeDefault:  true,
				tokenStore:      githubToken,
				wantRancherArgs: getToken("--user-id="+userID, "--auth-provider=github"),
				wantACEArgs:     getToken("--cluster="+downstream2, "--user-id="+userID, "--auth-provider=github"),
			},
			{
				name:            "get-token command with ext request token",
				execGetToken:    true,
				tokenStore:      openldapExtToken,
				wantRancherArgs: getToken("--user-id="+userID, "--auth-provider=openldap"),
				wantACEArgs:     getToken("--cluster="+downstream2, "--user-id="+userID, "--auth-provider=openldap"),
			},
			{
				name:            "get-token command with token from a non-default auth config",
				execGetToken:    true,
				tokenStore:      githubEUToken,
				wantRancherArgs: getToken("--user-id="+userID, "--auth-provider=github-eu"),
				wantACEArgs:     getToken("--cluster="+downstream2, "--user-id="+userID, "--auth-provider=github-eu"),
			},
			{
				name:            "get-token command with ext request token from a non-default auth config",
				execGetToken:    true,
				tokenStore:      openldapEUExtToken,
				wantRancherArgs: getToken("--user-id="+userID, "--auth-provider=openldap-eu"),
				wantACEArgs:     getToken("--cluster="+downstream2, "--user-id="+userID, "--auth-provider=openldap-eu"),
			},
			{
				name:            "get-token command without auth provider",
				execGetToken:    true,
				tokenStore:      noPrincipalToken,
				wantRancherArgs: getToken("--user-id=" + userID),
				wantACEArgs:     getToken("--cluster="+downstream2, "--user-id="+userID),
			},
			{
				name:            "get-token command on dry run with token generation",
				execGetToken:    true,
				generateToken:   true,
				dryRun:          true,
				tokenStore:      githubToken,
				wantRancherArgs: getToken("--user-id="+userID, "--auth-provider=github"),
				wantACEArgs:     getToken("--cluster="+downstream2, "--user-id="+userID, "--auth-provider=github"),
			},
			{
				name:          "embedded tokens with setting on",
				execGetToken:  true,
				generateToken: true,
				tokenStore:    githubToken,
				wantTokens:    true,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
				configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
					configMap := obj.DeepCopy()
					configMap.CreationTimestamp = metav1.Now()
					configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
					return configMap, nil
				}).AnyTimes()
				configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
					return obj.DeepCopy(), nil
				}).AnyTimes()

				tokenManager := &fakeTokenManager{}
				store := newStore(configMapClient, tt.tokenStore, tokenManager, func(s *Store) {
					s.shouldGenerateToken = func() bool { return tt.generateToken }
					s.shouldExecGetToken = func() bool { return tt.execGetToken }
				})

				kubeconfig := &ext.Kubeconfig{
					Spec: ext.KubeconfigSpec{
						Clusters:       []string{downstream1, downstream2},
						CurrentContext: downstream1,
					},
				}
				if tt.excludeDefault {
					kubeconfig.Spec.IncludeDefaultEntry = new(bool)
				}
				createOptions := &metav1.CreateOptions{}
				if tt.dryRun {
					createOptions.DryRun = []string{metav1.DryRunAll}
				}

				obj, err := store.Create(userContext(userID, authTokenID), kubeconfig, nil, createOptions)
				require.NoError(t, err)
				require.IsType(t, &ext.Kubeconfig{}, obj)

				config, err := clientcmd.Load([]byte(obj.(*ext.Kubeconfig).Status.Value))
				require.NoError(t, err)

				wantContexts := map[string]string{
					"downstream1":    defaultClusterName,
					"downstream2":    "downstream2",
					"downstream2-cp": "downstream2",
				}
				if !tt.excludeDefault {
					wantContexts[defaultClusterName] = defaultClusterName
				}
				require.Len(t, config.Contexts, len(wantContexts))
				for name, authInfo := range wantContexts {
					require.Contains(t, config.Contexts, name)
					assert.Equal(t, authInfo, config.Contexts[name].AuthInfo, name)
				}

				require.Len(t, config.AuthInfos, 2)
				rancherUser := config.AuthInfos[defaultClusterName]
				require.NotNil(t, rancherUser)
				aceUser := config.AuthInfos["downstream2"]
				require.NotNil(t, aceUser)

				if tt.wantTokens {
					require.Len(t, tokenManager.sharedTokenKeys, 1)
					assert.Equal(t, tokenManager.sharedTokenKeys[0], rancherUser.Token)
					assert.Nil(t, rancherUser.Exec)
					require.Len(t, tokenManager.clusterTokenKeys, 1)
					assert.Equal(t, tokenManager.clusterTokenKeys[0], aceUser.Token)
					assert.Nil(t, aceUser.Exec)
					return
				}

				assert.Empty(t, tokenManager.sharedTokenKeys)
				assert.Empty(t, tokenManager.clusterTokenKeys)

				assert.Empty(t, rancherUser.Token)
				require.NotNil(t, rancherUser.Exec)
				assert.Equal(t, "rancher", rancherUser.Exec.Command)
				assert.Equal(t, tt.wantRancherArgs, rancherUser.Exec.Args)

				assert.Empty(t, aceUser.Token)
				require.NotNil(t, aceUser.Exec)
				assert.Equal(t, "rancher", aceUser.Exec.Command)
				assert.Equal(t, tt.wantACEArgs, aceUser.Exec.Args)
			})
		}
	})
	t.Run("all clusters specified", func(t *testing.T) {
		clusterAuthorizer := authorizer.AuthorizerFunc(func(ctx context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
			switch a.GetResource() {
			case v3.ClusterResourceName:
				if a.GetName() == downstream1 {
					return authorizer.DecisionAllow, "", nil
				}
			case "*":
				return commonAuthorizer(ctx, a)
			default:
				require.Fail(t, "Unexpected sar request")
			}
			return authorizer.DecisionDeny, "", nil
		})

		var configMap *corev1.ConfigMap
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			require.Equal(t, namePrefix, obj.GenerateName)

			configMap = obj.DeepCopy()
			configMap.CreationTimestamp = metav1.Now()
			configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
			return configMap, nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			return configMap, nil
		}).Times(1)

		tokenManager := &fakeTokenManager{} // Subtest specific instance.

		store := &Store{
			mcmEnabled:               true,
			authorizer:               clusterAuthorizer,
			nsCache:                  nsCache,
			configMapClient:          configMapClient,
			userCache:                userCache,
			tokenStore:               tokenStore,
			clusterCache:             clusterCache,
			tokenMgr:                 tokenManager,
			getCACert:                func() string { return "" },
			getDefaultTTL:            getDefaultTTL,
			getMaxTTL:                getMaxTTL,
			getServerURL:             getServerURL,
			shouldGenerateToken:      shouldGenerateToken,
			shouldExecGetToken:       func() bool { return false },
			shouldPreferRancherProxy: shouldPreferRancherProxy,
		}

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:    []string{"*"},
				Description: "Test Kubeconfig",
			},
		}
		var createValidationCalled bool
		createValidation := func(ctx context.Context, obj runtime.Object) error {
			createValidationCalled = true
			return nil
		}

		obj, err := store.Create(ctx, kubeconfig, createValidation, options)
		require.NoError(t, err)
		assert.NotNil(t, obj)
		assert.IsType(t, &ext.Kubeconfig{}, obj)

		assert.True(t, createValidationCalled)

		created := obj.(*ext.Kubeconfig)
		assert.NotEmpty(t, created.Name)
		assert.Empty(t, created.Namespace) // Kubeconfig is a cluster scoped resource.
		assert.Equal(t, maxTTLSeconds, created.Spec.TTL)
		assert.Equal(t, kubeconfig.Spec.Description, created.Spec.Description)
		assert.Empty(t, kubeconfig.Spec.CurrentContext)
		require.Len(t, created.Spec.Clusters, 1)
		assert.Equal(t, "*", created.Spec.Clusters[0])

		require.NotNil(t, configMap)
		assert.Equal(t, created.Name, configMap.Name) // Check against the created Kubeconfig instance.
		assert.Equal(t, namespace, configMap.Namespace)
		require.NotNil(t, configMap.Labels)
		assert.Equal(t, userID, configMap.Labels[UserIDLabel])
		assert.Equal(t, KindLabelValue, configMap.Labels[KindLabel])
		require.NotNil(t, configMap.Annotations)
		assert.NotEmpty(t, configMap.Annotations[UIDAnnotation])
		require.NotNil(t, configMap.Data)
		assert.Equal(t, strconv.FormatInt(maxTTLSeconds, 10), configMap.Data[TTLField])
		assert.Equal(t, kubeconfig.Spec.Description, configMap.Data[DescriptionField])
		assert.Equal(t, created.Spec.CurrentContext, configMap.Data[CurrentContextField]) // Check against the created Kubeconfig instance.
		assert.Equal(t, "[\"*\"]", configMap.Data[ClustersField])

		require.NotNil(t, created.Status)
		assert.NotEmpty(t, created.Status.Value)
		assert.Equal(t, StatusSummaryComplete, created.Status.Summary)
		require.Len(t, created.Status.Conditions, 1)
		require.Len(t, created.Status.Tokens, 1)

		config, err := clientcmd.Load([]byte(created.Status.Value))
		require.NoError(t, err)
		require.Len(t, config.Clusters, 2)
		assert.Equal(t, serverURL, config.Clusters["rancher"].Server)
		assert.Equal(t, fmt.Sprintf("%s/k8s/clusters/%s", serverURL, downstream1), config.Clusters["downstream1"].Server)

		require.Len(t, config.Contexts, 2)
		assert.Equal(t, defaultClusterName, config.Contexts[defaultClusterName].Cluster)
		assert.Equal(t, defaultClusterName, config.Contexts[defaultClusterName].AuthInfo)
		assert.Equal(t, "downstream1", config.Contexts["downstream1"].Cluster)
		assert.Equal(t, defaultClusterName, config.Contexts["downstream1"].AuthInfo)

		require.Len(t, config.AuthInfos, 1)
		require.Len(t, tokenManager.sharedTokenKeys, 1)
		assert.Equal(t, tokenManager.sharedTokenKeys[0], config.AuthInfos[defaultClusterName].Token)
		require.Len(t, tokenManager.clusterTokenKeys, 0)

		assert.Equal(t, "downstream1", config.CurrentContext)
	})
	t.Run("MCM disabled", func(t *testing.T) {
		var configMap *corev1.ConfigMap
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			require.Equal(t, namePrefix, obj.GenerateName)

			configMap = obj.DeepCopy()
			configMap.CreationTimestamp = metav1.NewTime(time.Now())
			configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
			return configMap, nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			return configMap, nil
		}).Times(1)

		tokenManager := &fakeTokenManager{} // Subtest specific instance.

		store := &Store{
			authorizer:               allowAllAuthorizer,
			nsCache:                  nsCache,
			configMapClient:          configMapClient,
			userCache:                userCache,
			tokenStore:               tokenStore,
			clusterCache:             clusterCache,
			tokenMgr:                 tokenManager,
			getCACert:                func() string { return rancherCACert },
			getDefaultTTL:            getDefaultTTL,
			getMaxTTL:                getMaxTTL,
			getServerURL:             getServerURL,
			shouldGenerateToken:      shouldGenerateToken,
			shouldExecGetToken:       func() bool { return false },
			shouldPreferRancherProxy: shouldPreferRancherProxy,
		}

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters: []string{"local"},
			},
		}
		var createValidationCalled bool
		createValidation := func(ctx context.Context, obj runtime.Object) error {
			createValidationCalled = true
			return nil
		}

		obj, err := store.Create(ctx, kubeconfig, createValidation, options)
		require.NoError(t, err)
		assert.NotNil(t, obj)
		assert.IsType(t, &ext.Kubeconfig{}, obj)

		assert.True(t, createValidationCalled)

		created := obj.(*ext.Kubeconfig)
		assert.NotEmpty(t, created.Name)
		assert.Empty(t, created.Namespace) // Kubeconfig is a cluster scoped resource.
		assert.Equal(t, maxTTLSeconds, created.Spec.TTL)
		assert.Equal(t, kubeconfig.Spec.Description, created.Spec.Description)
		assert.NotEmpty(t, created.Spec.CurrentContext)
		assert.Equal(t, kubeconfig.Spec.Clusters, created.Spec.Clusters)

		require.NotNil(t, configMap)
		assert.Equal(t, created.Name, configMap.Name) // Check against the created Kubeconfig instance.
		assert.Equal(t, namespace, configMap.Namespace)
		require.NotNil(t, configMap.Labels)
		assert.Equal(t, userID, configMap.Labels[UserIDLabel])
		assert.Equal(t, KindLabelValue, configMap.Labels[KindLabel])
		require.NotNil(t, configMap.Annotations)
		assert.NotEmpty(t, configMap.Annotations[UIDAnnotation])
		require.NotNil(t, configMap.Data)
		assert.Equal(t, strconv.FormatInt(maxTTLSeconds, 10), configMap.Data[TTLField])
		assert.Equal(t, kubeconfig.Spec.Description, configMap.Data[DescriptionField])
		assert.Equal(t, created.Spec.CurrentContext, configMap.Data[CurrentContextField]) // Check against the created Kubeconfig instance.
		clustersValue, err := json.Marshal(kubeconfig.Spec.Clusters)
		require.NoError(t, err)
		assert.Equal(t, string(clustersValue), configMap.Data[ClustersField])

		require.NotNil(t, created.Status)
		assert.NotEmpty(t, created.Status.Value)
		assert.Equal(t, StatusSummaryComplete, created.Status.Summary)
		require.Len(t, created.Status.Conditions, 1)
		require.Len(t, created.Status.Tokens, 1)

		config, err := clientcmd.Load([]byte(created.Status.Value))
		require.NoError(t, err)
		require.Len(t, config.Clusters, 2)
		assert.Equal(t, serverURL, config.Clusters[defaultClusterName].Server)
		assert.Equal(t, rancherCACert, string(config.Clusters[defaultClusterName].CertificateAuthorityData))
		assert.Equal(t, fmt.Sprintf("%s/k8s/clusters/%s", serverURL, "local"), config.Clusters["local"].Server)

		require.Len(t, config.Contexts, 2)
		assert.Equal(t, defaultClusterName, config.Contexts[defaultClusterName].Cluster)
		assert.Equal(t, defaultClusterName, config.Contexts[defaultClusterName].AuthInfo)

		require.Len(t, config.AuthInfos, 1)
		require.Len(t, tokenManager.sharedTokenKeys, 1)
		assert.Equal(t, tokenManager.sharedTokenKeys[0], config.AuthInfos[defaultClusterName].Token)

		assert.Equal(t, "local", config.CurrentContext)
	})
	t.Run("only a rancher user can create kubeconfig", func(t *testing.T) {
		store := &Store{
			authorizer: commonAuthorizer,
			userCache:  userCache,
			tokenStore: tokenStore,
			tokenMgr:   tokenManager,
		}

		ctx := userContext(adminSA, "")
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:       []string{downstream1, downstream2},
				CurrentContext: downstream1,
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.True(t, apierrors.IsForbidden(err))
		assert.Contains(t, err.Error(), "user "+adminSA+" is not a Rancher user")
	})
	t.Run("missing request token", func(t *testing.T) {
		store := &Store{
			authorizer: commonAuthorizer,
			userCache:  userCache,
			tokenStore: tokenStore,
			tokenMgr:   tokenManager,
		}

		ctx := userContext(userID, "")
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:       []string{downstream1, downstream2},
				CurrentContext: downstream1,
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.True(t, apierrors.IsForbidden(err))
		assert.Contains(t, err.Error(), "missing request token ID")
	})
	t.Run("request token doesn't exist", func(t *testing.T) {
		store := &Store{
			authorizer: commonAuthorizer,
			userCache:  userCache,
			tokenStore: tokenStore,
			tokenMgr:   tokenManager,
		}

		ctx := userContext(userID, "non-existent")
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:       []string{downstream1, downstream2},
				CurrentContext: downstream1,
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.True(t, apierrors.IsForbidden(err))
		assert.Contains(t, err.Error(), "\"non-existent\" not found")
	})
	// Tokens are created from the request token's principal, which needs
	// both a name and a provider.
	for name, principal := range map[string]v3.Principal{
		"empty":         {},
		"name only":     {ObjectMeta: metav1.ObjectMeta{Name: "github_user://1"}},
		"provider only": {Provider: "github"},
	} {
		t.Run("request token without user principal: "+name, func(t *testing.T) {
			noPrincipalToken := &fakeTokenStore{
				fetchFunc: func(tokenID string) (accessor.TokenAccessor, error) {
					return &v3.Token{
						ObjectMeta:    metav1.ObjectMeta{Name: tokenID},
						UserID:        userID,
						UserPrincipal: principal,
					}, nil
				},
			}
			// Nothing is expected to be written.
			configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
			tokenManager := &fakeTokenManager{
				createTokenFunc: func(ctx context.Context, token *ext.Token, userInfo k8suser.Info) (*ext.Token, error) {
					require.Fail(t, "unexpected token creation")
					return nil, nil
				},
			}

			store := newStore(configMapClient, noPrincipalToken, tokenManager)

			ctx := userContext(userID, authTokenID)
			kubeconfig := &ext.Kubeconfig{
				Spec: ext.KubeconfigSpec{
					Clusters:       []string{downstream1, downstream2},
					CurrentContext: downstream1,
				},
			}

			obj, err := store.Create(ctx, kubeconfig, nil, options)
			require.Error(t, err)
			assert.Nil(t, obj)
			assert.True(t, apierrors.IsForbidden(err))
			assert.Contains(t, err.Error(), "request token "+authTokenID+" has no user principal")
		})
	}
	t.Run("default TTL fetch error returns structured error", func(t *testing.T) {
		store := &Store{
			authorizer: commonAuthorizer,
			userCache:  userCache,
			tokenStore: tokenStore,
			tokenMgr:   tokenManager,
			getDefaultTTL: func() (*int64, error) {
				return nil, fmt.Errorf("setting unavailable")
			},
			getMaxTTL: getMaxTTL,
		}

		ctx := userContext(userID, authTokenID)

		obj, err := store.Create(ctx, &ext.Kubeconfig{}, nil, options)
		require.Error(t, err)
		assert.Nil(t, obj)
		var apiStatus apierrors.APIStatus
		assert.True(t, errors.As(err, &apiStatus), "expected apierrors.APIStatus, got %T: %v", err, err)
		assert.True(t, apierrors.IsInternalError(err))
	})
	t.Run("negative ttl", func(t *testing.T) {
		store := &Store{
			authorizer:    commonAuthorizer,
			userCache:     userCache,
			tokenStore:    tokenStore,
			tokenMgr:      tokenManager,
			getDefaultTTL: getDefaultTTL,
			getMaxTTL:     getMaxTTL,
		}

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:       []string{downstream1, downstream2},
				CurrentContext: downstream1,
				TTL:            -1,
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.True(t, apierrors.IsBadRequest(err))
		assert.Contains(t, err.Error(), "spec.ttl can't be negative")
	})
	t.Run("ttl exceeds the max", func(t *testing.T) {
		store := &Store{
			authorizer:    commonAuthorizer,
			userCache:     userCache,
			tokenStore:    tokenStore,
			tokenMgr:      tokenManager,
			getDefaultTTL: getDefaultTTL,
			getMaxTTL:     getMaxTTL,
		}

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:       []string{downstream1, downstream2},
				CurrentContext: downstream1,
				TTL:            defaultTTLSeconds + 1,
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.True(t, apierrors.IsBadRequest(err))
		assert.ErrorContains(t, err, "exceeds max ttl")
	})
	for _, test := range []struct {
		name                     string
		maxMinutes               string
		kubeconfigMaxMinutes     string
		kubeconfigDefaultMinutes string
		ttlSeconds               int64
		wantTTLSeconds           int64
		wantErr                  string
	}{
		{
			name:                     "ttl above the token max and below the kubeconfig max",
			maxMinutes:               "129600", // 90 days
			kubeconfigMaxMinutes:     "259200", // 180 days
			kubeconfigDefaultMinutes: "43200",
			ttlSeconds:               100 * 24 * 3600,
			wantErr:                  "exceeds max ttl 7776000",
		},
		{
			// Review: the 10 year check must not mask the configured max, which applies.
			name:                     "ttl above the hard limit and the finite max reports the max",
			maxMinutes:               "129600", // 90 days
			kubeconfigMaxMinutes:     "129600",
			kubeconfigDefaultMinutes: "43200",
			ttlSeconds:               400_000_000,
			wantErr:                  "exceeds max ttl 7776000",
		},
		{
			name:                     "both kubeconfig settings 0 give the token max",
			maxMinutes:               "129600",
			kubeconfigMaxMinutes:     "0",
			kubeconfigDefaultMinutes: "0",
			wantTTLSeconds:           90 * 24 * 3600,
		},
		{
			name:                     "no limit at any level, ttl at the hard limit",
			maxMinutes:               "0",
			kubeconfigMaxMinutes:     "0",
			kubeconfigDefaultMinutes: "43200",
			ttlSeconds:               exttokens.MaxTTL / 1000,
			wantTTLSeconds:           exttokens.MaxTTL / 1000,
		},
		{
			name:                     "no limit at any level, ttl above the hard limit",
			maxMinutes:               "0",
			kubeconfigMaxMinutes:     "0",
			kubeconfigDefaultMinutes: "43200",
			ttlSeconds:               exttokens.MaxTTL/1000 + 1,
			wantErr:                  "exceeds the maximum of 315360000 (10 years)",
		},
		{
			name:                     "no limit at any level, ttl above the range of time.Duration",
			maxMinutes:               "0",
			kubeconfigMaxMinutes:     "0",
			kubeconfigDefaultMinutes: "43200",
			ttlSeconds:               10_000_000_000, // about 317 years
			wantErr:                  "exceeds the maximum of 315360000 (10 years)",
		},
		{
			name:                     "no limit at any level, ttl overflowing when converted to milliseconds",
			maxMinutes:               "0",
			kubeconfigMaxMinutes:     "0",
			kubeconfigDefaultMinutes: "43200",
			ttlSeconds:               math.MaxInt64,
			wantErr:                  "exceeds the maximum of 315360000 (10 years)",
		},
		{
			name:                     "no limit at any level, negative ttl wrapping to zero when converted to milliseconds",
			maxMinutes:               "0",
			kubeconfigMaxMinutes:     "0",
			kubeconfigDefaultMinutes: "43200",
			ttlSeconds:               math.MinInt64,
			wantErr:                  "spec.ttl can't be negative",
		},
		{
			name:                     "no limit at any level, negative ttl wrapping to positive when converted to milliseconds",
			maxMinutes:               "0",
			kubeconfigMaxMinutes:     "0",
			kubeconfigDefaultMinutes: "43200",
			ttlSeconds:               math.MinInt64/1000 - 1,
			wantErr:                  "spec.ttl can't be negative",
		},
		{
			name:                     "no limit at any level, default above the hard limit is capped to it",
			maxMinutes:               "0",
			kubeconfigMaxMinutes:     "0",
			kubeconfigDefaultMinutes: "6000000", // about 11.4 years
			wantTTLSeconds:           exttokens.MaxTTL / 1000,
		},
		{
			name:                     "no limit at any level still needs a ttl",
			maxMinutes:               "0",
			kubeconfigMaxMinutes:     "0",
			kubeconfigDefaultMinutes: "0",
			wantErr:                  "please fix the default",
		},
	} {
		t.Run("ttl limits from the settings: "+test.name, func(t *testing.T) {
			for setting, value := range map[*settings.Setting]string{
				&settings.AuthTokenMaxTTLMinutes:           test.maxMinutes,
				&settings.KubeconfigMaxTokenTTLMinutes:     test.kubeconfigMaxMinutes,
				&settings.KubeconfigDefaultTokenTTLMinutes: test.kubeconfigDefaultMinutes,
			} {
				prior := setting.Get()
				require.NoError(t, setting.Set(value))
				t.Cleanup(func() {
					assert.NoError(t, setting.Set(prior))
				})
			}

			store := &Store{
				mcmEnabled:               true,
				authorizer:               commonAuthorizer,
				userCache:                userCache,
				tokenStore:               tokenStore,
				clusterCache:             clusterCache,
				nodeCache:                nodeCache,
				tokenMgr:                 &fakeTokenManager{},
				getCACert:                func() string { return "" },
				getDefaultTTL:            tokens.GetKubeconfigDefaultTokenTTLInMilliSeconds,
				getMaxTTL:                tokens.GetKubeconfigMaxTokenTTLInMilliSeconds,
				getServerURL:             getServerURL,
				shouldGenerateToken:      shouldGenerateToken,
				shouldExecGetToken:       func() bool { return false },
				shouldPreferRancherProxy: shouldPreferRancherProxy,
			}

			ctx := userContext(adminID, authTokenID)
			kubeconfig := &ext.Kubeconfig{
				Spec: ext.KubeconfigSpec{
					Clusters:       []string{downstream1},
					CurrentContext: downstream1,
					TTL:            test.ttlSeconds,
				},
			}

			obj, err := store.Create(ctx, kubeconfig, nil, &metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
			if test.wantErr != "" {
				require.Error(t, err)
				assert.Nil(t, obj)
				assert.True(t, apierrors.IsBadRequest(err))
				assert.ErrorContains(t, err, test.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.wantTTLSeconds, obj.(*ext.Kubeconfig).Spec.TTL)
		})
	}
	t.Run("exclude default entry with no clusters", func(t *testing.T) {
		store := &Store{
			authorizer:    commonAuthorizer,
			userCache:     userCache,
			tokenStore:    tokenStore,
			tokenMgr:      tokenManager,
			getDefaultTTL: getDefaultTTL,
			getMaxTTL:     getMaxTTL,
		}

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				IncludeDefaultEntry: ptr.To(false),
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.True(t, apierrors.IsBadRequest(err))
		assert.ErrorContains(t, err, "at least one cluster is required when includeDefaultEntry is false")
	})
	t.Run("exclude default entry with non-ACE clusters", func(t *testing.T) {
		var configMap *corev1.ConfigMap
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			configMap.CreationTimestamp = metav1.NewTime(time.Now())
			configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
			return configMap, nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			return configMap, nil
		}).Times(1)

		tokenManager := &fakeTokenManager{}

		store := newStore(configMapClient, tokenStore, tokenManager)

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:            []string{downstream1},
				IncludeDefaultEntry: ptr.To(false),
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.NoError(t, err)

		created := obj.(*ext.Kubeconfig)
		assert.Equal(t, StatusSummaryComplete, created.Status.Summary)
		assert.Equal(t, "false", configMap.Data[IncludeDefaultEntryField])

		config, err := clientcmd.Load([]byte(created.Status.Value))
		require.NoError(t, err)

		require.Len(t, config.Clusters, 1)
		assert.Contains(t, config.Clusters, "downstream1")
		assert.NotContains(t, config.Clusters, defaultClusterName)

		require.Len(t, config.Contexts, 1)
		assert.Contains(t, config.Contexts, "downstream1")
		assert.NotContains(t, config.Contexts, defaultClusterName)

		require.Len(t, config.AuthInfos, 1)
		assert.Contains(t, config.AuthInfos, defaultClusterName)

		require.Len(t, tokenManager.sharedTokenKeys, 1)
		assert.Equal(t, tokenManager.sharedTokenKeys[0], config.AuthInfos[defaultClusterName].Token)
		require.Empty(t, tokenManager.clusterTokenKeys)

		assert.Equal(t, "downstream1", config.CurrentContext)
	})
	t.Run("exclude default entry with ACE-only clusters", func(t *testing.T) {
		var configMap *corev1.ConfigMap
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			configMap.CreationTimestamp = metav1.NewTime(time.Now())
			configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
			return configMap, nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			return configMap, nil
		}).Times(1)

		tokenManager := &fakeTokenManager{}

		store := newStore(configMapClient, tokenStore, tokenManager)

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:            []string{downstream2},
				IncludeDefaultEntry: ptr.To(false),
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.NoError(t, err)

		created := obj.(*ext.Kubeconfig)
		assert.Equal(t, StatusSummaryComplete, created.Status.Summary)

		config, err := clientcmd.Load([]byte(created.Status.Value))
		require.NoError(t, err)

		assert.NotContains(t, config.Clusters, defaultClusterName)
		assert.NotContains(t, config.Contexts, defaultClusterName)
		assert.NotContains(t, config.AuthInfos, defaultClusterName)

		require.Empty(t, tokenManager.sharedTokenKeys)
		require.Len(t, tokenManager.clusterTokenKeys, 1)

		assert.Equal(t, "downstream2-cp", config.CurrentContext)
	})
	t.Run("select first ready control plane node as current context", func(t *testing.T) {
		var configMap *corev1.ConfigMap
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			configMap.CreationTimestamp = metav1.NewTime(time.Now())
			configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
			return configMap, nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			return configMap, nil
		}).Times(1)

		tokenManager := &fakeTokenManager{}

		nodeCache := fake.NewMockCacheInterface[*v3.Node](ctrl)
		nodeCache.EXPECT().List(downstream2, labels.Everything()).Return([]*v3.Node{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "cp1"},
				Spec: v3.NodeSpec{
					RequestedHostname: "cp1",
					ControlPlane:      true,
				},
				Status: v3.NodeStatus{
					InternalNodeStatus: corev1.NodeStatus{
						Addresses: []corev1.NodeAddress{
							{
								Type:    corev1.NodeExternalIP,
								Address: "172.20.0.3",
							},
						},
						Conditions: []corev1.NodeCondition{
							{
								Type:   corev1.NodeReady,
								Status: corev1.ConditionUnknown,
							},
						},
					},
				},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "cp2"},
				Spec: v3.NodeSpec{
					RequestedHostname: "cp2",
					ControlPlane:      true,
				},
				Status: v3.NodeStatus{
					InternalNodeStatus: corev1.NodeStatus{
						Addresses: []corev1.NodeAddress{
							{
								Type:    corev1.NodeExternalIP,
								Address: "172.20.0.4",
							},
						},
						Conditions: []corev1.NodeCondition{
							{
								Type:   corev1.NodeReady,
								Status: corev1.ConditionTrue,
							},
						},
					},
				},
			},
		}, nil).Times(1)

		store := newStore(configMapClient, tokenStore, tokenManager, func(s *Store) { s.nodeCache = nodeCache })

		ctx := userContext(userID, authTokenID)

		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:            []string{downstream2},
				IncludeDefaultEntry: ptr.To(false),
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.NoError(t, err)

		created := obj.(*ext.Kubeconfig)
		assert.Equal(t, StatusSummaryComplete, created.Status.Summary)

		config, err := clientcmd.Load([]byte(created.Status.Value))
		require.NoError(t, err)

		assert.Equal(t, "downstream2-cp2", config.CurrentContext)
	})
	t.Run("fall back to proxy context when all control plane nodes are not ready", func(t *testing.T) {
		var configMap *corev1.ConfigMap
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			configMap.CreationTimestamp = metav1.NewTime(time.Now())
			configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
			return configMap, nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			return configMap, nil
		}).Times(1)

		tokenManager := &fakeTokenManager{}

		nodeCache := fake.NewMockCacheInterface[*v3.Node](ctrl)
		nodeCache.EXPECT().List(downstream2, labels.Everything()).Return([]*v3.Node{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "cp1"},
				Spec: v3.NodeSpec{
					RequestedHostname: "cp1",
					ControlPlane:      true,
				},
				Status: v3.NodeStatus{
					InternalNodeStatus: corev1.NodeStatus{
						Addresses: []corev1.NodeAddress{
							{
								Type:    corev1.NodeExternalIP,
								Address: "172.20.0.3",
							},
						},
						Conditions: []corev1.NodeCondition{
							{
								Type:   corev1.NodeReady,
								Status: corev1.ConditionUnknown,
							},
						},
					},
				},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "cp2"},
				Spec: v3.NodeSpec{
					RequestedHostname: "cp2",
					ControlPlane:      true,
				},
				Status: v3.NodeStatus{
					InternalNodeStatus: corev1.NodeStatus{
						Addresses: []corev1.NodeAddress{
							{
								Type:    corev1.NodeExternalIP,
								Address: "172.20.0.4",
							},
						},
						Conditions: []corev1.NodeCondition{
							{
								Type:   corev1.NodeReady,
								Status: corev1.ConditionFalse,
							},
						},
					},
				},
			},
		}, nil).Times(1)

		store := newStore(configMapClient, tokenStore, tokenManager, func(s *Store) { s.nodeCache = nodeCache })

		ctx := userContext(userID, authTokenID)

		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:            []string{downstream2},
				IncludeDefaultEntry: ptr.To(false),
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.NoError(t, err)

		created := obj.(*ext.Kubeconfig)
		assert.Equal(t, StatusSummaryComplete, created.Status.Summary)

		config, err := clientcmd.Load([]byte(created.Status.Value))
		require.NoError(t, err)

		assert.Equal(t, "downstream2", config.CurrentContext)
		assert.Contains(t, config.Contexts, "downstream2-cp1")
		assert.Contains(t, config.Contexts, "downstream2-cp2")
	})
	t.Run("prefer Rancher proxy for a node based ACE cluster", func(t *testing.T) {
		tests := []struct {
			desc               string
			preferRancherProxy *bool
			settingValue       bool
			wantCurrentContext string
			wantStored         bool
		}{
			{
				desc:               "unset uses the setting false",
				wantCurrentContext: "downstream2-cp",
				wantStored:         false,
			},
			{
				desc:               "unset uses the setting true",
				settingValue:       true,
				wantCurrentContext: "downstream2",
				wantStored:         true,
			},
			{
				desc:               "false overrides the setting",
				preferRancherProxy: ptr.To(false),
				settingValue:       true,
				wantCurrentContext: "downstream2-cp",
				wantStored:         false,
			},
			{
				desc:               "true overrides the setting",
				preferRancherProxy: ptr.To(true),
				wantCurrentContext: "downstream2",
				wantStored:         true,
			},
		}

		for _, tt := range tests {
			t.Run(tt.desc, func(t *testing.T) {
				var configMap *corev1.ConfigMap
				configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
				configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
					configMap = obj.DeepCopy()
					configMap.CreationTimestamp = metav1.NewTime(time.Now())
					configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
					return configMap, nil
				}).Times(1)
				configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
					configMap = obj.DeepCopy()
					return configMap, nil
				}).Times(1)

				store := newStore(configMapClient, tokenStore, &fakeTokenManager{}, func(s *Store) {
					s.shouldPreferRancherProxy = func() bool { return tt.settingValue }
				})

				ctx := userContext(userID, authTokenID)
				kubeconfig := &ext.Kubeconfig{
					Spec: ext.KubeconfigSpec{
						Clusters:           []string{downstream1, downstream2},
						CurrentContext:     downstream2,
						PreferRancherProxy: tt.preferRancherProxy,
					},
				}

				obj, err := store.Create(ctx, kubeconfig, nil, options)
				require.NoError(t, err)

				created := obj.(*ext.Kubeconfig)
				assert.Equal(t, StatusSummaryComplete, created.Status.Summary)
				require.NotNil(t, created.Spec.PreferRancherProxy)
				assert.Equal(t, tt.wantStored, *created.Spec.PreferRancherProxy)
				require.NotNil(t, configMap)
				assert.Equal(t, strconv.FormatBool(tt.wantStored), configMap.Data[PreferRancherProxyField])

				config, err := clientcmd.Load([]byte(created.Status.Value))
				require.NoError(t, err)

				assert.Equal(t, tt.wantCurrentContext, config.CurrentContext)
				// Both the proxy and the ACE contexts are always included.
				assert.Contains(t, config.Contexts, "downstream2")
				assert.Contains(t, config.Contexts, "downstream2-cp")
			})
		}
	})
	t.Run("prefer Rancher proxy for a FQDN based ACE cluster", func(t *testing.T) {
		downstream3 := "c-m-l5kq2x8d" // ACE enabled with a FQDN.
		downstream3Cluster := &v3.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: downstream3},
			Spec: v3.ClusterSpec{
				DisplayName: "downstream3",
				ClusterSpecBase: v3.ClusterSpecBase{
					LocalClusterAuthEndpoint: v3.LocalClusterAuthEndpoint{
						Enabled: true,
						FQDN:    "downstream3.example.com",
					},
				},
			},
		}

		tests := []struct {
			desc               string
			preferRancherProxy bool
			wantCurrentContext string
		}{
			{
				desc:               "false",
				wantCurrentContext: "downstream3-fqdn",
			},
			{
				desc:               "true",
				preferRancherProxy: true,
				wantCurrentContext: "downstream3",
			},
		}

		for _, tt := range tests {
			t.Run(tt.desc, func(t *testing.T) {
				configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
				configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
					configMap := obj.DeepCopy()
					configMap.CreationTimestamp = metav1.NewTime(time.Now())
					configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
					return configMap, nil
				}).Times(1)
				configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
					return obj.DeepCopy(), nil
				}).Times(1)

				clusterCache := fake.NewMockNonNamespacedCacheInterface[*v3.Cluster](ctrl)
				clusterCache.EXPECT().Get(gomock.Any()).DoAndReturn(func(name string) (*v3.Cluster, error) {
					switch name {
					case "local":
						return localCluster.DeepCopy(), nil
					case downstream3:
						return downstream3Cluster.DeepCopy(), nil
					default:
						return nil, apierrors.NewNotFound(gvr.GroupResource(), name)
					}
				}).AnyTimes()

				// Nodes aren't listed for a cluster with a FQDN.
				nodeCache := fake.NewMockCacheInterface[*v3.Node](ctrl)

				store := newStore(configMapClient, tokenStore, &fakeTokenManager{}, func(s *Store) {
					s.clusterCache = clusterCache
					s.nodeCache = nodeCache
				})

				ctx := userContext(userID, authTokenID)
				kubeconfig := &ext.Kubeconfig{
					Spec: ext.KubeconfigSpec{
						Clusters:           []string{downstream3},
						PreferRancherProxy: ptr.To(tt.preferRancherProxy),
					},
				}

				obj, err := store.Create(ctx, kubeconfig, nil, options)
				require.NoError(t, err)

				created := obj.(*ext.Kubeconfig)
				assert.Equal(t, StatusSummaryComplete, created.Status.Summary)

				config, err := clientcmd.Load([]byte(created.Status.Value))
				require.NoError(t, err)

				assert.Equal(t, tt.wantCurrentContext, config.CurrentContext)
				assert.Contains(t, config.Contexts, "downstream3")
				assert.Contains(t, config.Contexts, "downstream3-fqdn")
			})
		}
	})
	t.Run("prefer Rancher proxy false has no effect for a non-ACE cluster", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap := obj.DeepCopy()
			configMap.CreationTimestamp = metav1.NewTime(time.Now())
			configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
			return configMap, nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			return obj.DeepCopy(), nil
		}).Times(1)

		store := newStore(configMapClient, tokenStore, &fakeTokenManager{})

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:           []string{downstream1},
				PreferRancherProxy: ptr.To(false),
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.NoError(t, err)

		created := obj.(*ext.Kubeconfig)
		assert.Equal(t, StatusSummaryComplete, created.Status.Summary)

		config, err := clientcmd.Load([]byte(created.Status.Value))
		require.NoError(t, err)

		assert.Equal(t, "downstream1", config.CurrentContext)
	})
	t.Run("dry run returns the prefer Rancher proxy value used", func(t *testing.T) {
		store := newStore(nil, tokenStore, &fakeTokenManager{}, func(s *Store) {
			s.shouldPreferRancherProxy = func() bool { return true }
		})

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters: []string{downstream2},
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, &metav1.CreateOptions{DryRun: []string{"All"}})
		require.NoError(t, err)

		created := obj.(*ext.Kubeconfig)
		assert.Equal(t, StatusSummaryComplete, created.Status.Summary)
		require.NotNil(t, created.Spec.PreferRancherProxy)
		assert.True(t, *created.Spec.PreferRancherProxy)

		config, err := clientcmd.Load([]byte(created.Status.Value))
		require.NoError(t, err)

		assert.Equal(t, "downstream2", config.CurrentContext)
	})
	t.Run("exclude default entry with mixed clusters", func(t *testing.T) {
		var configMap *corev1.ConfigMap
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			configMap.CreationTimestamp = metav1.NewTime(time.Now())
			configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
			return configMap, nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			return configMap, nil
		}).Times(1)

		tokenManager := &fakeTokenManager{}

		store := newStore(configMapClient, tokenStore, tokenManager)

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:            []string{downstream1, downstream2},
				CurrentContext:      downstream1,
				IncludeDefaultEntry: ptr.To(false),
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.NoError(t, err)

		created := obj.(*ext.Kubeconfig)
		assert.Equal(t, StatusSummaryComplete, created.Status.Summary)

		config, err := clientcmd.Load([]byte(created.Status.Value))
		require.NoError(t, err)

		assert.NotContains(t, config.Clusters, defaultClusterName)
		assert.NotContains(t, config.Contexts, defaultClusterName)

		assert.Contains(t, config.AuthInfos, defaultClusterName)
		require.Len(t, tokenManager.sharedTokenKeys, 1)
		assert.Equal(t, tokenManager.sharedTokenKeys[0], config.AuthInfos[defaultClusterName].Token)
		require.Len(t, tokenManager.clusterTokenKeys, 1)

		assert.Equal(t, "downstream1", config.CurrentContext)
	})
	t.Run("include default entry explicitly", func(t *testing.T) {
		var configMap *corev1.ConfigMap
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			configMap.CreationTimestamp = metav1.NewTime(time.Now())
			configMap.Name = names.SimpleNameGenerator.GenerateName(configMap.GenerateName)
			return configMap, nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			configMap = obj.DeepCopy()
			return configMap, nil
		}).Times(1)

		tokenManager := &fakeTokenManager{}

		store := newStore(configMapClient, tokenStore, tokenManager)

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:            []string{downstream1},
				IncludeDefaultEntry: ptr.To(true),
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.NoError(t, err)

		created := obj.(*ext.Kubeconfig)
		assert.Equal(t, StatusSummaryComplete, created.Status.Summary)
		assert.Equal(t, "true", configMap.Data[IncludeDefaultEntryField])

		config, err := clientcmd.Load([]byte(created.Status.Value))
		require.NoError(t, err)

		assert.Contains(t, config.Clusters, defaultClusterName)
		assert.Contains(t, config.Contexts, defaultClusterName)
		assert.Contains(t, config.AuthInfos, defaultClusterName)
	})
	t.Run("status value returned only in the create response", func(t *testing.T) {
		tokenManager := &fakeTokenManager{}
		var capturedCM *corev1.ConfigMap
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			capturedCM = obj.DeepCopy()
			capturedCM.Name = names.SimpleNameGenerator.GenerateName(obj.GenerateName)
			return capturedCM, nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			capturedCM = obj.DeepCopy()
			return capturedCM, nil
		}).Times(1)

		store := &Store{
			mcmEnabled:               true,
			authorizer:               commonAuthorizer,
			nsCache:                  nsCache,
			configMapClient:          configMapClient,
			userCache:                userCache,
			tokenStore:               tokenStore,
			clusterCache:             clusterCache,
			nodeCache:                nodeCache,
			tokenMgr:                 tokenManager,
			getCACert:                func() string { return "" },
			getDefaultTTL:            getDefaultTTL,
			getMaxTTL:                getMaxTTL,
			getServerURL:             getServerURL,
			shouldGenerateToken:      shouldGenerateToken,
			shouldExecGetToken:       func() bool { return false },
			shouldPreferRancherProxy: shouldPreferRancherProxy,
		}

		ctx := userContext(adminID, authTokenID)

		obj, err := store.Create(ctx, &ext.Kubeconfig{}, nil, &metav1.CreateOptions{})
		require.NoError(t, err)
		created := obj.(*ext.Kubeconfig)
		assert.NotEmpty(t, created.Status.Value, "Create must return the rendered kubeconfig in Status.Value")

		require.NotNil(t, capturedCM)

		configMapCache := fake.NewMockCacheInterface[*corev1.ConfigMap](ctrl)
		configMapCache.EXPECT().Get(namespace, capturedCM.Name).Return(capturedCM, nil).Times(1)
		store.configMapCache = configMapCache

		got, err := store.Get(ctx, capturedCM.Name, &metav1.GetOptions{})
		require.NoError(t, err)
		fetched := got.(*ext.Kubeconfig)
		assert.Empty(t, fetched.Status.Value, "Status.Value must be empty on Get (write-once invariant)")
	})
	t.Run("backing configmap create returns Forbidden surfaces as Forbidden", func(t *testing.T) {
		// mapBackingError must be applied to the configMapClient.Create call so
		// that a quota-exceeded or webhook-rejected Forbidden reaches the client
		// as 403, not wrapped as a 500 InternalError.
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).Return(nil,
			apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("quota exceeded")),
		).Times(1)

		store := newStore(configMapClient, tokenStore, tokenManager)

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters: []string{downstream1},
			},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.True(t, apierrors.IsForbidden(err), "backing Forbidden must surface as 403, got %v", err)
		assert.False(t, apierrors.IsInternalError(err), "must not be wrapped as InternalError, got %v", err)
	})
	t.Run("completion write retries when the backing configmap changed concurrently", func(t *testing.T) {
		// Create is a two-phase write and the client never sees the
		// resourceVersion of the first phase, so a conflict on the second one
		// has to be sorted out here instead of failing the request. Anything
		// that adds labels to ConfigMaps outside of Rancher sets this off - the
		// k3k kubelet copying them between the host cluster and the virtual one,
		// for example - and the labels it added have to survive the retry.
		const foreignLabel = "objectset.rio.cattle.io/owner-name"

		var stored *corev1.ConfigMap
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			stored = obj.DeepCopy()
			stored.Name = names.SimpleNameGenerator.GenerateName(obj.GenerateName)
			stored.ResourceVersion = "1"
			response := stored.DeepCopy()

			// The other writer gets in right after the response was sent, so
			// the store is left holding an out-of-date resourceVersion.
			stored.ResourceVersion = "2"
			stored.Labels[foreignLabel] = "virtual"

			return response, nil
		}).Times(1)

		var updates int
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			updates++
			if obj.ResourceVersion != stored.ResourceVersion {
				return nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, obj.Name,
					errors.New("the object has been modified; please apply your changes to the latest version and try again"))
			}
			stored = obj.DeepCopy()
			return stored.DeepCopy(), nil
		}).Times(2)

		var gets int
		configMapClient.EXPECT().Get(namespace, gomock.Any(), gomock.Any()).DoAndReturn(func(_, name string, _ metav1.GetOptions) (*corev1.ConfigMap, error) {
			gets++
			assert.Equal(t, stored.Name, name)
			return stored.DeepCopy(), nil
		}).Times(1)

		store := newStore(configMapClient, tokenStore, &fakeTokenManager{})

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{Clusters: []string{downstream1}},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.NoError(t, err)

		assert.Equal(t, 2, updates, "the conflicting update must be retried")
		assert.Equal(t, 1, gets, "the retry must re-read the configmap")

		created := obj.(*ext.Kubeconfig)
		assert.Equal(t, StatusSummaryComplete, created.Status.Summary)
		assert.NotEmpty(t, created.Status.Value)
		require.Len(t, created.Status.Tokens, 1)

		require.NotNil(t, stored)
		assert.Equal(t, "virtual", stored.Labels[foreignLabel], "the concurrent writer's label must survive the retry")
		assert.Equal(t, KindLabelValue, stored.Labels[KindLabel])
		assert.Equal(t, userID, stored.Labels[UserIDLabel])
		assert.NotEmpty(t, stored.Annotations[UIDAnnotation])
		assert.Equal(t, StatusSummaryComplete, stored.Data[StatusSummaryField])
		tokensValue, err := json.Marshal(created.Status.Tokens)
		require.NoError(t, err)
		assert.Equal(t, string(tokensValue), stored.Data[StatusTokensField])
	})
	t.Run("completion write that keeps conflicting reports a conflict and revokes the tokens", func(t *testing.T) {
		// Once the retries run out the client gets an error, and nothing points
		// at the tokens that were created: their IDs never reached the
		// ConfigMap, so deleting the kubeconfig later won't delete them. Both
		// the tokens and the unfinished record have to go.
		var configMapName string
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			created := obj.DeepCopy()
			created.Name = names.SimpleNameGenerator.GenerateName(obj.GenerateName)
			created.ResourceVersion = "1"
			configMapName = created.Name
			return created, nil
		}).Times(1)

		var updates int
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			updates++
			return nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, obj.Name,
				errors.New("the object has been modified; please apply your changes to the latest version and try again"))
		}).AnyTimes()
		configMapClient.EXPECT().Get(namespace, gomock.Any(), gomock.Any()).DoAndReturn(func(_, name string, _ metav1.GetOptions) (*corev1.ConfigMap, error) {
			return &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:            name,
					Namespace:       namespace,
					ResourceVersion: strconv.Itoa(updates + 1),
					Labels:          map[string]string{KindLabel: KindLabelValue},
				},
			}, nil
		}).AnyTimes()

		var deletedConfigMaps []string
		configMapClient.EXPECT().Delete(namespace, gomock.Any(), gomock.Any()).DoAndReturn(func(_, name string, _ *metav1.DeleteOptions) error {
			deletedConfigMaps = append(deletedConfigMaps, name)
			return nil
		}).Times(1)

		var deletedTokens []string
		deletingTokenStore := &fakeTokenStore{
			fetchFunc: tokenStore.fetchFunc,
			deleteFunc: func(name string, _ *metav1.DeleteOptions) error {
				deletedTokens = append(deletedTokens, name)
				return nil
			},
		}

		var createdTokens []string
		tokenManager := &fakeTokenManager{}
		tokenManager.createTokenFunc = func(ctx context.Context, token *ext.Token, userInfo k8suser.Info) (*ext.Token, error) {
			created, err := tokenManager.generate(token)
			if err != nil {
				return nil, err
			}
			createdTokens = append(createdTokens, created.Name)
			return created, nil
		}

		store := newStore(configMapClient, deletingTokenStore, tokenManager)

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{Clusters: []string{downstream1, downstream2}},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.True(t, apierrors.IsConflict(err), "an unresolvable conflict must surface as 409, got %v", err)
		assert.False(t, apierrors.IsInternalError(err), "must not be wrapped as InternalError, got %v", err)

		assert.Greater(t, updates, 1, "the conflicting update must be retried")
		require.Len(t, createdTokens, 2)
		assert.Equal(t, createdTokens, deletedTokens, "the issued tokens must be revoked")
		assert.Equal(t, []string{configMapName}, deletedConfigMaps, "the incomplete record must be removed")
	})
	t.Run("completion write rejected outright reports the backing error and revokes the tokens", func(t *testing.T) {
		// A rejection that isn't a conflict - a quota or a webhook, say - is not
		// retried. It has to reach the client with its own status code rather
		// than as a 500, and it leaves behind the same unfinished record to
		// clean up.
		var configMapName string
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			created := obj.DeepCopy()
			created.Name = names.SimpleNameGenerator.GenerateName(obj.GenerateName)
			created.ResourceVersion = "1"
			configMapName = created.Name
			return created, nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).Return(nil,
			apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("quota exceeded")),
		).Times(1) // A rejection that isn't a conflict must not be retried.

		var deletedConfigMaps []string
		configMapClient.EXPECT().Delete(namespace, gomock.Any(), gomock.Any()).DoAndReturn(func(_, name string, _ *metav1.DeleteOptions) error {
			deletedConfigMaps = append(deletedConfigMaps, name)
			return nil
		}).Times(1)

		var deletedTokens []string
		deletingTokenStore := &fakeTokenStore{
			fetchFunc: tokenStore.fetchFunc,
			deleteFunc: func(name string, _ *metav1.DeleteOptions) error {
				deletedTokens = append(deletedTokens, name)
				return nil
			},
		}

		var createdTokens []string
		tokenManager := &fakeTokenManager{}
		tokenManager.createTokenFunc = func(ctx context.Context, token *ext.Token, userInfo k8suser.Info) (*ext.Token, error) {
			created, err := tokenManager.generate(token)
			if err != nil {
				return nil, err
			}
			createdTokens = append(createdTokens, created.Name)
			return created, nil
		}

		store := newStore(configMapClient, deletingTokenStore, tokenManager)

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{Clusters: []string{downstream1}},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.True(t, apierrors.IsForbidden(err), "the backing Forbidden must surface as 403, got %v", err)
		assert.False(t, apierrors.IsInternalError(err), "must not be wrapped as InternalError, got %v", err)

		require.Len(t, createdTokens, 1)
		assert.Equal(t, createdTokens, deletedTokens, "the issued tokens must be revoked")
		assert.Equal(t, []string{configMapName}, deletedConfigMaps, "the incomplete record must be removed")
	})
	t.Run("a token is recorded even when the rest of the create fails", func(t *testing.T) {
		// Everything that can delete a token - the stored record and the
		// cleanup of a failed create - works off the list of token IDs, so a
		// token has to be added to that list as soon as it exists. Here the
		// owner reference lookup that comes right after creating it fails.
		var stored *corev1.ConfigMap
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Create(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			stored = obj.DeepCopy()
			stored.Name = names.SimpleNameGenerator.GenerateName(obj.GenerateName)
			stored.ResourceVersion = "1"
			return stored.DeepCopy(), nil
		}).Times(1)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(obj *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			stored = obj.DeepCopy()
			return stored.DeepCopy(), nil
		}).Times(1)
		// The record is saved, so there is nothing to clean up: a Delete here
		// would be an unexpected call and fail the test.

		failingTokenStore := &fakeTokenStore{
			fetchFunc: tokenStore.fetchFunc,
			getSecretFunc: func(name string, _ *metav1.GetOptions, _ bool) (*corev1.Secret, error) {
				return nil, apierrors.NewInternalError(errors.New("etcd unavailable"))
			},
		}

		var createdTokens []string
		tokenManager := &fakeTokenManager{}
		tokenManager.createTokenFunc = func(ctx context.Context, token *ext.Token, userInfo k8suser.Info) (*ext.Token, error) {
			created, err := tokenManager.generate(token)
			if err != nil {
				return nil, err
			}
			createdTokens = append(createdTokens, created.Name)
			return created, nil
		}

		store := newStore(configMapClient, failingTokenStore, tokenManager)

		ctx := userContext(userID, authTokenID)
		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{Clusters: []string{downstream1}},
		}

		obj, err := store.Create(ctx, kubeconfig, nil, options)
		require.Error(t, err)
		assert.Nil(t, obj)

		require.Len(t, createdTokens, 1)
		require.NotNil(t, stored)
		assert.Equal(t, StatusSummaryError, stored.Data[StatusSummaryField])
		tokensValue, err := json.Marshal(createdTokens)
		require.NoError(t, err)
		assert.Equal(t, string(tokensValue), stored.Data[StatusTokensField],
			"the token must be recorded so deleting the kubeconfig still revokes it")
	})
	t.Run("wrapped status error from create validation keeps its status code", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		store := newStore(configMapClient, tokenStore, tokenManager)

		kubeconfig := &ext.Kubeconfig{
			Spec: ext.KubeconfigSpec{
				Clusters:       []string{downstream1},
				CurrentContext: downstream1,
			},
		}
		createValidation := func(ctx context.Context, obj runtime.Object) error {
			return fmt.Errorf("admission: %w", apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied")))
		}

		obj, err := store.Create(userContext(userID, authTokenID), kubeconfig, createValidation, options)
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.True(t, apierrors.IsForbidden(err), "wrapped 403 must stay 403, got %v", err)
	})

}

func TestMergeConfigMap(t *testing.T) {
	t.Parallel()

	secretRef := func(name string, uid types.UID) metav1.OwnerReference {
		return metav1.OwnerReference{APIVersion: "v1", Kind: "Secret", Name: name, UID: uid}
	}

	tests := []struct {
		name    string
		latest  *corev1.ConfigMap
		desired *corev1.ConfigMap
		want    *corev1.ConfigMap
	}{
		{
			name: "keeps the latest resourceVersion and the metadata of other writers",
			latest: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:            "kubeconfig-abcde",
					Namespace:       namespace,
					ResourceVersion: "2",
					Labels:          map[string]string{KindLabel: KindLabelValue, "foreign": "kept"},
					Annotations:     map[string]string{UIDAnnotation: "uid", "foreign": "kept"},
				},
				Data: map[string]string{StatusSummaryField: StatusSummaryPending},
			},
			desired: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:            "kubeconfig-abcde",
					Namespace:       namespace,
					ResourceVersion: "1",
					Labels:          map[string]string{KindLabel: KindLabelValue, UserIDLabel: "u-abcde"},
					Annotations:     map[string]string{UIDAnnotation: "uid"},
				},
				Data: map[string]string{StatusSummaryField: StatusSummaryComplete, TTLField: "0"},
			},
			want: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:            "kubeconfig-abcde",
					Namespace:       namespace,
					ResourceVersion: "2",
					Labels:          map[string]string{KindLabel: KindLabelValue, UserIDLabel: "u-abcde", "foreign": "kept"},
					Annotations:     map[string]string{UIDAnnotation: "uid", "foreign": "kept"},
				},
				Data: map[string]string{StatusSummaryField: StatusSummaryComplete, TTLField: "0"},
			},
		},
		{
			name: "drops data keys the store no longer owns",
			latest: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{ResourceVersion: "2"},
				Data:       map[string]string{StatusSummaryField: StatusSummaryPending, "stale": "value"},
			},
			desired: &corev1.ConfigMap{
				Data: map[string]string{StatusSummaryField: StatusSummaryComplete},
			},
			want: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{ResourceVersion: "2"},
				Data:       map[string]string{StatusSummaryField: StatusSummaryComplete},
			},
		},
		{
			name:   "populates metadata maps the latest version doesn't have",
			latest: &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{ResourceVersion: "2"}},
			desired: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      map[string]string{KindLabel: KindLabelValue},
					Annotations: map[string]string{UIDAnnotation: "uid"},
				},
			},
			want: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					ResourceVersion: "2",
					Labels:          map[string]string{KindLabel: KindLabelValue},
					Annotations:     map[string]string{UIDAnnotation: "uid"},
				},
			},
		},
		{
			name: "adds the token owner references without dropping the existing ones",
			latest: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					ResourceVersion: "2",
					OwnerReferences: []metav1.OwnerReference{secretRef("other", "uid-other")},
				},
			},
			desired: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					OwnerReferences: []metav1.OwnerReference{secretRef("token-a", "uid-a")},
				},
			},
			want: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					ResourceVersion: "2",
					OwnerReferences: []metav1.OwnerReference{secretRef("other", "uid-other"), secretRef("token-a", "uid-a")},
				},
			},
		},
		{
			name: "an owner reference present on both sides is not duplicated",
			latest: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					ResourceVersion: "2",
					OwnerReferences: []metav1.OwnerReference{secretRef("stale-name", "uid-a")},
				},
			},
			desired: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					OwnerReferences: []metav1.OwnerReference{secretRef("token-a", "uid-a")},
				},
			},
			want: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					ResourceVersion: "2",
					OwnerReferences: []metav1.OwnerReference{secretRef("token-a", "uid-a")},
				},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			latest := test.latest.DeepCopy()
			merged := mergeConfigMap(latest, test.desired)

			assert.Equal(t, test.want, merged)
			assert.Equal(t, test.latest, latest, "the latest version must not be mutated")
		})
	}
}

func generateCAKeyAndCert() (*ecdsa.PrivateKey, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, "", err
	}

	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			Organization: []string{"Test"},
		},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}

	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		return nil, "", err
	}

	pem := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return key, string(pem), nil
}

func TestWatcherStop(t *testing.T) {
	t.Parallel()

	t.Run("safe to call Stop more than once", func(t *testing.T) {
		w := &watcher{
			ch:   make(chan watch.Event, 1),
			done: make(chan struct{}),
		}

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.Stop()
		}()

		w.Stop()
		wg.Wait()
	})
}

func TestWatcherStopUnderBackpressure(t *testing.T) {
	w := &watcher{ch: make(chan watch.Event, 100), done: make(chan struct{})}
	for i := 0; i < 100; i++ {
		require.True(t, w.add(watch.Event{Type: watch.Added}))
	}
	go func() { _ = w.add(watch.Event{Type: watch.Added}) }() // would block on a full buffer
	stopped := make(chan struct{})
	go func() { w.Stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop deadlocked under a full buffer")
	}
}

func TestWatcherAdd(t *testing.T) {
	t.Parallel()

	w := &watcher{
		ch:   make(chan watch.Event, 3),
		done: make(chan struct{}),
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		w.add(watch.Event{
			Type: watch.Added,
			Object: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "obj1",
					Namespace: namespace,
				},
			},
		})
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		w.add(watch.Event{
			Type: watch.Added,
			Object: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "obj2",
					Namespace: namespace,
				},
			},
		})
	}()

	wg.Wait()
	w.Stop()

	var added []string
	for e := range w.ResultChan() {
		objMeta, err := meta.Accessor(e.Object)
		require.NoError(t, err)
		added = append(added, objMeta.GetName())
	}
	assert.Len(t, added, 2)
	assert.Contains(t, added, "obj1")
	assert.Contains(t, added, "obj2")

	assert.False(t, w.add(watch.Event{}))
	_, ok := <-w.ResultChan()
	assert.False(t, ok)
}

func TestStoreGet(t *testing.T) {
	t.Parallel()

	userID := "u-w7drc"
	authTokenID := "token-nh98r"
	kubeconfigID := "kubeconfig-49d5p"

	ctrl := gomock.NewController(t)
	userCache := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
	userCache.EXPECT().Get(gomock.Any()).DoAndReturn(func(name string) (*v3.User, error) {
		switch name {
		case userID:
			return &v3.User{}, nil
		case "error":
			return nil, fmt.Errorf("some error")
		default:
			return nil, apierrors.NewNotFound(gvr.GroupResource(), name)
		}
	}).AnyTimes()

	fieldMapJSON, err := fieldpath.NewSet(
		pathCMData,
		pathCMClustersField,
		pathCMCurrentContextField,
		pathCMDescriptionField,
		pathCMTTLField,
		pathCMPreferRancherProxyField,
		pathCMStatusConditionsField,
		pathCMStatusSummaryField,
		pathCMStatusTokensField,
		pathCMLabelKind,
		fieldpath.MakePathOrDie("metadata"),
		fieldpath.MakePathOrDie("type"),
	).ToJSON()
	assert.Nil(t, err)

	now := metav1.Now()

	defaultTTL := int64(43200)
	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kubeconfigID,
			Namespace: namespace,
			Labels: map[string]string{
				UserIDLabel: userID,
				KindLabel:   KindLabelValue,
			},
			Annotations: map[string]string{
				UIDAnnotation: string(uuid.NewUUID()),
				"custom":      "annotation",
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "management.cattle.io/v3",
					Kind:       "Token",
					Name:       "kubeconfig-u-w7drcgc66",
					UID:        uuid.NewUUID(),
				},
			},
			ManagedFields: []metav1.ManagedFieldsEntry{
				{
					Manager:    "kubeconfig",
					Operation:  "something",
					Time:       &now,
					FieldsType: "v1",
					FieldsV1: &metav1.FieldsV1{
						Raw: fieldMapJSON,
					},
				},
			},
		},
		Data: map[string]string{
			TTLField:                strconv.FormatInt(defaultTTL, 10),
			DescriptionField:        "test",
			CurrentContextField:     "c-m-tbgzfbgf",
			ClustersField:           `["c-m-tbgzfbgf","c-m-bxn2p7w6"]`,
			PreferRancherProxyField: "true",
		},
	}

	fieldKCJSON, err := fieldpath.NewSet(
		pathKConfigClustersField,
		pathKConfigCurrentContextField,
		pathKConfigDescriptionField,
		pathKConfigTTLField,
		pathKConfigPreferRancherProxyField,
		fieldpath.MakePathOrDie("metadata"),
		fieldpath.MakePathOrDie("type"),
	).ToJSON()
	assert.Nil(t, err)

	kcFields := []metav1.ManagedFieldsEntry{
		{
			Manager:    "kubeconfig",
			Operation:  "something",
			Time:       &now,
			FieldsType: "v1",
			FieldsV1: &metav1.FieldsV1{
				Raw: fieldKCJSON,
			},
		},
	}

	configMapCache := fake.NewMockCacheInterface[*corev1.ConfigMap](ctrl)
	configMapCache.EXPECT().Get(namespace, gomock.Any()).DoAndReturn(func(namespace, name string) (*corev1.ConfigMap, error) {
		switch name {
		case kubeconfigID:
			return configMap, nil
		default:
			return nil, apierrors.NewNotFound(gvr.GroupResource(), name)
		}
	}).AnyTimes()

	tokenManager := &fakeTokenManager{}

	ctx := userContext(userID, authTokenID)

	t.Run("admin gets kubeconfig", func(t *testing.T) {
		store := &Store{
			authorizer:     commonAuthorizer,
			configMapCache: configMapCache,
			userCache:      userCache,
			tokenMgr:       tokenManager,
		}

		ctx := userContext(adminID, "token-8wrqh")

		obj, err := store.Get(ctx, kubeconfigID, &metav1.GetOptions{})
		require.NoError(t, err)
		require.NotNil(t, obj)
		require.IsType(t, &ext.Kubeconfig{}, obj)

		kubeconfig := obj.(*ext.Kubeconfig)
		assert.Equal(t, configMap.Name, kubeconfig.Name)
		assert.Empty(t, kubeconfig.Namespace)

		require.NotNil(t, kubeconfig.Labels)
		assert.Equal(t, userID, kubeconfig.Labels[UserIDLabel])

		require.NotNil(t, kubeconfig.Annotations)
		assert.Empty(t, kubeconfig.Annotations[UIDAnnotation])
		assert.Equal(t, "annotation", kubeconfig.Annotations["custom"])

		assert.Equal(t, defaultTTL, kubeconfig.Spec.TTL)
		assert.Equal(t, configMap.Data[DescriptionField], kubeconfig.Spec.Description)
		assert.Equal(t, configMap.Data[CurrentContextField], kubeconfig.Spec.CurrentContext)
		require.NotNil(t, kubeconfig.Spec.PreferRancherProxy)
		assert.True(t, *kubeconfig.Spec.PreferRancherProxy)

		clustersValue, err := json.Marshal(kubeconfig.Spec.Clusters)
		require.NoError(t, err)
		assert.Equal(t, string(clustersValue), configMap.Data[ClustersField])

		assert.Equal(t, kubeconfig.ObjectMeta.ManagedFields, kcFields)
	})

	t.Run("user gets kubeconfig", func(t *testing.T) {
		store := &Store{
			authorizer:     commonAuthorizer,
			configMapCache: configMapCache,
			userCache:      userCache,
			tokenMgr:       tokenManager,
		}

		obj, err := store.Get(ctx, kubeconfigID, &metav1.GetOptions{})
		require.NoError(t, err)
		require.NotNil(t, obj)
		require.IsType(t, &ext.Kubeconfig{}, obj)

		kubeconfig := obj.(*ext.Kubeconfig)
		assert.Equal(t, kubeconfigID, kubeconfig.Name)
	})

	t.Run("user can't get other user's kubeconfig", func(t *testing.T) {
		oldConfigMap := configMap.DeepCopy()
		defer func() {
			configMap = oldConfigMap.DeepCopy()
		}()
		configMap.Labels[UserIDLabel] = "other-user"

		store := &Store{
			authorizer:     commonAuthorizer,
			configMapCache: configMapCache,
			userCache:      userCache,
			tokenMgr:       tokenManager,
		}

		obj, err := store.Get(ctx, kubeconfigID, &metav1.GetOptions{})
		require.Error(t, err)
		assert.True(t, apierrors.IsNotFound(err))
		require.Nil(t, obj)
	})

	t.Run("configmap client is used if options are set", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
			assert.Equal(t, "1", options.ResourceVersion)
			return configMap, nil
		}).AnyTimes()

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		obj, err := store.Get(ctx, kubeconfigID, &metav1.GetOptions{ResourceVersion: "1"})
		require.NoError(t, err)
		require.NotNil(t, obj)
		require.IsType(t, &ext.Kubeconfig{}, obj)

		kubeconfig := obj.(*ext.Kubeconfig)
		assert.Equal(t, kubeconfigID, kubeconfig.Name)
	})

	t.Run("not found error points to correct resource", func(t *testing.T) {
		store := &Store{
			authorizer:     commonAuthorizer,
			configMapCache: configMapCache,
			userCache:      userCache,
			tokenMgr:       tokenManager,
		}

		obj, err := store.Get(ctx, "non-existing", &metav1.GetOptions{})
		require.Error(t, err)
		require.Nil(t, obj)
		assert.True(t, apierrors.IsNotFound(err))

		statusErr, ok := err.(*apierrors.StatusError)
		require.True(t, ok)
		assert.Equal(t, gvr.Group, statusErr.Status().Details.Group)
		assert.Equal(t, ext.KubeconfigResourceName, statusErr.Status().Details.Kind)
		assert.Equal(t, "non-existing", statusErr.Status().Details.Name)
	})

	t.Run("backing forbidden keeps its status code and names the kubeconfig", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).Return(nil,
			apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, kubeconfigID, errors.New("denied")))

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		obj, err := store.Get(ctx, kubeconfigID, &metav1.GetOptions{ResourceVersion: "1"})
		require.Error(t, err)
		require.Nil(t, obj)
		assert.True(t, apierrors.IsForbidden(err), "backing 403 must stay 403, got %v", err)
		assert.NotContains(t, err.Error(), "configmap")

		statusErr, ok := err.(*apierrors.StatusError)
		require.True(t, ok)
		assert.Equal(t, gvr.Group, statusErr.Status().Details.Group)
		assert.Equal(t, ext.KubeconfigResourceName, statusErr.Status().Details.Kind)
		assert.Equal(t, kubeconfigID, statusErr.Status().Details.Name)
	})
}

func TestStoreList(t *testing.T) {
	t.Parallel()

	userID1 := "u-w7drc"
	userID2 := "u-2p7w6"
	kubeconfigID1 := "kubeconfig-49d5p"
	kubeconfigID2 := "kubeconfig-7kp6c"

	ctrl := gomock.NewController(t)
	userCache := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
	userCache.EXPECT().Get(gomock.Any()).DoAndReturn(func(name string) (*v3.User, error) {
		switch name {
		case userID1, userID2:
			return &v3.User{ObjectMeta: metav1.ObjectMeta{Name: name}}, nil
		case "error":
			return nil, fmt.Errorf("some error")
		default:
			return nil, apierrors.NewNotFound(gvr.GroupResource(), name)
		}
	}).AnyTimes()

	defaultTTL := int64(43200)
	configMap1 := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kubeconfigID1,
			Namespace: namespace,
			Labels: map[string]string{
				UserIDLabel: userID1,
				KindLabel:   KindLabelValue,
			},
			Annotations: map[string]string{
				UIDAnnotation: string(uuid.NewUUID()),
				"custom":      "annotation",
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "management.cattle.io/v3",
					Kind:       "Token",
					Name:       "kubeconfig-u-w7drcgc66",
					UID:        uuid.NewUUID(),
				},
			},
		},
		Data: map[string]string{
			TTLField:            strconv.FormatInt(defaultTTL, 10),
			DescriptionField:    "test1",
			CurrentContextField: "c-m-tbgzfbgf",
			ClustersField:       `["c-m-tbgzfbgf","c-m-bxn2p7w6"]`,
		},
	}
	configMap2 := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kubeconfigID2,
			Namespace: namespace,
			Labels: map[string]string{
				UserIDLabel: userID2,
				KindLabel:   KindLabelValue,
			},
			Annotations: map[string]string{
				UIDAnnotation: string(uuid.NewUUID()),
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "management.cattle.io/v3",
					Kind:       "Token",
					Name:       "kubeconfig-u-2p7w6gc66",
					UID:        uuid.NewUUID(),
				},
			},
		},
		Data: map[string]string{
			TTLField:            strconv.FormatInt(defaultTTL, 10),
			DescriptionField:    "test2",
			CurrentContextField: "c-m-tbgzfbgf",
			ClustersField:       `["c-m-tbgzfbgf"]`,
		},
	}

	configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
	configMapClient.EXPECT().List(namespace, gomock.Any()).DoAndReturn(func(namespace string, opts metav1.ListOptions) (*corev1.ConfigMapList, error) {
		labelSet, err := labels.ConvertSelectorToLabelsMap(opts.LabelSelector)
		require.NoError(t, err)

		var items []corev1.ConfigMap
		switch labelSet[UserIDLabel] {
		case userID1:
			items = []corev1.ConfigMap{*configMap1}
		case userID2:
			items = []corev1.ConfigMap{*configMap2}
		default:
			items = []corev1.ConfigMap{*configMap1, *configMap2}
		}

		return &corev1.ConfigMapList{
			ListMeta: metav1.ListMeta{
				ResourceVersion: "1",
			},
			Items: items,
		}, nil
	}).AnyTimes()

	tokenManager := &fakeTokenManager{}

	t.Run("admin lists kubeconfigs", func(t *testing.T) {
		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(adminID, "")

		obj, err := store.List(ctx, &metainternalversion.ListOptions{})
		require.NoError(t, err)
		require.NotNil(t, obj)
		require.IsType(t, &ext.KubeconfigList{}, obj)

		list := obj.(*ext.KubeconfigList)
		assert.Len(t, list.Items, 2)

		assert.Equal(t, configMap1.Name, list.Items[0].Name)
		assert.Equal(t, configMap2.Name, list.Items[1].Name)

		assert.NotEmpty(t, list.ResourceVersion)
	})

	t.Run("user lists kubeconfigs", func(t *testing.T) {
		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(userID1, "")

		obj, err := store.List(ctx, &metainternalversion.ListOptions{})
		require.NoError(t, err)
		require.NotNil(t, obj)
		require.IsType(t, &ext.KubeconfigList{}, obj)

		list := obj.(*ext.KubeconfigList)
		assert.Len(t, list.Items, 1)

		assert.Equal(t, configMap1.Name, list.Items[0].Name)

		assert.NotEmpty(t, list.ResourceVersion)
	})
}

func TestStoreWatch(t *testing.T) {
	t.Parallel()

	userID := "u-w7drc"
	kubeconfigID := "kubeconfig-49d5p"

	ctrl := gomock.NewController(t)
	userCache := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
	userCache.EXPECT().Get(gomock.Any()).DoAndReturn(func(name string) (*v3.User, error) {
		switch name {
		case userID:
			return &v3.User{ObjectMeta: metav1.ObjectMeta{Name: name}}, nil
		case "error":
			return nil, fmt.Errorf("some error")
		default:
			return nil, apierrors.NewNotFound(gvr.GroupResource(), name)
		}
	}).AnyTimes()

	defaultTTL := int64(43200)
	configMap1 := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kubeconfigID,
			Namespace: namespace,
			Labels: map[string]string{
				UserIDLabel: userID,
				KindLabel:   KindLabelValue,
			},
			Annotations: map[string]string{
				UIDAnnotation: string(uuid.NewUUID()),
				"custom":      "annotation",
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "management.cattle.io/v3",
					Kind:       "Token",
					Name:       "kubeconfig-u-w7drcgc66",
					UID:        uuid.NewUUID(),
				},
			},
		},
		Data: map[string]string{
			TTLField:            strconv.FormatInt(defaultTTL, 10),
			DescriptionField:    "test1",
			CurrentContextField: "c-m-tbgzfbgf",
			ClustersField:       `["c-m-tbgzfbgf","c-m-bxn2p7w6"]`,
		},
	}

	tokenManager := &fakeTokenManager{}

	t.Run("admin watches kubeconfigs", func(t *testing.T) {
		configMapWatcher := &watcher{
			ch:   make(chan watch.Event),
			done: make(chan struct{}),
		}
		defer configMapWatcher.Stop()

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Watch(namespace, gomock.Any()).DoAndReturn(func(namespace string, options metav1.ListOptions) (watch.Interface, error) {
			labelSet, err := labels.ConvertSelectorToLabelsMap(options.LabelSelector)
			require.NoError(t, err)
			assert.Equal(t, KindLabelValue, labelSet[KindLabel])
			assert.NotContains(t, labelSet, UserIDLabel)

			return configMapWatcher, nil
		}).AnyTimes()

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(adminID, "")

		watcher, err := store.Watch(ctx, &metainternalversion.ListOptions{})
		require.NoError(t, err)
		defer watcher.Stop()

		// Initial events.
		configMapWatcher.add(watch.Event{
			Type:   watch.Added,
			Object: configMap1,
		})

		event := <-watcher.ResultChan()
		require.Equal(t, watch.Added, event.Type)
		k, ok := event.Object.(*ext.Kubeconfig)
		require.True(t, ok)
		assert.Equal(t, configMap1.Name, k.Name)

		// Bookmark event with annotation indicating the end of initial events.
		configMapWatcher.add(watch.Event{
			Type: watch.Bookmark,
			Object: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					ResourceVersion: "1",
					Annotations: map[string]string{
						"k8s.io/initial-events-end": "true",
					},
				},
			},
		})
		event = <-watcher.ResultChan()
		require.Equal(t, watch.Bookmark, event.Type)
		k, ok = event.Object.(*ext.Kubeconfig)
		require.True(t, ok)
		assert.Equal(t, "1", k.ResourceVersion)
		assert.Equal(t, "true", k.Annotations["k8s.io/initial-events-end"])

		// Subsequent events.
		configMapWatcher.add(watch.Event{
			Type:   watch.Modified,
			Object: configMap1,
		})
		event = <-watcher.ResultChan()
		require.Equal(t, watch.Modified, event.Type)
		k, ok = event.Object.(*ext.Kubeconfig)
		require.True(t, ok)
		assert.Equal(t, configMap1.Name, k.Name)

		configMapWatcher.add(watch.Event{
			Type:   watch.Deleted,
			Object: configMap1,
		})
		event = <-watcher.ResultChan()
		require.Equal(t, watch.Deleted, event.Type)
		k, ok = event.Object.(*ext.Kubeconfig)
		require.True(t, ok)
		assert.Equal(t, configMap1.Name, k.Name)

		statusIn := &metav1.Status{
			Status:  metav1.StatusFailure,
			Message: "The resourceVersion for the provided watch is too old.",
			Reason:  metav1.StatusReasonExpired,
			Code:    http.StatusGone,
		}

		configMapWatcher.add(watch.Event{
			Type:   watch.Error,
			Object: statusIn,
		})

		event = <-watcher.ResultChan()
		require.Equal(t, watch.Error, event.Type)
		statusOut, ok := event.Object.(*metav1.Status)
		require.True(t, ok)
		require.NotNil(t, statusOut)
		assert.Equal(t, statusIn.Status, statusOut.Status)
		assert.Equal(t, statusIn.Message, statusOut.Message)
		assert.Equal(t, statusIn.Reason, statusOut.Reason)
		assert.Equal(t, statusIn.Code, statusOut.Code)

		// Not a Status error.
		configMapWatcher.add(watch.Event{
			Type: watch.Error,
		})

		event = <-watcher.ResultChan()
		require.Equal(t, watch.Error, event.Type)
		require.Nil(t, event.Object)

		// Add another bookmark after an error event.
		configMapWatcher.add(watch.Event{
			Type: watch.Bookmark,
			Object: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					ResourceVersion: "2",
				},
			},
		})
		event = <-watcher.ResultChan()
		require.Equal(t, watch.Bookmark, event.Type)
		k, ok = event.Object.(*ext.Kubeconfig)
		require.True(t, ok)
		assert.Equal(t, "2", k.ResourceVersion)
		assert.Empty(t, k.Annotations)

		// Bookmark with internal annotation must not leak cattle.io/uid;
		// only k8s.io/initial-events-end is allowed through.
		configMapWatcher.add(watch.Event{
			Type: watch.Bookmark,
			Object: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					ResourceVersion: "3",
					Annotations: map[string]string{
						"k8s.io/initial-events-end": "true",
						UIDAnnotation:               "some-uid",
					},
				},
			},
		})
		event = <-watcher.ResultChan()
		require.Equal(t, watch.Bookmark, event.Type)
		k, ok = event.Object.(*ext.Kubeconfig)
		require.True(t, ok)
		assert.Equal(t, "3", k.ResourceVersion)
		assert.Equal(t, "true", k.Annotations["k8s.io/initial-events-end"])
		assert.NotContains(t, k.Annotations, UIDAnnotation)

		// Unknown future event type must pass through with a non-nil object.
		futureConfigMap := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "future-cm"},
		}
		configMapWatcher.add(watch.Event{
			Type:   watch.EventType("FUTURE"),
			Object: futureConfigMap,
		})
		event = <-watcher.ResultChan()
		require.Equal(t, watch.EventType("FUTURE"), event.Type)
		require.NotNil(t, event.Object)
	})

	t.Run("user watches kubeconfigs", func(t *testing.T) {
		configMapWatcher := &watcher{
			ch:   make(chan watch.Event),
			done: make(chan struct{}),
		}
		defer configMapWatcher.Stop()

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Watch(namespace, gomock.Any()).DoAndReturn(func(namespace string, options metav1.ListOptions) (watch.Interface, error) {
			labelSet, err := labels.ConvertSelectorToLabelsMap(options.LabelSelector)
			require.NoError(t, err)
			assert.Equal(t, KindLabelValue, labelSet[KindLabel])
			assert.Equal(t, userID, labelSet[UserIDLabel])

			return configMapWatcher, nil
		}).AnyTimes()

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(userID, "")

		watcher, err := store.Watch(ctx, &metainternalversion.ListOptions{})
		require.NoError(t, err)
		defer watcher.Stop()

		configMapWatcher.add(watch.Event{
			Type:   watch.Added,
			Object: configMap1,
		})

		event := <-watcher.ResultChan()
		require.Equal(t, watch.Added, event.Type)
		k, ok := event.Object.(*ext.Kubeconfig)
		require.True(t, ok)
		assert.Equal(t, configMap1.Name, k.Name)
	})
}

type fakeUpdatedObjectInfo struct {
	obj           runtime.Object
	err           error
	preconditions *metav1.Preconditions
}

func (i *fakeUpdatedObjectInfo) Preconditions() *metav1.Preconditions {
	return i.preconditions
}

func (i *fakeUpdatedObjectInfo) UpdatedObject(ctx context.Context, oldObj runtime.Object) (newObj runtime.Object, err error) {
	return i.obj, i.err
}

func TestStoreUpdate(t *testing.T) {
	t.Parallel()

	userID := "u-w7drc"
	kubeconfigID := "kubeconfig-49d5p"

	ctrl := gomock.NewController(t)
	userCache := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
	userCache.EXPECT().Get(gomock.Any()).DoAndReturn(func(name string) (*v3.User, error) {
		switch name {
		case userID:
			return &v3.User{}, nil
		case "error":
			return nil, fmt.Errorf("some error")
		default:
			return nil, apierrors.NewNotFound(gvr.GroupResource(), name)
		}
	}).AnyTimes()

	oldConfigMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kubeconfigID,
			Namespace: namespace,
			Labels: map[string]string{
				UserIDLabel: userID,
				KindLabel:   KindLabelValue,
			},
			Annotations: map[string]string{
				UIDAnnotation: string(uuid.NewUUID()),
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "management.cattle.io/v3",
					Kind:       "Token",
					Name:       "kubeconfig-u-w7drcgc66",
					UID:        uuid.NewUUID(),
				},
			},
		},
		Data: map[string]string{
			TTLField:            "43200",
			DescriptionField:    "test",
			CurrentContextField: "c-m-tbgzfbgf",
			ClustersField:       `["c-m-tbgzfbgf","c-m-bxn2p7w6"]`,
		},
	}

	tokenManager := &fakeTokenManager{}

	t.Run("admin updates a kubeconfig", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
			return oldConfigMap.DeepCopy(), nil
		})
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(configMap *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			assert.Equal(t, "bar", configMap.Labels["foo"])
			assert.Equal(t, "bar", configMap.Annotations["foo"])
			assert.Equal(t, "updated", configMap.Data[DescriptionField])
			return configMap.DeepCopy(), nil
		})

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		createValidation := func(ctx context.Context, obj runtime.Object) error {
			assert.Fail(t, "createValidation should not be called")
			return nil
		}

		var updateValidationCalled bool
		updateValidation := func(ctx context.Context, obj, old runtime.Object) error {
			updateValidationCalled = true
			require.NotNil(t, obj)
			require.IsType(t, &ext.Kubeconfig{}, obj)
			require.NotNil(t, old)
			require.IsType(t, &ext.Kubeconfig{}, old)
			return nil
		}

		ctx := userContext(adminID, "")

		oldKubeconfig, err := store.fromConfigMap(oldConfigMap)
		assert.NoError(t, err)

		update := oldKubeconfig.DeepCopy()
		update.Spec.Description = "updated"
		update.Annotations["foo"] = "bar"
		update.Labels["foo"] = "bar"
		update.Finalizers = append(update.Finalizers, "foo/bar")
		objInfo := &fakeUpdatedObjectInfo{obj: update}

		options := &metav1.UpdateOptions{}

		obj, isCreated, err := store.Update(ctx, kubeconfigID, objInfo, createValidation, updateValidation, false, options)
		require.NoError(t, err)
		assert.NotNil(t, obj)
		assert.IsType(t, &ext.Kubeconfig{}, obj)
		assert.False(t, isCreated)

		assert.True(t, updateValidationCalled)

		newKubeconfig, ok := obj.(*ext.Kubeconfig)
		assert.True(t, ok)
		assert.Equal(t, "bar", newKubeconfig.Labels["foo"])
		assert.Equal(t, "bar", newKubeconfig.Annotations["foo"])
		assert.Equal(t, "updated", newKubeconfig.Spec.Description)
		require.Len(t, newKubeconfig.Finalizers, 1)
		assert.Equal(t, "foo/bar", newKubeconfig.Finalizers[0])
		require.Len(t, newKubeconfig.OwnerReferences, 1)
		assert.Equal(t, oldConfigMap.OwnerReferences[0].UID, newKubeconfig.OwnerReferences[0].UID)
	})
	t.Run("user updates their kubeconfig", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
			return oldConfigMap.DeepCopy(), nil
		})
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(configMap *corev1.ConfigMap) (*corev1.ConfigMap, error) {
			assert.Equal(t, "bar", configMap.Labels["foo"])
			assert.Equal(t, "bar", configMap.Annotations["foo"])
			assert.Equal(t, "updated", configMap.Data[DescriptionField])
			return configMap.DeepCopy(), nil
		})

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		createValidation := func(ctx context.Context, obj runtime.Object) error {
			assert.Fail(t, "createValidation should not be called")
			return nil
		}

		var updateValidationCalled bool
		updateValidation := func(ctx context.Context, obj, old runtime.Object) error {
			updateValidationCalled = true
			require.NotNil(t, obj)
			require.IsType(t, &ext.Kubeconfig{}, obj)
			require.NotNil(t, old)
			require.IsType(t, &ext.Kubeconfig{}, old)
			return nil
		}

		ctx := userContext(userID, "") // Kubeconfig owner.

		oldKubeconfig, err := store.fromConfigMap(oldConfigMap)
		assert.NoError(t, err)

		update := oldKubeconfig.DeepCopy()
		update.Spec.Description = "updated"
		update.Annotations["foo"] = "bar"
		update.Labels["foo"] = "bar"
		update.Finalizers = append(update.Finalizers, "foo/bar")
		objInfo := &fakeUpdatedObjectInfo{obj: update}

		options := &metav1.UpdateOptions{}

		obj, isCreated, err := store.Update(ctx, kubeconfigID, objInfo, createValidation, updateValidation, false, options)
		require.NoError(t, err)
		assert.NotNil(t, obj)
		assert.IsType(t, &ext.Kubeconfig{}, obj)
		assert.False(t, isCreated)

		assert.True(t, updateValidationCalled)

		newKubeconfig, ok := obj.(*ext.Kubeconfig)
		assert.True(t, ok)
		assert.Equal(t, "bar", newKubeconfig.Labels["foo"])
		assert.Equal(t, "bar", newKubeconfig.Annotations["foo"])
		assert.Equal(t, "updated", newKubeconfig.Spec.Description)
		require.Len(t, newKubeconfig.Finalizers, 1)
		assert.Equal(t, "foo/bar", newKubeconfig.Finalizers[0])
		require.Len(t, newKubeconfig.OwnerReferences, 1)
		assert.Equal(t, oldConfigMap.OwnerReferences[0].UID, newKubeconfig.OwnerReferences[0].UID)
	})

	t.Run("user can't update other user's kubeconfig", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
			return oldConfigMap.DeepCopy(), nil
		})

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext("not-an-owner", "")

		options := &metav1.UpdateOptions{}

		kubeconfig, isCreated, err := store.Update(ctx, kubeconfigID, nil, nil, nil, false, options)
		require.Error(t, err)
		assert.Nil(t, kubeconfig)
		assert.False(t, isCreated)
		assert.True(t, apierrors.IsNotFound(err))

		statusErr, ok := err.(*apierrors.StatusError)
		require.True(t, ok)
		assert.Equal(t, gvr.Group, statusErr.Status().Details.Group)
		assert.Equal(t, ext.KubeconfigResourceName, statusErr.Status().Details.Kind)
		assert.Equal(t, kubeconfigID, statusErr.Status().Details.Name)
	})
	t.Run("configMap doen't have correct kind label", func(t *testing.T) {
		oldConfigMap := oldConfigMap.DeepCopy()
		oldConfigMap.Labels[KindLabel] = "not-a-kubeconfig"
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
			return oldConfigMap.DeepCopy(), nil
		})

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(userID, "")

		options := &metav1.UpdateOptions{}

		kubeconfig, isCreated, err := store.Update(ctx, kubeconfigID, nil, nil, nil, false, options)
		require.Error(t, err)
		assert.Nil(t, kubeconfig)
		assert.False(t, isCreated)
		assert.True(t, apierrors.IsNotFound(err))

		statusErr, ok := err.(*apierrors.StatusError)
		require.True(t, ok)
		assert.Equal(t, gvr.Group, statusErr.Status().Details.Group)
		assert.Equal(t, ext.KubeconfigResourceName, statusErr.Status().Details.Kind)
		assert.Equal(t, kubeconfigID, statusErr.Status().Details.Name)
	})
	t.Run("configMap doen't exist", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
			return nil, apierrors.NewNotFound(gvr.GroupResource(), name)
		})

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(userID, "")

		options := &metav1.UpdateOptions{}

		kubeconfig, isCreated, err := store.Update(ctx, kubeconfigID, nil, nil, nil, false, options)
		require.Error(t, err)
		assert.Nil(t, kubeconfig)
		assert.False(t, isCreated)
		assert.True(t, apierrors.IsNotFound(err))

		statusErr, ok := err.(*apierrors.StatusError)
		require.True(t, ok)
		assert.Equal(t, gvr.Group, statusErr.Status().Details.Group)
		assert.Equal(t, ext.KubeconfigResourceName, statusErr.Status().Details.Kind)
		assert.Equal(t, kubeconfigID, statusErr.Status().Details.Name)
	})
	t.Run("immutable fields", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
			return oldConfigMap.DeepCopy(), nil
		}).AnyTimes()

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		updateValidation := func(ctx context.Context, obj, old runtime.Object) error { return nil }

		ctx := userContext(userID, "")

		options := &metav1.UpdateOptions{}

		oldKubeconfig, err := store.fromConfigMap(oldConfigMap)
		assert.NoError(t, err)

		t.Run("spec.clusters", func(t *testing.T) {
			newKubeconfig := oldKubeconfig.DeepCopy()
			newKubeconfig.Spec.Clusters = []string{"foo", "bar"}
			objInfo := &fakeUpdatedObjectInfo{obj: newKubeconfig}

			kubeconfig, isCreated, err := store.Update(ctx, kubeconfigID, objInfo, nil, updateValidation, false, options)
			require.Error(t, err)
			assert.Nil(t, kubeconfig)
			assert.False(t, isCreated)
			assert.True(t, apierrors.IsBadRequest(err))
		})
		t.Run("spec.currentContext", func(t *testing.T) {
			newKubeconfig := oldKubeconfig.DeepCopy()
			newKubeconfig.Spec.CurrentContext = "foo"
			objInfo := &fakeUpdatedObjectInfo{obj: newKubeconfig}

			kubeconfig, isCreated, err := store.Update(ctx, kubeconfigID, objInfo, nil, updateValidation, false, options)
			require.Error(t, err)
			assert.Nil(t, kubeconfig)
			assert.False(t, isCreated)
			assert.True(t, apierrors.IsBadRequest(err))
		})
		t.Run("spec.ttl", func(t *testing.T) {
			newKubeconfig := oldKubeconfig.DeepCopy()
			newKubeconfig.Spec.TTL = oldKubeconfig.Spec.TTL + 1
			objInfo := &fakeUpdatedObjectInfo{obj: newKubeconfig}

			kubeconfig, isCreated, err := store.Update(ctx, kubeconfigID, objInfo, nil, updateValidation, false, options)
			require.Error(t, err)
			assert.Nil(t, kubeconfig)
			assert.False(t, isCreated)
			assert.True(t, apierrors.IsBadRequest(err))
		})
		t.Run("spec.includeDefaultEntry", func(t *testing.T) {
			newKubeconfig := oldKubeconfig.DeepCopy()
			newKubeconfig.Spec.IncludeDefaultEntry = ptr.To(false)
			objInfo := &fakeUpdatedObjectInfo{obj: newKubeconfig}

			kubeconfig, isCreated, err := store.Update(ctx, kubeconfigID, objInfo, nil, updateValidation, false, options)
			require.Error(t, err)
			assert.Nil(t, kubeconfig)
			assert.False(t, isCreated)
			assert.True(t, apierrors.IsBadRequest(err))
		})
	})
	t.Run("spec.preferRancherProxy", func(t *testing.T) {
		tests := []struct {
			desc    string
			stored  *bool // Nil for a kubeconfig created before the field was added.
			value   *bool
			wantErr bool
		}{
			{desc: "false changed to true is rejected", stored: ptr.To(false), value: ptr.To(true), wantErr: true},
			{desc: "true changed to false is rejected", stored: ptr.To(true), value: ptr.To(false), wantErr: true},
			{desc: "value set on a kubeconfig without one is rejected", value: ptr.To(false), wantErr: true},
			{desc: "unchanged false is kept", stored: ptr.To(false), value: ptr.To(false)},
			{desc: "unchanged true is kept", stored: ptr.To(true), value: ptr.To(true)},
			{desc: "unset keeps the stored value", stored: ptr.To(true)},
			{desc: "unset on a kubeconfig without a value", value: nil},
		}

		for _, tt := range tests {
			t.Run(tt.desc, func(t *testing.T) {
				storedConfigMap := oldConfigMap.DeepCopy()
				if tt.stored != nil {
					storedConfigMap.Data[PreferRancherProxyField] = strconv.FormatBool(*tt.stored)
				}

				configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
				configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
					return storedConfigMap.DeepCopy(), nil
				})
				if !tt.wantErr {
					configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(configMap *corev1.ConfigMap) (*corev1.ConfigMap, error) {
						assert.Equal(t, storedConfigMap.Data[PreferRancherProxyField], configMap.Data[PreferRancherProxyField])
						assert.Equal(t, "updated", configMap.Data[DescriptionField])
						return configMap.DeepCopy(), nil
					})
				}

				store := &Store{
					authorizer:      commonAuthorizer,
					configMapClient: configMapClient,
					userCache:       userCache,
					tokenMgr:        tokenManager,
				}

				updateValidation := func(ctx context.Context, obj, old runtime.Object) error { return nil }

				ctx := userContext(userID, "")

				oldKubeconfig, err := store.fromConfigMap(storedConfigMap)
				require.NoError(t, err)

				update := oldKubeconfig.DeepCopy()
				update.Spec.Description = "updated"
				update.Spec.PreferRancherProxy = tt.value
				objInfo := &fakeUpdatedObjectInfo{obj: update}

				obj, isCreated, err := store.Update(ctx, kubeconfigID, objInfo, nil, updateValidation, false, &metav1.UpdateOptions{})
				assert.False(t, isCreated)
				if tt.wantErr {
					require.Error(t, err)
					assert.Nil(t, obj)
					assert.True(t, apierrors.IsBadRequest(err))
					assert.ErrorContains(t, err, "spec.preferRancherProxy is immutable")
					return
				}

				require.NoError(t, err)
				updated := obj.(*ext.Kubeconfig)
				assert.Equal(t, tt.stored, updated.Spec.PreferRancherProxy)
				assert.Equal(t, "updated", updated.Spec.Description)
			})
		}
	})
	t.Run("spec.includeDefaultEntry", func(t *testing.T) {
		tests := []struct {
			desc    string
			stored  *bool // Nil when the field was omitted on create.
			value   *bool
			wantErr bool
		}{
			{desc: "false changed to true is rejected", stored: ptr.To(false), value: ptr.To(true), wantErr: true},
			{desc: "true changed to false is rejected", stored: ptr.To(true), value: ptr.To(false), wantErr: true},
			{desc: "value set on a kubeconfig without one is rejected", value: ptr.To(false), wantErr: true},
			{desc: "unchanged false is kept", stored: ptr.To(false), value: ptr.To(false)},
			{desc: "unchanged true is kept", stored: ptr.To(true), value: ptr.To(true)},
			{desc: "unset keeps the stored value", stored: ptr.To(true)},
			{desc: "unset on a kubeconfig without a value", value: nil},
		}

		for _, tt := range tests {
			t.Run(tt.desc, func(t *testing.T) {
				storedConfigMap := oldConfigMap.DeepCopy()
				if tt.stored != nil {
					storedConfigMap.Data[IncludeDefaultEntryField] = strconv.FormatBool(*tt.stored)
				}

				configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
				configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
					return storedConfigMap.DeepCopy(), nil
				})
				if !tt.wantErr {
					configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(configMap *corev1.ConfigMap) (*corev1.ConfigMap, error) {
						assert.Equal(t, storedConfigMap.Data[IncludeDefaultEntryField], configMap.Data[IncludeDefaultEntryField])
						assert.Equal(t, "updated", configMap.Data[DescriptionField])
						return configMap.DeepCopy(), nil
					})
				}

				store := &Store{
					authorizer:      commonAuthorizer,
					configMapClient: configMapClient,
					userCache:       userCache,
					tokenMgr:        tokenManager,
				}

				updateValidation := func(ctx context.Context, obj, old runtime.Object) error { return nil }

				ctx := userContext(userID, "")

				oldKubeconfig, err := store.fromConfigMap(storedConfigMap)
				require.NoError(t, err)

				update := oldKubeconfig.DeepCopy()
				update.Spec.Description = "updated"
				update.Spec.IncludeDefaultEntry = tt.value
				objInfo := &fakeUpdatedObjectInfo{obj: update}

				obj, isCreated, err := store.Update(ctx, kubeconfigID, objInfo, nil, updateValidation, false, &metav1.UpdateOptions{})
				assert.False(t, isCreated)
				if tt.wantErr {
					require.Error(t, err)
					assert.Nil(t, obj)
					assert.True(t, apierrors.IsBadRequest(err))
					assert.ErrorContains(t, err, "spec.includeDefaultEntry is immutable")
					return
				}

				require.NoError(t, err)
				updated := obj.(*ext.Kubeconfig)
				assert.Equal(t, tt.stored, updated.Spec.IncludeDefaultEntry)
				assert.Equal(t, "updated", updated.Spec.Description)
			})
		}
	})
	t.Run("dryRun", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
			return oldConfigMap.DeepCopy(), nil
		})
		configMapClient.EXPECT().Update(gomock.Any()).Times(0)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		var updateValidationCalled bool
		updateValidation := func(ctx context.Context, obj, old runtime.Object) error {
			updateValidationCalled = true
			require.NotNil(t, obj)
			require.IsType(t, &ext.Kubeconfig{}, obj)
			require.NotNil(t, old)
			require.IsType(t, &ext.Kubeconfig{}, old)
			return nil
		}

		ctx := userContext(userID, "") // Kubeconfig owner.

		oldKubeconfig, err := store.fromConfigMap(oldConfigMap)
		assert.NoError(t, err)

		newKubeconfig := oldKubeconfig.DeepCopy()
		newKubeconfig.Spec.Description = "updated"
		newKubeconfig.Annotations["foo"] = "bar"
		newKubeconfig.Labels["foo"] = "bar"
		objInfo := &fakeUpdatedObjectInfo{obj: newKubeconfig}

		options := &metav1.UpdateOptions{
			DryRun: []string{metav1.DryRunAll},
		}

		kubeconfig, isCreated, err := store.Update(ctx, kubeconfigID, objInfo, nil, updateValidation, false, options)
		require.NoError(t, err)
		assert.NotNil(t, kubeconfig)
		assert.IsType(t, &ext.Kubeconfig{}, kubeconfig)
		assert.False(t, isCreated)

		assert.True(t, updateValidationCalled)

		assert.Equal(t, "bar", newKubeconfig.Labels["foo"])
		assert.Equal(t, "bar", newKubeconfig.Annotations["foo"])
		assert.Equal(t, "updated", newKubeconfig.Spec.Description)
	})
	t.Run("backing configmap conflict returns 409", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
			return oldConfigMap.DeepCopy(), nil
		})
		configMapClient.EXPECT().Update(gomock.Any()).Return(nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, kubeconfigID, errors.New("rv stale")))

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(userID, "")

		oldKubeconfig, err := store.fromConfigMap(oldConfigMap)
		require.NoError(t, err)

		update := oldKubeconfig.DeepCopy()
		update.Spec.Description = "updated"
		objInfo := &fakeUpdatedObjectInfo{obj: update}

		options := &metav1.UpdateOptions{}

		obj, isCreated, err := store.Update(ctx, kubeconfigID, objInfo, nil, nil, false, options)
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.False(t, isCreated)
		assert.True(t, apierrors.IsConflict(err), "expected Conflict, got %v", err)
		assert.False(t, apierrors.IsInternalError(err), "expected not InternalError, got %v", err)
	})
	t.Run("stale resourceVersion yields conflict", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
			return oldConfigMap.DeepCopy(), nil
		})

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(userID, "")

		oldKubeconfig, err := store.fromConfigMap(oldConfigMap)
		require.NoError(t, err)

		update := oldKubeconfig.DeepCopy()
		update.ResourceVersion = "stale" // differs from oldConfigMap.ResourceVersion ("")
		update.Spec.Description = "updated"
		objInfo := &fakeUpdatedObjectInfo{obj: update}

		obj, isCreated, err := store.Update(ctx, kubeconfigID, objInfo, nil, nil, false, &metav1.UpdateOptions{})
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.False(t, isCreated)
		assert.True(t, apierrors.IsConflict(err), "stale resourceVersion must yield 409 Conflict, got %v", err)
		assert.False(t, apierrors.IsInternalError(err), "expected not InternalError, got %v", err)
	})
	t.Run("stale UID precondition yields conflict", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
			return oldConfigMap.DeepCopy(), nil
		})

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(userID, "")

		oldKubeconfig, err := store.fromConfigMap(oldConfigMap)
		require.NoError(t, err)

		update := oldKubeconfig.DeepCopy()
		update.Spec.Description = "updated"
		staleUID := types.UID("stale-uid")
		objInfo := &fakeUpdatedObjectInfo{
			obj:           update,
			preconditions: &metav1.Preconditions{UID: &staleUID},
		}

		obj, isCreated, err := store.Update(ctx, kubeconfigID, objInfo, nil, nil, false, &metav1.UpdateOptions{})
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.False(t, isCreated)
		assert.True(t, apierrors.IsConflict(err), "stale UID precondition must yield 409 Conflict, got %v", err)
		assert.False(t, apierrors.IsInternalError(err), "expected not InternalError, got %v", err)
	})
	t.Run("double update yields exactly one Updated condition", func(t *testing.T) {
		current := oldConfigMap.DeepCopy()

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).DoAndReturn(
			func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
				return current.DeepCopy(), nil
			}).Times(2)
		configMapClient.EXPECT().Update(gomock.Any()).DoAndReturn(
			func(configMap *corev1.ConfigMap) (*corev1.ConfigMap, error) {
				updated := configMap.DeepCopy()
				current = updated
				return updated, nil
			}).Times(2)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(adminID, "")

		kc, err := store.fromConfigMap(oldConfigMap)
		require.NoError(t, err)

		up1 := kc.DeepCopy()
		up1.Spec.Description = "first"
		obj1, _, err := store.Update(ctx, kubeconfigID, &fakeUpdatedObjectInfo{obj: up1}, nil, nil, false, &metav1.UpdateOptions{})
		require.NoError(t, err)

		kc2, ok := obj1.(*ext.Kubeconfig)
		require.True(t, ok)

		var ts1 metav1.Time
		for _, c := range kc2.Status.Conditions {
			if c.Type == UpdatedCond {
				ts1 = c.LastTransitionTime
				break
			}
		}
		require.False(t, ts1.IsZero(), "Updated condition must have a non-zero timestamp after first update")

		// metav1.Time serializes at second precision through the ConfigMap JSON
		// round-trip, so we must cross a second boundary to observe advancement.
		time.Sleep(1100 * time.Millisecond)

		up2 := kc2.DeepCopy()
		up2.Spec.Description = "second"
		obj2, _, err := store.Update(ctx, kubeconfigID, &fakeUpdatedObjectInfo{obj: up2}, nil, nil, false, &metav1.UpdateOptions{})
		require.NoError(t, err)

		final, ok := obj2.(*ext.Kubeconfig)
		require.True(t, ok)

		var updatedCount int
		var ts2 metav1.Time
		for _, c := range final.Status.Conditions {
			if c.Type == UpdatedCond {
				updatedCount++
				ts2 = c.LastTransitionTime
			}
		}
		assert.Equal(t, 1, updatedCount, "expected exactly one Updated condition, got %d", updatedCount)
		assert.True(t, ts2.After(ts1.Time), "Updated condition LastTransitionTime must advance on each update (ts1=%v ts2=%v)", ts1, ts2)
	})
	t.Run("backing forbidden on get keeps its status code", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).Return(nil,
			apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, kubeconfigID, errors.New("denied")))

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		oldKubeconfig, err := store.fromConfigMap(oldConfigMap)
		require.NoError(t, err)
		objInfo := &fakeUpdatedObjectInfo{obj: oldKubeconfig.DeepCopy()}

		obj, isCreated, err := store.Update(userContext(userID, ""), kubeconfigID, objInfo, nil, nil, false, &metav1.UpdateOptions{})
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.False(t, isCreated)
		assert.True(t, apierrors.IsForbidden(err), "backing 403 must stay 403, got %v", err)
		assert.NotContains(t, err.Error(), "configmap")
	})
	t.Run("status error from updated object keeps its status code", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).Return(oldConfigMap.DeepCopy(), nil)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		objInfo := &fakeUpdatedObjectInfo{err: apierrors.NewBadRequest("malformed patch")}

		obj, isCreated, err := store.Update(userContext(userID, ""), kubeconfigID, objInfo, nil, nil, false, &metav1.UpdateOptions{})
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.False(t, isCreated)
		assert.True(t, apierrors.IsBadRequest(err), "patch 400 must stay 400, got %v", err)
	})
	t.Run("wrapped status error from update validation keeps its status code", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).Return(oldConfigMap.DeepCopy(), nil)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		oldKubeconfig, err := store.fromConfigMap(oldConfigMap)
		require.NoError(t, err)
		update := oldKubeconfig.DeepCopy()
		update.Spec.Description = "updated"
		updateValidation := func(ctx context.Context, obj, old runtime.Object) error {
			return fmt.Errorf("admission: %w", apierrors.NewForbidden(gvr.GroupResource(), kubeconfigID, errors.New("denied")))
		}

		obj, _, err := store.Update(userContext(userID, ""), kubeconfigID, &fakeUpdatedObjectInfo{obj: update}, nil, updateValidation, false, &metav1.UpdateOptions{})
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.True(t, apierrors.IsForbidden(err), "wrapped 403 must stay 403, got %v", err)
	})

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

func TestMapBackingError(t *testing.T) {
	t.Parallel()

	gr := gvr.GroupResource()

	assert.Nil(t, mapBackingError(nil, "kc-1"))

	conflict := apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, "cc-x", errors.New("rv stale"))
	got := mapBackingError(conflict, "kc-1")
	require.True(t, apierrors.IsConflict(got))
	statusErr, ok := got.(apierrors.APIStatus)
	require.True(t, ok)
	details := statusErr.Status().Details
	require.NotNil(t, details)
	assert.Equal(t, gr.Group, details.Group)
	assert.Equal(t, gr.Resource, details.Kind)
	assert.Equal(t, "kc-1", details.Name)

	nf := apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, "cc-x")
	assert.True(t, apierrors.IsNotFound(mapBackingError(nf, "kc-1")))

	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "cc-x", errors.New("denied"))
	assert.True(t, apierrors.IsForbidden(mapBackingError(forbidden, "kc-1")))

	other := errors.New("boom")
	assert.True(t, apierrors.IsInternalError(mapBackingError(other, "kc-1")))

	alreadyExists := apierrors.NewAlreadyExists(schema.GroupResource{Resource: "configmaps"}, "cc-x")
	assert.True(t, apierrors.IsAlreadyExists(mapBackingError(alreadyExists, "kc-1")))

	invalid := apierrors.NewInvalid(schema.GroupKind{Group: "configmaps"}, "cc-x", nil)
	assert.True(t, apierrors.IsInvalid(mapBackingError(invalid, "kc-1")))

	badRequest := apierrors.NewBadRequest("configmap is misconfigured")
	assert.True(t, apierrors.IsBadRequest(mapBackingError(badRequest, "kc-1")))

	tooManyRequests := apierrors.NewTooManyRequests("configmap throttled", 42)
	assert.True(t, apierrors.IsTooManyRequests(mapBackingError(tooManyRequests, "kc-1")))

	serviceUnavailable := apierrors.NewServiceUnavailable("configmap store down")
	assert.True(t, apierrors.IsServiceUnavailable(mapBackingError(serviceUnavailable, "kc-1")))

	for _, in := range []error{conflict, nf, forbidden, other, alreadyExists, invalid, badRequest, tooManyRequests, serviceUnavailable} {
		assert.NotContains(t, mapBackingError(in, "kc-1").Error(), "configmap")
	}

	// R3-F2: 429 RetryAfterSeconds must be preserved in the mapped error.
	tooManyRequestsWithRetry := apierrors.NewTooManyRequests("configmap throttled", 15)
	gotTMR := mapBackingError(tooManyRequestsWithRetry, "kc-1")
	require.True(t, apierrors.IsTooManyRequests(gotTMR), "must remain TooManyRequests")
	tooManyStatus, ok := gotTMR.(apierrors.APIStatus)
	require.True(t, ok)
	require.NotNil(t, tooManyStatus.Status().Details)
	assert.Equal(t, int32(15), tooManyStatus.Status().Details.RetryAfterSeconds, "RetryAfterSeconds must be preserved")

	// R3-F3: Forbidden with causes must propagate those causes while remaining Forbidden
	// and not leaking the backing resource's identity in the top-level message.
	forbiddenWithCause := apierrors.NewForbidden(
		schema.GroupResource{Resource: "configmaps"},
		"cc-x",
		errors.New("quota exceeded"),
	)
	forbiddenWithCause.ErrStatus.Details = &metav1.StatusDetails{
		Causes: []metav1.StatusCause{
			{Type: metav1.CauseTypeFieldValueInvalid, Message: "cpu quota exceeded", Field: "spec.cpu"},
		},
	}
	gotForbidden := mapBackingError(forbiddenWithCause, "kc-1")
	require.True(t, apierrors.IsForbidden(gotForbidden), "must remain Forbidden")
	forbiddenStatus, ok := gotForbidden.(apierrors.APIStatus)
	require.True(t, ok)
	assert.NotContains(t, forbiddenStatus.Status().Message, "configmap", "top-level message must not leak backing identity")
	forbiddenDetails := forbiddenStatus.Status().Details
	require.NotNil(t, forbiddenDetails)
	require.NotEmpty(t, forbiddenDetails.Causes, "field-level causes must be preserved")
	assert.Equal(t, "spec.cpu", forbiddenDetails.Causes[0].Field)
	assert.Contains(t, forbiddenStatus.Status().Message, "spec.cpu: cpu quota exceeded", "cause text must reach the message")

	// F4: Invalid backing error with field-level causes must propagate non-empty
	// Details.Causes and the error must be re-scoped to the Kubeconfig GroupKind.
	invalidWithCause := apierrors.NewInvalid(
		schema.GroupKind{Group: "core", Kind: "ConfigMap"},
		"cc-x",
		field.ErrorList{
			{Type: field.ErrorTypeInvalid, Field: "data.foo", Detail: "must be a number"},
		},
	)
	gotInvalid := mapBackingError(invalidWithCause, "kc-1")
	require.True(t, apierrors.IsInvalid(gotInvalid), "re-mapped error must still be Invalid")
	invalidStatus, ok := gotInvalid.(apierrors.APIStatus)
	require.True(t, ok)
	invalidDetails := invalidStatus.Status().Details
	require.NotNil(t, invalidDetails)
	assert.Equal(t, gvr.Group, invalidDetails.Group, "GroupKind must be re-scoped to kubeconfigs")
	assert.Equal(t, Kind, invalidDetails.Kind, "Kind must be Kubeconfig")
	assert.Equal(t, "kc-1", invalidDetails.Name)
	require.NotEmpty(t, invalidDetails.Causes, "field-level causes must be preserved")
	assert.Equal(t, "data.foo", invalidDetails.Causes[0].Field)

	// A ValidatingAdmissionPolicy denial is an Invalid error whose single cause
	// has no Type and no Field. The cause message must reach the client as
	// written, not as apimachinery's "unhandled error code" placeholder.
	denial := "ValidatingAdmissionPolicy 'block-delete' with binding 'block-delete' denied request: blocked"
	admissionDenied := apierrors.NewInvalid(schema.GroupKind{Group: "core", Kind: "ConfigMap"}, "cc-x", nil)
	admissionDenied.ErrStatus.Details.Causes = []metav1.StatusCause{{Message: denial}}
	gotDenied := mapBackingError(admissionDenied, "kc-1")
	require.True(t, apierrors.IsInvalid(gotDenied), "admission denial must remain Invalid")
	deniedStatus, ok := gotDenied.(apierrors.APIStatus)
	require.True(t, ok)
	assert.Contains(t, deniedStatus.Status().Message, denial)
	assert.NotContains(t, deniedStatus.Status().Message, "unhandled error code")
	require.Len(t, deniedStatus.Status().Details.Causes, 1)
	assert.Equal(t, denial, deniedStatus.Status().Details.Causes[0].Message)

	// R4-F2: wrapped status errors must be classified and have their details extracted
	// the same as unwrapped ones; the Is* predicates see through wrapping, so statusDetails
	// must too.
	wrappedForbidden := fmt.Errorf("wrapped: %w", forbiddenWithCause)
	gotWrappedForbidden := mapBackingError(wrappedForbidden, "kc-1")
	require.True(t, apierrors.IsForbidden(gotWrappedForbidden), "wrapped Forbidden must classify as Forbidden")
	wrappedForbiddenStatus, ok := gotWrappedForbidden.(apierrors.APIStatus)
	require.True(t, ok)
	assert.NotContains(t, wrappedForbiddenStatus.Status().Message, "configmap", "top-level message must not leak backing identity")
	wrappedForbiddenDetails := wrappedForbiddenStatus.Status().Details
	require.NotNil(t, wrappedForbiddenDetails)
	require.NotEmpty(t, wrappedForbiddenDetails.Causes, "causes must survive wrapping")
	assert.Equal(t, "spec.cpu", wrappedForbiddenDetails.Causes[0].Field)
}

func TestStoreDelete(t *testing.T) {
	t.Parallel()

	kubeconfigID := "kubeconfig-49d5p"

	ctrl := gomock.NewController(t)
	userCache := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
	userCache.EXPECT().Get(gomock.Any()).DoAndReturn(func(name string) (*v3.User, error) {
		switch name {
		case userID:
			return &v3.User{}, nil
		case "error":
			return nil, fmt.Errorf("some error")
		default:
			return nil, apierrors.NewNotFound(gvr.GroupResource(), name)
		}
	}).AnyTimes()

	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kubeconfigID,
			Namespace: namespace,
			Labels: map[string]string{
				UserIDLabel: userID,
				KindLabel:   KindLabelValue,
			},
			Annotations: map[string]string{
				UIDAnnotation: string(uuid.NewUUID()),
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "management.cattle.io/v3",
					Kind:       "Token",
					Name:       "kubeconfig-u-w7drcgc66",
					UID:        uuid.NewUUID(),
				},
			},
		},
		Data: map[string]string{
			TTLField:            "43200",
			DescriptionField:    "test",
			CurrentContextField: "c-m-tbgzfbgf",
			ClustersField:       `["c-m-tbgzfbgf","c-m-bxn2p7w6"]`,
		},
	}

	tokenManager := &fakeTokenManager{}

	t.Run("admin deletes a kubeconfig", func(t *testing.T) {
		var deleteValidationCalled bool
		deleteValidation := func(ctx context.Context, obj runtime.Object) error {
			deleteValidationCalled = true
			return nil
		}
		deleteOptions := &metav1.DeleteOptions{
			GracePeriodSeconds: ptr.To(int64(60)),
		}

		tokenID1 := "kubeconfig-" + adminID + "agc66"
		tokenID2 := "kubeconfig-" + adminID + "d12fg"

		// Inject token IDs into configMap status so delete() finds them.
		cm := configMap.DeepCopy()
		cm.Data[StatusTokensField] = `["` + tokenID1 + `","` + tokenID2 + `"]`

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, gomock.Any(), gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
			return cm, nil
		}).Times(1)
		configMapClient.EXPECT().Delete(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options *metav1.DeleteOptions) error {
			assert.Equal(t, deleteOptions, options)
			return nil
		}).Times(1)

		var deletedTokens []string
		extTokenStore := &fakeTokenStore{
			deleteFunc: func(name string, options *metav1.DeleteOptions) error {
				deletedTokens = append(deletedTokens, name)
				assert.Contains(t, []string{tokenID1, tokenID2}, name)
				assert.Equal(t, deleteOptions.GracePeriodSeconds, options.GracePeriodSeconds)
				assert.Equal(t, deleteOptions.PropagationPolicy, options.PropagationPolicy)
				assert.Equal(t, deleteOptions.DryRun, options.DryRun)
				return nil
			},
		}

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      extTokenStore,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(adminID, "")

		obj, _, err := store.Delete(ctx, kubeconfigID, deleteValidation, deleteOptions)
		require.NoError(t, err)
		require.NotNil(t, obj)
		require.IsType(t, &ext.Kubeconfig{}, obj)

		kubeconfig := obj.(*ext.Kubeconfig)
		assert.Equal(t, kubeconfigID, kubeconfig.Name)

		assert.True(t, deleteValidationCalled)
		assert.Len(t, deletedTokens, 2)
	})
	t.Run("token delete failure leaves configmap intact and is retryable", func(t *testing.T) {
		cm := configMap.DeepCopy()
		cm.Data[StatusTokensField] = `["kubeconfig-a","kubeconfig-b"]`

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		// Delete must be called exactly once — on the retry, after the token store recovers.
		// If the first (failing) call incorrectly reaches the ConfigMap delete, gomock panics
		// with "called more times than expected".
		configMapClient.EXPECT().Delete(namespace, cm.Name, gomock.Any()).Return(nil).Times(1)

		tokensFailing := true
		recovering := &fakeTokenStore{deleteFunc: func(name string, _ *metav1.DeleteOptions) error {
			if tokensFailing {
				return apierrors.NewInternalError(errors.New("etcd down"))
			}
			return nil
		}}
		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      recovering,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		kc, convErr := store.fromConfigMap(cm)
		require.NoError(t, convErr)
		_, _, err := store.delete(context.Background(), kc, cm, nil, &metav1.DeleteOptions{})
		require.Error(t, err)

		tokensFailing = false
		_, _, err = store.delete(context.Background(), kc, cm, nil, &metav1.DeleteOptions{})
		require.NoError(t, err)
	})
	t.Run("stale UID precondition has zero side effects", func(t *testing.T) {
		cm := configMap.DeepCopy()
		cm.Data[StatusTokensField] = `["kubeconfig-a","kubeconfig-b"]`

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Delete(namespace, gomock.Any(), gomock.Any()).Times(0)

		var tokenDeleteCalled bool
		ts := &fakeTokenStore{deleteFunc: func(name string, _ *metav1.DeleteOptions) error {
			tokenDeleteCalled = true
			return nil
		}}
		staleUID := uuid.NewUUID()
		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      ts,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}
		kc, convErr := store.fromConfigMap(cm)
		require.NoError(t, convErr)
		_, _, err := store.delete(context.Background(), kc, cm, nil, &metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &staleUID},
		})
		require.Error(t, err)
		assert.True(t, apierrors.IsConflict(err))
		assert.False(t, tokenDeleteCalled)
	})
	t.Run("configmap delete failure after token deletion is retryable", func(t *testing.T) {
		cm := configMap.DeepCopy()
		cm.Data[StatusTokensField] = `["kubeconfig-a","kubeconfig-b"]`

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		var cmDeleteCount int
		configMapClient.EXPECT().Delete(namespace, cm.Name, gomock.Any()).DoAndReturn(
			func(_, _ string, _ *metav1.DeleteOptions) error {
				cmDeleteCount++
				if cmDeleteCount == 1 {
					return apierrors.NewInternalError(errors.New("transient"))
				}
				return nil
			}).Times(2)

		v3TokenClient := fake.NewMockNonNamespacedClientInterface[*v3.Token, *v3.TokenList](ctrl)
		v3TokenClient.EXPECT().Delete(gomock.Any(), gomock.Any()).
			Return(apierrors.NewNotFound(schema.GroupResource{Resource: "tokens"}, "")).
			AnyTimes()

		var tokenDeleteCount int
		ts := &fakeTokenStore{deleteFunc: func(name string, _ *metav1.DeleteOptions) error {
			tokenDeleteCount++
			if tokenDeleteCount > 2 {
				// Second call: tokens were already deleted on the first attempt.
				return apierrors.NewNotFound(schema.GroupResource{Resource: "tokens"}, name)
			}
			return nil
		}}
		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      ts,
			v3Tokens:        v3TokenClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		kc, convErr := store.fromConfigMap(cm)
		require.NoError(t, convErr)
		_, _, err := store.delete(context.Background(), kc, cm, nil, &metav1.DeleteOptions{})
		require.Error(t, err)

		_, _, err = store.delete(context.Background(), kc, cm, nil, &metav1.DeleteOptions{})
		require.NoError(t, err)
		assert.Equal(t, 4, tokenDeleteCount)
	})
	t.Run("configmap conflict after token deletion reports already-revoked tokens", func(t *testing.T) {
		cm := configMap.DeepCopy()
		cm.Data[StatusTokensField] = `["kubeconfig-tok-conflict-1"]`

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Delete(namespace, cm.Name, gomock.Any()).Return(
			apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, cm.Name, errors.New("rv stale")),
		).Times(1)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      &fakeTokenStore{},
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		kc, convErr := store.fromConfigMap(cm)
		require.NoError(t, convErr)
		_, _, err := store.delete(context.Background(), kc, cm, nil, &metav1.DeleteOptions{})
		require.Error(t, err)
		assert.True(t, apierrors.IsConflict(err), "must be Conflict after tokens were deleted, got %v", err)
		assert.Contains(t, err.Error(), "the object has been modified", "error must include the standard optimistic-lock message")
		assert.Contains(t, err.Error(), "already revoked", "error must mention that tokens are already revoked")
	})
	t.Run("configmap already garbage-collected after token deletion reports success", func(t *testing.T) {
		cm := configMap.DeepCopy()
		cm.Data[StatusTokensField] = `["token-gone"]`
		cm.OwnerReferences = append(cm.OwnerReferences, metav1.OwnerReference{
			APIVersion: "v1",
			Kind:       "Secret",
			Name:       "token-gone",
			UID:        uuid.NewUUID(),
		})

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Delete(namespace, cm.Name, gomock.Any()).Return(
			apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, cm.Name),
		).Times(1)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      &fakeTokenStore{},
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		kc, convErr := store.fromConfigMap(cm)
		require.NoError(t, convErr)
		obj, deleted, err := store.delete(context.Background(), kc, cm, nil, &metav1.DeleteOptions{})
		require.NoError(t, err, "the garbage collector deleting the configmap must not surface as an error")
		assert.True(t, deleted)
		assert.Equal(t, kc, obj)
	})
	t.Run("configmap garbage-collected through a legacy token owner reports success", func(t *testing.T) {
		// Kubeconfigs created before the migration to ext tokens are owned by a
		// v3 Token, which the garbage collector follows just as well.
		cm := configMap.DeepCopy()
		tokenName := cm.OwnerReferences[0].Name
		require.Equal(t, "Token", cm.OwnerReferences[0].Kind, "fixture must carry the legacy Token owner reference")
		cm.Data[StatusTokensField] = `["` + tokenName + `"]`

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Delete(namespace, cm.Name, gomock.Any()).Return(
			apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, cm.Name),
		).Times(1)

		// A token that exists only as a v3 Token is not found in the ext store,
		// which is what sends the delete down the v3 fallback.
		extTokenStore := &fakeTokenStore{deleteFunc: func(name string, _ *metav1.DeleteOptions) error {
			return apierrors.NewNotFound(gvr.GroupResource(), name)
		}}
		v3TokenClient := fake.NewMockNonNamespacedClientInterface[*v3.Token, *v3.TokenList](ctrl)
		v3TokenClient.EXPECT().Delete(tokenName, gomock.Any()).Return(nil).Times(1)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      extTokenStore,
			v3Tokens:        v3TokenClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		kc, convErr := store.fromConfigMap(cm)
		require.NoError(t, convErr)
		_, deleted, err := store.delete(context.Background(), kc, cm, nil, &metav1.DeleteOptions{})
		require.NoError(t, err)
		assert.True(t, deleted)
	})
	t.Run("configmap owned by an unrelated token reports not found", func(t *testing.T) {
		// The owner is of the right kind but names a token this call did not
		// delete, so it cannot have been collected on this call's account.
		cm := configMap.DeepCopy()
		cm.Data[StatusTokensField] = `["token-mine"]`
		require.NotEqual(t, "token-mine", cm.OwnerReferences[0].Name)

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Delete(namespace, cm.Name, gomock.Any()).Return(
			apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, cm.Name),
		).Times(1)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      &fakeTokenStore{},
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		kc, convErr := store.fromConfigMap(cm)
		require.NoError(t, convErr)
		_, _, err := store.delete(context.Background(), kc, cm, nil, &metav1.DeleteOptions{})
		require.Error(t, err)
		assert.True(t, apierrors.IsNotFound(err), "must be NotFound, got %v", err)
	})
	t.Run("configmap missing without a token owner reports not found", func(t *testing.T) {
		// A kubeconfig that lists tokens but records no owner for them, because
		// the owner reference could not be read when it was created, has nothing
		// the garbage collector can act on. A missing ConfigMap there is
		// somebody else's delete, not this one's.
		cm := configMap.DeepCopy()
		cm.Data[StatusTokensField] = `["token-unowned"]`
		cm.OwnerReferences = nil

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Delete(namespace, cm.Name, gomock.Any()).Return(
			apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, cm.Name),
		).Times(1)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      &fakeTokenStore{},
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		kc, convErr := store.fromConfigMap(cm)
		require.NoError(t, convErr)
		_, _, err := store.delete(context.Background(), kc, cm, nil, &metav1.DeleteOptions{})
		require.Error(t, err)
		assert.True(t, apierrors.IsNotFound(err), "must be NotFound, got %v", err)
	})
	t.Run("dry-run delete of a missing configmap reports not found", func(t *testing.T) {
		// A dry run deletes no tokens, so nothing can have been collected and
		// the success shortcut must not apply.
		cm := configMap.DeepCopy()
		cm.Data[StatusTokensField] = `["token-dry"]`
		cm.OwnerReferences = append(cm.OwnerReferences, metav1.OwnerReference{
			APIVersion: "v1",
			Kind:       "Secret",
			Name:       "token-dry",
			UID:        uuid.NewUUID(),
		})

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Delete(namespace, cm.Name, gomock.Any()).Return(
			apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, cm.Name),
		).Times(1)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      &fakeTokenStore{},
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		kc, convErr := store.fromConfigMap(cm)
		require.NoError(t, convErr)
		_, _, err := store.delete(context.Background(), kc, cm, nil, &metav1.DeleteOptions{
			DryRun: []string{metav1.DryRunAll},
		})
		require.Error(t, err)
		assert.True(t, apierrors.IsNotFound(err), "must be NotFound, got %v", err)
	})
	t.Run("configmap missing without token deletion reports not found", func(t *testing.T) {
		cm := configMap.DeepCopy()
		require.NotContains(t, cm.Data, StatusTokensField, "fixture must list no tokens")

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Delete(namespace, cm.Name, gomock.Any()).Return(
			apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, cm.Name),
		).Times(1)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      &fakeTokenStore{},
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		kc, convErr := store.fromConfigMap(cm)
		require.NoError(t, convErr)
		_, _, err := store.delete(context.Background(), kc, cm, nil, &metav1.DeleteOptions{})
		require.Error(t, err, "a kubeconfig with no tokens has no owner to be collected by")
		assert.True(t, apierrors.IsNotFound(err), "must be NotFound, got %v", err)
	})
	t.Run("user can't delete other user's kubeconfig", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, gomock.Any(), gomock.Any()).DoAndReturn(func(namespace, name string, options metav1.GetOptions) (*corev1.ConfigMap, error) {
			return configMap.DeepCopy(), nil
		}).Times(1)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext("not-an-owner", "")

		obj, _, err := store.Delete(ctx, kubeconfigID, nil, &metav1.DeleteOptions{})
		require.Error(t, err)
		require.Nil(t, obj)
		assert.True(t, apierrors.IsNotFound(err))

		statusErr, ok := err.(*apierrors.StatusError)
		require.True(t, ok)
		assert.Equal(t, gvr.Group, statusErr.Status().Details.Group)
		assert.Equal(t, ext.KubeconfigResourceName, statusErr.Status().Details.Kind)
		assert.Equal(t, kubeconfigID, statusErr.Status().Details.Name)
	})
	t.Run("dry-run delete forwards DryRun to backing deletes", func(t *testing.T) {
		tokenID := "kubeconfig-dry-abc"
		cm := configMap.DeepCopy()
		cm.Data[StatusTokensField] = `["` + tokenID + `"]`

		var tokenDryRun []string
		extTokenStore := &fakeTokenStore{deleteFunc: func(name string, o *metav1.DeleteOptions) error {
			tokenDryRun = o.DryRun
			return nil
		}}

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, kubeconfigID, gomock.Any()).Return(cm, nil).Times(1)
		configMapClient.EXPECT().Delete(namespace, kubeconfigID, gomock.Any()).DoAndReturn(
			func(_, _ string, o *metav1.DeleteOptions) error {
				assert.Equal(t, []string{metav1.DryRunAll}, o.DryRun)
				return nil
			}).Times(1)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      extTokenStore,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(adminID, "")

		_, _, err := store.Delete(ctx, kubeconfigID, nil, &metav1.DeleteOptions{
			DryRun: []string{metav1.DryRunAll},
		})
		require.NoError(t, err)
		assert.Equal(t, []string{metav1.DryRunAll}, tokenDryRun, "token store must receive DryRun")
	})
	t.Run("wrapped status error from delete validation keeps its status code", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().Get(namespace, gomock.Any(), gomock.Any()).Return(configMap.DeepCopy(), nil)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}
		deleteValidation := func(ctx context.Context, obj runtime.Object) error {
			return fmt.Errorf("admission: %w", apierrors.NewConflict(gvr.GroupResource(), kubeconfigID, errors.New("busy")))
		}

		obj, _, err := store.Delete(userContext(adminID, ""), kubeconfigID, deleteValidation, &metav1.DeleteOptions{})
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.True(t, apierrors.IsConflict(err), "wrapped 409 must stay 409, got %v", err)
	})

}

func TestStoreDeleteCollection(t *testing.T) {
	t.Parallel()

	kubeconfigID := "kubeconfig-49d5p"

	ctrl := gomock.NewController(t)
	userCache := fake.NewMockNonNamespacedCacheInterface[*v3.User](ctrl)
	userCache.EXPECT().Get(gomock.Any()).DoAndReturn(func(name string) (*v3.User, error) {
		switch name {
		case userID:
			return &v3.User{}, nil
		case "error":
			return nil, fmt.Errorf("some error")
		default:
			return nil, apierrors.NewNotFound(gvr.GroupResource(), name)
		}
	}).AnyTimes()

	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kubeconfigID,
			Namespace: namespace,
			Labels: map[string]string{
				UserIDLabel: userID,
				KindLabel:   KindLabelValue,
			},
			Annotations: map[string]string{
				UIDAnnotation: string(uuid.NewUUID()),
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "management.cattle.io/v3",
					Kind:       "Token",
					Name:       "kubeconfig-u-w7drcgc66",
					UID:        uuid.NewUUID(),
				},
			},
		},
		Data: map[string]string{
			TTLField:            "43200",
			DescriptionField:    "test",
			CurrentContextField: "c-m-tbgzfbgf",
			ClustersField:       `["c-m-tbgzfbgf","c-m-bxn2p7w6"]`,
		},
	}

	tokenManager := &fakeTokenManager{}

	t.Run("admin deletes users kubeconfigs with a label", func(t *testing.T) {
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
				UserIDLabel: userID,
				"custom":    "label",
			}.AsSelector(),
		}

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		tokenID1 := "kubeconfig-" + userID + "agc66"
		tokenID2 := "kubeconfig-" + userID + "d12fg"

		// Build configMap with StatusTokensField populated.
		cmWithTokens := configMap.DeepCopy()
		cmWithTokens.Data[StatusTokensField] = `["` + tokenID1 + `","` + tokenID2 + `"]`

		configMapClient.EXPECT().List(namespace, gomock.Any()).DoAndReturn(func(namespace string, options metav1.ListOptions) (*corev1.ConfigMapList, error) {
			labelSet, err := labels.ConvertSelectorToLabelsMap(options.LabelSelector)
			require.NoError(t, err)
			assert.Equal(t, KindLabelValue, labelSet[KindLabel])
			assert.Equal(t, userID, labelSet[UserIDLabel])
			assert.Equal(t, "label", labelSet["custom"])

			return &corev1.ConfigMapList{
				ListMeta: metav1.ListMeta{
					ResourceVersion: "1",
				},
				Items: []corev1.ConfigMap{*cmWithTokens},
			}, nil
		}).Times(1)
		configMapClient.EXPECT().Delete(namespace, kubeconfigID, gomock.Any()).DoAndReturn(func(namespace, name string, options *metav1.DeleteOptions) error {
			assert.Equal(t, deleteOptions, options)
			return nil
		}).Times(1)

		var deletedTokens []string
		extTokenStore := &fakeTokenStore{
			deleteFunc: func(name string, options *metav1.DeleteOptions) error {
				deletedTokens = append(deletedTokens, name)
				assert.Contains(t, []string{tokenID1, tokenID2}, name)
				assert.Equal(t, deleteOptions.GracePeriodSeconds, options.GracePeriodSeconds)
				assert.Equal(t, deleteOptions.PropagationPolicy, options.PropagationPolicy)
				assert.Equal(t, deleteOptions.DryRun, options.DryRun)
				return nil
			},
		}

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      extTokenStore,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(adminID, "")

		obj, err := store.DeleteCollection(ctx, deleteValidation, deleteOptions, listOptions)
		require.NoError(t, err)
		require.NotNil(t, obj)
		require.IsType(t, &ext.KubeconfigList{}, obj)

		list := obj.(*ext.KubeconfigList)
		require.Len(t, list.Items, 1)
		assert.Equal(t, "1", list.ResourceVersion)

		assert.Equal(t, deleteValidationCalledTimes, 1)
		assert.Len(t, deletedTokens, 2)
	})

	t.Run("skips concurrently deleted item", func(t *testing.T) {
		kubeconfigID2 := "kubeconfig-abc12"

		deleteOptions := &metav1.DeleteOptions{}
		listOptions := &metainternalversion.ListOptions{}

		cm1 := configMap.DeepCopy()
		cm2 := configMap.DeepCopy()
		cm2.Name = kubeconfigID2

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().List(namespace, gomock.Any()).Return(&corev1.ConfigMapList{
			ListMeta: metav1.ListMeta{ResourceVersion: "2"},
			Items:    []corev1.ConfigMap{*cm1, *cm2},
		}, nil).Times(1)
		configMapClient.EXPECT().Delete(namespace, kubeconfigID, gomock.Any()).Return(
			apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, kubeconfigID),
		).Times(1)
		configMapClient.EXPECT().Delete(namespace, kubeconfigID2, gomock.Any()).Return(nil).Times(1)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      &fakeTokenStore{},
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(adminID, "")

		obj, err := store.DeleteCollection(ctx, nil, deleteOptions, listOptions)
		require.NoError(t, err)
		require.IsType(t, &ext.KubeconfigList{}, obj)
		list := obj.(*ext.KubeconfigList)
		require.Len(t, list.Items, 1)
		assert.Equal(t, kubeconfigID2, list.Items[0].Name)
	})

	t.Run("reports an item garbage-collected after its tokens were deleted", func(t *testing.T) {
		deleteOptions := &metav1.DeleteOptions{}
		listOptions := &metainternalversion.ListOptions{}

		cm := configMap.DeepCopy()
		cm.Data[StatusTokensField] = `["token-collected"]`
		cm.OwnerReferences = append(cm.OwnerReferences, metav1.OwnerReference{
			APIVersion: "v1",
			Kind:       "Secret",
			Name:       "token-collected",
			UID:        uuid.NewUUID(),
		})

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().List(namespace, gomock.Any()).Return(&corev1.ConfigMapList{
			ListMeta: metav1.ListMeta{ResourceVersion: "2"},
			Items:    []corev1.ConfigMap{*cm},
		}, nil).Times(1)
		configMapClient.EXPECT().Delete(namespace, kubeconfigID, gomock.Any()).Return(
			apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, kubeconfigID),
		).Times(1)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      &fakeTokenStore{},
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(adminID, "")

		obj, err := store.DeleteCollection(ctx, nil, deleteOptions, listOptions)
		require.NoError(t, err)
		require.IsType(t, &ext.KubeconfigList{}, obj)
		list := obj.(*ext.KubeconfigList)
		require.Len(t, list.Items, 1, "this call deleted the kubeconfig, so it belongs in the result")
		assert.Equal(t, kubeconfigID, list.Items[0].Name)
	})

	t.Run("surfaces genuine error unchanged", func(t *testing.T) {
		deleteOptions := &metav1.DeleteOptions{}
		listOptions := &metainternalversion.ListOptions{}

		cm1 := configMap.DeepCopy()

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().List(namespace, gomock.Any()).Return(&corev1.ConfigMapList{
			ListMeta: metav1.ListMeta{ResourceVersion: "3"},
			Items:    []corev1.ConfigMap{*cm1},
		}, nil).Times(1)
		configMapClient.EXPECT().Delete(namespace, kubeconfigID, gomock.Any()).Return(
			apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, kubeconfigID, errors.New("rv stale")),
		).Times(1)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      &fakeTokenStore{},
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(adminID, "")

		_, err := store.DeleteCollection(ctx, nil, deleteOptions, listOptions)
		require.Error(t, err)
		assert.True(t, apierrors.IsConflict(err), "expected Conflict, got %v", err)
		assert.False(t, apierrors.IsInternalError(err), "expected not InternalError, got %v", err)
	})
	t.Run("deleteValidation returning NotFound aborts collection", func(t *testing.T) {
		// A deleteValidation that returns a NotFound-classified error must abort
		// the whole collection. Prior to the F1 fix, DeleteCollection passed
		// deleteValidation to s.delete, which passed through APIStatus errors —
		// meaning a NotFound from the validator was indistinguishable from the
		// concurrent-delete race and was silently skipped.
		validationErr := apierrors.NewNotFound(gvr.GroupResource(), kubeconfigID)
		deleteValidation := func(ctx context.Context, obj runtime.Object) error {
			return validationErr
		}

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().List(namespace, gomock.Any()).Return(&corev1.ConfigMapList{
			ListMeta: metav1.ListMeta{ResourceVersion: "4"},
			Items:    []corev1.ConfigMap{*configMap.DeepCopy()},
		}, nil).Times(1)
		// s.delete must NOT be called; configMapClient.Delete must not be called.

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      &fakeTokenStore{},
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(adminID, "")

		_, err := store.DeleteCollection(ctx, deleteValidation, &metav1.DeleteOptions{}, &metainternalversion.ListOptions{})
		require.Error(t, err)
		assert.True(t, apierrors.IsNotFound(err), "deleteValidation NotFound must propagate, got %v", err)
	})
	t.Run("dry-run delete-collection forwards DryRun to backing deletes", func(t *testing.T) {
		tokenID := "kubeconfig-dry-xyz"
		cmWithToken := configMap.DeepCopy()
		cmWithToken.Data[StatusTokensField] = `["` + tokenID + `"]`

		var tokenDryRun []string
		extTokenStore := &fakeTokenStore{deleteFunc: func(name string, o *metav1.DeleteOptions) error {
			tokenDryRun = o.DryRun
			return nil
		}}

		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().List(namespace, gomock.Any()).Return(&corev1.ConfigMapList{
			ListMeta: metav1.ListMeta{ResourceVersion: "5"},
			Items:    []corev1.ConfigMap{*cmWithToken},
		}, nil).Times(1)
		configMapClient.EXPECT().Delete(namespace, kubeconfigID, gomock.Any()).DoAndReturn(
			func(_, _ string, o *metav1.DeleteOptions) error {
				assert.Equal(t, []string{metav1.DryRunAll}, o.DryRun)
				return nil
			}).Times(1)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			tokenStore:      extTokenStore,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}

		ctx := userContext(adminID, "")

		_, err := store.DeleteCollection(ctx, nil, &metav1.DeleteOptions{
			DryRun: []string{metav1.DryRunAll},
		}, &metainternalversion.ListOptions{})
		require.NoError(t, err)
		assert.Equal(t, []string{metav1.DryRunAll}, tokenDryRun, "token store must receive DryRun")
	})
	t.Run("wrapped status error from delete validation keeps its status code", func(t *testing.T) {
		configMapClient := fake.NewMockClientInterface[*corev1.ConfigMap, *corev1.ConfigMapList](ctrl)
		configMapClient.EXPECT().List(namespace, gomock.Any()).Return(&corev1.ConfigMapList{
			ListMeta: metav1.ListMeta{ResourceVersion: "1"},
			Items:    []corev1.ConfigMap{*configMap.DeepCopy()},
		}, nil)

		store := &Store{
			authorizer:      commonAuthorizer,
			configMapClient: configMapClient,
			userCache:       userCache,
			tokenMgr:        tokenManager,
		}
		deleteValidation := func(ctx context.Context, obj runtime.Object) error {
			return fmt.Errorf("admission: %w", apierrors.NewConflict(gvr.GroupResource(), kubeconfigID, errors.New("busy")))
		}

		obj, err := store.DeleteCollection(userContext(adminID, ""), deleteValidation, &metav1.DeleteOptions{}, &metainternalversion.ListOptions{})
		require.Error(t, err)
		assert.Nil(t, obj)
		assert.True(t, apierrors.IsConflict(err), "wrapped 409 must stay 409, got %v", err)
	})

}

func TestPrintKubeconfig(t *testing.T) {
	t.Parallel()

	kubeconfig := &ext.Kubeconfig{
		ObjectMeta: metav1.ObjectMeta{
			CreationTimestamp: metav1.NewTime(time.Now()),
			Name:              "kubeconfig-49d5p",
			Labels: map[string]string{
				UserIDLabel: "u-w7drc",
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "v1",
					Kind:       "Secret",
					Name:       "kubeconfig-u-w7drcd12fg",
					UID:        uuid.NewUUID(),
				},
			},
		},
		Spec: ext.KubeconfigSpec{
			Description:    "test",
			CurrentContext: "c-m-tbgzfbgf",
			Clusters:       []string{"c-m-tbgzfbgf", "c-m-bxn2p7w6"},
			TTL:            43200,
		},
		Status: ext.KubeconfigStatus{
			Summary: StatusSummaryComplete,
			Tokens: []string{
				"kubeconfig-u-w7drcgc66",
				"kubeconfig-u-w7drcd12fg",
			},
		},
	}

	t.Run("completed kubeconfig", func(t *testing.T) {
		rows, err := printKubeconfig(kubeconfig, printers.GenerateOptions{})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		row := rows[0]
		require.Len(t, row.Cells, 8)
		assert.Equal(t, kubeconfig.Name, row.Cells[0].(string))
		assert.Equal(t, "12h", row.Cells[1].(string))
		assert.Equal(t, "1/2", row.Cells[2].(string))
		assert.Equal(t, "Complete", row.Cells[3].(string))
		assert.Equal(t, "0s", row.Cells[4].(string))
		assert.Equal(t, kubeconfig.Labels[UserIDLabel], row.Cells[5].(string))
		assert.Equal(t, "c-m-tbgzfbgf,c-m-bxn2p7w6", row.Cells[6].(string))
		assert.Equal(t, kubeconfig.Spec.Description, row.Cells[7].(string))
	})
	t.Run("owner reference for an unlisted token is not counted", func(t *testing.T) {
		kubeconfig := kubeconfig.DeepCopy()
		kubeconfig.OwnerReferences[0].Name = "kubeconfig-u-w7drcnotmine"

		rows, err := printKubeconfig(kubeconfig, printers.GenerateOptions{})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, "0/2", rows[0].Cells[2].(string),
			"the count must agree with what delete treats as an owner")
	})
	t.Run("missing age and status", func(t *testing.T) {
		kubeconfig := kubeconfig.DeepCopy()
		kubeconfig.CreationTimestamp = metav1.Time{}
		kubeconfig.Status = ext.KubeconfigStatus{}

		rows, err := printKubeconfig(kubeconfig, printers.GenerateOptions{})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		row := rows[0]
		require.Len(t, row.Cells, 8)
		assert.Equal(t, unknownValue, row.Cells[3].(string))
		assert.Equal(t, unknownValue, row.Cells[4].(string))
	})
}

// fixedStringSelector is a labels.Selector whose String() returns a fixed raw string.
// Used to inject an unparseable selector into toListOptions via ConvertListOptions.
type fixedStringSelector string

func (s fixedStringSelector) Matches(labels.Labels) bool                { return false }
func (s fixedStringSelector) Empty() bool                               { return false }
func (s fixedStringSelector) String() string                            { return string(s) }
func (s fixedStringSelector) Add(...labels.Requirement) labels.Selector { return s }
func (s fixedStringSelector) Requirements() (labels.Requirements, bool) { return nil, true }
func (s fixedStringSelector) DeepCopySelector() labels.Selector         { return s }
func (s fixedStringSelector) RequiresExactMatch(string) (string, bool)  { return "", false }

func TestToListOptions(t *testing.T) {
	t.Parallel()

	user := &k8suser.DefaultInfo{Name: "u-abc123"}

	parseSel := func(t *testing.T, s string) labels.Selector {
		t.Helper()
		sel, err := labels.Parse(s)
		require.NoError(t, err)
		return sel
	}

	// reqMap parses selStr and returns requirements indexed by key.
	reqMap := func(t *testing.T, selStr string) map[string]labels.Requirement {
		t.Helper()
		sel, err := labels.Parse(selStr)
		require.NoError(t, err)
		reqs, selectable := sel.Requirements()
		require.True(t, selectable)
		m := make(map[string]labels.Requirement, len(reqs))
		for _, r := range reqs {
			m[r.Key()] = r
		}
		return m
	}

	t.Run("set-based selector preserved and requirements injected for non-admin", func(t *testing.T) {
		opts := &metainternalversion.ListOptions{LabelSelector: parseSel(t, "env in (a,b)")}

		result, err := toListOptions(opts, user, false)
		require.NoError(t, err)

		reqs := reqMap(t, result.LabelSelector)
		assert.Contains(t, reqs, "env", "env requirement missing")
		assert.Contains(t, reqs, KindLabel, "KindLabel requirement missing")
		if assert.Contains(t, reqs, UserIDLabel, "UserIDLabel requirement missing") {
			r := reqs[UserIDLabel]
			assert.Equal(t, selection.Equals, r.Operator(), "UserIDLabel operator must be Equals")
			vals := r.Values()
			assert.True(t, vals.Has(user.Name), "UserIDLabel value must be the user's own name")
		}
	})

	t.Run("set-based selector preserved for admin without UserIDLabel", func(t *testing.T) {
		opts := &metainternalversion.ListOptions{LabelSelector: parseSel(t, "env in (a,b)")}

		result, err := toListOptions(opts, user, true)
		require.NoError(t, err)

		reqs := reqMap(t, result.LabelSelector)
		assert.Contains(t, reqs, "env", "env requirement missing")
		assert.Contains(t, reqs, KindLabel, "KindLabel requirement missing")
		assert.NotContains(t, reqs, UserIDLabel, "UserIDLabel must not be injected for admin")
	})

	t.Run("inequality selector preserved", func(t *testing.T) {
		opts := &metainternalversion.ListOptions{LabelSelector: parseSel(t, "env!=prod")}

		result, err := toListOptions(opts, user, false)
		require.NoError(t, err)

		reqs := reqMap(t, result.LabelSelector)
		assert.Contains(t, reqs, "env", "env requirement missing")
		assert.Contains(t, reqs, KindLabel, "KindLabel requirement missing")
		if assert.Contains(t, reqs, UserIDLabel, "UserIDLabel requirement missing") {
			r := reqs[UserIDLabel]
			assert.Equal(t, selection.Equals, r.Operator(), "UserIDLabel operator must be Equals")
			vals := r.Values()
			assert.True(t, vals.Has(user.Name), "UserIDLabel value must be the user's own name")
		}
	})

	t.Run("malformed selector returns 400 BadRequest", func(t *testing.T) {
		opts := &metainternalversion.ListOptions{LabelSelector: fixedStringSelector("!!invalid!!")}

		result, err := toListOptions(opts, user, false)
		require.Error(t, err)
		assert.True(t, apierrors.IsBadRequest(err), "expected 400 BadRequest, got: %v", err)
		assert.Nil(t, result)
	})
}

func TestBuildExtTokenKind(t *testing.T) {
	t.Parallel()

	authToken := &v3.Token{
		UserPrincipal: v3.Principal{
			ObjectMeta: metav1.ObjectMeta{Name: "local://u-abcde"},
			Provider:   "local",
		},
	}

	// The kind picks the TTL limits the ext token store applies on create and update.
	token := (&Store{}).buildExtToken("u-abcde", authToken, 3600000, "c-m-abcde", "kubeconfig-abcde")
	assert.Equal(t, exttokens.KindKubeconfig, token.Spec.Kind)
	assert.Equal(t, int64(3600000), token.Spec.TTL)
}

func TestIncludeDefaultEntryConfigMapRoundTrip(t *testing.T) {
	t.Parallel()

	store := &Store{}

	t.Run("nil round-trips as nil", func(t *testing.T) {
		kc := &ext.Kubeconfig{
			ObjectMeta: metav1.ObjectMeta{Name: "test"},
			Spec: ext.KubeconfigSpec{
				TTL: 3600,
			},
		}

		cm, err := store.toConfigMap(kc)
		require.NoError(t, err)
		assert.NotContains(t, cm.Data, IncludeDefaultEntryField)

		result, err := store.fromConfigMap(cm)
		require.NoError(t, err)
		assert.Nil(t, result.Spec.IncludeDefaultEntry)
	})
	t.Run("false round-trips as false", func(t *testing.T) {
		kc := &ext.Kubeconfig{
			ObjectMeta: metav1.ObjectMeta{Name: "test"},
			Spec: ext.KubeconfigSpec{
				TTL:                 3600,
				IncludeDefaultEntry: ptr.To(false),
			},
		}

		cm, err := store.toConfigMap(kc)
		require.NoError(t, err)
		assert.Equal(t, "false", cm.Data[IncludeDefaultEntryField])

		result, err := store.fromConfigMap(cm)
		require.NoError(t, err)
		require.NotNil(t, result.Spec.IncludeDefaultEntry)
		assert.False(t, *result.Spec.IncludeDefaultEntry)
	})
	t.Run("true round-trips as true", func(t *testing.T) {
		kc := &ext.Kubeconfig{
			ObjectMeta: metav1.ObjectMeta{Name: "test"},
			Spec: ext.KubeconfigSpec{
				TTL:                 3600,
				IncludeDefaultEntry: ptr.To(true),
			},
		}

		cm, err := store.toConfigMap(kc)
		require.NoError(t, err)
		assert.Equal(t, "true", cm.Data[IncludeDefaultEntryField])

		result, err := store.fromConfigMap(cm)
		require.NoError(t, err)
		require.NotNil(t, result.Spec.IncludeDefaultEntry)
		assert.True(t, *result.Spec.IncludeDefaultEntry)
	})
}

func TestPreferRancherProxyConfigMapRoundTrip(t *testing.T) {
	t.Parallel()

	store := &Store{}

	t.Run("nil round-trips as nil", func(t *testing.T) {
		kc := &ext.Kubeconfig{
			ObjectMeta: metav1.ObjectMeta{Name: "test"},
			Spec: ext.KubeconfigSpec{
				TTL: 3600,
			},
		}

		cm, err := store.toConfigMap(kc)
		require.NoError(t, err)
		assert.NotContains(t, cm.Data, PreferRancherProxyField)

		result, err := store.fromConfigMap(cm)
		require.NoError(t, err)
		assert.Nil(t, result.Spec.PreferRancherProxy)
	})
	t.Run("false round-trips as false", func(t *testing.T) {
		kc := &ext.Kubeconfig{
			ObjectMeta: metav1.ObjectMeta{Name: "test"},
			Spec: ext.KubeconfigSpec{
				TTL:                3600,
				PreferRancherProxy: ptr.To(false),
			},
		}

		cm, err := store.toConfigMap(kc)
		require.NoError(t, err)
		assert.Equal(t, "false", cm.Data[PreferRancherProxyField])

		result, err := store.fromConfigMap(cm)
		require.NoError(t, err)
		require.NotNil(t, result.Spec.PreferRancherProxy)
		assert.False(t, *result.Spec.PreferRancherProxy)
	})
	t.Run("true round-trips as true", func(t *testing.T) {
		kc := &ext.Kubeconfig{
			ObjectMeta: metav1.ObjectMeta{Name: "test"},
			Spec: ext.KubeconfigSpec{
				TTL:                3600,
				PreferRancherProxy: ptr.To(true),
			},
		}

		cm, err := store.toConfigMap(kc)
		require.NoError(t, err)
		assert.Equal(t, "true", cm.Data[PreferRancherProxyField])

		result, err := store.fromConfigMap(cm)
		require.NoError(t, err)
		require.NotNil(t, result.Spec.PreferRancherProxy)
		assert.True(t, *result.Spec.PreferRancherProxy)
	})
	t.Run("invalid stored value", func(t *testing.T) {
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "test"},
			Data: map[string]string{
				TTLField:                "3600",
				PreferRancherProxyField: "foo",
			},
		}

		_, err := store.fromConfigMap(cm)
		assert.ErrorContains(t, err, "error parsing preferRancherProxy")
	})
	t.Run("managed fields are mapped to the configmap", func(t *testing.T) {
		fieldsJSON, err := fieldpath.NewSet(pathKConfigPreferRancherProxyField).ToJSON()
		require.NoError(t, err)

		kc := &ext.Kubeconfig{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test",
				ManagedFields: []metav1.ManagedFieldsEntry{
					{
						Manager:    "kubeconfig",
						FieldsType: "v1",
						FieldsV1:   &metav1.FieldsV1{Raw: fieldsJSON},
					},
				},
			},
			Spec: ext.KubeconfigSpec{
				TTL:                3600,
				PreferRancherProxy: ptr.To(true),
			},
		}

		cm, err := store.toConfigMap(kc)
		require.NoError(t, err)
		require.Len(t, cm.ManagedFields, 1)

		wantJSON, err := fieldpath.NewSet(pathCMPreferRancherProxyField).ToJSON()
		require.NoError(t, err)
		assert.JSONEq(t, string(wantJSON), string(cm.ManagedFields[0].FieldsV1.Raw))
	})
}
