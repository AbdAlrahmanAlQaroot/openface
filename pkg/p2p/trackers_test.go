package p2p

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func TestLoadTrackersFileAndLimits(t *testing.T) {
	dir := t.TempDir()

	// 1. Valid file with comments, blank lines, CRLF, and duplicates.
	validPath := filepath.Join(dir, "trackers.txt")
	content := strings.Join([]string{
		"# OpenFace custom trackers",
		"",
		"  udp://tracker1.example.com:6969/announce  \r",
		"# Another comment",
		"https://tracker2.example.com:443/announce",
		"udp://tracker1.example.com:6969/announce", // duplicate ignored
		"   ",
	}, "\n")
	if err := os.WriteFile(validPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadTrackersFile(validPath)
	if err != nil {
		t.Fatalf("LoadTrackersFile: %v", err)
	}
	if len(got) != 2 || got[0] != "udp://tracker1.example.com:6969/announce" || got[1] != "https://tracker2.example.com:443/announce" {
		t.Fatalf("unexpected trackers from file: %v", got)
	}

	// 2. Exceeding 256 KiB bound fails closed.
	oversizePath := filepath.Join(dir, "huge.txt")
	huge := bytes.Repeat([]byte("# comment line padding\n"), (MaxTrackersFileBytes/20)+5)
	if err := os.WriteFile(oversizePath, huge, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTrackersFile(oversizePath); err == nil {
		t.Fatal("expected LoadTrackersFile to reject file exceeding 256 KiB")
	}

	// 3. Exceeding 128 trackers fails closed (128 succeeds, 129 fails).
	var lines128 []string
	for i := 1; i <= MaxTrackersCount; i++ {
		lines128 = append(lines128, fmt.Sprintf("udp://t%d.example.com:6969/announce", i))
	}
	path128 := filepath.Join(dir, "128.txt")
	if err := os.WriteFile(path128, []byte(strings.Join(lines128, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	if list, err := LoadTrackersFile(path128); err != nil || len(list) != MaxTrackersCount {
		t.Fatalf("expected 128 trackers to succeed, got len=%d err=%v", len(list), err)
	}

	path129 := filepath.Join(dir, "129.txt")
	lines129 := append(append([]string(nil), lines128...), "udp://t129.example.com:6969/announce")
	if err := os.WriteFile(path129, []byte(strings.Join(lines129, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTrackersFile(path129); err == nil {
		t.Fatal("expected 129 trackers to exceed MaxTrackersCount")
	}
}

func TestValidateTrackersSSRFAndDeduplication(t *testing.T) {
	// Valid public trackers deduplicate cleanly.
	got, err := ValidateTrackers([]string{
		"udp://tracker.openface.co:6969/announce",
		"HTTPS://Tracker.Example.org:443/announce",
		"https://tracker.example.org:443/announce",
		"",
	}, false)
	if err != nil {
		t.Fatalf("ValidateTrackers valid: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 deduplicated trackers, got %v", got)
	}

	// Blocked SSRF / unsafe trackers when allowLocal=false.
	blocked := []string{
		"http://tracker.example.com/announce",          // cleartext HTTP
		"udp://tracker.example.com/announce",           // missing UDP port
		"udp://127.0.0.1:6969/announce",                // loopback
		"https://127.0.0.1:443/announce",               // loopback HTTPS
		"udp://10.0.0.5:6969/announce",                 // RFC 1918 private
		"https://169.254.169.254/latest/meta-data/",    // AWS IMDS metadata
		"udp://169.254.169.254:6969/announce",          // metadata UDP
		"https://[fd00:ec2::254]/announce",             // AWS IPv6 IMDS
		"udp://localhost:6969/announce",                // localhost
		"https://nas.local/announce",                   // .local
		"https://metadata.google.internal/announce",    // .internal
		"udp://example.onion:6969/announce",            // .onion
		"udp://0177.0.0.1:6969/announce",               // non-canonical IPv4
		"https://user:pass@tracker.example/announce",   // credentials
		"udp://tracker.example:6969/announce\r\nEvil:", // control chars
		"ws://tracker.example/announce",                // unsupported scheme
	}
	for _, raw := range blocked {
		if _, err := ValidateTrackers([]string{raw}, false); err == nil {
			t.Errorf("SECURITY: ValidateTrackers(%q, allowLocal=false) succeeded, want rejection", raw)
		}
	}

	// allowLocal=true allows loopback for tests while STILL blocking cloud metadata & 0.0.0.0.
	if localOK, err := ValidateTrackers([]string{"udp://127.0.0.1:6969/announce", "https://127.0.0.1:8443/announce"}, true); err != nil || len(localOK) != 2 {
		t.Fatalf("expected allowLocal=true to accept loopback trackers, got=%v err=%v", localOK, err)
	}
	for _, alwaysBlocked := range []string{
		"udp://169.254.169.254:6969/announce",
		"https://169.254.169.254/announce",
		"udp://0.0.0.0:6969/announce",
		"udp://0177.0.0.1:6969/announce",
	} {
		if _, err := ValidateTrackers([]string{alwaysBlocked}, true); err == nil {
			t.Errorf("SECURITY: ValidateTrackers(%q, allowLocal=true) must still reject metadata/unspecified/non-canonical", alwaysBlocked)
		}
	}

	// NewEngine must reject unsafe trackers and unsafe proxy URLs without leaking credentials.
	if _, err := NewEngine(Config{
		DataDir:       t.TempDir(),
		DisableDHT:    true,
		ExtraTrackers: []string{"udp://169.254.169.254:6969/announce"},
	}); err == nil {
		t.Fatal("SECURITY: NewEngine accepted metadata IP in ExtraTrackers")
	}
	if _, err := NewEngine(Config{
		DataDir:    t.TempDir(),
		DisableDHT: true,
		ProxyURL:   "ftp://alice:SECRET_P2P_PW@127.0.0.1:21",
	}); err == nil {
		t.Fatal("NewEngine accepted unsupported proxy scheme")
	} else if strings.Contains(err.Error(), "SECRET_P2P_PW") {
		t.Fatalf("SECURITY: NewEngine error leaked proxy password: %v", err)
	}
}

func makeTestTorrentWithHFWebSeed(t *testing.T) (*torrentpack.PackResult, []byte) {
	t.Helper()
	payload := bytes.Repeat([]byte("M"), 32*1024)
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "model.safetensors",
			Size:    int64(len(payload)),
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(payload)), nil
			},
		},
	}, torrentpack.PackOptions{
		Name:        "Qwen--Qwen2.5-7B@rev1",
		PieceLength: 16 * 1024,
		WebSeeds: []string{
			"https://huggingface.co/Qwen/Qwen2.5-7B/resolve/rev1/",
			"https://openface.co/ws/model/Qwen/Qwen2.5-7B/rev1/",
		},
	})
	if err != nil {
		t.Fatalf("PackStream: %v", err)
	}
	return pack, payload
}

func TestEngineCustomTrackersAppendReplaceAndHFMirrorsPreserveInfoHash(t *testing.T) {
	pack, payload := makeTestTorrentWithHFWebSeed(t)

	// 1. Replacement trackers + HF mirrors on AddTorrentBytes & AddMagnet.
	customTr := "udp://custom-tracker.example.com:6969/announce"
	extraTr := "https://extra-tracker.example.com/announce"
	engReplace, err := NewEngine(Config{
		DataDir:       t.TempDir(),
		DisableDHT:    true,
		DisableUPnP:   true,
		Trackers:      []string{customTr},
		ExtraTrackers: []string{extraTr},
		HFMirrors:     []string{"https://hf-mirror.com/", "https://mirror.uni.edu/hf"},
	})
	if err != nil {
		t.Fatalf("NewEngine(replace): %v", err)
	}
	defer engReplace.Close()

	// Before adding torrents, TrackerStatuses reports configured trackers with TorrentCount=0.
	preStatuses := engReplace.TrackerStatuses()
	if len(preStatuses) != 2 ||
		preStatuses[0].URL != customTr || preStatuses[0].Source != "custom" || preStatuses[0].Status != "configured" ||
		preStatuses[1].URL != extraTr || preStatuses[1].Source != "extra" || preStatuses[1].Status != "configured" {
		t.Fatalf("unexpected pre-torrent TrackerStatuses: %+v", preStatuses)
	}

	tor, err := engReplace.AddTorrentBytes(pack.TorrentBytes)
	if err != nil {
		t.Fatalf("AddTorrentBytes: %v", err)
	}

	// Canonical InfoHash (both v1 and v2 from InfoBytes) MUST be preserved bit-for-bit!
	if gotV1 := strings.ToLower(tor.InfoHash().HexString()); gotV1 != strings.ToLower(pack.InfoHashV1) {
		t.Fatalf("canonical v1 InfoHash changed! got=%s want=%s", gotV1, pack.InfoHashV1)
	}
	mi := tor.Metainfo()
	sum1 := sha1.Sum(mi.InfoBytes)
	sum2 := sha256.Sum256(mi.InfoBytes)
	if hex.EncodeToString(sum1[:]) != strings.ToLower(pack.InfoHashV1) ||
		hex.EncodeToString(sum2[:]) != strings.ToLower(pack.InfoHashV2) {
		t.Fatalf("canonical InfoBytes mutated! sha1=%x sha256=%x want=(%s,%s)", sum1, sum2, pack.InfoHashV1, pack.InfoHashV2)
	}

	// Trackers must be ONLY [customTr, extraTr] (default trackers replaced!).
	var gotTrackers []string
	for _, tier := range mi.AnnounceList {
		gotTrackers = append(gotTrackers, tier...)
	}
	if len(gotTrackers) != 2 || gotTrackers[0] != customTr || gotTrackers[1] != extraTr {
		t.Fatalf("expected replaced trackers [%s, %s], got %v", customTr, extraTr, gotTrackers)
	}
	for _, tr := range gotTrackers {
		if strings.Contains(tr, "tracker.openface.co") {
			t.Fatalf("default tracker leaked when Config.Trackers replacement was set: %v", gotTrackers)
		}
	}

	// WebSeeds must include original HF + OpenFace WebSeeds PLUS expanded HF mirrors!
	wsSet := make(map[string]bool)
	for _, ws := range mi.UrlList {
		wsSet[ws] = true
	}
	for _, wantWS := range []string{
		"https://huggingface.co/Qwen/Qwen2.5-7B/resolve/rev1/",
		"https://openface.co/ws/model/Qwen/Qwen2.5-7B/rev1/",
		"https://hf-mirror.com/Qwen/Qwen2.5-7B/resolve/rev1/",
		"https://mirror.uni.edu/hf/Qwen/Qwen2.5-7B/resolve/rev1/",
	} {
		if !wsSet[wantWS] {
			t.Fatalf("missing expected WebSeed %q in UrlList: %v", wantWS, mi.UrlList)
		}
	}

	// TrackerStatuses now reports Status="active" and TorrentCount=1.
	postStatuses := engReplace.TrackerStatuses()
	if len(postStatuses) != 2 || postStatuses[0].TorrentCount != 1 || postStatuses[0].Status != "active" ||
		postStatuses[1].TorrentCount != 1 || postStatuses[1].Status != "active" {
		t.Fatalf("unexpected active TrackerStatuses: %+v", postStatuses)
	}

	// 2. Append mode (ExtraTrackers only) preserves default trackers + appends extra tracker,
	//    and works on SeedExistingLocalWith and AddMagnet too.
	dirAppend := t.TempDir()
	stageDir := filepath.Join(dirAppend, pack.Name)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stageDir, "model.safetensors"), payload, 0o644); err != nil {
		t.Fatal(err)
	}

	engAppend, err := NewEngine(Config{
		DataDir:       dirAppend,
		DisableDHT:    true,
		DisableUPnP:   true,
		ExtraTrackers: []string{extraTr},
		HFMirrors:     []string{"https://hf-mirror.com"},
	})
	if err != nil {
		t.Fatalf("NewEngine(append): %v", err)
	}
	defer engAppend.Close()

	seededTor, err := engAppend.SeedExistingLocalWith(pack.TorrentBytes, SeedLocalOptions{})
	if err != nil {
		t.Fatalf("SeedExistingLocalWith: %v", err)
	}
	seededMI := seededTor.Metainfo()
	hasDefault := false
	hasExtra := false
	for _, tier := range seededMI.AnnounceList {
		for _, tr := range tier {
			if tr == torrentpack.DefaultTrackers[0] {
				hasDefault = true
			}
			if tr == extraTr {
				hasExtra = true
			}
		}
	}
	if !hasDefault || !hasExtra {
		t.Fatalf("append mode missing default (%v) or extra (%v) tracker in %v", hasDefault, hasExtra, seededMI.AnnounceList)
	}

	// AddMagnet also expands HF mirror WebSeeds and appends ExtraTrackers.
	mag := "magnet:?xt=urn:btih:" + strings.Repeat("b", 40) +
		"&ws=https%3A%2F%2Fhuggingface.co%2Forg%2Frepo%2Fresolve%2Frev9%2F"
	magTor, err := engAppend.AddMagnet(mag)
	if err != nil {
		t.Fatalf("AddMagnet: %v", err)
	}
	magMI := magTor.Metainfo()
	foundMirrorInMagnet := false
	for _, ws := range magMI.UrlList {
		if ws == "https://hf-mirror.com/org/repo/resolve/rev9/" {
			foundMirrorInMagnet = true
		}
	}
	if !foundMirrorInMagnet {
		t.Fatalf("AddMagnet did not expand HF mirror WebSeed: %v", magMI.UrlList)
	}
}

func TestProbeTrackerBEP15UDPAndHTTPSAndSSRF(t *testing.T) {
	// 1. Public ProbeTracker blocks loopback, metadata, and cleartext HTTP trackers (SSRF guard).
	for _, bad := range []string{
		"udp://127.0.0.1:6969/announce",
		"udp://169.254.169.254:6969/announce",
		"https://127.0.0.1:8443/announce",
		"https://169.254.169.254/announce",
		"http://tracker.example.com/announce",
	} {
		res := ProbeTracker(context.Background(), bad, time.Second, "")
		if res.Reachable || res.Status != "blocked" {
			t.Errorf("SECURITY: ProbeTracker(%q) = %+v, want Reachable=false Status=blocked", bad, res)
		}
	}

	// 2. Real BEP-15 UDP mock tracker handshake tests.
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock udp tracker: %v", err)
	}
	defer pc.Close()

	var mode atomic.Int32 // 0=valid connect, 1=bad txid, 2=truncated, 3=bep15 error
	go func() {
		buf := make([]byte, 256)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if n < 16 {
				continue
			}
			protoID := binary.BigEndian.Uint64(buf[0:8])
			action := binary.BigEndian.Uint32(buf[8:12])
			txID := binary.BigEndian.Uint32(buf[12:16])
			if protoID != bep15ProtocolID || action != bep15ActionConnect {
				continue
			}
			switch mode.Load() {
			case 0: // Valid 16-byte BEP-15 connect response.
				var resp [16]byte
				binary.BigEndian.PutUint32(resp[0:4], bep15ActionConnect)
				binary.BigEndian.PutUint32(resp[4:8], txID)
				binary.BigEndian.PutUint64(resp[8:16], 0xdeadbeefcafebabe)
				_, _ = pc.WriteTo(resp[:], addr)
			case 1: // Mismatched transaction_id.
				var resp [16]byte
				binary.BigEndian.PutUint32(resp[0:4], bep15ActionConnect)
				binary.BigEndian.PutUint32(resp[4:8], txID^0x12345678)
				binary.BigEndian.PutUint64(resp[8:16], 0x1122334455667788)
				_, _ = pc.WriteTo(resp[:], addr)
			case 2: // Truncated 10-byte reply.
				var resp [10]byte
				binary.BigEndian.PutUint32(resp[0:4], bep15ActionConnect)
				binary.BigEndian.PutUint32(resp[4:8], txID)
				_, _ = pc.WriteTo(resp[:], addr)
			case 3: // BEP-15 error action (3).
				msg := "tracker overloaded"
				resp := make([]byte, 8+len(msg))
				binary.BigEndian.PutUint32(resp[0:4], bep15ActionError)
				binary.BigEndian.PutUint32(resp[4:8], txID)
				copy(resp[8:], msg)
				_, _ = pc.WriteTo(resp, addr)
			}
		}
	}()

	udpURL := "udp://" + pc.LocalAddr().String() + "/announce"

	// Valid BEP-15 connect succeeds.
	mode.Store(0)
	okRes := probeTracker(context.Background(), udpURL, 2*time.Second, "", true, nil)
	if !okRes.Reachable || okRes.Status != "bep15-connected" || okRes.Scheme != "udp" {
		t.Fatalf("BEP-15 valid connect failed: %+v", okRes)
	}

	// Mismatched transaction_id fails.
	mode.Store(1)
	badTxRes := probeTracker(context.Background(), udpURL, 2*time.Second, "", true, nil)
	if badTxRes.Reachable || !strings.Contains(badTxRes.Error, "transaction_id") {
		t.Fatalf("expected transaction_id mismatch failure, got %+v", badTxRes)
	}

	// Truncated reply fails.
	mode.Store(2)
	truncRes := probeTracker(context.Background(), udpURL, 2*time.Second, "", true, nil)
	if truncRes.Reachable || !strings.Contains(truncRes.Error, "truncated") {
		t.Fatalf("expected truncated reply failure, got %+v", truncRes)
	}

	// BEP-15 action=3 error fails cleanly with sanitized message.
	mode.Store(3)
	errRes := probeTracker(context.Background(), udpURL, 2*time.Second, "", true, nil)
	if errRes.Reachable || errRes.Status != "bep15-error" || !strings.Contains(errRes.Error, "tracker overloaded") {
		t.Fatalf("expected bep15-error failure, got %+v", errRes)
	}

	// 3. HTTPS tracker probe: HEAD 405 -> GET 400 fallback counts as reachable; 503 counts as unreachable.
	var httpsMode atomic.Int32
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch httpsMode.Load() {
		case 0: // HEAD 405 -> GET 400 (typical live opentracker/chihaya behavior without info_hash)
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, "d14:failure reason17:missing info_hashe")
		case 1: // HEAD 200 OK
			w.WriteHeader(http.StatusOK)
		case 2: // 503 Unavailable
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer tlsSrv.Close()

	httpsURL := tlsSrv.URL + "/announce"
	httpsMode.Store(0)
	hRes0 := probeTracker(context.Background(), httpsURL, 2*time.Second, "", true, tlsSrv.Client())
	if !hRes0.Reachable || hRes0.Status != "http-400" || hRes0.Scheme != "https" {
		t.Fatalf("HTTPS tracker HEAD->GET 400 probe failed: %+v", hRes0)
	}

	httpsMode.Store(1)
	hRes1 := probeTracker(context.Background(), httpsURL, 2*time.Second, "", true, tlsSrv.Client())
	if !hRes1.Reachable || hRes1.Status != "http-200" {
		t.Fatalf("HTTPS tracker HEAD 200 probe failed: %+v", hRes1)
	}

	httpsMode.Store(2)
	hRes2 := probeTracker(context.Background(), httpsURL, 2*time.Second, "", true, tlsSrv.Client())
	if hRes2.Reachable || hRes2.Status != "http-503" {
		t.Fatalf("HTTPS tracker 503 should not be reachable: %+v", hRes2)
	}
}

