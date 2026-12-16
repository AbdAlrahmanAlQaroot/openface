package hwfit

import (
	"math"
	"reflect"
	"runtime"
	"testing"

	"github.com/openface-ai/openface/pkg/manifest"
)

func TestSupportedVRAMBucketsAndSystemMemory(t *testing.T) {
	want := []int{8, 16, 24, 32, 64, 128}
	if !reflect.DeepEqual(SupportedVRAMBuckets, want) {
		t.Fatalf("SupportedVRAMBuckets = %v, want %v", SupportedVRAMBuckets, want)
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" || runtime.GOOS == "windows" {
		memGB := DetectSystemMemoryGB()
		if memGB <= 0 {
			t.Fatalf("DetectSystemMemoryGB() returned %d on %s, expected > 0", memGB, runtime.GOOS)
		}
	}
	if got := NearestVRAMBucket(4); got != 8 {
		t.Fatalf("NearestVRAMBucket(4) = %d, want 8", got)
	}
	if got := NearestVRAMBucket(36); got != 32 {
		t.Fatalf("NearestVRAMBucket(36) = %d, want 32", got)
	}
	if got := NearestVRAMBucket(192); got != 128 {
		t.Fatalf("NearestVRAMBucket(192) = %d, want 128", got)
	}
}

func TestEstimateMemoryBytesAndClassifyFit(t *testing.T) {
	if got := EstimateMemoryBytes(0); got != 0 {
		t.Fatalf("EstimateMemoryBytes(0) = %d, want 0", got)
	}
	if got := EstimateMemoryBytes(-100); got != 0 {
		t.Fatalf("EstimateMemoryBytes(-100) = %d, want 0", got)
	}

	// Small model: minimum +512 MiB overhead applies.
	smallWeights := int64(1) * GiB
	wantSmall := smallWeights + 512*MiB
	if got := EstimateMemoryBytes(smallWeights); got != wantSmall {
		t.Fatalf("EstimateMemoryBytes(1GiB) = %d, want %d", got, wantSmall)
	}

	// Large model: 18% overhead (> 512 MiB).
	largeWeights := int64(10) * GiB
	gotLarge := EstimateMemoryBytes(largeWeights)
	minExpected := largeWeights + (largeWeights*15)/100
	maxExpected := largeWeights + (largeWeights*20)/100
	if gotLarge < minExpected || gotLarge > maxExpected {
		t.Fatalf("EstimateMemoryBytes(10GiB) = %d, expected within [%d, %d]", gotLarge, minExpected, maxExpected)
	}

	// FitLevel boundary tests on 16 GiB VRAM.
	vram16 := int64(16) * GiB
	if got := ClassifyFit((vram16*82)/100, 16); got != FitComfortable {
		t.Fatalf("82%% VRAM should be comfortable, got %s", got)
	}
	if got := ClassifyFit((vram16*83)/100, 16); got != FitTight {
		t.Fatalf("83%% VRAM should be tight, got %s", got)
	}
	if got := ClassifyFit((vram16*98)/100, 16); got != FitTight {
		t.Fatalf("98%% VRAM should be tight, got %s", got)
	}
	if got := ClassifyFit((vram16*99)/100, 16); got != FitWontFit {
		t.Fatalf("99%% VRAM should be wont_fit, got %s", got)
	}
	if got := ClassifyFit(1*GiB, 0); got != FitWontFit {
		t.Fatalf("0 GB VRAM should be wont_fit, got %s", got)
	}
}

