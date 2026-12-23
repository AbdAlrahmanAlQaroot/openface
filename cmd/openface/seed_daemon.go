package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/crossseed"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/seeder"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

const (
	defaultSeedListenPort    = 6883
	defaultPullSeedUploadCap = 5_000_000 // Polite 5 MB/s default upload cap for interactive `openface pull` opt-in
)

type seedConfig struct {
	Enabled              bool     `json:"enabled"`
	Prompted             bool     `json:"prompted"`
	CatalogAPI           string   `json:"api"`
	PeerID               string   `json:"peer_id"`
	Region               string   `json:"region"`
	ListenPort           int      `json:"listen_port"`
	MaxUploadBytesPerS   int64    `json:"max_upload_bps"`
	MaxDownloadBytesPerS int64    `json:"max_download_bps,omitempty"`
	BandwidthSchedule    string   `json:"bandwidth_schedule,omitempty"`
	PinnedRepos          []string `json:"pinned_repos,omitempty"`
	ModelsOnly           bool     `json:"models_only,omitempty"`
	OnlyOrgs             []string `json:"only_orgs,omitempty"`
	ExcludePatterns      []string `json:"exclude_patterns,omitempty"`
	MinFreeDiskBytes      int64    `json:"min_free_disk_bytes,omitempty"`
	MinFreeDiskConfigured bool     `json:"min_free_disk_configured,omitempty"`
	DisableUPnP           bool     `json:"disable_upnp,omitempty"`
	LatencyPad            string   `json:"latency_pad,omitempty"`
	Autostart             bool     `json:"autostart,omitempty"`
	HFMirrors             []string `json:"hf_mirrors,omitempty"`
	ExtraTrackers         []string `json:"extra_trackers,omitempty"`
	Trackers              []string `json:"trackers,omitempty"`
	ProxyURL              string   `json:"proxy_url,omitempty"`
	CatalogProxyURL       string   `json:"catalog_proxy_url,omitempty"`
	WebSeedProxyURL       string   `json:"webseed_proxy_url,omitempty"`
	P2PProxyURL           string   `json:"p2p_proxy_url,omitempty"`
	TrackerProxyURL       string   `json:"tracker_proxy_url,omitempty"`
	DirectPeerConns       bool     `json:"direct_peer_conns,omitempty"`
}

type seedRegistryEntry struct {
	RepoID        string            `json:"repo_id"`
	RepoType      string            `json:"repo_type"`
	Subset        string            `json:"subset,omitempty"`
	InfoHashV1    string            `json:"infohash_v1,omitempty"`
	InfoHashV2    string            `json:"infohash_v2"`
	TorrentName   string            `json:"torrent_name"`
	SourceDir     string            `json:"source_dir,omitempty"`
	SizeBytes     int64             `json:"size_bytes"`
	Files         []string          `json:"files,omitempty"`
	FileMap       map[string]string `json:"file_map,omitempty"` // Optional manifest relPath -> local absPath (used by cross-seed)
	StageMode     string            `json:"stage_mode,omitempty"`
	Partial       bool              `json:"partial,omitempty"`
	CoveredSlices []string          `json:"covered_slices,omitempty"`
	AddedAt       time.Time         `json:"added_at"`
}

func defaultSeedHome() string {
	if env := strings.TrimSpace(os.Getenv("OPENFACE_HOME")); env != "" {
		return filepath.Join(env, "seed")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".openface", "seed")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("openface-seed-%d", os.Getuid()))
}

func seedConfigPath(home string) string           { return filepath.Join(home, "config.json") }
func seedRegistryPath(home string) string         { return filepath.Join(home, "registry.json") }
func seedPIDPath(home string) string              { return filepath.Join(home, "daemon.pid") }
func seedStopSentinelPath(home string) string     { return filepath.Join(home, "daemon.stop") }
func seedAltStopSentinelPath(home string) string  { return filepath.Join(home, "seed.stop") }
func seedLogPath(home string) string              { return filepath.Join(home, "daemon.log") }
func seedTorrentsDir(home string) string          { return filepath.Join(home, "torrents") }
func seedDataDir(home string) string              { return filepath.Join(home, "data") }
func seedStageFingerprintsDir(home string) string { return filepath.Join(home, "stage-fingerprints") }

func withSeedRegistryLock(home string, fn func() error) error {
	f, err := acquireFileLockBlocking(seedRegistryLockPath(home), 10*time.Second)
	if err != nil {
		return err
	}
	defer releaseFileLock(f)
	return fn()
}

func loadSeedConfig(home string) seedConfig {
	cfg := seedConfig{
		CatalogAPI: "https://openface.co",
		Region:     "global",
		ListenPort: defaultSeedListenPort,
	}
	raw, err := os.ReadFile(seedConfigPath(home))
	if err == nil {
		_ = json.Unmarshal(raw, &cfg)
	}
	if cfg.CatalogAPI == "" {
		cfg.CatalogAPI = "https://openface.co"
	}
	cfg.CatalogAPI = strings.TrimRight(cfg.CatalogAPI, "/")
	if cfg.Region == "" {
		cfg.Region = "global"
	}
	if cfg.ListenPort < 0 || cfg.ListenPort > 65535 {
		cfg.ListenPort = defaultSeedListenPort
	}
	if cfg.PeerID == "" {
		var b [6]byte
		if _, err := rand.Read(b[:]); err == nil {
			cfg.PeerID = "openface-pull-" + hex.EncodeToString(b[:])
		} else {
			cfg.PeerID = fmt.Sprintf("openface-pull-%d", time.Now().Unix())
		}
	}
	return cfg
}

func writeFileAtomic(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".openface-tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(data); err != nil {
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
	var renameErr error
	for attempt := 0; attempt < 5; attempt++ {
		if renameErr = os.Rename(tmp, dst); renameErr == nil {
			return nil
		}
		time.Sleep(time.Duration(attempt+1) * 15 * time.Millisecond)
	}
	_ = os.Remove(tmp)
	return renameErr
}

func saveSeedConfig(home string, cfg seedConfig) error {
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(seedConfigPath(home), raw, 0o600)
}

func loadSeedRegistry(home string) []seedRegistryEntry {
	raw, err := os.ReadFile(seedRegistryPath(home))
	if err != nil {
		return nil
	}
	var items []seedRegistryEntry
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	return items
}

func saveSeedRegistry(home string, items []seedRegistryEntry) error {
	raw, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(seedRegistryPath(home), raw, 0o600)
}

type daemonPIDRecord struct {
	PID       int       `json:"pid"`
	Exe       string    `json:"exe,omitempty"`
	StartedAt time.Time `json:"started_at,omitempty"`
}

func readDaemonPID(home string) int {
	raw, err := os.ReadFile(seedPIDPath(home))
	if err != nil {
		return 0
	}
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "{") {
		var rec daemonPIDRecord
		if json.Unmarshal([]byte(trimmed), &rec) == nil && rec.PID > 0 {
			return rec.PID
		}
		return 0
	}
	pid, err := strconv.Atoi(trimmed)
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

func writeDaemonPID(home string, pid int) error {
	exe, _ := os.Executable()
	rec := daemonPIDRecord{
		PID:       pid,
		Exe:       exe,
		StartedAt: time.Now().UTC(),
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return writeFileAtomic(seedPIDPath(home), append(raw, '\n'), 0o600)
}

func isSeedDaemonRunning(home string) (int, bool) {
	pid := readDaemonPID(home)
	if pid <= 0 {
		return 0, false
	}
	if hasLock, held := isDaemonLockHeld(home); hasLock {
		if !held {
			return 0, false
		}
		return pid, isProcessAlive(pid)
	}
	// Legacy pre-v0.3.4 daemons without daemon.lock (or Windows): check PID ownership/liveness.
	return pid, isProcessAlive(pid)
}

func isValidHex64(s string) bool {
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

func cmdSeed(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printSeedUsage()
		return nil
	}
	switch args[0] {
	case "on", "start":
		return cmdSeedOn(args[1:])
	case "off", "stop":
		return cmdSeedOff(args[1:], false)
	case "pause":
		return cmdSeedOff(args[1:], true)
	case "status":
		return cmdSeedStatus(args[1:])
	case "rm", "remove":
		return cmdSeedRemove(args[1:])
	case "run":
		return cmdSeedRun(args[1:])
	default:
		return fmt.Errorf("unknown seed subcommand %q (expected: on, off, pause, status, rm, run)", args[0])
	}
}

func printSeedUsage() {
	fmt.Print(`openface seed — Lightweight zero-copy background seeder for pulled models & datasets

Usage:
  openface seed on [flags]      Enable & start background seeding for pulled repos
  openface seed off [flags]     Stop background seeder & disable autostart (use --keep-autostart to pause)
  openface seed pause           Stop background seeder while preserving login autostart (--keep-autostart)
  openface seed status          Show daemon status, upload cap, and seeded repos
  openface seed rm <repo_id>    Stop seeding a specific repo (keeps files on disk)
  openface seed run             Run the background seeder loop in the foreground

Flags for "openface seed on":
  --max-upload <rate>     Optional upload cap per second (e.g. 5MB, 20MB, 0=unlimited)
  --max-download <rate>   Optional download cap per second (e.g. 10MB, 0=unlimited)
  --schedule <spec>       Quiet Hours bandwidth schedule (e.g. "23:00-07:00=unlimited,07:00-23:00=5MB")
  --pin <repo>            Pin repository ID (repeatable/comma-separated; protected from eviction)
  --models-only           Only adopt models (skip datasets unless pinned)
  --only-org <org>        Restrict adoption to specific org(s) (repeatable/comma-separated)
  --exclude <pattern>     Exclude repos matching glob/prefix pattern (repeatable/comma-separated)
  --min-free-disk <size>  Disk-free safety floor (e.g. 10GB, 50GB, 0=disable)
  --upnp                  Enable automatic UPnP port forwarding (default: true; use --upnp=false to disable)
  --latency-pad <range>   Optional P2P/DHT RTT padding (e.g. 50ms-200ms, 0=off; pair with VPN)
  --port <port>           BitTorrent TCP/UDP listen port (default: 6883, 0=ephemeral)
  --api <url>             OpenFace catalog API URL (default: https://openface.co)
  --region <label>        Optional region tag for heartbeats (default: global)
  --hf-mirrors <csv>      Optional HTTPS Hugging Face mirror base URLs (e.g. https://hf-mirror.com; 'off' clears)
  --extra-trackers <csv>  Optional extra udp:// or https:// BitTorrent trackers ('off' clears)
  --trackers <csv>        Optional custom tracker list replacing defaults ('off' clears)
  --trackers-file <path>  Optional trackerslist.com newline-delimited tracker file
  --proxy <url>           Optional global proxy URL (http/https/socks5/socks5h; 'off' clears)
  --catalog-proxy <url>   Optional catalog API proxy URL ('off' clears)
  --webseed-proxy <url>   Optional BEP-19 WebSeed proxy URL ('off' clears)
  --p2p-proxy <url>       Optional P2P TCP peer/tracker proxy URL ('off' clears)
  --autostart             Install user login autostart (macOS launchd / Linux systemd / Windows Startup)
  --home <dir>            State directory (default: ~/.openface/seed)

Flags for "openface seed off":
  --keep-autostart      Stop the daemon cleanly without removing login autostart configuration
  --home <dir>          State directory (default: ~/.openface/seed)
`)
}

func parseUploadCap(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "0" || strings.EqualFold(s, "unlimited") || strings.EqualFold(s, "none") {
		return 0, nil
	}
	s = strings.TrimSuffix(strings.TrimSuffix(s, "/s"), "/S")
	return seeder.ParseByteSize(s)
}

func expandCSVFlags(vals []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, raw := range vals {
		for _, part := range strings.Split(raw, ",") {
			s := strings.TrimSpace(part)
			if s == "" || strings.EqualFold(s, "none") {
				continue
			}
			key := strings.ToLower(s)
			if !seen[key] {
				seen[key] = true
				out = append(out, s)
			}
		}
	}
	return out
}

func parseMinFreeDisk(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "0" || strings.EqualFold(s, "off") || strings.EqualFold(s, "none") {
		return 0, nil
	}
	return seeder.ParseByteSize(s)
}

func cmdSeedOn(args []string) error {
	fs := flag.NewFlagSet("seed on", flag.ExitOnError)
	home := fs.String("home", defaultSeedHome(), "State directory for background seeder")
	api := fs.String("api", "", "OpenFace catalog API URL")
	region := fs.String("region", "", "Region label for heartbeats")
	var port int
	fs.IntVar(&port, "port", -1, "BitTorrent TCP/UDP listen port (0 = ephemeral)")
	fs.IntVar(&port, "listen-port", -1, "Alias for --port")
	maxUp := fs.String("max-upload", "", "Max upload rate per second (e.g. 5MB, 20MB, 0=unlimited)")
	maxDown := fs.String("max-download", "", "Max download rate per second (e.g. 10MB, 0=unlimited)")
	schedule := fs.String("schedule", "", "Quiet Hours bandwidth schedule (e.g. 23:00-07:00=unlimited,07:00-23:00=5MB; 'off' clears)")
	var pinRepos multiStringFlag
	fs.Var(&pinRepos, "pin", "Pin repo ID(s) to prioritize & protect from eviction (repeatable/comma-separated)")
	modelsOnly := fs.Bool("models-only", false, "Only adopt models (skip datasets unless pinned)")
	var onlyOrgs multiStringFlag
	fs.Var(&onlyOrgs, "only-org", "Restrict adoption to specific org(s) (repeatable/comma-separated)")
	var excludePats multiStringFlag
	fs.Var(&excludePats, "exclude", "Exclude repos matching glob/prefix pattern (repeatable/comma-separated)")
	minFreeDisk := fs.String("min-free-disk", "", "Disk-free safety floor (e.g. 10GB, 50GB, 0=disable)")
	upnp := fs.Bool("upnp", true, "Enable automatic UPnP port forwarding (--upnp=false disables)")
	latencyPad := fs.String("latency-pad", "", "Optional P2P/DHT outbound RTT padding (e.g. 50ms-200ms, 0=off)")
	autostart := fs.Bool("autostart", false, "Install user login autostart (macOS launchd / Linux systemd)")
	nf := bindNetworkFlags(fs)
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	visited := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})

	cfg := loadSeedConfig(*home)
	prevCfg := cfg
	prevCfg.PinnedRepos = append([]string(nil), cfg.PinnedRepos...)
	prevCfg.OnlyOrgs = append([]string(nil), cfg.OnlyOrgs...)
	prevCfg.ExcludePatterns = append([]string(nil), cfg.ExcludePatterns...)
	prevCfg.HFMirrors = append([]string(nil), cfg.HFMirrors...)
	prevCfg.ExtraTrackers = append([]string(nil), cfg.ExtraTrackers...)
	prevCfg.Trackers = append([]string(nil), cfg.Trackers...)
	cfg.Enabled = true
	cfg.Prompted = true
	if strings.TrimSpace(*api) != "" {
		cfg.CatalogAPI = strings.TrimRight(strings.TrimSpace(*api), "/")
	}
	if strings.TrimSpace(*region) != "" {
		cfg.Region = strings.TrimSpace(*region)
	}
	if port >= 0 {
		if port > 65535 {
			return fmt.Errorf("invalid --port %d", port)
		}
		cfg.ListenPort = port
	}
	if strings.TrimSpace(*maxUp) != "" {
		bps, err := parseUploadCap(*maxUp)
		if err != nil {
			return fmt.Errorf("invalid --max-upload %q: %w", *maxUp, err)
		}
		cfg.MaxUploadBytesPerS = bps
	}
	if strings.TrimSpace(*maxDown) != "" {
		bps, err := parseUploadCap(*maxDown)
		if err != nil {
			return fmt.Errorf("invalid --max-download %q: %w", *maxDown, err)
		}
		cfg.MaxDownloadBytesPerS = bps
	}
	if visited["schedule"] {
		s := strings.TrimSpace(*schedule)
		if s == "" || strings.EqualFold(s, "off") || strings.EqualFold(s, "none") {
			cfg.BandwidthSchedule = ""
		} else {
			if _, err := seeder.ParseBandwidthSchedule(s); err != nil {
				return fmt.Errorf("invalid --schedule %q: %w", s, err)
			}
			cfg.BandwidthSchedule = s
		}
	}
	if visited["pin"] {
		cfg.PinnedRepos = expandCSVFlags(pinRepos)
	}
	if visited["models-only"] {
		cfg.ModelsOnly = *modelsOnly
	}
	if visited["only-org"] {
		cfg.OnlyOrgs = expandCSVFlags(onlyOrgs)
	}
	if visited["exclude"] {
		cfg.ExcludePatterns = expandCSVFlags(excludePats)
	}
	if visited["min-free-disk"] {
		sz, err := parseMinFreeDisk(*minFreeDisk)
		if err != nil {
			return fmt.Errorf("invalid --min-free-disk %q: %w", *minFreeDisk, err)
		}
		cfg.MinFreeDiskBytes = sz
	}
	if visited["min-free-disk"] || cfg.MinFreeDiskBytes > 0 {
		cfg.MinFreeDiskConfigured = true
	}
	if visited["upnp"] {
		cfg.DisableUPnP = !*upnp
	}
	if strings.TrimSpace(*latencyPad) != "" {
		lo, hi, err := p2p.ParseLatencyPad(*latencyPad)
		if err != nil {
			return err
		}
		if lo == 0 && hi == 0 {
			cfg.LatencyPad = ""
		} else {
			cfg.LatencyPad = strings.TrimSpace(*latencyPad)
		}
	}
	autostartExplicit := visited["autostart"]
	if autostartExplicit {
		cfg.Autostart = *autostart
	}
	if err := applyNetworkFlagsToSeedConfig(&cfg, nf, visited); err != nil {
		return err
	}
	if err := saveSeedConfig(*home, cfg); err != nil {
		return err
	}
	if autostartExplicit && !*autostart {
		removeAutostartService()
	}

	settingsChanged := seedSettingsChanged(prevCfg, cfg)
	var pid int
	var err error
	if cfg.Autostart {
		// Stop any manually spawned daemon before letting launchd/systemd own the single daemon instance
		// (prevents duplicate-daemon restart loops).
		if curPID, running := isSeedDaemonRunning(*home); running {
			_ = terminateDaemonProcess(*home, curPID, 5*time.Second)
			_ = os.Remove(seedPIDPath(*home))
		}
		if svcPath, aErr := installAutostartService(*home); aErr != nil {
			fmt.Fprintf(os.Stderr, "[openface] warning: could not configure login autostart: %v\n", aErr)
			pid, err = ensureSeedDaemonRunningFn(*home, "", settingsChanged)
		} else {
			fmt.Printf("[openface] login autostart installed (%s)\n", svcPath)
			if runtime.GOOS == "windows" {
				// Windows Startup folder launchers run on next login; start the background daemon now.
				pid, err = ensureSeedDaemonRunningFn(*home, "", settingsChanged)
			} else {
				deadline := time.Now().Add(3 * time.Second)
				for time.Now().Before(deadline) {
					if p, running := isSeedDaemonRunning(*home); running {
						pid = p
						break
					}
					time.Sleep(100 * time.Millisecond)
				}
				if pid == 0 {
					pid, err = ensureSeedDaemonRunningFn(*home, "", false)
				}
			}
		}
	} else {
		pid, err = ensureSeedDaemonRunningFn(*home, "", settingsChanged)
	}
	if err != nil {
		return err
	}

	capLabel := "unlimited"
	if cfg.MaxUploadBytesPerS > 0 {
		capLabel = formatSeedBytes(cfg.MaxUploadBytesPerS) + "/s"
	}
	reg := loadSeedRegistry(*home)
	fmt.Printf("[OK] Background seeding enabled (pid=%d, port=%d, max_upload=%s, repos=%d)\n",
		pid, cfg.ListenPort, capLabel, len(reg))
	fmt.Printf("     Every verified `openface pull` will now auto-seed with 0 extra disk space.\n")
	fmt.Printf("     Logs: %s  |  Stop anytime: openface seed off\n", seedLogPath(*home))
	return nil
}

