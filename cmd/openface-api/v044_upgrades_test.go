package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func addVerifiedRepoAtRev(t *testing.T, store *catalog.Store, repoType, repoID, rev string, tier int, tags []string, files []manifest.FileEntry) *catalog.Entry {
	t.Helper()
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "payload.safetensors",
			Size:    32,
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("v"), 32))), nil
			},
		},
	}, torrentpack.PackOptions{Name: torrentpack.CanonicalRepoName(repoID, rev)})
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, f := range files {
		total += f.SizeBytes
	}
	if total == 0 {
		total = pack.TotalBytes
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       repoType,
		Revision:       rev,
		License:        "Apache-2.0",
		Tier:           tier,
		Tags:           tags,
		TotalSizeBytes: total,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
		Files:          files,
		Security:       manifest.AuditSecurity(files),
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	e, err := store.UpsertManifest(m, pack.TorrentBytes)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestVariantsHTTPDetailAndEndpointRanking(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	rev := strings.Repeat("a", 40)
	stFiles := []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 16_000_000_000}}
	ggufFiles := []manifest.FileEntry{{Path: "Qwen3-32B-Q4_K_M.gguf", SizeBytes: 18_000_000_000}}
	pickleFiles := []manifest.FileEntry{{Path: "pytorch_model.bin", SizeBytes: 16_000_000_000}}

	eBase := addVerifiedRepoAtRev(t, store, "model", "Qwen/Qwen3-32B", rev, 0, []string{"bf16"}, stFiles)
	eFP8 := addVerifiedRepoAtRev(t, store, "model", "Qwen/Qwen3-32B-FP8", rev, 0, []string{"fp8"}, stFiles)
	eGGUF := addVerifiedRepoAtRev(t, store, "model", "bartowski/Qwen_Qwen3-32B-GGUF", rev, 1, []string{"gguf"}, ggufFiles)
	eMLX := addVerifiedRepoAtRev(t, store, "model", "mlx-community/Qwen3-32B-MLX-4bit", rev, 1, []string{"mlx"}, stFiles)
	eSketchy := addVerifiedRepoAtRev(t, store, "model", "sketchy-user/Qwen3-32B-BF16", rev, 2, []string{"bf16"}, pickleFiles)

	store.UpdateTrackerScrape(eBase.Manifest.InfoHashV1, 5)
	store.UpdateTrackerScrape(eFP8.Manifest.InfoHashV1, 30)
	store.UpdateTrackerScrape(eGGUF.Manifest.InfoHashV1, 50)
	store.UpdateTrackerScrape(eMLX.Manifest.InfoHashV1, 15)
	store.UpdateTrackerScrape(eSketchy.Manifest.InfoHashV1, 500)

	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})

	// 1. GET /api/v1/repos/model/Qwen/Qwen3-32B includes additive "variants" field ranked cleanly!
	recDetail := httptest.NewRecorder()
	h.ServeHTTP(recDetail, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/Qwen/Qwen3-32B", nil))
	if recDetail.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", recDetail.Code, recDetail.Body.String())
	}
	var detail catalog.Entry
	if err := json.Unmarshal(recDetail.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{
		"Qwen/Qwen3-32B-FP8",
		"bartowski/Qwen_Qwen3-32B-GGUF",
		"mlx-community/Qwen3-32B-MLX-4bit",
		"sketchy-user/Qwen3-32B-BF16",
	}
	if len(detail.Variants) != len(wantOrder) {
		t.Fatalf("expected %d variants on detail response, got %d: %+v", len(wantOrder), len(detail.Variants), detail.Variants)
	}
	for i, want := range wantOrder {
		if detail.Variants[i].RepoID != want {
			t.Errorf("detail.Variants[%d] = %q, want %q", i, detail.Variants[i].RepoID, want)
		}
	}

	// 2. GET /api/v1/repos/model/bartowski/Qwen_Qwen3-32B-GGUF/variants returns BF16 #1!
	recVar := httptest.NewRecorder()
	h.ServeHTTP(recVar, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/bartowski/Qwen_Qwen3-32B-GGUF/variants", nil))
	if recVar.Code != http.StatusOK {
		t.Fatalf("variants endpoint status=%d body=%s", recVar.Code, recVar.Body.String())
	}
	var varResp struct {
		RepoID   string                   `json:"repo_id"`
		Format   string                   `json:"format"`
		Family   string                   `json:"family"`
		Count    int                      `json:"count"`
		Variants []catalog.VariantSummary `json:"variants"`
	}
	if err := json.Unmarshal(recVar.Body.Bytes(), &varResp); err != nil {
		t.Fatal(err)
	}
	if varResp.Format != catalog.FormatGGUF || varResp.Family != "qwen3-32b" || varResp.Count != 4 {
		t.Fatalf("unexpected variants metadata: %+v", varResp)
	}
	if varResp.Variants[0].RepoID != "Qwen/Qwen3-32B" || varResp.Variants[1].RepoID != "Qwen/Qwen3-32B-FP8" {
		t.Fatalf("expected Official BF16 then FP8 first, got %+v", varResp.Variants)
	}

	// 3. Unknown repo returns 404 on /variants.
	rec404 := httptest.NewRecorder()
	h.ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/unknown/nope/variants", nil))
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on unknown /variants, got %d", rec404.Code)
	}
}

