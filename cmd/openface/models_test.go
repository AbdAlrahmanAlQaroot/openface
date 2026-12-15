package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openface-ai/openface/pkg/localmodels"
)

func TestListAndRemoveLocalModelsWithActiveSeedAndContainmentGuards(t *testing.T) {
	root := t.TempDir()
	openfaceDir := filepath.Join(root, "openface-models")
	hfCacheDir := filepath.Join(root, "hf-hub")
	lmStudioDir := filepath.Join(root, "lmstudio")
	seedHome := filepath.Join(root, "seed-home")

	// 1. Create an OpenFace model (NOT seeding).
	modelA := filepath.Join(openfaceDir, "Qwen--Qwen3-0.6B-FP8")
	_ = os.MkdirAll(modelA, 0o755)
	_ = os.WriteFile(filepath.Join(modelA, "model.safetensors"), bytes.Repeat([]byte("A"), 2048), 0o644)
	_ = os.WriteFile(filepath.Join(modelA, ".openface-verified"), []byte("ok\n"), 0o644)

	// 2. Create an LM Studio model that IS actively cross-seeded via registry.json!
	modelB := filepath.Join(lmStudioDir, "unsloth", "Qwen3-8B-GGUF")
	_ = os.MkdirAll(modelB, 0o755)
	ggufPath := filepath.Join(modelB, "Qwen3-8B-Q4_K_M.gguf")
	_ = os.WriteFile(ggufPath, bytes.Repeat([]byte("B"), 4096), 0o644)

	_ = os.MkdirAll(seedHome, 0o700)
	reg := []seedRegistryEntry{
		{
			RepoID:      "unsloth/Qwen3-8B-GGUF",
			RepoType:    "model",
			InfoHashV2:  strings.Repeat("a", 64),
			TorrentName: "unsloth--Qwen3-8B-GGUF@rev1",
			FileMap:     map[string]string{"Qwen3-8B-Q4_K_M.gguf": ggufPath},
		},
	}
	regRaw, _ := json.Marshal(reg)
	_ = os.WriteFile(seedRegistryPath(seedHome), regRaw, 0o600)

	scanOpts := localmodels.ScanOptions{
		OpenFaceDirs:    []string{openfaceDir},
		HFCacheDir:      hfCacheDir,
		LMStudioDirs:    []string{lmStudioDir},
		SeedHome:        seedHome,
		DisableDefaults: true,
	}

	// 3. `openface list` finds both models and marks modelB as SEEDING.
	var listOut bytes.Buffer
	models, err := runListModels(context.Background(), listModelsOptions{
		ScanOpts: scanOpts,
		Source:   "all",
		Out:      &listOut,
	})
	if err != nil {
		t.Fatalf("runListModels failed: %v", err)
	}
	if len(models) != 2 {
		t.Fatalf("expected 2 local models, got %d: %+v", len(models), models)
	}
	if !strings.Contains(listOut.String(), "SEEDING") || !strings.Contains(listOut.String(), "unsloth/Qwen3-8B-GGUF") {
		t.Fatalf("expected SEEDING indicator in list output, got:\n%s", listOut.String())
	}

	// Source filter `--source lmstudio` returns only the LM Studio model.
	lmModels, err := runListModels(context.Background(), listModelsOptions{
		ScanOpts: scanOpts,
		Source:   "lmstudio",
		AsJSON:   true,
		Out:      &bytes.Buffer{},
	})
	if err != nil || len(lmModels) != 1 || lmModels[0].Source != localmodels.SourceLMStudio {
		t.Fatalf("expected 1 lmstudio model, got %+v err=%v", lmModels, err)
	}

	// 4. `openface rm` refuses to remove actively seeded model without --force and prints seed rm warning!
	var rmErrBuf bytes.Buffer
	err = runRemoveModel(context.Background(), removeModelOptions{
		Target:   "unsloth/Qwen3-8B-GGUF",
		ScanOpts: scanOpts,
		Source:   "all",
		Force:    false,
		Out:      &bytes.Buffer{},
		ErrOut:   &rmErrBuf,
	})
	if !errors.Is(err, localmodels.ErrActiveSeed) {
		t.Fatalf("expected ErrActiveSeed removing actively seeded model, got %v", err)
	}
	if !strings.Contains(rmErrBuf.String(), "openface seed rm unsloth/Qwen3-8B-GGUF") {
		t.Fatalf("expected actionable `openface seed rm` warning, got:\n%s", rmErrBuf.String())
	}
	if _, statErr := os.Stat(ggufPath); statErr != nil {
		t.Fatalf("actively seeded file must remain intact on disk: %v", statErr)
	}

	// 5. `openface rm --dry-run` validates without deleting non-seeded modelA.
	var dryOut bytes.Buffer
	err = runRemoveModel(context.Background(), removeModelOptions{
		Target:   modelA,
		ScanOpts: scanOpts,
		Source:   "all",
		DryRun:   true,
		Out:      &dryOut,
		ErrOut:   &bytes.Buffer{},
	})
	if err != nil || !strings.Contains(dryOut.String(), "[DRY-RUN]") {
		t.Fatalf("expected dry-run success on modelA, got err=%v out=%q", err, dryOut.String())
	}
	if _, statErr := os.Stat(modelA); statErr != nil {
		t.Fatalf("dry-run must not delete %s", modelA)
	}

	// 6. SECURITY: path outside allowedRoots (and symlink escaping allowedRoots) MUST fail closed!
	outsideDir := filepath.Join(t.TempDir(), "precious-data")
	_ = os.MkdirAll(outsideDir, 0o755)
	_ = os.WriteFile(filepath.Join(outsideDir, "keep.txt"), []byte("keep"), 0o644)
	errOutside := runRemoveModel(context.Background(), removeModelOptions{
		Target:   outsideDir,
		ScanOpts: scanOpts,
		Source:   "all",
		Force:    true,
		Out:      &bytes.Buffer{},
		ErrOut:   &bytes.Buffer{},
	})
	if !errors.Is(errOutside, localmodels.ErrUnsafePath) {
		t.Fatalf("SECURITY: expected ErrUnsafePath for target outside allowed roots, got %v", errOutside)
	}
	if _, statErr := os.Stat(filepath.Join(outsideDir, "keep.txt")); statErr != nil {
		t.Fatal("SECURITY: file outside allowed roots was deleted!")
	}

	if runtime.GOOS != "windows" {
		escapeLink := filepath.Join(openfaceDir, "escape-link")
		if err := os.Symlink(outsideDir, escapeLink); err == nil {
			errSym := runRemoveModel(context.Background(), removeModelOptions{
				Target:   escapeLink,
				ScanOpts: scanOpts,
				Source:   "all",
				Force:    true,
				Out:      &bytes.Buffer{},
				ErrOut:   &bytes.Buffer{},
			})
			if !errors.Is(errSym, localmodels.ErrUnsafePath) {
				t.Fatalf("SECURITY: expected ErrUnsafePath for symlink escaping allowed roots, got %v", errSym)
			}
			_ = os.Remove(escapeLink)
		}
	}

	// 7. Removing non-seeded modelA succeeds cleanly, and --force removes seeded modelB.
	if err := runRemoveModel(context.Background(), removeModelOptions{
		Target:   modelA,
		ScanOpts: scanOpts,
		Source:   "all",
		Out:      &bytes.Buffer{},
		ErrOut:   &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("remove modelA failed: %v", err)
	}
	if _, statErr := os.Stat(modelA); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected modelA deleted, statErr=%v", statErr)
	}

	if err := runRemoveModel(context.Background(), removeModelOptions{
		Target:   "unsloth/Qwen3-8B-GGUF",
		ScanOpts: scanOpts,
		Source:   "all",
		Force:    true,
		Out:      &bytes.Buffer{},
		ErrOut:   &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("remove --force modelB failed: %v", err)
	}
	if _, statErr := os.Stat(modelB); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected modelB deleted with --force, statErr=%v", statErr)
	}
}

