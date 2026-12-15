package syndicate

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/fastfetch"
)

const (
	// WebhookEventArchiveVerified fires when a verified archive is published/indexed.
	WebhookEventArchiveVerified = "archive.verified"
	// WebhookEventArchiveRescued fires when an archived repo is confirmed deleted/gated upstream.
	WebhookEventArchiveRescued = "archive.rescued"

	// HeaderWebhookEvent carries the canonical OpenFace webhook event type.
	HeaderWebhookEvent = "X-OpenFace-Event"
	// HeaderWebhookDelivery carries the deterministic idempotent delivery/event ID.
	HeaderWebhookDelivery = "X-OpenFace-Delivery"
	// HeaderWebhookSignature carries the HMAC-SHA256 signature ("sha256=<64-hex>").
	HeaderWebhookSignature = "X-OpenFace-Signature-256"

	// DefaultWebhookTimeout bounds each outbound webhook HTTP roundtrip.
	DefaultWebhookTimeout = 8 * time.Second
	// DefaultWebhookMaxResponseBytes caps outbound webhook response body drains (64 KiB).
	DefaultWebhookMaxResponseBytes int64 = 64 * 1024
	// maxWebhookTargetConcurrency caps parallel target deliveries inside one Dispatch call.
	maxWebhookTargetConcurrency = 8
)

var (
	// ErrOutboundURLBlocked indicates an outbound HTTP/HTTPS URL violated scheme or SSRF policy.
	ErrOutboundURLBlocked = errors.New("syndicate: outbound URL blocked by security policy")
)

// WebhookEvent is the canonical JSON payload delivered to signed OpenFace webhook subscribers.
type WebhookEvent struct {
	Event        string `json:"event"`
	EventID      string `json:"event_id"`
	Timestamp    string `json:"timestamp"`
	BaseURL      string `json:"base_url"`
	RepoType     string `json:"repo_type"`
	RepoID       string `json:"repo_id"`
	Revision     string `json:"revision"`
	InfoHashV2   string `json:"infohash_v2"`
	SizeBytes    int64  `json:"size_bytes"`
	Tier         int    `json:"tier"`
	VerifiedOrg  bool   `json:"verified_org"`
	Rescued      bool   `json:"rescued"`
	CanonicalURL string `json:"canonical_url"`
	TorrentURL   string `json:"torrent_url"`
	MagnetURI    string `json:"magnet_uri"`
}

// WebhookTarget configures one signed webhook endpoint.
type WebhookTarget struct {
	URL    string
	Secret string
}

// WebhookDispatcherConfig configures a WebhookDispatcher.
type WebhookDispatcherConfig struct {
	Targets            []WebhookTarget
	DisableOutbound    bool          // MUST be true on .onion mirrors to prevent clearnet leaks
	OnionDisabled      bool          // Alias for DisableOutbound
	AllowInsecureLocal bool          // Opt-in ONLY for unit tests
	Timeout            time.Duration // Defaults to 8s
	MaxResponseBytes   int64         // Defaults to 64 KiB
	Deduper            *BroadcastDeduper
	HTTPClient         *http.Client // Optional test override (still URL-validated & redirect-guarded)
}

// WebhookDeliveryResult reports the outcome of delivering one event to one target.
type WebhookDeliveryResult struct {
	TargetURL  string
	EventID    string
	StatusCode int
	Delivered  bool
	Skipped    bool
	Err        error
}

type webhookInflightCall struct {
	done       chan struct{}
	delivered  bool
	statusCode int
	err        error
}

// WebhookDispatcher sends HMAC-SHA256-signed webhook notifications with SSRF protection,
// .onion outbound blocking, bounded response caps, bounded concurrent target delivery,
// and idempotent BroadcastDeduper + singleflight in-flight deduplication tracking.
type WebhookDispatcher struct {
	cfg        WebhookDispatcherConfig
	inflightMu sync.Mutex
	inflight   map[string]*webhookInflightCall
}

// NewWebhookDispatcher constructs a WebhookDispatcher with safe defaults.
func NewWebhookDispatcher(cfg WebhookDispatcherConfig) (*WebhookDispatcher, error) {
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultWebhookTimeout
	}
	if cfg.MaxResponseBytes <= 0 || cfg.MaxResponseBytes > DefaultWebhookMaxResponseBytes {
		cfg.MaxResponseBytes = DefaultWebhookMaxResponseBytes
	}
	return &WebhookDispatcher{
		cfg:      cfg,
		inflight: make(map[string]*webhookInflightCall),
	}, nil
}

