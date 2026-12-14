package seeder

import (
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

	"github.com/openface-ai/openface/pkg/bencode"
	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func TestSeederRebalanceBeyond500ViaHeartbeatHeldMeta(t *testing.T) {
	packOver := makeTestTorrent(t, "org--popular-rank-900@rev1", []byte("popular-weights"))
	packDelisted := makeTestTorrent(t, "org--delisted-sovereign@rev1", []byte("sovereign-weights"))
	packEndangered := makeTestTorrent(t, "org--tier0-rescue@rev1", []byte("rare-tier0-weights"))

	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_ = pub

	// Build a valid signed DHT record for the held repo to verify held_meta merges DHTRecord too.
	heldManifest := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/popular-rank-900",
		RepoType:       "model",
		Revision:       "rev1",
		Tier:           1,
		InfoHashV1:     packOver.InfoHashV1,
		InfoHashV2:     packOver.InfoHashV2,
		MagnetURI:      packOver.MagnetURI,
		TotalSizeBytes: 8_000_000_000,
	}
	dhtRec, err := dhtkeep.SignManifest(heldManifest, priv, 3)
	if err != nil {
		t.Fatal(err)
	}

	// /api/v1/swarm/endangered ONLY returns the endangered Tier-0 target — packOver is ranked >500
	// and absent from /endangered, arriving ONLY via heartbeat held_meta!
	endangeredEntries := []catalog.Entry{
		{
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         "org/tier0-rescue",
				RepoType:       "model",
				Revision:       "rev1",
				Tier:           0,
				TotalSizeBytes: 7_000_000_000,
				InfoHashV1:     packEndangered.InfoHashV1,
				InfoHashV2:     packEndangered.InfoHashV2,
				MagnetURI:      packEndangered.MagnetURI,
			},
			SeederCount:    1,
			Health:         catalog.HealthEndangered,
			HasTorrentBlob: true,
		},
	}

	mockHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/swarm/endangered":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": endangeredEntries})
		case "/api/v1/torrents/" + packEndangered.InfoHashV2 + ".torrent":
			_, _ = w.Write(packEndangered.TorrentBytes)
		case "/api/v1/swarm/heartbeat":
			// packOver is reported as 35 seeders in held_meta; packDelisted is absent (delisted).
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "recorded",
				"held_meta": map[string]catalog.HeldMeta{
					packOver.InfoHashV2: {
						SeederCount: 35,
						Tier:        1,
						Health:      catalog.HealthImmortal,
						DHTRecord:   dhtRec,
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	})

	dataDir := t.TempDir()
	d, err := NewDaemon(Config{
		PeerID:                  "rebalance-gt500-node",
		CatalogAPI:              "https://openface.local",
		DataDir:                 dataDir,
		StorageBudget:           10_000_000_000,
		OverReplicatedThreshold: 25,
		EndangeredThreshold:     3,
		MinHoldDuration:         -1,
		AllowUnverified:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			mockHandler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}

	d.adopted[packOver.InfoHashV2] = adoptedRepo{
		RepoID:      "org/popular-rank-900",
		RepoType:    "model",
		InfoHashV1:  packOver.InfoHashV1,
		InfoHashV2:  packOver.InfoHashV2,
		TorrentName: "org--popular-rank-900@rev1",
		MagnetURI:   packOver.MagnetURI,
		SizeBytes:   8_000_000_000,
		Full:        true,
	}
	d.adopted[packDelisted.InfoHashV2] = adoptedRepo{
		RepoID:      "org/delisted-sovereign",
		RepoType:    "model",
		InfoHashV1:  packDelisted.InfoHashV1,
		InfoHashV2:  packDelisted.InfoHashV2,
		TorrentName: "org--delisted-sovereign@rev1",
		MagnetURI:   packDelisted.MagnetURI,
		SizeBytes:   1_000_000_000,
		Full:        true,
	}
	d.usedBytes = 9_000_000_000

	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce failed: %v", err)
	}
	if _, stillHeld := d.adopted[packOver.InfoHashV2]; stillHeld {
		t.Fatal("expected >500-ranked over-replicated repo to be evicted via heartbeat held_meta")
	}
	if _, stillHeld := d.adopted[packDelisted.InfoHashV2]; !stillHeld {
		t.Fatal("SOVEREIGNTY VIOLATION: delisted repo missing from held_meta was evicted")
	}
	if _, rescued := d.adopted[packEndangered.InfoHashV2]; !rescued {
		t.Fatal("expected endangered Tier-0 repo to be adopted after held_meta rebalance")
	}

	// Verify magnets.txt was rewritten atomically and no longer contains evicted packOver.
	rawMag, err := os.ReadFile(filepath.Join(dataDir, "magnets.txt"))
	if err != nil {
		t.Fatalf("expected atomic magnets.txt: %v", err)
	}
	magStr := string(rawMag)
	if strings.Contains(magStr, packOver.MagnetURI) {
		t.Fatalf("evicted magnet still present in magnets.txt:\n%s", magStr)
	}
	if !strings.Contains(magStr, packEndangered.MagnetURI) || !strings.Contains(magStr, packDelisted.MagnetURI) {
		t.Fatalf("expected active magnets in magnets.txt, got:\n%s", magStr)
	}
}

