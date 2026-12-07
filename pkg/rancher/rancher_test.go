package rancher

import (
	"errors"
	"testing"

	managementv3api "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/buildconfig"
	managementv3 "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/rancher/pkg/wrangler"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestEffectiveWebhookVersion(t *testing.T) {
	// Resolve the env key once
	envKey := settings.GetEnvKey(settings.RancherWebhookVersion.Name)

	tests := []struct {
		name     string
		envValue string
		expected string
	}{
		{
			name:     "runtime env override",
			envValue: "110.0.0+up0.12.0",
			expected: "110.0.0+up0.12.0",
		},
		{
			name:     "buildconfig fallback when env not set",
			envValue: "",
			expected: buildconfig.WebhookVersion,
		},
		{
			name:     "custom version format",
			envValue: "115.0.0+up1.0.0",
			expected: "115.0.0+up1.0.0",
		},
		{
			name:     "empty string env var is treated as not set",
			envValue: "",
			expected: buildconfig.WebhookVersion,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Guard against env var poisoning: unconditionally set the env var
			// t.Setenv automatically restores the original value after the test
			t.Setenv(envKey, tt.envValue)

			// Call the actual implementation
			got := effectiveWebhookVersion()

			// Verify the result
			if got != tt.expected {
				t.Errorf("effectiveWebhookVersion() = %q, expected %q", got, tt.expected)
			}
		})
	}
}

func TestGetEnvKeyFormat(t *testing.T) {
	// Verify that GetEnvKey generates the expected env var name
	envKey := settings.GetEnvKey(settings.RancherWebhookVersion.Name)
	expected := "CATTLE_RANCHER_WEBHOOK_VERSION"

	if envKey != expected {
		t.Errorf("GetEnvKey(%q) = %q, expected %q",
			settings.RancherWebhookVersion.Name, envKey, expected)
	}
}

type fakeSettingController struct {
	managementv3.SettingController
	get func(name string, opts metav1.GetOptions) (*managementv3api.Setting, error)
}

func (f *fakeSettingController) Get(name string, opts metav1.GetOptions) (*managementv3api.Setting, error) {
	return f.get(name, opts)
}

type fakeManagementInterface struct {
	managementv3.Interface
	setting managementv3.SettingController
}

func (f *fakeManagementInterface) Setting() managementv3.SettingController {
	return f.setting
}

func TestGetSQLCacheGCValuesBoundsEventHistory(t *testing.T) {
	tests := []struct {
		name        string
		interval    string
		keepCount   string
		intervalErr bool
		keepErr     bool
		wantKeep    int
	}{
		{
			name:     "defaults keep event history bounded",
			wantKeep: 100,
		},
		{
			name:      "honors a lower configured keep count",
			keepCount: "250",
			wantKeep:  250,
		},
		{
			name:      "ignores an empty keep count",
			keepCount: "",
			wantKeep:  100,
		},
		{
			name:      "falls back to the default for a zero keep count",
			keepCount: "0",
			wantKeep:  100,
		},
		{
			name:      "falls back to the default for a negative keep count",
			keepCount: "-5",
			wantKeep:  100,
		},
		{
			name:      "falls back to the default for an invalid keep count",
			keepCount: "not-a-number",
			wantKeep:  100,
		},
		{
			name:      "caps an excessive keep count",
			keepCount: "50000",
			wantKeep:  defaultSQLCacheMaxEventsCount,
		},
		{
			name:     "falls back to the default when the setting cannot be read",
			keepErr:  true,
			wantKeep: 100,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setting := &fakeSettingController{
				get: func(name string, opts metav1.GetOptions) (*managementv3api.Setting, error) {
					switch name {
					case settings.SQLCacheGCInterval.Name:
						if tt.intervalErr {
							return nil, errors.New("interval unavailable")
						}
						return &managementv3api.Setting{Value: tt.interval}, nil
					case settings.SQLCacheGCKeepCount.Name:
						if tt.keepErr {
							return nil, errors.New("keep count unavailable")
						}
						return &managementv3api.Setting{Value: tt.keepCount}, nil
					default:
						t.Fatalf("unexpected setting %q", name)
						return nil, nil
					}
				},
			}

			ctx := &wrangler.Context{Mgmt: &fakeManagementInterface{setting: setting}}
			_, gotKeep := getSQLCacheGCValues(ctx)
			if gotKeep != tt.wantKeep {
				t.Fatalf("getSQLCacheGCValues() keep count = %d, want %d", gotKeep, tt.wantKeep)
			}
		})
	}
}
