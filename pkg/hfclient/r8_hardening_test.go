package hfclient

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestHFClientBlocksNonCanonicalIPv6AndDirectClearnetOnion(t *testing.T) {
	localVia := []*http.Request{{URL: &url.URL{Scheme: "http", Host: "127.0.0.1:8080", Path: "/resolve"}}}
	publicVia := []*http.Request{{URL: &url.URL{Scheme: "http", Host: "huggingface.co", Path: "/resolve"}}}

	nonCanonIPv6 := []string{
		"[::ffff:0169.0254.0169.0254]",
		"[::ffff:0127.0.0.1]",
		"[::ffff:0177.0.0.1]",
		"[::0169.0254.0169.0254]",
	}
	for _, host := range nonCanonIPv6 {
		if !isLocalOrPrivateHost(host) {
			t.Errorf("SECURITY: hfclient isLocalOrPrivateHost(%q) = false, want true", host)
		}
		target := "http://" + host + "/latest/meta-data/"
		u := &url.URL{Scheme: "http", Host: host, Path: "/latest/meta-data/"}
		if err := hfCheckRedirect(&http.Request{URL: u, Header: make(http.Header)}, publicVia); err == nil {
			t.Errorf("SECURITY: hfCheckRedirect(public) allowed %q", target)
		}
		if err := hfCheckRedirect(&http.Request{URL: u, Header: make(http.Header)}, localVia); err == nil {
			t.Errorf("SECURITY: hfCheckRedirect(local) allowed %q", target)
		}
		for _, orig := range []struct {
			label string
			url   string
			host  string
		}{
			{"public", "http://huggingface.co/org/repo/resolve/main/shard.bin", "huggingface.co"},
			{"local", "http://127.0.0.1:8080/org/repo/resolve/main/shard.bin", "127.0.0.1:8080"},
		} {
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
				origURL:  orig.url,
				origHost: orig.host,
			}
			resolveCtx, resolveCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			gotURL, err := rr.resolveDirectURL(resolveCtx)
			resolveCancel()
			if err == nil {
				t.Errorf("SECURITY: resolveDirectURL(%s) allowed redirect to %q (got %q)", orig.label, target, gotURL)
			}
		}
	}

	// Direct clearnet .onion request and non-canonical IPv6 dial via default safe HTTP client
	// must fail immediately without DNS leak.
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}
	cl := newSafeHTTPClient("https://huggingface.co")
	if tr, ok := cl.Transport.(*http.Transport); ok && tr.DialContext != nil {
		for _, host := range nonCanonIPv6 {
			dCtx, dCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			conn, dErr := tr.DialContext(dCtx, "tcp", host+":80")
			dCancel()
			if conn != nil {
				_ = conn.Close()
			}
			if dErr == nil || !strings.Contains(dErr.Error(), "non-canonical") {
				t.Fatalf("SECURITY: hfclient SafeDialContext allowed non-canonical IPv6 %q: err=%v", host, dErr)
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/api/models/org/repo", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	start := time.Now()
	resp, err := cl.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), ".onion") {
		t.Fatalf("SECURITY: hfclient allowed or did not immediately reject direct .onion request: err=%v", err)
	}
	if time.Since(start) > 250*time.Millisecond {
		t.Fatalf("direct .onion rejection took too long (%v)", time.Since(start))
	}
}
