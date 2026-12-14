package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/crossseed"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func TestPullFilesHTTPSharedClientConcurrentSmallFilesAndDeterministicOrder(t *testing.T) {
	payloads := make(map[string][]byte, 6)
	shas := make(map[string]string, 6)
	for i := 0; i < 6; i++ {
		name := fmt.Sprintf("shard-%02d.json", i)
		body := bytes.Repeat([]byte(fmt.Sprintf("payload-%02d-", i)), 1024)
		sum := sha256.Sum256(body)
		payloads[name] = body
		shas[name] = hex.EncodeToString(sum[:])
	}

	var inflight atomic.Int32
	var maxInflight atomic.Int32
	var hitCount atomic.Int32

	mockHTTP := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			name := strings.TrimPrefix(r.URL.Path, "/")
			body, ok := payloads[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			if r.Method == http.MethodGet {
				hitCount.Add(1)
				cur := inflight.Add(1)
				for {
					prev := maxInflight.Load()
					if cur <= prev || maxInflight.CompareAndSwap(prev, cur) {
						break
					}
				}
				// Delay shard-00 longer so later files finish first; verify cacheSpecs stays deterministically ordered!
				if name == "shard-00.json" {
					time.Sleep(120 * time.Millisecond)
				} else {
					time.Sleep(40 * time.Millisecond)
				}
				defer inflight.Add(-1)
			}
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			_, _ = w.Write(body)
		}),
	}

	files := make([]pullFile, 0, 6)
	for i := 0; i < 6; i++ {
		name := fmt.Sprintf("shard-%02d.json", i)
		files = append(files, pullFile{
			path:   name,
			size:   int64(len(payloads[name])),
			sha256: shas[name],
			urls:   []string{"https://webseed.test/" + name},
		})
	}

	outDir := t.TempDir()
	var stdoutBuf bytes.Buffer
	specs, totalBytes, err := pullFilesHTTP(context.Background(), files, pullFilesHTTPOptions{
		DownloadDir: outDir,
		Concurrency: 8,
		HTTPClient:  mockHTTP,
		Out:         &stdoutBuf,
	})
	if err != nil {
		t.Fatalf("pullFilesHTTP failed: %v", err)
	}
	if maxInflight.Load() < 2 {
		t.Fatalf("expected concurrent small-file downloads (maxInflight >= 2), got %d", maxInflight.Load())
	}
	if len(specs) != 6 {
		t.Fatalf("expected 6 cacheSpecs, got %d", len(specs))
	}
	var wantTotal int64
	for i, sp := range specs {
		wantName := fmt.Sprintf("shard-%02d.json", i)
		if sp.RelPath != wantName {
			t.Fatalf("cacheSpecs[%d].RelPath = %q, want %q (deterministic order broken)", i, sp.RelPath, wantName)
		}
		if !sp.TrustVerifiedSHA256 {
			t.Fatalf("expected TrustVerifiedSHA256=true for %s", sp.RelPath)
		}
		gotBytes, rerr := os.ReadFile(filepath.Join(outDir, wantName))
		if rerr != nil || !bytes.Equal(gotBytes, payloads[wantName]) {
			t.Fatalf("downloaded bytes mismatch for %s (err=%v)", wantName, rerr)
		}
		wantTotal += int64(len(payloads[wantName]))
	}
	if totalBytes != wantTotal {
		t.Fatalf("totalBytes=%d want %d", totalBytes, wantTotal)
	}

	// Second call on same directory hits local verified cache with ZERO HTTP GET requests!
	hitsBefore := hitCount.Load()
	specs2, total2, err := pullFilesHTTP(context.Background(), files, pullFilesHTTPOptions{
		DownloadDir: outDir,
		Concurrency: 8,
		HTTPClient:  mockHTTP,
		Out:         &stdoutBuf,
	})
	if err != nil {
		t.Fatalf("second pullFilesHTTP (resume cache hit) failed: %v", err)
	}
	if hitCount.Load() != hitsBefore || len(specs2) != 6 || total2 != wantTotal {
		t.Fatalf("expected zero HTTP GETs on cached re-pull: before=%d after=%d total=%d", hitsBefore, hitCount.Load(), total2)
	}

	// Verify local/private host helper used to configure fastfetch.NewSafeClient.
	for _, localHost := range []string{"127.0.0.1", "localhost", "10.0.0.5", "192.168.1.10", "100.64.0.1", "::1"} {
		if !isLocalOrPrivateURLHost(localHost) {
			t.Fatalf("expected %q to be recognized as local/private host", localHost)
		}
	}
	for _, pubHost := range []string{"openface.co", "huggingface.co", "1.1.1.1"} {
		if isLocalOrPrivateURLHost(pubHost) {
			t.Fatalf("expected %q to be recognized as public host", pubHost)
		}
	}
}

