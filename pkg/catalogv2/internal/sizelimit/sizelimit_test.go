package sizelimit

import (
	"strings"
	"testing"

	"github.com/rancher/rancher/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadAll(t *testing.T) {
	s := settings.CatalogIconMaxSize
	t.Cleanup(func() { _ = s.Set(s.Default) })

	tests := []struct {
		name    string
		value   string
		input   string
		wantErr string
	}{
		{name: "below limit", value: "10", input: "123456789"},
		{name: "at limit", value: "10", input: "1234567890"},
		{name: "above limit", value: "10", input: "12345678901", wantErr: "content exceeds the maximum size of 10 bytes"},
		{name: "quantity suffix", value: "1Ki", input: strings.Repeat("a", 1024)},
		{name: "invalid value", value: "invalid", input: "a", wantErr: "invalid value for setting " + s.Name},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, s.Set(tt.value))
			data, err := ReadAll(strings.NewReader(tt.input), s)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.Nil(t, data)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.input, string(data))
		})
	}
}
