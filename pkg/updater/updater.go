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
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/openface-ai/openface/pkg/fastfetch"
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

// ReleaseSource describes a release metadata and binary download forge or mirror.
// When MirrorLayout is true, LatestAPIURL defaults to <DownloadBaseURL>/latest.json
// and release assets live at <DownloadBaseURL>/<tag>/<asset>.
type ReleaseSource struct {
	Name            string
	LatestAPIURL    string
	DownloadBaseURL string
	MirrorLayout    bool
}

// DefaultReleaseSources defines the ordered multi-forge/mirror failover chain for
// release discovery and binary downloads. Every source is subject to mandatory
// fail-closed Ed25519 SHA256SUMS.txt.sig verification against DefaultReleaseSigningKeys.
var DefaultReleaseSources = []ReleaseSource{
	{
		Name:            "github",
		LatestAPIURL:    DefaultLatestAPIURL,
		DownloadBaseURL: DefaultDownloadBaseURL,
		MirrorLayout:    false,
	},
	{
		Name:            "codeberg",
		LatestAPIURL:    "https://codeberg.org/api/v1/repos/openface-ai/openface/releases/latest",
		DownloadBaseURL: "https://codeberg.org/openface-ai/openface/releases/download",
		MirrorLayout:    false,
	},
	{
		Name:            "openface-primary",
		LatestAPIURL:    "https://openface.co/releases/latest.json",
		DownloadBaseURL: "https://openface.co/releases",
		MirrorLayout:    true,
	},
	{
		Name:            "openface-fi",
		LatestAPIURL:    "https://openface.fi/releases/latest.json",
		DownloadBaseURL: "https://openface.fi/releases",
		MirrorLayout:    true,
	},
	{
		Name:            "openface-cx",
		LatestAPIURL:    "https://openface.cx/releases/latest.json",
		DownloadBaseURL: "https://openface.cx/releases",
		MirrorLayout:    true,
	},
	{
		Name:            "openface-us-mirror",
		LatestAPIURL:    "https://us.mirror.openface.co/releases/latest.json",
		DownloadBaseURL: "https://us.mirror.openface.co/releases",
		MirrorLayout:    true,
	},
	{
		Name:            "openface-se-mirror",
		LatestAPIURL:    "https://se.mirror.openface.co/releases/latest.json",
		DownloadBaseURL: "https://se.mirror.openface.co/releases",
		MirrorLayout:    true,
	},
}

// CheckResult describes the outcome of comparing the running binary against the latest release.
type CheckResult struct {
	CurrentVersion  string    `json:"current_version"`
	LatestVersion   string    `json:"latest_version"`
	UpdateAvailable bool      `json:"update_available"`
	ReleaseURL      string    `json:"release_url,omitempty"`
	Source          string    `json:"source,omitempty"`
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
	ReleaseSources           []ReleaseSource // Optional ordered failover sources override
	ExtraReleaseMirrors      []string        // Optional extra release mirror base URLs (also honors OPENFACE_RELEASE_MIRRORS)
	PreferredSource          string          // Optional release source name to try first (e.g. CheckResult.Source)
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
	Source        string    `json:"source,omitempty"`
	CheckedAt     time.Time `json:"checked_at"`
}

func isLoopbackTestURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func isBlockedReleaseRedirectHost(rawHost string) bool {
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(rawHost)), ".")
	if host == "" {
		return true
	}
	if fastfetch.IsNonCanonicalIPv4Literal(rawHost) {
		return true
	}
	if ip := fastfetch.ParseHostIP(rawHost); ip != nil {
		return fastfetch.IsBlockedIP(ip, false)
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		host == "onion" || strings.HasSuffix(host, ".onion") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return true
	}
	return false
}

// safeReleaseRedirect returns a transport-agnostic redirect guard enforcing max 10 hops,
// HTTPS-only redirects (except explicit loopback test origins), SSRF/private/metadata IP
// blocking, and credential stripping across origins.
func safeReleaseRedirect(sourceURL string) func(req *http.Request, via []*http.Request) error {
	allowLoopback := isLoopbackTestURL(sourceURL)
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("updater: stopped after 10 redirects")
		}
		scheme := strings.ToLower(req.URL.Scheme)
		if allowLoopback {
			if scheme != "http" && scheme != "https" {
				return fmt.Errorf("updater: blocked redirect to unsupported scheme %q", req.URL.Scheme)
			}
			if !isLoopbackTestURL(req.URL.String()) {
				return fmt.Errorf("updater: blocked loopback test redirect to non-loopback host %q", req.URL.Hostname())
			}
		} else {
			if scheme != "https" {
				return fmt.Errorf("updater: blocked non-HTTPS redirect to %s", req.URL.Scheme)
			}
			if isBlockedReleaseRedirectHost(req.URL.Hostname()) {
				return fmt.Errorf("updater: blocked redirect to restricted/private host %q", req.URL.Hostname())
			}
		}
		if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
		}
		return nil
	}
}

