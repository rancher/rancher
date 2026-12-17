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

// NewFileOutput gives the specified group read access to the active audit log.
// A zero group leaves file permissions under lumberjack's control.
func NewFileOutput(logger *lumberjack.Logger, group int) (io.WriteCloser, error) {
	if group == 0 {
		return logger, nil
	}
	if group < 0 || uint64(group) >= math.MaxUint32 || logger.Filename == "" {
		return nil, fmt.Errorf("audit log sharing requires a valid positive group ID and a log path")
	}

	maxSize := logger.MaxSize
	if maxSize == 0 {
		maxSize = 100 // Lumberjack's default, in MiB.
	}
	output := &groupReadableLog{logger: logger, group: group, maxBytes: int64(maxSize) * 1024 * 1024}
	if err := makeLogDir(filepath.Dir(logger.Filename), group); err != nil {
		output.warnPermissions(err)
	} else if _, err := output.setPermissions(os.O_CREATE | os.O_WRONLY); err != nil {
		output.warnPermissions(err)
	}
	return output, nil
}

// Newly created directories need group search permission even under a restrictive umask.
// Existing directories (including volume mount points) are left untouched.
func makeLogDir(path string, group int) error {
	err := os.Mkdir(path, 0700)
	if os.IsNotExist(err) {
		parent := filepath.Dir(path)
		if parent == path {
			return err
		}
		if err := makeLogDir(parent, group); err != nil {
			return err
		}
		err = os.Mkdir(path, 0700)
	}
	if err != nil {
		if os.IsExist(err) {
			if info, statErr := os.Stat(path); statErr == nil && info.IsDir() {
				return nil
			}
		}
		return err
	}

	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Chown(-1, group); err != nil {
		return err
	}
	return dir.Chmod(0710)
}

type groupReadableLog struct {
	logger   *lumberjack.Logger
	group    int
	maxBytes int64

	mu                 sync.Mutex
	bytesUntilRotation int64
}

func (l *groupReadableLog) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	n, err := l.logger.Write(data)
	if err != nil {
		// A write can fail after opening or rotating the file. Resync on success.
		l.bytesUntilRotation = 0
		return n, err
	}

	// Lumberjack applies the process umask to the previous mode at rotation.
	// It doesn't expose a rotation hook, so check on the first write and when
	// the size limit is reached or crossed, rather than on every write.
	if int64(n) < l.bytesUntilRotation {
		l.bytesUntilRotation -= int64(n)
		return n, nil
	}

	l.bytesUntilRotation = 0
	size, err := l.setPermissions(os.O_WRONLY)
	if err != nil {
		l.warnPermissions(err)
	}
	if size >= 0 {
		l.bytesUntilRotation = l.maxBytes - size
	}
	return n, nil
}

func (l *groupReadableLog) setPermissions(flags int) (int64, error) {
	file, err := os.OpenFile(l.logger.Filename, flags, 0600)
	if err != nil {
		return -1, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return -1, err
	}
	// Set the group before granting read access. If chown fails, don't make
	// the log readable by a group other than the one that was requested.
	if err := file.Chown(-1, l.group); err != nil {
		return info.Size(), err
	}
	return info.Size(), file.Chmod(0640)
}

func (l *groupReadableLog) warnPermissions(err error) {
	logrus.WithError(err).WithFields(logrus.Fields{
		"path": l.logger.Filename, "group": l.group,
	}).Warn("Failed to set audit log group permissions")
}

func (l *groupReadableLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bytesUntilRotation = 0
	return l.logger.Close()
}
