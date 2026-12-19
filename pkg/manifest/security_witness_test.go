package manifest

import (
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

func TestAuditSecurityPickleAndPythonDetection(t *testing.T) {
	safe := AuditSecurity([]FileEntry{
		{Path: "config.json", SizeBytes: 512},
		{Path: "model-00001-of-00002.safetensors", SizeBytes: 1000},
		{Path: "quant-Q4_K_M.gguf", SizeBytes: 2000},
	})
	if safe.Status != "safe" || safe.HasPickleFiles || safe.HasPythonCode {
		t.Fatalf("expected safe audit, got %+v", safe)
	}

	pyOnly := AuditSecurity([]FileEntry{
		{Path: "model.safetensors", SizeBytes: 1000},
		{Path: "modeling_custom.py", SizeBytes: 300},
		{Path: "configuration_custom.py", SizeBytes: 200},
	})
	if pyOnly.Status != "caution_python_code" || pyOnly.HasPickleFiles || !pyOnly.HasPythonCode || len(pyOnly.PythonFiles) != 2 {
		t.Fatalf("expected caution_python_code with 2 files, got %+v", pyOnly)
	}

	pickleOnly := AuditSecurity([]FileEntry{
		{Path: "pytorch_model.bin", SizeBytes: 1000},
		{Path: "weights.pth", SizeBytes: 500},
	})
	if pickleOnly.Status != "caution_pickle" || !pickleOnly.HasPickleFiles || pickleOnly.HasPythonCode || len(pickleOnly.PickleFiles) != 2 {
		t.Fatalf("expected caution_pickle with 2 files, got %+v", pickleOnly)
	}

	both := AuditSecurity([]FileEntry{
		{Path: "weights.pt", SizeBytes: 1000},
		{Path: "tokenization_custom.py", SizeBytes: 400},
	})
	if both.Status != "caution_pickle_and_code" || !both.HasPickleFiles || !both.HasPythonCode {
		t.Fatalf("expected caution_pickle_and_code, got %+v", both)
	}
}

func TestAuditSecurityTrailingWhitespaceDotsAndExtraExtensions(t *testing.T) {
	// Trailing whitespace, trailing dots, and interleaved trailing dot/space must never bypass detection.
	bypassCode := AuditSecurity([]FileEntry{
		{Path: "modeling_evil.py "},
		{Path: "modeling_evil.py."},
		{Path: "modeling_evil.py . \t"},
		{Path: "helper.pyw"},
		{Path: "native_ext.pyd"},
		{Path: "custom_ops.so"},
		{Path: "custom_ops.so. "},
	})
	if bypassCode.Status != "caution_python_code" || !bypassCode.HasPythonCode || bypassCode.HasPickleFiles || len(bypassCode.PythonFiles) != 7 {
		t.Fatalf("expected all 7 obfuscated/extended code files flagged, got %+v", bypassCode)
	}

	bypassPickle := AuditSecurity([]FileEntry{
		{Path: "pytorch_model.bin "},
		{Path: "weights.pt."},
		{Path: "state.dill"},
		{Path: "state.dill ."},
	})
	if bypassPickle.Status != "caution_pickle" || !bypassPickle.HasPickleFiles || bypassPickle.HasPythonCode || len(bypassPickle.PickleFiles) != 4 {
		t.Fatalf("expected all 4 obfuscated/dill pickle files flagged, got %+v", bypassPickle)
	}

	// MLX .npz weights remain safe (not falsely flagged as pickle or code).
	mlxSafe := AuditSecurity([]FileEntry{
		{Path: "config.json"},
		{Path: "weights.npz"},
	})
	if mlxSafe.Status != "safe" || mlxSafe.HasPickleFiles || mlxSafe.HasPythonCode {
		t.Fatalf("expected MLX .npz weights to remain safe, got %+v", mlxSafe)
	}
}

func TestWitnessPinningAndTamperRejection(t *testing.T) {
	trustedPub, trustedPriv, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	roguePub, roguePriv, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trustedSet := ParseTrustedWitnessKeys(hex.EncodeToString(trustedPub))

	m := Manifest{
		SchemaVersion:  SchemaVersion,
		RepoID:         "Qwen/Qwen3-0.6B-FP8",
		RepoType:       "model",
		Revision:       "deadbeef",
		TotalSizeBytes: 1024,
		InfoHashV2:     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Files: []FileEntry{
			{Path: "modeling_qwen.py", SizeBytes: 512, SHA256: "1111111111111111111111111111111111111111111111111111111111111111"},
		},
		// Simulate an older v0.2 manifest signed without HasPythonCode set.
		Security: SecurityAudit{
			Status:         "safe",
			HasPickleFiles: false,
		},
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}

	if err := m.Sign("official-witness", trustedPriv); err != nil {
		t.Fatal(err)
	}

	// Valid trusted witness must pass, and EffectiveSecurity must detect .py WITHOUT breaking the signature!
	wid, ok := m.VerifyTrustedWitness(trustedSet)
	if !ok || wid != "official-witness" {
		t.Fatalf("expected valid trusted witness, got wid=%q ok=%v", wid, ok)
	}
	eff := EffectiveSecurity(m)
	if !eff.HasPythonCode || len(eff.PythonFiles) != 1 {
		t.Fatalf("expected EffectiveSecurity to detect .py retroactively, got %+v", eff)
	}
	if _, stillOK := m.VerifyTrustedWitness(trustedSet); !stillOK {
		t.Fatal("EffectiveSecurity must not invalidate existing Ed25519 signature")
	}

	// Tampering with a file SHA-256 MUST fail verification.
	tampered := m
	tampered.Files = append([]FileEntry(nil), m.Files...)
	tampered.Files[0].SHA256 = "9999999999999999999999999999999999999999999999999999999999999999"
	if _, ok := tampered.VerifyTrustedWitness(trustedSet); ok {
		t.Fatal("tampered manifest must fail VerifyTrustedWitness")
	}
	if !tampered.HasInvalidAttestation() {
		t.Fatal("tampered manifest must report HasInvalidAttestation=true")
	}

	// Valid signature from an UNTRUSTED rogue key MUST fail trusted pinning.
	rogueManifest := m
	rogueManifest.Attestations = nil
	if err := rogueManifest.Sign("rogue-witness", roguePriv); err != nil {
		t.Fatal(err)
	}
	if rogueManifest.HasInvalidAttestation() {
		t.Fatal("rogue signature itself is mathematically valid for roguePub")
	}
	if _, ok := rogueManifest.VerifyTrustedWitness(trustedSet); ok {
		t.Fatalf("untrusted witness key %x must NOT pass trusted witness pinning", roguePub)
	}
}

func TestResolveTrustedWitnessKeys(t *testing.T) {
	t.Setenv("OPENFACE_TRUSTED_WITNESSES", "")

	keys, enforce := ResolveTrustedWitnessKeys("https://openface.co", "")
	if !enforce || len(keys) != len(DefaultTrustedWitnessKeys) {
		t.Fatalf("expected official openface.co to enforce %d default pins, got enforce=%v len=%d", len(DefaultTrustedWitnessKeys), enforce, len(keys))
	}

	keys, enforce = ResolveTrustedWitnessKeys("https://us.mirror.openface.co", "")
	if !enforce || len(keys) != len(DefaultTrustedWitnessKeys) {
		t.Fatalf("expected official mirror subdomain to enforce default pins")
	}

	keys, enforce = ResolveTrustedWitnessKeys("http://127.0.0.1:8080", "")
	if !enforce || len(keys) != len(DefaultTrustedWitnessKeys) {
		t.Fatalf("expected non-official/localhost gateway without explicit pins to fail closed with default pins, got enforce=%v len=%d", enforce, len(keys))
	}

	keys, enforce = ResolveTrustedWitnessKeys("http://openface-api:8080", "")
	if !enforce || len(keys) != len(DefaultTrustedWitnessKeys) {
		t.Fatalf("expected Docker Compose internal URL to enforce default pins, got enforce=%v len=%d", enforce, len(keys))
	}

	pub, _, _ := GenerateKeypair()
	keys, enforce = ResolveTrustedWitnessKeys("http://127.0.0.1:8080", hex.EncodeToString(pub))
	if !enforce || !keys[hex.EncodeToString(pub)] {
		t.Fatalf("expected explicit --trusted-witnesses override to enforce on custom gateway")
	}

	// Official EU Tor .onion mirror MUST automatically enforce OpenFace witness pins!
	keys, enforce = ResolveTrustedWitnessKeys("http://"+DefaultTorOnionHost, "")
	if !enforce || len(keys) != len(DefaultTrustedWitnessKeys) {
		t.Fatalf("expected official Tor .onion mirror to enforce %d default pins, got enforce=%v len=%d", len(DefaultTrustedWitnessKeys), enforce, len(keys))
	}

	// Independent fallback domains (.fi, .cx) and their mirror subdomains MUST be recognized as official gateways.
	for _, u := range []string{
		"https://openface.fi",
		"https://se.mirror.openface.fi",
		"https://nl.mirror.openface.fi",
		"https://openface.cx",
		"https://us.mirror.openface.cx",
	} {
		if !IsOfficialGatewayURL(u) {
			t.Fatalf("expected %s to be recognized as official OpenFace gateway", u)
		}
	}
	for _, bad := range []string{
		"https://evil-openface.fi",
		"https://openface.fi.evil.com",
		"https://evil-openface.cx",
	} {
		if IsOfficialGatewayURL(bad) {
			t.Fatalf("SECURITY: %s must NOT be treated as official OpenFace gateway", bad)
		}
	}

	// Strict key parser MUST reject malformed keys instead of silently ignoring them.
	if _, err := ParseTrustedWitnessKeysStrict("not-a-valid-key"); err == nil {
		t.Fatal("expected ParseTrustedWitnessKeysStrict to reject malformed key")
	}
	if _, err := ParseTrustedWitnessKeysStrict(hex.EncodeToString(pub) + ",badkey"); err == nil {
		t.Fatal("expected ParseTrustedWitnessKeysStrict to reject mixed valid/malformed keys")
	}
	strictKeys, err := ParseTrustedWitnessKeysStrict(hex.EncodeToString(pub))
	if err != nil || !strictKeys[hex.EncodeToString(pub)] {
		t.Fatalf("expected valid key to pass ParseTrustedWitnessKeysStrict, got err=%v", err)
	}
}

// L-1: A bogus earlier attestation under a trusted key must never shadow a later valid signature.
func TestVerifyTrustedWitnessNotShadowedByBogusEarlierAttestation(t *testing.T) {
	pub, priv, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	trusted := map[string]bool{pubHex: true}

	m := Manifest{
		SchemaVersion:  SchemaVersion,
		RepoID:         "Qwen/ShadowTest",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: 1024,
		InfoHashV2:     strings.Repeat("a", 64),
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	if err := m.Sign("official-witness", priv); err != nil {
		t.Fatal(err)
	}
	validAtt := m.Attestations[0]
	bogusAtt := Attestation{
		WitnessID:    "spoofed",
		PublicKeyHex: pubHex,
		SignatureHex: strings.Repeat("00", 64),
		SignedAt:     time.Now().UTC().Truncate(time.Second),
	}
	m.Attestations = []Attestation{bogusAtt, validAtt}
	if _, ok := m.VerifyTrustedWitness(trusted); !ok {
		t.Fatal("SECURITY: bogus earlier attestation under trusted key shadowed valid later attestation")
	}
}

func TestGHSA_SmallOrderAndNonCanonicalKeysRejected(t *testing.T) {
	// Exact PoC from GHSA-fcjf-85w2-g7qf: canonical identity point, non-canonical y = p+1,
	// plus all remaining E[8] torsion points with R=identity, S=0.
	badKeys := []string{
		"0100000000000000000000000000000000000000000000000000000000000000", // (0, 1) order 1
		"eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // y = p + 1 non-canonical
		"0100000000000000000000000000000000000000000000000000000000000080", // (0, 1) non-canonical sign
		"ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // (0, p-1) order 2
		"0000000000000000000000000000000000000000000000000000000000000000", // order 4
		"0000000000000000000000000000000000000000000000000000000000000080", // order 4
		"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a", // order 8
		"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac03fa", // order 8
		"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05", // order 8
		"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc85", // order 8
	}
	idSigHex := "01" + "0000000000000000000000000000000000000000000000000000000000000000" +
		"00000000000000000000000000000000000000000000000000000000000000"

	m := Manifest{
		SchemaVersion:  SchemaVersion,
		RepoID:         "Qwen/Qwen3-0.6B-FP8",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: 1024,
		InfoHashV2:     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	for i, k := range badKeys {
		if _, err := ParseTrustedWitnessKeysStrict(k); err == nil {
			t.Fatalf("ParseTrustedWitnessKeysStrict must reject small-order/non-canonical key %s", k)
		}
		m.Attestations = append(m.Attestations, Attestation{
			WitnessID:    "keyless-forger-" + string(rune('a'+i)),
			PublicKeyHex: k,
			SignatureHex: idSigHex,
			SignedAt:     time.Now().UTC(),
		})
	}
	if cnt := m.VerifiedWitnessCount(); cnt != 0 {
		t.Fatalf("SECURITY: small-order/non-canonical keys counted as %d verified witnesses (want 0)", cnt)
	}
	if !m.HasInvalidAttestation() {
		t.Fatal("SECURITY: HasInvalidAttestation must return true for small-order/non-canonical keys")
	}
}

func TestGHSA_WitnessV2BindsNameAndTimeAndV1SpoofResistantLabels(t *testing.T) {
	pub, priv, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	trusted := map[string]bool{pubHex: true}

	m := Manifest{
		SchemaVersion:  SchemaVersion,
		RepoID:         "Qwen/TestBinding",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: 512,
		InfoHashV2:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	if err := m.Sign("real-witness-node", priv); err != nil {
		t.Fatal(err)
	}
	if m.Attestations[0].SignatureV2Hex == "" {
		t.Fatal("expected Sign() to populate SignatureV2Hex")
	}
	if wid, ok := m.VerifyTrustedWitness(trusted); !ok || wid != "real-witness-node" {
		t.Fatalf("expected verified v2 witness label 'real-witness-node', got wid=%q ok=%v", wid, ok)
	}

	// 1. Renaming witness_id on a v2-signed manifest MUST fail verification!
	renamed := m
	renamed.Attestations = append([]Attestation(nil), m.Attestations...)
	renamed.Attestations[0].WitnessID = "spoofed-openai-witness"
	if !renamed.HasInvalidAttestation() {
		t.Fatal("SECURITY: renaming witness_id on v2 attestation must set HasInvalidAttestation=true")
	}
	if _, ok := renamed.VerifyTrustedWitness(trusted); ok {
		t.Fatal("SECURITY: renamed v2 attestation must fail VerifyTrustedWitness")
	}
	if cnt := renamed.VerifiedWitnessCount(); cnt != 0 {
		t.Fatalf("SECURITY: renamed v2 attestation must not count as verified, got %d", cnt)
	}

	// 2. Altering signed_at on a v2-signed manifest MUST fail verification!
	backdated := m
	backdated.Attestations = append([]Attestation(nil), m.Attestations...)
	backdated.Attestations[0].SignedAt = m.Attestations[0].SignedAt.Add(-24 * time.Hour)
	if !backdated.HasInvalidAttestation() {
		t.Fatal("SECURITY: altering signed_at on v2 attestation must set HasInvalidAttestation=true")
	}
	if _, ok := backdated.VerifyTrustedWitness(trusted); ok {
		t.Fatal("SECURITY: backdated v2 attestation must fail VerifyTrustedWitness")
	}

	// 3. Downgrading to legacy v1 (stripping SignatureV2Hex) & renaming witness_id:
	// legacy signature still verifies for backward compatibility, but VerifyTrustedWitness MUST NOT
	// display the forged witness_id!
	v1Downgraded := m
	v1Downgraded.Attestations = append([]Attestation(nil), m.Attestations...)
	v1Downgraded.Attestations[0].SignatureV2Hex = ""
	v1Downgraded.Attestations[0].WitnessID = "spoofed-label"
	wid, ok := v1Downgraded.VerifyTrustedWitness(trusted)
	if !ok {
		t.Fatal("expected legacy v1 signature to remain backward-compatible")
	}
	if wid == "spoofed-label" {
		t.Fatalf("SECURITY: legacy v1 attestation displayed untrusted spoofed label %q", wid)
	}
}

func TestPreparseTrustedKeysAndVerifyTrustedWitnessParsed(t *testing.T) {
	pub, priv, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pub2, priv2, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	// Include uppercase valid key, disabled key, invalid hex, and small-order key.
	smallOrderHex := "0100000000000000000000000000000000000000000000000000000000000000"
	trusted := map[string]bool{
		strings.ToUpper(hex.EncodeToString(pub)): true,
		hex.EncodeToString(pub2):                 false,
		"not-hex":                                true,
		smallOrderHex:                            true,
	}

	parsed := PreparseTrustedKeys(trusted)
	if len(parsed) != 1 {
		t.Fatalf("expected exactly 1 valid canonical trusted key, got %d", len(parsed))
	}
	var wantKey [32]byte
	copy(wantKey[:], pub)
	if parsed[wantKey] != hex.EncodeToString(pub) {
		t.Fatalf("expected normalized lowercase hex %s, got %q", hex.EncodeToString(pub), parsed[wantKey])
	}

	m := Manifest{
		SchemaVersion:  SchemaVersion,
		RepoID:         "org/preparse-test",
		RepoType:       "model",
		Revision:       "abc",
		TotalSizeBytes: 128,
		InfoHashV2:     strings.Repeat("c", 64),
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	if err := m.Sign("preparse-witness", priv); err != nil {
		t.Fatal(err)
	}
	wid, ok := m.VerifyTrustedWitnessParsed(parsed)
	if !ok || wid != "preparse-witness" {
		t.Fatalf("expected VerifyTrustedWitnessParsed match, got wid=%q ok=%v", wid, ok)
	}

	untrusted := Manifest{
		SchemaVersion:  SchemaVersion,
		RepoID:         "org/untrusted",
		RepoType:       "model",
		Revision:       "def",
		TotalSizeBytes: 128,
		InfoHashV2:     strings.Repeat("d", 64),
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	if err := untrusted.Sign("disabled-witness", priv2); err != nil {
		t.Fatal(err)
	}
	if _, ok := untrusted.VerifyTrustedWitnessParsed(parsed); ok {
		t.Fatal("disabled key must fail VerifyTrustedWitnessParsed")
	}
}

func TestAuditSecurityNewExtensionsNTFSADSAndEffectiveSecurityUnionNotes(t *testing.T) {
	// 1. New executable/native extensions (.dylib, .dll) and ML pickle/Keras extensions (.keras, .h5, .hdf5, .mar)
	//    plus NTFS ADS (::$DATA, :stream:$DATA) and trailing slash/backslash obfuscations MUST be detected!
	audit := AuditSecurity([]FileEntry{
		{Path: "model.keras"},
		{Path: "weights.h5"},
		{Path: "checkpoint.hdf5"},
		{Path: "archive.mar"},
		{Path: "evil.pkl::$DATA"},
		{Path: "tricky.pt:zone.identifier:$DATA"},
		{Path: "slash.bin/"},
		{Path: `backslash.pth\`},
		{Path: "native.dylib"},
		{Path: "ops.dll"},
		{Path: "hook.py::$DATA"},
		{Path: "lib.so/"},
		{Path: `plugin.dll\`},
		{Path: "safe.safetensors"},
	})
	if audit.Status != "caution_pickle_and_code" || !audit.HasPickleFiles || !audit.HasPythonCode {
		t.Fatalf("expected caution_pickle_and_code, got %+v", audit)
	}
	if len(audit.PickleFiles) != 8 {
		t.Fatalf("expected 8 flagged pickle/Keras/H5/MAR/ADS files, got %d: %v", len(audit.PickleFiles), audit.PickleFiles)
	}
	if len(audit.PythonFiles) != 5 {
		t.Fatalf("expected 5 flagged Python/dylib/dll/so/ADS files, got %d: %v", len(audit.PythonFiles), audit.PythonFiles)
	}

	// 2. EffectiveSecurity unions stored PickleFiles/PythonFiles with newly scanned files AND regenerates Notes on upgrade!
	oldManifest := Manifest{
		SchemaVersion: SchemaVersion,
		RepoID:        "org/upgrade-notes",
		Files: []FileEntry{
			{Path: "legacy.bin"},
			{Path: "new_model.keras"},
			{Path: "helper.dylib"},
		},
		Security: SecurityAudit{
			Status:         "caution_pickle",
			HasPickleFiles: true,
			PickleFiles:    []string{"historical.pkl"},
			Notes:          "Contains legacy PyTorch/pickle files (.bin/.pt/.pkl) which can execute arbitrary code when loaded.",
		},
	}
	eff := EffectiveSecurity(oldManifest)
	if eff.Status != "caution_pickle_and_code" {
		t.Fatalf("expected upgraded status caution_pickle_and_code, got %+v", eff)
	}
	if len(eff.PickleFiles) != 3 || eff.PickleFiles[0] != "historical.pkl" || eff.PickleFiles[1] != "legacy.bin" || eff.PickleFiles[2] != "new_model.keras" {
		t.Fatalf("expected unioned sorted PickleFiles, got %v", eff.PickleFiles)
	}
	if len(eff.PythonFiles) != 1 || eff.PythonFiles[0] != "helper.dylib" {
		t.Fatalf("expected PythonFiles=[helper.dylib], got %v", eff.PythonFiles)
	}
	if !strings.Contains(eff.Notes, "custom/native code") {
		t.Fatalf("expected Notes to be regenerated on status upgrade, got %q", eff.Notes)
	}

	// Safe -> caution_pickle upgrade must NOT keep stale "No pickle-based" safe notes!
	staleSafe := Manifest{
		SchemaVersion: SchemaVersion,
		RepoID:        "org/stale-safe",
		Files:         []FileEntry{{Path: "model.h5"}},
		Security: SecurityAudit{
			Status: "safe",
			Notes:  "No pickle-based executable weights or custom Python code detected.",
		},
	}
	effSafe := EffectiveSecurity(staleSafe)
	if effSafe.Status != "caution_pickle" || strings.Contains(effSafe.Notes, "No pickle-based") {
		t.Fatalf("expected safe->caution_pickle upgrade to replace stale safe Notes, got %+v", effSafe)
	}
}
