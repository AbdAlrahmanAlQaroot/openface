package catalog

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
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

func TestUpstreamRevisionDriftDetectionAndReset(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	rev1 := strings.Repeat("a", 40)
	rev2 := strings.Repeat("b", 40)
	makeVerifiedTestEntry(t, store, "model", "Qwen/DriftModel", "", rev1, 0)

	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	// 1. Invalid SHAs (too short, uppercase hex, non-hex, branch name) MUST NOT mark UpstreamAhead=true.
	for _, badSHA := range []string{
		"",
		"main",
		"abc1234",
		strings.Repeat("B", 40), // uppercase rejected
		strings.Repeat("g", 40), // non-hex rejected
		strings.Repeat("b", 41), // wrong length
	} {
		if drifted := store.RecordUpstreamDrift("model", "Qwen/DriftModel", badSHA, t0); drifted {
			t.Fatalf("invalid SHA %q must not mark drift", badSHA)
		}
		got, _ := store.Get("model", "Qwen/DriftModel")
		if got.UpstreamAhead || got.UpstreamCommitSHA != "" {
			t.Fatalf("invalid SHA %q mutated drift state: ahead=%v sha=%q", badSHA, got.UpstreamAhead, got.UpstreamCommitSHA)
		}
	}

	// 2. Valid 40-char lowercase hex SHA matching current revision keeps UpstreamAhead=false.
	if drifted := store.RecordUpstreamDrift("model", "Qwen/DriftModel", rev1, t0.Add(time.Minute)); drifted {
		t.Fatal("matching SHA must not mark drift")
	}
	got, _ := store.Get("model", "Qwen/DriftModel")
	if got.UpstreamAhead || got.UpstreamCommitSHA != rev1 || got.UpstreamCheckedAt.IsZero() {
		t.Fatalf("unexpected state after matching SHA: %+v", got)
	}

	// 3. Valid 40-char lowercase hex SHA differing from Manifest.Revision marks UpstreamAhead=true!
	if drifted := store.RecordUpstreamDrift("model", "Qwen/DriftModel", rev2, t0.Add(2*time.Minute)); !drifted {
		t.Fatal("different valid 40-char SHA must mark UpstreamAhead=true")
	}
	got, _ = store.Get("model", "Qwen/DriftModel")
	if !got.UpstreamAhead || got.UpstreamCommitSHA != rev2 {
		t.Fatalf("expected UpstreamAhead=true UpstreamCommitSHA=%s, got ahead=%v sha=%q", rev2, got.UpstreamAhead, got.UpstreamCommitSHA)
	}

	// 4. Slim search MUST expose upstream_ahead and upstream_commit_sha cleanly!
	slimPage := store.SearchPaginated(QueryFilters{Tier: -1, Slim: true})
	if len(slimPage.Items) != 1 || !slimPage.Items[0].UpstreamAhead || slimPage.Items[0].UpstreamCommitSHA != rev2 {
		t.Fatalf("expected slim search to preserve upstream_ahead & upstream_commit_sha, got %+v", slimPage.Items)
	}

	// 5. Matching SHA check resets UpstreamAhead=false.
	if drifted := store.RecordUpstreamDrift("model", "Qwen/DriftModel", rev1, t0.Add(3*time.Minute)); drifted {
		t.Fatal("matching SHA should reset drift to false")
	}
	got, _ = store.Get("model", "Qwen/DriftModel")
	if got.UpstreamAhead {
		t.Fatal("expected UpstreamAhead=false after matching SHA check")
	}

	// 6. Re-drift to rev2, then UpsertManifest with fresh revision rev2 MUST reset UpstreamAhead=false!
	if !store.RecordUpstreamDrift("model", "Qwen/DriftModel", rev2, t0.Add(4*time.Minute)) {
		t.Fatal("expected drift before refresh upsert")
	}
	makeVerifiedTestEntry(t, store, "model", "Qwen/DriftModel", "", rev2, 0)
	gotAfterUpsert, _ := store.Get("model", "Qwen/DriftModel")
	if gotAfterUpsert.UpstreamAhead || gotAfterUpsert.UpstreamCommitSHA != "" {
		t.Fatalf("fresh revision UpsertManifest must reset UpstreamAhead=false, got ahead=%v sha=%q",
			gotAfterUpsert.UpstreamAhead, gotAfterUpsert.UpstreamCommitSHA)
	}
}

