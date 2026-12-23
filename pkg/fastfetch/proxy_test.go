package fastfetch

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"OPENFACE_PROXY", "OPENFACE_CATALOG_PROXY", "OPENFACE_WEBSEED_PROXY", "OPENFACE_P2P_PROXY", "OPENFACE_TRACKER_PROXY",
		"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy",
	} {
		t.Setenv(k, "")
	}
}

func TestResolveProxyConfigPrecedence(t *testing.T) {
	clearProxyEnv(t)

	// 1. All empty -> empty ProxyConfig (falls through to http.ProxyFromEnvironment).
	empty := ResolveProxyConfig("", "", "", "")
	if !empty.IsEmpty() {
		t.Fatalf("expected empty ProxyConfig, got %+v", empty)
	}
	if err := empty.Validate(); err != nil {
		t.Fatalf("empty ProxyConfig.Validate() failed: %v", err)
	}

	// 2. OPENFACE_PROXY sets all components.
	t.Setenv("OPENFACE_PROXY", "socks5h://127.0.0.1:9050")
	c := ResolveProxyConfig("", "", "", "")
	if c.Global != "socks5h://127.0.0.1:9050" || c.Catalog != c.Global || c.WebSeed != c.Global || c.P2P != c.Global {
		t.Fatalf("expected OPENFACE_PROXY to populate all fields, got %+v", c)
	}

	// 3. Component OPENFACE_*_PROXY overrides OPENFACE_PROXY.
	t.Setenv("OPENFACE_CATALOG_PROXY", "http://127.0.0.1:7890")
	t.Setenv("OPENFACE_WEBSEED_PROXY", "http://127.0.0.1:7891")
	t.Setenv("OPENFACE_P2P_PROXY", "socks5://127.0.0.1:1080")
	c = ResolveProxyConfig("", "", "", "")
	if c.Global != "socks5h://127.0.0.1:9050" ||
		c.Catalog != "http://127.0.0.1:7890" ||
		c.WebSeed != "http://127.0.0.1:7891" ||
		c.P2P != "socks5://127.0.0.1:1080" {
		t.Fatalf("unexpected component env precedence: %+v", c)
	}

	// 4. Global CLI flag overrides env vars, and component CLI flags override global CLI flag.
	c = ResolveProxyConfig("http://127.0.0.1:8888", "https://cat.example:8443", "", "socks5h://127.0.0.1:9150")
	if c.Global != "http://127.0.0.1:8888" ||
		c.Catalog != "https://cat.example:8443" ||
		c.WebSeed != "http://127.0.0.1:8888" ||
		c.P2P != "socks5h://127.0.0.1:9150" {
		t.Fatalf("unexpected flag precedence: %+v", c)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("valid ProxyConfig.Validate() failed: %v", err)
	}

	// 5. Tracker proxy resolution (Issue #50):
	//    flagTracker > flagP2P > flagGlobal > OPENFACE_TRACKER_PROXY > OPENFACE_P2P_PROXY > OPENFACE_PROXY
	clearProxyEnv(t)
	// Tracker-only env leaves P2P empty so peer connections stay direct.
	t.Setenv("OPENFACE_TRACKER_PROXY", "socks5h://127.0.0.1:1081")
	ct := ResolveProxyConfigWithTracker("", "", "", "", "")
	if ct.IsEmpty() {
		t.Fatalf("expected non-empty ProxyConfig when only Tracker is set: %+v", ct)
	}
	if ct.Tracker != "socks5h://127.0.0.1:1081" || ct.P2P != "" || ct.Global != "" || ct.Catalog != "" || ct.WebSeed != "" {
		t.Fatalf("expected tracker-only env to set only Tracker, got %+v", ct)
	}

	// Tracker env beats OPENFACE_P2P_PROXY and OPENFACE_PROXY; P2P falls back to OPENFACE_P2P_PROXY.
	t.Setenv("OPENFACE_PROXY", "http://127.0.0.1:7890")
	t.Setenv("OPENFACE_P2P_PROXY", "socks5h://127.0.0.1:1080")
	ct = ResolveProxyConfigWithTracker("", "", "", "", "")
	if ct.P2P != "socks5h://127.0.0.1:1080" || ct.Tracker != "socks5h://127.0.0.1:1081" {
		t.Fatalf("expected OPENFACE_TRACKER_PROXY to override OPENFACE_P2P_PROXY for trackers only, got %+v", ct)
	}

	// Flag --tracker-proxy overrides --p2p-proxy; without --tracker-proxy, Tracker inherits --p2p-proxy.
	ct = ResolveProxyConfigWithTracker("", "", "", "socks5h://127.0.0.1:9050", "")
	if ct.P2P != "socks5h://127.0.0.1:9050" || ct.Tracker != "socks5h://127.0.0.1:9050" {
		t.Fatalf("expected --p2p-proxy to drive both P2P and Tracker when --tracker-proxy unset, got %+v", ct)
	}
	ct = ResolveProxyConfigWithTracker("", "", "", "socks5h://127.0.0.1:9050", "socks5h://127.0.0.1:9051")
	if ct.P2P != "socks5h://127.0.0.1:9050" || ct.Tracker != "socks5h://127.0.0.1:9051" {
		t.Fatalf("expected --tracker-proxy to override --p2p-proxy for trackers only, got %+v", ct)
	}

	// Invalid tracker proxy must fail Validate with credentials redacted.
	badTr := ProxyConfig{Tracker: "ftp://truser:trsecret@127.0.0.1:21"}
	if err := badTr.Validate(); err == nil {
		t.Fatal("expected invalid tracker proxy to fail Validate")
	} else if strings.Contains(err.Error(), "truser") || strings.Contains(err.Error(), "trsecret") {
		t.Fatalf("SECURITY: invalid tracker proxy leaked credentials: %v", err)
	}
}