func TestDriftCanaryProbeAutoRefreshAndRateLimit(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	revOld := strings.Repeat("1", 40)
	revNew := strings.Repeat("2", 40)
	revNew2 := strings.Repeat("3", 40)
	weightSHA := strings.Repeat("a", 64)
	files := []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 1024, SHA256: weightSHA}}

	// Tier-0 Official Org model (eligible for auto-refresh)
	addVerifiedRepoAtRev(t, store, "model", "Qwen/AutoDrift-T0", revOld, 0, []string{"fp8"}, files)
	// Tier-2 Community non-official model (NOT eligible for auto-refresh, still flagged UpstreamAhead)
	addVerifiedRepoAtRev(t, store, "model", "indie-lab/CommunityDrift-T2", revOld, 2, []string{"fp8"}, files)
	// Deleted upstream model (404 -> RESCUED after hysteresis)
	addVerifiedRepoAtRev(t, store, "model", "Qwen/DeletedModel", revOld, 0, []string{"fp8"}, files)
	// Oversized JSON response (>512 KiB) -> safely bounded by 512 KiB LimitReader!
	addVerifiedRepoAtRev(t, store, "model", "Qwen/HugeResp", revOld, 0, []string{"fp8"}, files)

	currentSHAByPath := map[string]string{
		"/api/models/Qwen/AutoDrift-T0":             revNew,
		"/api/models/indie-lab/CommunityDrift-T2":   revNew,
	}
	var mu sync.Mutex

	mockUpstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sha, ok := currentSHAByPath[r.URL.Path]
		mu.Unlock()
		switch {
		case ok:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sha":"` + sha + `","gated":false}`))
		case strings.Contains(r.URL.Path, "/tree/"):
			// Return a safe config_fix tree (original weight unchanged + config.json added)
			// so drift-aware auto-refresh passes semantic classification cleanly.
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"type":"file","path":"model.safetensors","size":1024,"lfs":{"oid":"` + weightSHA + `","size":1024}},{"type":"file","path":"config.json","size":256}]`))
		case strings.Contains(r.URL.Path, "/commits/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"title":"Fix tokenizer config.json","date":"2026-12-17T10:00:00Z"}]`))
		case r.URL.Path == "/api/models/Qwen/DeletedModel":
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/api/models/Qwen/HugeResp":
			// > 600 KiB JSON payload -> must fail decoding safely due to 512 KiB LimitReader!
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"pad":"` + strings.Repeat("x", 600<<10) + `","sha":"` + revNew + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	client := &http.Client{Transport: roundTripHandler{h: mockUpstream}}

	t0 := time.Now().UTC().Truncate(time.Second)
	autoLast := make(map[string]time.Time)

	// 1. Default autoRefreshDrift=false detects drift but does NOT enqueue archive job!
	_, drifted, enqueued, err := processCanaryCheck(
		context.Background(), client, store, "https://hf.test",
		"model", "Qwen/AutoDrift-T0",
		canaryOptions{autoRefreshDrift: false, readOnly: false},
		autoLast, t0,
	)
	if err != nil || !drifted || enqueued {
		t.Fatalf("expected drifted=true enqueued=false when autoRefreshDrift=false, got drifted=%v enqueued=%v err=%v", drifted, enqueued, err)
	}
	if jobs := store.ListArchiveJobs(10); len(jobs) != 0 {
		t.Fatalf("expected 0 queued jobs when autoRefreshDrift=false, got %d", len(jobs))
	}

	// Verify upstream_ahead & upstream_commit_sha are exposed via GET /api/v1/repos?slim=1!
	h := buildRouter(store, "", apiConfig{upstreamHF: "https://hf.test"})
	recSlim := httptest.NewRecorder()
	h.ServeHTTP(recSlim, httptest.NewRequest(http.MethodGet, "/api/v1/repos?slim=1&q=AutoDrift", nil))
	var slimPage catalog.SearchPage
	if err := json.Unmarshal(recSlim.Body.Bytes(), &slimPage); err != nil {
		t.Fatal(err)
	}
	if len(slimPage.Items) != 1 || !slimPage.Items[0].UpstreamAhead || slimPage.Items[0].UpstreamCommitSHA != revNew {
		t.Fatalf("expected GET /api/v1/repos?slim=1 to expose upstream_ahead & upstream_commit_sha, got %+v", slimPage.Items)
	}

	// 2. With autoRefreshDrift=true on readOnly=true mirror -> MUST NOT enqueue!
	_, drifted, enqueued, err = processCanaryCheck(
		context.Background(), client, store, "https://hf.test",
		"model", "Qwen/AutoDrift-T0",
		canaryOptions{autoRefreshDrift: true, readOnly: true},
		autoLast, t0.Add(time.Minute),
	)
	if err != nil || !drifted || enqueued {
		t.Fatalf("readOnly mirror must never auto-enqueue: drifted=%v enqueued=%v err=%v", drifted, enqueued, err)
	}

	// 3. With autoRefreshDrift=true on writable primary -> Tier-0 Official Org IS auto-enqueued!
	_, drifted, enqueued, err = processCanaryCheck(
		context.Background(), client, store, "https://hf.test",
		"model", "Qwen/AutoDrift-T0",
		canaryOptions{autoRefreshDrift: true, readOnly: false, refreshCooldown: 24 * time.Hour},
		autoLast, t0.Add(2*time.Minute),
	)
	if err != nil || !drifted || !enqueued {
		t.Fatalf("expected Tier-0 official drift auto-enqueue, got drifted=%v enqueued=%v err=%v", drifted, enqueued, err)
	}
	jobs := store.ListArchiveJobs(10)
	if len(jobs) != 1 || jobs[0].RepoID != "Qwen/AutoDrift-T0" || jobs[0].Revision != revNew {
		t.Fatalf("unexpected auto-enqueued job: %+v", jobs)
	}

	// 4. Even if upstream pushes ANOTHER commit 1 hour later, 24h per-repo rate limit prevents spam!
	mu.Lock()
	currentSHAByPath["/api/models/Qwen/AutoDrift-T0"] = revNew2
	mu.Unlock()
	_, drifted, enqueued, err = processCanaryCheck(
		context.Background(), client, store, "https://hf.test",
		"model", "Qwen/AutoDrift-T0",
		canaryOptions{autoRefreshDrift: true, readOnly: false, refreshCooldown: 24 * time.Hour},
		autoLast, t0.Add(1*time.Hour),
	)
	if err != nil || !drifted || enqueued {
		t.Fatalf("expected 24h cooldown to rate-limit second auto-enqueue: drifted=%v enqueued=%v err=%v", drifted, enqueued, err)
	}
	if len(store.ListArchiveJobs(10)) != 1 {
		t.Fatalf("24h rate limit failed; queue grew to %d jobs", len(store.ListArchiveJobs(10)))
	}

	// Complete the queued job first (while a job is still queued/indexing, canary intentionally avoids spamming duplicates).
	if claimed, ok := store.ClaimNextArchiveJob("canary-test-worker"); !ok || claimed == nil {
		t.Fatal("expected to claim queued job")
	} else if _, cerr := store.CompleteArchiveJobForWorker(claimed.ID, "canary-test-worker", "completed", ""); cerr != nil {
		t.Fatalf("CompleteArchiveJobForWorker: %v", cerr)
	}

	// After 24h elapses, auto-refresh is permitted again for revNew2!
	_, drifted, enqueued, err = processCanaryCheck(
		context.Background(), client, store, "https://hf.test",
		"model", "Qwen/AutoDrift-T0",
		canaryOptions{autoRefreshDrift: true, readOnly: false, refreshCooldown: 24 * time.Hour},
		autoLast, t0.Add(25*time.Hour),
	)
	if err != nil || !drifted || !enqueued {
		t.Fatalf("expected auto-enqueue after 24h cooldown: drifted=%v enqueued=%v err=%v", drifted, enqueued, err)
	}

	// 5. Non-official Tier-2 repo marks UpstreamAhead=true but MUST NOT auto-enqueue!
	_, drifted, enqueued, err = processCanaryCheck(
		context.Background(), client, store, "https://hf.test",
		"model", "indie-lab/CommunityDrift-T2",
		canaryOptions{autoRefreshDrift: true, readOnly: false, refreshCooldown: 24 * time.Hour},
		autoLast, t0.Add(3*time.Minute),
	)
	if err != nil || !drifted || enqueued {
		t.Fatalf("non-official Tier-2 repo must flag drift without auto-enqueue: drifted=%v enqueued=%v err=%v", drifted, enqueued, err)
	}

	// 6. Oversized >512 KiB upstream JSON body is safely truncated/rejected by LimitReader.
	if _, _, _, err := processCanaryCheck(
		context.Background(), client, store, "https://hf.test",
		"model", "Qwen/HugeResp",
		canaryOptions{autoRefreshDrift: true},
		autoLast, t0,
	); err == nil {
		t.Fatal("expected >512 KiB upstream JSON response to fail decode due to bounded LimitReader")
	}

	// 7. 404 upstream confirms RESCUED after 3 checks over >= 6h!
	for _, offset := range []time.Duration{0, 3 * time.Hour, 6 * time.Hour} {
		if _, _, _, err := processCanaryCheck(
			context.Background(), client, store, "https://hf.test",
			"model", "Qwen/DeletedModel",
			canaryOptions{autoRefreshDrift: true},
			autoLast, t0.Add(offset),
		); err != nil {
			t.Fatalf("404 canary check failed at +%s: %v", offset, err)
		}
	}
	delEntry, _ := store.Get("model", "Qwen/DeletedModel")
	if !catalog.IsRescuedUpstream(delEntry.UpstreamStatus) {
		t.Fatalf("expected DeletedModel to become RESCUED after 3 checks over 6h, got %q", delEntry.UpstreamStatus)
	}
}

