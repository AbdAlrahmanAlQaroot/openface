package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func TestHeartbeatPiggybacksHeldMetaAndEndangeredSlim(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "model.safetensors", Size: 64, Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("w"), 64))), nil }},
	}, torrentpack.PackOptions{Name: "Qwen--HeartbeatMeta@rev1"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/HeartbeatMeta",
		RepoType:       "model",
		Revision:       "rev1",
		Tier:           1,
		TotalSizeBytes: 24_000_000_000,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
		Files: []manifest.FileEntry{
			{Path: "data/000.parquet", SizeBytes: 12_000_000_000},
			{Path: "data/001.parquet", SizeBytes: 12_000_000_000},
		},
	}, pack.TorrentBytes)
	if err != nil {
		t.Fatal(err)
	}

	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})

	// 1. POST /api/v1/swarm/heartbeat returns held_meta for reported hashes.
	hbBody, _ := json.Marshal(map[string]any{
		"peer_id":    "node-alpha",
		"region":     "eu",
		"infohashes": []string{pack.InfoHashV2},
	})
	recHB := httptest.NewRecorder()
	h.ServeHTTP(recHB, httptest.NewRequest(http.MethodPost, "/api/v1/swarm/heartbeat", bytes.NewReader(hbBody)))
	if recHB.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", recHB.Code, recHB.Body.String())
	}
	var hbResp struct {
		Status   string                      `json:"status"`
		HeldMeta map[string]catalog.HeldMeta `json:"held_meta"`
	}
	if err := json.NewDecoder(recHB.Body).Decode(&hbResp); err != nil {
		t.Fatal(err)
	}
	hm, ok := hbResp.HeldMeta[pack.InfoHashV2]
	if !ok || hm.SeederCount != 1 || hm.Tier != 1 || hm.Health != catalog.HealthEndangered {
		t.Fatalf("unexpected held_meta: ok=%v hm=%+v", ok, hm)
	}

	// 2. GET /api/v1/swarm/endangered defaults to full (v0.4.x seeder compat).
	recFull := httptest.NewRecorder()
	h.ServeHTTP(recFull, httptest.NewRequest(http.MethodGet, "/api/v1/swarm/endangered?verified=true", nil))
	if recFull.Code != http.StatusOK {
		t.Fatalf("full endangered status=%d", recFull.Code)
	}
	var fullResp struct {
		Items []catalog.Entry `json:"items"`
	}
	if err := json.NewDecoder(recFull.Body).Decode(&fullResp); err != nil {
		t.Fatal(err)
	}
	if len(fullResp.Items) != 1 || len(fullResp.Items[0].Manifest.Files) != 2 {
		t.Fatalf("expected full manifest.files on default /endangered, got %+v", fullResp.Items)
	}

	// 3. GET /api/v1/swarm/endangered?slim=1 strips manifest.files and slice_health.slices.
	recSlim := httptest.NewRecorder()
	h.ServeHTTP(recSlim, httptest.NewRequest(http.MethodGet, "/api/v1/swarm/endangered?verified=true&slim=1", nil))
	var slimResp struct {
		Items []catalog.Entry `json:"items"`
	}
	if err := json.NewDecoder(recSlim.Body).Decode(&slimResp); err != nil {
		t.Fatal(err)
	}
	if len(slimResp.Items) != 1 || len(slimResp.Items[0].Manifest.Files) != 0 || len(slimResp.Items[0].SliceHealth.Slices) != 0 {
		t.Fatalf("expected slim=1 to strip files and slices, got files=%d slices=%d",
			len(slimResp.Items[0].Manifest.Files), len(slimResp.Items[0].SliceHealth.Slices))
	}

	// 4. GET /api/v1/swarm/endangered?slim=1&include_slices=1 preserves slices while stripping files.
	recSim := httptest.NewRecorder()
	h.ServeHTTP(recSim, httptest.NewRequest(http.MethodGet, "/api/v1/swarm/endangered?verified=true&slim=1&include_slices=1", nil))
	var simResp struct {
		Items []catalog.Entry `json:"items"`
	}
	if err := json.NewDecoder(recSim.Body).Decode(&simResp); err != nil {
		t.Fatal(err)
	}
	if len(simResp.Items) != 1 || len(simResp.Items[0].Manifest.Files) != 0 || len(simResp.Items[0].SliceHealth.Slices) != 2 {
		t.Fatalf("expected slim=1&include_slices=1 to strip files and keep 2 slices, got files=%d slices=%d",
			len(simResp.Items[0].Manifest.Files), len(simResp.Items[0].SliceHealth.Slices))
	}
}

