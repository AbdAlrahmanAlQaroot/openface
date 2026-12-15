package syndicate

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

func TestExportGitMirrorDeterministicAndVerifiable(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	e1 := makeSignedCatalogEntry(t, "model", "Qwen/Qwen3-32B-GGUF", "", "rev1", 0, catalog.UpstreamAlive, priv)
	e2 := makeSignedCatalogEntry(t, "dataset", "HuggingFaceFW/fineweb-2", "eng_Latn", "rev2", 0, catalog.UpstreamDeleted, priv)
	now := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)

	dir1 := filepath.Join(t.TempDir(), "mirror1")
	dir2 := filepath.Join(t.TempDir(), "mirror2")

	s1, err := ExportGitMirror(dir1, []catalog.Entry{e1, e2}, "https://openface.co", now)
	if err != nil {
		t.Fatalf("ExportGitMirror(1): %v", err)
	}
	// Reversed input order must yield byte-identical catalog.jsonl, README.md, and SHA256SUMS.txt!
	s2, err := ExportGitMirror(dir2, []catalog.Entry{e2, e1}, "https://openface.co", now)
	if err != nil {
		t.Fatalf("ExportGitMirror(2): %v", err)
	}

	if s1.EntryCount != 2 || s1.ManifestFiles != 2 || s2.EntryCount != 2 {
		t.Fatalf("unexpected summary counts: s1=%+v s2=%+v", s1, s2)
	}
	for _, rel := range []string{
		"catalog.jsonl",
		"README.md",
		"SHA256SUMS.txt",
		"manifests/model/Qwen/Qwen3-32B-GGUF.json",
		"manifests/dataset/HuggingFaceFW/fineweb-2--eng_Latn.json",
	} {
		b1, err := os.ReadFile(filepath.Join(dir1, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("missing %s in mirror1: %v", rel, err)
		}
		b2, err := os.ReadFile(filepath.Join(dir2, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("missing %s in mirror2: %v", rel, err)
		}
		if !bytes.Equal(b1, b2) {
			t.Fatalf("non-deterministic output for %s across input orderings", rel)
		}
	}

	// Offline SHA256SUMS.txt verification succeeds.
	verifiedCount, err := VerifyGitMirrorSHA256Sums(dir1)
	if err != nil || verifiedCount != 4 { // 2 manifests + catalog.jsonl + README.md
		t.Fatalf("VerifyGitMirrorSHA256Sums: count=%d err=%v", verifiedCount, err)
	}

	// Verify exported individual manifest carries intact Ed25519 witness signature offline!
	mRaw, err := os.ReadFile(filepath.Join(dir1, "manifests", "model", "Qwen", "Qwen3-32B-GGUF.json"))
	if err != nil {
		t.Fatal(err)
	}
	var loadedManifest manifest.Manifest
	if err := json.Unmarshal(mRaw, &loadedManifest); err != nil {
		t.Fatalf("unmarshal exported manifest: %v", err)
	}
	if loadedManifest.VerifiedWitnessCount() != 1 {
		t.Fatalf("expected exported manifest to retain valid Ed25519 witness signature, got %d", loadedManifest.VerifiedWitnessCount())
	}

	// README contains live counts and accurate --manifest verify instructions.
	readmeBytes, _ := os.ReadFile(filepath.Join(dir1, "README.md"))
	readme := string(readmeBytes)
	if !strings.Contains(readme, "2 (1 models, 1 datasets)") ||
		!strings.Contains(readme, "sha256sum -c SHA256SUMS.txt") ||
		!strings.Contains(readme, "openface verify --manifest manifests/model/<org>/<repo>.json") {
		t.Fatalf("unexpected README contents:\n%s", readme)
	}

	// Tampering with any mirrored file causes VerifyGitMirrorSHA256Sums to fail!
	if err := os.WriteFile(filepath.Join(dir1, "catalog.jsonl"), []byte("tampered\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyGitMirrorSHA256Sums(dir1); err == nil {
		t.Fatal("SECURITY: VerifyGitMirrorSHA256Sums did not detect tampered catalog.jsonl")
	}

	// Malicious path traversal inside SHA256SUMS.txt MUST be rejected!
	evilSums := strings.Repeat("aa", 32) + "  ../escape.txt\n"
	if err := os.WriteFile(filepath.Join(dir1, "SHA256SUMS.txt"), []byte(evilSums), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyGitMirrorSHA256Sums(dir1); !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("SECURITY: VerifyGitMirrorSHA256Sums did not reject traversal path, got err=%v", err)
	}
}

func TestExportGitMirrorPathTraversalRejected(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)

	badCases := []struct {
		name     string
		repoType string
		repoID   string
		subset   string
	}{
		{"dotdot_org", "model", "../etc/passwd", ""},
		{"dotdot_repo", "model", "org/..", ""},
		{"nested_traversal", "model", "org/../../evil", ""},
		{"dotgit_overwrite", "model", ".git/config", ""},
		{"dot_repo", "model", "org/.env", ""},
		{"backslash", "model", `org\evil`, ""},
		{"leading_slash", "model", "/etc/passwd", ""},
		{"three_segments", "model", "org/sub/repo", ""},
		{"subset_traversal", "dataset", "org/ds", "../../pwn"},
		{"invalid_type", "../pwn", "org/model", ""},
		{"null_byte", "model", "org/mod\x00el", ""},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			outDir := filepath.Join(t.TempDir(), "mirror")
			e := makeSignedCatalogEntry(t, tc.repoType, tc.repoID, tc.subset, "rev1", 0, catalog.UpstreamAlive, priv)
			if _, err := ExportGitMirror(outDir, []catalog.Entry{e}, "https://openface.co", now); !errors.Is(err, ErrPathTraversal) {
				t.Fatalf("SECURITY: ExportGitMirror(%+v) expected ErrPathTraversal, got err=%v", tc, err)
			}
		})
	}
}

