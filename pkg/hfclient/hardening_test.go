package hfclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewClientUsesSafeDialContextBlockingPrivateAndCGNAT(t *testing.T) {
	c := NewClient("")
	tr, ok := c.HTTPClient.Transport.(*http.Transport)
	if !ok || tr.DialContext == nil {
		t.Fatal("expected NewClient to configure *http.Transport with SafeDialContext")
	}
	// Dialing loopback, RFC1918, metadata, and CGNAT IPs must be rejected by SafeDialContext(false)
	// before any network socket connects.
	for _, addr := range []string{
		"127.0.0.1:8080",
		"10.0.0.1:443",
		"169.254.169.254:80",
		"100.64.0.1:443",
	} {
		conn, err := tr.DialContext(context.Background(), "tcp", addr)
		if err == nil {
			_ = conn.Close()
			t.Fatalf("SECURITY: NewClient SafeDialContext allowed connection to %s", addr)
		}
		if !strings.Contains(err.Error(), "blocked connection") {
			// On some sandboxed systems socket creation itself might fail earlier; either way it was refused,
			// but on normal hosts it should explicitly report blocked connection.
			t.Logf("dial %s blocked with: %v", addr, err)
		}
	}
	// Also verify redirect host check blocks CGNAT 100.64.0.0/10.
	if !isLocalOrPrivateHost("100.64.0.1") || !isLocalOrPrivateHost("100.127.255.254") {
		t.Fatal("expected isLocalOrPrivateHost to reject CGNAT 100.64.0.0/10")
	}
}

func TestHFClientFailFastOn401And403WithActionableMessage(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		var hits atomic.Int32
		c := &Client{
			BaseURL: "https://hf.mock",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					hits.Add(1)
					return &http.Response{
						StatusCode: status,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader("gated repo")),
						Request:    req,
					}, nil
				}),
			},
		}

		// 1. FetchRepoMeta fails fast in 1 attempt with actionable HF_TOKEN message.
		hits.Store(0)
		_, err := c.FetchRepoMeta(context.Background(), "model", "meta-llama/Llama-Gated")
		if err == nil || !errors.Is(err, ErrAuthDenied) || !strings.Contains(err.Error(), "HF_TOKEN") {
			t.Fatalf("FetchRepoMeta HTTP %d: expected ErrAuthDenied with HF_TOKEN guidance, got %v", status, err)
		}
		if got := hits.Load(); got != 1 {
			t.Fatalf("FetchRepoMeta HTTP %d: expected fail-fast 1 attempt, got %d", status, got)
		}

		// 2. FetchRepoTreePrefix fails fast in 1 attempt (and fetchFilteredTree does NOT fall back to full tree).
		hits.Store(0)
		_, err = c.fetchFilteredTree(context.Background(), "model", "meta-llama/Llama-Gated", "main", []string{"data/sub/"})
		if err == nil || !errors.Is(err, ErrAuthDenied) || !strings.Contains(err.Error(), "HF_TOKEN") {
			t.Fatalf("fetchFilteredTree HTTP %d: expected ErrAuthDenied with HF_TOKEN guidance, got %v", status, err)
		}
		if got := hits.Load(); got != 1 {
			t.Fatalf("fetchFilteredTree HTTP %d: expected fail-fast 1 attempt (no fallback), got %d", status, got)
		}

		// 3. OpenFileStream small file fails fast in 1 attempt.
		hits.Store(0)
		_, err = c.OpenFileStream(context.Background(), "model", "meta-llama/Llama-Gated", "main", "config.json", 100, nil)
		if err == nil || !errors.Is(err, ErrAuthDenied) || !strings.Contains(err.Error(), "HF_TOKEN") {
			t.Fatalf("OpenFileStream HTTP %d: expected ErrAuthDenied with HF_TOKEN guidance, got %v", status, err)
		}
		if got := hits.Load(); got != 1 {
			t.Fatalf("OpenFileStream HTTP %d: expected fail-fast 1 attempt, got %d", status, got)
		}

		// 4. parallelRangeReader fails fast on origin 401/403 with actionable message.
		hits.Store(0)
		rr := newParallelRangeReader(context.Background(), c.HTTPClient, "https://hf.mock/meta-llama/Llama-Gated/resolve/main/model.safetensors", "", 32*1024, 1, 32*1024, nil)
		_, err = io.ReadAll(rr)
		_ = rr.Close()
		if err == nil || !errors.Is(err, ErrAuthDenied) || !strings.Contains(err.Error(), "HF_TOKEN") {
			t.Fatalf("parallelRangeReader HTTP %d: expected ErrAuthDenied with HF_TOKEN guidance, got %v", status, err)
		}
	}
}

