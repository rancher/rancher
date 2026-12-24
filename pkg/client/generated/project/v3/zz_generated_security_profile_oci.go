package client

const (
	SecurityProfileOCIType             = "securityProfileOCI"
	SecurityProfileOCIFieldBaseProfile = "baseProfile"
	SecurityProfileOCIFieldRef         = "ref"
)

type SecurityProfileOCI struct {
	BaseProfile *SecurityProfileOCIBase `json:"baseProfile,omitempty" yaml:"baseProfile,omitempty"`
	Ref         string                  `json:"ref,omitempty" yaml:"ref,omitempty"`
}
