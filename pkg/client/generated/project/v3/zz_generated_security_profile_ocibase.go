package client

const (
	SecurityProfileOCIBaseType                  = "securityProfileOCIBase"
	SecurityProfileOCIBaseFieldLocalhostProfile = "localhostProfile"
	SecurityProfileOCIBaseFieldType             = "type"
)

type SecurityProfileOCIBase struct {
	LocalhostProfile string `json:"localhostProfile,omitempty" yaml:"localhostProfile,omitempty"`
	Type             string `json:"type,omitempty" yaml:"type,omitempty"`
}
