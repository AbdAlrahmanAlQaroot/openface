package p2p

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidateIGDURLStrictSenderAndRFC1918Enforcement(t *testing.T) {
	validCases := []struct {
		url      string
		senderIP string
	}{
		{"http://192.168.1.1:5000/rootDesc.xml", "192.168.1.1"},
		{"http://10.0.0.1/igd.xml", "10.0.0.1"},
		{"http://172.16.0.1:1900/ctl/IPConn", "172.16.0.1"},
		{"http://172.31.255.254:49152/desc.xml", "172.31.255.254"},
		{"HTTP://192.168.0.1:80/desc.xml", "192.168.0.1"},
	}
	for _, tc := range validCases {
		u, err := validateIGDURL(tc.url, net.ParseIP(tc.senderIP))
		if err != nil {
			t.Fatalf("expected valid IGD URL %q from %s, got err=%v", tc.url, tc.senderIP, err)
		}
		if u.Scheme != "http" || u.Hostname() != tc.senderIP {
			t.Fatalf("unexpected parsed URL %+v for %q", u, tc.url)
		}
	}

	rejectedCases := []struct {
		name     string
		url      string
		senderIP string
	}{
		// Loopback
		{"loopback_both", "http://127.0.0.1:5000/desc.xml", "127.0.0.1"},
		{"loopback_other", "http://127.0.0.2:5000/desc.xml", "127.0.0.2"},
		{"loopback_from_lan", "http://127.0.0.1:5000/desc.xml", "192.168.1.1"},
		// Cloud IMDS / link-local
		{"imds_both", "http://169.254.169.254/latest/meta-data/", "169.254.169.254"},
		{"imds_from_lan", "http://169.254.169.254/latest/meta-data/", "192.168.1.1"},
		// Multicast / unspecified / CGNAT / public
		{"multicast", "http://239.255.255.250:1900/desc.xml", "239.255.255.250"},
		{"unspecified", "http://0.0.0.0:5000/desc.xml", "0.0.0.0"},
		{"cgnat", "http://100.64.0.1:5000/desc.xml", "100.64.0.1"},
		{"public_ip", "http://8.8.8.8:5000/desc.xml", "8.8.8.8"},
		{"172_15_not_rfc1918", "http://172.15.0.1/desc.xml", "172.15.0.1"},
		{"172_32_not_rfc1918", "http://172.32.0.1/desc.xml", "172.32.0.1"},
		// Cross-host mismatch on LAN
		{"cross_host_same_subnet", "http://192.168.1.2:5000/desc.xml", "192.168.1.1"},
		{"cross_host_other_rfc1918", "http://10.0.0.1:5000/desc.xml", "192.168.1.1"},
		// Disallowed schemes & userinfo & hostnames & IPv6
		{"https_scheme", "https://192.168.1.1:5000/desc.xml", "192.168.1.1"},
		{"file_scheme", "file:///etc/passwd", "192.168.1.1"},
		{"gopher_scheme", "gopher://192.168.1.1:70/", "192.168.1.1"},
		{"userinfo", "http://admin:pass@192.168.1.1:5000/desc.xml", "192.168.1.1"},
		{"hostname", "http://router.local:5000/desc.xml", "192.168.1.1"},
		{"ipv6_loopback", "http://[::1]:5000/desc.xml", "192.168.1.1"},
		{"ipv4_mapped_ipv6", "http://[::ffff:192.168.1.1]:5000/desc.xml", "192.168.1.1"},
		{"empty_port", "http://192.168.1.1:/desc.xml", "192.168.1.1"},
		{"control_char", "http://192.168.1.1:5000/desc\r\n.xml", "192.168.1.1"},
	}
	for _, tc := range rejectedCases {
		if u, err := validateIGDURL(tc.url, net.ParseIP(tc.senderIP)); err == nil {
			t.Fatalf("SECURITY (%s): validateIGDURL(%q, %s) must fail, got %+v", tc.name, tc.url, tc.senderIP, u)
		}
	}
}

func TestSSDPBuildAndParseLocation(t *testing.T) {
	req1 := string(buildSSDPSearchRequest(ssdpSearchTargets[0]))
	if !strings.Contains(req1, "M-SEARCH * HTTP/1.1\r\n") ||
		!strings.Contains(req1, "HOST: 239.255.255.250:1900\r\n") ||
		!strings.Contains(req1, "ST: urn:schemas-upnp-org:device:InternetGatewayDevice:1\r\n") {
		t.Fatalf("unexpected SSDP M-SEARCH request:\n%s", req1)
	}
	req2 := string(buildSSDPSearchRequest(ssdpSearchTargets[1]))
	if !strings.Contains(req2, "ST: urn:schemas-upnp-org:device:InternetGatewayDevice:2\r\n") {
		t.Fatalf("unexpected SSDP IGD:2 request:\n%s", req2)
	}

	reply := "HTTP/1.1 200 OK\r\nCACHE-CONTROL: max-age=120\r\nlocation: http://192.168.1.1:5000/rootDesc.xml\r\nST: urn:schemas-upnp-org:device:InternetGatewayDevice:1\r\n\r\n"
	loc, ok := parseSSDPLocation([]byte(reply))
	if !ok || loc != "http://192.168.1.1:5000/rootDesc.xml" {
		t.Fatalf("parseSSDPLocation = (%q, %v), want http://192.168.1.1:5000/rootDesc.xml", loc, ok)
	}

	if _, ok := parseSSDPLocation([]byte("NOTIFY * HTTP/1.1\r\nLOCATION: http://192.168.1.1/desc.xml\r\n\r\n")); ok {
		t.Fatal("expected non-200 SSDP NOTIFY packet to be rejected")
	}
}

