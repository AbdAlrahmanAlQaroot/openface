package mirror

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/dht/v2"

	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/syndicate"
)

func TestStaticSnapshotURLsAndEnv(t *testing.T) {
	t.Setenv("OPENFACE_STATIC_SNAPSHOT_URLS", "https://ipfs.example/catalog.jsonl.gz, invalid-url, https://raw.githubusercontent.com/openface-ai/catalog-mirror/main/catalog.jsonl.gz")

	urls := StaticSnapshotURLs("https://custom.git.example/catalog.jsonl.gz")
	if len(urls) < 4 {
		t.Fatalf("expected custom + env + defaults, got %v", urls)
	}
	if urls[0] != "https://custom.git.example/catalog.jsonl.gz" {
		t.Fatalf("expected extraCSV URL first, got %v", urls)
	}
	if urls[1] != "https://ipfs.example/catalog.jsonl.gz" {
		t.Fatalf("expected env URL second, got %v", urls)
	}
	// Verify deduplication of default GitHub URL.
	countGH := 0
	for _, u := range urls {
		if u == DefaultStaticSnapshotURLs[0] {
			countGH++
		}
	}
	if countGH != 1 {
		t.Fatalf("expected deduplicated default GitHub URL, got count=%d in %v", countGH, urls)
	}
}

func TestDiscoverDNSMirrorsCacheAndSecurity(t *testing.T) {
	ClearDNSMirrorCache()
	t.Cleanup(ClearDNSMirrorCache)

	pub, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	catHash := strings.Repeat("a", 64)
	txts, err := syndicate.FormatDNSTXTRecords(syndicate.DNSBootstrapRecord{
		WitnessFingerprints: []string{pubHex},
		Mirrors:             []string{"https://dns-mirror-1.example", "https://dns-mirror-2.example"},
		CatalogInfoHashV2:   catHash,
		CatalogDHTPubKey:    pubHex,
		UpdatedAt:           time.Now().UTC().Unix(),
	})
	if err != nil {
		t.Fatalf("FormatDNSTXTRecords: %v", err)
	}

	var calls atomic.Int32
	fakeNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	origNow := dnsMirrorNow
	dnsMirrorNow = func() time.Time { return fakeNow }
	t.Cleanup(func() { dnsMirrorNow = origNow })

	opts := syndicate.DNSLookupOptions{
		LookupTXTFn: func(_ context.Context, name string) ([]string, error) {
			calls.Add(1)
			if name != "_openface.dns-cache.example" {
				return nil, fmt.Errorf("unexpected qname %q", name)
			}
			return txts, nil
		},
	}

	// 1. Cold lookup populates 10m cache.
	mirrors1, rec1, err := DiscoverDNSMirrors(context.Background(), "dns-cache.example", opts)
	if err != nil {
		t.Fatalf("DiscoverDNSMirrors #1 failed: %v", err)
	}
	if len(mirrors1) != 2 || rec1 == nil || rec1.CatalogInfoHashV2 != catHash || rec1.CatalogDHTPubKey != pubHex {
		t.Fatalf("unexpected DNS discovery result: mirrors=%v rec=%+v", mirrors1, rec1)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 DNS lookup, got %d", calls.Load())
	}

	// 2. Within 10m -> must hit cache with zero additional lookups.
	fakeNow = fakeNow.Add(9 * time.Minute)
	mirrors2, _, err := DiscoverDNSMirrors(context.Background(), "dns-cache.example", opts)
	if err != nil || len(mirrors2) != 2 || calls.Load() != 1 {
		t.Fatalf("expected cache hit within 10m: mirrors=%v calls=%d err=%v", mirrors2, calls.Load(), err)
	}

	// 3. Past 10m -> cache expires and refreshes.
	fakeNow = fakeNow.Add(2 * time.Minute)
	_, _, err = DiscoverDNSMirrors(context.Background(), "dns-cache.example", opts)
	if err != nil || calls.Load() != 2 {
		t.Fatalf("expected cache refresh after 10m: calls=%d err=%v", calls.Load(), err)
	}

	// 4. Outbound disabled / .onion domain MUST fail closed (never returning cached data).
	if _, _, err := DiscoverDNSMirrors(context.Background(), "dns-cache.example", syndicate.DNSLookupOptions{DisableOutbound: true}); !errors.Is(err, syndicate.ErrOutboundDisabled) {
		t.Fatalf("SECURITY: expected ErrOutboundDisabled when DisableOutbound=true, got %v", err)
	}
	if _, _, err := DiscoverDNSMirrors(context.Background(), manifest.DefaultTorOnionHost, opts); !errors.Is(err, syndicate.ErrOutboundDisabled) {
		t.Fatalf("SECURITY: expected ErrOutboundDisabled for .onion domain, got %v", err)
	}
}

