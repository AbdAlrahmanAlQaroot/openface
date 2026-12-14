package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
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
