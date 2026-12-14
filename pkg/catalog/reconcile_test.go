package catalog

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func signedTestEntry(t *testing.T, store *Store, repoID string, fill byte, priv []byte) *Entry {
	t.Helper()
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "model.safetensors", Size: 16, Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte{fill}, 16))), nil
		}},
	}, torrentpack.PackOptions{Name: strings.ReplaceAll(repoID, "/", "--") + "@rev1"})
	if err != nil {
		t.Fatal(err)
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
	}
	if err := m.Sign("trusted-witness", priv); err != nil {
		t.Fatal(err)
	}
	e, err := store.UpsertManifest(m, pack.TorrentBytes)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// M-3: A truncated upstream snapshot must not wipe a mirror in a single sync.
func TestReconcileHoldsMassRemoval(t *testing.T) {
	pub, priv, _ := manifest.GenerateKeypair()
	trusted := map[string]bool{strings.ToLower(fmt.Sprintf("%x", pub)): true}

	full, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		signedTestEntry(t, full, fmt.Sprintf("Qwen/Model%d", i), byte('a'+i), priv)
	}
	snapFull, err := full.ExportSnapshotJSONL()
	if err != nil {
		t.Fatal(err)
	}
	mirror, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if n, err := mirror.ImportSnapshotJSONLVerified(snapFull, trusted, true, true); err != nil || n != 12 {
		t.Fatalf("initial import: n=%d err=%v", n, err)
	}

	// Upstream now serves a truncated snapshot holding one entry: 11 removals exceed the cap of 10.
	truncated := []byte(strings.SplitN(strings.TrimSpace(string(snapFull)), "\n", 2)[0] + "\n")
	if _, err := mirror.ImportSnapshotJSONLVerified(truncated, trusted, true, true); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		if _, ok := mirror.Get("model", fmt.Sprintf("Qwen/Model%d", i)); !ok {
			t.Fatalf("SECURITY: truncated upstream snapshot wiped Qwen/Model%d from the mirror", i)
		}
	}
}

// M-3: One malformed/tampered upstream line must not cause reconcile to delete the existing verified entry.
func TestReconcileKeepsEntryWhenUpstreamLineFailsVerification(t *testing.T) {
	pub, priv, _ := manifest.GenerateKeypair()
	trusted := map[string]bool{strings.ToLower(fmt.Sprintf("%x", pub)): true}

	upstream, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	signedTestEntry(t, upstream, "Qwen/Keep", 'k', priv)
	signedTestEntry(t, upstream, "Qwen/Other", 'o', priv)
	snap, err := upstream.ExportSnapshotJSONL()
	if err != nil {
		t.Fatal(err)
	}
	mirror, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if n, err := mirror.ImportSnapshotJSONLVerified(snap, trusted, true, true); err != nil || n != 2 {
		t.Fatalf("initial import: n=%d err=%v", n, err)
	}

	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(string(snap)), "\n") {
		var e Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if e.Manifest.RepoID == "Qwen/Keep" {
			e.Manifest.Revision = "rev2-tampered"
			raw, _ := json.Marshal(e)
			line = string(raw)
		}
		lines = append(lines, line)
	}
	if _, err := mirror.ImportSnapshotJSONLVerified([]byte(strings.Join(lines, "\n")), trusted, true, true); err != nil {
		t.Fatal(err)
	}
	got, ok := mirror.Get("model", "Qwen/Keep")
	if !ok {
		t.Fatal("a tampered upstream line deleted the mirror's verified entry")
	}
	if got.Manifest.Revision != "rev1" {
		t.Fatalf("tampered line overwrote verified entry: revision=%q", got.Manifest.Revision)
	}
}

