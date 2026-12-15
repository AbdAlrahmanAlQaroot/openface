package p2p

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/anacrolix/torrent"
)

const (
	NATReachableOpen       = "open"
	NATReachableFirewalled = "firewalled"
	NATReachableUnknown    = "unknown"

	natProbeMaxTimeout      = 2 * time.Second
	defaultUPnPProbeTimeout = natProbeMaxTimeout
	maxUPnPProbeTimeout     = 5 * time.Second
	ssdpMulticastAddr       = "239.255.255.250:1900"
	maxIGDResponseBytes     = 256 << 10 // 256 KiB hard response cap for IGD XML and SOAP replies
	maxIGDXMLDepth          = 16
	maxSOAPErrorValueBytes  = 64
	maxSSDPCandidates       = 4
	maxSSDPPackets          = 64
	maxSSDPLocalIfaces      = 4
)

var ssdpSearchTargets = []string{
	"urn:schemas-upnp-org:device:InternetGatewayDevice:1",
	"urn:schemas-upnp-org:device:InternetGatewayDevice:2",
}

// NATStatus summarizes the node's BitTorrent listen port, UPnP port-mapping state,
// IPv6 connectivity, and whether inbound peer connections are reachable.
type NATStatus struct {
	ListenPort        int    `json:"listen_port"`
	UPnPEnabled       bool   `json:"upnp_enabled"`
	UPnPMapped        bool   `json:"upnp_mapped"`
	ExternalReachable string `json:"external_reachable"` // "open", "firewalled", or "unknown"
	ExternalIP        string `json:"external_ip,omitempty"`
	IPv6Available     bool   `json:"ipv6_available"`
	Detail            string `json:"detail,omitempty"`
}

type localNetInfo struct {
	ipv6Available bool
	hasPublicIPv4 bool
	publicIPv4    string
}

type upnpProbeFunc func(ctx context.Context) upnpProbeResult
type localNetDetectFunc func() localNetInfo

type upnpProbeResult struct {
	found      bool
	externalIP net.IP
	extErr     error
}

type upnpProbeFlight struct {
	done chan struct{}
	res  upnpProbeResult
}

// upnpProbeCoordinator single-flights UPnP SSDP discovery + read-only GetExternalIPAddress
// queries with a hard context deadline so timed-out or tarpitted probes never accumulate
// background goroutines, leak UDP/TCP sockets, or permanently wedge inFlight.
type upnpProbeCoordinator struct {
	mu               sync.Mutex
	inFlight         *upnpProbeFlight
	minFlightTimeout time.Duration // Optional test override; 0 defaults to defaultUPnPProbeTimeout
}

var defaultUPnPProbe = &upnpProbeCoordinator{}

func (c *upnpProbeCoordinator) probe(ctx context.Context, timeout time.Duration, probeFn upnpProbeFunc) (upnpProbeResult, bool) {
	if c == nil {
		c = defaultUPnPProbe
	}
	if probeFn == nil || timeout <= 0 || ctx.Err() != nil {
		return upnpProbeResult{}, false
	}
	minFlight := c.minFlightTimeout
	if minFlight <= 0 {
		minFlight = defaultUPnPProbeTimeout
	}
	flightTimeout := timeout
	if flightTimeout < minFlight {
		flightTimeout = minFlight
	}
	if flightTimeout > maxUPnPProbeTimeout {
		flightTimeout = maxUPnPProbeTimeout
	}

	c.mu.Lock()
	flight := c.inFlight
	if flight == nil {
		flight = &upnpProbeFlight{done: make(chan struct{})}
		c.inFlight = flight
		go func(f *upnpProbeFlight, fn upnpProbeFunc, d time.Duration) {
			flightCtx, cancel := context.WithTimeout(context.Background(), d)
			defer cancel()
			defer func() {
				c.mu.Lock()
				if c.inFlight == f {
					c.inFlight = nil
				}
				c.mu.Unlock()
				close(f.done)
			}()
			defer func() {
				if r := recover(); r != nil {
					f.res = upnpProbeResult{extErr: fmt.Errorf("UPnP probe panic: %v", r)}
				}
			}()
			f.res = fn(flightCtx)
		}(flight, probeFn, flightTimeout)
	}
	c.mu.Unlock()

	select {
	case <-flight.done:
		return flight.res, true
	case <-ctx.Done():
		return upnpProbeResult{}, false
	}
}

// isRFC1918LANIPv4 reports whether ip is strictly a private RFC1918 LAN IPv4 address:
// 10.0.0.0/8, 172.16.0.0/12, or 192.168.0.0/16. Explicitly rejects loopback (127.0.0.0/8),
// link-local/IMDS (169.254.0.0/16), multicast (224.0.0.0/4), unspecified (0.0.0.0),
// CGNAT (100.64.0.0/10), public IPs, and non-IPv4 addresses.
func isRFC1918LANIPv4(ip net.IP) bool {
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	switch {
	case v4[0] == 10:
		return true
	case v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31:
		return true
	case v4[0] == 192 && v4[1] == 168:
		return true
	default:
		return false
	}
}

