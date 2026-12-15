package catalog

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
)

// [P1-2] Strict Magnet URI parameter allowlist & urn:btih: enforcement.
func TestR7_MagnetStrictAllowlistAndV1Enforcement(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack := makeR6Pack(t, "org--magnet-strict@rev1", 'M')
	forgedV1 := strings.Repeat("e", 40)

	// 1. Disallowed/indexed/uppercase magnet params and invalid xl values MUST be rejected
	//    by BOTH magnetParamsAreSafe and magnetMatchesInfoHashV2 (and UpsertManifest).
	badParams := []string{
		"&xs=http://169.254.169.254/foo.torrent",
		"&x.pe=127.0.0.1:6379",
		"&ws.0=http://169.254.169.254/",
		"&as.0=https://127.0.0.1/ws/",
		"&tr.0=http://127.0.0.1:6379/announce",
		"&xt.1=urn:btih:" + pack.InfoHashV1,
		"&WS=http://127.0.0.1/ws/",
		"&TR=http://127.0.0.1:6379/",
		"&AS=https://127.0.0.1/ws/",
		"&XT=urn:btmh:1220" + pack.InfoHashV2,
		"&kt=openface",
		"&xl=",
		"&xl=not-digits",
		"&xl=-42",
		"&xl=123abc",
		"&dn=bad%0d%0aheader",
	}
	for _, suffix := range badParams {
		mag := "magnet:?xt=urn:btmh:1220" + pack.InfoHashV2 + suffix
		if magnetParamsAreSafe(mag) {
			t.Errorf("SECURITY: magnetParamsAreSafe accepted disallowed param %q", suffix)
		}
		if magnetMatchesInfoHashV2(mag, pack.InfoHashV2, pack.InfoHashV1) {
			t.Errorf("SECURITY: magnetMatchesInfoHashV2 accepted disallowed param %q", suffix)
		}
		// Unverified placeholder upsert
		if _, err := store.UpsertManifest(manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         "org/magnet-unverified",
			RepoType:       "model",
			Revision:       "rev1",
			TotalSizeBytes: pack.TotalBytes,
			PieceLength:    pack.PieceLength,
			InfoHashV2:     pack.InfoHashV2,
			MagnetURI:      mag,
		}, nil); err == nil {
			t.Errorf("SECURITY: unverified UpsertManifest accepted magnet param %q", suffix)
		}
		// Verified upsert
		if _, err := store.UpsertManifest(manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         "org/magnet-verified",
			RepoType:       "model",
			Revision:       "rev1",
			TotalSizeBytes: pack.TotalBytes,
			PieceLength:    pack.PieceLength,
			InfoHashV1:     pack.InfoHashV1,
			InfoHashV2:     pack.InfoHashV2,
			MagnetURI:      mag,
		}, pack.TorrentBytes); err == nil {
			t.Errorf("SECURITY: verified UpsertManifest accepted magnet param %q", suffix)
		}
	}

	// 2. Forged urn:btih: on a v2-only verified manifest (InfoHashV1 == "") MUST be rejected!
	forgedV1Mag := "magnet:?xt=urn:btmh:1220" + pack.InfoHashV2 + "&xt=urn:btih:" + forgedV1
	if magnetMatchesInfoHashV2(forgedV1Mag, pack.InfoHashV2, "") {
		t.Fatal("SECURITY: magnetMatchesInfoHashV2 accepted forged urn:btih on v2-only manifest")
	}
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/magnet-v2only",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     "",
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      forgedV1Mag,
	}, pack.TorrentBytes); err == nil {
		t.Fatal("SECURITY: UpsertManifest accepted forged urn:btih on v2-only manifest")
	}

	// 3. Valid hybrid magnet with lowercase xt, dn, numeric xl, safe tr, safe https ws & valid .onion as MUST pass.
	validMag := "magnet:?xt=urn:btmh:1220" + pack.InfoHashV2 +
		"&xt=urn:btih:" + pack.InfoHashV1 +
		"&dn=org--magnet-strict%40rev1" +
		"&xl=32" +
		"&tr=udp%3A%2F%2Ftracker.openface.co%3A6969%2Fannounce" +
		"&ws=https%3A%2F%2Fopenface.co%2Fws%2Fmodel%2Forg%2Fmagnet-strict%2Frev1%2F" +
		"&as=http%3A%2F%2Fkhhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion%2Fws%2F"
	if !magnetParamsAreSafe(validMag) {
		t.Fatalf("expected valid magnet to pass magnetParamsAreSafe: %s", validMag)
	}
	if !magnetMatchesInfoHashV2(validMag, pack.InfoHashV2, pack.InfoHashV1) {
		t.Fatalf("expected valid hybrid magnet to pass magnetMatchesInfoHashV2: %s", validMag)
	}
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/magnet-strict",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      validMag,
	}, pack.TorrentBytes); err != nil {
		t.Fatalf("expected valid magnet UpsertManifest to succeed, got %v", err)
	}
}

