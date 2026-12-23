package p2p

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openface-ai/openface/pkg/fastfetch"
)

const (
	// MaxTrackersFileBytes bounds the size of a user-supplied trackers file (256 KiB).
	MaxTrackersFileBytes = 256 << 10
	// MaxTrackersCount caps the number of trackers accepted from a file or configuration slice.
	MaxTrackersCount = 128

	bep15ProtocolID    uint64 = 0x41727101980
	bep15ActionConnect uint32 = 0
	bep15ActionError   uint32 = 3
)

// TrackerStatus reports a configured tracker URL, how many active torrents use it,
// and its last verified reachability status.
type TrackerStatus struct {
	URL          string `json:"url"`
	Scheme       string `json:"scheme"`
	Source       string `json:"source"` // "default", "custom", "extra", or "torrent"
	TorrentCount int    `json:"torrent_count"`
	Status       string `json:"status"` // "configured", "working", "timeout", "unreachable", or "unsupported_by_proxy"
	Reachable    *bool  `json:"reachable,omitempty"`
	LatencyMs    int64  `json:"latency_ms,omitempty"`
	LastError    string `json:"last_error,omitempty"`
	CheckedAt    string `json:"checked_at,omitempty"`
}

type cachedTrackerProbe struct {
	Result    TrackerProbeResult
	CheckedAt time.Time
}

// TrackerProbeResult reports the outcome of a live BEP-15 UDP or HTTPS tracker reachability probe.
type TrackerProbeResult struct {
	URL       string        `json:"url"`
	Scheme    string        `json:"scheme"`
	Reachable bool          `json:"reachable"`
	Latency   time.Duration `json:"latency"`
	LatencyMs int64         `json:"latency_ms"`
	Status    string        `json:"status,omitempty"`
	Error     string        `json:"error,omitempty"`
}

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// LoadTrackersFile reads a newline-delimited tracker list file (trackerslist.com format).
// Enforces a 256 KiB file size bound and a maximum of 128 trackers, ignoring blank lines
// and lines starting with '#'. Callers should validate the returned URLs with ValidateTrackers.
func LoadTrackersFile(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("p2p: open trackers file: %w", err)
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, MaxTrackersFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("p2p: read trackers file: %w", err)
	}
	if len(data) > MaxTrackersFileBytes {
		return nil, fmt.Errorf("p2p: trackers file exceeds %d-byte limit", MaxTrackersFileBytes)
	}

	lines := strings.Split(string(data), "\n")
	out := make([]string, 0, len(lines))
	seen := make(map[string]struct{}, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		if len(out) >= MaxTrackersCount {
			return nil, fmt.Errorf("p2p: trackers file exceeds maximum of %d trackers", MaxTrackersCount)
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out, nil
}

// ValidateTrackers validates and deduplicates a list of BitTorrent tracker URLs using
// OpenFace's SSRF-safe tracker rules.
//
// Supported schemes: udp:// (with explicit port 1..65535) and https://.
// Cleartext http://, credentials, control characters, non-canonical IPv4 literals, IPv6 zone
// identifiers, .onion hosts, and cloud metadata/unspecified/multicast IPs are always rejected.
// Private/loopback/local hosts are blocked unless allowLocal is true (for unit tests).
func ValidateTrackers(trackers []string, allowLocal bool) ([]string, error) {
	if len(trackers) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(trackers))
	seen := make(map[string]struct{}, len(trackers))
	for _, entry := range trackers {
		if hasControlChars(entry) {
			return nil, fmt.Errorf("p2p: tracker URL %q contains control characters", fastfetch.RedactURLForLog(entry))
		}
		raw := strings.TrimSpace(entry)
		if raw == "" {
			continue
		}
		norm, key, err := validateSingleTracker(raw, allowLocal)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[key]; dup {
			continue
		}
		if len(out) >= MaxTrackersCount {
			return nil, fmt.Errorf("p2p: tracker list exceeds maximum of %d trackers", MaxTrackersCount)
		}
		seen[key] = struct{}{}
		out = append(out, norm)
	}
	return out, nil
}

