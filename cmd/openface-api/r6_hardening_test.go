package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/syndicate"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

// Finding 3: End-to-end 1-segment HF repo support (gpt2, squad) across catalog upsert,
// SEO pages (/models/gpt2, /datasets/squad, rejecting /models/gpt2/extra/too/many),
// /api/v1/repos/.../torrent & /variants (with literal 2-segment disambiguation),
// /api/v1/badge/model/gpt2.svg, /api/v1/preview/model/gpt2, /ws/model/gpt2/..., and probeUpstreamRepo.
func TestR6_SingleSegmentHFReposEndToEnd(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	readmeModel := []byte("# GPT-2 Model Card\n")
	readmeModelSum := sha256.Sum256(readmeModel)
	readmeModelSHA := hex.EncodeToString(readmeModelSum[:])

	readmeDS := []byte("# SQuAD Dataset Card\n")
	readmeDSSum := sha256.Sum256(readmeDS)
	readmeDSSHA := hex.EncodeToString(readmeDSSum[:])

	packGPT2, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "README.md", Size: int64(len(readmeModel)), Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(readmeModel)), nil
		}},
		{RelPath: "config.json", Size: 16, Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader([]byte(`{"arch":"gpt2"}` + "\n"))), nil
		}},
	}, torrentpack.PackOptions{Name: "gpt2@rev1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "gpt2",
		RepoType:       "model",
		Revision:       "rev1",
		Summary:        "Classic 1-segment HF GPT-2 model",
		TotalSizeBytes: packGPT2.TotalBytes,
		PieceLength:    packGPT2.PieceLength,
		InfoHashV1:     packGPT2.InfoHashV1,
		InfoHashV2:     packGPT2.InfoHashV2,
		MagnetURI:      packGPT2.MagnetURI,
		Files: []manifest.FileEntry{
			{Path: "README.md", SizeBytes: int64(len(readmeModel)), SHA256: readmeModelSHA},
			{Path: "config.json", SizeBytes: 16},
		},
	}, packGPT2.TorrentBytes); err != nil {
		t.Fatalf("UpsertManifest(gpt2): %v", err)
	}

	packSquad, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "README.md", Size: int64(len(readmeDS)), Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(readmeDS)), nil
		}},
		{RelPath: "data/train.parquet", Size: 32, Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("P"), 32))), nil
		}},
	}, torrentpack.PackOptions{Name: "squad@rev2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "squad",
		RepoType:       "dataset",
		Revision:       "rev2",
		Summary:        "Classic 1-segment HF SQuAD dataset",
		TotalSizeBytes: packSquad.TotalBytes,
		PieceLength:    packSquad.PieceLength,
		InfoHashV1:     packSquad.InfoHashV1,
		InfoHashV2:     packSquad.InfoHashV2,
		MagnetURI:      packSquad.MagnetURI,
		Files: []manifest.FileEntry{
			{Path: "README.md", SizeBytes: int64(len(readmeDS)), SHA256: readmeDSSHA},
			{Path: "data/train.parquet", SizeBytes: 32},
		},
	}, packSquad.TorrentBytes); err != nil {
		t.Fatalf("UpsertManifest(squad): %v", err)
	}

	// Seed literal 2-segment repos named "legacy/torrent" and "legacy/variants" to verify
	// /api/v1/repos/model/legacy/torrent & /variants resolve the literal 2-segment repos first.
	for _, literalName := range []string{"legacy/torrent", "legacy/variants"} {
		p, err := torrentpack.PackStream([]torrentpack.FileSpec{
			{RelPath: "a.bin", Size: 8, Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader([]byte(literalName[:8]))), nil
			}},
		}, torrentpack.PackOptions{Name: strings.ReplaceAll(literalName, "/", "--") + "@rev1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpsertManifest(manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         literalName,
			RepoType:       "model",
			Revision:       "rev1",
			TotalSizeBytes: p.TotalBytes,
			PieceLength:    p.PieceLength,
			InfoHashV1:     p.InfoHashV1,
			InfoHashV2:     p.InfoHashV2,
			MagnetURI:      p.MagnetURI,
		}, p.TorrentBytes); err != nil {
			t.Fatalf("UpsertManifest(%s): %v", literalName, err)
		}
	}

	webDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte(testSEOIndexTemplate), 0o644); err != nil {
		t.Fatal(err)
	}

	var fetchedPreviewURLs sync.Map
	mockClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			u := req.URL.String()
			fetchedPreviewURLs.Store(u, true)
			switch u {
			case "https://huggingface.co/gpt2/resolve/rev1/README.md":
				return &http.Response{StatusCode: http.StatusOK, ContentLength: int64(len(readmeModel)), Body: io.NopCloser(bytes.NewReader(readmeModel))}, nil
			case "https://huggingface.co/datasets/squad/resolve/rev2/README.md":
				return &http.Response{StatusCode: http.StatusOK, ContentLength: int64(len(readmeDS)), Body: io.NopCloser(bytes.NewReader(readmeDS))}, nil
			case "https://huggingface.co/api/models/gpt2?expand[]=sha&expand[]=gated":
				body := `{"sha":"1111111111111111111111111111111111111111","gated":false}`
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			case "https://huggingface.co/api/datasets/squad?expand[]=sha&expand[]=gated":
				body := `{"sha":"2222222222222222222222222222222222222222","gated":false}`
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("not found: " + u))}, nil
			}
		}),
	}

	h := buildRouter(store, webDir, apiConfig{
		publicURL:         "https://openface.co",
		upstreamHF:        "https://huggingface.co",
		previewHTTPClient: mockClient,
	})

	// 1. SEO pages: /models/gpt2 & /datasets/squad -> 200 OK; /models/gpt2/extra/too/many -> 404 plain.
	recSEO := httptest.NewRecorder()
	h.ServeHTTP(recSEO, httptest.NewRequest(http.MethodGet, "/models/gpt2", nil))
	if recSEO.Code != http.StatusOK || !strings.Contains(recSEO.Body.String(), `<link rel="canonical" href="https://openface.co/models/gpt2" />`) {
		t.Fatalf("/models/gpt2 failed: code=%d body=%s", recSEO.Code, recSEO.Body.String())
	}
	recSEODS := httptest.NewRecorder()
	h.ServeHTTP(recSEODS, httptest.NewRequest(http.MethodGet, "/datasets/squad", nil))
	if recSEODS.Code != http.StatusOK || !strings.Contains(recSEODS.Body.String(), `<link rel="canonical" href="https://openface.co/datasets/squad" />`) {
		t.Fatalf("/datasets/squad failed: code=%d", recSEODS.Code)
	}
	recExtra := httptest.NewRecorder()
	h.ServeHTTP(recExtra, httptest.NewRequest(http.MethodGet, "/models/gpt2/extra/too/many", nil))
	if recExtra.Code != http.StatusNotFound || strings.Contains(recExtra.Body.String(), `<div id="app"></div>`) {
		t.Fatalf("/models/gpt2/extra/too/many must return plain 404, got code=%d", recExtra.Code)
	}

	// 2. /api/v1/repos/model/gpt2/torrent -> 200 .torrent; literal legacy/torrent -> 200 JSON metadata!
	recTor := httptest.NewRecorder()
	h.ServeHTTP(recTor, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/gpt2/torrent", nil))
	if recTor.Code != http.StatusOK || recTor.Header().Get("Content-Type") != "application/x-bittorrent" || !bytes.Equal(recTor.Body.Bytes(), packGPT2.TorrentBytes) {
		t.Fatalf("/api/v1/repos/model/gpt2/torrent failed: code=%d ct=%q len=%d", recTor.Code, recTor.Header().Get("Content-Type"), recTor.Body.Len())
	}
	recLitTor := httptest.NewRecorder()
	h.ServeHTTP(recLitTor, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/legacy/torrent", nil))
	if recLitTor.Code != http.StatusOK || !strings.Contains(recLitTor.Header().Get("Content-Type"), "application/json") || !strings.Contains(recLitTor.Body.String(), `"legacy/torrent"`) {
		t.Fatalf("literal 2-segment legacy/torrent should return repo JSON, got code=%d ct=%q body=%s", recLitTor.Code, recLitTor.Header().Get("Content-Type"), recLitTor.Body.String())
	}

	// 3. /api/v1/repos/model/gpt2/variants -> 200 variants JSON; literal legacy/variants -> 200 repo JSON!
	recVar := httptest.NewRecorder()
	h.ServeHTTP(recVar, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/gpt2/variants", nil))
	if recVar.Code != http.StatusOK || !strings.Contains(recVar.Body.String(), `"repo_id":"gpt2"`) {
		t.Fatalf("/api/v1/repos/model/gpt2/variants failed: code=%d body=%s", recVar.Code, recVar.Body.String())
	}
	recLitVar := httptest.NewRecorder()
	h.ServeHTTP(recLitVar, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/legacy/variants", nil))
	if recLitVar.Code != http.StatusOK || !strings.Contains(recLitVar.Body.String(), `"legacy/variants"`) || strings.Contains(recLitVar.Body.String(), `"variants":[`) {
		t.Fatalf("literal 2-segment legacy/variants should return repo JSON, got code=%d body=%s", recLitVar.Code, recLitVar.Body.String())
	}

	// 4. /api/v1/badge/model/gpt2.svg & /api/v1/badge/datasets/squad.svg -> 200 SVG.
	for _, bp := range []string{"/api/v1/badge/model/gpt2.svg", "/api/v1/badge/datasets/squad.svg"} {
		recBadge := httptest.NewRecorder()
		h.ServeHTTP(recBadge, httptest.NewRequest(http.MethodGet, bp, nil))
		if recBadge.Code != http.StatusOK || !strings.Contains(recBadge.Body.String(), "Verified") {
			t.Fatalf("%s failed: code=%d body=%s", bp, recBadge.Code, recBadge.Body.String())
		}
	}

	// 5. /api/v1/preview/model/gpt2?path=README.md & /api/v1/preview/dataset/squad?path=README.md -> 200 verified text.
	recPrevM := httptest.NewRecorder()
	h.ServeHTTP(recPrevM, httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/gpt2?path=README.md", nil))
	if recPrevM.Code != http.StatusOK || !bytes.Equal(recPrevM.Body.Bytes(), readmeModel) {
		t.Fatalf("preview model/gpt2 failed: code=%d body=%q", recPrevM.Code, recPrevM.Body.String())
	}
	recPrevD := httptest.NewRecorder()
	h.ServeHTTP(recPrevD, httptest.NewRequest(http.MethodGet, "/api/v1/preview/dataset/squad?path=README.md", nil))
	if recPrevD.Code != http.StatusOK || !bytes.Equal(recPrevD.Body.Bytes(), readmeDS) {
		t.Fatalf("preview dataset/squad failed: code=%d body=%q", recPrevD.Code, recPrevD.Body.String())
	}

	// 6. /ws/ 1-segment redirect (top-level file, nested file, dataset file) + BEP-47 .pad/ synthesis!
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/ws/model/gpt2/rev1/gpt2@rev1/config.json", "https://huggingface.co/gpt2/resolve/rev1/config.json"},
		{"/ws/model/gpt2/rev1/gpt2@rev1/sub/config.json", "https://huggingface.co/gpt2/resolve/rev1/sub/config.json"},
		{"/ws/dataset/squad/rev2/squad@rev2/data/train.parquet", "https://huggingface.co/datasets/squad/resolve/rev2/data/train.parquet"},
	} {
		recWS := httptest.NewRecorder()
		h.ServeHTTP(recWS, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if recWS.Code != http.StatusFound || recWS.Header().Get("Location") != tc.want {
			t.Fatalf("GET %s: got code=%d loc=%q, want 302 %q", tc.path, recWS.Code, recWS.Header().Get("Location"), tc.want)
		}
	}
	recPad := httptest.NewRecorder()
	h.ServeHTTP(recPad, httptest.NewRequest(http.MethodGet, "/ws/model/gpt2/rev1/gpt2@rev1/.pad/1024", nil))
	if recPad.Code != http.StatusOK || recPad.Body.Len() != 1024 || !bytes.Equal(recPad.Body.Bytes(), make([]byte, 1024)) {
		t.Fatalf("1-segment /ws/ .pad/1024 failed: code=%d len=%d", recPad.Code, recPad.Body.Len())
	}

	// 7. probeUpstreamRepo works for 1-segment model and dataset repos.
	stM, revM, _, err := probeUpstreamRepo(context.Background(), mockClient, "https://huggingface.co", "model", "gpt2")
	if err != nil || stM != catalog.UpstreamAlive || revM != "1111111111111111111111111111111111111111" {
		t.Fatalf("probeUpstreamRepo(gpt2) failed: st=%q rev=%q err=%v", stM, revM, err)
	}
	stD, revD, _, err := probeUpstreamRepo(context.Background(), mockClient, "https://huggingface.co", "dataset", "squad")
	if err != nil || stD != catalog.UpstreamAlive || revD != "2222222222222222222222222222222222222222" {
		t.Fatalf("probeUpstreamRepo(squad) failed: st=%q rev=%q err=%v", stD, revD, err)
	}
}

// Finding 4: Filtered GET /api/v1/nostr/events?since=...&limit=... cache hit reuse,
// singleflight deduplication, 8 MiB (and custom) byte budget enforcement, LRU bound, and limit clamping.
func TestR6_NostrFilteredQueryCacheSingleflightAndByteBudget(t *testing.T) {
	_, nostrPub, err := syndicate.GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	catStore, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	st := &nostrEventStore{
		events:     make(map[string]*syndicate.NostrEvent, maxNostrEventsQueryLimit+30),
		witnessSeq: make(map[string]int64),
	}
	for i := 0; i < maxNostrEventsQueryLimit+30; i++ {
		ih2 := fmt.Sprintf("%064x", i+1)
		st.events[ih2] = &syndicate.NostrEvent{
			ID:        fmt.Sprintf("%064x", i+10000),
			PubKey:    nostrPub,
			CreatedAt: int64(1700000000 + i),
			Kind:      syndicate.KindTorrent,
			Tags:      [][]string{{"t", "openface"}},
			Content:   strings.Repeat("M", 200),
			Sig:       strings.Repeat("0", 128),
		}
	}

	if maxNostrEventsQueryLimit != 500 {
		t.Fatalf("expected maxNostrEventsQueryLimit == 500, got %d", maxNostrEventsQueryLimit)
	}
	if maxNostrFilteredResponseBytes != 8<<20 {
		t.Fatalf("expected maxNostrFilteredResponseBytes == 8 MiB, got %d", maxNostrFilteredResponseBytes)
	}

	// 1. Singleflight deduplication + cached gzip/ETag reuse across 16 concurrent callers.
	gate := make(chan struct{})
	var hookEntered atomic.Int32
	st.filteredBuildHook = func() {
		if hookEntered.Add(1) == 1 {
			<-gate
		}
	}

	h := buildRouter(catStore, "", apiConfig{nostrStore: st, upstreamHF: "https://huggingface.co"})

	const callers = 16
	var wg sync.WaitGroup
	etags := make([]string, callers)
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/nostr/events?since=1700000010&limit=15", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			req.RemoteAddr = fmt.Sprintf("198.51.100.%d:1234", idx+1)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				errs <- fmt.Errorf("caller %d status=%d body=%s", idx, rec.Code, rec.Body.String())
				return
			}
			if rec.Header().Get("Content-Encoding") != "gzip" {
				errs <- fmt.Errorf("caller %d missing gzip encoding", idx)
				return
			}
			gzr, gerr := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
			if gerr != nil {
				errs <- gerr
				return
			}
			raw, rerr := io.ReadAll(gzr)
			_ = gzr.Close()
			if rerr != nil {
				errs <- rerr
				return
			}
			var decoded []syndicate.NostrEvent
			if jerr := json.Unmarshal(raw, &decoded); jerr != nil || len(decoded) != 15 {
				errs <- fmt.Errorf("caller %d decoded=%d err=%v", idx, len(decoded), jerr)
				return
			}
			etags[idx] = rec.Header().Get("ETag")
		}(i)
	}
	time.Sleep(25 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if builds := st.filteredBuildCount.Load(); builds != 1 {
		t.Fatalf("expected singleflight to coalesce %d concurrent filtered queries into 1 build, got %d", callers, builds)
	}
	for i := 1; i < callers; i++ {
		if etags[i] == "" || etags[i] != etags[0] {
			t.Fatalf("mismatched ETags across concurrent callers: %q vs %q", etags[0], etags[i])
		}
	}

	// Repeat the exact same query -> cache hit, build count remains 1!
	st.filteredBuildHook = nil
	recHit := httptest.NewRecorder()
	reqHit := httptest.NewRequest(http.MethodGet, "/api/v1/nostr/events?since=1700000010&limit=15", nil)
	reqHit.RemoteAddr = "203.0.113.50:1234"
	h.ServeHTTP(recHit, reqHit)
	if recHit.Code != http.StatusOK || recHit.Header().Get("ETag") != etags[0] || st.filteredBuildCount.Load() != 1 {
		t.Fatalf("expected LRU cache hit (code=%d builds=%d)", recHit.Code, st.filteredBuildCount.Load())
	}

	// 2. Limit clamping: ?limit=501 -> 400; ?since=1 without limit -> capped at 500.
	recBadLim := httptest.NewRecorder()
	reqBadLim := httptest.NewRequest(http.MethodGet, "/api/v1/nostr/events?limit=501", nil)
	reqBadLim.RemoteAddr = "203.0.113.51:1234"
	h.ServeHTTP(recBadLim, reqBadLim)
	if recBadLim.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for ?limit=501, got %d", recBadLim.Code)
	}

	// 3. Hard byte budget enforcement: cap serialized JSON strictly <= filteredMaxBytes.
	budgetStore := &nostrEventStore{
		events:           make(map[string]*syndicate.NostrEvent, 20),
		witnessSeq:       make(map[string]int64),
		filteredMaxBytes: 4096, // 4 KiB budget for fast deterministic test
	}
	for i := 0; i < 20; i++ {
		ih2 := fmt.Sprintf("%064x", i+1)
		budgetStore.events[ih2] = &syndicate.NostrEvent{
			ID:        fmt.Sprintf("%064x", i+500),
			PubKey:    nostrPub,
			CreatedAt: int64(1700000000 + i),
			Kind:      syndicate.KindTorrent,
			Tags:      [][]string{{"t", "openface"}},
			Content:   strings.Repeat("B", 1024),
			Sig:       strings.Repeat("0", 128),
		}
	}
	rawBudget, gzBudget, etagBudget := budgetStore.SnapshotFilteredJSONEncoded(1, 20)
	if len(rawBudget) > 4096 || len(gzBudget) == 0 || etagBudget == "" {
		t.Fatalf("byte budget violated: len=%d gz=%d etag=%q", len(rawBudget), len(gzBudget), etagBudget)
	}
	var budgetEvents []syndicate.NostrEvent
	if err := json.Unmarshal(rawBudget, &budgetEvents); err != nil {
		t.Fatalf("byte-budgeted JSON is not valid JSON: %v", err)
	}
	if len(budgetEvents) == 0 || len(budgetEvents) >= 20 {
		t.Fatalf("expected byte budget to fit 1..19 events cleanly, got %d (rawBytes=%d)", len(budgetEvents), len(rawBudget))
	}

	// 4. Bounded LRU eviction: querying > 64 distinct keys keeps map size <= maxNostrFilteredCacheEntries.
	for i := 1; i <= maxNostrFilteredCacheEntries+20; i++ {
		budgetStore.SnapshotFilteredJSONEncoded(int64(i), 10)
	}
	budgetStore.filteredMu.Lock()
	lruSize := len(budgetStore.filteredItems)
	budgetStore.filteredMu.Unlock()
	if lruSize > maxNostrFilteredCacheEntries {
		t.Fatalf("LRU cache grew past cap %d: got %d", maxNostrFilteredCacheEntries, lruSize)
	}
}

// Finding 5 (feeds layer): RSS and JSON Feed strip unsafe tr/ws/as params from Manifest.MagnetURI
// and Manifest.Trackers even if present in legacy catalog entries.
func TestR6_FeedsStripSSRFMagnetParams(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "model.safetensors", Size: 16, Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("F"), 16))), nil
		}},
	}, torrentpack.PackOptions{Name: "Qwen--FeedSSRF@rev1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/FeedSSRF",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
	}, pack.TorrentBytes); err != nil {
		t.Fatal(err)
	}

	// Simulate a legacy entry carrying unsafe ws/tr params inside MagnetURI by verifying safeFeedMagnetURI
	// directly and via buildFeedXML / buildJSONFeed.
	e, ok := store.Get("model", "Qwen/FeedSSRF")
	if !ok {
		t.Fatal("missing entry")
	}
	poisoned := *e
	poisoned.Manifest.MagnetURI = "magnet:?xt=urn:btmh:1220" + pack.InfoHashV2 +
		"&ws=http://169.254.169.254/latest/meta-data/" +
		"&as=https://127.0.0.1/ws/" +
		"&tr=http://127.0.0.1:6379/" +
		"&tr=udp://tracker.openface.co:6969/announce" +
		"&ws=https://openface.co/ws/model/Qwen/FeedSSRF/rev1/"
	poisoned.Manifest.Trackers = []string{"http://127.0.0.1:6379/", "udp://evil.onion:6969/announce"}
	poisoned.Manifest.WebSeeds = []string{"http://169.254.169.254/meta", "http://.onion/ws/"}

	page := catalog.SearchPage{Total: 1, Items: []*catalog.Entry{&poisoned}}
	rssBytes, err := buildFeedXML(page, "https://openface.co", "/api/v1/rss", 0)
	if err != nil {
		t.Fatalf("buildFeedXML: %v", err)
	}
	jsonBytes, err := buildJSONFeed(page, "https://openface.co", "/api/v1/feed.json")
	if err != nil {
		t.Fatalf("buildJSONFeed: %v", err)
	}
	for name, body := range map[string]string{"rss": string(rssBytes), "jsonfeed": string(jsonBytes)} {
		for _, forbidden := range []string{"169.254.169.254", "127.0.0.1", "6379", ".onion"} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("SECURITY: %s leaked unsafe magnet param %q:\n%s", name, forbidden, body)
			}
		}
		if !strings.Contains(body, "tracker.openface.co") || !strings.Contains(body, "openface.co%2Fws%2Fmodel") {
			t.Fatalf("%s did not preserve safe tracker/webseed:\n%s", name, body)
		}
	}
}

