// Package p2p wraps github.com/anacrolix/torrent to provide native pure-Go BitTorrent,
// Mainline DHT, PEX, BEP-19 WebSeed, and exact per-file selective downloading for OpenFace.
package p2p

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	g "github.com/anacrolix/generics"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"golang.org/x/time/rate"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

// Config configures the embedded OpenFace BitTorrent P2P swarm client.
type Config struct {
	DataDir              string
	ListenPort           int           // 0 = ephemeral port
	Seed                 bool          // Continue seeding pieces back to the swarm
	DisableDHT           bool
	DisableWebSeeds      bool          // Disable BEP-19 HTTP WebSeeds (e.g. untrusted raw magnet pulls)
	MaxUploadBytesPerSec int64         // 0 = unlimited; caps peer upload bandwidth when > 0
	LatencyPadMin        time.Duration // Optional minimum outbound P2P/DHT RTT padding (0 = disabled)
	LatencyPadMax        time.Duration // Optional maximum outbound P2P/DHT RTT padding (0 = disabled)
}

// SwarmStats reports live telemetry from the embedded P2P engine.
type SwarmStats struct {
	ActiveTorrents int   `json:"active_torrents"`
	ConnectedPeers int   `json:"connected_peers"`
	BytesRead      int64 `json:"bytes_read"`
	BytesWritten   int64 `json:"bytes_written"`
}

// TorrentProgress captures live download/verification/seeding progress for a single torrent.
type TorrentProgress struct {
	InfoHash       string
	Name           string
	BytesCompleted int64
	TargetBytes    int64
	TotalBytes     int64
	ActivePeers    int
	Seeding        bool
}

// Engine manages native BitTorrent/DHT/WebSeed swarms inside OpenFace binaries.
type Engine struct {
	client    *torrent.Client
	dataDir   string
	extraLnrs []io.Closer

	// fsProbe records filesystem capabilities probed on DataDir at startup.
	// noSeekData is true only when SEEK_DATA failed so zero-value test Engines keep defaults.
	fsProbe    FSProbe
	noSeekData bool

	// localCompletion records which pieces of locally staged torrents were verified, so a
	// restart does not re-read them (see SeedLocalOptions). Opened on first use.
	localCompletionMu  sync.Mutex
	localCompletion    storage.PieceCompletion
	localCompletionErr error

	// defaultStorage and ownedStorages track storage.ClientImplCloser instances explicitly passed to
	// anacrolix/torrent (DefaultStorage and per-torrent SeedExistingLocal storage) so DropArchive
	// and Close() release their BoltDB (.torrent.db) handles cleanly on Windows and Unix.
	storageMu      sync.Mutex
	defaultStorage storage.ClientImplCloser
	ownedStorages  map[string]storage.ClientImplCloser
}

// localCompletionDirName is the directory under DataDir holding the persistent piece
// completion database for SeedExistingLocalWith.
const localCompletionDirName = ".openface-local-completion"

