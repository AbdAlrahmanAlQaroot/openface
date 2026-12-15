package main

import (
	"container/list"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

const (
	maxPreviewBytes             = 512 * 1024       // 512 KiB hard per-file cap
	previewCacheMaxBytes        = 64 * 1024 * 1024 // 64 MiB bounded in-memory LRU cap
	previewFetchTimeout         = 15 * time.Second
	previewCandidateMaxTimeout  = 7 * time.Second
	previewMaxConcurrentFetches = 24 // Global semaphore cap on concurrent upstream preview fetches
	previewOnionErrMsg          = "preview disabled on Tor onion mirror to prevent clearnet correlation"
)

var errPreviewUpstreamSaturated = errors.New("preview upstream concurrency limit reached")

// allowedPreviewExtensions strictly allowlists safe plain-text and code file extensions.
// Binary model weights, archives, and active browser documents (.html/.svg/.js) are rejected with 415.
var allowedPreviewExtensions = map[string]bool{
	".md":    true,
	".txt":   true,
	".json":  true,
	".py":    true,
	".yaml":  true,
	".yml":   true,
	".jinja": true,
	".cfg":   true,
	".toml":  true,
	".ini":   true,
	".sh":    true,
	".rst":   true,
	".csv":   true,
}

// allowedPreviewExactNames allowlists common extensionless text files when present in the manifest.
var allowedPreviewExactNames = map[string]bool{
	"README":         true,
	"LICENSE":        true,
	"NOTICE":         true,
	".gitattributes": true,
}

// tokenBucketLimiter is a per-IP token bucket rate limiter with bounded memory and
// deterministic oldest-bucket eviction (reusing the IPv6 /64 grouping of rateLimitKey).
type tokenBucketLimiter struct {
	mu             sync.Mutex
	ratePerSec     float64
	burst          float64
	idleTTL        time.Duration
	sweepThreshold int
	maxBuckets     int
	evictTarget    int
	buckets        map[string]*tokenBucket
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

func newTokenBucketLimiter(perMinute int, burst int) *tokenBucketLimiter {
	if perMinute <= 0 {
		perMinute = 60
	}
	if burst <= 0 {
		burst = 15
	}
	return &tokenBucketLimiter{
		ratePerSec:     float64(perMinute) / 60.0,
		burst:          float64(burst),
		idleTTL:        5 * time.Minute,
		sweepThreshold: 10000,
		maxBuckets:     20000,
		evictTarget:    15000,
		buckets:        make(map[string]*tokenBucket),
	}
}

func (l *tokenBucketLimiter) allow(ip string) bool {
	key := rateLimitKey(ip)
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	if len(l.buckets) > l.sweepThreshold {
		for k, b := range l.buckets {
			if now.Sub(b.last) > l.idleTTL {
				delete(l.buckets, k)
			}
		}
		if len(l.buckets) > l.maxBuckets {
			type bucketAge struct {
				key  string
				last time.Time
			}
			ages := make([]bucketAge, 0, len(l.buckets))
			for k, b := range l.buckets {
				if k == key {
					continue
				}
				ages = append(ages, bucketAge{key: k, last: b.last})
			}
			sort.Slice(ages, func(i, j int) bool {
				if !ages[i].last.Equal(ages[j].last) {
					return ages[i].last.Before(ages[j].last)
				}
				return ages[i].key < ages[j].key
			})
			evict := len(l.buckets) - l.evictTarget
			if evict > len(ages) {
				evict = len(ages)
			}
			for i := 0; i < evict; i++ {
				delete(l.buckets, ages[i].key)
			}
		}
	}

	b, ok := l.buckets[key]
	if !ok {
		l.buckets[key] = &tokenBucket{
			tokens: l.burst - 1.0,
			last:   now,
		}
		return true
	}
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * l.ratePerSec
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.last = now
	}
	if b.tokens < 1.0 {
		return false
	}
	b.tokens -= 1.0
	return true
}

// previewLRUCache stores verified immutable preview file bytes under a strict total byte cap.
type previewLRUCache struct {
	mu       sync.Mutex
	maxBytes int64
	curBytes int64
	ll       *list.List
	items    map[string]*list.Element
}

type previewCacheEntry struct {
	key  string
	data []byte
	cost int64
}

func newPreviewLRUCache(maxBytes int64) *previewLRUCache {
	if maxBytes <= 0 {
		maxBytes = previewCacheMaxBytes
	}
	return &previewLRUCache{
		maxBytes: maxBytes,
		ll:       list.New(),
		items:    make(map[string]*list.Element),
	}
}

func (c *previewLRUCache) get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		return el.Value.(*previewCacheEntry).data, true
	}
	return nil, false
}

