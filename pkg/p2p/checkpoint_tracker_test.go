package p2p

import (
	"bytes"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	g "github.com/anacrolix/generics"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"

	"github.com/openface-ai/openface/pkg/bencode"
)

type spyPieceCompletion struct {
	mu              sync.Mutex
	setCalls        int
	failSetAt       int // 1-based Set call to fail (0 = never)
	failCheckpoint  bool
	checkpointCalls [][]metainfo.PieceKey
	state           map[metainfo.PieceKey]g.Option[bool]
}

func newSpyPieceCompletion() *spyPieceCompletion {
	return &spyPieceCompletion{state: make(map[metainfo.PieceKey]g.Option[bool])}
}

func (s *spyPieceCompletion) Get(pk metainfo.PieceKey) (storage.Completion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.state[pk]
	return storage.Completion{Complete: v.Value, Ok: ok && v.Ok}, nil
}

func (s *spyPieceCompletion) Set(pk metainfo.PieceKey, complete g.Option[bool]) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setCalls++
	if s.failSetAt > 0 && s.setCalls == s.failSetAt {
		return errors.New("injected Set failure")
	}
	if !complete.Ok {
		delete(s.state, pk)
	} else {
		s.state[pk] = complete
	}
	return nil
}

func (s *spyPieceCompletion) Close() error { return nil }

func (s *spyPieceCompletion) Checkpoint(keys []metainfo.PieceKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := append([]metainfo.PieceKey(nil), keys...)
	s.checkpointCalls = append(s.checkpointCalls, cp)
	if s.failCheckpoint {
		return errors.New("injected Checkpoint failure")
	}
	return nil
}

func TestReadOnlyDataCompletionForwardsCheckpointAndBatchesOnce(t *testing.T) {
	dataDir := t.TempDir()
	res, _ := stageLocalTorrent(t, dataDir)
	mi, err := metainfo.Load(bytes.NewReader(res.TorrentBytes))
	if err != nil {
		t.Fatalf("metainfo.Load: %v", err)
	}
	spec, err := torrent.TorrentSpecFromMetaInfoErr(mi)
	if err != nil {
		t.Fatalf("TorrentSpecFromMetaInfoErr: %v", err)
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		t.Fatalf("UnmarshalInfo: %v", err)
	}
	numPieces := info.NumPieces()
	if numPieces < 3 {
		t.Fatalf("expected multi-piece test torrent, got %d pieces", numPieces)
	}

	spy := newSpyPieceCompletion()
	wrapped := readOnlyDataCompletion{spy}

	if err := markAllPiecesComplete(wrapped, mi, spec); err != nil {
		t.Fatalf("markAllPiecesComplete: %v", err)
	}
	if spy.setCalls != numPieces {
		t.Fatalf("expected %d Set calls, got %d", numPieces, spy.setCalls)
	}
	if len(spy.checkpointCalls) != 1 {
		t.Fatalf("expected exactly 1 batched Checkpoint call, got %d", len(spy.checkpointCalls))
	}
	if len(spy.checkpointCalls[0]) != numPieces {
		t.Fatalf("expected Checkpoint called with all %d piece keys, got %d", numPieces, len(spy.checkpointCalls[0]))
	}
}

