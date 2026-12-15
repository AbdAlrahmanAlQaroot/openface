package main

import (
	"bytes"
	"compress/gzip"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/syndicate"
)

const (
	nostrEventsFilename            = "nostr_events.json"
	nostrDedupFilename             = "nostr_broadcast_dedup.json"
	maxNostrPostBytes              = 4 << 20 // 4 MiB max POST payload
	maxNostrBatchEvents            = 100
	maxNostrSyncBytes              = 20 << 20 // 20 MiB max upstream sync response
	maxStoredNostrEvents           = 50000
	maxNostrEventsQueryLimit       = 500
	maxNostrFilteredResponseBytes  = 8 << 20 // 8 MiB hard serialized JSON byte budget for filtered queries
	maxNostrFilteredCacheEntries   = 64      // bounded LRU cache entries keyed by (saveSeq, since, limit)
	nostrRepublishPeriod           = 15 * time.Minute
	nostrRepublishPace             = 750 * time.Millisecond
	nostrRelayMaxConsecutiveErrors = 3
)

// publishEventToRelayFn allows package-local unit tests to inject deterministic relay behavior.
// When nil (production default), republishNostrOnce opens one persistent syndicate.RelayPublisher
// per relay and reuses its WebSocket across the sweep.
var publishEventToRelayFn func(context.Context, string, *syndicate.NostrEvent, syndicate.RelayClientOptions) (*syndicate.PublishResult, error)

type nostrFilteredCacheKey struct {
	saveSeq uint64
	since   int64
	limit   int
}

type nostrFilteredCacheValue struct {
	raw  []byte
	gz   []byte
	etag string
}

type nostrFilteredCacheEntry struct {
	key nostrFilteredCacheKey
	val nostrFilteredCacheValue
}

type nostrFilteredInflight struct {
	done chan struct{}
	val  nostrFilteredCacheValue
}

// nostrEventStore holds verified pre-signed NIP-35 (kind:2003) events keyed by
// lowercase 64-char infohash_v2, persisted atomically under <DataDir>/nostr_events.json.
type nostrEventStore struct {
	mu               sync.RWMutex
	saveMu           sync.Mutex
	saveSeq          uint64 // monotonic snapshot sequence number (protected by mu)
	lastSavedSeq     uint64 // highest sequence durably persisted to disk (protected by saveMu)
	persistCount     atomic.Int64
	path             string
	allowedPubKey    string
	trustedWitnesses map[string]bool
	events           map[string]*syndicate.NostrEvent
	witnessSeq       map[string]int64 // infohash_v2 -> verified Ed25519 WitnessRec.Seq

	cachedJSON      []byte
	cachedGzip      []byte
	cachedETag      string
	cacheValid      bool
	cacheBuildCount atomic.Int64

	filteredMu            sync.Mutex
	filteredLRU           *list.List
	filteredItems         map[nostrFilteredCacheKey]*list.Element
	filteredInflight      map[nostrFilteredCacheKey]*nostrFilteredInflight
	filteredMaxSeq        uint64
	filteredBuildCount    atomic.Int64
	filteredMaxBytes      int          // optional override for tests; defaults to maxNostrFilteredResponseBytes
	filteredBuildHook     func()       // optional test hook invoked once per cache build
	filteredPostBuildHook func(uint64) // optional test hook invoked after reading actualSeq and building payload

	upstreamETagMu sync.Mutex
	upstreamETags  map[string]string
}

