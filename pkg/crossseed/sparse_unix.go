//go:build unix

package crossseed

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	perFileSparseIoctl           = false
	unixSparseProbeSize          = int64(1 << 20)  // 1 MiB
	maxSparseProbeAllocatedBytes = int64(64 << 10) // 64 KiB: allows OpenZFS 512B dnode/SA & ext4/XFS/Btrfs 4KiB xattr blocks while rejecting 1 MiB non-sparse mounts
)

func openRegularPadFileNoFollow(path string) (*os.File, error) {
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
		return nil, fmt.Errorf("crossseed: SECURITY refusing non-regular pad file %s", path)
	}
	return f, nil
}

// unixProbeBlocksFn returns POSIX st_blocks (512-byte blocks) for an open file.
// Overridable in unit tests to simulate non-sparse Unix mounts (FAT32/exFAT/HFS+).
var unixProbeBlocksFn = func(f *os.File) (int64, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return 0, err
	}
	return int64(st.Blocks), nil
}

// probePadDirSparseUnix creates a temporary 1 MiB truncated file in dir and verifies
// POSIX st_blocks*512 <= maxSparseProbeAllocatedBytes (64 KiB), reliably distinguishing
// sparse-capable Unix filesystems (APFS, ext4, XFS, btrfs, OpenZFS, SELinux xattrs, tmpfs)
// from non-sparse mounts (FAT32, exFAT, HFS+).
func probePadDirSparseUnix(dir string) (bool, error) {
	probe, err := os.CreateTemp(dir, ".openface-sparse-probe-*")
	if err != nil {
		return false, fmt.Errorf("create sparse probe in %s: %w", dir, err)
	}
	probeName := probe.Name()
	defer func() {
		_ = probe.Close()
		_ = os.Remove(probeName)
	}()

	if err := probe.Truncate(unixSparseProbeSize); err != nil {
		return false, fmt.Errorf("truncate sparse probe: %w", err)
	}
	_ = probe.Sync()

	blocks, err := unixProbeBlocksFn(probe)
	if err != nil {
		return false, fmt.Errorf("fstat sparse probe: %w", err)
	}
	if blocks < 0 || blocks > maxSparseProbeAllocatedBytes/512 {
		return false, fmt.Errorf("filesystem allocated %d bytes for 1 MiB sparse probe (non-sparse Unix mount)", blocks*512)
	}
	return true, nil
}

// markPadFileSparse probes whether pf's directory supports sparse holes on Unix.
// Returns (false, err) on non-sparse Unix mounts so maxNonSparsePadBytes (256 MiB) is enforced.
func markPadFileSparse(pf *os.File) (bool, error) {
	if pf == nil {
		return false, fmt.Errorf("nil pad file")
	}
	return probePadDirSparseUnix(filepath.Dir(pf.Name()))
}
