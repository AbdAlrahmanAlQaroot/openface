// Package updater provides privacy-respecting 24h release update checks and
// SHA-256 verified atomic binary upgrades from official GitHub Releases.
package updater

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/openface-ai/openface/pkg/manifest"
)

const (
	DefaultLatestAPIURL    = "https://api.github.com/repos/openface-ai/openface/releases/latest"
	DefaultDownloadBaseURL = "https://github.com/openface-ai/openface/releases/download"
	DefaultCheckInterval   = 24 * time.Hour
	checksumsSigDomain     = "openface-release-sums-v1\n"
	maxSumsBytes           = 1 << 20
	maxSigBytes            = 4 << 10
	maxBinaryBytes         = 128 << 20
)

// DefaultReleaseSigningKeys holds pinned canonical Ed25519 public keys (64-char hex)
// trusted to sign official OpenFace release SHA256SUMS.txt.sig manifests.
// FetchChecksums enforces tag-bound Ed25519 verification against these keys by default.
var DefaultReleaseSigningKeys = []string{
	"73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a",
}

// CheckResult describes the outcome of comparing the running binary against the latest release.
type CheckResult struct {
	CurrentVersion  string    `json:"current_version"`
	LatestVersion   string    `json:"latest_version"`
	UpdateAvailable bool      `json:"update_available"`
	ReleaseURL      string    `json:"release_url,omitempty"`
	CheckedAt       time.Time `json:"checked_at"`
	FromCache       bool      `json:"from_cache,omitempty"`
}

// Options configures update checking and self-update downloads.
type Options struct {
	CurrentVersion           string
	TargetVersion            string // Optional explicit tag (e.g. "v0.2.7"); empty = latest release
	CacheDir                 string
	LatestAPIURL             string
	DownloadBaseURL          string
	HTTPClient               *http.Client
	ForceCheck               bool
	GOOS                     string
	GOARCH                   string
	ReleaseSigningPublicKeys []string // Optional Ed25519 hex public keys to verify SHA256SUMS.txt.sig
	RequireSignedChecksums   bool     // Fail closed if SHA256SUMS.txt.sig is missing or invalid
}

type cachedCheck struct {
	LatestVersion string    `json:"latest_version"`
	ReleaseURL    string    `json:"release_url,omitempty"`
	CheckedAt     time.Time `json:"checked_at"`
}

func safeGitHubRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("updater: stopped after 10 redirects")
	}
	if !strings.EqualFold(req.URL.Scheme, "https") {
		return fmt.Errorf("updater: blocked non-HTTPS redirect to %s", req.URL.Scheme)
	}
	host := strings.ToLower(req.URL.Hostname())
	allowed := host == "github.com" || host == "api.github.com" ||
		strings.HasSuffix(host, ".github.com") || strings.HasSuffix(host, ".githubusercontent.com")
	if !allowed {
		return fmt.Errorf("updater: blocked redirect to untrusted host %q", host)
	}
	return nil
}

func defaultHTTPClient(timeout time.Duration, rawURL string) *http.Client {
	c := &http.Client{Timeout: timeout}
	if u, err := url.Parse(rawURL); err == nil {
		host := strings.ToLower(u.Hostname())
		if host == "github.com" || host == "api.github.com" {
			c.CheckRedirect = safeGitHubRedirect
		}
	}
	return c
}
// Disabled reports whether update checks are opted out via OPENFACE_NO_UPDATE_CHECK.
func Disabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("OPENFACE_NO_UPDATE_CHECK")))
	return v == "1" || v == "true" || v == "yes"
}

// NormalizeVersion strips a leading "v" or "V" and surrounding whitespace.
func NormalizeVersion(v string) string {
	s := strings.TrimSpace(v)
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		s = s[1:]
	}
	return s
}

type parsedSemver struct {
	core [3]int
	pre  []string
}

