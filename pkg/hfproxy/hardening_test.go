package hfproxy

import (
	"crypto/sha256"
	"encoding/hex"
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
