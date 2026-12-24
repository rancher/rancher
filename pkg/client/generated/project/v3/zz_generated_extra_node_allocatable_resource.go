package client

const (
	ExtraNodeAllocatableResourceType               = "extraNodeAllocatableResource"
	ExtraNodeAllocatableResourceFieldContainerName = "containerName"
	ExtraNodeAllocatableResourceFieldLimits        = "limits"
	ExtraNodeAllocatableResourceFieldRequests      = "requests"
)

type ExtraNodeAllocatableResource struct {
	ContainerName string            `json:"containerName,omitempty" yaml:"containerName,omitempty"`
	Limits        map[string]string `json:"limits,omitempty" yaml:"limits,omitempty"`
	Requests      map[string]string `json:"requests,omitempty" yaml:"requests,omitempty"`
}