func TestFetchIGDExternalIPValidXMLAndSOAP(t *testing.T) {
	const igdXML = `<?xml version="1.0"?>
<root xmlns="urn:schemas-upnp-org:device-1-0">
  <device>
    <deviceType>urn:schemas-upnp-org:device:InternetGatewayDevice:1</deviceType>
    <deviceList>
      <device>
        <deviceType>urn:schemas-upnp-org:device:WANDevice:1</deviceType>
        <deviceList>
          <device>
            <deviceType>urn:schemas-upnp-org:device:WANConnectionDevice:1</deviceType>
            <serviceList>
              <service>
                <serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType>
                <controlURL>/ctl/IPConn</controlURL>
              </service>
            </serviceList>
          </device>
        </deviceList>
      </device>
    </deviceList>
  </device>
</root>`

	const soapReply = `<?xml version="1.0" encoding="utf-8"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/">
  <s:Body>
    <u:GetExternalIPAddressResponse xmlns:u="urn:schemas-upnp-org:service:WANIPConnection:1">
      <NewExternalIPAddress>203.0.113.42</NewExternalIPAddress>
    </u:GetExternalIPAddressResponse>
  </s:Body>
</s:Envelope>`

	var sawGetDesc, sawSOAP bool
	rt := stubRoundTripper(func(req *http.Request) (*http.Response, error) {
		switch {
		case req.Method == http.MethodGet && req.URL.String() == "http://192.168.1.1:5000/rootDesc.xml":
			sawGetDesc = true
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(igdXML)),
				Header:     make(http.Header),
			}, nil
		case req.Method == http.MethodPost && req.URL.String() == "http://192.168.1.1:5000/ctl/IPConn":
			sawSOAP = true
			action := req.Header.Get("SOAPAction")
			if action != `"urn:schemas-upnp-org:service:WANIPConnection:1#GetExternalIPAddress"` {
				t.Errorf("unexpected SOAPAction: %q", action)
			}
			bodyBytes, _ := io.ReadAll(req.Body)
			if strings.Contains(string(bodyBytes), "AddPortMapping") || !strings.Contains(string(bodyBytes), "GetExternalIPAddress") {
				t.Errorf("SECURITY: expected read-only GetExternalIPAddress SOAP body, got: %s", string(bodyBytes))
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(soapReply)),
				Header:     make(http.Header),
			}, nil
		default:
			t.Errorf("unexpected request: %s %s", req.Method, req.URL.String())
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Body:       io.NopCloser(strings.NewReader("not found")),
				Header:     make(http.Header),
			}, nil
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ip, err := fetchIGDExternalIP(ctx, "http://192.168.1.1:5000/rootDesc.xml", net.ParseIP("192.168.1.1"), rt)
	if err != nil {
		t.Fatalf("fetchIGDExternalIP failed: %v", err)
	}
	if !sawGetDesc || !sawSOAP {
		t.Fatalf("expected both description GET and SOAP POST, got desc=%v soap=%v", sawGetDesc, sawSOAP)
	}
	if ip == nil || ip.String() != "203.0.113.42" {
		t.Fatalf("external IP = %v, want 203.0.113.42", ip)
	}
}

