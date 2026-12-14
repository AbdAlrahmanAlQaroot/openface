//go:build !windows

package localui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestFindRejectsFIFOAndSpecialDeviceWithoutHanging(t *testing.T) {
	tmpDir := t.TempDir()
	fifoPath := filepath.Join(tmpDir, "hang.fifo")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	symPath := filepath.Join(tmpDir, "sym-to-fifo")
	if err := os.Symlink(fifoPath, symPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	srv, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://openface.co",
		SeedHome:         filepath.Join(tmpDir, "seed"),
		SnapshotCacheDir: filepath.Join(tmpDir, "cache"),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	h := srv.Handler()

	targets := []string{fifoPath, symPath}
	if _, err := os.Stat("/dev/zero"); err == nil {
		targets = append(targets, "/dev/zero")
	}

	for _, target := range targets {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func(p string) {
			body, _ := json.Marshal(map[string]any{"path": p})
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/find", bytes.NewReader(body))
			req.Host = "127.0.0.1:8787"
			req.Header.Set("X-OpenFace-Token", srv.CSRFToken())
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			done <- rec
		}(target)

		select {
		case rec := <-done:
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400 for non-regular file %q, got %d (%s)", target, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "regular file") {
				t.Fatalf("expected regular-file rejection error for %q, got %s", target, rec.Body.String())
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("POST /api/find hung on special file %q", target)
		}
	}
}
