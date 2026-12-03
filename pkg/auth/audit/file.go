package audit

import (
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sync"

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
	if err := os.MkdirAll(filepath.Dir(logger.Filename), 0755); err != nil {
		return nil, err
	}
	output := &groupReadableLog{logger: logger, group: group}
	if err := output.setPermissions(os.O_CREATE | os.O_WRONLY); err != nil {
		return nil, err
	}
	return output, nil
}

type groupReadableLog struct {
	logger *lumberjack.Logger
	group  int

	mu   sync.Mutex
	file os.FileInfo
}

func (l *groupReadableLog) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	n, err := l.logger.Write(data)
	if err != nil {
		return n, err
	}

	info, err := os.Stat(l.logger.Filename)
	if err != nil {
		return n, err
	}
	// Lumberjack copies the previous mode on rotation, subject to the process umask.
	if !os.SameFile(l.file, info) {
		return n, l.setPermissions(os.O_WRONLY)
	}
	return n, nil
}

func (l *groupReadableLog) setPermissions(flags int) error {
	file, err := os.OpenFile(l.logger.Filename, flags, 0600)
	if err != nil {
		return err
	}
	defer file.Close()

	if err := file.Chown(-1, l.group); err != nil {
		return err
	}
	if err := file.Chmod(0640); err != nil {
		return err
	}
	l.file, err = file.Stat()
	return err
}

func (l *groupReadableLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.logger.Close()
}
