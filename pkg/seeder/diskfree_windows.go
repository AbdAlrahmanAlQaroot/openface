//go:build windows

package seeder

import (
	"fmt"
	"math"
	"os"

	"golang.org/x/sys/windows"
)

func clampUint64ToInt64(v uint64) int64 {
	if v > uint64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(v)
}

// AvailableDiskBytes returns the number of free bytes available to the caller on the
// volume containing path.
func AvailableDiskBytes(path string) (int64, error) {
	u, err := VolumeDiskUsage(path)
	if err != nil {
		return 0, err
	}
	return u.FreeBytes, nil
}

// VolumeDiskUsage returns total, physically used, and caller-available free bytes on the
// volume containing path.
func VolumeDiskUsage(path string) (DiskUsage, error) {
	if path == "" {
		return DiskUsage{}, fmt.Errorf("diskfree: empty path")
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return DiskUsage{}, err
	}
	var freeBytesAvailable, totalBytes, totalFreeBytes uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeBytesAvailable, &totalBytes, &totalFreeBytes); err != nil {
		return DiskUsage{}, err
	}
	var used uint64
	if totalBytes > totalFreeBytes {
		used = totalBytes - totalFreeBytes
	}
	return DiskUsage{
		TotalBytes: clampUint64ToInt64(totalBytes),
		UsedBytes:  clampUint64ToInt64(used),
		FreeBytes:  clampUint64ToInt64(freeBytesAvailable),
	}, nil
}

// allocatedFileBytes returns local bytes for a regular file on Windows.
func allocatedFileBytes(fi os.FileInfo) int64 {
	if fi == nil || !fi.Mode().IsRegular() {
		return 0
	}
	if fi.Size() <= 0 {
		return 0
	}
	return fi.Size()
}
