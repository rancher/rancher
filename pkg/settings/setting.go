// Package settings is used to access various server settings
package settings

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	authsettings "github.com/rancher/rancher/pkg/auth/settings"
	"github.com/rancher/rancher/pkg/buildconfig"
	fleetconst "github.com/rancher/rancher/pkg/fleet"
	steveui "github.com/rancher/steve/pkg/ui"
	"github.com/sirupsen/logrus"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

const (
	RancherVersionDev                 = "2.17.99"
	DefaultMaxUIPluginFileSizeInBytes = 30 * 1024 * 1024 // 30MB
	AgentTLSModeStrict                = "strict"
	AgentTLSModeSystemStore           = "system-store"
)

var (
	releasePattern = regexp.MustCompile("^v[0-9]")
	settings       = map[string]Setting{}
	provider       Provider
	InjectDefaults string

	systemNamespaces = []string{
		"kube-system",
		"kube-public",
		"cattle-system",
		"cattle-alerting",
		"cattle-logging",
		"cattle-prometheus",
		"ingress-nginx",
		"cattle-global-data",
		"cattle-istio",
		"kube-node-lease",
		"cert-manager",
		"cattle-global-nt",
		"security-scan",
		"cattle-fleet-system",
		"cattle-fleet-local-system",
		"calico-system",
		"tigera-operator",
		"cattle-impersonation-system",
		"rancher-operator-system",
		"cattle-csp-adapter-system",
		"calico-apiserver",
		"cattle-elemental-system",
		"cattle-scc-system",
		"cattle-telemetry-system",
		"cattle-local-user-passwords",
		"cattle-tokens",
		"cattle-oidc-codes",
		"cattle-oidc-client-secrets",
		"cattle-turtles-system",
		"cattle-capi-system",
	}

	AgentImage                          = NewSetting("agent-image", "rancher/rancher-agent:head")
	SystemNamespacesIgnoringPullSecrets = []string{
		"cattle-system",
		"cattle-global-data",
		"cattle-local-user-passwords",
		"cattle-tokens",
		"cattle-oidc-codes",
		"cattle-oidc-client-secrets",
		"cattle-impersonation-system",
		"cluster-fleet-.*",
		"cattle-fleet-clusters-system",
	}

	AgentRolloutTimeout = NewSetting("agent-rollout-timeout", "300s")
	// AgentTLSMode is translated to the environment variable STRICT_VERIFY when rendering the cluster/node agent manifests and should not be specified as a default agent setting as it has no direct effect on the agent itself.
	AgentTLSMode                        = NewSetting("agent-tls-mode", AgentTLSModeStrict).WithDefaultOnUpgrade(AgentTLSModeSystemStore)
	AuthImage                           = NewSetting("auth-image", buildconfig.DefaultKubeAPIAuthImage)
	AuthorizationCacheTTLSeconds        = NewSetting("authorization-cache-ttl-seconds", "10")
	AuthorizationDenyCacheTTLSeconds    = NewSetting("authorization-deny-cache-ttl-seconds", "10")
	AzureGroupCacheSize                 = NewSetting("azure-group-cache-size", "10000")
	CACerts                             = NewSetting("cacerts", "")
	CRTDefaultTTL                       = NewSetting("crt-default-ttl-minutes", "43200")        // 30 days
	CRTDefaultGracePeriod               = NewSetting("crt-default-grace-period-minutes", "180") // 3 hours
	CLIURLDarwin                        = NewSetting("cli-url-darwin", "https://releases.rancher.com/cli/v1.0.0-alpha8/rancher-darwin-amd64-v1.0.0-alpha8.tar.gz")
	CLIURLLinux                         = NewSetting("cli-url-linux", "https://releases.rancher.com/cli/v1.0.0-alpha8/rancher-linux-amd64-v1.0.0-alpha8.tar.gz")
	CLIURLWindows                       = NewSetting("cli-url-windows", "https://releases.rancher.com/cli/v1.0.0-alpha8/rancher-windows-386-v1.0.0-alpha8.zip")
	ClusterControllerStartCount         = NewSetting("cluster-controller-start-count", "50")
	EngineInstallURL                    = NewSetting("engine-install-url", "https://releases.rancher.com/install-docker/28.1.sh")
	EngineISOURL                        = NewSetting("engine-iso-url", "https://releases.rancher.com/os/latest/rancheros-vmware.iso")
	EngineNewestVersion                 = NewSetting("engine-newest-version", "v17.12.0")
	EngineSupportedRange                = NewSetting("engine-supported-range", "~v1.11.2 || ~v1.12.0 || ~v1.13.0 || ~v17.03.0 || ~v17.06.0 || ~v17.09.0 || ~v18.06.0 || ~v18.09.0 || ~v19.03.0 || ~v20.10.0 || ~v23.0.0 || ~v24.0.0 || ~v25.0.0 || ~v26.0.0 || ~v26.1.0|| ~v27.0.0|| ~v27.1.0|| ~v27.2.0|| ~v27.3.0|| ~v27.4.0|| ~v27.5.0|| ~v28.0.0|| ~v28.1.0")
	FirstLogin                          = NewSetting("first-login", "true")
	GlobalRegistryEnabled               = NewSetting("global-registry-enabled", "false")
	GithubProxyAPIURL                   = NewSetting("github-proxy-api-url", "https://api.github.com")
	HelmVersion                         = NewSetting("helm-version", "dev")
	HelmMaxHistory                      = NewSetting("helm-max-history", "10")
	IngressIPDomain                     = NewSetting("ingress-ip-domain", "sslip.io")
	InstallUUID                         = NewSetting("install-uuid", "")
	InternalServerURL                   = NewSetting("internal-server-url", "")
	InternalCACerts                     = NewSetting("internal-cacerts", "")
	JailerTimeout                       = NewSetting("jailer-timeout", "60")
	KubernetesVersion                   = NewSetting("k8s-version", "")
	KubernetesVersionToServiceOptions   = NewSetting("k8s-version-to-service-options", "")
	KubernetesVersionToSystemImages     = NewSetting("k8s-version-to-images", "")
	KubernetesVersionsCurrent           = NewSetting("k8s-versions-current", "")
	KubernetesVersionsDeprecated        = NewSetting("k8s-versions-deprecated", "")
	KDMBranch                           = NewSetting("kdm-branch", "dev-v2.17")
	MachineVersion                      = NewSetting("machine-version", "dev")
	Namespace                           = NewSetting("namespace", "").WithEnvDefault("CATTLE_NAMESPACE")
	PasswordMinLength                   = NewSetting("password-min-length", "12")
	PeerServices                        = NewSetting("peer-service", "").WithEnvDefault("CATTLE_PEER_SERVICE")
	RkeMetadataConfig                   = NewSetting("rke-metadata-config", getMetadataConfig())
	KEv2Operators                       = NewSetting("kev2-operators", "{}")
	ServerImage                         = NewSetting("server-image", "rancher/rancher-server")
	ServerURL                           = NewSetting("server-url", "")
	ServerVersion                       = NewSetting("server-version", "dev")
	ServerVersionType                   = NewSetting("server-version-type", getVersionType())
	SystemAgentVersion                  = NewSetting("system-agent-version", "")
	WinsAgentVersion                    = NewSetting("wins-agent-version", "")
	CSIProxyAgentVersion                = NewSetting("csi-proxy-agent-version", "")
	CSIProxyAgentURL                    = NewSetting("csi-proxy-agent-url", "https://acs-mirror.azureedge.net/csi-proxy/%[1]s/binaries/csi-proxy-%[1]s.tar.gz")
	SystemAgentInstallScript            = NewSetting("system-agent-install-script", "https://github.com/rancher/system-agent/releases/download/"+buildconfig.SystemAgentVersion+"/install.sh") // To ensure consistency between SystemAgentInstallScript default value and CATTLE_SYSTEM_AGENT_INSTALL_SCRIPT to utilize the local system-agent-install.sh script when both values are equal.
	WinsAgentInstallScript              = NewSetting("wins-agent-install-script", "https://raw.githubusercontent.com/rancher/wins/"+buildconfig.WinsAgentVersion+"/install.ps1")
	SystemAgentInstallerImage           = NewSetting("system-agent-installer-image", "") // Defined via environment variable
	SystemAgentUpgradeImage             = NewSetting("system-agent-upgrade-image", "")   // Defined via environment variable
	WinsAgentUpgradeImage               = NewSetting("wins-agent-upgrade-image", "")
	SystemAgentInstallerTokenTTLEnabled = NewSetting("system-agent-installer-token-ttl-enabled", "true")
	SystemAgentInstallerTokenShortTTL   = NewSetting("system-agent-installer-token-short-ttl", "30s")
	SystemAgentInstallerTokenLongTTL    = NewSetting("system-agent-installer-token-long-ttl", "30m")
	SystemNamespaces                    = NewSetting("system-namespaces", strings.Join(systemNamespaces, ","))
	SystemUpgradeControllerChartVersion = NewSetting("system-upgrade-controller-chart-version", "")
	TLSMinVersion                       = NewSetting("tls-min-version", "1.2")
	TLSCiphers                          = NewSetting("tls-ciphers", "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305,TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305")
	// TLSInternalCNAllowedServices lists additional Kubernetes Services
	// whose ClusterIP, ExternalIPs, and LoadBalancer ingress IPs are always
	// allowed as CNs on the tls-rancher-internal cert (the :444 listener),
	// independent of the app=rancher pod-IP filter. Comma-separated; each
	// entry is either a bare Service name (assumed to live in
	// cattle-system, since that's where Rancher's own pods run) or a
	// "namespace/name" pair for a Service that lives in a different
	// namespace, e.g. "my-vip-service,other-ns/other-vip-service".
	// Use this when Rancher is reached by IP through a Service that isn't a
	// live rancher pod IP -- for example a LoadBalancer/VIP Service (such
	// as a kube-vip-backed VIP in front of an embedded Harvester Rancher,
	// possibly managed by infrastructure outside cattle-system) -- which
	// the pod-IP filter added for stale-CN pruning would otherwise reject
	// and continually prune from the cert. Rancher reads this setting once
	// at startup when the tls-rancher-internal listener is configured;
	// changing it requires a Rancher restart to take effect, though
	// changes to the listed Services' IPs themselves are picked up live.
	TLSInternalCNAllowedServices = NewSetting("tls-internal-cn-allowed-services", "")
	WhitelistDomain              = NewSetting("whitelist-domain", "forums.rancher.com")
	WhitelistEnvironmentVars     = NewSetting("whitelist-envvars", "HTTP_PROXY,HTTPS_PROXY,NO_PROXY")
	AuthUserInfoResyncCron       = NewSetting("auth-user-info-resync-cron", "0 0 * * *")
	APIUIVersion                 = NewSetting("api-ui-version", "1.2.0")               // Please update the CATTLE_API_UI_VERSION in package/Dockerfile when updating the version here.
	RotateCertsIfExpiringInDays  = NewSetting("rotate-certs-if-expiring-in-days", "7") // 7 days
	ClusterTemplateEnforcement   = NewSetting("cluster-template-enforcement", "false")
	InitialDockerRootDir         = NewSetting("initial-docker-root-dir", "/var/lib/docker")
	SystemCatalog                = NewSetting("system-catalog", "external") // Options are 'external' or 'bundled'
	// ATTENTION: This file and the following line are used in the rancher/webhook CI to extract the default branch they need
	ChartDefaultBranch                  = NewSetting("chart-default-branch", buildconfig.ChartDefaultBranch)
	SystemManagedChartsOperationTimeout = NewSetting("system-managed-charts-operation-timeout", "300s")
	FleetDefaultWorkspaceName           = NewSetting("fleet-default-workspace-name", fleetconst.ClustersDefaultNamespace) // fleetWorkspaceName to assign to clusters with none
	ShellImage                          = NewSetting("shell-image", buildconfig.DefaultShellVersion)
	IgnoreNodeName                      = NewSetting("ignore-node-name", "") // nodes to ignore when syncing v1.node to v3.node
	NoDefaultAdmin                      = NewSetting("no-default-admin", "")
	AKSUpstreamRefresh                  = NewSetting("aks-refresh", "300")
	EKSUpstreamRefreshCron              = NewSetting("eks-refresh-cron", "*/5 * * * *") // EKSUpstreamRefreshCron is deprecated and will be replaced by EKSUpstreamRefresh
	EKSUpstreamRefresh                  = NewSetting("eks-refresh", "300")
	GKEUpstreamRefresh                  = NewSetting("gke-refresh", "300")
	AlibabaUpstreamRefresh              = NewSetting("alibaba-refresh", "300")
	HideLocalCluster                    = NewSetting("hide-local-cluster", "false")
	MachineProvisionImage               = NewSetting("machine-provision-image", buildconfig.MachineProvisionImage)
	SystemFeatureChartRefreshSeconds    = NewSetting("system-feature-chart-refresh-seconds", "21600")
	SystemChartsDefaultWorkers          = NewSetting("system-feature-charts-default-workers", "3")
	ClusterAgentDefaultAffinity         = NewSetting("cluster-agent-default-affinity", ClusterAgentAffinity)
	FleetAgentDefaultAffinity           = NewSetting("fleet-agent-default-affinity", FleetAgentAffinity)
	MaxUIPluginFileByteSize             = NewSetting("max-ui-plugin-file-byte-size", strconv.Itoa(DefaultMaxUIPluginFileSizeInBytes)) // Max file size in bytes for ui plugins

	ClusterAgentDefaultPriorityClass       = NewSetting("cluster-agent-default-priority-class", ClusterAgentPriorityClass)
	ClusterAgentDefaultPodDisruptionBudget = NewSetting("cluster-agent-default-pod-disruption-budget", ClusterAgentPodDisruptionBudget)
	FleetAgentDefaultPriorityClass         = NewSetting("fleet-agent-default-priority-class", FleetAgentPriorityClass)
	FleetAgentDefaultPodDisruptionBudget   = NewSetting("fleet-agent-default-pod-disruption-budget", FleetAgentPodDisruptionBudget)

	Rke2DefaultVersion = NewSetting("rke2-default-version", "")
	K3sDefaultVersion  = NewSetting("k3s-default-version", "")

	// Rke2ProvisioningPrimeDefault controls whether newly provisioned RKE2 clusters automatically get
	// the --prime server argument. When "true", all new RKE2 clusters will have prime=true added to
	// server args (unless overridden by the per-cluster provisioning.cattle.io/rke2-prime-enabled annotation).
	// Defaults to empty (treated as "false") in standard builds; Prime builds set
	// CATTLE_BASE_RKE2_PROVISIONING_PRIME_DEFAULT=true to override.
	Rke2ProvisioningPrimeDefault = NewSetting("rke2-provisioning-prime-default", "").WithEnvDefault("CATTLE_BASE_RKE2_PROVISIONING_PRIME_DEFAULT")

	// AuthTokenMaxTTLMinutes is the max time to live for all tokens except login session tokens, which
	// AuthUserSessionTTLMinutes controls. It also limits kubeconfig tokens, together with
	// KubeconfigMaxTokenTTLMinutes. 0 means no limit. The limit applies when a token is created or
	// updated.
	AuthTokenMaxTTLMinutes = NewSetting("auth-token-max-ttl-minutes", "129600") // 90 days

	// AuthTokenDefaultTTLMinutes is the default time to live for tokens other than login session and
	// kubeconfig tokens. 0 means the max. A default above the max is capped to the max. The default
	// applies when a token is created or updated without a TTL.
	AuthTokenDefaultTTLMinutes = NewSetting("auth-token-default-ttl-minutes", "129600") // 90 days

	// AuthUserInfoMaxAgeSeconds represents the maximum age of a users auth tokens before an auth provider group membership sync will be performed.
	AuthUserInfoMaxAgeSeconds = NewSetting("auth-user-info-max-age-seconds", "3600") // 1 hour

	// AuthUserSessionTTLMinutes represents the time to live for tokens used for login sessions in minutes.
	AuthUserSessionTTLMinutes = NewSetting("auth-user-session-ttl-minutes", "960") // 16 hours

	// AuthUserSessionIdleTTLMinutes represents the time to live without user activity for tokens controlling a login session, in minutes.
	// By default, the value for auth-user-session-idle-ttl-minutes should be set
	// to the same value as auth-user-session-ttl-minutes (for backward compatibility reasons),
	// and it must never be greater than this value.
	AuthUserSessionIdleTTLMinutes = NewSetting("auth-user-session-idle-ttl-minutes", "960") // 16 hours

	// ChartDefaultURL represents the default URL for the system charts repo. It should only be set for test or
	// debug purposes.
	ChartDefaultURL = NewSetting("chart-default-url", "https://git.rancher.io/")
	// DisableInactiveUserAfter is the duration a user can be inactive after which it's disabled by the user retention process.
	// The value should be expressed in valid time.Duration units and truncated to a second e.g. "168h". See https://pkg.go.dev/time#ParseDuration
	// DisableInactiveUserAfter should be greater than AuthUserSessionTTLMinutes.
	// An empty string or a zero value means the feature is disabled.
	DisableInactiveUserAfter = NewSetting("disable-inactive-user-after", "")

	// DeleteInactiveUserAfter is the duration a user can be inactive after which it's deleted by the user retention process.
	// The value should be expressed in valid time.Duration units and truncated to a second e.g. "168h". See https://pkg.go.dev/time#ParseDuration
	// DeleteInactiveUserAfter should be greater than AuthUserSessionTTLMinutes.
	// An empty string or a zero value means the feature is disabled.
	DeleteInactiveUserAfter = NewSetting("delete-inactive-user-after", "")

	// DeleteMachineOnFailureAfter is the duration after which a machine job that failed to provision a machine will be deleted.
	// The value should be expressed in valid time.Duration units. See https://pkg.go.dev/time#ParseDuration
	DeleteMachineOnFailureAfter = NewSetting("delete-machine-on-failure-after", "0s")

	// UserRetentionDryRun determines if the user retention process should actually disable and delete users.
	// Valid values are "true" and "false". An empty string means "false".
	UserRetentionDryRun = NewSetting("user-retention-dry-run", "false")

	// UserLastLoginDefault is used if UserAttribute.LastLogin is not set.
	// The value should be a date and time truncated to a second and formatted according to RFC3339 e.g. "2023-03-01T00:00:00Z".
	// If the value is an empty string or time.Time zero value this settings is not used.
	UserLastLoginDefault = NewSetting("user-last-login-default", "")

	// UserRetentionCron determines how often the user retention process should run.
	// The value should be a valid cron expression e.g. "0 * * * *" (every hour)
	UserRetentionCron = NewSetting("user-retention-cron", "")

	// ConfigMapName name of the configmap that stores rancher configuration information.
	// Deprecated: to be removed in 2.8.0
	ConfigMapName = NewSetting("config-map-name", "rancher-config")

	// FleetMinVersion is the minimum version of the Fleet chart that Rancher will install.
	// Deprecated in favor of FleetVersion, kept for backward compatibility purposes.
	FleetMinVersion = NewSetting("fleet-min-version", "")

	// FleetVersion is the exact version of the Fleet chart that Rancher will install.
	FleetVersion = NewSetting("fleet-version", buildconfig.FleetVersion)

	// AksOperatorVersion is the exact version of the aks-operator and aks-operator-crd charts that Rancher will install.
	AksOperatorVersion = NewSetting("aks-operator-version", buildconfig.AksOperatorVersion)

	// EksOperatorVersion is the exact version of the eks-operator and eks-operator-crd chart that Rancher will install.
	EksOperatorVersion = NewSetting("eks-operator-version", buildconfig.EksOperatorVersion)

	// GkeOperatorVersion is the exact version of the gke-operator and gke-operator-crd chart that Rancher will install.
	GkeOperatorVersion = NewSetting("gke-operator-version", buildconfig.GkeOperatorVersion)

	// AliOperatorVersion is the exact version of the ali-operator and ali-operator-crd chart that Rancher will install.
	AliOperatorVersion = NewSetting("ali-operator-version", buildconfig.AliOperatorVersion)

	// KubeconfigDefaultTokenTTLMinutes is the default time to live applied to kubeconfigs created for users.
	// 0 means the max. A default above the max is capped to the max, which is the smaller of
	// KubeconfigMaxTokenTTLMinutes and AuthTokenMaxTTLMinutes, where 0 is no limit. The default applies
	// when a token is created or updated without a TTL.
	// This setting will take effect regardless of the kubeconfig-generate-token status.
	KubeconfigDefaultTokenTTLMinutes = NewSetting("kubeconfig-default-token-ttl-minutes", "43200") // 30 days

	// KubeconfigMaxTokenTTLMinutes is the max time to live applied to kubeconfigs created for users.
	// It can't raise the limit set by AuthTokenMaxTTLMinutes: kubeconfig tokens get the smaller of the
	// two, where 0 is no limit. The limit applies when a token is created or updated.
	// This setting will take effect regardless of the kubeconfig-generate-token status.
	KubeconfigMaxTokenTTLMinutes = NewSetting("kubeconfig-max-token-ttl-minutes", "129600") // 90 days

	// KubeconfigGenerateToken determines whether the UI will return a generate token with kubeconfigs.
	// If set to false the kubeconfig will contain a command to login to Rancher.
	KubeconfigGenerateToken = NewSetting("kubeconfig-generate-token", "true")

	// KubeconfigExecGetToken determines whether kubeconfigs without a token run "rancher auth get-token" with the user id and auth provider.
	// If set to false they run "rancher token" with the kubeconfig user entry name. Valid values are "true" and "false". An empty string means "false".
	KubeconfigExecGetToken = NewSetting("kubeconfig-exec-get-token", "false")

	// KubeconfigPreferRancherProxy determines whether kubeconfigs generated with the ext.cattle.io
	// Kubeconfig API use the Rancher proxy context instead of the Authorized Cluster Endpoint (ACE)
	// context as the current-context for clusters with ACE enabled. It applies when
	// spec.preferRancherProxy is not set. Only "true" (case-insensitive) selects the proxy context.
	KubeconfigPreferRancherProxy = NewSetting("kubeconfig-prefer-rancher-proxy", "false")

	// PartnerChartDefaultBranch represents the default branch for the partner charts repo.
	PartnerChartDefaultBranch = NewSetting("partner-chart-default-branch", buildconfig.PartnerChartDefaultBranch)

	// PartnerChartDefaultURL represents the default URL for the partner charts repo. It should only be set for test
	// or debug purposes.
	PartnerChartDefaultURL = NewSetting("partner-chart-default-url", "https://git.rancher.io/")

	// RancherWebhookImage is the image of the rancher-webhook that is built from this repository and that Rancher installs
	// on the local cluster, as "<repository>:<tag>". When empty, the image from the chart is used: rancher/rancher-webhook
	// tagged with the appVersion of the chart, which is the version of Rancher. Set by CATTLE_RANCHER_WEBHOOK_IMAGE.
	RancherWebhookImage = NewSetting("rancher-webhook-image", "")

	// RancherWebhookVersion is the exact version of the webhook that Rancher will install.
	RancherWebhookVersion = NewSetting("rancher-webhook-version", buildconfig.WebhookVersion)

	// RemoteDialerProxyVersion is the exact version of the RDP that Rancher will install.
	RemoteDialerProxyVersion = NewSetting("remotedialer-proxy-version", buildconfig.RemoteDialerProxyVersion)

	// RancherTurtlesVersion is the exact version of the rancher-turtles chart that Rancher will install.
	RancherTurtlesVersion = NewSetting("rancher-turtles-version", buildconfig.TurtlesVersion)

	// ClusterAutoscalerChartRepository optionally overrides the chart repository for the cluster autoscaler. It
	// can be an OCI image path or a regular helm repo.
	ClusterAutoscalerChartRepository = NewSetting("cluster-autoscaler-chart-repository", "").WithEnvDefault("CATTLE_BASE_CLUSTER_AUTOSCALER_CHART_REPOSITORY")

	// ClusterAutoscalerImage optionally overrides the image repository for the cluster autoscaler.
	ClusterAutoscalerImage = NewSetting("cluster-autoscaler-image", "").WithEnvDefault("CATTLE_BASE_CLUSTER_AUTOSCALER_IMAGE")

	// RKE2ChartDefaultBranch represents the default branch for the RKE2 charts repo.
	RKE2ChartDefaultBranch = NewSetting("rke2-chart-default-branch", buildconfig.Rke2ChartDefaultBranch)

	// RKE2ChartDefaultURL represents the default URL for the RKE2 charts repo. It should only be set for test or
	// debug purposes.
	RKE2ChartDefaultURL = NewSetting("rke2-chart-default-url", "https://git.rancher.io/")

	// SkipHelmIndexFiltering flag that tells Rancher to skip filtering charts in helm index. Only works in -head or dev versions.
	SkipHelmIndexFiltering = NewSetting("skip-helm-index-filtering", "true")

	// S3BucketCheckTimeout is the timeout for checking if an s3 bucket for etcd backups exists,
	// in the go duration string format.
	S3BucketCheckTimeout = NewSetting("s3-bucket-check-timeout", "30s")

	// SystemDefaultRegistry is the default container registry used for images.
	// The environmental variable "CATTLE_BASE_REGISTRY" controls the default value of this setting.
	SystemDefaultRegistry = NewSetting("system-default-registry", "").WithEnvDefault("CATTLE_BASE_REGISTRY")

	// SystemDefaultRegistryPullSecrets are the default pull secrets used for authenticating to the system default container registry.
	// The environmental variable "CATTLE_BASE_REGISTRY_PULL_SECRETS" controls the default value of this setting.
	SystemDefaultRegistryPullSecrets = NewSetting("system-default-registry-pull-secrets", "").WithEnvDefault("CATTLE_BASE_REGISTRY_PULL_SECRETS")

	// K3sBasedUpgraderUninstallConcurrency defines the maximum number of clusters
	// for which Rancher can simultaneously uninstall the legacy K3s-based upgrade app.
	K3sBasedUpgraderUninstallConcurrency = NewSetting("k3s-based-upgrader-uninstall-concurrency", "5")

	// SystemAgentUpgraderInstallConcurrency defines the maximum number of clusters
	// for which Rancher can simultaneously install or upgrade the resources needed for upgrading system-agent.
	SystemAgentUpgraderInstallConcurrency = NewSetting("system-agent-upgrader-install-concurrency", "5")

	// UIBanners holds configuration to display a custom fixed banner in the header, footer, or both
	UIBanners = NewSetting("ui-banners", "{}")

	// UIBrand High level 'brand' value, for example `suse`.
	// Fallback env, not a user-facing setting, used to indicate if this is a Prime install
	UIBrand = NewSetting("ui-brand", "").WithEnvDefault("CATTLE_BASE_UI_BRAND")

	// UICommunityLinks displays community links in the UI.
	// Deprecated in favour of UICustomLinks.
	UICommunityLinks = NewSetting("ui-community-links", "true")

	// UICustomLinks Key(display text), value(url) for user customisable links to display in homepage and support pages.
	UICustomLinks = NewSetting("ui-custom-links", "")

	// UICSPPolicy is the Content-Security-Policy served with the UI. Set it to override or extend the default policy, or to "none" to send no header at all.
	UICSPPolicy = NewSetting("ui-csp-policy", steveui.DefaultCSPPolicy)

	// UIDashboardPath path within Rancher Manager where the dashboard files are found.
	UIDashboardPath = NewSetting("ui-dashboard-path", "/usr/share/rancher/ui-dashboard")

	// UIDashboardIndex depends on ui-offline-preferred, use this version of the dashboard instead of the one contained in Rancher Manager.
	UIDashboardIndex = NewSetting("ui-dashboard-index", getFromEnvOrDefault("CATTLE_UI_DASHBOARD_INDEX", "https://releases.rancher.com/dashboard/latest/index.html"))

	// UIDashboardHarvesterLegacyPlugin depending on ui-offline-preferred and if a Harvester Cluster does not contain it's own Harvester plugin, use this version of the plugin instead.
	UIDashboardHarvesterLegacyPlugin = NewSetting("ui-dashboard-harvester-legacy-plugin", "https://releases.rancher.com/harvester-ui/plugin/harvester-1.0.3-head/harvester-1.0.3-head.umd.min.js")

	// UIDefaultLanding the default page users land on after login.
	UIDefaultLanding = NewSetting("ui-default-landing", "vue")

	// UIFavicon custom favicon.
	UIFavicon = NewSetting("ui-favicon", "")

	// UIFeedBackForm Ember UI specific.
	UIFeedBackForm = NewSetting("ui-feedback-form", "")

	// UIIssues use a url address to send new 'File an Issue' reports instead of sending users to the Github issues page.
	// Deprecated in favour of UICustomLinks = NewSetting("ui-custom-links", {}).
	UIIssues = NewSetting("ui-issues", "")

	// UIKubernetesDefaultVersion Ember UI specific.
	UIKubernetesDefaultVersion = NewSetting("ui-k8s-default-version-range", "<=1.14.x")

	// UIKubernetesSupportedVersions Ember UI specific.
	UIKubernetesSupportedVersions = NewSetting("ui-k8s-supported-versions-range", ">= 1.11.0 <=1.14.x")

	// UIOfflinePreferred controls whether UI assets are served locally by the server container ('true') or from the remote URL defined in the ui-dashboard-index setting ('false).
	// The `dynamic` option will use remote assets for `-head` builds, otherwise the local assets for production builds.
	UIOfflinePreferred = NewSetting("ui-offline-preferred", "dynamic")

	// UIPerformance experimental settings for UI functionality to improve the UX with large numbers of resources.
	UIPerformance = NewSetting("ui-performance", "")

	// UIPL the vendor/company name.
	UIPL = NewSetting("ui-pl", "rancher")

	// UIPrimaryColor UI primary color for branding customisation
	UIPrimaryColor = NewSetting("ui-primary-color", "")

	// UILinkColor UI link color for branding customisation
	UILinkColor = NewSetting("ui-link-color", "")

	// UILoginBackground the custom background in the login page.
	UILoginBackgroundLight = NewSetting("ui-login-background-light", "")
	UILoginBackgroundDark  = NewSetting("ui-login-background-dark", "")

	// UIBanner the custom background image in the home page.
	UIBannerLight = NewSetting("ui-banner-light", "")
	UIBannerDark  = NewSetting("ui-banner-dark", "")

	// UIExtensions - setting for configuring UI Extensions (e.g. allow users to enable/disable extensions)
	UIExtensions = NewSetting("ui-extensions", "")

	// UI Settings for allowing separate configuration of page banners
	UIBannerHeader       = NewSetting("ui-banner-header", "")
	UIBannerFooter       = NewSetting("ui-banner-footer", "")
	UIBannerLoginConsent = NewSetting("ui-banner-login-consent", "")

	// UIPreferred Ensure that the new Dashboard is the default UI.
	UIPreferred = NewSetting("ui-preferred", "vue")

	// UIContentEnabled - configure UI Dynamic Content (true, log or debug)
	UIContentEnabled = NewSetting("ui-content-enabled", "true")

	// UIContentEndpoint - configure custom endpoint for UI Dynamic Content data
	UIContentEndpoint = NewSetting("ui-content-endpoint", "")

	// UIAppCoEnabled - configure whether the UI shows SUSE Application Collection features
	// ("true" always, "false" never, "" falls back to the system-catalog setting)
	UIAppCoEnabled = NewSetting("ui-appco-enabled", "")

	// SkipHostedClusterChartInstallation controls whether the hosted cluster chart is installed on the server. Defaults to false.
	// This setting is for development purposes only.
	SkipHostedClusterChartInstallation = NewSetting("skip-hosted-cluster-chart-installation", "")
	MachineProvisionImagePullPolicy    = NewSetting("machine-provision-image-pull-policy", string(v1.PullAlways))

	// The following settings are only used outside of Rancher (for example,
	// by the UI) but need to be known so that Rancher doesn't remove them
	// on startup.
	_ = NewSetting("eula-agreed", "")
	_ = NewSetting("display-add-extension-repos-banner", "")
	_ = NewSetting("ui-logo-light", "")
	_ = NewSetting("ui-logo-dark", "")
	_ = NewSetting("ui-theme", "")
	_ = NewSetting("cli-version", "")
	_ = NewSetting("has-support", "")
	_ = NewSetting("auth-password-requirements-description", "")
	_ = NewSetting("api-host", "")

	// UnprivilegedJailUser controls whether jailed commands execute under a separate (unprivileged/non-root) user
	// account. Setting it to false is only recommended for testing and development environments.
	UnprivilegedJailUser = NewSetting("unprivileged-jail-user", "true")

	// ImportedClusterVersionManagement enables the version management feature on imported RKE2/K3s cluster,
	// and the local cluster if it is an RKE2/K3s cluster.
	// The per-cluster version management annotation overrides this global setting at the cluster level.
	// For existing clusters where the cluster-level version management is set to 'system-default',
	// changing this flag will trigger a redeployment of the cluster agent during the next reconciliation
	// (by default every 5 minutes, or as soon as the cluster is edited, whichever comes first).
	// Valid values: ture, false
	ImportedClusterVersionManagement = NewSetting("imported-cluster-version-management", "true")

	SQLCacheGCInterval  = NewSetting("sql-cache-gc-interval", "15m")
	SQLCacheGCKeepCount = NewSetting("sql-cache-gc-keep-count", "1000")

	SCCOperatorImage = NewSetting("scc-operator-image", buildconfig.DefaultSccOperatorImage)

	// This is the limit for request bodies sent to /v3-public/* endpoints in
	// bytes.
	// The default = 1MiB
	APIBodyLimit = NewSetting("public-api-body-limit", "1Mi")

	// Maximum sizes of content downloaded from catalog repositories.
	CatalogIndexMaxSize       = NewSetting("catalog-index-max-size", "64Mi")
	CatalogChartMaxSize       = NewSetting("catalog-chart-max-size", "10Mi")
	CatalogIconMaxSize        = NewSetting("catalog-icon-max-size", "1Mi")
	CatalogChartFileMaxSize   = NewSetting("catalog-chart-file-max-size", "5Mi")
	CatalogChartReadmeMaxSize = NewSetting("catalog-chart-readme-max-size", "1Mi")

	// DisableDefaultProxyEndpoint controls whether built-in ProxyEndpoint CRs are automatically
	// created in the local cluster. Its value is a comma-separated list of ProxyEndpoint resource names to disable
	// (for example, "rancher-aws-endpoints"). The special value "all" disables creation of all built-in ProxyEndpoints.
	// Refer to Rancher documentation for the list of built-in ProxyEndpoints.
	DisableDefaultProxyEndpoint = NewSetting("disable-default-proxy-endpoints", "")

	// ExpireSCIMTokensAfter is the duration after which SCIM authentication tokens expire.
	// The value should be expressed in valid time.Duration units e.g. "24h".
	// An empty string or a zero value means SCIM tokens do not expire.
	ExpireSCIMTokensAfter = NewSetting("expire-scim-tokens-after", "720h") // 30 days

	ImportedClusterDay2OpsEnabledDefault = NewSetting("imported-cluster-day2-ops-enabled", "true")

	// AssetsImage is the image used for Rancher's `ClusterRepo` assets on downstream clusters.
	AssetsImage = NewSetting("charts-image", buildconfig.DefaultAssetsImage)
)