func validateSingleTracker(raw string, allowLocal bool) (normalized string, dedupKey string, err error) {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Host == "" || strings.HasSuffix(u.Host, ":") {
		return "", "", fmt.Errorf("p2p: invalid tracker URL %q", fastfetch.RedactURLForLog(raw))
	}
	if u.User != nil {
		return "", "", fmt.Errorf("p2p: tracker URL %q must not contain userinfo credentials", fastfetch.RedactURLForLog(raw))
	}
	if u.Fragment != "" {
		return "", "", fmt.Errorf("p2p: tracker URL %q must not contain a fragment", fastfetch.RedactURLForLog(raw))
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "udp" && scheme != "https" {
		return "", "", fmt.Errorf("p2p: unsupported tracker scheme %q in %q (allowed: udp, https)", u.Scheme, fastfetch.RedactURLForLog(raw))
	}

	portStr := u.Port()
	if scheme == "udp" {
		if portStr == "" {
			return "", "", fmt.Errorf("p2p: UDP tracker %q requires an explicit port", fastfetch.RedactURLForLog(raw))
		}
	}
	if portStr != "" {
		p, perr := strconv.Atoi(portStr)
		if perr != nil || p < 1 || p > 65535 {
			return "", "", fmt.Errorf("p2p: tracker URL %q has invalid port %q", fastfetch.RedactURLForLog(raw), portStr)
		}
	}

	rawHost := u.Hostname()
	normHost := strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(rawHost, "[]"))), ".")
	if normHost == "" || strings.Contains(normHost, "%") || strings.ContainsAny(normHost, " \t") {
		return "", "", fmt.Errorf("p2p: tracker URL %q has invalid host", fastfetch.RedactURLForLog(raw))
	}
	if normHost == "onion" || strings.HasSuffix(normHost, ".onion") {
		return "", "", fmt.Errorf("p2p: tracker URL %q must not target .onion host", fastfetch.RedactURLForLog(raw))
	}
	if fastfetch.IsNonCanonicalIPv4Literal(rawHost) {
		return "", "", fmt.Errorf("p2p: tracker URL %q uses non-canonical IPv4 literal", fastfetch.RedactURLForLog(raw))
	}

	if allowLocal {
		if ip := fastfetch.ParseHostIP(rawHost); ip != nil && fastfetch.IsBlockedIP(ip, true) {
			return "", "", fmt.Errorf("p2p: tracker URL %q targets blocked reserved/metadata IP", fastfetch.RedactURLForLog(raw))
		}
	} else {
		if !isSafePublicTracker(raw) {
			return "", "", fmt.Errorf("p2p: unsafe or non-public tracker URL %q", fastfetch.RedactURLForLog(raw))
		}
	}

	cp := *u
	cp.Scheme = scheme
	norm := cp.String()
	key := scheme + "://" + strings.ToLower(u.Host) + u.RequestURI()
	return norm, key, nil
}

// ConfiguredTrackers returns the deduplicated tracker announce URLs configured on the engine
// (either custom replacement trackers or default OpenFace trackers, plus any ExtraTrackers).
func (e *Engine) ConfiguredTrackers() []string {
	if e == nil {
		return nil
	}
	tiers := e.effectiveTrackerTiers()
	out := make([]string, 0, len(tiers))
	for _, tier := range tiers {
		out = append(out, tier...)
	}
	return out
}

