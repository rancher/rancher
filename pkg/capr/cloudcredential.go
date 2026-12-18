package capr

import (
	provv1 "github.com/rancher/rancher/pkg/apis/provisioning.cattle.io/v1"
)

// CloudCredentialSecretNameForMachinePool returns the cloud credential secret name a machine pool should use:
// the pool-level credential if set, otherwise the cluster-level credential.
func CloudCredentialSecretNameForMachinePool(cluster *provv1.Cluster, machinePool *provv1.RKEMachinePool) string {
	if machinePool != nil && machinePool.CloudCredentialSecretName != "" {
		return machinePool.CloudCredentialSecretName
	}
	if cluster == nil {
		return ""
	}
	return cluster.Spec.CloudCredentialSecretName
}

// FindMachinePool returns the machine pool with the given name, or nil if it doesn't exist.
func FindMachinePool(cluster *provv1.Cluster, poolName string) *provv1.RKEMachinePool {
	if cluster == nil || cluster.Spec.RKEConfig == nil {
		return nil
	}
	for i := range cluster.Spec.RKEConfig.MachinePools {
		if cluster.Spec.RKEConfig.MachinePools[i].Name == poolName {
			return &cluster.Spec.RKEConfig.MachinePools[i]
		}
	}
	return nil
}