func (c *previewLRUCache) put(key string, data []byte) {
	cost := int64(len(data)) + int64(len(key)) + 64
	if cost > c.maxBytes {
		return
	}
	copied := make([]byte, len(data))
	copy(copied, data)

	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		ent := el.Value.(*previewCacheEntry)
		c.curBytes -= ent.cost
		ent.data = copied
		ent.cost = cost
		c.curBytes += cost
		c.ll.MoveToFront(el)
	} else {
		ent := &previewCacheEntry{key: key, data: copied, cost: cost}
		el := c.ll.PushFront(ent)
		c.items[key] = el
		c.curBytes += cost
	}
	for c.curBytes > c.maxBytes && c.ll.Len() > 0 {
		back := c.ll.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*previewCacheEntry)
		c.ll.Remove(back)
		delete(c.items, ent.key)
		c.curBytes -= ent.cost
	}
}

type previewSFCall struct {
	done chan struct{}
	data []byte
	err  error
}

type previewSingleflight struct {
	mu    sync.Mutex
	calls map[string]*previewSFCall
}

func newPreviewSingleflight() *previewSingleflight {
	return &previewSingleflight{
		calls: make(map[string]*previewSFCall),
	}
}

// do deduplicates concurrent fetches for the same key while allowing individual callers to
// cancel their own wait via ctx without aborting the shared upstream fetch for other waiters.
func (sf *previewSingleflight) do(ctx context.Context, key string, fn func() ([]byte, error)) ([]byte, error) {
	sf.mu.Lock()
	if c, ok := sf.calls[key]; ok {
		sf.mu.Unlock()
		select {
		case <-c.done:
			return c.data, c.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c := &previewSFCall{done: make(chan struct{})}
	sf.calls[key] = c
	sf.mu.Unlock()

	go func() {
		defer func() {
			sf.mu.Lock()
			delete(sf.calls, key)
			sf.mu.Unlock()
			close(c.done)
		}()
		c.data, c.err = fn()
	}()

	select {
	case <-c.done:
		return c.data, c.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type previewService struct {
	store            *catalog.Store
	cfg              apiConfig
	limiter          *tokenBucketLimiter
	cache            *previewLRUCache
	sf               *previewSingleflight
	client           *http.Client
	fetchSem         chan struct{}
	fetchTimeout     time.Duration
	candidateTimeout time.Duration
}

func newPreviewService(store *catalog.Store, cfg apiConfig) *previewService {
	if cfg.onionMode || isOnionURLOrHost(cfg.publicURL) || isOnionURLOrHost(cfg.apDomain) {
		cfg.onionMode = true
		cfg.previewOfflineOnly = true
	}
	client := cfg.previewHTTPClient
	if client == nil {
		client = &http.Client{
			Transport:     fastfetch.NewSafeTransport(false, 4),
			Timeout:       previewFetchTimeout,
			CheckRedirect: fastfetch.SafeCheckRedirect,
		}
	}
	return &previewService{
		store:    store,
		cfg:      cfg,
		limiter:  newTokenBucketLimiter(60, 15),
		cache:    newPreviewLRUCache(previewCacheMaxBytes),
		sf:       newPreviewSingleflight(),
		client:   client,
		fetchSem: make(chan struct{}, previewMaxConcurrentFetches),
	}
}

func (p *previewService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !p.limiter.allow(clientIP(r, p.cfg)) {
		writeError(w, http.StatusTooManyRequests, "preview rate limit exceeded; retry shortly")
		return
	}

	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/preview/")
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 || parts[1] == "" {
		writeError(w, http.StatusBadRequest, "expected /api/v1/preview/{model|dataset}/{org}/{repo}?path=<relpath>")
		return
	}
	repoType := strings.ToLower(strings.TrimSpace(parts[0]))
	if repoType != "model" && repoType != "dataset" {
		writeError(w, http.StatusBadRequest, "repo type must be model or dataset")
		return
	}
	repoID, ok := validatePreviewRepoID(parts[1])
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid repository identifier")
		return
	}
	relPath := r.URL.Query().Get("path")
	if !isSafePreviewPath(relPath) {
		writeError(w, http.StatusBadRequest, "invalid preview file path")
		return
	}
	if !isAllowedPreviewFile(relPath) {
		writeError(w, http.StatusUnsupportedMediaType, "file type not allowed for text preview")
		return
	}
	subset := strings.TrimSpace(r.URL.Query().Get("subset"))

	entry, found := p.store.GetSubset(repoType, repoID, subset)
	if !found || !entry.HasTorrentBlob {
		writeError(w, http.StatusNotFound, "repository not found in OpenFace catalog")
		return
	}

	var matchedFile *manifest.FileEntry
	for i := range entry.Manifest.Files {
		if entry.Manifest.Files[i].Path == relPath {
			matchedFile = &entry.Manifest.Files[i]
			break
		}
	}
	if matchedFile == nil {
		writeError(w, http.StatusNotFound, "file not found in verified repository manifest")
		return
	}
	if matchedFile.SizeBytes < 0 || matchedFile.SizeBytes > maxPreviewBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "file exceeds 512 KiB preview size limit")
		return
	}
	expectedSHA := strings.ToLower(strings.TrimSpace(matchedFile.SHA256))
	if !isHex64(expectedSHA) {
		writeError(w, http.StatusUnprocessableEntity, "file lacks a verified SHA-256 digest in catalog manifest")
		return
	}

	// Tor .onion privacy guard & --preview-offline-only mode: checked BEFORE cache lookup
	// to prevent both outbound clearnet correlation AND dual-homed cache-existence oracles.
	// Also checks p.cfg.onionMode / configured .onion origins directly so a spoofed clearnet
	// Host header (e.g. Host: openface.co) can NEVER trigger outbound fetches on an onion node.
	if p.cfg.previewOfflineOnly || p.cfg.onionMode || isOnionURLOrHost(p.cfg.publicURL) || isOnionURLOrHost(p.cfg.apDomain) || isOnionRequest(r) {
		writeError(w, http.StatusServiceUnavailable, previewOnionErrMsg)
		return
	}

	infoHashV2 := strings.ToLower(strings.TrimSpace(entry.Manifest.InfoHashV2))
	cacheKey := infoHashV2 + "\x00" + relPath + "\x00" + expectedSHA

	if cached, hit := p.cache.get(cacheKey); hit {
		writePreviewResponse(w, r, cached, expectedSHA)
		return
	}

	candidates := p.buildCandidateURLs(entry, repoType, repoID, relPath, r.Host)
	if len(candidates) == 0 {
		writeError(w, http.StatusBadGateway, "no safe upstream URL available for preview")
		return
	}

	fileSize := matchedFile.SizeBytes
	data, err := p.sf.do(r.Context(), cacheKey, func() ([]byte, error) {
		if cached, hit := p.cache.get(cacheKey); hit {
			return cached, nil
		}
		if p.fetchSem != nil {
			select {
			case p.fetchSem <- struct{}{}:
				defer func() { <-p.fetchSem }()
			default:
				return nil, errPreviewUpstreamSaturated
			}
		}
		fetched, ferr := p.fetchAndVerify(candidates, expectedSHA, fileSize)
		if ferr != nil {
			return nil, ferr
		}
		p.cache.put(cacheKey, fetched)
		return fetched, nil
	})
	if err != nil {
		if errors.Is(err, errPreviewUpstreamSaturated) {
			writeError(w, http.StatusServiceUnavailable, "preview upstream concurrency limit reached; retry shortly")
			return
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			writeError(w, http.StatusGatewayTimeout, "upstream preview fetch timed out")
			return
		}
		log.Printf("[openface-preview] upstream fetch failed for %s/%s path=%q: %v", repoType, repoID, relPath, err)
		writeError(w, http.StatusBadGateway, "upstream file fetch or SHA-256 verification failed")
		return
	}
	writePreviewResponse(w, r, data, expectedSHA)
}

func writePreviewResponse(w http.ResponseWriter, r *http.Request, data []byte, expectedSHA string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("X-OpenFace-SHA256", expectedSHA)
	w.Header().Set("X-OpenFace-Verified", "true")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (p *previewService) buildCandidateURLs(entry *catalog.Entry, repoType, repoID, relPath, reqHost string) []string {
	escapedPath := escapePathSegments(relPath)
	rev := strings.TrimSpace(entry.Manifest.Revision)
	if rev == "" {
		rev = "main"
	}
	canonRoot := torrentpack.CanonicalSubsetName(entry.Manifest.RepoID, entry.Manifest.Subset, rev)

	seen := make(map[string]bool)
	var out []string
	addURL := func(raw string) {
		if raw == "" || seen[raw] {
			return
		}
		seen[raw] = true
		out = append(out, raw)
	}

	reqHostname := normalizeHostnameOnly(reqHost)
	for _, ws := range entry.Manifest.WebSeeds {
		u, err := url.Parse(strings.TrimSpace(ws))
		if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
			continue
		}
		wsHost := normalizeHostnameOnly(u.Host)
		if !isSafePublicHost(wsHost) {
			continue
		}
		// Skip self-referential /ws/ WebSeeds pointing back to our own gateway host to avoid loops.
		if strings.Contains(u.Path, "/ws/") && reqHostname != "" && wsHost == reqHostname {
			continue
		}
		base := strings.TrimRight(u.String(), "/")
		if strings.Contains(u.Path, "/ws/") {
			addURL(base + "/" + url.PathEscape(canonRoot) + "/" + escapedPath)
		} else {
			addURL(base + "/" + escapedPath)
		}
	}

	// Canonical Hugging Face resolve fallback.
	hfBase := strings.TrimRight(strings.TrimSpace(p.cfg.upstreamHF), "/")
	if hfBase == "" {
		hfBase = "https://huggingface.co"
	}
	escapedRepo := escapeRepoPath(repoID)
	if repoType == "dataset" {
		addURL(fmt.Sprintf("%s/datasets/%s/resolve/%s/%s",
			hfBase, escapedRepo, url.PathEscape(rev), escapedPath))
	} else {
		addURL(fmt.Sprintf("%s/%s/resolve/%s/%s",
			hfBase, escapedRepo, url.PathEscape(rev), escapedPath))
	}
	return out
}

func (p *previewService) fetchAndVerify(urls []string, expectedSHA string, expectedSize int64) ([]byte, error) {
	totalTimeout := p.fetchTimeout
	if totalTimeout <= 0 {
		totalTimeout = previewFetchTimeout
	}
	candMax := p.candidateTimeout
	if candMax <= 0 {
		candMax = previewCandidateMaxTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), totalTimeout)
	defer cancel()

	var lastErr error
	for i, u := range urls {
		if err := ctx.Err(); err != nil {
			if lastErr == nil {
				lastErr = err
			}
			break
		}
		attemptCtx := ctx
		var attemptCancel context.CancelFunc
		// Bound each non-final candidate attempt to min(remaining, 7s) so a blackholed
		// third-party WebSeed never starves the canonical Hugging Face fallback.
		if i < len(urls)-1 {
			budget := candMax
			if deadline, ok := ctx.Deadline(); ok {
				remaining := time.Until(deadline)
				if remaining <= 0 {
					if lastErr == nil {
						lastErr = context.DeadlineExceeded
					}
					break
				}
				if remaining < budget {
					budget = remaining
				}
			}
			attemptCtx, attemptCancel = context.WithTimeout(ctx, budget)
		}
		body, err := p.fetchSingleCandidate(attemptCtx, u, expectedSHA, expectedSize)
		if attemptCancel != nil {
			attemptCancel()
		}
		if err == nil {
			return body, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("upstream preview fetch failed")
	}
	return nil, lastErr
}

func (p *previewService) fetchSingleCandidate(ctx context.Context, u, expectedSHA string, expectedSize int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "openface-preview/"+version+" (+https://openface.co)")
	req.Header.Set("Accept", "text/plain, */*;q=0.5")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("upstream fetch failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxPreviewBytes {
		return nil, errors.New("upstream content exceeds 512 KiB preview limit")
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxPreviewBytes+1))
	if readErr != nil {
		return nil, fmt.Errorf("upstream read error: %w", readErr)
	}
	if len(body) > maxPreviewBytes {
		return nil, errors.New("upstream body exceeded 512 KiB preview limit")
	}
	if expectedSize > 0 && int64(len(body)) != expectedSize {
		return nil, fmt.Errorf("upstream size mismatch: got %d want %d", len(body), expectedSize)
	}
	sum := sha256.Sum256(body)
	gotHex := hex.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(gotHex), []byte(expectedSHA)) != 1 {
		return nil, errors.New("upstream SHA-256 verification failed")
	}
	return body, nil
}

