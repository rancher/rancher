package healthsyncer

import (
	"context"
	"reflect"
	"time"

	"github.com/pkg/errors"
	apimgmtv3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	pkgcluster "github.com/rancher/rancher/pkg/cluster"
	mgmtcontrollers "github.com/rancher/rancher/pkg/generated/norman/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/types/config"
	"github.com/rancher/wrangler/v3/pkg/ticker"
	"github.com/sirupsen/logrus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	typedv1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
)

const (
	syncInterval = 15 * time.Second
)

type ClusterControllerLifecycle interface {
	Stop(cluster *apimgmtv3.Cluster)
}

type HealthSyncer struct {
	ctx               context.Context
	clusterName       string
	clusterUID        types.UID
	clusterLister     mgmtcontrollers.ClusterLister
	clusters          mgmtcontrollers.ClusterInterface
	unversionedClient rest.Interface
}

func Register(ctx context.Context, workload *config.UserContext) {
	h := &HealthSyncer{
		ctx:               ctx,
		clusterName:       workload.ClusterName,
		clusterUID:        workload.ClusterUID,
		clusterLister:     workload.Management.Management.Clusters("").Controller().Lister(),
		clusters:          workload.Management.Management.Clusters(""),
		unversionedClient: workload.UnversionedClient,
	}

	go h.syncHealth(ctx, syncInterval)
}

func (h *HealthSyncer) syncHealth(ctx context.Context, syncHealth time.Duration) {
	for range ticker.Context(ctx, syncHealth) {
		err := h.updateClusterHealth()
		if err != nil && !apierrors.IsConflict(err) {
			logrus.Error(err)
		}
	}
}

// CheckAPIReadiness provides a better alternative to IsAPIUp, making use of Kubernetes' health endpoints.
// See https://kubernetes.io/docs/reference/using-api/health-checks
func CheckAPIReadiness(ctx context.Context, client rest.Interface) error {
	_, err := client.Get().AbsPath("/readyz").DoRaw(ctx)
	return err
}

// IsAPIUp checks if the Kubernetes API server is up and etcd is available.
// It gets a namespace from the API, even if not found, it means the API is up.
// It returns nil if the API is up, otherwise it returns an error.
func IsAPIUp(ctx context.Context, ns typedv1.NamespaceInterface) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if _, err := ns.Get(ctx, "kube-system", metav1.GetOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

func (h *HealthSyncer) updateClusterHealth() error {
	oldCluster, err := h.getCluster()
	if err != nil {
		return err
	}
	if !config.MatchesClusterUID(h.clusterUID, oldCluster) {
		// The cluster was removed and created again under the same name; this one isn't ours.
		logrus.Debugf("Skip updating cluster health - cluster [%s] is not the cluster these controllers were started for", h.clusterName)
		return nil
	}
	cluster := oldCluster.DeepCopy()
	if !apimgmtv3.ClusterConditionProvisioned.IsTrue(cluster) {
		logrus.Debugf("Skip updating cluster health - cluster [%s] not provisioned yet", h.clusterName)
		return nil
	}

	// cluster condition ready is set to false if connected is false, return to avoid setting it to true incorrectly
	if apimgmtv3.ClusterConditionConnected.IsFalse(cluster) {
		logrus.Debugf("Skip updating cluster condition ready - cluster agent for [%s] isn't connected yet", h.clusterName)
		return nil
	}

	// For v2prov clusters, only update Ready when the condition is not being managed by the provisioner.
	if cluster.Status.ReadyReconciling {
		logrus.Debugf("Skip updating cluster condition Ready - condition is currently reconciling [%s]", h.clusterName)
		return nil
	}

	newObj, err := apimgmtv3.ClusterConditionProbeSucceeded.Do(cluster, func() (runtime.Object, error) {
		for i := 0; ; i++ {
			err := CheckAPIReadiness(h.ctx, h.unversionedClient)
			if err == nil || i > 1 {
				return cluster, errors.Wrap(err, "cluster health check failed")
			}
			select {
			case <-h.ctx.Done():
				return cluster, err
			case <-time.After(5 * time.Second):
			}
		}
	})

	obj := newObj.(*apimgmtv3.Cluster)
	if err == nil {
		apimgmtv3.ClusterConditionWaiting.True(obj)
		apimgmtv3.ClusterConditionWaiting.Message(obj, "")
	}

	pkgcluster.SummarizeReadyCondition(obj)

	if !reflect.DeepEqual(oldCluster, obj) {
		logrus.Tracef("[healthSyncer] update cluster %s", cluster.Name)
		if _, err := h.clusters.UpdateStatus(obj); err != nil {
			return errors.Wrapf(err, "[updateClusterHealth] Failed to update cluster [%s]", cluster.Name)
		}
	}

	// Purposefully not return error.  This is so when the cluster goes unavailable we don't just keep failing
	// which will essentially keep the controller alive forever, instead of shutting down.
	return nil
}

func (h *HealthSyncer) getCluster() (*apimgmtv3.Cluster, error) {
	return h.clusterLister.Get("", h.clusterName)
}