// CompareSemver returns -1 if a < b, 0 if a == b, or +1 if a > b,
// implementing SemVer 2.0.0 precedence (including pre-release identifier
// ordering and ignoring +build metadata).
func CompareSemver(a, b string) int {
	pa := parseSemver(a)
	pb := parseSemver(b)
	for i := 0; i < 3; i++ {
		if pa.core[i] < pb.core[i] {
			return -1
		}
		if pa.core[i] > pb.core[i] {
			return 1
		}
	}
	if len(pa.pre) == 0 && len(pb.pre) == 0 {
		return 0
	}
	if len(pa.pre) == 0 {
		return 1
	}
	if len(pb.pre) == 0 {
		return -1
	}
	for i := 0; i < len(pa.pre) && i < len(pb.pre); i++ {
		ia, ib := pa.pre[i], pb.pre[i]
		if ia == ib {
			continue
		}
		numA := isASCIIAllDigits(ia)
		numB := isASCIIAllDigits(ib)
		switch {
		case numA && numB:
			if c := compareNumericIdent(ia, ib); c != 0 {
				return c
			}
		case numA && !numB:
			return -1
		case !numA && numB:
			return 1
		default:
			if ia < ib {
				return -1
			}
			return 1
		}
	}
	if len(pa.pre) < len(pb.pre) {
		return -1
	}
	if len(pa.pre) > len(pb.pre) {
		return 1
	}
	return 0
}

func parseSemver(raw string) parsedSemver {
	s := NormalizeVersion(raw)
	// Per SemVer 2.0.0, build metadata (+...) does not affect precedence.
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var pre []string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		preStr := s[idx+1:]
		s = s[:idx]
		if preStr != "" {
			pre = strings.Split(preStr, ".")
		}
	}
	parts := strings.Split(s, ".")
	var core [3]int
	for i := 0; i < 3 && i < len(parts); i++ {
		n, _ := strconv.Atoi(parts[i])
		core[i] = n
	}
	return parsedSemver{core: core, pre: pre}
}

func isASCIIAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func compareNumericIdent(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// IsSafeReleaseTag validates a tag like "v0.2.6" or "0.2.6-rc1" before interpolating into URLs.
func IsSafeReleaseTag(tag string) bool {
	s := strings.TrimSpace(tag)
	if len(s) == 0 || len(s) > 48 {
		return false
	}
	if strings.Contains(s, "..") || strings.ContainsAny(s, `/\?&# `) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '.' || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return strings.Contains(NormalizeVersion(s), ".")
}

// CheckLatest checks whether a newer OpenFace release is available, using a 24h local cache
// unless ForceCheck is true.
func CheckLatest(ctx context.Context, opts Options) (CheckResult, error) {
	res := CheckResult{CurrentVersion: NormalizeVersion(opts.CurrentVersion)}
	cachePath := ""
	if opts.CacheDir != "" {
		cachePath = filepath.Join(opts.CacheDir, "update_check.json")
	}

	if !opts.ForceCheck && cachePath != "" {
		if raw, err := os.ReadFile(cachePath); err == nil {
			var cc cachedCheck
			if json.Unmarshal(raw, &cc) == nil && cc.LatestVersion != "" && time.Since(cc.CheckedAt) < DefaultCheckInterval {
				res.LatestVersion = NormalizeVersion(cc.LatestVersion)
				res.ReleaseURL = cc.ReleaseURL
				res.CheckedAt = cc.CheckedAt
				res.FromCache = true
				res.UpdateAvailable = CompareSemver(res.CurrentVersion, res.LatestVersion) < 0
				return res, nil
			}
		}
	}

	apiURL := opts.LatestAPIURL
	if apiURL == "" {
		apiURL = DefaultLatestAPIURL
	}
	client := opts.HTTPClient
	if client == nil {
		client = defaultHTTPClient(4*time.Second, apiURL)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return res, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "openface-updater/"+res.CurrentVersion)

	resp, err := client.Do(req)
	if err != nil {
		return res, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return res, fmt.Errorf("release check HTTP %d", resp.StatusCode)
	}
	var payload struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return res, err
	}
	if !IsSafeReleaseTag(payload.TagName) {
		return res, fmt.Errorf("unexpected release tag %q", payload.TagName)
	}

	now := time.Now().UTC()
	res.LatestVersion = NormalizeVersion(payload.TagName)
	res.ReleaseURL = payload.HTMLURL
	res.CheckedAt = now
	res.UpdateAvailable = CompareSemver(res.CurrentVersion, res.LatestVersion) < 0

	if cachePath != "" {
		_ = os.MkdirAll(filepath.Dir(cachePath), 0o755)
		cc := cachedCheck{LatestVersion: res.LatestVersion, ReleaseURL: res.ReleaseURL, CheckedAt: now}
		if raw, err := json.MarshalIndent(cc, "", "  "); err == nil {
			tmp := cachePath + ".tmp"
			if os.WriteFile(tmp, raw, 0o644) == nil {
				_ = os.Rename(tmp, cachePath)
			}
		}
	}
	return res, nil
}

