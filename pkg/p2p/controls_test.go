package p2p

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"golang.org/x/time/rate"

	"github.com/openface-ai/openface/pkg/torrentpack"
)

type stubRoundTripper func(*http.Request) (*http.Response, error)

func (f stubRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type trackCloseBody struct {
	io.Reader
	closed bool
}

func (b *trackCloseBody) Close() error {
	b.closed = true
	return nil
}

func TestEngineDynamicRateLimits(t *testing.T) {
	eng, err := NewEngine(Config{
		DataDir:                t.TempDir(),
		ListenPort:             0,
		Seed:                   true,
		DisableDHT:             true,
		DisableWebSeeds:        true,
		DisableUPnP:            true,
		MaxUploadBytesPerSec:   1_000_000,
		MaxDownloadBytesPerSec: 2_000_000,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	up, down := eng.RateLimits()
	if up != 1_000_000 || down != 2_000_000 {
		t.Fatalf("initial RateLimits = (%d, %d), want (1000000, 2000000)", up, down)
	}
	if eng.uploadLimiter.Limit() != rate.Limit(1_000_000) || eng.uploadLimiter.Burst() < minUploadRateLimiterBurst {
		t.Fatalf("unexpected upload limiter: limit=%v burst=%d", eng.uploadLimiter.Limit(), eng.uploadLimiter.Burst())
	}
	if eng.downloadLimiter.Limit() != rate.Limit(2_000_000) || eng.downloadLimiter.Burst() < minDownloadRateLimiterBurst {
		t.Fatalf("unexpected download limiter: limit=%v burst=%d", eng.downloadLimiter.Limit(), eng.downloadLimiter.Burst())
	}
	if eng.upnpEnabled {
		t.Fatal("expected upnpEnabled=false when DisableUPnP=true")
	}

	// Switch to unlimited (0 -> rate.Inf).
	eng.SetRateLimits(0, 0)
	up, down = eng.RateLimits()
	if up != 0 || down != 0 {
		t.Fatalf("unlimited RateLimits = (%d, %d), want (0, 0)", up, down)
	}
	if eng.uploadLimiter.Limit() != rate.Inf || eng.downloadLimiter.Limit() != rate.Inf {
		t.Fatalf("expected rate.Inf limits, got up=%v down=%v", eng.uploadLimiter.Limit(), eng.downloadLimiter.Limit())
	}

	// Switch to small finite limits (< 256 KiB) and confirm burst stays >= 256 KiB.
	eng.SetRateLimits(50_000, 100_000)
	if eng.uploadLimiter.Limit() != rate.Limit(50_000) || eng.uploadLimiter.Burst() < 256*1024 {
		t.Fatalf("small upload limit burst too small: limit=%v burst=%d", eng.uploadLimiter.Limit(), eng.uploadLimiter.Burst())
	}
	if eng.downloadLimiter.Limit() != rate.Limit(100_000) || eng.downloadLimiter.Burst() < 256*1024 {
		t.Fatalf("small download limit burst too small: limit=%v burst=%d", eng.downloadLimiter.Limit(), eng.downloadLimiter.Burst())
	}

	// Concurrent updates must be race-free under -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				if (n+j)%2 == 0 {
					eng.SetRateLimits(0, int64((j+1)*1024*1024))
				} else {
					eng.SetRateLimits(int64((j+1)*512*1024), 0)
				}
				_, _ = eng.RateLimits()
			}
		}(i)
	}
	wg.Wait()

	// Nil engine must not panic.
	var nilEng *Engine
	nilEng.SetRateLimits(100, 200)
	if u, d := nilEng.RateLimits(); u != 0 || d != 0 {
		t.Fatalf("nil RateLimits = (%d, %d)", u, d)
	}
}