// parseStrictIPv4Literal parses host ONLY if it is a canonical dotted-quad IPv4 literal
// (rejecting hostnames, IPv6 brackets, IPv4-mapped IPv6, octal/hex/shorthand forms).
func parseStrictIPv4Literal(host string) (net.IP, bool) {
	if host == "" || strings.ContainsAny(host, ":[] \t\r\n") {
		return nil, false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return nil, false
	}
	v4 := ip.To4()
	if v4 == nil || v4.String() != host {
		return nil, false
	}
	return v4, true
}

// validateIGDURL strictly validates a UPnP SSDP LOCATION or resolved IGD controlURL:
//   - Scheme MUST be http:// (no https, file, opaque, or other schemes)
//   - No userinfo allowed
//   - Host MUST be a strict literal IPv4 address matching the exact UDP SSDP reply senderIP
//   - senderIP MUST be a private RFC1918 LAN IPv4 address (rejecting loopback, IMDS,
//     multicast, unspecified, CGNAT, public, and cross-host IPs)
func validateIGDURL(rawURL string, senderIP net.IP) (*url.URL, error) {
	senderV4 := senderIP.To4()
	if !isRFC1918LANIPv4(senderV4) {
		return nil, fmt.Errorf("UPnP sender IP %v is not a private RFC1918 LAN IPv4 address", senderIP)
	}
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, errors.New("empty UPnP URL")
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < 0x20 || trimmed[i] == 0x7f {
			return nil, errors.New("UPnP URL contains control characters")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid UPnP URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "http") || u.Opaque != "" {
		return nil, fmt.Errorf("unsupported UPnP URL scheme %q (only http:// allowed)", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("UPnP URL must not contain userinfo")
	}
	if u.Host == "" {
		return nil, errors.New("UPnP URL missing host")
	}
	if strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("UPnP URL has empty port")
	}
	if portStr := u.Port(); portStr != "" {
		p, pErr := strconv.Atoi(portStr)
		if pErr != nil || p < 1 || p > 65535 || strconv.Itoa(p) != portStr {
			return nil, fmt.Errorf("invalid UPnP URL port %q", portStr)
		}
	}
	hostIP, ok := parseStrictIPv4Literal(u.Hostname())
	if !ok {
		return nil, fmt.Errorf("UPnP URL host %q must be a literal IPv4 address", u.Hostname())
	}
	if !isRFC1918LANIPv4(hostIP) {
		return nil, fmt.Errorf("UPnP URL IP %s is not a private RFC1918 LAN IPv4 address", hostIP)
	}
	if !hostIP.Equal(senderV4) {
		return nil, fmt.Errorf("UPnP URL host %s does not match SSDP sender IP %s", hostIP, senderV4)
	}
	u.Scheme = "http"
	return u, nil
}

func buildSSDPSearchRequest(searchTarget string) []byte {
	return []byte("M-SEARCH * HTTP/1.1\r\n" +
		"HOST: " + ssdpMulticastAddr + "\r\n" +
		"MAN: \"ssdp:discover\"\r\n" +
		"MX: 1\r\n" +
		"ST: " + searchTarget + "\r\n" +
		"\r\n")
}

func isAcceptableSSDPST(st string) bool {
	s := strings.ToLower(strings.TrimSpace(st))
	if s == "" {
		return true
	}
	return s == "upnp:rootdevice" ||
		strings.HasPrefix(s, "urn:schemas-upnp-org:device:internetgatewaydevice:") ||
		strings.HasPrefix(s, "urn:schemas-upnp-org:service:wanipconnection:") ||
		strings.HasPrefix(s, "urn:schemas-upnp-org:service:wanpppconnection:")
}

// parseSSDPLocation parses an HTTP 200 SSDP M-SEARCH response packet, enforces that any
// present ST header targets an IGD, WANIPConnection, WANPPPConnection, or upnp:rootdevice,
// and extracts its LOCATION header.
func parseSSDPLocation(pkt []byte) (string, bool) {
	if len(pkt) == 0 {
		return "", false
	}
	sc := bufio.NewScanner(bytes.NewReader(pkt))
	if !sc.Scan() {
		return "", false
	}
	statusLine := strings.TrimSpace(sc.Text())
	upperStatus := strings.ToUpper(statusLine)
	if !strings.HasPrefix(upperStatus, "HTTP/1.1 200") && !strings.HasPrefix(upperStatus, "HTTP/1.0 200") {
		return "", false
	}
	var loc string
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			break
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		name := strings.TrimSpace(line[:colon])
		val := strings.TrimSpace(line[colon+1:])
		if strings.EqualFold(name, "ST") {
			if val != "" && !isAcceptableSSDPST(val) {
				return "", false
			}
		} else if strings.EqualFold(name, "LOCATION") && loc == "" && val != "" {
			loc = val
		}
	}
	if loc == "" {
		return "", false
	}
	return loc, true
}

