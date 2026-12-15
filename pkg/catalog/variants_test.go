package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func TestDetectArchiveFormat(t *testing.T) {
	cases := []struct {
		name  string
		entry *Entry
		want  string
	}{
		{
			name: "GGUF by file extension",
			entry: &Entry{Manifest: manifest.Manifest{
				RepoID:   "bartowski/Qwen_Qwen3-32B-Custom",
				RepoType: "model",
				Files:    []manifest.FileEntry{{Path: "Qwen3-32B-Q4_K_M.gguf", SizeBytes: 100}},
			}},
			want: FormatGGUF,
		},
		{
			name: "GGUF by repo suffix",
			entry: &Entry{Manifest: manifest.Manifest{
				RepoID:   "unsloth/DeepSeek-R1-GGUF",
				RepoType: "model",
			}},
			want: FormatGGUF,
		},
		{
			name: "MLX by org mlx-community even with safetensors files",
			entry: &Entry{Manifest: manifest.Manifest{
				RepoID:   "mlx-community/Qwen3-32B-4bit",
				RepoType: "model",
				Files:    []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 100}},
			}},
			want: FormatMLX,
		},
		{
			name: "MLX by tag",
			entry: &Entry{Manifest: manifest.Manifest{
				RepoID:   "apple/OpenELM-3B",
				RepoType: "model",
				Tags:     []string{"mlx"},
			}},
			want: FormatMLX,
		},
		{
			name: "NVFP4 by suffix",
			entry: &Entry{Manifest: manifest.Manifest{
				RepoID:   "nvidia/Llama-3.3-70B-Instruct-NVFP4",
				RepoType: "model",
				Files:    []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 100}},
			}},
			want: FormatNVFP4,
		},
		{
			name: "FP8 by suffix",
			entry: &Entry{Manifest: manifest.Manifest{
				RepoID:   "Qwen/Qwen3-32B-FP8",
				RepoType: "model",
				Files:    []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 100}},
			}},
			want: FormatFP8,
		},
		{
			name: "BF16 by tag",
			entry: &Entry{Manifest: manifest.Manifest{
				RepoID:   "Qwen/Qwen3-32B",
				RepoType: "model",
				Tags:     []string{"bf16", "safetensors"},
				Files:    []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 100}},
			}},
			want: FormatBF16,
		},
		{
			name: "AWQ by suffix",
			entry: &Entry{Manifest: manifest.Manifest{
				RepoID:   "Qwen/Qwen3-32B-AWQ",
				RepoType: "model",
				Files:    []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 100}},
			}},
			want: FormatAWQ,
		},
		{
			name: "GPTQ by suffix",
			entry: &Entry{Manifest: manifest.Manifest{
				RepoID:   "Qwen/Qwen2.5-7B-Instruct-GPTQ-Int4",
				RepoType: "model",
				Files:    []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 100}},
			}},
			want: FormatGPTQ,
		},
		{
			name: "EXL2 by suffix",
			entry: &Entry{Manifest: manifest.Manifest{
				RepoID:   "turboderp/Llama-3.3-70B-Instruct-4.0bpw-h6-exl2",
				RepoType: "model",
			}},
			want: FormatEXL2,
		},
		{
			name: "Dataset type overrides file format",
			entry: &Entry{Manifest: manifest.Manifest{
				RepoID:   "HuggingFaceFW/fineweb-2",
				RepoType: "dataset",
				Files:    []manifest.FileEntry{{Path: "data/000.parquet", SizeBytes: 100}},
			}},
			want: FormatDataset,
		},
		{
			name: "Plain Safetensors",
			entry: &Entry{Manifest: manifest.Manifest{
				RepoID:   "Qwen/Qwen3-32B",
				RepoType: "model",
				Files:    []manifest.FileEntry{{Path: "model-00001-of-00016.safetensors", SizeBytes: 100}},
			}},
			want: FormatSafetensors,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DetectArchiveFormat(tc.entry); got != tc.want {
				t.Fatalf("DetectArchiveFormat(%s) = %q, want %q", tc.entry.Manifest.RepoID, got, tc.want)
			}
		})
	}
}