func TestRecommendGGUFQualityOrderingAndBudgetTiers(t *testing.T) {
	m := &manifest.Manifest{
		RepoID: "bartowski/Qwen2.5-14B-Instruct-GGUF",
		Files: []manifest.FileEntry{
			{Path: "README.md", SizeBytes: 4096},
			{Path: "Qwen2.5-14B-Instruct-Q2_K.gguf", SizeBytes: 5 * GiB},
			{Path: "Qwen2.5-14B-Instruct-Q3_K_M.gguf", SizeBytes: 7 * GiB},
			{Path: "Qwen2.5-14B-Instruct-Q4_0.gguf", SizeBytes: 8 * GiB},
			{Path: "Qwen2.5-14B-Instruct-IQ4_XS.gguf", SizeBytes: 8*GiB + 200*MiB},
			{Path: "Qwen2.5-14B-Instruct-Q4_K_M.gguf", SizeBytes: 9 * GiB},
			{Path: "Qwen2.5-14B-Instruct-Q5_K_M.gguf", SizeBytes: 11 * GiB},
			{Path: "Qwen2.5-14B-Instruct-Q6_K.gguf", SizeBytes: 12 * GiB},
			{Path: "Qwen2.5-14B-Instruct-Q8_0.gguf", SizeBytes: 15 * GiB},
		},
	}

	// 8 GB: Q2_K est = 5*1.18 = 5.9 GiB <= 6.56 GiB (82% of 8) -> comfortable!
	// Q3_K_M est = 7*1.18 = 8.26 GiB > 7.84 GiB (98% of 8) -> wont_fit.
	rec8 := RecommendForManifest(m, 8)
	if rec8.Best == nil || rec8.Best.Label != "Q2_K" || rec8.Best.FitLevel != FitComfortable {
		t.Fatalf("8 GB best = %+v, want Q2_K comfortable", rec8.Best)
	}

	// Verify strict descending quality ordering in rec8.Options:
	wantOrder := []string{"Q8_0", "Q6_K", "Q5_K_M", "Q4_K_M", "IQ4_XS", "Q4_0", "Q3_K_M", "Q2_K"}
	var gotOrder []string
	for _, o := range rec8.Options {
		gotOrder = append(gotOrder, o.Label)
	}
	if !reflect.DeepEqual(gotOrder, wantOrder) {
		t.Fatalf("quant order = %v, want %v", gotOrder, wantOrder)
	}

	// 16 GB: 82% = 13.12 GiB.
	// Q5_K_M est = 11*1.18 = 12.98 GiB <= 13.12 GiB -> comfortable!
	// Q6_K est = 12*1.18 = 14.16 GiB -> tight (<= 15.68 GiB).
	// Comfortable Q5_K_M MUST be preferred over tight Q6_K!
	rec16 := RecommendForManifest(m, 16)
	if rec16.Best == nil || rec16.Best.Label != "Q5_K_M" || rec16.Best.FitLevel != FitComfortable {
		t.Fatalf("16 GB best = %+v, want Q5_K_M comfortable", rec16.Best)
	}

	// 24 GB: Q8_0 est = 15*1.18 = 17.7 GiB <= 19.68 GiB (82% of 24) -> Q8_0 comfortable!
	rec24 := RecommendForManifest(m, 24)
	if rec24.Best == nil || rec24.Best.Label != "Q8_0" || rec24.Best.FitLevel != FitComfortable {
		t.Fatalf("24 GB best = %+v, want Q8_0 comfortable", rec24.Best)
	}

	// Tight fallback when NO quant is comfortable (6 GB VRAM: 82% = 4.92 GiB, 98% = 5.88 GiB):
	// Make a small manifest where Q2_K is 4.5 GiB (est = 5.31 GiB -> tight on 6 GB).
	tightM := &manifest.Manifest{
		RepoID: "org/tight-gguf",
		Files: []manifest.FileEntry{
			{Path: "model-Q2_K.gguf", SizeBytes: 4*GiB + 512*MiB},
			{Path: "model-Q4_K_M.gguf", SizeBytes: 7 * GiB},
		},
	}
	recTight := RecommendForManifest(tightM, 6)
	if recTight.Best == nil || recTight.Best.Label != "Q2_K" || recTight.Best.FitLevel != FitTight {
		t.Fatalf("6 GB tight fallback best = %+v, want Q2_K tight", recTight.Best)
	}

	// Nothing fits on 4 GB VRAM -> Best must be nil.
	recNone := RecommendForManifest(tightM, 4)
	if recNone.Best != nil {
		t.Fatalf("4 GB should return Best=nil when nothing fits, got %+v", recNone.Best)
	}
}

