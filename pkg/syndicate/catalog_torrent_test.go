package syndicate

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func makeSignedCatalogEntry(t *testing.T, repoType, repoID, subset, revision string, tier int, upstreamStatus string, priv ed25519.PrivateKey) catalog.Entry {
	t.Helper()
	ih2 := strings.Repeat("a1", 32)
	ih1 := strings.Repeat("b2", 20)
	if repoType == "dataset" {
		ih2 = strings.Repeat("c3", 32)
		ih1 = strings.Repeat("d4", 20)
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       repoType,
		Revision:       revision,
		Subset:         subset,
		License:        "Apache-2.0",
		Tier:           tier,
		Summary:        "Verified archive for " + repoID,
		TotalSizeBytes: 12 * 1024 * 1024 * 1024,
		PieceLength:    4 << 20,
		InfoHashV1:     ih1,
		InfoHashV2:     ih2,
		Files: []manifest.FileEntry{
			{
				Path:       "model-Q4_K_M.gguf",
				SizeBytes:  12 * 1024 * 1024 * 1024,
				SHA256:     strings.Repeat("11", 32),
				PiecesRoot: strings.Repeat("22", 32),
				Format:     "gguf",
			},
		},
		CreatedAt: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC),
	}
	if priv != nil {
		if err := m.Sign("openface-witness-test", priv); err != nil {
			t.Fatalf("m.Sign: %v", err)
		}
	}
	return catalog.Entry{
		Manifest:        m,
		SeederCount:     12,
		Health:          catalog.HealthImmortal,
		VerifiedWitness: 1,
		VerifiedOrg:     true,
		HasTorrentBlob:  true,
		UpstreamStatus:  upstreamStatus,
		UpdatedAt:       time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC),
	}
}

