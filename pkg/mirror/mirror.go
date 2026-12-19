// Package mirror provides OpenFace's decentralized HTTPS mirror registry
// and automatic client failover so pulls, seeders, and mirror syncs continue
// working seamlessly even if openface.co is temporarily unavailable or blocked.
package mirror

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// PrimaryURL is the canonical primary OpenFace gateway.
const PrimaryURL = "https://openface.co"

// DefaultPerAttemptTimeout bounds how long a single failover candidate may stall before
// returning response headers when multiple mirror candidates are available.
// Once response headers arrive, the body read continues under the caller's original context.
var DefaultPerAttemptTimeout = 8 * time.Second

// minDynamicAttemptTimeout floors dynamic per-attempt deadline shares so slow TLS
// handshakes are not prematurely aborted when many mirrors exist, while still bounded
// by half the remaining caller budget on tight contexts.
var minDynamicAttemptTimeout = 1500 * time.Millisecond

// Mirror describes a public OpenFace catalog gateway / read-only mirror.
type Mirror struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Region  string `json:"region"`
	Network string `json:"network,omitempty"` // "https" (default) or "tor" (.onion v3)
	URL     string `json:"url"`
	Primary bool   `json:"primary,omitempty"`
}

// DefaultTorOnionURL is the built-in zero-DNS EU Tor v3 hidden service mirror.
const DefaultTorOnionURL = "http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion"

// DefaultStaticSnapshotURLs lists public Git-mirror static catalog snapshot URLs
// used as Tier 3 failover when openface.co HTTPS gateways are unavailable or blocked.
// Every downloaded snapshot is strictly Ed25519 witness-verified before use.
var DefaultStaticSnapshotURLs = []string{
	"https://raw.githubusercontent.com/openface-ai/openface-catalog-mirror/main/catalog.jsonl.gz",
	"https://codeberg.org/openface-ai/openface-catalog-mirror/raw/branch/main/catalog.jsonl.gz",
	"https://raw.githubusercontent.com/openface-ai/openface-catalog-mirror/main/catalog.jsonl",
	"https://codeberg.org/openface-ai/openface-catalog-mirror/raw/branch/main/catalog.jsonl",
}

// StaticSnapshotURLs returns an ordered, deduplicated list of static catalog snapshot URLs,
// combining extraCSV, OPENFACE_STATIC_SNAPSHOT_URLS, and DefaultStaticSnapshotURLs.
func StaticSnapshotURLs(extraCSV string) []string {
	out := make([]string, 0, len(DefaultStaticSnapshotURLs)+4)
	seen := make(map[string]bool, len(DefaultStaticSnapshotURLs)+4)
	add := func(raw string) {
		u := strings.TrimSpace(raw)
		if u == "" {
			return
		}
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			return
		}
		if seen[u] {
			return
		}
		seen[u] = true
		out = append(out, u)
	}
	for _, part := range strings.Split(extraCSV, ",") {
		add(part)
	}
	if envURLs := strings.TrimSpace(os.Getenv("OPENFACE_STATIC_SNAPSHOT_URLS")); envURLs != "" {
		for _, part := range strings.Split(envURLs, ",") {
			add(part)
		}
	}
	for _, u := range DefaultStaticSnapshotURLs {
		add(u)
	}
	return out
}

// DefaultDNSDomains lists OpenFace's independent DNSSEC-signed domains queried for
// `_openface.<domain>` TXT mirror bootstrap records (across independent TLDs & DNS providers).
var DefaultDNSDomains = []string{
	"openface.co",
	"openface.fi",
	"openface.cx",
}

// DefaultMirrors is the built-in multi-continent, multi-TLD HTTPS + Tor mirror roster.
var DefaultMirrors = []Mirror{
	{
		ID:      "primary-eu-fi",
		Name:    "OpenFace Primary (Helsinki)",
		Region:  "eu-north-fi",
		Network: "https",
		URL:     PrimaryURL,
		Primary: true,
	},
	{
		ID:      "mirror-fi-se",
		Name:    "OpenFace Fallback Domain (.fi · SE Stockholm)",
		Region:  "eu-north-se",
		Network: "https",
		URL:     "https://openface.fi",
	},
	{
		ID:      "mirror-cx-us",
		Name:    "OpenFace Fallback Domain (.cx · US Chicago)",
		Region:  "us-central-il",
		Network: "https",
		URL:     "https://openface.cx",
	},
	{
		ID:      "mirror-us-il",
		Name:    "OpenFace Mirror (US Chicago)",
		Region:  "us-central-il",
		Network: "https",
		URL:     "https://us.mirror.openface.co",
	},
	{
		ID:      "mirror-eu-nl",
		Name:    "OpenFace Mirror (NL Amsterdam)",
		Region:  "eu-west-nl",
		Network: "https",
		URL:     "https://nl.mirror.openface.co",
	},
	{
		ID:      "mirror-eu-nl-fi",
		Name:    "OpenFace Mirror (NL Amsterdam · .fi)",
		Region:  "eu-west-nl",
		Network: "https",
		URL:     "https://nl.mirror.openface.fi",
	},
	{
		ID:      "mirror-eu-se",
		Name:    "OpenFace Mirror (SE Stockholm)",
		Region:  "eu-north-se",
		Network: "https",
		URL:     "https://se.mirror.openface.co",
	},
	{
		ID:      "mirror-eu-nl-tor",
		Name:    "OpenFace Tor Mirror (NL Amsterdam · .onion v3)",
		Region:  "eu-west-nl",
		Network: "tor",
		URL:     DefaultTorOnionURL,
	},
}

