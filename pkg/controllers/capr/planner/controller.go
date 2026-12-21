package planner

import (
	"context"
	"errors"
	"time"

	rkev1 "github.com/rancher/rancher/pkg/apis/rke.cattle.io/v1"
	"github.com/rancher/rancher/pkg/capr"
	caprplanner "github.com/rancher/rancher/pkg/capr/planner"
	operationcontrollers "github.com/rancher/rancher/pkg/generated/controllers/operation.cattle.io/v1alpha1"
	rkecontrollers "github.com/rancher/rancher/pkg/generated/controllers/rke.cattle.io/v1"
	plancontrollers "github.com/rancher/rancher/pkg/plan/generated/controllers/plan.cattle.io/v1alpha1"
	"github.com/rancher/rancher/pkg/wrangler"
	"github.com/rancher/wrangler/v3/pkg/condition"
	"github.com/rancher/wrangler/v3/pkg/generic"
	"github.com/rancher/wrangler/v3/pkg/relatedresource"
	"github.com/sirupsen/logrus"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	capi "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	PlannerOwnerKey             = "planner"
	byMachineSelectorFileSource = "rke.cattle.io/by-machine-selector-file-source"
)

var (
	capiScalingUpCondition   = condition.Cond("ScalingUp")
	capiScalingDownCondition = condition.Cond("ScalingDown")
	capiRollingOutCondition  = condition.Cond("RollingOut")
)

type handler struct {
	planner           *caprplanner.Planner
	controlPlanes     rkecontrollers.RKEControlPlaneController
	controlPlaneCache rkecontrollers.RKEControlPlaneCache
	beacons           plancontrollers.BeaconClient

	etcdsnapshotsaves operationcontrollers.ETCDSnapshotSaveClient
}

func Register(ctx context.Context, clients *wrangler.CAPIContext, planner *caprplanner.Planner) {
	clients.RKE.RKEControlPlane().Cache().AddIndexer(byMachineSelectorFileSource, machineSelectorFileSourceIndexer)
	h := handler{
		planner:           planner,
		controlPlanes:     clients.RKE.RKEControlPlane(),
		controlPlaneCache: clients.RKE.RKEControlPlane().Cache(),
		beacons:           clients.Plan.Beacon(),
		etcdsnapshotsaves: clients.Operation.ETCDSnapshotSave(),
	}
	rkecontrollers.RegisterRKEControlPlaneStatusHandler(ctx, clients.RKE.RKEControlPlane(), "", "planner", h.OnChange)
	relatedresource.Watch(ctx, "planner", h.resolvePlannerKeys, clients.RKE.RKEControlPlane(), clients.Core.Secret(), clients.CAPI.Machine(), clients.Core.ConfigMap())
}

func fileSourceIndexKey(kind, namespace, name string) string {
	return kind + "/" + namespace + "/" + name
}

// machineSelectorFileSourceIndexer indexes control planes by their referenced Secrets and
// ConfigMaps so source changes can enqueue affected control planes without scanning them all,
// even when authorization uses a label selector instead of explicit cluster names.
func machineSelectorFileSourceIndexer(cp *rkev1.RKEControlPlane) ([]string, error) {
	var keys []string
	for _, msf := range cp.Spec.MachineSelectorFiles {
		for _, source := range msf.FileSources {
			if source.Secret.Name != "" {
				keys = append(keys, fileSourceIndexKey("secret", cp.Namespace, source.Secret.Name))
			}
			if source.ConfigMap.Name != "" {
				keys = append(keys, fileSourceIndexKey("configmap", cp.Namespace, source.ConfigMap.Name))
			}
		}
	}
	// Referencing the same Secret or ConfigMap in multiple entries produces repeated keys.
	// No need to dedupe, the cache index still returns each control plane only once for a given source.
	return keys, nil
}