// AssetName returns the official release asset filename for a binary on the given OS/arch.
func AssetName(binName, goos, goarch string) string {
	ext := ""
	if goos == "windows" {
		ext = ".exe"
	}
	return fmt.Sprintf("%s-%s-%s%s", binName, goos, goarch, ext)
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// ParseSHA256Sums parses a sha256sum file into filename -> lowercase hex sha256.
func ParseSHA256Sums(r io.Reader) map[string]string {
	out := make(map[string]string)
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		fields := strings.Fields(strings.TrimSpace(sc.Text()))
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		name = filepath.Base(name)
		if isHex64(sum) {
			out[name] = sum
		}
	}
	if sc.Err() != nil {
		return nil
	}
	return out
}

func checksumsSigningMessage(tag string, sumsBytes []byte) []byte {
	normTag := NormalizeVersion(tag)
	msg := make([]byte, 0, len(checksumsSigDomain)+len(normTag)+1+len(sumsBytes))
	msg = append(msg, checksumsSigDomain...)
	msg = append(msg, normTag...)
	msg = append(msg, '\n')
	msg = append(msg, sumsBytes...)
	return msg
}

// SignChecksums signs raw SHA256SUMS.txt bytes bound to the normalized release tag using
// an Ed25519 release signing key over "openface-release-sums-v1\n<version>\n<sumsBytes>".
func SignChecksums(tag string, sumsBytes []byte, priv ed25519.PrivateKey) (string, error) {
	if !IsSafeReleaseTag(tag) {
		return "", fmt.Errorf("updater: invalid release tag %q", tag)
	}
	if len(priv) != ed25519.PrivateKeySize {
		return "", fmt.Errorf("updater: invalid Ed25519 private key length %d", len(priv))
	}
	pub := priv.Public().(ed25519.PublicKey)
	if !manifest.ValidateEd25519PublicKey(pub) {
		return "", fmt.Errorf("updater: invalid or small-order Ed25519 public key")
	}
	sig := ed25519.Sign(priv, checksumsSigningMessage(tag, sumsBytes))
	return hex.EncodeToString(sig), nil
}

func parseEd25519Signatures(sigText string) [][]byte {
	var sigs [][]byte
	for _, line := range strings.Split(sigText, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		if idx := strings.LastIndex(s, ":"); idx >= 0 {
			s = strings.TrimSpace(s[idx+1:])
		}
		if len(s) == ed25519.SignatureSize*2 {
			if raw, err := hex.DecodeString(s); err == nil && len(raw) == ed25519.SignatureSize {
				sigs = append(sigs, raw)
				continue
			}
		}
		if raw, err := base64.StdEncoding.DecodeString(s); err == nil && len(raw) == ed25519.SignatureSize {
			sigs = append(sigs, raw)
			continue
		}
		if raw, err := base64.RawStdEncoding.DecodeString(s); err == nil && len(raw) == ed25519.SignatureSize {
			sigs = append(sigs, raw)
		}
	}
	return sigs
}

// VerifyChecksumsSignature verifies that sigText carries a canonical, non-small-order Ed25519
// signature over "openface-release-sums-v1\n<version>\n<sumsBytes>" from at least one trusted key.
// Binding the release tag prevents cross-release rollback/downgrade attacks.
func VerifyChecksumsSignature(tag string, sumsBytes []byte, sigText string, trustedPubKeysHex []string) error {
	if !IsSafeReleaseTag(tag) {
		return fmt.Errorf("updater: invalid release tag %q", tag)
	}
	if len(trustedPubKeysHex) == 0 {
		return fmt.Errorf("updater: signed checksums required but no trusted release signing keys configured")
	}
	var validKeys [][32]byte
	for _, k := range trustedPubKeysHex {
		pk, ok := manifest.ParseCanonicalEd25519PublicKey(k)
		if !ok {
			return fmt.Errorf("updater: rejected invalid or small-order release signing key %q", k)
		}
		validKeys = append(validKeys, pk)
	}
	sigs := parseEd25519Signatures(sigText)
	if len(sigs) == 0 {
		return fmt.Errorf("updater: SHA256SUMS.txt.sig contains no valid 64-byte Ed25519 signature")
	}
	msg := checksumsSigningMessage(tag, sumsBytes)
	for _, sig := range sigs {
		if !manifest.ValidateEd25519PublicKey(sig[:32]) {
			continue
		}
		for _, pk := range validKeys {
			if ed25519.Verify(ed25519.PublicKey(pk[:]), msg, sig) {
				return nil
			}
		}
	}
	return fmt.Errorf("updater: SHA256SUMS.txt.sig failed Ed25519 verification against %d trusted key(s)", len(validKeys))
}

