package catalog

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func makeVerifiedTestEntry(t *testing.T, store *Store, repoType, repoID, subset, rev string, tier int) *Entry {
	t.Helper()
	payload := []byte("openface-canary-test-" + repoID + "-" + subset)
	res, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "model.safetensors",
			Size:    int64(len(payload)),
			Open:    func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(payload)), nil },
		},
	}, torrentpack.PackOptions{
		Name: torrentpack.CanonicalSubsetName(repoID, subset, rev),
	})
	if err != nil {
		t.Fatalf("PackStream: %v", err)
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       repoType,
		Subset:         subset,
		Revision:       rev,
		Tier:           tier,
		TotalSizeBytes: res.TotalBytes,
		PieceLength:    res.PieceLength,
		InfoHashV1:     res.InfoHashV1,
		InfoHashV2:     res.InfoHashV2,
		MagnetURI:      res.MagnetURI,
		Files: []manifest.FileEntry{
			{
				Path:       res.Files[0].Path,
				SizeBytes:  res.Files[0].SizeBytes,
				SHA256:     res.Files[0].SHA256Hex,
				PiecesRoot: res.Files[0].PiecesRootHex,
			},
		},
		Security:  manifest.SecurityAudit{Status: "safe"},
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	entry, err := store.UpsertManifest(m, res.TorrentBytes)
	if err != nil {
		t.Fatalf("UpsertManifest: %v", err)
	}
	return entry
}

func TestUpstreamCanaryHysteresisAndPriority(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	makeVerifiedTestEntry(t, store, "model", "org/tier0-alive", "", "111111111111", 0)
	makeVerifiedTestEntry(t, store, "model", "org/tier2-deleted", "", "222222222222", 2)
	makeVerifiedTestEntry(t, store, "dataset", "org/ds-multi", "eng", "333333333333", 1)
	makeVerifiedTestEntry(t, store, "dataset", "org/ds-multi", "fra", "333333333333", 1)

	t0 := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)

	// 1. Single or rapid 404 observations MUST NOT flip status to deleted (prevents transient HF blips).
	changed, status := store.RecordUpstreamCheck("model", "org/tier2-deleted", UpstreamDeleted, "", t0)
	if changed || status != "" {
		t.Fatalf("1st 404 should not confirm deletion: changed=%v status=%q", changed, status)
	}
	changed, status = store.RecordUpstreamCheck("model", "org/tier2-deleted", UpstreamDeleted, "", t0.Add(2*time.Hour))
	if changed || status != "" {
		t.Fatalf("2nd 404 after 2h should not confirm deletion: changed=%v status=%q", changed, status)
	}
	// 3rd observation after only 4h (< 6h span) still MUST NOT confirm.
	changed, status = store.RecordUpstreamCheck("model", "org/tier2-deleted", UpstreamDeleted, "", t0.Add(4*time.Hour))
	if changed || status != "" {
		t.Fatalf("3rd 404 at 4h (<6h span) should not confirm deletion: changed=%v status=%q", changed, status)
	}
	// Transient recovery resets streak completely.
	changed, status = store.RecordUpstreamCheck("model", "org/tier2-deleted", UpstreamAlive, "222222222222", t0.Add(5*time.Hour))
	if !changed || status != UpstreamAlive {
		t.Fatalf("expected recovery to alive: changed=%v status=%q", changed, status)
	}

	// 2. Now simulate genuine sustained deletion: 3 observations spanning >= 6h.
	t1 := t0.Add(10 * time.Hour)
	store.RecordUpstreamCheck("model", "org/tier2-deleted", UpstreamDeleted, "", t1)
	store.RecordUpstreamCheck("model", "org/tier2-deleted", UpstreamDeleted, "", t1.Add(3*time.Hour))
	changed, status = store.RecordUpstreamCheck("model", "org/tier2-deleted", UpstreamDeleted, "", t1.Add(6*time.Hour))
	if !changed || status != UpstreamDeleted {
		t.Fatalf("expected confirmed deleted after 3 checks over 6h: changed=%v status=%q", changed, status)
	}

	// 3. Modified revision detection across all subsets of a multi-subset dataset.
	changed, status = store.RecordUpstreamCheck("dataset", "org/ds-multi", UpstreamAlive, "999999999999", t1)
	if !changed || status != UpstreamModified {
		t.Fatalf("expected modified status on new upstream sha: changed=%v status=%q", changed, status)
	}
	subFra, ok := store.GetSubset("dataset", "org/ds-multi", "fra")
	if !ok || subFra.UpstreamStatus != UpstreamModified || subFra.UpstreamLatestRev != "999999999999" {
		t.Fatalf("expected all subsets to share upstream status update: %+v", subFra)
	}

	// 4. Stats report rescued_count == 1 and health=rescued filter returns only the rescued repo.
	st := store.Stats()
	if st.RescuedCount != 1 {
		t.Fatalf("RescuedCount=%d want 1", st.RescuedCount)
	}
	rescuedPage := store.SearchPaginated(QueryFilters{Health: "rescued", Tier: -1})
	if rescuedPage.Total != 1 || rescuedPage.Items[0].Manifest.RepoID != "org/tier2-deleted" {
		t.Fatalf("expected health=rescued filter to return org/tier2-deleted, got total=%d", rescuedPage.Total)
	}

	// 5. Default "endangered" sort MUST promote the rescued Tier-2 archive above Tier-0 alive archive!
	page := store.SearchPaginated(QueryFilters{RepoType: "model", Tier: -1, SortBy: "endangered"})
	if len(page.Items) < 2 || page.Items[0].Manifest.RepoID != "org/tier2-deleted" {
		t.Fatalf("expected rescued archive to sort first in endangered mode, got %+v", page.Items[0].Manifest.RepoID)
	}
}
