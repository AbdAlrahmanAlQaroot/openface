//go:build unix

package main

import (
	"context"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/manifest"
)

func TestVerifyFilesSHA256ParallelRejectsFIFOWithoutHanging(t *testing.T) {
	dir := t.TempDir()
	fifoPath := filepath.Join(dir, "model.safetensors")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- verifyFilesSHA256Parallel(context.Background(), dir, []manifest.FileEntry{
			{Path: "model.safetensors", SizeBytes: 0, SHA256: strings.Repeat("a", 64)},
		}, verifyFilesSHA256Options{
			ReadErrPrefix: "post-P2P verify read",
		})
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("SECURITY: expected FIFO to fail closed in verifyFilesSHA256Parallel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SECURITY: verifyFilesSHA256Parallel hung on FIFO instead of failing closed with O_NONBLOCK")
	}
}
