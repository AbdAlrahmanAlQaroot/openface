package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/syndicate"
)

const (
	webhookDedupFilename      = "webhook_dedup.json"
	maxOutboxCachePages       = 64
	maxOutboxPageNumber       = 100_000
	maxWebhookConcurrency     = 4
	maxWebhookPending         = 128
	webhookDispatchTimeout    = 15 * time.Second
	maxPublicKeyFileBytes     = 32 << 10
	maxWitnessKeyFileBytes    = 4 << 10
)

var errNoVerifiedCatalogEntries = errors.New("no verified catalog entries available for snapshot torrent")

type catalogDHTResponse struct {
	Salt        string          `json:"salt"`
	InfoHashV1  string          `json:"infohash_v1"`
	InfoHashV2  string          `json:"infohash_v2"`
	MagnetURI   string          `json:"magnet_uri"`
	TorrentURL  string          `json:"torrent_url"`
	EntryCount  int             `json:"entry_count"`
	GeneratedAt time.Time       `json:"generated_at"`
	Signed      bool            `json:"signed"`
	DHTRecord   *dhtkeep.Record `json:"dht_record,omitempty"`
}

type cachedCatalogBundle struct {
	ver         uint64
	builtAt     time.Time
	gzSHA256    [32]byte
	bundle      *syndicate.CatalogSnapshotBundle
	dhtJSON     []byte
	dhtETag     string
	torrentETag string
	gzETag      string
}

type bundleInflight struct {
	done chan struct{}
	val  *cachedCatalogBundle
	err  error
}

type cachedOutboxPage struct {
	body []byte
	etag string
}

type outboxCacheKey struct {
	ver  uint64
	page int
}

type outboxInflight struct {
	done chan struct{}
	val  cachedOutboxPage
	err  error
}

type outboxEntriesCache struct {
	ver        uint64
	entries    []catalog.Entry
	totalPages int
}

type outboxEntriesInflight struct {
	done chan struct{}
	val  outboxEntriesCache
}

type wave2Service struct {
	store *catalog.Store
	cfg   apiConfig
	ctx   context.Context

	baseURL   string
	apDomain  string
	didDomain string
	apCfg     syndicate.ActivityPubConfig

	actorJSON []byte
	actorETag string
	actorErr  error

	didJSON     []byte
	didETag     string
	didErr      error
	didDisabled bool

	wellKnownLimit *rateLimiter
	apLimit        *rateLimiter
	inboxLimit     *rateLimiter
	snapshotLimit  *rateLimiter

	outboxMu            sync.Mutex
	outboxVer           uint64
	outboxCache         map[int]cachedOutboxPage
	outboxCacheOrder    []int
	outboxFlight        map[outboxCacheKey]*outboxInflight
	outboxEntriesCached *outboxEntriesCache
	outboxEntriesFlight map[uint64]*outboxEntriesInflight
	outboxScanCount     atomic.Uint64

	bundleMu         sync.Mutex
	bundleCache      *cachedCatalogBundle
	upstreamBundle   *cachedCatalogBundle
	bundleFlight     map[uint64]*bundleInflight
	bundleLastSeq    int64
	bundleBuildCount atomic.Uint64
	nowFn            func() time.Time

	webhookEnabled    bool
	webhooks          *syndicate.WebhookDispatcher
	webhookSem        chan struct{}
	webhookPending    atomic.Int32
	webhookInflightMu sync.Mutex
	webhookInflight   map[string]struct{}
	webhookClosed     bool
	webhookWG         sync.WaitGroup
}

func newWave2Service(ctx context.Context, store *catalog.Store, cfg apiConfig) *wave2Service {
	if ctx == nil {
		ctx = context.Background()
	}
	baseURL, apDomain, didDomain := resolveWave2Origins(cfg)
	apCfg := syndicate.ActivityPubConfig{
		Domain:       apDomain,
		BaseURL:      baseURL,
		PublicKeyPEM: strings.TrimSpace(cfg.apPublicKeyPEM),
	}

	svc := &wave2Service{
		store:          store,
		cfg:            cfg,
		ctx:            ctx,
		baseURL:        baseURL,
		apDomain:       apDomain,
		didDomain:      didDomain,
		apCfg:          apCfg,
		wellKnownLimit: newRateLimiter(120, time.Minute),
		apLimit:        newRateLimiter(120, time.Minute),
		inboxLimit:     newRateLimiter(60, time.Minute),
		snapshotLimit:  newRateLimiter(60, time.Minute),
		outboxCache:         make(map[int]cachedOutboxPage),
		outboxFlight:        make(map[outboxCacheKey]*outboxInflight),
		outboxEntriesFlight: make(map[uint64]*outboxEntriesInflight),
		bundleFlight:        make(map[uint64]*bundleInflight),
		webhookSem:      make(chan struct{}, maxWebhookConcurrency),
		webhookInflight: make(map[string]struct{}),
	}

	if raw, err := syndicate.BuildActorDocument(apCfg); err != nil {
		svc.actorErr = err
	} else {
		svc.actorJSON = raw
		svc.actorETag = strongETag(raw)
	}

	if isLoopbackHost(didDomain) && !hasExplicitATProtoConfig(cfg) {
		svc.didDisabled = true
	} else if raw, err := syndicate.BuildDIDDocument(didDomain, cfg.atprotoHandle, cfg.atprotoPDS, cfg.atprotoKey); err != nil {
		svc.didErr = err
	} else {
		svc.didJSON = raw
		svc.didETag = strongETag(raw)
	}

	svc.initWebhooks(cfg)
	return svc
}