func newNostrEventStore(dataDir, allowedPubKey string, trustedWitnesses map[string]bool) (*nostrEventStore, error) {
	var filePath string
	if strings.TrimSpace(dataDir) != "" {
		filePath = filepath.Join(strings.TrimSpace(dataDir), nostrEventsFilename)
	}
	var normPub string
	if strings.TrimSpace(allowedPubKey) != "" {
		pk, err := syndicate.ParsePublicKey(allowedPubKey)
		if err != nil {
			return nil, fmt.Errorf("invalid nostr pubkey: %w", err)
		}
		normPub = pk
	}
	s := &nostrEventStore{
		path:             filePath,
		allowedPubKey:    normPub,
		trustedWitnesses: trustedWitnesses,
		events:           make(map[string]*syndicate.NostrEvent),
		witnessSeq:       make(map[string]int64),
	}
	if filePath != "" {
		if err := s.load(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *nostrEventStore) load() error {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read %s: %w", s.path, err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var disk map[string]*syndicate.NostrEvent
	if err := json.Unmarshal(raw, &disk); err != nil {
		return fmt.Errorf("decode %s: %w", s.path, err)
	}
	dropped := 0
	for key, ev := range disk {
		ih2, witSeq, _, verr := s.validateEvent(ev, true)
		if verr != nil || !strings.EqualFold(strings.TrimSpace(key), ih2) {
			dropped++
			continue
		}
		s.events[ih2] = cloneNostrEvent(ev)
		if witSeq > 0 {
			s.witnessSeq[ih2] = witSeq
		}
	}
	if dropped > 0 {
		log.Printf("[openface-nostr] dropped %d invalid/unverified event(s) while loading %s", dropped, s.path)
	}
	return nil
}

func (s *nostrEventStore) validateEvent(ev *syndicate.NostrEvent, requireAuthPubKey bool) (string, int64, int, error) {
	if ev == nil {
		return "", 0, http.StatusBadRequest, errors.New("event payload is required")
	}
	if ev.Kind != syndicate.KindTorrent {
		return "", 0, http.StatusBadRequest, fmt.Errorf("only NIP-35 kind:%d events are accepted (got kind:%d)", syndicate.KindTorrent, ev.Kind)
	}
	if err := syndicate.VerifyEvent(ev); err != nil {
		return "", 0, http.StatusBadRequest, fmt.Errorf("event BIP-340 verification failed: %w", err)
	}
	ih2, err := syndicate.ExtractBTMHInfoHashV2(ev)
	if err != nil {
		return "", 0, http.StatusBadRequest, err
	}
	if !nostrEventHasOpenFaceTag(ev) {
		return "", 0, http.StatusBadRequest, errors.New("event missing required [\"t\", \"openface\"] tag")
	}
	rawWire, err := marshalCompactNoEscape(ev)
	if err != nil {
		return "", 0, http.StatusBadRequest, err
	}
	if int64(len(rawWire))+syndicate.MaxEventWireMargin > syndicate.DefaultMaxFrameBytes {
		return "", 0, http.StatusBadRequest, fmt.Errorf("event size %d (+%dB wire frame margin) exceeds %d byte limit", len(rawWire), syndicate.MaxEventWireMargin, syndicate.DefaultMaxFrameBytes)
	}
	if requireAuthPubKey && s.allowedPubKey != "" && ev.PubKey != s.allowedPubKey {
		return "", 0, http.StatusForbidden, fmt.Errorf("event pubkey %s does not match configured --nostr-pubkey", ev.PubKey)
	}
	var witnessSeq int64
	if len(s.trustedWitnesses) > 0 {
		witRec, err := syndicate.VerifyNIP35Witness(ev, s.trustedWitnesses)
		if err != nil {
			return "", 0, http.StatusForbidden, fmt.Errorf("event failed Ed25519 openface_witness verification: %w", err)
		}
		witnessSeq = witRec.Seq
	}
	return ih2, witnessSeq, http.StatusOK, nil
}

// isOlderNostrEvent orders competing events for the same infohash_v2 primarily by
// Ed25519-signed WitnessRec.Seq, using CreatedAt strictly as a tie-breaker so a
// higher CreatedAt can never regress an older witness sequence number.
func isOlderNostrEvent(newSeq, newCreatedAt, oldSeq, oldCreatedAt int64) bool {
	if oldSeq > 0 || newSeq > 0 {
		if newSeq < oldSeq {
			return true
		}
		if newSeq > oldSeq {
			return false
		}
	}
	return newCreatedAt < oldCreatedAt
}

type validatedNostrItem struct {
	ih2        string
	witnessSeq int64
	ev         *syndicate.NostrEvent
}

func (s *nostrEventStore) UpsertBatch(events []*syndicate.NostrEvent, rejectOlder bool) (storedIDs []string, statusCode int, err error) {
	if len(events) == 0 {
		return nil, http.StatusBadRequest, errors.New("at least one Nostr event is required")
	}
	if len(events) > maxNostrBatchEvents {
		return nil, http.StatusBadRequest, fmt.Errorf("batch exceeds maximum %d events per request", maxNostrBatchEvents)
	}

	items := make([]validatedNostrItem, 0, len(events))
	for _, ev := range events {
		ih2, witSeq, code, verr := s.validateEvent(ev, true)
		if verr != nil {
			return nil, code, verr
		}
		items = append(items, validatedNostrItem{ih2: ih2, witnessSeq: witSeq, ev: cloneNostrEvent(ev)})
	}

	s.mu.Lock()
	if s.witnessSeq == nil {
		s.witnessSeq = make(map[string]int64)
	}
	// Pre-validate non-regression and capacity atomically before mutating s.events.
	pendingEvents := make(map[string]*syndicate.NostrEvent, len(items))
	pendingSeqs := make(map[string]int64, len(items))
	newSlots := 0
	for _, it := range items {
		existing, exists := pendingEvents[it.ih2]
		existingSeq := pendingSeqs[it.ih2]
		if !exists {
			existing, exists = s.events[it.ih2]
			existingSeq = s.witnessSeq[it.ih2]
		}
		if exists {
			if existing.ID == it.ev.ID {
				continue
			}
			if isOlderNostrEvent(it.witnessSeq, it.ev.CreatedAt, existingSeq, existing.CreatedAt) {
				if rejectOlder {
					s.mu.Unlock()
					return nil, http.StatusConflict, fmt.Errorf("event (seq=%d, created_at=%d) regresses stored event (seq=%d, created_at=%d) for %s",
						it.witnessSeq, it.ev.CreatedAt, existingSeq, existing.CreatedAt, it.ih2)
				}
				continue
			}
		} else {
			if len(s.events)+newSlots >= maxStoredNostrEvents {
				s.mu.Unlock()
				return nil, http.StatusInsufficientStorage, errors.New("nostr event store capacity reached")
			}
			newSlots++
		}
		pendingEvents[it.ih2] = it.ev
		pendingSeqs[it.ih2] = it.witnessSeq
	}

	var dirty bool
	storedIDs = make([]string, 0, len(items))
	for _, it := range items {
		existing, exists := s.events[it.ih2]
		if exists {
			if existing.ID == it.ev.ID {
				storedIDs = append(storedIDs, it.ev.ID)
				continue
			}
			if isOlderNostrEvent(it.witnessSeq, it.ev.CreatedAt, s.witnessSeq[it.ih2], existing.CreatedAt) {
				continue
			}
		}
		s.events[it.ih2] = it.ev
		if it.witnessSeq > 0 {
			s.witnessSeq[it.ih2] = it.witnessSeq
		} else {
			delete(s.witnessSeq, it.ih2)
		}
		storedIDs = append(storedIDs, it.ev.ID)
		dirty = true
	}

	var (
		snapshot map[string]*syndicate.NostrEvent
		saveSeq  uint64
	)
	if dirty {
		s.cacheValid = false
		s.cachedJSON = nil
		s.cachedGzip = nil
		s.cachedETag = ""
		s.saveSeq++
		saveSeq = s.saveSeq
		if s.path != "" {
			snapshot = make(map[string]*syndicate.NostrEvent, len(s.events))
			for k, v := range s.events {
				snapshot[k] = v
			}
		}
	}
	s.mu.Unlock()

	if snapshot != nil {
		if perr := s.persistSnapshot(saveSeq, snapshot); perr != nil {
			return nil, http.StatusInternalServerError, fmt.Errorf("persist nostr events: %w", perr)
		}
	}
	return storedIDs, http.StatusCreated, nil
}

// ImportBatch validates a slice of upstream/mirror Nostr events lock-free, skips invalid or
// regressive events, and atomically persists nostr_events.json AT MOST ONCE per batch.
func (s *nostrEventStore) ImportBatch(events []*syndicate.NostrEvent, requireAuthPubKey bool) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}
	valid := make([]validatedNostrItem, 0, len(events))
	for _, ev := range events {
		ih2, witSeq, _, verr := s.validateEvent(ev, requireAuthPubKey)
		if verr != nil {
			continue
		}
		valid = append(valid, validatedNostrItem{
			ih2:        ih2,
			witnessSeq: witSeq,
			ev:         cloneNostrEvent(ev),
		})
	}
	if len(valid) == 0 {
		return 0, nil
	}

	s.mu.Lock()
	if s.witnessSeq == nil {
		s.witnessSeq = make(map[string]int64)
	}
	imported := 0
	dirty := false
	for _, it := range valid {
		existing, exists := s.events[it.ih2]
		if exists {
			if existing.ID == it.ev.ID {
				continue
			}
			if isOlderNostrEvent(it.witnessSeq, it.ev.CreatedAt, s.witnessSeq[it.ih2], existing.CreatedAt) {
				continue
			}
		} else if len(s.events) >= maxStoredNostrEvents {
			continue
		}
		s.events[it.ih2] = it.ev
		if it.witnessSeq > 0 {
			s.witnessSeq[it.ih2] = it.witnessSeq
		} else {
			delete(s.witnessSeq, it.ih2)
		}
		imported++
		dirty = true
	}

	var (
		snapshot map[string]*syndicate.NostrEvent
		saveSeq  uint64
	)
	if dirty {
		s.cacheValid = false
		s.cachedJSON = nil
		s.cachedGzip = nil
		s.cachedETag = ""
		s.saveSeq++
		saveSeq = s.saveSeq
		if s.path != "" {
			snapshot = make(map[string]*syndicate.NostrEvent, len(s.events))
			for k, v := range s.events {
				snapshot[k] = v
			}
		}
	}
	s.mu.Unlock()

	if snapshot != nil {
		if perr := s.persistSnapshot(saveSeq, snapshot); perr != nil {
			return imported, fmt.Errorf("persist nostr events: %w", perr)
		}
	}
	return imported, nil
}

