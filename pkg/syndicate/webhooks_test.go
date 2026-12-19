package syndicate

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestWebhookHMACSignAndConstantTimeVerify(t *testing.T) {
	secret := "super-secret-webhook-key-v044"
	body := []byte(`{"event":"archive.verified","repo_id":"Qwen/Qwen3-32B"}`)

	sig := SignWebhookPayload(secret, body)
	if !strings.HasPrefix(sig, "sha256=") || len(sig) != len("sha256=")+64 {
		t.Fatalf("unexpected signature format: %q", sig)
	}
	if !VerifyWebhookSignature(secret, body, sig) {
		t.Fatal("VerifyWebhookSignature failed on valid signature")
	}

	// Tampered body, wrong secret, uppercase/malformed hex, missing prefix, empty secret must all fail.
	if VerifyWebhookSignature(secret, append(body, ' '), sig) {
		t.Fatal("SECURITY: VerifyWebhookSignature accepted tampered body")
	}
	if VerifyWebhookSignature("wrong-secret", body, sig) {
		t.Fatal("SECURITY: VerifyWebhookSignature accepted wrong secret")
	}
	if VerifyWebhookSignature("", body, SignWebhookPayload("", body)) {
		t.Fatal("SECURITY: VerifyWebhookSignature accepted empty secret")
	}
	if VerifyWebhookSignature(secret, body, strings.TrimPrefix(sig, "sha256=")) {
		t.Fatal("SECURITY: VerifyWebhookSignature accepted signature without sha256= prefix")
	}
	if VerifyWebhookSignature(secret, body, "sha256="+strings.ToUpper(strings.TrimPrefix(sig, "sha256="))) {
		t.Fatal("SECURITY: VerifyWebhookSignature accepted non-canonical uppercase hex")
	}
	badByte := sig[:len(sig)-1] + "0"
	if badByte == sig {
		badByte = sig[:len(sig)-1] + "1"
	}
	if VerifyWebhookSignature(secret, body, badByte) {
		t.Fatal("SECURITY: VerifyWebhookSignature accepted single-bit modified MAC")
	}
}