func TestBuildAndVerifyCatalogTorrentBundleDeterministic(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	trusted := map[string]bool{pubHex: true}

	e1 := makeSignedCatalogEntry(t, "model", "Qwen/Qwen3-32B-GGUF", "", "rev001", 0, catalog.UpstreamAlive, priv)
	e2 := makeSignedCatalogEntry(t, "dataset", "HuggingFaceFW/fineweb-2", "eng_Latn", "rev002", 0, catalog.UpstreamDeleted, priv)
	pending := catalog.Entry{
		Manifest: manifest.Manifest{
			RepoID:   "org/pending-unverified",
			RepoType: "model",
		},
		HasTorrentBlob: false,
	}

	now := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	seq := now.Unix()

	b1, err := BuildCatalogTorrentBundle([]catalog.Entry{e1, pending, e2}, "https://openface.co", priv, seq, now)
	if err != nil {
		t.Fatalf("BuildCatalogTorrentBundle(1): %v", err)
	}
	// Reverse input order: must produce bit-for-bit identical CatalogGZ, TorrentBytes, and infohashes!
	b2, err := BuildCatalogTorrentBundle([]catalog.Entry{e2, e1, pending}, "https://openface.co", priv, seq, now)
	if err != nil {
		t.Fatalf("BuildCatalogTorrentBundle(2): %v", err)
	}

	if b1.EntryCount != 2 {
		t.Fatalf("expected 2 verified entries (excluding pending), got %d", b1.EntryCount)
	}
	if !bytes.Equal(b1.CatalogGZ, b2.CatalogGZ) {
		t.Fatal("expected deterministic bit-for-bit identical CatalogGZ regardless of input order")
	}
	if !bytes.Equal(b1.TorrentBytes, b2.TorrentBytes) {
		t.Fatal("expected deterministic bit-for-bit identical TorrentBytes")
	}
	if b1.InfoHashV1 != b2.InfoHashV1 || b1.InfoHashV2 != b2.InfoHashV2 {
		t.Fatalf("infohash mismatch across builds: %s/%s vs %s/%s", b1.InfoHashV1, b1.InfoHashV2, b2.InfoHashV1, b2.InfoHashV2)
	}
	if !strings.Contains(b1.MagnetURI, "xt=urn:btmh:1220"+b1.InfoHashV2) {
		t.Fatalf("magnet URI missing v2 infohash: %s", b1.MagnetURI)
	}

	gotV1, gotV2, err := torrentpack.VerifyTorrentInfoHashes(b1.TorrentBytes)
	if err != nil || gotV1 != b1.InfoHashV1 || gotV2 != b1.InfoHashV2 {
		t.Fatalf("VerifyTorrentInfoHashes mismatch: got=%s/%s want=%s/%s err=%v", gotV1, gotV2, b1.InfoHashV1, b1.InfoHashV2, err)
	}

	// Verify BEP-44 mutable DHT record with trusted witness set AND keyless ToBEP44Put compatibility!
	if b1.DHTRecord == nil {
		t.Fatal("expected non-nil DHTRecord when privKey is provided")
	}
	origNow := nostrNow
	nostrNow = func() time.Time { return now }
	defer func() { nostrNow = origNow }()

	payload, label, err := VerifyCatalogDHTRecord(b1.DHTRecord, trusted)
	if err != nil {
		t.Fatalf("VerifyCatalogDHTRecord failed: %v", err)
	}
	if payload.InfoHashV2 != b1.InfoHashV2 || payload.InfoHashV1 != b1.InfoHashV1 || payload.EntryCount != 2 || payload.SizeBytes != int64(len(b1.CatalogGZ)) {
		t.Fatalf("unexpected catalog DHT payload: %+v", payload)
	}
	if label == "" {
		t.Fatal("expected non-empty witness label")
	}
	// Prove keyless ToBEP44Put works directly for unprivileged mirror DHT refresh.
	if _, _, err := b1.DHTRecord.ToBEP44Put(); err != nil {
		t.Fatalf("expected catalog DHTRecord to be compatible with keyless ToBEP44Put, got err=%v", err)
	}

	// VerifyCatalogSnapshotGZ must return both verified entries with 0 rejected.
	entries, rejected, err := VerifyCatalogSnapshotGZ(b1.CatalogGZ, trusted)
	if err != nil {
		t.Fatalf("VerifyCatalogSnapshotGZ failed: %v", err)
	}
	if len(entries) != 2 || rejected != 0 {
		t.Fatalf("expected 2 verified / 0 rejected, got %d / %d", len(entries), rejected)
	}

	// Keyless build (privKey == nil) succeeds without DHTRecord and matches infohashes identically!
	bKeyless, err := BuildCatalogTorrentBundle([]catalog.Entry{e1, e2}, "https://openface.co", nil, 0, now)
	if err != nil {
		t.Fatalf("keyless BuildCatalogTorrentBundle failed: %v", err)
	}
	if bKeyless.DHTRecord != nil || bKeyless.InfoHashV2 != b1.InfoHashV2 {
		t.Fatalf("unexpected keyless bundle: dht=%v ih2=%s", bKeyless.DHTRecord, bKeyless.InfoHashV2)
	}
}

