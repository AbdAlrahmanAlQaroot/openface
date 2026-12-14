package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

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
	store.mu.RLock()
	rec := store.heartbeats[ih]["peer-alpha"]
	store.mu.RUnlock()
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
