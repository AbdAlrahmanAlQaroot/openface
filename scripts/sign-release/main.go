// Command sign-release signs OpenFace release SHA256SUMS.txt manifests with a
// tag-bound Ed25519 signature (openface-release-sums-v1) verified by pkg/updater.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/openface-ai/openface/pkg/updater"
)

func parseEd25519KeyHex(rawHex string) (ed25519.PrivateKey, error) {
	cleaned := strings.TrimSpace(rawHex)
	raw, err := hex.DecodeString(cleaned)
	if err != nil {
		return nil, fmt.Errorf("decode hex key: %w", err)
	}
	switch len(raw) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(raw), nil
	default:
		return nil, fmt.Errorf("expected 32-byte seed (64 hex) or 64-byte private key (128 hex), got %d bytes", len(raw))
	}
}

func signSumsFile(tag, sumsPath, outPath, keyHex string) (string, error) {
	priv, err := parseEd25519KeyHex(keyHex)
	if err != nil {
		return "", err
	}
	sumsBytes, err := os.ReadFile(sumsPath)
	if err != nil {
		return "", fmt.Errorf("read sums file: %w", err)
	}
	sigHex, err := updater.SignChecksums(tag, sumsBytes, priv)
	if err != nil {
		return "", err
	}
	pubHex := hex.EncodeToString(priv.Public().(ed25519.PublicKey))
	if err := updater.VerifyChecksumsSignature(tag, sumsBytes, sigHex, []string{pubHex}); err != nil {
		return "", fmt.Errorf("self-verify signature failed: %w", err)
	}
	if err := os.WriteFile(outPath, []byte(sigHex+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("write signature file: %w", err)
	}
	return pubHex, nil
}

func main() {
	tag := flag.String("tag", "", "Release tag to bind in the signature (e.g. v0.4.1)")
	sumsPath := flag.String("sums", "dist/SHA256SUMS.txt", "Path to SHA256SUMS.txt")
	outPath := flag.String("out", "dist/SHA256SUMS.txt.sig", "Output path for SHA256SUMS.txt.sig")
	keygen := flag.Bool("keygen", false, "Generate a fresh Ed25519 release signing keypair (prints hex seed and public key)")
	flag.Parse()

	if *keygen {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			fmt.Fprintf(os.Stderr, "keygen failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("OPENFACE_RELEASE_SIGNING_KEY=%s\n", hex.EncodeToString(priv.Seed()))
		fmt.Printf("OPENFACE_RELEASE_PUBLIC_KEY=%s\n", hex.EncodeToString(pub))
		return
	}

	keyHex := strings.TrimSpace(os.Getenv("OPENFACE_RELEASE_SIGNING_KEY"))
	if keyHex == "" {
		fmt.Fprintln(os.Stderr, "error: OPENFACE_RELEASE_SIGNING_KEY env var is required")
		os.Exit(1)
	}
	if strings.TrimSpace(*tag) == "" {
		fmt.Fprintln(os.Stderr, "error: --tag is required")
		os.Exit(1)
	}

	pubHex, err := signSumsFile(*tag, *sumsPath, *outPath, keyHex)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("[OK] signed %s for tag %s -> %s (pubkey=%s)\n", *sumsPath, *tag, *outPath, pubHex)
}
