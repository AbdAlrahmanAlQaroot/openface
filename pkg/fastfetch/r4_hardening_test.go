package fastfetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFastFetchRedactsPresignedCDNURLInChunkErrors(t *testing.T) {
	const totalSz = 512 * 1024
	const presignedSecret = "X-Amz-Signature=SUPER_SECRET_PRESIGNED_SIG_999"

	for _, mode := range []string{"http500", "bad_content_range"} {
		t.Run(mode, func(t *testing.T) {
			client := &http.Client{
				Transport: stubRT(func(r *http.Request) (*http.Response, error) {
					switch r.URL.Host {
					case "mirror.example":
						rec := httptest.NewRecorder()
						rec.Header().Set("Location", "https://cdn.example/blob/model.bin?"+presignedSecret)
						rec.WriteHeader(http.StatusFound)
						res := rec.Result()
						res.Request = r
						return res, nil
					case "cdn.example":
						if r.Method == http.MethodHead {
							h := make(http.Header)
							h.Set("Content-Length", strconv.Itoa(totalSz))
							h.Set("Accept-Ranges", "bytes")
							return &http.Response{
								StatusCode:    http.StatusOK,
								Header:        h,
								ContentLength: totalSz,
								Body:          io.NopCloser(strings.NewReader("")),
								Request:       r,
							}, nil
						}
						if mode == "http500" {
							return &http.Response{
								StatusCode: http.StatusInternalServerError,
								Header:     make(http.Header),
								Body:       io.NopCloser(strings.NewReader("err")),
								Request:    r,
							}, nil
						}
						h := make(http.Header)
						h.Set("Content-Range", "bytes 0-5/524288")
						return &http.Response{
							StatusCode: http.StatusPartialContent,
							Header:     h,
							Body:       io.NopCloser(strings.NewReader("123456")),
							Request:    r,
						}, nil
					default:
						return nil, fmt.Errorf("unexpected host %s", r.URL.Host)
					}
				}),
			}

			_, err := Download(context.Background(), Options{
				URLs:           []string{"https://mirror.example/model.bin?orig_token=ORIG_SECRET_123"},
				DestPath:       filepath.Join(t.TempDir(), "model.bin"),
				Concurrency:    2,
				ChunkSize:      256 * 1024,
				RangeThreshold: 256 * 1024,
				MaxRetries:     1,
				HTTPClient:     client,
			})
			if err == nil {
				t.Fatalf("expected error for %s", mode)
			}
			if strings.Contains(err.Error(), presignedSecret) || strings.Contains(err.Error(), "ORIG_SECRET_123") || strings.Contains(err.Error(), "cdn.example") {
				t.Fatalf("SECURITY: chunk error leaked presigned CDN URL or query secret: %v", err)
			}
		})
	}
}

