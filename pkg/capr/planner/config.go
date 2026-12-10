package planner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"net"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/pkg/errors"
	planv1alpha1 "github.com/rancher/rancher/pkg/plan/api/plan.cattle.io/v1alpha1"
	capi "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/rancher/norman/types/values"
	rkev1 "github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1"
	"github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1/plan"
	"github.com/rancher/rancher/pkg/capr"
	"github.com/rancher/rancher/pkg/controllers/management/secretmigrator"
	"github.com/rancher/rancher/pkg/data/management"
	"github.com/rancher/rancher/pkg/provisioningv2/image"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/wrangler/v3/pkg/data"
	"github.com/rancher/wrangler/v3/pkg/data/convert"
	corecontrollers "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
	"github.com/rancher/wrangler/v3/pkg/kv"
	"github.com/rancher/wrangler/v3/pkg/yaml"
	"github.com/sirupsen/logrus"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
)

// addEtcd mutates the given config map with etcd-specific configuration elements, and adds S3-related arguments and files if renderS3 is true.
func (p *Planner) addETCD(config map[string]any, controlPlane *rkev1.RKEControlPlane, entry *planEntry, renderS3 bool) (result []plan.File, _ error) {
	if !isEtcd(entry) || controlPlane.Spec.ETCD == nil {
		return nil, nil
	}

	if controlPlane.Spec.ETCD.DisableSnapshots {
		config["etcd-disable-snapshots"] = true
	}
	if controlPlane.Spec.ETCD.SnapshotRetention > 0 {
		config["etcd-snapshot-retention"] = controlPlane.Spec.ETCD.SnapshotRetention
	}
	if controlPlane.Spec.ETCD.SnapshotScheduleCron != "" {
		config["etcd-snapshot-schedule-cron"] = controlPlane.Spec.ETCD.SnapshotScheduleCron
	}

	if renderS3 {
		args, _, files, err := p.etcdS3Args.ToArgs(controlPlane.Spec.ETCD.S3, controlPlane, "etcd-", false)
		if err != nil {
			return nil, err
		}
		for _, arg := range args {
			k, v := kv.Split(arg, "=")
			k = strings.TrimPrefix(k, "--")
			if v == "" {
				config[k] = true
			} else {
				if k == "etcd-s3-retention" {
					i, err := strconv.Atoi(v)
					if err != nil {
						logrus.Warnf("Failed to convert etcd-s3-retention value %s to int: %v", v, err)
						continue
					}
					config[k] = i
				} else {
					config[k] = v
				}
			}
		}
		result = files
	}

	return
}

func addDefaults(config map[string]any, controlPlane *rkev1.RKEControlPlane) {
	if capr.GetRuntime(controlPlane.Spec.KubernetesVersion) == capr.RuntimeRKE2 {
		config["cni"] = "calico"
	}
}

func addUserConfig(config map[string]any, controlPlane *rkev1.RKEControlPlane, entry *planEntry) error {
	for k, v := range controlPlane.Spec.MachineGlobalConfig.Data {
		config[k] = v
	}

	for _, opts := range controlPlane.Spec.MachineSelectorConfig {
		sel, err := metav1.LabelSelectorAsSelector(opts.MachineLabelSelector)
		if err != nil {
			return err
		}
		if opts.MachineLabelSelector == nil || sel.Matches(labels.Set(entry.Machine.Labels)) {
			for k, v := range opts.Config.Data {
				config[k] = v
			}
		}
	}

	if err := filterConfigData(config, controlPlane, entry); err != nil {
		return err
	}

	// "data-dir" is explicitly not added to KDM for filtering because it is mapped to a field in the provisioning cluster
	// CRD. While technically possible to add feature gates and update KDM, there is nothing to be gained from such an
	// approach as the "data-dir" implementation will likely never change distro-side.
	if controlPlane.Spec.DataDirectories.K8sDistro != "" {
		config["data-dir"] = controlPlane.Spec.DataDirectories.K8sDistro
	}

	return nil
}

// addRoleConfig adds the role config to the passed in map, and returns the join server that the config was rendered for.
// It will return "-" as the join server if the entry is an init node (the init node should not join a server)
func addRoleConfig(config map[string]any, controlPlane *rkev1.RKEControlPlane, entry *planEntry, joinServer string) string {
	runtime := capr.GetRuntime(controlPlane.Spec.KubernetesVersion)
	if isInitNode(entry) {
		// If this node is the init node, it should not be joined to anything. Clear the joinServer URL.
		if runtime == capr.RuntimeK3S {
			config["cluster-init"] = true
		}
		joinServer = "-"
	} else if joinServer == "" {
		// If no join server was specified, use the join server annotation for the node.
		var ok bool
		joinServer, ok = entry.Metadata.Annotations[capr.JoinedToAnnotation]
		if !ok {
			return capr.JoinServerImplausible
		}
	}

	if joinServer != "" && joinServer != "-" {
		// it's very important that the joinServer param isn't used on the initNode. The init node is special
		// because it will be evaluated twice, first with joinServer = "" and then with joinServer == self.
		// If we use the joinServer param then we will get different nodePlan and cause issues.
		config["server"] = joinServer
	}

	if IsOnlyEtcd(entry) {
		config["disable-scheduler"] = true
		config["disable-apiserver"] = true
		config["disable-controller-manager"] = true
	} else if isOnlyControlPlane(entry) {
		config["disable-etcd"] = true
	}

	if pr, _ := image.GetPrivateRepoURLFromControlPlane(controlPlane); pr != "" && !isOnlyWorker(entry) {
		config["system-default-registry"] = pr
	}

	// If this is a control-plane node, then we need to set arguments/(and for RKE2, volume mounts) to allow probes
	// to run.
	if isControlPlane(entry) {
		logrus.Debug("addRoleConfig rendering arguments and mounts for kube-controller-manager")
		certDirArg, certDirMount := renderArgAndMount(config[KubeControllerManagerArg], config[KubeControllerManagerExtraMount], controlPlane, DefaultKubeControllerManagerDefaultSecurePort, DefaultKubeControllerManagerCertDir)
		config[KubeControllerManagerArg] = certDirArg
		if runtime == capr.RuntimeRKE2 {
			config[KubeControllerManagerExtraMount] = certDirMount
		}

		logrus.Debug("addRoleConfig rendering arguments and mounts for kube-scheduler")
		certDirArg, certDirMount = renderArgAndMount(config[KubeSchedulerArg], config[KubeSchedulerExtraMount], controlPlane, DefaultKubeSchedulerDefaultSecurePort, DefaultKubeSchedulerCertDir)
		config[KubeSchedulerArg] = certDirArg
		if runtime == capr.RuntimeRKE2 {
			config[KubeSchedulerExtraMount] = certDirMount
		}
	}

	if nodeName := entry.Metadata.Labels[capr.NodeNameLabel]; nodeName != "" {
		config["node-name"] = nodeName
	}
	return joinServer
}

