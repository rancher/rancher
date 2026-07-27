package tls

import (
	"context"
	"reflect"
	"testing"

	"github.com/rancher/rancher/pkg/namespace"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestParseAllowedServices(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		value    string
		expected []serviceRef
	}{
		{
			name:     "empty value",
			value:    "",
			expected: nil,
		},
		{
			name:     "single bare name defaults to cattle-system",
			value:    "my-vip-service",
			expected: []serviceRef{{namespace: namespace.System, name: "my-vip-service"}},
		},
		{
			name:     "namespace/name pair overrides default",
			value:    "other-ns/other-service",
			expected: []serviceRef{{namespace: "other-ns", name: "other-service"}},
		},
		{
			name:  "multiple entries, mixed forms, whitespace tolerated, blanks dropped",
			value: " my-vip-service , other-ns/other-service ,,",
			expected: []serviceRef{
				{namespace: namespace.System, name: "my-vip-service"},
				{namespace: "other-ns", name: "other-service"},
			},
		},
		{
			name:     "malformed namespace/name entry (empty name) is ignored",
			value:    "other-ns/",
			expected: nil,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := parseAllowedServices(tt.value)
			if !reflect.DeepEqual(got, tt.expected) {
				t.Errorf("parseAllowedServices(%q) = %#v, want %#v", tt.value, got, tt.expected)
			}
		})
	}
}

func makeService(ns, name, clusterIP string, externalIPs []string, lbIPs ...string) *corev1.Service {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: corev1.ServiceSpec{
			ClusterIP:   clusterIP,
			ExternalIPs: externalIPs,
		},
	}
	for _, ip := range lbIPs {
		svc.Status.LoadBalancer.Ingress = append(svc.Status.LoadBalancer.Ingress, corev1.LoadBalancerIngress{IP: ip})
	}
	return svc
}

func TestServiceIPTracker(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	services := fake.NewMockControllerInterface[*corev1.Service, *corev1.ServiceList](ctrl)
	services.EXPECT().
		OnChange(gomock.Any(), gomock.Any(), gomock.Any()).
		AnyTimes()

	svc := makeService(namespace.System, "harvester-vip", "10.43.1.1", []string{"192.168.10.131"}, "192.168.10.132")
	services.EXPECT().
		Get(namespace.System, "harvester-vip", gomock.Any()).
		Return(svc, nil).
		AnyTimes()

	otherNsSvc := makeService("other-ns", "other-vip", "10.43.2.2", nil, "172.16.0.5")
	services.EXPECT().
		Get("other-ns", "other-vip", gomock.Any()).
		Return(otherNsSvc, nil).
		AnyTimes()

	refs := []serviceRef{
		{namespace: namespace.System, name: "harvester-vip"},
		{namespace: "other-ns", name: "other-vip"},
	}
	filter := newServiceIPTracker(context.Background(), refs, services, "test-service-allowlist")

	got := filter("10.43.1.1", "192.168.10.131", "192.168.10.132", "10.43.2.2", "172.16.0.5", "10.0.0.9")
	expected := []string{"10.43.1.1", "192.168.10.131", "192.168.10.132", "10.43.2.2", "172.16.0.5"}
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("filter(...) = %v, want %v", got, expected)
	}
}

func TestServiceIPTracker_OnChange_ScopesByNamespaceAndName(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	services := fake.NewMockControllerInterface[*corev1.Service, *corev1.ServiceList](ctrl)

	svc := makeService(namespace.System, "harvester-vip", "10.43.1.1", nil)
	services.EXPECT().
		Get(namespace.System, "harvester-vip", gomock.Any()).
		Return(svc, nil).
		Times(1)

	refs := []serviceRef{{namespace: namespace.System, name: "harvester-vip"}}
	tracker := &serviceIPTracker{refs: refs, services: services}
	empty := map[string]struct{}{}
	tracker.ips.Store(&empty)

	// A Service with the same name but a *different* namespace must not be
	// treated as watched -- it should not trigger a rebuild.
	sameNameOtherNs := makeService("other-ns", "harvester-vip", "10.99.9.9", nil)
	if _, err := tracker.onChange("other-ns/harvester-vip", sameNameOtherNs); err != nil {
		t.Fatalf("onChange returned error: %v", err)
	}
	if got := tracker.allowCN("10.99.9.9"); len(got) != 0 {
		t.Errorf("expected same-name-different-namespace Service to be ignored, got %v", got)
	}

	// The actual watched Service (same namespace and name) must trigger a
	// rebuild and have its ClusterIP allowed.
	if _, err := tracker.onChange(namespace.System+"/harvester-vip", svc); err != nil {
		t.Fatalf("onChange returned error: %v", err)
	}
	if got := tracker.allowCN("10.43.1.1"); !reflect.DeepEqual(got, []string{"10.43.1.1"}) {
		t.Errorf("expected watched Service's ClusterIP to be allowed, got %v", got)
	}
}

func TestServiceIPTracker_NoRefsIsNoop(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	services := fake.NewMockControllerInterface[*corev1.Service, *corev1.ServiceList](ctrl)
	// No OnChange/Get calls expected at all when there are no refs.

	filter := newServiceIPTracker(context.Background(), nil, services, "test-service-allowlist-empty")
	got := filter("192.168.10.131")
	if len(got) != 0 {
		t.Errorf("expected no CNs allowed with empty refs, got %v", got)
	}
}

func TestServiceIPTracker_MissingServiceIsIgnored(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	services := fake.NewMockControllerInterface[*corev1.Service, *corev1.ServiceList](ctrl)
	services.EXPECT().
		OnChange(gomock.Any(), gomock.Any(), gomock.Any()).
		AnyTimes()
	services.EXPECT().
		Get(namespace.System, "does-not-exist", gomock.Any()).
		Return(nil, apierrors.NewNotFound(schema.GroupResource{Resource: "services"}, "does-not-exist")).
		AnyTimes()

	refs := []serviceRef{{namespace: namespace.System, name: "does-not-exist"}}
	filter := newServiceIPTracker(context.Background(), refs, services, "test-service-allowlist-missing")

	got := filter("192.168.10.131")
	if len(got) != 0 {
		t.Errorf("expected no CNs allowed when Service lookup fails, got %v", got)
	}
}

// makePod builds a Pod with the given namespace, name, IP, and (optional)
// deletion timestamp for use in podIPTracker tests.