func TestMirrorSyncPropagatesActiveSeedAndSyncingNodes(t *testing.T) {
	upStore, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "config.json", Size: 16, Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("a"), 16))), nil }},
	}, torrentpack.PackOptions{Name: "Qwen--MirrorStats@rev1"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = upStore.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/MirrorStats",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
	}, pack.TorrentBytes)
	if err != nil {
		t.Fatal(err)
	}
	upStore.RecordHeartbeatV3("seed-1", "eu", "198.51.100.1", []string{pack.InfoHashV2}, nil, nil)
	upStore.RecordHeartbeatV3("seed-2", "us", "203.0.113.1", []string{pack.InfoHashV2}, nil, nil)
	upStore.RecordHeartbeatV3("sync-1", "ap", "192.0.2.1", nil, nil, []string{pack.InfoHashV2})

	upHandler := buildRouter(upStore, "", apiConfig{upstreamHF: "https://huggingface.co"})
	mirrorStore, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: roundTripHandler{h: upHandler}}
	if _, _, err := syncMirrorOnce(context.Background(), client, mirrorStore, "https://upstream.openface.test"); err != nil {
		t.Fatalf("syncMirrorOnce failed: %v", err)
	}

	st := mirrorStore.Stats()
	if st.ActiveSeedNodes != 3 || st.ActiveSyncingNodes != 1 {
		t.Fatalf("expected mirror Stats active_seed_nodes=3 active_syncing_nodes=1, got %d/%d", st.ActiveSeedNodes, st.ActiveSyncingNodes)
	}
}

func TestRateLimiterDeterministicEvictionAndReadEndpointThrottling(t *testing.T) {
	// 1. Deterministic oldest-reset eviction (never random map order).
	rl := &rateLimiter{
		limit:          10,
		window:         time.Minute,
		sweepThreshold: 2,
		maxBuckets:     4,
		evictTarget:    2,
		buckets:        make(map[string]*ipBucket),
	}
	now := time.Now()
	rl.buckets["1.1.1.1"] = &ipBucket{count: 1, reset: now.Add(-10 * time.Second)} // expired -> swept first
	rl.buckets["2.2.2.2"] = &ipBucket{count: 5, reset: now.Add(5 * time.Second)}   // oldest active -> evicted
	rl.buckets["3.3.3.3"] = &ipBucket{count: 5, reset: now.Add(10 * time.Second)}  // 2nd oldest active -> evicted
	rl.buckets["4.4.4.4"] = &ipBucket{count: 5, reset: now.Add(20 * time.Second)}  // 3rd oldest active -> evicted
	rl.buckets["5.5.5.5"] = &ipBucket{count: 5, reset: now.Add(50 * time.Second)}  // newer -> kept
	rl.buckets["6.6.6.6"] = &ipBucket{count: 5, reset: now.Add(55 * time.Second)}  // newest -> kept

	if !rl.allow("7.7.7.7") {
		t.Fatal("expected new IP to be allowed")
	}
	if _, exists := rl.buckets["1.1.1.1"]; exists {
		t.Fatal("expected expired bucket 1.1.1.1 to be swept")
	}
	if _, exists := rl.buckets["2.2.2.2"]; exists {
		t.Fatal("expected oldest-resetting bucket 2.2.2.2 to be evicted")
	}
	if _, exists := rl.buckets["5.5.5.5"]; !exists || rl.buckets["6.6.6.6"] == nil {
		t.Fatalf("expected newest buckets 5.5.5.5 and 6.6.6.6 to be preserved, got keys=%v", rl.buckets)
	}

	// 2. Public read endpoints enforce rate limits (429 Too Many Requests).
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})

	endpoints := []struct {
		path  string
		limit int
	}{
		{"/api/v1/swarm/endangered", 60},
		{"/api/v1/metrics", 60},
		{"/api/v1/stats", 120},
		{"/api/v1/witnesses", 120},
		{"/api/v1/archive/jobs", 120},
		{"/api/v1/repos/model/nonexistent/repo", 180},
	}
	for _, ep := range endpoints {
		got429 := false
		for i := 0; i <= ep.limit+2; i++ {
			req := httptest.NewRequest(http.MethodGet, ep.path, nil)
			req.RemoteAddr = "198.51.100.77:12345"
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code == http.StatusTooManyRequests {
				got429 = true
				break
			}
		}
		if !got429 {
			t.Fatalf("expected HTTP 429 rate limit on %s after >%d requests", ep.path, ep.limit)
		}
	}
}