func TestSplitWebSeedProxyVsDirectP2PAndSOCKS5PeerDialer(t *testing.T) {
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}
	// 1. Split proxy: WebSeedProxyURL set, ProxyURL empty -> WebSeed traffic hits WebSeed proxy
	//    while P2P peer dialing remains direct!
	var connectMu sync.Mutex
	var connectTargets []string
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen split proxy: %v", err)
	}
	defer proxyLn.Close()
	go func() {
		for {
			c, err := proxyLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				br := bufio.NewReader(conn)
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				connectMu.Lock()
				connectTargets = append(connectTargets, req.Method+" "+req.Host)
				connectMu.Unlock()
				// Reply 502 cleanly after recording the CONNECT target so the test completes instantly.
				_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			}(c)
		}
	}()

	splitProxyURL := "http://" + proxyLn.Addr().String()
	engSplit, err := NewEngine(Config{
		DataDir:         t.TempDir(),
		DisableDHT:      true,
		DisableUPnP:     true,
		WebSeedProxyURL: splitProxyURL,
		ProxyURL:        "", // P2P stays direct!
	})
	if err != nil {
		t.Fatalf("NewEngine(split proxy): %v", err)
	}
	defer engSplit.Close()

	if !engSplit.directP2PDial || engSplit.socks5P2PActive {
		t.Fatalf("split-proxy mode must keep direct P2P dialing enabled: directP2P=%v socks5P2P=%v",
			engSplit.directP2PDial, engSplit.socks5P2PActive)
	}

	// Send a public HTTPS WebSeed request through engSplit.webTransport and verify it hits splitProxyURL!
	wsReq, _ := http.NewRequest(http.MethodGet, "https://public-webseed.example/weights.bin", nil)
	_, _ = engSplit.webTransport.RoundTrip(wsReq)

	connectMu.Lock()
	sawSplitConnect := false
	for _, target := range connectTargets {
		if target == "CONNECT public-webseed.example:443" {
			sawSplitConnect = true
		}
	}
	connectMu.Unlock()
	if !sawSplitConnect {
		t.Fatalf("expected WebSeed request to route via WebSeedProxyURL, observed proxy targets: %v", connectTargets)
	}

	// 2. Split P2P-only SOCKS5 proxy mode: ProxyURL=socks5h://..., WebSeedProxyURL="" ->
	//    disables direct peer dialing and routes TCP peers through SOCKS5, while keeping
	//    BEP-19 HTTP WebSeeds strictly direct (NEVER leaking into ProxyURL / --p2p-proxy)!
	var socksMu sync.Mutex
	var socksTargets []string
	socksLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock socks5: %v", err)
	}
	defer socksLn.Close()
	go func() {
		for {
			c, err := socksLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				var gh [2]byte
				if _, err := io.ReadFull(conn, gh[:]); err != nil || gh[0] != 0x05 {
					return
				}
				m := make([]byte, int(gh[1]))
				if _, err := io.ReadFull(conn, m); err != nil {
					return
				}
				_, _ = conn.Write([]byte{0x05, 0x00})
				var rh [4]byte
				if _, err := io.ReadFull(conn, rh[:]); err != nil {
					return
				}
				var dst string
				switch rh[3] {
				case 0x01:
					var b [4]byte
					_, _ = io.ReadFull(conn, b[:])
					dst = net.IP(b[:]).String()
				case 0x03:
					var l [1]byte
					_, _ = io.ReadFull(conn, l[:])
					dom := make([]byte, int(l[0]))
					_, _ = io.ReadFull(conn, dom)
					dst = string(dom)
				case 0x04:
					var b [16]byte
					_, _ = io.ReadFull(conn, b[:])
					dst = net.IP(b[:]).String()
				}
				var pb [2]byte
				_, _ = io.ReadFull(conn, pb[:])
				port := binary.BigEndian.Uint16(pb[:])
				socksMu.Lock()
				socksTargets = append(socksTargets, fmt.Sprintf("%s:%d", dst, port))
				socksMu.Unlock()
				// Accept CONNECT then close cleanly.
				_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0x00, 0x50})
			}(c)
		}
	}()

	socksProxyURL := "socks5h://" + socksLn.Addr().String()
	engSocks, err := NewEngine(Config{
		DataDir:     t.TempDir(),
		DisableDHT:  true,
		DisableUPnP: true,
		ProxyURL:    socksProxyURL,
	})
	if err != nil {
		t.Fatalf("NewEngine(socks5h): %v", err)
	}
	defer engSocks.Close()

	if engSocks.directP2PDial || !engSocks.socks5P2PActive {
		t.Fatalf("SOCKS5 P2P mode must disable direct peer dialing: directP2P=%v socks5P2P=%v",
			engSocks.directP2PDial, engSocks.socks5P2PActive)
	}

	// Verify BEP-19 WebSeed stays direct and does NOT leak through ProxyURL (--p2p-proxy).
	wsCtx, wsCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer wsCancel()
	wsReq2, _ := http.NewRequestWithContext(wsCtx, http.MethodGet, "https://direct-webseed-only.invalid/weights.bin", nil)
	_, _ = engSocks.webTransport.RoundTrip(wsReq2)

	// Verify socks5PeerDialer dials public peer via SOCKS5 and blocks private/metadata peers.
	parsedSocks, _ := fastfetch.ValidateProxyURL(socksProxyURL)
	rawDial, err := fastfetch.NewSOCKS5Dialer(parsedSocks, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	peerDialer := &socks5PeerDialer{network: "tcp", dial: rawDial, allowOnion: true}
	if _, err := peerDialer.Dial(context.Background(), "127.0.0.1:6881"); err == nil {
		t.Fatal("SECURITY: socks5PeerDialer allowed loopback peer 127.0.0.1:6881")
	}
	if _, err := peerDialer.Dial(context.Background(), "169.254.169.254:80"); err == nil {
		t.Fatal("SECURITY: socks5PeerDialer allowed metadata peer 169.254.169.254:80")
	}
	conn, err := peerDialer.Dial(context.Background(), "93.184.216.34:6881")
	if err != nil {
		t.Fatalf("socks5PeerDialer public peer dial failed: %v", err)
	}
	_ = conn.Close()

	socksMu.Lock()
	leakedWS := false
	sawPeer := false
	for _, target := range socksTargets {
		if target == "direct-webseed-only.invalid:443" {
			leakedWS = true
		}
		if target == "93.184.216.34:6881" {
			sawPeer = true
		}
	}
	socksMu.Unlock()
	if leakedWS {
		t.Fatalf("SECURITY: BEP-19 WebSeed leaked through P2P-only ProxyURL: observed %v", socksTargets)
	}
	if !sawPeer {
		t.Fatalf("expected TCP peer via SOCKS5, observed: %v", socksTargets)
	}

	// 3. Explicit global proxy mode (both ProxyURL and WebSeedProxyURL set, as produced by
	//    fastfetch.ResolveProxyConfig for --proxy): WebSeed DOES route through SOCKS5.
	engBoth, err := NewEngine(Config{
		DataDir:         t.TempDir(),
		DisableDHT:      true,
		DisableUPnP:     true,
		ProxyURL:        socksProxyURL,
		WebSeedProxyURL: socksProxyURL,
	})
	if err != nil {
		t.Fatalf("NewEngine(global socks5h): %v", err)
	}
	defer engBoth.Close()
	wsReq3, _ := http.NewRequest(http.MethodGet, "https://global-proxied-webseed.example/weights.bin", nil)
	_, _ = engBoth.webTransport.RoundTrip(wsReq3)

	socksMu.Lock()
	sawGlobalWS := false
	for _, target := range socksTargets {
		if target == "global-proxied-webseed.example:443" {
			sawGlobalWS = true
		}
	}
	socksMu.Unlock()
	if !sawGlobalWS {
		t.Fatalf("expected explicit WebSeedProxyURL to route via SOCKS5, observed: %v", socksTargets)
	}
}

