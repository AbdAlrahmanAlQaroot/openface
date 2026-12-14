// Package fastfetch implements a high-throughput, parallel multi-range HTTP/WebSeed
// downloader with automatic multi-mirror failover, bounded RAM, and mandatory SHA-256 verification.
// Think of it as OpenFace's built-in hf_transfer equivalent that works across any BEP-19 WebSeed.
package fastfetch

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	sha256simd "github.com/minio/sha256-simd"
)

const (
	DefaultConcurrency    = 16
	DefaultChunkSize      = 8 * 1024 * 1024 // 8 MiB per parallel HTTP range request
	DefaultRangeThreshold = 8 * 1024 * 1024 // Files < 8 MiB use single-stream GET
	DefaultMaxRetries     = 4
	maxSaneFileBytes      = int64(10) << 40 // 10 TiB hard safety bound
)

// ProgressUpdate reports real-time download speed and completion metrics.
type ProgressUpdate struct {
	BytesDone   int64
	TotalBytes  int64
	BytesPerSec float64
}

// Options configures a parallel multi-range verified download.
type Options struct {
	URLs            []string // Ordered or redundant WebSeed URLs (HF, Cloudflare R2, university mirrors)
	DestPath        string
	ExpectedSHA256  string // Optional hex SHA-256; if set, mismatches fail and delete the temp file
	ExpectedSize    int64  // Optional expected byte length; bounds single-stream and range downloads
	HasExpectedSize bool   // When true, enforces ExpectedSize even for genuine 0-byte manifest files
	Concurrency     int    // Default 16
	ChunkSize      int64  // Default 8 MiB
	RangeThreshold int64  // Default 8 MiB
	MaxRetries     int    // Default 4 per chunk
	AuthToken      string // Optional Bearer token (e.g. HF_TOKEN)
	HTTPClient     *http.Client
	OnProgress     func(ProgressUpdate)
}

// Result reports final verified download metrics.
type Result struct {
	DestPath       string
	BytesWritten   int64
	SHA256Hex      string
	Duration       time.Duration
	BytesPerSec    float64
	ParallelChunks int
	MirrorUsed     string
}

type probeInfo struct {
	url              string
	resolvedURL      string
	contentLength    int64
	hasContentLength bool
	acceptRanges     bool
	latency          time.Duration
}

// probeRank orders mirror probes so mirrors supporting parallel byte-range downloads with a valid
// positive Content-Length always outrank range-only mirrors omitting Content-Length (which would
// otherwise disable parallel range downloads if they answered HEAD faster).
func probeRank(p *probeInfo) int {
	if p == nil {
		return -1
	}
	if p.acceptRanges && p.hasContentLength && p.contentLength > 0 {
		return 2
	}
	if p.acceptRanges {
		return 1
	}
	return 0
}

type mirrorTarget struct {
	origURL string

	mu          sync.RWMutex
	resolvedURL string
	resolvedGen uint64
}

func (m *mirrorTarget) current() (targetURL string, gen uint64, usingCached bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.resolvedURL != "" && m.resolvedURL != m.origURL {
		return m.resolvedURL, m.resolvedGen, true
	}
	return m.origURL, m.resolvedGen, false
}

func (m *mirrorTarget) invalidate(gen uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.resolvedGen == gen {
		m.resolvedURL = ""
		m.resolvedGen++
	}
}