// NewEngine starts a pure-Go BitTorrent + Mainline DHT + WebSeed engine.
func NewEngine(cfg Config) (*Engine, error) {
	if cfg.DataDir == "" {
		cfg.DataDir = filepath.Join(os.TempDir(), "openface-p2p")
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return nil, err
	}

	fsProbe := ProbeDataDirFS(cfg.DataDir)
	if !fsProbe.SupportsSeekData {
		log.Printf("[openface-p2p] WARNING: %s does not support SEEK_DATA (%v); enabling ReadAt piece-hashing fallback and non-mmap file I/O",
			cfg.DataDir, fsProbe.SeekDataErr)
	}
	if !fsProbe.SupportsSparseFiles {
		if runtime.GOOS == "darwin" {
			log.Printf("[openface-p2p] WARNING: %s does not support sparse files (e.g. HFS+ or exFAT); in-progress large shards will allocate zeroed blocks on disk. Recommend APFS or a dynamic APFS .sparsebundle on external macOS drives (see docs/node-setup.md).",
				cfg.DataDir)
		} else {
			log.Printf("[openface-p2p] WARNING: %s does not support sparse files (e.g. exFAT/FAT32); in-progress large shards will allocate zeroed blocks on disk. Recommend ext4, XFS, Btrfs, or ZFS.",
				cfg.DataDir)
		}
	}

	tc := torrent.NewDefaultClientConfig()
	tc.DataDir = cfg.DataDir
	defaultStorage := newDefaultFileStorage(cfg.DataDir, fsProbe)
	tc.DefaultStorage = defaultStorage
	tc.Seed = cfg.Seed
	tc.NoDHT = cfg.DisableDHT
	tc.DisableWebseeds = cfg.DisableWebSeeds
	tc.ListenPort = cfg.ListenPort
	tc.HTTPUserAgent = "openface-p2p/1.0 (+https://openface.co)"

	// Tune BEP-19 WebSeed HTTP transport for high-throughput parallel range downloads while
	// enforcing post-DNS private/loopback/metadata IP blocking and HTTPS-only public targets
	// on every request and redirect hop (defeating WebSeed DNS-rebinding & 302 SSRF).
	baseWebTransport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           fastfetch.SafeDialContext(false),
		ForceAttemptHTTP2:     false,
		TLSNextProto:          make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   32,
		MaxConnsPerHost:       32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ReadBufferSize:        256 * 1024,
		WriteBufferSize:       64 * 1024,
		DisableCompression:    true,
	}
	tc.WebTransport = safeWebSeedRoundTripper{inner: baseWebTransport}

	hashers := runtime.NumCPU()
	if hashers < 2 {
		hashers = 2
	}
	if hashers > 4 {
		hashers = 4
	}
	// Bound per-torrent connections, peer reserve tables, request buffers, and disable unused
	// WebTorrent/WebRTC transports so multi-hundred-torrent seeders stay lean in RAM.
	tc.PieceHashersPerTorrent = hashers
	tc.EstablishedConnsPerTorrent = 28
	tc.HalfOpenConnsPerTorrent = 15
	tc.TotalHalfOpenConns = 60
	tc.TorrentPeersHighWater = 150
	tc.TorrentPeersLowWater = 30
	tc.MaxAllocPeerRequestDataPerConn = 256 << 10
	tc.DisableWebtorrent = true
	tc.DropMutuallyCompletePeers = true
	tc.DropDuplicatePeerIds = true
	if cfg.MaxUploadBytesPerSec > 0 {
		burst := int(cfg.MaxUploadBytesPerSec)
		if burst < 256*1024 {
			burst = 256 * 1024
		}
		tc.UploadRateLimiter = rate.NewLimiter(rate.Limit(cfg.MaxUploadBytesPerSec), burst)
	}

	padEnabled := cfg.LatencyPadMax > 0 || cfg.LatencyPadMin > 0
	padMin, padMax := cfg.LatencyPadMin, cfg.LatencyPadMax
	if padMax < padMin {
		padMax = padMin
	}
	if padEnabled {
		// Pad all UDP/uTP peer connections, Mainline DHT queries/replies, and UDP trackers.
		wrapPacket := func(network, addr string) (net.PacketConn, error) {
			pc, err := net.ListenPacket(network, addr)
			if err != nil {
				return nil, err
			}
			return newDelayPacketConn(pc, padMin, padMax), nil
		}
		tc.ListenPacket = wrapPacket
		tc.TrackerListenPacket = wrapPacket
		// Replace default unwrapped TCP sockets with latency-padded TCP dialer + listener below.
		tc.DisableTCP = true
	}

	cl, err := torrent.NewClient(tc)
	if err != nil {
		if defaultStorage != nil {
			_ = defaultStorage.Close()
		}
		return nil, fmt.Errorf("p2p: start client: %w", err)
	}

	eng := &Engine{
		client:         cl,
		dataDir:        cfg.DataDir,
		fsProbe:        fsProbe,
		noSeekData:     !fsProbe.SupportsSeekData,
		defaultStorage: defaultStorage,
		ownedStorages:  make(map[string]storage.ClientImplCloser),
	}
	if padEnabled {
		// Outgoing latency-padded TCP dialers (IPv4 + IPv6).
		cl.AddDialer(&delayTCPDialer{network: "tcp4", dialer: net.Dialer{Timeout: 15 * time.Second}, minD: padMin, maxD: padMax})
		cl.AddDialer(&delayTCPDialer{network: "tcp6", dialer: net.Dialer{Timeout: 15 * time.Second}, minD: padMin, maxD: padMax})
		// Incoming latency-padded TCP listener (falls back cleanly to ephemeral if ListenPort is busy).
		listenAddr := fmt.Sprintf(":%d", cfg.ListenPort)
		ln, lErr := net.Listen("tcp", listenAddr)
		if lErr != nil && cfg.ListenPort != 0 {
			ln, lErr = net.Listen("tcp", ":0")
		}
		if lErr == nil {
			dln := &delayTCPListener{Listener: ln, minD: padMin, maxD: padMax}
			eng.extraLnrs = append(eng.extraLnrs, dln)
			cl.AddListener(dln)
		}
	}
	return eng, nil
}

// DataDirFSProbe returns the filesystem capabilities detected for the engine's data directory.
func (e *Engine) DataDirFSProbe() FSProbe {
	if e == nil {
		return FSProbe{}
	}
	return e.fsProbe
}

// Close gracefully shuts down the embedded BitTorrent client.
func (e *Engine) Close() {
	if e == nil {
		return
	}
	for _, l := range e.extraLnrs {
		_ = l.Close()
	}
	if e.client != nil {
		e.client.Close()
	}
	e.storageMu.Lock()
	defStorage := e.defaultStorage
	e.defaultStorage = nil
	storages := e.ownedStorages
	e.ownedStorages = nil
	e.storageMu.Unlock()
	if defStorage != nil {
		_ = defStorage.Close()
	}
	for _, st := range storages {
		if st != nil {
			_ = st.Close()
		}
	}
	e.localCompletionMu.Lock()
	if e.localCompletion != nil {
		_ = e.localCompletion.Close()
		e.localCompletion = nil
	}
	e.localCompletionMu.Unlock()
}

func (e *Engine) trackStorage(infoHash string, st storage.ClientImplCloser) {
	if e == nil || st == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(infoHash))
	if key == "" {
		return
	}
	e.storageMu.Lock()
	if e.ownedStorages == nil {
		e.ownedStorages = make(map[string]storage.ClientImplCloser)
	}
	prev := e.ownedStorages[key]
	e.ownedStorages[key] = st
	e.storageMu.Unlock()
	if prev != nil && prev != st {
		_ = prev.Close()
	}
}

func (e *Engine) closeStorage(infoHash string) {
	if e == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(infoHash))
	if key == "" {
		return
	}
	e.storageMu.Lock()
	st := e.ownedStorages[key]
	delete(e.ownedStorages, key)
	e.storageMu.Unlock()
	if st != nil {
		_ = st.Close()
	}
}