// ListMirrors returns the built-in mirror roster plus any extra mirrors
// configured via comma-separated URLs in extraCSV (e.g. OPENFACE_EXTRA_MIRRORS).
func ListMirrors(extraCSV string) []Mirror {
	out := make([]Mirror, 0, len(DefaultMirrors)+4)
	seen := make(map[string]bool, len(DefaultMirrors)+4)
	for _, m := range DefaultMirrors {
		u := normalizeBaseURL(m.URL)
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		m.URL = u
		out = append(out, m)
	}
	idx := 1
	for _, raw := range strings.Split(extraCSV, ",") {
		u := normalizeBaseURL(raw)
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, Mirror{
			ID:     fmt.Sprintf("community-%d", idx),
			Name:   "Community Mirror",
			Region: "global",
			URL:    u,
		})
		idx++
	}
	return out
}

// BuildCandidateList builds an ordered, deduplicated list of candidate API base URLs.
// Always tries primary first, followed by any explicit extraMirrors (or OPENFACE_MIRRORS).
// When primary is empty or is an official clearnet HTTPS OpenFace gateway (openface.co,
// openface.fi, openface.cx, or their official subdomains), the built-in global HTTPS mirrors
// are automatically appended as failover endpoints. Custom non-default primaries (such as
// localhost, cleartext http://, or private mirrors) are respected without leaking traffic
// to public gateways unless extraMirrors are explicitly supplied.
func BuildCandidateList(primary string, extraMirrors []string) []string {
	p := normalizeBaseURL(primary)
	if p == "" {
		p = PrimaryURL
	}
	out := make([]string, 0, 1+len(extraMirrors)+len(DefaultMirrors))
	seen := make(map[string]bool, 8)
	add := func(raw string) {
		u := normalizeBaseURL(raw)
		key := strings.ToLower(u)
		if u == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, u)
	}

	add(p)
	for _, m := range extraMirrors {
		for _, part := range strings.Split(m, ",") {
			add(part)
		}
	}
	if envMirrors := strings.TrimSpace(os.Getenv("OPENFACE_MIRRORS")); envMirrors != "" {
		for _, part := range strings.Split(envMirrors, ",") {
			add(part)
		}
	}
	if isOfficialClearnetAPI(p) {
		for _, m := range DefaultMirrors {
			if m.Network == "tor" || strings.Contains(strings.ToLower(m.URL), ".onion") {
				continue
			}
			add(m.URL)
		}
	}
	return out
}

func computeAttemptTimeout(ctx context.Context, remainingCandidates int, hasMoreWorkAfter bool) time.Duration {
	if remainingCandidates <= 1 && !hasMoreWorkAfter {
		return 0
	}
	perAttempt := DefaultPerAttemptTimeout
	if perAttempt <= 0 {
		return 0
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return perAttempt
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return perAttempt
	}
	slots := remainingCandidates
	if hasMoreWorkAfter {
		slots++
	}
	if slots <= 1 {
		return perAttempt
	}
	share := remaining / time.Duration(slots)
	floor := minDynamicAttemptTimeout
	if half := remaining / 2; half < floor {
		floor = half
	}
	if perAttempt < floor {
		floor = perAttempt
	}
	if share < floor {
		share = floor
	}
	if share > perAttempt {
		share = perAttempt
	}
	return share
}

// cancelOnCloseReadCloser ensures an attempt's context cancel function is released once
// the caller closes resp.Body, without prematurely cancelling active body streaming.
type cancelOnCloseReadCloser struct {
	io.ReadCloser
	once   sync.Once
	cancel context.CancelFunc
}

func (c *cancelOnCloseReadCloser) Close() error {
	err := c.ReadCloser.Close()
	c.once.Do(c.cancel)
	return err
}

