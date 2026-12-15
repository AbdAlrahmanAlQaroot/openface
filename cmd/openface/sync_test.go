package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/snapshotcache"
	"github.com/openface-ai/openface/pkg/syndicate"
)

func makeWave2SignedCatalogFixture(t *testing.T) (ed25519.PrivateKey, string, []catalog.Entry, *syndicate.CatalogSnapshotBundle) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	pubHex := hex.EncodeToString(pub)

	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen3-0.6B-FP8",
		RepoType:       "model",
		Revision:       strings.Repeat("a", 40),
		Tier:           0,
		License:        "apache-2.0",
		TotalSizeBytes: 1024 * 1024,
		InfoHashV2:     strings.Repeat("1", 64),
		InfoHashV1:     strings.Repeat("2", 40),
		MagnetURI:      "magnet:?xt=urn:btmh:1220" + strings.Repeat("1", 64),
		Files: []manifest.FileEntry{
			{Path: "config.json", SizeBytes: 128, SHA256: strings.Repeat("c", 64)},
		},
		Security:  manifest.AuditSecurity([]manifest.FileEntry{{Path: "config.json"}}),
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	if err := m.Sign("test-witness", priv); err != nil {
		t.Fatalf("manifest.Sign: %v", err)
	}
	entries := []catalog.Entry{
		{
			HasTorrentBlob: true,
			Manifest:       m,
		},
	}
	bundle, err := syndicate.BuildCatalogTorrentBundle(entries, "https://openface.co", priv, 42, time.Now().UTC())
	if err != nil {
		t.Fatalf("BuildCatalogTorrentBundle: %v", err)
	}
	return priv, pubHex, entries, bundle
}

