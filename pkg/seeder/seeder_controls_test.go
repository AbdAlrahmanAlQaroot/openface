package seeder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
)

func TestNewDaemonRejectsMalformedBandwidthSchedule(t *testing.T) {
	_, err := NewDaemon(Config{
		DataDir:           t.TempDir(),
		StorageBudget:     10_000_000_000,
		BandwidthSchedule: "25:99-07:00=invalid",
		DryRun:            true,
	})
	if err == nil {
		t.Fatal("expected NewDaemon to reject malformed BandwidthSchedule")
	}
}

func TestSeederPinnedReposPrioritizedAndProtectedFromRebalance(t *testing.T) {
	packEndangered := makeTestTorrent(t, "org--endangered-first@rev1", []byte("endangered-weights"))
	packPinnedHealthy := makeTestTorrent(t, "org--pinned-healthy@rev1", []byte("pinned-weights"))
	packPinnedOutside := makeTestTorrent(t, "lab--pinned-outside@rev1", []byte("pinned-outside-weights"))
	packOverUnpinned := makeTestTorrent(t, "org--over-unpinned@rev1", []byte("over-unpinned"))
	packRescueTier0 := makeTestTorrent(t, "org--tier0-rescue@rev1", []byte("tier0-rescue"))

	// Notice packEndangered appears FIRST in /endangered (1 seeder), while packPinnedHealthy
	// is at the bottom with 50 seeders (not endangered!). With a 10 GB budget, pinned repo (6 GB)
	// + pinned outside repo (3 GB) = 9 GB must be prioritized ahead of unpinned endangered (6 GB).
	endangeredEntries := []catalog.Entry{
		{
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         "org/endangered-first",
				RepoType:       "model",
				Revision:       "rev1",
				Tier:           0,
				TotalSizeBytes: 6_000_000_000,
				InfoHashV1:     packEndangered.InfoHashV1,
				InfoHashV2:     packEndangered.InfoHashV2,
				MagnetURI:      packEndangered.MagnetURI,
			},
			SeederCount:    1,
			Health:         catalog.HealthEndangered,
			HasTorrentBlob: true,
		},
		{
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         "org/pinned-healthy",
				RepoType:       "model",
				Revision:       "rev1",
				Tier:           2,
				TotalSizeBytes: 6_000_000_000,
				InfoHashV1:     packPinnedHealthy.InfoHashV1,
				InfoHashV2:     packPinnedHealthy.InfoHashV2,
				MagnetURI:      packPinnedHealthy.MagnetURI,
			},
			SeederCount:    50, // Healthy / over-replicated
			Health:         catalog.HealthImmortal,
			HasTorrentBlob: true,
		},
	}

	outsidePinnedEntry := catalog.Entry{
		Manifest: manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         "lab/pinned-outside",
			RepoType:       "dataset",
			Revision:       "rev1",
			Tier:           2,
			TotalSizeBytes: 3_000_000_000,
			InfoHashV1:     packPinnedOutside.InfoHashV1,
			InfoHashV2:     packPinnedOutside.InfoHashV2,
			MagnetURI:      packPinnedOutside.MagnetURI,
		},
		SeederCount:    40,
		Health:         catalog.HealthImmortal,
		HasTorrentBlob: true,
	}

	torrents := map[string][]byte{
		packEndangered.InfoHashV2:    packEndangered.TorrentBytes,
		packPinnedHealthy.InfoHashV2: packPinnedHealthy.TorrentBytes,
		packPinnedOutside.InfoHashV2: packPinnedOutside.TorrentBytes,
		packOverUnpinned.InfoHashV2:  packOverUnpinned.TorrentBytes,
		packRescueTier0.InfoHashV2:   packRescueTier0.TorrentBytes,
	}

	mockHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/swarm/endangered":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": endangeredEntries})
		case r.URL.Path == "/api/v1/repos/dataset/lab/pinned-outside":
			_ = json.NewEncoder(w).Encode(outsidePinnedEntry)
		case strings.HasPrefix(r.URL.Path, "/api/v1/torrents/"):
			ih := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/torrents/"), ".torrent")
			if raw, ok := torrents[ih]; ok {
				_, _ = w.Write(raw)
				return
			}
			http.NotFound(w, r)
		case r.URL.Path == "/api/v1/swarm/heartbeat":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "recorded"})
		default:
			http.NotFound(w, r)
		}
	})

	d, err := NewDaemon(Config{
		PeerID:                  "pin-test-node",
		CatalogAPI:              "https://openface.local",
		DataDir:                 t.TempDir(),
		StorageBudget:           10_000_000_000, // 10 GB
		Strategy:                "endangered-first",
		PinnedRepos:             []string{"ORG/Pinned-Healthy", "datasets/Lab/Pinned-Outside"},
		OverReplicatedThreshold: 25,
		EndangeredThreshold:     3,
		MinHoldDuration:         -1,
		AllowUnverified:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	d.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			mockHandler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}

	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}

	// Both pinned repos must be adopted FIRST (even though neither is endangered); unpinned 6GB
	// endangered repo must NOT fit in remaining 1GB budget.
	if _, ok := d.adopted[packPinnedHealthy.InfoHashV2]; !ok {
		t.Fatal("expected org/pinned-healthy to be prioritized and adopted")
	}
	if _, ok := d.adopted[packPinnedOutside.InfoHashV2]; !ok {
		t.Fatal("expected dataset/lab/pinned-outside (fetched outside /endangered) to be adopted")
	}
	if _, ok := d.adopted[packEndangered.InfoHashV2]; ok {
		t.Fatal("did not expect unpinned 6GB endangered repo to preempt pinned repos")
	}

	// Now test rebalance protection: BOTH pinned repos have 50/40 seeders (>25 threshold),
	// and an endangered Tier-0 target needs 6GB. Rebalance MUST NOT evict either pinned repo!
	rescueTarget := catalog.Entry{
		Manifest: manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         "org/tier0-rescue",
			RepoType:       "model",
			Revision:       "rev1",
			Tier:           0,
			TotalSizeBytes: 6_000_000_000,
			InfoHashV1:     packRescueTier0.InfoHashV1,
			InfoHashV2:     packRescueTier0.InfoHashV2,
			MagnetURI:      packRescueTier0.MagnetURI,
		},
		SeederCount:    1,
		Health:         catalog.HealthEndangered,
		HasTorrentBlob: true,
	}
	catMap := map[string]catalog.Entry{
		packPinnedHealthy.InfoHashV2: endangeredEntries[1],
		packPinnedOutside.InfoHashV2: outsidePinnedEntry,
		packRescueTier0.InfoHashV2:   rescueTarget,
	}
	if changed := d.rebalanceForEndangeredTier0(context.Background(), []catalog.Entry{rescueTarget}, catMap); changed {
		t.Fatal("rebalance MUST NEVER evict pinned repos")
	}
	if _, ok := d.adopted[packPinnedHealthy.InfoHashV2]; !ok {
		t.Fatal("pinned model was evicted during rebalance")
	}
	if _, ok := d.adopted[packPinnedOutside.InfoHashV2]; !ok {
		t.Fatal("pinned dataset was evicted during rebalance")
	}

	// Add an unpinned over-replicated repo alongside the pinned repo; rebalance should evict ONLY
	// the unpinned repo while keeping the pinned repo intact!
	d.cfg.StorageBudget = 16_000_000_000
	d.adopted[packOverUnpinned.InfoHashV2] = adoptedRepo{
		RepoID:     "org/over-unpinned",
		RepoType:   "model",
		InfoHashV1: packOverUnpinned.InfoHashV1,
		InfoHashV2: packOverUnpinned.InfoHashV2,
		SizeBytes:  6_000_000_000,
		Full:       true,
		AdoptedAt:  time.Now().UTC().Add(-2 * time.Hour),
	}
	d.usedBytes += 6_000_000_000 // 15 GB / 16 GB used -> 1 GB left, needs 6 GB
	catMap[packOverUnpinned.InfoHashV2] = catalog.Entry{
		Manifest: manifest.Manifest{
			RepoID:         "org/over-unpinned",
			RepoType:       "model",
			Tier:           1,
			TotalSizeBytes: 6_000_000_000,
			InfoHashV2:     packOverUnpinned.InfoHashV2,
		},
		SeederCount:    60,
		HasTorrentBlob: true,
	}
	if changed := d.rebalanceForEndangeredTier0(context.Background(), []catalog.Entry{rescueTarget}, catMap); !changed {
		t.Fatal("expected rebalance to swap out unpinned over-replicated repo")
	}
	if _, ok := d.adopted[packOverUnpinned.InfoHashV2]; ok {
		t.Fatal("expected unpinned over-replicated repo to be evicted")
	}
	if _, ok := d.adopted[packPinnedHealthy.InfoHashV2]; !ok {
		t.Fatal("pinned repo was evicted when unpinned candidate existed")
	}
	if _, ok := d.adopted[packRescueTier0.InfoHashV2]; !ok {
		t.Fatal("expected endangered Tier-0 target to be adopted after evicting unpinned repo")
	}
}

func TestSeederFiltersModelsOnlyOnlyOrgsExcludePatternsAndPinOverride(t *testing.T) {
	packQwenModel := makeTestTorrent(t, "Qwen--Qwen3-0.6B@rev1", []byte("qwen-model"))
	packQwenLegacy := makeTestTorrent(t, "Qwen--legacy-v0@rev1", []byte("qwen-legacy"))
	packQwenDataset := makeTestTorrent(t, "Qwen--qwen-ds@rev1", []byte("qwen-dataset"))
	packOtherModel := makeTestTorrent(t, "other--cool-model@rev1", []byte("other-model"))
	packPinnedBypass := makeTestTorrent(t, "blockedorg--special-ds@rev1", []byte("pinned-bypass"))

	entries := []catalog.Entry{
		{
			Manifest: manifest.Manifest{
				SchemaVersion: manifest.SchemaVersion, RepoID: "Qwen/Qwen3-0.6B", RepoType: "model", Revision: "rev1",
				Tier: 0, TotalSizeBytes: 1_000_000, InfoHashV1: packQwenModel.InfoHashV1, InfoHashV2: packQwenModel.InfoHashV2,
			},
			SeederCount: 1, HasTorrentBlob: true,
		},
		{
			Manifest: manifest.Manifest{
				SchemaVersion: manifest.SchemaVersion, RepoID: "Qwen/legacy-v0", RepoType: "model", Revision: "rev1",
				Tier: 0, TotalSizeBytes: 1_000_000, InfoHashV1: packQwenLegacy.InfoHashV1, InfoHashV2: packQwenLegacy.InfoHashV2,
			},
			SeederCount: 1, HasTorrentBlob: true,
		},
		{
			Manifest: manifest.Manifest{
				SchemaVersion: manifest.SchemaVersion, RepoID: "Qwen/qwen-ds", RepoType: "dataset", Revision: "rev1",
				Tier: 0, TotalSizeBytes: 1_000_000, InfoHashV1: packQwenDataset.InfoHashV1, InfoHashV2: packQwenDataset.InfoHashV2,
			},
			SeederCount: 1, HasTorrentBlob: true,
		},
		{
			Manifest: manifest.Manifest{
				SchemaVersion: manifest.SchemaVersion, RepoID: "other/cool-model", RepoType: "model", Revision: "rev1",
				Tier: 0, TotalSizeBytes: 1_000_000, InfoHashV1: packOtherModel.InfoHashV1, InfoHashV2: packOtherModel.InfoHashV2,
			},
			SeederCount: 1, HasTorrentBlob: true,
		},
		{
			Manifest: manifest.Manifest{
				SchemaVersion: manifest.SchemaVersion, RepoID: "blockedorg/special-ds", RepoType: "dataset", Revision: "rev1",
				Tier: 2, TotalSizeBytes: 1_000_000, InfoHashV1: packPinnedBypass.InfoHashV1, InfoHashV2: packPinnedBypass.InfoHashV2,
			},
			SeederCount: 20, HasTorrentBlob: true,
		},
	}

	torrents := map[string][]byte{
		packQwenModel.InfoHashV2:    packQwenModel.TorrentBytes,
		packQwenLegacy.InfoHashV2:   packQwenLegacy.TorrentBytes,
		packQwenDataset.InfoHashV2:  packQwenDataset.TorrentBytes,
		packOtherModel.InfoHashV2:   packOtherModel.TorrentBytes,
		packPinnedBypass.InfoHashV2: packPinnedBypass.TorrentBytes,
	}

	mockHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/swarm/endangered":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": entries})
		case strings.HasPrefix(r.URL.Path, "/api/v1/torrents/"):
			ih := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/torrents/"), ".torrent")
			if raw, ok := torrents[ih]; ok {
				_, _ = w.Write(raw)
				return
			}
			http.NotFound(w, r)
		case r.URL.Path == "/api/v1/swarm/heartbeat":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "recorded"})
		default:
			http.NotFound(w, r)
		}
	})

	d, err := NewDaemon(Config{
		PeerID:          "filter-test-node",
		CatalogAPI:      "https://openface.local",
		DataDir:         t.TempDir(),
		StorageBudget:   100_000_000,
		ModelsOnly:      true,
		OnlyOrgs:        []string{"qwen"},
		ExcludePatterns: []string{"qwen/legacy-*", "blockedorg/*"},
		PinnedRepos:     []string{"dataset/blockedorg/special-ds"},
		AllowUnverified: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	d.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			mockHandler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}

	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}

	if _, ok := d.adopted[packQwenModel.InfoHashV2]; !ok {
		t.Fatal("expected matching Qwen model to be adopted")
	}
	if _, ok := d.adopted[packPinnedBypass.InfoHashV2]; !ok {
		t.Fatal("expected explicitly pinned repo to bypass ModelsOnly, OnlyOrgs, and ExcludePatterns")
	}
	if _, ok := d.adopted[packQwenLegacy.InfoHashV2]; ok {
		t.Fatal("excluded pattern qwen/legacy-* should have been skipped")
	}
	if _, ok := d.adopted[packQwenDataset.InfoHashV2]; ok {
		t.Fatal("dataset should have been skipped under ModelsOnly")
	}
	if _, ok := d.adopted[packOtherModel.InfoHashV2]; ok {
		t.Fatal("non-allowlisted org should have been skipped under OnlyOrgs")
	}
}

