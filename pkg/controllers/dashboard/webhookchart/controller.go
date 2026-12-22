// Package webhookchart installs the rancher-webhook chart early in the dashboard controller
// startup so that its WebhookConfigurations and ServiceAccount are owned by Rancher rather than
// by the rancher-webhook ServiceAccount itself. This breaks the chicken-and-egg between
// systemcharts (which transitively writes Settings the webhook validates) and the webhook chart.
package webhookchart

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	catalog "github.com/rancher/rancher/pkg/apis/catalog.cattle.io/v1"
	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/catalogv2/system/embedded"
	pkgcluster "github.com/rancher/rancher/pkg/cluster"
	"github.com/rancher/rancher/pkg/controllers/dashboard/chart"
	"github.com/rancher/rancher/pkg/features"
	catalogcontrollers "github.com/rancher/rancher/pkg/generated/controllers/catalog.cattle.io/v1"
	mgmtcontrollers "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/namespace"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/rancher/pkg/wrangler"
	"github.com/rancher/wrangler/v3/pkg/data"
	"github.com/rancher/wrangler/v3/pkg/relatedresource"
	"github.com/sirupsen/logrus"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/util/retry"
)

const (
	repoName = "rancher-charts"
	// localClusterName is the cluster the chart is installed on.
	localClusterName = "local"
)

var watchedSettings = map[string]struct{}{
	settings.RancherWebhookVersion.Name:            {},
	settings.RancherWebhookImage.Name:              {},
	settings.SystemDefaultRegistry.Name:            {},
	settings.SystemDefaultRegistryPullSecrets.Name: {},
}

// Register subscribes to changes that affect the webhook chart and ensures the chart is installed.
// Called BEFORE systemcharts.Register so the WebhookConfigurations exist before any other system
// chart install path can transitively touch a resource the webhook validates.
//
// It only manages the webhook of the local cluster. Downstream clusters (MCMAgent enabled) run the
// same dashboard controllers in their cluster agent, where systemcharts manages the webhook; if both
// did, each would keep replacing the other's desired release with its own values.
func Register(ctx context.Context, wContext *wrangler.Context, registryOverride string) error {
	if features.MCMAgent.Enabled() {
		return nil
	}

	h := &handler{
		manager:          wContext.SystemChartsManager,
		chartsConfig:     chart.RancherConfigGetter{ConfigCache: wContext.Core.ConfigMap().Cache()},
		registryOverride: registryOverride,
		clusterRepo:      wContext.Catalog.ClusterRepo(),
		clusterCache:     wContext.Mgmt.Cluster().Cache(),
		clusters:         wContext.Mgmt.Cluster(),
	}

	if version, ok := embedded.LocalVersion(chart.WebhookChartName); ok {
		// The chart is built from this repository and embedded in the binary: it is installed without any
		// ClusterRepo, so nothing here waits for, or is triggered by, rancher-charts. The local cluster object
		// stands in for the ClusterRepo as the object whose changes trigger the install.
		h.embeddedVersion = version
		logrus.Infof("[webhookchart] installing %s %s from the embedded chart", chart.WebhookChartName, version)
		wContext.Mgmt.Cluster().OnChange(ctx, "bootstrap-webhook-chart-cluster", h.onLocalCluster)
		relatedresource.WatchClusterScoped(ctx, "bootstrap-webhook-chart-settings", relatedSettingsLocal,
			wContext.Mgmt.Cluster(), wContext.Mgmt.Setting())
		relatedresource.WatchClusterScoped(ctx, "bootstrap-webhook-chart-features", relatedFeaturesLocal,
			wContext.Mgmt.Cluster(), wContext.Mgmt.Feature())
		return nil
	}

	logrus.Warnf("[webhookchart] no embedded %s chart in this build, installing it from %s", chart.WebhookChartName, repoName)
	wContext.Catalog.ClusterRepo().OnChange(ctx, "bootstrap-webhook-chart", h.onRepo)
	relatedresource.WatchClusterScoped(ctx, "bootstrap-webhook-chart-settings", relatedSettings,
		wContext.Catalog.ClusterRepo(), wContext.Mgmt.Setting())
	relatedresource.WatchClusterScoped(ctx, "bootstrap-webhook-chart-features", relatedFeatures,
		wContext.Catalog.ClusterRepo(), wContext.Mgmt.Feature())
	wContext.Mgmt.Cluster().OnChange(ctx, "bootstrap-webhook-chart-cluster", h.onCluster)

	return nil
}