func TestNormalizeModelFamilyAndBaseModelTags(t *testing.T) {
	qwenFamily := []string{
		"Qwen/Qwen3-32B",
		"Qwen/Qwen3-32B-FP8",
		"Qwen/Qwen3-32B-AWQ",
		"Qwen/Qwen3-32B-GPTQ-Int4",
		"bartowski/Qwen_Qwen3-32B-GGUF",
		"unsloth/Qwen3-32B-GGUF",
		"mlx-community/Qwen3-32B-MLX-4bit",
		"mlx-community/Qwen3-32B-MLX-8bit",
		"mlx-community/Qwen3-32B-4bit",
		"nvidia/Qwen3-32B-NVFP4",
		"RedHatAI/Qwen3-32B-FP8-dynamic",
		"turboderp/Qwen3-32B-4.0bpw-h6-exl2",
	}
	for _, id := range qwenFamily {
		if got := NormalizeFamilyName(id); got != "qwen3-32b" {
			t.Errorf("NormalizeFamilyName(%q) = %q, want %q", id, got, "qwen3-32b")
		}
	}

	llamaFamily := []string{
		"meta-llama/Llama-3.3-70B-Instruct",
		"bartowski/meta-llama_Llama-3.3-70B-Instruct-GGUF",
		"mlx-community/Llama-3.3-70B-Instruct-8bit",
		"nvidia/Llama-3.3-70B-Instruct-NVFP4",
		"RedHatAI/Llama-3.3-70B-Instruct-FP8-dynamic",
	}
	for _, id := range llamaFamily {
		if got := NormalizeFamilyName(id); got != "llama-3.3-70b-instruct" {
			t.Errorf("NormalizeFamilyName(%q) = %q, want %q", id, got, "llama-3.3-70b-instruct")
		}
	}

	// Distinct sizes, base vs instruct, and distinct checkpoints MUST NOT collide.
	if NormalizeFamilyName("Qwen/Qwen2.5-7B") == NormalizeFamilyName("Qwen/Qwen2.5-7B-Instruct") {
		t.Fatal("Qwen2.5-7B and Qwen2.5-7B-Instruct must not normalize to the same family")
	}
	if NormalizeFamilyName("unsloth/Qwen3-32B-Instruct-GGUF") != "qwen3-32b-instruct" {
		t.Fatalf("expected unsloth/Qwen3-32B-Instruct-GGUF -> qwen3-32b-instruct, got %q", NormalizeFamilyName("unsloth/Qwen3-32B-Instruct-GGUF"))
	}
	if NormalizeFamilyName("Qwen/Qwen3-8B") == NormalizeFamilyName("Qwen/Qwen3-32B") {
		t.Fatal("Qwen3-8B and Qwen3-32B must not normalize to the same family")
	}
	if NormalizeFamilyName("deepseek-ai/DeepSeek-R1") == NormalizeFamilyName("deepseek-ai/DeepSeek-R1-0528") {
		t.Fatal("DeepSeek-R1 and DeepSeek-R1-0528 must not collide")
	}

	// BaseModel field, base_model:quantized:, and bare base_model: on quantized repos override custom names.
	customWithTag := &Entry{Manifest: manifest.Manifest{
		RepoID: "indie-quant/my-custom-name-q4",
		Tags:   []string{"gguf", "base_model:Qwen/Qwen3-32B"},
	}}
	if got := NormalizeModelFamily(customWithTag); got != "qwen3-32b" {
		t.Fatalf("expected base_model tag on GGUF repo to resolve to qwen3-32b, got %q", got)
	}

	customWithQuantTag := &Entry{Manifest: manifest.Manifest{
		RepoID: "indie-quant/another-quant",
		Tags:   []string{"gguf", "base_model:quantized:meta-llama/Llama-3.3-70B-Instruct"},
	}}
	if got := NormalizeModelFamily(customWithQuantTag); got != "llama-3.3-70b-instruct" {
		t.Fatalf("expected base_model:quantized tag to resolve to llama-3.3-70b-instruct, got %q", got)
	}

	// Non-quantized repo carrying bare base_model: (e.g. an unlabeled derivative/finetune) MUST NOT merge with base!
	unlabeledDerivative := &Entry{Manifest: manifest.Manifest{
		RepoID: "community-lab/SuperChat-7B",
		Tags:   []string{"safetensors", "base_model:Qwen/Qwen2.5-7B"},
		Files:  []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 100}},
	}}
	if got := NormalizeModelFamily(unlabeledDerivative); got != "superchat-7b" {
		t.Fatalf("expected non-quantized repo with bare base_model: to keep its own family, got %q", got)
	}

	customWithField := &Entry{
		BaseModel: "Qwen/Qwen3-32B",
		Manifest:  manifest.Manifest{RepoID: "indie-quant/opaque-name"},
	}
	if got := NormalizeModelFamily(customWithField); got != "qwen3-32b" {
		t.Fatalf("expected Entry.BaseModel to resolve to qwen3-32b, got %q", got)
	}

	// Distinct finetunes carrying base_model:finetune: should keep their own family name.
	finetune := &Entry{Manifest: manifest.Manifest{
		RepoID: "deepseek-ai/DeepSeek-R1-Distill-Qwen-32B",
		Tags:   []string{"base_model:Qwen/Qwen2.5-32B", "base_model:finetune:Qwen/Qwen2.5-32B"},
	}}
	if got := NormalizeModelFamily(finetune); got != "deepseek-r1-distill-qwen-32b" {
		t.Fatalf("expected finetune to keep its own family key, got %q", got)
	}
}