func TestSeederMinFreeDiskSafetyFloorBlocksWholeAndSliceAdoption(t *testing.T) {
	packWhole := makeTestTorrent(t, "org--disk-whole@rev1", []byte("whole-weights"))
	packSliced := makeTestTorrent(t, "org--disk-sliced@rev1", []byte("sliced-weights"))

	wholeEntry := catalog.Entry{
		Manifest: manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         "org/disk-whole",
			RepoType:       "model",
			Revision:       "rev1",
			Tier:           0,
			TotalSizeBytes: 8_000_000_000, // 8 GB
			InfoHashV1:     packWhole.InfoHashV1,
			InfoHashV2:     packWhole.InfoHashV2,
		},
		SeederCount:    1,
		HasTorrentBlob: true,
	}
	slicedEntry := catalog.Entry{
		Manifest: manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         "org/disk-sliced",
			RepoType:       "dataset",
			Revision:       "rev1",
			Tier:           0,
			TotalSizeBytes: 24_000_000_000, // 4 x 6 GB slices
			InfoHashV1:     packSliced.InfoHashV1,
			InfoHashV2:     packSliced.InfoHashV2,
			Files: []manifest.FileEntry{
				{Path: "data/000.parquet", SizeBytes: 6_000_000_000},
				{Path: "data/001.parquet", SizeBytes: 6_000_000_000},
				{Path: "data/002.parquet", SizeBytes: 6_000_000_000},
				{Path: "data/003.parquet", SizeBytes: 6_000_000_000},
			},
		},
		SeederCount:    0,
		HasTorrentBlob: true,
	}

	torrents := map[string][]byte{
		packWhole.InfoHashV2:  packWhole.TorrentBytes,
		packSliced.InfoHashV2: packSliced.TorrentBytes,
	}

	d, err := NewDaemon(Config{
		PeerID:           "disk-safety-node",
		CatalogAPI:       "https://openface.local",
		DataDir:          t.TempDir(),
		StorageBudget:    100_000_000_000, // 100 GB budget (plenty of budget!)
		MinFreeDiskBytes: 10_000_000_000,  // 10 GB safety floor
		AllowUnverified:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	d.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if strings.HasPrefix(r.URL.Path, "/api/v1/torrents/") {
				ih := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/torrents/"), ".torrent")
				if raw, ok := torrents[ih]; ok {
					_, _ = rec.Write(raw)
					return rec.Result(), nil
				}
			}
			rec.WriteHeader(http.StatusNotFound)
			return rec.Result(), nil
		}),
	}
	// Enable slice eligibility by providing progressFn (simulating embedded P2P).
	d.progressFn = func() []p2p.TorrentProgress { return nil }

	// 1. Only 15 GB free on disk -> 15GB - 8GB = 7GB < 10GB floor -> REFUSE whole 8GB archive!
	freeBytes := int64(15_000_000_000)
	d.diskFreeFn = func(string) (int64, error) { return freeBytes, nil }
	if adopted := d.tryAdoptEntry(context.Background(), wholeEntry); adopted {
		t.Fatal("expected MinFreeDiskBytes guard to refuse 8GB adoption when only 15GB free (floor 10GB)")
	}
	// And 15GB free -> headroom is 5GB (< 6GB slice) -> REFUSE slices too!
	if adopted := d.tryAdoptEntry(context.Background(), slicedEntry); adopted {
		t.Fatal("expected MinFreeDiskBytes guard to refuse 6GB slice when headroom is only 5GB")
	}

	// 2. Fail closed when disk free probe errors.
	d.diskFreeFn = func(string) (int64, error) { return 0, errors.New("statfs I/O error") }
	if adopted := d.tryAdoptEntry(context.Background(), wholeEntry); adopted {
		t.Fatal("expected MinFreeDiskBytes guard to fail closed on disk probe error")
	}

	// 3. Raise free space to 17 GB -> headroom is 7 GB -> fits EXACTLY 1 x 6 GB slice (leaves 11GB >= 10GB floor)!
	freeBytes = 17_000_000_000
	d.diskFreeFn = func(string) (int64, error) { return freeBytes, nil }
	if adopted := d.tryAdoptEntry(context.Background(), slicedEntry); !adopted {
		t.Fatal("expected 1 x 6GB slice to fit safely with 17GB free and 10GB floor")
	}
	rec := d.adopted[packSliced.InfoHashV2]
	if rec.Full || len(rec.Slices) != 1 || rec.SizeBytes != 6_000_000_000 {
		t.Fatalf("expected exactly 1 slice (6GB) adopted under disk headroom cap, got %+v", rec)
	}

	// 4. Raise free space to 25 GB -> 25GB - 8GB = 17GB >= 10GB -> whole archive now succeeds!
	freeBytes = 25_000_000_000
	if adopted := d.tryAdoptEntry(context.Background(), wholeEntry); !adopted {
		t.Fatal("expected whole 8GB archive to succeed once free disk reaches 25GB")
	}
}

func TestSeederDynamicBandwidthScheduleTransitionsAndMetrics(t *testing.T) {
	mockHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/swarm/endangered":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []catalog.Entry{}})
		case "/api/v1/swarm/heartbeat":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "recorded"})
		default:
			http.NotFound(w, r)
		}
	})

	d, err := NewDaemon(Config{
		PeerID:                 "schedule-metrics-node",
		Region:                 "us-west",
		CatalogAPI:             "https://openface.local",
		DataDir:                t.TempDir(),
		StorageBudget:          100_000_000_000,
		EnableEmbeddedP2P:      true,
		ListenPort:             0,
		DisableUPnP:            true,
		MaxUploadBytesPerSec:   1_000_000,
		MaxDownloadBytesPerSec: 3_000_000,
		BandwidthSchedule:      "23:00-07:00=unlimited,09:00-18:00=up:2MB/down:10MB",
		PinnedRepos:            []string{"Qwen/Qwen3-0.6B-FP8"},
		MinFreeDiskBytes:       10_000_000_000,
		AllowUnverified:        true,
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer d.Close()

	d.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			mockHandler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}
	d.diskFreeFn = func(string) (int64, error) { return 42_000_000_000, nil }

	// 1. Daytime window 10:30 -> up=2MB, down=10MB on live embedded p2p.Engine.
	curTime := time.Date(2026, 12, 14, 10, 30, 0, 0, time.Local)
	d.nowFn = func() time.Time { return curTime }
	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce daytime: %v", err)
	}
	up, down := d.p2pEngine.RateLimits()
	if up != 2_000_000 || down != 10_000_000 {
		t.Fatalf("daytime Engine.RateLimits = (%d, %d), want (2000000, 10000000)", up, down)
	}

	// Verify /api/stats JSON and /metrics Prometheus expose all additive fields cleanly.
	h := d.MetricsHandler()
	recJSON := httptest.NewRecorder()
	h.ServeHTTP(recJSON, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9090/api/stats", nil))
	if recJSON.Code != http.StatusOK {
		t.Fatalf("/api/stats status=%d", recJSON.Code)
	}
	var snap MetricsSnapshot
	if err := json.NewDecoder(recJSON.Body).Decode(&snap); err != nil {
		t.Fatalf("decode /api/stats: %v", err)
	}
	if snap.DiskFreeBytes != 42_000_000_000 || snap.MinFreeDiskBytes != 10_000_000_000 {
		t.Fatalf("unexpected disk metrics: free=%d min=%d", snap.DiskFreeBytes, snap.MinFreeDiskBytes)
	}
	if snap.ActiveSchedule != "09:00-18:00=up:2MB/down:10MB" || snap.MaxUploadBps != 2_000_000 || snap.MaxDownloadBps != 10_000_000 {
		t.Fatalf("unexpected schedule/rate metrics: sched=%q up=%d down=%d", snap.ActiveSchedule, snap.MaxUploadBps, snap.MaxDownloadBps)
	}
	if len(snap.PinnedRepos) != 1 || snap.PinnedRepos[0] != "qwen/qwen3-0.6b-fp8" {
		t.Fatalf("unexpected pinned_repos: %v", snap.PinnedRepos)
	}
	if snap.NATStatus == nil || snap.NATStatus.ListenPort <= 0 || snap.NATStatus.UPnPEnabled {
		t.Fatalf("unexpected nat_status: %+v", snap.NATStatus)
	}

	recProm := httptest.NewRecorder()
	h.ServeHTTP(recProm, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9090/metrics", nil))
	promBody := recProm.Body.String()
	for _, want := range []string{
		"openface_seeder_disk_free_bytes 42000000000",
		"openface_seeder_min_free_disk_bytes 10000000000",
		"openface_seeder_nat_open 0",
	} {
		if !strings.Contains(promBody, want) {
			t.Fatalf("/metrics missing %q:\n%s", want, promBody)
		}
	}

	// 2. Quiet Hours overnight window 01:15 -> unlimited (0, 0).
	curTime = time.Date(2026, 12, 15, 1, 15, 0, 0, time.Local)
	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce quiet hours: %v", err)
	}
	up, down = d.p2pEngine.RateLimits()
	if up != 0 || down != 0 {
		t.Fatalf("quiet hours Engine.RateLimits = (%d, %d), want (0, 0)", up, down)
	}

	// 3. Unmatched evening window 20:00 -> falls back to static Config defaults (1MB, 3MB).
	curTime = time.Date(2026, 12, 15, 20, 0, 0, 0, time.Local)
	if err := d.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce fallback: %v", err)
	}
	up, down = d.p2pEngine.RateLimits()
	if up != 1_000_000 || down != 3_000_000 {
		t.Fatalf("fallback Engine.RateLimits = (%d, %d), want (1000000, 3000000)", up, down)
	}
	snapAfter := d.MetricsSnapshot()
	if snapAfter.ActiveSchedule != "" || snapAfter.MaxUploadBps != 1_000_000 || snapAfter.MaxDownloadBps != 3_000_000 {
		t.Fatalf("unexpected fallback MetricsSnapshot: sched=%q up=%d down=%d",
			snapAfter.ActiveSchedule, snapAfter.MaxUploadBps, snapAfter.MaxDownloadBps)
	}
}

