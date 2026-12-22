package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	types2 "github.com/rancher/rancher/pkg/api/steve/catalog/types"
	catalog "github.com/rancher/rancher/pkg/apis/catalog.cattle.io/v1"
	"github.com/rancher/rancher/pkg/catalogv2/system/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"helm.sh/helm/v4/pkg/action"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	releasecommon "helm.sh/helm/v4/pkg/release/common"
	release "helm.sh/helm/v4/pkg/release/v1"
	repo "helm.sh/helm/v4/pkg/repo/v1"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestGetIntervalOrDefault(t *testing.T) {
	t.Parallel()
	asserts := assert.New(t)
	type testCase struct {
		name     string
		input    string
		expected time.Duration
	}

	testCases := []testCase{
		{
			name:     "Should return the default value of 21600 if input string is empty",
			input:    "",
			expected: 21600 * time.Second,
		},
		{
			name:     "Should return the default value of 21600 if input string is invalid",
			input:    "foo",
			expected: 21600 * time.Second,
		},
		{
			name:     "Should return the time.Duration that corresponds to the given input",
			input:    "60",
			expected: 60 * time.Second,
		},
	}

	for _, test := range testCases {
		actual := getIntervalOrDefault(test.input)
		asserts.Equal(test.expected, actual, test.name)
	}
}