func cmdSeedOff(args []string, defaultKeepAutostart bool) error {
	fs := flag.NewFlagSet("seed off", flag.ExitOnError)
	home := fs.String("home", defaultSeedHome(), "State directory for background seeder")
	keepAutostart := fs.Bool("keep-autostart", defaultKeepAutostart, "Stop the running daemon without removing login autostart configuration")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	cfg := loadSeedConfig(*home)
	cfg.Enabled = false
	cfg.Prompted = true
	if !*keepAutostart {
		cfg.Autostart = false
	}
	if err := saveSeedConfig(*home, cfg); err != nil {
		return err
	}

	if !*keepAutostart {
		removeAutostartService()
	}

	autostartNote := ""
	if *keepAutostart && cfg.Autostart {
		autostartNote = " Login autostart preserved."
	}

	pid, running := isSeedDaemonRunning(*home)

	// When preserving login autostart, coordinate cleanly with launchd/systemd so the
	// service manager does not respawn the paused daemon.
	if *keepAutostart {
		switch runtime.GOOS {
		case "darwin":
			if plistPath, pErr := launchdPlistPath(); pErr == nil {
				upgraded, _ := upgradeLegacyLaunchdKeepAlivePlist(plistPath)
				if upgraded {
					stopLaunchdJobKeepPlist(plistPath)
					if running {
						waitProcessExit(pid, 5*time.Second)
						if isProcessAlive(pid) {
							_ = terminateDaemonProcess(*home, pid, 5*time.Second)
						}
						_ = os.Remove(seedPIDPath(*home))
						fmt.Printf("[OK] Background seeder stopped (pid=%d). All downloaded models remain intact on disk.%s\n", pid, autostartNote)
						return nil
					}
				} else if running {
					escalated, _ := terminateDaemonProcessWithStatus(*home, pid, 5*time.Second)
					if _, statErr := os.Stat(plistPath); statErr == nil {
						if escalated {
							stopLaunchdJobKeepPlist(plistPath)
						} else {
							time.Sleep(150 * time.Millisecond)
						}
						if respawnPID, stillRunning := isSeedDaemonRunning(*home); stillRunning {
							stopLaunchdJobKeepPlist(plistPath)
							waitProcessExit(respawnPID, 5*time.Second)
							if isProcessAlive(respawnPID) {
								_ = terminateDaemonProcess(*home, respawnPID, 5*time.Second)
							}
						}
					}
					_ = os.Remove(seedPIDPath(*home))
					fmt.Printf("[OK] Background seeder stopped (pid=%d). All downloaded models remain intact on disk.%s\n", pid, autostartNote)
					return nil
				}
			}
		case "linux":
			if stopSystemdUserServiceKeepUnit() {
				if running {
					waitProcessExit(pid, 5*time.Second)
					if isProcessAlive(pid) {
						_ = terminateDaemonProcess(*home, pid, 5*time.Second)
					}
					_ = os.Remove(seedPIDPath(*home))
					fmt.Printf("[OK] Background seeder stopped (pid=%d). All downloaded models remain intact on disk.%s\n", pid, autostartNote)
					return nil
				}
				_ = os.Remove(seedPIDPath(*home))
				fmt.Printf("[OK] Background seeder stopped. All downloaded models remain intact on disk.%s\n", autostartNote)
				return nil
			}
		}
	}

	if running {
		_ = terminateDaemonProcess(*home, pid, 5*time.Second)
		_ = os.Remove(seedPIDPath(*home))
		fmt.Printf("[OK] Background seeder stopped (pid=%d). All downloaded models remain intact on disk.%s\n", pid, autostartNote)
		return nil
	}
	_ = os.Remove(seedPIDPath(*home))
	fmt.Printf("[OK] Background seeding disabled (daemon was not running).%s\n", autostartNote)
	return nil
}

func cmdSeedStatus(args []string) error {
	fs := flag.NewFlagSet("seed status", flag.ExitOnError)
	home := fs.String("home", defaultSeedHome(), "State directory for background seeder")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	cfg := loadSeedConfig(*home)
	pid, alive := isSeedDaemonRunning(*home)
	reg := loadSeedRegistry(*home)

	state := "OFF"
	if cfg.Enabled {
		state = "ON"
	}
	daemonStr := "stopped"
	if alive {
		daemonStr = fmt.Sprintf("running (pid %d)", pid)
	}
	capLabel := "unlimited"
	if cfg.MaxUploadBytesPerS > 0 {
		capLabel = formatSeedBytes(cfg.MaxUploadBytesPerS) + "/s"
	}

	var totalBytes int64
	for _, it := range reg {
		totalBytes += it.SizeBytes
	}

	fmt.Printf("OpenFace Background Seeder\n")
	fmt.Printf("  Auto-seed on pull : %s\n", state)
	fmt.Printf("  Daemon            : %s\n", daemonStr)
	fmt.Printf("  Peer ID           : %s\n", cfg.PeerID)
	fmt.Printf("  Catalog API       : %s\n", cfg.CatalogAPI)
	fmt.Printf("  Listen port       : %d\n", cfg.ListenPort)
	fmt.Printf("  Max upload rate   : %s\n", capLabel)
	downCapLabel := "unlimited"
	if cfg.MaxDownloadBytesPerS > 0 {
		downCapLabel = formatSeedBytes(cfg.MaxDownloadBytesPerS) + "/s"
	}
	fmt.Printf("  Max download rate : %s\n", downCapLabel)
	if cfg.BandwidthSchedule != "" {
		fmt.Printf("  Bandwidth schedule: %s\n", cfg.BandwidthSchedule)
	}
	if len(cfg.PinnedRepos) > 0 {
		fmt.Printf("  Pinned repos      : %s\n", strings.Join(cfg.PinnedRepos, ", "))
	}
	if cfg.ModelsOnly {
		fmt.Printf("  Models only       : yes\n")
	}
	if len(cfg.OnlyOrgs) > 0 {
		fmt.Printf("  Only orgs         : %s\n", strings.Join(cfg.OnlyOrgs, ", "))
	}
	if len(cfg.ExcludePatterns) > 0 {
		fmt.Printf("  Exclude patterns  : %s\n", strings.Join(cfg.ExcludePatterns, ", "))
	}
	if cfg.MinFreeDiskBytes > 0 {
		fmt.Printf("  Min free disk     : %s\n", formatSeedBytes(cfg.MinFreeDiskBytes))
	}
	upnpLabel := "enabled"
	if cfg.DisableUPnP {
		upnpLabel = "disabled"
	}
	fmt.Printf("  UPnP forwarding   : %s\n", upnpLabel)
	padLabel := "off"
	if cfg.LatencyPad != "" {
		padLabel = cfg.LatencyPad
	}
	fmt.Printf("  Latency padding   : %s\n", padLabel)
	if effNet, nErr := resolveSeedNetworkConfig(cfg, nil); nErr == nil {
		if ps := effNet.redactedProxySummary(); ps != "" {
			fmt.Printf("  Proxy routing     : %s\n", ps)
		}
		if len(effNet.HFMirrors) > 0 {
			fmt.Printf("  HF mirrors        : %s\n", strings.Join(effNet.HFMirrors, ", "))
		}
		if len(effNet.Trackers) > 0 || len(effNet.ExtraTrackers) > 0 {
			effTr := effNet.effectiveTrackers()
			mode := fmt.Sprintf("default + %d extra", len(effNet.ExtraTrackers))
			if len(effNet.Trackers) > 0 {
				mode = fmt.Sprintf("%d custom", len(effNet.Trackers))
				if len(effNet.ExtraTrackers) > 0 {
					mode += fmt.Sprintf(" + %d extra", len(effNet.ExtraTrackers))
				}
			}
			fmt.Printf("  Trackers          : %d configured (%s)\n", len(effTr), mode)
		}
	}
	fmt.Printf("  Registered repos  : %d (%s zero-copy)\n", len(reg), formatSeedBytes(totalBytes))
	fmt.Printf("  Log file          : %s\n", seedLogPath(*home))

	if len(reg) > 0 {
		fmt.Println("\nRegistered archives:")
		for _, it := range reg {
			label := it.RepoID
			if it.Subset != "" {
				label += " [" + it.Subset + "]"
			}
			diskState := "ready"
			srcLabel := it.SourceDir
			if len(it.FileMap) > 0 {
				aliveFiles := 0
				totalTracked := 0
				for _, p := range it.FileMap {
					if p == "" {
						continue
					}
					totalTracked++
					if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
						aliveFiles++
					}
				}
				srcLabel = fmt.Sprintf("cross-seed (%d/%d files)", aliveFiles, totalTracked)
				if aliveFiles == 0 {
					diskState = "missing on disk (will auto-prune)"
				} else if it.Partial {
					diskState = "ready (partial)"
				}
			} else if _, err := os.Stat(it.SourceDir); err != nil {
				diskState = "missing on disk (will auto-prune)"
			}
			fmt.Printf("  - %-38s  %9s  [%s]  %s\n", label, formatSeedBytes(it.SizeBytes), diskState, srcLabel)
		}
	}
	return nil
}

