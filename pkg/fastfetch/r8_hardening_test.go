package fastfetch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestNonCanonicalIPv4EmbeddedIPv6AndDirectOnionRejection(t *testing.T) {
	// 1. Non-canonical IPv4-embedded IPv6 literals must be flagged and blocked everywhere.
	nonCanonIPv6 := []string{
		"[::ffff:0169.0254.0169.0254]",
		"::ffff:0169.0254.0169.0254",
		"[::ffff:0127.0.0.1]",
		"[::ffff:0177.0.0.1]",
		"[::0169.0254.0169.0254]",
		"[::ffff:127.1]",
		"[::ffff:0169.0254.0169.0254%eth0]",
	}
	localVia := []*http.Request{{URL: &url.URL{Scheme: "http", Host: "127.0.0.1:8080", Path: "/seed"}}}
	publicVia := []*http.Request{{URL: &url.URL{Scheme: "http", Host: "mirror.example", Path: "/seed"}}}

	for _, rawHost := range nonCanonIPv6 {
		if !IsNonCanonicalIPv4Literal(rawHost) {
			t.Errorf("SECURITY: IsNonCanonicalIPv4Literal(%q) = false, want true", rawHost)
		}
		if !isLocalOrPrivateHost(rawHost) {
			t.Errorf("SECURITY: isLocalOrPrivateHost(%q) = false, want true", rawHost)
		}
		bracketed := rawHost
		if !strings.HasPrefix(bracketed, "[") {
			bracketed = "[" + bracketed + "]"
		}
		u := &url.URL{Scheme: "http", Host: bracketed, Path: "/latest/meta-data/"}
		if err := SafeCheckRedirect(&http.Request{URL: u, Header: make(http.Header)}, publicVia); err == nil {
			t.Errorf("SECURITY: SafeCheckRedirect(public) allowed %q", bracketed)
		}
		if err := SafeCheckRedirect(&http.Request{URL: u, Header: make(http.Header)}, localVia); err == nil {
			t.Errorf("SECURITY: SafeCheckRedirect(local) allowed %q", bracketed)
		}
		// Direct SafeDialContext also rejects non-canonical literals upfront.
		dial := SafeDialContext(true)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		conn, err := dial(ctx, "tcp", net.JoinHostPort(strings.Trim(rawHost, "[]"), "80"))
		cancel()
		if conn != nil {
			_ = conn.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "non-canonical") {
			t.Errorf("SECURITY: SafeDialContext allowed non-canonical literal %q: err=%v", rawHost, err)
		}
	}

	// Canonical IPv6 (both public and mapped) must NOT be misclassified as non-canonical,
	// while canonical mapped metadata IPv6 is still blocked via ParseHostIP + IsBlockedIP.
	for _, canon := range []string{"::1", "[::1]", "2606:4700:4700::1111", "[2606:4700:4700::1111]", "[::ffff:169.254.169.254]", "[fe80::1%eth0]"} {
		if IsNonCanonicalIPv4Literal(canon) {
			t.Errorf("IsNonCanonicalIPv4Literal(%q) = true, want false", canon)
		}
	}
	if !isLocalOrPrivateHost("[::ffff:169.254.169.254]") {
		t.Fatal("SECURITY: canonical IPv4-mapped metadata IPv6 must remain blocked")
	}
	if isLocalOrPrivateHost("[2606:4700:4700::1111]") {
		t.Fatal("canonical public IPv6 2606:4700:4700::1111 must not be flagged local/private")
	}

	// 2. Direct clearnet .onion dials must be rejected immediately BEFORE OS DNS lookup.
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}
	for _, allowLocal := range []bool{false, true} {
		dial := SafeDialContext(allowLocal)
		for _, target := range []string{
			"khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion:80",
			"EXAMPLE.ONION.:443",
			"onion:80",
			"onion.:443",
		} {
			start := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			conn, err := dial(ctx, "tcp", target)
			cancel()
			if conn != nil {
				_ = conn.Close()
			}
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), ".onion") {
				t.Fatalf("SECURITY: SafeDialContext(allowLocal=%v) failed to block direct .onion dial %q: err=%v", allowLocal, target, err)
			}
			if time.Since(start) > 250*time.Millisecond {
				t.Fatalf("direct .onion rejection took too long (%v), may have attempted DNS", time.Since(start))
			}
		}
	}

	// 3. Configured Tor socks5h proxy (ALL_PROXY=socks5h://127.0.0.1:9050) is NOT blocked by
	//    SafeDialContext (unlike unrelated loopback ports or direct .onion targets).
	t.Setenv("ALL_PROXY", "socks5h://127.0.0.1:9050")
	if !isConfiguredEnvProxyAddr("127.0.0.1:9050") {
		t.Fatal("expected ALL_PROXY=socks5h://127.0.0.1:9050 to be recognized by isConfiguredEnvProxyAddr")
	}
	dial := SafeDialContext(false)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	conn, err := dial(ctx, "tcp", "127.0.0.1:9050")
	cancel()
	if conn != nil {
		_ = conn.Close()
	}
	if err != nil && strings.Contains(err.Error(), "fastfetch: blocked") {
		t.Fatalf("configured Tor socks5h proxy 127.0.0.1:9050 was blocked by SafeDialContext: %v", err)
	}
	// Unrelated loopback port must STILL be blocked by SafeDialContext.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	conn2, err2 := dial(ctx2, "tcp", "127.0.0.1:6379")
	cancel2()
	if conn2 != nil {
		_ = conn2.Close()
	}
	if err2 == nil || !strings.Contains(err2.Error(), "fastfetch: blocked") {
		t.Fatalf("SECURITY: unrelated loopback port 127.0.0.1:6379 must be blocked by SafeDialContext, got err=%v", err2)
	}
}

