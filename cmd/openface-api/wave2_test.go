package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/syndicate"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

type wave2RoundTripFunc func(*http.Request) (*http.Response, error)

func (f wave2RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func makeSignedWave2ManifestAndTorrent(t *testing.T, repoType, repoID, rev string, tier int, priv ed25519.PrivateKey) (manifest.Manifest, []byte) {
	t.Helper()
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "model.safetensors",
			Size:    64,
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("w"), 64))), nil
			},
		},
	}, torrentpack.PackOptions{Name: torrentpack.CanonicalRepoName(repoID, rev)})
	if err != nil {
		t.Fatal(err)
	}
	files := []manifest.FileEntry{
		{
			Path:      "model.safetensors",
			SizeBytes: 64,
			SHA256:    strings.Repeat("ab", 32),
		},
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       repoType,
		Revision:       rev,
		License:        "Apache-2.0",
		Tier:           tier,
		Summary:        "Wave 2 test archive for " + repoID,
		TotalSizeBytes: 64,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
		Files:          files,
		Security:       manifest.AuditSecurity(files),
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	if priv != nil {
		if err := m.Sign("openface-wave2-witness", priv); err != nil {
			t.Fatalf("m.Sign: %v", err)
		}
	}
	return m, pack.TorrentBytes
}

func TestWave2ActivityPubRoutesWebFingerActorOutboxAndReadOnlyInbox(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(ed25519.PublicKey(pub))
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}))

	privDER, err := x509.MarshalPKCS8PrivateKey(ed25519.PrivateKey(priv))
	if err != nil {
		t.Fatal(err)
	}
	privPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER}))

	// loadActivityPubPublicKeyPEM must accept public key PEM and strictly reject private key PEM.
	keyDir := t.TempDir()
	pubPath := filepath.Join(keyDir, "ap_pub.pem")
	privPath := filepath.Join(keyDir, "ap_priv.pem")
	if err := os.WriteFile(pubPath, []byte(pubPEM), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(privPath, []byte(privPEM), 0o600); err != nil {
		t.Fatal(err)
	}
	loadedPEM, err := loadActivityPubPublicKeyPEM(pubPath)
	if err != nil || !strings.Contains(loadedPEM, "BEGIN PUBLIC KEY") {
		t.Fatalf("loadActivityPubPublicKeyPEM(pub) failed: err=%v", err)
	}
	if _, err := loadActivityPubPublicKeyPEM(privPath); err == nil {
		t.Fatal("SECURITY: loadActivityPubPublicKeyPEM accepted a PRIVATE KEY PEM file")
	}
	// Multi-block PUBLIC + PRIVATE KEY PEM MUST be rejected!
	concatPath := filepath.Join(keyDir, "ap_concat.pem")
	if err := os.WriteFile(concatPath, []byte(pubPEM+"\n"+privPEM), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadActivityPubPublicKeyPEM(concatPath); err == nil {
		t.Fatal("SECURITY: loadActivityPubPublicKeyPEM accepted concatenated PUBLIC + PRIVATE KEY PEM")
	}

	// Seed 1 Tier-0 verified entry and 1 Tier-2 non-rescued entry (outbox includes Tier-0/RESCUED only).
	m0, t0 := makeSignedWave2ManifestAndTorrent(t, "model", "Qwen/Qwen3-32B", strings.Repeat("a", 40), 0, priv)
	if _, err := store.UpsertManifest(m0, t0); err != nil {
		t.Fatal(err)
	}
	m2, t2 := makeSignedWave2ManifestAndTorrent(t, "model", "user/Tier2-Only", strings.Repeat("b", 40), 2, priv)
	if _, err := store.UpsertManifest(m2, t2); err != nil {
		t.Fatal(err)
	}

	h := buildRouter(store, "", apiConfig{
		publicURL:      "https://archive.example.org",
		apPublicKeyPEM: loadedPEM,
		upstreamHF:     "https://huggingface.co",
	})

	// 1. WebFinger: missing resource -> 400; unknown resource -> 404; valid resource -> 200 + JRD + ETag/304.
	rec400 := httptest.NewRecorder()
	h.ServeHTTP(rec400, httptest.NewRequest(http.MethodGet, "/.well-known/webfinger", nil))
	if rec400.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing resource, got %d", rec400.Code)
	}

	rec404 := httptest.NewRecorder()
	h.ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, "/.well-known/webfinger?resource=acct:nobody@archive.example.org", nil))
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown resource, got %d", rec404.Code)
	}

	recWF := httptest.NewRecorder()
	h.ServeHTTP(recWF, httptest.NewRequest(http.MethodGet, "/.well-known/webfinger?resource=ACCT:Archive@archive.example.org", nil))
	if recWF.Code != http.StatusOK {
		t.Fatalf("webfinger status=%d body=%s", recWF.Code, recWF.Body.String())
	}
	if ct := recWF.Header().Get("Content-Type"); ct != syndicate.WebFingerContentType {
		t.Fatalf("expected Content-Type %q, got %q", syndicate.WebFingerContentType, ct)
	}
	wfETag := recWF.Header().Get("ETag")
	if wfETag == "" {
		t.Fatal("expected ETag on WebFinger response")
	}
	if !strings.Contains(recWF.Body.String(), `"https://archive.example.org/ap/actor"`) {
		t.Fatalf("unexpected WebFinger body: %s", recWF.Body.String())
	}

	reqWF304 := httptest.NewRequest(http.MethodGet, "/.well-known/webfinger?resource=acct:archive@archive.example.org", nil)
	reqWF304.Header.Set("If-None-Match", wfETag)
	recWF304 := httptest.NewRecorder()
	h.ServeHTTP(recWF304, reqWF304)
	if recWF304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified on matching WebFinger ETag, got %d", recWF304.Code)
	}

	// 2. /ap/actor: application/activity+json, publicKey included, ETag/304, HEAD.
	recActor := httptest.NewRecorder()
	h.ServeHTTP(recActor, httptest.NewRequest(http.MethodGet, "/ap/actor", nil))
	if recActor.Code != http.StatusOK {
		t.Fatalf("actor status=%d body=%s", recActor.Code, recActor.Body.String())
	}
	if ct := recActor.Header().Get("Content-Type"); ct != syndicate.ActivityPubContentType {
		t.Fatalf("expected Content-Type %q, got %q", syndicate.ActivityPubContentType, ct)
	}
	actorETag := recActor.Header().Get("ETag")
	if actorETag == "" {
		t.Fatal("expected ETag on /ap/actor")
	}
	var actorDoc map[string]any
	if err := json.Unmarshal(recActor.Body.Bytes(), &actorDoc); err != nil {
		t.Fatalf("decode actor JSON: %v", err)
	}
	if actorDoc["id"] != "https://archive.example.org/ap/actor" || actorDoc["type"] != "Service" {
		t.Fatalf("unexpected actor doc: %+v", actorDoc)
	}
	if _, ok := actorDoc["publicKey"]; !ok {
		t.Fatal("expected publicKey in actor doc")
	}

	reqActor304 := httptest.NewRequest(http.MethodGet, "/ap/actor", nil)
	reqActor304.Header.Set("If-None-Match", actorETag)
	recActor304 := httptest.NewRecorder()
	h.ServeHTTP(recActor304, reqActor304)
	if recActor304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 on /ap/actor, got %d", recActor304.Code)
	}

	// 3. /ap/outbox: OrderedCollection + ?page=1 OrderedCollectionPage + invalid page 400 + ETag/304.
	recOutbox := httptest.NewRecorder()
	h.ServeHTTP(recOutbox, httptest.NewRequest(http.MethodGet, "/ap/outbox", nil))
	if recOutbox.Code != http.StatusOK {
		t.Fatalf("outbox status=%d body=%s", recOutbox.Code, recOutbox.Body.String())
	}
	if ct := recOutbox.Header().Get("Content-Type"); ct != syndicate.ActivityPubContentType {
		t.Fatalf("expected Content-Type %q, got %q", syndicate.ActivityPubContentType, ct)
	}
	var col struct {
		Type       string `json:"type"`
		TotalItems int    `json:"totalItems"`
		First      string `json:"first"`
	}
	if err := json.Unmarshal(recOutbox.Body.Bytes(), &col); err != nil {
		t.Fatal(err)
	}
	if col.Type != "OrderedCollection" || col.TotalItems != 1 || !strings.HasSuffix(col.First, "/ap/outbox?page=1") {
		t.Fatalf("unexpected outbox collection: %+v", col)
	}

	recPage1 := httptest.NewRecorder()
	h.ServeHTTP(recPage1, httptest.NewRequest(http.MethodGet, "/ap/outbox?page=1", nil))
	if recPage1.Code != http.StatusOK {
		t.Fatalf("outbox page 1 status=%d body=%s", recPage1.Code, recPage1.Body.String())
	}
	if !strings.Contains(recPage1.Body.String(), "Qwen/Qwen3-32B") || strings.Contains(recPage1.Body.String(), "user/Tier2-Only") {
		t.Fatalf("unexpected outbox page 1 contents: %s", recPage1.Body.String())
	}
	page1ETag := recPage1.Header().Get("ETag")
	reqPage1304 := httptest.NewRequest(http.MethodGet, "/ap/outbox?page=1", nil)
	reqPage1304.Header.Set("If-None-Match", page1ETag)
	recPage1304 := httptest.NewRecorder()
	h.ServeHTTP(recPage1304, reqPage1304)
	if recPage1304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 on /ap/outbox?page=1, got %d", recPage1304.Code)
	}

	recBadPage := httptest.NewRecorder()
	h.ServeHTTP(recBadPage, httptest.NewRequest(http.MethodGet, "/ap/outbox?page=0", nil))
	if recBadPage.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for ?page=0, got %d", recBadPage.Code)
	}

	// 4. /ap/inbox: strictly read-only 405 Method Not Allowed on POST (and GET), 204 on OPTIONS.
	recInboxPost := httptest.NewRecorder()
	h.ServeHTTP(recInboxPost, httptest.NewRequest(http.MethodPost, "/ap/inbox", strings.NewReader(`{"type":"Follow"}`)))
	if recInboxPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on POST /ap/inbox, got %d (%s)", recInboxPost.Code, recInboxPost.Body.String())
	}
	if ct := recInboxPost.Header().Get("Content-Type"); ct != syndicate.ActivityPubContentType {
		t.Fatalf("expected ActivityPub Content-Type on inbox 405, got %q", ct)
	}
	if allow := recInboxPost.Header().Get("Allow"); allow != "OPTIONS" {
		t.Fatalf("expected Allow: OPTIONS on inbox 405, got %q", allow)
	}

	recInboxOpt := httptest.NewRecorder()
	h.ServeHTTP(recInboxOpt, httptest.NewRequest(http.MethodOptions, "/ap/inbox", nil))
	if recInboxOpt.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on OPTIONS /ap/inbox, got %d", recInboxOpt.Code)
	}
}

