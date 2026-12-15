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