func TestBuildCatalogTorrentBundleStripsVolatileTelemetry(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(pub): true}
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	base := makeSignedCatalogEntry(t, "model", "Qwen/Qwen3-32B-GGUF", "", "rev001", 0, catalog.UpstreamAlive, priv)
	base.Subsets = []catalog.SubsetSummary{{Subset: "part1", SizeBytes: 100, SeederCount: 2, Health: catalog.HealthEndangered, HasTorrentBlob: true}}
	base.Variants = []catalog.VariantSummary{{RepoID: "Qwen/Qwen3-32B-GGUF", RepoType: "model", Format: "GGUF", SeederCount: 2, Health: catalog.HealthEndangered, UpstreamStatus: catalog.UpstreamAlive, UpstreamAhead: false}}
	base.Revisions = []catalog.ArchivedRevision{{Manifest: base.Manifest, HasTorrentBlob: true, VerifiedWitness: 1, SeederCount: 1}}

	mutated := base
	mutated.SeederCount = 99
	mutated.SyncingCount = 7
	mutated.TrackerSeeders = 250
	mutated.TrackerLeechers = 412
	mutated.TrackerScrapedAt = now.Add(5 * time.Minute)
	mutated.Health = catalog.HealthImmortal
	mutated.SliceHealth = &catalog.SliceHealth{TotalSlices: 4, CoveredSlices: 3, MinSliceSeeders: 1}
	mutated.UpstreamStatus = catalog.UpstreamModified
	mutated.UpstreamCheckedAt = now.Add(10 * time.Minute)
	mutated.UpstreamLatestRev = "abcdef0123456789abcdef0123456789abcdef01"
	mutated.UpstreamCommitSHA = "abcdef0123456789abcdef0123456789abcdef01"
	mutated.UpstreamAhead = true
	mutated.UpstreamFailStreak = 2
	mutated.UpstreamFirstFailAt = now
	mutated.UpstreamPendingKind = catalog.UpstreamDeleted
	mutated.Drift = &catalog.DriftSummary{Class: catalog.DriftDocsOnly, UpstreamCommitSHA: mutated.UpstreamCommitSHA}
	mutated.UpdatedAt = now.Add(20 * time.Minute)
	mutated.Subsets = []catalog.SubsetSummary{{Subset: "part1", SizeBytes: 100, SeederCount: 44, Health: catalog.HealthImmortal, HasTorrentBlob: true}}
	mutated.Variants = []catalog.VariantSummary{{RepoID: "Qwen/Qwen3-32B-GGUF", RepoType: "model", Format: "GGUF", SeederCount: 44, Health: catalog.HealthImmortal, UpstreamStatus: catalog.UpstreamModified, UpstreamAhead: true}}
	mutated.Revisions = []catalog.ArchivedRevision{{Manifest: base.Manifest, HasTorrentBlob: true, VerifiedWitness: 1, SeederCount: 19}}

	rescued := makeSignedCatalogEntry(t, "dataset", "HuggingFaceFW/rescued", "", "rev002", 0, catalog.UpstreamDeleted, priv)
	btNative := makeSignedCatalogEntry(t, "model", "mistralai/bt-only", "", "rev003", 0, catalog.UpstreamBitTorrentNative, priv)

	b1, err := BuildCatalogTorrentBundle([]catalog.Entry{base, rescued, btNative}, "https://openface.co", priv, now.Unix(), now)
	if err != nil {
		t.Fatalf("BuildCatalogTorrentBundle(base): %v", err)
	}
	b2, err := BuildCatalogTorrentBundle([]catalog.Entry{mutated, rescued, btNative}, "https://openface.co", priv, now.Unix(), now)
	if err != nil {
		t.Fatalf("BuildCatalogTorrentBundle(mutated): %v", err)
	}
	if !bytes.Equal(b1.CatalogGZ, b2.CatalogGZ) || b1.InfoHashV2 != b2.InfoHashV2 || b1.InfoHashV1 != b2.InfoHashV1 {
		t.Fatalf("Issue #47: volatile telemetry mutated snapshot (v2 %s != %s)", b1.InfoHashV2, b2.InfoHashV2)
	}

	decoded, rejected, err := VerifyCatalogSnapshotGZ(b2.CatalogGZ, trusted)
	if err != nil || rejected != 0 || len(decoded) != 3 {
		t.Fatalf("VerifyCatalogSnapshotGZ failed: len=%d rejected=%d err=%v", len(decoded), rejected, err)
	}
	byID := make(map[string]catalog.Entry, len(decoded))
	for _, e := range decoded {
		byID[e.Manifest.RepoID] = e
	}
	gotModel := byID["Qwen/Qwen3-32B-GGUF"]
	if gotModel.SeederCount != 0 || gotModel.TrackerSeeders != 0 || gotModel.SliceHealth != nil || gotModel.UpstreamAhead || gotModel.Drift != nil || gotModel.UpstreamStatus != "" || !gotModel.UpdatedAt.IsZero() {
		t.Fatalf("expected volatile fields stripped from snapshot entry, got %+v", gotModel)
	}
	if gotModel.Subsets[0].SeederCount != 0 || gotModel.Variants[0].SeederCount != 0 || gotModel.Revisions[0].SeederCount != 0 {
		t.Fatalf("expected nested volatile counts stripped: subsets=%+v variants=%+v revs=%+v", gotModel.Subsets, gotModel.Variants, gotModel.Revisions)
	}
	if byID["HuggingFaceFW/rescued"].UpstreamStatus != catalog.UpstreamDeleted {
		t.Fatalf("expected permanent RESCUED status preserved, got %q", byID["HuggingFaceFW/rescued"].UpstreamStatus)
	}
	if byID["mistralai/bt-only"].UpstreamStatus != catalog.UpstreamBitTorrentNative {
		t.Fatalf("expected permanent bittorrent_native status preserved, got %q", byID["mistralai/bt-only"].UpstreamStatus)
	}
}

