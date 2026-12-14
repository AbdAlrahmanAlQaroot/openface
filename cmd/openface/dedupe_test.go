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

func TestRunDedupeMultiHardlinkInodeReclaimsDiskSpace(t *testing.T) {
	root := t.TempDir()
	payload := bytes.Repeat([]byte("MULTI-HARDLINK-BLOB"), 4*1024)

	// Inode 1: a1 and a2 hardlinked together (nlink=2)
	a1 := filepath.Join(root, "a1.bin")
	a2 := filepath.Join(root, "a2.bin")
	if err := os.WriteFile(a1, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(a1, a2); err != nil {
		t.Skipf("hardlinks unsupported: %v", err)
	}

	// Inode 2: b1 and b2 hardlinked together (nlink=2), identical bytes to Inode 1
	b1 := filepath.Join(root, "b1.bin")
	b2 := filepath.Join(root, "b2.bin")
	if err := os.WriteFile(b1, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(b1, b2); err != nil {
		t.Fatal(err)
	}

	// Dry-run: must detect both paths of duplicate inode 2 and report full reclaimable size once.
	dry, err := runDedupe(dedupeOptions{Dirs: []string{root}, MinSizeBytes: 1024, Apply: false})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if dry.DuplicatesFound != 2 || dry.ReclaimableBytes != int64(len(payload)) {
		t.Fatalf("expected 2 duplicate paths and %d reclaimable bytes, got %+v", len(payload), dry)
	}

	// Apply: must relink BOTH b1 and b2 onto inode 1 so ALL 4 files share one inode and space is reclaimed!
	applied, err := runDedupe(dedupeOptions{Dirs: []string{root}, MinSizeBytes: 1024, Apply: true})
	if err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	if applied.DuplicatesLinked != 2 || applied.ReclaimedBytes != int64(len(payload)) {
		t.Fatalf("expected 2 linked and %d reclaimed, got %+v", len(payload), applied)
	}
	fiA1, _ := os.Stat(a1)
	for _, p := range []string{a2, b1, b2} {
		fi, err := os.Stat(p)
		if err != nil || !os.SameFile(fiA1, fi) {
			t.Fatalf("expected %s to share keeper inode with %s (err=%v)", p, a1, err)
		}
	}

	// Verify re-run is idempotent: 0 duplicates, 3 already linked.
	again, err := runDedupe(dedupeOptions{Dirs: []string{root}, MinSizeBytes: 1024, Apply: true})
	if err != nil {
		t.Fatal(err)
	}
	if again.DuplicatesFound != 0 || again.AlreadyLinked != 3 {
		t.Fatalf("expected 0 duplicates and 3 already linked on re-run, got %+v", again)
	}
}

func TestDedupePartitionKeySeparatesWindowsVolumes(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "x.bin")
	_ = os.WriteFile(f, []byte("abcd"), 0o644)
	fi, _ := os.Stat(f)

	kC1 := buildDedupePartitionKey("deadbeef", dedupeFile{info: fi, vol: "c:", hasUnix: false})
	kC2 := buildDedupePartitionKey("deadbeef", dedupeFile{info: fi, vol: "C:", hasUnix: false})
	kD := buildDedupePartitionKey("deadbeef", dedupeFile{info: fi, vol: "D:", hasUnix: false})
	if kC1 != kC2 {
		t.Fatalf("expected c: and C: to normalize to same partition key: %+v vs %+v", kC1, kC2)
	}
	if kC1 == kD {
		t.Fatalf("expected C: and D: to have distinct partition keys: %+v", kC1)
	}
}