func TestFetchSnapshotWithCascadeNeverLeaksOnCustomOrOnionPrimary(t *testing.T) {
	ClearDNSMirrorCache()
	t.Cleanup(ClearDNSMirrorCache)

	for _, primary := range []string{
		"http://127.0.0.1:8080",
		"https://private-mirror.internal",
		DefaultTorOnionURL,
	} {
		t.Run(primary, func(t *testing.T) {
			var dnsCalled, staticCalled, dhtCalled, nostrCalled, torCalled atomic.Bool

			client := &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return nil, errors.New("primary down")
				}),
			}
			staticClient := &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					staticCalled.Store(true)
					return makeResp(http.StatusOK, "leaked-static"), nil
				}),
			}

			_, err := FetchSnapshotWithCascade(context.Background(), SnapshotCascadeOptions{
				PrimaryAPI:    primary,
				EnableCascade: true, // MUST STILL BE BLOCKED without ForceCascade!
				Client:        client,
				StaticClient:  staticClient,
				DNSLookupOptions: syndicate.DNSLookupOptions{
					LookupTXTFn: func(context.Context, string) ([]string, error) {
						dnsCalled.Store(true)
						return nil, errors.New("should not run")
					},
				},
				StaticSnapshotURLs: []string{"https://git.example/catalog.jsonl.gz"},
				DHTSnapshotFn: func(context.Context) ([]byte, string, error) {
					dhtCalled.Store(true)
					return []byte("leaked-dht"), "dht://test", nil
				},
				NostrSnapshotFn: func(context.Context) ([]byte, string, error) {
					nostrCalled.Store(true)
					return []byte("leaked-nostr"), "nostr://test", nil
				},
				DetectTorFn: func(context.Context) string {
					torCalled.Store(true)
					return "socks5h://127.0.0.1:9050"
				},
			})
			if err == nil {
				t.Fatalf("expected error when custom/onion primary %q fails without ForceCascade", primary)
			}
			if dnsCalled.Load() || staticCalled.Load() || dhtCalled.Load() || nostrCalled.Load() || torCalled.Load() {
				t.Fatalf("SECURITY: custom/onion primary %q leaked to extended tiers (dns=%v static=%v dht=%v nostr=%v tor=%v)",
					primary, dnsCalled.Load(), staticCalled.Load(), dhtCalled.Load(), nostrCalled.Load(), torCalled.Load())
			}
		})
	}
}

func TestFetchSnapshotWithCascadeTiers2Through5(t *testing.T) {
	ClearDNSMirrorCache()
	t.Cleanup(ClearDNSMirrorCache)

	pub, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	txts, err := syndicate.FormatDNSTXTRecords(syndicate.DNSBootstrapRecord{
		WitnessFingerprints: []string{hex.EncodeToString(pub)},
		Mirrors:             []string{"https://rescued-dns.example"},
	})
	if err != nil {
		t.Fatal(err)
	}

	var gzPayload bytes.Buffer
	gw := gzip.NewWriter(&gzPayload)
	_, _ = gw.Write([]byte(`{"manifest":{"repo_id":"org/static"}}` + "\n"))
	_ = gw.Close()

	// Tier 2: DNS TXT mirror rescues failed Tier 1.
	t.Run("Tier2_DNSTXT", func(t *testing.T) {
		ClearDNSMirrorCache()
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "rescued-dns.example" {
					resp := makeResp(http.StatusOK, "tier2-body")
					resp.Header.Set("ETag", `"etag-t2"`)
					return resp, nil
				}
				return makeResp(http.StatusUnavailableForLegalReasons, "blocked"), nil
			}),
		}
		res, err := FetchSnapshotWithCascade(context.Background(), SnapshotCascadeOptions{
			PrimaryAPI:   "https://down.test",
			ForceCascade: true,
			Client:       client,
			DNSDomain:    "openface.co",
			DNSLookupOptions: syndicate.DNSLookupOptions{
				LookupTXTFn: func(context.Context, string) ([]string, error) { return txts, nil },
			},
			DetectTorFn: func(context.Context) string { return "" },
		})
		if err != nil {
			t.Fatalf("Tier 2 cascade failed: %v", err)
		}
		if res.Tier != TierDNSTXT || res.SourceURL != "https://rescued-dns.example" || string(res.Body) != "tier2-body" || res.ETag != `"etag-t2"` {
			t.Fatalf("unexpected Tier 2 result: %+v", res)
		}
	})

	// Tier 3: Static Git mirror (.jsonl.gz) rescues failed Tier 1 + Tier 2.
	t.Run("Tier3_StaticGitMirror", func(t *testing.T) {
		ClearDNSMirrorCache()
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() == "https://codeberg.mock/catalog.jsonl.gz" {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(bytes.NewReader(gzPayload.Bytes())),
					}, nil
				}
				return nil, errors.New("connection reset")
			}),
		}
		res, err := FetchSnapshotWithCascade(context.Background(), SnapshotCascadeOptions{
			PrimaryAPI:   "https://down.test",
			ForceCascade: true,
			Client:       client,
			DNSLookupOptions: syndicate.DNSLookupOptions{
				LookupTXTFn: func(context.Context, string) ([]string, error) { return nil, errors.New("dns blocked") },
			},
			StaticSnapshotURLs: []string{
				"https://github.mock/catalog.jsonl.gz",
				"https://codeberg.mock/catalog.jsonl.gz",
			},
			DetectTorFn: func(context.Context) string { return "" },
		})
		if err != nil {
			t.Fatalf("Tier 3 cascade failed: %v", err)
		}
		if res.Tier != TierStaticGitMirror || !res.Gzipped || res.SourceURL != "https://codeberg.mock/catalog.jsonl.gz" {
			t.Fatalf("unexpected Tier 3 result: %+v", res)
		}
	})

	// Tier 4: BEP-44 DHT callback rescues failed Tier 1-3.
	t.Run("Tier4_BEP44DHT", func(t *testing.T) {
		ClearDNSMirrorCache()
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return nil, errors.New("all clearnet http blocked")
			}),
		}
		res, err := FetchSnapshotWithCascade(context.Background(), SnapshotCascadeOptions{
			PrimaryAPI:   "https://down.test",
			ForceCascade: true,
			Client:       client,
			DNSLookupOptions: syndicate.DNSLookupOptions{
				LookupTXTFn: func(context.Context, string) ([]string, error) { return nil, errors.New("dns blocked") },
			},
			StaticSnapshotURLs: []string{"https://static.mock/catalog.jsonl.gz"},
			DHTSnapshotFn: func(context.Context) ([]byte, string, error) {
				return gzPayload.Bytes(), "dht://openface:catalog:latest", nil
			},
			DetectTorFn: func(context.Context) string { return "" },
		})
		if err != nil {
			t.Fatalf("Tier 4 cascade failed: %v", err)
		}
		if res.Tier != TierBEP44DHTTorrent || !res.Gzipped || res.SourceURL != "dht://openface:catalog:latest" {
			t.Fatalf("unexpected Tier 4 result: %+v", res)
		}
	})

	// Tier 5: Nostr NIP-35 callback rescues failed Tier 1-4.
	t.Run("Tier5_NostrNIP35", func(t *testing.T) {
		ClearDNSMirrorCache()
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return nil, errors.New("all clearnet http blocked")
			}),
		}
		res, err := FetchSnapshotWithCascade(context.Background(), SnapshotCascadeOptions{
			PrimaryAPI:   "https://down.test",
			ForceCascade: true,
			Client:       client,
			DNSLookupOptions: syndicate.DNSLookupOptions{
				LookupTXTFn: func(context.Context, string) ([]string, error) { return nil, errors.New("dns blocked") },
			},
			StaticSnapshotURLs: []string{"https://static.mock/catalog.jsonl.gz"},
			DHTSnapshotFn: func(context.Context) ([]byte, string, error) {
				return nil, "", errors.New("udp blocked")
			},
			NostrSnapshotFn: func(context.Context) ([]byte, string, error) {
				return []byte("nostr-snapshot"), "wss://relay.example", nil
			},
			DetectTorFn: func(context.Context) string { return "" },
		})
		if err != nil {
			t.Fatalf("Tier 5 cascade failed: %v", err)
		}
		if res.Tier != TierNostrNIP35 || res.Gzipped || res.SourceURL != "wss://relay.example" || string(res.Body) != "nostr-snapshot" {
			t.Fatalf("unexpected Tier 5 result: %+v", res)
		}
	})
}

