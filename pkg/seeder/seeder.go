// Package seeder implements OpenFace's self-healing "Endangered First" community seeder.
// It queries the Swarm Health API for under-replicated high-priority AI models and datasets,
// enforces the operator's STORAGE_BUDGET, adopts whole repos when they fit (v0.1 compatible),
// adopts piece-aligned endangered slices when large multi-TB archives exceed remaining budget (v0.2),
// and automatically swaps heavily over-replicated repos (>25 seeders) to rescue endangered Tier-0
// archives (<3 seeders)—without ever remotely wiping delisted archives from volunteer disks.
package seeder

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anacrolix/torrent/metainfo"

	"github.com/openface-ai/openface/pkg/bencode"
	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/syndicate"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

const (
	DefaultOverReplicatedThreshold = 25
	DefaultEndangeredThreshold     = 3
	DefaultMinHoldDuration         = 30 * time.Minute
	DefaultMinFreeDiskBytes        = int64(10 << 30) // 10 GiB safety floor (used by CLI defaults)

	catalogSnapshotRefreshInterval = 6 * time.Hour
	catalogSnapshotRefreshJitter   = 60 * time.Minute
	maxCatalogTorrentFetchBytes    = int64(2 << 20)  // 2 MiB hard bound on /api/v1/snapshot/catalog.torrent
	maxCatalogDHTPointerFetchBytes = int64(64 << 10) // 64 KiB hard bound on /api/v1/dht/catalog
	catalogSnapshotTorrentFilename = "catalog-snapshot.torrent"
)

// Config controls how a volunteer node participates in the OpenFace survival swarm.
type Config struct {
	PeerID                  string
	Region                  string
	CatalogAPI              string          // e.g. "https://openface.co" or "http://openface-api:8080"
	Mirrors                 []string        // Optional failover mirror base URLs (defaults to official HTTPS mirrors when CatalogAPI is https://openface.co)
	DataDir                 string          // Local storage directory for archived repos & manifests
	WatchDir                string          // Optional BitTorrent client watch directory for .torrent auto-load
	StorageBudget           int64           // Max bytes this volunteer node commits to seeding
	Strategy                string          // "endangered-first" (default) or "tier0-only"
	PollInterval            time.Duration   // How often to rebalance and send swarm heartbeats
	EnableEmbeddedP2P       bool            // Run native BitTorrent/DHT/WebSeed engine directly in-process
	ListenPort              int             // BitTorrent listen port (0 = ephemeral)
	MaxUploadBytesPerSec    int64           // Optional upload bandwidth cap per second (0 = unlimited)
	MaxDownloadBytesPerSec  int64           // Optional download bandwidth cap per second (0 = unlimited)
	BandwidthSchedule       string          // Optional Quiet Hours schedule (e.g. "23:00-07:00=unlimited,07:00-23:00=5MB")
	PinnedRepos             []string        // Repos prioritized for adoption and protected from rebalance eviction
	ModelsOnly              bool            // When true, skip non-model archives unless explicitly pinned
	OnlyOrgs                []string        // Optional org allowlist (skip other orgs unless explicitly pinned)
	ExcludePatterns         []string        // Optional glob/prefix patterns excluding matching repos unless pinned
	MinFreeDiskBytes        int64           // Disk-free safety floor in bytes (0 disables; CLI defaults to 10GB)
	DisableUPnP             bool            // Disable automatic UPnP port forwarding in embedded P2P engine
	LatencyPadMin           time.Duration   // Optional minimum outbound P2P/DHT RTT padding (0 = off)
	LatencyPadMax           time.Duration   // Optional maximum outbound P2P/DHT RTT padding (0 = off)
	DisableRebalance        bool            // Set true to disable automatic over-replicated -> endangered Tier-0 swaps
	OverReplicatedThreshold int             // Eviction eligibility threshold (default 25 active seeders)
	EndangeredThreshold     int             // Rescue trigger threshold for Tier-0 repos (default 3 active seeders)
	MinHoldDuration         time.Duration   // Minimum hold time before an adopted repo can be swapped (0 = 30m default; <0 = no hold)
	TrustedWitnesses        map[string]bool // Optional explicit Ed25519 witness public key set (hex); defaults to OpenFace pins when CatalogAPI is openface.co
	AllowUnverified         bool            // Set true to allow adopting manifests without trusted Ed25519 witness attestation
	MetricsAddr             string          // Optional local HTTP listen addr for / , /api/stats , /metrics (e.g. "127.0.0.1:9090"; empty = off)
	AllowRemoteMetrics      bool            // Opt in to non-loopback Host headers on the metrics server (default false protects Docker 127.0.0.1:9090:9090 mappings from DNS rebinding)
	HFMirrors               []string        // Optional HTTPS Hugging Face mirror base URLs appended to BEP-19 WebSeeds at runtime
	ExtraTrackers           []string        // Optional extra public udp:// or https:// trackers appended to OpenFace defaults
	Trackers                []string        // Optional custom public udp:// or https:// trackers replacing OpenFace defaults
	ProxyURL                string          // Optional global proxy URL (http/https/socks5/socks5h)
	CatalogProxyURL         string          // Optional dedicated proxy URL for OpenFace catalog API fetches
	WebSeedProxyURL         string          // Optional dedicated proxy URL for BEP-19 HTTP WebSeed fetches
	P2PProxyURL             string          // Optional dedicated proxy URL for P2P tracker/peer traffic
	TrackerProxyURL         string          // Optional dedicated proxy URL for BitTorrent tracker announces only (keeps peers direct unless P2PProxyURL is also set)
	DirectPeerConns         bool            // When true, keeps outgoing P2P TCP peer connections direct even when P2PProxyURL/ProxyURL is set (proxies trackers only)
	SeedCatalog             bool            // Automatically fetch and seed /api/v1/snapshot/catalog.torrent (false default in Go struct; CLI defaults to true)
	DryRun                  bool
}

// Daemon runs the self-healing replication loop.
type Daemon struct {
	cfg                Config
	proxyCfg           fastfetch.ProxyConfig
	httpClient         *http.Client
	p2pEngine          *p2p.Engine
	progressFn         func() []p2p.TorrentProgress // optional override for testing; defaults to p2pEngine.Progress
	diskFreeFn         func(string) (int64, error)     // optional override for testing; defaults to AvailableDiskBytes
	diskUsageFn        func(string) (DiskUsage, error) // optional override for testing; defaults to VolumeDiskUsage
	nowFn              func() time.Time             // optional override for testing; defaults to time.Now
	rateLimitFn        func(upBps, downBps int64)   // optional override for testing; defaults to p2pEngine.SetRateLimits
	schedule           *BandwidthSchedule
	pinnedSet          map[string]bool
	pinnedList         []string
	onlyOrgs           map[string]bool
	excludePatterns    []string
	trustedWitnesses   map[string]bool
	enforceWitness     bool
	adopted            map[string]adoptedRepo // infohash_v2 -> adopted repo (full or sliced)
	usedBytes          int64
	progress           map[string]*transferTracker // key (torrent name or infohash) -> progress state
	stats              *StatsStore
	mu                 sync.RWMutex     // guards snapshot, active schedule/rate limits, cached NAT status, and catalog snapshot state
	dashboardNames     map[string]string
	adoptedSnap        []AdoptedSummary // read-only snapshot refreshed whenever adopted changes
	usedBytesSnap      int64
	activeScheduleRule string
	activeMaxUpBps     int64
	activeMaxDownBps   int64
	scheduleApplied    bool
	natStatusSnap      *p2p.NATStatus
	natCheckedAt       time.Time
	catalogInfoHashV2  string
	catalogInfoHashV1  string
	catalogETag        string
	catalogSyncedAt    time.Time
	catalogNextSyncAt  time.Time
	catalogJitterFn    func(time.Duration) time.Duration // optional override for deterministic tests
	lastHeartbeatSig   string
	dhtRepublishing    atomic.Bool
	trackerProbing     atomic.Bool
	dhtWG              sync.WaitGroup
	metricsWG          sync.WaitGroup
	metricsCancel      context.CancelFunc
}

const stalledDownloadLogInterval = 5 * time.Minute

type transferTracker struct {
	lastBytes      int64
	lastSample     time.Time
	lastLoggedAt   time.Time
	loggedComplete bool
}

// shouldLogDownloadProgress reports whether an active download should emit a progress log line.
// It logs immediately on the first sample and whenever bytes advance, while throttling stalled
// downloads (0 byte change) to stalledDownloadLogInterval to prevent noisy 5-second log spam.
func shouldLogDownloadProgress(tr *transferTracker, bytesCompleted int64, now time.Time) bool {
	if tr.lastLoggedAt.IsZero() {
		return true
	}
	if bytesCompleted != tr.lastBytes {
		return true
	}
	return now.Sub(tr.lastLoggedAt) >= stalledDownloadLogInterval
}

type adoptedRepo struct {
	RepoID      string    `json:"repo_id"`
	RepoType    string    `json:"repo_type"`
	Subset      string    `json:"subset,omitempty"`
	InfoHashV1  string    `json:"infohash_v1,omitempty"`
	InfoHashV2  string    `json:"infohash_v2"`
	TorrentName string    `json:"torrent_name,omitempty"`
	MagnetURI   string    `json:"magnet_uri,omitempty"`
	SizeBytes   int64     `json:"size_bytes"`            // Bytes committed by this node (full or slice sum)
	Full        bool      `json:"full"`                  // true = seeding whole archive (v0.1 default); false = seeding Slices only
	Slices      []string        `json:"slices,omitempty"`      // Deterministic slice IDs seeded when Full == false
	SliceFiles  []string        `json:"slice_files,omitempty"` // Repo-relative file paths for restart recovery
	Tier        *int            `json:"tier,omitempty"`        // Cached catalog tier for offline `openface status`
	Endangered  bool            `json:"endangered,omitempty"`  // Cached endangered status for offline `openface status`
	Rescued     bool            `json:"rescued,omitempty"`     // Cached upstream-deleted RESCUED status for offline `openface status`
	DHTRecord   *dhtkeep.Record `json:"dht_record,omitempty"`  // Pre-signed BEP-44 envelope for keyless DHT refresh
	AdoptedAt   time.Time       `json:"adopted_at"`
}

// ParseByteSize parses human-friendly budget strings like "500GB", "2TB", "50GiB", "100MB".
func ParseByteSize(raw string) (int64, error) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if s == "" {
		return 100 * 1000 * 1000 * 1000, nil // Default 100GB
	}
	multipliers := []struct {
		suffix string
		mult   int64
	}{
		{"TIB", 1 << 40},
		{"TB", 1_000_000_000_000},
		{"GIB", 1 << 30},
		{"GB", 1_000_000_000},
		{"MIB", 1 << 20},
		{"MB", 1_000_000},
		{"KIB", 1 << 10},
		{"KB", 1_000},
		{"B", 1},
	}
	for _, m := range multipliers {
		if strings.HasSuffix(s, m.suffix) {
			numStr := strings.TrimSpace(strings.TrimSuffix(s, m.suffix))
			val, err := strconv.ParseFloat(numStr, 64)
			if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val <= 0 {
				return 0, fmt.Errorf("invalid storage budget %q", raw)
			}
			if val > float64(math.MaxInt64)/float64(m.mult) {
				return 0, fmt.Errorf("storage budget %q overflows int64", raw)
			}
			product := val * float64(m.mult)
			// float64(math.MaxInt64) rounds up to 2^63; reject >= 2^63 to avoid signed int64 overflow.
			if math.IsNaN(product) || math.IsInf(product, 0) || product >= float64(math.MaxInt64) {
				return 0, fmt.Errorf("storage budget %q overflows int64", raw)
			}
			result := int64(product)
			if result <= 0 {
				return 0, fmt.Errorf("invalid storage budget %q", raw)
			}
			return result, nil
		}
	}
	val, err := strconv.ParseInt(s, 10, 64)
	if err != nil || val <= 0 {
		return 0, fmt.Errorf("invalid storage budget %q", raw)
	}
	return val, nil
}

// NewDaemon initializes a self-healing OpenFace community seeder.
func NewDaemon(cfg Config) (*Daemon, error) {
	sched, err := ParseBandwidthSchedule(cfg.BandwidthSchedule)
	if err != nil {
		return nil, fmt.Errorf("invalid bandwidth schedule: %w", err)
	}
	resolvedProxy := fastfetch.ResolveProxyConfigWithTracker(cfg.ProxyURL, cfg.CatalogProxyURL, cfg.WebSeedProxyURL, cfg.P2PProxyURL, cfg.TrackerProxyURL)
	if err := resolvedProxy.Validate(); err != nil {
		return nil, err
	}
	var hfMirrors []string
	if len(cfg.HFMirrors) > 0 {
		parsedMirrors, err := fastfetch.ParseHFMirrors(strings.Join(cfg.HFMirrors, ","))
		if err != nil {
			return nil, fmt.Errorf("invalid HF mirrors: %w", err)
		}
		hfMirrors = parsedMirrors
	}
	trackers, err := p2p.ValidateTrackers(cfg.Trackers, false)
	if err != nil {
		return nil, fmt.Errorf("invalid trackers: %w", err)
	}
	extraTrackers, err := p2p.ValidateTrackers(cfg.ExtraTrackers, false)
	if err != nil {
		return nil, fmt.Errorf("invalid extra trackers: %w", err)
	}
	cfg.HFMirrors = hfMirrors
	cfg.Trackers = trackers
	cfg.ExtraTrackers = extraTrackers

	if cfg.CatalogAPI == "" {
		cfg.CatalogAPI = "https://openface.co"
	}
	cfg.CatalogAPI = strings.TrimRight(cfg.CatalogAPI, "/")
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 5 * time.Minute
	}
	if cfg.OverReplicatedThreshold <= 0 {
		cfg.OverReplicatedThreshold = DefaultOverReplicatedThreshold
	}
	if cfg.EndangeredThreshold <= 0 {
		cfg.EndangeredThreshold = DefaultEndangeredThreshold
	}
	if cfg.MinHoldDuration == 0 {
		cfg.MinHoldDuration = DefaultMinHoldDuration
	}
	if cfg.MaxUploadBytesPerSec < 0 {
		cfg.MaxUploadBytesPerSec = 0
	}
	if cfg.MaxDownloadBytesPerSec < 0 {
		cfg.MaxDownloadBytesPerSec = 0
	}
	if cfg.MinFreeDiskBytes < 0 {
		cfg.MinFreeDiskBytes = 0
	}
	if !cfg.DryRun {
		if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
			return nil, err
		}
	}
	if cfg.PeerID == "" {
		cfg.PeerID = loadOrCreatePeerID(cfg.DataDir, cfg.DryRun)
	}
	if !cfg.DryRun && cfg.WatchDir != "" {
		if err := os.MkdirAll(cfg.WatchDir, 0o755); err != nil {
			return nil, err
		}
	}

	pinnedSet, pinnedList := normalizePinnedRepos(cfg.PinnedRepos)
	onlyOrgs := normalizeOrgSet(cfg.OnlyOrgs)
	excludePatterns := normalizeExcludePatterns(cfg.ExcludePatterns)

	var trusted map[string]bool
	var enforce bool
	if len(cfg.TrustedWitnesses) > 0 {
		trusted = make(map[string]bool, len(cfg.TrustedWitnesses))
		for k, v := range cfg.TrustedWitnesses {
			if v {
				trusted[strings.ToLower(strings.TrimSpace(k))] = true
			}
		}
		enforce = true
	} else {
		trusted, enforce = manifest.ResolveTrustedWitnessKeys(cfg.CatalogAPI, "")
	}

	allowedLocalHosts := configuredInternalAPIHosts(cfg.CatalogAPI, cfg.Mirrors)
	safeTransport, err := fastfetch.NewSafeTransportWithProxyOptions(false, 4, resolvedProxy.Catalog, allowedLocalHosts...)
	if err != nil {
		return nil, fmt.Errorf("invalid catalog proxy: %w", err)
	}
	safeHTTPClient := &http.Client{
		Transport:     safeTransport,
		Timeout:       60 * time.Second,
		CheckRedirect: fastfetch.SafeCheckRedirect,
	}

	if !resolvedProxy.IsEmpty() {
		summary := formatRedactedProxySummary(resolvedProxy)
		if cfg.DirectPeerConns && (strings.TrimSpace(resolvedProxy.P2P) != "" || strings.TrimSpace(resolvedProxy.Tracker) != "") {
			summary += " peers=direct"
		}
		log.Printf("[openface-seeder] proxy configured (%s)", summary)
	}

	d := &Daemon{
		cfg:              cfg,
		proxyCfg:         resolvedProxy,
		httpClient:       safeHTTPClient,
		nowFn:            time.Now,
		schedule:         sched,
		pinnedSet:        pinnedSet,
		pinnedList:       pinnedList,
		onlyOrgs:         onlyOrgs,
		excludePatterns:  excludePatterns,
		trustedWitnesses: trusted,
		enforceWitness:   enforce,
		adopted:          make(map[string]adoptedRepo),
		progress:         make(map[string]*transferTracker),
		stats:            OpenStatsStore(cfg.DataDir),
	}

	initUp, initDown, initRule := d.evaluateBandwidthLimits(d.now())
	d.activeMaxUpBps = initUp
	d.activeMaxDownBps = initDown
	d.activeScheduleRule = initRule
	d.scheduleApplied = true

	if cfg.EnableEmbeddedP2P && !cfg.DryRun {
		eng, err := p2p.NewEngine(p2p.Config{
			DataDir:                filepath.Join(cfg.DataDir, "swarm"),
			ListenPort:             cfg.ListenPort,
			Seed:                   true,
			DisableUPnP:            cfg.DisableUPnP,
			MaxUploadBytesPerSec:   initUp,
			MaxDownloadBytesPerSec: initDown,
			LatencyPadMin:          cfg.LatencyPadMin,
			LatencyPadMax:          cfg.LatencyPadMax,
			ExtraTrackers:          extraTrackers,
			Trackers:               trackers,
			ProxyURL:               resolvedProxy.P2P,
			TrackerProxyURL:        resolvedProxy.Tracker,
			DirectPeerConns:        cfg.DirectPeerConns,
			WebSeedProxyURL:        resolvedProxy.WebSeed,
			HFMirrors:              hfMirrors,
		})
		if err != nil {
			return nil, err
		}
		d.p2pEngine = eng
		d.progressFn = eng.Progress
		d.rateLimitFn = eng.SetRateLimits
		fastNAT := eng.FastNATStatus()
		d.natStatusSnap = &fastNAT
	}
	d.loadState()
	d.loadCatalogSnapshotFromDisk()
	d.refreshAdoptedSnapshot()
	return d, nil
}

