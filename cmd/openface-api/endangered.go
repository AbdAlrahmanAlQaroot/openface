package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
)

const (
	// maxEndangeredFullBytes caps uncompressed JSON size of non-slim /api/v1/swarm/endangered
	// responses so giant multi-thousand-file Tier-1/2 datasets cannot bloat the response past
	// volunteer seeder HTTP timeouts (historically 30s on v0.3.x-v0.4.3 clients).
	// All Tier-0 entries are always included regardless of size.
	maxEndangeredFullBytes      = 2 << 20   // 2 MiB uncompressed (~300-400 KiB gzipped)
	maxEndangeredSingleOverflow = 128 << 10 // skip individual Tier-1/2 entries >128 KiB once over budget
	endangeredCacheMaxEntries   = 64
	endangeredHeartbeatCacheTTL = 15 * time.Second
)

type endangeredCacheKey struct {
	limit         int
	verifiedOnly  bool
	slim          bool
	includeSlices bool
}

type endangeredCacheEntry struct {
	raw     []byte
	gz      []byte
	etag    string
	catVer  uint64
	hbVer   uint64
	builtAt time.Time
}

type endangeredInflight struct {
	done chan struct{}
	val  *endangeredCacheEntry
	err  error
}

type endangeredService struct {
	store     *catalog.Store
	limiter   *rateLimiter
	cfg       apiConfig
	maxBytes  int // overridable in tests; defaults to maxEndangeredFullBytes
	hbTTL     time.Duration
	mu        sync.Mutex
	cache     map[endangeredCacheKey]*endangeredCacheEntry
	inflight  map[endangeredCacheKey]*endangeredInflight
}

func newEndangeredService(store *catalog.Store, limiter *rateLimiter, cfg apiConfig) *endangeredService {
	return &endangeredService{
		store:    store,
		limiter:  limiter,
		cfg:      cfg,
		maxBytes: maxEndangeredFullBytes,
		hbTTL:    endangeredHeartbeatCacheTTL,
		cache:    make(map[endangeredCacheKey]*endangeredCacheEntry),
		inflight: make(map[endangeredCacheKey]*endangeredInflight),
	}
}

func (svc *endangeredService) handleEndangered(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "GET or HEAD required")
		return
	}
	if svc.limiter != nil && !svc.limiter.allow(clientIP(r, svc.cfg)) {
		writeError(w, http.StatusTooManyRequests, "endangered list rate limit exceeded; retry shortly")
		return
	}
	q := r.URL.Query()
	limit := 50
	if ls := q.Get("limit"); ls != "" {
		if v, err := strconv.Atoi(ls); err == nil && v > 0 && v <= 500 {
			limit = v
		}
	}
	key := endangeredCacheKey{
		limit:         limit,
		verifiedOnly:  q.Get("verified") == "true" || q.Get("verified") == "1",
		slim:          q.Get("slim") == "1" || strings.EqualFold(q.Get("slim"), "true"),
		includeSlices: q.Get("include_slices") == "1" || strings.EqualFold(q.Get("include_slices"), "true"),
	}

	entry, err := svc.getOrBuild(key)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build endangered list")
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=15")
	w.Header().Set("ETag", entry.etag)
	w.Header().Set("Vary", "Accept-Encoding")
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, entry.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if acceptsGzip(r.Header.Get("Accept-Encoding")) && len(entry.gz) > 0 {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(len(entry.gz)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(entry.gz)
		}
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(entry.raw)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(entry.raw)
	}
}

func (svc *endangeredService) isFresh(e *endangeredCacheEntry, curCatVer, curHBVer uint64, now time.Time) bool {
	if e == nil {
		return false
	}
	if e.catVer != curCatVer {
		return false
	}
	if e.hbVer != curHBVer && now.Sub(e.builtAt) >= svc.hbTTL {
		return false
	}
	return true
}

