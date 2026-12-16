package selfcluster

import (
	"fmt"
	"math/rand"
	"testing"
	"time"

	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread/selfreadtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// wholeCluster returns a copy of cluster with its API version and kind, as summary.Summarize needs.
func wholeCluster(cluster *apimgmtv3.Cluster) *apimgmtv3.Cluster {
	whole := cluster.DeepCopy()
	whole.APIVersion, whole.Kind = apimgmtv3.SchemeGroupVersion.WithKind("Cluster").ToAPIVersionAndKind()
	return whole
}

func TestClusterSummaryEqualsSummarizeOnTheWholeObject(t *testing.T) {
	t.Parallel()
	deleted := metav1.NewTime(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))

	tests := []struct {
		name      string
		mutate    func(*apimgmtv3.Cluster)
		wantState string
	}{
		{
			name:      "Active",
			mutate:    func(*apimgmtv3.Cluster) {},
			wantState: "active",
		},
		{
			name: "ProvisionedUnknown",
			mutate: func(cluster *apimgmtv3.Cluster) {
				apimgmtv3.ClusterConditionProvisioned.Unknown(cluster)
				apimgmtv3.ClusterConditionProvisioned.Message(cluster, "waiting for nodes")
			},
			wantState: "provisioning",
		},
		{
			name: "ProvisionedFalse",
			mutate: func(cluster *apimgmtv3.Cluster) {
				apimgmtv3.ClusterConditionProvisioned.False(cluster)
				apimgmtv3.ClusterConditionProvisioned.Message(cluster, "node driver failed")
			},
			wantState: "provisioning",
		},
		{
			name: "ReadyFalseWithAMessage",
			mutate: func(cluster *apimgmtv3.Cluster) {
				apimgmtv3.ClusterConditionReady.False(cluster)
				apimgmtv3.ClusterConditionReady.Message(cluster, "cluster agent is not connected")
			},
			wantState: "unavailable",
		},
		{
			name: "ConditionWithReasonError",
			mutate: func(cluster *apimgmtv3.Cluster) {
				apimgmtv3.ClusterConditionUpdated.True(cluster)
				apimgmtv3.ClusterConditionUpdated.Reason(cluster, "Error")
				apimgmtv3.ClusterConditionUpdated.Message(cluster, "upgrade failed")
			},
			wantState: "error",
		},
		{
			name: "DeletionTimestampSet",
			mutate: func(cluster *apimgmtv3.Cluster) {
				cluster.DeletionTimestamp = &deleted
				cluster.Finalizers = []string{"controller.cattle.io/cluster-agent-controller-cleanup"}
			},
			wantState: "removing",
		},
		{
			name: "ConditionsInTheStatusAnnotation",
			mutate: func(cluster *apimgmtv3.Cluster) {
				cluster.Annotations = map[string]string{
					selfreadtest.StatusAnnotation: `{"conditions":[{"type":"Ready","status":"False","message":"from the annotation"}]}`,
				}
			},
			wantState: "unavailable",
		},
		{
			name: "ReconcilingConditionTrue",
			mutate: func(cluster *apimgmtv3.Cluster) {
				cluster.Status.Conditions = append(cluster.Status.Conditions, apimgmtv3.ClusterCondition{
					Type: "Reconciling", Status: corev1.ConditionTrue, Message: "reconciling",
				})
			},
			wantState: "reconciling",
		},
	}

	// Each fixture runs without a generation and with one. Cluster has no status.observedGeneration,
	// so a set generation always differs from it.
	for _, generation := range []int64{0, 3} {
		for _, test := range tests {
			t.Run(fmt.Sprintf("%sGeneration%d", test.name, generation), func(t *testing.T) {
				t.Parallel()
				cluster := selfreadtest.Cluster("c-a", "Cluster A")
				cluster.Generation = generation
				test.mutate(cluster)

				got := toSelfCluster(cluster).Status.Summary
				assert.Equal(t, selfreadtest.Summarize(wholeCluster(cluster)), got)
				assert.Equal(t, test.wantState, got.State)
			})
		}
	}
}

// TestClusterSummaryFuzz fills every field of clusters at random and compares the summary the store
// returns with summary.Summarize on the whole object. A field the store leaves out of the
// summarizer's input, including one a later wrangler version starts to read, fails the test.
func TestClusterSummaryFuzz(t *testing.T) {
	t.Parallel()
	const seed, runs = 1, 500
	fill := selfreadtest.NewFiller(seed)
	r := rand.New(rand.NewSource(seed))

	states := map[string]int{}
	for i := range runs {
		cluster := &apimgmtv3.Cluster{}
		fill(cluster)
		for _, config := range []**apimgmtv3.MapStringInterface{
			&cluster.Spec.GoogleKubernetesEngineConfig,
			&cluster.Spec.AzureKubernetesServiceConfig,
			&cluster.Spec.AmazonElasticContainerServiceConfig,
			&cluster.Spec.GenericEngineConfig,
		} {
			value := apimgmtv3.MapStringInterface(selfreadtest.MapValue(r))
			*config = &value
		}
		selfreadtest.RandomizeSummaryMetadata(r, &cluster.ObjectMeta)
		for j := range cluster.Status.Conditions {
			condition := selfreadtest.NewRandomCondition(r)
			cluster.Status.Conditions[j].Type = apimgmtv3.ClusterConditionType(condition.Type)
			cluster.Status.Conditions[j].Status = corev1.ConditionStatus(condition.Status)
			cluster.Status.Conditions[j].Reason = condition.Reason
			cluster.Status.Conditions[j].Message = condition.Message
		}
		cached := cluster.DeepCopy()

		want := selfreadtest.Summarize(wholeCluster(cluster))
		got := toSelfCluster(cluster).Status.Summary
		require.Equal(t, want, got, "run %d", i)
		require.Equal(t, cached, cluster, "run %d: the store changed the cached object", i)
		states[got.State]++
	}
	// The random values must reach more than one outcome, or the comparison proves little.
	assert.Greater(t, len(states), 5, "states %v", states)
}