func remainingProbeTimeout(ctx context.Context) time.Duration {
	rem := defaultUPnPProbeTimeout
	if ctx != nil {
		if dl, ok := ctx.Deadline(); ok {
			rem = time.Until(dl)
		}
	}
	if rem > maxUPnPProbeTimeout {
		rem = maxUPnPProbeTimeout
	}
	return rem
}

func newHardenedIGDHTTPClient(ctx context.Context, senderV4 net.IP, customTransport http.RoundTripper) (*http.Client, error) {
	if !isRFC1918LANIPv4(senderV4) {
		return nil, fmt.Errorf("UPnP sender IP %v is not RFC1918 LAN IPv4", senderV4)
	}
	rem := remainingProbeTimeout(ctx)
	if rem <= 0 {
		return nil, context.DeadlineExceeded
	}
	rt := customTransport
	if rt == nil {
		pinnedIP := senderV4.String()
		dialer := &net.Dialer{Timeout: rem}
		rt = &http.Transport{
			Proxy:             nil, // Never route LAN UPnP probes through HTTP_PROXY
			DisableKeepAlives: true,
			DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, fmt.Errorf("invalid IGD dial address %q: %w", addr, err)
				}
				ip, ok := parseStrictIPv4Literal(host)
				if !ok || !isRFC1918LANIPv4(ip) || !ip.Equal(senderV4) {
					return nil, fmt.Errorf("blocked IGD dial to non-matching host %q (expected %s)", host, pinnedIP)
				}
				return dialer.DialContext(dctx, "tcp4", net.JoinHostPort(pinnedIP, port))
			},
		}
	}
	return &http.Client{
		Transport: rt,
		Timeout:   rem,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func readBoundedIGDBody(r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxIGDResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxIGDResponseBytes {
		return nil, fmt.Errorf("UPnP response exceeded %d-byte limit", maxIGDResponseBytes)
	}
	return raw, nil
}

type igdService struct {
	ServiceType string
	ControlURL  string
}

var cp1252HighTable = [32]rune{
	0x20AC, 0xFFFD, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021, // 0x80..0x87
	0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0xFFFD, 0x017D, 0xFFFD, // 0x88..0x8F
	0xFFFD, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, // 0x90..0x97
	0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0xFFFD, 0x017E, 0x0178, // 0x98..0x9F
}

type iso88591Reader struct {
	r       io.Reader
	cp1252  bool
	err     error
	pending [utf8.UTFMax]byte
	pOff    int
	pLen    int
	buf     [512]byte
	bOff    int
	bLen    int
}

func (lr *iso88591Reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	written := 0
	if lr.pOff < lr.pLen {
		n := copy(p, lr.pending[lr.pOff:lr.pLen])
		lr.pOff += n
		written += n
		if written == len(p) {
			return written, nil
		}
	}
	for written < len(p) {
		if lr.bOff >= lr.bLen {
			if written > 0 {
				return written, nil
			}
			if lr.err != nil {
				return 0, lr.err
			}
			n, err := lr.r.Read(lr.buf[:])
			lr.bOff = 0
			lr.bLen = n
			if err != nil {
				lr.err = err
			}
			if n == 0 {
				return 0, err
			}
		}
		b := lr.buf[lr.bOff]
		lr.bOff++
		if b < 0x80 {
			p[written] = b
			written++
			continue
		}
		var r rune
		if lr.cp1252 && b < 0xA0 {
			r = cp1252HighTable[b-0x80]
		} else {
			r = rune(b)
		}
		var enc [utf8.UTFMax]byte
		k := utf8.EncodeRune(enc[:], r)
		if len(p)-written >= k {
			copy(p[written:], enc[:k])
			written += k
		} else {
			rem := len(p) - written
			copy(p[written:], enc[:rem])
			written += rem
			copy(lr.pending[:], enc[rem:k])
			lr.pOff = 0
			lr.pLen = k - rem
			return written, nil
		}
	}
	return written, nil
}

func igdXMLCharsetReader(charset string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(charset)) {
	case "utf-8", "utf8", "us-ascii", "ascii":
		return input, nil
	case "iso-8859-1", "iso8859-1", "iso_8859-1", "latin1", "latin-1", "l1":
		return &iso88591Reader{r: input}, nil
	case "windows-1252", "cp1252":
		return &iso88591Reader{r: input, cp1252: true}, nil
	default:
		return nil, fmt.Errorf("unsupported XML charset %q", charset)
	}
}

