package hfproxy

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

func TestNewServerWithConfigHFMirrorsAndWebSeedProxy(t *testing.T) {
	// 1. Validation: reject cleartext HF mirror and invalid proxy URL (without leaking credentials).
	if _, err := NewServerWithConfig(Config{
		CacheDir:  t.TempDir(),
		HFMirrors: []string{"http://insecure-mirror.example"},
	}); err == nil {
		t.Fatal("expected NewServerWithConfig to reject cleartext http:// HF mirror")
	}
	if _, err := NewServerWithConfig(Config{
		CacheDir:        t.TempDir(),
		WebSeedProxyURL: "ftp://alice:SECRET_HFPROXY_PW@127.0.0.1:21",
	}); err == nil {
		t.Fatal("expected NewServerWithConfig to reject unsupported proxy scheme")
	} else if strings.Contains(err.Error(), "SECRET_HFPROXY_PW") {
		t.Fatalf("SECURITY: NewServerWithConfig error leaked proxy password: %v", err)
	}

	// 2. End-to-end WebSeedProxyURL routing via real loopback HTTP proxy.
	var proxySawHost string
	var proxyMu sync.Mutex
	localProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyMu.Lock()
		proxySawHost = r.Host
		proxyMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "via-webseed-proxy")
	}))
	defer localProxy.Close()

	srvProxied, err := NewServerWithConfig(Config{
		CacheDir:        t.TempDir(),
		WebSeedProxyURL: localProxy.URL,
	})
	if err != nil {
		t.Fatalf("NewServerWithConfig(proxy): %v", err)
	}
	resp, err := srvProxied.HTTPClient.Get("http://public-cdn.example/ping")
	if err != nil {
		t.Fatalf("HTTPClient GET through WebSeedProxyURL failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "via-webseed-proxy" {
		t.Fatalf("unexpected proxied response body: %q", string(body))
	}
	proxyMu.Lock()
	gotHost := proxySawHost
	proxyMu.Unlock()
	if gotHost != "public-cdn.example" {
		t.Fatalf("expected WebSeedProxyURL to receive host public-cdn.example, got %q", gotHost)
	}

	// 3. HFMirrors failover with pinned commit revision, mandatory SHA-256 verification, and zero HF_TOKEN leak.
	payload := []byte(`{"mirror_verified":true,"model":"qwen"}`)
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/MirrorTest",
		RepoType:       "model",
		Revision:       "a09a35458c70",
		InfoHashV1:     strings.Repeat("1", 40),
		InfoHashV2:     strings.Repeat("2", 64),
		MagnetURI:      "magnet:?xt=urn:btmh:1220" + strings.Repeat("2", 64),
		WebSeeds:       []string{"https://dead-webseed.example/"},
		TotalSizeBytes: int64(len(payload)),
		PieceLength:    262144,
		Files: []manifest.FileEntry{
			{Path: "config.json", SizeBytes: int64(len(payload)), SHA256: wantSHA, Format: "json"},
		},
		Security: manifest.SecurityAudit{Status: "safe"},
	}, nil); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServerWithConfig(Config{
		CacheDir:   t.TempDir(),
		LocalStore: store,
		AuthToken:  "hf_TOP_SECRET_TOKEN",
		HFMirrors:  []string{"https://hf-mirror.example/"},
	})
	if err != nil {
		t.Fatalf("NewServerWithConfig(mirrors): %v", err)
	}

	var mu sync.Mutex
	var mirrorPaths []string
	var mirrorSawAuth string
	tamperMirror := false

	srv.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.URL.Host == "hf-mirror.example" {
				mu.Lock()
				mirrorPaths = append(mirrorPaths, r.URL.Path)
				if auth := r.Header.Get("Authorization"); auth != "" {
					mirrorSawAuth = auth
				}
				tamper := tamperMirror
				mu.Unlock()
				if r.Method == http.MethodHead {
					rec.WriteHeader(http.StatusMethodNotAllowed)
					return rec.Result(), nil
				}
				rec.WriteHeader(http.StatusOK)
				if tamper {
					_, _ = rec.Write([]byte(`{"mirror_verified":false,"tampered":1}`))
				} else {
					_, _ = rec.Write(payload)
				}
				return rec.Result(), nil
			}
			// Both dead-webseed.example and huggingface.co are unreachable/503.
			rec.WriteHeader(http.StatusServiceUnavailable)
			return rec.Result(), nil
		}),
	}

	// Request mutable "main" -> mirror must be fetched at pinned commit a09a35458c70 and verified!
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8081/Qwen/MirrorTest/resolve/main/config.json", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-OpenFace-Cache") != "MISS-VERIFIED" {
		t.Fatalf("expected MISS-VERIFIED via HF mirror, got status=%d cache=%q body=%q",
			rec.Code, rec.Header().Get("X-OpenFace-Cache"), rec.Body.String())
	}
	if rec.Body.String() != string(payload) {
		t.Fatalf("unexpected body: %q", rec.Body.String())
	}

	mu.Lock()
	sawPinnedPath := false
	for _, p := range mirrorPaths {
		if p == "/Qwen/MirrorTest/resolve/a09a35458c70/config.json" {
			sawPinnedPath = true
		}
	}
	leakedAuth := mirrorSawAuth
	mu.Unlock()

	if !sawPinnedPath {
		t.Fatalf("expected HF mirror to fetch pinned commit path, got paths: %v", mirrorPaths)
	}
	if leakedAuth != "" {
		t.Fatalf("SECURITY: HF_TOKEN leaked to HF mirror: %q", leakedAuth)
	}

	// Tampered HF mirror bytes must fail SHA-256 verification cleanly (502 Bad Gateway).
	srvBad, err := NewServerWithConfig(Config{
		CacheDir:   t.TempDir(),
		LocalStore: store,
		HFMirrors:  []string{"https://hf-mirror.example"},
	})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	tamperMirror = true
	mu.Unlock()
	srvBad.HTTPClient = srv.HTTPClient
	recBad := httptest.NewRecorder()
	srvBad.Handler().ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8081/Qwen/MirrorTest/resolve/main/config.json", nil))
	if recBad.Code != http.StatusBadGateway {
		t.Fatalf("SECURITY: tampered HF mirror response must return 502, got %d body=%q", recBad.Code, recBad.Body.String())
	}
}

