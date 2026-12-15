package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
)

// [R8 Finding 1] Block clearnet .onion preview leaks, reject non-canonical IPv4/IPv6 literals
// everywhere in openface-api, and verify RSS/Torznab/JSON feeds still preserve valid .onion WebSeeds.
func TestR8_PreviewBlocksOnionWebSeedsAndNonCanonicalIPv6WhileFeedsPreserveOnion(t *testing.T) {
	v3Onion := "khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion"

	badHosts := []string{
		v3Onion,
		v3Onion + ".",
		"sub." + v3Onion,
		"onion",
		"[::ffff:0169.0254.0169.0254]",
		"::ffff:0169.0254.0169.0254",
		"[::ffff:0127.0.0.1]",
		"::ffff:0127.0.0.1",
		"[::ffff:169.254.169.254]",
		"::ffff:169.254.169.254",
		"[::ffff:7f00:1]",
		"0177.0.0.1",
		"2130706433",
		"0xa9fea9fe",
		"127.1",
		"[openface.co]",
		"[1.1.1.1]",
		"fe80::1%eth0",
	}
	for _, h := range badHosts {
		if isSafePublicHost(h) {
			t.Errorf("SECURITY: isSafePublicHost(%q) must be false", h)
		}
	}
	goodHosts := []string{
		"openface.co",
		"cdn.example.org",
		"1.1.1.1",
		"2001:4860:4860::8888",
		"[2001:4860:4860::8888]",
	}
	for _, h := range goodHosts {
		if !isSafePublicHost(h) {
			t.Errorf("isSafePublicHost(%q) expected true", h)
		}
	}

	// buildCandidateURLs MUST exclude https://<v3>.onion, http://<v3>.onion, and non-canonical IPv6 WebSeeds
	// so clearnet preview nodes never leak .onion DNS lookups or hit malformed IP literals.
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ps := newPreviewService(store, apiConfig{upstreamHF: "https://huggingface.co"})
	entry := &catalog.Entry{
		Manifest: manifest.Manifest{
			RepoID:   "Qwen/Qwen3-8B",
			RepoType: "model",
			Revision: "rev1",
			WebSeeds: []string{
				"https://" + v3Onion + "/ws/",
				"http://" + v3Onion + "/ws/",
				"https://[::ffff:0169.0254.0169.0254]/ws/",
				"https://[::ffff:0127.0.0.1]/ws/",
				"https://cdn.example.org/ws/",
			},
		},
	}
	cands := ps.buildCandidateURLs(entry, "model", "Qwen/Qwen3-8B", "README.md", "openface.co")
	if len(cands) != 2 {
		t.Fatalf("expected exactly 2 candidates (clearnet CDN + HF fallback), got %d: %v", len(cands), cands)
	}
	for _, c := range cands {
		if strings.Contains(c, ".onion") || strings.Contains(c, "0169") || strings.Contains(c, "0127") {
			t.Fatalf("SECURITY: unsafe WebSeed leaked into preview candidates: %q (all=%v)", c, cands)
		}
	}
	if !strings.HasPrefix(cands[0], "https://cdn.example.org/ws/") {
		t.Fatalf("expected clearnet CDN WebSeed first, got %q", cands[0])
	}
	if cands[1] != "https://huggingface.co/Qwen/Qwen3-8B/resolve/rev1/README.md" {
		t.Fatalf("expected canonical HF fallback second, got %q", cands[1])
	}

	// Feeds (RSS/Torznab/JSON) MUST still preserve valid http/https .onion WebSeeds while rejecting
	// non-canonical IPv6 WebSeeds.
	if !isSafeFeedWebSeedURL("https://" + v3Onion + "/ws/") {
		t.Fatalf("expected feeds to preserve valid https://.onion WebSeed")
	}
	if !isSafeFeedWebSeedURL(mirror.DefaultTorOnionURL + "/ws/") {
		t.Fatalf("expected feeds to preserve valid http://.onion WebSeed")
	}
	for _, badWS := range []string{
		"https://[::ffff:0169.0254.0169.0254]/ws/",
		"https://[::ffff:0127.0.0.1]/ws/",
	} {
		if isSafeFeedWebSeedURL(badWS) {
			t.Errorf("SECURITY: isSafeFeedWebSeedURL(%q) must be false", badWS)
		}
	}

	// Verify safeFeedMagnetURI preserves https://<v3>.onion WebSeed in magnet &ws= parameter.
	pack := makeR7APIPack(t, "Qwen--OnionFeed@rev1", 'F')
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/OnionFeed",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		WebSeeds: []string{
			"https://" + v3Onion + "/ws/",
			"https://[::ffff:0169.0254.0169.0254]/ws/",
		},
	}
	mag := safeFeedMagnetURI(m)
	if !strings.Contains(mag, url.QueryEscape("https://"+v3Onion+"/ws/")) {
		t.Fatalf("expected safeFeedMagnetURI to preserve valid https://.onion WebSeed, got %q", mag)
	}
	if strings.Contains(mag, "0169") {
		t.Fatalf("SECURITY: safeFeedMagnetURI included non-canonical IPv6 WebSeed: %q", mag)
	}

	// Verify newSafeUpstreamHTTPClient rejects redirects to .onion and non-canonical IPv6 hosts.
	cli := newSafeUpstreamHTTPClient("https://openface.co", 5*time.Second)
	viaReq := httptest.NewRequest(http.MethodGet, "https://openface.co/api/v1/snapshot/catalog.jsonl", nil)
	for _, tc := range []struct {
		host string
		path string
	}{
		{v3Onion, "/leak"},
		{"[::ffff:0169.0254.0169.0254]", "/latest/meta-data/"},
		{"[::ffff:0127.0.0.1]", "/admin"},
	} {
		redirReq := &http.Request{
			Method: http.MethodGet,
			URL: &url.URL{
				Scheme: "https",
				Host:   tc.host,
				Path:   tc.path,
			},
		}
		if err := cli.CheckRedirect(redirReq, []*http.Request{viaReq}); err == nil {
			t.Errorf("SECURITY: newSafeUpstreamHTTPClient.CheckRedirect allowed redirect to https://%s%s", tc.host, tc.path)
		}
	}
}

