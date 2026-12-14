//go:build !unix

package main

import (
	"fmt"
	"os"
	"path/filepath"
)

func openNoFollow(path string) (*os.File, error) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	finfo, err := f.Stat()
	if err != nil || !os.SameFile(linfo, finfo) {
		_ = f.Close()
		return nil, fmt.Errorf("file changed during open")
	}
	return f, nil
}

func fileSystemMeta(_ os.FileInfo) (dev uint64, uid, gid uint32, nlink uint64, ok bool) {
	return 0, 0, 0, 1, false
}

func dedupeVolumeKey(path string) string {
	return normalizeDedupeVolume(filepath.VolumeName(filepath.Clean(path)))
}