func TestWebhookSSRFBlockingAndSafeDial(t *testing.T) {
	blocked := []string{
		"http://hooks.example.org/openface",
		"https://127.0.0.1/hook",
		"https://[::1]/hook",
		"https://localhost/hook",
		"https://10.0.0.5/hook",
		"https://172.16.0.1/hook",
		"https://192.168.1.10/hook",
		"https://100.64.0.1/hook",
		"https://169.254.169.254/latest/meta-data",
		"https://[64:ff9b::169.254.169.254]/hook",
		"https://[fe80::1]/hook",
		"https://[fd00:ec2::254]/hook",
		"https://metadata.google.internal/computeMetadata/v1/",
		"https://user:pass@hooks.example.org/hook",
		"https://2130706433/hook",
		"https://0x7f000001/hook",
		"https://service.internal/hook",
		"https://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/hook",
	}

	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	entry := makeSignedCatalogEntry(t, "model", "Qwen/Qwen3-32B", "", "rev1", 0, catalog.UpstreamAlive, priv)
	ev, err := BuildWebhookEvent(WebhookEventArchiveVerified, entry, "https://openface.co", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	for _, u := range blocked {
		if _, err := ValidateWebhookURL(u, false); !errors.Is(err, ErrOutboundURLBlocked) {
			t.Errorf("SECURITY: ValidateWebhookURL(%q, false) expected ErrOutboundURLBlocked, got %v", u, err)
		}
		d, err := NewWebhookDispatcher(WebhookDispatcherConfig{
			Targets: []WebhookTarget{{URL: u, Secret: "s3cr3t"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Dispatch(context.Background(), ev); !errors.Is(err, ErrOutboundURLBlocked) {
			t.Errorf("SECURITY: Dispatch(%q) expected ErrOutboundURLBlocked, got %v", u, err)
		}
	}

	// Even with AllowInsecureLocal=true (unit test mode), cloud metadata IP MUST remain blocked!
	if _, err := ValidateWebhookURL("http://169.254.169.254/latest/meta-data", true); !errors.Is(err, ErrOutboundURLBlocked) {
		t.Fatalf("SECURITY: metadata IP allowed when allowInsecureLocal=true: %v", err)
	}

	// Prove default outbound transport blocks loopback at post-DNS Control hook BEFORE connect!
	client, cleanup := newSafeOutboundHTTPClient(2*time.Second, false, nil)
	defer cleanup()
	if resp, err := client.Get("https://127.0.0.1:1/"); err == nil {
		resp.Body.Close()
		t.Fatal("SECURITY: default outbound HTTP client connected to loopback")
	} else if !strings.Contains(err.Error(), "blocked connection") && !strings.Contains(err.Error(), "blocked request to local/private host") {
		t.Fatalf("expected fastfetch SSRF block error, got: %v", err)
	}
}

func TestWebhookDispatchOnionGuardDedupAndRedirectBlock(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	entry := makeSignedCatalogEntry(t, "model", "Qwen/Qwen3-Rescued", "", "rev9", 0, catalog.UpstreamDeleted, priv)
	ev, err := BuildWebhookEvent("", entry, "https://openface.co", time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if ev.Event != WebhookEventArchiveRescued || !ev.Rescued {
		t.Fatalf("expected archive.rescued auto-event, got %+v", ev)
	}

	var calls atomic.Int32
	secret := "whsec_openface_test_key"
	mockClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			rawBody, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			if r.Header.Get(HeaderWebhookEvent) != WebhookEventArchiveRescued {
				t.Errorf("unexpected event header %q", r.Header.Get(HeaderWebhookEvent))
			}
			if r.Header.Get(HeaderWebhookDelivery) != ev.EventID {
				t.Errorf("unexpected delivery header %q", r.Header.Get(HeaderWebhookDelivery))
			}
			if !VerifyWebhookSignature(secret, rawBody, r.Header.Get(HeaderWebhookSignature)) {
				t.Errorf("invalid HMAC signature header %q", r.Header.Get(HeaderWebhookSignature))
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("ok")),
				Header:     make(http.Header),
				Request:    r,
			}, nil
		}),
	}

	// 1. .onion / DisableOutbound MUST make zero outbound calls!
	onionDisp, err := NewWebhookDispatcher(WebhookDispatcherConfig{
		Targets:         []WebhookTarget{{URL: "https://hooks.example.org/openface", Secret: secret}},
		DisableOutbound: true,
		HTTPClient:      mockClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := onionDisp.Dispatch(context.Background(), ev); !errors.Is(err, ErrOutboundDisabled) {
		t.Fatalf("SECURITY: expected ErrOutboundDisabled when DisableOutbound=true, got %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("SECURITY: outbound request fired despite DisableOutbound=true (%d calls)", calls.Load())
	}

	// .onion BaseURL also triggers guard automatically!
	onionEv := ev
	onionEv.BaseURL = "http://" + manifest.DefaultTorOnionHost
	nonDisabledDisp, _ := NewWebhookDispatcher(WebhookDispatcherConfig{
		Targets:    []WebhookTarget{{URL: "https://hooks.example.org/openface", Secret: secret}},
		HTTPClient: mockClient,
	})
	if _, err := nonDisabledDisp.Dispatch(context.Background(), onionEv); !errors.Is(err, ErrOutboundDisabled) {
		t.Fatalf("SECURITY: expected ErrOutboundDisabled for .onion BaseURL, got %v", err)
	}

	// 2. Successful signed delivery + idempotent deduplication via BroadcastDeduper.
	deduper, err := NewBroadcastDeduper(filepath.Join(t.TempDir(), "wh-dedup.json"))
	if err != nil {
		t.Fatal(err)
	}
	disp, err := NewWebhookDispatcher(WebhookDispatcherConfig{
		Targets:    []WebhookTarget{{URL: "https://hooks.example.org/openface", Secret: secret}},
		Deduper:    deduper,
		HTTPClient: mockClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	res1, err := disp.Dispatch(context.Background(), ev)
	if err != nil || len(res1) != 1 || !res1[0].Delivered || res1[0].Skipped {
		t.Fatalf("first webhook dispatch failed: res=%+v err=%v", res1, err)
	}
	// Second dispatch of same event must be deduplicated with zero additional HTTP calls.
	res2, err := disp.Dispatch(context.Background(), ev)
	if err != nil || len(res2) != 1 || !res2[0].Delivered || !res2[0].Skipped {
		t.Fatalf("expected deduplicated skip on second dispatch: res=%+v err=%v", res2, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected strictly 1 HTTP call after dedup, got %d", calls.Load())
	}

	// 3. SSRF redirect to 169.254.169.254 or 127.0.0.1 MUST be blocked by CheckRedirect!
	redirectClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hdr := make(http.Header)
			hdr.Set("Location", "http://169.254.169.254/latest/meta-data")
			return &http.Response{
				StatusCode: http.StatusFound,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     hdr,
				Request:    r,
			}, nil
		}),
	}
	redirDisp, _ := NewWebhookDispatcher(WebhookDispatcherConfig{
		Targets:    []WebhookTarget{{URL: "https://hooks.example.org/redir", Secret: secret}},
		HTTPClient: redirectClient,
	})
	if _, err := redirDisp.Dispatch(context.Background(), ev); !errors.Is(err, ErrOutboundURLBlocked) {
		t.Fatalf("SECURITY: SSRF redirect to metadata IP was not blocked, got err=%v", err)
	}

	// 4. Oversized webhook response body is strictly bounded to MaxResponseBytes (64 KiB)!
	var readBytes atomic.Int64
	hugeBodyClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body: &countingReadCloser{
					r:     strings.NewReader(strings.Repeat("X", 256*1024)),
					count: &readBytes,
				},
				Header:  make(http.Header),
				Request: r,
			}, nil
		}),
	}
	capDisp, _ := NewWebhookDispatcher(WebhookDispatcherConfig{
		Targets:    []WebhookTarget{{URL: "https://hooks.example.org/huge", Secret: secret}},
		HTTPClient: hugeBodyClient,
	})
	if res, err := capDisp.Dispatch(context.Background(), ev); err != nil || len(res) != 1 || !res[0].Delivered {
		t.Fatalf("expected capped response delivery to succeed: res=%+v err=%v", res, err)
	}
	if readBytes.Load() > DefaultWebhookMaxResponseBytes {
		t.Fatalf("SECURITY: webhook dispatcher read %d bytes exceeding %d byte response cap", readBytes.Load(), DefaultWebhookMaxResponseBytes)
	}
}

type countingReadCloser struct {
	r     io.Reader
	count *atomic.Int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.count.Add(int64(n))
	return n, err
}

func (c *countingReadCloser) Close() error { return nil }

func TestWebhookPOSTRedirectBlockedConcurrencyRedactionAndInflightDedup(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	entry := makeSignedCatalogEntry(t, "model", "Qwen/Webhook-Audit", "", "rev1", 0, catalog.UpstreamAlive, priv)
	ev, err := BuildWebhookEvent(WebhookEventArchiveVerified, entry, "https://openface.co", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	secret := "whsec_audit_test"

	// 1. 307 and 308 redirects to another HTTPS host MUST be blocked without forwarding body/signature,
	//    even when a custom HTTPClient supplies its own permissive CheckRedirect!
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		var targetHits atomic.Int32
		redirClient := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return nil },
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "evil.example.org" {
					targetHits.Add(1)
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("leaked")), Header: make(http.Header), Request: r}, nil
				}
				hdr := make(http.Header)
				hdr.Set("Location", "https://evil.example.org/steal")
				return &http.Response{
					StatusCode: status,
					Body:       io.NopCloser(strings.NewReader("")),
					Header:     hdr,
					Request:    r,
				}, nil
			}),
		}
		disp, err := NewWebhookDispatcher(WebhookDispatcherConfig{
			Targets:    []WebhookTarget{{URL: "https://hooks.example.org/openface", Secret: secret}},
			HTTPClient: redirClient,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := disp.Dispatch(context.Background(), ev); !errors.Is(err, ErrOutboundURLBlocked) {
			t.Fatalf("SECURITY: HTTP %d POST webhook redirect expected ErrOutboundURLBlocked, got %v", status, err)
		}
		if targetHits.Load() != 0 {
			t.Fatalf("SECURITY: HTTP %d redirect forwarded POST body to evil.example.org (%d hits)", status, targetHits.Load())
		}
	}

	// 2. GET helper newSafeOutboundHTTPClient MUST wrap customClient.CheckRedirect (cannot bypass SSRF guard!).
	permissiveCustom := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return nil },
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hdr := make(http.Header)
			hdr.Set("Location", "http://169.254.169.254/latest/meta-data")
			return &http.Response{
				StatusCode: http.StatusFound,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     hdr,
				Request:    r,
			}, nil
		}),
	}
	safeGetClient, cleanup := newSafeOutboundHTTPClient(2*time.Second, false, permissiveCustom)
	defer cleanup()
	if resp, err := safeGetClient.Get("https://gateway.example.org/ipns/test"); err == nil {
		resp.Body.Close()
		t.Fatal("SECURITY: customClient.CheckRedirect bypassed SSRF redirect guard")
	} else if !errors.Is(err, ErrOutboundURLBlocked) {
		t.Fatalf("expected ErrOutboundURLBlocked from wrapped customClient.CheckRedirect, got %v", err)
	}

	// 3. Query string and fragment secrets MUST be redacted from errors and TargetURL!
	secretToken := "SUPER_SECRET_WEBHOOK_QUERY_TOKEN_999"
	errClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/neterr" {
				return nil, errors.New("connection refused")
			}
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Body:       io.NopCloser(strings.NewReader("err")),
				Header:     make(http.Header),
				Request:    r,
			}, nil
		}),
	}
	redactDisp, _ := NewWebhookDispatcher(WebhookDispatcherConfig{
		Targets: []WebhookTarget{
			{URL: "https://hooks.example.org/status500?token=" + secretToken + "#fragsecret", Secret: secret},
			{URL: "https://hooks.example.org/neterr?token=" + secretToken + "#fragsecret", Secret: secret},
		},
		HTTPClient: errClient,
	})
	resRedact, derr := redactDisp.Dispatch(context.Background(), ev)
	if derr == nil {
		t.Fatal("expected error from failing webhook targets")
	}
	if strings.Contains(derr.Error(), secretToken) || strings.Contains(derr.Error(), "fragsecret") {
		t.Fatalf("SECURITY: webhook error leaked secret query/fragment: %v", derr)
	}
	for _, r := range resRedact {
		if strings.Contains(r.TargetURL, secretToken) || strings.Contains(r.TargetURL, "fragsecret") {
			t.Fatalf("SECURITY: webhook result TargetURL leaked query/fragment: %q", r.TargetURL)
		}
		if r.Err != nil && (strings.Contains(r.Err.Error(), secretToken) || strings.Contains(r.Err.Error(), "fragsecret")) {
			t.Fatalf("SECURITY: webhook result Err leaked query/fragment: %v", r.Err)
		}
	}

	// 4. Bounded concurrent dispatch across targets: slow target #1 must NOT starve fast target #2!
	var fastDoneBeforeSlow atomic.Bool
	slowGate := make(chan struct{})
	fastDone := make(chan struct{})
	concurrentClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/slow" {
				select {
				case <-fastDone:
					fastDoneBeforeSlow.Store(true)
				case <-time.After(2 * time.Second):
				}
				<-slowGate
			} else {
				close(fastDone)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("ok")),
				Header:     make(http.Header),
				Request:    r,
			}, nil
		}),
	}
	concDisp, _ := NewWebhookDispatcher(WebhookDispatcherConfig{
		Targets: []WebhookTarget{
			{URL: "https://hooks.example.org/slow", Secret: secret},
			{URL: "https://hooks.example.org/fast", Secret: secret},
		},
		HTTPClient: concurrentClient,
	})
	close(slowGate)
	concRes, concErr := concDisp.Dispatch(context.Background(), ev)
	if concErr != nil || len(concRes) != 2 || !concRes[0].Delivered || !concRes[1].Delivered {
		t.Fatalf("concurrent webhook dispatch failed: res=%+v err=%v", concRes, concErr)
	}
	if !fastDoneBeforeSlow.Load() {
		t.Fatal("expected fast target #2 to execute concurrently without waiting for slow target #1")
	}

	// 5. In-flight dedup: 8 simultaneous Dispatch calls for the same slow webhook event trigger STRICTLY 1 HTTP call!
	var inflightCalls atomic.Int32
	deduper, err := NewBroadcastDeduper(filepath.Join(t.TempDir(), "inflight-dedup.json"))
	if err != nil {
		t.Fatal(err)
	}
	inflightClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			inflightCalls.Add(1)
			time.Sleep(120 * time.Millisecond)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("ok")),
				Header:     make(http.Header),
				Request:    r,
			}, nil
		}),
	}
	inflightDisp, _ := NewWebhookDispatcher(WebhookDispatcherConfig{
		Targets:    []WebhookTarget{{URL: "https://hooks.example.org/dedup", Secret: secret}},
		Deduper:    deduper,
		HTTPClient: inflightClient,
	})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := inflightDisp.Dispatch(context.Background(), ev); err != nil {
				t.Errorf("concurrent dispatch error: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := inflightCalls.Load(); got != 1 {
		t.Fatalf("expected strictly 1 outbound HTTP call across 8 concurrent dispatches, got %d", got)
	}
}

