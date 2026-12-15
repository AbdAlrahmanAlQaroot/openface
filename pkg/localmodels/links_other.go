//go:build !unix && !windows

package localmodels

import (
	"fmt"
	"os"
)

type fileInodeKey struct {
	dev uint64
	ino uint64
}

func fileInodeInfo(_ string, _ os.FileInfo) (fileInodeKey, uint64, bool) {
	return fileInodeKey{}, 0, false
}

func openRegularFileNoFollow(path string) (*os.File, error) {
	lfi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !lfi.Mode().IsRegular() {
		return nil, fmt.Errorf("localmodels: refusing non-regular file %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("localmodels: refusing non-regular file %s", path)
	}
	return f, nil
}
