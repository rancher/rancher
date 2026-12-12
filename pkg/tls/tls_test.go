package tls

import (
	"reflect"
	"testing"

	"github.com/rancher/dynamiclistener/factory"
	"github.com/rancher/rancher/pkg/features"
	"github.com/rancher/rancher/pkg/namespace"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/wrangler/v3/pkg/generic/fake"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// makeInternalSecret builds a tls-rancher-internal secret with the given IPs
// already recorded in dynamiclistener's CN annotations.
func makeInternalSecret(ips ...string) *corev1.Secret {
	annotations := map[string]string{}
	for _, ip := range ips {
		annotations["listener.cattle.io/cn-"+ip] = ip
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "tls-rancher-internal",
			Namespace:   namespace.System,
			Annotations: annotations,
		},
		Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{
			corev1.TLSCertKey:       []byte("fake-cert"),
			corev1.TLSPrivateKeyKey: []byte("fake-key"),
		},
	}
}

// makeStaticSecret builds a tls-rancher-internal secret marked as static
// (user-provided — must never be deleted).
func makeStaticSecret() *corev1.Secret {
	s := makeInternalSecret()
	s.Annotations[factory.Static] = "true"
	return s
}

func TestEnsureInternalCertSANs(t *testing.T) {
	t.Parallel()

	const clusterIP = "10.43.187.204"

	tests := []struct {
		name         string
		secret       *corev1.Secret // nil means secret does not exist
		clusterIP    string
		expectDelete bool
		expectError  bool
	}{
		{
			name:         "no existing secret — no action needed",
			secret:       nil,
			clusterIP:    clusterIP,
			expectDelete: false,
		},
		{
			name:         "secret already contains clusterIP — no-op",
			secret:       makeInternalSecret(clusterIP),
			clusterIP:    clusterIP,
			expectDelete: false,
		},
		{
			name:         "secret has wrong IP — must delete",
			secret:       makeInternalSecret("10.43.32.193"),
			clusterIP:    clusterIP,
			expectDelete: true,
		},
		{
			name: "secret has no annotations at all — must delete",
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "tls-rancher-internal",
					Namespace: namespace.System,
				},
				Type: corev1.SecretTypeTLS,
				Data: map[string][]byte{
					corev1.TLSCertKey:       []byte("fake-cert"),
					corev1.TLSPrivateKeyKey: []byte("fake-key"),
				},
			},
			clusterIP:    clusterIP,
			expectDelete: true,
		},
		{
			name:         "static secret (user-provided) — must NOT delete even if IP missing",
			secret:       makeStaticSecret(),
			clusterIP:    clusterIP,
			expectDelete: false,
		},
		{
			name:         "secret has multiple IPs including clusterIP — no-op",
			secret:       makeInternalSecret("10.43.32.193", clusterIP, "172.18.0.2"),
			clusterIP:    clusterIP,
			expectDelete: false,
		},
		{
			name:         "empty clusterIP — no action",
			secret:       makeInternalSecret("10.43.32.193"),
			clusterIP:    "",
			expectDelete: false,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			secretController := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)

			// Set up Get expectation (only called when clusterIP is non-empty)
			if tt.clusterIP != "" {
				secretController.EXPECT().
					Get(namespace.System, "tls-rancher-internal", gomock.Any()).
					DoAndReturn(func(ns, name string, opts metav1.GetOptions) (*corev1.Secret, error) {
						if tt.secret == nil {
							return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, name)
						}
						return tt.secret, nil
					}).Times(1)
			}

			// Set up Delete expectation
			if tt.expectDelete {
				secretController.EXPECT().
					Delete(namespace.System, "tls-rancher-internal", gomock.Any()).
					Return(nil).
					Times(1)
			}

			err := ensureInternalCertSANs(secretController, tt.clusterIP)
			if tt.expectError && err == nil {
				t.Fatal("expected error but got nil")
			}
			if !tt.expectError && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