// M-9: Active peer_id must be bound to its originating subnet so another subnet cannot hijack
// its SourceKey or evict it via a forged syncing heartbeat.
func TestHeartbeatPeerIDBoundToOriginatingSource(t *testing.T) {
	_, priv, _ := manifest.GenerateKeypair()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	entry := signedTestEntry(t, store, "Qwen/PeerBind", 'p', priv)
	ih := entry.Manifest.InfoHashV2

	// Legitimate seeder from 203.0.113.10 registers peer-alpha.
	store.RecordHeartbeatV3("peer-alpha", "eu", "203.0.113.10", []string{ih}, nil, nil)
	got, _ := store.Get("model", "Qwen/PeerBind")
	if got.SeederCount != 1 {
		t.Fatalf("expected 1 seeder, got %d", got.SeederCount)
	}

	// Attacker from 198.51.100.99 tries to hijack peer-alpha via syncing_infohashes to erase the full seeder.
	store.RecordHeartbeatV3("peer-alpha", "us", "198.51.100.99", nil, nil, []string{ih})
	got, _ = store.Get("model", "Qwen/PeerBind")
	if got.SeederCount != 1 || got.SyncingCount != 0 {
		t.Fatalf("SECURITY: foreign subnet evicted/hijacked peer-alpha (seeders=%d syncing=%d)", got.SeederCount, got.SyncingCount)
	}

	// Attacker from 198.51.100.99 tries to overwrite peer-alpha's SourceKey in heartbeats.
	store.RecordHeartbeatV3("peer-alpha", "us", "198.51.100.99", []string{ih}, nil, nil)
	store.hbMu.Lock()
	rec := store.heartbeats[ih]["peer-alpha"]
	store.hbMu.Unlock()
	if rec.Region != "eu" {
		t.Fatalf("SECURITY: foreign subnet overwrote active peer-alpha record (region=%q)", rec.Region)
	}
}

// L-6: Worker IDs are capped at 64 chars, queued jobs cannot be completed before claim,
// and worker B cannot complete worker A's claimed job.
func TestArchiveJobWorkerIDCapAndOwnership(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	job, err := store.SubmitArchiveJob("model", "org/job-owner", "main", "user")
	if err != nil {
		t.Fatal(err)
	}
	// Cannot complete a queued (unclaimed) job.
	if _, err := store.CompleteArchiveJobForWorker(job.ID, "worker-a", "completed", ""); !errors.Is(err, ErrArchiveJobNotIndexing) {
		t.Fatalf("expected ErrArchiveJobNotIndexing for queued job, got %v", err)
	}

	longID := strings.Repeat("w", 120)
	claimed, ok := store.ClaimNextArchiveJob(longID)
	if !ok {
		t.Fatal("expected ClaimNextArchiveJob to succeed")
	}
	if len(claimed.ClaimedBy) != 64 {
		t.Fatalf("expected worker_id capped at 64 chars in ClaimedBy, got %d", len(claimed.ClaimedBy))
	}
	if claimed.SubmittedBy != "user" {
		t.Fatalf("expected ClaimNextArchiveJob to preserve original SubmittedBy=%q, got %q", "user", claimed.SubmittedBy)
	}

	// Wrong worker cannot complete someone else's job.
	if _, err := store.CompleteArchiveJobForWorker(claimed.ID, "other-worker", "failed", "sabotage"); !errors.Is(err, ErrArchiveJobOwnership) {
		t.Fatalf("expected ErrArchiveJobOwnership, got %v", err)
	}

	// Owning worker completes cleanly.
	done, err := store.CompleteArchiveJobForWorker(claimed.ID, longID, "completed", "")
	if err != nil || done.Status != "completed" {
		t.Fatalf("expected owning worker completion, got done=%+v err=%v", done, err)
	}
}

// L-9: MagnetURI validation must verify exact xt=urn:btmh:1220<ih> and reject rogue extra xt params.
func TestMagnetURIStrictXTValidation(t *testing.T) {
	realIH := strings.Repeat("a", 64)
	otherIH := strings.Repeat("b", 64)
	realV1 := strings.Repeat("1", 40)
	evilV1 := strings.Repeat("9", 40)

	good := "magnet:?xt=urn:btmh:1220" + realIH + "&xt=urn:btih:" + realV1 + "&dn=test"
	if !magnetMatchesInfoHashV2(good, realIH, realV1) {
		t.Fatal("expected valid hybrid v1+v2 magnet URI to pass")
	}
	smuggled := "magnet:?xt=urn:btmh:1220" + otherIH + "&dn=" + realIH
	if magnetMatchesInfoHashV2(smuggled, realIH, "") {
		t.Fatal("SECURITY: magnet URI with infohash smuggled in dn= must be rejected")
	}
	rogueExtraV1 := "magnet:?xt=urn:btmh:1220" + realIH + "&xt=urn:btih:" + evilV1
	if magnetMatchesInfoHashV2(rogueExtraV1, realIH, realV1) {
		t.Fatal("SECURITY: magnet URI with mismatched rogue v1 xt= must be rejected")
	}
	if isSafePublicWebSeedURL("https://localhost./ws/") || isSafePublicWebSeedURL("https://foo.localhost/ws/") || isSafePublicWebSeedURL("https://nas.local./ws/") {
		t.Fatal("SECURITY: trailing-dot and .localhost WebSeed URLs must be rejected")
	}
}

