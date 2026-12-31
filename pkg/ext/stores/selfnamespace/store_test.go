package selfnamespace

import (
	"net/http"
	"testing"
	"time"

	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/clustermanager"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread/selfreadtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/cache"
)

func namespaceNames(t *testing.T, obj runtime.Object) []string {
	t.Helper()
	list, ok := obj.(*ext.SelfNamespaceList)
	require.True(t, ok, "got %T", obj)
	names := []string{}
	for _, item := range list.Items {
		names = append(names, item.Name)
	}
	return names
}

// namespaceStoreFixture builds a SelfNamespace store whose cluster c-a has the namespaces of
// selfreadtest.Namespaces and downstream RBAC from downstream. The local cluster has the same
// namespaces.
func namespaceStoreFixture(t *testing.T, local, downstream []runtime.Object) *Store {
	t.Helper()
	caches := &clustermanager.Downstream{
		Namespaces:      selfreadtest.NewNamespaceCache(t, selfreadtest.Namespaces()...),
		AccessSetLookup: selfreadtest.NewAccessStore(t, downstream...),
	}
	manager := &selfreadtest.FakeManager{Downstreams: map[string]*clustermanager.Downstream{"c-a": caches, "local": caches}}
	return New(selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...), selfreadtest.NewAccessStore(t, local...),
		func() DownstreamGetter { return manager }, selfreadtest.Synced())
}

func TestNamespaceStoreListVisibility(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	member := selfreadtest.ProjectMemberGrants("c-a", "p-1", alice)
	projectNamespaces := projectNamespacesGrants("p-1", alice, "ns-1", "ns-2")

	tests := []struct {
		name       string
		cluster    string
		groups     []string
		local      []runtime.Object
		downstream []runtime.Object
		want       []string
	}{
		{
			name:       "ProjectMemberSeesTheProjectNamespaces",
			local:      member,
			downstream: projectNamespaces,
			want:       []string{"ns-1", "ns-2"},
		},
		{
			name:  "ProjectMemberWithARoleOutsideTheProjectSeesOnlyTheProjectNamespaces",
			local: member,
			downstream: selfreadtest.Join(projectNamespaces,
				selfreadtest.GrantNamespace("x", "edit", alice, selfreadtest.Rule("", "pods", nil, "get", "list"))),
			want: []string{"ns-1", "ns-2"},
		},
		{
			name:  "ProjectMemberWithAPublicBindingSeesOnlyTheProjectNamespaces",
			local: member,
			downstream: selfreadtest.Join(projectNamespaces,
				selfreadtest.GrantNamespace("kube-public", "public-read", selfreadtest.GroupSubject("system:authenticated"),
					selfreadtest.Rule("", "configmaps", nil, "get"))),
			want: []string{"ns-1", "ns-2"},
		},
		{
			name:       "UserWithoutANamespaceGrantSeesTheNamespacesOfTheirRoles",
			local:      member,
			downstream: selfreadtest.GrantNamespace("x", "pod-reader", alice, selfreadtest.Rule("", "pods", nil, "get")),
			want:       []string{"x"},
		},
		{
			name:       "RoleWithEveryVerbAddsNoNamespace",
			local:      member,
			downstream: selfreadtest.GrantNamespace("y", "pod-admin", alice, selfreadtest.Rule("", "pods", nil, "*")),
			want:       []string{},
		},
		{
			name:       "ListGrantShowsEveryNamespace",
			local:      selfreadtest.ClusterOwnerGrants("c-a", alice),
			downstream: selfreadtest.GrantCluster("namespaces-list", alice, selfreadtest.Rule("", "namespaces", nil, "list")),
			want:       []string{"kube-public", "ns-1", "ns-2", "ns-3", "ns-long", "ns-other", "x", "y"},
		},
		{
			name:       "NamespaceGrantForAnotherVerbShowsNothing",
			local:      selfreadtest.ClusterOwnerGrants("c-a", alice),
			downstream: selfreadtest.GrantCluster("namespaces-create", alice, selfreadtest.Rule("", "namespaces", nil, "create")),
			want:       []string{},
		},
		{
			name:       "GroupBoundProjectMemberSeesTheProjectNamespaces",
			groups:     []string{"okta_group://devs"},
			local:      selfreadtest.ProjectMemberGrants("c-a", "p-1", selfreadtest.GroupSubject("okta_group://devs")),
			downstream: projectNamespacesGrants("p-1", selfreadtest.GroupSubject("okta_group://devs"), "ns-1"),
			want:       []string{"ns-1"},
		},
		{
			name:       "HiddenClusterGivesAnEmptyList",
			local:      selfreadtest.ClusterMemberGrants("c-b", alice),
			downstream: selfreadtest.AdminGrants(alice),
			want:       []string{},
		},
		{
			name:       "UserWithoutAccessToLocalSeesNoLocalNamespaces",
			cluster:    "local",
			local:      selfreadtest.ClusterOwnerGrants("c-a", alice),
			downstream: selfreadtest.AdminGrants(alice),
			want:       []string{},
		},
		{
			name:       "LocalNamespacesAreServed",
			cluster:    "local",
			local:      selfreadtest.ClusterMemberGrants("local", alice),
			downstream: selfreadtest.GrantNamespace("x", "pod-reader", alice, selfreadtest.Rule("", "pods", nil, "get")),
			want:       []string{"x"},
		},
		{
			name:       "MissingClusterGivesAnEmptyList",
			cluster:    "c-zzz",
			local:      selfreadtest.AdminGrants(alice),
			downstream: selfreadtest.AdminGrants(alice),
			want:       []string{},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			cluster := test.cluster
			if cluster == "" {
				cluster = "c-a"
			}
			store := namespaceStoreFixture(t, test.local, test.downstream)

			got, err := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice", test.groups...), cluster), nil)
			require.NoError(t, err)
			assert.Equal(t, test.want, namespaceNames(t, got))
		})
	}
}