// [R8 Finding 2] Harden clientIP: fail closed on unparseable/empty rightmost X-Real-IP &
// CF-Connecting-IP (never scanning left into forged headers or falling through to XFF), and
// support 2-tier trusted proxy chains (LB -> Caddy) when X-Real-IP is a trusted proxy hop.
func TestR8_ClientIPHardeningXRealIPAndCFConnectingIP(t *testing.T) {
	_, net10, err := net.ParseCIDR("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	cfg := apiConfig{
		trustProxy:        true,
		trustedProxyCIDRs: []*net.IPNet{net10},
		trustCloudflare:   true,
	}

	// 1. Unparseable X-Real-IP MUST fail closed to remoteHost (MUST NOT fall through to XFF!).
	reqBadXRI := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	reqBadXRI.RemoteAddr = "10.0.0.20:54321"
	reqBadXRI.Header.Set("X-Real-IP", "not-an-ip")
	reqBadXRI.Header.Set("X-Forwarded-For", "198.51.100.42")
	if got := clientIP(reqBadXRI, cfg); got != "10.0.0.20" {
		t.Fatalf("SECURITY: unparseable X-Real-IP fell through to XFF/forged header! got %q, want 10.0.0.20", got)
	}

	// 2. Empty or whitespace rightmost X-Real-IP MUST fail closed to remoteHost
	//    (MUST NOT skip left into earlier forged X-Real-IP header or fall through to XFF!).
	for _, trailing := range []string{"", "   ", "\t"} {
		reqEmptyXRI := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		reqEmptyXRI.RemoteAddr = "10.0.0.20:54321"
		reqEmptyXRI.Header.Add("X-Real-IP", "1.2.3.4")
		reqEmptyXRI.Header.Add("X-Real-IP", trailing)
		reqEmptyXRI.Header.Set("X-Forwarded-For", "5.6.7.8")
		if got := clientIP(reqEmptyXRI, cfg); got != "10.0.0.20" {
			t.Fatalf("SECURITY: empty rightmost X-Real-IP (%q) trusted earlier header or XFF! got %q, want 10.0.0.20", trailing, got)
		}
	}

	// 3. Unparseable rightmost X-Real-IP after forged earlier X-Real-IP MUST fail closed to remoteHost.
	reqBadRightXRI := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	reqBadRightXRI.RemoteAddr = "10.0.0.20:54321"
	reqBadRightXRI.Header.Add("X-Real-IP", "1.2.3.4")
	reqBadRightXRI.Header.Add("X-Real-IP", "garbage")
	reqBadRightXRI.Header.Set("X-Forwarded-For", "5.6.7.8")
	if got := clientIP(reqBadRightXRI, cfg); got != "10.0.0.20" {
		t.Fatalf("SECURITY: bad rightmost X-Real-IP got %q, want 10.0.0.20", got)
	}

	// 4. 2-tier trusted proxy chain (10.0.0.10 -> Caddy 10.0.0.20):
	//    Caddy sets X-Real-IP: 10.0.0.10 and appends 10.0.0.10 to X-Forwarded-For -> resolves 198.51.100.42!
	req2Tier := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req2Tier.RemoteAddr = "10.0.0.20:54321"
	req2Tier.Header.Set("X-Real-IP", "10.0.0.10")
	req2Tier.Header.Set("X-Forwarded-For", "198.51.100.42, 10.0.0.10")
	if got := clientIP(req2Tier, cfg); got != "198.51.100.42" {
		t.Fatalf("2-tier LB -> Caddy with X-Real-IP: got %q, want 198.51.100.42", got)
	}

	// With spoofed leftmost XFF token and ip:port in X-Real-IP.
	req2TierPort := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req2TierPort.RemoteAddr = "10.0.0.20:54321"
	req2TierPort.Header.Set("X-Real-IP", "10.0.0.10:44321")
	req2TierPort.Header.Set("X-Forwarded-For", "1.1.1.1, 198.51.100.42, 10.0.0.10")
	if got := clientIP(req2TierPort, cfg); got != "198.51.100.42" {
		t.Fatalf("2-tier LB -> Caddy (ip:port X-Real-IP): got %q, want 198.51.100.42", got)
	}

	// 2-tier LB -> Caddy behind Cloudflare edge.
	req2TierCF := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req2TierCF.RemoteAddr = "10.0.0.20:54321"
	req2TierCF.Header.Set("X-Real-IP", "10.0.0.10")
	req2TierCF.Header.Set("X-Forwarded-For", "172.70.114.12, 10.0.0.10")
	req2TierCF.Header.Set("CF-Connecting-IP", "203.0.113.88")
	if got := clientIP(req2TierCF, cfg); got != "203.0.113.88" {
		t.Fatalf("2-tier LB -> Caddy behind Cloudflare: got %q, want 203.0.113.88", got)
	}

	// 5. Trusted X-Real-IP with NO X-Forwarded-For header falls back to xri (10.0.0.10).
	reqNoXFF := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	reqNoXFF.RemoteAddr = "10.0.0.20:54321"
	reqNoXFF.Header.Set("X-Real-IP", "10.0.0.10")
	if got := clientIP(reqNoXFF, cfg); got != "10.0.0.10" {
		t.Fatalf("trusted X-Real-IP without XFF: got %q, want 10.0.0.10", got)
	}

	// 6. Single-hop Caddy (untrusted X-Real-IP + forged XFF) keeps Caddy's X-Real-IP.
	reqSingleHop := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	reqSingleHop.RemoteAddr = "10.0.0.20:54321"
	reqSingleHop.Header.Set("X-Real-IP", "198.51.100.7")
	reqSingleHop.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := clientIP(reqSingleHop, cfg); got != "198.51.100.7" {
		t.Fatalf("single-hop Caddy X-Real-IP: got %q, want 198.51.100.7", got)
	}

	// 7. 2-tier trusted proxy with unparseable XFF token fails closed to remoteHost.
	req2TierBadXFF := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req2TierBadXFF.RemoteAddr = "10.0.0.20:54321"
	req2TierBadXFF.Header.Set("X-Real-IP", "10.0.0.10")
	req2TierBadXFF.Header.Set("X-Forwarded-For", "1.2.3.4, unknown, 10.0.0.10")
	if got := clientIP(req2TierBadXFF, cfg); got != "10.0.0.20" {
		t.Fatalf("SECURITY: 2-tier proxy + unparseable XFF must fail closed to 10.0.0.20, got %q", got)
	}

	// 8. Empty or whitespace rightmost CF-Connecting-IP MUST fail closed to directPeer (172.70.114.12)
	//    and NEVER skip left into an earlier forged CF-Connecting-IP header!
	for _, trailing := range []string{"", "   ", "\t"} {
		reqCFEmpty := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		reqCFEmpty.RemoteAddr = "10.0.0.20:443"
		reqCFEmpty.Header.Set("X-Real-IP", "172.70.114.12")
		reqCFEmpty.Header.Add("CF-Connecting-IP", "1.2.3.4")
		reqCFEmpty.Header.Add("CF-Connecting-IP", trailing)
		if got := clientIP(reqCFEmpty, cfg); got != "172.70.114.12" {
			t.Fatalf("SECURITY: empty rightmost CF-Connecting-IP (%q) trusted forged earlier header! got %q, want 172.70.114.12", trailing, got)
		}
	}
}