func (s *nostrEventStore) persistSnapshot(seq uint64, snapshot map[string]*syndicate.NostrEvent) error {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()

	if seq <= s.lastSavedSeq {
		// A newer snapshot was already durably persisted; skip stale write so older state can never overwrite newer state.
		return nil
	}

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(snapshot); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".nostr-events-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	s.lastSavedSeq = seq
	s.persistCount.Add(1)
	return nil
}

func (s *nostrEventStore) List() []*syndicate.NostrEvent {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*syndicate.NostrEvent, 0, len(s.events))
	for _, ev := range s.events {
		out = append(out, cloneNostrEvent(ev))
	}
	sortNostrEvents(out)
	return out
}

func (s *nostrEventStore) SnapshotJSON() ([]byte, string) {
	raw, _, etag := s.SnapshotJSONEncoded()
	return raw, etag
}

// SnapshotJSONEncoded returns immutable full-catalog compact JSON bytes, pre-gzipped bytes,
// and a strong ETag. Both representations are built once per mutation so gzip clients incur
// zero per-request compression CPU cost.
func (s *nostrEventStore) SnapshotJSONEncoded() (raw []byte, gz []byte, etag string) {
	s.mu.RLock()
	if s.cacheValid {
		raw, gz, etag = s.cachedJSON, s.cachedGzip, s.cachedETag
		s.mu.RUnlock()
		return raw, gz, etag
	}
	s.mu.RUnlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cacheValid {
		return s.cachedJSON, s.cachedGzip, s.cachedETag
	}
	list := make([]*syndicate.NostrEvent, 0, len(s.events))
	for _, ev := range s.events {
		list = append(list, ev)
	}
	sortNostrEvents(list)
	raw, err := marshalCompactNoEscape(list)
	if err != nil {
		raw = []byte("[]")
	}
	gz = gzipNostrPayload(raw)
	etag = strongNostrETag(raw)
	s.cachedJSON = raw
	s.cachedGzip = gz
	s.cachedETag = etag
	s.cacheValid = true
	s.cacheBuildCount.Add(1)
	return raw, gz, etag
}

