package syndicate

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/manifest"
)

func TestVerifyNIP35WitnessRejectsSaltCollisionAndUnsafeRepoOrSubset(t *testing.T) {
	nostrPriv, _, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubWit, privWit, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pubWit)
	trusted := map[string]bool{pubHex: true}
	now := time.Now().UTC()

	// Create a genuinely signed dhtkeep.Record for ("dataset", "HuggingFaceFW/fineweb-2", "eng_Latn").
	legit := makeSignedCatalogEntry(t, "dataset", "HuggingFaceFW/fineweb-2", "eng_Latn", "rev1234567890", 0, catalog.UpstreamAlive, privWit)
	legitRec, err := dhtkeep.SignManifest(legit.Manifest, privWit, 1)
	if err != nil {
		t.Fatalf("dhtkeep.SignManifest(legit): %v", err)
	}
	legit.DHTRecord = legitRec
	legitEv, err := BuildNIP35Event(legit, "https://openface.co", nostrPriv, now)
	if err != nil {
		t.Fatalf("BuildNIP35Event(legit): %v", err)
	}
	if _, err := VerifyNIP35Witness(legitEv, trusted); err != nil {
		t.Fatalf("expected legitimate dataset+subset event to verify, got %v", err)
	}

	// Confirm the underlying BEP-44 salt actually collides if repoID embeds "::subset".
	saltReal := dhtkeep.SaltForRepo("dataset", "HuggingFaceFW/fineweb-2", "eng_Latn")
	saltForged := dhtkeep.SaltForRepo("dataset", "HuggingFaceFW/fineweb-2::eng_Latn", "")
	if hex.EncodeToString(saltReal) != hex.EncodeToString(saltForged) {
		t.Fatalf("test setup invariant broken: expected BEP-44 salt collision between (repo, subset) and (repo::subset, '')")
	}

	// Re-wrap the EXACT valid signed dhtkeep.Record into a forged NIP-35 event claiming
	// repoID="HuggingFaceFW/fineweb-2::eng_Latn" and subset=""!
	rawRec, err := marshalJSONNoEscape(legit.DHTRecord)
	if err != nil {
		t.Fatal(err)
	}
	b64Rec := base64.StdEncoding.EncodeToString(rawRec)
	forgedEv := &NostrEvent{
		CreatedAt: now.Unix(),
		Kind:      KindTorrent,
		Tags: [][]string{
			{"x", legit.Manifest.InfoHashV1},
			{"btmh", "1220" + legit.Manifest.InfoHashV2},
			{"d", "dataset:HuggingFaceFW/fineweb-2::eng_Latn::rev1234567890"},
			{"openface_repo", "dataset", "HuggingFaceFW/fineweb-2::eng_Latn", "", "rev1234567890"},
			{"openface_witness", pubHex, b64Rec},
		},
		Content: "forged salt-collision wrapper",
	}
	if err := SignEvent(forgedEv, nostrPriv); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyNIP35Witness(forgedEv, trusted); err == nil {
		t.Fatal("SECURITY: VerifyNIP35Witness accepted forged cross-repo/subset BEP-44 salt collision!")
	}

	// Single-segment official repo ("gpt2") must succeed cleanly.
	single := makeSignedCatalogEntry(t, "model", "gpt2", "", "rev-gpt2", 0, catalog.UpstreamAlive, privWit)
	singleRec, err := dhtkeep.SignManifest(single.Manifest, privWit, 1)
	if err != nil {
		t.Fatalf("dhtkeep.SignManifest(gpt2): %v", err)
	}
	single.DHTRecord = singleRec
	singleEv, err := BuildNIP35Event(single, "https://openface.co", nostrPriv, now)
	if err != nil {
		t.Fatalf("BuildNIP35Event(gpt2): %v", err)
	}
	if _, err := VerifyNIP35Witness(singleEv, trusted); err != nil {
		t.Fatalf("expected valid single-segment repo gpt2 to verify, got %v", err)
	}

	// Reject malformed/unsafe repoIDs (>2 segments, ':', '?', '#', '@', '%', whitespace, control, non-ASCII, '..').
	badRepoIDs := []string{
		"a/b/c",
		"org/repo:bad",
		"org/repo?x=1",
		"org/repo#frag",
		"org/repo@rev",
		"org/repo%20x",
		"org/repo space",
		"org/repo\tbad",
		"org/r\u00e9po",
		"org/a..b",
		".",
		"..",
	}
	for _, badRepo := range badRepoIDs {
		ev := &NostrEvent{
			CreatedAt: now.Unix(),
			Kind:      KindTorrent,
			Tags: [][]string{
				{"btmh", "1220" + legit.Manifest.InfoHashV2},
				{"d", "dataset:" + badRepo + "::rev1234567890"},
				{"openface_repo", "dataset", badRepo, "", "rev1234567890"},
				{"openface_witness", pubHex, b64Rec},
			},
		}
		if err := SignEvent(ev, nostrPriv); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyNIP35Witness(ev, trusted); err == nil {
			t.Errorf("SECURITY: VerifyNIP35Witness accepted unsafe repoID %q", badRepo)
		}
	}

	// Reject malformed/unsafe subsets (':', '/', '\', '..', whitespace, control chars, non-ASCII).
	badSubsets := []string{
		"a:b",
		"a::b",
		"a/b",
		`a\b`,
		"..",
		".",
		"a..b",
		"sub space",
		"sub\ttab",
		"sub\x1bctrl",
		"sub\u00e9",
	}
	for _, badSub := range badSubsets {
		ev := &NostrEvent{
			CreatedAt: now.Unix(),
			Kind:      KindTorrent,
			Tags: [][]string{
				{"btmh", "1220" + legit.Manifest.InfoHashV2},
				{"d", "dataset:HuggingFaceFW/fineweb-2:" + badSub + ":rev1234567890"},
				{"openface_repo", "dataset", "HuggingFaceFW/fineweb-2", badSub, "rev1234567890"},
				{"openface_witness", pubHex, b64Rec},
			},
		}
		if err := SignEvent(ev, nostrPriv); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyNIP35Witness(ev, trusted); err == nil {
			t.Errorf("SECURITY: VerifyNIP35Witness accepted unsafe subset %q", badSub)
		}
	}
}