// M-10: ExportSnapshotJSONLWithETag caches the serialized snapshot & ETag and invalidates on write.
func TestExportSnapshotJSONLCacheInvalidatesOnMutation(t *testing.T) {
	_, priv, _ := manifest.GenerateKeypair()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	signedTestEntry(t, store, "Qwen/Snap1", '1', priv)
	d1, etag1, err := store.ExportSnapshotJSONLWithETag()
	if err != nil || len(d1) == 0 || etag1 == "" {
		t.Fatalf("first snapshot export failed: len=%d etag=%q err=%v", len(d1), etag1, err)
	}
	d2, etag2, err := store.ExportSnapshotJSONLWithETag()
	if err != nil || etag2 != etag1 || !bytes.Equal(d1, d2) {
		t.Fatalf("expected cached snapshot match, got etag1=%q etag2=%q", etag1, etag2)
	}
	signedTestEntry(t, store, "Qwen/Snap2", '2', priv)
	d3, etag3, err := store.ExportSnapshotJSONLWithETag()
	if err != nil || etag3 == etag1 || len(d3) <= len(d1) {
		t.Fatalf("expected snapshot cache invalidation after upsert, got etag1=%q etag3=%q", etag1, etag3)
	}
}

// M-10: Unauthenticated heartbeats must not bust the /api/v1/snapshot/catalog.jsonl cache
// within snapHeartbeatCooldown, while authenticated content mutations (UpsertManifest, CoSignEntry)
// still invalidate and rebuild immediately.
func TestHeartbeatDoesNotBustSnapshotCacheWithinCooldown(t *testing.T) {
	_, priv1, _ := manifest.GenerateKeypair()
	pub2, priv2, _ := manifest.GenerateKeypair()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Flush() }()

	e1 := signedTestEntry(t, store, "Qwen/SnapHB", 'a', priv1)
	verBefore := store.CatalogVersion()

	d1, etag1, err := store.ExportSnapshotJSONLWithETag()
	if err != nil || len(d1) == 0 || etag1 == "" {
		t.Fatalf("initial snapshot export failed: len=%d etag=%q err=%v", len(d1), etag1, err)
	}
	store.snapMu.RLock()
	builds1 := store.snapBuildCount
	store.snapMu.RUnlock()
	if builds1 != 1 {
		t.Fatalf("expected 1 initial snapshot build, got %d", builds1)
	}

	// Send 10 distinct heartbeats and call ExportSnapshotJSONLWithETag() after each:
	// MUST return the exact cached snapshot/ETag with ZERO rebuilds inside the cooldown window!
	for i := 0; i < 10; i++ {
		store.RecordHeartbeatV3(
			fmt.Sprintf("peer-%d", i),
			"eu",
			fmt.Sprintf("198.51.%d.10", i+1),
			[]string{e1.Manifest.InfoHashV2},
			nil,
			nil,
		)
		d, etag, err := store.ExportSnapshotJSONLWithETag()
		if err != nil {
			t.Fatalf("ExportSnapshotJSONLWithETag after heartbeat %d failed: %v", i, err)
		}
		if etag != etag1 || !bytes.Equal(d, d1) {
			t.Fatalf("SECURITY (M-10): heartbeat %d busted snapshot cache inside cooldown window (etag=%q want %q)", i, etag, etag1)
		}
	}
	store.snapMu.RLock()
	buildsAfterHB := store.snapBuildCount
	store.snapMu.RUnlock()
	if buildsAfterHB != 1 {
		t.Fatalf("SECURITY (M-10): expected 0 snapshot rebuilds during 10 heartbeats, got %d total builds", buildsAfterHB)
	}
	if store.CatalogVersion() != verBefore {
		t.Fatalf("SECURITY (M-10): heartbeats bumped content snapVersion (%d -> %d)", verBefore, store.CatalogVersion())
	}

	// Authenticated content mutation #1: CoSignEntry MUST invalidate and rebuild immediately.
	mCopy := e1.Manifest
	mCopy.Attestations = nil
	if err := mCopy.Sign("witness-2", priv2); err != nil {
		t.Fatalf("sign witness-2: %v", err)
	}
	allowed := map[string]bool{hex.EncodeToString(pub2): true}
	if _, added, err := store.CoSignEntry("model", "Qwen/SnapHB", "", e1.Manifest.InfoHashV2, mCopy.Attestations[0], allowed); err != nil || !added {
		t.Fatalf("CoSignEntry failed: added=%v err=%v", added, err)
	}
	dAfterCosign, etagAfterCosign, err := store.ExportSnapshotJSONLWithETag()
	if err != nil || etagAfterCosign == etag1 || bytes.Equal(dAfterCosign, d1) {
		t.Fatalf("CoSignEntry must immediately invalidate snapshot cache: etag1=%q etagAfterCosign=%q err=%v", etag1, etagAfterCosign, err)
	}
	store.snapMu.RLock()
	buildsAfterCosign := store.snapBuildCount
	store.snapMu.RUnlock()
	if buildsAfterCosign != 2 {
		t.Fatalf("expected 2 builds after CoSignEntry, got %d", buildsAfterCosign)
	}

	// Authenticated content mutation #2: UpsertManifest MUST invalidate and rebuild immediately.
	signedTestEntry(t, store, "Qwen/SnapHB2", 'b', priv1)
	dAfterUpsert, etagAfterUpsert, err := store.ExportSnapshotJSONLWithETag()
	if err != nil || etagAfterUpsert == etagAfterCosign || len(dAfterUpsert) <= len(dAfterCosign) {
		t.Fatalf("UpsertManifest must immediately invalidate snapshot cache: etagBefore=%q etagAfter=%q", etagAfterCosign, etagAfterUpsert)
	}

	// After cooldown elapses, a heartbeat change DOES trigger a single rebuild.
	store.mu.Lock()
	store.snapHeartbeatCooldown = 15 * time.Millisecond
	store.mu.Unlock()
	store.RecordHeartbeatV3("peer-cooldown", "us", "203.0.113.50", []string{e1.Manifest.InfoHashV2}, nil, nil)
	time.Sleep(25 * time.Millisecond)
	dAfterCooldown, etagAfterCooldown, err := store.ExportSnapshotJSONLWithETag()
	if err != nil || etagAfterCooldown == etagAfterUpsert || bytes.Equal(dAfterCooldown, dAfterUpsert) {
		t.Fatalf("expected heartbeat telemetry refresh after cooldown elapsed: etagBefore=%q etagAfter=%q err=%v", etagAfterUpsert, etagAfterCooldown, err)
	}
}

