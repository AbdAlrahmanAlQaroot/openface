package fastfetch

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ProxyConfig holds resolved per-component proxy URLs for OpenFace's network paths.
// Empty fields fall through to standard environment proxy discovery (HTTP_PROXY/HTTPS_PROXY/ALL_PROXY/NO_PROXY).
type ProxyConfig struct {
	Global  string
	Catalog string
	WebSeed string
	P2P     string
}

// IsEmpty reports whether no explicit OpenFace proxy overrides are configured.
func (c ProxyConfig) IsEmpty() bool {
	return strings.TrimSpace(c.Global) == "" &&
		strings.TrimSpace(c.Catalog) == "" &&
		strings.TrimSpace(c.WebSeed) == "" &&
		strings.TrimSpace(c.P2P) == ""
}

// Validate verifies that every non-empty proxy URL in c is syntactically valid and uses a supported scheme.
func (c ProxyConfig) Validate() error {
	fields := []struct {
		name string
		val  string
	}{
		{"global", c.Global},
		{"catalog", c.Catalog},
		{"webseed", c.WebSeed},
		{"p2p", c.P2P},
	}
	for _, f := range fields {
		if strings.TrimSpace(f.val) == "" {
			continue
		}
		if _, err := ValidateProxyURL(f.val); err != nil {
			return fmt.Errorf("invalid %s proxy: %w", f.name, err)
		}
	}
	return nil
}

// ResolveProxyConfig resolves effective proxy URLs with precedence:
//
//	component flag > global flag > OPENFACE_{CATALOG,WEBSEED,P2P}_PROXY > OPENFACE_PROXY
//
// Leaving all inputs and OPENFACE_* env vars empty yields empty strings so transports fall
// through to standard http.ProxyFromEnvironment (HTTP_PROXY / HTTPS_PROXY / ALL_PROXY / NO_PROXY).
func ResolveProxyConfig(flagGlobal, flagCatalog, flagWebSeed, flagP2P string) ProxyConfig {
	fg := strings.TrimSpace(flagGlobal)
	fc := strings.TrimSpace(flagCatalog)
	fw := strings.TrimSpace(flagWebSeed)
	fp := strings.TrimSpace(flagP2P)

	envGlobal := strings.TrimSpace(os.Getenv("OPENFACE_PROXY"))
	envCatalog := strings.TrimSpace(os.Getenv("OPENFACE_CATALOG_PROXY"))
	envWebSeed := strings.TrimSpace(os.Getenv("OPENFACE_WEBSEED_PROXY"))
	envP2P := strings.TrimSpace(os.Getenv("OPENFACE_P2P_PROXY"))

	firstNonEmpty := func(vals ...string) string {
		for _, v := range vals {
			if v != "" {
				return v
			}
		}
		return ""
	}

	return ProxyConfig{
		Global:  firstNonEmpty(fg, envGlobal),
		Catalog: firstNonEmpty(fc, fg, envCatalog, envGlobal),
		WebSeed: firstNonEmpty(fw, fg, envWebSeed, envGlobal),
		P2P:     firstNonEmpty(fp, fg, envP2P, envGlobal),
	}
}

func hasASCIIControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// ValidateProxyURL validates an explicit proxy URL.
// Accepted schemes: http://, https://, socks5://, socks5h:// (including loopback and LAN
// proxies such as http://127.0.0.1:7890 or socks5h://127.0.0.1:9050).
// Rejects control characters, unsupported schemes, missing/empty host, invalid ports,
// non-canonical IPv4 literals, and always-blocked cloud metadata / unspecified IPs.
// Any returned error redacts embedded proxy credentials via RedactProxyURL.
func ValidateProxyURL(raw string) (*url.URL, error) {
	if hasASCIIControlChars(raw) {
		return nil, fmt.Errorf("fastfetch: proxy URL %q contains control characters", RedactProxyURL(raw))
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("fastfetch: proxy URL must not be empty")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("fastfetch: invalid proxy URL %q: malformed URL syntax", RedactProxyURL(trimmed))
	}
	if u.Opaque != "" {
		return nil, fmt.Errorf("fastfetch: invalid proxy URL %q: opaque URLs are not supported", RedactProxyURL(trimmed))
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("fastfetch: unsupported proxy scheme %q in %q (allowed: http, https, socks5, socks5h)", u.Scheme, RedactProxyURL(trimmed))
	}
	if u.Host == "" || strings.HasSuffix(u.Host, ":") {
		return nil, fmt.Errorf("fastfetch: proxy URL %q has empty host or port", RedactProxyURL(trimmed))
	}
	host := u.Hostname()
	if host == "" || strings.ContainsAny(host, " \t") {
		return nil, fmt.Errorf("fastfetch: proxy URL %q has empty or invalid host", RedactProxyURL(trimmed))
	}
	if strings.Contains(host, "%") {
		return nil, fmt.Errorf("fastfetch: proxy URL %q must not contain IPv6 zone identifiers", RedactProxyURL(trimmed))
	}
	if portStr := u.Port(); portStr != "" {
		p, perr := strconv.Atoi(portStr)
		if perr != nil || p < 1 || p > 65535 {
			return nil, fmt.Errorf("fastfetch: proxy URL %q has invalid port %q", RedactProxyURL(trimmed), portStr)
		}
	}
	if IsNonCanonicalIPv4Literal(host) {
		return nil, fmt.Errorf("fastfetch: proxy URL %q uses a non-canonical IPv4 literal", RedactProxyURL(trimmed))
	}
	if isAlwaysBlockedMetadataHost(host) {
		return nil, fmt.Errorf("fastfetch: proxy URL %q targets a blocked cloud metadata host", RedactProxyURL(trimmed))
	}
	if ip := ParseHostIP(host); ip != nil && IsBlockedIP(ip, true) {
		return nil, fmt.Errorf("fastfetch: proxy URL %q targets a blocked reserved/metadata IP", RedactProxyURL(trimmed))
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("fastfetch: proxy URL %q must not contain query or fragment", RedactProxyURL(trimmed))
	}
	cp := *u
	cp.Scheme = scheme
	return &cp, nil
}

// RedactProxyURL replaces any userinfo credentials (user:pass@) in a proxy URL with "***@",
// strips query/fragment components, and removes ASCII control bytes so proxy credentials
// never leak into logs, diagnostics, or error messages.
func RedactProxyURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err == nil && u.Scheme != "" && u.Host != "" && u.Opaque == "" && !hasASCIIControlChars(s) {
		scheme := strings.ToLower(u.Scheme)
		if u.User != nil {
			return stripASCIIControlBytes(scheme + "://***@" + u.Host + u.Path)
		}
		return stripASCIIControlBytes(scheme + "://" + u.Host + u.Path)
	}
	// Fallback parser for malformed URLs, unencoded '@' in passwords, or embedded control chars.
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		s = s[:idx]
	}
	s = stripASCIIControlBytes(s)
	authStart := 0
	if strings.HasPrefix(s, "//") {
		authStart = 2
		for authStart < len(s) && (s[authStart] == '/' || s[authStart] == '\\') {
			authStart++
		}
	} else if sep := strings.Index(s, "://"); sep >= 0 {
		authStart = sep + 3
		for authStart < len(s) && (s[authStart] == '/' || s[authStart] == '\\') {
			authStart++
		}
	} else if colon := strings.IndexByte(s, ':'); colon > 0 && colon+1 < len(s) &&
		(s[colon+1] == '/' || s[colon+1] == '\\') && isValidURLScheme(s[:colon]) {
		authStart = colon + 1
		for authStart < len(s) && (s[authStart] == '/' || s[authStart] == '\\') {
			authStart++
		}
	}
	rest := s[authStart:]
	authority := rest
	if sep := strings.IndexAny(rest, "/\\"); sep >= 0 {
		authority = rest[:sep]
	}
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		s = s[:authStart] + "***@" + rest[at+1:]
	}
	return stripASCIIControlBytes(s)
}

func defaultPortForProxyScheme(scheme string) string {
	switch strings.ToLower(scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	case "socks5", "socks5h":
		return "1080"
	default:
		return ""
	}
}