// FullShellImage returns the full private registry name of the rancher shell image.
func FullShellImage() string {
	return PrefixPrivateRegistry(ShellImage.Get())
}

// FullSCCOperatorImage returns the full private registry name of the rancher shell image.
func FullSCCOperatorImage() string {
	return PrefixPrivateRegistry(SCCOperatorImage.Get())
}

// UICSPPolicyValue returns the Content-Security-Policy to serve with the UI. A
// setting falls back to its default when its value is empty, so "none" rather
// than an empty value is what turns the header off.
func UICSPPolicyValue() string {
	value := UICSPPolicy.Get()
	if strings.EqualFold(strings.TrimSpace(value), "none") {
		return ""
	}

	return value
}

// PrefixPrivateRegistry prefixes the given image name with the stored private registry path.
func PrefixPrivateRegistry(image string) string {
	private := SystemDefaultRegistry.Get()
	if private == "" {
		return image
	}
	return private + "/" + image
}

// IsRelease returns true if the running server is a released version of rancher.
func IsRelease() bool {
	return !strings.Contains(ServerVersion.Get(), "head") && releasePattern.MatchString(ServerVersion.Get())
}

func init() {
	// setup auth setting
	authsettings.AuthUserInfoResyncCron = AuthUserInfoResyncCron
	authsettings.AuthUserSessionTTLMinutes = AuthUserSessionTTLMinutes
	authsettings.AuthUserSessionIdleTTLMinutes = AuthUserSessionIdleTTLMinutes
	authsettings.AuthUserInfoMaxAgeSeconds = AuthUserInfoMaxAgeSeconds
	authsettings.FirstLogin = FirstLogin

	if InjectDefaults == "" {
		return
	}
	defaults := map[string]string{}
	if err := json.Unmarshal([]byte(InjectDefaults), &defaults); err != nil {
		return
	}
	for name, defaultValue := range defaults {
		value, ok := settings[name]
		if !ok {
			continue
		}
		value.Default = defaultValue
		settings[name] = value
	}
}

