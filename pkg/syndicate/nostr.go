// Package syndicate implements OpenFace's protocol-agnostic archival syndication
// engine, including a pure-Go Nostr NIP-01 + NIP-35 (kind:2003) event builder,
// BIP-340 Schnorr signing & strict verification, Dual-Crypto Trust Bridge
// pairing BIP-340 events with Ed25519 BEP-44 witnesses, SSRF-safe WebSocket
// relay publishing/querying, and restart-safe broadcast deduplication.
package syndicate

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/coder/websocket"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

const (
	// KindTorrent is the Nostr NIP-35 BitTorrent event kind.
	KindTorrent = 2003

	// DefaultOfficialNostrPubKeyHex is OpenFace's pinned official Nostr x-only public key
	// published at https://openface.co/.well-known/nostr.json (_@openface.co / archive@openface.co).
	DefaultOfficialNostrPubKeyHex = "503b3a585932fbea6aec56c0ed5a9b2a8309402ff5f092459e1014936e131e67"
	// DefaultOfficialNostrRelaysCSV lists OpenFace's default public Nostr relays for
	// explicit --nostr CLI resolution when --nostr-relays / OPENFACE_NOSTR_RELAYS is unset.
	DefaultOfficialNostrRelaysCSV = "wss://relay.damus.io,wss://nos.lol,wss://relay.primal.net,wss://relay.snort.social"

	// DefaultRelayTimeout is the default per-relay WebSocket dial + roundtrip timeout.
	DefaultRelayTimeout = 8 * time.Second
	// DefaultMaxFrameBytes caps inbound/outbound WebSocket frames to 512 KiB.
	DefaultMaxFrameBytes int64 = 512 * 1024
	// MaxEventWireMargin reserves headroom below DefaultMaxFrameBytes so inbound relay
	// ["EVENT","of-<16hex>",<ev>] framing (+33B), JSON whitespace, and HTML escaping
	// always fit safely within SetReadLimit.
	MaxEventWireMargin = 4096
	// DefaultMaxEvents caps the number of verified NIP-35 events collected per query.
	DefaultMaxEvents = 64
	// maxTargetedFallbackTimeout caps the first-pass targeted #t REQ sub-timeout when
	// a legacy #t:["openface"] fallback REQ is eligible.
	maxTargetedFallbackTimeout = 4 * time.Second

	// MaxNIP35FileTags caps per-event ["file", ...] tags for relay size hygiene.
	MaxNIP35FileTags = 64
	// maxBuiltEventBytes ensures generated NIP-35 events stay comfortably under 512 KiB.
	maxBuiltEventBytes = 384 * 1024
	// maxWitnessTagB64Bytes caps embedded base64-encoded BEP-44 witness JSON payloads.
	maxWitnessTagB64Bytes = 8 * 1024
	// maxTrackersPerEvent caps ["tracker", ...] tags on a NIP-35 event.
	maxTrackersPerEvent = 16
	// maxWebSeedsPerEvent caps ["webseed", ...] tags on a NIP-35 event.
	maxWebSeedsPerEvent = 16
	// maxFutureEventSkew rejects events timestamped more than 24h in the future.
	maxFutureEventSkew = 24 * time.Hour

	// dedupSyncEvery and dedupSyncInterval coalesce fsync barriers in BroadcastDeduper
	// when callers invoke Mark/MarkKey repeatedly without explicit batching.
	dedupSyncEvery    = 64
	dedupSyncInterval = 5 * time.Second
)

// nostrNow returns current UTC time; overrideable in package tests for deterministic skew checks.
var nostrNow = func() time.Time { return time.Now().UTC() }

var (
	// ErrRelayRateLimited indicates that a Nostr relay declined an event due to rate limiting.
	ErrRelayRateLimited = errors.New("syndicate: relay rate limited")
	// ErrRelayBlocked indicates that a relay URL violated scheme or SSRF safety policy.
	ErrRelayBlocked = errors.New("syndicate: relay URL blocked by security policy")
)

// NostrEvent is a canonical NIP-01 Nostr event.
type NostrEvent struct {
	ID        string     `json:"id"`
	PubKey    string     `json:"pubkey"`
	CreatedAt int64      `json:"created_at"`
	Kind      int        `json:"kind"`
	Tags      [][]string `json:"tags"`
	Content   string     `json:"content"`
	Sig       string     `json:"sig"`
}

// RelayClientOptions configures SSRF-safe WebSocket relay publishing and querying.
type RelayClientOptions struct {
	AllowInsecureRelay bool
	Timeout            time.Duration
	MaxFrameBytes      int64
	MaxEvents          int
	Subset             string
}

func normalizeRelayOptions(opts RelayClientOptions) RelayClientOptions {
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultRelayTimeout
	}
	if opts.MaxFrameBytes <= 0 {
		opts.MaxFrameBytes = DefaultMaxFrameBytes
	}
	if opts.MaxEvents <= 0 {
		opts.MaxEvents = DefaultMaxEvents
	}
	opts.Subset = strings.TrimSpace(opts.Subset)
	return opts
}

// PublishResult reports a relay's NIP-01 OK/NOTICE response to an EVENT submission.
type PublishResult struct {
	Relay       string
	EventID     string
	Accepted    bool
	Duplicate   bool
	RateLimited bool
	Message     string
}

// GenerateNostrKeypair generates a fresh secp256k1 private key and BIP-340 x-only public key (both 64-char lowercase hex).
func GenerateNostrKeypair() (privKeyHex string, pubKeyHex string, err error) {
	priv, err := btcec.NewPrivateKey()
	if err != nil {
		return "", "", fmt.Errorf("syndicate: generate secp256k1 keypair: %w", err)
	}
	privBytes := priv.Serialize()
	pubBytes := schnorr.SerializePubKey(priv.PubKey())
	return hex.EncodeToString(privBytes), hex.EncodeToString(pubBytes), nil
}

// ParsePrivateKey parses a Nostr private key from either 64-char hex or NIP-19 Bech32 (nsec1...),
// returning the secp256k1 private key and its canonical 64-char lowercase hex x-only public key.
func ParsePrivateKey(input string) (*btcec.PrivateKey, string, error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return nil, "", errors.New("syndicate: empty Nostr private key")
	}
	var raw []byte
	var err error
	if strings.HasPrefix(strings.ToLower(s), "nsec1") {
		hrp, data, derr := bech32Decode(s)
		if derr != nil {
			return nil, "", fmt.Errorf("syndicate: invalid nsec key: %w", derr)
		}
		if hrp != "nsec" {
			return nil, "", fmt.Errorf("syndicate: expected nsec HRP, got %q", hrp)
		}
		raw = data
	} else {
		if len(s) != 64 {
			return nil, "", fmt.Errorf("syndicate: invalid hex private key length %d (expected 64)", len(s))
		}
		raw, err = hex.DecodeString(s)
		if err != nil {
			return nil, "", fmt.Errorf("syndicate: invalid hex private key: %w", err)
		}
	}
	if len(raw) != btcec.PrivKeyBytesLen {
		return nil, "", fmt.Errorf("syndicate: invalid private key byte length %d (expected 32)", len(raw))
	}
	var scalar btcec.ModNScalar
	if overflow := scalar.SetByteSlice(raw); overflow || scalar.IsZero() {
		return nil, "", errors.New("syndicate: invalid secp256k1 private key scalar (zero or >= curve order)")
	}
	priv := btcec.PrivKeyFromScalar(&scalar)
	pubHex := hex.EncodeToString(schnorr.SerializePubKey(priv.PubKey()))
	return priv, pubHex, nil
}

