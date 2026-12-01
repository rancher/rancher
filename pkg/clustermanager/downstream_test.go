package clustermanager

import (
	"sync"
	"testing"
	"time"

	"github.com/rancher/steve/pkg/accesscontrol"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
)

// fakeAccessSetLookup is an access set lookup that only tells instances apart.
type fakeAccessSetLookup struct {
	accesscontrol.AccessSetLookup
}

func TestManagerDownstream(t *testing.T) {
	ctrl := gomock.NewController(t)
	namespaces := fake.NewMockNonNamespacedCacheInterface[*corev1.Namespace](ctrl)
	asl := &fakeAccessSetLookup{}
	retryAt := time.Now().Add(time.Minute)

	tests := []struct {
		name      string
		setup     func(m *Manager)
		wantState ControllersState
		wantCache bool
	}{
		{
			name:      "NoRecordIsStopped",
			setup:     func(m *Manager) {},
			wantState: ControllersState{Phase: ControllersStopped},
		},
		{
			name: "RecordWithoutControllersIsStopped",
			setup: func(m *Manager) {
				r := newTestRecord("c-m-test", "uid-1")
				r.setDownstream(asl, namespaces)
				m.controllers.Store(r.clusterRec.UID, r)
			},
			wantState: ControllersState{Phase: ControllersStopped},
		},
		{
			name: "StartingRecordIsStarting",
			setup: func(m *Manager) {
				r := newStartedTestRecord("c-m-test", "uid-1", true)
				r.setDownstream(asl, namespaces)
				m.controllers.Store(r.clusterRec.UID, r)
			},
			wantState: ControllersState{Phase: ControllersStarting, Owner: true},
		},
		{
			name: "RunningRecordReturnsItsCaches",
			setup: func(m *Manager) {
				r := newStartedTestRecord("c-m-test", "uid-1", false)
				r.phase = ControllersRunning
				r.setDownstream(asl, namespaces)
				m.controllers.Store(r.clusterRec.UID, r)
			},
			wantCache: true,
		},
		{
			name: "RunningRecordWithoutCachesReturnsNoCaches",
			setup: func(m *Manager) {
				r := newStartedTestRecord("c-m-test", "uid-1", false)
				r.phase = ControllersRunning
				m.controllers.Store(r.clusterRec.UID, r)
			},
			wantState: ControllersState{Phase: ControllersRunning},
		},
		{
			name: "RecordOfAnotherClusterUIDIsStopped",
			setup: func(m *Manager) {
				r := newStartedTestRecord("c-m-test", "uid-2", false)
				r.phase = ControllersRunning
				r.setDownstream(asl, namespaces)
				m.controllers.Store(r.clusterRec.UID, r)
			},
			wantState: ControllersState{Phase: ControllersStopped},
		},
		{
			name: "FailedStartIsFailed",
			setup: func(m *Manager) {
				m.failures.Store(newTestCluster("c-m-test", "uid-1").UID, &startFailure{retryAt: retryAt})
			},
			wantState: ControllersState{Phase: ControllersFailed, RetryAt: retryAt},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := &Manager{}
			test.setup(m)
			cluster := newTestCluster("c-m-test", "uid-1")
			before := recordCount(m)

			downstream, state := m.Downstream(cluster)

			assert.Equal(t, test.wantState, state)
			if test.wantCache {
				if assert.NotNil(t, downstream) {
					assert.Same(t, namespaces, downstream.Namespaces)
					assert.Same(t, asl, downstream.AccessSetLookup)
				}
			} else {
				assert.Nil(t, downstream)
			}
			assert.Equal(t, before, recordCount(m), "Downstream must not create or remove a record")
		})
	}
}

func TestRunningDownstreamOfARecordNoLongerActive(t *testing.T) {
	ctrl := gomock.NewController(t)
	namespaces := fake.NewMockNonNamespacedCacheInterface[*corev1.Namespace](ctrl)
	asl := &fakeAccessSetLookup{}

	tests := []struct {
		name      string
		setup     func(m *Manager)
		wantState ControllersState
	}{
		{
			name:      "StoppedRecord",
			setup:     func(m *Manager) {},
			wantState: ControllersState{Phase: ControllersStopped},
		},
		{
			name: "ReplacedRecord",
			setup: func(m *Manager) {
				replacement := newStartedTestRecord("c-m-test", "uid-1", true)
				m.controllers.Store(replacement.clusterRec.UID, replacement)
			},
			wantState: ControllersState{Phase: ControllersStarting, Owner: true},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := &Manager{}
			// old is a record whose controllers were running when Downstream found it, and that was
			// removed from the manager before its caches were read.
			old := newStartedTestRecord("c-m-test", "uid-1", false)
			old.phase = ControllersRunning
			old.setDownstream(asl, namespaces)
			test.setup(m)

			downstream := m.runningDownstream(old)
			assert.Nil(t, downstream, "the caches of a record that is no longer active must not be returned")

			downstream, state := m.Downstream(newTestCluster("c-m-test", "uid-1"))
			assert.Nil(t, downstream)
			assert.Equal(t, test.wantState, state)
		})
	}
}

func TestHolderSetAndGetConcurrently(t *testing.T) {
	holder := &Holder{}
	assert.Nil(t, holder.Get())

	manager := &Manager{}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			holder.Set(manager)
		}()
		go func() {
			defer wg.Done()
			if got := holder.Get(); got != nil {
				assert.Same(t, manager, got)
			}
		}()
	}
	wg.Wait()

	assert.Same(t, manager, holder.Get())
}

func recordCount(m *Manager) int {
	count := 0
	m.controllers.Range(func(_, _ any) bool {
		count++
		return true
	})
	return count
}
