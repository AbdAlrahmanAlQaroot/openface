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

// M-11: Comprehensive IsBlockedIP / post-DNS IP guard blocks private, loopback, CGNAT,
// link-local/metadata (AWS/GCP/Alibaba), 0.0.0.0/8, multicast, reserved/broadcast, IETF/TEST-NET/
// benchmarking, NAT64 (RFC 6052/8215), 6to4 (RFC 3056), Teredo (RFC 4380), RFC 2765 IPv4-translated,
// discard-only, ULA, and documentation ranges while allowing legitimate public IPs.
func TestIsBlockedResolvedIP(t *testing.T) {
	if !IsBlockedIP(nil, false) || !IsBlockedIP(nil, true) {
		t.Fatal("IsBlockedIP(nil, *) must always fail closed (true)")
	}
	cases := []struct {
		ip         string
		allowLocal bool
		wantBlock  bool
	}{
		// Local/private/CGNAT/TEST-NET/ULA/doc: blocked when allowLocal=false, allowed when allowLocal=true.
		{"127.0.0.1", false, true},
		{"127.0.0.1", true, false},
		{"10.0.0.5", false, true},
		{"10.0.0.5", true, false},
		{"192.168.1.10", false, true},
		{"172.16.0.2", false, true},
		{"100.64.0.1", false, true},
		{"100.64.0.1", true, false},
		{"192.0.0.1", false, true},
		{"192.0.2.1", false, true},
		{"198.51.100.1", false, true},
		{"203.0.113.1", false, true},
		{"198.18.0.1", false, true},
		{"198.19.255.254", false, true},
		{"::1", false, true},
		{"::1", true, false},
		{"fc00::1", false, true},
		{"fd12:3456::1", false, true},
		{"2001:db8::1", false, true},
		// Always blocked even when allowLocal=true:
		{"169.254.169.254", false, true},
		{"169.254.169.254", true, true}, // AWS/GCP/Azure IMDS ALWAYS blocked
		{"100.100.100.200", false, true},
		{"100.100.100.200", true, true}, // Alibaba Cloud metadata ALWAYS blocked
		{"::ffff:100.100.100.200", true, true},
		{"0.0.0.0", false, true},
		{"0.0.0.0", true, true}, // RFC 1122 unspecified ALWAYS blocked
		{"0.1.2.3", false, true},
		{"0.1.2.3", true, true}, // RFC 1122 0.0.0.0/8 ALWAYS blocked
		{"::ffff:0.1.2.3", true, true},
		{"224.0.0.1", true, true},       // IPv4 multicast ALWAYS blocked
		{"240.0.0.1", true, true},       // IPv4 reserved ALWAYS blocked
		{"255.255.255.255", true, true}, // broadcast ALWAYS blocked
		{"::", true, true},              // IPv6 unspecified ALWAYS blocked
		{"fe80::1", true, true},         // IPv6 link-local ALWAYS blocked
		{"ff02::1", true, true},         // IPv6 multicast ALWAYS blocked
		{"64:ff9b::a9fe:a9fe", false, true},
		{"64:ff9b::a9fe:a9fe", true, true}, // RFC 6052 NAT64 well-known ALWAYS blocked
		{"64:ff9b:1::a9fe:a9fe", false, true},
		{"64:ff9b:1::a9fe:a9fe", true, true}, // RFC 8215 NAT64 local-use ALWAYS blocked
		{"2002:a9fe:a9fe::1", false, true},
		{"2002:a9fe:a9fe::1", true, true}, // RFC 3056 6to4 metadata ALWAYS blocked
		{"2002:7f00:1::1", false, true},
		{"2002:7f00:1::1", true, true}, // RFC 3056 6to4 loopback ALWAYS blocked
		{"2001:0:4136:e378:8000:63bf:3fff:fdd2", false, true},
		{"2001:0:4136:e378:8000:63bf:3fff:fdd2", true, true}, // RFC 4380 Teredo ALWAYS blocked
		{"::ffff:0:169.254.169.254", false, true},
		{"::ffff:0:169.254.169.254", true, true}, // RFC 2765 IPv4-translated ALWAYS blocked
		{"100::1", false, true},
		{"100::1", true, true}, // RFC 6666 discard-only ALWAYS blocked
		{"fd00:ec2::254", false, true},
		{"fd00:ec2::254", true, true}, // AWS EC2 IPv6 IMDS ALWAYS blocked even with allowLocal=true
		{"::169.254.169.254", false, true},
		{"::169.254.169.254", true, true}, // Deprecated IPv4-compatible IPv6 ALWAYS blocked
		{"::127.0.0.1", false, true},
		{"::127.0.0.1", true, true}, // Deprecated IPv4-compatible loopback ALWAYS blocked
		{"fec0::1", false, true},
		{"fec0::1", true, true}, // Deprecated site-local ALWAYS blocked
		{"2001:2::1", false, true},
		{"2001:10::1", false, true},
		{"2001:20::1", false, true},
		{"3fff::1", false, true},
		{"4000::1", false, true}, // Outside global unicast 2000::/3 blocked
		// Legitimate public IPs remain allowed:
		{"1.1.1.1", false, false},
		{"8.8.8.8", false, false},
		{"2606:4700:4700::1111", false, false},
		{"2001:4860:4860::8888", false, false},
	}
	for _, tc := range cases {
		ip := net.ParseIP(tc.ip)
		if ip == nil {
			t.Fatalf("failed to parse test IP %q", tc.ip)
		}
		if got := IsBlockedIP(ip, tc.allowLocal); got != tc.wantBlock {
			t.Errorf("IsBlockedIP(%s, allowLocal=%v) = %v, want %v", tc.ip, tc.allowLocal, got, tc.wantBlock)
		}
		if got := isBlockedResolvedIP(ip, tc.allowLocal); got != tc.wantBlock {
			t.Errorf("isBlockedResolvedIP(%s, allowLocal=%v) = %v, want %v", tc.ip, tc.allowLocal, got, tc.wantBlock)
		}
		if !tc.allowLocal {
			if got := isLocalOrPrivateHost(tc.ip); got != tc.wantBlock {
				t.Errorf("isLocalOrPrivateHost(%s) = %v, want %v", tc.ip, got, tc.wantBlock)
			}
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

// Hostile audit regressions: NewSafeTransport preserves ProxyFromEnvironment & HTTP/1.1
// multi-socket parallelism, and HasExpectedSize=true enforces 0-byte manifest files against oversized streams.
func TestSafeTransportProxyHTTP2AndZeroByteExpectedSize(t *testing.T) {
	tr := NewSafeTransport(false, 4)
	if tr.Proxy == nil {
		t.Fatal("NewSafeTransport must set Proxy: http.ProxyFromEnvironment (preserves Tor/corporate proxies)")
	}
	if tr.ForceAttemptHTTP2 {
		t.Fatal("NewSafeTransport must disable ForceAttemptHTTP2 for multi-socket HTTP/1.1 parallelism")
	}
	if tr.TLSNextProto == nil || len(tr.TLSNextProto) != 0 {
		t.Fatalf("NewSafeTransport must set empty non-nil TLSNextProto map to disable HTTP/2 ALPN, got %v", tr.TLSNextProto)
	}
	if tr.MaxConnsPerHost != 16 {
		t.Fatalf("expected MaxConnsPerHost=16 for concurrency=4, got %d", tr.MaxConnsPerHost)
	}
	if tr.DialContext == nil {
		t.Fatal("NewSafeTransport must preserve SafeDialContext")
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
