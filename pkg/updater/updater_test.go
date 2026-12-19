package updater

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCompareSemverAndTagSafety(t *testing.T) {
	if CompareSemver("0.2.5", "0.2.6") >= 0 {
		t.Fatal("expected 0.2.5 < 0.2.6")
	}
	if CompareSemver("v0.2.6", "0.2.6") != 0 {
		t.Fatal("expected v0.2.6 == 0.2.6")
	}
	if CompareSemver("V0.4.3", "v0.4.3") != 0 {
		t.Fatal("expected V0.4.3 == v0.4.3")
	}
	if NormalizeVersion("  V0.4.3  ") != "0.4.3" {
		t.Fatalf("expected NormalizeVersion to strip uppercase V, got %q", NormalizeVersion("  V0.4.3  "))
	}
	if CompareSemver("0.10.0", "0.2.9") <= 0 {
		t.Fatal("expected 0.10.0 > 0.2.9")
	}

	// SemVer 2.0.0 pre-release precedence & build metadata tests.
	gtCases := [][2]string{
		{"0.4.3", "0.4.3-rc1"},
		{"v0.4.3", "v0.4.3-rc.1"},
		{"0.4.3-rc.2", "0.4.3-rc.1"},
		{"0.4.3-beta.11", "0.4.3-beta.2"},
		{"0.4.3-beta", "0.4.3-alpha.beta"},
		{"0.4.3-alpha.beta", "0.4.3-alpha.1"},
		{"0.4.3-alpha.1", "0.4.3-alpha"},
		{"0.4.3-rc.1", "0.4.3-beta.11"},
		{"0.4.3-1.alpha", "0.4.3-1.2"},
		{"0.4.3-alpha", "0.4.3-1"},
	}
	for _, tc := range gtCases {
		if got := CompareSemver(tc[0], tc[1]); got <= 0 {
			t.Fatalf("expected CompareSemver(%q, %q) > 0, got %d", tc[0], tc[1], got)
		}
		if got := CompareSemver(tc[1], tc[0]); got >= 0 {
			t.Fatalf("expected CompareSemver(%q, %q) < 0, got %d", tc[1], tc[0], got)
		}
	}

	eqCases := [][2]string{
		{"V0.4.3", "v0.4.3"},
		{"0.4.3+build.1", "0.4.3+build.2"},
		{"v0.4.3-rc.1+sha.aaa", "V0.4.3-rc.1+sha.bbb"},
	}
	for _, tc := range eqCases {
		if got := CompareSemver(tc[0], tc[1]); got != 0 {
			t.Fatalf("expected CompareSemver(%q, %q) == 0, got %d", tc[0], tc[1], got)
		}
	}

	if !IsSafeReleaseTag("v0.2.6") || !IsSafeReleaseTag("v1.0.0-rc1") || !IsSafeReleaseTag("V0.4.3") {
		t.Fatal("expected valid tags to pass")
	}
	if IsSafeReleaseTag("../v0.2.6") || IsSafeReleaseTag("v0.2.6?x=1") || IsSafeReleaseTag("") {
		t.Fatal("expected unsafe tags to fail")
	}
}

