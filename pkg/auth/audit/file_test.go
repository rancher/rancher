//go:build !windows

package audit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/natefinch/lumberjack.v2"
)

func TestPrepareLogFileDisabled(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "audit.log")

	require.NoError(t, PrepareLogFile(path, -1))

	_, err := os.Stat(path)
	assert.True(t, os.IsNotExist(err), "file must not be created when group sharing is disabled")
}

func TestPrepareLogFileRequiresPath(t *testing.T) {
	t.Parallel()

	assert.Error(t, PrepareLogFile("", os.Getgid()))
}

func TestPrepareLogFileCreatesGroupReadableFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "audit.log")

	require.NoError(t, PrepareLogFile(path, os.Getgid()))

	assertFile(t, path, LogFileMode, os.Getgid())
	// Missing parent directories use the same mode as lumberjack.
	assertMode(t, filepath.Dir(path), 0o755)
}

func TestPrepareLogFileDoesNotChangeExistingDirectory(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))
	path := filepath.Join(dir, "audit.log")

	require.NoError(t, PrepareLogFile(path, os.Getgid()))

	assertMode(t, dir, 0o700)
	assertFile(t, path, LogFileMode, os.Getgid())
}

func TestPrepareLogFileFixesExistingOwnerOnlyFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "audit.log")
	require.NoError(t, os.WriteFile(path, []byte("existing\n"), 0o600))

	require.NoError(t, PrepareLogFile(path, os.Getgid()))

	assertFile(t, path, LogFileMode, os.Getgid())
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "existing\n", string(body), "existing contents must be kept")
}

func TestPrepareLogFileChownFailure(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root can set any group")
	}
	gid := unusedGID(t)
	path := filepath.Join(t.TempDir(), "audit.log")

	err := PrepareLogFile(path, gid)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to set group")
}

func TestPrepareLogFileSetsGroupAsRoot(t *testing.T) {
	t.Parallel()

	if os.Geteuid() != 0 {
		t.Skip("changing to an arbitrary group requires root")
	}
	const gid = 65534
	path := filepath.Join(t.TempDir(), "audit.log")

	require.NoError(t, PrepareLogFile(path, gid))

	assertFile(t, path, LogFileMode, gid)
}

// TestPrepareLogFileSurvivesLumberjackRotation checks the lumberjack behaviour
// PrepareLogFile relies on: a rotated file keeps the mode and group of the
// previous one. If a lumberjack update changes this, the test fails.
func TestPrepareLogFileSurvivesLumberjackRotation(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	require.NoError(t, PrepareLogFile(path, os.Getgid()))

	logger := &lumberjack.Logger{
		Filename:   path,
		MaxBackups: 2,
		MaxSize:    1, // megabytes
	}
	defer logger.Close()

	_, err := logger.Write([]byte(strings.Repeat("a", 1024*1024-1)))
	require.NoError(t, err)
	assertFile(t, path, LogFileMode, os.Getgid())

	// This write goes over MaxSize and makes lumberjack rotate the file.
	_, err = logger.Write([]byte("rotated\n"))
	require.NoError(t, err)

	backups, err := filepath.Glob(filepath.Join(dir, "audit-*.log"))
	require.NoError(t, err)
	require.Len(t, backups, 1, "expected exactly one rotated file")

	assertFile(t, path, LogFileMode, os.Getgid())
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "rotated\n", string(body))
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, want, info.Mode().Perm(), "mode of %s", path)
}

func assertFile(t *testing.T, path string, wantMode os.FileMode, wantGID int) {
	t.Helper()

	assertMode(t, path, wantMode)
	info, err := os.Stat(path)
	require.NoError(t, err)
	gid, ok := fileGID(info)
	require.True(t, ok)
	assert.Equal(t, wantGID, gid, "group of %s", path)
}

// unusedGID returns a group the current user is not a member of.
func unusedGID(t *testing.T) int {
	t.Helper()

	groups, err := os.Getgroups()
	require.NoError(t, err)
	member := map[int]bool{os.Getgid(): true}
	for _, g := range groups {
		member[g] = true
	}
	for gid := 65000; gid < 66000; gid++ {
		if !member[gid] {
			return gid
		}
	}
	t.Skip("no unused group found")
	return -1
}