func TestFetchIGDExternalIPRejectsCrossHostControlURLRedirectsAnd256KiBCap(t *testing.T) {
	sender := net.ParseIP("192.168.1.1")

	// 1. Cross-host / IMDS / HTTPS controlURL or URLBase inside XML must be rejected BEFORE any SOAP call.
	badXMLs := []struct {
		name string
		xml  string
	}{
		{
			name: "imds_control_url",
			xml: `<root><device><serviceList><service>` +
				`<serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType>` +
				`<controlURL>http://169.254.169.254/latest/meta-data/</controlURL>` +
				`</service></serviceList></device></root>`,
		},
		{
			name: "cross_host_lan_control_url",
			xml: `<root><device><serviceList><service>` +
				`<serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType>` +
				`<controlURL>http://192.168.1.99:5000/ctl/IPConn</controlURL>` +
				`</service></serviceList></device></root>`,
		},
		{
			name: "https_control_url",
			xml: `<root><device><serviceList><service>` +
				`<serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType>` +
				`<controlURL>https://192.168.1.1:5000/ctl/IPConn</controlURL>` +
				`</service></serviceList></device></root>`,
		},
		{
			name: "evil_urlbase",
			xml: `<root><URLBase>http://127.0.0.1:8080/</URLBase><device><serviceList><service>` +
				`<serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType>` +
				`<controlURL>/ctl/IPConn</controlURL>` +
				`</service></serviceList></device></root>`,
		},
	}
	for _, tc := range badXMLs {
		t.Run(tc.name, func(t *testing.T) {
			var soapCalls atomic.Int32
			rt := stubRoundTripper(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodPost {
					soapCalls.Add(1)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(tc.xml)),
					Header:     make(http.Header),
				}, nil
			})
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if ip, err := fetchIGDExternalIP(ctx, "http://192.168.1.1:5000/desc.xml", sender, rt); err == nil {
				t.Fatalf("SECURITY (%s): expected rejection, got ip=%v", tc.name, ip)
			}
			if soapCalls.Load() != 0 {
				t.Fatalf("SECURITY (%s): SOAP request must NEVER be sent for invalid controlURL", tc.name)
			}
		})
	}

	// 2. HTTP redirects (e.g. 302 -> IMDS or even same host) MUST NOT be followed!
	t.Run("reject_http_redirect", func(t *testing.T) {
		var reqCount atomic.Int32
		rt := stubRoundTripper(func(req *http.Request) (*http.Response, error) {
			reqCount.Add(1)
			h := make(http.Header)
			h.Set("Location", "http://169.254.169.254/latest/meta-data/")
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     h,
				Body:       io.NopCloser(strings.NewReader("redirect")),
			}, nil
		})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, err := fetchIGDExternalIP(ctx, "http://192.168.1.1:5000/desc.xml", sender, rt); err == nil {
			t.Fatal("SECURITY: redirect response must be rejected")
		}
		if reqCount.Load() != 1 {
			t.Fatalf("SECURITY: CheckRedirect must stop on first 302 without following, got %d requests", reqCount.Load())
		}
	})

	// 3. Oversized (>256 KiB) XML response is rejected cleanly by the 256 KiB cap.
	t.Run("enforce_256KiB_cap", func(t *testing.T) {
		huge := bytes.Repeat([]byte("A"), maxIGDResponseBytes+4096)
		rt := stubRoundTripper(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(huge)),
				Header:     make(http.Header),
			}, nil
		})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, err := fetchIGDExternalIP(ctx, "http://192.168.1.1:5000/desc.xml", sender, rt)
		if err == nil || !strings.Contains(err.Error(), "limit") {
			t.Fatalf("SECURITY: expected 256 KiB cap error, got %v", err)
		}
	})
}