// TrackerStatuses reports all configured and torrent-attached tracker URLs along with
// their latest verified reachability status (or "configured" before the first probe, or
// "unsupported_by_proxy" when UDP cannot traverse the configured P2P proxy).
func (e *Engine) TrackerStatuses() []TrackerStatus {
	if e == nil {
		return nil
	}
	var ordered []string
	byURL := make(map[string]*TrackerStatus)

	addEntry := func(rawURL, source string) {
		u := strings.TrimSpace(rawURL)
		if u == "" {
			return
		}
		if _, exists := byURL[u]; exists {
			return
		}
		scheme := ""
		if parsed, err := url.Parse(u); err == nil {
			scheme = strings.ToLower(parsed.Scheme)
		}
		byURL[u] = &TrackerStatus{
			URL:    u,
			Scheme: scheme,
			Source: source,
			Status: "configured",
		}
		ordered = append(ordered, u)
	}

	if len(e.replaceTrackers) > 0 {
		for _, tr := range e.replaceTrackers {
			addEntry(tr, "custom")
		}
	} else {
		for _, tier := range defaultTrackerTiers() {
			for _, tr := range tier {
				addEntry(tr, "default")
			}
		}
	}
	for _, tr := range e.extraTrackers {
		addEntry(tr, "extra")
	}

	if e.client != nil {
		for _, t := range e.client.Torrents() {
			mi := t.Metainfo()
			seenInTorrent := make(map[string]struct{})
			record := func(tr string) {
				tr = strings.TrimSpace(tr)
				if tr == "" {
					return
				}
				if _, dup := seenInTorrent[tr]; dup {
					return
				}
				seenInTorrent[tr] = struct{}{}
				if _, exists := byURL[tr]; !exists {
					addEntry(tr, "torrent")
				}
				byURL[tr].TorrentCount++
			}
			if mi.Announce != "" {
				record(mi.Announce)
			}
			for _, tier := range mi.AnnounceList {
				for _, tr := range tier {
					record(tr)
				}
			}
		}
	}

	e.trackerProbeMu.RLock()
	probesCopy := make(map[string]cachedTrackerProbe, len(e.trackerProbes))
	for k, v := range e.trackerProbes {
		probesCopy[k] = v
	}
	e.trackerProbeMu.RUnlock()

	udpUnsupported := e.trackerProxyScheme == "http" || e.trackerProxyScheme == "https" ||
		(e.udpProxyUnsupported != nil && e.udpProxyUnsupported.Load())

	out := make([]TrackerStatus, 0, len(ordered))
	for _, u := range ordered {
		st := *byURL[u]
		if cp, ok := probesCopy[u]; ok {
			applyProbeToTrackerStatus(&st, cp.Result, cp.CheckedAt)
		} else if st.Scheme == "udp" && udpUnsupported {
			f := false
			st.Reachable = &f
			st.Status = "unsupported_by_proxy"
			if e.trackerProxyScheme == "http" || e.trackerProxyScheme == "https" {
				st.LastError = fmt.Sprintf("UDP trackers are not supported over %s proxy", e.trackerProxyScheme)
			} else {
				st.LastError = "SOCKS5 proxy does not support UDP ASSOCIATE"
			}
		}
		out = append(out, st)
	}
	return out
}

func applyProbeToTrackerStatus(st *TrackerStatus, res TrackerProbeResult, checkedAt time.Time) {
	reachable := res.Reachable
	st.Reachable = &reachable
	st.LatencyMs = res.LatencyMs
	if !checkedAt.IsZero() {
		st.CheckedAt = checkedAt.UTC().Format(time.RFC3339)
	}
	if res.Reachable {
		st.Status = "working"
		st.LastError = ""
		return
	}
	st.LastError = strings.TrimSpace(res.Error)
	switch res.Status {
	case "unsupported_by_proxy", "skipped":
		st.Status = "unsupported_by_proxy"
	case "timeout":
		st.Status = "timeout"
	default:
		st.Status = "unreachable"
	}
}

// RecordTrackerProbeResult caches a tracker reachability probe result on the engine so
// TrackerStatuses reflects the observed status immediately.
func (e *Engine) RecordTrackerProbeResult(rawURL string, res TrackerProbeResult, checkedAt time.Time) {
	if e == nil {
		return
	}
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return
	}
	if checkedAt.IsZero() {
		checkedAt = time.Now().UTC()
	}
	e.trackerProbeMu.Lock()
	if e.trackerProbes == nil {
		e.trackerProbes = make(map[string]cachedTrackerProbe)
	}
	e.trackerProbes[u] = cachedTrackerProbe{
		Result:    res,
		CheckedAt: checkedAt.UTC(),
	}
	e.trackerProbeMu.Unlock()
	if e.udpProxyUnsupported != nil && strings.HasPrefix(strings.ToLower(u), "udp://") {
		if res.Status == "unsupported_by_proxy" {
			e.udpProxyUnsupported.Store(true)
		} else if res.Reachable {
			e.udpProxyUnsupported.Store(false)
		}
	}
}

