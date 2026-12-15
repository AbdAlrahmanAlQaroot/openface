package hfproxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

func TestProxySkipsOnionWebSeedsWithoutSocks5hAndBlocksNonCanonicalIPv6(t *testing.T) {
	clearProxyEnv := func(t *testing.T) {
		t.Helper()
		for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
			t.Setenv(k, "")
		}
	}

	payload := []byte(`{"model":"onion-webseed-test"}`)
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	const onionHost = "khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion"

	newTestProxy := func(t *testing.T, rt http.RoundTripper) http.Handler {
		t.Helper()
		store, err := catalog.NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.UpsertManifest(manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         "org/onion-test",
			RepoType:       "model",
			Revision:       "rev1",
			InfoHashV1:     strings.Repeat("5", 40),
			InfoHashV2:     strings.Repeat("6", 64),
			MagnetURI:      "magnet:?xt=urn:btmh:1220" + strings.Repeat("6", 64),
			WebSeeds:       []string{"http://" + onionHost + "/ws/model/org/onion-test/rev1/", "https://clearnet.example/"},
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
		srv, err := NewServer("", t.TempDir(), store)
		if err != nil {
			t.Fatal(err)
		}
		srv.HTTPClient = &http.Client{Transport: rt}
		return srv.Handler()
	}

	// 1. No socks5h proxy configured -> .onion WebSeed MUST be skipped (zero requests to .onion).
	t.Run("skips_onion_without_socks5h", func(t *testing.T) {
		for _, envCase := range []struct {
			name string
			env  map[string]string
		}{
			{"none", nil},
			{"http_proxy_only", map[string]string{"HTTP_PROXY": "http://127.0.0.1:8080"}},
			{"socks5_not_socks5h", map[string]string{"ALL_PROXY": "socks5://127.0.0.1:9050"}},
			{"socks5h_disabled_by_noproxy_star", map[string]string{"ALL_PROXY": "socks5h://127.0.0.1:9050", "NO_PROXY": "*"}},
		} {
			t.Run(envCase.name, func(t *testing.T) {
				clearProxyEnv(t)
				for k, v := range envCase.env {
					t.Setenv(k, v)
				}
				var mu sync.Mutex
				var hosts []string
				rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
					mu.Lock()
					hosts = append(hosts, r.URL.Hostname())
					mu.Unlock()
					rec := httptest.NewRecorder()
					if r.Method == http.MethodHead {
						rec.WriteHeader(http.StatusMethodNotAllowed)
						return rec.Result(), nil
					}
					rec.WriteHeader(http.StatusOK)
					_, _ = rec.Write(payload)
					return rec.Result(), nil
				})
				h := newTestProxy(t, rt)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8081/org/onion-test/resolve/rev1/config.json", nil))
				if rec.Code != http.StatusOK || rec.Body.String() != string(payload) {
					t.Fatalf("expected 200 OK via clearnet WebSeed, got %d %q", rec.Code, rec.Body.String())
				}
				mu.Lock()
				defer mu.Unlock()
				for _, host := range hosts {
					if strings.HasSuffix(strings.ToLower(host), ".onion") {
						t.Fatalf("SECURITY (%s): proxy attempted .onion WebSeed %q without socks5h proxy! hosts=%v", envCase.name, host, hosts)
					}
				}
			})
		}
	})

	// 2. With socks5h:// configured (any of the 6 env vars) -> .onion WebSeed IS included.
	t.Run("allows_onion_with_socks5h", func(t *testing.T) {
		for _, envVar := range []string{"ALL_PROXY", "all_proxy", "HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
			t.Run(envVar, func(t *testing.T) {
				clearProxyEnv(t)
				t.Setenv(envVar, "socks5h://127.0.0.1:9050")
				var mu sync.Mutex
				sawOnion := false
				rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Hostname() == onionHost {
						mu.Lock()
						sawOnion = true
						mu.Unlock()
					}
					rec := httptest.NewRecorder()
					if r.Method == http.MethodHead {
						rec.WriteHeader(http.StatusMethodNotAllowed)
						return rec.Result(), nil
					}
					rec.WriteHeader(http.StatusOK)
					_, _ = rec.Write(payload)
					return rec.Result(), nil
				})
				h := newTestProxy(t, rt)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8081/org/onion-test/resolve/rev1/config.json", nil))
				if rec.Code != http.StatusOK {
					t.Fatalf("expected 200 OK with %s=socks5h://..., got %d", envVar, rec.Code)
				}
				mu.Lock()
				got := sawOnion
				mu.Unlock()
				if !got {
					t.Fatalf("expected .onion WebSeed to be attempted when %s=socks5h://127.0.0.1:9050", envVar)
				}
			})
		}
	})

	// 3. Default hfproxy HTTPClient rejects non-canonical IPv4-embedded IPv6 and direct .onion dials.
	t.Run("default_client_blocks_non_canonical_ipv6_and_direct_onion", func(t *testing.T) {
		clearProxyEnv(t)
		srv, err := NewServer("", t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		publicVia := []*http.Request{{URL: &url.URL{Scheme: "http", Host: "mirror.example", Path: "/ws"}}}
		nonCanonIPv6 := []string{
			"[::ffff:0169.0254.0169.0254]",
			"[::ffff:0127.0.0.1]",
			"[::0169.0254.0169.0254]",
		}
		for _, host := range nonCanonIPv6 {
			req := &http.Request{URL: &url.URL{Scheme: "http", Host: host, Path: "/latest/meta-data/"}, Header: make(http.Header)}
			if err := srv.HTTPClient.CheckRedirect(req, publicVia); err == nil {
				t.Fatalf("SECURITY: hfproxy CheckRedirect allowed non-canonical IPv6 %q", host)
			}
			if tr, ok := srv.HTTPClient.Transport.(*http.Transport); ok && tr.DialContext != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
				conn, dialErr := tr.DialContext(ctx, "tcp", host+":80")
				cancel()
				if conn != nil {
					_ = conn.Close()
				}
				if dialErr == nil || !strings.Contains(dialErr.Error(), "non-canonical") {
					t.Fatalf("SECURITY: hfproxy DialContext did not block non-canonical IPv6 %q: err=%v", host, dialErr)
				}
			}
		}

		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+onionHost+"/ws/", nil)
		if reqErr != nil {
			t.Fatalf("NewRequest(.onion): %v", reqErr)
		}
		resp, doErr := srv.HTTPClient.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if doErr == nil || !strings.Contains(strings.ToLower(doErr.Error()), ".onion") {
			t.Fatalf("SECURITY: default hfproxy HTTPClient did not block direct .onion dial: err=%v", doErr)
		}
	})
}
