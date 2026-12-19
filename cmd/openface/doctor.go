package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/hfclient"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/seeder"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

type doctorCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // "ok", "warn", "fail", "skip"
	Summary string `json:"summary"`
	Detail  string `json:"detail,omitempty"`
}

type doctorReport struct {
	Version  string        `json:"version"`
	Platform string        `json:"platform"`
	Passed   bool          `json:"passed"`
	Checks   []doctorCheck `json:"checks"`
}

type doctorOptions struct {
	APIURL                    string
	SeedHome                  string
	HFCacheDir                string
	TrustedWitnesses          string
	Timeout                   time.Duration
	Offline                   bool
	HTTPClient                *http.Client
	LinkProbeBaseDir          string
	NATProbeFn                func(ctx context.Context, listenPort int, upnpEnabled bool) p2p.NATStatus
	Network                   resolvedNetworkConfig
	HFMirrors                 []string
	Trackers                  []string
	TrackerProbeFn            func(ctx context.Context, rawURL string, timeout time.Duration, proxyURL string) p2p.TrackerProbeResult
	DHTProbeFn                func(ctx context.Context, timeout time.Duration) (reachable int, total int, detail string, err error)
	ProxyDialFn               func(ctx context.Context, addr string) error
	TorDetectFn               func(ctx context.Context) string
	SkipExtendedNetworkProbes bool
}

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	var apiURL string
	fs.StringVar(&apiURL, "api", "https://openface.co", "OpenFace catalog API URL")
	fs.StringVar(&apiURL, "catalog", "https://openface.co", "Alias for --api")
	seedHome := fs.String("home", defaultSeedHome(), "State directory for `openface seed` background daemon")
	var cacheDir string
	fs.StringVar(&cacheDir, "cache-dir", hfclient.DefaultHFCacheDir(), "Hugging Face hub cache directory to inspect")
	fs.StringVar(&cacheDir, "dir", hfclient.DefaultHFCacheDir(), "Alias for --cache-dir")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex)")
	timeout := fs.Duration("timeout", 8*time.Second, "Timeout for gateway/mirror reachability check")
	offline := fs.Bool("offline", false, "Skip live network reachability probes")
	asJSON := fs.Bool("json", false, "Output doctor report as JSON")
	nf := bindNetworkFlags(fs)
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	netCfg, netErr := nf.resolveNetworkConfig()
	if netErr != nil {
		return netErr
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	rep := runDoctorChecks(ctx, doctorOptions{
		APIURL:           apiURL,
		SeedHome:         *seedHome,
		HFCacheDir:       cacheDir,
		TrustedWitnesses: *trustedWitnesses,
		Timeout:          *timeout,
		Offline:          *offline,
		Network:          netCfg,
		HFMirrors:        netCfg.HFMirrors,
	})

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return err
		}
	} else {
		fmt.Print(renderDoctorReport(rep))
	}
	if !rep.Passed {
		return fmt.Errorf("doctor found failing check(s)")
	}
	return nil
}

func runDoctorChecks(ctx context.Context, opts doctorOptions) doctorReport {
	if opts.Timeout <= 0 {
		opts.Timeout = 8 * time.Second
	}
	if strings.TrimSpace(opts.APIURL) == "" {
		opts.APIURL = "https://openface.co"
	}
	if strings.TrimSpace(opts.SeedHome) == "" {
		opts.SeedHome = defaultSeedHome()
	}

	rep := doctorReport{
		Version:  version,
		Platform: runtime.GOOS + "/" + runtime.GOARCH,
		Passed:   true,
	}

	checks := []doctorCheck{
		doctorCheckGateway(ctx, opts),
		doctorCheckWitnessPinning(opts),
		doctorCheckProxy(ctx, opts),
		doctorCheckHFMirrors(ctx, opts),
		doctorCheckTrackers(ctx, opts),
		doctorCheckDHT(ctx, opts),
		doctorCheckHFCacheAndDisk(opts.HFCacheDir),
		doctorCheckDiskSpace(opts.SeedHome),
		doctorCheckSeedDaemon(opts.SeedHome),
		doctorCheckNATReachability(ctx, opts),
		doctorCheckOllama(),
		doctorCheckLinks(opts.LinkProbeBaseDir),
	}
	for _, c := range checks {
		if c.Status == "fail" {
			rep.Passed = false
		}
	}
	rep.Checks = checks
	return rep
}