func (m *mirrorTarget) updateResolved(finalURL *url.URL) {
	resolved := safeResolvedRedirectURL(m.origURL, finalURL)
	if resolved == "" || resolved == m.origURL {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.resolvedURL != resolved {
		m.resolvedURL = resolved
		m.resolvedGen++
	}
}

func safeResolvedRedirectURL(origURL string, finalURL *url.URL) string {
	if finalURL == nil || finalURL.Host == "" {
		return ""
	}
	scheme := strings.ToLower(finalURL.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	if orig, err := url.Parse(origURL); err == nil && strings.EqualFold(orig.Scheme, "https") && scheme != "https" {
		return ""
	}
	resolved := strings.TrimSpace(finalURL.String())
	if resolved == "" || resolved == origURL {
		return ""
	}
	return resolved
}

// IsBlockedIP reports whether ip falls into a non-public, reserved, tunneling, or metadata IP
// range that must be refused for outbound fetches and SSRF validation.
// IPv4-mapped IPv6 addresses (::ffff:a.b.c.d) are normalized via ip.To4() before evaluation.
// Cloud metadata, link-local, unspecified/this-network (0.0.0.0/8), multicast, reserved/broadcast,
// NAT64 (64:ff9b::/96, 64:ff9b:1::/48), 6to4 (2002::/16), Teredo (2001::/32), RFC 2765 IPv4-translated
// (::ffff:0:0:0/96), and discard-only (100::/64) ranges are ALWAYS blocked even when allowExplicitLocal
// is true; RFC 1918 private, loopback, CGNAT, ULA, and IETF/TEST-NET/benchmarking/documentation ranges
// are blocked whenever allowExplicitLocal is false.
func IsBlockedIP(ip net.IP, allowExplicitLocal bool) bool {
	if ip == nil {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		// Always blocked IPv4 ranges (even when allowExplicitLocal is true):
		// - 0.0.0.0/8 (RFC 1122 "this network", e.g. 0.0.0.0, 0.1.2.3)
		// - 169.254.0.0/16 (RFC 3927 link-local / cloud IMDS metadata)
		// - 100.100.100.200/32 (Alibaba Cloud metadata endpoint)
		// - 224.0.0.0/4 (multicast) and 240.0.0.0/4 (reserved / broadcast incl. 255.255.255.255)
		if ip4[0] == 0 ||
			(ip4[0] == 169 && ip4[1] == 254) ||
			(ip4[0] == 100 && ip4[1] == 100 && ip4[2] == 100 && ip4[3] == 200) ||
			ip4[0] >= 224 {
			return true
		}
		if allowExplicitLocal {
			return false
		}
		// Blocked IPv4 ranges when allowExplicitLocal is false:
		// - 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 (RFC 1918 private)
		// - 127.0.0.0/8 (loopback)
		// - 100.64.0.0/10 (RFC 6598 CGNAT)
		// - 192.0.0.0/24 (IETF protocol assignments)
		// - 192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24 (TEST-NET-1/2/3)
		// - 198.18.0.0/15 (RFC 2544 benchmarking)
		if ip4[0] == 10 ||
			(ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31) ||
			(ip4[0] == 192 && ip4[1] == 168) ||
			ip4[0] == 127 ||
			(ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127) ||
			(ip4[0] == 192 && ip4[1] == 0 && (ip4[2] == 0 || ip4[2] == 2)) ||
			(ip4[0] == 198 && ip4[1] == 51 && ip4[2] == 100) ||
			(ip4[0] == 203 && ip4[1] == 0 && ip4[2] == 113) ||
			(ip4[0] == 198 && (ip4[1] == 18 || ip4[1] == 19)) {
			return true
		}
		return false
	}

	ip16 := ip.To16()
	if ip16 == nil {
		return true
	}
	// Always blocked IPv6 ranges (even when allowExplicitLocal is true):
	// - ::/96 except ::1 (unspecified :: + deprecated IPv4-compatible ::a.b.c.d such as ::169.254.169.254)
	// - fe80::/10 (link-local)
	// - fec0::/10 (deprecated site-local)
	// - fd00:ec2::/32 (AWS EC2 IPv6 IMDS fd00:ec2::254)
	// - ff00::/8 (multicast)
	// - 64:ff9b::/96 (RFC 6052 NAT64 well-known prefix)
	// - 64:ff9b:1::/48 (RFC 8215 NAT64 local-use prefix)
	// - 2002::/16 (RFC 3056 6to4)
	// - 2001::/32 (RFC 4380 Teredo)
	// - ::ffff:0:0:0/96 (RFC 2765 IPv4-translated)
	// - 100::/64 (RFC 6666 discard-only)
	zeroPrefix96 := ip16[0] == 0 && ip16[1] == 0 && ip16[2] == 0 && ip16[3] == 0 &&
		ip16[4] == 0 && ip16[5] == 0 && ip16[6] == 0 && ip16[7] == 0 &&
		ip16[8] == 0 && ip16[9] == 0 && ip16[10] == 0 && ip16[11] == 0
	if (zeroPrefix96 && !ip16.IsLoopback()) ||
		(ip16[0] == 0xfe && (ip16[1]&0xc0) == 0x80) ||
		(ip16[0] == 0xfe && (ip16[1]&0xc0) == 0xc0) ||
		(ip16[0] == 0xfd && ip16[1] == 0x00 && ip16[2] == 0x0e && ip16[3] == 0xc2) ||
		ip16[0] == 0xff ||
		(ip16[0] == 0x00 && ip16[1] == 0x64 && ip16[2] == 0xff && ip16[3] == 0x9b &&
			ip16[4] == 0 && ip16[5] == 0 && ip16[6] == 0 && ip16[7] == 0 &&
			ip16[8] == 0 && ip16[9] == 0 && ip16[10] == 0 && ip16[11] == 0) ||
		(ip16[0] == 0x00 && ip16[1] == 0x64 && ip16[2] == 0xff && ip16[3] == 0x9b &&
			ip16[4] == 0x00 && ip16[5] == 0x01) ||
		(ip16[0] == 0x20 && ip16[1] == 0x02) ||
		(ip16[0] == 0x20 && ip16[1] == 0x01 && ip16[2] == 0x00 && ip16[3] == 0x00) ||
		(ip16[0] == 0 && ip16[1] == 0 && ip16[2] == 0 && ip16[3] == 0 &&
			ip16[4] == 0 && ip16[5] == 0 && ip16[6] == 0 && ip16[7] == 0 &&
			ip16[8] == 0xff && ip16[9] == 0xff && ip16[10] == 0 && ip16[11] == 0) ||
		(ip16[0] == 0x01 && ip16[1] == 0 && ip16[2] == 0 && ip16[3] == 0 &&
			ip16[4] == 0 && ip16[5] == 0 && ip16[6] == 0 && ip16[7] == 0) {
		return true
	}
	if allowExplicitLocal {
		return false
	}
	// Fail-closed IPv6 global-unicast enforcement when allowExplicitLocal is false:
	// - Anything outside 2000::/3 (covers ::1, fc00::/7 ULA, and all unassigned/reserved prefixes)
	// - Special non-global ranges inside 2000::/3:
	//   - 2001:2::/48 (RFC 5180 benchmarking)
	//   - 2001:10::/28 & 2001:20::/28 (ORCHID / ORCHIDv2)
	//   - 2001:db8::/32 & 3fff::/20 (RFC 3849 / RFC 9637 documentation)
	if (ip16[0]&0xe0) != 0x20 ||
		(ip16[0] == 0x20 && ip16[1] == 0x01 && ip16[2] == 0x00 && ip16[3] == 0x02 && ip16[4] == 0 && ip16[5] == 0) ||
		(ip16[0] == 0x20 && ip16[1] == 0x01 && ip16[2] == 0x00 && ((ip16[3]&0xf0) == 0x10 || (ip16[3]&0xf0) == 0x20)) ||
		(ip16[0] == 0x20 && ip16[1] == 0x01 && ip16[2] == 0x0d && ip16[3] == 0xb8) ||
		(ip16[0] == 0x3f && ip16[1] == 0xff && (ip16[2]&0xf0) == 0x00) {
		return true
	}
	return false
}

// isLocalOrPrivateHost reports whether host is localhost or any blocked non-public/reserved IP literal.
func isLocalOrPrivateHost(host string) bool {
	h := strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]"))), ".")
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return IsBlockedIP(ip, false)
	}
	return false
}