func TestNamespaceStoreFields(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	// ns-1 is gettable; the other project namespaces are listed by name only.
	downstream := projectNamespacesGrants("p-1", alice, "ns-1")
	listed := selfreadtest.GrantCluster("namespaces-list", alice,
		selfreadtest.Rule("", "namespaces", []string{"ns-2", "ns-3", "ns-other", "ns-long"}, "list"))
	local := selfreadtest.ProjectMemberGrants("c-a", "p-1", alice)

	t.Run("GettableNamespaceCarriesEveryLabelAndTheCreator", func(t *testing.T) {
		t.Parallel()
		store := namespaceStoreFixture(t, local, downstream)

		got, err := store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a"), "ns-1", &metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, &ext.SelfNamespace{
			TypeMeta: metav1.TypeMeta{APIVersion: "ext.cattle.io/v1", Kind: "SelfNamespace"},
			ObjectMeta: metav1.ObjectMeta{
				Name:            "ns-1",
				Namespace:       "c-a",
				ResourceVersion: "30",
				Labels: map[string]string{
					corev1.LabelMetadataName: "ns-1",
					"team":                   "x",
					fleetManagedKey:          "true",
					projectIDKey:             "p-1",
				},
				Annotations: map[string]string{
					projectIDKey:       "c-a:p-1",
					systemNamespaceKey: "false",
					creatorIDKey:       "u-alice",
				},
			},
			Status: ext.SelfNamespaceStatus{Phase: "Active"},
		}, got)
	})

	t.Run("GetOfANamespaceSeenThroughTheRolesInItReturnsTheBaseFields", func(t *testing.T) {
		t.Parallel()
		roleInNs1 := selfreadtest.GrantNamespace("ns-1", "pod-reader", alice, selfreadtest.Rule("", "pods", nil, "get"))
		store := namespaceStoreFixture(t, local, roleInNs1)

		got, err := store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a"), "ns-1", &metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, &ext.SelfNamespace{
			TypeMeta: metav1.TypeMeta{APIVersion: "ext.cattle.io/v1", Kind: "SelfNamespace"},
			ObjectMeta: metav1.ObjectMeta{
				Name:            "ns-1",
				Namespace:       "c-a",
				ResourceVersion: "30",
				Labels: map[string]string{
					fleetManagedKey: "true",
					projectIDKey:    "p-1",
				},
				Annotations: map[string]string{
					projectIDKey:       "c-a:p-1",
					systemNamespaceKey: "false",
				},
			},
			Status: ext.SelfNamespaceStatus{Phase: "Active"},
		}, got)
	})

	t.Run("DownstreamProjectLabelIsNeverCopied", func(t *testing.T) {
		t.Parallel()
		// Both namespaces carry a downstream project label. One is annotated with a project of
		// another cluster, the other with a project name that isn't a valid label value.
		gettable := projectNamespacesGrants("p-1", alice, "ns-other", "ns-long")
		store := namespaceStoreFixture(t, local, gettable)
		ctx := selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a")

		for _, name := range []string{"ns-other", "ns-long"} {
			got, err := store.Get(ctx, name, &metav1.GetOptions{})
			require.NoError(t, err, name)
			itemLabels := got.(*ext.SelfNamespace).Labels
			assert.Equal(t, name, itemLabels[corev1.LabelMetadataName], "%s is gettable", name)
			assert.NotContains(t, itemLabels, projectIDKey, name)
		}

		list, err := store.List(ctx, &metainternalversion.ListOptions{
			LabelSelector: labels.SelectorFromSet(labels.Set{projectIDKey: "set-downstream"}),
		})
		require.NoError(t, err)
		assert.Empty(t, namespaceNames(t, list))
	})

	t.Run("NamespaceTheCallerCantGetCarriesTheBaseFields", func(t *testing.T) {
		t.Parallel()
		ns := selfreadtest.Namespace("ns-2", "c-a:p-1", map[string]string{"team": "x", fleetManagedKey: "true"})
		ns.Annotations[creatorIDKey] = "u-alice"
		ns.Annotations[systemNamespaceKey] = "true"

		got := toSelfNamespace("c-a", ns, false)

		assert.Equal(t, map[string]string{fleetManagedKey: "true", projectIDKey: "p-1"}, got.Labels)
		assert.Equal(t, map[string]string{projectIDKey: "c-a:p-1", systemNamespaceKey: "true"}, got.Annotations)
		assert.Empty(t, got.UID)
		assert.True(t, got.CreationTimestamp.IsZero())
	})

	t.Run("NamespaceSeenThroughTheRolesInItHasNoNameLabel", func(t *testing.T) {
		t.Parallel()
		roleInX := selfreadtest.GrantNamespace("x", "pod-reader", alice, selfreadtest.Rule("", "pods", nil, "get"))
		store := namespaceStoreFixture(t, local, roleInX)

		got, err := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a"), nil)
		require.NoError(t, err)
		items := got.(*ext.SelfNamespaceList).Items
		require.Len(t, items, 1)
		assert.Equal(t, "x", items[0].Name)
		assert.NotContains(t, items[0].Labels, corev1.LabelMetadataName)
	})

	t.Run("ProjectLabelComesFromTheAnnotationOfThisClusterOnly", func(t *testing.T) {
		t.Parallel()
		store := namespaceStoreFixture(t, local, selfreadtest.Join(downstream, listed))

		got, err := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a"), nil)
		require.NoError(t, err)
		projects := map[string]string{}
		for _, item := range got.(*ext.SelfNamespaceList).Items {
			projects[item.Name] = item.Labels[projectIDKey]
		}
		assert.Equal(t, map[string]string{
			"ns-1":     "p-1",
			"ns-2":     "p-1",
			"ns-3":     "p-2",
			"ns-other": "",
			"ns-long":  "",
		}, projects)
	})

	t.Run("LabelSelectorOnTheProjectLabelListsTheProjectNamespaces", func(t *testing.T) {
		t.Parallel()
		store := namespaceStoreFixture(t, local, selfreadtest.Join(downstream, listed))

		got, err := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a"), &metainternalversion.ListOptions{
			LabelSelector: labels.SelectorFromSet(labels.Set{projectIDKey: "p-1"}),
		})
		require.NoError(t, err)
		assert.Equal(t, []string{"ns-1", "ns-2"}, namespaceNames(t, got))
	})

	t.Run("LabelSelectorOutsideTheBaseLabelsMatchesOnlyGettableNamespaces", func(t *testing.T) {
		t.Parallel()
		store := namespaceStoreFixture(t, local, selfreadtest.Join(downstream, listed))

		got, err := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a"), &metainternalversion.ListOptions{
			LabelSelector: labels.SelectorFromSet(labels.Set{"team": "x"}),
		})
		require.NoError(t, err)
		assert.Equal(t, []string{"ns-1"}, namespaceNames(t, got))
	})
}