func TestSafeWebSeedRoundTripperByteAccountingAndClose(t *testing.T) {
	tracker := newWebSeedByteTracker()
	tracker.RegisterTorrent("Qwen--Qwen3-0.6B-FP8@rev1")

	payload1 := bytes.Repeat([]byte("A"), 4096)
	payload2 := bytes.Repeat([]byte("B"), 2048)
	var bodies []*trackCloseBody

	rt := safeWebSeedRoundTripper{
		tracker: tracker,
		inner: stubRoundTripper(func(req *http.Request) (*http.Response, error) {
			var data []byte
			if strings.Contains(req.URL.Path, "Qwen--Qwen3-0.6B-FP8@rev1") {
				data = payload1
			} else {
				data = payload2
			}
			b := &trackCloseBody{Reader: bytes.NewReader(data)}
			bodies = append(bodies, b)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       b,
				Header:     make(http.Header),
			}, nil
		}),
	}

	// 1. BEP-19 path matching registered torrent name.
	req1, _ := http.NewRequest(http.MethodGet, "https://mirror.example.org/ws/Qwen--Qwen3-0.6B-FP8@rev1/model.safetensors", nil)
	resp1, err := rt.RoundTrip(req1)
	if err != nil {
		t.Fatalf("RoundTrip 1: %v", err)
	}
	got1, err := io.ReadAll(resp1.Body)
	if err != nil || len(got1) != len(payload1) {
		t.Fatalf("ReadAll 1: len=%d err=%v", len(got1), err)
	}
	if err := resp1.Body.Close(); err != nil {
		t.Fatalf("Close 1: %v", err)
	}
	if !bodies[0].closed {
		t.Fatal("expected inner body 1 Close() to be called")
	}

	// 2. Hugging Face resolve URL matching canonical org--repo@rev torrent name.
	req2, _ := http.NewRequest(http.MethodGet, "https://huggingface.co/meta-llama/Llama-3.1-8B/resolve/abc123/model.safetensors", nil)
	resp2, err := rt.RoundTrip(req2)
	if err != nil {
		t.Fatalf("RoundTrip 2: %v", err)
	}
	got2, err := io.ReadAll(resp2.Body)
	if err != nil || len(got2) != len(payload2) {
		t.Fatalf("ReadAll 2: len=%d err=%v", len(got2), err)
	}
	_ = resp2.Body.Close()
	if !bodies[1].closed {
		t.Fatal("expected inner body 2 Close() to be called")
	}

	// 3. Unsafe URL still rejected with zero bytes added.
	badReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1/internal/secret", nil)
	if _, err := rt.RoundTrip(badReq); err == nil {
		t.Fatal("expected unsafe WebSeed URL to be blocked")
	}

	if got := tracker.Total(); got != int64(len(payload1)+len(payload2)) {
		t.Fatalf("tracker.Total() = %d, want %d", got, len(payload1)+len(payload2))
	}
	if got := tracker.BytesForTorrent("Qwen--Qwen3-0.6B-FP8@rev1"); got != int64(len(payload1)) {
		t.Fatalf("BytesForTorrent(Qwen) = %d, want %d", got, len(payload1))
	}
	if got := tracker.BytesForTorrent("meta-llama--Llama-3.1-8B@abc123"); got != int64(len(payload2)) {
		t.Fatalf("BytesForTorrent(Llama) = %d, want %d", got, len(payload2))
	}

	// 4. Unrecognized CDN redirect URL counts toward Total() WITHOUT polluting perBucket.
	cdnReq, _ := http.NewRequest(http.MethodGet, "https://cas-bridge.xethub.hf.co/xet-bridge-us/621ffdc0/blob-xyz", nil)
	respCDN, err := rt.RoundTrip(cdnReq)
	if err != nil {
		t.Fatalf("RoundTrip CDN: %v", err)
	}
	_, _ = io.ReadAll(respCDN.Body)
	_ = respCDN.Body.Close()

	if got := tracker.Total(); got != int64(len(payload1)+2*len(payload2)) {
		t.Fatalf("tracker.Total() after CDN redirect = %d, want %d", got, len(payload1)+2*len(payload2))
	}
	tracker.mu.RLock()
	_, polluted := tracker.perBucket["xet-bridge-us"]
	bucketCount := len(tracker.perBucket)
	tracker.mu.RUnlock()
	if polluted {
		t.Fatal("unrecognized CDN redirect prefix must NOT be inserted into webSeedTracker.perBucket")
	}
	if bucketCount != 2 {
		t.Fatalf("expected exactly 2 buckets (registered torrent + /resolve/ repo), got %d", bucketCount)
	}

	// 5. UnregisterTorrent evicts torrent from known and perBucket while preserving monotonic Total().
	tracker.UnregisterTorrent("Qwen--Qwen3-0.6B-FP8@rev1")
	tracker.mu.RLock()
	_, stillKnown := tracker.known["qwen--qwen3-0.6b-fp8@rev1"]
	_, stillBucket := tracker.perBucket["qwen--qwen3-0.6b-fp8@rev1"]
	tracker.mu.RUnlock()
	if stillKnown || stillBucket {
		t.Fatalf("expected UnregisterTorrent to evict torrent from known (%v) and perBucket (%v)", stillKnown, stillBucket)
	}
	if got := tracker.Total(); got != int64(len(payload1)+2*len(payload2)) {
		t.Fatalf("UnregisterTorrent must preserve monotonic Total(), got %d", got)
	}

	// 6. Single-segment HF repos (/gpt2/resolve/..., /datasets/squad/resolve/...) and torrent names (gpt2@<rev>).
	tracker.RegisterTorrent("gpt2@abcdef123456")
	tracker.RegisterTorrent("squad@112233445566")
	reqGPT2, _ := http.NewRequest(http.MethodGet, "https://huggingface.co/gpt2/resolve/abcdef123456/model.safetensors", nil)
	respGPT2, err := rt.RoundTrip(reqGPT2)
	if err != nil {
		t.Fatalf("RoundTrip gpt2: %v", err)
	}
	_, _ = io.ReadAll(respGPT2.Body)
	_ = respGPT2.Body.Close()

	reqSquad, _ := http.NewRequest(http.MethodGet, "https://huggingface.co/datasets/squad/resolve/112233445566/train.parquet", nil)
	respSquad, err := rt.RoundTrip(reqSquad)
	if err != nil {
		t.Fatalf("RoundTrip squad: %v", err)
	}
	_, _ = io.ReadAll(respSquad.Body)
	_ = respSquad.Body.Close()

	if got := tracker.BytesForTorrent("gpt2@abcdef123456"); got != int64(len(payload2)) {
		t.Fatalf("BytesForTorrent(gpt2@abcdef123456) = %d, want %d", got, len(payload2))
	}
	if got := tracker.BytesForTorrent("squad@112233445566"); got != int64(len(payload2)) {
		t.Fatalf("BytesForTorrent(squad@112233445566) = %d, want %d", got, len(payload2))
	}
	if got := canonicalRepoKeyFromTorrentName("gpt2@abcdef123456"); got != "gpt2" {
		t.Fatalf("canonicalRepoKeyFromTorrentName(gpt2@...) = %q, want %q", got, "gpt2")
	}
	tracker.UnregisterTorrent("gpt2@abcdef123456")
	tracker.mu.RLock()
	_, gpt2BucketStill := tracker.perBucket["gpt2"]
	tracker.mu.RUnlock()
	if gpt2BucketStill {
		t.Fatal("expected UnregisterTorrent(gpt2@...) to evict single-segment repo bucket")
	}
}