func TestPullFilesHTTPRootCauseErrorNotMaskedByConcurrentCancel(t *testing.T) {
	// File 0 ("00-slow.bin") hangs until poolCtx cancels (simulating a slower sibling file),
	// while File 1 ("01-corrupt.bin") fails immediately with a SHA-256 mismatch.
	// pullFilesHTTP MUST return the SHA-256 mismatch root cause and NEVER mask it with context.Canceled!
	mockHTTP := &http.Client{
		Transport: stubTransport(func(r *http.Request) (*http.Response, error) {
			switch strings.TrimPrefix(r.URL.Path, "/") {
			case "00-slow.bin", "02-slow.bin":
				<-r.Context().Done()
				return nil, r.Context().Err()
			case "01-corrupt.bin":
				body := []byte("corrupted-payload-bytes")
				return &http.Response{
					StatusCode:    http.StatusOK,
					ContentLength: int64(len(body)),
					Header:        http.Header{"Content-Length": []string{fmt.Sprintf("%d", len(body))}},
					Body:          io.NopCloser(bytes.NewReader(body)),
				}, nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("not found"))}, nil
			}
		}),
	}

	files := []pullFile{
		{path: "00-slow.bin", size: 64, sha256: strings.Repeat("a", 64), urls: []string{"https://webseed.test/00-slow.bin"}},
		{path: "01-corrupt.bin", size: 23, sha256: strings.Repeat("f", 64), urls: []string{"https://webseed.test/01-corrupt.bin"}},
		{path: "02-slow.bin", size: 64, sha256: strings.Repeat("b", 64), urls: []string{"https://webseed.test/02-slow.bin"}},
	}

	for run := 0; run < 5; run++ {
		var buf bytes.Buffer
		_, _, err := pullFilesHTTP(context.Background(), files, pullFilesHTTPOptions{
			DownloadDir: t.TempDir(),
			Concurrency: 4,
			HTTPClient:  mockHTTP,
			Out:         &buf,
		})
		if err == nil {
			t.Fatalf("run %d: expected SHA-256 mismatch error", run)
		}
		if errors.Is(err, context.Canceled) {
			t.Fatalf("run %d: root-cause SHA-256 error was masked by downstream context.Canceled: %v", run, err)
		}
		if !strings.Contains(err.Error(), "01-corrupt.bin") || !strings.Contains(strings.ToLower(err.Error()), "sha-256") {
			t.Fatalf("run %d: expected SHA-256 error on 01-corrupt.bin, got: %v", run, err)
		}
	}
}

func TestVerifyFilesSHA256ParallelDeterministicErrorOrderAndSymlinkReject(t *testing.T) {
	dir := t.TempDir()
	goodA := bytes.Repeat([]byte("A"), 200*1024)
	badB := bytes.Repeat([]byte("B"), 512*1024) // Larger file at index 1
	goodC := bytes.Repeat([]byte("C"), 64*1024)
	badD := []byte("D") // Tiny file at index 3 (finishes faster than index 1!)

	sumHex := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}

	_ = os.WriteFile(filepath.Join(dir, "0-good.bin"), goodA, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "1-corrupt-big.bin"), badB, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "2-good.bin"), goodC, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "3-corrupt-tiny.bin"), badD, 0o644)

	// 1. All valid files pass cleanly.
	allValid := []manifest.FileEntry{
		{Path: "0-good.bin", SizeBytes: int64(len(goodA)), SHA256: sumHex(goodA)},
		{Path: "2-good.bin", SizeBytes: int64(len(goodC)), SHA256: sumHex(goodC)},
	}
	if err := verifyFilesSHA256Parallel(context.Background(), dir, allValid, verifyFilesSHA256Options{RequireRegularLstat: true}); err != nil {
		t.Fatalf("expected valid files to pass parallel verify: %v", err)
	}

	// 2. Both index 1 (big) and index 3 (tiny) corrupt -> MUST deterministically report index 1!
	mixed := []manifest.FileEntry{
		{Path: "0-good.bin", SizeBytes: int64(len(goodA)), SHA256: sumHex(goodA)},
		{Path: "1-corrupt-big.bin", SizeBytes: int64(len(badB)), SHA256: strings.Repeat("0", 64)},
		{Path: "2-good.bin", SizeBytes: int64(len(goodC)), SHA256: sumHex(goodC)},
		{Path: "3-corrupt-tiny.bin", SizeBytes: int64(len(badD)), SHA256: strings.Repeat("f", 64)},
	}
	for run := 0; run < 5; run++ {
		err := verifyFilesSHA256Parallel(context.Background(), dir, mixed, verifyFilesSHA256Options{
			RequireRegularLstat: true,
			MismatchFmt:         "CORRUPT FILE %s: got=%s want=%s",
		})
		if err == nil || !strings.Contains(err.Error(), "1-corrupt-big.bin") {
			t.Fatalf("run %d: expected deterministic lowest-index error on 1-corrupt-big.bin, got %v", run, err)
		}
	}

	// 3. Symlink rejection preserved when RequireRegularLstat is true.
	symPath := filepath.Join(dir, "sym.bin")
	if err := os.Symlink(filepath.Join(dir, "0-good.bin"), symPath); err == nil {
		err := verifyFilesSHA256Parallel(context.Background(), dir, []manifest.FileEntry{
			{Path: "sym.bin", SizeBytes: int64(len(goodA)), SHA256: sumHex(goodA)},
		}, verifyFilesSHA256Options{RequireRegularLstat: true})
		if err == nil || !strings.Contains(err.Error(), "non-regular file/symlink") {
			t.Fatalf("expected symlink rejection in verifyFilesSHA256Parallel, got %v", err)
		}
	}
}

