package embedded

import "strings"

const (
	// SourceName is the name used in place of a ClusterRepo name for charts that are not served by any
	// repository: they are built from this repository, embedded in the binary, and installed straight
	// from the embedded set. Releases installed this way carry no cluster-repo-name label.
	SourceName = "rancher-embedded"

	// LocalPrefix is the file name prefix of embedded tarballs that were packaged from a chart directory in this
	// repository (e.g. pkg/webhook/chart) instead of being downloaded from rancher-charts.
	LocalPrefix = "local-"
)

// IsSource reports whether name is the embedded chart source.
func IsSource(name string) bool {
	return name == SourceName
}

func isLocalFile(name string) bool {
	return strings.HasPrefix(name, LocalPrefix)
}
