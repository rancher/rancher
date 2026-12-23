//go:build !embedded_systemcharts

package embedded

import "io"

// hasBundled returns false when embedded charts are not compiled into the binary.
func hasBundled(name, version string) bool {
	return false
}

// getBundled returns nil, false when embedded charts are not compiled into the binary.
func getBundled(name, version string) (io.ReadCloser, bool) {
	return nil, false
}