func TestIsInstalled(t *testing.T) {
	t.Parallel()

	standardValues := map[string]any{
		"name": "Pablo",
	}
	newValues := map[string]any{
		"name": "Winston",
	}

	tests := []struct {
		name          string
		latestVersion string
		minVersion    string
		desiredValues map[string]any

		expectedInstalled bool
		expectedVersion   string
		expectedValues    map[string]any
		expectedErr       bool
	}{
		{
			name:          "latest and min are the same as current",
			latestVersion: "1.0.0",
			minVersion:    "1.0.0",
			desiredValues: standardValues,

			expectedInstalled: true,
			expectedVersion:   "",
			expectedValues:    nil,
			expectedErr:       false,
		},
		{
			name:          "latest and min are the same as current but values changed",
			latestVersion: "1.0.0",
			minVersion:    "1.0.0",
			desiredValues: newValues,

			expectedInstalled: false,
			expectedVersion:   "1.0.0",
			expectedValues:    newValues,
			expectedErr:       false,
		},
		{
			name:          "new available latest is ignored",
			latestVersion: "1.1.0",
			minVersion:    "1.0.0",
			desiredValues: standardValues,

			expectedInstalled: true,
			expectedVersion:   "",
			expectedValues:    nil,
			expectedErr:       false,
		},
		{
			name:          "new latest is ignored but new values are honored",
			latestVersion: "1.1.0",
			minVersion:    "1.0.0",
			desiredValues: newValues,

			expectedInstalled: false,
			expectedVersion:   "1.0.0",
			expectedValues:    newValues,
			expectedErr:       false,
		},
		{
			name:          "higher min and even higher latest",
			latestVersion: "1.2.0",
			minVersion:    "1.1.0",
			desiredValues: standardValues,

			expectedInstalled: false,
			expectedVersion:   "1.2.0",
			expectedValues:    standardValues,
			expectedErr:       false,
		},
		{
			name:          "higher min and even higher latest with values changed",
			latestVersion: "1.2.0",
			minVersion:    "1.1.0",
			desiredValues: newValues,

			expectedInstalled: false,
			expectedVersion:   "1.2.0",
			expectedValues:    newValues,
			expectedErr:       false,
		},
		{
			name:          "both min and latest are higher",
			latestVersion: "1.2.0",
			minVersion:    "1.2.0",
			desiredValues: standardValues,

			expectedInstalled: false,
			expectedVersion:   "1.2.0",
			expectedValues:    standardValues,
			expectedErr:       false,
		},
		{
			name:          "both min and latest are higher but values changed",
			latestVersion: "1.2.0",
			minVersion:    "1.2.0",
			desiredValues: newValues,

			expectedInstalled: false,
			expectedVersion:   "1.2.0",
			expectedValues:    newValues,
			expectedErr:       false,
		},
		{
			name:          "latest is higher but min is lower than current",
			latestVersion: "1.1.0",
			minVersion:    "0.9.0",
			desiredValues: standardValues,

			expectedInstalled: true,
			expectedVersion:   "",
			expectedValues:    nil,
			expectedErr:       false,
		},
		{
			name:          "latest is higher but min is lower than current but values changed",
			latestVersion: "1.1.0",
			minVersion:    "0.9.0",
			desiredValues: newValues,

			expectedInstalled: false,
			expectedVersion:   "1.0.0",
			expectedValues:    newValues,
			expectedErr:       false,
		},
		{
			name:          "min version is higher but latest is lower than current",
			latestVersion: "0.9.0",
			minVersion:    "2.0.0",
			desiredValues: standardValues,

			expectedInstalled: false,
			expectedVersion:   "",
			expectedValues:    nil,
			expectedErr:       true,
		},
		{
			name:          "invalid latest version",
			latestVersion: "pug",
			minVersion:    "0.9.0",
			desiredValues: standardValues,

			expectedInstalled: false,
			expectedVersion:   "",
			expectedValues:    nil,
			expectedErr:       true,
		},
		{
			name:          "invalid min version",
			latestVersion: "1.3.0",
			minVersion:    "pug",
			desiredValues: standardValues,

			expectedInstalled: false,
			expectedVersion:   "",
			expectedValues:    nil,
			expectedErr:       true,
		},
		{
			name:          "min and latest are both unset",
			latestVersion: "",
			minVersion:    "",
			desiredValues: standardValues,

			expectedInstalled: false,
			expectedVersion:   "",
			expectedValues:    nil,
			expectedErr:       true,
		},
		{
			name:          "values are merged",
			latestVersion: "1.3.0",
			minVersion:    "1.2.0",
			desiredValues: map[string]any{
				"foo": "bar",
			},

			expectedInstalled: false,
			expectedVersion:   "1.3.0",
			expectedValues: map[string]any{
				"name": "Pablo",
				"foo":  "bar",
			},
			expectedErr: false,
		},
		{
			name:          "new values are empty yet old ones remain in merge",
			latestVersion: "1.3.0",
			minVersion:    "1.2.0",
			desiredValues: map[string]any{},

			expectedInstalled: false,
			expectedVersion:   "1.3.0",
			expectedValues: map[string]any{
				"name": "Pablo",
			},
			expectedErr: false,
		},
	}

	releases := []*release.Release{
		{
			Name: "rancher-webhook",
			Info: &release.Info{Status: releasecommon.StatusDeployed},
			Chart: &chart.Chart{
				Metadata: &chart.Metadata{
					Version: "1.0.0",
				},
			},
			Config: standardValues,
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			installed, version, values, err := desiredVersionAndValues(releases, test.minVersion, test.latestVersion, false, test.desiredValues)
			assert.Equal(t, test.expectedInstalled, installed)
			assert.Equal(t, test.expectedVersion, version)
			assert.Equal(t, test.expectedValues, values)
			assert.Equal(t, test.expectedErr, err != nil)
		})
	}
}