type stubPacketConn struct {
	mu      sync.Mutex
	written []string
}

func (s *stubPacketConn) ReadFrom([]byte) (int, net.Addr, error) { return 0, nil, io.EOF }
func (s *stubPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	s.mu.Lock()
	s.written = append(s.written, addr.String())
	s.mu.Unlock()
	return len(p), nil
}
func (s *stubPacketConn) Close() error                       { return nil }
func (s *stubPacketConn) LocalAddr() net.Addr                { return &net.UDPAddr{IP: net.IPv4zero, Port: 0} }
func (s *stubPacketConn) SetDeadline(time.Time) error        { return nil }
func (s *stubPacketConn) SetReadDeadline(time.Time) error    { return nil }
func (s *stubPacketConn) SetWriteDeadline(time.Time) error   { return nil }

func TestSafeTrackerPacketConnBlocksPrivateAndMetadataIPs(t *testing.T) {
	inner := &stubPacketConn{}
	safePC := &safeTrackerPacketConn{PacketConn: inner}

	blockedAddrs := []net.Addr{
		nil,
		&net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 6969},
		&net.UDPAddr{IP: net.ParseIP("169.254.169.254"), Port: 6969},
		&net.UDPAddr{IP: net.ParseIP("10.0.0.1"), Port: 6969},
		&net.UDPAddr{IP: net.ParseIP("::1"), Port: 6969},
		&net.UDPAddr{IP: net.ParseIP("64:ff9b::a9fe:a9fe"), Port: 6969},
		&net.UDPAddr{IP: net.ParseIP("::ffff:169.254.169.254"), Port: 6969},
		&net.UDPAddr{IP: net.ParseIP("fd00:ec2::254"), Port: 6969},
		&net.UDPAddr{IP: net.ParseIP("0.0.0.0"), Port: 6969},
	}
	for _, addr := range blockedAddrs {
		if _, err := safePC.WriteTo([]byte("connect"), addr); err == nil {
			t.Fatalf("SECURITY: safeTrackerPacketConn.WriteTo allowed blocked addr %v", addr)
		}
	}

	inner.mu.Lock()
	if len(inner.written) != 0 {
		inner.mu.Unlock()
		t.Fatalf("SECURITY: blocked UDP packets reached inner PacketConn: %v", inner.written)
	}
	inner.mu.Unlock()

	allowedAddrs := []*net.UDPAddr{
		{IP: net.ParseIP("93.184.216.34"), Port: 6969},
		{IP: net.ParseIP("2606:4700:4700::1111"), Port: 6969},
	}
	for _, addr := range allowedAddrs {
		n, err := safePC.WriteTo([]byte("connect"), addr)
		if err != nil || n != len("connect") {
			t.Fatalf("safeTrackerPacketConn.WriteTo rejected public IP %v: n=%d err=%v", addr, n, err)
		}
	}

	inner.mu.Lock()
	gotWritten := append([]string(nil), inner.written...)
	inner.mu.Unlock()
	if len(gotWritten) != 2 {
		t.Fatalf("expected 2 public UDP packets forwarded, got %v", gotWritten)
	}
}

