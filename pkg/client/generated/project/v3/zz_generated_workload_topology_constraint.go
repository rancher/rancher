package client

const (
	WorkloadTopologyConstraintType     = "workloadTopologyConstraint"
	WorkloadTopologyConstraintFieldKey = "key"
)

type WorkloadTopologyConstraint struct {
	Key string `json:"key,omitempty" yaml:"key,omitempty"`
}
