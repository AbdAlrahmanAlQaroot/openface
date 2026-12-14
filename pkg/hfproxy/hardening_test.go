package hfproxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/bencode"
	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func TestProxySingleFlightPreventsConcurrentCacheMissStampede(t *testing.T) {
	payload := []byte(`{"architectures":["Qwen3ForCausalLM"],"stampede":"prevented"}`)
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	var upstreamGETs atomic.Int32
	mockTransport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		if r.Method == http.MethodHead {
			rec.WriteHeader(http.StatusMethodNotAllowed)
			return rec.Result(), nil
		}
		upstreamGETs.Add(1)
		time.Sleep(60 * time.Millisecond) // Hold request open so concurrent callers collide on cachePath
		rec.WriteHeader(http.StatusOK)
		_, _ = rec.Write(payload)
		return rec.Result(), nil
	})

	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/stampede-test",
		RepoType:       "model",
		Revision:       "rev1",
		InfoHashV1:     strings.Repeat("1", 40),
		InfoHashV2:     strings.Repeat("2", 64),
		MagnetURI:      "magnet:?xt=urn:btmh:1220" + strings.Repeat("2", 64),
		WebSeeds:       []string{"https://webseed.example/"},
		TotalSizeBytes: int64(len(payload)),
		PieceLength:    262144,
		Files: []manifest.FileEntry{
			{Path: "config.json", SizeBytes: int64(len(payload)), SHA256: wantSHA, Format: "json"},
		},
		Security: manifest.SecurityAudit{Status: "safe"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	cacheDir := t.TempDir()
	srv, err := NewServer("", cacheDir, store)
	if err != nil {
		t.Fatal(err)
	}
	srv.HTTPClient = &http.Client{Transport: mockTransport}
	h := srv.Handler()

	const callers = 8
	var wg sync.WaitGroup
	var missCount, hitCount atomic.Int32
	errs := make(chan string, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8081/org/stampede-test/resolve/rev1/config.json", nil))
			if rec.Code != http.StatusOK {
				errs <- "unexpected status"
				return
			}
			if rec.Body.String() != string(payload) {
				errs <- "body mismatch"
				return
			}
			switch rec.Header().Get("X-OpenFace-Cache") {
			case "MISS-VERIFIED":
				missCount.Add(1)
			case "HIT":
				hitCount.Add(1)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatalf("concurrent caller error: %s", msg)
	}
	if gets := upstreamGETs.Load(); gets != 1 {
		t.Fatalf("singleflight failed: expected exactly 1 upstream GET across %d concurrent requests, got %d", callers, gets)
	}
	if missCount.Load() != 1 || hitCount.Load() != callers-1 {
		t.Fatalf("expected 1 MISS-VERIFIED + %d HIT, got miss=%d hit=%d", callers-1, missCount.Load(), hitCount.Load())
	}

	// Verify atomic .sha256 sidecar written cleanly with zero leftover temp files.
	sidecarPath := filepath.Join(cacheDir, "model", "org--stampede-test", "rev1", "config.json.sha256")
	rawSidecar, err := os.ReadFile(sidecarPath)
	if err != nil || strings.TrimSpace(string(rawSidecar)) != wantSHA {
		t.Fatalf("unexpected sidecar: err=%v content=%q want=%s", err, string(rawSidecar), wantSHA)
	}
	srv.fetchLockMu.Lock()
	leakedLocks := len(srv.fetchLocks)
	srv.fetchLockMu.Unlock()
	if leakedLocks != 0 {
		t.Fatalf("expected 0 leaked path locks after requests complete, got %d", leakedLocks)
	}
}

func TestProxyEscapesFilePathSegmentsInCandidateAndHFURLs(t *testing.T) {
	payload := []byte("special-file-bytes")
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])
	specialPath := "weights/shard #1 copy.bin"
	wantEscapedPath := "weights/shard%20%231%20copy.bin"

	var mu sync.Mutex
	var requestedRawURLs []string
	mockTransport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		requestedRawURLs = append(requestedRawURLs, r.URL.EscapedPath())
		mu.Unlock()
		rec := httptest.NewRecorder()
		if r.Method == http.MethodHead {
			rec.WriteHeader(http.StatusMethodNotAllowed)
			return rec.Result(), nil
		}
		// Force WebSeed 404 so proxy also hits fallback HF URL (lets us inspect BOTH URLs!).
		if r.URL.Host == "webseed.example" {
			rec.WriteHeader(http.StatusNotFound)
			return rec.Result(), nil
		}
		rec.WriteHeader(http.StatusOK)
		_, _ = rec.Write(payload)
		return rec.Result(), nil
	})

	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/escape-test",
		RepoType:       "model",
		Revision:       "rev1",
		InfoHashV1:     strings.Repeat("3", 40),
		InfoHashV2:     strings.Repeat("4", 64),
		MagnetURI:      "magnet:?xt=urn:btmh:1220" + strings.Repeat("4", 64),
		WebSeeds:       []string{"https://webseed.example/"},
		TotalSizeBytes: int64(len(payload)),
		PieceLength:    262144,
		Files: []manifest.FileEntry{
			{Path: specialPath, SizeBytes: int64(len(payload)), SHA256: wantSHA, Format: "bin"},
		},
		Security: manifest.SecurityAudit{Status: "safe"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer("", t.TempDir(), store)
	if err != nil {
		t.Fatal(err)
	}
	srv.HTTPClient = &http.Client{Transport: mockTransport}
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8081/org/escape-test/resolve/rev1/"+wantEscapedPath, nil))
	if rec.Code != http.StatusOK || rec.Body.String() != string(payload) {
		t.Fatalf("expected 200 for escaped special path, got status=%d body=%q", rec.Code, rec.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	sawWebSeedEscaped := false
	sawHFEscaped := false
	for _, ep := range requestedRawURLs {
		if ep == "/"+wantEscapedPath {
			sawWebSeedEscaped = true
		}
		if ep == "/org/escape-test/resolve/rev1/"+wantEscapedPath {
			sawHFEscaped = true
		}
	}
	if !sawWebSeedEscaped || !sawHFEscaped {
		t.Fatalf("expected properly escaped WebSeed and HF paths (%s), got requested paths: %v", wantEscapedPath, requestedRawURLs)
	}
}

func TestProxyLookupTorrentBytesSanitizesBeforeDiskWrite(t *testing.T) {
	payload := []byte(`{"model":"sanitized-torrent-test"}`)
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "config.json",
			Size:    int64(len(payload)),
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(payload)), nil
			},
		},
	}, torrentpack.PackOptions{
		Name:        "org--sanitize-proxy@rev1",
		PieceLength: 16 * 1024,
	})
	if err != nil {
		t.Fatalf("PackStream: %v", err)
	}

	// Inject hostile outer metadata while preserving the cryptographic info dict (and infohash_v2).
	decoded, err := bencode.Unmarshal(pack.TorrentBytes)
	if err != nil {
		t.Fatalf("bencode.Unmarshal: %v", err)
	}
	root := decoded.(map[string]any)
	root["nodes"] = []any{
		[]any{"169.254.169.254", int64(53)},
		[]any{"127.0.0.1", int64(6881)},
	}
	root["announce"] = "http://192.168.1.1:6969/announce"
	root["announce-list"] = []any{
		[]any{"http://evil-tracker.example/announce"},
		[]any{"udp://127.0.0.1:6969/announce"},
	}
	root["url-list"] = []any{
		"https://169.254.169.254/latest/meta-data/",
		"http://openface.co/ws/cleartext/",
		"https://openface.co/ws/model/org/sanitize-proxy/rev1/",
	}
	hostileTorrent, err := bencode.Marshal(root)
	if err != nil {
		t.Fatalf("bencode.Marshal(hostile): %v", err)
	}

	// Verify test setup: hostile torrent still matches pack.InfoHashV2 yet fails ValidateTorrentOuterDict.
	if _, gotV2, err := torrentpack.VerifyTorrentInfoHashes(hostileTorrent); err != nil || !strings.EqualFold(gotV2, pack.InfoHashV2) {
		t.Fatalf("test setup error: hostile torrent infohash mismatch: got=%s want=%s err=%v", gotV2, pack.InfoHashV2, err)
	}
	if err := p2p.ValidateTorrentOuterDict(hostileTorrent); err == nil {
		t.Fatal("test setup error: expected hostile torrent to fail ValidateTorrentOuterDict")
	}

	cacheDir := t.TempDir()
	srv, err := NewServer("https://openface.co", cacheDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var served []byte
	served = hostileTorrent
	srv.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(served)),
				Request:    r,
			}, nil
		}),
	}

	got := srv.lookupTorrentBytes(context.Background(), pack.InfoHashV2)
	if len(got) == 0 {
		t.Fatal("expected sanitized torrent bytes from lookupTorrentBytes")
	}

	diskPath := filepath.Join(cacheDir, "_torrents", pack.InfoHashV2+".torrent")
	diskBytes, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("expected cached torrent on disk at %s: %v", diskPath, err)
	}
	if err := p2p.ValidateTorrentOuterDict(diskBytes); err != nil {
		t.Fatalf("SECURITY: cached .torrent on disk failed ValidateTorrentOuterDict: %v", err)
	}
	gotV1, gotV2, err := torrentpack.VerifyTorrentInfoHashes(diskBytes)
	if err != nil || !strings.EqualFold(gotV2, pack.InfoHashV2) || !strings.EqualFold(gotV1, pack.InfoHashV1) {
		t.Fatalf("sanitized disk .torrent altered infohashes: got=(%s,%s) want=(%s,%s) err=%v",
			gotV1, gotV2, pack.InfoHashV1, pack.InfoHashV2, err)
	}

	diskDecoded, err := bencode.Unmarshal(diskBytes)
	if err != nil {
		t.Fatalf("bencode.Unmarshal(diskBytes): %v", err)
	}
	diskRoot, ok := diskDecoded.(map[string]any)
	if !ok {
		t.Fatalf("expected bencode dict on disk, got %T", diskDecoded)
	}
	if _, hasNodes := diskRoot["nodes"]; hasNodes {
		t.Fatalf("SECURITY: hostile nodes persisted to disk cache: %v", diskRoot["nodes"])
	}
	diskStr := string(diskBytes)
	for _, forbidden := range []string{
		"169.254.169.254",
		"192.168.1.1",
		"127.0.0.1",
		"evil-tracker.example",
		"http://openface.co/ws/cleartext/",
	} {
		if strings.Contains(diskStr, forbidden) {
			t.Fatalf("SECURITY: hostile metadata %q leaked into cached .torrent on disk", forbidden)
		}
	}
	if !strings.Contains(diskStr, "https://openface.co/ws/model/org/sanitize-proxy/rev1/") {
		t.Fatal("expected safe HTTPS url-list entry to be preserved in cached .torrent")
	}

	// Fail-closed test: an unsanitizable malformed outer dict (wrong-typed "announce" integer)
	// with matching infohash_v2 MUST be rejected and NEVER written to disk.
	_ = os.Remove(diskPath)
	badDecoded, _ := bencode.Unmarshal(pack.TorrentBytes)
	badRoot := badDecoded.(map[string]any)
	badRoot["announce"] = int64(99999)
	unsanitizable, err := bencode.Marshal(badRoot)
	if err != nil {
		t.Fatalf("bencode.Marshal(unsanitizable): %v", err)
	}
	served = unsanitizable
	if gotBad := srv.lookupTorrentBytes(context.Background(), pack.InfoHashV2); len(gotBad) != 0 {
		t.Fatalf("SECURITY: lookupTorrentBytes returned bytes for unsanitizable outer torrent (len=%d)", len(gotBad))
	}
	if _, statErr := os.Stat(diskPath); !os.IsNotExist(statErr) {
		t.Fatalf("SECURITY: unsanitizable torrent was written to disk (statErr=%v)", statErr)
	}

	// Pre-existing dirty cached .torrent on disk is also sanitized on read and healed on disk.
	if err := os.MkdirAll(filepath.Dir(diskPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(diskPath, hostileTorrent, 0o600); err != nil {
		t.Fatal(err)
	}
	healed := srv.lookupTorrentBytes(context.Background(), pack.InfoHashV2)
	if len(healed) == 0 {
		t.Fatal("expected sanitized bytes when reading pre-existing dirty cached .torrent")
	}
	if err := p2p.ValidateTorrentOuterDict(healed); err != nil {
		t.Fatalf("SECURITY: returned bytes from dirty disk cache failed ValidateTorrentOuterDict: %v", err)
	}
	healedDisk, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("read healed disk cache: %v", err)
	}
	if err := p2p.ValidateTorrentOuterDict(healedDisk); err != nil {
		t.Fatalf("SECURITY: healed disk cache still failed ValidateTorrentOuterDict: %v", err)
	}
}