func doctorCheckGateway(ctx context.Context, opts doctorOptions) doctorCheck {
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIURL), "/")
	if opts.Offline {
		return doctorCheck{
			Name:    "gateway",
			Status:  "skip",
			Summary: fmt.Sprintf("skipped (--offline; configured %s)", apiBase),
		}
	}
	candidates := mirror.BuildCandidateList(apiBase, nil)
	client := opts.HTTPClient
	if client == nil {
		var cErr error
		client, cErr = opts.Network.catalogHTTPClient(opts.Timeout, apiBase)
		if cErr != nil {
			return doctorCheck{
				Name:    "gateway",
				Status:  "fail",
				Summary: "invalid catalog proxy configuration",
				Detail:  cErr.Error(),
			}
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	t0 := time.Now()
	resp, winner, err := mirror.GetWithFailover(probeCtx, client, candidates, "/healthz")
	if err == nil && resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		resp, winner, err = mirror.GetWithFailover(probeCtx, client, candidates, "/api/v1/stats")
	}
	elapsed := time.Since(t0).Round(time.Millisecond)
	if err != nil {
		return doctorCheck{
			Name:    "gateway",
			Status:  "fail",
			Summary: fmt.Sprintf("unreachable (%d candidate(s))", len(candidates)),
			Detail:  fmt.Sprintf("%v — use `openface resolve --dht <repo>` or `openface pull --dht <repo>` for serverless Mainline DHT fallback", fastfetch.RedactURLError(err)),
		}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		detail := fmt.Sprintf("%d mirror candidate(s) configured", len(candidates))
		if winner != "" && winner != apiBase {
			detail = fmt.Sprintf("failover active (primary %s -> mirror %s)", apiBase, winner)
		}
		return doctorCheck{
			Name:    "gateway",
			Status:  "ok",
			Summary: fmt.Sprintf("reachable via %s (HTTP %d in %s)", winner, resp.StatusCode, elapsed),
			Detail:  detail,
		}
	}
	return doctorCheck{
		Name:    "gateway",
		Status:  "fail",
		Summary: fmt.Sprintf("gateway %s returned HTTP %d in %s", winner, resp.StatusCode, elapsed),
	}
}

func doctorCheckWitnessPinning(opts doctorOptions) doctorCheck {
	csv := strings.TrimSpace(opts.TrustedWitnesses)
	if csv != "" {
		keys, err := manifest.ParseTrustedWitnessKeysStrict(csv)
		if err != nil {
			return doctorCheck{
				Name:    "witness_pinning",
				Status:  "fail",
				Summary: "invalid trusted witness key configuration",
				Detail:  err.Error(),
			}
		}
		return doctorCheck{
			Name:    "witness_pinning",
			Status:  "ok",
			Summary: fmt.Sprintf("custom witness pins active (%d valid Ed25519 key(s))", len(keys)),
		}
	}
	effective, err := manifest.ListEffectiveWitnesses("")
	if err != nil {
		return doctorCheck{
			Name:    "witness_pinning",
			Status:  "fail",
			Summary: "failed to load user witness trust store",
			Detail:  err.Error(),
		}
	}
	builtInCount := 0
	userCount := 0
	for _, w := range effective {
		if w.BuiltIn {
			builtInCount++
		} else {
			userCount++
		}
	}
	official := manifest.IsOfficialGatewayURL(opts.APIURL)
	if official {
		if userCount > 0 {
			return doctorCheck{
				Name:    "witness_pinning",
				Status:  "ok",
				Summary: fmt.Sprintf("built-in + user witness pins active (%d Ed25519 keys: %d built-in, %d user-added)", len(effective), builtInCount, userCount),
			}
		}
		return doctorCheck{
			Name:    "witness_pinning",
			Status:  "ok",
			Summary: fmt.Sprintf("built-in OpenFace witness pins active (%d Ed25519 keys)", builtInCount),
		}
	}
	if userCount > 0 {
		return doctorCheck{
			Name:    "witness_pinning",
			Status:  "ok",
			Summary: fmt.Sprintf("custom gateway %s using %d effective witness pins (%d built-in, %d user-added)", opts.APIURL, len(effective), builtInCount, userCount),
		}
	}
	return doctorCheck{
		Name:    "witness_pinning",
		Status:  "warn",
		Summary: fmt.Sprintf("custom gateway %s using built-in OpenFace witness pins (%d keys)", opts.APIURL, builtInCount),
		Detail:  "for self-hosted witnesses run `openface trust add <key>` or set --trusted-witnesses / OPENFACE_TRUSTED_WITNESSES",
	}
}

func doctorCheckHFCacheAndDisk(cacheDir string) doctorCheck {
	dir := strings.TrimSpace(cacheDir)
	if dir == "" {
		return doctorCheck{
			Name:    "hf_cache_disk",
			Status:  "warn",
			Summary: "could not determine default HF cache directory",
		}
	}
	cachedRepos := 0
	exists := false
	if entries, err := os.ReadDir(dir); err == nil {
		exists = true
		for _, de := range entries {
			if de.IsDir() && (strings.HasPrefix(de.Name(), "models--") || strings.HasPrefix(de.Name(), "datasets--")) {
				cachedRepos++
			}
		}
	}
	// Walk upward to nearest existing parent so AvailableDiskBytes works even before ~/.cache/huggingface/hub is created.
	probePath := nearestExistingPath(dir)
	freeB, err := seeder.AvailableDiskBytes(probePath)
	if err != nil {
		status := "ok"
		if !exists {
			status = "warn"
		}
		return doctorCheck{
			Name:    "hf_cache_disk",
			Status:  status,
			Summary: fmt.Sprintf("%s (%d cached repo(s); free space unavailable)", dir, cachedRepos),
			Detail:  err.Error(),
		}
	}
	const warnFreeBytes = int64(10_000_000_000) // 10 GB
	status := "ok"
	detail := ""
	if freeB < warnFreeBytes {
		status = "warn"
		detail = "less than 10 GB free — large models may not fit; consider `openface dedupe --apply` or setting HF_HUB_CACHE to a larger drive"
	}
	stateNote := fmt.Sprintf("%d cached repo(s)", cachedRepos)
	if !exists {
		stateNote = "not yet created"
	}
	return doctorCheck{
		Name:    "hf_cache_disk",
		Status:  status,
		Summary: fmt.Sprintf("%s (%s, %s free)", dir, stateNote, formatSeedBytes(freeB)),
		Detail:  detail,
	}
}