func TestIsInstalledExactVersion(t *testing.T) {
	t.Parallel()

	standardValues := map[string]any{
		"name": "Pablo",
	}
	tests := []struct {
		name           string
		desiredVersion string
		desiredValues  map[string]any
		isExact        bool

		expectedInstalled bool
		expectedVersion   string
		expectedValues    map[string]any
		expectedErr       bool
	}{
		{
			name:           "exact is higher than current",
			desiredVersion: "2.0.0",
			desiredValues:  standardValues,
			isExact:        true,

			expectedInstalled: false,
			expectedVersion:   "2.0.0",
			expectedValues:    standardValues,
			expectedErr:       false,
		},
		{
			name:           "exact is lower than current with no downgrade",
			desiredVersion: "0.9.0",
			desiredValues:  standardValues,

			expectedInstalled: true,
			expectedVersion:   "",
			expectedValues:    nil,
			expectedErr:       false,
		},
		{
			name:           "exact is lower than current with downgrade",
			desiredVersion: "0.9.0",
			desiredValues:  standardValues,
			isExact:        true,

			expectedInstalled: false,
			expectedVersion:   "0.9.0",
			expectedValues:    standardValues,
			expectedErr:       false,
		},
		{
			name:           "exact matches current",
			desiredVersion: "1.0.0+up4.5.6-rc.9",
			desiredValues:  nil,
			isExact:        true,

			expectedInstalled: true,
			expectedVersion:   "",
			expectedValues:    nil,
			expectedErr:       false,
		},
		{
			name:           "exact matches current but values changed and got merged",
			desiredVersion: "1.0.0+up4.5.6-rc.9",
			desiredValues: map[string]any{
				"foo": "bar",
			},
			isExact: true,

			expectedInstalled: false,
			expectedVersion:   "1.0.0+up4.5.6-rc.9",
			expectedValues: map[string]any{
				"name": "Pablo",
				"foo":  "bar",
			},
			expectedErr: false,
		},
		{
			name:           "exact has different metadata than current",
			desiredVersion: "1.0.0+up4.5.6-rc.10",
			desiredValues:  standardValues,
			isExact:        true,

			expectedInstalled: false,
			expectedVersion:   "1.0.0+up4.5.6-rc.10",
			expectedValues:    standardValues,
			expectedErr:       false,
		},
	}

	releases := []*release.Release{
		{
			Name: "rancher-webhook",
			Info: &release.Info{Status: releasecommon.StatusDeployed},
			Chart: &chart.Chart{
				Metadata: &chart.Metadata{
					Version: "1.0.0+up4.5.6-rc.9",
				},
			},
			Config: standardValues,
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			// Note that the minVersion argument must be an empty string.
			installed, version, values, err := desiredVersionAndValues(releases, "", test.desiredVersion, test.isExact, test.desiredValues)
			assert.Equal(t, test.expectedInstalled, installed)
			assert.Equal(t, test.expectedVersion, version)
			assert.Equal(t, test.expectedValues, values)
			assert.Equal(t, test.expectedErr, err != nil)
		})
	}
}