func cmdSeedRemove(args []string) error {
	fs := flag.NewFlagSet("seed rm", flag.ExitOnError)
	home := fs.String("home", defaultSeedHome(), "State directory for background seeder")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return fmt.Errorf("usage: openface seed rm <repo_id_or_infohash>")
	}
	target := strings.TrimSpace(fs.Arg(0))
	var removedEntries []seedRegistryEntry
	err := withSeedRegistryLock(*home, func() error {
		reg := loadSeedRegistry(*home)
		kept := make([]seedRegistryEntry, 0, len(reg))
		for _, it := range reg {
			if strings.EqualFold(it.RepoID, target) || strings.EqualFold(it.InfoHashV2, target) || strings.EqualFold(it.TorrentName, target) {
				removedEntries = append(removedEntries, it)
				continue
			}
			kept = append(kept, it)
		}
		if len(removedEntries) == 0 {
			return fmt.Errorf("no registered seeded repo matched %q", target)
		}
		return saveSeedRegistry(*home, kept)
	})
	if err != nil {
		return err
	}
	_, daemonRunning := isSeedDaemonRunning(*home)
	for _, it := range removedEntries {
		cleanupStageFingerprint(*home, it.InfoHashV2)
		if !daemonRunning {
			p2p.ClearLocalCompletionDir(seedDataDir(*home), it.InfoHashV2, it.InfoHashV1)
		}
	}
	fmt.Printf("[OK] Removed %d repo(s) matching %q from background seeding (local files untouched).\n", len(removedEntries), target)
	return nil
}

func readLastLines(path string, maxLines int) []string {
	if maxLines <= 0 || strings.TrimSpace(path) == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	const maxRead int64 = 32 << 10
	if fi, err := f.Stat(); err == nil && fi.Size() > maxRead {
		_, _ = f.Seek(fi.Size()-maxRead, io.SeekStart)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxRead))
	if err != nil || len(raw) == 0 {
		return nil
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return lines
}

func printTailLines(path string, maxLines int, out io.Writer) {
	if out == nil {
		return
	}
	tail := readLastLines(path, maxLines)
	if len(tail) == 0 {
		return
	}
	fmt.Fprintf(out, "[openface] last %d line(s) of %s:\n", len(tail), path)
	for _, ln := range tail {
		fmt.Fprintf(out, "  %s\n", ln)
	}
}

// ensureSeedDaemonRunningFn is a testable hook defaulting to ensureSeedDaemonRunning.
var ensureSeedDaemonRunningFn = ensureSeedDaemonRunning

func ensureSeedDaemonRunning(home, exeOverride string, restartIfRunning bool) (int, error) {
	if pid, running := isSeedDaemonRunning(home); running {
		if !restartIfRunning {
			return pid, nil
		}
		_ = terminateDaemonProcess(home, pid, 5*time.Second)
		_ = os.Remove(seedPIDPath(home))
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return 0, err
	}
	exe := strings.TrimSpace(exeOverride)
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return 0, fmt.Errorf("locate openface binary: %w", err)
		}
	}
	logFile, err := os.OpenFile(seedLogPath(home), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, fmt.Errorf("open daemon log: %w", err)
	}
	cmd := exec.Command(exe, "seed", "run", "--home", home)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Stdin = nil
	configureDetachedProc(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return 0, fmt.Errorf("start background seeder: %w", err)
	}
	childPID := cmd.Process.Pid
	_ = logFile.Close()
	_ = cmd.Process.Release()

	// Wait up to 3s for the child daemon to initialize its P2P socket and record its PID.
	// Checking daemon.pid (written only after p2p.NewEngine succeeds) avoids Unix zombie false-positives.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if readDaemonPID(home) == childPID && isProcessAlive(childPID) {
			return childPID, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	printTailLines(seedLogPath(home), 10, os.Stderr)
	return 0, fmt.Errorf("background seeder did not become ready; inspect %s", seedLogPath(home))
}

func seedRegistryEntrySameTarget(prev, cur seedRegistryEntry) bool {
	if prev.SourceDir != cur.SourceDir || prev.Partial != cur.Partial || prev.StageMode != cur.StageMode {
		return false
	}
	if !maps.Equal(prev.FileMap, cur.FileMap) {
		return false
	}
	if !slices.Equal(prev.CoveredSlices, cur.CoveredSlices) {
		return false
	}
	if !slices.Equal(prev.Files, cur.Files) {
		return false
	}
	return true
}

func stageCrossSeedRegistryEntry(dataDir, tName string, it seedRegistryEntry, tBytes []byte) (string, crossseed.StageStats, error) {
	mfiles := make([]crossseed.MatchedFile, 0, len(it.FileMap))
	seen := make(map[string]bool, len(it.FileMap))
	for rel, localPath := range it.FileMap {
		norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/")
		if norm == "" {
			continue
		}
		seen[norm] = true
		sz := int64(1)
		if localPath == "" {
			sz = 0
		}
		mfiles = append(mfiles, crossseed.MatchedFile{ManifestPath: norm, LocalPath: localPath, SizeBytes: sz})
	}
	if !it.Partial && len(tBytes) > 0 {
		for zRel := range torrentZeroByteFiles(tBytes) {
			if !seen[zRel] {
				seen[zRel] = true
				mfiles = append(mfiles, crossseed.MatchedFile{ManifestPath: zRel, LocalPath: "", SizeBytes: 0})
			}
		}
	}
	sort.Slice(mfiles, func(i, j int) bool {
		return mfiles[i].ManifestPath < mfiles[j].ManifestPath
	})
	stageOpts, err := resolveCrossSeedStageOptions(it.StageMode, false)
	if err != nil {
		stageOpts = crossseed.StageOptions{}
	}
	linkRoot, stats, err := crossseed.StageMatchWithOptions(dataDir, tName, mfiles, stageOpts)
	if err != nil {
		return "", stats, err
	}
	if err := crossseed.StagePadFilesFromTorrent(linkRoot, tBytes); err != nil {
		return "", stats, fmt.Errorf("stage BEP-47 pad files: %w", err)
	}
	return linkRoot, stats, nil
}

type stageFileFingerprint struct {
	RealPath string `json:"real_path"`
	Size     int64  `json:"size"`
	ModUnix  int64  `json:"mod_unix"`
}

func stageFingerprintPath(home, infoHashV2 string) string {
	return filepath.Join(seedStageFingerprintsDir(home), strings.ToLower(strings.TrimSpace(infoHashV2))+".json")
}

func computeStageFingerprint(dataDir, torrentName string) map[string]stageFileFingerprint {
	root := filepath.Join(dataDir, torrentName)
	out := make(map[string]stageFileFingerprint)
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		norm := filepath.ToSlash(rel)
		if norm == ".pad" || strings.HasPrefix(norm, ".pad/") || strings.Contains(norm, "/.pad/") {
			return nil
		}
		realPath, err := filepath.EvalSymlinks(p)
		if err != nil {
			realPath = p
		}
		fi, err := os.Stat(realPath)
		if err != nil || !fi.Mode().IsRegular() {
			return nil
		}
		out[norm] = stageFileFingerprint{
			RealPath: realPath,
			Size:     fi.Size(),
			ModUnix:  fi.ModTime().UnixNano(),
		}
		return nil
	})
	return out
}

func loadStageFingerprint(home, infoHashV2 string) map[string]stageFileFingerprint {
	raw, err := os.ReadFile(stageFingerprintPath(home, infoHashV2))
	if err != nil {
		return nil
	}
	var fp map[string]stageFileFingerprint
	if json.Unmarshal(raw, &fp) != nil {
		return nil
	}
	return fp
}

func saveStageFingerprint(home, infoHashV2 string, fp map[string]stageFileFingerprint) {
	if len(fp) == 0 {
		return
	}
	if raw, err := json.Marshal(fp); err == nil {
		_ = writeFileAtomic(stageFingerprintPath(home, infoHashV2), raw, 0o600)
	}
}

func cleanupStageFingerprint(home, infoHashV2 string) {
	if isValidHex64(strings.ToLower(strings.TrimSpace(infoHashV2))) {
		_ = os.Remove(stageFingerprintPath(home, infoHashV2))
	}
}

func stagedTorrentVerified(tor *torrent.Torrent, it seedRegistryEntry, curFP map[string]stageFileFingerprint) bool {
	if tor == nil || tor.Info() == nil || len(curFP) == 0 {
		return false
	}
	if !it.Partial {
		return tor.Length() == 0 || (tor.Complete().Bool() && tor.BytesCompleted() >= tor.Length())
	}
	rootPrefix := strings.Trim(filepath.ToSlash(tor.Name()), "/")
	matched := 0
	for _, f := range tor.Files() {
		dp := strings.TrimPrefix(filepath.ToSlash(f.DisplayPath()), "/")
		if rootPrefix != "" && strings.HasPrefix(dp, rootPrefix+"/") {
			dp = strings.TrimPrefix(dp, rootPrefix+"/")
		}
		if _, ok := curFP[dp]; !ok {
			continue
		}
		matched++
		if !isTorrentFileComplete(tor, f) {
			return false
		}
	}
	return matched > 0
}

// attachStagedSeedEntry attaches a staged local torrent to eng, trusting recorded BoltDB
// piece completion ONLY when a previously saved fingerprint exists and matches the current
// staged files verbatim. When files changed or no prior fingerprint exists, stale BoltDB
// completion is cleared before re-verifying; fingerprints are saved strictly after verified
// attachment and invalidated on failure or detected corruption.
func attachStagedSeedEntry(home string, eng *p2p.Engine, ih string, tBytes []byte, tName string, it seedRegistryEntry) (*torrent.Torrent, bool, error) {
	curFP := computeStageFingerprint(seedDataDir(home), tName)
	prevFP := loadStageFingerprint(home, ih)
	trustRecorded := prevFP != nil && maps.Equal(prevFP, curFP)
	tor, err := eng.SeedExistingLocalWith(tBytes, p2p.SeedLocalOptions{
		TrustRecordedCompletion: trustRecorded,
		ClearRecordedCompletion: !trustRecorded,
	})
	if err != nil {
		cleanupStageFingerprint(home, ih)
		return nil, false, err
	}
	if stagedTorrentVerified(tor, it, curFP) {
		saveStageFingerprint(home, ih, curFP)
	} else {
		cleanupStageFingerprint(home, ih)
	}
	return tor, trustRecorded, nil
}

func isTorrentFileComplete(tor *torrent.Torrent, f *torrent.File) bool {
	if f == nil {
		return false
	}
	if f.Length() == 0 {
		return true
	}
	begin, end := f.BeginPieceIndex(), f.EndPieceIndex()
	if begin >= end {
		return false
	}
	for idx := begin; idx < end; idx++ {
		if !tor.PieceState(idx).Complete {
			return false
		}
	}
	return true
}

// filterVerifiedSlicesFromFiles returns the subset of claimedSlices for which EVERY
// non-empty file in the slice is marked complete in completedFiles.
func filterVerifiedSlicesFromFiles(files []manifest.FileEntry, completedFiles map[string]bool, claimedSlices []string) []string {
	if len(files) == 0 || len(claimedSlices) == 0 {
		return nil
	}
	sorted := make([]manifest.FileEntry, len(files))
	copy(sorted, files)
	sort.Slice(sorted, func(i, j int) bool {
		a := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(sorted[i].Path)), "/")
		b := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(sorted[j].Path)), "/")
		return torrentpack.CompareCanonicalPaths(a, b) < 0
	})
	specs, _ := catalog.ComputeSlices(sorted)
	byID := make(map[string]catalog.SliceSpec, len(specs))
	for _, sl := range specs {
		byID[sl.SliceID] = sl
	}
	seen := make(map[string]bool, len(claimedSlices))
	var verified []string
	for _, rawID := range claimedSlices {
		sid := strings.TrimSpace(rawID)
		if sid == "" || seen[sid] {
			continue
		}
		seen[sid] = true
		sl, ok := byID[sid]
		if !ok || sl.FileStart < 0 || sl.FileStart >= sl.FileEnd {
			continue
		}
		allOK := true
		for idx := sl.FileStart; idx < sl.FileEnd && idx < len(sorted); idx++ {
			if sorted[idx].SizeBytes <= 0 {
				continue
			}
			norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(sorted[idx].Path)), "/")
			if !completedFiles[norm] {
				allOK = false
				break
			}
		}
		if allOK {
			verified = append(verified, sid)
		}
	}
	sort.Strings(verified)
	return verified
}

