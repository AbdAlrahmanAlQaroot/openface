package hfclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/fastfetch"
)

func TestHFClientRedactsPresignedURLsAndCredentialsInErrors(t *testing.T) {
	origBackoff := rangeRetryBackoff
	rangeRetryBackoff = func(int, string) time.Duration { return time.Millisecond }
	defer func() { rangeRetryBackoff = origBackoff }()

	const (
		secretSig   = "SECRET_AMZ_SIG_999"
		secretTok   = "SECRET_AMZ_TOK_888"
		secretUser  = "SECRET_USER_111"
		secretPass  = "SECRET_PASS_222"
		presignedQS = "X-Amz-Signature=" + secretSig + "&X-Amz-Security-Token=" + secretTok
	)
	assertNoSecrets := func(t *testing.T, label string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected error, got nil", label)
		}
		msg := err.Error()
		for _, sec := range []string{secretSig, secretTok, secretUser, secretPass} {
			if strings.Contains(msg, sec) {
				t.Fatalf("SECURITY: %s leaked secret %q in error: %s", label, sec, msg)
			}
		}
	}

	// 1. parallelRangeReader.resolveDirectURL probe non-200 error redacts presigned URL.
	probeClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "huggingface.co" {
				hdr := make(http.Header)
				hdr.Set("Location", "https://"+secretUser+":"+secretPass+"@cdn.hf.co/blob/weights.bin?"+presignedQS)
				return &http.Response{StatusCode: http.StatusFound, Header: hdr, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			}
			return &http.Response{StatusCode: http.StatusForbidden, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("denied")), Request: req}, nil
		}),
	}
	rrProbe := &parallelRangeReader{
		client:   probeClient,
		origURL:  "https://huggingface.co/org/repo/resolve/main/weights.bin",
		origHost: "huggingface.co",
	}
	_, err := rrProbe.resolveDirectURL(context.Background())
	assertNoSecrets(t, "resolveDirectURL probe 403", err)

	// 2. parallelRangeReader.fetchRange Do error redacts presigned CDN URL in *url.Error.
	doErrClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "huggingface.co" {
				hdr := make(http.Header)
				hdr.Set("Location", "https://"+secretUser+":"+secretPass+"@cdn.hf.co/blob/shard.bin?"+presignedQS)
				return &http.Response{StatusCode: http.StatusFound, Header: hdr, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			}
			if req.Header.Get("Range") == "bytes=0-0" {
				hdr := make(http.Header)
				hdr.Set("Content-Range", "bytes 0-0/65536")
				return &http.Response{StatusCode: http.StatusPartialContent, Header: hdr, Body: io.NopCloser(strings.NewReader("A")), Request: req}, nil
			}
			return nil, errors.New("dial tcp reset")
		}),
	}
	rrDo := newParallelRangeReader(context.Background(), doErrClient, "https://huggingface.co/org/repo/resolve/main/shard.bin", "", 65536, 1, 32768, nil)
	_, err = io.ReadAll(rrDo)
	_ = rrDo.Close()
	assertNoSecrets(t, "fetchRange Do error", err)

	// 3. parallelRangeReader.fetchRange 403 auth denied error redacts origURL userinfo/query.
	deniedClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusForbidden, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("gated")), Request: req}, nil
		}),
	}
	secretOrigURL := "https://" + secretUser + ":" + secretPass + "@huggingface.co/org/repo/resolve/main/shard.bin?" + presignedQS
	rrDenied := newParallelRangeReader(context.Background(), deniedClient, secretOrigURL, "", 65536, 1, 32768, nil)
	_, err = io.ReadAll(rrDenied)
	_ = rrDenied.Close()
	assertNoSecrets(t, "fetchRange 403 auth denied", err)

	// 4. Client.FetchRepoMeta, FetchRepoTreePrefix, OpenFileStream, and doWithRetry redact URLs & *url.Error.
	credBase := "https://" + secretUser + ":" + secretPass + "@hf.mock"
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusServiceUnavailable} {
		c := &Client{
			BaseURL: credBase,
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("err")), Request: req}, nil
				}),
			},
		}
		_, err = c.FetchRepoMeta(context.Background(), "model", "org/repo")
		assertNoSecrets(t, fmt.Sprintf("FetchRepoMeta HTTP %d", status), err)
		_, err = c.FetchRepoTreePrefix(context.Background(), "model", "org/repo", "main", "")
		assertNoSecrets(t, fmt.Sprintf("FetchRepoTreePrefix HTTP %d", status), err)
		_, err = c.OpenFileStream(context.Background(), "model", "org/repo", "main", "config.json", 128, nil)
		assertNoSecrets(t, fmt.Sprintf("OpenFileStream HTTP %d", status), err)
	}

	// Transport error after redirect to presigned URL in doWithRetry.
	redirErrClient := &Client{
		BaseURL: "https://hf.mock",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host == "hf.mock" {
					hdr := make(http.Header)
					hdr.Set("Location", "https://cdn.hf.co/file?"+presignedQS)
					return &http.Response{StatusCode: http.StatusFound, Header: hdr, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
				}
				return nil, errors.New("cdn unreachable")
			}),
		},
	}
	_, err = redirErrClient.OpenFileStream(context.Background(), "model", "org/repo", "main", "config.json", 128, nil)
	assertNoSecrets(t, "doWithRetry redirected presigned transport error", err)
}