func normalizedProxyHostPort(u *url.URL) (host, port string) {
	host = strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(u.Hostname(), "[]"))), ".")
	port = strings.TrimSpace(u.Port())
	if port == "" {
		port = defaultPortForProxyScheme(u.Scheme)
	}
	return host, port
}

func matchesProxyEndpoint(addr, proxyHost, proxyPort string) bool {
	reqHost, reqPort, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil || reqPort == "" || reqPort != proxyPort {
		return false
	}
	h := strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(reqHost, "[]"))), ".")
	if h == "" {
		return false
	}
	reqIP := net.ParseIP(h)
	proxyIP := net.ParseIP(proxyHost)
	if reqIP != nil && proxyIP != nil {
		return reqIP.Equal(proxyIP)
	}
	return reqIP == nil && proxyIP == nil && h == proxyHost
}

// newProxyEndpointDialer builds a net.Dialer for connecting specifically to an operator-configured
// proxy endpoint. It permits loopback/LAN proxy hosts (e.g. 127.0.0.1:7890, 127.0.0.1:9050,
// 10.x corporate proxies) while still refusing always-blocked cloud metadata/unspecified/multicast IPs.
func newProxyEndpointDialer(timeout time.Duration) *net.Dialer {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
		Control: func(_, resolvedAddr string, _ syscall.RawConn) error {
			ipStr := resolvedAddr
			if h, _, err := net.SplitHostPort(resolvedAddr); err == nil {
				ipStr = h
			}
			ip := ParseHostIP(ipStr)
			if IsBlockedIP(ip, true) {
				return fmt.Errorf("fastfetch: blocked proxy connection to reserved/metadata IP %s", ipStr)
			}
			return nil
		},
	}
}

// NewSOCKS5Dialer constructs a pure-Go RFC 1928 SOCKS5 TCP dialer (supporting RFC 1929
// username/password authentication when userinfo is present).
//
// For socks5h://, hostnames (including Tor .onion addresses) are sent directly to the proxy
// via ATYP=0x03 (DOMAINNAME) with zero local DNS lookups.
// For socks5://, IPv4 literals use ATYP=0x01, IPv6 literals use ATYP=0x04, and domain names
// use ATYP=0x03 (avoiding local DNS poisoning in restricted networks).
func NewSOCKS5Dialer(proxyURL *url.URL, timeout time.Duration) (func(ctx context.Context, network, addr string) (net.Conn, error), error) {
	if proxyURL == nil {
		return nil, errors.New("fastfetch: nil SOCKS5 proxy URL")
	}
	validated, err := ValidateProxyURL(proxyURL.String())
	if err != nil {
		return nil, err
	}
	if validated.Scheme != "socks5" && validated.Scheme != "socks5h" {
		return nil, fmt.Errorf("fastfetch: SOCKS5 dialer requires socks5:// or socks5h:// scheme, got %q", validated.Scheme)
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	var hasAuth bool
	var username, password string
	if validated.User != nil {
		username = validated.User.Username()
		password, _ = validated.User.Password()
		if len(username) > 255 || len(password) > 255 {
			return nil, fmt.Errorf("fastfetch: SOCKS5 credentials exceed 255-byte RFC 1929 limit for %s", RedactProxyURL(validated.String()))
		}
		hasAuth = true
	}

	proxyHost, proxyPort := normalizedProxyHostPort(validated)
	proxyAddr := net.JoinHostPort(proxyHost, proxyPort)
	redactedProxy := RedactProxyURL(validated.String())
	baseDialer := newProxyEndpointDialer(timeout)

	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch network {
		case "tcp", "tcp4", "tcp6":
		default:
			return nil, fmt.Errorf("fastfetch: SOCKS5 dialer supports TCP only (unsupported network %q)", network)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		targetHost, targetPortStr, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("fastfetch: invalid SOCKS5 target address %q: %w", addr, err)
		}
		portNum, err := strconv.ParseUint(targetPortStr, 10, 16)
		if err != nil || portNum == 0 {
			p, lerr := net.LookupPort("tcp", targetPortStr)
			if lerr != nil || p < 1 || p > 65535 {
				return nil, fmt.Errorf("fastfetch: invalid SOCKS5 target port %q", targetPortStr)
			}
			portNum = uint64(p)
		}
		targetHost = strings.Trim(strings.TrimSpace(targetHost), "[]")
		if targetHost == "" {
			return nil, errors.New("fastfetch: empty SOCKS5 target host")
		}

		deadline := time.Now().Add(timeout)
		if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
			deadline = ctxDeadline
		}
		dialCtx, cancelDial := context.WithDeadline(ctx, deadline)
		defer cancelDial()

		conn, err := baseDialer.DialContext(dialCtx, "tcp", proxyAddr)
		if err != nil {
			return nil, fmt.Errorf("fastfetch: dial SOCKS5 proxy %s: %w", redactedProxy, err)
		}

		if err := conn.SetDeadline(deadline); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("fastfetch: set SOCKS5 handshake deadline: %w", err)
		}

		// Interrupt a blocked handshake immediately if ctx is canceled before deadline.
		handshakeDone := make(chan struct{})
		watchDone := make(chan struct{})
		go func() {
			defer close(watchDone)
			select {
			case <-ctx.Done():
				_ = conn.SetDeadline(time.Now())
			case <-handshakeDone:
			}
		}()

		hsErr := socks5Handshake(conn, targetHost, uint16(portNum), hasAuth, username, password)
		close(handshakeDone)
		<-watchDone

		if hsErr != nil {
			_ = conn.Close()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("fastfetch: SOCKS5 proxy %s: %w", redactedProxy, hsErr)
		}

		// Clear handshake deadline so subsequent HTTP/P2P streaming I/O is governed by its own timeouts.
		if err := conn.SetDeadline(time.Time{}); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("fastfetch: clear SOCKS5 deadline: %w", err)
		}
		return conn, nil
	}, nil
}

