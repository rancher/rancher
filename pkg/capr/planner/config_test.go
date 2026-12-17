package planner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	provisioningv1 "github.com/rancher/rancher/pkg/apis/provisioning.cattle.io/v1"
	rkev1 "github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1"
	"github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1/plan"
	"github.com/rancher/rancher/pkg/capr"
	"github.com/rancher/rancher/pkg/data/management"
	"github.com/rancher/wrangler/v3/pkg/data/convert"
	wranglerYAML "github.com/rancher/wrangler/v3/pkg/yaml"
	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	capi "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func TestClusterObjectNameAuthorized(t *testing.T) {
	tests := []struct {
		name        string
		annotations map[string]string
		clusterName string
		want        bool
	}{
		{"listed cluster", map[string]string{capr.AuthorizedObjectAnnotation: "alpha,beta"}, "beta", true},
		{"whitespace around names", map[string]string{capr.AuthorizedObjectAnnotation: "alpha, beta "}, "beta", true},
		{"unlisted cluster", map[string]string{capr.AuthorizedObjectAnnotation: "alpha,beta"}, "gamma", false},
		{"exact name only", map[string]string{capr.AuthorizedObjectAnnotation: "alpha,beta"}, "bet", false},
		{"missing annotation", nil, "alpha", false},
		{"empty cluster name", map[string]string{capr.AuthorizedObjectAnnotation: "alpha"}, "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Annotations: tt.annotations}}
			assert.Equal(t, tt.want, clusterObjectNameAuthorized(secret, capr.AuthorizedObjectAnnotation, tt.clusterName))
		})
	}
	t.Run("nil object", func(t *testing.T) {
		var secret *corev1.Secret
		assert.False(t, clusterObjectNameAuthorized(secret, capr.AuthorizedObjectAnnotation, "beta"))
	})
}

func TestClusterObjectLabelSelectorAuthorized(t *testing.T) {
	tests := []struct {
		name        string
		annotations map[string]string
		labels      map[string]string
		want        bool
	}{
		{"missing annotation", nil, map[string]string{"env": "dev"}, false},
		{"empty selector matches all", map[string]string{capr.AuthorizedObjectSelectorAnnotation: ""}, nil, true},
		{"matching label", map[string]string{capr.AuthorizedObjectSelectorAnnotation: "env=dev"}, map[string]string{"env": "dev"}, true},
		{"different label", map[string]string{capr.AuthorizedObjectSelectorAnnotation: "env=dev"}, map[string]string{"env": "prod"}, false},
		{"set selector matches", map[string]string{capr.AuthorizedObjectSelectorAnnotation: "env in (dev,prod)"}, map[string]string{"env": "dev"}, true},
		{"negative selector matches", map[string]string{capr.AuthorizedObjectSelectorAnnotation: "!restricted"}, nil, true},
		{"invalid selector rejected", map[string]string{capr.AuthorizedObjectSelectorAnnotation: "env in ("}, map[string]string{"env": "dev"}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Annotations: tt.annotations}}
			assert.Equal(t, tt.want, clusterObjectLabelSelectorAuthorized(secret, tt.labels))
		})
	}
}

func TestRenderFilesAuthorization(t *testing.T) {
	for _, kind := range []struct {
		name         string
		fileSource   rkev1.ProvisioningFileSource
		expectObject func(*mockPlanner, map[string]string)
		file         plan.File
	}{
		{
			name: "secret",
			fileSource: rkev1.ProvisioningFileSource{Secret: rkev1.K8sObjectFileSource{
				Name: "shared-secret", Items: []rkev1.KeyToPath{{Key: "file", Path: "/etc/secret"}},
			}},
			expectObject: func(mp *mockPlanner, annotations map[string]string) {
				mp.secretCache.EXPECT().Get("fleet-default", "shared-secret").Return(&corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Annotations: annotations},
					Data:       map[string][]byte{"file": []byte("secret data")},
				}, nil).Times(1)
			},
			file: plan.File{Path: "/etc/secret", Content: base64.StdEncoding.EncodeToString([]byte("secret data"))},
		},
		{
			name: "configmap",
			fileSource: rkev1.ProvisioningFileSource{ConfigMap: rkev1.K8sObjectFileSource{
				Name: "shared-configmap", Items: []rkev1.KeyToPath{{Key: "file", Path: "/etc/configmap"}},
			}},
			expectObject: func(mp *mockPlanner, annotations map[string]string) {
				mp.configMapCache.EXPECT().Get("fleet-default", "shared-configmap").Return(&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Annotations: annotations},
					Data:       map[string]string{"file": "config data"},
				}, nil).Times(1)
			},
			file: plan.File{Path: "/etc/configmap", Content: base64.StdEncoding.EncodeToString([]byte("config data"))},
		},
	} {
		t.Run(kind.name, func(t *testing.T) {
			tests := []struct {
				name          string
				annotations   map[string]string
				clusterLabels map[string]string
				clusterErr    error
				clusterCalls  int
				wantFiles     []plan.File
				wantError     string
			}{
				{
					name:        "name authorized",
					annotations: map[string]string{capr.AuthorizedObjectAnnotation: "example"},
					wantFiles:   []plan.File{kind.file},
				},
				{
					name:          "selector authorized",
					annotations:   map[string]string{capr.AuthorizedObjectSelectorAnnotation: "env=dev"},
					clusterLabels: map[string]string{"env": "dev"},
					clusterCalls:  1,
					wantFiles:     []plan.File{kind.file},
				},
				{
					name:      "missing annotations deny access",
					wantError: fmt.Sprintf("error rendering files: cluster fleet-default/example was not authorized to access %s fleet-default/shared-%s", kind.name, kind.name),
				},
				{
					name:          "selector denies access",
					annotations:   map[string]string{capr.AuthorizedObjectSelectorAnnotation: "env=dev"},
					clusterLabels: map[string]string{"env": "prod"},
					clusterCalls:  1,
					wantError:     fmt.Sprintf("error rendering files: cluster fleet-default/example was not authorized to access %s fleet-default/shared-%s", kind.name, kind.name),
				},
				{
					name:         "cluster lookup fails",
					annotations:  map[string]string{capr.AuthorizedObjectSelectorAnnotation: "env=dev"},
					clusterErr:   fmt.Errorf("cache unavailable"),
					clusterCalls: 1,
					wantError:    fmt.Sprintf("error checking authorization for %s fleet-default/shared-%s: error retrieving cluster fleet-default/example while rendering files: cache unavailable", kind.name, kind.name),
				},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					mp := newMockPlanner(t, InfoFunctions{})
					kind.expectObject(mp, tt.annotations)
					mp.rancherClusterCache.EXPECT().Get("fleet-default", "example").Return(&provisioningv1.Cluster{
						ObjectMeta: metav1.ObjectMeta{Labels: tt.clusterLabels},
					}, tt.clusterErr).Times(tt.clusterCalls)
					controlPlane := &rkev1.RKEControlPlane{
						ObjectMeta: metav1.ObjectMeta{Namespace: "fleet-default", Name: "example"},
						Spec: rkev1.RKEControlPlaneSpec{ClusterConfiguration: rkev1.ClusterConfiguration{
							MachineSelectorFiles: []rkev1.RKEProvisioningFiles{{FileSources: []rkev1.ProvisioningFileSource{kind.fileSource}}},
						}},
					}
					files, err := mp.planner.renderFiles(controlPlane, &planEntry{Machine: &capi.Machine{}})
					if tt.wantError != "" {
						assert.EqualError(t, err, tt.wantError)
					} else {
						assert.NoError(t, err)
					}
					assert.Equal(t, tt.wantFiles, files)
				})
			}
		})
	}
}

