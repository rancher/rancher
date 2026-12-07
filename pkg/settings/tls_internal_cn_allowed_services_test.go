package settings

import "testing"

// TestTLSInternalCNAllowedServicesSettingRegistered ensures the
// tls-internal-cn-allowed-services setting is registered with Rancher's
// settings provider. Without the registration the setting is not exposed
// through the API and is deleted/ignored on startup, so an admin cannot
// allowlist a LoadBalancer/VIP Service IP for the tls-rancher-internal
// certificate.
func TestTLSInternalCNAllowedServicesSettingRegistered(t *testing.T) {
	const name = "tls-internal-cn-allowed-services"

	setting, ok := settings[name]
	if !ok {
		t.Fatalf("setting %q is not registered", name)
	}
	if setting.Name != name {
		t.Errorf("setting name = %q, want %q", setting.Name, name)
	}
	if setting.Default != "" {
		t.Errorf("setting default = %q, want empty", setting.Default)
	}
}
