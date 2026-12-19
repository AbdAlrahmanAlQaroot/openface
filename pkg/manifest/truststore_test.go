package manifest

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestTrustStoreCRUDValidationAndPermissions(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("OPENFACE_HOME", homeDir)
	t.Setenv("OPENFACE_TRUSTED_WITNESSES", "")

	wantPath := filepath.Join(homeDir, "witnesses.json")
	if got := DefaultTrustStorePath(); got != wantPath {
		t.Fatalf("DefaultTrustStorePath() = %q, want %q", got, wantPath)
	}

	// Missing file returns empty slice, nil error.
	entries, err := LoadUserWitnesses(wantPath)
	if err != nil {
		t.Fatalf("LoadUserWitnesses(missing) err = %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 entries for missing store, got %d", len(entries))
	}

	pub1, priv1, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pub2, _, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	hex1 := hex.EncodeToString(pub1)
	hex2 := hex.EncodeToString(pub2)

	// Reject malformed, short, and small-order Ed25519 keys.
	badKeys := []string{
		"",
		"not-hex",
		"abcd",
		"01" + strings.Repeat("00", 31), // small-order identity point
		strings.Repeat("00", 32),        // small-order point
		"ec" + strings.Repeat("ff", 31), // non-canonical y >= p
	}
	for _, bk := range badKeys {
		if _, err := AddUserWitness(wantPath, bk, "bad"); err == nil {
			t.Fatalf("SECURITY: AddUserWitness accepted invalid/small-order key %q", bk)
		}
	}

	// Reject adding an already built-in key.
	if _, err := AddUserWitness(wantPath, DefaultTrustedWitnessKeys[0], "dup-builtin"); err == nil {
		t.Fatal("expected AddUserWitness to refuse adding a built-in witness key")
	}

	// Add user witness with control chars in label -> sanitized, 0600 file in 0700 dir.
	storePath := filepath.Join(homeDir, "nested", "witnesses.json")
	added1, err := AddUserWitness(storePath, strings.ToUpper(hex1), "  Lab\r\n\x00\tWitness   #1  ")
	if err != nil {
		t.Fatalf("AddUserWitness #1 failed: %v", err)
	}
	if added1.PublicKeyHex != hex1 || added1.Label != "Lab Witness #1" || added1.BuiltIn || added1.AddedAt.IsZero() {
		t.Fatalf("unexpected added entry: %+v", added1)
	}
	if runtime.GOOS != "windows" {
		dfi, err := os.Stat(filepath.Dir(storePath))
		if err != nil {
			t.Fatal(err)
		}
		if dfi.Mode().Perm() != 0o700 {
			t.Fatalf("expected dir mode 0700, got %04o", dfi.Mode().Perm())
		}
		ffi, err := os.Stat(storePath)
		if err != nil {
			t.Fatal(err)
		}
		if ffi.Mode().Perm() != 0o600 {
			t.Fatalf("expected file mode 0600, got %04o", ffi.Mode().Perm())
		}
	}

	// Add second witness and check ListEffectiveWitnesses.
	added2, err := AddUserWitness(storePath, hex2, "community-eu")
	if err != nil {
		t.Fatalf("AddUserWitness #2 failed: %v", err)
	}
	if added2.Label != "community-eu" {
		t.Fatalf("unexpected label: %q", added2.Label)
	}

	effective, err := ListEffectiveWitnesses(storePath)
	if err != nil {
		t.Fatalf("ListEffectiveWitnesses failed: %v", err)
	}
	if len(effective) != len(DefaultTrustedWitnessKeys)+2 {
		t.Fatalf("expected %d effective witnesses, got %d", len(DefaultTrustedWitnessKeys)+2, len(effective))
	}
	for i := 0; i < len(DefaultTrustedWitnessKeys); i++ {
		if !effective[i].BuiltIn {
			t.Fatalf("expected built-in witness at index %d", i)
		}
	}
	if effective[len(effective)-2].BuiltIn || effective[len(effective)-1].BuiltIn {
		t.Fatalf("expected user witnesses to have BuiltIn=false")
	}

	// Built-in witness removal MUST be refused by full hex, 12-char prefix, AND label.
	for _, sel := range []string{
		DefaultTrustedWitnessKeys[0],
		DefaultTrustedWitnessKeys[0][:12],
		DefaultTrustedWitnessNames[DefaultTrustedWitnessKeys[0]],
	} {
		if removed, err := RemoveUserWitness(storePath, sel); err == nil || removed {
			t.Fatalf("SECURITY: RemoveUserWitness(%q) must refuse removing built-in witness (removed=%v err=%v)", sel, removed, err)
		}
	}

	// Remove witness 1 by 12-char prefix.
	removed, err := RemoveUserWitness(storePath, hex1[:12])
	if err != nil || !removed {
		t.Fatalf("RemoveUserWitness(prefix) failed: removed=%v err=%v", removed, err)
	}
	// Removing again returns false, nil.
	removed, err = RemoveUserWitness(storePath, hex1)
	if err != nil || removed {
		t.Fatalf("expected second removal to return false,nil; got removed=%v err=%v", removed, err)
	}
	// Remove witness 2 by exact label.
	removed, err = RemoveUserWitness(storePath, "community-eu")
	if err != nil || !removed {
		t.Fatalf("RemoveUserWitness(label) failed: removed=%v err=%v", removed, err)
	}
	remaining, err := LoadUserWitnesses(storePath)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("expected 0 remaining user witnesses, got len=%d err=%v", len(remaining), err)
	}

	// Verify ResolveTrustedWitnessKeys merges DefaultTrustStorePath() when unset,
	// and preserves explicit override when flagOrEnvCSV or env var is set.
	if _, err := AddUserWitness(wantPath, hex1, "my-lab-witness"); err != nil {
		t.Fatalf("AddUserWitness(default path) failed: %v", err)
	}
	merged, enforce := ResolveTrustedWitnessKeys("https://openface.co", "")
	if !enforce || !merged[hex1] || len(merged) != len(DefaultTrustedWitnessKeys)+1 {
		t.Fatalf("expected ResolveTrustedWitnessKeys to merge user witness: enforce=%v len=%d hasUser=%v", enforce, len(merged), merged[hex1])
	}

	// Explicit override must NOT merge user store or built-in keys.
	override, enforce := ResolveTrustedWitnessKeys("https://openface.co", hex2)
	if !enforce || len(override) != 1 || !override[hex2] || override[hex1] {
		t.Fatalf("expected explicit override to contain only hex2, got %+v", override)
	}

	// DisplayWitnessLabel should resolve user-added label for v1 and empty-ID v2 attestations,
	// while preserving cryptographically signed v2 WitnessID.
	m := Manifest{
		SchemaVersion:  SchemaVersion,
		RepoID:         "org/model",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: 128,
		InfoHashV2:     strings.Repeat("a", 64),
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	if err := m.Sign("signed-v2-id", priv1); err != nil {
		t.Fatal(err)
	}
	if got := DisplayWitnessLabel(m.Attestations[0]); got != "signed-v2-id" {
		t.Fatalf("expected v2 WitnessID to take precedence, got %q", got)
	}
	attNoID := m.Attestations[0]
	attNoID.WitnessID = ""
	if got := DisplayWitnessLabel(attNoID); got != "my-lab-witness" {
		t.Fatalf("expected v2 attestation with empty WitnessID to resolve user label, got %q", got)
	}
	attV1 := m.Attestations[0]
	attV1.SignatureV2Hex = ""
	attV1.WitnessID = "spoofed-v1-name"
	if got := DisplayWitnessLabel(attV1); got != "my-lab-witness" {
		t.Fatalf("expected v1 attestation from user-pinned key to resolve local user label, got %q", got)
	}
}

