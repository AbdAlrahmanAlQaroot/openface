// Package snapshotcache caches and cryptographically verifies OpenFace's
// /api/v1/snapshot/catalog.jsonl locally so offline search, reverse file
// provenance lookup (`openface find`), and universal SHA-256 cross-seeding
// (`openface cross-seed`) operate fast without hammering clearnet gateways.
package snapshotcache

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	sha256simd "github.com/minio/sha256-simd"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
	"github.com/openface-ai/openface/pkg/syndicate"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

const (
	// DefaultMaxAge is how long a verified local catalog snapshot stays fresh before conditional ETag revalidation.
	DefaultMaxAge = 6 * time.Hour
	// MaxSnapshotBytes bounds untrusted HTTP snapshot downloads to prevent memory exhaustion.
	MaxSnapshotBytes = 512 << 20 // 512 MiB
	// MaxSnapshotEntries caps total non-empty JSONL lines per snapshot to defeat tiny-line OOM/CPU amplification.
	MaxSnapshotEntries = 100_000

	verifiedCacheFileName = "catalog.verified.gob"
	verifiedCacheMagic    = "OFV1"
	verifiedCacheVersion  = 1
	maxVerifiedCacheBytes = 512 << 20 // 512 MiB safety bound for local verified sidecar
	maxSnapshotLineBytes  = 32 << 20  // 32 MiB per JSONL line (matches catalog maxSnapshotJSONLLineBytes)
)

// Options controls local catalog snapshot loading, verification, and refresh behavior.
type Options struct {
	APIURL                  string
	CacheDir                string
	MaxAge                  time.Duration
	ForceRefresh            bool
	OfflineOnly             bool
	TrustedWitnessesCSV     string
	AllowUnverified         bool
	Client                  *http.Client
	ExtraMirrors            []string
	DisableZeroDNS          bool
	StaticSnapshotURLs      []string
	DNSLookupOptions        *syndicate.DNSLookupOptions
	DHTSnapshotFn           func(ctx context.Context) ([]byte, string, error)
	NostrSnapshotFn         func(ctx context.Context) ([]byte, string, error)
	TorProxyAddr            string
	AllowCascadeOnCustomAPI bool // Test-only hook to enable Tiers 2-6 on custom/non-official APIURL
}

// Meta records conditional HTTP cache state alongside the local snapshot file.
type Meta struct {
	ETag      string    `json:"etag,omitempty"`
	FetchedAt time.Time `json:"fetched_at"`
	SourceURL string    `json:"source_url,omitempty"`
	DHTSeq    int64     `json:"dht_seq,omitempty"`
}

// LoadInfo describes how the snapshot was obtained and verified.
type LoadInfo struct {
	FromCache       bool
	StaleFallback   bool
	NotModified     bool
	SourceURL       string
	FailoverTier    string
	CachePath       string
	FetchedAt       time.Time
	TotalEntries    int
	VerifiedEntries int
	RejectedEntries int
}

// FileRef points from a verified file size or SHA-256 back to its parent catalog entry.
type FileRef struct {
	Entry *catalog.Entry
	File  manifest.FileEntry
}

// FileIndex enables O(1) exact byte-size pre-filtering and exact SHA-256 reverse lookup
// across every cryptographically verified archive in the catalog.
type FileIndex struct {
	Entries  []catalog.Entry
	BySize   map[int64][]FileRef
	BySHA256 map[string][]FileRef
}

// DefaultCacheDir returns ~/.openface/cache (honoring OPENFACE_HOME).
func DefaultCacheDir() string {
	if env := strings.TrimSpace(os.Getenv("OPENFACE_HOME")); env != "" {
		return filepath.Join(env, "cache")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".openface", "cache")
	}
	return filepath.Join(os.TempDir(), "openface-cache")
}

