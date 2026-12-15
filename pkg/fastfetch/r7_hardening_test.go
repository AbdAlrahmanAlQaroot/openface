package fastfetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type cyclicSecretError struct {
	msg  string
	next error
}

func (e *cyclicSecretError) Error() string { return e.msg }
func (e *cyclicSecretError) Unwrap() error { return e.next }

type recursiveMsgCyclicError struct {
	prefix string
	next   error
}

func (e *recursiveMsgCyclicError) Error() string {
	if e.next != nil {
		return e.prefix + ": " + e.next.Error()
	}
	return e.prefix
}

func (e *recursiveMsgCyclicError) Unwrap() error { return e.next }

type cyclicMultiError struct {
	errs []error
}

func (e *cyclicMultiError) Error() string {
	var parts []string
	for _, err := range e.errs {
		if err != nil {
			parts = append(parts, err.Error())
		}
	}
	return strings.Join(parts, "\n")
}

func (e *cyclicMultiError) Unwrap() []error { return e.errs }

func TestRedactURLErrorTreePreservationDepthCapAndCycles(t *testing.T) {
	// 1. Wrapped *url.Error preserves outer diagnostic prefix, errors.Is sentinel, and does not mutate original.
	sentinel := errors.New("connection reset by peer")
	origRawURL := "https://alice:TOP_SECRET_PW@cdn.example.com/model.safetensors?X-Amz-Signature=SIG_SECRET&token=TOK_SECRET#frag"
	ue := &url.Error{
		Op:  "Get",
		URL: origRawURL,
		Err: sentinel,
	}
	wrapped := fmt.Errorf("download chunk 3 failed: %w", fmt.Errorf("mirror retry: %w", ue))
	redacted := RedactURLError(wrapped)
	if redacted == nil {
		t.Fatal("expected non-nil redacted error")
	}
	if !errors.Is(redacted, sentinel) {
		t.Fatalf("expected errors.Is(redacted, sentinel) == true, got %v", redacted)
	}
	var gotUE *url.Error
	if !errors.As(redacted, &gotUE) || gotUE == nil {
		t.Fatalf("expected errors.As(*url.Error) to succeed, got %v", redacted)
	}
	if gotUE.URL != "https://cdn.example.com/model.safetensors" {
		t.Fatalf("redacted *url.Error.URL = %q, want clean URL", gotUE.URL)
	}
	if ue.URL != origRawURL {
		t.Fatalf("RedactURLError mutated original *url.Error: got %q", ue.URL)
	}
	msg := redacted.Error()
	if !strings.Contains(msg, "download chunk 3 failed:") || !strings.Contains(msg, "mirror retry:") {
		t.Fatalf("outer diagnostic prefixes were lost: %q", msg)
	}
	for _, sec := range []string{"alice", "TOP_SECRET_PW", "SIG_SECRET", "TOK_SECRET", "#frag"} {
		if strings.Contains(msg, sec) {
			t.Fatalf("SECURITY: RedactURLError leaked %q in %q", sec, msg)
		}
	}

	// 2. errors.Join preserves ALL siblings and redacts EVERY *url.Error.
	sentinel1 := errors.New("mirror1 down")
	sentinel2 := errors.New("mirror2 timeout")
	siblingPlain := errors.New("plain disk warning")
	ue1 := &url.Error{
		Op:  "Get",
		URL: "https://u1:PW1@m1.example.com/a?sig=SECRET1",
		Err: sentinel1,
	}
	ue2 := &url.Error{
		Op:  "Head",
		URL: "https://u2:PW2@m2.example.com/b?sig=SECRET2#h2",
		Err: sentinel2,
	}
	joined := errors.Join(ue1, siblingPlain, fmt.Errorf("fallback mirror: %w", ue2))
	redJoined := RedactURLError(joined)
	if !errors.Is(redJoined, sentinel1) || !errors.Is(redJoined, siblingPlain) || !errors.Is(redJoined, sentinel2) {
		t.Fatalf("errors.Join redaction dropped sibling sentinel(s): %v", redJoined)
	}
	jMsg := redJoined.Error()
	for _, want := range []string{"https://m1.example.com/a", "plain disk warning", "fallback mirror:", "https://m2.example.com/b"} {
		if !strings.Contains(jMsg, want) {
			t.Fatalf("errors.Join redaction missing %q in %q", want, jMsg)
		}
	}
	for _, sec := range []string{"u1", "PW1", "SECRET1", "u2", "PW2", "SECRET2", "#h2"} {
		if strings.Contains(jMsg, sec) {
			t.Fatalf("SECURITY: errors.Join redaction leaked %q in %q", sec, jMsg)
		}
	}

	// 2b. Shared DAG node in errors.Join redacts cleanly without falsely triggering cycle detection.
	shared := &url.Error{Op: "Get", URL: "https://dag:DAG_PW@dag.example.com/f?sig=DAG_SIG", Err: sentinel}
	dagJoined := RedactURLError(errors.Join(shared, shared))
	if !errors.Is(dagJoined, sentinel) || strings.Contains(dagJoined.Error(), "DAG_PW") || strings.Contains(dagJoined.Error(), "DAG_SIG") {
		t.Fatalf("DAG errors.Join failed: %q", dagJoined.Error())
	}
	if !strings.Contains(dagJoined.Error(), "https://dag.example.com/f") {
		t.Fatalf("DAG errors.Join unexpectedly failed closed: %q", dagJoined.Error())
	}

	// 3. Depth > 16 fails CLOSED with zero secret leak!
	var deepErr error = &url.Error{
		Op:  "Get",
		URL: "https://deepuser:DEEP_SECRET_PW@deep.example.com/file?X-Amz-Signature=DEEP_SECRET_SIG",
		Err: errors.New("deep boom"),
	}
	for i := 0; i < 20; i++ {
		deepErr = fmt.Errorf("layer %d: %w", i, deepErr)
	}
	redDeep := RedactURLError(deepErr)
	if redDeep == nil {
		t.Fatal("expected non-nil fail-closed error for depth > 16")
	}
	deepMsg := redDeep.Error()
	if !strings.Contains(deepMsg, "fastfetch: nested error redacted") {
		t.Fatalf("expected fail-closed nested error message, got %q", deepMsg)
	}
	for _, sec := range []string{"deepuser", "DEEP_SECRET_PW", "DEEP_SECRET_SIG", "deep.example.com"} {
		if strings.Contains(deepMsg, sec) {
			t.Fatalf("SECURITY: depth > 16 leaked %q in %q", sec, deepMsg)
		}
	}

	// 4. Cyclic Unwrap() terminates safely without stack overflow or secret leak.
	// 4a. Self-cycle with secret in message.
	selfCycle := &cyclicSecretError{msg: "https://cyc:CYC_SECRET@evil.example/?sig=CYC_SIG"}
	selfCycle.next = selfCycle
	redSelf := RedactURLError(selfCycle)
	if redSelf == nil || strings.Contains(redSelf.Error(), "CYC_SECRET") || strings.Contains(redSelf.Error(), "CYC_SIG") {
		t.Fatalf("SECURITY: self-cyclic error leaked secret: %v", redSelf)
	}
	if !strings.Contains(redSelf.Error(), "fastfetch: nested error redacted") {
		t.Fatalf("expected fail-closed message for self-cycle, got %q", redSelf.Error())
	}

	// 4b. Two-node cycle with distinct secrets.
	cycA := &cyclicSecretError{msg: "nodeA https://a:SECRET_A@host/?k=A"}
	cycB := &cyclicSecretError{msg: "nodeB https://b:SECRET_B@host/?k=B", next: cycA}
	cycA.next = cycB
	redAB := RedactURLError(cycA)
	if redAB == nil || strings.Contains(redAB.Error(), "SECRET_A") || strings.Contains(redAB.Error(), "SECRET_B") {
		t.Fatalf("SECURITY: 2-node cyclic error leaked secret: %v", redAB)
	}

	// 4c. Cyclic error whose Error() method ITSELF recurses infinitely (must never call .Error() on cycle!).
	recCyc := &recursiveMsgCyclicError{prefix: "https://rec:REC_SECRET@host/?sig=REC_SIG"}
	recCyc.next = recCyc
	redRec := RedactURLError(recCyc)
	if redRec == nil || !strings.Contains(redRec.Error(), "fastfetch: nested error redacted") {
		t.Fatalf("recursive-Error cycle failed: %v", redRec)
	}

	// 4d. Self-cyclic *url.Error (ue.Err = ue).
	cycUE := &url.Error{
		Op:  "Get",
		URL: "https://uecyc:UE_CYC_PW@cdn.example.com/x?sig=UE_CYC_SIG",
	}
	cycUE.Err = cycUE
	redCycUE := RedactURLError(cycUE)
	if redCycUE == nil {
		t.Fatal("expected non-nil error for cyclic *url.Error")
	}
	if strings.Contains(redCycUE.Error(), "UE_CYC_PW") || strings.Contains(redCycUE.Error(), "UE_CYC_SIG") {
		t.Fatalf("SECURITY: cyclic *url.Error leaked secret: %q", redCycUE.Error())
	}

	// 4e. Cyclic multi-unwrap preserves healthy sibling without overflowing stack.
	cycMulti := &cyclicMultiError{}
	cycMulti.errs = []error{siblingPlain, cycMulti}
	redCycMulti := RedactURLError(cycMulti)
	if !errors.Is(redCycMulti, siblingPlain) {
		t.Fatalf("expected cyclic multi-unwrap to preserve healthy sibling, got %v", redCycMulti)
	}
	if !strings.Contains(redCycMulti.Error(), "fastfetch: nested error redacted") {
		t.Fatalf("expected fail-closed marker in cyclic multi-unwrap, got %q", redCycMulti.Error())
	}

	// 4f. Typed nil (*url.Error)(nil) never panics.
	var typedNil *url.Error
	if got := RedactURLError(typedNil); got != nil {
		t.Fatalf("expected nil for typed-nil *url.Error, got %v", got)
	}
}