func TestSnapshotHTTPSlimPreGzipCacheAndSingleflight(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rev1 := strings.Repeat("a", 40)
	rev2 := strings.Repeat("b", 40)
	addVerifiedRepoAtRev(t, store, "model", "Qwen/SnapSlim", rev1, 0, []string{"fp8"}, []manifest.FileEntry{
		{Path: "model-00001-of-00002.safetensors", SizeBytes: 12_000_000_000},
		{Path: "model-00002-of-00002.safetensors", SizeBytes: 12_000_000_000},
	})
	store.RecordUpstreamDrift("model", "Qwen/SnapSlim", rev2, time.Now().UTC())

	h := buildRouter(store, "", apiConfig{readOnly: true, upstreamHF: "https://huggingface.co"})

	// 1. Concurrent Accept-Encoding: gzip requests on ?slim=1 coalesce into 1 singleflight build!
	const n = 20
	var wg sync.WaitGroup
	etags := make([]string, n)
	bodies := make([][]byte, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/snapshot/catalog.jsonl?slim=1", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
				t.Errorf("caller %d got code=%d ce=%q", idx, rec.Code, rec.Header().Get("Content-Encoding"))
				return
			}
			etags[idx] = rec.Header().Get("ETag")
			bodies[idx] = rec.Body.Bytes()
		}(i)
	}
	wg.Wait()

	if builds := store.SnapshotBuildCount(true); builds != 1 {
		t.Fatalf("expected 1 slim snapshot build across %d concurrent requests, got %d", n, builds)
	}
	for i := 1; i < n; i++ {
		if etags[i] != etags[0] || !bytes.Equal(bodies[i], bodies[0]) {
			t.Fatalf("slim gzip response diverged at caller %d", i)
		}
	}

	// Decode gzipped slim response and verify Manifest.Files & SliceHealth.Slices are stripped while drift fields remain!
	gzr, err := gzip.NewReader(bytes.NewReader(bodies[0]))
	if err != nil {
		t.Fatal(err)
	}
	slimJSONL, err := io.ReadAll(gzr)
	_ = gzr.Close()
	if err != nil {
		t.Fatal(err)
	}
	var slimEntry catalog.Entry
	if err := json.Unmarshal(bytes.TrimSpace(slimJSONL), &slimEntry); err != nil {
		t.Fatalf("unmarshal slim JSONL: %v", err)
	}
	if len(slimEntry.Manifest.Files) != 0 {
		t.Fatalf("expected slim snapshot to strip manifest.files, got %d", len(slimEntry.Manifest.Files))
	}
	if slimEntry.SliceHealth != nil && len(slimEntry.SliceHealth.Slices) != 0 {
		t.Fatalf("expected slim snapshot to strip slice_health.slices, got %d", len(slimEntry.SliceHealth.Slices))
	}
	if !slimEntry.UpstreamAhead || slimEntry.UpstreamCommitSHA != rev2 {
		t.Fatalf("expected slim snapshot to preserve upstream_ahead & upstream_commit_sha, got %+v", slimEntry)
	}

	// 2. Conditional 304 Not Modified on ?slim=1
	req304 := httptest.NewRequest(http.MethodGet, "/api/v1/snapshot/catalog.jsonl?slim=1", nil)
	req304.Header.Set("If-None-Match", etags[0])
	rec304 := httptest.NewRecorder()
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("expected 304 on slim snapshot, got %d len=%d", rec304.Code, rec304.Body.Len())
	}

	// 3. Full snapshot preserves Manifest.Files and uses a distinct ETag.
	reqFull := httptest.NewRequest(http.MethodGet, "/api/v1/snapshot/catalog.jsonl", nil)
	recFull := httptest.NewRecorder()
	h.ServeHTTP(recFull, reqFull)
	if recFull.Code != http.StatusOK || recFull.Header().Get("ETag") == etags[0] {
		t.Fatalf("expected full snapshot 200 with distinct ETag, got code=%d etag=%q", recFull.Code, recFull.Header().Get("ETag"))
	}
	var fullEntry catalog.Entry
	if err := json.Unmarshal(bytes.TrimSpace(recFull.Body.Bytes()), &fullEntry); err != nil {
		t.Fatal(err)
	}
	if len(fullEntry.Manifest.Files) != 2 {
		t.Fatalf("expected full snapshot to preserve 2 files, got %d", len(fullEntry.Manifest.Files))
	}
}

