package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openface-ai/openface/pkg/updater"
)

func TestSignSumsFileSeedAndPrivateKeyRoundTrip(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	sumsPath := filepath.Join(dir, "SHA256SUMS.txt")
	sigPath := filepath.Join(dir, "SHA256SUMS.txt.sig")
	sumsData := []byte(strings.Repeat("a", 64) + "  openface-linux-amd64\n")
	if err := os.WriteFile(sumsPath, sumsData, 0o644); err != nil {
		t.Fatal(err)
	}

	for name, keyHex := range map[string]string{
		"seed":    hex.EncodeToString(priv.Seed()),
		"privkey": hex.EncodeToString(priv),
	} {
		t.Run(name, func(t *testing.T) {
			gotPub, err := signSumsFile("v0.4.1", sumsPath, sigPath, keyHex)
			if err != nil {
				t.Fatalf("signSumsFile failed: %v", err)
			}
			if gotPub != hex.EncodeToString(pub) {
				t.Fatalf("pubkey mismatch: got %s want %s", gotPub, hex.EncodeToString(pub))
			}
			sigBytes, err := os.ReadFile(sigPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := updater.VerifyChecksumsSignature("v0.4.1", sumsData, string(sigBytes), []string{gotPub}); err != nil {
				t.Fatalf("VerifyChecksumsSignature failed: %v", err)
			}
			if err := updater.VerifyChecksumsSignature("v0.4.2", sumsData, string(sigBytes), []string{gotPub}); err == nil {
				t.Fatal("cross-tag replay must fail signature verification")
			}
		})
	}
}
