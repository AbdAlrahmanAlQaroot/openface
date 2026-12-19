package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

func createTestWebDir(t *testing.T) string {
	t.Helper()
	webDir := filepath.Join(t.TempDir(), "web")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("<!doctype html><html><head><title>OpenFace</title></head><body></body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "app.js"), []byte("console.log('openface');\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return webDir
}

func makeSignedStaticTestEntries(t *testing.T) (pubHex string, jsonl []byte) {
	t.Helper()
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex = hex.EncodeToString(pub)

	makeEntry := func(repoID, ihChar string, size int64) []byte {
		m := manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         repoID,
			RepoType:       "model",
			Revision:       strings.Repeat(ihChar, 40),
			TotalSizeBytes: size,
			InfoHashV2:     strings.Repeat(ihChar, 64),
			Files: []manifest.FileEntry{
				{Path: "config.json", SizeBytes: size, SHA256: strings.Repeat(ihChar, 64)},
			},
			CreatedAt: time.Now().UTC().Truncate(time.Second),
		}
		if err := m.Sign("static-test-witness", priv); err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(catalog.Entry{
			HasTorrentBlob: true,
			Health:         catalog.HealthImmortal,
			Manifest:       m,
		})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	var buf bytes.Buffer
	buf.Write(makeEntry("Qwen/Qwen3-0.6B-FP8", "a", 1024))
	buf.WriteByte('\n')
	buf.Write(makeEntry("meta-llama/Llama-3.2-1B", "b", 2048))
	buf.WriteByte('\n')
	return pubHex, buf.Bytes()
}

func TestBuildStaticFromLocalSnapshotFailClosedAndGzip(t *testing.T) {
	t.Setenv("OPENFACE_PROXY", "")
	t.Setenv("OPENFACE_CATALOG_PROXY", "")

	webDir := createTestWebDir(t)
	pubHex, rawJSONL := makeSignedStaticTestEntries(t)

	snapPath := filepath.Join(t.TempDir(), "catalog.jsonl")
	if err := os.WriteFile(snapPath, rawJSONL, 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Fail-closed: snapshot signed by non-built-in key MUST fail without --trusted-witnesses or --allow-unverified.
	outFail := filepath.Join(t.TempDir(), "site-fail")
	err := cmdBuildStaticWithWriter(context.Background(), []string{
		"--snapshot", snapPath,
		"--web-dir", webDir,
		"--out", outFail,
	}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "Ed25519 witness verification") {
		t.Fatalf("expected fail-closed witness verification error, got %v", err)
	}

	// 2. With matching --trusted-witnesses, build succeeds and prints deploy tips.
	outOK := filepath.Join(t.TempDir(), "site-ok")
	var textBuf bytes.Buffer
	err = cmdBuildStaticWithWriter(context.Background(), []string{
		"--snapshot", snapPath,
		"--web-dir", webDir,
		"--out", outOK,
		"--trusted-witnesses", pubHex,
		"--base-url", "https://mirror.example/openface",
	}, &textBuf)
	if err != nil {
		t.Fatalf("build-static verified jsonl: %v", err)
	}
	outText := textBuf.String()
	for _, want := range []string{"Built OpenFace static snapshot site", "2 verified", "IPFS", "Codeberg Pages", "Cloudflare Pages", ".onion"} {
		if !strings.Contains(outText, want) {
			t.Fatalf("expected %q in build-static output:\n%s", want, outText)
		}
	}
	for _, rel := range []string{"index.html", "data/catalog-slim.json", "data/catalog-slim.json.gz", "data/static-config.json", "data/stats.json", "data/manifest.json"} {
		if _, statErr := os.Stat(filepath.Join(outOK, rel)); statErr != nil {
			t.Fatalf("expected generated artifact %s: %v", rel, statErr)
		}
	}

	// 3. Gzipped snapshot (.jsonl.gz) + --max-entries 1 + --json output.
	gzPath := filepath.Join(t.TempDir(), "catalog.jsonl.gz")
	var gzBuf bytes.Buffer
	zw := gzip.NewWriter(&gzBuf)
	if _, err := zw.Write(rawJSONL); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gzPath, gzBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	outGZ := filepath.Join(t.TempDir(), "site-gz")
	var jsonBuf bytes.Buffer
	err = cmdBuildStaticWithWriter(context.Background(), []string{
		"--snapshot", gzPath,
		"--web-dir", webDir,
		"--out", outGZ,
		"--trusted-witnesses", pubHex,
		"--max-entries", "1",
		"--json",
	}, &jsonBuf)
	if err != nil {
		t.Fatalf("build-static gzipped jsonl: %v", err)
	}
	var summary struct {
		OutDir       string `json:"out_dir"`
		EntryCount   int    `json:"entry_count"`
		FilesWritten int    `json:"files_written"`
	}
	if err := json.Unmarshal(jsonBuf.Bytes(), &summary); err != nil {
		t.Fatalf("unmarshal json summary: %v\nraw:\n%s", err, jsonBuf.String())
	}
	if summary.EntryCount != 1 || summary.FilesWritten < 6 {
		t.Fatalf("unexpected build-static json summary: %+v", summary)
	}

	// 4. --allow-unverified permits building without matching witness pin.
	outUnv := filepath.Join(t.TempDir(), "site-unverified")
	if err := cmdBuildStaticWithWriter(context.Background(), []string{
		"--snapshot", snapPath,
		"--web-dir", webDir,
		"--out", outUnv,
		"--allow-unverified",
	}, &bytes.Buffer{}); err != nil {
		t.Fatalf("build-static --allow-unverified: %v", err)
	}
}

func TestBuildStaticFromHTTPAPIAndBadProxyRedaction(t *testing.T) {
	t.Setenv("OPENFACE_PROXY", "")
	t.Setenv("OPENFACE_CATALOG_PROXY", "")
	t.Setenv("OPENFACE_HOME", t.TempDir())

	webDir := createTestWebDir(t)
	pubHex, rawJSONL := makeSignedStaticTestEntries(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/snapshot/catalog.jsonl" {
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write(rawJSONL)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	outDir := filepath.Join(t.TempDir(), "site-api")
	var buf bytes.Buffer
	err := cmdBuildStaticWithWriter(context.Background(), []string{
		"--api", srv.URL,
		"--web-dir", webDir,
		"--out", outDir,
		"--trusted-witnesses", pubHex,
		"--json",
	}, &buf)
	if err != nil {
		t.Fatalf("build-static from API: %v", err)
	}
	if !strings.Contains(buf.String(), `"entry_count": 2`) {
		t.Fatalf("unexpected API build-static json:\n%s", buf.String())
	}

	// Invalid --catalog-proxy redacts credentials in error.
	badErr := cmdBuildStaticWithWriter(context.Background(), []string{
		"--api", srv.URL,
		"--web-dir", webDir,
		"--out", filepath.Join(t.TempDir(), "site-bad"),
		"--catalog-proxy", "ftp://user:mysecret@proxy.example:8080",
	}, &bytes.Buffer{})
	if badErr == nil {
		t.Fatal("expected invalid --catalog-proxy to fail")
	}
	if strings.Contains(badErr.Error(), "mysecret") {
		t.Fatalf("SECURITY: proxy password leaked in build-static error: %v", badErr)
	}
}
