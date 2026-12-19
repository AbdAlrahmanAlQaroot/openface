package mirror

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/bep44"
	"github.com/anacrolix/dht/v2/exts/getput"

	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/syndicate"
)

const (
	// Ordered failover tier labels returned in SnapshotCascadeResult.Tier.
	TierHTTPSMirror     = "https-mirror"
	TierDNSTXT          = "dns-txt"
	TierStaticGitMirror = "static-git-mirror"
	TierBEP44DHTTorrent = "bep44-dht-torrent"
	TierNostrNIP35      = "nostr-nip35"
	TierTorOnion        = "tor-onion"

	// MaxSnapshotResponseBytes bounds Tier 1/2/4/5/6 snapshot responses and uncompressed Tier 3 snapshots (512 MiB).
	MaxSnapshotResponseBytes int64 = 512 << 20
	// MaxStaticSnapshotBytes bounds Tier 3 compressed (.gz) static mirror snapshots (128 MiB).
	MaxStaticSnapshotBytes int64 = 128 << 20

	// DefaultDNSMirrorCacheTTL is the in-memory cache duration for _openface.<domain> TXT lookups.
	DefaultDNSMirrorCacheTTL = 10 * time.Minute

	// defaultTier2DNSTimeout bounds concurrent Tier 2 _openface.<domain> TXT lookups across official domains.
	defaultTier2DNSTimeout = 8 * time.Second

	catalogSnapshotAPIPath = "/api/v1/snapshot/catalog.jsonl"
)

// DefaultTorSOCKS5Addrs are the standard local Tor daemon (9050) and Tor Browser (9150) SOCKS5 ports.
var DefaultTorSOCKS5Addrs = []string{
	"127.0.0.1:9050",
	"127.0.0.1:9150",
}

// CascadeValidationError wraps a ValidateBodyFn failure so callers can distinguish
// cryptographic/integrity rejections from transport unavailability.
type CascadeValidationError struct {
	Tier      string
	SourceURL string
	Err       error
}

func (e *CascadeValidationError) Error() string {
	if e == nil || e.Err == nil {
		return "snapshot validation failed"
	}
	return e.Err.Error()
}

