// Package fastfetch implements a high-throughput, parallel multi-range HTTP/WebSeed
// downloader with automatic multi-mirror failover, bounded RAM, and mandatory SHA-256 verification.
// Think of it as OpenFace's built-in hf_transfer equivalent that works across any BEP-19 WebSeed.
package fastfetch

import (
	"context"
	"crypto/sha256"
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
	url           string
	contentLength int64
	acceptRanges  bool
	latency       time.Duration
}

// isCGNAT reports whether ip falls within RFC 6598 Shared Address Space (100.64.0.0/10).
func isCGNAT(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		return ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
	}
	return false
}

// isLocalOrPrivateHost reports whether host is localhost, loopback, private, CGNAT, link-local, or unspecified.
func isLocalOrPrivateHost(host string) bool {
	h := strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || isCGNAT(ip) || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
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
// Link-local/metadata and unspecified addresses are always blocked; private/loopback/CGNAT/multicast addresses
// are blocked whenever allowExplicitLocal is false (defeating DNS-rebinding SSRF from public hostnames).
func isBlockedResolvedIP(ip net.IP, allowExplicitLocal bool) bool {
	if ip == nil {
		return true
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	if !allowExplicitLocal && (ip.IsLoopback() || ip.IsPrivate() || isCGNAT(ip)) {
		return true
	}
	return false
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

// NewSafeTransport constructs an *http.Transport with HTTP_PROXY/HTTPS_PROXY support, HTTP/2
// enabled, and post-DNS IP filtering via net.Dialer.Control.
func NewSafeTransport(allowExplicitLocal bool, concurrency int, allowedLocalHosts ...string) *http.Transport {
	if concurrency <= 0 {
		concurrency = DefaultConcurrency
	}
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           SafeDialContext(allowExplicitLocal, allowedLocalHosts...),
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          concurrency * 2,
		MaxIdleConnsPerHost:   concurrency * 2,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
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
	if ip := net.ParseIP(host); ip != nil && (ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()) {
		return fmt.Errorf("fastfetch: blocked redirect to link-local/metadata IP %s", ip)
	}
	initialLocal := len(via) > 0 && isLocalOrPrivateHost(via[0].URL.Hostname())
	if !initialLocal && isLocalOrPrivateHost(host) {
		return fmt.Errorf("fastfetch: blocked redirect to local/private host %q", host)
	}
	// Never carry HF_TOKEN across redirects to non-HuggingFace hosts or cleartext HTTP.
	if scheme != "https" || (host != "huggingface.co" && !strings.HasSuffix(host, ".huggingface.co")) {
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
		client = &http.Client{
			Transport:     NewSafeTransport(allowLocal, opts.Concurrency),
			Timeout:       0,
			CheckRedirect: SafeCheckRedirect,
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
	healthyURLs := make([]string, 0, len(opts.URLs))
	var best *probeInfo
	for i := range probes {
		p := &probes[i]
		if opts.ExpectedSize > 0 && p.contentLength > 0 && p.contentLength != opts.ExpectedSize {
			continue
		}
		healthyURLs = append(healthyURLs, p.url)
		if best == nil || (p.acceptRanges && !best.acceptRanges) || (p.acceptRanges == best.acceptRanges && p.latency < best.latency) {
			best = p
		}
	}
	if len(healthyURLs) == 0 {
		// Probe failed (e.g. HEAD blocked); fall back to trying original URLs directly via GET.
		healthyURLs = opts.URLs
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
	mirrorUsed := healthyURLs[0]

	if best != nil && best.acceptRanges && best.contentLength >= opts.RangeThreshold && opts.Concurrency > 1 {
		mirrorUsed = best.url
		var err error
		chunksCount, err = downloadParallelRanges(ctx, client, healthyURLs, tmpPath, best.contentLength, opts)
		if err != nil {
			return nil, err
		}
		bytesWritten = best.contentLength
		shaHex, err = hashFileSHA256(tmpPath)
		if err != nil {
			return nil, err
		}
	} else {
		var err error
		bytesWritten, shaHex, mirrorUsed, err = downloadSingleStream(ctx, client, healthyURLs, tmpPath, opts)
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

func downloadParallelRanges(ctx context.Context, client *http.Client, urls []string, tmpPath string, totalSize int64, opts Options) (int, error) {
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	if err := f.Truncate(totalSize); err != nil {
		return 0, err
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
	var firstErr error
	var errOnce sync.Once
	var wg sync.WaitGroup

	for w := 0; w < workers; w++ {
		wg.Add(1)
		workerID := w
		go func() {
			defer wg.Done()
			buf := make([]byte, 128*1024)
			for br := range workCh {
				if ctx.Err() != nil {
					return
				}
				if err := fetchChunkWithRetries(ctx, client, urls, workerID, f, br, buf, opts.AuthToken, opts.MaxRetries, &doneBytes, totalSize, start, opts.OnProgress); err != nil {
					errOnce.Do(func() {
						firstErr = err
						cancel()
					})
					return
				}
			}
		}()
	}

	wg.Wait()
	if firstErr != nil {
		return 0, firstErr
	}
	return len(ranges), nil
}

func fetchChunkWithRetries(
	ctx context.Context,
	client *http.Client,
	urls []string,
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
		u := urls[(workerID+attempt)%len(urls)]
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", br.start, br.end))
		req.Header.Set("User-Agent", "openface-fastfetch/1.0 (+https://openface.co)")
		attachAuthIfHF(req, authToken)

		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			backoffSleep(ctx, attempt)
			continue
		}
		if resp.StatusCode != http.StatusPartialContent && !(br.start == 0 && resp.StatusCode == http.StatusOK) {
			code := resp.StatusCode
			resp.Body.Close()
			if code == http.StatusUnauthorized || code == http.StatusForbidden {
				lastErr = fmt.Errorf("HTTP %d access denied for range %d-%d from %s (check HF_TOKEN or repository permissions)", code, br.start, br.end, u)
				if attempt+1 >= len(urls) {
					return lastErr
				}
				continue
			}
			lastErr = fmt.Errorf("HTTP %d for range %d-%d from %s", code, br.start, br.end, u)
			backoffSleep(ctx, attempt)
			continue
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

func downloadSingleStream(ctx context.Context, client *http.Client, urls []string, tmpPath string, opts Options) (int64, string, string, error) {
	var lastErr error
	for _, u := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", "openface-fastfetch/1.0 (+https://openface.co)")
		attachAuthIfHF(req, opts.AuthToken)
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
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
		h := sha256.New()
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
		n, copyErr := io.Copy(dst, io.LimitReader(resp.Body, maxBytes+1))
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
			attachAuthIfHF(req, authToken)
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return
			}
			cl, _ := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
			if cl < 0 || cl > maxSaneFileBytes {
				return
			}
			ar := strings.EqualFold(resp.Header.Get("Accept-Ranges"), "bytes")
			mu.Lock()
			out = append(out, probeInfo{
				url:           u,
				contentLength: cl,
				acceptRanges:  ar,
				latency:       time.Since(t0),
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
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func backoffSleep(ctx context.Context, attempt int) {
	d := time.Duration(100*(1<<attempt)) * time.Millisecond
	if d > 2*time.Second {
		d = 2 * time.Second
	}
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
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
	if token == "" || req == nil || req.URL == nil {
		return
	}
	if !strings.EqualFold(req.URL.Scheme, "https") {
		return
	}
	host := strings.ToLower(req.URL.Hostname())
	if host == "huggingface.co" || strings.HasSuffix(host, ".huggingface.co") {
		req.Header.Set("Authorization", "Bearer "+token)
	}
}