func TestExportGitMirrorLongRepoSubsetAndCollisionBounding(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	longRepo := "r" + strings.Repeat("a", 125)    // 126 bytes (valid segment <= 128)
	longSubset := "s" + strings.Repeat("b", 119)  // 120 bytes (valid segment <= 128)
	longSubset2 := "s" + strings.Repeat("c", 119) // 120 bytes (distinct long subset)

	// Entry 1 & Entry 2: same 126-byte repo + 120-byte subset with distinct revisions -> triggers collision disambiguation!
	e1 := makeSignedCatalogEntry(t, "dataset", "LongOrg/"+longRepo, longSubset, "rev-alpha", 0, catalog.UpstreamAlive, priv)
	e2 := makeSignedCatalogEntry(t, "dataset", "LongOrg/"+longRepo, longSubset, "rev-beta", 0, catalog.UpstreamAlive, priv)
	// Entry 3: same 126-byte repo + different 120-byte subset -> distinct deterministic hash truncation!
	e3 := makeSignedCatalogEntry(t, "dataset", "LongOrg/"+longRepo, longSubset2, "rev-gamma", 0, catalog.UpstreamAlive, priv)
	// Entry 4: 126-byte repo without subset (repo + ".json" == 131 > 128).
	e4 := makeSignedCatalogEntry(t, "model", "LongOrg/"+longRepo, "", "rev-delta", 0, catalog.UpstreamAlive, priv)

	dir1 := filepath.Join(t.TempDir(), "mirror-long-1")
	dir2 := filepath.Join(t.TempDir(), "mirror-long-2")

	sum1, err := ExportGitMirror(dir1, []catalog.Entry{e1, e2, e3, e4}, "https://openface.co", now)
	if err != nil {
		t.Fatalf("ExportGitMirror(long names) failed: %v", err)
	}
	if sum1.ManifestFiles != 4 {
		t.Fatalf("expected 4 exported manifests, got %d", sum1.ManifestFiles)
	}

	// Reversed input order must still succeed and match SHA256SUMS.txt byte-for-byte.
	if _, err := ExportGitMirror(dir2, []catalog.Entry{e4, e3, e2, e1}, "https://openface.co", now); err != nil {
		t.Fatalf("ExportGitMirror(reversed long names) failed: %v", err)
	}

	b1, err := os.ReadFile(filepath.Join(dir1, "SHA256SUMS.txt"))
	if err != nil {
		t.Fatal(err)
	}
	b2, err := os.ReadFile(filepath.Join(dir2, "SHA256SUMS.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b1) != string(b2) {
		t.Fatalf("non-deterministic SHA256SUMS.txt across input orders:\n1:\n%s\n2:\n%s", string(b1), string(b2))
	}

	// Every path segment in SHA256SUMS.txt must satisfy validateMirrorPathSegment (<= 128 bytes)!
	for _, line := range strings.Split(strings.TrimSpace(string(b1)), "\n") {
		parts := strings.SplitN(line, "  ", 2)
		if len(parts) != 2 {
			t.Fatalf("malformed SHA256SUMS line %q", line)
		}
		if err := validateSafeRelativeMirrorPath(parts[1]); err != nil {
			t.Fatalf("exported mirror path %q failed validation: %v", parts[1], err)
		}
		for _, seg := range strings.Split(parts[1], "/") {
			if len(seg) > maxMirrorPathSegmentBytes {
				t.Fatalf("segment %q exceeds %d bytes (%d)", seg, maxMirrorPathSegmentBytes, len(seg))
			}
		}
	}

	// Offline SHA256SUMS verification must pass completely.
	verified, err := VerifyGitMirrorSHA256Sums(dir1)
	if err != nil || verified != 6 { // 4 manifests + catalog.jsonl + README.md
		t.Fatalf("VerifyGitMirrorSHA256Sums(long names): verified=%d err=%v", verified, err)
	}
}

func TestUnquoteDNSTXTDataRFC1035DecimalEscapes(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"semicolon_059", `"v=of1\059k=abc"`, "v=of1;k=abc"},
		{"quote_034", `"say \034hi\034"`, `say "hi"`},
		{"backslash_092", `"a\092b"`, `a\b`},
		{"multi_chunk_with_059", `"v=of1\059k=" "deadbeef\059ts=123"`, "v=of1;k=deadbeef;ts=123"},
		{"boundary_000_and_255", `"\000\255"`, "\x00\xff"},
		{"invalid_gt_255_256", `"x\256y"`, "x256y"},
		{"invalid_gt_255_999", `"x\999y"`, "x999y"},
		{"classic_2char_escapes", `"\"\\;a\12"`, `"\;a12`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := unquoteDNSTXTData(tc.in); got != tc.want {
				t.Errorf("unquoteDNSTXTData(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	// End-to-end DoH test where the DNS server escapes ';' as RFC 1035 '\059'.
	pub, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	k1 := hex.EncodeToString(pub)
	escapedTXT := fmt.Sprintf(`"v=of1\059k=%s\059m=https://openface.co"`, k1)
	dohClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := fmt.Sprintf(`{"Status":0,"TC":false,"AD":true,"CD":false,"Answer":[{"name":"_openface.openface.co.","type":16,"data":%q}]}`, escapedTXT)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    r,
			}, nil
		}),
	}
	rec, err := LookupDNSBootstrap(context.Background(), "openface.co", DNSLookupOptions{
		DoHURL:        DefaultDoHURL,
		RequireDNSSEC: true,
		HTTPClient:    dohClient,
	})
	if err != nil {
		t.Fatalf("LookupDNSBootstrap with RFC 1035 \\059 escape failed: %v", err)
	}
	if len(rec.WitnessFingerprints) != 1 || rec.WitnessFingerprints[0] != k1 || len(rec.Mirrors) != 1 || rec.Mirrors[0] != "https://openface.co" {
		t.Fatalf("unexpected decoded bootstrap record: %+v", rec)
	}
}
