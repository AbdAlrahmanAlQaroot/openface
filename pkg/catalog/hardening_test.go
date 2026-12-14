package catalog

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/bencode"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func TestLookupHeldMetaAndUpstreamSwarmStats(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack, files := buildTestArchive(t, "Qwen--HeldMetaTest@rev1", map[string]int{
		"model.safetensors": 128,
	})
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/HeldMetaTest",
		RepoType:       "model",
		Revision:       "rev1",
		Tier:           0,
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
		Files:          files,
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	if err := m.Sign("witness-1", priv); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertManifest(m, pack.TorrentBytes); err != nil {
		t.Fatal(err)
	}
	rec, err := dhtkeep.SignManifest(m, priv, 7)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertDHTRecord("model", "Qwen/HeldMetaTest", "", rec, map[string]bool{hex.EncodeToString(pub): true}); err != nil {
		t.Fatal(err)
	}
	store.RecordHeartbeatFromSource("node-1", "eu", "198.51.100.1", []string{pack.InfoHashV2}, nil)
	store.RecordHeartbeatFromSource("node-2", "us", "203.0.113.1", []string{pack.InfoHashV2}, nil)
	store.RecordHeartbeatFromSource("node-3", "ap", "192.0.2.1", []string{pack.InfoHashV2}, nil)

	meta := store.LookupHeldMeta([]string{pack.InfoHashV2, strings.Repeat("f", 64)})
	if len(meta) != 1 {
		t.Fatalf("expected 1 verified held_meta entry, got %d", len(meta))
	}
	hm, ok := meta[pack.InfoHashV2]
	if !ok {
		t.Fatalf("missing held_meta for %s", pack.InfoHashV2)
	}
	if hm.SeederCount != 3 || hm.Tier != 0 || hm.Health != HealthVulnerable {
		t.Fatalf("unexpected held_meta: %+v", hm)
	}
	if hm.DHTRecord == nil || hm.DHTRecord.Seq != 7 {
		t.Fatalf("expected DHTRecord seq=7 in held_meta, got %+v", hm.DHTRecord)
	}

	// Read-only mirror upstream active node caching and TTL decay.
	mirrorStore, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mirrorStore.SetUpstreamSwarmStats(42, 7, time.Now().UTC())
	st := mirrorStore.Stats()
	if st.ActiveSeedNodes != 42 || st.ActiveSyncingNodes != 7 {
		t.Fatalf("expected upstream mirror active nodes 42/7, got %d/%d", st.ActiveSeedNodes, st.ActiveSyncingNodes)
	}
	// Expired upstream stats (>peerTTL) decay cleanly back to local count (0).
	mirrorStore.SetUpstreamSwarmStats(42, 7, time.Now().UTC().Add(-2*time.Hour))
	stExpired := mirrorStore.Stats()
	if stExpired.ActiveSeedNodes != 0 || stExpired.ActiveSyncingNodes != 0 {
		t.Fatalf("expected expired upstream stats to decay to 0/0, got %d/%d", stExpired.ActiveSeedNodes, stExpired.ActiveSyncingNodes)
	}
}