func TestHFClientSafeTransportLoopbackBaseURLAndPrefetchScaling(t *testing.T) {
	// 1. Default NewClient uses fastfetch.NewSafeTransport (HTTP/1.1 multi-socket, Proxy, SafeDialContext).
	pubClient := NewClient("")
	tr, ok := pubClient.HTTPClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", pubClient.HTTPClient.Transport)
	}
	if tr.ForceAttemptHTTP2 || tr.TLSNextProto == nil || len(tr.TLSNextProto) != 0 {
		t.Fatalf("expected fastfetch.NewSafeTransport HTTP/1.1 config, got ForceAttemptHTTP2=%v TLSNextProto=%v", tr.ForceAttemptHTTP2, tr.TLSNextProto)
	}
	if tr.Proxy == nil || tr.DialContext == nil {
		t.Fatal("expected Proxy and SafeDialContext on NewClient transport")
	}

	// 2. NewClientWithBaseURL on loopback allows explicit loopback while STILL blocking RFC1918/CGNAT/metadata.
	loopClient := NewClientWithBaseURL("http://127.0.0.1:18080", "")
	loopTr, ok := loopClient.HTTPClient.Transport.(*http.Transport)
	if !ok || loopTr.DialContext == nil {
		t.Fatal("expected *http.Transport with SafeDialContext for loopback baseURL")
	}
	for _, blockedAddr := range []string{"10.0.0.1:443", "100.64.0.1:443", "169.254.169.254:80"} {
		conn, err := loopTr.DialContext(context.Background(), "tcp", blockedAddr)
		if err == nil {
			_ = conn.Close()
			t.Fatalf("SECURITY: loopback client allowed connection to %s", blockedAddr)
		}
		if !strings.Contains(err.Error(), "blocked connection") {
			t.Logf("dial %s refused with: %v", blockedAddr, err)
		}
	}

	// 3. perFilePrefetchWorkers formula: max(2, min(8, 24/hashingThreads)).
	wantScaling := map[int]int{
		1:  8,
		2:  8,
		3:  8,
		4:  6,
		5:  4,
		6:  4,
		8:  3,
		12: 2,
		16: 2,
	}
	for threads, want := range wantScaling {
		if got := perFilePrefetchWorkers(threads); got != want {
			t.Fatalf("perFilePrefetchWorkers(%d) = %d, want %d", threads, got, want)
		}
	}

	// 4. Shared semaphore strictly caps aggregate concurrent range requests <= 24 across 16 parallel files.
	payload := bytes.Repeat([]byte("HF"), 128*1024) // 256 KiB -> 4 chunks of 64 KiB per file
	var active atomic.Int32
	var peak atomic.Int32

	mockCl := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rng := strings.TrimPrefix(req.Header.Get("Range"), "bytes=")
			if rng == "0-0" {
				return &http.Response{
					StatusCode: http.StatusPartialContent,
					Header:     make(http.Header),
					Body:       io.NopCloser(bytes.NewReader(payload[:1])),
					Request:    req,
				}, nil
			}
			cur := active.Add(1)
			for {
				prev := peak.Load()
				if cur <= prev || peak.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			active.Add(-1)

			parts := strings.SplitN(rng, "-", 2)
			start, _ := strconv.Atoi(parts[0])
			end, _ := strconv.Atoi(parts[1])
			hdr := make(http.Header)
			hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			return &http.Response{
				StatusCode: http.StatusPartialContent,
				Header:     hdr,
				Body:       io.NopCloser(bytes.NewReader(payload[start : end+1])),
				Request:    req,
			}, nil
		}),
	}

	const numFiles = 16
	sem := make(chan struct{}, maxAggregateRangeRequests)
	perFile := perFilePrefetchWorkers(numFiles) // 2 -> 16*2 = 32 workers gated to <= 24 by sem!
	var wg sync.WaitGroup
	errCh := make(chan error, numFiles)
	for i := 0; i < numFiles; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rr := newParallelRangeReaderBounded(
				context.Background(),
				mockCl,
				"https://huggingface.co/org/repo/resolve/main/shard.bin",
				"",
				int64(len(payload)),
				perFile,
				64*1024,
				sem,
				nil,
			)
			defer rr.Close()
			got, err := io.ReadAll(rr)
			if err != nil {
				errCh <- err
				return
			}
			if !bytes.Equal(got, payload) {
				errCh <- errors.New("streamed payload mismatch")
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("parallel bounded range reader error: %v", err)
	}
	if p := peak.Load(); p > maxAggregateRangeRequests {
		t.Fatalf("aggregate concurrent range requests %d exceeded cap %d", p, maxAggregateRangeRequests)
	}
}

