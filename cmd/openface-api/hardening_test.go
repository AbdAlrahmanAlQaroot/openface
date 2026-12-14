package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
