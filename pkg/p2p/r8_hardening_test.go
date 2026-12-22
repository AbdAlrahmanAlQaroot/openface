package p2p

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func TestIsSafePublicHostBlocksNonCanonicalIPv6AndOnion(t *testing.T) {
	blockedHosts := []string{
		"[::ffff:0169.0254.0169.0254]",
		"::ffff:0169.0254.0169.0254",
		"[::ffff:0127.0.0.1]",
		"[::ffff:0177.0.0.1]",
		"[::0169.0254.0169.0254]",
		"[::ffff:127.1]",
		"0xa9fea9fe",
		"0177.0.0.1",
		"127.1",
		"onion",
		"onion.",
		"khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion",
		"EXAMPLE.ONION.",
	}
	for _, h := range blockedHosts {
		if isSafePublicHost(h) {
			t.Errorf("SECURITY: isSafePublicHost(%q) = true, want false", h)
		}
	}

	blockedURLs := []string{
		"https://[::ffff:0169.0254.0169.0254]/ws/",
		"https://[::ffff:0127.0.0.1]/ws/",
		"https://[::0169.0254.0169.0254]/ws/",
		"https://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/ws/",
		"https://example.ONION./ws/",
		"https://onion/ws/",
	}
	for _, raw := range blockedURLs {
		if isSafePublicWebSeed(raw) {
			t.Errorf("SECURITY: isSafePublicWebSeed(%q) = true, want false", raw)
		}
	}

	blockedTrackers := []string{
		"https://[::ffff:0169.0254.0169.0254]/announce",
		"udp://[::ffff:0127.0.0.1]:6969/announce",
		"udp://tracker.onion:6969/announce",
		"https://tracker.onion/announce",
	}
	for _, raw := range blockedTrackers {
		if isSafePublicTracker(raw) {
			t.Errorf("SECURITY: isSafePublicTracker(%q) = true, want false", raw)
		}
	}

	mi := &metainfo.MetaInfo{
		UrlList: append(metainfo.UrlList{"https://openface.co/ws/model/org/repo/rev/"}, blockedURLs...),
	}
	sanitizeMetaInfo(mi)
	if len(mi.UrlList) != 1 || mi.UrlList[0] != "https://openface.co/ws/model/org/repo/rev/" {
		t.Fatalf("SECURITY: sanitizeMetaInfo failed to strip non-canonical IPv6 / .onion WebSeeds: %v", mi.UrlList)
	}

	// Legitimate public IPv4/IPv6 and hostnames remain allowed.
	for _, okHost := range []string{"93.184.216.34", "2606:4700:4700::1111", "openface.co", "huggingface.co"} {
		if !isSafePublicHost(okHost) {
			t.Errorf("isSafePublicHost(%q) = false, want true", okHost)
		}
	}
}