func makeVariantEntry(t *testing.T, store *Store, repoType, repoID string, tags []string, files []manifest.FileEntry, verified bool, seeders int) *Entry {
	t.Helper()
	payload := []byte("variant-test-" + repoType + "-" + repoID)
	res, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "payload.dat",
			Size:    int64(len(payload)),
			Open:    func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(payload)), nil },
		},
	}, torrentpack.PackOptions{Name: torrentpack.CanonicalRepoName(repoID, "rev1")})
	if err != nil {
		t.Fatalf("PackStream(%s): %v", repoID, err)
	}
	var total int64
	for _, f := range files {
		total += f.SizeBytes
	}
	if total == 0 {
		total = res.TotalBytes
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       repoType,
		Revision:       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Tier:           1,
		Tags:           tags,
		TotalSizeBytes: total,
		PieceLength:    res.PieceLength,
		InfoHashV1:     res.InfoHashV1,
		InfoHashV2:     res.InfoHashV2,
		MagnetURI:      res.MagnetURI,
		Files:          files,
		Security:       manifest.AuditSecurity(files),
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	var blob []byte
	if verified {
		blob = res.TorrentBytes
	}
	e, err := store.UpsertManifest(m, blob)
	if err != nil {
		t.Fatalf("UpsertManifest(%s): %v", repoID, err)
	}
	if verified && seeders > 0 {
		store.UpdateTrackerScrape(res.InfoHashV1, seeders)
	}
	return e
}

