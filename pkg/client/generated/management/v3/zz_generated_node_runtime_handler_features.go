package client

const (
	NodeRuntimeHandlerFeaturesType                         = "nodeRuntimeHandlerFeatures"
	NodeRuntimeHandlerFeaturesFieldCgroupNamespaces        = "cgroupNamespaces"
	NodeRuntimeHandlerFeaturesFieldRecursiveReadOnlyMounts = "recursiveReadOnlyMounts"
	NodeRuntimeHandlerFeaturesFieldUserNamespaces          = "userNamespaces"
)

type NodeRuntimeHandlerFeatures struct {
	CgroupNamespaces        *bool `json:"cgroupNamespaces,omitempty" yaml:"cgroupNamespaces,omitempty"`
	RecursiveReadOnlyMounts *bool `json:"recursiveReadOnlyMounts,omitempty" yaml:"recursiveReadOnlyMounts,omitempty"`
	UserNamespaces          *bool `json:"userNamespaces,omitempty" yaml:"userNamespaces,omitempty"`
}
