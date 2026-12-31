package selfcluster

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	ext "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread/selfreadtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/version"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite the golden files in testdata")

// TestFieldAllowList fails when a type gains a field. Each new field needs a review of what it can
// hold before it is added to the lists below.
func TestFieldAllowList(t *testing.T) {
	t.Parallel()
	condition := []string{"type", "status", "reason", "message", "lastUpdateTime", "lastTransitionTime"}
	summary := []string{"state", "error", "transitioning", "message"}

	tests := []struct {
		name string
		obj  any
		want []string
	}{
		{
			name: "SelfCluster",
			obj:  ext.SelfCluster{},
			want: selfreadtest.Concat(
				[]string{
					"spec.displayName",
					"spec.description",
					"spec.fleetWorkspaceName",
					"spec.internal",
					"spec.localClusterAuthEndpoint.enabled",
					"spec.localClusterAuthEndpoint.fqdn",
					"spec.localClusterAuthEndpoint.caCerts",
					"spec.importedConfig.privateRegistryURL",
					"spec.clusterSecrets.privateRegistryURL",
					"status.driver",
					"status.provider",
					"status.version.gitVersion",
					"status.version.major",
					"status.version.minor",
					"status.version.platform",
					"status.info.machineProvider",
					"status.info.kubernetesVersion",
					"status.info.nodeCount",
					"status.info.arch",
					"status.info.provisioningClusterRef.apiVersion",
					"status.info.provisioningClusterRef.kind",
					"status.info.provisioningClusterRef.namespace",
					"status.info.provisioningClusterRef.name",
					"status.nodeCount",
					"status.linuxWorkerCount",
					"status.windowsWorkerCount",
					"status.capacity",
					"status.allocatable",
					"status.requested",
					"status.limits",
					"status.caCert",
				},
				selfreadtest.Prefixed("status.conditions[].", condition),
				selfreadtest.Prefixed("status.summary.", summary),
			),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got := selfreadtest.FieldPaths(reflect.TypeOf(test.obj), "")
			want := append([]string(nil), test.want...)
			sort.Strings(got)
			sort.Strings(want)
			assert.Equal(t, want, got)
		})
	}
}

func fullCluster() *apimgmtv3.Cluster {
	quantities := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourcePods: resource.MustParse("110")}
	cluster := &apimgmtv3.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "c-full",
			UID:               "uid-full",
			ResourceVersion:   "42",
			Generation:        7,
			CreationTimestamp: metav1.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC),
			Labels:            map[string]string{"provider.cattle.io": "rke2", "env": "prod"},
			Annotations:       map[string]string{"secret.cattle.io/annotation": selfreadtest.SecretValue},
			Finalizers:        []string{selfreadtest.SecretValue},
			OwnerReferences:   []metav1.OwnerReference{{APIVersion: "v1", Kind: "Secret", Name: selfreadtest.SecretValue, UID: "owner"}},
			ManagedFields:     []metav1.ManagedFieldsEntry{{Manager: selfreadtest.SecretValue}},
		},
		Spec: apimgmtv3.ClusterSpec{
			ClusterSpecBase: apimgmtv3.ClusterSpecBase{
				DesiredAgentImage:        selfreadtest.SecretValue,
				AgentImageOverride:       selfreadtest.SecretValue,
				AgentEnvVars:             []corev1.EnvVar{{Name: "X", Value: selfreadtest.SecretValue}},
				LocalClusterAuthEndpoint: apimgmtv3.LocalClusterAuthEndpoint{Enabled: true, FQDN: "c.example.com", CACerts: "ace-ca"},
				ClusterSecrets: apimgmtv3.ClusterSecrets{
					PrivateRegistryURL:    "registry.example.com",
					PrivateRegistrySecret: selfreadtest.SecretValue,
					S3CredentialSecret:    selfreadtest.SecretValue,
				},
			},
			DisplayName:        "Full",
			Description:        "Every field set",
			Internal:           false,
			FleetWorkspaceName: "fleet-default",
			ImportedConfig: &apimgmtv3.ImportedConfig{
				KubeConfig:                 selfreadtest.SecretValue,
				PrivateRegistryURL:         "imported.example.com",
				PrivateRegistryPullSecrets: []string{selfreadtest.SecretValue},
			},
		},
		Status: apimgmtv3.ClusterStatus{
			Driver:                    "imported",
			Provider:                  "rke2",
			AgentImage:                selfreadtest.SecretValue,
			APIEndpoint:               selfreadtest.SecretValue,
			ServiceAccountToken:       selfreadtest.SecretValue,
			ServiceAccountTokenSecret: selfreadtest.SecretValue,
			CACert:                    "api-ca",
			Capacity:                  quantities,
			Allocatable:               quantities,
			Requested:                 quantities,
			Limits:                    quantities,
			AppliedSpec:               apimgmtv3.ClusterSpec{DisplayName: selfreadtest.SecretValue},
			FailedSpec:                &apimgmtv3.ClusterSpec{DisplayName: selfreadtest.SecretValue},
			Version:                   &version.Info{GitVersion: "v1.37.2+rke2r1", Major: "1", Minor: "37", Platform: "linux/amd64", GoVersion: selfreadtest.SecretValue},
			NodeCount:                 3,
			LinuxWorkerCount:          2,
			WindowsWorkerCount:        1,
			PrivateRegistrySecret:     selfreadtest.SecretValue,
			Info: &apimgmtv3.ClusterInfo{
				MachineProvider:   "amazonec2",
				KubernetesVersion: "v1.37.2+rke2r1",
				NodeCount:         3,
				Arch:              "amd64",
				ProvisioningClusterRef: &corev1.ObjectReference{
					APIVersion: "provisioning.cattle.io/v1", Kind: "Cluster", Namespace: "fleet-default", Name: "full",
					UID: selfreadtest.SecretValue, FieldPath: selfreadtest.SecretValue,
				},
			},
			Conditions: []apimgmtv3.ClusterCondition{
				{Type: "Ready", Status: "True", LastUpdateTime: "2026-11-01T10:00:00Z", LastTransitionTime: "2026-11-01T09:00:00Z"},
				{Type: "Connected", Status: "True", Reason: "Up", Message: "connected"},
			},
		},
	}
	return cluster
}

func TestGoldenJSON(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		obj  any
	}{
		{name: "selfcluster", obj: toSelfCluster(fullCluster())},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := json.MarshalIndent(test.obj, "", "  ")
			require.NoError(t, err)
			got = append(got, '\n')
			assert.NotContains(t, string(got), selfreadtest.SecretValue)

			path := filepath.Join("testdata", test.name+".json")
			if *updateGolden {
				require.NoError(t, os.WriteFile(path, got, 0o644))
			}
			want, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, string(want), string(got))
		})
	}
}
