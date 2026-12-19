package catalog

import (
	"bytes"
	"crypto/sha1"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/bencode"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func makePureV1TestTorrent(t *testing.T, name string, payload []byte) (raw []byte, v1, v2 string) {
	t.Helper()
	pieceHash := sha1.Sum(payload)
	doc := map[string]any{
		"announce": "udp://open.demonii.com:1337/announce",
		"announce-list": []any{
			[]any{"udp://open.demonii.com:1337/announce"},
			[]any{"udp://tracker.openface.co:6969/announce"},
		},
		"info": map[string]any{
			"files": []any{
				map[string]any{
					"length": int64(len(payload)),
					"path":   []string{"consolidated.safetensors"},
				},
			},
			"name":         name,
			"piece length": int64(262144),
			"pieces":       pieceHash[:],
		},
	}
	var err error
	raw, err = bencode.Marshal(doc)
	if err != nil {
		t.Fatalf("bencode.Marshal pure-v1 torrent: %v", err)
	}
	if !torrentpack.IsPureV1Torrent(raw) {
		t.Fatal("expected generated test blob to satisfy torrentpack.IsPureV1Torrent")
	}
	v1, v2, err = torrentpack.VerifyTorrentInfoHashes(raw)
	if err != nil {
		t.Fatalf("VerifyTorrentInfoHashes: %v", err)
	}
	return raw, v1, v2
}

func TestBitTorrentNativeHelpersAndStatusSanitization(t *testing.T) {
	if sanitizeUpstreamStatus("bittorrent_native") != UpstreamBitTorrentNative {
		t.Fatalf("sanitizeUpstreamStatus should accept %q", UpstreamBitTorrentNative)
	}
	if sanitizeUpstreamStatus("  BITTORRENT_NATIVE ") != UpstreamBitTorrentNative {
		t.Fatalf("sanitizeUpstreamStatus should normalize case/whitespace for %q", UpstreamBitTorrentNative)
	}
	if IsRescuedUpstream(UpstreamBitTorrentNative) {
		t.Fatal("BitTorrent-native status MUST NOT be classified as RESCUED (strictly deleted || gated)")
	}
	if !IsRescuedUpstream(UpstreamDeleted) || !IsRescuedUpstream(UpstreamGated) {
		t.Fatal("deleted and gated must remain rescued")
	}

	mTag := manifest.Manifest{Tags: []string{"llm", "BitTorrent-Native", "mxfp4"}}
	if !IsBitTorrentNativeManifest(mTag) {
		t.Fatal("expected case-insensitive bittorrent-native tag to match")
	}
	if IsBitTorrentNativeManifest(manifest.Manifest{Tags: []string{"llm", "safetensors"}}) {
		t.Fatal("unexpected true for non-bittorrent-native manifest")
	}
	if IsBitTorrentNativeEntry(nil) {
		t.Fatal("nil entry must return false")
	}
	if !IsBitTorrentNativeEntry(&Entry{UpstreamStatus: UpstreamBitTorrentNative}) {
		t.Fatal("entry with UpstreamBitTorrentNative status must match")
	}
	if !IsBitTorrentNativeEntry(&Entry{Manifest: mTag}) {
		t.Fatal("entry with bittorrent-native manifest tag must match")
	}
}