func truncateSOAPErrorValue(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

func isWANConnectionServiceType(st string) int {
	switch strings.TrimSpace(st) {
	case "urn:schemas-upnp-org:service:WANIPConnection:2":
		return 3
	case "urn:schemas-upnp-org:service:WANIPConnection:1":
		return 2
	case "urn:schemas-upnp-org:service:WANPPPConnection:1":
		return 1
	default:
		return 0
	}
}

// parseIGDControlURL parses an IGD root device XML document via a streaming depth-bounded
// xml.Decoder (rejecting nesting > maxIGDXMLDepth immediately), locates a read-only
// WANIPConnection or WANPPPConnection service, resolves its controlURL against validated
// URLBase or locationURL, and strictly validates the resolved controlURL against senderIP.
func parseIGDControlURL(xmlBytes []byte, locationURL *url.URL, senderIP net.IP) (serviceType string, controlURL *url.URL, err error) {
	dec := xml.NewDecoder(bytes.NewReader(xmlBytes))
	dec.CharsetReader = igdXMLCharsetReader

	var (
		stack        []string
		urlBase      string
		inService    bool
		serviceDepth int
		curSvc       igdService
		bestPrio     int
		bestSvc      igdService
		captureField string
		captureDepth int
		textBuf      strings.Builder
	)

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", nil, fmt.Errorf("parse IGD XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
			depth := len(stack)
			if depth > maxIGDXMLDepth {
				return "", nil, fmt.Errorf("parse IGD XML: nesting depth exceeds %d", maxIGDXMLDepth)
			}
			if depth == 2 && strings.EqualFold(t.Name.Local, "URLBase") {
				captureField = "URLBase"
				captureDepth = depth
				textBuf.Reset()
			} else if !inService && depth >= 3 &&
				strings.EqualFold(t.Name.Local, "service") &&
				strings.EqualFold(stack[depth-2], "serviceList") &&
				strings.EqualFold(stack[depth-3], "device") {
				inService = true
				serviceDepth = depth
				curSvc = igdService{}
			} else if inService && depth == serviceDepth+1 {
				if strings.EqualFold(t.Name.Local, "serviceType") {
					captureField = "serviceType"
					captureDepth = depth
					textBuf.Reset()
				} else if strings.EqualFold(t.Name.Local, "controlURL") {
					captureField = "controlURL"
					captureDepth = depth
					textBuf.Reset()
				}
			}
		case xml.CharData:
			if captureField != "" && len(stack) == captureDepth {
				textBuf.Write(t)
			}
		case xml.EndElement:
			depth := len(stack)
			if captureField != "" && depth == captureDepth {
				val := strings.TrimSpace(textBuf.String())
				switch captureField {
				case "URLBase":
					if urlBase == "" {
						urlBase = val
					}
				case "serviceType":
					curSvc.ServiceType = val
				case "controlURL":
					curSvc.ControlURL = val
				}
				captureField = ""
				captureDepth = 0
				textBuf.Reset()
			}
			if inService && depth == serviceDepth {
				if prio := isWANConnectionServiceType(curSvc.ServiceType); prio > bestPrio && curSvc.ControlURL != "" {
					bestPrio = prio
					bestSvc = curSvc
				}
				inService = false
				serviceDepth = 0
			}
			if depth > 0 {
				stack = stack[:depth-1]
			}
		}
	}

	baseURL := locationURL
	if urlBase != "" {
		validatedBase, bErr := validateIGDURL(urlBase, senderIP)
		if bErr != nil {
			return "", nil, fmt.Errorf("invalid IGD URLBase: %w", bErr)
		}
		baseURL = validatedBase
	}
	if baseURL == nil {
		return "", nil, errors.New("missing IGD base URL")
	}
	if bestPrio == 0 || bestSvc.ControlURL == "" {
		return "", nil, errors.New("IGD XML contains no WANIPConnection/WANPPPConnection service")
	}

	ctrlRef, err := url.Parse(bestSvc.ControlURL)
	if err != nil {
		return "", nil, fmt.Errorf("parse IGD controlURL: %w", err)
	}
	resolved := baseURL.ResolveReference(ctrlRef)
	validatedCtrl, err := validateIGDURL(resolved.String(), senderIP)
	if err != nil {
		return "", nil, fmt.Errorf("invalid IGD controlURL: %w", err)
	}
	return bestSvc.ServiceType, validatedCtrl, nil
}