func TestDedupeQuickPreHashAndParallelFullVerifySafety(t *testing.T) {
	// 1. Same-size >= 64 KiB files differing in head or tail MUST be discarded by quick pre-hash
	//    with CandidatesHashed == 0 (zero full-file reads!).
	dirPre := t.TempDir()
	base := bytes.Repeat([]byte("A"), 128<<10) // 128 KiB
	diffHead := append([]byte(nil), base...)
	diffHead[12] = 'Z'
	diffTail := append([]byte(nil), base...)
	diffTail[len(diffTail)-12] = 'Y'

	_ = os.WriteFile(filepath.Join(dirPre, "a.bin"), base, 0o644)
	_ = os.WriteFile(filepath.Join(dirPre, "b-head.bin"), diffHead, 0o644)
	_ = os.WriteFile(filepath.Join(dirPre, "c-tail.bin"), diffTail, 0o644)

	repPre, err := runDedupe(dedupeOptions{Dirs: []string{dirPre}, MinSizeBytes: 1024, Apply: true})
	if err != nil {
		t.Fatalf("runDedupe pre-hash discard failed: %v", err)
	}
	if repPre.CandidatesHashed != 0 || repPre.DuplicatesFound != 0 {
		t.Fatalf("expected quick pre-hash to discard all 3 non-matching 128 KiB files before full hash, got %+v", repPre)
	}

	// 2. Same-size >= 64 KiB files with IDENTICAL 4 KiB head AND 4 KiB tail, but 1 flipped byte
	//    in the middle -> MUST proceed to full-file SHA-256 (CandidatesHashed == 2) and NEVER hardlink!
	dirMid := t.TempDir()
	diffMid := append([]byte(nil), base...)
	diffMid[64<<10] ^= 0xff
	pMidA := filepath.Join(dirMid, "mid-a.bin")
	pMidB := filepath.Join(dirMid, "mid-b.bin")
	_ = os.WriteFile(pMidA, base, 0o644)
	_ = os.WriteFile(pMidB, diffMid, 0o644)

	repMid, err := runDedupe(dedupeOptions{Dirs: []string{dirMid}, MinSizeBytes: 1024, Apply: true})
	if err != nil {
		t.Fatalf("runDedupe middle-byte diff failed: %v", err)
	}
	if repMid.CandidatesHashed != 2 || repMid.DuplicatesFound != 0 || repMid.DuplicatesLinked != 0 {
		t.Fatalf("expected full SHA-256 verification to reject middle-byte mismatch, got %+v", repMid)
	}
	fiA, _ := os.Stat(pMidA)
	fiB, _ := os.Stat(pMidB)
	if os.SameFile(fiA, fiB) {
		t.Fatal("CRITICAL: dedupe hardlinked files with different middle bytes!")
	}

	// 3. Multiple distinct size groups with true duplicates -> parallel full-file hashing links all cleanly!
	dirMulti := t.TempDir()
	for idx := 0; idx < 4; idx++ {
		sz := (96 + idx*16) << 10
		data := bytes.Repeat([]byte{byte('K' + idx)}, sz)
		_ = os.WriteFile(filepath.Join(dirMulti, fmt.Sprintf("pair-%d-a.bin", idx)), data, 0o644)
		_ = os.WriteFile(filepath.Join(dirMulti, fmt.Sprintf("pair-%d-b.bin", idx)), data, 0o644)
	}
	repMulti, err := runDedupe(dedupeOptions{Dirs: []string{dirMulti}, MinSizeBytes: 1024, Apply: true})
	if err != nil {
		t.Fatalf("runDedupe multi-pair failed: %v", err)
	}
	if repMulti.CandidatesHashed != 8 || repMulti.DuplicatesFound != 4 || repMulti.DuplicatesLinked != 4 {
		t.Fatalf("expected 8 hashed and 4 linked across 4 pairs, got %+v", repMulti)
	}
}