func TestBitTorrentNativePureV1MagnetAndStrictHybridEnforcement(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	payload := []byte("mistral-nemochonk-2026-nano-mxfp4-weights")
	v1Raw, v1Hash, v2Hash := makePureV1TestTorrent(t, "NemoChonk-2026-Nano-95BA7B-MXFP4", payload)
	cleanV1Magnet := "magnet:?xt=urn:btih:" + v1Hash +
		"&dn=NemoChonk-2026-Nano-95BA7B-MXFP4" +
		"&tr=udp%3A%2F%2Fopen.demonii.com%3A1337%2Fannounce" +
		"&tr=udp%3A%2F%2Ftracker.openface.co%3A6969%2Fannounce"

	// 1. Pure-v1 .torrent + clean xt=urn:btih:<v1> magnet URI MUST be accepted for BitTorrent-native drops
	//    and automatically set entry.UpstreamStatus = UpstreamBitTorrentNative.
	entry, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "mistralai/NemoChonk-2026-Nano-95BA7B-MXFP4",
		RepoType:       "model",
		Revision:       "official-torrent",
		License:        "Open-Weights",
		Tier:           0,
		Tags:           []string{"llm", "moe", "mxfp4", "bittorrent-native"},
		TotalSizeBytes: int64(len(payload)),
		PieceLength:    262144,
		InfoHashV1:     v1Hash,
		InfoHashV2:     v2Hash,
		MagnetURI:      cleanV1Magnet,
		Trackers:       torrentpack.DefaultTrackers,
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}, v1Raw)
	if err != nil {
		t.Fatalf("expected pure-v1 BitTorrent-native UpsertManifest to succeed, got %v", err)
	}
	if entry.UpstreamStatus != UpstreamBitTorrentNative {
		t.Fatalf("expected UpstreamStatus=%q, got %q", UpstreamBitTorrentNative, entry.UpstreamStatus)
	}
	if !entry.HasTorrentBlob {
		t.Fatal("expected HasTorrentBlob=true")
	}

	// Snapshot export + mirror import round-trip MUST preserve pure-v1 BitTorrent-native entry & status.
	snap, err := store.ExportSnapshotJSONL()
	if err != nil {
		t.Fatalf("ExportSnapshotJSONL: %v", err)
	}
	mirrorStore, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if n, err := mirrorStore.ImportSnapshotJSONL(snap); err != nil || n != 1 {
		t.Fatalf("ImportSnapshotJSONL failed: n=%d err=%v", n, err)
	}
	mirrored, ok := mirrorStore.Get("model", "mistralai/NemoChonk-2026-Nano-95BA7B-MXFP4")
	if !ok || mirrored.UpstreamStatus != UpstreamBitTorrentNative || mirrored.Manifest.MagnetURI != cleanV1Magnet {
		t.Fatalf("unexpected mirrored BitTorrent-native entry: ok=%v entry=%+v", ok, mirrored)
	}

	// 2. Mismatched btih on pure-v1 drop MUST still be rejected!
	wrongV1 := strings.Repeat("e", 40)
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "mistralai/NemoChonk-BadV1",
		RepoType:       "model",
		Revision:       "official-torrent",
		Tags:           []string{"bittorrent-native"},
		TotalSizeBytes: int64(len(payload)),
		PieceLength:    262144,
		InfoHashV1:     v1Hash,
		InfoHashV2:     v2Hash,
		MagnetURI:      "magnet:?xt=urn:btih:" + wrongV1 + "&tr=udp%3A%2F%2Fopen.demonii.com%3A1337%2Fannounce",
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}, v1Raw); err == nil {
		t.Fatal("SECURITY: expected mismatched btih on pure-v1 drop to be rejected")
	}

	// 3. Disallowed magnet params (SSRF xs, x.pe, local tracker) on pure-v1 drop MUST still be rejected!
	for _, badSuffix := range []string{
		"&xs=http://169.254.169.254/foo.torrent",
		"&x.pe=127.0.0.1:6379",
		"&tr=http://127.0.0.1:6969/announce",
		"&ws=http://127.0.0.1/ws/",
		"&xt=urn:btih:" + wrongV1,
	} {
		if magnetMatchesInfoHash(cleanV1Magnet+badSuffix, v2Hash, v1Hash, true) {
			t.Errorf("SECURITY: magnetMatchesInfoHash(allowPureV1=true) accepted disallowed suffix %q", badSuffix)
		}
	}

	// 4. Non-v1 Hybrid drop WITHOUT btmh MUST still be rejected — even if tagged "bittorrent-native"!
	hybridPack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "model.safetensors",
			Size:    32,
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("H"), 32))), nil
			},
		},
	}, torrentpack.PackOptions{Name: "org--hybrid-no-btmh@rev1"})
	if err != nil {
		t.Fatal(err)
	}
	v1OnlyMagForHybrid := "magnet:?xt=urn:btih:" + hybridPack.InfoHashV1 + "&tr=udp%3A%2F%2Ftracker.openface.co%3A6969%2Fannounce"
	if magnetMatchesInfoHashV2(v1OnlyMagForHybrid, hybridPack.InfoHashV2, hybridPack.InfoHashV1) {
		t.Fatal("SECURITY: magnetMatchesInfoHashV2 accepted pure-v1 magnet without btmh")
	}
	for _, tags := range [][]string{nil, {"bittorrent-native"}} {
		if _, err := store.UpsertManifest(manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         "org/hybrid-downgrade",
			RepoType:       "model",
			Revision:       "rev1",
			Tags:           tags,
			TotalSizeBytes: hybridPack.TotalBytes,
			PieceLength:    hybridPack.PieceLength,
			InfoHashV1:     hybridPack.InfoHashV1,
			InfoHashV2:     hybridPack.InfoHashV2,
			MagnetURI:      v1OnlyMagForHybrid,
			CreatedAt:      time.Now().UTC().Truncate(time.Second),
		}, hybridPack.TorrentBytes); err == nil {
			t.Fatalf("SECURITY: expected hybrid torrent with pure-v1 magnet (tags=%v) to be rejected", tags)
		}
	}
}

