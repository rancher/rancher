package stores

import (
	"encoding/json"
	"net/http"
	"testing"

	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/clustermanager"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread/selfreadtest"
	mgmtcontrollers "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/wrangler"
	"github.com/rancher/wrangler/v3/pkg/generic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/cache"
)

// The fakes below give installSelfReadStores a wrangler context with the controllers it reads.

type clusterController struct {
	mgmtcontrollers.ClusterController
	cache mgmtcontrollers.ClusterCache
}

func (c clusterController) Informer() cache.SharedIndexInformer {
	return selfreadtest.SyncedInformer{Synced: true}
}
func (c clusterController) Cache() generic.NonNamespacedCacheInterface[*apimgmtv3.Cluster] {
	return c.cache
}

type projectController struct {
	mgmtcontrollers.ProjectController
	cache mgmtcontrollers.ProjectCache
}

func (c projectController) Informer() cache.SharedIndexInformer {
	return selfreadtest.SyncedInformer{Synced: true}
}
func (c projectController) Cache() generic.CacheInterface[*apimgmtv3.Project] {
	return c.cache
}

type fakeMgmt struct {
	mgmtcontrollers.Interface
	clusters      clusterController
	projects      projectController
	projectsCalls int
}

func (m *fakeMgmt) Cluster() mgmtcontrollers.ClusterController { return m.clusters }
func (m *fakeMgmt) Project() mgmtcontrollers.ProjectController {
	m.projectsCalls++
	return m.projects
}

func TestInstallSelfReadStores(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		mcm              bool
		wantResources    []string
		wantProjectCalls int
	}{
		{
			name:             "WithMCMEveryTypeIsInstalled",
			mcm:              true,
			wantResources:    []string{"selfclusters", "selfnamespaces", "selfprojects"},
			wantProjectCalls: 1,
		},
		{
			name:          "WithoutMCMOnlySelfClusterIsInstalled",
			wantResources: []string{"selfclusters"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			asl, rbac := selfreadtest.NewAccessStoreAndRBAC(t, selfreadtest.AdminGrants(selfreadtest.UserSubject("u-admin"))...)
			mgmt := &fakeMgmt{
				clusters: clusterController{cache: selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...)},
				projects: projectController{cache: selfreadtest.NewProjectCache(t, selfreadtest.Projects()...)},
			}
			wranglerContext := &wrangler.Context{Mgmt: mgmt, RBAC: rbac, ASL: asl}

			ts := newTestServer(t, asl, func(server installer, scheme *runtime.Scheme) {
				require.NoError(t, installSelfReadStores(server, wranglerContext, scheme, test.mcm, &clustermanager.Holder{}))
			})

			resp := doRequest(t, ts, http.MethodGet, "/apis/ext.cattle.io/v1", "u-admin", "")
			require.Equal(t, http.StatusOK, resp.code, string(resp.body))
			var resources metav1.APIResourceList
			require.NoError(t, json.Unmarshal(resp.body, &resources))
			var names []string
			for _, resource := range resources.APIResources {
				names = append(names, resource.Name)
				assert.ElementsMatch(t, []string{"get", "list"}, resource.Verbs, resource.Name)
			}
			assert.ElementsMatch(t, test.wantResources, names)
			assert.Equal(t, test.wantProjectCalls, mgmt.projectsCalls)

			// Before the cluster manager is set, SelfNamespace answers 503 with Retry-After.
			if test.mcm {
				resp := doRequest(t, ts, http.MethodGet, "/apis/ext.cattle.io/v1/namespaces/c-a/selfnamespaces", "u-admin", "")
				assert.Equal(t, http.StatusServiceUnavailable, resp.code)
				assert.Equal(t, "5", resp.header.Get("Retry-After"))
			}
		})
	}
}

func TestInstallSelfReadStoresWaitsForTheRBACInformers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		unsync func(rbac *selfreadtest.FakeRBAC)
	}{
		{name: "ClusterRoleInformer", unsync: func(rbac *selfreadtest.FakeRBAC) { rbac.ClusterRoles.Unsynced = true }},
		{name: "ClusterRoleBindingInformer", unsync: func(rbac *selfreadtest.FakeRBAC) { rbac.ClusterRoleBindings.Unsynced = true }},
		{name: "RoleInformer", unsync: func(rbac *selfreadtest.FakeRBAC) { rbac.Roles.Unsynced = true }},
		{name: "RoleBindingInformer", unsync: func(rbac *selfreadtest.FakeRBAC) { rbac.RoleBindings.Unsynced = true }},
	}

	for _, test := range tests {
		t.Run("Unsynced"+test.name+"GivesRetryAfter", func(t *testing.T) {
			t.Parallel()
			asl, rbac := selfreadtest.NewAccessStoreAndRBAC(t, selfreadtest.AdminGrants(selfreadtest.UserSubject("u-admin"))...)
			test.unsync(rbac)
			mgmt := &fakeMgmt{
				clusters: clusterController{cache: selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...)},
				projects: projectController{cache: selfreadtest.NewProjectCache(t, selfreadtest.Projects()...)},
			}
			wranglerContext := &wrangler.Context{Mgmt: mgmt, RBAC: rbac, ASL: asl}
			ts := newTestServer(t, asl, func(server installer, scheme *runtime.Scheme) {
				require.NoError(t, installSelfReadStores(server, wranglerContext, scheme, true, &clustermanager.Holder{}))
			})

			for _, path := range []string{
				"/apis/ext.cattle.io/v1/selfclusters",
				"/apis/ext.cattle.io/v1/selfprojects",
				"/apis/ext.cattle.io/v1/namespaces/c-a/selfnamespaces",
			} {
				resp := doRequest(t, ts, http.MethodGet, path, "u-admin", "")
				assert.Equal(t, http.StatusServiceUnavailable, resp.code, path)
				assert.Equal(t, "5", resp.header.Get("Retry-After"), path)
			}
		})
	}
}
