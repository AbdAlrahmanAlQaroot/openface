package main

import (
	"bytes"
	"compress/gzip"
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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/syndicate"
)

const (
	nostrEventsFilename   = "nostr_events.json"
	nostrDedupFilename    = "nostr_broadcast_dedup.json"
	maxNostrPostBytes     = 4 << 20 // 4 MiB max POST payload
	maxNostrBatchEvents   = 100
	maxNostrSyncBytes     = 20 << 20 // 20 MiB max upstream sync response
	maxStoredNostrEvents  = 50000
	nostrRepublishPeriod           = 15 * time.Minute
	nostrRepublishPace             = 750 * time.Millisecond
	nostrRelayMaxConsecutiveErrors = 3
)

// publishEventToRelayFn allows package-local unit tests to inject deterministic relay behavior.
var publishEventToRelayFn = syndicate.PublishEventToRelay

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

	cachedJSON []byte
	cachedETag string
	cacheValid bool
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
		if s.path != "" {
			s.saveSeq++
			saveSeq = s.saveSeq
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
		if s.path != "" {
			s.saveSeq++
			saveSeq = s.saveSeq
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
	s.mu.RLock()
	if s.cacheValid {
		data, etag := s.cachedJSON, s.cachedETag
		s.mu.RUnlock()
		return data, etag
	}
	s.mu.RUnlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cacheValid {
		return s.cachedJSON, s.cachedETag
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
	sum := sha256.Sum256(raw)
	etag := `W/"` + hex.EncodeToString(sum[:16]) + `"`
	s.cachedJSON = raw
	s.cachedETag = etag
	s.cacheValid = true
	return raw, etag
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
		data, etag := n.store.SnapshotJSON()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("ETag", etag)
		w.Header().Set("Vary", "Accept-Encoding")
		if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		if acceptsGzip(r.Header.Get("Accept-Encoding")) {
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusOK)
			gz := gzip.NewWriter(w)
			_, _ = gz.Write(data)
			_ = gz.Close()
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)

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
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return 0, nil
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("upstream /api/v1/nostr/events HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxNostrSyncBytes+1))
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
	return store.ImportBatch(events, true)
}

// republishNostrOnce republishes all verified stored events to relays that have not yet
// received each (repo_id, revision, infohash_v2, relay) tuple, using zero private keys.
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
			res, err := publishEventToRelayFn(ctx, relay, ev, opts)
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
					log.Printf("[openface-nostr] relay %s rate-limited; backing off until next sweep", relay)
				} else {
					consecutiveErrs[relay]++
					if consecutiveErrs[relay] >= nostrRelayMaxConsecutiveErrors {
						skippedDeadRelay[relay] = true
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