func TestSplitGGUFGrouping(t *testing.T) {
	m := &manifest.Manifest{
		RepoID: "unsloth/Qwen3-72B-GGUF",
		Files: []manifest.FileEntry{
			{Path: "Q4_K_M/Qwen3-72B-Q4_K_M-00002-of-00002.gguf", SizeBytes: 20 * GiB},
			{Path: "Q4_K_M/Qwen3-72B-Q4_K_M-00001-of-00002.gguf", SizeBytes: 22 * GiB},
			{Path: "Q8_0/Qwen3-72B-Q8_0-00001-of-00003.gguf", SizeBytes: 25 * GiB},
			{Path: "Q8_0/Qwen3-72B-Q8_0-00002-of-00003.gguf", SizeBytes: 25 * GiB},
			{Path: "Q8_0/Qwen3-72B-Q8_0-00003-of-00003.gguf", SizeBytes: 25 * GiB},
		},
	}

	rec := RecommendForManifest(m, 64)
	if len(rec.Options) != 2 {
		t.Fatalf("expected 2 grouped quant options, got %d: %+v", len(rec.Options), rec.Options)
	}
	if rec.Best == nil || rec.Best.Label != "Q4_K_M" {
		t.Fatalf("64 GB best = %+v, want Q4_K_M", rec.Best)
	}
	wantPaths := []string{
		"Q4_K_M/Qwen3-72B-Q4_K_M-00001-of-00002.gguf",
		"Q4_K_M/Qwen3-72B-Q4_K_M-00002-of-00002.gguf",
	}
	if !reflect.DeepEqual(rec.Best.Paths, wantPaths) {
		t.Fatalf("split GGUF shards not grouped/sorted: got %v, want %v", rec.Best.Paths, wantPaths)
	}
	if rec.Best.Path != wantPaths[0] {
		t.Fatalf("primary Path = %q, want %q", rec.Best.Path, wantPaths[0])
	}
	if rec.Best.SizeBytes != 42*GiB {
		t.Fatalf("grouped SizeBytes = %d, want %d", rec.Best.SizeBytes, 42*GiB)
	}
}

