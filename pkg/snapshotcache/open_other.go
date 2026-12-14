//go:build !unix

package snapshotcache

import (
	"fmt"
	"io"
	"os"
)

func readRegularFileBounded(path string, limit int64, _ bool) ([]byte, error) {
	lfi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !lfi.Mode().IsRegular() {
		return nil, fmt.Errorf("snapshotcache: refusing non-regular file %s", path)
	}
	f, err := os.Open(path)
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
