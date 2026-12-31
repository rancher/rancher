package selfreadtest

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/registry/rest"
)

const (
	benchmarkClusters           = 5000
	benchmarkProjectsPerCluster = 4
)

// activeClusterConditions are the conditions an active provisioned cluster carries.
var activeClusterConditions = []string{
	string(apimgmtv3.ClusterConditionReady),
	string(apimgmtv3.ClusterConditionProvisioned),
	string(apimgmtv3.ClusterConditionWaiting),
	string(apimgmtv3.ClusterConditionPreBootstrapped),
	string(apimgmtv3.ClusterConditionAgentDeployed),
	string(apimgmtv3.ClusterConditionConnected),
	string(apimgmtv3.ClusterConditionUpdated),
	string(apimgmtv3.ClusterConditionNoDiskPressure),
	string(apimgmtv3.ClusterConditionNoMemoryPressure),
	string(apimgmtv3.ClusterConditionDefaultProjectCreated),
	string(apimgmtv3.ClusterConditionSystemProjectCreated),
	string(apimgmtv3.ClusterConditionDefaultNamespaceAssigned),
	string(apimgmtv3.ClusterConditionSystemNamespacesAssigned),
	string(apimgmtv3.ClusterConditionSystemAccountCreated),
	string(apimgmtv3.ClusterConditionGlobalAdminsSynced),
	string(apimgmtv3.ClusterConditionInitialRolesPopulated),
	string(apimgmtv3.ClusterConditionServiceAccountMigrated),
	string(apimgmtv3.ClusterConditionSecretsMigrated),
	string(apimgmtv3.ClusterConditionServiceAccountSecretsMigrated),
	string(apimgmtv3.ClusterConditionHarvesterCloudProviderConfigMigrated),
	string(apimgmtv3.ClusterConditionACISecretsMigrated),
	string(apimgmtv3.ClusterConditionRKESecretsMigrated),
}

// benchmarkCluster returns a cluster with every condition in activeClusterConditions, each with
// a reason, a message and both timestamps.
func benchmarkCluster(name string) *apimgmtv3.Cluster {
	cluster := Cluster(name, "Cluster "+name)
	cluster.Status.Conditions = nil
	for _, cond := range activeClusterConditions {
		cluster.Status.Conditions = append(cluster.Status.Conditions, apimgmtv3.ClusterCondition{
			Type:               apimgmtv3.ClusterConditionType(cond),
			Status:             corev1.ConditionTrue,
			Reason:             "Succeeded",
			Message:            fmt.Sprintf("condition %s of cluster %s is true", cond, name),
			LastUpdateTime:     "2026-11-30T12:00:00Z",
			LastTransitionTime: "2026-11-30T11:00:00Z",
		})
	}
	return cluster
}

// BenchmarkFixture returns 5000 clusters with four projects each, and the grants of a group bound
// to every cluster as owner, as a group CRTB on each cluster makes.
func BenchmarkFixture() ([]*apimgmtv3.Cluster, []*apimgmtv3.Project, []runtime.Object) {
	group := GroupSubject("okta_group://everyone")
	var clusters []*apimgmtv3.Cluster
	var projects []*apimgmtv3.Project
	var rbac []runtime.Object
	for i := range benchmarkClusters {
		name := fmt.Sprintf("c-%05d", i)
		clusters = append(clusters, benchmarkCluster(name))
		for j := range benchmarkProjectsPerCluster {
			projects = append(projects, Project(name, fmt.Sprintf("p-%d", j), "Project"))
		}
		rbac = append(rbac, ClusterOwnerGrants(name, group)...)
	}
	return clusters, projects, rbac
}

// BenchmarkList measures two lists of store as the caller in ctx: a full list, and the first page of
// a list with limit=500, as kubectl asks for. Each reports the size of its JSON response.
func BenchmarkList(ctx context.Context, b *testing.B, store rest.Lister) {
	for _, bench := range []struct {
		name    string
		options *metainternalversion.ListOptions
	}{
		{name: "Full"},
		{name: "Limit500", options: &metainternalversion.ListOptions{Limit: 500}},
	} {
		b.Run(bench.name, func(b *testing.B) {
			b.ReportAllocs()
			var size int
			for b.Loop() {
				list, err := store.List(ctx, bench.options)
				require.NoError(b, err)
				body, err := json.Marshal(list)
				require.NoError(b, err)
				size = len(body)
			}
			b.ReportMetric(float64(size), "response-bytes")
		})
	}
}