func TestDustSliceIgnoredInMinSliceSeeders(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Build a minimal real torrent blob so HasTorrentBlob == true.
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "dummy", Size: 16, Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(make([]byte, 16))), nil }},
	}, torrentpack.PackOptions{Name: "org--big-dust@rev1"})
	if err != nil {
		t.Fatal(err)
	}
	files := []manifest.FileEntry{
		{Path: "shard-0001.safetensors", SizeBytes: 64 << 30},
		{Path: "shard-0002.safetensors", SizeBytes: 64 << 30},
		{Path: "tokenizer.json", SizeBytes: 20 << 20}, // 20 MiB (< 32 MiB dust threshold)
	}
	total := int64(128<<30) + (20 << 20)
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/big-dust",
		RepoType:       "model",
		Revision:       "rev1",
		Tier:           0,
		TotalSizeBytes: total,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
		Files:          files,
	}
	if _, err := store.UpsertManifest(m, pack.TorrentBytes); err != nil {
		t.Fatal(err)
	}

	// Verify slice boundaries are completely unchanged (s00, s01, s02).
	specs, _ := ComputeSlices(files)
	if len(specs) != 3 || specs[0].SliceID != "s00" || specs[1].SliceID != "s01" || specs[2].SliceID != "s02" || specs[2].SizeBytes != (20<<20) {
		t.Fatalf("ComputeSlices boundaries changed unexpectedly: %+v", specs)
	}

	// Two peers seed both real 64 GiB weight slices (s00, s01) while leaving 20 MiB (<32 MiB dust) slice (s02) at 0.
	store.RecordHeartbeatFromSource("p1", "eu", "198.51.100.1", nil, []SliceReport{{InfoHash: pack.InfoHashV2, SliceIDs: []string{"s00", "s01"}}})
	store.RecordHeartbeatFromSource("p2", "us", "203.0.113.1", nil, []SliceReport{{InfoHash: pack.InfoHashV2, SliceIDs: []string{"s00", "s01"}}})

	got, ok := store.Get("model", "org/big-dust")
	if !ok {
		t.Fatal("entry not found")
	}
	if got.SliceHealth.MinSliceSeeders != 2 || got.SeederCount != 2 {
		t.Fatalf("20 MiB (<32 MiB) dust slice must not force MinSliceSeeders/SeederCount to 0: got min=%d seeder=%d",
			got.SliceHealth.MinSliceSeeders, got.SeederCount)
	}

	// Boundary check: a 32 MiB slice (>= 32 MiB) is NOT dust and MUST count toward MinSliceSeeders.
	pack2, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "dummy2", Size: 16, Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(make([]byte, 16))), nil }},
	}, torrentpack.PackOptions{Name: "org--big-nondust@rev1"})
	if err != nil {
		t.Fatal(err)
	}
	files2 := []manifest.FileEntry{
		{Path: "shard-0001.safetensors", SizeBytes: 64 << 30},
		{Path: "shard-0002.safetensors", SizeBytes: 64 << 30},
		{Path: "adapter.safetensors", SizeBytes: 32 << 20}, // exactly 32 MiB (non-dust)
	}
	m2 := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/big-nondust",
		RepoType:       "model",
		Revision:       "rev1",
		Tier:           0,
		TotalSizeBytes: int64(128<<30) + (32 << 20),
		PieceLength:    pack2.PieceLength,
		InfoHashV1:     pack2.InfoHashV1,
		InfoHashV2:     pack2.InfoHashV2,
		MagnetURI:      pack2.MagnetURI,
		Files:          files2,
	}
	if _, err := store.UpsertManifest(m2, pack2.TorrentBytes); err != nil {
		t.Fatal(err)
	}
	store.RecordHeartbeatFromSource("p1", "eu", "198.51.100.1", nil, []SliceReport{{InfoHash: pack2.InfoHashV2, SliceIDs: []string{"s00", "s01"}}})
	got2, ok := store.Get("model", "org/big-nondust")
	if !ok {
		t.Fatal("non-dust entry not found")
	}
	if got2.SliceHealth.MinSliceSeeders != 0 || got2.SeederCount != 0 {
		t.Fatalf("32 MiB non-dust slice at 0 seeders must keep MinSliceSeeders/SeederCount at 0: got min=%d seeder=%d",
			got2.SliceHealth.MinSliceSeeders, got2.SeederCount)
	}
}

func TestArchiveJobCooldownRandomIDAndClaimedBy(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Transient failure does NOT trigger 24h cooldown, and resubmission within the same second
	//    gets a distinct random-suffixed job.ID instead of colliding/overwriting.
	j1, err := store.SubmitArchiveJob("model", "indie/transient-repo", "main", "alice")
	if err != nil {
		t.Fatal(err)
	}
	claimed1, ok := store.ClaimNextArchiveJob("worker-1")
	if !ok || claimed1.SubmittedBy != "alice" || claimed1.ClaimedBy != "worker-1" {
		t.Fatalf("expected SubmittedBy=alice ClaimedBy=worker-1, got %+v", claimed1)
	}
	if _, err := store.CompleteArchiveJobForWorker(j1.ID, "worker-1", "failed", "connection reset by peer"); err != nil {
		t.Fatal(err)
	}
	j2, err := store.SubmitArchiveJob("model", "indie/transient-repo", "main", "bob")
	if err != nil {
		t.Fatalf("transient failure should allow immediate retry, got err=%v", err)
	}
	if j2.ID == j1.ID {
		t.Fatalf("expected unique job IDs within same second, both got %q", j1.ID)
	}

	// 2. Terminal failures (401/403/404/exceeds max limit) enforce 24h cooldown.
	terminalCases := []struct {
		repo string
		err  string
	}{
		{"indie/gated-401", "hf api returned 401: unauthorized"},
		{"indie/gated-403", "HTTP 403 access denied"},
		{"indie/missing-404", "hf api returned 404: repository not found"},
		{"indie/huge-repo", "hfclient: repo size 900000000000 exceeds max limit 250000000000 bytes"},
	}
	for _, tc := range terminalCases {
		j, err := store.SubmitArchiveJob("model", tc.repo, "main", "user")
		if err != nil {
			t.Fatalf("%s submit: %v", tc.repo, err)
		}
		c, ok := store.ClaimNextArchiveJob("worker-1")
		if !ok {
			t.Fatalf("%s claim failed", tc.repo)
		}
		if c.ID != j.ID {
			// Drain earlier queued j2 if still queued.
			_, _ = store.CompleteArchiveJobForWorker(c.ID, "worker-1", "completed", "")
			c, ok = store.ClaimNextArchiveJob("worker-1")
			if !ok || c.ID != j.ID {
				t.Fatalf("%s expected to claim %s, got %+v", tc.repo, j.ID, c)
			}
		}
		if _, err := store.CompleteArchiveJobForWorker(j.ID, "worker-1", "failed", tc.err); err != nil {
			t.Fatalf("%s complete: %v", tc.repo, err)
		}
		if _, err := store.SubmitArchiveJob("model", tc.repo, "main", "user2"); err == nil || !strings.Contains(err.Error(), "cooldown") {
			t.Fatalf("%s expected 24h cooldown error after terminal failure %q, got err=%v", tc.repo, tc.err, err)
		}
	}
}