type handler struct {
	sync.Mutex
	manager          chart.Manager
	chartsConfig     chart.RancherConfigGetter
	registryOverride string
	clusterRepo      catalogcontrollers.ClusterRepoController
	clusterCache     mgmtcontrollers.ClusterCache
	clusters         mgmtcontrollers.ClusterController
	// embeddedVersion is the version of the embedded chart. When set, the chart is installed from the embedded
	// set and not from the rancher-charts ClusterRepo.
	embeddedVersion string
}

// onLocalCluster installs the embedded chart whenever the local cluster, or a setting or feature the chart depends on,
// changes. Installing is idempotent: the system charts manager does nothing for a chart that is unchanged.
func (h *handler) onLocalCluster(_ string, obj *v3.Cluster) (*v3.Cluster, error) {
	if obj == nil || obj.DeletionTimestamp != nil || obj.Name != localClusterName {
		return obj, nil
	}
	return obj, h.ensureChart()
}

func (h *handler) onRepo(_ string, repo *catalog.ClusterRepo) (*catalog.ClusterRepo, error) {
	if repo == nil || repo.Name != repoName {
		return repo, nil
	}

	return repo, h.ensureChart()
}

// ensureChart builds the values of the chart and asks the system charts manager to install it.
func (h *handler) ensureChart() error {
	h.Lock()
	defer h.Unlock()

	systemGlobalRegistry := map[string]interface{}{
		"cattle": map[string]interface{}{
			"systemDefaultRegistry": settings.SystemDefaultRegistry.Get(),
		},
	}
	if h.registryOverride != "" {
		// when registryOverride is in effect, the chart's image.repository is rewritten below;
		// blank out systemDefaultRegistry to avoid double-prefixing.
		registryMap := systemGlobalRegistry["cattle"].(map[string]interface{})
		registryMap["systemDefaultRegistry"] = ""
		systemGlobalRegistry["cattle"] = registryMap
	}

	// imagePullSecrets are always set to ensure old values get cleared out
	h.setImagePullSecrets(systemGlobalRegistry["cattle"].(map[string]any))

	values := map[string]interface{}{
		"global": systemGlobalRegistry,
		// `capi` is no longer used by the webhook chart but legacy values can still surface in
		// `helm get values -n cattle-system rancher-webhook`. Set to nil to clear.
		"capi": nil,
		"mcm": map[string]interface{}{
			"enabled": features.MCM.Enabled(),
		},
	}

	var installImageOverride string
	imageSettings := map[string]interface{}{}
	if img := settings.RancherWebhookImage.Get(); img != "" && h.embeddedVersion != "" {
		imageSettings["repository"], imageSettings["tag"] = splitImage(img)
	}
	if h.registryOverride != "" {
		installImageOverride = h.registryOverride + "/" + settings.ShellImage.Get()
		imageSettings["repository"] = h.registryOverride + "/rancher/rancher-webhook"
	}
	if len(imageSettings) > 0 {
		values["image"] = imageSettings
	}

	h.setPriorityClass(values)

	// Merge per-cluster WebhookDeploymentCustomization; ConfigMap values take highest precedence.
	wdc, err := h.getLocalWebhookCustomization()
	if err != nil && !errors.IsNotFound(err) {
		logrus.Warnf("[webhookchart] failed to get local cluster for webhook values: %v", err)
	} else {
		helmValues, err := chart.WebhookHelmValues(wdc)
		if err != nil {
			logrus.Warnf("[webhookchart] failed to build webhook helm values: %v", err)
		} else {
			values = data.MergeMaps(values, helmValues)
		}
	}
	values = data.MergeMaps(values, h.getChartValues(chart.WebhookChartName))

	// takeOwnership=true so helm adopts the existing rancher.cattle.io WebhookConfigurations
	// created by older webhook code on upgrade.
	if h.embeddedVersion != "" {
		err = h.manager.EnsureEmbedded(namespace.System, chart.WebhookChartName, chart.WebhookChartName,
			h.embeddedVersion, values, true, installImageOverride)
	} else {
		err = h.manager.Ensure(namespace.System, chart.WebhookChartName, chart.WebhookChartName, "",
			settings.RancherWebhookVersion.Get(), values, true, installImageOverride)
	}
	if err != nil {
		return fmt.Errorf("failed to install rancher-webhook chart: %w", err)
	}

	if err := h.updateAppliedWebhookCustomization(); err != nil {
		// Log but do not block chart reconciliation — status is best-effort.
		logrus.Warnf("[webhookchart] failed to update applied webhook customization status: %v", err)
	}

	return nil
}

