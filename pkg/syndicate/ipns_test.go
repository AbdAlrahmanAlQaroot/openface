package syndicate

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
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

func TestValidateIPFSGatewayURLAndIPNSName(t *testing.T) {
	// Valid gateways.
	if _, err := ValidateIPFSGatewayURL("https://dweb.link", false); err != nil {
		t.Fatalf("expected valid https gateway: %v", err)
	}
	if _, err := ValidateIPFSGatewayURL("https://ipfs.io", false); err != nil {
		t.Fatalf("expected valid https gateway: %v", err)
	}

	// Blocked SSRF / insecure gateways.
	for _, badGW := range []string{
		"http://dweb.link",
		"https://127.0.0.1:8080",
		"https://[::1]:8080",
		"https://169.254.169.254",
		"https://10.0.0.5",
		"https://100.64.0.1",
		"https://localhost:8080",
		"https://user:pass@dweb.link",
		"https://dweb.link?foo=bar",
	} {
		if _, err := ValidateIPFSGatewayURL(badGW, false); !errors.Is(err, ErrOutboundURLBlocked) {
			t.Errorf("SECURITY: ValidateIPFSGatewayURL(%q, false) expected ErrOutboundURLBlocked, got %v", badGW, err)
		}
	}

	// Valid IPNS names / CIDs / DNSLink domains.
	validNames := []string{
		"openface.co",
		"catalog.openface.co",
		"QmYwAPJzv5CZsnA625s3Xf2nemtYgPpHdWEz79ojWnPbdG",
		"bafybeigdyrzt5sfp7udm7hu76uh7y26nf3efuylqabf3oclgtqy55fbzdi",
		"k51qzi5uqu5dlvj2baxnqndepeb86cbk3ng7n3i46uzyxzyqj2xjonzllnv0v8",
	}
	for _, n := range validNames {
		if err := ValidateIPNSName(n); err != nil {
			t.Errorf("ValidateIPNSName(%q) failed unexpectedly: %v", n, err)
		}
	}

	// Rejected traversal / injection IPNS names.
	badNames := []string{
		"",
		"../secret",
		"openface.co/../etc/passwd",
		"openface.co?foo=bar",
		"openface.co#frag",
		"openface.co/subpath",
		`openface.co\evil`,
		"127.0.0.1",
		"QmShort",
		"bafyUPPERCASEINVALID2345672345672345672345672345672345672345",
		" openface.co",
	}
	for _, n := range badNames {
		if err := ValidateIPNSName(n); !errors.Is(err, ErrPathTraversal) {
			t.Errorf("SECURITY: ValidateIPNSName(%q) expected ErrPathTraversal, got %v", n, err)
		}
	}
}

