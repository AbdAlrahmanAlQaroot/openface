package hfclient

import (
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openface-ai/openface/pkg/fastfetch"
)

const (
	prefetchChunkSize = 8 * 1024 * 1024 // 8 MiB per parallel range slot (halves HTTP request count)
	prefetchWorkers   = 8               // 8 * 8 MiB = 64 MiB bounded RAM
	prefetchThreshold = 8 * 1024 * 1024 // Use parallel prefetch for files >= 8 MiB
)

type chunkSlot struct {
	data []byte
	err  error
	done chan struct{}
}

// parallelRangeReader streams a remote HTTP file sequentially while prefetching
// upcoming byte ranges across N concurrent HTTP Range requests in bounded RAM (zero disk).
// It resolves HTTP 302 CDN redirects (e.g. Hugging Face -> Xet/LFS presigned CDN) once per file
// so multi-GB shards never hammer the origin resolve endpoint or trip 429 rate limits.
type parallelRangeReader struct {
	ctx             context.Context
	cancel          context.CancelFunc
	client          *http.Client
	origURL         string
	origHost        string
	token           string
	totalSize       int64
	chunkSize       int64
	numChunks       int
	workers         int
	readIdleTimeout time.Duration
	initErr         error
	nextChunk       int
	curBuf          []byte
	curOffset       int
	bytesRead       int64
	startedAt       time.Time
	lastReport      time.Time
	onProgress      func(done, total int64, bytesPerSec float64)

	resolveMu   sync.Mutex
	resolvedURL string
	resolvedAt  time.Time

	mu        sync.Mutex
	slots     map[int]*chunkSlot
	dispatchQ chan int
	sem       chan struct{}
	wg        sync.WaitGroup
	closeOnce sync.Once
}

func newParallelRangeReader(
	ctx context.Context,
	client *http.Client,
	fileURL string,
	token string,
	totalSize int64,
	workers int,
	chunkSize int64,
	onProgress func(done, total int64, bytesPerSec float64),
) *parallelRangeReader {
	return newParallelRangeReaderBounded(ctx, client, fileURL, token, totalSize, workers, chunkSize, nil, onProgress)
}

func newParallelRangeReaderBounded(
	ctx context.Context,
	client *http.Client,
	fileURL string,
	token string,
	totalSize int64,
	workers int,
	chunkSize int64,
	sem chan struct{},
	onProgress func(done, total int64, bytesPerSec float64),
) *parallelRangeReader {
	return newParallelRangeReaderWithTimeout(ctx, client, fileURL, token, totalSize, workers, chunkSize, sem, fastfetch.DefaultReadIdleTimeout, onProgress)
}

func newParallelRangeReaderWithTimeout(
	ctx context.Context,
	client *http.Client,
	fileURL string,
	token string,
	totalSize int64,
	workers int,
	chunkSize int64,
	sem chan struct{},
	readIdleTimeout time.Duration,
	onProgress func(done, total int64, bytesPerSec float64),
) *parallelRangeReader {
	if workers <= 0 {
		workers = prefetchWorkers
	}
	if chunkSize <= 0 {
		chunkSize = prefetchChunkSize
	}

	cctx, cancel := context.WithCancel(ctx)
	if totalSize < 0 {
		return &parallelRangeReader{
			ctx:     cctx,
			cancel:  cancel,
			initErr: fmt.Errorf("hfclient: invalid negative range reader size %d", totalSize),
		}
	}
	if totalSize == 0 {
		return &parallelRangeReader{
			ctx:       cctx,
			cancel:    cancel,
			numChunks: 0,
		}
	}
	// Overflow-free ceiling division for all totalSize > 0 and chunkSize > 0.
	numChunks64 := (totalSize-1)/chunkSize + 1
	if numChunks64 > int64(math.MaxInt) {
		return &parallelRangeReader{
			ctx:     cctx,
			cancel:  cancel,
			initErr: fmt.Errorf("hfclient: file size %d exceeds addressable range chunks", totalSize),
		}
	}
	numChunks := int(numChunks64)
	if workers > numChunks {
		workers = numChunks
	}
	if workers < 1 {
		workers = 1
	}

	origHost := ""
	if u, err := url.Parse(fileURL); err == nil {
		origHost = strings.ToLower(u.Host)
	}

	r := &parallelRangeReader{
		ctx:             cctx,
		cancel:          cancel,
		client:          client,
		origURL:         fileURL,
		origHost:        origHost,
		token:           token,
		totalSize:       totalSize,
		chunkSize:       chunkSize,
		numChunks:       numChunks,
		workers:         workers,
		readIdleTimeout: readIdleTimeout,
		startedAt:       time.Now(),
		lastReport:      time.Now(),
		onProgress:      onProgress,
		slots:           make(map[int]*chunkSlot),
		dispatchQ:       make(chan int, workers*2),
		sem:             sem,
	}

	// Resolve presigned CDN URL once upfront (best effort; falls back to origURL).
	if resolved, err := r.resolveDirectURL(cctx); err == nil && resolved != "" {
		r.resolvedURL = resolved
		r.resolvedAt = time.Now()
	} else {
		r.resolvedURL = fileURL
		r.resolvedAt = time.Now()
	}

	for w := 0; w < workers; w++ {
		r.wg.Add(1)
		go r.workerLoop()
	}

	// Prime the bounded prefetch window [0 .. workers-1]
	r.scheduleAhead(0, workers)
	return r
}