// ProbeTrackers probes all configured and active trackers concurrently (honoring the engine's
// configured P2P proxy, including SOCKS5 UDP ASSOCIATE), updates cached reachability state,
// and returns the refreshed TrackerStatuses slice.
func (e *Engine) ProbeTrackers(ctx context.Context, timeout time.Duration) []TrackerStatus {
	if e == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	current := e.TrackerStatuses()
	if len(current) == 0 {
		return current
	}

	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for _, st := range current {
		wg.Add(1)
		go func(trURL string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			res := ProbeTracker(ctx, trURL, timeout, e.trackerProxyURL)
			e.RecordTrackerProbeResult(trURL, res, time.Now().UTC())
		}(st.URL)
	}
	wg.Wait()
	return e.TrackerStatuses()
}

// ProbeTracker performs a live reachability probe against a BitTorrent tracker URL:
//   - udp:// trackers: performs a real BEP-15 UDP connect handshake (protocol_id 0x41727101980,
//     action 0, random transaction_id) and verifies the 16-byte connect reply, using SSRF-safe
//     IP resolution prior to dialing.
//   - https:// trackers: sends a bounded HEAD (falling back to GET on 405/501) through an
//     SSRF-safe HTTP client (honoring optional proxyURL).
func ProbeTracker(ctx context.Context, rawURL string, timeout time.Duration, proxyURL string) TrackerProbeResult {
	return probeTracker(ctx, rawURL, timeout, proxyURL, false, nil)
}

func probeTracker(
	ctx context.Context,
	rawURL string,
	timeout time.Duration,
	proxyURL string,
	allowLocal bool,
	overrideHTTPClient *http.Client,
) TrackerProbeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	res := TrackerProbeResult{
		URL: strings.TrimSpace(rawURL),
	}
	validated, err := ValidateTrackers([]string{rawURL}, allowLocal)
	if err != nil || len(validated) == 0 {
		res.Status = "blocked"
		if err != nil {
			res.Error = err.Error()
		} else {
			res.Error = "p2p: empty tracker URL"
		}
		return res
	}
	targetURL := validated[0]
	res.URL = targetURL
	u, err := url.Parse(targetURL)
	if err != nil {
		res.Status = "blocked"
		res.Error = fmt.Sprintf("p2p: parse tracker URL: %v", err)
		return res
	}
	res.Scheme = strings.ToLower(u.Scheme)

	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	switch res.Scheme {
	case "udp":
		effProxy, effScheme := resolveEffectiveUDPProxy(proxyURL)
		if effProxy != "" {
			if effScheme == "socks5" || effScheme == "socks5h" {
				return probeUDPTrackerViaSOCKS5(probeCtx, res, u, timeout, effProxy, allowLocal)
			}
			res.Status = "unsupported_by_proxy"
			res.Error = "UDP tracker probe unsupported by HTTP/HTTPS proxy (skipped to prevent clearnet DNS/UDP leak; use socks5:// with UDP ASSOCIATE or HTTPS trackers)"
			return res
		}
		return probeUDPTrackerBEP15(probeCtx, res, u, timeout, allowLocal)
	case "https":
		return probeHTTPSTracker(probeCtx, res, targetURL, timeout, proxyURL, allowLocal, overrideHTTPClient)
	default:
		res.Status = "blocked"
		res.Error = fmt.Sprintf("p2p: unsupported tracker scheme %q", res.Scheme)
		return res
	}
}