func TestRedactWebhookURLMalformedCredentials(t *testing.T) {
	cases := []struct {
		raw          string
		mustNotHave  []string
		wantContains string
	}{
		{
			raw:          "https://user:secret_pass@bad host/hook?token=abc",
			mustNotHave:  []string{"user", "secret_pass", "token=abc", "@"},
			wantContains: "https://bad host/hook",
		},
		{
			raw:          "https://user:p?ss@bad host/hook?token=abc#frag",
			mustNotHave:  []string{"user", "p?ss", "token=abc", "frag", "@"},
			wantContains: "https://bad host/hook",
		},
		{
			raw:          "user:secret_pass@bad host/hook?token=abc",
			mustNotHave:  []string{"user", "secret_pass", "token=abc", "@"},
			wantContains: "bad host/hook",
		},
		{
			raw:          "//user:secret_pass@bad host/hook#fragsecret",
			mustNotHave:  []string{"user", "secret_pass", "fragsecret", "@"},
			wantContains: "//bad host/hook",
		},
		{
			raw:          "https://user:secret_pass@bad host?token=abc",
			mustNotHave:  []string{"user", "secret_pass", "token=abc", "@"},
			wantContains: "https://bad host",
		},
		{
			raw:          "https://user:secret_pass@hooks.example.org/hook?token=abc#frag",
			mustNotHave:  []string{"user", "secret_pass", "token=abc", "frag", "@"},
			wantContains: "https://hooks.example.org/hook",
		},
	}
	for _, tc := range cases {
		got := RedactWebhookURL(tc.raw)
		for _, forbidden := range tc.mustNotHave {
			if strings.Contains(got, forbidden) {
				t.Errorf("SECURITY: RedactWebhookURL(%q) = %q leaked %q", tc.raw, got, forbidden)
			}
		}
		if got != tc.wantContains {
			t.Errorf("RedactWebhookURL(%q) = %q, want %q", tc.raw, got, tc.wantContains)
		}
	}
}