// parseSOAPExternalIP extracts <NewExternalIPAddress> from a UPnP GetExternalIPAddress SOAP
// reply using streaming depth-bounded XML parsing and bounded error diagnostics.
func parseSOAPExternalIP(xmlBytes []byte) (net.IP, error) {
	dec := xml.NewDecoder(bytes.NewReader(xmlBytes))
	dec.CharsetReader = igdXMLCharsetReader

	depth := 0
	inIP := false
	ipDepth := 0
	var ipBuf strings.Builder
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse SOAP XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth > maxIGDXMLDepth {
				return nil, fmt.Errorf("parse SOAP XML: nesting depth exceeds %d", maxIGDXMLDepth)
			}
			if !inIP && strings.EqualFold(t.Name.Local, "NewExternalIPAddress") {
				inIP = true
				ipDepth = depth
				ipBuf.Reset()
			}
		case xml.CharData:
			if inIP && depth == ipDepth {
				ipBuf.Write(t)
			}
		case xml.EndElement:
			if inIP && depth == ipDepth {
				rawIP := strings.TrimSpace(ipBuf.String())
				ip := net.ParseIP(rawIP)
				if ip == nil {
					return nil, fmt.Errorf("invalid external IP %q in SOAP response", truncateSOAPErrorValue(rawIP, maxSOAPErrorValueBytes))
				}
				return ip, nil
			}
			if depth > 0 {
				depth--
			}
		}
	}
	return nil, errors.New("SOAP response missing NewExternalIPAddress")
}

// fetchIGDExternalIP fetches the IGD root description XML from location, discovers and validates
// the WAN connection controlURL, and issues a strictly read-only SOAP GetExternalIPAddress query.
func fetchIGDExternalIP(ctx context.Context, location string, senderIP net.IP, transport http.RoundTripper) (net.IP, error) {
	ip, _, err := fetchIGDExternalIPDetailed(ctx, location, senderIP, transport)
	return ip, err
}

// fetchIGDExternalIPDetailed returns foundIGD=true ONLY when the candidate actually exposed a
// valid WANIPConnection/WANPPPConnection service with a validated controlURL.
func fetchIGDExternalIPDetailed(ctx context.Context, location string, senderIP net.IP, transport http.RoundTripper) (net.IP, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	locURL, err := validateIGDURL(location, senderIP)
	if err != nil {
		return nil, false, err
	}
	senderV4 := senderIP.To4()

	// 1. Fetch IGD root description XML.
	descClient, err := newHardenedIGDHTTPClient(ctx, senderV4, transport)
	if err != nil {
		return nil, false, err
	}
	descReq, err := http.NewRequestWithContext(ctx, http.MethodGet, locURL.String(), nil)
	if err != nil {
		return nil, false, err
	}
	descResp, err := descClient.Do(descReq)
	if err != nil {
		return nil, false, fmt.Errorf("fetch IGD description: %w", err)
	}
	descBody, readErr := readBoundedIGDBody(descResp.Body)
	_ = descResp.Body.Close()
	if descResp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("fetch IGD description returned HTTP %d", descResp.StatusCode)
	}
	if readErr != nil {
		return nil, false, fmt.Errorf("read IGD description: %w", readErr)
	}

	serviceType, ctrlURL, err := parseIGDControlURL(descBody, locURL, senderV4)
	if err != nil {
		return nil, false, err
	}

	// Candidate exposed a validated WANIPConnection/WANPPPConnection service -> confirmed IGD.
	// 2. Issue strictly read-only SOAP GetExternalIPAddress call against validated controlURL.
	soapClient, err := newHardenedIGDHTTPClient(ctx, senderV4, transport)
	if err != nil {
		return nil, true, err
	}
	soapEnvelope := fmt.Sprintf(
		`<?xml version="1.0" encoding="utf-8"?>`+
			`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">`+
			`<s:Body><u:GetExternalIPAddress xmlns:u="%s"></u:GetExternalIPAddress></s:Body>`+
			`</s:Envelope>`,
		serviceType,
	)
	soapReq, err := http.NewRequestWithContext(ctx, http.MethodPost, ctrlURL.String(), strings.NewReader(soapEnvelope))
	if err != nil {
		return nil, true, err
	}
	soapReq.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	soapReq.Header.Set("SOAPAction", fmt.Sprintf(`"%s#GetExternalIPAddress"`, serviceType))

	soapResp, err := soapClient.Do(soapReq)
	if err != nil {
		return nil, true, fmt.Errorf("SOAP GetExternalIPAddress: %w", err)
	}
	soapBody, soapReadErr := readBoundedIGDBody(soapResp.Body)
	_ = soapResp.Body.Close()
	if soapResp.StatusCode != http.StatusOK {
		return nil, true, fmt.Errorf("SOAP GetExternalIPAddress returned HTTP %d", soapResp.StatusCode)
	}
	if soapReadErr != nil {
		return nil, true, fmt.Errorf("read SOAP GetExternalIPAddress: %w", soapReadErr)
	}
	ip, err := parseSOAPExternalIP(soapBody)
	return ip, true, err
}

type ssdpCandidate struct {
	senderIP net.IP
	location string
}