func TestTier6TorOnionSOCKS5hTransportAndRedirectGuard(t *testing.T) {
	ClearDNSMirrorCache()
	t.Cleanup(ClearDNSMirrorCache)

	// Start a minimal in-process SOCKS5 server on loopback that verifies the client sends
	// ATYP=0x03 (domain name, NOT locally resolved IP) for the .onion host, then serves an
	// HTTP/1.1 snapshot response directly over that tunnel!
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock socks5: %v", err)
	}
	defer ln.Close()

	var seenATYP atomic.Int32
	var seenHost atomic.Value
	var seenPath atomic.Value

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))

				// 1. SOCKS5 greeting: VER=5, NMETHODS, METHODS...
				hdr := make([]byte, 2)
				if _, err := io.ReadFull(c, hdr); err != nil || hdr[0] != 0x05 {
					return
				}
				methods := make([]byte, hdr[1])
				if _, err := io.ReadFull(c, methods); err != nil {
					return
				}
				// Reply: VER=5, METHOD=0x00 (no auth).
				if _, err := c.Write([]byte{0x05, 0x00}); err != nil {
					return
				}

				// 2. SOCKS5 CONNECT request: VER=5, CMD=1, RSV=0, ATYP, DST.ADDR, DST.PORT
				reqHdr := make([]byte, 4)
				if _, err := io.ReadFull(c, reqHdr); err != nil || reqHdr[0] != 0x05 || reqHdr[1] != 0x01 {
					return
				}
				seenATYP.Store(int32(reqHdr[3]))
				if reqHdr[3] != 0x03 { // MUST be domain name (socks5h remote DNS)!
					_, _ = c.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				var nameLen [1]byte
				if _, err := io.ReadFull(c, nameLen[:]); err != nil {
					return
				}
				hostBuf := make([]byte, nameLen[0])
				if _, err := io.ReadFull(c, hostBuf); err != nil {
					return
				}
				var portBuf [2]byte
				if _, err := io.ReadFull(c, portBuf[:]); err != nil {
					return
				}
				_ = binary.BigEndian.Uint16(portBuf[:])
				seenHost.Store(string(hostBuf))

				// Reply: SOCKS5 success (0x00) with dummy bound addr 127.0.0.1:0.
				if _, err := c.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0}); err != nil {
					return
				}

				// 3. Read tunneled HTTP request and respond with snapshot body.
				br := bufio.NewReader(c)
				httpReq, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				seenPath.Store(httpReq.URL.Path)
				body := "onion-rescued-snapshot\n"
				fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Type: application/x-ndjson\r\nETag: \"onion-v1\"\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
			}(conn)
		}
	}()

	downClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, errors.New("clearnet completely blocked")
		}),
	}

	res, err := FetchSnapshotWithCascade(context.Background(), SnapshotCascadeOptions{
		PrimaryAPI:   "https://down.test",
		ForceCascade: true,
		Client:       downClient,
		DNSLookupOptions: syndicate.DNSLookupOptions{
			LookupTXTFn: func(context.Context, string) ([]string, error) { return nil, errors.New("dns blocked") },
		},
		StaticSnapshotURLs: []string{"https://static.mock/catalog.jsonl.gz"},
		TorProxyAddr:       ln.Addr().String(),
	})
	if err != nil {
		t.Fatalf("Tier 6 Tor SOCKS5h failover failed: %v", err)
	}
	if res.Tier != TierTorOnion || res.SourceURL != DefaultTorOnionURL || string(res.Body) != "onion-rescued-snapshot\n" {
		t.Fatalf("unexpected Tier 6 result: %+v", res)
	}
	if seenATYP.Load() != 0x03 {
		t.Fatalf("SECURITY: expected SOCKS5 ATYP=0x03 (remote DNS via socks5h), got %d", seenATYP.Load())
	}
	if gotHost, _ := seenHost.Load().(string); gotHost != manifest.DefaultTorOnionHost {
		t.Fatalf("expected SOCKS5 target host %q, got %q", manifest.DefaultTorOnionHost, gotHost)
	}
	if gotPath, _ := seenPath.Load().(string); gotPath != catalogSnapshotAPIPath {
		t.Fatalf("expected tunneled path %q, got %q", catalogSnapshotAPIPath, gotPath)
	}

	// Verify Tor client CheckRedirect blocks clearnet redirects.
	torClient, err := NewTorSOCKS5Client(ln.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatalf("NewTorSOCKS5Client: %v", err)
	}
	clearnetReq := &http.Request{URL: &url.URL{Scheme: "https", Host: "evil.clearnet.example", Path: "/"}}
	if err := torClient.CheckRedirect(clearnetReq, []*http.Request{{URL: &url.URL{Scheme: "http", Host: manifest.DefaultTorOnionHost}}}); err == nil {
		t.Fatal("SECURITY: Tor SOCKS5 client must block redirects to clearnet hosts")
	}
}