func TestCatalogTorrentRejectsForgedWitnessAndDowngrade(t *testing.T) {
	pubGood, privGood, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, privRogue, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(pubGood): true}
	now := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)

	origNow := nostrNow
	nostrNow = func() time.Time { return now }
	defer func() { nostrNow = origNow }()

	good := makeSignedCatalogEntry(t, "model", "Qwen/Good", "", "rev1", 0, catalog.UpstreamAlive, privGood)
	rogue := makeSignedCatalogEntry(t, "model", "Evil/Rogue", "", "rev2", 0, catalog.UpstreamAlive, privRogue)

	// V1-only downgrade entry (strips SignatureV2Hex): MUST be rejected!
	v1Only := makeSignedCatalogEntry(t, "model", "Qwen/V1Only", "", "rev3", 0, catalog.UpstreamAlive, privGood)
	v1Only.Manifest.Attestations[0].SignatureV2Hex = ""

	// Tampered entry (modify InfoHashV2 after signing):
	tampered := makeSignedCatalogEntry(t, "model", "Qwen/Tampered", "", "rev4", 0, catalog.UpstreamAlive, privGood)
	tampered.Manifest.InfoHashV2 = strings.Repeat("ff", 32)

	// Pack raw JSONL manually (bypassing builder's HasInvalidAttestation filter) to test verifier directly.
	var jsonl bytes.Buffer
	for _, e := range []catalog.Entry{good, rogue, v1Only, tampered} {
		raw, err := marshalJSONNoEscape(e)
		if err != nil {
			t.Fatal(err)
		}
		jsonl.Write(raw)
		jsonl.WriteByte('\n')
	}
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(jsonl.Bytes())
	_ = gw.Close()

	got, rejected, err := VerifyCatalogSnapshotGZ(gzBuf.Bytes(), trusted)
	if err != nil {
		t.Fatalf("expected 1 valid entry to succeed while rejecting 3 bad entries, got err=%v", err)
	}
	if len(got) != 1 || got[0].Manifest.RepoID != "Qwen/Good" || rejected != 3 {
		t.Fatalf("expected 1 verified (Qwen/Good) and 3 rejected, got len=%d rejected=%d", len(got), rejected)
	}

	// All-forged snapshot MUST fail closed!
	var badJSONL bytes.Buffer
	rawRogue, _ := marshalJSONNoEscape(rogue)
	badJSONL.Write(rawRogue)
	badJSONL.WriteByte('\n')
	var badGZ bytes.Buffer
	gwBad := gzip.NewWriter(&badGZ)
	_, _ = gwBad.Write(badJSONL.Bytes())
	_ = gwBad.Close()

	if _, _, err := VerifyCatalogSnapshotGZ(badGZ.Bytes(), trusted); err == nil {
		t.Fatal("SECURITY: expected VerifyCatalogSnapshotGZ to fail closed when zero entries verify")
	}

	// Empty trusted witness set MUST fail closed!
	if _, _, err := VerifyCatalogSnapshotGZ(gzBuf.Bytes(), nil); err == nil {
		t.Fatal("SECURITY: expected VerifyCatalogSnapshotGZ to fail closed with empty trustedWitnesses")
	}

	// Forged DHT record signed by rogue key or wrong salt MUST fail!
	bRogue, err := BuildCatalogTorrentBundle([]catalog.Entry{rogue}, "", privRogue, now.Unix(), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := VerifyCatalogDHTRecord(bRogue.DHTRecord, trusted); err == nil {
		t.Fatal("SECURITY: VerifyCatalogDHTRecord accepted record signed by untrusted key")
	}
	bGood, err := BuildCatalogTorrentBundle([]catalog.Entry{good}, "", privGood, now.Unix(), now)
	if err != nil {
		t.Fatal(err)
	}
	wrongSalt := *bGood.DHTRecord
	wrongSalt.SaltHex = hex.EncodeToString([]byte("openface:wrong:salt"))
	if _, _, err := VerifyCatalogDHTRecord(&wrongSalt, trusted); err == nil {
		t.Fatal("SECURITY: VerifyCatalogDHTRecord accepted tampered salt")
	}
}