func socks5Handshake(conn net.Conn, targetHost string, targetPort uint16, hasAuth bool, username, password string) error {
	// 1. RFC 1928 §3: Version identifier / method selection.
	var greeting []byte
	if hasAuth {
		greeting = []byte{0x05, 0x02, 0x00, 0x02} // VER=5, NMETHODS=2, NO_AUTH(0x00), USERPASS(0x02)
	} else {
		greeting = []byte{0x05, 0x01, 0x00} // VER=5, NMETHODS=1, NO_AUTH(0x00)
	}
	if _, err := conn.Write(greeting); err != nil {
		return fmt.Errorf("write greeting: %w", err)
	}
	var methodResp [2]byte
	if _, err := io.ReadFull(conn, methodResp[:]); err != nil {
		return fmt.Errorf("read method selection: %w", err)
	}
	if methodResp[0] != 0x05 {
		return fmt.Errorf("unexpected SOCKS version 0x%02x", methodResp[0])
	}
	switch methodResp[1] {
	case 0x00:
		// No authentication required.
	case 0x02:
		if !hasAuth {
			return errors.New("proxy requires username/password authentication")
		}
		// RFC 1929 subnegotiation: [0x01, ULEN, UNAME, PLEN, PASSWD].
		authReq := make([]byte, 0, 3+len(username)+len(password))
		authReq = append(authReq, 0x01, byte(len(username)))
		authReq = append(authReq, username...)
		authReq = append(authReq, byte(len(password)))
		authReq = append(authReq, password...)
		if _, err := conn.Write(authReq); err != nil {
			return fmt.Errorf("write auth: %w", err)
		}
		var authResp [2]byte
		if _, err := io.ReadFull(conn, authResp[:]); err != nil {
			return fmt.Errorf("read auth reply: %w", err)
		}
		if authResp[0] != 0x01 || authResp[1] != 0x00 {
			return fmt.Errorf("authentication failed (status 0x%02x)", authResp[1])
		}
	case 0xff:
		return errors.New("no acceptable authentication methods")
	default:
		return fmt.Errorf("unsupported authentication method 0x%02x", methodResp[1])
	}

	// 2. RFC 1928 §4: CONNECT request [VER=5, CMD=1, RSV=0, ATYP, DST.ADDR, DST.PORT].
	req := make([]byte, 0, 7+len(targetHost))
	req = append(req, 0x05, 0x01, 0x00)
	if ip := net.ParseIP(targetHost); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			req = append(req, 0x01) // IPv4
			req = append(req, ip4...)
		} else {
			req = append(req, 0x04) // IPv6
			req = append(req, ip.To16()...)
		}
	} else {
		if len(targetHost) > 255 {
			return fmt.Errorf("target hostname %q exceeds 255-byte SOCKS5 limit", targetHost)
		}
		req = append(req, 0x03, byte(len(targetHost))) // DOMAINNAME (remote DNS resolution)
		req = append(req, targetHost...)
	}
	var portBuf [2]byte
	binary.BigEndian.PutUint16(portBuf[:], targetPort)
	req = append(req, portBuf[:]...)

	if _, err := conn.Write(req); err != nil {
		return fmt.Errorf("write connect request: %w", err)
	}

	// 3. RFC 1928 §6: CONNECT reply [VER, REP, RSV, ATYP, BND.ADDR, BND.PORT].
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return fmt.Errorf("read connect reply: %w", err)
	}
	if hdr[0] != 0x05 {
		return fmt.Errorf("unexpected SOCKS reply version 0x%02x", hdr[0])
	}
	if hdr[1] != 0x00 {
		return fmt.Errorf("connect rejected: %s (code 0x%02x)", socks5ReplyText(hdr[1]), hdr[1])
	}

	// Drain BND.ADDR + BND.PORT completely so the stream starts cleanly at application byte 0.
	var discardLen int
	switch hdr[3] {
	case 0x01: // IPv4 + port
		discardLen = 4 + 2
	case 0x04: // IPv6 + port
		discardLen = 16 + 2
	case 0x03: // 1-byte length + domain + port
		var lenBuf [1]byte
		if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
			return fmt.Errorf("read bound domain length: %w", err)
		}
		discardLen = int(lenBuf[0]) + 2
	default:
		return fmt.Errorf("unsupported reply address type 0x%02x", hdr[3])
	}
	var discardBuf [258]byte
	if _, err := io.ReadFull(conn, discardBuf[:discardLen]); err != nil {
		return fmt.Errorf("read bound address: %w", err)
	}
	return nil
}