func authorizedClusterNameKeys(obj metav1.Object) []relatedresource.Key {
	authorizedObjects := obj.GetAnnotations()[capr.AuthorizedObjectAnnotation]
	if authorizedObjects == "" {
		return nil
	}
	var keys []relatedresource.Key
	for _, clusterName := range capr.AuthorizedClusterNames(authorizedObjects) {
		keys = append(keys, relatedresource.Key{Namespace: obj.GetNamespace(), Name: clusterName})
	}
	return keys
}

func (h *handler) referencingControlPlaneKeys(kind, namespace, name string) ([]relatedresource.Key, error) {
	controlPlanes, err := h.controlPlaneCache.GetByIndex(byMachineSelectorFileSource, fileSourceIndexKey(kind, namespace, name))
	if err != nil {
		return nil, err
	}
	var keys []relatedresource.Key
	for _, cp := range controlPlanes {
		keys = append(keys, relatedresource.Key{Namespace: cp.Namespace, Name: cp.Name})
	}
	return keys, nil
}

func (h *handler) resolvePlannerKeys(namespace, name string, obj runtime.Object) ([]relatedresource.Key, error) {
	switch resource := obj.(type) {
	case *corev1.Secret:
		var keys []relatedresource.Key
		if clusterName := resource.Labels[capr.ClusterNameLabel]; clusterName != "" {
			logrus.Tracef("[planner] rkecluster %s/%s enqueue triggered by secret %s/%s", resource.Namespace, clusterName, resource.Namespace, resource.Name)
			keys = append(keys, relatedresource.Key{Namespace: resource.Namespace, Name: clusterName})
		}
		keys = append(keys, authorizedClusterNameKeys(resource)...)
		referencingKeys, err := h.referencingControlPlaneKeys("secret", resource.Namespace, resource.Name)
		return append(keys, referencingKeys...), err
	case *corev1.ConfigMap:
		keys := authorizedClusterNameKeys(resource)
		referencingKeys, err := h.referencingControlPlaneKeys("configmap", resource.Namespace, resource.Name)
		return append(keys, referencingKeys...), err
	case *capi.Machine:
		if clusterName := resource.Labels[capi.ClusterNameLabel]; clusterName != "" {
			logrus.Tracef("[planner] rkecluster %s/%s enqueue triggered by machine %s/%s", resource.Namespace, clusterName, resource.Namespace, resource.Name)
			return []relatedresource.Key{{Namespace: resource.Namespace, Name: clusterName}}, nil
		}
	}
	return nil, nil
}