func (svc *endangeredService) getOrBuild(key endangeredCacheKey) (*endangeredCacheEntry, error) {
	now := time.Now()
	curCatVer := svc.store.CatalogVersion()
	curHBVer := svc.store.HeartbeatVersion()

	svc.mu.Lock()
	if cached, ok := svc.cache[key]; ok && svc.isFresh(cached, curCatVer, curHBVer, now) {
		svc.mu.Unlock()
		return cached, nil
	}
	if call, ok := svc.inflight[key]; ok {
		svc.mu.Unlock()
		<-call.done
		return call.val, call.err
	}
	call := &endangeredInflight{done: make(chan struct{})}
	svc.inflight[key] = call
	svc.mu.Unlock()

	var (
		val       *endangeredCacheEntry
		err       error
		completed bool
	)
	defer func() {
		svc.mu.Lock()
		if svc.inflight[key] == call {
			delete(svc.inflight, key)
		}
		if !completed && err == nil {
			err = errors.New("endangered build aborted")
		}
		if completed && err == nil && val != nil {
			if len(svc.cache) >= endangeredCacheMaxEntries {
				// Evict oldest entry deterministically.
				var oldestKey endangeredCacheKey
				var oldestTime time.Time
				first := true
				for k, v := range svc.cache {
					if first || v.builtAt.Before(oldestTime) {
						oldestKey = k
						oldestTime = v.builtAt
						first = false
					}
				}
				if !first {
					delete(svc.cache, oldestKey)
				}
			}
			svc.cache[key] = val
		}
		call.val = val
		call.err = err
		close(call.done)
		svc.mu.Unlock()
	}()

	val, err = svc.build(key)
	completed = true
	return val, err
}

func (svc *endangeredService) build(key endangeredCacheKey) (*endangeredCacheEntry, error) {
	catVer := svc.store.CatalogVersion()
	hbVer := svc.store.HeartbeatVersion()
	items := svc.store.Search(catalog.QueryFilters{
		Tier:          -1,
		VerifiedOnly:  key.verifiedOnly,
		Slim:          key.slim,
		IncludeSlices: key.includeSlices,
		SortBy:        "endangered",
		Limit:         key.limit,
	})

	budget := svc.maxBytes
	if budget <= 0 {
		budget = maxEndangeredFullBytes
	}

	rawItems := make([]json.RawMessage, 0, len(items))
	totalBytes := 64 // outer JSON wrapper overhead
	for _, item := range items {
		b, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		if !key.slim {
			isTier0 := item.Manifest.Tier == 0
			if !isTier0 && len(rawItems) > 0 {
				// Prevent a single giant multi-thousand-file Tier-1/2 dataset from consuming
				// half the payload budget and starving dozens of smaller endangered models.
				if len(b) > maxEndangeredSingleOverflow && totalBytes+len(b)+1 > budget/2 {
					continue
				}
				if totalBytes+len(b)+1 > budget {
					if budget-totalBytes < 4096 {
						break
					}
					continue
				}
			}
		}
		rawItems = append(rawItems, json.RawMessage(b))
		totalBytes += len(b) + 1
	}

	raw, err := json.Marshal(struct {
		Strategy string            `json:"strategy"`
		Count    int               `json:"count"`
		Items    []json.RawMessage `json:"items"`
	}{
		Strategy: "endangered-first",
		Count:    len(rawItems),
		Items:    rawItems,
	})
	if err != nil {
		return nil, err
	}

	var gzBuf bytes.Buffer
	gzw, err := gzip.NewWriterLevel(&gzBuf, gzip.DefaultCompression)
	if err != nil {
		return nil, err
	}
	if _, err := gzw.Write(raw); err != nil {
		_ = gzw.Close()
		return nil, err
	}
	if err := gzw.Close(); err != nil {
		return nil, err
	}

	sum := sha256.Sum256(raw)
	return &endangeredCacheEntry{
		raw:     raw,
		gz:      gzBuf.Bytes(),
		etag:    `"` + hex.EncodeToString(sum[:12]) + `"`,
		catVer:  catVer,
		hbVer:   hbVer,
		builtAt: time.Now(),
	}, nil
}