// TestGetClusterIPInternalService verifies that the internal listener
// derives its ClusterIP SAN from the Service that Rancher actually uses as
// its internal server URL: rancher-internal normally, but
// cattle-cluster-agent when running in MCM agent mode (embedded Rancher on a
// downstream/imported cluster such as Harvester).
func TestGetClusterIPInternalService(t *testing.T) {
	const (
		rancherInternalIP = "10.43.187.204"
		clusterAgentIP    = "10.53.68.244"
	)

	tests := []struct {
		name     string
		mcmAgent bool
		expectIP string
	}{
		{
			name:     "normal server uses rancher-internal ClusterIP",
			mcmAgent: false,
			expectIP: rancherInternalIP,
		},
		{
			name:     "MCM agent uses cattle-cluster-agent ClusterIP",
			mcmAgent: true,
			expectIP: clusterAgentIP,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			previous := features.MCMAgent.Enabled()
			features.MCMAgent.Set(tt.mcmAgent)
			t.Cleanup(func() { features.MCMAgent.Set(previous) })

			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			services := fake.NewMockControllerInterface[*corev1.Service, *corev1.ServiceList](ctrl)
			services.EXPECT().
				Get(namespace.System, gomock.Any(), gomock.Any()).
				DoAndReturn(func(ns, name string, _ metav1.GetOptions) (*corev1.Service, error) {
					ips := map[string]string{
						"rancher-internal":     rancherInternalIP,
						"cattle-cluster-agent": clusterAgentIP,
					}
					ip, ok := ips[name]
					if !ok {
						return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "services"}, name)
					}
					return &corev1.Service{
						ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
						Spec:       corev1.ServiceSpec{ClusterIP: ip},
					}, nil
				}).
				AnyTimes()

			got, err := getClusterIP(services)
			if err != nil {
				t.Fatalf("getClusterIP() error = %v", err)
			}
			if got != tt.expectIP {
				t.Fatalf("getClusterIP() = %q, want %q: internal cert SAN must match the service used for internal-server-url", got, tt.expectIP)
			}
		})
	}
}

// TestServerURLFilterCN covers the hostname-only half of the filter (the
// MCMAgent short-circuit and pod-IP union live in TestNewServingCertFilterCN).
func TestServerURLFilterCN(t *testing.T) {
	tests := []struct {
		name      string
		serverURL string
		input     []string
		expected  []string
	}{
		{
			name:      "empty serverURL — pass-through (pre-bootstrap)",
			serverURL: "",
			input:     []string{"anything.com", "10.0.0.5"},
			expected:  []string{"anything.com", "10.0.0.5"},
		},
		{
			name:      "serverURL set — only server hostname allowed",
			serverURL: "https://rancher.example.com",
			input:     []string{"other.example.com"},
			expected:  []string{"rancher.example.com"},
		},
		{
			name:      "serverURL with port — hostname without port returned",
			serverURL: "https://rancher.example.com:8443",
			input:     []string{"other.example.com"},
			expected:  []string{"rancher.example.com"},
		},
		{
			name:      "unparseable serverURL — pass-through",
			serverURL: "://bad-url",
			input:     []string{"other.example.com"},
			expected:  []string{"other.example.com"},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			// serverURLFilterCN reads global state; do not run subtests in parallel.
			_ = settings.ServerURL.Set(tt.serverURL)
			t.Cleanup(func() { _ = settings.ServerURL.Set("") })

			got := serverURLFilterCN(tt.input...)
			if !reflect.DeepEqual(got, tt.expected) {
				t.Errorf("serverURLFilterCN(%v) = %v, want %v", tt.input, got, tt.expected)
			}
		})
	}
}

