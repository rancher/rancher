package machineprovision

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestObjectsMachineStoragePath(t *testing.T) {
	tests := []struct {
		name              string
		bootstrapRequired bool
	}{
		{
			name:              "create job",
			bootstrapRequired: true,
		},
		{
			name:              "delete job",
			bootstrapRequired: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objs := objects(false, driverArgs{
				MachineName:         "test-machine",
				MachineNamespace:    "fleet-default",
				StateSecretName:     "test-machine-machine-state",
				BootstrapRequired:   tt.bootstrapRequired,
				BootstrapSecretName: "test-machine-bootstrap",
				EnvSecret: &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-machine-machine-driver-secret",
						Namespace: "fleet-default",
					},
				},
				Args: []string{"create", "test-machine"},
			})

			var job *batchv1.Job
			for _, obj := range objs {
				if j, ok := obj.(*batchv1.Job); ok {
					job = j
				}
			}
			require.NotNil(t, job)
			require.Len(t, job.Spec.Template.Spec.Containers, 1)

			assert.Contains(t, job.Spec.Template.Spec.Containers[0].Env, corev1.EnvVar{
				Name:  "MACHINE_STORAGE_PATH",
				Value: "/home/machine/.docker/machine",
			})
		})
	}
}
