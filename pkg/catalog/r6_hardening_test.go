package catalog

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func makeR6Pack(t *testing.T, name string, payload byte) *torrentpack.PackResult {
	t.Helper()
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "model.safetensors",
			Size:    32,
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte{payload}, 32))), nil
			},
		},
	}, torrentpack.PackOptions{Name: name})
	if err != nil {
		t.Fatalf("PackStream(%s): %v", name, err)
	}
	return pack
}

// Finding 1: ImportSnapshotJSONLVerified hardening — v2->v1 downgrade rejection, co-signer
// preservation, invalid attestation rejection, newline-bomb & >4 MiB line resilience, negative
// counter clamping, uppercase UpstreamCommitSHA normalization, InfoHashV1 mismatch rejection,
// and concurrent off-lock reads.
func TestR6_ImportSnapshotJSONLHardening(t *testing.T) {
	pub1, priv1, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pub2, priv2, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{
		hex.EncodeToString(pub1): true,
		hex.EncodeToString(pub2): true,
	}

	pack := makeR6Pack(t, "Qwen--SnapHardened@rev1", 'H')
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/SnapHardened",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
	}
	if err := m.Sign("witness-primary", priv1); err != nil {
		t.Fatal(err)
	}
	if err := m.Sign("witness-cosigner", priv2); err != nil {
		t.Fatal(err)
	}

	mirror, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mirror.UpsertManifest(m, pack.TorrentBytes); err != nil {
		t.Fatalf("initial UpsertManifest: %v", err)
	}
	initEntry, ok := mirror.Get("model", "Qwen/SnapHardened")
	if !ok || initEntry.VerifiedWitness != 2 || initEntry.Manifest.Attestations[0].SignatureV2Hex == "" {
		t.Fatalf("expected 2 initial v2 witnesses, got %+v", initEntry)
	}

	// 1. Compromised upstream attempts to downgrade witness-primary from v2 to legacy v1
	//    (with spoofed WitnessID) AND strip witness-cosigner on same-hash sync.
	downgraded := *initEntry
	v1Att := initEntry.Manifest.Attestations[0]
	v1Att.SignatureV2Hex = ""
	v1Att.WitnessID = "SPOOFED-V1-WITNESS"
	downgraded.Manifest.Attestations = []manifest.Attestation{v1Att}
	downgraded.SeederCount = -7
	downgraded.SyncingCount = -3
	downgraded.TrackerSeeders = -9
	downgraded.TrackerLeechers = -5
	downgraded.UpstreamCommitSHA = "AABBCCDDEEFF00112233445566778899AABBCCDD"

	rawDowngraded, err := json.Marshal(downgraded)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mirror.ImportSnapshotJSONLVerified(append(rawDowngraded, '\n'), trusted, true, false); err != nil {
		t.Fatalf("ImportSnapshotJSONLVerified(downgraded): %v", err)
	}
	got, ok := mirror.Get("model", "Qwen/SnapHardened")
	if !ok {
		t.Fatal("missing entry after sync")
	}
	if got.VerifiedWitness != 2 || len(got.Manifest.Attestations) != 2 {
		t.Fatalf("SECURITY: upstream stripped co-signer! verified=%d len=%d", got.VerifiedWitness, len(got.Manifest.Attestations))
	}
	if got.Manifest.Attestations[0].WitnessID != "witness-primary" || got.Manifest.Attestations[0].SignatureV2Hex == "" {
		t.Fatalf("SECURITY: upstream downgraded v2 attestation to v1: %+v", got.Manifest.Attestations[0])
	}
	if got.SeederCount != 0 || got.SyncingCount != 0 || got.TrackerSeeders != 0 || got.TrackerLeechers != 0 {
		t.Fatalf("expected negative counters clamped to 0, got seeders=%d syncing=%d ts=%d tl=%d",
			got.SeederCount, got.SyncingCount, got.TrackerSeeders, got.TrackerLeechers)
	}
	wantSHA := "aabbccddeeff00112233445566778899aabbccdd"
	if got.UpstreamCommitSHA != wantSHA || !got.UpstreamAhead {
		t.Fatalf("expected lowercased UpstreamCommitSHA=%q ahead=true, got sha=%q ahead=%v", wantSHA, got.UpstreamCommitSHA, got.UpstreamAhead)
	}

	// 2. Same-hash InfoHashV1 mismatch & stripping MUST be rejected!
	mismatchEntry := *initEntry
	mismatchEntry.Manifest.Summary = "MUTATED-ON-MISMATCH"
	mismatchEntry.Manifest.InfoHashV1 = strings.Repeat("f", 40)
	// Re-sign mismatchEntry with trusted key to ensure InfoHashV1 consistency check itself blocks it.
	mismatchEntry.Manifest.Attestations = nil
	mismatchEntry.Manifest.MagnetURI = ""
	if err := mismatchEntry.Manifest.Sign("witness-primary", priv1); err != nil {
		t.Fatal(err)
	}
	rawMismatch, _ := json.Marshal(mismatchEntry)
	if n, err := mirror.ImportSnapshotJSONLVerified(append(rawMismatch, '\n'), trusted, true, false); err != nil || n != 0 {
		t.Fatalf("SECURITY: InfoHashV1 mismatch on same-hash sync should import 0, got n=%d err=%v", n, err)
	}
	if after, _ := mirror.Get("model", "Qwen/SnapHardened"); after.Manifest.InfoHashV1 != pack.InfoHashV1 || after.Manifest.Summary == "MUTATED-ON-MISMATCH" {
		t.Fatalf("SECURITY: InfoHashV1 mismatch overwrote stored entry: v1=%q summary=%q", after.Manifest.InfoHashV1, after.Manifest.Summary)
	}

	stripV1Entry := *initEntry
	stripV1Entry.Manifest.InfoHashV1 = ""
	stripV1Entry.Manifest.MagnetURI = ""
	stripV1Entry.Manifest.Attestations = nil
	if err := stripV1Entry.Manifest.Sign("witness-primary", priv1); err != nil {
		t.Fatal(err)
	}
	rawStripV1, _ := json.Marshal(stripV1Entry)
	if n, err := mirror.ImportSnapshotJSONLVerified(append(rawStripV1, '\n'), trusted, true, false); err != nil || n != 0 {
		t.Fatalf("SECURITY: stripping InfoHashV1 on same-hash sync should import 0, got n=%d err=%v", n, err)
	}

	// 3. Invalid/tampered attestation alongside a trusted witness MUST be rejected when enforceWitness=true.
	packBadAtt := makeR6Pack(t, "Qwen--TamperedAtt@rev1", 'T')
	mBadAtt := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/TamperedAtt",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: packBadAtt.TotalBytes,
		PieceLength:    packBadAtt.PieceLength,
		InfoHashV1:     packBadAtt.InfoHashV1,
		InfoHashV2:     packBadAtt.InfoHashV2,
		MagnetURI:      packBadAtt.MagnetURI,
	}
	if err := mBadAtt.Sign("witness-primary", priv1); err != nil {
		t.Fatal(err)
	}
	mBadAtt.Attestations = append(mBadAtt.Attestations, manifest.Attestation{
		WitnessID:    "small-order-fake",
		PublicKeyHex: "01" + strings.Repeat("00", 31),
		SignatureHex: "01" + strings.Repeat("00", 63),
	})
	rawBadAtt, _ := json.Marshal(Entry{Manifest: mBadAtt, HasTorrentBlob: true})
	if n, err := mirror.ImportSnapshotJSONLVerified(append(rawBadAtt, '\n'), trusted, true, false); err != nil || n != 0 {
		t.Fatalf("SECURITY: entry with invalid attestation should be rejected under enforceWitness, got n=%d err=%v", n, err)
	}
	if _, exists := mirror.Get("model", "Qwen/TamperedAtt"); exists {
		t.Fatal("SECURITY: entry with invalid attestation was imported")
	}

	// 4. Newline-bomb + >4 MiB oversized line resilience (streaming bufio.NewReader, zero OOM).
	packBomb := makeR6Pack(t, "Qwen--AfterBomb@rev1", 'B')
	mBomb := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/AfterBomb",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: packBomb.TotalBytes,
		PieceLength:    packBomb.PieceLength,
		InfoHashV1:     packBomb.InfoHashV1,
		InfoHashV2:     packBomb.InfoHashV2,
		MagnetURI:      packBomb.MagnetURI,
	}
	if err := mBomb.Sign("witness-primary", priv1); err != nil {
		t.Fatal(err)
	}
	rawBombEntry, _ := json.Marshal(Entry{Manifest: mBomb, HasTorrentBlob: true})

	var snapBuf bytes.Buffer
	snapBuf.Write(bytes.Repeat([]byte("\n"), 250_000)) // 250k blank lines
	snapBuf.WriteString(`{"manifest":{"repo_id":"Qwen/Oversized","summary":"`)
	snapBuf.Write(bytes.Repeat([]byte("X"), maxSnapshotJSONLLineBytes+1024)) // > 4 MiB line
	snapBuf.WriteString("\"}}\n")
	snapBuf.Write(rawBombEntry)
	snapBuf.WriteByte('\n')

	// Exercise concurrent reads while ImportSnapshotJSONLVerified parses off-lock.
	var wg sync.WaitGroup
	stopRead := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stopRead:
				return
			default:
				_, _ = mirror.Get("model", "Qwen/SnapHardened")
			}
		}
	}()
	imported, err := mirror.ImportSnapshotJSONLVerified(snapBuf.Bytes(), trusted, true, false)
	close(stopRead)
	wg.Wait()
	if err != nil {
		t.Fatalf("newline-bomb + oversized-line snapshot failed: %v", err)
	}
	if imported != 1 {
		t.Fatalf("expected 1 valid entry imported after newline bomb and oversized line, got %d", imported)
	}
	if _, ok := mirror.Get("model", "Qwen/AfterBomb"); !ok {
		t.Fatal("expected Qwen/AfterBomb to be imported cleanly after oversized line")
	}
}

