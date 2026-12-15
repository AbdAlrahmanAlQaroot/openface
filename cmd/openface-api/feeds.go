package main

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

const (
	feedDefaultLimit      = 50
	feedMaxLimit          = 200
	feedCacheMaxSize      = 128
	feedHeartbeatCooldown = 30 * time.Second
	maxFeedQueryBytes     = 256
	maxFeedOffset         = 1_000_000
	maxFeedOrgs           = catalog.MaxOrgFilterEntries
	jsonFeedSpecVersion   = "https://jsonfeed.org/version/1.1"

	torznabCatOtherAI  = "8000"
	torznabCatModels   = "8010"
	torznabCatDatasets = "8020"
)

// Torznab capabilities XML structs (?t=caps).
type torznabCapsDoc struct {
	XMLName    xml.Name          `xml:"caps"`
	Server     torznabCapsServer `xml:"server"`
	Limits     torznabCapsLimits `xml:"limits"`
	Searching  torznabSearching  `xml:"searching"`
	Categories torznabCategories `xml:"categories"`
}

type torznabCapsServer struct {
	Version   string `xml:"version,attr"`
	Title     string `xml:"title,attr"`
	Strapline string `xml:"strapline,attr"`
	URL       string `xml:"url,attr"`
}

type torznabCapsLimits struct {
	Max     int `xml:"max,attr"`
	Default int `xml:"default,attr"`
}

type torznabSearching struct {
	Search   torznabSearchCap `xml:"search"`
	TVSearch torznabSearchCap `xml:"tv-search"`
}

type torznabSearchCap struct {
	Available       string `xml:"available,attr"`
	SupportedParams string `xml:"supportedParams,attr"`
}

type torznabCategories struct {
	Category []torznabCategory `xml:"category"`
}

type torznabCategory struct {
	ID      string             `xml:"id,attr"`
	Name    string             `xml:"name,attr"`
	Subcats []torznabSubcat    `xml:"subcat,omitempty"`
}

type torznabSubcat struct {
	ID   string `xml:"id,attr"`
	Name string `xml:"name,attr"`
}

type torznabErrorDoc struct {
	XMLName     xml.Name `xml:"error"`
	Code        int      `xml:"code,attr"`
	Description string   `xml:"description,attr"`
}

// RSS 2.0 + Torznab feed XML structs.
type rssDocument struct {
	XMLName      xml.Name   `xml:"rss"`
	Version      string     `xml:"version,attr"`
	XmlnsAtom    string     `xml:"xmlns:atom,attr"`
	XmlnsTorznab string     `xml:"xmlns:torznab,attr"`
	Channel      rssChannel `xml:"channel"`
}

type rssChannel struct {
	Title       string           `xml:"title"`
	Description string           `xml:"description"`
	Link        string           `xml:"link"`
	AtomLink    *rssAtomLink     `xml:"atom:link,omitempty"`
	Response    *torznabResponse `xml:"torznab:response,omitempty"`
	Items       []rssItem        `xml:"item"`
}

type rssAtomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
}

type torznabResponse struct {
	Offset int `xml:"offset,attr"`
	Total  int `xml:"total,attr"`
}

type rssItem struct {
	Title       string        `xml:"title"`
	GUID        rssGUID       `xml:"guid"`
	Link        string        `xml:"link"`
	PubDate     string        `xml:"pubDate"`
	Description string        `xml:"description"`
	Enclosure   rssEnclosure  `xml:"enclosure"`
	Attrs       []torznabAttr `xml:"torznab:attr"`
}

type rssGUID struct {
	IsPermaLink bool   `xml:"isPermaLink,attr"`
	Value       string `xml:",chardata"`
}

type rssEnclosure struct {
	URL    string `xml:"url,attr"`
	Length int64  `xml:"length,attr"`
	Type   string `xml:"type,attr"`
}

type torznabAttr struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

type feedCacheKey struct {
	catalogVer   uint64
	kind         string
	scheme       string
	host         string
	query        string
	repoType     string
	tier         int
	officialOnly bool
	rescuedOnly  bool
	safeOnly     bool
	format       string
	orgs         string
	limit        int
	offset       int
}

type feedInflight struct {
	done chan struct{}
	val  feedCacheValue
	err  error
}

type feedCacheValue struct {
	body    []byte
	etag    string
	hbVer   uint64
	builtAt time.Time
}

type feedCacheEntry struct {
	key feedCacheKey
	val feedCacheValue
}

// feedLRUCache caches rendered RSS/Torznab XML payloads keyed by (catalogVersion, canonicalQueryKey).
type feedLRUCache struct {
	mu      sync.Mutex
	maxSize int
	ll      *list.List
	items   map[feedCacheKey]*list.Element
}