// RedactWebhookURL strips embedded userinfo, query parameters, and fragments from rawURL
// so bearer/token query strings and credentials never leak into logs or error messages,
// even when rawURL is malformed and fails url.Parse.
func RedactWebhookURL(rawURL string) string {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		// Strip any userinfo@ inside the authority BEFORE truncating query/fragment.
		if schemeEnd := strings.Index(s, "://"); schemeEnd >= 0 {
			authStart := schemeEnd + 3
			authEnd := len(s)
			if slash := strings.IndexByte(s[authStart:], '/'); slash >= 0 {
				authEnd = authStart + slash
			}
			if at := strings.LastIndexByte(s[authStart:authEnd], '@'); at >= 0 {
				s = s[:authStart] + s[authStart+at+1:]
			}
		} else if strings.HasPrefix(s, "//") {
			authEnd := len(s)
			if slash := strings.IndexByte(s[2:], '/'); slash >= 0 {
				authEnd = 2 + slash
			}
			if at := strings.LastIndexByte(s[2:authEnd], '@'); at >= 0 {
				s = "//" + s[2+at+1:]
			}
		} else {
			authEnd := len(s)
			if slash := strings.IndexByte(s, '/'); slash >= 0 {
				authEnd = slash
			}
			if at := strings.LastIndexByte(s[:authEnd], '@'); at >= 0 {
				s = s[at+1:]
			}
		}
		if idx := strings.IndexAny(s, "?#"); idx >= 0 {
			s = s[:idx]
		}
		return s
	}
	clean := url.URL{
		Scheme: u.Scheme,
		Host:   u.Host,
		Path:   u.Path,
	}
	return clean.String()
}

func redactURLError(err error) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return &url.Error{
			Op:  ue.Op,
			URL: RedactWebhookURL(ue.URL),
			Err: ue.Err,
		}
	}
	return err
}