func TestRemovePreservesSymlinkTargetDryRunHardlinkAndOllamaRm(t *testing.T) {
	root := t.TempDir()
	openfaceDir := filepath.Join(root, "openface")
	ollamaDir := filepath.Join(root, "ollama")
	seedHome := filepath.Join(root, "seed-home")

	// 1. Symlink inside openfaceDir pointing to a real model inside openfaceDir:
	// `openface rm <symlink>` MUST delete ONLY the symlink, keeping the target model intact!
	realModel := filepath.Join(openfaceDir, "org__real-model")
	_ = os.MkdirAll(realModel, 0o755)
	_ = os.WriteFile(filepath.Join(realModel, "model.gguf"), []byte("keep-real-weights"), 0o644)

	scanOpts := localmodels.ScanOptions{
		OpenFaceDirs:    []string{openfaceDir},
		OllamaDir:       ollamaDir,
		SeedHome:        seedHome,
		DisableDefaults: true,
	}

	if runtime.GOOS != "windows" {
		symModel := filepath.Join(openfaceDir, "alias-link")
		if err := os.Symlink(realModel, symModel); err != nil {
			t.Fatal(err)
		}
		if err := runRemoveModel(context.Background(), removeModelOptions{
			Target:   symModel,
			ScanOpts: scanOpts,
			Source:   "all",
			Out:      &bytes.Buffer{},
			ErrOut:   &bytes.Buffer{},
		}); err != nil {
			t.Fatalf("removing symlink inside allowedRoot failed: %v", err)
		}
		if _, lerr := os.Lstat(symModel); !errors.Is(lerr, os.ErrNotExist) {
			t.Fatalf("expected symlink %s to be deleted, lerr=%v", symModel, lerr)
		}
		if _, serr := os.Stat(filepath.Join(realModel, "model.gguf")); serr != nil {
			t.Fatalf("SECURITY: removing symlink dereferenced and deleted target model dir: %v", serr)
		}

		// 2. Dry-run MUST catch hardlink-backed active seed via unified CheckSafeRemove!
		hardlinkedModel := filepath.Join(openfaceDir, "org__hardlink-model")
		_ = os.MkdirAll(hardlinkedModel, 0o755)
		origGGUF := filepath.Join(hardlinkedModel, "weights.gguf")
		_ = os.WriteFile(origGGUF, []byte("hardlink-seed-data"), 0o644)

		seedDataDir := filepath.Join(seedHome, "data", "hardlink-torrent")
		_ = os.MkdirAll(seedDataDir, 0o755)
		if err := os.Link(origGGUF, filepath.Join(seedDataDir, "weights.gguf")); err != nil {
			t.Fatal(err)
		}
		regRaw, _ := json.Marshal([]seedRegistryEntry{{
			RepoID:      "org/hardlink-model",
			RepoType:    "model",
			InfoHashV2:  strings.Repeat("e", 64),
			TorrentName: "hardlink-torrent",
		}})
		_ = os.WriteFile(seedRegistryPath(seedHome), regRaw, 0o600)

		err := runRemoveModel(context.Background(), removeModelOptions{
			Target:   hardlinkedModel,
			ScanOpts: scanOpts,
			Source:   "all",
			DryRun:   true,
			Out:      &bytes.Buffer{},
			ErrOut:   &bytes.Buffer{},
		})
		if !errors.Is(err, localmodels.ErrActiveSeed) {
			t.Fatalf("expected --dry-run to reject hardlink-backed seed with ErrActiveSeed, got %v", err)
		}
	}

	// 3. Ollama source: invokes `ollama rm <repoID>` when ollama is in PATH, and returns
	// actionable error without deleting manifest when ollama is missing!
	ollamaManifest := filepath.Join(ollamaDir, "manifests", "registry.ollama.ai", "library", "qwen3", "latest")
	ollamaBlob := filepath.Join(ollamaDir, "blobs", "sha256-abcdef1234")
	_ = os.MkdirAll(filepath.Dir(ollamaManifest), 0o755)
	_ = os.MkdirAll(filepath.Dir(ollamaBlob), 0o755)
	_ = os.WriteFile(ollamaBlob, bytes.Repeat([]byte("O"), 8192), 0o644)
	_ = os.WriteFile(ollamaManifest, []byte(`{"config":{"digest":"sha256:cfg","size":128},"layers":[{"digest":"sha256:abcdef1234","size":8192}]}`), 0o644)

	origLook := modelsOllamaLookPathFn
	origRm := modelsOllamaRemoveFn
	t.Cleanup(func() {
		modelsOllamaLookPathFn = origLook
		modelsOllamaRemoveFn = origRm
	})

	// Case 3a: ollama CLI missing -> error telling user to run `ollama rm qwen3:latest`, manifest preserved!
	modelsOllamaLookPathFn = func(string) (string, error) { return "", errors.New("not found") }
	err := runRemoveModel(context.Background(), removeModelOptions{
		Target:   "qwen3:latest",
		ScanOpts: scanOpts,
		Source:   "ollama",
		Out:      &bytes.Buffer{},
		ErrOut:   &bytes.Buffer{},
	})
	if err == nil || !strings.Contains(err.Error(), "ollama rm qwen3:latest") {
		t.Fatalf("expected actionable `ollama rm qwen3:latest` error when ollama missing, got %v", err)
	}
	if _, serr := os.Stat(ollamaManifest); serr != nil {
		t.Fatalf("ollama manifest must NOT be deleted when ollama CLI is missing (would orphan blobs): %v", serr)
	}

	// Case 3b: ollama CLI present -> invokes `ollama rm qwen3:latest` instead of os.RemoveAll!
	var invokedRepo string
	modelsOllamaLookPathFn = func(string) (string, error) { return "/fake/bin/ollama", nil }
	modelsOllamaRemoveFn = func(_ context.Context, _ string, repoID, _ string, _, _ io.Writer) error {
		invokedRepo = repoID
		return nil
	}
	var outBuf bytes.Buffer
	err = runRemoveModel(context.Background(), removeModelOptions{
		Target:   "qwen3:latest",
		ScanOpts: scanOpts,
		Source:   "ollama",
		Out:      &outBuf,
		ErrOut:   &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("expected ollama rm delegation to succeed, got %v", err)
	}
	if invokedRepo != "qwen3:latest" {
		t.Fatalf("expected ollama rm called with qwen3:latest, got %q", invokedRepo)
	}
	if !strings.Contains(outBuf.String(), "ollama rm qwen3:latest") {
		t.Fatalf("expected output to mention ollama rm qwen3:latest, got %q", outBuf.String())
	}

	// Case 3c: Raw fallback with `--source openface <ollama-manifest>` MUST fail closed (cannot delete Ollama manifest or orphan blobs)!
	lmDir := filepath.Join(root, "lmstudio")
	lmModel := filepath.Join(lmDir, "org", "lm-model")
	_ = os.MkdirAll(lmModel, 0o755)
	_ = os.WriteFile(filepath.Join(lmModel, "weights.gguf"), []byte("lm-weights"), 0o644)
	scanOptsWithLM := scanOpts
	scanOptsWithLM.LMStudioDirs = []string{lmDir}

	errCrossOllama := runRemoveModel(context.Background(), removeModelOptions{
		Target:   ollamaManifest,
		ScanOpts: scanOptsWithLM,
		Source:   "openface",
		Force:    true,
		Out:      &bytes.Buffer{},
		ErrOut:   &bytes.Buffer{},
	})
	if !errors.Is(errCrossOllama, localmodels.ErrUnsafePath) {
		t.Fatalf("SECURITY: `--source openface <ollama-manifest>` must fail with ErrUnsafePath, got %v", errCrossOllama)
	}
	if _, serr := os.Stat(ollamaManifest); serr != nil {
		t.Fatalf("SECURITY: ollama manifest was deleted by `--source openface`: %v", serr)
	}

	// Case 3d: Raw fallback with `--source openface <lmstudio-model>` MUST be restricted to openface roots!
	errCrossLM := runRemoveModel(context.Background(), removeModelOptions{
		Target:   lmModel,
		ScanOpts: scanOptsWithLM,
		Source:   "openface",
		Force:    true,
		Out:      &bytes.Buffer{},
		ErrOut:   &bytes.Buffer{},
	})
	if !errors.Is(errCrossLM, localmodels.ErrUnsafePath) {
		t.Fatalf("SECURITY: `--source openface <lmstudio-path>` must fail with ErrUnsafePath, got %v", errCrossLM)
	}
	if _, serr := os.Stat(filepath.Join(lmModel, "weights.gguf")); serr != nil {
		t.Fatalf("SECURITY: LM Studio model was deleted by `--source openface`: %v", serr)
	}

	// Case 3e: Raw fallback with `--source all <unmatched-file-in-ollama-manifests>` MUST be rejected!
	unmatchedOllamaFile := filepath.Join(ollamaDir, "manifests", "registry.ollama.ai", "library", "broken", "tag")
	_ = os.MkdirAll(filepath.Dir(unmatchedOllamaFile), 0o755)
	_ = os.WriteFile(unmatchedOllamaFile, []byte("not-json"), 0o644)
	errRawOllama := runRemoveModel(context.Background(), removeModelOptions{
		Target:   unmatchedOllamaFile,
		ScanOpts: scanOptsWithLM,
		Source:   "all",
		Force:    true,
		Out:      &bytes.Buffer{},
		ErrOut:   &bytes.Buffer{},
	})
	if !errors.Is(errRawOllama, localmodels.ErrUnsafePath) {
		t.Fatalf("SECURITY: raw fallback under OllamaDir/manifests must fail with ErrUnsafePath, got %v", errRawOllama)
	}
	if _, serr := os.Stat(unmatchedOllamaFile); serr != nil {
		t.Fatalf("SECURITY: raw file under OllamaDir/manifests was deleted: %v", serr)
	}
}

func TestCollectActiveSeedingPathsUsesNoFollowBoundedSeederState(t *testing.T) {
	// 1. Regular seeder_state.json is read cleanly.
	seederDir := t.TempDir()
	stateJSON := `[{"torrent_name":"org--demo@rev1"}]`
	if err := os.WriteFile(filepath.Join(seederDir, "seeder_state.json"), []byte(stateJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := collectActiveSeedingPaths(nil, "", seederDir)
	want := filepath.Join(seederDir, "swarm", "org--demo@rev1")
	if len(paths) != 1 || paths[0] != want {
		t.Fatalf("expected %q from regular seeder_state.json, got %v", want, paths)
	}

	// 2. Symlinked seeder_state.json MUST NOT be followed!
	if runtime.GOOS != "windows" {
		outside := filepath.Join(t.TempDir(), "outside_state.json")
		_ = os.WriteFile(outside, []byte(stateJSON), 0o600)
		symSeederDir := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(symSeederDir, "seeder_state.json")); err != nil {
			t.Fatal(err)
		}
		if got := collectActiveSeedingPaths(nil, "", symSeederDir); len(got) != 0 {
			t.Fatalf("SECURITY: collectActiveSeedingPaths followed symlinked seeder_state.json: %v", got)
		}
	}
}