// Finding 2: UpsertManifest InfoHashV1 validation, stripping rejection, unverified injection
// rejection, and witness-count drop to zero rejection.
func TestR6_UpsertManifestInfoHashV1AndWitnessDowngrade(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}

	pack := makeR6Pack(t, "Qwen--V1Guards@rev1", 'V')

	// 1. Invalid (non-40-hex) InfoHashV1 rejected by validateAndSanitizeManifest.
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/V1Guards",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     "not-a-valid-v1-hash",
		InfoHashV2:     pack.InfoHashV2,
	}, pack.TorrentBytes); err == nil {
		t.Fatal("SECURITY: invalid InfoHashV1 must be rejected")
	}

	// Initial valid witnessed hybrid upload (with uppercase InfoHashV1 normalized to lowercase).
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/V1Guards",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
	}
	if err := m.Sign("witness-1", priv); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertManifest(m, pack.TorrentBytes); err != nil {
		t.Fatalf("initial UpsertManifest: %v", err)
	}

	// 2. Re-uploading the hybrid .torrent with InfoHashV1 stripped ("") MUST be rejected!
	stripV1 := m
	stripV1.InfoHashV1 = ""
	stripV1.MagnetURI = ""
	stripV1.Attestations = nil
	if _, err := store.UpsertManifest(stripV1, pack.TorrentBytes); err == nil {
		t.Fatal("SECURITY: stripping InfoHashV1 from existing verified hybrid archive must be rejected")
	}

	// 3. Re-publishing a witnessed entry WITHOUT .torrent bytes with mutated canonical fields
	//    causing VerifiedWitness to drop from 1 to 0 MUST be rejected!
	mutated := m
	mutated.Revision = "rev1-tampered"
	mutated.Attestations = nil
	if _, err := store.UpsertManifest(mutated, nil); err == nil {
		t.Fatal("SECURITY: overwriting witnessed archive without .torrent dropping VerifiedWitness to 0 must be rejected")
	}
	if got, _ := store.Get("model", "Qwen/V1Guards"); got.VerifiedWitness != 1 || got.Manifest.Revision != "rev1" {
		t.Fatalf("stored entry was mutated on rejected overwrite: %+v", got)
	}

	// 4. Existing verified entry with InfoHashV1 == "" MUST reject attaching an unverified InfoHashV1
	//    without uploading the matching .torrent blob!
	packV2Only := makeR6Pack(t, "Qwen--V2OnlyBase@rev1", '2')
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/V2OnlyBase",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: packV2Only.TotalBytes,
		PieceLength:    packV2Only.PieceLength,
		InfoHashV1:     "",
		InfoHashV2:     packV2Only.InfoHashV2,
	}, packV2Only.TorrentBytes); err != nil {
		t.Fatalf("seed v2-only base entry: %v", err)
	}
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/V2OnlyBase",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: packV2Only.TotalBytes,
		PieceLength:    packV2Only.PieceLength,
		InfoHashV1:     strings.Repeat("a", 40),
		InfoHashV2:     packV2Only.InfoHashV2,
	}, nil); err == nil {
		t.Fatal("SECURITY: attaching unverified InfoHashV1 without uploading .torrent blob must be rejected")
	}
}

