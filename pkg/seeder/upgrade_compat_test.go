package seeder

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

func TestUpgradeCompatV040V042SeederStateStatsAndDustSelfHeal(t *testing.T) {
	dataDir := t.TempDir()

	ihLegacyFull := strings.Repeat("a", 64)
	ihNormalFull := strings.Repeat("b", 64)
	ihNormalSlice := strings.Repeat("c", 64)
	ihDustTokenizer := strings.Repeat("d", 64)
	ihDustReadme := strings.Repeat("e", 64)

	// 1. Seed stable peer_id and pre-existing weight files on disk to verify zero collateral deletion
	//    or re-download of real full/slice archives during upgrade.
	if err := os.WriteFile(filepath.Join(dataDir, "peer_id"), []byte("volunteer-v040-node-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	realWeights := map[string][]byte{
		filepath.Join(dataDir, "swarm", "Qwen--Qwen3-0.6B-FP8@rev040", "model.safetensors"):                    []byte("legacy-v040-full-weights"),
		filepath.Join(dataDir, "swarm", "meta-llama--Llama-3.1-8B@rev041", "model-00001-of-00004.safetensors"): []byte("normal-v041-full-weights"),
		filepath.Join(dataDir, "swarm", "deepseek-ai--DeepSeek-R1@rev041", "model-00001-of-00016.safetensors"): []byte("normal-v041-slice-weights"),
	}
	for p, payload := range realWeights {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, payload, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 2. Write local manifest for the >=1 GiB archive whose legacy partial slot only holds a 20 MiB dust slice (<32 MiB).
	manifestDir := filepath.Join(dataDir, "manifests")
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dustManifestRaw, err := json.Marshal(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/huge-model-dust",
		RepoType:       "model",
		Revision:       "rev041dust",
		InfoHashV2:     ihDustTokenizer,
		TotalSizeBytes: 45 << 30, // 45 GiB
		Files: []manifest.FileEntry{
			{Path: "model-00001-of-00002.safetensors", SizeBytes: 45<<30 - (20 << 20)},
			{Path: "tokenizer.json", SizeBytes: 20 << 20},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(manifestDir, safeArtifactNameWithHash("org/huge-model-dust", "", ihDustTokenizer)+".manifest.json"),
		dustManifestRaw,
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	// 3. Write realistic v0.4.0 / v0.4.1 / v0.4.2 seeder_state.json fixture containing:
	//    - legacy full entry omitting "full", "tier", "endangered", "rescued", "dht_record"
	//    - normal full archive (Tier 0, rescued)
	//    - normal 8 GiB partial slice archive
	//    - legacy dust-slice entry (<32 MiB on 45 GiB archive)
	//    - legacy tiny README dust-slice entry (<1 MiB)
	const (
		legacyFullSize  int64 = 1_078_885_538
		normalFullSize  int64 = 16_000_000_000
		normalSliceSize int64 = 8_589_934_592
	)
	legacyStateJSON := `[
  {
    "repo_id": "Qwen/Qwen3-0.6B-FP8",
    "repo_type": "model",
    "infohash_v2": "` + ihLegacyFull + `",
    "torrent_name": "Qwen--Qwen3-0.6B-FP8@rev040",
    "size_bytes": 1078885538,
    "adopted_at": "2026-10-01T10:00:00Z"
  },
  {
    "repo_id": "meta-llama/Llama-3.1-8B",
    "repo_type": "model",
    "infohash_v1": "` + strings.Repeat("1", 40) + `",
    "infohash_v2": "` + ihNormalFull + `",
    "torrent_name": "meta-llama--Llama-3.1-8B@rev041",
    "magnet_uri": "magnet:?xt=urn:btmh:1220` + ihNormalFull + `",
    "size_bytes": 16000000000,
    "full": true,
    "tier": 0,
    "rescued": true,
    "adopted_at": "2026-10-15T12:00:00Z"
  },
  {
    "repo_id": "deepseek-ai/DeepSeek-R1",
    "repo_type": "model",
    "infohash_v2": "` + ihNormalSlice + `",
    "torrent_name": "deepseek-ai--DeepSeek-R1@rev041",
    "size_bytes": 8589934592,
    "full": false,
    "slices": ["s00"],
    "slice_files": ["model-00001-of-00016.safetensors"],
    "tier": 0,
    "endangered": true,
    "adopted_at": "2026-11-01T08:30:00Z"
  },
  {
    "repo_id": "org/huge-model-dust",
    "repo_type": "model",
    "infohash_v2": "` + ihDustTokenizer + `",
    "torrent_name": "org--huge-model-dust@rev041dust",
    "size_bytes": 20971520,
    "full": false,
    "slices": ["s01"],
    "slice_files": ["tokenizer.json"],
    "adopted_at": "2026-11-10T09:00:00Z"
  },
  {
    "repo_id": "org/readme-dust",
    "repo_type": "model",
    "infohash_v2": "` + ihDustReadme + `",
    "torrent_name": "org--readme-dust@rev042",
    "size_bytes": 512,
    "full": false,
    "slices": ["s09"],
    "slice_files": ["README.md"],
    "adopted_at": "2026-11-11T09:00:00Z"
  }
]`
	if err := os.WriteFile(filepath.Join(dataDir, "seeder_state.json"), []byte(legacyStateJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	// 4. Write realistic v0.4.1/v0.4.2 seeder_stats.json (version: 1) with lifetime bytes and starter milestones.
	earnedHello := time.Date(2026, 10, 1, 10, 5, 0, 0, time.UTC)
	earnedFirst := time.Date(2026, 10, 1, 11, 0, 0, 0, time.UTC)
	earned100GB := time.Date(2026, 11, 5, 18, 20, 0, 0, time.UTC)
	earnedGuardian := time.Date(2026, 10, 15, 12, 10, 0, 0, time.UTC)

	legacyStatsJSON := `{
  "version": 1,
  "started_at": "2026-10-01T10:00:00Z",
  "updated_at": "2026-12-13T23:00:00Z",
  "lifetime_uploaded": 250000000000,
  "lifetime_downloaded": 42000000000,
  "daily": {
    "2026-12-07": {"uploaded": 30000000000, "downloaded": 1000000000},
    "2026-12-08": {"uploaded": 35000000000, "downloaded": 0},
    "2026-12-09": {"uploaded": 40000000000, "downloaded": 0},
    "2026-12-10": {"uploaded": 30000000000, "downloaded": 0},
    "2026-12-11": {"uploaded": 35000000000, "downloaded": 0},
    "2026-12-12": {"uploaded": 40000000000, "downloaded": 0},
    "2026-12-13": {"uploaded": 40000000000, "downloaded": 0}
  },
  "earned_milestones": {
    "hello_swarm": "2026-10-01T10:05:00Z",
    "first_seed": "2026-10-01T11:00:00Z",
    "club_100gb": "2026-11-05T18:20:00Z",
    "quiet_guardian": "2026-10-15T12:10:00Z"
  }
}`
	if err := os.WriteFile(filepath.Join(dataDir, statsFilename), []byte(legacyStatsJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	// 5. Boot Daemon against the legacy data directory (simulating in-place upgrade).
	d, err := NewDaemon(Config{
		DataDir:       dataDir,
		StorageBudget: 100_000_000_000,
	})
	if err != nil {
		t.Fatalf("NewDaemon failed loading legacy v0.4.x state/stats: %v", err)
	}
	defer d.Close()

	// (a) Peer ID preserved and zero load errors.
	if d.cfg.PeerID != "volunteer-v040-node-1" {
		t.Fatalf("expected peer_id preserved, got %q", d.cfg.PeerID)
	}

	// (c) Dust-only partial slots self-healed while real full & slice archives remain untouched!
	if _, exists := d.adopted[ihDustTokenizer]; exists {
		t.Fatal("expected <32 MiB tokenizer dust slice on 45 GiB archive to self-heal on startup")
	}
	if _, exists := d.adopted[ihDustReadme]; exists {
		t.Fatal("expected tiny README dust slice to self-heal on startup")
	}
	if len(d.adopted) != 3 {
		t.Fatalf("expected 3 real archives preserved after dust self-heal, got %d", len(d.adopted))
	}

	recLegacy, ok := d.adopted[ihLegacyFull]
	if !ok || !recLegacy.Full || recLegacy.SizeBytes != legacyFullSize {
		t.Fatalf("legacy v0.4.0 full entry not migrated cleanly: ok=%v rec=%+v", ok, recLegacy)
	}
	recFull, ok := d.adopted[ihNormalFull]
	if !ok || !recFull.Full || !recFull.Rescued || recFull.Tier == nil || *recFull.Tier != 0 || recFull.SizeBytes != normalFullSize {
		t.Fatalf("normal full entry altered on upgrade: ok=%v rec=%+v", ok, recFull)
	}
	recSlice, ok := d.adopted[ihNormalSlice]
	if !ok || recSlice.Full || len(recSlice.Slices) != 1 || recSlice.Slices[0] != "s00" ||
		len(recSlice.SliceFiles) != 1 || recSlice.SliceFiles[0] != "model-00001-of-00016.safetensors" ||
		recSlice.SizeBytes != normalSliceSize {
		t.Fatalf("normal slice entry altered on upgrade: ok=%v rec=%+v", ok, recSlice)
	}
	wantUsed := legacyFullSize + normalFullSize + normalSliceSize
	if d.usedBytes != wantUsed {
		t.Fatalf("usedBytes=%d want %d (dust bytes must be freed)", d.usedBytes, wantUsed)
	}

	// On-disk weights remain completely untouched (zero re-download / zero deletion).
	for p, want := range realWeights {
		got, rerr := os.ReadFile(p)
		if rerr != nil || string(got) != string(want) {
			t.Fatalf("real weight file %s was damaged/removed on upgrade: err=%v got=%q", p, rerr, string(got))
		}
	}

	// Persisted seeder_state.json on disk reflects self-healed state (3 real entries, 0 dust).
	rawStateAfter, err := os.ReadFile(filepath.Join(dataDir, "seeder_state.json"))
	if err != nil {
		t.Fatalf("read persisted seeder_state.json: %v", err)
	}
	var persistedAfter []adoptedRepo
	if err := json.Unmarshal(rawStateAfter, &persistedAfter); err != nil {
		t.Fatalf("unmarshal persisted seeder_state.json: %v", err)
	}
	if len(persistedAfter) != 3 {
		t.Fatalf("expected 3 persisted entries after dust self-heal, got %d", len(persistedAfter))
	}

	// (b) Lifetime upload bytes, daily history, and earned starter milestones 100% preserved!
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	sum := d.stats.Summary(now)
	if sum.LifetimeUploaded != 250_000_000_000 || sum.LifetimeDownloaded != 42_000_000_000 {
		t.Fatalf("lifetime counters lost on upgrade: up=%d down=%d", sum.LifetimeUploaded, sum.LifetimeDownloaded)
	}
	if sum.ActiveDays != 7 {
		t.Fatalf("expected 7 active days preserved, got %d", sum.ActiveDays)
	}
	wantMilestones := map[string]time.Time{
		"hello_swarm":    earnedHello,
		"first_seed":     earnedFirst,
		"club_100gb":     earned100GB,
		"quiet_guardian": earnedGuardian,
	}
	for id, wantTS := range wantMilestones {
		gotTS, ok := sum.PersistedEarned[id]
		if !ok || !gotTS.Equal(wantTS) {
			t.Fatalf("milestone %q not preserved verbatim: ok=%v got=%v want=%v", id, ok, gotTS, wantTS)
		}
	}

	// Simulate post-upgrade upload increment + milestone re-evaluation + graceful Close flush.
	d.stats.RecordSessionCounters(now, 10_000_000, 0, 3, 2, d.usedBytes)
	tier0, endangered, rescued := countAdoptedBadges(d.adopted)
	d.stats.RecordMilestones(now, len(d.adopted), tier0, endangered, rescued)
	d.Close()

	reloadedSum, ok := ReadStatsSummary(dataDir, now)
	if !ok {
		t.Fatal("ReadStatsSummary failed after upgrade flush")
	}
	if reloadedSum.LifetimeUploaded != 250_010_000_000 {
		t.Fatalf("expected lifetime uploaded 250_010_000_000 after post-upgrade flush, got %d", reloadedSum.LifetimeUploaded)
	}
	for id, wantTS := range wantMilestones {
		gotTS, ok := reloadedSum.PersistedEarned[id]
		if !ok || !gotTS.Equal(wantTS) {
			t.Fatalf("milestone %q timestamp overwritten after post-upgrade flush: got=%v want=%v", id, gotTS, wantTS)
		}
	}
	// Newly satisfied starter milestones (dependable_7d, first_rescue) are also recorded cleanly.
	if _, ok := reloadedSum.PersistedEarned["first_rescue"]; !ok {
		t.Fatal("expected first_rescue milestone to be awarded for rescued archive")
	}
}

func TestUpgradeCompatV040V042LegacyCatalogJSON(t *testing.T) {
	dir := t.TempDir()
	ihOfficial := strings.Repeat("2", 64)
	ihRisky := strings.Repeat("3", 64)

	// Realistic legacy v0.4.0/v0.4.1 catalog.json without cachedSecurity/cachedOfficial
	// and with legacy entry omitting manifest.security fields (reconstructed on load).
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
        "piece_length": 4194304,
        "infohash_v1": "` + strings.Repeat("a", 40) + `",
        "infohash_v2": "` + ihOfficial + `",
        "magnet_uri": "magnet:?xt=urn:btmh:1220` + ihOfficial + `",
        "files": [
          {"path": "config.json", "size_bytes": 1024, "sha256": "` + strings.Repeat("1", 64) + `"},
          {"path": "model.safetensors", "size_bytes": 1078884514, "sha256": "` + strings.Repeat("2", 64) + `"}
        ],
        "created_at": "2026-10-01T00:00:00Z"
      },
      "seeder_count": 4,
      "health": "vulnerable",
      "has_torrent_blob": true,
      "updated_at": "2026-11-01T00:00:00Z"
    },
    "model:community-user/legacy-pickle-model": {
      "manifest": {
        "schema_version": "openface.manifest.v1",
        "repo_id": "community-user/legacy-pickle-model",
        "repo_type": "model",
        "revision": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
        "license": "MIT",
        "tier": 2,
        "total_size_bytes": 2048000,
        "piece_length": 262144,
        "infohash_v2": "` + ihRisky + `",
        "files": [
          {"path": "modeling_custom.py", "size_bytes": 4096, "sha256": "` + strings.Repeat("3", 64) + `"},
          {"path": "pytorch_model.bin", "size_bytes": 2043904, "sha256": "` + strings.Repeat("4", 64) + `"}
        ],
        "created_at": "2026-10-02T00:00:00Z"
      },
      "seeder_count": 1,
      "health": "endangered",
      "has_torrent_blob": true,
      "updated_at": "2026-11-02T00:00:00Z"
    }
  },
  "jobs": {}
}`
	if err := os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(legacyCatalogJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := catalog.NewStore(dir)
	if err != nil {
		t.Fatalf("catalog.NewStore failed on legacy v0.4.x catalog.json: %v", err)
	}

	// OfficialOnly + SafeOnly must accurately classify legacy entries using freshly populated cachedSecurity/cachedOfficial!
	safeOfficial := store.SearchPaginated(catalog.QueryFilters{
		Tier:         -1,
		OfficialOnly: true,
		SafeOnly:     true,
		Slim:         true,
		Limit:        10,
	})
	if safeOfficial.Total != 1 || len(safeOfficial.Items) != 1 {
		t.Fatalf("expected 1 safe official entry from legacy catalog.json, got total=%d len=%d", safeOfficial.Total, len(safeOfficial.Items))
	}
	if safeOfficial.Items[0].Manifest.RepoID != "Qwen/Qwen3-0.6B-FP8" || !safeOfficial.Items[0].VerifiedOrg || safeOfficial.Items[0].HasPickleFiles || safeOfficial.Items[0].HasPythonCode || safeOfficial.Items[0].FileCount != 2 {
		t.Fatalf("unexpected official entry metadata: %+v", safeOfficial.Items[0])
	}

	// Unfiltered search must accurately flag legacy pickle + .py files on the community entry!
	riskyPage := store.SearchPaginated(catalog.QueryFilters{
		Query: "legacy-pickle-model",
		Tier:  -1,
		Limit: 10,
	})
	if riskyPage.Total != 1 || len(riskyPage.Items) != 1 {
		t.Fatalf("expected 1 risky community entry, got total=%d", riskyPage.Total)
	}
	risky := riskyPage.Items[0]
	if risky.VerifiedOrg || !risky.HasPickleFiles || !risky.HasPythonCode || len(risky.PythonFiles) != 1 || risky.PythonFiles[0] != "modeling_custom.py" {
		t.Fatalf("legacy security audit was not reconstructed on catalog load: %+v", risky)
	}

	if err := store.Flush(); err != nil {
		t.Fatalf("catalog.Store.Flush after legacy load failed: %v", err)
	}
}
