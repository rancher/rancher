package rancher

import (
	"testing"

	v3 "github.com/rancher/rancher/pkg/apis/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/ext/stores"
	mgmtcontrollers "github.com/rancher/rancher/pkg/generated/controllers/management.cattle.io/v3"
	"github.com/rancher/rancher/pkg/wrangler"
	"github.com/rancher/steve/pkg/sqlcache/informer/factory"
	corecontrollers "github.com/rancher/wrangler/v3/pkg/generated/controllers/core/v1"
	"github.com/rancher/wrangler/v3/pkg/generic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
)

type fakeMgmt struct {
	mgmtcontrollers.Interface
}

func (fakeMgmt) Preference() mgmtcontrollers.PreferenceController { return fakePreferences{} }

type fakePreferences struct {
	mgmtcontrollers.PreferenceController
}

func (fakePreferences) Cache() generic.CacheInterface[*v3.Preference] { return nil }

type fakeCore struct {
	corecontrollers.Interface
}

func (fakeCore) Secret() corecontrollers.SecretController { return fakeSecrets{} }

type fakeSecrets struct {
	corecontrollers.SecretController
}

func (fakeSecrets) Cache() generic.CacheInterface[*corev1.Secret] { return fakeSecretCache{} }

type fakeSecretCache struct {
	generic.CacheInterface[*corev1.Secret]
}

func (fakeSecretCache) AddIndexer(string, generic.Indexer[*corev1.Secret]) {}

func TestSteveOptionsExcludeSelfClusterProjectAndNamespace(t *testing.T) {
	t.Parallel()
	wranglerContext := &wrangler.Context{Mgmt: fakeMgmt{}, Core: fakeCore{}}

	got := steveOptions(wranglerContext, &Options{}, nil, nil, false, factory.CacheFactoryOptions{})

	require.NotNil(t, got)
	assert.Equal(t, stores.SteveExcludedGroupResources, got.ExcludedGroupResources)
	assert.Len(t, got.ExcludedGroupResources, 3)
}