// addRKE2Prime adds the "prime" server argument to the config map if the following conditions are met:
// 1. The cluster is RKE2 (not K3S)
// 2. The node is a server node (not worker-only)
// 3. The user has not already explicitly set "prime" in config
// 4. The KDM release data includes "prime" as a valid server arg for this version
// 5. The per-cluster annotation or global setting enables prime
func addRKE2Prime(config map[string]any, controlPlane *rkev1.RKEControlPlane, entry *planEntry) {
	// Only applies to RKE2 server nodes
	runtime := capr.GetRuntime(controlPlane.Spec.KubernetesVersion)
	if runtime != capr.RuntimeRKE2 || isOnlyWorker(entry) {
		return
	}

	// If user has already explicitly set "prime", respect their choice
	if _, exists := config["prime"]; exists {
		return
	}

	// Determine if prime should be enabled: annotation takes precedence over global setting.
	// An empty annotation value is treated the same as absent (fall through to global setting).
	primeEnabled := false
	if ann, ok := controlPlane.Annotations[capr.RKE2PrimeEnabledAnnotation]; ok && ann != "" {
		primeEnabled = strings.EqualFold(ann, "true")
	} else {
		primeEnabled = strings.EqualFold(settings.Rke2ProvisioningPrimeDefault.Get(), "true")
	}

	if !primeEnabled {
		return
	}

	// Verify this RKE2 version supports the prime arg via KDM release data
	release := capr.GetKDMReleaseData(context.TODO(), controlPlane)
	if release == nil {
		return
	}
	if _, supported := release.ServerArgs["prime"]; !supported {
		logrus.Debugf("RKE2 version %s does not support the prime server arg, skipping", controlPlane.Spec.KubernetesVersion)
		return
	}

	config["prime"] = true
}

func addLocalClusterAuthenticationEndpointConfig(config map[string]any, controlPlane *rkev1.RKEControlPlane, entry *planEntry) {
	if isOnlyWorker(entry) || !controlPlane.Spec.LocalClusterAuthEndpoint.Enabled {
		return
	}

	authFile := path.Join(capr.GetDistroDataDir(controlPlane), authnWebhookFileName)
	config["kube-apiserver-arg"] = append(convert.ToStringSlice(config["kube-apiserver-arg"]),
		fmt.Sprintf("authentication-token-webhook-config-file=%s", authFile))
}

func addLocalClusterAuthenticationEndpointFile(nodePlan plan.NodePlan, controlPlane *rkev1.RKEControlPlane, entry *planEntry) plan.NodePlan {
	if isOnlyWorker(entry) || !controlPlane.Spec.LocalClusterAuthEndpoint.Enabled {
		return nodePlan
	}

	loopbackAddress := capr.GetLoopbackAddress(controlPlane)
	authFile := path.Join(capr.GetDistroDataDir(controlPlane), authnWebhookFileName)
	nodePlan.Files = append(nodePlan.Files, plan.File{
		Content: base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf(AuthnWebhook, loopbackAddress))),
		Path:    authFile,
	})

	return nodePlan
}

func (p *Planner) addManifests(nodePlan plan.NodePlan, controlPlane *rkev1.RKEControlPlane, entry *planEntry) (plan.NodePlan, error) {
	bootstrapManifests, err := p.retrievalFunctions.GetBootstrapManifests(controlPlane)
	if err != nil {
		return nodePlan, err
	}

	if len(bootstrapManifests) > 0 {
		logrus.Debugf("[planner] adding pre-bootstrap manifests")
		nodePlan.Files = append(nodePlan.Files, bootstrapManifests...)
		return nodePlan, err
	}

	files, err := p.getControlPlaneManifests(controlPlane, entry)
	if err != nil {
		return nodePlan, err
	}
	nodePlan.Files = append(nodePlan.Files, files...)

	return nodePlan, nil
}

func isVSphereProvider(controlPlane *rkev1.RKEControlPlane, entry *planEntry) (bool, error) {
	data := map[string]any{}
	if err := addUserConfig(data, controlPlane, entry); err != nil {
		return false, err
	}
	return data["cloud-provider-name"] == "rancher-vsphere", nil
}

func addVSphereCharts(controlPlane *rkev1.RKEControlPlane, entry *planEntry) (map[string]any, error) {
	if isVSphere, err := isVSphereProvider(controlPlane, entry); err != nil {
		return nil, err
	} else if isVSphere && controlPlane.Spec.ChartValues.Data["rancher-vsphere-csi"] == nil {
		// ensure we have this chart config so that the global.cattle.clusterId is set
		newData := controlPlane.Spec.ChartValues.DeepCopy()
		if newData.Data == nil {
			newData.Data = map[string]any{}
		}
		newData.Data["rancher-vsphere-csi"] = map[string]any{}
		return newData.Data, nil
	}

	return controlPlane.Spec.ChartValues.Data, nil
}

