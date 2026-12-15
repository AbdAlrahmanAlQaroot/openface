package fastfetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestExportedRedactURLAndRecursiveURLError(t *testing.T) {
	raw := "https://alice:SUPER_PASS@cdn.example.com/model.safetensors?X-Amz-Signature=SECRET_SIG&X-Amz-Security-Token=SECRET_TOK#frag"
	got := RedactURLForLog(raw)
	want := "https://cdn.example.com/model.safetensors"
	if got != want {
		t.Fatalf("RedactURLForLog() = %q, want %q", got, want)
	}
	for _, sec := range []string{"alice", "SUPER_PASS", "SECRET_SIG", "SECRET_TOK", "frag"} {
		if strings.Contains(got, sec) {
			t.Fatalf("SECURITY: RedactURLForLog leaked %q in %q", sec, got)
		}
	}

	sentinel := errors.New("connection reset by peer")
	inner := &url.Error{
		Op:  "Get",
		URL: "https://bob:INNER_PW@s3.example.com/shard?X-Amz-Signature=INNER_SIG&X-Amz-Security-Token=INNER_TOK",
		Err: sentinel,
	}
	outer := &url.Error{
		Op:  "Get",
		URL: "https://carol:OUTER_PW@hf.example.com/resolve/main/shard?token=OUTER_TOK#h",
		Err: fmt.Errorf("redirect failed: %w", inner),
	}

	redacted := RedactURLError(outer)
	if redacted == nil {
		t.Fatal("expected non-nil redacted error")
	}
	if !errors.Is(redacted, sentinel) {
		t.Fatalf("expected RedactURLError to preserve unwrap chain for sentinel, got %v", redacted)
	}
	msg := redacted.Error()
	for _, sec := range []string{"bob", "INNER_PW", "INNER_SIG", "INNER_TOK", "carol", "OUTER_PW", "OUTER_TOK", "#h"} {
		if strings.Contains(msg, sec) {
			t.Fatalf("SECURITY: RedactURLError leaked %q in nested *url.Error: %q", sec, msg)
		}
	}
	if !strings.Contains(msg, "https://hf.example.com/resolve/main/shard") || !strings.Contains(msg, "https://s3.example.com/shard") {
		t.Fatalf("expected redacted base URLs preserved, got %q", msg)
	}
}

type tarpitBody struct {
	ctx    context.Context
	prefix []byte
	sent   bool
}

func (b *tarpitBody) Read(p []byte) (int, error) {
	if !b.sent && len(b.prefix) > 0 {
		b.sent = true
		n := copy(p, b.prefix)
		return n, nil
	}
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *tarpitBody) Close() error { return nil }

type closeOrderBody struct {
	r         io.Reader
	onClose   func()
	closedSeq *atomic.Int32
	bodySeq   *atomic.Int32
}

func (b *closeOrderBody) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b *closeOrderBody) Close() error {
	b.bodySeq.Store(b.closedSeq.Add(1))
	if b.onClose != nil {
		b.onClose()
	}
	return nil
}

type tricklingBody struct {
	chunks [][]byte
	delay  time.Duration
	idx    int
}

func (b *tricklingBody) Read(p []byte) (int, error) {
	if b.idx >= len(b.chunks) {
		return 0, io.EOF
	}
	time.Sleep(b.delay)
	n := copy(p, b.chunks[b.idx])
	b.idx++
	return n, nil
}

func (b *tricklingBody) Close() error { return nil }

