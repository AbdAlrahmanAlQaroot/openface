package syndicate

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/coder/websocket"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/manifest"
)

func makeTestEntryWithWitness(t *testing.T, edPriv ed25519.PrivateKey, fileCount int) catalog.Entry {
	t.Helper()
	ih2 := strings.Repeat("ab", 32)
	ih1 := strings.Repeat("cd", 20)
	files := make([]manifest.FileEntry, 0, fileCount)
	var totalSize int64
	for i := 0; i < fileCount; i++ {
		sz := int64((i + 1) * 1024 * 1024)
		name := fmt.Sprintf("shard-%03d.gguf", i)
		if i == 0 {
			name = "model-Q4_K_M.gguf"
		}
		sum := sha256.Sum256([]byte(name))
		files = append(files, manifest.FileEntry{
			Path:       name,
			SizeBytes:  sz,
			SHA256:     hex.EncodeToString(sum[:]),
			PiecesRoot: hex.EncodeToString(sum[:]),
			Format:     "gguf",
		})
		totalSize += sz
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen3-32B-GGUF",
		RepoType:       "model",
		Revision:       "a1b2c3d4e5f60718293a",
		Subset:         "q4_k_m",
		License:        "Apache-2.0",
		Tier:           0,
		Summary:        `Fast <quantized> weights & "benchmark" archive`,
		TotalSizeBytes: totalSize,
		PieceLength:    4 << 20,
		InfoHashV1:     ih1,
		InfoHashV2:     ih2,
		Trackers: []string{
			"udp://tracker.openface.co:6969/announce",
			"http://127.0.0.1:6969/announce",       // MUST be stripped (private/loopback)
			"http://169.254.169.254/latest/meta",   // MUST be stripped (metadata)
			"http://10.0.0.5:8080/announce",        // MUST be stripped (RFC1918)
			"udp://tracker.opentrackr.org:1337/announce",
		},
		WebSeeds: []string{
			"https://mirror.example.org/models/",
			"http://127.0.0.1:9000/secret/", // MUST be stripped
		},
		Files:     files,
		CreatedAt: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC),
	}
	var dhtRec *dhtkeep.Record
	if edPriv != nil {
		rec, err := dhtkeep.SignManifest(m, edPriv, time.Now().UTC().Unix())
		if err != nil {
			t.Fatalf("SignManifest: %v", err)
		}
		dhtRec = rec
	}
	return catalog.Entry{
		Manifest:       m,
		VerifiedOrg:    true,
		HasTorrentBlob: true,
		DHTRecord:      dhtRec,
		UpstreamStatus: catalog.UpstreamDeleted,
	}
}

func TestBech32NIP19VectorsAndKeys(t *testing.T) {
	// Official NIP-19 test vector:
	// pubkey hex 3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d
	// -> npub180cvv07tjdrrgpa0j7j7tmnyl2yr6yr7l8j4s3evf6u64th6gkwsyjh6w6
	const (
		vecPubHex = "3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d"
		vecNpub   = "npub180cvv07tjdrrgpa0j7j7tmnyl2yr6yr7l8j4s3evf6u64th6gkwsyjh6w6"
	)
	gotNpub, err := EncodeNpub(vecPubHex)
	if err != nil {
		t.Fatalf("EncodeNpub: %v", err)
	}
	if gotNpub != vecNpub {
		t.Fatalf("EncodeNpub mismatch: got %q want %q", gotNpub, vecNpub)
	}
	gotHex, err := ParsePublicKey(vecNpub)
	if err != nil {
		t.Fatalf("ParsePublicKey(npub): %v", err)
	}
	if gotHex != vecPubHex {
		t.Fatalf("ParsePublicKey mismatch: got %q want %q", gotHex, vecPubHex)
	}

	// Private key hex <-> nsec round-trip.
	privHex, pubHex, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatalf("GenerateNostrKeypair: %v", err)
	}
	nsec, err := EncodeNsec(privHex)
	if err != nil {
		t.Fatalf("EncodeNsec: %v", err)
	}
	if !strings.HasPrefix(nsec, "nsec1") {
		t.Fatalf("expected nsec1 prefix, got %q", nsec)
	}
	_, derivedFromHex, err := ParsePrivateKey(privHex)
	if err != nil {
		t.Fatalf("ParsePrivateKey(hex): %v", err)
	}
	_, derivedFromNsec, err := ParsePrivateKey(nsec)
	if err != nil {
		t.Fatalf("ParsePrivateKey(nsec): %v", err)
	}
	if derivedFromHex != pubHex || derivedFromNsec != pubHex {
		t.Fatalf("derived pubkey mismatch: hex=%s nsec=%s want=%s", derivedFromHex, derivedFromNsec, pubHex)
	}

	// Reject corrupted checksum, mixed case, zero key, and scalar >= n.
	badNsec := nsec[:len(nsec)-1] + "q"
	if badNsec == nsec {
		badNsec = nsec[:len(nsec)-1] + "p"
	}
	if _, _, err := ParsePrivateKey(badNsec); err == nil {
		t.Fatal("expected error for corrupted nsec checksum")
	}
	if _, err := ParsePublicKey("Npub" + vecNpub[4:]); err == nil {
		t.Fatal("expected error for mixed-case npub")
	}
	if _, _, err := ParsePrivateKey(strings.Repeat("00", 32)); err == nil {
		t.Fatal("expected error for all-zero secp256k1 private key")
	}
	if _, _, err := ParsePrivateKey(strings.Repeat("ff", 32)); err == nil {
		t.Fatal("expected error for scalar >= curve order n")
	}
}

func TestNIP01CanonicalSerializationNoHTMLEscaping(t *testing.T) {
	privHex, pubHex, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	ev := &NostrEvent{
		PubKey:    pubHex,
		CreatedAt: 1700000000,
		Kind:      KindTorrent,
		Tags:      [][]string{{"title", `Model <v2> & "quote"`}, {"t", "openface"}},
		Content:   "Line1\nLine2\t<tag>&\"quoted\"\\slash",
	}
	raw, err := SerializeEvent(ev)
	if err != nil {
		t.Fatalf("SerializeEvent: %v", err)
	}
	s := string(raw)
	if strings.Contains(s, `\u003c`) || strings.Contains(s, `\u003e`) || strings.Contains(s, `\u0026`) {
		t.Fatalf("NIP-01 violation: HTML-escaped characters present in serialized payload: %s", s)
	}
	if !strings.Contains(s, `<v2> & \"quote\"`) {
		t.Fatalf("expected raw <v2> & in serialized event, got: %s", s)
	}

	// Sign with nsec and verify strictly.
	nsec, err := EncodeNsec(privHex)
	if err != nil {
		t.Fatal(err)
	}
	if err := SignEvent(ev, nsec); err != nil {
		t.Fatalf("SignEvent: %v", err)
	}
	wantSum := sha256.Sum256(raw)
	if ev.ID != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("event ID mismatch: got %s want %s", ev.ID, hex.EncodeToString(wantSum[:]))
	}
	if err := VerifyEvent(ev); err != nil {
		t.Fatalf("VerifyEvent failed on valid event: %v", err)
	}
}

