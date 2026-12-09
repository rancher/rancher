package sizelimit

import (
	"fmt"
	"io"
	"math"

	"github.com/rancher/rancher/pkg/settings"
)

// ReadAll reads from r until EOF and returns an error if the content is larger than the size configured by s.
func ReadAll(r io.Reader, s settings.Setting) ([]byte, error) {
	limit, err := s.GetQuantityAsInt64(math.MaxInt64)
	if err != nil {
		return nil, fmt.Errorf("invalid value for setting %s: %w", s.Name, err)
	}
	data, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil {
		return nil, fmt.Errorf("failed to read data: %w", err)
	}
	if n, _ := io.ReadFull(r, make([]byte, 1)); n > 0 {
		return nil, fmt.Errorf("content exceeds the maximum size of %d bytes defined by setting %s", limit, s.Name)
	}
	return data, nil
}