// RepublishDHTRecord refreshes a pre-signed BEP-44 mutable DHT record through the
// engine's existing Mainline DHT server (requiring zero extra ports and zero private keys).
func (e *Engine) RepublishDHTRecord(ctx context.Context, rec *dhtkeep.Record) (int, error) {
	if e == nil || e.client == nil {
		return 0, fmt.Errorf("p2p: engine not running")
	}
	for _, ds := range e.client.DhtServers() {
		if wrapper, ok := ds.(torrent.AnacrolixDhtServerWrapper); ok && wrapper.Server != nil {
			return dhtkeep.PutRecord(ctx, wrapper.Server, rec)
		}
	}
	return 0, fmt.Errorf("p2p: no active Mainline DHT server")
}

// TorrentName parses a raw .torrent blob and returns its validated single-segment root directory name.
func TorrentName(raw []byte) (string, error) {
	mi, err := metainfo.Load(bytes.NewReader(raw))
	if err != nil {
		return "", fmt.Errorf("p2p: load metainfo: %w", err)
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return "", fmt.Errorf("p2p: unmarshal info: %w", err)
	}
	name := strings.TrimSpace(info.Name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return "", fmt.Errorf("p2p: unsafe torrent root name %q", info.Name)
	}
	return name, nil
}

// defaultTrackerTiers returns each DefaultTracker in its own BEP-12 tier so
// anacrolix/torrent announces to udp://tracker.openface.co:6969/announce and all
// backup public UDP trackers in parallel without mutating the torrent infohash.
func defaultTrackerTiers() [][]string {
	tiers := make([][]string, 0, len(torrentpack.DefaultTrackers))
	for _, tr := range torrentpack.DefaultTrackers {
		if strings.TrimSpace(tr) != "" {
			tiers = append(tiers, []string{tr})
		}
	}
	return tiers
}

// sanitizeMetaInfo strips untrusted root announce/announce-list trackers (which lie outside
// the infohash-verified info dict) and filters url-list WebSeeds to public HTTPS URLs only,
// preventing a hostile catalog or mirror from injecting SSRF targets or rogue tracker IP leaks.
func sanitizeMetaInfo(mi *metainfo.MetaInfo) {
	if mi == nil {
		return
	}
	mi.Announce = ""
	mi.AnnounceList = nil
	if len(mi.UrlList) > 0 {
		safe := make(metainfo.UrlList, 0, len(mi.UrlList))
		for _, raw := range mi.UrlList {
			if isSafePublicWebSeed(raw) {
				safe = append(safe, raw)
			}
		}
		mi.UrlList = safe
	}
}

type safeWebSeedRoundTripper struct {
	inner http.RoundTripper
}

func (rt safeWebSeedRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil || !isSafePublicWebSeed(req.URL.String()) {
		return nil, fmt.Errorf("p2p: blocked unsafe WebSeed URL %q", func() string {
			if req != nil && req.URL != nil {
				return req.URL.String()
			}
			return ""
		}())
	}
	return rt.inner.RoundTrip(req)
}

func isPrivateOrReservedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	// Block RFC 6598 CGNAT (100.64.0.0/10) alongside private/loopback/link-local/multicast/unspecified.
	if ip4 := ip.To4(); ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
		return true
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified()
}

func isSafePublicWebSeed(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return false
	}
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil && isPrivateOrReservedIP(ip) {
		return false
	}
	return true
}

func isSafePublicTracker(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "udp" && scheme != "https" {
		return false
	}
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil && isPrivateOrReservedIP(ip) {
		return false
	}
	return true
}

// SanitizeTorrentBytes strips untrusted root trackers and unsafe WebSeeds from a raw .torrent
// blob while preserving InfoBytes (and infohash_v1/infohash_v2) bit-for-bit, attaching
// OpenFace's default tracker roster for external BitTorrent clients and watch directories.
func SanitizeTorrentBytes(raw []byte) ([]byte, error) {
	mi, err := metainfo.Load(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("p2p: load metainfo: %w", err)
	}
	sanitizeMetaInfo(mi)
	tiers := defaultTrackerTiers()
	if len(tiers) > 0 {
		mi.Announce = tiers[0][0]
		mi.AnnounceList = tiers
	}
	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		return nil, fmt.Errorf("p2p: encode sanitized metainfo: %w", err)
	}
	return buf.Bytes(), nil
}

// sanitizeMagnetURI removes unsafe ws=/as= WebSeed parameters and non-public tr= trackers
// from a magnet URI before handing it to the embedded BitTorrent client.
func sanitizeMagnetURI(magnetURI string) string {
	trimmed := strings.TrimSpace(magnetURI)
	if !strings.HasPrefix(strings.ToLower(trimmed), "magnet:?") {
		return trimmed
	}
	q, err := url.ParseQuery(trimmed[len("magnet:?"):])
	if err != nil {
		return trimmed
	}
	if ws := q["ws"]; len(ws) > 0 {
		var safe []string
		for _, v := range ws {
			if isSafePublicWebSeed(v) {
				safe = append(safe, v)
			}
		}
		if len(safe) > 0 {
			q["ws"] = safe
		} else {
			delete(q, "ws")
		}
	}
	if as := q["as"]; len(as) > 0 {
		var safe []string
		for _, v := range as {
			if isSafePublicWebSeed(v) {
				safe = append(safe, v)
			}
		}
		if len(safe) > 0 {
			q["as"] = safe
		} else {
			delete(q, "as")
		}
	}
	if tr := q["tr"]; len(tr) > 0 {
		var safe []string
		for _, v := range tr {
			if isSafePublicTracker(v) {
				safe = append(safe, v)
			}
		}
		if len(safe) > 0 {
			q["tr"] = safe
		} else {
			delete(q, "tr")
		}
	}
	return "magnet:?" + q.Encode()
}