// isConfiguredEnvProxyHost reports whether host matches an operator-configured HTTP(S)/ALL proxy
// environment variable (e.g. Tor socks5h://127.0.0.1:9050 or corporate proxy) so socket-level
// SSRF filtering never blocks or bypasses intentional user proxy routing.
func isConfiguredEnvProxyHost(host string) bool {
	h := strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "" {
		return false
	}
	for _, envName := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(envName))
		if raw == "" {
			continue
		}
		if !strings.Contains(raw, "://") {
			raw = "http://" + raw
		}
		if u, err := url.Parse(raw); err == nil {
			ph := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
			if ph != "" && ph == h {
				return true
			}
		}
	}
	return false
}

// isBlockedResolvedIP reports whether a post-DNS resolved IP address must be refused by the socket guard.
func isBlockedResolvedIP(ip net.IP, allowExplicitLocal bool) bool {
	return IsBlockedIP(ip, allowExplicitLocal)
}

// SafeDialContext returns a net.Dialer DialContext enforcing post-DNS IP filtering via Control
// so public hostnames cannot DNS-rebind to loopback, private, or cloud metadata (169.254.169.254)
// addresses. Operator-configured env proxy hosts and any explicitly allowlisted local hosts
// (such as a Docker Compose CatalogAPI hostname) may resolve to private/loopback IPs while
// link-local/metadata/unspecified IPs remain unconditionally blocked.
func SafeDialContext(allowExplicitLocal bool, allowedLocalHosts ...string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	allowedSet := make(map[string]bool, len(allowedLocalHosts))
	for _, h := range allowedLocalHosts {
		if norm := strings.TrimRight(strings.ToLower(strings.TrimSpace(h)), "."); norm != "" {
			allowedSet[norm] = true
		}
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		reqHost := addr
		if h, _, err := net.SplitHostPort(addr); err == nil {
			reqHost = h
		}
		normHost := strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(reqHost, "[]"))), ".")
		hostPermitsLocal := (allowExplicitLocal && isLocalOrPrivateHost(normHost)) ||
			allowedSet[normHost] ||
			isConfiguredEnvProxyHost(normHost)
		dialer := &net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
			Control: func(netw, resolvedAddr string, _ syscall.RawConn) error {
				ipStr := resolvedAddr
				if h, _, err := net.SplitHostPort(resolvedAddr); err == nil {
					ipStr = h
				}
				ip := net.ParseIP(strings.Trim(ipStr, "[]"))
				if isBlockedResolvedIP(ip, hostPermitsLocal) {
					return fmt.Errorf("fastfetch: blocked connection to private/loopback/metadata IP %s (host %q)", ipStr, reqHost)
				}
				return nil
			},
		}
		return dialer.DialContext(ctx, network, addr)
	}
}

// NewSafeTransport constructs an *http.Transport tuned for high-throughput HTTP/1.1
// multi-socket parallelism (avoiding HTTP/2 single-connection head-of-line blocking),
// with HTTP_PROXY/HTTPS_PROXY support and post-DNS IP filtering via net.Dialer.Control.
func NewSafeTransport(allowExplicitLocal bool, concurrency int, allowedLocalHosts ...string) *http.Transport {
	if concurrency <= 0 {
		concurrency = DefaultConcurrency
	}
	maxConns := concurrency * 2
	if maxConns < 16 {
		maxConns = 16
	}
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           SafeDialContext(allowExplicitLocal, allowedLocalHosts...),
		ForceAttemptHTTP2:     false,
		TLSNextProto:          make(map[string]func(string, *tls.Conn) http.RoundTripper),
		MaxIdleConns:          maxConns,
		MaxIdleConnsPerHost:   maxConns,
		MaxConnsPerHost:       maxConns,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
}