// splitImage splits "registry/repo/name:tag" into repository and tag. A reference without a tag gets none, so the
// chart default applies. A colon in the registry host's port is not a tag separator.
func splitImage(image string) (string, string) {
	i := strings.LastIndex(image, ":")
	if i < 0 || strings.Contains(image[i+1:], "/") {
		return image, ""
	}
	return image[:i], image[i+1:]
}

// onCluster re-enqueues the rancher-charts ClusterRepo when the local cluster's
// WebhookDeploymentCustomization drifts from the applied state so the chart is
// re-installed with the updated values.
func (h *handler) onCluster(_ string, obj *v3.Cluster) (*v3.Cluster, error) {
	if obj == nil || obj.DeletionTimestamp != nil || obj.Name != "local" {
		return obj, nil
	}
	if pkgcluster.WebhookDeploymentCustomizationChanged(obj) {
		h.clusterRepo.EnqueueAfter(repoName, 2*time.Second)
	}
	return obj, nil
}

// getLocalWebhookCustomization returns the WebhookDeploymentCustomization from the local
// management cluster, or nil if the cluster has no customization set.
func (h *handler) getLocalWebhookCustomization() (*v3.WebhookDeploymentCustomization, error) {
	cluster, err := h.clusterCache.Get("local")
	if err != nil {
		return nil, err
	}
	return cluster.Spec.WebhookDeploymentCustomization, nil
}

// updateAppliedWebhookCustomization copies the local cluster's WebhookDeploymentCustomization
// from Spec to Status so drift detection can compare applied vs desired state.
func (h *handler) updateAppliedWebhookCustomization() error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cached, err := h.clusterCache.Get("local")
		if err != nil {
			if errors.IsNotFound(err) {
				return nil
			}
			return err
		}
		cluster := cached.DeepCopy()
		pkgcluster.UpdateAppliedWebhookDeploymentCustomization(cluster)
		_, err = h.clusters.UpdateStatus(cluster)
		return err
	})
}

func (h *handler) setPriorityClass(values map[string]interface{}) {
	priorityClassName, err := h.chartsConfig.GetGlobalValue(chart.PriorityClassKey)
	if err == nil {
		values[chart.PriorityClassKey] = priorityClassName
	} else if !chart.IsNotFoundError(err) {
		logrus.Warnf("[webhookchart] failed to get %s for %s: %s", chart.PriorityClassKey, chart.WebhookChartName, err.Error())
	}
}

func (h *handler) setImagePullSecrets(values map[string]any) {
	var pullSecretsAsStrings []string
	registry, _ := pkgcluster.GetPrivateRegistry(nil)
	if registry != nil {
		pullSecretsAsStrings = registry.PullSecretNamesAsSlice()
	}
	values["imagePullSecrets"] = pullSecretsAsStrings
}

func (h *handler) getChartValues(chartName string) map[string]interface{} {
	configMapValues, err := h.chartsConfig.GetChartValues(chartName)
	if err != nil && !chart.IsNotFoundError(err) {
		logrus.Warnf("[webhookchart] failed to get chart values for %s: %s", chartName, err.Error())
	}
	return configMapValues
}

// relatedSettings and relatedFeatures are relatedresource.Resolver functions that match the signature
// func(namespace, name string, obj runtime.Object) ([]relatedresource.Key, error). For cluster-scoped
// resources like Settings and Features, the namespace and name parameters are unused; only obj matters.
func relatedSettings(_, _ string, obj runtime.Object) ([]relatedresource.Key, error) {
	if s, ok := obj.(*v3.Setting); ok {
		if _, ok := watchedSettings[s.Name]; ok {
			return []relatedresource.Key{{Name: repoName}}, nil
		}
	}
	return nil, nil
}

// relatedSettingsLocal and relatedFeaturesLocal trigger the install of the embedded chart, which has no ClusterRepo
// to be triggered through: they enqueue the local cluster.
func relatedSettingsLocal(namespace, name string, obj runtime.Object) ([]relatedresource.Key, error) {
	if keys, err := relatedSettings(namespace, name, obj); err != nil || len(keys) == 0 {
		return nil, err
	}
	return []relatedresource.Key{{Name: localClusterName}}, nil
}

func relatedFeaturesLocal(namespace, name string, obj runtime.Object) ([]relatedresource.Key, error) {
	if keys, err := relatedFeatures(namespace, name, obj); err != nil || len(keys) == 0 {
		return nil, err
	}
	return []relatedresource.Key{{Name: localClusterName}}, nil
}

func relatedFeatures(_, _ string, obj runtime.Object) ([]relatedresource.Key, error) {
	if _, ok := obj.(*v3.Feature); ok {
		return []relatedresource.Key{{Name: repoName}}, nil
	}
	return nil, nil
}