// Close releases any embedded BitTorrent engine resources and flushes local transfer stats.
func (d *Daemon) Close() {
	d.mu.Lock()
	cancelMetrics := d.metricsCancel
	d.metricsCancel = nil
	d.mu.Unlock()
	if cancelMetrics != nil {
		cancelMetrics()
	}
	d.metricsWG.Wait()
	d.dhtWG.Wait()
	if d.p2pEngine != nil {
		if !d.cfg.DryRun && d.stats != nil {
			st := d.p2pEngine.Stats()
			d.stats.RecordSessionCounters(time.Now().UTC(), st.BytesWritten, st.BytesRead, st.ActiveTorrents, st.ConnectedPeers, d.usedBytes)
		}
		d.p2pEngine.Close()
	}
	if d.stats != nil && !d.cfg.DryRun {
		_ = d.stats.Flush()
	}
	if d.httpClient != nil {
		d.httpClient.CloseIdleConnections()
	}
}

// Run executes one immediate sync cycle and then loops on PollInterval until ctx is canceled.
func (d *Daemon) Run(ctx context.Context) error {
	log.Printf("[openface-seeder] starting peer=%s budget=%d bytes strategy=%s rebalance=%v (>%d -> <%d) seed_catalog=%v api=%s",
		d.cfg.PeerID, d.cfg.StorageBudget, d.cfg.Strategy, !d.cfg.DisableRebalance,
		d.cfg.OverReplicatedThreshold, d.cfg.EndangeredThreshold, d.cfg.SeedCatalog, d.cfg.CatalogAPI)

	d.startMetricsServer(ctx)
	defer func() {
		d.mu.Lock()
		cancelMetrics := d.metricsCancel
		d.metricsCancel = nil
		d.mu.Unlock()
		if cancelMetrics != nil {
			cancelMetrics()
		}
		d.metricsWG.Wait()
	}()

	if err := d.SyncOnce(ctx); err != nil {
		log.Printf("[openface-seeder] initial sync warning: %v", err)
	}
	d.startAsyncTrackerProbe(ctx)
	d.logTransferProgress()

	ticker := time.NewTicker(d.cfg.PollInterval)
	defer ticker.Stop()
	progressTicker := time.NewTicker(5 * time.Second)
	defer progressTicker.Stop()
	dhtTicker := time.NewTicker(45 * time.Minute)
	defer dhtTicker.Stop()
	trackerTicker := time.NewTicker(5 * time.Minute)
	defer trackerTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Printf("[openface-seeder] shutting down gracefully")
			return nil
		case <-progressTicker.C:
			d.applyBandwidthSchedule(d.now())
			d.logTransferProgress()
		case <-dhtTicker.C:
			d.startAsyncDHTRepublish(ctx)
		case <-trackerTicker.C:
			d.startAsyncTrackerProbe(ctx)
		case <-ticker.C:
			if err := d.SyncOnce(ctx); err != nil {
				log.Printf("[openface-seeder] sync error: %v", err)
			}
		}
	}
}

// startAsyncTrackerProbe runs a non-blocking single-flight reachability probe across all
// configured trackers (honoring --p2p-proxy including SOCKS5 UDP ASSOCIATE) so /api/stats
// and the local dashboard report real working / timeout / unreachable / unsupported_by_proxy states.
func (d *Daemon) startAsyncTrackerProbe(ctx context.Context) {
	if d.p2pEngine == nil || d.cfg.DryRun {
		return
	}
	if !d.trackerProbing.CompareAndSwap(false, true) {
		return
	}
	eng := d.p2pEngine
	d.dhtWG.Add(1)
	go func() {
		defer d.dhtWG.Done()
		defer d.trackerProbing.Store(false)
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		eng.ProbeTrackers(pctx, 4*time.Second)
	}()
}

// startAsyncDHTRepublish snapshots verified pre-signed BEP-44 DHT records from the main loop
// and refreshes them in a single-flight background goroutine so SyncOnce and swarm heartbeats
// are never delayed even on nodes holding hundreds of archives.
func (d *Daemon) startAsyncDHTRepublish(ctx context.Context) {
	if d.p2pEngine == nil || d.cfg.DryRun || len(d.adopted) == 0 {
		return
	}
	if !d.dhtRepublishing.CompareAndSwap(false, true) {
		return
	}
	var recs []*dhtkeep.Record
	for _, rec := range d.adopted {
		if rec.DHTRecord != nil {
			cp := *rec.DHTRecord
			recs = append(recs, &cp)
		}
	}
	if len(recs) == 0 {
		d.dhtRepublishing.Store(false)
		return
	}
	eng := d.p2pEngine
	d.dhtWG.Add(1)
	go func() {
		defer d.dhtWG.Done()
		defer d.dhtRepublishing.Store(false)
		okCount := 0
		for _, r := range recs {
			if ctx.Err() != nil {
				return
			}
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			_, err := eng.RepublishDHTRecord(pctx, r)
			cancel()
			if err == nil {
				okCount++
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(1 * time.Second):
			}
		}
		if okCount > 0 {
			log.Printf("[openface-seeder] refreshed %d/%d verified BEP-44 DHT pointers on Mainline DHT", okCount, len(recs))
		}
	}()
}

func (d *Daemon) logTransferProgress() {
	if d.p2pEngine == nil || d.cfg.DryRun {
		return
	}
	if d.stats != nil {
		st := d.p2pEngine.Stats()
		nowUTC := time.Now().UTC()
		d.stats.RecordSessionCounters(nowUTC, st.BytesWritten, st.BytesRead, st.ActiveTorrents, st.ConnectedPeers, d.usedBytes)
		tier0Count, endangeredCount, rescuedCount := countAdoptedBadges(d.adopted)
		d.stats.RecordMilestones(nowUTC, len(d.adopted), tier0Count, endangeredCount, rescuedCount)
	}
	items := d.p2pEngine.Progress()
	if len(items) == 0 {
		return
	}
	now := time.Now()
	seen := make(map[string]bool, len(items))
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })

	for _, tp := range items {
		key := tp.Name
		if key == "" {
			key = tp.InfoHash
		}
		seen[key] = true
		label := d.labelForProgress(tp)
		tr, ok := d.progress[key]
		if !ok {
			tr = &transferTracker{lastBytes: tp.BytesCompleted, lastSample: now}
			d.progress[key] = tr
			if tp.Seeding {
				tr.loggedComplete = true
				tr.lastLoggedAt = now
				log.Printf("[openface-seeder] verified & seeding %s (%s, 100%% verified, peers=%d)",
					label, formatHumanBytes(tp.TargetBytes), tp.ActivePeers)
			}
			continue
		}

		if tp.Seeding {
			if !tr.loggedComplete {
				tr.loggedComplete = true
				tr.lastLoggedAt = now
				log.Printf("[openface-seeder] verified & seeding %s (%s, 100%% verified, peers=%d)",
					label, formatHumanBytes(tp.TargetBytes), tp.ActivePeers)
			}
			tr.lastBytes = tp.BytesCompleted
			tr.lastSample = now
			continue
		}

		tr.loggedComplete = false
		if tp.TargetBytes <= 0 {
			continue
		}
		if shouldLogDownloadProgress(tr, tp.BytesCompleted, now) {
			dt := now.Sub(tr.lastSample).Seconds()
			var rateBps float64
			if dt > 0 && tp.BytesCompleted >= tr.lastBytes {
				rateBps = float64(tp.BytesCompleted-tr.lastBytes) / dt
			}
			pct := (float64(tp.BytesCompleted) / float64(tp.TargetBytes)) * 100
			if pct > 100 {
				pct = 100
			}
			log.Printf("[openface-seeder] downloading %s: %.1f%% (%s / %s, %s/s, peers=%d)",
				label, pct, formatHumanBytes(tp.BytesCompleted), formatHumanBytes(tp.TargetBytes),
				formatHumanBytes(int64(rateBps)), tp.ActivePeers)
			tr.lastLoggedAt = now
		}
		tr.lastBytes = tp.BytesCompleted
		tr.lastSample = now
	}

	for key := range d.progress {
		if !seen[key] {
			delete(d.progress, key)
		}
	}
}

func (d *Daemon) labelForProgress(tp p2p.TorrentProgress) string {
	for _, rec := range d.adopted {
		if (rec.TorrentName != "" && rec.TorrentName == tp.Name) ||
			(rec.InfoHashV1 != "" && strings.EqualFold(rec.InfoHashV1, tp.InfoHash)) ||
			(len(tp.InfoHash) == 40 && strings.HasPrefix(rec.InfoHashV2, tp.InfoHash)) {
			lbl := rec.RepoID
			if rec.Subset != "" {
				lbl += " [" + rec.Subset + "]"
			}
			if !rec.Full && len(rec.Slices) > 0 {
				lbl += fmt.Sprintf(" (%d slice(s))", len(rec.Slices))
			}
			return lbl
		}
	}
	if tp.Name != "" {
		return tp.Name
	}
	return tp.InfoHash
}

func formatHumanBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	const (
		kb = 1000.0
		mb = 1000.0 * kb
		gb = 1000.0 * mb
		tb = 1000.0 * gb
	)
	f := float64(n)
	switch {
	case f >= tb:
		return fmt.Sprintf("%.2f TB", f/tb)
	case f >= gb:
		return fmt.Sprintf("%.2f GB", f/gb)
	case f >= mb:
		return fmt.Sprintf("%.1f MB", f/mb)
	case f >= kb:
		return fmt.Sprintf("%.1f KB", f/kb)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func (d *Daemon) remainingBudget() int64 {
	if d.cfg.StorageBudget <= 0 {
		return 1<<62 - 1
	}
	rem := d.cfg.StorageBudget - d.usedBytes
	if rem < 0 {
		return 0
	}
	return rem
}

// SyncOnce fetches the current Endangered Priority List, adopts whole repos that fit within
// STORAGE_BUDGET (v0.1 behavior), adopts deterministic piece-aligned slices for verified archives
// exceeding remaining budget (v0.2 behavior), rebalances over-replicated (>25) repos when Tier-0
// archives drop below <3 seeders, and sends full + slice swarm heartbeats.
func (d *Daemon) SyncOnce(ctx context.Context) error {
	d.applyBandwidthSchedule(d.now())
	d.refreshNATStatusIfDue(ctx)

	entries, err := d.fetchEndangeredList(ctx)
	if err != nil {
		// Even if /api/v1/swarm/endangered fails or times out transiently, still send a heartbeat
		// for our already-adopted archives so healthy volunteer seeders never falsely expire from
		// active_seed_nodes.
		if !d.cfg.DryRun && len(d.adopted) > 0 {
			if _, hbErr := d.sendHeartbeatWithMeta(ctx); hbErr != nil {
				log.Printf("[openface-seeder] fallback heartbeat after endangered fetch error also failed: %v", hbErr)
			}
		}
		return err
	}

	catalogByHash := make(map[string]catalog.Entry, len(entries))
	for _, entry := range entries {
		ih := strings.ToLower(strings.TrimSpace(entry.Manifest.InfoHashV2))
		if isHex64(ih) && entry.HasTorrentBlob {
			catalogByHash[ih] = entry
		}
	}

	stateDirty := false
	// Pass 0: Prioritize explicitly pinned repositories before general endangered adoption
	// (even when a pinned repo is already healthy or ranked outside /swarm/endangered).
	if len(d.pinnedSet) > 0 {
		seenPinned := make(map[string]bool, len(d.pinnedList))
		for _, entry := range entries {
			if d.isPinned(entry.Manifest.RepoType, entry.Manifest.RepoID) {
				d.markMatchedPins(entry.Manifest.RepoType, entry.Manifest.RepoID, seenPinned)
				if d.tryAdoptEntry(ctx, entry) {
					stateDirty = true
				}
			}
		}
		for _, pin := range d.pinnedList {
			if seenPinned[pin] || d.hasAdoptedPinFull(pin) {
				continue
			}
			if pinnedEntry, ok := d.fetchPinnedEntry(ctx, pin); ok {
				ih := strings.ToLower(strings.TrimSpace(pinnedEntry.Manifest.InfoHashV2))
				if isHex64(ih) && pinnedEntry.HasTorrentBlob {
					catalogByHash[ih] = pinnedEntry
				}
				if d.tryAdoptEntry(ctx, pinnedEntry) {
					stateDirty = true
				}
			}
		}
	}

	// Pass 1: Adopt endangered verified archives (whole or sliced) that fit inside remaining budget.
	for _, entry := range entries {
		if d.tryAdoptEntry(ctx, entry) {
			stateDirty = true
		}
	}

	// Attach or upgrade verified pre-signed BEP-44 DHT envelopes on adopted repos (keyless refresh).
	if d.syncAdoptedDHTRecords(catalogByHash) {
		stateDirty = true
	}

	// Pass 2: Self-healing rebalance — if a Tier-0 archive is endangered (<3 seeders) and couldn't
	// fit in remaining budget or MinFreeDiskBytes headroom, swap out confirmed heavily over-replicated (>25 seeders) repos!
	// Sovereignty rule: repos absent/delisted from the catalog are NEVER remotely wiped.
	if !d.cfg.DisableRebalance && (d.cfg.StorageBudget > 0 || d.cfg.MinFreeDiskBytes > 0) {
		if d.rebalanceForEndangeredTier0(ctx, entries, catalogByHash) {
			stateDirty = true
		}
	}

	// Refresh cached local tier/endangered/rescued metadata on adopted entries for offline `openface status`.
	tier0Count, endangeredCount, rescuedCount, metaDirty := d.syncAdoptedBadges(catalogByHash)
	if metaDirty {
		stateDirty = true
	}

	if d.cfg.DryRun {
		return nil
	}

	if stateDirty {
		d.saveState()
	}

	if d.stats != nil {
		d.stats.RecordMilestones(time.Now().UTC(), len(d.adopted), tier0Count, endangeredCount, rescuedCount)
	}

	d.syncCatalogSnapshot(ctx)

	heldMeta, err := d.sendHeartbeatWithMeta(ctx)
	if err != nil {
		return fmt.Errorf("heartbeat failed: %w", err)
	}

	// Merge piggybacked held_meta from heartbeat response so over-replicated (>25) held repos
	// outside the top-500 /endangered list can still be rebalanced when the catalog has >500 repos.
	if len(heldMeta) > 0 {
		addedNew := d.mergeHeldMetaIntoCatalog(heldMeta, catalogByHash)
		postDirty := d.syncAdoptedDHTRecords(catalogByHash)
		if addedNew && !d.cfg.DisableRebalance && (d.cfg.StorageBudget > 0 || d.cfg.MinFreeDiskBytes > 0) {
			if d.rebalanceForEndangeredTier0(ctx, entries, catalogByHash) {
				postDirty = true
				_ = d.syncAdoptedDHTRecords(catalogByHash)
			}
		}
		t0, end, resc, badgesChanged := d.syncAdoptedBadges(catalogByHash)
		if badgesChanged {
			postDirty = true
		}
		if postDirty {
			d.saveState()
		}
		if d.stats != nil {
			d.stats.RecordMilestones(time.Now().UTC(), len(d.adopted), t0, end, resc)
		}
	}
	return nil
}

func (d *Daemon) mergeHeldMetaIntoCatalog(heldMeta map[string]catalog.HeldMeta, catalogByHash map[string]catalog.Entry) bool {
	addedNew := false
	for rawIH, hm := range heldMeta {
		ih := strings.ToLower(strings.TrimSpace(rawIH))
		rec, held := d.adopted[ih]
		if !held {
			continue
		}
		health := hm.Health
		if health == "" {
			health = catalog.ClassifyHealth(hm.SeederCount)
		}
		if existing, ok := catalogByHash[ih]; ok {
			existing.SeederCount = hm.SeederCount
			existing.Manifest.Tier = hm.Tier
			existing.Health = health
			existing.UpstreamStatus = hm.UpstreamStatus
			if hm.DHTRecord != nil {
				cp := *hm.DHTRecord
				existing.DHTRecord = &cp
			}
			catalogByHash[ih] = existing
			continue
		}
		var dhtCopy *dhtkeep.Record
		if hm.DHTRecord != nil {
			cp := *hm.DHTRecord
			dhtCopy = &cp
		}
		catalogByHash[ih] = catalog.Entry{
			Manifest: manifest.Manifest{
				RepoID:     rec.RepoID,
				RepoType:   rec.RepoType,
				Subset:     rec.Subset,
				InfoHashV1: rec.InfoHashV1,
				InfoHashV2: ih,
				Tier:       hm.Tier,
			},
			SeederCount:    hm.SeederCount,
			Health:         health,
			UpstreamStatus: hm.UpstreamStatus,
			DHTRecord:      dhtCopy,
			HasTorrentBlob: true,
		}
		addedNew = true
	}
	return addedNew
}

func (d *Daemon) syncAdoptedDHTRecords(catalogByHash map[string]catalog.Entry) bool {
	dirty := false
	for ih, rec := range d.adopted {
		live, ok := catalogByHash[ih]
		if !ok || live.DHTRecord == nil {
			continue
		}
		if rec.DHTRecord != nil && live.DHTRecord.Seq <= rec.DHTRecord.Seq {
			continue
		}
		var checkKeys map[string]bool
		if d.enforceWitness {
			checkKeys = d.trustedWitnesses
		}
		repoType := live.Manifest.RepoType
		if repoType == "" {
			repoType = rec.RepoType
		}
		repoID := live.Manifest.RepoID
		if repoID == "" {
			repoID = rec.RepoID
		}
		subset := live.Manifest.Subset
		if subset == "" {
			subset = rec.Subset
		}
		if payload, _, derr := live.DHTRecord.VerifyForRepo(repoType, repoID, subset, checkKeys); derr == nil &&
			strings.EqualFold(payload.InfoHashV2, ih) {
			cp := *live.DHTRecord
			rec.DHTRecord = &cp
			d.adopted[ih] = rec
			dirty = true
		}
	}
	return dirty
}

func (d *Daemon) syncAdoptedBadges(catalogByHash map[string]catalog.Entry) (tier0Count, endangeredCount, rescuedCount int, dirty bool) {
	for ih, rec := range d.adopted {
		if live, ok := catalogByHash[ih]; ok {
			t := live.Manifest.Tier
			isEndangered := live.Health == catalog.HealthEndangered
			isRescued := catalog.IsRescuedUpstream(live.UpstreamStatus)
			if t == 0 {
				tier0Count++
			}
			if isEndangered {
				endangeredCount++
			}
			if isRescued {
				rescuedCount++
			}
			if rec.Tier == nil || *rec.Tier != t || rec.Endangered != isEndangered || rec.Rescued != isRescued {
				tCopy := t
				rec.Tier = &tCopy
				rec.Endangered = isEndangered
				rec.Rescued = isRescued
				d.adopted[ih] = rec
				dirty = true
			}
		} else {
			if rec.Tier != nil && *rec.Tier == 0 {
				tier0Count++
			}
			if rec.Endangered {
				endangeredCount++
			}
			if rec.Rescued {
				rescuedCount++
			}
		}
	}
	return tier0Count, endangeredCount, rescuedCount, dirty
}

func countAdoptedBadges(adopted map[string]adoptedRepo) (tier0Count, endangeredCount, rescuedCount int) {
	for _, rec := range adopted {
		if rec.Tier != nil && *rec.Tier == 0 {
			tier0Count++
		}
		if rec.Endangered {
			endangeredCount++
		}
		if rec.Rescued {
			rescuedCount++
		}
	}
	return tier0Count, endangeredCount, rescuedCount
}

func countSummaryBadges(items []AdoptedSummary) (tier0Count, endangeredCount, rescuedCount int) {
	for _, a := range items {
		if a.Tier != nil && *a.Tier == 0 {
			tier0Count++
		}
		if a.Endangered {
			endangeredCount++
		}
		if a.Rescued {
			rescuedCount++
		}
	}
	return tier0Count, endangeredCount, rescuedCount
}

func (d *Daemon) isExternalWatchOnly() bool {
	if d.cfg.DryRun && d.cfg.EnableEmbeddedP2P {
		return false
	}
	return d.p2pEngine == nil && d.progressFn == nil && d.cfg.WatchDir != ""
}

func (d *Daemon) tryAdoptEntry(ctx context.Context, entry catalog.Entry) bool {
	ih := strings.ToLower(strings.TrimSpace(entry.Manifest.InfoHashV2))
	if !isHex64(ih) || !entry.HasTorrentBlob {
		// Skip unindexed targets or malformed infohashes (protects budget and filesystem paths).
		return false
	}
	pinned := d.isPinned(entry.Manifest.RepoType, entry.Manifest.RepoID)
	if !pinned {
		if d.cfg.Strategy == "tier0-only" && entry.Manifest.Tier != 0 {
			return false
		}
		if !d.matchesFilters(entry) {
			return false
		}
	}

	existing, already := d.adopted[ih]
	if already && existing.Full {
		return false
	}

	rem := d.remainingBudget()
	if d.cfg.StorageBudget > 0 && rem <= 0 {
		return false
	}

	sz := entry.Manifest.TotalSizeBytes
	if sz <= 0 {
		return false
	}
	// Verify Ed25519 witness signature before trusting any manifest field for budget or slice decisions.
	if err := d.verifyEntryWitness(entry); err != nil {
		log.Printf("[openface-seeder] skipping %s: %v", entryLabel(entry), err)
		return false
	}
	// Path A (v0.1 compatible): Whole archive fits within remaining budget -> seed whole!
	if !already && (d.cfg.StorageBudget == 0 || sz <= rem) {
		if d.hasEnoughDiskSpace(sz, entryLabel(entry)) {
			if d.cfg.DryRun {
				d.usedBytes += sz
				d.adopted[ih] = adoptedRepo{
					RepoID:     entry.Manifest.RepoID,
					RepoType:   entry.Manifest.RepoType,
					Subset:     entry.Manifest.Subset,
					InfoHashV2: ih,
					SizeBytes:  sz,
					Full:       true,
					AdoptedAt:  d.now().UTC(),
				}
				log.Printf("[openface-seeder] [dry-run] would adopt FULL %s (%s, seeders=%d, size=%dB) -> simulated budget %d / %d bytes",
					entryLabel(entry), entry.Health, entry.SeederCount, sz, d.usedBytes, d.cfg.StorageBudget)
				return false
			}
			if err := d.adoptEntry(ctx, entry, nil); err != nil {
				log.Printf("[openface-seeder] failed to adopt %s: %v", entryLabel(entry), err)
				return false
			}
			d.adopted[ih] = adoptedRepo{
				RepoID:      entry.Manifest.RepoID,
				RepoType:    entry.Manifest.RepoType,
				Subset:      entry.Manifest.Subset,
				InfoHashV1:  strings.ToLower(entry.Manifest.InfoHashV1),
				InfoHashV2:  ih,
				TorrentName: torrentpack.CanonicalSubsetName(entry.Manifest.RepoID, entry.Manifest.Subset, entry.Manifest.Revision),
				MagnetURI:   entry.Manifest.MagnetURI,
				SizeBytes:   sz,
				Full:        true,
				AdoptedAt:   time.Now().UTC(),
			}
			d.usedBytes += sz
			log.Printf("[openface-seeder] adopted FULL %s (tier=%d seeders=%d) -> budget used %d / %d bytes",
				entryLabel(entry), entry.Manifest.Tier, entry.SeederCount, d.usedBytes, d.cfg.StorageBudget)
			return true
		}
		// Whole archive violated MinFreeDiskBytes safety floor; fall through only if slices can fit safely.
	}

	// Path B (v0.2): Verified archive exceeds remaining budget -> adopt endangered piece-aligned slices!
	// Skip slice adoption in pure external watch-dir mode (ENABLE_P2P=false) because external clients
	// do not receive partial slice torrents; adopting slices without embedded P2P would waste budget.
	if d.isExternalWatchOnly() {
		return false
	}
	slices := entrySlices(entry)
	if len(slices) <= 1 {
		return false
	}

	alreadySlice := make(map[string]bool, len(existing.Slices))
	for _, sid := range existing.Slices {
		alreadySlice[sid] = true
	}

	candidates := make([]catalog.SliceSpec, 0, len(slices))
	var dustSlices []catalog.SliceSpec
	for _, sl := range slices {
		if alreadySlice[sl.SliceID] {
			continue
		}
		if isDustSlice(entry.Manifest.TotalSizeBytes, sl.SizeBytes) {
			dustSlices = append(dustSlices, sl)
			continue
		}
		candidates = append(candidates, sl)
	}
	hasHeldNonDust := false
	for _, sl := range slices {
		if alreadySlice[sl.SliceID] && !isDustSlice(entry.Manifest.TotalSizeBytes, sl.SizeBytes) {
			hasHeldNonDust = true
			break
		}
	}
	if len(candidates) == 0 && !(hasHeldNonDust && len(dustSlices) > 0) {
		return false
	}

	// Prioritize least-replicated endangered slices first; break ties deterministically
	// by hash(peerID, infohash, sliceID) so concurrent volunteer nodes spread across slices.
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].SeederCount != candidates[j].SeederCount {
			return candidates[i].SeederCount < candidates[j].SeederCount
		}
		return d.sliceTieKey(ih, candidates[i].SliceID) < d.sliceTieKey(ih, candidates[j].SliceID)
	})

	// Enforce disk-free safety floor for partial slice adoption too.
	hasDiskCap := d.cfg.MinFreeDiskBytes > 0
	var diskHeadroom int64
	if hasDiskCap {
		avail, err := d.availableDiskBytes()
		if err != nil {
			log.Printf("[openface-seeder] DISK SAFETY: unable to check free space on %s (%v); refusing slice adoption for %s",
				d.diskCheckPath(), err, entryLabel(entry))
			return false
		}
		effectiveAvail := effectiveAvailableDiskBytes(avail, d.pendingUnallocatedDiskBytes())
		diskHeadroom = effectiveAvail - d.cfg.MinFreeDiskBytes
		if diskHeadroom <= 0 {
			log.Printf("[openface-seeder] DISK SAFETY: skipping slices for %s (effective free %s <= min-free-disk floor %s)",
				entryLabel(entry), formatHumanBytes(effectiveAvail), formatHumanBytes(d.cfg.MinFreeDiskBytes))
			return false
		}
	}

	var chosen []catalog.SliceSpec
	var addedBytes int64
	var blockedByDisk bool
	for _, sl := range candidates {
		if sl.SizeBytes <= 0 || addedBytes > math.MaxInt64-sl.SizeBytes {
			continue
		}
		nextAdded := addInt64Sat(addedBytes, sl.SizeBytes)
		if d.cfg.StorageBudget > 0 && nextAdded > rem {
			continue
		}
		if hasDiskCap && nextAdded > diskHeadroom {
			blockedByDisk = true
			continue
		}
		chosen = append(chosen, sl)
		addedBytes = nextAdded
	}
	// If we hold (or just chose) at least one real non-dust slice of this archive, bundle
	// trailing metadata/tokenizer dust slices (<32 MiB) into the same torrent slot so archives can
	// reach 100% coverage and promote cleanly to full status without stranding README/tokenizer slices.
	if hasHeldNonDust || len(chosen) > 0 {
		for _, sl := range dustSlices {
			if sl.SizeBytes <= 0 || addedBytes > math.MaxInt64-sl.SizeBytes {
				continue
			}
			nextAdded := addInt64Sat(addedBytes, sl.SizeBytes)
			if d.cfg.StorageBudget > 0 && nextAdded > rem {
				continue
			}
			if hasDiskCap && nextAdded > diskHeadroom {
				blockedByDisk = true
				continue
			}
			chosen = append(chosen, sl)
			addedBytes = nextAdded
		}
	}
	if len(chosen) == 0 {
		if blockedByDisk {
			log.Printf("[openface-seeder] DISK SAFETY: skipping slices for %s (headroom above min-free-disk floor %s is %s)",
				entryLabel(entry), formatHumanBytes(d.cfg.MinFreeDiskBytes), formatHumanBytes(diskHeadroom))
		}
		return false
	}

	mergedSliceIDs := append([]string(nil), existing.Slices...)
	for _, sl := range chosen {
		mergedSliceIDs = append(mergedSliceIDs, sl.SliceID)
	}
	sort.Strings(mergedSliceIDs)

	promotedFull := len(mergedSliceIDs) >= len(slices)
	if promotedFull {
		promoAdded := sz - existing.SizeBytes
		if promoAdded < 0 {
			promoAdded = 0
		}
		promoFitsBudget := d.cfg.StorageBudget == 0 || promoAdded <= rem
		promoFitsDisk := !hasDiskCap || promoAdded <= diskHeadroom
		if promoFitsBudget && promoFitsDisk && d.hasEnoughDiskSpace(promoAdded, entryLabel(entry)) {
			addedBytes = promoAdded
		} else {
			// Promoting to full coverage would exceed storage budget or MinFreeDiskBytes headroom;
			// stay in sliced mode instead of exceeding limits.
			promotedFull = false
		}
	}
	var allowedPaths map[string]bool
	var sliceFileList []string
	if !promotedFull {
		if !d.hasEnoughDiskSpace(addedBytes, entryLabel(entry)) {
			return false
		}
		allowedPaths = catalog.SliceFilePathSet(entry.Manifest.Files, slices, mergedSliceIDs)
		if len(allowedPaths) == 0 {
			return false
		}
		sliceFileList = make([]string, 0, len(allowedPaths))
		for p := range allowedPaths {
			sliceFileList = append(sliceFileList, p)
		}
		sort.Strings(sliceFileList)
	}

	recSize := addInt64Sat(existing.SizeBytes, addedBytes)
	if promotedFull && sz > recSize {
		recSize = sz
	}

	if d.cfg.DryRun {
		d.usedBytes = addInt64Sat(d.usedBytes, addedBytes)
		dryRec := adoptedRepo{
			RepoID:     entry.Manifest.RepoID,
			RepoType:   entry.Manifest.RepoType,
			Subset:     entry.Manifest.Subset,
			InfoHashV2: ih,
			SizeBytes:  recSize,
			Full:       promotedFull,
			AdoptedAt:  d.now().UTC(),
		}
		if !promotedFull {
			dryRec.Slices = mergedSliceIDs
		}
		d.adopted[ih] = dryRec
		log.Printf("[openface-seeder] [dry-run] would adopt SLICES %v of %s (added=%dB) -> simulated budget %d / %d bytes",
			mergedSliceIDs, entryLabel(entry), addedBytes, d.usedBytes, d.cfg.StorageBudget)
		return false
	}

	if err := d.adoptEntry(ctx, entry, allowedPaths); err != nil {
		log.Printf("[openface-seeder] failed to adopt slices for %s: %v", entryLabel(entry), err)
		return false
	}

	rec := adoptedRepo{
		RepoID:      entry.Manifest.RepoID,
		RepoType:    entry.Manifest.RepoType,
		Subset:      entry.Manifest.Subset,
		InfoHashV1:  strings.ToLower(entry.Manifest.InfoHashV1),
		InfoHashV2:  ih,
		TorrentName: torrentpack.CanonicalSubsetName(entry.Manifest.RepoID, entry.Manifest.Subset, entry.Manifest.Revision),
		MagnetURI:   entry.Manifest.MagnetURI,
		SizeBytes:   recSize,
		Full:        promotedFull,
		AdoptedAt:   time.Now().UTC(),
	}
	if !promotedFull {
		rec.Slices = mergedSliceIDs
		rec.SliceFiles = sliceFileList
	}
	d.adopted[ih] = rec
	d.usedBytes = addInt64Sat(d.usedBytes, addedBytes)
	if promotedFull {
		log.Printf("[openface-seeder] promoted %s to FULL coverage (%d/%d slices) -> budget used %d / %d bytes",
			entryLabel(entry), len(slices), len(slices), d.usedBytes, d.cfg.StorageBudget)
	} else {
		log.Printf("[openface-seeder] adopted SLICES %v (%d/%d slices, +%dB) of %s -> budget used %d / %d bytes",
			rec.Slices, len(rec.Slices), len(slices), addedBytes, entryLabel(entry), d.usedBytes, d.cfg.StorageBudget)
	}
	return true
}