// SnapshotFilteredJSON returns compact JSON bytes and a strong ETag for events with
// created_at >= since, sorted deterministically newest-first (CreatedAt desc, ID asc),
// capped to at most maxNostrEventsQueryLimit and maxNostrFilteredResponseBytes.
func (s *nostrEventStore) SnapshotFilteredJSON(since int64, limit int) (raw []byte, etag string) {
	raw, _, etag = s.SnapshotFilteredJSONEncoded(since, limit)
	return raw, etag
}

// SnapshotFilteredJSONEncoded returns cached compact JSON, pre-gzipped bytes, and a strong
// ETag for filtered Nostr queries keyed by (saveSeq, since, limit). Uses a bounded 64-entry
// LRU cache, singleflight deduplication with panic-safe defer cleanup, and a hard 8 MiB
// serialized JSON byte budget so concurrent or repeated filtered queries never re-sort,
// re-marshal, or re-gzip per request.
func (s *nostrEventStore) SnapshotFilteredJSONEncoded(since int64, limit int) (raw, gz []byte, etag string) {
	if limit <= 0 || limit > maxNostrEventsQueryLimit {
		limit = maxNostrEventsQueryLimit
	}
	if since < 0 {
		since = 0
	}

	s.mu.RLock()
	seq := s.saveSeq
	s.mu.RUnlock()

	key := nostrFilteredCacheKey{saveSeq: seq, since: since, limit: limit}

	s.filteredMu.Lock()
	if s.filteredLRU == nil {
		s.filteredLRU = list.New()
	}
	if s.filteredItems == nil {
		s.filteredItems = make(map[nostrFilteredCacheKey]*list.Element, 8)
	}
	if s.filteredInflight == nil {
		s.filteredInflight = make(map[nostrFilteredCacheKey]*nostrFilteredInflight)
	}
	if el, hit := s.filteredItems[key]; hit {
		s.filteredLRU.MoveToFront(el)
		val := el.Value.(*nostrFilteredCacheEntry).val
		s.filteredMu.Unlock()
		return val.raw, val.gz, val.etag
	}
	if call, ok := s.filteredInflight[key]; ok {
		s.filteredMu.Unlock()
		<-call.done
		return call.val.raw, call.val.gz, call.val.etag
	}
	call := &nostrFilteredInflight{done: make(chan struct{})}
	s.filteredInflight[key] = call
	s.filteredMu.Unlock()

	var (
		val       nostrFilteredCacheValue
		actualSeq uint64
		completed bool
	)
	defer func() {
		s.filteredMu.Lock()
		if s.filteredInflight[key] == call {
			delete(s.filteredInflight, key)
		}
		if !completed {
			empty := []byte("[]")
			val = nostrFilteredCacheValue{
				raw:  empty,
				gz:   gzipNostrPayload(empty),
				etag: strongNostrETag(empty),
			}
		} else if actualSeq == seq && seq >= s.filteredMaxSeq {
			if seq > s.filteredMaxSeq {
				s.filteredMaxSeq = seq
			}
			// Evict entries from older saveSeq snapshots so stale queries do not occupy LRU slots.
			for el := s.filteredLRU.Back(); el != nil; {
				prev := el.Prev()
				ent := el.Value.(*nostrFilteredCacheEntry)
				if ent.key.saveSeq < s.filteredMaxSeq {
					s.filteredLRU.Remove(el)
					delete(s.filteredItems, ent.key)
				}
				el = prev
			}
			if el, ok := s.filteredItems[key]; ok {
				el.Value.(*nostrFilteredCacheEntry).val = val
				s.filteredLRU.MoveToFront(el)
			} else {
				for s.filteredLRU.Len() >= maxNostrFilteredCacheEntries {
					back := s.filteredLRU.Back()
					if back == nil {
						break
					}
					ent := back.Value.(*nostrFilteredCacheEntry)
					s.filteredLRU.Remove(back)
					delete(s.filteredItems, ent.key)
				}
				el := s.filteredLRU.PushFront(&nostrFilteredCacheEntry{key: key, val: val})
				s.filteredItems[key] = el
			}
		}
		call.val = val
		close(call.done)
		s.filteredMu.Unlock()
	}()

	if s.filteredBuildHook != nil {
		s.filteredBuildHook()
	}

	var matched []*syndicate.NostrEvent
	func() {
		s.mu.RLock()
		defer s.mu.RUnlock()
		actualSeq = s.saveSeq
		matched = make([]*syndicate.NostrEvent, 0, len(s.events))
		for _, ev := range s.events {
			if since > 0 && ev.CreatedAt < since {
				continue
			}
			matched = append(matched, ev)
		}
	}()

	sortNostrEvents(matched)
	if len(matched) > limit {
		matched = matched[:limit]
	}

	budget := s.filteredMaxBytes
	if budget <= 0 {
		budget = maxNostrFilteredResponseBytes
	}

	var buf bytes.Buffer
	buf.WriteByte('[')
	written := 0
	for _, ev := range matched {
		evBytes, err := marshalCompactNoEscape(ev)
		if err != nil {
			continue
		}
		sep := 0
		if written > 0 {
			sep = 1
		}
		if buf.Len()+sep+len(evBytes)+1 > budget {
			break
		}
		if sep == 1 {
			buf.WriteByte(',')
		}
		buf.Write(evBytes)
		written++
	}
	buf.WriteByte(']')
	builtRaw := buf.Bytes()
	val = nostrFilteredCacheValue{
		raw:  builtRaw,
		gz:   gzipNostrPayload(builtRaw),
		etag: strongNostrETag(builtRaw),
	}
	s.filteredBuildCount.Add(1)
	if s.filteredPostBuildHook != nil {
		s.filteredPostBuildHook(actualSeq)
	}
	completed = true
	return val.raw, val.gz, val.etag
}