type pipeAddrConn struct {
	net.Conn
	local  net.Addr
	remote net.Addr
}

func (c pipeAddrConn) LocalAddr() net.Addr  { return c.local }
func (c pipeAddrConn) RemoteAddr() net.Addr { return c.remote }

type inMemPipeNet struct {
	addr   *net.TCPAddr
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newInMemPipeNet(port int) *inMemPipeNet {
	return &inMemPipeNet{
		addr:   &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: port},
		ch:     make(chan net.Conn, 8),
		closed: make(chan struct{}),
	}
}

func (p *inMemPipeNet) Accept() (net.Conn, error) {
	select {
	case c := <-p.ch:
		return c, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

func (p *inMemPipeNet) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

func (p *inMemPipeNet) Addr() net.Addr        { return p.addr }
func (p *inMemPipeNet) DialerNetwork() string { return "tcp4" }

func (p *inMemPipeNet) Dial(ctx context.Context, addr string) (net.Conn, error) {
	c1, c2 := net.Pipe()
	clientAddr := &net.TCPAddr{IP: net.ParseIP("127.0.0.2"), Port: 54321}
	serverConn := pipeAddrConn{Conn: c2, local: p.addr, remote: clientAddr}
	clientConn := pipeAddrConn{Conn: c1, local: clientAddr, remote: p.addr}
	select {
	case p.ch <- serverConn:
		return clientConn, nil
	case <-p.closed:
		_ = c1.Close()
		_ = c2.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = c1.Close()
		_ = c2.Close()
		return nil, ctx.Err()
	}
}

func TestEngineP2PvsWebSeedTelemetryAndIncomingNATOpen(t *testing.T) {
	// Stage a local torrent on a seeder engine, connect a leecher engine over an in-memory
	// net.Pipe listener/dialer (100% sandbox-safe), and verify P2PBytesRead > 0,
	// WebSeedBytesRead == 0, TransferStats(), and incoming NAT="open".
	seedDir := t.TempDir()
	leechDir := t.TempDir()

	payload := bytes.Repeat([]byte("openface-p2p-telemetry-chunk-"), 4096) // ~118 KiB
	tName := "org--telemetry-model@rev1"
	stagedRoot := filepath.Join(seedDir, tName)
	if err := os.MkdirAll(stagedRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedRoot, "weights.safetensors"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	packed, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "weights.safetensors",
			Size:    int64(len(payload)),
			Open:    func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(payload)), nil },
		},
	}, torrentpack.PackOptions{Name: tName})
	if err != nil {
		t.Fatalf("PackStream: %v", err)
	}

	seederEng, err := NewEngine(Config{
		DataDir:         seedDir,
		ListenPort:      0,
		Seed:            true,
		DisableDHT:      true,
		DisableWebSeeds: true,
		DisableUPnP:     true,
	})
	if err != nil {
		t.Fatalf("NewEngine seeder: %v", err)
	}
	defer seederEng.Close()

	pipeNet := newInMemPipeNet(6899)
	defer pipeNet.Close()
	seederEng.client.AddListener(pipeNet)

	seederTor, err := seederEng.SeedExistingLocal(packed.TorrentBytes)
	if err != nil {
		t.Fatalf("SeedExistingLocal: %v", err)
	}
	if !seederTor.Complete().Bool() {
		t.Fatalf("seeder did not verify local staged file: completed=%d/%d", seederTor.BytesCompleted(), seederTor.Length())
	}

	leecherEng, err := NewEngine(Config{
		DataDir:         leechDir,
		ListenPort:      0,
		Seed:            false,
		DisableDHT:      true,
		DisableWebSeeds: true,
		DisableUPnP:     true,
	})
	if err != nil {
		t.Fatalf("NewEngine leecher: %v", err)
	}
	defer leecherEng.Close()
	leecherEng.client.AddDialer(pipeNet)

	lt, err := leecherEng.AddTorrentBytes(packed.TorrentBytes)
	if err != nil {
		t.Fatalf("AddTorrentBytes: %v", err)
	}
	<-lt.GotInfo()
	lt.DownloadAll()
	lt.AddPeers([]torrent.PeerInfo{{
		Addr: pipeNet.addr,
	}})

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if lt.Complete().Bool() {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !lt.Complete().Bool() {
		t.Fatalf("leecher did not complete P2P transfer within timeout (completed=%d/%d, leechStats=%+v, seedStats=%+v)",
			lt.BytesCompleted(), lt.Length(), lt.Stats().TorrentGauges, seederTor.Stats().TorrentGauges)
	}

	// Verify leecher P2P vs WebSeed telemetry on Progress() and TransferStats().
	prog := leecherEng.Progress()
	if len(prog) != 1 {
		t.Fatalf("expected 1 torrent progress, got %d", len(prog))
	}
	if prog[0].P2PBytesRead <= 0 {
		t.Fatalf("expected P2PBytesRead > 0 on leecher progress, got %+v", prog[0])
	}
	if prog[0].WebSeedBytesRead != 0 {
		t.Fatalf("expected WebSeedBytesRead == 0 for pure P2P transfer, got %d", prog[0].WebSeedBytesRead)
	}
	ts := leecherEng.TransferStats()
	if ts.P2PBytesRead <= 0 || ts.WebSeedBytesRead != 0 || leecherEng.WebSeedBytesRead() != 0 {
		t.Fatalf("unexpected TransferStats: %+v", ts)
	}

	// Simulate WebSeed bytes counted through engine tracker and verify WebSeedBytesRead + TransferStats reflect it.
	leecherEng.webSeedTracker.total.Add(4096)
	if got := leecherEng.WebSeedBytesRead(); got != 4096 {
		t.Fatalf("WebSeedBytesRead() = %d, want 4096", got)
	}
	if got := leecherEng.TransferStats().WebSeedBytesRead; got != 4096 {
		t.Fatalf("TransferStats().WebSeedBytesRead = %d, want 4096", got)
	}

	// Seeder accepted an inbound peer connection -> NATStatus must report "open"!
	nat := seederEng.NATStatus(context.Background())
	if nat.ExternalReachable != NATReachableOpen {
		t.Fatalf("expected seeder NATStatus.ExternalReachable=%q after inbound peer, got %+v", NATReachableOpen, nat)
	}
	if nat.ListenPort != seederEng.ListenPort() {
		t.Fatalf("NATStatus.ListenPort=%d want %d", nat.ListenPort, seederEng.ListenPort())
	}
}

