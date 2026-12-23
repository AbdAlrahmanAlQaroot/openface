package seeder

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/bencode"
	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/syndicate"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func clearOpenFaceProxyEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"OPENFACE_PROXY",
		"OPENFACE_CATALOG_PROXY",
		"OPENFACE_WEBSEED_PROXY",
		"OPENFACE_P2P_PROXY",
		"OPENFACE_TRACKER_PROXY",
		"OPENFACE_PROXY_PEER_CONNECTIONS",
		"OPENFACE_HF_MIRRORS",
		"HTTP_PROXY", "http_proxy",
		"HTTPS_PROXY", "https_proxy",
		"ALL_PROXY", "all_proxy",
		"NO_PROXY", "no_proxy",
	} {
		t.Setenv(k, "")
	}
}

func makeCatalogSnapshotTorrent(t *testing.T, gzPayload []byte) *torrentpack.PackResult {
	t.Helper()
	res, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: syndicate.CatalogSnapshotFilename,
			Size:    int64(len(gzPayload)),
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(gzPayload)), nil
			},
		},
	}, torrentpack.PackOptions{
		Name:     syndicate.CatalogTorrentName,
		Trackers: []string{"https://tracker.openface.co/announce"},
	})
	if err != nil {
		t.Fatalf("PackStream catalog snapshot: %v", err)
	}
	return res
}

func TestProxyConfigResolutionRedactionAndCatalogRouting(t *testing.T) {
	clearOpenFaceProxyEnv(t)

	// 1. Invalid proxy credentials must be redacted in NewDaemon errors.
	_, err := NewDaemon(Config{
		DataDir:  t.TempDir(),
		ProxyURL: "ftp://alice:supersecretpass@127.0.0.1:7890",
		DryRun:   true,
	})
	if err == nil {
		t.Fatal("expected NewDaemon to reject unsupported ftp:// proxy scheme")
	}
	if strings.Contains(err.Error(), "alice") || strings.Contains(err.Error(), "supersecretpass") {
		t.Fatalf("SECURITY: proxy error leaked raw credentials: %v", err)
	}
	if !strings.Contains(err.Error(), "***@127.0.0.1:7890") {
		t.Fatalf("expected redacted proxy in error, got: %v", err)
	}

	// 2. Credentialed valid proxy must redact credentials in startup logs.
	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(origOut) })

	dCred, err := NewDaemon(Config{
		DataDir:         t.TempDir(),
		ProxyURL:        "http://globaluser:globalpass@127.0.0.1:7890",
		CatalogProxyURL: "http://catuser:catsecret@127.0.0.1:7891",
		WebSeedProxyURL: "socks5h://wsuser:wssecret@127.0.0.1:9050",
		TrackerProxyURL: "socks5h://truser:trsecret@127.0.0.1:9051",
		DirectPeerConns: true,
		DryRun:          true,
	})
	if err != nil {
		t.Fatalf("NewDaemon with valid credentialed proxies failed: %v", err)
	}
	defer dCred.Close()
	log.SetOutput(origOut)

	logged := logBuf.String()
	for _, secret := range []string{"globaluser", "globalpass", "catuser", "catsecret", "wsuser", "wssecret", "truser", "trsecret"} {
		if strings.Contains(logged, secret) {
			t.Fatalf("SECURITY: startup log leaked proxy secret %q:\n%s", secret, logged)
		}
	}
	if !strings.Contains(logged, "catalog=http://***@127.0.0.1:7891") ||
		!strings.Contains(logged, "webseed=socks5h://***@127.0.0.1:9050") ||
		!strings.Contains(logged, "p2p=http://***@127.0.0.1:7890") ||
		!strings.Contains(logged, "tracker=socks5h://***@127.0.0.1:9051") ||
		!strings.Contains(logged, "peers=direct") {
		t.Fatalf("expected redacted proxy summary in log, got:\n%s", logged)
	}

	// 3. Live CatalogProxyURL routes catalog API requests through the configured HTTP proxy
	//    while preserving SSRF blocking on direct private/metadata targets.
	var mu sync.Mutex
	var proxiedPaths []string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		proxiedPaths = append(proxiedPaths, r.Host+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []catalog.Entry{}})
	}))
	defer proxySrv.Close()

	privateSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "INTERNAL_SECRET")
	}))
	defer privateSrv.Close()

	dProxied, err := NewDaemon(Config{
		DataDir:         t.TempDir(),
		CatalogAPI:      "http://catalog.openface-proxy-test.example",
		CatalogProxyURL: proxySrv.URL,
		AllowUnverified: true,
		DryRun:          true,
	})
	if err != nil {
		t.Fatalf("NewDaemon with CatalogProxyURL: %v", err)
	}
	defer dProxied.Close()

	if _, err := dProxied.fetchEndangeredList(context.Background()); err != nil {
		t.Fatalf("fetchEndangeredList via CatalogProxyURL failed: %v", err)
	}
	mu.Lock()
	gotPaths := append([]string(nil), proxiedPaths...)
	mu.Unlock()
	if len(gotPaths) != 1 || gotPaths[0] != "catalog.openface-proxy-test.example/api/v1/swarm/endangered" {
		t.Fatalf("expected catalog API request routed through proxy, got %v", gotPaths)
	}

	// SSRF to non-allowlisted loopback and metadata IPs must STILL be blocked!
	for _, blocked := range []string{privateSrv.URL + "/secret", "http://169.254.169.254/latest/meta-data/"} {
		if resp, gErr := dProxied.httpClient.Get(blocked); gErr == nil {
			_ = resp.Body.Close()
			t.Fatalf("SECURITY: proxied Daemon.httpClient allowed SSRF to %s", blocked)
		}
	}

	// 4. Env HTTP_PROXY fallback works when explicit CatalogProxyURL/ProxyURL are empty.
	t.Setenv("HTTP_PROXY", proxySrv.URL)
	dEnvProxy, err := NewDaemon(Config{
		DataDir:         t.TempDir(),
		CatalogAPI:      "http://catalog.env-proxy-test.example",
		AllowUnverified: true,
		DryRun:          true,
	})
	if err != nil {
		t.Fatalf("NewDaemon with env HTTP_PROXY: %v", err)
	}
	defer dEnvProxy.Close()

	if _, err := dEnvProxy.fetchEndangeredList(context.Background()); err != nil {
		t.Fatalf("fetchEndangeredList via env HTTP_PROXY failed: %v", err)
	}
	mu.Lock()
	gotPaths = append([]string(nil), proxiedPaths...)
	mu.Unlock()
	if len(gotPaths) != 2 || gotPaths[1] != "catalog.env-proxy-test.example/api/v1/swarm/endangered" {
		t.Fatalf("expected env HTTP_PROXY routing, got %v", gotPaths)
	}
}

