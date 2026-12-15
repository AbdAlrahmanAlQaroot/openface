package syndicate

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/openface-ai/openface/pkg/manifest"
)

func TestDNSBootstrapFormatParseRoundTripAndChunkCap(t *testing.T) {
	pub1, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pub2, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pub3, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	k1 := hex.EncodeToString(pub1)
	k2 := hex.EncodeToString(pub2)
	k3 := hex.EncodeToString(pub3)
	catHash := strings.Repeat("ab", 32)

	rec := DNSBootstrapRecord{
		Version:             DNSBootstrapVersion,
		WitnessFingerprints: []string{k2, k1, k3, k1}, // unsorted + duplicate
		Mirrors: []string{
			"https://eu.openface.co/",
			"https://openface.co",
			"https://us.openface.co",
		},
		CatalogInfoHashV2: catHash,
		CatalogDHTPubKey:  k1,
		UpdatedAt:         1765740000,
	}

	chunks, err := FormatDNSTXTRecords(rec)
	if err != nil {
		t.Fatalf("FormatDNSTXTRecords: %v", err)
	}
	if len(chunks) < 2 {
		t.Fatalf("expected multi-chunk TXT split for >255B payload, got %d chunk(s): %+v", len(chunks), chunks)
	}
	for i, c := range chunks {
		if len(c) > MaxDNSTXTChunkBytes {
			t.Fatalf("chunk %d exceeds 255 bytes (%d): %s", i, len(c), c)
		}
		if !strings.HasPrefix(c, "v=of1;") {
			t.Fatalf("chunk %d missing v=of1; prefix: %s", i, c)
		}
	}

	// Shuffle order + inject unrelated SPF TXT record to verify order-independent parsing!
	shuffled := append([]string{"v=spf1 -all"}, chunks[len(chunks)-1])
	shuffled = append(shuffled, chunks[:len(chunks)-1]...)

	parsed, err := ParseDNSTXTRecords(shuffled)
	if err != nil {
		t.Fatalf("ParseDNSTXTRecords: %v", err)
	}
	if parsed.Version != DNSBootstrapVersion || len(parsed.WitnessFingerprints) != 3 || len(parsed.Mirrors) != 3 ||
		parsed.CatalogInfoHashV2 != catHash || parsed.CatalogDHTPubKey != k1 || parsed.UpdatedAt != 1765740000 {
		t.Fatalf("parsed DNSBootstrapRecord mismatch: %+v", parsed)
	}

	// Verify pinned witness check succeeds ONLY when ALL advertised witness keys are pinned,
	// and fails closed whenever ANY unpinned witness key is present!
	if err := VerifyBootstrapAgainstPinnedWitnesses(parsed, map[string]bool{k1: true, k2: true, k3: true}); err != nil {
		t.Fatalf("VerifyBootstrapAgainstPinnedWitnesses failed when all keys are pinned: %v", err)
	}
	if err := VerifyBootstrapAgainstPinnedWitnesses(parsed, map[string]bool{k1: true}); err == nil {
		t.Fatal("SECURITY: VerifyBootstrapAgainstPinnedWitnesses accepted record containing unpinned witness keys alongside a pinned key")
	}
	pinnedSet, unpinnedSet, err := ClassifyBootstrapWitnesses(parsed, map[string]bool{k1: true})
	if err != nil || len(pinnedSet) != 1 || pinnedSet[0] != k1 || len(unpinnedSet) != 2 {
		t.Fatalf("ClassifyBootstrapWitnesses mismatch: pinned=%v unpinned=%v err=%v", pinnedSet, unpinnedSet, err)
	}
	pubOther, _, _ := manifest.GenerateKeypair()
	if err := VerifyBootstrapAgainstPinnedWitnesses(parsed, map[string]bool{hex.EncodeToString(pubOther): true}); err == nil {
		t.Fatal("SECURITY: VerifyBootstrapAgainstPinnedWitnesses accepted record with zero pinned keys")
	}
}

func TestDNSBootstrapValidationRejectsBadHexAndInsecureMirrors(t *testing.T) {
	pub, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	validKey := hex.EncodeToString(pub)

	badTXTs := []struct {
		name string
		txt  string
	}{
		{"http_mirror", fmt.Sprintf("v=of1;k=%s;m=http://openface.co", validKey)},
		{"loopback_mirror", fmt.Sprintf("v=of1;k=%s;m=https://127.0.0.1", validKey)},
		{"metadata_mirror", fmt.Sprintf("v=of1;k=%s;m=https://169.254.169.254", validKey)},
		{"private_mirror", fmt.Sprintf("v=of1;k=%s;m=https://10.0.0.5", validKey)},
		{"creds_mirror", fmt.Sprintf("v=of1;k=%s;m=https://user:pass@openface.co", validKey)},
		{"short_cat_hex", fmt.Sprintf("v=of1;k=%s;cat=deadbeef", validKey)},
		{"short_key_hex", "v=of1;k=deadbeef"},
		{"small_order_key", "v=of1;k=0100000000000000000000000000000000000000000000000000000000000000"},
		{"no_keys", "v=of1;m=https://openface.co"},
	}

	for _, tc := range badTXTs {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseDNSTXTRecords([]string{tc.txt}); err == nil {
				t.Fatalf("SECURITY: ParseDNSTXTRecords accepted invalid record %q", tc.txt)
			}
		})
	}
}