func isLocalOrPrivateHost(host string) bool {
	h := strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]"))), ".")
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if fastfetch.IsNonCanonicalIPv4Literal(host) {
		return true
	}
	if ip := fastfetch.ParseHostIP(host); ip != nil {
		return fastfetch.IsBlockedIP(ip, false)
	}
	return false
}

func canAttachOrigToken(u *url.URL, origHost string) bool {
	if u == nil || strings.ToLower(u.Host) != origHost {
		return false
	}
	if strings.EqualFold(u.Scheme, "https") {
		return true
	}
	// Never transmit tokens over cleartext HTTP to non-loopback hosts.
	if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsLoopback() {
		return true
	}
	return strings.EqualFold(u.Hostname(), "localhost")
}

// resolveDirectURL follows up to 5 HTTP redirects using a 1-byte GET Range probe so
// presigned GET CDN URLs (e.g. Xet/LFS S3/CloudFront) are discovered once per file.
func (r *parallelRangeReader) resolveDirectURL(ctx context.Context) (string, error) {
	noRedirectClient := &http.Client{
		Transport: r.client.Transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	origParsed, _ := url.Parse(r.origURL)
	origHTTPS := origParsed != nil && strings.EqualFold(origParsed.Scheme, "https")
	origLocal := origParsed != nil && !fastfetch.IsNonCanonicalIPv4Literal(origParsed.Hostname()) && isLocalOrPrivateHost(origParsed.Hostname())

	cur := r.origURL
	for hop := 0; hop < 5; hop++ {
		var resp *http.Response
		var err error
		for attempt := 0; attempt < 5; attempt++ {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, cur, nil)
			if reqErr != nil {
				return "", fastfetch.RedactURLError(reqErr)
			}
			req.Header.Set("Range", "bytes=0-0")
			req.Header.Set("User-Agent", "openface-indexer/1.0 (+https://openface.co)")
			if r.token != "" && canAttachOrigToken(req.URL, r.origHost) {
				req.Header.Set("Authorization", "Bearer "+r.token)
			}
			resp, err = noRedirectClient.Do(req)
			if err != nil {
				err = fastfetch.RedactURLError(err)
				if err := sleepWithContext(ctx, rangeRetryBackoff(attempt, "")); err != nil {
					return "", err
				}
				continue
			}
			if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
				ra := resp.Header.Get("Retry-After")
				resp.Body.Close()
				if err := sleepWithContext(ctx, rangeRetryBackoff(attempt, ra)); err != nil {
					return "", err
				}
				resp = nil
				continue
			}
			break
		}
		if err != nil || resp == nil {
			return "", fmt.Errorf("resolve direct URL failed: %v", fastfetch.RedactURLError(err))
		}

		loc := resp.Header.Get("Location")
		status := resp.StatusCode
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()

		if status == http.StatusMovedPermanently || status == http.StatusFound ||
			status == http.StatusSeeOther || status == http.StatusTemporaryRedirect ||
			status == http.StatusPermanentRedirect {
			if loc == "" {
				return cur, nil
			}
			base, err := url.Parse(cur)
			if err != nil {
				return cur, nil
			}
			nextURL, err := base.Parse(loc)
			if err != nil {
				return cur, nil
			}
			if !strings.EqualFold(nextURL.Scheme, "https") && !strings.EqualFold(nextURL.Scheme, "http") {
				return "", fmt.Errorf("disallowed redirect scheme %q", nextURL.Scheme)
			}
			if origHTTPS && !strings.EqualFold(nextURL.Scheme, "https") {
				return "", fmt.Errorf("blocked HTTPS-to-HTTP redirect downgrade to %s", nextURL.Host)
			}
			nextHost := nextURL.Hostname()
			if ip := fastfetch.ParseHostIP(nextHost); ip != nil && fastfetch.IsBlockedIP(ip, true) {
				return "", fmt.Errorf("blocked redirect to reserved/metadata IP %s", ip)
			}
			if fastfetch.IsNonCanonicalIPv4Literal(nextHost) {
				return "", fmt.Errorf("blocked redirect to non-canonical IPv4 literal %q", nextHost)
			}
			if !origLocal && isLocalOrPrivateHost(nextHost) {
				return "", fmt.Errorf("blocked redirect to local/private host %q", nextHost)
			}
			cur = nextURL.String()
			continue
		}
		if status == http.StatusPartialContent || status == http.StatusOK {
			return cur, nil
		}
		return "", fmt.Errorf("probe HTTP %d for %s", status, fastfetch.RedactURLForLog(cur))
	}
	return cur, nil
}