// [P1-3] normalizeDatasetFamilyName normalizes 1-segment datasets (squad, wikitext, glue)
// and populates Store.byFamilyKey and RelatedVariants without colliding with org-prefixed datasets.
func TestR7_SingleSegmentDatasetFamilyAndVariants(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"squad", "squad"},
		{"wikitext", "wikitext"},
		{"glue", "glue"},
		{"squad-hf", "squad"},
		{"wikitext-hf", "wikitext"},
		{"rajpurkar/squad", "rajpurkar/squad"},
		{"Salesforce/wikitext", "salesforce/wikitext"},
		{"", ""},
		{"///", ""},
	}
	for _, tc := range cases {
		if got := normalizeDatasetFamilyName(tc.in); got != tc.want {
			t.Errorf("normalizeDatasetFamilyName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, ds := range []struct {
		repoID string
		fill   byte
	}{
		{"squad", '1'},
		{"squad-hf", '2'},
		{"wikitext", '3'},
		{"wikitext-hf", '4'},
		{"rajpurkar/squad", '5'},
	} {
		pack := makeR6Pack(t, strings.ReplaceAll(ds.repoID, "/", "--")+"@rev1", ds.fill)
		if _, err := store.UpsertManifest(manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         ds.repoID,
			RepoType:       "dataset",
			Revision:       "rev1",
			TotalSizeBytes: pack.TotalBytes,
			PieceLength:    pack.PieceLength,
			InfoHashV1:     pack.InfoHashV1,
			InfoHashV2:     pack.InfoHashV2,
			MagnetURI:      pack.MagnetURI,
		}, pack.TorrentBytes); err != nil {
			t.Fatalf("UpsertManifest(%s): %v", ds.repoID, err)
		}
	}

	squadEntry, ok := store.Get("dataset", "squad")
	if !ok {
		t.Fatal("missing squad entry")
	}
	if fam := NormalizeModelFamily(squadEntry); fam != "squad" {
		t.Fatalf("NormalizeModelFamily(squad) = %q, want \"squad\"", fam)
	}
	wikiEntry, ok := store.Get("dataset", "wikitext")
	if !ok {
		t.Fatal("missing wikitext entry")
	}
	if fam := NormalizeModelFamily(wikiEntry); fam != "wikitext" {
		t.Fatalf("NormalizeModelFamily(wikitext) = %q, want \"wikitext\"", fam)
	}

	// Verify byFamilyKey is populated for 1-segment datasets.
	store.mu.RLock()
	squadIndexed := len(store.byFamilyKey[familyIndexKey("dataset", "squad")])
	wikiIndexed := len(store.byFamilyKey[familyIndexKey("dataset", "wikitext")])
	store.mu.RUnlock()
	if squadIndexed != 2 || wikiIndexed != 2 {
		t.Fatalf("expected 2 byFamilyKey entries each for squad and wikitext, got squad=%d wikitext=%d", squadIndexed, wikiIndexed)
	}

	// Verify RelatedVariants returns sibling 1-segment variant and does NOT cross-match rajpurkar/squad.
	squadVars := store.RelatedVariants("dataset", "squad")
	if len(squadVars) != 1 || squadVars[0].RepoID != "squad-hf" || squadVars[0].Family != "squad" {
		t.Fatalf("unexpected RelatedVariants(dataset, squad): %+v", squadVars)
	}
	wikiVars := store.RelatedVariants("dataset", "wikitext")
	if len(wikiVars) != 1 || wikiVars[0].RepoID != "wikitext-hf" || wikiVars[0].Family != "wikitext" {
		t.Fatalf("unexpected RelatedVariants(dataset, wikitext): %+v", wikiVars)
	}
}