func validatePreviewRepoID(raw string) (string, bool) {
	if raw == "" || strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") || strings.Contains(raw, "\\") {
		return "", false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return "", false
		}
	}
	parts := strings.Split(raw, "/")
	if len(parts) != 1 && len(parts) != 2 {
		return "", false
	}
	for _, seg := range parts {
		if !isStrictRepoSegment(seg) {
			return "", false
		}
	}
	return strings.Join(parts, "/"), true
}

func isSafePreviewPath(p string) bool {
	if p == "" || len(p) > 512 {
		return false
	}
	if strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.Contains(p, "\\") || strings.Contains(p, "..") {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f {
			return false
		}
	}
	if path.Clean(p) != p {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.EqualFold(seg, ".pad") {
			return false
		}
	}
	return true
}

func isAllowedPreviewFile(relPath string) bool {
	base := path.Base(relPath)
	if allowedPreviewExactNames[base] {
		return true
	}
	ext := strings.ToLower(path.Ext(base))
	return ext != "" && allowedPreviewExtensions[ext]
}

// isOnionRequest unconditionally checks r.Host, r.URL.Host, X-Forwarded-Host, and RFC 7239
// Forwarded (host=...) headers so Tor hidden-service requests behind reverse proxies are
// always isolated even when Host is rewritten to an internal backend name.
func isOnionRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if isOnionHost(r.Host) || (r.URL != nil && isOnionHost(r.URL.Host)) {
		return true
	}
	for _, hdr := range r.Header.Values("X-Forwarded-Host") {
		for _, part := range strings.Split(hdr, ",") {
			if isOnionHost(part) {
				return true
			}
		}
	}
	for _, hdr := range r.Header.Values("Forwarded") {
		for _, elem := range strings.Split(hdr, ",") {
			for _, param := range strings.Split(elem, ";") {
				kv := strings.TrimSpace(param)
				eq := strings.IndexByte(kv, '=')
				if eq <= 0 {
					continue
				}
				if strings.EqualFold(strings.TrimSpace(kv[:eq]), "host") {
					val := strings.TrimSpace(kv[eq+1:])
					val = strings.Trim(val, `"`)
					if isOnionHost(val) {
						return true
					}
				}
			}
		}
	}
	return false
}