func TestRelatedVariantsRankingCapAndFiltering(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	safeST := []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 10_000_000_000}}
	safeGGUF := []manifest.FileEntry{{Path: "model-Q4_K_M.gguf", SizeBytes: 5_000_000_000}}
	customPy := []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 10_000_000_000},
		{Path: "modeling_custom.py", SizeBytes: 4096},
	}
	pickleBin := []manifest.FileEntry{{Path: "pytorch_model.bin", SizeBytes: 10_000_000_000}}

	// Query target (excluded from its own sibling variants)
	makeVariantEntry(t, store, "model", "Qwen/Qwen3-32B-AWQ", []string{"awq"}, safeST, true, 12)

	// Sibling verified entries in the same Qwen3-32B family:
	// 1. Official + Safe + BF16 (low seeders -> still #1 because BF16/Safetensors is top format tier!)
	makeVariantEntry(t, store, "model", "Qwen/Qwen3-32B", []string{"bf16", "safetensors"}, safeST, true, 5)
	// 2. Official + Safe + FP8 (higher seeders -> #2 ahead of lower-seeded FP8)
	makeVariantEntry(t, store, "model", "Qwen/Qwen3-32B-FP8", []string{"fp8"}, safeST, true, 40)
	// 3. Official + Safe + FP8 (lower seeders -> #3)
	makeVariantEntry(t, store, "model", "RedHatAI/Qwen3-32B-FP8-dynamic", []string{"fp8"}, safeST, true, 10)
	// 4. Official + Safe + GGUF (higher seeders -> #4)
	makeVariantEntry(t, store, "model", "bartowski/Qwen_Qwen3-32B-GGUF", []string{"gguf"}, safeGGUF, true, 55)
	// 5. Official + Safe + GGUF (lower seeders -> #5)
	makeVariantEntry(t, store, "model", "unsloth/Qwen3-32B-GGUF", []string{"gguf"}, safeGGUF, true, 20)
	// 6. Official + Safe + MLX -> #6
	makeVariantEntry(t, store, "model", "mlx-community/Qwen3-32B-MLX-4bit", []string{"mlx"}, safeST, true, 30)
	// 7. Official + Safe + NVFP4 -> #7
	makeVariantEntry(t, store, "model", "nvidia/Qwen3-32B-NVFP4", []string{"nvfp4"}, safeST, true, 25)
	// 8. Official + Unsafe (.py custom code) with 999 seeders -> MUST rank AFTER all Official+Safe!
	makeVariantEntry(t, store, "model", "Qwen/Qwen3-32B-BF16", []string{"bf16"}, customPy, true, 999)
	// 9. Community (non-official) + Safe BF16 with 888 seeders -> MUST rank AFTER Official+Safe!
	makeVariantEntry(t, store, "model", "indie-lab/Qwen3-32B-BF16", []string{"bf16"}, safeST, true, 888)
	// 10. Community (non-official) + Pickle (.bin) with 9999 seeders -> MUST rank DEAD LAST!
	makeVariantEntry(t, store, "model", "sketchy-user/Qwen3-32B-GGUF", []string{"gguf"}, pickleBin, true, 9999)

	// Unverified sibling -> MUST NOT be returned
	makeVariantEntry(t, store, "model", "Qwen/Qwen3-32B-GPTQ", []string{"gptq"}, safeST, false, 100)
	// Unrelated model family -> MUST NOT be returned
	makeVariantEntry(t, store, "model", "Qwen/Qwen3-8B", []string{"bf16"}, safeST, true, 100)
	// Same name but dataset type -> MUST NOT be returned
	makeVariantEntry(t, store, "dataset", "Qwen/Qwen3-32B", nil, []manifest.FileEntry{{Path: "data.parquet", SizeBytes: 100}}, true, 100)

	variants := store.RelatedVariants("model", "Qwen/Qwen3-32B-AWQ")
	wantOrder := []string{
		"Qwen/Qwen3-32B",
		"Qwen/Qwen3-32B-FP8",
		"RedHatAI/Qwen3-32B-FP8-dynamic",
		"bartowski/Qwen_Qwen3-32B-GGUF",
		"unsloth/Qwen3-32B-GGUF",
		"mlx-community/Qwen3-32B-MLX-4bit",
		"nvidia/Qwen3-32B-NVFP4",
		"Qwen/Qwen3-32B-BF16",
		"indie-lab/Qwen3-32B-BF16",
		"sketchy-user/Qwen3-32B-GGUF",
	}
	if len(variants) != len(wantOrder) {
		t.Fatalf("expected %d variants, got %d: %+v", len(wantOrder), len(variants), variants)
	}
	for i, wantID := range wantOrder {
		if variants[i].RepoID != wantID {
			t.Errorf("rank[%d] = %q (official=%v safe=%v fmt=%s seeders=%d), want %q",
				i, variants[i].RepoID, variants[i].VerifiedOrg, variants[i].SafeWeights,
				variants[i].Format, variants[i].SeederCount, wantID)
		}
	}

	// Verify cap at 24 siblings when >24 verified variants exist in the same family.
	for i := 0; i < 30; i++ {
		repoID := fmt.Sprintf("community-%02d/Qwen3-32B-GGUF", i)
		makeVariantEntry(t, store, "model", repoID, []string{"gguf"}, safeGGUF, true, i)
	}
	capped := store.RelatedVariants("model", "Qwen/Qwen3-32B-AWQ")
	if len(capped) != MaxRelatedVariants {
		t.Fatalf("expected RelatedVariants capped at %d, got %d", MaxRelatedVariants, len(capped))
	}
	// Official + Safe entries MUST remain at the top even with 30 community variants added.
	if capped[0].RepoID != "Qwen/Qwen3-32B" || !capped[0].VerifiedOrg || !capped[0].SafeWeights {
		t.Fatalf("expected Official+Safe BF16 to remain #1 after adding 30 community variants, got %+v", capped[0])
	}
}