func TestWave2WellKnownDIDDocumentAndETag(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	multikey := "zQ3shokFTS3brHcDQrn82RUDfCZESWL1ZdCEJwekUDPQiYBme"
	h := buildRouter(store, "", apiConfig{
		publicURL:     "https://openface.co",
		atprotoHandle: "archive.openface.co",
		atprotoPDS:    "https://bsky.social",
		atprotoKey:    multikey,
		upstreamHF:    "https://huggingface.co",
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/did.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("did.json status=%d body=%s", rec.Code, rec.Body.String())
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag on /.well-known/did.json")
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["id"] != "did:web:openface.co" {
		t.Fatalf("unexpected did id: %v", doc["id"])
	}
	akas, _ := doc["alsoKnownAs"].([]any)
	if len(akas) != 1 || akas[0] != "at://archive.openface.co" {
		t.Fatalf("unexpected alsoKnownAs: %+v", doc["alsoKnownAs"])
	}
	if _, ok := doc["verificationMethod"]; !ok {
		t.Fatal("expected verificationMethod in did.json")
	}
	if _, ok := doc["service"]; !ok {
		t.Fatal("expected PDS service in did.json")
	}

	req304 := httptest.NewRequest(http.MethodGet, "/.well-known/did.json", nil)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 on /.well-known/did.json, got %d", rec304.Code)
	}

	// POST must be rejected with 405.
	recPost := httptest.NewRecorder()
	h.ServeHTTP(recPost, httptest.NewRequest(http.MethodPost, "/.well-known/did.json", nil))
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /.well-known/did.json, got %d", recPost.Code)
	}
}