type helmChartConfig struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec helmChartConfigSpec `json:"spec,omitempty"`
}

type helmChartConfigSpec struct {
	ValuesContent string `json:"valuesContent,omitempty"`
	FailurePolicy string `json:"failurePolicy,omitempty"`
}

func (h *helmChartConfig) DeepCopyObject() runtime.Object {
	panic("unsupported")
}

// defaultChartFailurePolicy returns the failure policy configured on the
// distro's bundled HelmCharts. RKE2 and K3s started setting failurePolicy to
// retry after rolling it out to maintained release branches; older releases
// rely on the HelmChartConfig CRD default of reinstall. Returning an empty
// policy leaves the field unset for those older releases so their behavior
// does not change.
func defaultChartFailurePolicy(controlPlane *rkev1.RKEControlPlane) string {
	version, err := semver.NewVersion(strings.TrimPrefix(controlPlane.Spec.KubernetesVersion, "v"))
	if err != nil {
		return ""
	}

	switch {
	case version.Major() > 1:
		return "retry"
	case version.Major() < 1:
		return ""
	case version.Minor() > 36:
		return "retry"
	case version.Minor() == 34 && version.Patch() >= 10:
		return "retry"
	case version.Minor() == 35 && version.Patch() >= 7:
		return "retry"
	case version.Minor() == 36 && version.Patch() >= 3:
		return "retry"
	default:
		return ""
	}
}

func (p *Planner) addChartConfigs(nodePlan plan.NodePlan, controlPlane *rkev1.RKEControlPlane, entry *planEntry) (plan.NodePlan, error) {
	if isOnlyWorker(entry) {
		return nodePlan, nil
	}

	chartValues, err := addVSphereCharts(controlPlane, entry)
	if err != nil {
		return nodePlan, err
	}

	chartNames := map[string]any{}
	for chart := range chartValues {
		chartNames[chart] = nil
	}
	for chart := range controlPlane.Spec.ChartConfigs {
		chartNames[chart] = nil
	}

	defaultFailurePolicy := defaultChartFailurePolicy(controlPlane)
	var chartConfigs []runtime.Object
	for _, chart := range capr.SortedKeys(chartNames) {
		failurePolicy := defaultFailurePolicy
		if chartConfig, ok := controlPlane.Spec.ChartConfigs[chart]; ok && chartConfig.FailurePolicy != "" {
			failurePolicy = chartConfig.FailurePolicy
		}

		var valuesContent string
		if chartValue, ok := chartValues[chart]; ok {
			valuesMap := convert.ToMapInterface(chartValue)
			if valuesMap == nil {
				valuesMap = map[string]any{}
			}
			data.PutValue(valuesMap, controlPlane.Spec.ManagementClusterName, "global", "cattle", "clusterId")

			data, err := json.Marshal(valuesMap)
			if err != nil {
				return plan.NodePlan{}, err
			}
			valuesContent = string(data)
		}

		chartConfigs = append(chartConfigs, &helmChartConfig{
			TypeMeta: metav1.TypeMeta{
				Kind:       "HelmChartConfig",
				APIVersion: "helm.cattle.io/v1",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:      chart,
				Namespace: "kube-system",
			},
			Spec: helmChartConfigSpec{
				ValuesContent: valuesContent,
				FailurePolicy: failurePolicy,
			},
		})
	}
	contents, err := yaml.ToBytes(chartConfigs)
	if err != nil {
		return plan.NodePlan{}, err
	}

	nodePlan.Files = append(nodePlan.Files, plan.File{
		Content: base64.StdEncoding.EncodeToString(contents),
		Path:    path.Join(capr.GetDistroDataDir(controlPlane), "server/manifests/rancher/managed-chart-config.yaml"),
		Dynamic: true,
	})

	return nodePlan, nil
}

func addOtherFiles(nodePlan plan.NodePlan, controlPlane *rkev1.RKEControlPlane, entry *planEntry) (plan.NodePlan, error) {
	nodePlan = addLocalClusterAuthenticationEndpointFile(nodePlan, controlPlane, entry)
	return nodePlan, nil
}

func restartStamp(nodePlan plan.NodePlan, controlPlane *rkev1.RKEControlPlane, image string) string {
	restartStamp := sha256.New()
	restartStamp.Write([]byte(strconv.Itoa(controlPlane.Spec.ProvisionGeneration)))
	restartStamp.Write([]byte(image))
	for _, file := range nodePlan.Files {
		if file.Dynamic {
			continue
		}
		restartStamp.Write([]byte(file.Path))
		restartStamp.Write([]byte(file.Content))
	}
	restartStamp.Write([]byte(strconv.FormatInt(controlPlane.Status.ConfigGeneration, 10)))
	return hex.EncodeToString(restartStamp.Sum(nil))
}

func drainHash(nodePlan plan.NodePlan, controlPlane *rkev1.RKEControlPlane, image string) string {
	h := sha256.New()
	h.Write([]byte(strconv.Itoa(controlPlane.Spec.ProvisionGeneration)))
	h.Write([]byte(image))
	for _, file := range nodePlan.Files {
		if file.Dynamic {
			continue
		}
		h.Write([]byte(file.Path))
		if file.DrainHashFunc != nil {
			_ = file.DrainHashFunc(h)
		} else {
			h.Write([]byte(file.Content))
		}
	}
	h.Write([]byte(strconv.FormatInt(controlPlane.Status.ConfigGeneration, 10)))
	return hex.EncodeToString(h.Sum(nil))
}

func addToken(config map[string]any, entry *planEntry, tokensSecret plan.Secret) {
	if tokensSecret.ServerToken == "" {
		return
	}
	if isOnlyWorker(entry) {
		config["token"] = tokensSecret.AgentToken
	} else {
		config["token"] = tokensSecret.ServerToken
		config["agent-token"] = tokensSecret.AgentToken
	}
}