func TestBuildNIP35EventDeterministicAndDualCryptoWitness(t *testing.T) {
	nostrPriv, nostrPub, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	edPub, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trustedWitnesses := map[string]bool{hex.EncodeToString(edPub): true}

	// Use 80 files to verify clean 64-file cap and event size hygiene.
	entry := makeTestEntryWithWitness(t, edPriv, 80)
	now := time.Date(2026, 12, 14, 15, 30, 0, 0, time.UTC)

	ev1, err := BuildNIP35Event(entry, "https://openface.co", nostrPriv, now)
	if err != nil {
		t.Fatalf("BuildNIP35Event #1: %v", err)
	}
	ev2, err := BuildNIP35Event(entry, "https://openface.co", nostrPriv, now)
	if err != nil {
		t.Fatalf("BuildNIP35Event #2: %v", err)
	}
	// Deterministic signing (RFC 6979 BIP-340 nonce).
	if ev1.ID != ev2.ID || ev1.Sig != ev2.Sig || ev1.PubKey != nostrPub {
		t.Fatalf("expected deterministic kind:2003 event ID & signature: ev1=(%s,%s) ev2=(%s,%s)", ev1.ID, ev1.Sig, ev2.ID, ev2.Sig)
	}
	if ev1.Kind != KindTorrent {
		t.Fatalf("expected kind %d, got %d", KindTorrent, ev1.Kind)
	}

	// Verify serialized size well under 512 KiB.
	wire, err := marshalJSONNoEscape(ev1)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire) >= 512*1024 {
		t.Fatalf("event size %d exceeds 512 KiB limit", len(wire))
	}

	// Inspect tags.
	var (
		fileTags    int
		hasX        bool
		hasBTMH     bool
		hasTitle    bool
		hasSize     bool
		hasD        bool
		hasRepo     bool
		hasWitness  bool
		hasWSOpen   bool
		hasWSHF     bool
		topics      = map[string]bool{}
		trackers    []string
	)
	for _, tag := range ev1.Tags {
		if len(tag) == 0 {
			continue
		}
		switch tag[0] {
		case "x":
			hasX = tag[1] == entry.Manifest.InfoHashV1
		case "btmh":
			hasBTMH = tag[1] == "1220"+entry.Manifest.InfoHashV2
		case "title":
			hasTitle = tag[1] == "Qwen/Qwen3-32B-GGUF [q4_k_m]"
		case "size":
			hasSize = tag[1] == fmt.Sprintf("%d", entry.Manifest.TotalSizeBytes)
		case "d":
			hasD = tag[1] == "model:Qwen/Qwen3-32B-GGUF:q4_k_m:a1b2c3d4e5f60718293a"
		case "openface_repo":
			hasRepo = len(tag) == 5 && tag[1] == "model" && tag[2] == "Qwen/Qwen3-32B-GGUF" && tag[3] == "q4_k_m" && tag[4] == "a1b2c3d4e5f60718293a"
		case "openface_witness":
			hasWitness = len(tag) == 3 && tag[1] == hex.EncodeToString(edPub)
		case "file":
			fileTags++
			if len(tag) != 5 {
				t.Fatalf("expected 5 elements in file tag, got %v", tag)
			}
		case "tracker":
			trackers = append(trackers, tag[1])
		case "webseed":
			if strings.HasPrefix(tag[1], "https://openface.co/ws/model/Qwen/Qwen3-32B-GGUF/a1b2c3d4e5f60718293a/") {
				hasWSOpen = true
			}
			if strings.HasPrefix(tag[1], "https://huggingface.co/Qwen/Qwen3-32B-GGUF/resolve/a1b2c3d4e5f60718293a/") {
				hasWSHF = true
			}
			if strings.Contains(tag[1], "127.0.0.1") {
				t.Fatalf("unsafe private webseed leaked: %s", tag[1])
			}
		case "t":
			topics[tag[1]] = true
		}
	}
	if !hasX || !hasBTMH || !hasTitle || !hasSize || !hasD || !hasRepo || !hasWitness || !hasWSOpen || !hasWSHF {
		t.Fatalf("missing required tags: x=%v btmh=%v title=%v size=%v d=%v repo=%v witness=%v wsOpen=%v wsHF=%v",
			hasX, hasBTMH, hasTitle, hasSize, hasD, hasRepo, hasWitness, hasWSOpen, hasWSHF)
	}
	if fileTags != MaxNIP35FileTags {
		t.Fatalf("expected file tags capped at %d, got %d", MaxNIP35FileTags, fileTags)
	}
	for _, tr := range trackers {
		if strings.Contains(tr, "127.0.0.1") || strings.Contains(tr, "169.254.") || strings.Contains(tr, "10.0.0.") {
			t.Fatalf("unsafe private tracker leaked into NIP-35 event: %s", tr)
		}
	}
	if len(trackers) != 2 {
		t.Fatalf("expected 2 safe public trackers, got %v", trackers)
	}
	for _, wantTopic := range []string{"openface", "openface:model:qwen/qwen3-32b-gguf", "tier0", "gguf", "rescued", "official"} {
		if !topics[wantTopic] {
			t.Fatalf("expected topic tag %q in %+v", wantTopic, topics)
		}
	}

	// Dual-Crypto Trust Bridge verification: valid event + trusted witness succeeds!
	gotRec, err := VerifyNIP35Witness(ev1, trustedWitnesses)
	if err != nil {
		t.Fatalf("VerifyNIP35Witness failed on valid dual-signed event: %v", err)
	}
	if gotRec == nil || gotRec.PublicKeyHex != hex.EncodeToString(edPub) {
		t.Fatalf("unexpected verified witness record: %+v", gotRec)
	}

	// Negative 1: Fail-closed when trustedWitnessKeys is empty.
	if _, err := VerifyNIP35Witness(ev1, nil); err == nil {
		t.Fatal("SECURITY: VerifyNIP35Witness must fail closed with empty trustedWitnessKeys")
	}

	// Negative 2: Tampered content fails VerifyEvent and VerifyNIP35Witness.
	tamperedContent := cloneEvent(ev1)
	tamperedContent.Content += " tampered"
	if err := VerifyEvent(tamperedContent); err == nil {
		t.Fatal("expected VerifyEvent failure for tampered content")
	}
	if _, err := VerifyNIP35Witness(tamperedContent, trustedWitnesses); err == nil {
		t.Fatal("expected VerifyNIP35Witness failure for tampered content")
	}

	// Negative 3: Tampered tag fails VerifyEvent.
	tamperedTag := cloneEvent(ev1)
	tamperedTag.Tags = append(tamperedTag.Tags, []string{"t", "injected"})
	if err := VerifyEvent(tamperedTag); err == nil {
		t.Fatal("expected VerifyEvent failure for tampered tags")
	}

	// Negative 4: Tampered signature fails VerifyEvent.
	tamperedSig := cloneEvent(ev1)
	if tamperedSig.Sig[0] == 'a' {
		tamperedSig.Sig = "b" + tamperedSig.Sig[1:]
	} else {
		tamperedSig.Sig = "a" + tamperedSig.Sig[1:]
	}
	if err := VerifyEvent(tamperedSig); err == nil {
		t.Fatal("expected VerifyEvent failure for tampered BIP-340 signature")
	}

	// Negative 5: Valid Nostr BIP-340 signature, but UNTRUSTED Ed25519 witness key!
	otherEdPub, otherEdPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	untrustedEntry := makeTestEntryWithWitness(t, otherEdPriv, 2)
	untrustedEv, err := BuildNIP35Event(untrustedEntry, "https://openface.co", nostrPriv, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyEvent(untrustedEv); err != nil {
		t.Fatalf("untrusted witness event should still pass raw BIP-340 VerifyEvent: %v", err)
	}
	if _, err := VerifyNIP35Witness(untrustedEv, trustedWitnesses); err == nil {
		t.Fatalf("SECURITY: untrusted Ed25519 witness %s was accepted!", hex.EncodeToString(otherEdPub))
	}

	// Negative 6: Valid Nostr BIP-340 signature, forged/tampered Ed25519 witness signature!
	forgedRec := *entry.DHTRecord
	if forgedRec.SigHex[0] == '0' {
		forgedRec.SigHex = "1" + forgedRec.SigHex[1:]
	} else {
		forgedRec.SigHex = "0" + forgedRec.SigHex[1:]
	}
	forgedEntry := entry
	forgedEntry.DHTRecord = &forgedRec
	forgedEv, err := BuildNIP35Event(forgedEntry, "https://openface.co", nostrPriv, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyNIP35Witness(forgedEv, trustedWitnesses); err == nil {
		t.Fatal("SECURITY: forged Ed25519 witness signature was accepted!")
	}

	// Negative 7: Valid Ed25519 witness for InfoHash A, re-signed on a NIP-35 event claiming InfoHash B!
	swapEv := cloneEvent(ev1)
	for i, tag := range swapEv.Tags {
		if len(tag) >= 2 && tag[0] == "btmh" {
			swapEv.Tags[i] = []string{"btmh", "1220" + strings.Repeat("99", 32)}
		}
	}
	if err := SignEvent(swapEv, nostrPriv); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyNIP35Witness(swapEv, trustedWitnesses); err == nil {
		t.Fatal("SECURITY: mismatched btmh vs openface_witness InfoHashV2 was accepted!")
	}

	// Negative 8: Cross-repo replay (valid Ed25519 witness for Qwen, event claims DifferentOrg/Repo).
	crossRepoEv := cloneEvent(ev1)
	for i, tag := range crossRepoEv.Tags {
		if len(tag) >= 3 && tag[0] == "openface_repo" {
			crossRepoEv.Tags[i] = []string{"openface_repo", "model", "EvilOrg/Spoofed", "q4_k_m", "a1b2c3d4e5f60718293a"}
		}
	}
	if err := SignEvent(crossRepoEv, nostrPriv); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyNIP35Witness(crossRepoEv, trustedWitnesses); err == nil {
		t.Fatal("SECURITY: cross-repo openface_witness replay was accepted!")
	}
}

func TestRelayPublishQueryFrameCapAndKeylessMirrorRebroadcast(t *testing.T) {
	nostrPriv, nostrPub, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	roguePriv, _, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	edPub, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trustedWitnesses := map[string]bool{hex.EncodeToString(edPub): true}

	entry := makeTestEntryWithWitness(t, edPriv, 3)
	now := time.Now().UTC().Truncate(time.Second)
	validEv, err := BuildNIP35Event(entry, "https://openface.co", nostrPriv, now)
	if err != nil {
		t.Fatal(err)
	}
	rogueEv, err := BuildNIP35Event(entry, "https://openface.co", roguePriv, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	forgedEv := cloneEvent(validEv)
	forgedEv.Content = "forged by hostile relay"

	var (
		mu          sync.Mutex
		stored      []*NostrEvent
		rateLimitOn bool
		sendHuge    bool
		injectJunk  bool
	)

	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(1 << 20)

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
				var ev NostrEvent
				if err := json.Unmarshal(arr[1], &ev); err != nil {
					continue
				}
				mu.Lock()
				rl := rateLimitOn
				if !rl {
					evCopy := ev
					stored = append(stored, &evCopy)
				}
				mu.Unlock()
				if rl {
					resp, _ := json.Marshal([]any{"OK", ev.ID, false, "rate-limited: slow down"})
					_ = conn.Write(r.Context(), websocket.MessageText, resp)
				} else {
					resp, _ := json.Marshal([]any{"OK", ev.ID, true, ""})
					_ = conn.Write(r.Context(), websocket.MessageText, resp)
				}

			case "REQ":
				var subID string
				_ = json.Unmarshal(arr[1], &subID)
				mu.Lock()
				huge := sendHuge
				junk := injectJunk
				snapshot := append([]*NostrEvent(nil), stored...)
				mu.Unlock()

				if huge {
					big := strings.Repeat("A", 128*1024)
					frame, _ := json.Marshal([]any{"NOTICE", big})
					_ = conn.Write(r.Context(), websocket.MessageText, frame)
					return
				}
				if junk {
					// Inject forged event AND wrong-author event before valid stored events.
					f1, _ := marshalJSONNoEscape([]any{"EVENT", subID, forgedEv})
					_ = conn.Write(r.Context(), websocket.MessageText, f1)
					f2, _ := marshalJSONNoEscape([]any{"EVENT", subID, rogueEv})
					_ = conn.Write(r.Context(), websocket.MessageText, f2)
				}
				for _, ev := range snapshot {
					f, _ := marshalJSONNoEscape([]any{"EVENT", subID, ev})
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
	wsURL := "ws" + strings.TrimPrefix(relaySrv.URL, "http")

	// 1. Keyless mirror rebroadcast: deserialize pre-signed JSON with ZERO private keys in scope!
	presignedBytes, err := marshalJSONNoEscape(validEv)
	if err != nil {
		t.Fatal(err)
	}
	var mirrorEv NostrEvent
	if err := json.Unmarshal(presignedBytes, &mirrorEv); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyNIP35Witness(&mirrorEv, trustedWitnesses); err != nil {
		t.Fatalf("keyless mirror witness verification failed: %v", err)
	}

	opts := RelayClientOptions{AllowInsecureRelay: true, Timeout: 5 * time.Second}
	pubRes, err := PublishEventToRelay(context.Background(), wsURL, &mirrorEv, opts)
	if err != nil || !pubRes.Accepted || pubRes.EventID != mirrorEv.ID {
		t.Fatalf("PublishEventToRelay failed: res=%+v err=%v", pubRes, err)
	}

	// 2. Rate-limit handling returns ErrRelayRateLimited cleanly.
	mu.Lock()
	rateLimitOn = true
	mu.Unlock()
	rlRes, err := PublishEventToRelay(context.Background(), wsURL, &mirrorEv, opts)
	if !errors.Is(err, ErrRelayRateLimited) || rlRes == nil || !rlRes.RateLimited {
		t.Fatalf("expected ErrRelayRateLimited, got res=%+v err=%v", rlRes, err)
	}
	mu.Lock()
	rateLimitOn = false
	injectJunk = true
	mu.Unlock()

	// 3. Query verifies EVERY returned event and drops forged + wrong-author events!
	queryOpts := opts
	queryOpts.Subset = "q4_k_m"
	got, err := QueryNIP35FromRelays(context.Background(), []string{wsURL}, []string{nostrPub}, "model", "Qwen/Qwen3-32B-GGUF", queryOpts)
	if err != nil {
		t.Fatalf("QueryNIP35FromRelays failed: %v", err)
	}
	if len(got) != 1 || got[0].ID != validEv.ID {
		t.Fatalf("expected strictly 1 verified allowed-author event, got %d (%+v)", len(got), got)
	}

	// 4. Frame-cap protection rejects oversized relay frames!
	mu.Lock()
	sendHuge = true
	mu.Unlock()
	smallOpts := RelayClientOptions{
		AllowInsecureRelay: true,
		Timeout:            5 * time.Second,
		MaxFrameBytes:      4096,
	}
	if _, err := QueryNIP35FromRelays(context.Background(), []string{wsURL}, []string{nostrPub}, "", "", smallOpts); err == nil {
		t.Fatal("expected frame-cap error when relay sends 128 KiB frame exceeding 4 KiB MaxFrameBytes")
	}
}

func TestRelaySSRFBlocking(t *testing.T) {
	privHex, _, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	ev, err := BuildNIP35Event(makeTestEntryWithWitness(t, edPriv, 1), "https://openface.co", privHex, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	blockedURLs := []string{
		"ws://relay.damus.io",
		"ws://127.0.0.1:8080/relay",
		"wss://127.0.0.1:8443/relay",
		"wss://[::1]:8443/relay",
		"wss://localhost:8443/relay",
		"wss://169.254.169.254/latest/meta-data",
		"wss://10.0.0.1/relay",
		"wss://172.16.0.1/relay",
		"wss://192.168.1.1/relay",
		"wss://100.64.0.1/relay",
		"http://relay.damus.io",
		"https://relay.damus.io",
		"wss://user:pass@relay.damus.io",
	}
	strictOpts := RelayClientOptions{AllowInsecureRelay: false, Timeout: 2 * time.Second}

	for _, u := range blockedURLs {
		if _, err := PublishEventToRelay(context.Background(), u, ev, strictOpts); !errors.Is(err, ErrRelayBlocked) {
			t.Errorf("SECURITY: PublishEventToRelay(%q) expected ErrRelayBlocked, got err=%v", u, err)
		}
		if _, err := NewRelayPublisher(u, strictOpts); !errors.Is(err, ErrRelayBlocked) {
			t.Errorf("SECURITY: NewRelayPublisher(%q) expected ErrRelayBlocked, got err=%v", u, err)
		}
		if _, err := QueryNIP35FromRelays(context.Background(), []string{u}, nil, "", "", strictOpts); !errors.Is(err, ErrRelayBlocked) {
			t.Errorf("SECURITY: QueryNIP35FromRelays(%q) expected ErrRelayBlocked, got err=%v", u, err)
		}
	}

	// Also prove that newSafeRelayHTTPClient's post-DNS transport blocks loopback BEFORE TCP connect!
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	client, tr := newSafeRelayHTTPClient(RelayClientOptions{AllowInsecureRelay: false})
	defer tr.CloseIdleConnections()
	resp, err := client.Get(srv.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("SECURITY: safe relay transport dialed loopback server %s when AllowInsecureRelay=false", srv.URL)
	}
	if !strings.Contains(err.Error(), "blocked connection") && !strings.Contains(err.Error(), "blocked request to local/private host") {
		t.Fatalf("expected fastfetch SSRF block error, got: %v", err)
	}
}

func TestBroadcastDeduperPersistence(t *testing.T) {
	dedupPath := filepath.Join(t.TempDir(), "nostr_broadcast_dedup.json")
	d1, err := NewBroadcastDeduper(dedupPath)
	if err != nil {
		t.Fatalf("NewBroadcastDeduper: %v", err)
	}

	repo := "Qwen/Qwen3-0.6B-FP8"
	rev := "abc123def456"
	ih2 := strings.Repeat("12", 32)
	relay := "wss://relay.damus.io"
	wantKey := repo + "|" + rev + "|" + ih2 + "|" + relay
	if gotKey := BroadcastDedupKey(repo, rev, strings.ToUpper(ih2), relay); gotKey != wantKey {
		t.Fatalf("dedup key mismatch: got %q want %q", gotKey, wantKey)
	}

	if d1.Has(repo, rev, ih2, relay) {
		t.Fatal("expected Has=false before Mark")
	}
	if err := d1.Mark(repo, rev, ih2, relay, "ev-id-1"); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if !d1.Has(repo, rev, ih2, relay) {
		t.Fatal("expected Has=true after Mark")
	}
	if d1.Has(repo, rev, ih2, "wss://nos.lol") {
		t.Fatal("expected Has=false for distinct relay")
	}

	// Reload from disk (simulating server restart).
	d2, err := NewBroadcastDeduper(dedupPath)
	if err != nil {
		t.Fatalf("reload NewBroadcastDeduper: %v", err)
	}
	if !d2.Has(repo, rev, ih2, relay) || d2.Len() != 1 {
		t.Fatalf("expected persisted dedup entry after restart, has=%v len=%d", d2.Has(repo, rev, ih2, relay), d2.Len())
	}
}

func TestBIP340OfficialVectors(t *testing.T) {
	// Official BIP-340 test vectors (sign + verify) proving bit-for-bit compliance.
	vectors := []struct {
		name string
		sk   string
		pk   string
		aux  string
		msg  string
		sig  string
	}{
		{
			name: "bip340-vec0",
			sk:   "0000000000000000000000000000000000000000000000000000000000000003",
			pk:   "f9308a019258c31049344f85f89d5229b531c845836f99b08601f113bce036f9",
			aux:  "0000000000000000000000000000000000000000000000000000000000000000",
			msg:  "0000000000000000000000000000000000000000000000000000000000000000",
			sig:  "e907831f80848d1069a5371b402410364bdf1c5f8307b0084c55f1ce2dca821525f66a4a85ea8b71e482a74f382d2ce5ebeee8fdb2172f477df4900d310536c0",
		},
		{
			name: "bip340-vec1",
			sk:   "b7e151628aed2a6abf7158809cf4f3c762e7160f38b4da56a784d9045190cfef",
			pk:   "dff1d77f2a671c5f36183726db2341be58feae1da2deced843240f7b502ba659",
			aux:  "0000000000000000000000000000000000000000000000000000000000000001",
			msg:  "243f6a8885a308d313198a2e03707344a4093822299f31d0082efa98ec4e6c89",
			sig:  "6896bd60eeae296db48a229ff71dfe071bde413e6d43f917dc8dcf8c78de33418906d11ac976abccb20b091292bff4ea897efcb639ea871cfa95f6de339e4b0a",
		},
	}
	for _, tc := range vectors {
		t.Run(tc.name, func(t *testing.T) {
			priv, pubHex, err := ParsePrivateKey(tc.sk)
			if err != nil {
				t.Fatalf("ParsePrivateKey: %v", err)
			}
			if pubHex != tc.pk {
				t.Fatalf("pubkey mismatch: got %s want %s", pubHex, tc.pk)
			}
			auxBytes, _ := hex.DecodeString(tc.aux)
			var aux [32]byte
			copy(aux[:], auxBytes)
			msgBytes, _ := hex.DecodeString(tc.msg)
			sig, err := schnorr.Sign(priv, msgBytes, schnorr.CustomNonce(aux))
			if err != nil {
				t.Fatalf("schnorr.Sign: %v", err)
			}
			if got := hex.EncodeToString(sig.Serialize()); got != tc.sig {
				t.Fatalf("signature mismatch:\n got: %s\nwant: %s", got, tc.sig)
			}
			pubRaw, _ := hex.DecodeString(tc.pk)
			pub, err := schnorr.ParsePubKey(pubRaw)
			if err != nil {
				t.Fatalf("schnorr.ParsePubKey: %v", err)
			}
			parsedSig, err := schnorr.ParseSignature(sig.Serialize())
			if err != nil {
				t.Fatalf("schnorr.ParseSignature: %v", err)
			}
			if !parsedSig.Verify(msgBytes, pub) {
				t.Fatalf("schnorr.Signature.Verify failed on official vector")
			}
		})
	}
}

func cloneEvent(ev *NostrEvent) *NostrEvent {
	cp := *ev
	cp.Tags = make([][]string, len(ev.Tags))
	for i, tag := range ev.Tags {
		cp.Tags[i] = append([]string(nil), tag...)
	}
	return &cp
}

func TestVerifyNIP35WitnessAuditHardening(t *testing.T) {
	nostrPriv, _, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	edPub, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	otherEdPub, otherEdPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(edPub): true}
	now := time.Now().UTC().Truncate(time.Second)

	entry := makeTestEntryWithWitness(t, edPriv, 2)
	baseEv, err := BuildNIP35Event(entry, "https://openface.co", nostrPriv, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyNIP35Witness(baseEv, trusted); err != nil {
		t.Fatalf("baseline VerifyNIP35Witness failed: %v", err)
	}

	// 1. Missing openface_repo tag MUST be rejected (no VerifySelf fallback -> blocks repo-swap!).
	noRepo := cloneEvent(baseEv)
	filtered := make([][]string, 0, len(noRepo.Tags))
	for _, tag := range noRepo.Tags {
		if len(tag) > 0 && tag[0] == "openface_repo" {
			continue
		}
		filtered = append(filtered, tag)
	}
	noRepo.Tags = filtered
	if err := SignEvent(noRepo, nostrPriv); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyNIP35Witness(noRepo, trusted); err == nil {
		t.Fatal("SECURITY: VerifyNIP35Witness accepted event missing openface_repo tag")
	}

	// 2. Duplicate openface_repo tags (conflicting or repeated) MUST be rejected.
	dupRepo := cloneEvent(baseEv)
	dupRepo.Tags = append(dupRepo.Tags, []string{"openface_repo", "model", "EvilOrg/Spoofed", "q4_k_m", entry.Manifest.Revision})
	if err := SignEvent(dupRepo, nostrPriv); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyNIP35Witness(dupRepo, trusted); err == nil {
		t.Fatal("SECURITY: VerifyNIP35Witness accepted duplicate openface_repo tags")
	}

	// 3. Malformed openface_repo (len != 5 or empty revision) MUST be rejected.
	shortRepo := cloneEvent(baseEv)
	for i, tag := range shortRepo.Tags {
		if len(tag) > 0 && tag[0] == "openface_repo" {
			shortRepo.Tags[i] = []string{"openface_repo", "model", "Qwen/Qwen3-32B-GGUF", "q4_k_m"}
		}
	}
	if err := SignEvent(shortRepo, nostrPriv); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyNIP35Witness(shortRepo, trusted); err == nil {
		t.Fatal("SECURITY: VerifyNIP35Witness accepted 4-element openface_repo tag without revision")
	}

	// 4. Conflicting d tag MUST be rejected.
	badD := cloneEvent(baseEv)
	for i, tag := range badD.Tags {
		if len(tag) > 0 && tag[0] == "d" {
			badD.Tags[i] = []string{"d", "model:EvilOrg/Spoofed:q4_k_m:" + entry.Manifest.Revision}
		}
	}
	if err := SignEvent(badD, nostrPriv); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyNIP35Witness(badD, trusted); err == nil {
		t.Fatal("SECURITY: VerifyNIP35Witness accepted conflicting d tag")
	}

	// 5. Duplicate conflicting x tags MUST be rejected.
	badX := cloneEvent(baseEv)
	badX.Tags = append(badX.Tags, []string{"x", strings.Repeat("99", 20)})
	if err := SignEvent(badX, nostrPriv); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyNIP35Witness(badX, trusted); err == nil {
		t.Fatal("SECURITY: VerifyNIP35Witness accepted duplicate conflicting x tags")
	}

	// 6. >32 (manifest.MaxAttestations) openface_witness tags MUST be rejected.
	tooManyWit := cloneEvent(baseEv)
	untrustedRec, err := dhtkeep.SignManifest(entry.Manifest, otherEdPriv, now.Unix())
	if err != nil {
		t.Fatal(err)
	}
	rawUntrusted, _ := marshalJSONNoEscape(untrustedRec)
	b64Untrusted := base64.StdEncoding.EncodeToString(rawUntrusted)
	for i := 0; i < manifest.MaxAttestations; i++ {
		tooManyWit.Tags = append(tooManyWit.Tags, []string{"openface_witness", hex.EncodeToString(otherEdPub), b64Untrusted})
	}
	if err := SignEvent(tooManyWit, nostrPriv); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyNIP35Witness(tooManyWit, trusted); err == nil {
		t.Fatal("SECURITY: VerifyNIP35Witness accepted event with >32 openface_witness tags")
	}

	// 7. Mixed untrusted + trusted witness within cap (<=32) still succeeds cleanly.
	mixedWit := cloneEvent(baseEv)
	mixedWit.Tags = append([][]string{{"openface_witness", hex.EncodeToString(otherEdPub), b64Untrusted}}, mixedWit.Tags...)
	if err := SignEvent(mixedWit, nostrPriv); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyNIP35Witness(mixedWit, trusted); err != nil {
		t.Fatalf("expected mixed untrusted+trusted witness within cap to verify: %v", err)
	}

	// 8. Future timestamp skew (> +24h) and non-positive CreatedAt (<= 0) MUST be rejected.
	for _, badTS := range []int64{0, -100, now.Add(25 * time.Hour).Unix(), math.MaxInt64} {
		evBadTS := cloneEvent(baseEv)
		evBadTS.CreatedAt = badTS
		if err := SignEvent(evBadTS, nostrPriv); err != nil {
			t.Fatal(err)
		}
		if err := VerifyEvent(evBadTS); err == nil {
			t.Fatalf("SECURITY: VerifyEvent accepted out-of-bounds created_at=%d", badTS)
		}
		if _, err := VerifyNIP35Witness(evBadTS, trusted); err == nil {
			t.Fatalf("SECURITY: VerifyNIP35Witness accepted out-of-bounds created_at=%d", badTS)
		}
	}
}

func TestSyndicateP2HardeningUTF8TrackersRelaysAndDeduperBatch(t *testing.T) {
	// 1. Invalid UTF-8 rejected in SerializeEvent, and appendNIP01JSONString emits raw UTF-8 U+FFFD (\xef\xbf\xbd).
	_, pubHex, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	invalidEv := &NostrEvent{
		PubKey:    pubHex,
		CreatedAt: time.Now().UTC().Unix(),
		Kind:      KindTorrent,
		Tags:      [][]string{{"t", "openface"}},
		Content:   "bad\xffutf8",
	}
	if _, err := SerializeEvent(invalidEv); err == nil {
		t.Fatal("expected SerializeEvent to reject invalid UTF-8 content")
	}
	invalidTagEv := &NostrEvent{
		PubKey:    pubHex,
		CreatedAt: time.Now().UTC().Unix(),
		Kind:      KindTorrent,
		Tags:      [][]string{{"title", "bad\xfe"}},
		Content:   "ok",
	}
	if _, err := SerializeEvent(invalidTagEv); err == nil {
		t.Fatal("expected SerializeEvent to reject invalid UTF-8 tag")
	}
	encoded := string(appendNIP01JSONString(nil, "a\xffb"))
	if encoded != "\"a\xef\xbf\xbdb\"" {
		t.Fatalf("appendNIP01JSONString mismatch on invalid UTF-8: got %q", encoded)
	}

	// 2. isSafePublicTrackerURL rejects cleartext http:// trackers (udp:// and https:// only).
	if isSafePublicTrackerURL("http://tracker.opentrackr.org:1337/announce") {
		t.Fatal("SECURITY: isSafePublicTrackerURL must reject cleartext http:// tracker")
	}
	if !isSafePublicTrackerURL("udp://tracker.openface.co:6969/announce") || !isSafePublicTrackerURL("https://tracker.openface.co/announce") {
		t.Fatal("expected udp:// and https:// public trackers to pass")
	}

	// 3. ValidateRelayURL rejects IPv6 zone IDs, .home.arpa, and non-canonical IPv4 literals.
	for _, badRelay := range []string{
		"wss://[fe80::1%25eth0]:443/relay",
		"wss://[::1%25lo0]/relay",
		"wss://relay.home.arpa/ws",
		"wss://home.arpa/ws",
		"wss://127.1/relay",
		"wss://2130706433/relay",
		"wss://0177.0.0.1/relay",
	} {
		if _, err := ValidateRelayURL(badRelay, false); !errors.Is(err, ErrRelayBlocked) {
			t.Errorf("SECURITY: ValidateRelayURL(%q, false) expected ErrRelayBlocked, got %v", badRelay, err)
		}
	}
	// Even with allowInsecure=true, zone IDs must remain blocked.
	if _, err := ValidateRelayURL("ws://[fe80::1%25eth0]:8080/relay", true); !errors.Is(err, ErrRelayBlocked) {
		t.Errorf("SECURITY: ValidateRelayURL should reject zone ID even when allowInsecure=true, got %v", err)
	}

	// 4. BroadcastDeduper coalesces fsync barriers and supports deferred batch + Flush().
	dedupPath := filepath.Join(t.TempDir(), "batch_dedup.json")
	d, err := NewBroadcastDeduper(dedupPath)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		d.MarkDeferred("org/repo", "rev1", fmt.Sprintf("%064x", i+1), "wss://relay.damus.io", fmt.Sprintf("ev-%d", i))
	}
	if d.writeCount != 0 || d.syncCount != 0 {
		t.Fatalf("expected 0 writes/syncs before Flush in deferred mode, got writes=%d syncs=%d", d.writeCount, d.syncCount)
	}
	if err := d.Flush(); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}
	if d.writeCount != 1 || d.syncCount != 1 {
		t.Fatalf("expected exactly 1 write and 1 fsync on Flush, got writes=%d syncs=%d", d.writeCount, d.syncCount)
	}
	// Idempotent second Flush does no work.
	if err := d.Flush(); err != nil {
		t.Fatal(err)
	}
	if d.writeCount != 1 || d.syncCount != 1 {
		t.Fatalf("expected clean second Flush to be a no-op, got writes=%d syncs=%d", d.writeCount, d.syncCount)
	}
	reloaded, err := NewBroadcastDeduper(dedupPath)
	if err != nil || reloaded.Len() != 20 {
		t.Fatalf("expected 20 reloaded dedup entries, got len=%d err=%v", reloaded.Len(), err)
	}

	// Non-deferred MarkKey burst (< dedupSyncEvery) avoids per-call fsync until Flush().
	dedupPath2 := filepath.Join(t.TempDir(), "burst_dedup.json")
	d2, err := NewBroadcastDeduper(dedupPath2)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if err := d2.MarkKey(fmt.Sprintf("k-%d", i), "ev"); err != nil {
			t.Fatal(err)
		}
	}
	if d2.syncCount != 0 {
		t.Fatalf("expected 0 per-call fsyncs for 10 MarkKey calls, got %d", d2.syncCount)
	}
	if err := d2.Flush(); err != nil {
		t.Fatal(err)
	}
	if d2.syncCount != 1 {
		t.Fatalf("expected 1 coalesced fsync after Flush, got %d", d2.syncCount)
	}
}

type inMemPipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newInMemPipeListener() *inMemPipeListener {
	return &inMemPipeListener{
		conns:  make(chan net.Conn, 16),
		closed: make(chan struct{}),
	}
}

func (l *inMemPipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *inMemPipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *inMemPipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}
}

