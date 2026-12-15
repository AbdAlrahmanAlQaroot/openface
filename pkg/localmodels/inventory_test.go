package localmodels

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeBytes(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanUnifiedEcosystemsAndSeedCrossReference(t *testing.T) {
	root := t.TempDir()
	openfacePulls := filepath.Join(root, "openface-pulls")
	seedHome := filepath.Join(root, "seed-home")
	seederData := filepath.Join(root, "seeder-daemon")
	hfCache := filepath.Join(root, "hf-cache")
	lmStudio := filepath.Join(root, "lmstudio")
	ollamaRoot := filepath.Join(root, "ollama")

	// 1. OpenFace pulled model with manifest.json (unseeded, verified).
	ofModelDir := filepath.Join(openfacePulls, "org__unseeded-model")
	writeBytes(t, filepath.Join(ofModelDir, "model.gguf"), make([]byte, 4096))
	writeBytes(t, filepath.Join(ofModelDir, "org_unseeded.manifest.json"), []byte(`{"repo_id":"org/unseeded-model"}`))

	// 2. Autonomous seeder swarm model referenced by seeder_state.json.
	swarmDir := filepath.Join(seederData, "swarm", "openface__rescued-7b")
	writeBytes(t, filepath.Join(swarmDir, "weights.safetensors"), make([]byte, 8192))
	seederStateRaw, _ := json.Marshal([]seederStateFileEntry{{
		RepoID:      "openface/rescued-7b",
		RepoType:    "model",
		InfoHashV2:  strings.Repeat("a", 64),
		TorrentName: "openface__rescued-7b",
	}})
	writeBytes(t, filepath.Join(seederData, "seeder_state.json"), seederStateRaw)

	// 3. HF Cache model (models--Qwen--Qwen2.5-7B-Instruct) with symlinked snapshot -> blob
	//    AND hardlinked into <seedHome>/data/qwen-hardlinked/ to prove inode hardlink detection!
	hfModelDir := filepath.Join(hfCache, "models--Qwen--Qwen2.5-7B-Instruct")
	hfBlob := filepath.Join(hfModelDir, "blobs", "sha256blob1")
	writeBytes(t, hfBlob, make([]byte, 16384))
	hfSnapFile := filepath.Join(hfModelDir, "snapshots", "rev123", "model.safetensors")
	if err := os.MkdirAll(filepath.Dir(hfSnapFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(hfBlob, hfSnapFile); err != nil {
			t.Fatal(err)
		}
	} else {
		// Windows without Developer Mode cannot create symlinks; hardlink exercises
		// links_windows.go VolumeSerialNumber+FileIndex deduplication cleanly.
		if err := os.Link(hfBlob, hfSnapFile); err != nil {
			t.Fatal(err)
		}
	}

	// Hardlink the HF blob into seedHome/data/qwen-hardlinked/model.safetensors (NO file_map entry!).
	seedDataHardlinkDir := filepath.Join(seedHome, "data", "qwen-hardlinked")
	if err := os.MkdirAll(seedDataHardlinkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Link(hfBlob, filepath.Join(seedDataHardlinkDir, "model.safetensors")); err != nil {
			t.Fatal(err)
		}
	}

	// Also add an unseeded HF dataset (datasets--openface--tiny-ds).
	hfDatasetDir := filepath.Join(hfCache, "datasets--openface--tiny-ds")
	writeBytes(t, filepath.Join(hfDatasetDir, "blobs", "dsblob1"), make([]byte, 2048))

	// 4. LM Studio model (<org>/<repo>) cross-seeded via registry.json file_map.
	lmModelDir := filepath.Join(lmStudio, "bartowski", "Llama-3.2-3B-GGUF")
	lmGGUF := filepath.Join(lmModelDir, "Llama-3.2-3B-Q4_K_M.gguf")
	writeBytes(t, lmGGUF, make([]byte, 12288))

	// 5. Ollama manifest + blob cross-seeded via registry.json file_map.
	ollamaBlob := filepath.Join(ollamaRoot, "blobs", "sha256-deadbeef")
	writeBytes(t, ollamaBlob, make([]byte, 6144))
	ollamaManifestPath := filepath.Join(ollamaRoot, "manifests", "registry.ollama.ai", "library", "llama3.2", "latest")
	writeBytes(t, ollamaManifestPath, []byte(`{
		"config": {"digest": "sha256:cfg123", "size": 256},
		"layers": [{"mediaType": "application/vnd.ollama.image.model", "digest": "sha256:deadbeef", "size": 6144}]
	}`))

	// Write <seedHome>/registry.json referencing qwen-hardlinked, lmGGUF, and ollamaBlob.
	regRaw, _ := json.Marshal([]seedRegistryFileEntry{
		{
			RepoID:      "Qwen/Qwen2.5-7B-Instruct",
			InfoHashV2:  strings.Repeat("b", 64),
			TorrentName: "qwen-hardlinked",
		},
		{
			RepoID:      "bartowski/Llama-3.2-3B-GGUF",
			InfoHashV2:  strings.Repeat("c", 64),
			TorrentName: "bartowski__Llama-3.2-3B-GGUF",
			FileMap: map[string]string{
				"Llama-3.2-3B-Q4_K_M.gguf": lmGGUF,
			},
		},
		{
			RepoID:      "ollama/llama3.2",
			InfoHashV2:  strings.Repeat("d", 64),
			TorrentName: "ollama__llama3.2",
			FileMap: map[string]string{
				"model.gguf": ollamaBlob,
			},
		},
	})
	writeBytes(t, filepath.Join(seedHome, "registry.json"), regRaw)

	models, err := Scan(context.Background(), ScanOptions{
		OpenFaceDirs:    []string{openfacePulls},
		SeedHome:        seedHome,
		SeederDataDir:   seederData,
		HFCacheDir:      hfCache,
		LMStudioDirs:    []string{lmStudio},
		OllamaDir:       ollamaRoot,
		DisableDefaults: true,
	})
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}

	byKey := make(map[string]LocalModel)
	for _, m := range models {
		byKey[m.Source+"|"+m.RepoID] = m
	}

	// Check OpenFace unseeded verified model.
	if m, ok := byKey[SourceOpenFace+"|org/unseeded-model"]; !ok {
		t.Fatalf("missing OpenFace unseeded model in %+v", models)
	} else {
		if !m.Verified || m.Seeding {
			t.Fatalf("expected Verified=true Seeding=false for org/unseeded-model, got %+v", m)
		}
		if m.FileCount != 2 || m.SizeBytes < 4096 {
			t.Fatalf("unexpected size/count for org/unseeded-model: %+v", m)
		}
	}

	// Check autonomous seeder_state.json model.
	if m, ok := byKey[SourceOpenFace+"|openface/rescued-7b"]; !ok {
		t.Fatalf("missing seeder_state model in %+v", models)
	} else if !m.Seeding || !m.Verified || len(m.SeedRegistryPaths) == 0 {
		t.Fatalf("expected Seeding=true Verified=true for seeder_state model, got %+v", m)
	}

	// Check HF Cache hardlinked model (deduplicated size == 16384, Seeding == true on unix).
	if m, ok := byKey[SourceHFCache+"|Qwen/Qwen2.5-7B-Instruct"]; !ok {
		t.Fatalf("missing HF cache Qwen model in %+v", models)
	} else {
		if m.SizeBytes != 16384 || m.FileCount != 1 {
			t.Fatalf("HF cache symlinked snapshot must not double-count blob: got size=%d files=%d", m.SizeBytes, m.FileCount)
		}
		if runtime.GOOS != "windows" && (!m.Seeding || len(m.SeedRegistryPaths) == 0) {
			t.Fatalf("expected hardlinked HF model to be marked Seeding=true via inode match, got %+v", m)
		}
	}

	// Check HF Cache unseeded dataset.
	if m, ok := byKey[SourceHFCache+"|openface/tiny-ds"]; !ok {
		t.Fatalf("missing HF dataset in %+v", models)
	} else if m.Seeding || m.SizeBytes != 2048 {
		t.Fatalf("unexpected HF dataset state: %+v", m)
	}

	// Check LM Studio cross-seeded model.
	if m, ok := byKey[SourceLMStudio+"|bartowski/Llama-3.2-3B-GGUF"]; !ok {
		t.Fatalf("missing LM Studio model in %+v", models)
	} else if !m.Seeding || len(m.SeedRegistryPaths) == 0 || m.SizeBytes != 12288 {
		t.Fatalf("expected LM Studio cross-seeded model Seeding=true size=12288, got %+v", m)
	}

	// Check Ollama cross-seeded model.
	if m, ok := byKey[SourceOllama+"|llama3.2:latest"]; !ok {
		t.Fatalf("missing Ollama llama3.2:latest in %+v", models)
	} else {
		if m.SizeBytes != 6144+256 {
			t.Fatalf("expected Ollama size 6400 (blob+config), got %d", m.SizeBytes)
		}
		if !m.Seeding || len(m.SeedRegistryPaths) == 0 {
			t.Fatalf("expected Ollama model with cross-seeded blob to be marked Seeding=true, got %+v", m)
		}
	}
}

func TestSafeRemoveEnforcesBoundariesSymlinksAndActiveSeeds(t *testing.T) {
	base := t.TempDir()
	allowedRoot := filepath.Join(base, "models")
	outsideDir := filepath.Join(base, "outside")
	if err := os.MkdirAll(allowedRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}

	unseededModel := filepath.Join(allowedRoot, "unseeded-repo")
	writeBytes(t, filepath.Join(unseededModel, "weights.gguf"), []byte("safe to delete"))

	seededModel := filepath.Join(allowedRoot, "seeded-repo")
	seededFile := filepath.Join(seededModel, "weights.gguf")
	writeBytes(t, seededFile, []byte("actively seeded"))

	outsideSecret := filepath.Join(outsideDir, "precious.txt")
	writeBytes(t, outsideSecret, []byte("do not delete"))

	// 1. Refuse deleting allowedRoot itself.
	if err := SafeRemove(allowedRoot, []string{allowedRoot}, nil, true); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("expected ErrUnsafePath when deleting allowedRoot itself, got %v", err)
	}

	// 2. Refuse deleting filesystem root.
	fsRoot := string(filepath.Separator)
	if err := SafeRemove(fsRoot, []string{allowedRoot}, nil, true); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("expected ErrUnsafePath when deleting %q, got %v", fsRoot, err)
	}

	// 3. Refuse deleting $HOME.
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if err := SafeRemove(home, []string{allowedRoot}, nil, true); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("expected ErrUnsafePath when deleting $HOME, got %v", err)
		}
	}

	// 4. Refuse deleting path outside allowedRoots (including traversal).
	if err := SafeRemove(outsideDir, []string{allowedRoot}, nil, true); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("expected ErrUnsafePath for outsideDir, got %v", err)
	}
	if err := SafeRemove(filepath.Join(allowedRoot, "..", "outside"), []string{allowedRoot}, nil, true); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("expected ErrUnsafePath for traversal outside allowedRoot, got %v", err)
	}

	// 5. Refuse deleting symlink escaping allowedRoots and ensure target remains intact!
	if runtime.GOOS != "windows" {
		escapeLink := filepath.Join(allowedRoot, "escape-link")
		if err := os.Symlink(outsideDir, escapeLink); err != nil {
			t.Fatal(err)
		}
		if err := SafeRemove(escapeLink, []string{allowedRoot}, nil, true); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("SECURITY: symlink escaping allowedRoot must return ErrUnsafePath, got %v", err)
		}
		if _, err := os.Stat(outsideSecret); err != nil {
			t.Fatalf("SECURITY: outside target was harmed by symlink removal: %v", err)
		}
	}

	// 6. Refuse deleting actively seeded model when force == false (returns ErrActiveSeed).
	err := SafeRemove(seededModel, []string{allowedRoot}, []string{seededFile}, false)
	if !errors.Is(err, ErrActiveSeed) {
		t.Fatalf("expected ErrActiveSeed for seeded model with force=false, got %v", err)
	}
	if !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected actionable --force guidance in ErrActiveSeed, got %v", err)
	}
	if _, statErr := os.Stat(seededFile); statErr != nil {
		t.Fatalf("seeded model must remain intact when force=false: %v", statErr)
	}

	// 7. Hardlink-backed seed protection: if target shares inode with a file inside seedingPaths, refuse without force!
	if runtime.GOOS != "windows" {
		seedHardlinkDir := filepath.Join(base, "seed-data")
		hardlinkedModel := filepath.Join(allowedRoot, "hardlinked-model")
		origFile := filepath.Join(hardlinkedModel, "model.gguf")
		writeBytes(t, origFile, []byte("hardlinked weight bytes"))
		if err := os.MkdirAll(seedHardlinkDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(origFile, filepath.Join(seedHardlinkDir, "model.gguf")); err != nil {
			t.Fatal(err)
		}
		if err := SafeRemove(hardlinkedModel, []string{allowedRoot}, []string{seedHardlinkDir}, false); !errors.Is(err, ErrActiveSeed) {
			t.Fatalf("expected ErrActiveSeed for hardlink-backed seed, got %v", err)
		}
	}

	// 8. Allow deleting actively seeded model when force == true!
	if err := SafeRemove(seededModel, []string{allowedRoot}, []string{seededFile}, true); err != nil {
		t.Fatalf("expected force=true to delete seeded model inside allowedRoot, got %v", err)
	}
	if _, statErr := os.Stat(seededModel); !os.IsNotExist(statErr) {
		t.Fatalf("expected seededModel to be deleted after force=true")
	}

	// 9. Allow deleting unseeded model when force == false!
	if err := SafeRemove(unseededModel, []string{allowedRoot}, nil, false); err != nil {
		t.Fatalf("expected unseededModel removal to succeed, got %v", err)
	}
	if _, statErr := os.Stat(unseededModel); !os.IsNotExist(statErr) {
		t.Fatalf("expected unseededModel to be deleted")
	}
}