// [R8 Finding 3] Literal <org>/torrent lookup when <org>/torrent exists in catalog MUST NOT
// charge torrentLimiter and MUST NOT double-charge repoDetailLimiter.
func TestR8_LiteralOrgTorrentRateLimiterNoDoubleCharge(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	packLit := makeR7APIPack(t, "legacy--torrent@rev1", 'L')
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "legacy/torrent",
		RepoType:       "dataset",
		Subset:         "part-001",
		Revision:       "rev1",
		TotalSizeBytes: packLit.TotalBytes,
		PieceLength:    packLit.PieceLength,
		InfoHashV1:     packLit.InfoHashV1,
		InfoHashV2:     packLit.InfoHashV2,
		MagnetURI:      packLit.MagnetURI,
	}, packLit.TorrentBytes); err != nil {
		t.Fatal(err)
	}
	packSingle := makeR7APIPack(t, "gpt2@rev1", 'G')
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "gpt2",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: packSingle.TotalBytes,
		PieceLength:    packSingle.PieceLength,
		InfoHashV1:     packSingle.InfoHashV1,
		InfoHashV2:     packSingle.InfoHashV2,
		MagnetURI:      packSingle.MagnetURI,
	}, packSingle.TorrentBytes); err != nil {
		t.Fatal(err)
	}

	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})

	// 1. Literal dataset/legacy/torrent?default_subset=1 gets full 180/min repoDetailLimiter quota
	//    (proves no double-charge on repoDetailLimiter).
	const clientAddr = "198.51.100.40:1234"
	for i := 0; i < 180; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/repos/dataset/legacy/torrent?default_subset=1", nil)
		req.RemoteAddr = clientAddr
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"legacy/torrent"`) {
			t.Fatalf("literal legacy/torrent request %d failed (must not double-charge repoDetailLimiter): code=%d body=%s",
				i+1, rec.Code, rec.Body.String())
		}
	}
	recDetail429 := httptest.NewRecorder()
	reqDetail429 := httptest.NewRequest(http.MethodGet, "/api/v1/repos/dataset/legacy/torrent?default_subset=1", nil)
	reqDetail429.RemoteAddr = clientAddr
	h.ServeHTTP(recDetail429, reqDetail429)
	if recDetail429.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 181st literal legacy/torrent detail request, got %d", recDetail429.Code)
	}

	// 2. From the SAME IP, torrentLimiter MUST still have its full 180/min quota untouched
	//    (proves literal legacy/torrent lookups charged torrentLimiter ZERO times).
	for i := 0; i < 180; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/repos/dataset/legacy/torrent/torrent?subset=part-001", nil)
		req.RemoteAddr = clientAddr
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/x-bittorrent" {
			t.Fatalf("torrent download %d from same IP failed (torrentLimiter was wrongly charged by literal detail lookup): code=%d ct=%q",
				i+1, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	recTor429 := httptest.NewRecorder()
	reqTor429 := httptest.NewRequest(http.MethodGet, "/api/v1/repos/dataset/legacy/torrent/torrent?subset=part-001", nil)
	reqTor429.RemoteAddr = clientAddr
	h.ServeHTTP(recTor429, reqTor429)
	if recTor429.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 181st torrent download request, got %d", recTor429.Code)
	}

	// 3. 1-segment torrent alias (/api/v1/repos/model/gpt2/torrent) still works when gpt2/torrent does not exist.
	recGPT2 := httptest.NewRecorder()
	reqGPT2 := httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/gpt2/torrent", nil)
	reqGPT2.RemoteAddr = "198.51.100.41:1234"
	h.ServeHTTP(recGPT2, reqGPT2)
	if recGPT2.Code != http.StatusOK || recGPT2.Header().Get("Content-Type") != "application/x-bittorrent" {
		t.Fatalf("expected 1-segment /model/gpt2/torrent to serve torrent, got code=%d ct=%q",
			recGPT2.Code, recGPT2.Header().Get("Content-Type"))
	}
}

// [R8 Finding 4] Harden normalizeHFInput across hf.co, www.huggingface.co, uppercase scheme/host/paths,
// double slashes, models/ prefix, whitespace/cased repoType, and clean rejection of spaces/.
func TestR8_NormalizeHFInputHardening(t *testing.T) {
	cases := []struct {
		inType   string
		inID     string
		inURL    string
		wantType string
		wantID   string
	}{
		{"", "", "https://hf.co/gpt2", "model", "gpt2"},
		{"", "", "https://hf.co/datasets/squad", "dataset", "squad"},
		{"", "", "https://www.huggingface.co/Qwen/Qwen3-8B", "model", "Qwen/Qwen3-8B"},
		{"", "", "HTTPS://HuggingFace.co/DATASETS/squad", "dataset", "squad"},
		{"", "", "https://huggingface.co//datasets/squad", "dataset", "squad"},
		{"", "", "https://huggingface.co/models/Qwen/Qwen3-8B", "model", "Qwen/Qwen3-8B"},
		{"", "", "https://huggingface.co/spaces/org/demo", "", ""},
		{"", "", "https://huggingface.co/SPACES/org/demo", "", ""},
		{"", "", "https://hf.co/spaces/org/demo/tree/main?foo=1#bar", "", ""},
		{"", "", "https://huggingface.co/spaces/", "", ""},
		{"", "spaces/org/demo", "", "", ""},
		{"", "", "http://HF.CO/MODELS/gpt2/tree/main?tab=readme#top", "model", "gpt2"},
		{"", "", "http://WWW.HUGGINGFACE.CO/DATASETS/allenai/c4/viewer/en", "dataset", "allenai/c4"},
		{"", "", "hf.co/gpt2", "model", "gpt2"},
		{"", "", "www.huggingface.co/Qwen/Qwen3-8B", "model", "Qwen/Qwen3-8B"},
		{"  DATASET  ", "allenai/c4", "", "dataset", "allenai/c4"},
		{"  DATASET  ", "", "https://huggingface.co/models/Qwen/Qwen3-8B", "model", "Qwen/Qwen3-8B"},
		{"  MODEL  ", "", "https://huggingface.co/datasets/squad", "dataset", "squad"},
	}
	for _, tc := range cases {
		gotType, gotID := normalizeHFInput(tc.inType, tc.inID, tc.inURL)
		if gotType != tc.wantType || gotID != tc.wantID {
			t.Errorf("normalizeHFInput(%q, %q, %q) = (%q, %q), want (%q, %q)",
				tc.inType, tc.inID, tc.inURL, gotType, gotID, tc.wantType, tc.wantID)
		}
	}

	// End-to-end POST /api/v1/archive/jobs with a Hugging Face Space URL MUST return 400 and enqueue nothing.
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})
	body, _ := json.Marshal(map[string]string{
		"repo_url": "https://huggingface.co/spaces/org/demo",
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/archive/jobs", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.50:1234"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting HF Space URL, got code=%d body=%s", rec.Code, rec.Body.String())
	}
	if jobs := store.ListArchiveJobs(10); len(jobs) != 0 {
		t.Fatalf("SECURITY: HF Space URL unexpectedly queued a job: %+v", jobs)
	}
}