func TestSyncDHTEndToEndAndFailClosed(t *testing.T) {
	_, pubHex, entries, bundle := makeWave2SignedCatalogFixture(t)
	_, untrustedPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	untrustedBundle, err := syndicate.BuildCatalogTorrentBundle(entries, "https://openface.co", untrustedPriv, 99, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	mockClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/dht/catalog":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"dht_record": bundle.DHTRecord,
					"magnet_uri": bundle.MagnetURI,
				})
			case "/api/v1/torrents/" + bundle.InfoHashV2 + ".torrent":
				w.Header().Set("Content-Type", "application/x-bittorrent")
				_, _ = w.Write(bundle.TorrentBytes)
			default:
				http.NotFound(w, r)
			}
		}),
	}

	// 1. Happy path via HTTP /api/v1/dht/catalog + BitTorrent hook -> verified snapshotcache + --out export.
	cacheDir := t.TempDir()
	outDir := t.TempDir()
	var buf bytes.Buffer
	var sawTorrentBytes bool
	summary, err := runSyncDHT(context.Background(), syncDHTOptions{
		UseDHT:              true,
		APIURL:              "https://catalog.test",
		OutDir:              outDir,
		CacheDir:            cacheDir,
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &buf,
		DownloadCatalogGZFn: func(ctx context.Context, payload *syndicate.CatalogDHTPayload, torrentBytes []byte, magnetURI string) ([]byte, error) {
			if payload.InfoHashV2 != bundle.InfoHashV2 {
				t.Fatalf("unexpected payload infohash_v2: got %s want %s", payload.InfoHashV2, bundle.InfoHashV2)
			}
			sawTorrentBytes = len(torrentBytes) > 0
			return bundle.CatalogGZ, nil
		},
	})
	if err != nil {
		t.Fatalf("runSyncDHT failed: %v", err)
	}
	if !sawTorrentBytes {
		t.Fatal("expected canonical .torrent bytes to be pre-fetched and passed to BitTorrent downloader")
	}
	if summary.VerifiedEntries != 1 || summary.RejectedEntries != 0 || summary.InfoHashV2 != bundle.InfoHashV2 || summary.Source != "http-dht-catalog" {
		t.Fatalf("unexpected sync summary: %+v", summary)
	}
	if !strings.Contains(buf.String(), "Catalog synced via http-dht-catalog") {
		t.Fatalf("unexpected human output:\n%s", buf.String())
	}
	if _, err := os.Stat(filepath.Join(outDir, syndicate.CatalogSnapshotFilename)); err != nil {
		t.Fatalf("expected exported catalog.jsonl.gz in --out: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "catalog.torrent")); err != nil {
		t.Fatalf("expected exported catalog.torrent in --out: %v", err)
	}

	// Verify offline snapshotcache.Load reads back our synced snapshot with strict witness verification!
	cachedEntries, _, err := snapshotcache.Load(context.Background(), snapshotcache.Options{
		CacheDir:            cacheDir,
		OfflineOnly:         true,
		TrustedWitnessesCSV: pubHex,
	})
	if err != nil {
		t.Fatalf("snapshotcache.Load offline failed: %v", err)
	}
	if len(cachedEntries) != 1 || cachedEntries[0].Manifest.RepoID != "Qwen/Qwen3-0.6B-FP8" {
		t.Fatalf("unexpected cached entries=%+v", cachedEntries)
	}

	// 2. Pure Mainline DHT fallback when --api is empty.
	var jsonBuf bytes.Buffer
	dhtSummary, err := runSyncDHT(context.Background(), syncDHTOptions{
		UseDHT:              true,
		APIURL:              "",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		AsJSON:              true,
		Out:                 &jsonBuf,
		FetchRecordFromDHTFn: func(ctx context.Context, trustedKeys map[string]bool) (*dhtkeep.Record, error) {
			return bundle.DHTRecord, nil
		},
		DownloadCatalogGZFn: func(ctx context.Context, payload *syndicate.CatalogDHTPayload, torrentBytes []byte, magnetURI string) ([]byte, error) {
			return bundle.CatalogGZ, nil
		},
	})
	if err != nil {
		t.Fatalf("pure DHT runSyncDHT failed: %v", err)
	}
	if dhtSummary.Source != "mainline-dht" || dhtSummary.VerifiedEntries != 1 {
		t.Fatalf("unexpected pure DHT summary: %+v", dhtSummary)
	}
	var decoded syncDHTSummary
	if err := json.Unmarshal(jsonBuf.Bytes(), &decoded); err != nil || decoded.InfoHashV2 != bundle.InfoHashV2 {
		t.Fatalf("expected valid JSON output, err=%v raw=%s", err, jsonBuf.String())
	}

	// 3. Fail-closed: reject BEP-44 record signed by untrusted witness key.
	_, err = runSyncDHT(context.Background(), syncDHTOptions{
		UseDHT:              true,
		APIURL:              "",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		FetchRecordFromDHTFn: func(ctx context.Context, trustedKeys map[string]bool) (*dhtkeep.Record, error) {
			return untrustedBundle.DHTRecord, nil
		},
		DownloadCatalogGZFn: func(ctx context.Context, payload *syndicate.CatalogDHTPayload, torrentBytes []byte, magnetURI string) ([]byte, error) {
			t.Fatal("must not download catalog torrent after BEP-44 verification fails")
			return nil, nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "SECURITY") {
		t.Fatalf("expected fail-closed SECURITY error for untrusted BEP-44 record, got: %v", err)
	}

	// 4. Fail-closed: reject tampered catalog.jsonl.gz failing witness verification.
	_, err = runSyncDHT(context.Background(), syncDHTOptions{
		UseDHT:              true,
		APIURL:              "",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		FetchRecordFromDHTFn: func(ctx context.Context, trustedKeys map[string]bool) (*dhtkeep.Record, error) {
			return bundle.DHTRecord, nil
		},
		DownloadCatalogGZFn: func(ctx context.Context, payload *syndicate.CatalogDHTPayload, torrentBytes []byte, magnetURI string) ([]byte, error) {
			return []byte("not-a-valid-gzip-payload"), nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "SECURITY") {
		t.Fatalf("expected fail-closed SECURITY error for invalid catalog.jsonl.gz, got: %v", err)
	}
}

func TestResolveDNSBootstrapAndIPNS(t *testing.T) {
	_, pubHex, _, bundle := makeWave2SignedCatalogFixture(t)
	otherPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPubHex := hex.EncodeToString(otherPub)

	// 1. Optional --dns value preprocessor preserves explicit domains & repo arguments cleanly.
	cases := []struct {
		in   []string
		want []string
	}{
		{[]string{"--dns"}, []string{"--dns=openface.co"}},
		{[]string{"--dns", "--json"}, []string{"--dns=openface.co", "--json"}},
		{[]string{"--dns", "mirror.example.org", "--json"}, []string{"--dns", "mirror.example.org", "--json"}},
		{[]string{"--dns", "Qwen/Qwen3-0.6B-FP8"}, []string{"--dns=openface.co", "Qwen/Qwen3-0.6B-FP8"}},
	}
	for _, tc := range cases {
		got := normalizeResolveOptionalDNSFlag(tc.in)
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("normalizeResolveOptionalDNSFlag(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}

	// 2. DNS TXT bootstrap resolution verifies pinned witnesses and fails closed on mismatch.
	txtRecords, err := syndicate.FormatDNSTXTRecords(syndicate.DNSBootstrapRecord{
		Version:             syndicate.DNSBootstrapVersion,
		WitnessFingerprints: []string{pubHex},
		Mirrors:             []string{"https://openface.co", "https://mirror.openface.co"},
		CatalogInfoHashV2:   bundle.InfoHashV2,
		CatalogDHTPubKey:    pubHex,
		UpdatedAt:           time.Now().UTC().Unix(),
	})
	if err != nil {
		t.Fatalf("FormatDNSTXTRecords: %v", err)
	}
	var dnsBuf bytes.Buffer
	rec, err := resolveDNSBootstrap(context.Background(), "openface.co", map[string]bool{pubHex: true}, syndicate.DNSLookupOptions{
		LookupTXTFn: func(ctx context.Context, name string) ([]string, error) {
			if name != "_openface.openface.co" {
				t.Fatalf("unexpected DNS lookup name: %s", name)
			}
			return txtRecords, nil
		},
	}, false, &dnsBuf)
	if err != nil {
		t.Fatalf("resolveDNSBootstrap failed: %v", err)
	}
	if rec.CatalogInfoHashV2 != bundle.InfoHashV2 || !strings.Contains(dnsBuf.String(), "pinned Ed25519 witness verified") {
		t.Fatalf("unexpected DNS resolve output: rec=%+v out=%s", rec, dnsBuf.String())
	}

	// Fail closed when DNS advertises a key that is NOT in our pinned trusted witnesses.
	if _, err := resolveDNSBootstrap(context.Background(), "openface.co", map[string]bool{otherPubHex: true}, syndicate.DNSLookupOptions{
		LookupTXTFn: func(ctx context.Context, name string) ([]string, error) {
			return txtRecords, nil
		},
	}, true, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "SECURITY") {
		t.Fatalf("expected SECURITY failure when DNS witness is not pinned, got: %v", err)
	}

	// 3. IPNS catalog resolution: summary + specific repo lookup + fail-closed on untrusted witness.
	ipnsClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ipns/openface.co/"+syndicate.CatalogSnapshotFilename {
				w.Header().Set("Content-Type", "application/gzip")
				_, _ = w.Write(bundle.CatalogGZ)
				return
			}
			http.NotFound(w, r)
		}),
	}
	ipnsOpts := syndicate.IPNSOptions{
		AllowInsecureLocal: true,
		HTTPClient:         ipnsClient,
	}

	var ipnsSummaryBuf bytes.Buffer
	gotEntries, err := resolveIPNSCatalog(context.Background(), "http://127.0.0.1:8080", "openface.co", "model", "", "", map[string]bool{pubHex: true}, ipnsOpts, false, &ipnsSummaryBuf)
	if err != nil || len(gotEntries) != 1 || !strings.Contains(ipnsSummaryBuf.String(), "1 Ed25519-v2 verified") {
		t.Fatalf("resolveIPNSCatalog summary failed: err=%v len=%d out=%s", err, len(gotEntries), ipnsSummaryBuf.String())
	}

	var ipnsRepoBuf bytes.Buffer
	_, err = resolveIPNSCatalog(context.Background(), "http://127.0.0.1:8080", "openface.co", "model", "Qwen/Qwen3-0.6B-FP8", "", map[string]bool{pubHex: true}, ipnsOpts, true, &ipnsRepoBuf)
	if err != nil {
		t.Fatalf("resolveIPNSCatalog repo lookup failed: %v", err)
	}
	var ipnsJSON map[string]any
	if err := json.Unmarshal(ipnsRepoBuf.Bytes(), &ipnsJSON); err != nil || ipnsJSON["source"] != "ipns" || ipnsJSON["repo_id"] != "Qwen/Qwen3-0.6B-FP8" {
		t.Fatalf("unexpected IPNS JSON output: err=%v body=%s", err, ipnsRepoBuf.String())
	}

	if _, err := resolveIPNSCatalog(context.Background(), "http://127.0.0.1:8080", "openface.co", "model", "", "", map[string]bool{otherPubHex: true}, ipnsOpts, false, &bytes.Buffer{}); err == nil {
		t.Fatal("expected resolveIPNSCatalog to fail closed when trusted witness key does not match")
	}
}

func TestSyndicateWave2Subcommands(t *testing.T) {
	priv, pubHex, entries, bundle := makeWave2SignedCatalogFixture(t)
	snapLine, err := json.Marshal(entries[0])
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "witness.key")
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(priv)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var createdPosts int
	mockClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/snapshot/catalog.jsonl":
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = w.Write(append(snapLine, '\n'))
			case "/api/v1/dht/catalog":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"dht_record": bundle.DHTRecord,
					"magnet_uri": bundle.MagnetURI,
				})
			case "/xrpc/com.atproto.server.createSession":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{
					"did":       "did:plc:openfacetest123",
					"accessJwt": "mock-jwt-token",
				})
			case "/xrpc/com.atproto.repo.createRecord":
				createdPosts++
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{
					"uri": "at://did:plc:openfacetest123/app.bsky.feed.post/3mockpost",
					"cid": "bafyreimockcid1234567890",
				})
			default:
				http.NotFound(w, r)
			}
		}),
	}

	// 1. syndicate catalog-torrent
	catOut := t.TempDir()
	var catBuf bytes.Buffer
	gotBundle, err := runSyndicateCatalogTorrent(context.Background(), syndicateCatalogTorrentOptions{
		APIURL:              "https://catalog.test",
		BaseURL:             "https://openface.co",
		SignKeyPath:         keyPath,
		OutDir:              catOut,
		CacheDir:            t.TempDir(),
		Seq:                 100,
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &catBuf,
	})
	if err != nil {
		t.Fatalf("runSyndicateCatalogTorrent failed: %v", err)
	}
	if gotBundle.EntryCount != 1 || gotBundle.DHTRecord == nil {
		t.Fatalf("unexpected catalog torrent bundle: %+v", gotBundle)
	}
	for _, fn := range []string{syndicate.CatalogSnapshotFilename, "catalog.torrent", "catalog.magnet.txt", "catalog.dht.json"} {
		if _, err := os.Stat(filepath.Join(catOut, fn)); err != nil {
			t.Fatalf("expected catalog-torrent artifact %s: %v", fn, err)
		}
	}
	if _, _, err := syndicate.VerifyCatalogDHTRecord(gotBundle.DHTRecord, map[string]bool{pubHex: true}); err != nil {
		t.Fatalf("exported catalog.dht.json record failed verification: %v", err)
	}

	// 2. syndicate git-mirror + SHA256SUMS offline verification
	gitOut := t.TempDir()
	var gitBuf bytes.Buffer
	gitSummary, err := runSyndicateGitMirror(context.Background(), syndicateGitMirrorOptions{
		APIURL:              "https://catalog.test",
		BaseURL:             "https://openface.co",
		OutDir:              gitOut,
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &gitBuf,
	})
	if err != nil {
		t.Fatalf("runSyndicateGitMirror failed: %v", err)
	}
	if gitSummary.EntryCount != 1 {
		t.Fatalf("unexpected git mirror summary: %+v", gitSummary)
	}
	verifiedFiles, err := syndicate.VerifyGitMirrorSHA256Sums(gitOut)
	if err != nil || verifiedFiles < 3 {
		t.Fatalf("VerifyGitMirrorSHA256Sums failed: verified=%d err=%v", verifiedFiles, err)
	}

	// 3. syndicate dns-txt (auto-queries /api/v1/dht/catalog and round-trips via ParseDNSTXTRecords)
	var dnsBuf bytes.Buffer
	records, err := runSyndicateDNSTXT(context.Background(), syndicateDNSTXTOptions{
		APIURL:              "https://catalog.test",
		Domain:              "openface.co",
		MirrorsCSV:          "https://openface.co,https://mirror.openface.co",
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &dnsBuf,
	})
	if err != nil {
		t.Fatalf("runSyndicateDNSTXT failed: %v", err)
	}
	parsedDNS, err := syndicate.ParseDNSTXTRecords(records)
	if err != nil {
		t.Fatalf("ParseDNSTXTRecords failed: %v", err)
	}
	if parsedDNS.CatalogInfoHashV2 != bundle.InfoHashV2 || parsedDNS.CatalogDHTPubKey != pubHex {
		t.Fatalf("DNS TXT round-trip mismatch: got %+v want cat=%s dht=%s", parsedDNS, bundle.InfoHashV2, pubHex)
	}

	// 4. syndicate ipns-bundle
	ipnsOut := t.TempDir()
	var ipnsBuf bytes.Buffer
	ipnsBundle, err := runSyndicateIPNSBundle(context.Background(), syndicateIPNSBundleOptions{
		APIURL:              "https://catalog.test",
		BaseURL:             "https://openface.co",
		SignKeyPath:         keyPath,
		OutDir:              ipnsOut,
		CacheDir:            t.TempDir(),
		Seq:                 101,
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &ipnsBuf,
	})
	if err != nil {
		t.Fatalf("runSyndicateIPNSBundle failed: %v", err)
	}
	if ipnsBundle.EntryCount != 1 {
		t.Fatalf("unexpected ipns bundle: %+v", ipnsBundle)
	}
	for _, fn := range []string{syndicate.CatalogSnapshotFilename, "catalog.torrent", "catalog.dht.json", "SHA256SUMS.txt"} {
		if _, err := os.Stat(filepath.Join(ipnsOut, fn)); err != nil {
			t.Fatalf("expected ipns-bundle artifact %s: %v", fn, err)
		}
	}

	// 5. syndicate bluesky (dry-run + live mocked PDS + deduplication + outbound disable)
	var bskyDryBuf bytes.Buffer
	if _, err := runSyndicateBluesky(context.Background(), syndicateBlueskyOptions{
		APIURL:              "https://catalog.test",
		BaseURL:             "https://openface.co",
		CacheDir:            t.TempDir(),
		DryRun:              true,
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &bskyDryBuf,
	}); err != nil {
		t.Fatalf("runSyndicateBluesky dry-run failed: %v", err)
	}
	if !strings.Contains(bskyDryBuf.String(), "Qwen/Qwen3-0.6B-FP8") || createdPosts != 0 {
		t.Fatalf("unexpected dry-run output (posts=%d):\n%s", createdPosts, bskyDryBuf.String())
	}

	t.Setenv("TEST_OPENFACE_BSKY_PASS", "abcd-efgh-ijkl-mnop")
	dedupPath := filepath.Join(t.TempDir(), "bsky_dedup.json")
	var bskyBuf bytes.Buffer
	res1, err := runSyndicateBluesky(context.Background(), syndicateBlueskyOptions{
		APIURL:              "https://catalog.test",
		BaseURL:             "https://openface.co",
		PDSURL:              "http://127.0.0.1:9999",
		Handle:              "openface.co",
		AppPasswordEnv:      "TEST_OPENFACE_BSKY_PASS",
		DedupFile:           dedupPath,
		CacheDir:            t.TempDir(),
		AllowInsecureLocal:  true,
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &bskyBuf,
	})
	if err != nil {
		t.Fatalf("runSyndicateBluesky publish failed: %v", err)
	}
	if len(res1) != 1 || res1[0].Skipped || createdPosts != 1 {
		t.Fatalf("expected 1 created Bluesky post, got res=%+v createdPosts=%d", res1, createdPosts)
	}

	// Second sweep must skip via deduper without calling createRecord again.
	res2, err := runSyndicateBluesky(context.Background(), syndicateBlueskyOptions{
		APIURL:              "https://catalog.test",
		BaseURL:             "https://openface.co",
		PDSURL:              "http://127.0.0.1:9999",
		Handle:              "openface.co",
		AppPasswordEnv:      "TEST_OPENFACE_BSKY_PASS",
		DedupFile:           dedupPath,
		CacheDir:            t.TempDir(),
		AllowInsecureLocal:  true,
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("runSyndicateBluesky dedup sweep failed: %v", err)
	}
	if len(res2) != 1 || !res2[0].Skipped || createdPosts != 1 {
		t.Fatalf("expected deduplicated skip on 2nd run, got res=%+v createdPosts=%d", res2, createdPosts)
	}

	// DisableOutbound must strictly block clearnet Bluesky publishing.
	_, err = runSyndicateBluesky(context.Background(), syndicateBlueskyOptions{
		APIURL:              "https://catalog.test",
		BaseURL:             "https://openface.co",
		PDSURL:              "http://127.0.0.1:9999",
		Handle:              "openface.co",
		AppPasswordEnv:      "TEST_OPENFACE_BSKY_PASS",
		CacheDir:            t.TempDir(),
		DisableOutbound:     true,
		AllowInsecureLocal:  true,
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &bytes.Buffer{},
	})
	if err == nil {
		t.Fatal("expected DisableOutbound to reject Bluesky publish")
	}
}