func TestMachineSelectorFileAuthorized(t *testing.T) {
	controlPlane := &rkev1.RKEControlPlane{
		ObjectMeta: metav1.ObjectMeta{Namespace: "fleet-default", Name: "example"},
	}

	tests := []struct {
		name          string
		annotations   map[string]string
		clusterLabels map[string]string
		clusterErr    error
		clusterCalls  int
		want          bool
		wantError     string
	}{
		{
			name: "name match skips cluster lookup",
			annotations: map[string]string{
				capr.AuthorizedObjectAnnotation:         "example",
				capr.AuthorizedObjectSelectorAnnotation: "env=dev",
			},
			want: true,
		},
		{name: "missing annotations skip cluster lookup"},
		{
			name:          "selector matches",
			annotations:   map[string]string{capr.AuthorizedObjectSelectorAnnotation: "env=dev"},
			clusterLabels: map[string]string{"env": "dev"},
			clusterCalls:  1,
			want:          true,
		},
		{
			name: "selector matches after name list misses",
			annotations: map[string]string{
				capr.AuthorizedObjectAnnotation:         "other-cluster",
				capr.AuthorizedObjectSelectorAnnotation: "env=dev",
			},
			clusterLabels: map[string]string{"env": "dev"},
			clusterCalls:  1,
			want:          true,
		},
		{
			name:          "selector does not match",
			annotations:   map[string]string{capr.AuthorizedObjectSelectorAnnotation: "env=dev"},
			clusterLabels: map[string]string{"env": "prod"},
			clusterCalls:  1,
		},
		{
			name:         "cluster lookup error fails closed",
			annotations:  map[string]string{capr.AuthorizedObjectSelectorAnnotation: "env=dev"},
			clusterErr:   fmt.Errorf("cache unavailable"),
			clusterCalls: 1,
			wantError:    "error retrieving cluster fleet-default/example while rendering files: cache unavailable",
		},
	}

	for _, kind := range []struct {
		name   string
		object func(map[string]string) runtime.Object
	}{
		{"secret", func(annotations map[string]string) runtime.Object {
			return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Annotations: annotations}}
		}},
		{"configmap", func(annotations map[string]string) runtime.Object {
			return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Annotations: annotations}}
		}},
	} {
		t.Run(kind.name, func(t *testing.T) {
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					mp := newMockPlanner(t, InfoFunctions{})
					mp.rancherClusterCache.EXPECT().Get("fleet-default", "example").Return(&provisioningv1.Cluster{
						ObjectMeta: metav1.ObjectMeta{Labels: tt.clusterLabels},
					}, tt.clusterErr).Times(tt.clusterCalls)
					authorized, err := mp.planner.machineSelectorFileAuthorized(kind.object(tt.annotations), controlPlane)
					if tt.wantError != "" {
						assert.EqualError(t, err, tt.wantError)
					} else {
						assert.NoError(t, err)
					}
					assert.Equal(t, tt.want, authorized)
				})
			}
		})
	}
}

func TestPrimaryAddressFamily(t *testing.T) {
	tests := []struct {
		name     string
		config   map[string]interface{}
		expected int
	}{
		{
			name:     "returns 0 when service-cidr is missing",
			config:   map[string]interface{}{},
			expected: 0,
		},
		{
			name: "returns 4 for IPv4-first CIDR",
			config: map[string]interface{}{
				"service-cidr": "10.43.0.0/16,2001:db8:43::/112",
			},
			expected: 4,
		},
		{
			name: "returns 6 for IPv6-first CIDR",
			config: map[string]interface{}{
				"service-cidr": "2001:db8:43::/112,10.43.0.0/16",
			},
			expected: 6,
		},
		{
			name: "handles whitespace and multiple list entries",
			config: map[string]interface{}{
				"service-cidr": []string{"   ", "  2001:db8:43::/112  ,10.43.0.0/16"},
			},
			expected: 6,
		},
		{
			name: "returns 0 for invalid first CIDR",
			config: map[string]interface{}{
				"service-cidr": "not-a-cidr,10.43.0.0/16",
			},
			expected: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, primaryAddressFamily(tt.config))
		})
	}
}

func TestReorderAddressesByFamily(t *testing.T) {
	tests := []struct {
		name          string
		addresses     []string
		primaryFamily int
		expected      []string
	}{
		{
			name:          "no-op when fewer than two addresses",
			addresses:     []string{"10.0.0.1"},
			primaryFamily: 4,
			expected:      []string{"10.0.0.1"},
		},
		{
			name:          "no-op when primary family is unset",
			addresses:     []string{"2001:db8::1", "10.0.0.1"},
			primaryFamily: 0,
			expected:      []string{"2001:db8::1", "10.0.0.1"},
		},
		{
			name:          "reorders IPv4 first and keeps group order stable",
			addresses:     []string{"2001:db8::1", "10.0.0.1", "eth0", "10.0.0.2", "iface0", "2001:db8::2"},
			primaryFamily: 4,
			expected:      []string{"10.0.0.1", "10.0.0.2", "2001:db8::1", "2001:db8::2", "eth0", "iface0"},
		},
		{
			name:          "reorders IPv6 first and keeps non-IP values at the end",
			addresses:     []string{"10.0.0.2", "2001:db8::b", "eth0", "2001:db8::a", "10.0.0.1"},
			primaryFamily: 6,
			expected:      []string{"2001:db8::b", "2001:db8::a", "10.0.0.2", "10.0.0.1", "eth0"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, reorderAddressesByFamily(tt.addresses, tt.primaryFamily))
		})
	}
}

