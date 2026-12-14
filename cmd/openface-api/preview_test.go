package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func sha256HexBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func setupPreviewTestStore(t *testing.T, readmeBytes []byte) (*catalog.Store, string) {
	t.Helper()
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "README.md",
			Size:    int64(len(readmeBytes)),
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(readmeBytes)), nil
			},
		},
	}, torrentpack.PackOptions{Name: "Qwen--Qwen3-0.6B-FP8@rev1"})
	if err != nil {
		t.Fatal(err)
	}
	licenseBytes := []byte("Apache License 2.0\n")
	bigSHA := sha256HexBytes([]byte("placeholder-oversized"))

	_, err = store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen3-0.6B-FP8",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes + 600_000,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
		WebSeeds: []string{
			"https://openface.co/ws/model/Qwen/Qwen3-0.6B-FP8/rev1/",
			"https://cdn.example.org/models/qwen3-0.6b-fp8/",
		},
		Files: []manifest.FileEntry{
			{Path: "README.md", SizeBytes: int64(len(readmeBytes)), SHA256: sha256HexBytes(readmeBytes)},
			{Path: "LICENSE", SizeBytes: int64(len(licenseBytes)), SHA256: sha256HexBytes(licenseBytes)},
			{Path: "model.safetensors", SizeBytes: 1024, SHA256: sha256HexBytes([]byte("weights"))},
			{Path: "huge.json", SizeBytes: maxPreviewBytes + 1, SHA256: bigSHA},
			{Path: "nohash.txt", SizeBytes: 12, SHA256: ""},
			{Path: "page.html", SizeBytes: 32, SHA256: sha256HexBytes([]byte("<script>alert(1)</script>"))},
		},
	}, pack.TorrentBytes)
	if err != nil {
		t.Fatal(err)
	}
	return store, sha256HexBytes(readmeBytes)
}

func TestPreviewVerifiedSHA256CacheHeadersAndSingleflight(t *testing.T) {
	readme := []byte("# Qwen3-0.6B-FP8\n<script>alert('xss')</script>\nVerified OpenFace archive.\n")
	store, wantSHA := setupPreviewTestStore(t, readme)

	var upstreamCalls atomic.Int32
	var seenURLs sync.Map
	gate := make(chan struct{})

	mockClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			upstreamCalls.Add(1)
			seenURLs.Store(req.URL.String(), true)
			// Verify self-referential /ws/ WebSeed on openface.co was skipped!
			if strings.Contains(req.URL.Host, "openface.co") {
				t.Errorf("self-referential /ws/ URL on openface.co should have been skipped: %s", req.URL.String())
			}
			<-gate
			return &http.Response{
				StatusCode:    http.StatusOK,
				ContentLength: int64(len(readme)),
				Header:        http.Header{"Content-Type": []string{"text/html"}}, // hostile upstream Content-Type!
				Body:          io.NopCloser(bytes.NewReader(readme)),
			}, nil
		}),
	}

	h := buildRouter(store, "", apiConfig{
		upstreamHF:        "https://huggingface.co",
		previewHTTPClient: mockClient,
	})

	// 1. Concurrent singleflight test: 8 concurrent viewers -> strictly 1 upstream fetch!
	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path=README.md", nil)
			req.Host = "openface.co"
			req.RemoteAddr = fmt.Sprintf("198.51.100.%d:12345", idx+1)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				errs <- fmt.Errorf("caller %d status=%d body=%s", idx, rec.Code, rec.Body.String())
				return
			}
			if !bytes.Equal(rec.Body.Bytes(), readme) {
				errs <- fmt.Errorf("caller %d body mismatch", idx)
				return
			}
			// Verify hardened response headers override hostile upstream Content-Type!
			if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
				errs <- fmt.Errorf("expected text/plain; charset=utf-8, got %q", ct)
				return
			}
			if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				errs <- fmt.Errorf("missing nosniff header")
				return
			}
			if csp := rec.Header().Get("Content-Security-Policy"); csp != "default-src 'none'; sandbox" {
				errs <- fmt.Errorf("unexpected CSP: %q", csp)
				return
			}
			if rec.Header().Get("X-OpenFace-SHA256") != wantSHA {
				errs <- fmt.Errorf("unexpected X-OpenFace-SHA256: %q", rec.Header().Get("X-OpenFace-SHA256"))
				return
			}
			if rec.Header().Get("X-OpenFace-Verified") != "true" {
				errs <- fmt.Errorf("missing X-OpenFace-Verified=true")
				return
			}
			if rec.Header().Get("Cache-Control") != "public, max-age=3600" {
				errs <- fmt.Errorf("unexpected Cache-Control: %q", rec.Header().Get("Cache-Control"))
				return
			}
		}(i)
	}
	time.Sleep(25 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := upstreamCalls.Load(); got != 1 {
		t.Fatalf("expected singleflight to collapse %d concurrent viewers into 1 upstream fetch, got %d", callers, got)
	}
	if _, ok := seenURLs.Load("https://cdn.example.org/models/qwen3-0.6b-fp8/README.md"); !ok {
		t.Fatalf("expected external HTTPS WebSeed to be preferred over HF fallback")
	}

	// 2. Subsequent request hits LRU cache (zero additional upstream fetches).
	reqHit := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path=README.md", nil)
	reqHit.Host = "openface.co"
	reqHit.RemoteAddr = "198.51.100.99:5555"
	recHit := httptest.NewRecorder()
	h.ServeHTTP(recHit, reqHit)
	if recHit.Code != http.StatusOK || upstreamCalls.Load() != 1 {
		t.Fatalf("expected LRU cache hit (code=%d calls=%d)", recHit.Code, upstreamCalls.Load())
	}

	// 3. Even when cached, .onion requests MUST return 503 BEFORE cache lookup to eliminate
	//    dual-homed cache-existence oracles while making ZERO outbound requests!
	reqOnionHit := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path=README.md", nil)
	reqOnionHit.Host = "openface777777777777777777777777777777777777777777777777ad.onion:8080"
	reqOnionHit.RemoteAddr = "198.51.100.100:5555"
	recOnionHit := httptest.NewRecorder()
	h.ServeHTTP(recOnionHit, reqOnionHit)
	if recOnionHit.Code != http.StatusServiceUnavailable || upstreamCalls.Load() != 1 {
		t.Fatalf("SECURITY: .onion request must return 503 even on warm cache (no cache oracle): code=%d calls=%d", recOnionHit.Code, upstreamCalls.Load())
	}
}

