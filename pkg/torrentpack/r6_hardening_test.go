package torrentpack

import (
	"bytes"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestValidCachedResultOverflowFreeNumPieces(t *testing.T) {
	// math.MaxInt64 previously overflowed (size + pieceLen - 1) / pieceLen to negative.
	res := FileHashResult{
		SizeBytes:   math.MaxInt64,
		SHA256Hex:   strings.Repeat("a", 64),
		PiecesRoot:  bytes.Repeat([]byte{1}, 32),
		V1PieceSHA1: bytes.Repeat([]byte{2}, 20),
	}
	if validCachedResult(res, math.MaxInt64, 256*1024) {
		t.Fatal("SECURITY: validCachedResult accepted bogus entry for math.MaxInt64 size")
	}
	if validCachedResult(res, math.MaxInt64, 1) {
		t.Fatal("SECURITY: validCachedResult accepted bogus entry for math.MaxInt64 size with pieceLen=1")
	}
	if validCachedResult(FileHashResult{SizeBytes: -1, SHA256Hex: strings.Repeat("a", 64)}, -1, 256*1024) {
		t.Fatal("SECURITY: validCachedResult accepted negative size")
	}
	if validCachedResult(FileHashResult{SizeBytes: 100, SHA256Hex: strings.Repeat("a", 64)}, 100, 0) {
		t.Fatal("SECURITY: validCachedResult accepted zero pieceLen")
	}

	// Valid exact-boundary and multi-piece results still pass cleanly.
	exactOne := FileHashResult{
		SizeBytes:   256 * 1024,
		SHA256Hex:   strings.Repeat("b", 64),
		PiecesRoot:  bytes.Repeat([]byte{3}, 32),
		V1PieceSHA1: bytes.Repeat([]byte{4}, 20),
	}
	if !validCachedResult(exactOne, 256*1024, 256*1024) {
		t.Fatal("validCachedResult rejected valid 1-piece exact-boundary result")
	}
	twoPieces := FileHashResult{
		SizeBytes:   256*1024 + 1,
		SHA256Hex:   strings.Repeat("c", 64),
		PiecesRoot:  bytes.Repeat([]byte{5}, 32),
		PieceLayer:  bytes.Repeat([]byte{6}, 64),
		V1PieceSHA1: bytes.Repeat([]byte{7}, 40),
	}
	if !validCachedResult(twoPieces, 256*1024+1, 256*1024) {
		t.Fatal("validCachedResult rejected valid 2-piece result")
	}
}

func TestBlockRealPadPathsInExclusionsCollectAndPackStream(t *testing.T) {
	// 1. v1.0 and v1.1 path exclusion rules both exclude .pad and .pad/...
	for _, profile := range []string{PackProfileV1, PackProfileV1_1} {
		for _, p := range []string{".pad", ".pad/262140", ".pad/1-262140", ".pad/nested/evil"} {
			if !ShouldExcludePathForProfile(profile, p) {
				t.Errorf("SECURITY: ShouldExcludePathForProfile(%q, %q) = false, want true", profile, p)
			}
		}
	}
	if !ShouldExcludePath(".pad") || !ShouldExcludePath(".pad/12345") {
		t.Fatal("SECURITY: v1.0 ShouldExcludePath must exclude .pad and .pad/...")
	}

	// 2. CollectDirectoryFiles (v1.0) and CollectDirectoryFilesWithProfile (v1.1) skip real .pad/ files on disk.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".pad"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".pad", "262140"), []byte("spoofed-pad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "weights.bin"), []byte("real-weights"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, profile := range []string{PackProfileV1, PackProfileV1_1} {
		specs, err := CollectDirectoryFilesWithProfile(dir, profile)
		if err != nil {
			t.Fatalf("CollectDirectoryFilesWithProfile(%q) failed: %v", profile, err)
		}
		if len(specs) != 1 || specs[0].RelPath != "weights.bin" {
			t.Fatalf("SECURITY: profile %q failed to exclude .pad dir: got %+v", profile, specs)
		}
		if _, err := PackDirectory(dir, PackOptions{Name: "pad-test", Profile: profile}); err != nil {
			t.Fatalf("PackDirectory(%q) failed: %v", profile, err)
		}
	}

	// 3. Direct PackStream MUST reject real files whose first path segment is ".pad" under both profiles
	//    without opening any file readers.
	var opened atomic.Int32
	mkSpec := func(rel string) FileSpec {
		return FileSpec{
			RelPath: rel,
			Size:    4,
			Open: func() (io.ReadCloser, error) {
				opened.Add(1)
				return io.NopCloser(bytes.NewReader([]byte("test"))), nil
			},
		}
	}
	for _, profile := range []string{PackProfileV1, PackProfileV1_1} {
		for _, badRel := range []string{".pad", ".pad/262140", ".pad/1-262140", `.pad\evil`, ".pad/sub/file.bin"} {
			_, err := PackStream([]FileSpec{mkSpec("a.bin"), mkSpec(badRel)}, PackOptions{Name: "reject-pad", Profile: profile})
			if err == nil || !strings.Contains(err.Error(), ".pad") {
				t.Fatalf("SECURITY: PackStream(profile=%q) accepted real .pad path %q (err=%v)", profile, badRel, err)
			}
		}
	}
	if opened.Load() != 0 {
		t.Fatalf("SECURITY: rejected .pad paths opened %d reader(s)", opened.Load())
	}
}
