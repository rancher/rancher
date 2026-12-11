package machineprovision

import (
	"errors"
	"testing"
	"time"

	provv1 "github.com/rancher/rancher/pkg/apis/provisioning.cattle.io/v1"
	"github.com/rancher/rancher/pkg/capr"
	ctrlfake "github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	capi "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	credTestNamespace = "fleet-default"
	credTestCluster   = "test-cluster"
	oldCred           = "cattle-global-data:cc-old"
	newCred           = "cattle-global-data:cc-new"
	poolCred          = "cattle-global-data:cc-pool"
)

// recordingDynamicFake serves infra machines from a map and records updates.
type recordingDynamicFake struct {
	objects map[string]*unstructured.Unstructured
	getErr  error
	updated []*unstructured.Unstructured
}

func (d *recordingDynamicFake) Get(_ schema.GroupVersionKind, namespace, name string) (runtime.Object, error) {
	if d.getErr != nil {
		return nil, d.getErr
	}
	obj, ok := d.objects[namespace+"/"+name]
	if !ok {
		return nil, apierrors.NewNotFound(schema.GroupResource{Group: capr.RKEMachineAPIGroup, Resource: "harvestermachines"}, name)
	}
	return obj.DeepCopy(), nil
}

func (d *recordingDynamicFake) Update(obj runtime.Object) (runtime.Object, error) {
	u := obj.(*unstructured.Unstructured)
	d.updated = append(d.updated, u)
	return u, nil
}

func (d *recordingDynamicFake) UpdateStatus(obj runtime.Object) (runtime.Object, error) {
	return obj, nil
}

func (d *recordingDynamicFake) Enqueue(schema.GroupVersionKind, string, string) error {
	return nil
}

func (d *recordingDynamicFake) EnqueueAfter(schema.GroupVersionKind, string, string, time.Duration) error {
	return nil
}

func newCredTestInfraMachine(name, cred string, deleting bool) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": capr.RKEMachineAPIVersion,
		"kind":       "HarvesterMachine",
		"metadata": map[string]any{
			"name":      name,
			"namespace": credTestNamespace,
		},
		"spec": map[string]any{
			"common": map[string]any{
				"cloudCredentialSecretName": cred,
			},
		},
	}}
	if deleting {
		now := metav1.Now()
		u.SetDeletionTimestamp(&now)
	}
	return u
}

func newCredTestMachine(name, pool, infraGroup, infraKind string) *capi.Machine {
	labels := map[string]string{capi.ClusterNameLabel: credTestCluster}
	if pool != "" {
		labels[capr.RKEMachinePoolNameLabel] = pool
	}
	return &capi.Machine{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: credTestNamespace,
			Labels:    labels,
		},
		Spec: capi.MachineSpec{
			InfrastructureRef: capi.ContractVersionedObjectReference{
				APIGroup: infraGroup,
				Kind:     infraKind,
				Name:     name,
			},
		},
	}
}

func newCredTestCluster(clusterCred string, pools ...provv1.RKEMachinePool) *provv1.Cluster {
	return &provv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: credTestCluster, Namespace: credTestNamespace},
		Spec: provv1.ClusterSpec{
			CloudCredentialSecretName: clusterCred,
			RKEConfig: &provv1.RKEConfig{
				MachinePools: pools,
			},
		},
	}
}

// clonedFrom sets the annotations CAPI adds to an infra machine cloned from a machine template.
func clonedFrom(u *unstructured.Unstructured, templateName, groupKind string) *unstructured.Unstructured {
	u.SetAnnotations(map[string]string{
		capi.TemplateClonedFromNameAnnotation:      templateName,
		capi.TemplateClonedFromGroupKindAnnotation: groupKind,
	})
	return u
}

const harvesterTemplateGK = "HarvesterMachineTemplate." + capr.RKEMachineAPIGroup

func newCredTestTemplate(name, cred string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": capr.RKEMachineAPIVersion,
		"kind":       "HarvesterMachineTemplate",
		"metadata": map[string]any{
			"name":      name,
			"namespace": credTestNamespace,
		},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"common": map[string]any{
						"cloudCredentialSecretName": cred,
					},
				},
			},
		},
	}}
}