func TestVariantsDatasetOrgIsolationMLXFalsePositiveAndMinQuantBytesSlim(t *testing.T) {
	// 1. MLX false positive fix: docs/mlx.md or examples/mlx_guide.py MUST NOT classify as FormatMLX,
	//    while weights.npz and *.mlx files MUST classify as FormatMLX!
	docMLX := &Entry{Manifest: manifest.Manifest{
		RepoID:   "Qwen/Qwen3-32B",
		RepoType: "model",
		Files: []manifest.FileEntry{
			{Path: "model.safetensors", SizeBytes: 10_000_000_000},
			{Path: "docs/mlx.md", SizeBytes: 2048},
			{Path: "examples/mlx_usage.txt", SizeBytes: 1024},
		},
	}}
	if got := DetectArchiveFormat(docMLX); got != FormatSafetensors {
		t.Fatalf("expected docs/mlx.md NOT to trigger MLX format, got %q", got)
	}
	npzMLX := &Entry{Manifest: manifest.Manifest{
		RepoID:   "custom-org/SomeModel",
		RepoType: "model",
		Files:    []manifest.FileEntry{{Path: "subdir/weights.npz", SizeBytes: 5_000_000_000}},
	}}
	if got := DetectArchiveFormat(npzMLX); got != FormatMLX {
		t.Fatalf("expected weights.npz to trigger FormatMLX, got %q", got)
	}
	extMLX := &Entry{Manifest: manifest.Manifest{
		RepoID:   "custom-org/SomeModel",
		RepoType: "model",
		Files:    []manifest.FileEntry{{Path: "model.mlx", SizeBytes: 5_000_000_000}},
	}}
	if got := DetectArchiveFormat(extMLX); got != FormatMLX {
		t.Fatalf("expected .mlx extension to trigger FormatMLX, got %q", got)
	}

	// 2. Dataset org names MUST NOT be stripped: orgA/math and orgB/math must NOT collide!
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	dsFiles := []manifest.FileEntry{{Path: "train.parquet", SizeBytes: 500_000_000}}
	eA := makeVariantEntry(t, store, "dataset", "orgA/math", nil, dsFiles, true, 5)
	eB := makeVariantEntry(t, store, "dataset", "orgB/math", nil, dsFiles, true, 8)
	if NormalizeModelFamily(eA) == NormalizeModelFamily(eB) {
		t.Fatalf("datasets from distinct orgs collided: %q == %q", NormalizeModelFamily(eA), NormalizeModelFamily(eB))
	}
	if vars := store.RelatedVariants("dataset", "orgA/math"); len(vars) != 0 {
		t.Fatalf("expected zero cross-org dataset variants for orgA/math, got %+v", vars)
	}

	// Base vs Instruct must NOT merge in RelatedVariants!
	stFiles := []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 14_000_000_000}}
	makeVariantEntry(t, store, "model", "Qwen/Qwen2.5-7B", []string{"bf16"}, stFiles, true, 10)
	makeVariantEntry(t, store, "model", "Qwen/Qwen2.5-7B-Instruct", []string{"bf16"}, stFiles, true, 12)
	makeVariantEntry(t, store, "model", "bartowski/Qwen_Qwen2.5-7B-Instruct-GGUF", []string{"gguf"}, []manifest.FileEntry{{Path: "Qwen2.5-7B-Instruct-Q4_K_M.gguf", SizeBytes: 4_500_000_000}}, true, 15)

	if baseVars := store.RelatedVariants("model", "Qwen/Qwen2.5-7B"); len(baseVars) != 0 {
		t.Fatalf("expected Qwen2.5-7B base NOT to merge with Qwen2.5-7B-Instruct, got %+v", baseVars)
	}
	instVars := store.RelatedVariants("model", "Qwen/Qwen2.5-7B-Instruct")
	if len(instVars) != 1 || instVars[0].RepoID != "bartowski/Qwen_Qwen2.5-7B-Instruct-GGUF" {
		t.Fatalf("expected Qwen2.5-7B-Instruct to match only its Instruct GGUF sibling, got %+v", instVars)
	}

	// 3. MinQuantBytes computation: split shards summed properly + smallest mmproj added for VLM,
	//    0 for non-GGUF repos, persisted across reload, and PRESERVED in slim=1 SearchPaginated & Snapshot!
	vlmGGUFFiles := []manifest.FileEntry{
		// Split Q4_K_M quant: 3 shards totaling 10 GiB (smaller than Q8_0's 16 GiB, larger than individual shard 2 GiB!)
		{Path: "Q4_K_M/model-Q4_K_M-00001-of-00003.gguf", SizeBytes: 4_000_000_000},
		{Path: "Q4_K_M/model-Q4_K_M-00002-of-00003.gguf", SizeBytes: 4_000_000_000},
		{Path: "Q4_K_M/model-Q4_K_M-00003-of-00003.gguf", SizeBytes: 2_000_000_000},
		// Larger single-file quant: 16 GiB
		{Path: "model-Q8_0.gguf", SizeBytes: 16_000_000_000},
		// Two VLM vision projectors: 1.2 GiB F16 and 600 MB Q8_0 -> smallest is 600 MB!
		{Path: "mmproj-model-f16.gguf", SizeBytes: 1_200_000_000},
		{Path: "mmproj-model-q8_0.gguf", SizeBytes: 600_000_000},
		{Path: "README.md", SizeBytes: 1024},
	}
	wantMinQuant := int64(10_000_000_000 + 600_000_000)
	vlmEntry := makeVariantEntry(t, store, "model", "unsloth/VLM-Split-GGUF", []string{"gguf"}, vlmGGUFFiles, true, 20)
	if vlmEntry.MinQuantBytes != wantMinQuant {
		t.Fatalf("UpsertManifest MinQuantBytes = %d, want %d (split 10GB + mmproj 600MB)", vlmEntry.MinQuantBytes, wantMinQuant)
	}
	if eA.MinQuantBytes != 0 {
		t.Fatalf("expected non-GGUF dataset MinQuantBytes=0, got %d", eA.MinQuantBytes)
	}

	// Verify slim=1 SearchPaginated strips Manifest.Files while PRESERVING MinQuantBytes!
	slimPage := store.SearchPaginated(QueryFilters{
		Query: "VLM-Split-GGUF",
		Tier:  -1,
		Slim:  true,
		Limit: 10,
	})
	if len(slimPage.Items) != 1 {
		t.Fatalf("expected 1 search item, got %d", len(slimPage.Items))
	}
	if len(slimPage.Items[0].Manifest.Files) != 0 {
		t.Fatalf("expected slim=1 to strip Manifest.Files, got %d", len(slimPage.Items[0].Manifest.Files))
	}
	if slimPage.Items[0].MinQuantBytes != wantMinQuant {
		t.Fatalf("slim=1 SearchPaginated MinQuantBytes = %d, want %d", slimPage.Items[0].MinQuantBytes, wantMinQuant)
	}

	// Verify slim=1 JSONL snapshot preserves min_quant_bytes and omits it on non-GGUF entries!
	slimRaw, _, _, err := store.ExportSnapshotJSONLEncoded(true)
	if err != nil {
		t.Fatal(err)
	}
	foundVLM := false
	for _, line := range bytes.Split(bytes.TrimSpace(slimRaw), []byte{'\n'}) {
		var ent Entry
		if err := json.Unmarshal(line, &ent); err != nil {
			t.Fatal(err)
		}
		if ent.Manifest.RepoID == "unsloth/VLM-Split-GGUF" {
			foundVLM = true
			if len(ent.Manifest.Files) != 0 || ent.MinQuantBytes != wantMinQuant {
				t.Fatalf("slim snapshot VLM mismatch: files=%d min_quant_bytes=%d want=%d", len(ent.Manifest.Files), ent.MinQuantBytes, wantMinQuant)
			}
		}
		if ent.Manifest.RepoID == "Qwen/Qwen2.5-7B" && ent.MinQuantBytes != 0 {
			t.Fatalf("expected non-GGUF model min_quant_bytes=0 in slim snapshot, got %d", ent.MinQuantBytes)
		}
	}
	if !foundVLM {
		t.Fatal("VLM-Split-GGUF missing from slim snapshot")
	}

	// Verify reload from disk recomputes/preserves MinQuantBytes cleanly!
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	gotReload, ok := reloaded.Get("model", "unsloth/VLM-Split-GGUF")
	if !ok || gotReload.MinQuantBytes != wantMinQuant {
		t.Fatalf("reloaded MinQuantBytes = %d (ok=%v), want %d", gotReload.MinQuantBytes, ok, wantMinQuant)
	}
}
