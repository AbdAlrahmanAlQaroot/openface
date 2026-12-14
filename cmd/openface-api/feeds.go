package main

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

const (
	feedDefaultLimit      = 50
	feedMaxLimit          = 200
	feedCacheMaxSize      = 128
	feedHeartbeatCooldown = 30 * time.Second
	maxFeedQueryBytes     = 256
	maxFeedOffset         = 1_000_000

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
	limit        int
	offset       int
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
	store   *catalog.Store
	cfg     apiConfig
	limiter *rateLimiter
	cache   *feedLRUCache
}

func newFeedService(store *catalog.Store, cfg apiConfig) *feedService {
	return &feedService{
		store:   store,
		cfg:     cfg,
		limiter: newRateLimiter(120, time.Minute),
		cache:   newFeedLRUCache(feedCacheMaxSize),
	}
}

func (f *feedService) handleRSS(w http.ResponseWriter, r *http.Request) {
	f.serveFeed(w, r, false)
}

func (f *feedService) handleTorznab(w http.ResponseWriter, r *http.Request) {
	f.serveFeed(w, r, true)
}

func (f *feedService) serveFeed(w http.ResponseWriter, r *http.Request, isTorznab bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !f.limiter.allow(clientIP(r, f.cfg)) {
		writeError(w, http.StatusTooManyRequests, "feed rate limit exceeded; retry shortly")
		return
	}

	baseHost := safeFeedBaseHost(r.Host)
	baseScheme := feedBaseScheme(r, baseHost, f.cfg)
	baseURL := baseScheme + "://" + baseHost
	q := r.URL.Query()

	if isTorznab {
		fn := strings.ToLower(strings.TrimSpace(q.Get("t")))
		switch fn {
		case "caps":
			f.serveCaps(w, r, baseScheme, baseHost)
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
			w.Header().Set("Vary", "Host")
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
	if isTorznab {
		selfPath = "/api/v1/torznab"
	} else {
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
		limit:        limit,
		offset:       offset,
	}

	val, hit := f.cache.get(cacheKey)
	if !hit || (val.hbVer != curHBVer && time.Since(val.builtAt) >= feedHeartbeatCooldown) {
		health := ""
		if rescuedOnly {
			health = "rescued"
		}
		sortBy := "recent"
		if queryStr != "" {
			sortBy = "relevance"
		}
		curHBVer = f.store.HeartbeatVersion()
		page := f.store.SearchPaginated(catalog.QueryFilters{
			Query:        queryStr,
			RepoType:     repoType,
			Tier:         tier,
			Health:       health,
			Format:       format,
			VerifiedOnly: true,
			OfficialOnly: officialOnly,
			SafeOnly:     safeOnly,
			Slim:         true,
			SortBy:       sortBy,
			Limit:        limit,
			Offset:       offset,
		})
		body, err := buildFeedXML(page, baseURL, selfPath, offset)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		sum := sha256.Sum256(body)
		val = feedCacheValue{
			body:    body,
			etag:    `W/"` + hex.EncodeToString(sum[:16]) + `"`,
			hbVer:   curHBVer,
			builtAt: time.Now(),
		}
		f.cache.put(cacheKey, val)
	}

	w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=60")
	w.Header().Set("Vary", "Host")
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

func (f *feedService) serveCaps(w http.ResponseWriter, r *http.Request, baseScheme, baseHost string) {
	baseURL := baseScheme + "://" + baseHost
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
	w.Header().Set("Vary", "Host")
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

		magnet := strings.TrimSpace(e.Manifest.MagnetURI)
		if magnet == "" && ih2 != "" {
			canon := torrentpack.CanonicalSubsetName(e.Manifest.RepoID, e.Manifest.Subset, e.Manifest.Revision)
			magnet = torrentpack.BuildMagnetURI(ih1, ih2, canon, torrentpack.DefaultTrackers, e.Manifest.WebSeeds)
		}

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
			if xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); xfp != "" {
				parts := strings.Split(xfp, ",")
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