// Finding 7: Multi-header X-Forwarded-For and X-Forwarded-Proto rightmost extraction
// (last header scanned right-to-left so a client-forged first header cannot shadow proxy headers).
func TestR6_MultiHeaderXForwardedRightmostExtraction(t *testing.T) {
	_, trustedNet, err := net.ParseCIDR("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	cfg := apiConfig{
		trustProxy:        true,
		trustedProxyCIDRs: []*net.IPNet{trustedNet},
	}

	// 1. Multiple X-Forwarded-For headers: proxy appended second header line.
	req1 := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req1.RemoteAddr = "10.0.0.5:44321"
	req1.Header.Add("X-Forwarded-For", "1.2.3.4")
	req1.Header.Add("X-Forwarded-For", "198.51.100.42")
	if got := clientIP(req1, cfg); got != "198.51.100.42" {
		t.Fatalf("SECURITY: clientIP chose forged first XFF header %q instead of proxy-appended second header 198.51.100.42", got)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req2.RemoteAddr = "10.0.0.5:44321"
	req2.Header.Add("X-Forwarded-For", "1.1.1.1, 2.2.2.2")
	req2.Header.Add("X-Forwarded-For", "3.3.3.3, 203.0.113.99")
	if got := clientIP(req2, cfg); got != "203.0.113.99" {
		t.Fatalf("SECURITY: clientIP got %q, want rightmost IP 203.0.113.99 from last XFF header", got)
	}

	// 2. Multiple X-Forwarded-Proto headers: proxy appended second header line.
	reqProtoHTTPS := httptest.NewRequest(http.MethodGet, "/api/v1/rss", nil)
	reqProtoHTTPS.RemoteAddr = "10.0.0.5:44321"
	reqProtoHTTPS.Header.Add("X-Forwarded-Proto", "http")
	reqProtoHTTPS.Header.Add("X-Forwarded-Proto", "https")
	if got := feedBaseScheme(reqProtoHTTPS, "mirror.example.org", cfg); got != "https" {
		t.Fatalf("SECURITY: feedBaseScheme got %q, want https from last X-Forwarded-Proto header", got)
	}

	reqProtoHTTP := httptest.NewRequest(http.MethodGet, "/api/v1/rss", nil)
	reqProtoHTTP.RemoteAddr = "10.0.0.5:44321"
	reqProtoHTTP.Header.Add("X-Forwarded-Proto", "https")
	reqProtoHTTP.Header.Add("X-Forwarded-Proto", "https, http")
	if got := feedBaseScheme(reqProtoHTTP, "mirror.example.org", cfg); got != "http" {
		t.Fatalf("SECURITY: feedBaseScheme got %q, want http from rightmost value of last X-Forwarded-Proto header", got)
	}
}

// Finding 8 (feeds layer): Huge comma-flood ?org= parameter bounded without massive slice allocation.
func TestR6_FeedOrgFilterUnboundedCommaResilience(t *testing.T) {
	huge := strings.Repeat(",", 200_000) + "Qwen,Meta"
	if got := parseFeedOrgsCSV(huge); got != "" {
		t.Fatalf("expected huge comma flood to stop before trailing orgs, got %q", got)
	}

	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/rss?org="+strings.Repeat(",", 10_000), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for comma-flood ?org= on /api/v1/rss, got %d", rec.Code)
	}
}