func TestSyncDHTRollbackHTTPShadowingVerifiedOutAndTorNameTraversal(t *testing.T) {
	priv, pubHex, entries, bundleSeq42 := makeWave2SignedCatalogFixture(t)
	bundleSeq50, err := syndicate.BuildCatalogTorrentBundle(entries, "https://openface.co", priv, 50, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	_, untrustedPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	forgedBundle, err := syndicate.BuildCatalogTorrentBundle(entries, "https://openface.co", untrustedPriv, 999, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Forged HTTP mirror pointer MUST NOT shadow Mainline DHT — falls back to verified DHT!
	forgedHTTPClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/dht/catalog" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"dht_record": forgedBundle.DHTRecord})
				return
			}
			http.NotFound(w, r)
		}),
	}
	cacheDir := t.TempDir()
	sum1, err := runSyncDHT(context.Background(), syncDHTOptions{
		UseDHT:              true,
		APIURL:              "https://mirror.evil",
		CacheDir:            cacheDir,
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          forgedHTTPClient,
		Out:                 &bytes.Buffer{},
		FetchRecordFromDHTFn: func(ctx context.Context, trustedKeys map[string]bool) (*dhtkeep.Record, error) {
			return bundleSeq50.DHTRecord, nil
		},
		DownloadCatalogGZFn: func(ctx context.Context, payload *syndicate.CatalogDHTPayload, torrentBytes []byte, magnetURI string) ([]byte, error) {
			return bundleSeq50.CatalogGZ, nil
		},
	})
	if err != nil {
		t.Fatalf("expected forged HTTP mirror to fall back to verified DHT, got %v", err)
	}
	if sum1.Seq != 50 || sum1.Source != "mainline-dht" {
		t.Fatalf("expected seq=50 from mainline-dht, got %+v", sum1)
	}

	// 2. Anti-rollback: attempting to sync older seq=42 into same cacheDir MUST FAIL CLOSED!
	_, err = runSyncDHT(context.Background(), syncDHTOptions{
		UseDHT:              true,
		APIURL:              "",
		CacheDir:            cacheDir,
		TrustedWitnessesCSV: pubHex,
		Out:                 &bytes.Buffer{},
		FetchRecordFromDHTFn: func(ctx context.Context, trustedKeys map[string]bool) (*dhtkeep.Record, error) {
			return bundleSeq42.DHTRecord, nil
		},
		DownloadCatalogGZFn: func(ctx context.Context, payload *syndicate.CatalogDHTPayload, torrentBytes []byte, magnetURI string) ([]byte, error) {
			t.Fatal("must not download torrent after detecting rollback")
			return nil, nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "rollback") {
		t.Fatalf("SECURITY: expected rollback rejection for seq 42 < 50, got %v", err)
	}

	// 3. Stale HTTP mirror (seq=42) vs fresher Mainline DHT (seq=50): MUST choose highest verified Seq (50)!
	staleHTTPClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/dht/catalog" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"dht_record": bundleSeq42.DHTRecord})
				return
			}
			http.NotFound(w, r)
		}),
	}
	sumBest, err := runSyncDHT(context.Background(), syncDHTOptions{
		UseDHT:              true,
		APIURL:              "https://stale.mirror",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          staleHTTPClient,
		Out:                 &bytes.Buffer{},
		FetchRecordFromDHTFn: func(ctx context.Context, trustedKeys map[string]bool) (*dhtkeep.Record, error) {
			return bundleSeq50.DHTRecord, nil
		},
		DownloadCatalogGZFn: func(ctx context.Context, payload *syndicate.CatalogDHTPayload, torrentBytes []byte, magnetURI string) ([]byte, error) {
			return bundleSeq50.CatalogGZ, nil
		},
	})
	if err != nil || sumBest.Seq != 50 || sumBest.Source != "mainline-dht" {
		t.Fatalf("expected highest verified seq=50 from mainline-dht over stale HTTP seq=42, got sum=%+v err=%v", sumBest, err)
	}

	// 4. --out/catalog.jsonl.gz MUST contain ONLY strictly verified entries (never raw rejected entries)!
	badEntry := entries[0]
	badEntry.Manifest.RepoID = "evil/forged-model"
	badEntry.Manifest.Attestations = nil
	mixedEntries := []catalog.Entry{entries[0], badEntry}
	mixedGZ, err := encodeCatalogEntriesGZ(mixedEntries)
	if err != nil {
		t.Fatal(err)
	}
	outDir := t.TempDir()
	sumMixed, err := runSyncDHT(context.Background(), syncDHTOptions{
		UseDHT:              true,
		APIURL:              "",
		OutDir:              outDir,
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		Out:                 &bytes.Buffer{},
		FetchRecordFromDHTFn: func(ctx context.Context, trustedKeys map[string]bool) (*dhtkeep.Record, error) {
			return bundleSeq50.DHTRecord, nil
		},
		DownloadCatalogGZFn: func(ctx context.Context, payload *syndicate.CatalogDHTPayload, torrentBytes []byte, magnetURI string) ([]byte, error) {
			return mixedGZ, nil
		},
	})
	if err != nil {
		t.Fatalf("mixed snapshot sync failed: %v", err)
	}
	if sumMixed.VerifiedEntries != 1 || sumMixed.RejectedEntries != 1 {
		t.Fatalf("expected 1 verified and 1 rejected entry, got %+v", sumMixed)
	}
	exportedGZ, err := os.ReadFile(filepath.Join(outDir, syndicate.CatalogSnapshotFilename))
	if err != nil {
		t.Fatal(err)
	}
	reVerified, reRejected, err := syndicate.VerifyCatalogSnapshotGZ(exportedGZ, map[string]bool{pubHex: true})
	if err != nil || len(reVerified) != 1 || reRejected != 0 {
		t.Fatalf("SECURITY: exported --out/catalog.jsonl.gz must contain 0 unverified entries, got verified=%d rejected=%d err=%v", len(reVerified), reRejected, err)
	}

	// 5. Malicious torrent name traversal in readDownloadedCatalogGZ MUST be rejected via safeJoinUnder!
	if _, err := readDownloadedCatalogGZ(t.TempDir(), "../../etc"); err == nil || !strings.Contains(err.Error(), "SECURITY") {
		t.Fatalf("SECURITY: traversal torName must be rejected, got %v", err)
	}
}