// BuildWebhookEvent constructs a deterministic WebhookEvent for a verified catalog.Entry.
func BuildWebhookEvent(eventType string, entry catalog.Entry, baseURL string, now time.Time) (WebhookEvent, error) {
	m := entry.Manifest
	repoID := strings.Trim(strings.TrimSpace(m.RepoID), "/")
	if repoID == "" {
		return WebhookEvent{}, errors.New("syndicate: webhook entry missing repo_id")
	}
	ih2 := strings.ToLower(strings.TrimSpace(m.InfoHashV2))
	if !isLowerHex(ih2, 64) {
		return WebhookEvent{}, fmt.Errorf("syndicate: webhook entry invalid infohash_v2 %q", m.InfoHashV2)
	}
	repoType := normalizedRepoType(m.RepoType)
	rescued := catalog.IsRescuedUpstream(entry.UpstreamStatus)

	evType := strings.TrimSpace(eventType)
	if evType == "" {
		if rescued {
			evType = WebhookEventArchiveRescued
		} else {
			evType = WebhookEventArchiveVerified
		}
	}
	if evType != WebhookEventArchiveVerified && evType != WebhookEventArchiveRescued {
		return WebhookEvent{}, fmt.Errorf("syndicate: unsupported webhook event type %q", evType)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	base := normalizeBaseURL(baseURL)
	idSum := sha256.Sum256([]byte(evType + "|" + repoType + "|" + repoID + "|" + strings.TrimSpace(m.Subset) + "|" + strings.TrimSpace(m.Revision) + "|" + ih2))
	eventID := "ofwh_" + hex.EncodeToString(idSum[:16])

	return WebhookEvent{
		Event:        evType,
		EventID:      eventID,
		Timestamp:    now.Format(time.RFC3339),
		BaseURL:      base,
		RepoType:     repoType,
		RepoID:       repoID,
		Revision:     strings.TrimSpace(m.Revision),
		InfoHashV2:   ih2,
		SizeBytes:    m.TotalSizeBytes,
		Tier:         m.Tier,
		VerifiedOrg:  entry.VerifiedOrg || catalog.IsOfficialOrg(repoID),
		Rescued:      rescued,
		CanonicalURL: canonicalEntryURL(base, entry),
		TorrentURL:   canonicalTorrentURL(base, entry),
		MagnetURI:    canonicalMagnetURI(entry),
	}, nil
}

// SignWebhookPayload returns "sha256=" + lowercase hex(HMAC-SHA256(secret, body)).
func SignWebhookPayload(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifyWebhookSignature verifies sigHeader against body and secret in constant time
// using crypto/hmac.Equal. Fails closed on empty secret, wrong prefix, or malformed hex.
func VerifyWebhookSignature(secret string, body []byte, sigHeader string) bool {
	if secret == "" {
		return false
	}
	trimmed := strings.TrimSpace(sigHeader)
	if !strings.HasPrefix(trimmed, "sha256=") {
		return false
	}
	hexPart := strings.TrimPrefix(trimmed, "sha256=")
	if !isLowerHex(hexPart, 64) {
		return false
	}
	gotMAC, err := hex.DecodeString(hexPart)
	if err != nil || len(gotMAC) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	wantMAC := mac.Sum(nil)
	return hmac.Equal(gotMAC, wantMAC)
}

// ValidateWebhookURL checks that rawURL uses HTTPS (or HTTP only when allowInsecureLocal is true),
// carries no embedded credentials, and blocks private/loopback/CGNAT/NAT64/link-local/metadata hosts.
func ValidateWebhookURL(rawURL string, allowInsecureLocal bool) (*url.URL, error) {
	return validateOutboundHTTPSURL(rawURL, allowInsecureLocal)
}

// Dispatch delivers ev to all configured webhook targets, enforcing .onion/outbound guards,
// SSRF validation, HMAC-SHA256 signing, 8s timeout, 64 KiB response cap, and idempotent dedup.
func (d *WebhookDispatcher) Dispatch(ctx context.Context, ev WebhookEvent) ([]WebhookDeliveryResult, error) {
	if d == nil {
		return nil, errors.New("syndicate: nil webhook dispatcher")
	}
	if d.cfg.DisableOutbound || d.cfg.OnionDisabled || isOnionBaseURL(ev.BaseURL) {
		return nil, ErrOutboundDisabled
	}
	if ev.Event != WebhookEventArchiveVerified && ev.Event != WebhookEventArchiveRescued {
		return nil, fmt.Errorf("syndicate: invalid webhook event %q", ev.Event)
	}
	if strings.TrimSpace(ev.EventID) == "" {
		return nil, errors.New("syndicate: webhook event_id is required")
	}
	if len(d.cfg.Targets) == 0 {
		return nil, nil
	}

	body, err := marshalJSONNoEscape(ev)
	if err != nil {
		return nil, fmt.Errorf("syndicate: marshal webhook event: %w", err)
	}

	client, cleanup := newSafeOutboundPOSTClient(d.cfg.Timeout, d.cfg.AllowInsecureLocal, d.cfg.HTTPClient)
	defer cleanup()

	results := make([]WebhookDeliveryResult, len(d.cfg.Targets))
	errs := make([]error, len(d.cfg.Targets))

	sem := make(chan struct{}, maxWebhookTargetConcurrency)
	var wg sync.WaitGroup

	for idx, target := range d.cfg.Targets {
		wg.Add(1)
		go func(i int, tgt WebhookTarget) {
			defer wg.Done()

			rawTargetURL := strings.TrimSpace(tgt.URL)
			safeTargetURL := RedactWebhookURL(rawTargetURL)
			res := WebhookDeliveryResult{
				TargetURL: safeTargetURL,
				EventID:   ev.EventID,
			}
			if _, err := ValidateWebhookURL(rawTargetURL, d.cfg.AllowInsecureLocal); err != nil {
				res.Err = err
				results[i] = res
				errs[i] = err
				return
			}
			if tgt.Secret == "" {
				res.Err = errors.New("syndicate: webhook target missing signing secret")
				results[i] = res
				errs[i] = res.Err
				return
			}

			rawTargetSum := sha256.Sum256([]byte(rawTargetURL))
			dedupTarget := "webhook:" + ev.Event + ":" + safeTargetURL + "#" + hex.EncodeToString(rawTargetSum[:])[:16]
			inflightKey := BroadcastDedupKey(ev.RepoID, ev.Revision, ev.InfoHashV2, dedupTarget)

			d.inflightMu.Lock()
			if d.inflight == nil {
				d.inflight = make(map[string]*webhookInflightCall)
			}
			if d.cfg.Deduper != nil && d.cfg.Deduper.Has(ev.RepoID, ev.Revision, ev.InfoHashV2, dedupTarget) {
				d.inflightMu.Unlock()
				res.Delivered = true
				res.Skipped = true
				results[i] = res
				return
			}
			if existingCall, busy := d.inflight[inflightKey]; busy {
				d.inflightMu.Unlock()
				select {
				case <-existingCall.done:
					res.Delivered = existingCall.delivered
					res.StatusCode = existingCall.statusCode
					res.Err = existingCall.err
					res.Skipped = existingCall.delivered
				case <-ctx.Done():
					res.Err = ctx.Err()
				}
				results[i] = res
				errs[i] = res.Err
				return
			}
			call := &webhookInflightCall{done: make(chan struct{})}
			d.inflight[inflightKey] = call
			d.inflightMu.Unlock()

			defer func() {
				call.delivered = res.Delivered
				call.statusCode = res.StatusCode
				call.err = res.Err
				d.inflightMu.Lock()
				delete(d.inflight, inflightKey)
				d.inflightMu.Unlock()
				close(call.done)
			}()

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				res.Err = ctx.Err()
				results[i] = res
				errs[i] = res.Err
				return
			}

			opCtx, cancel := context.WithTimeout(ctx, d.cfg.Timeout)
			req, err := http.NewRequestWithContext(opCtx, http.MethodPost, rawTargetURL, bytes.NewReader(body))
			if err != nil {
				cancel()
				res.Err = fmt.Errorf("syndicate: build webhook request for %s: %w", safeTargetURL, redactURLError(err))
				results[i] = res
				errs[i] = res.Err
				return
			}
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
			req.Header.Set("User-Agent", "openface-webhook/0.4 (+https://openface.co)")
			req.Header.Set(HeaderWebhookEvent, ev.Event)
			req.Header.Set(HeaderWebhookDelivery, ev.EventID)
			req.Header.Set(HeaderWebhookSignature, SignWebhookPayload(tgt.Secret, body))

			resp, err := client.Do(req)
			if err != nil {
				cancel()
				res.Err = fmt.Errorf("syndicate: deliver webhook to %s: %w", safeTargetURL, redactURLError(err))
				results[i] = res
				errs[i] = res.Err
				return
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, d.cfg.MaxResponseBytes))
			_ = resp.Body.Close()
			cancel()

			res.StatusCode = resp.StatusCode
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				res.Delivered = true
				if d.cfg.Deduper != nil {
					if merr := d.cfg.Deduper.Mark(ev.RepoID, ev.Revision, ev.InfoHashV2, dedupTarget, ev.EventID); merr != nil {
						res.Err = merr
						errs[i] = merr
					}
				}
			} else {
				res.Err = fmt.Errorf("syndicate: webhook target %s returned HTTP %d", safeTargetURL, resp.StatusCode)
				errs[i] = res.Err
			}
			results[i] = res
		}(idx, target)
	}
	wg.Wait()

	return results, errors.Join(errs...)
}