type memDHTPacket struct {
	data []byte
	from net.Addr
}

type memDHTConn struct {
	addr   *net.UDPAddr
	inbox  chan memDHTPacket
	bus    map[string]*memDHTConn
	mu     *sync.RWMutex
	closed chan struct{}
	once   sync.Once
}

func newMemDHTBus(ports ...int) []*memDHTConn {
	mu := &sync.RWMutex{}
	bus := make(map[string]*memDHTConn, len(ports))
	conns := make([]*memDHTConn, 0, len(ports))
	for _, p := range ports {
		addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: p}
		c := &memDHTConn{
			addr:   addr,
			inbox:  make(chan memDHTPacket, 256),
			bus:    bus,
			mu:     mu,
			closed: make(chan struct{}),
		}
		bus[addr.String()] = c
		conns = append(conns, c)
	}
	return conns
}

func (c *memDHTConn) ReadFrom(p []byte) (int, net.Addr, error) {
	select {
	case <-c.closed:
		return 0, nil, net.ErrClosed
	case pkt := <-c.inbox:
		return copy(p, pkt.data), pkt.from, nil
	}
}

func (c *memDHTConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	default:
	}
	c.mu.RLock()
	dst, ok := c.bus[addr.String()]
	c.mu.RUnlock()
	if !ok {
		return len(p), nil
	}
	cp := append([]byte(nil), p...)
	select {
	case dst.inbox <- memDHTPacket{data: cp, from: c.addr}:
	default:
	}
	return len(p), nil
}

func (c *memDHTConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *memDHTConn) LocalAddr() net.Addr                { return c.addr }
func (c *memDHTConn) SetDeadline(time.Time) error      { return nil }
func (c *memDHTConn) SetReadDeadline(time.Time) error  { return nil }
func (c *memDHTConn) SetWriteDeadline(time.Time) error { return nil }

func TestResolveCatalogDHTPointerLocalInProcessDHT(t *testing.T) {
	// Reject invalid/small-order keys before starting any DHT socket.
	if _, _, err := ResolveCatalogDHTPointer(context.Background(), []string{"01" + strings.Repeat("00", 31)}); err == nil {
		t.Fatal("SECURITY: ResolveCatalogDHTPointer must reject small-order Ed25519 key")
	}

	// Spin up an isolated 2-node in-memory KRPC/BEP-44 DHT cluster (zero external network traffic).
	conns := newMemDHTBus(29101, 29102)
	cfgA := dht.NewDefaultServerConfig()
	cfgA.Conn = conns[0]
	cfgA.NoSecurity = true
	cfgA.StartingNodes = func() ([]dht.Addr, error) { return nil, nil }
	nodeA, err := dht.NewServer(cfgA)
	if err != nil {
		t.Fatalf("NewServer nodeA: %v", err)
	}
	defer nodeA.Close()

	cfgB := dht.NewDefaultServerConfig()
	cfgB.Conn = conns[1]
	cfgB.NoSecurity = true
	cfgB.StartingNodes = func() ([]dht.Addr, error) {
		return []dht.Addr{dht.NewAddr(conns[0].LocalAddr())}, nil
	}
	nodeB, err := dht.NewServer(cfgB)
	if err != nil {
		t.Fatalf("NewServer nodeB: %v", err)
	}
	defer nodeB.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = nodeB.BootstrapContext(ctx)

	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	ih1 := strings.Repeat("c", 40)
	ih2 := strings.Repeat("d", 64)
	now := time.Now().UTC().Truncate(time.Second)
	rec, err := syndicate.SignCatalogDHTRecord(ih1, ih2, 42, 123456, priv, now.Unix(), now)
	if err != nil {
		t.Fatalf("SignCatalogDHTRecord: %v", err)
	}

	if _, err := dhtkeep.PutRecord(ctx, nodeB, rec); err != nil {
		t.Fatalf("PutRecord: %v", err)
	}

	payload, gotRec, err := resolveCatalogDHTPointerWithServer(ctx, nodeB, map[string]bool{pubHex: true})
	if err != nil {
		t.Fatalf("resolveCatalogDHTPointerWithServer failed: %v", err)
	}
	if payload.InfoHashV2 != ih2 || payload.EntryCount != 42 || gotRec.Seq != rec.Seq {
		t.Fatalf("unexpected resolved catalog DHT pointer: payload=%+v rec=%+v", payload, gotRec)
	}
}