func TestUpdateConfigWithAddresses(t *testing.T) {
	tests := []struct {
		name                    string
		initialConfig           map[string]interface{}
		info                    *machineNetworkInfo
		expectedNodeIPs         []string
		expectedNodeExternalIPs []string
	}{
		{
			name: "AWS dual-stack node",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"service-cidr":        "10.43.0.0/16,2001:db8:43::/112",
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"10.0.0.5"},
				ExternalAddresses: []string{"1.2.3.4"},
				IPv6Address:       "2001:db8::1",
				DriverName:        management.Amazonec2driver,
			},
			expectedNodeIPs:         []string{"10.0.0.5", "2001:db8::1"},
			expectedNodeExternalIPs: []string{"1.2.3.4"},
		},
		{
			name: "AWS dual-stack node with IPv6-first service-cidr",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"service-cidr":        "2001:db8:43::/112,10.43.0.0/16",
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"10.0.0.5"},
				ExternalAddresses: []string{"1.2.3.4"},
				IPv6Address:       "2001:db8::1",
				DriverName:        management.Amazonec2driver,
			},
			expectedNodeIPs:         []string{"2001:db8::1", "10.0.0.5"},
			expectedNodeExternalIPs: []string{"1.2.3.4"},
		},
		{
			name: "AWS IPv4-only node",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"10.0.0.5"},
				ExternalAddresses: []string{"1.2.3.4"},
				DriverName:        management.Amazonec2driver,
			},
			expectedNodeIPs:         []string{"10.0.0.5"},
			expectedNodeExternalIPs: []string{"1.2.3.4"},
		},
		{
			name: "AWS IPv6-only node",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				IPv6Address: "2001:db8::1",
				DriverName:  management.Amazonec2driver,
			},
			expectedNodeIPs:         []string{"2001:db8::1"},
			expectedNodeExternalIPs: []string{},
		},
		{
			name: "DigitalOcean IPv4-only with internal IP",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"10.1.2.3"},
				ExternalAddresses: []string{"203.0.113.1"},
				DriverName:        management.DigitalOceandriver,
			},
			expectedNodeIPs:         []string{"10.1.2.3"},
			expectedNodeExternalIPs: []string{"203.0.113.1"},
		},
		{
			name: "DigitalOcean driver IPv4-only with no internal IP",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{},
				ExternalAddresses: []string{"203.0.113.1"},
				DriverName:        management.DigitalOceandriver,
			},
			expectedNodeIPs:         []string{"203.0.113.1"},
			expectedNodeExternalIPs: []string{},
		},
		{
			name: "DigitalOcean driver dual-stack with internal IP",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"10.1.2.3"},
				ExternalAddresses: []string{"203.0.113.1"},
				IPv6Address:       "2001:db8::1",
				DriverName:        management.DigitalOceandriver,
			},
			expectedNodeIPs:         []string{"10.1.2.3", "2001:db8::1"},
			expectedNodeExternalIPs: []string{"203.0.113.1"},
		},
		{
			name: "Pod driver skips node-ip assignment",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"10.10.10.5"},
				ExternalAddresses: []string{"172.16.1.5"},
				DriverName:        management.PodDriver,
			},
			expectedNodeIPs:         []string{},
			expectedNodeExternalIPs: []string{},
		},
		{
			name: "Cloud provider set disables external IP assignment",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"cloud-provider-name": "aws",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"10.0.0.7"},
				ExternalAddresses: []string{"203.0.113.5"},
				IPv6Address:       "2001:db8::7",
				DriverName:        "amazonec2",
			},
			expectedNodeIPs:         []string{"10.0.0.7", "2001:db8::7"},
			expectedNodeExternalIPs: []string{},
		},
		{
			name: "Multiple internal and external IPs",
			initialConfig: map[string]interface{}{
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"10.0.0.5", "10.0.0.6"},
				ExternalAddresses: []string{"1.2.3.4", "1.2.3.5"},
				IPv6Address:       "2001:db8::1",
			},
			expectedNodeIPs:         []string{"10.0.0.5", "10.0.0.6", "2001:db8::1"},
			expectedNodeExternalIPs: []string{"1.2.3.4", "1.2.3.5"},
		},
		{
			name: "Multiple internal IPs, one is IPv6",
			initialConfig: map[string]interface{}{
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"2001:db8::2", "10.0.0.6"},
				ExternalAddresses: []string{"1.2.3.4"},
			},
			expectedNodeIPs:         []string{"2001:db8::2", "10.0.0.6"},
			expectedNodeExternalIPs: []string{"1.2.3.4"},
		},
		{
			name: "Multiple internal IPs, no IPv4",
			initialConfig: map[string]interface{}{
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"2001:db8::2", "2001:db8::3"},
				ExternalAddresses: []string{"1.2.3.4"},
			},
			expectedNodeIPs:         []string{"2001:db8::2", "2001:db8::3"},
			expectedNodeExternalIPs: []string{"1.2.3.4"},
		},
		{
			name: "Duplicated internal and external IPs",
			initialConfig: map[string]interface{}{
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"2001:db8::2", "10.0.0.6"},
				ExternalAddresses: []string{"2001:db8::2", "10.0.0.6"},
			},
			expectedNodeIPs:         []string{"2001:db8::2", "10.0.0.6"},
			expectedNodeExternalIPs: []string{},
		},
		{
			name: "Duplicated internal and external and IPv6",
			initialConfig: map[string]interface{}{
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"1.2.3.4", "1.2.3.5", "1.2.3.7"},
				ExternalAddresses: []string{"1.2.3.4", "1.2.3.5", "1.2.3.6"},
				IPv6Address:       "2001:db8::1",
			},
			expectedNodeIPs:         []string{"1.2.3.4", "1.2.3.5", "1.2.3.7", "2001:db8::1"},
			expectedNodeExternalIPs: []string{"1.2.3.6"},
		},
		{
			name: "Interface names as addresses",
			initialConfig: map[string]interface{}{
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"eth0"},
				ExternalAddresses: []string{"wt0"},
			},
			expectedNodeIPs:         []string{"eth0"},
			expectedNodeExternalIPs: []string{"wt0"},
		},
		{
			name: "Mixed interface names and IPs",
			initialConfig: map[string]interface{}{
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"eth0"},
				ExternalAddresses: []string{"1.2.3.4"},
				IPv6Address:       "2001:db8::1",
				DriverName:        management.Amazonec2driver,
			},
			expectedNodeIPs:         []string{"eth0", "2001:db8::1"},
			expectedNodeExternalIPs: []string{"1.2.3.4"},
		},
		{
			name: "IPv6 link-local external address is ignored",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"10.0.0.5"},
				ExternalAddresses: []string{"fe80::250:56ff:fe87:84dc"},
				IPv6Address:       "fe80::250:56ff:fe87:84dc",
			},
			expectedNodeIPs:         []string{"10.0.0.5", "fe80::250:56ff:fe87:84dc"},
			expectedNodeExternalIPs: []string{},
		},
		{
			name: "Global Unicast IPv6 should still be allowed",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"10.0.0.5"},
				ExternalAddresses: []string{"2001:db8::dead:beef"},
			},
			expectedNodeIPs:         []string{"10.0.0.5"},
			expectedNodeExternalIPs: []string{"2001:db8::dead:beef"},
		},
		{
			name: "node-external-ip is reordered to match IPv6-first service-cidr",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"service-cidr":        "2001:db8:43::/112,10.43.0.0/16",
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"10.0.0.5"},
				ExternalAddresses: []string{"1.2.3.4", "2001:db8::dead:beef"},
			},
			expectedNodeIPs:         []string{"10.0.0.5"},
			expectedNodeExternalIPs: []string{"2001:db8::dead:beef", "1.2.3.4"},
		},
		{
			name: "invalid service-cidr preserves existing node-ip order",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"service-cidr":        "not-a-cidr,10.43.0.0/16",
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"10.0.0.5"},
				ExternalAddresses: []string{"1.2.3.4"},
				IPv6Address:       "2001:db8::1",
				DriverName:        management.Amazonec2driver,
			},
			expectedNodeIPs:         []string{"10.0.0.5", "2001:db8::1"},
			expectedNodeExternalIPs: []string{"1.2.3.4"},
		},
		// Azure (and other drivers that only populate Driver.IPAddress with no PrivateIPAddress):
		// node-ip and node-external-ip must both remain unset when there is no internal IP.
		{
			name: "Azure default config: only external IP, no internal IP - neither node-ip nor node-external-ip set",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{},
				ExternalAddresses: []string{"20.1.2.3"},
				DriverName:        management.Azuredriver,
			},
			expectedNodeIPs:         []string{},
			expectedNodeExternalIPs: []string{},
		},
		// Other drivers without PrivateIPAddress (e.g. vSphere, Google) also hit the default
		// case and must not have node-external-ip set when InternalAddresses is empty.
		{
			name: "Generic driver with only external IP and no internal IP - neither node-ip nor node-external-ip set",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{},
				ExternalAddresses: []string{"10.0.0.5"},
				DriverName:        "vsphere",
			},
			expectedNodeIPs:         []string{},
			expectedNodeExternalIPs: []string{},
		},
		// When InternalAddresses is empty but an IPv6 address is present, nodeIPs is non-empty
		// after the IPv6 append, so node-external-ip must still be set from ExternalAddresses.
		{
			name: "No internal IP but IPv6 address present: node-external-ip still set",
			initialConfig: map[string]interface{}{
				"node-ip":             []string{},
				"node-external-ip":    []string{},
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{},
				ExternalAddresses: []string{"20.1.2.3"},
				IPv6Address:       "2001:db8::1",
				DriverName:        management.Azuredriver,
			},
			expectedNodeIPs:         []string{"2001:db8::1"},
			expectedNodeExternalIPs: []string{"20.1.2.3"},
		},
		// When all external IPs are already present in node-ip (duplicates), node-external-ip
		// must not be written to the config at all (new len(nodeExternalIPs)>0 guard).
		{
			name: "All external IPs are duplicates of node-ip: node-external-ip key not written",
			initialConfig: map[string]interface{}{
				"cloud-provider-name": "",
			},
			info: &machineNetworkInfo{
				InternalAddresses: []string{"10.0.0.5"},
				ExternalAddresses: []string{"10.0.0.5"},
			},
			expectedNodeIPs:         []string{"10.0.0.5"},
			expectedNodeExternalIPs: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := make(map[string]interface{}, len(tt.initialConfig))
			for k, v := range tt.initialConfig {
				config[k] = v
			}
			updateConfigWithAddresses(config, tt.info)

			gotIPs := convert.ToStringSlice(config["node-ip"])
			if len(tt.expectedNodeIPs) > 0 {
				if !reflect.DeepEqual(gotIPs, tt.expectedNodeIPs) {
					t.Errorf("node-ip mismatch:\n  got  %v\n  want %v", gotIPs, tt.expectedNodeIPs)
				}
			} else {
				if len(gotIPs) > 0 {
					t.Errorf("unexpected node-ip: %v", gotIPs)
				}
			}

			gotExternal := convert.ToStringSlice(config["node-external-ip"])
			if len(tt.expectedNodeExternalIPs) > 0 {
				if !reflect.DeepEqual(gotExternal, tt.expectedNodeExternalIPs) {
					t.Errorf("node-external-ip mismatch:\n  got  %v\n  want %v", gotExternal, tt.expectedNodeExternalIPs)
				}
			} else {
				if len(gotExternal) > 0 {
					t.Errorf("unexpected node-external-ip: %v", gotExternal)
				}
			}
		})
	}
}

