package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestFindSinglePullGGUFAndDeriveOllamaName(t *testing.T) {
	dir := t.TempDir()
	single := filepath.Join(dir, "Qwen4-35B-A3B-Q4_K_M.gguf")
	if err := os.WriteFile(single, []byte("GGUF"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := findSinglePullGGUF(dir, nil)
	if err != nil || got != single {
		t.Fatalf("expected %s, got %q err=%v", single, got, err)
	}
	name := deriveOllamaModelName("unsloth/Qwen4-35B-A3B-GGUF", filepath.Base(single))
	if name != "qwen4-35b-a3b-q4_k_m" || !isValidOllamaName(name) {
		t.Fatalf("unexpected derived ollama name: %q", name)
	}

	// Reject shell-injection / flag-injection / traversal custom names.
	for _, bad := range []string{"--evil", "ok;rm -rf /", "a..b"} {
		if err := importPulledGGUFToOllama(context.Background(), dir, "org/repo", bad, nil); err == nil {
			t.Fatalf("expected --ollama-name %q to be rejected", bad)
		}
	}

	// Reject unsafe Modelfile characters in GGUF path.
	for _, badPath := range []string{`/tmp/bad"quote.gguf`, "/tmp/bad#comment.gguf", "/tmp/bad\nline.gguf"} {
		if err := validateOllamaGGUFPath(badPath); err == nil {
			t.Fatalf("expected unsafe path %q to be rejected", badPath)
		}
	}

	// Multiple distinct quants must fail unless selectedRelPaths scopes to the pulled file.
	dir2 := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir2, "model-Q4_K_M.gguf"), []byte("GGUF"), 0o644)
	_ = os.WriteFile(filepath.Join(dir2, "model-Q8_0.gguf"), []byte("GGUF"), 0o644)
	if _, err := findSinglePullGGUF(dir2, nil); err == nil || !strings.Contains(err.Error(), "--include") {
		t.Fatalf("expected multi-quant error with --include hint, got %v", err)
	}
	scoped, err := findSinglePullGGUF(dir2, []string{"model-Q8_0.gguf"})
	if err != nil || filepath.Base(scoped) != "model-Q8_0.gguf" {
		t.Fatalf("expected scoped selection to pick model-Q8_0.gguf, got %q err=%v", scoped, err)
	}

	// Complete split multi-part GGUF set with shared prefix should pick shard -00001-of-.
	dir3 := t.TempDir()
	s1 := filepath.Join(dir3, "model-00001-of-00002.gguf")
	s2 := filepath.Join(dir3, "model-00002-of-00002.gguf")
	_ = os.WriteFile(s1, []byte("GGUF1"), 0o644)
	_ = os.WriteFile(s2, []byte("GGUF2"), 0o644)
	got3, err := findSinglePullGGUF(dir3, nil)
	if err != nil || got3 != s1 {
		t.Fatalf("expected shard 1 %s, got %q err=%v", s1, got3, err)
	}
	splitDerived := deriveOllamaModelName("unsloth/Qwen3-235B-GGUF", "Qwen3-235B-Q4_K_M-00001-of-00004.gguf")
	if splitDerived != "qwen3-235b-q4_k_m" {
		t.Fatalf("expected split suffix stripped from derived ollama name, got %q", splitDerived)
	}

	// Mixed split GGUF + unrelated quant must fail (regression for H9).
	_ = os.WriteFile(filepath.Join(dir3, "other-Q4_K_M.gguf"), []byte("GGUF"), 0o644)
	if _, err := findSinglePullGGUF(dir3, nil); err == nil {
		t.Fatal("expected mixed split + extra quant to fail")
	}

	// Incomplete split GGUF set must fail.
	dir4 := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir4, "model-00001-of-00003.gguf"), []byte("GGUF1"), 0o644)
	_ = os.WriteFile(filepath.Join(dir4, "model-00002-of-00003.gguf"), []byte("GGUF2"), 0o644)
	if _, err := findSinglePullGGUF(dir4, nil); err == nil {
		t.Fatal("expected incomplete split GGUF set to fail")
	}

	// Single partial shard of a multi-part split GGUF (len(ggufs) == 1) must ALSO fail!
	dir5 := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir5, "model-00002-of-00004.gguf"), []byte("GGUF2"), 0o644)
	if _, err := findSinglePullGGUF(dir5, nil); err == nil || !strings.Contains(err.Error(), "incomplete split GGUF") {
		t.Fatalf("expected single partial split shard (shard 2/4) to fail, got %v", err)
	}
	dir6 := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir6, "model-00001-of-00004.gguf"), []byte("GGUF1"), 0o644)
	if _, err := findSinglePullGGUF(dir6, []string{"model-00001-of-00004.gguf"}); err == nil || !strings.Contains(err.Error(), "incomplete split GGUF") {
		t.Fatalf("expected single partial split shard (shard 1/4) to fail, got %v", err)
	}

	// Duplicate split shard indices must fail instead of silently overwriting seen[idx].
	dir7 := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir7, "model-00001-of-00002.gguf"), []byte("GGUF1"), 0o644)
	_ = os.WriteFile(filepath.Join(dir7, "model-00002-of-00002.gguf"), []byte("GGUF2"), 0o644)
	if _, err := findSinglePullGGUF(dir7, []string{"model-00001-of-00002.gguf", "model-00001-of-00002.gguf", "model-00002-of-00002.gguf"}); err == nil || !strings.Contains(err.Error(), "duplicate split GGUF shard") {
		t.Fatalf("expected duplicate split shard index to fail, got %v", err)
	}

	// VLM pull with companion mmproj*.gguf MUST ignore mmproj and pick the main GGUF!
	dirVLM := t.TempDir()
	vlmMain := filepath.Join(dirVLM, "Qwen3-VL-8B-Q4_K_M.gguf")
	vlmMM := filepath.Join(dirVLM, "mmproj-Qwen3-VL-8B-F16.gguf")
	_ = os.WriteFile(vlmMain, []byte("MAIN-GGUF"), 0o644)
	_ = os.WriteFile(vlmMM, []byte("MMPROJ-GGUF"), 0o644)
	gotVLM, err := findSinglePullGGUF(dirVLM, nil)
	if err != nil || gotVLM != vlmMain {
		t.Fatalf("VLM dir walk should skip mmproj and return %s, got %q err=%v", vlmMain, gotVLM, err)
	}
	gotVLMScoped, err := findSinglePullGGUF(dirVLM, []string{"Qwen3-VL-8B-Q4_K_M.gguf", "mmproj-Qwen3-VL-8B-F16.gguf"})
	if err != nil || gotVLMScoped != vlmMain {
		t.Fatalf("VLM scoped pull should skip mmproj and return %s, got %q err=%v", vlmMain, gotVLMScoped, err)
	}

	// 4-digit split GGUF (\d{4,5}) must also be recognized consistently with hwfit/localrun.
	dir4d := t.TempDir()
	s41 := filepath.Join(dir4d, "model-0001-of-0002.gguf")
	s42 := filepath.Join(dir4d, "model-0002-of-0002.gguf")
	_ = os.WriteFile(s41, []byte("S1"), 0o644)
	_ = os.WriteFile(s42, []byte("S2"), 0o644)
	got4d, err := findSinglePullGGUF(dir4d, nil)
	if err != nil || got4d != s41 {
		t.Fatalf("expected 4-digit split GGUF shard 1 %s, got %q err=%v", s41, got4d, err)
	}

	// Hardened validateOllamaGGUFPath rejects C1 controls (\u0085) and quotes unicode.IsSpace.
	if err := validateOllamaGGUFPath("/tmp/bad\u0085nel.gguf"); err == nil {
		t.Fatal("SECURITY: validateOllamaGGUFPath must reject C1 control char \\u0085")
	}
	nbspPath := "/tmp/model\u00a0name.gguf"
	if gotArg := formatOllamaFromArg(nbspPath); gotArg != `"`+nbspPath+`"` {
		t.Fatalf("formatOllamaFromArg must quote Unicode whitespace, got %q", gotArg)
	}
}

