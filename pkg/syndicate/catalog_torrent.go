package syndicate

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/anacrolix/dht/v2/bep44"
	"github.com/anacrolix/torrent/bencode"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

const (
	// CatalogDHTSalt is the canonical BEP-44 mutable DHT salt for the latest
	// BitTorrent-distributed OpenFace catalog snapshot.
	CatalogDHTSalt = "openface:catalog:latest"

	// CatalogTorrentName is the canonical Hybrid BEP-52 torrent root name.
	CatalogTorrentName = "openface-catalog-snapshot"

	// CatalogSnapshotFilename is the single file packed inside the catalog torrent.
	CatalogSnapshotFilename = "catalog.jsonl.gz"

	// CatalogDHTPayloadVersion is the bencoded schema version for CatalogDHTPayload.
	CatalogDHTPayloadVersion int64 = 1

	// MaxCatalogCompressedBytes caps inbound compressed catalog snapshots (128 MiB).
	MaxCatalogCompressedBytes int64 = 128 * 1024 * 1024

	// MaxCatalogUncompressedBytes caps decompressed catalog JSONL payloads (512 MiB)
	// to defeat gzip zip-bomb memory exhaustion attacks while giving large headroom
	// above live multi-thousand-archive catalogs.
	MaxCatalogUncompressedBytes int64 = 512 * 1024 * 1024

	// MaxCatalogLineBytes caps a single decompressed JSONL line (32 MiB) so an attacker
	// cannot force unbounded per-line buffering before JSON parsing while accommodating
	// large multi-ten-thousand-file dataset manifests and append-only revision histories.
	MaxCatalogLineBytes int = 32 * 1024 * 1024

	// MaxCatalogEntries caps total non-empty JSONL entries processed per snapshot
	// to defeat tiny-line CPU/memory amplification DoS.
	MaxCatalogEntries int = 100_000
)

var (
	// ErrCatalogSizeLimitExceeded is returned when a compressed or decompressed catalog
	// snapshot exceeds its hard safety bound.
	ErrCatalogSizeLimitExceeded = errors.New("syndicate: catalog snapshot exceeds maximum allowed byte limit")

	// ErrOutboundDisabled is returned when clearnet outbound syndication is attempted
	// while DisableOutbound / OnionDisabled is enabled.
	ErrOutboundDisabled = errors.New("syndicate: outbound clearnet syndication is disabled")
)

// CatalogSnapshotBundle holds a deterministic gzipped catalog snapshot, its Hybrid
// BEP-52 .torrent, infohashes, magnet URI, and optional pre-signed BEP-44 DHT pointer.
type CatalogSnapshotBundle struct {
	CatalogGZ    []byte          `json:"-"`
	TorrentBytes []byte          `json:"-"`
	InfoHashV1   string          `json:"infohash_v1"`
	InfoHashV2   string          `json:"infohash_v2"`
	MagnetURI    string          `json:"magnet_uri"`
	DHTRecord    *dhtkeep.Record `json:"dht_record,omitempty"`
	EntryCount   int             `json:"entry_count"`
	GeneratedAt  time.Time       `json:"generated_at"`
}

// CatalogDHTPayload is the compact bencoded pointer stored inside the BEP-44 mutable
// DHT item at salt CatalogDHTSalt ("openface:catalog:latest"). Field keys overlap with
// dhtkeep.Payload (v, i2, i1, r, sz, ts) so pre-signed envelopes can also be republished
// keylessly via dhtkeep.Record.ToBEP44Put / dhtkeep.PutRecord.
type CatalogDHTPayload struct {
	Version     int64  `bencode:"v" json:"v"`
	InfoHashV2  string `bencode:"i2" json:"infohash_v2"`
	InfoHashV1  string `bencode:"i1,omitempty" json:"infohash_v1,omitempty"`
	Revision    string `bencode:"r" json:"revision"`
	EntryCount  int64  `bencode:"n" json:"entry_count"`
	SizeBytes   int64  `bencode:"sz" json:"size_bytes"`
	GeneratedAt int64  `bencode:"ts" json:"generated_at"`
}