func (e *CascadeValidationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// SnapshotCascadeOptions configures the multi-tier zero-DNS snapshot failover cascade.
type SnapshotCascadeOptions struct {
	PrimaryAPI         string
	ExtraMirrors       []string
	Headers            map[string]string
	Client             *http.Client
	MaxBytes           int64 // Default 128 MiB
	EnableCascade      bool  // Explicitly enable cascade on official openface.co (enabled by default unless DisableZeroDNS is true)
	DisableZeroDNS     bool  // Disable Tiers 2-6 completely
	DisableDirectDNS   bool  // Suppress direct clearnet net.DefaultResolver.LookupTXT in Tier 2 (allow DoH only via opts.Client when DoHURL is set)
	ForceCascade       bool  // Allow Tiers 2-6 even for custom non-official PrimaryAPI (tests / explicit opt-in)
	DNSDomain          string
	DNSLookupOptions   syndicate.DNSLookupOptions
	StaticSnapshotURLs []string
	StaticClient       *http.Client // Optional custom client for Tier 3 (defaults to SSRF-safe fastfetch.SafeDialContext(false))
	DHTSnapshotFn      func(ctx context.Context) (body []byte, sourceURL string, err error)
	NostrSnapshotFn    func(ctx context.Context) (body []byte, sourceURL string, err error)
	TorProxyAddr       string
	TorOnionURL        string
	DetectTorFn        func(ctx context.Context) string
	TorHTTPClientFn    func(proxyAddr string) (*http.Client, error)
	ValidateBodyFn     func(body []byte, sourceURL string) error
}

// SnapshotCascadeResult describes a catalog snapshot fetched through FetchSnapshotWithCascade.
type SnapshotCascadeResult struct {
	Body        []byte
	Gzipped     bool
	Tier        string
	SourceURL   string
	ETag        string
	NotModified bool
}

type dnsMirrorCacheEntry struct {
	mirrors  []string
	record   *syndicate.DNSBootstrapRecord
	cachedAt time.Time
}

var (
	dnsMirrorCacheMu  sync.RWMutex
	dnsMirrorCache    = make(map[string]dnsMirrorCacheEntry)
	dnsMirrorCacheTTL = DefaultDNSMirrorCacheTTL
	dnsMirrorNow      = time.Now
)

// ClearDNSMirrorCache clears the in-memory 10m DNS TXT mirror discovery cache.
func ClearDNSMirrorCache() {
	dnsMirrorCacheMu.Lock()
	dnsMirrorCache = make(map[string]dnsMirrorCacheEntry)
	dnsMirrorCacheMu.Unlock()
}

func normalizeDNSDomain(domain string) string {
	dom := strings.ToLower(strings.TrimRight(strings.TrimSpace(domain), "."))
	dom = strings.TrimPrefix(dom, syndicate.DNSBootstrapLabel+".")
	if dom == "" {
		return "openface.co"
	}
	return dom
}

func cloneDNSBootstrapRecord(rec *syndicate.DNSBootstrapRecord) *syndicate.DNSBootstrapRecord {
	if rec == nil {
		return nil
	}
	cp := *rec
	if len(rec.WitnessFingerprints) > 0 {
		cp.WitnessFingerprints = append([]string(nil), rec.WitnessFingerprints...)
	}
	if len(rec.Mirrors) > 0 {
		cp.Mirrors = append([]string(nil), rec.Mirrors...)
	}
	return &cp
}

// DiscoverDNSMirrors queries `_openface.<domain>` TXT records via syndicate.LookupDNSBootstrap
// (automatically falling back to HTTPS DoH if standard DNS fails and no custom resolver/hook was set)
// with an in-memory 10-minute cache keyed by domain.
func DiscoverDNSMirrors(ctx context.Context, domain string, opts syndicate.DNSLookupOptions) ([]string, *syndicate.DNSBootstrapRecord, error) {
	if opts.DisableOutbound || opts.OnionDisabled {
		return nil, nil, syndicate.ErrOutboundDisabled
	}

	dom := normalizeDNSDomain(domain)
	if strings.HasSuffix(dom, ".onion") {
		return nil, nil, syndicate.ErrOutboundDisabled
	}

	now := dnsMirrorNow()
	dnsMirrorCacheMu.RLock()
	cached, ok := dnsMirrorCache[dom]
	dnsMirrorCacheMu.RUnlock()
	if ok && now.Sub(cached.cachedAt) < dnsMirrorCacheTTL {
		return append([]string(nil), cached.mirrors...), cloneDNSBootstrapRecord(cached.record), nil
	}

	rec, err := syndicate.LookupDNSBootstrap(ctx, dom, opts)
	if err != nil &&
		strings.TrimSpace(opts.DoHURL) == "" &&
		opts.LookupTXTFn == nil &&
		opts.Resolver == nil &&
		ctx.Err() == nil {
		dohOpts := opts
		dohOpts.DoHURL = syndicate.DefaultDoHURL
		if dohRec, dohErr := syndicate.LookupDNSBootstrap(ctx, dom, dohOpts); dohErr == nil {
			rec = dohRec
			err = nil
		}
	}
	if err != nil {
		return nil, nil, err
	}

	mirrors := append([]string(nil), rec.Mirrors...)
	dnsMirrorCacheMu.Lock()
	dnsMirrorCache[dom] = dnsMirrorCacheEntry{
		mirrors:  mirrors,
		record:   cloneDNSBootstrapRecord(rec),
		cachedAt: dnsMirrorNow(),
	}
	dnsMirrorCacheMu.Unlock()

	return append([]string(nil), mirrors...), cloneDNSBootstrapRecord(rec), nil
}

// ResolveCatalogDHTPointer resolves the signed BEP-44 mutable DHT catalog pointer
// (`openface:catalog:latest`) across Mainline BitTorrent DHT for all canonical keys
// in witnessKeys (defaulting to manifest.ResolveTrustedWitnessKeys when empty),
// returning the highest-sequence cryptographically verified payload and record.
func ResolveCatalogDHTPointer(ctx context.Context, witnessKeys []string) (*syndicate.CatalogDHTPayload, *dhtkeep.Record, error) {
	trustedMap, err := buildCanonicalWitnessMap(witnessKeys)
	if err != nil {
		return nil, nil, err
	}
	srv, err := dhtkeep.StartServer(ctx, ":0", nil)
	if err != nil {
		return nil, nil, fmt.Errorf("mirror: start dht server: %w", err)
	}
	defer srv.Close()
	return resolveCatalogDHTPointerWithServer(ctx, srv, trustedMap)
}

func buildCanonicalWitnessMap(witnessKeys []string) (map[string]bool, error) {
	if len(witnessKeys) == 0 {
		keys, _ := manifest.ResolveTrustedWitnessKeys(PrimaryURL, "")
		if len(keys) == 0 {
			keys = manifest.DefaultTrustedWitnessSet()
		}
		return keys, nil
	}
	trustedMap := make(map[string]bool, len(witnessKeys))
	for _, raw := range witnessKeys {
		k := strings.TrimSpace(raw)
		if k == "" {
			continue
		}
		pk, ok := manifest.ParseCanonicalEd25519PublicKey(k)
		if !ok {
			return nil, fmt.Errorf("mirror: invalid or small-order Ed25519 witness key %q", raw)
		}
		trustedMap[hex.EncodeToString(pk[:])] = true
	}
	if len(trustedMap) == 0 {
		return nil, errors.New("mirror: no valid canonical Ed25519 witness keys provided")
	}
	return trustedMap, nil
}

func resolveCatalogDHTPointerWithServer(ctx context.Context, srv *dht.Server, trustedMap map[string]bool) (*syndicate.CatalogDHTPayload, *dhtkeep.Record, error) {
	if srv == nil {
		return nil, nil, errors.New("mirror: nil dht server")
	}
	parsed := manifest.PreparseTrustedKeys(trustedMap)
	if len(parsed) == 0 {
		return nil, nil, errors.New("mirror: no valid canonical Ed25519 witness keys provided")
	}

	salt := []byte(syndicate.CatalogDHTSalt)
	var (
		mu          sync.Mutex
		bestPayload *syndicate.CatalogDHTPayload
		bestRec     *dhtkeep.Record
		wg          sync.WaitGroup
	)
	for pk := range parsed {
		pk := pk
		wg.Add(1)
		go func() {
			defer wg.Done()
			target := bep44.MakeMutableTarget(pk, salt)
			res, _, err := getput.Get(ctx, target, srv, nil, salt)
			if err != nil || !res.Mutable {
				return
			}
			cand := &dhtkeep.Record{
				PublicKeyHex: hex.EncodeToString(pk[:]),
				SaltHex:      hex.EncodeToString(salt),
				Seq:          res.Seq,
				SigHex:       hex.EncodeToString(res.Sig[:]),
				ValueBencHex: hex.EncodeToString([]byte(res.V)),
			}
			payload, _, verr := syndicate.VerifyCatalogDHTRecord(cand, trustedMap)
			if verr != nil {
				return
			}
			mu.Lock()
			if bestRec == nil || cand.Seq > bestRec.Seq {
				bestRec = cand
				bestPayload = payload
			}
			mu.Unlock()
		}()
	}
	wg.Wait()

	if bestRec == nil || bestPayload == nil {
		return nil, nil, fmt.Errorf("mirror: no verified BEP-44 catalog record found on DHT for salt %q", syndicate.CatalogDHTSalt)
	}
	return bestPayload, bestRec, nil
}

// DetectLocalTorProxy probes local Tor SOCKS5 ports (127.0.0.1:9050 and 127.0.0.1:9150)
// and returns a socks5h:// URL if a local Tor listener is accepting connections.
func DetectLocalTorProxy(ctx context.Context) string {
	for _, addr := range DefaultTorSOCKS5Addrs {
		if ctx.Err() != nil {
			return ""
		}
		d := net.Dialer{Timeout: 250 * time.Millisecond}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			_ = conn.Close()
			return "socks5h://" + addr
		}
	}
	return ""
}