func TestPaginationCapTorrentETagHEADAndCompleteJobStatusMapping(t *testing.T) {
	dir := t.TempDir()
	store, err := catalog.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "w.safetensors", Size: 32, Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("q"), 32))), nil
		}},
	}, torrentpack.PackOptions{Name: "Qwen--HardeningP2@rev1"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/HardeningP2",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
	}, pack.TorrentBytes)
	if err != nil {
		t.Fatal(err)
	}

	h := buildRouter(store, "", apiConfig{
		upstreamHF:   "https://huggingface.co",
		publishToken: "worker-tok",
	})

	// 1. Pagination query cap (page and offset clamped to <= 1,000,000 -> no integer overflow!).
	recPage := httptest.NewRecorder()
	h.ServeHTTP(recPage, httptest.NewRequest(http.MethodGet, "/api/v1/repos?page=9999999999999999&limit=500", nil))
	if recPage.Code != http.StatusOK {
		t.Fatalf("page overflow request failed: code=%d body=%s", recPage.Code, recPage.Body.String())
	}
	var sp catalog.SearchPage
	if err := json.Unmarshal(recPage.Body.Bytes(), &sp); err != nil {
		t.Fatal(err)
	}
	if sp.Page != 1_000_000 || sp.Offset != (1_000_000-1)*500 {
		t.Fatalf("expected page clamped to 1_000_000, got page=%d offset=%d", sp.Page, sp.Offset)
	}

	recOff := httptest.NewRecorder()
	h.ServeHTTP(recOff, httptest.NewRequest(http.MethodGet, "/api/v1/repos?offset=9999999999999999&limit=100", nil))
	if recOff.Code != http.StatusOK {
		t.Fatalf("offset overflow request failed: code=%d", recOff.Code)
	}
	var spOff catalog.SearchPage
	if err := json.Unmarshal(recOff.Body.Bytes(), &spOff); err != nil {
		t.Fatal(err)
	}
	if spOff.Offset != 1_000_000 {
		t.Fatalf("expected offset clamped to 1_000_000, got %d", spOff.Offset)
	}

	// 2. If-None-Match (304 Not Modified) and Content-Length on HEAD for BOTH torrent download routes.
	wantLen := strconv.Itoa(len(pack.TorrentBytes))
	wantETag := `"` + pack.InfoHashV2 + `"`
	for _, torrentURL := range []string{
		"/api/v1/repos/model/Qwen/HardeningP2/torrent",
		"/api/v1/torrents/" + pack.InfoHashV2 + ".torrent",
	} {
		recHead := httptest.NewRecorder()
		h.ServeHTTP(recHead, httptest.NewRequest(http.MethodHead, torrentURL, nil))
		if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 {
			t.Fatalf("HEAD %s failed: code=%d bodyLen=%d", torrentURL, recHead.Code, recHead.Body.Len())
		}
		if recHead.Header().Get("Content-Length") != wantLen {
			t.Fatalf("HEAD %s Content-Length=%q want %q", torrentURL, recHead.Header().Get("Content-Length"), wantLen)
		}
		if recHead.Header().Get("ETag") != wantETag {
			t.Fatalf("HEAD %s ETag=%q want %q", torrentURL, recHead.Header().Get("ETag"), wantETag)
		}

		req304 := httptest.NewRequest(http.MethodGet, torrentURL, nil)
		req304.Header.Set("If-None-Match", wantETag)
		rec304 := httptest.NewRecorder()
		h.ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
			t.Fatalf("GET %s with matching If-None-Match expected 304 empty body, got code=%d len=%d",
				torrentURL, rec304.Code, rec304.Body.Len())
		}
	}

	// 3. CompleteArchiveJobForWorker HTTP status mapping: 404 (not found), 403 (ownership),
	//    409 (not indexing), and 500 (unexpected persistence I/O error).
	postComplete := func(jobID, workerID, status string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{
			"worker_id": workerID,
			"status":    status,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/archive/jobs/"+jobID+"/complete", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer worker-tok")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Not found -> 404
	if rec := postComplete("nonexistent-job-id", "w1", "completed"); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for nonexistent job, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Submitted (queued, not indexing) -> 409
	job, err := store.SubmitArchiveJob("model", "org/job-status-map", "main", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if rec := postComplete(job.ID, "w1", "completed"); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for queued/non-indexing job, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Claimed by w1, completed by wrong worker w2 -> 403
	claimed, ok := store.ClaimNextArchiveJob("w1")
	if !ok || claimed.ID != job.ID {
		t.Fatalf("expected claim of %s, got %+v", job.ID, claimed)
	}
	if rec := postComplete(job.ID, "w2", "completed"); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for wrong worker ownership, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Persistence I/O error on catalog.json -> 500 Internal Server Error (NOT 404!)
	catPath := filepath.Join(dir, "catalog.json")
	_ = os.Remove(catPath)
	if err := os.MkdirAll(filepath.Join(catPath, "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}
	rec500 := postComplete(job.ID, "w1", "completed")
	if rec500.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on persistence I/O error, got %d (%s)", rec500.Code, rec500.Body.String())
	}
	if !strings.Contains(rec500.Body.String(), "error") {
		t.Fatalf("expected JSON error body on 500, got %s", rec500.Body.String())
	}
}
