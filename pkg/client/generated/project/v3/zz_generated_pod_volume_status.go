package client

const (
	PodVolumeStatusType              = "podVolumeStatus"
	PodVolumeStatusFieldHealthStatus = "healthStatus"
	PodVolumeStatusFieldHostPhase    = "hostPhase"
	PodVolumeStatusFieldName         = "name"
)

type PodVolumeStatus struct {
	HealthStatus *VolumeHealthStatus `json:"healthStatus,omitempty" yaml:"healthStatus,omitempty"`
	HostPhase    string              `json:"hostPhase,omitempty" yaml:"hostPhase,omitempty"`
	Name         string              `json:"name,omitempty" yaml:"name,omitempty"`
}