// Load fetches or reads a cached /api/v1/snapshot/catalog.jsonl, verifies every verified
// entry against pinned/configured Ed25519 witness keys, and returns only valid entries.
func Load(ctx context.Context, opts Options) ([]catalog.Entry, LoadInfo, error) {
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIURL), "/")
	if apiBase == "" {
		apiBase = mirror.PrimaryURL
	}
	cacheDir := strings.TrimSpace(opts.CacheDir)
	if cacheDir == "" {
		cacheDir = DefaultCacheDir()
	}
	maxAge := opts.MaxAge
	if maxAge <= 0 {
		maxAge = DefaultMaxAge
	}
	if strings.TrimSpace(opts.TrustedWitnessesCSV) != "" {
		if _, err := manifest.ParseTrustedWitnessKeysStrict(opts.TrustedWitnessesCSV); err != nil {
			return nil, LoadInfo{}, fmt.Errorf("invalid trusted witnesses: %w", err)
		}
	}
	trustedKeys, enforceWitness := manifest.ResolveTrustedWitnessKeys(apiBase, opts.TrustedWitnessesCSV)
	if opts.AllowUnverified {
		enforceWitness = false
	}

	snapPath := filepath.Join(cacheDir, "catalog-snapshot.jsonl")
	metaPath := filepath.Join(cacheDir, "catalog-snapshot.meta.json")
	verifiedPath := filepath.Join(cacheDir, verifiedCacheFileName)

	var meta Meta
	hasLocal := false
	if rawMeta, err := readRegularFileBounded(metaPath, 64<<10, false); err == nil {
		_ = json.Unmarshal(rawMeta, &meta)
	}
	if fi, err := os.Lstat(snapPath); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 && fi.Size() <= MaxSnapshotBytes {
		hasLocal = true
		if meta.FetchedAt.IsZero() {
			meta.FetchedAt = fi.ModTime().UTC()
		}
	}

	// Fast path: fresh local cache (or explicit offline mode) for the same API origin.
	sameOrigin := meta.SourceURL == "" || strings.EqualFold(strings.TrimRight(meta.SourceURL, "/"), apiBase)
	if hasLocal && sameOrigin && (opts.OfflineOnly || (!opts.ForceRefresh && time.Since(meta.FetchedAt) < maxAge)) {
		raw, err := readRegularFileBounded(snapPath, MaxSnapshotBytes, false)
		if err == nil {
			entries, stats, perr := parseAndVerifyWithCache(verifiedPath, raw, trustedKeys, enforceWitness)
			if perr == nil {
				if zerr := checkZeroVerified(meta.SourceURL, apiBase, stats, enforceWitness); zerr != nil {
					if opts.OfflineOnly {
						return nil, LoadInfo{
							CachePath:       snapPath,
							TotalEntries:    stats.Total,
							RejectedEntries: stats.Rejected,
						}, zerr
					}
					// Fall through to online refresh when cached snapshot fails verification.
				} else {
					return entries, LoadInfo{
						FromCache:       true,
						SourceURL:       meta.SourceURL,
						CachePath:       snapPath,
						FetchedAt:       meta.FetchedAt,
						TotalEntries:    stats.Total,
						VerifiedEntries: stats.Verified,
						RejectedEntries: stats.Rejected,
					}, nil
				}
			} else if opts.OfflineOnly {
				return nil, LoadInfo{CachePath: snapPath}, perr
			}
		} else if opts.OfflineOnly {
			return nil, LoadInfo{CachePath: snapPath}, fmt.Errorf("read cached snapshot: %w", err)
		}
	}

	if opts.OfflineOnly {
		return nil, LoadInfo{CachePath: snapPath}, fmt.Errorf("no cached catalog snapshot found at %s (run online once to populate)", snapPath)
	}

	headers := map[string]string{}
	if hasLocal && sameOrigin && meta.ETag != "" && !opts.ForceRefresh {
		headers["If-None-Match"] = meta.ETag
	}

	var dnsOpts syndicate.DNSLookupOptions
	if opts.DNSLookupOptions != nil {
		dnsOpts = *opts.DNSLookupOptions
	}

	var (
		verifiedRaw     []byte
		verifiedEntries []catalog.Entry
		verifiedStats   ParseStats
		lastRejectStats ParseStats
	)

	cascadeOpts := mirror.SnapshotCascadeOptions{
		PrimaryAPI:         apiBase,
		ExtraMirrors:       opts.ExtraMirrors,
		Headers:            headers,
		Client:             opts.Client,
		MaxBytes:           MaxSnapshotBytes,
		DisableZeroDNS:     opts.DisableZeroDNS,
		ForceCascade:       opts.AllowCascadeOnCustomAPI,
		DNSLookupOptions:   dnsOpts,
		StaticSnapshotURLs: opts.StaticSnapshotURLs,
		DHTSnapshotFn:      opts.DHTSnapshotFn,
		NostrSnapshotFn:    opts.NostrSnapshotFn,
		TorProxyAddr:       opts.TorProxyAddr,
		ValidateBodyFn: func(body []byte, src string) error {
			raw, rerr := readMaybeGzipBounded(bytes.NewReader(body), MaxSnapshotBytes)
			if rerr != nil {
				return fmt.Errorf("read catalog snapshot: %w", rerr)
			}
			// Verify directly without touching catalog.verified.gob on disk until the
			// live response passes full validation so rejected responses never clobber cache.
			entries, stats, perr := ParseAndVerify(raw, trustedKeys, enforceWitness)
			if perr != nil {
				return perr
			}
			if zerr := checkZeroVerified(src, apiBase, stats, enforceWitness); zerr != nil {
				lastRejectStats = stats
				return zerr
			}
			if enforceWitness && stats.Verified == 0 {
				lastRejectStats = stats
				errSrc := strings.TrimSpace(src)
				if errSrc == "" {
					errSrc = apiBase
				}
				return fmt.Errorf("snapshot from %s contained 0 Ed25519 witness-verified entries", errSrc)
			}
			verifiedRaw = raw
			verifiedEntries = entries
			verifiedStats = stats
			return nil
		},
	}

	cascadeRes, err := mirror.FetchSnapshotWithCascade(ctx, cascadeOpts)
	if err != nil {
		var valErr *mirror.CascadeValidationError
		if errors.As(err, &valErr) {
			// Live tier returned oversized/corrupt/untrusted payload and no subsequent tier
			// provided a verified snapshot: fail closed without masking behind stale cache.
			return nil, LoadInfo{
				CachePath:       snapPath,
				TotalEntries:    lastRejectStats.Total,
				RejectedEntries: lastRejectStats.Rejected,
			}, err
		}
		if hasLocal {
			if raw, rerr := readRegularFileBounded(snapPath, MaxSnapshotBytes, false); rerr == nil {
				if entries, stats, perr := parseAndVerifyWithCache(verifiedPath, raw, trustedKeys, enforceWitness); perr == nil {
					if zerr := checkZeroVerified(meta.SourceURL, apiBase, stats, enforceWitness); zerr == nil {
						return entries, LoadInfo{
							FromCache:       true,
							StaleFallback:   true,
							SourceURL:       meta.SourceURL,
							CachePath:       snapPath,
							FetchedAt:       meta.FetchedAt,
							TotalEntries:    stats.Total,
							VerifiedEntries: stats.Verified,
							RejectedEntries: stats.Rejected,
						}, nil
					} else {
						return nil, LoadInfo{
							CachePath:       snapPath,
							TotalEntries:    stats.Total,
							RejectedEntries: stats.Rejected,
						}, zerr
					}
				}
			}
		}
		return nil, LoadInfo{CachePath: snapPath}, fmt.Errorf("fetch catalog snapshot from %s: %w", apiBase, err)
	}

	if cascadeRes.NotModified {
		if !hasLocal {
			return nil, LoadInfo{CachePath: snapPath}, fmt.Errorf("catalog snapshot returned HTTP 304 Not Modified from %s without local cache", cascadeRes.SourceURL)
		}
		meta.FetchedAt = time.Now().UTC().Truncate(time.Second)
		if et := strings.TrimSpace(cascadeRes.ETag); et != "" {
			meta.ETag = et
		}
		_ = writeMetaAtomic(metaPath, meta)
		raw, rerr := readRegularFileBounded(snapPath, MaxSnapshotBytes, false)
		if rerr != nil {
			return nil, LoadInfo{CachePath: snapPath}, fmt.Errorf("read cached snapshot after 304: %w", rerr)
		}
		entries, stats, perr := parseAndVerifyWithCache(verifiedPath, raw, trustedKeys, enforceWitness)
		if perr != nil {
			return nil, LoadInfo{CachePath: snapPath}, perr
		}
		if zerr := checkZeroVerified(cascadeRes.SourceURL, apiBase, stats, enforceWitness); zerr != nil {
			return nil, LoadInfo{
				CachePath:       snapPath,
				TotalEntries:    stats.Total,
				RejectedEntries: stats.Rejected,
			}, zerr
		}
		return entries, LoadInfo{
			FromCache:       true,
			NotModified:     true,
			SourceURL:       cascadeRes.SourceURL,
			FailoverTier:    cascadeRes.Tier,
			CachePath:       snapPath,
			FetchedAt:       meta.FetchedAt,
			TotalEntries:    stats.Total,
			VerifiedEntries: stats.Verified,
			RejectedEntries: stats.Rejected,
		}, nil
	}

	now := time.Now().UTC().Truncate(time.Second)
	if mkErr := os.MkdirAll(cacheDir, 0o700); mkErr == nil {
		_ = writeFileAtomic(snapPath, verifiedRaw, 0o600)
		_ = writeMetaAtomic(metaPath, Meta{
			ETag:      strings.TrimSpace(cascadeRes.ETag),
			FetchedAt: now,
			SourceURL: apiBase,
			DHTSeq:    meta.DHTSeq,
		})
		_ = saveVerifiedIndexCache(verifiedPath, verifiedRaw, trustedKeys, enforceWitness, verifiedEntries, verifiedStats)
	}

	return verifiedEntries, LoadInfo{
		FromCache:       false,
		SourceURL:       cascadeRes.SourceURL,
		FailoverTier:    cascadeRes.Tier,
		CachePath:       snapPath,
		FetchedAt:       now,
		TotalEntries:    verifiedStats.Total,
		VerifiedEntries: verifiedStats.Verified,
		RejectedEntries: verifiedStats.Rejected,
	}, nil
}

