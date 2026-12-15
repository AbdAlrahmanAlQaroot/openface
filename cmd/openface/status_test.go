package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/seeder"
)

func TestBuildLocalStatusReportMergesSeedAndSeederStats(t *testing.T) {
	seedHome := t.TempDir()
	seederDir := t.TempDir()
	snapPath := filepath.Join(t.TempDir(), "catalog-snapshot.jsonl")
	now := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)

	ih1 := strings.Repeat("1", 64)
	ih2 := strings.Repeat("2", 64)

	// Seed daemon registry + stats
	reg := []seedRegistryEntry{
		{RepoID: "Qwen/Qwen3-0.6B-FP8", RepoType: "model", InfoHashV2: ih1, SizeBytes: 750_000_000},
	}
	regBytes, _ := json.Marshal(reg)
	if err := os.WriteFile(seedRegistryPath(seedHome), regBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	st1 := seeder.OpenStatsStore(seedHome)
	st1.RecordSessionCounters(now, 2_000_000_000, 500_000_000, 1, 3, 750_000_000)
	_ = st1.Flush()

	// openface-seeder state + stats
	adopted := []map[string]any{
		{"repo_id": "org/deleted-gem", "repo_type": "model", "infohash_v2": ih2, "size_bytes": 5_000_000_000},
	}
	adoptedBytes, _ := json.Marshal(adopted)
	if err := os.WriteFile(filepath.Join(seederDir, "seeder_state.json"), adoptedBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	st2 := seeder.OpenStatsStore(seederDir)
	st2.RecordSessionCounters(now, 8_000_000_000, 1_500_000_000, 1, 5, 5_000_000_000)
	_ = st2.Flush()

	// Local catalog snapshot cache identifying Tier-0 + Rescued + Endangered + UpstreamAhead
	e1 := catalog.Entry{
		Manifest:          manifest.Manifest{RepoID: "Qwen/Qwen3-0.6B-FP8", Tier: 0, InfoHashV2: ih1},
		Health:            catalog.HealthEndangered,
		HasTorrentBlob:    true,
		UpstreamAhead:     true,
		UpstreamCommitSHA: strings.Repeat("d", 40),
	}
	e2 := catalog.Entry{
		Manifest:       manifest.Manifest{RepoID: "org/deleted-gem", Tier: 1, InfoHashV2: ih2},
		Health:         catalog.HealthEndangered,
		UpstreamStatus: catalog.UpstreamDeleted,
		HasTorrentBlob: true,
	}
	b1, _ := json.Marshal(e1)
	b2, _ := json.Marshal(e2)
	if err := os.WriteFile(snapPath, append(append(b1, '\n'), append(b2, '\n')...), 0o644); err != nil {
		t.Fatal(err)
	}

	rep := buildLocalStatusReport(seedHome, seederDir, snapPath, now)
	if rep.ArchivesSeeded != 2 || rep.TotalSeededBytes != 5_750_000_000 {
		t.Fatalf("unexpected archive totals: count=%d bytes=%d", rep.ArchivesSeeded, rep.TotalSeededBytes)
	}
	if rep.Tier0Count != 1 || rep.EndangeredCount != 2 || rep.RescuedCount != 1 {
		t.Fatalf("unexpected preservation counts: tier0=%d end=%d rescued=%d", rep.Tier0Count, rep.EndangeredCount, rep.RescuedCount)
	}
	if rep.Transfer.LifetimeUploaded != 10_000_000_000 || rep.Transfer.TodayUploaded != 10_000_000_000 {
		t.Fatalf("unexpected merged transfer stats: %+v", rep.Transfer)
	}

	md := renderStatusMarkdown(rep)
	if !strings.Contains(md, "OpenFace Archival Node Impact") || !strings.Contains(md, "10.00 GB") {
		t.Fatalf("unexpected markdown output:\n%s", md)
	}
	txt := renderStatusText(rep)
	if !strings.Contains(txt, "RESCUED") || !strings.Contains(txt, "Tier-0") || !strings.Contains(txt, "openface ui") || !strings.Contains(txt, "--metrics-addr") {
		t.Fatalf("unexpected text output:\n%s", txt)
	}

	// Verify Tier-0 is preserved as explicit `"tier": 0` in JSON output (never omitted by omitempty).
	rawJSON, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("json.Marshal(rep): %v", err)
	}
	if !strings.Contains(string(rawJSON), `"tier":0`) {
		t.Fatalf("expected explicit tier:0 in JSON output, got: %s", string(rawJSON))
	}
	if !strings.Contains(txt, "Local Milestones") || !strings.Contains(txt, "First Rescue") || !strings.Contains(txt, "Quiet Guardian") {
		t.Fatalf("expected local milestones in status text:\n%s", txt)
	}
	if !strings.Contains(md, "Local Milestones") || !strings.Contains(md, "First Rescue") {
		t.Fatalf("expected local milestones in markdown card:\n%s", md)
	}
	if rep.NextMilestone == nil || rep.NextMilestone.ID != "club_100gb" {
		t.Fatalf("expected next milestone club_100gb for 10GB uploaded, got %+v", rep.NextMilestone)
	}
	if rep.NATStatus == nil {
		t.Fatal("expected additive NATStatus on localStatusReport")
	}
	if !strings.Contains(txt, "UPSTREAM AHEAD") {
		t.Fatalf("expected UPSTREAM AHEAD badge in status text:\n%s", txt)
	}
	// Verify additive UI status fields also populate cleanly.
	cfg := loadSeedConfig(seedHome)
	cfg.MaxDownloadBytesPerS = 10_000_000
	cfg.BandwidthSchedule = "23:00-07:00=unlimited"
	cfg.PinnedRepos = []string{"Qwen/Qwen3-0.6B-FP8"}
	cfg.MinFreeDiskBytes = 10 << 30
	_ = saveSeedConfig(seedHome, cfg)
	uiSt := buildLocalUIStatus(seedHome, seederDir, now)
	if uiSt.DownloadCapBytes != 10_000_000 || uiSt.BandwidthSchedule != "23:00-07:00=unlimited" || len(uiSt.PinnedRepos) != 1 || uiSt.MinFreeDiskBytes != 10<<30 || uiSt.NATStatus == nil {
		t.Fatalf("unexpected additive UI local status fields: %+v", uiSt)
	}
}