// [P1-4] ImportSnapshotJSONLVerified marks truncated=true on oversized (>4 MiB) and malformed
// JSONL lines so partial/corrupted snapshots still import valid lines while NEVER deleting
// existing mirror entries when reconcileRemovals == true.
func TestR7_ImportSnapshotTruncatedOnOversizedAndMalformedLines(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(pub): true}

	mirrorStore, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Seed 10 verified entries so removing 1 entry would normally be within maxReconcileRemovals.
	var keepLines [][]byte
	for i := 0; i < 10; i++ {
		repoID := fmt.Sprintf("org/model-%02d", i)
		pack := makeR6Pack(t, fmt.Sprintf("org--model-%02d@rev1", i), byte('A'+i))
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
		if err := m.Sign("witness-1", priv); err != nil {
			t.Fatal(err)
		}
		ent, err := mirrorStore.UpsertManifest(m, pack.TorrentBytes)
		if err != nil {
			t.Fatal(err)
		}
		if i < 9 {
			raw, _ := json.Marshal(ent)
			keepLines = append(keepLines, raw)
		}
	}

	// 1. Snapshot missing org/model-09 PLUS an oversized (>4 MiB) line with reconcileRemovals=true:
	//    must still import the 9 valid lines AND MUST NOT delete org/model-09!
	var oversizedSnap bytes.Buffer
	for _, raw := range keepLines {
		oversizedSnap.Write(raw)
		oversizedSnap.WriteByte('\n')
	}
	oversizedSnap.WriteString(`{"manifest":{"repo_id":"org/oversized","summary":"`)
	oversizedSnap.Write(bytes.Repeat([]byte("Z"), maxSnapshotJSONLLineBytes+512))
	oversizedSnap.WriteString("\"}}\n")

	n, err := mirrorStore.ImportSnapshotJSONLVerified(oversizedSnap.Bytes(), trusted, true, true)
	if err != nil {
		t.Fatalf("ImportSnapshotJSONLVerified(oversized): %v", err)
	}
	if n != 9 {
		t.Fatalf("expected 9 valid entries imported despite oversized line, got %d", n)
	}
	if _, ok := mirrorStore.Get("model", "org/model-09"); !ok {
		t.Fatal("SECURITY: oversized JSONL line failed to suppress reconcileRemovals and deleted org/model-09")
	}

	// 2. Snapshot missing org/model-09 PLUS a malformed/truncated JSONL line with reconcileRemovals=true:
	//    must still import the 9 valid lines AND MUST NOT delete org/model-09!
	var malformedSnap bytes.Buffer
	for _, raw := range keepLines {
		malformedSnap.Write(raw)
		malformedSnap.WriteByte('\n')
	}
	malformedSnap.WriteString(`{"manifest":{"repo_id":"org/truncated-mid-line"`) // malformed JSON

	n, err = mirrorStore.ImportSnapshotJSONLVerified(malformedSnap.Bytes(), trusted, true, true)
	if err != nil {
		t.Fatalf("ImportSnapshotJSONLVerified(malformed): %v", err)
	}
	if n != 9 {
		t.Fatalf("expected 9 valid entries imported despite malformed line, got %d", n)
	}
	if _, ok := mirrorStore.Get("model", "org/model-09"); !ok {
		t.Fatal("SECURITY: malformed JSONL line failed to suppress reconcileRemovals and deleted org/model-09")
	}

	// 3. Control: clean, complete snapshot omitting org/model-09 with reconcileRemovals=true DOES remove it.
	var cleanSnap bytes.Buffer
	for _, raw := range keepLines {
		cleanSnap.Write(raw)
		cleanSnap.WriteByte('\n')
	}
	n, err = mirrorStore.ImportSnapshotJSONLVerified(cleanSnap.Bytes(), trusted, true, true)
	if err != nil || n != 9 {
		t.Fatalf("clean snapshot import failed: n=%d err=%v", n, err)
	}
	if _, ok := mirrorStore.Get("model", "org/model-09"); ok {
		t.Fatal("expected clean complete snapshot with reconcileRemovals=true to remove delisted org/model-09")
	}
}

