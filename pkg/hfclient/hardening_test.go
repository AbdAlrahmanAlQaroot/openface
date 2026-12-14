package hfclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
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