// BuildCatalogTorrentBundle builds a deterministic gzipped catalog.jsonl.gz of verified
// entries, packs it into a Hybrid BEP-52 .torrent via pkg/torrentpack, and (when privKey
// is non-nil) signs a BEP-44 mutable DHT record at CatalogDHTSalt.
func BuildCatalogTorrentBundle(entries []catalog.Entry, baseURL string, privKey ed25519.PrivateKey, seq int64, now time.Time) (*CatalogSnapshotBundle, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	verified := filterAndSortVerifiedEntries(entries)
	if len(verified) == 0 {
		return nil, errors.New("syndicate: no verified catalog entries to bundle")
	}

	var jsonlBuf bytes.Buffer
	for _, e := range verified {
		line, err := marshalJSONNoEscape(canonicalSnapshotEntry(e))
		if err != nil {
			return nil, fmt.Errorf("syndicate: encode catalog entry %s: %w", e.Manifest.RepoID, err)
		}
		jsonlBuf.Write(line)
		jsonlBuf.WriteByte('\n')
		if int64(jsonlBuf.Len()) > MaxCatalogUncompressedBytes {
			return nil, fmt.Errorf("%w: uncompressed catalog exceeds %d bytes", ErrCatalogSizeLimitExceeded, MaxCatalogUncompressedBytes)
		}
	}

	var gzBuf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&gzBuf, gzip.BestCompression)
	if err != nil {
		return nil, fmt.Errorf("syndicate: init gzip writer: %w", err)
	}
	gw.Name = CatalogSnapshotFilename
	gw.ModTime = time.Unix(0, 0).UTC()
	gw.OS = 255 // deterministic across platforms
	if _, err := gw.Write(jsonlBuf.Bytes()); err != nil {
		_ = gw.Close()
		return nil, fmt.Errorf("syndicate: gzip catalog jsonl: %w", err)
	}
	if err := gw.Close(); err != nil {
		return nil, fmt.Errorf("syndicate: finalize gzip catalog jsonl: %w", err)
	}
	gzBytes := gzBuf.Bytes()
	if int64(len(gzBytes)) > MaxCatalogCompressedBytes {
		return nil, fmt.Errorf("%w: compressed catalog %d exceeds %d bytes", ErrCatalogSizeLimitExceeded, len(gzBytes), MaxCatalogCompressedBytes)
	}

	var webSeeds []string
	if cleanBase := strings.TrimRight(strings.TrimSpace(baseURL), "/"); cleanBase != "" {
		candidate := cleanBase + "/api/v1/snapshot/"
		if isSafePublicWebSeedURL(candidate) {
			webSeeds = append(webSeeds, candidate)
		}
	}

	packRes, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: CatalogSnapshotFilename,
			Size:    int64(len(gzBytes)),
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(gzBytes)), nil
			},
		},
	}, torrentpack.PackOptions{
		Name:      CatalogTorrentName,
		Trackers:  torrentpack.DefaultTrackers,
		WebSeeds:  webSeeds,
		Comment:   fmt.Sprintf("OpenFace catalog snapshot (%d verified entries)", len(verified)),
		CreatedAt: now,
	})
	if err != nil {
		return nil, fmt.Errorf("syndicate: pack catalog torrent: %w", err)
	}

	var dhtRec *dhtkeep.Record
	if privKey != nil {
		dhtRec, err = SignCatalogDHTRecord(packRes.InfoHashV1, packRes.InfoHashV2, len(verified), int64(len(gzBytes)), privKey, seq, now)
		if err != nil {
			return nil, err
		}
	}

	return &CatalogSnapshotBundle{
		CatalogGZ:    gzBytes,
		TorrentBytes: packRes.TorrentBytes,
		InfoHashV1:   packRes.InfoHashV1,
		InfoHashV2:   packRes.InfoHashV2,
		MagnetURI:    packRes.MagnetURI,
		DHTRecord:    dhtRec,
		EntryCount:   len(verified),
		GeneratedAt:  now,
	}, nil
}