// verifiedCoveredSlices checks the actual piece-verified file completion on tor before
// advertising any slice IDs in swarm heartbeats (preventing phantom slices when only
// partial pieces have been verified).
func verifiedCoveredSlices(tor *torrent.Torrent, claimedSlices []string) []string {
	if tor == nil || tor.Info() == nil || len(claimedSlices) == 0 {
		return nil
	}
	rootPrefix := strings.Trim(filepath.ToSlash(tor.Name()), "/")
	var entries []manifest.FileEntry
	completed := make(map[string]bool)
	for _, f := range tor.Files() {
		dp := strings.TrimPrefix(filepath.ToSlash(f.DisplayPath()), "/")
		if rootPrefix != "" && strings.HasPrefix(dp, rootPrefix+"/") {
			dp = strings.TrimPrefix(dp, rootPrefix+"/")
		}
		if dp == "" || dp == ".pad" || strings.HasPrefix(dp, ".pad/") || strings.Contains(dp, "/.pad/") {
			continue
		}
		entries = append(entries, manifest.FileEntry{
			Path:      dp,
			SizeBytes: f.Length(),
		})
		if isTorrentFileComplete(tor, f) {
			completed[dp] = true
		}
	}
	return filterVerifiedSlicesFromFiles(entries, completed, claimedSlices)
}

func shouldTriggerStopSentinel(path string, selfPID int) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed != "" {
		if targetPID, convErr := strconv.Atoi(trimmed); convErr == nil {
			if targetPID != selfPID {
				return false
			}
		}
	}
	return true
}

func startStopSentinelWatcher(ctx context.Context, home string, cancel context.CancelFunc) {
	stopPath := seedStopSentinelPath(home)
	altStopPath := seedAltStopSentinelPath(home)
	selfPID := os.Getpid()
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if shouldTriggerStopSentinel(stopPath, selfPID) {
					log.Printf("[openface-seed] graceful stop sentinel detected (%s)", stopPath)
					cancel()
					return
				}
				if shouldTriggerStopSentinel(altStopPath, selfPID) {
					log.Printf("[openface-seed] graceful stop sentinel detected (%s)", altStopPath)
					cancel()
					return
				}
			}
		}
	}()
}

type rateLimitSetter interface {
	SetRateLimits(maxUpBytesPerSec, maxDownBytesPerSec int64)
}

func applySeedBandwidthSchedule(eng rateLimitSetter, cfg seedConfig, sched *seeder.BandwidthSchedule, now time.Time) (upBps, downBps int64, activeRule string) {
	upBps = cfg.MaxUploadBytesPerS
	downBps = cfg.MaxDownloadBytesPerS
	if sched != nil {
		if u, d, rule, matched := sched.EvaluateWithDefaults(now, cfg.MaxUploadBytesPerS, cfg.MaxDownloadBytesPerS); matched {
			upBps = u
			downBps = d
			activeRule = rule
		}
	}
	if eng != nil {
		eng.SetRateLimits(upBps, downBps)
	}
	return upBps, downBps, activeRule
}

func cmdSeedRun(args []string) error {
	fs := flag.NewFlagSet("seed run", flag.ExitOnError)
	home := fs.String("home", defaultSeedHome(), "State directory for background seeder")
	nf := bindNetworkFlags(fs)
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	lockFile, err := acquireDaemonLock(*home)
	if err != nil {
		existing := readDaemonPID(*home)
		if existing > 0 {
			return fmt.Errorf("background seeder already running (pid=%d)", existing)
		}
		return fmt.Errorf("background seeder already running (%w)", err)
	}
	defer releaseDaemonLock(lockFile)

	if existing := readDaemonPID(*home); existing > 0 && existing != os.Getpid() && isProcessAlive(existing) {
		return fmt.Errorf("background seeder already running (pid=%d)", existing)
	}
	// Clear any stale graceful-stop sentinel left from an earlier shutdown.
	_ = os.Remove(seedStopSentinelPath(*home))
	_ = os.Remove(seedAltStopSentinelPath(*home))
	defer func() {
		_ = os.Remove(seedStopSentinelPath(*home))
		_ = os.Remove(seedAltStopSentinelPath(*home))
	}()

	cfg := loadSeedConfig(*home)
	if err := os.MkdirAll(*home, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(seedTorrentsDir(*home), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(seedDataDir(*home), 0o700); err != nil {
		return err
	}

	padMin, padMax, _ := p2p.ParseLatencyPad(cfg.LatencyPad)
	netCfg, netErr := resolveSeedNetworkConfig(cfg, nf)
	if netErr != nil {
		return fmt.Errorf("invalid seed network config: %w", netErr)
	}
	var bwSched *seeder.BandwidthSchedule
	if strings.TrimSpace(cfg.BandwidthSchedule) != "" {
		parsedSched, sErr := seeder.ParseBandwidthSchedule(cfg.BandwidthSchedule)
		if sErr != nil {
			log.Printf("[openface-seed] ignoring invalid bandwidth_schedule %q: %v", cfg.BandwidthSchedule, sErr)
		} else {
			bwSched = parsedSched
		}
	}
	initUp, initDown, initRule := applySeedBandwidthSchedule(nil, cfg, bwSched, time.Now())

	listenPort := cfg.ListenPort
	p2pCfg := p2p.Config{
		DataDir:                seedDataDir(*home),
		ListenPort:             listenPort,
		Seed:                   true,
		DisableUPnP:            cfg.DisableUPnP,
		MaxUploadBytesPerSec:   initUp,
		MaxDownloadBytesPerSec: initDown,
		LatencyPadMin:          padMin,
		LatencyPadMax:          padMax,
	}
	netCfg.applyToP2PConfig(&p2pCfg)
	eng, err := p2p.NewEngine(p2pCfg)
	if err != nil && listenPort != 0 {
		log.Printf("[openface-seed] port %d unavailable (%v); falling back to ephemeral port", listenPort, err)
		listenPort = 0
		p2pCfg.ListenPort = 0
		eng, err = p2p.NewEngine(p2pCfg)
	}
	if err != nil {
		return fmt.Errorf("start p2p seed engine: %w", err)
	}
	defer eng.Close()
	if initRule != "" {
		log.Printf("[openface-seed] bandwidth schedule active (%s): up=%d B/s down=%d B/s", initRule, initUp, initDown)
	}
	lastAppliedUp, lastAppliedDown, lastAppliedRule := initUp, initDown, initRule

	// Write daemon.pid only AFTER P2P socket initialization succeeds so parent readiness check is exact.
	if err := writeDaemonPID(*home, os.Getpid()); err != nil {
		return err
	}
	defer func() {
		if readDaemonPID(*home) == os.Getpid() {
			_ = os.Remove(seedPIDPath(*home))
		}
	}()

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(sigCtx)
	defer cancel()
	startStopSentinelWatcher(ctx, *home, cancel)

	log.Printf("[openface-seed] daemon started pid=%d peer=%s port=%d max_upload=%d B/s api=%s",
		os.Getpid(), cfg.PeerID, listenPort, cfg.MaxUploadBytesPerS, cfg.CatalogAPI)
	if ps := netCfg.redactedProxySummary(); ps != "" {
		log.Printf("[openface-seed] proxy routing active: %s", ps)
	}
	if len(netCfg.Trackers) > 0 || len(netCfg.ExtraTrackers) > 0 {
		log.Printf("[openface-seed] custom/extra trackers active (%d total)", len(netCfg.effectiveTrackers()))
	}

	active := make(map[string]seedRegistryEntry)        // infohash_v2 -> active entry
	activeTorrents := make(map[string]*torrent.Torrent) // infohash_v2 -> attached torrent
	httpClient, hcErr := netCfg.catalogHTTPClient(20*time.Second, cfg.CatalogAPI)
	if hcErr != nil {
		return fmt.Errorf("configure seed catalog HTTP client: %w", hcErr)
	}
	statsStore := seeder.OpenStatsStore(*home)
	sampleStats := func() {
		var seededBytes int64
		for _, it := range active {
			seededBytes += it.SizeBytes
		}
		st := eng.Stats()
		statsStore.RecordSessionCounters(time.Now().UTC(), st.BytesWritten, st.BytesRead, st.ActiveTorrents, st.ConnectedPeers, seededBytes)
	}
	defer func() {
		sampleStats()
		_ = statsStore.Flush()
	}()

	syncRegistry := func() {
		curCfg := loadSeedConfig(*home)
		wanted := make(map[string]seedRegistryEntry)
		var orderedWanted []seedRegistryEntry
		_ = withSeedRegistryLock(*home, func() error {
			reg := loadSeedRegistry(*home)
			pruned := false
			kept := make([]seedRegistryEntry, 0, len(reg))
			for _, it := range reg {
				ih := strings.ToLower(strings.TrimSpace(it.InfoHashV2))
				if !isValidHex64(ih) || (it.SourceDir == "" && len(it.FileMap) == 0) {
					pruned = true
					continue
				}
				if len(it.FileMap) > 0 {
					anyAlive := false
					for _, localPath := range it.FileMap {
						if fi, err := os.Stat(localPath); err == nil && fi.Mode().IsRegular() {
							anyAlive = true
							break
						}
					}
					if !anyAlive {
						log.Printf("[openface-seed] cross-seed source files removed; unregistering %s", it.RepoID)
						pruned = true
						continue
					}
				} else if fi, err := os.Stat(it.SourceDir); err != nil || !fi.IsDir() {
					log.Printf("[openface-seed] source dir removed (%s); unregistering %s", it.SourceDir, it.RepoID)
					pruned = true
					continue
				}
				it.InfoHashV2 = ih
				kept = append(kept, it)
			}
			if pruned {
				_ = saveSeedRegistry(*home, kept)
			}
			allowed, skipped := filterSeedRegistryEntriesByPolicy(curCfg, kept, *home, seedAvailableDiskBytesFn)
			for _, sk := range skipped {
				log.Printf("[openface-seed] policy skipped %s: %s", sk.Entry.RepoID, sk.Reason)
			}
			orderedWanted = allowed
			for _, it := range allowed {
				wanted[it.InfoHashV2] = it
			}
			return nil
		})

		// Drop removed, deleted, or policy-excluded entries.
		for ih, prev := range active {
			if _, ok := wanted[ih]; !ok {
				eng.DropArchive(prev.InfoHashV2, prev.InfoHashV1, prev.TorrentName)
				eng.ClearLocalCompletion(prev.InfoHashV2, prev.InfoHashV1)
				cleanupSeedLinkTree(seedDataDir(*home), prev.TorrentName)
				cleanupStageFingerprint(*home, ih)
				delete(active, ih)
				delete(activeTorrents, ih)
				log.Printf("[openface-seed] stopped seeding %s", prev.RepoID)
			}
		}

		// Load newly registered or modified entries cleanly via zero-copy symlinks (pinned repos first).
		for _, it := range orderedWanted {
			ih := it.InfoHashV2
			if prev, ok := active[ih]; ok {
				if seedRegistryEntrySameTarget(prev, it) {
					continue
				}
				// Entry's files, FileMap, SourceDir, or CoveredSlices changed: drop old torrent before re-attaching.
				eng.DropArchive(prev.InfoHashV2, prev.InfoHashV1, prev.TorrentName)
				delete(active, ih)
				delete(activeTorrents, ih)
			}
			tPath := filepath.Join(seedTorrentsDir(*home), ih+".torrent")
			tBytes, err := os.ReadFile(tPath)
			if err != nil {
				log.Printf("[openface-seed] missing torrent blob for %s (%v)", it.RepoID, err)
				continue
			}
			v1, v2, err := torrentpack.VerifyTorrentInfoHashes(tBytes)
			if err != nil || !strings.EqualFold(v2, ih) {
				log.Printf("[openface-seed] rejecting tampered torrent blob for %s", it.RepoID)
				continue
			}
			tName, err := p2p.TorrentName(tBytes)
			if err != nil {
				log.Printf("[openface-seed] unsafe torrent name for %s: %v", it.RepoID, err)
				continue
			}
			if len(it.FileMap) > 0 {
				if _, _, err := stageCrossSeedRegistryEntry(seedDataDir(*home), tName, it, tBytes); err != nil {
					log.Printf("[openface-seed] cross-seed stage prep failed for %s: %v", it.RepoID, err)
					continue
				}
			} else if err := prepareSeedLinkTree(seedDataDir(*home), tName, it.SourceDir, it.Files, torrentZeroByteFiles(tBytes)); err != nil {
				log.Printf("[openface-seed] symlink prep failed for %s: %v", it.RepoID, err)
				continue
			}

			// Trust recorded piece completion only when a prior verified fingerprint exists
			// and matches the current staged files; otherwise clear stale BoltDB records,
			// re-verify from disk, and invalidate the fingerprint if corruption is detected.
			tor, _, err := attachStagedSeedEntry(*home, eng, ih, tBytes, tName, it)
			if err != nil {
				log.Printf("[openface-seed] p2p attach failed for %s: %v", it.RepoID, err)
				continue
			}
			it.InfoHashV1 = v1
			it.TorrentName = tName
			active[ih] = it
			activeTorrents[ih] = tor
			srcLabel := it.SourceDir
			if srcLabel == "" {
				srcLabel = fmt.Sprintf("cross-seed (%d files)", len(it.FileMap))
			}
			log.Printf("[openface-seed] verifying & seeding %s (%s zero-copy from %s)",
				it.RepoID, formatSeedBytes(it.SizeBytes), srcLabel)
		}
	}

	lastSentSig := ""
	sendHeartbeat := func(force bool) {
		if len(active) == 0 {
			return
		}
		progress := eng.Progress()
		verifiedNames := make(map[string]bool, len(progress))
		verifiedHashes := make(map[string]bool, len(progress))
		for _, tp := range progress {
			if tp.Seeding {
				if tp.Name != "" {
					verifiedNames[tp.Name] = true
				}
				if tp.InfoHash != "" {
					verifiedHashes[strings.ToLower(tp.InfoHash)] = true
				}
			}
		}
		var ready []string
		var slices []catalog.SliceReport
		for ih, it := range active {
			fullVerified := verifiedNames[it.TorrentName] ||
				(it.InfoHashV1 != "" && verifiedHashes[strings.ToLower(it.InfoHashV1)]) ||
				verifiedHashes[ih]
			if !it.Partial && fullVerified {
				ready = append(ready, ih)
			} else if len(it.CoveredSlices) > 0 {
				if verified := verifiedCoveredSlices(activeTorrents[ih], it.CoveredSlices); len(verified) > 0 {
					slices = append(slices, catalog.SliceReport{
						InfoHash: ih,
						SliceIDs: verified,
					})
				}
			}
		}
		if len(ready) == 0 && len(slices) == 0 {
			return
		}
		sort.Strings(ready)
		sort.Slice(slices, func(i, j int) bool { return slices[i].InfoHash < slices[j].InfoHash })
		sigParts := append([]string{}, ready...)
		for _, sl := range slices {
			sigParts = append(sigParts, sl.InfoHash+":"+strings.Join(sl.SliceIDs, "+"))
		}
		sig := strings.Join(sigParts, ",")
		if !force && sig == lastSentSig {
			return
		}
		payload := map[string]any{
			"peer_id":    cfg.PeerID,
			"region":     cfg.Region,
			"infohashes": ready,
			"slices":     slices,
		}
		body, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.CatalogAPI+"/api/v1/swarm/heartbeat", bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpClient.Do(req)
		if err != nil {
			log.Printf("[openface-seed] heartbeat warning: %v", fastfetch.RedactURLError(err))
			return
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			log.Printf("[openface-seed] heartbeat HTTP %d", resp.StatusCode)
			return
		}
		if sig != lastSentSig {
			lastSentSig = sig
			log.Printf("[openface-seed] heartbeat synced with %s (peer=%s, verified_repos=%d)", cfg.CatalogAPI, cfg.PeerID, len(ready))
		}
	}

	syncRegistry()
	sendHeartbeat(true)

	reloadTicker := time.NewTicker(5 * time.Second)
	defer reloadTicker.Stop()
	hbTicker := time.NewTicker(90 * time.Second)
	defer hbTicker.Stop()
	schedTicker := time.NewTicker(30 * time.Second)
	defer schedTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Printf("[openface-seed] shutting down gracefully")
			return nil
		case <-reloadTicker.C:
			syncRegistry()
			sampleStats()
			sendHeartbeat(false)
		case <-schedTicker.C:
			if bwSched != nil {
				u, d, rule := applySeedBandwidthSchedule(eng, cfg, bwSched, time.Now())
				if u != lastAppliedUp || d != lastAppliedDown || rule != lastAppliedRule {
					lastAppliedUp, lastAppliedDown, lastAppliedRule = u, d, rule
					log.Printf("[openface-seed] schedule transition (rule=%q): up=%d B/s down=%d B/s", rule, u, d)
				}
			}
		case <-hbTicker.C:
			sendHeartbeat(true)
		}
	}
}