func TestSeederDustSlice32MiBGuardAndStartupSelfHeal(t *testing.T) {
	// 1. 20 MiB tokenizer-only slice on a 40 GiB archive must be treated as dust (<32 MiB).
	if !isDustSlice(40<<30, 20<<20) {
		t.Fatal("expected 20 MiB slice on 40 GiB archive to be classified as dust (<32 MiB)")
	}
	if isDustSlice(40<<30, 32<<20) {
		t.Fatal("expected 32 MiB slice not to be classified as dust")
	}

	// 2. Startup self-heal removes dust-only and broken partial records while preserving real
	//    weights, seeder_stats.json, and peer_id.
	dataDir := t.TempDir()
	realIH := strings.Repeat("1", 64)
	dustWithManifestIH := strings.Repeat("2", 64)
	dustTinyIH := strings.Repeat("3", 64)
	brokenNoFilesIH := strings.Repeat("4", 64)

	// Write peer_id, seeder_stats.json, and a real weight file to verify zero collateral damage.
	_ = os.WriteFile(filepath.Join(dataDir, "peer_id"), []byte("stable-peer-xyz\n"), 0o644)
	statsSentinel := `{"version":1,"lifetime_uploaded":123456}`
	_ = os.WriteFile(filepath.Join(dataDir, "seeder_stats.json"), []byte(statsSentinel), 0o644)
	realWeightFile := filepath.Join(dataDir, "swarm", "org--real@r1", "weights.safetensors")
	_ = os.MkdirAll(filepath.Dir(realWeightFile), 0o755)
	_ = os.WriteFile(realWeightFile, []byte("precious-weights"), 0o644)

	// Save a >=1 GiB manifest for dustWithManifestIH so self-heal detects its 20 MiB tokenizer slice.
	manifestDir := filepath.Join(dataDir, "manifests")
	_ = os.MkdirAll(manifestDir, 0o755)
	bigManifest, _ := json.Marshal(manifest.Manifest{
		RepoID:         "org/big-tokenizer-dust",
		RepoType:       "model",
		InfoHashV2:     dustWithManifestIH,
		TotalSizeBytes: 50 << 30,
		Files: []manifest.FileEntry{
			{Path: "weights.safetensors", SizeBytes: 50<<30 - (20 << 20)},
			{Path: "tokenizer.json", SizeBytes: 20 << 20},
		},
	})
	_ = os.WriteFile(filepath.Join(manifestDir, safeArtifactNameWithHash("org/big-tokenizer-dust", "", dustWithManifestIH)+".manifest.json"), bigManifest, 0o644)

	stateItems := []adoptedRepo{
		{
			RepoID:     "org/real-weights",
			RepoType:   "model",
			InfoHashV2: realIH,
			SizeBytes:  10 << 30,
			Full:       false,
			Slices:     []string{"s00"},
			SliceFiles: []string{"weights.safetensors"},
		},
		{
			RepoID:     "org/big-tokenizer-dust",
			RepoType:   "model",
			InfoHashV2: dustWithManifestIH,
			SizeBytes:  20 << 20, // <32 MiB on 50 GiB archive -> dust!
			Full:       false,
			Slices:     []string{"s01"},
			SliceFiles: []string{"tokenizer.json"},
		},
		{
			RepoID:     "org/tiny-readme-dust",
			RepoType:   "model",
			InfoHashV2: dustTinyIH,
			SizeBytes:  370, // <1 MiB partial -> dust!
			Full:       false,
			Slices:     []string{"s09"},
			SliceFiles: []string{"README.md"},
		},
		{
			RepoID:     "org/broken-missing-slicefiles",
			RepoType:   "model",
			InfoHashV2: brokenNoFilesIH,
			SizeBytes:  8 << 30,
			Full:       false,
			Slices:     []string{"s00"},
			SliceFiles: nil, // Unrestorable!
		},
	}
	rawState, _ := json.Marshal(stateItems)
	_ = os.WriteFile(filepath.Join(dataDir, "seeder_state.json"), rawState, 0o644)

	d, err := NewDaemon(Config{
		DataDir:       dataDir,
		StorageBudget: 50 << 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if d.cfg.PeerID != "stable-peer-xyz" {
		t.Fatalf("peer_id was altered: %q", d.cfg.PeerID)
	}
	if len(d.adopted) != 1 {
		t.Fatalf("expected only 1 real record to survive self-heal, got %d: %+v", len(d.adopted), d.adopted)
	}
	if _, ok := d.adopted[realIH]; !ok {
		t.Fatal("real weight slice record was unexpectedly dropped")
	}
	if d.usedBytes != 10<<30 {
		t.Fatalf("expected usedBytes=%d after self-heal, got %d", int64(10<<30), d.usedBytes)
	}
	if gotWeights, err := os.ReadFile(realWeightFile); err != nil || string(gotWeights) != "precious-weights" {
		t.Fatalf("real weights on disk were touched: err=%v data=%q", err, string(gotWeights))
	}
	if gotStats, err := os.ReadFile(filepath.Join(dataDir, "seeder_stats.json")); err != nil || !strings.Contains(string(gotStats), "123456") {
		t.Fatalf("seeder_stats.json was disturbed: err=%v data=%q", err, string(gotStats))
	}
	// Reload saved seeder_state.json from disk and confirm cleaned state persisted.
	reloadedRaw, err := os.ReadFile(filepath.Join(dataDir, "seeder_state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted []adoptedRepo
	if err := json.Unmarshal(reloadedRaw, &persisted); err != nil || len(persisted) != 1 || persisted[0].InfoHashV2 != realIH {
		t.Fatalf("expected cleaned seeder_state.json with 1 item, got %+v (err=%v)", persisted, err)
	}
}

func TestSeederFilenameCollisionAvoidanceAndMilestonesBadges(t *testing.T) {
	pack1 := makeTestTorrent(t, "org--demo@rev1", []byte("revision-1"))
	pack2 := makeTestTorrent(t, "org--demo@rev2", []byte("revision-2"))

	dataDir := t.TempDir()
	watchDir := t.TempDir()
	d, err := NewDaemon(Config{
		PeerID:          "badge-collision-node",
		CatalogAPI:      "https://openface.local",
		DataDir:         dataDir,
		WatchDir:        watchDir,
		StorageBudget:   50_000_000_000,
		AllowUnverified: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	d.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Path {
			case "/api/v1/torrents/" + pack1.InfoHashV2 + ".torrent":
				_, _ = rec.Write(pack1.TorrentBytes)
			case "/api/v1/torrents/" + pack2.InfoHashV2 + ".torrent":
				_, _ = rec.Write(pack2.TorrentBytes)
			default:
				rec.WriteHeader(http.StatusNotFound)
			}
			return rec.Result(), nil
		}),
	}

	e1 := catalog.Entry{
		HasTorrentBlob: true,
		Manifest: manifest.Manifest{
			RepoID:         "org/demo",
			RepoType:       "model",
			Revision:       "rev1",
			Tier:           0,
			InfoHashV1:     pack1.InfoHashV1,
			InfoHashV2:     pack1.InfoHashV2,
			MagnetURI:      pack1.MagnetURI,
			TotalSizeBytes: 1000,
		},
	}
	e2 := catalog.Entry{
		HasTorrentBlob: true,
		Manifest: manifest.Manifest{
			RepoID:         "org/demo",
			RepoType:       "model",
			Revision:       "rev2",
			Tier:           1,
			InfoHashV1:     pack2.InfoHashV1,
			InfoHashV2:     pack2.InfoHashV2,
			MagnetURI:      pack2.MagnetURI,
			TotalSizeBytes: 1000,
		},
	}

	if err := d.adoptEntry(context.Background(), e1, nil); err != nil {
		t.Fatalf("adoptEntry e1: %v", err)
	}
	if err := d.adoptEntry(context.Background(), e2, nil); err != nil {
		t.Fatalf("adoptEntry e2: %v", err)
	}
	// Both suffixed manifests and watch torrents must coexist without colliding!
	mFiles, _ := os.ReadDir(filepath.Join(dataDir, "manifests"))
	wFiles, _ := os.ReadDir(watchDir)
	if len(mFiles) != 2 || len(wFiles) != 2 {
		t.Fatalf("expected 2 distinct manifests and 2 distinct watch torrents, got manifests=%d watch=%d", len(mFiles), len(wFiles))
	}

	// Simulate legacy unsuffixed file removal on evictAdopted when unshared.
	tier0 := 0
	d.adopted[pack1.InfoHashV2] = adoptedRepo{
		RepoID:     "org/demo",
		InfoHashV2: pack1.InfoHashV2,
		MagnetURI:  pack1.MagnetURI,
		SizeBytes:  1000,
		Full:       true,
		Tier:       &tier0,
		Endangered: true,
		Rescued:    true,
		AdoptedAt:  time.Now().UTC(),
	}
	d.refreshAdoptedSnapshot()

	// MetricsSnapshot must pass actual Tier0/Endangered/Rescued counts to EvaluateLocalMilestones!
	snap := d.MetricsSnapshot()
	earned := make(map[string]bool)
	for _, ms := range snap.Milestones {
		if ms.Earned {
			earned[ms.ID] = true
		}
	}
	if !earned["quiet_guardian"] || !earned["first_rescue"] {
		t.Fatalf("expected quiet_guardian and first_rescue milestones earned from cached badges, got earned=%v", earned)
	}

	// Evict with legacy fallback file present -> both suffixed and legacy files removed!
	legacyManifest := filepath.Join(dataDir, "manifests", safeArtifactName("org/demo", "")+".manifest.json")
	_ = os.WriteFile(legacyManifest, []byte(`{}`), 0o644)
	d.evictAdopted(pack1.InfoHashV2, d.adopted[pack1.InfoHashV2], 30, "rescue-target")
	if _, err := os.Stat(legacyManifest); !os.IsNotExist(err) {
		t.Fatalf("expected legacy fallback manifest to be removed on evictAdopted, err=%v", err)
	}
	suffixedManifest := filepath.Join(dataDir, "manifests", safeArtifactNameWithHash("org/demo", "", pack1.InfoHashV2)+".manifest.json")
	if _, err := os.Stat(suffixedManifest); !os.IsNotExist(err) {
		t.Fatalf("expected suffixed manifest to be removed on evictAdopted, err=%v", err)
	}

	_ = hex.EncodeToString // keep import clean if needed
}

func TestSeederSelfHealsUnsanitizableLocalTorrentCache(t *testing.T) {
	pack := makeTestTorrent(t, "org--self-heal@rev1", []byte("clean-weights"))
	infoRaw, err := bencode.ExtractInfoRaw(pack.TorrentBytes)
	if err != nil {
		t.Fatalf("ExtractInfoRaw: %v", err)
	}
	// Construct a cached .torrent whose info dict hashes identically (VerifyTorrentInfoHashes passes!)
	// yet has a wrong-typed outer key ("announce" as integer instead of string) so p2p.SanitizeTorrentBytes fails!
	var unsanitizable []byte
	unsanitizable = append(unsanitizable, "d8:announcei123e4:info"...)
	unsanitizable = append(unsanitizable, infoRaw...)
	unsanitizable = append(unsanitizable, 'e')

	v1, v2, err := torrentpack.VerifyTorrentInfoHashes(unsanitizable)
	if err != nil || v1 != pack.InfoHashV1 || v2 != pack.InfoHashV2 {
		t.Fatalf("test setup error: expected malformed outer torrent to still pass VerifyTorrentInfoHashes, got v1=%s v2=%s err=%v", v1, v2, err)
	}
	if _, sErr := p2p.SanitizeTorrentBytes(unsanitizable); sErr == nil {
		t.Fatal("test setup error: expected p2p.SanitizeTorrentBytes to reject malformed outer torrent")
	}

	dataDir := t.TempDir()
	torrentDir := filepath.Join(dataDir, "torrents")
	if err := os.MkdirAll(torrentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localPath := filepath.Join(torrentDir, pack.InfoHashV2+".torrent")
	if err := os.WriteFile(localPath, unsanitizable, 0o644); err != nil {
		t.Fatal(err)
	}

	d, err := NewDaemon(Config{
		PeerID:          "peer-self-heal",
		CatalogAPI:      "https://selfheal.example",
		DataDir:         dataDir,
		AllowUnverified: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	refetches := 0
	d.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.URL.Path == "/api/v1/torrents/"+pack.InfoHashV2+".torrent" {
				refetches++
				_, _ = rec.Write(pack.TorrentBytes)
			} else {
				rec.WriteHeader(http.StatusNotFound)
			}
			return rec.Result(), nil
		}),
	}

	entry := catalog.Entry{
		HasTorrentBlob: true,
		Manifest: manifest.Manifest{
			RepoID:         "org/self-heal",
			RepoType:       "model",
			Revision:       "rev1",
			InfoHashV1:     pack.InfoHashV1,
			InfoHashV2:     pack.InfoHashV2,
			TotalSizeBytes: pack.TotalBytes,
		},
	}

	got, err := d.fetchAndVerifyTorrent(context.Background(), entry)
	if err != nil {
		t.Fatalf("expected fetchAndVerifyTorrent to self-heal unsanitizable local cache, got error: %v", err)
	}
	if refetches != 1 {
		t.Fatalf("expected exactly 1 remote refetch after discarding unsanitizable local cache, got %d", refetches)
	}
	if _, sErr := p2p.SanitizeTorrentBytes(got); sErr != nil {
		t.Fatalf("returned torrent failed sanitization: %v", sErr)
	}
	// Verify healed file on disk now passes SanitizeTorrentBytes without refetching!
	diskBytes, err := os.ReadFile(localPath)
	if err != nil {
		t.Fatalf("read healed local torrent: %v", err)
	}
	if _, sErr := p2p.SanitizeTorrentBytes(diskBytes); sErr != nil {
		t.Fatalf("healed local torrent on disk failed sanitization: %v", sErr)
	}
}

func TestSyncOnceStillSendsHeartbeatWhenEndangeredFetchFails(t *testing.T) {
	dataDir := t.TempDir()
	d, err := NewDaemon(Config{
		PeerID:          "resilient-hb-node",
		CatalogAPI:      "https://openface.local",
		DataDir:         dataDir,
		StorageBudget:   50_000_000_000,
		AllowUnverified: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	ih := strings.Repeat("a", 64)
	d.adopted[ih] = adoptedRepo{
		RepoID:     "org/held-model",
		RepoType:   "model",
		InfoHashV2: ih,
		SizeBytes:  1024,
		Full:       true,
	}

	var hbCalls int
	d.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Path {
			case "/api/v1/swarm/endangered":
				rec.WriteHeader(http.StatusServiceUnavailable)
			case "/api/v1/swarm/heartbeat":
				hbCalls++
				rec.Header().Set("Content-Type", "application/json")
				rec.WriteHeader(http.StatusOK)
				_, _ = rec.WriteString(`{"status":"ok","updated":1}`)
			default:
				rec.WriteHeader(http.StatusNotFound)
			}
			return rec.Result(), nil
		}),
	}

	if err := d.SyncOnce(context.Background()); err == nil {
		t.Fatal("expected SyncOnce to surface endangered fetch error")
	}
	if hbCalls != 1 {
		t.Fatalf("expected fallback heartbeat to still fire once on endangered fetch failure, got %d", hbCalls)
	}
}