func TestRound1OnionIsolationPreviewAndBackgroundLoops(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	readmeBytes := []byte("# Secret model card\n")
	sum := sha256HexBytes(readmeBytes)
	rev := strings.Repeat("a", 40)
	addVerifiedRepoAtRev(t, store, "model", "Qwen/OnionTest", rev, 0, nil, []manifest.FileEntry{
		{Path: "README.md", SizeBytes: int64(len(readmeBytes)), SHA256: sum},
	})

	var outboundCalls int
	trapClient := &http.Client{
		Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			outboundCalls++
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(readmeBytes)
		})},
	}

	// Even with spoofed clearnet Host: openface.co and previewOfflineOnly=false in input cfg,
	// onionMode=true, .onion publicURL, or .onion apDomain MUST force 503 offline-only preview
	// and make ZERO outbound clearnet fetches!
	onionCases := []struct {
		name string
		cfg  apiConfig
	}{
		{
			name: "onionMode=true",
			cfg:  apiConfig{onionMode: true, upstreamHF: "https://huggingface.co", previewHTTPClient: trapClient},
		},
		{
			name: "onion publicURL",
			cfg:  apiConfig{publicURL: "http://" + manifest.DefaultTorOnionHost, upstreamHF: "https://huggingface.co", previewHTTPClient: trapClient},
		},
		{
			name: "onion apDomain",
			cfg:  apiConfig{apDomain: manifest.DefaultTorOnionHost, upstreamHF: "https://huggingface.co", previewHTTPClient: trapClient},
		},
	}
	for _, tc := range onionCases {
		t.Run(tc.name, func(t *testing.T) {
			iso := applyOnionIsolation(tc.cfg)
			if !iso.onionMode || !iso.previewOfflineOnly {
				t.Fatalf("expected applyOnionIsolation to force onionMode=true & previewOfflineOnly=true, got %+v", iso)
			}
			// Test both via buildRouter AND direct newPreviewService without applyOnionIsolation!
			h := buildRouter(store, "", tc.cfg)
			req := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/OnionTest?path=README.md", nil)
			req.Host = "openface.co" // spoofed clearnet Host!
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("SECURITY (%s): expected 503 on preview with spoofed Host: openface.co, got %d (%s)", tc.name, rec.Code, rec.Body.String())
			}

			directPrev := newPreviewService(store, tc.cfg)
			recDirect := httptest.NewRecorder()
			reqDirect := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/OnionTest?path=README.md", nil)
			reqDirect.Host = "openface.co"
			directPrev.ServeHTTP(recDirect, reqDirect)
			if recDirect.Code != http.StatusServiceUnavailable {
				t.Fatalf("SECURITY (%s): direct previewService expected 503, got %d", tc.name, recDirect.Code)
			}
		})
	}
	if outboundCalls != 0 {
		t.Fatalf("SECURITY: %d clearnet preview fetch(es) leaked in onion mode!", outboundCalls)
	}

	// Background loop isolation: effectiveOnion=true MUST disable all 4 clearnet background loops!
	onionPlan := resolveBackgroundLoopPlan(true, true, true, true, []string{"wss://relay.damus.io"}, true)
	if onionPlan.scrapeTrackers || onionPlan.dhtRepublish || onionPlan.nostrRepublish || onionPlan.upstreamCanary {
		t.Fatalf("SECURITY: effectiveOnion=true left clearnet background loops enabled: %+v", onionPlan)
	}
	clearPlan := resolveBackgroundLoopPlan(false, true, true, true, []string{"wss://relay.damus.io"}, true)
	if !clearPlan.scrapeTrackers || !clearPlan.dhtRepublish || !clearPlan.nostrRepublish || !clearPlan.upstreamCanary {
		t.Fatalf("expected clearnet loops enabled when effectiveOnion=false, got %+v", clearPlan)
	}
}

func TestRound1MirrorAndCanarySSRFRedirectBlocking(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rev := strings.Repeat("1", 40)
	addVerifiedRepoAtRev(t, store, "model", "Qwen/SSRF-Test", rev, 0, nil, []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 64},
	})

	blockedTargets := []string{
		"http://127.0.0.1:8080/secret",
		"https://127.0.0.1/secret",
		"http://169.254.169.254/latest/meta-data/",
		"https://169.254.169.254/latest/meta-data/",
		"https://10.0.0.1/internal",
		"https://100.64.0.1/cgnat",
		"https://[64:ff9b::169.254.169.254]/nat64",
		"https://[fe80::1]/linklocal",
		"https://localhost/admin",
		"https://metadata.google.internal/computeMetadata/v1/",
		"https://0x7f000001/hex-loopback",
		"http://openface.co/cleartext-downgrade",
	}

	for _, target := range blockedTargets {
		// Mirror sync client (CheckRedirect from newSafeUpstreamHTTPClient) MUST reject redirect!
		mirrorClient := newSafeUpstreamHTTPClient("https://openface.co", 5*time.Second)
		mirrorClient.Transport = roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target, http.StatusFound)
		})}
		if _, _, err := syncMirrorOnceVerified(context.Background(), mirrorClient, store, "https://openface.co", nil, false, false); err == nil {
			t.Errorf("SECURITY: mirror sync followed blocked redirect to %q", target)
		}

		// Upstream canary client MUST reject redirect!
		canaryClient := newSafeUpstreamHTTPClient("https://huggingface.co", 5*time.Second)
		canaryClient.Transport = roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target, http.StatusFound)
		})}
		if _, _, _, err := probeUpstreamRepo(context.Background(), canaryClient, "https://huggingface.co", "model", "Qwen/SSRF-Test"); err == nil {
			t.Errorf("SECURITY: upstream canary followed blocked redirect to %q", target)
		}
	}

	// Prove real fastfetch.NewSafeTransport dialer blocks 127.0.0.1 when upstream is a public host (DNS-rebinding defense).
	prodClient := newSafeUpstreamHTTPClient("https://huggingface.co", 2*time.Second)
	if resp, err := prodClient.Get("https://127.0.0.1:1/"); err == nil {
		resp.Body.Close()
		t.Fatal("SECURITY: production upstream client connected to 127.0.0.1")
	} else if !strings.Contains(err.Error(), "blocked connection") && !strings.Contains(err.Error(), "blocked request to local/private host") {
		t.Fatalf("expected fastfetch SSRF block error, got: %v", err)
	}
}