func TestFindSinglePullGGUFRejectsTraversalAndEscapingSymlinks(t *testing.T) {
	parent := t.TempDir()
	outsideGGUF := filepath.Join(parent, "outside.gguf")
	if err := os.WriteFile(outsideGGUF, []byte("OUTSIDE-GGUF"), 0o644); err != nil {
		t.Fatal(err)
	}
	pullDir := filepath.Join(parent, "pull")
	if err := os.MkdirAll(pullDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Reject ../outside.gguf in selectedRelPaths via safeJoinUnder.
	if got, err := findSinglePullGGUF(pullDir, []string{"../outside.gguf"}); err == nil {
		t.Fatalf("SECURITY: findSinglePullGGUF must reject ../outside.gguf, got %q", got)
	}
	if got, err := findSinglePullGGUF(pullDir, []string{"/etc/outside.gguf"}); err == nil {
		t.Fatalf("SECURITY: findSinglePullGGUF must reject absolute path, got %q", got)
	}

	// 2. Reject escaping symlink inside pullDir (both selectedRelPaths and WalkDir) while
	//    permitting valid HF cache snapshot -> ../../blobs/<sha> symlinks.
	if runtime.GOOS != "windows" {
		escLink := filepath.Join(pullDir, "escape.gguf")
		if err := os.Symlink(outsideGGUF, escLink); err != nil {
			t.Fatal(err)
		}
		if got, err := findSinglePullGGUF(pullDir, []string{"escape.gguf"}); err == nil {
			t.Fatalf("SECURITY: findSinglePullGGUF(selected) must reject escaping symlink, got %q", got)
		}
		if got, err := findSinglePullGGUF(pullDir, nil); err == nil {
			t.Fatalf("SECURITY: findSinglePullGGUF(walk) must reject escaping symlink, got %q", got)
		}

		// Valid HF cache layout: <repoRoot>/blobs/<sha> + <repoRoot>/snapshots/<rev>/model-Q4_K_M.gguf -> ../../blobs/<sha>
		hfRepoRoot := filepath.Join(parent, "models--org--demo")
		blobsDir := filepath.Join(hfRepoRoot, "blobs")
		snapDir := filepath.Join(hfRepoRoot, "snapshots", "abcdef123456")
		if err := os.MkdirAll(blobsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(snapDir, 0o755); err != nil {
			t.Fatal(err)
		}
		blobFile := filepath.Join(blobsDir, strings.Repeat("a", 64))
		if err := os.WriteFile(blobFile, []byte("VERIFIED-HF-BLOB"), 0o644); err != nil {
			t.Fatal(err)
		}
		snapLink := filepath.Join(snapDir, "model-Q4_K_M.gguf")
		if err := os.Symlink(filepath.Join("..", "..", "blobs", strings.Repeat("a", 64)), snapLink); err != nil {
			t.Fatal(err)
		}
		gotHF, err := findSinglePullGGUF(snapDir, []string{"model-Q4_K_M.gguf"})
		if err != nil || filepath.Base(gotHF) != "model-Q4_K_M.gguf" {
			t.Fatalf("expected valid HF cache snapshot symlink to pass confinement, got %q err=%v", gotHF, err)
		}
	}
}
