//go:build !windows

package audit

import (
	"os"
	"syscall"
)

// fileGID returns the group owner of the file described by info.
func fileGID(info os.FileInfo) (int, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(stat.Gid), true
}
