package fastfetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
			h206 := make(http.Header)
			h206.Set("Content-Range", "bytes "+parts[0]+"-"+parts[1]+"/4194304")
			return &http.Response{
				StatusCode:    http.StatusPartialContent,
				Header:        h206,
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

func TestFastFetchZeroSizeBypassBlockedEvenWhenHeadLies(t *testing.T) {
	// Hostile mirror advertises HEAD 200 Content-Length: 10 MiB + Accept-Ranges: bytes
	// for a genuine 0-byte manifest entry (HasExpectedSize=true, ExpectedSize=0).
	// FastFetch MUST NOT enter downloadParallelRanges and MUST reject the non-empty stream!
	var rangeReqSeen atomic.Bool
	client := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Range") != "" {
				rangeReqSeen.Store(true)
			}
			if r.Method == http.MethodHead {
				h := make(http.Header)
				h.Set("Content-Length", "10485760")
				h.Set("Accept-Ranges", "bytes")
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        h,
					ContentLength: 10485760,
					Body:          io.NopCloser(strings.NewReader("")),
					Request:       r,
				}, nil
			}
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        make(http.Header),
				ContentLength: 16,
				Body:          io.NopCloser(strings.NewReader("unexpected-bytes")),
				Request:       r,
			}, nil
		}),
	}
	dest := filepath.Join(t.TempDir(), "empty.txt")
	_, err := Download(context.Background(), Options{
		URLs:            []string{"https://evil.example/empty.txt"},
		DestPath:        dest,
		ExpectedSize:    0,
		HasExpectedSize: true,
		Concurrency:     4,
		ChunkSize:       64 * 1024,
		RangeThreshold:  64 * 1024,
		HTTPClient:      client,
	})
	if err == nil {
		t.Fatal("SECURITY: 0-byte HasExpectedSize download must reject non-empty mirror")
	}
	if rangeReqSeen.Load() {
		t.Fatal("SECURITY: 0-byte HasExpectedSize download must never enter downloadParallelRanges")
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatal("failed 0-byte download must never create DestPath")
	}

	// Genuine 0-byte file with HasExpectedSize=true, ExpectedSize=0 succeeds cleanly.
	emptySum := sha256.Sum256(nil)
	okClient := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			h := make(http.Header)
			h.Set("Content-Length", "0")
			h.Set("Accept-Ranges", "bytes")
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        h,
				ContentLength: 0,
				Body:          io.NopCloser(strings.NewReader("")),
				Request:       r,
			}, nil
		}),
	}
	res, err := Download(context.Background(), Options{
		URLs:            []string{"https://mirror.example/empty.txt"},
		DestPath:        dest,
		ExpectedSize:    0,
		HasExpectedSize: true,
		ExpectedSHA256:  hex.EncodeToString(emptySum[:]),
		Concurrency:     4,
		RangeThreshold:  1,
		HTTPClient:      okClient,
	})
	if err != nil || res.BytesWritten != 0 {
		t.Fatalf("expected genuine 0-byte file to succeed, got res=%+v err=%v", res, err)
	}
}

