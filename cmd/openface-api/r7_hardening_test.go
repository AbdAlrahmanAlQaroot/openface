package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
	"github.com/openface-ai/openface/pkg/syndicate"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func makeR7APIPack(t *testing.T, name string, payload byte) *torrentpack.PackResult {
	t.Helper()
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "model.safetensors",
			Size:    16,
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte{payload}, 16))), nil
			},
		},
	}, torrentpack.PackOptions{Name: name})
	if err != nil {
		t.Fatalf("PackStream(%s): %v", name, err)
	}
	return pack
}

func makeSignedR7NostrEvent(t *testing.T, privHex string, ih2 string, createdAt int64) *syndicate.NostrEvent {
	t.Helper()
	ev := &syndicate.NostrEvent{
		CreatedAt: createdAt,
		Kind:      syndicate.KindTorrent,
		Tags: [][]string{
			{"x", ih2[:40]},
			{"btmh", "1220" + ih2},
			{"title", "OpenFace Test Archive"},
			{"t", "openface"},
		},
		Content: "OpenFace verified archive test event",
	}
	if err := syndicate.SignEvent(ev, privHex); err != nil {
		t.Fatalf("SignEvent: %v", err)
	}
	return ev
}

// [P1-3] /api/v1/repos/dataset/squad/variants returns non-empty family & variants for 1-segment datasets.
func TestR7_SingleSegmentDatasetSquadVariantsAPI(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, ds := range []struct {
		id   string
		fill byte
	}{
		{"squad", '1'},
		{"squad-hf", '2'},
	} {
		pack := makeR7APIPack(t, ds.id+"@rev1", ds.fill)
		if _, err := store.UpsertManifest(manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         ds.id,
			RepoType:       "dataset",
			Revision:       "rev1",
			TotalSizeBytes: pack.TotalBytes,
			PieceLength:    pack.PieceLength,
			InfoHashV1:     pack.InfoHashV1,
			InfoHashV2:     pack.InfoHashV2,
			MagnetURI:      pack.MagnetURI,
		}, pack.TorrentBytes); err != nil {
			t.Fatal(err)
		}
	}

	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/repos/dataset/squad/variants", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/repos/dataset/squad/variants: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		RepoID   string                   `json:"repo_id"`
		RepoType string                   `json:"repo_type"`
		Family   string                   `json:"family"`
		Count    int                      `json:"count"`
		Variants []catalog.VariantSummary `json:"variants"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.RepoID != "squad" || resp.RepoType != "dataset" || resp.Family != "squad" || resp.Count != 1 || len(resp.Variants) != 1 || resp.Variants[0].RepoID != "squad-hf" {
		t.Fatalf("unexpected /api/v1/repos/dataset/squad/variants response: %+v", resp)
	}
}

// [P1-5] In-memory nostrEventStore (path == "") increments saveSeq unconditionally on dirty
// UpsertBatch and ImportBatch so SnapshotFilteredJSONEncoded invalidates immediately.
func TestR7_NostrInMemoryStoreInvalidatesFilteredCache(t *testing.T) {
	privHex, pubHex, err := syndicate.GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	st, err := newNostrEventStore("", pubHex, nil) // path == ""
	if err != nil {
		t.Fatal(err)
	}
	if st.path != "" {
		t.Fatalf("expected empty path for in-memory store, got %q", st.path)
	}

	// 1. Prime filtered cache while empty.
	raw0, _, etag0 := st.SnapshotFilteredJSONEncoded(0, 10)
	if string(raw0) != "[]" {
		t.Fatalf("expected empty filtered snapshot, got %s", string(raw0))
	}

	// 2. UpsertBatch must increment saveSeq and invalidate filtered cache immediately.
	ev1 := makeSignedR7NostrEvent(t, privHex, strings.Repeat("1", 64), 1700000100)
	if _, code, err := st.UpsertBatch([]*syndicate.NostrEvent{ev1}, true); err != nil || code != http.StatusCreated {
		t.Fatalf("UpsertBatch failed: code=%d err=%v", code, err)
	}
	raw1, _, etag1 := st.SnapshotFilteredJSONEncoded(0, 10)
	var decoded1 []syndicate.NostrEvent
	if err := json.Unmarshal(raw1, &decoded1); err != nil {
		t.Fatal(err)
	}
	if len(decoded1) != 1 || decoded1[0].ID != ev1.ID || etag1 == etag0 {
		t.Fatalf("BUG: in-memory filtered cache returned stale data after UpsertBatch: len=%d etag0=%q etag1=%q", len(decoded1), etag0, etag1)
	}

	// 3. ImportBatch must also increment saveSeq and invalidate filtered cache immediately.
	ev2 := makeSignedR7NostrEvent(t, privHex, strings.Repeat("2", 64), 1700000200)
	if n, err := st.ImportBatch([]*syndicate.NostrEvent{ev2}, true); err != nil || n != 1 {
		t.Fatalf("ImportBatch failed: n=%d err=%v", n, err)
	}
	raw2, _, etag2 := st.SnapshotFilteredJSONEncoded(0, 10)
	var decoded2 []syndicate.NostrEvent
	if err := json.Unmarshal(raw2, &decoded2); err != nil {
		t.Fatal(err)
	}
	if len(decoded2) != 2 || etag2 == etag1 {
		t.Fatalf("BUG: in-memory filtered cache returned stale data after ImportBatch: len=%d etag1=%q etag2=%q", len(decoded2), etag1, etag2)
	}
}

// [P1-6] clientIP multi-hop trusted proxy traversal, fail-closed on unparseable XFF token,
// ip:port token stripping (preserving bare IPv6), and rightmost CF-Connecting-IP extraction.
func TestR7_ClientIPMultiHopFailClosedAndMultiHeaderCF(t *testing.T) {
	_, net10, err := net.ParseCIDR("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	cfg := apiConfig{
		trustProxy:        true,
		trustedProxyCIDRs: []*net.IPNet{net10},
		trustCloudflare:   true,
	}

	// 1. 2-tier trusted proxy chain (10.0.0.10 -> 10.0.0.20): skip 10.0.0.10, take rightmost untrusted 198.51.100.42.
	req2Tier := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req2Tier.RemoteAddr = "10.0.0.20:54321"
	req2Tier.Header.Set("X-Forwarded-For", "1.1.1.1, 198.51.100.42, 10.0.0.10")
	if got := clientIP(req2Tier, cfg); got != "198.51.100.42" {
		t.Fatalf("2-tier proxy chain: got %q, want 198.51.100.42", got)
	}

	// Multi-header 2-tier chain: Header 1 has client, Header 2 has intermediate trusted proxy.
	req2TierMulti := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req2TierMulti.RemoteAddr = "10.0.0.20:54321"
	req2TierMulti.Header.Add("X-Forwarded-For", "1.1.1.1, 198.51.100.42")
	req2TierMulti.Header.Add("X-Forwarded-For", "10.0.0.10")
	if got := clientIP(req2TierMulti, cfg); got != "198.51.100.42" {
		t.Fatalf("multi-header 2-tier proxy chain: got %q, want 198.51.100.42", got)
	}

	// 2. Unparseable rightmost XFF token ("forged, unknown") MUST stop immediately and fail closed to remoteHost!
	reqUnknown := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	reqUnknown.RemoteAddr = "10.0.0.20:54321"
	reqUnknown.Header.Set("X-Forwarded-For", "1.2.3.4, unknown")
	if got := clientIP(reqUnknown, cfg); got != "10.0.0.20" {
		t.Fatalf("SECURITY: unparseable rightmost XFF token must fail closed to remoteHost 10.0.0.20, got %q", got)
	}

	// Trusted proxy followed by unparseable token MUST also fail closed to remoteHost (never reach forged 1.2.3.4)!
	reqProxyUnknown := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	reqProxyUnknown.RemoteAddr = "10.0.0.20:54321"
	reqProxyUnknown.Header.Set("X-Forwarded-For", "1.2.3.4, unknown, 10.0.0.10")
	if got := clientIP(reqProxyUnknown, cfg); got != "10.0.0.20" {
		t.Fatalf("SECURITY: trusted proxy + unparseable XFF token must fail closed to remoteHost 10.0.0.20, got %q", got)
	}

	// 3. ip:port stripping on IPv4 & bracketed IPv6, while preserving bare IPv6 literals!
	reqPort := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	reqPort.RemoteAddr = "10.0.0.20:443"
	reqPort.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.77:54321, 10.0.0.10:8080")
	if got := clientIP(reqPort, cfg); got != "203.0.113.77" {
		t.Fatalf("ip:port stripping: got %q, want 203.0.113.77", got)
	}

	reqV6Bare := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	reqV6Bare.RemoteAddr = "10.0.0.20:443"
	reqV6Bare.Header.Set("X-Forwarded-For", "1.1.1.1, 2001:db8::1, 10.0.0.10")
	if got := clientIP(reqV6Bare, cfg); got != "2001:db8::1" {
		t.Fatalf("bare IPv6 preservation: got %q, want 2001:db8::1", got)
	}

	reqV6Port := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	reqV6Port.RemoteAddr = "10.0.0.20:443"
	reqV6Port.Header.Set("X-Forwarded-For", "1.1.1.1, [2001:db8::2]:44321, 10.0.0.10")
	if got := clientIP(reqV6Port, cfg); got != "2001:db8::2" {
		t.Fatalf("bracketed IPv6:port stripping: got %q, want 2001:db8::2", got)
	}

	// 4. All hops inside trustedProxyCIDRs falls back cleanly to leftmost trusted hop.
	reqAllTrusted := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	reqAllTrusted.RemoteAddr = "10.0.0.20:443"
	reqAllTrusted.Header.Set("X-Forwarded-For", "10.0.0.5, 10.0.0.10")
	if got := clientIP(reqAllTrusted, cfg); got != "10.0.0.5" {
		t.Fatalf("all-trusted XFF chain: got %q, want 10.0.0.5", got)
	}

	// 5. Multi-header CF-Connecting-IP: rightmost non-empty header wins (forged first header ignored);
	//    unparseable rightmost header fails closed to Cloudflare edge directPeer (never falls back to forged first).
	reqCFMulti := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	reqCFMulti.RemoteAddr = "10.0.0.20:443"
	reqCFMulti.Header.Set("X-Forwarded-For", "172.70.114.12, 10.0.0.10") // Cloudflare edge behind 2-tier proxy
	reqCFMulti.Header.Add("CF-Connecting-IP", "1.2.3.4")                 // forged first header
	reqCFMulti.Header.Add("CF-Connecting-IP", "203.0.113.88")            // Cloudflare-appended rightmost header
	if got := clientIP(reqCFMulti, cfg); got != "203.0.113.88" {
		t.Fatalf("SECURITY: multi-header CF-Connecting-IP chose %q instead of rightmost 203.0.113.88", got)
	}

	reqCFBadRight := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	reqCFBadRight.RemoteAddr = "10.0.0.20:443"
	reqCFBadRight.Header.Set("X-Forwarded-For", "172.70.114.12, 10.0.0.10")
	reqCFBadRight.Header.Add("CF-Connecting-IP", "1.2.3.4")
	reqCFBadRight.Header.Add("CF-Connecting-IP", "not-an-ip")
	if got := clientIP(reqCFBadRight, cfg); got != "172.70.114.12" {
		t.Fatalf("SECURITY: invalid rightmost CF-Connecting-IP must fail closed to directPeer 172.70.114.12, got %q", got)
	}
}

// [P2-1] Monotonic high-water marks prevent slow older singleflight completions from evicting
// newer-version cache entries in both nostrEventStore and seoService.
func TestR7_MonotonicCacheHighWaterMarksNostrAndSEO(t *testing.T) {
	// Part 1: nostrEventStore filteredMaxSeq
	privHex, pubHex, err := syndicate.GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	st, err := newNostrEventStore("", pubHex, nil)
	if err != nil {
		t.Fatal(err)
	}
	ev1 := makeSignedR7NostrEvent(t, privHex, strings.Repeat("a", 64), 1700001000)
	if _, _, err := st.UpsertBatch([]*syndicate.NostrEvent{ev1}, true); err != nil {
		t.Fatal(err)
	} // saveSeq == 1

	seq1Entered := make(chan struct{})
	seq1Release := make(chan struct{})
	st.filteredPostBuildHook = func(seq uint64) {
		if seq == 1 {
			close(seq1Entered)
			<-seq1Release
		}
	}

	var (
		wg       sync.WaitGroup
		slowRaw  []byte
		slowETag string
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		slowRaw, _, slowETag = st.SnapshotFilteredJSONEncoded(0, 10)
	}()

	select {
	case <-seq1Entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow seq=1 filtered build")
	}

	// Mutate store -> saveSeq == 2, build and populate cache for seq=2.
	ev2 := makeSignedR7NostrEvent(t, privHex, strings.Repeat("b", 64), 1700002000)
	if _, _, err := st.UpsertBatch([]*syndicate.NostrEvent{ev2}, true); err != nil {
		t.Fatal(err)
	}
	fastRaw, _, fastETag := st.SnapshotFilteredJSONEncoded(0, 10)
	if fastETag == "" || !strings.Contains(string(fastRaw), ev2.ID) {
		t.Fatalf("expected seq=2 build to include ev2, got %s", string(fastRaw))
	}

	// Now release slow seq=1 completion: it MUST return its seq=1 result without evicting seq=2!
	close(seq1Release)
	wg.Wait()
	if slowETag == "" || strings.Contains(string(slowRaw), ev2.ID) || !strings.Contains(string(slowRaw), ev1.ID) {
		t.Fatalf("unexpected slow seq=1 returned payload: %s", string(slowRaw))
	}

	buildsBefore := st.filteredBuildCount.Load()
	st.filteredMu.Lock()
	maxSeq := st.filteredMaxSeq
	_, hasSeq2 := st.filteredItems[nostrFilteredCacheKey{saveSeq: 2, since: 0, limit: 10}]
	_, hasSeq1 := st.filteredItems[nostrFilteredCacheKey{saveSeq: 1, since: 0, limit: 10}]
	st.filteredMu.Unlock()
	if maxSeq != 2 || !hasSeq2 || hasSeq1 {
		t.Fatalf("BUG: slow seq=1 evicted newer seq=2 cache entry! maxSeq=%d hasSeq2=%v hasSeq1=%v", maxSeq, hasSeq2, hasSeq1)
	}
	// Follow-up query at seq=2 MUST be a cache hit (zero extra builds)!
	_, _, hitETag := st.SnapshotFilteredJSONEncoded(0, 10)
	if hitETag != fastETag || st.filteredBuildCount.Load() != buildsBefore {
		t.Fatalf("expected seq=2 cache hit after slow seq=1 completion: etag=%q builds=%d->%d", hitETag, buildsBefore, st.filteredBuildCount.Load())
	}

	// Part 2: seoService mapMaxVer
	catStore, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	seo := newSEOService(catStore, "", apiConfig{publicURL: "https://openface.co"})
	key1 := sitemapCacheKey{catalogVer: 1, scheme: "https", host: "openface.co"}
	key2 := sitemapCacheKey{catalogVer: 2, scheme: "https", host: "openface.co"}

	ver1Entered := make(chan struct{})
	ver1Release := make(chan struct{})
	seo.mapBuildHook = func(ver uint64) {
		if ver == 1 {
			close(ver1Entered)
			<-ver1Release
		}
	}

	var (
		slowMap    *sitemapCacheEntry
		slowMapErr error
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		slowMap, slowMapErr = seo.getOrBuildSitemap(key1, "https://openface.co")
	}()

	select {
	case <-ver1Entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow catalogVer=1 sitemap build")
	}

	fastMap, err := seo.getOrBuildSitemap(key2, "https://openface.co")
	if err != nil || fastMap == nil {
		t.Fatalf("fast catalogVer=2 sitemap build failed: %v", err)
	}

	close(ver1Release)
	wg.Wait()
	if slowMapErr != nil || slowMap == nil {
		t.Fatalf("slow catalogVer=1 sitemap build failed: %v", slowMapErr)
	}

	seo.mapMu.Lock()
	maxVer := seo.mapMaxVer
	cached2 := seo.mapCache[key2]
	cached1 := seo.mapCache[key1]
	seo.mapMu.Unlock()
	if maxVer != 2 || cached2 == nil || cached1 != nil {
		t.Fatalf("BUG: slow catalogVer=1 evicted newer catalogVer=2 sitemap cache entry! maxVer=%d has2=%v has1=%v",
			maxVer, cached2 != nil, cached1 != nil)
	}
}

// [P2-4] Rate limiting runs BEFORE 1-segment vs 2-segment disambiguation, literal subset-only
// <org>/torrent and <org>/variants repos work with ?default_subset=1, and literal <org>/variants
// is not double-charged against repoDetailLimiter.
func TestR7_DisambiguationRateLimitAndDefaultSubset(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range []struct {
		id   string
		fill byte
	}{
		{"legacy/torrent", 'T'},
		{"legacy/variants", 'V'},
	} {
		pack := makeR7APIPack(t, strings.ReplaceAll(repo.id, "/", "--")+"@rev1", repo.fill)
		if _, err := store.UpsertManifest(manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         repo.id,
			RepoType:       "dataset",
			Subset:         "part-001",
			Revision:       "rev1",
			TotalSizeBytes: pack.TotalBytes,
			PieceLength:    pack.PieceLength,
			InfoHashV1:     pack.InfoHashV1,
			InfoHashV2:     pack.InfoHashV2,
			MagnetURI:      pack.MagnetURI,
		}, pack.TorrentBytes); err != nil {
			t.Fatal(err)
		}
	}

	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})

	// 1. Literal subset-only <org>/torrent and <org>/variants resolve cleanly with ?default_subset=1.
	recTorDef := httptest.NewRecorder()
	reqTorDef := httptest.NewRequest(http.MethodGet, "/api/v1/repos/dataset/legacy/torrent?default_subset=1", nil)
	reqTorDef.RemoteAddr = "198.51.100.10:1234"
	h.ServeHTTP(recTorDef, reqTorDef)
	if recTorDef.Code != http.StatusOK || !strings.Contains(recTorDef.Body.String(), `"legacy/torrent"`) || !strings.Contains(recTorDef.Body.String(), `"part-001"`) {
		t.Fatalf("literal subset-only legacy/torrent?default_subset=1 failed: code=%d body=%s", recTorDef.Code, recTorDef.Body.String())
	}

	recVarDef := httptest.NewRecorder()
	reqVarDef := httptest.NewRequest(http.MethodGet, "/api/v1/repos/dataset/legacy/variants?default_subset=1", nil)
	reqVarDef.RemoteAddr = "198.51.100.11:1234"
	h.ServeHTTP(recVarDef, reqVarDef)
	if recVarDef.Code != http.StatusOK || !strings.Contains(recVarDef.Body.String(), `"legacy/variants"`) || !strings.Contains(recVarDef.Body.String(), `"part-001"`) {
		t.Fatalf("literal subset-only legacy/variants?default_subset=1 failed: code=%d body=%s", recVarDef.Code, recVarDef.Body.String())
	}

	// 2. Torrent rate limit enforces 429 on 181st request for ambiguous 1-segment /torrent paths.
	for i := 0; i < 180; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/nonexistent/torrent", nil)
		req.RemoteAddr = "198.51.100.20:1234"
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("unexpected 429 on torrent request %d", i+1)
		}
	}
	rec429Tor := httptest.NewRecorder()
	req429Tor := httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/nonexistent/torrent", nil)
	req429Tor.RemoteAddr = "198.51.100.20:1234"
	h.ServeHTTP(rec429Tor, req429Tor)
	if rec429Tor.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 181st /torrent request, got %d", rec429Tor.Code)
	}

	// 3. Literal <org>/variants gets full 180/min quota (not double-charged) and returns 429 on 181st.
	for i := 0; i < 180; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/repos/dataset/legacy/variants?default_subset=1", nil)
		req.RemoteAddr = "198.51.100.30:1234"
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on literal legacy/variants request %d (must not double-charge rate limiter), got %d", i+1, rec.Code)
		}
	}
	rec429Var := httptest.NewRecorder()
	req429Var := httptest.NewRequest(http.MethodGet, "/api/v1/repos/dataset/legacy/variants?default_subset=1", nil)
	req429Var.RemoteAddr = "198.51.100.30:1234"
	h.ServeHTTP(rec429Var, req429Var)
	if rec429Var.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 181st literal legacy/variants request, got %d", rec429Var.Code)
	}
}

// [P2-5 & Auditor 3 #9] normalizeHFInput strips ?query/#fragment and handles 1-segment HF UI subpaths.
func TestR7_NormalizeHFInputSingleSegmentAndQueryFragment(t *testing.T) {
	cases := []struct {
		inType   string
		inID     string
		inURL    string
		wantType string
		wantID   string
	}{
		{"", "", "https://huggingface.co/gpt2/tree/main", "model", "gpt2"},
		{"", "", "https://huggingface.co/gpt2/blob/main/config.json?download=true#L10", "model", "gpt2"},
		{"", "", "https://huggingface.co/gpt2/resolve/main/model.safetensors?raw=1", "model", "gpt2"},
		{"", "", "https://huggingface.co/gpt2/raw/main/README.md", "model", "gpt2"},
		{"", "", "https://huggingface.co/gpt2/commit/abcdef123456", "model", "gpt2"},
		{"", "", "https://huggingface.co/gpt2/commits/main", "model", "gpt2"},
		{"", "", "https://huggingface.co/gpt2/discussions/42#comment", "model", "gpt2"},
		{"", "", "https://huggingface.co/gpt2/settings", "model", "gpt2"},
		{"", "", "https://huggingface.co/gpt2/edit/main/README.md", "model", "gpt2"},
		{"", "", "https://huggingface.co/gpt2?tab=readme#top", "model", "gpt2"},
		{"", "", "https://huggingface.co/gpt2/", "model", "gpt2"},
		{"", "", "https://huggingface.co/datasets/squad/viewer/plain_text?foo=bar#baz", "dataset", "squad"},
		{"", "", "https://huggingface.co/datasets/squad/tree/main?x=1", "dataset", "squad"},
		{"", "", "https://huggingface.co/Qwen/Qwen3-32B/tree/main?tab=files#readme", "model", "Qwen/Qwen3-32B"},
		{"", "", "https://huggingface.co/datasets/allenai/c4/viewer/en?row=5#top", "dataset", "allenai/c4"},
		{"model", "meta-llama/Llama-3.3-70B-Instruct", "", "model", "meta-llama/Llama-3.3-70B-Instruct"},
	}
	for _, tc := range cases {
		gotType, gotID := normalizeHFInput(tc.inType, tc.inID, tc.inURL)
		if gotType != tc.wantType || gotID != tc.wantID {
			t.Errorf("normalizeHFInput(%q, %q, %q) = (%q, %q), want (%q, %q)",
				tc.inType, tc.inID, tc.inURL, gotType, gotID, tc.wantType, tc.wantID)
		}
	}
}

// [P2-8] Unified WebSeed .onion validation in cmd/openface-api/feeds.go.
func TestR7_FeedWebSeedOnionValidation(t *testing.T) {
	badURLs := []string{
		"http://onion/ws/",
		"https://onion/ws/",
		"https://onion./ws/",
		"http://.onion/ws/",
		"https://.onion/ws/",
		"http://..onion/ws/",
		"https://..onion/ws/",
		"http://-bad.onion/ws/",
		"https://-bad.onion/ws/",
		"http://bad-.onion/ws/",
		"https://bad-.onion/ws/",
		"http://bad_host.onion/ws/",
		"https://bad_host.onion/ws/",
		"http://openface.co/ws/",
		"http://127.0.0.1/ws/",
		"https://169.254.169.254/latest/meta-data/",
	}
	for _, u := range badURLs {
		if isSafeFeedWebSeedURL(u) {
			t.Errorf("SECURITY: isSafeFeedWebSeedURL(%q) must be false", u)
		}
	}

	goodURLs := []string{
		mirror.DefaultTorOnionURL + "/ws/",
		"http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/ws/",
		"https://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/ws/",
		"https://openface.co/ws/",
	}
	for _, u := range goodURLs {
		if !isSafeFeedWebSeedURL(u) {
			t.Errorf("isSafeFeedWebSeedURL(%q) expected true", u)
		}
	}
	_ = fmt.Sprintf("validated %d bad and %d good feed webseed URLs", len(badURLs), len(goodURLs))
}
