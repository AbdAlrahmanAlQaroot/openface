package syndicate

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/manifest"
)

func TestVerifyCatalogSnapshotGZNewlineBombLineCapEntryCapAndMultiMember(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(pub): true}

	// 1. 64 MiB of '\n' bytes (~64 KiB compressed): previously triggered ~60 GiB OOM via
	//    bytes.Split + make([]catalog.Entry, 0, len(lines)). Must reject fast with minimal RAM!
	var nlBomb bytes.Buffer
	gw, err := gzip.NewWriterLevel(&nlBomb, gzip.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	nlChunk := bytes.Repeat([]byte{'\n'}, 1<<20)
	for i := 0; i < 64; i++ {
		if _, err := gw.Write(nlChunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, _, err := VerifyCatalogSnapshotGZ(nlBomb.Bytes(), trusted); err == nil {
		t.Fatal("SECURITY: expected 64 MiB newline-only snapshot to be rejected")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("64 MiB newline snapshot took too long (%v); streaming fast-path broken?", elapsed)
	}

	// 2. Single line exceeding MaxCatalogLineBytes (4 MiB) MUST fail with ErrCatalogSizeLimitExceeded.
	var bigLineGZ bytes.Buffer
	gwBig, _ := gzip.NewWriterLevel(&bigLineGZ, gzip.BestSpeed)
	_, _ = gwBig.Write([]byte(`{"manifest":{"summary":"`))
	_, _ = gwBig.Write(bytes.Repeat([]byte("A"), MaxCatalogLineBytes+64))
	_, _ = gwBig.Write([]byte(`"}}` + "\n"))
	_ = gwBig.Close()
	if _, _, err := VerifyCatalogSnapshotGZ(bigLineGZ.Bytes(), trusted); !errors.Is(err, ErrCatalogSizeLimitExceeded) {
		t.Fatalf("SECURITY: expected ErrCatalogSizeLimitExceeded for >4 MiB line, got %v", err)
	}

	// 3. > MaxCatalogEntries (100,001 tiny "{}\n" lines) MUST fail with ErrCatalogSizeLimitExceeded.
	var manyGZ bytes.Buffer
	gwMany, _ := gzip.NewWriterLevel(&manyGZ, gzip.BestSpeed)
	tinyBlock := bytes.Repeat([]byte("{}\n"), 1000)
	for i := 0; i < 101; i++ {
		_, _ = gwMany.Write(tinyBlock)
	}
	_ = gwMany.Close()
	if _, _, err := VerifyCatalogSnapshotGZ(manyGZ.Bytes(), trusted); !errors.Is(err, ErrCatalogSizeLimitExceeded) {
		t.Fatalf("SECURITY: expected ErrCatalogSizeLimitExceeded for >100k entries, got %v", err)
	}

	// 4. Multi-member gzip (two valid gzip streams concatenated) MUST be rejected!
	validEntry := makeSignedCatalogEntry(t, "model", "Qwen/SingleMember", "", "rev1", 0, catalog.UpstreamAlive, priv)
	rawLine, err := marshalJSONNoEscape(validEntry)
	if err != nil {
		t.Fatal(err)
	}
	makeSingleMember := func(payload []byte) []byte {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		_, _ = w.Write(payload)
		_ = w.Close()
		return b.Bytes()
	}
	member1 := makeSingleMember(append(rawLine, '\n'))
	member2 := makeSingleMember(append(rawLine, '\n'))
	multiMember := append(append([]byte(nil), member1...), member2...)
	if _, _, err := VerifyCatalogSnapshotGZ(multiMember, trusted); err == nil || !strings.Contains(err.Error(), "multi-member") {
		t.Fatalf("SECURITY: expected multi-member gzip to be rejected, got %v", err)
	}

	// 5. Trailing garbage after valid single-member gzip MUST be rejected!
	trailing := append(append([]byte(nil), member1...), []byte("garbage")...)
	if _, _, err := VerifyCatalogSnapshotGZ(trailing, trusted); err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Fatalf("SECURITY: expected trailing bytes after gzip member to be rejected, got %v", err)
	}
}

func TestDoHDNSSECCDInjectionTruncationAndAnswerOwnerName(t *testing.T) {
	pub, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	k1 := hex.EncodeToString(pub)
	txts, err := FormatDNSTXTRecords(DNSBootstrapRecord{
		Version:             DNSBootstrapVersion,
		WitnessFingerprints: []string{k1},
		Mirrors:             []string{"https://openface.co"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. DoHURL with query (?cd=1) or fragment (#x) MUST be blocked with ErrOutboundURLBlocked!
	for _, badDoH := range []string{
		"https://cloudflare-dns.com/dns-query?cd=1",
		"https://cloudflare-dns.com/dns-query#frag",
	} {
		if _, err := LookupDNSBootstrap(context.Background(), "openface.co", DNSLookupOptions{
			DoHURL:        badDoH,
			RequireDNSSEC: true,
		}); !errors.Is(err, ErrOutboundURLBlocked) {
			t.Errorf("SECURITY: DoHURL(%q) expected ErrOutboundURLBlocked, got %v", badDoH, err)
		}
	}

	serveDoH := func(body string, checkQuery func(q string)) *http.Client {
		return &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if checkQuery != nil {
					checkQuery(r.URL.RawQuery)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    r,
				}, nil
			}),
		}
	}

	// 2. Verify fresh query sets cd=0 and do=1.
	_, err = LookupDNSBootstrap(context.Background(), "openface.co", DNSLookupOptions{
		DoHURL:        DefaultDoHURL,
		RequireDNSSEC: true,
		HTTPClient: serveDoH(
			fmt.Sprintf(`{"Status":0,"TC":false,"AD":true,"CD":false,"Answer":[{"name":"_OPENFACE.openface.co.","type":16,"data":%q}]}`, `"`+txts[0]+`"`),
			func(rawQ string) {
				if !strings.Contains(rawQ, "cd=0") || !strings.Contains(rawQ, "do=1") {
					t.Errorf("expected DoH query to set cd=0 and do=1, got %q", rawQ)
				}
			},
		),
	})
	if err != nil {
		t.Fatalf("expected valid DoH response to succeed, got %v", err)
	}

	// 3. Truncated response (TC=true) MUST fail closed!
	if _, err := LookupDNSBootstrap(context.Background(), "openface.co", DNSLookupOptions{
		DoHURL: DefaultDoHURL,
		HTTPClient: serveDoH(
			fmt.Sprintf(`{"Status":0,"TC":true,"AD":true,"CD":false,"Answer":[{"name":"_openface.openface.co.","type":16,"data":%q}]}`, `"`+txts[0]+`"`),
			nil,
		),
	}); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("SECURITY: DoH accepted TC=true truncated response, got %v", err)
	}

	// 4. CD=true with RequireDNSSEC=true MUST fail closed even if AD=true!
	if _, err := LookupDNSBootstrap(context.Background(), "openface.co", DNSLookupOptions{
		DoHURL:        DefaultDoHURL,
		RequireDNSSEC: true,
		HTTPClient: serveDoH(
			fmt.Sprintf(`{"Status":0,"TC":false,"AD":true,"CD":true,"Answer":[{"name":"_openface.openface.co.","type":16,"data":%q}]}`, `"`+txts[0]+`"`),
			nil,
		),
	}); err == nil || !strings.Contains(err.Error(), "CD=true") {
		t.Fatalf("SECURITY: DoH accepted CD=true with RequireDNSSEC=true, got %v", err)
	}

	// 5. Spoofed Answer owner name MUST NOT be accepted!
	if _, err := LookupDNSBootstrap(context.Background(), "openface.co", DNSLookupOptions{
		DoHURL:        DefaultDoHURL,
		RequireDNSSEC: true,
		HTTPClient: serveDoH(
			fmt.Sprintf(`{"Status":0,"TC":false,"AD":true,"CD":false,"Answer":[{"name":"attacker.example.","type":16,"data":%q}]}`, `"`+txts[0]+`"`),
			nil,
		),
	}); err == nil {
		t.Fatal("SECURITY: DoH accepted TXT answer with mismatched owner name")
	}

	// 6. Valid CNAME chain starting at qname IS accepted!
	recCNAME, err := LookupDNSBootstrap(context.Background(), "openface.co", DNSLookupOptions{
		DoHURL:        DefaultDoHURL,
		RequireDNSSEC: true,
		HTTPClient: serveDoH(
			fmt.Sprintf(`{"Status":0,"TC":false,"AD":true,"CD":false,"Answer":[{"name":"_openface.openface.co.","type":5,"data":"bootstrap.cdn.openface.co."},{"name":"bootstrap.cdn.openface.co.","type":16,"data":%q}]}`, `"`+txts[0]+`"`),
			nil,
		),
	})
	if err != nil || len(recCNAME.WitnessFingerprints) != 1 {
		t.Fatalf("expected valid CNAME chain to resolve TXT answer, got rec=%+v err=%v", recCNAME, err)
	}

	// 7. CNAME loop MUST fail closed!
	if _, err := LookupDNSBootstrap(context.Background(), "openface.co", DNSLookupOptions{
		DoHURL: DefaultDoHURL,
		HTTPClient: serveDoH(
			`{"Status":0,"TC":false,"AD":true,"Answer":[{"name":"_openface.openface.co.","type":5,"data":"b.example."},{"name":"b.example.","type":5,"data":"_openface.openface.co."}]}`,
			nil,
		),
	}); err == nil || !strings.Contains(err.Error(), "CNAME loop") {
		t.Fatalf("SECURITY: expected CNAME loop rejection, got %v", err)
	}
}

func TestWebhookDeduperRedactsQueryTokenOnDiskAndSeparatesDistinctTokens(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	entry := makeSignedCatalogEntry(t, "model", "Qwen/Dedup-Redaction", "", "rev1", 0, catalog.UpstreamAlive, priv)
	ev, err := BuildWebhookEvent(WebhookEventArchiveVerified, entry, "https://openface.co", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	dedupPath := filepath.Join(t.TempDir(), "wh-dedup.json")
	deduper, err := NewBroadcastDeduper(dedupPath)
	if err != nil {
		t.Fatal(err)
	}

	var hits atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok")), Request: r}, nil
		}),
	}
	const secretA = "SECRET_WEBHOOK_TOKEN_ALPHA_999"
	const secretB = "SECRET_WEBHOOK_TOKEN_BETA_888"
	disp, err := NewWebhookDispatcher(WebhookDispatcherConfig{
		Targets: []WebhookTarget{
			{URL: "https://hooks.example.org/notify?token=" + secretA, Secret: "hmac-a"},
			{URL: "https://hooks.example.org/notify?token=" + secretB, Secret: "hmac-b"},
		},
		Deduper:    deduper,
		HTTPClient: client,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := disp.Dispatch(context.Background(), ev); err != nil {
		t.Fatalf("Dispatch(1): %v", err)
	}
	if err := deduper.Flush(); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 distinct deliveries for distinct query tokens, got %d", hits.Load())
	}

	rawDisk, err := os.ReadFile(dedupPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawDisk), secretA) || strings.Contains(string(rawDisk), secretB) {
		t.Fatalf("SECURITY: plaintext webhook query token leaked into persisted BroadcastDeduper JSON: %s", string(rawDisk))
	}

	// Second dispatch skips both without extra HTTP calls.
	res2, err := disp.Dispatch(context.Background(), ev)
	if err != nil || len(res2) != 2 || !res2[0].Skipped || !res2[1].Skipped || hits.Load() != 2 {
		t.Fatalf("expected both targets skipped on replay, got res=%+v hits=%d err=%v", res2, hits.Load(), err)
	}
}