func TestValidateAndRedactProxyURL(t *testing.T) {
	validCases := []string{
		"http://127.0.0.1:7890",
		"HTTP://proxy.corp.local:3128",
		"https://proxy.example.com:8443",
		"socks5://127.0.0.1:1080",
		"socks5h://127.0.0.1:9050",
		"socks5h://[::1]:9050",
		"http://alice:s3cr3t@10.0.0.5:3128",
		"socks5h://user:pass@192.168.1.2:1080",
	}
	for _, raw := range validCases {
		u, err := ValidateProxyURL(raw)
		if err != nil {
			t.Errorf("ValidateProxyURL(%q) unexpected error: %v", raw, err)
			continue
		}
		if u.Scheme != strings.ToLower(u.Scheme) {
			t.Errorf("ValidateProxyURL(%q) did not normalize scheme: %q", raw, u.Scheme)
		}
	}

	invalidCases := []struct {
		raw       string
		secret    string
	}{
		{"", ""},
		{"   ", ""},
		{"ftp://alice:SECRET1@proxy.example:21", "SECRET1"},
		{"socks4://alice:SECRET2@127.0.0.1:1080", "SECRET2"},
		{"127.0.0.1:7890", ""},
		{"http://", ""},
		{"http://127.0.0.1:", ""},
		{"http://127.0.0.1:0", ""},
		{"http://127.0.0.1:70000", ""},
		{"http://alice:SECRET3@127.0.0.1:7890\r\nX-Inject: 1", "SECRET3"},
		{"socks5h://alice:SECRET4@127.0.0.1:9050\n", "SECRET4"},
		{"http://alice:SECRET5@169.254.169.254:80", "SECRET5"},
		{"http://0.0.0.0:8080", ""},
		{"http://0177.0.0.1:7890", ""},
		{"http://alice:SECRET6@127.0.0.1:7890?token=TOK", "SECRET6"},
		{"http://alice:SECRET7@127.0.0.1:7890#frag", "SECRET7"},
		{"http://[fe80::1%25eth0]:8080", ""},
	}
	for _, tc := range invalidCases {
		if _, err := ValidateProxyURL(tc.raw); err == nil {
			t.Errorf("ValidateProxyURL(%q) succeeded, want error", tc.raw)
		} else if tc.secret != "" && strings.Contains(err.Error(), tc.secret) {
			t.Errorf("SECURITY: ValidateProxyURL(%q) error leaked secret %q: %v", tc.raw, tc.secret, err)
		}
	}

	redactCases := []struct {
		raw       string
		want      string
		forbidden []string
	}{
		{"", "", nil},
		{"socks5h://127.0.0.1:9050", "socks5h://127.0.0.1:9050", nil},
		{"http://alice:TOPSECRET@127.0.0.1:7890", "http://***@127.0.0.1:7890", []string{"alice", "TOPSECRET"}},
		{"socks5h://onlyuser@127.0.0.1:9050", "socks5h://***@127.0.0.1:9050", []string{"onlyuser"}},
		{"socks5h://:onlypass@127.0.0.1:9050", "socks5h://***@127.0.0.1:9050", []string{"onlypass"}},
		{"http://alice:p@ss@127.0.0.1:7890?tok=TOK\r\n", "http://***@127.0.0.1:7890", []string{"alice", "p@ss", "TOK", "\r", "\n"}},
		{"https://bob:PW123@proxy.example:badport/p?k=v", "https://***@proxy.example:badport/p", []string{"bob", "PW123", "k=v"}},
	}
	for _, tc := range redactCases {
		got := RedactProxyURL(tc.raw)
		if got != tc.want {
			t.Errorf("RedactProxyURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		for _, sec := range tc.forbidden {
			if strings.Contains(got, sec) {
				t.Errorf("SECURITY: RedactProxyURL(%q) leaked %q in %q", tc.raw, sec, got)
			}
		}
	}
}

type socks5Observed struct {
	mu          sync.Mutex
	methods     []byte
	username    string
	password    string
	atyp        byte
	dstAddr     string
	dstPort     uint16
	authCount   int
	connects    int
}

func startMockSOCKS5Server(
	t *testing.T,
	requireAuth bool,
	wantUser, wantPass string,
	replyATYP byte,
	stallBeforeReply bool,
	onStream func(conn net.Conn, dstHost string, dstPort uint16),
) (addr string, obs *socks5Observed, closeFn func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock socks5: %v", err)
	}
	obs = &socks5Observed{}
	done := make(chan struct{})

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var hdr [2]byte
				if _, err := io.ReadFull(c, hdr[:]); err != nil || hdr[0] != 0x05 {
					return
				}
				methods := make([]byte, int(hdr[1]))
				if _, err := io.ReadFull(c, methods); err != nil {
					return
				}
				obs.mu.Lock()
				obs.methods = append([]byte(nil), methods...)
				obs.mu.Unlock()

				if stallBeforeReply {
					select {
					case <-done:
					case <-time.After(5 * time.Second):
					}
					return
				}

				if requireAuth {
					hasUserPass := false
					for _, m := range methods {
						if m == 0x02 {
							hasUserPass = true
						}
					}
					if !hasUserPass {
						_, _ = c.Write([]byte{0x05, 0xff})
						return
					}
					_, _ = c.Write([]byte{0x05, 0x02})

					var ah [2]byte
					if _, err := io.ReadFull(c, ah[:]); err != nil || ah[0] != 0x01 {
						return
					}
					uBuf := make([]byte, int(ah[1]))
					if _, err := io.ReadFull(c, uBuf); err != nil {
						return
					}
					var pLen [1]byte
					if _, err := io.ReadFull(c, pLen[:]); err != nil {
						return
					}
					pBuf := make([]byte, int(pLen[0]))
					if _, err := io.ReadFull(c, pBuf); err != nil {
						return
					}
					obs.mu.Lock()
					obs.authCount++
					obs.username = string(uBuf)
					obs.password = string(pBuf)
					obs.mu.Unlock()
					if string(uBuf) != wantUser || string(pBuf) != wantPass {
						_, _ = c.Write([]byte{0x01, 0x01})
						return
					}
					_, _ = c.Write([]byte{0x01, 0x00})
				} else {
					_, _ = c.Write([]byte{0x05, 0x00})
				}

				// Read CONNECT request.
				var reqHdr [4]byte
				if _, err := io.ReadFull(c, reqHdr[:]); err != nil || reqHdr[0] != 0x05 || reqHdr[1] != 0x01 {
					return
				}
				var dstHost string
				switch reqHdr[3] {
				case 0x01:
					var b [4]byte
					if _, err := io.ReadFull(c, b[:]); err != nil {
						return
					}
					dstHost = net.IP(b[:]).String()
				case 0x04:
					var b [16]byte
					if _, err := io.ReadFull(c, b[:]); err != nil {
						return
					}
					dstHost = net.IP(b[:]).String()
				case 0x03:
					var l [1]byte
					if _, err := io.ReadFull(c, l[:]); err != nil {
						return
					}
					dom := make([]byte, int(l[0]))
					if _, err := io.ReadFull(c, dom); err != nil {
						return
					}
					dstHost = string(dom)
				default:
					_, _ = c.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				var portBuf [2]byte
				if _, err := io.ReadFull(c, portBuf[:]); err != nil {
					return
				}
				dstPort := binary.BigEndian.Uint16(portBuf[:])

				obs.mu.Lock()
				obs.connects++
				obs.atyp = reqHdr[3]
				obs.dstAddr = dstHost
				obs.dstPort = dstPort
				obs.mu.Unlock()

				// Write CONNECT success reply with requested BND.ADDR type.
				switch replyATYP {
				case 0x03:
					dom := "bound.proxy.local"
					rep := append([]byte{0x05, 0x00, 0x00, 0x03, byte(len(dom))}, []byte(dom)...)
					rep = append(rep, 0x1f, 0x90)
					_, _ = c.Write(rep)
				case 0x04:
					rep := []byte{0x05, 0x00, 0x00, 0x04}
					rep = append(rep, net.IPv6loopback...)
					rep = append(rep, 0x1f, 0x90)
					_, _ = c.Write(rep)
				default:
					_, _ = c.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0x1f, 0x90})
				}

				if onStream != nil {
					onStream(c, dstHost, dstPort)
				}
			}(conn)
		}
	}()

	return ln.Addr().String(), obs, func() {
		close(done)
		_ = ln.Close()
	}
}