// [P2-2] UpsertManifest witness-drop guard on torrent re-upload, pre-validation RepoType/SchemaVersion
// defaults (UpsertManifest & ImportSnapshotJSONLVerified), and preserving co-signatures signed over
// existing InfoHashV1 when omitted on nil-torrent re-publish.
func TestR7_UpsertManifestWitnessDropAndPreValidationDefaults(t *testing.T) {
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

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack := makeR6Pack(t, "Qwen--WitnessGuard@rev1", 'W')

	// (a) Pre-validation RepoType & SchemaVersion defaults in UpsertManifest:
	//     Manifest signed with RepoType="model" and SchemaVersion=manifest.SchemaVersion,
	//     then submitted with both omitted ("") -> must default BEFORE validateAndSanitizeManifest
	//     so the signature verifies and VerifiedWitness == 1!
	signed := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/WitnessGuard",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
	}
	if err := signed.Sign("witness-1", priv1); err != nil {
		t.Fatal(err)
	}
	omittedDefaults := signed
	omittedDefaults.RepoType = ""
	omittedDefaults.SchemaVersion = ""
	res, err := store.UpsertManifest(omittedDefaults, pack.TorrentBytes)
	if err != nil {
		t.Fatalf("UpsertManifest with omitted default RepoType/SchemaVersion failed: %v", err)
	}
	if res.VerifiedWitness != 1 || res.Manifest.RepoType != "model" || res.Manifest.SchemaVersion != manifest.SchemaVersion {
		t.Fatalf("expected defaults applied before attestation verification (verified=%d type=%q schema=%q)",
			res.VerifiedWitness, res.Manifest.RepoType, res.Manifest.SchemaVersion)
	}

	// (b) Witness-drop guard EVEN when re-uploading the public .torrent blob!
	//     Mutating a canonical field (Revision) with same InfoHashV2/InfoHashV1 and uploadedTorrent=true
	//     would drop VerifiedWitness from 1 to 0 -> MUST be rejected!
	tamperedWithBlob := signed
	tamperedWithBlob.Revision = "rev1-tampered"
	tamperedWithBlob.Attestations = nil
	if _, err := store.UpsertManifest(tamperedWithBlob, pack.TorrentBytes); err == nil {
		t.Fatal("SECURITY: re-uploading public .torrent blob with mutated canonical fields dropped VerifiedWitness from 1 to 0")
	}
	got, ok := store.Get("model", "Qwen/WitnessGuard")
	if !ok || got.VerifiedWitness != 1 || got.Manifest.Revision != "rev1" {
		t.Fatalf("stored witnessed entry mutated on rejected blob re-upload: %+v", got)
	}

	// (c) Co-signature signed over existingV1 submitted with torrentBytes==nil and InfoHashV1==""
	//     MUST NOT be dropped by pre-lock validation; must be re-verified against restored existingV1!
	cosignManifest := signed
	cosignManifest.Attestations = nil
	if err := cosignManifest.Sign("witness-2", priv2); err != nil {
		t.Fatal(err)
	}
	// Strip InfoHashV1 before submitting with nil torrentBytes; signature was computed over pack.InfoHashV1!
	cosignManifest.InfoHashV1 = ""
	resCosign, err := store.UpsertManifest(cosignManifest, nil)
	if err != nil {
		t.Fatalf("co-signature upsert omitting InfoHashV1 failed: %v", err)
	}
	if resCosign.VerifiedWitness != 2 || len(resCosign.Manifest.Attestations) != 2 {
		t.Fatalf("expected restored existingV1 to preserve witness-2 co-signature (got verified=%d atts=%d)",
			resCosign.VerifiedWitness, len(resCosign.Manifest.Attestations))
	}
	if resCosign.Manifest.InfoHashV1 != pack.InfoHashV1 {
		t.Fatalf("expected restored InfoHashV1=%q, got %q", pack.InfoHashV1, resCosign.Manifest.InfoHashV1)
	}

	// (d) ImportSnapshotJSONLVerified pre-validation RepoType & SchemaVersion defaults:
	//     JSONL entry omitting repo_type and schema_version on a manifest signed with defaults
	//     must import cleanly under enforceWitness=true!
	mirrorStore, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	snapEntry := Entry{
		Manifest:       omittedDefaults,
		HasTorrentBlob: true,
	}
	rawSnap, err := json.Marshal(snapEntry)
	if err != nil {
		t.Fatal(err)
	}
	imported, err := mirrorStore.ImportSnapshotJSONLVerified(append(rawSnap, '\n'), trusted, true, false)
	if err != nil || imported != 1 {
		t.Fatalf("ImportSnapshotJSONLVerified with omitted default RepoType/SchemaVersion failed: imported=%d err=%v", imported, err)
	}
	gotMirror, ok := mirrorStore.Get("model", "Qwen/WitnessGuard")
	if !ok || gotMirror.VerifiedWitness != 1 || gotMirror.Manifest.RepoType != "model" || gotMirror.Manifest.SchemaVersion != manifest.SchemaVersion {
		t.Fatalf("unexpected mirror entry after defaulted snapshot import: %+v", gotMirror)
	}
}