// Provider is an interfaced used to get and set Settings.
// NOTE: The behavior for treating unknown settings is undefined.
// A provider may choose to remove settings which it has a record of,
// but are not provided in SetAll call.
type Provider interface {
	Get(name string) string
	Set(name, value string) error
	SetIfUnset(name, value string) error
	SetAll(settings map[string]Setting) error
}

// Setting stores information about a specific server setting.
type Setting struct {
	Name string
	// Default represents a value to be used in the absence of an actual Value stored in etcd on the Setting resource.
	Default string
	// DefaultOnUpgrade represents a desired Default value that the setting should have on upgrade from a previous minor
	// or major version of Rancher. This is used for special cases where the value of the setting must stay the same
	// on upgraded setups but use a new value for fresh installations for backward compatibility.
	DefaultOnUpgrade string
	ReadOnly         bool
}

// SetIfUnset will store the given value of the setting if it was not already stored.
func (s Setting) SetIfUnset(value string) error {
	if provider == nil {
		return s.Set(value)
	}
	return provider.SetIfUnset(s.Name, value)
}

// Set will store the given value for the setting
func (s Setting) Set(value string) error {
	if provider == nil {
		s, ok := settings[s.Name]
		if ok {
			s.Default = value
			settings[s.Name] = s
		}
	} else {
		return provider.Set(s.Name, value)
	}
	return nil
}

