package embedded

import (
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGet(t *testing.T) {
	assert.False(t, Has("nonexistent", "1.0.0"))

	rc, ok := Get("nonexistent", "1.0.0")
	assert.False(t, ok)
	assert.Nil(t, rc)
}

func TestLocal(t *testing.T) {
	_, ok := LocalVersion("local-test")
	assert.False(t, ok)

	RegisterLocal("local-test", "2.17.0", []byte("tgz"))

	v, ok := LocalVersion("local-test")
	assert.True(t, ok)
	assert.Equal(t, "2.17.0", v)
	assert.True(t, Has("local-test", "2.17.0"))
	assert.False(t, Has("local-test", "2.17.1"))

	rc, ok := Get("local-test", "2.17.0")
	assert.True(t, ok)
	b, _ := io.ReadAll(rc)
	assert.Equal(t, "tgz", string(b))
}