func TestNewDaemonHTTPClientSSRFAndInternalHostAllowlist(t *testing.T) {
	// 1. Public CatalogAPI (https://openface.co) must NOT allowlist any local/private host.
	if hosts := configuredInternalAPIHosts("https://openface.co", nil); len(hosts) != 0 {
		t.Fatalf("public CatalogAPI must not allowlist local hosts, got %v", hosts)
	}
	dPub, err := NewDaemon(Config{
		DataDir:    t.TempDir(),
		CatalogAPI: "https://openface.co",
		DryRun:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dPub.Close()

	trPub, ok := dPub.httpClient.Transport.(*http.Transport)
	if !ok || trPub.DialContext == nil {
		t.Fatalf("expected SafeTransport with DialContext, got %T", dPub.httpClient.Transport)
	}
	if dPub.httpClient.CheckRedirect == nil {
		t.Fatal("expected SafeCheckRedirect on Daemon.httpClient")
	}
	for _, blockedAddr := range []string{"127.0.0.1:8080", "10.0.0.5:80", "169.254.169.254:80"} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		conn, dialErr := trPub.DialContext(ctx, "tcp", blockedAddr)
		cancel()
		if conn != nil {
			_ = conn.Close()
		}
		if dialErr == nil || !strings.Contains(dialErr.Error(), "blocked") {
			t.Fatalf("SECURITY: public Daemon.httpClient must block %s, got err=%v", blockedAddr, dialErr)
		}
	}

	// 2. Docker Compose internal CatalogAPI + loopback mirror allowlist ONLY those internal hosts,
	//    while still blocking metadata (169.254.169.254) and unauthorized private hosts (10.0.0.5).
	internalHosts := configuredInternalAPIHosts("http://openface-api:8080", []string{"http://127.0.0.1:18080", "https://mirror.example.org"})
	hostSet := make(map[string]bool, len(internalHosts))
	for _, h := range internalHosts {
		hostSet[h] = true
	}
	if !hostSet["openface-api"] || !hostSet["127.0.0.1"] || hostSet["mirror.example.org"] {
		t.Fatalf("unexpected configuredInternalAPIHosts: %v", internalHosts)
	}

	dInternal, err := NewDaemon(Config{
		DataDir:    t.TempDir(),
		CatalogAPI: "http://openface-api:8080",
		Mirrors:    []string{"http://127.0.0.1:18080"},
		DryRun:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dInternal.Close()
	trInt, ok := dInternal.httpClient.Transport.(*http.Transport)
	if !ok || trInt.DialContext == nil {
		t.Fatalf("expected SafeTransport, got %T", dInternal.httpClient.Transport)
	}
	for _, blockedAddr := range []string{"169.254.169.254:80", "10.0.0.5:80"} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		conn, dialErr := trInt.DialContext(ctx, "tcp", blockedAddr)
		cancel()
		if conn != nil {
			_ = conn.Close()
		}
		if dialErr == nil || !strings.Contains(dialErr.Error(), "blocked") {
			t.Fatalf("SECURITY: internal Daemon.httpClient must still block %s, got err=%v", blockedAddr, dialErr)
		}
	}

	// 3. CheckRedirect must block redirects to cloud metadata and unauthorized private IPs.
	origReq, _ := http.NewRequest(http.MethodGet, "http://openface-api:8080/api/v1/swarm/endangered", nil)
	metaReq, _ := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/", nil)
	if err := dInternal.httpClient.CheckRedirect(metaReq, []*http.Request{origReq}); err == nil {
		t.Fatal("SECURITY: Daemon.httpClient.CheckRedirect must block redirect to 169.254.169.254")
	}
	privReq, _ := http.NewRequest(http.MethodGet, "http://10.0.0.5/internal", nil)
	if err := dInternal.httpClient.CheckRedirect(privReq, []*http.Request{origReq}); err == nil {
		t.Fatal("SECURITY: Daemon.httpClient.CheckRedirect must block redirect from openface-api to 10.0.0.5")
	}

	// 4. Live loopback httptest.NewServer check (CatalogAPI + Mirror + redirect to metadata blocked)
	//    when the test environment permits binding 127.0.0.1.
	ln1, lErr1 := net.Listen("tcp", "127.0.0.1:0")
	ln2, lErr2 := net.Listen("tcp", "127.0.0.1:0")
	if lErr1 == nil && lErr2 == nil {
		srv1 := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/redirect-meta" {
				http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []catalog.Entry{}})
		}))
		srv1.Listener = ln1
		srv1.Start()
		defer srv1.Close()

		srv2 := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []catalog.Entry{}})
		}))
		srv2.Listener = ln2
		srv2.Start()
		defer srv2.Close()

		dLoop, err := NewDaemon(Config{
			DataDir:         t.TempDir(),
			CatalogAPI:      srv1.URL,
			Mirrors:         []string{srv2.URL},
			AllowUnverified: true,
			DryRun:          true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer dLoop.Close()

		if probeConn, probeErr := net.DialTimeout("tcp", srv1.Listener.Addr().String(), time.Second); probeErr == nil {
			_ = probeConn.Close()
			if _, err := dLoop.fetchEndangeredList(context.Background()); err != nil {
				t.Fatalf("expected NewDaemon SafeTransport to reach configured loopback httptest CatalogAPI: %v", err)
			}
			if resp, err := dLoop.httpClient.Get(srv2.URL + "/api/v1/swarm/endangered"); err != nil {
				t.Fatalf("expected NewDaemon SafeTransport to reach configured loopback Mirror: %v", err)
			} else {
				_ = resp.Body.Close()
			}
			if resp, err := dLoop.httpClient.Get(srv1.URL + "/redirect-meta"); err == nil {
				_ = resp.Body.Close()
				t.Fatal("SECURITY: redirect from loopback CatalogAPI to 169.254.169.254 must be blocked")
			}
		} else {
			// In connect-restricted sandboxes, SafeDialContext must still pass its Control
			// check for allowlisted loopback CatalogAPI and Mirrors (never returning "blocked").
			if _, err := dLoop.fetchEndangeredList(context.Background()); err != nil && strings.Contains(err.Error(), "blocked") {
				t.Fatalf("SafeDialContext erroneously blocked configured loopback CatalogAPI: %v", err)
			}
		}
	} else {
		if ln1 != nil {
			_ = ln1.Close()
		}
		if ln2 != nil {
			_ = ln2.Close()
		}
	}
}

func TestDaemonDiskCheckPrefersSwarmSubdirAndRebalanceDiskSafety(t *testing.T) {
	dataDir := t.TempDir()
	d, err := NewDaemon(Config{
		PeerID:                  "disk-path-rebalance-node",
		CatalogAPI:              "https://openface.local",
		DataDir:                 dataDir,
		StorageBudget:           10_000,
		MinFreeDiskBytes:        10_000,
		OverReplicatedThreshold: 25,
		EndangeredThreshold:     3,
		MinHoldDuration:         -1,
		AllowUnverified:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// 1. Before swarm/ exists, availableDiskBytes checks DataDir.
	var checkedPath string
	d.diskFreeFn = func(p string) (int64, error) {
		checkedPath = p
		return 100_000, nil
	}
	if _, err := d.availableDiskBytes(); err != nil {
		t.Fatal(err)
	}
	if checkedPath != dataDir {
		t.Fatalf("expected disk check path %q before swarm/ exists, got %q", dataDir, checkedPath)
	}

	// 2. Once DataDir/swarm exists (e.g. separate NAS volume mount), availableDiskBytes checks DataDir/swarm!
	swarmDir := filepath.Join(dataDir, "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := d.availableDiskBytes(); err != nil {
		t.Fatal(err)
	}
	if checkedPath != swarmDir {
		t.Fatalf("expected disk check path %q when swarm/ exists, got %q", swarmDir, checkedPath)
	}

	// 3. Overflow-safe space helper handles math.MaxInt64 without wrapping negative.
	if !hasEnoughSpaceAfterFree(math.MaxInt64, 1_000_000, 10_000, 10_000) {
		t.Fatal("hasEnoughSpaceAfterFree overflowed on math.MaxInt64 + freed")
	}
	if hasEnoughSpaceAfterFree(10_000, 1_000, 5_000, 7_000) {
		t.Fatal("expected 10000 + 1000 < 5000 + 7000 to return false")
	}

	// 4. Rebalance MUST NOT evict an archive whose disk bytes aren't actually allocated locally
	//    (prevents destructive eviction followed by hasEnoughDiskSpace refusal!).
	packOver := makeTestTorrent(t, "org--over-unallocated@rev1", []byte("over"))
	packTarget := makeTestTorrent(t, "org--tier0-target@rev1", []byte("target"))
	d.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.URL.Path == "/api/v1/torrents/"+packTarget.InfoHashV2+".torrent" {
				_, _ = rec.Write(packTarget.TorrentBytes)
				return rec.Result(), nil
			}
			rec.WriteHeader(http.StatusNotFound)
			return rec.Result(), nil
		}),
	}
	d.adopted[packOver.InfoHashV2] = adoptedRepo{
		RepoID:      "org/over-unallocated",
		RepoType:    "model",
		InfoHashV1:  packOver.InfoHashV1,
		InfoHashV2:  packOver.InfoHashV2,
		TorrentName: "org--over-unallocated@rev1",
		SizeBytes:   8_000,
		Full:        true,
		AdoptedAt:   time.Now().UTC().Add(-2 * time.Hour),
	}
	d.usedBytes = 8_000

	overLive := catalog.Entry{
		Manifest:       manifest.Manifest{RepoID: "org/over-unallocated", RepoType: "model", Tier: 1, InfoHashV2: packOver.InfoHashV2, TotalSizeBytes: 8_000},
		SeederCount:    50,
		HasTorrentBlob: true,
	}
	target := catalog.Entry{
		Manifest:       manifest.Manifest{RepoID: "org/tier0-target", RepoType: "model", Tier: 0, InfoHashV1: packTarget.InfoHashV1, InfoHashV2: packTarget.InfoHashV2, TotalSizeBytes: 7_000},
		SeederCount:    1,
		HasTorrentBlob: true,
	}
	catMap := map[string]catalog.Entry{
		packOver.InfoHashV2:   overLive,
		packTarget.InfoHashV2: target,
	}

	// Free disk is 12_000, MinFreeDiskBytes is 10_000, target needs 7_000 (short by 5_000).
	// No files exist in swarm/org--over-unallocated@rev1 -> reclaimableLocalDiskBytes == 0 -> MUST NOT EVICT!
	avail := int64(12_000)
	d.diskFreeFn = func(string) (int64, error) { return avail, nil }
	if changed := d.rebalanceForEndangeredTier0(context.Background(), []catalog.Entry{target}, catMap); changed {
		t.Fatal("rebalance must NOT evict healthy archive when local swarm has 0 reclaimable bytes and disk is below floor")
	}
	if _, stillHeld := d.adopted[packOver.InfoHashV2]; !stillHeld {
		t.Fatal("healthy archive was destructively evicted despite 0 reclaimable local disk bytes")
	}

	// Write actual 8_000-byte local file in swarm/org--over-unallocated@rev1, and simulate external watch-dir mode:
	// external watch-dir mode MUST STILL credit 0 disk bytes and refuse eviction!
	overDir := filepath.Join(swarmDir, "org--over-unallocated@rev1")
	if err := os.MkdirAll(overDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(overDir, "model.safetensors"), bytes.Repeat([]byte("W"), 8_000), 0o644); err != nil {
		t.Fatal(err)
	}
	d.cfg.WatchDir = t.TempDir() // p2pEngine==nil && progressFn==nil && WatchDir!="" -> external watch-only
	if got := d.reclaimableLocalDiskBytes(d.adopted[packOver.InfoHashV2]); got != 0 {
		t.Fatalf("external watch-only mode must report 0 reclaimable local disk bytes, got %d", got)
	}
	if changed := d.rebalanceForEndangeredTier0(context.Background(), []catalog.Entry{target}, catMap); changed {
		t.Fatal("external watch-only rebalance must not evict when disk is short")
	}

	// Now enable embedded P2P progressFn and simulate disk freeing when overDir is removed:
	// reclaimableLocalDiskBytes == 8_000 -> 12_000 + 8_000 >= 7_000 + 10_000 -> rebalance succeeds!
	d.progressFn = func() []p2p.TorrentProgress { return nil }
	d.diskFreeFn = func(string) (int64, error) {
		if _, err := os.Stat(overDir); os.IsNotExist(err) {
			return 20_000, nil // 8_000 freed after eviction
		}
		return 12_000, nil
	}
	if changed := d.rebalanceForEndangeredTier0(context.Background(), []catalog.Entry{target}, catMap); !changed {
		t.Fatal("expected rebalance to succeed once actual allocated local swarm bytes cover disk floor")
	}
	if _, rescued := d.adopted[packTarget.InfoHashV2]; !rescued {
		t.Fatal("expected Tier-0 target adopted after verified local disk reclamation")
	}
}