// [P2-3] ImportSnapshotJSONLVerified fast-path skips redundant Ed25519 work on identical
// attestations/digest and accurately merges co-signers using precomputed off-lock digest.
func TestR7_ImportSnapshotFastPathAndDigestAttestationMerge(t *testing.T) {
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

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack := makeR6Pack(t, "Qwen--FastPathSync@rev1", 'F')
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/FastPathSync",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
	}
	if err := m.Sign("witness-1", priv1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertManifest(m, pack.TorrentBytes); err != nil {
		t.Fatal(err)
	}

	// Verify cachedDigestReady was populated by UpsertManifest.
	store.mu.RLock()
	stored := store.entries[entrySubsetKey("model", "Qwen/FastPathSync", "")]
	if stored == nil || !stored.cachedDigestReady {
		store.mu.RUnlock()
		t.Fatal("expected UpsertManifest to populate cachedDigestReady")
	}
	wantDigest := stored.cachedDigest
	store.mu.RUnlock()

	// 1. Re-sync identical manifest & attestations -> hits O(1) fast path, keeps cachedDigest & VerifiedWitness==1.
	e1, _ := store.Get("model", "Qwen/FastPathSync")
	raw1, _ := json.Marshal(e1)
	if n, err := store.ImportSnapshotJSONLVerified(append(raw1, '\n'), trusted, true, false); err != nil || n != 1 {
		t.Fatalf("identical re-sync failed: n=%d err=%v", n, err)
	}
	store.mu.RLock()
	after1 := store.entries[entrySubsetKey("model", "Qwen/FastPathSync", "")]
	if !after1.cachedDigestReady || after1.cachedDigest != wantDigest || after1.VerifiedWitness != 1 {
		store.mu.RUnlock()
		t.Fatalf("unexpected state after fast-path sync: ready=%v verified=%d", after1.cachedDigestReady, after1.VerifiedWitness)
	}
	store.mu.RUnlock()

	// 2. Re-sync adding witness-2 co-signature -> merges cleanly using precomputed off-lock digest.
	e2 := *e1
	if err := e2.Manifest.Sign("witness-2", priv2); err != nil {
		t.Fatal(err)
	}
	raw2, _ := json.Marshal(e2)
	if n, err := store.ImportSnapshotJSONLVerified(append(raw2, '\n'), trusted, true, false); err != nil || n != 1 {
		t.Fatalf("co-signer sync failed: n=%d err=%v", n, err)
	}
	got2, _ := store.Get("model", "Qwen/FastPathSync")
	if got2.VerifiedWitness != 2 || got2.VerifiedWitness != got2.Manifest.VerifiedWitnessCount() {
		t.Fatalf("expected VerifiedWitness == 2 matching VerifiedWitnessCount(), got %d vs %d",
			got2.VerifiedWitness, got2.Manifest.VerifiedWitnessCount())
	}
}

// [P2-4] Zero-clone Store.HasRepo exact and allowDefaultSubset lookup semantics.
func TestR7_HasRepoZeroCloneAndDefaultSubset(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	packSub := makeR6Pack(t, "legacy--torrent@rev1", 'S')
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

	if store.HasRepo("dataset", "legacy/torrent", "", false) {
		t.Fatal("expected HasRepo(..., subset=\"\", allowDefaultSubset=false) == false for subset-only repo")
	}
	if !store.HasRepo("dataset", "legacy/torrent", "", true) {
		t.Fatal("expected HasRepo(..., subset=\"\", allowDefaultSubset=true) == true for subset-only repo")
	}
	if !store.HasRepo("dataset", "legacy/torrent", "part-001", false) {
		t.Fatal("expected HasRepo(..., subset=\"part-001\", false) == true")
	}
	if store.HasRepo("dataset", "legacy/torrent", "part-999", true) {
		t.Fatal("expected HasRepo(..., subset=\"part-999\", true) == false for missing explicit subset")
	}
	if store.HasRepo("model", "legacy/torrent", "", true) {
		t.Fatal("expected HasRepo with wrong repoType == false")
	}
}