func TestTrustStoreSecurityRejectsSymlinksOversizeAndCorruptJSON(t *testing.T) {
	dir := t.TempDir()
	pub, _, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	// 1. Corrupt JSON must return a clear error.
	corruptPath := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadUserWitnesses(corruptPath); err == nil {
		t.Fatal("expected corrupt JSON trust store to fail")
	}

	// 2. Corrupt/small-order key inside valid JSON must be rejected.
	badKeyPath := filepath.Join(dir, "badkey.json")
	badJSON := `{"version":1,"witnesses":[{"public_key_hex":"0100000000000000000000000000000000000000000000000000000000000000","label":"evil"}]}`
	if err := os.WriteFile(badKeyPath, []byte(badJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadUserWitnesses(badKeyPath); err == nil {
		t.Fatal("SECURITY: expected small-order key inside witnesses.json to fail closed")
	}

	// 3. Oversized (> 256 KiB) file must be rejected.
	bigPath := filepath.Join(dir, "big.json")
	if err := os.WriteFile(bigPath, bytes.Repeat([]byte(" "), int(MaxTrustStoreBytes)+16), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadUserWitnesses(bigPath); err == nil {
		t.Fatal("SECURITY: expected oversized >256KiB witnesses.json to fail")
	}

	// 4. Symlinks MUST be refused on both read and write.
	if runtime.GOOS != "windows" {
		realPath := filepath.Join(dir, "real.json")
		if _, err := AddUserWitness(realPath, pubHex, "real"); err != nil {
			t.Fatalf("seed real trust store: %v", err)
		}
		symFile := filepath.Join(dir, "sym.json")
		if err := os.Symlink(realPath, symFile); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadUserWitnesses(symFile); err == nil {
			t.Fatal("SECURITY: LoadUserWitnesses must refuse symlink file")
		}
		if _, err := AddUserWitness(symFile, pubHex, "via-symlink"); err == nil {
			t.Fatal("SECURITY: AddUserWitness must refuse symlink target file")
		}
		if _, err := RemoveUserWitness(symFile, pubHex); err == nil {
			t.Fatal("SECURITY: RemoveUserWitness must refuse symlink target file")
		}

		realSub := filepath.Join(dir, "real-dir")
		if err := os.MkdirAll(realSub, 0o700); err != nil {
			t.Fatal(err)
		}
		symDir := filepath.Join(dir, "sym-dir")
		if err := os.Symlink(realSub, symDir); err != nil {
			t.Fatal(err)
		}
		if _, err := AddUserWitness(filepath.Join(symDir, "witnesses.json"), pubHex, "via-symdir"); err == nil {
			t.Fatal("SECURITY: AddUserWitness must refuse symlink parent dir")
		}
	}
}

func TestTrustStoreAuditHardeningNoTmpFallbackModesAncestorsNullAndCache(t *testing.T) {
	pub, priv, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	// 1. H-2 / HIGH-6: Empty HOME + OPENFACE_HOME must NEVER fall back to /tmp.
	t.Run("EmptyHomeNeverFallsBackToTmp", func(t *testing.T) {
		t.Setenv("OPENFACE_HOME", "")
		t.Setenv("HOME", "")
		t.Setenv("USERPROFILE", "")
		t.Setenv("XDG_CONFIG_HOME", "")

		if got := DefaultTrustStorePath(); got != "" {
			t.Fatalf("SECURITY: DefaultTrustStorePath() with empty HOME/OPENFACE_HOME = %q, want empty string (never /tmp)", got)
		}
		entries, err := LoadUserWitnesses("")
		if err != nil || entries != nil {
			t.Fatalf("LoadUserWitnesses(\"\") with empty HOME = (%v, %v), want (nil, nil)", entries, err)
		}
		if _, err := AddUserWitness("", pubHex, "no-home"); err == nil || !strings.Contains(err.Error(), "cannot determine witness trust store path") {
			t.Fatalf("expected clear error from AddUserWitness with empty HOME, got %v", err)
		}
		if _, err := RemoveUserWitness("", pubHex); err == nil || !strings.Contains(err.Error(), "cannot determine witness trust store path") {
			t.Fatalf("expected clear error from RemoveUserWitness with empty HOME, got %v", err)
		}
	})

	// 2. Reject JSON null and non-object/non-array JSON values as corrupt trust store JSON.
	t.Run("RejectsJSONNullAndPrimitives", func(t *testing.T) {
		dir := t.TempDir()
		for _, tc := range []struct {
			name string
			body string
		}{
			{"null", "null"},
			{"null_ws", "  null\n"},
			{"bool", "true"},
			{"number", "42"},
			{"string", `"witnesses"`},
		} {
			p := filepath.Join(dir, tc.name+".json")
			if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadUserWitnesses(p); err == nil {
				t.Fatalf("SECURITY: LoadUserWitnesses must reject JSON %s (%q) as corrupt", tc.name, tc.body)
			}
		}
	})

	// 3. Unix strict mode checks + ancestor symlink traversal protection on read & write.
	if runtime.GOOS != "windows" {
		t.Run("UnixRejectsGroupWorldWritableAndAncestorSymlinks", func(t *testing.T) {
			dir := t.TempDir()
			storePath := filepath.Join(dir, "witnesses.json")
			if _, err := AddUserWitness(storePath, pubHex, "strict-check"); err != nil {
				t.Fatalf("seed trust store: %v", err)
			}

			// Group-writable (0620) and world-writable (0666, 0602) files MUST be rejected.
			for _, badMode := range []os.FileMode{0o666, 0o620, 0o602} {
				if err := os.Chmod(storePath, badMode); err != nil {
					t.Fatal(err)
				}
				if _, err := LoadUserWitnesses(storePath); err == nil {
					t.Fatalf("SECURITY: LoadUserWitnesses must reject file mode %04o", badMode)
				}
			}
			// Restore 0600 -> succeeds again.
			if err := os.Chmod(storePath, 0o600); err != nil {
				t.Fatal(err)
			}
			if entries, err := LoadUserWitnesses(storePath); err != nil || len(entries) != 1 {
				t.Fatalf("expected 0600 file to load cleanly, got len=%d err=%v", len(entries), err)
			}

			// World-writable parent directory (0777 / 0702) MUST be rejected.
			wwDir := filepath.Join(dir, "ww-parent")
			if err := os.MkdirAll(wwDir, 0o700); err != nil {
				t.Fatal(err)
			}
			wwStore := filepath.Join(wwDir, "witnesses.json")
			if _, err := AddUserWitness(wwStore, pubHex, "ww-test"); err != nil {
				t.Fatalf("seed ww store: %v", err)
			}
			if err := os.Chmod(wwDir, 0o777); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(wwDir, 0o700) })
			if _, err := LoadUserWitnesses(wwStore); err == nil {
				t.Fatal("SECURITY: LoadUserWitnesses must reject trust store in world-writable parent dir")
			}

			// Symlinked ancestor directory MUST be rejected on write BEFORE MkdirAll creates nested subdirs!
			realBase := filepath.Join(dir, "real-ancestor")
			if err := os.MkdirAll(realBase, 0o700); err != nil {
				t.Fatal(err)
			}
			symAncestor := filepath.Join(dir, "sym-ancestor")
			if err := os.Symlink(realBase, symAncestor); err != nil {
				t.Fatal(err)
			}
			nestedUnderSym := filepath.Join(symAncestor, "deep", "nested", "witnesses.json")
			if _, err := AddUserWitness(nestedUnderSym, pubHex, "ancestor-escape"); err == nil {
				t.Fatal("SECURITY: AddUserWitness must reject symlinked ancestor directory before MkdirAll")
			}
			if _, statErr := os.Stat(filepath.Join(realBase, "deep")); statErr == nil {
				t.Fatal("SECURITY: AddUserWitness created directory through symlinked ancestor!")
			}

			// Symlinked ancestor directory MUST ALSO be rejected on read!
			realNested := filepath.Join(realBase, "existing", "witnesses.json")
			if _, err := AddUserWitness(realNested, pubHex, "real-nested"); err != nil {
				t.Fatalf("seed realNested: %v", err)
			}
			if _, err := LoadUserWitnesses(filepath.Join(symAncestor, "existing", "witnesses.json")); err == nil {
				t.Fatal("SECURITY: LoadUserWitnesses must reject trust store under symlinked ancestor directory")
			}
		})
	}

	// 4. L-3: User witness label cache serves repeated DisplayWitnessLabel lookups and invalidates on updates.
	t.Run("UserWitnessLabelCache", func(t *testing.T) {
		homeDir := t.TempDir()
		t.Setenv("OPENFACE_HOME", homeDir)
		invalidateUserWitnessLabelCache()

		storePath := filepath.Join(homeDir, "witnesses.json")
		if _, err := AddUserWitness(storePath, pubHex, "cached-label-v1"); err != nil {
			t.Fatal(err)
		}

		m := Manifest{
			SchemaVersion:  SchemaVersion,
			RepoID:         "org/cache-test",
			RepoType:       "model",
			Revision:       "rev1",
			TotalSizeBytes: 64,
			InfoHashV2:     strings.Repeat("b", 64),
			CreatedAt:      time.Now().UTC().Truncate(time.Second),
		}
		if err := m.Sign("ignored", priv); err != nil {
			t.Fatal(err)
		}
		attV1 := m.Attestations[0]
		attV1.SignatureV2Hex = ""
		attV1.WitnessID = "spoofed"

		if got := DisplayWitnessLabel(attV1); got != "cached-label-v1" {
			t.Fatalf("DisplayWitnessLabel #1 = %q, want cached-label-v1", got)
		}
		// Cache should now be populated for storePath.
		userWitnessLabelCacheMu.RLock()
		cachedValid := userWitnessLabelCache.valid && userWitnessLabelCache.path == storePath
		userWitnessLabelCacheMu.RUnlock()
		if !cachedValid {
			t.Fatal("expected user witness label cache to be populated after DisplayWitnessLabel")
		}
		// Repeated lookup hits cache.
		if got := DisplayWitnessLabel(attV1); got != "cached-label-v1" {
			t.Fatalf("DisplayWitnessLabel #2 = %q, want cached-label-v1", got)
		}

		// Updating the label invalidates cache and reflects the new label immediately.
		if _, err := AddUserWitness(storePath, pubHex, "cached-label-v2"); err != nil {
			t.Fatal(err)
		}
		if got := DisplayWitnessLabel(attV1); got != "cached-label-v2" {
			t.Fatalf("DisplayWitnessLabel after update = %q, want cached-label-v2", got)
		}
	})
}