func TestDaemonDirectionalScheduleDefaultPreservationDryRunSaveAndPinEscape(t *testing.T) {
	// 1. Directional schedule rule "09:00-18:00=up:2MB" preserves MaxDownloadBytesPerSec!
	d, err := NewDaemon(Config{
		PeerID:                 "dir-sched-node",
		DataDir:                t.TempDir(),
		StorageBudget:          10_000_000,
		MaxUploadBytesPerSec:   5_000_000,
		MaxDownloadBytesPerSec: 15_000_000,
		BandwidthSchedule:      "09:00-18:00=up:2MB",
		DryRun:                 true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	up, down, rule := d.evaluateBandwidthLimits(time.Date(2026, 12, 14, 12, 0, 0, 0, time.Local))
	if up != 2_000_000 || down != 15_000_000 || rule != "09:00-18:00=up:2MB" {
		t.Fatalf("evaluateBandwidthLimits = (%d, %d, %q), want (2000000, 15000000, ...)", up, down, rule)
	}

	// 2. DryRun saveState() must NEVER overwrite seeder_state.json (even when loadState drops dust records).
	dryDir := t.TempDir()
	stateFile := filepath.Join(dryDir, "seeder_state.json")
	sentinelState := `[{"repo_id":"org/dust","repo_type":"model","infohash_v2":"` + strings.Repeat("a", 64) + `","size_bytes":512,"full":false,"slices":["s09"],"slice_files":["README.md"]}]`
	if err := os.WriteFile(stateFile, []byte(sentinelState), 0o644); err != nil {
		t.Fatal(err)
	}
	dDry, err := NewDaemon(Config{
		DataDir:       dryDir,
		StorageBudget: 10_000_000,
		DryRun:        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dDry.Close()
	dDry.saveState()
	gotState, err := os.ReadFile(stateFile)
	if err != nil || string(gotState) != sentinelState {
		t.Fatalf("DryRun modified seeder_state.json: got=%q err=%v", string(gotState), err)
	}

	// 3. fetchPinnedEntry escapes repoID segments with url.PathEscape.
	var seenRawPath string
	dPin, err := NewDaemon(Config{
		CatalogAPI:      "https://openface.local",
		DataDir:         t.TempDir(),
		StorageBudget:   10_000_000,
		AllowUnverified: true,
		DryRun:          true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dPin.Close()
	dPin.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenRawPath = r.URL.EscapedPath()
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusNotFound)
			return rec.Result(), nil
		}),
	}
	_, _ = dPin.fetchPinnedEntry(context.Background(), "model/org name/repo%25v1")
	wantEscaped := "/api/v1/repos/model/org%20name/repo%2525v1"
	if seenRawPath != wantEscaped {
		t.Fatalf("fetchPinnedEntry escaped path = %q, want %q", seenRawPath, wantEscaped)
	}

	// 4. natStatusRefreshInterval bumped to 30m.
	if natStatusRefreshInterval != 30*time.Minute {
		t.Fatalf("natStatusRefreshInterval = %v, want 30m", natStatusRefreshInterval)
	}
}

func TestRebalanceLoweredBudgetMinFreeDiskAndContinueOnSelfTarget(t *testing.T) {
	// --- Scenario 1: Lowered --storage-budget below usedBytes must NOT destructively evict without adopting ---
	t.Run("lowered_budget_exact_post_eviction_compliance", func(t *testing.T) {
		if fitsStorageBudgetAfterFree(16_000, 8_000, 7_000, 10_000) {
			t.Fatal("expected (16000-8000)+7000 > 10000 to return false")
		}
		if !fitsStorageBudgetAfterFree(16_000, 13_000, 7_000, 10_000) {
			t.Fatal("expected (16000-13000)+7000 <= 10000 to return true")
		}
		if fitsStorageBudgetAfterFree(math.MaxInt64, 0, 1, math.MaxInt64) {
			t.Fatal("expected overflow check to return false")
		}

		dir := t.TempDir()
		packOver1 := makeTestTorrent(t, "org--over1@rev1", []byte("over1"))
		packOver2 := makeTestTorrent(t, "org--over2@rev1", []byte("over2"))
		packTarget := makeTestTorrent(t, "org--tier0-rescue@rev1", []byte("target"))

		d, err := NewDaemon(Config{
			CatalogAPI:              "https://openface.local",
			DataDir:                 dir,
			StorageBudget:           10_000, // Operator lowered budget below current usedBytes (16_000)!
			OverReplicatedThreshold: 25,
			EndangeredThreshold:     3,
			MinHoldDuration:         -1,
			AllowUnverified:         true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		d.httpClient = &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				if r.URL.Path == "/api/v1/torrents/"+packTarget.InfoHashV2+".torrent" {
					_, _ = rec.Write(packTarget.TorrentBytes)
					return rec.Result(), nil
				}
				rec.WriteHeader(http.StatusNotFound)
				return rec.Result(), nil
			}),
		}

		// Hold 1 evictable archive (8_000) + 1 non-evictable pinned archive (8_000) -> usedBytes = 16_000 > budget 10_000.
		// Target needs 7_000. Evicting over1 leaves usedBytes = 8_000, so 8_000 + 7_000 = 15_000 > 10_000 -> MUST NOT EVICT!
		d.adopted[packOver1.InfoHashV2] = adoptedRepo{
			RepoID: "org/over1", RepoType: "model", InfoHashV2: packOver1.InfoHashV2,
			TorrentName: "org--over1@rev1", SizeBytes: 8_000, Full: true, AdoptedAt: time.Now().UTC().Add(-2 * time.Hour),
		}
		d.adopted[packOver2.InfoHashV2] = adoptedRepo{
			RepoID: "org/over2", RepoType: "model", InfoHashV2: packOver2.InfoHashV2,
			TorrentName: "org--over2@rev1", SizeBytes: 8_000, Full: true, AdoptedAt: time.Now().UTC().Add(-2 * time.Hour),
		}
		d.usedBytes = 16_000

		over1Live := catalog.Entry{
			Manifest:       manifest.Manifest{RepoID: "org/over1", RepoType: "model", Tier: 1, InfoHashV2: packOver1.InfoHashV2, TotalSizeBytes: 8_000},
			SeederCount:    50,
			HasTorrentBlob: true,
		}
		over2HealthyNotEvictable := catalog.Entry{
			Manifest:       manifest.Manifest{RepoID: "org/over2", RepoType: "model", Tier: 1, InfoHashV2: packOver2.InfoHashV2, TotalSizeBytes: 8_000},
			SeederCount:    10, // <= 25 -> NOT evictable
			HasTorrentBlob: true,
		}
		target := catalog.Entry{
			Manifest:       manifest.Manifest{RepoID: "org/tier0-rescue", RepoType: "model", Tier: 0, InfoHashV1: packTarget.InfoHashV1, InfoHashV2: packTarget.InfoHashV2, TotalSizeBytes: 7_000},
			SeederCount:    1,
			HasTorrentBlob: true,
		}
		catMap := map[string]catalog.Entry{
			packOver1.InfoHashV2:  over1Live,
			packOver2.InfoHashV2:  over2HealthyNotEvictable,
			packTarget.InfoHashV2: target,
		}

		if changed := d.rebalanceForEndangeredTier0(context.Background(), []catalog.Entry{target}, catMap); changed {
			t.Fatal("SECURITY/RELIABILITY: rebalance destructively evicted over1 despite lowered budget still unable to adopt target")
		}
		if _, ok := d.adopted[packOver1.InfoHashV2]; !ok {
			t.Fatal("over1 was destructively evicted without rescuing target")
		}

		// Once over2 ALSO becomes over-replicated (60 seeders), evicting BOTH brings usedBytes to 0,
		// and 0 + 7_000 <= 10_000 -> rebalance evicts both and rescues target!
		over2Evictable := over2HealthyNotEvictable
		over2Evictable.SeederCount = 60
		catMap[packOver2.InfoHashV2] = over2Evictable
		if changed := d.rebalanceForEndangeredTier0(context.Background(), []catalog.Entry{target}, catMap); !changed {
			t.Fatal("expected rebalance to evict both over-replicated archives and rescue target once total freed satisfies lowered budget")
		}
		if _, rescued := d.adopted[packTarget.InfoHashV2]; !rescued {
			t.Fatal("expected target to be adopted after freeing sufficient budget")
		}
		if d.usedBytes != 7_000 {
			t.Fatalf("expected usedBytes=7000 after rebalance, got %d", d.usedBytes)
		}
	})

	// --- Scenario 2: MinFreeDiskBytes triggers rebalance when StorageBudget==0 (unlimited) OR budget has headroom ---
	t.Run("min_free_disk_triggers_rebalance_even_when_budget_unlimited_or_has_headroom", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			budget int64
		}{
			{"unlimited_budget_zero", 0},
			{"plenty_of_budget_headroom", 100_000},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				swarmDir := filepath.Join(dir, "swarm")
				overDir := filepath.Join(swarmDir, "org--disk-over@rev1")
				if err := os.MkdirAll(overDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(overDir, "weights.bin"), bytes.Repeat([]byte("D"), 8_000), 0o644); err != nil {
					t.Fatal(err)
				}
				packOver := makeTestTorrent(t, "org--disk-over@rev1", []byte("over"))
				packTarget := makeTestTorrent(t, "org--disk-target@rev1", []byte("target"))

				overLive := catalog.Entry{
					Manifest:       manifest.Manifest{RepoID: "org/disk-over", RepoType: "model", Tier: 1, InfoHashV2: packOver.InfoHashV2, TotalSizeBytes: 8_000},
					SeederCount:    50,
					HasTorrentBlob: true,
				}
				target := catalog.Entry{
					Manifest:       manifest.Manifest{RepoID: "org/disk-target", RepoType: "model", Tier: 0, InfoHashV1: packTarget.InfoHashV1, InfoHashV2: packTarget.InfoHashV2, TotalSizeBytes: 7_000},
					SeederCount:    1,
					HasTorrentBlob: true,
				}

				d, err := NewDaemon(Config{
					CatalogAPI:              "https://openface.local",
					DataDir:                 dir,
					StorageBudget:           tc.budget,
					MinFreeDiskBytes:        10_000,
					OverReplicatedThreshold: 25,
					EndangeredThreshold:     3,
					MinHoldDuration:         -1,
					AllowUnverified:         true,
				})
				if err != nil {
					t.Fatal(err)
				}
				defer d.Close()
				d.progressFn = func() []p2p.TorrentProgress { return nil }
				d.diskFreeFn = func(string) (int64, error) {
					if _, err := os.Stat(overDir); os.IsNotExist(err) {
						return 20_000, nil // 8_000 reclaimed on eviction
					}
					return 12_000, nil // short by 5_000 (12_000 < 7_000 + 10_000)
				}
				d.httpClient = &http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						rec := httptest.NewRecorder()
						switch {
						case strings.HasPrefix(r.URL.Path, "/api/v1/swarm/endangered"):
							_ = json.NewEncoder(rec).Encode(map[string]any{"items": []catalog.Entry{target, overLive}})
						case r.URL.Path == "/api/v1/torrents/"+packTarget.InfoHashV2+".torrent":
							_, _ = rec.Write(packTarget.TorrentBytes)
						case r.URL.Path == "/api/v1/swarm/heartbeat":
							_ = json.NewEncoder(rec).Encode(map[string]any{"status": "ok"})
						default:
							rec.WriteHeader(http.StatusNotFound)
						}
						return rec.Result(), nil
					}),
				}
				d.adopted[packOver.InfoHashV2] = adoptedRepo{
					RepoID: "org/disk-over", RepoType: "model", InfoHashV2: packOver.InfoHashV2,
					TorrentName: "org--disk-over@rev1", SizeBytes: 8_000, Full: true, AdoptedAt: time.Now().UTC().Add(-2 * time.Hour),
				}
				d.usedBytes = 8_000

				if err := d.SyncOnce(context.Background()); err != nil {
					t.Fatalf("SyncOnce: %v", err)
				}
				if _, rescued := d.adopted[packTarget.InfoHashV2]; !rescued {
					t.Fatalf("expected SyncOnce rebalance to reclaim local disk and adopt target under %s", tc.name)
				}
				if _, stillOver := d.adopted[packOver.InfoHashV2]; stillOver {
					t.Fatalf("expected over-replicated archive to be evicted to satisfy MinFreeDiskBytes under %s", tc.name)
				}
			})
		}
	})

	// --- Scenario 3: Empty evictable set for target #1 (self-held partial archive) MUST continue to target #2 ---
	t.Run("continue_when_first_target_has_no_other_evictable_archive", func(t *testing.T) {
		dir := t.TempDir()
		packSelf := makeTestTorrent(t, "org--self-partial@rev1", []byte("self"))
		packTarget2 := makeTestTorrent(t, "org--second-tier0@rev1", []byte("second"))

		// Build a 2-slice manifest (2 x 8 GB = 16 GB -> 8 GB slices) for packSelf so
		// endangeredRescueBytesNeeded returns slice 2's size.
		const sliceSize int64 = 8_000_000_000
		selfFiles := []manifest.FileEntry{
			{Path: "shard-1.bin", SizeBytes: sliceSize},
			{Path: "shard-2.bin", SizeBytes: sliceSize},
		}
		selfSlices, _ := catalog.ComputeSlices(selfFiles)
		if len(selfSlices) < 2 {
			t.Fatalf("expected >=2 slices for selfFiles, got %d", len(selfSlices))
		}
		selfSlice0 := selfSlices[0]
		selfSlice1 := selfSlices[1]

		budget := selfSlice0.SizeBytes + 1_000
		d, err := NewDaemon(Config{
			CatalogAPI:              "https://openface.local",
			DataDir:                 dir,
			StorageBudget:           budget,
			OverReplicatedThreshold: 25,
			EndangeredThreshold:     3,
			MinHoldDuration:         -1,
			AllowUnverified:         true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		d.progressFn = func() []p2p.TorrentProgress { return nil }
		d.httpClient = &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				if r.URL.Path == "/api/v1/torrents/"+packTarget2.InfoHashV2+".torrent" {
					_, _ = rec.Write(packTarget2.TorrentBytes)
					return rec.Result(), nil
				}
				rec.WriteHeader(http.StatusNotFound)
				return rec.Result(), nil
			}),
		}

		// Daemon holds ONLY partial slice 0 of packSelf (which is Tier-0 with >50 overall seeders -> evictable for OTHER targets,
		// but skipped for itself via `heldIH == ih`!).
		d.adopted[packSelf.InfoHashV2] = adoptedRepo{
			RepoID: "org/self-partial", RepoType: "model", InfoHashV2: packSelf.InfoHashV2,
			TorrentName: "org--self-partial@rev1", SizeBytes: selfSlice0.SizeBytes,
			Full: false, Slices: []string{selfSlice0.SliceID}, AdoptedAt: time.Now().UTC().Add(-2 * time.Hour),
		}
		d.usedBytes = selfSlice0.SizeBytes

		selfEntry := catalog.Entry{
			Manifest: manifest.Manifest{
				RepoID: "org/self-partial", RepoType: "model", Tier: 0,
				InfoHashV2: packSelf.InfoHashV2, TotalSizeBytes: selfSlice0.SizeBytes + selfSlice1.SizeBytes,
				Files: selfFiles,
			},
			SeederCount:    60, // > 2*25 -> evictable for target #2!
			HasTorrentBlob: true,
			SliceHealth: &catalog.SliceHealth{
				Slices: []catalog.SliceSpec{
					{SliceID: selfSlice0.SliceID, SeederCount: 60},
					{SliceID: selfSlice1.SliceID, SeederCount: 1}, // endangered slice -> makes selfEntry a rebalance candidate!
				},
			},
		}
		target2 := catalog.Entry{
			Manifest: manifest.Manifest{
				RepoID: "org/second-tier0", RepoType: "model", Tier: 0,
				InfoHashV1: packTarget2.InfoHashV1, InfoHashV2: packTarget2.InfoHashV2,
				TotalSizeBytes: selfSlice0.SizeBytes,
			},
			SeederCount:    1,
			HasTorrentBlob: true,
		}
		catMap := map[string]catalog.Entry{
			packSelf.InfoHashV2:    selfEntry,
			packTarget2.InfoHashV2: target2,
		}

		// selfEntry is FIRST in entries -> len(evictable)==0 for selfEntry -> MUST `continue` (not `break`) and rescue target2!
		if changed := d.rebalanceForEndangeredTier0(context.Background(), []catalog.Entry{selfEntry, target2}, catMap); !changed {
			t.Fatal("expected rebalance to continue past self-held target #1 and rescue target #2")
		}
		if _, rescued := d.adopted[packTarget2.InfoHashV2]; !rescued {
			t.Fatal("expected target #2 to be rescued after continuing past target #1")
		}
	})
}