// localRFC1918BindAddrs returns ":0" plus up to maxIfaces active non-loopback RFC1918 LAN
// IPv4 bind addresses ("<ip>:0") so SSDP M-SEARCH works reliably on multi-homed hosts (VPN/Docker/WSL).
func localRFC1918BindAddrs(maxIfaces int) []string {
	addrs := []string{":0"}
	if maxIfaces <= 0 {
		return addrs
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return addrs
	}
	seen := make(map[string]bool, maxIfaces)
	added := 0
	for _, iface := range ifaces {
		if added >= maxIfaces {
			break
		}
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		ifAddrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range ifAddrs {
			if added >= maxIfaces {
				break
			}
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			v4 := ip.To4()
			if !isRFC1918LANIPv4(v4) {
				continue
			}
			ipStr := v4.String()
			if seen[ipStr] {
				continue
			}
			seen[ipStr] = true
			addrs = append(addrs, net.JoinHostPort(ipStr, "0"))
			added++
		}
	}
	return addrs
}

func readSSDPFromConn(
	discCtx context.Context,
	discCancel context.CancelFunc,
	pc net.PacketConn,
	pktCount *atomic.Int32,
	candMu *sync.Mutex,
	seen map[string]bool,
	candCount *int,
	candCh chan<- ssdpCandidate,
) {
	buf := make([]byte, 4096)
	for {
		if discCtx.Err() != nil {
			return
		}
		n, from, rErr := pc.ReadFrom(buf)
		if rErr != nil {
			return
		}
		if pktCount.Add(1) > maxSSDPPackets {
			discCancel()
			return
		}
		udpAddr, ok := from.(*net.UDPAddr)
		if !ok || udpAddr == nil {
			continue
		}
		senderV4 := udpAddr.IP.To4()
		if !isRFC1918LANIPv4(senderV4) {
			continue
		}
		loc, ok := parseSSDPLocation(buf[:n])
		if !ok {
			continue
		}
		validURL, vErr := validateIGDURL(loc, senderV4)
		if vErr != nil {
			continue
		}
		normLoc := validURL.String()
		candMu.Lock()
		if seen[normLoc] || *candCount >= maxSSDPCandidates {
			full := *candCount >= maxSSDPCandidates
			candMu.Unlock()
			if full {
				discCancel()
				return
			}
			continue
		}
		seen[normLoc] = true
		*candCount++
		full := *candCount >= maxSSDPCandidates
		candMu.Unlock()

		ipCopy := make(net.IP, len(senderV4))
		copy(ipCopy, senderV4)
		candCh <- ssdpCandidate{senderIP: ipCopy, location: normLoc}
		if full {
			discCancel()
			return
		}
	}
}

func probeSSDPCandidates(
	ctx context.Context,
	candCh <-chan ssdpCandidate,
	cancelDiscovery context.CancelFunc,
	transport http.RoundTripper,
) upnpProbeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, probeCancel := context.WithCancel(ctx)
	defer probeCancel()

	type candidateOutcome struct {
		ip    net.IP
		isIGD bool
		err   error
	}
	resCh := make(chan candidateOutcome, maxSSDPCandidates)

	var wg sync.WaitGroup
	launched := 0
	inFlight := 0
	var foundIGD bool
	var lastIGDErr error

	handleOutcome := func(out candidateOutcome) (upnpProbeResult, bool) {
		if out.err == nil && out.ip != nil {
			probeCancel()
			if cancelDiscovery != nil {
				cancelDiscovery()
			}
			return upnpProbeResult{
				found:      true,
				externalIP: out.ip,
			}, true
		}
		if out.isIGD {
			foundIGD = true
			lastIGDErr = out.err
		}
		return upnpProbeResult{}, false
	}

	candOpen := true
	for candOpen || inFlight > 0 {
		if !candOpen || launched >= maxSSDPCandidates {
			if inFlight == 0 {
				break
			}
			select {
			case out := <-resCh:
				inFlight--
				if win, ok := handleOutcome(out); ok {
					wg.Wait()
					return win
				}
			case <-probeCtx.Done():
				goto done
			}
			continue
		}

		select {
		case cand, ok := <-candCh:
			if !ok {
				candOpen = false
				continue
			}
			launched++
			inFlight++
			wg.Add(1)
			go func(c ssdpCandidate) {
				defer wg.Done()
				ip, isIGD, err := fetchIGDExternalIPDetailed(probeCtx, c.location, c.senderIP, transport)
				resCh <- candidateOutcome{ip: ip, isIGD: isIGD, err: err}
			}(cand)
		case out := <-resCh:
			inFlight--
			if win, ok := handleOutcome(out); ok {
				wg.Wait()
				return win
			}
		case <-probeCtx.Done():
			goto done
		}
	}

done:
	probeCancel()
	if cancelDiscovery != nil {
		cancelDiscovery()
	}
	wg.Wait()
	for {
		select {
		case out := <-resCh:
			if out.err == nil && out.ip != nil {
				return upnpProbeResult{
					found:      true,
					externalIP: out.ip,
				}
			}
			if out.isIGD {
				foundIGD = true
				lastIGDErr = out.err
			}
		default:
			if foundIGD {
				return upnpProbeResult{
					found:  true,
					extErr: lastIGDErr,
				}
			}
			return upnpProbeResult{}
		}
	}
}