func TestRound1CanaryMultiSubsetBypassRestartCooldownAndLowercaseSHA(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	revOld := strings.Repeat("1", 40)
	upperSHA := strings.Repeat("AB", 20)
	lowerSHA := strings.ToLower(upperSHA)
	dataSHA := strings.Repeat("d", 64)
	files := []manifest.FileEntry{{Path: "data.parquet", SizeBytes: 1024, SHA256: dataSHA}}

	// 1. Multi-subset dataset where one entry has Subset == "" AND another has Subset == "eng_Latn"
	//    (len(subsets) == 2): auto-refresh MUST skip it!
	addVerifiedRepoAtRev(t, store, "dataset", "HuggingFaceFW/MultiSubset-Root", revOld, 0, nil, files)
	packSub, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "eng.parquet", Size: 16, Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("s"), 16))), nil }},
	}, torrentpack.PackOptions{Name: torrentpack.CanonicalSubsetName("HuggingFaceFW/MultiSubset-Root", "eng_Latn", revOld)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "HuggingFaceFW/MultiSubset-Root",
		RepoType:       "dataset",
		Subset:         "eng_Latn",
		Revision:       revOld,
		Tier:           0,
		TotalSizeBytes: 16,
		PieceLength:    packSub.PieceLength,
		InfoHashV1:     packSub.InfoHashV1,
		InfoHashV2:     packSub.InfoHashV2,
		MagnetURI:      packSub.MagnetURI,
		Files:          files,
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}, packSub.TorrentBytes); err != nil {
		t.Fatal(err)
	}

	// Single-archive official model for uppercase SHA + restart cooldown check.
	addVerifiedRepoAtRev(t, store, "model", "Qwen/RestartCooldown", revOld, 0, nil, files)

	client := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/tree/"):
			_, _ = w.Write([]byte(`[{"type":"file","path":"data.parquet","size":1024,"lfs":{"oid":"` + dataSHA + `","size":1024}},{"type":"file","path":"config.json","size":128}]`))
		case strings.Contains(r.URL.Path, "/commits/"):
			_, _ = w.Write([]byte(`[{"title":"Update config.json","date":"2026-12-17T10:00:00Z"}]`))
		default:
			_, _ = w.Write([]byte(`{"sha":"` + upperSHA + `","gated":false}`))
		}
	})}}

	// Verify probeUpstreamRepo lowercases SHA!
	obs, gotSHA, _, err := probeUpstreamRepo(context.Background(), client, "https://hf.test", "model", "Qwen/RestartCooldown")
	if err != nil || obs != catalog.UpstreamAlive || gotSHA != lowerSHA {
		t.Fatalf("expected lowercased SHA %q from probeUpstreamRepo, got obs=%q sha=%q err=%v", lowerSHA, obs, gotSHA, err)
	}

	now := time.Now().UTC()
	// Multi-subset repo MUST NOT be auto-enqueued even though one entry has Subset == ""!
	_, drifted, enqueued, err := processCanaryCheck(
		context.Background(), client, store, "https://hf.test",
		"dataset", "HuggingFaceFW/MultiSubset-Root",
		canaryOptions{autoRefreshDrift: true, readOnly: false, refreshCooldown: 24 * time.Hour},
		make(map[string]time.Time), now,
	)
	if err != nil || !drifted || enqueued {
		t.Fatalf("SECURITY: multi-subset dataset with root entry bypassed auto-refresh guard: drifted=%v enqueued=%v err=%v", drifted, enqueued, err)
	}

	// Enqueue once on Qwen/RestartCooldown -> succeeds!
	autoLast1 := make(map[string]time.Time)
	_, drifted, enqueued, err = processCanaryCheck(
		context.Background(), client, store, "https://hf.test",
		"model", "Qwen/RestartCooldown",
		canaryOptions{autoRefreshDrift: true, readOnly: false, refreshCooldown: 24 * time.Hour},
		autoLast1, now,
	)
	if err != nil || !drifted || !enqueued {
		t.Fatalf("initial auto-enqueue failed: drifted=%v enqueued=%v err=%v", drifted, enqueued, err)
	}

	// Complete the job, then simulate a PROCESS RESTART with a brand new empty autoRefreshLast map!
	claimed, ok := store.ClaimNextArchiveJob("worker-1")
	if !ok {
		t.Fatal("expected queued job")
	}
	if _, err := store.CompleteArchiveJobForWorker(claimed.ID, "worker-1", "completed", ""); err != nil {
		t.Fatal(err)
	}

	// Even with a fresh empty autoRefreshLast map (process restart) and a new commit SHA,
	// store.ListArchiveJobs(200) enforces the 24h cooldown!
	revNext := strings.Repeat("c", 40)
	clientNext := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/tree/"):
			_, _ = w.Write([]byte(`[{"type":"file","path":"data.parquet","size":1024},{"type":"file","path":"config.json","size":256}]`))
		case strings.Contains(r.URL.Path, "/commits/"):
			_, _ = w.Write([]byte(`[{"title":"Fix config.json","date":"2026-12-17T10:30:00Z"}]`))
		default:
			_, _ = w.Write([]byte(`{"sha":"` + revNext + `","gated":false}`))
		}
	})}}
	freshAfterRestart := make(map[string]time.Time)
	_, drifted, enqueued, err = processCanaryCheck(
		context.Background(), clientNext, store, "https://hf.test",
		"model", "Qwen/RestartCooldown",
		canaryOptions{autoRefreshDrift: true, readOnly: false, refreshCooldown: 24 * time.Hour},
		freshAfterRestart, now.Add(30*time.Minute),
	)
	if err != nil || !drifted || enqueued {
		t.Fatalf("expected restart cooldown via ListArchiveJobs to suppress duplicate enqueue: drifted=%v enqueued=%v err=%v", drifted, enqueued, err)
	}

	// Verify /healthz reports version 0.5.0!
	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})
	recHealth := httptest.NewRecorder()
	h.ServeHTTP(recHealth, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recHealth.Code != http.StatusOK || !strings.Contains(recHealth.Body.String(), `"version":"0.5.0"`) {
		t.Fatalf("expected /healthz version 0.5.0, got code=%d body=%s", recHealth.Code, recHealth.Body.String())
	}
}

