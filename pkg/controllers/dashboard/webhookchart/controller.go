// Package webhookchart installs the rancher-webhook chart early in the dashboard controller
// startup so that its WebhookConfigurations and ServiceAccount are owned by Rancher rather than
// by the rancher-webhook ServiceAccount itself. This breaks the chicken-and-egg between
// systemcharts (which transitively writes Settings the webhook validates) and the webhook chart.
package webhookchart

import (
	"context"
	"fmt"
	"os"
	"sync"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/catalogv2/system/embedded"
	pkgcluster "github.com/rancher/rancher/pkg/cluster"
	"github.com/rancher/rancher/pkg/controllers/dashboard/chart"
	"github.com/rancher/rancher/pkg/features"
	mgmtcontrollers "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/namespace"
	"github.com/rancher/rancher/pkg/settings"
	rancherversion "github.com/rancher/rancher/pkg/version"
	"github.com/rancher/rancher/pkg/webhook"
	"github.com/rancher/rancher/pkg/wrangler"
	"github.com/rancher/wrangler/v3/pkg/data"
	"github.com/rancher/wrangler/v3/pkg/relatedresource"
	"github.com/sirupsen/logrus"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/util/retry"
)

const (
	// localClusterName is the cluster the chart is installed on.
	localClusterName = "local"
	// imageEnv is the image of the webhook built with this version of Rancher, "repository:tag", like the agent image.
	// It is part of the packaged chart. When unset it is rancher/rancher-webhook tagged with the version of Rancher.
	imageEnv = "CATTLE_RANCHER_WEBHOOK_IMAGE"
)

var watchedSettings = map[string]struct{}{
	settings.SystemDefaultRegistry.Name:            {},
	settings.SystemDefaultRegistryPullSecrets.Name: {},
}

// Register subscribes to changes that affect the webhook chart and ensures the chart is installed.
// Called BEFORE systemcharts.Register so the WebhookConfigurations exist before any other system
// chart install path can transitively touch a resource the webhook validates.
//
// It runs on the Rancher server and, the same way, in the cattle-cluster-agent of downstream clusters (MCMAgent
// enabled), which runs the dashboard controllers with a `local` Cluster of its own: the chart embedded in the agent is
// the one of the same Rancher version, so the downstream webhook needs neither the rancher-charts catalog nor a pin.
// Downstream the customization arrives through the rancher-config ConfigMap (see systemtemplate.WebhookConfigMapTemplate).
func Register(ctx context.Context, wContext *wrangler.Context, registryOverride string) error {
	// The chart is part of this repository and embedded in the binary: packaged here with the version of this build,
	// which is the version of the chart and of its image.
	rancherVersion := rancherversion.Version
	if webhook.BuildVersion != "" {
		rancherVersion = webhook.BuildVersion
	}
	name, version, tgz, err := webhook.Package(rancherVersion, os.Getenv(imageEnv))
	if err != nil {
		return fmt.Errorf("failed to package the %s chart: %w", chart.WebhookChartName, err)
	}
	embedded.RegisterLocal(name, version, tgz)
	logrus.Infof("[webhookchart] installing %s %s from the embedded chart", name, version)

	h := &handler{
		manager:          wContext.SystemChartsManager,
		chartsConfig:     chart.RancherConfigGetter{ConfigCache: wContext.Core.ConfigMap().Cache()},
		registryOverride: registryOverride,
		clusterCache:     wContext.Mgmt.Cluster().Cache(),
		clusters:         wContext.Mgmt.Cluster(),
		version:          version,
	}
	h.imageRepository, _ = webhook.SplitImage(rancherVersion, os.Getenv(imageEnv))

	// The chart has no ClusterRepo to be triggered through: the local cluster stands in as the object whose changes
	// trigger the install. Installing is idempotent, the system charts manager does nothing for an unchanged chart.
	wContext.Mgmt.Cluster().OnChange(ctx, "bootstrap-webhook-chart-cluster", h.onCluster)
	relatedresource.WatchClusterScoped(ctx, "bootstrap-webhook-chart-settings", relatedSettings,
		wContext.Mgmt.Cluster(), wContext.Mgmt.Setting())
	relatedresource.WatchClusterScoped(ctx, "bootstrap-webhook-chart-features", relatedFeatures,
		wContext.Mgmt.Cluster(), wContext.Mgmt.Feature())
	// Values of the rancher-config ConfigMap (and the priority class of the custom values ConfigMap) are applied when
	// they change, without restarting anything.
	relatedresource.WatchClusterScoped(ctx, "bootstrap-webhook-chart-configmaps", relatedConfigMaps,
		wContext.Mgmt.Cluster(), wContext.Core.ConfigMap())

	return nil
}

