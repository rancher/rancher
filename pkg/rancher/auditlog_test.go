package rancher

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareAuditLogPathCreatesReadableFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "rancher-api-audit.log")

	if err := prepareAuditLogPath(path); err != nil {
		t.Fatalf("prepareAuditLogPath() error = %v", err)
	}

	assertMode(t, path, auditLogFileMode)
	assertMode(t, filepath.Dir(path), auditLogDirMode)
}

func TestPrepareAuditLogPathRelaxesExistingOwnerOnlyFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("Chmod(dir) error = %v", err)
	}
	path := filepath.Join(dir, "rancher-api-audit.log")
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if err := prepareAuditLogPath(path); err != nil {
		t.Fatalf("prepareAuditLogPath() error = %v", err)
	}

	assertMode(t, path, auditLogFileMode)
	assertMode(t, dir, auditLogDirMode)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if string(body) != "old\n" {
		t.Fatalf("existing log contents = %q", body)
	}
}

func TestSidecarReadableAuditLogKeepsFileReadable(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "rancher-api-audit.log")

	logger := newSidecarReadableAuditLog(path, 1, 1, 100)
	defer logger.Close()

	if _, err := logger.Write([]byte(`{"audit":true}` + "\n")); err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	assertMode(t, path, auditLogFileMode)
}

func TestSidecarReadableAuditLogKeepsRotatedFileReadable(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "rancher-api-audit.log")

	// MaxSize is in megabytes. The first write fills the file; the second
	// crosses the limit and forces lumberjack to create a new 0600 file.
	logger := newSidecarReadableAuditLog(path, 0, 2, 1)
	defer logger.Close()

	first := make([]byte, 1024*1024)
	for i := range first {
		first[i] = 'a'
	}
	if _, err := logger.Write(first); err != nil {
		t.Fatalf("first Write() error = %v", err)
	}
	assertMode(t, path, auditLogFileMode)

	if _, err := logger.Write([]byte("rotated\n")); err != nil {
		t.Fatalf("rotating Write() error = %v", err)
	}
	assertMode(t, path, auditLogFileMode)

	matches, err := filepath.Glob(filepath.Join(dir, "rancher-api-audit-*.log"))
	if err != nil {
		t.Fatalf("Glob() error = %v", err)
	}
	if len(matches) != 1 {
		t.Fatalf("rotated backups = %d, want 1 (%v)", len(matches), matches)
	}
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%s) error = %v", path, err)
	}
	if info.Mode().Perm() != want {
		t.Fatalf("%s mode = %#o, want %#o", path, info.Mode().Perm(), want)
	}
}