// --- Shared SSRF-safe outbound HTTP helpers ---

// validateOutboundHTTPSURL validates an outbound HTTP(S) target against scheme, credential,
// metadata, private/loopback/CGNAT/NAT64/link-local, and local-domain SSRF policies.
func validateOutboundHTTPSURL(rawURL string, allowInsecureLocal bool) (*url.URL, error) {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		return nil, fmt.Errorf("%w: empty URL", ErrOutboundURLBlocked)
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x20 || raw[i] == 0x7f {
			return nil, fmt.Errorf("%w: URL contains disallowed whitespace or control characters", ErrOutboundURLBlocked)
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%w: malformed URL %q", ErrOutboundURLBlocked, RedactWebhookURL(rawURL))
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: URL must not contain embedded credentials", ErrOutboundURLBlocked)
	}
	scheme := strings.ToLower(u.Scheme)
	if allowInsecureLocal {
		if scheme != "https" && scheme != "http" {
			return nil, fmt.Errorf("%w: unsupported scheme %q", ErrOutboundURLBlocked, u.Scheme)
		}
	} else {
		if scheme != "https" {
			return nil, fmt.Errorf("%w: refusing non-https scheme %q", ErrOutboundURLBlocked, u.Scheme)
		}
	}

	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" {
		return nil, fmt.Errorf("%w: URL missing hostname", ErrOutboundURLBlocked)
	}
	if strings.Contains(host, "%") {
		return nil, fmt.Errorf("%w: blocked IPv6 zone identifier in host %q", ErrOutboundURLBlocked, host)
	}
	if host == "metadata.google.internal" || host == "onion" || strings.HasSuffix(host, ".onion") {
		return nil, fmt.Errorf("%w: blocked host %q", ErrOutboundURLBlocked, host)
	}
	if strings.Contains(host, ":") {
		if _, err := netip.ParseAddr(host); err != nil {
			return nil, fmt.Errorf("%w: blocked malformed/non-canonical IPv6 host %q", ErrOutboundURLBlocked, host)
		}
	}
	if fastfetch.IsNonCanonicalIPv4Literal(host) {
		return nil, fmt.Errorf("%w: blocked non-canonical numeric host %q", ErrOutboundURLBlocked, host)
	}
	if ip := fastfetch.ParseHostIP(host); ip != nil {
		if fastfetch.IsBlockedIP(ip, allowInsecureLocal) {
			return nil, fmt.Errorf("%w: blocked non-public/reserved IP %s", ErrOutboundURLBlocked, ip)
		}
	} else if !allowInsecureLocal {
		if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
			host == "local" || strings.HasSuffix(host, ".local") ||
			host == "internal" || strings.HasSuffix(host, ".internal") ||
			host == "home.arpa" || strings.HasSuffix(host, ".home.arpa") {
			return nil, fmt.Errorf("%w: blocked local/internal host %q", ErrOutboundURLBlocked, host)
		}
	}
	return u, nil
}

