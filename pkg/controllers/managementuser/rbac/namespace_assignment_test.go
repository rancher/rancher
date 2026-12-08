package rbac

import (
	"testing"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	wfakes "github.com/rancher/wrangler/v3/pkg/generic/fake"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

const (
	sccNamespace = "cattle-scc-system"
	// project IDs as seen in issue #55967: the tenant's own System project vs. the
	// System project the infra Rancher keeps for the same (downstream) cluster.
	tenantSystemProjectID = "local:p-tenant"
	infraSystemProjectID  = "c-nm728:p-nfzsb"
)

type fakeProjectLister struct {
	projects []*v3.Project
}

func (f fakeProjectLister) List(_ string, _ labels.Selector) ([]*v3.Project, error) {
	return f.projects, nil
}

func (f fakeProjectLister) Get(_, _ string) (*v3.Project, error) { return nil, nil }

func systemProject(name string) *v3.Project {
	return &v3.Project{ObjectMeta: metav1.ObjectMeta{Name: name}}
}

func nsWithProject(name, projectID string) *corev1.Namespace {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if projectID != "" {
		ns.Annotations = map[string]string{projectIDAnnotation: projectID}
	}
	return ns
}

// Both the infra Rancher and the tenant Rancher run these handlers for the same namespace. These tests pin down that
// an already annotated system namespace is never re-assigned, i.e. the first writer wins.
func TestAssignToInitialProject(t *testing.T) {
	tests := []struct {
		name     string
		ns       *corev1.Namespace
		projects []*v3.Project
		wantProj string
		wantErr  bool
	}{
		{
			name:     "unannotated system namespace is assigned to the cluster's system project",
			ns:       nsWithProject(sccNamespace, ""),
			projects: []*v3.Project{systemProject("p-tenant")},
			wantProj: tenantSystemProjectID,
		},
		{
			name:     "namespace annotated by another Rancher's project is left alone",
			ns:       nsWithProject(sccNamespace, infraSystemProjectID),
			projects: []*v3.Project{systemProject("p-tenant")},
			wantProj: infraSystemProjectID,
		},
		{
			name:     "no system project yet leaves the namespace unassigned",
			ns:       nsWithProject(sccNamespace, ""),
			wantProj: "",
		},
		{
			name:     "non system namespace is not assigned",
			ns:       nsWithProject("my-ns", ""),
			projects: []*v3.Project{systemProject("p-tenant")},
			wantProj: "",
		},
		{
			name:     "multiple system projects is an error",
			ns:       nsWithProject(sccNamespace, ""),
			projects: []*v3.Project{systemProject("p-a"), systemProject("p-b")},
			wantErr:  true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			n := &nsLifecycle{m: &manager{
				clusterName:   "local",
				projectLister: fakeProjectLister{projects: test.projects},
			}}
			err := n.assignToInitialProject(test.ns)
			if test.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.wantProj, test.ns.Annotations[projectIDAnnotation])
		})
	}
}

func TestAssignNamespacesToProject(t *testing.T) {
	tests := []struct {
		name      string
		ns        *corev1.Namespace
		wantWrite bool
	}{
		{name: "unannotated system namespace is assigned", ns: nsWithProject(sccNamespace, ""), wantWrite: true},
		{name: "annotated system namespace is not overwritten", ns: nsWithProject(sccNamespace, infraSystemProjectID)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			nsCache := wfakes.NewMockNonNamespacedCacheInterface[*corev1.Namespace](ctrl)
			nsCache.EXPECT().Get(gomock.Any()).DoAndReturn(func(name string) (*corev1.Namespace, error) {
				if name == sccNamespace {
					return test.ns, nil
				}
				return nil, apierrors.NewNotFound(corev1.Resource("namespaces"), name)
			}).AnyTimes()

			var updated *corev1.Namespace
			nsClient := wfakes.NewMockNonNamespacedControllerInterface[*corev1.Namespace, *corev1.NamespaceList](ctrl)
			if test.wantWrite {
				nsClient.EXPECT().Update(gomock.Any()).DoAndReturn(func(ns *corev1.Namespace) (*corev1.Namespace, error) {
					updated = ns
					return ns, nil
				})
			}

			p := &pLifecycle{m: &manager{clusterName: "local", nsLister: nsCache, namespaces: nsClient}}
			require.NoError(t, p.assignNamespacesToProject(systemProject("p-tenant"), "System"))
			if test.wantWrite {
				require.NotNil(t, updated)
				assert.Equal(t, tenantSystemProjectID, updated.Annotations[projectIDAnnotation])
			}
		})
	}
}
