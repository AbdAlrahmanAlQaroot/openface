package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/openface-ai/openface/pkg/updater"
)

func defaultOpenFaceHome() string {
	if env := strings.TrimSpace(os.Getenv("OPENFACE_HOME")); env != "" {
		return env
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".openface")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("openface-%d", os.Getuid()))
}

func cmdUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	checkOnly := fs.Bool("check", false, "Check whether a newer release is available without installing")
	targetVer := fs.String("version", "", "Install a specific release tag (e.g. v0.2.6); defaults to latest")
	installAll := fs.Bool("all", false, "Also install/upgrade openface-seeder and openface-api alongside openface")
	signingKeys := fs.String("signing-keys", "", "Optional comma-separated Ed25519 public keys (hex) to verify SHA256SUMS.txt.sig")
	requireSigned := fs.Bool("require-signed", false, "Fail closed if SHA256SUMS.txt.sig is missing or invalid")
	quiet := fs.Bool("quiet", false, "Only print output when an upgrade occurs or an error happens (ideal for cron/systemd timers)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var pubKeys []string
	if strings.TrimSpace(*signingKeys) != "" {
		for _, k := range strings.Split(*signingKeys, ",") {
			pubKeys = append(pubKeys, strings.TrimSpace(k))
		}
	}

	opts := updater.Options{
		CurrentVersion:           version,
		CacheDir:                 defaultOpenFaceHome(),
		ForceCheck:               true,
		ReleaseSigningPublicKeys: pubKeys,
		RequireSignedChecksums:   *requireSigned,
	}

	var tag string
	if strings.TrimSpace(*targetVer) != "" {
		tag = strings.TrimSpace(*targetVer)
		if !strings.HasPrefix(tag, "v") {
			tag = "v" + tag
		}
		if !updater.IsSafeReleaseTag(tag) {
			return fmt.Errorf("invalid release tag %q", *targetVer)
		}
	} else {
		checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		res, err := updater.CheckLatest(checkCtx, opts)
		cancel()
		if err != nil {
			return fmt.Errorf("check latest release: %w", err)
		}
		if *checkOnly {
			if res.UpdateAvailable {
				fmt.Printf("Update available: v%s -> v%s\nRun `openface update` to upgrade (SHA-256 verified).\n", res.CurrentVersion, res.LatestVersion)
			} else if !*quiet {
				fmt.Printf("openface v%s is up to date (latest: v%s).\n", res.CurrentVersion, res.LatestVersion)
			}
			return nil
		}
		if !res.UpdateAvailable {
			if !*quiet {
				fmt.Printf("[OK] openface v%s is already up to date (latest: v%s).\n", res.CurrentVersion, res.LatestVersion)
			}
			return nil
		}
		tag = "v" + res.LatestVersion
	}

	if *checkOnly {
		fmt.Printf("Target release: %s (current: v%s)\n", tag, version)
		return nil
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate current binary: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	binDir := filepath.Dir(exe)
	if err := checkUpdateTargetWritable(exe); err != nil {
		return err
	}
	if isPythonManagedBinaryPath(exe) && !*quiet {
		fmt.Fprintf(os.Stderr, "[openface] note: binary lives inside a Python package (%s); prefer `pip install -U openface-ai` so Python hooks stay in sync.\n", exe)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}

	if !*quiet {
		fmt.Printf("[openface] fetching SHA256SUMS.txt for %s...\n", tag)
	}
	sums, err := updater.FetchChecksums(ctx, tag, opts)
	if err != nil {
		return err
	}

	type binTarget struct {
		name string
		path string
	}
	targets := []binTarget{{name: "openface", path: exe}}
	for _, sibling := range []string{"openface-seeder", "openface-api"} {
		sibPath := filepath.Join(binDir, sibling+ext)
		_, statErr := os.Stat(sibPath)
		if *installAll || statErr == nil {
			targets = append(targets, binTarget{name: sibling, path: sibPath})
		}
	}

	for _, t := range targets {
		if !*quiet {
			fmt.Printf("[openface] downloading & verifying %s %s...\n", t.name, tag)
		}
		sha, err := updater.InstallVerifiedBinary(ctx, tag, t.name, t.path, sums, opts)
		if err != nil {
			return fmt.Errorf("upgrade %s (%s): %w", t.name, t.path, err)
		}
		fmt.Printf("[OK] upgraded %s -> %s (sha256=%s...) at %s\n", t.name, tag, sha[:16], t.path)
	}

	// If the lightweight background `openface seed` daemon is active, restart it cleanly onto the new binary.
	// Pass the pre-upgrade executable path explicitly so Linux does not resolve `/proc/self/exe` to "... (deleted)".
	seedHome := defaultSeedHome()
	if _, running := isSeedDaemonRunning(seedHome); running {
		if newPID, err := ensureSeedDaemonRunning(seedHome, exe, true); err == nil {
			fmt.Printf("[OK] restarted background seeder daemon on %s (pid=%d)\n", tag, newPID)
		} else {
			fmt.Fprintf(os.Stderr, "[openface] warning: upgraded binary, but could not restart background seeder: %v\n", err)
		}
	}
	return nil
}

func isPythonManagedBinaryPath(exePath string) bool {
	norm := strings.ToLower(filepath.ToSlash(strings.TrimSpace(exePath)))
	return strings.Contains(norm, "/site-packages/") ||
		strings.Contains(norm, "/dist-packages/") ||
		strings.Contains(norm, "/openface_ai/")
}

// checkUpdateTargetWritable verifies that the destination binary directory is writable BEFORE
// downloading release artifacts, giving an actionable fix command on permission failures.
func checkUpdateTargetWritable(exePath string) error {
	binDir := filepath.Dir(exePath)
	if err := updater.CheckDirWritable(binDir); err != nil {
		if isPythonManagedBinaryPath(exePath) {
			return fmt.Errorf("cannot write to %s (%w); this binary is managed by Python — upgrade with: pip install -U openface-ai", binDir, err)
		}
		if runtime.GOOS == "windows" {
			return fmt.Errorf("cannot write to %s (%w); re-run `openface update` from an elevated Administrator terminal", binDir, err)
		}
		return fmt.Errorf("cannot write to %s (%w); re-run with: sudo openface update", binDir, err)
	}
	return nil
}