func TestSeedArchiveSliceAppliesPrioritiesSynchronouslyWhenInfoReady(t *testing.T) {
	fileA := bytes.Repeat([]byte("A"), 32*1024)
	fileB := bytes.Repeat([]byte("B"), 32*1024)
	fileC := bytes.Repeat([]byte("C"), 32*1024)

	res, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{RelPath: "data/000.parquet", Size: int64(len(fileA)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(fileA)), nil }},
		{RelPath: "data/001.parquet", Size: int64(len(fileB)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(fileB)), nil }},
		{RelPath: "data/002.parquet", Size: int64(len(fileC)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(fileC)), nil }},
	}, torrentpack.PackOptions{
		Name:        "org--sync-slice@rev1",
		PieceLength: 16 * 1024,
	})
	if err != nil {
		t.Fatalf("PackStream: %v", err)
	}

	dir := t.TempDir()
	// Stage ONLY data/000.parquet on disk so slice {000} verifies 100% complete.
	dataSubdir := filepath.Join(dir, res.Name, "data")
	if err := os.MkdirAll(dataSubdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataSubdir, "000.parquet"), fileA, 0o644); err != nil {
		t.Fatal(err)
	}

	tc := torrent.NewDefaultClientConfig()
	tc.DataDir = dir
	st := storage.NewFile(dir)
	tc.DefaultStorage = st
	tc.NoDHT = true
	tc.DisableTCP = true
	tc.DisableUTP = true
	tc.NoDefaultPortForwarding = true
	cl, err := torrent.NewClient(tc)
	if err != nil {
		_ = st.Close()
		t.Fatalf("torrent.NewClient: %v", err)
	}
	eng := &Engine{client: cl, dataDir: dir, defaultStorage: st, webSeedTracker: newWebSeedByteTracker()}
	defer eng.Close()

	// 1. Initial slice adoption {data/000.parquet}: priorities applied synchronously with zero sleep.
	tor, err := eng.SeedArchiveSlice(res.TorrentBytes, "", map[string]bool{"data/000.parquet": true})
	if err != nil {
		t.Fatalf("SeedArchiveSlice(initial): %v", err)
	}
	for _, f := range tor.Files() {
		rel := normalizeTorrentRelPath(tor.Name(), f.DisplayPath())
		wantPrio := torrent.PiecePriorityNone
		if rel == "data/000.parquet" {
			wantPrio = torrent.PiecePriorityNormal
		}
		if f.Priority() != wantPrio {
			t.Fatalf("initial SeedArchiveSlice did not apply priority synchronously for %s: got=%v want=%v", rel, f.Priority(), wantPrio)
		}
	}

	// Verify local pieces so slice {data/000.parquet} reaches Seeding == true.
	tor.VerifyData()
	prog := eng.Progress()
	if len(prog) != 1 {
		t.Fatalf("expected 1 progress entry, got %d", len(prog))
	}
	if prog[0].TargetBytes != int64(len(fileA)) || prog[0].BytesCompleted != int64(len(fileA)) || !prog[0].Seeding {
		t.Fatalf("expected completed slice {000} seeding immediately: %+v", prog[0])
	}

	inventory, truncated := eng.DashboardInventory(1)
	if truncated || len(inventory) != 1 || len(inventory[0].Files) != 1 ||
		inventory[0].Files[0].Path != "data/000.parquet" || inventory[0].Files[0].Completed != int64(len(fileA)) {
		t.Fatalf("dashboard must include only assigned files: %+v", inventory)
	}

	// 2. Expand slice to {data/000.parquet, data/001.parquet}: Progress() MUST reflect expanded
	//    TargetBytes and Seeding == false IMMEDIATELY upon SeedArchiveSlice return (zero async race!).
	if _, err := eng.SeedArchiveSlice(res.TorrentBytes, "", map[string]bool{
		"data/000.parquet": true,
		"data/001.parquet": true,
	}); err != nil {
		t.Fatalf("SeedArchiveSlice(expand): %v", err)
	}
	if limited, cut := eng.DashboardInventory(1); !cut || len(limited[0].Files) != 1 {
		t.Fatal("dashboard must flag a truncated inventory")
	}
	progExpanded := eng.Progress()
	wantExpandedTarget := int64(len(fileA) + len(fileB))
	if progExpanded[0].TargetBytes != wantExpandedTarget || progExpanded[0].Seeding {
		t.Fatalf("RACE: expanding slice did not synchronously update Progress(): got TargetBytes=%d Seeding=%v (want TargetBytes=%d Seeding=false)",
			progExpanded[0].TargetBytes, progExpanded[0].Seeding, wantExpandedTarget)
	}

	// 3. Narrow back to completed slice {data/000.parquet} -> Seeding == true immediately.
	if _, err := eng.SeedArchiveSlice(res.TorrentBytes, "", map[string]bool{"data/000.parquet": true}); err != nil {
		t.Fatalf("SeedArchiveSlice(narrow): %v", err)
	}
	progNarrowed := eng.Progress()
	if progNarrowed[0].TargetBytes != int64(len(fileA)) || !progNarrowed[0].Seeding {
		t.Fatalf("narrowing to completed slice did not synchronously update Progress(): %+v", progNarrowed[0])
	}

	// 4. Promote from completed slice to FULL archive (allowedPaths == nil): Progress() MUST
	//    reflect full TargetBytes and Seeding == false IMMEDIATELY upon return!
	if _, err := eng.SeedArchiveSlice(res.TorrentBytes, "", nil); err != nil {
		t.Fatalf("SeedArchiveSlice(promote full): %v", err)
	}
	progFull := eng.Progress()
	wantFullTarget := int64(len(fileA) + len(fileB) + len(fileC))
	if progFull[0].TargetBytes != wantFullTarget || progFull[0].Seeding {
		t.Fatalf("RACE: full promotion did not synchronously update Progress(): got TargetBytes=%d Seeding=%v (want TargetBytes=%d Seeding=false)",
			progFull[0].TargetBytes, progFull[0].Seeding, wantFullTarget)
	}
	// Verify webSeedTracker registered the torrent synchronously too.
	eng.webSeedTracker.mu.RLock()
	_, registered := eng.webSeedTracker.known[strings.ToLower(res.Name)]
	eng.webSeedTracker.mu.RUnlock()
	if !registered {
		t.Fatalf("expected webSeedTracker to register %q synchronously", res.Name)
	}
}
