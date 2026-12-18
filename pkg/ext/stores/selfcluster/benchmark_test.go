package selfcluster

import (
	"testing"

	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread/selfreadtest"
)

func BenchmarkClusterStoreList(b *testing.B) {
	clusters, _, rbac := selfreadtest.BenchmarkFixture()
	store := New(selfreadtest.NewClusterCache(b, clusters...), selfreadtest.NewAccessStore(b, rbac...), selfreadtest.Synced())
	ctx := selfreadtest.UserContext(selfreadtest.User("u-alice", "okta_group://everyone"), "")

	selfreadtest.BenchmarkList(ctx, b, store)
}