func TestCheckLatestCachingAndVerifiedInstall(t *testing.T) {
	if len(DefaultReleaseSigningKeys) == 0 {
		t.Fatal("H-3: DefaultReleaseSigningKeys must pin at least one official Ed25519 release key")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	payload := []byte("#!/bin/sh\necho upgraded-v0.2.7\n")
	sumBytes := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sumBytes[:])
	asset := AssetName("openface", "linux", "amd64")
	sumsBody := fmt.Sprintf("%s  %s\n", sumHex, asset)
	sumsSig, err := SignChecksums("v0.2.7", []byte(sumsBody), priv)
	if err != nil {
		t.Fatal(err)
	}

	hits := 0
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hits++
			switch r.URL.Path {
			case "/latest":
				body := `{"tag_name":"v0.2.7","html_url":"https://github.com/openface-ai/openface/releases/tag/v0.2.7"}`
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewBufferString(body)), Header: make(http.Header)}, nil
			case "/dl/v0.2.7/SHA256SUMS.txt":
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewBufferString(sumsBody)), Header: make(http.Header)}, nil
			case "/dl/v0.2.7/SHA256SUMS.txt.sig":
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewBufferString(sumsSig + "\n")), Header: make(http.Header)}, nil
			case "/dl/v0.2.7/" + asset:
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(payload)), Header: make(http.Header)}, nil
			case "/dl/v0.2.7/tampered":
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewBufferString("evil-bytes")), Header: make(http.Header)}, nil
			default:
				return &http.Response{StatusCode: 404, Body: io.NopCloser(bytes.NewBufferString("not found")), Header: make(http.Header)}, nil
			}
		}),
	}

	cacheDir := t.TempDir()
	opts := Options{
		CurrentVersion:           "0.2.6",
		CacheDir:                 cacheDir,
		LatestAPIURL:             "https://mock.local/latest",
		DownloadBaseURL:          "https://mock.local/dl",
		HTTPClient:               client,
		GOOS:                     "linux",
		GOARCH:                   "amd64",
		ReleaseSigningPublicKeys: []string{pubHex},
	}

	res1, err := CheckLatest(context.Background(), opts)
	if err != nil || !res1.UpdateAvailable || res1.LatestVersion != "0.2.7" || res1.FromCache {
		t.Fatalf("unexpected first check: %+v err=%v", res1, err)
	}
	res2, err := CheckLatest(context.Background(), opts)
	if err != nil || !res2.FromCache || hits != 1 {
		t.Fatalf("expected second check to use 24h cache (hits=%d): %+v err=%v", hits, res2, err)
	}

	sums, err := FetchChecksums(context.Background(), "v0.2.7", opts)
	if err != nil {
		t.Fatalf("FetchChecksums: %v", err)
	}

	dest := filepath.Join(t.TempDir(), "openface")
	if err := os.WriteFile(dest, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	gotSHA, err := InstallVerifiedBinary(context.Background(), "v0.2.7", "openface", dest, sums, opts)
	if err != nil || gotSHA != sumHex {
		t.Fatalf("InstallVerifiedBinary failed: sha=%s err=%v", gotSHA, err)
	}
	gotBytes, _ := os.ReadFile(dest)
	if !bytes.Equal(gotBytes, payload) {
		t.Fatalf("binary was not atomically replaced")
	}

	// Tampered SHA-256 mismatch must fail and preserve existing binary untouched.
	badSums := map[string]string{asset: "0000000000000000000000000000000000000000000000000000000000000000"}
	if _, err := InstallVerifiedBinary(context.Background(), "v0.2.7", "openface", dest, badSums, opts); err == nil {
		t.Fatal("expected SHA-256 mismatch to reject install")
	}
	afterBad, _ := os.ReadFile(dest)
	if !bytes.Equal(afterBad, payload) {
		t.Fatal("existing binary was corrupted after rejected update")
	}
}

