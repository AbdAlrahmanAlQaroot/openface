//go:build windows

package fastfetch

import (
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/windows"
)

func checkWindowsFileInfo(info windows.ByHandleFileInformation, path string) error {
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%w: refusing symlink or reparse point %s", errPartFileRejected, path)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return fmt.Errorf("%w: refusing directory %s", errPartFileRejected, path)
	}
	if info.NumberOfLinks == 0 {
		return fmt.Errorf("%w: refusing unlinked or swapped file %s (nlink=0)", errPartFileRejected, path)
	}
	if info.NumberOfLinks != 1 {
		return fmt.Errorf("%w: refusing hardlinked file %s (nlink=%d)", errPartFileRejected, path, info.NumberOfLinks)
	}
	return nil
}

func sameWindowsFileIdentity(a, b windows.ByHandleFileInformation) bool {
	return a.VolumeSerialNumber == b.VolumeSerialNumber &&
		a.FileIndexHigh == b.FileIndexHigh &&
		a.FileIndexLow == b.FileIndexLow
}

func inspectWindowsPathByHandle(path string) (windows.ByHandleFileInformation, error) {
	var info windows.ByHandleFileInformation
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return info, err
	}
	h, err := windows.CreateFile(
		p,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return info, err
	}
	defer windows.CloseHandle(h)
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return info, err
	}
	return info, nil
}

func checkPathRegularSingleLink(path string) error {
	lfi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !lfi.Mode().IsRegular() {
		return fmt.Errorf("%w: refusing non-regular or symlink file %s", errPartFileRejected, path)
	}
	info, err := inspectWindowsPathByHandle(path)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil
		}
		return err
	}
	return checkWindowsFileInfo(info, path)
}

// openRegularFileNoFollow opens path without following reparse points/symlinks and verifies
// the opened handle refers to a regular, single-link (NumberOfLinks == 1) file.
// Any O_TRUNC request is deferred until after regular/single-link verification so a raced
// hardlink target can never be truncated.
func openRegularFileNoFollow(path string, flags int, _ os.FileMode) (*os.File, error) {
	if err := checkPathRegularSingleLink(path); err != nil {
		return nil, err
	}
	wantTrunc := flags&os.O_TRUNC != 0

	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	var access uint32
	switch flags & (os.O_RDONLY | os.O_WRONLY | os.O_RDWR) {
	case os.O_RDWR:
		access = windows.GENERIC_READ | windows.GENERIC_WRITE
	case os.O_WRONLY:
		access = windows.GENERIC_WRITE
	default:
		access = windows.GENERIC_READ
	}
	var createDisp uint32 = windows.OPEN_EXISTING
	if flags&os.O_CREATE != 0 {
		if flags&os.O_EXCL != 0 {
			createDisp = windows.CREATE_NEW
		} else {
			createDisp = windows.OPEN_ALWAYS
		}
	}
	h, err := windows.CreateFile(
		p,
		access,
		windows.FILE_SHARE_READ,
		nil,
		createDisp,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), path)

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := checkWindowsFileInfo(info, path); err != nil {
		_ = f.Close()
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("%w: refusing non-regular file %s", errPartFileRejected, path)
	}
	if wantTrunc {
		if err := f.Truncate(0); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	return f, nil
}

func closePartFile(f *os.File) error {
	if f == nil {
		return nil
	}
	var ol windows.Overlapped
	_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, ^uint32(0), ^uint32(0), &ol)
	return f.Close()
}

// openAndLockPartFile opens path safely (no reparse points, NumberOfLinks == 1), acquires an
// exclusive non-blocking Windows LockFileEx lock so concurrent downloads never truncate each
// other, and verifies path still matches the locked file identity.
func openAndLockPartFile(path string, perm os.FileMode) (*os.File, error) {
	f, err := openRegularFileNoFollow(path, os.O_CREATE|os.O_RDWR, perm)
	if err != nil {
		if errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, fmt.Errorf("fastfetch: download already in progress for %s (partial file locked)", path)
		}
		return nil, err
	}
	var handleInfo windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &handleInfo); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := checkWindowsFileInfo(handleInfo, path); err != nil {
		_ = f.Close()
		return nil, err
	}
	var ol windows.Overlapped
	if err := windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0,
		^uint32(0),
		^uint32(0),
		&ol,
	); err != nil {
		_ = f.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return nil, fmt.Errorf("fastfetch: download already in progress for %s (partial file locked)", path)
		}
		return nil, fmt.Errorf("fastfetch: lock partial file %s: %w", path, err)
	}
	pathInfo, err := inspectWindowsPathByHandle(path)
	if err != nil {
		_ = closePartFile(f)
		return nil, fmt.Errorf("fastfetch: stat locked partial file %s: %w", path, err)
	}
	if err := checkWindowsFileInfo(pathInfo, path); err != nil {
		_ = closePartFile(f)
		return nil, err
	}
	if !sameWindowsFileIdentity(handleInfo, pathInfo) {
		_ = closePartFile(f)
		return nil, fmt.Errorf("%w: partial file %s changed concurrently during open", errPartFileRejected, path)
	}
	return f, nil
}

// commitPartFile verifies handle/path identity and single-link status before unlocking and closing f
// (closing is required before os.Rename on Windows), renames partPath -> destPath,
// and removes metaPath only upon successful commit.
func commitPartFile(f *os.File, partPath, metaPath, destPath string) error {
	if f == nil {
		return fmt.Errorf("fastfetch: nil partial file handle for %s", partPath)
	}
	var handleInfo windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &handleInfo); err != nil {
		_ = closePartFile(f)
		return err
	}
	if err := checkWindowsFileInfo(handleInfo, partPath); err != nil {
		_ = closePartFile(f)
		return err
	}
	pathInfo, err := inspectWindowsPathByHandle(partPath)
	if err != nil {
		_ = closePartFile(f)
		return fmt.Errorf("fastfetch: stat partial file before commit %s: %w", partPath, err)
	}
	if err := checkWindowsFileInfo(pathInfo, partPath); err != nil {
		_ = closePartFile(f)
		return err
	}
	if !sameWindowsFileIdentity(handleInfo, pathInfo) {
		_ = closePartFile(f)
		return fmt.Errorf("%w: refusing to commit swapped partial file %s", errPartFileRejected, partPath)
	}
	if err := closePartFile(f); err != nil {
		return err
	}
	if err := os.Rename(partPath, destPath); err != nil {
		return err
	}
	if metaPath != "" {
		_ = os.Remove(metaPath)
	}
	return nil
}

// removeAndClosePartFile unlocks and closes f before removing partPath/metaPath (required on Windows).
func removeAndClosePartFile(f *os.File, partPath, metaPath string) {
	if f != nil {
		_ = closePartFile(f)
	}
	if partPath != "" {
		_ = os.Remove(partPath)
	}
	if metaPath != "" {
		_ = os.Remove(metaPath)
	}
}

// readRegularFileNoFollow reads up to maxBytes from a regular, single-link, non-reparse-point file.
func readRegularFileNoFollow(path string, maxBytes int64) ([]byte, error) {
	f, err := openRegularFileNoFollow(path, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if fi.Size() > maxBytes {
		return nil, fmt.Errorf("fastfetch: metadata file %s exceeds %d byte limit", path, maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("fastfetch: metadata file %s exceeded %d byte limit", path, maxBytes)
	}
	return data, nil
}