func TestMarkAllPiecesCompleteBatchedCheckpointDurableBeforeClose(t *testing.T) {
	// Proves crash durability: after markAllPiecesComplete runs on readOnlyDataCompletion
	// wrapping BoltDB's bufferedPieceCompletion, all pieces are ALREADY flushed into a
	// single BoltDB transaction on disk BEFORE Close() is ever called!
	dataDir := t.TempDir()
	res, _ := stageLocalTorrent(t, dataDir)
	mi, err := metainfo.Load(bytes.NewReader(res.TorrentBytes))
	if err != nil {
		t.Fatalf("metainfo.Load: %v", err)
	}
	spec, err := torrent.TorrentSpecFromMetaInfoErr(mi)
	if err != nil {
		t.Fatalf("TorrentSpecFromMetaInfoErr: %v", err)
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		t.Fatalf("UnmarshalInfo: %v", err)
	}
	ih, err := torrentStorageInfoHash(spec)
	if err != nil {
		t.Fatalf("torrentStorageInfoHash: %v", err)
	}

	boltDir := filepath.Join(dataDir, localCompletionDirName)
	if err := os.MkdirAll(boltDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rawBolt, err := storage.NewBoltPieceCompletion(boltDir)
	if err != nil {
		t.Fatalf("NewBoltPieceCompletion: %v", err)
	}
	defer rawBolt.Close()

	wrapped := readOnlyDataCompletion{rawBolt}
	if err := markAllPiecesComplete(wrapped, mi, spec); err != nil {
		t.Fatalf("markAllPiecesComplete: %v", err)
	}

	// Simulate abrupt crash (SIGKILL without Close()): snapshot the raw .torrent.bolt.db file
	// directly off disk while rawBolt is still open and inspect it via an independent instance.
	dbBytes, err := os.ReadFile(filepath.Join(boltDir, ".torrent.bolt.db"))
	if err != nil {
		t.Fatalf("read live bolt db: %v", err)
	}
	crashDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(crashDir, ".torrent.bolt.db"), dbBytes, 0o600); err != nil {
		t.Fatalf("write crash snapshot db: %v", err)
	}

	recovered, err := storage.NewBoltPieceCompletion(crashDir)
	if err != nil {
		t.Fatalf("reopen crash snapshot bolt db: %v", err)
	}
	defer recovered.Close()

	for i := 0; i < info.NumPieces(); i++ {
		c, err := recovered.Get(metainfo.PieceKey{InfoHash: ih, Index: i})
		if err != nil {
			t.Fatalf("recovered.Get(piece %d): %v", i, err)
		}
		if !c.Ok || !c.Complete {
			t.Fatalf("piece %d not durably committed to BoltDB before Close(): got %+v", i, c)
		}
	}
}

