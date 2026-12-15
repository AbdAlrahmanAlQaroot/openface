package manifest

import (
	"testing"
	"time"
)

func TestManifestMultiWitnessSignAndTamperDetection(t *testing.T) {
	m := &Manifest{
		SchemaVersion:  SchemaVersion,
		RepoID:         "Qwen/Qwen2.5-7B-Instruct",
		RepoType:       "model",
		Revision:       "a09a35458c702b33eeacc393d103063234e8bc28",
		License:        "Apache-2.0",
		TotalSizeBytes: 15200000000,
		PieceLength:    8388608,
		InfoHashV1:     "0123456789abcdef0123456789abcdef01234567",
		InfoHashV2:     "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		MagnetURI:      "magnet:?xt=urn:btmh:12200123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Files: []FileEntry{
			{Path: "model.safetensors", SizeBytes: 15200000000, SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		},
		Security:  AuditSecurity([]FileEntry{{Path: "model.safetensors"}}),
		CreatedAt: time.Now().UTC(),
	}

	if m.Security.Status != "safe" || m.Security.HasPickleFiles {
		t.Fatalf("expected safe audit, got %+v", m.Security)
	}

	_, priv1, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, priv2, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}

	if err := m.Sign("witness-eu-1", priv1); err != nil {
		t.Fatal(err)
	}
	if err := m.Sign("witness-us-2", priv2); err != nil {
		t.Fatal(err)
	}
	// Duplicate signature from same witness key should not double-count.
	if err := m.Sign("witness-eu-1-dup", priv1); err != nil {
		t.Fatal(err)
	}

	if count := m.VerifiedWitnessCount(); count != 2 {
		t.Fatalf("expected 2 unique verified witnesses, got %d", count)
	}

	// Tampering with infohash must immediately invalidate all witness signatures.
	m.InfoHashV2 = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	if count := m.VerifiedWitnessCount(); count != 0 {
		t.Fatalf("expected 0 verified witnesses after tamper, got %d", count)
	}
}

func TestPickleSecurityAudit(t *testing.T) {
	audit := AuditSecurity([]FileEntry{
		{Path: "config.json"},
		{Path: "pytorch_model.bin"},
		{Path: "weights/adapter.pt"},
	})
	if audit.Status != "caution_pickle" || !audit.HasPickleFiles || len(audit.PickleFiles) != 2 {
		t.Fatalf("expected caution_pickle with 2 files, got %+v", audit)
	}
}

func TestPackingVersionAdditiveCanonicalDigest(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	base := Manifest{
		SchemaVersion:  SchemaVersion,
		RepoID:         "org/model",
		RepoType:       "model",
		Revision:       "abcdef1234567890abcdef1234567890abcdef12",
		TotalSizeBytes: 123,
		PieceLength:    262144,
		InfoHashV1:     "0123456789abcdef0123456789abcdef01234567",
		InfoHashV2:     "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		MagnetURI:      "magnet:?xt=urn:btmh:12200123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Files:          []FileEntry{{Path: "model.safetensors", SizeBytes: 123, SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
		Security:       SecurityAudit{Status: "safe"},
		CreatedAt:      now,
	}

	// Legacy manifest omits packing_version from JSON so existing Ed25519 signatures stay valid.
	dLegacy, err := base.CanonicalDigest()
	if err != nil {
		t.Fatal(err)
	}
	v11 := base
	v11.PackingVersion = "1.1"
	dV11, err := v11.CanonicalDigest()
	if err != nil {
		t.Fatal(err)
	}
	if dLegacy == dV11 {
		t.Fatal("expected packing_version='1.1' to bind into CanonicalDigest")
	}

	// Sign v1.1 manifest and confirm tampering with packing_version invalidates attestation.
	_, priv, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	if err := v11.Sign("w1", priv); err != nil {
		t.Fatal(err)
	}
	if v11.VerifiedWitnessCount() != 1 {
		t.Fatal("expected v1.1 signature to verify")
	}
	v11.PackingVersion = ""
	if v11.VerifiedWitnessCount() != 0 {
		t.Fatal("expected stripping packing_version to invalidate signature")
	}
}