func addAddresses(secrets corecontrollers.SecretCache, config map[string]any, entry *planEntry) error {
	info, err := getMachineNetworkInfo(secrets, entry)
	if err != nil {
		return err
	}

	updateConfigWithAddresses(config, info)
	updateConfigWithAdvertiseAddresses(config, info)
	return nil
}

// machineNetworkInfo contains all addresses and driver details needed to update a node's configuration.
type machineNetworkInfo struct {
	InternalAddresses []string
	ExternalAddresses []string
	IPv6Address       string
	DriverName        string
	Entry             *planEntry
}

// getMachineNetworkInfo retrieves IP address information and the driver name for a given machine entry.
// It first checks annotations, if needed fetches the machine state secret to extract addresses from the driver config.
func getMachineNetworkInfo(secrets corecontrollers.SecretCache, entry *planEntry) (*machineNetworkInfo, error) {
	info := &machineNetworkInfo{}
	info.Entry = entry
	if ips := entry.Metadata.Annotations[capr.InternalAddressAnnotation]; ips != "" {
		for _, ip := range strings.Split(ips, ",") {
			if ip = strings.TrimSpace(ip); ip != "" {
				info.InternalAddresses = append(info.InternalAddresses, ip)
			}
		}
	}
	if ips := entry.Metadata.Annotations[capr.AddressAnnotation]; ips != "" {
		for _, ip := range strings.Split(ips, ",") {
			if ip = strings.TrimSpace(ip); ip != "" {
				info.ExternalAddresses = append(info.ExternalAddresses, ip)
			}
		}
	}

	internalProvided := len(info.InternalAddresses) > 0
	externalProvided := len(info.ExternalAddresses) > 0

	// Skip secret lookup for custom nodes or when both addresses are already provided
	if entry.Machine.Spec.InfrastructureRef.APIGroup != capr.RKEMachineAPIGroup || (internalProvided && externalProvided) {
		return info, nil
	}

	secret, err := secrets.Get(entry.Machine.Namespace, capr.MachineStateSecretName(entry.Machine.Spec.InfrastructureRef.Name))
	if apierrors.IsNotFound(err) || (secret != nil && len(secret.Data["extractedConfig"]) == 0) {
		return nil, errIgnore(fmt.Sprintf("waiting for machine %s/%s driver config to be saved", entry.Machine.Namespace, entry.Machine.Name))
	} else if err != nil {
		return nil, fmt.Errorf("error getting machine state secret for machine %s/%s: %w", entry.Machine.Namespace, entry.Machine.Name, err)
	}

	if secret == nil {
		return nil, fmt.Errorf("machine state secret for machine %s/%s not found", entry.Machine.Namespace, entry.Machine.Name)
	}

	driverConfig, err := extractConfigJSON(base64.StdEncoding.EncodeToString(secret.Data["extractedConfig"]))
	if err != nil {
		return nil, fmt.Errorf("error getting machine state JSON for machine %s/%s: %w", entry.Machine.Namespace, entry.Machine.Name, err)
	}
	if len(driverConfig) == 0 {
		return nil, fmt.Errorf("machine state JSON is empty for %s/%s", entry.Machine.Namespace, entry.Machine.Name)
	}

	if !externalProvided {
		if ip := convert.ToString(values.GetValueN(driverConfig, "Driver", "IPAddress")); ip != "" {
			info.ExternalAddresses = []string{ip}
		}
	}
	if !internalProvided {
		if ip := convert.ToString(values.GetValueN(driverConfig, "Driver", "PrivateIPAddress")); ip != "" {
			info.InternalAddresses = []string{ip}
		}
	}
	info.IPv6Address = convert.ToString(values.GetValueN(driverConfig, "Driver", "IPv6Address"))
	info.DriverName = convert.ToString(values.GetValueN(driverConfig, "DriverName"))

	return info, nil
}

// updateConfigWithAddresses mutates the node configuration map based on the provided network information.
func updateConfigWithAddresses(config map[string]any, info *machineNetworkInfo) {
	nodeIPs := convert.ToStringSlice(config["node-ip"])
	var toAdd []string
	primaryNodeIPFamily := primaryAddressFamily(config)

	switch info.DriverName {
	case management.PodDriver:
		// Skip setting IP due to a bug in the pod node driver, which assigns the IPAddress
		// from the first pod in the namespace instead of the intended target pod.
		// RKE2/k3s can detect the correct node IP when it is not set.
		return

	case management.DigitalOceandriver:
		// The public IPv4 address cannot be disabled. Therefore, if --private-network is not enabled, the public IPv4
		// address needs to be set to the node-ip to maintain alignment with cluster-cidr and server-cidr in dual-stack mode.
		// This also implies that an IPv6-only DO node driver cluster is not possible.
		toAdd = info.InternalAddresses
		if len(toAdd) == 0 {
			toAdd = info.ExternalAddresses
		}

	default:
		// Always include the internal node IPs when they are available.
		toAdd = info.InternalAddresses
	}

	if len(toAdd) > 0 {
		for _, ip := range toAdd {
			if ip != "" && !slices.Contains(nodeIPs, ip) {
				nodeIPs = append(nodeIPs, ip)
			}
		}
	}

	if info.IPv6Address != "" && !slices.Contains(nodeIPs, info.IPv6Address) {
		nodeIPs = append(nodeIPs, info.IPv6Address)
	}
	nodeIPs = reorderAddressesByFamily(nodeIPs, primaryNodeIPFamily)
	config["node-ip"] = nodeIPs

	// If a cloud provider is configured, it will manage the external IP.
	// If node-ip is not set, then do not set node-external-ip.
	if convert.ToString(config["cloud-provider-name"]) == "" && len(nodeIPs) > 0 {
		nodeExternalIPs := convert.ToStringSlice(config["node-external-ip"])
		for _, ip := range info.ExternalAddresses {
			// Assign node public IPs to node-external-ip if it has not already been assigned to node-ip.
			if ip == "" || slices.Contains(nodeExternalIPs, ip) || slices.Contains(nodeIPs, ip) {
				continue
			}

			parsedIP := net.ParseIP(ip)
			// Never allow IPv6 link-local addresses (fe80::/10) as node-external-ip
			if parsedIP != nil && parsedIP.IsLinkLocalUnicast() {
				continue
			}

			nodeExternalIPs = append(nodeExternalIPs, ip)
		}
		nodeExternalIPs = reorderAddressesByFamily(nodeExternalIPs, primaryNodeIPFamily)
		config["node-external-ip"] = nodeExternalIPs
	}
}

