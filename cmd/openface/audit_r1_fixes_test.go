package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/openface-ai/openface/pkg/manifest"
)

func TestSafeJoinUnderRejectsWhitespaceTrailingDotAndControlChars(t *testing.T) {
	base := t.TempDir()
	badPaths := []string{
		"",
		" file.bin",
		"file.bin ",
		"dir /file.bin",
		"dir/ file.bin",
		"evil.py.",
		"dir./model.safetensors",
		"a\x00b",
		"a\x1fb",
		"a\x7fb",
		"a\u0085b",
		"a\nb",
		"../escape",
		"a\\b",
	}
	for _, p := range badPaths {
		if got, err := safeJoinUnder(base, p); err == nil {
			t.Fatalf("SECURITY: safeJoinUnder(%q) unexpectedly succeeded with %q", p, got)
		}
	}
	if _, err := safeJoinUnder(base, "sub/model-Q4_K_M.gguf"); err != nil {
		t.Fatalf("expected clean relative path to pass safeJoinUnder, got %v", err)
	}
}

func TestSelectionCoversAllManifestFilesAndPullCompletionAndVersion(t *testing.T) {
	files := []manifest.FileEntry{
		{Path: "config.json", SizeBytes: 128},
		{Path: "model.safetensors", SizeBytes: 4096},
	}
	if !selectionCoversAllManifestFiles(files, []string{"config.json", "model.safetensors"}) {
		t.Fatal("expected full selection to return true (so --vram on full repo keeps isFiltered=false)")
	}
	if selectionCoversAllManifestFiles(files, []string{"config.json"}) {
		t.Fatal("expected partial selection to return false")
	}
	if selectionCoversAllManifestFiles(nil, nil) {
		t.Fatal("expected empty manifest files to return false")
	}

	if !slices.Contains(completionSubcommandFlags["pull"], "--allow-insecure-relay") {
		t.Fatalf("pull completion flags missing --allow-insecure-relay: %v", completionSubcommandFlags["pull"])
	}
	if version != "0.5.0" {
		t.Fatalf("default version = %q, want 0.5.0", version)
	}

	// Finding 10: --vram / --quant on raw magnet or --dht / --nostr (no manifest file list) must fail closed.
	if err := cmdPull([]string{"--vram", "8", "magnet:?xt=urn:btmh:1220" + strings.Repeat("a", 64)}); err == nil || !strings.Contains(err.Error(), "manifest file list") {
		t.Fatalf("expected --vram on raw magnet to fail closed, got %v", err)
	}
	if err := cmdPull([]string{"--dht", "--vram", "8", "Qwen/Qwen3-0.6B-FP8"}); err == nil || !strings.Contains(err.Error(), "manifest file list") {
		t.Fatalf("expected --dht --vram to fail closed, got %v", err)
	}
	if err := cmdPull([]string{"--nostr", "--quant", "Q4_K_M", "Qwen/Qwen3-0.6B-FP8"}); err == nil || !strings.Contains(err.Error(), "manifest file list") {
		t.Fatalf("expected --nostr --quant to fail closed, got %v", err)
	}
	// Finding 13c: invalid --type must fail closed in pull/resolve.
	if err := cmdPull([]string{"--type", "../admin", "Qwen/Qwen3-0.6B-FP8"}); err == nil || !strings.Contains(err.Error(), "invalid --type") {
		t.Fatalf("expected invalid --type in cmdPull to fail closed, got %v", err)
	}
	if err := cmdResolve([]string{"--type", "../admin", "Qwen/Qwen3-0.6B-FP8"}); err == nil || !strings.Contains(err.Error(), "invalid --type") {
		t.Fatalf("expected invalid --type in cmdResolve to fail closed, got %v", err)
	}
}

func TestProgressRendererRuneSafeTruncationAndANSISanitization(t *testing.T) {
	var buf bytes.Buffer
	// Label with ANSI CSI escape sequence, OSC title escape, control char, and >30 multi-byte UTF-8 runes!
	rawLabel := "\x1b[31m\x1b]0;pwned\x07" + strings.Repeat("模", 40) + "\r\n\u0085"
	r := newProgressRendererWithMode(&buf, rawLabel, false)
	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	r.startedAt = t0
	r.lastSampleAt = t0
	r.nowFn = func() time.Time { return t0.Add(2 * time.Second) }

	r.Update(100, 100, "P2P \x1b[32mfast\x1b[0m\x07")
	out := buf.String()
	if !utf8.ValidString(out) {
		t.Fatalf("progress renderer produced invalid UTF-8 after truncation: %q", out)
	}
	if strings.Contains(out, "\x1b") || strings.Contains(out, "\x07") || strings.Contains(out, "\u0085") || strings.Contains(out, "pwned") {
		t.Fatalf("SECURITY: ANSI escape or control characters leaked into progress output: %q", out)
	}
	if !strings.Contains(out, "..."+strings.Repeat("模", 27)) {
		t.Fatalf("expected rune-safe 27-rune suffix truncation, got: %q", out)
	}
}