func defaultHTTPClient(timeout time.Duration, rawURL string) *http.Client {
	allowLocal := isLoopbackTestURL(rawURL)
	tr, err := fastfetch.NewSafeTransportWithProxyOptions(allowLocal, 4, "")
	if err != nil {
		tr = fastfetch.NewSafeTransport(allowLocal, 4)
	}
	tr.ResponseHeaderTimeout = 30 * time.Second
	tr.IdleConnTimeout = 30 * time.Second
	return &http.Client{
		Transport:     tr,
		Timeout:       timeout,
		CheckRedirect: safeReleaseRedirect(rawURL),
	}
}

func isRetryableReleaseStatus(code int) bool {
	return code >= 500 ||
		code == http.StatusTooManyRequests ||
		code == http.StatusForbidden ||
		code == http.StatusUnavailableForLegalReasons
}

func normalizeReleaseSource(src ReleaseSource) ReleaseSource {
	src.Name = strings.TrimSpace(src.Name)
	src.LatestAPIURL = strings.TrimSpace(src.LatestAPIURL)
	src.DownloadBaseURL = strings.TrimRight(strings.TrimSpace(src.DownloadBaseURL), "/")
	if src.MirrorLayout && src.LatestAPIURL == "" && src.DownloadBaseURL != "" {
		src.LatestAPIURL = src.DownloadBaseURL + "/latest.json"
	}
	if src.Name == "" {
		if u, err := url.Parse(src.DownloadBaseURL); err == nil && u.Hostname() != "" {
			src.Name = strings.ToLower(u.Hostname())
		} else if u, err := url.Parse(src.LatestAPIURL); err == nil && u.Hostname() != "" {
			src.Name = strings.ToLower(u.Hostname())
		} else {
			src.Name = "custom"
		}
	}
	return src
}

func parseExtraMirrorSources(extra []string, includeEnv bool) []ReleaseSource {
	var rawList []string
	for _, entry := range extra {
		for _, part := range strings.Split(entry, ",") {
			if s := strings.TrimRight(strings.TrimSpace(part), "/"); s != "" {
				rawList = append(rawList, s)
			}
		}
	}
	if includeEnv {
		if env := strings.TrimSpace(os.Getenv("OPENFACE_RELEASE_MIRRORS")); env != "" {
			for _, part := range strings.Split(env, ",") {
				if s := strings.TrimRight(strings.TrimSpace(part), "/"); s != "" {
					rawList = append(rawList, s)
				}
			}
		}
	}
	out := make([]ReleaseSource, 0, len(rawList))
	for _, base := range rawList {
		lower := strings.ToLower(base)
		if !strings.HasPrefix(lower, "https://") {
			if !(strings.HasPrefix(lower, "http://") && isLoopbackTestURL(base)) {
				continue
			}
		}
		name := "mirror"
		if u, err := url.Parse(base); err == nil && u.Hostname() != "" {
			name = "mirror-" + strings.ToLower(u.Hostname())
		}
		out = append(out, ReleaseSource{
			Name:            name,
			LatestAPIURL:    base + "/latest.json",
			DownloadBaseURL: base,
			MirrorLayout:    true,
		})
	}
	return out
}