func TestNostrRedactsRelayTokenSanitizesMessagesValidatesRepoIDAndSubsetMatch(t *testing.T) {
	nostrPriv, _, err := GenerateNostrKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubWit, privWit, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(pubWit): true}
	now := time.Now().UTC()

	// 1. RelayPublisher redacts ?token= in PublishResult.Relay & errors, and sanitizes/truncates hostile relay messages.
	hostileMsg := "rejected:\r\nFAKE LOG\x1b[31m\x00" + strings.Repeat("Z", 400)
	relayHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		var ev NostrEvent
		_ = json.Unmarshal(arr[1], &ev)
		okFrame, _ := json.Marshal([]any{"OK", ev.ID, false, hostileMsg})
		_ = conn.Write(r.Context(), websocket.MessageText, okFrame)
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

	const relaySecret = "NOSTR_RELAY_SECRET_TOKEN_777"
	entry := makeSignedCatalogEntry(t, "model", "Qwen/Nostr-Redact", "", "rev1", 0, catalog.UpstreamAlive, privWit)
	ev, err := BuildNIP35Event(entry, "https://openface.co", nostrPriv, now)
	if err != nil {
		t.Fatal(err)
	}

	res, perr := PublishEventToRelay(context.Background(), "ws://inmem-relay.local/ws?token="+relaySecret, ev, RelayClientOptions{
		AllowInsecureRelay: true,
		Timeout:            5 * time.Second,
	})
	if perr == nil || res == nil {
		t.Fatalf("expected rejected PublishResult and error, got res=%+v err=%v", res, perr)
	}
	if strings.Contains(res.Relay, relaySecret) || strings.Contains(perr.Error(), relaySecret) {
		t.Fatalf("SECURITY: relay secret token leaked: Relay=%q err=%v", res.Relay, perr)
	}
	if len(res.Message) > maxRelayMessageBytes {
		t.Fatalf("SECURITY: untrusted relay message exceeded %d bytes: len=%d", maxRelayMessageBytes, len(res.Message))
	}
	if strings.ContainsAny(res.Message, "\r\n\x00\x1b") || strings.ContainsAny(perr.Error(), "\r\n\x00\x1b") {
		t.Fatalf("SECURITY: untrusted relay message retained control chars/newlines: msg=%q err=%v", res.Message, perr)
	}

	// Also verify dial error redacts query token!
	relayDialClientFn = func(_ RelayClientOptions) (*http.Client, func()) {
		return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, errors.New("connection refused")
		})}, func() {}
	}
	if _, derr := PublishEventToRelay(context.Background(), "ws://inmem-fail.local/ws?token="+relaySecret, ev, RelayClientOptions{
		AllowInsecureRelay: true,
		Timeout:            2 * time.Second,
	}); derr == nil || strings.Contains(derr.Error(), relaySecret) {
		t.Fatalf("SECURITY: dial error leaked relay secret token: %v", derr)
	}

	// 2. VerifyNIP35Witness rejects leading/trailing '/' or '..' in openface_repo repoID!
	for _, badRepo := range []string{"/org/repo", "org/repo/", "org/../evil", "../evil"} {
		badEv := *ev
		badEv.Tags = make([][]string, 0, len(ev.Tags))
		for _, tag := range ev.Tags {
			if len(tag) >= 5 && tag[0] == "openface_repo" {
				badEv.Tags = append(badEv.Tags, []string{"openface_repo", "model", badRepo, "", "rev1"})
			} else if len(tag) >= 2 && tag[0] == "d" {
				badEv.Tags = append(badEv.Tags, []string{"d", "model:" + badRepo + "::rev1"})
			} else {
				badEv.Tags = append(badEv.Tags, tag)
			}
		}
		rec, _ := dhtkeep.SignManifest(entry.Manifest, privWit, 1)
		_ = rec
		if err := SignEvent(&badEv, nostrPriv); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyNIP35Witness(&badEv, trusted); err == nil {
			t.Errorf("SECURITY: VerifyNIP35Witness accepted unsafe openface_repo repoID %q", badRepo)
		}
	}

	// 3. eventMatchesRepo compares subset case-insensitively AND matches root cleanly when wantSubset == "".
	makeSubEv := func(sub string) *NostrEvent {
		return &NostrEvent{
			Tags: [][]string{
				{"openface_repo", "dataset", "HuggingFaceFW/fineweb-2", sub, "rev1"},
			},
		}
	}
	evRoot := makeSubEv("")
	evEng := makeSubEv("eng_Latn")
	if !eventMatchesRepo(evEng, "dataset", "HuggingFaceFW/fineweb-2", "eng_latn") {
		t.Fatal("expected case-insensitive subset match eng_latn == eng_Latn")
	}
	if !eventMatchesRepo(evRoot, "dataset", "HuggingFaceFW/fineweb-2", "") {
		t.Fatal("expected root event (evSub=='') to match wantSubset==''")
	}
	if eventMatchesRepo(evEng, "dataset", "HuggingFaceFW/fineweb-2", "") {
		t.Fatal("expected subset event (eng_Latn) NOT to match root query (wantSubset=='') when wantRepo is set")
	}
	if !eventMatchesRepo(evEng, "dataset", "", "") {
		t.Fatal("expected broad dataset browse (wantRepo=='') to still include subset events")
	}
}