func TestUPnPProbeCoordinatorTarpitClearsInFlight(t *testing.T) {
	coord := &upnpProbeCoordinator{minFlightTimeout: 120 * time.Millisecond}
	sender := net.ParseIP("192.168.1.1")

	// Simulate a tarpitting LAN host that holds the HTTP response open forever until ctx cancels.
	tarpitTransport := stubRoundTripper(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	tarpitProbe := func(ctx context.Context) upnpProbeResult {
		ip, err := fetchIGDExternalIP(ctx, "http://192.168.1.1:5000/desc.xml", sender, tarpitTransport)
		return upnpProbeResult{found: true, externalIP: ip, extErr: err}
	}

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	st := probeNAT(ctx, coord, 6881, true, false, 0, tarpitProbe, func() localNetInfo { return localNetInfo{} })
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("tarpit probe did not abort within deadline: took %v", elapsed)
	}
	if st.ExternalReachable != NATReachableUnknown {
		t.Fatalf("expected unknown status on tarpit timeout, got %+v", st)
	}

	// Wait briefly for the flight goroutine defer to clear coord.inFlight, and confirm
	// coord.inFlight is nil and a subsequent healthy probe succeeds cleanly!
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		coord.mu.Lock()
		stuck := coord.inFlight != nil
		coord.mu.Unlock()
		if !stuck {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	coord.mu.Lock()
	stillStuck := coord.inFlight != nil
	coord.mu.Unlock()
	if stillStuck {
		t.Fatal("SECURITY: tarpitted UPnP probe permanently wedged coord.inFlight")
	}

	stNext := probeNAT(context.Background(), coord, 6881, true, false, 0, func(context.Context) upnpProbeResult {
		return upnpProbeResult{found: true, externalIP: net.ParseIP("8.8.4.4")}
	}, func() localNetInfo { return localNetInfo{} })
	if stNext.ExternalIP != "8.8.4.4" {
		t.Fatalf("expected subsequent probe after tarpit cleanup to succeed, got %+v", stNext)
	}
}

func TestSSDPSTFilteringAndFloodPacketCap(t *testing.T) {
	// 1. Acceptable ST targets (case-insensitive) and omitted ST are accepted.
	accepted := []string{
		"HTTP/1.1 200 OK\r\nLOCATION: http://192.168.1.1:5000/desc.xml\r\nST: urn:schemas-upnp-org:device:InternetGatewayDevice:1\r\n\r\n",
		"HTTP/1.1 200 OK\r\nLOCATION: http://192.168.1.1:5000/desc.xml\r\nST: urn:schemas-upnp-org:device:InternetGatewayDevice:2\r\n\r\n",
		"HTTP/1.1 200 OK\r\nLOCATION: http://192.168.1.1:5000/desc.xml\r\nST: URN:SCHEMAS-UPNP-ORG:SERVICE:WANIPCONNECTION:1\r\n\r\n",
		"HTTP/1.1 200 OK\r\nLOCATION: http://192.168.1.1:5000/desc.xml\r\nST: urn:schemas-upnp-org:service:WANPPPConnection:1\r\n\r\n",
		"HTTP/1.1 200 OK\r\nLOCATION: http://192.168.1.1:5000/desc.xml\r\nST: upnp:rootdevice\r\n\r\n",
		"HTTP/1.1 200 OK\r\nLOCATION: http://192.168.1.1:5000/desc.xml\r\n\r\n",
	}
	for i, pkt := range accepted {
		loc, ok := parseSSDPLocation([]byte(pkt))
		if !ok || loc != "http://192.168.1.1:5000/desc.xml" {
			t.Fatalf("case %d: parseSSDPLocation failed: (%q, %v)", i, loc, ok)
		}
	}

	// 2. Non-IGD ST targets must be rejected even when ST appears AFTER LOCATION.
	rejected := []string{
		"HTTP/1.1 200 OK\r\nLOCATION: http://192.168.1.50:8008/ssdp/device-desc.xml\r\nST: urn:dial-multiscreen-org:service:dial:1\r\n\r\n",
		"HTTP/1.1 200 OK\r\nST: urn:schemas-upnp-org:device:MediaRenderer:1\r\nLOCATION: http://192.168.1.51:1400/xml/device_description.xml\r\n\r\n",
		"HTTP/1.1 200 OK\r\nLOCATION: http://192.168.1.52:1900/desc.xml\r\nST: ssdp:all\r\n\r\n",
	}
	for i, pkt := range rejected {
		if loc, ok := parseSSDPLocation([]byte(pkt)); ok {
			t.Fatalf("SECURITY case %d: non-IGD SSDP ST accepted with loc=%q", i, loc)
		}
	}

	// 3. UDP flood cap (maxSSDPPackets = 64) terminates readSSDPFromConn promptly without spinning.
	floodPC := &floodPacketConn{
		sender: &net.UDPAddr{IP: net.ParseIP("192.168.1.99"), Port: 1900},
		pkt:    []byte("HTTP/1.1 200 OK\r\nLOCATION: http://192.168.1.99:8008/desc.xml\r\nST: urn:dial-multiscreen-org:service:dial:1\r\n\r\n"),
	}
	discCtx, discCancel := context.WithTimeout(context.Background(), time.Second)
	defer discCancel()
	var pktCount atomic.Int32
	var candMu sync.Mutex
	seen := make(map[string]bool)
	candCount := 0
	candCh := make(chan ssdpCandidate, maxSSDPCandidates)

	readSSDPFromConn(discCtx, discCancel, floodPC, &pktCount, &candMu, seen, &candCount, candCh)
	if got := floodPC.reads.Load(); got != maxSSDPPackets+1 {
		t.Fatalf("expected UDP flood reader to stop after %d reads, got %d", maxSSDPPackets+1, got)
	}
	if len(candCh) != 0 {
		t.Fatalf("expected 0 candidates from non-IGD flood, got %d", len(candCh))
	}
}

type floodPacketConn struct {
	sender *net.UDPAddr
	pkt    []byte
	reads  atomic.Int32
}

func (f *floodPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	f.reads.Add(1)
	n := copy(p, f.pkt)
	return n, f.sender, nil
}
func (f *floodPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) { return len(p), nil }
func (f *floodPacketConn) Close() error                                 { return nil }
func (f *floodPacketConn) LocalAddr() net.Addr                          { return &net.UDPAddr{} }
func (f *floodPacketConn) SetDeadline(time.Time) error                  { return nil }
func (f *floodPacketConn) SetReadDeadline(time.Time) error              { return nil }
func (f *floodPacketConn) SetWriteDeadline(time.Time) error             { return nil }

func TestProbeSSDPCandidatesMultiFailoverAndFoundIGDAccuracy(t *testing.T) {
	const nonIGDXML = `<?xml version="1.0"?><root><device><deviceType>urn:schemas-upnp-org:device:MediaRenderer:1</deviceType></device></root>`
	const validIGDXML = `<?xml version="1.0"?><root><device><serviceList><service>` +
		`<serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType>` +
		`<controlURL>/ctl/IPConn</controlURL></service></serviceList></device></root>`
	const validSOAP = `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/">` +
		`<s:Body><u:GetExternalIPAddressResponse><NewExternalIPAddress>198.51.100.7</NewExternalIPAddress></u:GetExternalIPAddressResponse></s:Body></s:Envelope>`

	// 1. Candidate 1 is a non-IGD device; Candidate 2 is the real IGD router -> failover succeeds!
	rtFailover := stubRoundTripper(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case "http://192.168.1.50:8008/desc.xml":
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(nonIGDXML))}, nil
		case "http://192.168.1.1:5000/rootDesc.xml":
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(validIGDXML))}, nil
		case "http://192.168.1.1:5000/ctl/IPConn":
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(validSOAP))}, nil
		default:
			return &http.Response{StatusCode: 404, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("404"))}, nil
		}
	})
	candCh := make(chan ssdpCandidate, 2)
	candCh <- ssdpCandidate{senderIP: net.ParseIP("192.168.1.50"), location: "http://192.168.1.50:8008/desc.xml"}
	candCh <- ssdpCandidate{senderIP: net.ParseIP("192.168.1.1"), location: "http://192.168.1.1:5000/rootDesc.xml"}
	close(candCh)
	var discCanceled atomic.Bool
	res := probeSSDPCandidates(context.Background(), candCh, func() { discCanceled.Store(true) }, rtFailover)
	if !res.found || res.externalIP == nil || res.externalIP.String() != "198.51.100.7" {
		t.Fatalf("expected failover to candidate 2 (198.51.100.7), got %+v", res)
	}
	if !discCanceled.Load() {
		t.Fatal("expected discovery to be canceled immediately once external IP was obtained")
	}

	// 2. Only a non-IGD responder replies -> found MUST be false (no false "UPnP gateway found").
	candNonIGD := make(chan ssdpCandidate, 1)
	candNonIGD <- ssdpCandidate{senderIP: net.ParseIP("192.168.1.50"), location: "http://192.168.1.50:8008/desc.xml"}
	close(candNonIGD)
	resNonIGD := probeSSDPCandidates(context.Background(), candNonIGD, nil, rtFailover)
	if resNonIGD.found {
		t.Fatalf("expected found=false when only non-IGD device replied, got %+v", resNonIGD)
	}
	stNonIGD := probeNAT(context.Background(), &upnpProbeCoordinator{}, 6881, true, false, 0, func(context.Context) upnpProbeResult {
		return resNonIGD
	}, func() localNetInfo { return localNetInfo{} })
	if strings.Contains(stNonIGD.Detail, "UPnP gateway found") {
		t.Fatalf("non-IGD LAN responder produced false gateway detail: %q", stNonIGD.Detail)
	}

	// 3. Real IGD exposes WANIPConnection but SOAP fails -> found MUST be true with extErr.
	rtSoapFail := stubRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(validIGDXML))}, nil
		}
		return &http.Response{StatusCode: 500, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("soap err"))}, nil
	})
	candIGD := make(chan ssdpCandidate, 1)
	candIGD <- ssdpCandidate{senderIP: net.ParseIP("192.168.1.1"), location: "http://192.168.1.1:5000/rootDesc.xml"}
	close(candIGD)
	resSoapFail := probeSSDPCandidates(context.Background(), candIGD, nil, rtSoapFail)
	if !resSoapFail.found || resSoapFail.extErr == nil {
		t.Fatalf("expected found=true with extErr when real IGD SOAP failed, got %+v", resSoapFail)
	}
}