// NewTorSOCKS5Client constructs an *http.Client that routes all HTTP traffic and DNS
// resolution through proxyAddr using socks5h:// remote DNS resolution, with a
// redirect policy that forbids leaving .onion hidden services.
// Any returned error strictly redacts embedded proxy credentials via fastfetch.RedactProxyURL.
func NewTorSOCKS5Client(proxyAddr string, timeout time.Duration) (*http.Client, error) {
	raw := strings.TrimSpace(proxyAddr)
	if raw == "" {
		return nil, errors.New("mirror: empty Tor SOCKS5 proxy address")
	}
	if !strings.Contains(raw, "://") {
		raw = "socks5h://" + raw
	}
	u, err := fastfetch.ValidateProxyURL(raw)
	if err != nil {
		return nil, fmt.Errorf("mirror: invalid Tor SOCKS5 proxy %q: %w", fastfetch.RedactProxyURL(proxyAddr), err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "socks5h" && scheme != "socks5" {
		return nil, fmt.Errorf("mirror: unsupported Tor proxy scheme %q in %q (expected socks5h)", u.Scheme, fastfetch.RedactProxyURL(proxyAddr))
	}
	// Always force socks5h so hostname resolution never leaks over local clearnet DNS.
	u.Scheme = "socks5h"

	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	tr, err := fastfetch.NewSafeTransportWithProxyOptions(false, 4, u.String())
	if err != nil {
		return nil, fmt.Errorf("mirror: build Tor SOCKS5 transport for %q: %w", fastfetch.RedactProxyURL(proxyAddr), err)
	}
	tr.ResponseHeaderTimeout = 30 * time.Second
	tr.IdleConnTimeout = 30 * time.Second
	return &http.Client{
		Transport:     tr,
		Timeout:       timeout,
		CheckRedirect: safeTorOnionRedirect,
	}, nil
}

func safeTorOnionRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("mirror: stopped after 10 Tor redirects")
	}
	scheme := strings.ToLower(req.URL.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("mirror: blocked Tor redirect to unsupported scheme %q", req.URL.Scheme)
	}
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(req.URL.Hostname())), ".")
	if !strings.HasSuffix(host, ".onion") || len(host) <= len(".onion") {
		return fmt.Errorf("mirror: blocked Tor .onion redirect to clearnet host %q", host)
	}
	return nil
}