func TestVerifyGitMirrorRejectsSymlinksAndEscapingParentDir(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	e1 := makeSignedCatalogEntry(t, "model", "Qwen/Qwen3-32B-GGUF", "", "rev1", 0, catalog.UpstreamAlive, priv)
	now := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)

	// 1. Direct file symlink escaping mirror root MUST be rejected with ErrPathTraversal!
	outsideDir := t.TempDir()
	outsideSecret := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("outside-secret-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	dir1 := filepath.Join(t.TempDir(), "mirror-symlink-file")
	if _, err := ExportGitMirror(dir1, []catalog.Entry{e1}, "https://openface.co", now); err != nil {
		t.Fatal(err)
	}
	catPath := filepath.Join(dir1, "catalog.jsonl")
	if err := os.Remove(catPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideSecret, catPath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := VerifyGitMirrorSHA256Sums(dir1); !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("SECURITY: VerifyGitMirrorSHA256Sums accepted symlinked file, got err=%v", err)
	}

	// 2. Intermediate symlinked parent directory escaping mirror root MUST be rejected with ErrPathTraversal!
	dir2 := filepath.Join(t.TempDir(), "mirror-symlink-dir")
	if _, err := ExportGitMirror(dir2, []catalog.Entry{e1}, "https://openface.co", now); err != nil {
		t.Fatal(err)
	}
	origManifestBytes, err := os.ReadFile(filepath.Join(dir2, "manifests", "model", "Qwen", "Qwen3-32B-GGUF.json"))
	if err != nil {
		t.Fatal(err)
	}
	outsideQwenDir := filepath.Join(outsideDir, "Qwen")
	if err := os.MkdirAll(outsideQwenDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideQwenDir, "Qwen3-32B-GGUF.json"), origManifestBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir2, "manifests", "model", "Qwen")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideQwenDir, filepath.Join(dir2, "manifests", "model", "Qwen")); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	if _, err := VerifyGitMirrorSHA256Sums(dir2); !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("SECURITY: VerifyGitMirrorSHA256Sums accepted symlinked parent dir escaping mirror root, got err=%v", err)
	}
}
