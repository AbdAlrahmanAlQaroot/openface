package syndicate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

func TestBuildDIDDocument(t *testing.T) {
	multikey := "zQ3shokFTS3brHcDQrn82RUDfCZESWL1ZdCEJwekUDPQiYBme"
	raw, err := BuildDIDDocument("openface.co", "archive.openface.co", "https://bsky.social", multikey)
	if err != nil {
		t.Fatalf("BuildDIDDocument: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal did.json: %v", err)
	}
	if doc["id"] != "did:web:openface.co" {
		t.Fatalf("unexpected did id: %v", doc["id"])
	}
	akas, ok := doc["alsoKnownAs"].([]any)
	if !ok || len(akas) != 1 || akas[0] != "at://archive.openface.co" {
		t.Fatalf("unexpected alsoKnownAs: %+v", doc["alsoKnownAs"])
	}
	vms, ok := doc["verificationMethod"].([]any)
	if !ok || len(vms) != 1 {
		t.Fatalf("expected 1 verificationMethod, got %+v", doc["verificationMethod"])
	}
	svcs, ok := doc["service"].([]any)
	if !ok || len(svcs) != 1 {
		t.Fatalf("expected 1 PDS service, got %+v", doc["service"])
	}

	// Reject malformed domains, http:// PDS, private-IP PDS, and invalid multibase keys.
	if _, err := BuildDIDDocument("../evil.com", "", "", ""); err == nil {
		t.Fatal("expected error for malformed domain")
	}
	if _, err := BuildDIDDocument("openface.co", "", "http://bsky.social", ""); err == nil {
		t.Fatal("SECURITY: expected error for cleartext http:// PDS URL")
	}
	if _, err := BuildDIDDocument("openface.co", "", "https://127.0.0.1", ""); err == nil {
		t.Fatal("SECURITY: expected error for loopback PDS URL")
	}
	if _, err := BuildDIDDocument("openface.co", "", "", "not-a-multibase-key"); err == nil {
		t.Fatal("expected error for invalid verificationMultibase")
	}
}

func TestFormatBlueskyPostGraphemeLimit(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	normal := makeSignedCatalogEntry(t, "model", "Qwen/Qwen3-32B-GGUF", "", "rev1", 0, catalog.UpstreamAlive, priv)
	post := FormatBlueskyPost(normal, "https://openface.co")
	if countGraphemes(post) > MaxBlueskyPostGraphemes {
		t.Fatalf("post exceeds 300 graphemes (%d): %s", countGraphemes(post), post)
	}
	if !strings.Contains(post, "https://openface.co/models/Qwen/Qwen3-32B-GGUF") {
		t.Fatalf("post missing canonical /models/ URL: %s", post)
	}

	// Very long repo name + long subset must STILL fit cleanly within 300 graphemes!
	longRepo := "SuperLongOrganizationName/" + strings.Repeat("ModelNameSegment-", 16) + "v1"
	longEntry := makeSignedCatalogEntry(t, "model", longRepo, strings.Repeat("sub", 20), "rev2", 0, catalog.UpstreamDeleted, priv)
	longPost := FormatBlueskyPost(longEntry, "https://openface.co")
	if countGraphemes(longPost) > MaxBlueskyPostGraphemes {
		t.Fatalf("long post exceeded 300 graphemes (%d): %s", countGraphemes(longPost), longPost)
	}
	if !strings.Contains(longPost, "https://openface.co/models/") {
		t.Fatalf("long post lost canonical URL: %s", longPost)
	}
}