func TestNamespaceStoreGet(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	local := selfreadtest.ProjectMemberGrants("c-a", "p-1", alice)
	downstream := projectNamespacesGrants("p-1", alice, "ns-1", "ns-2", "ns-gone")

	tests := []struct {
		name    string
		cluster string
		local   []runtime.Object
		ns      string
	}{
		{name: "HiddenNamespace", cluster: "c-a", local: local, ns: "ns-3"},
		{name: "MissingNamespaceTheCallerCouldGet", cluster: "c-a", local: local, ns: "ns-gone"},
		{name: "MissingNamespace", cluster: "c-a", local: local, ns: "ns-zzz"},
		{name: "NamespaceOfAHiddenCluster", cluster: "c-a", local: selfreadtest.ClusterMemberGrants("c-b", alice), ns: "ns-1"},
	}

	for _, test := range tests {
		t.Run(test.name+"IsNotFound", func(t *testing.T) {
			t.Parallel()
			store := namespaceStoreFixture(t, test.local, downstream)

			_, err := store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), test.cluster), test.ns, &metav1.GetOptions{})
			assert.Equal(t, apierrors.NewNotFound(namespaceGR, test.ns), err)
		})
	}
}

func TestNamespaceStoreGetResourceVersion(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	downstream := projectNamespacesGrants("p-1", alice, "ns-1", "ns-2", "ns-gone")
	store := namespaceStoreFixture(t, selfreadtest.ProjectMemberGrants("c-a", "p-1", alice), downstream)

	t.Run("OtherVersionIsTheSameBadRequestForVisibleHiddenAndMissingNamespaces", func(t *testing.T) {
		t.Parallel()
		// c-b is hidden from the caller.
		want := apierrors.NewBadRequest(`get requests support only resourceVersion "" or "0", not "5"`)
		for _, target := range []struct{ cluster, name string }{
			{"c-a", "ns-1"}, {"c-a", "ns-3"}, {"c-a", "ns-zzz"}, {"c-b", "ns-1"},
		} {
			_, err := store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), target.cluster), target.name,
				&metav1.GetOptions{ResourceVersion: "5"})
			assert.Equal(t, want, err, target)
		}
	})

	t.Run("OtherVersionIsABadRequestForAnUnavailableCluster", func(t *testing.T) {
		t.Parallel()
		// The fixture has no caches for c-b.
		store := namespaceStoreFixture(t, selfreadtest.AdminGrants(alice), selfreadtest.AdminGrants(alice))

		_, err := store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-b"), "ns-1", &metav1.GetOptions{ResourceVersion: "5"})
		assert.Equal(t, int32(http.StatusBadRequest), selfreadtest.StatusCode(err))
	})

	t.Run("OtherVersionIsABadRequestBeforeTheCachesHaveSynced", func(t *testing.T) {
		t.Parallel()
		caches := &clustermanager.Downstream{
			Namespaces:      selfreadtest.NewNamespaceCache(t, selfreadtest.Namespaces()...),
			AccessSetLookup: selfreadtest.NewAccessStore(t, downstream...),
		}
		manager := &selfreadtest.FakeManager{Downstreams: map[string]*clustermanager.Downstream{"c-a": caches}}
		notSynced := []cache.InformerSynced{func() bool { return false }}
		store := New(selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...),
			selfreadtest.NewAccessStore(t, selfreadtest.ProjectMemberGrants("c-a", "p-1", alice)...),
			func() DownstreamGetter { return manager }, notSynced)

		_, err := store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a"), "ns-1", &metav1.GetOptions{ResourceVersion: "5"})
		assert.Equal(t, int32(http.StatusBadRequest), selfreadtest.StatusCode(err))
	})
}