func TestWave2CatalogSnapshotTorrentDHTCachingSingleflightAndMirrorKeyless(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	trusted := map[string]bool{pubHex: true}

	// Test loadWitnessPrivateKeyFile for both 64-byte full key and 32-byte seed hex.
	keyDir := t.TempDir()
	fullKeyPath := filepath.Join(keyDir, "witness.hex")
	seedKeyPath := filepath.Join(keyDir, "witness_seed.hex")
	if err := os.WriteFile(fullKeyPath, []byte(hex.EncodeToString(priv)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seedKeyPath, []byte(hex.EncodeToString(priv.Seed())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loadedFull, err := loadWitnessPrivateKeyFile(fullKeyPath)
	if err != nil || !bytes.Equal(loadedFull, priv) {
		t.Fatalf("loadWitnessPrivateKeyFile(full) failed: err=%v", err)
	}
	loadedSeed, err := loadWitnessPrivateKeyFile(seedKeyPath)
	if err != nil || !bytes.Equal(loadedSeed, priv) {
		t.Fatalf("loadWitnessPrivateKeyFile(seed) failed: err=%v", err)
	}

	cfg := apiConfig{
		publicURL:        "https://openface.co",
		trustedWitnesses: trusted,
		witnessPrivKey:   loadedFull,
		upstreamHF:       "https://huggingface.co",
	}
	wave2Svc := newWave2Service(context.Background(), store, cfg)
	cfg.wave2 = wave2Svc
	h := buildRouter(store, "", cfg)

	// 1. Empty catalog returns 404 cleanly.
	recEmpty := httptest.NewRecorder()
	h.ServeHTTP(recEmpty, httptest.NewRequest(http.MethodGet, "/api/v1/dht/catalog", nil))
	if recEmpty.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for empty catalog dht endpoint, got %d", recEmpty.Code)
	}

	// 2. Add a verified entry -> concurrent requests coalesce via singleflight (exactly 1 build!).
	m1, t1 := makeSignedWave2ManifestAndTorrent(t, "model", "Qwen/Qwen3-32B", strings.Repeat("1", 40), 0, priv)
	if _, err := store.UpsertManifest(m1, t1); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan string, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			target := "/api/v1/dht/catalog"
			if idx%2 == 1 {
				target = "/api/v1/snapshot/catalog.torrent"
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
			if rec.Code != http.StatusOK {
				errs <- target + " status=" + rec.Result().Status
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
	if got := wave2Svc.bundleBuildCount.Load(); got != 1 {
		t.Fatalf("expected singleflight bundleBuildCount=1 across 16 concurrent reads, got %d", got)
	}

	// 3. Verify GET /api/v1/dht/catalog payload, signature, and ETag/304.
	recDHT := httptest.NewRecorder()
	h.ServeHTTP(recDHT, httptest.NewRequest(http.MethodGet, "/api/v1/dht/catalog", nil))
	if recDHT.Code != http.StatusOK {
		t.Fatalf("dht/catalog status=%d body=%s", recDHT.Code, recDHT.Body.String())
	}
	dhtETag := recDHT.Header().Get("ETag")
	if dhtETag == "" || strings.HasPrefix(dhtETag, "W/") {
		t.Fatalf("expected strong ETag on /api/v1/dht/catalog, got %q", dhtETag)
	}
	var dhtResp catalogDHTResponse
	if err := json.Unmarshal(recDHT.Body.Bytes(), &dhtResp); err != nil {
		t.Fatal(err)
	}
	if !dhtResp.Signed || dhtResp.DHTRecord == nil || dhtResp.EntryCount != 1 {
		t.Fatalf("unexpected dht catalog response: %+v", dhtResp)
	}
	payload, _, err := syndicate.VerifyCatalogDHTRecord(dhtResp.DHTRecord, trusted)
	if err != nil {
		t.Fatalf("VerifyCatalogDHTRecord failed: %v", err)
	}
	if payload.InfoHashV2 != dhtResp.InfoHashV2 || payload.EntryCount != 1 {
		t.Fatalf("DHT payload mismatch: %+v vs %+v", payload, dhtResp)
	}

	reqDHT304 := httptest.NewRequest(http.MethodGet, "/api/v1/dht/catalog", nil)
	reqDHT304.Header.Set("If-None-Match", dhtETag)
	recDHT304 := httptest.NewRecorder()
	h.ServeHTTP(recDHT304, reqDHT304)
	if recDHT304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 on /api/v1/dht/catalog, got %d", recDHT304.Code)
	}

	// 4. Verify GET /api/v1/snapshot/catalog.torrent bytes, Content-Type, infohashes, and ETag/304.
	recTor := httptest.NewRecorder()
	h.ServeHTTP(recTor, httptest.NewRequest(http.MethodGet, "/api/v1/snapshot/catalog.torrent", nil))
	if recTor.Code != http.StatusOK {
		t.Fatalf("catalog.torrent status=%d", recTor.Code)
	}
	if ct := recTor.Header().Get("Content-Type"); ct != "application/x-bittorrent" {
		t.Fatalf("expected application/x-bittorrent, got %q", ct)
	}
	torETag := recTor.Header().Get("ETag")
	if torETag != `"`+dhtResp.InfoHashV2+`"` {
		t.Fatalf("expected strong ETag matching infohash_v2 %q, got %q", dhtResp.InfoHashV2, torETag)
	}
	gotV1, gotV2, err := torrentpack.VerifyTorrentInfoHashes(recTor.Body.Bytes())
	if err != nil || gotV1 != dhtResp.InfoHashV1 || gotV2 != dhtResp.InfoHashV2 {
		t.Fatalf("VerifyTorrentInfoHashes mismatch: got=%s/%s want=%s/%s err=%v", gotV1, gotV2, dhtResp.InfoHashV1, dhtResp.InfoHashV2, err)
	}

	reqTor304 := httptest.NewRequest(http.MethodGet, "/api/v1/snapshot/catalog.torrent", nil)
	reqTor304.Header.Set("If-None-Match", torETag)
	recTor304 := httptest.NewRecorder()
	h.ServeHTTP(recTor304, reqTor304)
	if recTor304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 on /api/v1/snapshot/catalog.torrent, got %d", recTor304.Code)
	}

	// 5. Verify WebSeed catalog.jsonl.gz endpoint decompresses & verifies against trusted witness
	//    AND supports RFC 7233 Range / 206 Partial Content for BEP-19 WebSeed clients!
	recGZ := httptest.NewRecorder()
	h.ServeHTTP(recGZ, httptest.NewRequest(http.MethodGet, "/api/v1/snapshot/openface-catalog-snapshot/catalog.jsonl.gz", nil))
	if recGZ.Code != http.StatusOK {
		t.Fatalf("catalog.jsonl.gz status=%d", recGZ.Code)
	}
	fullGZ := recGZ.Body.Bytes()
	verifiedEntries, rejected, err := syndicate.VerifyCatalogSnapshotGZ(fullGZ, trusted)
	if err != nil || len(verifiedEntries) != 1 || rejected != 0 {
		t.Fatalf("VerifyCatalogSnapshotGZ failed: verified=%d rejected=%d err=%v", len(verifiedEntries), rejected, err)
	}
	reqRange := httptest.NewRequest(http.MethodGet, "/api/v1/snapshot/openface-catalog-snapshot/catalog.jsonl.gz", nil)
	reqRange.Header.Set("Range", "bytes=0-31")
	recRange := httptest.NewRecorder()
	h.ServeHTTP(recRange, reqRange)
	if recRange.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content for Range request on catalog.jsonl.gz, got %d", recRange.Code)
	}
	if !strings.HasPrefix(recRange.Header().Get("Content-Range"), "bytes 0-31/") {
		t.Fatalf("unexpected Content-Range header: %q", recRange.Header().Get("Content-Range"))
	}
	if len(fullGZ) >= 32 && !bytes.Equal(recRange.Body.Bytes(), fullGZ[:32]) {
		t.Fatalf("206 Partial Content slice mismatch (got %d bytes)", recRange.Body.Len())
	}
	// Direct /api/v1/snapshot/catalog.jsonl.gz alias must serve identical bytes (Issue #47).
	recAlias := httptest.NewRecorder()
	h.ServeHTTP(recAlias, httptest.NewRequest(http.MethodGet, "/api/v1/snapshot/catalog.jsonl.gz", nil))
	if recAlias.Code != http.StatusOK || !bytes.Equal(recAlias.Body.Bytes(), fullGZ) {
		t.Fatalf("direct /api/v1/snapshot/catalog.jsonl.gz alias mismatch: status=%d len=%d want=%d", recAlias.Code, recAlias.Body.Len(), len(fullGZ))
	}

	// 6. Read-only keyless mirror serves clean bundle (and attaches verified pre-signed DHT record if provided).
	mirrorCfg := apiConfig{
		publicURL:           "https://mirror.example.org",
		readOnly:            true,
		trustedWitnesses:    trusted,
		presignedCatalogDHT: dhtResp.DHTRecord,
		upstreamHF:          "https://huggingface.co",
	}
	hMirror := buildRouter(store, "", mirrorCfg)
	recMirror := httptest.NewRecorder()
	hMirror.ServeHTTP(recMirror, httptest.NewRequest(http.MethodGet, "/api/v1/dht/catalog", nil))
	if recMirror.Code != http.StatusOK {
		t.Fatalf("mirror dht/catalog status=%d body=%s", recMirror.Code, recMirror.Body.String())
	}
	var mirrorResp catalogDHTResponse
	if err := json.Unmarshal(recMirror.Body.Bytes(), &mirrorResp); err != nil {
		t.Fatal(err)
	}
	if !mirrorResp.Signed || mirrorResp.DHTRecord == nil || mirrorResp.InfoHashV2 != dhtResp.InfoHashV2 {
		t.Fatalf("expected mirror to attach verified pre-signed DHT record cleanly: %+v", mirrorResp)
	}

	// Pure keyless mirror without pre-signed record also succeeds cleanly with signed=false.
	hKeyless := buildRouter(store, "", apiConfig{
		publicURL:  "https://keyless.example.org",
		readOnly:   true,
		upstreamHF: "https://huggingface.co",
	})
	recKeyless := httptest.NewRecorder()
	hKeyless.ServeHTTP(recKeyless, httptest.NewRequest(http.MethodGet, "/api/v1/dht/catalog", nil))
	if recKeyless.Code != http.StatusOK {
		t.Fatalf("keyless mirror dht/catalog status=%d", recKeyless.Code)
	}
	var keylessResp catalogDHTResponse
	if err := json.Unmarshal(recKeyless.Body.Bytes(), &keylessResp); err != nil {
		t.Fatal(err)
	}
	if keylessResp.Signed || keylessResp.DHTRecord != nil || keylessResp.InfoHashV2 != dhtResp.InfoHashV2 {
		t.Fatalf("unexpected keyless mirror response: %+v", keylessResp)
	}

	// 7. Catalog mutation bumps CatalogVersion() and rebuilds with a higher seq & new ETag.
	m2, t2 := makeSignedWave2ManifestAndTorrent(t, "model", "Qwen/Qwen3-8B", strings.Repeat("2", 40), 0, priv)
	if _, err := store.UpsertManifest(m2, t2); err != nil {
		t.Fatal(err)
	}
	recDHT2 := httptest.NewRecorder()
	h.ServeHTTP(recDHT2, httptest.NewRequest(http.MethodGet, "/api/v1/dht/catalog", nil))
	if recDHT2.Code != http.StatusOK {
		t.Fatalf("dht/catalog after mutation status=%d", recDHT2.Code)
	}
	var dhtResp2 catalogDHTResponse
	if err := json.Unmarshal(recDHT2.Body.Bytes(), &dhtResp2); err != nil {
		t.Fatal(err)
	}
	if dhtResp2.EntryCount != 2 || dhtResp2.DHTRecord.Seq <= dhtResp.DHTRecord.Seq {
		t.Fatalf("expected updated bundle with count=2 and monotonic seq > %d, got %+v", dhtResp.DHTRecord.Seq, dhtResp2)
	}
	if recDHT2.Header().Get("ETag") == dhtETag {
		t.Fatal("expected ETag to change after catalog mutation")
	}
}

func TestWave2WebhooksDispatchHMACDedupOnionIsolationAndSSRFRejection(t *testing.T) {
	// 1. SSRF rejection in parseWebhookURLsCSV (production allowInsecureLocal=false).
	blockedURLs := []string{
		"http://hooks.example.org/openface",
		"https://127.0.0.1/hook",
		"https://[::1]/hook",
		"https://localhost/hook",
		"https://169.254.169.254/latest/meta-data",
		"https://10.0.0.5/hook",
		"https://metadata.google.internal/v1",
		"https://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/hook",
	}
	for _, bad := range blockedURLs {
		if _, err := parseWebhookURLsCSV(bad, false); err == nil {
			t.Errorf("SECURITY: parseWebhookURLsCSV accepted blocked SSRF URL %q", bad)
		}
	}

	// 2. Live dispatch test for archive.verified (Tier-0 only) + archive.rescued + HMAC + dedup.
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(pub): true}
	secret := "wave2-webhook-hmac-secret-test"
	dedupPath := filepath.Join(t.TempDir(), "webhook_dedup.json")

	type receivedHook struct {
		Event    string
		Delivery string
		Sig      string
		Body     []byte
		Payload  syndicate.WebhookEvent
	}
	var mu sync.Mutex
	var received []receivedHook
	var callCount atomic.Int32

	mockClient := &http.Client{
		Transport: wave2RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			callCount.Add(1)
			raw, _ := io.ReadAll(r.Body)
			var ev syndicate.WebhookEvent
			_ = json.Unmarshal(raw, &ev)
			mu.Lock()
			received = append(received, receivedHook{
				Event:    r.Header.Get(syndicate.HeaderWebhookEvent),
				Delivery: r.Header.Get(syndicate.HeaderWebhookDelivery),
				Sig:      r.Header.Get(syndicate.HeaderWebhookSignature),
				Body:     raw,
				Payload:  ev,
			})
			mu.Unlock()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
			}, nil
		}),
	}

	cfg := apiConfig{
		dataDir:          t.TempDir(),
		publicURL:        "https://openface.co",
		trustedWitnesses: trusted,
		publishToken:     "pub-secret",
		upstreamHF:       "https://huggingface.co",
		webhookURLs:      []string{"https://hooks.example.org/openface"},
		webhookSecret:    secret,
		webhookDedupFile: dedupPath,
		webhookHTTPClient: mockClient,
	}
	wave2Svc := newWave2Service(context.Background(), store, cfg)
	cfg.wave2 = wave2Svc
	h := buildRouter(store, "", cfg)

	// Publish a Tier-0 verified archive -> MUST fire archive.verified with valid HMAC-SHA256.
	m0, t0 := makeSignedWave2ManifestAndTorrent(t, "model", "Qwen/Qwen3-32B", strings.Repeat("a", 40), 0, priv)
	postManifest := func(m manifest.Manifest, tb []byte) {
		t.Helper()
		bodyBytes, _ := json.Marshal(map[string]any{
			"manifest":       m,
			"torrent_base64": base64.StdEncoding.EncodeToString(tb),
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/repos", bytes.NewReader(bodyBytes))
		req.Header.Set("Authorization", "Bearer pub-secret")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /api/v1/repos status=%d body=%s", rec.Code, rec.Body.String())
		}
	}

	postManifest(m0, t0)
	// Duplicate publish of identical Tier-0 archive -> deduper MUST suppress second delivery!
	postManifest(m0, t0)
	// Publish a Tier-2 archive -> MUST NOT trigger archive.verified!
	m2, t2 := makeSignedWave2ManifestAndTorrent(t, "model", "org/Tier2-Skip", strings.Repeat("b", 40), 2, priv)
	postManifest(m2, t2)

	// Wait for the in-flight archive.verified delivery without closing the webhook service,
	// because WaitWebhooks() now permanently closes further enqueues for graceful shutdown.
	deadline := time.Now().Add(5 * time.Second)
	for wave2Svc.webhookPending.Load() > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if pending := wave2Svc.webhookPending.Load(); pending != 0 {
		t.Fatalf("timed out waiting for archive.verified webhook delivery (pending=%d)", pending)
	}

	mu.Lock()
	if len(received) != 1 {
		mu.Unlock()
		t.Fatalf("expected exactly 1 archive.verified webhook delivery (deduped + Tier-0 only), got %d", len(received))
	}
	first := received[0]
	mu.Unlock()

	if first.Event != syndicate.WebhookEventArchiveVerified {
		t.Fatalf("expected event %q, got %q", syndicate.WebhookEventArchiveVerified, first.Event)
	}
	if first.Payload.RepoID != "Qwen/Qwen3-32B" || first.Delivery != first.Payload.EventID {
		t.Fatalf("unexpected webhook payload: %+v", first.Payload)
	}
	if !syndicate.VerifyWebhookSignature(secret, first.Body, first.Sig) {
		t.Fatalf("HMAC-SHA256 webhook signature failed verification: sig=%q", first.Sig)
	}

	// Trigger canary RESCUED confirmation -> MUST fire archive.rescued!
	canaryClient := &http.Client{
		Transport: wave2RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"error":"Repository not found"}`)),
			}, nil
		}),
	}
	canaryOpts := canaryOptions{
		onRescued: wave2Svc.NotifyArchiveRescued,
	}
	tStart := time.Now().UTC()
	for i := 0; i < catalog.CanaryMinConfirmations; i++ {
		ts := tStart.Add(time.Duration(i) * (catalog.CanaryMinConfirmSpan + time.Minute))
		if _, _, _, err := processCanaryCheck(context.Background(), canaryClient, store, "https://huggingface.co", "model", "Qwen/Qwen3-32B", canaryOpts, nil, ts); err != nil {
			t.Fatalf("processCanaryCheck(%d): %v", i, err)
		}
	}
	wave2Svc.WaitWebhooks()

	mu.Lock()
	if len(received) != 2 {
		mu.Unlock()
		t.Fatalf("expected 2 total webhook deliveries (verified + rescued), got %d", len(received))
	}
	second := received[1]
	mu.Unlock()

	if second.Event != syndicate.WebhookEventArchiveRescued || !second.Payload.Rescued {
		t.Fatalf("expected archive.rescued webhook with rescued=true, got event=%q payload=%+v", second.Event, second.Payload)
	}
	if !syndicate.VerifyWebhookSignature(secret, second.Body, second.Sig) {
		t.Fatalf("HMAC-SHA256 signature invalid on archive.rescued")
	}

	// 3. Strict .onion & read-only isolation: ZERO outbound webhook calls allowed!
	var leakedCalls atomic.Int32
	leakDetectClient := &http.Client{
		Transport: wave2RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			leakedCalls.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
		}),
	}
	isoCases := []struct {
		name string
		cfg  apiConfig
	}{
		{
			name: "onionMode flag",
			cfg: apiConfig{
				publicURL:         "https://openface.co",
				onionMode:         true,
				webhookURLs:       []string{"https://hooks.example.org/openface"},
				webhookSecret:     secret,
				webhookHTTPClient: leakDetectClient,
			},
		},
		{
			name: ".onion publicURL",
			cfg: apiConfig{
				publicURL:         "http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion",
				webhookURLs:       []string{"https://hooks.example.org/openface"},
				webhookSecret:     secret,
				webhookHTTPClient: leakDetectClient,
			},
		},
		{
			name: "readOnly mirror",
			cfg: apiConfig{
				publicURL:         "https://mirror.example.org",
				readOnly:          true,
				webhookURLs:       []string{"https://hooks.example.org/openface"},
				webhookSecret:     secret,
				webhookHTTPClient: leakDetectClient,
			},
		},
		{
			name: "empty signing secret",
			cfg: apiConfig{
				publicURL:         "https://openface.co",
				webhookURLs:       []string{"https://hooks.example.org/openface"},
				webhookSecret:     "",
				webhookHTTPClient: leakDetectClient,
			},
		},
	}

	entryForTest := catalog.Entry{
		Manifest:       m0,
		HasTorrentBlob: true,
		UpstreamStatus: catalog.UpstreamDeleted,
	}
	for _, tc := range isoCases {
		svc := newWave2Service(context.Background(), store, tc.cfg)
		if svc.webhookEnabled {
			t.Fatalf("SECURITY (%s): webhookEnabled must be false", tc.name)
		}
		svc.NotifyArchiveVerified(entryForTest)
		svc.NotifyArchiveRescued(entryForTest)
		svc.WaitWebhooks()
	}
	if leaked := leakedCalls.Load(); leaked != 0 {
		t.Fatalf("SECURITY: %d clearnet webhook call(s) leaked from isolated/onion/read-only instances!", leaked)
	}
}

func TestWave2RateLimits(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := apiConfig{
		publicURL:  "https://openface.co",
		upstreamHF: "https://huggingface.co",
	}
	svc := newWave2Service(context.Background(), store, cfg)
	svc.wellKnownLimit = newRateLimiter(2, time.Minute)
	svc.inboxLimit = newRateLimiter(2, time.Minute)
	cfg.wave2 = svc
	h := buildRouter(store, "", cfg)

	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/did.json", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("call %d expected 200, got %d", i, rec.Code)
		}
	}
	rec429 := httptest.NewRecorder()
	h.ServeHTTP(rec429, httptest.NewRequest(http.MethodGet, "/.well-known/did.json", nil))
	if rec429.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after rate limit exceeded, got %d", rec429.Code)
	}

	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/ap/inbox", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("inbox call %d expected 405, got %d", i, rec.Code)
		}
	}
	recInbox429 := httptest.NewRecorder()
	h.ServeHTTP(recInbox429, httptest.NewRequest(http.MethodPost, "/ap/inbox", nil))
	if recInbox429.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on inbox rate limit, got %d", recInbox429.Code)
	}
}

// Sanity check that presigned catalog DHT record signed by an UNTRUSTED key is NOT attached on mirrors.
func TestWave2MirrorRejectsUntrustedPresignedCatalogDHT(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	trustedPub, trustedPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, roguePriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	m, tb := makeSignedWave2ManifestAndTorrent(t, "model", "Qwen/Qwen3-32B", strings.Repeat("c", 40), 0, trustedPriv)
	if _, err := store.UpsertManifest(m, tb); err != nil {
		t.Fatal(err)
	}
	entries := listVerifiedCatalogEntries(store)
	rogueBundle, err := syndicate.BuildCatalogTorrentBundle(entries, "https://openface.co", roguePriv, time.Now().UTC().Unix(), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	var rogueRec *dhtkeep.Record = rogueBundle.DHTRecord
	h := buildRouter(store, "", apiConfig{
		publicURL:           "https://mirror.example.org",
		readOnly:            true,
		trustedWitnesses:    map[string]bool{hex.EncodeToString(trustedPub): true},
		presignedCatalogDHT: rogueRec,
		upstreamHF:          "https://huggingface.co",
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/dht/catalog", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	var resp catalogDHTResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Signed || resp.DHTRecord != nil {
		t.Fatalf("SECURITY: mirror attached an untrusted pre-signed BEP-44 catalog record: %+v", resp)
	}

	// Fail-closed check: when trustedWitnesses is empty, matchingPresignedCatalogDHT MUST return nil!
	hNoTrust := buildRouter(store, "", apiConfig{
		publicURL:           "https://mirror.example.org",
		readOnly:            true,
		trustedWitnesses:    nil,
		presignedCatalogDHT: rogueRec,
		upstreamHF:          "https://huggingface.co",
	})
	recNoTrust := httptest.NewRecorder()
	hNoTrust.ServeHTTP(recNoTrust, httptest.NewRequest(http.MethodGet, "/api/v1/dht/catalog", nil))
	if recNoTrust.Code != http.StatusOK {
		t.Fatalf("no-trust status=%d", recNoTrust.Code)
	}
	var respNoTrust catalogDHTResponse
	if err := json.Unmarshal(recNoTrust.Body.Bytes(), &respNoTrust); err != nil {
		t.Fatal(err)
	}
	if respNoTrust.Signed || respNoTrust.DHTRecord != nil {
		t.Fatalf("SECURITY: matchingPresignedCatalogDHT failed open with empty trustedWitnesses: %+v", respNoTrust)
	}
}

func TestWave2ConcurrentWebhookInflightDedup(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	m, tb := makeSignedWave2ManifestAndTorrent(t, "model", "Qwen/Concurrent-Webhook", strings.Repeat("d", 40), 0, priv)
	entry, err := store.UpsertManifest(m, tb)
	if err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	slowClient := &http.Client{
		Transport: wave2RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			time.Sleep(120 * time.Millisecond)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("ok")),
			}, nil
		}),
	}
	svc := newWave2Service(context.Background(), store, apiConfig{
		dataDir:           t.TempDir(),
		publicURL:         "https://openface.co",
		webhookURLs:       []string{"https://hooks.example.org/slow-dedup"},
		webhookSecret:     "whsec_concurrent_test",
		webhookHTTPClient: slowClient,
	})

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc.NotifyArchiveVerified(*entry)
		}()
	}
	wg.Wait()
	svc.WaitWebhooks()

	if got := calls.Load(); got != 1 {
		t.Fatalf("expected strictly 1 webhook delivery across 10 concurrent notifications, got %d", got)
	}
}

func TestIsOnionURLOrHostEdgeCases(t *testing.T) {
	v3 := manifest.DefaultTorOnionHost
	for _, wantTrue := range []string{
		v3,
		strings.ToUpper(v3),
		v3 + ".",
		v3 + ":80",
		v3 + ".:80",
		v3 + "/api/v1/repos",
		v3 + ".:8080/path?x=1",
		"//" + v3 + "/path",
		"http://" + v3,
		"https://" + strings.ToUpper(v3) + ".:443/ap/actor",
		"http://" + v3 + ":badport/path",
	} {
		if !isOnionURLOrHost(wantTrue) {
			t.Errorf("SECURITY: isOnionURLOrHost(%q) = false, want true", wantTrue)
		}
	}
	for _, wantFalse := range []string{
		"",
		"   ",
		"https://openface.co",
		"openface.co:443",
		"https://openface.co/" + v3,
		"openface.co/" + v3,
		"https://" + v3 + ".evil.example",
		"http://127.0.0.1:8080",
	} {
		if isOnionURLOrHost(wantFalse) {
			t.Errorf("isOnionURLOrHost(%q) = true, want false", wantFalse)
		}
	}
}

func TestOutboxCacheDoesNotRegressVersion(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	m1, tb1 := makeSignedWave2ManifestAndTorrent(t, "model", "Qwen/Outbox-Ver1", strings.Repeat("1", 40), 0, priv)
	if _, err := store.UpsertManifest(m1, tb1); err != nil {
		t.Fatal(err)
	}
	svc := newWave2Service(context.Background(), store, apiConfig{
		publicURL:  "https://openface.co",
		upstreamHF: "https://huggingface.co",
	})

	// Simulate a newer version already cached while an older version's build finishes late:
	// pre-populate outboxVer ahead of store.CatalogVersion().
	curVer := store.CatalogVersion()
	futureVer := curVer + 5
	sentinel := cachedOutboxPage{body: []byte(`{"sentinel":true}`), etag: `"future"`}
	svc.outboxMu.Lock()
	svc.outboxVer = futureVer
	svc.outboxCache = map[int]cachedOutboxPage{1: sentinel}
	svc.outboxMu.Unlock()

	// getOrBuildOutbox runs at curVer (< futureVer); it MUST return valid data for the caller
	// WITHOUT regressing s.outboxVer or wiping s.outboxCache[1]!
	if _, err := svc.getOrBuildOutbox(1); err != nil {
		t.Fatalf("getOrBuildOutbox: %v", err)
	}
	svc.outboxMu.Lock()
	gotVer := svc.outboxVer
	gotPage := svc.outboxCache[1]
	svc.outboxMu.Unlock()
	if gotVer != futureVer || gotPage.etag != sentinel.etag {
		t.Fatalf("outbox cache regressed from ver=%d etag=%q to ver=%d etag=%q", futureVer, sentinel.etag, gotVer, gotPage.etag)
	}
}

func TestActivityPubOutboxCacheNotStarvedByOutOfRangePages(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	// Populate 3 eligible Tier-0 entries + 2 ineligible Tier-1 entries.
	for i := 0; i < 3; i++ {
		m, tb := makeSignedWave2ManifestAndTorrent(t, "model", fmt.Sprintf("Qwen/Outbox-Tier0-%d", i), strings.Repeat(fmt.Sprintf("%x", i+1), 40), 0, priv)
		if _, err := store.UpsertManifest(m, tb); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		m, tb := makeSignedWave2ManifestAndTorrent(t, "model", fmt.Sprintf("Org/Outbox-Tier1-%d", i), strings.Repeat(fmt.Sprintf("%x", i+7), 40), 1, priv)
		if _, err := store.UpsertManifest(m, tb); err != nil {
			t.Fatal(err)
		}
	}

	svc := newWave2Service(context.Background(), store, apiConfig{
		publicURL:  "https://openface.co",
		upstreamHF: "https://huggingface.co",
	})

	// 1. Attack BEFORE cache warm-up: 100 requests to ?page=50001..50100 MUST NOT pollute
	//    outboxCache and MUST scan the catalog at most once for this CatalogVersion!
	for p := 50001; p <= 50100; p++ {
		got, err := svc.getOrBuildOutbox(p)
		if err != nil {
			t.Fatalf("getOrBuildOutbox(%d): %v", p, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(got.body, &doc); err != nil {
			t.Fatalf("unmarshal out-of-range page %d: %v", p, err)
		}
		if doc["type"] != "OrderedCollectionPage" || int(doc["totalItems"].(float64)) != 3 {
			t.Fatalf("unexpected out-of-range page %d doc: %s", p, string(got.body))
		}
		if items, ok := doc["orderedItems"].([]any); !ok || len(items) != 0 {
			t.Fatalf("expected empty orderedItems on out-of-range page %d, got %v", p, doc["orderedItems"])
		}
		if doc["prev"] != "https://openface.co/ap/outbox?page=1" {
			t.Fatalf("expected prev=page=1 on out-of-range page %d, got %v", p, doc["prev"])
		}
		if p == 50001 {
			// Verify byte-for-byte parity with syndicate.BuildOutboxCollection.
			want, werr := syndicate.BuildOutboxCollection(svc.apCfg, listVerifiedCatalogEntries(store), p)
			if werr != nil {
				t.Fatal(werr)
			}
			if !bytes.Equal(got.body, want) {
				t.Fatalf("empty outbox page mismatch:\ngot:  %s\nwant: %s", string(got.body), string(want))
			}
		}
	}

	if scans := svc.outboxScanCount.Load(); scans != 1 {
		t.Fatalf("expected strictly 1 catalog scan across 100 out-of-range pages, got %d", scans)
	}
	svc.outboxMu.Lock()
	if len(svc.outboxCache) != 0 {
		t.Fatalf("SECURITY: out-of-range pages polluted outboxCache with %d entries", len(svc.outboxCache))
	}
	svc.outboxMu.Unlock()

	// 2. Legitimate page=0 and page=1 are cached cleanly without any additional catalog scan!
	p0, err := svc.getOrBuildOutbox(0)
	if err != nil {
		t.Fatalf("getOrBuildOutbox(0): %v", err)
	}
	p1, err := svc.getOrBuildOutbox(1)
	if err != nil {
		t.Fatalf("getOrBuildOutbox(1): %v", err)
	}
	if scans := svc.outboxScanCount.Load(); scans != 1 {
		t.Fatalf("expected page=0 and page=1 to reuse cached eligible entries (1 scan), got %d", scans)
	}

	// 3. Another 100 out-of-range requests MUST NOT evict or starve page=0 or page=1!
	for p := 50001; p <= 50100; p++ {
		if _, err := svc.getOrBuildOutbox(p); err != nil {
			t.Fatalf("second sweep getOrBuildOutbox(%d): %v", p, err)
		}
	}
	svc.outboxMu.Lock()
	cached0, has0 := svc.outboxCache[0]
	cached1, has1 := svc.outboxCache[1]
	cacheSize := len(svc.outboxCache)
	svc.outboxMu.Unlock()
	if !has0 || !has1 || cached0.etag != p0.etag || cached1.etag != p1.etag || cacheSize != 2 {
		t.Fatalf("out-of-range sweep evicted/starved valid pages: has0=%v has1=%v cacheSize=%d", has0, has1, cacheSize)
	}
	if scans := svc.outboxScanCount.Load(); scans != 1 {
		t.Fatalf("expected 1 total catalog scan after second sweep, got %d", scans)
	}

	// 4. Clean eviction when > maxOutboxCachePages valid pages are stored keeps cache bounded
	//    and protects page=0 and page=1.
	svc.outboxMu.Lock()
	for p := 2; p <= maxOutboxCachePages+20; p++ {
		svc.storeOutboxPageLocked(p, cachedOutboxPage{body: []byte(`{}`), etag: fmt.Sprintf(`"p%d"`, p)})
	}
	_, stillHas0 := svc.outboxCache[0]
	_, stillHas1 := svc.outboxCache[1]
	boundedSize := len(svc.outboxCache)
	svc.outboxMu.Unlock()
	if boundedSize > maxOutboxCachePages || !stillHas0 || !stillHas1 {
		t.Fatalf("expected cache bounded to <=%d preserving page=0 & page=1, got size=%d has0=%v has1=%v",
			maxOutboxCachePages, boundedSize, stillHas0, stillHas1)
	}
}

func TestWave2WebhookShutdownWaitGroupStressRace(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}

	entries := make([]catalog.Entry, 0, 16)
	for i := 0; i < 16; i++ {
		rev := strings.Repeat(fmt.Sprintf("%x", i), 40)
		m, tb := makeSignedWave2ManifestAndTorrent(t, "model", fmt.Sprintf("Qwen/Shutdown-Race-%d", i), rev, 0, priv)
		e, err := store.UpsertManifest(m, tb)
		if err != nil {
			t.Fatal(err)
		}
		e.UpstreamStatus = catalog.UpstreamDeleted
		entries = append(entries, *e)
	}

	fastClient := &http.Client{
		Transport: wave2RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			time.Sleep(2 * time.Millisecond)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("ok")),
			}, nil
		}),
	}

	// Run 8 concurrent shutdown cycles racing NotifyArchiveVerified / NotifyArchiveRescued
	// directly against WaitWebhooks() (both with live and cancelled contexts) under -race.
	for iter := 0; iter < 8; iter++ {
		ctx, cancel := context.WithCancel(context.Background())
		svc := newWave2Service(ctx, store, apiConfig{
			dataDir:           t.TempDir(),
			publicURL:         "https://openface.co",
			webhookURLs:       []string{"https://hooks.example.org/shutdown-race"},
			webhookSecret:     "whsec_shutdown_race",
			webhookHTTPClient: fastClient,
		})

		var callers sync.WaitGroup
		waitDone := make(chan struct{})
		for g := 0; g < len(entries); g++ {
			callers.Add(1)
			go func(idx int) {
				defer callers.Done()
				ent := entries[idx]
				for k := 0; k < 5; k++ {
					if (idx+k)%2 == 0 {
						svc.NotifyArchiveVerified(ent)
					} else {
						svc.NotifyArchiveRescued(ent)
					}
				}
			}(g)
		}

		go func() {
			defer close(waitDone)
			if iter%2 == 1 {
				cancel()
			}
			svc.WaitWebhooks()
		}()

		callers.Wait()
		<-waitDone
		cancel()

		// Notifications after WaitWebhooks() MUST be cleanly ignored (no WaitGroup panic).
		svc.NotifyArchiveVerified(entries[0])
		svc.NotifyArchiveRescued(entries[1])
		svc.WaitWebhooks()
	}
}

func TestWave2CatalogDHTRecordSignedUnsignedAndOnionIsolation(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	// 1. Empty store (no verified entries) -> returns nil even when witnessPrivKey is set.
	svcEmpty := newWave2Service(context.Background(), store, apiConfig{
		publicURL:      "https://openface.co",
		witnessPrivKey: priv,
	})
	if rec := svcEmpty.catalogDHTRecord(); rec != nil {
		t.Fatalf("expected nil catalogDHTRecord when store has no verified entries, got %+v", rec)
	}

	// Seed a verified entry into the store.
	m, tb := makeSignedWave2ManifestAndTorrent(t, "model", "Qwen/Catalog-DHT-Test", strings.Repeat("a", 40), 0, priv)
	if _, err := store.UpsertManifest(m, tb); err != nil {
		t.Fatal(err)
	}

	// 2. Unsigned gateway (no witnessPrivKey, no presignedCatalogDHT) -> returns nil.
	svcUnsigned := newWave2Service(context.Background(), store, apiConfig{
		publicURL: "https://openface.co",
	})
	if rec := svcUnsigned.catalogDHTRecord(); rec != nil {
		t.Fatalf("expected nil catalogDHTRecord when witnessPrivKey is unset, got %+v", rec)
	}

	// 3. Signed clearnet gateway -> returns verified openface:catalog:latest BEP-44 record.
	svcSigned := newWave2Service(context.Background(), store, apiConfig{
		publicURL:      "https://openface.co",
		witnessPrivKey: priv,
	})
	rec := svcSigned.catalogDHTRecord()
	if rec == nil {
		t.Fatal("expected non-nil signed catalogDHTRecord when witnessPrivKey is configured")
	}
	wantSaltHex := hex.EncodeToString([]byte(syndicate.CatalogDHTSalt))
	if !strings.EqualFold(rec.SaltHex, wantSaltHex) {
		t.Fatalf("expected salt %s (%q), got %s", wantSaltHex, syndicate.CatalogDHTSalt, rec.SaltHex)
	}
	payload, _, err := syndicate.VerifyCatalogDHTRecord(rec, map[string]bool{pubHex: true})
	if err != nil {
		t.Fatalf("VerifyCatalogDHTRecord failed: %v", err)
	}
	if payload.EntryCount != 1 {
		t.Fatalf("expected payload EntryCount=1, got %d", payload.EntryCount)
	}
	if _, _, err := rec.ToBEP44Put(); err != nil {
		t.Fatalf("catalogDHTRecord must convert cleanly via ToBEP44Put: %v", err)
	}

	// 4. Tor .onion isolation: onionMode OR .onion publicURL MUST return nil AND skip DHT loop.
	svcOnion := newWave2Service(context.Background(), store, apiConfig{
		publicURL:      "http://" + manifest.DefaultTorOnionHost,
		onionMode:      true,
		witnessPrivKey: priv,
	})
	if rec := svcOnion.catalogDHTRecord(); rec != nil {
		t.Fatalf("SECURITY: .onion gateway must never return clearnet catalogDHTRecord, got %+v", rec)
	}
	if plan := resolveBackgroundLoopPlan(true, true, true, true, nil, true); plan.dhtRepublish {
		t.Fatal("SECURITY: resolveBackgroundLoopPlan must disable dhtRepublish under Tor .onion isolation")
	}
}

func TestReadOnlyMirrorServesVerifiedUpstreamCatalogBundleKeylessly(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	trusted := map[string]bool{pubHex: true}

	// 1. Set up writable primary Helsinki-like upstream server with witness private key.
	primaryStore, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m1, t1 := makeSignedWave2ManifestAndTorrent(t, "model", "Qwen/Qwen3-32B", strings.Repeat("1", 40), 0, priv)
	if _, err := primaryStore.UpsertManifest(m1, t1); err != nil {
		t.Fatal(err)
	}
	primaryCfg := apiConfig{
		publicURL:        "https://openface.co",
		trustedWitnesses: trusted,
		witnessPrivKey:   priv,
		upstreamHF:       "https://huggingface.co",
	}
	primaryWave2 := newWave2Service(context.Background(), primaryStore, primaryCfg)
	primaryCfg.wave2 = primaryWave2
	primaryHandler := buildRouter(primaryStore, "", primaryCfg)
	primaryClient := &http.Client{Transport: roundTripHandler{h: primaryHandler}}
	primaryBase := "https://openface.co"

	// Capture primary's authoritative responses for byte-for-byte comparison.
	recPrimDHT := httptest.NewRecorder()
	primaryHandler.ServeHTTP(recPrimDHT, httptest.NewRequest(http.MethodGet, "/api/v1/dht/catalog", nil))
	if recPrimDHT.Code != http.StatusOK {
		t.Fatalf("primary /api/v1/dht/catalog status=%d", recPrimDHT.Code)
	}
	var primDHT catalogDHTResponse
	if err := json.Unmarshal(recPrimDHT.Body.Bytes(), &primDHT); err != nil {
		t.Fatal(err)
	}
	recPrimTor := httptest.NewRecorder()
	primaryHandler.ServeHTTP(recPrimTor, httptest.NewRequest(http.MethodGet, "/api/v1/snapshot/catalog.torrent", nil))
	if recPrimTor.Code != http.StatusOK {
		t.Fatalf("primary catalog.torrent status=%d", recPrimTor.Code)
	}
	recPrimGZ := httptest.NewRecorder()
	primaryHandler.ServeHTTP(recPrimGZ, httptest.NewRequest(http.MethodGet, "/api/v1/snapshot/openface-catalog-snapshot/catalog.jsonl.gz", nil))
	if recPrimGZ.Code != http.StatusOK {
		t.Fatalf("primary catalog.jsonl.gz status=%d", recPrimGZ.Code)
	}

	// 2. Sync upstream catalog snapshot bundle on a keyless read-only mirror (ZERO private keys).
	mirrorStore, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Populate mirror with slightly different local metadata (e.g. different tracker counts)
	// so local BuildCatalogTorrentBundle would have produced a divergent InfoHashV2!
	mLocal, tLocal := makeSignedWave2ManifestAndTorrent(t, "model", "Qwen/Qwen3-32B", strings.Repeat("1", 40), 0, priv)
	if _, err := mirrorStore.UpsertManifest(mLocal, tLocal); err != nil {
		t.Fatal(err)
	}
	mirrorStore.UpdateTrackerScrapeBatch(map[string]catalog.TrackerCounts{mLocal.InfoHashV1: {Seeders: 42, Leechers: 7}})

	mirrorCfg := apiConfig{
		publicURL:        "https://mirror.openface.example",
		readOnly:         true,
		trustedWitnesses: trusted,
		witnessPrivKey:   nil, // strictly zero private keys!
		upstreamHF:       "https://huggingface.co",
	}
	mirrorWave2 := newWave2Service(context.Background(), mirrorStore, mirrorCfg)
	mirrorCfg.wave2 = mirrorWave2
	mirrorHandler := buildRouter(mirrorStore, "", mirrorCfg)

	syncedBundle, err := syncUpstreamCatalogBundleOnce(context.Background(), primaryClient, primaryBase, trusted, true)
	if err != nil {
		t.Fatalf("syncUpstreamCatalogBundleOnce failed: %v", err)
	}
	if syncedBundle == nil {
		t.Fatal("expected non-nil verified upstream catalog bundle")
	}
	mirrorWave2.SetUpstreamCatalogBundle(syncedBundle)

	// 3. Verify read-only mirror serves identical InfoHashV2, signed DHTRecord, catalog.torrent, and catalog.jsonl.gz.
	recMirDHT := httptest.NewRecorder()
	mirrorHandler.ServeHTTP(recMirDHT, httptest.NewRequest(http.MethodGet, "/api/v1/dht/catalog", nil))
	if recMirDHT.Code != http.StatusOK {
		t.Fatalf("mirror /api/v1/dht/catalog status=%d body=%s", recMirDHT.Code, recMirDHT.Body.String())
	}
	var mirDHT catalogDHTResponse
	if err := json.Unmarshal(recMirDHT.Body.Bytes(), &mirDHT); err != nil {
		t.Fatal(err)
	}
	if !mirDHT.Signed || mirDHT.DHTRecord == nil {
		t.Fatalf("expected mirror to serve signed DHTRecord with zero private keys, got %+v", mirDHT)
	}
	if mirDHT.InfoHashV2 != primDHT.InfoHashV2 || mirDHT.InfoHashV1 != primDHT.InfoHashV1 {
		t.Fatalf("mirror infohash mismatch: got %s/%s want %s/%s", mirDHT.InfoHashV1, mirDHT.InfoHashV2, primDHT.InfoHashV1, primDHT.InfoHashV2)
	}
	if payload, _, err := syndicate.VerifyCatalogDHTRecord(mirDHT.DHTRecord, trusted); err != nil || payload.InfoHashV2 != primDHT.InfoHashV2 {
		t.Fatalf("mirror DHTRecord witness verification failed: payload=%+v err=%v", payload, err)
	}
	if mirDHT.TorrentURL != "https://mirror.openface.example/api/v1/snapshot/catalog.torrent" {
		t.Fatalf("expected mirror TorrentURL to point to mirror baseURL, got %q", mirDHT.TorrentURL)
	}

	recMirTor := httptest.NewRecorder()
	mirrorHandler.ServeHTTP(recMirTor, httptest.NewRequest(http.MethodGet, "/api/v1/snapshot/catalog.torrent", nil))
	if recMirTor.Code != http.StatusOK || !bytes.Equal(recMirTor.Body.Bytes(), recPrimTor.Body.Bytes()) {
		t.Fatalf("mirror catalog.torrent mismatch: status=%d len=%d want=%d", recMirTor.Code, recMirTor.Body.Len(), recPrimTor.Body.Len())
	}

	recMirGZ := httptest.NewRecorder()
	mirrorHandler.ServeHTTP(recMirGZ, httptest.NewRequest(http.MethodGet, "/api/v1/snapshot/openface-catalog-snapshot/catalog.jsonl.gz", nil))
	if recMirGZ.Code != http.StatusOK || !bytes.Equal(recMirGZ.Body.Bytes(), recPrimGZ.Body.Bytes()) {
		t.Fatalf("mirror catalog.jsonl.gz mismatch: status=%d len=%d want=%d", recMirGZ.Code, recMirGZ.Body.Len(), recPrimGZ.Body.Len())
	}

	if rec := mirrorWave2.catalogDHTRecord(); rec == nil {
		t.Fatal("expected mirror catalogDHTRecord() to return verified upstream BEP-44 record for keyless DHT republish")
	}

	// 4. Security: untrusted witness key MUST be rejected when enforceWitness=true.
	roguePub, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	rogueTrusted := map[string]bool{hex.EncodeToString(roguePub): true}
	if _, err := syncUpstreamCatalogBundleOnce(context.Background(), primaryClient, primaryBase, rogueTrusted, true); err == nil {
		t.Fatal("SECURITY: expected syncUpstreamCatalogBundleOnce to reject bundle signed by untrusted witness")
	}

	// 5. Security: tampered catalog.jsonl.gz bytes that don't match catalog.torrent InfoHashV2 MUST be rejected.
	tamperedClient := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/dht/catalog":
			_, _ = w.Write(recPrimDHT.Body.Bytes())
		case "/api/v1/snapshot/catalog.torrent":
			_, _ = w.Write(recPrimTor.Body.Bytes())
		case "/api/v1/snapshot/openface-catalog-snapshot/catalog.jsonl.gz":
			tampered := append([]byte(nil), recPrimGZ.Body.Bytes()...)
			tampered[len(tampered)-1] ^= 0xff
			_, _ = w.Write(tampered)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})}}
	if _, err := syncUpstreamCatalogBundleOnce(context.Background(), tamperedClient, primaryBase, trusted, true); err == nil {
		t.Fatal("SECURITY: expected syncUpstreamCatalogBundleOnce to reject tampered catalog.jsonl.gz")
	}

	// 6. Graceful fallback on legacy v0.4.6 upstream returning 404/500 (returns nil, nil).
	legacyClient := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})}}
	if b, err := syncUpstreamCatalogBundleOnce(context.Background(), legacyClient, primaryBase, trusted, true); err != nil || b != nil {
		t.Fatalf("expected graceful (nil, nil) skip on 404 legacy upstream, got b=%v err=%v", b, err)
	}
}

func TestCatalogSnapshotCooldownAndCanonicalReuse(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m1, t1 := makeSignedWave2ManifestAndTorrent(t, "model", "Qwen/Qwen3-8B", strings.Repeat("1", 40), 0, priv)
	if _, err := store.UpsertManifest(m1, t1); err != nil {
		t.Fatal(err)
	}

	curNow := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	cfg := apiConfig{
		publicURL:               "https://openface.co",
		witnessPrivKey:          priv,
		catalogSnapshotInterval: 6 * time.Hour,
		upstreamHF:              "https://huggingface.co",
	}
	svc := newWave2Service(context.Background(), store, cfg)
	svc.nowFn = func() time.Time { return curNow }

	b1, err := svc.getOrBuildCatalogBundle()
	if err != nil {
		t.Fatalf("initial getOrBuildCatalogBundle: %v", err)
	}
	if svc.bundleBuildCount.Load() != 1 {
		t.Fatalf("expected bundleBuildCount=1, got %d", svc.bundleBuildCount.Load())
	}

	// 1. Upstream canary drift bumps CatalogVersion(), but after cooldown expires canonical bytes
	//    are identical -> must reuse the exact existing InfoHashV2 and DHTRecord (0 churn!).
	store.RecordUpstreamCheck("model", "Qwen/Qwen3-8B", catalog.UpstreamAlive, strings.Repeat("a", 40), curNow.Add(1*time.Minute))
	curNow = curNow.Add(6*time.Hour + time.Minute)
	bDrift, err := svc.getOrBuildCatalogBundle()
	if err != nil {
		t.Fatalf("post-drift getOrBuildCatalogBundle: %v", err)
	}
	if bDrift.bundle.InfoHashV2 != b1.bundle.InfoHashV2 || bDrift.dhtETag != b1.dhtETag {
		t.Fatalf("Issue #47: upstream drift rotated catalog snapshot (%s -> %s)", b1.bundle.InfoHashV2, bDrift.bundle.InfoHashV2)
	}
	if svc.bundleBuildCount.Load() != 1 {
		t.Fatalf("expected canonical reuse without incrementing bundleBuildCount, got %d", svc.bundleBuildCount.Load())
	}

	// 2. Adding a genuine new repo inside the 6h cooldown window coalesces without rotating yet.
	m2, t2 := makeSignedWave2ManifestAndTorrent(t, "model", "Qwen/Qwen3-32B", strings.Repeat("2", 40), 0, priv)
	if _, err := store.UpsertManifest(m2, t2); err != nil {
		t.Fatal(err)
	}
	curNow = curNow.Add(30 * time.Minute)
	bCoalesced, err := svc.getOrBuildCatalogBundle()
	if err != nil {
		t.Fatalf("coalesced getOrBuildCatalogBundle: %v", err)
	}
	if bCoalesced.bundle.InfoHashV2 != b1.bundle.InfoHashV2 || bCoalesced.bundle.EntryCount != 1 {
		t.Fatalf("expected 6h cooldown to hold previous bundle, got entries=%d ih=%s", bCoalesced.bundle.EntryCount, bCoalesced.bundle.InfoHashV2)
	}

	// 3. Once the 6h cooldown elapses, the new repo rolls cleanly into a fresh snapshot bundle.
	curNow = curNow.Add(6 * time.Hour)
	bNext, err := svc.getOrBuildCatalogBundle()
	if err != nil {
		t.Fatalf("post-cooldown getOrBuildCatalogBundle: %v", err)
	}
	if bNext.bundle.EntryCount != 2 || bNext.bundle.InfoHashV2 == b1.bundle.InfoHashV2 {
		t.Fatalf("expected updated 2-entry snapshot after cooldown, got entries=%d ih=%s", bNext.bundle.EntryCount, bNext.bundle.InfoHashV2)
	}
	if svc.bundleBuildCount.Load() != 2 {
		t.Fatalf("expected bundleBuildCount=2 after real content update, got %d", svc.bundleBuildCount.Load())
	}
}