func doctorCheckSeedDaemon(home string) doctorCheck {
	cfg := loadSeedConfig(home)
	pid, running := isSeedDaemonRunning(home)
	reg := loadSeedRegistry(home)
	missingCount := 0
	for _, it := range reg {
		if len(it.FileMap) > 0 {
			anyAlive := false
			for _, p := range it.FileMap {
				if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
					anyAlive = true
					break
				}
			}
			if !anyAlive {
				missingCount++
			}
		} else if it.SourceDir != "" {
			if _, err := os.Stat(it.SourceDir); err != nil {
				missingCount++
			}
		}
	}
	if running {
		if missingCount > 0 {
			return doctorCheck{
				Name:    "seed_daemon",
				Status:  "warn",
				Summary: fmt.Sprintf("running (pid=%d, %d repo(s), %d missing on disk)", pid, len(reg), missingCount),
				Detail:  "stale entries will auto-prune on next reload cycle",
			}
		}
		return doctorCheck{
			Name:    "seed_daemon",
			Status:  "ok",
			Summary: fmt.Sprintf("running (pid=%d, %d registered repo(s))", pid, len(reg)),
		}
	}
	if cfg.Enabled && len(reg) > 0 {
		return doctorCheck{
			Name:    "seed_daemon",
			Status:  "warn",
			Summary: fmt.Sprintf("stopped (auto-seed enabled with %d registered repo(s))", len(reg)),
			Detail:  "run `openface seed on` to restart background seeding",
		}
	}
	return doctorCheck{
		Name:    "seed_daemon",
		Status:  "ok",
		Summary: fmt.Sprintf("stopped (%d registered repo(s); start anytime with `openface seed on`)", len(reg)),
	}
}

func nearestExistingPath(p string) string {
	probePath := strings.TrimSpace(p)
	if probePath == "" {
		return "."
	}
	for {
		if _, err := os.Stat(probePath); err == nil {
			return probePath
		}
		parent := filepath.Dir(probePath)
		if parent == probePath {
			return probePath
		}
		probePath = parent
	}
}

func doctorCheckDiskSpace(seedHome string) doctorCheck {
	cfg := loadSeedConfig(seedHome)
	minFloor := cfg.MinFreeDiskBytes
	if minFloor <= 0 {
		minFloor = seeder.DefaultMinFreeDiskBytes
	}
	probe := nearestExistingPath(seedHome)
	freeBytes, err := seeder.AvailableDiskBytes(probe)
	if err != nil {
		return doctorCheck{
			Name:    "disk_space",
			Status:  "warn",
			Summary: fmt.Sprintf("could not inspect free disk space at %s", probe),
			Detail:  err.Error(),
		}
	}
	if freeBytes < minFloor {
		return doctorCheck{
			Name:    "disk_space",
			Status:  "warn",
			Summary: fmt.Sprintf("%s free on %s (below safety floor %s)", formatSeedBytes(freeBytes), probe, formatSeedBytes(minFloor)),
			Detail:  "free up disk space or adjust with `openface seed on --min-free-disk <size>`",
		}
	}
	return doctorCheck{
		Name:    "disk_space",
		Status:  "ok",
		Summary: fmt.Sprintf("%s free on %s (safety floor %s)", formatSeedBytes(freeBytes), probe, formatSeedBytes(minFloor)),
	}
}

func isExplicitSOCKS5P2PProxy(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(s, "socks5://") || strings.HasPrefix(s, "socks5h://")
}