// maybeRegisterPulledArchive handles opt-in background seeding right after `openface pull` finishes.
// Never silently starts a daemon without consent; never blocks non-TTY scripts/CI.
func maybeRegisterPulledArchive(ctx context.Context, apiBase string, entry *catalog.Entry, downloadDir string, forceSeed, noSeed bool) {
	maybeRegisterPulledArchiveInHomeWithNetwork(ctx, defaultSeedHome(), apiBase, entry, downloadDir, forceSeed, noSeed, resolvedNetworkConfig{}, os.Stderr)
}

func maybeRegisterPulledArchiveWithNetwork(ctx context.Context, apiBase string, entry *catalog.Entry, downloadDir string, forceSeed, noSeed bool, netCfg resolvedNetworkConfig) {
	maybeRegisterPulledArchiveInHomeWithNetwork(ctx, defaultSeedHome(), apiBase, entry, downloadDir, forceSeed, noSeed, netCfg, os.Stderr)
}

func maybeRegisterPulledArchiveInHome(ctx context.Context, home, apiBase string, entry *catalog.Entry, downloadDir string, forceSeed, noSeed bool, warnOut io.Writer) {
	maybeRegisterPulledArchiveInHomeWithNetwork(ctx, home, apiBase, entry, downloadDir, forceSeed, noSeed, resolvedNetworkConfig{}, warnOut)
}

func maybeRegisterPulledArchiveInHomeWithNetwork(ctx context.Context, home, apiBase string, entry *catalog.Entry, downloadDir string, forceSeed, noSeed bool, netCfg resolvedNetworkConfig, warnOut io.Writer) {
	if noSeed || entry == nil || !entry.HasTorrentBlob {
		return
	}
	if warnOut == nil {
		warnOut = os.Stderr
	}
	ih := strings.ToLower(strings.TrimSpace(entry.Manifest.InfoHashV2))
	if !isValidHex64(ih) {
		return
	}
	if strings.TrimSpace(home) == "" {
		home = defaultSeedHome()
	}
	cfg := loadSeedConfig(home)

	shouldSeed := forceSeed || cfg.Enabled
	if shouldSeed {
		// Enforce user seed policies BEFORE mutating cfg.Enabled = true or writing config.json.
		if allowed, reason := seedPolicyAllowsEntry(cfg, entry.Manifest.RepoType, entry.Manifest.RepoID, home, seedAvailableDiskBytesFn); !allowed {
			fmt.Fprintf(warnOut, "[openface] background seed handoff skipped for %s: %s\n", entry.Manifest.RepoID, reason)
			printHFCacheSeedHint()
			return
		}
		if forceSeed && !cfg.Enabled {
			cfg.Enabled = true
			cfg.Prompted = true
			cfg.CatalogAPI = strings.TrimRight(apiBase, "/")
			applyResolvedNetworkToSeedConfigIfUnset(&cfg, netCfg)
			_ = saveSeedConfig(home, cfg)
		}
	} else if !cfg.Prompted {
		if isInteractiveTerminal() {
			if allowed, reason := seedPolicyAllowsEntry(cfg, entry.Manifest.RepoType, entry.Manifest.RepoID, home, seedAvailableDiskBytesFn); !allowed {
				fmt.Fprintf(warnOut, "[openface] background seed handoff skipped for %s: %s\n", entry.Manifest.RepoID, reason)
				printHFCacheSeedHint()
				return
			}
			fmt.Printf("\nKeep seeding pulled models in the background (0 extra disk, polite 5 MB/s upload cap; stop anytime: `openface seed off`)? [y/N]: ")
			reader := bufio.NewReader(os.Stdin)
			line, _ := reader.ReadString('\n')
			ans := strings.ToLower(strings.TrimSpace(line))
			cfg.Prompted = true
			if ans == "y" || ans == "yes" {
				cfg.Enabled = true
				cfg.CatalogAPI = strings.TrimRight(apiBase, "/")
				if cfg.MaxUploadBytesPerS == 0 {
					cfg.MaxUploadBytesPerS = defaultPullSeedUploadCap
				}
				applyResolvedNetworkToSeedConfigIfUnset(&cfg, netCfg)
				shouldSeed = true
			}
			_ = saveSeedConfig(home, cfg)
		} else {
			fmt.Printf("Tip: run `openface seed on --max-upload 5MB` (or pass `--seed`) to automatically seed pulled models with 0 extra disk space.\n")
			printHFCacheSeedHint()
			return
		}
	}

	if !shouldSeed {
		printHFCacheSeedHint()
		return
	}

	if err := registerPulledRepoForSeeding(ctx, home, apiBase, entry, downloadDir); err != nil {
		fmt.Fprintf(warnOut, "[openface] background seed handoff skipped: %v\n", err)
		return
	}
	pid, err := ensureSeedDaemonRunning(home, "", false)
	if err != nil {
		fmt.Fprintf(warnOut, "[openface] registered for seeding, but could not start background daemon: %v\n", err)
		return
	}
	capNote := "uncapped upload"
	if cfg.MaxUploadBytesPerS > 0 {
		capNote = fmt.Sprintf("upload cap %.1f MB/s", float64(cfg.MaxUploadBytesPerS)/1e6)
	}
	fmt.Printf("[openface] background seeding active for %s (0 extra disk, %s, pid=%d; stop anytime: openface seed off)\n",
		entry.Manifest.RepoID, capNote, pid)
	printHFCacheSeedHint()
}

func printHFCacheSeedHint() {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return
	}
	hubDir := filepath.Join(home, ".cache", "huggingface", "hub")
	if env := strings.TrimSpace(os.Getenv("HF_HUB_CACHE")); env != "" {
		hubDir = env
	} else if env := strings.TrimSpace(os.Getenv("HF_HOME")); env != "" {
		hubDir = filepath.Join(env, "hub")
	}
	entries, err := os.ReadDir(hubDir)
	if err != nil {
		return
	}
	cached := 0
	for _, de := range entries {
		if !de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasPrefix(name, "models--") || strings.HasPrefix(name, "datasets--") {
			cached++
		}
	}
	if cached > 0 {
		fmt.Printf("Tip: found %d cached Hugging Face %s in %s — run `openface seed-hf-cache --seed` to seed them with 0 extra disk.\n",
			cached, map[bool]string{true: "repo", false: "repos"}[cached == 1], hubDir)
	}
}

func registerPulledRepoForSeeding(ctx context.Context, home, apiBase string, entry *catalog.Entry, downloadDir string) error {
	ih := strings.ToLower(strings.TrimSpace(entry.Manifest.InfoHashV2))
	if !isValidHex64(ih) {
		return fmt.Errorf("invalid infohash_v2")
	}
	cfg := loadSeedConfig(home)
	if allowed, reason := seedPolicyAllowsEntry(cfg, entry.Manifest.RepoType, entry.Manifest.RepoID, home, seedAvailableDiskBytesFn); !allowed {
		return fmt.Errorf("seed policy rejected %s: %s", entry.Manifest.RepoID, reason)
	}
	absDir, err := filepath.Abs(downloadDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(seedTorrentsDir(home), 0o700); err != nil {
		return err
	}

	// Fetch and cryptographically verify canonical .torrent blob if not already cached.
	tPath := filepath.Join(seedTorrentsDir(home), ih+".torrent")
	tBytes, err := os.ReadFile(tPath)
	if err != nil || len(tBytes) == 0 {
		client, cerr := seedCatalogHTTPClient(30*time.Second, apiBase, cfg)
		if cerr != nil {
			return cerr
		}
		candidates := mirror.BuildCandidateList(apiBase, nil)
		resp, _, err := mirror.GetWithFailover(ctx, client, candidates, "/api/v1/torrents/"+ih+".torrent")
		if err != nil {
			return err
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if readErr != nil || resp.StatusCode != http.StatusOK {
			return fmt.Errorf("fetch canonical torrent HTTP %d", resp.StatusCode)
		}
		tBytes = raw
	}

	v1, v2, err := torrentpack.VerifyTorrentInfoHashes(tBytes)
	if err != nil || !strings.EqualFold(v2, ih) {
		return fmt.Errorf("torrent infohash mismatch (got=%s want=%s)", v2, ih)
	}
	tName, err := p2p.TorrentName(tBytes)
	if err != nil {
		return err
	}
	sanitized, err := p2p.SanitizeTorrentBytes(tBytes)
	if err != nil {
		return fmt.Errorf("sanitize canonical torrent: %w", err)
	}
	if len(sanitized) == 0 {
		return errors.New("sanitize canonical torrent: empty output")
	}
	if err := os.WriteFile(tPath, sanitized, 0o644); err != nil {
		return err
	}

	// If P2P pull downloaded into <outDir>/<tName>/..., point SourceDir to the actual repo root.
	sourceDir := absDir
	nested := filepath.Join(absDir, tName)
	if fi, statErr := os.Stat(nested); statErr == nil && fi.IsDir() {
		sourceDir = nested
	}

	filePaths := make([]string, 0, len(entry.Manifest.Files))
	zeroByteFiles := make(map[string]bool)
	for _, f := range entry.Manifest.Files {
		clean := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(f.Path)), "/")
		if clean != "" {
			filePaths = append(filePaths, clean)
			if f.SizeBytes == 0 {
				zeroByteFiles[clean] = true
			}
		}
	}

	if err := prepareSeedLinkTree(seedDataDir(home), tName, sourceDir, filePaths, zeroByteFiles); err != nil {
		return err
	}

	rec := seedRegistryEntry{
		RepoID:      entry.Manifest.RepoID,
		RepoType:    entry.Manifest.RepoType,
		Subset:      entry.Manifest.Subset,
		InfoHashV1:  v1,
		InfoHashV2:  ih,
		TorrentName: tName,
		SourceDir:   sourceDir,
		SizeBytes:   entry.Manifest.TotalSizeBytes,
		Files:       filePaths,
		AddedAt:     time.Now().UTC(),
	}
	return upsertSeedRegistryEntry(home, rec)
}

func upsertSeedRegistryEntry(home string, rec seedRegistryEntry) error {
	return withSeedRegistryLock(home, func() error {
		reg := loadSeedRegistry(home)
		replaced := false
		for i := range reg {
			if strings.EqualFold(reg[i].InfoHashV2, rec.InfoHashV2) {
				reg[i] = rec
				replaced = true
				break
			}
		}
		if !replaced {
			reg = append(reg, rec)
		}
		return saveSeedRegistry(home, reg)
	})
}