func TestPreviewSecurityGuardrails(t *testing.T) {
	readme := []byte("clean verified markdown content")
	store, _ := setupPreviewTestStore(t, readme)

	var upstreamCalls atomic.Int32
	poisoned := atomic.Bool{}
	poisoned.Store(true)

	mockClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			upstreamCalls.Add(1)
			body := readme
			if poisoned.Load() {
				body = []byte("POISONED TAMPERED BYTES BY MITM")
			}
			return &http.Response{
				StatusCode:    http.StatusOK,
				ContentLength: int64(len(body)),
				Body:          io.NopCloser(bytes.NewReader(body)),
			}, nil
		}),
	}

	h := buildRouter(store, "", apiConfig{
		upstreamHF:        "https://huggingface.co",
		previewHTTPClient: mockClient,
	})

	// 1. Disallowed binary / active browser extensions rejected with 415 and ZERO upstream calls.
	for _, badFile := range []string{"model.safetensors", "weights.gguf", "pytorch_model.bin", "ckpt.pt", "page.html", "evil.js", "xss.svg"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path="+badFile, nil)
		req.RemoteAddr = "203.0.113.10:1111"
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("expected 415 for %q, got %d (%s)", badFile, rec.Code, rec.Body.String())
		}
	}

	// 2. Oversized (> 512 KiB) file rejected with 413 Payload Too Large and ZERO upstream calls.
	recBig := httptest.NewRecorder()
	reqBig := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path=huge.json", nil)
	reqBig.RemoteAddr = "203.0.113.11:1111"
	h.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >512 KiB file, got %d (%s)", recBig.Code, recBig.Body.String())
	}

	// 3. Path traversal, leading slash, backslash, control chars, and .pad/ rejected with 400 and ZERO upstream calls.
	for _, badPath := range []string{
		"../etc/passwd",
		"sub/../../README.md",
		"/README.md",
		`sub\README.md`,
		"README.md%00.txt",
		".pad/1024",
		"dir/.pad/64",
		"",
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path="+badPath, nil)
		req.RemoteAddr = "203.0.113.12:1111"
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for unsafe path %q, got %d (%s)", badPath, rec.Code, rec.Body.String())
		}
	}

	// 4. File without SHA-256 in manifest rejected with 422 and ZERO upstream calls.
	recNoHash := httptest.NewRecorder()
	reqNoHash := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path=nohash.txt", nil)
	reqNoHash.RemoteAddr = "203.0.113.13:1111"
	h.ServeHTTP(recNoHash, reqNoHash)
	if recNoHash.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for hashless file, got %d (%s)", recNoHash.Code, recNoHash.Body.String())
	}

	// 5. .onion Host header (with or without port) returns 503 with exact JSON error and ZERO upstream calls!
	for _, onionHost := range []string{"openfaceabc123.onion", "openfaceabc123.onion:8080", "OPENFACEABC123.ONION."} {
		recOnion := httptest.NewRecorder()
		reqOnion := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path=README.md", nil)
		reqOnion.Host = onionHost
		reqOnion.RemoteAddr = "203.0.113.14:1111"
		h.ServeHTTP(recOnion, reqOnion)
		if recOnion.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 for .onion host %q, got %d (%s)", onionHost, recOnion.Code, recOnion.Body.String())
		}
		var errBody map[string]string
		if err := json.Unmarshal(recOnion.Body.Bytes(), &errBody); err != nil {
			t.Fatalf("decode onion error JSON: %v", err)
		}
		if errBody["error"] != previewOnionErrMsg {
			t.Fatalf("unexpected onion error message: got %q want %q", errBody["error"], previewOnionErrMsg)
		}
	}

	if upstreamCalls.Load() != 0 {
		t.Fatalf("SECURITY: rejected/onion requests must make ZERO outbound HTTP requests, got %d", upstreamCalls.Load())
	}

	// 6. --preview-offline-only blocks uncached clearnet requests too (503, ZERO upstream calls).
	hOffline := buildRouter(store, "", apiConfig{
		upstreamHF:         "https://huggingface.co",
		previewOfflineOnly: true,
		previewHTTPClient:  mockClient,
	})
	recOff := httptest.NewRecorder()
	reqOff := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path=README.md", nil)
	reqOff.Host = "openface.co"
	hOffline.ServeHTTP(recOff, reqOff)
	if recOff.Code != http.StatusServiceUnavailable || upstreamCalls.Load() != 0 {
		t.Fatalf("expected 503 with 0 outbound calls in offline-only mode, got code=%d calls=%d", recOff.Code, upstreamCalls.Load())
	}

	// 7. Poisoned upstream bytes MUST be rejected with 502 Bad Gateway and NEVER cached!
	recPoison := httptest.NewRecorder()
	reqPoison := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path=README.md", nil)
	reqPoison.Host = "openface.co"
	reqPoison.RemoteAddr = "203.0.113.20:1111"
	h.ServeHTTP(recPoison, reqPoison)
	if recPoison.Code != http.StatusBadGateway {
		t.Fatalf("SECURITY: poisoned upstream bytes MUST return 502 Bad Gateway, got %d (%s)", recPoison.Code, recPoison.Body.String())
	}
	if strings.Contains(recPoison.Body.String(), "POISONED") {
		t.Fatalf("SECURITY: poisoned bytes must never be echoed in error response")
	}

	// After upstream returns authentic bytes, retry MUST succeed (proving poisoned bytes were never cached!).
	poisoned.Store(false)
	recGood := httptest.NewRecorder()
	reqGood := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path=README.md", nil)
	reqGood.Host = "openface.co"
	reqGood.RemoteAddr = "203.0.113.21:1111"
	h.ServeHTTP(recGood, reqGood)
	if recGood.Code != http.StatusOK || !bytes.Equal(recGood.Body.Bytes(), readme) {
		t.Fatalf("expected clean retry to succeed after poisoned attempt was not cached: code=%d body=%q", recGood.Code, recGood.Body.String())
	}
}

