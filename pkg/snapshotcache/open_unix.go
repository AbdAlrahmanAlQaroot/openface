//go:build unix

package snapshotcache

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

func readRegularFileBounded(path string, limit int64, requirePrivatePerm bool) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("snapshotcache: refusing non-regular file %s", path)
	}
	if requirePrivatePerm && fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("snapshotcache: refusing cache file %s with permissive mode %04o", path, fi.Mode().Perm())
	}
	if fi.Size() > limit {
		return nil, fmt.Errorf("snapshotcache: file %s size %d exceeds %d byte limit", path, fi.Size(), limit)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("snapshotcache: file %s exceeded %d byte limit", path, limit)
	}
	return data, nil
}