func newFeedLRUCache(maxSize int) *feedLRUCache {
	if maxSize <= 0 {
		maxSize = feedCacheMaxSize
	}
	return &feedLRUCache{
		maxSize: maxSize,
		ll:      list.New(),
		items:   make(map[feedCacheKey]*list.Element, maxSize),
	}
}

func (c *feedLRUCache) get(key feedCacheKey) (feedCacheValue, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		return el.Value.(*feedCacheEntry).val, true
	}
	return feedCacheValue{}, false
}

func (c *feedLRUCache) put(key feedCacheKey, val feedCacheValue) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		el.Value.(*feedCacheEntry).val = val
		c.ll.MoveToFront(el)
		return
	}
	el := c.ll.PushFront(&feedCacheEntry{key: key, val: val})
	c.items[key] = el
	for c.ll.Len() > c.maxSize {
		back := c.ll.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*feedCacheEntry)
		c.ll.Remove(back)
		delete(c.items, ent.key)
	}
}

type feedService struct {
	store    *catalog.Store
	cfg      apiConfig
	limiter  *rateLimiter
	cache    *feedLRUCache
	sfMu     sync.Mutex
	inflight map[feedCacheKey]*feedInflight
}

func newFeedService(store *catalog.Store, cfg apiConfig) *feedService {
	return &feedService{
		store:    store,
		cfg:      cfg,
		limiter:  newRateLimiter(120, time.Minute),
		cache:    newFeedLRUCache(feedCacheMaxSize),
		inflight: make(map[feedCacheKey]*feedInflight),
	}
}

type feedFormatKind int

const (
	feedKindRSS feedFormatKind = iota
	feedKindTorznab
	feedKindJSON
)

func (f *feedService) handleRSS(w http.ResponseWriter, r *http.Request) {
	f.serveFeed(w, r, feedKindRSS)
}

func (f *feedService) handleTorznab(w http.ResponseWriter, r *http.Request) {
	f.serveFeed(w, r, feedKindTorznab)
}

func (f *feedService) handleJSONFeed(w http.ResponseWriter, r *http.Request) {
	f.serveFeed(w, r, feedKindJSON)
}

