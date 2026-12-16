package crossseed

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/openface-ai/openface/pkg/bencode"
	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/snapshotcache"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestScanEcosystemAnchorGuardCacheAndTraversal(t *testing.T) {
	// Build two verified catalog repos:
	// 1. Qwen/Qwen3-Test: has a 200 KiB safetensors weight + small config.json + shared LICENSE.
	// 2. bartowski/GGUF-Test: has two 300 KiB GGUF files + the EXACT same LICENSE.
	weightA := bytes.Repeat([]byte("A1B2C3D4"), 25*1024)  // 200 KiB
	configA := []byte(`{"model_type":"qwen3","hidden_size":1024}`)
	sharedTokenizer := bytes.Repeat([]byte(`{"token":"qw"}`), 10*1024) // 140 KiB (> minAnchor, shared across family!)
	sharedLicense := []byte("Apache License 2.0 — shared boilerplate file across many repos")

	gguf1 := bytes.Repeat([]byte("GGUF_Q4_"), 38*1024) // 304 KiB (non-piece-aligned with 256 KiB pieces!)
	gguf2 := bytes.Repeat([]byte("GGUF_Q8_"), 40*1024) // 320 KiB

	packA, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: ".gitkeep", Size: 0, Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(nil)), nil }},
		{RelPath: "LICENSE", Size: int64(len(sharedLicense)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(sharedLicense)), nil }},
		{RelPath: "config.json", Size: int64(len(configA)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(configA)), nil }},
		{RelPath: "model.safetensors", Size: int64(len(weightA)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(weightA)), nil }},
		{RelPath: "tokenizer.json", Size: int64(len(sharedTokenizer)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(sharedTokenizer)), nil }},
	}, torrentpack.PackOptions{Name: "Qwen--Qwen3-Test@1111111111111111111111111111111111111111"})
	if err != nil {
		t.Fatal(err)
	}

	packB, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "LICENSE", Size: int64(len(sharedLicense)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(sharedLicense)), nil }},
		{RelPath: "qwen-q4.gguf", Size: int64(len(gguf1)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(gguf1)), nil }},
		{RelPath: "qwen-q8.gguf", Size: int64(len(gguf2)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(gguf2)), nil }},
	}, torrentpack.PackOptions{Name: "bartowski--GGUF-Test@2222222222222222222222222222222222222222"})
	if err != nil {
		t.Fatal(err)
	}

	packC, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "LICENSE", Size: int64(len(sharedLicense)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(sharedLicense)), nil }},
		{RelPath: "tokenizer.json", Size: int64(len(sharedTokenizer)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(sharedTokenizer)), nil }},
		{RelPath: "unowned.safetensors", Size: 210 * 1024, Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("Z"), 210*1024))), nil }},
	}, torrentpack.PackOptions{Name: "other--Unowned@3333333333333333333333333333333333333333"})
	if err != nil {
		t.Fatal(err)
	}

	toManifest := func(repoID, rev string, pr *torrentpack.PackResult) catalog.Entry {
		files := make([]manifest.FileEntry, 0, len(pr.Files))
		for _, f := range pr.Files {
			files = append(files, manifest.FileEntry{
				Path:       f.Path,
				SizeBytes:  f.SizeBytes,
				SHA256:     f.SHA256Hex,
				PiecesRoot: f.PiecesRootHex,
			})
		}
		return catalog.Entry{
			HasTorrentBlob: true,
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         repoID,
				RepoType:       "model",
				Revision:       rev,
				TotalSizeBytes: pr.TotalBytes,
				PieceLength:    pr.PieceLength,
				InfoHashV1:     pr.InfoHashV1,
				InfoHashV2:     pr.InfoHashV2,
				Files:          files,
			},
		}
	}

	idx := snapshotcache.BuildFileIndex([]catalog.Entry{
		toManifest("Qwen/Qwen3-Test", strings.Repeat("1", 40), packA),
		toManifest("bartowski/GGUF-Test", strings.Repeat("2", 40), packB),
		toManifest("other/Unowned", strings.Repeat("3", 40), packC),
	})

	// Simulate messy real-world user disks:
	// - piratefaceDir has full Qwen3-Test under an arbitrary folder name!
	// - lmStudioDir has ONLY qwen-q4.gguf (partial single-file match!) + unrelated big junk file.
	// - randomDir has ONLY the shared LICENSE (must NOT trigger other/Unowned!) + a symlink pointing outside!
	root := t.TempDir()
	pfDir := filepath.Join(root, "pirateface", "qwen3-custom-folder")
	lmDir := filepath.Join(root, "lm-studio", "bartowski", "qwen-q4")
	junkDir := filepath.Join(root, "random-project")
	secretDir := t.TempDir() // Outside root!
	for _, d := range []string{pfDir, lmDir, junkDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(pfDir, "model.safetensors"), weightA, 0o644)
	_ = os.WriteFile(filepath.Join(pfDir, "config.json"), configA, 0o644)
	_ = os.WriteFile(filepath.Join(pfDir, "tokenizer.json"), sharedTokenizer, 0o644)
	_ = os.WriteFile(filepath.Join(pfDir, "LICENSE"), sharedLicense, 0o644)

	_ = os.WriteFile(filepath.Join(lmDir, "renamed-local-model.gguf"), gguf1, 0o644)
	_ = os.WriteFile(filepath.Join(lmDir, "unrelated-video.mp4"), bytes.Repeat([]byte("V"), 77777), 0o644)

	_ = os.WriteFile(filepath.Join(junkDir, "LICENSE"), sharedLicense, 0o644)
	_ = os.WriteFile(filepath.Join(junkDir, "tokenizer.json"), sharedTokenizer, 0o644)
	// Plant an external symlink to verify default FollowSymlinks=false ignores it completely.
	secretWeight := filepath.Join(secretDir, "unowned.safetensors")
	_ = os.WriteFile(secretWeight, bytes.Repeat([]byte("Z"), 210*1024), 0o644)
	_ = os.Symlink(secretWeight, filepath.Join(junkDir, "escape-link.safetensors"))

	cachePath := filepath.Join(t.TempDir(), "cross-seed-cache.json")
	res, err := Scan(idx, ScanOptions{
		Dirs:           []string{root},
		HashCachePath:  cachePath,
		MinAnchorBytes: 100 * 1024, // 100 KiB for fast test fixtures
	})
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}

	// Must match Qwen/Qwen3-Test (FULL) and bartowski/GGUF-Test (PARTIAL single GGUF),
	// and MUST NOT match other/Unowned (neither via shared LICENSE, >minAnchor shared tokenizer.json, nor via ignored symlink)!
	if len(res.Matches) != 2 {
		t.Fatalf("expected exactly 2 matched repos, got %d: %+v", len(res.Matches), res.Matches)
	}
	// Unrelated 77777-byte video must be skipped by byte-size pre-filter without hashing.
	if res.Stats.FilesHashed != 7 { // weightA, configA, pf tokenizer, pf LICENSE, gguf1, junk LICENSE, junk tokenizer
		t.Fatalf("expected 7 hashed size-candidates (skipping unrelated video & symlink), got %+v", res.Stats)
	}

	byRepo := map[string]RepoMatch{}
	for _, rm := range res.Matches {
		byRepo[rm.RepoID] = rm
	}
	qwen, ok := byRepo["Qwen/Qwen3-Test"]
	if !ok || !qwen.FullMatch || len(qwen.MatchedFiles) != 5 {
		t.Fatalf("expected full match on Qwen/Qwen3-Test (4 non-empty incl. tokenizer.json + 1 0-byte file), got %+v", qwen)
	}
	ggufMatch, ok := byRepo["bartowski/GGUF-Test"]
	if !ok || ggufMatch.FullMatch || len(ggufMatch.MatchedFiles) != 1 || ggufMatch.MatchedFiles[0].ManifestPath != "qwen-q4.gguf" {
		t.Fatalf("expected single-file match on bartowski/GGUF-Test (qwen-q4.gguf), got %+v", ggufMatch)
	}
	if _, bad := byRepo["other/Unowned"]; bad {
		t.Fatalf("SECURITY/COLLISION: other/Unowned must NOT match via shared LICENSE or external symlink")
	}

	// Second scan must hit persistent disk hash cache with 0 files re-hashed!
	res2, err := Scan(idx, ScanOptions{
		Dirs:           []string{root},
		HashCachePath:  cachePath,
		MinAnchorBytes: 100 * 1024,
	})
	if err != nil {
		t.Fatalf("Scan #2 failed: %v", err)
	}
	if res2.Stats.FilesHashed != 0 || res2.Stats.CacheHits != 7 {
		t.Fatalf("expected 0 hashed & 7 cache hits on rescan, got %+v", res2.Stats)
	}

	// Path traversal defense in StageMatch.
	if _, err := StageMatch(t.TempDir(), "safe-torrent", []MatchedFile{{ManifestPath: "../../etc/passwd", LocalPath: filepath.Join(pfDir, "config.json")}}); err == nil {
		t.Fatalf("expected StageMatch to reject path traversal")
	}
	if _, err := StageMatch(t.TempDir(), "../evil", []MatchedFile{{ManifestPath: "config.json", LocalPath: filepath.Join(pfDir, "config.json")}}); err == nil {
		t.Fatalf("expected StageMatch to reject unsafe torrent name")
	}

	// End-to-end zero-copy piece verification of BOTH full and partial non-aligned BEP-47 matches
	// through the real p2p.Engine.SeedExistingLocal!
	stageBase := t.TempDir()
	eng, err := p2p.NewEngine(p2p.Config{
		DataDir:    stageBase,
		ListenPort: 0,
		Seed:       true,
		DisableDHT: true,
	})
	if err != nil {
		// Inside strict sandboxes without UDP/TCP listen permission, skip only the live socket engine step.
		if strings.Contains(err.Error(), "operation not permitted") {
			t.Logf("skipping live p2p socket test inside sandbox: %v", err)
			return
		}
		t.Fatalf("p2p.NewEngine: %v", err)
	}
	defer eng.Close()

	// 1. Verify full match (Qwen/Qwen3-Test) -> 100% verified bytes.
	linkRootA, err := StageMatch(stageBase, packA.Name, qwen.MatchedFiles)
	if err != nil {
		t.Fatalf("StageMatch A: %v", err)
	}
	if err := StagePadFiles(linkRootA, qwen.Entry.Manifest, qwen.MatchedFiles); err != nil {
		t.Fatalf("StagePadFiles A: %v", err)
	}
	torA, err := eng.SeedExistingLocal(packA.TorrentBytes)
	if err != nil {
		t.Fatalf("SeedExistingLocal A: %v", err)
	}
	if torA.BytesCompleted() < packA.TotalBytes {
		t.Fatalf("expected full match verified >= %d, got %d", packA.TotalBytes, torA.BytesCompleted())
	}

	// 2. Verify partial non-piece-aligned single GGUF match (304 KiB inside 256 KiB pieces -> spans .pad)!
	linkRootB, err := StageMatch(stageBase, packB.Name, ggufMatch.MatchedFiles)
	if err != nil {
		t.Fatalf("StageMatch B: %v", err)
	}
	if err := StagePadFiles(linkRootB, ggufMatch.Entry.Manifest, ggufMatch.MatchedFiles); err != nil {
		t.Fatalf("StagePadFiles B: %v", err)
	}
	torB, err := eng.SeedExistingLocal(packB.TorrentBytes)
	if err != nil {
		t.Fatalf("SeedExistingLocal B: %v", err)
	}
	if torB.BytesCompleted() < int64(len(gguf1)) {
		t.Fatalf("expected partial GGUF verified >= %d bytes (including boundary .pad piece), got %d", len(gguf1), torB.BytesCompleted())
	}
}