func TestNamespaceStoreListWithoutANamespaceIsABadRequest(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	store := namespaceStoreFixture(t, selfreadtest.AdminGrants(alice), selfreadtest.AdminGrants(alice))

	_, err := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice"), ""), nil)
	assert.Equal(t, int32(http.StatusBadRequest), selfreadtest.StatusCode(err))
}

func TestNamespaceStoreListResourceVersion(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	store := namespaceStoreFixture(t, selfreadtest.AdminGrants(alice), selfreadtest.AdminGrants(alice))

	_, err := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a"),
		&metainternalversion.ListOptions{ResourceVersion: "5"})
	assert.Equal(t, int32(http.StatusBadRequest), selfreadtest.StatusCode(err))
}

func TestNamespaceStoreUnavailableCluster(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	now := time.Now()
	deleting := func(cluster *apimgmtv3.Cluster) {
		cluster.DeletionTimestamp = &metav1.Time{Time: now}
	}
	notProvisioned := func(cluster *apimgmtv3.Cluster) {
		apimgmtv3.ClusterConditionProvisioned.False(cluster)
	}

	tests := []struct {
		name           string
		state          clustermanager.ControllersState
		changeCluster  func(*apimgmtv3.Cluster)
		wantRetryAfter int32
	}{
		{
			name:           "StartingRecordIsRetried",
			state:          clustermanager.ControllersState{Phase: clustermanager.ControllersStarting},
			wantRetryAfter: selfread.RetryAfterSeconds,
		},
		{
			name:           "StoppedProvisionedClusterIsRetried",
			state:          clustermanager.ControllersState{Phase: clustermanager.ControllersStopped},
			wantRetryAfter: selfread.RetryAfterSeconds,
		},
		{
			name:          "StoppedClusterThatIsNotProvisionedIsNotRetried",
			state:         clustermanager.ControllersState{Phase: clustermanager.ControllersStopped},
			changeCluster: notProvisioned,
		},
		{
			name:          "StoppedClusterBeingDeletedIsNotRetried",
			state:         clustermanager.ControllersState{Phase: clustermanager.ControllersStopped},
			changeCluster: deleting,
		},
		{
			name:  "FailedStartWaitingToRetryIsNotRetried",
			state: clustermanager.ControllersState{Phase: clustermanager.ControllersFailed, RetryAt: now.Add(time.Hour)},
		},
		{
			name:           "FailedStartThatCanRetryNowIsRetried",
			state:          clustermanager.ControllersState{Phase: clustermanager.ControllersFailed},
			wantRetryAfter: selfread.RetryAfterSeconds,
		},
		{
			name:          "FailedStartOfAClusterBeingDeletedIsNotRetried",
			state:         clustermanager.ControllersState{Phase: clustermanager.ControllersFailed},
			changeCluster: deleting,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			clusters := selfreadtest.Clusters()
			if test.changeCluster != nil {
				test.changeCluster(clusters[1])
			}
			manager := &selfreadtest.FakeManager{States: map[string]clustermanager.ControllersState{"c-a": test.state, "c-b": test.state}}
			store := New(selfreadtest.NewClusterCache(t, clusters...), selfreadtest.NewAccessStore(t, selfreadtest.ClusterOwnerGrants("c-a", alice)...),
				func() DownstreamGetter { return manager }, selfreadtest.Synced())

			_, listErr := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a"), nil)
			_, getErr := store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a"), "ns-1", &metav1.GetOptions{})
			for _, err := range []error{listErr, getErr} {
				assert.Equal(t, int32(http.StatusServiceUnavailable), selfreadtest.StatusCode(err))
				assert.Equal(t, "cluster c-a is unavailable", err.Error())
				assert.Equal(t, test.wantRetryAfter, selfreadtest.RetryAfter(err))
			}

			// The same state on a cluster the caller can't see reveals nothing.
			hidden, err := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-b"), nil)
			require.NoError(t, err)
			assert.Empty(t, namespaceNames(t, hidden))
			_, err = store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-b"), "ns-1", &metav1.GetOptions{})
			assert.True(t, apierrors.IsNotFound(err), "got %v", err)
		})
	}
}