// ParsePublicKey parses a Nostr BIP-340 x-only public key from either 64-char hex or NIP-19 Bech32 (npub1...),
// validating that it lies on secp256k1 and returning canonical 64-char lowercase hex.
func ParsePublicKey(input string) (string, error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return "", errors.New("syndicate: empty Nostr public key")
	}
	var raw []byte
	var err error
	if strings.HasPrefix(strings.ToLower(s), "npub1") {
		hrp, data, derr := bech32Decode(s)
		if derr != nil {
			return "", fmt.Errorf("syndicate: invalid npub key: %w", derr)
		}
		if hrp != "npub" {
			return "", fmt.Errorf("syndicate: expected npub HRP, got %q", hrp)
		}
		raw = data
	} else {
		if len(s) != 64 {
			return "", fmt.Errorf("syndicate: invalid hex public key length %d (expected 64)", len(s))
		}
		raw, err = hex.DecodeString(s)
		if err != nil {
			return "", fmt.Errorf("syndicate: invalid hex public key: %w", err)
		}
	}
	if len(raw) != schnorr.PubKeyBytesLen {
		return "", fmt.Errorf("syndicate: invalid public key byte length %d (expected 32)", len(raw))
	}
	if _, err := schnorr.ParsePubKey(raw); err != nil {
		return "", fmt.Errorf("syndicate: invalid BIP-340 x-only public key: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// EncodeNpub formats a 64-char hex (or npub1...) BIP-340 x-only public key as NIP-19 Bech32 npub1...
func EncodeNpub(pubKeyInput string) (string, error) {
	pubHex, err := ParsePublicKey(pubKeyInput)
	if err != nil {
		return "", err
	}
	raw, err := hex.DecodeString(pubHex)
	if err != nil {
		return "", err
	}
	return bech32Encode("npub", raw)
}

// EncodeNsec formats a 64-char hex (or nsec1...) secp256k1 private key as NIP-19 Bech32 nsec1...
func EncodeNsec(privKeyInput string) (string, error) {
	priv, _, err := ParsePrivateKey(privKeyInput)
	if err != nil {
		return "", err
	}
	return bech32Encode("nsec", priv.Serialize())
}

// SerializeEvent produces the exact canonical NIP-01 UTF-8 JSON serialization:
//
//	[0,<pubkey>,<created_at>,<kind>,<tags>,<content>]
//
// with zero whitespace and zero HTML escaping (matching NIP-01 strictly).
func SerializeEvent(ev *NostrEvent) ([]byte, error) {
	if ev == nil {
		return nil, errors.New("syndicate: nil event")
	}
	if !isLowerHex(ev.PubKey, 64) {
		return nil, errors.New("syndicate: event pubkey must be 64 lowercase hex characters")
	}
	if !utf8.ValidString(ev.Content) {
		return nil, errors.New("syndicate: event content contains invalid UTF-8")
	}
	dst := make([]byte, 0, 256+len(ev.Content))
	dst = append(dst, '[', '0', ',')
	dst = appendNIP01JSONString(dst, ev.PubKey)
	dst = append(dst, ',')
	dst = strconv.AppendInt(dst, ev.CreatedAt, 10)
	dst = append(dst, ',')
	dst = strconv.AppendInt(dst, int64(ev.Kind), 10)
	dst = append(dst, ',', '[')
	for i, tag := range ev.Tags {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = append(dst, '[')
		for j, item := range tag {
			if !utf8.ValidString(item) {
				return nil, errors.New("syndicate: event tag contains invalid UTF-8")
			}
			if j > 0 {
				dst = append(dst, ',')
			}
			dst = appendNIP01JSONString(dst, item)
		}
		dst = append(dst, ']')
	}
	dst = append(dst, ']', ',')
	dst = appendNIP01JSONString(dst, ev.Content)
	dst = append(dst, ']')
	return dst, nil
}

// ComputeEventID computes the canonical NIP-01 SHA-256 event ID (lowercase hex and raw 32-byte digest).
func ComputeEventID(ev *NostrEvent) (string, [32]byte, error) {
	raw, err := SerializeEvent(ev)
	if err != nil {
		return "", [32]byte{}, err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), sum, nil
}

// SignEvent computes ev.PubKey, canonical NIP-01 ev.ID, and a deterministic BIP-340 Schnorr
// signature ev.Sig using btcec/v2/schnorr with a private key in 64-char hex or NIP-19 nsec1... format.
func SignEvent(ev *NostrEvent, privKeyInput string) error {
	if ev == nil {
		return errors.New("syndicate: nil event")
	}
	priv, pubHex, err := ParsePrivateKey(privKeyInput)
	if err != nil {
		return err
	}
	if ev.Tags == nil {
		ev.Tags = [][]string{}
	}
	ev.PubKey = pubHex
	idHex, idHash, err := ComputeEventID(ev)
	if err != nil {
		return err
	}
	sig, err := schnorr.Sign(priv, idHash[:])
	if err != nil {
		return fmt.Errorf("syndicate: BIP-340 schnorr sign failed: %w", err)
	}
	ev.ID = idHex
	ev.Sig = hex.EncodeToString(sig.Serialize())
	return nil
}

// VerifyEvent strictly verifies a NIP-01 event using btcec/v2/schnorr:
//   - positive CreatedAt within +24h future clock skew
//   - 32-byte canonical lowercase hex x-only secp256k1 pubkey
//   - 32-byte canonical lowercase hex ID equal to sha256(canonical NIP-01 JSON)
//   - 64-byte canonical lowercase hex BIP-340 Schnorr signature verifying over ID
func VerifyEvent(ev *NostrEvent) error {
	return verifyEventAt(ev, nostrNow())
}

func verifyEventAt(ev *NostrEvent, now time.Time) error {
	if ev == nil {
		return errors.New("syndicate: nil event")
	}
	if ev.CreatedAt <= 0 {
		return errors.New("syndicate: event created_at must be > 0")
	}
	if ev.CreatedAt > now.UTC().Add(maxFutureEventSkew).Unix() {
		return errors.New("syndicate: event created_at exceeds maximum allowed future clock skew (+24h)")
	}
	if !isLowerHex(ev.PubKey, 64) {
		return errors.New("syndicate: invalid pubkey (must be 64 lowercase hex chars)")
	}
	if !isLowerHex(ev.ID, 64) {
		return errors.New("syndicate: invalid event id (must be 64 lowercase hex chars)")
	}
	if !isLowerHex(ev.Sig, 128) {
		return errors.New("syndicate: invalid signature (must be 128 lowercase hex chars)")
	}

	pubBytes, err := hex.DecodeString(ev.PubKey)
	if err != nil || len(pubBytes) != schnorr.PubKeyBytesLen {
		return errors.New("syndicate: failed to decode pubkey hex")
	}
	pubKey, err := schnorr.ParsePubKey(pubBytes)
	if err != nil {
		return fmt.Errorf("syndicate: invalid secp256k1 x-only pubkey: %w", err)
	}

	idBytes, err := hex.DecodeString(ev.ID)
	if err != nil || len(idBytes) != 32 {
		return errors.New("syndicate: failed to decode event id hex")
	}
	_, expectedHash, err := ComputeEventID(ev)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(idBytes, expectedHash[:]) != 1 {
		return errors.New("syndicate: event id does not match canonical NIP-01 sha256 digest")
	}

	sigBytes, err := hex.DecodeString(ev.Sig)
	if err != nil || len(sigBytes) != schnorr.SignatureSize {
		return errors.New("syndicate: failed to decode signature hex")
	}
	sig, err := schnorr.ParseSignature(sigBytes)
	if err != nil {
		return fmt.Errorf("syndicate: invalid BIP-340 schnorr signature encoding: %w", err)
	}
	if !sig.Verify(expectedHash[:], pubKey) {
		return errors.New("syndicate: BIP-340 schnorr signature verification failed")
	}
	return nil
}

// BuildNIP35Event constructs and signs a canonical NIP-35 (kind:2003) torrent announcement
// for an OpenFace catalog entry. When entry.DHTRecord is present, it embeds the Dual-Crypto
// Trust Bridge tag ["openface_witness", pubkeyHex, base64JSONSignedDHTRecord].
func BuildNIP35Event(entry catalog.Entry, baseURL string, privKeyHex string, now time.Time) (*NostrEvent, error) {
	m := entry.Manifest
	repoID := strings.Trim(strings.TrimSpace(m.RepoID), "/")
	if repoID == "" {
		return nil, errors.New("syndicate: manifest repo_id is required")
	}
	repoType := strings.ToLower(strings.TrimSpace(m.RepoType))
	if repoType != "dataset" {
		repoType = "model"
	}
	ih2 := strings.ToLower(strings.TrimSpace(m.InfoHashV2))
	if !isLowerHex(ih2, 64) {
		return nil, fmt.Errorf("syndicate: invalid infohash_v2 %q (expected 64 hex chars)", m.InfoHashV2)
	}
	ih1 := strings.ToLower(strings.TrimSpace(m.InfoHashV1))
	if ih1 != "" && !isLowerHex(ih1, 40) {
		return nil, fmt.Errorf("syndicate: invalid infohash_v1 %q (expected 40 hex chars)", m.InfoHashV1)
	}
	subset := strings.TrimSpace(m.Subset)
	revision := strings.TrimSpace(m.Revision)

	if now.IsZero() {
		now = time.Now().UTC()
	}

	title := repoID
	if subset != "" {
		title = fmt.Sprintf("%s [%s]", repoID, subset)
	}

	tags := make([][]string, 0, 24+minInt(len(m.Files), MaxNIP35FileTags))
	if ih1 != "" {
		tags = append(tags, []string{"x", ih1})
	}
	tags = append(tags, []string{"btmh", "1220" + ih2})
	tags = append(tags, []string{"title", title})
	tags = append(tags, []string{"size", strconv.FormatInt(m.TotalSizeBytes, 10)})
	tags = append(tags, []string{"d", repoType + ":" + repoID + ":" + subset + ":" + revision})
	tags = append(tags, []string{"openface_repo", repoType, repoID, subset, revision})

	// Dual-Crypto Trust Bridge: embed Ed25519-signed BEP-44 dhtkeep.Record before file tags
	// so it is never truncated by size budgets.
	if entry.DHTRecord != nil {
		pkHex := strings.ToLower(strings.TrimSpace(entry.DHTRecord.PublicKeyHex))
		if !isLowerHex(pkHex, 64) {
			return nil, errors.New("syndicate: dht_record has invalid public key hex")
		}
		rawRec, err := marshalJSONNoEscape(entry.DHTRecord)
		if err != nil {
			return nil, fmt.Errorf("syndicate: marshal dht_record: %w", err)
		}
		b64Rec := base64.StdEncoding.EncodeToString(rawRec)
		if len(b64Rec) > maxWitnessTagB64Bytes {
			return nil, fmt.Errorf("syndicate: encoded dht_record exceeds %d byte limit", maxWitnessTagB64Bytes)
		}
		tags = append(tags, []string{"openface_witness", pkHex, b64Rec})
	}

	// Safe public trackers only.
	rawTrackers := m.Trackers
	if len(rawTrackers) == 0 {
		rawTrackers = torrentpack.DefaultTrackers
	}
	seenTracker := make(map[string]bool, len(rawTrackers))
	trackerCount := 0
	for _, tr := range rawTrackers {
		tr = strings.TrimSpace(tr)
		if tr == "" || seenTracker[tr] || !isSafePublicTrackerURL(tr) {
			continue
		}
		seenTracker[tr] = true
		tags = append(tags, []string{"tracker", tr})
		trackerCount++
		if trackerCount >= maxTrackersPerEvent {
			break
		}
	}

	// Safe public WebSeeds: <baseURL>/ws/... + pinned HF commit URL + extra safe manifest webseeds.
	seenWebSeed := make(map[string]bool, 4+len(m.WebSeeds))
	webSeedCount := 0
	addWebSeed := func(raw string) {
		if webSeedCount >= maxWebSeedsPerEvent {
			return
		}
		ws := strings.TrimSpace(raw)
		if ws == "" || seenWebSeed[ws] || !isSafePublicWebSeedURL(ws) {
			return
		}
		seenWebSeed[ws] = true
		tags = append(tags, []string{"webseed", ws})
		webSeedCount++
	}
	if revision != "" {
		if cleanBase := strings.TrimRight(strings.TrimSpace(baseURL), "/"); cleanBase != "" {
			addWebSeed(fmt.Sprintf("%s/ws/%s/%s/%s/", cleanBase, repoType, escapeRepoPath(repoID), url.PathEscape(revision)))
		}
		if repoType == "dataset" {
			addWebSeed(fmt.Sprintf("https://huggingface.co/datasets/%s/resolve/%s/", escapeRepoPath(repoID), url.PathEscape(revision)))
		} else {
			addWebSeed(fmt.Sprintf("https://huggingface.co/%s/resolve/%s/", escapeRepoPath(repoID), url.PathEscape(revision)))
		}
	}
	for _, ws := range m.WebSeeds {
		addWebSeed(ws)
	}

	// Standardized OpenFace topic tags.
	seenTopic := make(map[string]bool, 12)
	addTopic := func(t string) {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || seenTopic[t] {
			return
		}
		seenTopic[t] = true
		tags = append(tags, []string{"t", t})
	}
	addTopic("openface")
	addTopic("openface:" + repoType + ":" + strings.ToLower(repoID))
	addTopic(repoType)
	if m.Tier == 0 {
		addTopic("tier0")
	}
	if hasFormatSignal(entry, "gguf") {
		addTopic("gguf")
	}
	if hasFormatSignal(entry, "safetensors") {
		addTopic("safetensors")
	}
	if catalog.IsRescuedUpstream(entry.UpstreamStatus) {
		addTopic("rescued")
	}
	if entry.VerifiedOrg || catalog.IsOfficialOrg(repoID) {
		addTopic("official")
	}

	content := buildNIP35Content(entry, repoType)

	// Cap file tags cleanly to top MaxNIP35FileTags while keeping the serialized event well below 512 KiB.
	selectedFiles := selectNIP35Files(m.Files, MaxNIP35FileTags)
	estBytes := len(content) + 2048
	for _, tag := range tags {
		for _, cell := range tag {
			estBytes += len(cell) + 4
		}
	}
	for _, f := range selectedFiles {
		fileTag := []string{
			"file",
			f.Path,
			strconv.FormatInt(f.SizeBytes, 10),
			strings.ToLower(strings.TrimSpace(f.PiecesRoot)),
			strings.ToLower(strings.TrimSpace(f.SHA256)),
		}
		tagCost := 16
		for _, cell := range fileTag {
			tagCost += len(cell) + 4
		}
		if estBytes+tagCost > maxBuiltEventBytes {
			break
		}
		tags = append(tags, fileTag)
		estBytes += tagCost
	}

	ev := &NostrEvent{
		CreatedAt: now.UTC().Unix(),
		Kind:      KindTorrent,
		Tags:      tags,
		Content:   content,
	}
	if err := SignEvent(ev, privKeyHex); err != nil {
		return nil, err
	}
	rawWire, err := marshalJSONNoEscape(ev)
	if err != nil {
		return nil, err
	}
	if int64(len(rawWire))+MaxEventWireMargin > DefaultMaxFrameBytes {
		return nil, fmt.Errorf("syndicate: serialized NIP-35 event size %d (+%dB wire frame margin) exceeds %d byte cap", len(rawWire), MaxEventWireMargin, DefaultMaxFrameBytes)
	}
	return ev, nil
}

// VerifyNIP35Witness verifies BOTH the Nostr event's BIP-340 Schnorr signature (VerifyEvent)
// AND its embedded Ed25519-signed BEP-44 dhtkeep.Record in ["openface_witness", pubkeyHex, base64JSON].
// Strictly fails closed if trustedWitnessKeys has no valid canonical Ed25519 keys, if the event
// lacks a single canonical openface_repo tag (or has conflicting d/x/btmh tags or >32 witness tags),
// or if the embedded record fails repo-salt/infohash/revision/trust verification.
func VerifyNIP35Witness(ev *NostrEvent, trustedWitnessKeys map[string]bool) (*dhtkeep.Record, error) {
	parsedTrusted := manifest.PreparseTrustedKeys(trustedWitnessKeys)
	if len(parsedTrusted) == 0 {
		return nil, errors.New("syndicate: trustedWitnessKeys must contain at least one canonical Ed25519 witness key")
	}
	if ev == nil {
		return nil, errors.New("syndicate: nil event")
	}
	if ev.Kind != KindTorrent {
		return nil, fmt.Errorf("syndicate: unexpected event kind %d (expected %d)", ev.Kind, KindTorrent)
	}
	if err := verifyEventAt(ev, nostrNow()); err != nil {
		return nil, err
	}

	btmhHash, err := ExtractBTMHInfoHashV2(ev)
	if err != nil {
		return nil, err
	}

	var (
		repoTagCount int
		repoType     string
		repoID       string
		subset       string
		revision     string
		xHashV1      string
		dTags        [][]string
		witnessTags  [][]string
	)
	for _, tag := range ev.Tags {
		if len(tag) == 0 {
			continue
		}
		switch tag[0] {
		case "openface_repo":
			repoTagCount++
			if repoTagCount > 1 {
				return nil, errors.New("syndicate: duplicate openface_repo tags on NIP-35 event")
			}
			if len(tag) != 5 {
				return nil, errors.New("syndicate: malformed openface_repo tag (expected 5 elements)")
			}
			repoType = strings.ToLower(strings.TrimSpace(tag[1]))
			repoID = strings.TrimSpace(tag[2])
			subset = strings.TrimSpace(tag[3])
			revision = strings.TrimSpace(tag[4])
			if (repoType != "model" && repoType != "dataset") || repoID == "" || revision == "" {
				return nil, errors.New("syndicate: openface_repo tag requires valid repo_type, repo_id, and revision")
			}
			if strings.ContainsAny(tag[2], "\r\n\x00") || !isValidNIP35RepoID(repoID) {
				return nil, fmt.Errorf("syndicate: invalid openface_repo repo_id %q", repoID)
			}
			if strings.ContainsAny(tag[3], "\r\n\x00") || !isValidNIP35Subset(subset) {
				return nil, fmt.Errorf("syndicate: invalid openface_repo subset %q", subset)
			}
		case "d":
			dTags = append(dTags, tag)
		case "x":
			if len(tag) < 2 {
				return nil, errors.New("syndicate: malformed x tag on NIP-35 event")
			}
			val := strings.ToLower(strings.TrimSpace(tag[1]))
			if !isLowerHex(val, 40) {
				return nil, fmt.Errorf("syndicate: invalid x infohash_v1 %q", tag[1])
			}
			if xHashV1 != "" && xHashV1 != val {
				return nil, errors.New("syndicate: conflicting x tags on NIP-35 event")
			}
			xHashV1 = val
		case "openface_witness":
			witnessTags = append(witnessTags, tag)
			if len(witnessTags) > manifest.MaxAttestations {
				return nil, fmt.Errorf("syndicate: NIP-35 event exceeds maximum %d openface_witness tags", manifest.MaxAttestations)
			}
		}
	}

	if repoTagCount != 1 {
		return nil, errors.New("syndicate: NIP-35 event is missing required openface_repo tag")
	}
	expectedD := repoType + ":" + repoID + ":" + subset + ":" + revision
	for _, tag := range dTags {
		if len(tag) < 2 || strings.TrimSpace(tag[1]) != expectedD {
			return nil, fmt.Errorf("syndicate: conflicting d tag on NIP-35 event (expected %q)", expectedD)
		}
	}
	if len(witnessTags) == 0 {
		return nil, errors.New("syndicate: NIP-35 event is missing required openface_witness tag")
	}

	var (
		verifiedRec  *dhtkeep.Record
		lastTrustErr error
	)
	for _, tag := range witnessTags {
		if len(tag) < 3 {
			return nil, errors.New("syndicate: malformed openface_witness tag (expected 3 elements)")
		}
		tagPubHex := strings.ToLower(strings.TrimSpace(tag[1]))
		if !isLowerHex(tagPubHex, 64) {
			return nil, errors.New("syndicate: invalid openface_witness public key hex")
		}
		pk, ok := manifest.ParseCanonicalEd25519PublicKey(tagPubHex)
		if !ok {
			return nil, errors.New("syndicate: rejected non-canonical or small-order openface_witness key")
		}
		b64Payload := strings.TrimSpace(tag[2])
		if b64Payload == "" || len(b64Payload) > maxWitnessTagB64Bytes {
			return nil, errors.New("syndicate: invalid or oversized openface_witness payload")
		}
		if _, trusted := parsedTrusted[pk]; !trusted {
			lastTrustErr = errors.New("openface_witness public key is not in trusted witness set")
			continue
		}

		rawJSON, derr := base64.StdEncoding.DecodeString(b64Payload)
		if derr != nil {
			return nil, fmt.Errorf("syndicate: decode openface_witness base64: %w", derr)
		}
		var rec dhtkeep.Record
		if uerr := json.Unmarshal(rawJSON, &rec); uerr != nil {
			return nil, fmt.Errorf("syndicate: decode openface_witness dht_record JSON: %w", uerr)
		}
		if !strings.EqualFold(strings.TrimSpace(rec.PublicKeyHex), tagPubHex) {
			return nil, errors.New("syndicate: openface_witness pubkey tag does not match embedded dht_record key")
		}

		// Single cryptographic verification pass strictly bound to (repoType, repoID, subset)
		// and trustedWitnessKeys — never fall back to unbound VerifySelf.
		payload, _, verr := rec.VerifyForRepo(repoType, repoID, subset, trustedWitnessKeys)
		if verr != nil {
			return nil, fmt.Errorf("syndicate: embedded Ed25519 witness record failed verification: %w", verr)
		}
		if !strings.EqualFold(payload.InfoHashV2, btmhHash) {
			return nil, fmt.Errorf("syndicate: embedded witness infohash_v2 %s does not match btmh tag %s", payload.InfoHashV2, btmhHash)
		}
		if xHashV1 != "" && !strings.EqualFold(xHashV1, payload.InfoHashV1) {
			return nil, fmt.Errorf("syndicate: embedded witness infohash_v1 %s does not match x tag %s", payload.InfoHashV1, xHashV1)
		}
		if payload.Revision != revision {
			return nil, fmt.Errorf("syndicate: embedded witness revision %q does not match openface_repo revision %q", payload.Revision, revision)
		}
		if verifiedRec == nil || rec.Seq > verifiedRec.Seq {
			recCopy := rec
			verifiedRec = &recCopy
		}
	}

	if verifiedRec == nil {
		if lastTrustErr != nil {
			return nil, fmt.Errorf("syndicate: openface_witness key not trusted: %w", lastTrustErr)
		}
		return nil, errors.New("syndicate: no trusted openface_witness signature found")
	}
	return verifiedRec, nil
}

// ExtractBTMHInfoHashV2 extracts and validates the 64-char lowercase hex BitTorrent v2 infohash
// from a NIP-35 event's ["btmh", "1220"+hex64] tag, rejecting conflicting duplicates.
func ExtractBTMHInfoHashV2(ev *NostrEvent) (string, error) {
	if ev == nil {
		return "", errors.New("syndicate: nil event")
	}
	found := ""
	for _, tag := range ev.Tags {
		if len(tag) < 2 || tag[0] != "btmh" {
			continue
		}
		val := strings.ToLower(strings.TrimSpace(tag[1]))
		if !strings.HasPrefix(val, "1220") {
			return "", fmt.Errorf("syndicate: invalid btmh multihash prefix in %q", tag[1])
		}
		h := strings.TrimPrefix(val, "1220")
		if !isLowerHex(h, 64) {
			return "", fmt.Errorf("syndicate: invalid btmh infohash_v2 %q", tag[1])
		}
		if found != "" && found != h {
			return "", errors.New("syndicate: conflicting btmh tags on event")
		}
		found = h
	}
	if found == "" {
		return "", errors.New("syndicate: missing btmh tag on NIP-35 event")
	}
	return found, nil
}

// ExtractEventDedupTuple extracts (repoID, revision, infoHashV2) from a NIP-35 event's tags
// for deterministic BroadcastDeduper keying.
func ExtractEventDedupTuple(ev *NostrEvent) (repoID, revision, infoHashV2 string) {
	if ev == nil {
		return "", "", ""
	}
	infoHashV2, _ = ExtractBTMHInfoHashV2(ev)
	for _, tag := range ev.Tags {
		if len(tag) >= 5 && tag[0] == "openface_repo" {
			repoID = strings.TrimSpace(tag[2])
			revision = strings.TrimSpace(tag[4])
			return repoID, revision, infoHashV2
		}
	}
	for _, tag := range ev.Tags {
		if len(tag) >= 2 && tag[0] == "d" {
			parts := strings.SplitN(tag[1], ":", 4)
			if len(parts) == 4 {
				repoID = strings.TrimSpace(parts[1])
				revision = strings.TrimSpace(parts[3])
				return repoID, revision, infoHashV2
			}
		}
	}
	return "", "", infoHashV2
}

// ValidateRelayURL checks that relayURL uses wss:// (or ws:// only when allowInsecure is true),
// carries no embedded credentials, and when allowInsecure is false does not target loopback,
// private, CGNAT, link-local/metadata, or local-domain hosts.
func ValidateRelayURL(relayURL string, allowInsecure bool) (*url.URL, error) {
	raw := strings.TrimSpace(relayURL)
	if raw == "" {
		return nil, fmt.Errorf("%w: empty relay URL", ErrRelayBlocked)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%w: malformed relay URL %q", ErrRelayBlocked, RedactWebhookURL(relayURL))
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: relay URL must not contain credentials", ErrRelayBlocked)
	}
	scheme := strings.ToLower(u.Scheme)
	if allowInsecure {
		if scheme != "wss" && scheme != "ws" {
			return nil, fmt.Errorf("%w: unsupported relay scheme %q (expected wss or ws)", ErrRelayBlocked, u.Scheme)
		}
	} else {
		if scheme != "wss" {
			return nil, fmt.Errorf("%w: refusing non-wss relay scheme %q", ErrRelayBlocked, u.Scheme)
		}
	}

	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" {
		return nil, fmt.Errorf("%w: relay URL missing hostname", ErrRelayBlocked)
	}
	if strings.Contains(host, "%") {
		return nil, fmt.Errorf("%w: blocked IPv6 zone identifier in relay host %q", ErrRelayBlocked, host)
	}
	if host == "metadata.google.internal" || host == "onion" || strings.HasSuffix(host, ".onion") {
		return nil, fmt.Errorf("%w: blocked relay host %q", ErrRelayBlocked, host)
	}
	if strings.Contains(host, ":") {
		if _, err := netip.ParseAddr(host); err != nil {
			return nil, fmt.Errorf("%w: blocked malformed/non-canonical IPv6 relay host %q", ErrRelayBlocked, host)
		}
	}
	if fastfetch.IsNonCanonicalIPv4Literal(host) {
		return nil, fmt.Errorf("%w: blocked non-canonical numeric relay host %q", ErrRelayBlocked, host)
	}
	if ip := fastfetch.ParseHostIP(host); ip != nil {
		if fastfetch.IsBlockedIP(ip, allowInsecure) {
			return nil, fmt.Errorf("%w: blocked non-public/reserved relay IP %s", ErrRelayBlocked, ip)
		}
	} else if !allowInsecure {
		if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
			host == "local" || strings.HasSuffix(host, ".local") ||
			host == "internal" || strings.HasSuffix(host, ".internal") ||
			host == "home.arpa" || strings.HasSuffix(host, ".home.arpa") {
			return nil, fmt.Errorf("%w: blocked local relay host %q", ErrRelayBlocked, host)
		}
	}
	return u, nil
}

func newSafeRelayHTTPClient(opts RelayClientOptions) (*http.Client, *http.Transport) {
	tr := fastfetch.NewSafeTransport(opts.AllowInsecureRelay, 4)
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return fmt.Errorf("%w: HTTP redirects are disallowed on WebSocket relay connections", ErrRelayBlocked)
		},
	}
	return client, tr
}

