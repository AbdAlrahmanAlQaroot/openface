package fastfetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestParallelMultiRangeDownloadWithMirrorFailover(t *testing.T) {
	// Create a 3.5 MiB deterministic payload and test 8-worker parallel range fetching
	// across two mirrors where mirror 1 intermittently fails (HTTP 503).
	payload := make([]byte, 3*1024*1024+512*1024)
	for i := range payload {
		payload[i] = byte((i*73 + 19) & 0xff)
	}
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	var rangeCalls atomic.Int32
	var mirror1Fails atomic.Int32

	mockTransport := rtFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		if r.Method == http.MethodHead {
			rec.Header().Set("Accept-Ranges", "bytes")
			rec.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			rec.WriteHeader(http.StatusOK)
			return rec.Result(), nil
		}

		// Simulate intermittent throttling on mirror1 so failover to mirror2 is exercised.
		if r.URL.Host == "mirror1.example" && mirror1Fails.Add(1)%2 == 0 {
			rec.WriteHeader(http.StatusServiceUnavailable)
			return rec.Result(), nil
		}

		rangeHdr := r.Header.Get("Range")
		if strings.HasPrefix(rangeHdr, "bytes=") {
			rangeCalls.Add(1)
			parts := strings.Split(strings.TrimPrefix(rangeHdr, "bytes="), "-")
			start, _ := strconv.Atoi(parts[0])
			end, _ := strconv.Atoi(parts[1])
			slice := payload[start : end+1]
			rec.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			rec.Header().Set("Content-Length", strconv.Itoa(len(slice)))
			rec.WriteHeader(http.StatusPartialContent)
			_, _ = rec.Write(slice)
			return rec.Result(), nil
		}

		rec.WriteHeader(http.StatusOK)
		_, _ = rec.Write(payload)
		return rec.Result(), nil
	})

	dest := filepath.Join(t.TempDir(), "model.safetensors")
	res, err := Download(context.Background(), Options{
		URLs: []string{
			"https://mirror1.example/model.safetensors",
			"https://mirror2.example/model.safetensors",
		},
		DestPath:       dest,
		ExpectedSHA256: wantSHA,
		Concurrency:    8,
		ChunkSize:      256 * 1024,
		RangeThreshold: 512 * 1024,
		HTTPClient:     &http.Client{Transport: mockTransport},
	})
	if err != nil {
		t.Fatalf("parallel Download failed: %v", err)
	}
	if res.ParallelChunks != 14 {
		t.Fatalf("expected 14 parallel chunks, got %d", res.ParallelChunks)
	}
	if rangeCalls.Load() < 14 {
		t.Fatalf("expected >=14 range requests, got %d", rangeCalls.Load())
	}
	if res.SHA256Hex != wantSHA {
		t.Fatalf("SHA256 mismatch: got %s want %s", res.SHA256Hex, wantSHA)
	}

	gotBytes, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBytes, payload) {
		t.Fatal("downloaded file content does not match original payload")
	}
}

func TestDownloadRejectsCorruptedSHA256(t *testing.T) {
	payload := []byte("corrupted model weights")
	mockTransport := rtFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		_, _ = rec.Write(payload)
		return rec.Result(), nil
	})

	dest := filepath.Join(t.TempDir(), "bad.safetensors")
	_, err := Download(context.Background(), Options{
		URLs:           []string{"https://evil.example/bad.safetensors"},
		DestPath:       dest,
		ExpectedSHA256: strings.Repeat("0", 64),
		HTTPClient:     &http.Client{Transport: mockTransport},
	})
	if err == nil {
		t.Fatal("expected SHA-256 verification error, got nil")
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatal("corrupted file must never be committed to DestPath")
	}
}