func TestCaptivePortal200FailoverWithinTier1AndTier2(t *testing.T) {
	ClearDNSMirrorCache()
	t.Cleanup(ClearDNSMirrorCache)

	// 1. Tier 1: Mirror 0 returns captive-portal HTTP 200 HTML -> ValidateBodyFn rejects ->
	//    must automatically fail over to Mirror 1 in Tier 1!
	var seenHosts []string
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenHosts = append(seenHosts, r.URL.Host)
			switch r.URL.Host {
			case "mirror0.example":
				return makeResp(http.StatusOK, "<html>captive portal login</html>"), nil
			case "mirror1.example":
				return makeResp(http.StatusOK, "VALID-CATALOG-JSONL\n"), nil
			default:
				return nil, errors.New("unexpected host " + r.URL.Host)
			}
		}),
	}

	res, err := FetchSnapshotWithCascade(context.Background(), SnapshotCascadeOptions{
		PrimaryAPI:     "https://mirror0.example",
		ExtraMirrors:   []string{"https://mirror1.example"},
		Client:         client,
		DisableZeroDNS: true,
		ValidateBodyFn: func(body []byte, src string) error {
			if !strings.HasPrefix(string(body), "VALID-") {
				return fmt.Errorf("rejected captive portal from %s", src)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("expected Tier 1 captive-portal failover to succeed, got err=%v", err)
	}
	if res.Tier != TierHTTPSMirror || res.SourceURL != "https://mirror1.example" || string(res.Body) != "VALID-CATALOG-JSONL\n" {
		t.Fatalf("unexpected Tier 1 failover result: %+v", res)
	}
	if len(seenHosts) != 2 || seenHosts[0] != "mirror0.example" || seenHosts[1] != "mirror1.example" {
		t.Fatalf("expected mirror0 then mirror1 to be attempted, got %v", seenHosts)
	}

	// 2. Tier 2: DNS mirror 0 returns captive-portal HTTP 200 HTML -> falls through to DNS mirror 1!
	pub, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	txts, err := syndicate.FormatDNSTXTRecords(syndicate.DNSBootstrapRecord{
		WitnessFingerprints: []string{hex.EncodeToString(pub)},
		Mirrors:             []string{"https://dns0.example", "https://dns1.example"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t2Client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "dns0.example":
				return makeResp(http.StatusOK, "<html>wifi portal</html>"), nil
			case "dns1.example":
				return makeResp(http.StatusOK, "VALID-DNS1-JSONL\n"), nil
			default:
				return nil, errors.New("tier1 down")
			}
		}),
	}
	res2, err := FetchSnapshotWithCascade(context.Background(), SnapshotCascadeOptions{
		PrimaryAPI:   "https://down.example",
		ForceCascade: true,
		Client:       t2Client,
		DNSDomain:    "openface.co",
		DNSLookupOptions: syndicate.DNSLookupOptions{
			LookupTXTFn: func(context.Context, string) ([]string, error) { return txts, nil },
		},
		ValidateBodyFn: func(body []byte, src string) error {
			if !strings.HasPrefix(string(body), "VALID-") {
				return fmt.Errorf("rejected captive portal from %s", src)
			}
			return nil
		},
		DetectTorFn: func(context.Context) string { return "" },
	})
	if err != nil {
		t.Fatalf("expected Tier 2 captive-portal failover to succeed, got err=%v", err)
	}
	if res2.Tier != TierDNSTXT || res2.SourceURL != "https://dns1.example" {
		t.Fatalf("unexpected Tier 2 failover result: %+v", res2)
	}
}

func TestTier3AlwaysReusesCallerClientAndEnforcesHTTPS(t *testing.T) {
	ClearDNSMirrorCache()
	t.Cleanup(ClearDNSMirrorCache)

	var seenStatic []string
	callerClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "catalog.jsonl.gz") {
				seenStatic = append(seenStatic, r.URL.String())
				if r.URL.String() == "https://static-proxy.example/catalog.jsonl.gz" {
					return makeResp(http.StatusOK, "proxied-static-body"), nil
				}
			}
			return nil, errors.New("tier1 blocked")
		}),
	}

	// ForceCascade is FALSE (official PrimaryURL): Tier 3 MUST still reuse callerClient
	// (preventing proxy bypass) while rejecting cleartext http:// static URLs!
	res, err := FetchSnapshotWithCascade(context.Background(), SnapshotCascadeOptions{
		PrimaryAPI:       PrimaryURL,
		Client:           callerClient,
		DisableDirectDNS: true,
		StaticSnapshotURLs: []string{
			"http://cleartext-static.example/catalog.jsonl.gz",
			"https://static-proxy.example/catalog.jsonl.gz",
		},
		DetectTorFn: func(context.Context) string { return "" },
	})
	if err != nil {
		t.Fatalf("Tier 3 with callerClient failed: %v", err)
	}
	if res.Tier != TierStaticGitMirror || res.SourceURL != "https://static-proxy.example/catalog.jsonl.gz" || string(res.Body) != "proxied-static-body" {
		t.Fatalf("unexpected Tier 3 result: %+v", res)
	}
	if len(seenStatic) != 1 || seenStatic[0] != "https://static-proxy.example/catalog.jsonl.gz" {
		t.Fatalf("SECURITY: expected only https:// static URL routed through opts.Client, got %v", seenStatic)
	}
}

