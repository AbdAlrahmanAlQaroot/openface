package fastfetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type countingBody struct {
	data      []byte
	off       int
	totalRead *atomic.Int64
}

func (b *countingBody) Read(p []byte) (int, error) {
	if b.off >= len(b.data) {
		return 0, io.EOF
	}
	n := copy(p, b.data[b.off:])
	b.off += n
	b.totalRead.Add(int64(n))
	return n, nil
}

func (b *countingBody) Close() error { return nil }

func TestFastFetchChunk0HTTP200BreaksImmediately(t *testing.T) {
	// Simulate a 4 MiB file where Range: bytes=0-... erroneously gets HTTP 200 with the full 4 MiB body!
	// Chunk 0 (expectedLen=256 KiB) MUST stop reading as soon as 256 KiB are written instead of draining 4 MiB.
	const chunkSz = 256 * 1024
	const totalSz = 4 * 1024 * 1024
	payload := bytes.Repeat([]byte("A"), totalSz)
	wantSum := sha256.Sum256(payload)

	var chunk0BytesRead atomic.Int64
	client := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodHead {
				h := make(http.Header)
				h.Set("Content-Length", "4194304")
				h.Set("Accept-Ranges", "bytes")
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        h,
					ContentLength: totalSz,
					Body:          io.NopCloser(strings.NewReader("")),
					Request:       r,
				}, nil
			}
			rng := r.Header.Get("Range")
			if strings.HasPrefix(rng, "bytes=0-") {
				// Return HTTP 200 with the ENTIRE 4 MiB body!
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        make(http.Header),
					ContentLength: totalSz,
					Body:          &countingBody{data: payload, totalRead: &chunk0BytesRead},
					Request:       r,
				}, nil
			}
			// Serve normal 206 for all other chunks.
			var start, end int64
			_, _ = io.Copy(io.Discard, strings.NewReader(""))
			parts := strings.Split(strings.TrimPrefix(rng, "bytes="), "-")
			if len(parts) == 2 {
				start = parseInt64(parts[0])
				end = parseInt64(parts[1])
			}
			return &http.Response{
				StatusCode:    http.StatusPartialContent,
				Header:        make(http.Header),
				ContentLength: end - start + 1,
				Body:          io.NopCloser(bytes.NewReader(payload[start : end+1])),
				Request:       r,
			}, nil
		}),
	}

	dest := filepath.Join(t.TempDir(), "model.bin")
	res, err := Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/model.bin"},
		DestPath:       dest,
		ExpectedSHA256: hex.EncodeToString(wantSum[:]),
		Concurrency:    4,
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		HTTPClient:     client,
	})
	if err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	if res.BytesWritten != totalSz {
		t.Fatalf("expected %d bytes written, got %d", totalSz, res.BytesWritten)
	}
	// Chunk 0 buffer is 128 KiB, expectedLen is 256 KiB -> must read <= 256 KiB (not 4 MiB!).
	if got := chunk0BytesRead.Load(); got > chunkSz+128*1024 {
		t.Fatalf("HTTP 200 Chunk 0 drained excess body bytes: read=%d (expected <= %d)", got, chunkSz+128*1024)
	}
}

func parseInt64(s string) int64 {
	var v int64
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			v = v*10 + int64(s[i]-'0')
		}
	}
	return v
}

func TestFastFetchSingleStreamOnProgressAndFailFast401_403(t *testing.T) {
	// 1. OnProgress fires during downloadSingleStream.
	body := bytes.Repeat([]byte("Z"), 64*1024)
	wantSum := sha256.Sum256(body)
	client := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.Method == http.MethodHead {
				rec.WriteHeader(http.StatusMethodNotAllowed)
				return rec.Result(), nil
			}
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.Write(body)
			return rec.Result(), nil
		}),
	}
	var progressCalls atomic.Int32
	var lastDone atomic.Int64
	dest := filepath.Join(t.TempDir(), "single.bin")
	_, err := Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/single.bin"},
		DestPath:       dest,
		ExpectedSHA256: hex.EncodeToString(wantSum[:]),
		ExpectedSize:   int64(len(body)),
		HTTPClient:     client,
		OnProgress: func(u ProgressUpdate) {
			progressCalls.Add(1)
			lastDone.Store(u.BytesDone)
		},
	})
	if err != nil {
		t.Fatalf("single-stream Download failed: %v", err)
	}
	if progressCalls.Load() == 0 || lastDone.Load() != int64(len(body)) {
		t.Fatalf("expected OnProgress updates up to %d in downloadSingleStream, got calls=%d lastDone=%d",
			len(body), progressCalls.Load(), lastDone.Load())
	}

	// 2. HTTP 401 and 403 fail fast on parallel range GET without 4x retries.
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		var getHits atomic.Int32
		authClient := &http.Client{
			Transport: stubRT(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodHead {
					h := make(http.Header)
					h.Set("Content-Length", "16384")
					h.Set("Accept-Ranges", "bytes")
					return &http.Response{
						StatusCode:    http.StatusOK,
						Header:        h,
						ContentLength: 16384,
						Body:          io.NopCloser(strings.NewReader("")),
						Request:       r,
					}, nil
				}
				getHits.Add(1)
				return &http.Response{
					StatusCode: code,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("denied")),
					Request:    r,
				}, nil
			}),
		}
		_, err := Download(context.Background(), Options{
			URLs:           []string{"https://huggingface.co/gated/repo/resolve/main/file.bin"},
			DestPath:       filepath.Join(t.TempDir(), "gated.bin"),
			Concurrency:    2,
			ChunkSize:      16384, // 1 chunk so only 1 worker runs
			RangeThreshold: 8192,
			MaxRetries:     4,
			HTTPClient:     authClient,
		})
		if err == nil {
			t.Fatalf("expected HTTP %d failure", code)
		}
		if got := getHits.Load(); got != 1 {
			t.Fatalf("HTTP %d should fail fast in 1 GET attempt (not 4x retries), got %d", code, got)
		}
	}
}

func TestFastFetchBlocksCGNAT(t *testing.T) {
	for _, ip := range []string{"100.64.0.1", "100.127.255.254", "::ffff:100.64.1.2"} {
		if !isBlockedResolvedIP(net.ParseIP(ip), false) {
			t.Fatalf("expected isBlockedResolvedIP to block CGNAT %s", ip)
		}
		if !isLocalOrPrivateHost(ip) {
			t.Fatalf("expected isLocalOrPrivateHost to identify CGNAT %s", ip)
		}
	}
	for _, ip := range []string{"100.63.255.254", "100.128.0.1"} {
		if isBlockedResolvedIP(net.ParseIP(ip), false) {
			t.Fatalf("expected public IP %s allowed", ip)
		}
	}
}