// Finding 3 (catalog layer): 1-segment HF repos (gpt2, bert-base-uncased, squad, wikitext)
// accepted in UpsertManifest & SubmitArchiveJobFromSource while invalid repo IDs remain rejected.
func TestR6_SingleSegmentHFReposCatalog(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		repoType string
		repoID   string
		fill     byte
	}{
		{"model", "gpt2", 'g'},
		{"model", "bert-base-uncased", 'b'},
		{"dataset", "squad", 's'},
		{"dataset", "wikitext", 'w'},
	} {
		pack := makeR6Pack(t, tc.repoID+"@rev1", tc.fill)
		entry, err := store.UpsertManifest(manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         tc.repoID,
			RepoType:       tc.repoType,
			Revision:       "rev1",
			TotalSizeBytes: pack.TotalBytes,
			PieceLength:    pack.PieceLength,
			InfoHashV1:     pack.InfoHashV1,
			InfoHashV2:     pack.InfoHashV2,
			MagnetURI:      pack.MagnetURI,
		}, pack.TorrentBytes)
		if err != nil {
			t.Fatalf("UpsertManifest(%s/%s) failed: %v", tc.repoType, tc.repoID, err)
		}
		if entry.Manifest.RepoID != tc.repoID {
			t.Fatalf("expected RepoID=%q, got %q", tc.repoID, entry.Manifest.RepoID)
		}
		if got, ok := store.Get(tc.repoType, tc.repoID); !ok || !got.HasTorrentBlob {
			t.Fatalf("store.Get(%s, %s) failed", tc.repoType, tc.repoID)
		}
	}

	if _, err := store.SubmitArchiveJobFromSource("model", "roberta-base", "main", "tester", "198.51.100.1"); err != nil {
		t.Fatalf("SubmitArchiveJobFromSource(1-segment) failed: %v", err)
	}
	for _, bad := range []string{"", ".", "..", "a..b", "org/sub/extra", "bad repo", "bad$repo"} {
		if _, err := store.SubmitArchiveJobFromSource("model", bad, "main", "tester", "198.51.100.2"); err == nil {
			t.Errorf("SubmitArchiveJobFromSource(%q) should fail", bad)
		}
	}
}