func TestFastFetchExcludesNonRangeMirrorsValidatesContentRangeRedirectsAndAuth(t *testing.T) {
	payload := make([]byte, 512*1024) // 2 chunks of 256 KiB
	for i := range payload {
		payload[i] = byte((i*31 + 7) & 0xff)
	}
	wantSum := sha256.Sum256(payload)

	// 1. Mirror1 advertises Accept-Ranges: none, Mirror2 advertises Accept-Ranges: bytes.
	//    downloadParallelRanges MUST exclude Mirror1 (zero Range GETs to Mirror1)!
	var nonRangeMirrorGets atomic.Int32
	client := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodHead {
				h := make(http.Header)
				h.Set("Content-Length", strconv.Itoa(len(payload)))
				if r.URL.Host == "range.example" {
					h.Set("Accept-Ranges", "bytes")
				} else {
					h.Set("Accept-Ranges", "none")
				}
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        h,
					ContentLength: int64(len(payload)),
					Body:          io.NopCloser(strings.NewReader("")),
					Request:       r,
				}, nil
			}
			if r.URL.Host == "norange.example" {
				nonRangeMirrorGets.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(bytes.NewReader(payload)),
					Request:    r,
				}, nil
			}
			rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
			parts := strings.Split(rng, "-")
			start, _ := strconv.Atoi(parts[0])
			end, _ := strconv.Atoi(parts[1])
			h := make(http.Header)
			h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			return &http.Response{
				StatusCode:    http.StatusPartialContent,
				Header:        h,
				ContentLength: int64(end - start + 1),
				Body:          io.NopCloser(bytes.NewReader(payload[start : end+1])),
				Request:       r,
			}, nil
		}),
	}
	res, err := Download(context.Background(), Options{
		URLs: []string{
			"https://norange.example/file.bin",
			"https://range.example/file.bin",
		},
		DestPath:       filepath.Join(t.TempDir(), "range-only.bin"),
		ExpectedSHA256: hex.EncodeToString(wantSum[:]),
		Concurrency:    2,
		ChunkSize:      256 * 1024,
		RangeThreshold: 256 * 1024,
		HTTPClient:     client,
	})
	if err != nil || res.ParallelChunks != 2 {
		t.Fatalf("expected 2 parallel chunks from range mirror, got res=%+v err=%v", res, err)
	}
	if nonRangeMirrorGets.Load() != 0 {
		t.Fatalf("non-range mirror received %d Range GETs (should be excluded)", nonRangeMirrorGets.Load())
	}

	// 2. HTTP 206 with mismatched Content-Range MUST be rejected!
	badCRClient := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodHead {
				h := make(http.Header)
				h.Set("Content-Length", strconv.Itoa(len(payload)))
				h.Set("Accept-Ranges", "bytes")
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        h,
					ContentLength: int64(len(payload)),
					Body:          io.NopCloser(strings.NewReader("")),
					Request:       r,
				}, nil
			}
			h := make(http.Header)
			h.Set("Content-Range", "bytes 0-100/524288") // wrong range!
			return &http.Response{
				StatusCode:    http.StatusPartialContent,
				Header:        h,
				ContentLength: 256 * 1024,
				Body:          io.NopCloser(bytes.NewReader(payload[:256*1024])),
				Request:       r,
			}, nil
		}),
	}
	if _, err := Download(context.Background(), Options{
		URLs:           []string{"https://badcr.example/file.bin"},
		DestPath:       filepath.Join(t.TempDir(), "badcr.bin"),
		Concurrency:    2,
		ChunkSize:      256 * 1024,
		RangeThreshold: 256 * 1024,
		MaxRetries:     1,
		HTTPClient:     badCRClient,
	}); err == nil || !strings.Contains(err.Error(), "Content-Range") {
		t.Fatalf("expected Content-Range rejection error, got %v", err)
	}

	// 3. Cached presigned redirect invalidated on network error and 503/404, falling back to origURL,
	//    AND third-party mirror redirecting to huggingface.co NEVER attaches HF_TOKEN!
	for _, failMode := range []string{"neterr", "404", "503"} {
		t.Run("invalidate_"+failMode, func(t *testing.T) {
			var authSeenOnHF atomic.Bool
			var originGetHits atomic.Int32
			tr := stubRT(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "huggingface.co" && r.Header.Get("Authorization") != "" {
					authSeenOnHF.Store(true)
				}
				switch r.URL.Host {
				case "thirdparty.example":
					rec := httptest.NewRecorder()
					if r.Method == http.MethodHead {
						rec.Header().Set("Location", "https://huggingface.co/redirected/v1")
						rec.WriteHeader(http.StatusFound)
						res := rec.Result()
						res.Request = r
						return res, nil
					}
					originGetHits.Add(1)
					rec.Header().Set("Location", "https://huggingface.co/redirected/v2")
					rec.WriteHeader(http.StatusFound)
					res := rec.Result()
					res.Request = r
					return res, nil
				case "huggingface.co":
					if r.Method == http.MethodHead {
						h := make(http.Header)
						h.Set("Content-Length", strconv.Itoa(len(payload)))
						h.Set("Accept-Ranges", "bytes")
						return &http.Response{
							StatusCode:    http.StatusOK,
							Header:        h,
							ContentLength: int64(len(payload)),
							Body:          io.NopCloser(strings.NewReader("")),
							Request:       r,
						}, nil
					}
					if strings.HasSuffix(r.URL.Path, "/v1") {
						switch failMode {
						case "neterr":
							return nil, errors.New("simulated CDN reset")
						case "404":
							return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
						case "503":
							return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
						}
					}
					rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
					parts := strings.Split(rng, "-")
					start, _ := strconv.Atoi(parts[0])
					end, _ := strconv.Atoi(parts[1])
					h := make(http.Header)
					h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
					return &http.Response{
						StatusCode:    http.StatusPartialContent,
						Header:        h,
						ContentLength: int64(end - start + 1),
						Body:          io.NopCloser(bytes.NewReader(payload[start : end+1])),
						Request:       r,
					}, nil
				default:
					return nil, fmt.Errorf("unexpected host %s", r.URL.Host)
				}
			})
			dest := filepath.Join(t.TempDir(), "redir.bin")
			_, err := Download(context.Background(), Options{
				URLs:           []string{"https://thirdparty.example/file.bin"},
				DestPath:       dest,
				ExpectedSHA256: hex.EncodeToString(wantSum[:]),
				AuthToken:      "hf_secret_do_not_leak",
				Concurrency:    2,
				ChunkSize:      256 * 1024,
				RangeThreshold: 256 * 1024,
				HTTPClient:     &http.Client{Transport: tr},
			})
			if err != nil {
				t.Fatalf("expected fallback from %s to succeed, got %v", failMode, err)
			}
			if originGetHits.Load() < 1 {
				t.Fatalf("expected fallback to re-resolve origURL after %s", failMode)
			}
			if authSeenOnHF.Load() {
				t.Fatal("SECURITY: HF_TOKEN must NEVER be attached when mirror.origURL is a third-party mirror redirecting to huggingface.co!")
			}
		})
	}

	// 4. backoffSleep handles extreme attempt values safely without shift overflow.
	ctxDone, cancel := context.WithCancel(context.Background())
	cancel()
	backoffSleep(ctxDone, -5)
	backoffSleep(ctxDone, 64)
	backoffSleep(ctxDone, 1000)

	// 5. Concurrent parallel worker errors + cancellation under -race (verifies firstErr has zero data race).
	for iter := 0; iter < 5; iter++ {
		var reqNum atomic.Int32
		raceClient := &http.Client{
			Transport: stubRT(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodHead {
					h := make(http.Header)
					h.Set("Content-Length", strconv.Itoa(len(payload)))
					h.Set("Accept-Ranges", "bytes")
					return &http.Response{
						StatusCode:    http.StatusOK,
						Header:        h,
						ContentLength: int64(len(payload)),
						Body:          io.NopCloser(strings.NewReader("")),
						Request:       r,
					}, nil
				}
				if reqNum.Add(1) == 1 {
					rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
					parts := strings.Split(rng, "-")
					start, _ := strconv.Atoi(parts[0])
					end, _ := strconv.Atoi(parts[1])
					h := make(http.Header)
					h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
					return &http.Response{
						StatusCode:    http.StatusPartialContent,
						Header:        h,
						ContentLength: int64(end - start + 1),
						Body:          io.NopCloser(bytes.NewReader(payload[start : end+1])),
						Request:       r,
					}, nil
				}
				return nil, errors.New("simulated concurrent chunk failure")
			}),
		}
		_, err := Download(context.Background(), Options{
			URLs:           []string{"https://race.example/file.bin"},
			DestPath:       filepath.Join(t.TempDir(), fmt.Sprintf("race-%d.bin", iter)),
			Concurrency:    4,
			ChunkSize:      64 * 1024,
			RangeThreshold: 64 * 1024,
			MaxRetries:     1,
			HTTPClient:     raceClient,
		})
		if err == nil {
			t.Fatal("expected error from failing parallel chunk")
		}
	}
}