func socks5ReplyText(code byte) string {
	switch code {
	case 0x01:
		return "general SOCKS server failure"
	case 0x02:
		return "connection not allowed by ruleset"
	case 0x03:
		return "network unreachable"
	case 0x04:
		return "host unreachable"
	case 0x05:
		return "connection refused"
	case 0x06:
		return "TTL expired"
	case 0x07:
		return "command not supported"
	case 0x08:
		return "address type not supported"
	default:
		return "unknown SOCKS5 error"
	}
}

func isOnionHost(host string) bool {
	h := strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]"))), ".")
	return h == "onion" || strings.HasSuffix(h, ".onion")
}

// validateTargetHostForProxy enforces SSRF invariants on the logical destination host BEFORE
// handing a request to an HTTP(S) or SOCKS5 proxy:
//   - Always blocks cloud metadata hostnames (metadata.google.internal, metadata.goog),
//     non-canonical IPv4 literals, and always-blocked metadata/unspecified/multicast IPs
//     (e.g. 169.254.169.254, 100.100.100.200, 0.0.0.0, fd00:ec2::254) even when allowExplicitLocal is true.
//   - When allowExplicitLocal is false, blocks local/private literal targets (127.0.0.1, localhost,
//     .internal, .local, .home.arpa, RFC 1918, ::1, etc.) unless explicitly present in allowedLocalHosts.
//   - Enforces that .onion hosts are only permitted when allowOnion is true (socks5h:// or HTTP proxy).
func validateTargetHostForProxy(rawHost string, allowExplicitLocal bool, allowedSet map[string]bool, allowOnion bool) error {
	norm := strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(rawHost, "[]"))), ".")
	if norm == "" {
		return errors.New("fastfetch: empty target host")
	}
	if isAlwaysBlockedMetadataHost(norm) {
		return fmt.Errorf("fastfetch: blocked request to cloud metadata host %q", rawHost)
	}
	if isOnionHost(norm) {
		if !allowOnion {
			return fmt.Errorf("fastfetch: blocked .onion target %q without socks5h:// proxy", rawHost)
		}
		return nil
	}
	if IsNonCanonicalIPv4Literal(rawHost) {
		return fmt.Errorf("fastfetch: blocked request to non-canonical IPv4 literal %q", rawHost)
	}
	if ip := ParseHostIP(rawHost); ip != nil && IsBlockedIP(ip, true) {
		return fmt.Errorf("fastfetch: blocked request to reserved/metadata IP %s", ip)
	}
	if !allowExplicitLocal && !allowedSet[norm] && isLocalOrPrivateHost(rawHost) {
		return fmt.Errorf("fastfetch: blocked request to local/private host %q", rawHost)
	}
	return nil
}

