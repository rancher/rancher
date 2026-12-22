package client

const (
	WorkloadPodGroupSchedulingConstraintsType          = "workloadPodGroupSchedulingConstraints"
	WorkloadPodGroupSchedulingConstraintsFieldTopology = "topology"
)

type WorkloadPodGroupSchedulingConstraints struct {
	Topology []WorkloadTopologyConstraint `json:"topology,omitempty" yaml:"topology,omitempty"`
}