// relayDialClientFn creates the SSRF-safe HTTP client used by WebSocket relay operations;
// overrideable in package-local tests to inject in-memory transports.
var relayDialClientFn = func(opts RelayClientOptions) (*http.Client, func()) {
	client, tr := newSafeRelayHTTPClient(opts)
	return client, tr.CloseIdleConnections
}

// RelayPublisher maintains a single persistent SSRF-safe WebSocket connection to a Nostr relay,
// reusing it across multiple Publish calls to avoid per-event WebSocket handshakes and relay
// connection burst limits (HTTP 429/503). Close() immediately cancels any in-flight Publish()
// dial/write/read without blocking on Publish's serialization mutex.
type RelayPublisher struct {
	opMu       sync.Mutex // serializes Publish calls; never acquired by Close()
	stateMu    sync.Mutex // short critical sections protecting closed, conn, httpClient, cleanup
	relayURL   string
	opts       RelayClientOptions
	baseCtx    context.Context
	baseCancel context.CancelFunc
	httpClient *http.Client
	cleanup    func()
	conn       *websocket.Conn
	closed     bool
}

// NewRelayPublisher validates relayURL against SSRF safety policy and returns a reusable
// 1-WebSocket-per-relay publisher. The connection is dialed lazily on the first Publish call
// and reused across subsequent Publish calls until Close is invoked.
func NewRelayPublisher(relayURL string, opts RelayClientOptions) (*RelayPublisher, error) {
	opts = normalizeRelayOptions(opts)
	cleanURL := strings.TrimSpace(relayURL)
	if _, err := ValidateRelayURL(cleanURL, opts.AllowInsecureRelay); err != nil {
		return nil, err
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &RelayPublisher{
		relayURL:   cleanURL,
		opts:       opts,
		baseCtx:    baseCtx,
		baseCancel: baseCancel,
	}, nil
}

// Publish sends ["EVENT", ev] over the persistent WebSocket connection and awaits the
// matching ["OK", ev.ID, accepted, message] frame (skipping unrelated NOTICE and non-matching
// OK frames). On a write/read failure on an existing socket, it closes the broken socket,
// reconnects cleanly ONCE, and retries the event.
func (p *RelayPublisher) Publish(ctx context.Context, ev *NostrEvent) (*PublishResult, error) {
	if p == nil {
		return nil, errors.New("syndicate: nil RelayPublisher")
	}
	if err := VerifyEvent(ev); err != nil {
		return nil, fmt.Errorf("syndicate: refusing to publish invalid event: %w", err)
	}
	rawEv, err := marshalJSONNoEscape(ev)
	if err != nil {
		return nil, err
	}
	if p.opts.MaxFrameBytes > MaxEventWireMargin && int64(len(rawEv))+MaxEventWireMargin > p.opts.MaxFrameBytes {
		return nil, fmt.Errorf("syndicate: outbound EVENT size %d (+%dB wire frame margin) exceeds MaxFrameBytes %d",
			len(rawEv), MaxEventWireMargin, p.opts.MaxFrameBytes)
	}
	frame := make([]byte, 0, len(rawEv)+10)
	frame = append(frame, `["EVENT",`...)
	frame = append(frame, rawEv...)
	frame = append(frame, ']')
	if int64(len(frame)) > p.opts.MaxFrameBytes {
		return nil, fmt.Errorf("syndicate: outbound EVENT frame %d bytes exceeds MaxFrameBytes %d", len(frame), p.opts.MaxFrameBytes)
	}

	p.opMu.Lock()
	defer p.opMu.Unlock()

	p.stateMu.Lock()
	if p.closed {
		p.stateMu.Unlock()
		return nil, errors.New("syndicate: relay publisher is closed")
	}
	if p.baseCtx == nil {
		p.baseCtx, p.baseCancel = context.WithCancel(context.Background())
	}
	baseCtx := p.baseCtx
	wasReused := p.conn != nil
	p.stateMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	pubCtx, pubCancel := context.WithCancel(ctx)
	stopWatch := context.AfterFunc(baseCtx, pubCancel)
	defer func() {
		stopWatch()
		pubCancel()
	}()

	opCtx, cancel := context.WithTimeout(pubCtx, p.opts.Timeout)
	res, ioErr, err := p.publishOnce(opCtx, ev.ID, frame)
	cancel()
	if err == nil || !ioErr || !wasReused || pubCtx.Err() != nil {
		return res, err
	}

	// Write/read failed on an existing persistent socket (already dropped by publishOnce).
	// Reconnect cleanly ONCE and retry the event with a fresh bounded timeout.
	retryCtx, retryCancel := context.WithTimeout(pubCtx, p.opts.Timeout)
	defer retryCancel()
	res, _, err = p.publishOnce(retryCtx, ev.ID, frame)
	return res, err
}

func (p *RelayPublisher) ensureConn(ctx context.Context) (*websocket.Conn, error) {
	p.stateMu.Lock()
	if p.closed {
		p.stateMu.Unlock()
		return nil, errors.New("syndicate: relay publisher is closed")
	}
	if p.conn != nil {
		conn := p.conn
		p.stateMu.Unlock()
		return conn, nil
	}
	if p.httpClient == nil {
		p.httpClient, p.cleanup = relayDialClientFn(p.opts)
	}
	httpClient := p.httpClient
	p.stateMu.Unlock()

	if _, err := ValidateRelayURL(p.relayURL, p.opts.AllowInsecureRelay); err != nil {
		return nil, err
	}
	safeRelay := RedactWebhookURL(p.relayURL)
	conn, _, err := websocket.Dial(ctx, p.relayURL, &websocket.DialOptions{
		HTTPClient: httpClient,
		HTTPHeader: http.Header{
			"User-Agent": []string{"openface-syndicate/0.4 (+https://openface.co)"},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("syndicate: dial relay %s: %w", safeRelay, redactRelayError(p.relayURL, safeRelay, err))
	}
	conn.SetReadLimit(p.opts.MaxFrameBytes)

	p.stateMu.Lock()
	if p.closed {
		p.stateMu.Unlock()
		_ = conn.CloseNow()
		return nil, errors.New("syndicate: relay publisher is closed")
	}
	p.conn = conn
	p.stateMu.Unlock()
	return conn, nil
}

func (p *RelayPublisher) dropConn(conn *websocket.Conn) {
	p.stateMu.Lock()
	if p.conn == conn {
		p.conn = nil
	}
	p.stateMu.Unlock()
	if conn != nil {
		_ = conn.CloseNow()
	}
}

func (p *RelayPublisher) publishOnce(opCtx context.Context, evID string, frame []byte) (*PublishResult, bool, error) {
	safeRelay := RedactWebhookURL(p.relayURL)
	conn, err := p.ensureConn(opCtx)
	if err != nil {
		return nil, false, err
	}
	if err := conn.Write(opCtx, websocket.MessageText, frame); err != nil {
		p.dropConn(conn)
		return nil, true, fmt.Errorf("syndicate: write EVENT to %s: %w", safeRelay, redactRelayError(p.relayURL, safeRelay, err))
	}

	const maxControlFrames = 32
	var lastNotice string
	for i := 0; i < maxControlFrames; i++ {
		msgType, raw, err := conn.Read(opCtx)
		if err != nil {
			p.dropConn(conn)
			return nil, true, fmt.Errorf("syndicate: read relay response from %s: %w", safeRelay, redactRelayError(p.relayURL, safeRelay, err))
		}
		if msgType != websocket.MessageText {
			continue
		}
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err != nil || len(arr) < 2 {
			continue
		}
		var kind string
		if err := json.Unmarshal(arr[0], &kind); err != nil {
			continue
		}
		switch kind {
		case "OK":
			if len(arr) < 3 {
				continue
			}
			var eventID string
			var accepted bool
			var rawMsg string
			if err := json.Unmarshal(arr[1], &eventID); err != nil || eventID != evID {
				continue
			}
			if err := json.Unmarshal(arr[2], &accepted); err != nil {
				continue
			}
			if len(arr) >= 4 {
				_ = json.Unmarshal(arr[3], &rawMsg)
			}
			msg := sanitizeRelayMessage(rawMsg)
			res := &PublishResult{
				Relay:       safeRelay,
				EventID:     eventID,
				Accepted:    accepted,
				Duplicate:   isDuplicateRelayMessage(msg),
				RateLimited: isRateLimitRelayMessage(msg),
				Message:     msg,
			}
			if accepted {
				return res, false, nil
			}
			if res.RateLimited {
				return res, false, fmt.Errorf("%w (%s): %s", ErrRelayRateLimited, safeRelay, msg)
			}
			return res, false, fmt.Errorf("syndicate: relay %s rejected event %s: %s", safeRelay, evID, msg)

		case "NOTICE":
			var rawMsg string
			_ = json.Unmarshal(arr[1], &rawMsg)
			msg := sanitizeRelayMessage(rawMsg)
			if isRateLimitRelayMessage(msg) {
				res := &PublishResult{
					Relay:       safeRelay,
					EventID:     evID,
					Accepted:    false,
					RateLimited: true,
					Message:     msg,
				}
				return res, false, fmt.Errorf("%w (%s): %s", ErrRelayRateLimited, safeRelay, msg)
			}
			lastNotice = msg
		}
	}
	p.dropConn(conn)
	if lastNotice != "" {
		return nil, false, fmt.Errorf("syndicate: relay %s did not return OK for %s within %d frames (last notice: %s)", safeRelay, evID, maxControlFrames, lastNotice)
	}
	return nil, false, fmt.Errorf("syndicate: relay %s did not return OK for %s within %d frames", safeRelay, evID, maxControlFrames)
}

// Close immediately interrupts any in-flight Publish() call, closes the persistent WebSocket
// connection without blocking on Publish's mutex, and releases transport resources.
// Safe to call multiple times or on a nil receiver.
func (p *RelayPublisher) Close() error {
	if p == nil {
		return nil
	}
	p.stateMu.Lock()
	p.closed = true
	cancel := p.baseCancel
	conn := p.conn
	p.conn = nil
	cleanup := p.cleanup
	p.cleanup = nil
	p.httpClient = nil
	p.stateMu.Unlock()

	if cancel != nil {
		cancel()
	}
	var closeErr error
	if conn != nil {
		closeErr = conn.CloseNow()
		if errors.Is(closeErr, net.ErrClosed) {
			closeErr = nil
		}
	}
	if cleanup != nil {
		cleanup()
	}
	return closeErr
}

// PublishEventToRelay dials a Nostr relay with SSRF protections, sends ["EVENT", ev],
// and awaits the relay's ["OK", id, accepted, message] or rate-limit ["NOTICE", message] frame.
// Delegates directly to RelayPublisher so wire-margin, NOTICE-skipping, and SSRF policies stay identical.
// Works keylessly on any pre-signed, verified NostrEvent (zero private keys needed).
func PublishEventToRelay(ctx context.Context, relayURL string, ev *NostrEvent, opts RelayClientOptions) (*PublishResult, error) {
	pub, err := NewRelayPublisher(relayURL, opts)
	if err != nil {
		return nil, err
	}
	defer func() { _ = pub.Close() }()
	return pub.Publish(ctx, ev)
}

// QueryNIP35FromRelays queries one or more Nostr relays for NIP-35 (kind:2003) events tagged
// with "#t": ["openface"] (and optionally restricted to allowedPubKeys and repoType/repoID).
// Enforces SSRF safety, MaxFrameBytes, MaxEvents, EOSE termination, and strict BIP-340
// signature + author verification on EVERY returned event.
func QueryNIP35FromRelays(ctx context.Context, relays []string, allowedPubKeys []string, repoType, repoID string, opts RelayClientOptions) ([]*NostrEvent, error) {
	opts = normalizeRelayOptions(opts)
	if len(relays) == 0 {
		return nil, errors.New("syndicate: at least one relay URL is required")
	}

	allowedSet := make(map[string]bool, len(allowedPubKeys))
	authors := make([]string, 0, len(allowedPubKeys))
	for _, rawKey := range allowedPubKeys {
		if strings.TrimSpace(rawKey) == "" {
			continue
		}
		pkHex, err := ParsePublicKey(rawKey)
		if err != nil {
			return nil, fmt.Errorf("syndicate: invalid allowedPubKey %q: %w", rawKey, err)
		}
		if !allowedSet[pkHex] {
			allowedSet[pkHex] = true
			authors = append(authors, pkHex)
		}
	}

	wantType := strings.ToLower(strings.TrimSpace(repoType))
	wantRepo := strings.Trim(strings.TrimSpace(repoID), "/")

	var (
		mu          sync.Mutex
		dedup       = make(map[string]*NostrEvent)
		successes   int
		firstErr    error
		sem         = make(chan struct{}, 4)
		wg          sync.WaitGroup
	)

	seenRelays := make(map[string]bool, len(relays))
	for _, rawRelay := range relays {
		relay := strings.TrimSpace(rawRelay)
		if relay == "" || seenRelays[relay] {
			continue
		}
		seenRelays[relay] = true

		wg.Add(1)
		go func(rURL string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				mu.Lock()
				if firstErr == nil {
					firstErr = ctx.Err()
				}
				mu.Unlock()
				return
			}

			evs, err := querySingleRelay(ctx, rURL, authors, allowedSet, wantType, wantRepo, opts)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				// Even if the relay errored mid-stream (e.g. oversized frame), do not mark success.
				return
			}
			successes++
			for _, ev := range evs {
				if _, exists := dedup[ev.ID]; !exists {
					dedup[ev.ID] = ev
				}
			}
		}(relay)
	}
	wg.Wait()

	if successes == 0 {
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, errors.New("syndicate: no valid relays queried")
	}

	out := make([]*NostrEvent, 0, len(dedup))
	for _, ev := range dedup {
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > opts.MaxEvents {
		out = out[:opts.MaxEvents]
	}
	return out, nil
}

func querySingleRelay(
	ctx context.Context,
	relayURL string,
	authors []string,
	allowedSet map[string]bool,
	wantType, wantRepo string,
	opts RelayClientOptions,
) ([]*NostrEvent, error) {
	if _, err := ValidateRelayURL(relayURL, opts.AllowInsecureRelay); err != nil {
		return nil, err
	}

	opCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	httpClient, cleanup := relayDialClientFn(opts)
	defer cleanup()

	safeRelay := RedactWebhookURL(relayURL)
	dial := func(dialCtx context.Context) (*websocket.Conn, error) {
		conn, _, err := websocket.Dial(dialCtx, relayURL, &websocket.DialOptions{
			HTTPClient: httpClient,
			HTTPHeader: http.Header{
				"User-Agent": []string{"openface-syndicate/0.4 (+https://openface.co)"},
			},
		})
		if err != nil {
			return nil, fmt.Errorf("syndicate: dial relay %s: %w", safeRelay, redactRelayError(relayURL, safeRelay, err))
		}
		conn.SetReadLimit(opts.MaxFrameBytes)
		return conn, nil
	}

	return queryRelayWithDialer(opCtx, safeRelay, dial, authors, allowedSet, wantType, wantRepo, opts)
}

func queryRelayWithDialer(
	opCtx context.Context,
	relayURL string,
	dial func(context.Context) (*websocket.Conn, error),
	authors []string,
	allowedSet map[string]bool,
	wantType, wantRepo string,
	opts RelayClientOptions,
) ([]*NostrEvent, error) {
	conn, err := dial(opCtx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if conn != nil {
			conn.CloseNow()
		}
	}()

	wantSubset := strings.TrimSpace(opts.Subset)
	targeted := wantRepo != ""

	var topicFilter []string
	if targeted {
		lowerRepo := strings.ToLower(wantRepo)
		if wantType != "" {
			topicFilter = []string{"openface:" + wantType + ":" + lowerRepo}
		} else {
			topicFilter = []string{
				"openface:model:" + lowerRepo,
				"openface:dataset:" + lowerRepo,
			}
		}
	} else {
		topicFilter = []string{"openface"}
	}

	// Cap the first-pass targeted #t REQ to a sub-timeout (half of remaining opCtx deadline,
	// capped at 4s) whenever a legacy #t:["openface"] fallback REQ is eligible, so relays that
	// stall on targeted #t filters cannot consume the entire opCtx budget.
	firstCtx := opCtx
	var firstCancel context.CancelFunc
	if targeted {
		var subTimeout time.Duration
		if dl, ok := opCtx.Deadline(); ok {
			subTimeout = time.Until(dl) / 2
		} else if opts.Timeout > 0 {
			subTimeout = opts.Timeout / 2
		} else {
			subTimeout = DefaultRelayTimeout / 2
		}
		if subTimeout > maxTargetedFallbackTimeout {
			subTimeout = maxTargetedFallbackTimeout
		}
		if subTimeout > 0 {
			firstCtx, firstCancel = context.WithTimeout(opCtx, subTimeout)
		}
	}

	results, closedByRelay, _, err := runRelaySubscription(firstCtx, conn, relayURL, authors, allowedSet, topicFilter, wantType, wantRepo, wantSubset, opts, targeted)
	firstSubExpired := firstCancel != nil && firstCtx.Err() != nil && opCtx.Err() == nil
	if firstCancel != nil {
		firstCancel()
	}
	needRedial := closedByRelay
	if err != nil {
		if targeted && firstSubExpired {
			// Targeted #t REQ timed out before EOSE/CLOSED/NOTICE; redial on a fresh
			// connection (coder/websocket closes conn on read timeout) and execute the
			// legacy #t:["openface"] fallback within the remaining opCtx budget.
			results = nil
			needRedial = true
		} else {
			return nil, err
		}
	}

	// Backward-compatibility fallback: if targeted indexed #t lookup returned 0 matches
	// (e.g. pre-v0.4.3 events published before per-repo #t tags, or a different subset
	// shadowing a legacy subset event, or a relay rejecting/stalling on targeted #t),
	// issue a second REQ against the broad "openface" topic.
	if targeted && len(results) == 0 {
		if needRedial {
			conn.CloseNow()
			conn, err = dial(opCtx)
			if err != nil {
				return nil, err
			}
		}
		var readAny bool
		results, _, readAny, err = runRelaySubscription(opCtx, conn, relayURL, authors, allowedSet, []string{"openface"}, wantType, wantRepo, wantSubset, opts, false)
		if err != nil && !readAny && opCtx.Err() == nil {
			// Some non-persistent relays terminate the WebSocket upon receiving CLOSE for the
			// first subscription; transparently redial once for the fallback REQ.
			conn.CloseNow()
			conn, err = dial(opCtx)
			if err != nil {
				return nil, err
			}
			results, _, _, err = runRelaySubscription(opCtx, conn, relayURL, authors, allowedSet, []string{"openface"}, wantType, wantRepo, wantSubset, opts, false)
		}
		if err != nil {
			return nil, err
		}
	}

	_ = conn.Close(websocket.StatusNormalClosure, "")
	return results, nil
}

func runRelaySubscription(
	opCtx context.Context,
	conn *websocket.Conn,
	relayURL string,
	authors []string,
	allowedSet map[string]bool,
	topicFilter []string,
	wantType, wantRepo, wantSubset string,
	opts RelayClientOptions,
	earlyExitOnNotice bool,
) (results []*NostrEvent, closedByRelay bool, readAnyFrame bool, err error) {
	subID := randomSubID()
	filter := map[string]any{
		"kinds": []int{KindTorrent},
		"#t":    topicFilter,
		"limit": opts.MaxEvents,
	}
	if len(authors) > 0 {
		filter["authors"] = authors
	}

	safeRelay := RedactWebhookURL(relayURL)
	reqFrame, err := marshalJSONNoEscape([]any{"REQ", subID, filter})
	if err != nil {
		return nil, false, false, err
	}
	if err := conn.Write(opCtx, websocket.MessageText, reqFrame); err != nil {
		return nil, false, false, fmt.Errorf("syndicate: write REQ to %s: %w", safeRelay, redactRelayError(relayURL, safeRelay, err))
	}

	seenIDs := make(map[string]bool, opts.MaxEvents)
	maxFrames := opts.MaxEvents*4 + 16
	if maxFrames < 32 {
		maxFrames = 32
	}

	for frames := 0; frames < maxFrames; frames++ {
		msgType, raw, err := conn.Read(opCtx)
		if err != nil {
			return nil, false, readAnyFrame, fmt.Errorf("syndicate: read from relay %s: %w", safeRelay, redactRelayError(relayURL, safeRelay, err))
		}
		readAnyFrame = true
		if msgType != websocket.MessageText {
			continue
		}
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err != nil || len(arr) < 2 {
			continue
		}
		var frameType string
		if err := json.Unmarshal(arr[0], &frameType); err != nil {
			continue
		}
		switch frameType {
		case "EVENT":
			if len(arr) < 3 {
				continue
			}
			var gotSub string
			if err := json.Unmarshal(arr[1], &gotSub); err != nil || gotSub != subID {
				continue
			}
			var ev NostrEvent
			if err := json.Unmarshal(arr[2], &ev); err != nil {
				continue
			}
			if ev.Kind != KindTorrent {
				continue
			}
			if len(allowedSet) > 0 && !allowedSet[ev.PubKey] {
				continue
			}
			if err := VerifyEvent(&ev); err != nil {
				continue
			}
			if !eventHasTagValue(&ev, "t", "openface") {
				continue
			}
			if _, err := ExtractBTMHInfoHashV2(&ev); err != nil {
				continue
			}
			if !eventMatchesRepo(&ev, wantType, wantRepo, wantSubset) {
				continue
			}
			if seenIDs[ev.ID] {
				continue
			}
			seenIDs[ev.ID] = true
			evCopy := ev
			results = append(results, &evCopy)
			if len(results) >= opts.MaxEvents {
				sendCloseFrame(opCtx, conn, subID)
				return results, false, readAnyFrame, nil
			}

		case "EOSE":
			var gotSub string
			if err := json.Unmarshal(arr[1], &gotSub); err == nil && gotSub == subID {
				sendCloseFrame(opCtx, conn, subID)
				return results, false, readAnyFrame, nil
			}

		case "CLOSED":
			var gotSub string
			if err := json.Unmarshal(arr[1], &gotSub); err == nil && gotSub == subID {
				return results, true, readAnyFrame, nil
			}

		case "NOTICE":
			if earlyExitOnNotice && len(results) == 0 {
				sendCloseFrame(opCtx, conn, subID)
				return results, false, readAnyFrame, nil
			}
		}
	}

	sendCloseFrame(opCtx, conn, subID)
	return results, false, readAnyFrame, nil
}

func sendCloseFrame(ctx context.Context, conn *websocket.Conn, subID string) {
	if frame, err := marshalJSONNoEscape([]any{"CLOSE", subID}); err == nil {
		_ = conn.Write(ctx, websocket.MessageText, frame)
	}
}

// BroadcastDedupEntry records when a specific archive/relay pair was successfully published.
type BroadcastDedupEntry struct {
	EventID     string    `json:"event_id"`
	PublishedAt time.Time `json:"published_at"`
}

// BroadcastDeduper is a lightweight JSON-persisted deduplication map keyed by
// repo_id + "|" + revision + "|" + infohash_v2 + "|" + relay so restarts never spam relays.
type BroadcastDeduper struct {
	mu            sync.Mutex
	path          string
	entries       map[string]BroadcastDedupEntry
	dirty         bool
	unsynced      bool
	unsyncedMarks int
	lastSync      time.Time
	batchMode     bool
	writeCount    int
	syncCount     int
}

// BroadcastDedupKey returns the canonical deduplication key:
// repo_id + "|" + revision + "|" + infohash_v2 + "|" + relay.
func BroadcastDedupKey(repoID, revision, infoHashV2, relay string) string {
	return strings.TrimSpace(repoID) + "|" +
		strings.TrimSpace(revision) + "|" +
		strings.ToLower(strings.TrimSpace(infoHashV2)) + "|" +
		strings.TrimSpace(relay)
}

// NewBroadcastDeduper loads or initializes a JSON-backed BroadcastDeduper at path.
// If path is empty, the deduper operates purely in memory.
func NewBroadcastDeduper(path string) (*BroadcastDeduper, error) {
	d := &BroadcastDeduper{
		path:     strings.TrimSpace(path),
		entries:  make(map[string]BroadcastDedupEntry),
		lastSync: time.Now(),
	}
	if d.path == "" {
		return d, nil
	}
	raw, err := os.ReadFile(d.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return d, nil
		}
		return nil, fmt.Errorf("syndicate: read broadcast deduper %s: %w", d.path, err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return d, nil
	}
	if err := json.Unmarshal(raw, &d.entries); err != nil {
		return nil, fmt.Errorf("syndicate: decode broadcast deduper %s: %w", d.path, err)
	}
	if d.entries == nil {
		d.entries = make(map[string]BroadcastDedupEntry)
	}
	return d, nil
}

// SetBatchMode toggles deferred disk persistence: when enabled, Mark and MarkKey update
// in-memory state only without touching disk until Flush is called.
func (d *BroadcastDeduper) SetBatchMode(enabled bool) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.batchMode = enabled
	d.mu.Unlock()
}

// Has reports whether (repoID, revision, infoHashV2, relay) has already been published.
func (d *BroadcastDeduper) Has(repoID, revision, infoHashV2, relay string) bool {
	return d.HasKey(BroadcastDedupKey(repoID, revision, infoHashV2, relay))
}

// HasKey reports whether a precomputed dedup key has already been published.
func (d *BroadcastDeduper) HasKey(key string) bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.entries[key]
	return ok
}

