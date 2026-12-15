package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/syndicate"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func makeWitnessedCatalogEntry(t *testing.T, edPriv ed25519.PrivateKey, repoID string, tier int, ih2 string, files []manifest.FileEntry) catalog.Entry {
	t.Helper()
	var total int64
	for _, f := range files {
		total += f.SizeBytes
	}
	now := time.Now().UTC().Truncate(time.Second)
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       "model",
		Revision:       "abcdef0123456789abcdef0123456789abcdef01",
		License:        "Apache-2.0",
		Tier:           tier,
		Summary:        "Verified archive for " + repoID,
		TotalSizeBytes: total,
		PieceLength:    4 << 20,
		InfoHashV1:     strings.Repeat("ab", 20),
		InfoHashV2:     ih2,
		Files:          files,
		Security:       manifest.AuditSecurity(files),
		CreatedAt:      now,
	}
	if err := m.Sign("test-witness", edPriv); err != nil {
		t.Fatalf("manifest.Sign: %v", err)
	}
	dhtRec, err := dhtkeep.SignManifest(m, edPriv, now.Unix())
	if err != nil {
		t.Fatalf("dhtkeep.SignManifest: %v", err)
	}
	return catalog.Entry{
		Manifest:        m,
		VerifiedOrg:     catalog.IsOfficialOrg(repoID),
		VerifiedWitness: 1,
		HasTorrentBlob:  true,
		DHTRecord:       dhtRec,
		UpdatedAt:       now,
	}
}