// rebalanceForEndangeredTier0 swaps confirmed heavily over-replicated (>OverReplicatedThreshold)
// archives out of local budget whenever an endangered Tier-0 archive (<EndangeredThreshold) needs rescue.
// Archives absent from catalogByHash (e.g. delisted) are NEVER touched, preserving local sovereignty.
func (d *Daemon) rebalanceForEndangeredTier0(ctx context.Context, entries []catalog.Entry, catalogByHash map[string]catalog.Entry) bool {
	changed := false
	now := d.now().UTC()
	var progress []p2p.TorrentProgress
	var progressLoaded bool
	getProgress := func() []p2p.TorrentProgress {
		if !progressLoaded {
			progress = d.snapshotProgress()
			progressLoaded = true
		}
		return progress
	}

	for _, target := range entries {
		ih := strings.ToLower(strings.TrimSpace(target.Manifest.InfoHashV2))
		if !isHex64(ih) || !target.HasTorrentBlob {
			continue
		}
		if !d.isPinned(target.Manifest.RepoType, target.Manifest.RepoID) {
			if d.cfg.Strategy == "tier0-only" && target.Manifest.Tier != 0 {
				// Prevent evicting healthy local archives for targets tryAdoptEntry will refuse under tier0-only.
				continue
			}
			if !d.matchesFilters(target) {
				// Prevent evicting healthy local archives for targets tryAdoptEntry will refuse under filters.
				continue
			}
		}
		isRescued := catalog.IsRescuedUpstream(target.UpstreamStatus)
		isHighPriority := target.Manifest.Tier == 0 || (isRescued && target.SeederCount < 10)
		if !isHighPriority {
			continue
		}
		if existing, ok := d.adopted[ih]; ok && existing.Full {
			continue
		}
		rescueThreshold := d.cfg.EndangeredThreshold
		if isRescued && rescueThreshold < 10 {
			rescueThreshold = 10
		}
		neededBytes := d.endangeredRescueBytesNeeded(target, rescueThreshold)
		if neededBytes <= 0 {
			continue
		}
		if d.cfg.StorageBudget > 0 && neededBytes > d.cfg.StorageBudget {
			continue
		}
		var availDisk int64
		var pendingDisk int64
		if d.cfg.MinFreeDiskBytes > 0 {
			var dErr error
			availDisk, dErr = d.availableDiskBytes()
			if dErr != nil {
				log.Printf("[openface-seeder] DISK SAFETY: unable to check free space on %s (%v); skipping rebalance for %s",
					d.diskCheckPath(), dErr, entryLabel(target))
				continue
			}
			pendingDisk = d.pendingUnallocatedDiskBytesWithProgress(getProgress())
		}
		budgetAlreadyOK := fitsStorageBudgetAfterFree(d.usedBytes, 0, neededBytes, d.cfg.StorageBudget)
		diskAlreadyOK := d.cfg.MinFreeDiskBytes <= 0 || hasEnoughDiskSpaceAfterReclaim(availDisk, 0, pendingDisk, neededBytes, d.cfg.MinFreeDiskBytes)
		if budgetAlreadyOK && diskAlreadyOK {
			continue
		}

		// Gather confirmed over-replicated repos currently held by this node.
		type evictCand struct {
			ih      string
			rec     adoptedRepo
			tier    int
			seeders int
		}
		var evictable []evictCand
		for heldIH, rec := range d.adopted {
			if heldIH == ih {
				continue
			}
			if d.isPinned(rec.RepoType, rec.RepoID) {
				// Never evict an operator-pinned archive!
				continue
			}
			live, inCatalog := catalogByHash[heldIH]
			if !inCatalog {
				// Never remotely wipe an archive just because a gateway delisted it!
				continue
			}
			if catalog.IsRescuedUpstream(live.UpstreamStatus) {
				// Never evict an archive deleted or gated upstream, even if heavily replicated.
				continue
			}
			// Require higher replication safety margin (2x) before ever swapping out a held Tier-0 archive.
			evictThreshold := d.cfg.OverReplicatedThreshold
			if live.Manifest.Tier == 0 {
				evictThreshold = d.cfg.OverReplicatedThreshold * 2
			}
			if live.SeederCount <= evictThreshold {
				continue
			}
			if d.cfg.MinHoldDuration > 0 && !rec.AdoptedAt.IsZero() && now.Sub(rec.AdoptedAt) < d.cfg.MinHoldDuration {
				continue
			}
			evictable = append(evictable, evictCand{
				ih:      heldIH,
				rec:     rec,
				tier:    live.Manifest.Tier,
				seeders: live.SeederCount,
			})
		}
		if len(evictable) == 0 {
			continue
		}

		// Evict non-Tier-0 before Tier-0, highest seeder count first, oldest first.
		sort.Slice(evictable, func(i, j int) bool {
			if evictable[i].tier != evictable[j].tier {
				return evictable[i].tier > evictable[j].tier
			}
			if evictable[i].seeders != evictable[j].seeders {
				return evictable[i].seeders > evictable[j].seeders
			}
			return evictable[i].rec.AdoptedAt.Before(evictable[j].rec.AdoptedAt)
		})

		var toEvict []evictCand
		var freedBudget int64
		var freedDisk int64
		var canceledPending int64
		for _, cand := range evictable {
			budgetOK := fitsStorageBudgetAfterFree(d.usedBytes, freedBudget, neededBytes, d.cfg.StorageBudget)
			remPending := pendingDisk - canceledPending
			if remPending < 0 {
				remPending = 0
			}
			diskOK := d.cfg.MinFreeDiskBytes <= 0 || hasEnoughDiskSpaceAfterReclaim(availDisk, freedDisk, remPending, neededBytes, d.cfg.MinFreeDiskBytes)
			if budgetOK && diskOK {
				break
			}
			var candDisk int64
			var candPending int64
			if d.cfg.MinFreeDiskBytes > 0 {
				candDisk = d.reclaimableLocalDiskBytes(cand.rec)
				candPending = d.pendingUnallocatedForRecWithProgress(cand.ih, cand.rec, getProgress())
				if budgetOK && candDisk <= 0 && candPending <= 0 {
					continue
				}
			}
			if diskOK && cand.rec.SizeBytes <= 0 {
				continue
			}
			toEvict = append(toEvict, cand)
			freedBudget = addInt64Sat(freedBudget, cand.rec.SizeBytes)
			freedDisk = addInt64Sat(freedDisk, candDisk)
			canceledPending = addInt64Sat(canceledPending, candPending)
		}
		if len(toEvict) == 0 {
			continue
		}
		if !fitsStorageBudgetAfterFree(d.usedBytes, freedBudget, neededBytes, d.cfg.StorageBudget) {
			continue
		}
		remPending := pendingDisk - canceledPending
		if remPending < 0 {
			remPending = 0
		}
		if d.cfg.MinFreeDiskBytes > 0 && !hasEnoughDiskSpaceAfterReclaim(availDisk, freedDisk, remPending, neededBytes, d.cfg.MinFreeDiskBytes) {
			log.Printf("[openface-seeder] DISK SAFETY: skipping rebalance for %s (free=%s, pending=%s, reclaimable_disk=%s < needed=%s + min-free-disk=%s)",
				entryLabel(target), formatHumanBytes(availDisk), formatHumanBytes(remPending), formatHumanBytes(freedDisk), formatHumanBytes(neededBytes), formatHumanBytes(d.cfg.MinFreeDiskBytes))
			continue
		}

		if d.cfg.DryRun {
			log.Printf("[openface-seeder] [dry-run] rebalance would evict %d over-replicated archive(s) (%dB budget, %dB local disk) to rescue Tier-0 %s",
				len(toEvict), freedBudget, freedDisk, entryLabel(target))
			continue
		}

		// Verify the rescue target's Ed25519 witness attestation AND pre-fetch/verify its canonical
		// .torrent blob BEFORE evicting any healthy local archive (prevents compromised gateways from
		// causing destructive evictions using forged/unreachable Tier-0 entries).
		if err := d.verifyEntryWitness(target); err != nil {
			log.Printf("[openface-seeder] rebalance aborted before eviction for %s: %v", entryLabel(target), err)
			continue
		}
		if _, err := d.fetchAndVerifyTorrent(ctx, target); err != nil {
			log.Printf("[openface-seeder] rebalance aborted before eviction for %s (torrent unavailable/invalid): %v", entryLabel(target), err)
			continue
		}

		for _, cand := range toEvict {
			d.evictAdopted(cand.ih, cand.rec, cand.seeders, entryLabel(target))
			changed = true
		}
		if d.tryAdoptEntry(ctx, target) {
			changed = true
		}
	}
	return changed
}

// endangeredRescueBytesNeeded returns the minimum bytes required to rescue target (either whole repo
// or its smallest unadopted endangered slice), or 0 if target is not endangered below threshold.
func (d *Daemon) endangeredRescueBytesNeeded(target catalog.Entry, threshold int) int64 {
	if target.Manifest.TotalSizeBytes <= 0 {
		return 0
	}
	if threshold <= 0 {
		threshold = d.cfg.EndangeredThreshold
	}
	ih := strings.ToLower(strings.TrimSpace(target.Manifest.InfoHashV2))
	existing, already := d.adopted[ih]
	if target.SeederCount < threshold && !already {
		if d.cfg.StorageBudget <= 0 || target.Manifest.TotalSizeBytes <= d.cfg.StorageBudget {
			return target.Manifest.TotalSizeBytes
		}
	}
	if d.isExternalWatchOnly() {
		return 0
	}
	// Check endangered unadopted slices for large archives (or partially held archives).
	slices := entrySlices(target)
	if len(slices) <= 1 {
		if target.SeederCount < threshold && !already {
			return target.Manifest.TotalSizeBytes
		}
		return 0
	}
	held := make(map[string]bool, len(existing.Slices))
	for _, sid := range existing.Slices {
		held[sid] = true
	}
	var smallestEndangered int64
	for _, sl := range slices {
		if held[sl.SliceID] || sl.SizeBytes <= 0 || isDustSlice(target.Manifest.TotalSizeBytes, sl.SizeBytes) {
			continue
		}
		if sl.SeederCount < threshold {
			if smallestEndangered == 0 || sl.SizeBytes < smallestEndangered {
				smallestEndangered = sl.SizeBytes
			}
		}
	}
	return smallestEndangered
}

// isDustSlice skips small metadata/tokenizer-only slices (<32 MiB) on multi-GB (>=1 GiB) archives
// during solo partial-slice adoption so volunteer seeders don't park an active torrent slot on a
// README or tokenizer slice instead of real model weights.
func isDustSlice(archiveBytes, sliceBytes int64) bool {
	return archiveBytes >= (1<<30) && sliceBytes >= 0 && sliceBytes < (32<<20)
}

func (d *Daemon) evictAdopted(ih string, rec adoptedRepo, liveSeeders int, rescueTarget string) {
	droppedName := rec.TorrentName
	if d.p2pEngine != nil {
		if name, ok := d.p2pEngine.DropArchive(ih, rec.InfoHashV1, rec.TorrentName); ok && name != "" {
			droppedName = name
		}
	}

	safeNameHash := safeArtifactNameWithHash(rec.RepoID, rec.Subset, ih)
	safeNameLegacy := safeArtifactName(rec.RepoID, rec.Subset)
	legacyShared := false
	for otherIH, other := range d.adopted {
		if otherIH != ih && safeArtifactName(other.RepoID, other.Subset) == safeNameLegacy {
			legacyShared = true
			break
		}
	}

	_ = os.Remove(filepath.Join(d.cfg.DataDir, "torrents", ih+".torrent"))
	_ = os.Remove(filepath.Join(d.cfg.DataDir, "manifests", safeNameHash+".manifest.json"))
	if !legacyShared && safeNameLegacy != safeNameHash {
		_ = os.Remove(filepath.Join(d.cfg.DataDir, "manifests", safeNameLegacy+".manifest.json"))
	}
	if d.cfg.WatchDir != "" && rec.Full {
		_ = os.Remove(filepath.Join(d.cfg.WatchDir, safeNameHash+".torrent"))
		if !legacyShared && safeNameLegacy != safeNameHash {
			_ = os.Remove(filepath.Join(d.cfg.WatchDir, safeNameLegacy+".torrent"))
		}
	}
	if droppedName != "" {
		safeRemoveUnder(filepath.Join(d.cfg.DataDir, "swarm"), droppedName)
	}

	delete(d.adopted, ih)
	d.usedBytes -= rec.SizeBytes
	if d.usedBytes < 0 {
		d.usedBytes = 0
	}
	log.Printf("[openface-seeder] rebalanced: evicted over-replicated %s (seeders=%d, freed=%dB) to rescue endangered Tier-0 %s",
		rec.RepoID, liveSeeders, rec.SizeBytes, rescueTarget)
}

func (d *Daemon) sliceTieKey(infoHash, sliceID string) string {
	sum := sha256.Sum256([]byte(d.cfg.PeerID + ":" + infoHash + ":" + sliceID))
	return hex.EncodeToString(sum[:8])
}

// entrySlices derives slice boundaries and sizes strictly from the signed manifest file list
// using canonical DefaultSliceTargetBytes. Unsigned gateway SliceHealth contributes only
// live non-negative per-slice seeder counts by SliceID, never FileStart/FileEnd/SizeBytes
// or a custom SliceSizeBytes target (preventing slice-count or dust-slice DoS).
func entrySlices(entry catalog.Entry) []catalog.SliceSpec {
	if len(entry.Manifest.Files) == 0 {
		return nil
	}
	slices, _ := catalog.ComputeSlices(entry.Manifest.Files)
	if sh := entry.SliceHealth; sh != nil {
		counts := make(map[string]int, len(sh.Slices))
		for _, gw := range sh.Slices {
			if gw.SeederCount > 0 {
				counts[gw.SliceID] = gw.SeederCount
			}
		}
		for i := range slices {
			slices[i].SeederCount = counts[slices[i].SliceID]
		}
	}
	return slices
}

func entryLabel(entry catalog.Entry) string {
	if entry.Manifest.Subset != "" {
		return entry.Manifest.RepoID + " [" + entry.Manifest.Subset + "]"
	}
	return entry.Manifest.RepoID
}

func (d *Daemon) apiCandidates() []string {
	return mirror.BuildCandidateList(d.cfg.CatalogAPI, d.cfg.Mirrors)
}