// Mark records (repoID, revision, infoHashV2, relay) as published. Disk fsync barriers
// are coalesced (call Flush at batch/sweep end for immediate durability).
func (d *BroadcastDeduper) Mark(repoID, revision, infoHashV2, relay, eventID string) error {
	return d.MarkKey(BroadcastDedupKey(repoID, revision, infoHashV2, relay), eventID)
}

// MarkDeferred records (repoID, revision, infoHashV2, relay) in memory without writing to disk
// until Flush is called.
func (d *BroadcastDeduper) MarkDeferred(repoID, revision, infoHashV2, relay, eventID string) {
	d.MarkKeyDeferred(BroadcastDedupKey(repoID, revision, infoHashV2, relay), eventID)
}

// MarkKeyDeferred records key in memory without touching disk until Flush is called.
func (d *BroadcastDeduper) MarkKeyDeferred(key, eventID string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.recordKeyLocked(key, eventID)
}

// MarkKey records key as published. When batchMode is enabled, disk I/O is deferred until Flush.
// Otherwise the JSON file is updated atomically while coalescing fsync barriers across bursts
// (call Flush at sweep/batch boundaries for guaranteed fsync durability).
func (d *BroadcastDeduper) MarkKey(key, eventID string) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	d.recordKeyLocked(key, eventID)
	if d.path == "" || d.batchMode {
		return nil
	}
	doSync := d.unsyncedMarks >= dedupSyncEvery || (!d.lastSync.IsZero() && time.Since(d.lastSync) >= dedupSyncInterval)
	return d.saveLocked(doSync)
}