// NewSafeClient constructs a reusable *http.Client backed by NewSafeTransport and
// SafeCheckRedirect so callers pulling multiple files can share one connection pool.
func NewSafeClient(allowExplicitLocal bool, concurrency int, allowedLocalHosts ...string) *http.Client {
	return &http.Client{
		Transport:     NewSafeTransport(allowExplicitLocal, concurrency, allowedLocalHosts...),
		Timeout:       0,
		CheckRedirect: SafeCheckRedirect,
	}
}

// SafeCheckRedirect enforces redirect bounds, blocks non-HTTP(S) schemes, HTTPS->HTTP downgrades,
// cloud metadata/link-local/private/loopback SSRF targets (when starting from a public origin),
// and strips Authorization headers whenever a redirect leaves HTTPS huggingface.co.
func SafeCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("fastfetch: stopped after 10 redirects")
	}
	scheme := strings.ToLower(req.URL.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("fastfetch: blocked redirect to unsupported scheme %q", req.URL.Scheme)
	}
	if len(via) > 0 && strings.EqualFold(via[0].URL.Scheme, "https") && scheme != "https" {
		return fmt.Errorf("fastfetch: blocked HTTPS-to-HTTP redirect downgrade to %s", req.URL.Host)
	}
	host := strings.ToLower(req.URL.Hostname())
	if ip := net.ParseIP(host); ip != nil && IsBlockedIP(ip, true) {
		return fmt.Errorf("fastfetch: blocked redirect to reserved/metadata IP %s", ip)
	}
	initialLocal := len(via) > 0 && isLocalOrPrivateHost(via[0].URL.Hostname())
	if !initialLocal && isLocalOrPrivateHost(host) {
		return fmt.Errorf("fastfetch: blocked redirect to local/private host %q", host)
	}
	// Never carry HF_TOKEN across redirects to non-HuggingFace hosts, cleartext HTTP,
	// or when the original request did not originate from HTTPS huggingface.co.
	origHF := len(via) > 0 && via[0] != nil && via[0].URL != nil && isHTTPSHuggingFaceURL(via[0].URL.String())
	if !origHF || scheme != "https" || (host != "huggingface.co" && !strings.HasSuffix(host, ".huggingface.co")) {
		req.Header.Del("Authorization")
	}
	return nil
}

// Download fetches a file from one or more WebSeed URLs using parallel byte-range requests
// when supported, verifies SHA-256 integrity, and atomically commits to DestPath.
func Download(ctx context.Context, opts Options) (*Result, error) {
	if len(opts.URLs) == 0 {
		return nil, errors.New("fastfetch: at least one URL is required")
	}
	enforceSize := opts.HasExpectedSize || opts.ExpectedSize > 0
	if enforceSize && opts.ExpectedSize < 0 {
		return nil, fmt.Errorf("fastfetch: invalid negative expected size %d", opts.ExpectedSize)
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = DefaultConcurrency
	}
	if opts.ChunkSize <= 0 {
		opts.ChunkSize = DefaultChunkSize
	}
	if opts.RangeThreshold <= 0 {
		opts.RangeThreshold = DefaultRangeThreshold
	}
	if opts.MaxRetries <= 0 {
		opts.MaxRetries = DefaultMaxRetries
	}
	client := opts.HTTPClient
	if client == nil {
		allowLocal := false
		for _, rawURL := range opts.URLs {
			if u, err := url.Parse(rawURL); err == nil && isLocalOrPrivateHost(u.Hostname()) {
				allowLocal = true
				break
			}
		}
		client = NewSafeClient(allowLocal, opts.Concurrency)
		if tr, ok := client.Transport.(*http.Transport); ok {
			defer tr.CloseIdleConnections()
		}
	} else if client.CheckRedirect == nil {
		cp := *client
		cp.CheckRedirect = SafeCheckRedirect
		client = &cp
	}

	if err := os.MkdirAll(filepath.Dir(opts.DestPath), 0o755); err != nil {
		return nil, err
	}

	start := time.Now()
	probes := probeMirrors(ctx, client, opts.URLs, opts.AuthToken)
	mirrors := make([]*mirrorTarget, 0, len(opts.URLs))
	rangeMirrors := make([]*mirrorTarget, 0, len(opts.URLs))
	var best *probeInfo
	for i := range probes {
		p := &probes[i]
		if enforceSize && p.hasContentLength && p.contentLength != opts.ExpectedSize {
			continue
		}
		mt := &mirrorTarget{
			origURL:     p.url,
			resolvedURL: p.resolvedURL,
		}
		mirrors = append(mirrors, mt)
		if p.acceptRanges {
			rangeMirrors = append(rangeMirrors, mt)
		}
		pRank := probeRank(p)
		if best == nil || pRank > probeRank(best) || (pRank == probeRank(best) && p.latency < best.latency) {
			best = p
		}
	}
	if len(mirrors) == 0 {
		// Probe failed (e.g. HEAD blocked); fall back to trying original URLs directly via GET.
		for _, u := range opts.URLs {
			mirrors = append(mirrors, &mirrorTarget{origURL: u})
		}
	}

	tmpFile, err := os.CreateTemp(filepath.Dir(opts.DestPath), "."+filepath.Base(opts.DestPath)+"-*.part")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Chmod(0o644)
	_ = tmpFile.Close()
	defer func() { _ = os.Remove(tmpPath) }()

	var bytesWritten int64
	var chunksCount int
	var shaHex string
	mirrorUsed := mirrors[0].origURL

	useParallel := best != nil && best.acceptRanges && best.hasContentLength && len(rangeMirrors) > 0 &&
		best.contentLength >= opts.RangeThreshold && opts.Concurrency > 1 &&
		!(enforceSize && opts.ExpectedSize == 0)
	if useParallel {
		mirrorUsed = best.url
		var err error
		chunksCount, shaHex, err = downloadParallelRanges(ctx, client, rangeMirrors, tmpPath, best.contentLength, opts)
		if err != nil {
			return nil, err
		}
		bytesWritten = best.contentLength
	} else {
		var err error
		bytesWritten, shaHex, mirrorUsed, err = downloadSingleStream(ctx, client, mirrors, tmpPath, opts)
		if err != nil {
			return nil, err
		}
		chunksCount = 1
	}

	if opts.ExpectedSHA256 != "" && !strings.EqualFold(shaHex, opts.ExpectedSHA256) {
		return nil, fmt.Errorf("fastfetch: SHA-256 mismatch for %s: got=%s want=%s", opts.DestPath, shaHex, opts.ExpectedSHA256)
	}

	if err := os.Rename(tmpPath, opts.DestPath); err != nil {
		return nil, err
	}

	elapsed := time.Since(start)
	bps := float64(bytesWritten)
	if elapsed.Seconds() > 0 {
		bps = float64(bytesWritten) / elapsed.Seconds()
	}

	return &Result{
		DestPath:       opts.DestPath,
		BytesWritten:   bytesWritten,
		SHA256Hex:      shaHex,
		Duration:       elapsed,
		BytesPerSec:    bps,
		ParallelChunks: chunksCount,
		MirrorUsed:     mirrorUsed,
	}, nil
}