func (l *inMemPipeListener) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	c1, c2 := net.Pipe()
	select {
	case l.conns <- c2:
		return c1, nil
	case <-l.closed:
		_ = c1.Close()
		_ = c2.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = c1.Close()
		_ = c2.Close()
		return nil, ctx.Err()
	}
}

func TestNIP35Over64ArchivesIndexedTopicResolution(t *testing.T) {
	nostrPriv, nostrPub, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}

	// Build 105 syndicated archives (archive #1 is oldest, well past DefaultMaxEvents = 64!).
	const totalArchives = 105
	baseTime := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	stored := make([]*NostrEvent, 0, totalArchives+1)
	var archive1 *NostrEvent
	var dataset2 *NostrEvent
	for i := 1; i <= totalArchives; i++ {
		repoType := "model"
		repoID := fmt.Sprintf("Org%03d/Model%03d", i, i)
		if i == 2 {
			repoType = "dataset"
			repoID = "Org002/Dataset002"
		}
		m := manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         repoID,
			RepoType:       repoType,
			Revision:       fmt.Sprintf("rev%03d", i),
			License:        "Apache-2.0",
			Tier:           0,
			TotalSizeBytes: int64(i) * 1024 * 1024,
			PieceLength:    4 << 20,
			InfoHashV1:     fmt.Sprintf("%040x", i),
			InfoHashV2:     fmt.Sprintf("%064x", i),
			Files: []manifest.FileEntry{
				{Path: "weights.safetensors", SizeBytes: int64(i) * 1024 * 1024, SHA256: fmt.Sprintf("%064x", i+1000)},
			},
			CreatedAt: baseTime.Add(time.Duration(i) * time.Second),
		}
		rec, err := dhtkeep.SignManifest(m, edPriv, int64(i))
		if err != nil {
			t.Fatal(err)
		}
		ev, err := BuildNIP35Event(catalog.Entry{
			Manifest:       m,
			HasTorrentBlob: true,
			DHTRecord:      rec,
		}, "https://openface.co", nostrPriv, baseTime.Add(time.Duration(i)*time.Second))
		if err != nil {
			t.Fatalf("BuildNIP35Event(%d): %v", i, err)
		}
		stored = append(stored, ev)
		if i == 1 {
			archive1 = ev
		}
		if i == 2 {
			dataset2 = ev
		}
	}

	// Add a pre-existing legacy event (newest timestamp, ONLY ["t", "openface"] without targeted #t tag)
	// to verify backward-compatibility fallback REQ.
	legacyEntry := makeTestEntryWithWitness(t, edPriv, 1)
	legacyEntry.Manifest.RepoID = "LegacyOrg/OldModel"
	legacyEntry.Manifest.Subset = ""
	legacyEntry.Manifest.InfoHashV2 = strings.Repeat("77", 32)
	legacyEntry.Manifest.InfoHashV1 = strings.Repeat("88", 20)
	legacyEv, err := BuildNIP35Event(legacyEntry, "https://openface.co", nostrPriv, baseTime.Add(500*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	strippedTags := make([][]string, 0, len(legacyEv.Tags))
	for _, tag := range legacyEv.Tags {
		if len(tag) >= 2 && tag[0] == "t" && strings.HasPrefix(tag[1], "openface:") {
			continue
		}
		strippedTags = append(strippedTags, tag)
	}
	legacyEv.Tags = strippedTags
	if err := SignEvent(legacyEv, nostrPriv); err != nil {
		t.Fatal(err)
	}
	stored = append(stored, legacyEv)

	var (
		mu             sync.Mutex
		seenTopics     [][]string
		closeOnCloseOp bool
	)

	relayHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(1 << 20)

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
			case "REQ":
				if len(arr) < 3 {
					continue
				}
				var subID string
				_ = json.Unmarshal(arr[1], &subID)
				var filter struct {
					Kinds   []int    `json:"kinds"`
					Authors []string `json:"authors"`
					Topics  []string `json:"#t"`
					Limit   int      `json:"limit"`
				}
				_ = json.Unmarshal(arr[2], &filter)

				mu.Lock()
				seenTopics = append(seenTopics, append([]string(nil), filter.Topics...))
				mu.Unlock()

				// Strictly enforce NIP-01 filter matching (kinds, authors, #t) + newest-first sort + limit.
				kindSet := make(map[int]bool, len(filter.Kinds))
				for _, k := range filter.Kinds {
					kindSet[k] = true
				}
				authorSet := make(map[string]bool, len(filter.Authors))
				for _, a := range filter.Authors {
					authorSet[a] = true
				}
				topicSet := make(map[string]bool, len(filter.Topics))
				for _, tv := range filter.Topics {
					topicSet[tv] = true
				}

				var matched []*NostrEvent
				for _, ev := range stored {
					if len(kindSet) > 0 && !kindSet[ev.Kind] {
						continue
					}
					if len(authorSet) > 0 && !authorSet[ev.PubKey] {
						continue
					}
					if len(topicSet) > 0 {
						hitTopic := false
						for _, tag := range ev.Tags {
							if len(tag) >= 2 && tag[0] == "t" && topicSet[tag[1]] {
								hitTopic = true
								break
							}
						}
						if !hitTopic {
							continue
						}
					}
					matched = append(matched, ev)
				}
				sort.Slice(matched, func(i, j int) bool {
					if matched[i].CreatedAt != matched[j].CreatedAt {
						return matched[i].CreatedAt > matched[j].CreatedAt
					}
					return matched[i].ID < matched[j].ID
				})
				if filter.Limit > 0 && len(matched) > filter.Limit {
					matched = matched[:filter.Limit]
				}
				for _, ev := range matched {
					frame, _ := marshalJSONNoEscape([]any{"EVENT", subID, ev})
					_ = conn.Write(r.Context(), websocket.MessageText, frame)
				}
				eose, _ := json.Marshal([]any{"EOSE", subID})
				_ = conn.Write(r.Context(), websocket.MessageText, eose)

			case "CLOSE":
				mu.Lock()
				shouldClose := closeOnCloseOp
				mu.Unlock()
				if shouldClose {
					_ = conn.CloseNow()
					return
				}
			}
		}
	})

	pipeLn := newInMemPipeListener()
	srv := &http.Server{Handler: relayHandler}
	go func() { _ = srv.Serve(pipeLn) }()
	defer func() {
		_ = srv.Close()
		_ = pipeLn.Close()
	}()

	httpClient := &http.Client{
		Transport: &http.Transport{DialContext: pipeLn.DialContext},
	}
	opts := normalizeRelayOptions(RelayClientOptions{AllowInsecureRelay: true, Timeout: 5 * time.Second})
	dial := func(dialCtx context.Context) (*websocket.Conn, error) {
		c, _, err := websocket.Dial(dialCtx, "ws://inmem-relay.local", &websocket.DialOptions{HTTPClient: httpClient})
		if err != nil {
			return nil, err
		}
		c.SetReadLimit(opts.MaxFrameBytes)
		return c, nil
	}
	allowedSet := map[string]bool{nostrPub: true}

	// 1. Exact resolution of Archive #1 (oldest of 105 > 64 limit) with wantType="model".
	res1, err := queryRelayWithDialer(context.Background(), "ws://inmem-relay.local", dial, []string{nostrPub}, allowedSet, "model", "Org001/Model001", opts)
	if err != nil {
		t.Fatalf("query archive #1 (typed) failed: %v", err)
	}
	if len(res1) != 1 || res1[0].ID != archive1.ID {
		t.Fatalf("expected exact resolution of archive #1 (%s), got %d events: %+v", archive1.ID, len(res1), res1)
	}
	mu.Lock()
	if len(seenTopics) != 1 || len(seenTopics[0]) != 1 || seenTopics[0][0] != "openface:model:org001/model001" {
		t.Fatalf("expected single targeted #t query [openface:model:org001/model001], got %+v", seenTopics)
	}
	seenTopics = nil
	mu.Unlock()

	// 2. Exact resolution of Archive #1 with wantType="" (queries both model + dataset targeted #t, NOT "openface").
	res1Untyped, err := queryRelayWithDialer(context.Background(), "ws://inmem-relay.local", dial, []string{nostrPub}, allowedSet, "", "Org001/Model001", opts)
	if err != nil {
		t.Fatalf("query archive #1 (untyped) failed: %v", err)
	}
	if len(res1Untyped) != 1 || res1Untyped[0].ID != archive1.ID {
		t.Fatalf("expected exact untyped resolution of archive #1, got %d events", len(res1Untyped))
	}
	mu.Lock()
	if len(seenTopics) != 1 || len(seenTopics[0]) != 2 ||
		seenTopics[0][0] != "openface:model:org001/model001" ||
		seenTopics[0][1] != "openface:dataset:org001/model001" {
		t.Fatalf("expected untyped targeted #t query for model+dataset, got %+v", seenTopics)
	}
	seenTopics = nil
	mu.Unlock()

	// 3. Exact resolution of Archive #2 (dataset, oldest dataset outside top-64).
	res2, err := queryRelayWithDialer(context.Background(), "ws://inmem-relay.local", dial, []string{nostrPub}, allowedSet, "", "Org002/Dataset002", opts)
	if err != nil || len(res2) != 1 || res2[0].ID != dataset2.ID {
		t.Fatalf("expected exact resolution of dataset #2 (%s), got len=%d err=%v", dataset2.ID, len(res2), err)
	}
	mu.Lock()
	seenTopics = nil
	mu.Unlock()

	// 4. Backward-compatibility fallback: legacy event lacking targeted #t resolves via 2nd REQ with ["openface"].
	resLegacy, err := queryRelayWithDialer(context.Background(), "ws://inmem-relay.local", dial, []string{nostrPub}, allowedSet, "model", "LegacyOrg/OldModel", opts)
	if err != nil || len(resLegacy) != 1 || resLegacy[0].ID != legacyEv.ID {
		t.Fatalf("expected fallback REQ to resolve legacy event (%s), got len=%d err=%v", legacyEv.ID, len(resLegacy), err)
	}
	mu.Lock()
	if len(seenTopics) != 2 ||
		len(seenTopics[0]) != 1 || seenTopics[0][0] != "openface:model:legacyorg/oldmodel" ||
		len(seenTopics[1]) != 1 || seenTopics[1][0] != "openface" {
		t.Fatalf("expected targeted REQ followed by [openface] fallback REQ, got %+v", seenTopics)
	}
	seenTopics = nil
	closeOnCloseOp = true
	mu.Unlock()

	// 5. Fallback still succeeds even when a non-persistent relay closes the socket upon CLOSE of sub #1.
	resLegacyRedial, err := queryRelayWithDialer(context.Background(), "ws://inmem-relay.local", dial, []string{nostrPub}, allowedSet, "model", "LegacyOrg/OldModel", opts)
	if err != nil || len(resLegacyRedial) != 1 || resLegacyRedial[0].ID != legacyEv.ID {
		t.Fatalf("expected fallback REQ to redial & resolve legacy event on non-persistent relay, got len=%d err=%v", len(resLegacyRedial), err)
	}
}