func doctorCheckNATReachability(ctx context.Context, opts doctorOptions) doctorCheck {
	if opts.Offline {
		return doctorCheck{
			Name:    "nat_reachability",
			Status:  "skip",
			Summary: "skipped (--offline)",
		}
	}
	if isExplicitSOCKS5P2PProxy(opts.Network.Proxies.P2P) {
		return doctorCheck{
			Name:    "nat_reachability",
			Status:  "skip",
			Summary: fmt.Sprintf("skipped (direct NAT/UPnP probe disabled under SOCKS5 P2P proxy %s)", fastfetch.RedactProxyURL(opts.Network.Proxies.P2P)),
			Detail:  "direct clearnet UDP/UPnP probes are skipped to prevent proxy bypass leaks",
		}
	}
	cfg := loadSeedConfig(opts.SeedHome)
	port := cfg.ListenPort
	if port <= 0 {
		port = defaultSeedListenPort
	}
	probeFn := opts.NATProbeFn
	if probeFn == nil {
		probeFn = p2p.ProbePortNAT
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	st := probeFn(probeCtx, port, !cfg.DisableUPnP)

	if st.ExternalReachable == p2p.NATReachableOpen || st.UPnPMapped {
		summary := fmt.Sprintf("Open (UPnP) on port %d", port)
		if !st.UPnPEnabled {
			summary = fmt.Sprintf("Open on port %d", port)
		}
		detail := st.Detail
		if st.ExternalIP != "" {
			if detail != "" {
				detail += " · "
			}
			detail += "external IP " + st.ExternalIP
		}
		if st.IPv6Available {
			if detail != "" {
				detail += " · "
			}
			detail += "IPv6 available"
		}
		return doctorCheck{
			Name:    "nat_reachability",
			Status:  "ok",
			Summary: summary,
			Detail:  detail,
		}
	}

	if st.UPnPEnabled && st.ExternalIP != "" && st.ExternalReachable != p2p.NATReachableFirewalled &&
		strings.Contains(strings.ToLower(st.Detail), "upnp gateway") {
		return doctorCheck{
			Name:    "nat_reachability",
			Status:  "ok",
			Summary: fmt.Sprintf("Open (UPnP) on port %d", port),
			Detail:  fmt.Sprintf("%s (external IP %s)", st.Detail, st.ExternalIP),
		}
	}

	detail := st.Detail
	if st.IPv6Available && !strings.Contains(strings.ToLower(detail), "ipv6") {
		if detail != "" {
			detail += " · "
		}
		detail += "IPv6 global unicast available"
	}
	return doctorCheck{
		Name:    "nat_reachability",
		Status:  "warn",
		Summary: fmt.Sprintf("Firewalled/NAT — forward TCP/UDP %d for 3-5x uploads", port),
		Detail:  detail,
	}
}

func doctorCheckOllama() doctorCheck {
	path, err := exec.LookPath("ollama")
	if err != nil {
		return doctorCheck{
			Name:    "ollama",
			Status:  "warn",
			Summary: "ollama CLI not found in PATH (optional)",
			Detail:  "only needed for `openface pull --ollama`; install from https://ollama.com",
		}
	}
	return doctorCheck{
		Name:    "ollama",
		Status:  "ok",
		Summary: fmt.Sprintf("available (%s)", path),
	}
}

func doctorCheckLinks(baseDir string) doctorCheck {
	if strings.TrimSpace(baseDir) == "" {
		baseDir = defaultOpenFaceHome()
		if err := os.MkdirAll(baseDir, 0o755); err != nil {
			baseDir = os.TempDir()
		}
	}
	probeDir, err := os.MkdirTemp(baseDir, ".openface-doctor-*")
	if err != nil {
		return doctorCheck{
			Name:    "links",
			Status:  "warn",
			Summary: fmt.Sprintf("could not create probe directory in %s", baseDir),
			Detail:  err.Error(),
		}
	}
	defer os.RemoveAll(probeDir)

	src := filepath.Join(probeDir, "src.bin")
	if err := os.WriteFile(src, []byte("probe"), 0o600); err != nil {
		return doctorCheck{
			Name:    "links",
			Status:  "fail",
			Summary: "probe write failed",
			Detail:  err.Error(),
		}
	}
	symErr := os.Symlink(src, filepath.Join(probeDir, "sym.bin"))
	hardErr := os.Link(src, filepath.Join(probeDir, "hard.bin"))

	switch {
	case symErr == nil && hardErr == nil:
		return doctorCheck{
			Name:    "links",
			Status:  "ok",
			Summary: "symlinks and hardlinks both supported (zero-copy seeding & dedupe ready)",
		}
	case symErr != nil && hardErr == nil:
		hint := fmt.Sprintf("symlink failed (%v); zero-copy hardlinks work on same volume", symErr)
		if runtime.GOOS == "windows" {
			hint += " — enable Windows Developer Mode for cross-volume symlinks"
		}
		return doctorCheck{
			Name:    "links",
			Status:  "warn",
			Summary: "hardlinks supported, symlinks unavailable",
			Detail:  hint,
		}
	case symErr == nil && hardErr != nil:
		return doctorCheck{
			Name:    "links",
			Status:  "warn",
			Summary: "symlinks supported, hardlinks unavailable",
			Detail:  fmt.Sprintf("hardlink failed (%v); `openface dedupe --apply` requires a hardlink-capable filesystem", hardErr),
		}
	default:
		return doctorCheck{
			Name:    "links",
			Status:  "fail",
			Summary: "neither symlinks nor hardlinks supported",
			Detail:  fmt.Sprintf("symlink: %v; hardlink: %v", symErr, hardErr),
		}
	}
}

func proxyEndpointAddress(raw string) (addr string, redacted string, err error) {
	u, err := fastfetch.ValidateProxyURL(raw)
	if err != nil {
		return "", fastfetch.RedactProxyURL(raw), err
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "http":
			port = "80"
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		}
	}
	return net.JoinHostPort(host, port), fastfetch.RedactProxyURL(raw), nil
}