func TestScanContextCancellationAndStageOptions(t *testing.T) {
	root := t.TempDir()
	f1 := filepath.Join(root, "w1.safetensors")
	f2 := filepath.Join(root, "w2.safetensors")
	payload := bytes.Repeat([]byte("CANCEL-TEST"), 20*1024)
	if err := os.WriteFile(f1, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	idx := snapshotcache.BuildFileIndex([]catalog.Entry{{
		HasTorrentBlob: true,
		Manifest: manifest.Manifest{
			RepoID:         "org/cancel-demo",
			RepoType:       "model",
			InfoHashV2:     strings.Repeat("a", 64),
			TotalSizeBytes: int64(len(payload)),
			Files: []manifest.FileEntry{
				{Path: "w1.safetensors", SizeBytes: int64(len(payload)), SHA256: sha256Hex(payload)},
			},
		},
	}})

	// Pre-canceled context returns context.Canceled immediately.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ScanContext(ctx, idx, ScanOptions{Dirs: []string{root}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on pre-canceled context, got %v", err)
	}

	// Cancel mid-scan via OnProgress callback.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	_, err := ScanContext(ctx2, idx, ScanOptions{
		Dirs: []string{root},
		OnProgress: func(hashedFiles int, hashedBytes int64, currentPath string) {
			cancel2()
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled mid-scan, got %v", err)
	}

	// StageMatchWithOptions PreferHardlinks creates true hardlinks (same inode) for Docker clients.
	stageBase := filepath.Join(root, "stage-hardlink")
	linkRoot, stats, err := StageMatchWithOptions(stageBase, "demo-torrent", []MatchedFile{
		{ManifestPath: "w1.safetensors", LocalPath: f1, SizeBytes: int64(len(payload))},
	}, StageOptions{PreferHardlinks: true, PreferRelativeSymlinks: true})
	if err != nil {
		t.Fatalf("StageMatchWithOptions hardlink failed: %v", err)
	}
	if stats.Hardlinked != 1 || stats.AbsoluteSymlinks != 0 {
		t.Fatalf("expected 1 hardlinked file, got %+v", stats)
	}
	stSrc, _ := os.Lstat(f1)
	stDst, err := os.Lstat(filepath.Join(linkRoot, "w1.safetensors"))
	if err != nil || !os.SameFile(stSrc, stDst) || stDst.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("expected hardlinked regular file sharing inode with source, err=%v", err)
	}

	// StageMatchWithOptions PreferRelativeSymlinks creates relative symlinks.
	relBase := filepath.Join(root, "stage-relsym")
	relRoot, relStats, err := StageMatchWithOptions(relBase, "demo-rel", []MatchedFile{
		{ManifestPath: "nested/w1.safetensors", LocalPath: f1, SizeBytes: int64(len(payload))},
	}, StageOptions{PreferRelativeSymlinks: true})
	if err != nil {
		t.Fatalf("StageMatchWithOptions relative symlink failed: %v", err)
	}
	if relStats.RelativeSymlinks != 1 {
		t.Fatalf("expected 1 relative symlink, got %+v", relStats)
	}
	target, err := os.Readlink(filepath.Join(relRoot, "nested", "w1.safetensors"))
	if err != nil || filepath.IsAbs(target) {
		t.Fatalf("expected relative symlink target, got %q err=%v", target, err)
	}
	// Verify relative symlink resolves cleanly (even when t.TempDir() sits under a symlinked root like /var -> /private/var).
	if strings.Contains(filepath.ToSlash(target), "private/var") {
		t.Fatalf("expected EvalSymlinks-normalized stageBaseDir without /private/var detour in relative target %q", target)
	}
	if got, rerr := os.ReadFile(filepath.Join(relRoot, "nested", "w1.safetensors")); rerr != nil || !bytes.Equal(got, payload) {
		t.Fatalf("relative symlink failed to resolve back to payload: err=%v len=%d", rerr, len(got))
	}

	// P2-2: Intermediate directory symlink escape inside staging tree MUST be rejected by safeJoinUnder / StageMatchWithOptions.
	escapeStage := filepath.Join(root, "stage-escape")
	outsideDir := t.TempDir()
	torrentDir := filepath.Join(escapeStage, "escape-torrent")
	if err := os.MkdirAll(torrentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(torrentDir, "nested")); err == nil {
		_, _, symErr := StageMatchWithOptions(escapeStage, "escape-torrent", []MatchedFile{
			{ManifestPath: "nested/pwn.safetensors", LocalPath: f1, SizeBytes: int64(len(payload))},
		}, StageOptions{})
		if symErr == nil || !strings.Contains(symErr.Error(), "symlink escapes") {
			t.Fatalf("SECURITY: expected StageMatchWithOptions to reject intermediate symlink escape, got err=%v", symErr)
		}
		if _, statErr := os.Lstat(filepath.Join(outsideDir, "pwn.safetensors")); !os.IsNotExist(statErr) {
			t.Fatalf("SECURITY: StageMatchWithOptions wrote through escaping intermediate symlink into outsideDir!")
		}
	}
}