// primaryAddressFamily inspects the "service-cidr" key in the provided config map and returns the IP address
// family (4 or 6) of the first non-empty CIDR found;
// returns 0 if "service-cidr" is absent, empty, or if the first non-empty CIDR is not a valid network address.
// The service-cidr value should be a comma-separated string.
func primaryAddressFamily(config map[string]any) int {
	for _, serviceCIDRValue := range convert.ToStringSlice(config["service-cidr"]) {
		for _, serviceCIDR := range strings.Split(serviceCIDRValue, ",") {
			serviceCIDR = strings.TrimSpace(serviceCIDR)
			if serviceCIDR == "" {
				continue
			}
			_, parsedCIDR, err := net.ParseCIDR(serviceCIDR)
			if err != nil {
				return 0
			}
			if parsedCIDR.IP.To4() != nil {
				return 4
			}
			return 6
		}
	}
	return 0
}

// reorderAddressesByFamily reorders the provided address slice so that addresses belonging to the primary IP family
// (4 for IPv4, 6 for IPv6) are placed first, followed by addresses of the other IP family, and finally any values
// that cannot be parsed as IP addresses (e.g. interface names). The relative order within each group is preserved.
// The slice is returned unchanged when it contains fewer than two elements or when primaryFamily is 0.
func reorderAddressesByFamily(addresses []string, primaryFamily int) []string {
	if len(addresses) < 2 || primaryFamily == 0 {
		return addresses
	}

	primary := make([]string, 0, len(addresses))
	other := make([]string, 0, len(addresses))
	nonIP := make([]string, 0, len(addresses))

	for _, address := range addresses {
		parsedIP := net.ParseIP(address)
		if parsedIP == nil {
			nonIP = append(nonIP, address)
			continue
		}

		if primaryFamily == 4 && parsedIP.To4() != nil {
			primary = append(primary, address)
			continue
		}
		if primaryFamily == 6 && parsedIP.To4() == nil {
			primary = append(primary, address)
			continue
		}

		other = append(other, address)
	}

	return append(append(primary, other...), nonIP...)
}

// updateConfigWithAdvertiseAddresses sets advertise-address and tls-san in the config
// for non-worker nodes when the configured node-ip and node-external-ip values differ.
// It reads node-ip and node-external-ip from the config (already ordered by preferred IP family)
// and uses the first node-ip value as the advertise-address.
func updateConfigWithAdvertiseAddresses(config map[string]any, info *machineNetworkInfo) {
	nodeIPs := convert.ToStringSlice(config["node-ip"])
	nodeExternalIPs := convert.ToStringSlice(config["node-external-ip"])
	if isOnlyWorker(info.Entry) || len(nodeIPs) == 0 || len(nodeExternalIPs) == 0 {
		return
	}
	internalAddresses := slices.Clone(nodeIPs)
	externalAddresses := slices.Clone(nodeExternalIPs)
	slices.Sort(internalAddresses)
	slices.Sort(externalAddresses)
	if !slices.Equal(internalAddresses, externalAddresses) {
		config["advertise-address"] = nodeIPs[0]

		tlsSan := convert.ToStringSlice(config["tls-san"])
		for _, ip := range nodeExternalIPs {
			if !slices.Contains(tlsSan, ip) {
				tlsSan = append(tlsSan, ip)
			}
		}
		config["tls-san"] = tlsSan
	}
}

// shouldEmbedLifecycleLabels reports whether the plan.cattle.io/* labels should go into node-label.
// Changing node-label restarts rke2 (#58320), so embed only when rke2 restarts anyway (first boot,
// version upgrade) or the labels are already there (latch); otherwise the controller adds them.
func shouldEmbedLifecycleLabels(controlPlane *rkev1.RKEControlPlane, entry *planEntry) (bool, error) {
	// First boot: no applied plan yet.
	if entry.Plan == nil || entry.Plan.AppliedPlan == nil {
		return true, nil
	}
	// Version upgrade: rke2 restarts anyway.
	if !kubeletVersionUpToDate(controlPlane, entry.Machine) {
		return true, nil
	}
	// Latch: keep labels already in the applied plan, so node-label never changes once they are set.
	return appliedPlanHasLifecycleLabels(controlPlane, entry)
}

// appliedPlanHasLifecycleLabels reports whether the applied config.yaml already has one of the
// internal lifecycle labels in node-label. Decode errors are returned so a corrupt file fails the
// plan instead of dropping labels.
func appliedPlanHasLifecycleLabels(controlPlane *rkev1.RKEControlPlane, entry *planEntry) (bool, error) {
	configPath := fmt.Sprintf(ConfigYamlFileName, capr.GetRuntime(controlPlane.Spec.KubernetesVersion))
	for _, f := range entry.Plan.AppliedPlan.Files {
		if f.Path != configPath {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(f.Content)
		if err != nil {
			return false, fmt.Errorf("decoding applied %s: %w", configPath, err)
		}
		cfg := map[string]any{}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return false, fmt.Errorf("unmarshalling applied %s: %w", configPath, err)
		}
		for _, l := range convert.ToStringSlice(cfg["node-label"]) {
			if isInternalLifecycleNodeLabel(l) {
				return true, nil
			}
		}
	}
	return false, nil
}