func TestUpdateConfigWithAdvertiseAddresses(t *testing.T) {
	controlPlaneEntry := &planEntry{
		Metadata: &plan.Metadata{
			Labels:      map[string]string{capr.ControlPlaneRoleLabel: "true"},
			Annotations: nil,
		},
	}
	workerEntry := &planEntry{
		Metadata: &plan.Metadata{
			Labels:      map[string]string{capr.WorkerRoleLabel: "true"},
			Annotations: nil,
		},
	}

	tests := []struct {
		name           string
		initialConfig  map[string]interface{}
		info           *machineNetworkInfo
		expectAddrSet  bool
		expectedConfig map[string]interface{}
	}{
		{
			name: "control-plane node with different node-ip and node-external-ip",
			initialConfig: map[string]interface{}{
				"node-ip":          []string{"10.0.0.1"},
				"node-external-ip": []string{"192.168.1.1"},
			},
			info:           &machineNetworkInfo{Entry: controlPlaneEntry},
			expectAddrSet:  true,
			expectedConfig: map[string]interface{}{"advertise-address": "10.0.0.1", "tls-san": []string{"192.168.1.1"}},
		},
		{
			name: "control-plane node with same node-ip and node-external-ip",
			initialConfig: map[string]interface{}{
				"node-ip":          []string{"192.168.1.1"},
				"node-external-ip": []string{"192.168.1.1"},
			},
			info:           &machineNetworkInfo{Entry: controlPlaneEntry},
			expectAddrSet:  false,
			expectedConfig: map[string]interface{}{"node-ip": []string{"192.168.1.1"}, "node-external-ip": []string{"192.168.1.1"}},
		},
		{
			name: "control-plane node with same set of node-ip and node-external-ip in different order",
			initialConfig: map[string]interface{}{
				"node-ip":          []string{"192.168.1.1", "192.168.1.2"},
				"node-external-ip": []string{"192.168.1.2", "192.168.1.1"},
			},
			info:           &machineNetworkInfo{Entry: controlPlaneEntry},
			expectAddrSet:  false,
			expectedConfig: map[string]interface{}{"node-ip": []string{"192.168.1.1", "192.168.1.2"}, "node-external-ip": []string{"192.168.1.2", "192.168.1.1"}},
		},
		{
			name: "control-plane node with empty node-ip returns early",
			initialConfig: map[string]interface{}{
				"node-ip":          []string{},
				"node-external-ip": []string{"192.168.1.1"},
			},
			info:           &machineNetworkInfo{Entry: controlPlaneEntry},
			expectAddrSet:  false,
			expectedConfig: map[string]interface{}{"node-ip": []string{}, "node-external-ip": []string{"192.168.1.1"}},
		},
		{
			name: "control-plane node with empty node-external-ip returns early",
			initialConfig: map[string]interface{}{
				"node-ip":          []string{"10.0.0.1"},
				"node-external-ip": []string{},
			},
			info:           &machineNetworkInfo{Entry: controlPlaneEntry},
			expectAddrSet:  false,
			expectedConfig: map[string]interface{}{"node-ip": []string{"10.0.0.1"}, "node-external-ip": []string{}},
		},
		{
			name:           "control-plane node with absent node-ip returns early",
			initialConfig:  map[string]interface{}{},
			info:           &machineNetworkInfo{Entry: controlPlaneEntry},
			expectAddrSet:  false,
			expectedConfig: map[string]interface{}{},
		},
		{
			name: "worker-only node should be skipped",
			initialConfig: map[string]interface{}{
				"node-ip":          []string{"10.0.0.1"},
				"node-external-ip": []string{"192.168.1.1"},
			},
			info:           &machineNetworkInfo{Entry: workerEntry},
			expectAddrSet:  false,
			expectedConfig: map[string]interface{}{"node-ip": []string{"10.0.0.1"}, "node-external-ip": []string{"192.168.1.1"}},
		},
		{
			name: "control-plane node with multiple different IPs uses first node-ip",
			initialConfig: map[string]interface{}{
				"node-ip":          []string{"10.0.0.2", "10.0.0.1"},
				"node-external-ip": []string{"192.168.1.2", "192.168.1.1"},
			},
			info:           &machineNetworkInfo{Entry: controlPlaneEntry},
			expectAddrSet:  true,
			expectedConfig: map[string]interface{}{"advertise-address": "10.0.0.2", "tls-san": []string{"192.168.1.2", "192.168.1.1"}},
		},
		{
			name: "control-plane node with interface names uses first node-ip",
			initialConfig: map[string]interface{}{
				"node-ip":          []string{"eth0"},
				"node-external-ip": []string{"eth1"},
			},
			info:           &machineNetworkInfo{Entry: controlPlaneEntry},
			expectAddrSet:  true,
			expectedConfig: map[string]interface{}{"advertise-address": "eth0", "tls-san": []string{"eth1"}},
		},
		{
			name: "control-plane node with pre-existing tls-san appends node-external-ip",
			initialConfig: map[string]interface{}{
				"node-ip":          []string{"10.0.0.1"},
				"node-external-ip": []string{"192.168.1.1", "192.168.1.2"},
				"tls-san":          []string{"existing-san", "192.168.1.1"},
			},
			info:          &machineNetworkInfo{Entry: controlPlaneEntry},
			expectAddrSet: true,
			expectedConfig: map[string]interface{}{
				"advertise-address": "10.0.0.1",
				"tls-san":           []string{"existing-san", "192.168.1.1", "192.168.1.2"},
			},
		},
		{
			name: "IPv6-first node-ip uses first (IPv6) as advertise-address",
			initialConfig: map[string]interface{}{
				"node-ip":          []string{"2001:db8::1", "10.0.0.1"},
				"node-external-ip": []string{"1.2.3.4"},
			},
			info:           &machineNetworkInfo{Entry: controlPlaneEntry},
			expectAddrSet:  true,
			expectedConfig: map[string]interface{}{"advertise-address": "2001:db8::1", "tls-san": []string{"1.2.3.4"}},
		},
		{
			name: "IPv4-first node-ip uses first (IPv4) as advertise-address",
			initialConfig: map[string]interface{}{
				"node-ip":          []string{"10.0.0.1", "2001:db8::1"},
				"node-external-ip": []string{"1.2.3.4"},
			},
			info:           &machineNetworkInfo{Entry: controlPlaneEntry},
			expectAddrSet:  true,
			expectedConfig: map[string]interface{}{"advertise-address": "10.0.0.1", "tls-san": []string{"1.2.3.4"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := tt.initialConfig
			updateConfigWithAdvertiseAddresses(config, tt.info)
			_, ok := config["advertise-address"]
			if tt.expectAddrSet {
				assert.True(t, ok, "expected advertise-address to be set")
				// DeepEqual does not work well with mixed slice types (e.g. []string vs []interface{}), so we test tls-san separately.
				expectedTlsSan, ok := tt.expectedConfig["tls-san"]
				if ok {
					assert.ElementsMatch(t, expectedTlsSan, config["tls-san"])
				}
				assert.Equal(t, tt.expectedConfig["advertise-address"], config["advertise-address"])
			} else {
				assert.False(t, ok, "expected advertise-address not to be set")
				assert.Equal(t, len(tt.expectedConfig), len(config))
			}
		})
	}
}

func TestExtractConfigJSON(t *testing.T) {
	tests := []struct {
		name           string
		extracted      string
		expected       map[string]interface{}
		errContains    string
		assertResultFn func(t *testing.T, result map[string]interface{})
	}{
		{
			name: "extracts machine config json from tar.gz archive",
			extracted: buildExtractConfigArchive(t, map[string][]byte{
				"state/machines/node-1/config.json": []byte(`{"DriverName":"amazonec2","Driver":{"IPAddress":"1.2.3.4","PrivateIPAddress":"10.0.0.10"}}`),
				"state/machines/node-1/other.txt":   []byte("ignored"),
			}),
			assertResultFn: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, "amazonec2", result["DriverName"])
				driver := result["Driver"].(map[string]interface{})
				assert.Equal(t, "1.2.3.4", driver["IPAddress"])
				assert.Equal(t, "10.0.0.10", driver["PrivateIPAddress"])
			},
		},
		{
			name: "returns empty result when archive has no matching config.json",
			extracted: buildExtractConfigArchive(t, map[string][]byte{
				"state/machines/node-1/not-config.json": []byte(`{"ignored":true}`),
				"state/cluster/config.json":             []byte(`{"ignored":true}`),
			}),
			expected: map[string]interface{}{},
		},
		{
			name:        "fails on invalid base64",
			extracted:   "not-valid-base64",
			errContains: "base64.DecodeString",
		},
		{
			name:        "fails on non-gzip payload",
			extracted:   base64.StdEncoding.EncodeToString([]byte("plain text")),
			errContains: "gzip",
		},
		{
			name:        "fails on invalid tar payload",
			extracted:   buildExtractConfigGzipPayload(t, []byte("invalid tar payload")),
			errContains: "tarRead.Next",
		},
		{
			name: "fails when matching config json is invalid",
			extracted: buildExtractConfigArchive(t, map[string][]byte{
				"state/machines/node-1/config.json": []byte(`{"Driver":`),
			}),
			errContains: "failed to read config.json",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := extractConfigJSON(tt.extracted)
			if tt.errContains != "" {
				assert.Error(t, err)
				if err != nil {
					assert.True(t, strings.Contains(err.Error(), tt.errContains), fmt.Sprintf("expected error to contain %q, got %q", tt.errContains, err.Error()))
				}
				return
			}

			assert.NoError(t, err)
			if tt.assertResultFn != nil {
				tt.assertResultFn(t, result)
				return
			}
			assert.Equal(t, tt.expected, result)
		})
	}
}