func TestParallelCandidateHashingDeterministicAcrossRuns(t *testing.T) {
	root := t.TempDir()
	var catalogEntries []catalog.Entry

	// Create 12 distinct multi-file repos (24 files total) plus duplicate copies in a later dir
	// so parallel hashing across workers is exercised AND deterministic first-walk-order matching is verified.
	for i := 0; i < 12; i++ {
		repoDir := filepath.Join(root, fmt.Sprintf("repo-%02d", i))
		if err := os.MkdirAll(repoDir, 0o755); err != nil {
			t.Fatal(err)
		}
		weight := bytes.Repeat([]byte{byte(0x10 + i), byte(0x80 + i)}, 80*1024+i*17) // ~160 KiB
		cfg := []byte(fmt.Sprintf(`{"repo":%d}`, i))
		if err := os.WriteFile(filepath.Join(repoDir, "model.safetensors"), weight, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repoDir, "config.json"), cfg, 0o644); err != nil {
			t.Fatal(err)
		}
		catalogEntries = append(catalogEntries, catalog.Entry{
			HasTorrentBlob: true,
			Manifest: manifest.Manifest{
				RepoID:         fmt.Sprintf("org/model-%02d", i),
				RepoType:       "model",
				Revision:       strings.Repeat("a", 40),
				InfoHashV2:     fmt.Sprintf("%064x", i+1),
				TotalSizeBytes: int64(len(weight) + len(cfg)),
				Files: []manifest.FileEntry{
					{Path: "config.json", SizeBytes: int64(len(cfg)), SHA256: sha256Hex(cfg)},
					{Path: "model.safetensors", SizeBytes: int64(len(weight)), SHA256: sha256Hex(weight)},
				},
			},
		})
	}
	// Duplicate copy of repo-00's weight in z-dup/ so walk order deterministically selects repo-00 first.
	dupDir := filepath.Join(root, "z-dup")
	if err := os.MkdirAll(dupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origWeight, err := os.ReadFile(filepath.Join(root, "repo-00", "model.safetensors"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dupDir, "model.safetensors"), origWeight, 0o644); err != nil {
		t.Fatal(err)
	}

	idx := snapshotcache.BuildFileIndex(catalogEntries)
	var first *ScanResult
	for run := 0; run < 5; run++ {
		var progCount int
		res, err := ScanContext(context.Background(), idx, ScanOptions{
			Dirs:           []string{root},
			MinAnchorBytes: 100 * 1024,
			OnProgress: func(hashedFiles int, hashedBytes int64, currentPath string) {
				progCount++
			},
		})
		if err != nil {
			t.Fatalf("run %d ScanContext failed: %v", run, err)
		}
		if res.Stats.FilesHashed != 25 || res.Stats.FullRepos != 12 || len(res.Matches) != 12 {
			t.Fatalf("run %d unexpected stats: %+v", run, res.Stats)
		}
		if progCount != 25 {
			t.Fatalf("run %d expected 25 OnProgress callbacks, got %d", run, progCount)
		}
		if first == nil {
			first = res
		} else if !reflect.DeepEqual(res.Matches, first.Matches) {
			t.Fatalf("run %d produced non-deterministic match results", run)
		}
	}
}

