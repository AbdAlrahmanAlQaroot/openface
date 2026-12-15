package hfclient

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestHFClientBlocksNonCanonicalIPv4LiteralsAcrossRedirects(t *testing.T) {
	localVia := []*http.Request{{URL: &url.URL{Scheme: "http", Host: "127.0.0.1:8080", Path: "/resolve"}}}
	publicVia := []*http.Request{{URL: &url.URL{Scheme: "http", Host: "huggingface.co", Path: "/resolve"}}}

	nonCanonicalHosts := []string{
		"0xa9fea9fe",
		"2852039166",
		"0251.0376.0251.0376",
		"169.254.43518",
		"0177.0.0.1",
		"127.1",
		"2130706433",
		"08.0.0.1",
		"0177.0.0.09",
		"99999999999999999999999",
	}
	for _, host := range nonCanonicalHosts {
		if !isLocalOrPrivateHost(host) {
			t.Errorf("SECURITY: hfclient isLocalOrPrivateHost(%q) = false, want true", host)
		}
		target := "http://" + host + "/latest/meta-data/"
		u := &url.URL{Scheme: "http", Host: host, Path: "/latest/meta-data/"}
		if err := hfCheckRedirect(&http.Request{URL: u, Header: make(http.Header)}, publicVia); err == nil {
			t.Errorf("SECURITY: hfCheckRedirect from public origin allowed %q", target)
		}
		if err := hfCheckRedirect(&http.Request{URL: u, Header: make(http.Header)}, localVia); err == nil {
			t.Errorf("SECURITY: hfCheckRedirect from local origin allowed %q", target)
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
			if gotURL, err := rr.resolveDirectURL(context.Background()); err == nil {
				t.Errorf("SECURITY: resolveDirectURL(%s origin) allowed redirect to %q (got %q)", orig.label, target, gotURL)
			}
		}
	}
}

func TestValidateRevisionRejectsDotUnicodeSpacesAndControls(t *testing.T) {
	badRevisions := []string{
		"",
		"   ",
		".",
		" . ",
		"..",
		"a..b",
		"main/branch",
		"main\\branch",
		"main\u00a0v2", // NBSP
		"main\u2000v2", // EN QUAD
		"main\u3000v2", // IDEOGRAPHIC SPACE
		"main\u0085v2", // C1 control NEL
		"main\u009bv2", // C1 control CSI
		"main\tv2",
		"main\x7fv2",
		"main\x00v2",
	}
	for _, rev := range badRevisions {
		if got, err := validateRevision(rev); err == nil {
			t.Errorf("SECURITY: validateRevision(%q) accepted -> %q", rev, got)
		}
	}

	goodRevisions := []string{
		"main",
		"v1.0.0",
		"refs-pr-42",
		"0123456789abcdef0123456789abcdef01234567",
	}
	for _, rev := range goodRevisions {
		got, err := validateRevision(rev)
		if err != nil || got != rev {
			t.Errorf("validateRevision(%q) = (%q, %v), want (%q, nil)", rev, got, err, rev)
		}
	}
}