func TestIGDAndSOAPStreamingDepthCapBoundedErrorAndISO88591Charset(t *testing.T) {
	sender := net.ParseIP("192.168.1.1")
	locURL, _ := url.Parse("http://192.168.1.1:5000/rootDesc.xml")

	// 1. 200-deep <deviceList><device> XML must be rejected immediately by streaming depth check.
	var deepBuf bytes.Buffer
	deepBuf.WriteString(`<root><device>`)
	for i := 0; i < 200; i++ {
		deepBuf.WriteString(`<deviceList><device>`)
	}
	deepBuf.WriteString(`<serviceList><service><serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType><controlURL>/ctl</controlURL></service></serviceList>`)
	for i := 0; i < 200; i++ {
		deepBuf.WriteString(`</device></deviceList>`)
	}
	deepBuf.WriteString(`</device></root>`)
	if _, _, err := parseIGDControlURL(deepBuf.Bytes(), locURL, sender); err == nil || !strings.Contains(err.Error(), "depth") {
		t.Fatalf("SECURITY: expected nesting depth rejection for 200-deep IGD XML, got err=%v", err)
	}

	// 2. 200-deep SOAP XML (both outside and inside NewExternalIPAddress) must be rejected.
	var deepSOAP bytes.Buffer
	for i := 0; i < 200; i++ {
		deepSOAP.WriteString(`<a>`)
	}
	deepSOAP.WriteString(`<NewExternalIPAddress>203.0.113.1</NewExternalIPAddress>`)
	for i := 0; i < 200; i++ {
		deepSOAP.WriteString(`</a>`)
	}
	if _, err := parseSOAPExternalIP(deepSOAP.Bytes()); err == nil || !strings.Contains(err.Error(), "depth") {
		t.Fatalf("SECURITY: expected nesting depth rejection for 200-deep SOAP XML, got err=%v", err)
	}

	// 3. 100 KiB garbage in <NewExternalIPAddress> must be truncated to <= 64 bytes in error message!
	garbage := strings.Repeat("X", 100*1024)
	soapGarbage := `<?xml version="1.0"?><s:Envelope><s:Body><u:GetExternalIPAddressResponse><NewExternalIPAddress>` +
		garbage + `</NewExternalIPAddress></u:GetExternalIPAddressResponse></s:Body></s:Envelope>`
	_, err := parseSOAPExternalIP([]byte(soapGarbage))
	if err == nil {
		t.Fatal("expected error for garbage external IP")
	}
	if len(err.Error()) > 160 {
		t.Fatalf("SECURITY: SOAP error message was not bounded (len=%d)", len(err.Error()))
	}
	if !strings.Contains(err.Error(), "...") {
		t.Fatalf("expected truncated error suffix '...', got %q", err.Error())
	}

	// 4. encoding="ISO-8859-1" IGD XML with Latin-1 byte 0xE9 ('é') parses cleanly!
	isoIGD := append(
		[]byte(`<?xml version="1.0" encoding="ISO-8859-1"?><root><device><friendlyName>R`),
		0xE9, // 'é' in ISO-8859-1
	)
	isoIGD = append(isoIGD, []byte(`seau Gateway</friendlyName><serviceList><service>`+
		`<serviceType>urn:schemas-upnp-org:service:WANIPConnection:2</serviceType>`+
		`<controlURL>/ctl/IPConnV2</controlURL></service></serviceList></device></root>`)...)
	svcType, ctrlURL, err := parseIGDControlURL(isoIGD, locURL, sender)
	if err != nil {
		t.Fatalf("ISO-8859-1 IGD XML failed to parse: %v", err)
	}
	if svcType != "urn:schemas-upnp-org:service:WANIPConnection:2" || ctrlURL.String() != "http://192.168.1.1:5000/ctl/IPConnV2" {
		t.Fatalf("unexpected ISO-8859-1 parse result: svc=%q ctrl=%v", svcType, ctrlURL)
	}

	// Also verify encoding="ISO-8859-1" SOAP reply with Latin-1 comment parses cleanly.
	isoSOAP := append(
		[]byte(`<?xml version="1.0" encoding="ISO-8859-1"?><s:Envelope><s:Body><note>caf`),
		0xE9,
	)
	isoSOAP = append(isoSOAP, []byte(`</note><NewExternalIPAddress>198.51.100.99</NewExternalIPAddress></s:Body></s:Envelope>`)...)
	ip, err := parseSOAPExternalIP(isoSOAP)
	if err != nil || ip == nil || ip.String() != "198.51.100.99" {
		t.Fatalf("ISO-8859-1 SOAP XML failed: ip=%v err=%v", ip, err)
	}
}

