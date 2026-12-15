package fastfetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsConfiguredEnvProxyAddrIPv6CanonicalTrailingColonAndNoProxy(t *testing.T) {
	clearProxyEnv := func(t *testing.T) {
		t.Helper()
		for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
			t.Setenv(k, "")
		}
	}

	t.Run("ipv6_canonical_matching", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("HTTP_PROXY", "socks5h://[::1]:9050")
		t.Setenv("HTTPS_PROXY", "http://[0:0:0:0:0:0:0:1]:8118")
		t.Setenv("ALL_PROXY", "http://[::ffff:127.0.0.1]:8080")

		if !isConfiguredEnvProxyAddr("[0:0:0:0:0:0:0:1]:9050") {
			t.Fatal("expected expanded IPv6 [0:0:0:0:0:0:0:1]:9050 to match configured [::1]:9050")
		}
		if !isConfiguredEnvProxyAddr("[::1]:8118") {
			t.Fatal("expected compact IPv6 [::1]:8118 to match configured [0:0:0:0:0:0:0:1]:8118")
		}
		if !isConfiguredEnvProxyAddr("127.0.0.1:8080") {
			t.Fatal("expected IPv4 127.0.0.1:8080 to match configured IPv4-mapped [::ffff:127.0.0.1]:8080")
		}
		if isConfiguredEnvProxyAddr("[0:0:0:0:0:0:0:1]:6379") {
			t.Fatal("SECURITY: unrelated IPv6 port 6379 must stay blocked")
		}
	})

	t.Run("trailing_colon_empty_port_rejected", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("HTTP_PROXY", "http://127.0.0.1:")
		t.Setenv("HTTPS_PROXY", "https://[::1]:")
		t.Setenv("ALL_PROXY", "ftp://127.0.0.1:21")

		if isConfiguredEnvProxyAddr("127.0.0.1:80") {
			t.Fatal("SECURITY: trailing colon proxy http://127.0.0.1: must NOT default to port 80")
		}
		if isConfiguredEnvProxyAddr("[::1]:443") {
			t.Fatal("SECURITY: trailing colon proxy https://[::1]: must NOT default to port 443")
		}
		if isConfiguredEnvProxyAddr("127.0.0.1:21") {
			t.Fatal("SECURITY: unsupported proxy scheme ftp:// must NOT be allowed")
		}
	})

	t.Run("no_proxy_wildcard_disables_proxy_while_host_list_keeps_proxy_working", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("HTTP_PROXY", "socks5h://127.0.0.1:9050")
		t.Setenv("NO_PROXY", "localhost,127.0.0.1")

		// NO_PROXY listing local bypass targets must NOT break dialing the local proxy itself for public targets!
		if !isConfiguredEnvProxyAddr("127.0.0.1:9050") {
			t.Fatal("expected proxy 127.0.0.1:9050 to remain allowed when NO_PROXY only excludes specific target hosts")
		}

		// Wildcard NO_PROXY=* disables proxying for ALL hosts, so proxy addr must NOT be allowlisted.
		t.Setenv("NO_PROXY", "*")
		if isConfiguredEnvProxyAddr("127.0.0.1:9050") {
			t.Fatal("SECURITY: NO_PROXY=* must disable proxy allowlisting")
		}

		t.Setenv("NO_PROXY", "")
		t.Setenv("no_proxy", "internal.local, * ")
		if isConfiguredEnvProxyAddr("127.0.0.1:9050") {
			t.Fatal("SECURITY: lowercase no_proxy with '*' must disable proxy allowlisting")
		}
	})
}