func TestSeederDryRunZeroFilesystemWritesAndAccurateMetadata(t *testing.T) {
	// 1. NewDaemon in DryRun mode with non-existent DataDir & WatchDir MUST NOT create directories
	//    or peer_id on disk, while still returning a non-empty ephemeral PeerID.
	parent := t.TempDir()
	missingDataDir := filepath.Join(parent, "should-not-exist-data")
	missingWatchDir := filepath.Join(parent, "should-not-exist-watch")

	d, err := NewDaemon(Config{
		CatalogAPI:       "https://openface.local",
		DataDir:          missingDataDir,
		WatchDir:         missingWatchDir,
		StorageBudget:    100_000,
		MinFreeDiskBytes: 1, // verifies diskCheckPath walks up to existing ancestor in DryRun!
		AllowUnverified:  true,
		DryRun:           true,
	})
	if err != nil {
		t.Fatalf("NewDaemon(DryRun) with non-existent dirs failed: %v", err)
	}
	defer d.Close()

	if d.cfg.PeerID == "" {
		t.Fatal("expected ephemeral non-empty PeerID in DryRun mode")
	}
	if _, err := os.Stat(missingDataDir); !os.IsNotExist(err) {
		t.Fatalf("DryRun created DataDir %q on disk (err=%v)", missingDataDir, err)
	}
	if _, err := os.Stat(missingWatchDir); !os.IsNotExist(err) {
		t.Fatalf("DryRun created WatchDir %q on disk (err=%v)", missingWatchDir, err)
	}

	// 2. When peer_id already exists in DataDir, NewDaemon(DryRun) reads it without writing WatchDir.
	existingDataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(existingDataDir, "peer_id"), []byte("existing-dryrun-peer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	missingWatch2 := filepath.Join(existingDataDir, "watch-not-created")
	dExisting, err := NewDaemon(Config{
		CatalogAPI:      "https://openface.local",
		DataDir:         existingDataDir,
		WatchDir:        missingWatch2,
		StorageBudget:   100_000,
		AllowUnverified: true,
		DryRun:          true,
	})
	if err != nil {
		t.Fatalf("NewDaemon(DryRun) with existing peer_id: %v", err)
	}
	defer dExisting.Close()
	if dExisting.cfg.PeerID != "existing-dryrun-peer" {
		t.Fatalf("expected existing peer_id %q, got %q", "existing-dryrun-peer", dExisting.cfg.PeerID)
	}
	if _, err := os.Stat(missingWatch2); !os.IsNotExist(err) {
		t.Fatalf("DryRun created WatchDir %q when DataDir existed", missingWatch2)
	}

	// 3. DryRun tryAdoptEntry MUST populate RepoType and AdoptedAt on BOTH full and slice adoptions
	//    so typed pins (dataset/org/repo) and MinHoldDuration evaluate accurately during dry-run!
	const sliceShard int64 = 8_000_000_000
	sliceFiles := []manifest.FileEntry{
		{Path: "shard-00001.parquet", SizeBytes: sliceShard},
		{Path: "shard-00002.parquet", SizeBytes: sliceShard},
	}
	computedSlices, _ := catalog.ComputeSlices(sliceFiles)
	if len(computedSlices) < 2 {
		t.Fatalf("expected >=2 slices for sliceFiles, got %d", len(computedSlices))
	}
	fixedNow := time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC)
	dMeta, err := NewDaemon(Config{
		CatalogAPI:              "https://openface.local",
		DataDir:                 missingDataDir,
		StorageBudget:           4_000_000_000 + sliceShard + 1_000_000, // fits 4GB full dataset + one 8GB slice of a 16GB dataset
		EnableEmbeddedP2P:       true,
		PinnedRepos:             []string{"dataset/org/pinned-ds"},
		OverReplicatedThreshold: 25,
		EndangeredThreshold:     3,
		MinHoldDuration:         30 * time.Minute,
		AllowUnverified:         true,
		DryRun:                  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dMeta.Close()
	dMeta.nowFn = func() time.Time { return fixedNow }

	fullDSHash := strings.Repeat("1", 64)
	fullDS := catalog.Entry{
		Manifest: manifest.Manifest{
			RepoID:         "org/pinned-ds",
			RepoType:       "dataset",
			Tier:           1,
			InfoHashV2:     fullDSHash,
			TotalSizeBytes: 4_000_000_000,
		},
		SeederCount:    80, // heavily over-replicated, but typed-pinned!
		HasTorrentBlob: true,
	}
	dMeta.tryAdoptEntry(context.Background(), fullDS)
	recFull, ok := dMeta.adopted[fullDSHash]
	if !ok {
		t.Fatal("expected dry-run full adoption recorded in d.adopted")
	}
	if recFull.RepoType != "dataset" {
		t.Fatalf("dry-run full adoptedRepo.RepoType = %q, want %q", recFull.RepoType, "dataset")
	}
	if !recFull.AdoptedAt.Equal(fixedNow) {
		t.Fatalf("dry-run full adoptedRepo.AdoptedAt = %v, want %v", recFull.AdoptedAt, fixedNow)
	}
	if !dMeta.isPinned(recFull.RepoType, recFull.RepoID) {
		t.Fatal("typed pin dataset/org/pinned-ds did not match dry-run full adoptedRepo")
	}

	sliceDSHash := strings.Repeat("2", 64)
	sliceDS := catalog.Entry{
		Manifest: manifest.Manifest{
			RepoID:         "org/sliced-ds",
			RepoType:       "dataset",
			Tier:           1,
			InfoHashV2:     sliceDSHash,
			TotalSizeBytes: 2 * sliceShard,
			Files:          sliceFiles,
		},
		SeederCount:    80,
		HasTorrentBlob: true,
		SliceHealth: &catalog.SliceHealth{
			Slices: []catalog.SliceSpec{
				{SliceID: computedSlices[0].SliceID, SizeBytes: computedSlices[0].SizeBytes, SeederCount: 1},
				{SliceID: computedSlices[1].SliceID, SizeBytes: computedSlices[1].SizeBytes, SeederCount: 80},
			},
		},
	}
	dMeta.tryAdoptEntry(context.Background(), sliceDS)
	recSlice, ok := dMeta.adopted[sliceDSHash]
	if !ok {
		t.Fatal("expected dry-run slice adoption recorded in d.adopted")
	}
	if recSlice.RepoType != "dataset" {
		t.Fatalf("dry-run slice adoptedRepo.RepoType = %q, want %q", recSlice.RepoType, "dataset")
	}
	if !recSlice.AdoptedAt.Equal(fixedNow) {
		t.Fatalf("dry-run slice adoptedRepo.AdoptedAt = %v, want %v", recSlice.AdoptedAt, fixedNow)
	}

	// Verify MinHoldDuration and typed pin protect dry-run records during rebalance:
	// with fixedNow + 5m (< 30m MinHoldDuration), NEITHER record is eligible for eviction!
	dMeta.nowFn = func() time.Time { return fixedNow.Add(5 * time.Minute) }
	target := catalog.Entry{
		Manifest: manifest.Manifest{
			RepoID:         "org/endangered-t0",
			RepoType:       "model",
			Tier:           0,
			InfoHashV2:     strings.Repeat("3", 64),
			TotalSizeBytes: 6_000_000_000,
		},
		SeederCount:    1,
		HasTorrentBlob: true,
	}
	catMap := map[string]catalog.Entry{
		fullDSHash:                 fullDS,
		sliceDSHash:                sliceDS,
		target.Manifest.InfoHashV2: target,
	}
	// Run with DryRun=false temporarily to observe whether rebalance would evict either record:
	// 1) Within MinHoldDuration (5m < 30m), nothing can be evicted.
	dMeta.cfg.DryRun = false
	dMeta.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("unexpected network call %s: neither pinned nor held record should be evictable", r.URL.Path)
		return nil, nil
	})}
	if changed := dMeta.rebalanceForEndangeredTier0(context.Background(), []catalog.Entry{target}, catMap); changed {
		t.Fatal("expected MinHoldDuration + typed pin to prevent eviction")
	}

	// 2) After MinHoldDuration elapses (45m > 30m), make target need 9GB so freeing ONLY sliceDS (8GB)
	//    leaves 4GB + 9GB = 13GB > 12.001GB budget, proving fullDS's typed pin (dataset/org/pinned-ds)
	//    protects it from being evicted!
	dMeta.nowFn = func() time.Time { return fixedNow.Add(45 * time.Minute) }
	target.Manifest.TotalSizeBytes = 9_000_000_000
	catMap[target.Manifest.InfoHashV2] = target
	if changed := dMeta.rebalanceForEndangeredTier0(context.Background(), []catalog.Entry{target}, catMap); changed {
		t.Fatal("expected typed dataset pin on dry-run adopted record to block eviction after MinHoldDuration")
	}
}