func doctorCheckProxy(ctx context.Context, opts doctorOptions) doctorCheck {
	proxies := opts.Network.Proxies
	if err := proxies.Validate(); err != nil {
		return doctorCheck{
			Name:    "proxy",
			Status:  "fail",
			Summary: "invalid proxy configuration",
			Detail:  err.Error(),
		}
	}

	redactedSummary := formatRedactedProxyConfig(proxies)
	if opts.Offline || opts.SkipExtendedNetworkProbes {
		if redactedSummary == "" {
			return doctorCheck{
				Name:    "proxy",
				Status:  "skip",
				Summary: "skipped (--offline; no explicit proxy configured)",
			}
		}
		return doctorCheck{
			Name:    "proxy",
			Status:  "skip",
			Summary: fmt.Sprintf("configured %s (dial skipped under --offline)", redactedSummary),
		}
	}

	type uniqueProxy struct {
		raw      string
		addr     string
		redacted string
	}
	var targets []uniqueProxy
	seen := make(map[string]struct{})
	for _, raw := range []string{proxies.Global, proxies.Catalog, proxies.WebSeed, proxies.P2P} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		addr, red, err := proxyEndpointAddress(raw)
		if err != nil {
			return doctorCheck{
				Name:    "proxy",
				Status:  "fail",
				Summary: "invalid proxy configuration",
				Detail:  err.Error(),
			}
		}
		if _, dup := seen[addr]; dup {
			continue
		}
		seen[addr] = struct{}{}
		targets = append(targets, uniqueProxy{raw: raw, addr: addr, redacted: red})
	}

	dialTimeout := opts.Timeout
	if dialTimeout <= 0 || dialTimeout > 3*time.Second {
		dialTimeout = 3 * time.Second
	}
	dialFn := opts.ProxyDialFn
	if dialFn == nil {
		dialFn = func(dctx context.Context, addr string) error {
			d := net.Dialer{Timeout: dialTimeout}
			conn, err := d.DialContext(dctx, "tcp", addr)
			if err != nil {
				return err
			}
			_ = conn.Close()
			return nil
		}
	}

	var torProxy string
	if opts.TorDetectFn != nil {
		torProxy = strings.TrimSpace(opts.TorDetectFn(ctx))
	} else if opts.HTTPClient == nil && opts.ProxyDialFn == nil && opts.TrackerProbeFn == nil && opts.DHTProbeFn == nil {
		torProxy = strings.TrimSpace(fastfetch.DetectLocalTorProxy(ctx))
	}

	if len(targets) == 0 {
		if torProxy != "" {
			return doctorCheck{
				Name:    "proxy",
				Status:  "ok",
				Summary: fmt.Sprintf("direct (local Tor SOCKS5 detected at %s)", fastfetch.RedactProxyURL(torProxy)),
				Detail:  fmt.Sprintf("route through Tor with --proxy %s or OPENFACE_PROXY=%s", fastfetch.RedactProxyURL(torProxy), fastfetch.RedactProxyURL(torProxy)),
			}
		}
		return doctorCheck{
			Name:    "proxy",
			Status:  "ok",
			Summary: "direct (no explicit proxy configured; HTTP_PROXY/HTTPS_PROXY honored)",
		}
	}

	var failedDetails []string
	var okDetails []string
	for _, tgt := range targets {
		dctx, cancel := context.WithTimeout(ctx, dialTimeout)
		t0 := time.Now()
		err := dialFn(dctx, tgt.addr)
		cancel()
		elapsed := time.Since(t0).Round(time.Millisecond)
		if err != nil {
			failedDetails = append(failedDetails, fmt.Sprintf("%s unreachable (%s)", tgt.redacted, fastfetch.RedactURLError(err)))
		} else {
			okDetails = append(okDetails, fmt.Sprintf("%s reachable in %s", tgt.redacted, elapsed))
		}
	}

	if len(failedDetails) > 0 {
		allDetails := append(failedDetails, okDetails...)
		if torProxy != "" {
			allDetails = append(allDetails, fmt.Sprintf("local Tor SOCKS5 detected at %s", fastfetch.RedactProxyURL(torProxy)))
		}
		return doctorCheck{
			Name:    "proxy",
			Status:  "fail",
			Summary: fmt.Sprintf("proxy endpoint unreachable (%d/%d ok: %s)", len(okDetails), len(targets), redactedSummary),
			Detail:  strings.Join(allDetails, "; "),
		}
	}

	detail := strings.Join(okDetails, "; ")
	if torProxy != "" {
		detail += fmt.Sprintf("; local Tor SOCKS5 also detected at %s", fastfetch.RedactProxyURL(torProxy))
	}
	return doctorCheck{
		Name:    "proxy",
		Status:  "ok",
		Summary: fmt.Sprintf("reachable (%s)", redactedSummary),
		Detail:  detail,
	}
}