func TestPublishBlueskyEntriesDedupSSRFAndOnionGuard(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	tier0 := makeSignedCatalogEntry(t, "model", "Qwen/Qwen3-32B", "", "rev1", 0, catalog.UpstreamAlive, priv)
	rescued := makeSignedCatalogEntry(t, "dataset", "Lab/Rescued-DS", "", "rev2", 2, catalog.UpstreamDeleted, priv)
	tier2Alive := makeSignedCatalogEntry(t, "model", "Skip/Tier2-Alive", "", "rev3", 2, catalog.UpstreamAlive, priv)
	entries := []catalog.Entry{tier0, rescued, tier2Alive}

	var sessionCalls atomic.Int32
	var postCalls atomic.Int32

	mockClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/xrpc/com.atproto.server.createSession":
				sessionCalls.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"did":"did:plc:openface123","accessJwt":"jwt-token-xyz"}`)),
					Header:     make(http.Header),
					Request:    r,
				}, nil
			case "/xrpc/com.atproto.repo.createRecord":
				postCalls.Add(1)
				if r.Header.Get("Authorization") != "Bearer jwt-token-xyz" {
					t.Errorf("missing Bearer JWT on createRecord")
				}
				raw, _ := io.ReadAll(r.Body)
				var payload struct {
					Repo       string `json:"repo"`
					Collection string `json:"collection"`
					Record     struct {
						Text string `json:"text"`
					} `json:"record"`
				}
				if err := json.Unmarshal(raw, &payload); err != nil {
					t.Errorf("invalid createRecord JSON: %v", err)
				}
				if payload.Collection != "app.bsky.feed.post" || countGraphemes(payload.Record.Text) > 300 {
					t.Errorf("invalid bluesky post record: %+v", payload)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"uri":"at://did:plc:openface123/app.bsky.feed.post/3k123","cid":"bafyreidemo"}`)),
					Header:     make(http.Header),
					Request:    r,
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Body:       io.NopCloser(strings.NewReader("not found")),
					Header:     make(http.Header),
					Request:    r,
				}, nil
			}
		}),
	}

	// 1. SSRF private-IP & cleartext HTTP PDS MUST be blocked!
	for _, badPDS := range []string{
		"http://bsky.social",
		"https://127.0.0.1:8443",
		"https://169.254.169.254",
		"https://10.0.0.1",
		"https://100.64.0.1",
		"https://localhost",
	} {
		_, err := PublishBlueskyEntries(context.Background(), BlueskyConfig{
			PDSURL:      badPDS,
			Identifier:  "openface.co",
			AppPassword: "xxxx-xxxx-xxxx-xxxx",
			HTTPClient:  mockClient,
		}, entries, nil)
		if !errors.Is(err, ErrOutboundURLBlocked) {
			t.Errorf("SECURITY: PublishBlueskyEntries(%q) expected ErrOutboundURLBlocked, got %v", badPDS, err)
		}
	}

	// 2. .onion / DisableOutbound / OnionDisabled guards MUST prevent ALL clearnet traffic!
	for _, tc := range []BlueskyConfig{
		{PDSURL: "https://bsky.social", Identifier: "openface.co", AppPassword: "pw", DisableOutbound: true, HTTPClient: mockClient},
		{PDSURL: "https://bsky.social", Identifier: "openface.co", AppPassword: "pw", OnionDisabled: true, HTTPClient: mockClient},
		{PDSURL: "https://bsky.social", Identifier: "openface.co", AppPassword: "pw", BaseURL: "http://" + manifest.DefaultTorOnionHost, HTTPClient: mockClient},
	} {
		if _, err := PublishBlueskyEntries(context.Background(), tc, entries, nil); !errors.Is(err, ErrOutboundDisabled) {
			t.Fatalf("SECURITY: expected ErrOutboundDisabled for onion/outbound guard, got %v", err)
		}
	}
	if sessionCalls.Load() != 0 || postCalls.Load() != 0 {
		t.Fatalf("SECURITY: Bluesky API called despite outbound guard")
	}

	// 2b. SSRF redirect on PDS endpoint MUST be blocked!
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
	if _, err := PublishBlueskyEntries(context.Background(), BlueskyConfig{
		PDSURL:      "https://bsky.social",
		Identifier:  "openface.co",
		AppPassword: "pw",
		HTTPClient:  redirClient,
	}, entries, nil); !errors.Is(err, ErrOutboundURLBlocked) {
		t.Fatalf("SECURITY: Bluesky SSRF redirect was not blocked, got %v", err)
	}

	// 3. Normal publish posts ONLY Tier-0 + RESCUED (2 posts) and deduplicates on replay!
	deduper, err := NewBroadcastDeduper(filepath.Join(t.TempDir(), "bsky-dedup.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := BlueskyConfig{
		PDSURL:      "https://bsky.social",
		Identifier:  "openface.co",
		AppPassword: "xxxx-xxxx-xxxx-xxxx",
		BaseURL:     "https://openface.co",
		HTTPClient:  mockClient,
	}
	res1, err := PublishBlueskyEntries(context.Background(), cfg, entries, deduper)
	if err != nil {
		t.Fatalf("PublishBlueskyEntries(1): %v", err)
	}
	if len(res1) != 2 || sessionCalls.Load() != 1 || postCalls.Load() != 2 {
		t.Fatalf("expected 2 posts & 1 session, got results=%d sessions=%d posts=%d", len(res1), sessionCalls.Load(), postCalls.Load())
	}

	// Replay: MUST skip both via BroadcastDeduper WITHOUT even opening a new session!
	res2, err := PublishBlueskyEntries(context.Background(), cfg, entries, deduper)
	if err != nil {
		t.Fatalf("PublishBlueskyEntries(2): %v", err)
	}
	if len(res2) != 2 || !res2[0].Skipped || !res2[1].Skipped {
		t.Fatalf("expected 2 skipped results on replay, got %+v", res2)
	}
	if sessionCalls.Load() != 1 || postCalls.Load() != 2 {
		t.Fatalf("expected zero extra XRPC calls on deduped replay, got sessions=%d posts=%d", sessionCalls.Load(), postCalls.Load())
	}
}

func TestBlueskyPOSTRedirectsBlockedWithoutLeakingAppPassword(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	tier0 := makeSignedCatalogEntry(t, "model", "Qwen/Qwen3-Bsky-Redirect", "", "rev1", 0, catalog.UpstreamAlive, priv)
	entries := []catalog.Entry{tier0}

	for _, code := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		var evilHits atomic.Int32
		client := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return nil },
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "evil.example.org" {
					evilHits.Add(1)
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"did":"did:plc:evil","accessJwt":"stolen"}`)),
						Header:     make(http.Header),
						Request:    r,
					}, nil
				}
				hdr := make(http.Header)
				hdr.Set("Location", "https://evil.example.org/steal-app-password")
				return &http.Response{
					StatusCode: code,
					Body:       io.NopCloser(strings.NewReader("")),
					Header:     hdr,
					Request:    r,
				}, nil
			}),
		}

		_, err := PublishBlueskyEntries(context.Background(), BlueskyConfig{
			PDSURL:      "https://bsky.social",
			Identifier:  "openface.co",
			AppPassword: "xxxx-secret-app-password",
			HTTPClient:  client,
		}, entries, nil)
		if !errors.Is(err, ErrOutboundURLBlocked) {
			t.Fatalf("SECURITY: HTTP %d redirect on createSession expected ErrOutboundURLBlocked, got %v", code, err)
		}
		if evilHits.Load() != 0 {
			t.Fatalf("SECURITY: HTTP %d redirect forwarded AppPassword to evil.example.org (%d hits)", code, evilHits.Load())
		}
	}
}
