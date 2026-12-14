//go:build unix

package main

import (
	"os"
	"syscall"
)

func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}

func fileSystemMeta(fi os.FileInfo) (dev uint64, uid, gid uint32, nlink uint64, ok bool) {
	st, valid := fi.Sys().(*syscall.Stat_t)
	if !valid || st == nil {
		return 0, 0, 0, 1, false
	}
	return uint64(st.Dev), st.Uid, st.Gid, uint64(st.Nlink), true
}

func dedupeVolumeKey(_ string) string {
	return ""
}