func resolveReleaseSources(opts Options, forCheck bool) []ReleaseSource {
	promotePreferred := func(list []ReleaseSource) []ReleaseSource {
		pref := strings.TrimSpace(opts.PreferredSource)
		if pref == "" || len(list) <= 1 {
			return list
		}
		idx := -1
		for i, src := range list {
			if strings.EqualFold(src.Name, pref) {
				idx = i
				break
			}
		}
		if idx <= 0 {
			return list
		}
		reordered := make([]ReleaseSource, 0, len(list))
		reordered = append(reordered, list[idx])
		reordered = append(reordered, list[:idx]...)
		reordered = append(reordered, list[idx+1:]...)
		return reordered
	}
	dedup := func(list []ReleaseSource) []ReleaseSource {
		out := make([]ReleaseSource, 0, len(list))
		seen := make(map[string]bool, len(list))
		for _, raw := range list {
			src := normalizeReleaseSource(raw)
			key := src.DownloadBaseURL
			if forCheck {
				key = src.LatestAPIURL
			}
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, src)
		}
		return promotePreferred(out)
	}

	if len(opts.ReleaseSources) > 0 {
		combined := append([]ReleaseSource(nil), opts.ReleaseSources...)
		combined = append(combined, parseExtraMirrorSources(opts.ExtraReleaseMirrors, false)...)
		return dedup(combined)
	}
	// Preserve exact single-source behavior when explicit LatestAPIURL or DownloadBaseURL is passed.
	if forCheck && strings.TrimSpace(opts.LatestAPIURL) != "" {
		return dedup([]ReleaseSource{{
			Name:            "custom",
			LatestAPIURL:    opts.LatestAPIURL,
			DownloadBaseURL: opts.DownloadBaseURL,
		}})
	}
	if !forCheck && strings.TrimSpace(opts.DownloadBaseURL) != "" {
		return dedup([]ReleaseSource{{
			Name:            "custom",
			LatestAPIURL:    opts.LatestAPIURL,
			DownloadBaseURL: opts.DownloadBaseURL,
		}})
	}

	combined := make([]ReleaseSource, 0, len(DefaultReleaseSources)+len(opts.ExtraReleaseMirrors)+2)
	combined = append(combined, DefaultReleaseSources...)
	combined = append(combined, parseExtraMirrorSources(opts.ExtraReleaseMirrors, true)...)
	return dedup(combined)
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
				res.Source = cc.Source
				res.CheckedAt = cc.CheckedAt
				res.FromCache = true
				res.UpdateAvailable = CompareSemver(res.CurrentVersion, res.LatestVersion) < 0
				return res, nil
			}
		}
	}

	sources := resolveReleaseSources(opts, true)
	if len(sources) == 0 {
		return res, fmt.Errorf("updater: no release sources configured")
	}

	var lastErr error
	for i, src := range sources {
		if ctx.Err() != nil {
			lastErr = ctx.Err()
			break
		}
		client := opts.HTTPClient
		ownedClient := false
		if client == nil {
			client = defaultHTTPClient(6*time.Second, src.LatestAPIURL)
			ownedClient = true
		}
		closeOwned := func() {
			if ownedClient {
				client.CloseIdleConnections()
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.LatestAPIURL, nil)
		if err != nil {
			closeOwned()
			lastErr = fastfetch.RedactURLError(err)
			continue
		}
		if src.MirrorLayout {
			req.Header.Set("Accept", "application/json")
		} else {
			req.Header.Set("Accept", "application/vnd.github+json")
		}
		req.Header.Set("User-Agent", "openface-updater/"+res.CurrentVersion)

		resp, err := client.Do(req)
		if err != nil {
			closeOwned()
			lastErr = fmt.Errorf("release check (%s): %w", src.Name, fastfetch.RedactURLError(err))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			closeOwned()
			lastErr = fmt.Errorf("release check HTTP %d (%s)", resp.StatusCode, src.Name)
			if isRetryableReleaseStatus(resp.StatusCode) || (resp.StatusCode == http.StatusNotFound && i < len(sources)-1) {
				continue
			}
			return res, lastErr
		}
		var payload struct {
			TagName    string `json:"tag_name"`
			Tag        string `json:"tag"`
			Version    string `json:"version"`
			HTMLURL    string `json:"html_url"`
			ReleaseURL string `json:"release_url"`
		}
		decErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload)
		_ = resp.Body.Close()
		closeOwned()
		if decErr != nil {
			lastErr = fmt.Errorf("decode release metadata (%s): %w", src.Name, decErr)
			if i < len(sources)-1 {
				continue
			}
			return res, lastErr
		}
		tagName := strings.TrimSpace(payload.TagName)
		if tagName == "" {
			tagName = strings.TrimSpace(payload.Tag)
		}
		if tagName == "" {
			tagName = strings.TrimSpace(payload.Version)
		}
		if !IsSafeReleaseTag(tagName) {
			lastErr = fmt.Errorf("unexpected release tag %q (%s)", tagName, src.Name)
			if i < len(sources)-1 {
				continue
			}
			return res, lastErr
		}
		relURL := strings.TrimSpace(payload.HTMLURL)
		if relURL == "" {
			relURL = strings.TrimSpace(payload.ReleaseURL)
		}

		now := time.Now().UTC()
		res.LatestVersion = NormalizeVersion(tagName)
		res.ReleaseURL = relURL
		res.Source = src.Name
		res.CheckedAt = now
		res.UpdateAvailable = CompareSemver(res.CurrentVersion, res.LatestVersion) < 0

		if cachePath != "" {
			_ = os.MkdirAll(filepath.Dir(cachePath), 0o755)
			cc := cachedCheck{LatestVersion: res.LatestVersion, ReleaseURL: res.ReleaseURL, Source: res.Source, CheckedAt: now}
			if raw, err := json.MarshalIndent(cc, "", "  "); err == nil {
				tmp := cachePath + ".tmp"
				if os.WriteFile(tmp, raw, 0o644) == nil {
					_ = os.Rename(tmp, cachePath)
				}
			}
		}
		return res, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("updater: all release sources failed")
	}
	return res, lastErr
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
	sums, _, err := fetchChecksumsWithSource(ctx, tag, opts)
	return sums, err
}