// AddTorrentBytes loads a canonical .torrent blob immediately (zero magnet metadata delay),
// strips untrusted root trackers / unsafe WebSeeds, and injects OpenFace's default tracker roster.
func (e *Engine) AddTorrentBytes(raw []byte) (*torrent.Torrent, error) {
	mi, err := metainfo.Load(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("p2p: load metainfo: %w", err)
	}
	sanitizeMetaInfo(mi)
	t, err := e.client.AddTorrent(mi)
	if err != nil {
		return nil, err
	}
	t.AddTrackers(defaultTrackerTiers())
	return t, nil
}

// AddMagnet joins a swarm by hybrid Magnet URI (stripping unsafe ws=/as=/tr= params)
// and merges OpenFace's default tracker roster at runtime.
func (e *Engine) AddMagnet(magnetURI string) (*torrent.Torrent, error) {
	t, err := e.client.AddMagnet(sanitizeMagnetURI(magnetURI))
	if err != nil {
		return nil, err
	}
	t.AddTrackers(defaultTrackerTiers())
	return t, nil
}

// SeedArchive adds an OpenFace archive (preferring raw .torrent bytes over magnet) and starts
// downloading/seeding it continuously via Mainline DHT + PEX + BEP-19 WebSeeds.
func (e *Engine) SeedArchive(torrentBytes []byte, magnetURI string) (*torrent.Torrent, error) {
	return e.SeedArchiveSlice(torrentBytes, magnetURI, nil)
}

// SeedArchiveSlice adds an OpenFace archive and selectively downloads/seeds ONLY the files
// listed in allowedPaths (normalized repo-relative paths) using per-file piece priorities
// (PiecePriorityNone on non-assigned files). Because canonical OpenFace .torrent files are
// BEP-47/BEP-52 piece-aligned, partial slice seeding wastes zero boundary bytes.
// When allowedPaths is empty, all files are downloaded and seeded (v0.1 full-archive mode).
func (e *Engine) SeedArchiveSlice(torrentBytes []byte, magnetURI string, allowedPaths map[string]bool) (*torrent.Torrent, error) {
	var t *torrent.Torrent
	var err error
	if len(torrentBytes) > 0 {
		t, err = e.AddTorrentBytes(torrentBytes)
	} else {
		t, err = e.AddMagnet(magnetURI)
	}
	if err != nil {
		return nil, err
	}
	// Copy allowedPaths so caller mutations never race with the info-ready goroutine.
	var allowCopy map[string]bool
	if len(allowedPaths) > 0 {
		allowCopy = make(map[string]bool, len(allowedPaths))
		for k, v := range allowedPaths {
			if v {
				allowCopy[strings.TrimPrefix(filepath.ToSlash(k), "/")] = true
			}
		}
	}
	go func() {
		select {
		case <-t.GotInfo():
		case <-t.Closed():
			return
		}
		if len(allowCopy) == 0 {
			t.DownloadAll()
			return
		}
		applySlicePriorities(t, allowCopy)
	}()
	return t, nil
}

// SeedExistingLocal loads a canonical .torrent blob backed by pre-existing local files
// (such as a zero-copy symlinked Hugging Face cache tree under DataDir/<torrentName>/)
// and verifies the local pieces in-place for immediate seeding without downloading or
// overwriting any upstream cache files.
func (e *Engine) SeedExistingLocal(torrentBytes []byte) (*torrent.Torrent, error) {
	return e.SeedExistingLocalWith(torrentBytes, SeedLocalOptions{})
}

// SeedLocalOptions controls how much of a staged local torrent SeedExistingLocalWith re-reads
// before seeding. The zero value verifies every piece, as SeedExistingLocal always has.
type SeedLocalOptions struct {
	// TrustRecordedCompletion keeps piece verification results in a database under DataDir
	// and, on later runs, skips re-hashing the pieces it records as complete (their files must
	// still exist with the right sizes). Set it only when the caller has re-established in
	// this run that the staged files are the content those pieces were verified from, as
	// seed-hf-cache does by re-packing every snapshot before seeding it.
	TrustRecordedCompletion bool
	// Prehashed marks every piece complete without reading any data. Set it only when the
	// caller itself hashed exactly these staged files into this torrent's info dictionary
	// (its own pack result has the same infohash), so a verify pass would only repeat those
	// reads. Implies TrustRecordedCompletion.
	Prehashed bool
	// ClearRecordedCompletion deletes any previously recorded piece completion for this
	// torrent in the local completion database, verifies every piece from disk, and records
	// ONLY the freshly verified pieces so subsequent unchanged restarts can safely skip
	// re-hashing. Takes precedence over TrustRecordedCompletion and Prehashed.
	ClearRecordedCompletion bool
}

