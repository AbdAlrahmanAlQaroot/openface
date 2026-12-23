// Command openface-seeder runs a self-healing community seeder node with embedded
// BitTorrent + Mainline DHT + BEP-19 WebSeed swarming and watch-folder handoff.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/seeder"
	"github.com/openface-ai/openface/pkg/updater"
)

var version = "0.5.0"

func main() {
	api := flag.String("api", envOr("OPENFACE_API", "https://openface.co"), "OpenFace catalog API URL")
	mirrorsStr := flag.String("mirrors", envOr("OPENFACE_MIRRORS", ""), "Optional comma-separated failover mirror URLs (default: automatic global HTTPS mirrors when using openface.co)")
	trustedWitnessesCSV := flag.String("trusted-witnesses", envOr("OPENFACE_TRUSTED_WITNESSES", ""), "Optional comma-separated Ed25519 witness public keys (hex) overriding OpenFace's pinned witnesses")
	allowUnverified := flag.Bool("allow-unverified", envBoolOr("OPENFACE_ALLOW_UNVERIFIED", false), "Allow adopting manifests without a trusted Ed25519 witness signature (unsafe)")
	peerID := flag.String("peer-id", envOr("OPENFACE_PEER_ID", ""), "Unique seeder node identifier")
	region := flag.String("region", envOr("OPENFACE_REGION", "global"), "Geographic region label (e.g. eu-central, us-east)")
	dataDir := flag.String("data-dir", envOr("OPENFACE_DATA_DIR", "/data"), "Local storage directory")
	watchDir := flag.String("watch-dir", envOr("TORRENT_WATCH_DIR", ""), "Optional BitTorrent client watch folder (defaults to <data-dir>/watch)")
	budgetStr := flag.String("budget", envOr("STORAGE_BUDGET", "500GB"), "Maximum storage budget (e.g. 100GB, 500GB, 2TB)")
	strategy := flag.String("strategy", envOr("STRATEGY", "endangered-first"), "Replication strategy: endangered-first or tier0-only")
	enableP2P := flag.Bool("p2p", envBoolOr("ENABLE_P2P", true), "Run embedded BitTorrent + Mainline DHT + WebSeed engine")
	enableUPnP := flag.Bool("upnp", envBoolOr("ENABLE_UPNP", true), "Enable automatic UPnP port forwarding on the BitTorrent listen port")
	listenPort := flag.Int("listen-port", envIntOr("TORRENT_PORT", 6881), "BitTorrent TCP/UDP listen port (0 = ephemeral)")
	maxUploadStr := flag.String("max-upload", envOr("MAX_UPLOAD_RATE", ""), "Optional upload rate cap per second (e.g. 10MB, 50MB, 0=unlimited)")
	maxDownloadStr := flag.String("max-download", envOr("MAX_DOWNLOAD_RATE", ""), "Optional download rate cap per second (e.g. 10MB, 50MB, 0=unlimited)")
	scheduleStr := flag.String("schedule", envOr("BANDWIDTH_SCHEDULE", ""), "Optional Quiet Hours bandwidth schedule (e.g. 23:00-07:00=unlimited,07:00-23:00=5MB)")
	pinStr := flag.String("pin", envOr("PIN_REPOS", ""), "Optional comma-separated repos to prioritize and never evict (e.g. Qwen/Qwen3-0.6B-FP8,dataset/org/repo)")
	modelsOnly := flag.Bool("models-only", envBoolOr("MODELS_ONLY", false), "Adopt only model archives (skips datasets unless explicitly pinned)")
	onlyOrgStr := flag.String("only-org", envOr("ONLY_ORGS", ""), "Optional comma-separated allowlist of orgs to seed (e.g. Qwen,meta-llama)")
	excludeStr := flag.String("exclude", envOr("EXCLUDE_REPOS", ""), "Optional comma-separated glob/prefix patterns to exclude (e.g. org/*,org/legacy-*)")
	minFreeDiskStr := flag.String("min-free-disk", envOr("MIN_FREE_DISK", "10GB"), "Minimum free disk safety floor before adopting new archives/slices (e.g. 10GB, 50GiB; 0 disables)")
	latencyPadStr := flag.String("latency-pad", envOr("LATENCY_PAD_MS", ""), "Optional P2P/DHT outbound RTT padding to resist timing geolocation (e.g. 50ms-200ms)")
	enableRebalance := flag.Bool("rebalance", envBoolOr("ENABLE_REBALANCE", true), "Automatically swap over-replicated repos (>25 seeders) to rescue endangered Tier-0 repos (<3 seeders)")
	overSeeders := flag.Int("rebalance-over-seeders", envIntOr("REBALANCE_OVER_SEEDERS", seeder.DefaultOverReplicatedThreshold), "Over-replicated seeder count threshold for rebalancing eviction")
	endangeredSeeders := flag.Int("rebalance-endangered-seeders", envIntOr("REBALANCE_ENDANGERED_SEEDERS", seeder.DefaultEndangeredThreshold), "Tier-0 seeder count threshold triggering rescue rebalancing")
	minHoldStr := flag.String("rebalance-min-hold", envOr("REBALANCE_MIN_HOLD", "30m"), "Minimum duration to hold an adopted repo before eligible for rebalance swap")
	pollSec := flag.Int("poll-seconds", 300, "Swarm rebalance & heartbeat interval in seconds")
	metricsAddr := flag.String("metrics-addr", envOr("OPENFACE_METRICS_ADDR", ""), "Optional local HTTP status & Prometheus metrics listen addr (e.g. 127.0.0.1:9090; empty = disabled)")
	allowRemoteMetrics := flag.Bool("metrics-allow-remote", envBoolOr("OPENFACE_METRICS_ALLOW_REMOTE", false), "Allow non-loopback Host headers on the metrics server (default false protects Docker 127.0.0.1:9090:9090 mappings from DNS rebinding)")
	hfMirrorsStr := flag.String("hf-mirrors", "", "Optional comma-separated HTTPS Hugging Face mirror base URLs (env: OPENFACE_HF_MIRRORS)")
	extraTrackersStr := flag.String("extra-trackers", envOr("OPENFACE_EXTRA_TRACKERS", ""), "Optional comma-separated extra public udp:// or https:// BitTorrent trackers appended to defaults")
	trackersStr := flag.String("trackers", envOr("OPENFACE_TRACKERS", ""), "Optional comma-separated public udp:// or https:// BitTorrent trackers replacing OpenFace defaults")
	trackersFile := flag.String("trackers-file", envOr("OPENFACE_TRACKERS_FILE", ""), "Optional path to newline-delimited BitTorrent trackers file (merged into --trackers if set, otherwise --extra-trackers)")
	proxyURL := flag.String("proxy", "", "Optional global proxy URL (http://, https://, socks5://, socks5h://; env: OPENFACE_PROXY)")
	catalogProxyURL := flag.String("catalog-proxy", "", "Optional dedicated proxy URL for OpenFace catalog API requests (env: OPENFACE_CATALOG_PROXY)")
	webSeedProxyURL := flag.String("webseed-proxy", "", "Optional dedicated proxy URL for BEP-19 HTTP WebSeed traffic (env: OPENFACE_WEBSEED_PROXY)")
	p2pProxyURL := flag.String("p2p-proxy", "", "Optional dedicated proxy URL for P2P tracker/peer traffic (env: OPENFACE_P2P_PROXY)")
	trackerProxyURL := flag.String("tracker-proxy", "", "Optional dedicated proxy URL for BitTorrent tracker announces only, keeping peer connections direct (env: OPENFACE_TRACKER_PROXY)")
	proxyPeerConnections := flag.Bool("proxy-peer-connections", envBoolOr("OPENFACE_PROXY_PEER_CONNECTIONS", true), "Route outgoing BitTorrent TCP peer connections through --p2p-proxy/--proxy; set false to proxy trackers only (env: OPENFACE_PROXY_PEER_CONNECTIONS)")
	seedCatalog := flag.Bool("seed-catalog", envBoolOr("SEED_CATALOG", true), "Automatically fetch and seed OpenFace's P2P catalog snapshot torrent (opt-out with --seed-catalog=false or SEED_CATALOG=false)")
	dryRun := flag.Bool("dry-run", false, "Log planned adoptions without writing files or sending heartbeats")
	once := flag.Bool("once", false, "Run a single sync cycle and exit")
	showVersion := flag.Bool("version", false, "Print version info and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("openface-seeder %s (https://openface.co)\n", version)
		return
	}

	budgetBytes, err := seeder.ParseByteSize(*budgetStr)
	if err != nil {
		log.Fatalf("invalid STORAGE_BUDGET %q: %v", *budgetStr, err)
	}
	minHold, err := time.ParseDuration(*minHoldStr)
	if err != nil {
		log.Fatalf("invalid REBALANCE_MIN_HOLD %q: %v", *minHoldStr, err)
	}
	maxUploadBps, err := parseRateFlag(*maxUploadStr)
	if err != nil {
		log.Fatalf("invalid MAX_UPLOAD_RATE %q: %v", *maxUploadStr, err)
	}
	maxDownloadBps, err := parseRateFlag(*maxDownloadStr)
	if err != nil {
		log.Fatalf("invalid MAX_DOWNLOAD_RATE %q: %v", *maxDownloadStr, err)
	}
	minFreeDiskBytes, err := parseMinFreeDiskFlag(*minFreeDiskStr)
	if err != nil {
		log.Fatalf("invalid MIN_FREE_DISK %q: %v", *minFreeDiskStr, err)
	}
	padMin, padMax, err := p2p.ParseLatencyPad(*latencyPadStr)
	if err != nil {
		log.Fatalf("invalid LATENCY_PAD_MS %q: %v", *latencyPadStr, err)
	}

	resolvedWatchDir := strings.TrimSpace(*watchDir)
	if resolvedWatchDir == "" {
		resolvedWatchDir = filepath.Join(*dataDir, "watch")
	}

	extraMirrors := splitCSV(*mirrorsStr)
	pinnedRepos := splitCSV(*pinStr)
	onlyOrgs := splitCSV(*onlyOrgStr)
	excludePatterns := splitCSV(*excludeStr)

	var trustedSet map[string]bool
	if strings.TrimSpace(*trustedWitnessesCSV) != "" {
		var wErr error
		trustedSet, wErr = manifest.ParseTrustedWitnessKeysStrict(*trustedWitnessesCSV)
		if wErr != nil {
			log.Fatalf("invalid --trusted-witnesses: %v", wErr)
		}
	}

	netCfg, err := resolveNetworkFlags(networkFlags{
		HFMirrors:       *hfMirrorsStr,
		ExtraTrackers:   *extraTrackersStr,
		Trackers:        *trackersStr,
		TrackersFile:    *trackersFile,
		Proxy:           *proxyURL,
		CatalogProxy:    *catalogProxyURL,
		WebSeedProxy:    *webSeedProxyURL,
		P2PProxy:        *p2pProxyURL,
		TrackerProxy:    *trackerProxyURL,
		DirectPeerConns: !*proxyPeerConnections,
	})
	if err != nil {
		log.Fatalf("invalid network configuration: %v", err)
	}

	d, err := seeder.NewDaemon(seeder.Config{
		PeerID:                  *peerID,
		Region:                  *region,
		CatalogAPI:              *api,
		Mirrors:                 extraMirrors,
		TrustedWitnesses:        trustedSet,
		AllowUnverified:         *allowUnverified,
		DataDir:                 *dataDir,
		WatchDir:                resolvedWatchDir,
		StorageBudget:           budgetBytes,
		Strategy:                *strategy,
		PollInterval:            time.Duration(*pollSec) * time.Second,
		EnableEmbeddedP2P:       *enableP2P,
		ListenPort:              *listenPort,
		MaxUploadBytesPerSec:    maxUploadBps,
		MaxDownloadBytesPerSec:  maxDownloadBps,
		BandwidthSchedule:       strings.TrimSpace(*scheduleStr),
		PinnedRepos:             pinnedRepos,
		ModelsOnly:              *modelsOnly,
		OnlyOrgs:                onlyOrgs,
		ExcludePatterns:         excludePatterns,
		MinFreeDiskBytes:        minFreeDiskBytes,
		DisableUPnP:             !*enableUPnP,
		LatencyPadMin:           padMin,
		LatencyPadMax:           padMax,
		DisableRebalance:        !*enableRebalance,
		OverReplicatedThreshold: *overSeeders,
		EndangeredThreshold:     *endangeredSeeders,
		MinHoldDuration:         minHold,
		MetricsAddr:             strings.TrimSpace(*metricsAddr),
		AllowRemoteMetrics:      *allowRemoteMetrics,
		HFMirrors:               netCfg.HFMirrors,
		ExtraTrackers:           netCfg.ExtraTrackers,
		Trackers:                netCfg.Trackers,
		ProxyURL:                netCfg.Proxy.Global,
		CatalogProxyURL:         netCfg.Proxy.Catalog,
		WebSeedProxyURL:         netCfg.Proxy.WebSeed,
		P2PProxyURL:             netCfg.Proxy.P2P,
		TrackerProxyURL:         netCfg.Proxy.Tracker,
		DirectPeerConns:         netCfg.DirectPeerConns,
		SeedCatalog:             *seedCatalog,
		DryRun:                  *dryRun,
	})
	if err != nil {
		log.Fatalf("failed to initialize openface-seeder: %v", err)
	}
	defer d.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if padMax > 0 {
		log.Printf("[openface-seeder] P2P/DHT RTT latency padding enabled: %s..%s (pair with VPN/proxy for full IP privacy)", padMin, padMax)
	}

	if *once {
		if err := d.SyncOnce(ctx); err != nil {
			log.Fatalf("sync failed: %v", err)
		}
		return
	}

	// Non-blocking 24h update awareness check (opt-out via OPENFACE_NO_UPDATE_CHECK=1).
	if !updater.Disabled() && !*dryRun {
		go func() {
			check := func() {
				cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				res, err := updater.CheckLatest(cctx, updater.Options{
					CurrentVersion: version,
					CacheDir:       *dataDir,
				})
				cancel()
				if err == nil && res.UpdateAvailable {
					log.Printf("[openface-seeder] update available: v%s -> v%s (Docker: pull ghcr.io/openface-ai/openface-seeder:latest | Native: run `openface update --all`)",
						res.CurrentVersion, res.LatestVersion)
				}
			}
			check()
			t := time.NewTicker(24 * time.Hour)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					check()
				}
			}
		}()
	}

	if err := d.Run(ctx); err != nil {
		log.Fatalf("seeder exited with error: %v", err)
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envIntOr(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func envBoolOr(key string, fallback bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if v == "" {
		return fallback
	}
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseRateFlag(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "0" || strings.EqualFold(s, "0b") || strings.EqualFold(s, "unlimited") {
		return 0, nil
	}
	s = strings.TrimSuffix(strings.TrimSuffix(s, "/s"), "/S")
	return seeder.ParseByteSize(s)
}

func parseMinFreeDiskFlag(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "0" || strings.EqualFold(s, "0b") || strings.EqualFold(s, "off") || strings.EqualFold(s, "disabled") || strings.EqualFold(s, "none") {
		return 0, nil
	}
	return seeder.ParseByteSize(s)
}

type networkFlags struct {
	HFMirrors       string
	ExtraTrackers   string
	Trackers        string
	TrackersFile    string
	Proxy           string
	CatalogProxy    string
	WebSeedProxy    string
	P2PProxy        string
	TrackerProxy    string
	DirectPeerConns bool
}

type resolvedNetworkConfig struct {
	HFMirrors       []string
	Trackers        []string
	ExtraTrackers   []string
	Proxy           fastfetch.ProxyConfig
	DirectPeerConns bool
}

func resolveNetworkFlags(nf networkFlags) (resolvedNetworkConfig, error) {
	var out resolvedNetworkConfig

	hfMirrors, err := fastfetch.ResolveHFMirrors(nf.HFMirrors)
	if err != nil {
		return out, fmt.Errorf("invalid --hf-mirrors / OPENFACE_HF_MIRRORS: %w", err)
	}
	out.HFMirrors = hfMirrors

	proxyCfg := fastfetch.ResolveProxyConfigWithTracker(nf.Proxy, nf.CatalogProxy, nf.WebSeedProxy, nf.P2PProxy, nf.TrackerProxy)
	if err := proxyCfg.Validate(); err != nil {
		return out, err
	}
	out.Proxy = proxyCfg
	out.DirectPeerConns = nf.DirectPeerConns

	replaceRaw := splitCSV(nf.Trackers)
	extraRaw := splitCSV(nf.ExtraTrackers)
	if path := strings.TrimSpace(nf.TrackersFile); path != "" {
		fileTrackers, err := p2p.LoadTrackersFile(path)
		if err != nil {
			return out, fmt.Errorf("invalid --trackers-file / OPENFACE_TRACKERS_FILE: %w", err)
		}
		if len(replaceRaw) > 0 {
			replaceRaw = append(replaceRaw, fileTrackers...)
		} else {
			extraRaw = append(extraRaw, fileTrackers...)
		}
	}

	if len(replaceRaw) > 0 {
		validated, err := p2p.ValidateTrackers(replaceRaw, false)
		if err != nil {
			return out, fmt.Errorf("invalid --trackers: %w", err)
		}
		out.Trackers = validated
	}
	if len(extraRaw) > 0 {
		validated, err := p2p.ValidateTrackers(extraRaw, false)
		if err != nil {
			return out, fmt.Errorf("invalid --extra-trackers: %w", err)
		}
		out.ExtraTrackers = validated
	}
	return out, nil
}