func TestInstall(t *testing.T) {
	t.Parallel()
	asserts := assert.New(t)
	type testInput struct {
		namespace            string
		chartName            string
		releaseName          string
		minVersion           string
		exactVersion         string
		values               map[string]interface{}
		takeOwnership        bool
		installImageOverride string
		cpTolerations        []v1.Toleration
	}
	type testMocks struct {
		indexOutput               *repo.IndexFile
		indexError                error
		isInstalledReleasesOutput []*release.Release
		isInstalledReleasesError  error
		hasStatusOutput           []*release.Release
		hasStatusError            error
		upgradeOutput             *catalog.Operation
		upgradeError              error
		podGetOutput              *v1.Pod
		podGetError               error
	}
	type testCase struct {
		name     string
		input    testInput
		mocks    testMocks
		expected error
		skip     bool
	}
	mockIndex := &repo.IndexFile{
		Entries: map[string]repo.ChartVersions{
			"test-chart": []*repo.ChartVersion{{Metadata: &chart.Metadata{Version: "102.0.0+up1.0.0"}}},
		},
	}

	testCases := []testCase{
		{
			name:     "Should return error if not able to get index file from rancher-charts",
			mocks:    testMocks{indexError: errors.New("error")},
			expected: errors.New("error"),
		},
		{
			name: "Should return error if the exact version of the chart does not exists",
			input: testInput{
				chartName:    "test-chart",
				releaseName:  "test-chart",
				exactVersion: "100.1.0+up0.6.1",
			},
			mocks: testMocks{
				indexOutput: mockIndex,
			},
			expected: fmt.Errorf("no chart version found for test-chart-100.1.0+up0.6.1"),
		},
		{
			name: "Should do nothing if the chart is already installed",
			input: testInput{
				namespace:   "test",
				chartName:   "test-chart",
				releaseName: "test-chart",
			},
			mocks: testMocks{
				indexOutput: mockIndex,
				isInstalledReleasesOutput: []*release.Release{{
					Info:  &release.Info{Status: releasecommon.StatusDeployed},
					Chart: &chart.Chart{Metadata: &chart.Metadata{Version: "102.0.0+up1.0.0"}},
				}},
			},
			expected: nil,
		},
		{
			name: "Should return error if not able list helm releases",
			input: testInput{
				chartName:   "test-chart",
				releaseName: "test-chart",
			},
			mocks: testMocks{
				indexOutput:              mockIndex,
				isInstalledReleasesError: errors.New("error"),
			},
			expected: errors.New("error"),
		},
		{
			name: "Should return error if the available chart version is lower than the min version",
			input: testInput{
				namespace:   "test",
				chartName:   "test-chart",
				releaseName: "test-chart",
				minVersion:  "102.0.0+up1.0.0",
			},
			mocks: testMocks{
				indexOutput: &repo.IndexFile{
					Entries: map[string]repo.ChartVersions{
						"test-chart": []*repo.ChartVersion{{Metadata: &chart.Metadata{Version: "101.0.0+up1.0.0"}}},
					},
				},
				isInstalledReleasesOutput: []*release.Release{{
					Info:  &release.Info{Status: releasecommon.StatusDeployed},
					Chart: &chart.Chart{Metadata: &chart.Metadata{Version: "100.0.0+up1.0.0"}},
				}},
			},
			expected: errors.New("no chart version found for test-chart-102.0.0+up1.0.0"),
		},
		{
			name: "Should do nothing if chart is pending upgrade, pending install or pending rollback",
			input: testInput{
				chartName:   "test-chart",
				releaseName: "test-chart",
			},
			mocks: testMocks{
				indexOutput: mockIndex,
				hasStatusOutput: []*release.Release{{
					Chart: &chart.Chart{Metadata: &chart.Metadata{Version: "102.0.0+up1.0.0"}},
				}},
			},
			expected: nil,
		},
		{
			name: "Should return an error if it fails to create an upgrade operation",
			input: testInput{
				chartName:   "test-chart",
				releaseName: "test-chart",
			},
			mocks: testMocks{
				indexOutput:  mockIndex,
				upgradeError: errors.New("error"),
			},
			expected: errors.New("error"),
		},
		{
			name: "Should return nil after the operation pod finishes successfully",
			input: testInput{
				chartName:   "test-chart",
				releaseName: "test-chart",
			},
			mocks: testMocks{
				indexOutput: mockIndex,
				upgradeOutput: &catalog.Operation{
					Status: catalog.OperationStatus{
						PodName:      "install-operation",
						PodNamespace: "cattle-system",
					},
				},
				podGetOutput: &v1.Pod{Status: v1.PodStatus{ContainerStatuses: []v1.ContainerStatus{
					{
						Name:  "helm",
						State: v1.ContainerState{Terminated: &v1.ContainerStateTerminated{ExitCode: 0}},
					},
				}}},
			},
			expected: nil,
		},
		{
			name: "Should return nil after the operation pod finishes successfully with exact version install",
			input: testInput{
				chartName:    "test-chart",
				releaseName:  "test-chart",
				exactVersion: "102.0.0+up1.0.0",
			},
			mocks: testMocks{
				indexOutput: &repo.IndexFile{
					Entries: map[string]repo.ChartVersions{
						"test-chart": []*repo.ChartVersion{
							{Metadata: &chart.Metadata{Version: "102.0.0+up1.0.0"}},
							{Metadata: &chart.Metadata{Version: "102.1.0+up1.0.0"}},
						},
					},
				},
				upgradeOutput: &catalog.Operation{
					Status: catalog.OperationStatus{
						PodName:      "install-operation",
						PodNamespace: "cattle-system",
					},
				},
				podGetOutput: &v1.Pod{Status: v1.PodStatus{ContainerStatuses: []v1.ContainerStatus{
					{
						Name:  "helm",
						State: v1.ContainerState{Terminated: &v1.ContainerStateTerminated{ExitCode: 0}},
					},
				}}},
			},
			expected: nil,
		},
		{
			name: "Should add cp tolerations to values",
			input: testInput{
				chartName:     "test-chart",
				releaseName:   "test-chart",
				exactVersion:  "102.0.0+up1.0.0",
				cpTolerations: []v1.Toleration{{Key: "foo", Value: "bar"}},
			},
			mocks: testMocks{
				indexOutput: &repo.IndexFile{
					Entries: map[string]repo.ChartVersions{
						"test-chart": []*repo.ChartVersion{
							{Metadata: &chart.Metadata{Version: "102.0.0+up1.0.0"}},
							{Metadata: &chart.Metadata{Version: "102.1.0+up1.0.0"}},
						},
					},
				},
				upgradeOutput: &catalog.Operation{
					Status: catalog.OperationStatus{
						PodName:      "install-operation",
						PodNamespace: "cattle-system",
					},
				},
				podGetOutput: &v1.Pod{Status: v1.PodStatus{ContainerStatuses: []v1.ContainerStatus{
					{
						Name:  "helm",
						State: v1.ContainerState{Terminated: &v1.ContainerStateTerminated{ExitCode: 0}},
					},
				}}},
			},
			expected: nil,
		},
		{
			name: "Should not add cp tolerations to values if tolerations array is present in the provided values",
			input: testInput{
				chartName:    "test-chart",
				releaseName:  "test-chart",
				exactVersion: "102.0.0+up1.0.0",
				values: map[string]interface{}{
					"tolerations": []v1.Toleration{{Key: "foo2", Value: "bar2"}},
				},
			},
			mocks: testMocks{
				indexOutput: &repo.IndexFile{
					Entries: map[string]repo.ChartVersions{
						"test-chart": []*repo.ChartVersion{
							{Metadata: &chart.Metadata{Version: "102.0.0+up1.0.0"}},
							{Metadata: &chart.Metadata{Version: "102.1.0+up1.0.0"}},
						},
					},
				},
				upgradeOutput: &catalog.Operation{
					Status: catalog.OperationStatus{
						PodName:      "install-operation",
						PodNamespace: "cattle-system",
					},
				},
				podGetOutput: &v1.Pod{Status: v1.PodStatus{ContainerStatuses: []v1.ContainerStatus{
					{
						Name:  "helm",
						State: v1.ContainerState{Terminated: &v1.ContainerStateTerminated{ExitCode: 0}},
					},
				}}},
			},
			expected: nil,
		},
	}

	for _, test := range testCases {
		if test.skip {
			continue
		}
		UpgradeActionMatcher := mock.MatchedBy(func(r io.Reader) bool {
			upgradeArgs := &types2.ChartUpgradeAction{}
			_ = json.NewDecoder(r).Decode(upgradeArgs)
			if test.input.exactVersion != "" {
				asserts.Equal(true, upgradeArgs.Charts[0].Version == test.input.exactVersion, test.name)
			}
			if test.input.values["tolerations"] != nil {
				tolExpected := test.input.values["tolerations"].([]v1.Toleration)
				tol := upgradeArgs.Charts[0].Values["tolerations"].([]interface{})[0].(map[string]interface{})
				asserts.Equal(true, (tol["value"] == tolExpected[0].Value) && (tol["key"] == tolExpected[0].Key), test.name)
			}
			return true
		})
		contentMock, opsMock, podsMock, settingsMock, helmMock, clusterRepoMock :=
			&mocks.ContentClient{}, &mocks.OperationClient{}, &mocks.PodClient{}, &mocks.SettingController{}, &mocks.HelmClient{}, &mocks.ClusterRepoController{}

		contentMock.On("Index", "", "rancher-charts", "", true).Return(test.mocks.indexOutput, test.mocks.indexError)
		helmMock.On("ListReleases", test.input.namespace, test.input.releaseName, action.ListDeployed).Return(test.mocks.isInstalledReleasesOutput, test.mocks.isInstalledReleasesError)
		helmMock.On("ListReleases", test.input.namespace, test.input.releaseName, action.ListPendingInstall|action.ListPendingUpgrade|action.ListPendingRollback).Return(test.mocks.hasStatusOutput, test.mocks.hasStatusError)
		opsMock.On("Upgrade", context.TODO(), installUser, "", "rancher-charts", UpgradeActionMatcher, test.input.installImageOverride).Return(test.mocks.upgradeOutput, test.mocks.upgradeError)
		opsMock.On("AddCpTaintsToTolerations", []v1.Toleration(nil)).Return(test.input.cpTolerations, nil)
		if test.mocks.podGetOutput != nil || test.mocks.podGetError != nil {
			podsMock.On("Get", test.mocks.upgradeOutput.Status.PodNamespace, test.mocks.upgradeOutput.Status.PodName, metav1.GetOptions{}).Return(test.mocks.podGetOutput, test.mocks.podGetError)
		}
		manager, _ := NewManager(context.TODO(), contentMock, opsMock, podsMock, settingsMock, clusterRepoMock, helmMock)
		err := manager.install(test.input.namespace, test.input.chartName, test.input.releaseName, test.input.minVersion, test.input.exactVersion, test.input.values, test.input.takeOwnership, test.input.installImageOverride, false)
		if test.expected == nil {
			asserts.Nil(err, test.name)
		} else {
			assert.NotNil(t, err, test.name)
			asserts.Equal(test.expected.Error(), err.Error(), test.name)
		}
	}
}

