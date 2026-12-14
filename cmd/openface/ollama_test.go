package main

import (
	"context"
	"os"
	"path/filepath"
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
}
