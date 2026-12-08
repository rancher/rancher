package machineprovision

import (
	"errors"
	"fmt"

	provv1 "github.com/rancher/rancher/pkg/apis/provisioning.cattle.io/v1"
	"github.com/rancher/rancher/pkg/capr"
	"github.com/sirupsen/logrus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	capi "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// OnClusterChangeSyncCloudCredential propagates the cloud credential configured on the provisioning cluster
// (machine pool level, falling back to cluster level) to the existing infrastructure machines of each pool.
//
// The credential lives under spec.common of the machine template, which is excluded from the template hash,
// so changing it updates the template in place without a rollout. CAPI only copies the template at infra
// machine creation, so without this, existing infra machines keep referencing the old credential, and the
// delete job fails once that credential is removed.
//
// Machines that are already being deleted are synced too, so that machines stuck on a deleted credential
// can recover.
func (h *handler) OnClusterChangeSyncCloudCredential(_ string, cluster *provv1.Cluster) (*provv1.Cluster, error) {
	if cluster == nil || cluster.Spec.RKEConfig == nil || len(cluster.Spec.RKEConfig.MachinePools) == 0 {
		return cluster, nil
	}

	machines, err := h.machineCache.List(cluster.Namespace, labels.SelectorFromSet(labels.Set{
		capi.ClusterNameLabel: cluster.Name,
	}))
	if err != nil {
		return cluster, err
	}

	var errs []error
	for _, machine := range machines {
		if err := h.syncInfraMachineCloudCredential(cluster, machine); err != nil {
			errs = append(errs, fmt.Errorf("syncing cloud credential for machine %s/%s: %w", machine.Namespace, machine.Name, err))
		}
	}

	return cluster, errors.Join(errs...)
}

func (h *handler) syncInfraMachineCloudCredential(cluster *provv1.Cluster, machine *capi.Machine) error {
	ref := machine.Spec.InfrastructureRef
	gvk := schema.GroupVersionKind{Group: ref.APIGroup, Version: "v1", Kind: ref.Kind}
	if ref.Name == "" || !validGVK(gvk) {
		return nil
	}

	poolName := machine.Labels[capr.RKEMachinePoolNameLabel]
	if poolName == "" {
		return nil
	}

	machinePool := capr.FindMachinePool(cluster, poolName)
	if machinePool == nil {
		return nil
	}

	desired := capr.CloudCredentialSecretNameForMachinePool(cluster, machinePool)
	if desired == "" {
		return nil
	}

	obj, err := h.dynamic.Get(gvk, machine.Namespace, ref.Name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}

	infra, err := newInfraObject(obj)
	if err != nil {
		return err
	}

	current := infra.data.String("spec", "common", "cloudCredentialSecretName")
	if current == desired {
		return nil
	}

	// Never point an infra machine to a credential that doesn't exist. The machine template generation returns
	// an error in that case as well, so the cluster is already reporting it.
	if _, err := GetCloudCredentialSecret(h.secrets, machine.Namespace, desired); err != nil {
		return err
	}

	// The new credential is assumed to target the same infrastructure as the old one. If it doesn't, the
	// delete job of this machine will run against the new credential's infrastructure.
	logrus.Infof("[machineprovision] %s/%s: updating cloud credential from %q to %q to match machine pool %s of cluster %s",
		infra.meta.GetNamespace(), infra.meta.GetName(), current, desired, poolName, cluster.Name)

	infra.data.SetNested(desired, "spec", "common", "cloudCredentialSecretName")
	_, err = h.dynamic.Update(&unstructured.Unstructured{Object: infra.data})
	return err
}