// Get will return the currently stored value of the setting.
func (s Setting) Get() string {
	if provider == nil {
		s := settings[s.Name]
		return s.Default
	}
	return provider.Get(s.Name)
}

// GetDuration will return the currently stored value of the setting as a time.Duration.
// If the stored value is not a duration then the default value will be returned as a duration.
// If the default value is not a duration then the function will return 0
func (s Setting) GetDuration() time.Duration {
	v := s.Get()
	dur, err := time.ParseDuration(v)
	if err == nil {
		return dur
	}
	logrus.Errorf("failed to parse setting %s=%s as time.Duration: %v", s.Name, v, err)
	dur, err = time.ParseDuration(s.Default)
	if err != nil {
		return 0
	}
	return dur
}

// GetInt will return the currently stored value of the setting as an integer.
// If the stored value is not an integer then the default value will be returned as an integer.
// If the default value is not an integer then the function will return 0
func (s Setting) GetInt() int {
	v := s.Get()
	i, err := strconv.Atoi(v)
	if err == nil {
		return i
	}
	logrus.Errorf("failed to parse setting %s=%s as int: %v", s.Name, v, err)
	i, err = strconv.Atoi(s.Default)
	if err != nil {
		return 0
	}
	return i
}

// GetQuantityAsInt64 will return the currently stored value of the setting as an int64
// parsed from a Kubernetes Quantity format string.
//
// See https://pkg.go.dev/k8s.io/apimachinery/pkg/api/resource#ParseQuantity for
// format details.
//
// If the quantity cannot be expressed as an int64 d will be returned.
func (s Setting) GetQuantityAsInt64(d int64) (int64, error) {
	v := s.Get()
	i, err := resource.ParseQuantity(v)
	if err != nil {
		return 0, fmt.Errorf("parsing setting: %w", err)
	}

	q, ok := i.AsInt64()
	if ok {
		return q, nil
	}

	return d, nil
}

