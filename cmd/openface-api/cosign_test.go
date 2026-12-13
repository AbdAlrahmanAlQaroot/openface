package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func TestCoSignEndpoint(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pub1, priv1, _ := ed25519.GenerateKey(rand.Reader)
	pub2, priv2, _ := ed25519.GenerateKey(rand.Reader)
	_, privUnauth, _ := ed25519.GenerateKey(rand.Reader)

	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "model.safetensors",
			Size:    12,
			Open:    func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader([]byte("cosign-bytes"))), nil },
		},
	}, torrentpack.PackOptions{Name: "Qwen--Qwen3-Test@1234567890ab"})
	if err != nil {
		t.Fatal(err)
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen3-Test",
		RepoType:       "model",
		Revision:       "1234567890ab",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
		Files: []manifest.FileEntry{
			{
				Path:       pack.Files[0].Path,
				SizeBytes:  pack.Files[0].SizeBytes,
				SHA256:     pack.Files[0].SHA256Hex,
				PiecesRoot: pack.Files[0].PiecesRootHex,
			},
		},
		Security:  manifest.SecurityAudit{Status: "safe"},
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	if err := m.Sign("primary-witness", priv1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertManifest(m, pack.TorrentBytes); err != nil {
		t.Fatal(err)
	}

	h := buildRouter(store, "", apiConfig{
		trustedWitnesses: map[string]bool{hex.EncodeToString(pub1): true},
		cosignWitnesses:  map[string]bool{hex.EncodeToString(pub1): true, hex.EncodeToString(pub2): true},
		publishToken:     "secret-token",
	})

	// 1. Unauthorized key -> 403.
	badM := m
	badM.Attestations = nil
	_ = badM.Sign("unauth", privUnauth)
	bodyBad, _ := json.Marshal(map[string]any{
		"repo_type":   "model",
		"repo_id":     m.RepoID,
		"infohash_v2": m.InfoHashV2,
		"attestation": badM.Attestations[0],
	})
	recBad := httptest.NewRecorder()
	h.ServeHTTP(recBad, httptest.NewRequest(http.MethodPost, "/api/v1/witnesses/cosign", bytes.NewReader(bodyBad)))
	if recBad.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unallowlisted witness, got %d (%s)", recBad.Code, recBad.Body.String())
	}

	// 2. Allowlisted independent witness v2 signature -> 200 and verified_witnesses=2 (zero publish token needed!).
	okM := m
	okM.Attestations = nil
	if err := okM.Sign("university-mirror-witness", priv2); err != nil {
		t.Fatal(err)
	}
	bodyOK, _ := json.Marshal(map[string]any{
		"repo_type":   "model",
		"repo_id":     m.RepoID,
		"infohash_v2": m.InfoHashV2,
		"attestation": okM.Attestations[0],
	})
	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, httptest.NewRequest(http.MethodPost, "/api/v1/witnesses/cosign", bytes.NewReader(bodyOK)))
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for allowlisted co-sign, got %d (%s)", recOK.Code, recOK.Body.String())
	}
	var resp struct {
		Added             bool `json:"added"`
		VerifiedWitnesses int  `json:"verified_witnesses"`
	}
	if err := json.NewDecoder(recOK.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Added || resp.VerifiedWitnesses != 2 {
		t.Fatalf("unexpected co-sign response: %+v", resp)
	}

	// 3. Read-only mirror -> 403.
	hRO := buildRouter(store, "", apiConfig{
		readOnly:        true,
		cosignWitnesses: map[string]bool{hex.EncodeToString(pub2): true},
	})
	recRO := httptest.NewRecorder()
	hRO.ServeHTTP(recRO, httptest.NewRequest(http.MethodPost, "/api/v1/witnesses/cosign", bytes.NewReader(bodyOK)))
	if recRO.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on read-only mirror, got %d", recRO.Code)
	}
}

func TestRepoDetailDatasetSubsetSwitcher(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"eng_Latn", "fra_Latn"} {
		pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
			{
				RelPath: sub + "/train.parquet",
				Size:    int64(len(sub) + 5),
				Open:    func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader([]byte("data-" + sub))), nil },
			},
		}, torrentpack.PackOptions{Name: torrentpack.CanonicalSubsetName("HuggingFaceFW/fineweb-2", sub, "abc123456789")})
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.UpsertManifest(manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         "HuggingFaceFW/fineweb-2",
			RepoType:       "dataset",
			Subset:         sub,
			Revision:       "abc123456789",
			TotalSizeBytes: pack.TotalBytes,
			PieceLength:    pack.PieceLength,
			InfoHashV1:     pack.InfoHashV1,
			InfoHashV2:     pack.InfoHashV2,
			MagnetURI:      pack.MagnetURI,
			CreatedAt:      time.Now().UTC().Truncate(time.Second),
		}, pack.TorrentBytes)
		if err != nil {
			t.Fatal(err)
		}
	}

	h := buildRouter(store, "", apiConfig{})

	// Exact match without ?subset= or ?default_subset=1 MUST return 404 (preserves v0.3.x hfproxy/pull safety).
	recExact := httptest.NewRecorder()
	h.ServeHTTP(recExact, httptest.NewRequest(http.MethodGet, "/api/v1/repos/dataset/HuggingFaceFW/fineweb-2", nil))
	if recExact.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unsubsetted request without ?default_subset=1, got %d", recExact.Code)
	}

	// Explicit ?default_subset=1 (Web UI) resolves the first subset AND includes subsets[] switcher list.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/repos/dataset/HuggingFaceFW/fineweb-2?default_subset=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for multi-subset repo with ?default_subset=1, got %d (%s)", rec.Code, rec.Body.String())
	}
	var got catalog.Entry
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Manifest.Subset != "eng_Latn" || len(got.Subsets) != 2 || got.SubsetCount != 2 {
		t.Fatalf("unexpected subset switcher response: subset=%q count=%d subsets=%+v", got.Manifest.Subset, got.SubsetCount, got.Subsets)
	}

	// Explicit ?subset=fra_Latn switches cleanly while preserving full subsets[] list.
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/repos/dataset/HuggingFaceFW/fineweb-2?subset=fra_Latn", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 for ?subset=fra_Latn, got %d", rec2.Code)
	}
	var got2 catalog.Entry
	if err := json.NewDecoder(rec2.Body).Decode(&got2); err != nil {
		t.Fatal(err)
	}
	if got2.Manifest.Subset != "fra_Latn" || len(got2.Subsets) != 2 {
		t.Fatalf("unexpected switched subset response: subset=%q subsets=%+v", got2.Manifest.Subset, got2.Subsets)
	}
}