// ParseStats reports verification totals during JSONL snapshot decoding.
type ParseStats struct {
	Total    int
	Verified int
	Rejected int
}

func entryRequiresWitness(entry *catalog.Entry) bool {
	return entry.HasTorrentBlob ||
		len(entry.Manifest.Files) > 0 ||
		len(entry.Manifest.WebSeeds) > 0 ||
		strings.TrimSpace(entry.Manifest.MagnetURI) != ""
}

func normalizeRevisionRepoType(rt string) string {
	s := strings.ToLower(strings.TrimSpace(rt))
	if s == "" {
		return "model"
	}
	return s
}

// sanitizeAndVerifyEntryRevisions enforces bounded inspection, exact parent-repo identity binding,
// deduplication, and Ed25519 witness verification on every historical ArchivedRevision attached
// to a catalog entry, preventing unsigned, tampered, or cross-repo revision injection.
func sanitizeAndVerifyEntryRevisions(entry *catalog.Entry, parsedTrusted map[[32]byte]string, enforceWitness bool) {
	if entry == nil || len(entry.Revisions) == 0 {
		if entry != nil {
			entry.Revisions = nil
			entry.RevisionCount = 0
		}
		return
	}
	parentType := normalizeRevisionRepoType(entry.Manifest.RepoType)
	parentRepo := strings.ToLower(strings.Trim(strings.TrimSpace(entry.Manifest.RepoID), "/"))
	parentSubset := strings.ToLower(torrentpack.SanitizeSubsetLabel(entry.Manifest.Subset))
	activeHash := strings.ToLower(strings.TrimSpace(entry.Manifest.InfoHashV2))

	maxInspect := catalog.MaxArchivedRevisions * 2
	inspectLen := len(entry.Revisions)
	if inspectLen > maxInspect {
		inspectLen = maxInspect
	}

	capRetain := inspectLen
	if capRetain > catalog.MaxArchivedRevisions {
		capRetain = catalog.MaxArchivedRevisions
	}
	validRevs := make([]catalog.ArchivedRevision, 0, capRetain)
	seen := make(map[string]bool, inspectLen+1)
	if activeHash != "" {
		seen[activeHash] = true
	}

	for i := 0; i < inspectLen && len(validRevs) < catalog.MaxArchivedRevisions; i++ {
		ar := entry.Revisions[i]
		ih := strings.ToLower(strings.TrimSpace(ar.Manifest.InfoHashV2))
		if ih == "" || seen[ih] {
			continue
		}
		if normalizeRevisionRepoType(ar.Manifest.RepoType) != parentType ||
			strings.ToLower(strings.Trim(strings.TrimSpace(ar.Manifest.RepoID), "/")) != parentRepo ||
			strings.ToLower(torrentpack.SanitizeSubsetLabel(ar.Manifest.Subset)) != parentSubset {
			continue
		}
		if enforceWitness {
			if !ar.HasTorrentBlob {
				continue
			}
			// Call VerifyTrustedWitnessParsed directly so a bogus extra attestation
			// cannot shadow/DoS a valid signature from a trusted witness.
			if _, ok := ar.Manifest.VerifyTrustedWitnessParsed(parsedTrusted); !ok {
				continue
			}
		} else {
			if ar.Manifest.HasInvalidAttestation() {
				continue
			}
		}
		seen[ih] = true
		if ar.SeederCount < 0 {
			ar.SeederCount = 0
		}
		ar.VerifiedWitness = ar.Manifest.VerifiedWitnessCount()
		validRevs = append(validRevs, ar)
	}

	if len(validRevs) == 0 {
		entry.Revisions = nil
		entry.RevisionCount = 0
	} else {
		entry.Revisions = validRevs
		entry.RevisionCount = 1 + len(validRevs)
	}
}

