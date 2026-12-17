//go:build unix

package seeder

import (
	"fmt"
	"math"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func calcAvailableDiskBytes[B ~int64 | ~uint64 | ~int32 | ~uint32 | ~int | ~uint, S ~int64 | ~uint64 | ~int32 | ~uint32 | ~int | ~uint](bavail B, bsize S) (int64, error) {
	if bsize <= 0 {
		return 0, fmt.Errorf("diskfree: invalid filesystem block size %d", bsize)
	}
	// On BSD systems Statfs_t.Bavail is signed and becomes negative when a filesystem
	// dips into root-reserved blocks; clamp <= 0 to 0 before unsigned conversion.
	if bavail <= 0 {
		return 0, nil
	}
	avail := uint64(bavail)
	blk := uint64(bsize)
	if avail > uint64(math.MaxInt64)/blk {
		return math.MaxInt64, nil
	}
	return int64(avail * blk), nil
}

// AvailableDiskBytes returns the number of free bytes available to an unprivileged caller
// on the filesystem containing path.
func AvailableDiskBytes(path string) (int64, error) {
	u, err := VolumeDiskUsage(path)
	if err != nil {
		return 0, err
	}
	return u.FreeBytes, nil
}

func calcDiskUsage[B ~int64 | ~uint64 | ~int32 | ~uint32 | ~int | ~uint, S ~int64 | ~uint64 | ~int32 | ~uint32 | ~int | ~uint](blocks, bfree, bavail B, bsize S) (DiskUsage, error) {
	total, err := calcAvailableDiskBytes(blocks, bsize)
	if err != nil {
		return DiskUsage{}, err
	}
	free, err := calcAvailableDiskBytes(bavail, bsize)
	if err != nil {
		return DiskUsage{}, err
	}
	bfreeBytes, err := calcAvailableDiskBytes(bfree, bsize)
	if err != nil {
		return DiskUsage{}, err
	}
	used := total - bfreeBytes
	if used < 0 {
		used = 0
	}
	return DiskUsage{
		TotalBytes: total,
		UsedBytes:  used,
		FreeBytes:  free,
	}, nil
}

// VolumeDiskUsage returns total, physically used, and unprivileged-free bytes on the
// filesystem containing path.
func VolumeDiskUsage(path string) (DiskUsage, error) {
	if path == "" {
		return DiskUsage{}, fmt.Errorf("diskfree: empty path")
	}
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return DiskUsage{}, err
	}
	return calcDiskUsage(st.Blocks, st.Bfree, st.Bavail, st.Bsize)
}

// allocatedFileBytes returns a conservative count of local disk bytes reclaimed by unlinking
// a regular file (excluding sparse holes and multi-link hardlinks whose blocks stay allocated).
func allocatedFileBytes(fi os.FileInfo) int64 {
	if fi == nil || !fi.Mode().IsRegular() {
		return 0
	}
	size := fi.Size()
	if size <= 0 {
		return 0
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return size
	}
	if st.Nlink > 1 || st.Blocks <= 0 {
		return 0
	}
	const blockUnit = 512
	if uint64(st.Blocks) > uint64(math.MaxInt64)/blockUnit {
		return size
	}
	alloc := int64(uint64(st.Blocks) * blockUnit)
	if alloc > size {
		return size
	}
	return alloc
}