func isOnionHost(host string) bool {
	h := normalizeHostnameOnly(host)
	return h != "" && strings.HasSuffix(h, ".onion")
}

func normalizeHostnameOnly(host string) string {
	h := strings.TrimSpace(host)
	if h == "" {
		return ""
	}
	if splitHost, _, err := net.SplitHostPort(h); err == nil {
		h = splitHost
	}
	return strings.TrimRight(strings.ToLower(strings.Trim(h, "[]")), ".")
}

func isSafePublicHost(host string) bool {
	host = strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		inner := strings.TrimRight(strings.TrimSpace(host[1:len(host)-1]), ".")
		if !strings.Contains(inner, ":") {
			return false
		}
		host = inner
	}
	if host == "" || strings.HasPrefix(host, ".") || strings.Contains(host, "..") || strings.Contains(host, "%") ||
		host == "onion" || strings.HasSuffix(host, ".onion") ||
		host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		host == "local" || strings.HasSuffix(host, ".local") ||
		host == "internal" || strings.HasSuffix(host, ".internal") ||
		host == "home.arpa" || strings.HasSuffix(host, ".home.arpa") {
		return false
	}
	if strings.Contains(host, ":") {
		if _, err := netip.ParseAddr(host); err != nil {
			return false
		}
	}
	if fastfetch.IsNonCanonicalIPv4Literal(host) {
		return false
	}
	if ip := fastfetch.ParseHostIP(host); ip != nil {
		return !fastfetch.IsBlockedIP(ip, false)
	}
	return true
}