// [P2-8] Unified WebSeed .onion validation in pkg/catalog.
func TestR7_WebSeedOnionValidationCatalog(t *testing.T) {
	badURLs := []string{
		"http://onion/ws/",
		"https://onion/ws/",
		"https://onion./ws/",
		"http://.onion/ws/",
		"https://.onion/ws/",
		"http://..onion/ws/",
		"https://..onion/ws/",
		"http://-bad.onion/ws/",
		"https://-bad.onion/ws/",
		"http://bad-.onion/ws/",
		"https://bad-.onion/ws/",
		"http://bad_host.onion/ws/",
		"https://bad_host.onion/ws/",
		"http://openface.co/ws/",
		"http://127.0.0.1/ws/",
		"https://169.254.169.254/latest/meta-data/",
	}
	for _, u := range badURLs {
		if isSafePublicWebSeedURL(u) {
			t.Errorf("SECURITY: catalog isSafePublicWebSeedURL(%q) must be false", u)
		}
	}

	goodURLs := []string{
		mirror.DefaultTorOnionURL + "/ws/",
		"http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/ws/model/gpt2/rev1/",
		"https://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/ws/",
		"https://openface.co/ws/model/gpt2/rev1/",
	}
	for _, u := range goodURLs {
		if !isSafePublicWebSeedURL(u) {
			t.Errorf("catalog isSafePublicWebSeedURL(%q) expected true", u)
		}
	}

	// Verify UpsertManifest accepts valid http://<v3>.onion WebSeed matching mirror.DefaultTorOnionURL
	// and rejects https://onion/ws/ and https://-bad.onion/ws/.
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack := makeR6Pack(t, "org--onion-ws@rev1", 'O')
	if _, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/onion-ws",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		WebSeeds:       []string{mirror.DefaultTorOnionURL + "/ws/"},
	}, pack.TorrentBytes); err != nil {
		t.Fatalf("expected valid Tor .onion http WebSeed to be accepted by UpsertManifest, got %v", err)
	}
	for _, bad := range []string{"https://onion/ws/", "https://-bad.onion/ws/", "https://bad_host.onion/ws/"} {
		if _, err := store.UpsertManifest(manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         "org/onion-bad",
			RepoType:       "model",
			Revision:       "rev1",
			TotalSizeBytes: pack.TotalBytes,
			PieceLength:    pack.PieceLength,
			InfoHashV1:     pack.InfoHashV1,
			InfoHashV2:     pack.InfoHashV2,
			WebSeeds:       []string{bad},
		}, pack.TorrentBytes); err == nil {
			t.Errorf("SECURITY: UpsertManifest accepted invalid .onion WebSeed %q", bad)
		}
	}
}

// [Auditor 1 P2-6 catalog part] SubmitArchiveJobFromSource rejects "." and control/Unicode-space runes.
func TestR7_SubmitArchiveJobRevisionHardening(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	badRevs := []string{
		".",
		" . ",
		"..",
		"a..b",
		"main\x00rev",
		"main\x01rev",
		"main\x1frev",
		"main\x7frev",
		"main\u0085rev", // C1 control NEL
		"main\u00a0rev", // Unicode NBSP
		"main\u2000rev", // Unicode en quad
		"main\r\nrev",
		"main rev",
	}
	for i, rev := range badRevs {
		if _, err := store.SubmitArchiveJobFromSource("model", fmt.Sprintf("org/revtest-%d", i), rev, "tester", "198.51.100.1"); err == nil {
			t.Errorf("SECURITY: SubmitArchiveJobFromSource accepted unsafe revision %q", rev)
		}
	}
	if _, err := store.SubmitArchiveJobFromSource("model", "org/revtest-ok", "v1.0-rc1", "tester", "198.51.100.2"); err != nil {
		t.Fatalf("expected valid revision v1.0-rc1 to succeed, got %v", err)
	}
}