func TestUPnPProbeCoordinatorPanicRecoverySharedFlightAndNilEngineNATStatus(t *testing.T) {
	// 1. Panic inside probeFn is recovered safely, clears inFlight, and next probe succeeds!
	coord := &upnpProbeCoordinator{}
	res, completed := coord.probe(context.Background(), time.Second, func(context.Context) upnpProbeResult {
		panic("boom from malformed UPnP driver")
	})
	if !completed || res.found || res.extErr == nil || !strings.Contains(res.extErr.Error(), "UPnP probe panic") {
		t.Fatalf("expected recovered panic result, got res=%+v completed=%v", res, completed)
	}
	coord.mu.Lock()
	wedged := coord.inFlight != nil
	coord.mu.Unlock()
	if wedged {
		t.Fatal("SECURITY: panic inside probeFn wedged coord.inFlight")
	}
	resAfter, okAfter := coord.probe(context.Background(), time.Second, func(context.Context) upnpProbeResult {
		return upnpProbeResult{found: true, externalIP: net.ParseIP("1.1.1.1")}
	})
	if !okAfter || !resAfter.found || resAfter.externalIP.String() != "1.1.1.1" {
		t.Fatalf("subsequent probe after panic failed: res=%+v ok=%v", resAfter, okAfter)
	}

	// 2. A 10ms caller must NOT starve a concurrent 2s caller sharing c.inFlight!
	sharedCoord := &upnpProbeCoordinator{}
	started := make(chan struct{})
	var calls atomic.Int32
	slowHealthy := func(ctx context.Context) upnpProbeResult {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-time.After(80 * time.Millisecond):
			return upnpProbeResult{found: true, externalIP: net.ParseIP("8.8.8.8")}
		case <-ctx.Done():
			return upnpProbeResult{found: true, extErr: ctx.Err()}
		}
	}

	// Launch Caller A with a 10ms timeout.
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer shortCancel()
	shortDone := make(chan bool, 1)
	go func() {
		_, ok := sharedCoord.probe(shortCtx, 10*time.Millisecond, slowHealthy)
		shortDone <- ok
	}()

	// Wait until the shared flight has started, then join as Caller B with a 2s timeout.
	<-started
	longCtx, longCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer longCancel()
	longRes, longOK := sharedCoord.probe(longCtx, 2*time.Second, slowHealthy)

	if shortOK := <-shortDone; shortOK {
		t.Fatal("expected 10ms caller to time out before 80ms probe finished")
	}
	if !longOK || !longRes.found || longRes.externalIP == nil || longRes.externalIP.String() != "8.8.8.8" {
		t.Fatalf("2s caller was starved by concurrent 10ms caller: res=%+v ok=%v", longRes, longOK)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected 1 shared flight invocation, got %d", got)
	}

	// 3. localRFC1918BindAddrs always starts with ":0" and caps extra RFC1918 sockets at maxSSDPLocalIfaces.
	addrs := localRFC1918BindAddrs(maxSSDPLocalIfaces)
	if len(addrs) == 0 || addrs[0] != ":0" {
		t.Fatalf("expected ':0' first in bind addrs, got %v", addrs)
	}
	if len(addrs) > 1+maxSSDPLocalIfaces {
		t.Fatalf("expected at most %d bind addrs, got %v", 1+maxSSDPLocalIfaces, addrs)
	}
	for _, a := range addrs[1:] {
		h, p, err := net.SplitHostPort(a)
		if err != nil || p != "0" || !isRFC1918LANIPv4(net.ParseIP(h)) {
			t.Fatalf("unexpected non-RFC1918 bind addr %q", a)
		}
	}

	// 4. Nil Engine.NATStatus populates ExternalIP identically to FastNATStatus.
	var nilEng *Engine
	fast := nilEng.FastNATStatus()
	full := nilEng.NATStatus(context.Background())
	if full.ExternalIP != fast.ExternalIP || full.IPv6Available != fast.IPv6Available || full.ExternalReachable != fast.ExternalReachable {
		t.Fatalf("nil Engine.NATStatus (%+v) diverged from FastNATStatus (%+v)", full, fast)
	}
}