func TestCatalogSnapshotZipBombRejected(t *testing.T) {
	pub, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(pub): true}

	// Build a real 513 MiB whitespace-newline gzip bomb (newline every 1 MiB so every line
	// stays well under MaxCatalogLineBytes=32 MiB and genuinely exercises MaxCatalogUncompressedBytes=512 MiB).
	var bombBuf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&bombBuf, gzip.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	chunk := bytes.Repeat([]byte(" "), 1<<20) // 1 MiB chunk
	chunk[len(chunk)-1] = '\n'
	for i := 0; i < 513; i++ {
		if _, err := gw.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}

	if _, _, err := VerifyCatalogSnapshotGZ(bombBuf.Bytes(), trusted); !errors.Is(err, ErrCatalogSizeLimitExceeded) || !strings.Contains(err.Error(), "decompressed catalog exceeds") {
		t.Fatalf("SECURITY: expected ErrCatalogSizeLimitExceeded (decompressed cap) for 513 MiB zip bomb, got err=%v", err)
	}
}

func TestVerifyCatalogSnapshotRejectsMixedInvalidAttestationAndStripsBadDHTRecord(t *testing.T) {
	pubGood, privGood, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, privRogue, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(pubGood): true}

	// 1. Entry with 1 valid trusted v2 attestation + 1 tampered invalid attestation MUST be rejected!
	mixedBad := makeSignedCatalogEntry(t, "model", "Qwen/MixedBadAtt", "", "rev1", 0, catalog.UpstreamAlive, privGood)
	tamperedAtt := mixedBad.Manifest.Attestations[0]
	tamperedAtt.SignatureV2Hex = strings.Repeat("00", 64)
	mixedBad.Manifest.Attestations = append(mixedBad.Manifest.Attestations, tamperedAtt)

	// 2. Entry with valid trusted v2 attestation + ROGUE DHTRecord -> entry accepted, DHTRecord stripped to nil!
	rogueDHTEntry := makeSignedCatalogEntry(t, "model", "Qwen/RogueDHT", "", "rev2", 0, catalog.UpstreamAlive, privGood)
	rogueRec, err := dhtkeep.SignManifest(rogueDHTEntry.Manifest, privRogue, 10)
	if err != nil {
		t.Fatal(err)
	}
	rogueDHTEntry.DHTRecord = rogueRec

	// 3. Entry with valid trusted v2 attestation + MISMATCHED InfoHashV2 DHTRecord (signed by trusted key!) -> stripped to nil!
	mismatchDHTEntry := makeSignedCatalogEntry(t, "model", "Qwen/MismatchDHT", "", "rev3", 0, catalog.UpstreamAlive, privGood)
	mismatchManifest := mismatchDHTEntry.Manifest
	mismatchManifest.InfoHashV2 = strings.Repeat("ff", 32)
	mismatchRec, err := dhtkeep.SignManifest(mismatchManifest, privGood, 11)
	if err != nil {
		t.Fatal(err)
	}
	mismatchDHTEntry.DHTRecord = mismatchRec

	// 4. Entry with valid trusted v2 attestation + VALID matching DHTRecord -> preserved!
	validDHTEntry := makeSignedCatalogEntry(t, "model", "Qwen/ValidDHT", "", "rev4", 0, catalog.UpstreamAlive, privGood)
	validRec, err := dhtkeep.SignManifest(validDHTEntry.Manifest, privGood, 12)
	if err != nil {
		t.Fatal(err)
	}
	validDHTEntry.DHTRecord = validRec

	var jsonl bytes.Buffer
	for _, e := range []catalog.Entry{mixedBad, rogueDHTEntry, mismatchDHTEntry, validDHTEntry} {
		raw, err := marshalJSONNoEscape(e)
		if err != nil {
			t.Fatal(err)
		}
		jsonl.Write(raw)
		jsonl.WriteByte('\n')
	}
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(jsonl.Bytes())
	_ = gw.Close()

	got, rejected, err := VerifyCatalogSnapshotGZ(gzBuf.Bytes(), trusted)
	if err != nil {
		t.Fatalf("VerifyCatalogSnapshotGZ failed: %v", err)
	}
	if rejected != 1 || len(got) != 3 {
		t.Fatalf("expected 3 accepted and 1 rejected (mixedBad), got len=%d rejected=%d", len(got), rejected)
	}
	byID := make(map[string]catalog.Entry, len(got))
	for _, e := range got {
		byID[e.Manifest.RepoID] = e
	}
	if _, ok := byID["Qwen/MixedBadAtt"]; ok {
		t.Fatal("SECURITY: entry with tampered secondary attestation was not rejected")
	}
	if byID["Qwen/RogueDHT"].DHTRecord != nil {
		t.Fatal("SECURITY: untrusted rogue DHTRecord was not stripped")
	}
	if byID["Qwen/MismatchDHT"].DHTRecord != nil {
		t.Fatal("SECURITY: mismatched-infohash DHTRecord was not stripped")
	}
	if byID["Qwen/ValidDHT"].DHTRecord == nil {
		t.Fatal("expected valid trusted matching DHTRecord to be preserved")
	}
}

func TestIsOnionBaseURLEdgeCases(t *testing.T) {
	v3 := manifest.DefaultTorOnionHost
	for _, wantTrue := range []string{
		v3,
		strings.ToUpper(v3),
		v3 + ".",
		v3 + ":80",
		v3 + ".:80",
		v3 + "/path",
		v3 + ".:8080/api",
		"//" + v3 + "/path",
		"http://" + v3,
		"https://" + strings.ToUpper(v3) + ".:443/path",
	} {
		if !isOnionBaseURL(wantTrue) {
			t.Errorf("SECURITY: isOnionBaseURL(%q) = false, want true", wantTrue)
		}
	}
	for _, wantFalse := range []string{
		"",
		"   ",
		"https://openface.co",
		"openface.co:443",
		"https://openface.co/" + v3,
		"openface.co/" + v3,
		"https://" + v3 + ".evil.example",
	} {
		if isOnionBaseURL(wantFalse) {
			t.Errorf("isOnionBaseURL(%q) = true, want false", wantFalse)
		}
	}
}