func TestVLMAutoMMProjPairingAndExpandCompanions(t *testing.T) {
	m := &manifest.Manifest{
		RepoID: "bartowski/Qwen2.5-VL-7B-Instruct-GGUF",
		Files: []manifest.FileEntry{
			{Path: "Qwen2.5-VL-7B-Instruct-Q4_K_M.gguf", SizeBytes: 4*GiB + 600*MiB},
			{Path: "Qwen2.5-VL-7B-Instruct-Q8_0.gguf", SizeBytes: 7*GiB + 600*MiB},
			{Path: "mmproj-Qwen2.5-VL-7B-Instruct-f16.gguf", SizeBytes: 1*GiB + 300*MiB},
			{Path: "mmproj-Qwen2.5-VL-7B-Instruct-BF16.gguf", SizeBytes: 1*GiB + 300*MiB},
			{Path: "mmproj-Qwen2.5-VL-7B-Instruct-q8_0.gguf", SizeBytes: 700 * MiB},
			{Path: "mmproj-Qwen2.5-VL-7B-Instruct-f32.gguf", SizeBytes: 2*GiB + 600*MiB},
		},
	}

	// On 16 GB VRAM: Q8_0 (7.6 GiB) + f16 mmproj (1.3 GiB) = 8.9 GiB * 1.18 = 10.5 GiB <= 13.12 GiB -> comfortable!
	rec16 := RecommendForManifest(m, 16)
	if !rec16.IsVLM {
		t.Fatal("expected IsVLM=true for repo with mmproj files")
	}
	if len(rec16.Options) != 2 {
		t.Fatalf("standalone mmproj must be excluded from main quant options, got %d options", len(rec16.Options))
	}
	if rec16.Best == nil || rec16.Best.Label != "Q8_0" {
		t.Fatalf("16 GB VLM best = %+v, want Q8_0", rec16.Best)
	}
	if !reflect.DeepEqual(rec16.Best.CompanionFiles, []string{"mmproj-Qwen2.5-VL-7B-Instruct-f16.gguf"}) {
		t.Fatalf("16 GB VLM CompanionFiles = %v, want f16 mmproj", rec16.Best.CompanionFiles)
	}

	// On 8 GB VRAM: 82% = 6.56 GiB.
	// Q4_K_M (4.6 GiB) + f16 mmproj (1.3 GiB) = 5.9 GiB -> est = 6.96 GiB (tight, > 6.56 GiB!).
	// Q4_K_M (4.6 GiB) + q8_0 mmproj (0.7 GiB) = 5.3 GiB -> est = 6.25 GiB (comfortable, <= 6.56 GiB!).
	// Auto-pairing MUST choose q8_0 mmproj to stay comfortable within the 8 GB budget!
	rec8 := RecommendForManifest(m, 8)
	if rec8.Best == nil || rec8.Best.Label != "Q4_K_M" || rec8.Best.FitLevel != FitComfortable {
		t.Fatalf("8 GB VLM best = %+v, want Q4_K_M comfortable with q8_0 mmproj", rec8.Best)
	}
	if !reflect.DeepEqual(rec8.Best.CompanionFiles, []string{"mmproj-Qwen2.5-VL-7B-Instruct-q8_0.gguf"}) {
		t.Fatalf("8 GB VLM should step down mmproj to q8_0 to fit comfortably, got %v", rec8.Best.CompanionFiles)
	}

	// ExpandVLMCompanions auto-appends best mmproj (f16) when omitted.
	expanded := ExpandVLMCompanions(m, []string{"Qwen2.5-VL-7B-Instruct-Q4_K_M.gguf"})
	wantExpanded := []string{
		"Qwen2.5-VL-7B-Instruct-Q4_K_M.gguf",
		"mmproj-Qwen2.5-VL-7B-Instruct-f16.gguf",
	}
	if !reflect.DeepEqual(expanded, wantExpanded) {
		t.Fatalf("ExpandVLMCompanions = %v, want %v", expanded, wantExpanded)
	}

	// ExpandVLMCompanions does NOT duplicate if user already picked an mmproj.
	already := []string{
		"Qwen2.5-VL-7B-Instruct-Q4_K_M.gguf",
		"mmproj-Qwen2.5-VL-7B-Instruct-q8_0.gguf",
	}
	if got := ExpandVLMCompanions(m, already); !reflect.DeepEqual(got, already) {
		t.Fatalf("ExpandVLMCompanions should not duplicate existing mmproj: got %v", got)
	}

	// ExpandVLMCompanions does NOT append mmproj when only non-GGUF metadata was selected.
	metaOnly := []string{"README.md"}
	if got := ExpandVLMCompanions(m, metaOnly); !reflect.DeepEqual(got, metaOnly) {
		t.Fatalf("ExpandVLMCompanions should not append mmproj for non-GGUF paths: got %v", got)
	}
}