type byteRange struct {
	index int
	start int64
	end   int64 // inclusive
}

func downloadParallelRanges(ctx context.Context, client *http.Client, mirrors []*mirrorTarget, tmpPath string, totalSize int64, opts Options) (int, string, error) {
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, "", err
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()

	if err := f.Truncate(totalSize); err != nil {
		return 0, "", err
	}

	var ranges []byteRange
	for offset, idx := int64(0), 0; offset < totalSize; offset, idx = offset+opts.ChunkSize, idx+1 {
		end := offset + opts.ChunkSize - 1
		if end >= totalSize {
			end = totalSize - 1
		}
		ranges = append(ranges, byteRange{index: idx, start: offset, end: end})
	}

	workers := opts.Concurrency
	if workers > len(ranges) {
		workers = len(ranges)
	}

	workCh := make(chan byteRange, len(ranges))
	for _, r := range ranges {
		workCh <- r
	}
	close(workCh)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var doneBytes atomic.Int64
	start := time.Now()
	var wg sync.WaitGroup

	// Overlap contiguous in-order SHA-256 verification (1 MiB buffer + sha256-simd)
	// with network I/O while each chunk's written bytes are still hot in the OS page cache.
	// firstErr is strictly guarded by hashMu and only read after hashWg.Wait().
	completed := make([]bool, len(ranges))
	var hashMu sync.Mutex
	hashCond := sync.NewCond(&hashMu)
	hashAborted := false
	var firstErr error
	var shaHex string

	abortAll := func(err error) {
		if err == nil {
			return
		}
		hashMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		hashAborted = true
		hashCond.Broadcast()
		hashMu.Unlock()
		cancel()
	}

	var hashWg sync.WaitGroup
	hashWg.Add(1)
	go func() {
		defer hashWg.Done()
		h := sha256simd.New()
		hBuf := make([]byte, 1<<20) // 1 MiB sequential read buffer
		for idx := 0; idx < len(ranges); idx++ {
			hashMu.Lock()
			for !completed[idx] && !hashAborted {
				hashCond.Wait()
			}
			aborted := hashAborted
			hashMu.Unlock()
			if aborted {
				return
			}
			br := ranges[idx]
			rem := br.end - br.start + 1
			off := br.start
			for rem > 0 {
				toRead := int64(len(hBuf))
				if rem < toRead {
					toRead = rem
				}
				n, rerr := f.ReadAt(hBuf[:toRead], off)
				if n > 0 {
					_, _ = h.Write(hBuf[:n])
					off += int64(n)
					rem -= int64(n)
				}
				if rerr != nil && !(rerr == io.EOF && rem == 0) {
					abortAll(fmt.Errorf("fastfetch: verify chunk %d: %w", idx, rerr))
					return
				}
			}
		}
		shaHex = hex.EncodeToString(h.Sum(nil))
	}()

	for w := 0; w < workers; w++ {
		wg.Add(1)
		workerID := w
		go func() {
			defer wg.Done()
			buf := make([]byte, 128*1024)
			for br := range workCh {
				if err := ctx.Err(); err != nil {
					abortAll(err)
					return
				}
				if err := fetchChunkWithRetries(ctx, client, mirrors, workerID, f, br, buf, opts.AuthToken, opts.MaxRetries, &doneBytes, totalSize, start, opts.OnProgress); err != nil {
					abortAll(err)
					return
				}
				hashMu.Lock()
				completed[br.index] = true
				hashCond.Signal()
				hashMu.Unlock()
			}
		}()
	}

	wg.Wait()
	if cerr := ctx.Err(); cerr != nil {
		abortAll(cerr)
	}
	hashMu.Lock()
	if firstErr != nil {
		hashAborted = true
		hashCond.Broadcast()
	}
	hashMu.Unlock()
	hashWg.Wait()

	hashMu.Lock()
	errOut := firstErr
	hashMu.Unlock()
	if errOut != nil {
		return 0, "", errOut
	}
	closed = true
	if err := f.Close(); err != nil {
		return 0, "", fmt.Errorf("fastfetch: close temp file: %w", err)
	}
	return len(ranges), shaHex, nil
}