func TestBitTorrentNativeSkippedByCanaryAndRecordUpstreamCheck(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Add a BitTorrent-native Tier-0 entry AND a regular HF-mirrored verified entry.
	payload := []byte("nemochonk-flash-422b-mxfp4")
	v1Raw, v1Hash, v2Hash := makePureV1TestTorrent(t, "NemoChonk-2026-Flash-422BA24B-MXFP4", payload)
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "mistralai/NemoChonk-2026-Flash-422BA24B-MXFP4",
		RepoType:       "model",
		Revision:       "official-torrent",
		Tier:           0,
		Tags:           []string{"llm", "moe", "mxfp4", "bittorrent-native"},
		TotalSizeBytes: int64(len(payload)),
		PieceLength:    262144,
		InfoHashV1:     v1Hash,
		InfoHashV2:     v2Hash,
		MagnetURI:      "magnet:?xt=urn:btih:" + v1Hash + "&tr=udp%3A%2F%2Fopen.demonii.com%3A1337%2Fannounce",
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}, v1Raw); err != nil {
		t.Fatalf("UpsertManifest(bt-native): %v", err)
	}

	t0 := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	// 1. With ONLY the BitTorrent-native entry in the store, NextCanaryTarget MUST return ok=false!
	if rt, rid, ok := store.NextCanaryTarget(t0, 0, nil); ok {
		t.Fatalf("expected NextCanaryTarget to skip BitTorrent-native entry, got %s/%s", rt, rid)
	}

	// 2. Add a normal HF repo: NextCanaryTarget MUST select ONLY the normal HF repo.
	makeVerifiedTestEntry(t, store, "model", "Qwen/Normal-HF-Model", "", strings.Repeat("1", 40), 0)
	rt, rid, ok := store.NextCanaryTarget(t0, 0, nil)
	if !ok || rt != "model" || rid != "Qwen/Normal-HF-Model" {
		t.Fatalf("expected NextCanaryTarget to pick Qwen/Normal-HF-Model, got ok=%v %s/%s", ok, rt, rid)
	}
	// Mark the normal HF repo checked recently; NextCanaryTarget must STILL skip the BitTorrent-native entry.
	store.RecordUpstreamCheck("model", "Qwen/Normal-HF-Model", UpstreamAlive, strings.Repeat("1", 40), t0)
	if rt2, rid2, ok2 := store.NextCanaryTarget(t0.Add(time.Minute), time.Hour, nil); ok2 {
		t.Fatalf("expected NextCanaryTarget to skip BitTorrent-native entry after normal repo checked, got %s/%s", rt2, rid2)
	}

	// 3. Repeated RecordUpstreamCheck(..., UpstreamDeleted) over >6h MUST NOT overwrite UpstreamStatus
	//    or mark the BitTorrent-native entry deleted/RESCUED!
	for _, offset := range []time.Duration{0, 3 * time.Hour, 7 * time.Hour} {
		changed, confirmed := store.RecordUpstreamCheck("model", "mistralai/NemoChonk-2026-Flash-422BA24B-MXFP4", UpstreamDeleted, "", t0.Add(offset))
		if changed || confirmed != "" {
			t.Fatalf("expected RecordUpstreamCheck to skip BitTorrent-native entry at +%v, got changed=%v confirmed=%q", offset, changed, confirmed)
		}
	}
	got, exists := store.Get("model", "mistralai/NemoChonk-2026-Flash-422BA24B-MXFP4")
	if !exists {
		t.Fatal("BitTorrent-native entry missing")
	}
	if got.UpstreamStatus != UpstreamBitTorrentNative {
		t.Fatalf("expected UpstreamStatus=%q preserved, got %q", UpstreamBitTorrentNative, got.UpstreamStatus)
	}
	if IsRescuedUpstream(got.UpstreamStatus) || got.UpstreamFailStreak != 0 {
		t.Fatalf("BitTorrent-native entry must never become rescued or accumulate fail streak: %+v", got)
	}
	if st := store.Stats(); st.RescuedCount != 0 {
		t.Fatalf("expected RescuedCount=0, got %d", st.RescuedCount)
	}
}