// ParseAndVerify decodes an NDJSON catalog snapshot in parallel across up to min(NumCPU, 8)
// workers and enforces strict Ed25519 witness verification (rejecting invalid, tampered,
// small-order, or untrusted attestations) while preserving exact input order and ParseStats.
func ParseAndVerify(raw []byte, trustedKeys map[string]bool, enforceWitness bool) ([]catalog.Entry, ParseStats, error) {
	lines, err := splitSnapshotLines(raw)
	if err != nil {
		return nil, ParseStats{}, fmt.Errorf("parse snapshot jsonl: %w", err)
	}
	if len(lines) == 0 {
		return nil, ParseStats{}, nil
	}

	var parsedTrusted map[[32]byte]string
	if enforceWitness {
		parsedTrusted = manifest.PreparseTrustedKeys(trustedKeys)
	}

	type lineResult struct {
		entry    *catalog.Entry
		accepted bool
		total    int
		verified int
		rejected int
	}

	results := make([]lineResult, len(lines))
	processLine := func(i int) {
		var entry catalog.Entry
		if err := json.Unmarshal(lines[i], &entry); err != nil {
			results[i] = lineResult{rejected: 1}
			return
		}
		if strings.TrimSpace(entry.Manifest.RepoID) == "" {
			results[i] = lineResult{rejected: 1}
			return
		}
		if enforceWitness && entryRequiresWitness(&entry) {
			// Check VerifyTrustedWitnessParsed directly when enforcing so a bogus extra attestation
			// cannot shadow/DoS a valid signature from a trusted witness (L-1).
			if _, ok := entry.Manifest.VerifyTrustedWitnessParsed(parsedTrusted); !ok {
				results[i] = lineResult{total: 1, rejected: 1}
				return
			}
			sanitizeAndVerifyEntryRevisions(&entry, parsedTrusted, enforceWitness)
			results[i] = lineResult{entry: &entry, accepted: true, total: 1, verified: 1}
			return
		}
		if entry.Manifest.HasInvalidAttestation() {
			results[i] = lineResult{total: 1, rejected: 1}
			return
		}
		sanitizeAndVerifyEntryRevisions(&entry, parsedTrusted, enforceWitness)
		verified := 0
		if entry.HasTorrentBlob {
			verified = 1
		}
		results[i] = lineResult{entry: &entry, accepted: true, total: 1, verified: verified}
	}

	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	if workers < 1 {
		workers = 1
	}
	if workers > len(lines) {
		workers = len(lines)
	}

	if workers == 1 {
		for i := range lines {
			processLine(i)
		}
	} else {
		var next atomic.Int64
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for {
					i := int(next.Add(1) - 1)
					if i >= len(lines) {
						return
					}
					processLine(i)
				}
			}()
		}
		wg.Wait()
	}

	var out []catalog.Entry
	var stats ParseStats
	for i := range results {
		r := &results[i]
		stats.Total += r.total
		stats.Verified += r.verified
		stats.Rejected += r.rejected
		if r.accepted && r.entry != nil {
			out = append(out, *r.entry)
		}
	}
	return out, stats, nil
}