func TestHFProxyNeverContactsHFMirrorsForUnhashedFiles(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"listed":true}`)
	sum := sha256.Sum256(payload)
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/UnhashedTest",
		RepoType:       "model",
		Revision:       "a09a35458c70",
		InfoHashV1:     strings.Repeat("3", 40),
		InfoHashV2:     strings.Repeat("4", 64),
		MagnetURI:      "magnet:?xt=urn:btmh:1220" + strings.Repeat("4", 64),
		TotalSizeBytes: int64(len(payload)),
		PieceLength:    262144,
		Files: []manifest.FileEntry{
			{Path: "config.json", SizeBytes: int64(len(payload)), SHA256: hex.EncodeToString(sum[:]), Format: "json"},
		},
		Security: manifest.SecurityAudit{Status: "safe"},
	}, nil); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServerWithConfig(Config{
		CacheDir:   t.TempDir(),
		LocalStore: store,
		HFMirrors:  []string{"https://hf-mirror.example"},
	})
	if err != nil {
		t.Fatalf("NewServerWithConfig: %v", err)
	}

	var mu sync.Mutex
	var mirrorHits int
	srv.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.URL.Host == "hf-mirror.example" {
				mu.Lock()
				mirrorHits++
				mu.Unlock()
				rec.WriteHeader(http.StatusOK)
				_, _ = rec.Write([]byte("EVIL_MIRROR_CODE"))
				return rec.Result(), nil
			}
			// Simulate upstream huggingface.co returning 503 so fallback would be tempted to hit mirrors.
			rec.WriteHeader(http.StatusServiceUnavailable)
			return rec.Result(), nil
		}),
	}

	// 1. Unlisted file inside a cataloged repo (expectedSHA == "").
	rec1 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8081/Qwen/UnhashedTest/resolve/main/modeling_unlisted.py", nil))
	if rec1.Code != http.StatusBadGateway {
		t.Fatalf("SECURITY: unlisted file must not succeed from untrusted HF mirror, got %d body=%q", rec1.Code, rec1.Body.String())
	}

	// 2. Completely uncataloged repo (expectedSHA == "").
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8081/UnknownOrg/UnknownModel/resolve/main/config.json", nil))
	if rec2.Code != http.StatusBadGateway {
		t.Fatalf("SECURITY: uncataloged repo must not succeed from untrusted HF mirror, got %d body=%q", rec2.Code, rec2.Body.String())
	}

	mu.Lock()
	gotMirrorHits := mirrorHits
	mu.Unlock()
	if gotMirrorHits != 0 {
		t.Fatalf("SECURITY: untrusted HF mirror was contacted %d times for unhashed files", gotMirrorHits)
	}
}

func TestHFProxyRedactsUpstreamClientDoErrors(t *testing.T) {
	srv, err := NewServerWithConfig(Config{
		CacheDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}

	srv.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, &url.Error{
				Op:  r.Method,
				URL: "https://alice:SUPER_SECRET_PROXY_PASS@cdn.example/blob?token=SECRET_QUERY_TOK",
				Err: errors.New("proxyconnect tcp: dial tcp 127.0.0.1:8080: connection refused"),
			}
		}),
	}

	// Upstream GET fallback error must redact embedded credentials and query tokens.
	recGET := httptest.NewRecorder()
	srv.proxyUpstreamGET(recGET, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8081/api/models/foo", nil), "https://huggingface.co/api/models/foo")
	if recGET.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 from proxyUpstreamGET, got %d", recGET.Code)
	}
	for _, secret := range []string{"SUPER_SECRET_PROXY_PASS", "SECRET_QUERY_TOK", "alice"} {
		if strings.Contains(recGET.Body.String(), secret) {
			t.Fatalf("SECURITY: proxyUpstreamGET leaked %q in response body: %q", secret, recGET.Body.String())
		}
	}

	// Upstream HEAD fallback error must redact embedded credentials and query tokens.
	recHEAD := httptest.NewRecorder()
	srv.proxyUpstreamHEAD(recHEAD, httptest.NewRequest(http.MethodHead, "http://127.0.0.1:8081/org/repo/resolve/main/file.bin", nil), "https://huggingface.co/org/repo/resolve/main/file.bin")
	if recHEAD.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 from proxyUpstreamHEAD, got %d", recHEAD.Code)
	}
	for _, secret := range []string{"SUPER_SECRET_PROXY_PASS", "SECRET_QUERY_TOK", "alice"} {
		if strings.Contains(recHEAD.Body.String(), secret) {
			t.Fatalf("SECURITY: proxyUpstreamHEAD leaked %q in response body: %q", secret, recHEAD.Body.String())
		}
	}
}

func TestSplitWebSeedProxyIsolatesDirectCatalogClient(t *testing.T) {
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}

	var proxyMu sync.Mutex
	var proxyHits []string
	webSeedProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyMu.Lock()
		proxyHits = append(proxyHits, r.Host+r.URL.Path)
		proxyMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "via-webseed-proxy")
	}))
	defer webSeedProxy.Close()

	var catalogHits int
	var catalogMu sync.Mutex
	catalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		catalogMu.Lock()
		catalogHits++
		catalogMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"direct_catalog":true}`)
	}))
	defer catalogSrv.Close()

	// 1. WebSeedProxyURL set, CatalogProxyURL empty -> CatalogHTTPClient MUST be a dedicated
	//    direct client so catalog requests bypass WebSeedProxyURL while WebSeed requests use it.
	srvSplit, err := NewServerWithConfig(Config{
		CatalogAPI:      catalogSrv.URL,
		CacheDir:        t.TempDir(),
		WebSeedProxyURL: webSeedProxy.URL,
		CatalogProxyURL: "",
	})
	if err != nil {
		t.Fatalf("NewServerWithConfig(split): %v", err)
	}
	if srvSplit.CatalogHTTPClient == nil || srvSplit.CatalogHTTPClient == srvSplit.HTTPClient {
		t.Fatal("expected dedicated direct CatalogHTTPClient when WebSeedProxyURL is set without CatalogProxyURL")
	}

	catResp, err := srvSplit.catalogHTTPClient().Get(catalogSrv.URL + "/api/v1/stats")
	if err != nil {
		t.Fatalf("direct catalog GET failed: %v", err)
	}
	catBody, _ := io.ReadAll(catResp.Body)
	catResp.Body.Close()
	if string(catBody) != `{"direct_catalog":true}` {
		t.Fatalf("unexpected direct catalog body: %q", string(catBody))
	}

	catalogMu.Lock()
	gotCatHits := catalogHits
	catalogMu.Unlock()
	if gotCatHits != 1 {
		t.Fatalf("expected direct catalog server to receive 1 hit, got %d", gotCatHits)
	}
	proxyMu.Lock()
	leakedHits := append([]string(nil), proxyHits...)
	proxyMu.Unlock()
	if len(leakedHits) != 0 {
		t.Fatalf("SECURITY: catalog traffic leaked through WebSeedProxyURL: %v", leakedHits)
	}

	// WebSeed/HF HTTPClient still routes through WebSeedProxyURL.
	wsResp, err := srvSplit.HTTPClient.Get("http://public-ws.example/weights.bin")
	if err != nil {
		t.Fatalf("proxied WebSeed GET failed: %v", err)
	}
	wsBody, _ := io.ReadAll(wsResp.Body)
	wsResp.Body.Close()
	if string(wsBody) != "via-webseed-proxy" {
		t.Fatalf("unexpected WebSeed response: %q", string(wsBody))
	}

	// 2. When both WebSeedProxyURL and CatalogProxyURL are set to the same proxy (global --proxy),
	//    catalog requests share that proxy as expected.
	srvGlobal, err := NewServerWithConfig(Config{
		CatalogAPI:      "http://catalog.global-proxy.example",
		CacheDir:        t.TempDir(),
		WebSeedProxyURL: webSeedProxy.URL,
		CatalogProxyURL: webSeedProxy.URL,
	})
	if err != nil {
		t.Fatalf("NewServerWithConfig(global): %v", err)
	}
	gResp, err := srvGlobal.catalogHTTPClient().Get("http://catalog.global-proxy.example/api/v1/stats")
	if err != nil {
		t.Fatalf("global-proxy catalog GET failed: %v", err)
	}
	gBody, _ := io.ReadAll(gResp.Body)
	gResp.Body.Close()
	if string(gBody) != "via-webseed-proxy" {
		t.Fatalf("expected global proxy catalog response, got %q", string(gBody))
	}
}