func TestNewTorSOCKS5ClientRedactsCredentialsOnErrors(t *testing.T) {
	secret := "SuperSecretTorPass9876"
	badInputs := []string{
		"http://alice:" + secret + "@127.0.0.1:9050",
		"socks5h://alice:" + secret + "@127.0.0.1:99999",
		"socks5h://alice:" + secret + "@[::1",
		"socks5h://alice:" + secret + "@169.254.169.254:9050",
		"alice:" + secret + "@127.0.0.1:99999",
		"socks5h://alice:" + secret + "@bad host:9050",
		"socks5h://alice:" + secret + "@127.0.0.1:9050?leak=1",
	}
	for _, raw := range badInputs {
		client, err := NewTorSOCKS5Client(raw, 5*time.Second)
		if err == nil {
			if client != nil {
				client.CloseIdleConnections()
			}
			t.Fatalf("expected NewTorSOCKS5Client(%q) to fail", raw)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("SECURITY: NewTorSOCKS5Client leaked proxy credential in error: %v", err)
		}
	}
}

func TestTier2SuppressesDirectClearnetDNSWhenProxyOrTorConfigured(t *testing.T) {
	ClearDNSMirrorCache()
	t.Cleanup(ClearDNSMirrorCache)

	pub, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	txts, err := syndicate.FormatDNSTXTRecords(syndicate.DNSBootstrapRecord{
		WitnessFingerprints: []string{hex.EncodeToString(pub)},
		Mirrors:             []string{"https://dns-leak-target.example"},
	})
	if err != nil {
		t.Fatal(err)
	}

	httpProxyClient, err := fastfetch.NewSafeHTTPClientWithProxy(2*time.Second, false, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	defer httpProxyClient.CloseIdleConnections()

	socksProxyClient, err := fastfetch.NewSafeHTTPClientWithProxy(2*time.Second, false, "socks5h://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	defer socksProxyClient.CloseIdleConnections()

	failClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, errors.New("down")
		}),
	}

	cases := []struct {
		name string
		opts SnapshotCascadeOptions
		env  map[string]string
	}{
		{
			name: "DisableDirectDNS",
			opts: SnapshotCascadeOptions{
				PrimaryAPI:       "https://down.example",
				ForceCascade:     true,
				Client:           failClient,
				DisableDirectDNS: true,
			},
		},
		{
			name: "TorProxyAddrSet",
			opts: SnapshotCascadeOptions{
				PrimaryAPI:   "https://down.example",
				ForceCascade: true,
				Client:       failClient,
				TorProxyAddr: "socks5h://127.0.0.1:1",
				TorHTTPClientFn: func(string) (*http.Client, error) {
					return failClient, nil
				},
			},
		},
		{
			name: "ExplicitHTTPProxyClient",
			opts: SnapshotCascadeOptions{
				PrimaryAPI:   "https://down.example",
				ForceCascade: true,
				Client:       httpProxyClient,
			},
		},
		{
			name: "ExplicitSOCKS5ProxyClient",
			opts: SnapshotCascadeOptions{
				PrimaryAPI:   "https://down.example",
				ForceCascade: true,
				Client:       socksProxyClient,
			},
		},
		{
			name: "EnvHTTPSProxySet",
			opts: SnapshotCascadeOptions{
				PrimaryAPI:   "https://down.example",
				ForceCascade: true,
				Client:       failClient,
			},
			env: map[string]string{"HTTPS_PROXY": "http://127.0.0.1:1"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ClearDNSMirrorCache()
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			var dnsCalled atomic.Bool
			opts := tc.opts
			opts.DNSDomain = "openface.co"
			opts.DNSLookupOptions = syndicate.DNSLookupOptions{
				LookupTXTFn: func(context.Context, string) ([]string, error) {
					dnsCalled.Store(true)
					return txts, nil
				},
			}
			opts.StaticSnapshotURLs = []string{"https://static-down.example/catalog.jsonl.gz"}
			opts.StaticClient = failClient
			opts.DetectTorFn = func(context.Context) string { return "" }

			_, _ = FetchSnapshotWithCascade(context.Background(), opts)
			if dnsCalled.Load() {
				t.Fatalf("SECURITY: Tier 2 must suppress direct clearnet DNS when %s is active", tc.name)
			}
		})
	}

	// Verify DoH IS routed through opts.Client when suppressed + DoHURL is explicitly configured.
	t.Run("DoHRoutedThroughProxyClientWhenConfigured", func(t *testing.T) {
		ClearDNSMirrorCache()
		var dohHit atomic.Bool
		dohBody := fmt.Sprintf(`{"Status":0,"AD":true,"Answer":[{"name":"_openface.openface.co.","type":16,"data":%q}]}`, `"`+txts[0]+`"`)
		proxyMockClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "doh.proxy.example" {
					dohHit.Store(true)
					return makeResp(http.StatusOK, dohBody), nil
				}
				if r.URL.Host == "dns-leak-target.example" {
					return makeResp(http.StatusOK, "doh-rescued-snapshot"), nil
				}
				return nil, errors.New("primary blocked")
			}),
		}
		res, err := FetchSnapshotWithCascade(context.Background(), SnapshotCascadeOptions{
			PrimaryAPI:       "https://down.example",
			ForceCascade:     true,
			Client:           proxyMockClient,
			DisableDirectDNS: true,
			DNSDomain:        "openface.co",
			DNSLookupOptions: syndicate.DNSLookupOptions{
				DoHURL: "https://doh.proxy.example/dns-query",
			},
			StaticSnapshotURLs: []string{"https://static-down.example/catalog.jsonl.gz"},
			DetectTorFn:        func(context.Context) string { return "" },
		})
		if err != nil {
			t.Fatalf("expected DoH routed via opts.Client to succeed, got err=%v", err)
		}
		if !dohHit.Load() || res.Tier != TierDNSTXT || string(res.Body) != "doh-rescued-snapshot" {
			t.Fatalf("expected DoH hit via opts.Client and Tier 2 rescue, got dohHit=%v res=%+v", dohHit.Load(), res)
		}
	})
}