func (d *Daemon) fetchEndangeredList(ctx context.Context) ([]catalog.Entry, error) {
	path := "/api/v1/swarm/endangered?limit=500&verified=true"
	resp, winner, err := mirror.GetWithFailover(ctx, d.httpClient, d.apiCandidates(), path)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s%s returned HTTP %d", winner, path, resp.StatusCode)
	}
	if winner != d.cfg.CatalogAPI {
		log.Printf("[openface-seeder] failover: fetched endangered list from mirror %s", winner)
	}
	var payload struct {
		Items []catalog.Entry `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 50<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	return payload.Items, nil
}

func (d *Daemon) verifyEntryWitness(entry catalog.Entry) error {
	if d.cfg.AllowUnverified {
		return nil
	}
	if d.enforceWitness {
		if _, ok := entry.Manifest.VerifyTrustedWitness(d.trustedWitnesses); ok {
			return nil
		}
		if entry.Manifest.HasInvalidAttestation() {
			return fmt.Errorf("SECURITY: rejected tampered manifest for %s (invalid Ed25519 signature)", entryLabel(entry))
		}
		return fmt.Errorf("SECURITY: rejected unverified manifest for %s (no valid signature from a trusted witness)", entryLabel(entry))
	}
	if entry.Manifest.HasInvalidAttestation() {
		return fmt.Errorf("SECURITY: rejected tampered manifest for %s (invalid Ed25519 signature)", entryLabel(entry))
	}
	return nil
}

func (d *Daemon) fetchAndVerifyTorrent(ctx context.Context, entry catalog.Entry) ([]byte, error) {
	ih := strings.ToLower(strings.TrimSpace(entry.Manifest.InfoHashV2))
	if !isHex64(ih) {
		return nil, fmt.Errorf("invalid infohash_v2 %q", entry.Manifest.InfoHashV2)
	}
	torrentDir := filepath.Join(d.cfg.DataDir, "torrents")
	localTorrentPath := filepath.Join(torrentDir, ih+".torrent")
	tBytes, _ := os.ReadFile(localTorrentPath)
	if len(tBytes) > 0 {
		if v1, v2, err := torrentpack.VerifyTorrentInfoHashes(tBytes); err != nil || !strings.EqualFold(v2, ih) ||
			(entry.Manifest.InfoHashV1 != "" && !strings.EqualFold(v1, entry.Manifest.InfoHashV1)) {
			log.Printf("[openface-seeder] discarding corrupted local torrent cache %s; refetching...", localTorrentPath)
			_ = os.Remove(localTorrentPath)
			tBytes = nil
		} else if sanitized, sErr := p2p.SanitizeTorrentBytes(tBytes); sErr != nil || len(sanitized) == 0 {
			log.Printf("[openface-seeder] discarding unsanitizable local torrent cache %s (%v); refetching...", localTorrentPath, sErr)
			_ = os.Remove(localTorrentPath)
			tBytes = nil
		} else {
			tBytes = sanitized
		}
	}
	if len(tBytes) == 0 && entry.HasTorrentBlob {
		tPath := fmt.Sprintf("/api/v1/torrents/%s.torrent", ih)
		if resp, _, err := mirror.GetWithFailover(ctx, d.httpClient, d.apiCandidates(), tPath); err == nil {
			if resp.StatusCode == http.StatusOK {
				tBytes, _ = io.ReadAll(io.LimitReader(resp.Body, 32<<20))
			}
			resp.Body.Close()
		}
	}
	if len(tBytes) == 0 {
		return nil, fmt.Errorf("failed to download .torrent blob for %s (%s)", entryLabel(entry), ih)
	}
	// Cryptographically verify downloaded .torrent against manifest infohash_v2 + infohash_v1
	// so a compromised mirror or MITM can never poison volunteer seeders!
	v1, v2, err := torrentpack.VerifyTorrentInfoHashes(tBytes)
	if err != nil {
		return nil, fmt.Errorf("invalid .torrent blob for %s: %w", entryLabel(entry), err)
	}
	if !strings.EqualFold(v2, ih) || (entry.Manifest.InfoHashV1 != "" && !strings.EqualFold(v1, entry.Manifest.InfoHashV1)) {
		return nil, fmt.Errorf("SECURITY: rejected poisoned .torrent for %s (blob v2=%s != manifest v2=%s)", entryLabel(entry), v2, ih)
	}
	// Fail closed: strip untrusted root trackers, DHT nodes, and unsafe WebSeeds BEFORE persisting
	// or dropping into any external watch directory (M-6).
	sanitized, sErr := p2p.SanitizeTorrentBytes(tBytes)
	if sErr != nil || len(sanitized) == 0 {
		return nil, fmt.Errorf("SECURITY: rejected unsanitizable .torrent for %s: %w", entryLabel(entry), sErr)
	}
	tBytes = sanitized
	if err := os.MkdirAll(torrentDir, 0o755); err == nil {
		_ = os.WriteFile(localTorrentPath, tBytes, 0o644)
	}
	return tBytes, nil
}

func (d *Daemon) adoptEntry(ctx context.Context, entry catalog.Entry, allowedPaths map[string]bool) error {
	ih := strings.ToLower(strings.TrimSpace(entry.Manifest.InfoHashV2))
	if !isHex64(ih) {
		return fmt.Errorf("invalid infohash_v2 %q", entry.Manifest.InfoHashV2)
	}
	if err := d.verifyEntryWitness(entry); err != nil {
		return err
	}
	tBytes, err := d.fetchAndVerifyTorrent(ctx, entry)
	if err != nil {
		return err
	}

	// Start embedded P2P BEFORE committing local manifest/watch artifacts or state so P2P errors
	// are never swallowed and never leak budget/adopted slots.
	if d.p2pEngine != nil {
		if _, err := d.p2pEngine.SeedArchiveSlice(tBytes, entry.Manifest.MagnetURI, allowedPaths); err != nil {
			return fmt.Errorf("embedded p2p seed failed for %s: %w", entryLabel(entry), err)
		}
	}

	safeName := safeArtifactNameWithHash(entry.Manifest.RepoID, entry.Manifest.Subset, ih)
	manifestDir := filepath.Join(d.cfg.DataDir, "manifests")
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		return err
	}
	rawManifest, err := json.MarshalIndent(entry.Manifest, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(manifestDir, safeName+".manifest.json"), rawManifest, 0o644); err != nil {
		return err
	}

	// Only drop into external BitTorrent client watchDir for whole-archive adoption so external clients don't exceed budget!
	// Fail closed on sanitization so hostile outer keys (announce/nodes/url-list/httpseeds) can never reach WatchDir.
	if len(allowedPaths) == 0 && d.cfg.WatchDir != "" {
		watchBytes, sErr := p2p.SanitizeTorrentBytes(tBytes)
		if sErr != nil || len(watchBytes) == 0 {
			return fmt.Errorf("SECURITY: sanitize watch-dir .torrent for %s: %w", entryLabel(entry), sErr)
		}
		if err := os.WriteFile(filepath.Join(d.cfg.WatchDir, safeName+".torrent"), watchBytes, 0o644); err != nil {
			return fmt.Errorf("write watch-dir .torrent for %s: %w", entryLabel(entry), err)
		}
	}
	return nil
}

func matchTorrentProgress(ih string, rec adoptedRepo, progress []p2p.TorrentProgress) (p2p.TorrentProgress, bool) {
	if len(progress) == 0 {
		return p2p.TorrentProgress{}, false
	}
	wantV2 := strings.ToLower(strings.TrimSpace(ih))
	if wantV2 == "" {
		wantV2 = strings.ToLower(strings.TrimSpace(rec.InfoHashV2))
	}
	wantV1 := strings.ToLower(strings.TrimSpace(rec.InfoHashV1))
	wantName := strings.TrimSpace(rec.TorrentName)
	for _, tp := range progress {
		tih := strings.ToLower(strings.TrimSpace(tp.InfoHash))
		matched := (wantV1 != "" && tih == wantV1) ||
			(wantV2 != "" && (tih == wantV2 || (len(tih) == 40 && strings.HasPrefix(wantV2, tih)))) ||
			(wantName != "" && tp.Name == wantName)
		if matched {
			return tp, true
		}
	}
	return p2p.TorrentProgress{}, false
}

func (d *Daemon) snapshotProgress() []p2p.TorrentProgress {
	if d.progressFn == nil {
		return nil
	}
	return d.progressFn()
}

func (d *Daemon) isRecordVerifiedComplete(ih string, rec adoptedRepo, progress []p2p.TorrentProgress) bool {
	// Embedded P2P mode: only count an archive/slice as verified once 100% of assigned bytes are verified on disk.
	if d.progressFn != nil {
		if tp, ok := matchTorrentProgress(ih, rec, progress); ok {
			return tp.Seeding
		}
		return false
	}
	// External watch-dir handoff mode (ENABLE_P2P=false): openface-seeder hands off .torrent files
	// to qBittorrent/Transmission/aria2c without observing local completion. Report ALL watch-dir
	// records as syncing so the external client's real left=0 tracker announce reports verified seeds
	// (and stale partial-slice records never claim phantom slice coverage).
	if d.cfg.WatchDir != "" {
		return false
	}
	return true
}

func (d *Daemon) sendHeartbeat(ctx context.Context) error {
	_, err := d.sendHeartbeatWithMeta(ctx)
	return err
}

func (d *Daemon) sendHeartbeatWithMeta(ctx context.Context) (map[string]catalog.HeldMeta, error) {
	if len(d.adopted) == 0 {
		return nil, nil
	}
	var progress []p2p.TorrentProgress
	if d.progressFn != nil {
		progress = d.progressFn()
	}

	fullHashes := make([]string, 0, len(d.adopted))
	syncingHashes := make([]string, 0)
	var sliceReports []catalog.SliceReport
	for ih, rec := range d.adopted {
		if !d.isRecordVerifiedComplete(ih, rec, progress) {
			syncingHashes = append(syncingHashes, ih)
			continue
		}
		if rec.Full {
			fullHashes = append(fullHashes, ih)
		} else if len(rec.Slices) > 0 {
			sliceReports = append(sliceReports, catalog.SliceReport{
				InfoHash: ih,
				SliceIDs: rec.Slices,
			})
		}
	}
	if len(fullHashes) == 0 && len(sliceReports) == 0 && len(syncingHashes) == 0 {
		return nil, nil
	}
	sort.Strings(fullHashes)
	sort.Strings(syncingHashes)
	sort.Slice(sliceReports, func(i, j int) bool { return sliceReports[i].InfoHash < sliceReports[j].InfoHash })

	payload := map[string]any{
		"peer_id":    d.cfg.PeerID,
		"region":     d.cfg.Region,
		"infohashes": fullHashes,
	}
	if len(sliceReports) > 0 {
		payload["slices"] = sliceReports
	}
	if len(syncingHashes) > 0 {
		payload["syncing_infohashes"] = syncingHashes
	}
	body, _ := json.Marshal(payload)
	resp, winner, err := mirror.PostJSONWithFailover(ctx, d.httpClient, d.apiCandidates(), "/api/v1/swarm/heartbeat", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("heartbeat HTTP %d", resp.StatusCode)
	}
	var hbResp struct {
		HeldMeta map[string]catalog.HeldMeta `json:"held_meta,omitempty"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&hbResp)

	var heldMeta map[string]catalog.HeldMeta
	if len(hbResp.HeldMeta) > 0 {
		heldMeta = make(map[string]catalog.HeldMeta, len(hbResp.HeldMeta))
		for rawIH, hm := range hbResp.HeldMeta {
			h := strings.ToLower(strings.TrimSpace(rawIH))
			if isHex64(h) {
				heldMeta[h] = hm
			}
		}
	}

	sig := fmt.Sprintf("full=%d|slices=%d|sync=%d|%s|%s",
		len(fullHashes), len(sliceReports), len(syncingHashes),
		strings.Join(fullHashes, ","), strings.Join(syncingHashes, ","))
	if sig != d.lastHeartbeatSig {
		d.lastHeartbeatSig = sig
		log.Printf("[openface-seeder] heartbeat synced with %s (peer=%s, full=%d, slices=%d, syncing=%d)",
			winner, d.cfg.PeerID, len(fullHashes), len(sliceReports), len(syncingHashes))
	}
	return heldMeta, nil
}

func (d *Daemon) statePath() string {
	return filepath.Join(d.cfg.DataDir, "seeder_state.json")
}

func (d *Daemon) readLocalManifest(it adoptedRepo) (*manifest.Manifest, bool) {
	manifestDir := filepath.Join(d.cfg.DataDir, "manifests")
	candidates := []string{
		filepath.Join(manifestDir, safeArtifactNameWithHash(it.RepoID, it.Subset, it.InfoHashV2)+".manifest.json"),
		filepath.Join(manifestDir, safeArtifactName(it.RepoID, it.Subset)+".manifest.json"),
	}
	for _, p := range candidates {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var m manifest.Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		if m.InfoHashV2 != "" && !strings.EqualFold(strings.TrimSpace(m.InfoHashV2), it.InfoHashV2) {
			continue
		}
		return &m, true
	}
	return nil, false
}

// isDustOnlyPersistedRecord reports whether a persisted partial record in seeder_state.json
// holds exclusively metadata/tokenizer dust slices (<32 MiB on >=1 GiB archive, or <1 MiB partial).
func (d *Daemon) isDustOnlyPersistedRecord(it adoptedRepo) bool {
	if it.Full {
		return false
	}
	if m, ok := d.readLocalManifest(it); ok && m.TotalSizeBytes >= (1<<30) {
		if len(m.Files) > 0 && len(it.Slices) > 0 {
			specs, _ := catalog.ComputeSlices(m.Files)
			byID := make(map[string]catalog.SliceSpec, len(specs))
			for _, sl := range specs {
				byID[sl.SliceID] = sl
			}
			matched := 0
			allDust := true
			for _, sid := range it.Slices {
				sl, exists := byID[strings.TrimSpace(sid)]
				if !exists {
					continue
				}
				matched++
				if !isDustSlice(m.TotalSizeBytes, sl.SizeBytes) {
					allDust = false
					break
				}
			}
			if matched > 0 && allDust {
				return true
			}
		}
		if it.SizeBytes < (32 << 20) {
			return true
		}
	}
	return it.SizeBytes < (1 << 20)
}

func (d *Daemon) loadState() {
	raw, err := os.ReadFile(d.statePath())
	if err != nil {
		return
	}
	var items []adoptedRepo
	if err := json.Unmarshal(raw, &items); err != nil {
		return
	}
	dropped := false
	for _, it := range items {
		ih := strings.ToLower(strings.TrimSpace(it.InfoHashV2))
		if !isHex64(ih) {
			dropped = true
			continue
		}
		it.InfoHashV2 = ih
		// v0.1 backward compatibility: state files without "full" or "slices" represent whole archives!
		if !it.Full && len(it.Slices) == 0 {
			it.Full = true
		}
		if it.SizeBytes < 0 {
			it.SizeBytes = 0
		}
		// Safe startup self-heal: skip dust-only partial slice records (frees slot without
		// touching seeder_stats.json, peer_id, or any real downloaded weights).
		if d.isDustOnlyPersistedRecord(it) {
			log.Printf("[openface-seeder] self-heal: removing dust-only partial slice record %s (%dB, slices=%v) to free slot",
				it.RepoID, it.SizeBytes, it.Slices)
			dropped = true
			continue
		}
		// Guard against corrupted/incomplete partial slice state missing slice_files:
		// never pass nil allowedPaths for a partial record, which would call DownloadAll() and exceed budget.
		if !it.Full && len(it.SliceFiles) == 0 {
			log.Printf("[openface-seeder] dropping unrestorable partial slice record %s missing slice_files (protects storage budget)", it.RepoID)
			dropped = true
			continue
		}
		if d.p2pEngine != nil {
			tPath := filepath.Join(d.cfg.DataDir, "torrents", ih+".torrent")
			tBytes, _ := os.ReadFile(tPath)
			if len(tBytes) > 0 {
				if v1, v2, err := torrentpack.VerifyTorrentInfoHashes(tBytes); err != nil || !strings.EqualFold(v2, ih) ||
					(it.InfoHashV1 != "" && !strings.EqualFold(v1, it.InfoHashV1)) {
					log.Printf("[openface-seeder] discarding corrupted cached torrent %s on startup; will refetch", tPath)
					_ = os.Remove(tPath)
					tBytes = nil
				}
			}
			if len(tBytes) == 0 && strings.TrimSpace(it.MagnetURI) == "" {
				log.Printf("[openface-seeder] dropping unrestorable record %s (missing both local .torrent and magnet_uri)", it.RepoID)
				dropped = true
				continue
			}
			var allowed map[string]bool
			if !it.Full && len(it.SliceFiles) > 0 {
				allowed = make(map[string]bool, len(it.SliceFiles))
				for _, p := range it.SliceFiles {
					allowed[p] = true
				}
			}
			if _, err := d.p2pEngine.SeedArchiveSlice(tBytes, it.MagnetURI, allowed); err != nil {
				log.Printf("[openface-seeder] dropping unrestorable p2p record %s: %v", it.RepoID, err)
				dropped = true
				continue
			}
		}
		d.adopted[ih] = it
		d.usedBytes += it.SizeBytes
	}
	if dropped {
		d.saveState()
	}
}

func (d *Daemon) refreshAdoptedSnapshot() {
	snap := make([]AdoptedSummary, 0, len(d.adopted))
	names := make(map[string]string)
	for _, rec := range d.adopted {
		if rec.InfoHashV1 != "" {
			names[strings.ToLower(rec.InfoHashV1)] = rec.RepoID
		}
		if len(rec.InfoHashV2) >= 40 {
			names[strings.ToLower(rec.InfoHashV2[:40])] = rec.RepoID
		}
		var tierCopy *int
		if rec.Tier != nil {
			t := *rec.Tier
			tierCopy = &t
		}
		snap = append(snap, AdoptedSummary{
			RepoID:     rec.RepoID,
			RepoType:    rec.RepoType,
			Subset:      rec.Subset,
			InfoHashV1:  rec.InfoHashV1,
			InfoHashV2:  rec.InfoHashV2,
			TorrentName: rec.TorrentName,
			SizeBytes:   rec.SizeBytes,
			Full:       rec.Full,
			Slices:     append([]string(nil), rec.Slices...),
			Tier:       tierCopy,
			Endangered: rec.Endangered,
			Rescued:    rec.Rescued,
		})
	}
	d.mu.Lock()
	d.adoptedSnap = snap
	d.dashboardNames = names
	d.usedBytesSnap = d.usedBytes
	d.mu.Unlock()
}

func (d *Daemon) saveState() {
	d.refreshAdoptedSnapshot()
	if d.cfg.DryRun {
		return
	}
	items := make([]adoptedRepo, 0, len(d.adopted))
	for _, it := range d.adopted {
		items = append(items, it)
	}
	raw, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return
	}
	dst := d.statePath()
	f, err := os.CreateTemp(filepath.Dir(dst), ".seeder-state-*.tmp")
	if err != nil {
		return
	}
	tmp := f.Name()
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := renameWithRetry(tmp, dst); err != nil {
		_ = os.Remove(tmp)
	}
	d.rewriteMagnetsFile()
}