// registerPartialPulledRepoForSeeding registers a filtered pull (single quant, subset of files,
// or piece-aligned slice) into the background seed daemon registry, merging with any previously
// registered verified files for the same InfoHashV2 so multi-quant pulls accumulate seamlessly.
func registerPartialPulledRepoForSeeding(ctx context.Context, home, apiBase string, entry *catalog.Entry, downloadDir string, pulledRelPaths []string, coveredSlices []string) error {
	absDir, err := filepath.Abs(downloadDir)
	if err != nil {
		return err
	}
	ih := strings.ToLower(strings.TrimSpace(entry.Manifest.InfoHashV2))
	if !isValidHex64(ih) {
		return fmt.Errorf("invalid infohash_v2")
	}
	tPath := filepath.Join(seedTorrentsDir(home), ih+".torrent")
	sourceDir := absDir
	if raw, rErr := os.ReadFile(tPath); rErr == nil && len(raw) > 0 {
		if tName, nErr := p2p.TorrentName(raw); nErr == nil && tName != "" {
			nested := filepath.Join(absDir, tName)
			if fi, statErr := os.Stat(nested); statErr == nil && fi.IsDir() {
				sourceDir = nested
			}
		}
	}
	newFileMap := make(map[string]string, len(pulledRelPaths))
	for _, rel := range pulledRelPaths {
		norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/")
		if norm == "" {
			continue
		}
		full, jErr := safeJoinUnder(sourceDir, norm)
		if jErr != nil {
			continue
		}
		// Always populate the candidate path even if files reside under <absDir>/<tName>
		// (e.g. first-time P2P pull before <ih>.torrent is cached) so registerPartialPulledFileMapForSeeding
		// can resolve them from nestedDir right after fetching and verifying the canonical .torrent.
		newFileMap[norm] = full
	}
	return registerPartialPulledFileMapForSeeding(ctx, home, apiBase, entry, absDir, newFileMap, coveredSlices)
}

// registerPartialPulledFileMapForSeeding registers one or more verified manifest-relative files
// mapped to arbitrary local absolute paths (used by `openface pull --quant --seed`, `openface run --seed`,
// and `openface serve --seed`). Existing verified files in the seed registry for the same InfoHashV2
// are atomically merged under the registry lock; once all non-empty manifest files are present on disk,
// the entry automatically promotes to a full verified archive seed.
func registerPartialPulledFileMapForSeeding(ctx context.Context, home, apiBase string, entry *catalog.Entry, fallbackDir string, newFileMap map[string]string, explicitCoveredSlices []string) error {
	if entry == nil {
		return fmt.Errorf("catalog entry is required")
	}
	ih := strings.ToLower(strings.TrimSpace(entry.Manifest.InfoHashV2))
	if !isValidHex64(ih) {
		return fmt.Errorf("invalid infohash_v2")
	}
	cfg := loadSeedConfig(home)
	if allowed, reason := seedPolicyAllowsEntry(cfg, entry.Manifest.RepoType, entry.Manifest.RepoID, home, seedAvailableDiskBytesFn); !allowed {
		return fmt.Errorf("seed policy rejected %s: %s", entry.Manifest.RepoID, reason)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(seedTorrentsDir(home), 0o700); err != nil {
		return err
	}
	tPath := filepath.Join(seedTorrentsDir(home), ih+".torrent")
	tBytes, err := os.ReadFile(tPath)
	if err != nil || len(tBytes) == 0 {
		client, cerr := seedCatalogHTTPClient(30*time.Second, apiBase, cfg)
		if cerr != nil {
			return cerr
		}
		candidates := mirror.BuildCandidateList(apiBase, nil)
		resp, _, err := mirror.GetWithFailover(ctx, client, candidates, "/api/v1/torrents/"+ih+".torrent")
		if err != nil {
			return err
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if readErr != nil || resp.StatusCode != http.StatusOK {
			return fmt.Errorf("fetch canonical torrent HTTP %d", resp.StatusCode)
		}
		tBytes = raw
	}
	v1, v2, err := torrentpack.VerifyTorrentInfoHashes(tBytes)
	if err != nil || !strings.EqualFold(v2, ih) {
		return fmt.Errorf("torrent infohash mismatch (got=%s want=%s)", v2, ih)
	}
	tName, err := p2p.TorrentName(tBytes)
	if err != nil {
		return err
	}
	sanitized, err := p2p.SanitizeTorrentBytes(tBytes)
	if err != nil {
		return fmt.Errorf("sanitize canonical torrent: %w", err)
	}
	if len(sanitized) == 0 {
		return errors.New("sanitize canonical torrent: empty output")
	}
	if err := writeFileAtomic(tPath, sanitized, 0o644); err != nil {
		return err
	}

	// If fallbackDir contained a nested <tName> directory (e.g. P2P pull output) and newFileMap
	// wasn't resolved against it yet, resolve any missing files cleanly from nested dir.
	resolvedNew := make(map[string]string, len(newFileMap))
	nestedDir := ""
	if strings.TrimSpace(fallbackDir) != "" {
		cand := filepath.Join(fallbackDir, tName)
		if fi, statErr := os.Stat(cand); statErr == nil && fi.IsDir() {
			nestedDir = cand
		}
	}
	manifestByNorm := make(map[string]manifest.FileEntry, len(entry.Manifest.Files))
	zeroByteFiles := make(map[string]bool)
	for _, f := range entry.Manifest.Files {
		norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(f.Path)), "/")
		if norm == "" {
			continue
		}
		manifestByNorm[norm] = f
		if f.SizeBytes == 0 {
			zeroByteFiles[norm] = true
		}
	}
	for rel, localPath := range newFileMap {
		norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/")
		fe, ok := manifestByNorm[norm]
		if !ok {
			continue
		}
		target := strings.TrimSpace(localPath)
		if nestedDir != "" {
			if nPath, jErr := safeJoinUnder(nestedDir, norm); jErr == nil {
				if fi, statErr := os.Stat(nPath); statErr == nil && fi.Mode().IsRegular() {
					target = nPath
				}
			}
		}
		if target == "" {
			continue
		}
		absPath, aErr := filepath.Abs(target)
		if aErr != nil {
			continue
		}
		fi, statErr := os.Stat(absPath)
		if statErr != nil || !fi.Mode().IsRegular() || (fe.SizeBytes >= 0 && fi.Size() != fe.SizeBytes) {
			continue
		}
		resolvedNew[norm] = absPath
	}
	if len(resolvedNew) == 0 {
		return fmt.Errorf("no local pulled files found to stage for partial seeding")
	}

	return withSeedRegistryLock(home, func() error {
		reg := loadSeedRegistry(home)
		mergedMap := make(map[string]string, len(resolvedNew))
		prevIdx := -1
		prevStageMode := ""
		for i := range reg {
			if strings.EqualFold(reg[i].InfoHashV2, ih) {
				prevIdx = i
				prevStageMode = reg[i].StageMode
				// Preserve previously verified files on disk for this same InfoHashV2.
				if len(reg[i].FileMap) > 0 {
					for rel, p := range reg[i].FileMap {
						norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/")
						fe, ok := manifestByNorm[norm]
						if !ok {
							continue
						}
						if fe.SizeBytes == 0 && strings.TrimSpace(p) == "" {
							mergedMap[norm] = ""
							continue
						}
						if fi, statErr := os.Stat(p); statErr == nil && fi.Mode().IsRegular() && (fe.SizeBytes < 0 || fi.Size() == fe.SizeBytes) {
							mergedMap[norm] = p
						}
					}
				} else if strings.TrimSpace(reg[i].SourceDir) != "" {
					for _, rel := range reg[i].Files {
						norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/")
						fe, ok := manifestByNorm[norm]
						if !ok {
							continue
						}
						if full, jErr := safeJoinUnder(reg[i].SourceDir, norm); jErr == nil {
							if fi, statErr := os.Stat(full); statErr == nil && fi.Mode().IsRegular() && (fe.SizeBytes < 0 || fi.Size() == fe.SizeBytes) {
								mergedMap[norm] = full
							}
						}
					}
				}
				break
			}
		}
		for rel, absPath := range resolvedNew {
			mergedMap[rel] = absPath
		}

		// Compute coverage across all present non-empty files first; if complete, materialize
		// manifest zero-byte files via StageMatchWithOptions (O_CREATE|O_EXCL, never os.WriteFile)
		// and persist them in FileMap as "" so daemon restarts/re-stages preserve them cleanly.
		presentPaths := make([]string, 0, len(mergedMap))
		for rel, p := range mergedMap {
			if strings.TrimSpace(p) != "" {
				presentPaths = append(presentPaths, rel)
			}
		}
		nonEmptyMatched, nonEmptyTotal, computedCovered := computeCoveredSlicesForPull(entry.Manifest.Files, presentPaths)
		isFull := nonEmptyTotal > 0 && nonEmptyMatched >= nonEmptyTotal
		if isFull {
			for zRel := range zeroByteFiles {
				if _, exists := mergedMap[zRel]; !exists {
					mergedMap[zRel] = ""
				}
			}
		}

		sortedPaths := make([]string, 0, len(mergedMap))
		for rel := range mergedMap {
			sortedPaths = append(sortedPaths, rel)
		}
		sort.Strings(sortedPaths)

		mfiles := make([]crossseed.MatchedFile, 0, len(sortedPaths))
		var totalBytes int64
		for _, norm := range sortedPaths {
			full := mergedMap[norm]
			if strings.TrimSpace(full) == "" {
				if zeroByteFiles[norm] {
					mfiles = append(mfiles, crossseed.MatchedFile{
						ManifestPath: norm,
						LocalPath:    "",
						SizeBytes:    0,
					})
				}
				continue
			}
			fi, statErr := os.Stat(full)
			if statErr != nil || !fi.Mode().IsRegular() {
				continue
			}
			mfiles = append(mfiles, crossseed.MatchedFile{
				ManifestPath: norm,
				LocalPath:    full,
				SizeBytes:    fi.Size(),
			})
			totalBytes += fi.Size()
		}
		if len(mfiles) == 0 {
			return fmt.Errorf("no local pulled files found to stage for partial seeding")
		}

		stageOpts, sErr := resolveCrossSeedStageOptions(prevStageMode, false)
		if sErr != nil {
			stageOpts = crossseed.StageOptions{}
		}
		linkRoot, _, err := crossseed.StageMatchWithOptions(seedDataDir(home), tName, mfiles, stageOpts)
		if err != nil {
			return err
		}
		if err := crossseed.StagePadFiles(linkRoot, entry.Manifest, mfiles); err != nil {
			return fmt.Errorf("stage BEP-47 pad files: %w", err)
		}

		covered := computedCovered
		if len(covered) == 0 && len(explicitCoveredSlices) > 0 {
			covered = append([]string(nil), explicitCoveredSlices...)
		}
		if isFull {
			covered = nil
		}

		rec := seedRegistryEntry{
			RepoID:        entry.Manifest.RepoID,
			RepoType:      entry.Manifest.RepoType,
			Subset:        entry.Manifest.Subset,
			InfoHashV1:    v1,
			InfoHashV2:    ih,
			TorrentName:   tName,
			SizeBytes:     totalBytes,
			FileMap:       mergedMap,
			StageMode:     prevStageMode,
			Partial:       !isFull,
			CoveredSlices: covered,
			AddedAt:       time.Now().UTC(),
		}
		if prevIdx >= 0 {
			reg[prevIdx] = rec
		} else {
			reg = append(reg, rec)
		}
		return saveSeedRegistry(home, reg)
	})
}

func torrentZeroByteFiles(tBytes []byte) map[string]bool {
	mi, err := metainfo.Load(bytes.NewReader(tBytes))
	if err != nil {
		return nil
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return nil
	}
	var zeros map[string]bool
	for _, f := range info.UpvertedFiles() {
		if f.Length != 0 {
			continue
		}
		if len(f.Path) > 0 && f.Path[0] == ".pad" {
			continue
		}
		rel := strings.TrimPrefix(filepath.ToSlash(strings.Join(f.Path, "/")), "/")
		if rel != "" {
			if zeros == nil {
				zeros = make(map[string]bool)
			}
			zeros[rel] = true
		}
	}
	return zeros
}