func TestResolveDNSBootstrapReportsUnpinnedKeysHonestly(t *testing.T) {
	pubPinned, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubUnpinned, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pinnedHex := hex.EncodeToString(pubPinned)
	unpinnedHex := hex.EncodeToString(pubUnpinned)

	txtRecords, err := syndicate.FormatDNSTXTRecords(syndicate.DNSBootstrapRecord{
		Version:             syndicate.DNSBootstrapVersion,
		WitnessFingerprints: []string{pinnedHex, unpinnedHex},
		Mirrors:             []string{"https://openface.co"},
		UpdatedAt:           time.Now().UTC().Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Mixed pinned + unpinned keys MUST fail closed, NEVER emit pinned_verified=true,
	// and explicitly distinguish pinned vs unpinned keys in both JSON and text output.
	var jsonOut bytes.Buffer
	_, err = resolveDNSBootstrap(context.Background(), "openface.co", map[string]bool{pinnedHex: true}, syndicate.DNSLookupOptions{
		LookupTXTFn: func(ctx context.Context, name string) ([]string, error) {
			return txtRecords, nil
		},
	}, true, &jsonOut)
	if err == nil || !strings.Contains(err.Error(), "SECURITY") {
		t.Fatalf("SECURITY: expected fail-closed SECURITY error when unpinned key exists, got %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(jsonOut.Bytes(), &decoded); err != nil {
		t.Fatalf("decode JSON: %v raw=%s", err, jsonOut.String())
	}
	if decoded["pinned_verified"] != false {
		t.Fatalf("SECURITY: pinned_verified must be false when unpinned keys exist, got %+v", decoded)
	}
	if decoded["has_unpinned_witnesses"] != true {
		t.Fatalf("expected has_unpinned_witnesses=true, got %+v", decoded)
	}

	var textOut bytes.Buffer
	_, err = resolveDNSBootstrap(context.Background(), "openface.co", map[string]bool{pinnedHex: true}, syndicate.DNSLookupOptions{
		LookupTXTFn: func(ctx context.Context, name string) ([]string, error) {
			return txtRecords, nil
		},
	}, false, &textOut)
	if err == nil || !strings.Contains(err.Error(), "SECURITY") {
		t.Fatalf("SECURITY: expected fail-closed SECURITY error in text mode, got %v", err)
	}
	if !strings.Contains(textOut.String(), "Pinned") || !strings.Contains(textOut.String(), "Unpinned") {
		t.Fatalf("expected explicit Pinned/Unpinned report in text output, got:\n%s", textOut.String())
	}

	// Validate --type strictly rejects invalid values.
	if _, err := validateRepoType("../admin"); err == nil {
		t.Fatal("expected invalid --type ../admin to be rejected")
	}
	if got, err := validateRepoType("DATASET"); err != nil || got != "dataset" {
		t.Fatalf("expected DATASET -> dataset, got %q err=%v", got, err)
	}
}

func TestSyncDHTSeqPreservedAcrossSnapshotCacheHTTP200And304(t *testing.T) {
	priv, pubHex, entries, bundle42 := makeWave2SignedCatalogFixture(t)
	bundle50, err := syndicate.BuildCatalogTorrentBundle(entries, "https://openface.co", priv, 50, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	cacheDir := t.TempDir()
	// 1. Initial `openface sync --dht` records dht_seq=50.
	if _, err := runSyncDHT(context.Background(), syncDHTOptions{
		UseDHT:              true,
		APIURL:              "",
		CacheDir:            cacheDir,
		TrustedWitnessesCSV: pubHex,
		Out:                 &bytes.Buffer{},
		FetchRecordFromDHTFn: func(ctx context.Context, trustedKeys map[string]bool) (*dhtkeep.Record, error) {
			return bundle50.DHTRecord, nil
		},
		DownloadCatalogGZFn: func(ctx context.Context, payload *syndicate.CatalogDHTPayload, torrentBytes []byte, magnetURI string) ([]byte, error) {
			return bundle50.CatalogGZ, nil
		},
	}); err != nil {
		t.Fatalf("initial runSyncDHT(seq=50) failed: %v", err)
	}
	if seq := loadLastVerifiedCatalogDHTSeq(cacheDir); seq != 50 {
		t.Fatalf("expected dht_seq=50 after sync, got %d", seq)
	}

	// 2. Subsequent HTTP 200 OK `snapshotcache.Load` MUST preserve dht_seq=50.
	snapLine, _ := json.Marshal(entries[0])
	rawSnap := append(snapLine, '\n')
	etag := `"snap-v1"`
	client := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/snapshot/catalog.jsonl" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("ETag", etag)
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write(rawSnap)
		}),
	}
	if _, info200, err := snapshotcache.Load(context.Background(), snapshotcache.Options{
		APIURL:              "https://catalog.test",
		CacheDir:            cacheDir,
		ForceRefresh:        true,
		TrustedWitnessesCSV: pubHex,
		Client:              client,
	}); err != nil || info200.FromCache {
		t.Fatalf("HTTP 200 snapshotcache.Load failed: info=%+v err=%v", info200, err)
	}
	if seq := loadLastVerifiedCatalogDHTSeq(cacheDir); seq != 50 {
		t.Fatalf("HTTP 200 snapshotcache.Load wiped dht_seq: got %d, want 50", seq)
	}

	// 3. Subsequent HTTP 304 Not Modified `snapshotcache.Load` MUST ALSO preserve dht_seq=50.
	metaPath := filepath.Join(cacheDir, "catalog-snapshot.meta.json")
	rawMeta, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	var m snapshotcache.Meta
	if err := json.Unmarshal(rawMeta, &m); err != nil {
		t.Fatal(err)
	}
	m.FetchedAt = time.Now().UTC().Add(-24 * time.Hour)
	agedMeta, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(metaPath, agedMeta, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, info304, err := snapshotcache.Load(context.Background(), snapshotcache.Options{
		APIURL:              "https://catalog.test",
		CacheDir:            cacheDir,
		MaxAge:              time.Minute,
		TrustedWitnessesCSV: pubHex,
		Client:              client,
	}); err != nil || !info304.NotModified {
		t.Fatalf("HTTP 304 snapshotcache.Load failed: info=%+v err=%v", info304, err)
	}
	if seq := loadLastVerifiedCatalogDHTSeq(cacheDir); seq != 50 {
		t.Fatalf("HTTP 304 snapshotcache.Load wiped dht_seq: got %d, want 50", seq)
	}

	// 4. Rollback protection MUST STILL reject seq=42 after both HTTP 200 and HTTP 304 refreshes!
	if _, err := runSyncDHT(context.Background(), syncDHTOptions{
		UseDHT:              true,
		APIURL:              "",
		CacheDir:            cacheDir,
		TrustedWitnessesCSV: pubHex,
		Out:                 &bytes.Buffer{},
		FetchRecordFromDHTFn: func(ctx context.Context, trustedKeys map[string]bool) (*dhtkeep.Record, error) {
			return bundle42.DHTRecord, nil
		},
		DownloadCatalogGZFn: func(ctx context.Context, payload *syndicate.CatalogDHTPayload, torrentBytes []byte, magnetURI string) ([]byte, error) {
			t.Fatal("must not download torrent after rollback rejection")
			return nil, nil
		},
	}); err == nil || !strings.Contains(err.Error(), "rollback") {
		t.Fatalf("SECURITY: rollback seq=42 must still be rejected after HTTP 200/304 loads, got %v", err)
	}
}
