//go:build !windows

package localui

import (
	"errors"
	"os"
	"syscall"
)

// openRegularFile opens path without blocking on FIFOs/named pipes or special device files,
// verifies via fstat on the open file descriptor that the target is a regular file (eliminating
// stat-then-open TOCTOU races), and clears O_NONBLOCK before returning the file for reading.
func openRegularFile(path string) (*os.File, os.FileInfo, error) {
	var (
		fd  int
		err error
	)
	for {
		fd, err = syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return nil, nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	if f == nil {
		_ = syscall.Close(fd)
		return nil, nil, errors.New("invalid file descriptor")
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, errNotRegularFile
	}
	if err := syscall.SetNonblock(int(f.Fd()), false); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}