func resolveEffectiveUDPProxy(proxyURL string) (raw string, scheme string) {
	if p := strings.TrimSpace(proxyURL); p != "" {
		if u, err := url.Parse(p); err == nil && u.Host != "" {
			return p, strings.ToLower(strings.TrimSpace(u.Scheme))
		}
		return p, ""
	}
	allProxy := strings.TrimSpace(os.Getenv("ALL_PROXY"))
	if allProxy == "" {
		allProxy = strings.TrimSpace(os.Getenv("all_proxy"))
	}
	if allProxy == "" {
		return "", ""
	}
	u, err := url.Parse(allProxy)
	if err != nil || u.Host == "" {
		return "", ""
	}
	s := strings.ToLower(strings.TrimSpace(u.Scheme))
	if s == "socks5h" || s == "socks5" {
		return allProxy, s
	}
	return "", ""
}

func isTimeoutError(ctx context.Context, err error) bool {
	if ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func probeUDPTrackerViaSOCKS5(
	ctx context.Context,
	res TrackerProbeResult,
	u *url.URL,
	timeout time.Duration,
	proxyURL string,
	allowLocal bool,
) TrackerProbeResult {
	start := time.Now()
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	portNum, err := strconv.Atoi(u.Port())
	if err != nil || portNum < 1 || portNum > 65535 {
		res.Status = "blocked"
		res.Error = fmt.Sprintf("p2p: invalid UDP tracker port %q", u.Port())
		return res
	}
	// Validate literal IP targets before touching the proxy (never resolve domains locally
	// so clearnet DNS leaks are impossible under SOCKS5/SOCKS5h).
	if lit := fastfetch.ParseHostIP(host); lit != nil && fastfetch.IsBlockedIP(lit, allowLocal) {
		res.Status = "blocked"
		res.Error = fmt.Sprintf("p2p: blocked private/reserved tracker IP %s", lit)
		return res
	}

	parsedProxy, err := fastfetch.ValidateProxyURL(proxyURL)
	if err != nil {
		res.Status = "error"
		res.Error = err.Error()
		return res
	}
	associator, err := fastfetch.NewSOCKS5UDPAssociator(parsedProxy, timeout)
	if err != nil {
		if errors.Is(err, fastfetch.ErrSOCKS5UDPUnsupported) {
			res.Status = "unsupported_by_proxy"
		} else {
			res.Status = "error"
		}
		res.Error = err.Error()
		return res
	}
	spc, err := associator(ctx, "udp")
	if err != nil {
		res.Latency = time.Since(start)
		res.LatencyMs = res.Latency.Milliseconds()
		switch {
		case errors.Is(err, fastfetch.ErrSOCKS5UDPUnsupported):
			res.Status = "unsupported_by_proxy"
			res.Error = "SOCKS5 proxy does not support UDP ASSOCIATE (zero clearnet UDP leak; use HTTPS trackers)"
		case isTimeoutError(ctx, err):
			res.Status = "timeout"
			res.Error = fastfetch.RedactURLError(err).Error()
		default:
			res.Status = "error"
			res.Error = fastfetch.RedactURLError(err).Error()
		}
		return res
	}
	defer spc.Close()

	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = spc.SetDeadline(deadline)

	doneCh := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			_ = spc.SetDeadline(time.Now())
		case <-doneCh:
		}
	}()
	defer func() {
		close(doneCh)
		<-watchDone
	}()

	var txBytes [4]byte
	if _, err := rand.Read(txBytes[:]); err != nil {
		res.Status = "error"
		res.Error = fmt.Sprintf("generate transaction id: %v", err)
		return res
	}
	txID := binary.BigEndian.Uint32(txBytes[:])

	var req [16]byte
	binary.BigEndian.PutUint64(req[0:8], bep15ProtocolID)
	binary.BigEndian.PutUint32(req[8:12], bep15ActionConnect)
	binary.BigEndian.PutUint32(req[12:16], txID)

	if _, err := spc.WriteToHostPort(req[:], host, uint16(portNum)); err != nil {
		res.Latency = time.Since(start)
		res.LatencyMs = res.Latency.Milliseconds()
		if isTimeoutError(ctx, err) {
			res.Status = "timeout"
		} else {
			res.Status = "error"
		}
		res.Error = fmt.Sprintf("socks5 udp write failed: %v", err)
		return res
	}

	buf := make([]byte, 256)
	n, _, err := spc.ReadFrom(buf)
	res.Latency = time.Since(start)
	res.LatencyMs = res.Latency.Milliseconds()
	if err != nil {
		if isTimeoutError(ctx, err) {
			res.Status = "timeout"
			res.Error = "timed out waiting for BEP-15 UDP response via SOCKS5 proxy"
		} else if ctx.Err() != nil {
			res.Status = "error"
			res.Error = ctx.Err().Error()
		} else {
			res.Status = "error"
			res.Error = fmt.Sprintf("socks5 udp read failed: %v", err)
		}
		return res
	}
	return parseBEP15ConnectResponse(res, buf[:n], txID)
}