func TestFetchChecksumsEd25519SignatureVerification(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	sumsContent := strings.Repeat("a", 64) + "  openface-linux-amd64\n"
	validSig, err := SignChecksums("v0.4.0", []byte(sumsContent), priv)
	if err != nil {
		t.Fatalf("SignChecksums: %v", err)
	}

	var serveSig string
	var serveSums string
	var sigStatus int

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/SHA256SUMS.txt"):
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(serveSums)), Header: make(http.Header)}, nil
			case strings.HasSuffix(r.URL.Path, "/SHA256SUMS.txt.sig"):
				return &http.Response{StatusCode: sigStatus, Body: io.NopCloser(strings.NewReader(serveSig)), Header: make(http.Header)}, nil
			default:
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("not found")), Header: make(http.Header)}, nil
			}
		}),
	}

	opts := Options{
		CurrentVersion:           "0.3.7",
		DownloadBaseURL:          "https://mock.local/dl",
		HTTPClient:               client,
		ReleaseSigningPublicKeys: []string{pubHex},
		RequireSignedChecksums:   true,
	}

	// 1. Valid tag-bound Ed25519 signature succeeds.
	serveSums = sumsContent
	serveSig = validSig + "\n"
	sigStatus = 200
	sums, err := FetchChecksums(context.Background(), "v0.4.0", opts)
	if err != nil {
		t.Fatalf("expected valid signed checksums to succeed: %v", err)
	}
	if sums["openface-linux-amd64"] != strings.Repeat("a", 64) {
		t.Fatalf("unexpected parsed checksum: %+v", sums)
	}

	// 1b. Cross-release rollback/downgrade attack (replaying v0.4.0 sig under tag v0.4.2) MUST fail!
	if _, err := FetchChecksums(context.Background(), "v0.4.2", opts); err == nil {
		t.Fatal("expected cross-release replay of v0.4.0 signature under v0.4.2 to fail closed")
	}

	// 2. Tampered checksums fail closed.
	serveSums = strings.Repeat("b", 64) + "  openface-linux-amd64\n"
	if _, err := FetchChecksums(context.Background(), "v0.4.0", opts); err == nil {
		t.Fatal("expected tampered checksums to fail Ed25519 verification")
	}

	// 3. Missing signature file fails closed when signing is required.
	serveSums = sumsContent
	sigStatus = 404
	if _, err := FetchChecksums(context.Background(), "v0.4.0", opts); err == nil {
		t.Fatal("expected 404 SHA256SUMS.txt.sig to fail closed")
	}

	// 4. Small-order Ed25519 public key (identity point) must be rejected.
	smallOrderKey := "01" + strings.Repeat("00", 31)
	smallOrderSig := "01" + strings.Repeat("00", 63)
	if err := VerifyChecksumsSignature("v0.4.0", []byte(sumsContent), smallOrderSig, []string{smallOrderKey}); err == nil {
		t.Fatal("expected small-order Ed25519 key to be rejected")
	}

	// 5. Blank/whitespace-only signing keys MUST fail closed rather than silently disabling verification.
	blankOpts := opts
	blankOpts.ReleaseSigningPublicKeys = []string{"  "}
	blankOpts.RequireSignedChecksums = false
	if _, err := FetchChecksums(context.Background(), "v0.4.0", blankOpts); err == nil {
		t.Fatal("expected blank ReleaseSigningPublicKeys to fail closed")
	}

	// 6. H-3: When DefaultReleaseSigningKeys is populated, FetchChecksums enforces signed checksums
	// automatically even when RequireSignedChecksums is false and no explicit keys are passed.
	origDefaults := DefaultReleaseSigningKeys
	DefaultReleaseSigningKeys = []string{pubHex}
	defer func() { DefaultReleaseSigningKeys = origDefaults }()

	defaultOpts := Options{
		CurrentVersion:  "0.4.0",
		DownloadBaseURL: "https://mock.local/dl",
		HTTPClient:      client,
	}
	serveSums = sumsContent
	serveSig = validSig + "\n"
	sigStatus = 200
	if _, err := FetchChecksums(context.Background(), "v0.4.0", defaultOpts); err != nil {
		t.Fatalf("expected DefaultReleaseSigningKeys to accept valid signed checksums: %v", err)
	}
	sigStatus = 404
	if _, err := FetchChecksums(context.Background(), "v0.4.0", defaultOpts); err == nil {
		t.Fatal("SECURITY: expected DefaultReleaseSigningKeys to fail closed when SHA256SUMS.txt.sig is missing")
	}
}

func TestCheckDirWritable(t *testing.T) {
	dir := t.TempDir()
	if err := CheckDirWritable(dir); err != nil {
		t.Fatalf("expected writable temp dir to pass, got %v", err)
	}
	if err := CheckDirWritable(filepath.Join(dir, "nonexistent-dir")); err == nil {
		t.Fatal("expected nonexistent directory to fail CheckDirWritable")
	}
}