func TestIdleWatchdogReadCloserKeepAliveOrderTrickleAndStall(t *testing.T) {
	// 1. On normal completion, Close closes body BEFORE calling cancel (preserving HTTP/1.1 keep-alive).
	var seq, bodySeq, cancelSeq atomic.Int32
	w := NewIdleWatchdogReadCloser(
		&closeOrderBody{r: strings.NewReader("hello world"), closedSeq: &seq, bodySeq: &bodySeq},
		func() { cancelSeq.Store(seq.Add(1)) },
		200*time.Millisecond,
	)
	got, err := io.ReadAll(w)
	if err != nil || string(got) != "hello world" {
		t.Fatalf("unexpected ReadAll result: got=%q err=%v", string(got), err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if bodySeq.Load() != 1 || cancelSeq.Load() != 2 {
		t.Fatalf("expected body.Close() (seq=%d) before cancel() (seq=%d) for keep-alive safety", bodySeq.Load(), cancelSeq.Load())
	}

	// 2. Active trickling stream (each read < idleTimeout, total > 2*idleTimeout) completes cleanly.
	trickle := NewIdleWatchdogReadCloser(
		&tricklingBody{
			chunks: [][]byte{[]byte("a"), []byte("b"), []byte("c"), []byte("d"), []byte("e")},
			delay:  25 * time.Millisecond,
		},
		func() {},
		80*time.Millisecond,
	)
	out, err := io.ReadAll(trickle)
	_ = trickle.Close()
	if err != nil || string(out) != "abcde" {
		t.Fatalf("trickling stream should not time out: got=%q err=%v", string(out), err)
	}

	// 3. Stalling mid-body cancels context promptly and surfaces ErrReadIdleTimeout.
	ctx, cancel := context.WithCancel(context.Background())
	stalled := NewIdleWatchdogReadCloser(&tarpitBody{ctx: ctx, prefix: []byte("partial")}, cancel, 80*time.Millisecond)
	start := time.Now()
	_, err = io.ReadAll(stalled)
	elapsed := time.Since(start)
	_ = stalled.Close()
	if !errors.Is(err, ErrReadIdleTimeout) {
		t.Fatalf("expected ErrReadIdleTimeout on stalled body, got %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected prompt idle abort, took %s", elapsed)
	}
}

func TestDownloadSingleStreamAndParallelRangesFailoverOnTarpitStall(t *testing.T) {
	// 1. Single-stream download: mirror1 sends HTTP 200 + prefix then stalls; fails over to mirror2!
	payload := bytes.Repeat([]byte("S"), 4096)
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	var m1Hits, m2Hits atomic.Int32
	singleClient := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodHead {
				return &http.Response{
					StatusCode: http.StatusMethodNotAllowed,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    r,
				}, nil
			}
			if r.URL.Host == "tarpit.example" {
				m1Hits.Add(1)
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        make(http.Header),
					ContentLength: int64(len(payload)),
					Body:          &tarpitBody{ctx: r.Context(), prefix: payload[:64]},
					Request:       r,
				}, nil
			}
			m2Hits.Add(1)
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        make(http.Header),
				ContentLength: int64(len(payload)),
				Body:          io.NopCloser(bytes.NewReader(payload)),
				Request:       r,
			}, nil
		}),
	}
	destSingle := filepath.Join(t.TempDir(), "single.bin")
	start := time.Now()
	res, err := Download(context.Background(), Options{
		URLs:            []string{"https://tarpit.example/file.bin", "https://good.example/file.bin"},
		DestPath:        destSingle,
		ExpectedSHA256:  wantSHA,
		ExpectedSize:    int64(len(payload)),
		HasExpectedSize: true,
		Concurrency:     1,
		ReadIdleTimeout: 100 * time.Millisecond,
		HTTPClient:      singleClient,
	})
	if err != nil {
		t.Fatalf("single-stream failover on tarpit failed: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("single-stream tarpit failover hung too long: %s", time.Since(start))
	}
	if m1Hits.Load() < 1 || m2Hits.Load() < 1 || res.SHA256Hex != wantSHA {
		t.Fatalf("unexpected single-stream failover stats: m1=%d m2=%d sha=%s", m1Hits.Load(), m2Hits.Load(), res.SHA256Hex)
	}

	// 2. Parallel range download: mirror1 sends HTTP 206 + partial chunk then stalls; worker rotates to mirror2!
	rangePayload := bytes.Repeat([]byte("P"), 64*1024)
	rSum := sha256.Sum256(rangePayload)
	wantRangeSHA := hex.EncodeToString(rSum[:])

	var rm1Hits, rm2Hits atomic.Int32
	tarpitStarted := make(chan struct{})
	var tarpitStartedOnce sync.Once
	rangeClient := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodHead {
				if r.URL.Host == "good-range.example" {
					// Ensure probeMirrors deterministically ranks tarpit-range.example first
					// so chunk workers always exercise the idle-stall failover path.
					time.Sleep(25 * time.Millisecond)
				}
				hdr := make(http.Header)
				hdr.Set("Accept-Ranges", "bytes")
				hdr.Set("Content-Length", strconv.Itoa(len(rangePayload)))
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        hdr,
					ContentLength: int64(len(rangePayload)),
					Body:          io.NopCloser(strings.NewReader("")),
					Request:       r,
				}, nil
			}
			rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
			parts := strings.SplitN(rng, "-", 2)
			s, _ := strconv.Atoi(parts[0])
			e, _ := strconv.Atoi(parts[1])
			hdr := make(http.Header)
			hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", s, e, len(rangePayload)))
			if r.URL.Host == "tarpit-range.example" {
				rm1Hits.Add(1)
				tarpitStartedOnce.Do(func() { close(tarpitStarted) })
				return &http.Response{
					StatusCode:    http.StatusPartialContent,
					Header:        hdr,
					ContentLength: int64(e - s + 1),
					Body:          &tarpitBody{ctx: r.Context(), prefix: rangePayload[s : s+32]},
					Request:       r,
				}, nil
			}
			// Prevent the fast worker on good-range.example from draining all 4 in-memory
			// chunks before the sibling worker on tarpit-range.example gets scheduled.
			if rm1Hits.Load() == 0 {
				select {
				case <-tarpitStarted:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-time.After(500 * time.Millisecond):
				}
			}
			rm2Hits.Add(1)
			return &http.Response{
				StatusCode:    http.StatusPartialContent,
				Header:        hdr,
				ContentLength: int64(e - s + 1),
				Body:          io.NopCloser(bytes.NewReader(rangePayload[s : e+1])),
				Request:       r,
			}, nil
		}),
	}
	destRange := filepath.Join(t.TempDir(), "range.bin")
	start = time.Now()
	rRes, err := Download(context.Background(), Options{
		URLs:            []string{"https://tarpit-range.example/file.bin", "https://good-range.example/file.bin"},
		DestPath:        destRange,
		ExpectedSHA256:  wantRangeSHA,
		ExpectedSize:    int64(len(rangePayload)),
		HasExpectedSize: true,
		Concurrency:     2,
		ChunkSize:       16 * 1024,
		RangeThreshold:  16 * 1024,
		MaxRetries:      4,
		ReadIdleTimeout: 100 * time.Millisecond,
		HTTPClient:      rangeClient,
	})
	if err != nil {
		t.Fatalf("parallel range failover on tarpit failed: %v", err)
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("parallel range tarpit failover hung too long: %s", time.Since(start))
	}
	if rm1Hits.Load() < 1 || rm2Hits.Load() < 1 || rRes.SHA256Hex != wantRangeSHA {
		t.Fatalf("unexpected parallel failover stats: m1=%d m2=%d sha=%s", rm1Hits.Load(), rm2Hits.Load(), rRes.SHA256Hex)
	}
	diskBytes, err := os.ReadFile(destRange)
	if err != nil || !bytes.Equal(diskBytes, rangePayload) {
		t.Fatalf("parallel range output mismatch: err=%v len=%d", err, len(diskBytes))
	}
}