// M-9: Steady-state heartbeat processing must not block SearchPaginated readers on s.mu.Lock(),
// and concurrent SearchPaginated + RecordHeartbeatV3 + Stats + Flush + ExportSnapshot must be race-free.
func TestHeartbeatDoesNotBlockSearchReadersAndIsRaceFree(t *testing.T) {
	_, priv, _ := manifest.GenerateKeypair()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.sliceTargetBytes = 8
	defer func() { _ = store.Flush() }()

	entries := make([]*Entry, 0, 4)
	for i := 0; i < 4; i++ {
		repoID := fmt.Sprintf("Qwen/Concurrent-%d", i)
		pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
			{RelPath: "a.safetensors", Size: 8, Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte{byte('a' + i)}, 8))), nil
			}},
			{RelPath: "b.safetensors", Size: 8, Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte{byte('A' + i)}, 8))), nil
			}},
		}, torrentpack.PackOptions{Name: fmt.Sprintf("Qwen--Concurrent-%d@rev1", i)})
		if err != nil {
			t.Fatal(err)
		}
		m := manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         repoID,
			RepoType:       "model",
			Revision:       "rev1",
			TotalSizeBytes: pack.TotalBytes,
			PieceLength:    pack.PieceLength,
			InfoHashV1:     pack.InfoHashV1,
			InfoHashV2:     pack.InfoHashV2,
			MagnetURI:      pack.MagnetURI,
			Files: []manifest.FileEntry{
				{Path: "a.safetensors", SizeBytes: 8},
				{Path: "b.safetensors", SizeBytes: 8},
			},
		}
		if err := m.Sign("witness-1", priv); err != nil {
			t.Fatal(err)
		}
		e, err := store.UpsertManifest(m, pack.TorrentBytes)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, e)
	}

	// 1. Direct lock-independence proof: prime a steady-state peer (arming dirty=true), then hold
	//    s.mu.RLock() (simulating a long SearchPaginated read) and verify a steady-state
	//    RecordHeartbeatV3 completes without ever blocking on s.mu.Lock()!
	ih0 := entries[0].Manifest.InfoHashV2
	if n := store.RecordHeartbeatV3("steady-peer", "eu", "198.51.100.1", []string{ih0}, nil, nil); n != 1 {
		t.Fatalf("expected 1 updated archive on prime heartbeat, got %d", n)
	}
	store.mu.RLock()
	doneCh := make(chan int, 1)
	go func() {
		doneCh <- store.RecordHeartbeatV3("steady-peer", "eu", "198.51.100.1", []string{ih0}, nil, nil)
	}()
	select {
	case got := <-doneCh:
		if got != 1 {
			store.mu.RUnlock()
			t.Fatalf("expected steady-state heartbeat updated=1, got %d", got)
		}
	case <-time.After(500 * time.Millisecond):
		store.mu.RUnlock()
		t.Fatal("M-9 REGRESSION: steady-state RecordHeartbeatV3 blocked while a reader held s.mu.RLock()")
	}
	store.mu.RUnlock()

	// 2. High-concurrency stress test under -race: SearchPaginated + RecordHeartbeatV3 + Stats + Flush + Snapshot + TrackerScrape.
	var wg sync.WaitGroup
	for r := 0; r < 6; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				page := store.SearchPaginated(QueryFilters{Query: "Concurrent", Tier: -1, Slim: true, Limit: 10})
				if page.Total < 4 {
					t.Errorf("reader %d saw truncated total %d", id, page.Total)
					return
				}
				_ = store.Stats()
				if i%10 == 0 {
					_, _, _ = store.ExportSnapshotJSONLWithETag()
				}
			}
		}(r)
	}
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				ihFull := entries[i%len(entries)].Manifest.InfoHashV2
				ihSync := entries[(i+1)%len(entries)].Manifest.InfoHashV2
				ihSlice := entries[(i+2)%len(entries)].Manifest.InfoHashV2
				peer := fmt.Sprintf("stress-peer-%d-%d", id, i%5)
				ip := fmt.Sprintf("198.51.%d.%d", (id*10)+(i%5)+1, (i%200)+1)
				store.RecordHeartbeatV3(
					peer,
					"eu",
					ip,
					[]string{ihFull},
					[]SliceReport{{InfoHash: ihSlice, SliceIDs: []string{"s00"}}},
					[]string{ihSync},
				)
			}
		}(w)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 12; i++ {
			_ = store.UpdateTrackerScrapeBatch(map[string]TrackerCounts{
				entries[i%len(entries)].Manifest.InfoHashV1: {Seeders: (i % 5) + 1, Leechers: i % 3},
			})
			_ = store.Flush()
		}
	}()
	wg.Wait()
	if err := store.Flush(); err != nil {
		t.Fatalf("final Flush failed: %v", err)
	}
	st := store.Stats()
	if st.ActiveSeedNodes == 0 {
		t.Fatalf("expected active seed nodes > 0 after concurrent heartbeat stress, got %+v", st)
	}
}