func prepareSeedLinkTree(dataDir, torrentName, sourceDir string, manifestFiles []string, zeroByteSets ...map[string]bool) error {
	if torrentName == "" || strings.Contains(torrentName, "..") || strings.ContainsAny(torrentName, `/\`) {
		return fmt.Errorf("unsafe torrent name %q", torrentName)
	}
	linkRoot := filepath.Join(dataDir, torrentName)
	if err := os.MkdirAll(linkRoot, 0o755); err != nil {
		return err
	}

	isZeroByte := func(rel string) bool {
		norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/")
		for _, s := range zeroByteSets {
			if s != nil && s[norm] {
				return true
			}
		}
		return false
	}

	seenSources := make(map[string]bool)
	linkFile := func(rel string) error {
		src, err := safeJoinUnder(sourceDir, rel)
		if err != nil {
			return err
		}
		dst, err := safeJoinUnder(linkRoot, rel)
		if err != nil {
			return err
		}
		realSrc, err := filepath.EvalSymlinks(src)
		if err != nil {
			realSrc = src
		}
		fi, err := os.Stat(realSrc)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && isZeroByte(rel) {
				if mkErr := os.MkdirAll(filepath.Dir(dst), 0o755); mkErr != nil {
					return mkErr
				}
				_ = os.Remove(dst)
				f, wErr := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
				if wErr != nil {
					return fmt.Errorf("materialize empty file %s: %w", dst, wErr)
				}
				if cErr := f.Close(); cErr != nil {
					return fmt.Errorf("materialize empty file %s: %w", dst, cErr)
				}
				return nil
			}
			return err
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("non-regular source file %q", rel)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		_ = os.Remove(dst)
		if seenSources[realSrc] {
			return copyFileIndependent(realSrc, dst)
		}
		seenSources[realSrc] = true
		if err := os.Symlink(realSrc, dst); err != nil {
			// Fallback to hardlink (still 0 bytes duplicated) on platforms disallowing symlinks.
			if linkErr := os.Link(realSrc, dst); linkErr != nil {
				return fmt.Errorf("stage %s -> %s: symlink failed (%v) and hardlink failed (%v); on Windows enable Developer Mode or keep staging and model folders on the same drive", dst, realSrc, err, linkErr)
			}
		}
		return nil
	}

	if len(manifestFiles) > 0 {
		for _, rel := range manifestFiles {
			if err := linkFile(rel); err != nil {
				return err
			}
		}
		return nil
	}

	return filepath.WalkDir(sourceDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(sourceDir, path)
		if err != nil {
			return err
		}
		return linkFile(filepath.ToSlash(rel))
	})
}

func cleanupSeedLinkTree(dataDir, torrentName string) {
	if torrentName == "" || strings.Contains(torrentName, "..") || strings.ContainsAny(torrentName, `/\`) {
		return
	}
	absRoot, err := filepath.Abs(dataDir)
	if err != nil {
		return
	}
	target, err := filepath.Abs(filepath.Join(absRoot, torrentName))
	if err != nil || target == absRoot || !strings.HasPrefix(target, absRoot+string(filepath.Separator)) {
		return
	}
	_ = os.RemoveAll(target)
}

func isInteractiveTerminal() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func formatSeedBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	f := float64(n)
	switch {
	case f >= 1e12:
		return fmt.Sprintf("%.2f TB", f/1e12)
	case f >= 1e9:
		return fmt.Sprintf("%.2f GB", f/1e9)
	case f >= 1e6:
		return fmt.Sprintf("%.1f MB", f/1e6)
	case f >= 1e3:
		return fmt.Sprintf("%.1f KB", f/1e3)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func installAutostartService(home string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "darwin":
		plistDir := filepath.Join(userHome, "Library", "LaunchAgents")
		if err := os.MkdirAll(plistDir, 0o755); err != nil {
			return "", err
		}
		plistPath := filepath.Join(plistDir, "co.openface.seed.plist")
		plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>co.openface.seed</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>seed</string>
    <string>run</string>
    <string>--home</string>
    <string>%s</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key>
    <false/>
  </dict>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, xmlEscape(exe), xmlEscape(home), xmlEscape(seedLogPath(home)), xmlEscape(seedLogPath(home)))
		if err := os.WriteFile(plistPath, []byte(plist), 0o644); err != nil {
			return "", err
		}
		_ = exec.Command("launchctl", "unload", plistPath).Run()
		_ = exec.Command("launchctl", "load", "-w", plistPath).Run()
		return plistPath, nil

	case "linux":
		unitDir := filepath.Join(userHome, ".config", "systemd", "user")
		if err := os.MkdirAll(unitDir, 0o755); err != nil {
			return "", err
		}
		unitPath := filepath.Join(unitDir, "openface-seed.service")
		unit := fmt.Sprintf(`[Unit]
Description=OpenFace Zero-Copy Background Seeder
After=network-online.target

[Service]
ExecStart=%q seed run --home %q
Restart=on-failure
RestartSec=10

[Install]
WantedBy=default.target
`, exe, home)
		if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
			return "", err
		}
		_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
		_ = exec.Command("systemctl", "--user", "enable", "--now", "openface-seed.service").Run()
		return unitPath, nil

	case "windows":
		appData := strings.TrimSpace(os.Getenv("APPDATA"))
		if appData == "" {
			appData = filepath.Join(userHome, "AppData", "Roaming")
		}
		cleanExe := strings.TrimRight(filepath.Clean(exe), `\/`)
		cleanHome := strings.TrimRight(filepath.Clean(home), `\/`)
		cleanLog := strings.TrimRight(filepath.Clean(seedLogPath(home)), `\/`)
		if hasUnsafeWindowsLauncherChar(cleanExe) || hasUnsafeWindowsLauncherChar(cleanHome) || hasUnsafeWindowsLauncherChar(cleanLog) {
			return "", fmt.Errorf("cannot create Windows Startup launcher: unsafe characters in path")
		}
		startupDir := filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup")
		if err := os.MkdirAll(startupDir, 0o755); err != nil {
			return "", err
		}
		// Remove any legacy .cmd launcher to avoid double-launching.
		_ = os.Remove(filepath.Join(startupDir, "openface-seed.cmd"))
		vbsPath := filepath.Join(startupDir, "openface-seed.vbs")
		// Headless WScript.Shell launcher (windowStyle=0, waitOnReturn=False) redirecting
		// stdout and stderr to daemon.log so startup/runtime diagnostics are never silently lost.
		script := fmt.Sprintf("Set WshShell = CreateObject(\"WScript.Shell\")\r\nWshShell.Run \"cmd.exe /c \"\"\"\"%s\"\" seed run --home \"\"%s\"\" >> \"\"%s\"\" 2>&1\"\"\", 0, False\r\n", cleanExe, cleanHome, cleanLog)
		if err := os.WriteFile(vbsPath, []byte(script), 0o644); err != nil {
			return "", err
		}
		return vbsPath, nil

	default:
		return "", fmt.Errorf("login autostart not supported on %s", runtime.GOOS)
	}
}

func hasUnsafeWindowsLauncherChar(s string) bool {
	if s == "" {
		return true
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
		switch r {
		case '"', '!', '%', '&', '|', '<', '>', '^':
			return true
		}
	}
	return false
}

var legacyLaunchdKeepAliveRe = regexp.MustCompile(`<key>KeepAlive</key>\s*<true\s*/>`)

const upgradedLaunchdKeepAliveXML = "<key>KeepAlive</key>\n  <dict>\n    <key>SuccessfulExit</key>\n    <false/>\n  </dict>"

func launchdPlistPath() (string, error) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(userHome, "Library", "LaunchAgents", "co.openface.seed.plist"), nil
}

// upgradeLegacyLaunchdKeepAlivePlist atomically rewrites legacy macOS LaunchAgent plists
// containing `<key>KeepAlive</key><true/>` to `<SuccessfulExit><false/>` so clean pauses
// (`openface seed off --keep-autostart` / `openface seed pause`) are not immediately respawned.
func upgradeLegacyLaunchdKeepAlivePlist(plistPath string) (bool, error) {
	raw, err := os.ReadFile(plistPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if !legacyLaunchdKeepAliveRe.Match(raw) {
		return false, nil
	}
	updated := legacyLaunchdKeepAliveRe.ReplaceAll(raw, []byte(upgradedLaunchdKeepAliveXML))
	perm := os.FileMode(0o644)
	if fi, serr := os.Stat(plistPath); serr == nil && fi.Mode().Perm() != 0 {
		perm = fi.Mode().Perm()
	}
	if err := writeFileAtomic(plistPath, updated, perm); err != nil {
		return false, err
	}
	return true, nil
}

// stopLaunchdJobKeepPlist unloads the active macOS launchd job without deleting the plist
// on disk or permanently disabling it, preserving login autostart on next login.
func stopLaunchdJobKeepPlist(plistPath string) {
	target := fmt.Sprintf("gui/%d/co.openface.seed", os.Getuid())
	if err := exec.Command("launchctl", "bootout", target).Run(); err == nil {
		return
	}
	if strings.TrimSpace(plistPath) != "" {
		_ = exec.Command("launchctl", "unload", plistPath).Run()
	}
}

func stopSystemdUserServiceKeepUnit() bool {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	unitPath := filepath.Join(userHome, ".config", "systemd", "user", "openface-seed.service")
	if _, err := os.Stat(unitPath); err != nil {
		return false
	}
	if exec.Command("systemctl", "--user", "is-active", "--quiet", "openface-seed.service").Run() != nil {
		return false
	}
	return exec.Command("systemctl", "--user", "stop", "openface-seed.service").Run() == nil
}

func waitProcessExit(pid int, wait time.Duration) {
	if pid <= 0 {
		return
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if !isProcessAlive(pid) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// seedAvailableDiskBytesFn is a testable hook defaulting to seeder.AvailableDiskBytes.
var seedAvailableDiskBytesFn = seeder.AvailableDiskBytes

func seedSettingsChanged(prev, cur seedConfig) bool {
	return cur.ListenPort != prev.ListenPort ||
		cur.MaxUploadBytesPerS != prev.MaxUploadBytesPerS ||
		cur.MaxDownloadBytesPerS != prev.MaxDownloadBytesPerS ||
		cur.BandwidthSchedule != prev.BandwidthSchedule ||
		cur.DisableUPnP != prev.DisableUPnP ||
		cur.CatalogAPI != prev.CatalogAPI ||
		cur.LatencyPad != prev.LatencyPad ||
		cur.ModelsOnly != prev.ModelsOnly ||
		cur.MinFreeDiskBytes != prev.MinFreeDiskBytes ||
		cur.ProxyURL != prev.ProxyURL ||
		cur.CatalogProxyURL != prev.CatalogProxyURL ||
		cur.WebSeedProxyURL != prev.WebSeedProxyURL ||
		cur.P2PProxyURL != prev.P2PProxyURL ||
		cur.TrackerProxyURL != prev.TrackerProxyURL ||
		cur.DirectPeerConns != prev.DirectPeerConns ||
		!slices.Equal(cur.PinnedRepos, prev.PinnedRepos) ||
		!slices.Equal(cur.OnlyOrgs, prev.OnlyOrgs) ||
		!slices.Equal(cur.ExcludePatterns, prev.ExcludePatterns) ||
		!slices.Equal(cur.HFMirrors, prev.HFMirrors) ||
		!slices.Equal(cur.ExtraTrackers, prev.ExtraTrackers) ||
		!slices.Equal(cur.Trackers, prev.Trackers)
}

func isClearSentinel(s string) bool {
	v := strings.TrimSpace(s)
	return v == "" || strings.EqualFold(v, "off") || strings.EqualFold(v, "none")
}

func applyNetworkFlagsToSeedConfig(cfg *seedConfig, nf *networkFlags, visited map[string]bool) error {
	if cfg == nil || nf == nil {
		return nil
	}
	if visited["hf-mirrors"] {
		if isClearSentinel(nf.hfMirrors) {
			cfg.HFMirrors = nil
		} else {
			parsed, err := fastfetch.ParseHFMirrors(nf.hfMirrors)
			if err != nil {
				return fmt.Errorf("invalid --hf-mirrors: %w", err)
			}
			cfg.HFMirrors = parsed
		}
	}
	if visited["trackers"] {
		if isClearSentinel(nf.trackers) {
			cfg.Trackers = nil
		} else {
			validated, err := p2p.ValidateTrackers(splitCSVNonEmpty(nf.trackers), false)
			if err != nil {
				return fmt.Errorf("invalid --trackers: %w", err)
			}
			cfg.Trackers = validated
		}
	}
	if visited["extra-trackers"] || visited["trackers-file"] {
		var combined []string
		if visited["extra-trackers"] {
			if !isClearSentinel(nf.extraTrackers) {
				combined = append(combined, splitCSVNonEmpty(nf.extraTrackers)...)
			}
		} else {
			combined = append(combined, cfg.ExtraTrackers...)
		}
		if visited["trackers-file"] && !isClearSentinel(nf.trackersFile) {
			fileTrackers, err := p2p.LoadTrackersFile(strings.TrimSpace(nf.trackersFile))
			if err != nil {
				return fmt.Errorf("invalid --trackers-file: %w", err)
			}
			combined = append(combined, fileTrackers...)
		}
		if len(combined) == 0 {
			cfg.ExtraTrackers = nil
		} else {
			validated, err := p2p.ValidateTrackers(combined, false)
			if err != nil {
				return fmt.Errorf("invalid extra trackers: %w", err)
			}
			cfg.ExtraTrackers = validated
		}
	}
	setProxyField := func(flagName, raw string, dst *string) error {
		if !visited[flagName] {
			return nil
		}
		if isClearSentinel(raw) {
			*dst = ""
			return nil
		}
		if _, err := fastfetch.ValidateProxyURL(raw); err != nil {
			return fmt.Errorf("invalid --%s: %w", flagName, err)
		}
		*dst = strings.TrimSpace(raw)
		return nil
	}
	if err := setProxyField("proxy", nf.proxy, &cfg.ProxyURL); err != nil {
		return err
	}
	if err := setProxyField("catalog-proxy", nf.catalogProxy, &cfg.CatalogProxyURL); err != nil {
		return err
	}
	if err := setProxyField("webseed-proxy", nf.webSeedProxy, &cfg.WebSeedProxyURL); err != nil {
		return err
	}
	if err := setProxyField("p2p-proxy", nf.p2pProxy, &cfg.P2PProxyURL); err != nil {
		return err
	}
	if err := setProxyField("tracker-proxy", nf.trackerProxy, &cfg.TrackerProxyURL); err != nil {
		return err
	}
	if visited["proxy-peer-connections"] {
		cfg.DirectPeerConns = !nf.proxyPeerConnections
	}
	return nil
}

func applyResolvedNetworkToSeedConfigIfUnset(cfg *seedConfig, netCfg resolvedNetworkConfig) {
	if cfg == nil {
		return
	}
	if len(cfg.HFMirrors) == 0 && len(netCfg.HFMirrors) > 0 && netCfg.ExplicitFlags["hf-mirrors"] {
		cfg.HFMirrors = append([]string(nil), netCfg.HFMirrors...)
	}
	if len(cfg.Trackers) == 0 && len(netCfg.Trackers) > 0 && netCfg.ExplicitFlags["trackers"] {
		cfg.Trackers = append([]string(nil), netCfg.Trackers...)
	}
	if len(cfg.ExtraTrackers) == 0 && len(netCfg.ExtraTrackers) > 0 &&
		(netCfg.ExplicitFlags["extra-trackers"] || netCfg.ExplicitFlags["trackers-file"]) {
		cfg.ExtraTrackers = append([]string(nil), netCfg.ExtraTrackers...)
	}
	// Never silently persist ambient OPENFACE_*_PROXY environment credentials into
	// ~/.openface/seed/config.json; persist only proxy flags explicitly passed on the CLI.
	if cfg.ProxyURL == "" && netCfg.ExplicitFlags["proxy"] && strings.TrimSpace(netCfg.ExplicitProxies.Global) != "" {
		cfg.ProxyURL = strings.TrimSpace(netCfg.ExplicitProxies.Global)
	}
	if cfg.CatalogProxyURL == "" && netCfg.ExplicitFlags["catalog-proxy"] && strings.TrimSpace(netCfg.ExplicitProxies.Catalog) != "" && strings.TrimSpace(netCfg.ExplicitProxies.Catalog) != cfg.ProxyURL {
		cfg.CatalogProxyURL = strings.TrimSpace(netCfg.ExplicitProxies.Catalog)
	}
	if cfg.WebSeedProxyURL == "" && netCfg.ExplicitFlags["webseed-proxy"] && strings.TrimSpace(netCfg.ExplicitProxies.WebSeed) != "" && strings.TrimSpace(netCfg.ExplicitProxies.WebSeed) != cfg.ProxyURL {
		cfg.WebSeedProxyURL = strings.TrimSpace(netCfg.ExplicitProxies.WebSeed)
	}
	if cfg.P2PProxyURL == "" && netCfg.ExplicitFlags["p2p-proxy"] && strings.TrimSpace(netCfg.ExplicitProxies.P2P) != "" && strings.TrimSpace(netCfg.ExplicitProxies.P2P) != cfg.ProxyURL {
		cfg.P2PProxyURL = strings.TrimSpace(netCfg.ExplicitProxies.P2P)
	}
	if cfg.TrackerProxyURL == "" && netCfg.ExplicitFlags["tracker-proxy"] && strings.TrimSpace(netCfg.ExplicitProxies.Tracker) != "" && strings.TrimSpace(netCfg.ExplicitProxies.Tracker) != cfg.ProxyURL && strings.TrimSpace(netCfg.ExplicitProxies.Tracker) != cfg.P2PProxyURL {
		cfg.TrackerProxyURL = strings.TrimSpace(netCfg.ExplicitProxies.Tracker)
	}
	if !cfg.DirectPeerConns && netCfg.ExplicitFlags["proxy-peer-connections"] && netCfg.DirectPeerConns {
		cfg.DirectPeerConns = true
	}
}

// resolveSeedNetworkConfig merges explicit CLI flags (when nf != nil) > persisted seedConfig >
// OPENFACE_* environment variables, returning validated proxy/mirror/tracker configuration.
func resolveSeedNetworkConfig(cfg seedConfig, nf *networkFlags) (resolvedNetworkConfig, error) {
	merged := cfg
	merged.HFMirrors = append([]string(nil), cfg.HFMirrors...)
	merged.ExtraTrackers = append([]string(nil), cfg.ExtraTrackers...)
	merged.Trackers = append([]string(nil), cfg.Trackers...)

	var visited map[string]bool
	if nf != nil {
		visited = nf.visitedFlags()
		if err := applyNetworkFlagsToSeedConfig(&merged, nf, visited); err != nil {
			return resolvedNetworkConfig{}, err
		}
	}

	proxies := fastfetch.ResolveProxyConfigWithTracker(merged.ProxyURL, merged.CatalogProxyURL, merged.WebSeedProxyURL, merged.P2PProxyURL, merged.TrackerProxyURL)
	if err := proxies.Validate(); err != nil {
		return resolvedNetworkConfig{}, err
	}

	directPeers := merged.DirectPeerConns
	if !visited["proxy-peer-connections"] && !directPeers {
		envProxyPeers, envSet, bErr := parseOptionalBoolEnv("OPENFACE_PROXY_PEER_CONNECTIONS")
		if bErr != nil {
			return resolvedNetworkConfig{}, bErr
		}
		if envSet {
			directPeers = !envProxyPeers
		}
	}

	hfMirrors := merged.HFMirrors
	if len(hfMirrors) == 0 && !visited["hf-mirrors"] {
		var err error
		hfMirrors, err = fastfetch.ResolveHFMirrors("")
		if err != nil {
			return resolvedNetworkConfig{}, err
		}
	} else if len(hfMirrors) > 0 {
		var err error
		hfMirrors, err = fastfetch.ParseHFMirrors(strings.Join(hfMirrors, ","))
		if err != nil {
			return resolvedNetworkConfig{}, err
		}
	}

	trackers := merged.Trackers
	if len(trackers) == 0 && !visited["trackers"] {
		if env := strings.TrimSpace(os.Getenv("OPENFACE_TRACKERS")); env != "" {
			trackers = splitCSVNonEmpty(env)
		}
	}
	if len(trackers) > 0 {
		var err error
		trackers, err = p2p.ValidateTrackers(trackers, false)
		if err != nil {
			return resolvedNetworkConfig{}, err
		}
	}

	extraTrackers := append([]string(nil), merged.ExtraTrackers...)
	if len(extraTrackers) == 0 && !visited["extra-trackers"] && !visited["trackers-file"] {
		if env := strings.TrimSpace(os.Getenv("OPENFACE_EXTRA_TRACKERS")); env != "" {
			extraTrackers = append(extraTrackers, splitCSVNonEmpty(env)...)
		}
		if envFile := strings.TrimSpace(os.Getenv("OPENFACE_TRACKERS_FILE")); envFile != "" {
			ft, err := p2p.LoadTrackersFile(envFile)
			if err != nil {
				return resolvedNetworkConfig{}, err
			}
			extraTrackers = append(extraTrackers, ft...)
		}
	}
	if len(extraTrackers) > 0 {
		var err error
		extraTrackers, err = p2p.ValidateTrackers(extraTrackers, false)
		if err != nil {
			return resolvedNetworkConfig{}, err
		}
	}

	return resolvedNetworkConfig{
		HFMirrors:       hfMirrors,
		ExtraTrackers:   extraTrackers,
		Trackers:        trackers,
		Proxies:         proxies,
		DirectPeerConns: directPeers,
	}, nil
}

func seedCatalogHTTPClient(timeout time.Duration, apiBase string, cfg seedConfig) (*http.Client, error) {
	proxies := fastfetch.ResolveProxyConfigWithTracker(cfg.ProxyURL, cfg.CatalogProxyURL, cfg.WebSeedProxyURL, cfg.P2PProxyURL, cfg.TrackerProxyURL)
	if strings.TrimSpace(proxies.Catalog) == "" {
		return &http.Client{Timeout: timeout}, nil
	}
	if err := proxies.Validate(); err != nil {
		return nil, err
	}
	return resolvedNetworkConfig{Proxies: proxies}.catalogHTTPClient(timeout, apiBase)
}

func normalizeSeedRepoType(rt string) string {
	switch strings.ToLower(strings.TrimSpace(rt)) {
	case "dataset", "datasets":
		return "dataset"
	default:
		return "model"
	}
}

func normalizeSeedPinToken(raw string) string {
	s := strings.ToLower(strings.Trim(strings.TrimSpace(raw), "/"))
	switch {
	case strings.HasPrefix(s, "models/"):
		s = "model/" + strings.TrimPrefix(s, "models/")
	case strings.HasPrefix(s, "datasets/"):
		s = "dataset/" + strings.TrimPrefix(s, "datasets/")
	}
	return s
}

func isPinnedSeedRepo(pinned []string, repoType, repoID string) bool {
	if len(pinned) == 0 {
		return false
	}
	rid := strings.ToLower(strings.Trim(strings.TrimSpace(repoID), "/"))
	if rid == "" {
		return false
	}
	typed := normalizeSeedRepoType(repoType) + "/" + rid
	for _, raw := range pinned {
		tok := normalizeSeedPinToken(raw)
		if tok != "" && (tok == rid || tok == typed) {
			return true
		}
	}
	return false
}

func matchesSeedExcludePattern(repoType, repoID string, patterns []string) (string, bool) {
	if len(patterns) == 0 {
		return "", false
	}
	rid := strings.ToLower(strings.Trim(strings.TrimSpace(repoID), "/"))
	if rid == "" {
		return "", false
	}
	typed := normalizeSeedRepoType(repoType) + "/" + rid
	for _, raw := range patterns {
		pat := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "/"))
		if pat == "" {
			continue
		}
		if rid == pat || typed == pat {
			return pat, true
		}
		if strings.HasSuffix(pat, "/") {
			if strings.HasPrefix(rid, pat) || strings.HasPrefix(typed, pat) {
				return pat, true
			}
		}
		if !strings.Contains(pat, "/") && !strings.ContainsAny(pat, "*?[") {
			if strings.HasPrefix(rid, pat+"/") {
				return pat, true
			}
		}
		if ok, _ := path.Match(pat, rid); ok {
			return pat, true
		}
		if ok, _ := path.Match(pat, typed); ok {
			return pat, true
		}
	}
	return "", false
}

func seedPolicyMatchesRepo(cfg seedConfig, repoType, repoID string) (bool, string) {
	if isPinnedSeedRepo(cfg.PinnedRepos, repoType, repoID) {
		return true, ""
	}
	rt := normalizeSeedRepoType(repoType)
	if cfg.ModelsOnly && rt != "model" {
		return false, fmt.Sprintf("excluded by --models-only policy (type=%s)", rt)
	}
	if len(cfg.OnlyOrgs) > 0 {
		rid := strings.ToLower(strings.Trim(strings.TrimSpace(repoID), "/"))
		org := rid
		if idx := strings.IndexByte(rid, '/'); idx >= 0 {
			org = rid[:idx]
		}
		matchedOrg := false
		for _, raw := range cfg.OnlyOrgs {
			o := strings.ToLower(strings.Trim(strings.TrimSpace(raw), "/"))
			if o != "" && o == org {
				matchedOrg = true
				break
			}
		}
		if !matchedOrg {
			return false, fmt.Sprintf("excluded by --only-org policy (org=%s)", org)
		}
	}
	if pat, excluded := matchesSeedExcludePattern(repoType, repoID, cfg.ExcludePatterns); excluded {
		return false, fmt.Sprintf("excluded by --exclude policy (%s)", pat)
	}
	return true, ""
}

func seedPolicyCheckMinFreeDisk(cfg seedConfig, home string, diskAvailFn func(string) (int64, error)) (bool, int64, string) {
	if cfg.MinFreeDiskBytes <= 0 {
		return true, 0, ""
	}
	if diskAvailFn == nil {
		diskAvailFn = seeder.AvailableDiskBytes
	}
	probe := nearestExistingPath(home)
	freeBytes, err := diskAvailFn(probe)
	if err != nil {
		return true, 0, ""
	}
	if freeBytes < cfg.MinFreeDiskBytes {
		return false, freeBytes, fmt.Sprintf("free disk space %s is below --min-free-disk floor %s", formatSeedBytes(freeBytes), formatSeedBytes(cfg.MinFreeDiskBytes))
	}
	return true, freeBytes, ""
}

func seedPolicyAllowsEntry(cfg seedConfig, repoType, repoID, home string, diskAvailFn func(string) (int64, error)) (bool, string) {
	if ok, reason := seedPolicyMatchesRepo(cfg, repoType, repoID); !ok {
		return false, reason
	}
	if !isPinnedSeedRepo(cfg.PinnedRepos, repoType, repoID) {
		if ok, _, reason := seedPolicyCheckMinFreeDisk(cfg, home, diskAvailFn); !ok {
			return false, reason
		}
	}
	return true, ""
}

type skippedSeedPolicyEntry struct {
	Entry  seedRegistryEntry
	Reason string
}

// filterSeedRegistryEntriesByPolicy applies ModelsOnly, OnlyOrgs, ExcludePatterns,
// PinnedRepos (always allowed + prioritized first), and MinFreeDiskBytes (blocks non-pinned
// entries when available disk falls below floor).
func filterSeedRegistryEntriesByPolicy(cfg seedConfig, entries []seedRegistryEntry, home string, diskAvailFn func(string) (int64, error)) (allowed []seedRegistryEntry, skipped []skippedSeedPolicyEntry) {
	diskOK, _, diskReason := seedPolicyCheckMinFreeDisk(cfg, home, diskAvailFn)
	var pinnedEntries []seedRegistryEntry
	var regularEntries []seedRegistryEntry
	for _, it := range entries {
		pinned := isPinnedSeedRepo(cfg.PinnedRepos, it.RepoType, it.RepoID)
		if pinned {
			pinnedEntries = append(pinnedEntries, it)
			continue
		}
		if ok, reason := seedPolicyMatchesRepo(cfg, it.RepoType, it.RepoID); !ok {
			skipped = append(skipped, skippedSeedPolicyEntry{Entry: it, Reason: reason})
			continue
		}
		if !diskOK {
			skipped = append(skipped, skippedSeedPolicyEntry{Entry: it, Reason: diskReason})
			continue
		}
		regularEntries = append(regularEntries, it)
	}
	allowed = append(pinnedEntries, regularEntries...)
	return allowed, skipped
}

func removeAutostartService() {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return
	}
	switch runtime.GOOS {
	case "darwin":
		plistPath := filepath.Join(userHome, "Library", "LaunchAgents", "co.openface.seed.plist")
		if _, err := os.Stat(plistPath); err == nil {
			_ = exec.Command("launchctl", "unload", plistPath).Run()
			_ = os.Remove(plistPath)
		}
	case "linux":
		unitPath := filepath.Join(userHome, ".config", "systemd", "user", "openface-seed.service")
		if _, err := os.Stat(unitPath); err == nil {
			_ = exec.Command("systemctl", "--user", "disable", "--now", "openface-seed.service").Run()
			_ = os.Remove(unitPath)
		}
	case "windows":
		appData := strings.TrimSpace(os.Getenv("APPDATA"))
		if appData == "" {
			appData = filepath.Join(userHome, "AppData", "Roaming")
		}
		startupDir := filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup")
		_ = os.Remove(filepath.Join(startupDir, "openface-seed.vbs"))
		_ = os.Remove(filepath.Join(startupDir, "openface-seed.cmd"))
	}
}