func TestBuildNIP35EventWireFrameMarginAndDeduperInitialLastSync(t *testing.T) {
	nostrPriv, nostrPub, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)

	if MaxEventWireMargin != 4096 {
		t.Fatalf("expected MaxEventWireMargin == 4096, got %d", MaxEventWireMargin)
	}

	// 1. Measure baseline event size (0 files so maxBuiltEventBytes file-tag pruning does not shift size)
	//    and construct an event whose rawWire lands inside the MaxEventWireMargin (4096-byte) headroom
	//    (len(rawWire) < DefaultMaxFrameBytes && len(rawWire)+MaxEventWireMargin > DefaultMaxFrameBytes).
	baseEntry := makeTestEntryWithWitness(t, edPriv, 0)
	baseEntry.Manifest.Summary = ""
	baseEv, err := BuildNIP35Event(baseEntry, "https://openface.co", nostrPriv, now)
	if err != nil {
		t.Fatalf("baseline BuildNIP35Event: %v", err)
	}
	baseWire, err := marshalJSONNoEscape(baseEv)
	if err != nil {
		t.Fatal(err)
	}

	// Adding N 'x' bytes to Summary adds N+2 bytes to JSON content (Summary + "\n" + meta,
	// where "\n" escapes to 2 bytes `\n`).
	// Target len(rawWire) = DefaultMaxFrameBytes - MaxEventWireMargin + 1 (1 byte inside margin -> MUST be rejected!).
	targetMarginLen := int(DefaultMaxFrameBytes) - MaxEventWireMargin + 1
	padLen := targetMarginLen - len(baseWire) - 2
	edgeEntry := makeTestEntryWithWitness(t, edPriv, 0)
	edgeEntry.Manifest.Summary = strings.Repeat("x", padLen)
	if _, err := BuildNIP35Event(edgeEntry, "https://openface.co", nostrPriv, now); err == nil {
		t.Fatalf("expected BuildNIP35Event to reject event within %d-byte wire frame margin (target rawWire=%d, cap=%d)",
			MaxEventWireMargin, targetMarginLen, DefaultMaxFrameBytes)
	}

	// Just inside the safe margin (len(rawWire) + MaxEventWireMargin == DefaultMaxFrameBytes):
	// MUST succeed AND round-trip cleanly through QueryNIP35FromRelays without hitting SetReadLimit!
	safePadLen := int(DefaultMaxFrameBytes) - MaxEventWireMargin - len(baseWire) - 2
	safeEntry := makeTestEntryWithWitness(t, edPriv, 0)
	// Include some HTML-escapable characters (<, >, &) to simulate relays that re-encode JSON with HTML escaping.
	const htmlPrefix = "<tag>&\"quote\" "
	safeEntry.Manifest.Summary = htmlPrefix + strings.Repeat("x", safePadLen-len(htmlPrefix)-2)
	safeEv, err := BuildNIP35Event(safeEntry, "https://openface.co", nostrPriv, now)
	if err != nil {
		t.Fatalf("expected safe-margin event to build cleanly, got: %v", err)
	}
	safeWire, err := marshalJSONNoEscape(safeEv)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(safeWire))+MaxEventWireMargin != DefaultMaxFrameBytes {
		t.Fatalf("expected exact safe-margin boundary len(rawWire)+%d == %d, got %d+%d",
			MaxEventWireMargin, DefaultMaxFrameBytes, len(safeWire), MaxEventWireMargin)
	}
	eventFrame, err := marshalJSONNoEscape([]any{"EVENT", safeEv})
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(eventFrame)) > DefaultMaxFrameBytes {
		t.Fatalf("safe event wire frame %d exceeded DefaultMaxFrameBytes %d", len(eventFrame), DefaultMaxFrameBytes)
	}

	// Round-trip the exact-boundary event through QueryNIP35FromRelays with default SetReadLimit
	// (DefaultMaxFrameBytes), with the mock relay using standard json.Marshal (HTML escaping)
	// and extra JSON whitespace around ["EVENT", subID, safeEv].
	pipeLn := newInMemPipeListener()
	relaySrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(1 << 20)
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
			if verb == "REQ" {
				var subID string
				_ = json.Unmarshal(arr[1], &subID)
				evJSON, _ := json.Marshal(safeEv) // standard Marshal adds HTML escaping for <, >, &
				frame := []byte(fmt.Sprintf(`["EVENT", %q, %s]`, subID, string(evJSON)))
				_ = conn.Write(r.Context(), websocket.MessageText, frame)
				eose, _ := json.Marshal([]any{"EOSE", subID})
				_ = conn.Write(r.Context(), websocket.MessageText, eose)
			}
		}
	})}
	go func() { _ = relaySrv.Serve(pipeLn) }()
	defer func() {
		_ = relaySrv.Close()
		_ = pipeLn.Close()
	}()

	origFactory := relayDialClientFn
	relayDialClientFn = func(_ RelayClientOptions) (*http.Client, func()) {
		tr := &http.Transport{DialContext: pipeLn.DialContext}
		return &http.Client{Transport: tr}, tr.CloseIdleConnections
	}
	defer func() { relayDialClientFn = origFactory }()

	got, err := QueryNIP35FromRelays(
		context.Background(),
		[]string{"ws://inmem-margin.local"},
		[]string{nostrPub},
		"model",
		"Qwen/Qwen3-32B-GGUF",
		RelayClientOptions{
			AllowInsecureRelay: true,
			Timeout:            5 * time.Second,
			MaxFrameBytes:      DefaultMaxFrameBytes,
			Subset:             "q4_k_m",
		},
	)
	if err != nil {
		t.Fatalf("QueryNIP35FromRelays failed on boundary event (SetReadLimit regression?): %v", err)
	}
	if len(got) != 1 || got[0].ID != safeEv.ID {
		t.Fatalf("expected exact boundary event %s to round-trip cleanly, got %d events", safeEv.ID, len(got))
	}

	// 2. NewBroadcastDeduper initializes lastSync so time-based fsync fires even with < 64 marks.
	dedupPath := filepath.Join(t.TempDir(), "time_sync_dedup.json")
	d, err := NewBroadcastDeduper(dedupPath)
	if err != nil {
		t.Fatal(err)
	}
	if d.lastSync.IsZero() {
		t.Fatal("expected NewBroadcastDeduper to initialize non-zero lastSync")
	}
	d.mu.Lock()
	d.lastSync = time.Now().Add(-dedupSyncInterval - time.Second)
	d.mu.Unlock()
	if err := d.MarkKey("single-time-sync-key", "ev-1"); err != nil {
		t.Fatalf("MarkKey: %v", err)
	}
	if d.syncCount != 1 {
		t.Fatalf("expected time-based fsync on single MarkKey (<64 marks) after dedupSyncInterval, got syncCount=%d", d.syncCount)
	}
}

