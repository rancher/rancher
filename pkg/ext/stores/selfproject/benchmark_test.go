package selfproject

import (
	"testing"

	"github.com/rancher/rancher/pkg/ext/stores/internal/selfread/selfreadtest"
)

func BenchmarkProjectStoreList(b *testing.B) {
	_, projects, rbac := selfreadtest.BenchmarkFixture()
	store := New(selfreadtest.NewProjectCache(b, projects...), selfreadtest.NewAccessStore(b, rbac...), selfreadtest.Synced())
	ctx := selfreadtest.UserContext(selfreadtest.User("u-alice", "okta_group://everyone"), "")

	selfreadtest.BenchmarkList(ctx, b, store)
}