func (s *wave2Service) initWebhooks(cfg apiConfig) {
	// Strictly fail closed: webhooks are ALWAYS disabled in read-only mode, .onion mode,
	// when the gateway public URL/domain is a .onion host, or when URLs or signing secret are unset.
	if cfg.readOnly || cfg.onionMode || isOnionURLOrHost(cfg.publicURL) || isOnionURLOrHost(s.baseURL) || isOnionURLOrHost(s.apDomain) {
		return
	}
	secret := strings.TrimSpace(cfg.webhookSecret)
	if secret == "" || len(cfg.webhookURLs) == 0 {
		return
	}

	targets := make([]syndicate.WebhookTarget, 0, len(cfg.webhookURLs))
	seen := make(map[string]bool, len(cfg.webhookURLs))
	for _, rawURL := range cfg.webhookURLs {
		u := strings.TrimSpace(rawURL)
		if u == "" || seen[u] {
			continue
		}
		if _, err := syndicate.ValidateWebhookURL(u, cfg.webhookAllowInsecureLocal); err != nil {
			log.Printf("[openface-webhook] skipping blocked webhook URL %q: %v", syndicate.RedactWebhookURL(u), err)
			continue
		}
		seen[u] = true
		targets = append(targets, syndicate.WebhookTarget{
			URL:    u,
			Secret: secret,
		})
	}
	if len(targets) == 0 {
		return
	}

	dedupPath := strings.TrimSpace(cfg.webhookDedupFile)
	if dedupPath == "" && strings.TrimSpace(cfg.dataDir) != "" {
		dedupPath = filepath.Join(strings.TrimSpace(cfg.dataDir), webhookDedupFilename)
	}
	deduper, err := syndicate.NewBroadcastDeduper(dedupPath)
	if err != nil {
		log.Printf("[openface-webhook] deduper warning (%v); using in-memory deduper", err)
		deduper, _ = syndicate.NewBroadcastDeduper("")
	}

	disp, err := syndicate.NewWebhookDispatcher(syndicate.WebhookDispatcherConfig{
		Targets:            targets,
		DisableOutbound:    false,
		OnionDisabled:      false,
		AllowInsecureLocal: cfg.webhookAllowInsecureLocal,
		Deduper:            deduper,
		HTTPClient:         cfg.webhookHTTPClient,
	})
	if err != nil {
		log.Printf("[openface-webhook] failed to initialize dispatcher: %v", err)
		return
	}
	s.webhooks = disp
	s.webhookEnabled = true
}

func resolveWave2Origins(cfg apiConfig) (baseURL, apDomain, didDomain string) {
	pubRaw := strings.TrimRight(strings.TrimSpace(cfg.publicURL), "/")
	pubHost := ""
	if pubRaw != "" {
		if u, err := url.Parse(pubRaw); err == nil && u.Hostname() != "" {
			pubHost = strings.ToLower(strings.TrimRight(u.Hostname(), "."))
		}
	}

	apDomain = strings.ToLower(strings.TrimRight(strings.TrimSpace(cfg.apDomain), "."))
	if apDomain == "" && pubHost != "" {
		apDomain = pubHost
	}
	if apDomain == "" {
		apDomain = "openface.co"
	}

	didDomain = pubHost
	if didDomain == "" {
		didDomain = apDomain
	}

	if pubRaw != "" {
		baseURL = pubRaw
	} else if strings.HasSuffix(apDomain, ".onion") {
		baseURL = "http://" + apDomain
	} else {
		baseURL = "https://" + apDomain
	}
	return baseURL, apDomain, didDomain
}

