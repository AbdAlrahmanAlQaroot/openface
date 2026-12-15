//go:build !unix && !windows

package fastfetch

import (
	"fmt"
	"io"
	"os"
)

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
	return nil
}

// openRegularFileNoFollow checks via Lstat that path is not a symlink or non-regular file
// before opening and re-verifies the opened descriptor is a regular file.
func openRegularFileNoFollow(path string, flags int, perm os.FileMode) (*os.File, error) {
	if err := checkPathRegularSingleLink(path); err != nil {
		return nil, err
	}
	wantTrunc := flags&os.O_TRUNC != 0
	f, err := os.OpenFile(path, flags&^os.O_TRUNC, perm)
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
		return nil, fmt.Errorf("fastfetch: refusing non-regular file %s", path)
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
	return f.Close()
}

func openAndLockPartFile(path string, perm os.FileMode) (*os.File, error) {
	return openRegularFileNoFollow(path, os.O_CREATE|os.O_RDWR, perm)
}

// commitPartFile verifies partPath still matches f, closes f before os.Rename (required on Windows),
// renames partPath -> destPath, and removes metaPath.
func commitPartFile(f *os.File, partPath, metaPath, destPath string) error {
	if f == nil {
		return fmt.Errorf("fastfetch: nil partial file handle for %s", partPath)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return fmt.Errorf("%w: refusing to commit non-regular partial file %s", errPartFileRejected, partPath)
	}
	lfi, err := os.Lstat(partPath)
	if err != nil || !lfi.Mode().IsRegular() || !os.SameFile(fi, lfi) {
		_ = f.Close()
		return fmt.Errorf("%w: refusing to commit non-regular or swapped partial file %s", errPartFileRejected, partPath)
	}
	if err := f.Close(); err != nil {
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

// removeAndClosePartFile closes f before removing partPath/metaPath (required on Windows).
func removeAndClosePartFile(f *os.File, partPath, metaPath string) {
	if f != nil {
		_ = f.Close()
	}
	if partPath != "" {
		_ = os.Remove(partPath)
	}
	if metaPath != "" {
		_ = os.Remove(metaPath)
	}
}

// readRegularFileNoFollow reads up to maxBytes from a regular non-symlink file.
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