func fetchChecksumsWithSource(ctx context.Context, tag string, opts Options) (map[string]string, string, error) {
	if !IsSafeReleaseTag(tag) {
		return nil, "", fmt.Errorf("invalid release tag %q", tag)
	}
	keys, verifySig, keyErr := resolveReleaseSigningKeys(opts)
	if keyErr != nil {
		return nil, "", keyErr
	}
	sources := resolveReleaseSources(opts, false)
	if len(sources) == 0 {
		return nil, "", fmt.Errorf("updater: no release download sources configured")
	}

	var lastErr error
	for i, src := range sources {
		if ctx.Err() != nil {
			lastErr = ctx.Err()
			break
		}
		base := src.DownloadBaseURL
		client := opts.HTTPClient
		ownedClient := false
		if client == nil {
			client = defaultHTTPClient(30*time.Second, base)
			ownedClient = true
		}
		closeOwned := func() {
			if ownedClient {
				client.CloseIdleConnections()
			}
		}
		u := fmt.Sprintf("%s/%s/SHA256SUMS.txt", base, tag)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			closeOwned()
			lastErr = fastfetch.RedactURLError(err)
			continue
		}
		req.Header.Set("User-Agent", "openface-updater/"+NormalizeVersion(opts.CurrentVersion))
		resp, err := client.Do(req)
		if err != nil {
			closeOwned()
			lastErr = fmt.Errorf("fetch SHA256SUMS.txt (%s): %w", src.Name, fastfetch.RedactURLError(err))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			closeOwned()
			lastErr = fmt.Errorf("fetch SHA256SUMS.txt HTTP %d (%s)", resp.StatusCode, src.Name)
			if isRetryableReleaseStatus(resp.StatusCode) || (resp.StatusCode == http.StatusNotFound && i < len(sources)-1) {
				continue
			}
			return nil, "", lastErr
		}
		sumsBytes, rerr := io.ReadAll(io.LimitReader(resp.Body, maxSumsBytes+1))
		_ = resp.Body.Close()
		if rerr != nil {
			closeOwned()
			lastErr = fmt.Errorf("read SHA256SUMS.txt (%s): %w", src.Name, rerr)
			continue
		}
		if len(sumsBytes) > maxSumsBytes {
			closeOwned()
			return nil, "", fmt.Errorf("SHA256SUMS.txt exceeds maximum safety limit (%d bytes)", maxSumsBytes)
		}

		if verifySig {
			sigURL := fmt.Sprintf("%s/%s/SHA256SUMS.txt.sig", base, tag)
			sigReq, err := http.NewRequestWithContext(ctx, http.MethodGet, sigURL, nil)
			if err != nil {
				closeOwned()
				return nil, "", fastfetch.RedactURLError(err)
			}
			sigReq.Header.Set("User-Agent", "openface-updater/"+NormalizeVersion(opts.CurrentVersion))
			sigResp, err := client.Do(sigReq)
			if err != nil {
				closeOwned()
				lastErr = fmt.Errorf("fetch SHA256SUMS.txt.sig (%s): %w", src.Name, fastfetch.RedactURLError(err))
				continue
			}
			if sigResp.StatusCode != http.StatusOK {
				_, _ = io.Copy(io.Discard, io.LimitReader(sigResp.Body, 4096))
				_ = sigResp.Body.Close()
				closeOwned()
				sigErr := fmt.Errorf("fetch SHA256SUMS.txt.sig HTTP %d (signed checksums required)", sigResp.StatusCode)
				if isRetryableReleaseStatus(sigResp.StatusCode) {
					lastErr = sigErr
					continue
				}
				// Missing signature (e.g. 404) alongside a 200 SHA256SUMS.txt MUST fail closed.
				return nil, "", sigErr
			}
			sigBytes, serr := io.ReadAll(io.LimitReader(sigResp.Body, maxSigBytes+1))
			_ = sigResp.Body.Close()
			if serr != nil {
				closeOwned()
				lastErr = fmt.Errorf("read SHA256SUMS.txt.sig (%s): %w", src.Name, serr)
				continue
			}
			if len(sigBytes) > maxSigBytes {
				closeOwned()
				return nil, "", fmt.Errorf("SHA256SUMS.txt.sig exceeds maximum safety limit (%d bytes)", maxSigBytes)
			}
			// Fail closed immediately on invalid/tampered Ed25519 signature from ANY forge/mirror!
			if err := VerifyChecksumsSignature(tag, sumsBytes, string(sigBytes), keys); err != nil {
				closeOwned()
				return nil, "", err
			}
		}
		closeOwned()

		sums := ParseSHA256Sums(bytes.NewReader(sumsBytes))
		if len(sums) == 0 {
			return nil, "", fmt.Errorf("empty SHA256SUMS.txt for %s", tag)
		}
		return sums, src.Name, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("updater: all release sources failed fetching SHA256SUMS.txt for %s", tag)
	}
	return nil, "", lastErr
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

	sources := resolveReleaseSources(opts, false)
	if len(sources) == 0 {
		return "", fmt.Errorf("updater: no release download sources configured")
	}

	dir := filepath.Dir(destPath)
	var (
		out       *os.File
		tmpPath   string
		outClosed bool
		lastErr   error
	)
	defer func() {
		if out != nil && !outClosed {
			_ = out.Close()
		}
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()
	resetTempFile := func() error {
		if out == nil {
			return nil
		}
		if err := out.Truncate(0); err != nil {
			return err
		}
		if _, err := out.Seek(0, io.SeekStart); err != nil {
			return err
		}
		return nil
	}

	for i, src := range sources {
		if ctx.Err() != nil {
			lastErr = ctx.Err()
			break
		}
		base := src.DownloadBaseURL
		client := opts.HTTPClient
		ownedClient := false
		if client == nil {
			client = defaultHTTPClient(5*time.Minute, base)
			ownedClient = true
		}
		closeOwned := func() {
			if ownedClient {
				client.CloseIdleConnections()
			}
		}
		u := fmt.Sprintf("%s/%s/%s", base, tag, asset)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			closeOwned()
			lastErr = fastfetch.RedactURLError(err)
			continue
		}
		req.Header.Set("User-Agent", "openface-updater/"+NormalizeVersion(opts.CurrentVersion))
		r, err := client.Do(req)
		if err != nil {
			closeOwned()
			lastErr = fmt.Errorf("download %s (%s): %w", asset, src.Name, fastfetch.RedactURLError(err))
			continue
		}
		if r.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4096))
			_ = r.Body.Close()
			closeOwned()
			lastErr = fmt.Errorf("download %s HTTP %d (%s)", asset, r.StatusCode, src.Name)
			if isRetryableReleaseStatus(r.StatusCode) || (r.StatusCode == http.StatusNotFound && i < len(sources)-1) {
				continue
			}
			return "", lastErr
		}

		if out == nil {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				_ = r.Body.Close()
				closeOwned()
				return "", err
			}
			// Create an unpredictable 0o600 temp file (O_EXCL) so an unverified binary is never executable
			// and predictable-name symlink attacks in shared directories are prevented.
			f, err := os.CreateTemp(dir, ".openface-update-*.tmp")
			if err != nil {
				_ = r.Body.Close()
				closeOwned()
				return "", err
			}
			out = f
			tmpPath = f.Name()
		} else if err := resetTempFile(); err != nil {
			_ = r.Body.Close()
			closeOwned()
			return "", err
		}

		h := sha256.New()
		written, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(r.Body, maxBinaryBytes+1))
		_ = r.Body.Close()
		closeOwned()

		if copyErr != nil {
			lastErr = fmt.Errorf("download %s (%s): %w", asset, src.Name, fastfetch.RedactURLError(copyErr))
			if rerr := resetTempFile(); rerr != nil {
				return "", rerr
			}
			if ctx.Err() != nil {
				break
			}
			continue
		}
		if written == 0 {
			lastErr = fmt.Errorf("downloaded empty binary for %s (%s)", asset, src.Name)
			if rerr := resetTempFile(); rerr != nil {
				return "", rerr
			}
			continue
		}
		if written > maxBinaryBytes {
			lastErr = fmt.Errorf("downloaded binary for %s exceeds maximum safety limit (%d bytes)", asset, maxBinaryBytes)
			if rerr := resetTempFile(); rerr != nil {
				return "", rerr
			}
			continue
		}
		gotSHA := hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(gotSHA, wantSHA) {
			lastErr = fmt.Errorf("SHA-256 mismatch for %s (got=%s want=%s)", asset, gotSHA, wantSHA)
			if rerr := resetTempFile(); rerr != nil {
				return "", rerr
			}
			continue
		}

		syncErr := out.Sync()
		closeErr := out.Close()
		outClosed = true
		if syncErr != nil {
			return "", syncErr
		}
		if closeErr != nil {
			return "", closeErr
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

	if lastErr == nil {
		lastErr = fmt.Errorf("updater: all release sources failed downloading %s", asset)
	}
	return "", lastErr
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

// SelfUpdate checks for the latest (or opts.TargetVersion) OpenFace release across
// configured/default forges and mirrors, enforces tag-bound Ed25519 SHA256SUMS.txt.sig
// verification, downloads and SHA-256-verifies binName, and atomically replaces destPath.
func SelfUpdate(ctx context.Context, binName, destPath string, opts Options) (CheckResult, string, error) {
	if err := CheckDirWritable(filepath.Dir(destPath)); err != nil {
		return CheckResult{CurrentVersion: NormalizeVersion(opts.CurrentVersion)}, "", err
	}

	var (
		res CheckResult
		tag string
		err error
	)
	if tv := strings.TrimSpace(opts.TargetVersion); tv != "" {
		tag = tv
		if !strings.HasPrefix(tag, "v") && !strings.HasPrefix(tag, "V") {
			tag = "v" + tag
		}
		if !IsSafeReleaseTag(tag) {
			return CheckResult{CurrentVersion: NormalizeVersion(opts.CurrentVersion)}, "", fmt.Errorf("invalid release tag %q", tv)
		}
		res = CheckResult{
			CurrentVersion:  NormalizeVersion(opts.CurrentVersion),
			LatestVersion:   NormalizeVersion(tag),
			UpdateAvailable: CompareSemver(opts.CurrentVersion, tag) < 0,
			CheckedAt:       time.Now().UTC(),
		}
	} else {
		res, err = CheckLatest(ctx, opts)
		if err != nil {
			return res, "", err
		}
		if !res.UpdateAvailable && !opts.ForceCheck {
			return res, "", nil
		}
		tag = "v" + res.LatestVersion
		if strings.TrimSpace(opts.PreferredSource) == "" && strings.TrimSpace(res.Source) != "" {
			opts.PreferredSource = res.Source
		}
	}

	sums, checksumSource, err := fetchChecksumsWithSource(ctx, tag, opts)
	if err != nil {
		return res, "", err
	}
	if strings.TrimSpace(checksumSource) != "" {
		opts.PreferredSource = checksumSource
	}
	sha, err := InstallVerifiedBinary(ctx, tag, binName, destPath, sums, opts)
	if err != nil {
		return res, "", err
	}
	return res, sha, nil
}

// NotifyIfOutdated checks the 24h release cache (refreshing quickly with a 2s timeout)
// and prints a single concise upgrade hint to w when a newer release exists.
func NotifyIfOutdated(currentVersion, cacheDir string, w io.Writer) {
	if Disabled() || w == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client := defaultHTTPClient(2*time.Second, DefaultLatestAPIURL)
	defer client.CloseIdleConnections()
	res, err := CheckLatest(ctx, Options{
		CurrentVersion: currentVersion,
		CacheDir:       cacheDir,
		HTTPClient:     client,
	})
	if err != nil || !res.UpdateAvailable {
		return
	}
	fmt.Fprintf(w, "[openface] update available: v%s -> v%s (run `openface update` to upgrade; disable with OPENFACE_NO_UPDATE_CHECK=1)\n",
		res.CurrentVersion, res.LatestVersion)
}