func TestSOCKS5DialerNoAuthAuthATYPAndCancel(t *testing.T) {
	// 1. No-auth SOCKS5h with .onion remote hostname resolution (ATYP=0x03) + domain reply draining.
	addr, obs, closeSrv := startMockSOCKS5Server(t, false, "", "", 0x03, false, func(c net.Conn, dstHost string, dstPort uint16) {
		_, _ = io.WriteString(c, "ONION_OK:"+dstHost)
	})
	defer closeSrv()

	u, err := url.Parse("socks5h://" + addr)
	if err != nil {
		t.Fatal(err)
	}
	dial, err := NewSOCKS5Dialer(u, 2*time.Second)
	if err != nil {
		t.Fatalf("NewSOCKS5Dialer: %v", err)
	}
	onionHost := "khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion"
	conn, err := dial(context.Background(), "tcp", net.JoinHostPort(onionHost, "80"))
	if err != nil {
		t.Fatalf("SOCKS5h dial .onion failed: %v", err)
	}
	body, err := io.ReadAll(conn)
	_ = conn.Close()
	if err != nil {
		t.Fatalf("read proxied stream: %v", err)
	}
	if string(body) != "ONION_OK:"+onionHost {
		t.Fatalf("unexpected proxied payload: %q", string(body))
	}
	obs.mu.Lock()
	if obs.atyp != 0x03 || obs.dstAddr != onionHost || obs.dstPort != 80 {
		obs.mu.Unlock()
		t.Fatalf("expected ATYP=0x03 dst=%s:80, got atyp=0x%02x dst=%s:%d", onionHost, obs.atyp, obs.dstAddr, obs.dstPort)
	}
	obs.mu.Unlock()

	// 2. IPv4 (ATYP=0x01) and IPv6 (ATYP=0x04) over socks5://.
	uPlain, _ := url.Parse("socks5://" + addr)
	dialPlain, err := NewSOCKS5Dialer(uPlain, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c4, err := dialPlain(context.Background(), "tcp", "93.184.216.34:443")
	if err != nil {
		t.Fatalf("SOCKS5 IPv4 dial failed: %v", err)
	}
	_, _ = io.ReadAll(c4)
	_ = c4.Close()
	obs.mu.Lock()
	if obs.atyp != 0x01 || obs.dstAddr != "93.184.216.34" || obs.dstPort != 443 {
		obs.mu.Unlock()
		t.Fatalf("expected IPv4 ATYP=0x01, got atyp=0x%02x dst=%s:%d", obs.atyp, obs.dstAddr, obs.dstPort)
	}
	obs.mu.Unlock()

	c6, err := dialPlain(context.Background(), "tcp", "[2606:4700:4700::1111]:443")
	if err != nil {
		t.Fatalf("SOCKS5 IPv6 dial failed: %v", err)
	}
	_, _ = io.ReadAll(c6)
	_ = c6.Close()
	obs.mu.Lock()
	if obs.atyp != 0x04 || obs.dstAddr != "2606:4700:4700::1111" || obs.dstPort != 443 {
		obs.mu.Unlock()
		t.Fatalf("expected IPv6 ATYP=0x04, got atyp=0x%02x dst=%s:%d", obs.atyp, obs.dstAddr, obs.dstPort)
	}
	obs.mu.Unlock()

	// Reject non-TCP network cleanly.
	if _, err := dialPlain(context.Background(), "udp", "93.184.216.34:6969"); err == nil {
		t.Fatal("expected UDP network to be rejected by SOCKS5 TCP dialer")
	}

	// 3. RFC 1929 username/password authentication (success + failure without credential leak).
	authAddr, authObs, closeAuth := startMockSOCKS5Server(t, true, "openface", "SUPER_SECRET_PASS", 0x04, false, func(c net.Conn, dstHost string, dstPort uint16) {
		_, _ = io.WriteString(c, "AUTH_OK")
	})
	defer closeAuth()

	uAuthOK, _ := url.Parse("socks5h://openface:SUPER_SECRET_PASS@" + authAddr)
	dialAuthOK, err := NewSOCKS5Dialer(uAuthOK, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := dialAuthOK(context.Background(), "tcp", "huggingface.co:443")
	if err != nil {
		t.Fatalf("SOCKS5 auth dial failed: %v", err)
	}
	authBody, _ := io.ReadAll(ca)
	_ = ca.Close()
	if string(authBody) != "AUTH_OK" {
		t.Fatalf("unexpected auth stream body: %q", string(authBody))
	}
	authObs.mu.Lock()
	if authObs.authCount != 1 || authObs.username != "openface" || authObs.password != "SUPER_SECRET_PASS" {
		authObs.mu.Unlock()
		t.Fatalf("unexpected auth observation: %+v", authObs)
	}
	authObs.mu.Unlock()

	uAuthBad, _ := url.Parse("socks5h://openface:WRONG_SECRET_999@" + authAddr)
	dialAuthBad, err := NewSOCKS5Dialer(uAuthBad, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dialAuthBad(context.Background(), "tcp", "huggingface.co:443"); err == nil {
		t.Fatal("expected wrong SOCKS5 password to fail")
	} else if strings.Contains(err.Error(), "WRONG_SECRET_999") {
		t.Fatalf("SECURITY: SOCKS5 auth failure leaked password in error: %v", err)
	}

	// 4. Context cancellation interrupts a stalled handshake promptly.
	stallAddr, _, closeStall := startMockSOCKS5Server(t, false, "", "", 0x01, true, nil)
	defer closeStall()

	uStall, _ := url.Parse("socks5h://" + stallAddr)
	dialStall, err := NewSOCKS5Dialer(uStall, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	_, err = dialStall(ctx, "tcp", "huggingface.co:443")
	if err == nil {
		t.Fatal("expected stalled SOCKS5 handshake to fail on context timeout")
	}
	if !errors.Is(err, context.DeadlineExceeded) && !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("expected deadline error, got: %v", err)
	}
	if time.Since(t0) > 2*time.Second {
		t.Fatalf("SOCKS5 handshake cancellation took too long: %v", time.Since(t0))
	}
}

func TestSafeTransportWithProxyAllowsLocalProxyAndBlocksDirectSSRF(t *testing.T) {
	clearProxyEnv(t)

	// Start a local loopback HTTP proxy on 127.0.0.1:<port> that responds to proxied public URLs.
	var proxyHits int
	var proxyMu sync.Mutex
	httpProxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyMu.Lock()
		proxyHits++
		proxyMu.Unlock()
		w.Header().Set("X-Via-Local-Proxy", "yes")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "PROXIED:"+r.Host+r.URL.Path)
	}))
	defer httpProxySrv.Close()

	// Start a separate private loopback target that must remain UNREACHABLE when allowExplicitLocal=false.
	privateTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "INTERNAL_SECRET")
	}))
	defer privateTarget.Close()

	// (a1) Explicit local loopback HTTP proxy works even with allowExplicitLocal=false!
	client, err := NewSafeHTTPClientWithProxy(5*time.Second, false, httpProxySrv.URL)
	if err != nil {
		t.Fatalf("NewSafeHTTPClientWithProxy: %v", err)
	}
	resp, err := client.Get("http://public-mirror.example/model.bin")
	if err != nil {
		t.Fatalf("GET via explicit loopback HTTP proxy failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "PROXIED:public-mirror.example/model.bin" {
		t.Fatalf("unexpected proxied response: status=%d body=%q", resp.StatusCode, string(body))
	}

	// (b1) With the SAME explicit proxy client (allowExplicitLocal=false), SSRF to 127.0.0.1 and
	// 169.254.169.254 MUST STILL BE BLOCKED!
	for _, ssrfURL := range []string{
		privateTarget.URL + "/secret",
		httpProxySrv.URL + "/admin",
		"http://169.254.169.254/latest/meta-data/",
	} {
		if r, err := client.Get(ssrfURL); err == nil {
			r.Body.Close()
			t.Fatalf("SECURITY: explicit proxy client (allowExplicitLocal=false) allowed SSRF to %s", ssrfURL)
		}
	}

	// (b2) Direct unproxied SSRF to 127.0.0.1 and 169.254.169.254 is blocked when proxyURL == "".
	directClient, err := NewSafeHTTPClientWithProxy(5*time.Second, false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, ssrfURL := range []string{
		privateTarget.URL + "/secret",
		"http://169.254.169.254/latest/meta-data/",
	} {
		if r, err := directClient.Get(ssrfURL); err == nil {
			r.Body.Close()
			t.Fatalf("SECURITY: direct client allowed SSRF to %s", ssrfURL)
		}
	}

	// (a2) Env HTTP_PROXY=http://127.0.0.1:<port> with proxyURL=="" connects cleanly for public hosts
	// while still blocking direct 127.0.0.1 / 169.254.169.254!
	t.Setenv("HTTP_PROXY", httpProxySrv.URL)
	envClient, err := NewSafeHTTPClientWithProxy(5*time.Second, false, "")
	if err != nil {
		t.Fatal(err)
	}
	resp2, err := envClient.Get("http://public-mirror.example/via-env")
	if err != nil {
		t.Fatalf("GET via env HTTP_PROXY failed: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if string(body2) != "PROXIED:public-mirror.example/via-env" {
		t.Fatalf("unexpected env-proxied response: %q", string(body2))
	}
	if r, err := envClient.Get(privateTarget.URL + "/secret"); err == nil {
		r.Body.Close()
		t.Fatal("SECURITY: env-proxy client allowed SSRF to loopback target")
	}
	if r, err := envClient.Get("http://169.254.169.254/latest/meta-data/"); err == nil {
		r.Body.Close()
		t.Fatal("SECURITY: env-proxy client allowed SSRF to 169.254.169.254")
	}

	// (c) Explicit socks5h:// transport sets Proxy=nil, routes HTTP over SOCKS5 with ATYP=0x03
	// (including .onion!), and blocks private/metadata targets when allowExplicitLocal=false.
	socksAddr, socksObs, closeSocks := startMockSOCKS5Server(t, false, "", "", 0x01, false, func(c net.Conn, dstHost string, dstPort uint16) {
		br := bufio.NewReader(c)
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		resp := "HTTP/1.1 200 OK\r\nContent-Length: 10\r\nConnection: close\r\n\r\nTOR_SERVED"
		_ = req
		_, _ = io.WriteString(c, resp)
	})
	defer closeSocks()

	socksTr, err := NewSafeTransportWithProxy(false, "socks5h://"+socksAddr)
	if err != nil {
		t.Fatalf("NewSafeTransportWithProxy(socks5h): %v", err)
	}
	if socksTr.Proxy != nil {
		t.Fatal("expected Proxy == nil for socks5h:// transport")
	}
	socksClient := &http.Client{Transport: socksTr, Timeout: 5 * time.Second, CheckRedirect: SafeCheckRedirect}
	resp3, err := socksClient.Get("http://openfacetest1234.onion/health")
	if err != nil {
		t.Fatalf("HTTP GET over socks5h:// to .onion failed: %v", err)
	}
	body3, _ := io.ReadAll(resp3.Body)
	resp3.Body.Close()
	if string(body3) != "TOR_SERVED" {
		t.Fatalf("unexpected socks5h HTTP body: %q", string(body3))
	}
	socksObs.mu.Lock()
	if socksObs.atyp != 0x03 || socksObs.dstAddr != "openfacetest1234.onion" {
		socksObs.mu.Unlock()
		t.Fatalf("expected ATYP=0x03 .onion, got atyp=0x%02x dst=%q", socksObs.atyp, socksObs.dstAddr)
	}
	socksObs.mu.Unlock()

	if r, err := socksClient.Get("http://127.0.0.1:6379/"); err == nil {
		r.Body.Close()
		t.Fatal("SECURITY: socks5h client (allowExplicitLocal=false) allowed 127.0.0.1")
	}
	if r, err := socksClient.Get("http://169.254.169.254/latest/meta-data/"); err == nil {
		r.Body.Close()
		t.Fatal("SECURITY: socks5h client allowed 169.254.169.254")
	}

	// (c2) ALL_PROXY=socks5h://127.0.0.1:<port> with proxyURL=="" routes .onion via env proxy cleanly.
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("ALL_PROXY", "socks5h://"+socksAddr)
	allProxyClient, err := NewSafeHTTPClientWithProxy(5*time.Second, false, "")
	if err != nil {
		t.Fatal(err)
	}
	resp4, err := allProxyClient.Get("http://envoniontest.onion/ping")
	if err != nil {
		t.Fatalf("GET via env ALL_PROXY=socks5h:// failed: %v", err)
	}
	body4, _ := io.ReadAll(resp4.Body)
	resp4.Body.Close()
	if string(body4) != "TOR_SERVED" {
		t.Fatalf("unexpected ALL_PROXY body: %q", string(body4))
	}

	// (d) NewSafeHTTPClientWithProxy blocks HTTPS-to-HTTP redirect downgrades.
	downgradeReq := httptest.NewRequest(http.MethodGet, "http://mirror.example/file", nil)
	origHTTPS := []*http.Request{httptest.NewRequest(http.MethodGet, "https://mirror.example/file", nil)}
	if err := client.CheckRedirect(downgradeReq, origHTTPS); err == nil {
		t.Fatal("SECURITY: NewSafeHTTPClientWithProxy failed to block HTTPS-to-HTTP downgrade")
	}
}

func TestDetectLocalTorProxy(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	// Closed port (bind and immediately close to get an unused loopback port).
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closedLn.Addr().String()
	_ = closedLn.Close()

	// Second port listening after first is closed.
	got := detectLocalTorProxy(context.Background(), []string{closedAddr, ln.Addr().String()}, 250*time.Millisecond)
	want := "socks5h://" + ln.Addr().String()
	if got != want {
		t.Fatalf("detectLocalTorProxy = %q, want %q", got, want)
	}

	// Neither port listening -> "".
	if none := detectLocalTorProxy(context.Background(), []string{closedAddr}, 250*time.Millisecond); none != "" {
		t.Fatalf("expected empty string when no port listens, got %q", none)
	}

	// Canceled context -> "".
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := detectLocalTorProxy(cctx, []string{ln.Addr().String()}, 250*time.Millisecond); got != "" {
		t.Fatalf("expected empty string on canceled context, got %q", got)
	}

	// Smoke-call public DetectLocalTorProxy (must return quickly either "" or valid socks5h:// URL).
	pubCtx, pubCancel := context.WithTimeout(context.Background(), time.Second)
	defer pubCancel()
	if res := DetectLocalTorProxy(pubCtx); res != "" && !strings.HasPrefix(res, "socks5h://127.0.0.1:") {
		t.Fatalf("unexpected DetectLocalTorProxy output: %q", res)
	}
}

func TestNewSafeTransportBlocksEnvProxySSRF(t *testing.T) {
	clearProxyEnv(t)

	var mu sync.Mutex
	var proxiedTargets []string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		proxiedTargets = append(proxiedTargets, r.Host+r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "PROXIED_OK:"+r.Host)
	}))
	defer proxySrv.Close()

	t.Setenv("HTTP_PROXY", proxySrv.URL)
	tr := NewSafeTransport(false, 4)
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 5 * time.Second, CheckRedirect: SafeCheckRedirect}

	// Public target succeeds via env proxy.
	resp, err := client.Get("http://public-model.example/weights.bin")
	if err != nil {
		t.Fatalf("NewSafeTransport public GET via env HTTP_PROXY failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "PROXIED_OK:public-model.example" {
		t.Fatalf("unexpected proxied body: %q", string(body))
	}

	// Metadata & RFC1918 targets MUST be refused BEFORE contacting the env proxy!
	for _, ssrfURL := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/admin",
		"http://192.168.1.1/status",
		"http://127.0.0.1:6379/",
	} {
		if r, gErr := client.Get(ssrfURL); gErr == nil {
			r.Body.Close()
			t.Fatalf("SECURITY: NewSafeTransport(false, 4) allowed env-proxy SSRF to %s", ssrfURL)
		}
	}

	mu.Lock()
	gotTargets := append([]string(nil), proxiedTargets...)
	mu.Unlock()
	if len(gotTargets) != 1 || gotTargets[0] != "public-model.example/weights.bin" {
		t.Fatalf("SECURITY: env proxy received blocked SSRF target(s): %v", gotTargets)
	}
}