func TestMultiForgeFailoverAndEd25519Enforcement(t *testing.T) {
	if len(DefaultReleaseSources) < 5 {
		t.Fatalf("expected GitHub + Codeberg + 3 OpenFace mirrors in DefaultReleaseSources, got %d", len(DefaultReleaseSources))
	}
	t.Setenv("OPENFACE_RELEASE_MIRRORS", "https://community-rel.example/releases")
	resolved := resolveReleaseSources(Options{}, true)
	foundExtra := false
	for _, s := range resolved {
		if s.DownloadBaseURL == "https://community-rel.example/releases" && s.LatestAPIURL == "https://community-rel.example/releases/latest.json" && s.MirrorLayout {
			foundExtra = true
		}
	}
	if !foundExtra {
		t.Fatalf("expected OPENFACE_RELEASE_MIRRORS to register MirrorLayout source, got %+v", resolved)
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	payload := []byte("#!/bin/sh\necho openface-v0.5.0\n")
	sumArr := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sumArr[:])
	asset := AssetName("openface", "linux", "amd64")
	sumsBody := fmt.Sprintf("%s  %s\n", sumHex, asset)
	validSig, err := SignChecksums("v0.5.0", []byte(sumsBody), priv)
	if err != nil {
		t.Fatal(err)
	}

	// 1. GitHub returns 451 -> Codeberg returns 503 -> OpenFace Mirror (MirrorLayout) succeeds with valid Ed25519 sig!
	mirrorClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "api.github.com", "github.com":
				return &http.Response{StatusCode: http.StatusUnavailableForLegalReasons, Body: io.NopCloser(strings.NewReader("blocked 451")), Header: make(http.Header)}, nil
			case "codeberg.org":
				return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("down 503")), Header: make(http.Header)}, nil
			case "openface.co":
				switch r.URL.Path {
				case "/releases/latest.json":
					body := `{"tag_name":"v0.5.0","release_url":"https://openface.co/releases/v0.5.0"}`
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
				case "/releases/v0.5.0/SHA256SUMS.txt":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(sumsBody)), Header: make(http.Header)}, nil
				case "/releases/v0.5.0/SHA256SUMS.txt.sig":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(validSig + "\n")), Header: make(http.Header)}, nil
				case "/releases/v0.5.0/" + asset:
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(payload)), Header: make(http.Header)}, nil
				}
			}
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("not found")), Header: make(http.Header)}, nil
		}),
	}

	dest := filepath.Join(t.TempDir(), "openface")
	if err := os.WriteFile(dest, []byte("old-v0.4.4"), 0o755); err != nil {
		t.Fatal(err)
	}

	res, sha, err := SelfUpdate(context.Background(), "openface", dest, Options{
		CurrentVersion:           "0.4.4",
		HTTPClient:               mirrorClient,
		GOOS:                     "linux",
		GOARCH:                   "amd64",
		ReleaseSigningPublicKeys: []string{pubHex},
	})
	if err != nil {
		t.Fatalf("SelfUpdate multi-forge failover to OpenFace mirror failed: %v", err)
	}
	if res.Source != "openface-primary" || res.LatestVersion != "0.5.0" || sha != sumHex {
		t.Fatalf("unexpected SelfUpdate result: res=%+v sha=%s", res, sha)
	}
	gotBin, _ := os.ReadFile(dest)
	if !bytes.Equal(gotBin, payload) {
		t.Fatal("binary was not upgraded from OpenFace mirror")
	}

	// 2. Tampered SHA256SUMS.txt on failover mirror MUST fail closed and preserve existing binary!
	tamperedSums := strings.Repeat("f", 64) + "  " + asset + "\n"
	tamperedClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "api.github.com", "github.com":
				return &http.Response{StatusCode: http.StatusUnavailableForLegalReasons, Body: io.NopCloser(strings.NewReader("blocked 451")), Header: make(http.Header)}, nil
			case "codeberg.org":
				switch r.URL.Path {
				case "/api/v1/repos/openface-ai/openface/releases/latest":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"tag_name":"v0.5.0"}`)), Header: make(http.Header)}, nil
				case "/openface-ai/openface/releases/download/v0.5.0/SHA256SUMS.txt":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tamperedSums)), Header: make(http.Header)}, nil
				case "/openface-ai/openface/releases/download/v0.5.0/SHA256SUMS.txt.sig":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(validSig + "\n")), Header: make(http.Header)}, nil
				}
			}
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("down")), Header: make(http.Header)}, nil
		}),
	}

	dest2 := filepath.Join(t.TempDir(), "openface")
	if err := os.WriteFile(dest2, []byte("untouched-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := SelfUpdate(context.Background(), "openface", dest2, Options{
		CurrentVersion:           "0.4.4",
		HTTPClient:               tamperedClient,
		GOOS:                     "linux",
		GOARCH:                   "amd64",
		ReleaseSigningPublicKeys: []string{pubHex},
	}); err == nil {
		t.Fatal("SECURITY: tampered SHA256SUMS.txt from failover mirror must fail Ed25519 verification closed")
	}
	afterTamper, _ := os.ReadFile(dest2)
	if string(afterTamper) != "untouched-binary" {
		t.Fatal("SECURITY: existing binary was modified despite tampered checksums")
	}
}

func TestSafeReleaseRedirectGuard(t *testing.T) {
	check := safeReleaseRedirect("https://codeberg.org/openface-ai/openface/releases/download/v0.5.0/openface")
	via := []*http.Request{{URL: &url.URL{Scheme: "https", Host: "codeberg.org"}}}

	// Public HTTPS CDN redirect is allowed and strips sensitive headers.
	cdnReq := &http.Request{
		URL:    &url.URL{Scheme: "https", Host: "objects.cdn.example", Path: "/release.bin"},
		Header: http.Header{"Authorization": []string{"Bearer secret"}, "Cookie": []string{"sid=1"}},
	}
	if err := check(cdnReq, via); err != nil {
		t.Fatalf("expected public HTTPS CDN redirect to pass, got %v", err)
	}
	if cdnReq.Header.Get("Authorization") != "" || cdnReq.Header.Get("Cookie") != "" {
		t.Fatal("SECURITY: Authorization/Cookie headers must be stripped on cross-host redirect")
	}

	// Non-HTTPS downgrades and private/loopback/metadata/non-canonical/onion SSRF targets MUST be blocked.
	blocked := []string{
		"http://codeberg.org/downgrade",
		"https://127.0.0.1/secret",
		"https://169.254.169.254/latest/meta-data/",
		"https://10.0.0.5/internal",
		"https://[::1]/secret",
		"https://0xa9fea9fe/meta",
		"https://localhost/admin",
		"https://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/bin",
	}
	for _, raw := range blocked {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := check(&http.Request{URL: u, Header: make(http.Header)}, via); err == nil {
			t.Fatalf("SECURITY: safeReleaseRedirect must block redirect to %q", raw)
		}
	}

	// Explicit loopback test source allows loopback redirect, still blocks cloud metadata IP.
	localCheck := safeReleaseRedirect("http://127.0.0.1:18080/releases")
	localVia := []*http.Request{{URL: &url.URL{Scheme: "http", Host: "127.0.0.1:18080"}}}
	if err := localCheck(&http.Request{URL: &url.URL{Scheme: "http", Host: "127.0.0.1:18081"}, Header: make(http.Header)}, localVia); err != nil {
		t.Fatalf("expected loopback test redirect to pass, got %v", err)
	}
	if err := localCheck(&http.Request{URL: &url.URL{Scheme: "http", Host: "169.254.169.254"}, Header: make(http.Header)}, localVia); err == nil {
		t.Fatal("SECURITY: loopback test redirect must still block cloud metadata IP")
	}
}

func TestUpdaterAuditHardening404FailoverCleartextRejectMissingSigAndRedaction(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	payload := []byte("#!/bin/sh\necho openface-v0.5.1\n")
	sumArr := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sumArr[:])
	asset := AssetName("openface", "linux", "amd64")
	sumsBody := fmt.Sprintf("%s  %s\n", sumHex, asset)
	validSig, err := SignChecksums("v0.5.1", []byte(sumsBody), priv)
	if err != nil {
		t.Fatal(err)
	}

	// 1. M-5: GitHub HTTP 404 across CheckLatest + FetchChecksums + InstallVerifiedBinary
	//    seamlessly fails over to Codeberg / OpenFace Mirror!
	t.Run("GitHub404FailsOverAcrossAllStages", func(t *testing.T) {
		client404 := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Host {
				case "api.github.com", "github.com":
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("repo 404")), Header: make(http.Header)}, nil
				case "codeberg.org":
					switch r.URL.Path {
					case "/api/v1/repos/openface-ai/openface/releases/latest":
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"tag_name":"v0.5.1","html_url":"https://codeberg.org/openface-ai/openface/releases/tag/v0.5.1"}`)), Header: make(http.Header)}, nil
					case "/openface-ai/openface/releases/download/v0.5.1/SHA256SUMS.txt":
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(sumsBody)), Header: make(http.Header)}, nil
					case "/openface-ai/openface/releases/download/v0.5.1/SHA256SUMS.txt.sig":
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(validSig + "\n")), Header: make(http.Header)}, nil
					case "/openface-ai/openface/releases/download/v0.5.1/" + asset:
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(payload)), Header: make(http.Header)}, nil
					}
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("not found")), Header: make(http.Header)}, nil
			}),
		}

		dest := filepath.Join(t.TempDir(), "openface")
		if err := os.WriteFile(dest, []byte("old-binary"), 0o755); err != nil {
			t.Fatal(err)
		}
		res, gotSHA, err := SelfUpdate(context.Background(), "openface", dest, Options{
			CurrentVersion:           "0.5.0",
			HTTPClient:               client404,
			GOOS:                     "linux",
			GOARCH:                   "amd64",
			ReleaseSigningPublicKeys: []string{pubHex},
		})
		if err != nil {
			t.Fatalf("expected GitHub 404 to fail over cleanly to Codeberg, got err=%v", err)
		}
		if res.Source != "codeberg" || res.LatestVersion != "0.5.1" || gotSHA != sumHex {
			t.Fatalf("unexpected failover result: res=%+v sha=%s", res, gotSHA)
		}
		gotBin, _ := os.ReadFile(dest)
		if !bytes.Equal(gotBin, payload) {
			t.Fatal("expected binary upgraded from Codeberg failover")
		}
	})

	// 2. M-5: CheckLatest continues to next source when source 0 returns empty/invalid tag JSON.
	t.Run("CheckLatestInvalidOrEmptyTagFailsOver", func(t *testing.T) {
		clientBadTag := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Host {
				case "api.github.com":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"tag_name":""}`)), Header: make(http.Header)}, nil
				case "codeberg.org":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"tag_name":"../bad"}`)), Header: make(http.Header)}, nil
				case "openface.co":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"tag_name":"v0.5.1"}`)), Header: make(http.Header)}, nil
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("404")), Header: make(http.Header)}, nil
			}),
		}
		res, err := CheckLatest(context.Background(), Options{
			CurrentVersion: "0.5.0",
			HTTPClient:     clientBadTag,
		})
		if err != nil {
			t.Fatalf("expected invalid/empty tag JSON to fail over to openface.co, got err=%v", err)
		}
		if res.Source != "openface-primary" || res.LatestVersion != "0.5.1" {
			t.Fatalf("unexpected CheckLatest failover result: %+v", res)
		}
	})

	// 3. M-5 fail-closed invariant: Missing .sig (404) alongside 200 SHA256SUMS.txt MUST fail closed
	//    immediately even when a second valid signed source exists!
	t.Run("MissingSigAlongside200SumsStillFailsClosed", func(t *testing.T) {
		var hitSecond bool
		clientMissingSig := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Host {
				case "github.com":
					if strings.HasSuffix(r.URL.Path, "/SHA256SUMS.txt") {
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(sumsBody)), Header: make(http.Header)}, nil
					}
					if strings.HasSuffix(r.URL.Path, "/SHA256SUMS.txt.sig") {
						return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("missing sig")), Header: make(http.Header)}, nil
					}
				case "codeberg.org":
					hitSecond = true
					if strings.HasSuffix(r.URL.Path, "/SHA256SUMS.txt") {
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(sumsBody)), Header: make(http.Header)}, nil
					}
					if strings.HasSuffix(r.URL.Path, "/SHA256SUMS.txt.sig") {
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(validSig + "\n")), Header: make(http.Header)}, nil
					}
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("404")), Header: make(http.Header)}, nil
			}),
		}

		if _, err := FetchChecksums(context.Background(), "v0.5.1", Options{
			CurrentVersion:           "0.5.0",
			HTTPClient:               clientMissingSig,
			ReleaseSigningPublicKeys: []string{pubHex},
			ReleaseSources: []ReleaseSource{
				{Name: "github", DownloadBaseURL: "https://github.com/openface-ai/openface/releases/download"},
				{Name: "codeberg", DownloadBaseURL: "https://codeberg.org/openface-ai/openface/releases/download"},
			},
		}); err == nil {
			t.Fatal("SECURITY: 404 SHA256SUMS.txt.sig alongside 200 SHA256SUMS.txt must fail closed")
		}
		if hitSecond {
			t.Fatal("SECURITY: missing .sig alongside 200 SHA256SUMS.txt must fail closed immediately without falling through")
		}
	})

	// 4. L-2: Cleartext http://public.example/releases MUST be rejected in ExtraReleaseMirrors
	//    and OPENFACE_RELEASE_MIRRORS, while https:// and loopback http://127.0.0.1 are accepted.
	t.Run("RejectsCleartextExtraReleaseMirrors", func(t *testing.T) {
		t.Setenv("OPENFACE_RELEASE_MIRRORS", "http://env-cleartext.example/releases, https://env-tls.example/releases")
		sources := parseExtraMirrorSources([]string{
			"http://public.example/releases",
			"HTTP://PUBLIC2.EXAMPLE/releases",
			"https://mirror-ok.example/releases",
			"http://127.0.0.1:18080/releases",
		}, true)
		var gotBases []string
		for _, s := range sources {
			gotBases = append(gotBases, s.DownloadBaseURL)
			if strings.Contains(strings.ToLower(s.DownloadBaseURL), "public") || strings.Contains(strings.ToLower(s.DownloadBaseURL), "env-cleartext") {
				t.Fatalf("SECURITY: cleartext non-loopback extra mirror must be rejected, got %+v", s)
			}
		}
		if len(gotBases) != 3 {
			t.Fatalf("expected 3 allowed extra mirrors (2 https + 1 loopback), got %v", gotBases)
		}
	})

	// 5. M-1: client.Do errors redact embedded credentials and query tokens across all 3 methods.
	t.Run("RedactsURLErrorsAcrossUpdaterMethods", func(t *testing.T) {
		secretPass := "UpdaterSecretToken42"
		errClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return nil, &url.Error{
					Op:  "Get",
					URL: "https://user:" + secretPass + "@mirror.example/releases?token=" + secretPass,
					Err: fmt.Errorf("dial failed"),
				}
			}),
		}
		src := []ReleaseSource{{
			Name:            "leaky-mirror",
			LatestAPIURL:    "https://mirror.example/latest.json",
			DownloadBaseURL: "https://mirror.example/releases",
			MirrorLayout:    true,
		}}
		opts := Options{
			CurrentVersion:           "0.5.0",
			HTTPClient:               errClient,
			GOOS:                     "linux",
			GOARCH:                   "amd64",
			ReleaseSources:           src,
			ReleaseSigningPublicKeys: []string{pubHex},
		}

		if _, err := CheckLatest(context.Background(), opts); err == nil || strings.Contains(err.Error(), secretPass) {
			t.Fatalf("SECURITY: CheckLatest leaked URL secret in error: %v", err)
		}
		if _, err := FetchChecksums(context.Background(), "v0.5.1", opts); err == nil || strings.Contains(err.Error(), secretPass) {
			t.Fatalf("SECURITY: FetchChecksums leaked URL secret in error: %v", err)
		}
		if _, err := InstallVerifiedBinary(context.Background(), "v0.5.1", "openface", filepath.Join(t.TempDir(), "openface"), map[string]string{asset: sumHex}, opts); err == nil || strings.Contains(err.Error(), secretPass) {
			t.Fatalf("SECURITY: InstallVerifiedBinary leaked URL secret in error: %v", err)
		}
	})
}

type failingReader struct {
	prefix []byte
	sent   bool
	err    error
}

func (f *failingReader) Read(p []byte) (int, error) {
	if !f.sent {
		f.sent = true
		n := copy(p, f.prefix)
		return n, nil
	}
	return 0, f.err
}

func TestUpdaterPreferredSourceAffinityAndMidStreamResetFailover(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	payload := []byte("#!/bin/sh\necho openface-v0.5.2-verified\n")
	sumArr := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sumArr[:])
	asset := AssetName("openface", "linux", "amd64")
	sumsBody := fmt.Sprintf("%s  %s\n", sumHex, asset)
	validSig, err := SignChecksums("v0.5.2", []byte(sumsBody), priv)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Winning-source affinity: CheckLatest fails on github/codeberg/openface-primary and wins on openface-fi.
	//    FetchChecksums + InstallVerifiedBinary MUST go straight to openface-fi first (zero wasted hits on failed hosts).
	t.Run("WinningSourceAffinity", func(t *testing.T) {
		var dlHosts []string
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "/v0.5.2/") {
					dlHosts = append(dlHosts, r.URL.Host)
				}
				switch r.URL.Host {
				case "api.github.com", "github.com", "codeberg.org", "openface.co":
					return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("down")), Header: make(http.Header)}, nil
				case "openface.fi":
					switch r.URL.Path {
					case "/releases/latest.json":
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"tag_name":"v0.5.2"}`)), Header: make(http.Header)}, nil
					case "/releases/v0.5.2/SHA256SUMS.txt":
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(sumsBody)), Header: make(http.Header)}, nil
					case "/releases/v0.5.2/SHA256SUMS.txt.sig":
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(validSig + "\n")), Header: make(http.Header)}, nil
					case "/releases/v0.5.2/" + asset:
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(payload)), Header: make(http.Header)}, nil
					}
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("404")), Header: make(http.Header)}, nil
			}),
		}

		dest := filepath.Join(t.TempDir(), "openface")
		if err := os.WriteFile(dest, []byte("old-binary"), 0o755); err != nil {
			t.Fatal(err)
		}
		res, gotSHA, err := SelfUpdate(context.Background(), "openface", dest, Options{
			CurrentVersion:           "0.5.1",
			HTTPClient:               client,
			GOOS:                     "linux",
			GOARCH:                   "amd64",
			ReleaseSigningPublicKeys: []string{pubHex},
		})
		if err != nil {
			t.Fatalf("SelfUpdate failed: %v", err)
		}
		if res.Source != "openface-fi" || gotSHA != sumHex {
			t.Fatalf("unexpected SelfUpdate result: res=%+v sha=%s", res, gotSHA)
		}
		if len(dlHosts) != 3 {
			t.Fatalf("expected exactly 3 artifact fetches directly on winning source openface.fi (sums, sig, bin), got %v", dlHosts)
		}
		for _, h := range dlHosts {
			if h != "openface.fi" {
				t.Fatalf("expected winning-source affinity to hit only openface.fi for checksums+binary, got %v", dlHosts)
			}
		}
		gotBin, _ := os.ReadFile(dest)
		if !bytes.Equal(gotBin, payload) {
			t.Fatalf("installed binary mismatch: got %q", string(gotBin))
		}
	})

	// 2. Mid-stream connection reset after HTTP 200 cleanly truncates temp file and fails over to next mirror!
	t.Run("MidStreamResetFailsOverCleanly", func(t *testing.T) {
		var attempts []string
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				attempts = append(attempts, r.URL.Host)
				switch r.URL.Host {
				case "reset.example":
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body: io.NopCloser(&failingReader{
							prefix: []byte("PARTIAL-CORRUPT-BYTES-BEFORE-TCP-RESET"),
							err:    io.ErrUnexpectedEOF,
						}),
					}, nil
				case "healthy.example":
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(bytes.NewReader(payload)),
					}, nil
				default:
					return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("404"))}, nil
				}
			}),
		}

		dest := filepath.Join(t.TempDir(), "openface")
		if err := os.WriteFile(dest, []byte("old-binary"), 0o755); err != nil {
			t.Fatal(err)
		}
		gotSHA, err := InstallVerifiedBinary(context.Background(), "v0.5.2", "openface", dest, map[string]string{asset: sumHex}, Options{
			CurrentVersion: "0.5.1",
			HTTPClient:     client,
			GOOS:           "linux",
			GOARCH:         "amd64",
			ReleaseSources: []ReleaseSource{
				{Name: "healthy", DownloadBaseURL: "https://healthy.example/releases", MirrorLayout: true},
				{Name: "resetting", DownloadBaseURL: "https://reset.example/releases", MirrorLayout: true},
			},
			PreferredSource: "resetting", // also exercises explicit PreferredSource ordering!
		})
		if err != nil {
			t.Fatalf("expected mid-stream reset to fail over to healthy mirror, got err=%v", err)
		}
		if gotSHA != sumHex {
			t.Fatalf("SHA-256 mismatch: got=%s want=%s", gotSHA, sumHex)
		}
		if len(attempts) != 2 || attempts[0] != "reset.example" || attempts[1] != "healthy.example" {
			t.Fatalf("expected preferred resetting mirror tried first then healthy mirror, got %v", attempts)
		}
		gotBin, _ := os.ReadFile(dest)
		if !bytes.Equal(gotBin, payload) {
			t.Fatalf("expected clean truncated failover binary without leftover prefix bytes, got %q", string(gotBin))
		}
	})
}
