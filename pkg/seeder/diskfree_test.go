package seeder

import (
	"path/filepath"
	"testing"
)

func TestAvailableDiskBytes(t *testing.T) {
	dir := t.TempDir()
	free, err := AvailableDiskBytes(dir)
	if err != nil {
		t.Fatalf("AvailableDiskBytes(%q): %v", dir, err)
	}
	if free <= 0 {
		t.Fatalf("expected positive free disk bytes on temp dir, got %d", free)
	}

	if _, err := AvailableDiskBytes(""); err == nil {
		t.Fatal("expected error for empty path")
	}
	missing := filepath.Join(dir, "does-not-exist-subdir")
	if _, err := AvailableDiskBytes(missing); err == nil {
		t.Fatalf("expected error for nonexistent path %q", missing)
	}
}

func TestVolumeDiskUsage(t *testing.T) {
	dir := t.TempDir()
	u, err := VolumeDiskUsage(dir)
	if err != nil {
		t.Fatalf("VolumeDiskUsage(%q): %v", dir, err)
	}
	if u.TotalBytes <= 0 || u.FreeBytes <= 0 {
		t.Fatalf("expected positive total and free disk bytes, got %+v", u)
	}
	if u.UsedBytes < 0 || u.UsedBytes > u.TotalBytes {
		t.Fatalf("expected used bytes within [0, total], got %+v", u)
	}
	if _, err := VolumeDiskUsage(""); err == nil {
		t.Fatal("expected error for empty path")
	}
	missing := filepath.Join(dir, "does-not-exist-subdir")
	if _, err := VolumeDiskUsage(missing); err == nil {
		t.Fatalf("expected error for nonexistent path %q", missing)
	}
}