func TestBitTorrentNativeLoadAutoMigratesUntaggedV046PureV1Entry(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("legacy-v046-untagged-pure-v1-drop")
	v1Raw, v1Hash, v2Hash := makePureV1TestTorrent(t, "NemoChonk-V046-Legacy", payload)

	torDir := filepath.Join(dir, "torrents")
	if err := os.MkdirAll(torDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(torDir, strings.ToLower(v2Hash)+".torrent"), v1Raw, 0o644); err != nil {
		t.Fatal(err)
	}

	// Persist a simulated v0.4.6 catalog.json where the pure-v1 entry has NO "bittorrent-native" tag
	// and was previously misclassified as upstream_status="deleted" with stale drift & fail streak.
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	k := entrySubsetKey("model", "mistralai/NemoChonk-V046-Legacy", "")
	state := persistedState{
		Entries: map[string]*Entry{
			k: {
				Manifest: manifest.Manifest{
					SchemaVersion:  manifest.SchemaVersion,
					RepoID:         "mistralai/NemoChonk-V046-Legacy",
					RepoType:       "model",
					Revision:       "official-torrent",
					Tier:           0,
					Tags:           []string{"llm", "mxfp4"}, // untagged v0.4.6 entry!
					TotalSizeBytes: int64(len(payload)),
					PieceLength:    262144,
					InfoHashV1:     v1Hash,
					InfoHashV2:     v2Hash,
					MagnetURI:      "magnet:?xt=urn:btih:" + v1Hash + "&tr=udp%3A%2F%2Fopen.demonii.com%3A1337%2Fannounce",
					CreatedAt:      now,
				},
				HasTorrentBlob:      true,
				UpstreamStatus:      UpstreamDeleted,
				UpstreamAhead:       true,
				UpstreamCommitSHA:   strings.Repeat("a", 40),
				UpstreamLatestRev:   strings.Repeat("a", 40),
				UpstreamFailStreak:  5,
				UpstreamFirstFailAt: now.Add(-8 * time.Hour),
				UpstreamPendingKind: UpstreamDeleted,
				Drift: &DriftSummary{
					UpstreamCommitSHA: strings.Repeat("a", 40),
					Class:             DriftDocsOnly,
					Summary:           "stale drift",
				},
				UpdatedAt: now,
			},
		},
	}
	rawState, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "catalog.json"), rawState, 0o644); err != nil {
		t.Fatal(err)
	}

	// Opening the store runs Store.load(), which must auto-migrate the pure-v1 entry!
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore(load): %v", err)
	}
	got, ok := store.Get("model", "mistralai/NemoChonk-V046-Legacy")
	if !ok {
		t.Fatal("migrated entry missing after load")
	}
	if got.UpstreamStatus != UpstreamBitTorrentNative {
		t.Fatalf("expected load() to auto-migrate UpstreamStatus=%q, got %q", UpstreamBitTorrentNative, got.UpstreamStatus)
	}
	if got.Drift != nil || got.UpstreamAhead || got.UpstreamFailStreak != 0 || got.UpstreamPendingKind != "" {
		t.Fatalf("expected load() to clear stale drift/ahead/fail state, got %+v", got)
	}
	if rt, rid, found := store.NextCanaryTarget(now.Add(time.Hour), 0, nil); found {
		t.Fatalf("expected NextCanaryTarget to skip auto-migrated pure-v1 entry, got %s/%s", rt, rid)
	}
	if st := store.Stats(); st.RescuedCount != 0 {
		t.Fatalf("expected Stats().RescuedCount == 0 after load migration, got %d", st.RescuedCount)
	}
}