// isInternalLifecycleNodeLabel reports whether a "key=value" node-label entry is one of the six
// internal plan.cattle.io/* lifecycle labels. It matches the exact keys rather than the
// plan.cattle.io/ prefix, so a user-supplied label under that prefix does not arm the latch (#58851).
func isInternalLifecycleNodeLabel(nodeLabel string) bool {
	key, _, _ := strings.Cut(nodeLabel, "=")
	switch key {
	case planv1alpha1.ClusterLifecycleGroupLabel,
		planv1alpha1.ClusterLifecycleKindLabel,
		planv1alpha1.ClusterLifecycleNameLabel,
		planv1alpha1.MachineLifecycleGroupLabel,
		planv1alpha1.MachineLifecycleKindLabel,
		planv1alpha1.MachineLifecycleNameLabel:
		return true
	}
	return false
}

func addLabels(config map[string]any, controlPlane *rkev1.RKEControlPlane, cluster *capi.Cluster, entry *planEntry) error {
	var labels []string
	if data := entry.Metadata.Annotations[capr.LabelsAnnotation]; data != "" {
		labelMap := map[string]string{}
		if err := json.Unmarshal([]byte(data), &labelMap); err != nil {
			return err
		}
		for k, v := range labelMap {
			labels = append(labels, fmt.Sprintf("%s=%s", k, v))
		}
	}

	labels = append(labels, capr.MachineUIDLabel+"="+string(entry.Machine.UID))

	// Embed in node-label only when it won't cost an extra rke2 restart; otherwise the machinerole
	// controller syncs them onto the Node (#58320).
	embed, err := shouldEmbedLifecycleLabels(controlPlane, entry)
	if err != nil {
		return err
	}
	if embed {
		lifecycleLabels, err := planv1alpha1.ObjToClusterLifecycleLabels(cluster)
		if err != nil {
			return err
		}
		for k, v := range lifecycleLabels {
			labels = append(labels, fmt.Sprintf("%s=%s", k, v))
		}

		lifecycleLabels, err = planv1alpha1.ObjToMachineLifecycleLabels(entry.Machine)
		if err != nil {
			return err
		}
		for k, v := range lifecycleLabels {
			labels = append(labels, fmt.Sprintf("%s=%s", k, v))
		}
	}

	sort.Strings(labels)
	if len(labels) > 0 {
		config["node-label"] = labels
	}
	return nil
}

func addTaints(config map[string]any, entry *planEntry, cp *rkev1.RKEControlPlane) error {
	var (
		taintString []string
	)

	taints, err := getTaints(entry, cp)
	if err != nil {
		return err
	}

	for _, taint := range taints {
		if taint.Key != "" {
			taintString = append(taintString, taint.ToString())
		}
	}

	sort.Strings(taintString)
	config["node-taint"] = taintString

	return nil
}

// retrieveClusterAuthorizedSecret accepts a secret and a cluster name, and checks if a cluster is authorized to use the secret
// by looking at the 'v2prov-secret-authorized-for-cluster' annotation and determining if it is equal to the cluster name.
// if the cluster is authorized to use the secret, the contents of the 'credential' key are returned as a byte slice
func retrieveClusterAuthorizedSecret(secret *v1.Secret, clusterName string) ([]byte, error) {
	authorized := clusterObjectNameAuthorized(secret, secretmigrator.AuthorizedSecretAnnotation, clusterName)
	if !authorized {
		return nil, fmt.Errorf("the secret 'secret://%s:%s' provided within the cloud-provider-config does not belong to cluster '%s'", secret.Namespace, secret.Name, clusterName)
	}

	secretContent, configFound := secret.Data["credential"]
	if !configFound {
		return nil, fmt.Errorf("the cloud-provider-config specified a secret, but no config could be found within the secret 'secret://%s:%s'", secret.Namespace, secret.Name)
	}
	return secretContent, nil
}

// clusterObjectNameAuthorized reports whether clusterName appears in the object's
// comma-separated list of names under the specified annotation.
func clusterObjectNameAuthorized(obj runtime.Object, annotation, clusterName string) bool {
	if obj == nil || annotation == "" || clusterName == "" {
		return false
	}
	copiedObj := obj.DeepCopyObject()
	if objMeta, err := meta.Accessor(copiedObj); err == nil && objMeta != nil {
		return capr.ClusterAuthorizedForSecret(objMeta.GetAnnotations()[annotation], clusterName)
	}
	return false
}

// clusterObjectLabelSelectorAuthorized reports whether the object's selector
// annotation matches clusterLabels. A present empty selector matches every label
// set; an invalid selector matches nothing.
func clusterObjectLabelSelectorAuthorized(obj metav1.Object, clusterLabels map[string]string) bool {
	value, ok := obj.GetAnnotations()[capr.AuthorizedObjectSelectorAnnotation]
	if !ok {
		// labels.Parse("") matches everything, but an absent annotation authorizes nothing.
		return false
	}

	selector, err := labels.Parse(value)
	if err != nil {
		logrus.Debugf("invalid cluster selector on %s/%s: %v",
			obj.GetNamespace(), obj.GetName(), err)
		return false
	}

	return selector.Matches(labels.Set(clusterLabels))
}

func checkForSecretFormat(secretFieldName, configValue string) (bool, string, string, error) {
	if strings.HasPrefix(configValue, "secret://") {
		configValue = strings.ReplaceAll(configValue, "secret://", "")
		namespaceAndName := strings.Split(configValue, ":")
		if len(namespaceAndName) != 2 || namespaceAndName[0] == "" || namespaceAndName[1] == "" {
			return true, "", "", fmt.Errorf("provided value for %s secret is malformed, must be of the format secret://namespace:name", secretFieldName)
		}
		return true, namespaceAndName[0], namespaceAndName[1], nil
	}
	return false, "", "", nil
}

