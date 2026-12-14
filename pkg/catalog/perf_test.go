package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func makePerfTestEntry(t testing.TB, store *Store, repoType, repoID, subset, rev string, tier int, files []manifest.FileEntry, priv []byte) *Entry {
	t.Helper()
	packName := strings.ReplaceAll(repoID, "/", "--")
	if subset != "" {
		packName += "--" + subset
	}
	packName += "@" + rev
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "marker.txt",
			Size:    16,
			Open: func() (io.ReadCloser, error) {
				sum := sha256.Sum256([]byte(packName))
				return io.NopCloser(bytes.NewReader(sum[:16])), nil
			},
		},
	}, torrentpack.PackOptions{Name: packName})
	if err != nil {
		t.Fatalf("PackStream(%s): %v", packName, err)
	}
	var total int64
	for _, f := range files {
		total += f.SizeBytes
	}
	if total == 0 {
		total = pack.TotalBytes
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       repoType,
		Revision:       rev,
		Subset:         subset,
		License:        "Apache-2.0",
		Tier:           tier,
		Tags:           []string{"llm", "openface"},
		Summary:        "Benchmark and parity entry for " + repoID,
		TotalSizeBytes: total,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
		Files:          files,
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	if priv != nil {
		if err := m.Sign("witness-perf", priv); err != nil {
			t.Fatalf("Sign(%s): %v", repoID, err)
		}
	}
	e, err := store.UpsertManifest(m, pack.TorrentBytes)
	if err != nil {
		t.Fatalf("UpsertManifest(%s): %v", repoID, err)
	}
	return e
}