func buildExtractConfigArchive(t *testing.T, files map[string][]byte) string {
	t.Helper()

	buf := &bytes.Buffer{}
	gz := gzip.NewWriter(buf)
	tarWriter := tar.NewWriter(gz)

	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0600,
			Size: int64(len(content)),
		}
		if err := tarWriter.WriteHeader(hdr); err != nil {
			t.Fatalf("failed to write tar header: %v", err)
		}
		if _, err := tarWriter.Write(content); err != nil {
			t.Fatalf("failed to write tar content: %v", err)
		}
	}

	if err := tarWriter.Close(); err != nil {
		t.Fatalf("failed to close tar writer: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("failed to close gzip writer: %v", err)
	}

	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func buildExtractConfigGzipPayload(t *testing.T, payload []byte) string {
	t.Helper()

	buf := &bytes.Buffer{}
	gz := gzip.NewWriter(buf)
	if _, err := gz.Write(payload); err != nil {
		t.Fatalf("failed to write gzip payload: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("failed to close gzip payload writer: %v", err)
	}

	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// TestAddLabelsLifecycleGating guards rancher/rancher#58320: the plan.cattle.io/* lifecycle labels
// go into node-label only on first boot or during a version upgrade, never on a steady-state
// reconcile (where it would bump RESTART_STAMP and restart rke2). The rke.cattle.io/machine label is
// always present.
func TestAddLabelsLifecycleGating(t *testing.T) {
	const k8sVersion = "v1.31.2+rke2r1"

	newCluster := func() *capi.Cluster {
		return &capi.Cluster{
			TypeMeta:   metav1.TypeMeta{Kind: "Cluster", APIVersion: capi.GroupVersion.String()},
			ObjectMeta: metav1.ObjectMeta{Name: "z1-dev", Namespace: "fleet-default"},
		}
	}
	newEntry := func(appliedPlan *plan.NodePlan, kubeletVersion string) *planEntry {
		return &planEntry{
			Machine: &capi.Machine{
				TypeMeta: metav1.TypeMeta{Kind: "Machine", APIVersion: capi.GroupVersion.String()},
				ObjectMeta: metav1.ObjectMeta{
					Name: "z1-dev-workers-az1-rp1-7fb8l-488tx",
					UID:  "22cb3acf-f88b-4797-bcde-68155977f6a3",
				},
				Status: capi.MachineStatus{
					NodeInfo: &corev1.NodeSystemInfo{KubeletVersion: kubeletVersion},
				},
			},
			Plan:     &plan.Node{AppliedPlan: appliedPlan},
			Metadata: &plan.Metadata{Annotations: map[string]string{}},
		}
	}
	cp := &rkev1.RKEControlPlane{
		Spec:   rkev1.RKEControlPlaneSpec{KubernetesVersion: k8sVersion},
		Status: rkev1.RKEControlPlaneStatus{AgentConnected: true},
	}

	const (
		machineUIDLabel = "rke.cattle.io/machine=22cb3acf-f88b-4797-bcde-68155977f6a3"
		lifecyclePrefix = "plan.cattle.io/"
	)

	hasLifecycleLabel := func(nodeLabels []string) bool {
		for _, l := range nodeLabels {
			if strings.HasPrefix(l, lifecyclePrefix) {
				return true
			}
		}
		return false
	}

	// appliedPlanWithLabels builds an applied NodePlan whose 50-rancher.yaml already has a
	// plan.cattle.io/* entry in node-label, to exercise the latch.
	appliedPlanWithLabels := func() *plan.NodePlan {
		cfg, err := json.Marshal(map[string]any{
			"node-label": []string{
				"rke.cattle.io/machine=22cb3acf-f88b-4797-bcde-68155977f6a3",
				"plan.cattle.io/cluster-name=z1-dev",
			},
		})
		if err != nil {
			t.Fatalf("marshal applied config: %v", err)
		}
		return &plan.NodePlan{Files: []plan.File{{
			Path:    "/etc/rancher/rke2/config.yaml.d/50-rancher.yaml",
			Content: base64.StdEncoding.EncodeToString(cfg),
		}}}
	}

	for _, tt := range []struct {
		name               string
		entry              *planEntry
		wantLifecycleBaked bool
	}{
		{
			name:               "steady state existing node - no plan.cattle.io/* (no restart)",
			entry:              newEntry(&plan.NodePlan{}, k8sVersion),
			wantLifecycleBaked: false,
		},
		{
			name:               "first boot - labels baked in at kubelet start",
			entry:              newEntry(nil, k8sVersion),
			wantLifecycleBaked: true,
		},
		{
			name:               "kubernetes version upgrade in flight - restart happening anyway",
			entry:              newEntry(&plan.NodePlan{}, "v1.30.5+rke2r1"),
			wantLifecycleBaked: true,
		},
		{
			// Latch: a node that already has the labels keeps them even on a steady-state reconcile,
			// since removing them would itself cause a restart.
			name:               "latch - applied plan already has labels, keep them (no flip)",
			entry:              newEntry(appliedPlanWithLabels(), k8sVersion),
			wantLifecycleBaked: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config := map[string]interface{}{}
			if err := addLabels(config, cp, newCluster(), tt.entry); err != nil {
				t.Fatalf("addLabels returned error: %v", err)
			}

			nodeLabels := convert.ToStringSlice(config["node-label"])

			// The MachineUID label must always be present.
			if !slicesContains(nodeLabels, machineUIDLabel) {
				t.Errorf("expected %q in node-label, got %v", machineUIDLabel, nodeLabels)
			}

			if got := hasLifecycleLabel(nodeLabels); got != tt.wantLifecycleBaked {
				t.Errorf("plan.cattle.io/* baked into node-label = %v, want %v (node-label=%v)",
					got, tt.wantLifecycleBaked, nodeLabels)
			}

			if tt.wantLifecycleBaked {
				for _, want := range []string{
					"plan.cattle.io/cluster-name=z1-dev",
					"plan.cattle.io/machine-name=z1-dev-workers-az1-rp1-7fb8l-488tx",
				} {
					if !slicesContains(nodeLabels, want) {
						t.Errorf("expected %q in node-label, got %v", want, nodeLabels)
					}
				}
			}
		})
	}
}

func slicesContains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// TestAddLabelsLatchDecodeErrorFails: a corrupt applied config.yaml makes addLabels fail instead of
// silently dropping the labels (which would restart rke2).
func TestAddLabelsLatchDecodeErrorFails(t *testing.T) {
	const k8sVersion = "v1.31.2+rke2r1"
	cp := &rkev1.RKEControlPlane{
		Spec:   rkev1.RKEControlPlaneSpec{KubernetesVersion: k8sVersion},
		Status: rkev1.RKEControlPlaneStatus{AgentConnected: true},
	}
	cluster := &capi.Cluster{
		TypeMeta:   metav1.TypeMeta{Kind: "Cluster", APIVersion: capi.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{Name: "z1-dev", Namespace: "fleet-default"},
	}
	entry := &planEntry{
		Machine: &capi.Machine{
			TypeMeta:   metav1.TypeMeta{Kind: "Machine", APIVersion: capi.GroupVersion.String()},
			ObjectMeta: metav1.ObjectMeta{Name: "m1", UID: "uid-1"},
			Status:     capi.MachineStatus{NodeInfo: &corev1.NodeSystemInfo{KubeletVersion: k8sVersion}},
		},
		// Steady state (applied plan present, kubelet up to date) so the latch path decodes the file.
		Plan: &plan.Node{AppliedPlan: &plan.NodePlan{Files: []plan.File{{
			Path:    "/etc/rancher/rke2/config.yaml.d/50-rancher.yaml",
			Content: "not-valid-base64!!!",
		}}}},
		Metadata: &plan.Metadata{Annotations: map[string]string{}},
	}

	if err := addLabels(map[string]any{}, cp, cluster, entry); err == nil {
		t.Fatal("expected addLabels to fail on a corrupt applied config.yaml, got nil")
	}
}

// TestAddLabelsLatchIgnoresNonLifecyclePlanLabel: only the internal lifecycle keys arm the latch. A
// user-supplied plan.cattle.io/* node-label (e.g. plan.cattle.io/team) must not trip it, otherwise a
// steady-state reconcile would bake the internal labels and restart rke2.
func TestAddLabelsLatchIgnoresNonLifecyclePlanLabel(t *testing.T) {
	const k8sVersion = "v1.31.2+rke2r1"
	cp := &rkev1.RKEControlPlane{
		Spec:   rkev1.RKEControlPlaneSpec{KubernetesVersion: k8sVersion},
		Status: rkev1.RKEControlPlaneStatus{AgentConnected: true},
	}
	cluster := &capi.Cluster{
		TypeMeta:   metav1.TypeMeta{Kind: "Cluster", APIVersion: capi.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{Name: "z1-dev", Namespace: "fleet-default"},
	}

	// Applied config carries only a user-supplied plan.cattle.io/* label, none of the internal keys.
	cfg, err := json.Marshal(map[string]any{
		"node-label": []string{
			"rke.cattle.io/machine=uid-1",
			"plan.cattle.io/team=payments",
		},
	})
	if err != nil {
		t.Fatalf("marshal applied config: %v", err)
	}
	entry := &planEntry{
		Machine: &capi.Machine{
			TypeMeta:   metav1.TypeMeta{Kind: "Machine", APIVersion: capi.GroupVersion.String()},
			ObjectMeta: metav1.ObjectMeta{Name: "m1", UID: "uid-1"},
			Status:     capi.MachineStatus{NodeInfo: &corev1.NodeSystemInfo{KubeletVersion: k8sVersion}},
		},
		// Steady state: applied plan present and kubelet up to date, so only the latch could embed.
		Plan: &plan.Node{AppliedPlan: &plan.NodePlan{Files: []plan.File{{
			Path:    "/etc/rancher/rke2/config.yaml.d/50-rancher.yaml",
			Content: base64.StdEncoding.EncodeToString(cfg),
		}}}},
		Metadata: &plan.Metadata{Annotations: map[string]string{}},
	}

	config := map[string]any{}
	if err := addLabels(config, cp, cluster, entry); err != nil {
		t.Fatalf("addLabels returned error: %v", err)
	}

	nodeLabels := convert.ToStringSlice(config["node-label"])
	for _, internal := range []string{
		"plan.cattle.io/cluster-name=z1-dev",
		"plan.cattle.io/machine-name=m1",
	} {
		if slicesContains(nodeLabels, internal) {
			t.Errorf("internal lifecycle label %q must not be baked when only a user plan.cattle.io/* label is present; node-label=%v", internal, nodeLabels)
		}
	}
}

func TestIsInternalLifecycleNodeLabel(t *testing.T) {
	for _, tt := range []struct {
		label string
		want  bool
	}{
		{"plan.cattle.io/cluster-group=cluster.x-k8s.io", true},
		{"plan.cattle.io/cluster-kind=Cluster", true},
		{"plan.cattle.io/cluster-name=z1-dev", true},
		{"plan.cattle.io/machine-group=cluster.x-k8s.io", true},
		{"plan.cattle.io/machine-kind=Machine", true},
		{"plan.cattle.io/machine-name=m1", true},
		{"plan.cattle.io/cluster-name", true},   // key only, no value
		{"plan.cattle.io/team=payments", false}, // user-supplied under the same prefix
		{"rke.cattle.io/machine=uid-1", false},
		{"", false},
	} {
		if got := isInternalLifecycleNodeLabel(tt.label); got != tt.want {
			t.Errorf("isInternalLifecycleNodeLabel(%q) = %v, want %v", tt.label, got, tt.want)
		}
	}
}

func TestAddChartConfigsSkipsHelmChartConfigsFromAdditionalManifest(t *testing.T) {
	const (
		traefikManifest = `apiVersion: helm.cattle.io/v1
kind: HelmChartConfig
metadata:
  name: rke2-traefik
  namespace: kube-system
spec:
  valuesContent: |-
    service:
      spec:
        type: LoadBalancer
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: additional-config
  namespace: kube-system
`
		otherNamespaceManifest = `apiVersion: helm.cattle.io/v1
kind: HelmChartConfig
metadata:
  name: rke2-traefik
  namespace: default
spec:
  valuesContent: |-
    service:
      spec:
        type: LoadBalancer
`
	)

	tests := []struct {
		name               string
		chartValues        map[string]any
		additionalManifest string
		wantManagedCharts  []string
		wantErr            bool
	}{
		{
			name: "additional manifest chart config prevents duplicate generated config",
			chartValues: map[string]any{
				"rke2-traefik": map[string]any{},
				"rke2-coredns": map[string]any{"replicas": 2},
			},
			additionalManifest: traefikManifest,
			wantManagedCharts:  []string{"rke2-coredns"},
		},
		{
			name: "additional manifest in another namespace does not suppress generated config",
			chartValues: map[string]any{
				"rke2-traefik": map[string]any{},
			},
			additionalManifest: otherNamespaceManifest,
			wantManagedCharts:  []string{"rke2-traefik"},
		},
		{
			name: "invalid additional manifest does not suppress generated config or fail planning",
			chartValues: map[string]any{
				"rke2-traefik": map[string]any{},
			},
			additionalManifest: "not: [valid",
			wantManagedCharts:  []string{"rke2-traefik"},
		},
		{
			name: "no additional manifest generates chart configs",
			chartValues: map[string]any{
				"rke2-traefik": map[string]any{"service": map[string]any{"spec": map[string]any{"type": "LoadBalancer"}}},
			},
			wantManagedCharts: []string{"rke2-traefik"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			controlPlane := &rkev1.RKEControlPlane{
				ObjectMeta: metav1.ObjectMeta{Namespace: "fleet-default", Name: "test-cluster"},
				Spec: rkev1.RKEControlPlaneSpec{
					KubernetesVersion:     "v1.35.6+rke2r1",
					ManagementClusterName: "c-m-test",
					ClusterConfiguration: rkev1.ClusterConfiguration{
						ChartValues:        rkev1.GenericMap{Data: tt.chartValues},
						AdditionalManifest: tt.additionalManifest,
					},
				},
			}
			entry := &planEntry{
				Metadata: &plan.Metadata{
					Labels: map[string]string{capr.ControlPlaneRoleLabel: "true"},
				},
			}

			nodePlan, err := (&Planner{}).addChartConfigs(plan.NodePlan{}, controlPlane, entry)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)

			var managedFile *plan.File
			for i := range nodePlan.Files {
				if strings.HasSuffix(nodePlan.Files[i].Path, "/server/manifests/rancher/managed-chart-config.yaml") {
					managedFile = &nodePlan.Files[i]
					break
				}
			}
			if !assert.NotNil(t, managedFile, "managed chart config file should be in the node plan") {
				return
			}

			contents, err := base64.StdEncoding.DecodeString(managedFile.Content)
			assert.NoError(t, err)
			objects, err := wranglerYAML.ToObjects(bytes.NewReader(contents))
			if !assert.NoError(t, err) {
				return
			}

			var gotManagedCharts []string
			managedValues := map[string]map[string]any{}
			for _, obj := range objects {
				u, ok := obj.(*unstructured.Unstructured)
				if !ok {
					continue
				}
				gotManagedCharts = append(gotManagedCharts, u.GetName())
				valuesContent, _, _ := unstructured.NestedString(u.Object, "spec", "valuesContent")
				values := map[string]any{}
				if assert.NoError(t, json.Unmarshal([]byte(valuesContent), &values)) {
					managedValues[u.GetName()] = values
				}
			}
			assert.ElementsMatch(t, tt.wantManagedCharts, gotManagedCharts)

			for _, chart := range tt.wantManagedCharts {
				global, _, _ := unstructured.NestedMap(managedValues[chart], "global")
				cattle, _, _ := unstructured.NestedMap(global, "cattle")
				assert.Equal(t, "c-m-test", cattle["clusterId"], "chart %s should retain global.cattle.clusterId", chart)
			}

			// The additional manifest is still passed through to addons.yaml unchanged,
			// so the user's HelmChartConfig remains the single source for that chart.
			addons := (&Planner{}).getAddons(controlPlane)
			addonsContent, err := base64.StdEncoding.DecodeString(addons.Content)
			assert.NoError(t, err)
			assert.Equal(t, tt.additionalManifest, string(addonsContent))
		})
	}
}