func TestAllowedRootsV1ManifestAndCheckSafeRemove(t *testing.T) {
	root := t.TempDir()
	seedHome := filepath.Join(root, "seed-home")
	seederData := filepath.Join(root, "seeder-data")
	openfaceDir := filepath.Join(root, "openface-pulls")

	// AllowedRootsForOptions MUST include SeedHome/{data,swarm} and SeederDataDir/swarm.
	opts := ScanOptions{
		OpenFaceDirs:    []string{openfaceDir},
		SeedHome:        seedHome,
		SeederDataDir:   seederData,
		DisableDefaults: true,
	}
	roots := AllowedRootsForOptions(opts)
	hasRoot := func(want string) bool {
		for _, r := range roots {
			if filepath.Clean(r) == filepath.Clean(want) {
				return true
			}
		}
		return false
	}
	for _, want := range []string{
		filepath.Join(seedHome, "data"),
		filepath.Join(seedHome, "swarm"),
		filepath.Join(seederData, "swarm"),
	} {
		if !hasRoot(want) {
			t.Fatalf("AllowedRootsForOptions missing %q; got %v", want, roots)
		}
	}

	// Verify *.manifest.v1.json is recognized as an OpenFace manifest and sets Verified=true + RepoID.
	v1Dir := filepath.Join(openfaceDir, "v1-archive")
	writeBytes(t, filepath.Join(v1Dir, "weights.safetensors"), []byte("v1-weights"))
	writeBytes(t, filepath.Join(v1Dir, "model.manifest.v1.json"), []byte(`{"repo_id":"org/v1-model"}`))

	models, err := Scan(context.Background(), opts)
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}
	if len(models) != 1 || models[0].RepoID != "org/v1-model" || !models[0].Verified {
		t.Fatalf("expected *.manifest.v1.json model to be verified with RepoID org/v1-model, got %+v", models)
	}

	// Verify CheckSafeRemove permits removal inside SeederDataDir/swarm when unseeded, and rejects hardlinked seed.
	swarmModel := filepath.Join(seederData, "swarm", "org__swarm-model")
	writeBytes(t, filepath.Join(swarmModel, "model.gguf"), []byte("swarm-gguf"))
	if err := CheckSafeRemove(swarmModel, roots, nil, false); err != nil {
		t.Fatalf("expected CheckSafeRemove to allow model inside SeederDataDir/swarm, got %v", err)
	}
	if err := CheckSafeRemove(filepath.Join(seederData, "swarm"), roots, nil, true); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("expected CheckSafeRemove to refuse deleting SeederDataDir/swarm itself, got %v", err)
	}

	// On case-insensitive filesystems (e.g. macOS APFS), mixed-case target matching an allowed root
	// MUST STILL be refused by CheckSafeRemove via os.SameFile!
	mixedCaseRoot := filepath.Join(filepath.Dir(openfaceDir), strings.ToUpper(filepath.Base(openfaceDir)))
	if fi1, e1 := os.Stat(openfaceDir); e1 == nil {
		if fi2, e2 := os.Stat(mixedCaseRoot); e2 == nil && os.SameFile(fi1, fi2) {
			if err := CheckSafeRemove(mixedCaseRoot, roots, nil, true); !errors.Is(err, ErrUnsafePath) {
				t.Fatalf("SECURITY: mixed-case allowedRoot %q on case-insensitive FS must be refused, got %v", mixedCaseRoot, err)
			}
		}
	}
}