// SignCatalogDHTRecord signs a pre-signed BEP-44 mutable DHT record at CatalogDHTSalt
// pointing to a catalog snapshot torrent. Mirrors can republish the returned Record
// keylessly with zero private key access.
func SignCatalogDHTRecord(infoHashV1, infoHashV2 string, entryCount int, sizeBytes int64, privKey ed25519.PrivateKey, seq int64, now time.Time) (*dhtkeep.Record, error) {
	if len(privKey) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("syndicate: invalid Ed25519 private key length %d", len(privKey))
	}
	pub := privKey.Public().(ed25519.PublicKey)
	if !manifest.ValidateEd25519PublicKey(pub) {
		return nil, errors.New("syndicate: invalid or small-order Ed25519 public key")
	}
	ih2 := strings.ToLower(strings.TrimSpace(infoHashV2))
	if !isLowerHex(ih2, 64) {
		return nil, fmt.Errorf("syndicate: invalid catalog infohash_v2 %q", infoHashV2)
	}
	ih1 := strings.ToLower(strings.TrimSpace(infoHashV1))
	if ih1 != "" && !isLowerHex(ih1, 40) {
		return nil, fmt.Errorf("syndicate: invalid catalog infohash_v1 %q", infoHashV1)
	}
	if entryCount < 0 {
		return nil, fmt.Errorf("syndicate: negative catalog entry count %d", entryCount)
	}
	if sizeBytes <= 0 {
		return nil, fmt.Errorf("syndicate: catalog size_bytes must be > 0 (got %d)", sizeBytes)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	ts := now.Unix()
	if ts <= 0 {
		ts = 1
	}
	if seq <= 0 {
		seq = ts
	}

	payload := CatalogDHTPayload{
		Version:     CatalogDHTPayloadVersion,
		InfoHashV2:  ih2,
		InfoHashV1:  ih1,
		Revision:    fmt.Sprintf("catalog-%d", ts),
		EntryCount:  int64(entryCount),
		SizeBytes:   sizeBytes,
		GeneratedAt: ts,
	}
	rawV, err := bencode.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("syndicate: bencode catalog dht payload: %w", err)
	}
	if len(rawV) > dhtkeep.MaxValueBytes {
		return nil, fmt.Errorf("syndicate: catalog dht payload %d exceeds BEP-44 limit %d", len(rawV), dhtkeep.MaxValueBytes)
	}

	salt := []byte(CatalogDHTSalt)
	sig := bep44.Sign(privKey, salt, seq, rawV)
	if len(sig) != ed25519.SignatureSize || !manifest.ValidateEd25519PublicKey(sig[:32]) {
		return nil, errors.New("syndicate: generated BEP-44 signature failed canonical R validation")
	}

	return &dhtkeep.Record{
		PublicKeyHex: hex.EncodeToString(pub),
		SaltHex:      hex.EncodeToString(salt),
		Seq:          seq,
		SigHex:       hex.EncodeToString(sig),
		ValueBencHex: hex.EncodeToString(rawV),
	}, nil
}