func TestValidateTorrentOuterDictAndTrackerValidationAlignment(t *testing.T) {
	makeTorrent := func(announce string, announceList [][]string, urlList string) []byte {
		d := map[string]any{
			"info": map[string]any{
				"name":         "demo",
				"piece length": int64(16384),
				"length":       int64(16),
			},
		}
		if announce != "" {
			d["announce"] = announce
		}
		if len(announceList) > 0 {
			al := make([]any, 0, len(announceList))
			for _, tier := range announceList {
				row := make([]any, 0, len(tier))
				for _, tr := range tier {
					row = append(row, tr)
				}
				al = append(al, row)
			}
			d["announce-list"] = al
		}
		if urlList != "" {
			d["url-list"] = urlList
		}
		raw, err := bencode.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	badTrackers := []string{
		"http://tracker.example/announce",
		"http://tracker.openface.co:6969/announce",
		"udp://localhost:6969/announce",
		"udp://sub.localhost:6969/announce",
		"https://sub.localhost./announce",
		"udp://nas.local:6969/announce",
		"https://svc.internal/announce",
		"udp://127.0.0.1:6969/announce",
		"https://[::1]/announce",
		"udp://10.0.0.5:6969/announce",
		"udp://100.64.0.1:6969/announce",
		"https://100.127.255.254/announce",
		"https://169.254.169.254/announce",
		"udp://user:pass@tracker.openface.co:6969/announce",
		"ws://tracker.example/announce",
	}

	for _, bad := range badTrackers {
		if isSafePublicTracker(bad) {
			t.Fatalf("isSafePublicTracker should reject %q", bad)
		}
		if err := ValidateTorrentOuterDict(makeTorrent(bad, nil, "")); err == nil {
			t.Fatalf("ValidateTorrentOuterDict should reject announce=%q", bad)
		}
		if err := ValidateTorrentOuterDict(makeTorrent("", [][]string{{bad}}, "")); err == nil {
			t.Fatalf("ValidateTorrentOuterDict should reject announce-list entry %q", bad)
		}
		mag := "magnet:?xt=urn:btmh:1220" + strings.Repeat("a", 64) + "&tr=" + bad
		cleanMag := sanitizeMagnetURI(mag)
		if strings.Contains(cleanMag, "tr=") {
			t.Fatalf("sanitizeMagnetURI should strip unsafe tracker %q, got %q", bad, cleanMag)
		}
	}

	// Unsafe WebSeeds in url-list/httpseeds must also be rejected.
	for _, badWS := range []string{
		"http://openface.co/ws/",
		"https://foo.localhost/ws/",
		"https://100.64.0.5/ws/",
		"https://169.254.169.254/latest/meta-data/",
	} {
		if err := ValidateTorrentOuterDict(makeTorrent("", nil, badWS)); err == nil {
			t.Fatalf("ValidateTorrentOuterDict should reject url-list=%q", badWS)
		}
	}

	// Valid public UDP/HTTPS trackers and HTTPS WebSeeds pass everywhere.
	validTrackers := []string{
		"udp://tracker.openface.co:6969/announce",
		"https://tracker.openface.co/announce",
	}
	for _, good := range validTrackers {
		if !isSafePublicTracker(good) {
			t.Fatalf("isSafePublicTracker should accept %q", good)
		}
	}
	validRaw := makeTorrent(validTrackers[0], [][]string{{validTrackers[0]}, {validTrackers[1]}}, "https://openface.co/ws/")
	if err := ValidateTorrentOuterDict(validRaw); err != nil {
		t.Fatalf("ValidateTorrentOuterDict rejected valid torrent: %v", err)
	}
}

func TestReadOnlyDataCompletionNotCheckpointerAndRollbackOnError(t *testing.T) {
	dataDir := t.TempDir()
	res, _ := stageLocalTorrent(t, dataDir)
	mi, err := metainfo.Load(bytes.NewReader(res.TorrentBytes))
	if err != nil {
		t.Fatalf("metainfo.Load: %v", err)
	}
	spec, err := torrent.TorrentSpecFromMetaInfoErr(mi)
	if err != nil {
		t.Fatalf("TorrentSpecFromMetaInfoErr: %v", err)
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		t.Fatalf("UnmarshalInfo: %v", err)
	}

	// 1. readOnlyDataCompletion MUST NOT satisfy storage.PieceCompletionCheckpointer
	//    so anacrolix/torrent never calls fsync/O_WRONLY on read-only local data files!
	spy := newSpyPieceCompletion()
	var asInterface storage.PieceCompletion = readOnlyDataCompletion{spy}
	if _, ok := asInterface.(storage.PieceCompletionCheckpointer); ok {
		t.Fatal("REGRESSION: readOnlyDataCompletion must NOT implement storage.PieceCompletionCheckpointer")
	}
	if p, ok := asInterface.(storage.PieceCompletionPersistenter); !ok || p.Persistent() {
		t.Fatal("readOnlyDataCompletion must report Persistent() == false")
	}

	// 2. markAllPiecesComplete rolls back cleanly when pc.Set fails mid-way.
	spySetFail := newSpyPieceCompletion()
	spySetFail.failSetAt = 2
	if err := markAllPiecesComplete(readOnlyDataCompletion{spySetFail}, mi, spec); err == nil {
		t.Fatal("expected markAllPiecesComplete to return Set error")
	}
	if len(spySetFail.state) != 0 {
		t.Fatalf("dirty keys leaked after Set error rollback: %+v", spySetFail.state)
	}

	// 3. markAllPiecesComplete rolls back cleanly when checkpointCompletion fails.
	spyCPFail := newSpyPieceCompletion()
	spyCPFail.failCheckpoint = true
	if err := markAllPiecesComplete(readOnlyDataCompletion{spyCPFail}, mi, spec); err == nil {
		t.Fatal("expected markAllPiecesComplete to return Checkpoint error")
	}
	if len(spyCPFail.state) != 0 {
		t.Fatalf("dirty keys leaked after Checkpoint error rollback: %+v", spyCPFail.state)
	}

	// 4. SeedExistingLocalWith(TrustRecordedCompletion: true) durably checkpoints verified
	//    pieces to BoltDB in ONE batch BEFORE Engine.Close() is called.
	eng := newLocalTestEngine(t, dataDir)
	defer eng.Close()
	tor, err := eng.SeedExistingLocalWith(res.TorrentBytes, SeedLocalOptions{TrustRecordedCompletion: true})
	if err != nil {
		t.Fatalf("SeedExistingLocalWith: %v", err)
	}
	if tor.BytesCompleted() != tor.Length() {
		t.Fatalf("incomplete local seed: %d/%d", tor.BytesCompleted(), tor.Length())
	}
	dbBytes, err := os.ReadFile(filepath.Join(dataDir, localCompletionDirName, ".torrent.bolt.db"))
	if err != nil {
		t.Fatalf("read live bolt db: %v", err)
	}
	crashDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(crashDir, ".torrent.bolt.db"), dbBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	recovered, err := storage.NewBoltPieceCompletion(crashDir)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	ih, _ := torrentStorageInfoHash(spec)
	for i := 0; i < info.NumPieces(); i++ {
		c, err := recovered.Get(metainfo.PieceKey{InfoHash: ih, Index: i})
		if err != nil || !c.Ok || !c.Complete {
			t.Fatalf("verified piece %d not durably checkpointed before Close(): c=%+v err=%v", i, c, err)
		}
	}
}

func TestSanitizeMagnetFailClosedAllowlistTrackerLookupAndOuterDict(t *testing.T) {
	// 1. Fail-closed on malformed percent-escape (%ZZ), opaque/host/path magnets, wrong scheme, missing xt.
	for _, badMag := range []string{
		"magnet:?xt=urn:btih:" + strings.Repeat("a", 40) + "&tr=%ZZ",
		"magnet:x?xt=urn:btih:" + strings.Repeat("a", 40),
		"magnet://evil.example/?xt=urn:btih:" + strings.Repeat("a", 40),
		"magnet:/path?xt=urn:btih:" + strings.Repeat("a", 40),
		"http://evil.example/?xt=urn:btih:" + strings.Repeat("a", 40),
		"magnet:?dn=only-name-no-xt",
		"",
	} {
		if got := sanitizeMagnetURI(badMag); got != "" {
			t.Fatalf("SECURITY: sanitizeMagnetURI(%q) must fail closed to \"\", got %q", badMag, got)
		}
	}

	// AddMagnet fails closed when sanitizeMagnetURI returns "".
	eng := newLocalTestEngine(t, t.TempDir())
	defer eng.Close()
	if _, err := eng.AddMagnet("magnet:?xt=urn:btih:" + strings.Repeat("a", 40) + "&tr=%ZZ"); err == nil {
		t.Fatal("SECURITY: AddMagnet must fail closed on malformed magnet URI")
	}

	// 2. Strictly allowlists xt, dn, validated tr/ws/as and strips x.pe, xs, and arbitrary unknown params!
	rawMag := "magnet:?xt=urn:btmh:1220" + strings.Repeat("a", 64) +
		"&dn=qwen-model" +
		"&x.pe=127.0.0.1:6881&xs=http://169.254.169.254/torrent.torrent&unknown=evil" +
		"&ws=https://openface.co/ws/a/&ws=https://127.1/bad/" +
		"&as=https://cdn.example.org/a/&as=https://[fe80::1%25eth0]/bad/" +
		"&tr=udp://tracker.openface.co:6969/announce&tr=udp://2130706433:6969/announce"
	clean := sanitizeMagnetURI(rawMag)
	if clean == "" {
		t.Fatal("expected valid magnet to sanitize cleanly")
	}
	for _, forbidden := range []string{"x.pe", "xs=", "unknown=", "127.1", "fe80", "2130706433", "169.254.169.254"} {
		if strings.Contains(clean, forbidden) {
			t.Fatalf("SECURITY: sanitizeMagnetURI leaked %q in %q", forbidden, clean)
		}
	}
	for _, want := range []string{"xt=", "dn=qwen-model", "openface.co", "cdn.example.org", "tracker.openface.co"} {
		if !strings.Contains(clean, want) {
			t.Fatalf("expected sanitized magnet to keep %q, got %q", want, clean)
		}
	}

	// 3. Reject IPv6 zone IDs, .home.arpa, and non-canonical shorthand/integer/octal/hex IPv4 literals.
	for _, badHost := range []string{
		"[fe80::1%25eth0]",
		"[::1%25lo0]",
		"127.1",
		"2130706433",
		"0177.0.0.1",
		"0x7f000001",
		"0x7f.0.0.1",
		"router.home.arpa",
		"home.arpa",
	} {
		ws := "https://" + badHost + "/ws/"
		tr := "udp://" + badHost + ":6969/announce"
		if isSafePublicWebSeed(ws) {
			t.Errorf("SECURITY: isSafePublicWebSeed accepted %q", ws)
		}
		if isSafePublicTracker(tr) {
			t.Errorf("SECURITY: isSafePublicTracker accepted %q", tr)
		}
		if u, err := url.Parse(tr); err == nil {
			if ips, err := lookupSafeTrackerIP(u); err == nil {
				t.Errorf("SECURITY: lookupSafeTrackerIP(%q) succeeded with %v", tr, ips)
			}
		}
	}

	// lookupSafeTrackerIP allows public IP literals and blocks private/loopback/CGNAT/metadata IPs.
	for _, blocked := range []string{
		"udp://127.0.0.1:6969/announce",
		"https://10.0.0.1/announce",
		"udp://100.64.0.1:6969/announce",
		"https://169.254.169.254/announce",
		"http://1.1.1.1/announce",
	} {
		u, _ := url.Parse(blocked)
		if ips, err := lookupSafeTrackerIP(u); err == nil {
			t.Errorf("SECURITY: lookupSafeTrackerIP(%q) allowed %v", blocked, ips)
		}
	}
	pubU, _ := url.Parse("udp://1.1.1.1:6969/announce")
	if ips, err := lookupSafeTrackerIP(pubU); err != nil || len(ips) != 1 || ips[0].String() != "1.1.1.1" {
		t.Fatalf("expected public tracker IP 1.1.1.1 allowed, got ips=%v err=%v", ips, err)
	}

	// 4. ValidateTorrentOuterDict rejects root["nodes"] and >64 announce-list URLs.
	nodesTorrent, _ := bencode.Marshal(map[string]any{
		"info":  map[string]any{"name": "demo", "piece length": int64(16384), "length": int64(16)},
		"nodes": []any{[]any{"127.0.0.1", int64(6881)}},
	})
	if err := ValidateTorrentOuterDict(nodesTorrent); err == nil {
		t.Fatal("SECURITY: ValidateTorrentOuterDict must reject root[\"nodes\"]")
	}

	tooManyTiers := make([]any, 0, 65)
	for i := 0; i < 65; i++ {
		tooManyTiers = append(tooManyTiers, []any{"udp://tracker.openface.co:6969/announce"})
	}
	tooManyTorrent, _ := bencode.Marshal(map[string]any{
		"info":          map[string]any{"name": "demo", "piece length": int64(16384), "length": int64(16)},
		"announce-list": tooManyTiers,
	})
	if err := ValidateTorrentOuterDict(tooManyTorrent); err == nil {
		t.Fatal("SECURITY: ValidateTorrentOuterDict must reject >64 announce-list URLs")
	}

	maxOKTiers := tooManyTiers[:64]
	okTorrent, _ := bencode.Marshal(map[string]any{
		"info":          map[string]any{"name": "demo", "piece length": int64(16384), "length": int64(16)},
		"announce-list": maxOKTiers,
	})
	if err := ValidateTorrentOuterDict(okTorrent); err != nil {
		t.Fatalf("expected 64 announce-list URLs to pass, got %v", err)
	}
}

// M-6: Both sanitizeMetaInfo and SanitizeTorrentBytes must completely strip untrusted root DHT
// nodes (e.g. [["192.168.1.1", 80], ["169.254.169.254", 53]]) as well as rogue announce/url-list
// entries while preserving the info dict and infohash bit-for-bit.
func TestSanitizeMetaInfoAndTorrentBytesStripRootNodes(t *testing.T) {
	raw, err := bencode.Marshal(map[string]any{
		"announce": "http://192.168.1.1/announce",
		"nodes": []any{
			[]any{"192.168.1.1", int64(80)},
			[]any{"169.254.169.254", int64(53)},
		},
		"url-list": []any{
			"https://169.254.169.254/latest/meta-data/",
			"https://openface.co/ws/model/org/demo/rev1/",
		},
		"info": map[string]any{
			"name":         "demo",
			"piece length": int64(16384),
			"length":       int64(16),
			"pieces":       strings.Repeat("\x00", 20),
		},
	})
	if err != nil {
		t.Fatalf("bencode.Marshal: %v", err)
	}

	// 1. Direct sanitizeMetaInfo path: verify nodes are loaded before sanitization, then completely removed.
	mi, err := metainfo.Load(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("metainfo.Load: %v", err)
	}
	origInfoHash := mi.HashInfoBytes()
	origInfoBytes := append([]byte(nil), mi.InfoBytes...)
	if len(mi.Nodes) != 2 {
		t.Fatalf("expected 2 root nodes loaded before sanitization, got %d (%v)", len(mi.Nodes), mi.Nodes)
	}
	sanitizeMetaInfo(mi)
	if len(mi.Nodes) != 0 || mi.Nodes != nil {
		t.Fatalf("SECURITY: sanitizeMetaInfo failed to strip mi.Nodes: %v", mi.Nodes)
	}
	if mi.Announce != "" || len(mi.AnnounceList) != 0 {
		t.Fatalf("SECURITY: sanitizeMetaInfo failed to strip announce trackers: %q / %v", mi.Announce, mi.AnnounceList)
	}
	if len(mi.UrlList) != 1 || mi.UrlList[0] != "https://openface.co/ws/model/org/demo/rev1/" {
		t.Fatalf("unexpected sanitized UrlList after sanitizeMetaInfo: %v", mi.UrlList)
	}
	var miBuf bytes.Buffer
	if err := mi.Write(&miBuf); err != nil {
		t.Fatalf("mi.Write: %v", err)
	}
	miDecoded, err := bencode.Unmarshal(miBuf.Bytes())
	if err != nil {
		t.Fatalf("bencode.Unmarshal(miBuf): %v", err)
	}
	miRoot, ok := miDecoded.(map[string]any)
	if !ok {
		t.Fatalf("expected bencode root dict, got %T", miDecoded)
	}
	if _, hasNodes := miRoot["nodes"]; hasNodes {
		t.Fatalf("SECURITY: re-encoded sanitizeMetaInfo output still contains root \"nodes\": %v", miRoot["nodes"])
	}

	// 2. SanitizeTorrentBytes path: raw bencode outer dict must omit "nodes", keep info bytes intact, and pass ValidateTorrentOuterDict.
	sanitized, err := SanitizeTorrentBytes(raw)
	if err != nil {
		t.Fatalf("SanitizeTorrentBytes: %v", err)
	}
	decoded, err := bencode.Unmarshal(sanitized)
	if err != nil {
		t.Fatalf("bencode.Unmarshal(sanitized): %v", err)
	}
	root, ok := decoded.(map[string]any)
	if !ok {
		t.Fatalf("expected bencode root dict, got %T", decoded)
	}
	if _, hasNodes := root["nodes"]; hasNodes {
		t.Fatalf("SECURITY: SanitizeTorrentBytes output still contains root \"nodes\": %v", root["nodes"])
	}
	miAfter, err := metainfo.Load(bytes.NewReader(sanitized))
	if err != nil {
		t.Fatalf("metainfo.Load(sanitized): %v", err)
	}
	if len(miAfter.Nodes) != 0 {
		t.Fatalf("SECURITY: reloaded sanitized torrent still has mi.Nodes=%v", miAfter.Nodes)
	}
	if !bytes.Equal(miAfter.InfoBytes, origInfoBytes) || miAfter.HashInfoBytes() != origInfoHash {
		t.Fatalf("SanitizeTorrentBytes altered InfoBytes / infohash")
	}
	if len(miAfter.UrlList) != 1 || miAfter.UrlList[0] != "https://openface.co/ws/model/org/demo/rev1/" {
		t.Fatalf("unexpected sanitized UrlList from SanitizeTorrentBytes: %v", miAfter.UrlList)
	}
	if err := ValidateTorrentOuterDict(sanitized); err != nil {
		t.Fatalf("SanitizeTorrentBytes output failed ValidateTorrentOuterDict: %v", err)
	}
}

// M-11: P2P WebSeed/tracker IP checks must block CGNAT, Alibaba metadata, NAT64, 6to4, 0.0.0.0/8,
// and Teredo ranges while allowing legitimate public IPv4/IPv6 addresses.
func TestP2PBlocksNAT64SixToFourZeroNetCGNATAndTeredo(t *testing.T) {
	blockedIPs := []string{
		"100.64.0.1",
		"100.100.100.200",
		"64:ff9b::a9fe:a9fe",
		"64:ff9b:1::a9fe:a9fe",
		"2002:a9fe:a9fe::1",
		"2002:7f00:1::1",
		"0.1.2.3",
		"0.0.0.0",
		"2001:0:4136:e378:8000:63bf:3fff:fdd2",
		"::ffff:0:169.254.169.254",
		"100::1",
	}
	for _, rawIP := range blockedIPs {
		ip := net.ParseIP(rawIP)
		if ip == nil {
			t.Fatalf("failed to parse IP %q", rawIP)
		}
		if !isPrivateOrReservedIP(ip) {
			t.Errorf("SECURITY: isPrivateOrReservedIP(%s) returned false, want true", rawIP)
		}
		host := rawIP
		if strings.Contains(rawIP, ":") {
			host = "[" + rawIP + "]"
		}
		ws := "https://" + host + "/ws/"
		tr := "udp://" + host + ":6969/announce"
		if isSafePublicWebSeed(ws) {
			t.Errorf("SECURITY: isSafePublicWebSeed(%q) allowed blocked IP", ws)
		}
		if isSafePublicTracker(tr) {
			t.Errorf("SECURITY: isSafePublicTracker(%q) allowed blocked IP", tr)
		}
		if u, err := url.Parse(tr); err == nil {
			if ips, err := lookupSafeTrackerIP(u); err == nil {
				t.Errorf("SECURITY: lookupSafeTrackerIP(%q) allowed %v", tr, ips)
			}
		}
	}

	allowedIPs := []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"}
	for _, rawIP := range allowedIPs {
		ip := net.ParseIP(rawIP)
		if isPrivateOrReservedIP(ip) {
			t.Errorf("isPrivateOrReservedIP(%s) unexpectedly blocked public IP", rawIP)
		}
		host := rawIP
		if strings.Contains(rawIP, ":") {
			host = "[" + rawIP + "]"
		}
		if !isSafePublicWebSeed("https://" + host + "/ws/") {
			t.Errorf("isSafePublicWebSeed unexpectedly rejected public IP %s", rawIP)
		}
		if !isSafePublicTracker("udp://" + host + ":6969/announce") {
			t.Errorf("isSafePublicTracker unexpectedly rejected public IP %s", rawIP)
		}
	}
}

func TestMatchFileGlobsCaseSensitive(t *testing.T) {
	// Case-sensitive matcher must distinguish case in both basename and directory components.
	if MatchFileGlobsCaseSensitive("dir/Model-Q4_K_M.gguf", []string{"*q4_k_m.gguf"}) {
		t.Fatal("MatchFileGlobsCaseSensitive unexpectedly matched lowercase *q4_k_m.gguf against dir/Model-Q4_K_M.gguf")
	}
	if !MatchFileGlobsCaseSensitive("dir/Model-Q4_K_M.gguf", []string{"*Q4_K_M.gguf"}) {
		t.Fatal("MatchFileGlobsCaseSensitive failed to match *Q4_K_M.gguf against dir/Model-Q4_K_M.gguf")
	}
	if !MatchFileGlobsCaseSensitive("/dir/Model-Q4_K_M.gguf", []string{"dir/*Q4_K_M.gguf"}) {
		t.Fatal("MatchFileGlobsCaseSensitive failed to normalize leading slash and match dir/*Q4_K_M.gguf")
	}
	if MatchFileGlobsCaseSensitive("dir/Model-Q4_K_M.gguf", []string{"DIR/*Q4_K_M.gguf"}) {
		t.Fatal("MatchFileGlobsCaseSensitive unexpectedly matched wrong-case directory DIR/*Q4_K_M.gguf")
	}
	if !MatchFileGlobsCaseSensitive("dir/Model-Q4_K_M.gguf", []string{"", "   ", "*Q4_K_M.gguf"}) {
		t.Fatal("MatchFileGlobsCaseSensitive failed to skip empty/whitespace patterns")
	}
	if MatchFileGlobsCaseSensitive("dir/Model-Q4_K_M.gguf", []string{"", "   "}) {
		t.Fatal("MatchFileGlobsCaseSensitive should return false when all patterns are empty/whitespace")
	}
	if !MatchFileGlobsCaseSensitive("dir/Model-Q4_K_M.gguf", nil) {
		t.Fatal("MatchFileGlobsCaseSensitive should match everything when patterns slice is empty")
	}

	// Default MatchFileGlobs must remain case-insensitive for CLI UX parity.
	if !MatchFileGlobs("dir/Model-Q4_K_M.gguf", []string{"*q4_k_m.gguf"}) {
		t.Fatal("MatchFileGlobs regressed: expected case-insensitive match for *q4_k_m.gguf against dir/Model-Q4_K_M.gguf")
	}
}
