//go:build !windows && !unix

package crossseed

import (
	"errors"
	"fmt"
	"os"
)

const perFileSparseIoctl = false

func openRegularPadFileNoFollow(path string) (*os.File, error) {
	lfi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !lfi.Mode().IsRegular() {
		return nil, fmt.Errorf("crossseed: SECURITY refusing non-regular pad file %s", path)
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
		return nil, fmt.Errorf("crossseed: SECURITY refusing non-regular pad file %s", path)
	}
	return f, nil
}

// markPadFileSparse conservatively reports non-sparse on unknown platforms so
// maxNonSparsePadBytes (256 MiB) is enforced safely.
func markPadFileSparse(_ *os.File) (bool, error) {
	return false, errors.New("sparse-file support unknown on this platform")
}