// VerifyCatalogDHTRecord strictly verifies a BEP-44 mutable DHT catalog pointer:
//   - fails closed if trustedWitnesses has zero valid canonical Ed25519 keys
//   - requires exact Salt == CatalogDHTSalt ("openface:catalog:latest")
//   - enforces canonical Ed25519 pubkey, canonical signature R point, seq skew <= +24h,
//     and BEP-44 Ed25519 signature validity
//   - decodes and validates CatalogDHTPayload fields
func VerifyCatalogDHTRecord(rec *dhtkeep.Record, trustedWitnesses map[string]bool) (*CatalogDHTPayload, string, error) {
	parsedTrusted := manifest.PreparseTrustedKeys(trustedWitnesses)
	if len(parsedTrusted) == 0 {
		return nil, "", errors.New("syndicate: trustedWitnesses must contain at least one canonical Ed25519 witness key")
	}
	if rec == nil {
		return nil, "", errors.New("syndicate: nil catalog dht record")
	}

	pk, ok := manifest.ParseCanonicalEd25519PublicKey(rec.PublicKeyHex)
	if !ok {
		return nil, "", errors.New("syndicate: rejected non-canonical or small-order catalog dht public key")
	}
	pkHex, trusted := parsedTrusted[pk]
	if !trusted {
		return nil, "", errors.New("syndicate: catalog dht public key is not in trusted witness set")
	}

	salt, err := hex.DecodeString(strings.TrimSpace(rec.SaltHex))
	if err != nil || !bytes.Equal(salt, []byte(CatalogDHTSalt)) {
		return nil, "", fmt.Errorf("syndicate: catalog dht salt mismatch (expected %q)", CatalogDHTSalt)
	}
	if rec.Seq <= 0 {
		return nil, "", errors.New("syndicate: catalog dht seq must be > 0")
	}
	if rec.Seq > nostrNow().UTC().Add(maxFutureEventSkew).Unix() {
		return nil, "", errors.New("syndicate: catalog dht seq exceeds maximum allowed future clock skew (+24h)")
	}

	rawV, err := hex.DecodeString(strings.TrimSpace(rec.ValueBencHex))
	if err != nil || len(rawV) == 0 || len(rawV) > dhtkeep.MaxValueBytes {
		return nil, "", errors.New("syndicate: invalid or oversized catalog dht v_hex")
	}
	sig, err := hex.DecodeString(strings.TrimSpace(rec.SigHex))
	if err != nil || len(sig) != ed25519.SignatureSize || !manifest.ValidateEd25519PublicKey(sig[:32]) {
		return nil, "", errors.New("syndicate: invalid or non-canonical catalog dht signature")
	}

	if !bep44.Verify(ed25519.PublicKey(pk[:]), salt, rec.Seq, rawV, sig) {
		return nil, "", errors.New("syndicate: catalog dht Ed25519 BEP-44 signature verification failed")
	}

	var payload CatalogDHTPayload
	if err := bencode.Unmarshal(rawV, &payload); err != nil {
		return nil, "", fmt.Errorf("syndicate: decode catalog dht payload: %w", err)
	}
	if payload.Version != CatalogDHTPayloadVersion {
		return nil, "", fmt.Errorf("syndicate: unsupported catalog dht payload version %d", payload.Version)
	}
	payload.InfoHashV2 = strings.ToLower(strings.TrimSpace(payload.InfoHashV2))
	payload.InfoHashV1 = strings.ToLower(strings.TrimSpace(payload.InfoHashV1))
	payload.Revision = strings.TrimSpace(payload.Revision)
	if !isLowerHex(payload.InfoHashV2, 64) {
		return nil, "", errors.New("syndicate: invalid catalog dht infohash_v2")
	}
	if payload.InfoHashV1 != "" && !isLowerHex(payload.InfoHashV1, 40) {
		return nil, "", errors.New("syndicate: invalid catalog dht infohash_v1")
	}
	if payload.EntryCount < 0 {
		return nil, "", errors.New("syndicate: negative catalog dht entry_count")
	}
	if payload.SizeBytes <= 0 {
		return nil, "", errors.New("syndicate: catalog dht size_bytes must be > 0")
	}
	if payload.GeneratedAt <= 0 {
		return nil, "", errors.New("syndicate: catalog dht generated_at must be > 0")
	}

	label := "key:" + pkHex[:12]
	if pinned, exists := manifest.DefaultTrustedWitnessNames[pkHex]; exists {
		label = pinned
	}
	return &payload, label, nil
}