func TestTier3StaticSnapshotLimitsAndCleartextOfficialRejection(t *testing.T) {
	if MaxStaticSnapshotBytes != 128<<20 {
		t.Fatalf("expected MaxStaticSnapshotBytes=128MiB, got %d", MaxStaticSnapshotBytes)
	}
	if got := staticSnapshotByteLimit("https://raw.githubusercontent.com/org/repo/main/catalog.jsonl.gz", MaxSnapshotResponseBytes); got != 128<<20 {
		t.Fatalf("expected 128MiB cap for .jsonl.gz static URL, got %d", got)
	}
	if got := staticSnapshotByteLimit("https://raw.githubusercontent.com/org/repo/main/catalog.jsonl.gz?raw=1", MaxSnapshotResponseBytes); got != 128<<20 {
		t.Fatalf("expected 128MiB cap for .jsonl.gz?raw=1 static URL, got %d", got)
	}
	if got := staticSnapshotByteLimit("https://raw.githubusercontent.com/org/repo/main/catalog.jsonl", MaxSnapshotResponseBytes); got != MaxSnapshotResponseBytes {
		t.Fatalf("expected 512MiB cap for uncompressed .jsonl static URL, got %d", got)
	}
	if got := staticSnapshotByteLimit("https://raw.githubusercontent.com/org/repo/main/catalog.jsonl?v=2", 256<<20); got != 256<<20 {
		t.Fatalf("expected caller maxBytes to cap uncompressed .jsonl static URL, got %d", got)
	}

	// Symmetry: cleartext http://openface.co is NOT an official clearnet HTTPS gateway.
	if isOfficialClearnetAPI("http://openface.co") || isOfficialClearnetAPI("http://us.mirror.openface.co") {
		t.Fatal("SECURITY: isOfficialClearnetAPI must reject cleartext http:// URLs")
	}
	if !isOfficialClearnetAPI("https://openface.co.") || !isOfficialClearnetAPI("https://us.mirror.openface.co") || !isOfficialClearnetAPI("https://nl.mirror.openface.fi") {
		t.Fatal("expected https official domains, subdomains, and trailing dots to match isOfficialClearnetAPI")
	}

	// Verify cleartext http://openface.co does NOT trigger extended cascade tiers without ForceCascade.
	var staticHit atomic.Bool
	_, err := FetchSnapshotWithCascade(context.Background(), SnapshotCascadeOptions{
		PrimaryAPI: "http://openface.co",
		Client: &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("http down")
			}),
		},
		StaticClient: &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				staticHit.Store(true)
				return makeResp(http.StatusOK, "leaked"), nil
			}),
		},
		DisableDirectDNS:   true,
		StaticSnapshotURLs: []string{"https://static.example/catalog.jsonl"},
		DetectTorFn:        func(context.Context) string { return "" },
	})
	if err == nil || staticHit.Load() {
		t.Fatalf("SECURITY: cleartext http://openface.co must not run extended cascade tiers (err=%v staticHit=%v)", err, staticHit.Load())
	}
}