func TestProxyFromEnvMalformedURLRedactsCredentials(t *testing.T) {
	clearProxyEnv(t)

	t.Setenv("HTTPS_PROXY", "http://alice:supersecret@127.0.0.1:badport")
	req := httptest.NewRequest(http.MethodGet, "https://huggingface.co/model/file.bin", nil)

	if _, err := proxyFromEnv(req); err == nil {
		t.Fatal("expected malformed HTTPS_PROXY to return error")
	} else if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), "alice") {
		t.Fatalf("SECURITY: proxyFromEnv leaked credentials in error: %v", err)
	}

	client := NewSafeClient(false, 4)
	if tr, ok := client.Transport.(*http.Transport); ok {
		defer tr.CloseIdleConnections()
	}
	if resp, err := client.Get("https://huggingface.co/model/file.bin"); err == nil {
		resp.Body.Close()
		t.Fatal("expected client.Get with malformed HTTPS_PROXY to fail")
	} else if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), "alice") {
		t.Fatalf("SECURITY: NewSafeClient error leaked HTTPS_PROXY credentials: %v", err)
	}
}

func TestProxyBlocksCloudMetadataAndInternalSuffixes(t *testing.T) {
	clearProxyEnv(t)

	var mu sync.Mutex
	var hits int
	httpProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer httpProxy.Close()

	socksAddr, _, closeSocks := startMockSOCKS5Server(t, false, "", "", 0x01, false, func(c net.Conn, dstHost string, dstPort uint16) {
		mu.Lock()
		hits++
		mu.Unlock()
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nOK")
	})
	defer closeSocks()

	clients := []struct {
		name               string
		allowExplicitLocal bool
		client             *http.Client
	}{}

	for _, allowLocal := range []bool{false, true} {
		cHTTP, err := NewSafeHTTPClientWithProxy(3*time.Second, allowLocal, httpProxy.URL)
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, struct {
			name               string
			allowExplicitLocal bool
			client             *http.Client
		}{"http-proxy", allowLocal, cHTTP})

		cSocks, err := NewSafeHTTPClientWithProxy(3*time.Second, allowLocal, "socks5h://"+socksAddr)
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, struct {
			name               string
			allowExplicitLocal bool
			client             *http.Client
		}{"socks5h-proxy", allowLocal, cSocks})
	}

	// GCP metadata hostnames MUST be unconditionally blocked even when allowExplicitLocal=true!
	alwaysBlockedURLs := []string{
		"http://metadata.google.internal/computeMetadata/v1/",
		"https://metadata.google.internal./computeMetadata/v1/",
		"http://sub.metadata.google.internal/computeMetadata/v1/",
		"https://metadata.goog/computeMetadata/v1/",
		"http://metadata.goog./computeMetadata/v1/",
	}
	for _, tc := range clients {
		for _, target := range alwaysBlockedURLs {
			if r, err := tc.client.Get(target); err == nil {
				r.Body.Close()
				t.Fatalf("SECURITY: %s (allowExplicitLocal=%v) allowed cloud metadata host %s", tc.name, tc.allowExplicitLocal, target)
			}
		}
	}

	// Private suffixes (.internal, .local, .home.arpa) MUST be blocked when allowExplicitLocal=false!
	privateSuffixURLs := []string{
		"https://service.internal/secret",
		"http://api.internal./v1",
		"http://nas.local/backup",
		"https://router.home.arpa/admin",
	}
	for _, tc := range clients {
		if tc.allowExplicitLocal {
			continue
		}
		for _, target := range privateSuffixURLs {
			if r, err := tc.client.Get(target); err == nil {
				r.Body.Close()
				t.Fatalf("SECURITY: %s (allowExplicitLocal=false) allowed private suffix target %s", tc.name, target)
			}
		}
	}

	// SafeCheckRedirect also unconditionally blocks metadata.google.internal and metadata.goog
	// even from local origins, and blocks .internal/.local/.home.arpa from public origins.
	localVia := []*http.Request{httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/start", nil)}
	publicVia := []*http.Request{httptest.NewRequest(http.MethodGet, "https://huggingface.co/start", nil)}
	for _, target := range alwaysBlockedURLs {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if err := SafeCheckRedirect(req, localVia); err == nil {
			t.Fatalf("SECURITY: SafeCheckRedirect from local origin allowed cloud metadata host %s", target)
		}
		if err := SafeCheckRedirect(req, publicVia); err == nil {
			t.Fatalf("SECURITY: SafeCheckRedirect from public origin allowed cloud metadata host %s", target)
		}
	}
	for _, target := range privateSuffixURLs {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if err := SafeCheckRedirect(req, publicVia); err == nil {
			t.Fatalf("SECURITY: SafeCheckRedirect from public origin allowed private suffix host %s", target)
		}
	}

	mu.Lock()
	gotHits := hits
	mu.Unlock()
	if gotHits != 0 {
		t.Fatalf("SECURITY: proxy received %d requests for blocked metadata/internal targets", gotHits)
	}
}