func TestRedactURLForLogSchemeRelativeValidAndMalformed(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		want      string
		forbidden []string
	}{
		{
			name:      "valid_scheme_relative",
			raw:       "//user:pass@host/path?sig=SECRET#frag",
			want:      "//host/path",
			forbidden: []string{"user", "pass", "SECRET", "frag"},
		},
		{
			name:      "valid_scheme_relative_with_port",
			raw:       "//alice:SUPER_PASS@cdn.example.com:8443/models/weights.bin?X-Amz-Signature=SIG123",
			want:      "//cdn.example.com:8443/models/weights.bin",
			forbidden: []string{"alice", "SUPER_PASS", "SIG123"},
		},
		{
			name:      "malformed_scheme_relative_bad_port",
			raw:       "//alice:SUPER_PASS@cdn.example.com:badport/model.bin?tok=SECRET_TOK#h",
			want:      "//cdn.example.com:badport/model.bin",
			forbidden: []string{"alice", "SUPER_PASS", "SECRET_TOK", "#h"},
		},
		{
			name:      "malformed_scheme_relative_no_query",
			raw:       "//alice:SUPER_PASS@cdn.example.com:badport/model.bin",
			want:      "//cdn.example.com:badport/model.bin",
			forbidden: []string{"alice", "SUPER_PASS"},
		},
		{
			name:      "malformed_scheme_relative_at_and_colon_in_password",
			raw:       "//alice:p@ss:word@cdn.example.com:badport/model.bin",
			want:      "//cdn.example.com:badport/model.bin",
			forbidden: []string{"alice", "p@ss:word"},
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
		})
	}
}