func TestSafeCheckRedirectBlocksTrailingDotAndIPv6ZoneMetadataSSRF(t *testing.T) {
	// Must block metadata/link-local with trailing dots and RFC 6874 IPv6 zone IDs
	// EVEN when starting from a local origin (custom HTTPClient without SafeDialContext)!
	localVia := []*http.Request{{URL: &url.URL{Scheme: "http", Host: "127.0.0.1:8080", Path: "/seed"}}}
	publicVia := []*http.Request{{URL: &url.URL{Scheme: "http", Host: "mirror.example", Path: "/seed"}}}

	alwaysBlocked := []string{
		"http://169.254.169.254./latest/meta-data/",
		"http://169.254.169.254../latest/meta-data/",
		"http://[fe80::1%25eth0]/",
		"http://[fd00:ec2::254%25eth0]/latest/meta-data/",
		"http://[::ffff:169.254.169.254%25eth0]/",
		"http://100.100.100.200./latest/meta-data/",
	}
	for _, raw := range alwaysBlocked {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", raw, err)
		}
		if !isLocalOrPrivateHost(u.Hostname()) {
			t.Errorf("SECURITY: isLocalOrPrivateHost(%q) = false, want true", u.Hostname())
		}
		req := &http.Request{URL: u, Header: make(http.Header)}
		if err := SafeCheckRedirect(req, localVia); err == nil {
			t.Errorf("SECURITY: SafeCheckRedirect from local origin allowed reserved/metadata URL %q", raw)
		}
		if err := SafeCheckRedirect(req, publicVia); err == nil {
			t.Errorf("SECURITY: SafeCheckRedirect from public origin allowed reserved/metadata URL %q", raw)
		}
	}

	// Loopback/private with trailing dots or IPv6 zones blocked from public origin.
	publicBlocked := []string{
		"http://127.0.0.1./secret",
		"http://10.0.0.1./secret",
		"http://[::1%25lo0]/secret",
		"http://[fc00::1%25eth0]/secret",
	}
	for _, raw := range publicBlocked {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", raw, err)
		}
		if !isLocalOrPrivateHost(u.Hostname()) {
			t.Errorf("SECURITY: isLocalOrPrivateHost(%q) = false, want true", u.Hostname())
		}
		req := &http.Request{URL: u, Header: make(http.Header)}
		if err := SafeCheckRedirect(req, publicVia); err == nil {
			t.Errorf("SECURITY: SafeCheckRedirect from public origin allowed private/loopback URL %q", raw)
		}
	}

	// Legitimate public IP with trailing dot remains allowed.
	pubU, _ := url.Parse("http://93.184.216.34./file.bin")
	if isLocalOrPrivateHost(pubU.Hostname()) {
		t.Fatalf("public IP 93.184.216.34. should not be flagged as local/private")
	}
	if err := SafeCheckRedirect(&http.Request{URL: pubU, Header: make(http.Header)}, publicVia); err != nil {
		t.Fatalf("SafeCheckRedirect rejected public IP with trailing dot: %v", err)
	}
}