func TestNamespaceStoreWithoutAClusterManager(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	store := New(selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...), selfreadtest.NewAccessStore(t, selfreadtest.ClusterOwnerGrants("c-a", alice)...),
		func() DownstreamGetter { return nil }, selfreadtest.Synced())

	for _, cluster := range []string{"c-a", "c-b", "c-zzz"} {
		_, listErr := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice"), cluster), nil)
		_, getErr := store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), cluster), "ns-1", &metav1.GetOptions{})
		for _, err := range []error{listErr, getErr} {
			assert.Equal(t, int32(http.StatusServiceUnavailable), selfreadtest.StatusCode(err), cluster)
			assert.Equal(t, int32(selfread.RetryAfterSeconds), selfreadtest.RetryAfter(err), cluster)
		}
	}
}

func TestNamespaceStoreReadiness(t *testing.T) {
	t.Parallel()
	alice := selfreadtest.UserSubject("u-alice")
	manager := &selfreadtest.FakeManager{}
	store := New(selfreadtest.NewClusterCache(t, selfreadtest.Clusters()...), selfreadtest.NewAccessStore(t, selfreadtest.AdminGrants(alice)...),
		func() DownstreamGetter { return manager }, []cache.InformerSynced{func() bool { return false }})

	_, listErr := store.List(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-a"), nil)
	_, getErr := store.Get(selfreadtest.UserContext(selfreadtest.User("u-alice"), "c-zzz"), "ns-1", &metav1.GetOptions{})
	for _, err := range []error{listErr, getErr} {
		assert.Equal(t, int32(http.StatusServiceUnavailable), selfreadtest.StatusCode(err))
		assert.Equal(t, int32(selfread.RetryAfterSeconds), selfreadtest.RetryAfter(err))
	}
}

// projectNamespacesGrants is what a project member gets downstream: get on each project namespace.
func projectNamespacesGrants(project string, subject rbacv1.Subject, namespaces ...string) []runtime.Object {
	return selfreadtest.GrantCluster(project+"-namespaces-readonly", subject, selfreadtest.Rule("", "namespaces", namespaces, "get"))
}