// Finding 9 (singleflight defer cleanup): a panic during cache build cleans up inflight
// and closes call.done so waiting goroutines and subsequent callers never deadlock.
func TestR6_SingleflightPanicCleanupDoesNotDeadlock(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fs := newFeedService(store, apiConfig{upstreamHF: "https://huggingface.co"})
	key := feedCacheKey{catalogVer: 1, kind: "rss", scheme: "https", host: "openface.co"}

	panicked := false
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		_, _ = fs.getOrBuildFeed(key, 1, func() (feedCacheValue, error) {
			panic("simulated builder panic")
		})
	}()
	if !panicked {
		t.Fatal("expected simulated panic to propagate")
	}

	// Inflight map must be clean and a follow-up call MUST succeed without deadlocking!
	done := make(chan struct{})
	var got feedCacheValue
	var gotErr error
	go func() {
		got, gotErr = fs.getOrBuildFeed(key, 1, func() (feedCacheValue, error) {
			return feedCacheValue{body: []byte("ok"), etag: `"ok"`, hbVer: 1, builtAt: time.Now()}, nil
		})
		close(done)
	}()
	select {
	case <-done:
		if gotErr != nil || string(got.body) != "ok" {
			t.Fatalf("follow-up getOrBuildFeed failed: val=%+v err=%v", got, gotErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DEADLOCK: singleflight inflight entry leaked after panic")
	}
}