func credTestPool(name, cred string) provv1.RKEMachinePool {
	// CloudCredentialSecretName is promoted from the embedded RKECommonNodeConfig. Assign it instead of using a
	// keyed literal, which requires go1.27.
	pool := provv1.RKEMachinePool{Name: name}
	pool.CloudCredentialSecretName = cred
	return pool
}

func credTestCredential(t *testing.T, u *unstructured.Unstructured) string {
	t.Helper()
	cred, _, err := unstructured.NestedString(u.Object, "spec", "common", "cloudCredentialSecretName")
	require.NoError(t, err)
	return cred
}

func TestOnClusterChangeSyncCloudCredential(t *testing.T) {
	harvester := func(name, pool string) *capi.Machine {
		return newCredTestMachine(name, pool, capr.RKEMachineAPIGroup, "HarvesterMachine")
	}

	tests := []struct {
		name            string
		cluster         *provv1.Cluster
		machines        []*capi.Machine
		infra           []*unstructured.Unstructured
		templates       []*unstructured.Unstructured
		existingSecrets []string
		getErr          error
		wantUpdated     map[string]string // infra machine name -> expected credential
		wantErr         bool
	}{
		{
			name:            "cluster level credential changed",
			cluster:         newCredTestCluster(newCred, credTestPool("pool1", "")),
			machines:        []*capi.Machine{harvester("m1", "pool1")},
			infra:           []*unstructured.Unstructured{newCredTestInfraMachine("m1", oldCred, false)},
			existingSecrets: []string{newCred},
			wantUpdated:     map[string]string{"m1": newCred},
		},
		{
			name:            "pool level credential changed",
			cluster:         newCredTestCluster("", credTestPool("pool1", newCred)),
			machines:        []*capi.Machine{harvester("m1", "pool1")},
			infra:           []*unstructured.Unstructured{newCredTestInfraMachine("m1", oldCred, false)},
			existingSecrets: []string{newCred},
			wantUpdated:     map[string]string{"m1": newCred},
		},
		{
			name:            "pool level credential overrides cluster level",
			cluster:         newCredTestCluster(newCred, credTestPool("pool1", poolCred)),
			machines:        []*capi.Machine{harvester("m1", "pool1")},
			infra:           []*unstructured.Unstructured{newCredTestInfraMachine("m1", oldCred, false)},
			existingSecrets: []string{poolCred},
			wantUpdated:     map[string]string{"m1": poolCred},
		},
		{
			name:        "already up to date",
			cluster:     newCredTestCluster(newCred, credTestPool("pool1", "")),
			machines:    []*capi.Machine{harvester("m1", "pool1")},
			infra:       []*unstructured.Unstructured{newCredTestInfraMachine("m1", newCred, false)},
			wantUpdated: map[string]string{},
		},
		{
			name:        "desired credential does not exist",
			cluster:     newCredTestCluster(newCred, credTestPool("pool1", "")),
			machines:    []*capi.Machine{harvester("m1", "pool1")},
			infra:       []*unstructured.Unstructured{newCredTestInfraMachine("m1", oldCred, false)},
			wantUpdated: map[string]string{},
			wantErr:     true,
		},
		{
			name:            "machine being deleted is still updated",
			cluster:         newCredTestCluster(newCred, credTestPool("pool1", "")),
			machines:        []*capi.Machine{harvester("m1", "pool1")},
			infra:           []*unstructured.Unstructured{newCredTestInfraMachine("m1", oldCred, true)},
			existingSecrets: []string{newCred},
			wantUpdated:     map[string]string{"m1": newCred},
		},
		{
			name:        "machine without pool label is skipped",
			cluster:     newCredTestCluster(newCred, credTestPool("pool1", "")),
			machines:    []*capi.Machine{harvester("m1", "")},
			infra:       []*unstructured.Unstructured{newCredTestInfraMachine("m1", oldCred, false)},
			wantUpdated: map[string]string{},
		},
		{
			name:            "removed pool: uses credential from the cloned-from template",
			cluster:         newCredTestCluster(newCred, credTestPool("pool2", "")),
			machines:        []*capi.Machine{harvester("m1", "pool1")},
			infra:           []*unstructured.Unstructured{clonedFrom(newCredTestInfraMachine("m1", oldCred, true), "pool1-tmpl", harvesterTemplateGK)},
			templates:       []*unstructured.Unstructured{newCredTestTemplate("pool1-tmpl", poolCred)},
			existingSecrets: []string{poolCred, newCred},
			wantUpdated:     map[string]string{"m1": poolCred},
		},
		{
			name:            "removed pool, all pools removed: template credential still applied",
			cluster:         newCredTestCluster(newCred),
			machines:        []*capi.Machine{harvester("m1", "pool1")},
			infra:           []*unstructured.Unstructured{clonedFrom(newCredTestInfraMachine("m1", oldCred, true), "pool1-tmpl", harvesterTemplateGK)},
			templates:       []*unstructured.Unstructured{newCredTestTemplate("pool1-tmpl", poolCred)},
			existingSecrets: []string{poolCred},
			wantUpdated:     map[string]string{"m1": poolCred},
		},
		{
			name:            "removed pool, template gone, current credential deleted: cluster credential fallback",
			cluster:         newCredTestCluster(newCred),
			machines:        []*capi.Machine{harvester("m1", "pool1")},
			infra:           []*unstructured.Unstructured{clonedFrom(newCredTestInfraMachine("m1", oldCred, true), "pool1-tmpl", harvesterTemplateGK)},
			existingSecrets: []string{newCred},
			wantUpdated:     map[string]string{"m1": newCred},
		},
		{
			name:            "removed pool, template credential deleted, current credential deleted: cluster credential fallback",
			cluster:         newCredTestCluster(newCred),
			machines:        []*capi.Machine{harvester("m1", "pool1")},
			infra:           []*unstructured.Unstructured{clonedFrom(newCredTestInfraMachine("m1", oldCred, true), "pool1-tmpl", harvesterTemplateGK)},
			templates:       []*unstructured.Unstructured{newCredTestTemplate("pool1-tmpl", poolCred)},
			existingSecrets: []string{newCred},
			wantUpdated:     map[string]string{"m1": newCred},
		},
		{
			name:            "removed pool, template gone, current credential still exists: not overridden",
			cluster:         newCredTestCluster(newCred),
			machines:        []*capi.Machine{harvester("m1", "pool1")},
			infra:           []*unstructured.Unstructured{newCredTestInfraMachine("m1", oldCred, true)},
			existingSecrets: []string{oldCred, newCred},
			wantUpdated:     map[string]string{},
		},
		{
			name:        "removed pool, nothing resolvable: no update, no error",
			cluster:     newCredTestCluster(""),
			machines:    []*capi.Machine{harvester("m1", "pool1")},
			infra:       []*unstructured.Unstructured{newCredTestInfraMachine("m1", oldCred, true)},
			wantUpdated: map[string]string{},
		},
		{
			name:            "removed pool, cluster credential missing too: no update, no error",
			cluster:         newCredTestCluster(newCred),
			machines:        []*capi.Machine{harvester("m1", "pool1")},
			infra:           []*unstructured.Unstructured{newCredTestInfraMachine("m1", oldCred, true)},
			wantUpdated:     map[string]string{},
			existingSecrets: []string{},
		},
		{
			name:            "removed pool, cloned-from annotation of another API group is ignored",
			cluster:         newCredTestCluster(""),
			machines:        []*capi.Machine{harvester("m1", "pool1")},
			infra:           []*unstructured.Unstructured{clonedFrom(newCredTestInfraMachine("m1", oldCred, true), "pool1-tmpl", "AWSMachineTemplate.infrastructure.cluster.x-k8s.io")},
			templates:       []*unstructured.Unstructured{newCredTestTemplate("pool1-tmpl", poolCred)},
			existingSecrets: []string{poolCred},
			wantUpdated:     map[string]string{},
		},
		{
			name:        "custom machine is skipped",
			cluster:     newCredTestCluster(newCred, credTestPool("pool1", "")),
			machines:    []*capi.Machine{newCredTestMachine("m1", "pool1", capr.RKEMachineAPIGroup, "CustomMachine")},
			infra:       []*unstructured.Unstructured{newCredTestInfraMachine("m1", oldCred, false)},
			wantUpdated: map[string]string{},
		},
		{
			name:        "non rke-machine infrastructure is skipped",
			cluster:     newCredTestCluster(newCred, credTestPool("pool1", "")),
			machines:    []*capi.Machine{newCredTestMachine("m1", "pool1", "elemental.cattle.io", "MachineInventorySelector")},
			infra:       []*unstructured.Unstructured{newCredTestInfraMachine("m1", oldCred, false)},
			wantUpdated: map[string]string{},
		},
		{
			name:        "infra machine not found",
			cluster:     newCredTestCluster(newCred, credTestPool("pool1", "")),
			machines:    []*capi.Machine{harvester("m1", "pool1")},
			wantUpdated: map[string]string{},
		},
		{
			name:        "error getting infra machine",
			cluster:     newCredTestCluster(newCred, credTestPool("pool1", "")),
			machines:    []*capi.Machine{harvester("m1", "pool1")},
			getErr:      errors.New("boom"),
			wantUpdated: map[string]string{},
			wantErr:     true,
		},
		{
			name:    "one machine fails, others are still synced",
			cluster: newCredTestCluster("", credTestPool("pool1", newCred), credTestPool("pool2", poolCred)),
			machines: []*capi.Machine{
				harvester("m1", "pool1"),
				harvester("m2", "pool2"),
			},
			infra: []*unstructured.Unstructured{
				newCredTestInfraMachine("m1", oldCred, false),
				newCredTestInfraMachine("m2", oldCred, false),
			},
			existingSecrets: []string{poolCred}, // newCred is missing, so m1 fails
			wantUpdated:     map[string]string{"m2": poolCred},
			wantErr:         true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)

			machineCache := ctrlfake.NewMockCacheInterface[*capi.Machine](ctrl)
			machineCache.EXPECT().List(credTestNamespace, gomock.Any()).Return(tt.machines, nil)

			existing := map[string]bool{}
			for _, s := range tt.existingSecrets {
				existing[s] = true
			}
			secrets := ctrlfake.NewMockCacheInterface[*corev1.Secret](ctrl)
			secrets.EXPECT().Get(gomock.Any(), gomock.Any()).DoAndReturn(func(ns, name string) (*corev1.Secret, error) {
				if existing[ns+":"+name] {
					return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}, nil
				}
				return nil, apierrors.NewNotFound(corev1.Resource("secrets"), name)
			}).AnyTimes()

			dyn := &recordingDynamicFake{objects: map[string]*unstructured.Unstructured{}, getErr: tt.getErr}
			for _, obj := range append(tt.infra, tt.templates...) {
				dyn.objects[obj.GetNamespace()+"/"+obj.GetName()] = obj
			}

			h := &handler{
				machineCache: machineCache,
				secrets:      secrets,
				dynamic:      dyn,
			}

			got, err := h.OnClusterChangeSyncCloudCredential("", tt.cluster)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, tt.cluster, got)

			updated := map[string]string{}
			for _, u := range dyn.updated {
				updated[u.GetName()] = credTestCredential(t, u)
			}
			assert.Equal(t, tt.wantUpdated, updated)
		})
	}
}

func TestOnClusterChangeSyncCloudCredentialNoop(t *testing.T) {
	// No machine cache calls are expected for these clusters.
	h := &handler{machineCache: ctrlfake.NewMockCacheInterface[*capi.Machine](gomock.NewController(t))}

	for name, cluster := range map[string]*provv1.Cluster{
		"nil cluster":   nil,
		"no rke config": {ObjectMeta: metav1.ObjectMeta{Name: credTestCluster, Namespace: credTestNamespace}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := h.OnClusterChangeSyncCloudCredential("", cluster)
			assert.NoError(t, err)
			assert.Equal(t, cluster, got)
		})
	}
}