func resolveReleaseSigningKeys(opts Options) ([]string, bool, error) {
	var rawKeys []string
	configured := opts.RequireSignedChecksums
	if len(opts.ReleaseSigningPublicKeys) > 0 {
		configured = true
		for _, k := range opts.ReleaseSigningPublicKeys {
			if s := strings.TrimSpace(k); s != "" {
				rawKeys = append(rawKeys, s)
			}
		}
	} else if envVal, envSet := os.LookupEnv("OPENFACE_RELEASE_SIGNING_KEYS"); envSet && envVal != "" {
		configured = true
		for _, part := range strings.Split(envVal, ",") {
			if s := strings.TrimSpace(part); s != "" {
				rawKeys = append(rawKeys, s)
			}
		}
	} else if len(DefaultReleaseSigningKeys) > 0 {
		configured = true
		for _, k := range DefaultReleaseSigningKeys {
			if s := strings.TrimSpace(k); s != "" {
				rawKeys = append(rawKeys, s)
			}
		}
	}
	if !configured {
		return nil, false, nil
	}
	if len(rawKeys) == 0 {
		return nil, true, fmt.Errorf("updater: release signing keys configured/required but no valid keys provided")
	}
	for _, k := range rawKeys {
		if _, ok := manifest.ParseCanonicalEd25519PublicKey(k); !ok {
			return nil, true, fmt.Errorf("updater: rejected invalid or small-order release signing key %q", k)
		}
	}
	return rawKeys, true, nil
}

// FetchChecksums downloads and parses SHA256SUMS.txt for the given release tag.
// When ReleaseSigningPublicKeys (or OPENFACE_RELEASE_SIGNING_KEYS) are configured, or
// RequireSignedChecksums is true, FetchChecksums validates keys up front, fetches
// SHA256SUMS.txt.sig, and fails closed unless a valid tag-bound Ed25519 signature verifies.
func FetchChecksums(ctx context.Context, tag string, opts Options) (map[string]string, error) {
	if !IsSafeReleaseTag(tag) {
		return nil, fmt.Errorf("invalid release tag %q", tag)
	}
	keys, verifySig, keyErr := resolveReleaseSigningKeys(opts)
	if keyErr != nil {
		return nil, keyErr
	}
	base := opts.DownloadBaseURL
	if base == "" {
		base = DefaultDownloadBaseURL
	}
	base = strings.TrimRight(base, "/")
	client := opts.HTTPClient
	if client == nil {
		client = defaultHTTPClient(30*time.Second, base)
	}
	u := fmt.Sprintf("%s/%s/SHA256SUMS.txt", base, tag)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "openface-updater/"+NormalizeVersion(opts.CurrentVersion))
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch SHA256SUMS.txt HTTP %d", resp.StatusCode)
	}
	sumsBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxSumsBytes+1))
	if err != nil {
		return nil, err
	}
	if len(sumsBytes) > maxSumsBytes {
		return nil, fmt.Errorf("SHA256SUMS.txt exceeds maximum safety limit (%d bytes)", maxSumsBytes)
	}

	if verifySig {
		sigURL := fmt.Sprintf("%s/%s/SHA256SUMS.txt.sig", base, tag)
		sigReq, err := http.NewRequestWithContext(ctx, http.MethodGet, sigURL, nil)
		if err != nil {
			return nil, err
		}
		sigReq.Header.Set("User-Agent", "openface-updater/"+NormalizeVersion(opts.CurrentVersion))
		sigResp, err := client.Do(sigReq)
		if err != nil {
			return nil, fmt.Errorf("fetch SHA256SUMS.txt.sig: %w", err)
		}
		defer sigResp.Body.Close()
		if sigResp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("fetch SHA256SUMS.txt.sig HTTP %d (signed checksums required)", sigResp.StatusCode)
		}
		sigBytes, err := io.ReadAll(io.LimitReader(sigResp.Body, maxSigBytes+1))
		if err != nil {
			return nil, err
		}
		if len(sigBytes) > maxSigBytes {
			return nil, fmt.Errorf("SHA256SUMS.txt.sig exceeds maximum safety limit (%d bytes)", maxSigBytes)
		}
		if err := VerifyChecksumsSignature(tag, sumsBytes, string(sigBytes), keys); err != nil {
			return nil, err
		}
	}

	sums := ParseSHA256Sums(bytes.NewReader(sumsBytes))
	if len(sums) == 0 {
		return nil, fmt.Errorf("empty SHA256SUMS.txt for %s", tag)
	}
	return sums, nil
}