func TestCrossSeedStageModeAndRemoteSaveDirStaging(t *testing.T) {
	// 1. Flag matrix for resolveCrossSeedStageOptions.
	autoContainer, err := resolveCrossSeedStageOptions("auto", true)
	if err != nil || !autoContainer.PreferHardlinks || !autoContainer.PreferRelativeSymlinks {
		t.Fatalf("expected auto+container to prefer hardlinks+relative symlinks, got %+v err=%v", autoContainer, err)
	}
	autoHost, err := resolveCrossSeedStageOptions("auto", false)
	if err != nil || autoHost.PreferHardlinks || autoHost.PreferRelativeSymlinks {
		t.Fatalf("expected auto+host to use standard symlinks, got %+v err=%v", autoHost, err)
	}
	hardOnly, err := resolveCrossSeedStageOptions("hardlink", false)
	if err != nil || !hardOnly.PreferHardlinks {
		t.Fatalf("expected hardlink mode to set PreferHardlinks=true, got %+v err=%v", hardOnly, err)
	}
	relOnly, err := resolveCrossSeedStageOptions("relative", false)
	if err != nil || relOnly.PreferHardlinks || !relOnly.PreferRelativeSymlinks {
		t.Fatalf("expected relative mode to set PreferRelativeSymlinks=true, got %+v err=%v", relOnly, err)
	}
	symOnly, err := resolveCrossSeedStageOptions("symlink", true)
	if err != nil || symOnly.PreferHardlinks || symOnly.PreferRelativeSymlinks {
		t.Fatalf("expected explicit symlink mode to disable hardlink/relative, got %+v err=%v", symOnly, err)
	}
	if _, err := resolveCrossSeedStageOptions("invalid-mode", false); err == nil {
		t.Fatal("expected error for invalid --stage-mode")
	}

	// 2. End-to-end staging check: same-filesystem hardlink mode (Docker --remote-save-dir) and relative symlink mode.
	root := t.TempDir()
	if resolvedRoot, rerr := filepath.EvalSymlinks(root); rerr == nil && resolvedRoot != "" {
		root = resolvedRoot
	}
	srcFile := filepath.Join(root, "weights", "model.safetensors")
	if err := os.MkdirAll(filepath.Dir(srcFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcFile, []byte("docker-cross-seed-weights"), 0o644); err != nil {
		t.Fatal(err)
	}
	matched := []crossseed.MatchedFile{{ManifestPath: "model.safetensors", LocalPath: srcFile, SizeBytes: 25}}

	hardStage := filepath.Join(root, "stage-hard")
	linkRootH, statsH, err := crossseed.StageMatchWithOptions(hardStage, "org--m@rev1", matched, autoContainer)
	if err != nil {
		t.Fatalf("hardlink stage failed: %v", err)
	}
	if statsH.Hardlinked != 1 || statsH.AbsoluteSymlinks != 0 {
		t.Fatalf("expected same-fs container auto mode to hardlink, got stats=%+v", statsH)
	}
	fiSrc, _ := os.Stat(srcFile)
	fiDst, _ := os.Stat(filepath.Join(linkRootH, "model.safetensors"))
	if !os.SameFile(fiSrc, fiDst) {
		t.Fatal("expected hardlink-staged file to share inode with source")
	}

	relStage := filepath.Join(root, "stage-rel")
	linkRootR, statsR, err := crossseed.StageMatchWithOptions(relStage, "org--m@rev1", matched, relOnly)
	if err != nil {
		t.Fatalf("relative symlink stage failed: %v", err)
	}
	if statsR.RelativeSymlinks != 1 {
		t.Fatalf("expected relative symlink mode to create 1 relative symlink, got stats=%+v", statsR)
	}
	target, err := os.Readlink(filepath.Join(linkRootR, "model.safetensors"))
	if err != nil {
		t.Fatalf("Readlink failed: %v", err)
	}
	if filepath.IsAbs(target) {
		t.Fatalf("expected relative symlink target for container portability, got absolute %q", target)
	}
	if got, err := os.ReadFile(filepath.Join(linkRootR, "model.safetensors")); err != nil || string(got) != "docker-cross-seed-weights" {
		t.Fatalf("relative symlink did not resolve cleanly: err=%v got=%q", err, string(got))
	}
}

func TestFilteredPullSliceCoverageAndMagnetOllamaNameFastFail(t *testing.T) {
	// 1. Multi-slice manifest (12.5 GB total -> target 8 GB -> s00={shard-1, shard-2}, s01={shard-3}).
	files := []manifest.FileEntry{
		{Path: "shard-001.safetensors", SizeBytes: 5_000_000_000},
		{Path: "shard-002.safetensors", SizeBytes: 2_500_000_000},
		{Path: "shard-003.safetensors", SizeBytes: 5_000_000_000},
	}
	matched, total, cov := computeCoveredSlicesForPull(files, []string{"shard-003.safetensors"})
	if matched != 1 || total != 3 || len(cov) != 1 || cov[0] != "s01" {
		t.Fatalf("expected s01 covered when pulling shard-003, got matched=%d total=%d cov=%v", matched, total, cov)
	}
	// Partial subset inside s00 covers 0 complete slices.
	matched2, _, cov2 := computeCoveredSlicesForPull(files, []string{"shard-001.safetensors"})
	if matched2 != 1 || len(cov2) != 0 {
		t.Fatalf("expected 0 covered slices for partial subset of s00, got matched=%d cov=%v", matched2, cov2)
	}

	// 2. Magnet pull fails fast on invalid --ollama-name before joining swarm.
	tgt, isRaw, err := parseRawPullTarget(strings.Repeat("a", 64))
	if !isRaw || err != nil {
		t.Fatalf("parseRawPullTarget failed: isRaw=%v err=%v", isRaw, err)
	}
	if err := pullRawMagnetTarget(context.Background(), tgt, rawPullOptions{
		OllamaImport: true,
		OllamaName:   "--bad-name;rm",
	}); err == nil || !strings.Contains(err.Error(), "invalid --ollama-name") {
		t.Fatalf("expected raw magnet pull to reject invalid --ollama-name upfront, got %v", err)
	}
}

func TestHandleFilteredPullSeedUnsortedManifestCustomHomeAndMissingZeroByteFile(t *testing.T) {
	// 1. computeCoveredSlicesForPull MUST canonically sort a copy of manifestFiles before ComputeSlices
	//    (matching seed_daemon.go:filterVerifiedSlicesFromFiles) without mutating the caller's slice.
	unsortedFiles := []manifest.FileEntry{
		{Path: "shard-003.safetensors", SizeBytes: 5_000_000_000},
		{Path: "shard-001.safetensors", SizeBytes: 5_000_000_000},
		{Path: "shard-002.safetensors", SizeBytes: 2_500_000_000},
	}
	matched, total, cov := computeCoveredSlicesForPull(unsortedFiles, []string{"shard-003.safetensors"})
	if matched != 1 || total != 3 || len(cov) != 1 || cov[0] != "s01" {
		t.Fatalf("expected canonical sort to place shard-003 in s01, got matched=%d total=%d cov=%v", matched, total, cov)
	}
	if unsortedFiles[0].Path != "shard-003.safetensors" {
		t.Fatalf("computeCoveredSlicesForPull mutated caller slice order: %+v", unsortedFiles)
	}

	// Verify path-segment canonical comparison ("a/z.bin" sorts before "a-b.bin" because "/" is segment boundary,
	// whereas lexicographic string compare puts '-' (45) before '/' (47)!).
	segUnsorted := []manifest.FileEntry{
		{Path: "a-b.bin", SizeBytes: 5_000_000_000},
		{Path: "a/z.bin", SizeBytes: 5_000_000_000},
		{Path: "a/y.bin", SizeBytes: 2_500_000_000},
	}
	// Canonical order: a-b.bin? CompareCanonicalPaths("a/y.bin", "a-b.bin"): segA="a", segB="a-b.bin" -> "a" < "a-b.bin"!
	// So canonical order is: a/y.bin (2.5G), a/z.bin (5G) -> s00 (7.5G); a-b.bin (5G) -> s01!
	_, _, segCov := computeCoveredSlicesForPull(segUnsorted, []string{"a-b.bin"})
	if len(segCov) != 1 || segCov[0] != "s01" {
		t.Fatalf("expected CompareCanonicalPaths order to place a-b.bin in s01, got cov=%v", segCov)
	}

	// 2. Full-match filtered pull with custom `home` AND missing 0-byte manifest files (__init__.py, sub/.gitkeep):
	//    - Must register strictly into customHome (NOT defaultSeedHome / OPENFACE_HOME!)
	//    - Must materialize missing 0-byte files cleanly at dst instead of failing with ENOENT!
	decoyOpenFaceHome := filepath.Join(t.TempDir(), "decoy-openface-home")
	t.Setenv("OPENFACE_HOME", decoyOpenFaceHome)

	// Build a real canonical torrent containing both non-empty and 0-byte files.
	packSrc := filepath.Join(t.TempDir(), "pack-src")
	if err := os.MkdirAll(filepath.Join(packSrc, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packSrc, "weights.safetensors"), []byte("verified-weights-payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packSrc, "__init__.py"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packSrc, "sub", ".gitkeep"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	packed, err := torrentpack.PackDirectory(packSrc, torrentpack.PackOptions{Name: "org--zero-byte-model@rev1"})
	if err != nil {
		t.Fatalf("PackDirectory: %v", err)
	}

	// Simulate a filtered pull (--include "*.safetensors") that downloaded ONLY the non-empty file;
	// __init__.py and sub/.gitkeep are intentionally absent from finalDir!
	finalDir := filepath.Join(t.TempDir(), "pulled")
	if err := os.MkdirAll(finalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(finalDir, "weights.safetensors"), []byte("verified-weights-payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	customHome := filepath.Join(t.TempDir(), "custom-seed-home")
	if err := os.MkdirAll(seedTorrentsDir(customHome), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seedTorrentsDir(customHome), packed.InfoHashV2+".torrent"), packed.TorrentBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	// Mark daemon PID as current test process so ensureSeedDaemonRunning does not spawn an external process.
	if err := os.WriteFile(seedPIDPath(customHome), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Provide Manifest.Files in deliberately unsorted order.
	mFiles := make([]manifest.FileEntry, 0, len(packed.Files))
	for i := len(packed.Files) - 1; i >= 0; i-- {
		pf := packed.Files[i]
		mFiles = append(mFiles, manifest.FileEntry{Path: pf.Path, SizeBytes: pf.SizeBytes, SHA256: pf.SHA256Hex})
	}
	entry := &catalog.Entry{
		HasTorrentBlob: true,
		Manifest: manifest.Manifest{
			RepoID:         "org/zero-byte-model",
			RepoType:       "model",
			Revision:       "rev1",
			InfoHashV1:     packed.InfoHashV1,
			InfoHashV2:     packed.InfoHashV2,
			TotalSizeBytes: packed.TotalBytes,
			PieceLength:    packed.PieceLength,
			Files:          mFiles,
		},
	}

	var warnBuf bytes.Buffer
	handleFilteredPullSeed(context.Background(), customHome, "https://openface.co", entry, finalDir, []string{"weights.safetensors"}, true, false, &warnBuf)
	if warnBuf.Len() != 0 {
		t.Fatalf("expected full-match filtered seed with missing 0-byte files to succeed cleanly, got warning: %q", warnBuf.String())
	}

	// Verify registration landed strictly in customHome and decoy OPENFACE_HOME was NOT created!
	if _, err := os.Stat(decoyOpenFaceHome); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("handleFilteredPullSeed wrote to defaultSeedHome/OPENFACE_HOME instead of custom home!")
	}
	reg := loadSeedRegistry(customHome)
	if len(reg) != 1 || reg[0].InfoHashV2 != packed.InfoHashV2 {
		t.Fatalf("expected 1 registered entry in customHome, got %+v", reg)
	}

	// Verify both missing 0-byte files were materialized cleanly as 0-byte regular files in seedDataDir.
	for _, rel := range []string{"__init__.py", "sub/.gitkeep"} {
		dst := filepath.Join(seedDataDir(customHome), packed.Name, filepath.FromSlash(rel))
		fi, err := os.Lstat(dst)
		if err != nil {
			t.Fatalf("expected materialized 0-byte file at %s: %v", dst, err)
		}
		if !fi.Mode().IsRegular() || fi.Size() != 0 {
			t.Fatalf("expected 0-byte regular file at %s, got mode=%v size=%d", dst, fi.Mode(), fi.Size())
		}
	}

	// Verify daemon reload path via torrentZeroByteFiles(tBytes) also materializes missing 0-byte files cleanly,
	// while still failing closed when a non-empty file is missing.
	reloadDataDir := filepath.Join(t.TempDir(), "reload-data")
	zerosFromTorrent := torrentZeroByteFiles(packed.TorrentBytes)
	if !zerosFromTorrent["__init__.py"] || !zerosFromTorrent["sub/.gitkeep"] || zerosFromTorrent["weights.safetensors"] {
		t.Fatalf("unexpected torrentZeroByteFiles: %+v", zerosFromTorrent)
	}
	if err := prepareSeedLinkTree(reloadDataDir, packed.Name, finalDir, reg[0].Files, zerosFromTorrent); err != nil {
		t.Fatalf("prepareSeedLinkTree with torrentZeroByteFiles failed: %v", err)
	}
	if err := prepareSeedLinkTree(reloadDataDir, packed.Name, t.TempDir(), reg[0].Files, zerosFromTorrent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected prepareSeedLinkTree to fail with ENOENT when non-empty file is missing, got %v", err)
	}
}

func TestPullFilesHTTPRejectsInvalidSHA256InExistingBlobsDirLookup(t *testing.T) {
	// P2: Non-64-hex pf.sha256 (e.g. path traversal) must never be joined against ExistingBlobsDir.
	root := t.TempDir()
	blobsDir := filepath.Join(root, "blobs")
	if err := os.MkdirAll(blobsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("secret-outside-blob"), 0o644); err != nil {
		t.Fatal(err)
	}

	var fetched atomic.Int32
	mockHTTP := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			fetched.Add(1)
			http.NotFound(w, r)
		}),
	}
	var outBuf bytes.Buffer
	_, _, err := pullFilesHTTP(context.Background(), []pullFile{
		{
			path:   "config.json",
			size:   int64(len("secret-outside-blob")),
			sha256: "../outside.txt",
			urls:   []string{"https://webseed.test/config.json"},
		},
	}, pullFilesHTTPOptions{
		DownloadDir:      filepath.Join(root, "dl"),
		HFCache:          true,
		ExistingBlobsDir: blobsDir,
		HTTPClient:       mockHTTP,
		Out:              &outBuf,
	})
	if err == nil {
		t.Fatal("expected pullFilesHTTP to fail instead of reusing traversal path outside ExistingBlobsDir")
	}
	if fetched.Load() == 0 {
		t.Fatal("expected traversal sha256 to skip ExistingBlobsDir lookup and fall through to HTTP")
	}
}

func TestPullIncludeCaseSensitive(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	rev := strings.Repeat("c", 40)

	lowerBody := []byte("lowercase-q4-gguf-payload")
	upperBody := []byte("UPPERCASE-Q4-GGUF-PAYLOAD")
	lowerSum := sha256.Sum256(lowerBody)
	upperSum := sha256.Sum256(upperBody)

	var (
		entryJSON       []byte
		entryNestedJSON []byte
		upperHits       atomic.Int32
		lowerHits       atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/repos/model/org/gguf-case-demo":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(entryJSON)
		case "/api/v1/repos/model/org/gguf-case-default":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(entryNestedJSON)
		case "/files/model-q4_k_m.gguf", "/files/lower/model-q4_k_m.gguf":
			if r.Method == http.MethodGet {
				lowerHits.Add(1)
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(lowerBody)))
			w.Header().Set("Accept-Ranges", "bytes")
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			_, _ = w.Write(lowerBody)
		case "/files/Model-Q4_K_M.gguf", "/files/upper/Model-Q4_K_M.gguf":
			if r.Method == http.MethodGet {
				upperHits.Add(1)
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(upperBody)))
			w.Header().Set("Accept-Ranges", "bytes")
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			_, _ = w.Write(upperBody)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	makeEntry := func(repoID string, files []manifest.FileEntry) []byte {
		m := manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         repoID,
			RepoType:       "model",
			Revision:       rev,
			TotalSizeBytes: int64(len(lowerBody) + len(upperBody)),
			InfoHashV2:     strings.Repeat("7", 64),
			WebSeeds:       []string{srv.URL + "/files"},
			Files:          files,
			CreatedAt:      time.Now().UTC().Truncate(time.Second),
		}
		if err := m.Sign("test-witness", priv); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(catalog.Entry{HasTorrentBlob: true, Manifest: m})
		return raw
	}
	entryJSON = makeEntry("org/gguf-case-demo", []manifest.FileEntry{
		{Path: "model-q4_k_m.gguf", SizeBytes: int64(len(lowerBody)), SHA256: hex.EncodeToString(lowerSum[:])},
		{Path: "Model-Q4_K_M.gguf", SizeBytes: int64(len(upperBody)), SHA256: hex.EncodeToString(upperSum[:])},
	})
	entryNestedJSON = makeEntry("org/gguf-case-default", []manifest.FileEntry{
		{Path: "lower/model-q4_k_m.gguf", SizeBytes: int64(len(lowerBody)), SHA256: hex.EncodeToString(lowerSum[:])},
		{Path: "upper/Model-Q4_K_M.gguf", SizeBytes: int64(len(upperBody)), SHA256: hex.EncodeToString(upperSum[:])},
	})

	dirNames := func(dir string) []string {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir(%s): %v", dir, err)
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}

	// 1. --include=*q4_k_m.gguf --include-case-sensitive pulls ONLY lowercase model-q4_k_m.gguf
	//    and never requests or writes uppercase Model-Q4_K_M.gguf (verified via exact ReadDir names
	//    and HTTP hit counters so assertions work identically on case-insensitive APFS/NTFS).
	outLower := t.TempDir()
	if err := cmdPull([]string{
		"--catalog-only", "--no-dht", "--http", "--no-seed",
		"--api=" + srv.URL,
		"--out=" + outLower,
		"--trusted-witnesses=" + pubHex,
		"--include=*q4_k_m.gguf",
		"--include-case-sensitive",
		"--repo=org/gguf-case-demo",
	}); err != nil {
		t.Fatalf("case-sensitive lowercase pull failed: %v", err)
	}
	if got := dirNames(outLower); len(got) != 1 || got[0] != "model-q4_k_m.gguf" {
		t.Fatalf("expected ONLY [model-q4_k_m.gguf] in %s, got %v", outLower, got)
	}
	if upperHits.Load() != 0 {
		t.Fatalf("expected 0 HTTP GETs for uppercase Model-Q4_K_M.gguf, got %d", upperHits.Load())
	}
	if lowerHits.Load() != 1 {
		t.Fatalf("expected 1 HTTP GET for lowercase model-q4_k_m.gguf, got %d", lowerHits.Load())
	}

	// 2. --include=*Q4_K_M.gguf --include-case-sensitive pulls ONLY uppercase Model-Q4_K_M.gguf.
	outUpper := t.TempDir()
	lowerBefore := lowerHits.Load()
	if err := cmdPull([]string{
		"--catalog-only", "--no-dht", "--http", "--no-seed",
		"--api=" + srv.URL,
		"--out=" + outUpper,
		"--trusted-witnesses=" + pubHex,
		"--include=*Q4_K_M.gguf",
		"--include-case-sensitive",
		"--repo=org/gguf-case-demo",
	}); err != nil {
		t.Fatalf("case-sensitive uppercase pull failed: %v", err)
	}
	if got := dirNames(outUpper); len(got) != 1 || got[0] != "Model-Q4_K_M.gguf" {
		t.Fatalf("expected ONLY [Model-Q4_K_M.gguf] in %s, got %v", outUpper, got)
	}
	if lowerHits.Load() != lowerBefore {
		t.Fatalf("expected 0 new HTTP GETs for lowercase model-q4_k_m.gguf")
	}
	if upperHits.Load() != 1 {
		t.Fatalf("expected 1 HTTP GET for uppercase Model-Q4_K_M.gguf, got %d", upperHits.Load())
	}

	// 3. Default (without --include-case-sensitive) remains case-insensitive and pulls BOTH files.
	outBoth := t.TempDir()
	if err := cmdPull([]string{
		"--catalog-only", "--no-dht", "--http", "--no-seed",
		"--api=" + srv.URL,
		"--out=" + outBoth,
		"--trusted-witnesses=" + pubHex,
		"--include=*q4_k_m.gguf",
		"--repo=org/gguf-case-default",
	}); err != nil {
		t.Fatalf("default case-insensitive pull failed: %v", err)
	}
	for _, rel := range []string{"lower/model-q4_k_m.gguf", "upper/Model-Q4_K_M.gguf"} {
		if _, err := os.Stat(filepath.Join(outBoth, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("expected default case-insensitive pull to download %s: %v", rel, err)
		}
	}
}