type r8SingleWrapErr struct {
	msg   string
	inner error
}

func (e *r8SingleWrapErr) Error() string { return e.msg }
func (e *r8SingleWrapErr) Unwrap() error { return e.inner }

type r8MultiWrapErr struct {
	msg  string
	errs []error
}

func (e *r8MultiWrapErr) Error() string   { return e.msg }
func (e *r8MultiWrapErr) Unwrap() []error { return e.errs }

func TestRedactURLErrorTypedNilPointersNoPanic(t *testing.T) {
	var typedNilUE *url.Error

	// 1. Top-level typed-nil returns nil without panic.
	if got := RedactURLError(typedNilUE); got != nil {
		t.Fatalf("RedactURLError((*url.Error)(nil)) = %v, want nil", got)
	}

	// 2. Single-unwrap error wrapping typed-nil *url.Error must not panic.
	singleWrapped := &r8SingleWrapErr{msg: "outer single wrap", inner: typedNilUE}
	gotSingle := RedactURLError(singleWrapped)
	if gotSingle == nil || gotSingle.Error() != "outer single wrap" {
		t.Fatalf("unexpected single-wrap typed-nil result: %v", gotSingle)
	}

	// 3. Multi-unwrap error wrapping only typed-nil *url.Error must not panic.
	multiOnlyNil := &r8MultiWrapErr{msg: "outer multi wrap", errs: []error{typedNilUE}}
	gotMultiOnly := RedactURLError(multiOnlyNil)
	if gotMultiOnly == nil || gotMultiOnly.Error() != "outer multi wrap" {
		t.Fatalf("unexpected multi-wrap typed-nil result: %v", gotMultiOnly)
	}

	// 4. Multi-unwrap error mixing typed-nil *url.Error with a real secret *url.Error
	//    must not panic AND must redact the real secret *url.Error cleanly.
	sentinel := errors.New("eof")
	secretUE := &url.Error{
		Op:  "Get",
		URL: "https://alice:SECRET_PW@cdn.example.com/weights.bin?sig=SECRET_SIG",
		Err: sentinel,
	}
	multiMixed := &r8MultiWrapErr{
		msg:  "batch failed: " + secretUE.Error(),
		errs: []error{typedNilUE, secretUE},
	}
	gotMixed := RedactURLError(multiMixed)
	if gotMixed == nil {
		t.Fatal("expected non-nil redacted error for mixed multi-unwrap")
	}
	if !errors.Is(gotMixed, sentinel) {
		t.Fatalf("expected sentinel preserved in mixed multi-unwrap, got %v", gotMixed)
	}
	for _, sec := range []string{"alice", "SECRET_PW", "SECRET_SIG"} {
		if strings.Contains(gotMixed.Error(), sec) {
			t.Fatalf("SECURITY: mixed multi-unwrap leaked %q in %q", sec, gotMixed.Error())
		}
	}
	if !strings.Contains(gotMixed.Error(), "https://cdn.example.com/weights.bin") {
		t.Fatalf("expected clean URL preserved in mixed multi-unwrap: %q", gotMixed.Error())
	}

	// 5. Multi-unwrap mixing typed-nil with a cyclic fail-closed error must not panic.
	cyc := &cyclicSecretError{msg: "https://cyc:SECRET_CYC@host/?k=1"}
	cyc.next = cyc
	multiCyc := &r8MultiWrapErr{
		msg:  "cyclic batch",
		errs: []error{typedNilUE, cyc},
	}
	gotMultiCyc := RedactURLError(multiCyc)
	if gotMultiCyc == nil || strings.Contains(gotMultiCyc.Error(), "SECRET_CYC") {
		t.Fatalf("SECURITY: cyclic mixed multi-unwrap failed: %v", gotMultiCyc)
	}
}