func TestNATProbeStatesAndTimeoutSafety(t *testing.T) {
	noNet := func() localNetInfo { return localNetInfo{} }
	ipv6Net := func() localNetInfo { return localNetInfo{ipv6Available: true} }

	// 1. Read-only UPnP probe succeeds with public external IP.
	st := probeNAT(context.Background(), &upnpProbeCoordinator{}, 6881, true, false, 0, func(context.Context) upnpProbeResult {
		return upnpProbeResult{found: true, externalIP: net.ParseIP("1.1.1.1")}
	}, ipv6Net)
	if !st.UPnPEnabled || st.UPnPMapped || st.ExternalReachable != NATReachableUnknown || st.ExternalIP != "1.1.1.1" || !st.IPv6Available {
		t.Fatalf("unexpected read-only UPnP status: %+v", st)
	}
	if !strings.Contains(strings.ToLower(st.Detail), "upnp gateway") {
		t.Fatalf("expected UPnP gateway detail, got %q", st.Detail)
	}

	// 2. UPnP returns CGNAT external IP -> firewalled and does NOT leak private/CGNAT IP!
	stCGNAT := probeNAT(context.Background(), &upnpProbeCoordinator{}, 6881, true, false, 0, func(context.Context) upnpProbeResult {
		return upnpProbeResult{found: true, externalIP: net.ParseIP("100.64.10.20")}
	}, noNet)
	if stCGNAT.ExternalReachable != NATReachableFirewalled || stCGNAT.ExternalIP != "" || stCGNAT.UPnPMapped {
		t.Fatalf("expected firewalled CGNAT status with empty ExternalIP, got %+v", stCGNAT)
	}

	// 3. UPnP external IP query error -> unknown with error detail.
	stFail := probeNAT(context.Background(), &upnpProbeCoordinator{}, 6881, true, false, 0, func(context.Context) upnpProbeResult {
		return upnpProbeResult{found: true, extErr: errors.New("Action not authorized")}
	}, noNet)
	if stFail.ExternalReachable != NATReachableUnknown || stFail.UPnPMapped || !strings.Contains(stFail.Detail, "external IP query failed") {
		t.Fatalf("unexpected external IP query error status: %+v", stFail)
	}

	// 4. Outbound-only connected peers with no UPnP/IPv6/public IP -> firewalled.
	stOutOnly := probeNAT(context.Background(), &upnpProbeCoordinator{}, 6881, false, false, 5, nil, noNet)
	if stOutOnly.ExternalReachable != NATReachableFirewalled {
		t.Fatalf("expected firewalled when connectedPeers>0 with no inbound/UPnP, got %+v", stOutOnly)
	}

	// 5. Slow UPnP discovery strictly bounded by context deadline AND single-flight prevents
	//    goroutine/socket accumulation across repeated timed-out calls!
	coord := &upnpProbeCoordinator{}
	unblock := make(chan struct{})
	var discoverCalls atomic.Int32
	slowDiscover := func(ctx context.Context) upnpProbeResult {
		discoverCalls.Add(1)
		select {
		case <-unblock:
			return upnpProbeResult{found: true, externalIP: net.ParseIP("9.9.9.9")}
		case <-ctx.Done():
			return upnpProbeResult{found: true, extErr: ctx.Err()}
		}
	}

	// Use a shared coordinator with a 300ms initial flight timeout while callers wait 20ms.
	start := time.Now()
	firstCtx, firstCancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	go func() {
		time.Sleep(15 * time.Millisecond)
		firstCancel()
	}()
	stFirst := probeNAT(firstCtx, coord, 6881, true, false, 0, slowDiscover, noNet)
	if stFirst.ExternalReachable != NATReachableUnknown {
		close(unblock)
		t.Fatalf("expected unknown on first timeout, got %+v", stFirst)
	}
	for i := 0; i < 6; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
		stSlow := probeNAT(ctx, coord, 6881, true, false, 0, slowDiscover, noNet)
		cancel()
		if stSlow.ExternalReachable != NATReachableUnknown {
			close(unblock)
			t.Fatalf("expected unknown on timeout, got %+v", stSlow)
		}
	}
	if elapsed := time.Since(start); elapsed > 600*time.Millisecond {
		close(unblock)
		t.Fatalf("probeNAT calls did not honor context deadline: took %v", elapsed)
	}
	if calls := discoverCalls.Load(); calls != 1 {
		close(unblock)
		t.Fatalf("single-flight violation: expected 1 in-flight UPnP probe across concurrent timed-out calls, got %d", calls)
	}

	// Unblock the single in-flight probe and verify subsequent calls start cleanly.
	close(unblock)
	stAfter := probeNAT(context.Background(), coord, 6881, true, false, 0, func(context.Context) upnpProbeResult {
		return upnpProbeResult{found: true, externalIP: net.ParseIP("8.8.4.4")}
	}, noNet)
	if stAfter.ExternalIP != "8.8.4.4" && stAfter.ExternalIP != "9.9.9.9" {
		t.Fatalf("expected probe after unblock to recover cleanly, got %+v", stAfter)
	}

	// 6. Exported ProbePortNAT with canceled context returns immediately without error/hang.
	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	res := ProbePortNAT(canceledCtx, 6881, true)
	if res.ListenPort != 6881 || !res.UPnPEnabled || res.ExternalReachable != NATReachableUnknown {
		t.Fatalf("unexpected ProbePortNAT canceled result: %+v", res)
	}
}