func TestLookupDNSBootstrapStandardDoHSSRFAndOnionGuard(t *testing.T) {
	pub, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	k1 := hex.EncodeToString(pub)
	catHash := strings.Repeat("55", 32)
	txts, err := FormatDNSTXTRecords(DNSBootstrapRecord{
		Version:             DNSBootstrapVersion,
		WitnessFingerprints: []string{k1},
		Mirrors:             []string{"https://openface.co"},
		CatalogInfoHashV2:   catHash,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Standard LookupTXT path via hook.
	rec, err := LookupDNSBootstrap(context.Background(), "openface.co", DNSLookupOptions{
		LookupTXTFn: func(_ context.Context, name string) ([]string, error) {
			if name != "_openface.openface.co" {
				t.Errorf("unexpected DNS lookup name %q", name)
			}
			return txts, nil
		},
	})
	if err != nil || rec.CatalogInfoHashV2 != catHash {
		t.Fatalf("standard LookupDNSBootstrap failed: rec=%+v err=%v", rec, err)
	}

	// 2. HTTPS DoH JSON path with DNSSEC AD=true and AD=false rejection!
	dohClient := func(ad bool) *http.Client {
		return &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Accept") != "application/dns-json" {
					t.Errorf("missing application/dns-json Accept header")
				}
				if r.URL.Query().Get("name") != "_openface.openface.co" || r.URL.Query().Get("type") != "TXT" {
					t.Errorf("unexpected DoH query: %s", r.URL.RawQuery)
				}
				body := fmt.Sprintf(`{"Status":0,"AD":%v,"Answer":[{"name":"_openface.openface.co.","type":16,"data":%q}]}`, ad, `"`+txts[0]+`"`)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(body)),
					Header:     make(http.Header),
					Request:    r,
				}, nil
			}),
		}
	}

	recDoH, err := LookupDNSBootstrap(context.Background(), "openface.co", DNSLookupOptions{
		DoHURL:        DefaultDoHURL,
		RequireDNSSEC: true,
		HTTPClient:    dohClient(true),
	})
	if err != nil || recDoH.CatalogInfoHashV2 != catHash {
		t.Fatalf("DoH LookupDNSBootstrap(AD=true) failed: rec=%+v err=%v", recDoH, err)
	}
	if _, err := LookupDNSBootstrap(context.Background(), "openface.co", DNSLookupOptions{
		DoHURL:        DefaultDoHURL,
		RequireDNSSEC: true,
		HTTPClient:    dohClient(false),
	}); err == nil {
		t.Fatal("SECURITY: DoH accepted AD=false when RequireDNSSEC=true")
	}

	// 3. DoH SSRF private-IP / cleartext HTTP rejection.
	for _, badDoH := range []string{
		"http://cloudflare-dns.com/dns-query",
		"https://127.0.0.1/dns-query",
		"https://169.254.169.254/dns-query",
		"https://10.0.0.1/dns-query",
	} {
		if _, err := LookupDNSBootstrap(context.Background(), "openface.co", DNSLookupOptions{
			DoHURL:     badDoH,
			HTTPClient: dohClient(true),
		}); !errors.Is(err, ErrOutboundURLBlocked) {
			t.Errorf("SECURITY: DoH(%q) expected ErrOutboundURLBlocked, got %v", badDoH, err)
		}
	}

	// 4. RequireDNSSEC without DoHURL MUST fail closed (standard net.Resolver cannot verify AD=true)!
	if _, err := LookupDNSBootstrap(context.Background(), "openface.co", DNSLookupOptions{
		RequireDNSSEC: true,
		LookupTXTFn: func(_ context.Context, _ string) ([]string, error) {
			t.Error("SECURITY: LookupTXTFn should not be invoked when RequireDNSSEC=true and DoHURL is empty")
			return txts, nil
		},
	}); err == nil {
		t.Fatal("SECURITY: LookupDNSBootstrap succeeded with RequireDNSSEC=true and empty DoHURL")
	}

	// 5. .onion / DisableOutbound guard prevents clearnet DNS leaks!
	if _, err := LookupDNSBootstrap(context.Background(), "openface.co", DNSLookupOptions{
		DisableOutbound: true,
		DoHURL:          DefaultDoHURL,
		HTTPClient:      dohClient(true),
	}); !errors.Is(err, ErrOutboundDisabled) {
		t.Fatalf("SECURITY: expected ErrOutboundDisabled when DisableOutbound=true, got %v", err)
	}
}