func TestRedactURLForLogStripsUnparseableUserinfoAndSingleStreamErrors(t *testing.T) {
	// 1. Unparseable URL fallback strips embedded userinfo@ and query/fragment secrets.
	unparseableCases := []struct {
		in      string
		want    string
		secrets []string
	}{
		{
			in:      "https://alice:SUPER_SECRET_PW@mirror.example:badport/model.bin?X-Amz-Signature=SIG999#frag",
			want:    "https://mirror.example:badport/model.bin",
			secrets: []string{"alice", "SUPER_SECRET_PW", "SIG999", "frag"},
		},
		{
			in:      "user:PASS_SECRET@mirror.example/file.bin?token=TOK123",
			want:    "mirror.example/file.bin",
			secrets: []string{"user", "PASS_SECRET", "TOK123"},
		},
		{
			in:      "://u:p@w@host:99999/a/b?sig=1",
			want:    "://host:99999/a/b",
			secrets: []string{"u:p", "sig=1"},
		},
		{
			in:      "https://mirror.example/users/@public/model.bin?secret=HIDE_ME",
			want:    "https://mirror.example/users/@public/model.bin",
			secrets: []string{"HIDE_ME"},
		},
	}
	for _, tc := range unparseableCases {
		got := redactURLForLog(tc.in)
		if got != tc.want {
			t.Errorf("redactURLForLog(%q) = %q, want %q", tc.in, got, tc.want)
		}
		for _, sec := range tc.secrets {
			if strings.Contains(got, sec) {
				t.Errorf("SECURITY: redactURLForLog(%q) leaked %q in %q", tc.in, sec, got)
			}
		}
	}

	// 2. All 4 downloadSingleStream error paths redact query tokens and userinfo credentials.
	const secretUser = "SINGLE_USER_SECRET"
	const secretPass = "SINGLE_PASS_SECRET"
	const secretQuery = "SINGLE_QUERY_SECRET_777"
	secretURL := "https://" + secretUser + ":" + secretPass + "@mirror.example/model.bin?token=" + secretQuery

	errModes := []struct {
		name      string
		opts      Options
		respCL    int64
		body      string
		wantSubstr string
	}{
		{
			name:       "cl_exceeds_expected",
			opts:       Options{ExpectedSize: 10, HasExpectedSize: true},
			respCL:     50,
			body:       strings.Repeat("A", 50),
			wantSubstr: "exceeds expected size",
		},
		{
			name:       "cl_exceeds_safety_bound",
			opts:       Options{},
			respCL:     maxSaneFileBytes + 1024,
			body:       "",
			wantSubstr: "exceeds safety bound",
		},
		{
			name:       "stream_exceeds_max_bytes",
			opts:       Options{ExpectedSize: 8, HasExpectedSize: true},
			respCL:     -1,
			body:       "0123456789ABCDEF",
			wantSubstr: "exceeded max allowed size",
		},
		{
			name:       "short_read_size_mismatch",
			opts:       Options{ExpectedSize: 32, HasExpectedSize: true},
			respCL:     -1,
			body:       "short",
			wantSubstr: "size mismatch",
		},
	}

	for _, tc := range errModes {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{
				Transport: stubRT(func(r *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode:    http.StatusOK,
						Header:        make(http.Header),
						ContentLength: tc.respCL,
						Body:          io.NopCloser(strings.NewReader(tc.body)),
						Request:       r,
					}, nil
				}),
			}
			tmpPath := filepath.Join(t.TempDir(), "single.part")
			_, _, _, err := downloadSingleStream(context.Background(), client, []*mirrorTarget{{origURL: secretURL}}, tmpPath, tc.opts)
			if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("expected %q error, got %v", tc.wantSubstr, err)
			}
			for _, sec := range []string{secretUser, secretPass, secretQuery} {
				if strings.Contains(err.Error(), sec) {
					t.Fatalf("SECURITY: downloadSingleStream(%s) leaked secret %q in error: %v", tc.name, sec, err)
				}
			}
		})
	}
}

func TestDownloadSingleStreamRefusesSymlinkTempAndRetriesSafely(t *testing.T) {
	// 1. Pre-existing symlink at tmpPath MUST be rejected without clobbering the symlink target!
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("precious-victim-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkTmp := filepath.Join(dir, "dl.part")
	if err := os.Symlink(victim, symlinkTmp); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	client := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        make(http.Header),
				ContentLength: 10,
				Body:          io.NopCloser(strings.NewReader("ATTACKDATA")),
				Request:       r,
			}, nil
		}),
	}
	_, _, _, err := downloadSingleStream(context.Background(), client, []*mirrorTarget{{origURL: "https://mirror.example/file.bin"}}, symlinkTmp, Options{
		ExpectedSize:    10,
		HasExpectedSize: true,
	})
	if err == nil {
		t.Fatal("SECURITY: downloadSingleStream followed symlink at tmpPath!")
	}
	gotVictim, readErr := os.ReadFile(victim)
	if readErr != nil || string(gotVictim) != "precious-victim-data" {
		t.Fatalf("SECURITY: victim file was overwritten through symlink: %q err=%v", string(gotVictim), readErr)
	}

	// 2. Mirror 1 fails with size mismatch, Mirror 2 succeeds cleanly using the same non-removed tmpPath.
	goodPayload := []byte("verified-mirror2-bytes")
	wantSum := sha256.Sum256(goodPayload)
	wantHex := hex.EncodeToString(wantSum[:])
	failoverClient := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "mirror1.example" {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        make(http.Header),
					ContentLength: -1,
					Body:          io.NopCloser(strings.NewReader("short")),
					Request:       r,
				}, nil
			}
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        make(http.Header),
				ContentLength: int64(len(goodPayload)),
				Body:          io.NopCloser(bytes.NewReader(goodPayload)),
				Request:       r,
			}, nil
		}),
	}
	tmpOK := filepath.Join(dir, "ok.part")
	if err := os.WriteFile(tmpOK, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	n, sha, mirrorUsed, err := downloadSingleStream(context.Background(), failoverClient, []*mirrorTarget{
		{origURL: "https://mirror1.example/file.bin"},
		{origURL: "https://mirror2.example/file.bin"},
	}, tmpOK, Options{
		ExpectedSize:    int64(len(goodPayload)),
		HasExpectedSize: true,
	})
	if err != nil {
		t.Fatalf("downloadSingleStream failover failed: %v", err)
	}
	if n != int64(len(goodPayload)) || sha != wantHex || mirrorUsed != "https://mirror2.example/file.bin" {
		t.Fatalf("unexpected failover result: n=%d sha=%s mirror=%s", n, sha, mirrorUsed)
	}
	written, err := os.ReadFile(tmpOK)
	if err != nil || !bytes.Equal(written, goodPayload) {
		t.Fatalf("unexpected written bytes: %q err=%v", string(written), err)
	}
}