func TestNIP35SubsetAwareFallbackAndNoticeSubTimeout(t *testing.T) {
	nostrPriv, nostrPub, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)

	makeDatasetEvent := func(subset, ih2, ih1 string, ts time.Time, legacyOnlyOpenFace bool) *NostrEvent {
		t.Helper()
		m := manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         "org/ds",
			RepoType:       "dataset",
			Revision:       "rev-ds-001",
			Subset:         subset,
			License:        "Apache-2.0",
			Tier:           0,
			TotalSizeBytes: 1024 * 1024,
			PieceLength:    256 * 1024,
			InfoHashV1:     ih1,
			InfoHashV2:     ih2,
			Files: []manifest.FileEntry{
				{Path: subset + "/part-000.parquet", SizeBytes: 1024 * 1024, SHA256: ih2},
			},
			CreatedAt: ts,
		}
		rec, err := dhtkeep.SignManifest(m, edPriv, ts.Unix())
		if err != nil {
			t.Fatalf("SignManifest(%s): %v", subset, err)
		}
		ev, err := BuildNIP35Event(catalog.Entry{
			Manifest:       m,
			HasTorrentBlob: true,
			DHTRecord:      rec,
		}, "https://openface.co", nostrPriv, ts)
		if err != nil {
			t.Fatalf("BuildNIP35Event(%s): %v", subset, err)
		}
		if legacyOnlyOpenFace {
			stripped := make([][]string, 0, len(ev.Tags))
			for _, tag := range ev.Tags {
				if len(tag) >= 2 && tag[0] == "t" && strings.HasPrefix(tag[1], "openface:") {
					continue
				}
				stripped = append(stripped, tag)
			}
			ev.Tags = stripped
			if err := SignEvent(ev, nostrPriv); err != nil {
				t.Fatalf("SignEvent(%s): %v", subset, err)
			}
		}
		return ev
	}

	// Subset A: v0.4.3 event carrying BOTH #t:openface:dataset:org/ds AND #t:openface.
	evSubsetA := makeDatasetEvent("A", strings.Repeat("a1", 32), strings.Repeat("a1", 20), now.Add(-10*time.Second), false)
	// Subset C: another v0.4.3 event carrying targeted #t; must NOT shadow legacy Subset:"B".
	evSubsetC := makeDatasetEvent("C", strings.Repeat("b0", 32), strings.Repeat("b0", 20), now.Add(-5*time.Second), false)
	// Subset B: pre-v0.4.3 legacy event carrying ONLY #t:openface (NO openface:dataset:org/ds).
	evSubsetB := makeDatasetEvent("B", strings.Repeat("b2", 32), strings.Repeat("b2", 20), now, true)

	stored := []*NostrEvent{evSubsetA, evSubsetC, evSubsetB}

	var (
		mu              sync.Mutex
		seenTopics      [][]string
		targetedMode    string // "", "notice", "stall"
	)

	relayHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(1 << 20)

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
			if verb != "REQ" || len(arr) < 3 {
				continue
			}
			var subID string
			_ = json.Unmarshal(arr[1], &subID)
			var filter struct {
				Topics []string `json:"#t"`
			}
			_ = json.Unmarshal(arr[2], &filter)

			mu.Lock()
			seenTopics = append(seenTopics, append([]string(nil), filter.Topics...))
			mode := targetedMode
			mu.Unlock()

			isTargeted := len(filter.Topics) > 0 && filter.Topics[0] != "openface"
			if isTargeted && mode == "notice" {
				// Reply ONLY with NOTICE (no EOSE) to targeted #t queries.
				notice, _ := json.Marshal([]any{"NOTICE", "unsupported filter"})
				_ = conn.Write(r.Context(), websocket.MessageText, notice)
				continue
			}
			if isTargeted && mode == "stall" {
				// Silently ignore targeted #t queries (no EOSE, no CLOSED, no NOTICE).
				continue
			}

			topicSet := make(map[string]bool, len(filter.Topics))
			for _, tv := range filter.Topics {
				topicSet[tv] = true
			}
			for _, ev := range stored {
				hit := false
				for _, tag := range ev.Tags {
					if len(tag) >= 2 && tag[0] == "t" && topicSet[tag[1]] {
						hit = true
						break
					}
				}
				if !hit {
					continue
				}
				frame, _ := marshalJSONNoEscape([]any{"EVENT", subID, ev})
				_ = conn.Write(r.Context(), websocket.MessageText, frame)
			}
			eose, _ := json.Marshal([]any{"EOSE", subID})
			_ = conn.Write(r.Context(), websocket.MessageText, eose)
		}
	})

	pipeLn := newInMemPipeListener()
	srv := &http.Server{Handler: relayHandler}
	go func() { _ = srv.Serve(pipeLn) }()
	defer func() {
		_ = srv.Close()
		_ = pipeLn.Close()
	}()

	origFactory := relayDialClientFn
	relayDialClientFn = func(_ RelayClientOptions) (*http.Client, func()) {
		tr := &http.Transport{DialContext: pipeLn.DialContext}
		return &http.Client{Transport: tr}, tr.CloseIdleConnections
	}
	defer func() { relayDialClientFn = origFactory }()

	// (a) Querying Subset:"B" (or case-insensitive "b") must NOT be shadowed by v0.4.3 Subset:"A" or "C":
	//     targeted REQ yields 0 matching events for "B", triggers #t:["openface"] fallback, and returns Subset:"B".
	gotB, err := QueryNIP35FromRelays(
		context.Background(),
		[]string{"ws://inmem-subset.local"},
		[]string{nostrPub},
		"dataset",
		"org/ds",
		RelayClientOptions{
			AllowInsecureRelay: true,
			Timeout:            5 * time.Second,
			Subset:             "B",
		},
	)
	if err != nil {
		t.Fatalf("QueryNIP35FromRelays(Subset=B) failed: %v", err)
	}
	if len(gotB) != 1 || gotB[0].ID != evSubsetB.ID {
		t.Fatalf("expected strictly legacy Subset B event (%s), got %d events: %+v", evSubsetB.ID, len(gotB), gotB)
	}
	mu.Lock()
	if len(seenTopics) != 2 ||
		len(seenTopics[0]) != 1 || seenTopics[0][0] != "openface:dataset:org/ds" ||
		len(seenTopics[1]) != 1 || seenTopics[1][0] != "openface" {
		t.Fatalf("expected targeted REQ followed by [openface] fallback REQ for Subset B, got %+v", seenTopics)
	}
	seenTopics = nil
	mu.Unlock()

	// Confirm querying Subset:"A" succeeds on targeted pass without needing fallback.
	gotA, err := QueryNIP35FromRelays(
		context.Background(),
		[]string{"ws://inmem-subset.local"},
		[]string{nostrPub},
		"dataset",
		"org/ds",
		RelayClientOptions{
			AllowInsecureRelay: true,
			Timeout:            5 * time.Second,
			Subset:             "A",
		},
	)
	if err != nil || len(gotA) != 1 || gotA[0].ID != evSubsetA.ID {
		t.Fatalf("expected single Subset A event (%s), got len=%d err=%v", evSubsetA.ID, len(gotA), err)
	}
	mu.Lock()
	if len(seenTopics) != 1 || seenTopics[0][0] != "openface:dataset:org/ds" {
		t.Fatalf("expected single targeted REQ for Subset A, got %+v", seenTopics)
	}
	seenTopics = nil
	targetedMode = "notice"
	mu.Unlock()

	// (b) Relay responds with ["NOTICE", "unsupported filter"] (no EOSE) to targeted #t queries
	//     and succeeds on #t:["openface"]: must exit first pass immediately and resolve via fallback!
	start := time.Now()
	gotNotice, err := QueryNIP35FromRelays(
		context.Background(),
		[]string{"ws://inmem-subset.local"},
		[]string{nostrPub},
		"dataset",
		"org/ds",
		RelayClientOptions{
			AllowInsecureRelay: true,
			Timeout:            5 * time.Second,
			Subset:             "B",
		},
	)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("QueryNIP35FromRelays(NOTICE fallback) failed: %v", err)
	}
	if len(gotNotice) != 1 || gotNotice[0].ID != evSubsetB.ID {
		t.Fatalf("expected fallback event %s after NOTICE, got %d events", evSubsetB.ID, len(gotNotice))
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("NOTICE early-exit fallback hung too long (%v); expected immediate fallback well under 5s opCtx", elapsed)
	}
	mu.Lock()
	if len(seenTopics) != 2 || seenTopics[0][0] != "openface:dataset:org/ds" || seenTopics[1][0] != "openface" {
		t.Fatalf("expected targeted REQ -> NOTICE -> [openface] fallback REQ, got %+v", seenTopics)
	}
	seenTopics = nil
	targetedMode = "stall"
	mu.Unlock()

	// (c) Relay silently stalls on targeted #t (no EOSE, no NOTICE): sub-timeout caps first pass
	//     to half of opCtx so redial + #t:["openface"] fallback still succeeds within opCtx!
	gotStall, err := QueryNIP35FromRelays(
		context.Background(),
		[]string{"ws://inmem-subset.local"},
		[]string{nostrPub},
		"dataset",
		"org/ds",
		RelayClientOptions{
			AllowInsecureRelay: true,
			Timeout:            800 * time.Millisecond,
			Subset:             "B",
		},
	)
	if err != nil {
		t.Fatalf("QueryNIP35FromRelays(silent-stall sub-timeout fallback) failed: %v", err)
	}
	if len(gotStall) != 1 || gotStall[0].ID != evSubsetB.ID {
		t.Fatalf("expected fallback event %s after targeted sub-timeout, got %d events", evSubsetB.ID, len(gotStall))
	}
	mu.Lock()
	if len(seenTopics) != 2 || seenTopics[0][0] != "openface:dataset:org/ds" || seenTopics[1][0] != "openface" {
		t.Fatalf("expected targeted REQ -> sub-timeout -> [openface] fallback REQ, got %+v", seenTopics)
	}
	mu.Unlock()
}