func TestResolveMirrorSyncAllowedOnionIsolation(t *testing.T) {
	noEnv := func(string) string { return "" }
	mapEnv := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	// 1. Non-onion mode permits clearnet upstream without proxy.
	if ok, proxy, reason := resolveMirrorSyncAllowed(false, "https://openface.co", noEnv); !ok || proxy != nil || reason != "" {
		t.Fatalf("expected non-onion clearnet mirror allowed, got ok=%v proxy=%v reason=%q", ok, proxy, reason)
	}

	// 2. Effective onion mode MUST block clearnet AND .onion upstreams when no socks5h:// proxy is configured!
	for _, blocked := range []struct {
		name     string
		upstream string
		env      map[string]string
	}{
		{"clearnet_no_proxy", "https://openface.co", nil},
		{"onion_no_proxy", "http://" + manifest.DefaultTorOnionHost, nil},
		{"clearnet_http_proxy", "https://openface.co", map[string]string{"HTTPS_PROXY": "http://127.0.0.1:8118"}},
		{"clearnet_socks5_no_remote_dns", "https://openface.co", map[string]string{"ALL_PROXY": "socks5://127.0.0.1:9050"}},
		{"clearnet_https_with_only_http_proxy", "https://openface.co", map[string]string{"HTTP_PROXY": "socks5h://127.0.0.1:9050"}},
		{"clearnet_https_override_not_socks5h", "https://openface.co", map[string]string{"HTTPS_PROXY": "http://127.0.0.1:8118", "ALL_PROXY": "socks5h://127.0.0.1:9050"}},
		{"invalid_upstream_url", "://bad-url", map[string]string{"ALL_PROXY": "socks5h://127.0.0.1:9050"}},
		{"localhost_subdomain_no_proxy", "http://sub.localhost:9000", nil},
		{"localhost_deep_subdomain_no_proxy", "https://evil.sub.localhost:8443", nil},
		{"localhost_trailing_dot_no_proxy", "http://localhost.:8080", nil},
		{"ipv6_zone_loopback_no_proxy", "http://[::1%25eth0]:8080", nil},
	} {
		if ok, _, _ := resolveMirrorSyncAllowed(true, blocked.upstream, mapEnv(blocked.env)); ok {
			t.Errorf("SECURITY (%s): resolveMirrorSyncAllowed allowed %q in onion mode with env=%v", blocked.name, blocked.upstream, blocked.env)
		}
	}

	// 3. Effective onion mode permits strictly loopback upstreams without proxy (local Tor bridge / dev tests).
	for _, loop := range []string{
		"http://127.0.0.1:8080",
		"http://127.0.0.2:8080",
		"http://localhost:8080",
		"http://LOCALHOST:8080",
		"http://[::1]:8080",
	} {
		if ok, proxy, reason := resolveMirrorSyncAllowed(true, loop, noEnv); !ok || proxy != nil || reason != "" {
			t.Errorf("expected loopback upstream %q allowed in onion mode, got ok=%v proxy=%v reason=%q", loop, ok, proxy, reason)
		}
	}

	// 4. Effective onion mode permits remote upstreams ONLY when a matching socks5h:// proxy is configured.
	for _, allowed := range []struct {
		name     string
		upstream string
		env      map[string]string
		wantHost string
	}{
		{"https_with_all_proxy", "https://openface.co", map[string]string{"ALL_PROXY": "socks5h://127.0.0.1:9050"}, "127.0.0.1:9050"},
		{"https_with_https_proxy", "https://openface.co", map[string]string{"HTTPS_PROXY": "socks5h://tor:9050"}, "tor:9050"},
		{"http_onion_with_http_proxy", "http://" + manifest.DefaultTorOnionHost, map[string]string{"HTTP_PROXY": "socks5h://127.0.0.1:9050"}, "127.0.0.1:9050"},
		{"http_onion_with_all_proxy", "http://" + manifest.DefaultTorOnionHost, map[string]string{"all_proxy": "SOCKS5H://127.0.0.1:9150"}, "127.0.0.1:9150"},
	} {
		ok, proxy, reason := resolveMirrorSyncAllowed(true, allowed.upstream, mapEnv(allowed.env))
		if !ok || proxy == nil || proxy.Host != allowed.wantHost {
			t.Errorf("(%s): expected allowed with proxy %s, got ok=%v proxy=%v reason=%q", allowed.name, allowed.wantHost, ok, proxy, reason)
		}
	}
}

