package main

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

func TestEndangeredServiceByteBudgetGzipETagAndCaching(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	makeTorrent := func(label string) (string, []byte) {
		infoDict := fmt.Sprintf("d4:name%d:%se", len(label), label)
		sum := sha256.Sum256([]byte(infoDict))
		return hex.EncodeToString(sum[:]), []byte("d4:info" + infoDict + "e")
	}
	makeFiles := func(n int) []manifest.FileEntry {
		files := make([]manifest.FileEntry, n)
		for i := 0; i < n; i++ {
			files[i] = manifest.FileEntry{
				Path:       fmt.Sprintf("data/shard-%05d-of-%05d.parquet", i, n),
				SizeBytes:  1024,
				SHA256:     fmt.Sprintf("%064x", i+1000),
				PiecesRoot: fmt.Sprintf("%064x", i+2000),
			}
		}
		return files
	}

	// 1. Add a Tier-0 model (must always be included).
	t0IH, t0Blob := makeTorrent("tier0-flagship")
	t0 := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/tier0-flagship",
		RepoType:       "model",
		Revision:       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Tier:           0,
		TotalSizeBytes: 100 << 20,
		PieceLength:    1 << 20,
		InfoHashV2:     t0IH,
		Files:          makeFiles(10),
	}
	if _, err := store.UpsertManifest(t0, t0Blob); err != nil {
		t.Fatal(err)
	}

	// 2. Add a giant Tier-1 dataset with 1,000 files (~250 KiB JSON).
	gIH, gBlob := makeTorrent("giant-5k-dataset")
	giant := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/giant-5k-dataset",
		RepoType:       "dataset",
		Revision:       "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		Tier:           1,
		TotalSizeBytes: 500 << 20,
		PieceLength:    1 << 20,
		InfoHashV2:     gIH,
		Files:          makeFiles(1000),
	}
	if _, err := store.UpsertManifest(giant, gBlob); err != nil {
		t.Fatal(err)
	}

	// 3. Add 15 normal Tier-1 models (~2 KiB each).
	for i := 0; i < 15; i++ {
		sIH, sBlob := makeTorrent(fmt.Sprintf("small-model-%02d", i))
		m := manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         fmt.Sprintf("org/small-model-%02d", i),
			RepoType:       "model",
			Revision:       "cccccccccccccccccccccccccccccccccccccccc",
			Tier:           1,
			TotalSizeBytes: 50 << 20,
			PieceLength:    1 << 20,
			InfoHashV2:     sIH,
			Files:          makeFiles(3),
		}
		if _, err := store.UpsertManifest(m, sBlob); err != nil {
			t.Fatal(err)
		}
	}

	svc := newEndangeredService(store, nil, apiConfig{})
	svc.maxBytes = 200 << 10 // 200 KiB budget to exercise skipping the ~250 KiB giant dataset
	svc.hbTTL = 50 * time.Millisecond

	// Request with Accept-Encoding: gzip.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/swarm/endangered?limit=500&verified=true", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	svc.handleEndangered(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected pre-gzipped response, got Content-Encoding=%q", rec.Header().Get("Content-Encoding"))
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected non-empty ETag")
	}

	gzr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	rawBody, err := io.ReadAll(gzr)
	_ = gzr.Close()
	if err != nil {
		t.Fatalf("read gzip: %v", err)
	}
	if len(rawBody) > svc.maxBytes+1024 {
		t.Fatalf("expected non-slim payload capped near %d bytes, got %d", svc.maxBytes, len(rawBody))
	}

	var payload struct {
		Strategy string          `json:"strategy"`
		Count    int             `json:"count"`
		Items    []catalog.Entry `json:"items"`
	}
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	if payload.Count != len(payload.Items) || payload.Count < 16 {
		t.Fatalf("expected Tier-0 + all 15 small models packed (count>=16), got count=%d", payload.Count)
	}
	hasTier0 := false
	hasGiant := false
	for _, it := range payload.Items {
		if it.Manifest.RepoID == "org/tier0-flagship" {
			hasTier0 = true
		}
		if it.Manifest.RepoID == "org/giant-5k-dataset" {
			hasGiant = true
		}
	}
	if !hasTier0 {
		t.Fatal("Tier-0 model missing from endangered response")
	}
	if hasGiant {
		t.Fatal("giant Tier-1 dataset should have been skipped under byte budget instead of starving smaller models")
	}

	// Verify 304 Not Modified on matching ETag.
	req304 := httptest.NewRequest(http.MethodGet, "/api/v1/swarm/endangered?limit=500&verified=true", nil)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	svc.handleEndangered(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified on matching ETag, got %d", rec304.Code)
	}

	// Verify slim=1 includes ALL items including the giant dataset (since slim omits Manifest.Files).
	reqSlim := httptest.NewRequest(http.MethodGet, "/api/v1/swarm/endangered?limit=500&verified=true&slim=1", nil)
	recSlim := httptest.NewRecorder()
	svc.handleEndangered(recSlim, reqSlim)
	if recSlim.Code != http.StatusOK {
		t.Fatalf("expected slim 200, got %d", recSlim.Code)
	}
	if !strings.Contains(recSlim.Body.String(), "org/giant-5k-dataset") {
		t.Fatal("expected slim=1 response to include giant-5k-dataset")
	}

	// Verify POST returns 405.
	reqPost := httptest.NewRequest(http.MethodPost, "/api/v1/swarm/endangered", nil)
	recPost := httptest.NewRecorder()
	svc.handleEndangered(recPost, reqPost)
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on POST, got %d", recPost.Code)
	}
}