func TestRedactURLErrorMultiLevelAndMultiUnwrapOuterURLScrubbing(t *testing.T) {
	sentinel := errors.New("connection reset")
	otherErr := errors.New("checksum retry exhausted")
	rawURL := "https://alice:TOP_SECRET_PW@cdn.example.com/model.safetensors?X-Amz-Signature=SIG_999&token=TOK_888#frag"
	ue := &url.Error{
		Op:  "Get",
		URL: rawURL,
		Err: sentinel,
	}

	// 1. 2-level wrapped outer URL formatted with %s.
	twoLevel := fmt.Errorf("fetch %s: %w", rawURL, fmt.Errorf("try 1: %w", ue))
	red2 := RedactURLError(twoLevel)
	if !errors.Is(red2, sentinel) {
		t.Fatalf("2-level wrap lost sentinel: %v", red2)
	}
	msg2 := red2.Error()
	if !strings.Contains(msg2, "fetch https://cdn.example.com/model.safetensors: try 1:") {
		t.Fatalf("2-level wrap did not preserve redacted outer prefix: %q", msg2)
	}
	for _, sec := range []string{"alice", "TOP_SECRET_PW", "SIG_999", "TOK_888", "#frag"} {
		if strings.Contains(msg2, sec) {
			t.Fatalf("SECURITY: 2-level wrap leaked %q in %q", sec, msg2)
		}
	}

	// 2. 2-level wrapped outer URL formatted with %q (quoted URL with control/special chars).
	ctrlRawURL := "https://bob:CTRL_PW@cdn.example.com/model\r\n.bin?sig=CTRL_SIG"
	ctrlUE := &url.Error{Op: "Get", URL: ctrlRawURL, Err: sentinel}
	quotedWrap := fmt.Errorf("fetch %q: %w", ctrlRawURL, fmt.Errorf("try 2: %w", ctrlUE))
	redQuoted := RedactURLError(quotedWrap)
	msgQuoted := redQuoted.Error()
	for _, sec := range []string{"bob", "CTRL_PW", "CTRL_SIG", `\r`, `\n`} {
		if strings.Contains(msgQuoted, sec) {
			t.Fatalf("SECURITY: %%q-wrapped outer URL leaked %q in %q", sec, msgQuoted)
		}
	}
	if !strings.Contains(msgQuoted, `fetch "https://cdn.example.com/model.bin": try 2:`) {
		t.Fatalf("unexpected %%q-wrapped outer message: %q", msgQuoted)
	}

	// 3. Multi-%w outer URL scrubbing: fmt.Errorf("fetch %s: %w (%w)", rawURL, ue, otherErr).
	multiW := fmt.Errorf("fetch %s: %w (%w)", rawURL, ue, otherErr)
	redMulti := RedactURLError(multiW)
	if !errors.Is(redMulti, sentinel) || !errors.Is(redMulti, otherErr) {
		t.Fatalf("multi-%%w lost wrapped error chain: %v", redMulti)
	}
	msgMulti := redMulti.Error()
	if !strings.Contains(msgMulti, "fetch https://cdn.example.com/model.safetensors:") || !strings.Contains(msgMulti, otherErr.Error()) {
		t.Fatalf("multi-%%w lost expected redacted prefix or sibling: %q", msgMulti)
	}
	for _, sec := range []string{"alice", "TOP_SECRET_PW", "SIG_999", "TOK_888", "#frag"} {
		if strings.Contains(msgMulti, sec) {
			t.Fatalf("SECURITY: multi-%%w leaked %q in %q", sec, msgMulti)
		}
	}

	// 4. Overlapping URL prefixes in multi-unwrap must scrub longest raw URL first.
	shortURL := "https://u:PW@cdn.example.com/f?a=1"
	longURL := shortURL + "&extra=LONG_SECRET"
	ueShort := &url.Error{Op: "Get", URL: shortURL, Err: sentinel}
	ueLong := &url.Error{Op: "Get", URL: longURL, Err: otherErr}
	overlap := fmt.Errorf("primary=%s backup=%s: %w | %w", longURL, shortURL, ueShort, ueLong)
	redOverlap := RedactURLError(overlap)
	msgOverlap := redOverlap.Error()
	for _, sec := range []string{"u:PW", "a=1", "LONG_SECRET", "extra="} {
		if strings.Contains(msgOverlap, sec) {
			t.Fatalf("SECURITY: overlapping URLs leaked %q in %q", sec, msgOverlap)
		}
	}
}

