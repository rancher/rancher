package capr

import (
	"testing"

	provv1 "github.com/rancher/rancher/pkg/apis/provisioning.cattle.io/v1"
	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestCloudCredentialSecretNameForMachinePool(t *testing.T) {
	clusterWith := func(cred string) *provv1.Cluster {
		return &provv1.Cluster{Spec: provv1.ClusterSpec{CloudCredentialSecretName: cred}}
	}
	poolWith := func(cred string) *provv1.RKEMachinePool {
		pool := &provv1.RKEMachinePool{}
		pool.CloudCredentialSecretName = cred
		return pool
	}

	tests := []struct {
		name        string
		cluster     *provv1.Cluster
		machinePool *provv1.RKEMachinePool
		want        string
	}{
		{name: "nil cluster and pool", want: ""},
		{name: "nil pool uses cluster credential", cluster: clusterWith("cluster-cc"), want: "cluster-cc"},
		{name: "pool without credential uses cluster credential", cluster: clusterWith("cluster-cc"), machinePool: &provv1.RKEMachinePool{}, want: "cluster-cc"},
		{name: "pool credential overrides cluster credential", cluster: clusterWith("cluster-cc"), machinePool: poolWith("pool-cc"), want: "pool-cc"},
		{name: "pool credential with nil cluster", machinePool: poolWith("pool-cc"), want: "pool-cc"},
		{name: "no credential anywhere", cluster: clusterWith(""), machinePool: &provv1.RKEMachinePool{}, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, CloudCredentialSecretNameForMachinePool(tt.cluster, tt.machinePool))
		})
	}
}

func TestFindMachinePool(t *testing.T) {
	cluster := &provv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "c"},
		Spec: provv1.ClusterSpec{
			RKEConfig: &provv1.RKEConfig{
				MachinePools: []provv1.RKEMachinePool{{Name: "pool1"}, {Name: "pool2"}},
			},
		},
	}

	found := FindMachinePool(cluster, "pool2")
	if assert.NotNil(t, found) {
		assert.Equal(t, "pool2", found.Name)
		// Must point into the cluster's slice, not a copy.
		assert.Same(t, &cluster.Spec.RKEConfig.MachinePools[1], found)
	}

	assert.Nil(t, FindMachinePool(cluster, "missing"))
	assert.Nil(t, FindMachinePool(nil, "pool1"))
	assert.Nil(t, FindMachinePool(&provv1.Cluster{}, "pool1"))
}
