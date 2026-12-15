//go:build unix

package snapshotcache

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReadRegularFileBoundedRejectsFIFOWithoutHanging(t *testing.T) {
	dir := t.TempDir()
	fifoPath := filepath.Join(dir, "catalog.jsonl")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := readRegularFileBounded(fifoPath, 1<<20, false)
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("SECURITY: expected readRegularFileBounded to reject FIFO")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SECURITY: readRegularFileBounded hung on FIFO instead of failing closed with O_NONBLOCK")
	}
}