func doctorCheckHFMirrors(ctx context.Context, opts doctorOptions) doctorCheck {
	if opts.Offline || opts.SkipExtendedNetworkProbes {
		return doctorCheck{
			Name:    "hf_mirrors",
			Status:  "skip",
			Summary: "skipped (--offline)",
		}
	}

	var mirrors []string
	seenMirror := make(map[string]struct{})
	for _, list := range [][]string{opts.HFMirrors, opts.Network.HFMirrors} {
		for _, raw := range list {
			trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
			if trimmed == "" {
				continue
			}
			if _, dup := seenMirror[trimmed]; dup {
				continue
			}
			seenMirror[trimmed] = struct{}{}
			mirrors = append(mirrors, trimmed)
		}
	}

	probeTimeout := opts.Timeout
	if probeTimeout <= 0 || probeTimeout > 5*time.Second {
		probeTimeout = 5 * time.Second
	}

	client := opts.HTTPClient
	var ownedTransport *http.Transport
	if client == nil {
		var err error
		client, err = fastfetch.NewSafeHTTPClientWithProxy(probeTimeout, false, opts.Network.Proxies.WebSeed)
		if err != nil {
			return doctorCheck{
				Name:    "hf_mirrors",
				Status:  "fail",
				Summary: "invalid WebSeed proxy configuration",
				Detail:  err.Error(),
			}
		}
		if tr, ok := client.Transport.(*http.Transport); ok {
			ownedTransport = tr
		}
	}
	if ownedTransport != nil {
		defer ownedTransport.CloseIdleConnections()
	}

	type endpointProbe struct {
		url       string
		reachable bool
		status    int
		latency   time.Duration
		errText   string
	}

	probeEndpoint := func(target string) endpointProbe {
		pctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		t0 := time.Now()
		doReq := func(method string) (int, error) {
			req, err := http.NewRequestWithContext(pctx, method, target, nil)
			if err != nil {
				return 0, err
			}
			req.Header.Set("User-Agent", "openface-doctor/"+version)
			resp, err := client.Do(req)
			if err != nil {
				return 0, err
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			return resp.StatusCode, nil
		}
		code, err := doReq(http.MethodHead)
		if err == nil && (code == http.StatusMethodNotAllowed || code == http.StatusNotImplemented) {
			code, err = doReq(http.MethodGet)
		}
		lat := time.Since(t0).Round(time.Millisecond)
		if err != nil {
			return endpointProbe{url: target, latency: lat, errText: fastfetch.RedactURLError(err).Error()}
		}
		ok := code >= 200 && code < 400
		errText := ""
		if !ok {
			errText = fmt.Sprintf("HTTP %d", code)
		}
		return endpointProbe{url: target, reachable: ok, status: code, latency: lat, errText: errText}
	}

	targets := make([]string, 0, 1+len(mirrors))
	targets = append(targets, hfclient.DefaultHFBaseURL)
	targets = append(targets, mirrors...)

	results := make([]endpointProbe, len(targets))
	var wg sync.WaitGroup
	wg.Add(len(targets))
	for i, tgt := range targets {
		go func(idx int, u string) {
			defer wg.Done()
			results[idx] = probeEndpoint(u)
		}(i, tgt)
	}
	wg.Wait()

	primary := results[0]
	mirrorResults := results[1:]
	mirrorOK := 0
	for _, mr := range mirrorResults {
		if mr.reachable {
			mirrorOK++
		}
	}

	var details []string
	for _, r := range results {
		if r.reachable {
			details = append(details, fmt.Sprintf("%s (HTTP %d in %s)", r.url, r.status, r.latency))
		} else {
			details = append(details, fmt.Sprintf("%s (unreachable: %s)", r.url, r.errText))
		}
	}

	switch {
	case primary.reachable && len(mirrorResults) == 0:
		return doctorCheck{
			Name:    "hf_mirrors",
			Status:  "ok",
			Summary: fmt.Sprintf("%s reachable (HTTP %d in %s)", primary.url, primary.status, primary.latency),
		}
	case primary.reachable && mirrorOK == len(mirrorResults):
		return doctorCheck{
			Name:    "hf_mirrors",
			Status:  "ok",
			Summary: fmt.Sprintf("huggingface.co and %d/%d HF mirror(s) reachable", mirrorOK, len(mirrorResults)),
			Detail:  strings.Join(details, "; "),
		}
	case primary.reachable && mirrorOK < len(mirrorResults):
		return doctorCheck{
			Name:    "hf_mirrors",
			Status:  "warn",
			Summary: fmt.Sprintf("huggingface.co reachable; %d/%d configured HF mirror(s) reachable", mirrorOK, len(mirrorResults)),
			Detail:  strings.Join(details, "; "),
		}
	case !primary.reachable && mirrorOK > 0:
		return doctorCheck{
			Name:    "hf_mirrors",
			Status:  "warn",
			Summary: fmt.Sprintf("huggingface.co unreachable, but %d/%d HF mirror(s) reachable (fallback ready)", mirrorOK, len(mirrorResults)),
			Detail:  strings.Join(details, "; "),
		}
	case !primary.reachable && len(mirrorResults) > 0:
		return doctorCheck{
			Name:    "hf_mirrors",
			Status:  "warn",
			Summary: fmt.Sprintf("huggingface.co and all %d configured HF mirror(s) unreachable", len(mirrorResults)),
			Detail:  strings.Join(details, "; ") + " — try --webseed-proxy or --p2p",
		}
	default:
		return doctorCheck{
			Name:    "hf_mirrors",
			Status:  "warn",
			Summary: fmt.Sprintf("huggingface.co unreachable (%s; no --hf-mirrors configured)", primary.errText),
			Detail:  "configure --hf-mirrors https://hf-mirror.com (or OPENFACE_HF_MIRRORS), --webseed-proxy, or use --p2p",
		}
	}
}

func doctorCheckTrackers(ctx context.Context, opts doctorOptions) doctorCheck {
	if opts.Offline || opts.SkipExtendedNetworkProbes {
		return doctorCheck{
			Name:    "trackers",
			Status:  "skip",
			Summary: "skipped (--offline)",
		}
	}

	var trackers []string
	if len(opts.Trackers) > 0 {
		trackers = append([]string(nil), opts.Trackers...)
	} else if len(opts.Network.Trackers) > 0 || len(opts.Network.ExtraTrackers) > 0 {
		trackers = opts.Network.effectiveTrackers()
	} else {
		trackers = append([]string(nil), torrentpack.DefaultTrackers...)
	}

	if len(trackers) == 0 {
		return doctorCheck{
			Name:    "trackers",
			Status:  "warn",
			Summary: "no trackers configured",
		}
	}

	var skippedUDP []string
	if isExplicitSOCKS5P2PProxy(opts.Network.Proxies.P2P) {
		var nonUDP []string
		for _, tr := range trackers {
			u, perr := url.Parse(strings.TrimSpace(tr))
			if perr != nil || strings.EqualFold(u.Scheme, "udp") {
				skippedUDP = append(skippedUDP, tr)
				continue
			}
			nonUDP = append(nonUDP, tr)
		}
		trackers = nonUDP
		if len(trackers) == 0 {
			return doctorCheck{
				Name:    "trackers",
				Status:  "skip",
				Summary: fmt.Sprintf("skipped (%d direct UDP tracker(s) disabled under SOCKS5 P2P proxy %s)", len(skippedUDP), fastfetch.RedactProxyURL(opts.Network.Proxies.P2P)),
				Detail:  "direct clearnet UDP/DNS tracker probes are skipped to prevent proxy bypass leaks; configure HTTPS trackers via --extra-trackers or --trackers-file",
			}
		}
	}

	// Keep existing mocked-HTTP unit tests fast and deterministic without hitting real internet trackers.
	if opts.TrackerProbeFn == nil && opts.HTTPClient != nil && len(opts.Trackers) == 0 && len(opts.Network.Trackers) == 0 && len(opts.Network.ExtraTrackers) == 0 {
		return doctorCheck{
			Name:    "trackers",
			Status:  "skip",
			Summary: "skipped (custom HTTPClient without tracker probe hook)",
		}
	}

	probeTimeout := opts.Timeout
	if probeTimeout <= 0 || probeTimeout > 4*time.Second {
		probeTimeout = 4 * time.Second
	}
	probeFn := opts.TrackerProbeFn
	if probeFn == nil {
		probeFn = p2p.ProbeTracker
	}

	results := make([]p2p.TrackerProbeResult, len(trackers))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	wg.Add(len(trackers))
	for i, tr := range trackers {
		go func(idx int, rawURL string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[idx] = probeFn(ctx, rawURL, probeTimeout, opts.Network.Proxies.P2P)
		}(i, tr)
	}
	wg.Wait()

	reachable := 0
	var details []string
	for _, r := range results {
		label := r.URL
		if u, err := url.Parse(r.URL); err == nil && u.Host != "" {
			label = strings.ToLower(u.Scheme) + "://" + u.Host
		}
		if r.Reachable {
			reachable++
			lat := r.Latency.Round(time.Millisecond)
			if lat == 0 && r.LatencyMs > 0 {
				lat = time.Duration(r.LatencyMs) * time.Millisecond
			}
			details = append(details, fmt.Sprintf("%s (ok %s)", label, lat))
		} else {
			errMsg := strings.TrimSpace(r.Error)
			if errMsg == "" {
				errMsg = r.Status
			}
			details = append(details, fmt.Sprintf("%s (fail: %s)", label, errMsg))
		}
	}
	for _, tr := range skippedUDP {
		label := tr
		if u, err := url.Parse(tr); err == nil && u.Host != "" {
			label = strings.ToLower(u.Scheme) + "://" + u.Host
		}
		details = append(details, fmt.Sprintf("%s (skipped: direct UDP disabled under SOCKS5 P2P proxy)", label))
	}

	skipSuffix := ""
	if len(skippedUDP) > 0 {
		skipSuffix = fmt.Sprintf(" (%d direct UDP skipped)", len(skippedUDP))
	}
	if reachable > 0 {
		return doctorCheck{
			Name:    "trackers",
			Status:  "ok",
			Summary: fmt.Sprintf("%d/%d BitTorrent tracker(s) reachable%s", reachable, len(trackers), skipSuffix),
			Detail:  strings.Join(details, "; "),
		}
	}
	return doctorCheck{
		Name:    "trackers",
		Status:  "warn",
		Summary: fmt.Sprintf("0/%d BitTorrent tracker(s) reachable%s", len(trackers), skipSuffix),
		Detail:  strings.Join(details, "; ") + " — add HTTPS trackers via --extra-trackers / --trackers-file or route via --p2p-proxy",
	}
}

var defaultDHTBootstrapRouters = []string{
	"router.bittorrent.com:6881",
	"router.utorrent.com:6881",
	"dht.transmissionbt.com:6881",
}

func probeMainlineDHTBootstrap(ctx context.Context, timeout time.Duration) (reachable int, total int, detail string, err error) {
	if timeout <= 0 || timeout > 3*time.Second {
		timeout = 3 * time.Second
	}
	routers := defaultDHTBootstrapRouters
	total = len(routers)

	var nodeID [20]byte
	_, _ = rand.Read(nodeID[:])
	// Standard BEP-5 KRPC ping query: d1:ad2:id20:<id>e1:q4:ping1:t2:of1:y1:qe
	var pingBuf bytes.Buffer
	pingBuf.WriteString("d1:ad2:id20:")
	pingBuf.Write(nodeID[:])
	pingBuf.WriteString("e1:q4:ping1:t2:of1:y1:qe")
	pingPayload := pingBuf.Bytes()

	type routerResult struct {
		addr    string
		ok      bool
		latency time.Duration
		errMsg  string
	}
	results := make([]routerResult, len(routers))
	var wg sync.WaitGroup
	wg.Add(len(routers))
	for i, router := range routers {
		go func(idx int, addr string) {
			defer wg.Done()
			pctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			t0 := time.Now()
			d := net.Dialer{Timeout: timeout}
			conn, derr := d.DialContext(pctx, "udp", addr)
			if derr != nil {
				results[idx] = routerResult{addr: addr, errMsg: derr.Error()}
				return
			}
			defer conn.Close()
			deadline := time.Now().Add(timeout)
			if dl, ok := pctx.Deadline(); ok && dl.Before(deadline) {
				deadline = dl
			}
			_ = conn.SetDeadline(deadline)
			if _, werr := conn.Write(pingPayload); werr != nil {
				results[idx] = routerResult{addr: addr, errMsg: werr.Error()}
				return
			}
			buf := make([]byte, 512)
			n, rerr := conn.Read(buf)
			lat := time.Since(t0).Round(time.Millisecond)
			if rerr != nil {
				results[idx] = routerResult{addr: addr, latency: lat, errMsg: rerr.Error()}
				return
			}
			resp := buf[:n]
			if n >= 6 && resp[0] == 'd' && resp[n-1] == 'e' && bytes.Contains(resp, []byte("1:y1:r")) {
				results[idx] = routerResult{addr: addr, ok: true, latency: lat}
				return
			}
			results[idx] = routerResult{addr: addr, latency: lat, errMsg: "unexpected non-KRPC reply"}
		}(i, router)
	}
	wg.Wait()

	var parts []string
	for _, r := range results {
		if r.ok {
			reachable++
			parts = append(parts, fmt.Sprintf("%s (ok %s)", r.addr, r.latency))
		} else {
			parts = append(parts, fmt.Sprintf("%s (%s)", r.addr, r.errMsg))
		}
	}
	return reachable, total, strings.Join(parts, "; "), nil
}

func doctorCheckDHT(ctx context.Context, opts doctorOptions) doctorCheck {
	if opts.Offline || opts.SkipExtendedNetworkProbes {
		return doctorCheck{
			Name:    "dht",
			Status:  "skip",
			Summary: "skipped (--offline)",
		}
	}
	if isExplicitSOCKS5P2PProxy(opts.Network.Proxies.P2P) {
		return doctorCheck{
			Name:    "dht",
			Status:  "skip",
			Summary: fmt.Sprintf("skipped (direct UDP DHT disabled under SOCKS5 P2P proxy %s)", fastfetch.RedactProxyURL(opts.Network.Proxies.P2P)),
			Detail:  "direct clearnet UDP/DNS DHT probes are skipped to prevent proxy bypass leaks",
		}
	}
	if opts.DHTProbeFn == nil && opts.HTTPClient != nil {
		return doctorCheck{
			Name:    "dht",
			Status:  "skip",
			Summary: "skipped (custom HTTPClient without DHT probe hook)",
		}
	}

	probeTimeout := opts.Timeout
	if probeTimeout <= 0 || probeTimeout > 3*time.Second {
		probeTimeout = 3 * time.Second
	}
	probeFn := opts.DHTProbeFn
	if probeFn == nil {
		probeFn = probeMainlineDHTBootstrap
	}
	reachable, total, detail, err := probeFn(ctx, probeTimeout)
	if err != nil {
		return doctorCheck{
			Name:    "dht",
			Status:  "warn",
			Summary: "Mainline DHT UDP probe error",
			Detail:  err.Error(),
		}
	}
	if reachable > 0 {
		return doctorCheck{
			Name:    "dht",
			Status:  "ok",
			Summary: fmt.Sprintf("Mainline DHT UDP reachable (%d/%d bootstrap router(s) responded)", reachable, total),
			Detail:  detail,
		}
	}
	warnDetail := detail
	if warnDetail != "" {
		warnDetail += " — "
	}
	warnDetail += "outbound UDP 6881 may be blocked; HTTPS trackers (--extra-trackers) and --hf-mirrors remain available"
	return doctorCheck{
		Name:    "dht",
		Status:  "warn",
		Summary: fmt.Sprintf("Mainline DHT UDP unreachable (0/%d bootstrap router(s) responded)", total),
		Detail:  warnDetail,
	}
}

func renderDoctorReport(rep doctorReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "OpenFace Doctor (v%s · %s)\n", rep.Version, rep.Platform)
	fmt.Fprintf(&b, "========================================\n")
	for _, c := range rep.Checks {
		tag := "[OK]  "
		switch c.Status {
		case "warn":
			tag = "[WARN]"
		case "fail":
			tag = "[FAIL]"
		case "skip":
			tag = "[SKIP]"
		}
		fmt.Fprintf(&b, "  %s %-16s %s\n", tag, c.Name, c.Summary)
		if c.Detail != "" {
			fmt.Fprintf(&b, "         %s\n", c.Detail)
		}
	}
	if rep.Passed {
		fmt.Fprintf(&b, "\nAll required checks passed.\n")
	} else {
		fmt.Fprintf(&b, "\nOne or more required checks failed (see details above).\n")
	}
	return b.String()
}