func TestCustomTrackersAndHFMirrorsPassedToDaemonAndP2P(t *testing.T) {
	clearOpenFaceProxyEnv(t)

	// Reject insecure HF mirror and unsafe/private trackers up front in NewDaemon.
	if _, err := NewDaemon(Config{
		DataDir:   t.TempDir(),
		HFMirrors: []string{"http://insecure-mirror.example"},
		DryRun:    true,
	}); err == nil {
		t.Fatal("expected NewDaemon to reject cleartext http:// HF mirror")
	}
	if _, err := NewDaemon(Config{
		DataDir:  t.TempDir(),
		Trackers: []string{"udp://127.0.0.1:1337/announce"},
		DryRun:   true,
	}); err == nil {
		t.Fatal("expected NewDaemon to reject loopback tracker")
	}
	if _, err := NewDaemon(Config{
		DataDir:       t.TempDir(),
		ExtraTrackers: []string{"http://insecure.tracker.example/announce"},
		DryRun:        true,
	}); err == nil {
		t.Fatal("expected NewDaemon to reject cleartext http:// extra tracker")
	}

	// Valid custom replacement trackers + extra trackers + HF mirrors wired into embedded P2P.
	customTracker := "https://tracker.custom-openface.example/announce"
	extraTracker := "udp://extra.custom-openface.example:6969/announce"

	d, err := NewDaemon(Config{
		DataDir:           t.TempDir(),
		CatalogAPI:        "https://openface.co",
		EnableEmbeddedP2P: true,
		ListenPort:        0,
		DisableUPnP:       true,
		HFMirrors:         []string{"https://hf-mirror.com/", "https://mirror.example.org/hf"},
		Trackers:          []string{customTracker},
		ExtraTrackers:     []string{extraTracker},
	})
	if err != nil {
		t.Fatalf("NewDaemon with custom trackers and HF mirrors: %v", err)
	}
	defer d.Close()

	if len(d.cfg.HFMirrors) != 2 || d.cfg.HFMirrors[0] != "https://hf-mirror.com" || d.cfg.HFMirrors[1] != "https://mirror.example.org/hf" {
		t.Fatalf("unexpected normalized HFMirrors: %v", d.cfg.HFMirrors)
	}

	configured := d.p2pEngine.ConfiguredTrackers()
	if len(configured) != 2 || configured[0] != customTracker || configured[1] != extraTracker {
		t.Fatalf("expected replacement + extra trackers in p2pEngine, got %v", configured)
	}

	snap := d.MetricsSnapshot()
	if len(snap.Trackers) != 2 {
		t.Fatalf("expected 2 trackers in MetricsSnapshot, got %+v", snap.Trackers)
	}
	if snap.Trackers[0].URL != customTracker || snap.Trackers[0].Source != "custom" || snap.Trackers[0].Scheme != "https" {
		t.Fatalf("unexpected tracker[0]: %+v", snap.Trackers[0])
	}
	if snap.Trackers[1].URL != extraTracker || snap.Trackers[1].Source != "extra" || snap.Trackers[1].Scheme != "udp" {
		t.Fatalf("unexpected tracker[1]: %+v", snap.Trackers[1])
	}
}