// NewSafeTransportWithProxy constructs a high-throughput HTTP/1.1 *http.Transport configured
// with explicit proxy routing and SSRF protections.
//
// Security invariant (Proxy Dialing vs. Direct SSRF Blocking):
//   - When proxyURL == "": uses http.ProxyFromEnvironment wrapped with target-host SSRF checks
//     plus SafeDialContext(allowExplicitLocal). Operator-configured env proxy endpoints
//     (e.g. HTTP_PROXY=http://127.0.0.1:7890 or ALL_PROXY=socks5h://127.0.0.1:9050) may live on
//     loopback/LAN and are connected cleanly, while direct unproxied dials to private/loopback
//     targets (when allowExplicitLocal is false) and cloud metadata IPs (always) are blocked.
//   - When proxyURL is http:// or https://: connects ONLY to the exact configured proxy host:port
//     via a proxy-endpoint dialer (allowing loopback/LAN proxies while blocking metadata IPs),
//     routes any other dial through SafeDialContext(allowExplicitLocal), and validates request
//     target hosts before forwarding to the proxy.
//   - When proxyURL is socks5:// or socks5h://: sets Proxy to nil and DialContext directly to an
//     SSRF-guarded pure-Go RFC 1928 SOCKS5 dialer (preserving ATYP=0x03 remote hostname resolution
//     so socks5h:// Tor .onion traffic never leaks DNS locally).
func NewSafeTransportWithProxy(allowExplicitLocal bool, proxyURL string) (*http.Transport, error) {
	return NewSafeTransportWithProxyOptions(allowExplicitLocal, DefaultConcurrency, proxyURL)
}

// proxyFromEnv resolves HTTP_PROXY, HTTPS_PROXY, ALL_PROXY, and NO_PROXY (both upper and
// lower case) dynamically without net/http's process-wide sync.Once cache, and adds support
// for ALL_PROXY/all_proxy (commonly used for Tor socks5h://127.0.0.1:9050).
func proxyFromEnv(req *http.Request) (*url.URL, error) {
	if req == nil || req.URL == nil {
		return nil, nil
	}
	u := req.URL
	if !useProxyForTarget(u) {
		return nil, nil
	}
	var raw string
	switch strings.ToLower(u.Scheme) {
	case "https":
		raw = firstNonEmptyEnv("HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy")
	case "http":
		raw = firstNonEmptyEnv("HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy")
	default:
		raw = firstNonEmptyEnv("ALL_PROXY", "all_proxy")
	}
	if raw == "" {
		return nil, nil
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("fastfetch: invalid env proxy %q: malformed URL syntax", RedactProxyURL(raw))
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("fastfetch: invalid env proxy %q: empty host", RedactProxyURL(raw))
	}
	return parsed, nil
}

