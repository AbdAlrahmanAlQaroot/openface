package main

import (
	"bytes"
	"context"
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
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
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