func (s *nostrEventStore) getUpstreamETag(base string) string {
	s.upstreamETagMu.Lock()
	defer s.upstreamETagMu.Unlock()
	if s.upstreamETags == nil {
		return ""
	}
	return s.upstreamETags[base]
}

func (s *nostrEventStore) setUpstreamETag(base, etag string) {
	s.upstreamETagMu.Lock()
	defer s.upstreamETagMu.Unlock()
	if s.upstreamETags == nil {
		s.upstreamETags = make(map[string]string)
	}
	if etag == "" {
		delete(s.upstreamETags, base)
		return
	}
	s.upstreamETags[base] = etag
}

func strongNostrETag(raw []byte) string {
	sum := sha256.Sum256(raw)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

func gzipNostrPayload(raw []byte) []byte {
	var buf bytes.Buffer
	gzw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		return nil
	}
	if _, err := gzw.Write(raw); err != nil {
		return nil
	}
	if err := gzw.Close(); err != nil {
		return nil
	}
	return buf.Bytes()
}

type nostrService struct {
	cfg            apiConfig
	store          *nostrEventStore
	wellKnownLimit *rateLimiter
	readLimit      *rateLimiter
	pubLimit       *rateLimiter
}

func newNostrService(cfg apiConfig, pubLimiter *rateLimiter) *nostrService {
	st := cfg.nostrStore
	if st == nil {
		var err error
		st, err = newNostrEventStore(cfg.dataDir, cfg.nostrPubKey, cfg.trustedWitnesses)
		if err != nil {
			log.Printf("[openface-nostr] warning: failed to load %s (%v); starting with empty store", nostrEventsFilename, err)
			st = &nostrEventStore{
				allowedPubKey:    cfg.nostrPubKey,
				trustedWitnesses: cfg.trustedWitnesses,
				events:           make(map[string]*syndicate.NostrEvent),
			}
		}
	}
	if pubLimiter == nil {
		pubLimiter = newRateLimiter(60, time.Minute)
	}
	return &nostrService{
		cfg:            cfg,
		store:          st,
		wellKnownLimit: newRateLimiter(120, time.Minute),
		readLimit:      newRateLimiter(60, time.Minute),
		pubLimit:       pubLimiter,
	}
}