func TestValidateTorrentOuterDictBlocksCGNATHTTPTrackersAndDotLocalhost(t *testing.T) {
	if !isPrivateOrReservedIP(net.ParseIP("100.64.0.1")) || !isPrivateOrReservedIP(net.ParseIP("100.127.255.254")) {
		t.Fatal("expected CGNAT 100.64.0.0/10 to be blocked by isPrivateOrReservedIP")
	}
	if isPrivateOrReservedIP(net.ParseIP("100.63.255.254")) || isPrivateOrReservedIP(net.ParseIP("100.128.0.1")) {
		t.Fatal("expected non-CGNAT public IPs adjacent to 100.64.0.0/10 to be allowed")
	}

	makeTorrent := func(announce, urlList string) []byte {
		d := map[string]any{
			"info": map[string]any{"name": "demo", "piece length": int64(16384), "length": int64(16)},
		}
		if announce != "" {
			d["announce"] = announce
		}
		if urlList != "" {
			d["url-list"] = urlList
		}
		raw, err := bencode.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	for _, badAnnounce := range []string{
		"http://tracker.example/announce",
		"udp://foo.localhost:6969/announce",
		"https://foo.localhost./announce",
		"udp://100.64.0.1:6969/announce",
		"https://100.127.255.254/announce",
		"udp://[fe80::1%25eth0]:6969/announce",
		"udp://127.1:6969/announce",
		"udp://2130706433:6969/announce",
		"udp://0177.0.0.1:6969/announce",
		"https://nas.home.arpa/announce",
	} {
		if err := validateTorrentOuterDict(makeTorrent(badAnnounce, "")); err == nil {
			t.Fatalf("expected validateTorrentOuterDict to reject announce %q", badAnnounce)
		}
	}
	for _, badWS := range []string{
		"https://100.64.10.5/ws/",
		"https://[fe80::1%25eth0]/ws/",
		"https://127.1/ws/",
		"https://2130706433/ws/",
		"https://0177.0.0.1/ws/",
		"https://router.home.arpa/ws/",
	} {
		if err := validateTorrentOuterDict(makeTorrent("", badWS)); err == nil {
			t.Fatalf("expected validateTorrentOuterDict to reject url-list %q", badWS)
		}
	}
	nodesRaw, _ := bencode.Marshal(map[string]any{
		"info":  map[string]any{"name": "demo", "piece length": int64(16384), "length": int64(16)},
		"nodes": []any{[]any{"127.0.0.1", int64(6881)}},
	})
	if err := validateTorrentOuterDict(nodesRaw); err == nil {
		t.Fatal("expected validateTorrentOuterDict to reject root[\"nodes\"]")
	}
	tiers65 := make([]any, 65)
	for i := range tiers65 {
		tiers65[i] = []any{"udp://tracker.openface.co:6969/announce"}
	}
	tooManyRaw, _ := bencode.Marshal(map[string]any{
		"info":          map[string]any{"name": "demo", "piece length": int64(16384), "length": int64(16)},
		"announce-list": tiers65,
	})
	if err := validateTorrentOuterDict(tooManyRaw); err == nil {
		t.Fatal("expected validateTorrentOuterDict to reject >64 announce-list URLs")
	}
	if err := validateTorrentOuterDict(makeTorrent("udp://tracker.openface.co:6969/announce", "https://openface.co/ws/")); err != nil {
		t.Fatalf("expected valid public udp tracker and https webseed to pass, got %v", err)
	}
}

func TestCatalogHeartbeatVersionPaginationOverflowAndDeleteHeartbeatGC(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack1, files1 := buildTestArchive(t, "Qwen--Overflow1@rev1", map[string]int{"a.safetensors": 64})
	pack2, files2 := buildTestArchive(t, "Qwen--Overflow2@rev1", map[string]int{"b.safetensors": 64})
	for i, tc := range []struct {
		repo  string
		pack  *torrentpack.PackResult
		files []manifest.FileEntry
	}{
		{"Qwen/Overflow1", pack1, files1},
		{"Qwen/Overflow2", pack2, files2},
	} {
		if _, err := store.UpsertManifest(manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         tc.repo,
			RepoType:       "model",
			Revision:       "rev1",
			Tier:           i % 2,
			TotalSizeBytes: tc.pack.TotalBytes,
			PieceLength:    tc.pack.PieceLength,
			InfoHashV1:     tc.pack.InfoHashV1,
			InfoHashV2:     tc.pack.InfoHashV2,
			MagnetURI:      tc.pack.MagnetURI,
			Files:          tc.files,
		}, tc.pack.TorrentBytes); err != nil {
			t.Fatal(err)
		}
	}

	// 1. HeartbeatVersion increments on heartbeat while CatalogVersion stays constant.
	catV0 := store.CatalogVersion()
	hbV0 := store.HeartbeatVersion()
	store.RecordHeartbeatV3("node-hb", "eu", "198.51.100.1", []string{pack1.InfoHashV2}, nil, nil)
	if store.CatalogVersion() != catV0 {
		t.Fatalf("expected CatalogVersion to remain %d on heartbeat, got %d", catV0, store.CatalogVersion())
	}
	if store.HeartbeatVersion() <= hbV0 {
		t.Fatalf("expected HeartbeatVersion to increment (> %d), got %d", hbV0, store.HeartbeatVersion())
	}

	// 2. SearchPaginated integer overflow guards (Limit=MaxInt, Offset=MaxInt, Offset=1+Limit=MaxInt, Offset=MaxInt+Limit=1).
	overflowCases := []QueryFilters{
		{Tier: -1, Limit: math.MaxInt, Offset: 0},
		{Tier: -1, Limit: math.MaxInt, Offset: 1},
		{Tier: -1, Limit: math.MaxInt, Offset: math.MaxInt},
		{Tier: -1, Limit: 1, Offset: math.MaxInt},
		{Tier: -1, Limit: 100, Offset: math.MaxInt},
	}
	for idx, f := range overflowCases {
		page := store.SearchPaginated(f)
		if page.Total != 2 {
			t.Fatalf("case %d: expected total=2, got %d", idx, page.Total)
		}
		if page.Page < 1 || page.TotalPages < 1 {
			t.Fatalf("case %d: integer overflow in pagination metadata: page=%d totalPages=%d", idx, page.Page, page.TotalPages)
		}
	}

	// 3. Concurrent RecordHeartbeatV3 vs Delete stress test: deleted infohashes must NEVER leave orphaned heartbeat maps.
	for round := 0; round < 20; round++ {
		repoName := fmt.Sprintf("Qwen/RaceDel-%02d", round)
		p, fls := buildTestArchive(t, fmt.Sprintf("Qwen--RaceDel-%02d@rev1", round), map[string]int{"w.safetensors": 32})
		if _, err := store.UpsertManifest(manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         repoName,
			RepoType:       "model",
			Revision:       "rev1",
			TotalSizeBytes: p.TotalBytes,
			PieceLength:    p.PieceLength,
			InfoHashV1:     p.InfoHashV1,
			InfoHashV2:     p.InfoHashV2,
			MagnetURI:      p.MagnetURI,
			Files:          fls,
		}, p.TorrentBytes); err != nil {
			t.Fatal(err)
		}
		// Seed once so the steady-state fast path is also exercised during concurrent Delete.
		store.RecordHeartbeatV3("peer-steady", "eu", "198.51.100.10", []string{p.InfoHashV2}, nil, nil)

		var wg sync.WaitGroup
		for g := 0; g < 4; g++ {
			wg.Add(1)
			id := g
			go func() {
				defer wg.Done()
				for j := 0; j < 8; j++ {
					store.RecordHeartbeatV3(
						fmt.Sprintf("peer-%d", id),
						"us",
						fmt.Sprintf("203.0.113.%d", id+1),
						[]string{p.InfoHashV2},
						nil,
						nil,
					)
				}
			}()
		}
		if _, err := store.Delete("model", repoName, ""); err != nil {
			t.Fatal(err)
		}
		wg.Wait()

		store.hbMu.Lock()
		_, hasHB := store.heartbeats[p.InfoHashV2]
		_, hasSliceHB := store.sliceHeartbeats[p.InfoHashV2]
		_, hasSyncHB := store.syncingHeartbeats[p.InfoHashV2]
		store.hbMu.Unlock()
		if hasHB || hasSliceHB || hasSyncHB {
			t.Fatalf("round %d: orphaned heartbeat map survived Delete for %s (hb=%v slice=%v sync=%v)",
				round, p.InfoHashV2, hasHB, hasSliceHB, hasSyncHB)
		}
	}
}