func TestFullRepoMLXFP8BF16NVFP4Recommendations(t *testing.T) {
	cases := []struct {
		name       string
		m          *manifest.Manifest
		vramGB     int
		wantFormat string
		wantFit    FitLevel
	}{
		{
			name: "mlx-4bit",
			m: &manifest.Manifest{
				RepoID: "mlx-community/Qwen2.5-14B-Instruct-4bit",
				Tags:   []string{"mlx"},
				Files: []manifest.FileEntry{
					{Path: "config.json", SizeBytes: 1024},
					{Path: "model-00001-of-00002.safetensors", SizeBytes: 4 * GiB},
					{Path: "model-00002-of-00002.safetensors", SizeBytes: 4 * GiB},
				},
			},
			vramGB:     16,
			wantFormat: "mlx",
			wantFit:    FitComfortable,
		},
		{
			name: "fp8",
			m: &manifest.Manifest{
				RepoID: "deepseek-ai/DeepSeek-R1-FP8",
				Files: []manifest.FileEntry{
					{Path: "model-00001-of-00002.safetensors", SizeBytes: 25 * GiB},
					{Path: "model-00002-of-00002.safetensors", SizeBytes: 25 * GiB},
				},
			},
			vramGB:     64,
			wantFormat: "fp8",
			wantFit:    FitTight,
		},
		{
			name: "nvfp4",
			m: &manifest.Manifest{
				RepoID: "nvidia/Llama-3.3-70B-Instruct-NVFP4",
				Files: []manifest.FileEntry{
					{Path: "model.safetensors", SizeBytes: 38 * GiB},
				},
			},
			vramGB:     64,
			wantFormat: "nvfp4",
			wantFit:    FitComfortable,
		},
		{
			name: "bf16",
			m: &manifest.Manifest{
				RepoID: "org/Model-8B-BF16",
				Files: []manifest.FileEntry{
					{Path: "model.safetensors", SizeBytes: 16 * GiB},
				},
			},
			vramGB:     24,
			wantFormat: "bf16",
			wantFit:    FitComfortable,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := RecommendForManifest(tc.m, tc.vramGB)
			if len(rec.Options) != 1 {
				t.Fatalf("expected 1 full-repo option, got %d", len(rec.Options))
			}
			opt := rec.Options[0]
			if opt.Format != tc.wantFormat {
				t.Fatalf("Format = %q, want %q", opt.Format, tc.wantFormat)
			}
			if opt.FitLevel != tc.wantFit {
				t.Fatalf("FitLevel = %q, want %q", opt.FitLevel, tc.wantFit)
			}
			if rec.Best == nil || rec.Best.Format != tc.wantFormat {
				t.Fatalf("Best = %+v, want format %q", rec.Best, tc.wantFormat)
			}
		})
	}
}

