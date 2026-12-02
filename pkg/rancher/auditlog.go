package rancher

import (
	"io"
	"os"
	"path/filepath"

	"gopkg.in/natefinch/lumberjack.v2"
)

// auditLogFileMode is group-readable. lumberjack v2.2.1 creates files as 0600
// and has no mode setting. The Rancher process runs as root, so owner-only
// permissions lock out the non-root sidecar. Group auditLogGID matches the
// sidecar's runAsGroup. Other users, including on a hostPath mount, cannot read it.
const (
	auditLogFileMode = 0o640
	auditLogDirMode  = 0o750
	auditLogGID      = 65534
)

// sidecarReadableAuditLog wraps lumberjack so the audit log stays readable
// after every write, including the write that rotates the file.
type sidecarReadableAuditLog struct {
	*lumberjack.Logger
	filename string
}

func newSidecarReadableAuditLog(filename string, maxAge, maxBackups, maxSize int) io.WriteCloser {
	return &sidecarReadableAuditLog{
		Logger: &lumberjack.Logger{
			Filename:   filename,
			MaxAge:     maxAge,
			MaxBackups: maxBackups,
			MaxSize:    maxSize,
		},
		filename: filename,
	}
}

func (l *sidecarReadableAuditLog) Write(p []byte) (int, error) {
	n, err := l.Logger.Write(p)
	if err == nil {
		// lumberjack opens a brand-new file as 0600. Copying an existing mode
		// only helps after the file has already been made group-readable.
		_ = makeAuditLogReadable(l.filename)
	}
	return n, err
}

func prepareAuditLogPath(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, auditLogDirMode); err != nil {
		return err
	}
	// The mounted directory may already exist as 0700. The sidecar needs to
	// traverse it to open the log.
	if err := makeAuditLogDirTraversable(dir); err != nil {
		return err
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, auditLogFileMode)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// OpenFile does not change the mode of a file left behind by an older
	// Rancher process.
	return makeAuditLogReadable(path)
}

func makeAuditLogDirTraversable(dir string) error {
	if err := os.Chmod(dir, auditLogDirMode); err != nil {
		return err
	}
	return chownAuditLogGroup(dir)
}

func makeAuditLogReadable(path string) error {
	if err := os.Chmod(path, auditLogFileMode); err != nil {
		return err
	}
	return chownAuditLogGroup(path)
}

func chownAuditLogGroup(path string) error {
	if err := os.Chown(path, -1, auditLogGID); err != nil {
		// Rancher runs as root and can set the group. Unit tests and other
		// non-root callers cannot, and the mode bits are still applied.
		if os.IsPermission(err) {
			return nil
		}
		return err
	}
	return nil
}