func splitSnapshotLines(raw []byte) ([][]byte, error) {
	var lines [][]byte
	start := 0
	for start < len(raw) {
		nl := bytes.IndexByte(raw[start:], '\n')
		var end int
		if nl < 0 {
			end = len(raw)
		} else {
			end = start + nl
		}
		rawLine := raw[start:end]
		if len(rawLine) > maxSnapshotLineBytes {
			return nil, bufio.ErrTooLong
		}
		trimmed := bytes.TrimSpace(rawLine)
		if len(trimmed) > 0 {
			if len(lines) >= MaxSnapshotEntries {
				return nil, fmt.Errorf("snapshot exceeds maximum %d entries", MaxSnapshotEntries)
			}
			lines = append(lines, trimmed)
		}
		if nl < 0 {
			break
		}
		start = end + 1
	}
	return lines, nil
}

type verifiedIndexPayload struct {
	Version int
	Stats   ParseStats
	Entries []catalog.Entry
}

func computeVerifiedBindingHash(raw []byte, trustedKeys map[string]bool, enforceWitness bool) [32]byte {
	h := sha256simd.New()
	_, _ = h.Write([]byte("openface-verified-index-v1\x00"))
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(raw)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write(raw)
	if enforceWitness {
		_, _ = h.Write([]byte{1})
	} else {
		_, _ = h.Write([]byte{0})
	}

	seen := make(map[string]struct{}, len(trustedKeys))
	keys := make([]string, 0, len(trustedKeys))
	for k, allowed := range trustedKeys {
		if !allowed {
			continue
		}
		norm := strings.ToLower(strings.TrimSpace(k))
		if _, dup := seen[norm]; !dup {
			seen[norm] = struct{}{}
			keys = append(keys, norm)
		}
	}
	sort.Strings(keys)
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(keys)))
	_, _ = h.Write(lenBuf[:])
	for _, k := range keys {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(k)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(k))
	}

	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func checkZeroVerified(source, fallbackSource string, stats ParseStats, enforceWitness bool) error {
	if enforceWitness && stats.Verified == 0 && stats.Rejected > 0 {
		src := strings.TrimSpace(source)
		if src == "" {
			src = fallbackSource
		}
		return fmt.Errorf("snapshot from %s failed Ed25519 witness verification (%d entries rejected)", src, stats.Rejected)
	}
	return nil
}