// Flush atomically persists any dirty or unsynced deduplication entries to disk with fsync.
func (d *BroadcastDeduper) Flush() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.path == "" || (!d.dirty && !d.unsynced) {
		return nil
	}
	return d.saveLocked(true)
}

func (d *BroadcastDeduper) recordKeyLocked(key, eventID string) {
	const maxDedupEntries = 100000
	if len(d.entries) >= maxDedupEntries {
		if _, exists := d.entries[key]; !exists {
			// Evict oldest 10% deterministically.
			type kv struct {
				k string
				t time.Time
			}
			all := make([]kv, 0, len(d.entries))
			for k, v := range d.entries {
				all = append(all, kv{k: k, t: v.PublishedAt})
			}
			sort.Slice(all, func(i, j int) bool {
				if !all[i].t.Equal(all[j].t) {
					return all[i].t.Before(all[j].t)
				}
				return all[i].k < all[j].k
			})
			evict := len(all) / 10
			if evict < 1 {
				evict = 1
			}
			for i := 0; i < evict; i++ {
				delete(d.entries, all[i].k)
			}
		}
	}

	d.entries[key] = BroadcastDedupEntry{
		EventID:     eventID,
		PublishedAt: time.Now().UTC(),
	}
	d.dirty = true
	d.unsynced = true
	d.unsyncedMarks++
}