func TestParseHostIPAndNonCanonicalIPv4SSRFBlocking(t *testing.T) {
	// 1. Valid POSIX inet_aton encodings must decode to exact IPv4 addresses.
	decodeCases := []struct {
		host   string
		wantIP string
	}{
		{"0xa9fea9fe", "169.254.169.254"},
		{"0XA9FEA9FE", "169.254.169.254"},
		{"2852039166", "169.254.169.254"},
		{"0251.0376.0251.0376", "169.254.169.254"},
		{"0251.0376.0251.0376.", "169.254.169.254"},
		{"169.254.43518", "169.254.169.254"},
		{"0177.0.0.1", "127.0.0.1"},
		{"127.1", "127.0.0.1"},
		{"2130706433", "127.0.0.1"},
		{"0x7f.1", "127.0.0.1"},
		{"0", "0.0.0.0"},
	}
	for _, tc := range decodeCases {
		ip := ParseHostIP(tc.host)
		if ip == nil || ip.String() != tc.wantIP {
			t.Fatalf("ParseHostIP(%q) = %v, want %s", tc.host, ip, tc.wantIP)
		}
		if !IsNonCanonicalIPv4Literal(tc.host) {
			t.Fatalf("IsNonCanonicalIPv4Literal(%q) = false, want true", tc.host)
		}
	}

	// 2. Malformed/out-of-range numeric/octal IPv4 literals fail closed via IsNonCanonicalIPv4Literal.
	malformedLiterals := []string{
		"08.0.0.1",
		"0177.0.0.09",
		"08.0.0.1.",
		"99999999999999999999999",
		"0x100000000",
		"300.0.0.1",
	}
	for _, h := range malformedLiterals {
		if !IsNonCanonicalIPv4Literal(h) {
			t.Fatalf("SECURITY: IsNonCanonicalIPv4Literal(%q) = false, want true", h)
		}
		if !isLocalOrPrivateHost(h) {
			t.Fatalf("SECURITY: isLocalOrPrivateHost(%q) = false, want true", h)
		}
	}

	// 3. Canonical IPv4/IPv6 and normal DNS names are NOT flagged by IsNonCanonicalIPv4Literal.
	for _, okHost := range []string{"93.184.216.34", "93.184.216.34.", "127.0.0.1", "::1", "huggingface.co", "cdn-1.hf.co"} {
		if IsNonCanonicalIPv4Literal(okHost) {
			t.Fatalf("IsNonCanonicalIPv4Literal(%q) = true, want false", okHost)
		}
	}

	// 4. SafeCheckRedirect blocks ALL non-canonical forms from BOTH public and local origins.
	localVia := []*http.Request{{URL: &url.URL{Scheme: "http", Host: "127.0.0.1:8080", Path: "/seed"}}}
	publicVia := []*http.Request{{URL: &url.URL{Scheme: "http", Host: "mirror.example", Path: "/seed"}}}
	allNonCanonical := []string{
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
	for _, host := range allNonCanonical {
		if !isLocalOrPrivateHost(host) {
			t.Errorf("SECURITY: isLocalOrPrivateHost(%q) = false, want true", host)
		}
		u := &url.URL{Scheme: "http", Host: host, Path: "/latest/meta-data/"}
		if err := SafeCheckRedirect(&http.Request{URL: u, Header: make(http.Header)}, publicVia); err == nil {
			t.Errorf("SECURITY: SafeCheckRedirect from public origin allowed %q", host)
		}
		if err := SafeCheckRedirect(&http.Request{URL: u, Header: make(http.Header)}, localVia); err == nil {
			t.Errorf("SECURITY: SafeCheckRedirect from local origin allowed %q", host)
		}
	}
}

type eofAfterCancelBody struct {
	canceled <-chan struct{}
	data     []byte
}

func (b *eofAfterCancelBody) Read(p []byte) (int, error) {
	<-b.canceled
	n := copy(p, b.data)
	return n, io.EOF
}

func (b *eofAfterCancelBody) Close() error { return nil }

func TestIdleWatchdogReadCloserPreservesCleanEOFAtTimeoutBoundary(t *testing.T) {
	// 1. Timer fires and sets timedOut=true right before Read returns (n > 0, io.EOF).
	ctx1, cancel1 := context.WithCancel(context.Background())
	w1 := NewIdleWatchdogReadCloser(
		&eofAfterCancelBody{canceled: ctx1.Done(), data: []byte("final-chunk")},
		cancel1,
		15*time.Millisecond,
	)
	buf := make([]byte, 32)
	n, err := w1.Read(buf)
	_ = w1.Close()
	if !errors.Is(err, io.EOF) || string(buf[:n]) != "final-chunk" {
		t.Fatalf("watchdog clobbered clean (n, io.EOF): got n=%d data=%q err=%v", n, string(buf[:n]), err)
	}

	// 2. Timer fires right before Read returns (0, io.EOF).
	ctx2, cancel2 := context.WithCancel(context.Background())
	w2 := NewIdleWatchdogReadCloser(
		&eofAfterCancelBody{canceled: ctx2.Done(), data: nil},
		cancel2,
		15*time.Millisecond,
	)
	n, err = w2.Read(buf)
	_ = w2.Close()
	if !errors.Is(err, io.EOF) || n != 0 {
		t.Fatalf("watchdog clobbered clean (0, io.EOF): got n=%d err=%v", n, err)
	}
}

func TestExpectedSizeExceedingMaxSaneFileBytesRejectedUpfront(t *testing.T) {
	var hits atomic.Int32
	cl := &http.Client{
		Transport: stubRT(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("data")),
				Request:    r,
			}, nil
		}),
	}
	for _, badSize := range []int64{math.MaxInt64, maxSaneFileBytes + 1} {
		dest := filepath.Join(t.TempDir(), "giant.bin")
		if _, err := Download(context.Background(), Options{
			URLs:            []string{"https://mirror.example/giant.bin"},
			DestPath:        dest,
			ExpectedSize:    badSize,
			HasExpectedSize: true,
			HTTPClient:      cl,
		}); err == nil || !strings.Contains(err.Error(), "safety bound") {
			t.Fatalf("SECURITY: Download accepted ExpectedSize=%d, got err=%v", badSize, err)
		}

		if _, _, _, err := downloadSingleStream(
			context.Background(),
			cl,
			[]*mirrorTarget{{origURL: "https://mirror.example/giant.bin"}},
			dest+".part",
			Options{
				ExpectedSize:    badSize,
				HasExpectedSize: true,
			},
		); err == nil || !strings.Contains(err.Error(), "safety bound") {
			t.Fatalf("SECURITY: downloadSingleStream accepted ExpectedSize=%d, got err=%v", badSize, err)
		}
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("SECURITY: rejected ExpectedSize triggered %d HTTP request(s)", got)
	}
}
