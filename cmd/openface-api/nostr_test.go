package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/syndicate"
)

func makeSignedNIP35ForAPITest(t *testing.T, nostrPriv string, edPriv ed25519.PrivateKey, repoID, ih2 string, now time.Time) *syndicate.NostrEvent {
	t.Helper()
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       "model",
		Revision:       "rev1234567890",
		License:        "Apache-2.0",
		Tier:           0,
		Summary:        "Test model <safetensors> & benchmark",
		TotalSizeBytes: 1_500_000_000,
		PieceLength:    4 << 20,
		InfoHashV1:     strings.Repeat("ef", 20),
		InfoHashV2:     ih2,
		Files: []manifest.FileEntry{
			{Path: "model.safetensors", SizeBytes: 1_500_000_000, SHA256: strings.Repeat("11", 32)},
		},
		CreatedAt: now,
	}
	var dhtRec *dhtkeep.Record
	if edPriv != nil {
		rec, err := dhtkeep.SignManifest(m, edPriv, now.Unix())
		if err != nil {
			t.Fatalf("SignManifest: %v", err)
		}
		dhtRec = rec
	}
	entry := catalog.Entry{
		Manifest:       m,
		VerifiedOrg:    true,
		HasTorrentBlob: true,
		DHTRecord:      dhtRec,
	}
	ev, err := syndicate.BuildNIP35Event(entry, "https://openface.co", nostrPriv, now)
	if err != nil {
		t.Fatalf("BuildNIP35Event: %v", err)
	}
	return ev
}