func TestBitTorrentNativeUpsertAndImportClearStaleDeletedStatus(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("nemochonk-republish-stale-clear")
	v1Raw, v1Hash, v2Hash := makePureV1TestTorrent(t, "NemoChonk-Republish", payload)
	cleanV1Magnet := "magnet:?xt=urn:btih:" + v1Hash + "&tr=udp%3A%2F%2Fopen.demonii.com%3A1337%2Fannounce"
	now := time.Date(2026, 12, 18, 13, 0, 0, 0, time.UTC)

	baseManifest := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "mistralai/NemoChonk-Republish",
		RepoType:       "model",
		Revision:       "official-torrent",
		Tier:           0,
		Tags:           []string{"llm", "mxfp4"}, // untagged pure-v1
		TotalSizeBytes: int64(len(payload)),
		PieceLength:    262144,
		InfoHashV1:     v1Hash,
		InfoHashV2:     v2Hash,
		MagnetURI:      cleanV1Magnet,
		CreatedAt:      now,
	}
	if _, err := store.UpsertManifest(baseManifest, v1Raw); err != nil {
		t.Fatalf("initial UpsertManifest: %v", err)
	}

	// Simulate stale "deleted" status + stale drift carried in memory before republishing.
	k := entrySubsetKey("model", "mistralai/NemoChonk-Republish", "")
	injectStale := func() {
		store.mu.Lock()
		e := store.entries[k]
		e.UpstreamStatus = UpstreamDeleted
		e.UpstreamAhead = true
		e.UpstreamCommitSHA = strings.Repeat("b", 40)
		e.UpstreamFailStreak = 4
		e.Drift = &DriftSummary{UpstreamCommitSHA: strings.Repeat("b", 40), Class: DriftDocsOnly}
		store.mu.Unlock()
	}

	// 1. Same-hash UpsertManifest WITHOUT torrentBytes (detecting pure-v1 on disk) clears stale "deleted".
	injectStale()
	repubNoBlob, err := store.UpsertManifest(baseManifest, nil)
	if err != nil {
		t.Fatalf("UpsertManifest(same-hash no blob): %v", err)
	}
	if repubNoBlob.UpstreamStatus != UpstreamBitTorrentNative || repubNoBlob.Drift != nil || repubNoBlob.UpstreamAhead {
		t.Fatalf("expected UpsertManifest(same-hash no blob) to clear stale deleted/drift, got %+v", repubNoBlob)
	}

	// 2. UpsertManifest WITH torrentBytes clears stale "deleted".
	injectStale()
	repubWithBlob, err := store.UpsertManifest(baseManifest, v1Raw)
	if err != nil {
		t.Fatalf("UpsertManifest(with blob): %v", err)
	}
	if repubWithBlob.UpstreamStatus != UpstreamBitTorrentNative || repubWithBlob.Drift != nil || repubWithBlob.UpstreamAhead {
		t.Fatalf("expected UpsertManifest(with blob) to clear stale deleted/drift, got %+v", repubWithBlob)
	}

	// 3. ImportSnapshotJSONLVerified with stale "deleted" on a BitTorrent-native/pure-v1 entry clears it unconditionally.
	staleEntry := Entry{
		Manifest:       baseManifest,
		HasTorrentBlob: true,
		UpstreamStatus: UpstreamDeleted,
		UpstreamAhead:  true,
		Drift:          &DriftSummary{UpstreamCommitSHA: strings.Repeat("c", 40), Class: DriftDocsOnly},
		UpdatedAt:      now,
	}
	staleLine, err := json.Marshal(staleEntry)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := store.ImportSnapshotJSONLVerified(append(staleLine, '\n'), nil, false, false); err != nil || n != 1 {
		t.Fatalf("ImportSnapshotJSONLVerified failed: n=%d err=%v", n, err)
	}
	afterImport, ok := store.Get("model", "mistralai/NemoChonk-Republish")
	if !ok || afterImport.UpstreamStatus != UpstreamBitTorrentNative || afterImport.Drift != nil || afterImport.UpstreamAhead {
		t.Fatalf("expected ImportSnapshotJSONLVerified to clear stale deleted/drift, got ok=%v entry=%+v", ok, afterImport)
	}
	if st := store.Stats(); st.RescuedCount != 0 {
		t.Fatalf("expected RescuedCount=0, got %d", st.RescuedCount)
	}
}
