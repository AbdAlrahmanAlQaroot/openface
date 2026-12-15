package torrentpack

import (
	"bytes"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCanonicalNamePackingStandardV1_1Normalization(t *testing.T) {
	cases := []struct {
		repoID   string
		subset   string
		revision string
		want     string
	}{
		{
			repoID:   "  /unsloth\\Qwen4-35B-A3B-GGUF/  ",
			subset:   "",
			revision: "  /3EF64303ABD01234567890.  ",
			want:     "unsloth--Qwen4-35B-A3B-GGUF@3ef64303abd0",
		},
		{
			repoID:   " .org/repo. ",
			subset:   "",
			revision: "\\ABCDEF0123456789/",
			want:     "org--repo@abcdef012345",
		},
		{
			repoID:   "  ..org\\sub/model.. ",
			subset:   "eng_Latn",
			revision: "  .DEADbeef123456. ",
			want:     "org--sub--model--eng_Latn@deadbeef1234",
		},
		{
			repoID:   "gpt2",
			subset:   "",
			revision: " ./\\ ",
			want:     "gpt2",
		},
	}
	for _, tc := range cases {
		got := CanonicalSubsetName(tc.repoID, tc.subset, tc.revision)
		if got != tc.want {
			t.Errorf("CanonicalSubsetName(%q, %q, %q) = %q, want %q", tc.repoID, tc.subset, tc.revision, got, tc.want)
		}
		if tc.subset == "" {
			if gotRepo := CanonicalRepoName(tc.repoID, tc.revision); gotRepo != tc.want {
				t.Errorf("CanonicalRepoName(%q, %q) = %q, want %q", tc.repoID, tc.revision, gotRepo, tc.want)
			}
		}
	}
}

func TestPackStreamRejectsInvalidPathsDuplicatesCollisionsNilOpenAndSizeDrift(t *testing.T) {
	okOpen := func(data []byte) func() (io.ReadCloser, error) {
		return func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data)), nil
		}
	}

	// 1. Backslash path normalization works on valid relative paths.
	res, err := PackStream([]FileSpec{
		{RelPath: `sub\weights.bin`, Size: 5, Open: okOpen([]byte("hello"))},
	}, PackOptions{Name: "org--norm@abcdef123456", Profile: PackProfileV1_1})
	if err != nil {
		t.Fatalf("expected valid backslash-normalized path to succeed, got %v", err)
	}
	if len(res.Files) != 1 || res.Files[0].Path != "sub/weights.bin" {
		t.Fatalf("unexpected normalized packed files: %+v", res.Files)
	}

	// 2. Invalid RelPaths rejected.
	badPaths := []string{
		"",
		"/leading.bin",
		`\leading.bin`,
		"trailing/",
		`trailing\`,
		"a//b.bin",
		"./a.bin",
		"../escape.bin",
		"a/../b.bin",
		"a/./b.bin",
		".",
		"..",
		"nul\x00byte.bin",
	}
	for _, p := range badPaths {
		if _, err := PackStream([]FileSpec{
			{RelPath: p, Size: 1, Open: okOpen([]byte("x"))},
		}, PackOptions{Name: "bad-path"}); err == nil {
			t.Errorf("SECURITY: PackStream accepted invalid RelPath %q", p)
		}
	}

	// 3. Nil Open reader factory rejected.
	if _, err := PackStream([]FileSpec{
		{RelPath: "a.bin", Size: 1, Open: nil},
	}, PackOptions{Name: "nil-open"}); err == nil {
		t.Fatal("expected PackStream to reject nil Open")
	}

	// 4. Negative Size rejected.
	if _, err := PackStream([]FileSpec{
		{RelPath: "a.bin", Size: -1, Open: okOpen([]byte("x"))},
	}, PackOptions{Name: "neg-size"}); err == nil {
		t.Fatal("expected PackStream to reject negative Size")
	}

	// 5. Overflowing totalBytes rejected.
	if _, err := PackStream([]FileSpec{
		{RelPath: "a.bin", Size: math.MaxInt64, Open: okOpen(nil)},
		{RelPath: "b.bin", Size: 1, Open: okOpen([]byte("x"))},
	}, PackOptions{Name: "overflow-size"}); err == nil {
		t.Fatal("expected PackStream to reject overflowing totalBytes")
	}

	// 6. Duplicate RelPaths rejected (including slash vs backslash equivalence).
	if _, err := PackStream([]FileSpec{
		{RelPath: "dir/file.bin", Size: 1, Open: okOpen([]byte("a"))},
		{RelPath: `dir\file.bin`, Size: 1, Open: okOpen([]byte("b"))},
	}, PackOptions{Name: "dup-path"}); err == nil {
		t.Fatal("SECURITY: PackStream accepted duplicate RelPath")
	}

	// 7. File/directory prefix collisions rejected.
	for _, pair := range [][2]string{
		{"a", "a/b"},
		{"a/b", "a"},
		{"dir/sub", "dir/sub/nested/file.bin"},
	} {
		if _, err := PackStream([]FileSpec{
			{RelPath: pair[0], Size: 1, Open: okOpen([]byte("a"))},
			{RelPath: pair[1], Size: 1, Open: okOpen([]byte("b"))},
		}, PackOptions{Name: "collision"}); err == nil {
			t.Errorf("SECURITY: PackStream accepted file/dir collision %q vs %q", pair[0], pair[1])
		}
	}

	// 8. insertFileTree rejects leaf/dir collision and duplicate overwrites directly.
	tree := make(map[string]any)
	if err := insertFileTree(tree, []string{"a"}, 1, bytes.Repeat([]byte{1}, 32)); err != nil {
		t.Fatal(err)
	}
	if err := insertFileTree(tree, []string{"a", "b"}, 1, bytes.Repeat([]byte{2}, 32)); err == nil {
		t.Fatal("SECURITY: insertFileTree allowed traversing through a leaf node")
	}
	if err := insertFileTree(tree, []string{"a"}, 1, bytes.Repeat([]byte{3}, 32)); err == nil {
		t.Fatal("SECURITY: insertFileTree allowed overwriting an existing key")
	}
	if err := insertFileTree(tree, []string{"dir", "child"}, 1, bytes.Repeat([]byte{4}, 32)); err != nil {
		t.Fatal(err)
	}
	if err := insertFileTree(tree, []string{"dir"}, 1, bytes.Repeat([]byte{5}, 32)); err == nil {
		t.Fatal("SECURITY: insertFileTree allowed overwriting a directory node with a leaf")
	}

	// 9. TOCTOU size drift rejected (including 0-byte declared vs non-empty stream!).
	driftCases := []struct {
		name     string
		declared int64
		actual   []byte
	}{
		{"grow", 5, []byte("hello-world")},
		{"shrink", 10, []byte("short")},
		{"zero_declared_nonempty", 0, []byte("surprise")},
	}
	for _, tc := range driftCases {
		for _, conc := range []int{1, 2} {
			_, err := PackStream([]FileSpec{
				{RelPath: "drift.bin", Size: tc.declared, Open: okOpen(tc.actual)},
			}, PackOptions{Name: "drift-test", Concurrency: conc})
			if err == nil || !strings.Contains(err.Error(), "size mismatch") {
				t.Errorf("SECURITY: PackStream(%s, conc=%d) expected size mismatch error, got %v", tc.name, conc, err)
			}
		}
	}
}

func TestCollectDirectoryFilesSiblingSymlinkDAGAndCycleGuard(t *testing.T) {
	sharedDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(sharedDir, "weights.bin"), []byte("shared-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	if err := os.Symlink(sharedDir, filepath.Join(root, "link1")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(sharedDir, filepath.Join(root, "link2")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// Also plant an ancestor symlink cycle pointing back to root.
	if err := os.Symlink(root, filepath.Join(root, "self_loop")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	specs, err := CollectDirectoryFilesWithProfile(root, PackProfileV1_1)
	if err != nil {
		t.Fatalf("CollectDirectoryFilesWithProfile failed on valid sibling symlink DAG + cycle: %v", err)
	}
	got := make([]string, 0, len(specs))
	for _, s := range specs {
		got = append(got, s.RelPath)
	}
	if len(got) != 2 || got[0] != "link1/weights.bin" || got[1] != "link2/weights.bin" {
		t.Fatalf("expected both sibling symlink targets [link1/weights.bin link2/weights.bin], got %v", got)
	}
}
