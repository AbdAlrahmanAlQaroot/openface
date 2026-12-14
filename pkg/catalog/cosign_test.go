package catalog

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/manifest"
)

func TestCoSignEntryStrictAppendOnly(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	pub1, priv1, _ := ed25519.GenerateKey(rand.Reader)
	pub2, priv2, _ := ed25519.GenerateKey(rand.Reader)
	_, privRogue, _ := ed25519.GenerateKey(rand.Reader)
	pub1Hex := hex.EncodeToString(pub1)
	pub2Hex := hex.EncodeToString(pub2)

	entry := makeVerifiedTestEntry(t, store, "model", "org/cosign-model", "", "aaaaaaaaaaaa", 0)
	origSummary := "Curated editorial summary"
	tier0 := 0
	entry, err = store.UpdateMetadata("model", "org/cosign-model", "", &tier0, &origSummary)
	if err != nil {
		t.Fatalf("UpdateMetadata: %v", err)
	}

	// Sign with witness 1 via Sign() and upsert initial attestation.
	m1 := entry.Manifest
	if err := m1.Sign("witness-primary", priv1); err != nil {
		t.Fatalf("Sign w1: %v", err)
	}
	tBytes, _ := store.ReadTorrentBytes(m1.InfoHashV2)
	entry, err = store.UpsertManifest(m1, tBytes)
	if err != nil {
		t.Fatalf("UpsertManifest w1: %v", err)
	}
	if entry.VerifiedWitness != 1 {
		t.Fatalf("expected 1 witness, got %d", entry.VerifiedWitness)
	}

	allowed := map[string]bool{pub1Hex: true, pub2Hex: true}

	// Build witness 2 v2 attestation.
	m2 := entry.Manifest
	m2.Attestations = nil
	if err := m2.Sign("witness-independent", priv2); err != nil {
		t.Fatalf("Sign w2: %v", err)
	}
	att2 := m2.Attestations[0]

	// 1. Rogue (unallowlisted) key MUST be rejected with ErrCoSignUnauthorized.
	mRogue := entry.Manifest
	mRogue.Attestations = nil
	_ = mRogue.Sign("rogue", privRogue)
	if _, _, err := store.CoSignEntry("model", "org/cosign-model", "", entry.Manifest.InfoHashV2, mRogue.Attestations[0], allowed); !errors.Is(err, ErrCoSignUnauthorized) {
		t.Fatalf("expected ErrCoSignUnauthorized for rogue key, got %v", err)
	}

	// 2. Small-order key MUST be rejected with ErrCoSignInvalid.
	smallAtt := att2
	smallAtt.PublicKeyHex = "01" + strings.Repeat("00", 31)
	if _, _, err := store.CoSignEntry("model", "org/cosign-model", "", entry.Manifest.InfoHashV2, smallAtt, allowed); !errors.Is(err, ErrCoSignInvalid) {
		t.Fatalf("expected ErrCoSignInvalid for small-order key, got %v", err)
	}

	// 3. v1-only attestation (missing signature_v2_hex) MUST be rejected.
	v1Only := att2
	v1Only.SignatureV2Hex = ""
	if _, _, err := store.CoSignEntry("model", "org/cosign-model", "", entry.Manifest.InfoHashV2, v1Only, allowed); !errors.Is(err, ErrCoSignInvalid) {
		t.Fatalf("expected ErrCoSignInvalid for v1-only co-sign, got %v", err)
	}

	// 4. Renamed witness_id (breaks v2 signature) MUST be rejected.
	renamed := att2
	renamed.WitnessID = "spoofed-witness-name"
	if _, _, err := store.CoSignEntry("model", "org/cosign-model", "", entry.Manifest.InfoHashV2, renamed, allowed); !errors.Is(err, ErrCoSignInvalid) {
		t.Fatalf("expected ErrCoSignInvalid for renamed witness_id, got %v", err)
	}

	// 5. Wrong infohash_v2 MUST be rejected.
	if _, _, err := store.CoSignEntry("model", "org/cosign-model", "", strings.Repeat("f", 64), att2, allowed); !errors.Is(err, ErrCoSignInvalid) {
		t.Fatalf("expected ErrCoSignInvalid for mismatched infohash_v2, got %v", err)
	}

	// 6. Valid independent v2 co-signature appends cleanly without mutating existing attestation or Summary!
	updated, added, err := store.CoSignEntry("model", "org/cosign-model", "", entry.Manifest.InfoHashV2, att2, allowed)
	if err != nil || !added {
		t.Fatalf("expected co-sign to succeed: added=%v err=%v", added, err)
	}
	if updated.VerifiedWitness != 2 || len(updated.Manifest.Attestations) != 2 {
		t.Fatalf("expected 2 verified witnesses, got count=%d atts=%d", updated.VerifiedWitness, len(updated.Manifest.Attestations))
	}
	if updated.Manifest.Summary != origSummary {
		t.Fatalf("Summary was unexpectedly modified: %q", updated.Manifest.Summary)
	}
	if updated.Manifest.Attestations[0].WitnessID != "witness-primary" || updated.Manifest.Attestations[1].WitnessID != "witness-independent" {
		t.Fatalf("unexpected attestations order/labels: %+v", updated.Manifest.Attestations)
	}

	// 7. Re-submitting same key with a new name/timestamp is an idempotent no-op (never overwrites existing v2 attestation).
	m2Again := entry.Manifest
	m2Again.Attestations = nil
	_ = m2Again.Sign("witness-independent-renamed", priv2)
	m2Again.Attestations[0].SignedAt = time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	// Re-sign validly with different name to prove existing v2 record is immutable!
	m2Valid := entry.Manifest
	m2Valid.Attestations = nil
	_ = m2Valid.Sign("witness-independent-v2-attempt", priv2)
	idemp, added2, err := store.CoSignEntry("model", "org/cosign-model", "", entry.Manifest.InfoHashV2, m2Valid.Attestations[0], allowed)
	if err != nil || added2 {
		t.Fatalf("expected idempotent duplicate no-op: added=%v err=%v", added2, err)
	}
	if idemp.Manifest.Attestations[1].WitnessID != "witness-independent" {
		t.Fatalf("existing v2 attestation was overwritten: %q", idemp.Manifest.Attestations[1].WitnessID)
	}

	// Suppress unused import check.
	_ = manifest.SchemaVersion
}

