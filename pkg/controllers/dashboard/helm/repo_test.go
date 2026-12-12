package helm

import (
	"errors"
	"slices"
	"testing"
	"time"

	catalog "github.com/rancher/rancher/pkg/apis/catalog.cattle.io/v1"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/rancher/wrangler/v3/pkg/genericcondition"
	"github.com/rancher/wrangler/v3/pkg/summary"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestClusterRepoOnChangeDownloadCondition(t *testing.T) {
	tests := []struct {
		name                     string
		hasDownloadCondition     bool
		expectedStatusUpdates    int
		expectedConditionMessage string
	}{
		{
			name:                     "sets downloading condition when absent",
			expectedStatusUpdates:    2,
			expectedConditionMessage: "downloading",
		},
		{
			name:                     "does not reset existing download condition",
			hasDownloadCondition:     true,
			expectedStatusUpdates:    1,
			expectedConditionMessage: "previous download",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			clusterRepos := fake.NewMockNonNamespacedControllerInterface[*catalog.ClusterRepo, *catalog.ClusterRepoList](ctrl)
			clusterRepo := &catalog.ClusterRepo{
				ObjectMeta: metav1.ObjectMeta{
					Name:            "test-repo",
					ResourceVersion: "1",
					Generation:      1,
				},
				Status: catalog.RepoStatus{
					ObservedGeneration: 1,
				},
			}
			if tt.hasDownloadCondition {
				clusterRepo.Status.Conditions = []genericcondition.GenericCondition{
					{
						Type:    string(repoCondition),
						Status:  corev1.ConditionFalse,
						Reason:  "previous",
						Message: "previous download",
					},
				}
			}

			var updatedStatuses []catalog.RepoStatus

			clusterRepos.EXPECT().
				Get(clusterRepo.Name, metav1.GetOptions{}).
				Return(clusterRepo, nil)

			clusterRepos.EXPECT().
				UpdateStatus(gomock.Any()).
				DoAndReturn(func(updated *catalog.ClusterRepo) (*catalog.ClusterRepo, error) {
					updatedStatuses = append(updatedStatuses, *updated.Status.DeepCopy())
					return updated, nil
				}).
				Times(tt.expectedStatusUpdates)

			clusterRepos.EXPECT().EnqueueAfter(clusterRepo.Name, gomock.Any()).Times(1)

			handler := &repoHandler{clusterRepos: clusterRepos}
			_, err := handler.ClusterRepoOnChange(clusterRepo.Name, clusterRepo)

			assert.NoError(t, err)

			foundDownloadingCondition := slices.ContainsFunc(updatedStatuses, func(s catalog.RepoStatus) bool {
				return slices.ContainsFunc(s.Conditions, func(c genericcondition.GenericCondition) bool {
					return c.Message == "downloading"
				})
			})

			if tt.hasDownloadCondition {
				assert.False(t, foundDownloadingCondition)
			} else {
				assert.True(t, foundDownloadingCondition)
				require.Len(t, updatedStatuses, 2)
				require.Len(t, updatedStatuses[0].Conditions, 1)
				initial := updatedStatuses[0].Conditions[0]
				assert.Equal(t, corev1.ConditionUnknown, initial.Status)
				assert.Empty(t, initial.Reason)
				assert.Equal(t, tt.expectedConditionMessage, initial.Message)
				state := summarizeRepoStatus(t, updatedStatuses[0])
				assert.Equal(t, "downloading", state.State)
				assert.True(t, state.Transitioning)
				assert.False(t, state.Error)
				assert.Equal(t, corev1.ConditionTrue, updatedStatuses[1].Conditions[0].Status)
			}
		})
	}
}

func TestDownloadConditionStatusUpdateFailure(t *testing.T) {
	ctrl := gomock.NewController(t)
	clusterRepos := fake.NewMockNonNamespacedControllerInterface[*catalog.ClusterRepo, *catalog.ClusterRepoList](ctrl)
	clusterRepo := &catalog.ClusterRepo{ObjectMeta: metav1.ObjectMeta{Name: "test-repo", ResourceVersion: "1", Generation: 1}}
	updateErr := errors.New("status update failed")
	clusterRepos.EXPECT().Get(clusterRepo.Name, metav1.GetOptions{}).Return(clusterRepo, nil)
	clusterRepos.EXPECT().UpdateStatus(gomock.Any()).Return(nil, updateErr)

	handler := &repoHandler{clusterRepos: clusterRepos}
	_, err := handler.ClusterRepoOnChange(clusterRepo.Name, clusterRepo)
	assert.ErrorIs(t, err, updateErr)
}

