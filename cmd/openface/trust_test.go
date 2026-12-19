package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openface-ai/openface/pkg/manifest"
)

func TestTrustCommandLifecycle(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "witnesses.json")

	// 1. Default `openface trust` lists built-in pinned witnesses.
	var listBuf bytes.Buffer
	if err := cmdTrustWithWriter([]string{"--store", storePath}, &listBuf); err != nil {
		t.Fatalf("trust list default: %v", err)
	}
	if !strings.Contains(listBuf.String(), "built-in") || !strings.Contains(listBuf.String(), manifest.DefaultTrustedWitnessKeys[0]) {
		t.Fatalf("unexpected default trust output:\n%s", listBuf.String())
	}

	// 2. Reject invalid hex and small-order Ed25519 point (identity point).
	if err := cmdTrustWithWriter([]string{"add", "not-hex", "--store", storePath}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected invalid hex key to be rejected")
	}
	smallOrderHex := "01" + strings.Repeat("00", 31)
	if err := cmdTrustWithWriter([]string{"add", smallOrderHex, "--label", "evil", "--store", storePath}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected small-order Ed25519 key to be rejected")
	}

	// 3. Add a valid canonical Ed25519 witness key.
	pub, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	var addBuf bytes.Buffer
	if err := cmdTrustWithWriter([]string{"add", pubHex, "--label", "university-mirror", "--store", storePath}, &addBuf); err != nil {
		t.Fatalf("trust add: %v", err)
	}
	if !strings.Contains(addBuf.String(), "university-mirror") || !strings.Contains(addBuf.String(), pubHex) {
		t.Fatalf("unexpected add output:\n%s", addBuf.String())
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(storePath)
		if err != nil {
			t.Fatalf("stat trust store: %v", err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("trust store permissions = %o, want 0600", fi.Mode().Perm())
		}
	}

	// 4. List JSON includes built-in + user witness.
	var jsonBuf bytes.Buffer
	if err := cmdTrustWithWriter([]string{"list", "--json", "--store", storePath}, &jsonBuf); err != nil {
		t.Fatalf("trust list --json: %v", err)
	}
	var payload struct {
		StorePath string                         `json:"store_path"`
		Count     int                            `json:"count"`
		Witnesses []manifest.TrustedWitnessEntry `json:"witnesses"`
	}
	if err := json.Unmarshal(jsonBuf.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal trust list json: %v\nraw:\n%s", err, jsonBuf.String())
	}
	if payload.StorePath != storePath {
		t.Fatalf("store_path = %q, want %q", payload.StorePath, storePath)
	}
	if payload.Count != len(manifest.DefaultTrustedWitnessKeys)+1 {
		t.Fatalf("count = %d, want %d", payload.Count, len(manifest.DefaultTrustedWitnessKeys)+1)
	}
	foundUser := false
	for _, w := range payload.Witnesses {
		if w.PublicKeyHex == pubHex && w.Label == "university-mirror" && !w.BuiltIn {
			foundUser = true
		}
	}
	if !foundUser {
		t.Fatalf("added user witness not found in JSON list: %+v", payload.Witnesses)
	}

	// 5. Refuse removing built-in pinned witness keys (by key or label).
	if err := cmdTrustWithWriter([]string{"rm", manifest.DefaultTrustedWitnessKeys[0], "--store", storePath}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected built-in key removal to be refused")
	}
	if err := cmdTrustWithWriter([]string{"remove", "openface-epyc-datasets", "--store", storePath}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected built-in label removal to be refused")
	}

	// 6. Remove user-added key by label (`rm`) and confirm missing key returns error.
	var rmBuf bytes.Buffer
	if err := cmdTrustWithWriter([]string{"rm", "university-mirror", "--store", storePath}, &rmBuf); err != nil {
		t.Fatalf("trust rm: %v", err)
	}
	if !strings.Contains(rmBuf.String(), "Removed") {
		t.Fatalf("unexpected rm output:\n%s", rmBuf.String())
	}
	if err := cmdTrustWithWriter([]string{"rm", "university-mirror", "--store", storePath}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected removing already-removed witness to return error")
	}

	// 7. Re-add and remove via `remove` alias and 12-char hex prefix.
	if err := cmdTrustWithWriter([]string{"add", pubHex, "--label", "temp-key", "--store", storePath}, &bytes.Buffer{}); err != nil {
		t.Fatalf("trust re-add: %v", err)
	}
	if err := cmdTrustWithWriter([]string{"remove", pubHex[:12], "--store", storePath}, &bytes.Buffer{}); err != nil {
		t.Fatalf("trust remove by prefix: %v", err)
	}

	// 8. Unknown subcommand returns error.
	if err := cmdTrustWithWriter([]string{"bogus"}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected unknown subcommand error")
	}
}

func TestTrustSubcommandHelpReturnsNilAndPrintsUsage(t *testing.T) {
	cases := []struct {
		args     []string
		wantText string
	}{
		{[]string{"list", "--help"}, "-json"},
		{[]string{"list", "-h"}, "-store"},
		{[]string{"add", "--help"}, "-label"},
		{[]string{"add", "-h"}, "-store"},
		{[]string{"rm", "--help"}, "-store"},
		{[]string{"remove", "-h"}, "-store"},
	}
	for _, tc := range cases {
		var buf bytes.Buffer
		if err := cmdTrustWithWriter(tc.args, &buf); err != nil {
			t.Fatalf("trust %v returned error %v, want nil", tc.args, err)
		}
		if !strings.Contains(buf.String(), tc.wantText) {
			t.Fatalf("trust %v usage missing %q:\n%s", tc.args, tc.wantText, buf.String())
		}
	}
}
