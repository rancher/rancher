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
// can recover. That includes machines whose pool was removed from the cluster spec, see resolveRemovedPoolCredential.
func (h *handler) OnClusterChangeSyncCloudCredential(_ string, cluster *provv1.Cluster) (*provv1.Cluster, error) {
	if cluster == nil || cluster.Spec.RKEConfig == nil {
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

	var desired, source string
	if machinePool := capr.FindMachinePool(cluster, poolName); machinePool != nil {
		desired = capr.CloudCredentialSecretNameForMachinePool(cluster, machinePool)
		if desired == "" || desired == current {
			return nil
		}
		if _, err := GetCloudCredentialSecret(h.secrets, machine.Namespace, desired); err != nil {
			return err
		}
		source = "machine pool " + poolName
	} else {
		desired, source, err = h.resolveRemovedPoolCredential(cluster, infra, current)
		if err != nil || desired == "" || desired == current {
			return err
		}
	}

	// The new credential is assumed to target the same infrastructure as the old one. If it doesn't, the
	// delete job of this machine will run against the new credential's infrastructure.
	logrus.Infof("[machineprovision] %s/%s: updating cloud credential from %q to %q to match %s of cluster %s",
		infra.meta.GetNamespace(), infra.meta.GetName(), current, desired, source, cluster.Name)

	infra.data.SetNested(desired, "spec", "common", "cloudCredentialSecretName")
	_, err = h.dynamic.Update(&unstructured.Unstructured{Object: infra.data})
	return err
}

// resolveRemovedPoolCredential resolves the credential for an infra machine whose machine pool no longer exists
// in the cluster spec.
func (h *handler) resolveRemovedPoolCredential(cluster *provv1.Cluster, infra *infraObject, current string) (string, string, error) {
	templateCred, templateName, err := h.clonedFromTemplateCredential(infra)
	if err != nil {
		return "", "", err
	}
	if templateCred != "" && templateCred != current {
		if exists, err := h.cloudCredentialExists(infra.meta.GetNamespace(), templateCred); err != nil || exists {
			return templateCred, "machine template " + templateName, err
		}
	}

	if current != "" {
		if exists, err := h.cloudCredentialExists(infra.meta.GetNamespace(), current); err != nil || exists {
			return "", "", err
		}
	}

	clusterCred := cluster.Spec.CloudCredentialSecretName
	if clusterCred == "" || clusterCred == current {
		return "", "", nil
	}
	if exists, err := h.cloudCredentialExists(infra.meta.GetNamespace(), clusterCred); err != nil || !exists {
		return "", "", err
	}
	return clusterCred, "the cluster (machine pool removed, current credential not found)", nil
}

// clonedFromTemplateCredential returns the cloud credential of the machine template the infra machine was cloned
// from, using the annotations CAPI sets when cloning. It returns an empty name if the template is unknown or gone.
func (h *handler) clonedFromTemplateCredential(infra *infraObject) (string, string, error) {
	annotations := infra.meta.GetAnnotations()
	name := annotations[capi.TemplateClonedFromNameAnnotation]
	if name == "" {
		return "", "", nil
	}

	gk := schema.ParseGroupKind(annotations[capi.TemplateClonedFromGroupKindAnnotation])
	if gk.Group != capr.RKEMachineAPIGroup || gk.Kind == "" {
		return "", "", nil
	}

	obj, err := h.dynamic.Get(gk.WithVersion("v1"), infra.meta.GetNamespace(), name)
	if apierrors.IsNotFound(err) {
		return "", "", nil
	} else if err != nil {
		return "", "", err
	}

	template, err := newInfraObject(obj)
	if err != nil {
		return "", "", err
	}
	return template.data.String("spec", "template", "spec", "common", "cloudCredentialSecretName"), name, nil
}

func (h *handler) cloudCredentialExists(namespace, name string) (bool, error) {
	_, err := GetCloudCredentialSecret(h.secrets, namespace, name)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}