func isOfficialClearnetAPI(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	return host == "openface.co" || strings.HasSuffix(host, ".openface.co") ||
		host == "openface.fi" || strings.HasSuffix(host, ".openface.fi") ||
		host == "openface.cx" || strings.HasSuffix(host, ".openface.cx")
}

func staticSnapshotByteLimit(rawURL string, maxBytes int64) int64 {
	limit := MaxStaticSnapshotBytes
	pathLower := strings.ToLower(strings.TrimSpace(rawURL))
	if parsed, err := url.Parse(rawURL); err == nil && parsed.Path != "" {
		pathLower = strings.ToLower(parsed.Path)
	}
	if !strings.HasSuffix(pathLower, ".gz") {
		limit = MaxSnapshotResponseBytes
	}
	if maxBytes > 0 && maxBytes < limit {
		limit = maxBytes
	}
	return limit
}

func officialDNSBootstrapDomains(primary string) []string {
	var out []string
	seen := make(map[string]bool, len(DefaultDNSDomains)+1)
	add := func(dom string) {
		d := normalizeDNSDomain(dom)
		if d == "" || seen[d] {
			return
		}
		seen[d] = true
		out = append(out, d)
	}
	if u, err := url.Parse(strings.TrimSpace(primary)); err == nil {
		h := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
		switch {
		case h == "openface.fi" || strings.HasSuffix(h, ".openface.fi"):
			add("openface.fi")
		case h == "openface.cx" || strings.HasSuffix(h, ".openface.cx"):
			add("openface.cx")
		case h == "openface.co" || strings.HasSuffix(h, ".openface.co"):
			add("openface.co")
		}
	}
	for _, dom := range DefaultDNSDomains {
		add(dom)
	}
	return out
}

func isOnionURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	return strings.HasSuffix(host, ".onion") && len(host) > len(".onion")
}

func isGzipMagic(b []byte) bool {
	return len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b
}

func shouldRunExtendedTiers(opts SnapshotCascadeOptions, primary string) bool {
	if opts.DisableZeroDNS {
		return false
	}
	if opts.ForceCascade {
		return true
	}
	// CRITICAL SECURITY: NEVER run Tiers 2-6 for custom/private/localhost or .onion URLs
	// unless ForceCascade is explicitly set (prevents leaking private/Tor traffic to clearnet).
	if !isOfficialClearnetAPI(primary) {
		return false
	}
	return true
}

func readBodyBounded(r io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("snapshot response exceeds %d byte safety limit", limit)
	}
	return body, nil
}

func hasEnvProxyConfigured() bool {
	for _, key := range []string{
		"HTTPS_PROXY", "https_proxy",
		"HTTP_PROXY", "http_proxy",
		"ALL_PROXY", "all_proxy",
		"OPENFACE_PROXY", "OPENFACE_CATALOG_PROXY",
	} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			return true
		}
	}
	return false
}

// hasExplicitProxyOrDialer reports whether outbound proxy routing is active via environment
// proxy variables or an explicit proxy / custom dialer configured on client.Transport.
func hasExplicitProxyOrDialer(client *http.Client) bool {
	if hasEnvProxyConfigured() {
		return true
	}
	if client == nil || client.Transport == nil {
		return false
	}
	tr, ok := client.Transport.(*http.Transport)
	if !ok {
		return false
	}
	if tr.Proxy != nil {
		probeReq, err := http.NewRequest(http.MethodGet, PrimaryURL, nil)
		if err == nil {
			if pURL, perr := tr.Proxy(probeReq); perr != nil || pURL != nil {
				return true
			}
		}
		return false
	}
	// Proxy == nil with an explicit custom dialer matches SOCKS5/SOCKS5h transports
	// (including fastfetch.NewSafeTransportWithProxyOptions for socks5:// and socks5h://).
	return tr.DialContext != nil || tr.Dial != nil || tr.DialTLSContext != nil || tr.DialTLS != nil
}