// SeedExistingLocalWith is SeedExistingLocal with control over re-verification (see
// SeedLocalOptions). It returns once every piece not already known to be complete has
// been verified.
func (e *Engine) SeedExistingLocalWith(torrentBytes []byte, opts SeedLocalOptions) (*torrent.Torrent, error) {
	mi, err := metainfo.Load(bytes.NewReader(torrentBytes))
	if err != nil {
		return nil, fmt.Errorf("p2p: load metainfo: %w", err)
	}
	sanitizeMetaInfo(mi)
	spec, err := torrent.TorrentSpecFromMetaInfoErr(mi)
	if err != nil {
		return nil, fmt.Errorf("p2p: build torrent spec: %w", err)
	}
	// Use a dedicated read-preserving storage backend that safely follows our staged
	// zero-copy symlinks into ~/.cache/huggingface/hub/blobs without touching permissions,
	// mmap, .part renames, or files inside the original HF cache directory.
	fileOpts := storage.NewFileClientOpts{
		ClientBaseDir:                 e.dataDir,
		DisableMmap:                   true,
		KeepFileModes:                 true,
		FollowSymlinksOutOfTorrentDir: true,
		UsePartFiles:                  g.Some(false),
	}
	trusted := false
	if opts.ClearRecordedCompletion {
		if pc, err := e.openLocalCompletion(); err == nil {
			if clearErr := clearTorrentCompletion(pc, mi, spec); clearErr == nil {
				fileOpts.PieceCompletion = pc
			}
		}
	} else if opts.TrustRecordedCompletion || opts.Prehashed {
		// Without the database (another process holds it) this falls back to verifying
		// everything, the default behaviour.
		if pc, err := e.openLocalCompletion(); err == nil {
			if opts.Prehashed {
				if err := markAllPiecesComplete(pc, mi, spec); err != nil {
					return nil, err
				}
			}
			fileOpts.PieceCompletion = pc
			trusted = true
		}
	} else if e.localCompletionExists() {
		// Untrusted verification while a local completion database already exists: wipe any
		// stale completion records for this torrent so a later trusted run never trusts stale
		// pieces, and record only the freshly verified pieces.
		if pc, err := e.openLocalCompletion(); err == nil {
			if clearErr := clearTorrentCompletion(pc, mi, spec); clearErr == nil {
				fileOpts.PieceCompletion = pc
			}
		}
	}
	localStorage := storage.NewFileOpts(fileOpts)
	if e.noSeekData {
		localStorage = wrapNoSeekDataStorage(localStorage)
	}
	spec.Storage = localStorage
	t, isNew, err := e.client.AddTorrentSpec(spec)
	if err != nil {
		_ = localStorage.Close()
		return nil, err
	}
	if isNew {
		e.trackStorage(t.InfoHash().HexString(), localStorage)
	} else {
		_ = localStorage.Close()
	}
	t.AddTrackers(defaultTrackerTiers())
	<-t.GotInfo()
	// Ensure zero files are queued for download (pure verification & seeding).
	for _, f := range t.Files() {
		f.SetPriority(torrent.PiecePriorityNone)
	}
	if !trusted {
		t.VerifyData()
		return t, nil
	}
	// Verify only what the database does not record as complete.
	for i := 0; i < t.NumPieces(); i++ {
		if t.PieceState(i).Complete {
			continue
		}
		if err := t.Piece(i).VerifyData(); err != nil {
			break // torrent closed
		}
	}
	return t, nil
}

// localCompletionExists reports whether this engine has opened or already has a local
// completion database directory under DataDir.
func (e *Engine) localCompletionExists() bool {
	if e == nil {
		return false
	}
	e.localCompletionMu.Lock()
	opened := e.localCompletion != nil
	e.localCompletionMu.Unlock()
	if opened {
		return true
	}
	_, err := os.Stat(filepath.Join(e.dataDir, localCompletionDirName))
	return err == nil
}

// ClearLocalCompletion removes any recorded piece completion state for the given torrent
// infohashes from the engine's local completion database (if present).
func (e *Engine) ClearLocalCompletion(infoHashV2, infoHashV1 string) {
	if e == nil || !e.localCompletionExists() {
		return
	}
	pc, err := e.openLocalCompletion()
	if err != nil {
		return
	}
	clearCompletionByHashes(pc, infoHashV2, infoHashV1)
}

// ClearLocalCompletionDir removes any recorded piece completion state for the given torrent
// infohashes from the local completion database under dataDir, if it already exists.
func ClearLocalCompletionDir(dataDir, infoHashV2, infoHashV1 string) {
	dir := filepath.Join(dataDir, localCompletionDirName)
	if _, err := os.Stat(dir); err != nil {
		return
	}
	pc, err := storage.NewBoltPieceCompletion(dir)
	if err != nil {
		return
	}
	defer pc.Close()
	clearCompletionByHashes(pc, infoHashV2, infoHashV1)
}

// openLocalCompletion opens the persistent piece completion database once per Engine.
func (e *Engine) openLocalCompletion() (storage.PieceCompletion, error) {
	e.localCompletionMu.Lock()
	defer e.localCompletionMu.Unlock()
	if e.localCompletionErr != nil {
		return nil, e.localCompletionErr
	}
	if e.localCompletion == nil {
		dir := filepath.Join(e.dataDir, localCompletionDirName)
		// Private like the other OpenFace caches; NewBoltPieceCompletion would create it 0750.
		if err := os.MkdirAll(dir, 0o700); err != nil {
			e.localCompletionErr = fmt.Errorf("p2p: create local piece completion dir: %w", err)
			return nil, e.localCompletionErr
		}
		pc, err := storage.NewBoltPieceCompletion(dir)
		if err != nil {
			e.localCompletionErr = fmt.Errorf("p2p: open local piece completion: %w", err)
			return nil, e.localCompletionErr
		}
		e.localCompletion = pc
	}
	// Every caller gets the wrapper: torrent storage must never see the raw database.
	return readOnlyDataCompletion{e.localCompletion}, nil
}

