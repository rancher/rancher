package stores

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	"github.com/rancher/rancher/pkg/clustermanager"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread/selfreadtest"
	"github.com/rancher/rancher/pkg/ext/stores/selfcluster"
	"github.com/rancher/rancher/pkg/ext/stores/selfnamespace"
	"github.com/rancher/rancher/pkg/ext/stores/selfproject"
	generatedopenapi "github.com/rancher/rancher/pkg/generated/openapi"
	"github.com/rancher/steve/pkg/accesscontrol"
	steveext "github.com/rancher/steve/pkg/ext"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apiserver/pkg/authentication/authenticator"
	"k8s.io/apiserver/pkg/registry/rest"
	"k8s.io/client-go/tools/cache"
)

const testUserHeader = "Test-User"

// installer installs a store in the ext API server.
type installer interface {
	Install(resourceName string, gvk schema.GroupVersionKind, storage rest.Storage) error
}

// newTestServer returns an ext API server whose stores install calls, with the access set
// authorizer over asl. Requests authenticate as the user named in the Test-User header.
func newTestServer(t *testing.T, asl accesscontrol.AccessSetLookup, install func(installer, *runtime.Scheme)) *httptest.Server {
	t.Helper()
	scheme := runtime.NewScheme()
	steveext.AddToScheme(scheme)
	require.NoError(t, ext.AddToScheme(scheme))

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	server, err := steveext.NewExtensionAPIServer(scheme, serializer.NewCodecFactory(scheme), steveext.ExtensionAPIServerOptions{
		Listener:              ln,
		GetOpenAPIDefinitions: generatedopenapi.GetOpenAPIDefinitions,
		OpenAPIDefinitionNameReplacements: map[string]string{
			"com.github.rancher.rancher.pkg.apis.ext.cattle.io.v1": "io.cattle.ext.v1",
		},
		Authenticator: authenticator.RequestFunc(func(req *http.Request) (*authenticator.Response, bool, error) {
			name := req.Header.Get(testUserHeader)
			if name == "" {
				return nil, false, nil
			}
			return &authenticator.Response{User: selfreadtest.User(name)}, true, nil
		}),
		Authorizer: steveext.NewAccessSetAuthorizer(asl),
	})
	require.NoError(t, err)
	install(server, scheme)
	require.NoError(t, server.Run(ctx))

	ts := httptest.NewServer(server)
	t.Cleanup(ts.Close)
	return ts
}

type response struct {
	code   int
	header http.Header
	body   []byte
}

func doRequest(t *testing.T, ts *httptest.Server, method, path, userName, accept string) response {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, nil)
	require.NoError(t, err)
	req.Header.Set(testUserHeader, userName)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := ts.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return response{code: resp.StatusCode, header: resp.Header, body: body}
}

// installAll installs the three stores over the test fixtures.
func installAll(t *testing.T, asl accesscontrol.AccessSetLookup, synced []cache.InformerSynced) func(installer, *runtime.Scheme) {
	return func(server installer, scheme *runtime.Scheme) {
		caches := &clustermanager.Downstream{
			Namespaces:      selfreadtest.NewNamespaceCache(t, selfreadtest.Namespaces()...),
			AccessSetLookup: selfreadtest.NewAccessStore(t, selfreadtest.AdminGrants(selfreadtest.UserSubject("u-admin"))...),
		}
		manager := &selfreadtest.FakeManager{Downstreams: map[string]*clustermanager.Downstream{"c-a": caches}}
		clusters := selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...)
		require.NoError(t, scheme.AddFieldLabelConversionFunc(selfcluster.GVK, selfcluster.FieldLabelConversion))
		require.NoError(t, server.Install(selfcluster.PluralName, selfcluster.GVK,
			selfcluster.New(clusters, asl, synced)))
		require.NoError(t, scheme.AddFieldLabelConversionFunc(selfproject.GVK, selfproject.FieldLabelConversion))
		require.NoError(t, server.Install(selfproject.PluralName, selfproject.GVK,
			selfproject.New(selfreadtest.NewProjectCache(t, selfreadtest.Projects()...), asl, synced)))
		require.NoError(t, scheme.AddFieldLabelConversionFunc(selfnamespace.GVK, selfnamespace.FieldLabelConversion))
		require.NoError(t, server.Install(selfnamespace.PluralName, selfnamespace.GVK,
			selfnamespace.New(clusters, asl, func() selfnamespace.DownstreamGetter { return manager }, synced)))
	}
}