// SetProvider will set the given provider as the global provider for all settings.
func SetProvider(p Provider) error {
	if err := p.SetAll(settings); err != nil {
		return err
	}
	provider = p
	return nil
}

// NewSetting will create and store a new server setting.
func NewSetting(name, def string) Setting {
	s := Setting{
		Name:    name,
		Default: def,
	}
	settings[s.Name] = s
	return s
}

func (s Setting) WithEnvDefault(key string) Setting {
	if def := os.Getenv(key); def != "" {
		s.Default = def
	}
	settings[s.Name] = s
	return s
}

// WithDefaultOnUpgrade takes a setting and returns a new setting with the default value on upgrade set.
func (s Setting) WithDefaultOnUpgrade(defOnUpgrade string) Setting {
	s.DefaultOnUpgrade = defOnUpgrade
	settings[s.Name] = s
	return s
}

// GetEnvKey will return the given string formatted as a rancher environmental variable.
func GetEnvKey(key string) string {
	return "CATTLE_" + strings.ToUpper(strings.Replace(key, "-", "_", -1))
}

func getFromEnvOrDefault(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}

	return defaultVal
}

func getMetadataConfig() string {
	branch := KDMBranch.Get()
	data := map[string]interface{}{
		"url":                      fmt.Sprintf("https://releases.rancher.com/kontainer-driver-metadata/%s/data.json", branch),
		"refresh-interval-minutes": "1440",
	}
	ans, err := json.Marshal(data)
	if err != nil {
		logrus.Errorf("error getting metadata config %v", err)
		return ""
	}
	return string(ans)
}