func TestSearchPaginatedParitySlimDedupeAndCachedMeta(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(pub): true}

	// Official safe multi-subset dataset with slices and DHTRecord.
	filesA := []manifest.FileEntry{
		{Path: "data/part-000.parquet", SizeBytes: 12_000_000_000},
		{Path: "data/part-001.parquet", SizeBytes: 12_000_000_000},
	}
	eSub1 := makePerfTestEntry(t, store, "dataset", "HuggingFaceFW/fineweb-2", "eng_Latn", "rev1", 0, filesA, priv)
	_ = makePerfTestEntry(t, store, "dataset", "HuggingFaceFW/fineweb-2", "fra_Latn", "rev1", 0, filesA, priv)

	rec, err := dhtkeep.SignManifest(eSub1.Manifest, priv, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertDHTRecord("dataset", "HuggingFaceFW/fineweb-2", "eng_Latn", rec, trusted); err != nil {
		t.Fatal(err)
	}

	// Unverified-org model with custom Python code + pickle weights (no stored SecurityAudit — exercises EffectiveSecurity scan).
	_ = makePerfTestEntry(t, store, "model", "community-user/risky-model", "", "rev1", 2, []manifest.FileEntry{
		{Path: "modeling_custom.py", SizeBytes: 4096},
		{Path: "pytorch_model.bin", SizeBytes: 1_000_000},
	}, priv)

	// Verify cached metadata is NOT serialized into catalog.json.
	rawJSON, err := os.ReadFile(filepath.Join(dir, "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), "cachedSecurity") || strings.Contains(string(rawJSON), "cachedOfficial") || strings.Contains(string(rawJSON), "cachedReady") {
		t.Fatalf("catalog.json must not serialize internal cache fields")
	}

	// Reload from disk to verify load() populates cachedSecurity, cachedOfficial, and byRepoKey.
	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Slim=true without IncludeSlices: strips Files, DHTRecord, SliceHealth.Slices while preserving FileCount & summary counts.
	slimPage := reloaded.SearchPaginated(QueryFilters{
		RepoType:    "dataset",
		Tier:        -1,
		Slim:        true,
		DedupeRepos: true,
		SortBy:      "relevance",
		Limit:       10,
	})
	if slimPage.Total != 1 || len(slimPage.Items) != 1 {
		t.Fatalf("expected 1 deduped dataset, got total=%d len=%d", slimPage.Total, len(slimPage.Items))
	}
	it := slimPage.Items[0]
	if it.SubsetCount != 2 {
		t.Fatalf("expected deduped SubsetCount=2, got %d", it.SubsetCount)
	}
	if it.FileCount != 2 || len(it.Manifest.Files) != 0 {
		t.Fatalf("expected Slim to preserve FileCount=2 and strip Manifest.Files, got fileCount=%d files=%d", it.FileCount, len(it.Manifest.Files))
	}
	if it.DHTRecord != nil {
		t.Fatalf("expected Slim to strip DHTRecord")
	}
	if it.SliceHealth == nil || it.SliceHealth.TotalSlices != 2 || len(it.SliceHealth.Slices) != 0 {
		t.Fatalf("expected Slim to preserve SliceHealth summary (TotalSlices=2) and strip Slices, got %+v", it.SliceHealth)
	}
	if !it.VerifiedOrg {
		t.Fatalf("expected HuggingFaceFW to be VerifiedOrg=true")
	}

	// Verify DedupeRepos did NOT mutate shared stored Entry.SubsetCount!
	reloaded.mu.RLock()
	for k, rawE := range reloaded.entries {
		if rawE.SubsetCount != 0 {
			reloaded.mu.RUnlock()
			t.Fatalf("shared stored entry %s had SubsetCount mutated to %d during SearchPaginated", k, rawE.SubsetCount)
		}
	}
	reloaded.mu.RUnlock()

	// 2. Slim=true WITH IncludeSlices=true preserves SliceHealth.Slices while stripping Files/DHTRecord.
	slimSlices := reloaded.SearchPaginated(QueryFilters{
		RepoType:      "dataset",
		Tier:          -1,
		Slim:          true,
		IncludeSlices: true,
		Limit:         10,
	})
	if len(slimSlices.Items) != 2 || slimSlices.Items[0].SliceHealth == nil || len(slimSlices.Items[0].SliceHealth.Slices) != 2 {
		t.Fatalf("expected IncludeSlices=true to keep 2 slices, got %+v", slimSlices.Items[0].SliceHealth)
	}

	// 3. Full (Slim=false) preserves Files, DHTRecord, and SliceHealth.Slices.
	fullPage := reloaded.SearchPaginated(QueryFilters{
		Query:  "eng_Latn",
		Tier:   -1,
		Slim:   false,
		SortBy: "relevance",
		Limit:  10,
	})
	if len(fullPage.Items) != 1 || len(fullPage.Items[0].Manifest.Files) != 2 || fullPage.Items[0].DHTRecord == nil || fullPage.Items[0].DHTRecord.Seq != 3 {
		t.Fatalf("full search did not preserve Files/DHTRecord: %+v", fullPage.Items)
	}

	// 4. SafeOnly=true excludes risky-model and keeps safe datasets.
	safePage := reloaded.SearchPaginated(QueryFilters{Tier: -1, SafeOnly: true, Limit: 10})
	if safePage.Total != 2 {
		t.Fatalf("expected 2 safe entries, got %d", safePage.Total)
	}
	riskyGot, ok := reloaded.Get("model", "community-user/risky-model")
	if !ok || !riskyGot.HasPickleFiles || !riskyGot.HasPythonCode || len(riskyGot.PythonFiles) != 1 || riskyGot.VerifiedOrg {
		t.Fatalf("cached security/official metadata mismatch on risky-model: %+v", riskyGot)
	}
}

func TestByRepoKeyIndexSyncAcrossUpsertDeleteReplaceAndReload(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(pub): true}

	// Insert two subsets of the same dataset.
	makePerfTestEntry(t, store, "dataset", "HuggingFaceFW/fineweb-2", "eng_Latn", "rev1", 0, nil, priv)
	makePerfTestEntry(t, store, "dataset", "HuggingFaceFW/fineweb-2", "deu_Latn", "rev1", 0, nil, priv)

	subs := store.ListRepoSubsets("dataset", "HuggingFaceFW/fineweb-2")
	if len(subs) != 2 {
		t.Fatalf("expected 2 subsets in byRepoKey, got %d", len(subs))
	}
	padMax, ok := store.MaxPadLengthForRepo("dataset", "HuggingFaceFW/fineweb-2", "rev1")
	if !ok || padMax <= 0 {
		t.Fatalf("expected verified MaxPadLengthForRepo, got padMax=%d ok=%v", padMax, ok)
	}
	if _, okWrongRev := store.MaxPadLengthForRepo("dataset", "HuggingFaceFW/fineweb-2", "other-rev"); okWrongRev {
		t.Fatalf("expected wrong revision to return ok=false")
	}

	// Replace existing subset (update rev1 -> rev2).
	makePerfTestEntry(t, store, "dataset", "HuggingFaceFW/fineweb-2", "eng_Latn", "rev2", 0, nil, priv)
	subs = store.ListRepoSubsets("dataset", "HuggingFaceFW/fineweb-2")
	if len(subs) != 2 {
		t.Fatalf("expected still 2 subsets after replacement (no duplicate pointers in byRepoKey), got %d", len(subs))
	}
	if _, okRev2 := store.MaxPadLengthForRepo("dataset", "HuggingFaceFW/fineweb-2", "rev2"); !okRev2 {
		t.Fatalf("expected rev2 to be found via byRepoKey after upsert replacement")
	}

	// Delete one subset -> 1 left.
	if del, err := store.Delete("dataset", "HuggingFaceFW/fineweb-2", "deu_Latn"); !del || err != nil {
		t.Fatalf("Delete failed: del=%v err=%v", del, err)
	}
	subs = store.ListRepoSubsets("dataset", "HuggingFaceFW/fineweb-2")
	if len(subs) != 1 || subs[0].Subset != "eng_Latn" {
		t.Fatalf("expected only eng_Latn after deleting deu_Latn, got %+v", subs)
	}

	// Export snapshot, import into mirror, then reconcile deletion of eng_Latn after adding another repo.
	makePerfTestEntry(t, store, "model", "Qwen/Qwen3-0.6B", "", "rev1", 0, nil, priv)
	snap1, err := store.ExportSnapshotJSONL()
	if err != nil {
		t.Fatal(err)
	}
	mirror, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if n, err := mirror.ImportSnapshotJSONLVerified(snap1, trusted, true, true); err != nil || n != 2 {
		t.Fatalf("mirror import failed: n=%d err=%v", n, err)
	}
	if len(mirror.ListRepoSubsets("dataset", "HuggingFaceFW/fineweb-2")) != 1 {
		t.Fatalf("mirror byRepoKey missing fineweb-2 after snapshot import")
	}

	// Delete fineweb-2 upstream and reconcile mirror.
	if _, err := store.Delete("dataset", "HuggingFaceFW/fineweb-2", "eng_Latn"); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.MaxPadLengthForRepo("dataset", "HuggingFaceFW/fineweb-2", ""); ok {
		t.Fatalf("expected deleted repo to disappear from MaxPadLengthForRepo")
	}
	snap2, err := store.ExportSnapshotJSONL()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mirror.ImportSnapshotJSONLVerified(snap2, trusted, true, true); err != nil {
		t.Fatal(err)
	}
	if len(mirror.ListRepoSubsets("dataset", "HuggingFaceFW/fineweb-2")) != 0 {
		t.Fatalf("mirror byRepoKey must purge reconciled removal")
	}
	if _, ok := mirror.MaxPadLengthForRepo("dataset", "HuggingFaceFW/fineweb-2", ""); ok {
		t.Fatalf("mirror MaxPadLengthForRepo must return false after reconciled removal")
	}
}