func TestPreviewRateLimiterBurstAndExactNamesAndDatasetFallback(t *testing.T) {
	dsFile := []byte("col1,col2\n1,2\n")
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "sample.csv", Size: int64(len(dsFile)), Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(dsFile)), nil
		}},
	}, torrentpack.PackOptions{Name: "HuggingFaceFW--demo-ds@rev42"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "HuggingFaceFW/demo-ds",
		RepoType:       "dataset",
		Revision:       "rev42",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
		Files: []manifest.FileEntry{
			{Path: "sample.csv", SizeBytes: int64(len(dsFile)), SHA256: sha256HexBytes(dsFile)},
		},
	}, pack.TorrentBytes)
	if err != nil {
		t.Fatal(err)
	}

	var requestedURL string
	mockClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			requestedURL = req.URL.String()
			return &http.Response{
				StatusCode:    http.StatusOK,
				ContentLength: int64(len(dsFile)),
				Body:          io.NopCloser(bytes.NewReader(dsFile)),
			}, nil
		}),
	}

	h := buildRouter(store, "", apiConfig{
		upstreamHF:        "https://huggingface.co",
		previewHTTPClient: mockClient,
	})

	// Dataset fallback URL uses /datasets/{org}/{repo}/resolve/{rev}/{path}.
	// Also test burst=15 rate limit: 15 immediate requests succeed, 16th returns 429!
	for i := 0; i < 15; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/preview/dataset/HuggingFaceFW/demo-ds?path=sample.csv", nil)
		req.RemoteAddr = "192.0.2.55:9000"
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("burst request %d expected 200, got %d (%s)", i+1, rec.Code, rec.Body.String())
		}
	}
	if requestedURL != "https://huggingface.co/datasets/HuggingFaceFW/demo-ds/resolve/rev42/sample.csv" {
		t.Fatalf("unexpected dataset fallback URL: %q", requestedURL)
	}

	rec16 := httptest.NewRecorder()
	req16 := httptest.NewRequest(http.MethodGet, "/api/v1/preview/dataset/HuggingFaceFW/demo-ds?path=sample.csv", nil)
	req16.RemoteAddr = "192.0.2.55:9000"
	h.ServeHTTP(rec16, req16)
	if rec16.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after exceeding burst 15, got %d", rec16.Code)
	}

	// Verify exact extensionless filenames are allowed by allowlist helper.
	for _, okName := range []string{"README", "LICENSE", "NOTICE", ".gitattributes", "docs/README.MD", "chat.jinja", "config.toml"} {
		if !isAllowedPreviewFile(okName) {
			t.Fatalf("expected %q to be allowed for preview", okName)
		}
	}

	// Verify bounded LRU cache enforces byte cap strictly.
	cache := newPreviewLRUCache(300)
	cache.put("k1", bytes.Repeat([]byte("a"), 100))
	cache.put("k2", bytes.Repeat([]byte("b"), 100))
	if _, ok := cache.get("k1"); ok {
		t.Fatalf("expected k1 to be evicted when k2 exceeded 300-byte cache cap")
	}
	if _, ok := cache.get("k2"); !ok {
		t.Fatalf("expected k2 to remain in LRU cache")
	}
}