// readOnlyDataCompletion is how torrent storage sees the shared completion database.
//
// Persistent reports false, which in anacrolix/torrent only means "don't fsync the data files
// when a piece completes": local seeding never writes those files. On Unix that flush is a
// wasted fsync per verified piece; on Windows it opens each file for writing, which fails on
// read-only data (a read-only bind mount, a shared model archive) and logs a warning per
// piece. The state itself is still saved.
//
// Close is a no-op because the database is shared by every staged torrent; Engine.Close
// closes it.
type readOnlyDataCompletion struct {
	storage.PieceCompletion
}

func (readOnlyDataCompletion) Persistent() bool { return false }

func (readOnlyDataCompletion) Close() error { return nil }

func (r readOnlyDataCompletion) DeleteTorrent(ih metainfo.Hash) error {
	if d, ok := r.PieceCompletion.(storage.PieceCompletionTorrentDeleter); ok {
		return d.DeleteTorrent(ih)
	}
	return nil
}

func torrentStorageInfoHash(spec *torrent.TorrentSpec) (metainfo.Hash, error) {
	ih := spec.InfoHash
	if ih.IsZero() {
		if !spec.InfoHashV2.Ok {
			return metainfo.Hash{}, fmt.Errorf("p2p: torrent has no infohash")
		}
		ih = *spec.InfoHashV2.Value.ToShort()
	}
	return ih, nil
}

func clearTorrentCompletion(pc storage.PieceCompletion, mi *metainfo.MetaInfo, spec *torrent.TorrentSpec) error {
	ih, err := torrentStorageInfoHash(spec)
	if err != nil {
		return err
	}
	if d, ok := pc.(storage.PieceCompletionTorrentDeleter); ok {
		if err := d.DeleteTorrent(ih); err != nil {
			return fmt.Errorf("p2p: clear local piece completion: %w", err)
		}
		if spec.InfoHashV2.Ok {
			v2Short := *spec.InfoHashV2.Value.ToShort()
			if v2Short != ih {
				if err := d.DeleteTorrent(v2Short); err != nil {
					return fmt.Errorf("p2p: clear local v2 piece completion: %w", err)
				}
			}
		}
		return nil
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return fmt.Errorf("p2p: unmarshal info: %w", err)
	}
	for i := 0; i < info.NumPieces(); i++ {
		if err := pc.Set(metainfo.PieceKey{InfoHash: ih, Index: i}, g.None[bool]()); err != nil {
			return fmt.Errorf("p2p: clear piece %d completion: %w", i, err)
		}
	}
	return nil
}

func clearCompletionByHashes(pc storage.PieceCompletion, infoHashV2, infoHashV1 string) {
	deleter, ok := pc.(storage.PieceCompletionTorrentDeleter)
	if !ok {
		return
	}
	var seen []metainfo.Hash
	deleteHex := func(raw string) {
		s := strings.ToLower(strings.TrimSpace(raw))
		if len(s) == 64 {
			s = s[:40]
		}
		if len(s) != 40 {
			return
		}
		b, err := hex.DecodeString(s)
		if err != nil || len(b) != 20 {
			return
		}
		var h metainfo.Hash
		copy(h[:], b)
		for _, prev := range seen {
			if prev == h {
				return
			}
		}
		seen = append(seen, h)
		_ = deleter.DeleteTorrent(h)
	}
	deleteHex(infoHashV1)
	deleteHex(infoHashV2)
}

// markAllPiecesComplete records every piece of the torrent as complete in pc, under the
// infohash anacrolix/torrent keys storage by (the v1 infohash when present).
func markAllPiecesComplete(pc storage.PieceCompletion, mi *metainfo.MetaInfo, spec *torrent.TorrentSpec) error {
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return fmt.Errorf("p2p: unmarshal info: %w", err)
	}
	ih, err := torrentStorageInfoHash(spec)
	if err != nil {
		return err
	}
	for i := 0; i < info.NumPieces(); i++ {
		if err := pc.Set(metainfo.PieceKey{InfoHash: ih, Index: i}, g.Some(true)); err != nil {
			return fmt.Errorf("p2p: record piece %d complete: %w", i, err)
		}
	}
	return nil
}

// DropArchive stops seeding/downloading an active torrent cleanly and releases its handles.
// Matches by v1/v2 infohash or canonical torrent root name, returning the torrent root name if dropped.
func (e *Engine) DropArchive(infoHashV2, infoHashV1, torrentName string) (string, bool) {
	if e == nil || e.client == nil {
		return "", false
	}
	wantV2 := strings.ToLower(strings.TrimSpace(infoHashV2))
	wantV1 := strings.ToLower(strings.TrimSpace(infoHashV1))
	wantName := strings.TrimSpace(torrentName)
	for _, t := range e.client.Torrents() {
		ih := strings.ToLower(t.InfoHash().HexString())
		name := t.Name()
		matched := (wantV1 != "" && ih == wantV1) ||
			(wantV2 != "" && len(ih) == 40 && strings.HasPrefix(wantV2, ih)) ||
			(wantName != "" && name == wantName)
		if matched {
			t.Drop()
			e.closeStorage(ih)
			return name, true
		}
	}
	return "", false
}

// applySlicePriorities enables Normal priority on assigned slice files and None on all others
// (including BEP-47 .pad alignment files).
func applySlicePriorities(t *torrent.Torrent, allowed map[string]bool) int {
	selected := 0
	rootPrefix := strings.Trim(filepath.ToSlash(t.Name()), "/")
	for _, f := range t.Files() {
		dp := normalizeTorrentRelPath(rootPrefix, f.DisplayPath())
		if isPadPath(dp) || !allowed[dp] {
			f.SetPriority(torrent.PiecePriorityNone)
			continue
		}
		f.SetPriority(torrent.PiecePriorityNormal)
		f.Download()
		selected++
	}
	return selected
}