// Len returns the number of recorded deduplication keys.
func (d *BroadcastDeduper) Len() int {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.entries)
}

func (d *BroadcastDeduper) saveLocked(doSync bool) error {
	dir := filepath.Dir(d.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("syndicate: mkdir for deduper: %w", err)
	}
	raw, err := json.Marshal(d.entries)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".nostr-dedup-*.tmp")
	if err != nil {
		return fmt.Errorf("syndicate: create temp deduper file: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if doSync {
		if err := tmp.Sync(); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
			return err
		}
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, d.path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	d.writeCount++
	d.dirty = false
	if doSync {
		d.syncCount++
		d.unsynced = false
		d.unsyncedMarks = 0
		d.lastSync = time.Now()
	}
	return nil
}

// --- Internal helpers ---

func appendNIP01JSONString(dst []byte, s string) []byte {
	const hexDigits = "0123456789abcdef"
	dst = append(dst, '"')
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			switch b {
			case '"':
				dst = append(dst, '\\', '"')
			case '\\':
				dst = append(dst, '\\', '\\')
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				if b < 0x20 {
					dst = append(dst, '\\', 'u', '0', '0', hexDigits[b>>4], hexDigits[b&0x0f])
				} else {
					dst = append(dst, b)
				}
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			dst = append(dst, '\xef', '\xbf', '\xbd')
			i++
			continue
		}
		dst = append(dst, s[i:i+size]...)
		i += size
	}
	dst = append(dst, '"')
	return dst
}

func marshalJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func isValidNIP35Segment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "..") {
		return false
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func isValidNIP35RepoID(repoID string) bool {
	if strings.ContainsAny(repoID, "\r\n\x00") {
		return false
	}
	if repoID == "" || strings.HasPrefix(repoID, "/") || strings.HasSuffix(repoID, "/") {
		return false
	}
	parts := strings.Split(repoID, "/")
	if len(parts) != 1 && len(parts) != 2 {
		return false
	}
	for _, seg := range parts {
		if !isValidNIP35Segment(seg) {
			return false
		}
	}
	return true
}

func isValidNIP35Subset(subset string) bool {
	if subset == "" {
		return true
	}
	if strings.ContainsAny(subset, "\r\n\x00") {
		return false
	}
	return isValidNIP35Segment(subset)
}

func isLowerHex(s string, wantLen int) bool {
	if len(s) != wantLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func hasASCIIControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func isPublicHost(host string) bool {
	h := strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		inner := strings.TrimRight(strings.TrimSpace(h[1:len(h)-1]), ".")
		if !strings.Contains(inner, ":") {
			return false
		}
		h = inner
	}
	if h == "" || strings.HasPrefix(h, ".") || strings.Contains(h, "..") || strings.Contains(h, "%") ||
		h == "onion" || strings.HasSuffix(h, ".onion") ||
		h == "localhost" || strings.HasSuffix(h, ".localhost") ||
		h == "local" || strings.HasSuffix(h, ".local") ||
		h == "internal" || strings.HasSuffix(h, ".internal") ||
		h == "home.arpa" || strings.HasSuffix(h, ".home.arpa") {
		return false
	}
	if strings.Contains(h, ":") {
		if _, err := netip.ParseAddr(h); err != nil {
			return false
		}
	}
	if fastfetch.IsNonCanonicalIPv4Literal(h) {
		return false
	}
	if ip := fastfetch.ParseHostIP(h); ip != nil {
		return !fastfetch.IsBlockedIP(ip, false)
	}
	return true
}

func isSafePublicTrackerURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || hasASCIIControl(trimmed) {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "udp", "https":
	default:
		return false
	}
	h := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if h == "onion" || strings.HasSuffix(h, ".onion") {
		return false
	}
	return isPublicHost(h)
}

func isSafePublicWebSeedURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || hasASCIIControl(trimmed) {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	h := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if h == "" || h == "onion" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		if strings.HasSuffix(h, ".onion") {
			return len(h) > len(".onion") && isSafeDomainName(h)
		}
		return isPublicHost(h)
	case "http":
		// Allow valid Tor .onion mirrors over HTTP; refuse bare "onion"/".onion", clearnet HTTP, or private IPs.
		return strings.HasSuffix(h, ".onion") && len(h) > len(".onion") && isSafeDomainName(h)
	default:
		return false
	}
}

func escapeRepoPath(repoID string) string {
	segs := strings.Split(strings.Trim(strings.TrimSpace(repoID), "/"), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

func hasFormatSignal(entry catalog.Entry, format string) bool {
	f := strings.ToLower(format)
	if strings.Contains(strings.ToLower(entry.Manifest.RepoID), f) {
		return true
	}
	for _, t := range entry.Manifest.Tags {
		if strings.EqualFold(strings.TrimSpace(t), f) {
			return true
		}
	}
	ext := "." + f
	for _, fe := range entry.Manifest.Files {
		if strings.HasSuffix(strings.ToLower(fe.Path), ext) {
			return true
		}
	}
	return false
}

func selectNIP35Files(files []manifest.FileEntry, limit int) []manifest.FileEntry {
	if len(files) <= limit {
		out := make([]manifest.FileEntry, len(files))
		copy(out, files)
		return out
	}
	ranked := make([]manifest.FileEntry, len(files))
	copy(ranked, files)
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].SizeBytes != ranked[j].SizeBytes {
			return ranked[i].SizeBytes > ranked[j].SizeBytes
		}
		return ranked[i].Path < ranked[j].Path
	})
	ranked = ranked[:limit]
	sort.Slice(ranked, func(i, j int) bool {
		return ranked[i].Path < ranked[j].Path
	})
	return ranked
}

