package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/seeder"
)

func TestUpgradeCompatV040V042CLIRegistryConfigStatsAndCatalog(t *testing.T) {
	seedHome := t.TempDir()
	seederDir := t.TempDir()
	catalogDir := t.TempDir()

	// Create a real local source directory referenced by the legacy v0.4.0 registry entry.
	pulledDir := filepath.Join(t.TempDir(), "Qwen--Qwen3-0.6B-FP8")
	if err := os.MkdirAll(pulledDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pulledDir, "model.safetensors"), []byte("weights-ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	ihLegacyCLI := strings.Repeat("a", 64)
	ihCrossSlice := strings.Repeat("b", 64)
	ihSeederFull := strings.Repeat("c", 64)

	// 1. Legacy v0.4.0 config.json omitting newer optional fields (latency_pad, autostart).
	legacyConfigJSON := `{
  "enabled": true,
  "prompted": true,
  "api": "https://openface.co/",
  "peer_id": "openface-pull-v040legacy",
  "region": "us-west",
  "listen_port": 6883,
  "max_upload_bps": 5000000
}`
	if err := os.WriteFile(seedConfigPath(seedHome), []byte(legacyConfigJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := loadSeedConfig(seedHome)
	if !cfg.Enabled || !cfg.Prompted || cfg.PeerID != "openface-pull-v040legacy" || cfg.CatalogAPI != "https://openface.co" || cfg.ListenPort != 6883 || cfg.MaxUploadBytesPerS != 5_000_000 {
		t.Fatalf("legacy config.json loaded unexpectedly: %+v", cfg)
	}

	// Legacy plain-integer daemon.pid (pre-v0.4.1 JSON PID record format).
	if err := os.WriteFile(seedPIDPath(seedHome), []byte("424242\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if gotPID := readDaemonPID(seedHome); gotPID != 424242 {
		t.Fatalf("expected legacy integer daemon.pid=424242, got %d", gotPID)
	}

	// 2. Legacy v0.4.0/v0.4.1 registry.json: first entry omits subset, infohash_v1, file_map, partial, covered_slices;
	//    second entry includes v0.4.2 partial cross-seed fields.
	legacyRegistryJSON := `[
  {
    "repo_id": "Qwen/Qwen3-0.6B-FP8",
    "repo_type": "model",
    "infohash_v2": "` + ihLegacyCLI + `",
    "torrent_name": "Qwen--Qwen3-0.6B-FP8@rev040",
    "source_dir": ` + mustJSONString(t, pulledDir) + `,
    "size_bytes": 1078885538,
    "files": ["model.safetensors"],
    "added_at": "2026-10-01T12:00:00Z"
  },
  {
    "repo_id": "deepseek-ai/DeepSeek-R1",
    "repo_type": "model",
    "infohash_v2": "` + ihCrossSlice + `",
    "torrent_name": "deepseek-ai--DeepSeek-R1@rev042",
    "size_bytes": 8589934592,
    "file_map": {"model-00001-of-00016.safetensors": ` + mustJSONString(t, filepath.Join(pulledDir, "model.safetensors")) + `},
    "partial": true,
    "covered_slices": ["s00"],
    "added_at": "2026-11-20T09:00:00Z"
  }
]`
	if err := os.WriteFile(seedRegistryPath(seedHome), []byte(legacyRegistryJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := loadSeedRegistry(seedHome)
	if len(reg) != 2 {
		t.Fatalf("expected 2 entries from legacy registry.json, got %d", len(reg))
	}
	if reg[0].RepoID != "Qwen/Qwen3-0.6B-FP8" || reg[0].Partial || len(reg[0].FileMap) != 0 || reg[0].SourceDir != pulledDir {
		t.Fatalf("legacy registry entry 0 mismatch: %+v", reg[0])
	}
	if reg[1].RepoID != "deepseek-ai/DeepSeek-R1" || !reg[1].Partial || len(reg[1].CoveredSlices) != 1 || reg[1].CoveredSlices[0] != "s00" {
		t.Fatalf("v0.4.2 registry entry 1 mismatch: %+v", reg[1])
	}

	// 3. Legacy v0.4.1/v0.4.2 seeder_stats.json (version: 1) in seedHome and seeder_state.json in seederDir.
	earnedHello := time.Date(2026, 10, 1, 12, 5, 0, 0, time.UTC)
	earned100GB := time.Date(2026, 11, 2, 16, 0, 0, 0, time.UTC)
	legacyStatsJSON := `{
  "version": 1,
  "started_at": "2026-10-01T12:00:00Z",
  "updated_at": "2026-12-13T18:00:00Z",
  "lifetime_uploaded": 180000000000,
  "lifetime_downloaded": 25000000000,
  "daily": {
    "2026-12-12": {"uploaded": 90000000000, "downloaded": 5000000000},
    "2026-12-13": {"uploaded": 90000000000, "downloaded": 0}
  },
  "earned_milestones": {
    "hello_swarm": "2026-10-01T12:05:00Z",
    "club_100gb": "2026-11-02T16:00:00Z"
  }
}`
	if err := os.WriteFile(filepath.Join(seedHome, "seeder_stats.json"), []byte(legacyStatsJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	legacySeederStateJSON := `[
  {
    "repo_id": "meta-llama/Llama-3.1-8B",
    "repo_type": "model",
    "infohash_v2": "` + ihSeederFull + `",
    "size_bytes": 16000000000,
    "full": true,
    "tier": 0,
    "rescued": true,
    "adopted_at": "2026-10-10T00:00:00Z"
  }
]`
	if err := os.WriteFile(filepath.Join(seederDir, "seeder_state.json"), []byte(legacySeederStateJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	report := buildLocalStatusReport(seedHome, seederDir, filepath.Join(t.TempDir(), "nonexistent.jsonl"), now)
	if report.ArchivesSeeded != 3 {
		t.Fatalf("expected 3 total archives across legacy registry.json + seeder_state.json, got %d", report.ArchivesSeeded)
	}
	if report.Transfer.LifetimeUploaded != 180_000_000_000 || report.Transfer.LifetimeDownloaded != 25_000_000_000 {
		t.Fatalf("expected lifetime bytes preserved in status report, got up=%d down=%d", report.Transfer.LifetimeUploaded, report.Transfer.LifetimeDownloaded)
	}
	if report.Tier0Count != 1 || report.RescuedCount != 1 {
		t.Fatalf("expected tier0=1 rescued=1 preserved from seeder_state.json, got tier0=%d rescued=%d", report.Tier0Count, report.RescuedCount)
	}
	milestoneByID := make(map[string]seeder.Milestone, len(report.Milestones))
	for _, m := range report.Milestones {
		milestoneByID[m.ID] = m
	}
	if m := milestoneByID["hello_swarm"]; !m.Earned || !m.EarnedAt.Equal(earnedHello) {
		t.Fatalf("expected hello_swarm milestone preserved with original timestamp, got %+v", m)
	}
	if m := milestoneByID["club_100gb"]; !m.Earned || !m.EarnedAt.Equal(earned100GB) {
		t.Fatalf("expected club_100gb milestone preserved with original timestamp, got %+v", m)
	}

	// 4. Legacy v0.4.0 catalog.json without cachedSecurity/cachedOfficial loads cleanly with zero errors.
	legacyCatalogJSON := `{
  "entries": {
    "model:Qwen/Qwen3-0.6B-FP8": {
      "manifest": {
        "schema_version": "openface.manifest.v1",
        "repo_id": "Qwen/Qwen3-0.6B-FP8",
        "repo_type": "model",
        "revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
        "license": "Apache-2.0",
        "tier": 0,
        "total_size_bytes": 1078885538,
        "infohash_v2": "` + ihLegacyCLI + `",
        "files": [{"path": "model.safetensors", "size_bytes": 1078885538, "sha256": "` + strings.Repeat("1", 64) + `"}]
      },
      "seeder_count": 3,
      "health": "vulnerable",
      "has_torrent_blob": true,
      "updated_at": "2026-11-01T00:00:00Z"
    }
  },
  "jobs": {}
}`
	if err := os.WriteFile(filepath.Join(catalogDir, "catalog.json"), []byte(legacyCatalogJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := catalog.NewStore(catalogDir)
	if err != nil {
		t.Fatalf("catalog.NewStore failed on legacy catalog.json: %v", err)
	}
	page := store.SearchPaginated(catalog.QueryFilters{Tier: -1, OfficialOnly: true, SafeOnly: true, Limit: 10})
	if page.Total != 1 || !page.Items[0].VerifiedOrg || page.Items[0].HasPickleFiles {
		t.Fatalf("unexpected legacy catalog search result: total=%d items=%+v", page.Total, page.Items)
	}
}

func TestUpgradeCompatLegacyCLIFlagAndCommandAliases(t *testing.T) {
	// 1. `--catalog` + `--rev` aliases in cmdPull behave identically to `--api` + `--revision`.
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	rev := strings.Repeat("a", 40)
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/alias-repo",
		RepoType:       "model",
		Revision:       rev,
		TotalSizeBytes: 64,
		InfoHashV2:     strings.Repeat("1", 64),
		Files:          []manifest.FileEntry{{Path: "config.json", SizeBytes: 64, SHA256: strings.Repeat("2", 64)}},
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	if err := m.Sign("alias-witness", priv); err != nil {
		t.Fatal(err)
	}
	entryJSON, _ := json.Marshal(catalog.Entry{HasTorrentBlob: true, Manifest: m})

	var seenHosts []string
	origTransport := http.DefaultTransport
	http.DefaultTransport = handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
		seenHosts = append(seenHosts, r.Host)
		if r.URL.Path == "/api/v1/repos/model/org/alias-repo" || r.URL.Path == "/api/v1/repos/model/org/alias-repo/revisions/"+rev {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(entryJSON)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/repos/model/org/alias-repo/revisions/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"revision not found"}`))
			return
		}
		http.NotFound(w, r)
	})
	t.Cleanup(func() { http.DefaultTransport = origTransport })

	// Using legacy --catalog and --rev with a mismatched 40-char rev returns exit code 44 identically to --api and --revision.
	otherRev := strings.Repeat("b", 40)
	errLegacy := cmdPull([]string{
		"--catalog-only", "--no-dht", "--http",
		"--catalog", "https://legacy-catalog.test",
		"--trusted-witnesses", pubHex,
		"--rev", otherRev,
		"org/alias-repo",
	})
	errModern := cmdPull([]string{
		"--catalog-only", "--no-dht", "--http",
		"--api", "https://modern-api.test",
		"--trusted-witnesses", pubHex,
		"--revision", otherRev,
		"org/alias-repo",
	})
	var ecLegacy, ecModern *exitCodeError
	if !errors.As(errLegacy, &ecLegacy) || !errors.As(errModern, &ecModern) || ecLegacy.code != 44 || ecModern.code != 44 {
		t.Fatalf("expected identical exit 44 for --catalog/--rev vs --api/--revision, got legacy=%v modern=%v", errLegacy, errModern)
	}
	if len(seenHosts) != 2 || seenHosts[0] != "legacy-catalog.test" || seenHosts[1] != "modern-api.test" {
		t.Fatalf("expected --catalog and --api to hit their respective hosts, got %v", seenHosts)
	}

	// 2. `--rev` and `--revision` in cmdPack produce identical canonical outputs.
	packSrc := t.TempDir()
	if err := os.WriteFile(filepath.Join(packSrc, "config.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	outRev := t.TempDir()
	outRevision := t.TempDir()
	if err := cmdPack([]string{"--dir", packSrc, "--repo", "org/pack-alias", "--rev", "deadbeef1234", "--out", outRev}); err != nil {
		t.Fatalf("cmdPack --rev failed: %v", err)
	}
	if err := cmdPack([]string{"--dir", packSrc, "--repo", "org/pack-alias", "--revision", "deadbeef1234", "--out", outRevision}); err != nil {
		t.Fatalf("cmdPack --revision failed: %v", err)
	}
	wantTorrent := "org--pack-alias@deadbeef1234.openface.torrent"
	b1, err := os.ReadFile(filepath.Join(outRev, wantTorrent))
	if err != nil {
		t.Fatalf("missing --rev torrent: %v", err)
	}
	b2, err := os.ReadFile(filepath.Join(outRevision, wantTorrent))
	if err != nil {
		t.Fatalf("missing --revision torrent: %v", err)
	}
	if string(b1) != string(b2) {
		t.Fatal("expected byte-identical torrents from --rev and --revision")
	}

	// 3. `--listen-port` alias in `seed on`, `cross-seed`, and `seed-hf-cache` parses identically to `--port`.
	homeListen := t.TempDir()
	homePort := t.TempDir()
	// Invalid port > 65535 fails identically for both aliases without spawning a daemon!
	errLP := cmdSeedOn([]string{"--home", homeListen, "--listen-port", "70000"})
	errP := cmdSeedOn([]string{"--home", homePort, "--port", "70000"})
	if errLP == nil || errP == nil || errLP.Error() != errP.Error() {
		t.Fatalf("expected identical validation error for --listen-port vs --port in seed on, got %v vs %v", errLP, errP)
	}
	// In cross-seed, both --listen-port and --port + --catalog parse identically before missing-dir error.
	errCS1 := cmdCrossSeed([]string{"--catalog", "https://legacy.test", "--listen-port", "6899"})
	errCS2 := cmdCrossSeed([]string{"--api", "https://legacy.test", "--port", "6899"})
	if errCS1 == nil || errCS2 == nil || errCS1.Error() != errCS2.Error() {
		t.Fatalf("expected identical parse path for cross-seed --catalog/--listen-port vs --api/--port, got %v vs %v", errCS1, errCS2)
	}
	// In seed-hf-cache, --listen-port and --port parse identically with --dry-run on an empty cache dir.
	emptyCache := t.TempDir()
	if err := cmdSeedHFCache([]string{"--cache-dir", emptyCache, "--listen-port", "6891", "--dry-run"}); err != nil {
		t.Fatalf("seed-hf-cache --listen-port failed: %v", err)
	}
	if err := cmdSeedHFCache([]string{"--dir", emptyCache, "--port", "6891", "--dry-run"}); err != nil {
		t.Fatalf("seed-hf-cache --port failed: %v", err)
	}

	// 4. `update` and `upgrade` both dispatch to cmdUpdate and accept --check --version identically,
	//    and both appear in shell completion tables.
	if err := cmdUpdate([]string{"--check", "--version", "v0.4.3"}); err != nil {
		t.Fatalf("cmdUpdate --check --version failed: %v", err)
	}
	if _, hasUpdate := completionSubcommandFlags["update"]; !hasUpdate {
		t.Fatal("missing update command in completionSubcommandFlags")
	}
	if _, hasUpgrade := completionSubcommandFlags["upgrade"]; !hasUpgrade {
		t.Fatal("missing upgrade command alias in completionSubcommandFlags")
	}
	// Verify main.go switch routes both "update" and "upgrade" to cmdUpdate.
	mainSrc, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	if !strings.Contains(string(mainSrc), `case "update", "upgrade":`) {
		t.Fatal("main.go switch must route both update and upgrade aliases to cmdUpdate")
	}
}

func mustJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