func TestRelayPublisherPersistentDialReconnectAndHardening(t *testing.T) {
	nostrPriv, _, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	baseTime := time.Now().UTC().Truncate(time.Second)

	makeEvent := func(idx int) *NostrEvent {
		t.Helper()
		entry := makeTestEntryWithWitness(t, edPriv, 1)
		entry.Manifest.RepoID = fmt.Sprintf("Qwen/Persist-%02d", idx)
		entry.Manifest.InfoHashV2 = fmt.Sprintf("%064x", idx+1)
		entry.Manifest.InfoHashV1 = fmt.Sprintf("%040x", idx+1)
		ev, err := BuildNIP35Event(entry, "https://openface.co", nostrPriv, baseTime.Add(time.Duration(idx)*time.Second))
		if err != nil {
			t.Fatalf("BuildNIP35Event(%d): %v", idx, err)
		}
		return ev
	}

	var (
		dialCount    atomic.Int32
		mu           sync.Mutex
		receivedIDs  []string
		dropAfterOK  bool   // close socket right after sending OK
		dropBeforeOK string // drop socket once upon receiving this event ID before sending OK
		nextMode     string // "", "reject", "duplicate", "ratelimit-notice"
		droppedOnce  bool
	)

	relayHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		dialCount.Add(1)
		defer conn.CloseNow()
		conn.SetReadLimit(1 << 20)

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
			if verb != "EVENT" {
				continue
			}
			var ev NostrEvent
			if err := json.Unmarshal(arr[1], &ev); err != nil {
				continue
			}

			mu.Lock()
			shouldDropMidFlight := dropBeforeOK != "" && ev.ID == dropBeforeOK && !droppedOnce
			if shouldDropMidFlight {
				droppedOnce = true
			}
			mode := nextMode
			nextMode = ""
			shouldDropAfter := dropAfterOK
			dropAfterOK = false
			mu.Unlock()

			if shouldDropMidFlight {
				// Simulate abrupt server-side drop mid-flight before replying OK.
				_ = conn.CloseNow()
				return
			}

			// Interleave unrelated NOTICE and unrelated OK frames before the real OK to prove skipping works.
			notice, _ := json.Marshal([]any{"NOTICE", "welcome to openface test relay"})
			_ = conn.Write(r.Context(), websocket.MessageText, notice)
			otherOK, _ := json.Marshal([]any{"OK", strings.Repeat("00", 32), true, ""})
			_ = conn.Write(r.Context(), websocket.MessageText, otherOK)

			switch mode {
			case "reject":
				resp, _ := json.Marshal([]any{"OK", ev.ID, false, "blocked: policy rejection"})
				_ = conn.Write(r.Context(), websocket.MessageText, resp)
			case "duplicate":
				resp, _ := json.Marshal([]any{"OK", ev.ID, false, "duplicate: already have this event"})
				_ = conn.Write(r.Context(), websocket.MessageText, resp)
			case "ratelimit-notice":
				resp, _ := json.Marshal([]any{"NOTICE", "rate-limited: slow down"})
				_ = conn.Write(r.Context(), websocket.MessageText, resp)
			default:
				mu.Lock()
				receivedIDs = append(receivedIDs, ev.ID)
				mu.Unlock()
				resp, _ := json.Marshal([]any{"OK", ev.ID, true, ""})
				_ = conn.Write(r.Context(), websocket.MessageText, resp)
			}

			if shouldDropAfter {
				_ = conn.CloseNow()
				return
			}
		}
	})

	pipeLn := newInMemPipeListener()
	srv := &http.Server{Handler: relayHandler}
	go func() { _ = srv.Serve(pipeLn) }()
	defer func() {
		_ = srv.Close()
		_ = pipeLn.Close()
	}()

	origFactory := relayDialClientFn
	relayDialClientFn = func(_ RelayClientOptions) (*http.Client, func()) {
		tr := &http.Transport{DialContext: pipeLn.DialContext}
		return &http.Client{Transport: tr}, tr.CloseIdleConnections
	}
	defer func() { relayDialClientFn = origFactory }()

	pub, err := NewRelayPublisher("ws://inmem-persist.local", RelayClientOptions{
		AllowInsecureRelay: true,
		Timeout:            5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewRelayPublisher: %v", err)
	}
	defer pub.Close()

	// 1. Publish 10 events -> MUST perform EXACTLY 1 WebSocket dial (dialCount == 1)!
	for i := 0; i < 10; i++ {
		ev := makeEvent(i)
		res, err := pub.Publish(context.Background(), ev)
		if err != nil || res == nil || !res.Accepted || res.EventID != ev.ID {
			t.Fatalf("Publish event %d failed: res=%+v err=%v", i, res, err)
		}
	}
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("expected exact 1 WebSocket dial for 10 events, got %d", got)
	}
	mu.Lock()
	if len(receivedIDs) != 10 {
		mu.Unlock()
		t.Fatalf("expected 10 events received by relay, got %d", len(receivedIDs))
	}
	mu.Unlock()

	// 2. Mid-batch drop AFTER OK (idle socket closed before next Publish) -> clean single reconnect!
	mu.Lock()
	dropAfterOK = true
	mu.Unlock()
	ev10 := makeEvent(10)
	if res, err := pub.Publish(context.Background(), ev10); err != nil || !res.Accepted {
		t.Fatalf("Publish event 10 failed: res=%+v err=%v", res, err)
	}
	// Give the server handler goroutine a brief moment to execute CloseNow() so the peer drop hits the client.
	time.Sleep(25 * time.Millisecond)

	ev11 := makeEvent(11)
	if res, err := pub.Publish(context.Background(), ev11); err != nil || !res.Accepted || res.EventID != ev11.ID {
		t.Fatalf("Publish event 11 after idle server drop should reconnect cleanly once: res=%+v err=%v", res, err)
	}
	if got := dialCount.Load(); got != 2 {
		t.Fatalf("expected dialCount == 2 after 1 idle server drop reconnect, got %d", got)
	}

	// Subsequent event reuses the reconnected socket without redialing.
	ev12 := makeEvent(12)
	if res, err := pub.Publish(context.Background(), ev12); err != nil || !res.Accepted {
		t.Fatalf("Publish event 12 failed: res=%+v err=%v", res, err)
	}
	if got := dialCount.Load(); got != 2 {
		t.Fatalf("expected dialCount to remain 2 on reused reconnected socket, got %d", got)
	}

	// 3. Mid-flight drop BEFORE OK -> clean single reconnect and retry!
	ev13 := makeEvent(13)
	mu.Lock()
	dropBeforeOK = ev13.ID
	droppedOnce = false
	mu.Unlock()
	if res, err := pub.Publish(context.Background(), ev13); err != nil || !res.Accepted || res.EventID != ev13.ID {
		t.Fatalf("Publish event 13 after mid-flight drop should reconnect cleanly once: res=%+v err=%v", res, err)
	}
	if got := dialCount.Load(); got != 3 {
		t.Fatalf("expected dialCount == 3 after mid-flight drop reconnect, got %d", got)
	}

	// 4. Policy rejection, duplicate, and rate-limit NOTICE do NOT trigger reconnects.
	mu.Lock()
	nextMode = "reject"
	mu.Unlock()
	if res, err := pub.Publish(context.Background(), makeEvent(14)); err == nil || res == nil || res.Accepted {
		t.Fatalf("expected policy rejection error, got res=%+v err=%v", res, err)
	}
	mu.Lock()
	nextMode = "duplicate"
	mu.Unlock()
	if res, err := pub.Publish(context.Background(), makeEvent(15)); err == nil || res == nil || !res.Duplicate {
		t.Fatalf("expected duplicate PublishResult, got res=%+v err=%v", res, err)
	}
	mu.Lock()
	nextMode = "ratelimit-notice"
	mu.Unlock()
	if res, err := pub.Publish(context.Background(), makeEvent(16)); !errors.Is(err, ErrRelayRateLimited) || res == nil || !res.RateLimited {
		t.Fatalf("expected ErrRelayRateLimited from rate-limit NOTICE, got res=%+v err=%v", res, err)
	}
	if got := dialCount.Load(); got != 3 {
		t.Fatalf("expected policy/duplicate/rate-limit responses not to redial (dialCount=3), got %d", got)
	}

	// 5. MaxEventWireMargin enforcement rejects events exceeding DefaultMaxFrameBytes - MaxEventWireMargin.
	oversized := makeEvent(17)
	oversized.Content = strings.Repeat("x", int(DefaultMaxFrameBytes)-MaxEventWireMargin)
	if err := SignEvent(oversized, nostrPriv); err != nil {
		t.Fatal(err)
	}
	if _, err := pub.Publish(context.Background(), oversized); err == nil || !strings.Contains(err.Error(), "wire frame margin") {
		t.Fatalf("expected MaxEventWireMargin rejection, got err=%v", err)
	}

	// 6. Close is idempotent and subsequent Publish fails cleanly without redialing.
	if err := pub.Close(); err != nil {
		t.Fatalf("first Close failed: %v", err)
	}
	if err := pub.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
	if _, err := pub.Publish(context.Background(), makeEvent(18)); err == nil {
		t.Fatal("expected error when publishing after Close")
	}
	if got := dialCount.Load(); got != 3 {
		t.Fatalf("expected no dials after Close, got %d", got)
	}
}

