package selfread

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestResourceVersionOptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		list    *metainternalversion.ListOptions
		get     *metav1.GetOptions
		wantErr bool
	}{
		{name: "ListWithoutOptions"},
		{name: "ListWithAnEmptyResourceVersion", list: &metainternalversion.ListOptions{}},
		{name: "ListWithResourceVersionZero", list: &metainternalversion.ListOptions{ResourceVersion: "0"}},
		{name: "ListWithResourceVersionZeroNotOlderThan", list: &metainternalversion.ListOptions{ResourceVersion: "0",
			ResourceVersionMatch: metav1.ResourceVersionMatchNotOlderThan}},
		{name: "ListWithAResourceVersion", list: &metainternalversion.ListOptions{ResourceVersion: "5"}, wantErr: true},
		{name: "ListWithAnExactResourceVersion", list: &metainternalversion.ListOptions{ResourceVersion: "5",
			ResourceVersionMatch: metav1.ResourceVersionMatchExact}, wantErr: true},
		{name: "ListWithAResourceVersionNotOlderThan", list: &metainternalversion.ListOptions{ResourceVersion: "5",
			ResourceVersionMatch: metav1.ResourceVersionMatchNotOlderThan}, wantErr: true},
		{name: "GetWithAnEmptyResourceVersion", get: &metav1.GetOptions{}},
		{name: "GetWithResourceVersionZero", get: &metav1.GetOptions{ResourceVersion: "0"}},
		{name: "GetWithAResourceVersion", get: &metav1.GetOptions{ResourceVersion: "5"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var err error
			if test.get != nil {
				err = CheckGetOptions(test.get)
			} else {
				_, err = ParseListOptions(test.list, false, "")
			}
			if !test.wantErr {
				assert.NoError(t, err)
				return
			}
			var status apierrors.APIStatus
			require.ErrorAs(t, err, &status)
			assert.Equal(t, int32(http.StatusBadRequest), status.Status().Code)
		})
	}

	t.Run("GetWithoutOptions", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, CheckGetOptions(nil))
	})
}
