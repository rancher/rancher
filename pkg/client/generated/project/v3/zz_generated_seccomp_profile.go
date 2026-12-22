package client

const (
	SeccompProfileType                  = "seccompProfile"
	SeccompProfileFieldLocalhostProfile = "localhostProfile"
	SeccompProfileFieldOCI              = "oci"
	SeccompProfileFieldType             = "type"
)

type SeccompProfile struct {
	LocalhostProfile string              `json:"localhostProfile,omitempty" yaml:"localhostProfile,omitempty"`
	OCI              *SecurityProfileOCI `json:"oci,omitempty" yaml:"oci,omitempty"`
	Type             string              `json:"type,omitempty" yaml:"type,omitempty"`
}
