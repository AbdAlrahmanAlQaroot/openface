package fastfetch

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// M-11: Post-DNS IP guard blocks private, loopback, link-local/metadata, and unspecified IPs
// for public hostnames (and always blocks link-local/metadata/unspecified even when allowLocal=true).
func TestIsBlockedResolvedIP(t *testing.T) {
	cases := []struct {
		ip         string
		allowLocal bool
		wantBlock  bool
	}{
		{"127.0.0.1", false, true},
		{"127.0.0.1", true, false},
		{"10.0.0.5", false, true},
		{"192.168.1.10", false, true},
		{"172.16.0.2", false, true},
		{"::1", false, true},
		{"169.254.169.254", false, true},
		{"169.254.169.254", true, true}, // cloud metadata ALWAYS blocked
		{"fe80::1", true, true},         // link-local ALWAYS blocked
		{"0.0.0.0", true, true},         // unspecified ALWAYS blocked
		{"1.1.1.1", false, false},
		{"2606:4700:4700::1111", false, false},
	}
	for _, tc := range cases {
		got := isBlockedResolvedIP(net.ParseIP(tc.ip), tc.allowLocal)
		if got != tc.wantBlock {
			t.Errorf("isBlockedResolvedIP(%s, allowLocal=%v) = %v, want %v", tc.ip, tc.allowLocal, got, tc.wantBlock)
		}
	}
}

type stubRT func(*http.Request) (*http.Response, error)

func (f stubRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// L-3: Single-stream downloads with ExpectedSize must reject oversized streams and clean up temp files.
func TestSingleStreamEnforcesExpectedSize(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "weights.bin")
	bigBody := strings.Repeat("X", 2048)

	client := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.Method == http.MethodHead {
				// Simulate a server that blocks HEAD so fastfetch falls back to single-stream GET.
				rec.WriteHeader(http.StatusMethodNotAllowed)
				return rec.Result(), nil
			}
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.WriteString(bigBody)
			res := rec.Result()
			// Unknown Content-Length (chunked) so the LimitReader path is exercised!
			res.ContentLength = -1
			return res, nil
		}),
	}

	_, err := Download(context.Background(), Options{
		URLs:         []string{"https://mirror.example/weights.bin"},
		DestPath:     dest,
		ExpectedSize: 512,
		HTTPClient:   client,
	})
	if err == nil || !strings.Contains(err.Error(), "exceeded max allowed size") {
		t.Fatalf("expected oversized single-stream rejection, got err=%v", err)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("expected oversized file not to be committed at %s", dest)
	}
}

// Hostile audit regressions: NewSafeTransport preserves ProxyFromEnvironment & HTTP/2,
// and HasExpectedSize=true enforces 0-byte manifest files against oversized streams.
func TestSafeTransportProxyHTTP2AndZeroByteExpectedSize(t *testing.T) {
	tr := NewSafeTransport(false, 4)
	if tr.Proxy == nil {
		t.Fatal("NewSafeTransport must set Proxy: http.ProxyFromEnvironment (preserves Tor/corporate proxies)")
	}
	if !tr.ForceAttemptHTTP2 {
		t.Fatal("NewSafeTransport must set ForceAttemptHTTP2: true")
	}

	dest := filepath.Join(t.TempDir(), "empty.txt")
	client := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.Method == http.MethodHead {
				rec.WriteHeader(http.StatusMethodNotAllowed)
				return rec.Result(), nil
			}
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.WriteString("unexpected bytes")
			res := rec.Result()
			res.ContentLength = -1
			return res, nil
		}),
	}
	_, err := Download(context.Background(), Options{
		URLs:            []string{"https://mirror.example/empty.txt"},
		DestPath:        dest,
		ExpectedSize:    0,
		HasExpectedSize: true,
		HTTPClient:      client,
	})
	if err == nil || !strings.Contains(err.Error(), "exceeded max allowed size") {
		t.Fatalf("expected 0-byte HasExpectedSize file to reject non-empty stream, got err=%v", err)
	}
}