func TestIsConfiguredEnvProxyAddrExactHostPort(t *testing.T) {
	// Clear lowercase vars BEFORE setting uppercase ones (Windows env vars are case-insensitive).
	t.Setenv("http_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("all_proxy", "")
	t.Setenv("no_proxy", "")
	t.Setenv("ALL_PROXY", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("HTTP_PROXY", "socks5h://127.0.0.1:9050")
	t.Setenv("HTTPS_PROXY", "http://10.0.0.2")

	if !isConfiguredEnvProxyAddr("127.0.0.1:9050") {
		t.Fatal("expected exact configured proxy host:port 127.0.0.1:9050 to be allowed")
	}
	if !isConfiguredEnvProxyAddr("10.0.0.2:80") {
		t.Fatal("expected default port 80 for http://10.0.0.2 proxy to be allowed")
	}
	for _, blockedAddr := range []string{"127.0.0.1:6379", "127.0.0.1:8080", "10.0.0.2:443", "10.0.0.2:6379", "127.0.0.1"} {
		if isConfiguredEnvProxyAddr(blockedAddr) {
			t.Errorf("SECURITY: isConfiguredEnvProxyAddr(%q) allowed unrelated port/addr on proxy host", blockedAddr)
		}
	}
}

func TestCachedRedirectInvalidatedOn416BadContentRangeAndUnexpected200(t *testing.T) {
	payload := make([]byte, 512*1024) // 2 chunks of 256 KiB
	for i := range payload {
		payload[i] = byte((i*19 + 3) & 0xff)
	}
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])

	for _, mode := range []string{"416", "bad_content_range", "unexpected_200"} {
		t.Run(mode, func(t *testing.T) {
			var originGetHits atomic.Int32
			tr := stubRT(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Host {
				case "origin.example":
					rec := httptest.NewRecorder()
					if r.Method == http.MethodHead {
						rec.Header().Set("Location", "https://cdn.example/v1/model.bin")
						rec.WriteHeader(http.StatusFound)
						res := rec.Result()
						res.Request = r
						return res, nil
					}
					originGetHits.Add(1)
					rec.Header().Set("Location", "https://cdn.example/v2/model.bin")
					rec.WriteHeader(http.StatusFound)
					res := rec.Result()
					res.Request = r
					return res, nil
				case "cdn.example":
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
					rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
					parts := strings.Split(rng, "-")
					start, _ := strconv.Atoi(parts[0])
					end, _ := strconv.Atoi(parts[1])
					if strings.HasPrefix(r.URL.Path, "/v1/") {
						switch mode {
						case "416":
							return &http.Response{
								StatusCode: http.StatusRequestedRangeNotSatisfiable,
								Header:     make(http.Header),
								Body:       io.NopCloser(strings.NewReader("")),
								Request:    r,
							}, nil
						case "bad_content_range":
							h := make(http.Header)
							h.Set("Content-Range", "bytes 0-1/524288")
							return &http.Response{
								StatusCode: http.StatusPartialContent,
								Header:     h,
								Body:       io.NopCloser(strings.NewReader("xx")),
								Request:    r,
							}, nil
						case "unexpected_200":
							if start > 0 {
								return &http.Response{
									StatusCode: http.StatusOK,
									Header:     make(http.Header),
									Body:       io.NopCloser(bytes.NewReader(payload)),
									Request:    r,
								}, nil
							}
						}
					}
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

			res, err := Download(context.Background(), Options{
				URLs:           []string{"https://origin.example/model.bin"},
				DestPath:       filepath.Join(t.TempDir(), "model.bin"),
				ExpectedSHA256: wantHex,
				Concurrency:    2,
				ChunkSize:      256 * 1024,
				RangeThreshold: 256 * 1024,
				MaxRetries:     1, // Must recover within the SAME attempt via cached-redirect invalidation!
				HTTPClient:     &http.Client{Transport: tr},
			})
			if err != nil {
				t.Fatalf("expected cached redirect invalidation on %s to recover immediately, got %v", mode, err)
			}
			if res.SHA256Hex != wantHex || originGetHits.Load() < 1 {
				t.Fatalf("unexpected recovery result: sha=%s originGetHits=%d", res.SHA256Hex, originGetHits.Load())
			}
		})
	}
}

func TestTransientRenameCommitFailurePreservesPartMeta(t *testing.T) {
	const chunkSz = 256 * 1024
	payload := bytes.Repeat([]byte("M"), chunkSz*4) // 4 chunks so meta persists during download!
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	client := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodHead {
				h := make(http.Header)
				h.Set("Content-Length", strconv.Itoa(len(payload)))
				h.Set("Accept-Ranges", "bytes")
				return &http.Response{StatusCode: http.StatusOK, Header: h, ContentLength: int64(len(payload)), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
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

	dir := t.TempDir()
	// Make DestPath a non-empty directory so os.Rename(partPath, destPath) fails cleanly!
	destPath := filepath.Join(dir, "blocked-dest.gguf")
	if err := os.MkdirAll(destPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destPath, "occupier"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/model.gguf"},
		DestPath:       destPath,
		ExpectedSHA256: wantSHA,
		Concurrency:    2,
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		HTTPClient:     client,
	})
	if err == nil {
		t.Fatal("expected os.Rename onto non-empty directory to fail")
	}
	if _, statErr := os.Stat(destPath + ".part.meta"); statErr != nil {
		t.Fatalf("expected transient os.Rename failure to PRESERVE .part.meta resume state, got statErr=%v", statErr)
	}
	if _, statErr := os.Stat(destPath + ".part"); statErr != nil {
		t.Fatalf("expected transient os.Rename failure to PRESERVE .part file, got statErr=%v", statErr)
	}
}