func isOnionURLOrHost(raw string) bool {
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

func strongETag(raw []byte) string {
	sum := sha256.Sum256(raw)
	return fmt.Sprintf(`"%s"`, hex.EncodeToString(sum[:16]))
}

func marshalCompactWave2JSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// loadActivityPubPublicKeyPEM reads a PEM public key file and validates that it is a public key
// (never a private key) before wiring it into the public ActivityPub actor document.
func loadActivityPubPublicKeyPEM(path string) (string, error) {
	p := strings.TrimSpace(path)
	if p == "" {
		return "", nil
	}
	fi, err := os.Stat(p)
	if err != nil {
		return "", fmt.Errorf("stat ActivityPub public key file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("ActivityPub public key path %q is not a regular file", p)
	}
	if fi.Size() > maxPublicKeyFileBytes {
		return "", fmt.Errorf("ActivityPub public key file exceeds %d byte safety limit", maxPublicKeyFileBytes)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return "", fmt.Errorf("read ActivityPub public key file: %w", err)
	}
	pemStr := strings.TrimSpace(string(raw))
	if pemStr == "" {
		return "", errors.New("ActivityPub public key file is empty")
	}
	// Strictly validate single-block public key PEM (rejecting multi-block PEMs, PRIVATE markers,
	// and invalid DER) and return ONLY the canonically re-encoded public key block.
	canonPEM, err := syndicate.ValidatePublicKeyPEM(pemStr)
	if err != nil {
		return "", err
	}
	return canonPEM, nil
}

// loadWitnessPrivateKeyFile reads a hex-encoded Ed25519 private key (64-byte full key or 32-byte seed)
// for signing BEP-44 catalog snapshot DHT records on primary writable gateways.
func loadWitnessPrivateKeyFile(path string) (ed25519.PrivateKey, error) {
	p := strings.TrimSpace(path)
	if p == "" {
		return nil, nil
	}
	fi, err := os.Stat(p)
	if err != nil {
		return nil, fmt.Errorf("stat witness key file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("witness key path %q is not a regular file", p)
	}
	if fi.Size() > maxWitnessKeyFileBytes {
		return nil, fmt.Errorf("witness key file exceeds %d byte safety limit", maxWitnessKeyFileBytes)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read witness key file: %w", err)
	}
	hexStr := strings.TrimSpace(string(raw))
	b, err := hex.DecodeString(hexStr)
	if err != nil {
		return nil, fmt.Errorf("decode witness key hex: %w", err)
	}
	var priv ed25519.PrivateKey
	switch len(b) {
	case ed25519.PrivateKeySize:
		priv = ed25519.PrivateKey(b)
		derived := ed25519.NewKeyFromSeed(b[:ed25519.SeedSize])
		if !bytes.Equal(derived[ed25519.SeedSize:], b[ed25519.SeedSize:]) {
			return nil, errors.New("witness private key public suffix does not match seed")
		}
	case ed25519.SeedSize:
		priv = ed25519.NewKeyFromSeed(b)
	default:
		return nil, fmt.Errorf("invalid Ed25519 witness key length %d bytes (expected 32 or 64)", len(b))
	}
	pub := priv.Public().(ed25519.PublicKey)
	if !manifest.ValidateEd25519PublicKey(pub) {
		return nil, errors.New("witness key failed canonical Ed25519 public key validation")
	}
	return priv, nil
}

// parseWebhookURLsCSV parses and validates a comma-separated list of outbound webhook URLs.
func parseWebhookURLsCSV(csv string, allowInsecureLocal bool) ([]string, error) {
	var out []string
	seen := make(map[string]bool)
	for _, raw := range strings.Split(csv, ",") {
		u := strings.TrimSpace(raw)
		if u == "" {
			continue
		}
		if _, err := syndicate.ValidateWebhookURL(u, allowInsecureLocal); err != nil {
			return nil, err
		}
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out, nil
}

// --- ActivityPub & WebFinger Handlers ---

func (s *wave2Service) handleWebFinger(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.wellKnownLimit.allow(clientIP(r, s.cfg)) {
		writeError(w, http.StatusTooManyRequests, "webfinger rate limit exceeded; retry shortly")
		return
	}
	resource := strings.TrimSpace(r.URL.Query().Get("resource"))
	if resource == "" {
		writeError(w, http.StatusBadRequest, "missing required resource query parameter")
		return
	}
	raw, matched, err := syndicate.BuildWebFinger(s.apCfg, resource)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !matched {
		writeError(w, http.StatusNotFound, "webfinger resource not found")
		return
	}
	etag := strongETag(raw)
	w.Header().Set("Content-Type", syndicate.WebFingerContentType)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("ETag", etag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(raw)
	}
}

func (s *wave2Service) handleActivityPubActor(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.apLimit.allow(clientIP(r, s.cfg)) {
		writeError(w, http.StatusTooManyRequests, "activitypub actor rate limit exceeded; retry shortly")
		return
	}
	if s.actorErr != nil {
		writeError(w, http.StatusInternalServerError, s.actorErr.Error())
		return
	}
	w.Header().Set("Content-Type", syndicate.ActivityPubContentType)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("ETag", s.actorETag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, s.actorETag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(s.actorJSON)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(s.actorJSON)
	}
}

func (s *wave2Service) handleActivityPubOutbox(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.apLimit.allow(clientIP(r, s.cfg)) {
		writeError(w, http.StatusTooManyRequests, "activitypub outbox rate limit exceeded; retry shortly")
		return
	}
	page := 0
	if rawPage := strings.TrimSpace(r.URL.Query().Get("page")); rawPage != "" {
		n, err := strconv.Atoi(rawPage)
		if err != nil || n < 1 || n > maxOutboxPageNumber {
			writeError(w, http.StatusBadRequest, "invalid page parameter (expected positive integer)")
			return
		}
		page = n
	}

	cached, err := s.getOrBuildOutbox(page)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", syndicate.ActivityPubContentType)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "public, max-age=60")
	w.Header().Set("ETag", cached.etag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, cached.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(cached.body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(cached.body)
	}
}

func outboxPageSize(cfg syndicate.ActivityPubConfig) int {
	n := cfg.MaxOutboxItems
	if n <= 0 {
		n = syndicate.DefaultActivityPubOutboxItems
	}
	if n > 200 {
		n = 200
	}
	return n
}

func outboxEntryPublishedTime(e catalog.Entry) time.Time {
	if !e.UpdatedAt.IsZero() {
		return e.UpdatedAt.UTC()
	}
	if !e.Manifest.CreatedAt.IsZero() {
		return e.Manifest.CreatedAt.UTC()
	}
	return time.Unix(0, 0).UTC()
}

func isEligibleOutboxEntry(e catalog.Entry) bool {
	if strings.Trim(strings.TrimSpace(e.Manifest.RepoID), "/") == "" {
		return false
	}
	ih2 := strings.ToLower(strings.TrimSpace(e.Manifest.InfoHashV2))
	if !isHex64(ih2) {
		return false
	}
	if !e.HasTorrentBlob && e.Manifest.VerifiedWitnessCount() == 0 {
		return false
	}
	isRescued := catalog.IsRescuedUpstream(e.UpstreamStatus)
	if e.Manifest.Tier != 0 && !isRescued {
		return false
	}
	if e.Manifest.HasInvalidAttestation() {
		return false
	}
	return true
}

func listEligibleOutboxEntries(store *catalog.Store) []catalog.Entry {
	if store == nil {
		return nil
	}
	verified := listVerifiedCatalogEntries(store)
	eligible := make([]catalog.Entry, 0, len(verified))
	for _, e := range verified {
		if isEligibleOutboxEntry(e) {
			eligible = append(eligible, e)
		}
	}
	sort.Slice(eligible, func(i, j int) bool {
		tI := outboxEntryPublishedTime(eligible[i])
		tJ := outboxEntryPublishedTime(eligible[j])
		if !tI.Equal(tJ) {
			return tI.After(tJ)
		}
		rI := catalog.IsRescuedUpstream(eligible[i].UpstreamStatus)
		rJ := catalog.IsRescuedUpstream(eligible[j].UpstreamStatus)
		if rI != rJ {
			return rI
		}
		if eligible[i].Manifest.RepoID != eligible[j].Manifest.RepoID {
			return eligible[i].Manifest.RepoID < eligible[j].Manifest.RepoID
		}
		if eligible[i].Manifest.Subset != eligible[j].Manifest.Subset {
			return eligible[i].Manifest.Subset < eligible[j].Manifest.Subset
		}
		return strings.ToLower(eligible[i].Manifest.InfoHashV2) < strings.ToLower(eligible[j].Manifest.InfoHashV2)
	})
	return eligible
}

func buildEmptyOutboxPage(baseURL string, total, totalPages, page int) ([]byte, error) {
	outboxID := strings.TrimRight(strings.TrimSpace(baseURL), "/") + "/ap/outbox"
	pageDoc := map[string]any{
		"@context":     "https://www.w3.org/ns/activitystreams",
		"id":           fmt.Sprintf("%s?page=%d", outboxID, page),
		"type":         "OrderedCollectionPage",
		"partOf":       outboxID,
		"totalItems":   total,
		"orderedItems": []map[string]any{},
	}
	if page > 1 && totalPages > 0 {
		prevPage := page - 1
		if prevPage > totalPages {
			prevPage = totalPages
		}
		pageDoc["prev"] = fmt.Sprintf("%s?page=%d", outboxID, prevPage)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(pageDoc); err != nil {
		return nil, fmt.Errorf("activitypub: marshal empty outbox page: %w", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func (s *wave2Service) getOrBuildOutboxEntries(ver uint64) outboxEntriesCache {
	s.outboxMu.Lock()
	if s.outboxEntriesCached != nil && s.outboxEntriesCached.ver == ver {
		cached := *s.outboxEntriesCached
		s.outboxMu.Unlock()
		return cached
	}
	if s.outboxEntriesFlight == nil {
		s.outboxEntriesFlight = make(map[uint64]*outboxEntriesInflight)
	}
	if flight, ok := s.outboxEntriesFlight[ver]; ok {
		s.outboxMu.Unlock()
		<-flight.done
		return flight.val
	}
	flight := &outboxEntriesInflight{done: make(chan struct{})}
	s.outboxEntriesFlight[ver] = flight
	s.outboxMu.Unlock()

	var (
		built     outboxEntriesCache
		completed bool
	)
	defer func() {
		s.outboxMu.Lock()
		if s.outboxEntriesFlight[ver] == flight {
			delete(s.outboxEntriesFlight, ver)
		}
		if completed {
			flight.val = built
			if s.outboxEntriesCached == nil || ver >= s.outboxEntriesCached.ver {
				cp := built
				s.outboxEntriesCached = &cp
			}
		}
		close(flight.done)
		s.outboxMu.Unlock()
	}()

	s.outboxScanCount.Add(1)
	eligible := listEligibleOutboxEntries(s.store)
	pageSize := outboxPageSize(s.apCfg)
	totalPages := 0
	if len(eligible) > 0 {
		totalPages = (len(eligible) + pageSize - 1) / pageSize
	}
	built = outboxEntriesCache{
		ver:        ver,
		entries:    eligible,
		totalPages: totalPages,
	}
	completed = true
	return built
}

func (s *wave2Service) storeOutboxPageLocked(page int, val cachedOutboxPage) {
	if s.outboxCache == nil {
		s.outboxCache = make(map[int]cachedOutboxPage)
		s.outboxCacheOrder = nil
	}
	if _, exists := s.outboxCache[page]; exists {
		s.outboxCache[page] = val
		return
	}
	for len(s.outboxCache) >= maxOutboxCachePages {
		evicted := false
		// Prefer evicting the oldest cached page other than root (0) and first page (1).
		for idx, p := range s.outboxCacheOrder {
			if p == 0 || p == 1 {
				continue
			}
			delete(s.outboxCache, p)
			s.outboxCacheOrder = append(s.outboxCacheOrder[:idx], s.outboxCacheOrder[idx+1:]...)
			evicted = true
			break
		}
		if !evicted && len(s.outboxCacheOrder) > 0 {
			p := s.outboxCacheOrder[0]
			delete(s.outboxCache, p)
			s.outboxCacheOrder = s.outboxCacheOrder[1:]
			evicted = true
		}
		if !evicted {
			for p := range s.outboxCache {
				if p == 0 || p == 1 {
					continue
				}
				delete(s.outboxCache, p)
				evicted = true
				break
			}
		}
		if !evicted {
			for p := range s.outboxCache {
				delete(s.outboxCache, p)
				break
			}
		}
	}
	s.outboxCache[page] = val
	s.outboxCacheOrder = append(s.outboxCacheOrder, page)
}

func (s *wave2Service) getOrBuildOutbox(page int) (cachedOutboxPage, error) {
	ver := s.store.CatalogVersion()

	s.outboxMu.Lock()
	if s.outboxVer == ver {
		if hit, ok := s.outboxCache[page]; ok {
			s.outboxMu.Unlock()
			return hit, nil
		}
	}
	s.outboxMu.Unlock()

	ec := s.getOrBuildOutboxEntries(ver)
	inRange := page == 0 || page <= ec.totalPages
	if !inRange {
		// Out-of-range page (e.g. ?page=50001..50100): return a clean empty OrderedCollectionPage
		// in O(1) without rescanning the catalog or polluting/evicting outboxCache slots.
		if s.actorErr != nil {
			return cachedOutboxPage{}, s.actorErr
		}
		body, err := buildEmptyOutboxPage(s.baseURL, len(ec.entries), ec.totalPages, page)
		if err != nil {
			return cachedOutboxPage{}, err
		}
		return cachedOutboxPage{
			body: body,
			etag: strongETag(body),
		}, nil
	}

	key := outboxCacheKey{ver: ver, page: page}
	s.outboxMu.Lock()
	if s.outboxVer == ver {
		if hit, ok := s.outboxCache[page]; ok {
			s.outboxMu.Unlock()
			return hit, nil
		}
	}
	if flight, ok := s.outboxFlight[key]; ok {
		s.outboxMu.Unlock()
		<-flight.done
		return flight.val, flight.err
	}
	flight := &outboxInflight{done: make(chan struct{})}
	s.outboxFlight[key] = flight
	s.outboxMu.Unlock()

	var (
		val       cachedOutboxPage
		err       error
		completed bool
	)
	defer func() {
		s.outboxMu.Lock()
		if s.outboxFlight[key] == flight {
			delete(s.outboxFlight, key)
		}
		if !completed && err == nil {
			err = fmt.Errorf("activitypub outbox build aborted")
		}
		flight.val = val
		flight.err = err
		if completed && err == nil && ver >= s.outboxVer {
			if ver > s.outboxVer || s.outboxCache == nil {
				s.outboxVer = ver
				s.outboxCache = make(map[int]cachedOutboxPage)
				s.outboxCacheOrder = nil
			}
			s.storeOutboxPageLocked(page, val)
		}
		close(flight.done)
		s.outboxMu.Unlock()
	}()

	var body []byte
	body, err = syndicate.BuildOutboxCollection(s.apCfg, ec.entries, page)
	if err == nil {
		val = cachedOutboxPage{
			body: body,
			etag: strongETag(body),
		}
	}
	completed = true
	return val, err
}

func (s *wave2Service) handleActivityPubInbox(w http.ResponseWriter, r *http.Request) {
	if !s.inboxLimit.allow(clientIP(r, s.cfg)) {
		writeError(w, http.StatusTooManyRequests, "activitypub inbox rate limit exceeded; retry shortly")
		return
	}
	syndicate.HandleActivityPubReadOnlyInbox(w, r)
}

// --- AT Protocol / Bluesky DID Document Handler ---

func (s *wave2Service) handleWellKnownDID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.wellKnownLimit.allow(clientIP(r, s.cfg)) {
		writeError(w, http.StatusTooManyRequests, "did.json rate limit exceeded; retry shortly")
		return
	}
	if s.didDisabled {
		writeError(w, http.StatusNotFound, "did.json is not served on loopback development URLs")
		return
	}
	if s.didErr != nil {
		writeError(w, http.StatusInternalServerError, s.didErr.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("ETag", s.didETag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, s.didETag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(s.didJSON)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(s.didJSON)
	}
}

// --- BEP-44 Catalog Snapshot Torrent Handlers ---

func listVerifiedCatalogEntries(store *catalog.Store) []catalog.Entry {
	if store == nil {
		return nil
	}
	ptrs := store.Search(catalog.QueryFilters{
		Status: "verified",
		Tier:   -1,
	})
	out := make([]catalog.Entry, 0, len(ptrs))
	for _, p := range ptrs {
		if p != nil {
			out = append(out, *p)
		}
	}
	return out
}

// SetUpstreamCatalogBundle caches a verified upstream pre-signed catalog snapshot bundle
// (catalog.torrent, catalog.jsonl.gz, and optional witness-signed BEP-44 DHTRecord) so a
// keyless read-only mirror serves the exact upstream swarm InfoHashV2 and signed DHT record.
func (s *wave2Service) SetUpstreamCatalogBundle(bundle *syndicate.CatalogSnapshotBundle) {
	if s == nil {
		return
	}
	if bundle == nil {
		s.bundleMu.Lock()
		s.upstreamBundle = nil
		s.bundleMu.Unlock()
		return
	}
	ih2 := strings.ToLower(strings.TrimSpace(bundle.InfoHashV2))
	if !isHex64(ih2) || len(bundle.TorrentBytes) == 0 || len(bundle.CatalogGZ) == 0 {
		return
	}
	ih1 := strings.ToLower(strings.TrimSpace(bundle.InfoHashV1))
	if ih1 != "" && !isHex40(ih1) {
		return
	}
	var dhtRec *dhtkeep.Record
	if bundle.DHTRecord != nil {
		verifyKeys := s.cfg.trustedWitnesses
		if len(verifyKeys) == 0 {
			verifyKeys = map[string]bool{bundle.DHTRecord.PublicKeyHex: true}
		}
		payload, _, err := syndicate.VerifyCatalogDHTRecord(bundle.DHTRecord, verifyKeys)
		if err != nil || !strings.EqualFold(payload.InfoHashV2, ih2) {
			return
		}
		cp := *bundle.DHTRecord
		dhtRec = &cp
	}
	bundleCopy := &syndicate.CatalogSnapshotBundle{
		CatalogGZ:    append([]byte(nil), bundle.CatalogGZ...),
		TorrentBytes: append([]byte(nil), bundle.TorrentBytes...),
		InfoHashV1:   ih1,
		InfoHashV2:   ih2,
		MagnetURI:    strings.TrimSpace(bundle.MagnetURI),
		DHTRecord:    dhtRec,
		EntryCount:   bundle.EntryCount,
		GeneratedAt:  bundle.GeneratedAt.UTC(),
	}
	resp := catalogDHTResponse{
		Salt:        syndicate.CatalogDHTSalt,
		InfoHashV1:  bundleCopy.InfoHashV1,
		InfoHashV2:  bundleCopy.InfoHashV2,
		MagnetURI:   bundleCopy.MagnetURI,
		TorrentURL:  s.baseURL + "/api/v1/snapshot/catalog.torrent",
		EntryCount:  bundleCopy.EntryCount,
		GeneratedAt: bundleCopy.GeneratedAt,
		Signed:      bundleCopy.DHTRecord != nil,
		DHTRecord:   bundleCopy.DHTRecord,
	}
	dhtJSON, err := marshalCompactWave2JSON(resp)
	if err != nil {
		return
	}
	cached := &cachedCatalogBundle{
		bundle:      bundleCopy,
		dhtJSON:     dhtJSON,
		dhtETag:     strongETag(dhtJSON),
		torrentETag: fmt.Sprintf(`"%s"`, ih2),
		gzETag:      strongETag(bundleCopy.CatalogGZ),
	}
	s.bundleMu.Lock()
	s.upstreamBundle = cached
	s.bundleMu.Unlock()
}

func (s *wave2Service) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *wave2Service) getOrBuildCatalogBundle() (*cachedCatalogBundle, error) {
	s.bundleMu.Lock()
	if s.upstreamBundle != nil {
		cached := s.upstreamBundle
		s.bundleMu.Unlock()
		return cached, nil
	}
	s.bundleMu.Unlock()

	ver := s.store.CatalogVersion()
	now := s.now()

	s.bundleMu.Lock()
	if s.upstreamBundle != nil {
		cached := s.upstreamBundle
		s.bundleMu.Unlock()
		return cached, nil
	}
	if s.bundleCache != nil {
		if s.bundleCache.ver == ver {
			cached := s.bundleCache
			s.bundleMu.Unlock()
			return cached, nil
		}
		if s.cfg.catalogSnapshotInterval > 0 && !s.bundleCache.builtAt.IsZero() && now.Sub(s.bundleCache.builtAt) < s.cfg.catalogSnapshotInterval {
			cached := s.bundleCache
			s.bundleMu.Unlock()
			return cached, nil
		}
	}
	if flight, ok := s.bundleFlight[ver]; ok {
		s.bundleMu.Unlock()
		<-flight.done
		return flight.val, flight.err
	}
	flight := &bundleInflight{done: make(chan struct{})}
	s.bundleFlight[ver] = flight
	prevCache := s.bundleCache

	var priv ed25519.PrivateKey
	var seq int64
	if len(s.cfg.witnessPrivKey) == ed25519.PrivateKeySize && !s.cfg.readOnly {
		priv = s.cfg.witnessPrivKey
		seq = now.Unix()
		if seq <= s.bundleLastSeq {
			seq = s.bundleLastSeq + 1
		}
		s.bundleLastSeq = seq
	}
	s.bundleMu.Unlock()

	var (
		built     *cachedCatalogBundle
		err       error
		completed bool
	)
	defer func() {
		s.bundleMu.Lock()
		if s.bundleFlight[ver] == flight {
			delete(s.bundleFlight, ver)
		}
		if !completed && err == nil {
			err = fmt.Errorf("catalog snapshot bundle build aborted")
		}
		flight.val = built
		flight.err = err
		if completed && err == nil && built != nil {
			if s.bundleCache == nil || ver >= s.bundleCache.ver {
				s.bundleCache = built
			}
		}
		close(flight.done)
		s.bundleMu.Unlock()
	}()

	entries := listVerifiedCatalogEntries(s.store)
	if len(entries) == 0 {
		err = errNoVerifiedCatalogEntries
	} else {
		var bundle *syndicate.CatalogSnapshotBundle
		bundle, err = syndicate.BuildCatalogTorrentBundle(entries, s.baseURL, priv, seq, now)
		if err == nil {
			gzHash := sha256.Sum256(bundle.CatalogGZ)
			// If canonical catalog.jsonl.gz bytes are identical to the previous bundle (e.g.
			// CatalogVersion bumped only from upstream drift metadata), reuse the exact prior
			// torrent, infohash, and signed DHT record so seeders experience zero swarm churn.
			if prevCache != nil && prevCache.bundle != nil && prevCache.gzSHA256 == gzHash && prevCache.bundle.EntryCount == bundle.EntryCount {
				reused := *prevCache
				reused.ver = ver
				reused.builtAt = now
				built = &reused
			} else {
				// On a keyless read-only mirror, attach a verified pre-signed BEP-44 catalog DHT
				// record if one was provided and matches this snapshot's exact InfoHashV2.
				if bundle.DHTRecord == nil && s.cfg.presignedCatalogDHT != nil {
					if rec := s.matchingPresignedCatalogDHT(bundle.InfoHashV2); rec != nil {
						bundle.DHTRecord = rec
					}
				}
				resp := catalogDHTResponse{
					Salt:        syndicate.CatalogDHTSalt,
					InfoHashV1:  bundle.InfoHashV1,
					InfoHashV2:  bundle.InfoHashV2,
					MagnetURI:   bundle.MagnetURI,
					TorrentURL:  s.baseURL + "/api/v1/snapshot/catalog.torrent",
					EntryCount:  bundle.EntryCount,
					GeneratedAt: bundle.GeneratedAt,
					Signed:      bundle.DHTRecord != nil,
					DHTRecord:   bundle.DHTRecord,
				}
				var dhtJSON []byte
				dhtJSON, err = marshalCompactWave2JSON(resp)
				if err == nil {
					built = &cachedCatalogBundle{
						ver:         ver,
						builtAt:     now,
						gzSHA256:    gzHash,
						bundle:      bundle,
						dhtJSON:     dhtJSON,
						dhtETag:     strongETag(dhtJSON),
						torrentETag: fmt.Sprintf(`"%s"`, bundle.InfoHashV2),
						gzETag:      strongETag(bundle.CatalogGZ),
					}
					s.bundleBuildCount.Add(1)
				}
			}
		}
	}
	completed = true
	return built, err
}

func (s *wave2Service) matchingPresignedCatalogDHT(wantInfoHashV2 string) *dhtkeep.Record {
	rec := s.cfg.presignedCatalogDHT
	if rec == nil || len(s.cfg.trustedWitnesses) == 0 {
		return nil
	}
	payload, _, err := syndicate.VerifyCatalogDHTRecord(rec, s.cfg.trustedWitnesses)
	if err != nil || !strings.EqualFold(payload.InfoHashV2, wantInfoHashV2) {
		return nil
	}
	cp := *rec
	return &cp
}

// catalogDHTRecord retrieves the current cached or freshly built signed BEP-44 catalog
// snapshot DHT record (salt "openface:catalog:latest") for periodic Mainline DHT republishing.
// Returns nil when outbound clearnet Tor isolation is active, when unsigned, or when no
// verified catalog entries exist.
func (s *wave2Service) catalogDHTRecord() *dhtkeep.Record {
	if s == nil || s.store == nil {
		return nil
	}
	if s.cfg.onionMode || isOnionURLOrHost(s.cfg.publicURL) || isOnionURLOrHost(s.baseURL) || isOnionURLOrHost(s.apDomain) {
		return nil
	}
	cached, err := s.getOrBuildCatalogBundle()
	if err != nil || cached == nil || cached.bundle == nil || cached.bundle.DHTRecord == nil {
		return nil
	}
	rec := cached.bundle.DHTRecord
	if _, _, verr := syndicate.VerifyCatalogDHTRecord(rec, map[string]bool{rec.PublicKeyHex: true}); verr != nil {
		return nil
	}
	if _, _, verr := rec.VerifySelf(nil); verr != nil {
		return nil
	}
	cp := *rec
	return &cp
}

func (s *wave2Service) handleDHTCatalog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.snapshotLimit.allow(clientIP(r, s.cfg)) {
		writeError(w, http.StatusTooManyRequests, "dht catalog rate limit exceeded; retry shortly")
		return
	}
	cached, err := s.getOrBuildCatalogBundle()
	if err != nil {
		if errors.Is(err, errNoVerifiedCatalogEntries) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=60")
	w.Header().Set("ETag", cached.dhtETag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, cached.dhtETag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(cached.dhtJSON)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(cached.dhtJSON)
	}
}

func (s *wave2Service) handleCatalogSnapshotTorrent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.snapshotLimit.allow(clientIP(r, s.cfg)) {
		writeError(w, http.StatusTooManyRequests, "snapshot torrent rate limit exceeded; retry shortly")
		return
	}
	cached, err := s.getOrBuildCatalogBundle()
	if err != nil {
		if errors.Is(err, errNoVerifiedCatalogEntries) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	raw := cached.bundle.TorrentBytes
	w.Header().Set("Content-Type", "application/x-bittorrent")
	w.Header().Set("Content-Disposition", `attachment; filename="openface-catalog-snapshot.torrent"`)
	w.Header().Set("Cache-Control", "public, max-age=60")
	w.Header().Set("ETag", cached.torrentETag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, cached.torrentETag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(raw)
	}
}

// handleCatalogSnapshotGZ serves the deterministic gzipped catalog payload backing
// the catalog snapshot torrent's embedded BEP-19 WebSeed URL.
func (s *wave2Service) handleCatalogSnapshotGZ(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.snapshotLimit.allow(clientIP(r, s.cfg)) {
		writeError(w, http.StatusTooManyRequests, "snapshot download rate limit exceeded; retry shortly")
		return
	}
	cached, err := s.getOrBuildCatalogBundle()
	if err != nil {
		if errors.Is(err, errNoVerifiedCatalogEntries) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	raw := cached.bundle.CatalogGZ
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="catalog.jsonl.gz"`)
	w.Header().Set("Cache-Control", "public, max-age=60")
	w.Header().Set("ETag", cached.gzETag)
	http.ServeContent(w, r, syndicate.CatalogSnapshotFilename, cached.bundle.GeneratedAt, bytes.NewReader(raw))
}

// --- Signed Outbound Webhooks ---

func (s *wave2Service) NotifyArchiveVerified(entry catalog.Entry) {
	if s == nil || !s.webhookEnabled || s.webhooks == nil {
		return
	}
	if !entry.HasTorrentBlob || entry.Manifest.Tier != 0 {
		return
	}
	s.enqueueWebhook(syndicate.WebhookEventArchiveVerified, entry)
}

func (s *wave2Service) NotifyArchiveRescued(entry catalog.Entry) {
	if s == nil || !s.webhookEnabled || s.webhooks == nil {
		return
	}
	if !entry.HasTorrentBlob || !catalog.IsRescuedUpstream(entry.UpstreamStatus) {
		return
	}
	s.enqueueWebhook(syndicate.WebhookEventArchiveRescued, entry)
}

func (s *wave2Service) enqueueWebhook(eventType string, entry catalog.Entry) {
	if s == nil || !s.webhookEnabled || s.webhooks == nil {
		return
	}
	ev, err := syndicate.BuildWebhookEvent(eventType, entry, s.baseURL, time.Now().UTC())
	if err != nil {
		log.Printf("[openface-webhook] failed to build %s event for %s: %v", eventType, entry.Manifest.RepoID, err)
		return
	}
	s.webhookInflightMu.Lock()
	if s.webhookClosed || s.ctx.Err() != nil {
		s.webhookInflightMu.Unlock()
		return
	}
	if s.webhookInflight == nil {
		s.webhookInflight = make(map[string]struct{})
	}
	if _, busy := s.webhookInflight[ev.EventID]; busy {
		s.webhookInflightMu.Unlock()
		return
	}
	if s.webhookPending.Add(1) > maxWebhookPending {
		s.webhookPending.Add(-1)
		s.webhookInflightMu.Unlock()
		log.Printf("[openface-webhook] queue saturated (%d pending); dropping %s for %s", maxWebhookPending, eventType, ev.RepoID)
		return
	}
	s.webhookInflight[ev.EventID] = struct{}{}
	s.webhookWG.Add(1)
	s.webhookInflightMu.Unlock()
	go func() {
		defer s.webhookWG.Done()
		defer s.webhookPending.Add(-1)
		defer func() {
			s.webhookInflightMu.Lock()
			delete(s.webhookInflight, ev.EventID)
			s.webhookInflightMu.Unlock()
		}()

		select {
		case s.webhookSem <- struct{}{}:
			defer func() { <-s.webhookSem }()
		case <-s.ctx.Done():
			return
		}

		dctx, cancel := context.WithTimeout(s.ctx, webhookDispatchTimeout)
		defer cancel()

		results, derr := s.webhooks.Dispatch(dctx, ev)
		if derr != nil {
			log.Printf("[openface-webhook] dispatch %s (%s) completed with error(s): %v", ev.Event, ev.RepoID, derr)
			return
		}
		delivered := 0
		for _, res := range results {
			if res.Delivered && !res.Skipped {
				delivered++
			}
		}
		if delivered > 0 {
			log.Printf("[openface-webhook] delivered %s for %s (%s) to %d target(s)", ev.Event, ev.RepoID, ev.EventID, delivered)
		}
	}()
}

// WaitWebhooks closes further webhook enqueues and blocks until all in-flight asynchronous
// webhook deliveries finish, preventing WaitGroup Add/Wait races during graceful shutdown.
func (s *wave2Service) WaitWebhooks() {
	if s == nil {
		return
	}
	s.webhookInflightMu.Lock()
	s.webhookClosed = true
	s.webhookInflightMu.Unlock()
	s.webhookWG.Wait()
}
