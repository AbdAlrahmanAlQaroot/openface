package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRunDedupeDryRunApplyAndIdempotency(t *testing.T) {
	root := t.TempDir()
	blobA := filepath.Join(root, "repo-a", "weights.safetensors")
	blobB := filepath.Join(root, "repo-b", "weights.safetensors")
	unique := filepath.Join(root, "repo-c", "other.safetensors")
	sym := filepath.Join(root, "repo-a", "snapshot-link.safetensors")

	for _, p := range []string{blobA, blobB, unique} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	samePayload := bytes.Repeat([]byte("OPENFACE-WEIGHTS"), 8*1024) // 128 KiB
	otherPayload := bytes.Repeat([]byte("DIFFERENT-WEIGHT"), 8*1024)
	if err := os.WriteFile(blobA, samePayload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blobB, samePayload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unique, otherPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(blobA, sym)

	// 1. Dry run must detect 1 duplicate without modifying inodes or touching symlinks.
	dry, err := runDedupe(dedupeOptions{Dirs: []string{root}, MinSizeBytes: 1024, Apply: false})
	if err != nil {
		t.Fatalf("dry-run dedupe failed: %v", err)
	}
	if dry.DuplicatesFound != 1 || dry.DuplicatesLinked != 0 || dry.ReclaimableBytes != int64(len(samePayload)) {
		t.Fatalf("unexpected dry-run report: %+v", dry)
	}
	if dry.SymlinksSkipped != 1 {
		t.Fatalf("expected 1 symlink skipped, got %d", dry.SymlinksSkipped)
	}
	fiA, _ := os.Stat(blobA)
	fiB, _ := os.Stat(blobB)
	if os.SameFile(fiA, fiB) {
		t.Fatal("dry-run must not hardlink files")
	}

	// 2. Apply must hardlink blobB -> blobA while keeping exact file contents and symlink intact.
	applied, err := runDedupe(dedupeOptions{Dirs: []string{root}, MinSizeBytes: 1024, Apply: true})
	if err != nil {
		t.Fatalf("apply dedupe failed: %v", err)
	}
	if applied.DuplicatesLinked != 1 || applied.ReclaimedBytes != int64(len(samePayload)) {
		t.Fatalf("unexpected apply report: %+v", applied)
	}
	fiA2, _ := os.Stat(blobA)
	fiB2, _ := os.Stat(blobB)
	if !os.SameFile(fiA2, fiB2) {
		t.Fatal("expected blobA and blobB to share the same inode after --apply")
	}
	gotB, err := os.ReadFile(blobB)
	if err != nil || !bytes.Equal(gotB, samePayload) {
		t.Fatal("blobB content mismatch after hardlink dedupe")
	}
	if fiSym, err := os.Lstat(sym); err != nil || fiSym.Mode()&os.ModeSymlink == 0 {
		t.Fatal("symlink was unexpectedly altered by dedupe")
	}

	// 3. Re-running dedupe must be 100% idempotent (0 duplicates, 1 already hardlinked).
	again, err := runDedupe(dedupeOptions{Dirs: []string{root}, MinSizeBytes: 1024, Apply: true})
	if err != nil {
		t.Fatal(err)
	}
	if again.DuplicatesFound != 0 || again.AlreadyLinked != 1 {
		t.Fatalf("expected idempotent re-run with 0 duplicates and 1 already linked, got %+v", again)
	}
}

func TestRunDedupeSymlinkedRootPermBoundaryAndTOCTOU(t *testing.T) {
	realRoot := t.TempDir()
	linkRoot := filepath.Join(t.TempDir(), "hub-link")
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	payload := bytes.Repeat([]byte("SYMLINK-ROOT-TEST"), 2048)
	p1 := filepath.Join(realRoot, "a.bin")
	p2 := filepath.Join(realRoot, "b.bin")
	pPriv := filepath.Join(realRoot, "priv.bin")
	privPerm := os.FileMode(0o600)
	if runtime.GOOS == "windows" {
		// On Windows, FileInfo.Mode().Perm() only distinguishes read-only (0444) vs writable (0666).
		privPerm = 0o444
	}
	_ = os.WriteFile(p1, payload, 0o644)
	_ = os.WriteFile(p2, payload, 0o644)
	_ = os.WriteFile(pPriv, payload, 0o644)
	if err := os.Chmod(pPriv, privPerm); err != nil {
		t.Fatalf("chmod priv file: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(pPriv, 0o644) })

	// Symlinked root must scan normally and must NOT merge distinct-permission file with 0644 keeper.
	rep, err := runDedupe(dedupeOptions{Dirs: []string{linkRoot}, MinSizeBytes: 1024, Apply: true})
	if err != nil {
		t.Fatalf("dedupe on symlinked root failed: %v", err)
	}
	if rep.DuplicatesLinked != 1 {
		t.Fatalf("expected exactly 1 duplicate linked (0644 pair only), got %+v", rep)
	}
	fi1, _ := os.Stat(p1)
	fiPriv, _ := os.Stat(pPriv)
	if os.SameFile(fi1, fiPriv) {
		t.Fatal("must not hardlink 0600 file onto 0644 keeper")
	}

	// TOCTOU protection: if target is modified after scan, atomicHardlinkReplace MUST refuse.
	kPath := filepath.Join(realRoot, "k.bin")
	tPath := filepath.Join(realRoot, "t.bin")
	_ = os.WriteFile(kPath, payload, 0o644)
	_ = os.WriteFile(tPath, payload, 0o644)
	kInfo, _ := os.Lstat(kPath)
	tInfo, _ := os.Lstat(tPath)
	// Mutate target concurrently after Lstat.
	newData := append(append([]byte(nil), payload...), []byte("MODIFIED")...)
	_ = os.WriteFile(tPath, newData, 0o644)

	if _, err := atomicHardlinkReplace(
		dedupeFile{path: kPath, info: kInfo, size: kInfo.Size()},
		dedupeFile{path: tPath, info: tInfo, size: tInfo.Size()},
	); err == nil {
		t.Fatal("expected atomicHardlinkReplace to abort on concurrently modified target")
	}
	got, _ := os.ReadFile(tPath)
	if !bytes.Equal(got, newData) {
		t.Fatal("modified target data was clobbered")
	}
}