func probeUDPTrackerBEP15(
	ctx context.Context,
	res TrackerProbeResult,
	u *url.URL,
	timeout time.Duration,
	allowLocal bool,
) TrackerProbeResult {
	start := time.Now()
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	portNum, err := strconv.Atoi(u.Port())
	if err != nil || portNum < 1 || portNum > 65535 {
		res.Status = "blocked"
		res.Error = fmt.Sprintf("p2p: invalid UDP tracker port %q", u.Port())
		return res
	}

	// SSRF-safe IP lookup before sending any UDP datagram (zero DNS-rebinding TOCTOU).
	var safeIP net.IP
	if lit := fastfetch.ParseHostIP(host); lit != nil {
		if fastfetch.IsBlockedIP(lit, allowLocal) {
			res.Status = "blocked"
			res.Error = fmt.Sprintf("p2p: blocked private/reserved tracker IP %s", lit)
			return res
		}
		safeIP = lit
	} else {
		ips, lerr := net.DefaultResolver.LookupIP(ctx, "ip", host)
		if lerr != nil {
			res.Latency = time.Since(start)
			res.LatencyMs = res.Latency.Milliseconds()
			res.Status = "error"
			res.Error = fmt.Sprintf("dns lookup failed: %v", lerr)
			return res
		}
		for _, ip := range ips {
			if !fastfetch.IsBlockedIP(ip, allowLocal) {
				safeIP = ip
				break
			}
		}
		if safeIP == nil {
			res.Status = "blocked"
			res.Error = fmt.Sprintf("p2p: tracker host %q resolved only to blocked/private IPs", host)
			return res
		}
	}

	conn, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: safeIP, Port: portNum})
	if err != nil {
		res.Latency = time.Since(start)
		res.LatencyMs = res.Latency.Milliseconds()
		res.Status = "error"
		res.Error = fmt.Sprintf("udp dial failed: %v", err)
		return res
	}
	defer conn.Close()

	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetDeadline(deadline)

	// Interrupt blocked Read immediately on context cancellation.
	doneCh := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			_ = conn.SetDeadline(time.Now())
		case <-doneCh:
		}
	}()
	defer func() {
		close(doneCh)
		<-watchDone
	}()

	var txBytes [4]byte
	if _, err := rand.Read(txBytes[:]); err != nil {
		res.Status = "error"
		res.Error = fmt.Sprintf("generate transaction id: %v", err)
		return res
	}
	txID := binary.BigEndian.Uint32(txBytes[:])

	var req [16]byte
	binary.BigEndian.PutUint64(req[0:8], bep15ProtocolID)
	binary.BigEndian.PutUint32(req[8:12], bep15ActionConnect)
	binary.BigEndian.PutUint32(req[12:16], txID)

	if _, err := conn.Write(req[:]); err != nil {
		res.Latency = time.Since(start)
		res.LatencyMs = res.Latency.Milliseconds()
		res.Status = "error"
		res.Error = fmt.Sprintf("udp write failed: %v", err)
		return res
	}

	buf := make([]byte, 256)
	n, err := conn.Read(buf)
	res.Latency = time.Since(start)
	res.LatencyMs = res.Latency.Milliseconds()
	if err != nil {
		if isTimeoutError(ctx, err) {
			res.Status = "timeout"
			res.Error = "timed out waiting for BEP-15 UDP response"
		} else if ctx.Err() != nil {
			res.Status = "error"
			res.Error = ctx.Err().Error()
		} else {
			res.Status = "error"
			res.Error = fmt.Sprintf("udp read failed: %v", err)
		}
		return res
	}
	return parseBEP15ConnectResponse(res, buf[:n], txID)
}