func TestValidateStartupDIDConfigLoopbackDevMode(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Loopback --public-url without explicit ATProto flags must NOT fail startup and serves clean 404 on /.well-known/did.json.
	for _, pubURL := range []string{"http://127.0.0.1:8080", "http://localhost:8080", "http://[::1]:8080"} {
		cfg := apiConfig{publicURL: pubURL, upstreamHF: "https://huggingface.co"}
		serve, err := validateStartupDIDConfig(cfg)
		if err != nil || serve {
			t.Fatalf("expected loopback dev URL %q to skip DID cleanly (serve=false, err=nil), got serve=%v err=%v", pubURL, serve, err)
		}
		h := buildRouter(store, "", cfg)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/did.json", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 on /.well-known/did.json for loopback dev URL %q, got %d (%s)", pubURL, rec.Code, rec.Body.String())
		}
	}

	// Explicit ATProto flags combined with invalid loopback DID domain MUST still fail validation!
	if _, err := validateStartupDIDConfig(apiConfig{
		publicURL:     "http://127.0.0.1:8080",
		atprotoHandle: "archive.openface.co",
	}); err == nil {
		t.Fatal("expected error when explicit ATProto handle is configured with loopback --public-url")
	}

	// Normal production domain succeeds with serve=true.
	if serve, err := validateStartupDIDConfig(apiConfig{publicURL: "https://openface.co"}); err != nil || !serve {
		t.Fatalf("expected https://openface.co DID validation to succeed, got serve=%v err=%v", serve, err)
	}
}

func TestOnionLoopbackMirrorClientBlocksClearnetRedirects(t *testing.T) {
	// Loopback mirror tunnel in Tor .onion mode (effectiveOnion=true, pinnedProxy=nil):
	client := newMirrorSyncHTTPClient("http://127.0.0.1:8080", 5*time.Second, true, nil)
	if tr, ok := client.Transport.(*http.Transport); !ok || tr.Proxy != nil {
		t.Fatalf("SECURITY: expected nil Proxy on loopback onion mirror transport, got ok=%v proxySet=%v", ok, ok && tr.Proxy != nil)
	}

	origReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/v1/snapshot/catalog.jsonl", nil)
	via := []*http.Request{origReq}

	blocked := []string{
		"https://openface.co/api/v1/snapshot/catalog.jsonl",
		"https://evil-clearnet.example/leak",
		"http://sub.localhost:8080/dns-leak",
		"https://evil.localhost/dns-leak",
		"http://localhost.:8080/trailing-dot",
		"http://10.0.0.1/internal",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::1%25eth0]:8080/zone-id",
		"ftp://127.0.0.1/file",
		"http://2130706433/non-canonical",
	}
	for _, target := range blocked {
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			continue
		}
		if err := client.CheckRedirect(req, via); err == nil {
			t.Errorf("SECURITY: onion loopback mirror client allowed redirect to %q", target)
		}
	}

	// Strictly loopback HTTP/HTTPS redirects are permitted and strip Authorization headers.
	for _, allowed := range []string{
		"http://127.0.0.1:8080/v2/snapshot",
		"http://127.0.0.2:8080/v2/snapshot",
		"http://localhost:8080/v2/snapshot",
		"https://[::1]:8443/v2/snapshot",
	} {
		req, err := http.NewRequest(http.MethodGet, allowed, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer secret-token")
		if err := client.CheckRedirect(req, via); err != nil {
			t.Errorf("expected loopback redirect %q to be allowed, got error: %v", allowed, err)
		}
		if req.Header.Get("Authorization") != "" {
			t.Errorf("expected Authorization header stripped on redirect to %q", allowed)
		}
	}

	// HTTPS->HTTP downgrade even on loopback (including after an intermediate HTTP->HTTPS hop) must be rejected.
	httpsOrig, _ := http.NewRequest(http.MethodGet, "https://127.0.0.1:8443/api", nil)
	httpTarget, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api", nil)
	if err := client.CheckRedirect(httpTarget, []*http.Request{httpsOrig}); err == nil {
		t.Error("expected HTTPS->HTTP loopback downgrade redirect to be rejected")
	}
	if err := client.CheckRedirect(httpTarget, []*http.Request{origReq, httpsOrig}); err == nil {
		t.Error("expected multi-hop HTTP->HTTPS->HTTP loopback downgrade redirect to be rejected")
	}
}

func TestOnionLoopbackMirrorStrictDialerAndSyncConsistency(t *testing.T) {
	// 1. newMirrorSyncHTTPClient in onion loopback mode MUST install a strict loopback-only DialContext
	//    that rejects *.localhost, public IPs, private non-loopback IPs, clearnet hosts, and non-TCP networks
	//    BEFORE any DNS lookup or socket connection occurs.
	client := newMirrorSyncHTTPClient("http://127.0.0.1:8080", 5*time.Second, true, nil)
	tr, ok := client.Transport.(*http.Transport)
	if !ok || tr.DialContext == nil {
		t.Fatal("expected *http.Transport with non-nil DialContext")
	}
	for _, dialFn := range []func(context.Context, string, string) (net.Conn, error){
		tr.DialContext,
		newLoopbackOnlyDialContext(),
	} {
		for _, blockedAddr := range []string{
			"sub.localhost:8080",
			"evil.sub.localhost:443",
			"localhost.:8080",
			"93.184.216.34:80",
			"[2606:2800:220:1:248:1893:25c8:1946]:443",
			"10.0.0.1:80",
			"192.168.1.1:8080",
			"169.254.169.254:80",
			"[fc00::1]:8080",
			"[::1%eth0]:8080",
			"openface.co:443",
			"2130706433:80",
			"0.0.0.0:8080",
			"[::]:8080",
		} {
			conn, err := dialFn(context.Background(), "tcp", blockedAddr)
			if err == nil {
				conn.Close()
				t.Errorf("SECURITY: loopback-only DialContext dialed blocked addr %q", blockedAddr)
				continue
			}
			if !strings.Contains(err.Error(), "tor .onion isolation") {
				t.Errorf("expected tor .onion isolation refusal for %q, got: %v", blockedAddr, err)
			}
		}
		if conn, err := dialFn(context.Background(), "udp", "127.0.0.1:53"); err == nil {
			conn.Close()
			t.Error("SECURITY: loopback-only DialContext permitted udp network")
		} else if !strings.Contains(err.Error(), "tor .onion isolation") {
			t.Errorf("expected tor .onion isolation refusal for udp, got: %v", err)
		}
	}

	// 2. syncMirrorOnceVerified isLocal consistency: exact localhost, 127.0.0.1, 127.0.0.2, [::1]
	//    are accepted over cleartext http://, while *.localhost and trailing-dot localhost. are rejected.
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mockClient := &http.Client{
		Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/stats" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{}`))
				return
			}
			w.WriteHeader(http.StatusOK)
		})},
	}
	for _, localBase := range []string{
		"http://localhost:8080",
		"http://LOCALHOST:8080",
		"http://127.0.0.1:8080",
		"http://127.0.0.2:8080",
		"http://[::1]:8080",
	} {
		if _, _, err := syncMirrorOnceVerified(context.Background(), mockClient, store, localBase, nil, false, false); err != nil {
			t.Errorf("expected syncMirrorOnceVerified to accept loopback %q, got error: %v", localBase, err)
		}
	}
	for _, rejectedBase := range []string{
		"http://sub.localhost:8080",
		"http://evil.localhost:8080",
		"http://localhost.:8080",
		"http://10.0.0.1:8080",
		"http://93.184.216.34:80",
	} {
		if _, _, err := syncMirrorOnceVerified(context.Background(), mockClient, store, rejectedBase, nil, false, false); err == nil {
			t.Errorf("SECURITY: syncMirrorOnceVerified accepted cleartext non-strict-loopback %q", rejectedBase)
		}
	}
}