// VerifyCatalogSnapshotGZ safely streams and decompresses a single-member gzipped
// catalog.jsonl.gz with strict uncompressed (64 MiB), per-line (4 MiB), and entry-count
// (100,000) anti-DoS caps, parses JSONL without bulk-splitting/pre-allocating, and verifies
// EVERY entry's pinned Ed25519 v2 witness signature against trustedWitnesses. Fails closed
// on malformed input, multi-member/trailing gzip bytes, missing trusted keys, size cap
// violations, or zero verified entries.
func VerifyCatalogSnapshotGZ(gzBytes []byte, trustedWitnesses map[string]bool) ([]catalog.Entry, int, error) {
	parsedTrusted := manifest.PreparseTrustedKeys(trustedWitnesses)
	if len(parsedTrusted) == 0 {
		return nil, 0, errors.New("syndicate: trustedWitnesses must contain at least one canonical Ed25519 witness key")
	}
	if len(gzBytes) == 0 {
		return nil, 0, errors.New("syndicate: empty gzipped catalog snapshot")
	}
	if int64(len(gzBytes)) > MaxCatalogCompressedBytes {
		return nil, 0, fmt.Errorf("%w: compressed payload %d exceeds %d bytes", ErrCatalogSizeLimitExceeded, len(gzBytes), MaxCatalogCompressedBytes)
	}

	br := bytes.NewReader(gzBytes)
	gr, err := gzip.NewReader(br)
	if err != nil {
		return nil, 0, fmt.Errorf("syndicate: invalid gzip catalog snapshot: %w", err)
	}
	defer gr.Close()
	gr.Multistream(false)

	lr := io.LimitReader(gr, MaxCatalogUncompressedBytes+1)
	r := bufio.NewReaderSize(lr, 64*1024)

	var verified []catalog.Entry
	rejected := 0
	entriesSeen := 0
	var totalRead int64
	lineNum := 0
	var lineBuf []byte

	for {
		// Fast-path runs of consecutive '\n' bytes in the current buffer without per-line calls or allocations.
		if len(lineBuf) == 0 && r.Buffered() > 0 {
			if peeked, perr := r.Peek(r.Buffered()); perr == nil && len(peeked) > 0 && peeked[0] == '\n' {
				skip := 0
				for skip < len(peeked) && peeked[skip] == '\n' {
					skip++
				}
				_, _ = r.Discard(skip)
				totalRead += int64(skip)
				lineNum += skip
				if totalRead > MaxCatalogUncompressedBytes {
					return nil, rejected, fmt.Errorf("%w: decompressed catalog exceeds %d bytes", ErrCatalogSizeLimitExceeded, MaxCatalogUncompressedBytes)
				}
				continue
			}
		}

		frag, readErr := r.ReadSlice('\n')
		if len(frag) > 0 {
			totalRead += int64(len(frag))
			if totalRead > MaxCatalogUncompressedBytes {
				return nil, rejected, fmt.Errorf("%w: decompressed catalog exceeds %d bytes", ErrCatalogSizeLimitExceeded, MaxCatalogUncompressedBytes)
			}
		}

		if readErr == bufio.ErrBufferFull {
			if len(lineBuf)+len(frag) > MaxCatalogLineBytes {
				return nil, rejected, fmt.Errorf("%w: catalog JSONL line %d exceeds %d byte cap", ErrCatalogSizeLimitExceeded, lineNum+1, MaxCatalogLineBytes)
			}
			lineBuf = append(lineBuf, frag...)
			continue
		}
		if readErr != nil && readErr != io.EOF {
			return nil, rejected, fmt.Errorf("syndicate: decompress catalog snapshot: %w", readErr)
		}

		var line []byte
		if len(lineBuf) > 0 {
			if len(lineBuf)+len(frag) > MaxCatalogLineBytes {
				return nil, rejected, fmt.Errorf("%w: catalog JSONL line %d exceeds %d byte cap", ErrCatalogSizeLimitExceeded, lineNum+1, MaxCatalogLineBytes)
			}
			lineBuf = append(lineBuf, frag...)
			line = lineBuf
		} else {
			line = frag
		}

		if len(line) > 0 {
			lineNum++
			if !(len(line) == 1 && line[0] == '\n') {
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) > 0 {
					entriesSeen++
					if entriesSeen > MaxCatalogEntries {
						return nil, rejected, fmt.Errorf("%w: catalog snapshot exceeds maximum %d entries", ErrCatalogSizeLimitExceeded, MaxCatalogEntries)
					}
					var entry catalog.Entry
					if err := json.Unmarshal(trimmed, &entry); err != nil {
						return nil, rejected, fmt.Errorf("syndicate: malformed catalog JSONL at line %d: %w", lineNum, err)
					}
					if !verifyEntryStrictV2Witness(&entry, trustedWitnesses, parsedTrusted) {
						rejected++
					} else {
						verified = append(verified, entry)
					}
				}
			}
		}
		lineBuf = lineBuf[:0]

		if readErr == io.EOF {
			break
		}
	}

	if err := gr.Close(); err != nil {
		return nil, 0, fmt.Errorf("syndicate: corrupt gzip catalog trailer/checksum: %w", err)
	}
	if br.Len() != 0 {
		return nil, 0, fmt.Errorf("syndicate: catalog snapshot contains %d trailing or multi-member gzip bytes", br.Len())
	}
	if entriesSeen == 0 {
		return nil, 0, errors.New("syndicate: empty decompressed catalog snapshot")
	}
	if len(verified) == 0 {
		return nil, rejected, fmt.Errorf("syndicate: zero catalog entries verified against trusted witnesses (rejected=%d)", rejected)
	}
	return verified, rejected, nil
}

