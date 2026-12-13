package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func TestRepackAndVerifyCoSignRefusesTamperedBytes(t *testing.T) {
	dir := t.TempDir()
	weightPath := filepath.Join(dir, "model.safetensors")
	orig := []byte("verified-open-weights-payload")
	if err := os.WriteFile(weightPath, orig, 0o644); err != nil {
		t.Fatal(err)
	}

	packRes, err := torrentpack.PackDirectory(dir, torrentpack.PackOptions{
		Name: torrentpack.CanonicalSubsetName("org/test-cosign", "", "abcdef123456"),
	})
	if err != nil {
		t.Fatal(err)
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/test-cosign",
		RepoType:       "model",
		Revision:       "abcdef123456",
		TotalSizeBytes: packRes.TotalBytes,
		PieceLength:    packRes.PieceLength,
		InfoHashV1:     packRes.InfoHashV1,
		InfoHashV2:     packRes.InfoHashV2,
		MagnetURI:      packRes.MagnetURI,
		Files: []manifest.FileEntry{
			{
				Path:       packRes.Files[0].Path,
				SizeBytes:  packRes.Files[0].SizeBytes,
				SHA256:     packRes.Files[0].SHA256Hex,
				PiecesRoot: packRes.Files[0].PiecesRootHex,
			},
		},
		Security:  manifest.SecurityAudit{Status: "safe"},
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}

	_, priv, _ := ed25519.GenerateKey(rand.Reader)

	// 1. Intact directory passes verification and emits valid v2 attestation.
	repacked, err := repackManifestFromDir(dir, m)
	if err != nil {
		t.Fatalf("repackManifestFromDir intact: %v", err)
	}
	att, err := verifyAndCoSignManifest(m, repacked, "independent-lab-witness", priv)
	if err != nil {
		t.Fatalf("verifyAndCoSignManifest intact: %v", err)
	}
	digest, _ := m.CanonicalDigest()
	if att.SignatureV2Hex == "" || !manifest.VerifyAttestationWithDigest(att, digest) {
		t.Fatalf("generated co-sign attestation failed verification: %+v", att)
	}

	// 2. Flip 1 byte (same file length!) -> MUST refuse to sign!
	tampered := append([]byte(nil), orig...)
	tampered[0] ^= 0x01
	if err := os.WriteFile(weightPath, tampered, 0o644); err != nil {
		t.Fatal(err)
	}
	repackedBad, err := repackManifestFromDir(dir, m)
	if err != nil {
		t.Fatalf("repackManifestFromDir tampered: %v", err)
	}
	if _, err := verifyAndCoSignManifest(m, repackedBad, "independent-lab-witness", priv); err == nil {
		t.Fatal("expected verifyAndCoSignManifest to refuse signing 1-byte tampered directory")
	}

	// 3. Extra unattested file in local directory for full-repo manifest -> MUST fail!
	if err := os.WriteFile(weightPath, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "extra_backdoor.py"), []byte("print(1)"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := repackManifestFromDir(dir, m); err == nil {
		t.Fatal("expected repackManifestFromDir to reject extra unattested file for full-repo manifest")
	}
	_ = os.Remove(filepath.Join(dir, "extra_backdoor.py"))

	// 4. Forged Security.Status="safe" on a manifest with .py file -> MUST fail verifyAndCoSignManifest!
	mForgedSec := m
	mForgedSec.Security = manifest.SecurityAudit{Status: "caution_python_code", HasPythonCode: true}
	if _, err := verifyAndCoSignManifest(mForgedSec, repacked, "independent-lab-witness", priv); err == nil {
		t.Fatal("expected verifyAndCoSignManifest to reject mismatched SecurityAudit")
	}

	// 5. Forged TotalSizeBytes -> MUST fail!
	mBadTotal := m
	mBadTotal.TotalSizeBytes = packRes.TotalBytes + 123
	if _, err := verifyAndCoSignManifest(mBadTotal, repacked, "independent-lab-witness", priv); err == nil {
		t.Fatal("expected verifyAndCoSignManifest to reject mismatched TotalSizeBytes")
	}

	// 6. Invalid witness ID with control chars -> MUST fail!
	if _, err := verifyAndCoSignManifest(m, repacked, "bad\nwitness", priv); err == nil {
		t.Fatal("expected verifyAndCoSignManifest to reject newline in witnessID")
	}
}