func (h *handler) OnChange(cp *rkev1.RKEControlPlane, status rkev1.RKEControlPlaneStatus) (rkev1.RKEControlPlaneStatus, error) {
	logrus.Debugf("[planner] rkecluster %s/%s: handler WaitForClient called", cp.Namespace, cp.Name)
	if !cp.DeletionTimestamp.IsZero() {
		return status, nil
	}

	beacon, err := h.beacons.Get(cp.Namespace, cp.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		logrus.Debugf("[planner] rkecluster %s/%s: waiting for beacon to be created", cp.Namespace, cp.Name)
		h.controlPlanes.EnqueueAfter(cp.Namespace, cp.Name, 5*time.Second)
		return status, nil
	} else if err != nil {
		return status, err
	}

	if beacon.Status.Owner == "" {
		beacon = beacon.DeepCopy()
		beacon.Status.Owner = PlannerOwnerKey
		beacon, err = h.beacons.UpdateStatus(beacon)
		if err != nil {
			return status, err
		}
	} else if beacon.Status.Owner != PlannerOwnerKey {
		logrus.Debugf("[planner] rkecluster %s/%s: waiting to acquire beacon", cp.Namespace, cp.Name)
		h.controlPlanes.EnqueueAfter(cp.Namespace, cp.Name, 5*time.Second)
		return status, nil
	}

	// With the upcoming CAPI v1beta2, status objects were changed to add new fields and conditions. Unfortunately, for
	// clusters without machine deployments or machine pools, the controlplane MUST have the `ScalingUp`, `ScalingDown`,
	// and `RollingOut` conditions. See https://github.com/kubernetes-sigs/cluster-api/issues/11820.
	scalingUpFound := false
	scalingDownFound := false
	rollingOutFound := false

	for _, cond := range status.Conditions {
		if cond.Type == string(capiScalingUpCondition) {
			scalingUpFound = true
		} else if cond.Type == string(capiScalingDownCondition) {
			scalingDownFound = true
		} else if cond.Type == string(capiRollingOutCondition) {
			rollingOutFound = true
		}
	}

	if !scalingUpFound || !scalingDownFound || !rollingOutFound {
		logrus.Debugf("[planner] rkecluster %s/%s: setting CAPI v1beta2 conditions", cp.Namespace, cp.Name)
		capiScalingUpCondition.False(&status)
		capiScalingDownCondition.False(&status)
		capiRollingOutCondition.False(&status)
		return status, nil
	}

	status.ObservedGeneration = cp.Generation

	logrus.Debugf("[planner] rkecluster %s/%s: calling planner process", cp.Namespace, cp.Name)
	status, err = h.planner.Process(cp, status)
	if err != nil {
		// planner.Process can encounter 3 types of errors:
		// * planner.errWaiting - This is an error that indicates we are waiting for something, and will not re-enqueue the object
		// * generic.ErrSkip - These will cause the object to be re-enqueued after 5 seconds.
		// * error - All other errors. This should be an actual error during planner processing.
		if caprplanner.IsErrWaiting(err) {
			logrus.Infof("[planner] rkecluster %s/%s: %v", cp.Namespace, cp.Name, err)
			capr.Ready.SetStatus(&status, "Unknown")
			capr.Ready.Message(&status, err.Error())
			capr.Ready.Reason(&status, "Waiting")
			// Set err to nil so planner doesn't automatically re-enqueue the object, as we're waiting.
			// If the Reconciled condition is already true and the error was NOT an errIgnore/ErrSkip/ErrWaiting and the status.AppliedSpec (from planner.Process) does not match the controlplane spec, set reconciled to unknown.
			if !equality.Semantic.DeepEqual(cp.Spec, status.AppliedSpec) {
				capr.Reconciled.SetStatus(&status, "Unknown")
				capr.Reconciled.Message(&status, "RKEControlPlane has not been fully reconciled yet")
				capr.Reconciled.Reason(&status, "Waiting")
			}
			return status, nil
		}
		if errors.Is(err, generic.ErrSkip) {
			logrus.Debugf("[planner] rkecluster %s/%s: ErrSkip: %v", cp.Namespace, cp.Name, err)
			h.controlPlanes.EnqueueAfter(cp.Namespace, cp.Name, 5*time.Second)
			return status, err
		}
		// An actual error occurred, so set the Ready and Reconciled conditions to this error.
		// Return a nil error so the status handler persists these conditions instead of
		// reverting the status; re-enqueue explicitly to retry the failed processing.
		logrus.Errorf("[planner] rkecluster %s/%s: error during plan processing: %v", cp.Namespace, cp.Name, err)
		capr.Ready.SetError(&status, "", err)
		capr.Reconciled.SetError(&status, "", err)
		h.controlPlanes.EnqueueAfter(cp.Namespace, cp.Name, 5*time.Second)
		return status, nil
	}
	// No error encountered during planner.Process
	logrus.Debugf("[planner] rkecluster %s/%s: reconciliation complete", cp.Namespace, cp.Name)

	beacon = beacon.DeepCopy()
	beacon.Status.Owner = ""
	_, err = h.beacons.UpdateStatus(beacon)
	if err != nil {
		return status, err
	}

	capr.Ready.True(&status)
	capr.Ready.Message(&status, "")
	capr.Ready.Reason(&status, "")
	capr.Stable.True(&status)
	capr.Stable.Message(&status, "")
	capr.Stable.Reason(&status, "")
	status.AppliedSpec = &cp.Spec
	capr.Reconciled.True(&status)
	capr.Reconciled.Message(&status, "")
	capr.Reconciled.Reason(&status, "")
	return status, nil
}
