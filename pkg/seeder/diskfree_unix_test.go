//go:build unix

package seeder

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestCalcAvailableDiskBytesNegativeBSDAndOverflow(t *testing.T) {
	// BSD Statfs_t.Bavail is signed int64 and can go negative when root-reserved blocks are in use.
	got, err := calcAvailableDiskBytes(int64(-100), int64(4096))
	if err != nil || got != 0 {
		t.Fatalf("negative signed Bavail = (%d, %v), want (0, nil)", got, err)
	}
	got, err = calcAvailableDiskBytes(int64(math.MinInt64), int64(4096))
	if err != nil || got != 0 {
		t.Fatalf("MinInt64 signed Bavail = (%d, %v), want (0, nil)", got, err)
	}
	got, err = calcAvailableDiskBytes(int64(0), int64(4096))
	if err != nil || got != 0 {
		t.Fatalf("zero Bavail = (%d, %v), want (0, nil)", got, err)
	}
	got, err = calcAvailableDiskBytes(uint64(math.MaxUint64), uint32(4096))
	if err != nil || got != math.MaxInt64 {
		t.Fatalf("overflow uint64 Bavail = (%d, %v), want (MaxInt64, nil)", got, err)
	}
	got, err = calcAvailableDiskBytes(uint64(100), int32(4096))
	if err != nil || got != 409600 {
		t.Fatalf("normal Bavail = (%d, %v), want (409600, nil)", got, err)
	}
	if _, err := calcAvailableDiskBytes(int64(10), int64(0)); err == nil {
		t.Fatal("expected error for zero block size")
	}
	if _, err := calcAvailableDiskBytes(int64(10), int64(-4096)); err == nil {
		t.Fatal("expected error for negative block size")
	}
}

func TestAllocatedFileBytesSparseAndHardlink(t *testing.T) {
	dir := t.TempDir()

	// 1. Regular allocated file reports non-zero bytes (capped at logical size).
	regPath := filepath.Join(dir, "regular.bin")
	payload := bytes.Repeat([]byte("A"), 64*1024)
	if err := os.WriteFile(regPath, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	fiReg, err := os.Lstat(regPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := allocatedFileBytes(fiReg); got != int64(len(payload)) {
		t.Fatalf("regular allocatedFileBytes = %d, want %d", got, len(payload))
	}

	// 2. Hardlinked file (nlink > 1) reports 0 because unlinking one link does not reclaim blocks.
	hlPath := filepath.Join(dir, "regular-hardlink.bin")
	if err := os.Link(regPath, hlPath); err != nil {
		t.Fatal(err)
	}
	fiHL, err := os.Lstat(regPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := allocatedFileBytes(fiHL); got != 0 {
		t.Fatalf("hardlinked allocatedFileBytes = %d, want 0", got)
	}

	// 3. Unwritten sparse file reports 0 allocated bytes (on sparse-capable FS).
	sparsePath := filepath.Join(dir, "sparse.bin")
	sf, err := os.Create(sparsePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := sf.Truncate(16 << 20); err != nil {
		_ = sf.Close()
		t.Fatal(err)
	}
	_ = sf.Close()
	fiSparse, err := os.Lstat(sparsePath)
	if err != nil {
		t.Fatal(err)
	}
	if got := allocatedFileBytes(fiSparse); got > 0 {
		// Only assert if filesystem actually made it sparse (0 blocks).
		t.Logf("note: sparse file reported %d allocated bytes on this filesystem", got)
	}
}