func (r *parallelRangeReader) currentURL() (string, time.Time) {
	r.resolveMu.Lock()
	defer r.resolveMu.Unlock()
	return r.resolvedURL, r.resolvedAt
}

func (r *parallelRangeReader) refreshURL(failedAt time.Time) string {
	r.resolveMu.Lock()
	defer r.resolveMu.Unlock()
	// If another goroutine already refreshed after failedAt, reuse the fresh URL.
	if r.resolvedAt.After(failedAt) {
		return r.resolvedURL
	}
	if fresh, err := r.resolveDirectURL(r.ctx); err == nil && fresh != "" {
		r.resolvedURL = fresh
		r.resolvedAt = time.Now()
		return r.resolvedURL
	}
	r.resolvedURL = r.origURL
	r.resolvedAt = time.Now()
	return r.resolvedURL
}

func (r *parallelRangeReader) scheduleAhead(fromIdx, count int) {
	if count <= 0 {
		return
	}
	var toSend []int
	r.mu.Lock()
	for i := fromIdx; i < fromIdx+count && i < r.numChunks; i++ {
		if _, exists := r.slots[i]; !exists {
			r.slots[i] = &chunkSlot{done: make(chan struct{})}
			toSend = append(toSend, i)
		}
	}
	r.mu.Unlock()

	for _, i := range toSend {
		select {
		case r.dispatchQ <- i:
		case <-r.ctx.Done():
			return
		}
	}
}

func (r *parallelRangeReader) workerLoop() {
	defer r.wg.Done()
	for {
		select {
		case <-r.ctx.Done():
			return
		case idx, ok := <-r.dispatchQ:
			if !ok {
				return
			}
			start := int64(idx) * r.chunkSize
			var end int64
			if r.totalSize-start <= r.chunkSize {
				end = r.totalSize - 1
			} else {
				end = start + r.chunkSize - 1
			}
			data, err := r.fetchRange(start, end)
			r.mu.Lock()
			slot := r.slots[idx]
			r.mu.Unlock()
			if slot != nil {
				slot.data = data
				slot.err = err
				close(slot.done)
			}
		}
	}
}