func TestSeedCatalogLifecycle304UpdateAndHostileRejection(t *testing.T) {
	clearOpenFaceProxyEnv(t)

	v1Pack := makeCatalogSnapshotTorrent(t, []byte("fake-gzip-catalog-snapshot-version-1-payload"))
	v2Pack := makeCatalogSnapshotTorrent(t, []byte("fake-gzip-catalog-snapshot-version-2-updated-payload-longer"))
	if v1Pack.InfoHashV2 == v2Pack.InfoHashV2 {
		t.Fatal("expected distinct v1 and v2 catalog snapshot hashes")
	}

	// Build hostile torrents to verify strict validation rejects every attack class.
	hostileWrongName, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: syndicate.CatalogSnapshotFilename, Size: 16, Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(make([]byte, 16))), nil }},
	}, torrentpack.PackOptions{Name: "evil-not-catalog"})
	if err != nil {
		t.Fatal(err)
	}
	hostileMultiFile, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: syndicate.CatalogSnapshotFilename, Size: 16, Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(make([]byte, 16))), nil }},
		{RelPath: "evil.sh", Size: 16, Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(make([]byte, 16))), nil }},
	}, torrentpack.PackOptions{Name: syndicate.CatalogTorrentName})
	if err != nil {
		t.Fatal(err)
	}
	hostileNestedPath, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "subdir/" + syndicate.CatalogSnapshotFilename, Size: 16, Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(make([]byte, 16))), nil }},
	}, torrentpack.PackOptions{Name: syndicate.CatalogTorrentName})
	if err != nil {
		t.Fatal(err)
	}

	// Craft raw bencode hostile torrents: oversized (>32 MiB), path traversal, single-file length, symlink attr, v1/v2 mismatch.
	buildRawTorrent := func(infoDict map[string]any) []byte {
		raw, mErr := bencode.Marshal(map[string]any{"info": infoDict})
		if mErr != nil {
			t.Fatalf("bencode.Marshal hostile torrent: %v", mErr)
		}
		return raw
	}
	dummyPiece := sha1.Sum([]byte("piece"))
	oversizedLen := syndicate.MaxCatalogCompressedBytes + 1
	hostileOversized := buildRawTorrent(map[string]any{
		"name":         syndicate.CatalogTorrentName,
		"piece length": int64(1 << 20),
		"pieces":       bytes.Repeat(dummyPiece[:], int((oversizedLen+(1<<20)-1)/(1<<20))),
		"files": []any{
			map[string]any{
				"length": oversizedLen,
				"path":   []any{syndicate.CatalogSnapshotFilename},
			},
		},
	})
	hostileTraversal := buildRawTorrent(map[string]any{
		"name":         syndicate.CatalogTorrentName,
		"piece length": int64(16384),
		"pieces":       dummyPiece[:],
		"files": []any{
			map[string]any{
				"length": int64(100),
				"path":   []any{"..", "evil.txt"},
			},
		},
	})
	hostileSingleLen := buildRawTorrent(map[string]any{
		"name":         syndicate.CatalogTorrentName,
		"piece length": int64(16384),
		"pieces":       dummyPiece[:],
		"length":       int64(100),
	})
	hostileSymlinkAttr := buildRawTorrent(map[string]any{
		"name":         syndicate.CatalogTorrentName,
		"piece length": int64(16384),
		"pieces":       dummyPiece[:],
		"files": []any{
			map[string]any{
				"attr":   "l",
				"length": int64(100),
				"path":   []any{syndicate.CatalogSnapshotFilename},
			},
		},
	})
	dummyRoot := sha256.Sum256([]byte("merkle-root"))
	hostileV1V2Mismatch := buildRawTorrent(map[string]any{
		"name":         syndicate.CatalogTorrentName,
		"piece length": int64(16384),
		"pieces":       dummyPiece[:],
		"meta version": int64(2),
		"files": []any{
			map[string]any{
				"length": int64(100),
				"path":   []any{syndicate.CatalogSnapshotFilename},
			},
		},
		"file tree": map[string]any{
			syndicate.CatalogSnapshotFilename: map[string]any{
				"": map[string]any{
					"length":      int64(200),
					"pieces root": dummyRoot[:],
				},
			},
		},
	})
	hostilePieceLen1V2 := buildRawTorrent(map[string]any{
		"name":         syndicate.CatalogTorrentName,
		"piece length": int64(1),
		"meta version": int64(2),
		"file tree": map[string]any{
			syndicate.CatalogSnapshotFilename: map[string]any{
				"": map[string]any{
					"length":      int64(1024 * 1024),
					"pieces root": dummyRoot[:],
				},
			},
		},
	})
	hostilePieceLenNonPow2 := buildRawTorrent(map[string]any{
		"name":         syndicate.CatalogTorrentName,
		"piece length": int64(24576),
		"meta version": int64(2),
		"file tree": map[string]any{
			syndicate.CatalogSnapshotFilename: map[string]any{
				"": map[string]any{
					"length":      int64(1024),
					"pieces root": dummyRoot[:],
				},
			},
		},
	})
	hostilePieceLenTooSmall := buildRawTorrent(map[string]any{
		"name":         syndicate.CatalogTorrentName,
		"piece length": int64(8192),
		"meta version": int64(2),
		"file tree": map[string]any{
			syndicate.CatalogSnapshotFilename: map[string]any{
				"": map[string]any{
					"length":      int64(1024),
					"pieces root": dummyRoot[:],
				},
			},
		},
	})
	hostileMissingPiecesRoot := buildRawTorrent(map[string]any{
		"name":         syndicate.CatalogTorrentName,
		"piece length": int64(16384),
		"meta version": int64(2),
		"file tree": map[string]any{
			syndicate.CatalogSnapshotFilename: map[string]any{
				"": map[string]any{
					"length": int64(100),
				},
			},
		},
	})
	hostileShortPiecesRoot := buildRawTorrent(map[string]any{
		"name":         syndicate.CatalogTorrentName,
		"piece length": int64(16384),
		"meta version": int64(2),
		"file tree": map[string]any{
			syndicate.CatalogSnapshotFilename: map[string]any{
				"": map[string]any{
					"length":      int64(100),
					"pieces root": dummyRoot[:16],
				},
			},
		},
	})

	for name, raw := range map[string][]byte{
		"wrong_name":          hostileWrongName.TorrentBytes,
		"multi_file":          hostileMultiFile.TorrentBytes,
		"nested_path":         hostileNestedPath.TorrentBytes,
		"oversized_32mib":     hostileOversized,
		"path_traversal":      hostileTraversal,
		"single_length":       hostileSingleLen,
		"symlink_attr":        hostileSymlinkAttr,
		"v1_v2_mismatch":      hostileV1V2Mismatch,
		"piece_length_1_v2":   hostilePieceLen1V2,
		"piece_len_non_pow2":  hostilePieceLenNonPow2,
		"piece_len_below_16k": hostilePieceLenTooSmall,
		"missing_pieces_root": hostileMissingPiecesRoot,
		"short_pieces_root":   hostileShortPiecesRoot,
	} {
		if _, _, _, vErr := validateCatalogSnapshotTorrent(raw); vErr == nil {
			t.Fatalf("SECURITY: validateCatalogSnapshotTorrent accepted hostile case %q", name)
		}
	}

	// Sign both v1 and v2 catalog snapshots with a real Ed25519 witness key for /api/v1/dht/catalog.
	witnessPub, witnessPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate witness key: %v", err)
	}
	trustedWitnesses := map[string]bool{hex.EncodeToString(witnessPub): true}
	signNow := time.Now().UTC()
	v1DHTRec, err := syndicate.SignCatalogDHTRecord(v1Pack.InfoHashV1, v1Pack.InfoHashV2, 1, 44, witnessPriv, signNow.Unix()-60, signNow)
	if err != nil {
		t.Fatalf("SignCatalogDHTRecord v1: %v", err)
	}
	v2DHTRec, err := syndicate.SignCatalogDHTRecord(v2Pack.InfoHashV1, v2Pack.InfoHashV2, 2, 59, witnessPriv, signNow.Unix()-30, signNow)
	if err != nil {
		t.Fatalf("SignCatalogDHTRecord v2: %v", err)
	}

	// Mock catalog server for full end-to-end SyncOnce lifecycle test (witness-enforced!).
	var srvMu sync.Mutex
	servedBytes := v1Pack.TorrentBytes
	servedDHT := v1DHTRec
	servedETag := `"catalog-v1"`
	servedStatus := http.StatusOK
	catalogReqs := 0
	var lastIfNoneMatch string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/swarm/endangered":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []catalog.Entry{}})
		case "/api/v1/dht/catalog":
			srvMu.Lock()
			rec := servedDHT
			srvMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"signed":     rec != nil,
				"dht_record": rec,
			})
		case "/api/v1/snapshot/catalog.torrent":
			srvMu.Lock()
			catalogReqs++
			lastIfNoneMatch = r.Header.Get("If-None-Match")
			st := servedStatus
			etag := servedETag
			body := servedBytes
			srvMu.Unlock()

			if st != http.StatusOK {
				http.Error(w, "upstream error", st)
				return
			}
			if etag != "" && r.Header.Get("If-None-Match") == etag {
				w.Header().Set("ETag", etag)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "application/x-bittorrent")
			if etag != "" {
				w.Header().Set("ETag", etag)
			}
			_, _ = w.Write(body)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	d, err := NewDaemon(Config{
		PeerID:            "catalog-seed-test-node",
		CatalogAPI:        srv.URL,
		DataDir:           dataDir,
		StorageBudget:     100_000_000,
		EnableEmbeddedP2P: true,
		ListenPort:        0,
		DisableUPnP:       true,
		SeedCatalog:       true,
		TrustedWitnesses:  trustedWitnesses,
		AllowUnverified:   false,
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	d.nowFn = func() time.Time { return now }

	// Step 1: Initial SyncOnce adopts v1 catalog snapshot.
	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("initial SyncOnce failed: %v", err)
	}
	snap1 := d.MetricsSnapshot()
	if !snap1.CatalogSeeding || snap1.CatalogInfoHashV2 != v1Pack.InfoHashV2 {
		t.Fatalf("expected catalog seeding v1 (%s), got seeding=%v ih=%q", v1Pack.InfoHashV2, snap1.CatalogSeeding, snap1.CatalogInfoHashV2)
	}
	savedPath := filepath.Join(dataDir, catalogSnapshotTorrentFilename)
	fi, err := os.Stat(savedPath)
	if err != nil {
		t.Fatalf("expected persisted %s: %v", savedPath, err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o644 {
		t.Fatalf("expected 0644 perms on %s, got %o", savedPath, fi.Mode().Perm())
	}
	savedRaw, err := os.ReadFile(savedPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, savedV2, err := torrentpack.VerifyTorrentInfoHashes(savedRaw); err != nil || savedV2 != v1Pack.InfoHashV2 {
		t.Fatalf("persisted catalog torrent hash mismatch: got %q err=%v want %q", savedV2, err, v1Pack.InfoHashV2)
	}
	prog1 := d.p2pEngine.Progress()
	if len(prog1) != 1 || !strings.EqualFold(prog1[0].InfoHash, v1Pack.InfoHashV1) {
		t.Fatalf("expected 1 active v1 catalog torrent in p2pEngine, got %+v", prog1)
	}

	// Step 2: Within the 6h (+ jitter) refresh window, SyncOnce MUST throttle and skip fetching catalog.torrent.
	d.catalogJitterFn = func(max time.Duration) time.Duration { return 30 * time.Minute }
	d.mu.Lock()
	d.catalogNextSyncAt = now.Add(catalogSnapshotRefreshInterval + 30*time.Minute)
	d.mu.Unlock()

	now = now.Add(6*time.Hour + 15*time.Minute)
	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("throttled SyncOnce failed: %v", err)
	}
	srvMu.Lock()
	reqsAfterThrottle := catalogReqs
	srvMu.Unlock()
	if reqsAfterThrottle != 1 {
		t.Fatalf("expected throttled SyncOnce within 6h+jitter window to skip catalog.torrent fetch (want 1 req, got %d)", reqsAfterThrottle)
	}

	// Step 3: After 6h+jitter elapses, SyncOnce sends If-None-Match and handles 304 Not Modified cleanly.
	now = now.Add(20 * time.Minute)
	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("304 SyncOnce failed: %v", err)
	}
	srvMu.Lock()
	reqsAfter304 := catalogReqs
	gotINM := lastIfNoneMatch
	srvMu.Unlock()
	if reqsAfter304 != 2 || gotINM != `"catalog-v1"` {
		t.Fatalf("expected conditional GET with If-None-Match=%q (reqs=%d gotINM=%q)", `"catalog-v1"`, reqsAfter304, gotINM)
	}
	if gotIH := d.MetricsSnapshot().CatalogInfoHashV2; gotIH != v1Pack.InfoHashV2 {
		t.Fatalf("expected v1 hash preserved after 304, got %q", gotIH)
	}

	// Step 4: Hostile torrent served on refresh is REJECTED without aborting SyncOnce or dropping v1!
	srvMu.Lock()
	servedBytes = hostileMultiFile.TorrentBytes
	servedETag = `"catalog-hostile"`
	srvMu.Unlock()
	now = now.Add(7 * time.Hour)
	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce must not abort on hostile catalog torrent: %v", err)
	}
	if gotIH := d.MetricsSnapshot().CatalogInfoHashV2; gotIH != v1Pack.InfoHashV2 {
		t.Fatalf("SECURITY: hostile torrent mutated active catalog hash to %q", gotIH)
	}
	progHostile := d.p2pEngine.Progress()
	if len(progHostile) != 1 || !strings.EqualFold(progHostile[0].InfoHash, v1Pack.InfoHashV1) {
		t.Fatalf("SECURITY: hostile torrent altered active p2pEngine torrents: %+v", progHostile)
	}

	// Step 5: Transient HTTP 500 on catalog.torrent must not abort SyncOnce or drop v1.
	srvMu.Lock()
	servedStatus = http.StatusInternalServerError
	srvMu.Unlock()
	now = now.Add(7 * time.Hour)
	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce must not abort on catalog.torrent HTTP 500: %v", err)
	}
	if gotIH := d.MetricsSnapshot().CatalogInfoHashV2; gotIH != v1Pack.InfoHashV2 {
		t.Fatalf("HTTP 500 unexpectedly dropped active catalog hash: %q", gotIH)
	}

	// Step 6: Valid updated v2 catalog snapshot replaces v1 and drops old v1 from p2pEngine!
	srvMu.Lock()
	servedStatus = http.StatusOK
	servedBytes = v2Pack.TorrentBytes
	servedDHT = v2DHTRec
	servedETag = `"catalog-v2"`
	srvMu.Unlock()
	now = now.Add(7 * time.Hour)
	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("v2 update SyncOnce failed: %v", err)
	}
	snap2 := d.MetricsSnapshot()
	if !snap2.CatalogSeeding || snap2.CatalogInfoHashV2 != v2Pack.InfoHashV2 {
		t.Fatalf("expected updated catalog v2 (%s), got seeding=%v ih=%q", v2Pack.InfoHashV2, snap2.CatalogSeeding, snap2.CatalogInfoHashV2)
	}
	prog2 := d.p2pEngine.Progress()
	if len(prog2) != 1 || !strings.EqualFold(prog2[0].InfoHash, v2Pack.InfoHashV1) {
		t.Fatalf("expected old v1 dropped and ONLY v2 active in p2pEngine, got %+v", prog2)
	}
	savedRaw2, err := os.ReadFile(savedPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, savedV2, err := torrentpack.VerifyTorrentInfoHashes(savedRaw2); err != nil || savedV2 != v2Pack.InfoHashV2 {
		t.Fatalf("expected persisted catalog-snapshot.torrent updated to v2, got %q err=%v", savedV2, err)
	}

	// Step 7: Restart recovery loads persisted catalog-snapshot.torrent before first SyncOnce.
	d.Close()
	dRestart, err := NewDaemon(Config{
		PeerID:            "catalog-seed-test-node",
		CatalogAPI:        srv.URL,
		DataDir:           dataDir,
		StorageBudget:     100_000_000,
		EnableEmbeddedP2P: true,
		ListenPort:        0,
		DisableUPnP:       true,
		SeedCatalog:       true,
		AllowUnverified:   true,
	})
	if err != nil {
		t.Fatalf("NewDaemon restart: %v", err)
	}
	defer dRestart.Close()
	if got := dRestart.MetricsSnapshot(); !got.CatalogSeeding || got.CatalogInfoHashV2 != v2Pack.InfoHashV2 {
		t.Fatalf("expected restart to resume v2 catalog snapshot, got seeding=%v ih=%q", got.CatalogSeeding, got.CatalogInfoHashV2)
	}

	// Step 8: Opt-out SeedCatalog=false never fetches /api/v1/snapshot/catalog.torrent.
	srvMu.Lock()
	reqsBeforeOptOut := catalogReqs
	srvMu.Unlock()
	dOptOut, err := NewDaemon(Config{
		PeerID:            "catalog-opt-out-node",
		CatalogAPI:        srv.URL,
		DataDir:           t.TempDir(),
		StorageBudget:     100_000_000,
		EnableEmbeddedP2P: true,
		ListenPort:        0,
		DisableUPnP:       true,
		SeedCatalog:       false,
		AllowUnverified:   true,
	})
	if err != nil {
		t.Fatalf("NewDaemon opt-out: %v", err)
	}
	defer dOptOut.Close()
	if err := dOptOut.SyncOnce(context.Background()); err != nil {
		t.Fatalf("opt-out SyncOnce failed: %v", err)
	}
	srvMu.Lock()
	reqsAfterOptOut := catalogReqs
	srvMu.Unlock()
	if reqsAfterOptOut != reqsBeforeOptOut {
		t.Fatalf("expected SeedCatalog=false to make 0 catalog.torrent requests, delta=%d", reqsAfterOptOut-reqsBeforeOptOut)
	}
	if dOptOut.MetricsSnapshot().CatalogSeeding {
		t.Fatal("expected CatalogSeeding=false when SeedCatalog is opted out")
	}
}