func decodeVerifiedGobPayload(payloadBytes []byte) (payload verifiedIndexPayload, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			payload = verifiedIndexPayload{}
			ok = false
		}
	}()
	if err := gob.NewDecoder(bytes.NewReader(payloadBytes)).Decode(&payload); err != nil {
		return verifiedIndexPayload{}, false
	}
	return payload, true
}

// verifyDecodedEntries runs parallel cryptographic Ed25519 witness verification across
// gob-decoded entries so a tampered local catalog.verified.gob can never bypass zero-trust
// witness pinning even if its binding hash and payload SHA-256 were recomputed.
func verifyDecodedEntries(entries []catalog.Entry, trustedKeys map[string]bool, enforceWitness bool) (accepted []catalog.Entry, verifiedCount int, rejectedCount int) {
	if len(entries) == 0 {
		return nil, 0, 0
	}
	var parsedTrusted map[[32]byte]string
	if enforceWitness {
		parsedTrusted = manifest.PreparseTrustedKeys(trustedKeys)
	}

	type itemOutcome struct {
		entry    catalog.Entry
		accepted bool
		verified bool
		rejected bool
	}
	outcomes := make([]itemOutcome, len(entries))
	checkEntry := func(i int) {
		e := entries[i]
		if strings.TrimSpace(e.Manifest.RepoID) == "" {
			outcomes[i] = itemOutcome{rejected: true}
			return
		}
		if enforceWitness && entryRequiresWitness(&e) {
			if _, ok := e.Manifest.VerifyTrustedWitnessParsed(parsedTrusted); !ok {
				outcomes[i] = itemOutcome{rejected: true}
				return
			}
			sanitizeAndVerifyEntryRevisions(&e, parsedTrusted, enforceWitness)
			outcomes[i] = itemOutcome{entry: e, accepted: true, verified: true}
			return
		}
		if e.Manifest.HasInvalidAttestation() {
			outcomes[i] = itemOutcome{rejected: true}
			return
		}
		sanitizeAndVerifyEntryRevisions(&e, parsedTrusted, enforceWitness)
		outcomes[i] = itemOutcome{entry: e, accepted: true, verified: e.HasTorrentBlob}
	}

	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	if workers < 1 {
		workers = 1
	}
	if workers > len(entries) {
		workers = len(entries)
	}

	if workers == 1 {
		for i := range entries {
			checkEntry(i)
		}
	} else {
		var next atomic.Int64
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for {
					i := int(next.Add(1) - 1)
					if i >= len(entries) {
						return
					}
					checkEntry(i)
				}
			}()
		}
		wg.Wait()
	}

	accepted = make([]catalog.Entry, 0, len(entries))
	for i := range outcomes {
		if outcomes[i].accepted {
			accepted = append(accepted, outcomes[i].entry)
		}
		if outcomes[i].verified {
			verifiedCount++
		}
		if outcomes[i].rejected {
			rejectedCount++
		}
	}
	return accepted, verifiedCount, rejectedCount
}