func (r *parallelRangeReader) acquireSem() error {
	if r.sem == nil {
		return nil
	}
	select {
	case r.sem <- struct{}{}:
		return nil
	case <-r.ctx.Done():
		return r.ctx.Err()
	}
}

func (r *parallelRangeReader) releaseSem() {
	if r.sem != nil {
		<-r.sem
	}
}

func (r *parallelRangeReader) fetchRange(start, end int64) ([]byte, error) {
	want := int(end - start + 1)
	var lastErr error
	for attempt := 0; attempt < 6; attempt++ {
		if r.ctx.Err() != nil {
			return nil, r.ctx.Err()
		}
		targetURL, resolvedAt := r.currentURL()
		reqCtx, reqCancel := context.WithCancel(r.ctx)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
		if err != nil {
			reqCancel()
			return nil, fastfetch.RedactURLError(err)
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		req.Header.Set("User-Agent", "openface-indexer/1.0 (+https://openface.co)")
		if r.token != "" && canAttachOrigToken(req.URL, r.origHost) {
			req.Header.Set("Authorization", "Bearer "+r.token)
		}

		if err := r.acquireSem(); err != nil {
			reqCancel()
			return nil, err
		}
		var (
			buf        []byte
			statusCode int
			retryAfter string
			errBody    string
			doErr      error
			crErr      error
			readErr    error
		)
		func() {
			defer r.releaseSem()
			resp, err := r.client.Do(req)
			if err != nil {
				reqCancel()
				doErr = fastfetch.RedactURLError(err)
				return
			}
			body := fastfetch.NewIdleWatchdogReadCloser(resp.Body, reqCancel, r.readIdleTimeout)
			defer body.Close()
			statusCode = resp.StatusCode
			retryAfter = resp.Header.Get("Retry-After")
			if statusCode != http.StatusPartialContent && !(start == 0 && statusCode == http.StatusOK) {
				if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
					b, _ := io.ReadAll(io.LimitReader(body, 512))
					errBody = string(b)
				}
				return
			}
			if statusCode == http.StatusPartialContent {
				cr := resp.Header.Get("Content-Range")
				if !validateContentRange(cr, start, end, r.totalSize) {
					crErr = fmt.Errorf("hfclient: invalid Content-Range %q for range %d-%d/%d", cr, start, end, r.totalSize)
					return
				}
			}
			b := make([]byte, want)
			_, readErr = io.ReadFull(body, b)
			if readErr == nil {
				buf = b
			} else {
				readErr = fastfetch.RedactURLError(readErr)
			}
		}()

		if doErr != nil {
			lastErr = fastfetch.RedactURLError(doErr)
			if sErr := sleepWithContext(r.ctx, rangeRetryBackoff(attempt, "")); sErr != nil {
				return nil, sErr
			}
			continue
		}
		if crErr != nil {
			lastErr = crErr
			if targetURL != r.origURL {
				r.refreshURL(resolvedAt)
			}
			if sErr := sleepWithContext(r.ctx, rangeRetryBackoff(attempt, "")); sErr != nil {
				return nil, sErr
			}
			continue
		}
		// Presigned CDN URL expired mid-stream -> re-resolve once and retry immediately!
		// Cloud/CDN presigned URLs (S3, CloudFront, GCS, Xet) may return 400 (ExpiredToken),
		// 401, 403, or 410 Gone when their signature TTL elapses during a large shard transfer.
		if (statusCode == http.StatusBadRequest ||
			statusCode == http.StatusUnauthorized ||
			statusCode == http.StatusForbidden ||
			statusCode == http.StatusGone) && targetURL != r.origURL {
			lastErr = fmt.Errorf("HTTP %d for range %d-%d", statusCode, start, end)
			r.refreshURL(resolvedAt)
			continue
		}
		if statusCode == http.StatusTooManyRequests || statusCode >= 500 {
			lastErr = fmt.Errorf("HTTP %d for range %d-%d", statusCode, start, end)
			if sErr := sleepWithContext(r.ctx, rangeRetryBackoff(attempt, retryAfter)); sErr != nil {
				return nil, sErr
			}
			continue
		}
		if statusCode != http.StatusPartialContent && !(start == 0 && statusCode == http.StatusOK) {
			if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
				return nil, formatAuthDeniedError(statusCode, fastfetch.RedactURLForLog(targetURL), errBody)
			}
			lastErr = fmt.Errorf("HTTP %d for range %d-%d", statusCode, start, end)
			// Fail fast on permanent client errors (400/404/410/451) instead of stalling 60s.
			if statusCode >= 400 && statusCode < 500 && statusCode != http.StatusRequestTimeout {
				return nil, lastErr
			}
			if sErr := sleepWithContext(r.ctx, rangeRetryBackoff(attempt, "")); sErr != nil {
				return nil, sErr
			}
			continue
		}
		if readErr == nil {
			return buf, nil
		}
		lastErr = fastfetch.RedactURLError(readErr)
		if sErr := sleepWithContext(r.ctx, rangeRetryBackoff(attempt, "")); sErr != nil {
			return nil, sErr
		}
	}
	return nil, lastErr
}