func TestPreviewProxyOnionHeadersUnverifiedRejectionAndConcurrencyCap(t *testing.T) {
	readme := []byte("# Audited Preview\n")
	store, _ := setupPreviewTestStore(t, readme)

	// Add an UNVERIFIED entry (HasTorrentBlob == false) that STILL has Manifest.Files with valid SHA-256!
	unverifiedBody := []byte("unverified placeholder readme")
	_, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Unverified-With-Files",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: int64(len(unverifiedBody)),
		InfoHashV2:     strings.Repeat("5", 64),
		Files: []manifest.FileEntry{
			{Path: "README.md", SizeBytes: int64(len(unverifiedBody)), SHA256: sha256HexBytes(unverifiedBody)},
		},
	}, nil) // nil torrentBytes -> HasTorrentBlob == false!
	if err != nil {
		t.Fatal(err)
	}

	var upstreamCalls atomic.Int32
	mockClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			upstreamCalls.Add(1)
			return &http.Response{
				StatusCode:    http.StatusOK,
				ContentLength: int64(len(readme)),
				Body:          io.NopCloser(bytes.NewReader(readme)),
			}, nil
		}),
	}
	h := buildRouter(store, "", apiConfig{
		upstreamHF:        "https://huggingface.co",
		previewHTTPClient: mockClient,
	})

	// 1. Unverified entry (HasTorrentBlob == false) with Manifest.Files MUST return 404 (never fetched or verified!).
	recUnver := httptest.NewRecorder()
	reqUnver := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Unverified-With-Files?path=README.md", nil)
	reqUnver.Host = "openface.co"
	reqUnver.RemoteAddr = "198.51.100.1:9000"
	h.ServeHTTP(recUnver, reqUnver)
	if recUnver.Code != http.StatusNotFound || upstreamCalls.Load() != 0 {
		t.Fatalf("SECURITY: unverified entry must return 404 with 0 fetches, got code=%d calls=%d", recUnver.Code, upstreamCalls.Load())
	}

	// 2. Warm cache on clearnet first, then verify proxy .onion headers (X-Forwarded-Host & Forwarded)
	//    unconditionally return 503 BEFORE cache lookup even when r.Host is an internal host!
	recWarm := httptest.NewRecorder()
	reqWarm := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path=README.md", nil)
	reqWarm.Host = "openface.co"
	reqWarm.RemoteAddr = "198.51.100.2:9000"
	h.ServeHTTP(recWarm, reqWarm)
	if recWarm.Code != http.StatusOK || upstreamCalls.Load() != 1 {
		t.Fatalf("warm clearnet preview failed: code=%d calls=%d", recWarm.Code, upstreamCalls.Load())
	}

	proxyCases := []struct {
		name   string
		header string
		value  string
	}{
		{"X-Forwarded-Host single", "X-Forwarded-Host", "openface777.onion"},
		{"X-Forwarded-Host list", "X-Forwarded-Host", "openface.co, openface777.onion:8080"},
		{"Forwarded unquoted", "Forwarded", "for=192.0.2.1;proto=http;host=openface777.onion"},
		{"Forwarded quoted port", "Forwarded", `for=192.0.2.1;host="OPENFACE777.ONION:80";proto=http`},
	}
	for i, tc := range proxyCases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path=README.md", nil)
		req.Host = "openface-api:8080" // internal reverse-proxy backend host
		req.Header.Set(tc.header, tc.value)
		req.RemoteAddr = fmt.Sprintf("198.51.100.%d:9000", 10+i)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("SECURITY (%s): expected 503 for .onion proxy header even on warm cache, got %d", tc.name, rec.Code)
		}
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("SECURITY: .onion proxy requests triggered outbound fetch: calls=%d", upstreamCalls.Load())
	}

	// 3. Global upstream concurrency semaphore (capacity 24): 25th distinct in-flight fetch returns 503!
	files25 := make([]manifest.FileEntry, 25)
	bodies25 := make(map[string][]byte, 25)
	for i := 0; i < 25; i++ {
		name := fmt.Sprintf("doc-%02d.txt", i)
		b := []byte(fmt.Sprintf("verified payload %02d", i))
		bodies25[name] = b
		files25[i] = manifest.FileEntry{Path: name, SizeBytes: int64(len(b)), SHA256: sha256HexBytes(b)}
	}
	pack25, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "doc-00.txt", Size: int64(len(bodies25["doc-00.txt"])), Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bodies25["doc-00.txt"])), nil
		}},
	}, torrentpack.PackOptions{Name: "Qwen--SemCap@rev1"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/SemCap",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack25.TotalBytes,
		PieceLength:    pack25.PieceLength,
		InfoHashV1:     pack25.InfoHashV1,
		InfoHashV2:     pack25.InfoHashV2,
		MagnetURI:      pack25.MagnetURI,
		Files:          files25,
	}, pack25.TorrentBytes)
	if err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{}, 25)
	release := make(chan struct{})
	slowClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			started <- struct{}{}
			<-release
			parts := strings.Split(req.URL.Path, "/")
			name := parts[len(parts)-1]
			b := bodies25[name]
			return &http.Response{
				StatusCode:    http.StatusOK,
				ContentLength: int64(len(b)),
				Body:          io.NopCloser(bytes.NewReader(b)),
			}, nil
		}),
	}
	hSem := buildRouter(store, "", apiConfig{
		upstreamHF:        "https://huggingface.co",
		previewHTTPClient: slowClient,
	})

	var wg sync.WaitGroup
	inFlightCodes := make([]int, 24)
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/preview/model/Qwen/SemCap?path=doc-%02d.txt", idx), nil)
			req.Host = "openface.co"
			req.RemoteAddr = fmt.Sprintf("203.0.113.%d:9000", idx+1)
			rec := httptest.NewRecorder()
			hSem.ServeHTTP(rec, req)
			inFlightCodes[idx] = rec.Code
		}(i)
	}
	for i := 0; i < 24; i++ {
		<-started
	}

	// 25th distinct uncached request while 24 are in flight MUST return 503 immediately!
	rec25 := httptest.NewRecorder()
	req25 := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/SemCap?path=doc-24.txt", nil)
	req25.Host = "openface.co"
	req25.RemoteAddr = "203.0.113.200:9000"
	hSem.ServeHTTP(rec25, req25)
	if rec25.Code != http.StatusServiceUnavailable {
		close(release)
		wg.Wait()
		t.Fatalf("expected 503 Service Unavailable when global semaphore (24) is saturated, got %d (%s)", rec25.Code, rec25.Body.String())
	}

	close(release)
	wg.Wait()
	for i, code := range inFlightCodes {
		if code != http.StatusOK {
			t.Fatalf("in-flight request %d failed with %d", i, code)
		}
	}
}