// handleWellKnownNostr serves NIP-05 identity verification at GET /.well-known/nostr.json.
func (n *nostrService) handleWellKnownNostr(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !n.wellKnownLimit.allow(clientIP(r, n.cfg)) {
		writeError(w, http.StatusTooManyRequests, "nostr.json rate limit exceeded; retry shortly")
		return
	}
	pubHex := strings.TrimSpace(n.cfg.nostrPubKey)
	if pubHex == "" {
		writeError(w, http.StatusNotFound, "NIP-05 Nostr public key is not configured on this gateway")
		return
	}

	payload := map[string]any{
		"names": map[string]string{
			"_":       pubHex,
			"archive": pubHex,
		},
	}
	if len(n.cfg.nostrRelays) > 0 {
		relaysCopy := append([]string(nil), n.cfg.nostrRelays...)
		payload["relays"] = map[string][]string{
			pubHex: relaysCopy,
		}
	}
	raw, err := marshalCompactNoEscape(payload)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(raw)
	}
}

// handleEvents serves GET/HEAD /api/v1/nostr/events (gzip + ETag) and authenticated POST /api/v1/nostr/events.
func (n *nostrService) handleEvents(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if !n.readLimit.allow(clientIP(r, n.cfg)) {
			writeError(w, http.StatusTooManyRequests, "nostr events read rate limit exceeded; retry shortly")
			return
		}
		q := r.URL.Query()
		var (
			limit int
			since int64
		)
		if q.Has("limit") {
			rawLimit := strings.TrimSpace(q.Get("limit"))
			v, err := strconv.Atoi(rawLimit)
			if err != nil || v <= 0 || v > maxNostrEventsQueryLimit {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid limit parameter (expected integer 1..%d)", maxNostrEventsQueryLimit))
				return
			}
			limit = v
		}
		if q.Has("since") {
			rawSince := strings.TrimSpace(q.Get("since"))
			v, err := strconv.ParseInt(rawSince, 10, 64)
			if err != nil || v < 0 {
				writeError(w, http.StatusBadRequest, "invalid since parameter (expected non-negative Unix timestamp)")
				return
			}
			since = v
		}

		var (
			data []byte
			gz   []byte
			etag string
		)
		if limit == 0 && since == 0 {
			data, gz, etag = n.store.SnapshotJSONEncoded()
		} else {
			if limit == 0 {
				limit = maxNostrEventsQueryLimit
			}
			data, gz, etag = n.store.SnapshotFilteredJSONEncoded(since, limit)
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("ETag", etag)
		w.Header().Set("Vary", "Accept-Encoding")
		if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if acceptsGzip(r.Header.Get("Accept-Encoding")) {
			if len(gz) == 0 {
				gz = gzipNostrPayload(data)
			}
			if len(gz) > 0 {
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Content-Length", strconv.Itoa(len(gz)))
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write(gz)
				}
				return
			}
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}

	case http.MethodPost:
		if n.cfg.readOnly {
			writeError(w, http.StatusForbidden, "gateway is running in read-only mirror mode")
			return
		}
		if !n.pubLimit.allow(clientIP(r, n.cfg)) {
			writeError(w, http.StatusTooManyRequests, "rate limit exceeded for nostr event publishing")
			return
		}
		// Strictly fail closed: POST /api/v1/nostr/events always requires a configured OPENFACE_PUBLISH_TOKEN.
		if strings.TrimSpace(n.cfg.publishToken) == "" || !checkBearerToken(r, n.cfg.publishToken) {
			writeError(w, http.StatusForbidden, "nostr event publish requires valid Bearer publish token")
			return
		}
		raw, err := io.ReadAll(io.LimitReader(http.MaxBytesReader(w, r.Body, maxNostrPostBytes), maxNostrPostBytes+1))
		if err != nil {
			writeError(w, http.StatusBadRequest, "failed to read request body: "+err.Error())
			return
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			writeError(w, http.StatusBadRequest, "empty request body")
			return
		}
		events, err := decodeNostrEventSubmission(trimmed)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid nostr event JSON payload: "+err.Error())
			return
		}
		ids, statusCode, err := n.store.UpsertBatch(events, true)
		if err != nil {
			writeError(w, statusCode, err.Error())
			return
		}
		writeJSON(w, statusCode, map[string]any{
			"status": "ok",
			"stored": len(ids),
			"ids":    ids,
		})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func decodeNostrEventSubmission(trimmed []byte) ([]*syndicate.NostrEvent, error) {
	if trimmed[0] == '[' {
		var batch []*syndicate.NostrEvent
		if err := json.Unmarshal(trimmed, &batch); err != nil {
			return nil, err
		}
		return batch, nil
	}
	var wrapper struct {
		Events []*syndicate.NostrEvent `json:"events"`
	}
	if err := json.Unmarshal(trimmed, &wrapper); err == nil && len(wrapper.Events) > 0 {
		return wrapper.Events, nil
	}
	var single syndicate.NostrEvent
	if err := json.Unmarshal(trimmed, &single); err != nil {
		return nil, err
	}
	return []*syndicate.NostrEvent{&single}, nil
}