// rewriteMagnetsFile atomically regenerates magnets.txt from the active full-archive d.adopted set
// instead of appending unboundedly across adoptions and evictions.
func (d *Daemon) rewriteMagnetsFile() {
	if d.cfg.DryRun || d.cfg.DataDir == "" {
		return
	}
	seen := make(map[string]bool, len(d.adopted))
	lines := make([]string, 0, len(d.adopted))
	for _, rec := range d.adopted {
		if !rec.Full {
			continue
		}
		m := strings.TrimSpace(rec.MagnetURI)
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		lines = append(lines, m)
	}
	magnetPath := filepath.Join(d.cfg.DataDir, "magnets.txt")
	if len(lines) == 0 {
		if _, err := os.Stat(magnetPath); os.IsNotExist(err) {
			return
		}
	}
	sort.Strings(lines)
	var content []byte
	if len(lines) > 0 {
		content = []byte(strings.Join(lines, "\n") + "\n")
	}
	f, err := os.CreateTemp(d.cfg.DataDir, ".magnets-*.tmp")
	if err != nil {
		return
	}
	tmp := f.Name()
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := renameWithRetry(tmp, magnetPath); err != nil {
		_ = os.Remove(tmp)
	}
}

func safeArtifactNameWithHash(repoID, subset, infoHashV2 string) string {
	base := safeArtifactName(repoID, subset)
	ih := strings.ToLower(strings.TrimSpace(infoHashV2))
	if len(ih) >= 12 {
		if len(base) > 147 {
			base = base[:147]
		}
		return base + "-" + ih[:12]
	}
	return base
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func safeArtifactName(repoID, subset string) string {
	raw := strings.ReplaceAll(strings.Trim(repoID, "/"), "/", "--")
	if subset != "" {
		raw += "--" + subset
	}
	clean := torrentpack.SanitizeSubsetLabel(raw)
	if clean == "" {
		return "archive"
	}
	if len(clean) > 160 {
		clean = clean[:160]
	}
	return clean
}

// safeRemoveUnder deletes targetName ONLY if the resolved path sits strictly inside rootDir.
func safeRemoveUnder(rootDir, targetName string) {
	if targetName == "" || strings.Contains(targetName, "..") || strings.ContainsAny(targetName, "/\\") {
		return
	}
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return
	}
	candidate, err := filepath.Abs(filepath.Join(absRoot, targetName))
	if err != nil {
		return
	}
	if candidate == absRoot || !strings.HasPrefix(candidate, absRoot+string(filepath.Separator)) {
		return
	}
	_ = os.RemoveAll(candidate)
}

func (d *Daemon) now() time.Time {
	if d.nowFn != nil {
		return d.nowFn()
	}
	return time.Now()
}

func (d *Daemon) diskCheckPath() string {
	swarmDir := filepath.Join(d.cfg.DataDir, "swarm")
	if fi, err := os.Stat(swarmDir); err == nil && fi.IsDir() {
		return swarmDir
	}
	if d.cfg.DryRun && d.cfg.DataDir != "" {
		// In --dry-run mode DataDir is intentionally not created; walk up to the nearest
		// existing ancestor so free-space checks evaluate the target mountpoint accurately.
		p := filepath.Clean(d.cfg.DataDir)
		for {
			if _, err := os.Stat(p); err == nil {
				return p
			}
			parent := filepath.Dir(p)
			if parent == p {
				break
			}
			p = parent
		}
	}
	return d.cfg.DataDir
}

func (d *Daemon) availableDiskBytes() (int64, error) {
	fn := d.diskFreeFn
	if fn == nil {
		fn = AvailableDiskBytes
	}
	return fn(d.diskCheckPath())
}

func (d *Daemon) volumeDiskUsage() (DiskUsage, error) {
	path := d.diskCheckPath()
	if d.diskUsageFn != nil {
		return d.diskUsageFn(path)
	}
	if d.diskFreeFn != nil {
		free, err := d.diskFreeFn(path)
		if err != nil {
			return DiskUsage{}, err
		}
		return DiskUsage{FreeBytes: free}, nil
	}
	return VolumeDiskUsage(path)
}

func addInt64Sat(a, b int64) int64 {
	if a < 0 {
		a = 0
	}
	if b < 0 {
		b = 0
	}
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// fitsStorageBudgetAfterFree reports whether adopting neededBytes after freeing freedBudget
// from usedBytes satisfies budget (always true when budget <= 0, i.e. unlimited).
// Uses exact checked uint64 arithmetic instead of clamped remainingBudget(), so lowering
// StorageBudget below usedBytes never causes destructive evictions that still cannot adopt.
func fitsStorageBudgetAfterFree(usedBytes, freedBudget, neededBytes, budget int64) bool {
	if budget <= 0 {
		return true
	}
	if usedBytes < 0 {
		usedBytes = 0
	}
	if freedBudget < 0 {
		freedBudget = 0
	}
	if neededBytes < 0 {
		neededBytes = 0
	}
	var remainingUsed uint64
	if uint64(usedBytes) > uint64(freedBudget) {
		remainingUsed = uint64(usedBytes) - uint64(freedBudget)
	}
	uBudget := uint64(budget)
	uNeeded := uint64(neededBytes)
	return uNeeded <= uBudget && remainingUsed <= uBudget-uNeeded
}

// hasEnoughSpaceAfterFree evaluates (avail + freed >= needed + minFree) using uint64 sums
// so two large non-negative int64 values can never overflow.
func hasEnoughSpaceAfterFree(avail, freed, needed, minFree int64) bool {
	if avail < 0 {
		avail = 0
	}
	if freed < 0 {
		freed = 0
	}
	if needed < 0 {
		needed = 0
	}
	if minFree < 0 {
		minFree = 0
	}
	return uint64(avail)+uint64(freed) >= uint64(needed)+uint64(minFree)
}

// reclaimableLocalDiskBytes returns the conservative number of actual allocated local disk
// bytes that evicting rec will free from DataDir/swarm/<TorrentName>. External watch-dir mode
// always returns 0 because deleting a handoff .torrent does not reclaim external client storage.
func (d *Daemon) reclaimableLocalDiskBytes(rec adoptedRepo) int64 {
	if d.isExternalWatchOnly() {
		return 0
	}
	targetName := strings.TrimSpace(rec.TorrentName)
	if targetName == "" || targetName == "." || targetName == ".." ||
		strings.Contains(targetName, "..") || strings.ContainsAny(targetName, "/\\") {
		return 0
	}
	swarmRoot := filepath.Join(d.cfg.DataDir, "swarm")
	absRoot, err := filepath.Abs(swarmRoot)
	if err != nil {
		return 0
	}
	candidate, err := filepath.Abs(filepath.Join(absRoot, targetName))
	if err != nil || candidate == absRoot || !strings.HasPrefix(candidate, absRoot+string(filepath.Separator)) {
		return 0
	}
	lfi, err := os.Lstat(candidate)
	if err != nil || lfi.Mode()&os.ModeSymlink != 0 {
		return 0
	}
	var total int64
	if lfi.Mode().IsRegular() {
		total = allocatedFileBytes(lfi)
	} else if lfi.IsDir() {
		_ = filepath.WalkDir(candidate, func(_ string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
				return nil
			}
			if fi, infoErr := entry.Info(); infoErr == nil {
				total = addInt64Sat(total, allocatedFileBytes(fi))
			}
			return nil
		})
	}
	if rec.SizeBytes > 0 && total > rec.SizeBytes {
		total = rec.SizeBytes
	}
	return total
}

func isInternalOrLoopbackAPIHost(rawHost string) bool {
	h := strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(rawHost, "[]"))), ".")
	if h == "" ||
		h == "metadata.google.internal" || strings.HasSuffix(h, ".metadata.google.internal") ||
		h == "metadata.goog" || strings.HasSuffix(h, ".metadata.goog") {
		return false
	}
	if ip := net.ParseIP(h); ip != nil {
		// Permit explicitly configured loopback / RFC1918 / CGNAT / ULA hosts while
		// keeping cloud metadata, link-local, unspecified, and multicast IPs unconditionally blocked.
		return fastfetch.IsBlockedIP(ip, false) && !fastfetch.IsBlockedIP(ip, true)
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") ||
		h == "local" || strings.HasSuffix(h, ".local") ||
		h == "internal" || strings.HasSuffix(h, ".internal") ||
		h == "home.arpa" || strings.HasSuffix(h, ".home.arpa") ||
		h == "localdomain" || strings.HasSuffix(h, ".localdomain") ||
		h == "lan" || strings.HasSuffix(h, ".lan") ||
		!strings.Contains(h, ".") {
		return true
	}
	return false
}

