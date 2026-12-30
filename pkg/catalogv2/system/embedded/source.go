// Package embedded serves the system charts that are compiled into the Rancher binary.
//
// There are two kinds. Charts downloaded from rancher-charts at build time are embedded with the
// embedded_systemcharts build tag. Charts that live in this repository (the rancher-webhook) are embedded as plain
// go:embed files by their own package and registered at startup with RegisterLocal; they need no tag and no build step.
package embedded

import (
	"bytes"
	"io"
	"sync"
)

// SourceName is the name used in place of a ClusterRepo name for charts that are not served by any repository: they
// are built from this repository, embedded in the binary, and installed straight from the embedded set. Releases
// installed this way carry no cluster-repo-name label.
const SourceName = "rancher-embedded"

// IsSource reports whether name is the embedded chart source.
func IsSource(name string) bool {
	return name == SourceName
}

type localKey struct {
	name    string
	version string
}

var (
	localMu     sync.RWMutex
	localCharts = map[localKey][]byte{}
	localLatest = map[string]string{}
)

// RegisterLocal registers a packaged chart (a .tgz) that was built from this repository at startup.
func RegisterLocal(name, version string, tgz []byte) {
	localMu.Lock()
	defer localMu.Unlock()
	localCharts[localKey{name, version}] = tgz
	localLatest[name] = version
}

// LocalVersion returns the version of the chart with the given name that was built from this repository, or false
// if there is none.
func LocalVersion(name string) (string, bool) {
	localMu.RLock()
	defer localMu.RUnlock()
	v, ok := localLatest[name]
	return v, ok
}

// Has reports whether there is an embedded chart matching the given name and version.
func Has(name, version string) bool {
	localMu.RLock()
	_, ok := localCharts[localKey{name, version}]
	localMu.RUnlock()
	return ok || hasBundled(name, version)
}

// Get returns a reader for the embedded chart matching the given name and version, or false if not found.
func Get(name, version string) (io.ReadCloser, bool) {
	localMu.RLock()
	tgz, ok := localCharts[localKey{name, version}]
	localMu.RUnlock()
	if ok {
		return io.NopCloser(bytes.NewReader(tgz)), true
	}
	return getBundled(name, version)
}