// CheckDirWritable verifies that dir allows creating and removing temporary files
// before starting a release download (so permission errors fail fast).
func CheckDirWritable(dir string) error {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" {
		return fmt.Errorf("updater: empty destination directory")
	}
	f, err := os.CreateTemp(clean, ".openface-writecheck-*")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

// InstallVerifiedBinary downloads binName for tag, verifies its exact SHA-256 against sums,
// and atomically replaces destPath.
func InstallVerifiedBinary(ctx context.Context, tag, binName, destPath string, sums map[string]string, opts Options) (string, error) {
	if !IsSafeReleaseTag(tag) {
		return "", fmt.Errorf("invalid release tag %q", tag)
	}
	goos := opts.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := opts.GOARCH
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	asset := AssetName(binName, goos, goarch)
	wantSHA, ok := sums[asset]
	if !ok {
		return "", fmt.Errorf("asset %q not found in SHA256SUMS.txt for %s", asset, tag)
	}

	base := opts.DownloadBaseURL
	if base == "" {
		base = DefaultDownloadBaseURL
	}
	base = strings.TrimRight(base, "/")
	client := opts.HTTPClient
	if client == nil {
		client = defaultHTTPClient(5*time.Minute, base)
	}
	u := fmt.Sprintf("%s/%s/%s", base, tag, asset)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "openface-updater/"+NormalizeVersion(opts.CurrentVersion))
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s HTTP %d", asset, resp.StatusCode)
	}

	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// Create an unpredictable 0o600 temp file (O_EXCL) so an unverified binary is never executable
	// and predictable-name symlink attacks in shared directories are prevented.
	out, err := os.CreateTemp(dir, ".openface-update-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := out.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	h := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(resp.Body, maxBinaryBytes+1))
	syncErr := out.Sync()
	closeErr := out.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if syncErr != nil {
		return "", syncErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	if written == 0 {
		return "", fmt.Errorf("downloaded empty binary for %s", asset)
	}
	if written > maxBinaryBytes {
		return "", fmt.Errorf("downloaded binary for %s exceeds maximum safety limit (%d bytes)", asset, maxBinaryBytes)
	}
	gotSHA := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(gotSHA, wantSHA) {
		return "", fmt.Errorf("SHA-256 mismatch for %s (got=%s want=%s)", asset, gotSHA, wantSHA)
	}

	// Only mark executable AFTER exact SHA-256 verification passes.
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return "", err
	}
	if err := atomicReplaceBinary(tmpPath, destPath, goos); err != nil {
		return "", err
	}
	return gotSHA, nil
}

func atomicReplaceBinary(tmpPath, destPath, goos string) error {
	if goos == "windows" {
		// Clean up any stale unlocked .old.* files from earlier upgrades best-effort.
		if matches, err := filepath.Glob(destPath + ".old*"); err == nil {
			for _, m := range matches {
				_ = os.Remove(m)
			}
		}
		var randBuf [4]byte
		_, _ = rand.Read(randBuf[:])
		oldPath := destPath + ".old." + hex.EncodeToString(randBuf[:])
		movedOld := false
		if _, err := os.Stat(destPath); err == nil {
			if err := os.Rename(destPath, oldPath); err != nil {
				return err
			}
			movedOld = true
		}
		if err := os.Rename(tmpPath, destPath); err != nil {
			if movedOld {
				_ = os.Rename(oldPath, destPath)
			}
			return err
		}
		if movedOld {
			_ = os.Remove(oldPath)
		}
		return nil
	}
	return os.Rename(tmpPath, destPath)
}

// NotifyIfOutdated checks the 24h release cache (refreshing quickly with a 2s timeout)
// and prints a single concise upgrade hint to w when a newer release exists.
func NotifyIfOutdated(currentVersion, cacheDir string, w io.Writer) {
	if Disabled() || w == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	res, err := CheckLatest(ctx, Options{
		CurrentVersion: currentVersion,
		CacheDir:       cacheDir,
		HTTPClient:     defaultHTTPClient(2*time.Second, DefaultLatestAPIURL),
	})
	if err != nil || !res.UpdateAvailable {
		return
	}
	fmt.Fprintf(w, "[openface] update available: v%s -> v%s (run `openface update` to upgrade; disable with OPENFACE_NO_UPDATE_CHECK=1)\n",
		res.CurrentVersion, res.LatestVersion)
}