func configuredInternalAPIHosts(catalogAPI string, mirrors []string) []string {
	candidates := mirror.BuildCandidateList(catalogAPI, mirrors)
	seen := make(map[string]bool, len(candidates))
	var out []string
	for _, raw := range candidates {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil {
			continue
		}
		h := strings.TrimRight(strings.ToLower(strings.TrimSpace(strings.Trim(u.Hostname(), "[]"))), ".")
		if h == "" || seen[h] || !isInternalOrLoopbackAPIHost(h) {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}

func (d *Daemon) pendingUnallocatedForRecWithProgress(ih string, rec adoptedRepo, progress []p2p.TorrentProgress) int64 {
	if d.isExternalWatchOnly() || rec.SizeBytes <= 0 {
		return 0
	}
	if tp, ok := matchTorrentProgress(ih, rec, progress); ok {
		if tp.Seeding {
			// 100% written and verified on disk: never charge phantom pending debt for
			// ZFS/Btrfs/APFS compression, sparse weights/Parquet, hardlinked cross-seeds,
			// or legacy records whose logical SizeBytes exceeds physical allocated blocks.
			return 0
		}
		allocated := d.reclaimableLocalDiskBytes(rec)
		fallback := rec.SizeBytes - allocated
		if fallback <= 0 {
			return 0
		}
		if tp.TargetBytes > 0 {
			completed := tp.BytesCompleted
			if completed < 0 {
				completed = 0
			}
			remaining := tp.TargetBytes - completed
			if remaining <= 0 {
				return 0
			}
			if remaining < fallback {
				return remaining
			}
		}
		return fallback
	}
	allocated := d.reclaimableLocalDiskBytes(rec)
	if allocated >= rec.SizeBytes {
		return 0
	}
	return rec.SizeBytes - allocated
}

func (d *Daemon) pendingUnallocatedForRec(rec adoptedRepo) int64 {
	return d.pendingUnallocatedForRecWithProgress(rec.InfoHashV2, rec, d.snapshotProgress())
}

func (d *Daemon) pendingUnallocatedDiskBytesWithProgress(progress []p2p.TorrentProgress) int64 {
	if d.isExternalWatchOnly() {
		return 0
	}
	var total int64
	for ih, rec := range d.adopted {
		total = addInt64Sat(total, d.pendingUnallocatedForRecWithProgress(ih, rec, progress))
	}
	return total
}

// pendingUnallocatedDiskBytes returns the conservative sum of committed bytes across locally
// adopted archives that have not yet been allocated on disk (both real in-flight downloads
// whose blocks aren't written yet and DryRun simulated adoptions). External watch-only mode
// returns 0 because storage is managed by an external BitTorrent client.
func (d *Daemon) pendingUnallocatedDiskBytes() int64 {
	if d.isExternalWatchOnly() {
		return 0
	}
	return d.pendingUnallocatedDiskBytesWithProgress(d.snapshotProgress())
}

func effectiveAvailableDiskBytes(avail, pending int64) int64 {
	if avail <= 0 {
		return 0
	}
	if pending <= 0 {
		return avail
	}
	if pending >= avail {
		return 0
	}
	return avail - pending
}

// hasEnoughDiskSpaceAfterReclaim checks (avail + freed) >= (pending + needed + minFree)
// without signed or unsigned 64-bit integer overflow.
func hasEnoughDiskSpaceAfterReclaim(avail, freed, pending, needed, minFree int64) bool {
	if avail < 0 {
		avail = 0
	}
	if freed < 0 {
		freed = 0
	}
	if pending < 0 {
		pending = 0
	}
	if needed < 0 {
		needed = 0
	}
	if minFree < 0 {
		minFree = 0
	}
	supply := uint64(avail) + uint64(freed)
	if supply < uint64(pending) {
		return false
	}
	supply -= uint64(pending)
	if supply < uint64(needed) {
		return false
	}
	supply -= uint64(needed)
	return supply >= uint64(minFree)
}

func (d *Daemon) hasEnoughDiskSpace(neededBytes int64, label string) bool {
	if d.cfg.MinFreeDiskBytes <= 0 {
		return true
	}
	avail, err := d.availableDiskBytes()
	if err != nil {
		log.Printf("[openface-seeder] DISK SAFETY: unable to check free space on %s (%v); refusing adoption of %s",
			d.diskCheckPath(), err, label)
		return false
	}
	if neededBytes < 0 {
		neededBytes = 0
	}
	pending := d.pendingUnallocatedDiskBytes()
	effectiveAvail := effectiveAvailableDiskBytes(avail, pending)
	if !hasEnoughSpaceAfterFree(effectiveAvail, 0, neededBytes, d.cfg.MinFreeDiskBytes) {
		log.Printf("[openface-seeder] DISK SAFETY: refusing adoption of %s (needs %s, free %s, pending %s, effective free %s, min-free-disk floor %s)",
			label, formatHumanBytes(neededBytes), formatHumanBytes(avail), formatHumanBytes(pending), formatHumanBytes(effectiveAvail), formatHumanBytes(d.cfg.MinFreeDiskBytes))
		return false
	}
	return true
}

func (d *Daemon) evaluateBandwidthLimits(t time.Time) (upBps, downBps int64, activeRule string) {
	if d.schedule != nil {
		if up, down, rule, matched := d.schedule.EvaluateWithDefaults(t, d.cfg.MaxUploadBytesPerSec, d.cfg.MaxDownloadBytesPerSec); matched {
			return up, down, rule
		}
	}
	return d.cfg.MaxUploadBytesPerSec, d.cfg.MaxDownloadBytesPerSec, ""
}

func (d *Daemon) applyBandwidthSchedule(t time.Time) {
	wantUp, wantDown, wantRule := d.evaluateBandwidthLimits(t)

	d.mu.Lock()
	changed := !d.scheduleApplied ||
		wantUp != d.activeMaxUpBps ||
		wantDown != d.activeMaxDownBps ||
		wantRule != d.activeScheduleRule
	d.activeMaxUpBps = wantUp
	d.activeMaxDownBps = wantDown
	d.activeScheduleRule = wantRule
	d.scheduleApplied = true
	d.mu.Unlock()

	if !changed {
		return
	}
	if d.rateLimitFn != nil {
		d.rateLimitFn(wantUp, wantDown)
	} else if d.p2pEngine != nil {
		d.p2pEngine.SetRateLimits(wantUp, wantDown)
	}
	if wantRule != "" {
		log.Printf("[openface-seeder] bandwidth schedule active rule %q (up=%s, down=%s)",
			wantRule, formatRateLimit(wantUp), formatRateLimit(wantDown))
	} else if d.schedule != nil {
		log.Printf("[openface-seeder] bandwidth schedule fallback to default limits (up=%s, down=%s)",
			formatRateLimit(wantUp), formatRateLimit(wantDown))
	}
}

func formatRateLimit(bps int64) string {
	if bps <= 0 {
		return "unlimited"
	}
	return formatHumanBytes(bps) + "/s"
}

const natStatusRefreshInterval = 30 * time.Minute

func (d *Daemon) refreshNATStatusIfDue(ctx context.Context) {
	if d.p2pEngine == nil || d.cfg.DryRun {
		return
	}
	now := d.now()
	d.mu.RLock()
	due := d.natCheckedAt.IsZero() || now.Sub(d.natCheckedAt) >= natStatusRefreshInterval
	d.mu.RUnlock()
	if !due {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	nat := d.p2pEngine.NATStatus(pctx)
	cancel()

	d.mu.Lock()
	d.natStatusSnap = &nat
	d.natCheckedAt = now
	d.mu.Unlock()
}

func (d *Daemon) cachedNATStatus() *p2p.NATStatus {
	d.mu.RLock()
	snap := d.natStatusSnap
	d.mu.RUnlock()
	if snap != nil {
		cp := *snap
		// Refresh live listen port & inbound status without blocking.
		if d.p2pEngine != nil {
			fast := d.p2pEngine.FastNATStatus()
			if fast.ListenPort > 0 {
				cp.ListenPort = fast.ListenPort
			}
			if fast.ExternalReachable == p2p.NATReachableOpen {
				cp.ExternalReachable = p2p.NATReachableOpen
			}
		}
		return &cp
	}
	if d.p2pEngine != nil {
		fast := d.p2pEngine.FastNATStatus()
		return &fast
	}
	return &p2p.NATStatus{
		ListenPort:        d.cfg.ListenPort,
		UPnPEnabled:       !d.cfg.DisableUPnP,
		ExternalReachable: p2p.NATReachableUnknown,
		Detail:            "embedded P2P inactive",
	}
}

func normalizeRepoType(rt string) string {
	switch strings.ToLower(strings.TrimSpace(rt)) {
	case "dataset", "datasets":
		return "dataset"
	case "space", "spaces":
		return "space"
	default:
		return "model"
	}
}

func parseStrictRepoType(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "model", "models":
		return "model", true
	case "dataset", "datasets":
		return "dataset", true
	case "space", "spaces":
		return "space", true
	default:
		return "", false
	}
}

func parsePluralRepoType(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "models":
		return "model", true
	case "datasets":
		return "dataset", true
	case "spaces":
		return "space", true
	default:
		return "", false
	}
}

func isValidPinSegment(seg string) bool {
	return seg != "" && seg != "." && seg != ".." &&
		!strings.Contains(seg, "..") &&
		!strings.ContainsAny(seg, "?#\\:")
}

// parsePinToken parses a user or canonical pin specification while cleanly separating
// explicitly typed pins from untyped <repo> / <org>/<repo> pins:
//   - Explicitly typed:
//     - colon syntax:   model:<x>, dataset:<x>, space:<x> (singular/plural; <x> is <repo> or <org>/<repo>)
//     - plural 2-seg:   models/<repo>, datasets/<repo>, spaces/<repo>
//     - 3-segment path: model/<org>/<repo>, models/<org>/<repo>, dataset/<org>/<repo>, ...
//   - Untyped:
//     - 1-segment:      <repo> (e.g. "gpt2")
//     - 2-segment:      <org>/<repo> (e.g. "Qwen/Qwen3-8B", "model/custom-repo")
//
// Invalid 3-segment prefixes (e.g. "typo/org/repo"), invalid colon prefixes, >3 segments,
// and path-traversal segments return ok == false.
func parsePinToken(raw string) (repoType string, repoParts []string, explicit bool, ok bool) {
	s := strings.ToLower(strings.Trim(strings.TrimSpace(raw), "/"))
	if s == "" {
		return "", nil, false, false
	}
	if prefix, rest, hasColon := strings.Cut(s, ":"); hasColon {
		rt, validType := parseStrictRepoType(prefix)
		if !validType {
			return "", nil, false, false
		}
		rest = strings.Trim(strings.TrimSpace(rest), "/")
		if rest == "" {
			return "", nil, false, false
		}
		parts := strings.Split(rest, "/")
		if len(parts) < 1 || len(parts) > 2 {
			return "", nil, false, false
		}
		for _, seg := range parts {
			if !isValidPinSegment(seg) {
				return "", nil, false, false
			}
		}
		return rt, parts, true, true
	}
	parts := strings.Split(s, "/")
	if len(parts) < 1 || len(parts) > 3 {
		return "", nil, false, false
	}
	for _, seg := range parts {
		if !isValidPinSegment(seg) {
			return "", nil, false, false
		}
	}
	switch len(parts) {
	case 3:
		rt, validType := parseStrictRepoType(parts[0])
		if !validType {
			return "", nil, false, false
		}
		return rt, parts[1:], true, true
	case 2:
		if rt, isPlural := parsePluralRepoType(parts[0]); isPlural {
			return rt, parts[1:], true, true
		}
		return "", parts, false, true
	default: // len(parts) == 1
		return "", parts, false, true
	}
}

func normalizePinToken(raw string) string {
	rt, parts, explicit, ok := parsePinToken(raw)
	if !ok {
		return ""
	}
	rid := strings.Join(parts, "/")
	if explicit {
		return rt + ":" + rid
	}
	return rid
}

func normalizePinnedRepos(raw []string) (map[string]bool, []string) {
	if len(raw) == 0 {
		return nil, nil
	}
	set := make(map[string]bool, len(raw))
	list := make([]string, 0, len(raw))
	for _, item := range raw {
		norm := normalizePinToken(item)
		if norm == "" || set[norm] {
			continue
		}
		set[norm] = true
		list = append(list, norm)
	}
	sort.Strings(list)
	if len(list) == 0 {
		return nil, nil
	}
	return set, list
}

func normalizeOrgSet(raw []string) map[string]bool {
	if len(raw) == 0 {
		return nil
	}
	set := make(map[string]bool, len(raw))
	for _, item := range raw {
		org := strings.ToLower(strings.Trim(strings.TrimSpace(item), "/"))
		if org != "" {
			set[org] = true
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

func normalizeExcludePatterns(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		pat := strings.ToLower(strings.TrimSpace(item))
		pat = strings.TrimPrefix(pat, "/")
		if pat == "" || seen[pat] {
			continue
		}
		seen[pat] = true
		out = append(out, pat)
	}
	return out
}

func (d *Daemon) isPinned(repoType, repoID string) bool {
	if len(d.pinnedSet) == 0 {
		return false
	}
	rid := strings.ToLower(strings.Trim(strings.TrimSpace(repoID), "/"))
	if rid == "" || strings.Contains(rid, ":") {
		return false
	}
	if d.pinnedSet[rid] {
		return true
	}
	typed := normalizeRepoType(repoType) + ":" + rid
	return d.pinnedSet[typed]
}

func (d *Daemon) markMatchedPins(repoType, repoID string, seen map[string]bool) {
	rid := strings.ToLower(strings.Trim(strings.TrimSpace(repoID), "/"))
	if rid == "" || strings.Contains(rid, ":") {
		return
	}
	if d.pinnedSet[rid] {
		seen[rid] = true
	}
	typed := normalizeRepoType(repoType) + ":" + rid
	if d.pinnedSet[typed] {
		seen[typed] = true
	}
}

func (d *Daemon) hasAdoptedPinFull(pin string) bool {
	norm := normalizePinToken(pin)
	if norm == "" {
		return false
	}
	for _, rec := range d.adopted {
		if !rec.Full {
			continue
		}
		rid := strings.ToLower(strings.Trim(strings.TrimSpace(rec.RepoID), "/"))
		if rid == "" || strings.Contains(rid, ":") {
			continue
		}
		typed := normalizeRepoType(rec.RepoType) + ":" + rid
		if norm == rid || norm == typed {
			return true
		}
	}
	return false
}

func (d *Daemon) fetchPinnedEntry(ctx context.Context, pin string) (catalog.Entry, bool) {
	rt, parts, explicit, ok := parsePinToken(pin)
	if !ok {
		return catalog.Entry{}, false
	}
	escapedParts := make([]string, len(parts))
	for i, seg := range parts {
		escapedParts[i] = url.PathEscape(seg)
	}
	escapedRepo := strings.Join(escapedParts, "/")

	type pinTarget struct {
		rt          string
		escapedRepo string
	}
	var targets []pinTarget
	if explicit {
		targets = append(targets, pinTarget{
			rt:          rt,
			escapedRepo: escapedRepo,
		})
	} else {
		targets = append(targets,
			pinTarget{rt: "model", escapedRepo: escapedRepo},
			pinTarget{rt: "dataset", escapedRepo: escapedRepo},
		)
	}

	for _, t := range targets {
		reqPath := fmt.Sprintf("/api/v1/repos/%s/%s?default_subset=1", url.PathEscape(t.rt), t.escapedRepo)
		resp, _, err := mirror.GetWithFailover(ctx, d.httpClient, d.apiCandidates(), reqPath)
		if err != nil {
			continue
		}
		var entry catalog.Entry
		var ok bool
		if resp.StatusCode == http.StatusOK {
			if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&entry); err == nil {
				ih := strings.ToLower(strings.TrimSpace(entry.Manifest.InfoHashV2))
				if isHex64(ih) && entry.HasTorrentBlob && (!explicit || normalizeRepoType(entry.Manifest.RepoType) == rt) {
					ok = true
				}
			}
		}
		_ = resp.Body.Close()
		if ok {
			return entry, true
		}
	}
	return catalog.Entry{}, false
}

func orgOfRepoID(repoID string) string {
	rid := strings.ToLower(strings.Trim(strings.TrimSpace(repoID), "/"))
	if idx := strings.IndexByte(rid, '/'); idx >= 0 {
		return rid[:idx]
	}
	return rid
}

func matchesAnyExcludePattern(repoType, repoID string, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	rid := strings.ToLower(strings.Trim(strings.TrimSpace(repoID), "/"))
	if rid == "" {
		return false
	}
	typed := normalizeRepoType(repoType) + "/" + rid
	for _, pat := range patterns {
		if pat == "" {
			continue
		}
		if rid == pat || typed == pat {
			return true
		}
		if strings.HasSuffix(pat, "/") {
			if strings.HasPrefix(rid, pat) || strings.HasPrefix(typed, pat) {
				return true
			}
		}
		if !strings.Contains(pat, "/") && !strings.ContainsAny(pat, "*?[") {
			if strings.HasPrefix(rid, pat+"/") {
				return true
			}
		}
		if ok, _ := path.Match(pat, rid); ok {
			return true
		}
		if ok, _ := path.Match(pat, typed); ok {
			return true
		}
	}
	return false
}

func (d *Daemon) matchesFilters(entry catalog.Entry) bool {
	if d.isPinned(entry.Manifest.RepoType, entry.Manifest.RepoID) {
		return true
	}
	if d.cfg.ModelsOnly && normalizeRepoType(entry.Manifest.RepoType) != "model" {
		return false
	}
	if len(d.onlyOrgs) > 0 {
		if !d.onlyOrgs[orgOfRepoID(entry.Manifest.RepoID)] {
			return false
		}
	}
	if len(d.excludePatterns) > 0 && matchesAnyExcludePattern(entry.Manifest.RepoType, entry.Manifest.RepoID, d.excludePatterns) {
		return false
	}
	return true
}

// loadOrCreatePeerID persists a stable node identity inside DataDir so container upgrades
// or restarts never temporarily double-count the same machine in swarm heartbeats.
// When dryRun is true, an existing peer_id is read if present, otherwise an ephemeral
// in-memory ID is returned without touching the filesystem.
func loadOrCreatePeerID(dataDir string, dryRun bool) string {
	idPath := filepath.Join(dataDir, "peer_id")
	if dataDir != "" {
		if raw, err := os.ReadFile(idPath); err == nil {
			if id := strings.TrimSpace(string(raw)); id != "" && len(id) <= 128 {
				return id
			}
		}
	}
	var b [6]byte
	if _, err := rand.Read(b[:]); err == nil {
		id := "openface-node-" + hex.EncodeToString(b[:])
		if !dryRun && dataDir != "" {
			_ = os.WriteFile(idPath, []byte(id+"\n"), 0o644)
		}
		return id
	}
	host, _ := os.Hostname()
	id := fmt.Sprintf("openface-node-%s", host)
	if !dryRun && dataDir != "" {
		_ = os.WriteFile(idPath, []byte(id+"\n"), 0o644)
	}
	return id
}

func formatRedactedProxySummary(p fastfetch.ProxyConfig) string {
	var parts []string
	if strings.TrimSpace(p.Catalog) != "" {
		parts = append(parts, "catalog="+fastfetch.RedactProxyURL(p.Catalog))
	}
	if strings.TrimSpace(p.WebSeed) != "" {
		parts = append(parts, "webseed="+fastfetch.RedactProxyURL(p.WebSeed))
	}
	pp := fastfetch.RedactProxyURL(p.P2P)
	if pp != "" {
		parts = append(parts, "p2p="+pp)
	}
	tr := fastfetch.RedactProxyURL(p.Tracker)
	if tr != "" && tr != pp {
		parts = append(parts, "tracker="+tr)
	}
	return strings.Join(parts, " ")
}

func (d *Daemon) catalogSnapshotTorrentPath() string {
	if strings.TrimSpace(d.cfg.DataDir) == "" {
		return ""
	}
	return filepath.Join(d.cfg.DataDir, catalogSnapshotTorrentFilename)
}

func (d *Daemon) loadCatalogSnapshotFromDisk() {
	if !d.cfg.SeedCatalog || d.cfg.DryRun || d.p2pEngine == nil {
		return
	}
	p := d.catalogSnapshotTorrentPath()
	if p == "" {
		return
	}
	f, err := os.Open(p)
	if err != nil {
		return
	}
	raw, readErr := io.ReadAll(io.LimitReader(f, maxCatalogTorrentFetchBytes+1))
	_ = f.Close()
	if readErr != nil || len(raw) == 0 || int64(len(raw)) > maxCatalogTorrentFetchBytes {
		log.Printf("[openface-seeder] discarding unreadable/oversized persisted catalog snapshot torrent %s", p)
		_ = os.Remove(p)
		return
	}
	sanitized, v1, v2, err := validateCatalogSnapshotTorrent(raw)
	if err != nil {
		log.Printf("[openface-seeder] SECURITY: discarding invalid persisted catalog snapshot torrent %s: %v", p, err)
		_ = os.Remove(p)
		return
	}
	if _, err := d.p2pEngine.SeedMetadataArchive(sanitized); err != nil {
		log.Printf("[openface-seeder] warning: failed to resume persisted catalog snapshot torrent: %v", err)
		return
	}
	d.mu.Lock()
	d.catalogInfoHashV2 = v2
	d.catalogInfoHashV1 = v1
	d.mu.Unlock()
	log.Printf("[openface-seeder] resumed P2P catalog snapshot seeding (%s, v2=%s)", syndicate.CatalogTorrentName, v2[:12])
}

func (d *Daemon) catalogRefreshJitter() time.Duration {
	if catalogSnapshotRefreshJitter <= 0 {
		return 0
	}
	if d.catalogJitterFn != nil {
		j := d.catalogJitterFn(catalogSnapshotRefreshJitter)
		if j < 0 {
			return 0
		}
		if j > catalogSnapshotRefreshJitter {
			return catalogSnapshotRefreshJitter
		}
		return j
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0
	}
	n := binary.BigEndian.Uint64(b[:])
	return time.Duration(n % uint64(catalogSnapshotRefreshJitter+1))
}

// syncCatalogSnapshot fetches /api/v1/snapshot/catalog.torrent (throttled to once every
// 6h + random 0..60m jitter once seeded), strictly validates its root name, single-file
// catalog.jsonl.gz layout, and <=128 MiB byte bound, then loads it into the embedded P2P
// engine via SeedMetadataArchive (keeping metadata bytes separate from model download stats)
// and drops any older snapshot. Errors are logged as concise warnings and never abort model seeding.
func (d *Daemon) syncCatalogSnapshot(ctx context.Context) {
	if !d.cfg.SeedCatalog || d.cfg.DryRun || d.p2pEngine == nil {
		return
	}
	now := d.now()
	d.mu.RLock()
	prevV2 := d.catalogInfoHashV2
	prevV1 := d.catalogInfoHashV1
	prevETag := d.catalogETag
	nextSync := d.catalogNextSyncAt
	lastSync := d.catalogSyncedAt
	d.mu.RUnlock()

	if prevV2 != "" {
		if !nextSync.IsZero() && now.Before(nextSync) {
			return
		}
		if nextSync.IsZero() && !lastSync.IsZero() && now.Sub(lastSync) < catalogSnapshotRefreshInterval {
			return
		}
	}

	var headers map[string]string
	if prevETag != "" {
		headers = map[string]string{"If-None-Match": prevETag}
	}
	resp, winner, err := mirror.GetWithHeadersFailover(ctx, d.httpClient, d.apiCandidates(), "/api/v1/snapshot/catalog.torrent", headers)
	if err != nil {
		log.Printf("[openface-seeder] catalog snapshot sync warning: %v", fastfetch.RedactURLError(err))
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		d.mu.Lock()
		d.catalogSyncedAt = now
		d.catalogNextSyncAt = now.Add(catalogSnapshotRefreshInterval + d.catalogRefreshJitter())
		d.mu.Unlock()
		return
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		log.Printf("[openface-seeder] catalog snapshot sync warning: GET %s/api/v1/snapshot/catalog.torrent returned HTTP %d", winner, resp.StatusCode)
		return
	}

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCatalogTorrentFetchBytes+1))
	if readErr != nil {
		log.Printf("[openface-seeder] catalog snapshot read warning (%s): %v", winner, readErr)
		return
	}
	if int64(len(raw)) > maxCatalogTorrentFetchBytes {
		log.Printf("[openface-seeder] SECURITY: rejected oversized catalog snapshot torrent (>%d bytes) from %s", maxCatalogTorrentFetchBytes, winner)
		return
	}

	sanitized, v1, v2, valErr := validateCatalogSnapshotTorrent(raw)
	if valErr != nil {
		log.Printf("[openface-seeder] SECURITY: rejected invalid catalog snapshot torrent from %s: %v", winner, valErr)
		return
	}

	if !d.cfg.AllowUnverified && d.enforceWitness {
		if wErr := d.verifyCatalogSnapshotWitness(ctx, winner, v1, v2); wErr != nil {
			log.Printf("[openface-seeder] SECURITY: refusing to seed unverified catalog snapshot torrent from %s: %v", winner, wErr)
			return
		}
	}

	newETag := strings.TrimSpace(resp.Header.Get("ETag"))
	if v2 == prevV2 {
		d.mu.Lock()
		if newETag != "" {
			d.catalogETag = newETag
		}
		d.catalogSyncedAt = now
		d.catalogNextSyncAt = now.Add(catalogSnapshotRefreshInterval + d.catalogRefreshJitter())
		d.mu.Unlock()
		return
	}

	neededBytes := int64(len(sanitized)) + catalogSnapshotPayloadSize(sanitized)
	if !d.hasEnoughDiskSpace(neededBytes, syndicate.CatalogTorrentName) {
		return
	}

	// Replace any older catalog snapshot before adding the new one so two torrents never
	// contend on the same <DataDir>/swarm/openface-catalog-snapshot/catalog.jsonl.gz path.
	if prevV2 != "" {
		d.p2pEngine.DropArchive(prevV2, prevV1, "")
		safeRemoveUnder(filepath.Join(d.cfg.DataDir, "swarm"), syndicate.CatalogTorrentName)
	}

	if _, seedErr := d.p2pEngine.SeedMetadataArchive(sanitized); seedErr != nil {
		log.Printf("[openface-seeder] catalog snapshot seed warning: %v", seedErr)
		if prevV2 != "" {
			d.mu.Lock()
			d.catalogInfoHashV2 = ""
			d.catalogInfoHashV1 = ""
			d.catalogETag = ""
			d.catalogNextSyncAt = time.Time{}
			d.mu.Unlock()
		}
		return
	}

	if dst := d.catalogSnapshotTorrentPath(); dst != "" {
		if wErr := writeCatalogSnapshotTorrentAtomic(dst, sanitized); wErr != nil {
			log.Printf("[openface-seeder] catalog snapshot persist warning (%s): %v", dst, wErr)
		}
	}

	d.mu.Lock()
	d.catalogInfoHashV2 = v2
	d.catalogInfoHashV1 = v1
	d.catalogETag = newETag
	d.catalogSyncedAt = now
	d.catalogNextSyncAt = now.Add(catalogSnapshotRefreshInterval + d.catalogRefreshJitter())
	d.mu.Unlock()

	if prevV2 != "" {
		log.Printf("[openface-seeder] updated P2P catalog snapshot (%s, v2=%s -> %s) from %s",
			syndicate.CatalogTorrentName, prevV2[:12], v2[:12], winner)
	} else {
		log.Printf("[openface-seeder] seeding P2P catalog snapshot (%s, v2=%s) from %s",
			syndicate.CatalogTorrentName, v2[:12], winner)
	}
}