func TestMultiOrgFilterCapAndSnapshotSlimPreGzipSingleflight(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	rev1 := strings.Repeat("1", 40)
	rev2 := strings.Repeat("2", 40)
	makeVerifiedTestEntry(t, store, "model", "Qwen/ModelA", "", rev1, 0)
	makeVerifiedTestEntry(t, store, "model", "deepseek-ai/ModelB", "", rev1, 0)
	makeVerifiedTestEntry(t, store, "model", "mistralai/ModelC", "", rev1, 1)
	store.RecordUpstreamDrift("model", "Qwen/ModelA", rev2, time.Now().UTC())

	// Multi-org CSV filter (case-insensitive)
	res := store.SearchPaginated(QueryFilters{Org: "DEEPSEEK-AI, qwen", Tier: -1})
	if res.Total != 2 {
		t.Fatalf("expected 2 entries for multi-org filter, got %d", res.Total)
	}

	// Cap at 25 orgs: 26th org ("mistralai") is ignored when preceded by 25 unique orgs!
	var orgs []string
	for i := 0; i < 25; i++ {
		orgs = append(orgs, fmt.Sprintf("org%02d", i))
	}
	orgs = append(orgs, "mistralai")
	capped := store.SearchPaginated(QueryFilters{Org: strings.Join(orgs, ","), Tier: -1})
	if capped.Total != 0 {
		t.Fatalf("expected 26th org to be capped out (max 25), got %d matches", capped.Total)
	}

	// Concurrent singleflight slim pre-gzipped snapshot builds: 16 concurrent callers -> 1 build!
	const callers = 16
	var wg sync.WaitGroup
	etags := make([]string, callers)
	gzBodies := make([][]byte, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, gz, etag, err := store.ExportSnapshotJSONLEncoded(true)
			if err != nil {
				t.Errorf("ExportSnapshotJSONLEncoded(true): %v", err)
				return
			}
			etags[idx] = etag
			gzBodies[idx] = gz
		}(i)
	}
	wg.Wait()

	if builds := store.SnapshotBuildCount(true); builds != 1 {
		t.Fatalf("expected singleflight to coalesce %d concurrent slim snapshot calls into 1 build, got %d", callers, builds)
	}
	for i := 1; i < callers; i++ {
		if etags[i] != etags[0] || !bytes.Equal(gzBodies[i], gzBodies[0]) {
			t.Fatalf("concurrent slim snapshot mismatch at caller %d", i)
		}
	}

	// Verify gzipped slim snapshot decodes cleanly, strips Manifest.Files & SliceHealth.Slices,
	// and preserves upstream_ahead & upstream_commit_sha!
	gzr, err := gzip.NewReader(bytes.NewReader(gzBodies[0]))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	rawSlim, err := io.ReadAll(gzr)
	_ = gzr.Close()
	if err != nil {
		t.Fatalf("read slim gzip: %v", err)
	}
	foundDrift := false
	for _, line := range strings.Split(strings.TrimSpace(string(rawSlim)), "\n") {
		var ent Entry
		if err := json.Unmarshal([]byte(line), &ent); err != nil {
			t.Fatalf("decode slim JSONL line: %v", err)
		}
		if len(ent.Manifest.Files) != 0 {
			t.Fatalf("slim snapshot leaked %d manifest.files for %s", len(ent.Manifest.Files), ent.Manifest.RepoID)
		}
		if ent.SliceHealth != nil && len(ent.SliceHealth.Slices) != 0 {
			t.Fatalf("slim snapshot leaked %d slices for %s", len(ent.SliceHealth.Slices), ent.Manifest.RepoID)
		}
		if ent.Manifest.RepoID == "Qwen/ModelA" && ent.UpstreamAhead && ent.UpstreamCommitSHA == rev2 {
			foundDrift = true
		}
	}
	if !foundDrift {
		t.Fatal("slim snapshot missing upstream_ahead/upstream_commit_sha on Qwen/ModelA")
	}

	// Full snapshot keeps Manifest.Files and has a distinct ETag from slim.
	rawFull, _, etagFull, err := store.ExportSnapshotJSONLEncoded(false)
	if err != nil {
		t.Fatalf("ExportSnapshotJSONLEncoded(false): %v", err)
	}
	if etagFull == etags[0] || len(rawFull) <= len(rawSlim) {
		t.Fatalf("expected distinct ETag and larger full snapshot than slim (full=%d slim=%d etagFull=%s etagSlim=%s)",
			len(rawFull), len(rawSlim), etagFull, etags[0])
	}
}

