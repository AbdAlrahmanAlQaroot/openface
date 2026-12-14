package catalog

import (
	"testing"

	"github.com/openface-ai/openface/pkg/manifest"
)

func TestExploreOrgFormatAndSizeFilters(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	mustUpsert := func(m manifest.Manifest) {
		t.Helper()
		if _, err := store.UpsertManifest(m, nil); err != nil {
			t.Fatalf("UpsertManifest(%s): %v", m.RepoID, err)
		}
	}

	mustUpsert(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "unsloth/Qwen4-35B-A3B-GGUF",
		RepoType:       "model",
		Revision:       "aaa111",
		InfoHashV2:     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		TotalSizeBytes: 22_000_000_000,
		Tier:           1,
		Tags:           []string{"gguf", "qwen"},
		Files: []manifest.FileEntry{
			{Path: "Qwen4-35B-A3B-Q4_K_M.gguf", SizeBytes: 22_000_000_000},
		},
	})
	mustUpsert(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen3-VL-8B-Instruct",
		RepoType:       "model",
		Revision:       "bbb222",
		InfoHashV2:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		TotalSizeBytes: 16_000_000_000,
		Tier:           1,
		Tags:           []string{"safetensors", "vision"},
		Files: []manifest.FileEntry{
			{Path: "model-00001-of-00004.safetensors", SizeBytes: 4_000_000_000},
		},
	})
	mustUpsert(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "HuggingFaceFW/fineweb-2",
		RepoType:       "dataset",
		Subset:         "eng_Latn",
		Revision:       "ccc333",
		InfoHashV2:     "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		TotalSizeBytes: 240_000_000_000,
		Tier:           0,
		Files: []manifest.FileEntry{
			{Path: "data/eng_Latn/train/000_00000.parquet", SizeBytes: 240_000_000_000},
		},
	})

	// Org filter
	res := store.SearchPaginated(QueryFilters{Org: "qwen", Tier: -1})
	if res.Total != 1 || res.Items[0].Manifest.RepoID != "Qwen/Qwen3-VL-8B-Instruct" {
		t.Fatalf("org filter expected Qwen/Qwen3-VL-8B-Instruct, got %d items", res.Total)
	}

	// Format=gguf
	res = store.SearchPaginated(QueryFilters{Format: "gguf", Tier: -1})
	if res.Total != 1 || res.Items[0].Manifest.RepoID != "unsloth/Qwen4-35B-A3B-GGUF" {
		t.Fatalf("gguf filter expected 1 item, got %d", res.Total)
	}

	// Format=multimodal
	res = store.SearchPaginated(QueryFilters{Format: "multimodal", Tier: -1})
	if res.Total != 1 || res.Items[0].Manifest.RepoID != "Qwen/Qwen3-VL-8B-Instruct" {
		t.Fatalf("multimodal filter expected 1 item, got %d", res.Total)
	}

	// Format=parquet
	res = store.SearchPaginated(QueryFilters{Format: "parquet", Tier: -1})
	if res.Total != 1 || res.Items[0].Manifest.RepoID != "HuggingFaceFW/fineweb-2" {
		t.Fatalf("parquet filter expected 1 item, got %d", res.Total)
	}

	// Size bucket (50GB..250GB)
	res = store.SearchPaginated(QueryFilters{MinBytes: 50_000_000_000, MaxBytes: 250_000_000_000, Tier: -1})
	if res.Total != 1 || res.Items[0].Manifest.RepoID != "HuggingFaceFW/fineweb-2" {
		t.Fatalf("size range expected 1 item (240GB), got %d", res.Total)
	}
}

