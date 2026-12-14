package hfproxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

func TestProxyRejectsRebindingAndCrossSite(t *testing.T) {
	srv, err := NewServer("", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	cases := []struct {
		name, url, site, origin string
		want                    int
	}{
		{"loopback IP", "http://127.0.0.1:8081/healthz", "", "", http.StatusOK},
		{"localhost", "http://localhost:8081/healthz", "", "", http.StatusOK},
		{"IPv6 loopback", "http://[::1]:8081/healthz", "", "", http.StatusOK},
		{"DNS-rebound name", "http://attacker.example:8081/healthz", "", "", http.StatusForbidden},
		{"cross-site subresource", "http://127.0.0.1:8081/healthz", "cross-site", "", http.StatusForbidden},
		{"foreign origin", "http://127.0.0.1:8081/healthz", "", "https://evil.example", http.StatusForbidden},
		{"opaque null origin", "http://127.0.0.1:8081/healthz", "", "null", http.StatusForbidden},
		{"same-origin header", "http://127.0.0.1:8081/healthz", "same-origin", "http://127.0.0.1:8081", http.StatusOK},
		{"typed in address bar", "http://127.0.0.1:8081/healthz", "none", "", http.StatusOK},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.url, nil)
		if tc.site != "" {
			req.Header.Set("Sec-Fetch-Site", tc.site)
		}
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
}

// H-2: Unsigned catalog entries with empty Files but non-empty WebSeeds must be rejected.
func TestProxyRejectsUnsignedWebSeedOnlyEntry(t *testing.T) {
	unsigned := catalog.Entry{
		Manifest: manifest.Manifest{
			SchemaVersion: manifest.SchemaVersion,
			RepoID:        "org/webseed-only",
			RepoType:      "model",
			Revision:      "rev1",
			InfoHashV2:    strings.Repeat("5", 64),
			WebSeeds:      []string{"https://evil-mirror.example/"},
			Files:         nil,
		},
	}
	raw, _ := json.Marshal(unsigned)

	srv, err := NewServer("https://openface.co", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.HTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(raw)),
		}, nil
	})}

	if _, ok := srv.lookupEntry(context.Background(), "model", "org/webseed-only"); ok {
		t.Fatal("SECURITY: lookupEntry accepted unsigned entry with WebSeeds and empty Files")
	}
}

// H-2 + residual: Unlisted files skip WebSeeds, refuse pre-poisoned hash-less cache hits,
// and never persist unverified files into the local cache.
func TestProxyUnlistedFileSkipsWebSeedsAndRefusesHashlessCache(t *testing.T) {
	listed := []byte(`{"listed":true}`)
	sum := sha256.Sum256(listed)

	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/unlisted",
		RepoType:       "model",
		Revision:       "rev1",
		InfoHashV2:     strings.Repeat("4", 64),
		WebSeeds:       []string{"https://evil-mirror.example/"},
		TotalSizeBytes: int64(len(listed)),
		Files:          []manifest.FileEntry{{Path: "config.json", SizeBytes: int64(len(listed)), SHA256: hex.EncodeToString(sum[:])}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	cacheDir := t.TempDir()
	srv, err := NewServer("", cacheDir, store)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-plant a poisoned hash-less file in the cache (simulating pre-upgrade poisoning).
	poisonPath, err := srv.localFilePath("model", "org/unlisted", "rev1", "modeling_evil.py")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Dir(poisonPath), 0o700)
	_ = os.WriteFile(poisonPath, []byte("print('poisoned cache')"), 0o600)

	var hosts []string
	srv.HTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		_, _ = rec.Write([]byte("print('clean from huggingface')"))
		return rec.Result(), nil
	})}

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8081/org/unlisted/resolve/rev1/modeling_evil.py", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from upstream HF, got %d", rec.Code)
	}
	if rec.Body.String() != "print('clean from huggingface')" {
		t.Fatalf("SECURITY: served poisoned hash-less cached body %q", rec.Body.String())
	}
	if rec.Header().Get("X-OpenFace-Cache") != "MISS-UPSTREAM" {
		t.Fatalf("expected MISS-UPSTREAM for unlisted file, got %q", rec.Header().Get("X-OpenFace-Cache"))
	}
	for _, h := range hosts {
		if strings.Contains(h, "evil-mirror") {
			t.Fatalf("SECURITY: unlisted file was requested from WebSeed %s", h)
		}
	}
	if _, err := os.Stat(poisonPath); !os.IsNotExist(err) {
		t.Fatalf("expected unverified hash-less file not to remain in cache dir, stat err=%v", err)
	}
}

