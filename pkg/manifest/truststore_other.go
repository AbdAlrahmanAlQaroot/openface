//go:build !unix

package manifest

import (
	"fmt"
	"io"
	"os"
)

func isTrustedOSSystemSymlink(_ string, _ os.FileInfo) bool {
	return false
}

func readTrustStoreFileBounded(path string, limit int64) ([]byte, error) {
	if err := checkTrustStoreAncestors(path); err != nil {
		return nil, err
	}
	lfi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if lfi.Mode()&os.ModeSymlink != 0 || !lfi.Mode().IsRegular() {
		return nil, fmt.Errorf("manifest: refusing symlink or non-regular witness trust store file %s", path)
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
		return nil, fmt.Errorf("manifest: refusing non-regular witness trust store file %s", path)
	}
	if fi.Size() > limit {
		return nil, fmt.Errorf("manifest: witness trust store %s exceeds %d byte limit", path, limit)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("manifest: witness trust store %s exceeded %d byte limit", path, limit)
	}
	return data, nil
}
