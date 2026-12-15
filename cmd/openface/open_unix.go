//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

func openRegularFileNoFollow(path string) (*os.File, error) {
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
		return nil, fmt.Errorf("SECURITY: refusing non-regular file %s", path)
	}
	return f, nil
}

func openRegularFileNonBlock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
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
		return nil, fmt.Errorf("refusing non-regular file %s", path)
	}
	return f, nil
}

// isAllZeroRegularFile verifies that path is a regular (non-symlink) file of exact size fi.Size()
// whose contents are strictly all 0x00 bytes via O_NOFOLLOW streaming reads so delayed allocation,
// FUSE/network filesystems, inline extents, or tampered pad payloads can never bypass verification.
func isAllZeroRegularFile(path string, fi os.FileInfo) bool {
	if fi == nil || !fi.Mode().IsRegular() || fi.Size() <= 0 {
		return false
	}
	expectedSize := fi.Size()
	f, err := openRegularFileNoFollow(path)
	if err != nil {
		return false
	}
	defer f.Close()

	openFI, err := f.Stat()
	if err != nil || !openFI.Mode().IsRegular() || openFI.Size() != expectedSize {
		return false
	}
	return isAllZeroStream(f, expectedSize)
}

// isSIGINTExit reports whether err is a child process exit caused by syscall.SIGINT.
func isSIGINTExit(err error) bool {
	if err == nil {
		return false
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ProcessState == nil {
		return false
	}
	ws, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled() && ws.Signal() == syscall.SIGINT
}