func normalizeTorrentRelPath(rootName, displayPath string) string {
	dp := strings.TrimPrefix(filepath.ToSlash(displayPath), "/")
	if rootName != "" && strings.HasPrefix(dp, rootName+"/") {
		dp = strings.TrimPrefix(dp, rootName+"/")
	}
	return dp
}

func isPadPath(rel string) bool {
	return rel == ".pad" || strings.HasPrefix(rel, ".pad/") || strings.Contains(rel, "/.pad/")
}

// FetchFile implements hfproxy.P2PFileFetcher: selectively downloads ONLY relPath from a
// multi-file OpenFace torrent (leveraging BEP-52 piece padding for exact zero-waste alignment)
// and writes the verified bytes atomically to destPath.
func (e *Engine) FetchFile(ctx context.Context, entry *catalog.Entry, relPath, destPath string) error {
	return e.FetchFileWithTorrent(ctx, entry, nil, relPath, destPath)
}

// FetchFileWithTorrent selectively downloads ONLY relPath, preferring raw .torrent bytes
// (zero magnet metadata latency) when available and falling back to MagnetURI.
func (e *Engine) FetchFileWithTorrent(ctx context.Context, entry *catalog.Entry, torrentBytes []byte, relPath, destPath string) error {
	if entry == nil || (len(torrentBytes) == 0 && entry.Manifest.MagnetURI == "") {
		return fmt.Errorf("p2p: missing torrent blob and magnet URI")
	}

	var t *torrent.Torrent
	var err error
	if len(torrentBytes) > 0 {
		t, err = e.AddTorrentBytes(torrentBytes)
	} else {
		t, err = e.AddMagnet(entry.Manifest.MagnetURI)
	}
	if err != nil {
		return err
	}

	// Bound metadata lookup so firewalled networks fall back to 16x parallel HTTP WebSeed quickly.
	metaCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	select {
	case <-t.GotInfo():
	case <-metaCtx.Done():
		return fmt.Errorf("p2p: metadata lookup timed out (falling back to parallel WebSeed)")
	}

	normTarget := strings.TrimPrefix(filepath.ToSlash(relPath), "/")
	rootPrefix := strings.Trim(filepath.ToSlash(t.Name()), "/")
	var matched *torrent.File
	for _, f := range t.Files() {
		dp := normalizeTorrentRelPath(rootPrefix, f.DisplayPath())
		if dp == normTarget || strings.TrimPrefix(filepath.ToSlash(f.DisplayPath()), "/") == normTarget {
			matched = f
		} else {
			f.SetPriority(torrent.PiecePriorityNone)
		}
	}
	if matched == nil {
		return fmt.Errorf("p2p: file %q not found in torrent %s", relPath, t.Name())
	}

	matched.SetPriority(torrent.PiecePriorityNormal)
	matched.Download()

	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(destPath), ".openface-p2p-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := out.Name()
	_ = out.Chmod(0o644)
	defer func() { _ = os.Remove(tmpPath) }()

	reader := matched.NewReader()
	defer reader.Close()
	reader.SetReadahead(4 * 1024 * 1024)

	var expectedSHA string
	for _, fe := range entry.Manifest.Files {
		if strings.TrimPrefix(filepath.ToSlash(fe.Path), "/") == normTarget {
			expectedSHA = fe.SHA256
			break
		}
	}
	hasher := sha256.New()
	copyErrCh := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.MultiWriter(out, hasher), reader)
		copyErrCh <- err
	}()

	select {
	case <-ctx.Done():
		_ = reader.Close()
		<-copyErrCh
		_ = out.Close()
		return ctx.Err()
	case err := <-copyErrCh:
		closeErr := out.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	if expectedSHA != "" && !strings.EqualFold(hex.EncodeToString(hasher.Sum(nil)), expectedSHA) {
		return fmt.Errorf("p2p: SHA-256 verification failed for %s", relPath)
	}
	return os.Rename(tmpPath, destPath)
}

// MatchFileGlobs reports whether relPath matches any case-insensitive glob pattern
// (checked against both the full repo-relative path and its base filename).
func MatchFileGlobs(relPath string, globs []string) bool {
	if len(globs) == 0 {
		return true
	}
	norm := strings.ToLower(strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(relPath)), "/"))
	base := path.Base(norm)
	for _, raw := range globs {
		pat := strings.ToLower(strings.TrimSpace(raw))
		if pat == "" {
			continue
		}
		if norm == pat || base == pat {
			return true
		}
		if ok, _ := path.Match(pat, norm); ok {
			return true
		}
		if ok, _ := path.Match(pat, base); ok {
			return true
		}
	}
	return false
}

// DownloadRepo downloads an entire repository via P2P + WebSeed swarming with live progress callbacks.
func (e *Engine) DownloadRepo(ctx context.Context, torrentBytes []byte, magnetURI string, onProgress func(done, total int64, peers int)) (*torrent.Torrent, error) {
	return e.DownloadRepoFiltered(ctx, torrentBytes, magnetURI, nil, onProgress)
}

