package catalog

import (
	"testing"

	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
)

// [R8 Finding 1] Catalog host validation delegates to fastfetch and rejects non-canonical IPv6
// literals like [::ffff:0169.0254.0169.0254] and [::ffff:0127.0.0.1] as well as .onion in
// clearnet-only checks, while preserving valid public IPv6 and .onion WebSeeds.
func TestR8_CatalogRejectsNonCanonicalIPv6AndIPv4Hosts(t *testing.T) {
	badHosts := []string{
		"[::ffff:0169.0254.0169.0254]",
		"::ffff:0169.0254.0169.0254",
		"[::ffff:0127.0.0.1]",
		"::ffff:0127.0.0.1",
		"[::ffff:169.254.169.254]",
		"::ffff:169.254.169.254",
		"[::ffff:7f00:1]",
		"[::1]",
		"0177.0.0.1",
		"2130706433",
		"0xa9fea9fe",
		"127.1",
		"[openface.co]",
		"[1.1.1.1]",
		"khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion",
	}
	for _, h := range badHosts {
		if isSafePublicHost(h) {
			t.Errorf("SECURITY: catalog isSafePublicHost(%q) must be false", h)
		}
	}

	goodHosts := []string{
		"openface.co",
		"1.1.1.1",
		"2001:4860:4860::8888",
		"[2001:4860:4860::8888]",
	}
	for _, h := range goodHosts {
		if !isSafePublicHost(h) {
			t.Errorf("catalog isSafePublicHost(%q) expected true", h)
		}
	}

	badWebSeeds := []string{
		"https://[::ffff:0169.0254.0169.0254]/ws/",
		"https://[::ffff:0127.0.0.1]/ws/",
		"https://[::ffff:169.254.169.254]/ws/",
		"https://[::ffff:7f00:1]/ws/",
		"https://0xa9fea9fe/ws/",
		"https://127.1/ws/",
	}
	for _, u := range badWebSeeds {
		if isSafePublicWebSeedURL(u) {
			t.Errorf("SECURITY: catalog isSafePublicWebSeedURL(%q) must be false", u)
		}
	}

	badTrackers := []string{
		"udp://[::ffff:0169.0254.0169.0254]:6969/announce",
		"https://[::ffff:0169.0254.0169.0254]/announce",
		"udp://[::ffff:0127.0.0.1]:6969/announce",
		"https://[::ffff:0127.0.0.1]/announce",
		"https://[::ffff:7f00:1]/announce",
	}
	for _, tr := range badTrackers {
		if isSafePublicTrackerURL(tr) {
			t.Errorf("SECURITY: catalog isSafePublicTrackerURL(%q) must be false", tr)
		}
	}

	goodWebSeeds := []string{
		"https://[2001:4860:4860::8888]/ws/",
		"https://openface.co/ws/",
		mirror.DefaultTorOnionURL + "/ws/",
		"https://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/ws/",
	}
	for _, u := range goodWebSeeds {
		if !isSafePublicWebSeedURL(u) {
			t.Errorf("catalog isSafePublicWebSeedURL(%q) expected true", u)
		}
	}

	// Verify UpsertManifest rejects non-canonical IPv6 WebSeeds and trackers.
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack := makeR6Pack(t, "org--bad-v6@rev1", 'V')
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/bad-v6-ws",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		WebSeeds:       []string{"https://[::ffff:0169.0254.0169.0254]/ws/"},
	}, pack.TorrentBytes); err == nil {
		t.Fatal("SECURITY: UpsertManifest accepted non-canonical IPv6 WebSeed [::ffff:0169.0254.0169.0254]")
	}
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/bad-v6-tr",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		Trackers:       []string{"https://[::ffff:0127.0.0.1]/announce"},
	}, pack.TorrentBytes); err == nil {
		t.Fatal("SECURITY: UpsertManifest accepted non-canonical IPv6 tracker [::ffff:0127.0.0.1]")
	}
}

// [R8 Finding 5] Whitespace parity between Store.HasRepo, GetSubset, and GetSubsetWithSubsets.
func TestR8_HasRepoAndGetSubsetWithSubsetsWhitespaceParity(t *testing.T) {
	if got, want := entrySubsetKey(" dataset ", " /legacy/torrent/ ", " part-001 "), entrySubsetKey("dataset", "legacy/torrent", "part-001"); got != want {
		t.Fatalf("entrySubsetKey whitespace normalization mismatch: got %q, want %q", got, want)
	}
	if got, want := entrySubsetKey("   ", " Qwen/Qwen3-8B ", "   "), entrySubsetKey("model", "Qwen/Qwen3-8B", ""); got != want {
		t.Fatalf("entrySubsetKey blank repoType normalization mismatch: got %q, want %q", got, want)
	}

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	packSub := makeR6Pack(t, "legacy--torrent@rev1", 'W')
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "legacy/torrent",
		RepoType:       "dataset",
		Subset:         "part-001",
		Revision:       "rev1",
		TotalSizeBytes: packSub.TotalBytes,
		PieceLength:    packSub.PieceLength,
		InfoHashV1:     packSub.InfoHashV1,
		InfoHashV2:     packSub.InfoHashV2,
		MagnetURI:      packSub.MagnetURI,
	}, packSub.TorrentBytes); err != nil {
		t.Fatal(err)
	}
	packMain := makeR6Pack(t, "Qwen--Qwen3-8B@rev1", 'M')
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen3-8B",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: packMain.TotalBytes,
		PieceLength:    packMain.PieceLength,
		InfoHashV1:     packMain.InfoHashV1,
		InfoHashV2:     packMain.InfoHashV2,
		MagnetURI:      packMain.MagnetURI,
	}, packMain.TorrentBytes); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name          string
		repoType      string
		repoID        string
		subset        string
		fallbackFirst bool
		wantFound     bool
		wantSubset    string
	}{
		{"padded-subset-only-fallback-true", " dataset ", " legacy/torrent ", "   ", true, true, "part-001"},
		{"padded-subset-only-fallback-false", " dataset ", " legacy/torrent ", "   ", false, false, ""},
		{"padded-exact-subset", " DATASET ", " /legacy/torrent/ ", " part-001 ", false, true, "part-001"},
		{"padded-missing-subset", " dataset ", " legacy/torrent ", " part-999 ", true, false, ""},
		{"blank-repotype-defaults-model", "   ", " Qwen/Qwen3-8B ", "   ", false, true, ""},
		{"padded-model-exact", " model ", " /Qwen/Qwen3-8B/ ", "", false, true, ""},
		{"padded-wrong-repotype", " model ", " legacy/torrent ", "   ", true, false, ""},
	}
	for _, tc := range cases {
		has := store.HasRepo(tc.repoType, tc.repoID, tc.subset, tc.fallbackFirst)
		entry, _, got := store.GetSubsetWithSubsets(tc.repoType, tc.repoID, tc.subset, tc.fallbackFirst)
		if has != got {
			t.Errorf("%s: parity violation: HasRepo=%v != GetSubsetWithSubsets=%v", tc.name, has, got)
		}
		if has != tc.wantFound {
			t.Errorf("%s: found=%v, want %v", tc.name, has, tc.wantFound)
		}
		if tc.wantFound {
			if entry == nil || entry.Manifest.Subset != tc.wantSubset {
				t.Errorf("%s: unexpected entry=%v, want subset=%q", tc.name, entry, tc.wantSubset)
			}
		}
	}
}
