package git

import (
	"os"

	"github.com/go-git/go-billy/v5"
	"github.com/sirupsen/logrus"
)

// go-git v5's PackWriter.Close returns on an indexing error before closing
// either file or removing the partial pack. Track only this fetch's handles
// so cleanup can't remove a different writer's temporary pack.
type fetchFS struct {
	billy.Filesystem
	pack   billy.File
	reader billy.File
}

func (fs *fetchFS) TempFile(dir, prefix string) (billy.File, error) {
	f, err := fs.Filesystem.TempFile(dir, prefix)
	if err == nil && prefix == "tmp_pack_" {
		fs.pack = f
	}
	return f, err
}

func (fs *fetchFS) Open(name string) (billy.File, error) {
	f, err := fs.Filesystem.Open(name)
	if err == nil && fs.pack != nil && name == fs.pack.Name() {
		fs.reader = f
	}
	return f, err
}

func (fs *fetchFS) cleanupPack() {
	if fs.pack == nil {
		return
	}
	if fs.reader != nil {
		_ = fs.reader.Close()
	}
	_ = fs.pack.Close()
	if err := fs.Remove(fs.pack.Name()); err != nil && !os.IsNotExist(err) {
		logrus.Warnf("failed to remove incomplete git pack: %v", err)
	}
}
