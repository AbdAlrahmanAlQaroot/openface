//go:build windows

package seeder

import (
	"fmt"
	"math"
	"os"

	"golang.org/x/sys/windows"
)

// AvailableDiskBytes returns the number of free bytes available to the caller on the
// volume containing path.
func AvailableDiskBytes(path string) (int64, error) {
	if path == "" {
		return 0, fmt.Errorf("diskfree: empty path")
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var freeBytesAvailable, totalBytes, totalFreeBytes uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeBytesAvailable, &totalBytes, &totalFreeBytes); err != nil {
		return 0, err
	}
	if freeBytesAvailable > uint64(math.MaxInt64) {
		return math.MaxInt64, nil
	}
	return int64(freeBytesAvailable), nil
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