func loadVerifiedIndexCache(path string, raw []byte, trustedKeys map[string]bool, enforceWitness bool) ([]catalog.Entry, ParseStats, bool) {
	data, err := readRegularFileBounded(path, maxVerifiedCacheBytes, true)
	if err != nil || len(data) <= 4+32+32 {
		return nil, ParseStats{}, false
	}
	if string(data[:4]) != verifiedCacheMagic {
		return nil, ParseStats{}, false
	}
	wantBinding := computeVerifiedBindingHash(raw, trustedKeys, enforceWitness)
	if !bytes.Equal(data[4:36], wantBinding[:]) {
		return nil, ParseStats{}, false
	}
	payloadBytes := data[68:]
	ph := sha256simd.New()
	_, _ = ph.Write(payloadBytes)
	var gotPayloadSum [32]byte
	ph.Sum(gotPayloadSum[:0])
	if !bytes.Equal(data[36:68], gotPayloadSum[:]) {
		return nil, ParseStats{}, false
	}

	payload, ok := decodeVerifiedGobPayload(payloadBytes)
	if !ok {
		return nil, ParseStats{}, false
	}
	if payload.Version != verifiedCacheVersion || len(payload.Entries) > MaxSnapshotEntries || payload.Stats.Total < len(payload.Entries) || payload.Stats.Verified < 0 || payload.Stats.Rejected < 0 {
		return nil, ParseStats{}, false
	}

	// Zero-trust guarantee: ALWAYS re-verify Ed25519 witness signatures in parallel over every
	// decoded entry so catalog.verified.gob acts strictly as a fast JSON-decode cache.
	// If any cached entry fails verification, the sidecar is tampered/stale: fail closed on the
	// cache lookup (ok=false) so parseAndVerifyWithCache re-parses catalog-snapshot.jsonl and
	// self-heals the sidecar from the canonical JSONL.
	verifiedEntries, verifiedCount, extraRejected := verifyDecodedEntries(payload.Entries, trustedKeys, enforceWitness)
	if extraRejected > 0 {
		return nil, ParseStats{}, false
	}
	stats := payload.Stats
	stats.Verified = verifiedCount
	if stats.Total < len(verifiedEntries) {
		stats.Total = len(verifiedEntries)
	}
	return verifiedEntries, stats, true
}