// parseNostrRelaysCSV parses and strictly validates a comma-separated list of Nostr relay URLs.
func parseNostrRelaysCSV(csv string, allowInsecure bool) ([]string, error) {
	var out []string
	seen := make(map[string]bool)
	for _, raw := range strings.Split(csv, ",") {
		r := strings.TrimSpace(raw)
		if r == "" {
			continue
		}
		if _, err := syndicate.ValidateRelayURL(r, allowInsecure); err != nil {
			return nil, err
		}
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out, nil
}

// syncUpstreamNostrEventsOnce fetches pre-signed NIP-35 events from an upstream mirror's
// /api/v1/nostr/events endpoint and ingests only events passing strict BIP-340 (+ Ed25519 witness) verification.
// Relies on Go's default HTTP transport compression (Accept-Encoding: gzip when unset) and sends
// conditional If-None-Match when an upstream ETag is cached so idle mirror polls return 304 in 0 bytes.
func syncUpstreamNostrEventsOnce(ctx context.Context, client *http.Client, store *nostrEventStore, upstreamBase string) (int, error) {
	if store == nil || strings.TrimSpace(upstreamBase) == "" {
		return 0, nil
	}
	base := strings.TrimRight(strings.TrimSpace(upstreamBase), "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/nostr/events", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	if prevETag := store.getUpstreamETag(base); prevETag != "" {
		req.Header.Set("If-None-Match", prevETag)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		if etag := strings.TrimSpace(resp.Header.Get("ETag")); etag != "" {
			store.setUpstreamETag(base, etag)
		}
		return 0, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return 0, nil
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("upstream /api/v1/nostr/events HTTP %d", resp.StatusCode)
	}
	var reader io.Reader = resp.Body
	if strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "gzip") {
		gzr, gerr := gzip.NewReader(io.LimitReader(resp.Body, maxNostrSyncBytes+1))
		if gerr != nil {
			return 0, fmt.Errorf("decompress upstream nostr events: %w", gerr)
		}
		defer gzr.Close()
		reader = gzr
	}
	raw, err := io.ReadAll(io.LimitReader(reader, maxNostrSyncBytes+1))
	if err != nil {
		return 0, err
	}
	if len(raw) > maxNostrSyncBytes {
		return 0, fmt.Errorf("upstream /api/v1/nostr/events exceeded %d byte limit", maxNostrSyncBytes)
	}
	var events []*syndicate.NostrEvent
	if err := json.Unmarshal(raw, &events); err != nil {
		return 0, fmt.Errorf("decode upstream nostr events: %w", err)
	}
	imported, err := store.ImportBatch(events, true)
	if err != nil {
		return imported, err
	}
	if etag := strings.TrimSpace(resp.Header.Get("ETag")); etag != "" {
		store.setUpstreamETag(base, etag)
	}
	return imported, nil
}

// republishNostrOnce republishes all verified stored events to relays that have not yet
// received each (repo_id, revision, infohash_v2, relay) tuple, using zero private keys
// and reusing 1 persistent WebSocket connection per relay across the sweep.
func republishNostrOnce(
	ctx context.Context,
	store *nostrEventStore,
	deduper *syndicate.BroadcastDeduper,
	relays []string,
	opts syndicate.RelayClientOptions,
	pace time.Duration,
) (published, skipped, failed int) {
	if store == nil || len(relays) == 0 {
		return 0, 0, 0
	}
	events := store.List()
	if len(events) == 0 {
		return 0, 0, 0
	}
	if deduper != nil {
		defer func() {
			if ferr := deduper.Flush(); ferr != nil {
				log.Printf("[openface-nostr] broadcast deduper flush warning: %v", ferr)
			}
		}()
	}
	var publishers map[string]*syndicate.RelayPublisher
	if publishEventToRelayFn == nil {
		publishers = make(map[string]*syndicate.RelayPublisher, len(relays))
		defer func() {
			for _, pub := range publishers {
				_ = pub.Close()
			}
		}()
	}
	rateLimitedRelay := make(map[string]bool, len(relays))
	consecutiveErrs := make(map[string]int, len(relays))
	skippedDeadRelay := make(map[string]bool, len(relays))
	for _, ev := range events {
		if ctx.Err() != nil {
			return published, skipped, failed
		}
		repoID, rev, ih2 := syndicate.ExtractEventDedupTuple(ev)
		for _, relay := range relays {
			if ctx.Err() != nil {
				return published, skipped, failed
			}
			if rateLimitedRelay[relay] || skippedDeadRelay[relay] {
				skipped++
				continue
			}
			if deduper != nil && deduper.Has(repoID, rev, ih2, relay) {
				skipped++
				continue
			}
			var (
				res *syndicate.PublishResult
				err error
			)
			if publishEventToRelayFn != nil {
				res, err = publishEventToRelayFn(ctx, relay, ev, opts)
			} else {
				pub := publishers[relay]
				if pub == nil {
					pub, err = syndicate.NewRelayPublisher(relay, opts)
					if err == nil {
						publishers[relay] = pub
					}
				}
				if err == nil {
					res, err = pub.Publish(ctx, ev)
				}
			}
			if err == nil && res != nil && res.Accepted {
				consecutiveErrs[relay] = 0
				published++
				if deduper != nil {
					deduper.MarkDeferred(repoID, rev, ih2, relay, ev.ID)
				}
			} else if res != nil && res.Duplicate {
				consecutiveErrs[relay] = 0
				skipped++
				if deduper != nil {
					deduper.MarkDeferred(repoID, rev, ih2, relay, ev.ID)
				}
			} else {
				failed++
				if errors.Is(err, syndicate.ErrRelayRateLimited) {
					rateLimitedRelay[relay] = true
					if pub := publishers[relay]; pub != nil {
						_ = pub.Close()
						delete(publishers, relay)
					}
					log.Printf("[openface-nostr] relay %s rate-limited; backing off until next sweep", relay)
				} else {
					consecutiveErrs[relay]++
					if consecutiveErrs[relay] >= nostrRelayMaxConsecutiveErrors {
						skippedDeadRelay[relay] = true
						if pub := publishers[relay]; pub != nil {
							_ = pub.Close()
							delete(publishers, relay)
						}
						log.Printf("[openface-nostr] relay %s failed %d consecutive times (%v); skipping for remainder of sweep",
							relay, consecutiveErrs[relay], err)
					}
				}
			}
			if pace > 0 {
				select {
				case <-ctx.Done():
					return published, skipped, failed
				case <-time.After(pace):
				}
			}
		}
	}
	return published, skipped, failed
}

// runNostrRepublishLoop runs the opt-in background keyless Nostr NIP-35 rebroadcast loop.
// Never started unless --nostr-republish=true AND --nostr-relays is non-empty, guaranteeing
// Tor .onion mirrors make zero clearnet relay connections by default.
func runNostrRepublishLoop(
	ctx context.Context,
	store *nostrEventStore,
	dataDir string,
	upstreamMirror string,
	relays []string,
	opts syndicate.RelayClientOptions,
) {
	if store == nil || len(relays) == 0 {
		return
	}
	var dedupPath string
	if strings.TrimSpace(dataDir) != "" {
		dedupPath = filepath.Join(strings.TrimSpace(dataDir), nostrDedupFilename)
	}
	deduper, err := syndicate.NewBroadcastDeduper(dedupPath)
	if err != nil {
		log.Printf("[openface-nostr] broadcast deduper warning (%v); using in-memory deduper", err)
		deduper, _ = syndicate.NewBroadcastDeduper("")
	}

	// Keep DisableCompression=false (default on NewSafeTransport) so Go automatically sends
	// Accept-Encoding: gzip and transparently decompresses upstream /api/v1/nostr/events responses.
	syncTransport := fastfetch.NewSafeTransport(opts.AllowInsecureRelay, 4)
	defer syncTransport.CloseIdleConnections()
	syncClient := &http.Client{
		Transport:     syncTransport,
		Timeout:       30 * time.Second,
		CheckRedirect: fastfetch.SafeCheckRedirect,
	}

	log.Printf("[openface-nostr] keyless NIP-35 rebroadcaster active (relays=%d, interval=%s, 0 private keys on host)",
		len(relays), nostrRepublishPeriod)

	sweep := func() {
		if upstreamMirror != "" {
			sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			n, serr := syncUpstreamNostrEventsOnce(sctx, syncClient, store, upstreamMirror)
			cancel()
			if serr != nil {
				log.Printf("[openface-nostr] upstream nostr event sync failed: %v", serr)
			} else if n > 0 {
				log.Printf("[openface-nostr] synced %d verified NIP-35 event(s) from %s", n, upstreamMirror)
			}
		}
		pub, skip, fail := republishNostrOnce(ctx, store, deduper, relays, opts, nostrRepublishPace)
		if pub > 0 || fail > 0 {
			log.Printf("[openface-nostr] rebroadcast sweep complete (published=%d skipped=%d failed=%d)", pub, skip, fail)
		}
	}

	// Brief startup grace window so newly booted mirrors finish initial sync.
	if len(store.List()) == 0 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
	sweep()

	ticker := time.NewTicker(nostrRepublishPeriod)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweep()
		}
	}
}

func sortNostrEvents(events []*syndicate.NostrEvent) {
	sort.Slice(events, func(i, j int) bool {
		if events[i].CreatedAt != events[j].CreatedAt {
			return events[i].CreatedAt > events[j].CreatedAt
		}
		return events[i].ID < events[j].ID
	})
}

func nostrEventHasOpenFaceTag(ev *syndicate.NostrEvent) bool {
	for _, tag := range ev.Tags {
		if len(tag) >= 2 && tag[0] == "t" && strings.EqualFold(strings.TrimSpace(tag[1]), "openface") {
			return true
		}
	}
	return false
}

func cloneNostrEvent(ev *syndicate.NostrEvent) *syndicate.NostrEvent {
	if ev == nil {
		return nil
	}
	cp := *ev
	cp.Tags = make([][]string, len(ev.Tags))
	for i, tag := range ev.Tags {
		cp.Tags[i] = append([]string(nil), tag...)
	}
	return &cp
}

func marshalCompactNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