// useProxyForTarget applies standard NO_PROXY / loopback exclusion rules for env proxies.
func useProxyForTarget(target *url.URL) bool {
	if target == nil || target.Host == "" {
		return false
	}
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(target.Hostname(), "[]"))), ".")
	if host == "" {
		return false
	}
	// Standard Go httpproxy convention: localhost and loopback IPs bypass env proxies.
	if host == "localhost" {
		return false
	}
	var targetAddr netip.Addr
	hasAddr := false
	if a, err := netip.ParseAddr(host); err == nil {
		targetAddr = a.Unmap()
		hasAddr = true
		if targetAddr.IsLoopback() {
			return false
		}
	}

	noProxy := firstNonEmptyEnv("NO_PROXY", "no_proxy")
	if noProxy == "" {
		return true
	}
	targetPort := target.Port()
	if targetPort == "" {
		if strings.EqualFold(target.Scheme, "https") {
			targetPort = "443"
		} else if strings.EqualFold(target.Scheme, "http") {
			targetPort = "80"
		}
	}

	for _, entry := range strings.Split(noProxy, ",") {
		p := strings.ToLower(strings.TrimSpace(entry))
		if p == "" {
			continue
		}
		if p == "*" {
			return false
		}
		// CIDR prefix match (e.g. 10.0.0.0/8).
		if strings.Contains(p, "/") {
			if pfx, err := netip.ParsePrefix(p); err == nil && hasAddr && pfx.Contains(targetAddr) {
				return false
			}
			continue
		}
		// Optional host:port entry.
		pHost, pPort := p, ""
		if h, pt, err := net.SplitHostPort(p); err == nil {
			pHost, pPort = h, pt
		}
		pHost = strings.TrimRight(strings.Trim(pHost, "[]"), ".")
		if pPort != "" && pPort != targetPort {
			continue
		}
		if pAddr, err := netip.ParseAddr(pHost); err == nil {
			if hasAddr && pAddr.Unmap() == targetAddr {
				return false
			}
			continue
		}
		if hasAddr {
			continue
		}
		if strings.HasPrefix(pHost, ".") {
			if strings.HasSuffix(host, pHost) {
				return false
			}
		} else if host == pHost || strings.HasSuffix(host, "."+pHost) {
			return false
		}
	}
	return true
}