func (d *Daemon) apiCandidatesPreferring(preferred string) []string {
	base := d.apiCandidates()
	pref := strings.TrimRight(strings.TrimSpace(preferred), "/")
	if pref == "" {
		return base
	}
	out := make([]string, 0, len(base)+1)
	out = append(out, pref)
	for _, c := range base {
		if strings.EqualFold(strings.TrimRight(strings.TrimSpace(c), "/"), pref) {
			continue
		}
		out = append(out, c)
	}
	return out
}

func catalogSnapshotPayloadSize(sanitized []byte) int64 {
	mi, err := metainfo.Load(bytes.NewReader(sanitized))
	if err != nil {
		return syndicate.MaxCatalogCompressedBytes
	}
	info, err := mi.UnmarshalInfo()
	if err != nil || info.TotalLength() <= 0 {
		return syndicate.MaxCatalogCompressedBytes
	}
	return info.TotalLength()
}

// verifyCatalogSnapshotWitness fetches the signed BEP-44 catalog pointer from /api/v1/dht/catalog,
// trying preferredBase (the exact mirror that served catalog.torrent) first before failing over to
// other mirrors, verifies its Ed25519 signature under openface:catalog:latest against d.trustedWitnesses,
// and confirms that the fetched catalog.torrent infohashes match the witness-signed pointer.
func (d *Daemon) verifyCatalogSnapshotWitness(ctx context.Context, preferredBase, v1, v2 string) error {
	resp, winner, err := mirror.GetWithFailover(ctx, d.httpClient, d.apiCandidatesPreferring(preferredBase), "/api/v1/dht/catalog")
	if err != nil {
		return fmt.Errorf("fetch /api/v1/dht/catalog: %w", fastfetch.RedactURLError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("GET %s/api/v1/dht/catalog returned HTTP %d", winner, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogDHTPointerFetchBytes+1))
	if err != nil {
		return fmt.Errorf("read /api/v1/dht/catalog from %s: %w", winner, err)
	}
	if int64(len(raw)) > maxCatalogDHTPointerFetchBytes {
		return fmt.Errorf("/api/v1/dht/catalog from %s exceeds %d-byte limit", winner, maxCatalogDHTPointerFetchBytes)
	}

	var wrapped struct {
		DHTRecord *dhtkeep.Record `json:"dht_record"`
		Record    *dhtkeep.Record `json:"record"`
	}
	var rec *dhtkeep.Record
	if json.Unmarshal(raw, &wrapped) == nil {
		if wrapped.DHTRecord != nil && strings.TrimSpace(wrapped.DHTRecord.PublicKeyHex) != "" {
			rec = wrapped.DHTRecord
		} else if wrapped.Record != nil && strings.TrimSpace(wrapped.Record.PublicKeyHex) != "" {
			rec = wrapped.Record
		}
	}
	if rec == nil {
		var direct dhtkeep.Record
		if json.Unmarshal(raw, &direct) == nil &&
			strings.TrimSpace(direct.PublicKeyHex) != "" &&
			strings.TrimSpace(direct.SigHex) != "" {
			rec = &direct
		}
	}
	if rec == nil {
		return fmt.Errorf("/api/v1/dht/catalog from %s is unsigned or missing dht_record", winner)
	}

	payload, _, err := syndicate.VerifyCatalogDHTRecord(rec, d.trustedWitnesses)
	if err != nil {
		return fmt.Errorf("verify /api/v1/dht/catalog from %s: %w", winner, err)
	}
	if !strings.EqualFold(payload.InfoHashV2, v2) {
		return fmt.Errorf("catalog snapshot infohash_v2 mismatch (torrent=%s, witness=%s)", v2, payload.InfoHashV2)
	}
	if v1 != "" && payload.InfoHashV1 != "" && !strings.EqualFold(payload.InfoHashV1, v1) {
		return fmt.Errorf("catalog snapshot infohash_v1 mismatch (torrent=%s, witness=%s)", v1, payload.InfoHashV1)
	}
	return nil
}

// validateCatalogSnapshotTorrent strictly validates a fetched catalog snapshot .torrent before
// loading it into the embedded P2P engine:
//   - Canonical BEP-3 bencode structure and <= 2 MiB metadata bound
//   - info.name == syndicate.CatalogTorrentName ("openface-catalog-snapshot")
//   - Contains ONLY a single file syndicate.CatalogSnapshotFilename ("catalog.jsonl.gz")
//     with no path traversal, no subdirectories, no extra files, no symlink/pad attributes
//   - Total payload size strictly in (0, syndicate.MaxCatalogCompressedBytes (128 MiB)]
//   - Outer trackers/nodes/webseeds sanitized via p2p.SanitizeTorrentBytes with InfoBytes preserved
func validateCatalogSnapshotTorrent(raw []byte) (sanitized []byte, infoHashV1 string, infoHashV2 string, err error) {
	if len(raw) == 0 {
		return nil, "", "", fmt.Errorf("empty catalog snapshot torrent")
	}
	if int64(len(raw)) > maxCatalogTorrentFetchBytes {
		return nil, "", "", fmt.Errorf("catalog snapshot torrent exceeds %d-byte metadata limit", maxCatalogTorrentFetchBytes)
	}
	infoRaw, err := bencode.ExtractInfoRaw(raw)
	if err != nil {
		return nil, "", "", fmt.Errorf("invalid catalog torrent bencode: %w", err)
	}
	v1, v2, err := torrentpack.VerifyTorrentInfoHashes(raw)
	if err != nil {
		return nil, "", "", fmt.Errorf("verify catalog torrent infohashes: %w", err)
	}
	v1 = strings.ToLower(strings.TrimSpace(v1))
	v2 = strings.ToLower(strings.TrimSpace(v2))
	if !isHex64(v2) {
		return nil, "", "", fmt.Errorf("invalid catalog torrent infohash_v2 %q", v2)
	}

	infoVal, err := bencode.Unmarshal(infoRaw)
	if err != nil {
		return nil, "", "", fmt.Errorf("decode catalog torrent info dict: %w", err)
	}
	infoDict, ok := infoVal.(map[string]any)
	if !ok {
		return nil, "", "", fmt.Errorf("catalog torrent info is not a dictionary")
	}
	nameBytes, ok := infoDict["name"].([]byte)
	if !ok || string(nameBytes) != syndicate.CatalogTorrentName {
		return nil, "", "", fmt.Errorf("catalog torrent info.name mismatch (got %q, want %q)", string(nameBytes), syndicate.CatalogTorrentName)
	}
	if nameUTF8, exists := infoDict["name.utf-8"]; exists {
		nb, ok := nameUTF8.([]byte)
		if !ok || string(nb) != syndicate.CatalogTorrentName {
			return nil, "", "", fmt.Errorf("catalog torrent info.name.utf-8 mismatch")
		}
	}
	pieceLen, ok := infoDict["piece length"].(int64)
	if !ok || !torrentpack.IsValidPieceLength(pieceLen) {
		return nil, "", "", fmt.Errorf("invalid catalog torrent piece length %v (must be power of 2 in [%d, %d])", infoDict["piece length"], torrentpack.BlockSize, torrentpack.MaxPieceLength)
	}
	if _, hasSingleLen := infoDict["length"]; hasSingleLen {
		return nil, "", "", fmt.Errorf("catalog torrent must not use root single-file length layout")
	}

	var v1Len int64 = -1
	if filesRaw, hasFiles := infoDict["files"]; hasFiles {
		filesList, ok := filesRaw.([]any)
		if !ok || len(filesList) != 1 {
			return nil, "", "", fmt.Errorf("catalog torrent info.files must contain exactly 1 file (%q)", syndicate.CatalogSnapshotFilename)
		}
		fileEntry, ok := filesList[0].(map[string]any)
		if !ok {
			return nil, "", "", fmt.Errorf("catalog torrent info.files[0] must be a dictionary")
		}
		if _, hasAttr := fileEntry["attr"]; hasAttr {
			return nil, "", "", fmt.Errorf("catalog torrent file entry must not specify attr")
		}
		pathList, ok := fileEntry["path"].([]any)
		if !ok || len(pathList) != 1 {
			return nil, "", "", fmt.Errorf("catalog torrent file path must be a single segment %q", syndicate.CatalogSnapshotFilename)
		}
		seg, ok := pathList[0].([]byte)
		if !ok || string(seg) != syndicate.CatalogSnapshotFilename {
			return nil, "", "", fmt.Errorf("catalog torrent file path mismatch (got %q, want %q)", string(seg), syndicate.CatalogSnapshotFilename)
		}
		if pathUTF8, exists := fileEntry["path.utf-8"]; exists {
			p8, ok := pathUTF8.([]any)
			if !ok || len(p8) != 1 {
				return nil, "", "", fmt.Errorf("catalog torrent path.utf-8 mismatch")
			}
			s8, ok := p8[0].([]byte)
			if !ok || string(s8) != syndicate.CatalogSnapshotFilename {
				return nil, "", "", fmt.Errorf("catalog torrent path.utf-8 mismatch")
			}
		}
		fLen, ok := fileEntry["length"].(int64)
		if !ok || fLen <= 0 || fLen > syndicate.MaxCatalogCompressedBytes {
			return nil, "", "", fmt.Errorf("catalog torrent file length %v out of allowed range (1..%d)", fileEntry["length"], syndicate.MaxCatalogCompressedBytes)
		}
		v1Len = fLen
	}

	var v2Len int64 = -1
	if ftRaw, hasFT := infoDict["file tree"]; hasFT {
		ft, ok := ftRaw.(map[string]any)
		if !ok || len(ft) != 1 {
			return nil, "", "", fmt.Errorf("catalog torrent info['file tree'] must contain exactly 1 entry (%q)", syndicate.CatalogSnapshotFilename)
		}
		entryVal, exists := ft[syndicate.CatalogSnapshotFilename]
		if !exists {
			return nil, "", "", fmt.Errorf("catalog torrent info['file tree'] missing %q", syndicate.CatalogSnapshotFilename)
		}
		entryDict, ok := entryVal.(map[string]any)
		if !ok || len(entryDict) != 1 {
			return nil, "", "", fmt.Errorf("catalog torrent file tree entry for %q must be a leaf", syndicate.CatalogSnapshotFilename)
		}
		leafRaw, exists := entryDict[""]
		if !exists {
			return nil, "", "", fmt.Errorf("catalog torrent file tree entry for %q must not be a directory", syndicate.CatalogSnapshotFilename)
		}
		leafDict, ok := leafRaw.(map[string]any)
		if !ok {
			return nil, "", "", fmt.Errorf("catalog torrent file tree leaf metadata must be a dictionary")
		}
		if _, hasAttr := leafDict["attr"]; hasAttr {
			return nil, "", "", fmt.Errorf("catalog torrent file tree leaf must not specify attr")
		}
		fLen, ok := leafDict["length"].(int64)
		if !ok || fLen <= 0 || fLen > syndicate.MaxCatalogCompressedBytes {
			return nil, "", "", fmt.Errorf("catalog torrent v2 file length %v out of allowed range (1..%d)", leafDict["length"], syndicate.MaxCatalogCompressedBytes)
		}
		if fLen > 0 {
			piecesRoot, ok := leafDict["pieces root"].([]byte)
			if !ok || len(piecesRoot) != 32 {
				return nil, "", "", fmt.Errorf("catalog torrent v2 file tree leaf missing valid 32-byte pieces root")
			}
		}
		v2Len = fLen
	}

	if v1Len < 0 && v2Len < 0 {
		return nil, "", "", fmt.Errorf("catalog torrent info dict has neither files nor file tree")
	}
	if v1Len >= 0 && v2Len >= 0 && v1Len != v2Len {
		return nil, "", "", fmt.Errorf("catalog torrent v1/v2 length mismatch (%d != %d)", v1Len, v2Len)
	}
	totalLen := v2Len
	if totalLen < 0 {
		totalLen = v1Len
	}

	hasV1Pieces := false
	if piecesRaw, exists := infoDict["pieces"]; exists {
		pieces, ok := piecesRaw.([]byte)
		if !ok || len(pieces) == 0 || len(pieces)%20 != 0 {
			return nil, "", "", fmt.Errorf("invalid catalog torrent v1 pieces field")
		}
		expectedPieces := (totalLen + pieceLen - 1) / pieceLen
		if int64(len(pieces)/20) != expectedPieces {
			return nil, "", "", fmt.Errorf("catalog torrent piece count mismatch (%d != %d)", len(pieces)/20, expectedPieces)
		}
		hasV1Pieces = true
	}
	if !hasV1Pieces {
		v1 = ""
	}

	sanitized, err = p2p.SanitizeTorrentBytes(raw)
	if err != nil || len(sanitized) == 0 {
		return nil, "", "", fmt.Errorf("sanitize catalog torrent: %w", err)
	}
	sanV1, sanV2, err := torrentpack.VerifyTorrentInfoHashes(sanitized)
	if err != nil || !strings.EqualFold(sanV2, v2) || (hasV1Pieces && !strings.EqualFold(sanV1, v1)) {
		return nil, "", "", fmt.Errorf("sanitized catalog torrent infohash mismatch")
	}
	mi, err := metainfo.Load(bytes.NewReader(sanitized))
	if err != nil {
		return nil, "", "", fmt.Errorf("load sanitized catalog metainfo: %w", err)
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return nil, "", "", fmt.Errorf("unmarshal sanitized catalog info: %w", err)
	}
	if info.Name != syndicate.CatalogTorrentName {
		return nil, "", "", fmt.Errorf("sanitized catalog info.name mismatch (%q)", info.Name)
	}
	if info.TotalLength() <= 0 || info.TotalLength() > syndicate.MaxCatalogCompressedBytes {
		return nil, "", "", fmt.Errorf("sanitized catalog total length %d out of bounds", info.TotalLength())
	}
	return sanitized, v1, v2, nil
}

func writeCatalogSnapshotTorrentAtomic(dst string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(dst), ".catalog-snapshot-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := renameWithRetry(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