func strictSafeCheckRedirect(allowInsecureLocal bool) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if err := fastfetch.SafeCheckRedirect(req, via); err != nil {
			return fmt.Errorf("%w: %v", ErrOutboundURLBlocked, err)
		}
		if _, err := validateOutboundHTTPSURL(req.URL.String(), allowInsecureLocal); err != nil {
			return err
		}
		// Strip sensitive auth/signature headers on cross-origin redirects.
		if len(via) > 0 && via[0] != nil && via[0].URL != nil && !strings.EqualFold(via[0].URL.Host, req.URL.Host) {
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
			req.Header.Del(HeaderWebhookSignature)
		}
		return nil
	}
}

func noRedirectsCheckRedirect(req *http.Request, _ []*http.Request) error {
	target := ""
	if req != nil && req.URL != nil {
		target = RedactWebhookURL(req.URL.String())
	}
	return fmt.Errorf("%w: HTTP redirects are disabled for outbound POST requests (target %s)", ErrOutboundURLBlocked, target)
}

func newSafeOutboundHTTPClient(timeout time.Duration, allowInsecureLocal bool, customClient *http.Client) (*http.Client, func()) {
	if timeout <= 0 {
		timeout = DefaultWebhookTimeout
	}
	safeRedirect := strictSafeCheckRedirect(allowInsecureLocal)
	if customClient != nil {
		cp := *customClient
		if cp.Timeout <= 0 {
			cp.Timeout = timeout
		}
		origRedirect := cp.CheckRedirect
		cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if err := safeRedirect(req, via); err != nil {
				return err
			}
			if origRedirect != nil {
				return origRedirect(req, via)
			}
			return nil
		}
		return &cp, func() {}
	}
	tr := fastfetch.NewSafeTransport(allowInsecureLocal, 4)
	client := &http.Client{
		Transport:     tr,
		Timeout:       timeout,
		CheckRedirect: safeRedirect,
	}
	return client, tr.CloseIdleConnections
}

func newSafeOutboundPOSTClient(timeout time.Duration, allowInsecureLocal bool, customClient *http.Client) (*http.Client, func()) {
	if timeout <= 0 {
		timeout = DefaultWebhookTimeout
	}
	if customClient != nil {
		cp := *customClient
		if cp.Timeout <= 0 {
			cp.Timeout = timeout
		}
		cp.CheckRedirect = noRedirectsCheckRedirect
		return &cp, func() {}
	}
	tr := fastfetch.NewSafeTransport(allowInsecureLocal, 4)
	client := &http.Client{
		Transport:     tr,
		Timeout:       timeout,
		CheckRedirect: noRedirectsCheckRedirect,
	}
	return client, tr.CloseIdleConnections
}