func (f *feedService) serveFeed(w http.ResponseWriter, r *http.Request, kind feedFormatKind) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !f.limiter.allow(clientIP(r, f.cfg)) {
		writeError(w, http.StatusTooManyRequests, "feed rate limit exceeded; retry shortly")
		return
	}

	baseScheme, baseHost, baseURL, hostPinned := resolveFeedAndSEOOrigin(r, f.cfg)
	q := r.URL.Query()
	isTorznab := kind == feedKindTorznab

	if isTorznab {
		fn := strings.ToLower(strings.TrimSpace(q.Get("t")))
		switch fn {
		case "caps":
			f.serveCaps(w, r, baseScheme, baseHost, baseURL, hostPinned)
			return
		case "", "search", "tvsearch":
			// Standard Torznab search feed (tvsearch alias for Prowlarr compatibility).
		default:
			raw, err := marshalXMLDoc(torznabErrorDoc{
				Code:        202,
				Description: "No such function",
			})
			if err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			if !hostPinned {
				w.Header().Set("Vary", "Host")
			}
			w.WriteHeader(http.StatusBadRequest)
			if r.Method != http.MethodHead {
				_, _ = w.Write(raw)
			}
			return
		}
	}

	queryStr := truncateUTF8Bytes(strings.TrimSpace(q.Get("q")), maxFeedQueryBytes)
	repoType := strings.ToLower(strings.TrimSpace(q.Get("type")))
	if repoType != "model" && repoType != "dataset" {
		repoType = ""
	}
	if repoType == "" && isTorznab {
		repoType = repoTypeFromTorznabCat(q.Get("cat"))
	}

	tier := -1
	if ts := strings.TrimSpace(q.Get("tier")); ts != "" {
		if v, err := strconv.Atoi(ts); err == nil && v >= 0 && v <= 2 {
			tier = v
		}
	}
	officialOnly := isTruthyQuery(q.Get("official"))
	rescuedOnly := isTruthyQuery(q.Get("rescued")) || strings.EqualFold(strings.TrimSpace(q.Get("status")), "rescued")
	safeOnly := isTruthyQuery(q.Get("safe"))
	format := normalizeFeedFormat(q.Get("format"))
	orgsCanonical := parseFeedOrgsCSV(q.Get("org"))

	limit := feedDefaultLimit
	if ls := strings.TrimSpace(q.Get("limit")); ls != "" {
		if v, err := strconv.Atoi(ls); err == nil && v > 0 {
			if v > feedMaxLimit {
				v = feedMaxLimit
			}
			limit = v
		}
	}
	offset := 0
	if osStr := strings.TrimSpace(q.Get("offset")); osStr != "" {
		if v, err := strconv.Atoi(osStr); err == nil && v >= 0 {
			if v > maxFeedOffset {
				v = maxFeedOffset
			}
			offset = v
		}
	}

	selfPath := "/api/v1/rss"
	switch kind {
	case feedKindTorznab:
		selfPath = "/api/v1/torznab"
	case feedKindJSON:
		if r.URL.Path == "/feed.json" {
			selfPath = "/feed.json"
		} else {
			selfPath = "/api/v1/feed.json"
		}
	default:
		switch r.URL.Path {
		case "/feed.xml", "/api/v1/feed.xml":
			selfPath = r.URL.Path
		}
	}

	catVer := f.store.CatalogVersion()
	curHBVer := f.store.HeartbeatVersion()
	cacheKey := feedCacheKey{
		catalogVer:   catVer,
		kind:         selfPath,
		scheme:       baseScheme,
		host:         baseHost,
		query:        strings.ToLower(queryStr),
		repoType:     repoType,
		tier:         tier,
		officialOnly: officialOnly,
		rescuedOnly:  rescuedOnly,
		safeOnly:     safeOnly,
		format:       format,
		orgs:         orgsCanonical,
		limit:        limit,
		offset:       offset,
	}

	val, err := f.getOrBuildFeed(cacheKey, curHBVer, func() (feedCacheValue, error) {
		health := ""
		if rescuedOnly {
			health = "rescued"
		}
		sortBy := "recent"
		if queryStr != "" {
			sortBy = "relevance"
		}
		hbVer := f.store.HeartbeatVersion()
		page := f.store.SearchPaginated(catalog.QueryFilters{
			Query:        queryStr,
			RepoType:     repoType,
			Tier:         tier,
			Health:       health,
			Org:          orgsCanonical,
			Format:       format,
			VerifiedOnly: true,
			OfficialOnly: officialOnly,
			SafeOnly:     safeOnly,
			Slim:         true,
			SortBy:       sortBy,
			Limit:        limit,
			Offset:       offset,
		})
		var body []byte
		var berr error
		if kind == feedKindJSON {
			body, berr = buildJSONFeed(page, baseURL, selfPath)
		} else {
			body, berr = buildFeedXML(page, baseURL, selfPath, offset)
		}
		if berr != nil {
			return feedCacheValue{}, berr
		}
		sum := sha256.Sum256(body)
		return feedCacheValue{
			body:    body,
			etag:    `W/"` + hex.EncodeToString(sum[:16]) + `"`,
			hbVer:   hbVer,
			builtAt: time.Now(),
		}, nil
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if kind == feedKindJSON {
		w.Header().Set("Content-Type", "application/feed+json; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
	}
	w.Header().Set("Cache-Control", "public, max-age=60")
	if !hostPinned {
		w.Header().Set("Vary", "Host")
	}
	w.Header().Set("ETag", val.etag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, val.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(val.body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(val.body)
	}
}

func (f *feedService) getOrBuildFeed(key feedCacheKey, curHBVer uint64, build func() (feedCacheValue, error)) (feedCacheValue, error) {
	if val, hit := f.cache.get(key); hit && (val.hbVer == curHBVer || time.Since(val.builtAt) < feedHeartbeatCooldown) {
		return val, nil
	}

	f.sfMu.Lock()
	if val, hit := f.cache.get(key); hit && (val.hbVer == curHBVer || time.Since(val.builtAt) < feedHeartbeatCooldown) {
		f.sfMu.Unlock()
		return val, nil
	}
	if call, ok := f.inflight[key]; ok {
		f.sfMu.Unlock()
		<-call.done
		return call.val, call.err
	}
	call := &feedInflight{done: make(chan struct{})}
	f.inflight[key] = call
	f.sfMu.Unlock()

	var (
		val       feedCacheValue
		err       error
		completed bool
	)
	defer func() {
		f.sfMu.Lock()
		if f.inflight[key] == call {
			delete(f.inflight, key)
		}
		if !completed && err == nil {
			err = fmt.Errorf("feed build aborted")
		}
		if completed && err == nil {
			f.cache.put(key, val)
		}
		call.val = val
		call.err = err
		close(call.done)
		f.sfMu.Unlock()
	}()

	val, err = build()
	completed = true
	return val, err
}

func (f *feedService) serveCaps(w http.ResponseWriter, r *http.Request, baseScheme, baseHost, baseURL string, hostPinned bool) {
	if baseURL == "" {
		baseURL = baseScheme + "://" + baseHost
	}
	cacheKey := feedCacheKey{
		catalogVer: 0,
		kind:       "caps",
		scheme:     baseScheme,
		host:       baseHost,
	}
	val, hit := f.cache.get(cacheKey)
	if !hit {
		doc := torznabCapsDoc{
			Server: torznabCapsServer{
				Version:   version,
				Title:     "OpenFace",
				Strapline: "Decentralized Open-Source AI Archive",
				URL:       baseURL,
			},
			Limits: torznabCapsLimits{
				Max:     feedMaxLimit,
				Default: feedDefaultLimit,
			},
			Searching: torznabSearching{
				Search: torznabSearchCap{
					Available:       "yes",
					SupportedParams: "q",
				},
				TVSearch: torznabSearchCap{
					Available:       "yes",
					SupportedParams: "q",
				},
			},
			Categories: torznabCategories{
				Category: []torznabCategory{
					{
						ID:   torznabCatOtherAI,
						Name: "Other/AI Models",
						Subcats: []torznabSubcat{
							{ID: torznabCatModels, Name: "Models"},
							{ID: torznabCatDatasets, Name: "Datasets"},
						},
					},
				},
			},
		}
		body, err := marshalXMLDoc(doc)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		sum := sha256.Sum256(body)
		val = feedCacheValue{
			body: body,
			etag: `W/"` + hex.EncodeToString(sum[:16]) + `"`,
		}
		f.cache.put(cacheKey, val)
	}

	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	if !hostPinned {
		w.Header().Set("Vary", "Host")
	}
	w.Header().Set("ETag", val.etag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, val.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(val.body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(val.body)
	}
}

func buildFeedXML(page catalog.SearchPage, baseURL, selfPath string, offset int) ([]byte, error) {
	items := make([]rssItem, 0, len(page.Items))
	for _, e := range page.Items {
		if e == nil || !e.HasTorrentBlob {
			continue
		}
		repoType := strings.ToLower(strings.TrimSpace(e.Manifest.RepoType))
		if repoType != "dataset" {
			repoType = "model"
		}
		repoPath := escapeRepoPath(e.Manifest.RepoID)
		subsetQuery := ""
		if e.Manifest.Subset != "" {
			subsetQuery = "?subset=" + url.QueryEscape(e.Manifest.Subset)
		}
		title := e.Manifest.RepoID
		if e.Manifest.Subset != "" {
			title = fmt.Sprintf("%s [%s]", e.Manifest.RepoID, e.Manifest.Subset)
		}

		pubTime := e.UpdatedAt
		if pubTime.IsZero() {
			pubTime = e.Manifest.CreatedAt
		}
		if pubTime.IsZero() {
			pubTime = time.Unix(0, 0).UTC()
		}

		ih2 := strings.ToLower(strings.TrimSpace(e.Manifest.InfoHashV2))
		ih1 := strings.ToLower(strings.TrimSpace(e.Manifest.InfoHashV1))
		shortHash := ih1
		if len(shortHash) != 40 {
			if len(ih2) >= 40 {
				shortHash = ih2[:40]
			} else {
				shortHash = ih2
			}
		}

		magnet := safeFeedMagnetURI(e.Manifest)

		catID := torznabCatModels
		if repoType == "dataset" {
			catID = torznabCatDatasets
		}
		peers := e.SeederCount + e.TrackerLeechers + e.SyncingCount
		if peers < e.SeederCount {
			peers = e.SeederCount
		}

		desc := buildFeedDescription(e, repoType)
		enclosureURL := fmt.Sprintf("%s/api/v1/repos/%s/%s/torrent%s", baseURL, repoType, repoPath, subsetQuery)
		itemLink := fmt.Sprintf("%s/api/v1/repos/%s/%s%s", baseURL, repoType, repoPath, subsetQuery)

		guidVal := "urn:openface:btmh:" + ih2
		if e.Manifest.Subset != "" {
			guidVal += ":" + e.Manifest.Subset
		}

		items = append(items, rssItem{
			Title: title,
			GUID: rssGUID{
				IsPermaLink: false,
				Value:       guidVal,
			},
			Link:        itemLink,
			PubDate:     pubTime.UTC().Format(time.RFC1123Z),
			Description: desc,
			Enclosure: rssEnclosure{
				URL:    enclosureURL,
				Length: e.Manifest.TotalSizeBytes,
				Type:   "application/x-bittorrent",
			},
			Attrs: []torznabAttr{
				{Name: "size", Value: strconv.FormatInt(e.Manifest.TotalSizeBytes, 10)},
				{Name: "seeders", Value: strconv.Itoa(e.SeederCount)},
				{Name: "peers", Value: strconv.Itoa(peers)},
				{Name: "infohash", Value: shortHash},
				{Name: "infohash_v2", Value: ih2},
				{Name: "magneturl", Value: magnet},
				{Name: "category", Value: catID},
				{Name: "downloadvolumefactor", Value: "0"},
				{Name: "uploadvolumefactor", Value: "1"},
			},
		})
	}

	if selfPath == "" {
		selfPath = "/api/v1/rss"
	}
	doc := rssDocument{
		Version:      "2.0",
		XmlnsAtom:    "http://www.w3.org/2005/Atom",
		XmlnsTorznab: "http://torznab.com/schemas/2015/feed",
		Channel: rssChannel{
			Title:       "OpenFace Verified AI Archive Feed",
			Description: "Cryptographically verified open-source AI models and datasets preserved on BitTorrent v2.",
			Link:        baseURL,
			AtomLink: &rssAtomLink{
				Href: baseURL + selfPath,
				Rel:  "self",
				Type: "application/rss+xml",
			},
			Response: &torznabResponse{
				Offset: offset,
				Total:  page.Total,
			},
			Items: items,
		},
	}
	return marshalXMLDoc(doc)
}

func buildFeedDescription(e *catalog.Entry, repoType string) string {
	var parts []string
	if s := strings.TrimSpace(e.Manifest.Summary); s != "" {
		parts = append(parts, s)
	}
	meta := fmt.Sprintf("Type: %s | Tier: %d | Seeders: %d | Health: %s",
		repoType, e.Manifest.Tier, e.SeederCount, e.Health)
	if lic := strings.TrimSpace(e.Manifest.License); lic != "" {
		meta += " | License: " + lic
	}
	if e.FileCount > 0 {
		meta += fmt.Sprintf(" | Files: %d", e.FileCount)
	}
	if catalog.IsRescuedUpstream(e.UpstreamStatus) {
		meta += " | Upstream: RESCUED (" + e.UpstreamStatus + ")"
	}
	parts = append(parts, meta)
	return strings.Join(parts, " — ")
}

func marshalXMLDoc(v any) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// resolveFeedAndSEOOrigin derives the canonical (scheme, host, baseURL) for feeds, SEO HTML,
// and sitemap.xml. Whenever cfg.publicURL or cfg.apDomain is configured, the origin is pinned
// strictly from config (matching wave2.go:resolveWave2Origins) and arbitrary r.Host headers are
// ignored completely to prevent Host header injection, cache poisoning, and cache-thrashing DoS.
// Only when neither publicURL nor apDomain is configured does it fall back to safeFeedBaseHost(r.Host).
func resolveFeedAndSEOOrigin(r *http.Request, cfg apiConfig) (scheme, host, baseURL string, pinned bool) {
	pubRaw := strings.TrimRight(strings.TrimSpace(cfg.publicURL), "/")
	apRaw := strings.ToLower(strings.TrimRight(strings.TrimSpace(cfg.apDomain), "."))
	if pubRaw != "" || apRaw != "" {
		resolvedBase, resolvedAP, _ := resolveWave2Origins(cfg)
		if u, err := url.Parse(resolvedBase); err == nil && u.Host != "" &&
			(strings.EqualFold(u.Scheme, "https") || strings.EqualFold(u.Scheme, "http")) {
			scheme = strings.ToLower(u.Scheme)
			host = strings.ToLower(strings.TrimRight(u.Host, "."))
			baseURL = strings.TrimRight(scheme+"://"+host+u.Path, "/")
			return scheme, host, baseURL, true
		}
		host = safeFeedBaseHost(resolvedAP)
		scheme = "https"
		hostOnly := host
		if idx := strings.IndexByte(hostOnly, ':'); idx >= 0 {
			hostOnly = hostOnly[:idx]
		}
		if strings.HasSuffix(hostOnly, ".onion") || hostOnly == "localhost" || strings.HasSuffix(hostOnly, ".localhost") {
			scheme = "http"
		} else if ip := net.ParseIP(hostOnly); ip != nil && ip.IsLoopback() {
			scheme = "http"
		}
		return scheme, host, scheme + "://" + host, true
	}
	baseHost := safeFeedBaseHost(r.Host)
	baseScheme := feedBaseScheme(r, baseHost, cfg)
	return baseScheme, baseHost, baseScheme + "://" + baseHost, false
}

// safeFeedBaseHost strictly validates rawHost against RFC 1123 host characters ([a-z0-9.-])
// plus an optional single valid :port (1..65535), falling back to canonical "openface.co"
// on any malformed, injected, or multi-colon input.
func safeFeedBaseHost(rawHost string) string {
	h := strings.ToLower(strings.TrimSpace(rawHost))
	if h == "" || len(h) > 255 || strings.Count(h, ":") > 1 {
		return "openface.co"
	}
	hostPart := h
	portPart := ""
	if colon := strings.IndexByte(h, ':'); colon >= 0 {
		hostPart = h[:colon]
		portPart = h[colon+1:]
		if len(portPart) == 0 || len(portPart) > 5 {
			return "openface.co"
		}
		for i := 0; i < len(portPart); i++ {
			if portPart[i] < '0' || portPart[i] > '9' {
				return "openface.co"
			}
		}
		portNum, err := strconv.Atoi(portPart)
		if err != nil || portNum < 1 || portNum > 65535 || strconv.Itoa(portNum) != portPart {
			return "openface.co"
		}
	}
	if len(hostPart) == 0 || len(hostPart) > 253 {
		return "openface.co"
	}
	labels := strings.Split(hostPart, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return "openface.co"
		}
		first, last := label[0], label[len(label)-1]
		if !isAlphaNumLower(first) || !isAlphaNumLower(last) {
			return "openface.co"
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !isAlphaNumLower(c) && c != '-' {
				return "openface.co"
			}
		}
	}
	if portPart != "" {
		return hostPart + ":" + portPart
	}
	return hostPart
}

func isAlphaNumLower(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

func feedBaseScheme(r *http.Request, baseHost string, cfg apiConfig) string {
	hostOnly := baseHost
	if idx := strings.IndexByte(baseHost, ':'); idx >= 0 {
		hostOnly = baseHost[:idx]
	}
	if strings.HasSuffix(hostOnly, ".onion") ||
		hostOnly == "localhost" || strings.HasSuffix(hostOnly, ".localhost") {
		return "http"
	}
	if ip := net.ParseIP(hostOnly); ip != nil && ip.IsLoopback() {
		return "http"
	}
	if cfg.trustProxy {
		remoteHost := strings.TrimSpace(r.RemoteAddr)
		if host, _, err := net.SplitHostPort(remoteHost); err == nil {
			remoteHost = host
		}
		if isIPInCIDRs(remoteHost, cfg.trustedProxyCIDRs) {
			xfpVals := r.Header.Values("X-Forwarded-Proto")
			for h := len(xfpVals) - 1; h >= 0; h-- {
				parts := strings.Split(xfpVals[h], ",")
				for i := len(parts) - 1; i >= 0; i-- {
					proto := strings.ToLower(strings.TrimSpace(parts[i]))
					if proto == "http" || proto == "https" {
						return proto
					}
				}
			}
		}
	}
	return "https"
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func escapeRepoPath(repoID string) string {
	segs := strings.Split(strings.Trim(strings.TrimSpace(repoID), "/"), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

func isTruthyQuery(v string) bool {
	s := strings.TrimSpace(v)
	return s == "1" || strings.EqualFold(s, "true")
}

func normalizeFeedFormat(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "gguf":
		return "gguf"
	case "safetensors":
		return "safetensors"
	case "parquet":
		return "parquet"
	case "multimodal":
		return "multimodal"
	default:
		return ""
	}
}

func repoTypeFromTorznabCat(catCSV string) string {
	hasModel := false
	hasDataset := false
	for _, raw := range strings.Split(catCSV, ",") {
		switch strings.TrimSpace(raw) {
		case torznabCatModels:
			hasModel = true
		case torznabCatDatasets:
			hasDataset = true
		case torznabCatOtherAI:
			return ""
		}
	}
	if hasModel && !hasDataset {
		return "model"
	}
	if hasDataset && !hasModel {
		return "dataset"
	}
	return ""
}

const maxFeedOrgRawBytes = 4096

// parseFeedOrgsCSV parses a comma-separated case-insensitive org allowlist (capped at 25 orgs)
// into a canonically sorted lowercase CSV string for filtering and cache-key deduplication.
func parseFeedOrgsCSV(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if len(raw) > maxFeedOrgRawBytes {
		raw = raw[:maxFeedOrgRawBytes]
		if comma := strings.LastIndexByte(raw, ','); comma >= 0 {
			raw = raw[:comma]
		}
	}
	seen := make(map[string]bool, 4)
	orgs := make([]string, 0, 4)
	const maxSegments = maxFeedOrgs * 4
	scanned := 0
	for part := range strings.SplitSeq(raw, ",") {
		scanned++
		if scanned > maxSegments {
			break
		}
		o := strings.ToLower(strings.TrimSpace(part))
		if o == "" || len(o) > 120 || seen[o] {
			continue
		}
		seen[o] = true
		orgs = append(orgs, o)
		if len(orgs) >= maxFeedOrgs {
			break
		}
	}
	if len(orgs) == 0 {
		return ""
	}
	sort.Strings(orgs)
	return strings.Join(orgs, ",")
}

func hasASCIIControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func isLowerHexLen(s string, n int) bool {
	if len(s) != n {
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

func isSafeFeedTrackerURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || hasASCIIControl(trimmed) {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "udp" && scheme != "https" {
		return false
	}
	h := normalizeHostnameOnly(u.Hostname())
	if h == "onion" || strings.HasSuffix(h, ".onion") {
		return false
	}
	return isSafePublicHost(h)
}

func isValidFeedOnionHost(h string) bool {
	if !strings.HasSuffix(h, ".onion") || len(h) <= len(".onion") || len(h) > 253 {
		return false
	}
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		first, last := label[0], label[len(label)-1]
		if !isAlphaNumLower(first) || !isAlphaNumLower(last) {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !isAlphaNumLower(c) && c != '-' {
				return false
			}
		}
	}
	return true
}

func isSafeFeedWebSeedURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || hasASCIIControl(trimmed) {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	h := normalizeHostnameOnly(u.Hostname())
	if h == "" || h == "onion" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		if strings.HasSuffix(h, ".onion") {
			return isValidFeedOnionHost(h)
		}
		return isSafePublicHost(h)
	case "http":
		// Allow valid non-bare Tor .onion WebSeed mirrors over HTTP only.
		return isValidFeedOnionHost(h)
	default:
		return false
	}
}

func safeFeedMagnetURI(m manifest.Manifest) string {
	ih2 := strings.ToLower(strings.TrimSpace(m.InfoHashV2))
	ih1 := strings.ToLower(strings.TrimSpace(m.InfoHashV1))
	if !isLowerHexLen(ih2, 64) {
		return ""
	}
	if ih1 != "" && !isLowerHexLen(ih1, 40) {
		ih1 = ""
	}
	seenTr := make(map[string]bool, 8)
	safeTrackers := make([]string, 0, 8)
	addTracker := func(tr string) {
		tr = strings.TrimSpace(tr)
		if tr == "" || seenTr[tr] || len(safeTrackers) >= 32 || !isSafeFeedTrackerURL(tr) {
			return
		}
		seenTr[tr] = true
		safeTrackers = append(safeTrackers, tr)
	}
	seenWS := make(map[string]bool, 4)
	safeWebSeeds := make([]string, 0, 4)
	addWebSeed := func(ws string) {
		ws = strings.TrimSpace(ws)
		if ws == "" || seenWS[ws] || len(safeWebSeeds) >= 16 || !isSafeFeedWebSeedURL(ws) {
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
	canon := torrentpack.CanonicalSubsetName(m.RepoID, m.Subset, m.Revision)
	return torrentpack.BuildMagnetURI(ih1, ih2, canon, safeTrackers, safeWebSeeds)
}

// JSON Feed 1.1 (https://jsonfeed.org/version/1.1) document types.
type jsonFeedDocument struct {
	Version     string         `json:"version"`
	Title       string         `json:"title"`
	HomePageURL string         `json:"home_page_url"`
	FeedURL     string         `json:"feed_url"`
	Description string         `json:"description"`
	Items       []jsonFeedItem `json:"items"`
}

type jsonFeedAuthor struct {
	Name string `json:"name"`
}

type jsonFeedAttachment struct {
	URL         string `json:"url"`
	MimeType    string `json:"mime_type"`
	Title       string `json:"title,omitempty"`
	SizeInBytes int64  `json:"size_in_bytes,omitempty"`
}

type jsonFeedOpenFaceExt struct {
	RepoID         string `json:"repo_id"`
	RepoType       string `json:"repo_type"`
	Subset         string `json:"subset,omitempty"`
	Revision       string `json:"revision,omitempty"`
	InfoHashV1     string `json:"infohash_v1,omitempty"`
	InfoHashV2     string `json:"infohash_v2"`
	SHA256         string `json:"sha256"`
	MagnetURI      string `json:"magnet_uri"`
	TotalSizeBytes int64  `json:"total_size_bytes"`
	Tier           int    `json:"tier"`
	SeederCount    int    `json:"seeder_count"`
	Health         string `json:"health"`
	VerifiedOrg    bool   `json:"verified_org"`
	Format         string `json:"format,omitempty"`
	UpstreamStatus string `json:"upstream_status,omitempty"`
	UpstreamAhead  bool   `json:"upstream_ahead,omitempty"`
}

type jsonFeedItem struct {
	ID            string               `json:"id"`
	URL           string               `json:"url"`
	ExternalURL   string               `json:"external_url,omitempty"`
	Title         string               `json:"title"`
	ContentText   string               `json:"content_text"`
	Summary       string               `json:"summary,omitempty"`
	DatePublished string               `json:"date_published,omitempty"`
	DateModified  string               `json:"date_modified,omitempty"`
	Authors       []jsonFeedAuthor     `json:"authors,omitempty"`
	Tags          []string             `json:"tags,omitempty"`
	Attachments   []jsonFeedAttachment `json:"attachments,omitempty"`
	OpenFace      *jsonFeedOpenFaceExt `json:"_openface,omitempty"`
}

func buildJSONFeed(page catalog.SearchPage, baseURL, selfPath string) ([]byte, error) {
	items := make([]jsonFeedItem, 0, len(page.Items))
	for _, e := range page.Items {
		if e == nil || !e.HasTorrentBlob {
			continue
		}
		repoType := strings.ToLower(strings.TrimSpace(e.Manifest.RepoType))
		if repoType != "dataset" {
			repoType = "model"
		}
		plural := "models"
		if repoType == "dataset" {
			plural = "datasets"
		}
		repoPath := escapeRepoPath(e.Manifest.RepoID)
		subsetQuery := ""
		if e.Manifest.Subset != "" {
			subsetQuery = "?subset=" + url.QueryEscape(e.Manifest.Subset)
		}
		title := e.Manifest.RepoID
		if e.Manifest.Subset != "" {
			title = fmt.Sprintf("%s [%s]", e.Manifest.RepoID, e.Manifest.Subset)
		}

		pubTime := e.Manifest.CreatedAt
		modTime := e.UpdatedAt
		if modTime.IsZero() {
			modTime = pubTime
		}
		if pubTime.IsZero() {
			pubTime = modTime
		}
		if pubTime.IsZero() {
			pubTime = time.Unix(0, 0).UTC()
			modTime = pubTime
		}

		ih2 := strings.ToLower(strings.TrimSpace(e.Manifest.InfoHashV2))
		ih1 := strings.ToLower(strings.TrimSpace(e.Manifest.InfoHashV1))
		magnet := safeFeedMagnetURI(e.Manifest)

		id := "urn:openface:btmh:" + ih2
		if e.Manifest.Subset != "" {
			id += ":" + e.Manifest.Subset
		}

		webURL := fmt.Sprintf("%s/%s/%s%s", baseURL, plural, repoPath, subsetQuery)
		torrentURL := fmt.Sprintf("%s/api/v1/repos/%s/%s/torrent%s", baseURL, repoType, repoPath, subsetQuery)
		desc := buildFeedDescription(e, repoType)
		formatTag := catalog.DetectArchiveFormat(e)

		var authors []jsonFeedAuthor
		if slash := strings.IndexByte(e.Manifest.RepoID, '/'); slash > 0 {
			authors = []jsonFeedAuthor{{Name: e.Manifest.RepoID[:slash]}}
		}

		seenTag := make(map[string]bool, 8)
		tags := make([]string, 0, 8)
		addTag := func(t string) {
			t = strings.TrimSpace(t)
			if t == "" {
				return
			}
			key := strings.ToLower(t)
			if seenTag[key] {
				return
			}
			seenTag[key] = true
			tags = append(tags, t)
		}
		addTag(repoType)
		if formatTag != "" {
			addTag(formatTag)
		}
		if e.VerifiedOrg {
			addTag("official")
		}
		if catalog.IsRescuedUpstream(e.UpstreamStatus) {
			addTag("RESCUED")
		}
		for _, tg := range e.Manifest.Tags {
			if len(tags) >= 24 {
				break
			}
			addTag(tg)
		}

		items = append(items, jsonFeedItem{
			ID:            id,
			URL:           webURL,
			ExternalURL:   magnet,
			Title:         title,
			ContentText:   desc,
			Summary:       strings.TrimSpace(e.Manifest.Summary),
			DatePublished: pubTime.UTC().Format(time.RFC3339),
			DateModified:  modTime.UTC().Format(time.RFC3339),
			Authors:       authors,
			Tags:          tags,
			Attachments: []jsonFeedAttachment{
				{
					URL:         torrentURL,
					MimeType:    "application/x-bittorrent",
					Title:       title + ".torrent",
					SizeInBytes: e.Manifest.TotalSizeBytes,
				},
			},
			OpenFace: &jsonFeedOpenFaceExt{
				RepoID:         e.Manifest.RepoID,
				RepoType:       repoType,
				Subset:         e.Manifest.Subset,
				Revision:       e.Manifest.Revision,
				InfoHashV1:     ih1,
				InfoHashV2:     ih2,
				SHA256:         ih2,
				MagnetURI:      magnet,
				TotalSizeBytes: e.Manifest.TotalSizeBytes,
				Tier:           e.Manifest.Tier,
				SeederCount:    e.SeederCount,
				Health:         string(e.Health),
				VerifiedOrg:    e.VerifiedOrg,
				Format:         formatTag,
				UpstreamStatus: e.UpstreamStatus,
				UpstreamAhead:  e.UpstreamAhead,
			},
		})
	}

	if selfPath == "" {
		selfPath = "/api/v1/feed.json"
	}
	doc := jsonFeedDocument{
		Version:     jsonFeedSpecVersion,
		Title:       "OpenFace Verified AI Archive Feed",
		HomePageURL: baseURL + "/",
		FeedURL:     baseURL + selfPath,
		Description: "Cryptographically verified open-source AI models and datasets preserved on BitTorrent v2.",
		Items:       items,
	}
	return json.Marshal(doc)
}