func TestPersistSnapshotSkipsStaleSequenceAndRaceFreeConcurrentAccess(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Deterministic stale-sequence write guard: writing seq2 then seq1 must NOT clobber seq2 on disk!
	_, err = store.UpsertManifest(manifest.Manifest{
		SchemaVersion: manifest.SchemaVersion,
		RepoID:        "Qwen/SeqTest",
		RepoType:      "model",
		Revision:      "rev1",
		Summary:       "version-1",
		InfoHashV2:    strings.Repeat("1", 64),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	seq1, snap1 := store.prepareSaveLocked(true)
	store.entries[entryKey("model", "Qwen/SeqTest")].Manifest.Summary = "version-2-newer"
	seq2, snap2 := store.prepareSaveLocked(true)
	store.mu.Unlock()

	if err := store.persistSnapshot(seq2, snap2); err != nil {
		t.Fatalf("persist seq2 failed: %v", err)
	}
	// Now attempt an out-of-order stale write of seq1: must be silently skipped!
	if err := store.persistSnapshot(seq1, snap1); err != nil {
		t.Fatalf("stale persist seq1 returned error: %v", err)
	}
	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := reloaded.Get("model", "Qwen/SeqTest")
	if !ok || got.Manifest.Summary != "version-2-newer" {
		t.Fatalf("stale write clobbered newer snapshot: ok=%v summary=%q", ok, got.Manifest.Summary)
	}

	// 2. Concurrent readers, writers, heartbeats, and Flush under -race.
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		id := g
		go func() {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				repo := fmt.Sprintf("Qwen/RaceModel-%d-%d", id, i%5)
				sum := fmt.Sprintf("summary-%d-%d", id, i)
				_, _ = store.UpsertManifest(manifest.Manifest{
					SchemaVersion: manifest.SchemaVersion,
					RepoID:        repo,
					RepoType:      "model",
					Revision:      "rev1",
					Summary:       sum,
					InfoHashV2:    fmt.Sprintf("%064x", id*100+i+1),
				}, nil)
				tier := i % 3
				_, _ = store.UpdateMetadata("model", repo, "", &tier, &sum)
				_ = store.SearchPaginated(QueryFilters{Query: "RaceModel", Tier: -1, Slim: true, DedupeRepos: true, Limit: 10})
				_, _ = store.MaxPadLengthForRepo("model", repo, "rev1")
				_ = store.ListRepoSubsets("model", repo)
				_ = store.Flush()
			}
		}()
	}
	wg.Wait()
	if err := store.Flush(); err != nil {
		t.Fatalf("final Flush failed: %v", err)
	}
}