func fetchChunkWithRetries(
	ctx context.Context,
	client *http.Client,
	mirrors []*mirrorTarget,
	workerID int,
	f *os.File,
	br byteRange,
	buf []byte,
	authToken string,
	maxRetries int,
	doneBytes *atomic.Int64,
	totalSize int64,
	start time.Time,
	onProgress func(ProgressUpdate),
) error {
	expectedLen := br.end - br.start + 1
	var lastErr error

	for attempt := 0; attempt < maxRetries; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Rotate across mirrors per worker + retry attempt for automatic multi-mirror failover.
		mirror := mirrors[(workerID+attempt)%len(mirrors)]
		targetURL, resolvedGen, usingCached := mirror.current()

		var resp *http.Response
		var reqErr error
		for fallbackPass := 0; fallbackPass < 2; fallbackPass++ {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
			if err != nil {
				reqErr = err
				break
			}
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", br.start, br.end))
			req.Header.Set("User-Agent", "openface-fastfetch/1.0 (+https://openface.co)")
			attachAuthIfHFForOrigin(req, mirror.origURL, authToken)

			resp, reqErr = client.Do(req)
			if reqErr != nil {
				if usingCached && ctx.Err() == nil {
					mirror.invalidate(resolvedGen)
					targetURL = mirror.origURL
					usingCached = false
					reqErr = nil
					continue
				}
				break
			}
			// If a cached presigned CDN URL expires or errors (400/401/403/404/405/410/5xx),
			// invalidate it and immediately fall back to the original WebSeed URL to re-resolve.
			if usingCached && shouldInvalidateCachedRedirect(resp.StatusCode) {
				resp.Body.Close()
				resp = nil
				mirror.invalidate(resolvedGen)
				targetURL = mirror.origURL
				usingCached = false
				continue
			}
			break
		}
		if reqErr != nil {
			lastErr = reqErr
			backoffSleep(ctx, attempt)
			continue
		}
		if resp.StatusCode != http.StatusPartialContent && !(br.start == 0 && resp.StatusCode == http.StatusOK) {
			code := resp.StatusCode
			resp.Body.Close()
			if code == http.StatusUnauthorized || code == http.StatusForbidden {
				lastErr = fmt.Errorf("HTTP %d access denied for range %d-%d from %s (check HF_TOKEN or repository permissions)", code, br.start, br.end, mirror.origURL)
				if attempt+1 >= len(mirrors) {
					return lastErr
				}
				continue
			}
			lastErr = fmt.Errorf("HTTP %d for range %d-%d from %s", code, br.start, br.end, targetURL)
			backoffSleep(ctx, attempt)
			continue
		}
		if resp.StatusCode == http.StatusPartialContent {
			cr := resp.Header.Get("Content-Range")
			if !validateContentRange(cr, br.start, br.end, totalSize) {
				resp.Body.Close()
				lastErr = fmt.Errorf("invalid Content-Range %q for range %d-%d/%d from %s", cr, br.start, br.end, totalSize, targetURL)
				backoffSleep(ctx, attempt)
				continue
			}
		}
		if !usingCached && resp.Request != nil && resp.Request.URL != nil {
			mirror.updateResolved(resp.Request.URL)
		}

		var written int64
		var readErr error
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				if written+int64(n) > expectedLen {
					n = int(expectedLen - written)
				}
				if n > 0 {
					if _, werr := f.WriteAt(buf[:n], br.start+written); werr != nil {
						resp.Body.Close()
						return werr
					}
					written += int64(n)
					cur := doneBytes.Add(int64(n))
					if onProgress != nil {
						elapsed := time.Since(start).Seconds()
						bps := float64(cur)
						if elapsed > 0 {
							bps = float64(cur) / elapsed
						}
						onProgress(ProgressUpdate{BytesDone: cur, TotalBytes: totalSize, BytesPerSec: bps})
					}
				}
				// Stop immediately once this chunk's bytes are filled (prevents draining a full
				// multi-GB HTTP 200 body when a mirror ignores Range on Chunk 0).
				if written >= expectedLen {
					break
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				readErr = rerr
				break
			}
		}
		resp.Body.Close()

		if readErr == nil && written == expectedLen {
			return nil
		}
		// Roll back partial counter before retry.
		doneBytes.Add(-written)
		if readErr != nil {
			lastErr = readErr
		} else {
			lastErr = fmt.Errorf("short range read: got %d want %d", written, expectedLen)
		}
		backoffSleep(ctx, attempt)
	}
	return fmt.Errorf("chunk %d (%d-%d) failed after %d attempts: %w", br.index, br.start, br.end, maxRetries, lastErr)
}

