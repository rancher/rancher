package stores

import (
	"fmt"

	extv1 "github.com/rancher/rancher/pkg/apis/ext.cattle.io/v1"
	"github.com/rancher/rancher/pkg/clustermanager"
	"github.com/rancher/rancher/pkg/ext/stores/groupmembershiprefreshrequest"
	"github.com/rancher/rancher/pkg/ext/stores/kubeconfig"
	"github.com/rancher/rancher/pkg/ext/stores/passwordchangerequest"
	"github.com/rancher/rancher/pkg/ext/stores/selfcluster"
	"github.com/rancher/rancher/pkg/ext/stores/selfnamespace"
	"github.com/rancher/rancher/pkg/ext/stores/selfproject"
	"github.com/rancher/rancher/pkg/ext/stores/selfuser"
	"github.com/rancher/rancher/pkg/ext/stores/tokens"
	"github.com/rancher/rancher/pkg/ext/stores/useractivity"
	"github.com/rancher/rancher/pkg/features"
	"github.com/rancher/rancher/pkg/wrangler"
	steveext "github.com/rancher/steve/pkg/ext"
	"github.com/rancher/steve/pkg/resources/ownership"
	"github.com/sirupsen/logrus"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/registry/rest"
	"k8s.io/client-go/tools/cache"
)

// SteveExcludedGroupResources lists the ext types Steve must not serve at /v1. Steve would serve
// them from a cache filled with Rancher's own identity, and these stores filter what they return
// per caller.
var SteveExcludedGroupResources = []schema.GroupResource{
	extv1.Resource(selfcluster.PluralName),
	extv1.Resource(selfproject.PluralName),
	extv1.Resource(selfnamespace.PluralName),
}

// InstallStores installs the ext stores in server. The SelfNamespace store reads the cluster
// manager from managers once it is set.
func InstallStores(
	server *steveext.ExtensionAPIServer,
	wranglerContext *wrangler.Context,
	scheme *runtime.Scheme,
	managers *clustermanager.Holder,
) error {
	steveext.AddToScheme(scheme)
	extv1.AddToScheme(scheme)

	err := server.Install(
		extv1.UserActivityResourceName,
		useractivity.GVK,
		useractivity.New(wranglerContext, server.GetAuthorizer()),
	)
	if err != nil {
		return fmt.Errorf("unable to install useractivity store: %w", err)
	}
	logrus.Infof("Successfully installed useractivity store")

	if err := server.Install(
		tokens.PluralName,
		tokens.GVK,
		tokens.NewFromWrangler(wranglerContext, server.GetAuthorizer()),
	); err != nil {
		return fmt.Errorf("unable to install %s store: %w", tokens.SingularName, err)
	}
	logrus.Infof("Successfully installed %s store", tokens.SingularName)

	// Tokens are stored in a single steve SQLite table shared by all users
	// (populated by rancher's own service account, which is admin), but
	// this store scopes list/get visibility to the requesting user via
	// UserIDLabel. Register that scoping with steve so its /v1 list and
	// /v1/count endpoints for tokens apply the same per-user filter this
	// store applies -- see rancher/rancher#56849.
	ownership.Register(tokens.GVK, ownership.NewUserIDLabelFilter(tokens.UserIDLabel))

	kubeconfigGVK := extv1.SchemeGroupVersion.WithKind(kubeconfig.Kind)
	if err := server.Install(
		extv1.KubeconfigResourceName,
		kubeconfigGVK,
		kubeconfig.New(features.MCM.Enabled(), wranglerContext, server.GetAuthorizer()),
	); err != nil {
		return fmt.Errorf("unable to install %s store: %w", kubeconfig.Singular, err)
	}
	logrus.Infof("Successfully installed %s store", kubeconfig.Singular)

	// See the Token registration above -- same per-user scoping applies to
	// Kubeconfigs.
	ownership.Register(kubeconfigGVK, ownership.NewUserIDLabelFilter(kubeconfig.UserIDLabel))

	if err = server.Install(
		extv1.PasswordChangeRequestResourceName,
		passwordchangerequest.GVK,
		passwordchangerequest.New(wranglerContext, server.GetAuthorizer()),
	); err != nil {
		return fmt.Errorf("unable to install %s store: %w", passwordchangerequest.SingularName, err)
	}
	logrus.Infof("Successfully installed %s store", passwordchangerequest.SingularName)

	groupMembershipRefreshStore, err := groupmembershiprefreshrequest.New(wranglerContext, server.GetAuthorizer())
	if err != nil {
		return fmt.Errorf("unable to create %s store: %w", groupmembershiprefreshrequest.SingularName, err)
	}

	if err = server.Install(
		extv1.GroupMembershipRefreshRequestResourceName,
		groupmembershiprefreshrequest.GVK,
		groupMembershipRefreshStore,
	); err != nil {
		return fmt.Errorf("unable to install %s store: %w", groupmembershiprefreshrequest.SingularName, err)
	}
	logrus.Infof("Successfully installed %s store", groupmembershiprefreshrequest.SingularName)

	if err = server.Install(
		extv1.SelfUserResourceName,
		selfuser.GVK,
		selfuser.New(),
	); err != nil {
		return fmt.Errorf("unable to install %s store: %w", selfuser.SingularName, err)
	}
	logrus.Infof("Successfully installed %s store", selfuser.SingularName)

	mcmEnabled := features.MCM.Enabled()
	if err = installSelfReadStores(server, wranglerContext, scheme, mcmEnabled, managers); err != nil {
		return err
	}
	if mcmEnabled {
		logrus.Infof("Successfully installed the SelfCluster, SelfProject and SelfNamespace stores")
	} else {
		logrus.Infof("Successfully installed the SelfCluster store")
	}

	return nil
}

