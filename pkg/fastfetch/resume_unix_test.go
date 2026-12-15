//go:build unix

package fastfetch

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestResumableDownloadRejectsHardlinkPartAndMeta(t *testing.T) {
	const chunkSz = 256 * 1024
	payload, wantSHA := makeDeterministicPayload(chunkSz*2, 11)
	client := &http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			resp, _ := serveRangePayload(payload, r)
			return resp, nil
		}),
	}

	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("precious-hardlink-target"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Pre-planted hardlink at <DestPath>.part must be rejected without touching victim.
	dest1 := filepath.Join(dir, "model-hl-part.gguf")
	if err := os.Link(victim, dest1+".part"); err != nil {
		t.Fatalf("os.Link .part: %v", err)
	}
	_, err := Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/model-hl-part.gguf"},
		DestPath:       dest1,
		ExpectedSHA256: wantSHA,
		Concurrency:    2,
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		HTTPClient:     client,
	})
	if err == nil || !strings.Contains(err.Error(), "hardlinked") {
		t.Fatalf("SECURITY: hardlinked .part must be rejected, got %v", err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "precious-hardlink-target" {
		t.Fatalf("SECURITY: hardlink victim was modified/truncated: %q", string(got))
	}

	// 2. Pre-planted hardlink at <DestPath>.part.meta must be rejected without creating .part or touching victim.
	dest2 := filepath.Join(dir, "model-hl-meta.gguf")
	if err := os.Link(victim, dest2+".part.meta"); err != nil {
		t.Fatalf("os.Link .part.meta: %v", err)
	}
	_, err = Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/model-hl-meta.gguf"},
		DestPath:       dest2,
		ExpectedSHA256: wantSHA,
		Concurrency:    2,
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		HTTPClient:     client,
	})
	if err == nil || !strings.Contains(err.Error(), "hardlinked") {
		t.Fatalf("SECURITY: hardlinked .part.meta must be rejected, got %v", err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "precious-hardlink-target" {
		t.Fatalf("SECURITY: hardlink meta victim was modified: %q", string(got))
	}
	if _, statErr := os.Stat(dest2 + ".part"); !os.IsNotExist(statErr) {
		t.Fatalf("expected no .part created when .part.meta hardlink check failed")
	}
}

func TestResumableDownloadRespectsExternalFlockWithoutTruncation(t *testing.T) {
	const chunkSz = 256 * 1024
	payload, wantSHA := makeDeterministicPayload(chunkSz*2, 12)
	client := &http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			resp, _ := serveRangePayload(payload, r)
			return resp, nil
		}),
	}

	dest := filepath.Join(t.TempDir(), "externally-locked.gguf")
	partPath := dest + ".part"
	sentinel := "active-other-process-partial-bytes"

	holder, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.WriteString(sentinel); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("syscall.Flock setup: %v", err)
	}

	_, err = Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/externally-locked.gguf"},
		DestPath:       dest,
		ExpectedSHA256: wantSHA,
		Concurrency:    2,
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		HTTPClient:     client,
	})
	if err == nil || !strings.Contains(err.Error(), "already in progress") {
		t.Fatalf("expected flock busy error when another process holds .part, got %v", err)
	}

	got, err := os.ReadFile(partPath)
	if err != nil || string(got) != sentinel {
		t.Fatalf("SECURITY: locked .part file was truncated/clobbered: got=%q err=%v", string(got), err)
	}
}

func TestCommitPartFileRejectsSwappedInode(t *testing.T) {
	// 1. Attacker moves partPath aside (keeping f at nlink==1) and plants a different file at partPath.
	//    commitPartFile MUST reject because (dev, ino) of f.Stat() != os.Lstat(partPath).
	dir := t.TempDir()
	dest := filepath.Join(dir, "verified.gguf")
	partPath := dest + ".part"
	metaPath := dest + ".part.meta"

	f, err := openAndLockPartFile(partPath, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("verified-payload"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}

	if err := os.Rename(partPath, filepath.Join(dir, "moved-aside.part")); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := os.WriteFile(partPath, []byte("evil-swapped-payload"), 0o644); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}

	err = commitPartFile(f, partPath, metaPath, dest)
	if err == nil || !strings.Contains(err.Error(), "swapped") {
		t.Fatalf("SECURITY: commitPartFile must reject swapped (dev, ino) file, got %v", err)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatal("SECURITY: swapped file must never be renamed to DestPath")
	}

	// 2. Attacker overwrites partPath via rename (making f unlinked with nlink==0).
	dest2 := filepath.Join(dir, "verified2.gguf")
	partPath2 := dest2 + ".part"
	f2, err := openAndLockPartFile(partPath2, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	attackerPath := filepath.Join(dir, "evil.tmp")
	if err := os.WriteFile(attackerPath, []byte("evil-overwritten"), 0o644); err != nil {
		_ = f2.Close()
		t.Fatal(err)
	}
	if err := os.Rename(attackerPath, partPath2); err != nil {
		_ = f2.Close()
		t.Fatal(err)
	}
	err = commitPartFile(f2, partPath2, "", dest2)
	if err == nil || !strings.Contains(err.Error(), "swapped") {
		t.Fatalf("SECURITY: commitPartFile must reject unlinked/overwritten file, got %v", err)
	}
	if _, statErr := os.Stat(dest2); !os.IsNotExist(statErr) {
		t.Fatal("SECURITY: overwritten file must never be renamed to DestPath")
	}
}