// TestInstallEmbeddedSourceNotCompiledIn checks that a chart from the embedded source never falls back to a repository:
// without the chart in the embedded set there is no index lookup and no operation.
func TestInstallEmbeddedSourceNotCompiledIn(t *testing.T) {
	contentMock, opsMock, podsMock, settingsMock, helmMock, clusterRepoMock :=
		&mocks.ContentClient{}, &mocks.OperationClient{}, &mocks.PodClient{}, &mocks.SettingController{}, &mocks.HelmClient{}, &mocks.ClusterRepoController{}
	manager, _ := NewManager(context.TODO(), contentMock, opsMock, podsMock, settingsMock, clusterRepoMock, helmMock)

	err := manager.install("cattle-system", "rancher-webhook", "rancher-webhook", "", "2.17.0", nil, true, "", true)
	assert.ErrorIs(t, err, repo.ErrNoChartName)
	// strict mocks: any call on content (Index) or operations (Upgrade) would have panicked
	contentMock.AssertNotCalled(t, "Index")
	opsMock.AssertNotCalled(t, "Upgrade")
}

func TestEnsureEmbeddedIsADifferentChartThanEnsure(t *testing.T) {
	manager, _ := NewManager(context.TODO(), nil, nil, nil, nil, nil, nil)
	key := releaseKey{namespace: "cattle-system", releaseName: "rancher-webhook"}

	assert.NoError(t, manager.Ensure("cattle-system", "rancher-webhook", "rancher-webhook", "", "2.17.0", nil, true, ""))
	assert.False(t, manager.desiredCharts[key].key.embedded)

	// same chart and version, but from the embedded source: replaces the desired chart
	assert.NoError(t, manager.EnsureEmbedded("cattle-system", "rancher-webhook", "rancher-webhook", "2.17.0", nil, true, ""))
	assert.True(t, manager.desiredCharts[key].key.embedded)
}