func parseBEP15ConnectResponse(res TrackerProbeResult, buf []byte, txID uint32) TrackerProbeResult {
	n := len(buf)
	if n < 8 {
		res.Status = "error"
		res.Error = fmt.Sprintf("short BEP-15 response (%d bytes)", n)
		return res
	}
	respAction := binary.BigEndian.Uint32(buf[0:4])
	respTxID := binary.BigEndian.Uint32(buf[4:8])
	if respTxID != txID {
		res.Status = "error"
		res.Error = fmt.Sprintf("BEP-15 transaction_id mismatch (got 0x%08x, want 0x%08x)", respTxID, txID)
		return res
	}
	if respAction == bep15ActionError {
		msg := sanitizeTrackerMessage(buf[8:n])
		res.Status = "bep15-error"
		res.Error = fmt.Sprintf("tracker returned BEP-15 error: %s", msg)
		return res
	}
	if respAction != bep15ActionConnect {
		res.Status = "error"
		res.Error = fmt.Sprintf("unexpected BEP-15 action %d (want 0)", respAction)
		return res
	}
	if n < 16 {
		res.Status = "error"
		res.Error = fmt.Sprintf("truncated BEP-15 connect response (%d bytes, want >=16)", n)
		return res
	}

	res.Reachable = true
	res.Status = "bep15-connected"
	return res
}

func sanitizeTrackerMessage(raw []byte) string {
	const maxLen = 160
	if len(raw) > maxLen {
		raw = raw[:maxLen]
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, c := range raw {
		if c >= 0x20 && c < 0x7f {
			b.WriteByte(c)
		}
	}
	s := strings.TrimSpace(b.String())
	if s == "" {
		return "unknown error"
	}
	return s
}

func probeHTTPSTracker(
	ctx context.Context,
	res TrackerProbeResult,
	targetURL string,
	timeout time.Duration,
	proxyURL string,
	allowLocal bool,
	overrideClient *http.Client,
) TrackerProbeResult {
	start := time.Now()
	client := overrideClient
	if client == nil {
		var err error
		client, err = fastfetch.NewSafeHTTPClientWithProxy(timeout, allowLocal, proxyURL)
		if err != nil {
			res.Status = "error"
			res.Error = err.Error()
			return res
		}
		if tr, ok := client.Transport.(*http.Transport); ok {
			defer tr.CloseIdleConnections()
		}
	}

	doProbe := func(method, reqURL string) (int, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, method, reqURL, nil)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("User-Agent", "openface-p2p/1.0 (+https://openface.co)")
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return resp.StatusCode, body, nil
	}

	code, body, err := doProbe(http.MethodHead, targetURL)
	if err == nil && (code == http.StatusNotFound || code == http.StatusMethodNotAllowed || code == http.StatusNotImplemented) {
		code, body, err = doProbe(http.MethodGet, targetURL)
	}
	announceProbed := false
	if err == nil && code == http.StatusNotFound {
		// Many pure-HTTPS BitTorrent trackers (e.g. aquatic/chihaya behind reverse proxies)
		// return 404 on bare /announce without an info_hash query parameter. Fall back to a
		// read-only BEP-3 stopped announce probe (event=stopped&numwant=0 avoids registering
		// a peer) and validate a bencoded dictionary response.
		if probeURL, perr := buildHTTPSAnnounceProbeURL(targetURL); perr == nil {
			code, body, err = doProbe(http.MethodGet, probeURL)
			announceProbed = true
		}
	}
	res.Latency = time.Since(start)
	res.LatencyMs = res.Latency.Milliseconds()
	if err != nil {
		if isTimeoutError(ctx, err) {
			res.Status = "timeout"
		} else {
			res.Status = "error"
		}
		res.Error = fastfetch.RedactURLError(err).Error()
		return res
	}
	res.Status = fmt.Sprintf("http-%d", code)
	if announceProbed {
		if code == http.StatusOK && isBencodedDict(body) {
			res.Reachable = true
			return res
		}
		if code == http.StatusBadRequest {
			res.Reachable = true
			return res
		}
		if code == http.StatusOK {
			res.Error = "tracker returned HTTP 200 without a bencoded BitTorrent response"
			return res
		}
		res.Error = fmt.Sprintf("tracker returned HTTP %d", code)
		return res
	}
	// BitTorrent HTTP/HTTPS trackers commonly answer 200 OK (bencoded failure reason) or
	// 400 Bad Request when probed without an info_hash query parameter.
	if (code >= 200 && code < 300) || code == http.StatusBadRequest {
		res.Reachable = true
		return res
	}
	res.Error = fmt.Sprintf("tracker returned HTTP %d", code)
	return res
}