// userBaseGrants is what the user-base global role grants on SelfCluster, SelfProject and
// SelfNamespace.
func userBaseGrants(subject string) []runtime.Object {
	return selfreadtest.GrantCluster("user-base-"+subject, selfreadtest.UserSubject(subject), rbacv1.PolicyRule{
		APIGroups: []string{"ext.cattle.io"},
		Resources: []string{selfcluster.PluralName, selfproject.PluralName, selfnamespace.PluralName},
		Verbs:     []string{"get", "list"},
	})
}

func TestSelfReadServerRequests(t *testing.T) {
	t.Parallel()
	asl := selfreadtest.NewAccessStore(t, selfreadtest.Join(
		selfreadtest.AdminGrants(selfreadtest.UserSubject("u-admin")),
		userBaseGrants("u-alice"),
		selfreadtest.ClusterOwnerGrants("c-a", selfreadtest.UserSubject("u-alice")),
		userBaseGrants("u-carol"),
	)...)
	ts := newTestServer(t, asl, installAll(t, asl, selfreadtest.Synced()))
	const table = "application/json;as=Table;v=v1;g=meta.k8s.io"

	tests := []struct {
		name      string
		method    string
		path      string
		user      string
		accept    string
		wantCode  int
		wantItems []string
	}{
		{
			name:      "AdminListsClusters",
			path:      "/apis/ext.cattle.io/v1/selfclusters",
			user:      "u-admin",
			wantCode:  http.StatusOK,
			wantItems: []string{"c-a", "c-b", "local"},
		},
		{
			name:      "ClusterOwnerListsTheirCluster",
			path:      "/apis/ext.cattle.io/v1/selfclusters",
			user:      "u-alice",
			wantCode:  http.StatusOK,
			wantItems: []string{"c-a"},
		},
		{
			name:      "DisplayNameFieldSelector",
			path:      "/apis/ext.cattle.io/v1/selfclusters?fieldSelector=" + url.QueryEscape("spec.displayName=Cluster B"),
			user:      "u-admin",
			wantCode:  http.StatusOK,
			wantItems: []string{"c-b"},
		},
		{
			name:     "UnsupportedFieldSelectorIsABadRequest",
			path:     "/apis/ext.cattle.io/v1/selfclusters?fieldSelector=" + url.QueryEscape("status.provider=rke2"),
			user:     "u-admin",
			wantCode: http.StatusBadRequest,
		},
		{
			name:      "ProjectsOfOneCluster",
			path:      "/apis/ext.cattle.io/v1/namespaces/c-a/selfprojects",
			user:      "u-alice",
			wantCode:  http.StatusOK,
			wantItems: []string{"p-1", "p-2"},
		},
		{
			name:      "ProjectsOfEveryCluster",
			path:      "/apis/ext.cattle.io/v1/selfprojects",
			user:      "u-alice",
			wantCode:  http.StatusOK,
			wantItems: []string{"p-1", "p-2"},
		},
		{
			name:      "ProjectClusterNameFieldSelector",
			path:      "/apis/ext.cattle.io/v1/selfprojects?fieldSelector=" + url.QueryEscape("spec.clusterName=c-b"),
			user:      "u-admin",
			wantCode:  http.StatusOK,
			wantItems: []string{"p-3"},
		},
		{
			name:     "NamespacesWithoutAClusterIsABadRequest",
			path:     "/apis/ext.cattle.io/v1/selfnamespaces",
			user:     "u-admin",
			wantCode: http.StatusBadRequest,
		},
		{
			name:      "NamespacesOfACluster",
			path:      "/apis/ext.cattle.io/v1/namespaces/c-a/selfnamespaces?labelSelector=" + url.QueryEscape("field.cattle.io/projectId=p-1"),
			user:      "u-admin",
			wantCode:  http.StatusOK,
			wantItems: []string{"ns-1", "ns-2"},
		},
		{
			name:     "ResourceVersionWithoutAMatchIsABadRequest",
			path:     "/apis/ext.cattle.io/v1/selfclusters?resourceVersion=5",
			user:     "u-admin",
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "ClusterGetWithAResourceVersionIsABadRequest",
			path:     "/apis/ext.cattle.io/v1/selfclusters/c-a?resourceVersion=5",
			user:     "u-alice",
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "WatchIsNotAllowed",
			path:     "/apis/ext.cattle.io/v1/selfclusters?watch=true",
			user:     "u-admin",
			wantCode: http.StatusMethodNotAllowed,
		},
		{
			name:     "WatchByAUserWithTheDefaultRolesIsForbidden",
			path:     "/apis/ext.cattle.io/v1/selfclusters?watch=true",
			user:     "u-carol",
			wantCode: http.StatusForbidden,
		},
		{
			name:     "CreateIsNotAllowed",
			method:   http.MethodPost,
			path:     "/apis/ext.cattle.io/v1/selfclusters",
			user:     "u-admin",
			wantCode: http.StatusMethodNotAllowed,
		},
		{
			name:     "DeleteIsNotAllowed",
			method:   http.MethodDelete,
			path:     "/apis/ext.cattle.io/v1/selfclusters/c-a",
			user:     "u-admin",
			wantCode: http.StatusMethodNotAllowed,
		},
		{
			name:     "DeleteCollectionWithoutAGrantIsForbidden",
			method:   http.MethodDelete,
			path:     "/apis/ext.cattle.io/v1/selfclusters",
			user:     "u-carol",
			wantCode: http.StatusForbidden,
		},
		{
			name:     "DeleteCollectionIsNotAllowed",
			method:   http.MethodDelete,
			path:     "/apis/ext.cattle.io/v1/selfclusters",
			user:     "u-admin",
			wantCode: http.StatusMethodNotAllowed,
		},
		{
			name:     "ProjectDeleteCollectionWithoutAGrantIsForbidden",
			method:   http.MethodDelete,
			path:     "/apis/ext.cattle.io/v1/namespaces/c-a/selfprojects",
			user:     "u-carol",
			wantCode: http.StatusForbidden,
		},
		{
			name:     "ProjectDeleteCollectionIsNotAllowed",
			method:   http.MethodDelete,
			path:     "/apis/ext.cattle.io/v1/namespaces/c-a/selfprojects",
			user:     "u-admin",
			wantCode: http.StatusMethodNotAllowed,
		},
		{
			name:     "NamespaceDeleteCollectionWithoutAGrantIsForbidden",
			method:   http.MethodDelete,
			path:     "/apis/ext.cattle.io/v1/namespaces/c-a/selfnamespaces",
			user:     "u-carol",
			wantCode: http.StatusForbidden,
		},
		{
			name:     "NamespaceDeleteCollectionIsNotAllowed",
			method:   http.MethodDelete,
			path:     "/apis/ext.cattle.io/v1/namespaces/c-a/selfnamespaces",
			user:     "u-admin",
			wantCode: http.StatusMethodNotAllowed,
		},
		{
			name:     "UserWithoutAGrantOnTheTypeIsForbidden",
			path:     "/apis/ext.cattle.io/v1/selfclusters",
			user:     "u-bob",
			wantCode: http.StatusForbidden,
		},
		{
			name:     "MalformedContinueIsABadRequest",
			path:     "/apis/ext.cattle.io/v1/selfclusters?limit=1&continue=" + url.QueryEscape("%%%"),
			user:     "u-admin",
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "ClusterTable",
			path:     "/apis/ext.cattle.io/v1/selfclusters",
			user:     "u-alice",
			accept:   table,
			wantCode: http.StatusOK,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			method := test.method
			if method == "" {
				method = http.MethodGet
			}
			resp := doRequest(t, ts, method, test.path, test.user, test.accept)
			require.Equal(t, test.wantCode, resp.code, string(resp.body))
			if test.wantItems != nil {
				var list struct {
					Metadata metav1.ListMeta `json:"metadata"`
					Items    []struct {
						Metadata metav1.ObjectMeta `json:"metadata"`
					} `json:"items"`
				}
				require.NoError(t, json.Unmarshal(resp.body, &list))
				names := []string{}
				for _, item := range list.Items {
					names = append(names, item.Metadata.Name)
				}
				assert.Equal(t, test.wantItems, names)
				assert.Empty(t, list.Metadata.Continue)
				assert.Empty(t, list.Metadata.ResourceVersion)
			}
		})
	}

	t.Run("TableColumns", func(t *testing.T) {
		t.Parallel()
		resp := doRequest(t, ts, http.MethodGet, "/apis/ext.cattle.io/v1/selfclusters", "u-alice", table)
		require.Equal(t, http.StatusOK, resp.code)
		var got metav1.Table
		require.NoError(t, json.Unmarshal(resp.body, &got))
		var columns []string
		for _, column := range got.ColumnDefinitions {
			columns = append(columns, column.Name)
		}
		assert.Equal(t, []string{"Name", "Display Name", "State", "Provider", "Version", "Age", "Driver", "Nodes", "Connected"}, columns)
		require.Len(t, got.Rows, 1)
		assert.Equal(t, "c-a", got.Rows[0].Cells[0])
	})

	t.Run("ListPagesWithLimitAndContinue", func(t *testing.T) {
		t.Parallel()
		for _, test := range []struct {
			path string
			want []string
		}{
			{path: "/apis/ext.cattle.io/v1/selfclusters", want: []string{"c-a", "c-b", "local"}},
			{path: "/apis/ext.cattle.io/v1/selfprojects", want: []string{"c-a/p-1", "c-a/p-2", "c-b/p-3", "local/p-local"}},
			{path: "/apis/ext.cattle.io/v1/namespaces/c-a/selfnamespaces", want: []string{"c-a/kube-public", "c-a/ns-1", "c-a/ns-2",
				"c-a/ns-3", "c-a/ns-long", "c-a/ns-other", "c-a/x", "c-a/y"}},
		} {
			var got []string
			token := ""
			for range 20 {
				resp := doRequest(t, ts, http.MethodGet, test.path+"?limit=3&continue="+url.QueryEscape(token), "u-admin", "")
				require.Equal(t, http.StatusOK, resp.code, string(resp.body))
				var list struct {
					Metadata metav1.ListMeta `json:"metadata"`
					Items    []struct {
						Metadata metav1.ObjectMeta `json:"metadata"`
					} `json:"items"`
				}
				require.NoError(t, json.Unmarshal(resp.body, &list))
				require.LessOrEqual(t, len(list.Items), 3, test.path)
				for _, item := range list.Items {
					key := item.Metadata.Name
					if item.Metadata.Namespace != "" {
						key = item.Metadata.Namespace + "/" + key
					}
					got = append(got, key)
				}
				if token = list.Metadata.Continue; token == "" {
					break
				}
			}
			assert.Equal(t, test.want, got, test.path)
		}
	})

	t.Run("TableWithALimitCarriesTheContinueToken", func(t *testing.T) {
		t.Parallel()
		const path = "/apis/ext.cattle.io/v1/selfclusters?limit=2"
		resp := doRequest(t, ts, http.MethodGet, path, "u-admin", table)
		require.Equal(t, http.StatusOK, resp.code, string(resp.body))
		var first metav1.Table
		require.NoError(t, json.Unmarshal(resp.body, &first))
		require.Len(t, first.Rows, 2)
		require.NotEmpty(t, first.Continue)

		resp = doRequest(t, ts, http.MethodGet, path+"&continue="+url.QueryEscape(first.Continue), "u-admin", table)
		require.Equal(t, http.StatusOK, resp.code, string(resp.body))
		var second metav1.Table
		require.NoError(t, json.Unmarshal(resp.body, &second))
		require.Len(t, second.Rows, 1)
		assert.Equal(t, "local", second.Rows[0].Cells[0])
		assert.Empty(t, second.Continue)
	})

	t.Run("HiddenAndMissingClustersGetTheSameBody", func(t *testing.T) {
		t.Parallel()
		hidden := doRequest(t, ts, http.MethodGet, "/apis/ext.cattle.io/v1/selfclusters/c-b", "u-alice", "")
		missing := doRequest(t, ts, http.MethodGet, "/apis/ext.cattle.io/v1/selfclusters/c-zzz", "u-alice", "")
		adminMissing := doRequest(t, ts, http.MethodGet, "/apis/ext.cattle.io/v1/selfclusters/c-b", "u-admin", "")
		require.Equal(t, http.StatusNotFound, hidden.code)
		require.Equal(t, http.StatusNotFound, missing.code)
		require.Equal(t, http.StatusOK, adminMissing.code)

		var hiddenStatus, missingStatus metav1.Status
		require.NoError(t, json.Unmarshal(hidden.body, &hiddenStatus))
		require.NoError(t, json.Unmarshal(missing.body, &missingStatus))
		assert.Equal(t, `selfclusters.ext.cattle.io "c-b" not found`, hiddenStatus.Message)
		missingStatus.Message = hiddenStatus.Message
		missingStatus.Details.Name = hiddenStatus.Details.Name
		assert.Equal(t, hiddenStatus, missingStatus)
	})
}

