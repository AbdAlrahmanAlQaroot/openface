package fastfetch

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockSOCKS5UDPOpts struct {
	requireAuth  bool
	user         string
	pass         string
	rejectCode   byte // non-zero rejects UDP ASSOCIATE with this RFC 1928 REP code
	returnZeroIP bool // reply with BND.ADDR=0.0.0.0 (Clash/Mihomo/sing-box style)
	overrideIP   net.IP
}

type mockSOCKS5UDPServer struct {
	tcpLn        net.Listener
	udpRelay     net.PacketConn
	requireAuth  bool
	user         string
	pass         string
	rejectCode   byte
	returnZeroIP bool
	overrideIP   net.IP

	mu               sync.Mutex
	seenDestinations []string
	tcpConns         []net.Conn
}

func startMockSOCKS5UDPServer(t *testing.T, opts mockSOCKS5UDPOpts) *mockSOCKS5UDPServer {
	t.Helper()
	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock socks5 tcp: %v", err)
	}
	udpRelay, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		_ = tcpLn.Close()
		t.Fatalf("listen mock socks5 udp relay: %v", err)
	}
	srv := &mockSOCKS5UDPServer{
		tcpLn:        tcpLn,
		udpRelay:     udpRelay,
		requireAuth:  opts.requireAuth,
		user:         opts.user,
		pass:         opts.pass,
		rejectCode:   opts.rejectCode,
		returnZeroIP: opts.returnZeroIP,
		overrideIP:   opts.overrideIP,
	}
	t.Cleanup(func() {
		_ = srv.tcpLn.Close()
		_ = srv.udpRelay.Close()
		srv.CloseAllControlConns()
	})

	// TCP control plane.
	go func() {
		for {
			c, err := srv.tcpLn.Accept()
			if err != nil {
				return
			}
			srv.mu.Lock()
			srv.tcpConns = append(srv.tcpConns, c)
			srv.mu.Unlock()
			go srv.handleTCP(c)
		}
	}()

	// UDP relay plane: echoes payload back wrapped in RFC 1928 §7 header with "echo:" prefix.
	go func() {
		buf := make([]byte, 4096)
		for {
			n, clientAddr, err := srv.udpRelay.ReadFrom(buf)
			if err != nil {
				return
			}
			if n < 10 || buf[0] != 0 || buf[1] != 0 || buf[2] != 0 {
				continue
			}
			var dst string
			var hdrLen int
			switch buf[3] {
			case 0x01:
				ip := net.IP(buf[4:8]).String()
				port := binary.BigEndian.Uint16(buf[8:10])
				dst = net.JoinHostPort(ip, itoaPort(port))
				hdrLen = 10
			case 0x03:
				dlen := int(buf[4])
				hdrLen = 5 + dlen + 2
				if n < hdrLen {
					continue
				}
				host := string(buf[5 : 5+dlen])
				port := binary.BigEndian.Uint16(buf[5+dlen : hdrLen])
				dst = net.JoinHostPort(host, itoaPort(port))
			case 0x04:
				if n < 22 {
					continue
				}
				ip := net.IP(buf[4:20]).String()
				port := binary.BigEndian.Uint16(buf[20:22])
				dst = net.JoinHostPort(ip, itoaPort(port))
				hdrLen = 22
			default:
				continue
			}
			srv.mu.Lock()
			srv.seenDestinations = append(srv.seenDestinations, dst)
			srv.mu.Unlock()

			payload := append([]byte("echo:"), buf[hdrLen:n]...)
			reply := make([]byte, 0, hdrLen+len(payload))
			reply = append(reply, buf[:hdrLen]...)
			reply = append(reply, payload...)
			_, _ = srv.udpRelay.WriteTo(reply, clientAddr)
		}
	}()

	return srv
}

func itoaPort(p uint16) string {
	return (&net.UDPAddr{Port: int(p)}).String()[1:]
}