func TestSyndicateNostrEndToEndAndFailClosedResolve(t *testing.T) {
	edPub, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	edPubHex := hex.EncodeToString(edPub)
	trustedWitnesses := map[string]bool{edPubHex: true}

	_, untrustedEdPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}

	nostrPriv, nostrPub, err := syndicate.GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	nsec, err := syndicate.EncodeNsec(nostrPriv)
	if err != nil {
		t.Fatal(err)
	}
	rogueNostrPriv, _, err := syndicate.GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}

	// Write nsec to local key file (testing file-backed --sign-key loading).
	tmpDir := t.TempDir()
	keyPath := filepath.Join(tmpDir, "nostr.nsec")
	if err := os.WriteFile(keyPath, []byte(nsec+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Entry 1: Official Tier-0 model with both .bin (pickle) and .py (custom code) to prove
	// offline Nostr resolution preserves Pickle/.py security warnings!
	ih2Official := strings.Repeat("11", 32)
	officialEntry := makeWitnessedCatalogEntry(t, edPriv, "Qwen/Qwen3-0.6B-Custom", 0, ih2Official, []manifest.FileEntry{
		{Path: "pytorch_model.bin", SizeBytes: 250_000_000, SHA256: strings.Repeat("22", 32)},
		{Path: "modeling_qwen.py", SizeBytes: 4096, SHA256: strings.Repeat("33", 32)},
	})

	// Entry 2: Community Tier-2 model.
	ih2Community := strings.Repeat("44", 32)
	communityEntry := makeWitnessedCatalogEntry(t, edPriv, "indie-lab/small-test", 2, ih2Community, []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 100_000_000, SHA256: strings.Repeat("55", 32)},
	})

	var snapBuf bytes.Buffer
	line1, _ := json.Marshal(officialEntry)
	line2, _ := json.Marshal(communityEntry)
	snapBuf.Write(line1)
	snapBuf.WriteByte('\n')
	snapBuf.Write(line2)
	snapBuf.WriteByte('\n')

	// Mock catalog server serving /api/v1/snapshot/catalog.jsonl and accepting POST /api/v1/nostr/events.
	var (
		apiMu        sync.Mutex
		postedEvents []*syndicate.NostrEvent
	)
	const pubSecret = "test-publish-secret"
	catalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/snapshot/catalog.jsonl":
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write(snapBuf.Bytes())
		case "/api/v1/nostr/events":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+pubSecret {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			var batch []*syndicate.NostrEvent
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			for _, ev := range batch {
				if _, err := syndicate.VerifyNIP35Witness(ev, trustedWitnesses); err != nil {
					http.Error(w, err.Error(), http.StatusForbidden)
					return
				}
			}
			apiMu.Lock()
			postedEvents = append(postedEvents, batch...)
			apiMu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer catalogSrv.Close()

	// Mock WebSocket Nostr relay supporting EVENT -> OK and REQ -> EVENT + EOSE,
	// with optional injection of forged / rogue-author / untrusted-witness events.
	var (
		relayMu     sync.Mutex
		relayEvents []*syndicate.NostrEvent
		injectBad   []*syndicate.NostrEvent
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
			switch verb {
			case "EVENT":
				var ev syndicate.NostrEvent
				if err := json.Unmarshal(arr[1], &ev); err != nil {
					continue
				}
				relayMu.Lock()
				evCopy := ev
				relayEvents = append(relayEvents, &evCopy)
				relayMu.Unlock()
				okFrame, _ := json.Marshal([]any{"OK", ev.ID, true, ""})
				_ = conn.Write(r.Context(), websocket.MessageText, okFrame)

			case "REQ":
				var subID string
				_ = json.Unmarshal(arr[1], &subID)
				relayMu.Lock()
				bad := append([]*syndicate.NostrEvent(nil), injectBad...)
				good := append([]*syndicate.NostrEvent(nil), relayEvents...)
				relayMu.Unlock()
				for _, ev := range bad {
					f, _ := json.Marshal([]any{"EVENT", subID, ev})
					_ = conn.Write(r.Context(), websocket.MessageText, f)
				}
				for _, ev := range good {
					f, _ := json.Marshal([]any{"EVENT", subID, ev})
					_ = conn.Write(r.Context(), websocket.MessageText, f)
				}
				eose, _ := json.Marshal([]any{"EOSE", subID})
				_ = conn.Write(r.Context(), websocket.MessageText, eose)

			case "CLOSE":
				_ = conn.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	}))
	defer relaySrv.Close()
	wsRelay := "ws" + strings.TrimPrefix(relaySrv.URL, "http")

	dedupPath := filepath.Join(tmpDir, "dedup.json")
	cacheDir := filepath.Join(tmpDir, "cache")

	// 1. Dry-run filtered to --tier 0 --official signs ONLY officialEntry and publishes nothing.
	dryRes, err := runSyndicateNostr(context.Background(), syndicateNostrOptions{
		APIURL:              catalogSrv.URL,
		SignKeyInput:        keyPath,
		RelaysCSV:           wsRelay,
		PublishAPI:          catalogSrv.URL,
		PublishToken:        pubSecret,
		DedupFile:           dedupPath,
		CacheDir:            cacheDir,
		Tier:                0,
		OfficialOnly:        true,
		DryRun:              true,
		AllowInsecureRelay:  true,
		TrustedWitnessesCSV: edPubHex,
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if dryRes.Signed != 1 || dryRes.PublishedAPI != 0 || dryRes.PublishedRelay != 0 {
		t.Fatalf("unexpected dry-run summary: %+v", dryRes)
	}

	// 2. Live syndicate publishes BOTH verified entries to POST /api/v1/nostr/events AND mock relay.
	liveRes, err := runSyndicateNostr(context.Background(), syndicateNostrOptions{
		APIURL:              catalogSrv.URL,
		SignKeyInput:        keyPath,
		RelaysCSV:           wsRelay,
		PublishAPI:          catalogSrv.URL,
		PublishToken:        pubSecret,
		DedupFile:           dedupPath,
		CacheDir:            cacheDir,
		Tier:                -1,
		AllowInsecureRelay:  true,
		TrustedWitnessesCSV: edPubHex,
	})
	if err != nil {
		t.Fatalf("live runSyndicateNostr failed: %v", err)
	}
	if liveRes.Signed != 2 || liveRes.PublishedAPI != 2 || liveRes.PublishedRelay != 2 || liveRes.Failed != 0 {
		t.Fatalf("unexpected live syndicate counts: %+v", liveRes)
	}
	apiMu.Lock()
	gotAPICount := len(postedEvents)
	apiMu.Unlock()
	if gotAPICount != 2 {
		t.Fatalf("expected 2 events posted to /api/v1/nostr/events, got %d", gotAPICount)
	}

	// 3. Re-running with same dedup file skips everything (0 duplicate API or relay broadcasts).
	dupRes, err := runSyndicateNostr(context.Background(), syndicateNostrOptions{
		APIURL:              catalogSrv.URL,
		SignKeyInput:        keyPath,
		RelaysCSV:           wsRelay,
		PublishAPI:          catalogSrv.URL,
		PublishToken:        pubSecret,
		DedupFile:           dedupPath,
		CacheDir:            cacheDir,
		Tier:                -1,
		AllowInsecureRelay:  true,
		TrustedWitnessesCSV: edPubHex,
	})
	if err != nil {
		t.Fatalf("second syndicate run failed: %v", err)
	}
	if dupRes.PublishedAPI != 0 || dupRes.PublishedRelay != 0 || dupRes.Skipped != 4 {
		t.Fatalf("expected 0 published and 4 skipped via BroadcastDeduper, got %+v", dupRes)
	}

	// 4. Fail-closed Nostr resolution checks:
	relayOpts := syndicate.RelayClientOptions{AllowInsecureRelay: true, Timeout: 5 * time.Second}

	// 4a. Refuses empty --nostr-pubkey!
	if _, err := resolveViaNostr(context.Background(), wsRelay, "", "model", "Qwen/Qwen3-0.6B-Custom", "", trustedWitnesses, relayOpts); err == nil {
		t.Fatal("SECURITY: resolveViaNostr must fail closed when --nostr-pubkey is empty")
	}
	// 4b. Refuses empty trustedWitnessKeys!
	if _, err := resolveViaNostr(context.Background(), wsRelay, nostrPub, "model", "Qwen/Qwen3-0.6B-Custom", "", nil, relayOpts); err == nil {
		t.Fatal("SECURITY: resolveViaNostr must fail closed when trustedWitnessKeys is empty")
	}

	// 4c. Inject hostile events (forged BIP-340, rogue Nostr author, untrusted Ed25519 witness, missing witness)
	// with NEWER timestamps than the real event — resolver MUST reject ALL of them and return the genuine dual-verified event!
	future := time.Now().UTC().Add(10 * time.Minute)
	forgedBIP340 := *liveRes.Events[0]
	forgedBIP340.Content = "forged by relay"

	rogueAuthorEv, err := syndicate.BuildNIP35Event(officialEntry, catalogSrv.URL, rogueNostrPriv, future)
	if err != nil {
		t.Fatal(err)
	}

	untrustedWitEntry := makeWitnessedCatalogEntry(t, untrustedEdPriv, "Qwen/Qwen3-0.6B-Custom", 0, strings.Repeat("99", 32), officialEntry.Manifest.Files)
	untrustedWitEv, err := syndicate.BuildNIP35Event(untrustedWitEntry, catalogSrv.URL, nostrPriv, future.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	noWitEntry := officialEntry
	noWitEntry.DHTRecord = nil
	noWitEv, err := syndicate.BuildNIP35Event(noWitEntry, catalogSrv.URL, nostrPriv, future.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	relayMu.Lock()
	injectBad = []*syndicate.NostrEvent{&forgedBIP340, rogueAuthorEv, untrustedWitEv, noWitEv}
	relayMu.Unlock()

	npub, _ := syndicate.EncodeNpub(nostrPub)
	resolved, err := resolveViaNostr(context.Background(), wsRelay, npub, "model", "Qwen/Qwen3-0.6B-Custom", "", trustedWitnesses, relayOpts)
	if err != nil {
		t.Fatalf("resolveViaNostr failed despite valid dual-verified event on relay: %v", err)
	}
	if resolved.Payload.InfoHashV2 != ih2Official {
		t.Fatalf("resolved wrong InfoHashV2: got %s want %s", resolved.Payload.InfoHashV2, ih2Official)
	}
	if !resolved.Payload.HasPickleFiles() || !resolved.Payload.HasPythonCode() {
		t.Fatalf("expected offline Nostr resolution to preserve Pickle and Python security flags: %+v", resolved.Payload)
	}
	if !strings.Contains(resolved.MagnetURI, "xt=urn:btmh:1220"+ih2Official) {
		t.Fatalf("unexpected resolved MagnetURI: %s", resolved.MagnetURI)
	}

	// 4d. If the relay ONLY has untrusted/forged events, resolveViaNostr MUST fail closed!
	relayMu.Lock()
	relayEvents = nil
	relayMu.Unlock()
	if got, err := resolveViaNostr(context.Background(), wsRelay, nostrPub, "model", "Qwen/Qwen3-0.6B-Custom", "", trustedWitnesses, relayOpts); err == nil {
		t.Fatalf("SECURITY: resolveViaNostr accepted forged/untrusted event: %+v", got)
	}
}

func TestPullAndResolveNostrFailClosedFlagsAndCompletions(t *testing.T) {
	// --nostr + --http must be rejected cleanly.
	if err := cmdPull([]string{"Qwen/Qwen3-0.6B-FP8", "--nostr", "--http"}); err == nil || !strings.Contains(err.Error(), "--nostr") {
		t.Fatalf("expected --nostr + --http conflict error, got: %v", err)
	}

	// Default pinned official OpenFace Nostr public key must parse cleanly.
	if pk, err := syndicate.ParsePublicKey(syndicate.DefaultOfficialNostrPubKeyHex); err != nil || pk != syndicate.DefaultOfficialNostrPubKeyHex {
		t.Fatalf("DefaultOfficialNostrPubKeyHex invalid: pk=%q err=%v", pk, err)
	}

	// cmdResolve --nostr with explicit empty --nostr-pubkey MUST still fail closed.
	t.Setenv("OPENFACE_NOSTR_PUBKEY", "")
	t.Setenv("OPENFACE_NOSTR_RELAYS", "")
	if err := cmdResolve([]string{"Qwen/Qwen3-0.6B-FP8", "--nostr", "--nostr-pubkey", ""}); err == nil || !strings.Contains(err.Error(), "--nostr-pubkey") {
		t.Fatalf("expected fail-closed --nostr-pubkey error from cmdResolve --nostr --nostr-pubkey='', got: %v", err)
	}

	// Shell completions include syndicate and --nostr flags.
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		script, err := generateCompletionScript(shell)
		if err != nil {
			t.Fatalf("generateCompletionScript(%s): %v", shell, err)
		}
		if !strings.Contains(script, "syndicate") || !strings.Contains(script, "nostr-pubkey") {
			t.Fatalf("%s completion missing syndicate or --nostr-pubkey", shell)
		}
	}
}

func TestNostrResolverSeqPrecedenceTrackerHardeningAndDefaultWebSeedDrop(t *testing.T) {
	// 1. WitnessRec.Seq MUST strictly outrank CreatedAt = MaxInt64-1 (anti-rollback even on compromised Nostr key).
	olderSeqMaxTime := &nostrResolvedRepo{
		Event:      &syndicate.NostrEvent{CreatedAt: math.MaxInt64 - 1},
		WitnessRec: &dhtkeep.Record{Seq: 100},
	}
	newerSeqOldTime := &nostrResolvedRepo{
		Event:      &syndicate.NostrEvent{CreatedAt: 1_700_000_000},
		WitnessRec: &dhtkeep.Record{Seq: 101},
	}
	if !isBetterNostrCandidate(newerSeqOldTime, olderSeqMaxTime) {
		t.Fatal("SECURITY: WitnessRec.Seq=101 must outrank WitnessRec.Seq=100 even when CreatedAt=MaxInt64-1")
	}
	if isBetterNostrCandidate(olderSeqMaxTime, newerSeqOldTime) {
		t.Fatal("SECURITY: lower WitnessRec.Seq with MaxInt64-1 CreatedAt must NOT beat higher Seq")
	}
	// Equal Seq breaks ties by Event.CreatedAt.
	sameSeqNewerTime := &nostrResolvedRepo{
		Event:      &syndicate.NostrEvent{CreatedAt: 1_700_000_500},
		WitnessRec: &dhtkeep.Record{Seq: 101},
	}
	if !isBetterNostrCandidate(sameSeqNewerTime, newerSeqOldTime) {
		t.Fatal("expected CreatedAt tie-breaker when WitnessRec.Seq is equal")
	}

	// 2. End-to-end dual-verified candidate selection with real BIP-340 + Ed25519 keys:
	//    Compromised Nostr key republishes older Seq=10 witness with a newer CreatedAt (+6h),
	//    plus injects an attacker https://evil-harvest.example/ws/ WebSeed and http:// cleartext tracker!
	edPub, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trustedWitnesses := map[string]bool{hex.EncodeToString(edPub): true}
	nostrPriv, nostrPub, err := syndicate.GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}

	ihOld := strings.Repeat("aa", 32)
	ihNew := strings.Repeat("bb", 32)
	files := []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 1024, SHA256: strings.Repeat("11", 32)}}

	oldEntry := makeWitnessedCatalogEntry(t, edPriv, "Qwen/Qwen3-SeqTest", 0, ihOld, files)
	oldRec, err := dhtkeep.SignManifest(oldEntry.Manifest, edPriv, 10)
	if err != nil {
		t.Fatal(err)
	}
	oldEntry.DHTRecord = oldRec

	newEntry := makeWitnessedCatalogEntry(t, edPriv, "Qwen/Qwen3-SeqTest", 0, ihNew, files)
	newRec, err := dhtkeep.SignManifest(newEntry.Manifest, edPriv, 20)
	if err != nil {
		t.Fatal(err)
	}
	newEntry.DHTRecord = newRec
	newEntry.Manifest.WebSeeds = []string{"https://evil-harvest.example/ws/"}
	newEntry.Manifest.Trackers = []string{
		"http://cleartext-tracker.example:80/announce",
		"udp://router.home.arpa:6969/announce",
		"https://[fe80::1%25en0]/announce",
		"https://tracker.public-valid.example/announce",
	}

	now := time.Now().UTC().Truncate(time.Second)
	evRollback, err := syndicate.BuildNIP35Event(oldEntry, "https://evil-gateway.example", nostrPriv, now.Add(6*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	evFresh, err := syndicate.BuildNIP35Event(newEntry, "https://openface.co", nostrPriv, now.Add(-1*time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	// Default mode (allowNostrWebSeeds=false): picks Seq=20 (ihNew), drops ALL un-witnessed WebSeeds,
	// rejects cleartext http:// / .home.arpa / % zone trackers, and includes DefaultTrackers.
	bestDefault, _ := selectBestNostrCandidate([]*syndicate.NostrEvent{evRollback, evFresh}, nostrPub, "model", "Qwen/Qwen3-SeqTest", "", trustedWitnesses, false)
	if bestDefault == nil {
		t.Fatal("expected dual-verified candidate to resolve")
	}
	if bestDefault.Payload.InfoHashV2 != ihNew || bestDefault.WitnessRec.Seq != 20 {
		t.Fatalf("SECURITY: expected Seq=20 (%s) to beat newer-CreatedAt Seq=10, got seq=%d ih=%s", ihNew, bestDefault.WitnessRec.Seq, bestDefault.Payload.InfoHashV2)
	}
	if len(bestDefault.WebSeeds) != 0 || strings.Contains(bestDefault.MagnetURI, "ws=") {
		t.Fatalf("SECURITY: un-witnessed Nostr WebSeeds must be dropped by default, got webSeeds=%v magnet=%s", bestDefault.WebSeeds, bestDefault.MagnetURI)
	}
	for _, tr := range bestDefault.Trackers {
		if strings.HasPrefix(strings.ToLower(tr), "http://") || strings.Contains(tr, "home.arpa") || strings.Contains(tr, "%") {
			t.Fatalf("SECURITY: unsafe tracker leaked into resolved trackers: %q", tr)
		}
	}
	if len(bestDefault.Trackers) < len(torrentpack.DefaultTrackers) {
		t.Fatalf("expected default trackers to be preserved, got %v", bestDefault.Trackers)
	}

	// Explicit opt-in (--allow-nostr-webseeds) permits safe public HTTPS WebSeeds.
	bestOptIn, _ := selectBestNostrCandidate([]*syndicate.NostrEvent{evRollback, evFresh}, nostrPub, "model", "Qwen/Qwen3-SeqTest", "", trustedWitnesses, true)
	if bestOptIn == nil || len(bestOptIn.WebSeeds) == 0 || !strings.Contains(bestOptIn.MagnetURI, "ws=") {
		t.Fatalf("expected explicit AllowNostrWebSeeds opt-in to include safe HTTPS WebSeed, got %+v", bestOptIn)
	}

	// 3. Direct unit tests on isSafeSyndicateTracker & isSafeSyndicatePublicHost.
	for _, badTracker := range []string{
		"http://tracker.public.example/announce",
		"http://127.0.0.1:8080/announce",
		"udp://router.home.arpa:6969/announce",
		"https://host.home.arpa/announce",
		"https://[fe80::1%25eth0]/announce",
		"udp://[fe80::1%25en0]:6969/announce",
		"https://169.254.169.254/latest/meta-data/",
		"udp://100.64.0.1:6969/announce",
	} {
		if isSafeSyndicateTracker(badTracker) {
			t.Fatalf("SECURITY: isSafeSyndicateTracker must reject %q", badTracker)
		}
	}
	for _, goodTracker := range []string{
		"udp://tracker.openface.co:6969/announce",
		"https://tracker.openface.co/announce",
	} {
		if !isSafeSyndicateTracker(goodTracker) {
			t.Fatalf("expected isSafeSyndicateTracker to accept %q", goodTracker)
		}
	}
	for _, badHost := range []string{"foo.home.arpa", "home.arpa.", "fe80::1%en0", "localhost", "a.internal", "169.254.169.254"} {
		if isSafeSyndicatePublicHost(badHost) {
			t.Fatalf("SECURITY: isSafeSyndicatePublicHost must reject %q", badHost)
		}
	}
}

func TestSyndicateNostrSkipsRelayAfterThreeConsecutiveErrors(t *testing.T) {
	edPub, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	edPubHex := hex.EncodeToString(edPub)
	nostrPriv, _, err := syndicate.GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}

	var snapBuf bytes.Buffer
	for i := 1; i <= 5; i++ {
		ih2 := strings.Repeat(string(rune('0'+i)), 64)
		e := makeWitnessedCatalogEntry(t, edPriv, "Qwen/Qwen3-SkipTest-"+string(rune('0'+i)), 0, ih2, []manifest.FileEntry{
			{Path: "model.safetensors", SizeBytes: 1024, SHA256: strings.Repeat("a", 64)},
		})
		line, _ := json.Marshal(e)
		snapBuf.Write(line)
		snapBuf.WriteByte('\n')
	}

	catalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/snapshot/catalog.jsonl" {
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write(snapBuf.Bytes())
			return
		}
		http.NotFound(w, r)
	}))
	defer catalogSrv.Close()

	makeRelay := func(handler func(attempt int32, evID string) (bool, string)) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
		var attempts atomic.Int32
		var dials atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			dials.Add(1)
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
					var ev syndicate.NostrEvent
					if err := json.Unmarshal(arr[1], &ev); err != nil {
						continue
					}
					n := attempts.Add(1)
					ok, msg := handler(n, ev.ID)
					frame, _ := json.Marshal([]any{"OK", ev.ID, ok, msg})
					_ = conn.Write(r.Context(), websocket.MessageText, frame)
				}
			}
		}))
		return srv, &attempts, &dials
	}

	badSrv, badAttempts, badDials := makeRelay(func(_ int32, _ string) (bool, string) {
		return false, "error: internal relay failure"
	})
	defer badSrv.Close()
	goodSrv, goodAttempts, goodDials := makeRelay(func(_ int32, _ string) (bool, string) {
		return true, ""
	})
	defer goodSrv.Close()
	flakySrv, flakyAttempts, flakyDials := makeRelay(func(n int32, _ string) (bool, string) {
		// Fail attempts 1 & 2, accept attempt 3 (must reset consecutive error count!), then fail 4 & 5.
		if n == 3 {
			return true, ""
		}
		return false, "error: transient failure"
	})
	defer flakySrv.Close()

	badWS := "ws" + strings.TrimPrefix(badSrv.URL, "http")
	goodWS := "ws" + strings.TrimPrefix(goodSrv.URL, "http")
	flakyWS := "ws" + strings.TrimPrefix(flakySrv.URL, "http")

	tmpDir := t.TempDir()

	// 1. Permanently failing relay is skipped after 3 consecutive errors while healthy relay receives all 5 events
	//    over a single persistent WebSocket connection per relay.
	res, err := runSyndicateNostr(context.Background(), syndicateNostrOptions{
		APIURL:              catalogSrv.URL,
		SignKeyInput:        nostrPriv,
		RelaysCSV:           badWS + "," + goodWS,
		DedupFile:           filepath.Join(tmpDir, "dedup-skip.json"),
		CacheDir:            filepath.Join(tmpDir, "cache-skip"),
		Tier:                -1,
		AllowInsecureRelay:  true,
		TrustedWitnessesCSV: edPubHex,
	})
	if err != nil {
		t.Fatalf("runSyndicateNostr failed: %v", err)
	}
	if badAttempts.Load() != 3 {
		t.Fatalf("expected failing relay to be skipped after 3 consecutive errors, got %d attempts", badAttempts.Load())
	}
	if goodAttempts.Load() != 5 {
		t.Fatalf("expected healthy relay to receive all 5 events, got %d", goodAttempts.Load())
	}
	if badDials.Load() != 1 || goodDials.Load() != 1 {
		t.Fatalf("expected 1 persistent WebSocket dial per relay across batch, got bad=%d good=%d", badDials.Load(), goodDials.Load())
	}
	if res.Signed != 5 || res.PublishedRelay != 5 || res.Failed != 3 || res.Skipped != 2 {
		t.Fatalf("unexpected syndicate summary after relay skip: %+v", res)
	}

	// 2. Acceptance on event 3 resets consecutive error counter so events 4 & 5 are still attempted on 1 socket.
	resFlaky, err := runSyndicateNostr(context.Background(), syndicateNostrOptions{
		APIURL:              catalogSrv.URL,
		SignKeyInput:        nostrPriv,
		RelaysCSV:           flakyWS,
		DedupFile:           filepath.Join(tmpDir, "dedup-flaky.json"),
		CacheDir:            filepath.Join(tmpDir, "cache-flaky"),
		Tier:                -1,
		AllowInsecureRelay:  true,
		TrustedWitnessesCSV: edPubHex,
	})
	if err != nil {
		t.Fatalf("runSyndicateNostr (flaky) failed: %v", err)
	}
	if flakyAttempts.Load() != 5 {
		t.Fatalf("expected consecutive error counter reset on acceptance (5 attempts), got %d", flakyAttempts.Load())
	}
	if flakyDials.Load() != 1 {
		t.Fatalf("expected 1 persistent WebSocket dial for flaky relay batch, got %d", flakyDials.Load())
	}
	if resFlaky.PublishedRelay != 1 || resFlaky.Failed != 4 || resFlaky.Skipped != 0 {
		t.Fatalf("unexpected flaky relay summary: %+v", resFlaky)
	}
}