func buildHTTPSAnnounceProbeURL(targetURL string) (string, error) {
	u, err := url.Parse(targetURL)
	if err != nil {
		return "", err
	}
	const probeQuery = "info_hash=%00%00%00%00%00%00%00%00%00%00%00%00%00%00%00%00%00%00%00%00&peer_id=-OF0500-000000000000&port=6881&uploaded=0&downloaded=0&left=0&compact=1&numwant=0&event=stopped"
	if u.RawQuery != "" {
		u.RawQuery += "&" + probeQuery
	} else {
		u.RawQuery = probeQuery
	}
	return u.String(), nil
}

func isBencodedDict(b []byte) bool {
	trimmed := bytes.TrimSpace(b)
	return len(trimmed) >= 2 && trimmed[0] == 'd' && trimmed[len(trimmed)-1] == 'e'
}

// socks5PeerDialer implements torrent.Dialer to route outgoing BitTorrent TCP peer connections
// through an RFC 1928 SOCKS5/SOCKS5h proxy (optionally composed with latency padding).
// Note: SOCKS5 TCP CONNECT proxies outgoing TCP peer streams and HTTP/HTTPS trackers, while
// UDP trackers and Mainline DHT use UDP sockets directly unless DisableDHT and HTTPS-only
// trackers are configured.
type socks5PeerDialer struct {
	network    string
	dial       func(ctx context.Context, network, addr string) (net.Conn, error)
	allowOnion bool
	padMin     time.Duration
	padMax     time.Duration
}

func (d *socks5PeerDialer) DialerNetwork() string {
	if d.network != "" {
		return d.network
	}
	return "tcp"
}

func (d *socks5PeerDialer) Dial(ctx context.Context, addr string) (net.Conn, error) {
	if d == nil || d.dial == nil {
		return nil, errors.New("p2p: nil SOCKS5 peer dialer")
	}
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	normHost := strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]"))), ".")
	isOnion := normHost == "onion" || strings.HasSuffix(normHost, ".onion")
	if isOnion {
		if !d.allowOnion {
			return nil, fmt.Errorf("p2p: blocked .onion peer %q without socks5h:// proxy", host)
		}
	} else if !isSafePublicHost(host) {
		return nil, fmt.Errorf("p2p: blocked SOCKS5 peer dial to non-public host %q", host)
	}

	if d.padMax > 0 || d.padMin > 0 {
		if initDelay := cryptoRandDuration(d.padMin/2, d.padMax/2); initDelay > 0 {
			t := time.NewTimer(initDelay)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return nil, ctx.Err()
			}
		}
	}
	conn, err := d.dial(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if d.padMax > 0 || d.padMin > 0 {
		return newDelayConn(conn, d.padMin, d.padMax), nil
	}
	return conn, nil
}