func defaultUPnPProbeFn(ctx context.Context) upnpProbeResult {
	if ctx == nil || ctx.Err() != nil {
		return upnpProbeResult{}
	}
	rem := remainingProbeTimeout(ctx)
	if rem <= 0 {
		return upnpProbeResult{}
	}
	mcastAddr, err := net.ResolveUDPAddr("udp4", ssdpMulticastAddr)
	if err != nil {
		return upnpProbeResult{}
	}

	// Reserve roughly half of the probe budget (capped at 750ms) for UDP discovery while
	// incrementally probing validated candidates as soon as replies arrive.
	ssdpWait := rem / 2
	if ssdpWait > 750*time.Millisecond {
		ssdpWait = 750 * time.Millisecond
	}
	if ssdpWait < 100*time.Millisecond && rem >= 100*time.Millisecond {
		ssdpWait = 100 * time.Millisecond
	}
	ssdpDeadline := time.Now().Add(ssdpWait)
	if dl, ok := ctx.Deadline(); ok && dl.Before(ssdpDeadline) {
		ssdpDeadline = dl
	}

	discCtx, discCancel := context.WithDeadline(ctx, ssdpDeadline)
	defer discCancel()

	var conns []net.PacketConn
	for _, bindAddr := range localRFC1918BindAddrs(maxSSDPLocalIfaces) {
		pc, err := net.ListenPacket("udp4", bindAddr)
		if err != nil {
			continue
		}
		if err := pc.SetDeadline(ssdpDeadline); err != nil {
			_ = pc.Close()
			continue
		}
		sentAny := false
		for _, st := range ssdpSearchTargets {
			if _, wErr := pc.WriteTo(buildSSDPSearchRequest(st), mcastAddr); wErr == nil {
				sentAny = true
			}
		}
		if !sentAny {
			_ = pc.Close()
			continue
		}
		conns = append(conns, pc)
	}
	if len(conns) == 0 {
		return upnpProbeResult{}
	}

	var pktCount atomic.Int32
	var candMu sync.Mutex
	seen := make(map[string]bool, maxSSDPCandidates)
	candCount := 0
	candCh := make(chan ssdpCandidate, maxSSDPCandidates)

	var wg sync.WaitGroup
	for _, pc := range conns {
		conn := pc
		stopCancel := context.AfterFunc(discCtx, func() {
			_ = conn.SetDeadline(time.Now())
		})
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer conn.Close()
			defer stopCancel()
			readSSDPFromConn(discCtx, discCancel, conn, &pktCount, &candMu, seen, &candCount, candCh)
		}()
	}

	doneClosing := make(chan struct{})
	go func() {
		wg.Wait()
		close(candCh)
		close(doneClosing)
	}()
	defer func() {
		discCancel()
		<-doneClosing
	}()

	return probeSSDPCandidates(ctx, candCh, discCancel, nil)
}

func defaultDetectLocalNet() localNetInfo {
	var info localNetInfo
	ifaces, err := net.Interfaces()
	if err != nil {
		return info
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
				continue
			}
			if v4 := ip.To4(); v4 != nil {
				if !isPrivateOrReservedIP(v4) && !info.hasPublicIPv4 {
					info.hasPublicIPv4 = true
					info.publicIPv4 = v4.String()
				}
				continue
			}
			if ip.IsGlobalUnicast() && !ip.IsPrivate() && !isPrivateOrReservedIP(ip) {
				info.ipv6Available = true
			}
		}
	}
	return info
}

func (e *Engine) hasIncomingPeers() bool {
	if e == nil {
		return false
	}
	if e.incomingPeers != nil && e.incomingPeers.Load() > 0 {
		return true
	}
	if e.client == nil {
		return false
	}
	for _, t := range e.client.Torrents() {
		for _, pc := range t.PeerConns() {
			if pc != nil && pc.Discovery == torrent.PeerSourceIncoming {
				return true
			}
		}
	}
	return false
}

// FastNATStatus returns an immediate non-blocking NAT status snapshot using only live engine
// counters and local interface inspection (zero network I/O).
func (e *Engine) FastNATStatus() NATStatus {
	netInfo := defaultDetectLocalNet()
	if e == nil || e.client == nil {
		return NATStatus{
			ExternalReachable: NATReachableUnknown,
			ExternalIP:        netInfo.publicIPv4,
			IPv6Available:     netInfo.ipv6Available,
			Detail:            "P2P engine not running",
		}
	}
	st := NATStatus{
		ListenPort:        e.ListenPort(),
		UPnPEnabled:       e.upnpEnabled,
		ExternalReachable: NATReachableUnknown,
		ExternalIP:        netInfo.publicIPv4,
		IPv6Available:     netInfo.ipv6Available,
	}
	if e.hasIncomingPeers() {
		st.ExternalReachable = NATReachableOpen
		st.Detail = "inbound P2P connections confirmed"
	} else if !e.upnpEnabled {
		st.Detail = "UPnP disabled; ensure listen port is forwarded for inbound peers"
	} else if netInfo.hasPublicIPv4 {
		st.Detail = "host has public IPv4 interface; awaiting inbound peer confirmation"
	} else {
		st.Detail = "awaiting UPnP probe or inbound peer confirmation"
	}
	return st
}