func TestFastFetchProbePrefersRangeWithContentLengthOverFasterRangeOnly(t *testing.T) {
	const totalSz = 256 * 1024
	payload := bytes.Repeat([]byte("Z"), totalSz)
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])

	const (
		fastNoCLURL = "https://fast-nocl.example/model.bin"
		slowCLURL   = "https://slow-with-cl.example/model.bin"
	)

	client := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodHead {
				h := make(http.Header)
				h.Set("Accept-Ranges", "bytes")
				if r.URL.Host == "fast-nocl.example" {
					// Fast mirror: 0ms latency, Accept-Ranges: bytes, NO Content-Length!
					return &http.Response{
						StatusCode:    http.StatusOK,
						Header:        h,
						ContentLength: -1,
						Body:          io.NopCloser(strings.NewReader("")),
						Request:       r,
					}, nil
				}
				// Slower mirror: 25ms latency, Accept-Ranges: bytes AND Content-Length!
				time.Sleep(25 * time.Millisecond)
				h.Set("Content-Length", strconv.Itoa(totalSz))
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        h,
					ContentLength: totalSz,
					Body:          io.NopCloser(strings.NewReader("")),
					Request:       r,
				}, nil
			}
			rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
			parts := strings.Split(rng, "-")
			if len(parts) != 2 {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        make(http.Header),
					ContentLength: totalSz,
					Body:          io.NopCloser(bytes.NewReader(payload)),
					Request:       r,
				}, nil
			}
			start, _ := strconv.Atoi(parts[0])
			end, _ := strconv.Atoi(parts[1])
			h := make(http.Header)
			h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, totalSz))
			return &http.Response{
				StatusCode:    http.StatusPartialContent,
				Header:        h,
				ContentLength: int64(end - start + 1),
				Body:          io.NopCloser(bytes.NewReader(payload[start : end+1])),
				Request:       r,
			}, nil
		}),
	}

	dest := filepath.Join(t.TempDir(), "model.bin")
	res, err := Download(context.Background(), Options{
		URLs:           []string{fastNoCLURL, slowCLURL},
		DestPath:       dest,
		ExpectedSHA256: wantHex,
		Concurrency:    4,
		ChunkSize:      64 * 1024,
		RangeThreshold: 128 * 1024,
		HTTPClient:     client,
	})
	if err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	if res.ParallelChunks != 4 {
		t.Fatalf("expected 4 parallel chunks (faster Content-Length-less mirror must not disable parallel range downloads), got %d", res.ParallelChunks)
	}
	if res.MirrorUsed != slowCLURL {
		t.Fatalf("expected best probe to select %s (has Content-Length), got %s", slowCLURL, res.MirrorUsed)
	}
	if res.BytesWritten != totalSz || res.SHA256Hex != wantHex {
		t.Fatalf("unexpected download result: %+v", res)
	}
}