func TestFetchCatalogFromIPNSVerifiesWitnessRejectsForgedZipBombSSRFAndOnion(t *testing.T) {
	pubGood, privGood, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, privRogue, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(pubGood): true}
	now := time.Date(2026, 12, 14, 19, 0, 0, 0, time.UTC)

	eGood := makeSignedCatalogEntry(t, "model", "Qwen/Qwen3-32B-GGUF", "", "rev1", 0, catalog.UpstreamAlive, privGood)
	bundleGood, err := BuildCatalogTorrentBundle([]catalog.Entry{eGood}, "https://openface.co", privGood, now.Unix(), now)
	if err != nil {
		t.Fatal(err)
	}

	eRogue := makeSignedCatalogEntry(t, "model", "Evil/Forged", "", "rev2", 0, catalog.UpstreamAlive, privRogue)
	bundleRogue, err := BuildCatalogTorrentBundle([]catalog.Entry{eRogue}, "https://openface.co", privRogue, now.Unix(), now)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Valid IPNS DNSLink & IPFS CID fetches both verify witness signatures.
	serveBytes := func(wantPath string, payload []byte) *http.Client {
		return &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != wantPath {
					t.Errorf("unexpected IPNS fetch path %q (want %q)", r.URL.Path, wantPath)
				}
				if r.Header.Get("Accept-Encoding") != "identity" {
					t.Errorf("expected Accept-Encoding: identity, got %q", r.Header.Get("Accept-Encoding"))
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(payload)),
					Header:     make(http.Header),
					Request:    r,
				}, nil
			}),
		}
	}

	entries, rejected, err := FetchCatalogFromIPNS(context.Background(), "https://dweb.link", "openface.co", trusted, IPNSOptions{
		HTTPClient: serveBytes("/ipns/openface.co/catalog.jsonl.gz", bundleGood.CatalogGZ),
	})
	if err != nil || len(entries) != 1 || rejected != 0 || entries[0].Manifest.RepoID != "Qwen/Qwen3-32B-GGUF" {
		t.Fatalf("FetchCatalogFromIPNS(DNSLink) failed: entries=%d rejected=%d err=%v", len(entries), rejected, err)
	}

	cidv1 := "bafybeigdyrzt5sfp7udm7hu76uh7y26nf3efuylqabf3oclgtqy55fbzdi"
	entriesCID, _, err := FetchCatalogFromIPNS(context.Background(), "https://ipfs.io", cidv1, trusted, IPNSOptions{
		HTTPClient: serveBytes("/ipfs/"+cidv1+"/catalog.jsonl.gz", bundleGood.CatalogGZ),
	})
	if err != nil || len(entriesCID) != 1 {
		t.Fatalf("FetchCatalogFromIPNS(CIDv1) failed: entries=%d err=%v", len(entriesCID), err)
	}

	// 2. Forged snapshot signed by untrusted rogue witness MUST fail closed!
	if _, _, err := FetchCatalogFromIPNS(context.Background(), "https://dweb.link", "openface.co", trusted, IPNSOptions{
		HTTPClient: serveBytes("/ipns/openface.co/catalog.jsonl.gz", bundleRogue.CatalogGZ),
	}); err == nil {
		t.Fatal("SECURITY: FetchCatalogFromIPNS accepted catalog signed by rogue witness")
	}

	// 3. Wire-cap enforcement rejects oversized response before decompression!
	oversizedWire := bytes.Repeat([]byte("A"), 2048)
	if _, _, err := FetchCatalogFromIPNS(context.Background(), "https://dweb.link", "openface.co", trusted, IPNSOptions{
		MaxWireBytes: 1024,
		HTTPClient:   serveBytes("/ipns/openface.co/catalog.jsonl.gz", oversizedWire),
	}); !errors.Is(err, ErrCatalogSizeLimitExceeded) {
		t.Fatalf("SECURITY: expected ErrCatalogSizeLimitExceeded for oversized wire payload, got %v", err)
	}

	// 4. Zip-bomb over IPNS MUST be caught by 512 MiB uncompressed cap (newline every 1 MiB
	//    so lines stay below MaxCatalogLineBytes=32 MiB and genuinely hit MaxCatalogUncompressedBytes).
	var bomb bytes.Buffer
	gw, _ := gzip.NewWriterLevel(&bomb, gzip.BestSpeed)
	chunk := bytes.Repeat([]byte(" "), 1<<20)
	chunk[len(chunk)-1] = '\n'
	for i := 0; i < 513; i++ {
		_, _ = gw.Write(chunk)
	}
	_ = gw.Close()
	if _, _, err := FetchCatalogFromIPNS(context.Background(), "https://dweb.link", "openface.co", trusted, IPNSOptions{
		HTTPClient: serveBytes("/ipns/openface.co/catalog.jsonl.gz", bomb.Bytes()),
	}); !errors.Is(err, ErrCatalogSizeLimitExceeded) || !strings.Contains(err.Error(), "decompressed catalog exceeds") {
		t.Fatalf("SECURITY: expected ErrCatalogSizeLimitExceeded (decompressed cap) for IPNS zip bomb, got %v", err)
	}

	// 5. SSRF redirect to 169.254.169.254 MUST be blocked!
	redirClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hdr := make(http.Header)
			hdr.Set("Location", "http://169.254.169.254/latest/meta-data")
			return &http.Response{
				StatusCode: http.StatusFound,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     hdr,
				Request:    r,
			}, nil
		}),
	}
	if _, _, err := FetchCatalogFromIPNS(context.Background(), "https://dweb.link", "openface.co", trusted, IPNSOptions{
		HTTPClient: redirClient,
	}); !errors.Is(err, ErrOutboundURLBlocked) {
		t.Fatalf("SECURITY: IPNS redirect to metadata IP was not blocked, got %v", err)
	}

	// 6. .onion / DisableOutbound MUST block clearnet IPNS fetch!
	if _, _, err := FetchCatalogFromIPNS(context.Background(), "https://dweb.link", "openface.co", trusted, IPNSOptions{
		DisableOutbound: true,
		HTTPClient:      serveBytes("/ipns/openface.co/catalog.jsonl.gz", bundleGood.CatalogGZ),
	}); !errors.Is(err, ErrOutboundDisabled) {
		t.Fatalf("SECURITY: expected ErrOutboundDisabled when DisableOutbound=true, got %v", err)
	}
}

func TestExportIPNSBundleKeylessVerification(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(pub): true}
	now := time.Date(2026, 12, 14, 19, 0, 0, 0, time.UTC)

	origNow := nostrNow
	nostrNow = func() time.Time { return now }
	defer func() { nostrNow = origNow }()

	e1 := makeSignedCatalogEntry(t, "model", "Qwen/Qwen3-32B-GGUF", "", "rev1", 0, catalog.UpstreamAlive, priv)
	bundle, err := BuildCatalogTorrentBundle([]catalog.Entry{e1}, "https://openface.co", priv, now.Unix(), now)
	if err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(t.TempDir(), "ipns-bundle")
	if err := ExportIPNSBundle(outDir, bundle); err != nil {
		t.Fatalf("ExportIPNSBundle: %v", err)
	}

	// Verify all 4 files exist and SHA256SUMS.txt matches!
	verifiedFiles, err := VerifyGitMirrorSHA256Sums(outDir)
	if err != nil || verifiedFiles != 3 {
		t.Fatalf("VerifyGitMirrorSHA256Sums(IPNS bundle): count=%d err=%v", verifiedFiles, err)
	}

	// Keyless mirror verification of exported catalog.dht.json and catalog.jsonl.gz!
	dhtBytes, err := os.ReadFile(filepath.Join(outDir, "catalog.dht.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rec dhtkeep.Record
	if err := json.Unmarshal(dhtBytes, &rec); err != nil {
		t.Fatalf("unmarshal catalog.dht.json: %v", err)
	}
	payload, _, err := VerifyCatalogDHTRecord(&rec, trusted)
	if err != nil || payload.InfoHashV2 != bundle.InfoHashV2 {
		t.Fatalf("keyless VerifyCatalogDHTRecord failed: payload=%+v err=%v", payload, err)
	}

	gzBytes, err := os.ReadFile(filepath.Join(outDir, "catalog.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	gotEntries, rejected, err := VerifyCatalogSnapshotGZ(gzBytes, trusted)
	if err != nil || len(gotEntries) != 1 || rejected != 0 {
		t.Fatalf("keyless VerifyCatalogSnapshotGZ failed: len=%d rejected=%d err=%v", len(gotEntries), rejected, err)
	}
}