type dataAndErrReader struct {
	data  []byte
	err   error
	reads atomic.Int32
}

func (r *dataAndErrReader) Read(p []byte) (int, error) {
	if r.reads.Add(1) == 1 {
		n := copy(p, r.data)
		return n, r.err
	}
	return 0, io.ErrUnexpectedEOF
}

func TestProbeSSDPCandidatesConcurrentFailoverPastTarpitAndWindows1252(t *testing.T) {
	const validIGDXML = `<?xml version="1.0"?><root><device><serviceList><service>` +
		`<serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType>` +
		`<controlURL>/ctl/IPConn</controlURL></service></serviceList></device></root>`
	const validSOAP = `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/">` +
		`<s:Body><u:GetExternalIPAddressResponse><NewExternalIPAddress>203.0.113.88</NewExternalIPAddress></u:GetExternalIPAddressResponse></s:Body></s:Envelope>`

	// 1. Tarpit candidate #1 hangs until canceled; fast real IGD candidate #2 succeeds promptly
	//    AND cancels tarpit candidate #1 immediately (no starvation, no leaked goroutine).
	tarpitStarted := make(chan struct{})
	tarpitCanceled := make(chan struct{})
	rtTarpitFailover := stubRoundTripper(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case "http://192.168.1.99:5000/tarpit.xml":
			close(tarpitStarted)
			<-req.Context().Done()
			close(tarpitCanceled)
			return nil, req.Context().Err()
		case "http://192.168.1.1:5000/rootDesc.xml":
			<-tarpitStarted
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(validIGDXML))}, nil
		case "http://192.168.1.1:5000/ctl/IPConn":
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(validSOAP))}, nil
		default:
			return &http.Response{StatusCode: 404, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("404"))}, nil
		}
	})

	candCh := make(chan ssdpCandidate, maxSSDPCandidates)
	candCh <- ssdpCandidate{senderIP: net.ParseIP("192.168.1.99"), location: "http://192.168.1.99:5000/tarpit.xml"}
	candCh <- ssdpCandidate{senderIP: net.ParseIP("192.168.1.1"), location: "http://192.168.1.1:5000/rootDesc.xml"}
	close(candCh)

	var discCanceled atomic.Bool
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	res := probeSSDPCandidates(ctx, candCh, func() { discCanceled.Store(true) }, rtTarpitFailover)
	elapsed := time.Since(start)
	if !res.found || res.externalIP == nil || res.externalIP.String() != "203.0.113.88" {
		t.Fatalf("expected failover past tarpit candidate #1 to router #2 (203.0.113.88), got %+v", res)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("tarpit candidate #1 delayed failover too long: %v", elapsed)
	}
	if !discCanceled.Load() {
		t.Fatal("expected discovery to be canceled upon valid external IP")
	}
	select {
	case <-tarpitCanceled:
	case <-time.After(time.Second):
		t.Fatal("expected sibling tarpit probe to be canceled immediately upon winner")
	}

	// 2. encoding="windows-1252" and encoding="cp1252" IGD XML with CP1252 bytes (0x80..0x9F + 0xA0..0xFF)
	//    parse cleanly while unknown charsets still fail closed.
	sender := net.ParseIP("192.168.1.1")
	locURL, _ := url.Parse("http://192.168.1.1:5000/rootDesc.xml")
	for _, enc := range []string{"windows-1252", "Windows-1252", "cp1252"} {
		winIGD := []byte(`<?xml version="1.0" encoding="` + enc + `"?><root><device><friendlyName>`)
		// Include Euro (0x80), left/right smart quotes (0x93, 0x94), em-dash (0x97), trademark (0x99), and é (0xE9).
		winIGD = append(winIGD, 0x80, ' ', 0x93, 'G', 'W', 0x94, ' ', 0x97, ' ', 0x99, ' ', 0xE9)
		winIGD = append(winIGD, []byte(`</friendlyName><serviceList><service>`+
			`<serviceType>urn:schemas-upnp-org:service:WANIPConnection:2</serviceType>`+
			`<controlURL>/ctl/Win1252</controlURL></service></serviceList></device></root>`)...)
		svcType, ctrlURL, err := parseIGDControlURL(winIGD, locURL, sender)
		if err != nil {
			t.Fatalf("%s IGD XML failed to parse: %v", enc, err)
		}
		if svcType != "urn:schemas-upnp-org:service:WANIPConnection:2" || ctrlURL.String() != "http://192.168.1.1:5000/ctl/Win1252" {
			t.Fatalf("unexpected %s parse result: svc=%q ctrl=%v", enc, svcType, ctrlURL)
		}
	}

	// Verify exact CP1252 rune mapping even when reading 1 byte at a time (exercises multi-byte UTF-8 pending buffer).
	cpReader, err := igdXMLCharsetReader("windows-1252", bytes.NewReader([]byte{0x80, 0x93, 0x94, 0x97, 0x99, 0xE9}))
	if err != nil {
		t.Fatalf("igdXMLCharsetReader(windows-1252): %v", err)
	}
	var decoded bytes.Buffer
	oneByte := make([]byte, 1)
	for {
		n, rErr := cpReader.Read(oneByte)
		if n > 0 {
			decoded.Write(oneByte[:n])
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			t.Fatalf("cp1252 1-byte Read failed: %v", rErr)
		}
	}
	const wantUTF8 = "€\u201c\u201d—™é"
	if decoded.String() != wantUTF8 {
		t.Fatalf("windows-1252 decoded %q, want %q", decoded.String(), wantUTF8)
	}

	// Unknown charset fails closed.
	if _, err := igdXMLCharsetReader("shift_jis", strings.NewReader("")); err == nil {
		t.Fatal("SECURITY: expected unsupported XML charset shift_jis to fail closed")
	}

	// 3. iso88591Reader preserves (n > 0, err != nil) without dropping err or re-reading after error.
	wantErr := io.ErrClosedPipe
	src := &dataAndErrReader{data: []byte{'O', 'K', 0xE9}, err: wantErr}
	r := &iso88591Reader{r: src}
	var gotBuf bytes.Buffer
	tmp := make([]byte, 2)
	var finalErr error
	for {
		n, rErr := r.Read(tmp)
		if n > 0 {
			gotBuf.Write(tmp[:n])
		}
		if rErr != nil {
			finalErr = rErr
			break
		}
	}
	if gotBuf.String() != "OKé" || finalErr != wantErr {
		t.Fatalf("iso88591Reader (n>0, err!=nil): got data=%q err=%v, want data=\"OKé\" err=%v", gotBuf.String(), finalErr, wantErr)
	}
	if src.reads.Load() != 1 {
		t.Fatalf("iso88591Reader re-called underlying Read after error (%d calls)", src.reads.Load())
	}
}