func TestRelayPublisherCloseInterruptsInflightPublishDelegationAndOnionBlock(t *testing.T) {
	// 1. ValidateRelayURL strictly blocks .onion hosts regardless of allowInsecure!
	for _, onionRelay := range []string{
		"wss://" + manifest.DefaultTorOnionHost,
		"wss://" + manifest.DefaultTorOnionHost + "/relay",
		"ws://" + manifest.DefaultTorOnionHost + ":8080/relay",
		"wss://sub." + manifest.DefaultTorOnionHost + ".",
	} {
		if _, err := ValidateRelayURL(onionRelay, false); !errors.Is(err, ErrRelayBlocked) {
			t.Errorf("SECURITY: ValidateRelayURL(%q, false) expected ErrRelayBlocked, got %v", onionRelay, err)
		}
		if _, err := ValidateRelayURL(onionRelay, true); !errors.Is(err, ErrRelayBlocked) {
			t.Errorf("SECURITY: ValidateRelayURL(%q, true) expected ErrRelayBlocked, got %v", onionRelay, err)
		}
	}

	nostrPriv, _, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, edPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	ev, err := BuildNIP35Event(makeTestEntryWithWitness(t, edPriv, 1), "https://openface.co", nostrPriv, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	// 2. RelayPublisher.Close() MUST interrupt an in-flight Publish() blocked on a stalled relay
	//    immediately without waiting on opMu / the 10s Timeout!
	readEntered := make(chan struct{})
	releaseServer := make(chan struct{})
	stalledHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		// Read the EVENT frame from the client, then intentionally stall forever without replying OK.
		if _, _, err := conn.Read(r.Context()); err == nil {
			select {
			case <-readEntered:
			default:
				close(readEntered)
			}
		}
		select {
		case <-releaseServer:
		case <-r.Context().Done():
		}
	})
	pipeLn := newInMemPipeListener()
	srv := &http.Server{Handler: stalledHandler}
	go func() { _ = srv.Serve(pipeLn) }()
	defer func() {
		close(releaseServer)
		_ = srv.Close()
		_ = pipeLn.Close()
	}()

	origFactory := relayDialClientFn
	relayDialClientFn = func(_ RelayClientOptions) (*http.Client, func()) {
		tr := &http.Transport{DialContext: pipeLn.DialContext}
		return &http.Client{Transport: tr}, tr.CloseIdleConnections
	}
	defer func() { relayDialClientFn = origFactory }()

	pub, err := NewRelayPublisher("ws://inmem-stalled.local", RelayClientOptions{
		AllowInsecureRelay: true,
		Timeout:            10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	pubDone := make(chan error, 1)
	go func() {
		_, perr := pub.Publish(context.Background(), ev)
		pubDone <- perr
	}()

	select {
	case <-readEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Publish to send EVENT to stalled relay")
	}

	closeStart := time.Now()
	if err := pub.Close(); err != nil {
		t.Fatalf("pub.Close() returned unexpected error: %v", err)
	}
	if elapsed := time.Since(closeStart); elapsed > 1*time.Second {
		t.Fatalf("RelayPublisher.Close() blocked for %v while Publish() was in flight (expected instant interrupt)", elapsed)
	}
	select {
	case perr := <-pubDone:
		if perr == nil {
			t.Fatal("expected interrupted Publish() to return an error after Close()")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight Publish() did not abort promptly after Close()")
	}

	// 3. PublishEventToRelay delegates to RelayPublisher: skips benign NOTICE frames before OK
	//    AND enforces MaxEventWireMargin consistently!
	noticeOKHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_, raw, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var arr []json.RawMessage
		_ = json.Unmarshal(raw, &arr)
		var gotEv NostrEvent
		_ = json.Unmarshal(arr[1], &gotEv)
		notice, _ := json.Marshal([]any{"NOTICE", "welcome: indexing openface torrents"})
		_ = conn.Write(r.Context(), websocket.MessageText, notice)
		okFrame, _ := json.Marshal([]any{"OK", gotEv.ID, true, ""})
		_ = conn.Write(r.Context(), websocket.MessageText, okFrame)
	})
	pipeLn2 := newInMemPipeListener()
	srv2 := &http.Server{Handler: noticeOKHandler}
	go func() { _ = srv2.Serve(pipeLn2) }()
	defer func() {
		_ = srv2.Close()
		_ = pipeLn2.Close()
	}()
	relayDialClientFn = func(_ RelayClientOptions) (*http.Client, func()) {
		tr := &http.Transport{DialContext: pipeLn2.DialContext}
		return &http.Client{Transport: tr}, tr.CloseIdleConnections
	}

	res, err := PublishEventToRelay(context.Background(), "ws://inmem-notice.local", ev, RelayClientOptions{
		AllowInsecureRelay: true,
		Timeout:            5 * time.Second,
	})
	if err != nil || res == nil || !res.Accepted || res.EventID != ev.ID {
		t.Fatalf("expected PublishEventToRelay to skip benign NOTICE and accept OK, got res=%+v err=%v", res, err)
	}
	oversized := *ev
	oversized.Content = strings.Repeat("x", int(DefaultMaxFrameBytes)-MaxEventWireMargin)
	if err := SignEvent(&oversized, nostrPriv); err != nil {
		t.Fatal(err)
	}
	if _, err := PublishEventToRelay(context.Background(), "ws://inmem-notice.local", &oversized, RelayClientOptions{
		AllowInsecureRelay: true,
		Timeout:            5 * time.Second,
	}); err == nil || !strings.Contains(err.Error(), "wire frame margin") {
		t.Fatalf("expected PublishEventToRelay to enforce MaxEventWireMargin, got err=%v", err)
	}
}