// installer installs a store in the ext API server.
type installer interface {
	Install(resourceName string, gvk schema.GroupVersionKind, storage rest.Storage) error
}

// installSelfReadStores installs the SelfCluster store and, with MCM, the SelfProject and
// SelfNamespace stores. Without MCM the projects CRD isn't installed and no cluster manager exists,
// so those two stores are left out and their caches are never requested.
func installSelfReadStores(server installer, wranglerContext *wrangler.Context, scheme *runtime.Scheme,
	mcmEnabled bool, managers *clustermanager.Holder) error {
	// Every store reads the RBAC caches behind the access set.
	common := []cache.InformerSynced{
		wranglerContext.RBAC.ClusterRole().Informer().HasSynced,
		wranglerContext.RBAC.ClusterRoleBinding().Informer().HasSynced,
		wranglerContext.RBAC.Role().Informer().HasSynced,
		wranglerContext.RBAC.RoleBinding().Informer().HasSynced,
	}
	clusters := wranglerContext.Mgmt.Cluster()
	withClusters := append([]cache.InformerSynced{clusters.Informer().HasSynced}, common...)

	if err := installSelfReadStore(server, scheme, selfcluster.PluralName, selfcluster.GVK,
		selfcluster.New(clusters.Cache(), wranglerContext.ASL, withClusters),
		selfcluster.FieldLabelConversion); err != nil {
		return err
	}
	if !mcmEnabled {
		return nil
	}

	projects := wranglerContext.Mgmt.Project()
	withProjects := append([]cache.InformerSynced{projects.Informer().HasSynced}, common...)
	if err := installSelfReadStore(server, scheme, selfproject.PluralName, selfproject.GVK,
		selfproject.New(projects.Cache(), wranglerContext.ASL, withProjects),
		selfproject.FieldLabelConversion); err != nil {
		return err
	}

	getManager := func() selfnamespace.DownstreamGetter {
		if manager := managers.Get(); manager != nil {
			return manager
		}
		return nil
	}
	return installSelfReadStore(server, scheme, selfnamespace.PluralName, selfnamespace.GVK,
		selfnamespace.New(clusters.Cache(), wranglerContext.ASL, getManager, withClusters),
		selfnamespace.FieldLabelConversion)
}

func installSelfReadStore(server installer, scheme *runtime.Scheme, resource string, gvk schema.GroupVersionKind,
	store rest.Storage, conversion runtime.FieldLabelConversionFunc) error {
	if err := scheme.AddFieldLabelConversionFunc(gvk, conversion); err != nil {
		return fmt.Errorf("adding field label conversion for %s: %w", resource, err)
	}
	if err := server.Install(resource, gvk, store); err != nil {
		return fmt.Errorf("installing %s store: %w", resource, err)
	}
	return nil
}
