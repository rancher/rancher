package clustermanager

import (
	"sync/atomic"

	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/steve/pkg/accesscontrol"
	wranglercorev1 "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
)

// Holder holds the cluster manager once it exists. It is safe for concurrent use.
type Holder struct {
	manager atomic.Pointer[Manager]
}

// Set stores m.
func (h *Holder) Set(m *Manager) {
	h.manager.Store(m)
}

// Get returns the cluster manager, or nil when it hasn't been set yet.
func (h *Holder) Get() *Manager {
	return h.manager.Load()
}

// Downstream holds the caches of a cluster whose controllers run on this replica.
type Downstream struct {
	// Namespaces is the cluster's Namespace cache.
	Namespaces wranglercorev1.NamespaceCache
	// AccessSetLookup computes access sets from the cluster's RBAC caches.
	AccessSetLookup accesscontrol.AccessSetLookup
}

// Downstream returns the caches of cluster, or nil and the state of its controllers on this replica
// when the caches aren't available. Downstream never creates or starts a record.
func (m *Manager) Downstream(cluster *apimgmtv3.Cluster) (*Downstream, ControllersState) {
	if obj, ok := m.controllers.Load(cluster.UID); ok {
		if downstream := m.runningDownstream(obj.(*record)); downstream != nil {
			return downstream, ControllersState{}
		}
	}
	return nil, m.ControllersState(cluster)
}

// runningDownstream returns the caches of r while its controllers are running, its caches are set
// and r is still the active record for its cluster, and nil otherwise. A stopped record keeps its
// phase and caches, so r may no longer be active by the time its caches are read.
func (m *Manager) runningDownstream(r *record) *Downstream {
	r.Lock()
	defer r.Unlock()
	if r.phase != ControllersRunning || r.accessSetLookup == nil || r.namespaces == nil || !m.isActive(r) {
		return nil
	}
	return &Downstream{Namespaces: r.namespaces, AccessSetLookup: r.accessSetLookup}
}