func (s *mockSOCKS5UDPServer) CloseAllControlConns() {
	s.mu.Lock()
	conns := append([]net.Conn(nil), s.tcpConns...)
	s.tcpConns = nil
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (s *mockSOCKS5UDPServer) handleTCP(c net.Conn) {
	defer c.Close()
	var gh [2]byte
	if _, err := io.ReadFull(c, gh[:]); err != nil || gh[0] != 0x05 {
		return
	}
	methods := make([]byte, int(gh[1]))
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	if s.requireAuth {
		if !bytes.Contains(methods, []byte{0x02}) {
			_, _ = c.Write([]byte{0x05, 0xff})
			return
		}
		_, _ = c.Write([]byte{0x05, 0x02})
		var verLen [2]byte
		if _, err := io.ReadFull(c, verLen[:]); err != nil || verLen[0] != 0x01 {
			return
		}
		ubuf := make([]byte, int(verLen[1]))
		if _, err := io.ReadFull(c, ubuf); err != nil {
			return
		}
		var plen [1]byte
		if _, err := io.ReadFull(c, plen[:]); err != nil {
			return
		}
		pbuf := make([]byte, int(plen[0]))
		if _, err := io.ReadFull(c, pbuf); err != nil {
			return
		}
		if string(ubuf) != s.user || string(pbuf) != s.pass {
			_, _ = c.Write([]byte{0x01, 0x01})
			return
		}
		_, _ = c.Write([]byte{0x01, 0x00})
	} else {
		_, _ = c.Write([]byte{0x05, 0x00})
	}

	var rh [4]byte
	if _, err := io.ReadFull(c, rh[:]); err != nil {
		return
	}
	var skip int
	switch rh[3] {
	case 0x01:
		skip = 6
	case 0x04:
		skip = 18
	case 0x03:
		var l [1]byte
		if _, err := io.ReadFull(c, l[:]); err != nil {
			return
		}
		skip = int(l[0]) + 2
	default:
		return
	}
	discard := make([]byte, skip)
	if _, err := io.ReadFull(c, discard); err != nil {
		return
	}

	if rh[1] != 0x03 {
		_, _ = c.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	if s.rejectCode != 0 {
		_, _ = c.Write([]byte{0x05, s.rejectCode, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}

	relayUDP := s.udpRelay.LocalAddr().(*net.UDPAddr)
	ip4 := relayUDP.IP.To4()
	if s.returnZeroIP {
		ip4 = net.IPv4zero.To4()
	}
	if s.overrideIP != nil {
		ip4 = s.overrideIP.To4()
	}
	resp := []byte{0x05, 0x00, 0x00, 0x01, ip4[0], ip4[1], ip4[2], ip4[3], 0, 0}
	binary.BigEndian.PutUint16(resp[8:10], uint16(relayUDP.Port))
	_, _ = c.Write(resp)

	// Hold control TCP connection open until client closes or test tears it down.
	var tmp [16]byte
	for {
		if _, err := c.Read(tmp[:]); err != nil {
			return
		}
	}
}

func TestSOCKS5UDPAssociateRoundTripAuthZeroIPAndSecurity(t *testing.T) {
	// 1. Authenticated SOCKS5 proxy returning BND.ADDR=0.0.0.0 (Clash/Mihomo/sing-box convention).
	srv := startMockSOCKS5UDPServer(t, mockSOCKS5UDPOpts{
		requireAuth:  true,
		user:         "alice",
		pass:         "s3cr3t",
		returnZeroIP: true,
	})

	u, err := url.Parse("socks5h://alice:s3cr3t@" + srv.tcpLn.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	assoc, err := NewSOCKS5UDPAssociator(u, 3*time.Second)
	if err != nil {
		t.Fatalf("NewSOCKS5UDPAssociator: %v", err)
	}
	spc, err := assoc(context.Background(), "udp4")
	if err != nil {
		t.Fatalf("associate failed: %v", err)
	}
	defer spc.Close()

	// Send IPv4 UDP datagram via net.PacketConn.WriteTo.
	dstIP := &net.UDPAddr{IP: net.ParseIP("93.184.216.34"), Port: 1337}
	n, err := spc.WriteTo([]byte("ping-v4"), dstIP)
	if err != nil || n != len("ping-v4") {
		t.Fatalf("WriteTo failed: n=%d err=%v", n, err)
	}

	// Inject a spoofed packet from a non-relay UDP socket and a fragmented packet from the relay:
	// ReadFrom must silently ignore both and return only our genuine echo reply!
	spoofSock, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer spoofSock.Close()
	spoofPkt := []byte{0, 0, 0, 1, 93, 184, 216, 34, 0x05, 0x39, 'e', 'v', 'i', 'l'}
	_, _ = spoofSock.WriteTo(spoofPkt, spc.LocalAddr())
	fragPkt := []byte{0, 0, 1, 1, 93, 184, 216, 34, 0x05, 0x39, 'f', 'r', 'a', 'g'}
	_, _ = srv.udpRelay.WriteTo(fragPkt, spc.LocalAddr())

	_ = spc.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 256)
	rn, from, err := spc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("ReadFrom IPv4 echo failed: %v", err)
	}
	if string(buf[:rn]) != "echo:ping-v4" || from.String() != "93.184.216.34:1337" {
		t.Fatalf("unexpected IPv4 reply: payload=%q from=%v", string(buf[:rn]), from)
	}

	// Send domain-addressed datagram via WriteToHostPort (ATYP=0x03, zero local DNS).
	if _, err := spc.WriteToHostPort([]byte("ping-dom"), "tracker.opentrackr.org", 1337); err != nil {
		t.Fatalf("WriteToHostPort failed: %v", err)
	}
	rn, from, err = spc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("ReadFrom domain echo failed: %v", err)
	}
	if string(buf[:rn]) != "echo:ping-dom" || from.String() != "tracker.opentrackr.org:1337" {
		t.Fatalf("unexpected domain reply: payload=%q from=%v", string(buf[:rn]), from)
	}

	// Closing the proxy TCP control connection immediately unblocks ReadFrom per RFC 1928 §7.
	readErrCh := make(chan error, 1)
	go func() {
		_ = spc.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, _, rerr := spc.ReadFrom(make([]byte, 64))
		readErrCh <- rerr
	}()
	time.Sleep(30 * time.Millisecond)
	srv.CloseAllControlConns()
	select {
	case rerr := <-readErrCh:
		if rerr == nil {
			t.Fatal("expected ReadFrom error when SOCKS5 TCP control connection drops")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ReadFrom did not unblock after SOCKS5 TCP control connection closed")
	}

	// 2. Proxy rejecting CMD=0x03 (REP=0x07, e.g. Tor) returns ErrSOCKS5UDPUnsupported without leaking credentials.
	torLike := startMockSOCKS5UDPServer(t, mockSOCKS5UDPOpts{rejectCode: 0x07})
	torURL, _ := url.Parse("socks5h://toruser:SUPERSECRET@" + torLike.tcpLn.Addr().String())
	torAssoc, err := NewSOCKS5UDPAssociator(torURL, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := torAssoc(context.Background(), "udp"); !errors.Is(err, ErrSOCKS5UDPUnsupported) {
		t.Fatalf("expected ErrSOCKS5UDPUnsupported for REP=0x07, got %v", err)
	} else if strings.Contains(err.Error(), "SUPERSECRET") {
		t.Fatalf("SECURITY: proxy credential leaked in UDP ASSOCIATE error: %v", err)
	}

	// 3. Proxy returning cloud metadata relay IP (169.254.169.254) is rejected (SSRF guard).
	evilRelay := startMockSOCKS5UDPServer(t, mockSOCKS5UDPOpts{overrideIP: net.ParseIP("169.254.169.254")})
	evilURL, _ := url.Parse("socks5://" + evilRelay.tcpLn.Addr().String())
	evilAssoc, err := NewSOCKS5UDPAssociator(evilURL, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := evilAssoc(context.Background(), "udp"); err == nil {
		t.Fatal("SECURITY: SOCKS5 UDP ASSOCIATE accepted cloud metadata relay IP 169.254.169.254")
	}

	// 4. HTTP proxy scheme rejected cleanly with ErrSOCKS5UDPUnsupported.
	httpURL, _ := url.Parse("http://127.0.0.1:7890")
	if _, err := NewSOCKS5UDPAssociator(httpURL, time.Second); !errors.Is(err, ErrSOCKS5UDPUnsupported) {
		t.Fatalf("expected ErrSOCKS5UDPUnsupported for http:// proxy, got %v", err)
	}
}