func newSafeStaticMirrorClient() (*http.Client, func(), error) {
	tr, err := fastfetch.NewSafeTransportWithProxyOptions(false, 4, "")
	if err != nil {
		return nil, func() {}, err
	}
	tr.ResponseHeaderTimeout = 20 * time.Second
	tr.IdleConnTimeout = 30 * time.Second
	client := &http.Client{
		Transport:     tr,
		CheckRedirect: fastfetch.SafeCheckRedirect,
		Timeout:       30 * time.Second,
	}
	return client, func() { tr.CloseIdleConnections() }, nil
}

func newDefaultCascadeHTTPClient(primary string) (*http.Client, func()) {
	allowLocal := false
	var allowedHosts []string
	if !isOfficialClearnetAPI(primary) {
		allowLocal = true
		if u, err := url.Parse(primary); err == nil && u.Hostname() != "" {
			allowedHosts = append(allowedHosts, u.Hostname())
		}
	}
	c := fastfetch.NewSafeClient(allowLocal, 4, allowedHosts...)
	c.Timeout = 60 * time.Second
	return c, func() { c.CloseIdleConnections() }
}

// FetchSnapshotWithCascade fetches the OpenFace catalog snapshot through an ordered
// multi-tier failover cascade:
//   - Tier 1 (https-mirror): Primary API + built-in/extra HTTPS mirrors
//   - Tier 2 (dns-txt): Newly discovered HTTPS mirrors from _openface.<domain> TXT (DNS/DoH)
//   - Tier 3 (static-git-mirror): Static catalog.jsonl.gz (128 MiB cap) or catalog.jsonl (512 MiB cap) on GitHub/Codeberg/configured mirrors
//   - Tier 4 (bep44-dht-torrent): Optional BEP-44 Mainline DHT + BitTorrent snapshot callback
//   - Tier 5 (nostr-nip35): Optional Nostr NIP-35 snapshot callback
//   - Tier 6 (tor-onion): Local Tor SOCKS5h fallback to the pinned .onion v3 mirror
//
// Tiers 2-6 are strictly suppressed whenever PrimaryAPI is a custom non-official URL
// (such as localhost or a private mirror) unless ForceCascade is explicitly set.
func FetchSnapshotWithCascade(ctx context.Context, opts SnapshotCascadeOptions) (SnapshotCascadeResult, error) {
	primary := normalizeBaseURL(opts.PrimaryAPI)
	if primary == "" {
		primary = PrimaryURL
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = MaxSnapshotResponseBytes
	}
	cascadeAllowed := shouldRunExtendedTiers(opts, primary)

	httpClient := opts.Client
	if httpClient == nil {
		var cleanupHTTP func()
		httpClient, cleanupHTTP = newDefaultCascadeHTTPClient(primary)
		defer cleanupHTTP()
	}

	var (
		lastErr       error
		validationErr *CascadeValidationError
	)

	handleHTTPResp := func(resp *http.Response, winner, tier string, limit int64) (SnapshotCascadeResult, bool) {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotModified {
			return SnapshotCascadeResult{
				Tier:        tier,
				SourceURL:   winner,
				ETag:        strings.TrimSpace(resp.Header.Get("ETag")),
				NotModified: true,
			}, true
		}
		if resp.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			lastErr = fmt.Errorf("catalog snapshot HTTP %d from %s", resp.StatusCode, winner)
			return SnapshotCascadeResult{}, false
		}
		body, rerr := readBodyBounded(resp.Body, limit)
		if rerr != nil {
			verr := &CascadeValidationError{Tier: tier, SourceURL: winner, Err: rerr}
			validationErr = verr
			lastErr = verr
			return SnapshotCascadeResult{}, false
		}
		if opts.ValidateBodyFn != nil {
			if err := opts.ValidateBodyFn(body, winner); err != nil {
				verr := &CascadeValidationError{Tier: tier, SourceURL: winner, Err: err}
				validationErr = verr
				lastErr = verr
				return SnapshotCascadeResult{}, false
			}
		}
		return SnapshotCascadeResult{
			Body:      body,
			Gzipped:   isGzipMagic(body),
			Tier:      tier,
			SourceURL: winner,
			ETag:      strings.TrimSpace(resp.Header.Get("ETag")),
		}, true
	}

	// Tier 1 & Tier 2 helper: iterates candidates individually so a captive-portal HTTP 200
	// or ValidateBodyFn failure on candidate 0 automatically falls through to candidates 1..N,
	// and marks each base in triedBases only when actually attempted.
	triedBases := make(map[string]bool, 8)
	tryBases := func(bases []string, tier string, hasMoreTiers bool) (SnapshotCascadeResult, bool) {
		validBases := filterValidBases(bases)
		pending := make([]string, 0, len(validBases))
		seenPending := make(map[string]bool, len(validBases))
		for _, base := range validBases {
			key := strings.ToLower(base)
			if triedBases[key] || seenPending[key] {
				continue
			}
			seenPending[key] = true
			pending = append(pending, base)
		}
		for i, base := range pending {
			if ctx.Err() != nil {
				break
			}
			triedBases[strings.ToLower(base)] = true

			req, err := http.NewRequest(http.MethodGet, base+catalogSnapshotAPIPath, nil)
			if err != nil {
				lastErr = fastfetch.RedactURLError(err)
				continue
			}
			for hk, hv := range opts.Headers {
				if strings.TrimSpace(hk) != "" && hv != "" {
					req.Header.Set(hk, hv)
				}
			}
			attemptTimeout := computeAttemptTimeout(ctx, len(pending)-i, hasMoreTiers)
			resp, err := doWithHeaderTimeout(ctx, httpClient, req, attemptTimeout)
			if err != nil {
				lastErr = fastfetch.RedactURLError(err)
				if ctx.Err() != nil {
					break
				}
				continue
			}
			if res, ok := handleHTTPResp(resp, base, tier, maxBytes); ok {
				return res, true
			}
		}
		return SnapshotCascadeResult{}, false
	}

	// Tier 1: HTTPS mirrors with per-candidate validation failover.
	tier1Candidates := BuildCandidateList(primary, opts.ExtraMirrors)
	if res, ok := tryBases(tier1Candidates, TierHTTPSMirror, cascadeAllowed); ok {
		return res, nil
	}

	if !cascadeAllowed || ctx.Err() != nil {
		if validationErr != nil {
			return SnapshotCascadeResult{}, validationErr
		}
		if lastErr == nil {
			lastErr = ctx.Err()
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("no valid OpenFace mirror URLs configured")
		}
		return SnapshotCascadeResult{}, lastErr
	}

	// Tier 2: DNS TXT mirror discovery (_openface.<domain>).
	// When querying an official OpenFace gateway without an explicit DNSDomain override,
	// cascade across all official independent-TLD DNSSEC domains (openface.co, openface.fi, openface.cx).
	// Automatically suppress direct clearnet DNS whenever DisableDirectDNS, TorProxyAddr,
	// or an explicit proxy/dialer is active; route DoH through opts.Client only if DoHURL is set.
	var dnsDomains []string
	if explicit := strings.TrimSpace(opts.DNSDomain); explicit != "" {
		dnsDomains = []string{explicit}
	} else if isOfficialClearnetAPI(primary) {
		dnsDomains = officialDNSBootstrapDomains(primary)
	} else if u, err := url.Parse(primary); err == nil {
		h := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
		if h != "" && net.ParseIP(h) == nil && h != "localhost" && !strings.HasSuffix(h, ".onion") {
			dnsDomains = []string{h}
		}
	}
	if len(dnsDomains) == 0 && (opts.DNSLookupOptions.LookupTXTFn != nil || opts.DNSLookupOptions.DoHURL != "") {
		dnsDomains = append([]string(nil), DefaultDNSDomains...)
	}
	dnsOpts := opts.DNSLookupOptions
	directDNSSuppressed := opts.DisableDirectDNS ||
		strings.TrimSpace(opts.TorProxyAddr) != "" ||
		hasExplicitProxyOrDialer(opts.Client)
	runTier2 := len(dnsDomains) > 0 && ctx.Err() == nil
	if directDNSSuppressed {
		if strings.TrimSpace(dnsOpts.DoHURL) != "" && (dnsOpts.HTTPClient != nil || opts.Client != nil) {
			if dnsOpts.HTTPClient == nil {
				dnsOpts.HTTPClient = opts.Client
			}
			dnsOpts.LookupTXTFn = nil
			dnsOpts.Resolver = nil
		} else {
			runTier2 = false
		}
	}
	if runTier2 {
		type dnsResult struct {
			mirrors []string
			err     error
		}
		dnsTimeout := defaultTier2DNSTimeout
		if deadline, ok := ctx.Deadline(); ok {
			if rem := time.Until(deadline); rem > 0 {
				if half := rem / 2; half < dnsTimeout {
					dnsTimeout = half
				}
			}
		}
		dnsCtx, dnsCancel := context.WithTimeout(ctx, dnsTimeout)
		results := make([]dnsResult, len(dnsDomains))
		var wg sync.WaitGroup
		for idx, dnsDomain := range dnsDomains {
			idx, dnsDomain := idx, dnsDomain
			wg.Add(1)
			go func() {
				defer wg.Done()
				discovered, _, derr := DiscoverDNSMirrors(dnsCtx, dnsDomain, dnsOpts)
				results[idx] = dnsResult{mirrors: discovered, err: derr}
			}()
		}
		wg.Wait()
		dnsCancel()

		var freshMirrors []string
		seenFresh := make(map[string]bool, 8)
		for _, r := range results {
			if r.err != nil {
				lastErr = r.err
				continue
			}
			for _, m := range r.mirrors {
				norm := normalizeBaseURL(m)
				if norm == "" {
					continue
				}
				if !strings.HasPrefix(strings.ToLower(norm), "https://") {
					continue
				}
				key := strings.ToLower(norm)
				if triedBases[key] || seenFresh[key] {
					continue
				}
				seenFresh[key] = true
				freshMirrors = append(freshMirrors, norm)
			}
		}
		if len(freshMirrors) > 0 {
			if res, ok := tryBases(freshMirrors, TierDNSTXT, true); ok {
				return res, nil
			}
		}
	}

	// Tier 3: Static Git / IPFS HTTP mirror snapshots (128 MiB compressed .gz / 512 MiB uncompressed .jsonl).
	if ctx.Err() == nil {
		var staticURLs []string
		if len(opts.StaticSnapshotURLs) > 0 {
			seen := make(map[string]bool, len(opts.StaticSnapshotURLs))
			for _, raw := range opts.StaticSnapshotURLs {
				u := strings.TrimSpace(raw)
				if u == "" || seen[u] {
					continue
				}
				if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
					continue
				}
				seen[u] = true
				staticURLs = append(staticURLs, u)
			}
		} else {
			staticURLs = StaticSnapshotURLs("")
		}

		// ALWAYS reuse opts.Client whenever provided so proxy/Tor transports are never bypassed
		// in Tier 3, while keeping strict https:// scheme enforcement unless ForceCascade or
		// an explicit StaticClient was supplied.
		allowInsecureStaticScheme := opts.StaticClient != nil || opts.ForceCascade
		staticClient := opts.StaticClient
		var cleanupStatic func()
		if staticClient == nil {
			if opts.Client != nil {
				staticClient = opts.Client
			} else {
				var serr error
				staticClient, cleanupStatic, serr = newSafeStaticMirrorClient()
				if serr != nil {
					lastErr = serr
				}
			}
		}
		if cleanupStatic != nil {
			defer cleanupStatic()
		}

		pendingStatic := make([]string, 0, len(staticURLs))
		for _, u := range staticURLs {
			if !allowInsecureStaticScheme && !strings.HasPrefix(strings.ToLower(u), "https://") {
				continue
			}
			pendingStatic = append(pendingStatic, u)
		}

		for i, u := range pendingStatic {
			if ctx.Err() != nil || staticClient == nil {
				break
			}
			req, err := http.NewRequest(http.MethodGet, u, nil)
			if err != nil {
				lastErr = fastfetch.RedactURLError(err)
				continue
			}
			attemptTimeout := computeAttemptTimeout(ctx, len(pendingStatic)-i, true)
			resp, err := doWithHeaderTimeout(ctx, staticClient, req, attemptTimeout)
			if err != nil {
				lastErr = fastfetch.RedactURLError(err)
				if ctx.Err() != nil {
					break
				}
				continue
			}
			staticLimit := staticSnapshotByteLimit(u, maxBytes)
			if res, ok := handleHTTPResp(resp, u, TierStaticGitMirror, staticLimit); ok {
				return res, nil
			}
		}
	}

	// Tier 4: BEP-44 Mainline DHT + BitTorrent snapshot callback.
	if opts.DHTSnapshotFn != nil && ctx.Err() == nil {
		body, src, err := opts.DHTSnapshotFn(ctx)
		if err != nil {
			lastErr = err
		} else if len(body) > 0 {
			if strings.TrimSpace(src) == "" {
				src = "dht://" + syndicate.CatalogDHTSalt
			}
			if int64(len(body)) > maxBytes {
				verr := &CascadeValidationError{
					Tier:      TierBEP44DHTTorrent,
					SourceURL: src,
					Err:       fmt.Errorf("DHT snapshot exceeds %d byte safety limit", maxBytes),
				}
				validationErr = verr
				lastErr = verr
			} else if opts.ValidateBodyFn != nil {
				if verr := opts.ValidateBodyFn(body, src); verr != nil {
					cve := &CascadeValidationError{Tier: TierBEP44DHTTorrent, SourceURL: src, Err: verr}
					validationErr = cve
					lastErr = cve
				} else {
					return SnapshotCascadeResult{
						Body:      body,
						Gzipped:   isGzipMagic(body),
						Tier:      TierBEP44DHTTorrent,
						SourceURL: src,
					}, nil
				}
			} else {
				return SnapshotCascadeResult{
					Body:      body,
					Gzipped:   isGzipMagic(body),
					Tier:      TierBEP44DHTTorrent,
					SourceURL: src,
				}, nil
			}
		}
	}

	// Tier 5: Nostr NIP-35 snapshot callback.
	if opts.NostrSnapshotFn != nil && ctx.Err() == nil {
		body, src, err := opts.NostrSnapshotFn(ctx)
		if err != nil {
			lastErr = err
		} else if len(body) > 0 {
			if strings.TrimSpace(src) == "" {
				src = "nostr:nip35"
			}
			if int64(len(body)) > maxBytes {
				verr := &CascadeValidationError{
					Tier:      TierNostrNIP35,
					SourceURL: src,
					Err:       fmt.Errorf("Nostr snapshot exceeds %d byte safety limit", maxBytes),
				}
				validationErr = verr
				lastErr = verr
			} else if opts.ValidateBodyFn != nil {
				if verr := opts.ValidateBodyFn(body, src); verr != nil {
					cve := &CascadeValidationError{Tier: TierNostrNIP35, SourceURL: src, Err: verr}
					validationErr = cve
					lastErr = cve
				} else {
					return SnapshotCascadeResult{
						Body:      body,
						Gzipped:   isGzipMagic(body),
						Tier:      TierNostrNIP35,
						SourceURL: src,
					}, nil
				}
			} else {
				return SnapshotCascadeResult{
					Body:      body,
					Gzipped:   isGzipMagic(body),
					Tier:      TierNostrNIP35,
					SourceURL: src,
				}, nil
			}
		}
	}

	// Tier 6: Local Tor SOCKS5h fallback to pinned .onion v3 mirror.
	if ctx.Err() == nil {
		torProxy := strings.TrimSpace(opts.TorProxyAddr)
		if torProxy == "" {
			if opts.DetectTorFn != nil {
				torProxy = strings.TrimSpace(opts.DetectTorFn(ctx))
			} else {
				torProxy = DetectLocalTorProxy(ctx)
			}
		}
		if torProxy != "" {
			onionBase := normalizeBaseURL(opts.TorOnionURL)
			if onionBase == "" {
				onionBase = DefaultTorOnionURL
			}
			if isOnionURL(onionBase) {
				var (
					torClient     *http.Client
					ownedTorClient bool
					cerr          error
				)
				if opts.TorHTTPClientFn != nil {
					torClient, cerr = opts.TorHTTPClientFn(torProxy)
				} else {
					torClient, cerr = NewTorSOCKS5Client(torProxy, 45*time.Second)
					ownedTorClient = cerr == nil && torClient != nil
				}
				if ownedTorClient {
					defer torClient.CloseIdleConnections()
				}
				if cerr != nil {
					lastErr = cerr
				} else if torClient != nil {
					req, rerr := http.NewRequest(http.MethodGet, onionBase+catalogSnapshotAPIPath, nil)
					if rerr != nil {
						lastErr = fastfetch.RedactURLError(rerr)
					} else {
						for hk, hv := range opts.Headers {
							if strings.TrimSpace(hk) != "" && hv != "" {
								req.Header.Set(hk, hv)
							}
						}
						resp, derr := doWithHeaderTimeout(ctx, torClient, req, 20*time.Second)
						if derr != nil {
							lastErr = fastfetch.RedactURLError(derr)
						} else if res, ok := handleHTTPResp(resp, onionBase, TierTorOnion, maxBytes); ok {
							return res, nil
						}
					}
				}
			}
		}
	}

	if validationErr != nil {
		return SnapshotCascadeResult{}, validationErr
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("all OpenFace catalog failover tiers exhausted for %s", primary)
	}
	return SnapshotCascadeResult{}, lastErr
}