// NewSafeTransportWithProxyOptions is NewSafeTransportWithProxy with explicit concurrency sizing
// and optional allowlisted local hostnames (e.g. a local CatalogAPI host).
func NewSafeTransportWithProxyOptions(allowExplicitLocal bool, concurrency int, proxyURL string, allowedLocalHosts ...string) (*http.Transport, error) {
	if concurrency <= 0 {
		concurrency = DefaultConcurrency
	}
	maxConns := concurrency * 2
	if maxConns < 16 {
		maxConns = 16
	}
	allowedSet := make(map[string]bool, len(allowedLocalHosts))
	for _, h := range allowedLocalHosts {
		if norm := strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(h, "[]"))), "."); norm != "" {
			allowedSet[norm] = true
		}
	}

	tr := &http.Transport{
		ForceAttemptHTTP2:     false,
		TLSNextProto:          make(map[string]func(string, *tls.Conn) http.RoundTripper),
		MaxIdleConns:          maxConns,
		MaxIdleConnsPerHost:   maxConns,
		MaxConnsPerHost:       maxConns,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}

	trimmedProxy := strings.TrimSpace(proxyURL)
	if trimmedProxy == "" {
		tr.Proxy = func(req *http.Request) (*url.URL, error) {
			if req == nil || req.URL == nil {
				return proxyFromEnv(req)
			}
			pURL, err := proxyFromEnv(req)
			if err != nil {
				return nil, err
			}
			allowOnion := pURL != nil && strings.EqualFold(pURL.Scheme, "socks5h")
			if verr := validateTargetHostForProxy(req.URL.Hostname(), allowExplicitLocal, allowedSet, allowOnion); verr != nil {
				return nil, verr
			}
			if pURL == nil {
				// Direct connection (e.g. HTTP_PROXY set for an https:// request or excluded by NO_PROXY).
				// Refuse direct connections targeting an env-proxy host:port when local access is not
				// permitted so SafeDialContext's env-proxy exemption cannot be abused for direct SSRF.
				normHost := strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(req.URL.Hostname(), "[]"))), ".")
				targetPort := strings.TrimSpace(req.URL.Port())
				if targetPort == "" {
					switch strings.ToLower(req.URL.Scheme) {
					case "http":
						targetPort = "80"
					case "https":
						targetPort = "443"
					}
				}
				if normHost != "" && targetPort != "" && !allowExplicitLocal && !allowedSet[normHost] {
					targetAddr := net.JoinHostPort(normHost, targetPort)
					if isConfiguredEnvProxyAddr(targetAddr) {
						return nil, fmt.Errorf("fastfetch: blocked direct request to configured env proxy endpoint %q", targetAddr)
					}
				}
			}
			return pURL, nil
		}
		tr.DialContext = SafeDialContext(allowExplicitLocal, allowedLocalHosts...)
		return tr, nil
	}

	parsed, err := ValidateProxyURL(trimmedProxy)
	if err != nil {
		return nil, err
	}

	switch parsed.Scheme {
	case "http", "https":
		proxyHost, proxyPort := normalizedProxyHostPort(parsed)
		proxyDialer := newProxyEndpointDialer(30 * time.Second)
		fallbackSafeDial := SafeDialContextDirect(allowExplicitLocal, allowedLocalHosts...)
		fixedProxy := http.ProxyURL(parsed)

		tr.Proxy = func(req *http.Request) (*url.URL, error) {
			if req != nil && req.URL != nil {
				// Allow .onion through an explicit HTTP tunnel proxy (e.g. Tor HTTPTunnelPort / Privoxy)
				// since the proxy performs hostname resolution remotely.
				if verr := validateTargetHostForProxy(req.URL.Hostname(), allowExplicitLocal, allowedSet, true); verr != nil {
					return nil, verr
				}
			}
			return fixedProxy(req)
		}
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if matchesProxyEndpoint(addr, proxyHost, proxyPort) {
				return proxyDialer.DialContext(ctx, network, addr)
			}
			return fallbackSafeDial(ctx, network, addr)
		}
		return tr, nil

	case "socks5", "socks5h":
		socksDial, err := NewSOCKS5Dialer(parsed, 30*time.Second)
		if err != nil {
			return nil, err
		}
		allowOnion := parsed.Scheme == "socks5h"
		tr.Proxy = nil
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			host := addr
			if h, _, serr := net.SplitHostPort(addr); serr == nil {
				host = h
			}
			if verr := validateTargetHostForProxy(host, allowExplicitLocal, allowedSet, allowOnion); verr != nil {
				return nil, verr
			}
			return socksDial(ctx, network, addr)
		}
		return tr, nil

	default:
		return nil, fmt.Errorf("fastfetch: unsupported proxy scheme %q", parsed.Scheme)
	}
}

// NewSafeHTTPClientWithProxy builds an *http.Client backed by NewSafeTransportWithProxy and
// SafeCheckRedirect (blocking HTTPS-to-HTTP downgrades, private/metadata SSRF redirects,
// and leaking Authorization headers off HTTPS huggingface.co).
func NewSafeHTTPClientWithProxy(timeout time.Duration, allowExplicitLocal bool, proxyURL string) (*http.Client, error) {
	tr, err := NewSafeTransportWithProxy(allowExplicitLocal, proxyURL)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Transport:     tr,
		Timeout:       timeout,
		CheckRedirect: SafeCheckRedirect,
	}, nil
}

// DetectLocalTorProxy probes standard local Tor SOCKS5 ports (127.0.0.1:9050 for Tor daemon,
// then 127.0.0.1:9150 for Tor Browser) with a fast 250ms per-port timeout and returns
// "socks5h://127.0.0.1:<port>" for the first listening port, or "" if neither is listening.
func DetectLocalTorProxy(ctx context.Context) string {
	return detectLocalTorProxy(ctx, []string{"127.0.0.1:9050", "127.0.0.1:9150"}, 250*time.Millisecond)
}

func detectLocalTorProxy(ctx context.Context, addrs []string, timeout time.Duration) string {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = 250 * time.Millisecond
	}
	for _, addr := range addrs {
		if ctx.Err() != nil {
			return ""
		}
		probeCtx, cancel := context.WithTimeout(ctx, timeout)
		d := net.Dialer{Timeout: timeout}
		conn, err := d.DialContext(probeCtx, "tcp", addr)
		cancel()
		if err == nil {
			_ = conn.Close()
			return "socks5h://" + addr
		}
	}
	return ""
}