func TestUnchangedCanaryAndTrackerScrapeDoNotChurnCatalogVersion(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rev1 := strings.Repeat("a", 40)
	rev2 := strings.Repeat("b", 40)
	entry := makeVerifiedTestEntry(t, store, "model", "Qwen/NoChurn-Model", "", rev1, 0)

	t0 := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

	// 1. Initial alive check transitions UpstreamStatus "" -> "alive", so CatalogVersion bumps once.
	vBeforeFirst := store.CatalogVersion()
	changed, status := store.RecordUpstreamCheck("model", "Qwen/NoChurn-Model", UpstreamAlive, rev1, t0)
	if !changed || status != UpstreamAlive {
		t.Fatalf("first check expected changed=true status=alive, got changed=%v status=%q", changed, status)
	}
	vAfterFirst := store.CatalogVersion()
	if vAfterFirst <= vBeforeFirst {
		t.Fatalf("expected initial status transition to bump CatalogVersion (%d -> %d)", vBeforeFirst, vAfterFirst)
	}

	// 2. Repeated unchanged alive check (every 25s) MUST NOT increment CatalogVersion(),
	//    while still bumping HeartbeatVersion() and scheduling debounced persistence.
	hbBefore := store.HeartbeatVersion()
	changed, status = store.RecordUpstreamCheck("model", "Qwen/NoChurn-Model", UpstreamAlive, rev1, t0.Add(25*time.Second))
	if changed || status != UpstreamAlive {
		t.Fatalf("unchanged check expected changed=false status=alive, got changed=%v status=%q", changed, status)
	}
	if store.CatalogVersion() != vAfterFirst {
		t.Fatalf("unchanged RecordUpstreamCheck churned CatalogVersion: %d -> %d", vAfterFirst, store.CatalogVersion())
	}
	if store.HeartbeatVersion() <= hbBefore {
		t.Fatalf("expected unchanged RecordUpstreamCheck to bump HeartbeatVersion (%d -> %d)", hbBefore, store.HeartbeatVersion())
	}

	// 3. Unconfirmed first deletion blip (streak 1 < CanaryMinConfirmations) MUST NOT bump CatalogVersion().
	changed, _ = store.RecordUpstreamCheck("model", "Qwen/NoChurn-Model", UpstreamDeleted, "", t0.Add(50*time.Second))
	if changed {
		t.Fatal("expected single unconfirmed deleted probe to have changed=false")
	}
	if store.CatalogVersion() != vAfterFirst {
		t.Fatalf("unconfirmed deleted probe churned CatalogVersion: %d -> %d", vAfterFirst, store.CatalogVersion())
	}

	// Reset back to alive (still alive -> unchanged!).
	changed, _ = store.RecordUpstreamCheck("model", "Qwen/NoChurn-Model", UpstreamAlive, rev1, t0.Add(75*time.Second))
	if changed || store.CatalogVersion() != vAfterFirst {
		t.Fatalf("expected alive check after unconfirmed blip not to bump CatalogVersion (changed=%v ver=%d want=%d)", changed, store.CatalogVersion(), vAfterFirst)
	}

	// 4. UpdateTrackerScrapeBatch MUST NOT increment CatalogVersion(), while bumping HeartbeatVersion()
	//    and applying live seeder/leecher counts!
	hbBeforeScrape := store.HeartbeatVersion()
	updated := store.UpdateTrackerScrapeBatch(map[string]TrackerCounts{
		entry.Manifest.InfoHashV1: {Seeders: 14, Leechers: 3},
	})
	if updated != 1 {
		t.Fatalf("expected UpdateTrackerScrapeBatch to update 1 entry, got %d", updated)
	}
	if store.CatalogVersion() != vAfterFirst {
		t.Fatalf("UpdateTrackerScrapeBatch churned CatalogVersion: %d -> %d", vAfterFirst, store.CatalogVersion())
	}
	if store.HeartbeatVersion() <= hbBeforeScrape {
		t.Fatalf("expected UpdateTrackerScrapeBatch to bump HeartbeatVersion (%d -> %d)", hbBeforeScrape, store.HeartbeatVersion())
	}
	gotEntry, ok := store.Get("model", "Qwen/NoChurn-Model")
	if !ok || gotEntry.TrackerSeeders != 14 || gotEntry.TrackerLeechers != 3 {
		t.Fatalf("tracker scrape counts not applied: ok=%v entry=%+v", ok, gotEntry)
	}

	// 5. Actual UpstreamAhead drift change MUST increment CatalogVersion().
	changed, _ = store.RecordUpstreamCheck("model", "Qwen/NoChurn-Model", UpstreamAlive, rev2, t0.Add(100*time.Second))
	vAfterDrift := store.CatalogVersion()
	if !changed || vAfterDrift <= vAfterFirst {
		t.Fatalf("expected UpstreamAhead drift transition to bump CatalogVersion (changed=%v %d -> %d)", changed, vAfterFirst, vAfterDrift)
	}

	// 6. Confirmed RESCUED (deleted) status transition MUST increment CatalogVersion().
	tFail := t0.Add(200 * time.Second)
	for i := 0; i < CanaryMinConfirmations-1; i++ {
		store.RecordUpstreamCheck("model", "Qwen/NoChurn-Model", UpstreamDeleted, "", tFail.Add(time.Duration(i)*time.Minute))
	}
	if store.CatalogVersion() != vAfterDrift {
		t.Fatalf("unconfirmed deletion streak churned CatalogVersion: %d -> %d", vAfterDrift, store.CatalogVersion())
	}
	changed, status = store.RecordUpstreamCheck("model", "Qwen/NoChurn-Model", UpstreamDeleted, "", tFail.Add(CanaryMinConfirmSpan+time.Minute))
	vAfterRescued := store.CatalogVersion()
	if !changed || status != UpstreamDeleted || vAfterRescued <= vAfterDrift {
		t.Fatalf("expected confirmed RESCUED transition to bump CatalogVersion (changed=%v status=%q %d -> %d)", changed, status, vAfterDrift, vAfterRescued)
	}
}