func downloadSingleStream(ctx context.Context, client *http.Client, mirrors []*mirrorTarget, tmpPath string, opts Options) (int64, string, string, error) {
	var lastErr error
	copyBuf := make([]byte, 512*1024)
	for _, mirror := range mirrors {
		u := mirror.origURL
		targetURL, resolvedGen, usingCached := mirror.current()

		var resp *http.Response
		var reqErr error
		for fallbackPass := 0; fallbackPass < 2; fallbackPass++ {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
			if err != nil {
				reqErr = err
				break
			}
			req.Header.Set("User-Agent", "openface-fastfetch/1.0 (+https://openface.co)")
			attachAuthIfHFForOrigin(req, mirror.origURL, opts.AuthToken)
			resp, reqErr = client.Do(req)
			if reqErr != nil {
				if usingCached && ctx.Err() == nil {
					mirror.invalidate(resolvedGen)
					targetURL = mirror.origURL
					usingCached = false
					reqErr = nil
					continue
				}
				break
			}
			if usingCached && shouldInvalidateCachedRedirect(resp.StatusCode) {
				resp.Body.Close()
				resp = nil
				mirror.invalidate(resolvedGen)
				targetURL = mirror.origURL
				usingCached = false
				continue
			}
			break
		}
		if reqErr != nil {
			lastErr = reqErr
			continue
		}
		if resp.StatusCode != http.StatusOK {
			code := resp.StatusCode
			resp.Body.Close()
			if code == http.StatusUnauthorized || code == http.StatusForbidden {
				lastErr = fmt.Errorf("HTTP %d access denied from %s (check HF_TOKEN or repository permissions)", code, u)
			} else {
				lastErr = fmt.Errorf("HTTP %d from %s", code, u)
			}
			continue
		}
		enforceSize := opts.HasExpectedSize || opts.ExpectedSize > 0
		maxBytes := maxSaneFileBytes
		if enforceSize {
			if opts.ExpectedSize < 0 {
				resp.Body.Close()
				return 0, "", "", fmt.Errorf("fastfetch: invalid negative expected size %d", opts.ExpectedSize)
			}
			maxBytes = opts.ExpectedSize
			if resp.ContentLength > opts.ExpectedSize {
				resp.Body.Close()
				lastErr = fmt.Errorf("content-length %d exceeds expected size %d from %s", resp.ContentLength, opts.ExpectedSize, u)
				continue
			}
		} else if resp.ContentLength > maxBytes {
			resp.Body.Close()
			lastErr = fmt.Errorf("content-length %d exceeds safety bound from %s", resp.ContentLength, u)
			continue
		}

		f, err := os.Create(tmpPath)
		if err != nil {
			resp.Body.Close()
			return 0, "", "", err
		}
		h := sha256simd.New()
		dst := io.MultiWriter(f, h)
		if opts.OnProgress != nil {
			totalHint := opts.ExpectedSize
			if totalHint <= 0 && resp.ContentLength > 0 {
				totalHint = resp.ContentLength
			}
			streamStart := time.Now()
			var done int64
			dst = io.MultiWriter(f, h, progressWriterFunc(func(n int) {
				done += int64(n)
				if done > maxBytes {
					return
				}
				elapsed := time.Since(streamStart).Seconds()
				bps := float64(done)
				if elapsed > 0 {
					bps = float64(done) / elapsed
				}
				tot := totalHint
				if tot < done {
					tot = done
				}
				opts.OnProgress(ProgressUpdate{
					BytesDone:   done,
					TotalBytes:  tot,
					BytesPerSec: bps,
				})
			}))
		}
		n, copyErr := io.CopyBuffer(dst, io.LimitReader(resp.Body, maxBytes+1), copyBuf)
		closeErr := f.Close()
		resp.Body.Close()
		if copyErr != nil || closeErr != nil {
			_ = os.Remove(tmpPath)
			lastErr = fmt.Errorf("stream error: %v %v", copyErr, closeErr)
			continue
		}
		if n > maxBytes {
			_ = os.Remove(tmpPath)
			lastErr = fmt.Errorf("stream exceeded max allowed size (%d bytes) from %s", maxBytes, u)
			continue
		}
		if enforceSize && n != opts.ExpectedSize {
			_ = os.Remove(tmpPath)
			lastErr = fmt.Errorf("size mismatch from %s: got %d want %d", u, n, opts.ExpectedSize)
			continue
		}
		return n, hex.EncodeToString(h.Sum(nil)), u, nil
	}
	return 0, "", "", fmt.Errorf("all mirrors failed: %w", lastErr)
}