func TestDownloadFailureRemainsAnError(t *testing.T) {
	ctrl := gomock.NewController(t)
	clusterRepos := fake.NewMockNonNamespacedControllerInterface[*catalog.ClusterRepo, *catalog.ClusterRepoList](ctrl)
	clusterRepo := &catalog.ClusterRepo{ObjectMeta: metav1.ObjectMeta{Name: "test-repo", Generation: 1}}
	newStatus := clusterRepo.Status.DeepCopy()
	clusterRepos.EXPECT().UpdateStatus(gomock.Any()).DoAndReturn(
		func(updated *catalog.ClusterRepo) (*catalog.ClusterRepo, error) { return updated, nil },
	)
	clusterRepos.EXPECT().EnqueueAfter(clusterRepo.Name, time.Minute)

	updated, err := setConditionWithInterval(clusterRepo, errors.New("download failed"), newStatus,
		time.Minute, repoCondition, "download failed", clusterRepos)
	require.NoError(t, err)
	require.Len(t, updated.Status.Conditions, 1)
	assert.Equal(t, corev1.ConditionFalse, updated.Status.Conditions[0].Status)
	assert.Equal(t, "Error", updated.Status.Conditions[0].Reason)
	state := summarizeRepoStatus(t, updated.Status)
	assert.True(t, state.Error)
	assert.False(t, state.Transitioning)
}

func summarizeRepoStatus(t *testing.T, status catalog.RepoStatus) summary.Summary {
	t.Helper()
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&catalog.ClusterRepo{Status: status})
	require.NoError(t, err)
	resource := &unstructured.Unstructured{Object: obj}
	resource.SetGroupVersionKind(catalog.SchemeGroupVersion.WithKind("ClusterRepo"))
	state := summary.Summarize(resource)
	summary.NormalizeConditions(resource)
	conditions, found, err := unstructured.NestedSlice(resource.Object, "status", "conditions")
	require.NoError(t, err)
	require.True(t, found)
	require.Len(t, conditions, 1)
	normalized, ok := conditions[0].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, state.Error, normalized["error"])
	assert.Equal(t, state.Transitioning, normalized["transitioning"])
	return state
}

func TestClusterRepoOnChangeDoesNotSkipOnRestart(t *testing.T) {
	ctrl := gomock.NewController(t)
	clusterRepos := fake.NewMockNonNamespacedControllerInterface[*catalog.ClusterRepo, *catalog.ClusterRepoList](ctrl)

	clusterRepo := &catalog.ClusterRepo{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "test-repo",
			ResourceVersion: "1",
			Generation:      2,
		},
	}

	var statuses []catalog.RepoStatus

	clusterRepos.EXPECT().
		Get(clusterRepo.Name, metav1.GetOptions{}).
		Return(clusterRepo, nil).
		AnyTimes()
	clusterRepos.EXPECT().
		UpdateStatus(gomock.Any()).
		DoAndReturn(func(updated *catalog.ClusterRepo) (*catalog.ClusterRepo, error) {
			statuses = append(statuses, *updated.Status.DeepCopy())
			return updated, nil
		}).
		AnyTimes()
	clusterRepos.EXPECT().EnqueueAfter(clusterRepo.Name, gomock.Any()).AnyTimes()

	handler := &repoHandler{clusterRepos: clusterRepos}
	_, err := handler.ClusterRepoOnChange(clusterRepo.Name, clusterRepo)
	assert.NoError(t, err)

	if !assert.NotEmpty(t, statuses, "expected the handler to persist the statuses") {
		return
	}

	initialStatus := statuses[0]
	assert.True(t, initialStatus.Conditions[0].Status != corev1.ConditionTrue)
	assert.True(t, initialStatus.Conditions[0].Type == string(repoCondition))
	assert.Less(t, initialStatus.ObservedGeneration, clusterRepo.Generation,
		"the in-progress download must not update the observed generation")

	restarted := clusterRepo.DeepCopy()
	restarted.Status = initialStatus
	assert.False(t, shouldSkip(restarted, defaultHandlerErrRetryPolicy, repoCondition, defaultInterval, clusterRepos, initialStatus.DeepCopy()),
		"a reconcile right after restart must not be skipped while downloading")

	lastStatus := statuses[1]
	assert.True(t, lastStatus.Conditions[0].Status == corev1.ConditionTrue)
	assert.True(t, lastStatus.Conditions[0].Type == string(repoCondition))
	assert.Equal(t, lastStatus.ObservedGeneration, clusterRepo.Generation,
		"the downloaded = true  status must update the observed generation")
}