// configFile renders the full path to a config file based on the passed in filename and controlPlane
// If the desired filename does not have a defined path template in the `filePaths` map, the function will fall back
// to rendering a filepath based on `%s/etc/config-files/%s` where the first %s is the data-dir and
// second %s is the filename.
func configFile(controlPlane *rkev1.RKEControlPlane, filename string) string {
	if path := filePaths[filename]; path != "" {
		if strings.Contains(path, "%s") {
			return fmt.Sprintf(path, capr.GetRuntime(controlPlane.Spec.KubernetesVersion))
		}
		return path
	}
	return path.Join(capr.GetDistroDataDir(controlPlane), "etc/config-files", filename)
}

// machineSelectorFileAuthorized checks whether the object's annotations allow
// the control plane's cluster by name or by its provisioning Cluster labels.
// It returns an error if the required object metadata or Cluster lookup fails.
func (p *Planner) machineSelectorFileAuthorized(
	obj runtime.Object, controlPlane *rkev1.RKEControlPlane,
) (bool, error) {
	if clusterObjectNameAuthorized(obj, capr.AuthorizedObjectAnnotation, controlPlane.Name) {
		return true, nil
	}

	objectMeta, err := meta.Accessor(obj)
	if err != nil {
		return false, err
	}
	if _, ok := objectMeta.GetAnnotations()[capr.AuthorizedObjectSelectorAnnotation]; !ok {
		return false, nil
	}

	cluster, err := p.rancherClusterCache.Get(controlPlane.Namespace, controlPlane.Name)
	if err != nil {
		return false, fmt.Errorf("error retrieving cluster %s/%s while rendering files: %w",
			controlPlane.Namespace, controlPlane.Name, err)
	}
	return clusterObjectLabelSelectorAuthorized(objectMeta, cluster.GetLabels()), nil
}

func (p *Planner) renderFiles(controlPlane *rkev1.RKEControlPlane, entry *planEntry) ([]plan.File, error) {
	var files []plan.File
	for _, msf := range controlPlane.Spec.MachineSelectorFiles {
		sel, err := metav1.LabelSelectorAsSelector(msf.MachineLabelSelector)
		if err != nil {
			return files, err
		}
		if msf.MachineLabelSelector != nil && !sel.Matches(labels.Set(entry.Machine.Labels)) {
			continue
		}
		for _, fs := range msf.FileSources {
			if fs.Secret.Name != "" && fs.ConfigMap.Name != "" {
				return files, fmt.Errorf("secret %s/%s and configmap %s/%s cannot both be defined at the same time for files, use separate entries", controlPlane.Namespace, fs.Secret.Name, controlPlane.Namespace, fs.ConfigMap.Name)
			}
			if fs.Secret.Name != "" {
				// retrieve secret and auth then use contents
				secret, err := p.secretCache.Get(controlPlane.Namespace, fs.Secret.Name)
				if err != nil {
					return files, fmt.Errorf("error retrieving secret %s/%s while rendering files: %v", controlPlane.Namespace, fs.Secret.Name, err)
				}

				authorized, err := p.machineSelectorFileAuthorized(secret, controlPlane)
				if err != nil {
					return files, fmt.Errorf("error checking authorization for secret %s/%s: %v", controlPlane.Namespace, fs.Secret.Name, err)
				}

				if authorized {
					for _, v := range fs.Secret.Items {
						file := plan.File{
							Path:    v.Path,
							Content: base64.StdEncoding.EncodeToString(secret.Data[v.Key]),
							Dynamic: v.Dynamic,
						}
						hash := sha256.Sum256(secret.Data[v.Key])
						if v.Hash != "" && v.Hash != base64.StdEncoding.EncodeToString(hash[:]) {
							return files, fmt.Errorf("secret %s does not contain the expected content", secret.Name)
						}
						if v.Permissions != "" {
							file.Permissions = v.Permissions
						} else if fs.Secret.DefaultPermissions != "" {
							file.Permissions = fs.Secret.DefaultPermissions
						}
						files = append(files, file)
					}
				} else {
					return files, fmt.Errorf("error rendering files: cluster %s/%s was not authorized to access secret %s/%s", controlPlane.Namespace, controlPlane.Name, controlPlane.Namespace, fs.Secret.Name)
				}
			}
			if fs.ConfigMap.Name != "" {
				configmap, err := p.configMapCache.Get(controlPlane.Namespace, fs.ConfigMap.Name)
				if err != nil {
					return files, fmt.Errorf("error retrieving configmap %s/%s while rendering files: %v", controlPlane.Namespace, fs.ConfigMap.Name, err)
				}

				authorized, err := p.machineSelectorFileAuthorized(configmap, controlPlane)
				if err != nil {
					return files, fmt.Errorf("error checking authorization for configmap %s/%s: %v", controlPlane.Namespace, fs.ConfigMap.Name, err)
				}

				// retrieve configmap and use contents
				if authorized {
					for _, v := range fs.ConfigMap.Items {
						file := plan.File{
							Path:    v.Path,
							Content: base64.StdEncoding.EncodeToString([]byte(configmap.Data[v.Key])),
							Dynamic: v.Dynamic,
						}
						hash := sha256.Sum256([]byte(configmap.Data[v.Key]))
						if v.Hash != "" && v.Hash != base64.StdEncoding.EncodeToString(hash[:]) {
							return files, fmt.Errorf("configmap %s does not contain the expected content", configmap.Name)
						}
						if v.Permissions != "" {
							file.Permissions = v.Permissions
						} else if fs.ConfigMap.DefaultPermissions != "" {
							file.Permissions = fs.ConfigMap.DefaultPermissions
						}
						files = append(files, file)
					}
				} else {
					return files, fmt.Errorf("error rendering files: cluster %s/%s was not authorized to access configmap %s/%s", controlPlane.Namespace, controlPlane.Name, controlPlane.Namespace, fs.ConfigMap.Name)
				}
			}
		}
	}
	return files, nil
}