// verifyEntryStrictV2Witness enforces that entry has valid repo/infohash metadata,
// carries zero invalid/tampered attestations (and <= manifest.MaxAttestations),
// passes manifest.VerifyTrustedWitness, carries at least one cryptographically
// valid domain-separated Ed25519 v2 witness signature from parsedTrusted (preventing
// legacy v1 downgrade attacks), and verifies any attached entry.DHTRecord against
// trustedWitnesses (stripping entry.DHTRecord = nil if invalid or mismatched).
func verifyEntryStrictV2Witness(entry *catalog.Entry, trustedWitnesses map[string]bool, parsedTrusted map[[32]byte]string) bool {
	if entry == nil {
		return false
	}
	repoID := strings.Trim(strings.TrimSpace(entry.Manifest.RepoID), "/")
	if repoID == "" {
		return false
	}
	ih2 := strings.ToLower(strings.TrimSpace(entry.Manifest.InfoHashV2))
	if !isLowerHex(ih2, 64) {
		return false
	}
	if len(entry.Manifest.Attestations) > manifest.MaxAttestations || entry.Manifest.HasInvalidAttestation() {
		return false
	}
	if _, ok := entry.Manifest.VerifyTrustedWitness(trustedWitnesses); !ok {
		return false
	}
	if !hasVerifiedTrustedV2Attestation(&entry.Manifest, parsedTrusted) {
		return false
	}
	if entry.DHTRecord != nil {
		payload, _, err := entry.DHTRecord.VerifyForRepo(
			normalizedRepoType(entry.Manifest.RepoType),
			repoID,
			strings.TrimSpace(entry.Manifest.Subset),
			trustedWitnesses,
		)
		ih1 := strings.ToLower(strings.TrimSpace(entry.Manifest.InfoHashV1))
		rev := strings.TrimSpace(entry.Manifest.Revision)
		if err != nil ||
			!strings.EqualFold(payload.InfoHashV2, ih2) ||
			(ih1 != "" && payload.InfoHashV1 != "" && !strings.EqualFold(payload.InfoHashV1, ih1)) ||
			(rev != "" && payload.Revision != "" && payload.Revision != rev) {
			entry.DHTRecord = nil
		}
	}
	return true
}

func hasVerifiedTrustedV2Attestation(m *manifest.Manifest, parsedTrusted map[[32]byte]string) bool {
	if m == nil || len(parsedTrusted) == 0 || len(m.Attestations) == 0 {
		return false
	}
	digest, err := m.CanonicalDigest()
	if err != nil {
		return false
	}
	limit := len(m.Attestations)
	if limit > manifest.MaxAttestations {
		limit = manifest.MaxAttestations
	}
	for _, att := range m.Attestations[:limit] {
		if strings.TrimSpace(att.SignatureV2Hex) == "" {
			continue
		}
		pk, ok := manifest.ParseCanonicalEd25519PublicKey(att.PublicKeyHex)
		if !ok {
			continue
		}
		if _, allowed := parsedTrusted[pk]; !allowed {
			continue
		}
		if manifest.VerifyAttestationWithDigest(att, digest) {
			return true
		}
	}
	return false
}

// --- Shared Wave 2 package-internal helpers ---

func isEntryVerifiedBasic(e catalog.Entry) bool {
	repoID := strings.Trim(strings.TrimSpace(e.Manifest.RepoID), "/")
	if repoID == "" {
		return false
	}
	ih2 := strings.ToLower(strings.TrimSpace(e.Manifest.InfoHashV2))
	if !isLowerHex(ih2, 64) {
		return false
	}
	if !e.HasTorrentBlob && e.Manifest.VerifiedWitnessCount() == 0 {
		return false
	}
	if e.Manifest.HasInvalidAttestation() {
		return false
	}
	return true
}

func normalizedRepoType(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "dataset") {
		return "dataset"
	}
	return "model"
}