func TestNormalizeOpenFaceDirRepoIDDoubleHyphenFallback(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Qwen--Qwen3-0.6B-GGUF", "Qwen/Qwen3-0.6B-GGUF"},
		{"Qwen--Qwen3-0.6B-GGUF@3ef64303abd0", "Qwen/Qwen3-0.6B-GGUF"},
		{"meta-llama--Llama-3.1-8B-Instruct", "meta-llama/Llama-3.1-8B-Instruct"},
		{"org__unseeded-model", "org/unseeded-model"},
		{"org__repo--v2@abcdef123456", "org/repo--v2"},
		{"org/already-slash", "org/already-slash"},
		{"gpt2", "gpt2"},
		{"gpt2@abcdef123456", "gpt2"},
		{"--leading", "--leading"},
		{"trailing--", "trailing--"},
	}
	for _, tc := range cases {
		if got := normalizeOpenFaceDirRepoID(tc.in); got != tc.want {
			t.Errorf("normalizeOpenFaceDirRepoID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	root := t.TempDir()
	openfaceDir := filepath.Join(root, "models")
	// 1. Directory without manifest uses `--` -> `/` fallback.
	noManifestDir := filepath.Join(openfaceDir, "Qwen--Qwen3-0.6B-GGUF")
	writeBytes(t, filepath.Join(noManifestDir, "model-Q4_K_M.gguf"), []byte("gguf-bytes"))

	// 2. Directory with canonical *.manifest.v1.json uses exact RepoID and Verified=true.
	withManifestDir := filepath.Join(openfaceDir, "Qwen--Qwen3-0.6B-GGUF--q4@abcdef123456")
	writeBytes(t, filepath.Join(withManifestDir, "model-Q4_K_M.gguf"), []byte("gguf-bytes"))
	writeBytes(t, filepath.Join(withManifestDir, "Qwen--Qwen3-0.6B-GGUF@abcdef123456.manifest.v1.json"), []byte(`{"repo_id":"Qwen/Qwen3-0.6B-GGUF"}`))

	models, err := Scan(context.Background(), ScanOptions{
		OpenFaceDirs:    []string{openfaceDir},
		DisableDefaults: true,
	})
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}
	if len(models) != 2 {
		t.Fatalf("expected 2 models, got %+v", models)
	}
	byPath := make(map[string]LocalModel, len(models))
	for _, m := range models {
		byPath[filepath.Base(m.Path)] = m
	}
	if m, ok := byPath["Qwen--Qwen3-0.6B-GGUF"]; !ok || m.RepoID != "Qwen/Qwen3-0.6B-GGUF" || m.Verified {
		t.Fatalf("expected -- fallback RepoID=Qwen/Qwen3-0.6B-GGUF Verified=false, got %+v", m)
	}
	if m, ok := byPath["Qwen--Qwen3-0.6B-GGUF--q4@abcdef123456"]; !ok || m.RepoID != "Qwen/Qwen3-0.6B-GGUF" || !m.Verified {
		t.Fatalf("expected manifest model RepoID=Qwen/Qwen3-0.6B-GGUF Verified=true, got %+v", m)
	}
}