type handler struct {
	sync.Mutex
	manager          chart.Manager
	chartsConfig     chart.RancherConfigGetter
	registryOverride string
	clusterCache     mgmtcontrollers.ClusterCache
	clusters         mgmtcontrollers.ClusterController
	// version is the version of the embedded chart.
	version string
	// imageRepository is the repository of the image baked into the chart.
	imageRepository string
}

// onCluster installs the chart whenever the local cluster, or a setting or feature the chart depends on, changes.
func (h *handler) onCluster(_ string, obj *v3.Cluster) (*v3.Cluster, error) {
	if obj == nil || obj.DeletionTimestamp != nil || obj.Name != localClusterName {
		return obj, nil
	}
	return obj, h.ensureChart()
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

	if features.MCMAgent.Enabled() {
		// Downstream, the release may come from the systemcharts path of older builds, which always passed
		// image.repository as a value; values are merged with the ones of the release, so it would win over the chart's
		// image. Passing the repository the chart has as its default replaces it. (Not cleared with null: on a fresh
		// install Helm takes null as "delete the chart's default" and the image ends up without a repository.) The tag is
		// only in the chart. On the server this is not needed: webhookchart never passed the repository there, and doing
		// it would leave it in the release on a rollback.
		values["image"] = map[string]interface{}{"repository": h.imageRepository}
	}

	var installImageOverride string
	if h.registryOverride != "" {
		installImageOverride = h.registryOverride + "/" + settings.ShellImage.Get()
		values["image"] = map[string]interface{}{
			"repository": h.registryOverride + "/rancher/rancher-webhook",
		}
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
	err = h.manager.EnsureEmbedded(namespace.System, chart.WebhookChartName, chart.WebhookChartName,
		h.version, values, true, installImageOverride)
	if err != nil {
		return fmt.Errorf("failed to install rancher-webhook chart: %w", err)
	}

	if !features.MCMAgent.Enabled() {
		// Downstream, the customization is not on the (local) Cluster but pushed by Rancher, which tracks what it applied.
		if err := h.updateAppliedWebhookCustomization(); err != nil {
			// Log but do not block chart reconciliation — status is best-effort.
			logrus.Warnf("[webhookchart] failed to update applied webhook customization status: %v", err)
		}
	}

	return nil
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
// func(namespace, name string, obj runtime.Object) ([]relatedresource.Key, error). They map a change of a setting or
// feature the chart depends on to the local cluster, which triggers the install.
func relatedSettings(_, _ string, obj runtime.Object) ([]relatedresource.Key, error) {
	if s, ok := obj.(*v3.Setting); ok {
		if _, ok := watchedSettings[s.Name]; ok {
			return []relatedresource.Key{{Name: localClusterName}}, nil
		}
	}
	return nil, nil
}

func relatedConfigMaps(_, _ string, obj runtime.Object) ([]relatedresource.Key, error) {
	if cm, ok := obj.(*corev1.ConfigMap); ok && cm.Namespace == namespace.System &&
		(cm.Name == chart.CustomValueMapName || cm.Name == settings.ConfigMapName.Get()) {
		return []relatedresource.Key{{Name: localClusterName}}, nil
	}
	return nil, nil
}

func relatedFeatures(_, _ string, obj runtime.Object) ([]relatedresource.Key, error) {
	if _, ok := obj.(*v3.Feature); ok {
		return []relatedresource.Key{{Name: localClusterName}}, nil
	}
	return nil, nil
}