func TestPreviewGeneric502ErrorAndPerCandidateTimeoutBudget(t *testing.T) {
	if previewCandidateMaxTimeout != 7*time.Second || previewFetchTimeout != 15*time.Second {
		t.Fatalf("expected 7s per-candidate and 15s total preview timeouts, got cand=%v total=%v",
			previewCandidateMaxTimeout, previewFetchTimeout)
	}

	readme := []byte("# Per-candidate fallback verified\n")
	store, _ := setupPreviewTestStore(t, readme)

	// 1. Generic 502 error message: internal dialer/IP error MUST NOT leak to unauthenticated callers.
	errClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp 10.99.88.77:443: connect: connection refused")
		}),
	}
	hErr := buildRouter(store, "", apiConfig{
		upstreamHF:        "https://huggingface.co",
		previewHTTPClient: errClient,
	})
	recErr := httptest.NewRecorder()
	reqErr := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path=README.md", nil)
	reqErr.Host = "openface.co"
	reqErr.RemoteAddr = "198.51.100.40:5555"
	hErr.ServeHTTP(recErr, reqErr)
	if recErr.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 Bad Gateway, got %d (%s)", recErr.Code, recErr.Body.String())
	}
	var errPayload map[string]string
	if err := json.Unmarshal(recErr.Body.Bytes(), &errPayload); err != nil {
		t.Fatalf("decode 502 JSON: %v", err)
	}
	if errPayload["error"] != "upstream file fetch or SHA-256 verification failed" {
		t.Fatalf("expected clean generic 502 error message, got %q", errPayload["error"])
	}
	if strings.Contains(recErr.Body.String(), "10.99.88.77") || strings.Contains(recErr.Body.String(), "dial tcp") {
		t.Fatalf("SECURITY: internal dialer/IP leaked in 502 body: %s", recErr.Body.String())
	}

	// 2. Per-candidate timeout budget: blackholed 3rd-party WebSeed (candidate 0) is bounded to
	//    candidateTimeout (< total fetchTimeout) so canonical Hugging Face fallback (candidate 1) still succeeds!
	var (
		seenWebSeed  atomic.Bool
		seenFallback atomic.Bool
	)
	fallbackClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Host, "cdn.example.org") {
				seenWebSeed.Store(true)
				// Simulate blackholed WebSeed hanging until its per-candidate context cancels.
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			if strings.Contains(req.URL.Host, "huggingface.co") {
				seenFallback.Store(true)
				return &http.Response{
					StatusCode:    http.StatusOK,
					ContentLength: int64(len(readme)),
					Body:          io.NopCloser(bytes.NewReader(readme)),
				}, nil
			}
			return nil, fmt.Errorf("unexpected candidate host: %s", req.URL.Host)
		}),
	}
	svc := newPreviewService(store, apiConfig{
		upstreamHF:        "https://huggingface.co",
		previewHTTPClient: fallbackClient,
	})
	svc.fetchTimeout = 500 * time.Millisecond
	svc.candidateTimeout = 60 * time.Millisecond

	t0 := time.Now()
	recFB := httptest.NewRecorder()
	reqFB := httptest.NewRequest(http.MethodGet, "/api/v1/preview/model/Qwen/Qwen3-0.6B-FP8?path=README.md", nil)
	reqFB.Host = "openface.co"
	reqFB.RemoteAddr = "198.51.100.41:5555"
	svc.ServeHTTP(recFB, reqFB)
	elapsed := time.Since(t0)

	if recFB.Code != http.StatusOK || !bytes.Equal(recFB.Body.Bytes(), readme) {
		t.Fatalf("expected Hugging Face fallback to succeed after blackholed WebSeed timed out: code=%d body=%q", recFB.Code, recFB.Body.String())
	}
	if !seenWebSeed.Load() || !seenFallback.Load() {
		t.Fatalf("expected both blackholed WebSeed and HF fallback to be attempted: ws=%v hf=%v", seenWebSeed.Load(), seenFallback.Load())
	}
	if elapsed >= 450*time.Millisecond {
		t.Fatalf("blackholed WebSeed starved fallback budget (elapsed=%v, total=%v)", elapsed, svc.fetchTimeout)
	}
}
