//go:build unix

package crossseed

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func TestUnixSparseFilesystemProbeAndNonSparseCapEnforcement(t *testing.T) {
	origBlocksFn := unixProbeBlocksFn
	t.Cleanup(func() { unixProbeBlocksFn = origBlocksFn })

	// 1. Live probe on standard Unix temp directory (APFS/ext4/tmpfs) must succeed and clean up its temp probe file.
	dir := t.TempDir()
	ok, err := probePadDirSparseUnix(dir)
	if err != nil || !ok {
		t.Fatalf("expected real Unix temp dir %s to support sparse files, ok=%v err=%v", dir, ok, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected sparse probe to clean up temp file, leftover entries: %v", entries)
	}

	const bigPiece int64 = 256 << 20 // 256 MiB
	padLen := bigPiece - 1
	files := []manifest.FileEntry{
		{Path: "a.safetensors", SizeBytes: 1},
		{Path: "b.safetensors", SizeBytes: 1},
	}
	matched := []MatchedFile{
		{ManifestPath: "a.safetensors", SizeBytes: 1},
		{ManifestPath: "b.safetensors", SizeBytes: 1},
	}
	torBytes := makeSyntheticPadTorrent(t, bigPiece, []map[string]any{
		{"length": int64(1), "path": []any{"a.safetensors"}},
		{"length": padLen, "path": []any{".pad", fmt.Sprintf("1-%d", padLen)}},
		{"length": int64(1), "path": []any{"b.safetensors"}},
		{"length": padLen, "path": []any{".pad", fmt.Sprintf("2-%d", padLen)}},
	})

	// 2. Simulate a non-sparse Unix mount (FAT32/exFAT/HFS+) where 1 MiB Truncate allocates 2048 512-byte blocks.
	var probeCalls atomic.Int32
	unixProbeBlocksFn = func(_ *os.File) (int64, error) {
		probeCalls.Add(1)
		return unixSparseProbeSize / 512, nil // 1 MiB allocated -> non-sparse!
	}

	nonSparseStage1 := t.TempDir()
	err = StagePadFiles(nonSparseStage1, manifest.Manifest{
		PieceLength:    bigPiece,
		PackingVersion: torrentpack.PackProfileV1_1,
		Files:          files,
	}, matched)
	if err == nil || !strings.Contains(err.Error(), "256 MiB") {
		t.Fatalf("expected non-sparse Unix mount to enforce 256 MiB cap in StagePadFiles, got %v", err)
	}
	if gotCalls := probeCalls.Load(); gotCalls != 1 {
		t.Fatalf("expected padDir sparse probe to run once per StagePadFiles call, got %d calls", gotCalls)
	}

	probeCalls.Store(0)
	nonSparseStage2 := t.TempDir()
	err = StagePadFilesFromTorrent(nonSparseStage2, torBytes)
	if err == nil || !strings.Contains(err.Error(), "256 MiB") {
		t.Fatalf("expected non-sparse Unix mount to enforce 256 MiB cap in StagePadFilesFromTorrent, got %v", err)
	}
	if gotCalls := probeCalls.Load(); gotCalls != 1 {
		t.Fatalf("expected padDir sparse probe to run once per StagePadFilesFromTorrent call, got %d calls", gotCalls)
	}

	// Single pad file <= 256 MiB still succeeds on non-sparse Unix mount.
	singleNonSparse := t.TempDir()
	if err := StagePadFiles(singleNonSparse, manifest.Manifest{
		PieceLength:    bigPiece,
		PackingVersion: torrentpack.PackProfileV1_1,
		Files:          files,
	}, matched[:1]); err != nil {
		t.Fatalf("expected single pad file <= 256 MiB to succeed on non-sparse Unix mount, got %v", err)
	}

	// 3. Fstat error fails closed (returns markedSparse=false -> enforces 256 MiB cap).
	unixProbeBlocksFn = func(_ *os.File) (int64, error) {
		return 0, errors.New("simulated fstat EIO")
	}
	errDir := t.TempDir()
	err = StagePadFiles(errDir, manifest.Manifest{
		PieceLength:    bigPiece,
		PackingVersion: torrentpack.PackProfileV1_1,
		Files:          files,
	}, matched)
	if err == nil || !strings.Contains(err.Error(), "256 MiB") {
		t.Fatalf("expected fstat error to fail closed to 256 MiB non-sparse cap, got %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(errDir, ".pad", fmt.Sprintf("2-%d", padLen))); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected rejected pad file not to remain on disk, statErr=%v", statErr)
	}
}

func TestProbePadDirSparseUnixAllowsZFSAndSELinuxXattrMetadata(t *testing.T) {
	origBlocksFn := unixProbeBlocksFn
	t.Cleanup(func() { unixProbeBlocksFn = origBlocksFn })

	cases := []struct {
		name       string
		blocks     int64
		wantSparse bool
	}{
		{name: "apfs_ext4_zero_blocks", blocks: 0, wantSparse: true},
		{name: "openzfs_512b_dnode_metadata", blocks: 1, wantSparse: true},
		{name: "selinux_4k_xattr_block", blocks: 8, wantSparse: true},
		{name: "exact_64kib_threshold", blocks: maxSparseProbeAllocatedBytes / 512, wantSparse: true},
		{name: "above_64kib_threshold", blocks: maxSparseProbeAllocatedBytes/512 + 1, wantSparse: false},
		{name: "fat32_exfat_1mib_non_sparse", blocks: unixSparseProbeSize / 512, wantSparse: false},
		{name: "negative_blocks_fail_closed", blocks: -1, wantSparse: false},
	}

	dir := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			unixProbeBlocksFn = func(_ *os.File) (int64, error) {
				return tc.blocks, nil
			}
			gotSparse, err := probePadDirSparseUnix(dir)
			if gotSparse != tc.wantSparse {
				t.Fatalf("probePadDirSparseUnix(blocks=%d) = (%v, %v), want sparse=%v", tc.blocks, gotSparse, err, tc.wantSparse)
			}
			if tc.wantSparse && err != nil {
				t.Fatalf("expected nil error for sparse blocks=%d, got %v", tc.blocks, err)
			}
			if !tc.wantSparse && err == nil {
				t.Fatalf("expected non-nil error for non-sparse blocks=%d", tc.blocks)
			}
		})
	}
}
