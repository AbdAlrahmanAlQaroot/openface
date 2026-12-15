package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/openface-ai/openface/pkg/hfclient"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/seeder"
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
	APIURL           string
	SeedHome         string
	HFCacheDir       string
	TrustedWitnesses string
	Timeout          time.Duration
	Offline          bool
	HTTPClient       *http.Client
	LinkProbeBaseDir string
	NATProbeFn       func(ctx context.Context, listenPort int, upnpEnabled bool) p2p.NATStatus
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
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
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
		client = &http.Client{Timeout: opts.Timeout}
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
			Detail:  fmt.Sprintf("%v — use `openface resolve --dht <repo>` or `openface pull --dht <repo>` for serverless Mainline DHT fallback", err),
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
	official := manifest.IsOfficialGatewayURL(opts.APIURL)
	if official {
		return doctorCheck{
			Name:    "witness_pinning",
			Status:  "ok",
			Summary: fmt.Sprintf("built-in OpenFace witness pins active (%d Ed25519 keys)", len(manifest.DefaultTrustedWitnessKeys)),
		}
	}
	return doctorCheck{
		Name:    "witness_pinning",
		Status:  "warn",
		Summary: fmt.Sprintf("custom gateway %s using built-in OpenFace witness pins (%d keys)", opts.APIURL, len(manifest.DefaultTrustedWitnessKeys)),
		Detail:  "for self-hosted witnesses set --trusted-witnesses or OPENFACE_TRUSTED_WITNESSES",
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

func doctorCheckNATReachability(ctx context.Context, opts doctorOptions) doctorCheck {
	if opts.Offline {
		return doctorCheck{
			Name:    "nat_reachability",
			Status:  "skip",
			Summary: "skipped (--offline)",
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