// DownloadRepoFiltered downloads either all files (when includeGlobs is empty) or strictly the
// subset of piece-aligned files matching includeGlobs (ideal for grabbing a single .gguf quant
// from a multi-hundred-GB repository).
func (e *Engine) DownloadRepoFiltered(ctx context.Context, torrentBytes []byte, magnetURI string, includeGlobs []string, onProgress func(done, total int64, peers int)) (*torrent.Torrent, error) {
	if len(includeGlobs) == 0 {
		return e.DownloadRepoMatching(ctx, torrentBytes, magnetURI, nil, "", onProgress)
	}
	return e.DownloadRepoMatching(ctx, torrentBytes, magnetURI, func(dp string) bool {
		return MatchFileGlobs(dp, includeGlobs)
	}, fmt.Sprintf("--include %v", includeGlobs), onProgress)
}

// filePiecesAllComplete reports whether every piece spanning f has passed cryptographic
// hash verification and completed storage MarkComplete (including .part file promotion).
// Unlike f.BytesCompleted() — which counts unverified dirty chunks — this returns true
// strictly after verification and promotion finish.
func filePiecesAllComplete(t *torrent.Torrent, f *torrent.File) bool {
	if f.Length() == 0 {
		return true
	}
	begin, end := f.BeginPieceIndex(), f.EndPieceIndex()
	for i := begin; i < end; i++ {
		if !t.PieceState(i).Complete {
			return false
		}
	}
	return true
}

// DownloadRepoMatching downloads either all files (when matchFn is nil) or strictly the subset of
// piece-aligned files for which matchFn(normalizedRelPath) returns true.
func (e *Engine) DownloadRepoMatching(ctx context.Context, torrentBytes []byte, magnetURI string, matchFn func(relPath string) bool, filterDesc string, onProgress func(done, total int64, peers int)) (*torrent.Torrent, error) {
	var t *torrent.Torrent
	var err error
	if len(torrentBytes) > 0 {
		t, err = e.AddTorrentBytes(torrentBytes)
	} else {
		t, err = e.AddMagnet(magnetURI)
	}
	if err != nil {
		return nil, err
	}

	select {
	case <-t.GotInfo():
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	var selectedFiles []*torrent.File
	var total int64
	if matchFn == nil {
		t.DownloadAll()
		total = t.Length()
	} else {
		rootPrefix := strings.Trim(filepath.ToSlash(t.Name()), "/")
		for _, f := range t.Files() {
			dp := normalizeTorrentRelPath(rootPrefix, f.DisplayPath())
			if isPadPath(dp) || !matchFn(dp) {
				f.SetPriority(torrent.PiecePriorityNone)
				continue
			}
			f.SetPriority(torrent.PiecePriorityNormal)
			f.Download()
			selectedFiles = append(selectedFiles, f)
			total += f.Length()
		}
		if len(selectedFiles) == 0 {
			t.Drop()
			if filterDesc == "" {
				filterDesc = "filter"
			}
			return nil, fmt.Errorf("p2p: no files in %s matched %s", t.Name(), filterDesc)
		}
	}

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		var done int64
		allVerified := true
		if matchFn == nil {
			done = t.BytesCompleted()
			if total > 0 {
				allVerified = t.Complete().Bool()
			}
		} else {
			for _, f := range selectedFiles {
				done += f.BytesCompleted()
				if !filePiecesAllComplete(t, f) {
					allVerified = false
				}
			}
		}
		if onProgress != nil {
			onProgress(done, total, t.Stats().ActivePeers)
		}
		if done >= total && allVerified {
			return t, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// Stats aggregates live P2P swarm activity across the engine lifetime.
// BytesRead and BytesWritten come from the client-level monotonic ConnStats counters so
// torrent evictions or removals never cause counter drops or double-counting.
func (e *Engine) Stats() SwarmStats {
	var st SwarmStats
	if e == nil || e.client == nil {
		return st
	}
	torrents := e.client.Torrents()
	st.ActiveTorrents = len(torrents)
	for _, t := range torrents {
		st.ConnectedPeers += t.Stats().ActivePeers
	}
	cs := e.client.ConnStats()
	st.BytesRead = cs.BytesReadData.Int64()
	st.BytesWritten = cs.BytesWrittenData.Int64()
	return st
}

// Progress returns live download, verification, and seeding progress per active torrent.
// For partial slice torrents, TargetBytes reflects only the assigned non-padding files.
func (e *Engine) Progress() []TorrentProgress {
	if e == nil || e.client == nil {
		return nil
	}
	torrents := e.client.Torrents()
	out := make([]TorrentProgress, 0, len(torrents))
	for _, t := range torrents {
		tp := TorrentProgress{
			InfoHash:    strings.ToLower(t.InfoHash().HexString()),
			Name:        t.Name(),
			ActivePeers: t.Stats().ActivePeers,
		}
		if t.Info() != nil {
			tp.TotalBytes = t.Length()
			rootPrefix := strings.Trim(filepath.ToSlash(t.Name()), "/")
			var done, target int64
			allVerified := true
			for _, f := range t.Files() {
				dp := normalizeTorrentRelPath(rootPrefix, f.DisplayPath())
				if isPadPath(dp) {
					continue
				}
				if f.Priority() == torrent.PiecePriorityNone {
					continue
				}
				done += f.BytesCompleted()
				target += f.Length()
				if !filePiecesAllComplete(t, f) {
					allVerified = false
				}
			}
			if target == 0 && tp.TotalBytes > 0 {
				done = t.BytesCompleted()
				target = tp.TotalBytes
				allVerified = t.Complete().Bool()
			}
			tp.BytesCompleted = done
			tp.TargetBytes = target
			tp.Seeding = target > 0 && done >= target && allVerified
		}
		out = append(out, tp)
	}
	return out
}