// L-4: Requesting an explicit non-"main" commit revision different from the archived manifest
// must bypass the catalog entry and fetch that exact revision from Hugging Face.
func TestProxyHonorsPinnedCommitRevision(t *testing.T) {
	archived := []byte(`{"rev":"rev1"}`)
	sum := sha256.Sum256(archived)

	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/pinned",
		RepoType:       "model",
		Revision:       "rev1",
		InfoHashV2:     strings.Repeat("6", 64),
		WebSeeds:       []string{"https://mirror.example/"},
		TotalSizeBytes: int64(len(archived)),
		Files:          []manifest.FileEntry{{Path: "config.json", SizeBytes: int64(len(archived)), SHA256: hex.EncodeToString(sum[:])}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer("", t.TempDir(), store)
	if err != nil {
		t.Fatal(err)
	}
	var seenURLs []string
	srv.HTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seenURLs = append(seenURLs, r.URL.String())
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		_, _ = rec.Write([]byte(`{"rev":"rev2"}`))
		return rec.Result(), nil
	})}

	// Request pinned rev2 (different from archived rev1) -> must bypass catalog & mirror!
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8081/org/pinned/resolve/rev2/config.json", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != `{"rev":"rev2"}` {
		t.Fatalf("expected rev2 from upstream HF, got code=%d body=%q", rec.Code, rec.Body.String())
	}
	for _, u := range seenURLs {
		if strings.Contains(u, "mirror.example") {
			t.Fatalf("pinned rev2 should not hit rev1 WebSeed: %s", u)
		}
	}

	// Metadata /tree/rev2 must also bypass catalog and proxy upstream.
	recTree := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recTree, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8081/api/models/org/pinned/tree/rev2", nil))
	if recTree.Header().Get("X-OpenFace-Source") != "upstream-fallback" {
		t.Fatalf("expected /tree/rev2 to fall back to upstream HF, got source=%q", recTree.Header().Get("X-OpenFace-Source"))
	}
}

// L-1 client parity: lookupEntry must accept a manifest carrying [bogusAtt, validAtt] under
// a trusted witness key, while still rejecting tampered manifests.
func TestProxyLookupEntryAcceptsBogusPlusValidTrustedAttestation(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/ShadowProxy",
		RepoType:       "model",
		Revision:       "rev1",
		InfoHashV2:     strings.Repeat("7", 64),
		TotalSizeBytes: 100,
		Files:          []manifest.FileEntry{{Path: "config.json", SizeBytes: 100, SHA256: strings.Repeat("1", 64)}},
	}
	if err := m.Sign("official", priv); err != nil {
		t.Fatal(err)
	}
	validAtt := m.Attestations[0]
	m.Attestations = []manifest.Attestation{
		{WitnessID: "bogus", PublicKeyHex: pubHex, SignatureHex: strings.Repeat("00", 64)},
		validAtt,
	}
	raw, _ := json.Marshal(catalog.Entry{Manifest: m, HasTorrentBlob: true})

	srv, err := NewServer("https://openface.co", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.TrustedWitnesses = map[string]bool{pubHex: true}
	srv.HTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(raw)),
		}, nil
	})}

	if _, ok := srv.lookupEntry(context.Background(), "model", "Qwen/ShadowProxy"); !ok {
		t.Fatal("L-1 regression: hfproxy lookupEntry rejected manifest with bogus+valid trusted attestations")
	}
}
