package torrentpack

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCanonicalSubsetNamePackStreamAndPackDirectoryNameSanitization(t *testing.T) {
	// 1. CanonicalSubsetName falls back to "openface-archive" when repoID has no alphanumeric content,
	//    and sanitizes interior '/', '\', '..', ':', NUL, whitespace, and control chars in revision.
	cases := []struct {
		repoID   string
		subset   string
		revision string
		want     string
	}{
		{"...", "", "", "openface-archive"},
		{"...", "", "abcdef1234567890", "openface-archive@abcdef123456"},
		{" . / . ", "eng", "", "openface-archive--eng"},
		{" . / . ", "", "", "openface-archive"},
		{"---", "", "rev1", "openface-archive@rev1"},
		{"org/repo", "", "../../etc/passwd", "org--repo@etc-passwd"},
		{"org/repo", "", "a/../../b\\c:d\x00e\nf", "org--repo@a-b-c-d-e-f"},
		{"org/repo", "", "abc..def", "org--repo@abc-def"},
		{"org/repo", "", "   \t\r\n  ", "org--repo"},
	}
	for _, tc := range cases {
		got := CanonicalSubsetName(tc.repoID, tc.subset, tc.revision)
		if got != tc.want {
			t.Errorf("CanonicalSubsetName(%q, %q, %q) = %q, want %q", tc.repoID, tc.subset, tc.revision, got, tc.want)
		}
		if err := validateTorrentName(got); err != nil {
			t.Errorf("CanonicalSubsetName(%q, %q, %q) produced invalid torrent name %q: %v", tc.repoID, tc.subset, tc.revision, got, err)
		}
		if strings.Contains(got, "..") || strings.ContainsAny(got, "/\\:\x00\r\n\t ") {
			t.Errorf("SECURITY: CanonicalSubsetName(%q, %q, %q) leaked unsafe chars in %q", tc.repoID, tc.subset, tc.revision, got)
		}
	}

	// 2. PackStream rejects invalid explicit opts.Name without opening any file specs.
	var opened atomic.Int32
	spec := FileSpec{
		RelPath: "config.json",
		Size:    2,
		Open: func() (io.ReadCloser, error) {
			opened.Add(1)
			return io.NopCloser(bytes.NewReader([]byte("{}"))), nil
		},
	}
	for _, badName := range []string{".", "..", "   ", "org/repo", `org\repo`, "bad\x00name", "bad\nname", "bad\rname", "bad\x1bname", "bad\x7fname"} {
		if _, err := PackStream([]FileSpec{spec}, PackOptions{Name: badName}); err == nil {
			t.Errorf("SECURITY: PackStream accepted invalid Name %q", badName)
		}
	}
	if got := opened.Load(); got != 0 {
		t.Fatalf("expected invalid PackOptions.Name to fail before opening files, opened=%d", got)
	}

	// 3. PackDirectory(".", PackOptions{}) falls back cleanly to "openface-archive" instead of failing on ".".
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "weights.bin"), []byte("ok-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	res, err := PackDirectory(".", PackOptions{Profile: PackProfileV1_1})
	if err != nil {
		t.Fatalf("PackDirectory(\".\", ...) failed: %v", err)
	}
	if res.Name != "openface-archive" {
		t.Fatalf("expected PackDirectory(\".\") fallback name %q, got %q", "openface-archive", res.Name)
	}
}

type countingInfiniteReader struct {
	readBytes *atomic.Int64
}

func (r *countingInfiniteReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'Z'
	}
	r.readBytes.Add(int64(len(p)))
	return len(p), nil
}

func (r *countingInfiniteReader) Close() error { return nil }

func TestHashFileSpecBoundsOversizedInfiniteStreamRead(t *testing.T) {
	for _, declaredSize := range []int64{0, 1024} {
		for _, conc := range []int{1, 2} {
			t.Run(fmt.Sprintf("size_%d_conc_%d", declaredSize, conc), func(t *testing.T) {
				var readBytes atomic.Int64
				_, err := PackStream([]FileSpec{
					{
						RelPath: "infinite.bin",
						Size:    declaredSize,
						Open: func() (io.ReadCloser, error) {
							return &countingInfiniteReader{readBytes: &readBytes}, nil
						},
					},
				}, PackOptions{Name: "bounded-stream", Concurrency: conc})
				if err == nil || !strings.Contains(err.Error(), "size mismatch") {
					t.Fatalf("SECURITY: expected size mismatch error for infinite stream (size=%d), got %v", declaredSize, err)
				}
				if got := readBytes.Load(); got > declaredSize+1 {
					t.Fatalf("SECURITY: infinite stream read %d bytes (limit %d)", got, declaredSize+1)
				}
			})
		}
	}
}

func TestCollectDirectoryFilesDiamondSymlinkDAGAndTwoHopSubdirCycle(t *testing.T) {
	// 1. Acyclic diamond symlink DAG (2^14 = 16,384 paths > maxSymlinkExpansions=4096) fails fast.
	dagRoot := t.TempDir()
	const levels = 14
	dirs := make([]string, levels+1)
	for i := 0; i <= levels; i++ {
		d := filepath.Join(dagRoot, fmt.Sprintf("d%02d", i))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		dirs[i] = d
	}
	if err := os.WriteFile(filepath.Join(dirs[levels], "leaf.bin"), []byte("leaf"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < levels; i++ {
		if err := os.Symlink(dirs[i+1], filepath.Join(dirs[i], "a")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := os.Symlink(dirs[i+1], filepath.Join(dirs[i], "b")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	if _, err := CollectDirectoryFilesWithProfile(dirs[0], PackProfileV1_1); err == nil || !strings.Contains(err.Error(), "exceed max limit") {
		t.Fatalf("SECURITY: expected symlink expansion budget error on diamond DAG, got %v", err)
	}

	// 2. Mutual 2-hop regular-subdir symlink cycle:
	//    root/sub1/f1.txt, root/sub1/to2 -> root/sub2
	//    root/sub2/f2.txt, root/sub2/to1 -> root/sub1
	//    Must detect cycle immediately on first return WITHOUT emitting sub1/to2/to1/f1.txt or sub2/to1/to2/f2.txt!
	cycRoot := t.TempDir()
	sub1 := filepath.Join(cycRoot, "sub1")
	sub2 := filepath.Join(cycRoot, "sub2")
	if err := os.MkdirAll(sub1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub1, "f1.txt"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub2, "f2.txt"), []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sub2, filepath.Join(sub1, "to2")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(sub1, filepath.Join(sub2, "to1")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	specs, err := CollectDirectoryFilesWithProfile(cycRoot, PackProfileV1_1)
	if err != nil {
		t.Fatalf("CollectDirectoryFilesWithProfile failed on 2-hop cycle: %v", err)
	}
	got := make([]string, 0, len(specs))
	for _, s := range specs {
		got = append(got, s.RelPath)
	}
	want := []string{
		"sub1/f1.txt",
		"sub1/to2/f2.txt",
		"sub2/f2.txt",
		"sub2/to1/f1.txt",
	}
	if len(got) != len(want) {
		t.Fatalf("2-hop regular-subdir cycle duplicated files: got=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("2-hop cycle path[%d] = %q, want %q (all=%v)", i, got[i], want[i], got)
		}
	}
}