func TestSprint1SafeCheckRedirectAndHTTPSOnlyAuth(t *testing.T) {
	// 1. Cleartext HTTP huggingface.co MUST NOT receive HF_TOKEN.
	reqHTTP, _ := http.NewRequest(http.MethodGet, "http://huggingface.co/model/file", nil)
	attachAuthIfHF(reqHTTP, "hf_secret_token")
	if reqHTTP.Header.Get("Authorization") != "" {
		t.Fatal("HF_TOKEN must never be attached over cleartext http://")
	}

	// 2. HTTPS huggingface.co DOES receive HF_TOKEN.
	reqHTTPS, _ := http.NewRequest(http.MethodGet, "https://huggingface.co/model/file", nil)
	attachAuthIfHF(reqHTTPS, "hf_secret_token")
	if reqHTTPS.Header.Get("Authorization") != "Bearer hf_secret_token" {
		t.Fatal("expected HF_TOKEN on https://huggingface.co")
	}

	// 3. HTTPS -> HTTP redirect downgrade MUST be blocked.
	viaOrig, _ := http.NewRequest(http.MethodGet, "https://openface.co/ws/test", nil)
	downgradeReq, _ := http.NewRequest(http.MethodGet, "http://cdn.example/file", nil)
	if err := SafeCheckRedirect(downgradeReq, []*http.Request{viaOrig}); err == nil {
		t.Fatal("expected HTTPS->HTTP redirect downgrade to be blocked")
	}

	// 4. Redirect from public origin to loopback/private/metadata IPs MUST be blocked.
	for _, bad := range []string{
		"https://127.0.0.1/admin",
		"https://169.254.169.254/latest/meta-data/",
		"https://10.0.0.5/internal",
		"https://localhost/secret",
	} {
		r, _ := http.NewRequest(http.MethodGet, bad, nil)
		if err := SafeCheckRedirect(r, []*http.Request{viaOrig}); err == nil {
			t.Fatalf("expected SSRF redirect to %s to be blocked", bad)
		}
	}

	// 5. Redirect off huggingface.co MUST strip Authorization.
	cdnReq, _ := http.NewRequest(http.MethodGet, "https://cdn-lfs.example.net/blob", nil)
	cdnReq.Header.Set("Authorization", "Bearer hf_secret_token")
	if err := SafeCheckRedirect(cdnReq, []*http.Request{reqHTTPS}); err != nil {
		t.Fatalf("valid HTTPS CDN redirect failed: %v", err)
	}
	if cdnReq.Header.Get("Authorization") != "" {
		t.Fatal("Authorization header leaked across redirect to third-party CDN")
	}
}

func TestNewSafeClientAndTransportHTTP11Config(t *testing.T) {
	cSmall := NewSafeClient(false, 4)
	if cSmall.CheckRedirect == nil {
		t.Fatal("NewSafeClient must configure SafeCheckRedirect")
	}
	trSmall, ok := cSmall.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", cSmall.Transport)
	}
	if trSmall.ForceAttemptHTTP2 {
		t.Fatal("expected ForceAttemptHTTP2=false")
	}
	if trSmall.TLSNextProto == nil || len(trSmall.TLSNextProto) != 0 {
		t.Fatalf("expected empty non-nil TLSNextProto map, got %v", trSmall.TLSNextProto)
	}
	if trSmall.MaxConnsPerHost != 16 {
		t.Fatalf("expected MaxConnsPerHost=max(4*2, 16)=16, got %d", trSmall.MaxConnsPerHost)
	}
	if trSmall.Proxy == nil || trSmall.DialContext == nil {
		t.Fatal("expected Proxy and SafeDialContext to remain configured")
	}

	trLarge := NewSafeTransport(false, 16)
	if trLarge.MaxConnsPerHost != 32 {
		t.Fatalf("expected MaxConnsPerHost=max(16*2, 16)=32, got %d", trLarge.MaxConnsPerHost)
	}
}

