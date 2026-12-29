package audit

import (
	"fmt"
	"os"
	"path/filepath"
)

// LogFileMode is the mode of the active audit log file when group sharing is
// enabled.
const LogFileMode os.FileMode = 0o640

// PrepareLogFile makes sure the audit log file at path exists, has mode
// LogFileMode, and is owned by group gid.
func PrepareLogFile(path string, gid int) error {
	if gid < 0 {
		return nil
	}
	if path == "" {
		return fmt.Errorf("audit log group sharing requires a log path")
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("failed to create audit log directory: %w", err)
	}

	// O_APPEND without O_TRUNC keeps the contents of a file left by a
	// previous container start (emptyDir volumes survive container restarts).
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, LogFileMode)
	if err != nil {
		return fmt.Errorf("failed to open audit log file %s: %w", path, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat audit log file %s: %w", path, err)
	}

	if current, ok := fileGID(info); !ok || current != gid {
		if err := f.Chown(-1, gid); err != nil {
			return fmt.Errorf("failed to set group %d on audit log file %s (CAP_CHOWN is required): %w", gid, path, err)
		}
	}

	// Chmod is applied explicitly because OpenFile does not change the mode
	// of an existing file and the create mode is subject to the umask.
	if info.Mode().Perm() != LogFileMode {
		if err := f.Chmod(LogFileMode); err != nil {
			return fmt.Errorf("failed to set mode %#o on audit log file %s: %w", LogFileMode, path, err)
		}
	}

	return nil
}