func TestCoSignEntryRollbackVersionGuardAndPersistFailureRearmsTimer(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	store.flushInterval = 25 * time.Millisecond

	pub1, priv1, _ := ed25519.GenerateKey(rand.Reader)
	pub2, priv2, _ := ed25519.GenerateKey(rand.Reader)
	allowed := map[string]bool{
		hex.EncodeToString(pub1): true,
		hex.EncodeToString(pub2): true,
	}

	entry := makeVerifiedTestEntry(t, store, "model", "org/rollback-model", "", "bbbbbbbbbbbb", 0)
	m1 := entry.Manifest
	if err := m1.Sign("w1", priv1); err != nil {
		t.Fatal(err)
	}
	tBytes, _ := store.ReadTorrentBytes(m1.InfoHashV2)
	entry, err = store.UpsertManifest(m1, tBytes)
	if err != nil {
		t.Fatal(err)
	}

	m2 := entry.Manifest
	m2.Attestations = nil
	if err := m2.Sign("w2", priv2); err != nil {
		t.Fatal(err)
	}
	att2 := m2.Attestations[0]

	// Force persistSnapshot failure by replacing catalog.json with a non-empty directory.
	statePath := store.statePath()
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(statePath+"/blocker", 0o755); err != nil {
		t.Fatal(err)
	}

	verBefore := store.CatalogVersion()
	if _, _, err := store.CoSignEntry("model", "org/rollback-model", "", entry.Manifest.InfoHashV2, att2, allowed); err == nil {
		t.Fatal("expected CoSignEntry to fail when catalog.json path is a directory")
	}

	// 1. Rollback must restore 1 witness AND bump CatalogVersion() AND re-arm flushTimer!
	afterFail, ok := store.Get("model", "org/rollback-model")
	if !ok || len(afterFail.Manifest.Attestations) != 1 || afterFail.VerifiedWitness != 1 {
		t.Fatalf("expected clean rollback to 1 attestation, got %+v", afterFail)
	}
	if verAfter := store.CatalogVersion(); verAfter <= verBefore {
		t.Fatalf("expected CatalogVersion to bump on CoSignEntry rollback: before=%d after=%d", verBefore, verAfter)
	}
	store.mu.Lock()
	timerArmed := store.flushTimer != nil
	dirty := store.dirty
	store.mu.Unlock()
	if !dirty || !timerArmed {
		t.Fatalf("expected persistSnapshot failure to re-arm flushTimer via markDirtyLocked: dirty=%v timerArmed=%v", dirty, timerArmed)
	}

	// 2. Remove the blocker directory and verify the re-armed flushTimer retries and persists catalog.json!
	if err := os.RemoveAll(statePath); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if fi, statErr := os.Stat(statePath); statErr == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if fi, statErr := os.Stat(statePath); statErr != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		t.Fatalf("expected re-armed flushTimer to persist catalog.json after transient failure cleared: statErr=%v", statErr)
	}

	// 3. CoSignEntry now succeeds cleanly and bumps attVersion monotonically.
	updated, added, err := store.CoSignEntry("model", "org/rollback-model", "", entry.Manifest.InfoHashV2, att2, allowed)
	if err != nil || !added || len(updated.Manifest.Attestations) != 2 {
		t.Fatalf("expected CoSignEntry to succeed after recovery, got added=%v len=%d err=%v", added, len(updated.Manifest.Attestations), err)
	}
}