func seedBenchmarkStore(b *testing.B, numRepos, filesPerRepo int) *Store {
	b.Helper()
	store, err := NewStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	store.mu.Lock()
	for i := 0; i < numRepos; i++ {
		org := "community-lab"
		if i%3 == 0 {
			org = "Qwen"
		} else if i%5 == 0 {
			org = "deepseek-ai"
		}
		repoType := "model"
		if i%4 == 0 {
			repoType = "dataset"
		}
		repoID := fmt.Sprintf("%s/model-%04d", org, i)
		files := make([]manifest.FileEntry, filesPerRepo)
		for f := 0; f < filesPerRepo; f++ {
			ext := ".safetensors"
			if i%10 == 0 && f == 0 {
				ext = ".py"
			} else if i%13 == 0 && f == 1 {
				ext = ".bin"
			}
			files[f] = manifest.FileEntry{
				Path:      fmt.Sprintf("shard-%04d%s", f, ext),
				SizeBytes: 512 << 20,
			}
		}
		ih2 := fmt.Sprintf("%064x", i+1)
		e := &Entry{
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         repoID,
				RepoType:       repoType,
				Revision:       "rev1",
				License:        "Apache-2.0",
				Tier:           i % 3,
				Tags:           []string{"qwen", "fp8", "instruct"},
				Summary:        fmt.Sprintf("High-performance benchmark model %d", i),
				TotalSizeBytes: int64(filesPerRepo) * (512 << 20),
				PieceLength:    16 << 20,
				InfoHashV1:     fmt.Sprintf("%040x", i+1),
				InfoHashV2:     ih2,
				Files:          files,
			},
			SeederCount:    i % 15,
			Health:         ClassifyHealth(i % 15),
			HasTorrentBlob: true,
			SliceHealth: &SliceHealth{
				TotalSlices:   8,
				CoveredSlices: 8,
				CoveragePct:   100,
				Slices: []SliceSpec{
					{SliceID: "s00", SizeBytes: 1 << 30, SeederCount: 2},
					{SliceID: "s01", SizeBytes: 1 << 30, SeederCount: 2},
				},
			},
			UpdatedAt: now.Add(-time.Duration(i) * time.Minute),
		}
		e.refreshCachedMeta()
		k := entryKey(repoType, repoID)
		store.entries[k] = e
	}
	store.rebuildRepoKeyIndexLocked()
	store.mu.Unlock()
	return store
}

func BenchmarkSearchPaginated(b *testing.B) {
	store := seedBenchmarkStore(b, 1000, 100)
	b.Run("RelevanceSlim25", func(b *testing.B) {
		f := QueryFilters{Query: "qwen", Tier: -1, Slim: true, SortBy: "relevance", Limit: 25, Offset: 0}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			res := store.SearchPaginated(f)
			if res.Count == 0 {
				b.Fatal("expected results")
			}
		}
	})
	b.Run("SizeDescSlim25", func(b *testing.B) {
		f := QueryFilters{Tier: -1, Slim: true, SortBy: "size_desc", Limit: 25, Offset: 0}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			res := store.SearchPaginated(f)
			if res.Count != 25 {
				b.Fatalf("expected 25 items, got %d", res.Count)
			}
		}
	})
	b.Run("EndangeredSlim25", func(b *testing.B) {
		f := QueryFilters{Tier: -1, VerifiedOnly: true, Slim: true, SortBy: "endangered", Limit: 25, Offset: 0}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			res := store.SearchPaginated(f)
			if res.Count != 25 {
				b.Fatalf("expected 25 items, got %d", res.Count)
			}
		}
	})
}

func BenchmarkMaxPadLengthForRepo(b *testing.B) {
	store := seedBenchmarkStore(b, 2000, 20)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		pad, ok := store.MaxPadLengthForRepo("model", "Qwen/model-0999", "rev1")
		if !ok || pad <= 0 {
			b.Fatalf("unexpected lookup result: pad=%d ok=%v", pad, ok)
		}
	}
}