func TestRedactURLForLogExtraSlashesBackslashAndControlChars(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		want      string
		forbidden []string
	}{
		{
			name:      "triple_slash_https",
			raw:       "https:///user:SECRET@host/path?sig=1",
			want:      "https:///host/path",
			forbidden: []string{"user", "SECRET", "sig=1"},
		},
		{
			name:      "triple_slash_scheme_relative",
			raw:       "///user:SECRET@host/path",
			want:      "///host/path",
			forbidden: []string{"user", "SECRET"},
		},
		{
			name:      "single_slash_scheme",
			raw:       "http:/user:SECRET@host/path",
			want:      "http:/host/path",
			forbidden: []string{"user", "SECRET"},
		},
		{
			name:      "single_backslash_scheme",
			raw:       `http:\user:SECRET@host\path?tok=1`,
			want:      `http:\host\path`,
			forbidden: []string{"user", "SECRET", "tok=1"},
		},
		{
			name:      "backslash_path_separator",
			raw:       `http://user:SECRET@host\path`,
			want:      `http://host\path`,
			forbidden: []string{"user", "SECRET"},
		},
		{
			name:      "backslash_authority_preserves_at_in_path",
			raw:       `http://alice:SECRET@host:badport\path/users/@public?sig=1`,
			want:      `http://host:badport\path/users/@public`,
			forbidden: []string{"alice", "SECRET", "sig=1"},
		},
		{
			name:      "embedded_crlf_and_esc",
			raw:       "https://user:SECRET@host/path\r\nInjected\x1b[31m?sig=TOK",
			want:      "https://host/pathInjected[31m",
			forbidden: []string{"user", "SECRET", "TOK", "\r", "\n", "\x1b"},
		},
		{
			name:      "control_byte_between_scheme_and_slash",
			raw:       "http:\r/user:SECRET@host/path\x7f\x00?sig=1",
			want:      "http:/host/path",
			forbidden: []string{"user", "SECRET", "sig=1", "\r", "\x7f", "\x00"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactURLForLog(tc.raw)
			if got != tc.want {
				t.Fatalf("RedactURLForLog(%q) = %q, want %q", tc.raw, got, tc.want)
			}
			for _, sec := range tc.forbidden {
				if strings.Contains(got, sec) {
					t.Fatalf("SECURITY: RedactURLForLog(%q) leaked %q in %q", tc.raw, sec, got)
				}
			}
			for i := 0; i < len(got); i++ {
				if got[i] < 0x20 || got[i] == 0x7f {
					t.Fatalf("SECURITY: RedactURLForLog(%q) retained ASCII control byte 0x%02x in %q", tc.raw, got[i], got)
				}
			}
		})
	}
}