func TestCachedRedirectReuseExpiryFallbackAndNoCDNTokenLeak(t *testing.T) {
	// Verify all three presigned CDN expiry status codes (401, 403, 410) trigger
	// automatic fallback to the original URL and re-resolve a fresh CDN URL.
	for _, expiryCode := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusGone} {
		t.Run(fmt.Sprintf("expiry_%d", expiryCode), func(t *testing.T) {
			payload := make([]byte, 2*1024*1024) // 2 MiB -> 8 chunks of 256 KiB
			for i := range payload {
				payload[i] = byte((i*53 + expiryCode) & 0xff)
			}
			sum := sha256.Sum256(payload)
			wantSHA := hex.EncodeToString(sum[:])

			var originHeadHits atomic.Int32
			var originGetHits atomic.Int32
			var cdnV1Hits atomic.Int32
			var cdnV2Hits atomic.Int32
			var authLeak atomic.Bool
			var expiredTriggered atomic.Bool

			transport := rtFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				switch r.URL.Host {
				case "huggingface.co":
					if r.Header.Get("Authorization") != "Bearer hf_super_secret" {
						t.Errorf("expected HF_TOKEN on https://huggingface.co, got %q", r.Header.Get("Authorization"))
					}
					if r.Method == http.MethodHead {
						originHeadHits.Add(1)
						rec.Header().Set("Location", "https://cas-bridge.xethub.hf.co/blob/abc?sig=v1")
						rec.WriteHeader(http.StatusFound)
						res := rec.Result()
						res.Request = r
						return res, nil
					}
					originGetHits.Add(1)
					rec.Header().Set("Location", "https://cas-bridge.xethub.hf.co/blob/abc?sig=v2")
					rec.WriteHeader(http.StatusFound)
					res := rec.Result()
					res.Request = r
					return res, nil

				case "cas-bridge.xethub.hf.co":
					if r.Header.Get("Authorization") != "" {
						authLeak.Store(true)
					}
					sig := r.URL.Query().Get("sig")
					if r.Method == http.MethodHead {
						rec.Header().Set("Accept-Ranges", "bytes")
						rec.Header().Set("Content-Length", strconv.Itoa(len(payload)))
						rec.WriteHeader(http.StatusOK)
						res := rec.Result()
						res.Request = r
						return res, nil
					}
					if sig == "v1" {
						hit := cdnV1Hits.Add(1)
						// Expire v1 presigned URL partway through the download!
						if hit >= 3 {
							expiredTriggered.Store(true)
							rec.WriteHeader(expiryCode)
							res := rec.Result()
							res.Request = r
							return res, nil
						}
					} else if sig == "v2" {
						cdnV2Hits.Add(1)
					} else {
						t.Errorf("unexpected CDN sig %q", sig)
					}

					rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
					parts := strings.Split(rng, "-")
					start, _ := strconv.Atoi(parts[0])
					end, _ := strconv.Atoi(parts[1])
					slice := payload[start : end+1]
					rec.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
					rec.Header().Set("Content-Length", strconv.Itoa(len(slice)))
					rec.WriteHeader(http.StatusPartialContent)
					_, _ = rec.Write(slice)
					res := rec.Result()
					res.Request = r
					return res, nil
				default:
					t.Fatalf("unexpected host %q", r.URL.Host)
					return nil, nil
				}
			})

			dest := filepath.Join(t.TempDir(), "weights.safetensors")
			res, err := Download(context.Background(), Options{
				URLs:           []string{"https://huggingface.co/org/model/resolve/main/weights.safetensors"},
				DestPath:       dest,
				ExpectedSHA256: wantSHA,
				AuthToken:      "hf_super_secret",
				Concurrency:    2,
				ChunkSize:      256 * 1024,
				RangeThreshold: 512 * 1024,
				HTTPClient:     &http.Client{Transport: transport},
			})
			if err != nil {
				t.Fatalf("Download failed on expiry %d: %v", expiryCode, err)
			}
			if authLeak.Load() {
				t.Fatal("SECURITY: HF_TOKEN leaked to presigned CDN host!")
			}
			if res.SHA256Hex != wantSHA {
				t.Fatalf("SHA256 mismatch: got %s want %s", res.SHA256Hex, wantSHA)
			}
			if res.MirrorUsed != "https://huggingface.co/org/model/resolve/main/weights.safetensors" {
				t.Fatalf("MirrorUsed should report original URL, got %q", res.MirrorUsed)
			}
			if !expiredTriggered.Load() {
				t.Fatal("expected simulated presigned URL expiry to trigger")
			}
			if originHeadHits.Load() != 1 {
				t.Fatalf("expected exactly 1 origin HEAD probe, got %d", originHeadHits.Load())
			}
			if originGetHits.Load() < 1 || originGetHits.Load() > 2 {
				t.Fatalf("expected 1..2 origin GET fallback re-resolves (not 8!), got %d", originGetHits.Load())
			}
			if cdnV1Hits.Load() < 3 || cdnV2Hits.Load() < 5 {
				t.Fatalf("expected chunks served from cached v1 then refreshed v2 CDN, got v1=%d v2=%d", cdnV1Hits.Load(), cdnV2Hits.Load())
			}
			got, err := os.ReadFile(dest)
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("downloaded file bytes mismatch (err=%v)", err)
			}
		})
	}
}

func TestParallelRangeDownloadRejectsCorruptedSHA256(t *testing.T) {
	payload := make([]byte, 1024*1024) // 1 MiB -> 4 parallel chunks of 256 KiB
	for i := range payload {
		payload[i] = byte((i*17 + 3) & 0xff)
	}
	transport := rtFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		if r.Method == http.MethodHead {
			rec.Header().Set("Accept-Ranges", "bytes")
			rec.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			rec.WriteHeader(http.StatusOK)
			return rec.Result(), nil
		}
		rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		parts := strings.Split(rng, "-")
		start, _ := strconv.Atoi(parts[0])
		end, _ := strconv.Atoi(parts[1])
		slice := append([]byte(nil), payload[start:end+1]...)
		if start == 512*1024 {
			slice[0] ^= 0xff // Flip 1 bit in chunk 2
		}
		rec.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		rec.Header().Set("Content-Length", strconv.Itoa(len(slice)))
		rec.WriteHeader(http.StatusPartialContent)
		_, _ = rec.Write(slice)
		return rec.Result(), nil
	})

	sum := sha256.Sum256(payload)
	dest := filepath.Join(t.TempDir(), "corrupt-parallel.safetensors")
	_, err := Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/corrupt.safetensors"},
		DestPath:       dest,
		ExpectedSHA256: hex.EncodeToString(sum[:]),
		Concurrency:    4,
		ChunkSize:      256 * 1024,
		RangeThreshold: 512 * 1024,
		HTTPClient:     &http.Client{Transport: transport},
	})
	if err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch error on parallel download, got %v", err)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatal("corrupted parallel download must never be renamed to DestPath")
	}
}
