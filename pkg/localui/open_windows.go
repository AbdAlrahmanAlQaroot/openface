//go:build windows

package localui

import "os"

// openRegularFile verifies via os.Stat and f.Stat on the open file descriptor that path
// refers to a regular file before returning it for bounded hashing.
func openRegularFile(path string) (*os.File, os.FileInfo, error) {
	pre, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if !pre.Mode().IsRegular() {
		return nil, nil, errNotRegularFile
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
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
	return f, fi, nil
}