func TestDryRunEmbeddedP2PWithWatchDirPreviewsSlicesAndRebalance(t *testing.T) {
	const sliceShard int64 = 8_000_000_000
	sliceFiles := []manifest.FileEntry{
		{Path: "shard-00001.safetensors", SizeBytes: sliceShard},
		{Path: "shard-00002.safetensors", SizeBytes: sliceShard},
	}
	computedSlices, _ := catalog.ComputeSlices(sliceFiles)
	if len(computedSlices) < 2 {
		t.Fatalf("expected >=2 slices, got %d", len(computedSlices))
	}

	slicedIH := strings.Repeat("a", 64)
	slicedEntry := catalog.Entry{
		Manifest: manifest.Manifest{
			RepoID:         "org/big-sliced-model",
			RepoType:       "model",
			Tier:           0,
			InfoHashV2:     slicedIH,
			TotalSizeBytes: 2 * sliceShard,
			Files:          sliceFiles,
		},
		SeederCount:    1,
		HasTorrentBlob: true,
		SliceHealth: &catalog.SliceHealth{
			Slices: []catalog.SliceSpec{
				{SliceID: computedSlices[0].SliceID, SizeBytes: computedSlices[0].SizeBytes, SeederCount: 0},
				{SliceID: computedSlices[1].SliceID, SizeBytes: computedSlices[1].SizeBytes, SeederCount: 5},
			},
		},
	}

	// 1. Fresh --dry-run with EnableEmbeddedP2P=true AND WatchDir set (non-existent dirs):
	//    isExternalWatchOnly() MUST be false so Path B partial slice adoption previews cleanly
	//    with d.p2pEngine == nil, zero panics, and ZERO filesystem writes!
	tmpParent := t.TempDir()
	missingData := filepath.Join(tmpParent, "dry-data")
	missingWatch := filepath.Join(tmpParent, "dry-watch")
	dFresh, err := NewDaemon(Config{
		CatalogAPI:        "https://openface.local",
		DataDir:           missingData,
		WatchDir:          missingWatch,
		StorageBudget:     sliceShard + 1_000_000, // smaller than full 16GB archive, fits 1 slice
		MinFreeDiskBytes:  1,
		EnableEmbeddedP2P: true,
		AllowUnverified:   true,
		DryRun:            true,
	})
	if err != nil {
		t.Fatalf("NewDaemon(dry-run + embedded p2p + watchdir): %v", err)
	}
	defer dFresh.Close()
	if dFresh.p2pEngine != nil {
		t.Fatal("expected nil p2pEngine in DryRun mode")
	}
	if dFresh.isExternalWatchOnly() {
		t.Fatal("expected isExternalWatchOnly() == false when DryRun && EnableEmbeddedP2P")
	}
	dFresh.diskFreeFn = func(string) (int64, error) { return 100 * sliceShard, nil }
	dFresh.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if strings.HasPrefix(r.URL.Path, "/api/v1/swarm/endangered") {
				_ = json.NewEncoder(rec).Encode(map[string]any{"items": []catalog.Entry{slicedEntry}})
				return rec.Result(), nil
			}
			t.Errorf("unexpected HTTP call in dry-run SyncOnce: %s", r.URL.Path)
			rec.WriteHeader(http.StatusNotFound)
			return rec.Result(), nil
		}),
	}
	if err := dFresh.SyncOnce(context.Background()); err != nil {
		t.Fatalf("dry-run SyncOnce failed: %v", err)
	}
	recSlice, ok := dFresh.adopted[slicedIH]
	if !ok || recSlice.Full || len(recSlice.Slices) == 0 || dFresh.usedBytes <= 0 {
		t.Fatalf("expected dry-run Path B partial slice preview, got ok=%v rec=%+v usedBytes=%d", ok, recSlice, dFresh.usedBytes)
	}
	if _, err := os.Stat(missingData); !os.IsNotExist(err) {
		t.Fatalf("dry-run created DataDir %q on disk (err=%v)", missingData, err)
	}
	if _, err := os.Stat(missingWatch); !os.IsNotExist(err) {
		t.Fatalf("dry-run created WatchDir %q on disk (err=%v)", missingWatch, err)
	}

	// 2. Existing DataDir with allocated local swarm file + WatchDir + EnableEmbeddedP2P + DryRun:
	//    endangeredRescueBytesNeeded MUST return the endangered slice size and reclaimableLocalDiskBytes
	//    MUST credit local swarm bytes so rebalanceForEndangeredTier0 previews eviction without deleting or
	//    writing any files on disk!
	existingData := t.TempDir()
	existingWatch := t.TempDir()
	overIH := strings.Repeat("b", 64)
	overDir := filepath.Join(existingData, "swarm", "org--over-held@rev1")
	if err := os.MkdirAll(overDir, 0o755); err != nil {
		t.Fatal(err)
	}
	overFile := filepath.Join(overDir, "weights.bin")
	if err := os.WriteFile(overFile, bytes.Repeat([]byte("W"), 16_384), 0o644); err != nil {
		t.Fatal(err)
	}
	stateSentinel := `[{"repo_id":"org/over-held","repo_type":"model","infohash_v2":"` + overIH + `","torrent_name":"org--over-held@rev1","size_bytes":8500000000,"full":true,"adopted_at":"2026-01-01T00:00:00Z"}]`
	stateFile := filepath.Join(existingData, "seeder_state.json")
	if err := os.WriteFile(stateFile, []byte(stateSentinel), 0o644); err != nil {
		t.Fatal(err)
	}

	dReb, err := NewDaemon(Config{
		PeerID:                  "dry-rebalance-node",
		CatalogAPI:              "https://openface.local",
		DataDir:                 existingData,
		WatchDir:                existingWatch,
		StorageBudget:           9_000_000_000, // full with over-held (8.5GB); freeing it fits one 8GB endangered slice
		MinFreeDiskBytes:        10_000,        // tight floor so disk-reclaim preview depends on reclaimableLocalDiskBytes > 0
		OverReplicatedThreshold: 25,
		EndangeredThreshold:     3,
		MinHoldDuration:         30 * time.Minute,
		EnableEmbeddedP2P:       true,
		AllowUnverified:         true,
		DryRun:                  true,
	})
	if err != nil {
		t.Fatalf("NewDaemon(existing dry-run rebalance): %v", err)
	}
	defer dReb.Close()
	if dReb.p2pEngine != nil {
		t.Fatal("expected nil p2pEngine in DryRun rebalance preview")
	}

	need := dReb.endangeredRescueBytesNeeded(slicedEntry, 3)
	if need != computedSlices[0].SizeBytes {
		t.Fatalf("expected dry-run endangeredRescueBytesNeeded=%d, got %d", computedSlices[0].SizeBytes, need)
	}
	reclaim := dReb.reclaimableLocalDiskBytes(dReb.adopted[overIH])
	if reclaim <= 0 {
		t.Fatalf("expected dry-run reclaimableLocalDiskBytes > 0, got %d", reclaim)
	}

	// Set available disk so ONLY crediting reclaimableLocalDiskBytes satisfies (avail + reclaim >= need + minFree).
	dReb.diskFreeFn = func(string) (int64, error) {
		return need + dReb.cfg.MinFreeDiskBytes - reclaim, nil
	}
	overLive := catalog.Entry{
		Manifest:       manifest.Manifest{RepoID: "org/over-held", RepoType: "model", Tier: 1, InfoHashV2: overIH, TotalSizeBytes: 8_500_000_000},
		SeederCount:    80,
		HasTorrentBlob: true,
	}
	catMap := map[string]catalog.Entry{
		overIH:   overLive,
		slicedIH: slicedEntry,
	}

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	changed := dReb.rebalanceForEndangeredTier0(context.Background(), []catalog.Entry{slicedEntry}, catMap)
	log.SetOutput(origOut)

	if changed {
		t.Fatal("dry-run rebalance must not mutate state (changed should be false)")
	}
	if !strings.Contains(logBuf.String(), "[dry-run] rebalance would evict 1 over-replicated archive(s)") {
		t.Fatalf("expected dry-run rebalance preview log, got: %q", logBuf.String())
	}
	// Verify zero filesystem writes/deletions occurred.
	if _, err := os.Stat(overFile); err != nil {
		t.Fatalf("dry-run deleted local swarm file %q: %v", overFile, err)
	}
	gotState, err := os.ReadFile(stateFile)
	if err != nil || string(gotState) != stateSentinel {
		t.Fatalf("dry-run modified seeder_state.json: got=%q err=%v", string(gotState), err)
	}
	watchEntries, err := os.ReadDir(existingWatch)
	if err != nil || len(watchEntries) != 0 {
		t.Fatalf("dry-run wrote files into WatchDir: entries=%v err=%v", watchEntries, err)
	}

	// 3. Control check: EnableEmbeddedP2P=false with WatchDir and DryRun=true MUST still treat
	//    the daemon as external watch-only (skipping slices and reporting 0 reclaimable local disk).
	dWatchOnly, err := NewDaemon(Config{
		PeerID:            "dry-watch-only",
		CatalogAPI:        "https://openface.local",
		DataDir:           existingData,
		WatchDir:          existingWatch,
		StorageBudget:     sliceShard + 1_000_000,
		EnableEmbeddedP2P: false,
		AllowUnverified:   true,
		DryRun:            true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dWatchOnly.Close()
	if !dWatchOnly.isExternalWatchOnly() {
		t.Fatal("expected isExternalWatchOnly() == true when EnableEmbeddedP2P=false && WatchDir!=\"\"")
	}
	if got := dWatchOnly.endangeredRescueBytesNeeded(slicedEntry, 3); got != 0 {
		t.Fatalf("expected watch-only endangeredRescueBytesNeeded == 0 for oversized sliced archive, got %d", got)
	}
	if got := dWatchOnly.reclaimableLocalDiskBytes(dWatchOnly.adopted[overIH]); got != 0 {
		t.Fatalf("expected watch-only reclaimableLocalDiskBytes == 0, got %d", got)
	}
	dWatchOnly.tryAdoptEntry(context.Background(), slicedEntry)
	if _, adoptedSlice := dWatchOnly.adopted[slicedIH]; adoptedSlice {
		t.Fatal("expected external watch-only dry-run to skip Path B partial slice adoption")
	}
}

func TestMinFreeDiskAccountsForPendingUnallocatedBytes(t *testing.T) {
	const (
		GB        int64 = 1_000_000_000
		repoSize        = 30 * GB
		freeDisk        = 50 * GB
		minFloor        = 10 * GB
	)

	// 5 x 30 GB repos on 50 GB free with --min-free-disk 10GB:
	// After adopting repo #1 (30 GB), OS free space is still 50 GB because blocks haven't been
	// written yet (or DryRun made no writes). Pending unallocated bytes = 30 GB, leaving only
	// 20 GB effective free -> MUST stop after adopting 1 repo instead of queueing 150 GB!
	entries := make([]catalog.Entry, 5)
	torrents := make(map[string][]byte, 5)
	for i := 0; i < 5; i++ {
		tName := fmt.Sprintf("org--big-model-%d@rev1", i+1)
		pack := makeTestTorrent(t, tName, []byte(fmt.Sprintf("weights-%d", i+1)))
		torrents[pack.InfoHashV2] = pack.TorrentBytes
		entries[i] = catalog.Entry{
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         fmt.Sprintf("org/big-model-%d", i+1),
				RepoType:       "model",
				Revision:       "rev1",
				Tier:           0,
				TotalSizeBytes: repoSize,
				InfoHashV1:     pack.InfoHashV1,
				InfoHashV2:     pack.InfoHashV2,
				MagnetURI:      pack.MagnetURI,
			},
			SeederCount:    1,
			Health:         catalog.HealthEndangered,
			HasTorrentBlob: true,
		}
	}

	for _, dryRun := range []bool{false, true} {
		mode := "normal"
		if dryRun {
			mode = "dry-run"
		}
		t.Run(mode, func(t *testing.T) {
			d, err := NewDaemon(Config{
				PeerID:           "pending-disk-" + mode,
				CatalogAPI:       "https://openface.local",
				DataDir:          t.TempDir(),
				StorageBudget:    0, // unlimited budget so ONLY MinFreeDiskBytes bounds adoption
				MinFreeDiskBytes: minFloor,
				AllowUnverified:  true,
				DryRun:           dryRun,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()

			d.diskFreeFn = func(string) (int64, error) { return freeDisk, nil }
			d.httpClient = &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					rec := httptest.NewRecorder()
					switch {
					case strings.HasPrefix(r.URL.Path, "/api/v1/swarm/endangered"):
						_ = json.NewEncoder(rec).Encode(map[string]any{"items": entries})
					case strings.HasPrefix(r.URL.Path, "/api/v1/torrents/"):
						ih := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/torrents/"), ".torrent")
						if raw, ok := torrents[ih]; ok {
							_, _ = rec.Write(raw)
						} else {
							rec.WriteHeader(http.StatusNotFound)
						}
					case r.URL.Path == "/api/v1/swarm/heartbeat":
						_ = json.NewEncoder(rec).Encode(map[string]string{"status": "ok"})
					default:
						rec.WriteHeader(http.StatusNotFound)
					}
					return rec.Result(), nil
				}),
			}

			if err := d.SyncOnce(context.Background()); err != nil {
				t.Fatalf("SyncOnce(%s): %v", mode, err)
			}
			if got := len(d.adopted); got != 1 {
				t.Fatalf("DISK SAFETY (%s): expected exactly 1 repo (30GB) adopted on 50GB free with 10GB floor, got %d (%d bytes committed)",
					mode, got, d.usedBytes)
			}
			if gotPending := d.pendingUnallocatedDiskBytes(); gotPending != repoSize {
				t.Fatalf("pendingUnallocatedDiskBytes(%s) = %d, want %d", mode, gotPending, repoSize)
			}
		})
	}

	// Path B partial slice extension MUST subtract pending unallocated bytes WITHOUT double-counting
	// the previously adopted slice of the same archive.
	t.Run("path_b_slice_headroom_and_no_double_count", func(t *testing.T) {
		const sliceSz = 8 * GB
		files := []manifest.FileEntry{
			{Path: "shard-1.bin", SizeBytes: sliceSz},
			{Path: "shard-2.bin", SizeBytes: sliceSz},
			{Path: "shard-3.bin", SizeBytes: sliceSz},
		}
		computed, _ := catalog.ComputeSlices(files)
		if len(computed) < 3 {
			t.Fatalf("expected >=3 slices, got %d", len(computed))
		}
		slicedPack := makeTestTorrent(t, "org--sliced-pending@rev1", []byte("sliced"))
		slicedEntry := catalog.Entry{
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         "org/sliced-pending",
				RepoType:       "model",
				Revision:       "rev1",
				Tier:           0,
				TotalSizeBytes: 3 * sliceSz,
				InfoHashV1:     slicedPack.InfoHashV1,
				InfoHashV2:     slicedPack.InfoHashV2,
				Files:          files,
			},
			SeederCount:    1,
			HasTorrentBlob: true,
			SliceHealth: &catalog.SliceHealth{
				Slices: []catalog.SliceSpec{
					{SliceID: computed[0].SliceID, SizeBytes: computed[0].SizeBytes, SeederCount: 0},
					{SliceID: computed[1].SliceID, SizeBytes: computed[1].SizeBytes, SeederCount: 1},
					{SliceID: computed[2].SliceID, SizeBytes: computed[2].SizeBytes, SeederCount: 2},
				},
			},
		}

		d, err := NewDaemon(Config{
			PeerID:           "slice-pending-node",
			CatalogAPI:       "https://openface.local",
			DataDir:          t.TempDir(),
			StorageBudget:    100 * GB,
			MinFreeDiskBytes: minFloor, // 10 GB floor
			AllowUnverified:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		d.progressFn = func() []p2p.TorrentProgress { return nil }
		d.httpClient = &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				if r.URL.Path == "/api/v1/torrents/"+slicedPack.InfoHashV2+".torrent" {
					_, _ = rec.Write(slicedPack.TorrentBytes)
					return rec.Result(), nil
				}
				rec.WriteHeader(http.StatusNotFound)
				return rec.Result(), nil
			}),
		}

		// Already holding one 20 GB pending repo on 40 GB free (floor 10 GB):
		// effectiveAvail = 20 GB, headroom above 10 GB floor = 10 GB -> fits EXACTLY 1 x 8 GB slice!
		d.adopted[entries[0].Manifest.InfoHashV2] = adoptedRepo{
			RepoID:      entries[0].Manifest.RepoID,
			RepoType:    "model",
			InfoHashV2:  entries[0].Manifest.InfoHashV2,
			TorrentName: "org--big-model-1@rev1",
			SizeBytes:   20 * GB,
			Full:        true,
		}
		d.usedBytes = 20 * GB
		avail := 40 * GB
		d.diskFreeFn = func(string) (int64, error) { return avail, nil }

		if !d.tryAdoptEntry(context.Background(), slicedEntry) {
			t.Fatal("expected 1 x 8GB slice to fit in 10GB effective headroom")
		}
		rec := d.adopted[slicedPack.InfoHashV2]
		if rec.Full || len(rec.Slices) != 1 || rec.SizeBytes != sliceSz {
			t.Fatalf("expected exactly 1 slice (8GB) adopted, got %+v", rec)
		}

		// Pending is now 20 GB + 8 GB = 28 GB. Free space grows to 46 GB -> effectiveAvail = 18 GB,
		// headroom = 8 GB -> extending slicedEntry with 1 MORE 8 GB slice MUST succeed (no double-counting
		// of the first 8 GB slice!) and MUST NOT grab the 3rd slice!
		avail = 46 * GB
		if !d.tryAdoptEntry(context.Background(), slicedEntry) {
			t.Fatal("expected second 8GB slice extension to fit cleanly without double-counting first slice")
		}
		rec = d.adopted[slicedPack.InfoHashV2]
		if rec.Full || len(rec.Slices) != 2 || rec.SizeBytes != 2*sliceSz {
			t.Fatalf("expected exactly 2 slices (16GB) adopted after extension, got %+v", rec)
		}
	})
}