func makeSyntheticPadTorrent(t *testing.T, pieceLen int64, files []map[string]any) []byte {
	t.Helper()
	bfiles := make([]any, len(files))
	for i, f := range files {
		bfiles[i] = f
	}
	info := map[string]any{
		"name":         "pad-test",
		"piece length": pieceLen,
		"pieces":       bytes.Repeat([]byte{0x11}, 20),
		"files":        bfiles,
	}
	raw, err := bencode.Marshal(map[string]any{"info": info})
	if err != nil {
		t.Fatalf("bencode.Marshal synthetic torrent: %v", err)
	}
	return raw
}

func TestStagePadFilesSecurityCapsAndSymlinkGuards(t *testing.T) {
	// 1. StagePadFilesFromTorrent rejects oversized PieceLength (> 256 MiB) and undersized (< 16 KiB).
	for _, badPL := range []int64{0, 8192, (256 << 20) + 1, 512 << 20} {
		raw := makeSyntheticPadTorrent(t, badPL, []map[string]any{
			{"length": int64(100), "path": []any{".pad", "100"}},
		})
		dst := t.TempDir()
		if err := StagePadFilesFromTorrent(dst, raw); err == nil {
			t.Fatalf("expected StagePadFilesFromTorrent to reject piece length %d", badPL)
		}
		if _, err := os.Lstat(filepath.Join(dst, ".pad")); !os.IsNotExist(err) {
			t.Fatalf("StagePadFilesFromTorrent created .pad despite invalid piece length %d", badPL)
		}
	}

	// 2. StagePadFilesFromTorrent rejects mismatched padName vs f.Length, leading zeros, out-of-range index,
	//    and f.Length >= PieceLength.
	const pieceLen int64 = 256 << 10
	badPadCases := []struct {
		name   string
		path   []any
		length int64
	}{
		{"mismatched v1.0 length", []any{".pad", "100"}, 200},
		{"mismatched v1.1 length", []any{".pad", "1-100"}, 200},
		{"leading zero v1.0", []any{".pad", "0100"}, 100},
		{"leading zero index", []any{".pad", "01-100"}, 100},
		{"leading zero len", []any{".pad", "1-0100"}, 100},
		{"index zero", []any{".pad", "0-100"}, 100},
		{"index exceeds 1_000_000", []any{".pad", "1000001-100"}, 100},
		{"length equals piece length", []any{".pad", fmt.Sprintf("%d", pieceLen)}, pieceLen},
		{"length exceeds piece length", []any{".pad", fmt.Sprintf("%d", pieceLen+1)}, pieceLen + 1},
		{"zero length", []any{".pad", "0"}, 0},
		{"nested .pad path", []any{".pad", "sub", "100"}, 100},
		{"traversal pad name", []any{".pad", "../100"}, 100},
	}
	for _, tc := range badPadCases {
		raw := makeSyntheticPadTorrent(t, pieceLen, []map[string]any{
			{"length": tc.length, "path": tc.path},
		})
		dst := t.TempDir()
		if err := StagePadFilesFromTorrent(dst, raw); err == nil {
			t.Fatalf("case %q: expected StagePadFilesFromTorrent to reject invalid .pad entry", tc.name)
		}
		if _, err := os.Lstat(filepath.Join(dst, ".pad")); !os.IsNotExist(err) {
			t.Fatalf("case %q: .pad directory should not have been created", tc.name)
		}
	}

	// 3. StagePadFiles rejects oversized PieceLength (> 256 MiB), negative/undersized PieceLength,
	//    and invalid PackingVersion (previously silently discarded).
	validFiles := []manifest.FileEntry{
		{Path: "a.safetensors", SizeBytes: 100},
		{Path: "b.safetensors", SizeBytes: 200},
	}
	matched := []MatchedFile{
		{ManifestPath: "a.safetensors", SizeBytes: 100},
	}
	if err := StagePadFiles(t.TempDir(), manifest.Manifest{
		PieceLength: torrentpack.MaxPieceLength + 1,
		Files:       validFiles,
	}, matched); err == nil {
		t.Fatal("expected StagePadFiles to reject PieceLength > MaxPieceLength")
	}
	if err := StagePadFiles(t.TempDir(), manifest.Manifest{
		PieceLength: -1,
		Files:       validFiles,
	}, matched); err == nil {
		t.Fatal("expected StagePadFiles to reject negative PieceLength")
	}
	if err := StagePadFiles(t.TempDir(), manifest.Manifest{
		PieceLength:    pieceLen,
		PackingVersion: "2.0",
		Files:          validFiles,
	}, matched); err == nil {
		t.Fatal("expected StagePadFiles to return NormalizePackProfile error for PackingVersion=2.0")
	}

	// 4. Valid v1.1 torrent stages cleanly and is idempotent on repeat calls.
	validPadLen := pieceLen - 100
	validPadName := fmt.Sprintf("1-%d", validPadLen)
	validTorrent := makeSyntheticPadTorrent(t, pieceLen, []map[string]any{
		{"length": int64(100), "path": []any{"a.safetensors"}},
		{"length": validPadLen, "path": []any{".pad", validPadName}},
		{"length": int64(200), "path": []any{"b.safetensors"}},
	})
	okDir := t.TempDir()
	if err := StagePadFilesFromTorrent(okDir, validTorrent); err != nil {
		t.Fatalf("valid StagePadFilesFromTorrent failed: %v", err)
	}
	if err := StagePadFilesFromTorrent(okDir, validTorrent); err != nil {
		t.Fatalf("idempotent second StagePadFilesFromTorrent failed: %v", err)
	}
	st, err := os.Lstat(filepath.Join(okDir, ".pad", validPadName))
	if err != nil || !st.Mode().IsRegular() || st.Size() != validPadLen {
		t.Fatalf("expected regular pad file of size %d, got st=%v err=%v", validPadLen, st, err)
	}

	// 4b. Real hybrid BEP-52 v1+v2 torrent from torrentpack (v1.1) MUST also materialize .pad/<n>-<len> files!
	hybridPack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "a.safetensors", Size: 100, Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("a"), 100))), nil }},
		{RelPath: "b.safetensors", Size: 200, Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("b"), 200))), nil }},
	}, torrentpack.PackOptions{
		Name:        "org--hybrid-pad@rev1",
		Profile:     torrentpack.PackProfileV1_1,
		PieceLength: pieceLen,
	})
	if err != nil {
		t.Fatalf("PackStream hybrid v1.1: %v", err)
	}
	hybridDir := t.TempDir()
	if err := StagePadFilesFromTorrent(hybridDir, hybridPack.TorrentBytes); err != nil {
		t.Fatalf("StagePadFilesFromTorrent on hybrid v1+v2 torrent failed: %v", err)
	}
	for _, wantPad := range []struct {
		name string
		size int64
	}{
		{fmt.Sprintf("1-%d", pieceLen-100), pieceLen - 100},
		{fmt.Sprintf("2-%d", pieceLen-200), pieceLen - 200},
	} {
		hst, herr := os.Lstat(filepath.Join(hybridDir, ".pad", wantPad.name))
		if herr != nil || !hst.Mode().IsRegular() || hst.Size() != wantPad.size {
			t.Fatalf("expected hybrid v1+v2 pad file %s of size %d, got st=%v err=%v", wantPad.name, wantPad.size, hst, herr)
		}
	}

	// 5. Symlink guards for BOTH StagePadFilesFromTorrent and StagePadFiles:
	//    - symlinked .pad directory MUST fail with security error without creating files outside
	//    - symlinked .pad/<name> target file MUST fail with security error without truncating victim!
	if runtime.GOOS != "windows" {
		// 5a. Symlinked .pad directory
		outsideDir := t.TempDir()
		symDirRoot := t.TempDir()
		if err := os.Symlink(outsideDir, filepath.Join(symDirRoot, ".pad")); err != nil {
			t.Fatal(err)
		}
		if err := StagePadFilesFromTorrent(symDirRoot, validTorrent); err == nil || !strings.Contains(err.Error(), "SECURITY") {
			t.Fatalf("SECURITY: StagePadFilesFromTorrent must reject symlinked .pad dir, got %v", err)
		}
		if err := StagePadFiles(symDirRoot, manifest.Manifest{
			PieceLength:    pieceLen,
			PackingVersion: torrentpack.PackProfileV1_1,
			Files:          validFiles,
		}, matched); err == nil || !strings.Contains(err.Error(), "SECURITY") {
			t.Fatalf("SECURITY: StagePadFiles must reject symlinked .pad dir, got %v", err)
		}
		if entries, _ := os.ReadDir(outsideDir); len(entries) != 0 {
			t.Fatalf("SECURITY: pad file leaked into symlinked outsideDir: %+v", entries)
		}

		// 5b. Symlinked .pad/<name> target file (must NOT truncate or overwrite external victim!)
		victimContent := []byte("important-host-file-must-not-be-truncated")
		victimPath := filepath.Join(t.TempDir(), "victim.txt")
		if err := os.WriteFile(victimPath, victimContent, 0o600); err != nil {
			t.Fatal(err)
		}
		symFileRoot := t.TempDir()
		if err := os.MkdirAll(filepath.Join(symFileRoot, ".pad"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victimPath, filepath.Join(symFileRoot, ".pad", validPadName)); err != nil {
			t.Fatal(err)
		}
		if err := StagePadFilesFromTorrent(symFileRoot, validTorrent); err == nil || !strings.Contains(err.Error(), "SECURITY") {
			t.Fatalf("SECURITY: StagePadFilesFromTorrent must reject symlinked pad file, got %v", err)
		}
		if err := StagePadFiles(symFileRoot, manifest.Manifest{
			PieceLength:    pieceLen,
			PackingVersion: torrentpack.PackProfileV1_1,
			Files:          validFiles,
		}, matched); err == nil || !strings.Contains(err.Error(), "SECURITY") {
			t.Fatalf("SECURITY: StagePadFiles must reject symlinked pad file, got %v", err)
		}
		gotVictim, err := os.ReadFile(victimPath)
		if err != nil || !bytes.Equal(gotVictim, victimContent) {
			t.Fatalf("SECURITY: victim file was modified/truncated via symlink! got=%q err=%v", string(gotVictim), err)
		}
	}
}