func TestWebhookDispatcherSingleflightFailurePropagatesToConcurrentWaiters(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	entry := makeSignedCatalogEntry(t, "model", "Qwen/Singleflight-Fail", "", "rev1", 0, catalog.UpstreamAlive, priv)
	ev, err := BuildWebhookEvent(WebhookEventArchiveVerified, entry, "https://openface.co", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	var failMode atomic.Bool
	failMode.Store(true)
	started := make(chan struct{}, 1)
	release := make(chan struct{})

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			n := calls.Add(1)
			if n == 1 {
				started <- struct{}{}
				<-release
			}
			if failMode.Load() {
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Body:       io.NopCloser(strings.NewReader("upstream down")),
					Header:     make(http.Header),
					Request:    r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("ok")),
				Header:     make(http.Header),
				Request:    r,
			}, nil
		}),
	}
	deduper, err := NewBroadcastDeduper(filepath.Join(t.TempDir(), "sf-dedup.json"))
	if err != nil {
		t.Fatal(err)
	}
	disp, err := NewWebhookDispatcher(WebhookDispatcherConfig{
		Targets:    []WebhookTarget{{URL: "https://hooks.example.org/singleflight", Secret: "whsec_sf"}},
		Deduper:    deduper,
		HTTPClient: client,
	})
	if err != nil {
		t.Fatal(err)
	}

	const concurrency = 6
	type outcome struct {
		res []WebhookDeliveryResult
		err error
	}
	outcomes := make([]outcome, concurrency)
	var wg sync.WaitGroup
	// Launch Goroutine A first and wait until it is inside HTTP RoundTrip so waiters deterministically coalesce.
	wg.Add(1)
	go func() {
		defer wg.Done()
		res, err := disp.Dispatch(context.Background(), ev)
		outcomes[0] = outcome{res: res, err: err}
	}()
	<-started

	for i := 1; i < concurrency; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, err := disp.Dispatch(context.Background(), ev)
			outcomes[idx] = outcome{res: res, err: err}
		}(i)
	}
	// Give waiters a moment to attach to the singleflight call before releasing Goroutine A's HTTP 500.
	time.Sleep(40 * time.Millisecond)
	close(release)
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("expected strictly 1 HTTP call while coalescing concurrent failures, got %d", got)
	}
	for i, out := range outcomes {
		if out.err == nil {
			t.Fatalf("waiter %d: expected non-nil error when leader returned HTTP 500, got nil (res=%+v)", i, out.res)
		}
		if len(out.res) != 1 || out.res[0].Delivered || out.res[0].StatusCode != http.StatusInternalServerError || out.res[0].Err == nil {
			t.Fatalf("waiter %d: expected Delivered=false StatusCode=500 Err!=nil, got %+v", i, out.res)
		}
	}

	// Because the failed attempt was NOT marked in deduper, a subsequent retry succeeds cleanly!
	failMode.Store(false)
	retryRes, retryErr := disp.Dispatch(context.Background(), ev)
	if retryErr != nil || len(retryRes) != 1 || !retryRes[0].Delivered || retryRes[0].StatusCode != http.StatusOK {
		t.Fatalf("expected retry after failure to succeed, got res=%+v err=%v", retryRes, retryErr)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected 2 total HTTP calls (1 failed + 1 retry), got %d", got)
	}
}