func TestMetricsEndpointsExposeCatalogSeedingTrackersAndDashboardBadge(t *testing.T) {
	clearOpenFaceProxyEnv(t)

	catPack := makeCatalogSnapshotTorrent(t, []byte("metrics-endpoint-catalog-snapshot-bytes"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/swarm/endangered":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []catalog.Entry{}})
		case "/api/v1/snapshot/catalog.torrent":
			w.Header().Set("Content-Type", "application/x-bittorrent")
			w.Header().Set("ETag", `"metrics-v1"`)
			_, _ = w.Write(catPack.TorrentBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	customTracker := "https://tracker.metrics-test.example/announce"
	d, err := NewDaemon(Config{
		PeerID:            "metrics-v050-node",
		CatalogAPI:        srv.URL,
		DataDir:           t.TempDir(),
		StorageBudget:     500_000_000,
		EnableEmbeddedP2P: true,
		ListenPort:        0,
		DisableUPnP:       true,
		Trackers:          []string{customTracker},
		SeedCatalog:       true,
		AllowUnverified:   true,
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer d.Close()

	h := d.MetricsHandler()

	// Before catalog sync: openface_seeder_catalog_seeding 0, badge hidden.
	recPromBefore := httptest.NewRecorder()
	h.ServeHTTP(recPromBefore, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9090/metrics", nil))
	if recPromBefore.Code != http.StatusOK {
		t.Fatalf("/metrics before sync status=%d", recPromBefore.Code)
	}
	if !strings.Contains(recPromBefore.Body.String(), "openface_seeder_catalog_seeding 0\n") {
		t.Fatalf("expected openface_seeder_catalog_seeding 0 before sync:\n%s", recPromBefore.Body.String())
	}
	if !strings.Contains(recPromBefore.Body.String(), "openface_seeder_trackers_total 1\n") {
		t.Fatalf("expected openface_seeder_trackers_total 1:\n%s", recPromBefore.Body.String())
	}
	recHTMLBefore := httptest.NewRecorder()
	h.ServeHTTP(recHTMLBefore, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9090/", nil))
	if strings.Contains(recHTMLBefore.Body.String(), "Catalog Snapshot") {
		t.Fatal("expected Catalog Snapshot chip hidden before catalog seeding is active")
	}

	// Sync once to activate catalog snapshot seeding.
	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}

	// 1. /api/stats exposes catalog_seeding, catalog_infohash_v2, and trackers.
	recJSON := httptest.NewRecorder()
	h.ServeHTTP(recJSON, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9090/api/stats", nil))
	if recJSON.Code != http.StatusOK {
		t.Fatalf("/api/stats status=%d", recJSON.Code)
	}
	var snap MetricsSnapshot
	if err := json.NewDecoder(recJSON.Body).Decode(&snap); err != nil {
		t.Fatalf("decode /api/stats: %v", err)
	}
	if !snap.CatalogSeeding || snap.CatalogInfoHashV2 != catPack.InfoHashV2 {
		t.Fatalf("unexpected /api/stats catalog fields: seeding=%v ih=%q want %q", snap.CatalogSeeding, snap.CatalogInfoHashV2, catPack.InfoHashV2)
	}
	foundCustom := false
	for _, tr := range snap.Trackers {
		if tr.URL == customTracker {
			foundCustom = true
			if tr.Scheme != "https" || tr.Status != "configured" || tr.TorrentCount < 1 {
				t.Fatalf("unexpected custom tracker status: %+v", tr)
			}
		}
	}
	if !foundCustom {
		t.Fatalf("expected %q in /api/stats trackers, got %+v", customTracker, snap.Trackers)
	}

	// 2. /metrics exposes openface_seeder_catalog_seeding 1 and openface_seeder_trackers_total.
	recPromAfter := httptest.NewRecorder()
	h.ServeHTTP(recPromAfter, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9090/metrics", nil))
	if recPromAfter.Code != http.StatusOK {
		t.Fatalf("/metrics after sync status=%d", recPromAfter.Code)
	}
	promBody := recPromAfter.Body.String()
	if !strings.Contains(promBody, "openface_seeder_catalog_seeding 1\n") {
		t.Fatalf("expected openface_seeder_catalog_seeding 1:\n%s", promBody)
	}
	if !strings.Contains(promBody, "openface_seeder_trackers_total ") {
		t.Fatalf("expected openface_seeder_trackers_total:\n%s", promBody)
	}

	// 3. / HTML dashboard renders read-only Catalog Snapshot badge, zero JS, strict CSP preserved.
	recHTMLAfter := httptest.NewRecorder()
	h.ServeHTTP(recHTMLAfter, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9090/", nil))
	if recHTMLAfter.Code != http.StatusOK {
		t.Fatalf("/ HTML status=%d", recHTMLAfter.Code)
	}
	htmlBody := recHTMLAfter.Body.String()
	if !strings.Contains(htmlBody, "Catalog Snapshot") || !strings.Contains(htmlBody, catPack.InfoHashV2[:12]) {
		t.Fatalf("expected Catalog Snapshot badge with short hash %q in HTML dashboard", catPack.InfoHashV2[:12])
	}
	if strings.Contains(strings.ToLower(htmlBody), "<script") {
		t.Fatal("SECURITY: HTML dashboard must remain strictly zero-JS")
	}
	if csp := recHTMLAfter.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
		t.Fatalf("SECURITY: strict CSP missing/altered: %q", csp)
	}

	// Ensure p2p.TrackerStatus type compiles cleanly as part of MetricsSnapshot.
	var _ []p2p.TrackerStatus = snap.Trackers
}

func TestSeedCatalogWitnessEnforcementRejectsUnsignedAndMismatched(t *testing.T) {
	clearOpenFaceProxyEnv(t)

	catPack := makeCatalogSnapshotTorrent(t, []byte("witness-enforced-catalog-snapshot-payload"))
	otherPack := makeCatalogSnapshotTorrent(t, []byte("different-catalog-snapshot-payload-for-mismatch"))

	trustedPub, trustedPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, roguePriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	trustedWitnesses := map[string]bool{hex.EncodeToString(trustedPub): true}
	now := time.Now().UTC()

	rogueRec, err := syndicate.SignCatalogDHTRecord(catPack.InfoHashV1, catPack.InfoHashV2, 1, 41, roguePriv, now.Unix()-40, now)
	if err != nil {
		t.Fatal(err)
	}
	mismatchedRec, err := syndicate.SignCatalogDHTRecord(otherPack.InfoHashV1, otherPack.InfoHashV2, 1, 47, trustedPriv, now.Unix()-30, now)
	if err != nil {
		t.Fatal(err)
	}
	validRec, err := syndicate.SignCatalogDHTRecord(catPack.InfoHashV1, catPack.InfoHashV2, 1, 41, trustedPriv, now.Unix()-20, now)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	dhtStatus := http.StatusOK
	var dhtRec *dhtkeep.Record

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/swarm/endangered":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []catalog.Entry{}})
		case "/api/v1/snapshot/catalog.torrent":
			w.Header().Set("Content-Type", "application/x-bittorrent")
			_, _ = w.Write(catPack.TorrentBytes)
		case "/api/v1/dht/catalog":
			mu.Lock()
			st := dhtStatus
			rec := dhtRec
			mu.Unlock()
			if st != http.StatusOK {
				http.Error(w, "unavailable", st)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"signed":     rec != nil,
				"dht_record": rec,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	d, err := NewDaemon(Config{
		PeerID:            "witness-catalog-test-node",
		CatalogAPI:        srv.URL,
		DataDir:           dataDir,
		StorageBudget:     100_000_000,
		EnableEmbeddedP2P: true,
		ListenPort:        0,
		DisableUPnP:       true,
		SeedCatalog:       true,
		TrustedWitnesses:  trustedWitnesses,
		AllowUnverified:   false,
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer d.Close()

	checkRefused := func(label string) {
		t.Helper()
		if err := d.SyncOnce(context.Background()); err != nil {
			t.Fatalf("%s: SyncOnce must not abort model seeding on unverified catalog snapshot: %v", label, err)
		}
		if snap := d.MetricsSnapshot(); snap.CatalogSeeding || snap.CatalogInfoHashV2 != "" {
			t.Fatalf("SECURITY (%s): unverified catalog snapshot was seeded: seeding=%v ih=%q", label, snap.CatalogSeeding, snap.CatalogInfoHashV2)
		}
		if prog := d.p2pEngine.Progress(); len(prog) != 0 {
			t.Fatalf("SECURITY (%s): unverified catalog torrent entered p2pEngine: %+v", label, prog)
		}
		if _, statErr := os.Stat(filepath.Join(dataDir, catalogSnapshotTorrentFilename)); !os.IsNotExist(statErr) {
			t.Fatalf("SECURITY (%s): unverified catalog snapshot was persisted to disk", label)
		}
	}

	// 1. Unsigned /api/v1/dht/catalog (dht_record == nil) -> refused.
	mu.Lock()
	dhtStatus = http.StatusOK
	dhtRec = nil
	mu.Unlock()
	checkRefused("unsigned")

	// 2. Signed by untrusted/rogue Ed25519 key -> refused.
	mu.Lock()
	dhtRec = rogueRec
	mu.Unlock()
	checkRefused("rogue_key")

	// 3. Signed by trusted witness key, but mismatched infohash_v2 -> refused.
	mu.Lock()
	dhtRec = mismatchedRec
	mu.Unlock()
	checkRefused("mismatched_infohash")

	// 4. Unreachable / HTTP 503 /api/v1/dht/catalog -> refused.
	mu.Lock()
	dhtStatus = http.StatusServiceUnavailable
	mu.Unlock()
	checkRefused("http_503")

	// 5. Valid trusted witness signature matching catalog.torrent -> accepted & seeded!
	mu.Lock()
	dhtStatus = http.StatusOK
	dhtRec = validRec
	mu.Unlock()
	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("valid witness SyncOnce failed: %v", err)
	}
	if snap := d.MetricsSnapshot(); !snap.CatalogSeeding || snap.CatalogInfoHashV2 != catPack.InfoHashV2 {
		t.Fatalf("expected witness-verified catalog snapshot to seed (%s), got seeding=%v ih=%q",
			catPack.InfoHashV2, snap.CatalogSeeding, snap.CatalogInfoHashV2)
	}
}

func TestSeedCatalogWinnerPinningAndMinFreeDiskGuard(t *testing.T) {
	clearOpenFaceProxyEnv(t)

	v1Pack := makeCatalogSnapshotTorrent(t, []byte("mirror-a-stale-catalog-snapshot-payload-v1"))
	v2Pack := makeCatalogSnapshotTorrent(t, []byte("mirror-b-fresh-catalog-snapshot-payload-v2-longer"))

	witnessPub, witnessPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	trustedWitnesses := map[string]bool{hex.EncodeToString(witnessPub): true}
	signNow := time.Now().UTC()
	v1DHTRec, err := syndicate.SignCatalogDHTRecord(v1Pack.InfoHashV1, v1Pack.InfoHashV2, 1, 42, witnessPriv, signNow.Unix()-60, signNow)
	if err != nil {
		t.Fatal(err)
	}
	v2DHTRec, err := syndicate.SignCatalogDHTRecord(v2Pack.InfoHashV1, v2Pack.InfoHashV2, 2, 49, witnessPriv, signNow.Unix()-10, signNow)
	if err != nil {
		t.Fatal(err)
	}

	var (
		mu             sync.Mutex
		mirrorADHTHits int
		mirrorBDHTHits int
		mirrorADHTRec  = v1DHTRec
		mirrorBDHTDown = false
	)

	// Primary mirrorA: 503 on catalog.torrent (forcing failover to mirrorB),
	// and serves stale v1DHTRec on /api/v1/dht/catalog.
	mirrorA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/swarm/endangered":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []catalog.Entry{}})
		case "/api/v1/snapshot/catalog.torrent":
			http.Error(w, "mirror A unavailable", http.StatusServiceUnavailable)
		case "/api/v1/dht/catalog":
			mu.Lock()
			mirrorADHTHits++
			rec := mirrorADHTRec
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"signed": true, "dht_record": rec})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mirrorA.Close()

	// Secondary mirrorB: serves v2 catalog.torrent + matching v2 /api/v1/dht/catalog.
	mirrorB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/swarm/endangered":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []catalog.Entry{}})
		case "/api/v1/snapshot/catalog.torrent":
			w.Header().Set("Content-Type", "application/x-bittorrent")
			w.Header().Set("ETag", `"mirror-b-v2"`)
			_, _ = w.Write(v2Pack.TorrentBytes)
		case "/api/v1/dht/catalog":
			mu.Lock()
			mirrorBDHTHits++
			down := mirrorBDHTDown
			mu.Unlock()
			if down {
				http.Error(w, "mirror B dht down", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"signed": true, "dht_record": v2DHTRec})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mirrorB.Close()

	// 1. --min-free-disk guard refuses catalog adoption & persistence when disk headroom is insufficient.
	dataDir := t.TempDir()
	const minFree = 10 << 20
	var availDisk int64 = minFree // exact floor -> insufficient for torrent + payload bytes
	d, err := NewDaemon(Config{
		PeerID:            "catalog-pin-disk-node",
		CatalogAPI:        mirrorA.URL,
		Mirrors:           []string{mirrorB.URL},
		DataDir:           dataDir,
		StorageBudget:     100_000_000,
		MinFreeDiskBytes:  minFree,
		EnableEmbeddedP2P: true,
		ListenPort:        0,
		DisableUPnP:       true,
		SeedCatalog:       true,
		TrustedWitnesses:  trustedWitnesses,
		AllowUnverified:   false,
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer d.Close()
	d.diskFreeFn = func(string) (int64, error) { return availDisk, nil }

	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce (low disk) failed: %v", err)
	}
	if snap := d.MetricsSnapshot(); snap.CatalogSeeding || snap.CatalogInfoHashV2 != "" {
		t.Fatalf("expected --min-free-disk to block catalog adoption, got seeding=%v ih=%q", snap.CatalogSeeding, snap.CatalogInfoHashV2)
	}
	if _, statErr := os.Stat(filepath.Join(dataDir, catalogSnapshotTorrentFilename)); !os.IsNotExist(statErr) {
		t.Fatal("expected --min-free-disk to prevent persisting catalog-snapshot.torrent")
	}

	// Verify winner pinning already worked during that witness check: mirrorB was queried, mirrorA was NOT!
	mu.Lock()
	aHits1, bHits1 := mirrorADHTHits, mirrorBDHTHits
	mu.Unlock()
	if aHits1 != 0 || bHits1 != 1 {
		t.Fatalf("expected /api/v1/dht/catalog pinned to winner mirrorB (mirrorA hits=%d mirrorB hits=%d)", aHits1, bHits1)
	}

	// 2. Once free disk exceeds MinFreeDiskBytes + neededBytes, adoption succeeds via winner mirrorB!
	availDisk = minFree + (1 << 20)
	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce (sufficient disk) failed: %v", err)
	}
	if snap := d.MetricsSnapshot(); !snap.CatalogSeeding || snap.CatalogInfoHashV2 != v2Pack.InfoHashV2 {
		t.Fatalf("expected catalog snapshot v2 seeded from pinned winner mirrorB, got seeding=%v ih=%q", snap.CatalogSeeding, snap.CatalogInfoHashV2)
	}
	mu.Lock()
	aHits2, bHits2 := mirrorADHTHits, mirrorBDHTHits
	mu.Unlock()
	if aHits2 != 0 || bHits2 != 2 {
		t.Fatalf("expected zero stale mirrorA /api/v1/dht/catalog hits when winner mirrorB is healthy (A=%d B=%d)", aHits2, bHits2)
	}

	// 3. Fallback when winner mirrorB fails /api/v1/dht/catalog (503) -> falls back to mirrorA!
	mu.Lock()
	mirrorBDHTDown = true
	mirrorADHTRec = v2DHTRec
	mu.Unlock()
	dFallback, err := NewDaemon(Config{
		PeerID:            "catalog-pin-fallback-node",
		CatalogAPI:        mirrorA.URL,
		Mirrors:           []string{mirrorB.URL},
		DataDir:           t.TempDir(),
		StorageBudget:     100_000_000,
		EnableEmbeddedP2P: true,
		ListenPort:        0,
		DisableUPnP:       true,
		SeedCatalog:       true,
		TrustedWitnesses:  trustedWitnesses,
		AllowUnverified:   false,
	})
	if err != nil {
		t.Fatalf("NewDaemon fallback: %v", err)
	}
	defer dFallback.Close()
	if err := dFallback.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce fallback failed: %v", err)
	}
	if snap := dFallback.MetricsSnapshot(); !snap.CatalogSeeding || snap.CatalogInfoHashV2 != v2Pack.InfoHashV2 {
		t.Fatalf("expected fallback /api/v1/dht/catalog verification to succeed, got seeding=%v ih=%q", snap.CatalogSeeding, snap.CatalogInfoHashV2)
	}
	mu.Lock()
	aHits3, bHits3 := mirrorADHTHits, mirrorBDHTHits
	mu.Unlock()
	if bHits3 != 3 || aHits3 != 1 {
		t.Fatalf("expected winner mirrorB tried first then mirrorA fallback (A=%d B=%d)", aHits3, bHits3)
	}
}
