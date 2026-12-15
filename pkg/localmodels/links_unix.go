//go:build unix

package localmodels

import (
	"fmt"
	"os"
	"syscall"
)

type fileInodeKey struct {
	dev uint64
	ino uint64
}

func fileInodeInfo(_ string, fi os.FileInfo) (key fileInodeKey, nlink uint64, ok bool) {
	if fi == nil || !fi.Mode().IsRegular() {
		return fileInodeKey{}, 0, false
	}
	st, valid := fi.Sys().(*syscall.Stat_t)
	if !valid || st == nil {
		return fileInodeKey{}, 0, false
	}
	return fileInodeKey{
		dev: uint64(st.Dev),
		ino: uint64(st.Ino),
	}, uint64(st.Nlink), true
}

func openRegularFileNoFollow(path string) (*os.File, error) {
	lfi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !lfi.Mode().IsRegular() {
		return nil, fmt.Errorf("localmodels: refusing non-regular file %s", path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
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
