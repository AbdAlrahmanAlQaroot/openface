//go:build unix

package manifest

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

func isTrustedOSSystemSymlink(path string, lfi os.FileInfo) bool {
	st, ok := lfi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != 0 {
		return false
	}
	rootFi, err := os.Lstat("/")
	if err != nil {
		return false
	}
	rootSt, ok := rootFi.Sys().(*syscall.Stat_t)
	if !ok || rootSt.Uid != 0 || rootFi.Mode().Perm()&0o022 != 0 {
		return false
	}
	target, err := os.Readlink(path)
	if err != nil {
		return false
	}
	if runtime.GOOS == "darwin" {
		switch path {
		case "/var":
			return target == "private/var" || target == "/private/var"
		case "/tmp":
			return target == "private/tmp" || target == "/private/tmp"
		case "/etc":
			return target == "private/etc" || target == "/private/etc"
		}
	}
	if path == "/home" && (target == "var/home" || target == "/var/home") {
		return true
	}
	return false
}

func readTrustStoreFileBounded(path string, limit int64) ([]byte, error) {
	if err := checkTrustStoreAncestors(path); err != nil {
		return nil, err
	}

	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("manifest: refusing non-regular witness trust store file %s", path)
	}

	euid := uint32(os.Geteuid())
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != euid {
		return nil, fmt.Errorf("manifest: refusing witness trust store %s not owned by current user (uid %d)", path, euid)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("manifest: refusing group/world-writable witness trust store %s (mode %04o)", path, fi.Mode().Perm())
	}

	dir := filepath.Dir(path)
	dirFile, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("manifest: refusing witness trust store parent directory %s: %w", dir, err)
	}
	dirFi, statErr := dirFile.Stat()
	_ = dirFile.Close()
	if statErr != nil {
		return nil, fmt.Errorf("manifest: stat witness trust store parent directory %s: %w", dir, statErr)
	}
	if !dirFi.IsDir() {
		return nil, fmt.Errorf("manifest: refusing non-directory witness trust store parent %s", dir)
	}
	dirSt, ok := dirFi.Sys().(*syscall.Stat_t)
	if !ok || dirSt.Uid != euid {
		return nil, fmt.Errorf("manifest: refusing witness trust store %s in directory not owned by current user (uid %d)", path, euid)
	}
	if dirFi.Mode().Perm()&0o002 != 0 {
		return nil, fmt.Errorf("manifest: refusing witness trust store %s in world-writable directory %s (mode %04o)", path, dir, dirFi.Mode().Perm())
	}

	if fi.Size() > limit {
		return nil, fmt.Errorf("manifest: witness trust store %s exceeds %d byte limit", path, limit)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("manifest: witness trust store %s exceeded %d byte limit", path, limit)
	}
	return data, nil
}