func TestSelfReadServerReadiness(t *testing.T) {
	t.Parallel()

	t.Run("UnsyncedStoreCachesGiveRetryAfter", func(t *testing.T) {
		t.Parallel()
		asl := selfreadtest.NewAccessStore(t, selfreadtest.AdminGrants(selfreadtest.UserSubject("u-admin"))...)
		ts := newTestServer(t, asl, installAll(t, asl, []cache.InformerSynced{func() bool { return false }}))

		for _, path := range []string{
			"/apis/ext.cattle.io/v1/selfclusters",
			"/apis/ext.cattle.io/v1/selfclusters/c-zzz",
			"/apis/ext.cattle.io/v1/namespaces/c-a/selfprojects/p-1",
			"/apis/ext.cattle.io/v1/namespaces/c-a/selfnamespaces",
		} {
			resp := doRequest(t, ts, http.MethodGet, path, "u-admin", "")
			assert.Equal(t, http.StatusServiceUnavailable, resp.code, path)
			assert.Equal(t, "5", resp.header.Get("Retry-After"), path)
		}
	})

	t.Run("EmptyRBACCachesForbidEveryCaller", func(t *testing.T) {
		t.Parallel()
		asl := selfreadtest.NewAccessStore(t)
		ts := newTestServer(t, asl, installAll(t, asl, selfreadtest.Synced()))

		for _, path := range []string{
			"/apis/ext.cattle.io/v1/selfclusters",
			"/apis/ext.cattle.io/v1/selfclusters/local",
		} {
			resp := doRequest(t, ts, http.MethodGet, path, "u-admin", "")
			assert.Equal(t, http.StatusForbidden, resp.code, path)
		}
	})
}
