//go:build !unix

package main

import (
	"fmt"
	"os"
)

func openRegularFileNoFollow(path string) (*os.File, error) {
	lfi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !lfi.Mode().IsRegular() {
		return nil, fmt.Errorf("SECURITY: refusing non-regular file %s", path)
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
		return nil, fmt.Errorf("SECURITY: refusing non-regular file %s", path)
	}
	return f, nil
}

func openRegularFileNonBlock(path string) (*os.File, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing non-regular file %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	sfi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !sfi.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("refusing non-regular file %s", path)
	}
	return f, nil
}

// isAllZeroRegularFile verifies that path is a regular (non-symlink) file of exact size fi.Size()
// whose contents are strictly all 0x00 bytes using a 256 KiB streaming check.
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

// isSIGINTExit reports whether err is a child process exit caused by SIGINT.
func isSIGINTExit(_ error) bool {
	return false
}
