package audit

import "os"

// fileGID is not supported on Windows, which has no POSIX group ownership.
func fileGID(os.FileInfo) (int, bool) {
	return 0, false
}