func TestEnvProxyDoesNotAllowDirectSSRFToProxyEndpoint(t *testing.T) {
	clearProxyEnv(t)

	// Start a loopback TLS server on 127.0.0.1:<port> simulating a local service running on the
	// same host:port configured in HTTP_PROXY.
	var mu sync.Mutex
	var directHits int
	localTLS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		directHits++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "LOCAL_SECRET")
	}))
	defer localTLS.Close()

	u, err := url.Parse(localTLS.URL)
	if err != nil {
		t.Fatal(err)
	}
	// Configure ONLY HTTP_PROXY pointing at 127.0.0.1:<port> (HTTPS_PROXY unset).
	t.Setenv("HTTP_PROXY", "http://"+u.Host)

	tr := NewSafeTransport(false, 4)
	defer tr.CloseIdleConnections()
	tr.TLSClientConfig = localTLS.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	client := &http.Client{Transport: tr, Timeout: 3 * time.Second, CheckRedirect: SafeCheckRedirect}

	// Unproxied https://127.0.0.1:<port> MUST BE BLOCKED even though HTTP_PROXY matches 127.0.0.1:<port>!
	if resp, gErr := client.Get("https://" + u.Host + "/admin"); gErr == nil {
		resp.Body.Close()
		t.Fatalf("SECURITY: HTTP_PROXY=http://%s allowed unproxied direct https://%s connection", u.Host, u.Host)
	}

	// Hostname env-proxy endpoint (e.g. HTTP_PROXY=http://proxy.corp.example:8080) MUST also be
	// blocked for a direct https://proxy.corp.example:8080 request when proxyFromEnv returns nil!
	t.Setenv("HTTP_PROXY", "http://proxy.corp.example:8080")
	reqDirectHost := httptest.NewRequest(http.MethodGet, "https://proxy.corp.example:8080/admin", nil)
	if pURL, pErr := tr.Proxy(reqDirectHost); pErr == nil {
		t.Fatalf("SECURITY: tr.Proxy allowed direct request to env-proxy host:port (returned pURL=%v)", pURL)
	}

	// SafeDialContextDirect(false) MUST refuse 127.0.0.1:<port> even when HTTP_PROXY/ALL_PROXY match it!
	t.Setenv("HTTP_PROXY", "http://"+u.Host)
	t.Setenv("ALL_PROXY", "socks5h://"+u.Host)
	directDial := SafeDialContextDirect(false)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if conn, dErr := directDial(ctx, "tcp", u.Host); dErr == nil {
		_ = conn.Close()
		t.Fatalf("SECURITY: SafeDialContextDirect(false) dialed loopback env-proxy endpoint %s", u.Host)
	} else if !strings.Contains(dErr.Error(), "fastfetch: blocked") {
		t.Fatalf("expected SafeDialContextDirect SSRF block error, got: %v", dErr)
	}

	mu.Lock()
	gotHits := directHits
	mu.Unlock()
	if gotHits != 0 {
		t.Fatalf("SECURITY: local TLS server received %d unauthorized direct connections", gotHits)
	}
}