// Finding 5 (catalog layer): SSRF / Tracker & WebSeed hygiene in Manifest.MagnetURI,
// Manifest.Trackers, and FileEntry.Path (NUL & leading '/').
func TestR6_ManifestMagnetTrackerAndPathSSRFHygiene(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack := makeR6Pack(t, "org--ssrf@rev1", 'S')
	base := func() manifest.Manifest {
		return manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         "org/ssrf",
			RepoType:       "model",
			Revision:       "rev1",
			TotalSizeBytes: pack.TotalBytes,
			PieceLength:    pack.PieceLength,
			InfoHashV1:     pack.InfoHashV1,
			InfoHashV2:     pack.InfoHashV2,
		}
	}

	badMagnets := []string{
		"magnet:?xt=urn:btmh:1220" + pack.InfoHashV2 + "&ws=http://169.254.169.254/latest/meta-data/",
		"magnet:?xt=urn:btmh:1220" + pack.InfoHashV2 + "&as=https://127.0.0.1/ws/",
		"magnet:?xt=urn:btmh:1220" + pack.InfoHashV2 + "&tr=http://127.0.0.1:6379/",
		"magnet:?xt=urn:btmh:1220" + pack.InfoHashV2 + "&tr=udp://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion:6969/announce",
		"magnet:?xt=urn:btmh:1220" + pack.InfoHashV2 + "&dn=bad\r\nheader",
		"magnet:?xt=urn:btmh:1220" + pack.InfoHashV2 + "&dn=" + strings.Repeat("a", maxMagnetURIBytes+10),
	}
	for _, mag := range badMagnets {
		m := base()
		m.MagnetURI = mag
		if _, err := store.UpsertManifest(m, pack.TorrentBytes); err == nil {
			t.Errorf("SECURITY: expected UpsertManifest to reject unsafe MagnetURI %q", mag[:min(len(mag), 100)])
		}
	}

	badTrackers := []string{
		"http://127.0.0.1:6379/",
		"https://169.254.169.254/announce",
		"http://tracker.openface.co/announce",
		"udp://10.0.0.1:6969/announce",
		"udp://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion:6969/announce",
	}
	for _, tr := range badTrackers {
		m := base()
		m.Trackers = []string{tr}
		if _, err := store.UpsertManifest(m, pack.TorrentBytes); err == nil {
			t.Errorf("SECURITY: expected UpsertManifest to reject unsafe Tracker %q", tr)
		}
	}

	for _, badFile := range []string{"/etc/passwd", "weights\x00.safetensors"} {
		m := base()
		m.Files = []manifest.FileEntry{{Path: badFile, SizeBytes: 16}}
		if _, err := store.UpsertManifest(m, pack.TorrentBytes); err == nil {
			t.Errorf("SECURITY: expected UpsertManifest to reject unsafe file path %q", badFile)
		}
	}
}

// Finding 8 (catalog layer): Bounded ?org= parsing under massive comma-flood inputs.
func TestR6_OrgFilterUnboundedCommaResilience(t *testing.T) {
	commaFlood := strings.Repeat(",", 200_000) + "Qwen,Meta"
	got := parseOrgAllowlist(commaFlood)
	if len(got) != 0 {
		t.Fatalf("expected comma flood to stop scanning before trailing orgs past 4KiB/segment cap, got %v", got)
	}

	manyValid := make([]string, 0, MaxOrgFilterEntries+20)
	for i := 0; i < MaxOrgFilterEntries+20; i++ {
		manyValid = append(manyValid, "org-"+strings.Repeat("a", 3)+string(rune('a'+(i%26)))+string(rune('0'+(i/26))))
	}
	parsed := parseOrgAllowlist(strings.Join(manyValid, ","))
	if len(parsed) != MaxOrgFilterEntries {
		t.Fatalf("expected %d capped orgs, got %d", MaxOrgFilterEntries, len(parsed))
	}
}