// TestNewServingCertFilterCN covers the MCMAgent short-circuit and the
// server-url/pod-IP union for the normal management-server case.
func TestNewServingCertFilterCN(t *testing.T) {
	// Stub pod-IP filter: only "10.42.0.1" is a "live" pod IP.
	podIPFilter := func(cns ...string) []string {
		var out []string
		for _, cn := range cns {
			if cn == "10.42.0.1" {
				out = append(out, cn)
			}
		}
		return out
	}

	tests := []struct {
		name      string
		mcmAgent  bool
		serverURL string
		input     []string
		expected  []string
	}{
		{
			name:     "MCMAgent enabled — reject all dynamic CNs regardless of pod IPs",
			mcmAgent: true,
			input:    []string{"other.example.com", "10.42.0.1"},
			expected: nil,
		},
		{
			name:     "MCMAgent enabled, empty serverURL — still returns nil",
			mcmAgent: true,
			input:    []string{"10.42.0.1"},
			expected: nil,
		},
		{
			name:      "server mode: hostname CN kept via serverURLFilterCN",
			mcmAgent:  false,
			serverURL: "https://rancher.example.com",
			input:     []string{"other.example.com"},
			expected:  []string{"rancher.example.com"},
		},
		{
			name:      "server mode: live pod IP kept via podIPFilter even though it's not the hostname",
			mcmAgent:  false,
			serverURL: "https://rancher.example.com",
			input:     []string{"10.42.0.1"},
			expected:  []string{"rancher.example.com", "10.42.0.1"},
		},
		{
			name:      "server mode: stale/unknown pod IP rejected, hostname still present",
			mcmAgent:  false,
			serverURL: "https://rancher.example.com",
			input:     []string{"10.42.0.99"},
			expected:  []string{"rancher.example.com"},
		},
		{
			name:      "server mode: hostname and live pod IP both kept in the same call",
			mcmAgent:  false,
			serverURL: "https://rancher.example.com",
			input:     []string{"other.example.com", "10.42.0.1"},
			expected:  []string{"rancher.example.com", "10.42.0.1"},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			// filterCN reads global state; do not run subtests in parallel.
			features.MCMAgent.Set(tt.mcmAgent)
			t.Cleanup(func() { features.MCMAgent.Set(false) })

			_ = settings.ServerURL.Set(tt.serverURL)
			t.Cleanup(func() { _ = settings.ServerURL.Set("") })

			got := newServingCertFilterCN(podIPFilter)(tt.input...)
			if !reflect.DeepEqual(got, tt.expected) {
				t.Errorf("newServingCertFilterCN(...)(%v) = %v, want %v", tt.input, got, tt.expected)
			}
		})
	}
}

// TestUnionFilterCN covers unionFilterCN directly: primary's accepted CNs
// are always kept, and only what primary rejects gets a second chance
// against allowlist.
func TestUnionFilterCN(t *testing.T) {
	primary := func(cns ...string) []string {
		var out []string
		for _, cn := range cns {
			if cn == "primary-ok" {
				out = append(out, cn)
			}
		}
		return out
	}
	allowlist := func(cns ...string) []string {
		var out []string
		for _, cn := range cns {
			if cn == "allowlist-ok" {
				out = append(out, cn)
			}
		}
		return out
	}

	union := unionFilterCN(primary, allowlist)

	got := union("primary-ok", "allowlist-ok", "neither")
	expected := []string{"primary-ok", "allowlist-ok"}
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("unionFilterCN(...)(...) = %v, want %v", got, expected)
	}

	// When primary accepts everything, allowlist must never be consulted.
	calledAllowlist := false
	noisyAllowlist := func(cns ...string) []string {
		calledAllowlist = true
		return cns
	}
	acceptAll := func(cns ...string) []string { return cns }
	got = unionFilterCN(acceptAll, noisyAllowlist)("a", "b")
	if calledAllowlist {
		t.Errorf("allowlist must not be called when primary already accepted every CN")
	}
	if !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("unionFilterCN(acceptAll, ...)(...) = %v, want [a b]", got)
	}
}

// TestEnsureInternalCertSANs_DeleteNotFound verifies that a NotFound error
// on delete (another HA pod already deleted it) is silently ignored.
func TestEnsureInternalCertSANs_DeleteNotFound(t *testing.T) {
	t.Parallel()

	const clusterIP = "10.43.187.204"
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	secretController := fake.NewMockControllerInterface[*corev1.Secret, *corev1.SecretList](ctrl)
	secretController.EXPECT().
		Get(namespace.System, "tls-rancher-internal", gomock.Any()).
		Return(makeInternalSecret("10.43.32.193"), nil).
		Times(1)
	secretController.EXPECT().
		Delete(namespace.System, "tls-rancher-internal", gomock.Any()).
		Return(apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, "tls-rancher-internal")).
		Times(1)

	err := ensureInternalCertSANs(secretController, clusterIP)
	if err != nil {
		t.Fatalf("expected nil error on NotFound delete, got: %v", err)
	}
}
