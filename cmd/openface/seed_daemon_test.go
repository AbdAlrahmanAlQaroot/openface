package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/crossseed"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/seeder"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func TestParseUploadCap(t *testing.T) {
	cases := []struct {
		in      string
		want    int64
		wantErr bool
	}{
		{"", 0, false},
		{"0", 0, false},
		{"unlimited", 0, false},
		{"5MB", 5_000_000, false},
		{"10MB/s", 10_000_000, false},
		{"2MiB/S", 2 << 20, false},
		{"-5MB", 0, true},
		{"bogus", 0, true},
	}
	for _, tc := range cases {
		got, err := parseUploadCap(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("parseUploadCap(%q) err=%v wantErr=%v", tc.in, err, tc.wantErr)
		}
		if !tc.wantErr && got != tc.want {
			t.Fatalf("parseUploadCap(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestSeedConfigAndRegistryZeroCopySymlinks(t *testing.T) {
	home := t.TempDir()
	cfg := loadSeedConfig(home)
	if cfg.Enabled || cfg.Prompted || cfg.PeerID == "" {
		t.Fatalf("unexpected initial seed config: %+v", cfg)
	}
	cfg.Enabled = true
	cfg.Prompted = true
	cfg.MaxUploadBytesPerS = 5_000_000
	if err := saveSeedConfig(home, cfg); err != nil {
		t.Fatalf("saveSeedConfig: %v", err)
	}
	reloaded := loadSeedConfig(home)
	if !reloaded.Enabled || !reloaded.Prompted || reloaded.PeerID != cfg.PeerID || reloaded.MaxUploadBytesPerS != 5_000_000 {
		t.Fatalf("reloaded config mismatch: got=%+v want=%+v", reloaded, cfg)
	}

	// Build a real deterministic local repo + canonical .torrent
	srcDir := filepath.Join(t.TempDir(), "org--mini-model")
	if err := os.MkdirAll(filepath.Join(srcDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "config.json"), []byte(`{"arch":"demo"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "sub", "weights.bin"), []byte("deterministic-weights-payload-123456"), 0o644); err != nil {
		t.Fatal(err)
	}

	packed, err := torrentpack.PackDirectory(srcDir, torrentpack.PackOptions{
		Name: torrentpack.CanonicalSubsetName("org/mini-model", "", "abc1234567890"),
	})
	if err != nil {
		t.Fatalf("PackDirectory: %v", err)
	}

	// Pre-populate cached torrent blob so registerPulledRepoForSeeding runs offline.
	if err := os.MkdirAll(seedTorrentsDir(home), 0o755); err != nil {
		t.Fatal(err)
	}
	tPath := filepath.Join(seedTorrentsDir(home), packed.InfoHashV2+".torrent")
	if err := os.WriteFile(tPath, packed.TorrentBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	mFiles := make([]manifest.FileEntry, 0, len(packed.Files))
	for _, pf := range packed.Files {
		mFiles = append(mFiles, manifest.FileEntry{Path: pf.Path, SizeBytes: pf.SizeBytes, SHA256: pf.SHA256Hex})
	}
	entry := &catalog.Entry{
		HasTorrentBlob: true,
		Manifest: manifest.Manifest{
			RepoID:         "org/mini-model",
			RepoType:       "model",
			Revision:       "abc1234567890",
			InfoHashV1:     packed.InfoHashV1,
			InfoHashV2:     packed.InfoHashV2,
			TotalSizeBytes: packed.TotalBytes,
			Files:          mFiles,
		},
	}

	if err := registerPulledRepoForSeeding(context.Background(), home, "https://openface.co", entry, srcDir); err != nil {
		t.Fatalf("registerPulledRepoForSeeding: %v", err)
	}

	reg := loadSeedRegistry(home)
	if len(reg) != 1 || reg[0].RepoID != "org/mini-model" || reg[0].InfoHashV2 != packed.InfoHashV2 {
		t.Fatalf("unexpected registry: %+v", reg)
	}

	// Verify zero-copy symlink points directly to original pulled file.
	linkPath := filepath.Join(seedDataDir(home), reg[0].TorrentName, "sub", "weights.bin")
	fi, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatalf("expected linked file at %s: %v", linkPath, err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected symlink for zero-copy seeding at %s, got mode %v", linkPath, fi.Mode())
	}

	// Tampered torrent blob must be rejected.
	if err := os.WriteFile(tPath, []byte("not-a-valid-torrent"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := registerPulledRepoForSeeding(context.Background(), home, "https://openface.co", entry, srcDir); err == nil {
		t.Fatalf("expected tampered torrent blob to be rejected")
	}

	// Removing from registry must leave user's downloaded files intact.
	if err := cmdSeedRemove([]string{"--home", home, "org/mini-model"}); err != nil {
		t.Fatalf("cmdSeedRemove: %v", err)
	}
	if len(loadSeedRegistry(home)) != 0 {
		t.Fatalf("expected empty registry after remove")
	}
	if _, err := os.Stat(filepath.Join(srcDir, "sub", "weights.bin")); err != nil {
		t.Fatalf("source downloaded file must never be deleted: %v", err)
	}
}

func TestPrepareAndCleanupSeedLinkTreeRejectsTraversal(t *testing.T) {
	base := t.TempDir()
	if err := prepareSeedLinkTree(base, "../escape", base, nil); err == nil {
		t.Fatalf("expected path traversal torrent name to be rejected")
	}
	outside := filepath.Join(filepath.Dir(base), "sentinel-keep")
	_ = os.MkdirAll(outside, 0o755)
	defer os.RemoveAll(outside)
	cleanupSeedLinkTree(base, "../sentinel-keep")
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("cleanupSeedLinkTree escaped root directory!")
	}
}

func TestSeedDaemonSliceVerificationReloadComparisonAndRegistryLock(t *testing.T) {
	// 1. filterVerifiedSlicesFromFiles must NOT report phantom slices when only part of a slice is verified.
	files := []manifest.FileEntry{
		{Path: "shard-001.safetensors", SizeBytes: 5_000_000_000},
		{Path: "shard-002.safetensors", SizeBytes: 2_500_000_000},
		{Path: "shard-003.safetensors", SizeBytes: 5_000_000_000},
	}
	// Total 12.5 GB -> target 8 GB -> s00={shard-001, shard-002}, s01={shard-003}.
	// Only shard-001 complete (shard-002 incomplete) + shard-003 complete -> only s01 is truly complete!
	got := filterVerifiedSlicesFromFiles(files, map[string]bool{
		"shard-001.safetensors": true,
		"shard-003.safetensors": true,
	}, []string{"s00", "s01"})
	if len(got) != 1 || got[0] != "s01" {
		t.Fatalf("expected only [s01] verified (no phantom s00), got %v", got)
	}
	// If neither slice has all files complete -> nil/empty.
	if none := filterVerifiedSlicesFromFiles(files, map[string]bool{"shard-001.safetensors": true}, []string{"s00", "s01"}); len(none) != 0 {
		t.Fatalf("expected 0 verified slices when no slice is complete, got %v", none)
	}

	// 2. seedRegistryEntrySameTarget must detect FileMap value and CoveredSlices changes even with same length.
	a := seedRegistryEntry{
		SourceDir:     "",
		FileMap:       map[string]string{"a.bin": "/disk1/a.bin"},
		CoveredSlices: []string{"s00"},
		Partial:       true,
	}
	b := seedRegistryEntry{
		SourceDir:     "",
		FileMap:       map[string]string{"a.bin": "/disk2/a.bin"},
		CoveredSlices: []string{"s00"},
		Partial:       true,
	}
	if seedRegistryEntrySameTarget(a, b) {
		t.Fatal("expected FileMap value change with same len to trigger reload")
	}
	c := seedRegistryEntry{
		SourceDir:     "",
		FileMap:       map[string]string{"a.bin": "/disk1/a.bin"},
		CoveredSlices: []string{"s01"},
		Partial:       true,
	}
	if seedRegistryEntrySameTarget(a, c) {
		t.Fatal("expected CoveredSlices change to trigger reload")
	}
	if !seedRegistryEntrySameTarget(a, a) {
		t.Fatal("expected identical entry to compare equal")
	}

	// 3. Concurrent registry upserts under registry.lock preserve all entries without lost writes.
	home := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		idx := i
		go func() {
			defer wg.Done()
			ih := fmt.Sprintf("%064x", idx+1)
			if err := upsertSeedRegistryEntry(home, seedRegistryEntry{
				RepoID:     fmt.Sprintf("org/model-%d", idx),
				InfoHashV2: ih,
				SourceDir:  home,
			}); err != nil {
				t.Errorf("upsert %d failed: %v", idx, err)
			}
		}()
	}
	wg.Wait()
	if reg := loadSeedRegistry(home); len(reg) != 8 {
		t.Fatalf("expected all 8 concurrent registry writes preserved under registry.lock, got %d", len(reg))
	}

	// 4. Tail log printer outputs last 10 lines cleanly.
	logPath := filepath.Join(home, "daemon.log")
	var logLines []string
	for i := 1; i <= 15; i++ {
		logLines = append(logLines, fmt.Sprintf("line-%02d", i))
	}
	_ = os.WriteFile(logPath, []byte(strings.Join(logLines, "\n")+"\n"), 0o644)
	var buf bytes.Buffer
	printTailLines(logPath, 10, &buf)
	out := buf.String()
	if strings.Contains(out, "line-05") || !strings.Contains(out, "line-06") || !strings.Contains(out, "line-15") {
		t.Fatalf("expected lines 06..15 in tail output, got:\n%s", out)
	}

	// 5. Graceful stop sentinel cancels daemon context cleanly.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startStopSentinelWatcher(ctx, home, cancel)
	if err := os.WriteFile(seedStopSentinelPath(home), []byte("stop\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("expected stop sentinel watcher to cancel context cleanly")
	}
}

func TestSeedDaemonModifiedFileNotTrustedAcrossTwoRestarts(t *testing.T) {
	home := t.TempDir()
	srcDir := filepath.Join(t.TempDir(), "org--corrupt-check")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dataA := bytes.Repeat([]byte("A"), 3*16*1024+123)
	dataB := bytes.Repeat([]byte("B"), 2*16*1024)
	fileA := filepath.Join(srcDir, "a.safetensors")
	fileB := filepath.Join(srcDir, "b.safetensors")
	if err := os.WriteFile(fileA, dataA, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, dataB, 0o644); err != nil {
		t.Fatal(err)
	}

	packed, err := torrentpack.PackDirectory(srcDir, torrentpack.PackOptions{
		Name:        torrentpack.CanonicalSubsetName("org/corrupt-check", "", "deadbeef1234"),
		PieceLength: 16 * 1024,
	})
	if err != nil {
		t.Fatalf("PackDirectory: %v", err)
	}
	tName, err := p2p.TorrentName(packed.TorrentBytes)
	if err != nil {
		t.Fatalf("TorrentName: %v", err)
	}
	if err := prepareSeedLinkTree(seedDataDir(home), tName, srcDir, []string{"a.safetensors", "b.safetensors"}); err != nil {
		t.Fatalf("prepareSeedLinkTree: %v", err)
	}
	it := seedRegistryEntry{
		RepoID:      "org/corrupt-check",
		RepoType:    "model",
		InfoHashV1:  packed.InfoHashV1,
		InfoHashV2:  packed.InfoHashV2,
		TorrentName: tName,
		SourceDir:   srcDir,
		SizeBytes:   packed.TotalBytes,
		Files:       []string{"a.safetensors", "b.safetensors"},
	}

	runAttach := func() (trusted bool, completed, length int64, complete bool) {
		t.Helper()
		eng, err := p2p.NewEngine(p2p.Config{
			DataDir:         seedDataDir(home),
			ListenPort:      0,
			Seed:            true,
			DisableDHT:      true,
			DisableWebSeeds: true,
		})
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		defer eng.Close()
		tor, tr, err := attachStagedSeedEntry(home, eng, packed.InfoHashV2, packed.TorrentBytes, tName, it)
		if err != nil {
			t.Fatalf("attachStagedSeedEntry: %v", err)
		}
		return tr, tor.BytesCompleted(), tor.Length(), tor.Complete().Bool()
	}

	// Run 1: prevFP == nil -> MUST NOT trust recorded completion; verifies fresh & saves fingerprint.
	tr1, done1, tot1, comp1 := runAttach()
	if tr1 {
		t.Fatal("Run 1 (prevFP == nil) must NOT trust recorded completion")
	}
	if !comp1 || done1 != tot1 {
		t.Fatalf("Run 1 intact files expected complete: done=%d/%d complete=%v", done1, tot1, comp1)
	}
	if loadStageFingerprint(home, packed.InfoHashV2) == nil {
		t.Fatal("Run 1 expected saved stage fingerprint after clean verification")
	}

	// Run 2: unchanged files -> trusts recorded completion and stays complete.
	tr2, done2, tot2, comp2 := runAttach()
	if !tr2 || !comp2 || done2 != tot2 {
		t.Fatalf("Run 2 unchanged files expected trusted+complete: trusted=%v done=%d/%d complete=%v", tr2, done2, tot2, comp2)
	}

	// Modify a.safetensors in place (same byte length, different bytes, bumped mtime).
	if err := os.WriteFile(fileA, bytes.Repeat([]byte("X"), len(dataA)), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(fileA, future, future); err != nil {
		t.Fatal(err)
	}

	// Run 3 (first restart after modification): detects change, clears stale BoltDB, finds corruption,
	// and invalidates saved fingerprint.
	tr3, done3, tot3, comp3 := runAttach()
	if tr3 {
		t.Fatal("Run 3 after file modification must NOT trust recorded completion")
	}
	if comp3 || done3 >= tot3 {
		t.Fatalf("Run 3 expected corrupted a.safetensors to be incomplete: done=%d/%d complete=%v", done3, tot3, comp3)
	}
	if loadStageFingerprint(home, packed.InfoHashV2) != nil {
		t.Fatal("Run 3 must delete/invalidate stage fingerprint when verification finds corrupted files")
	}

	// Run 4 (SECOND consecutive restart with same modified file): STILL must NOT trust it!
	tr4, done4, tot4, comp4 := runAttach()
	if tr4 {
		t.Fatal("Run 4 (second consecutive restart with corrupted file) must NOT trust recorded completion")
	}
	if comp4 || done4 >= tot4 {
		t.Fatalf("Run 4 expected corrupted a.safetensors to remain incomplete: done=%d/%d complete=%v", done4, tot4, comp4)
	}

	// Defense-in-depth check: even if fingerprint matched on disk, BoltDB no longer trusts stale Run 1 completion.
	saveStageFingerprint(home, packed.InfoHashV2, computeStageFingerprint(seedDataDir(home), tName))
	_, done5, tot5, comp5 := runAttach()
	if comp5 || done5 >= tot5 {
		t.Fatalf("Run 5 stale BoltDB bypass detected: corrupted file reported complete=%v (%d/%d)", comp5, done5, tot5)
	}
}

func TestSeedOffKeepAutostartPauseAndHomePermissions(t *testing.T) {
	// Isolate HOME so removeAutostartService() never touches real user LaunchAgents/systemd units.
	fakeUserHome := t.TempDir()
	t.Setenv("HOME", fakeUserHome)
	t.Setenv("APPDATA", fakeUserHome)

	// Plant a sentinel autostart file matching the current OS to verify --keep-autostart leaves it intact.
	var autostartPath string
	switch runtime.GOOS {
	case "darwin":
		autostartPath = filepath.Join(fakeUserHome, "Library", "LaunchAgents", "co.openface.seed.plist")
	case "linux":
		autostartPath = filepath.Join(fakeUserHome, ".config", "systemd", "user", "openface-seed.service")
	case "windows":
		autostartPath = filepath.Join(fakeUserHome, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", "openface-seed.vbs")
	}
	if autostartPath != "" {
		if err := os.MkdirAll(filepath.Dir(autostartPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(autostartPath, []byte("sentinel-autostart"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Create seed home via saveSeedConfig and verify 0700 private permissions on Unix.
	seedHome := filepath.Join(t.TempDir(), "private-seed-home")
	cfg := loadSeedConfig(seedHome)
	cfg.Enabled = true
	cfg.Autostart = true
	if err := saveSeedConfig(seedHome, cfg); err != nil {
		t.Fatalf("saveSeedConfig: %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(seedHome)
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o700 {
			t.Fatalf("expected seed home dir mode 0700, got %04o", perm)
		}
	}

	// 1. `seed off --keep-autostart` sets Enabled=false while preserving Autostart=true and autostart service file!
	if err := cmdSeed([]string{"off", "--keep-autostart", "--home", seedHome}); err != nil {
		t.Fatalf("seed off --keep-autostart failed: %v", err)
	}
	afterKeep := loadSeedConfig(seedHome)
	if afterKeep.Enabled {
		t.Fatal("expected Enabled=false after seed off --keep-autostart")
	}
	if !afterKeep.Autostart {
		t.Fatal("expected Autostart=true to be preserved after seed off --keep-autostart")
	}
	if autostartPath != "" {
		if _, err := os.Stat(autostartPath); err != nil {
			t.Fatalf("expected autostart service file to be preserved by --keep-autostart: %v", err)
		}
	}

	// 2. `seed pause` alias also preserves Autostart=true and autostart service file!
	afterKeep.Enabled = true
	if err := saveSeedConfig(seedHome, afterKeep); err != nil {
		t.Fatal(err)
	}
	if err := cmdSeed([]string{"pause", "--home", seedHome}); err != nil {
		t.Fatalf("seed pause failed: %v", err)
	}
	afterPause := loadSeedConfig(seedHome)
	if afterPause.Enabled || !afterPause.Autostart {
		t.Fatalf("expected seed pause to set Enabled=false and preserve Autostart=true, got %+v", afterPause)
	}
	if autostartPath != "" {
		if _, err := os.Stat(autostartPath); err != nil {
			t.Fatalf("expected autostart service file to be preserved by seed pause: %v", err)
		}
	}

	// 3. Plain `seed off` (without --keep-autostart) disables Autostart and removes autostart file.
	if err := cmdSeed([]string{"off", "--home", seedHome}); err != nil {
		t.Fatalf("seed off failed: %v", err)
	}
	afterOff := loadSeedConfig(seedHome)
	if afterOff.Enabled || afterOff.Autostart {
		t.Fatalf("expected plain seed off to clear Enabled and Autostart, got %+v", afterOff)
	}
	if autostartPath != "" {
		if _, err := os.Stat(autostartPath); !os.IsNotExist(err) {
			t.Fatalf("expected plain seed off to remove autostart service file, err=%v", err)
		}
	}

	// 4. defaultSeedHome fallback when HOME & OPENFACE_HOME are unset uses UID-scoped temp dir (never bare /tmp/openface-seed).
	t.Setenv("OPENFACE_HOME", "")
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	fallbackHome := defaultSeedHome()
	wantSuffix := fmt.Sprintf("openface-seed-%d", os.Getuid())
	if filepath.Base(fallbackHome) != wantSuffix {
		t.Fatalf("expected UID-scoped fallback seed home ending with %q, got %q", wantSuffix, fallbackHome)
	}
}

func TestSeedDaemonStopSentinelPIDCheck(t *testing.T) {
	home := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startStopSentinelWatcher(ctx, home, cancel)

	// Stale stop file carrying a different integer PID must be ignored!
	stalePID := os.Getpid() + 99999
	if err := os.WriteFile(seedStopSentinelPath(home), []byte(strconv.Itoa(stalePID)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seedAltStopSentinelPath(home), []byte(strconv.Itoa(stalePID+1)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		t.Fatal("stale stop sentinel carrying mismatched PID must NOT terminate a restarted daemon")
	case <-time.After(450 * time.Millisecond):
	}

	// Stop file matching our own PID cancels cleanly!
	if err := os.WriteFile(seedStopSentinelPath(home), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("expected matching-PID stop sentinel to cancel daemon context cleanly")
	}
}

func TestCrossSeedStageModePersistsAcrossDaemonReload(t *testing.T) {
	root := t.TempDir()
	srcDir := filepath.Join(root, "weights")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("STAGE-PERSIST"), 4096)
	srcFile := filepath.Join(srcDir, "model.safetensors")
	if err := os.WriteFile(srcFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	packed, err := torrentpack.PackDirectory(srcDir, torrentpack.PackOptions{
		Name:        "org--stage-persist@1111111111111111111111111111111111111111",
		PieceLength: 16 * 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	tName, err := p2p.TorrentName(packed.TorrentBytes)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Persist and reload `--stage-mode hardlink` entry -> must stay a hardlink (not overwritten with symlink)!
	homeHard := filepath.Join(root, "home-hard")
	recHard := seedRegistryEntry{
		RepoID:      "org/stage-persist",
		RepoType:    "model",
		InfoHashV2:  packed.InfoHashV2,
		TorrentName: tName,
		SizeBytes:   int64(len(payload)),
		FileMap:     map[string]string{"model.safetensors": srcFile},
		StageMode:   normalizeCrossSeedStageMode("hardlink"),
		AddedAt:     time.Now().UTC(),
	}
	if err := saveSeedRegistry(homeHard, []seedRegistryEntry{recHard}); err != nil {
		t.Fatal(err)
	}
	reloadedHard := loadSeedRegistry(homeHard)
	if len(reloadedHard) != 1 || reloadedHard[0].StageMode != "hardlink" {
		t.Fatalf("expected persisted stage_mode=hardlink, got %+v", reloadedHard)
	}
	linkRootH, statsH, err := stageCrossSeedRegistryEntry(seedDataDir(homeHard), tName, reloadedHard[0], packed.TorrentBytes)
	if err != nil {
		t.Fatalf("stageCrossSeedRegistryEntry hardlink failed: %v", err)
	}
	if statsH.Hardlinked != 1 || statsH.AbsoluteSymlinks != 0 {
		t.Fatalf("expected reload to preserve hardlink mode, got stats=%+v", statsH)
	}
	stSrc, _ := os.Lstat(srcFile)
	stHard, err := os.Lstat(filepath.Join(linkRootH, "model.safetensors"))
	if err != nil || stHard.Mode()&os.ModeSymlink != 0 || !os.SameFile(stSrc, stHard) {
		t.Fatalf("expected hardlinked regular file after daemon reload, mode=%v err=%v", stHard.Mode(), err)
	}

	// 2. Persist and reload `--stage-mode relative` entry -> must stay a relative symlink (never absolute)!
	homeRel := filepath.Join(root, "home-rel")
	recRel := recHard
	recRel.StageMode = normalizeCrossSeedStageMode("relative")
	if err := saveSeedRegistry(homeRel, []seedRegistryEntry{recRel}); err != nil {
		t.Fatal(err)
	}
	reloadedRel := loadSeedRegistry(homeRel)
	if len(reloadedRel) != 1 || reloadedRel[0].StageMode != "relative" {
		t.Fatalf("expected persisted stage_mode=relative, got %+v", reloadedRel)
	}
	linkRootR, statsR, err := stageCrossSeedRegistryEntry(seedDataDir(homeRel), tName, reloadedRel[0], packed.TorrentBytes)
	if err != nil {
		t.Fatalf("stageCrossSeedRegistryEntry relative failed: %v", err)
	}
	if statsR.RelativeSymlinks != 1 || statsR.AbsoluteSymlinks != 0 {
		t.Fatalf("expected reload to preserve relative symlink mode, got stats=%+v", statsR)
	}
	target, err := os.Readlink(filepath.Join(linkRootR, "model.safetensors"))
	if err != nil || filepath.IsAbs(target) {
		t.Fatalf("expected relative symlink target after daemon reload, got %q err=%v", target, err)
	}

	// 3. StageMode change triggers reload in seedRegistryEntrySameTarget.
	if seedRegistryEntrySameTarget(recHard, recRel) {
		t.Fatal("expected StageMode change to trigger daemon reload")
	}
}

func TestUpgradeLegacyLaunchdKeepAlivePlist(t *testing.T) {
	dir := t.TempDir()

	// 1. Missing file handled cleanly with (false, nil) and does not create any file.
	missingPath := filepath.Join(dir, "does-not-exist.plist")
	upgraded, err := upgradeLegacyLaunchdKeepAlivePlist(missingPath)
	if err != nil || upgraded {
		t.Fatalf("missing plist: got upgraded=%v err=%v, want false, nil", upgraded, err)
	}
	if _, statErr := os.Stat(missingPath); !os.IsNotExist(statErr) {
		t.Fatalf("missing plist should not be created, statErr=%v", statErr)
	}

	// 2. Legacy plist with `<key>KeepAlive</key>\n  <true/>` is upgraded atomically,
	//    preserving `<key>RunAtLoad</key>\n  <true/>` untouched.
	legacyPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>co.openface.seed</string>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
</dict>
</plist>
`
	legacyPath := filepath.Join(dir, "legacy.plist")
	if err := os.WriteFile(legacyPath, []byte(legacyPlist), 0o644); err != nil {
		t.Fatal(err)
	}
	upgraded, err = upgradeLegacyLaunchdKeepAlivePlist(legacyPath)
	if err != nil || !upgraded {
		t.Fatalf("legacy plist: got upgraded=%v err=%v, want true, nil", upgraded, err)
	}
	gotBytes, err := os.ReadFile(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	gotStr := string(gotBytes)
	if !strings.Contains(gotStr, "<key>RunAtLoad</key>\n  <true/>") {
		t.Fatalf("RunAtLoad <true/> must be preserved untouched, got:\n%s", gotStr)
	}
	if !strings.Contains(gotStr, "<key>SuccessfulExit</key>") || !strings.Contains(gotStr, "<false/>") {
		t.Fatalf("expected SuccessfulExit=false KeepAlive dict, got:\n%s", gotStr)
	}
	if legacyLaunchdKeepAliveRe.Match(gotBytes) {
		t.Fatalf("legacy KeepAlive <true/> pattern still present after upgrade:\n%s", gotStr)
	}

	// 3. Re-running on the already-upgraded plist returns (false, nil) and leaves file untouched.
	upgraded2, err := upgradeLegacyLaunchdKeepAlivePlist(legacyPath)
	if err != nil || upgraded2 {
		t.Fatalf("already-upgraded plist: got upgraded=%v err=%v, want false, nil", upgraded2, err)
	}
	gotBytes2, err := os.ReadFile(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBytes, gotBytes2) {
		t.Fatalf("expected already-upgraded plist to remain byte-identical")
	}

	// 4. Compact inline `<key>KeepAlive</key><true/>` is also upgraded cleanly.
	compactPath := filepath.Join(dir, "compact.plist")
	if err := os.WriteFile(compactPath, []byte("<dict><key>KeepAlive</key><true/></dict>"), 0o600); err != nil {
		t.Fatal(err)
	}
	upgraded3, err := upgradeLegacyLaunchdKeepAlivePlist(compactPath)
	if err != nil || !upgraded3 {
		t.Fatalf("compact legacy plist: got upgraded=%v err=%v, want true, nil", upgraded3, err)
	}
	if fi, err := os.Stat(compactPath); err == nil && runtime.GOOS != "windows" {
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected preserved mode 0600, got %04o", perm)
		}
	}
}

func TestSeedPolicyFlagsEnforcedAndIncludedInSettingsChanged(t *testing.T) {
	// 1. All 5 policy fields MUST trigger settingsChanged so `openface seed on` restarts daemon.
	base := seedConfig{ListenPort: 6883}
	if seedSettingsChanged(base, base) {
		t.Fatal("identical seedConfig should not report settingsChanged")
	}
	mutations := []struct {
		name string
		mod  func(*seedConfig)
	}{
		{"PinnedRepos", func(c *seedConfig) { c.PinnedRepos = []string{"Qwen/Qwen3-0.6B-FP8"} }},
		{"ModelsOnly", func(c *seedConfig) { c.ModelsOnly = true }},
		{"OnlyOrgs", func(c *seedConfig) { c.OnlyOrgs = []string{"Qwen"} }},
		{"ExcludePatterns", func(c *seedConfig) { c.ExcludePatterns = []string{"bad/*"} }},
		{"MinFreeDiskBytes", func(c *seedConfig) { c.MinFreeDiskBytes = 10 << 30 }},
	}
	for _, tc := range mutations {
		cp := base
		tc.mod(&cp)
		if !seedSettingsChanged(base, cp) {
			t.Fatalf("changing %s must set settingsChanged=true", tc.name)
		}
	}

	// 2. filterSeedRegistryEntriesByPolicy enforces ModelsOnly, OnlyOrgs, ExcludePatterns, PinnedRepos override, and MinFreeDiskBytes.
	cfg := seedConfig{
		ModelsOnly:       true,
		OnlyOrgs:         []string{"qwen"},
		ExcludePatterns:  []string{"qwen/legacy-*", "blocked/*"},
		PinnedRepos:      []string{"dataset/blocked/special-ds"},
		MinFreeDiskBytes: 20 << 30,
	}
	entries := []seedRegistryEntry{
		{RepoType: "model", RepoID: "Qwen/Qwen3-0.6B-FP8", InfoHashV2: strings.Repeat("1", 64)},
		{RepoType: "dataset", RepoID: "Qwen/some-ds", InfoHashV2: strings.Repeat("2", 64)},
		{RepoType: "model", RepoID: "OtherOrg/model-7b", InfoHashV2: strings.Repeat("3", 64)},
		{RepoType: "model", RepoID: "Qwen/legacy-1b", InfoHashV2: strings.Repeat("4", 64)},
		{RepoType: "dataset", RepoID: "blocked/special-ds", InfoHashV2: strings.Repeat("5", 64)}, // pinned!
	}

	okDisk := func(string) (int64, error) { return 100 << 30, nil }
	allowed, skipped := filterSeedRegistryEntriesByPolicy(cfg, entries, t.TempDir(), okDisk)
	if len(allowed) != 2 || len(skipped) != 3 {
		t.Fatalf("expected 2 allowed (pinned + Qwen/Qwen3-0.6B-FP8) and 3 skipped, got allowed=%+v skipped=%+v", allowed, skipped)
	}
	// Pinned repo must be prioritized first!
	if allowed[0].RepoID != "blocked/special-ds" || allowed[1].RepoID != "Qwen/Qwen3-0.6B-FP8" {
		t.Fatalf("expected pinned repo first then allowed model, got %+v", allowed)
	}

	// Low free disk (< MinFreeDiskBytes) blocks non-pinned repos while preserving pinned repos!
	lowDisk := func(string) (int64, error) { return 5 << 30, nil }
	allowedLow, skippedLow := filterSeedRegistryEntriesByPolicy(cfg, entries, t.TempDir(), lowDisk)
	if len(allowedLow) != 1 || allowedLow[0].RepoID != "blocked/special-ds" {
		t.Fatalf("expected only pinned repo allowed under low disk, got allowed=%+v skipped=%+v", allowedLow, skippedLow)
	}

	// 3. Enforce policy in registerPulledRepoForSeeding, maybeRegisterPulledArchiveInHome, and handleFilteredPullSeed!
	home := t.TempDir()
	cfg.Enabled = true
	cfg.Prompted = true
	if err := saveSeedConfig(home, cfg); err != nil {
		t.Fatal(err)
	}
	origDiskFn := seedAvailableDiskBytesFn
	t.Cleanup(func() { seedAvailableDiskBytesFn = origDiskFn })
	seedAvailableDiskBytesFn = okDisk

	dsEntry := &catalog.Entry{
		HasTorrentBlob: true,
		Manifest: manifest.Manifest{
			RepoType:   "dataset",
			RepoID:     "Qwen/blocked-ds",
			InfoHashV2: strings.Repeat("a", 64),
			Files:      []manifest.FileEntry{{Path: "data.parquet", SizeBytes: 128}},
		},
	}
	if err := registerPulledRepoForSeeding(context.Background(), home, "https://catalog.test", dsEntry, t.TempDir()); err == nil || !strings.Contains(err.Error(), "models-only") {
		t.Fatalf("expected registerPulledRepoForSeeding to reject dataset under --models-only, got %v", err)
	}

	var warnBuf bytes.Buffer
	maybeRegisterPulledArchiveInHome(context.Background(), home, "https://catalog.test", dsEntry, t.TempDir(), true, false, &warnBuf)
	if !strings.Contains(warnBuf.String(), "models-only") {
		t.Fatalf("expected maybeRegisterPulledArchiveInHome warning for --models-only, got %q", warnBuf.String())
	}
	if len(loadSeedRegistry(home)) != 0 {
		t.Fatalf("dataset rejected by policy must NOT be registered in registry.json")
	}

	// Low disk blocks handleFilteredPullSeed even when slice coverage matches!
	seedAvailableDiskBytesFn = lowDisk
	modelEntry := &catalog.Entry{
		HasTorrentBlob: true,
		Manifest: manifest.Manifest{
			RepoType:   "model",
			RepoID:     "Qwen/Qwen3-0.6B-FP8",
			InfoHashV2: strings.Repeat("b", 64),
			Files: []manifest.FileEntry{
				{Path: "model-Q4_K_M.gguf", SizeBytes: 128},
				{Path: "model-Q8_0.gguf", SizeBytes: 256},
			},
		},
	}
	var sliceWarn bytes.Buffer
	handleFilteredPullSeed(context.Background(), home, "https://catalog.test", modelEntry, t.TempDir(), []string{"model-Q4_K_M.gguf"}, true, false, &sliceWarn)
	if !strings.Contains(sliceWarn.String(), "min-free-disk") {
		t.Fatalf("expected handleFilteredPullSeed to enforce --min-free-disk, got %q", sliceWarn.String())
	}

	// 4. Policy MUST be evaluated BEFORE mutating cfg.Enabled = true in maybeRegisterPulledArchiveInHome!
	homeDisabled := t.TempDir()
	disabledCfg := seedConfig{
		Enabled:    false,
		Prompted:   true,
		ModelsOnly: true,
	}
	if err := saveSeedConfig(homeDisabled, disabledCfg); err != nil {
		t.Fatal(err)
	}
	seedAvailableDiskBytesFn = okDisk
	var disabledWarn bytes.Buffer
	maybeRegisterPulledArchiveInHome(context.Background(), homeDisabled, "https://catalog.test", dsEntry, t.TempDir(), true, false, &disabledWarn)
	if !strings.Contains(disabledWarn.String(), "models-only") {
		t.Fatalf("expected policy skip warning for disabled home + --models-only, got %q", disabledWarn.String())
	}
	if after := loadSeedConfig(homeDisabled); after.Enabled {
		t.Fatalf("expected cfg.Enabled to remain false when seedPolicyAllowsEntry rejects entry, got enabled=true")
	}
}

func TestStagePadFilesErrorPropagationAndEmptyFileExclusiveCreate(t *testing.T) {
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Two non-piece-aligned files ensure BEP-47 .pad entries are generated.
	if err := os.WriteFile(filepath.Join(srcDir, "a.safetensors"), bytes.Repeat([]byte("A"), 5000), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "b.safetensors"), bytes.Repeat([]byte("B"), 7000), 0o644); err != nil {
		t.Fatal(err)
	}
	packed, err := torrentpack.PackDirectory(srcDir, torrentpack.PackOptions{
		Name:        "org--pad-err-test@1111111111111111111111111111111111111111",
		PieceLength: 16 << 10,
	})
	if err != nil {
		t.Fatalf("PackDirectory: %v", err)
	}
	tName, err := p2p.TorrentName(packed.TorrentBytes)
	if err != nil {
		t.Fatalf("TorrentName: %v", err)
	}

	// 1. stageCrossSeedRegistryEntry must propagate StagePadFilesFromTorrent errors
	//    (both malformed torrent bytes and symlinked .pad directory on Unix).
	entry := seedRegistryEntry{
		RepoID:      "org/pad-err-test",
		RepoType:    "model",
		InfoHashV2:  packed.InfoHashV2,
		TorrentName: tName,
		SizeBytes:   packed.TotalBytes,
		FileMap: map[string]string{
			"a.safetensors": filepath.Join(srcDir, "a.safetensors"),
			"b.safetensors": filepath.Join(srcDir, "b.safetensors"),
		},
	}
	if _, _, err := stageCrossSeedRegistryEntry(filepath.Join(root, "data-bad-torrent"), tName, entry, []byte("not-a-torrent")); err == nil || !strings.Contains(err.Error(), "stage BEP-47 pad files") {
		t.Fatalf("expected stageCrossSeedRegistryEntry to propagate StagePadFilesFromTorrent error, got: %v", err)
	}
	if runtime.GOOS != "windows" {
		symDataDir := filepath.Join(root, "data-sym-pad")
		linkRoot := filepath.Join(symDataDir, tName)
		outsideDir := filepath.Join(root, "outside-pad")
		if err := os.MkdirAll(linkRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(outsideDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideDir, filepath.Join(linkRoot, ".pad")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := stageCrossSeedRegistryEntry(symDataDir, tName, entry, packed.TorrentBytes); err == nil || !strings.Contains(err.Error(), "stage BEP-47 pad files") {
			t.Fatalf("SECURITY: expected stageCrossSeedRegistryEntry to reject symlinked .pad dir, got: %v", err)
		}
	}

	// 2. registerPartialPulledRepoForSeeding must propagate StagePadFiles errors and NOT persist registry entry.
	homePartial := filepath.Join(root, "home-partial")
	if err := os.MkdirAll(seedTorrentsDir(homePartial), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seedTorrentsDir(homePartial), packed.InfoHashV2+".torrent"), packed.TorrentBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	badManifestEntry := &catalog.Entry{
		HasTorrentBlob: true,
		Manifest: manifest.Manifest{
			RepoID:      "org/pad-err-test",
			RepoType:    "model",
			InfoHashV1:  packed.InfoHashV1,
			InfoHashV2:  packed.InfoHashV2,
			PieceLength: torrentpack.MaxPieceLength + 1, // triggers StagePadFiles validation error
			Files: []manifest.FileEntry{
				{Path: "a.safetensors", SizeBytes: 5000, SHA256: packed.Files[0].SHA256Hex},
				{Path: "b.safetensors", SizeBytes: 7000, SHA256: packed.Files[1].SHA256Hex},
			},
		},
	}
	if err := registerPartialPulledRepoForSeeding(context.Background(), homePartial, "https://catalog.test", badManifestEntry, srcDir, []string{"a.safetensors"}, []string{"s00"}); err == nil || !strings.Contains(err.Error(), "stage BEP-47 pad files") {
		t.Fatalf("expected registerPartialPulledRepoForSeeding to propagate StagePadFiles error, got: %v", err)
	}
	if reg := loadSeedRegistry(homePartial); len(reg) != 0 {
		t.Fatalf("failed StagePadFiles must not register entry in registry.json, got %+v", reg)
	}

	// 3. prepareSeedLinkTree empty-file materialization uses O_CREATE|O_EXCL:
	//    normal + repeated runs succeed, while an unremovable symlink at dst MUST NOT truncate target.
	emptyDataDir := filepath.Join(root, "empty-data")
	emptySrc := filepath.Join(root, "empty-src")
	if err := os.MkdirAll(emptySrc, 0o755); err != nil {
		t.Fatal(err)
	}
	zeroSet := map[string]bool{"sub/empty.txt": true}
	for pass := 0; pass < 2; pass++ {
		if err := prepareSeedLinkTree(emptyDataDir, "zero-tree", emptySrc, []string{"sub/empty.txt"}, zeroSet); err != nil {
			t.Fatalf("prepareSeedLinkTree empty-file pass %d failed: %v", pass, err)
		}
		fi, err := os.Lstat(filepath.Join(emptyDataDir, "zero-tree", "sub", "empty.txt"))
		if err != nil || !fi.Mode().IsRegular() || fi.Size() != 0 {
			t.Fatalf("expected 0-byte regular file on pass %d, fi=%v err=%v", pass, fi, err)
		}
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		victimPath := filepath.Join(root, "victim.txt")
		const victimContent = "do-not-truncate-via-symlink"
		if err := os.WriteFile(victimPath, []byte(victimContent), 0o644); err != nil {
			t.Fatal(err)
		}
		symTreeDir := filepath.Join(root, "sym-tree-data")
		subDir := filepath.Join(symTreeDir, "sym-tree", "sub")
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victimPath, filepath.Join(subDir, "empty.txt")); err != nil {
			t.Fatal(err)
		}
		// Make subDir read-only so os.Remove(dst) fails while victimPath itself remains writable.
		// With os.WriteFile this would follow the symlink and truncate victimPath; O_CREATE|O_EXCL must fail safely.
		if err := os.Chmod(subDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(subDir, 0o755) })

		if err := prepareSeedLinkTree(symTreeDir, "sym-tree", emptySrc, []string{"sub/empty.txt"}, zeroSet); err == nil {
			t.Fatal("SECURITY: prepareSeedLinkTree must fail when O_CREATE|O_EXCL encounters existing symlink")
		}
		gotVictim, err := os.ReadFile(victimPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(gotVictim) != victimContent {
			t.Fatalf("SECURITY: symlink target was overwritten/truncated! got=%q want=%q", string(gotVictim), victimContent)
		}
	}

	// 4. cross-seed --daemon must skip registering a matched repo when StagePadFiles fails
	//    (tested 100% offline using pre-seeded local snapshot & torrent caches).
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	csHome := filepath.Join(root, "cs-home")
	csOpenFaceHome := filepath.Join(root, "cs-openface-home")
	t.Setenv("OPENFACE_HOME", csOpenFaceHome)

	csManifest := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/pad-err-test",
		RepoType:       "model",
		Revision:       strings.Repeat("a", 40),
		TotalSizeBytes: packed.TotalBytes,
		PieceLength:    torrentpack.MaxPieceLength + 1, // causes StagePadFiles to return an error
		InfoHashV1:     packed.InfoHashV1,
		InfoHashV2:     packed.InfoHashV2,
		Files: []manifest.FileEntry{
			{Path: "a.safetensors", SizeBytes: packed.Files[0].SizeBytes, SHA256: packed.Files[0].SHA256Hex},
			{Path: "b.safetensors", SizeBytes: packed.Files[1].SizeBytes, SHA256: packed.Files[1].SHA256Hex},
		},
	}
	if err := csManifest.Sign("test-witness", priv); err != nil {
		t.Fatal(err)
	}
	snapLine, err := json.Marshal(catalog.Entry{HasTorrentBlob: true, Manifest: csManifest})
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(csOpenFaceHome, "cache")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "catalog-snapshot.jsonl"), append(snapLine, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	metaBytes, _ := json.Marshal(map[string]any{
		"fetched_at": time.Now().UTC(),
		"source_url": "https://catalog.test",
	})
	if err := os.WriteFile(filepath.Join(cacheDir, "catalog-snapshot.meta.json"), metaBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(seedTorrentsDir(csHome), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seedTorrentsDir(csHome), packed.InfoHashV2+".torrent"), packed.TorrentBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	csErr := cmdCrossSeed([]string{
		"--api", "https://catalog.test",
		"--trusted-witnesses", hex.EncodeToString(pub),
		"--home", csHome,
		"--daemon",
		"--dir", srcDir,
	})
	if csErr == nil || !strings.Contains(csErr.Error(), "no matched repositories could be staged") {
		t.Fatalf("expected cmdCrossSeed --daemon to skip repo on StagePadFiles error, got: %v", csErr)
	}
	if reg := loadSeedRegistry(csHome); len(reg) != 0 {
		t.Fatalf("cross-seed --daemon must not register repo whose StagePadFiles failed, got: %+v", reg)
	}
}

type stubRateLimitSetter struct {
	up   int64
	down int64
}

func (s *stubRateLimitSetter) SetRateLimits(up, down int64) {
	s.up = up
	s.down = down
}

func TestApplySeedBandwidthSchedulePreservesDirectionalBaseCaps(t *testing.T) {
	sched, err := seeder.ParseBandwidthSchedule("09:00-18:00=up:2MB,18:00-22:00=down:4MB,22:00-07:00=unlimited")
	if err != nil {
		t.Fatalf("ParseBandwidthSchedule: %v", err)
	}
	cfg := seedConfig{
		MaxUploadBytesPerS:   5_000_000,
		MaxDownloadBytesPerS: 15_000_000,
	}
	eng := &stubRateLimitSetter{}

	// 1. Directional up: rule must preserve --max-download base cap (15 MB/s).
	up, down, rule := applySeedBandwidthSchedule(eng, cfg, sched, time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local))
	if up != 2_000_000 || down != 15_000_000 || rule != "09:00-18:00=up:2MB" {
		t.Fatalf("up-only rule returned (%d, %d, %q), want (2000000, 15000000, 09:00-18:00=up:2MB)", up, down, rule)
	}
	if eng.up != 2_000_000 || eng.down != 15_000_000 {
		t.Fatalf("engine rate limits = (%d, %d), want (2000000, 15000000)", eng.up, eng.down)
	}

	// 2. Directional down: rule must preserve --max-upload base cap (5 MB/s).
	up, down, rule = applySeedBandwidthSchedule(eng, cfg, sched, time.Date(2026, 12, 15, 19, 30, 0, 0, time.Local))
	if up != 5_000_000 || down != 4_000_000 || rule != "18:00-22:00=down:4MB" {
		t.Fatalf("down-only rule returned (%d, %d, %q), want (5000000, 4000000, 18:00-22:00=down:4MB)", up, down, rule)
	}
	if eng.up != 5_000_000 || eng.down != 4_000_000 {
		t.Fatalf("engine rate limits = (%d, %d), want (5000000, 4000000)", eng.up, eng.down)
	}

	// 3. Symmetric unlimited window sets both directions to 0.
	up, down, rule = applySeedBandwidthSchedule(eng, cfg, sched, time.Date(2026, 12, 15, 23, 0, 0, 0, time.Local))
	if up != 0 || down != 0 || rule != "22:00-07:00=unlimited" {
		t.Fatalf("unlimited rule returned (%d, %d, %q), want (0, 0, 22:00-07:00=unlimited)", up, down, rule)
	}

	// 4. Unmatched window falls back to base caps.
	up, down, rule = applySeedBandwidthSchedule(eng, cfg, sched, time.Date(2026, 12, 15, 8, 0, 0, 0, time.Local))
	if up != 5_000_000 || down != 15_000_000 || rule != "" {
		t.Fatalf("unmatched window returned (%d, %d, %q), want (5000000, 15000000, \"\")", up, down, rule)
	}
}

func TestRecordCrossSeedVerifiedCoverageFiltersUnverifiedSlices(t *testing.T) {
	// Pack a 2-file torrent (two separate pieces, 16 KiB piece length).
	// Stage ONLY a.safetensors intact while corrupting b.safetensors so tor.BytesCompleted() > 0
	// (half verified), while b.safetensors fails piece verification.
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "a.safetensors"), bytes.Repeat([]byte("A"), 16<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "b.safetensors"), bytes.Repeat([]byte("B"), 16<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	tName := "org--cs-slice-verify@111111111111"
	packed, err := torrentpack.PackDirectory(srcDir, torrentpack.PackOptions{
		Name:        tName,
		PieceLength: 16 << 10,
	})
	if err != nil {
		t.Fatalf("PackDirectory: %v", err)
	}

	stageDir := filepath.Join(root, "stage")
	torDir := filepath.Join(stageDir, tName)
	if err := os.MkdirAll(torDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(torDir, "a.safetensors"), bytes.Repeat([]byte("A"), 16<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	// Corrupted b.safetensors -> piece verification fails for b.safetensors!
	if err := os.WriteFile(filepath.Join(torDir, "b.safetensors"), bytes.Repeat([]byte("Z"), 16<<10), 0o644); err != nil {
		t.Fatal(err)
	}

	eng, err := p2p.NewEngine(p2p.Config{
		DataDir:         stageDir,
		ListenPort:      0,
		Seed:            true,
		DisableDHT:      true,
		DisableWebSeeds: true,
		DisableUPnP:     true,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	tor, err := eng.SeedExistingLocal(packed.TorrentBytes)
	if err != nil {
		t.Fatalf("SeedExistingLocal: %v", err)
	}
	if tor.BytesCompleted() <= 0 || tor.BytesCompleted() >= tor.Length() {
		t.Fatalf("expected partial verification (0 < completed < length), got %d/%d", tor.BytesCompleted(), tor.Length())
	}

	// Both a.safetensors and b.safetensors fall in slice "s00" (small archive); because b.safetensors
	// is NOT verified complete, claimed slice "s00" MUST NOT be advertised in sliceReports!
	fullHashes := make(map[string]bool)
	sliceReports := make(map[string][]string)
	m := crossseed.RepoMatch{
		InfoHashV2:      packed.InfoHashV2,
		FullMatch:       false,
		CoveredSliceIDs: []string{"s00"},
	}
	recordCrossSeedVerifiedCoverage(tor, m, fullHashes, sliceReports)
	if fullHashes[packed.InfoHashV2] {
		t.Fatal("partial torrent must not be marked full")
	}
	if len(sliceReports[packed.InfoHashV2]) != 0 {
		t.Fatalf("expected unverified claimed slice s00 to be filtered out, got %v", sliceReports[packed.InfoHashV2])
	}

	// Now test when full match IS intact on disk -> fullHashes recorded cleanly.
	fullStage := filepath.Join(root, "full-stage")
	fullTorDir := filepath.Join(fullStage, tName)
	if err := os.MkdirAll(fullTorDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(fullTorDir, "a.safetensors"), bytes.Repeat([]byte("A"), 16<<10), 0o644)
	_ = os.WriteFile(filepath.Join(fullTorDir, "b.safetensors"), bytes.Repeat([]byte("B"), 16<<10), 0o644)
	eng2, err := p2p.NewEngine(p2p.Config{
		DataDir:         fullStage,
		ListenPort:      0,
		Seed:            true,
		DisableDHT:      true,
		DisableWebSeeds: true,
		DisableUPnP:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng2.Close()
	torFull, err := eng2.SeedExistingLocal(packed.TorrentBytes)
	if err != nil {
		t.Fatal(err)
	}
	sliceReportsFull := make(map[string][]string)
	recordCrossSeedVerifiedCoverage(torFull, crossseed.RepoMatch{
		InfoHashV2:      packed.InfoHashV2,
		FullMatch:       false,
		CoveredSliceIDs: []string{"s00"},
	}, fullHashes, sliceReportsFull)
	if len(sliceReportsFull[packed.InfoHashV2]) != 1 || sliceReportsFull[packed.InfoHashV2][0] != "s00" {
		t.Fatalf("expected verified slice s00 to be reported, got %v", sliceReportsFull[packed.InfoHashV2])
	}
}

func TestSeedOnMinFreeDiskConfiguredPersistsAndSurvivesSeedOff(t *testing.T) {
	// Isolate HOME/USERPROFILE/APPDATA so cmdSeedOff -> removeAutostartService never touches host user config.
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("APPDATA", filepath.Join(fakeHome, "AppData", "Roaming"))

	origEnsure := ensureSeedDaemonRunningFn
	t.Cleanup(func() { ensureSeedDaemonRunningFn = origEnsure })
	ensureSeedDaemonRunningFn = func(home, _ string, _ bool) (int, error) {
		return 4242, nil
	}

	readRawConfig := func(t *testing.T, home string) (seedConfig, map[string]any) {
		t.Helper()
		raw, err := os.ReadFile(seedConfigPath(home))
		if err != nil {
			t.Fatalf("read config.json: %v", err)
		}
		var cfg seedConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatalf("unmarshal seedConfig: %v", err)
		}
		var rawMap map[string]any
		if err := json.Unmarshal(raw, &rawMap); err != nil {
			t.Fatalf("unmarshal raw map: %v", err)
		}
		return cfg, rawMap
	}

	// 1. Explicit `openface seed on --min-free-disk 0` persists `"min_free_disk_configured": true` with MinFreeDiskBytes=0.
	home := filepath.Join(t.TempDir(), "seed-home-zero")
	if err := cmdSeedOn([]string{"--home", home, "--min-free-disk", "0"}); err != nil {
		t.Fatalf("cmdSeedOn --min-free-disk 0 failed: %v", err)
	}
	cfg, rawMap := readRawConfig(t, home)
	if !cfg.Enabled || cfg.MinFreeDiskBytes != 0 || !cfg.MinFreeDiskConfigured {
		t.Fatalf("expected Enabled=true MinFreeDiskBytes=0 MinFreeDiskConfigured=true, got %+v", cfg)
	}
	if v, ok := rawMap["min_free_disk_configured"].(bool); !ok || !v {
		t.Fatalf("expected raw JSON \"min_free_disk_configured\": true, got %v", rawMap)
	}

	// 2. `openface seed off` MUST preserve `"min_free_disk_configured": true` while setting Enabled=false.
	if err := cmdSeedOff([]string{"--home", home}, false); err != nil {
		t.Fatalf("cmdSeedOff failed: %v", err)
	}
	cfgAfterOff, rawAfterOff := readRawConfig(t, home)
	if cfgAfterOff.Enabled || cfgAfterOff.MinFreeDiskBytes != 0 || !cfgAfterOff.MinFreeDiskConfigured {
		t.Fatalf("expected Enabled=false MinFreeDiskBytes=0 MinFreeDiskConfigured=true after seed off, got %+v", cfgAfterOff)
	}
	if v, ok := rawAfterOff["min_free_disk_configured"].(bool); !ok || !v {
		t.Fatalf("expected \"min_free_disk_configured\": true to survive seed off, got %v", rawAfterOff)
	}

	// 3. Subsequent `openface seed on` without --min-free-disk keeps MinFreeDiskConfigured=true & MinFreeDiskBytes=0.
	if err := cmdSeedOn([]string{"--home", home}); err != nil {
		t.Fatalf("second cmdSeedOn failed: %v", err)
	}
	cfgAfterReOn, _ := readRawConfig(t, home)
	if !cfgAfterReOn.Enabled || cfgAfterReOn.MinFreeDiskBytes != 0 || !cfgAfterReOn.MinFreeDiskConfigured {
		t.Fatalf("expected MinFreeDiskConfigured=true to persist on subsequent seed on, got %+v", cfgAfterReOn)
	}

	// 4. Legacy config with MinFreeDiskBytes > 0 (no min_free_disk_configured key) sets MinFreeDiskConfigured=true on seed on.
	legacyHome := filepath.Join(t.TempDir(), "seed-home-legacy")
	if err := saveSeedConfig(legacyHome, seedConfig{MinFreeDiskBytes: 20 << 30}); err != nil {
		t.Fatal(err)
	}
	if err := cmdSeedOn([]string{"--home", legacyHome}); err != nil {
		t.Fatalf("cmdSeedOn on legacy home failed: %v", err)
	}
	legacyCfg, _ := readRawConfig(t, legacyHome)
	if !legacyCfg.MinFreeDiskConfigured || legacyCfg.MinFreeDiskBytes != 20<<30 {
		t.Fatalf("expected legacy MinFreeDiskBytes>0 to set MinFreeDiskConfigured=true, got %+v", legacyCfg)
	}

	// 5. Fresh `openface seed on` without --min-free-disk leaves MinFreeDiskConfigured=false (omitted in JSON).
	freshHome := filepath.Join(t.TempDir(), "seed-home-fresh")
	if err := cmdSeedOn([]string{"--home", freshHome}); err != nil {
		t.Fatalf("fresh cmdSeedOn failed: %v", err)
	}
	freshCfg, freshMap := readRawConfig(t, freshHome)
	if freshCfg.MinFreeDiskConfigured {
		t.Fatalf("expected fresh seed on without --min-free-disk to leave MinFreeDiskConfigured=false, got %+v", freshCfg)
	}
	if _, exists := freshMap["min_free_disk_configured"]; exists {
		t.Fatalf("expected omitempty on false min_free_disk_configured, got %v", freshMap)
	}
}

func TestMergeAndStageCrossSeedRecordMergesAndPromotesToFull(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	stageDir := t.TempDir()

	fileA := filepath.Join(dirA, "q4.gguf")
	fileB := filepath.Join(dirB, "q8.gguf")
	dataA := bytes.Repeat([]byte("A"), 256*1024)
	dataB := bytes.Repeat([]byte("B"), 256*1024)
	if err := os.WriteFile(fileA, dataA, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, dataB, 0o644); err != nil {
		t.Fatal(err)
	}

	ih2 := strings.Repeat("c", 64)
	ih1 := strings.Repeat("d", 40)
	m := manifest.Manifest{
		RepoID:         "org/multi-quant-gguf",
		RepoType:       "model",
		Revision:       strings.Repeat("e", 40),
		PackingVersion: torrentpack.PackProfileV1_1,
		PieceLength:    256 * 1024,
		InfoHashV1:     ih1,
		InfoHashV2:     ih2,
		TotalSizeBytes: int64(len(dataA) + len(dataB)),
		Files: []manifest.FileEntry{
			{Path: "q4.gguf", SizeBytes: int64(len(dataA))},
			{Path: "q8.gguf", SizeBytes: int64(len(dataB))},
			{Path: "empty.txt", SizeBytes: 0},
		},
	}

	existing := []seedRegistryEntry{{
		RepoID:      m.RepoID,
		RepoType:    m.RepoType,
		InfoHashV1:  ih1,
		InfoHashV2:  ih2,
		TorrentName: "org--multi-quant-gguf@eeeeeeeeeeee",
		FileMap:     map[string]string{"q4.gguf": fileA},
		StageMode:   "relative",
		Partial:     true,
	}}

	matchB := crossseed.RepoMatch{
		RepoID:       m.RepoID,
		RepoType:     m.RepoType,
		InfoHashV1:   ih1,
		InfoHashV2:   ih2,
		Entry:        catalog.Entry{HasTorrentBlob: true, Manifest: m},
		FullMatch:    false,
		MatchedBytes: int64(len(dataB)),
		MatchedFiles: []crossseed.MatchedFile{{
			ManifestPath: "q8.gguf",
			LocalPath:    fileB,
			SizeBytes:    int64(len(dataB)),
		}},
	}

	rec, ok := mergeAndStageCrossSeedRecord(stageDir, "org--multi-quant-gguf@eeeeeeeeeeee", matchB, existing, "", crossseed.StageOptions{})
	if !ok {
		t.Fatal("expected mergeAndStageCrossSeedRecord to succeed")
	}
	if rec.Partial {
		t.Fatalf("expected merged cross-seed record to auto-promote to full (Partial=false), got %+v", rec)
	}
	if rec.StageMode != "relative" {
		t.Fatalf("expected existing StageMode='relative' to be preserved, got %q", rec.StageMode)
	}
	if rec.FileMap["q4.gguf"] != fileA || rec.FileMap["q8.gguf"] != fileB {
		t.Fatalf("expected both q4.gguf and q8.gguf in merged FileMap, got %+v", rec.FileMap)
	}
	if _, hasZero := rec.FileMap["empty.txt"]; !hasZero {
		t.Fatalf("expected full-archive zero-byte file empty.txt persisted in FileMap, got %+v", rec.FileMap)
	}
	linkRoot := filepath.Join(stageDir, "org--multi-quant-gguf@eeeeeeeeeeee")
	for _, rel := range []string{"q4.gguf", "q8.gguf", "empty.txt"} {
		if _, err := os.Stat(filepath.Join(linkRoot, rel)); err != nil {
			t.Fatalf("expected staged file %s under %s: %v", rel, linkRoot, err)
		}
	}
}