// canonicalSnapshotEntry strips volatile live-swarm telemetry (seeder counts, tracker
// scrape counters/timestamps, slice health, upstream canary check/drift fields, and
// updated_at) from a catalog entry before serializing into the signed P2P catalog snapshot.
// Preserving only immutable archival metadata, witness attestations, and permanent status
// markers (rescued deleted/gated or bittorrent_native) prevents live telemetry churn from
// rotating the snapshot InfoHashV2 and forcing seeders to re-download the full torrent (Issue #47).
func canonicalSnapshotEntry(e catalog.Entry) catalog.Entry {
	out := catalog.Entry{
		Manifest:        e.Manifest,
		VerifiedWitness: e.Manifest.VerifiedWitnessCount(),
		VerifiedOrg:     e.VerifiedOrg,
		HasPickleFiles:  e.HasPickleFiles,
		HasPythonCode:   e.HasPythonCode,
		FileCount:       e.FileCount,
		MinQuantBytes:   e.MinQuantBytes,
		BaseModel:       e.BaseModel,
		SubsetCount:     e.SubsetCount,
		HasTorrentBlob:  e.HasTorrentBlob,
		DHTRecord:       e.DHTRecord,
		RevisionCount:   e.RevisionCount,
	}
	if len(e.PythonFiles) > 0 {
		out.PythonFiles = append([]string(nil), e.PythonFiles...)
	}
	if catalog.IsRescuedUpstream(e.UpstreamStatus) || strings.EqualFold(strings.TrimSpace(e.UpstreamStatus), catalog.UpstreamBitTorrentNative) {
		out.UpstreamStatus = strings.ToLower(strings.TrimSpace(e.UpstreamStatus))
	}
	if len(e.Subsets) > 0 {
		out.Subsets = make([]catalog.SubsetSummary, len(e.Subsets))
		for i, sub := range e.Subsets {
			sub.SeederCount = 0
			sub.Health = ""
			out.Subsets[i] = sub
		}
	}
	if len(e.Variants) > 0 {
		out.Variants = make([]catalog.VariantSummary, len(e.Variants))
		for i, v := range e.Variants {
			v.SeederCount = 0
			v.Health = ""
			v.UpstreamAhead = false
			if !catalog.IsRescuedUpstream(v.UpstreamStatus) && !strings.EqualFold(strings.TrimSpace(v.UpstreamStatus), catalog.UpstreamBitTorrentNative) {
				v.UpstreamStatus = ""
			}
			out.Variants[i] = v
		}
	}
	if len(e.Revisions) > 0 {
		out.Revisions = make([]catalog.ArchivedRevision, len(e.Revisions))
		for i, rev := range e.Revisions {
			rev.SeederCount = 0
			out.Revisions[i] = rev
		}
	}
	return out
}

func filterAndSortVerifiedEntries(entries []catalog.Entry) []catalog.Entry {
	out := make([]catalog.Entry, 0, len(entries))
	for _, e := range entries {
		if !isEntryVerifiedBasic(e) {
			continue
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		rtI, rtJ := normalizedRepoType(out[i].Manifest.RepoType), normalizedRepoType(out[j].Manifest.RepoType)
		if rtI != rtJ {
			return rtI < rtJ
		}
		idI, idJ := strings.Trim(strings.TrimSpace(out[i].Manifest.RepoID), "/"), strings.Trim(strings.TrimSpace(out[j].Manifest.RepoID), "/")
		lI, lJ := strings.ToLower(idI), strings.ToLower(idJ)
		if lI != lJ {
			return lI < lJ
		}
		if idI != idJ {
			return idI < idJ
		}
		subI, subJ := strings.TrimSpace(out[i].Manifest.Subset), strings.TrimSpace(out[j].Manifest.Subset)
		if subI != subJ {
			return subI < subJ
		}
		revI, revJ := strings.TrimSpace(out[i].Manifest.Revision), strings.TrimSpace(out[j].Manifest.Revision)
		if revI != revJ {
			return revI < revJ
		}
		return strings.ToLower(out[i].Manifest.InfoHashV2) < strings.ToLower(out[j].Manifest.InfoHashV2)
	})
	return out
}

func normalizeBaseURL(raw string) string {
	clean := strings.TrimRight(strings.TrimSpace(raw), "/")
	if clean == "" {
		return "https://openface.co"
	}
	return clean
}

func isOnionBaseURL(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	candidate := s
	if !strings.Contains(candidate, "://") {
		candidate = "http://" + strings.TrimPrefix(candidate, "//")
	}
	if u, err := url.Parse(candidate); err == nil && u.Hostname() != "" {
		h := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
		return strings.HasSuffix(h, ".onion")
	}
	h := strings.ToLower(s)
	if idx := strings.Index(h, "://"); idx >= 0 {
		h = h[idx+3:]
	}
	h = strings.TrimPrefix(h, "//")
	if idx := strings.IndexAny(h, "/?#"); idx >= 0 {
		h = h[:idx]
	}
	if at := strings.LastIndexByte(h, '@'); at >= 0 {
		h = h[at+1:]
	}
	if idx := strings.IndexByte(h, ':'); idx >= 0 {
		h = h[:idx]
	}
	h = strings.TrimRight(strings.TrimSpace(h), ".")
	return strings.HasSuffix(h, ".onion")
}

func canonicalEntryURL(baseURL string, entry catalog.Entry) string {
	base := normalizeBaseURL(baseURL)
	repoID := strings.Trim(strings.TrimSpace(entry.Manifest.RepoID), "/")
	escaped := escapeRepoPath(repoID)
	section := "models"
	if normalizedRepoType(entry.Manifest.RepoType) == "dataset" {
		section = "datasets"
	}
	out := fmt.Sprintf("%s/%s/%s", base, section, escaped)
	if sub := strings.TrimSpace(entry.Manifest.Subset); sub != "" {
		out += "?subset=" + url.QueryEscape(sub)
	}
	return out
}