func TestStagePadFilesNonSparseByteCapAndCopyIndependentOExcl(t *testing.T) {
	origSparseFn := markPadFileSparseFn
	t.Cleanup(func() { markPadFileSparseFn = origSparseFn })

	const bigPiece int64 = 256 << 20 // 256 MiB (MaxPieceLength)
	// Two 1-byte files under v1.1 -> two pad files of (256 MiB - 1) each (~512 MiB total).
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

	// 1. When filesystem lacks sparse support (markPadFileSparseFn returns false), cumulative > 256 MiB MUST fail closed!
	markPadFileSparseFn = func(_ *os.File) (bool, error) {
		return false, errors.New("FSCTL_SET_SPARSE unsupported on FAT32")
	}

	nonSparseDir1 := t.TempDir()
	err := StagePadFiles(nonSparseDir1, manifest.Manifest{
		PieceLength:    bigPiece,
		PackingVersion: torrentpack.PackProfileV1_1,
		Files:          files,
	}, matched)
	if err == nil || !strings.Contains(err.Error(), "256 MiB") {
		t.Fatalf("expected StagePadFiles to enforce 256 MiB non-sparse cap, got %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(nonSparseDir1, ".pad", fmt.Sprintf("2-%d", padLen))); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("exceeding pad file must not be left behind on disk, statErr=%v", statErr)
	}

	nonSparseDir2 := t.TempDir()
	err = StagePadFilesFromTorrent(nonSparseDir2, torBytes)
	if err == nil || !strings.Contains(err.Error(), "256 MiB") {
		t.Fatalf("expected StagePadFilesFromTorrent to enforce 256 MiB non-sparse cap, got %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(nonSparseDir2, ".pad", fmt.Sprintf("2-%d", padLen))); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("exceeding torrent pad file must not be left behind on disk, statErr=%v", statErr)
	}

	// Single pad file <= 256 MiB succeeds even on non-sparse FS.
	nonSparseOK := t.TempDir()
	if err := StagePadFiles(nonSparseOK, manifest.Manifest{
		PieceLength:    bigPiece,
		PackingVersion: torrentpack.PackProfileV1_1,
		Files:          files,
	}, matched[:1]); err != nil {
		t.Fatalf("expected single pad file <= 256 MiB to succeed on non-sparse FS, got %v", err)
	}

	// 2. When sparse IS supported (markPadFileSparseFn returns true), > 256 MiB cumulative sparse padding succeeds!
	markPadFileSparseFn = func(_ *os.File) (bool, error) {
		return true, nil
	}
	sparseOK := t.TempDir()
	if err := StagePadFiles(sparseOK, manifest.Manifest{
		PieceLength:    bigPiece,
		PackingVersion: torrentpack.PackProfileV1_1,
		Files:          files,
	}, matched); err != nil {
		t.Fatalf("expected > 256 MiB cumulative sparse padding to succeed when sparse is supported, got %v", err)
	}
	if err := StagePadFilesFromTorrent(t.TempDir(), torBytes); err != nil {
		t.Fatalf("expected > 256 MiB cumulative torrent sparse padding to succeed when sparse is supported, got %v", err)
	}

	// 3. copyIndependentFile MUST open with O_EXCL and never follow a pre-planted symlink!
	if runtime.GOOS != "windows" {
		src := filepath.Join(t.TempDir(), "src.bin")
		_ = os.WriteFile(src, []byte("overwrite-attempt"), 0o644)
		victim := filepath.Join(t.TempDir(), "victim.txt")
		_ = os.WriteFile(victim, []byte("precious-victim"), 0o600)
		dstSym := filepath.Join(t.TempDir(), "dst.bin")
		if err := os.Symlink(victim, dstSym); err != nil {
			t.Fatal(err)
		}
		if err := copyIndependentFile(src, dstSym); err == nil {
			t.Fatal("SECURITY: copyIndependentFile must fail with O_EXCL on pre-planted symlink")
		}
		got, err := os.ReadFile(victim)
		if err != nil || string(got) != "precious-victim" {
			t.Fatalf("SECURITY: copyIndependentFile modified symlink victim! got=%q err=%v", string(got), err)
		}
	}
}

func TestStagePadFilesRollbackRetryCapAndCorruptedReuseGuard(t *testing.T) {
	origSparseFn := markPadFileSparseFn
	t.Cleanup(func() { markPadFileSparseFn = origSparseFn })

	const bigPiece int64 = 256 << 20 // 256 MiB
	pad200 := int64(200 << 20)
	pad40 := int64(40 << 20)
	fileA := bigPiece - pad200 // needs 200 MiB pad
	fileB := bigPiece - pad40  // needs 40 MiB pad
	fileC := bigPiece - pad40  // needs 40 MiB pad (200 + 40 + 40 = 280 MiB > 256 MiB cap!)

	files := []manifest.FileEntry{
		{Path: "a.safetensors", SizeBytes: fileA},
		{Path: "b.safetensors", SizeBytes: fileB},
		{Path: "c.safetensors", SizeBytes: fileC},
	}
	m := manifest.Manifest{
		PieceLength:    bigPiece,
		PackingVersion: torrentpack.PackProfileV1_1,
		Files:          files,
	}

	// (a) Non-sparse mount: rollback newly created pad files on mid-way cap failure AND count
	//     existing .pad/* regular files across retries so retries can NEVER bypass 256 MiB!
	markPadFileSparseFn = func(_ *os.File) (bool, error) {
		return false, errors.New("simulated non-sparse FAT32 mount")
	}

	// a1. Mid-way failure on a fresh dir rolls back file #1 and file #2 cleanly.
	freshDir := t.TempDir()
	err := StagePadFiles(freshDir, m, []MatchedFile{
		{ManifestPath: "a.safetensors", SizeBytes: fileA},
		{ManifestPath: "b.safetensors", SizeBytes: fileB},
		{ManifestPath: "c.safetensors", SizeBytes: fileC},
	})
	if err == nil || !strings.Contains(err.Error(), "256 MiB") {
		t.Fatalf("expected 256 MiB cap error on fresh non-sparse dir, got %v", err)
	}
	for _, padName := range []string{
		fmt.Sprintf("1-%d", pad200),
		fmt.Sprintf("2-%d", pad40),
		fmt.Sprintf("3-%d", pad40),
	} {
		if _, statErr := os.Lstat(filepath.Join(freshDir, ".pad", padName)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected mid-way failure to roll back .pad/%s, statErr=%v", padName, statErr)
		}
	}

	// a2. Cross-run retry cap: Run 1 succeeds with 200 MiB (.pad/1-*); Run 2 tries to add 40 MiB + 40 MiB
	//     (200 existing + 80 new = 280 MiB > 256 MiB) -> MUST fail, roll back partial .pad/2-*, and keep .pad/1-*!
	retryDir := t.TempDir()
	if err := StagePadFiles(retryDir, m, []MatchedFile{
		{ManifestPath: "a.safetensors", SizeBytes: fileA},
	}); err != nil {
		t.Fatalf("initial 200 MiB non-sparse stage failed: %v", err)
	}
	err = StagePadFiles(retryDir, m, []MatchedFile{
		{ManifestPath: "a.safetensors", SizeBytes: fileA},
		{ManifestPath: "b.safetensors", SizeBytes: fileB},
		{ManifestPath: "c.safetensors", SizeBytes: fileC},
	})
	if err == nil || !strings.Contains(err.Error(), "256 MiB") {
		t.Fatalf("SECURITY: retry on non-sparse mount MUST count existing .pad/* files against 256 MiB cap, got %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(retryDir, ".pad", fmt.Sprintf("1-%d", pad200))); statErr != nil {
		t.Fatalf("pre-existing valid .pad/1-%d from earlier successful run must remain intact, statErr=%v", pad200, statErr)
	}
	if _, statErr := os.Lstat(filepath.Join(retryDir, ".pad", fmt.Sprintf("2-%d", pad40))); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("partial .pad/2-%d created by failed retry must be rolled back, statErr=%v", pad40, statErr)
	}
	if _, statErr := os.Lstat(filepath.Join(retryDir, ".pad", fmt.Sprintf("3-%d", pad40))); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("rejected .pad/3-%d must not exist, statErr=%v", pad40, statErr)
	}

	// Same retry-cap + rollback verification for StagePadFilesFromTorrent.
	torBytes := makeSyntheticPadTorrent(t, bigPiece, []map[string]any{
		{"length": fileA, "path": []any{"a.safetensors"}},
		{"length": pad200, "path": []any{".pad", fmt.Sprintf("1-%d", pad200)}},
		{"length": fileB, "path": []any{"b.safetensors"}},
		{"length": pad40, "path": []any{".pad", fmt.Sprintf("2-%d", pad40)}},
		{"length": fileC, "path": []any{"c.safetensors"}},
		{"length": pad40, "path": []any{".pad", fmt.Sprintf("3-%d", pad40)}},
	})
	if err := StagePadFilesFromTorrent(retryDir, torBytes); err == nil || !strings.Contains(err.Error(), "256 MiB") {
		t.Fatalf("SECURITY: StagePadFilesFromTorrent retry must enforce 256 MiB cumulative cap, got %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(retryDir, ".pad", fmt.Sprintf("2-%d", pad40))); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("StagePadFilesFromTorrent retry must roll back partial .pad/2-%d, statErr=%v", pad40, statErr)
	}

	// (b) Pre-existing corrupted (non-zero) .pad/* file of exact matching size MUST NOT be silently reused!
	markPadFileSparseFn = func(_ *os.File) (bool, error) { return true, nil }
	const smallPiece int64 = 512 << 10 // 512 KiB (> 256 KiB chunk boundary)
	padCorruptLen := smallPiece - 100
	corruptFiles := []manifest.FileEntry{
		{Path: "w1.safetensors", SizeBytes: 100},
		{Path: "w2.safetensors", SizeBytes: 100},
	}
	corruptManifest := manifest.Manifest{
		PieceLength:    smallPiece,
		PackingVersion: torrentpack.PackProfileV1_1,
		Files:          corruptFiles,
	}
	corruptDir := t.TempDir()
	padDir := filepath.Join(corruptDir, ".pad")
	if err := os.MkdirAll(padDir, 0o755); err != nil {
		t.Fatal(err)
	}
	corruptName := fmt.Sprintf("1-%d", padCorruptLen)
	corruptPath := filepath.Join(padDir, corruptName)
	dirtyPayload := make([]byte, padCorruptLen)
	dirtyPayload[len(dirtyPayload)-1] = 0xAB // 1 poisoned byte at final offset!
	if err := os.WriteFile(corruptPath, dirtyPayload, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := StagePadFiles(corruptDir, corruptManifest, []MatchedFile{
		{ManifestPath: "w1.safetensors", SizeBytes: 100},
	}); err != nil {
		t.Fatalf("StagePadFiles over corrupted pad file failed: %v", err)
	}
	gotBytes, err := os.ReadFile(corruptPath)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(gotBytes)) != padCorruptLen || !bytes.Equal(gotBytes, make([]byte, padCorruptLen)) {
		t.Fatalf("SECURITY: corrupted .pad/%s was silently reused instead of replaced with all-zero bytes!", corruptName)
	}

	// Verify StagePadFilesFromTorrent also replaces corrupted pre-existing .pad/* files.
	if err := os.WriteFile(corruptPath, dirtyPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	corruptTor := makeSyntheticPadTorrent(t, smallPiece, []map[string]any{
		{"length": int64(100), "path": []any{"w1.safetensors"}},
		{"length": padCorruptLen, "path": []any{".pad", corruptName}},
		{"length": int64(100), "path": []any{"w2.safetensors"}},
	})
	if err := StagePadFilesFromTorrent(corruptDir, corruptTor); err != nil {
		t.Fatalf("StagePadFilesFromTorrent over corrupted pad file failed: %v", err)
	}
	gotBytes, err = os.ReadFile(corruptPath)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(gotBytes)) != padCorruptLen || !bytes.Equal(gotBytes, make([]byte, padCorruptLen)) {
		t.Fatalf("SECURITY: StagePadFilesFromTorrent silently reused corrupted .pad/%s!", corruptName)
	}
}

func TestWriteSparsePadFileReplacesTwoCorrupted100MiBPadsWithoutFalseCapFailure(t *testing.T) {
	origSparseFn := markPadFileSparseFn
	t.Cleanup(func() { markPadFileSparseFn = origSparseFn })

	markPadFileSparseFn = func(_ *os.File) (bool, error) {
		return false, errors.New("simulated non-sparse mount")
	}

	const bigPiece int64 = 256 << 20 // 256 MiB
	const pad100 int64 = 100 << 20   // 100 MiB each (200 MiB total < 256 MiB safety cap)
	const fileSize int64 = bigPiece - pad100

	files := []manifest.FileEntry{
		{Path: "shard-1.safetensors", SizeBytes: fileSize},
		{Path: "shard-2.safetensors", SizeBytes: fileSize},
		{Path: "shard-3.safetensors", SizeBytes: fileSize},
	}
	m := manifest.Manifest{
		PieceLength:    bigPiece,
		PackingVersion: torrentpack.PackProfileV1_1,
		Files:          files,
	}

	writeCorrupt100MiB := func(t *testing.T, p string) {
		t.Helper()
		f, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(pad100); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if _, err := f.WriteAt([]byte{0xAB}, 0); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	pad1Name := fmt.Sprintf("1-%d", pad100)
	pad2Name := fmt.Sprintf("2-%d", pad100)

	// 1. StagePadFiles: two pre-existing corrupted 100 MiB pad files (200 MiB < 256 MiB cap)
	//    MUST both be replaced cleanly without double-counting replaced bytes against the 256 MiB cap.
	dir1 := t.TempDir()
	padDir1 := filepath.Join(dir1, ".pad")
	if err := os.MkdirAll(padDir1, 0o755); err != nil {
		t.Fatal(err)
	}
	pad1Path := filepath.Join(padDir1, pad1Name)
	pad2Path := filepath.Join(padDir1, pad2Name)
	writeCorrupt100MiB(t, pad1Path)
	writeCorrupt100MiB(t, pad2Path)

	if err := StagePadFiles(dir1, m, []MatchedFile{
		{ManifestPath: "shard-1.safetensors", SizeBytes: fileSize},
		{ManifestPath: "shard-2.safetensors", SizeBytes: fileSize},
	}); err != nil {
		t.Fatalf("StagePadFiles replacing two corrupted 100 MiB pads falsely failed: %v", err)
	}
	for _, p := range []string{pad1Path, pad2Path} {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatalf("expected replaced pad file %s to exist (not rolled back), err=%v", p, err)
		}
		if fi.Size() != pad100 {
			t.Fatalf("replaced pad file %s size=%d, want %d", p, fi.Size(), pad100)
		}
		if !isAllZeroPadFile(p, pad100) {
			t.Fatalf("replaced pad file %s is not all-zero!", p)
		}
	}

	// Adding a 3rd 100 MiB pad (300 MiB > 256 MiB cap) MUST still enforce the cap.
	if err := StagePadFiles(dir1, m, []MatchedFile{
		{ManifestPath: "shard-1.safetensors", SizeBytes: fileSize},
		{ManifestPath: "shard-2.safetensors", SizeBytes: fileSize},
		{ManifestPath: "shard-3.safetensors", SizeBytes: fileSize},
	}); err == nil || !strings.Contains(err.Error(), "256 MiB") {
		t.Fatalf("expected 300 MiB cumulative non-sparse padding to enforce 256 MiB cap, got %v", err)
	}

	// 2. StagePadFilesFromTorrent: same regression test replacing two corrupted 100 MiB pads.
	dir2 := t.TempDir()
	padDir2 := filepath.Join(dir2, ".pad")
	if err := os.MkdirAll(padDir2, 0o755); err != nil {
		t.Fatal(err)
	}
	tPad1Path := filepath.Join(padDir2, pad1Name)
	tPad2Path := filepath.Join(padDir2, pad2Name)
	writeCorrupt100MiB(t, tPad1Path)
	writeCorrupt100MiB(t, tPad2Path)

	torBytes := makeSyntheticPadTorrent(t, bigPiece, []map[string]any{
		{"length": fileSize, "path": []any{"shard-1.safetensors"}},
		{"length": pad100, "path": []any{".pad", pad1Name}},
		{"length": fileSize, "path": []any{"shard-2.safetensors"}},
		{"length": pad100, "path": []any{".pad", pad2Name}},
	})
	if err := StagePadFilesFromTorrent(dir2, torBytes); err != nil {
		t.Fatalf("StagePadFilesFromTorrent replacing two corrupted 100 MiB pads falsely failed: %v", err)
	}
	for _, p := range []string{tPad1Path, tPad2Path} {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatalf("expected replaced torrent pad file %s to exist, err=%v", p, err)
		}
		if fi.Size() != pad100 || !isAllZeroPadFile(p, pad100) {
			t.Fatalf("replaced torrent pad file %s invalid: size=%d", p, fi.Size())
		}
	}
}

func TestDiscoverDefaultModelDirsIncludesPirateFaceAndStrata(t *testing.T) {
	pfDir := filepath.Join(t.TempDir(), "pf-seeds")
	strataDir := filepath.Join(t.TempDir(), "strata-home")
	if err := os.MkdirAll(pfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(strataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIRATEFACE_SEEDS", pfDir)
	t.Setenv("STRATA_HOME", strataDir)

	found := DiscoverDefaultModelDirs()
	var sawPF, sawStrata bool
	for _, src := range found {
		if src.Label == "PirateFace Seeds" && src.Path == pfDir {
			sawPF = true
		}
		if src.Label == "Strata Models" && src.Path == strataDir {
			sawStrata = true
		}
	}
	if !sawPF {
		t.Fatalf("expected DiscoverDefaultModelDirs to include PirateFace Seeds (%s), got: %+v", pfDir, found)
	}
	if !sawStrata {
		t.Fatalf("expected DiscoverDefaultModelDirs to include Strata Models (%s), got: %+v", strataDir, found)
	}
}

func TestScanSkipsBEP47PadDirectory(t *testing.T) {
	root := t.TempDir()
	padDir := filepath.Join(root, "org--repo@1234567890ab", ".pad")
	if err := os.MkdirAll(padDir, 0o755); err != nil {
		t.Fatal(err)
	}
	weight := bytes.Repeat([]byte{0x42}, 128*1024)
	if err := os.WriteFile(filepath.Join(root, "org--repo@1234567890ab", "model.gguf"), weight, 0o644); err != nil {
		t.Fatal(err)
	}
	// Create a same-size BEP-47 .pad file that would otherwise match the size pre-filter and waste hash I/O.
	if err := os.WriteFile(filepath.Join(padDir, "1-131072"), make([]byte, len(weight)), 0o644); err != nil {
		t.Fatal(err)
	}

	idx := snapshotcache.BuildFileIndex([]catalog.Entry{{
		HasTorrentBlob: true,
		Manifest: manifest.Manifest{
			RepoID:         "org/repo",
			RepoType:       "model",
			Revision:       strings.Repeat("a", 40),
			InfoHashV2:     strings.Repeat("1", 64),
			TotalSizeBytes: int64(len(weight)),
			Files: []manifest.FileEntry{
				{Path: "model.gguf", SizeBytes: int64(len(weight)), SHA256: sha256Hex(weight)},
			},
		},
	}})

	res, err := ScanContext(context.Background(), idx, ScanOptions{
		Dirs:           []string{root},
		MinAnchorBytes: 64 * 1024,
	})
	if err != nil {
		t.Fatalf("ScanContext failed: %v", err)
	}
	if res.Stats.FilesVisited != 1 || res.Stats.FilesHashed != 1 || len(res.Matches) != 1 {
		t.Fatalf("expected .pad directory to be skipped completely (1 visited, 1 hashed, 1 match), got stats=%+v matches=%d", res.Stats, len(res.Matches))
	}
}