func TestSearchBoostsOfficialAndSafeOverUnverifiedCustomCode(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	mustUpsert := func(m manifest.Manifest) {
		t.Helper()
		m.SchemaVersion = manifest.SchemaVersion
		m.Security = manifest.AuditSecurity(m.Files)
		if _, err := store.UpsertManifest(m, nil); err != nil {
			t.Fatalf("UpsertManifest(%s): %v", m.RepoID, err)
		}
	}

	// Alphabetically earlier unverified forks with custom .py code and pickle weights
	mustUpsert(manifest.Manifest{
		RepoID:         "aa-unverified/Qwen-Uncensored-CustomPy",
		RepoType:       "model",
		Revision:       "111111",
		InfoHashV2:     "1111111111111111111111111111111111111111111111111111111111111111",
		TotalSizeBytes: 5_000_000_000,
		Tier:           2,
		Files: []manifest.FileEntry{
			{Path: "modeling_qwen.py", SizeBytes: 4096},
			{Path: "model.safetensors", SizeBytes: 5_000_000_000},
		},
	})
	mustUpsert(manifest.Manifest{
		RepoID:         "ab-unverified/Qwen-Pickle-Fork",
		RepoType:       "model",
		Revision:       "222222",
		InfoHashV2:     "2222222222222222222222222222222222222222222222222222222222222222",
		TotalSizeBytes: 5_000_000_000,
		Tier:           2,
		Files: []manifest.FileEntry{
			{Path: "pytorch_model.bin", SizeBytes: 5_000_000_000},
		},
	})
	mustUpsert(manifest.Manifest{
		RepoID:         "ac-unverified/Qwen-Clean-Fork",
		RepoType:       "model",
		Revision:       "333333",
		InfoHashV2:     "3333333333333333333333333333333333333333333333333333333333333333",
		TotalSizeBytes: 5_000_000_000,
		Tier:           2,
		Files: []manifest.FileEntry{
			{Path: "model.safetensors", SizeBytes: 5_000_000_000},
		},
	})
	// Official Qwen SafeTensors archive (alphabetically AFTER aa-/ab-/ac-)
	mustUpsert(manifest.Manifest{
		RepoID:         "Qwen/Qwen3-32B",
		RepoType:       "model",
		Revision:       "444444",
		InfoHashV2:     "4444444444444444444444444444444444444444444444444444444444444444",
		TotalSizeBytes: 64_000_000_000,
		Tier:           0,
		Files: []manifest.FileEntry{
			{Path: "model.safetensors", SizeBytes: 64_000_000_000},
		},
	})

	res := store.SearchPaginated(QueryFilters{Query: "Qwen", Tier: -1})
	if res.Total != 4 {
		t.Fatalf("expected 4 results for Qwen, got %d", res.Total)
	}
	if res.Items[0].Manifest.RepoID != "Qwen/Qwen3-32B" {
		t.Fatalf("expected official SafeTensors repo Qwen/Qwen3-32B first, got %q (order: %s, %s, %s, %s)",
			res.Items[0].Manifest.RepoID,
			res.Items[0].Manifest.RepoID,
			res.Items[1].Manifest.RepoID,
			res.Items[2].Manifest.RepoID,
			res.Items[3].Manifest.RepoID,
		)
	}
	if res.Items[1].Manifest.RepoID != "ac-unverified/Qwen-Clean-Fork" {
		t.Fatalf("expected clean fork second ahead of custom .py and pickle forks, got %q", res.Items[1].Manifest.RepoID)
	}
	// OfficialOnly filter returns exclusively official org repos
	off := store.SearchPaginated(QueryFilters{Query: "Qwen", OfficialOnly: true, Tier: -1})
	if off.Total != 1 || off.Items[0].Manifest.RepoID != "Qwen/Qwen3-32B" {
		t.Fatalf("expected OfficialOnly=true to return only Qwen/Qwen3-32B, got %d items", off.Total)
	}
}

func TestEndangeredSortPrioritizesModelsOverDatasets(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mustUpsert := func(m manifest.Manifest) {
		m.SchemaVersion = manifest.SchemaVersion
		if _, err := store.UpsertManifest(m, nil); err != nil {
			t.Fatalf("UpsertManifest %s: %v", m.RepoID, err)
		}
	}
	// Dataset sorts alphabetically BEFORE model ("AA-Org" < "ZZ-Org"), same Tier & SeederCount.
	mustUpsert(manifest.Manifest{
		RepoID:         "AA-Org/huge-dataset",
		RepoType:       "dataset",
		Revision:       "111111",
		InfoHashV2:     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		TotalSizeBytes: 50_000_000_000,
		Tier:           0,
	})
	mustUpsert(manifest.Manifest{
		RepoID:         "ZZ-Org/frontier-model",
		RepoType:       "model",
		Revision:       "222222",
		InfoHashV2:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		TotalSizeBytes: 50_000_000_000,
		Tier:           0,
	})

	items := store.Search(QueryFilters{Tier: -1, SortBy: "endangered"})
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	if items[0].Manifest.RepoType != "model" || items[0].Manifest.RepoID != "ZZ-Org/frontier-model" {
		t.Fatalf("expected model to outrank dataset at equal tier/seeders, got %s/%s first",
			items[0].Manifest.RepoType, items[0].Manifest.RepoID)
	}
}