func TestWellKnownNostrNIP05(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Unset --nostr-pubkey -> clean 404.
	hUnset := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})
	rec404 := httptest.NewRecorder()
	hUnset.ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, "/.well-known/nostr.json", nil))
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when nostrPubKey unset, got %d (%s)", rec404.Code, rec404.Body.String())
	}

	// 2. Configured --nostr-pubkey + --nostr-relays -> 200 with NIP-05 names, relays, CORS, Cache-Control.
	_, pubHex, err := syndicate.GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	relays := []string{"wss://relay.damus.io", "wss://nos.lol"}
	hSet := buildRouter(store, "", apiConfig{
		upstreamHF:  "https://huggingface.co",
		nostrPubKey: pubHex,
		nostrRelays: relays,
	})

	rec := httptest.NewRecorder()
	hSet.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/nostr.json?name=archive", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("expected Access-Control-Allow-Origin: *, got %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=300" {
		t.Fatalf("expected Cache-Control public, max-age=300, got %q", got)
	}
	var doc struct {
		Names  map[string]string   `json:"names"`
		Relays map[string][]string `json:"relays"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode nostr.json: %v", err)
	}
	if doc.Names["_"] != pubHex || doc.Names["archive"] != pubHex {
		t.Fatalf("unexpected NIP-05 names: %+v", doc.Names)
	}
	if len(doc.Relays[pubHex]) != 2 || doc.Relays[pubHex][0] != relays[0] {
		t.Fatalf("unexpected NIP-05 relays: %+v", doc.Relays)
	}

	// 3. HEAD returns 200 with empty body.
	recHead := httptest.NewRecorder()
	hSet.ServeHTTP(recHead, httptest.NewRequest(http.MethodHead, "/.well-known/nostr.json", nil))
	if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 {
		t.Fatalf("HEAD /.well-known/nostr.json failed: code=%d bodyLen=%d", recHead.Code, recHead.Body.Len())
	}

	// 4. Configured --nostr-pubkey without relays omits relays key cleanly.
	hNoRelays := buildRouter(store, "", apiConfig{
		upstreamHF:  "https://huggingface.co",
		nostrPubKey: pubHex,
	})
	recNR := httptest.NewRecorder()
	hNoRelays.ServeHTTP(recNR, httptest.NewRequest(http.MethodGet, "/.well-known/nostr.json", nil))
	if strings.Contains(recNR.Body.String(), `"relays"`) {
		t.Fatalf("expected relays to be omitted when unset, got: %s", recNR.Body.String())
	}
}

func TestNostrEventsPostAuthValidationPersistenceGzipETag(t *testing.T) {
	dataDir := t.TempDir()
	store, err := catalog.NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}

	nostrPriv, nostrPub, err := syndicate.GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	otherNostrPriv, _, err := syndicate.GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	edPub, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, untrustedEdPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trustedWitnesses := map[string]bool{hex.EncodeToString(edPub): true}

	now := time.Now().UTC().Truncate(time.Second)
	ih2 := strings.Repeat("aa", 32)
	validEv := makeSignedNIP35ForAPITest(t, nostrPriv, edPriv, "Qwen/Qwen3-0.6B-FP8", ih2, now)
	validJSON, _ := json.Marshal(validEv)

	// 1. Fail closed when publishToken is unset (even if readOnly == false).
	hNoToken := buildRouter(store, "", apiConfig{
		dataDir:          dataDir,
		nostrPubKey:      nostrPub,
		trustedWitnesses: trustedWitnesses,
		upstreamHF:       "https://huggingface.co",
	})
	recNoTok := httptest.NewRecorder()
	hNoToken.ServeHTTP(recNoTok, httptest.NewRequest(http.MethodPost, "/api/v1/nostr/events", bytes.NewReader(validJSON)))
	if recNoTok.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: expected 403 when publishToken unset, got %d", recNoTok.Code)
	}

	// 2. Fail closed when readOnly == true (even with valid Bearer token).
	hRO := buildRouter(store, "", apiConfig{
		dataDir:          dataDir,
		readOnly:         true,
		publishToken:     "pub-secret",
		nostrPubKey:      nostrPub,
		trustedWitnesses: trustedWitnesses,
		upstreamHF:       "https://huggingface.co",
	})
	reqRO := httptest.NewRequest(http.MethodPost, "/api/v1/nostr/events", bytes.NewReader(validJSON))
	reqRO.Header.Set("Authorization", "Bearer pub-secret")
	recRO := httptest.NewRecorder()
	hRO.ServeHTTP(recRO, reqRO)
	if recRO.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: expected 403 in readOnly mode, got %d", recRO.Code)
	}

	// 3. Active gateway with publishToken + nostrPubKey + trustedWitnesses.
	h := buildRouter(store, "", apiConfig{
		dataDir:          dataDir,
		publishToken:     "pub-secret",
		nostrPubKey:      nostrPub,
		trustedWitnesses: trustedWitnesses,
		upstreamHF:       "https://huggingface.co",
	})

	postEvent := func(ev *syndicate.NostrEvent, token string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(ev)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/nostr/events", bytes.NewReader(raw))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Wrong token -> 403.
	if rec := postEvent(validEv, "wrong-secret"); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for wrong bearer token, got %d", rec.Code)
	}

	// Wrong kind (kind:1) -> 400.
	wrongKind := &syndicate.NostrEvent{CreatedAt: now.Unix(), Kind: 1, Tags: [][]string{{"t", "openface"}}, Content: "note"}
	_ = syndicate.SignEvent(wrongKind, nostrPriv)
	if rec := postEvent(wrongKind, "pub-secret"); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for kind:1 event, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Tampered signature -> 400.
	tampered := *validEv
	tampered.Content += " evil"
	if rec := postEvent(&tampered, "pub-secret"); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for tampered event, got %d", rec.Code)
	}

	// Wrong Nostr pubkey -> 403.
	wrongPubEv := makeSignedNIP35ForAPITest(t, otherNostrPriv, edPriv, "Qwen/Qwen3-0.6B-FP8", ih2, now)
	if rec := postEvent(wrongPubEv, "pub-secret"); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized nostr pubkey, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Untrusted Ed25519 witness -> 403.
	untrustedWitEv := makeSignedNIP35ForAPITest(t, nostrPriv, untrustedEdPriv, "Qwen/Qwen3-0.6B-FP8", ih2, now)
	if rec := postEvent(untrustedWitEv, "pub-secret"); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for untrusted Ed25519 witness, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Missing Ed25519 witness -> 403.
	noWitEv := makeSignedNIP35ForAPITest(t, nostrPriv, nil, "Qwen/Qwen3-0.6B-FP8", ih2, now)
	if rec := postEvent(noWitEv, "pub-secret"); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing Ed25519 witness, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Valid dual-signed event -> 201 Created!
	recOK := postEvent(validEv, "pub-secret")
	if recOK.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created for valid dual-signed event, got %d (%s)", recOK.Code, recOK.Body.String())
	}

	// Stale older event for same infohash_v2 -> 409 Conflict!
	olderEv := makeSignedNIP35ForAPITest(t, nostrPriv, edPriv, "Qwen/Qwen3-0.6B-FP8", ih2, now.Add(-time.Hour))
	if recOld := postEvent(olderEv, "pub-secret"); recOld.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for older event rollback, got %d (%s)", recOld.Code, recOld.Body.String())
	}

	// Verify atomic persistence on disk keyed by infohash_v2.
	diskPath := filepath.Join(dataDir, nostrEventsFilename)
	rawDisk, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("expected %s to exist on disk: %v", diskPath, err)
	}
	var diskMap map[string]*syndicate.NostrEvent
	if err := json.Unmarshal(rawDisk, &diskMap); err != nil {
		t.Fatalf("decode disk nostr_events.json: %v", err)
	}
	if diskMap[ih2] == nil || diskMap[ih2].ID != validEv.ID {
		t.Fatalf("expected event keyed by infohash_v2 %s on disk, got %+v", ih2, diskMap)
	}

	// GET /api/v1/nostr/events -> JSON array + ETag + 304 + gzip.
	recGet := httptest.NewRecorder()
	h.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/v1/nostr/events", nil))
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/nostr/events status=%d", recGet.Code)
	}
	etag := recGet.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected non-empty ETag")
	}
	var gotEvents []syndicate.NostrEvent
	if err := json.Unmarshal(recGet.Body.Bytes(), &gotEvents); err != nil {
		t.Fatalf("decode GET events: %v", err)
	}
	if len(gotEvents) != 1 || gotEvents[0].ID != validEv.ID {
		t.Fatalf("unexpected events returned: %+v", gotEvents)
	}

	// 304 Not Modified on matching If-None-Match.
	req304 := httptest.NewRequest(http.MethodGet, "/api/v1/nostr/events", nil)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("expected 304 Not Modified, got code=%d len=%d", rec304.Code, rec304.Body.Len())
	}

	// Gzip compression when Accept-Encoding: gzip is set.
	reqGz := httptest.NewRequest(http.MethodGet, "/api/v1/nostr/events", nil)
	reqGz.Header.Set("Accept-Encoding", "gzip")
	recGz := httptest.NewRecorder()
	h.ServeHTTP(recGz, reqGz)
	if recGz.Code != http.StatusOK || recGz.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip 200, got code=%d enc=%q", recGz.Code, recGz.Header().Get("Content-Encoding"))
	}
	gzr, err := gzip.NewReader(bytes.NewReader(recGz.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	unzipped, err := io.ReadAll(gzr)
	_ = gzr.Close()
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	if !bytes.Equal(unzipped, recGet.Body.Bytes()) {
		t.Fatalf("gzipped body did not match plain JSON body")
	}

	// Restart verification: inject a tampered entry on disk and ensure newNostrEventStore drops it!
	tamperedOnDisk := *validEv
	tamperedOnDisk.Content = "disk tampered"
	diskMap[strings.Repeat("bb", 32)] = &tamperedOnDisk
	corruptRaw, _ := json.Marshal(diskMap)
	if err := os.WriteFile(diskPath, corruptRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	reloaded, err := newNostrEventStore(dataDir, nostrPub, trustedWitnesses)
	if err != nil {
		t.Fatalf("reload newNostrEventStore: %v", err)
	}
	if list := reloaded.List(); len(list) != 1 || list[0].ID != validEv.ID {
		t.Fatalf("expected reload to keep only 1 valid event and drop tampered entry, got %d", len(list))
	}
}

func TestKeylessMirrorNostrSyncAndDedupRebroadcast(t *testing.T) {
	nostrPriv, nostrPub, err := syndicate.GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	edPub, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trustedWitnesses := map[string]bool{hex.EncodeToString(edPub): true}
	now := time.Now().UTC().Truncate(time.Second)
	ev := makeSignedNIP35ForAPITest(t, nostrPriv, edPriv, "Qwen/Qwen3-8B", strings.Repeat("cc", 32), now)

	// Primary gateway holding the pre-signed event.
	primaryDir := t.TempDir()
	primaryStore, err := catalog.NewStore(primaryDir)
	if err != nil {
		t.Fatal(err)
	}
	primaryNostr, err := newNostrEventStore(primaryDir, nostrPub, trustedWitnesses)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := primaryNostr.UpsertBatch([]*syndicate.NostrEvent{ev}, true); err != nil {
		t.Fatal(err)
	}
	primarySrv := httptest.NewServer(buildRouter(primaryStore, "", apiConfig{
		dataDir:          primaryDir,
		nostrPubKey:      nostrPub,
		trustedWitnesses: trustedWitnesses,
		nostrStore:       primaryNostr,
		upstreamHF:       "https://huggingface.co",
	}))
	defer primarySrv.Close()

	// Local mock WebSocket Nostr relay counting received EVENT frames.
	var (
		mu       sync.Mutex
		received []string
	)
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			_, raw, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var arr []json.RawMessage
			if err := json.Unmarshal(raw, &arr); err != nil || len(arr) < 2 {
				continue
			}
			var verb string
			_ = json.Unmarshal(arr[0], &verb)
			if verb == "EVENT" {
				var got syndicate.NostrEvent
				if err := json.Unmarshal(arr[1], &got); err == nil {
					mu.Lock()
					received = append(received, got.ID)
					mu.Unlock()
					okFrame, _ := json.Marshal([]any{"OK", got.ID, true, ""})
					_ = conn.Write(r.Context(), websocket.MessageText, okFrame)
				}
			}
		}
	}))
	defer relaySrv.Close()
	wsRelay := "ws" + strings.TrimPrefix(relaySrv.URL, "http")

	// Read-only mirror with ZERO private keys syncs from primary and rebroadcasts once!
	mirrorDir := t.TempDir()
	mirrorNostr, err := newNostrEventStore(mirrorDir, nostrPub, trustedWitnesses)
	if err != nil {
		t.Fatal(err)
	}
	synced, err := syncUpstreamNostrEventsOnce(context.Background(), primarySrv.Client(), mirrorNostr, primarySrv.URL)
	if err != nil || synced != 1 {
		t.Fatalf("syncUpstreamNostrEventsOnce failed: synced=%d err=%v", synced, err)
	}

	dedupPath := filepath.Join(mirrorDir, nostrDedupFilename)
	deduper, err := syndicate.NewBroadcastDeduper(dedupPath)
	if err != nil {
		t.Fatal(err)
	}
	opts := syndicate.RelayClientOptions{AllowInsecureRelay: true, Timeout: 5 * time.Second}

	pub1, skip1, fail1 := republishNostrOnce(context.Background(), mirrorNostr, deduper, []string{wsRelay}, opts, 0)
	if pub1 != 1 || skip1 != 0 || fail1 != 0 {
		t.Fatalf("first rebroadcast sweep unexpected counts: pub=%d skip=%d fail=%d", pub1, skip1, fail1)
	}

	// Simulate restart: reload deduper from disk and sweep again -> 0 published, 1 skipped (no relay spam!).
	deduper2, err := syndicate.NewBroadcastDeduper(dedupPath)
	if err != nil {
		t.Fatal(err)
	}
	pub2, skip2, fail2 := republishNostrOnce(context.Background(), mirrorNostr, deduper2, []string{wsRelay}, opts, 0)
	if pub2 != 0 || skip2 != 1 || fail2 != 0 {
		t.Fatalf("second sweep after restart should skip via deduper: pub=%d skip=%d fail=%d", pub2, skip2, fail2)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 1 || received[0] != ev.ID {
		t.Fatalf("expected relay to receive event exactly once, got %v", received)
	}
}

func TestParseNostrRelaysCSVValidation(t *testing.T) {
	relays, err := parseNostrRelaysCSV("wss://relay.damus.io, wss://nos.lol, wss://relay.damus.io", false)
	if err != nil || len(relays) != 2 {
		t.Fatalf("expected 2 valid deduplicated wss relays, got %v err=%v", relays, err)
	}
	for _, bad := range []string{
		"ws://relay.damus.io",
		"wss://127.0.0.1:4444/relay",
		"wss://169.254.169.254/relay",
		"wss://10.0.0.1/relay",
	} {
		if _, err := parseNostrRelaysCSV(bad, false); err == nil {
			t.Errorf("SECURITY: expected parseNostrRelaysCSV(%q) to fail when allowInsecure=false", bad)
		}
	}
}

func makeSignedNIP35WithSeq(t *testing.T, nostrPriv string, edPriv ed25519.PrivateKey, repoID, ih2 string, witSeq int64, createdAt time.Time) *syndicate.NostrEvent {
	t.Helper()
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       "model",
		Revision:       "rev1234567890",
		License:        "Apache-2.0",
		Tier:           0,
		Summary:        "Seq test model",
		TotalSizeBytes: 1_500_000_000,
		PieceLength:    4 << 20,
		InfoHashV1:     strings.Repeat("ef", 20),
		InfoHashV2:     ih2,
		Files: []manifest.FileEntry{
			{Path: "model.safetensors", SizeBytes: 1_500_000_000, SHA256: strings.Repeat("11", 32)},
		},
		CreatedAt: createdAt,
	}
	rec, err := dhtkeep.SignManifest(m, edPriv, witSeq)
	if err != nil {
		t.Fatalf("SignManifest: %v", err)
	}
	entry := catalog.Entry{
		Manifest:       m,
		VerifiedOrg:    true,
		HasTorrentBlob: true,
		DHTRecord:      rec,
	}
	ev, err := syndicate.BuildNIP35Event(entry, "https://openface.co", nostrPriv, createdAt)
	if err != nil {
		t.Fatalf("BuildNIP35Event: %v", err)
	}
	return ev
}

func TestNostrStoreSeqNonRegressionFutureSkewMonotonicSaveAndImportBatch(t *testing.T) {
	nostrPriv, nostrPub, err := syndicate.GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	otherNostrPriv, _, err := syndicate.GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	edPub, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(edPub): true}
	now := time.Now().UTC().Truncate(time.Second)

	dataDir := t.TempDir()
	ns, err := newNostrEventStore(dataDir, nostrPub, trusted)
	if err != nil {
		t.Fatal(err)
	}

	ih2 := strings.Repeat("42", 32)
	// 1. Future skew (> +24h) MUST be rejected!
	futureEv := makeSignedNIP35WithSeq(t, nostrPriv, edPriv, "Qwen/SkewModel", ih2, now.Unix(), now.Add(25*time.Hour))
	if _, code, err := ns.UpsertBatch([]*syndicate.NostrEvent{futureEv}, true); err == nil || code != http.StatusBadRequest {
		t.Fatalf("SECURITY: expected 400 for future-skewed event, got code=%d err=%v", code, err)
	}

	// 2. Store event with WitnessRec.Seq = now.Unix() - 100, CreatedAt = now.
	baseSeq := now.Unix() - 100
	evBase := makeSignedNIP35WithSeq(t, nostrPriv, edPriv, "Qwen/SeqModel", ih2, baseSeq, now)
	if _, code, err := ns.UpsertBatch([]*syndicate.NostrEvent{evBase}, true); err != nil || code != http.StatusCreated {
		t.Fatalf("store base event failed: code=%d err=%v", code, err)
	}

	// 3. LOWER WitnessRec.Seq with HIGHER CreatedAt MUST be rejected (409 Conflict)!
	regressiveSeqEv := makeSignedNIP35WithSeq(t, nostrPriv, edPriv, "Qwen/SeqModel", ih2, baseSeq-10, now.Add(10*time.Minute))
	if _, code, err := ns.UpsertBatch([]*syndicate.NostrEvent{regressiveSeqEv}, true); err == nil || code != http.StatusConflict {
		t.Fatalf("SECURITY: expected 409 Conflict when WitnessRec.Seq regresses despite higher CreatedAt, got code=%d err=%v", code, err)
	}

	// 4. SAME WitnessRec.Seq with OLDER CreatedAt (tie-breaker) MUST be rejected (409 Conflict)!
	sameSeqOlderTime := makeSignedNIP35WithSeq(t, nostrPriv, edPriv, "Qwen/SeqModel", ih2, baseSeq, now.Add(-time.Minute))
	if _, code, err := ns.UpsertBatch([]*syndicate.NostrEvent{sameSeqOlderTime}, true); err == nil || code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for same Seq + older CreatedAt tie-breaker, got code=%d err=%v", code, err)
	}

	// 5. HIGHER WitnessRec.Seq with slightly earlier CreatedAt MUST succeed (Seq is primary)!
	higherSeqEv := makeSignedNIP35WithSeq(t, nostrPriv, edPriv, "Qwen/SeqModel", ih2, baseSeq+50, now.Add(-30*time.Second))
	if _, code, err := ns.UpsertBatch([]*syndicate.NostrEvent{higherSeqEv}, true); err != nil || code != http.StatusCreated {
		t.Fatalf("expected higher WitnessRec.Seq to win even with slightly earlier CreatedAt, got code=%d err=%v", code, err)
	}

	// 6. Monotonic saveSeq / lastSavedSeq: out-of-order stale persistSnapshot MUST NOT overwrite newer disk state!
	ns.mu.RLock()
	curSeq := ns.saveSeq
	ns.mu.RUnlock()
	staleSnap := map[string]*syndicate.NostrEvent{ih2: evBase}
	if err := ns.persistSnapshot(curSeq-1, staleSnap); err != nil {
		t.Fatalf("stale persistSnapshot returned unexpected error: %v", err)
	}
	reloaded, err := newNostrEventStore(dataDir, nostrPub, trusted)
	if err != nil {
		t.Fatal(err)
	}
	if list := reloaded.List(); len(list) != 1 || list[0].ID != higherSeqEv.ID {
		t.Fatalf("SECURITY: stale persistSnapshot overwrote newer disk state! got=%+v want=%s", list, higherSeqEv.ID)
	}

	// 7. ImportBatch validates all events and writes nostr_events.json ONCE (not N times!).
	mirrorDir := t.TempDir()
	mirrorStore, err := newNostrEventStore(mirrorDir, nostrPub, trusted)
	if err != nil {
		t.Fatal(err)
	}
	batch := make([]*syndicate.NostrEvent, 0, 27)
	for i := 0; i < 25; i++ {
		h := fmt.Sprintf("%064x", i+1000)
		batch = append(batch, makeSignedNIP35WithSeq(t, nostrPriv, edPriv, fmt.Sprintf("Qwen/Bulk-%02d", i), h, now.Unix(), now))
	}
	// Inject 1 wrong-pubkey event and 1 tampered event -> ImportBatch skips them without aborting valid events.
	batch = append(batch, makeSignedNIP35WithSeq(t, otherNostrPriv, edPriv, "Qwen/WrongPub", strings.Repeat("d1", 32), now.Unix(), now))
	badEv := makeSignedNIP35WithSeq(t, nostrPriv, edPriv, "Qwen/Tampered", strings.Repeat("d2", 32), now.Unix(), now)
	badEv.Content += " tampered"
	batch = append(batch, badEv)

	imported, err := mirrorStore.ImportBatch(batch, true)
	if err != nil {
		t.Fatalf("ImportBatch failed: %v", err)
	}
	if imported != 25 {
		t.Fatalf("expected 25 valid events imported, got %d", imported)
	}
	if gotWrites := mirrorStore.persistCount.Load(); gotWrites != 1 {
		t.Fatalf("expected ImportBatch to persist nostr_events.json ONCE (no O(N^2) fsync storm), got %d writes", gotWrites)
	}
	// Re-importing same batch is a no-op with 0 extra writes.
	imported2, err := mirrorStore.ImportBatch(batch, true)
	if err != nil || imported2 != 0 || mirrorStore.persistCount.Load() != 1 {
		t.Fatalf("expected idempotent re-import with 0 extra disk writes, got imported=%d writes=%d err=%v",
			imported2, mirrorStore.persistCount.Load(), err)
	}
}

func TestNostrWireFrameMarginAndConsecutiveRelayFailureBackoff(t *testing.T) {
	nostrPriv, nostrPub, err := syndicate.GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	edPub, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(edPub): true}
	now := time.Now().UTC().Truncate(time.Second)

	ns, err := newNostrEventStore(t.TempDir(), nostrPub, trusted)
	if err != nil {
		t.Fatal(err)
	}

	// 1. P2-2: validateEvent enforces +MaxEventWireMargin (4096B) headroom:
	//    rejects events in (512KiB - 4096, 512KiB) and accepts events at exact boundary 512KiB - 4096.
	baseEv := makeSignedNIP35ForAPITest(t, nostrPriv, edPriv, "Qwen/FrameMargin", strings.Repeat("a1", 32), now)
	baseEv.Content = ""
	if err := syndicate.SignEvent(baseEv, nostrPriv); err != nil {
		t.Fatal(err)
	}
	baseWire, err := marshalCompactNoEscape(baseEv)
	if err != nil {
		t.Fatal(err)
	}
	// Construct a signed event whose compact JSON size is DefaultMaxFrameBytes - MaxEventWireMargin + 1 (1 byte over budget).
	marginEv := cloneNostrEvent(baseEv)
	marginEv.Content = strings.Repeat("z", int(syndicate.DefaultMaxFrameBytes)-syndicate.MaxEventWireMargin+1-len(baseWire))
	if err := syndicate.SignEvent(marginEv, nostrPriv); err != nil {
		t.Fatal(err)
	}
	marginWire, err := marshalCompactNoEscape(marginEv)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(marginWire)) >= syndicate.DefaultMaxFrameBytes || int64(len(marginWire))+syndicate.MaxEventWireMargin <= syndicate.DefaultMaxFrameBytes {
		t.Fatalf("test setup error: expected len(marginWire) in (Cap-%d, Cap), got %d", syndicate.MaxEventWireMargin, len(marginWire))
	}
	if _, _, code, err := ns.validateEvent(marginEv, true); err == nil || code != http.StatusBadRequest {
		t.Fatalf("expected validateEvent to reject event within %dB wire frame margin with 400, got code=%d err=%v",
			syndicate.MaxEventWireMargin, code, err)
	}

	// Exact boundary event (len(safeWire) + MaxEventWireMargin == DefaultMaxFrameBytes) MUST be accepted!
	safeEv := cloneNostrEvent(baseEv)
	safeEv.Content = strings.Repeat("z", int(syndicate.DefaultMaxFrameBytes)-syndicate.MaxEventWireMargin-len(baseWire))
	if err := syndicate.SignEvent(safeEv, nostrPriv); err != nil {
		t.Fatal(err)
	}
	safeWire, err := marshalCompactNoEscape(safeEv)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(safeWire))+syndicate.MaxEventWireMargin != syndicate.DefaultMaxFrameBytes {
		t.Fatalf("test setup error: expected exact boundary len(safeWire)+%d == %d, got %d",
			syndicate.MaxEventWireMargin, syndicate.DefaultMaxFrameBytes, len(safeWire))
	}
	if _, _, code, err := ns.validateEvent(safeEv, true); err != nil || code != http.StatusOK {
		t.Fatalf("expected validateEvent to accept exact safe-margin boundary event, got code=%d err=%v", code, err)
	}

	// 2. P2-3: republishNostrOnce skips relays after 3 consecutive failures for BOTH transport errors
	//    (res == nil) AND persistent relay policy/auth/NOTICE rejections (res != nil, Accepted: false),
	//    while resetting consecutive errors on Accepted/Duplicate and publishing all events to healthy relays.
	for i := 0; i < 8; i++ {
		ih := fmt.Sprintf("%064x", i+500)
		ev := makeSignedNIP35ForAPITest(t, nostrPriv, edPriv, fmt.Sprintf("Qwen/Backoff-%02d", i), ih, now.Add(time.Duration(i)*time.Second))
		if _, _, err := ns.UpsertBatch([]*syndicate.NostrEvent{ev}, true); err != nil {
			t.Fatal(err)
		}
	}

	const (
		deadRelay         = "wss://dead.relay.example"
		restrictedRelay   = "wss://restricted.relay.example"
		noticeRelay       = "wss://notice.relay.example"
		intermittentRelay = "wss://intermittent.relay.example"
		healthyRelay      = "wss://healthy.relay.example"
	)
	attemptsByRelay := make(map[string]int)
	origPublish := publishEventToRelayFn
	publishEventToRelayFn = func(_ context.Context, relayURL string, ev *syndicate.NostrEvent, _ syndicate.RelayClientOptions) (*syndicate.PublishResult, error) {
		attemptsByRelay[relayURL]++
		n := attemptsByRelay[relayURL]
		switch relayURL {
		case deadRelay:
			return nil, errors.New("syndicate: dial relay timeout")
		case restrictedRelay:
			return &syndicate.PublishResult{
				Relay:    relayURL,
				EventID:  ev.ID,
				Accepted: false,
				Message:  "restricted: auth required",
			}, fmt.Errorf("syndicate: relay %s rejected event %s: restricted: auth required", relayURL, ev.ID)
		case noticeRelay:
			return &syndicate.PublishResult{
				Relay:    relayURL,
				EventID:  ev.ID,
				Accepted: false,
				Message:  "paid relay: pubkey not admitted",
			}, fmt.Errorf("syndicate: relay %s notice: paid relay: pubkey not admitted", relayURL)
		case intermittentRelay:
			// Fails 2 times, succeeds (Accepted) on #3 (resets counter), fails 2 times (#4,#5),
			// returns Duplicate on #6 (resets counter), succeeds on #7,#8 -> never reaches 3 consecutive!
			switch n {
			case 1, 2, 4, 5:
				return &syndicate.PublishResult{
					Relay:    relayURL,
					EventID:  ev.ID,
					Accepted: false,
					Message:  "error: temporary policy rejection",
				}, errors.New("temporary policy rejection")
			case 6:
				return &syndicate.PublishResult{
					Relay:     relayURL,
					EventID:   ev.ID,
					Accepted:  false,
					Duplicate: true,
					Message:   "duplicate: already have this event",
				}, errors.New("duplicate")
			default:
				return &syndicate.PublishResult{Relay: relayURL, EventID: ev.ID, Accepted: true}, nil
			}
		default:
			return &syndicate.PublishResult{Relay: relayURL, EventID: ev.ID, Accepted: true}, nil
		}
	}
	defer func() { publishEventToRelayFn = origPublish }()

	deduper, err := syndicate.NewBroadcastDeduper(filepath.Join(t.TempDir(), "dedup.json"))
	if err != nil {
		t.Fatal(err)
	}
	relays := []string{deadRelay, restrictedRelay, noticeRelay, intermittentRelay, healthyRelay}
	pub, skip, fail := republishNostrOnce(context.Background(), ns, deduper, relays, syndicate.RelayClientOptions{}, 0)

	for _, bad := range []string{deadRelay, restrictedRelay, noticeRelay} {
		if attemptsByRelay[bad] != nostrRelayMaxConsecutiveErrors {
			t.Fatalf("expected %s to stop after %d consecutive failures, got %d attempts",
				bad, nostrRelayMaxConsecutiveErrors, attemptsByRelay[bad])
		}
	}
	if attemptsByRelay[intermittentRelay] != 8 {
		t.Fatalf("expected intermittent relay (resets on Accepted/Duplicate) to process all 8 events, got %d", attemptsByRelay[intermittentRelay])
	}
	if attemptsByRelay[healthyRelay] != 8 {
		t.Fatalf("expected healthy relay to receive all 8 events, got %d", attemptsByRelay[healthyRelay])
	}
	// Expected counts:
	// - dead, restricted, notice: 3 fails + 5 skips each -> 9 fails, 15 skips
	// - intermittent: 3 published (#3,#7,#8), 1 duplicate skip (#6), 4 fails (#1,#2,#4,#5)
	// - healthy: 8 published
	// Total: pub=11, skip=16, fail=13.
	if pub != 11 || skip != 16 || fail != 13 {
		t.Fatalf("unexpected sweep counts: pub=%d skip=%d fail=%d (want 11, 16, 13)", pub, skip, fail)
	}
}