func doWithHeaderTimeout(ctx context.Context, client *http.Client, req *http.Request, headerTimeout time.Duration) (*http.Response, error) {
	if headerTimeout <= 0 {
		return client.Do(req.WithContext(ctx))
	}
	attemptCtx, cancel := context.WithCancel(ctx)
	var done atomic.Bool
	timer := time.AfterFunc(headerTimeout, func() {
		if done.CompareAndSwap(false, true) {
			cancel()
		}
	})
	resp, err := client.Do(req.WithContext(attemptCtx))
	won := done.CompareAndSwap(false, true)
	timer.Stop()
	if err != nil {
		cancel()
		return nil, err
	}
	if !won {
		// Timer fired concurrently just as headers arrived; attemptCtx is already canceled,
		// so fail this attempt cleanly so failover advances to the next mirror.
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		cancel()
		return nil, context.DeadlineExceeded
	}
	if resp.Body != nil {
		resp.Body = &cancelOnCloseReadCloser{ReadCloser: resp.Body, cancel: cancel}
	} else {
		cancel()
	}
	return resp, nil
}

func filterValidBases(bases []string) []string {
	out := make([]string, 0, len(bases))
	for _, b := range bases {
		if nb := normalizeBaseURL(b); nb != "" {
			out = append(out, nb)
		}
	}
	return out
}

func isRetryablePublicGetStatus(code int) bool {
	return code >= 500 ||
		code == http.StatusTooManyRequests ||
		code == http.StatusForbidden ||
		code == http.StatusUnavailableForLegalReasons
}

// GetWithFailover sends a GET request for path (e.g. "/api/v1/stats") across bases in order.
// It fails over on transport errors, header timeouts, 5xx responses, 429 rate limits,
// and censorship/WAF blocks (451/403). Non-retryable client responses (e.g. 404) are
// returned immediately from the first responsive host.
func GetWithFailover(ctx context.Context, client *http.Client, bases []string, path string) (*http.Response, string, error) {
	return GetWithHeadersFailover(ctx, client, bases, path, nil)
}

// GetWithHeadersFailover behaves like GetWithFailover while attaching optional request headers
// (for example, If-None-Match for conditional ETag caching).
func GetWithHeadersFailover(ctx context.Context, client *http.Client, bases []string, path string, headers map[string]string) (*http.Response, string, error) {
	if client == nil {
		client = http.DefaultClient
	}
	if len(bases) == 0 {
		bases = BuildCandidateList(PrimaryURL, nil)
	}
	validBases := filterValidBases(bases)
	if len(validBases) == 0 {
		return nil, "", fmt.Errorf("no valid OpenFace mirror URLs configured")
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	var lastErr error
	for i, base := range validBases {
		req, err := http.NewRequest(http.MethodGet, base+path, nil)
		if err != nil {
			lastErr = err
			continue
		}
		for hk, hv := range headers {
			if strings.TrimSpace(hk) != "" && hv != "" {
				req.Header.Set(hk, hv)
			}
		}
		attemptTimeout := computeAttemptTimeout(ctx, len(validBases)-i, false)
		resp, err := doWithHeaderTimeout(ctx, client, req, attemptTimeout)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				break
			}
			continue
		}
		// Return 2xx or non-retryable 4xx (such as 404) immediately.
		if !isRetryablePublicGetStatus(resp.StatusCode) {
			return resp, base, nil
		}
		// Retryable status (5xx / 429 / 451 / 403): return directly on the final candidate.
		if i == len(validBases)-1 {
			return resp, base, nil
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		lastErr = fmt.Errorf("GET %s%s returned HTTP %d", base, path, resp.StatusCode)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no valid OpenFace mirror URLs configured")
	}
	return nil, "", lastErr
}

// PostJSONWithFailover posts a JSON payload across bases in order, failing over on
// transport errors, header timeouts, 5xx responses, 429 rate-limit responses, or 451 blocks.
func PostJSONWithFailover(ctx context.Context, client *http.Client, bases []string, path string, body []byte) (*http.Response, string, error) {
	if client == nil {
		client = http.DefaultClient
	}
	if len(bases) == 0 {
		bases = BuildCandidateList(PrimaryURL, nil)
	}
	validBases := filterValidBases(bases)
	if len(validBases) == 0 {
		return nil, "", fmt.Errorf("no valid OpenFace mirror URLs configured")
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	var lastErr error
	for i, base := range validBases {
		req, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(body))
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		attemptTimeout := computeAttemptTimeout(ctx, len(validBases)-i, false)
		resp, err := doWithHeaderTimeout(ctx, client, req, attemptTimeout)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				break
			}
			continue
		}
		if resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusUnavailableForLegalReasons {
			return resp, base, nil
		}
		if i == len(validBases)-1 {
			return resp, base, nil
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		lastErr = fmt.Errorf("POST %s%s returned HTTP %d", base, path, resp.StatusCode)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no valid OpenFace mirror URLs configured")
	}
	return nil, "", lastErr
}

func normalizeBaseURL(raw string) string {
	u := strings.TrimRight(strings.TrimSpace(raw), "/")
	if u == "" {
		return ""
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return ""
	}
	return u
}
