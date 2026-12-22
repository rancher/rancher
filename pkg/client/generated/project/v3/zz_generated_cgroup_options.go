package client

const (
	CgroupOptionsType           = "cgroupOptions"
	CgroupOptionsFieldMountMode = "mountMode"
)

type CgroupOptions struct {
	MountMode string `json:"mountMode,omitempty" yaml:"mountMode,omitempty"`
}