func TestRecommendOptionsNoMMProjSmallestFallbackIncompleteShardsAndOverflow(t *testing.T) {
	// 1. NoMMProj disables companion pairing and allows a quant that fits only without mmproj.
	vlm := &manifest.Manifest{
		RepoID: "org/Qwen2.5-VL-7B-GGUF",
		Files: []manifest.FileEntry{
			{Path: "model-Q4_K_M.gguf", SizeBytes: 6 * GiB},
			{Path: "mmproj-f16.gguf", SizeBytes: 2 * GiB},
			{Path: "mmproj-q8_0.gguf", SizeBytes: 1 * GiB},
			{Path: "mmproj-q4_0.gguf", SizeBytes: 512 * MiB},
		},
	}
	// On 8 GB VRAM (98% = 7.84 GiB):
	// With mmproj: even smallest (6.5 GiB * 1.18 = 7.67 GiB -> tight)
	// On 4 GB VRAM: ALL mmprojs are wont_fit -> must fall back to smallest mmproj (q4_0, 512 MiB), NOT f16!
	rec4 := RecommendForManifest(vlm, 4)
	if len(rec4.Options) != 1 {
		t.Fatalf("expected 1 quant option, got %d", len(rec4.Options))
	}
	if !reflect.DeepEqual(rec4.Options[0].CompanionFiles, []string{"mmproj-q4_0.gguf"}) {
		t.Fatalf("when all mmprojs are FitWontFit, expected smallest mmproj-q4_0.gguf, got %v", rec4.Options[0].CompanionFiles)
	}

	// With NoMMProj: no companion attached, SizeBytes == 6 GiB (not 6.5/7/8 GiB).
	recNoMM := RecommendForManifestOptions(vlm, 8, RecommendOptions{NoMMProj: true})
	if len(recNoMM.Options) != 1 {
		t.Fatalf("expected 1 quant option with NoMMProj, got %d", len(recNoMM.Options))
	}
	if len(recNoMM.Options[0].CompanionFiles) != 0 {
		t.Fatalf("NoMMProj must not attach CompanionFiles, got %v", recNoMM.Options[0].CompanionFiles)
	}
	if recNoMM.Options[0].SizeBytes != 6*GiB {
		t.Fatalf("NoMMProj SizeBytes = %d, want %d", recNoMM.Options[0].SizeBytes, 6*GiB)
	}

	// 2. Incomplete split GGUF shard sets (missing 00002-of-00003) MUST be excluded by groupGGUFFiles.
	incomplete := &manifest.Manifest{
		RepoID: "org/Incomplete-Split-GGUF",
		Files: []manifest.FileEntry{
			{Path: "model-Q4_K_M-00001-of-00003.gguf", SizeBytes: 4 * GiB},
			{Path: "model-Q4_K_M-00003-of-00003.gguf", SizeBytes: 4 * GiB},
			{Path: "model-Q2_K-00001-of-00002.gguf", SizeBytes: 2 * GiB},
			{Path: "model-Q2_K-00002-of-00002.gguf", SizeBytes: 2 * GiB},
		},
	}
	recInc := RecommendForManifest(incomplete, 24)
	if len(recInc.Options) != 1 || recInc.Options[0].Label != "Q2_K" {
		t.Fatalf("incomplete split GGUF must be skipped; got options %+v", recInc.Options)
	}

	// 3. bytesToRoundedGB must not wrap around uint64 near math.MaxUint64.
	gotMax := bytesToRoundedGB(math.MaxUint64)
	if gotMax <= 0 {
		t.Fatalf("bytesToRoundedGB(MaxUint64) overflowed to %d", gotMax)
	}
	if gotSmall := bytesToRoundedGB(1); gotSmall != 1 {
		t.Fatalf("bytesToRoundedGB(1) = %d, want 1", gotSmall)
	}
	if gotZero := bytesToRoundedGB(0); gotZero != 0 {
		t.Fatalf("bytesToRoundedGB(0) = %d, want 0", gotZero)
	}
}

func TestRecommendExcludesAuxiliaryMTPDraftImatrixGGUFs(t *testing.T) {
	// Mirrors real Unsloth / ggml-org Qwen4-35B-A3B-GGUF layouts where small MTP / dflash
	// speculative-decoding sidecar heads carry BF16/Q4_K_M tags and must never hijack
	// primary base-model quant selection.
	m := &manifest.Manifest{
		RepoID: "unsloth/Qwen4-35B-A3B-GGUF",
		Files: []manifest.FileEntry{
			{Path: "MTP/dflash-Qwen4-35B-A3B-Q4_K_M.gguf", SizeBytes: 230 * MiB},
			{Path: "MTP/mtp-Qwen4-35B-A3B-BF16.gguf", SizeBytes: 3*GiB + 500*MiB},
			{Path: "mtp-Qwen4-35B-A3B-BF16.gguf", SizeBytes: 3*GiB + 500*MiB},
			{Path: "imatrix.gguf", SizeBytes: 5 * MiB},
			{Path: "draft-Qwen4-0.5B-Q8_0.gguf", SizeBytes: 600 * MiB},
			{Path: "UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf", SizeBytes: 22 * GiB},
			{Path: "UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00002-of-00002.gguf", SizeBytes: 11 * GiB},
			{Path: "Q8_0/Qwen4-35B-A3B-Q8_0-00001-of-00002.gguf", SizeBytes: 35 * GiB},
			{Path: "Q8_0/Qwen4-35B-A3B-Q8_0-00002-of-00002.gguf", SizeBytes: 20 * GiB},
			{Path: "mmproj-F16.gguf", SizeBytes: 850 * MiB},
		},
	}

	for _, aux := range []string{
		"MTP/dflash-Qwen4-35B-A3B-Q4_K_M.gguf",
		"MTP/mtp-Qwen4-35B-A3B-BF16.gguf",
		"mtp-Qwen4-35B-A3B-BF16.gguf",
		"imatrix.gguf",
		"draft-Qwen4-0.5B-Q8_0.gguf",
	} {
		if !IsAuxiliaryGGUFPath(aux) {
			t.Fatalf("expected IsAuxiliaryGGUFPath(%q) = true", aux)
		}
	}
	for _, base := range []string{
		"UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf",
		"bartowski/my-lora-merged-Q4_K_M.gguf",
		"Qwen3-0.6B-Q8_0.gguf",
	} {
		if IsAuxiliaryGGUFPath(base) {
			t.Fatalf("expected IsAuxiliaryGGUFPath(%q) = false", base)
		}
	}

	rec := RecommendForManifest(m, 48)
	if len(rec.Options) != 2 {
		t.Fatalf("expected exactly 2 base quant options (Q8_0, Q4_K_M), got %d: %+v", len(rec.Options), rec.Options)
	}
	if rec.Best == nil || rec.Best.Label != "Q4_K_M" || len(rec.Best.Paths) != 2 {
		t.Fatalf("48 GB recommendation must pick split UD-Q4_K_M (2 shards), got %+v", rec.Best)
	}
	if len(rec.Best.CompanionFiles) != 1 || rec.Best.CompanionFiles[0] != "mmproj-F16.gguf" {
		t.Fatalf("expected auto-paired mmproj-F16.gguf, got %+v", rec.Best.CompanionFiles)
	}
}