func saveVerifiedIndexCache(path string, raw []byte, trustedKeys map[string]bool, enforceWitness bool, entries []catalog.Entry, stats ParseStats) error {
	var payloadBuf bytes.Buffer
	err := gob.NewEncoder(&payloadBuf).Encode(verifiedIndexPayload{
		Version: verifiedCacheVersion,
		Stats:   stats,
		Entries: entries,
	})
	if err != nil {
		return err
	}
	payloadBytes := payloadBuf.Bytes()
	if int64(4+32+32+len(payloadBytes)) > maxVerifiedCacheBytes {
		return nil
	}
	binding := computeVerifiedBindingHash(raw, trustedKeys, enforceWitness)
	ph := sha256simd.New()
	_, _ = ph.Write(payloadBytes)
	var payloadSum [32]byte
	ph.Sum(payloadSum[:0])

	out := make([]byte, 0, 4+32+32+len(payloadBytes))
	out = append(out, verifiedCacheMagic...)
	out = append(out, binding[:]...)
	out = append(out, payloadSum[:]...)
	out = append(out, payloadBytes...)
	return writeFileAtomic(path, out, 0o600)
}

func parseAndVerifyWithCache(verifiedPath string, raw []byte, trustedKeys map[string]bool, enforceWitness bool) ([]catalog.Entry, ParseStats, error) {
	if verifiedPath != "" {
		if entries, stats, ok := loadVerifiedIndexCache(verifiedPath, raw, trustedKeys, enforceWitness); ok {
			return entries, stats, nil
		}
	}
	entries, stats, err := ParseAndVerify(raw, trustedKeys, enforceWitness)
	if err != nil {
		return nil, stats, err
	}
	if verifiedPath != "" && !(enforceWitness && stats.Verified == 0 && stats.Rejected > 0) {
		_ = saveVerifiedIndexCache(verifiedPath, raw, trustedKeys, enforceWitness, entries, stats)
	}
	return entries, stats, nil
}

// BuildFileIndex indexes all cryptographically verified archive files by exact byte size
// and exact lowercase SHA-256 hex digest.
func BuildFileIndex(entries []catalog.Entry) *FileIndex {
	cp := make([]catalog.Entry, len(entries))
	copy(cp, entries)

	idx := &FileIndex{
		Entries:  cp,
		BySize:   make(map[int64][]FileRef),
		BySHA256: make(map[string][]FileRef),
	}
	for i := range idx.Entries {
		e := &idx.Entries[i]
		if !e.HasTorrentBlob || len(e.Manifest.Files) == 0 || !isHex64(e.Manifest.InfoHashV2) {
			continue
		}
		for _, f := range e.Manifest.Files {
			sha := strings.ToLower(strings.TrimSpace(f.SHA256))
			if f.SizeBytes <= 0 || !isHex64(sha) {
				continue
			}
			f.SHA256 = sha
			ref := FileRef{Entry: e, File: f}
			idx.BySize[f.SizeBytes] = append(idx.BySize[f.SizeBytes], ref)
			idx.BySHA256[sha] = append(idx.BySHA256[sha], ref)
		}
	}
	return idx
}

func readMaybeGzipBounded(r io.Reader, limit int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("snapshot exceeds %d byte safety limit", limit)
	}
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("open gzip snapshot: %w", err)
		}
		defer gz.Close()
		unpacked, err := io.ReadAll(io.LimitReader(gz, limit+1))
		if err != nil {
			return nil, fmt.Errorf("decompress gzip snapshot: %w", err)
		}
		if int64(len(unpacked)) > limit {
			return nil, fmt.Errorf("decompressed snapshot exceeds %d byte safety limit", limit)
		}
		if cerr := gz.Close(); cerr != nil {
			return nil, fmt.Errorf("corrupt gzip snapshot trailer: %w", cerr)
		}
		return unpacked, nil
	}
	return raw, nil
}

func writeMetaAtomic(path string, meta Meta) error {
	// Preserve any higher monotonic BEP-44 DHTSeq written by `openface sync --dht`
	// across HTTP 304 Not Modified and HTTP 200 OK snapshot refreshes.
	if rawPrev, err := readRegularFileBounded(path, 64<<10, false); err == nil {
		var prev Meta
		if json.Unmarshal(rawPrev, &prev) == nil && prev.DHTSeq > meta.DHTSeq {
			meta.DHTSeq = prev.DHTSeq
		}
	}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, raw, 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func isHex64(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != 64 {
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
