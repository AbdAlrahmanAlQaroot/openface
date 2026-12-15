//go:build unix

package localmodels

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestScanDoesNotHangOnManifestFIFO(t *testing.T) {
	root := t.TempDir()
	openfaceDir := filepath.Join(root, "openface")
	modelDir := filepath.Join(openfaceDir, "org__fifo-model")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, "model.gguf"), []byte("weights"), 0o644); err != nil {
		t.Fatal(err)
	}
	fifoManifest := filepath.Join(modelDir, "trap.manifest.json")
	if err := syscall.Mkfifo(fifoManifest, 0o600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}

	ollamaDir := filepath.Join(root, "ollama")
	ollamaManifestDir := filepath.Join(ollamaDir, "manifests", "registry.ollama.ai", "library", "fifo")
	if err := os.MkdirAll(ollamaManifestDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(ollamaManifestDir, "latest"), 0o600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := Scan(context.Background(), ScanOptions{
			OpenFaceDirs:    []string{openfaceDir},
			OllamaDir:       ollamaDir,
			DisableDefaults: true,
		})
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Scan returned unexpected error with FIFO present: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SECURITY: localmodels.Scan hung on FIFO manifest file")
	}
}