func getVersionType() string {
	versionType := os.Getenv("RANCHER_VERSION_TYPE")
	if versionType == "" {
		return "dev"
	}
	return versionType
}

// GetSettingByID returns a setting that is stored with the given id.
func GetSettingByID(id string) string {
	if provider == nil {
		s := settings[id]
		return s.Default
	}
	return provider.Get(id)
}

// DefaultAgentSettings will return a list of default agent settings
func DefaultAgentSettings() []Setting {
	return []Setting{
		ServerVersion,
		InstallUUID,
		IngressIPDomain,
	}
}

// DefaultAgentSettingsAsEnvVars will return a list of default agent settings as environmental variables.
func DefaultAgentSettingsAsEnvVars() []v1.EnvVar {
	defaultAgentSettings := DefaultAgentSettings()
	envVars := make([]v1.EnvVar, 0, len(defaultAgentSettings))

	for _, s := range defaultAgentSettings {
		envVars = append(envVars, v1.EnvVar{
			Name:  GetEnvKey(s.Name),
			Value: s.Get(),
		})
	}

	return envVars
}

func IsReleaseServerVersion(serverVersion string) bool {
	if strings.HasPrefix(serverVersion, "dev") ||
		strings.HasPrefix(serverVersion, "master") ||
		serverVersion == "" ||
		strings.HasSuffix(serverVersion, "-head") ||
		strings.HasSuffix(serverVersion, "-main") {
		return false
	}
	return true
}