// NATStatus inspects live incoming peer telemetry, local IPv6 availability, and (when UPnP is
// enabled) performs a strictly bounded (<=2s), single-flight, read-only local UPnP IGD check
// without mutating router port mappings or contacting external servers.
func (e *Engine) NATStatus(ctx context.Context) NATStatus {
	if e == nil || e.client == nil {
		netInfo := defaultDetectLocalNet()
		return NATStatus{
			ExternalReachable: NATReachableUnknown,
			ExternalIP:        netInfo.publicIPv4,
			IPv6Available:     netInfo.ipv6Available,
			Detail:            "P2P engine not running",
		}
	}
	port := e.ListenPort()
	hasIncoming := e.hasIncomingPeers()
	connectedPeers := e.Stats().ConnectedPeers
	return probeNAT(ctx, defaultUPnPProbe, port, e.upnpEnabled, hasIncoming, connectedPeers, defaultUPnPProbeFn, defaultDetectLocalNet)
}

// ProbePortNAT performs a standalone, read-only, single-flight, strictly bounded (<=2s) NAT & UPnP
// gateway probe suitable for CLI diagnostics (`openface doctor`, `openface status`). Never mutates
// router port mappings, never sends private IPs to external servers, and never blocks past ctx or 2s.
func ProbePortNAT(ctx context.Context, listenPort int, upnpEnabled bool) NATStatus {
	return probeNAT(ctx, defaultUPnPProbe, listenPort, upnpEnabled, false, 0, defaultUPnPProbeFn, defaultDetectLocalNet)
}

func probeNAT(
	ctx context.Context,
	coord *upnpProbeCoordinator,
	listenPort int,
	upnpEnabled bool,
	hasIncoming bool,
	connectedPeers int,
	probeFn upnpProbeFunc,
	detectNetFn localNetDetectFunc,
) NATStatus {
	if ctx == nil {
		ctx = context.Background()
	}
	netInfo := detectNetFn()
	st := NATStatus{
		ListenPort:        listenPort,
		UPnPEnabled:       upnpEnabled,
		ExternalReachable: NATReachableUnknown,
		ExternalIP:        netInfo.publicIPv4,
		IPv6Available:     netInfo.ipv6Available,
	}

	upnpPublicGateway := false
	if upnpEnabled && ctx.Err() == nil && probeFn != nil {
		timeout := natProbeMaxTimeout
		if dl, ok := ctx.Deadline(); ok {
			if rem := time.Until(dl); rem < timeout {
				timeout = rem
			}
		}
		if timeout > 0 {
			probeCtx, cancel := context.WithTimeout(ctx, timeout)
			res, completed := coord.probe(probeCtx, timeout, probeFn)
			cancel()

			if completed && res.found {
				if res.extErr == nil && res.externalIP != nil {
					if isPrivateOrReservedIP(res.externalIP) {
						st.ExternalReachable = NATReachableFirewalled
						st.Detail = "UPnP gateway reported private/CGNAT external IP (double NAT)"
					} else {
						st.ExternalIP = res.externalIP.String()
						upnpPublicGateway = true
						st.Detail = "UPnP gateway discovered with public external IP"
					}
				} else if res.extErr != nil {
					st.Detail = fmt.Sprintf("UPnP gateway found but external IP query failed: %v", res.extErr)
				}
			}
		}
	}

	if hasIncoming {
		st.ExternalReachable = NATReachableOpen
		if st.Detail == "" {
			st.Detail = "inbound P2P connections confirmed"
		}
		return st
	}

	if st.ExternalReachable == NATReachableUnknown {
		switch {
		case connectedPeers > 0 && !st.UPnPMapped && !upnpPublicGateway && !netInfo.hasPublicIPv4 && !netInfo.ipv6Available:
			st.ExternalReachable = NATReachableFirewalled
			st.Detail = "connected to outbound peers only; no inbound connections or UPnP mapping detected"
		case !upnpEnabled && st.Detail == "":
			st.Detail = "UPnP disabled; ensure listen port is forwarded for inbound peers"
		case netInfo.hasPublicIPv4 && st.Detail == "":
			st.Detail = "host has public IPv4 interface; awaiting inbound peer confirmation"
		case netInfo.ipv6Available && st.Detail == "":
			st.Detail = "IPv6 global unicast available; no UPnP gateway detected"
		case st.Detail == "":
			st.Detail = "no UPnP gateway detected; verify router port forwarding if behind NAT"
		}
	}

	return st
}