func canonicalTorrentURL(baseURL string, entry catalog.Entry) string {
	base := normalizeBaseURL(baseURL)
	repoType := normalizedRepoType(entry.Manifest.RepoType)
	repoID := strings.Trim(strings.TrimSpace(entry.Manifest.RepoID), "/")
	out := fmt.Sprintf("%s/api/v1/repos/%s/%s/torrent", base, repoType, escapeRepoPath(repoID))
	if sub := strings.TrimSpace(entry.Manifest.Subset); sub != "" {
		out += "?subset=" + url.QueryEscape(sub)
	}
	return out
}

func canonicalMagnetURI(entry catalog.Entry) string {
	m := entry.Manifest
	ih2 := strings.ToLower(strings.TrimSpace(m.InfoHashV2))
	ih1 := strings.ToLower(strings.TrimSpace(m.InfoHashV1))
	if !isLowerHex(ih2, 64) {
		return ""
	}
	if ih1 != "" && !isLowerHex(ih1, 40) {
		ih1 = ""
	}

	seenTr := make(map[string]bool, 8)
	safeTrackers := make([]string, 0, 8)
	addTracker := func(tr string) {
		tr = strings.TrimSpace(tr)
		if tr == "" || seenTr[tr] || len(safeTrackers) >= 32 || !isSafePublicTrackerURL(tr) {
			return
		}
		seenTr[tr] = true
		safeTrackers = append(safeTrackers, tr)
	}

	seenWS := make(map[string]bool, 4)
	safeWebSeeds := make([]string, 0, 4)
	addWebSeed := func(ws string) {
		ws = strings.TrimSpace(ws)
		if ws == "" || seenWS[ws] || len(safeWebSeeds) >= 16 || !isSafePublicWebSeedURL(ws) {
			return
		}
		seenWS[ws] = true
		safeWebSeeds = append(safeWebSeeds, ws)
	}

	for _, tr := range m.Trackers {
		addTracker(tr)
	}
	for _, ws := range m.WebSeeds {
		addWebSeed(ws)
	}

	// Preserve only validated tr/ws/as hints from m.MagnetURI while discarding any SSRF,
	// private/metadata, .onion tracker, control-char, or forged xt parameters.
	if raw := strings.TrimSpace(m.MagnetURI); len(raw) <= 16*1024 && !hasASCIIControl(raw) && strings.HasPrefix(strings.ToLower(raw), "magnet:?") {
		if q, err := url.ParseQuery(raw[len("magnet:?"):]); err == nil {
			for _, tr := range q["tr"] {
				addTracker(tr)
			}
			for _, ws := range q["ws"] {
				addWebSeed(ws)
			}
			for _, as := range q["as"] {
				addWebSeed(as)
			}
		}
	}

	if len(safeTrackers) == 0 {
		for _, tr := range torrentpack.DefaultTrackers {
			addTracker(tr)
		}
	}
	canonName := torrentpack.CanonicalSubsetName(m.RepoID, m.Subset, m.Revision)
	return torrentpack.BuildMagnetURI(ih1, ih2, canonName, safeTrackers, safeWebSeeds)
}

func formatHumanBytes(n int64) string {
	if n < 0 {
		return "0 B"
	}
	const (
		kiB = 1024
		miB = 1024 * kiB
		giB = 1024 * miB
		tiB = 1024 * giB
	)
	switch {
	case n >= tiB:
		return fmt.Sprintf("%.2f TiB", float64(n)/float64(tiB))
	case n >= giB:
		return fmt.Sprintf("%.2f GiB", float64(n)/float64(giB))
	case n >= miB:
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(miB))
	case n >= kiB:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(kiB))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func marshalJSONIndentNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("syndicate: mkdir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".openface-tmp-*")
	if err != nil {
		return fmt.Errorf("syndicate: create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("syndicate: write temp file %s: %w", tmpPath, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("syndicate: sync temp file %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("syndicate: close temp file %s: %w", tmpPath, err)
	}
	if err := os.Chmod(tmpPath, perm); err != nil {
		return fmt.Errorf("syndicate: chmod temp file %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("syndicate: rename %s -> %s: %w", tmpPath, path, err)
	}
	cleanup = false
	return nil
}