func TestCascadeBoundsLastCandidateTimeoutAndRunsTier2DNSConcurrently(t *testing.T) {
	ClearDNSMirrorCache()
	t.Cleanup(ClearDNSMirrorCache)

	// 1. When cascadeAllowed is true, blackholed final candidates in Tier 1 and Tier 3 MUST
	//    still have bounded per-attempt timeouts (NOT 0) so cascade reaches Tier 4 cleanly!
	t.Run("BoundedLastCandidateReachesTier4", func(t *testing.T) {
		origTimeout := DefaultPerAttemptTimeout
		DefaultPerAttemptTimeout = 60 * time.Millisecond
		t.Cleanup(func() { DefaultPerAttemptTimeout = origTimeout })

		blackholeClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}),
		}

		start := time.Now()
		res, err := FetchSnapshotWithCascade(context.Background(), SnapshotCascadeOptions{
			PrimaryAPI:         "https://single-tier1-blackhole.test",
			ForceCascade:       true,
			Client:             blackholeClient,
			DisableDirectDNS:   true,
			StaticSnapshotURLs: []string{"https://single-tier3-blackhole.test/catalog.jsonl.gz"},
			DHTSnapshotFn: func(context.Context) ([]byte, string, error) {
				return []byte("dht-rescued"), "dht://catalog", nil
			},
			DetectTorFn: func(context.Context) string { return "" },
		})
		if err != nil {
			t.Fatalf("expected blackholed single Tier 1 & Tier 3 candidates to time out and reach Tier 4, got err=%v", err)
		}
		if res.Tier != TierBEP44DHTTorrent || string(res.Body) != "dht-rescued" {
			t.Fatalf("unexpected Tier 4 rescue result: %+v", res)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("bounded last-candidate cascade took too long: %v", elapsed)
		}
	})

	// 2. Tier 2 queries openface.co, openface.fi, openface.cx concurrently and merges
	//    discovered mirrors strictly in dnsDomains preference order!
	t.Run("ConcurrentTier2DNSMergesInPreferenceOrder", func(t *testing.T) {
		ClearDNSMirrorCache()
		pub, _, err := manifest.GenerateKeypair()
		if err != nil {
			t.Fatal(err)
		}
		pubHex := hex.EncodeToString(pub)
		mkTXT := func(mirrorURL string) []string {
			txts, terr := syndicate.FormatDNSTXTRecords(syndicate.DNSBootstrapRecord{
				WitnessFingerprints: []string{pubHex},
				Mirrors:             []string{mirrorURL},
			})
			if terr != nil {
				t.Fatal(terr)
			}
			return txts
		}

		var dnsDelay = 120 * time.Millisecond
		var dnsQueries atomic.Int32
		var dnsHadDeadline atomic.Bool
		dnsHadDeadline.Store(true)

		var triedMu sync.Mutex
		var triedTier2 []string
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.HasPrefix(r.URL.Host, "dns-from-") {
					triedMu.Lock()
					triedTier2 = append(triedTier2, r.URL.Host)
					triedMu.Unlock()
					if r.URL.Host == "dns-from-cx.example" {
						return makeResp(http.StatusOK, "tier2-cx-ok"), nil
					}
					return makeResp(http.StatusServiceUnavailable, "503"), nil
				}
				return nil, errors.New("tier1 down")
			}),
		}

		start := time.Now()
		res, err := FetchSnapshotWithCascade(context.Background(), SnapshotCascadeOptions{
			PrimaryAPI: PrimaryURL,
			Client:     client,
			DNSLookupOptions: syndicate.DNSLookupOptions{
				LookupTXTFn: func(ctx context.Context, qname string) ([]string, error) {
					dnsQueries.Add(1)
					if _, ok := ctx.Deadline(); !ok {
						dnsHadDeadline.Store(false)
					}
					select {
					case <-time.After(dnsDelay):
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					switch qname {
					case "_openface.openface.co":
						return mkTXT("https://dns-from-co.example"), nil
					case "_openface.openface.fi":
						return mkTXT("https://dns-from-fi.example"), nil
					case "_openface.openface.cx":
						return mkTXT("https://dns-from-cx.example"), nil
					default:
						return nil, fmt.Errorf("unexpected qname %q", qname)
					}
				},
			},
			StaticSnapshotURLs: []string{"https://static-unused.example/catalog.jsonl.gz"},
			DetectTorFn:        func(context.Context) string { return "" },
		})
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("concurrent Tier 2 failed: %v", err)
		}
		if res.Tier != TierDNSTXT || res.SourceURL != "https://dns-from-cx.example" {
			t.Fatalf("unexpected Tier 2 result: %+v", res)
		}
		if dnsQueries.Load() != 3 {
			t.Fatalf("expected 3 official DNS domain queries, got %d", dnsQueries.Load())
		}
		if !dnsHadDeadline.Load() {
			t.Fatal("expected Tier 2 DNS lookups to run under a bounded context deadline")
		}
		// Serial execution of 3 x 120ms = 360ms+; concurrent execution finishes in ~120ms.
		if elapsed >= 300*time.Millisecond {
			t.Fatalf("expected concurrent Tier 2 DNS lookup (<300ms), took %v", elapsed)
		}
		triedMu.Lock()
		gotOrder := append([]string(nil), triedTier2...)
		triedMu.Unlock()
		if len(gotOrder) != 3 || gotOrder[0] != "dns-from-co.example" || gotOrder[1] != "dns-from-fi.example" || gotOrder[2] != "dns-from-cx.example" {
			t.Fatalf("expected Tier 2 mirrors merged in dnsDomains preference order [co, fi, cx], got %v", gotOrder)
		}
	})
}