func TestIsAuxiliaryGGUFPathExcludesSuffixImatrixAndKeepsQuantizedImatrix(t *testing.T) {
	for _, aux := range []string{
		"Qwen4-35B-A3B-imatrix.gguf",
		"Qwen4-35B-A3B-BF16-imatrix.gguf",
		"Qwen4-35B-A3B-F16-imatrix.gguf",
		"Qwen4-35B-A3B-FP8-imatrix.gguf",
		"Model.imatrix.gguf",
		"sub/Model_imatrix.gguf",
		"Qwen4-control-vector.gguf",
		"Qwen4_control_vector.gguf",
		"Qwen4-vocab.gguf",
		"Qwen4-vocab-only.gguf",
	} {
		if !IsAuxiliaryGGUFPath(aux) {
			t.Fatalf("expected IsAuxiliaryGGUFPath(%q) = true", aux)
		}
	}
	for _, base := range []string{
		"Llama-3-8B-Q4_K_M-imatrix.gguf",
		"Qwen4-35B-A3B-IQ3_XXS-imatrix.gguf",
		"Model-IQ4_KS-imatrix.gguf",
		"Model-TQ2_0-imatrix.gguf",
		"Qwen4-35B-A3B-IQ1_M.gguf",
	} {
		if IsAuxiliaryGGUFPath(base) {
			t.Fatalf("expected IsAuxiliaryGGUFPath(%q) = false", base)
		}
	}

	m := &manifest.Manifest{
		RepoID: "bartowski/Qwen4-35B-A3B-GGUF",
		Files: []manifest.FileEntry{
			{Path: "Qwen4-35B-A3B-imatrix.gguf", SizeBytes: 390 * MiB},
			{Path: "mmproj-Qwen4-35B-A3B-f16.gguf", SizeBytes: 900 * MiB},
			{Path: "Qwen4-35B-A3B-IQ1_M.gguf", SizeBytes: 21 * GiB},
			{Path: "Qwen4-35B-A3B-Q4_K_M.gguf", SizeBytes: 35 * GiB},
		},
	}
	rec := RecommendForManifest(m, 32)
	if len(rec.Options) != 2 {
		t.Fatalf("expected 2 real quant options (excluding -imatrix.gguf), got %d: %+v", len(rec.Options), rec.Options)
	}
	if rec.Best == nil || rec.Best.Label != "IQ1_M" {
		t.Fatalf("expected IQ1_M recommendation for 32 GB, got %+v", rec.Best)
	}
}