func TestProbeTrackerSkipsUDPWhenProxyActiveAndRedactsWebSeedErrors(t *testing.T) {
	t.Setenv("ALL_PROXY", "")
	t.Setenv("all_proxy", "")

	// 1. Explicit proxyURL skips UDP tracker probes immediately with zero DNS/UDP leak.
	for _, proxyURL := range []string{"socks5h://127.0.0.1:9050", "http://127.0.0.1:7890"} {
		t0 := time.Now()
		res := ProbeTracker(context.Background(), "udp://nonexistent-dns-leak-check.invalid:6969/announce", 2*time.Second, proxyURL)
		if res.Reachable || res.Status != "skipped" {
			t.Fatalf("SECURITY: ProbeTracker(udp, proxy=%q) = %+v, want Reachable=false Status=skipped", proxyURL, res)
		}
		if !strings.Contains(strings.ToLower(res.Error), "clearnet") {
			t.Fatalf("expected clearnet leak explanation in skipped probe error, got %q", res.Error)
		}
		if time.Since(t0) > 250*time.Millisecond {
			t.Fatalf("UDP skip took too long (%v), may have attempted DNS", time.Since(t0))
		}
	}

	// 2. Env ALL_PROXY=socks5h:// or socks5:// skips UDP tracker probes when proxyURL is empty.
	for _, envProxy := range []string{"socks5h://127.0.0.1:9050", "socks5://127.0.0.1:1080"} {
		t.Setenv("ALL_PROXY", envProxy)
		res := ProbeTracker(context.Background(), "udp://nonexistent-dns-leak-check.invalid:6969/announce", 2*time.Second, "")
		if res.Reachable || res.Status != "skipped" {
			t.Fatalf("SECURITY: ProbeTracker(udp, ALL_PROXY=%q) = %+v, want Reachable=false Status=skipped", envProxy, res)
		}
	}

	// 3. safeWebSeedRoundTripper redacts credentials and query tokens in blocked WebSeed URL errors.
	rt := safeWebSeedRoundTripper{}
	req, err := http.NewRequest(http.MethodGet, "https://alice:SECRET_WS_PW@public.example/weights.bin?sig=SECRET_WS_QUERY", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.RoundTrip(req); err == nil {
		t.Fatal("expected safeWebSeedRoundTripper to reject WebSeed URL with credentials")
	} else {
		for _, secret := range []string{"alice", "SECRET_WS_PW", "SECRET_WS_QUERY"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("SECURITY: safeWebSeedRoundTripper error leaked %q: %v", secret, err)
			}
		}
	}
}