func TestHFClientValidatesRepoTypeAcrossAllEntrypoints(t *testing.T) {
	var hits atomic.Int32
	c := &Client{
		BaseURL: "https://hf.mock",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				hits.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{}`)),
					Request:    req,
				}, nil
			}),
		},
	}

	badTypes := []string{
		"../../evil",
		"DATASET",
		"MODEL",
		"Model",
		"model\nFAKE",
		"dataset\r\n",
		" model",
		"model ",
		"spaces",
		"model/evil",
		"dataset?x=1",
		"model\x00",
	}
	for _, bad := range badTypes {
		if _, err := c.FetchRepoMeta(context.Background(), bad, "org/repo"); err == nil {
			t.Errorf("SECURITY: FetchRepoMeta accepted invalid repo_type %q", bad)
		}
		if _, err := c.FetchRepoTreePrefix(context.Background(), bad, "org/repo", "main", ""); err == nil {
			t.Errorf("SECURITY: FetchRepoTreePrefix accepted invalid repo_type %q", bad)
		}
		if _, err := c.OpenFileStream(context.Background(), bad, "org/repo", "main", "config.json", 10, nil); err == nil {
			t.Errorf("SECURITY: OpenFileStream accepted invalid repo_type %q", bad)
		}
		if _, err := c.StreamIndexPartitions(context.Background(), IndexOptions{RepoType: bad, RepoID: "org/repo"}); err == nil {
			t.Errorf("SECURITY: StreamIndexPartitions accepted invalid repo_type %q", bad)
		}
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("SECURITY: invalid repo_type triggered %d upstream HTTP request(s)", got)
	}

	for _, good := range []string{"", "model", "dataset"} {
		norm, err := validateRepoType(good)
		if err != nil {
			t.Errorf("validateRepoType(%q) unexpected error: %v", good, err)
		}
		if good == "" && norm != "model" {
			t.Errorf("validateRepoType(\"\") = %q, want \"model\"", norm)
		}
	}
}

func TestHFClientRejectsMaxInt64SizesWithoutOverflowOrPanic(t *testing.T) {
	rev := strings.Repeat("d", 40)
	var downloadHits atomic.Int32
	c := &Client{
		BaseURL: "https://hf.mock",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch {
				case req.URL.Path == "/api/models/org/giant":
					b, _ := json.Marshal(RepoMeta{ID: "org/giant", SHA: rev})
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(b)), Request: req}, nil
				case strings.HasPrefix(req.URL.Path, "/api/models/org/giant/tree/"):
					b, _ := json.Marshal([]TreeEntry{{Type: "file", Path: "giant.bin", Size: math.MaxInt64}})
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(b)), Request: req}, nil
				default:
					downloadHits.Add(1)
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
				}
			}),
		},
	}

	// 1. StreamIndexPartitions with single math.MaxInt64 file and MaxTotalSize: 0 returns clean error, zero panic!
	if _, err := c.StreamIndexPartitions(context.Background(), IndexOptions{
		RepoType:     "model",
		RepoID:       "org/giant",
		MaxTotalSize: 0,
	}); err == nil || !strings.Contains(err.Error(), "safety bound") {
		t.Fatalf("SECURITY: expected safety bound error for math.MaxInt64 entry, got %v", err)
	}
	if downloadHits.Load() != 0 {
		t.Fatalf("SECURITY: oversized tree entry triggered %d file download(s)", downloadHits.Load())
	}

	// 2. OpenFileStream with math.MaxInt64 or negative size returns clean error, zero panic!
	if _, err := c.OpenFileStream(context.Background(), "model", "org/giant", rev, "giant.bin", math.MaxInt64, nil); err == nil {
		t.Fatal("SECURITY: OpenFileStream accepted math.MaxInt64 size")
	}
	if _, err := c.OpenFileStream(context.Background(), "model", "org/giant", rev, "giant.bin", -1, nil); err == nil {
		t.Fatal("SECURITY: OpenFileStream accepted negative size")
	}
	if downloadHits.Load() != 0 {
		t.Fatalf("SECURITY: invalid OpenFileStream sizes triggered %d download(s)", downloadHits.Load())
	}

	// 3. Direct newParallelRangeReaderBounded with totalSize <= 0 or math.MaxInt64 never overflows or panics!
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	noopClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, context.Canceled
		}),
	}
	rrZero := newParallelRangeReaderBounded(cancelCtx, noopClient, "https://hf.mock/f", "", 0, 4, prefetchChunkSize, nil, nil)
	if n, err := rrZero.Read(make([]byte, 8)); n != 0 || err != io.EOF {
		t.Fatalf("expected (0, io.EOF) for totalSize=0, got (%d, %v)", n, err)
	}
	_ = rrZero.Close()

	rrNeg := newParallelRangeReaderBounded(cancelCtx, noopClient, "https://hf.mock/f", "", -100, 4, prefetchChunkSize, nil, nil)
	if _, err := rrNeg.Read(make([]byte, 8)); err == nil {
		t.Fatal("expected error for negative totalSize")
	}
	_ = rrNeg.Close()

	rrHuge := newParallelRangeReaderBounded(cancelCtx, noopClient, "https://hf.mock/f", "", math.MaxInt64, 4, prefetchChunkSize, nil, nil)
	if rrHuge.numChunks <= 0 || rrHuge.workers < 1 || rrHuge.workers > 4 {
		t.Fatalf("overflowed numChunks=%d or invalid workers=%d for math.MaxInt64", rrHuge.numChunks, rrHuge.workers)
	}
	_ = rrHuge.Close()
}

type hfTarpitBody struct {
	ctx    context.Context
	prefix []byte
	sent   bool
}

func (b *hfTarpitBody) Read(p []byte) (int, error) {
	if !b.sent && len(b.prefix) > 0 {
		b.sent = true
		return copy(p, b.prefix), nil
	}
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *hfTarpitBody) Close() error { return nil }

func TestHFClientIdleWatchdogAbortsTarpittingBodies(t *testing.T) {
	origBackoff := rangeRetryBackoff
	rangeRetryBackoff = func(int, string) time.Duration { return 5 * time.Millisecond }
	defer func() { rangeRetryBackoff = origBackoff }()

	// 1. OpenFileStream small-file body: tarpit sends HTTP 200 + prefix then stalls -> prompt ErrReadIdleTimeout!
	tarpitClient := &Client{
		BaseURL:         "https://hf.mock",
		ReadIdleTimeout: 80 * time.Millisecond,
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        make(http.Header),
					ContentLength: 1024,
					Body:          &hfTarpitBody{ctx: req.Context(), prefix: []byte("head")},
					Request:       req,
				}, nil
			}),
		},
	}
	rc, err := tarpitClient.OpenFileStream(context.Background(), "model", "org/repo", "main", "config.json", 1024, nil)
	if err != nil {
		t.Fatalf("OpenFileStream headers failed: %v", err)
	}
	start := time.Now()
	_, err = io.ReadAll(rc)
	_ = rc.Close()
	if !errors.Is(err, fastfetch.ErrReadIdleTimeout) {
		t.Fatalf("expected ErrReadIdleTimeout for tarpitting small file, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("small-file tarpit abort took too long: %s", time.Since(start))
	}

	// 2. parallelRangeReader.fetchRange: first attempt sends HTTP 206 + prefix then stalls;
	//    watchdog aborts promptly and retry attempt 2 delivers the full chunk cleanly!
	payload := bytes.Repeat([]byte("H"), 64*1024)
	var rangeAttempts atomic.Int32
	rangeClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rng := strings.TrimPrefix(req.Header.Get("Range"), "bytes=")
			if rng == "0-0" {
				hdr := make(http.Header)
				hdr.Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(payload)))
				return &http.Response{StatusCode: http.StatusPartialContent, Header: hdr, Body: io.NopCloser(bytes.NewReader(payload[:1])), Request: req}, nil
			}
			parts := strings.SplitN(rng, "-", 2)
			s, _ := strconv.Atoi(parts[0])
			e, _ := strconv.Atoi(parts[1])
			hdr := make(http.Header)
			hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", s, e, len(payload)))
			if rangeAttempts.Add(1) == 1 {
				return &http.Response{
					StatusCode:    http.StatusPartialContent,
					Header:        hdr,
					ContentLength: int64(e - s + 1),
					Body:          &hfTarpitBody{ctx: req.Context(), prefix: payload[s : s+16]},
					Request:       req,
				}, nil
			}
			return &http.Response{
				StatusCode:    http.StatusPartialContent,
				Header:        hdr,
				ContentLength: int64(e - s + 1),
				Body:          io.NopCloser(bytes.NewReader(payload[s : e+1])),
				Request:       req,
			}, nil
		}),
	}
	start = time.Now()
	rr := newParallelRangeReaderWithTimeout(
		context.Background(),
		rangeClient,
		"https://huggingface.co/org/repo/resolve/main/shard.bin",
		"",
		int64(len(payload)),
		2,
		32*1024,
		nil,
		80*time.Millisecond,
		nil,
	)
	got, err := io.ReadAll(rr)
	_ = rr.Close()
	if err != nil {
		t.Fatalf("parallelRangeReader failed to recover from tarpitting range response: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("payload mismatch after tarpit recovery")
	}
	if time.Since(start) > 2*time.Second || rangeAttempts.Load() < 3 {
		t.Fatalf("unexpected tarpit recovery timing=%s attempts=%d", time.Since(start), rangeAttempts.Load())
	}
}

func TestHFRedirectsBlockTrailingDotAndIPv6ZoneMetadataEvenFromLocalOrigin(t *testing.T) {
	localVia := []*http.Request{{URL: &url.URL{Scheme: "http", Host: "127.0.0.1:8080", Path: "/resolve"}}}
	publicVia := []*http.Request{{URL: &url.URL{Scheme: "https", Host: "huggingface.co", Path: "/resolve"}}}

	blockedTargets := []string{
		"http://169.254.169.254./latest/meta-data/",
		"http://[fe80::1%25eth0]/",
		"http://[fd00:ec2::254%25eth0]/latest/meta-data/",
		"http://[::ffff:169.254.169.254%25eth0]/",
	}
	for _, target := range blockedTargets {
		u, err := url.Parse(target)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", target, err)
		}
		if err := hfCheckRedirect(&http.Request{URL: u, Header: make(http.Header)}, localVia); err == nil {
			t.Errorf("SECURITY: hfCheckRedirect from local origin allowed reserved/metadata URL %q", target)
		}
		if err := hfCheckRedirect(&http.Request{URL: u, Header: make(http.Header)}, publicVia); err == nil {
			t.Errorf("SECURITY: hfCheckRedirect from public origin allowed reserved/metadata URL %q", target)
		}

		// Also verify parallelRangeReader.resolveDirectURL blocks redirect from local origin!
		rr := &parallelRangeReader{
			client: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					hdr := make(http.Header)
					hdr.Set("Location", target)
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     hdr,
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    req,
					}, nil
				}),
			},
			origURL:  "http://127.0.0.1:8080/org/repo/resolve/main/shard.bin",
			origHost: "127.0.0.1:8080",
		}
		if gotURL, err := rr.resolveDirectURL(context.Background()); err == nil {
			t.Errorf("SECURITY: resolveDirectURL from local origin allowed redirect to %q (got %q)", target, gotURL)
		}
	}
}