// addConfigFile will render the distribution configuration file and add it to the nodePlan. It also renders files that
// are referenced in the distribution configuration file (for example, ACE and the cloud-provider). It returns the updated
// NodePlan, the config that was rendered in a map, the joined server, and an error if one exists.
// NOTE: the joined server can be "-" if the config file is being added for the init node.
func (p *Planner) addConfigFile(nodePlan plan.NodePlan, controlPlane *rkev1.RKEControlPlane, cluster *capi.Cluster, entry *planEntry, tokensSecret plan.Secret,
	joinServer string, reg registries, renderS3 bool) (plan.NodePlan, map[string]any, string, error) {
	config := map[string]any{}

	addDefaults(config, controlPlane)

	// Must call addUserConfig first because it will filter out non-kdm data
	if err := addUserConfig(config, controlPlane, entry); err != nil {
		return nodePlan, config, "", err
	}

	files, err := p.addETCD(config, controlPlane, entry, renderS3)
	if err != nil {
		return nodePlan, config, "", err
	}
	nodePlan.Files = append(nodePlan.Files, files...)

	joinedServer := addRoleConfig(config, controlPlane, entry, joinServer)
	if joinedServer == capr.JoinServerImplausible {
		return nodePlan, config, "", fmt.Errorf("implausible joined server for entry")
	}

	addRKE2Prime(config, controlPlane, entry)
	addLocalClusterAuthenticationEndpointConfig(config, controlPlane, entry)
	addToken(config, entry, tokensSecret)

	if err := addAddresses(p.secretCache, config, entry); err != nil {
		return nodePlan, config, joinedServer, err
	}
	if err := addLabels(config, controlPlane, cluster, entry); err != nil {
		return nodePlan, config, joinedServer, err
	}
	if err := addTaints(config, entry, controlPlane); err != nil {
		return nodePlan, config, joinedServer, err
	}

	for _, fileParam := range fileParams {
		var content any
		if fileParam == privateRegistryArg {
			content = string(reg.registriesFileRaw)
		} else {
			var ok bool
			content, ok = config[fileParam]
			if !ok {
				continue
			}
		}

		if fileParam == cloudProviderConfigArg {
			isSecretFormat, namespace, name, err := checkForSecretFormat(cloudProviderConfigArg, convert.ToString(content))
			if err != nil {
				// provided secret for cloud-provider-config does not follow the format of
				// secret://namespace:name
				return nodePlan, config, joinedServer, err
			}
			if isSecretFormat {
				secret, err := p.secretCache.Get(namespace, name)
				if err != nil {
					return nodePlan, config, joinedServer, err
				}

				secretContent, err := retrieveClusterAuthorizedSecret(secret, controlPlane.Name)
				if err != nil {
					return nodePlan, config, joinedServer, err
				}

				filePath := configFile(controlPlane, fileParam)
				config[fileParam] = filePath
				nodePlan.Files = append(nodePlan.Files, plan.File{
					Content: base64.StdEncoding.EncodeToString(secretContent),
					Path:    filePath,
				})
				continue
			}
		}

		filePath := configFile(controlPlane, fileParam)
		config[fileParam] = filePath

		nodePlan.Files = append(nodePlan.Files, plan.File{
			Content: base64.StdEncoding.EncodeToString([]byte(convert.ToString(content))),
			Path:    filePath,
		})
	}

	files, err = p.renderFiles(controlPlane, entry)
	if err != nil {
		return nodePlan, config, joinedServer, err
	}

	nodePlan.Files = append(nodePlan.Files, files...)

	PruneEmpty(config)

	configData, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return nodePlan, config, joinedServer, err
	}

	nodePlan.Files = append(nodePlan.Files, plan.File{
		Content: base64.StdEncoding.EncodeToString(configData),
		Path:    fmt.Sprintf(ConfigYamlFileName, capr.GetRuntime(controlPlane.Spec.KubernetesVersion)),
		DrainHashFunc: func(h hash.Hash) error {
			filtered := filterDrainData(config)
			filteredData, err := json.MarshalIndent(filtered, "", "  ")
			if err != nil {
				return err
			}
			_, err = h.Write(filteredData)
			return err
		},
	})

	return nodePlan, config, joinedServer, nil
}

func extractConfigJSON(extractedConfig string) (map[string]any, error) {
	result := map[string]any{}

	configBytes, err := base64.StdEncoding.DecodeString(extractedConfig)
	if err != nil {
		return nil, fmt.Errorf("error reinitializing config (base64.DecodeString): %v", err)
	}

	gzipReader, err := gzip.NewReader(bytes.NewReader(configBytes))
	if err != nil {
		return nil, err
	}
	tarReader := tar.NewReader(gzipReader)

	for {
		header, err := tarReader.Next()
		if err != nil {
			if err == io.EOF {
				return result, nil
			}
			return nil, fmt.Errorf("error reinitializing config (tarRead.Next): %v", err)
		}

		info := header.FileInfo()
		if info.IsDir() {
			continue
		}

		filename := header.Name
		if strings.Contains(filename, "/machines/") && strings.HasSuffix(filename, "/config.json") {
			buf := &bytes.Buffer{}
			_, err = io.Copy(buf, tarReader)
			if err != nil {
				return nil, fmt.Errorf("error reinitializing config (Copy): %v", err)
			}

			if err := json.Unmarshal(buf.Bytes(), &result); err != nil {
				return nil, errors.Wrap(err, "failed to read config.json")
			}
		}
	}
}