// GetRancherVersion will return the stored server version without the 'v' prefix.
func GetRancherVersion() string {
	rancherVersion := ServerVersion.Get()
	if !IsReleaseServerVersion(rancherVersion) {
		return RancherVersionDev
	}
	return strings.TrimPrefix(rancherVersion, "v")
}

// IterateWhitelistedEnvVars iterates over the environment variables whitelisted
// by CATTLE_WHITELIST_ENVVARS. If a variable is whitelisted but unset or empty,
// the handler function will not be called for it.
func IterateWhitelistedEnvVars(handler func(name, value string)) {
	wl := WhitelistEnvironmentVars.Get()
	envWhiteList := strings.Split(wl, ",")

	for _, wlVar := range envWhiteList {
		wlVar = strings.TrimSpace(wlVar)
		if val := os.Getenv(wlVar); val != "" {
			handler(wlVar, val)
		}
	}
}

// GetMachineProvisionImagePullPolicy will return the pull policy to be used on MachineProvisioning job.
// If an invalid value is set it will return the default value: v1.PullAlways
func GetMachineProvisionImagePullPolicy() v1.PullPolicy {
	machineProvisionImagePullPolicy := MachineProvisionImagePullPolicy.Get()
	switch v1.PullPolicy(machineProvisionImagePullPolicy) {
	case v1.PullAlways:
		return v1.PullAlways
	case v1.PullIfNotPresent:
		return v1.PullIfNotPresent
	case v1.PullNever:
		return v1.PullNever
	default:
		logrus.Warnf("failed to parse setting machine-provision-image-pull-policy value: %s defaulting to: %s", machineProvisionImagePullPolicy, v1.PullAlways)
		return v1.PullAlways
	}
}
