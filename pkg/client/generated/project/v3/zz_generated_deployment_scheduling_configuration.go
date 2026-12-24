package client

const (
	DeploymentSchedulingConfigurationType                       = "deploymentSchedulingConfiguration"
	DeploymentSchedulingConfigurationFieldDisruptionMode        = "disruptionMode"
	DeploymentSchedulingConfigurationFieldResourceClaims        = "resourceClaims"
	DeploymentSchedulingConfigurationFieldSchedulingConstraints = "schedulingConstraints"
	DeploymentSchedulingConfigurationFieldSchedulingPolicy      = "schedulingPolicy"
)

type DeploymentSchedulingConfiguration struct {
	DisruptionMode        *WorkloadPodGroupDisruptionMode        `json:"disruptionMode,omitempty" yaml:"disruptionMode,omitempty"`
	ResourceClaims        []WorkloadPodGroupResourceClaim        `json:"resourceClaims,omitempty" yaml:"resourceClaims,omitempty"`
	SchedulingConstraints *WorkloadPodGroupSchedulingConstraints `json:"schedulingConstraints,omitempty" yaml:"schedulingConstraints,omitempty"`
	SchedulingPolicy      *WorkloadPodGroupSchedulingPolicy      `json:"schedulingPolicy,omitempty" yaml:"schedulingPolicy,omitempty"`
}
