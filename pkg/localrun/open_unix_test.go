//go:build unix

package localrun

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/manifest"
)

func TestHashRegularFileNoFollowRejectsFIFOWithoutHanging(t *testing.T) {
	dir := t.TempDir()
	fifoPath := filepath.Join(dir, "model-Q4_K_M.gguf")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, _, err := hashRegularFileCtx(context.Background(), fifoPath, make([]byte, 4096))
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected FIFO to be rejected by hashRegularFileCtx")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SECURITY: hashRegularFileCtx hung on FIFO instead of failing closed with O_NONBLOCK")
	}

	m := &manifest.Manifest{
		RepoID: "org/fifo-test",
		Files: []manifest.FileEntry{
			{Path: "model-Q4_K_M.gguf", SizeBytes: 0, SHA256: strings.Repeat("a", 64)},
		},
	}
	if err := VerifyRepoFilesOnDisk(context.Background(), m, dir, nil); !errors.Is(err, ErrVerificationFailed) {
		t.Fatalf("expected ErrVerificationFailed for FIFO in VerifyRepoFilesOnDisk, got %v", err)
	}
}
