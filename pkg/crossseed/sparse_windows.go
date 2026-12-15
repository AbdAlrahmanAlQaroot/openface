//go:build windows

package crossseed

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

const perFileSparseIoctl = true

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

// markPadFileSparse requests NTFS/ReFS sparse-file semantics via FSCTL_SET_SPARSE
// immediately after creating the pad file and before Truncate so Windows does not
// eagerly zero-fill multi-gigabyte .pad/* files. Returns (false, err) on filesystems
// lacking sparse support (e.g. FAT32/exFAT).
func markPadFileSparse(pf *os.File) (bool, error) {
	var bytesReturned uint32
	err := windows.DeviceIoControl(
		windows.Handle(pf.Fd()),
		windows.FSCTL_SET_SPARSE,
		nil,
		0,
		nil,
		0,
		&bytesReturned,
		nil,
	)
	if err != nil {
		return false, err
	}
	return true, nil
}