func (r *parallelRangeReader) Read(p []byte) (int, error) {
	if r.initErr != nil {
		return 0, r.initErr
	}
	for r.curOffset >= len(r.curBuf) {
		if r.nextChunk >= r.numChunks {
			return 0, io.EOF
		}
		idx := r.nextChunk
		r.mu.Lock()
		slot := r.slots[idx]
		r.mu.Unlock()
		if slot == nil {
			r.scheduleAhead(idx, r.workers)
			r.mu.Lock()
			slot = r.slots[idx]
			r.mu.Unlock()
		}
		select {
		case <-slot.done:
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		}
		// Free slot from map immediately to keep RAM strictly bounded!
		r.mu.Lock()
		delete(r.slots, idx)
		r.mu.Unlock()
		if slot.err != nil {
			return 0, slot.err
		}
		r.curBuf = slot.data
		r.curOffset = 0
		r.nextChunk++
		// Enqueue next chunk at the far edge of the sliding window.
		r.scheduleAhead(r.nextChunk, r.workers)
	}

	n := copy(p, r.curBuf[r.curOffset:])
	r.curOffset += n
	r.bytesRead += int64(n)
	if r.onProgress != nil && (time.Since(r.lastReport) >= time.Second || r.bytesRead >= r.totalSize) {
		r.lastReport = time.Now()
		elapsed := time.Since(r.startedAt).Seconds()
		bps := float64(r.bytesRead)
		if elapsed > 0 {
			bps = float64(r.bytesRead) / elapsed
		}
		r.onProgress(r.bytesRead, r.totalSize, bps)
	}
	return n, nil
}

func (r *parallelRangeReader) Close() error {
	r.closeOnce.Do(func() {
		r.cancel()
		r.wg.Wait()
	})
	return nil
}

func parseStrictNonNegInt64(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

func validateContentRange(hdr string, wantStart, wantEnd, totalSize int64) bool {
	if wantStart < 0 || wantEnd < wantStart {
		return false
	}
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
	gotStart, ok1 := parseStrictNonNegInt64(rangePart[:dash])
	gotEnd, ok2 := parseStrictNonNegInt64(rangePart[dash+1:])
	if !ok1 || !ok2 || gotStart != wantStart || gotEnd != wantEnd {
		return false
	}
	if totalPart == "*" {
		return true
	}
	gotTotal, ok3 := parseStrictNonNegInt64(totalPart)
	if !ok3 || gotTotal <= gotEnd {
		return false
	}
	if totalSize > 0 && gotTotal != totalSize {
		return false
	}
	return true
}

var rangeRetryBackoff = backoffDelay

func backoffDelay(attempt int, retryAfter string) time.Duration {
	if s := strings.TrimSpace(retryAfter); s != "" {
		if secs, err := strconv.Atoi(s); err == nil && secs > 0 {
			if secs > 60 {
				secs = 60
			}
			return time.Duration(secs) * time.Second
		}
	}
	d := time.Second << uint(attempt+1) // 2s, 4s, 8s, 16s, 32s
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	return d
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