func buildNIP35Content(entry catalog.Entry, repoType string) string {
	m := entry.Manifest
	var parts []string
	if s := strings.TrimSpace(m.Summary); s != "" {
		parts = append(parts, s)
	}
	meta := fmt.Sprintf("OpenFace verified %s archive: %s", repoType, strings.Trim(strings.TrimSpace(m.RepoID), "/"))
	if m.Subset != "" {
		meta += " [" + m.Subset + "]"
	}
	if m.Revision != "" {
		rev := m.Revision
		if len(rev) > 12 {
			rev = rev[:12]
		}
		meta += "@" + rev
	}
	if lic := strings.TrimSpace(m.License); lic != "" {
		meta += " | License: " + lic
	}
	sec := manifest.EffectiveSecurity(m)
	if sec.Status != "" {
		meta += " | Security: " + sec.Status
	}
	if catalog.IsRescuedUpstream(entry.UpstreamStatus) {
		meta += " | Upstream: RESCUED (" + entry.UpstreamStatus + ")"
	}
	parts = append(parts, meta)
	return strings.Join(parts, "\n")
}

func eventHasTagValue(ev *NostrEvent, name, val string) bool {
	for _, tag := range ev.Tags {
		if len(tag) >= 2 && tag[0] == name && strings.EqualFold(strings.TrimSpace(tag[1]), val) {
			return true
		}
	}
	return false
}

func eventMatchesRepo(ev *NostrEvent, wantType, wantRepo, wantSubset string) bool {
	if wantType == "" && wantRepo == "" && wantSubset == "" {
		return true
	}
	for _, tag := range ev.Tags {
		if len(tag) >= 3 && tag[0] == "openface_repo" {
			gotType := strings.ToLower(strings.TrimSpace(tag[1]))
			gotRepo := strings.Trim(strings.TrimSpace(tag[2]), "/")
			if wantType != "" && gotType != wantType {
				return false
			}
			if wantRepo != "" && !strings.EqualFold(gotRepo, wantRepo) {
				return false
			}
			evSub := ""
			if len(tag) >= 4 {
				evSub = strings.TrimSpace(tag[3])
			}
			if wantSubset != "" {
				if !strings.EqualFold(evSub, wantSubset) {
					return false
				}
			} else if wantRepo != "" && evSub != "" {
				return false
			}
			return true
		}
	}
	for _, tag := range ev.Tags {
		if len(tag) >= 2 && tag[0] == "d" {
			parts := strings.SplitN(tag[1], ":", 4)
			if len(parts) >= 2 {
				gotType := strings.ToLower(strings.TrimSpace(parts[0]))
				gotRepo := strings.Trim(strings.TrimSpace(parts[1]), "/")
				if wantType != "" && gotType != wantType {
					return false
				}
				if wantRepo != "" && !strings.EqualFold(gotRepo, wantRepo) {
					return false
				}
				evSub := ""
				if len(parts) >= 4 {
					evSub = strings.TrimSpace(parts[2])
				}
				if wantSubset != "" {
					if len(parts) < 4 || !strings.EqualFold(evSub, wantSubset) {
						return false
					}
				} else if wantRepo != "" && evSub != "" {
					return false
				}
				return true
			}
		}
	}
	return false
}

const maxRelayMessageBytes = 256

func sanitizeRelayMessage(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			if r == '\n' || r == '\r' || r == '\t' {
				if b.Len() < maxRelayMessageBytes {
					b.WriteByte(' ')
				}
			}
			continue
		}
		rLen := utf8.RuneLen(r)
		if rLen < 0 || b.Len()+rLen > maxRelayMessageBytes {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

type redactedRelayErr struct {
	msg   string
	cause error
}

func (e *redactedRelayErr) Error() string { return e.msg }
func (e *redactedRelayErr) Unwrap() error { return e.cause }

func redactRelayError(rawURL, safeURL string, err error) error {
	if err == nil {
		return nil
	}
	err = redactURLError(err)
	if rawURL != "" && safeURL != "" && rawURL != safeURL {
		msg := err.Error()
		if strings.Contains(msg, rawURL) {
			return &redactedRelayErr{
				msg:   strings.ReplaceAll(msg, rawURL, safeURL),
				cause: err,
			}
		}
	}
	return err
}

func isDuplicateRelayMessage(msg string) bool {
	s := strings.ToLower(strings.TrimSpace(msg))
	return strings.HasPrefix(s, "duplicate:") || strings.Contains(s, "already have")
}

func isRateLimitRelayMessage(msg string) bool {
	s := strings.ToLower(strings.TrimSpace(msg))
	return strings.HasPrefix(s, "rate-limited:") ||
		strings.Contains(s, "rate-limit") ||
		strings.Contains(s, "rate limit") ||
		strings.Contains(s, "too many") ||
		strings.Contains(s, "slow down")
}

func randomSubID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "of-" + hex.EncodeToString(b[:])
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// --- Pure-Go BIP-173 Bech32 (for NIP-19 nsec1.../npub1...) ---

const bech32Charset = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"

var bech32Rev = func() [128]int8 {
	var m [128]int8
	for i := range m {
		m[i] = -1
	}
	for i := 0; i < len(bech32Charset); i++ {
		m[bech32Charset[i]] = int8(i)
	}
	return m
}()

func bech32Polymod(values []byte) uint32 {
	gen := [5]uint32{0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3}
	chk := uint32(1)
	for _, v := range values {
		b := chk >> 25
		chk = ((chk & 0x1ffffff) << 5) ^ uint32(v)
		for i := 0; i < 5; i++ {
			if (b>>uint(i))&1 == 1 {
				chk ^= gen[i]
			}
		}
	}
	return chk
}

func bech32HRPExpand(hrp string) []byte {
	ret := make([]byte, 0, len(hrp)*2+1)
	for i := 0; i < len(hrp); i++ {
		ret = append(ret, hrp[i]>>5)
	}
	ret = append(ret, 0)
	for i := 0; i < len(hrp); i++ {
		ret = append(ret, hrp[i]&31)
	}
	return ret
}

func bech32VerifyChecksum(hrp string, data []byte) bool {
	values := append(bech32HRPExpand(hrp), data...)
	return bech32Polymod(values) == 1
}

func bech32CreateChecksum(hrp string, data []byte) []byte {
	values := append(bech32HRPExpand(hrp), data...)
	values = append(values, 0, 0, 0, 0, 0, 0)
	pmod := bech32Polymod(values) ^ 1
	ret := make([]byte, 6)
	for p := 0; p < 6; p++ {
		ret[p] = byte((pmod >> uint(5*(5-p))) & 31)
	}
	return ret
}

func convertBits(data []byte, fromBits, toBits uint, pad bool) ([]byte, error) {
	var acc uint32
	var bits uint
	maxv := uint32((1 << toBits) - 1)
	out := make([]byte, 0, (len(data)*int(fromBits)+int(toBits)-1)/int(toBits))
	for _, v := range data {
		if uint32(v)>>fromBits != 0 {
			return nil, errors.New("bech32: invalid data group value")
		}
		acc = (acc << fromBits) | uint32(v)
		bits += fromBits
		for bits >= toBits {
			bits -= toBits
			out = append(out, byte((acc>>bits)&maxv))
		}
	}
	if pad {
		if bits > 0 {
			out = append(out, byte((acc<<(toBits-bits))&maxv))
		}
	} else if bits >= fromBits || ((acc<<(toBits-bits))&maxv) != 0 {
		return nil, errors.New("bech32: non-zero or excessive padding bits")
	}
	return out, nil
}

func bech32Encode(hrp string, data8 []byte) (string, error) {
	if len(hrp) == 0 {
		return "", errors.New("bech32: empty HRP")
	}
	for i := 0; i < len(hrp); i++ {
		if hrp[i] < 33 || hrp[i] > 126 || (hrp[i] >= 'A' && hrp[i] <= 'Z') {
			return "", fmt.Errorf("bech32: invalid HRP %q", hrp)
		}
	}
	data5, err := convertBits(data8, 8, 5, true)
	if err != nil {
		return "", err
	}
	combined := append(data5, bech32CreateChecksum(hrp, data5)...)
	var b strings.Builder
	b.Grow(len(hrp) + 1 + len(combined))
	b.WriteString(hrp)
	b.WriteByte('1')
	for _, c := range combined {
		b.WriteByte(bech32Charset[c])
	}
	return b.String(), nil
}

func bech32Decode(str string) (string, []byte, error) {
	if len(str) < 8 || len(str) > 1024 {
		return "", nil, errors.New("bech32: invalid string length")
	}
	hasLower := false
	hasUpper := false
	for i := 0; i < len(str); i++ {
		c := str[i]
		if c < 33 || c > 126 {
			return "", nil, errors.New("bech32: invalid ASCII character")
		}
		if c >= 'a' && c <= 'z' {
			hasLower = true
		} else if c >= 'A' && c <= 'Z' {
			hasUpper = true
		}
	}
	if hasLower && hasUpper {
		return "", nil, errors.New("bech32: mixed case string rejected")
	}
	lower := strings.ToLower(str)
	pos := strings.LastIndexByte(lower, '1')
	if pos < 1 || pos+7 > len(lower) {
		return "", nil, errors.New("bech32: invalid separator position")
	}
	hrp := lower[:pos]
	dataPart := lower[pos+1:]
	data5 := make([]byte, len(dataPart))
	for i := 0; i < len(dataPart); i++ {
		c := dataPart[i]
		if c >= 128 || bech32Rev[c] < 0 {
			return "", nil, errors.New("bech32: invalid character in data part")
		}
		data5[i] = byte(bech32Rev[c])
	}
	if !bech32VerifyChecksum(hrp, data5) {
		return "", nil, errors.New("bech32: checksum verification failed")
	}
	data8, err := convertBits(data5[:len(data5)-6], 5, 8, false)
	if err != nil {
		return "", nil, err
	}
	return hrp, data8, nil
}