func TestSingleSegmentPinsNormalizeAndFetch(t *testing.T) {
	// 1. normalizePinToken cleanly separates explicitly typed pins ("<type>:<repoID>") from
	//    untyped "<repo>" / "<org>/<repo>" pins and rejects invalid 3-segment/colon prefixes.
	normCases := []struct {
		in   string
		want string
	}{
		{"gpt2", "gpt2"},
		{"models/GPT2", "model:gpt2"},
		{"model:gpt2", "model:gpt2"},
		{"datasets/SQuAD", "dataset:squad"},
		{"dataset:squad", "dataset:squad"},
		{"spaces/Demo", "space:demo"},
		{"space:demo", "space:demo"},
		{"models/Org/Repo", "model:org/repo"},
		{"model/Org/Repo", "model:org/repo"},
		{"datasets/Org/DS", "dataset:org/ds"},
		{"dataset/Org/DS", "dataset:org/ds"},
		{"spaces/Org/Space", "space:org/space"},
		{"Org/Repo", "org/repo"},
		{"Qwen/Qwen3-8B", "qwen/qwen3-8b"},
		{"model/custom-repo", "model/custom-repo"}, // untyped 2-segment org/repo where org is "model"
		{"typo/org/repo", ""},                      // invalid 3-segment type prefix -> rejected!
		{"typo:foo", ""},                           // invalid colon type prefix -> rejected!
		{"model:", ""},                             // empty repo after colon -> rejected!
		{"model:a/b/c", ""},                        // >2 segments after colon -> rejected!
		{"a/b/c/d", ""},                            // >3 segments -> rejected!
	}
	for _, tc := range normCases {
		if got := normalizePinToken(tc.in); got != tc.want {
			t.Fatalf("normalizePinToken(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	gpt2Hash := strings.Repeat("a", 64)
	squadHash := strings.Repeat("b", 64)
	ownerModelHash := strings.Repeat("c", 64)
	qwenHash := strings.Repeat("d", 64)
	dsCollisionHash := strings.Repeat("e", 64)

	var seenPaths []string
	d, err := NewDaemon(Config{
		CatalogAPI:      "https://openface.local",
		DataDir:         t.TempDir(),
		StorageBudget:   10_000_000,
		PinnedRepos:     []string{"gpt2", "datasets/squad", "models/foo", "Qwen/Qwen3-8B", "typo/org/repo"},
		AllowUnverified: true,
		DryRun:          true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Invalid 3-segment pin "typo/org/repo" must be ignored and never match anything.
	if d.isPinned("model", "org/repo") || d.isPinned("model", "typo/org/repo") {
		t.Fatal("invalid 3-segment pin typo/org/repo must NOT match any repository")
	}
	// Explicitly typed "models/foo" matches ONLY model:foo — NEVER dataset:model/foo, model:model/foo, or dataset:foo!
	if !d.isPinned("model", "foo") {
		t.Fatal("expected models/foo to match (model, foo)")
	}
	if d.isPinned("dataset", "model/foo") {
		t.Fatal("SECURITY: explicitly typed models/foo MUST NOT match dataset with repoID model/foo")
	}
	if d.isPinned("model", "model/foo") {
		t.Fatal("SECURITY: explicitly typed models/foo MUST NOT match model with repoID model/foo")
	}
	if d.isPinned("dataset", "foo") {
		t.Fatal("SECURITY: explicitly typed models/foo MUST NOT match dataset with repoID foo")
	}
	// Untyped pins match as expected.
	if !d.isPinned("model", "gpt2") || !d.isPinned("dataset", "squad") || !d.isPinned("model", "Qwen/Qwen3-8B") {
		t.Fatal("expected single-segment, dataset, and org/repo pins to match isPinned")
	}
	if d.isPinned("model", "squad") || d.isPinned("model", "dataset/squad") {
		t.Fatal("explicitly typed datasets/squad must NOT match model:squad or model:dataset/squad")
	}

	d.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenPaths = append(seenPaths, r.URL.RequestURI())
			rec := httptest.NewRecorder()
			switch r.URL.Path {
			case "/api/v1/repos/model/gpt2":
				_ = json.NewEncoder(rec).Encode(catalog.Entry{
					HasTorrentBlob: true,
					Manifest:       manifest.Manifest{RepoID: "gpt2", RepoType: "model", InfoHashV2: gpt2Hash, TotalSizeBytes: 1024},
				})
			case "/api/v1/repos/dataset/squad":
				_ = json.NewEncoder(rec).Encode(catalog.Entry{
					HasTorrentBlob: true,
					Manifest:       manifest.Manifest{RepoID: "squad", RepoType: "dataset", InfoHashV2: squadHash, TotalSizeBytes: 2048},
				})
			case "/api/v1/repos/model/model/custom-repo":
				_ = json.NewEncoder(rec).Encode(catalog.Entry{
					HasTorrentBlob: true,
					Manifest:       manifest.Manifest{RepoID: "model/custom-repo", RepoType: "model", InfoHashV2: ownerModelHash, TotalSizeBytes: 4096},
				})
			case "/api/v1/repos/model/qwen/qwen3-8b":
				_ = json.NewEncoder(rec).Encode(catalog.Entry{
					HasTorrentBlob: true,
					Manifest:       manifest.Manifest{RepoID: "Qwen/Qwen3-8B", RepoType: "model", InfoHashV2: qwenHash, TotalSizeBytes: 8192},
				})
			case "/api/v1/repos/dataset/model/foo", "/api/v1/repos/model/model/foo":
				// Collision trap: ONLY exists under org="model", NOT single-segment model "foo"!
				_ = json.NewEncoder(rec).Encode(catalog.Entry{
					HasTorrentBlob: true,
					Manifest:       manifest.Manifest{RepoID: "model/foo", RepoType: "dataset", InfoHashV2: dsCollisionHash, TotalSizeBytes: 512},
				})
			default:
				rec.WriteHeader(http.StatusNotFound)
			}
			return rec.Result(), nil
		}),
	}

	// 2. Invalid 3-segment pin "typo/org/repo" is strictly rejected with zero HTTP requests.
	seenPaths = nil
	if _, ok := d.fetchPinnedEntry(context.Background(), "typo/org/repo"); ok {
		t.Fatal("fetchPinnedEntry(typo/org/repo) MUST be rejected")
	}
	if len(seenPaths) != 0 {
		t.Fatalf("expected 0 HTTP requests for invalid 3-segment pin typo/org/repo, got %v", seenPaths)
	}

	// 3. Explicitly typed "models/foo" queries ONLY /api/v1/repos/model/foo?default_subset=1 and
	//    NEVER falls back to /api/v1/repos/dataset/model/foo or /api/v1/repos/model/model/foo!
	seenPaths = nil
	if entry, ok := d.fetchPinnedEntry(context.Background(), "models/foo"); ok {
		t.Fatalf("fetchPinnedEntry(models/foo) must NOT fall back to colliding dataset/model/foo, got %+v", entry)
	}
	if len(seenPaths) != 1 || seenPaths[0] != "/api/v1/repos/model/foo?default_subset=1" {
		t.Fatalf("expected models/foo to query ONLY /api/v1/repos/model/foo?default_subset=1, got %v", seenPaths)
	}

	// 4. Explicitly typed colon pin "dataset:squad" queries ONLY /api/v1/repos/dataset/squad?default_subset=1!
	seenPaths = nil
	entry, ok := d.fetchPinnedEntry(context.Background(), "dataset:squad")
	if !ok || entry.Manifest.InfoHashV2 != squadHash {
		t.Fatalf("fetchPinnedEntry(dataset:squad) = (%+v, %v), want %s", entry, ok, squadHash)
	}
	if len(seenPaths) != 1 || seenPaths[0] != "/api/v1/repos/dataset/squad?default_subset=1" {
		t.Fatalf("expected dataset:squad to query ONLY /api/v1/repos/dataset/squad?default_subset=1, got %v", seenPaths)
	}

	// 5. Untyped 1-segment pin "gpt2" hits /api/v1/repos/model/gpt2?default_subset=1.
	seenPaths = nil
	entry, ok = d.fetchPinnedEntry(context.Background(), "gpt2")
	if !ok || entry.Manifest.InfoHashV2 != gpt2Hash {
		t.Fatalf("fetchPinnedEntry(gpt2) = (%+v, %v), want %s", entry, ok, gpt2Hash)
	}

	// 6. Untyped 1-segment dataset pin "squad" tries model/squad then falls back to dataset/squad.
	seenPaths = nil
	entry, ok = d.fetchPinnedEntry(context.Background(), "squad")
	if !ok || entry.Manifest.InfoHashV2 != squadHash {
		t.Fatalf("fetchPinnedEntry(squad) = (%+v, %v), want %s", entry, ok, squadHash)
	}
	if len(seenPaths) != 2 || seenPaths[0] != "/api/v1/repos/model/squad?default_subset=1" || seenPaths[1] != "/api/v1/repos/dataset/squad?default_subset=1" {
		t.Fatalf("unexpected request sequence for untyped squad pin: %v", seenPaths)
	}

	// 7. Untyped 2-segment pin "Qwen/Qwen3-8B" hits /api/v1/repos/model/qwen/qwen3-8b?default_subset=1.
	seenPaths = nil
	entry, ok = d.fetchPinnedEntry(context.Background(), "Qwen/Qwen3-8B")
	if !ok || entry.Manifest.InfoHashV2 != qwenHash {
		t.Fatalf("fetchPinnedEntry(Qwen/Qwen3-8B) = (%+v, %v), want %s", entry, ok, qwenHash)
	}

	// 8. Untyped 2-segment pin "model/custom-repo" (org literally named "model") hits /api/v1/repos/model/model/custom-repo directly.
	seenPaths = nil
	entry, ok = d.fetchPinnedEntry(context.Background(), "model/custom-repo")
	if !ok || entry.Manifest.InfoHashV2 != ownerModelHash {
		t.Fatalf("fetchPinnedEntry(model/custom-repo) = (%+v, %v), want %s", entry, ok, ownerModelHash)
	}
	if len(seenPaths) != 1 || seenPaths[0] != "/api/v1/repos/model/model/custom-repo?default_subset=1" {
		t.Fatalf("expected untyped org/repo model/custom-repo to query /api/v1/repos/model/model/custom-repo?default_subset=1, got %v", seenPaths)
	}

	// 9. Traversal and malformed pins are strictly rejected.
	for _, bad := range []string{"", ".", "..", "bad..repo", "model/..", "models/..", "model:..", "typo/org/repo", "badtype:foo"} {
		if _, ok := d.fetchPinnedEntry(context.Background(), bad); ok {
			t.Fatalf("SECURITY: fetchPinnedEntry must reject %q", bad)
		}
	}
}

func TestPendingUnallocatedDiskBytesRespectsLiveProgressAndRebalance(t *testing.T) {
	const (
		GB       int64 = 1_000_000_000
		minFloor       = 10 * GB
	)

	// (a) Completed 200 GB seeding archives on compressed (ZFS/Btrfs/APFS) or hardlinked/legacy
	//     filesystems MUST contribute 0 to pendingUnallocatedDiskBytes, allow new adoptions,
	//     and NOT be needlessly evicted by rebalanceForEndangeredTier0.
	t.Run("completed_seeding_compressed_and_hardlinked_zero_pending", func(t *testing.T) {
		dataDir := t.TempDir()
		packCompressed := makeTestTorrent(t, "org--zfs-compressed@rev1", []byte("compressed-weights"))
		packHardlinked := makeTestTorrent(t, "org--hardlinked-legacy@rev1", []byte("hardlinked-weights"))
		packNewTarget := makeTestTorrent(t, "org--new-tier0@rev1", []byte("new-tier0-weights"))

		// Write only 4 KiB on disk for packCompressed (simulating physical << logical 200 GB on ZFS)
		// and 0 bytes under DataDir/swarm for packHardlinked (simulating hardlinked/legacy archive).
		compDir := filepath.Join(dataDir, "swarm", "org--zfs-compressed@rev1")
		if err := os.MkdirAll(compDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(compDir, "weights.bin"), bytes.Repeat([]byte("Z"), 4096), 0o644); err != nil {
			t.Fatal(err)
		}

		d, err := NewDaemon(Config{
			PeerID:                  "zfs-seeding-node",
			CatalogAPI:              "https://openface.local",
			DataDir:                 dataDir,
			StorageBudget:           0, // unlimited budget so only MinFreeDiskBytes governs disk safety
			MinFreeDiskBytes:        minFloor,
			OverReplicatedThreshold: 10,
			EndangeredThreshold:     3,
			MinHoldDuration:         -1,
			AllowUnverified:         true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()

		d.adopted[packCompressed.InfoHashV2] = adoptedRepo{
			RepoID:      "org/zfs-compressed",
			RepoType:    "model",
			InfoHashV1:  packCompressed.InfoHashV1,
			InfoHashV2:  packCompressed.InfoHashV2,
			TorrentName: "org--zfs-compressed@rev1",
			SizeBytes:   200 * GB,
			Full:        true,
		}
		d.adopted[packHardlinked.InfoHashV2] = adoptedRepo{
			RepoID:      "org/hardlinked-legacy",
			RepoType:    "model",
			InfoHashV1:  packHardlinked.InfoHashV1,
			InfoHashV2:  packHardlinked.InfoHashV2,
			TorrentName: "org--hardlinked-legacy@rev1",
			SizeBytes:   200 * GB,
			Full:        true,
		}
		d.usedBytes = 400 * GB
		d.diskFreeFn = func(string) (int64, error) { return 50 * GB, nil }

		progressCalls := 0
		d.progressFn = func() []p2p.TorrentProgress {
			progressCalls++
			return []p2p.TorrentProgress{
				{
					InfoHash:       packCompressed.InfoHashV1,
					Name:           "org--zfs-compressed@rev1",
					BytesCompleted: 200 * GB,
					TargetBytes:    200 * GB,
					TotalBytes:     200 * GB,
					Seeding:        true,
				},
				{
					InfoHash:       packHardlinked.InfoHashV2[:40],
					Name:           "org--hardlinked-legacy@rev1",
					BytesCompleted: 200 * GB,
					TargetBytes:    200 * GB,
					TotalBytes:     200 * GB,
					Seeding:        true,
				},
			}
		}

		// Single snapshot inside pendingUnallocatedDiskBytes -> must return 0 (no 400 GB phantom debt!).
		if got := d.pendingUnallocatedDiskBytes(); got != 0 {
			t.Fatalf("pendingUnallocatedDiskBytes() = %d, want 0 for completed seeding archives", got)
		}
		if progressCalls != 1 {
			t.Fatalf("expected pendingUnallocatedDiskBytes to snapshot progressFn once, got %d calls", progressCalls)
		}

		// Rebalance must NOT evict healthy over-replicated completed seeding archives when 50 GB free
		// already accommodates the 30 GB Tier-0 rescue target (30 GB + 10 GB floor = 40 GB <= 50 GB).
		newEntry := catalog.Entry{
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         "org/new-tier0",
				RepoType:       "model",
				Revision:       "rev1",
				Tier:           0,
				TotalSizeBytes: 30 * GB,
				InfoHashV1:     packNewTarget.InfoHashV1,
				InfoHashV2:     packNewTarget.InfoHashV2,
				MagnetURI:      packNewTarget.MagnetURI,
			},
			SeederCount:    1,
			Health:         catalog.HealthEndangered,
			HasTorrentBlob: true,
		}
		catalogByHash := map[string]catalog.Entry{
			packCompressed.InfoHashV2: {
				Manifest:       manifest.Manifest{RepoID: "org/zfs-compressed", RepoType: "model", Tier: 1, TotalSizeBytes: 200 * GB, InfoHashV2: packCompressed.InfoHashV2},
				SeederCount:    50, // over-replicated -> would have been evicted if phantom debt existed!
				HasTorrentBlob: true,
			},
			packHardlinked.InfoHashV2: {
				Manifest:       manifest.Manifest{RepoID: "org/hardlinked-legacy", RepoType: "model", Tier: 1, TotalSizeBytes: 200 * GB, InfoHashV2: packHardlinked.InfoHashV2},
				SeederCount:    50,
				HasTorrentBlob: true,
			},
			packNewTarget.InfoHashV2: newEntry,
		}
		progressCalls = 0
		if changed := d.rebalanceForEndangeredTier0(context.Background(), []catalog.Entry{newEntry}, catalogByHash); changed {
			t.Fatal("rebalanceForEndangeredTier0 must NOT evict completed seeding archives when free disk already suffices")
		}
		if progressCalls != 1 {
			t.Fatalf("expected rebalanceForEndangeredTier0 to snapshot progressFn once, got %d calls", progressCalls)
		}
		if _, ok := d.adopted[packCompressed.InfoHashV2]; !ok {
			t.Fatal("completed compressed seeding archive was unnecessarily evicted")
		}
		if _, ok := d.adopted[packHardlinked.InfoHashV2]; !ok {
			t.Fatal("completed hardlinked seeding archive was unnecessarily evicted")
		}

		// New 30 GB adoption MUST succeed on 50 GB free (10 GB floor) since completed archives have 0 pending debt.
		d.httpClient = &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				if r.URL.Path == "/api/v1/torrents/"+packNewTarget.InfoHashV2+".torrent" {
					_, _ = rec.Write(packNewTarget.TorrentBytes)
					return rec.Result(), nil
				}
				rec.WriteHeader(http.StatusNotFound)
				return rec.Result(), nil
			}),
		}
		if !d.tryAdoptEntry(context.Background(), newEntry) {
			t.Fatal("expected new 30 GB adoption to succeed when existing 200 GB archives are completed & seeding")
		}
		if _, ok := d.adopted[packNewTarget.InfoHashV2]; !ok {
			t.Fatal("expected new-tier0 to be recorded in d.adopted")
		}
	})

	// (b) Actively downloading archive (Seeding == false, 30 GB target, 10 GB completed) contributes
	//     at most 20 GB (min(SizeBytes - allocated, TargetBytes - BytesCompleted)).
	t.Run("active_download_caps_pending_by_remaining_target_bytes", func(t *testing.T) {
		d, err := NewDaemon(Config{
			PeerID:           "active-dl-node",
			CatalogAPI:       "https://openface.local",
			DataDir:          t.TempDir(),
			MinFreeDiskBytes: minFloor,
			AllowUnverified:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()

		ih := strings.Repeat("f", 64)
		rec := adoptedRepo{
			RepoID:      "org/downloading",
			RepoType:    "model",
			InfoHashV2:  ih,
			TorrentName: "org--downloading@rev1",
			SizeBytes:   30 * GB,
			Full:        true,
		}
		d.adopted[ih] = rec

		d.progressFn = func() []p2p.TorrentProgress {
			return []p2p.TorrentProgress{
				{
					InfoHash:       ih[:40],
					Name:           "org--downloading@rev1",
					BytesCompleted: 10 * GB,
					TargetBytes:    30 * GB,
					TotalBytes:     30 * GB,
					Seeding:        false,
				},
			}
		}
		if got := d.pendingUnallocatedDiskBytes(); got != 20*GB {
			t.Fatalf("pendingUnallocatedDiskBytes() = %d, want %d (at most 20 GB remaining)", got, 20*GB)
		}

		// When BytesCompleted reaches TargetBytes (even before Seeding flag flips), remaining == 0.
		d.progressFn = func() []p2p.TorrentProgress {
			return []p2p.TorrentProgress{
				{
					InfoHash:       ih[:40],
					Name:           "org--downloading@rev1",
					BytesCompleted: 30 * GB,
					TargetBytes:    30 * GB,
					TotalBytes:     30 * GB,
					Seeding:        false,
				},
			}
		}
		if got := d.pendingUnallocatedDiskBytes(); got != 0 {
			t.Fatalf("pendingUnallocatedDiskBytes() = %d, want 0 when BytesCompleted == TargetBytes", got)
		}
	})
}

func TestPathBSliceOverflowAndPromotionHeadroomGuard(t *testing.T) {
	const GB int64 = 1_000_000_000

	// 1. Int64 overflow guard in Path B slice loop: a huge slice whose size would wrap
	//    `addedBytes + sl.SizeBytes` negative MUST be skipped rather than bypassing budget/disk caps.
	t.Run("overflow_safe_slice_loop_guard", func(t *testing.T) {
		pack := makeTestTorrent(t, "org--overflow-slices@rev1", []byte("overflow-slices"))
		files := []manifest.FileEntry{
			{Path: "shard-a.bin", SizeBytes: 1 * GB},
			{Path: "shard-b.bin", SizeBytes: math.MaxInt64 - 500},
		}
		entry := catalog.Entry{
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         "org/overflow-slices",
				RepoType:       "model",
				Revision:       "rev1",
				Tier:           0,
				TotalSizeBytes: math.MaxInt64,
				InfoHashV1:     pack.InfoHashV1,
				InfoHashV2:     pack.InfoHashV2,
				Files:          files,
			},
			SeederCount:    1,
			HasTorrentBlob: true,
		}
		d, err := NewDaemon(Config{
			PeerID:          "overflow-guard-node",
			CatalogAPI:      "https://openface.local",
			DataDir:         t.TempDir(),
			StorageBudget:   5 * GB,
			AllowUnverified: true,
			DryRun:          true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()

		d.tryAdoptEntry(context.Background(), entry)
		rec, ok := d.adopted[pack.InfoHashV2]
		if !ok {
			t.Fatal("expected small 1 GB slice to be adopted while huge overflowing slice is skipped")
		}
		if rec.Full || len(rec.Slices) != 1 || rec.SizeBytes != 1*GB || d.usedBytes != 1*GB {
			t.Fatalf("SECURITY: overflowing slice must never wrap negative or promote full; rec=%+v used=%d", rec, d.usedBytes)
		}
	})

	// 2. Promotion headroom guard: when all slices fit budget/disk (20 GB <= 25 GB headroom)
	//    but Manifest.TotalSizeBytes (50 GB) exceeds remaining budget OR MinFreeDiskBytes headroom,
	//    Path B MUST stay in sliced mode instead of exceeding limits!
	for _, tc := range []struct {
		name             string
		storageBudget    int64
		minFreeDiskBytes int64
		freeDisk         int64
	}{
		{name: "budget_exceeded_by_promotion", storageBudget: 25 * GB, minFreeDiskBytes: 0, freeDisk: 500 * GB},
		{name: "disk_headroom_exceeded_by_promotion", storageBudget: 0, minFreeDiskBytes: 10 * GB, freeDisk: 35 * GB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pack := makeTestTorrent(t, "org--promo-guard@rev1", []byte("promo-guard"))
			files := []manifest.FileEntry{
				{Path: "shard-1.bin", SizeBytes: 10 * GB},
				{Path: "shard-2.bin", SizeBytes: 10 * GB},
			}
			entry := catalog.Entry{
				Manifest: manifest.Manifest{
					SchemaVersion:  manifest.SchemaVersion,
					RepoID:         "org/promo-guard",
					RepoType:       "model",
					Revision:       "rev1",
					Tier:           0,
					TotalSizeBytes: 50 * GB, // Exceeds 25 GB headroom while sum of slices is 20 GB!
					InfoHashV1:     pack.InfoHashV1,
					InfoHashV2:     pack.InfoHashV2,
					Files:          files,
				},
				SeederCount:    1,
				HasTorrentBlob: true,
			}
			d, err := NewDaemon(Config{
				PeerID:           "promo-guard-" + tc.name,
				CatalogAPI:       "https://openface.local",
				DataDir:          t.TempDir(),
				StorageBudget:    tc.storageBudget,
				MinFreeDiskBytes: tc.minFreeDiskBytes,
				AllowUnverified:  true,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			d.diskFreeFn = func(string) (int64, error) { return tc.freeDisk, nil }
			d.httpClient = &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					rec := httptest.NewRecorder()
					if r.URL.Path == "/api/v1/torrents/"+pack.InfoHashV2+".torrent" {
						_, _ = rec.Write(pack.TorrentBytes)
						return rec.Result(), nil
					}
					rec.WriteHeader(http.StatusNotFound)
					return rec.Result(), nil
				}),
			}

			if !d.tryAdoptEntry(context.Background(), entry) {
				t.Fatal("expected Path B slice adoption to succeed in sliced mode")
			}
			rec := d.adopted[pack.InfoHashV2]
			if rec.Full {
				t.Fatalf("SECURITY: must stay in sliced mode when full promotion (50 GB) exceeds headroom; got Full=true used=%d", d.usedBytes)
			}
			if len(rec.Slices) != 2 || rec.SizeBytes != 20*GB || d.usedBytes != 20*GB {
				t.Fatalf("expected 2 slices (20 GB) in sliced mode, got rec=%+v used=%d", rec, d.usedBytes)
			}
		})
	}

	// 3. Negative (sz - existing.SizeBytes) clamp on promotion: d.usedBytes must never decrease.
	t.Run("negative_promotion_delta_clamped_to_zero", func(t *testing.T) {
		pack := makeTestTorrent(t, "org--promo-clamp@rev1", []byte("promo-clamp"))
		files := []manifest.FileEntry{
			{Path: "shard-1.bin", SizeBytes: 10 * GB},
			{Path: "shard-2.bin", SizeBytes: 10 * GB},
		}
		computed, _ := catalog.ComputeSlices(files)
		if len(computed) < 2 {
			t.Fatalf("expected >=2 slices, got %d", len(computed))
		}
		entry := catalog.Entry{
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         "org/promo-clamp",
				RepoType:       "model",
				Revision:       "rev1",
				Tier:           0,
				TotalSizeBytes: 15 * GB, // Smaller than existing.SizeBytes (18 GB)
				InfoHashV1:     pack.InfoHashV1,
				InfoHashV2:     pack.InfoHashV2,
				Files:          files,
			},
			SeederCount:    1,
			HasTorrentBlob: true,
		}
		d, err := NewDaemon(Config{
			PeerID:          "promo-clamp-node",
			CatalogAPI:      "https://openface.local",
			DataDir:         t.TempDir(),
			StorageBudget:   50 * GB,
			AllowUnverified: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		d.adopted[pack.InfoHashV2] = adoptedRepo{
			RepoID:     "org/promo-clamp",
			RepoType:   "model",
			InfoHashV2: pack.InfoHashV2,
			SizeBytes:  18 * GB,
			Full:       false,
			Slices:     []string{computed[0].SliceID},
		}
		d.usedBytes = 18 * GB
		d.httpClient = &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				if r.URL.Path == "/api/v1/torrents/"+pack.InfoHashV2+".torrent" {
					_, _ = rec.Write(pack.TorrentBytes)
					return rec.Result(), nil
				}
				rec.WriteHeader(http.StatusNotFound)
				return rec.Result(), nil
			}),
		}

		if !d.tryAdoptEntry(context.Background(), entry) {
			t.Fatal("expected promotion with clamped 0 delta to succeed")
		}
		rec, ok := d.adopted[pack.InfoHashV2]
		if !ok || !rec.Full {
			t.Fatalf("expected promoted full record in d.adopted, got ok=%v rec=%+v", ok, rec)
		}
		var sumRecBytes int64
		for _, r := range d.adopted {
			sumRecBytes += r.SizeBytes
		}
		if d.usedBytes != 18*GB || rec.SizeBytes != 18*GB || d.usedBytes != sumRecBytes {
			t.Fatalf("d.usedBytes drifted from sum(rec.SizeBytes) on promotion: used=%d rec=%d sum=%d",
				d.usedBytes, rec.SizeBytes, sumRecBytes)
		}

		// Evicting the promoted archive MUST return d.usedBytes to exact 0 (zero phantom budget leak).
		d.evictAdopted(pack.InfoHashV2, rec, 50, "org/rescue-target")
		if len(d.adopted) != 0 || d.usedBytes != 0 {
			t.Fatalf("phantom budget leak after evictAdopted: adopted=%d usedBytes=%d", len(d.adopted), d.usedBytes)
		}
	})
}