func TestCanaryAutoRefreshScansBeyond200PersistedJobs(t *testing.T) {
	dir := t.TempDir()
	store, err := catalog.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	revOld := strings.Repeat("1", 40)
	revDrifted := strings.Repeat("2", 40)
	revNext := strings.Repeat("3", 40)
	weightSHA := strings.Repeat("a", 64)
	files := []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 1024, SHA256: weightSHA}}

	addVerifiedRepoAtRev(t, store, "model", "Qwen/DeepJobHistory", revOld, 0, nil, files)

	// 1. Submit and complete a recent drift-refresh job for Qwen/DeepJobHistory.
	targetJob, err := store.SubmitArchiveJob("model", "Qwen/DeepJobHistory", revDrifted, "upstream-canary")
	if err != nil {
		t.Fatalf("SubmitArchiveJob target: %v", err)
	}
	claimed, ok := store.ClaimNextArchiveJob("worker-1")
	if !ok || claimed.ID != targetJob.ID {
		t.Fatalf("expected to claim target job %s, got ok=%v", targetJob.ID, ok)
	}
	if _, err := store.CompleteArchiveJobForWorker(claimed.ID, "worker-1", "completed", ""); err != nil {
		t.Fatalf("CompleteArchiveJobForWorker target: %v", err)
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}

	// Backdate ONLY the target job by 5 minutes in catalog.json so it sits deterministically
	// older than 205 newer jobs while remaining well inside the 24h cooldown window.
	catPath := filepath.Join(dir, "catalog.json")
	rawCat, err := os.ReadFile(catPath)
	if err != nil {
		t.Fatal(err)
	}
	var rawState map[string]any
	if err := json.Unmarshal(rawCat, &rawState); err != nil {
		t.Fatal(err)
	}
	jobsMap := rawState["jobs"].(map[string]any)
	tj := jobsMap[targetJob.ID].(map[string]any)
	fiveMinAgo := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Second).Format(time.RFC3339)
	tj["created_at"] = fiveMinAgo
	tj["updated_at"] = fiveMinAgo
	updatedCat, err := json.Marshal(rawState)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catPath, updatedCat, 0o644); err != nil {
		t.Fatal(err)
	}

	// Reload store (simulating process restart) and push 205 newer completed jobs ahead of it.
	store, err = catalog.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 205; i++ {
		j, err := store.SubmitArchiveJob("model", fmt.Sprintf("org/other-repo-%03d", i), "main", "test-fill")
		if err != nil {
			t.Fatalf("fill job %d: %v", i, err)
		}
		if c, ok := store.ClaimNextArchiveJob("worker-1"); !ok || c.ID != j.ID {
			t.Fatalf("claim fill job %d failed", i)
		}
		if _, err := store.CompleteArchiveJobForWorker(j.ID, "worker-1", "completed", ""); err != nil {
			t.Fatalf("complete fill job %d: %v", i, err)
		}
	}

	// Confirm the target job is pushed past top-200 but still present in ListArchiveJobs(0).
	foundIn200 := false
	for _, j := range store.ListArchiveJobs(200) {
		if j.ID == targetJob.ID {
			foundIn200 = true
			break
		}
	}
	if foundIn200 {
		t.Fatal("test setup error: target job should be beyond top-200 jobs")
	}
	foundInAll := false
	for _, j := range store.ListArchiveJobs(0) {
		if j.ID == targetJob.ID {
			foundInAll = true
			break
		}
	}
	if !foundInAll {
		t.Fatal("test setup error: target job missing from ListArchiveJobs(0)")
	}

	// processCanaryCheck with a fresh empty autoRefreshLast MUST scan ListArchiveJobs(0)
	// and suppress duplicate auto-refresh within 24h cooldown!
	client := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/tree/"):
			_, _ = w.Write([]byte(`[{"type":"file","path":"model.safetensors","size":1024,"lfs":{"oid":"` + weightSHA + `","size":1024}},{"type":"file","path":"config.json","size":256}]`))
		case strings.Contains(r.URL.Path, "/commits/"):
			_, _ = w.Write([]byte(`[{"title":"Update config.json","date":"2026-12-17T10:00:00Z"}]`))
		default:
			_, _ = w.Write([]byte(`{"sha":"` + revNext + `","gated":false}`))
		}
	})}}
	_, drifted, enqueued, err := processCanaryCheck(
		context.Background(), client, store, "https://hf.test",
		"model", "Qwen/DeepJobHistory",
		canaryOptions{autoRefreshDrift: true, readOnly: false, refreshCooldown: 24 * time.Hour},
		make(map[string]time.Time), time.Now().UTC(),
	)
	if err != nil || !drifted || enqueued {
		t.Fatalf("expected processCanaryCheck to scan ListArchiveJobs(0) beyond 200 jobs and suppress duplicate enqueue; drifted=%v enqueued=%v err=%v", drifted, enqueued, err)
	}
}
