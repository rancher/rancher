package selfproject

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

// wholeProject returns a copy of project with its API version and kind, as summary.Summarize needs.
func wholeProject(project *apimgmtv3.Project) *apimgmtv3.Project {
	whole := project.DeepCopy()
	whole.APIVersion, whole.Kind = apimgmtv3.SchemeGroupVersion.WithKind("Project").ToAPIVersionAndKind()
	return whole
}

func withCondition(conditionType string, status corev1.ConditionStatus, reason, message string) func(*apimgmtv3.Project) {
	return func(project *apimgmtv3.Project) {
		project.Status.Conditions = append(project.Status.Conditions, apimgmtv3.ProjectCondition{
			Type: conditionType, Status: status, Reason: reason, Message: message,
		})
	}
}

func TestProjectSummaryEqualsSummarizeOnTheWholeObject(t *testing.T) {
	t.Parallel()
	deleted := metav1.NewTime(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))

	tests := []struct {
		name      string
		mutate    func(*apimgmtv3.Project)
		wantState string
	}{
		{
			name:      "Active",
			mutate:    withCondition("BackingNamespaceCreated", corev1.ConditionTrue, "", ""),
			wantState: "active",
		},
		{
			name:      "NoConditions",
			mutate:    func(*apimgmtv3.Project) {},
			wantState: "active",
		},
		{
			name:      "ProvisionedUnknown",
			mutate:    withCondition("Provisioned", corev1.ConditionUnknown, "", "waiting"),
			wantState: "provisioning",
		},
		{
			name:      "ProvisionedFalse",
			mutate:    withCondition("Provisioned", corev1.ConditionFalse, "", "failed"),
			wantState: "provisioning",
		},
		{
			name:      "ReadyFalseWithAMessage",
			mutate:    withCondition("Ready", corev1.ConditionFalse, "", "not ready"),
			wantState: "unavailable",
		},
		{
			name:      "ConditionWithReasonError",
			mutate:    withCondition("InitialRolesPopulated", corev1.ConditionTrue, "Error", "roles failed"),
			wantState: "error",
		},
		{
			name: "DeletionTimestampSet",
			mutate: func(project *apimgmtv3.Project) {
				project.DeletionTimestamp = &deleted
				project.Finalizers = []string{"controller.cattle.io/mgmt-project-rbac-remove"}
			},
			wantState: "removing",
		},
		{
			name: "ConditionsInTheStatusAnnotation",
			mutate: func(project *apimgmtv3.Project) {
				project.Annotations = map[string]string{
					selfreadtest.StatusAnnotation: `{"conditions":[{"type":"BackingNamespaceCreated","status":"Unknown","message":"from the annotation"}]}`,
				}
			},
			wantState: "configuring",
		},
	}

	// Each fixture runs without a generation and with one. Project has no status.observedGeneration,
	// so a set generation always differs from it.
	for _, generation := range []int64{0, 3} {
		for _, test := range tests {
			t.Run(fmt.Sprintf("%sGeneration%d", test.name, generation), func(t *testing.T) {
				t.Parallel()
				project := selfreadtest.Project("c-a", "p-1", "Project 1")
				project.Generation = generation
				test.mutate(project)

				got := toSelfProject(project).Status.Summary
				assert.Equal(t, selfreadtest.Summarize(wholeProject(project)), got)
				assert.Equal(t, test.wantState, got.State)
			})
		}
	}
}

// TestProjectSummaryFuzz fills every field of projects at random and compares the summary the store
// returns with summary.Summarize on the whole object. A field the store leaves out of the
// summarizer's input, including one a later wrangler version starts to read, fails the test.
func TestProjectSummaryFuzz(t *testing.T) {
	t.Parallel()
	const seed, runs = 1, 2000
	fill := selfreadtest.NewFiller(seed)
	r := rand.New(rand.NewSource(seed))

	states := map[string]int{}
	for i := range runs {
		project := &apimgmtv3.Project{}
		fill(project)
		selfreadtest.RandomizeSummaryMetadata(r, &project.ObjectMeta)
		for j := range project.Status.Conditions {
			condition := selfreadtest.NewRandomCondition(r)
			project.Status.Conditions[j].Type = condition.Type
			project.Status.Conditions[j].Status = corev1.ConditionStatus(condition.Status)
			project.Status.Conditions[j].Reason = condition.Reason
			project.Status.Conditions[j].Message = condition.Message
		}
		cached := project.DeepCopy()

		want := selfreadtest.Summarize(wholeProject(project))
		got := toSelfProject(project).Status.Summary
		require.Equal(t, want, got, "run %d", i)
		require.Equal(t, cached, project, "run %d: the store changed the cached object", i)
		states[got.State]++
	}
	// The random values must reach more than one outcome, or the comparison proves little.
	assert.Greater(t, len(states), 5, "states %v", states)
}