func TestIPNSRejectsOnionNamesAndGitMirrorSymlinkCollisionsWindowsNames(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(pub): true}
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

	// 1. IPNS rejects .onion hostnames in both ValidateIPNSName and FetchCatalogFromIPNS with ErrOutboundDisabled.
	for _, onion := range []string{manifest.DefaultTorOnionHost, manifest.DefaultTorOnionHost + ".", "example.ONION"} {
		if err := ValidateIPNSName(onion); !errors.Is(err, ErrOutboundDisabled) {
			t.Errorf("SECURITY: ValidateIPNSName(%q) expected ErrOutboundDisabled, got %v", onion, err)
		}
		if _, _, err := FetchCatalogFromIPNS(context.Background(), "https://dweb.link", onion, trusted, IPNSOptions{}); !errors.Is(err, ErrOutboundDisabled) {
			t.Errorf("SECURITY: FetchCatalogFromIPNS(%q) expected ErrOutboundDisabled, got %v", onion, err)
		}
	}

	// 2. ExportGitMirror rejects pre-existing symlinked parent directory escaping mirror root!
	outsideDir := t.TempDir()
	mirrorDir := filepath.Join(t.TempDir(), "mirror-parent-sym")
	if err := os.MkdirAll(filepath.Join(mirrorDir, "manifests", "model"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(mirrorDir, "manifests", "model", "Qwen")); err == nil {
		e := makeSignedCatalogEntry(t, "model", "Qwen/SymlinkEscape", "", "rev1", 0, catalog.UpstreamAlive, priv)
		if _, err := ExportGitMirror(mirrorDir, []catalog.Entry{e}, "https://openface.co", now); !errors.Is(err, ErrPathTraversal) {
			t.Fatalf("SECURITY: ExportGitMirror allowed writing through symlinked parent dir, got %v", err)
		}
		if entries, _ := os.ReadDir(outsideDir); len(entries) != 0 {
			t.Fatalf("SECURITY: ExportGitMirror wrote files outside mirror root: %v", entries)
		}
	}

	// 3. safeGitMirrorManifestRelPath handles 3+ case-insensitive collisions with identical InfoHashV2 prefix!
	used := make(map[string]bool)
	var rels []string
	for _, repoID := range []string{"Org/Model", "org/model", "ORG/MODEL", "OrG/MoDeL"} {
		e := makeSignedCatalogEntry(t, "model", repoID, "", "rev1", 0, catalog.UpstreamAlive, priv)
		rel, err := safeGitMirrorManifestRelPath(e, used)
		if err != nil {
			t.Fatalf("safeGitMirrorManifestRelPath(%s): %v", repoID, err)
		}
		rels = append(rels, rel)
	}
	seenLower := make(map[string]bool)
	for _, r := range rels {
		lr := strings.ToLower(r)
		if seenLower[lr] {
			t.Fatalf("collision not resolved across 4 entries: %v", rels)
		}
		seenLower[lr] = true
	}

	// 4. validateMirrorPathSegment rejects trailing dot, spaces, and Windows reserved device names!
	for _, badSeg := range []string{
		"trailing.", "trailing ", " leading",
		"CON", "con", "PRN", "AUX", "NUL", "COM1", "com9", "LPT1", "lpt9",
		"CON.json", "nul.txt", "LPT2.tar.gz",
	} {
		if err := validateMirrorPathSegment(badSeg); err == nil {
			t.Errorf("SECURITY: validateMirrorPathSegment accepted unsafe segment %q", badSeg)
		}
	}

	// 5. VerifyGitMirrorSHA256Sums rejects oversized (>16 MiB) SHA256SUMS.txt.
	oversizedDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(oversizedDir, "SHA256SUMS.txt"), bytes.Repeat([]byte("a"), int(maxSHA256SumsBytes)+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyGitMirrorSHA256Sums(oversizedDir); !errors.Is(err, ErrCatalogSizeLimitExceeded) {
		t.Fatalf("SECURITY: expected oversized SHA256SUMS.txt rejection, got %v", err)
	}
}

func TestATProtoAndActivityPubRejectQueryFragmentAndControlChars(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	e := makeSignedCatalogEntry(t, "model", "Qwen/PDS-Check", "", "rev1", 0, catalog.UpstreamAlive, priv)

	// 1. ATProto PDSURL rejects query/fragment in BOTH BuildDIDDocument and PublishBlueskyEntries!
	for _, badPDS := range []string{"https://bsky.social?foo=1", "https://bsky.social#frag"} {
		if _, err := BuildDIDDocument("openface.co", "", badPDS, ""); !errors.Is(err, ErrOutboundURLBlocked) {
			t.Errorf("SECURITY: BuildDIDDocument(%q) expected ErrOutboundURLBlocked, got %v", badPDS, err)
		}
		if _, err := PublishBlueskyEntries(context.Background(), BlueskyConfig{
			PDSURL:      badPDS,
			Identifier:  "openface.co",
			AppPassword: "pw",
		}, []catalog.Entry{e}, nil); !errors.Is(err, ErrOutboundURLBlocked) {
			t.Errorf("SECURITY: PublishBlueskyEntries(%q) expected ErrOutboundURLBlocked, got %v", badPDS, err)
		}
	}

	// 2. ActivityPub rejects query/fragment and whitespace/control chars in BaseURL, and whitespace/control chars in IconURL!
	for _, cfg := range []ActivityPubConfig{
		{Domain: "openface.co", BaseURL: "https://openface.co?x=1"},
		{Domain: "openface.co", BaseURL: "https://openface.co#frag"},
		{Domain: "openface.co", BaseURL: "https://openface.co/path with space"},
		{Domain: "openface.co", BaseURL: "https://openface.co/\nctrl"},
		{Domain: "openface.co", BaseURL: "https://openface.co", IconURL: "https://openface.co/icon 1.png"},
		{Domain: "openface.co", BaseURL: "https://openface.co", IconURL: "https://openface.co/icon\r\n.png"},
	} {
		if _, err := BuildActorDocument(cfg); err == nil {
			t.Errorf("SECURITY: BuildActorDocument(%+v) accepted invalid BaseURL/IconURL", cfg)
		}
	}
}