func TestDropArchiveEvictsWebSeedTrackerAndUnlimitedRateOrder(t *testing.T) {
	eng, err := NewEngine(Config{
		DataDir:                t.TempDir(),
		ListenPort:             0,
		Seed:                   true,
		DisableDHT:             true,
		DisableWebSeeds:        true,
		DisableUPnP:            true,
		MaxUploadBytesPerSec:   10_000_000,
		MaxDownloadBytesPerSec: 10_000_000,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	// Verify SetRateLimits(0, 0) transitions smoothly without rejecting large WaitN calls.
	var wg sync.WaitGroup
	errCh := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				eng.SetRateLimits(10_000_000, 10_000_000)
				eng.SetRateLimits(0, 0)
				if err := eng.downloadLimiter.WaitN(context.Background(), 2<<20); err != nil {
					// When switching to unlimited, limit=Inf must be set before burst shrinks.
					// If racing back to finite 10MB, burst=10MB >= 2MiB so WaitN(2MiB) ALWAYS succeeds!
					errCh <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("unexpected limiter WaitN error during finite<->unlimited transitions: %v", err)
	}

	// Verify DropArchive evicts the torrent name from webSeedTracker.
	payload := bytes.Repeat([]byte("D"), 32*1024)
	tName := "org--drop-tracker@rev1"
	packed, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "model.safetensors",
			Size:    int64(len(payload)),
			Open:    func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(payload)), nil },
		},
	}, torrentpack.PackOptions{Name: tName})
	if err != nil {
		t.Fatalf("PackStream: %v", err)
	}
	if _, err := eng.AddTorrentBytes(packed.TorrentBytes); err != nil {
		t.Fatalf("AddTorrentBytes: %v", err)
	}
	eng.webSeedTracker.mu.RLock()
	_, registered := eng.webSeedTracker.known[strings.ToLower(tName)]
	eng.webSeedTracker.mu.RUnlock()
	if !registered {
		t.Fatalf("expected %q registered in webSeedTracker.known", tName)
	}

	droppedName, ok := eng.DropArchive(packed.InfoHashV2, packed.InfoHashV1, tName)
	if !ok || droppedName != tName {
		t.Fatalf("DropArchive = (%q, %v), want (%q, true)", droppedName, ok, tName)
	}
	eng.webSeedTracker.mu.RLock()
	_, stillRegistered := eng.webSeedTracker.known[strings.ToLower(tName)]
	eng.webSeedTracker.mu.RUnlock()
	if stillRegistered {
		t.Fatalf("expected DropArchive to evict %q from webSeedTracker.known", tName)
	}
}
