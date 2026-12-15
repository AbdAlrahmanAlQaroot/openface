//go:build windows

package localmodels

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

type fileInodeKey struct {
	dev uint64
	ino uint64
}

func fileInodeInfo(path string, fi os.FileInfo) (key fileInodeKey, nlink uint64, ok bool) {
	if fi == nil || !fi.Mode().IsRegular() || path == "" {
		return fileInodeKey{}, 0, false
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fileInodeKey{}, 0, false
	}
	h, err := windows.CreateFile(
		p,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return fileInodeKey{}, 0, false
	}
	defer windows.CloseHandle(h)

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fileInodeKey{}, 0, false
	}
	fileIdx := (uint64(info.FileIndexHigh) << 32) | uint64(info.FileIndexLow)
	return fileInodeKey{
		dev: uint64(info.VolumeSerialNumber),
		ino: fileIdx,
	}, uint64(info.NumberOfLinks), true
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
