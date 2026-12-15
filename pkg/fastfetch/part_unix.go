//go:build unix

package fastfetch

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

func checkRegularSingleLink(fi os.FileInfo, path string) error {
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%w: refusing non-regular or symlink file %s", errPartFileRejected, path)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if st.Nlink == 0 {
			return fmt.Errorf("%w: refusing unlinked or swapped file %s (nlink=0)", errPartFileRejected, path)
		}
		if st.Nlink != 1 {
			return fmt.Errorf("%w: refusing hardlinked file %s (nlink=%d)", errPartFileRejected, path, st.Nlink)
		}
	}
	return nil
}

func sameFileIdentity(a, b os.FileInfo) bool {
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	if !okA || !okB {
		return os.SameFile(a, b)
	}
	return sa.Dev == sb.Dev && sa.Ino == sb.Ino
}

func checkPathRegularSingleLink(path string) error {
	lfi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return checkRegularSingleLink(lfi, path)
}

// openRegularFileNoFollow opens path without following symlinks and verifies the
// opened descriptor refers to a regular, single-link (nlink == 1) file.
// Any O_TRUNC request is deferred until after regular/single-link verification so
// a raced hardlink target can never be truncated.
func openRegularFileNoFollow(path string, flags int, perm os.FileMode) (*os.File, error) {
	if err := checkPathRegularSingleLink(path); err != nil {
		return nil, err
	}
	wantTrunc := flags&os.O_TRUNC != 0
	openFlags := (flags &^ os.O_TRUNC) | syscall.O_NOFOLLOW
	f, err := os.OpenFile(path, openFlags, perm)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := checkRegularSingleLink(fi, path); err != nil {
		_ = f.Close()
		return nil, err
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

// openAndLockPartFile opens path safely (no symlinks, nlink == 1), acquires an exclusive
// non-blocking flock so concurrent downloads never truncate each other, and verifies that
// path still points to the locked (dev, ino).
func openAndLockPartFile(path string, perm os.FileMode) (*os.File, error) {
	if err := checkPathRegularSingleLink(path); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, perm)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := checkRegularSingleLink(fi, path); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("fastfetch: download already in progress for %s (partial file locked)", path)
		}
		return nil, fmt.Errorf("fastfetch: lock partial file %s: %w", path, err)
	}
	lfi, err := os.Lstat(path)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("fastfetch: stat locked partial file %s: %w", path, err)
	}
	if err := checkRegularSingleLink(lfi, path); err != nil {
		_ = f.Close()
		return nil, err
	}
	if !sameFileIdentity(fi, lfi) {
		_ = f.Close()
		return nil, fmt.Errorf("fastfetch: partial file %s changed concurrently during open", path)
	}
	return f, nil
}

// commitPartFile verifies (dev, ino) and single-link identity between f and partPath right
// before os.Rename, keeps f open and flock-held across os.Rename on Unix so another process
// cannot swap partPath between verification and commit, removes metaPath, and closes f last.
func commitPartFile(f *os.File, partPath, metaPath, destPath string) error {
	if f == nil {
		return fmt.Errorf("fastfetch: nil partial file handle for %s", partPath)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	if err := checkRegularSingleLink(fi, partPath); err != nil {
		_ = f.Close()
		return err
	}
	lfi, err := os.Lstat(partPath)
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("fastfetch: stat partial file before commit %s: %w", partPath, err)
	}
	if err := checkRegularSingleLink(lfi, partPath); err != nil {
		_ = f.Close()
		return err
	}
	if !sameFileIdentity(fi, lfi) {
		_ = f.Close()
		return fmt.Errorf("%w: refusing to commit swapped partial file %s", errPartFileRejected, partPath)
	}
	renameErr := os.Rename(partPath, destPath)
	if renameErr == nil && metaPath != "" {
		_ = os.Remove(metaPath)
	}
	closeErr := f.Close()
	if renameErr != nil {
		return renameErr
	}
	return closeErr
}

// removeAndClosePartFile unlinks partPath and metaPath while f is still locked on Unix, then closes f.
func removeAndClosePartFile(f *os.File, partPath, metaPath string) {
	if metaPath != "" {
		_ = os.Remove(metaPath)
	}
	if partPath != "" {
		_ = os.Remove(partPath)
	}
	if f != nil {
		_ = f.Close()
	}
}

// readRegularFileNoFollow reads up to maxBytes from a regular, single-link, non-symlink file.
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
