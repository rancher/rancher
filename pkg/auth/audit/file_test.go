//go:build !windows

package audit

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/natefinch/lumberjack.v2"
)

func TestNewLogFileDisabled(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "audit.log")

	out, err := NewLogFile(LogFileOptions{Path: path, Group: -1})
	require.NoError(t, err)
	defer out.Close()

	assert.IsType(t, &lumberjack.Logger{}, out, "group sharing disabled must use lumberjack directly")
	_, err = os.Stat(path)
	assert.True(t, os.IsNotExist(err), "file must not be created when group sharing is disabled")
}

func TestNewLogFileRequiresPath(t *testing.T) {
	t.Parallel()

	_, err := NewLogFile(LogFileOptions{Group: os.Getgid()})
	assert.Error(t, err)
}

func TestNewLogFileCreatesGroupReadableFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "nested", "audit.log")

	out, err := NewLogFile(LogFileOptions{Path: path, Group: os.Getgid()})
	require.NoError(t, err)
	defer out.Close()

	assertFile(t, path, LogFileMode, os.Getgid())
	// Missing parent directories use the same mode as lumberjack.
	assertMode(t, filepath.Dir(path), 0o755)
}

func TestNewLogFileDoesNotChangeExistingDirectory(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))
	path := filepath.Join(dir, "audit.log")

	out, err := NewLogFile(LogFileOptions{Path: path, Group: os.Getgid()})
	require.NoError(t, err)
	defer out.Close()

	assertMode(t, dir, 0o700)
	assertFile(t, path, LogFileMode, os.Getgid())
}

func TestNewLogFileFixesExistingOwnerOnlyFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "audit.log")
	require.NoError(t, os.WriteFile(path, []byte("existing\n"), 0o600))

	out, err := NewLogFile(LogFileOptions{Path: path, Group: os.Getgid()})
	require.NoError(t, err)
	defer out.Close()

	assertFile(t, path, LogFileMode, os.Getgid())
	assert.Equal(t, "existing\n", readFile(t, path), "existing contents must be kept")
}

func TestNewLogFileChownFailure(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root can set any group")
	}
	path := filepath.Join(t.TempDir(), "audit.log")

	_, err := NewLogFile(LogFileOptions{Path: path, Group: nonMemberGID(t)})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to set group")
}

func TestNewLogFileRejectsOversizedWrite(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "audit.log")
	out, err := NewLogFile(LogFileOptions{Path: path, MaxSize: 1, Group: os.Getgid()})
	require.NoError(t, err)
	defer out.Close()

	n, err := out.Write(make([]byte, megabyte+1))

	assert.Error(t, err)
	assert.Zero(t, n)
}

func TestNewLogFileRotation(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	out, err := NewLogFile(LogFileOptions{Path: path, MaxBackups: 2, MaxSize: 1, Group: os.Getgid()})
	require.NoError(t, err)
	defer out.Close()

	fillAndRotate(t, out, dir)

	assertFile(t, path, LogFileMode, os.Getgid())
	assert.Equal(t, "rotated\n", readFile(t, path))
}

// TestNewLogFileRotationCountsExistingSize checks that the size of a file left
// by a previous start counts towards rotation.
func TestNewLogFileRotationCountsExistingSize(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("a", megabyte-1)), 0o600))

	out, err := NewLogFile(LogFileOptions{Path: path, MaxBackups: 2, MaxSize: 1, Group: os.Getgid()})
	require.NoError(t, err)
	defer out.Close()

	_, err = out.Write([]byte("rotated\n"))
	require.NoError(t, err)

	assertBackups(t, dir, 1)
	assertFile(t, path, LogFileMode, os.Getgid())
	assert.Equal(t, "rotated\n", readFile(t, path))
}

// TestNewLogFileRotationUnderRestrictiveUmask covers lumberjack recreating the
// file with the previous mode filtered by the umask (0640 &^ 0077 = 0600).
// Not parallel: the umask is process-wide.
func TestNewLogFileRotationUnderRestrictiveUmask(t *testing.T) {
	oldUmask := syscall.Umask(0o077)
	defer syscall.Umask(oldUmask)

	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	out, err := NewLogFile(LogFileOptions{Path: path, MaxBackups: 2, MaxSize: 1, Group: os.Getgid()})
	require.NoError(t, err)
	defer out.Close()
	assertFile(t, path, LogFileMode, os.Getgid())

	fillAndRotate(t, out, dir)

	assertFile(t, path, LogFileMode, os.Getgid())
}

// TestNewLogFileRotationKeepsDifferentGroup uses a group other than the
// writer's primary group, as in the default chart (root writer, sidecar group
// 65534), so a file created with the default group would fail the check.
func TestNewLogFileRotationKeepsDifferentGroup(t *testing.T) {
	t.Parallel()

	gid := otherGID(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	out, err := NewLogFile(LogFileOptions{Path: path, MaxBackups: 2, MaxSize: 1, Group: gid})
	require.NoError(t, err)
	defer out.Close()
	assertFile(t, path, LogFileMode, gid)

	fillAndRotate(t, out, dir)

	assertFile(t, path, LogFileMode, gid)
}

// TestNewLogFileRotationRecreatesDeletedFile covers lumberjack creating a new
// file as 0600 when the active file was removed.
func TestNewLogFileRotationRecreatesDeletedFile(t *testing.T) {
	t.Parallel()

	gid := otherGID(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	out, err := NewLogFile(LogFileOptions{Path: path, MaxBackups: 2, MaxSize: 1, Group: gid})
	require.NoError(t, err)
	defer out.Close()

	_, err = out.Write([]byte(strings.Repeat("a", megabyte-1)))
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))

	_, err = out.Write([]byte("rotated\n"))
	require.NoError(t, err)

	assertFile(t, path, LogFileMode, gid)
	assert.Equal(t, "rotated\n", readFile(t, path))
}

// fillAndRotate writes just under 1MB, then writes again so that the log file
// (MaxSize: 1) is rotated, and checks one backup was created.
func fillAndRotate(t *testing.T, out io.Writer, dir string) {
	t.Helper()

	_, err := out.Write([]byte(strings.Repeat("a", megabyte-1)))
	require.NoError(t, err)
	assertBackups(t, dir, 0)

	_, err = out.Write([]byte("rotated\n"))
	require.NoError(t, err)
	assertBackups(t, dir, 1)
}

func assertBackups(t *testing.T, dir string, want int) {
	t.Helper()

	backups, err := filepath.Glob(filepath.Join(dir, "audit-*.log"))
	require.NoError(t, err)
	require.Len(t, backups, want, "rotated files: %v", backups)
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

func readFile(t *testing.T, path string) string {
	t.Helper()

	body, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(body)
}

// otherGID returns a group, other than the primary group, that the process
// can assign to its files: 65534 as root, or one of the supplementary groups.
func otherGID(t *testing.T) int {
	t.Helper()

	if os.Geteuid() == 0 {
		return 65534
	}
	groups, err := os.Getgroups()
	require.NoError(t, err)
	for _, g := range groups {
		if g != os.Getgid() {
			return g
		}
	}
	t.Skip("needs root or a supplementary group")
	return -1
}

// nonMemberGID returns a group the process is not a member of.
func nonMemberGID(t *testing.T) int {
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
