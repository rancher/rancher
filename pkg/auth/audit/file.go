package audit

import (
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sync"

	"github.com/sirupsen/logrus"
	"gopkg.in/natefinch/lumberjack.v2"
)

const (
	// LogFileMode is the mode of the active audit log file when group sharing
	// is enabled.
	LogFileMode os.FileMode = 0o640

	megabyte              = 1024 * 1024
	defaultLogFileMaxSize = 100
)

// LogFileOptions configures the audit log file output.
type LogFileOptions struct {
	Path       string
	MaxAge     int
	MaxBackups int
	MaxSize    int
	// Group is given read access to the log file. A negative value disables
	// group sharing. 0 is a valid group (root).
	Group int
}

// NewLogFile returns a rotating audit log file output.
func NewLogFile(opts LogFileOptions) (io.WriteCloser, error) {
	if opts.Group < 0 {
		return &lumberjack.Logger{
			Filename:   opts.Path,
			MaxAge:     opts.MaxAge,
			MaxBackups: opts.MaxBackups,
			MaxSize:    opts.MaxSize,
		}, nil
	}

	size, err := prepareLogFile(opts.Path, opts.Group)
	if err != nil {
		return nil, err
	}

	maxSize := opts.MaxSize
	if maxSize <= 0 {
		maxSize = defaultLogFileMaxSize
	}

	return &groupReadableLogFile{
		logger: &lumberjack.Logger{
			Filename:   opts.Path,
			MaxAge:     opts.MaxAge,
			MaxBackups: opts.MaxBackups,
			// groupReadableLogFile triggers rotation; lumberjack must not.
			MaxSize: math.MaxInt32,
		},
		path:    opts.Path,
		group:   opts.Group,
		maxSize: int64(maxSize) * megabyte,
		size:    size,
	}, nil
}

// groupReadableLogFile keeps the active log file readable by group across
// rotations.
type groupReadableLogFile struct {
	logger  *lumberjack.Logger
	path    string
	group   int
	maxSize int64

	mu   sync.Mutex
	size int64
}

func (l *groupReadableLogFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	writeLen := int64(len(p))
	if writeLen > l.maxSize {
		return 0, fmt.Errorf("write length %d exceeds maximum file size %d", writeLen, l.maxSize)
	}

	// Same condition lumberjack uses to rotate.
	if l.size+writeLen > l.maxSize {
		if err := l.logger.Rotate(); err != nil {
			return 0, err
		}
		l.size = 0
		if err := setLogFilePermissions(l.path, l.group); err != nil {
			// Still write the entry: losing audit data is worse than the
			// sidecar not being able to read it.
			logrus.Errorf("Failed to make rotated audit log file readable by group %d: %v", l.group, err)
		}
	}

	n, err := l.logger.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *groupReadableLogFile) Close() error {
	return l.logger.Close()
}

// prepareLogFile creates the log file if needed, fixes its mode and group, and
// returns its size. Existing parent directories are never modified.
func prepareLogFile(path string, gid int) (int64, error) {
	if path == "" {
		return 0, fmt.Errorf("audit log group sharing requires a log path")
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 0, fmt.Errorf("failed to create audit log directory: %w", err)
	}

	// O_APPEND without O_TRUNC keeps the contents of a file left by a
	// previous container start (emptyDir volumes survive container restarts).
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, LogFileMode)
	if err != nil {
		return 0, fmt.Errorf("failed to open audit log file %s: %w", path, err)
	}
	defer f.Close()

	return fixPermissions(f, gid)
}

// setLogFilePermissions fixes the mode and group of an existing log file.
func setLogFilePermissions(path string, gid int) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return fmt.Errorf("failed to open audit log file %s: %w", path, err)
	}
	defer f.Close()

	_, err = fixPermissions(f, gid)
	return err
}

func fixPermissions(f *os.File, gid int) (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, fmt.Errorf("failed to stat audit log file %s: %w", f.Name(), err)
	}

	if current, ok := fileGID(info); !ok || current != gid {
		if err := f.Chown(-1, gid); err != nil {
			return 0, fmt.Errorf("failed to set group %d on audit log file %s (CAP_CHOWN is required): %w", gid, f.Name(), err)
		}
	}

	if info.Mode().Perm() != LogFileMode {
		if err := f.Chmod(LogFileMode); err != nil {
			return 0, fmt.Errorf("failed to set mode %#o on audit log file %s: %w", LogFileMode, f.Name(), err)
		}
	}

	return info.Size(), nil
}
