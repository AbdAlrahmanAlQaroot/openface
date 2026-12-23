package p2p

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestSafeWebSeedRoundTripperMirrorRedirects(t *testing.T) {
	const (
		hf     = "https://huggingface.co/org/repo/resolve/abc/model.bin"
		mirror = "https://hf-mirror.com/org/repo/resolve/abc/model.bin"
		ows    = "https://openface.co/ws/org--repo@abc/model.bin"
		cached = "/api/resolve-cache/model.bin"
		hfC    = "https://huggingface.co" + cached
		mirC   = "https://hf-mirror.com" + cached
		cdn    = "https://cdn.hf-mirror.com/model.bin"
	)
	tests := []struct {
		name      string
		start     string
		redirects map[string]string
		want      []string
	}{
		{"mirror redirects back to origin", hf, map[string]string{mirror: hf}, []string{mirror, hf}},
		{"mirror webseed redirects to origin", mirror, map[string]string{mirror: hf}, []string{mirror, hf}},
		{"protocol-relative redirect to origin", hf, map[string]string{mirror: "//huggingface.co/org/repo/resolve/abc/model.bin"}, []string{mirror, hf}},
		{"origin redirect after mirror stays on origin", hf, map[string]string{mirror: hf, hf: cached}, []string{mirror, hf, hfC}},
		{"relative mirror redirect stays on mirror", hf, map[string]string{mirror: cached}, []string{mirror, mirC}},
		{"relative then absolute mirror redirect", hf, map[string]string{mirror: cached, mirC: hfC}, []string{mirror, mirC, hfC}},
		{"mirror redirects to origin through another host", hf, map[string]string{mirror: cdn, cdn: hf}, []string{mirror, cdn, hf}},
		{"openface redirect is rewritten", ows, map[string]string{ows: hf}, []string{ows, mirror}},
		{"openface redirect then mirror back to origin", ows, map[string]string{ows: hf, mirror: hf}, []string{ows, mirror, hf}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			client := &http.Client{Transport: safeWebSeedRoundTripper{
				hfMirrors: []string{"https://hf-mirror.com"},
				inner: stubRoundTripper(func(req *http.Request) (*http.Response, error) {
					got = append(got, req.URL.String())
					resp := &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    req,
					}
					if loc, ok := tt.redirects[req.URL.String()]; ok {
						resp.StatusCode = http.StatusPermanentRedirect
						resp.Header.Set("Location", loc)
					}
					return resp, nil
				}),
			}}
			resp, err := client.Get(tt.start)
			if err != nil {
				t.Fatalf("Get: %v (hops %v)", err, got)
			}
			_ = resp.Body.Close()
			if !slices.Equal(got, tt.want) {
				t.Fatalf("hops = %v, want %v", got, tt.want)
			}
		})
	}
}