func probeMirrors(ctx context.Context, client *http.Client, urls []string, authToken string) []probeInfo {
	var mu sync.Mutex
	var out []probeInfo
	var wg sync.WaitGroup

	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	for _, rawURL := range urls {
		parsed, err := url.Parse(rawURL)
		if err != nil || (!strings.EqualFold(parsed.Scheme, "https") && !strings.EqualFold(parsed.Scheme, "http")) {
			continue
		}
		u := rawURL
		wg.Add(1)
		go func() {
			defer wg.Done()
			t0 := time.Now()
			req, err := http.NewRequestWithContext(probeCtx, http.MethodHead, u, nil)
			if err != nil {
				return
			}
			req.Header.Set("User-Agent", "openface-fastfetch/1.0 (+https://openface.co)")
			attachAuthIfHFForOrigin(req, u, authToken)
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return
			}
			var cl int64
			hasCL := false
			if clStr := strings.TrimSpace(resp.Header.Get("Content-Length")); clStr != "" {
				parsedCL, perr := strconv.ParseInt(clStr, 10, 64)
				if perr != nil || parsedCL < 0 || parsedCL > maxSaneFileBytes {
					return
				}
				cl = parsedCL
				hasCL = true
			}
			ar := strings.EqualFold(resp.Header.Get("Accept-Ranges"), "bytes")
			var resolvedURL string
			if resp.Request != nil && resp.Request.URL != nil {
				resolvedURL = safeResolvedRedirectURL(u, resp.Request.URL)
			}
			mu.Lock()
			out = append(out, probeInfo{
				url:              u,
				resolvedURL:      resolvedURL,
				contentLength:    cl,
				hasContentLength: hasCL,
				acceptRanges:     ar,
				latency:          time.Since(t0),
			})
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

func hashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256simd.New()
	buf := make([]byte, 1<<20) // 1 MiB sequential read buffer
	if _, err := io.CopyBuffer(h, f, buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func backoffSleep(ctx context.Context, attempt int) {
	if attempt < 0 {
		attempt = 0
	}
	if attempt > 6 {
		attempt = 6
	}
	d := time.Duration(100*(1<<uint(attempt))) * time.Millisecond
	if d > 2*time.Second {
		d = 2 * time.Second
	}
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func shouldInvalidateCachedRedirect(statusCode int) bool {
	return statusCode == http.StatusBadRequest ||
		statusCode == http.StatusUnauthorized ||
		statusCode == http.StatusForbidden ||
		statusCode == http.StatusNotFound ||
		statusCode == http.StatusMethodNotAllowed ||
		statusCode == http.StatusGone ||
		(statusCode >= 500 && statusCode <= 599)
}

func validateContentRange(hdr string, wantStart, wantEnd, totalSize int64) bool {
	s := strings.TrimSpace(hdr)
	if len(s) < 6 || !strings.EqualFold(s[:6], "bytes ") {
		return false
	}
	rest := strings.TrimSpace(s[6:])
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 || slash >= len(rest)-1 {
		return false
	}
	rangePart := strings.TrimSpace(rest[:slash])
	totalPart := strings.TrimSpace(rest[slash+1:])
	dash := strings.IndexByte(rangePart, '-')
	if dash <= 0 || dash >= len(rangePart)-1 {
		return false
	}
	gotStart, err1 := strconv.ParseInt(rangePart[:dash], 10, 64)
	gotEnd, err2 := strconv.ParseInt(rangePart[dash+1:], 10, 64)
	if err1 != nil || err2 != nil || gotStart != wantStart || gotEnd != wantEnd {
		return false
	}
	if totalPart != "*" {
		gotTotal, err3 := strconv.ParseInt(totalPart, 10, 64)
		if err3 != nil || (totalSize > 0 && gotTotal != totalSize) {
			return false
		}
	}
	return true
}

func isHTTPSHuggingFaceURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return false
	}
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	return host == "huggingface.co" || strings.HasSuffix(host, ".huggingface.co")
}

type progressWriterFunc func(int)

func (fn progressWriterFunc) Write(p []byte) (int, error) {
	if len(p) > 0 {
		fn(len(p))
	}
	return len(p), nil
}

// attachAuthIfHF only attaches a Hugging Face Bearer token to HTTPS huggingface.co hosts so credentials
// are never leaked over cleartext HTTP or to third-party WebSeeds / presigned object-storage mirrors.
func attachAuthIfHF(req *http.Request, token string) {
	if req == nil || req.URL == nil {
		return
	}
	attachAuthIfHFForOrigin(req, req.URL.String(), token)
}

// attachAuthIfHFForOrigin only attaches HF_TOKEN when BOTH the original mirror URL and the
// target request URL are HTTPS huggingface.co / *.huggingface.co (preventing a third-party
// mirror from redirecting to huggingface.co and harvesting or abusing HF_TOKEN).
func attachAuthIfHFForOrigin(req *http.Request, origURL, token string) {
	if token == "" || req == nil || req.URL == nil {
		return
	}
	if !isHTTPSHuggingFaceURL(origURL) || !isHTTPSHuggingFaceURL(req.URL.String()) {
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)
}
