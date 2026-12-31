package stores

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestSteveExcludedGroupResources(t *testing.T) {
	t.Parallel()
	assert.ElementsMatch(t, []schema.GroupResource{
		{Group: "ext.cattle.io", Resource: "selfclusters"},
		{Group: "ext.cattle.io", Resource: "selfprojects"},
		{Group: "ext.cattle.io", Resource: "selfnamespaces"},
	}, SteveExcludedGroupResources)
}