func TestHFClientCachesDefaultHTTPClient(t *testing.T) {
	c := &Client{BaseURL: DefaultHFBaseURL}
	first := c.httpClient()
	if first == nil {
		t.Fatal("expected non-nil default HTTP client")
	}
	var wg sync.WaitGroup
	mismatch := atomic.Bool{}
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c.httpClient() != first {
				mismatch.Store(true)
			}
		}()
	}
	wg.Wait()
	if mismatch.Load() {
		t.Fatal("httpClient() allocated multiple *http.Client instances instead of caching via sync.Once")
	}
}

func TestParallelRangeReaderRefreshesExpiredPresignedURLOn400And410(t *testing.T) {
	payload := make([]byte, 256*1024) // 256 KiB -> 8 chunks of 32 KiB
	for i := range payload {
		payload[i] = byte((i*17 + 11) % 253)
	}

	for _, expStatus := range []int{http.StatusBadRequest, http.StatusGone} {
		t.Run(fmt.Sprintf("HTTP_%d", expStatus), func(t *testing.T) {
			var originHits atomic.Int32
			var cdnHits atomic.Int32
			var expiredOnce atomic.Bool

			client := &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					switch req.URL.Host {
					case "huggingface.co":
						n := originHits.Add(1)
						if req.Header.Get("Authorization") != "Bearer tok-400-410" {
							t.Errorf("expected Authorization header on origin host, got %q", req.Header.Get("Authorization"))
						}
						resp := &http.Response{
							StatusCode: http.StatusFound,
							Header:     make(http.Header),
							Body:       io.NopCloser(strings.NewReader("")),
							Request:    req,
						}
						resp.Header.Set("Location", fmt.Sprintf("https://cdn.hf.co/blob/shard?sig=v%d", n))
						return resp, nil

					case "cdn.hf.co":
						if req.Header.Get("Authorization") != "" {
							t.Errorf("SECURITY: Authorization header leaked to presigned CDN host")
						}
						hits := cdnHits.Add(1)
						// Simulate expired presigned URL returning 400 or 410 mid-stream on v1!
						if req.URL.Query().Get("sig") == "v1" && hits == 3 && expiredOnce.CompareAndSwap(false, true) {
							return &http.Response{
								StatusCode: expStatus,
								Header:     make(http.Header),
								Body:       io.NopCloser(strings.NewReader("presigned URL expired")),
								Request:    req,
							}, nil
						}
						rng := strings.TrimPrefix(req.Header.Get("Range"), "bytes=")
						parts := strings.SplitN(rng, "-", 2)
						start, _ := strconv.Atoi(parts[0])
						end, _ := strconv.Atoi(parts[1])
						hdr := make(http.Header)
						hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
						return &http.Response{
							StatusCode: http.StatusPartialContent,
							Header:     hdr,
							Body:       io.NopCloser(bytes.NewReader(payload[start : end+1])),
							Request:    req,
						}, nil

					default:
						t.Fatalf("unexpected host %s", req.URL.Host)
						return nil, nil
					}
				}),
			}

			rr := newParallelRangeReader(
				context.Background(),
				client,
				"https://huggingface.co/org/repo/resolve/main/model.safetensors",
				"tok-400-410",
				int64(len(payload)),
				2,
				32*1024,
				nil,
			)
			defer rr.Close()

			got, err := io.ReadAll(rr)
			if err != nil {
				t.Fatalf("ReadAll failed on presigned CDN HTTP %d expiry: %v", expStatus, err)
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("streamed bytes mismatch after HTTP %d refresh: got %d bytes want %d", expStatus, len(got), len(payload))
			}
			if oh := originHits.Load(); oh != 2 {
				t.Fatalf("expected 2 origin redirect resolutions (initial + refresh after HTTP %d), got %d", expStatus, oh)
			}
			if !expiredOnce.Load() {
				t.Fatalf("test setup error: simulated HTTP %d expiry never triggered", expStatus)
			}

			// Verify non-redirected origin returning 400/410 STILL fails fast (no retry storm!).
			var directHits atomic.Int32
			directClient := &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if req.Header.Get("Range") != "bytes=0-0" {
						directHits.Add(1)
					}
					return &http.Response{
						StatusCode: expStatus,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader("permanent client error")),
						Request:    req,
					}, nil
				}),
			}
			rrDirect := newParallelRangeReader(
				context.Background(),
				directClient,
				"https://huggingface.co/org/repo/resolve/main/missing.safetensors",
				"",
				32*1024,
				1,
				32*1024,
				nil,
			)
			_, derr := io.ReadAll(rrDirect)
			_ = rrDirect.Close()
			if derr == nil {
				t.Fatalf("expected error for direct origin HTTP %d", expStatus)
			}
			if dh := directHits.Load(); dh != 1 {
				t.Fatalf("expected direct origin HTTP %d to fail fast in 1 range attempt, got %d", expStatus, dh)
			}
		})
	}
}
