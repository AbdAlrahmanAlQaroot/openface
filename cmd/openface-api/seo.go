package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
)

const sitemapCacheMaxHosts = 16

type sitemapURLSet struct {
	XMLName xml.Name     `xml:"urlset"`
	Xmlns   string       `xml:"xmlns,attr"`
	URLs    []sitemapURL `xml:"url"`
}

type sitemapURL struct {
	Loc        string `xml:"loc"`
	LastMod    string `xml:"lastmod,omitempty"`
	ChangeFreq string `xml:"changefreq,omitempty"`
	Priority   string `xml:"priority,omitempty"`
}

type sitemapCacheKey struct {
	catalogVer uint64
	scheme     string
	host       string
}

type sitemapCacheEntry struct {
	raw     []byte
	gz      []byte
	etag    string
	builtAt time.Time
}

type sitemapInflight struct {
	done chan struct{}
	val  *sitemapCacheEntry
	err  error
}

type seoPageMeta struct {
	Title       string
	Description string
	Canonical   string
	JSONLD      string
	NoIndex     bool
}

type seoService struct {
	store       *catalog.Store
	cfg         apiConfig
	webDir      string
	indexPath   string
	pageLimiter *rateLimiter
	mapLimiter  *rateLimiter

	tplMu      sync.RWMutex
	tplHTML    string
	tplModTime time.Time
	tplSize    int64

	mapMu        sync.Mutex
	mapCache     map[sitemapCacheKey]*sitemapCacheEntry
	mapFlight    map[sitemapCacheKey]*sitemapInflight
	mapMaxVer    uint64
	mapBuildHook func(catalogVer uint64) // optional test hook invoked after sitemap build before cache store
}

func newSEOService(store *catalog.Store, webDir string, cfg apiConfig) *seoService {
	svc := &seoService{
		store:       store,
		cfg:         cfg,
		webDir:      webDir,
		pageLimiter: newRateLimiter(180, time.Minute),
		mapLimiter:  newRateLimiter(60, time.Minute),
		mapCache:    make(map[sitemapCacheKey]*sitemapCacheEntry),
		mapFlight:   make(map[sitemapCacheKey]*sitemapInflight),
	}
	if webDir != "" {
		if absWeb, err := filepath.Abs(webDir); err == nil {
			svc.indexPath = filepath.Join(absWeb, "index.html")
			_, _ = svc.loadIndexHTML()
		}
	}
	return svc
}

func (s *seoService) loadIndexHTML() (string, error) {
	if s.indexPath == "" {
		return "", os.ErrNotExist
	}
	fi, err := os.Lstat(s.indexPath)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", os.ErrNotExist
	}

	s.tplMu.RLock()
	if s.tplHTML != "" && fi.ModTime().Equal(s.tplModTime) && fi.Size() == s.tplSize {
		cached := s.tplHTML
		s.tplMu.RUnlock()
		return cached, nil
	}
	s.tplMu.RUnlock()

	s.tplMu.Lock()
	defer s.tplMu.Unlock()
	if s.tplHTML != "" && fi.ModTime().Equal(s.tplModTime) && fi.Size() == s.tplSize {
		return s.tplHTML, nil
	}
	raw, err := os.ReadFile(s.indexPath)
	if err != nil {
		return "", err
	}
	s.tplHTML = string(raw)
	s.tplModTime = fi.ModTime()
	s.tplSize = fi.Size()
	return s.tplHTML, nil
}

func (s *seoService) handleModelPage(w http.ResponseWriter, r *http.Request) {
	s.handleRepoPage(w, r, "model", "/models/")
}

func (s *seoService) handleDatasetPage(w http.ResponseWriter, r *http.Request) {
	s.handleRepoPage(w, r, "dataset", "/datasets/")
}

func (s *seoService) handleRepoPage(w http.ResponseWriter, r *http.Request, repoType, prefix string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.pageLimiter != nil && !s.pageLimiter.allow(clientIP(r, s.cfg)) {
		writeError(w, http.StatusTooManyRequests, "rate limit exceeded; retry shortly")
		return
	}

	repoID, ok := parseCleanRepoPath(r, prefix)
	if !ok {
		http.NotFound(w, r)
		return
	}

	tpl, err := s.loadIndexHTML()
	if err != nil {
		http.NotFound(w, r)
		return
	}

	_, _, baseURL, hostPinned := resolveFeedAndSEOOrigin(r, s.cfg)

	plural := "models"
	if repoType == "dataset" {
		plural = "datasets"
	}
	subset := strings.TrimSpace(r.URL.Query().Get("subset"))
	canonicalURL := fmt.Sprintf("%s/%s/%s", baseURL, plural, escapeRepoPath(repoID))

	entry, _, found := s.store.GetSubsetWithSubsets(repoType, repoID, subset, true)
	var meta seoPageMeta
	statusCode := http.StatusOK
	if found && entry != nil {
		displayID := entry.Manifest.RepoID
		actualSubset := strings.TrimSpace(entry.Manifest.Subset)
		includeSubset := subset != "" && actualSubset != ""
		canonicalURL = fmt.Sprintf("%s/%s/%s", baseURL, plural, escapeRepoPath(displayID))
		if includeSubset {
			canonicalURL += "?subset=" + url.QueryEscape(actualSubset)
		}
		formatTag := catalog.DetectArchiveFormat(entry)
		var title string
		if repoType == "dataset" {
			if includeSubset {
				title = fmt.Sprintf("%s [%s] (Dataset) — OpenFace", displayID, actualSubset)
			} else {
				title = fmt.Sprintf("%s (Dataset) — OpenFace", displayID)
			}
		} else {
			if includeSubset {
				title = fmt.Sprintf("%s [%s] (%s) — OpenFace", displayID, actualSubset, formatTag)
			} else {
				title = fmt.Sprintf("%s (%s) — OpenFace", displayID, formatTag)
			}
		}
		desc := buildSEODescription(entry, repoType, formatTag)
		ldJSON := buildRepoJSONLD(entry, repoType, canonicalURL, baseURL, desc, includeSubset)
		meta = seoPageMeta{
			Title:       title,
			Description: desc,
			Canonical:   canonicalURL,
			JSONLD:      ldJSON,
		}
	} else {
		statusCode = http.StatusNotFound
		meta = seoPageMeta{
			Title:       fmt.Sprintf("%s — Not Found · OpenFace", repoID),
			Description: fmt.Sprintf("%s is not yet archived on OpenFace. Submit it to preserve SHA-256 verified weights and datasets on BitTorrent v2.", repoID),
			Canonical:   canonicalURL,
			NoIndex:     true,
		}
	}

	rendered := renderSEOHTML(tpl, meta)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if !hostPinned {
		w.Header().Set("Vary", "Host")
	}
	if statusCode == http.StatusOK {
		w.Header().Set("Cache-Control", "public, max-age=60")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(rendered)))
	w.WriteHeader(statusCode)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(rendered))
	}
}

// parseCleanRepoPath strictly validates 1- or 2-segment /{models|datasets}/{repo} and
// /{models|datasets}/{org}/{repo} paths (accepting and stripping at most one trailing slash
// to match the client-side router), rejecting path traversal, encoded slashes/dots, dotfiles,
// double slashes, extra segments, and unsafe chars.
func parseCleanRepoPath(r *http.Request, prefix string) (repoID string, ok bool) {
	rawPath := r.URL.RawPath
	if rawPath != "" {
		rawLower := strings.ToLower(rawPath)
		if strings.Contains(rawLower, "..") ||
			strings.Contains(rawLower, "%2e") ||
			strings.Contains(rawLower, "%2f") ||
			strings.Contains(rawLower, "%5c") ||
			strings.Contains(rawLower, "%00") ||
			strings.ContainsAny(rawPath, "\\\x00") {
			return "", false
		}
	}
	p := r.URL.Path
	if strings.Contains(p, "..") || strings.ContainsAny(p, "\\\x00") || !strings.HasPrefix(p, prefix) {
		return "", false
	}
	rest := strings.TrimPrefix(p, prefix)
	if strings.HasSuffix(rest, "/") {
		rest = rest[:len(rest)-1]
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 1 && len(parts) != 2 {
		return "", false
	}
	for _, seg := range parts {
		if !isValidCleanRepoSegment(seg) {
			return "", false
		}
	}
	return strings.Join(parts, "/"), true
}

func isValidCleanRepoSegment(s string) bool {
	if len(s) == 0 || len(s) > 120 || strings.HasPrefix(s, ".") || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

func buildSEODescription(e *catalog.Entry, repoType, formatTag string) string {
	var parts []string
	if catalog.IsRescuedUpstream(e.UpstreamStatus) {
		parts = append(parts, "RESCUED archive preserved on OpenFace P2P.")
	}
	if sum := sanitizeSingleLine(e.Manifest.Summary); sum != "" {
		if len(sum) > 180 {
			sum = truncateUTF8Bytes(sum, 177) + "..."
		}
		parts = append(parts, sum)
	}
	kind := "model"
	if repoType == "dataset" {
		kind = "dataset"
	}
	stats := fmt.Sprintf("Verified %s %s (%s)", formatTag, kind, formatBytesCompact(e.Manifest.TotalSizeBytes))
	if !e.HasTorrentBlob {
		stats = fmt.Sprintf("Pending %s %s (%s)", formatTag, kind, formatBytesCompact(e.Manifest.TotalSizeBytes))
	} else if e.SeederCount > 0 {
		stats += fmt.Sprintf(" · %d active seeders", e.SeederCount)
	} else {
		stats += " · HTTP WebSeed active"
	}
	if lic := sanitizeSingleLine(e.Manifest.License); lic != "" {
		stats += " · License: " + lic
	}
	parts = append(parts, stats+".")
	return strings.Join(parts, " ")
}

func buildRepoJSONLD(e *catalog.Entry, repoType, canonicalURL, baseURL, description string, includeSubset bool) string {
	schemaType := "SoftwareSourceCode"
	if repoType == "dataset" {
		schemaType = "Dataset"
	}
	name := e.Manifest.RepoID
	if includeSubset && strings.TrimSpace(e.Manifest.Subset) != "" {
		name = fmt.Sprintf("%s [%s]", e.Manifest.RepoID, strings.TrimSpace(e.Manifest.Subset))
	}
	doc := map[string]any{
		"@context":    "https://schema.org",
		"@type":       schemaType,
		"name":        name,
		"description": description,
		"url":         canonicalURL,
	}
	if ih2 := strings.TrimSpace(e.Manifest.InfoHashV2); ih2 != "" {
		doc["identifier"] = ih2
	}
	if rev := strings.TrimSpace(e.Manifest.Revision); rev != "" {
		doc["version"] = rev
	}
	if lic := strings.TrimSpace(e.Manifest.License); lic != "" {
		doc["license"] = lic
	}
	if len(e.Manifest.Tags) > 0 {
		limit := len(e.Manifest.Tags)
		if limit > 32 {
			limit = 32
		}
		kw := make([]string, 0, limit)
		for _, tg := range e.Manifest.Tags[:limit] {
			if s := sanitizeSingleLine(tg); s != "" {
				kw = append(kw, s)
			}
		}
		if len(kw) > 0 {
			doc["keywords"] = kw
		}
	}
	modTime := e.UpdatedAt
	if modTime.IsZero() {
		modTime = e.Manifest.CreatedAt
	}
	if !modTime.IsZero() {
		doc["dateModified"] = modTime.UTC().Format(time.RFC3339)
	}
	if up := strings.TrimSpace(e.Manifest.UpstreamURL); strings.HasPrefix(strings.ToLower(up), "https://") {
		if schemaType == "SoftwareSourceCode" {
			doc["codeRepository"] = up
		}
		doc["sameAs"] = up
	}
	if e.HasTorrentBlob {
		subsetQ := ""
		if e.Manifest.Subset != "" {
			subsetQ = "?subset=" + url.QueryEscape(e.Manifest.Subset)
		}
		doc["distribution"] = map[string]any{
			"@type":          "DataDownload",
			"encodingFormat": "application/x-bittorrent",
			"contentUrl":     fmt.Sprintf("%s/api/v1/repos/%s/%s/torrent%s", baseURL, repoType, escapeRepoPath(e.Manifest.RepoID), subsetQ),
		}
	}
	return encodeSafeJSONLD(doc)
}

// encodeSafeJSONLD marshals v to JSON and guarantees that `<`, `>`, `&`, `</`, and JS line
// separators are escaped so the payload can NEVER break out of a <script type="application/ld+json"> tag.
func encodeSafeJSONLD(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return safeJSONLDReplacer.Replace(string(raw))
}

var safeJSONLDReplacer = strings.NewReplacer(
	"</", `\u003c/`,
	"<", `\u003c`,
	">", `\u003e`,
	"&", `\u0026`,
	"\u2028", `\u2028`,
	"\u2029", `\u2029`,
)

func sanitizeSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\x00", "")
	return strings.TrimSpace(s)
}

// indexFoldASCII searches s for the all-lowercase ASCII needle using ASCII-only case folding,
// returning the exact byte offset in s with zero allocations and zero UTF-8 byte-length drift
// (unlike strings.ToLower, which expands characters like U+0130 'İ' from 2 bytes to 3 bytes).
func indexFoldASCII(s, needleLower string) int {
	nLen := len(needleLower)
	if nLen == 0 {
		return 0
	}
	if len(s) < nLen {
		return -1
	}
	limit := len(s) - nLen
	first := needleLower[0]
	for i := 0; i <= limit; i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != first {
			continue
		}
		matched := true
		for j := 1; j < nLen; j++ {
			b := s[i+j]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != needleLower[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

func findHeadStart(beforeHeadEnd string) int {
	searchFrom := 0
	for searchFrom < len(beforeHeadEnd) {
		idx := indexFoldASCII(beforeHeadEnd[searchFrom:], "<head")
		if idx < 0 {
			return -1
		}
		cand := searchFrom + idx
		after := cand + len("<head")
		if after < len(beforeHeadEnd) {
			next := beforeHeadEnd[after]
			if next == '>' || next == ' ' || next == '\t' || next == '\n' || next == '\r' || next == '/' {
				return cand
			}
		}
		searchFrom = after
	}
	return -1
}

func renderSEOHTML(tpl string, meta seoPageMeta) string {
	headEnd := indexFoldASCII(tpl, "</head>")
	if headEnd < 0 {
		return tpl
	}
	headStart := findHeadStart(tpl[:headEnd])
	if headStart < 0 {
		headStart = 0
	}

	escTitle := html.EscapeString(sanitizeSingleLine(meta.Title))
	escDesc := html.EscapeString(sanitizeSingleLine(meta.Description))
	escCanon := html.EscapeString(sanitizeSingleLine(meta.Canonical))

	head := tpl[headStart:headEnd]
	var extras strings.Builder

	// 1. <title>...</title>
	titleTag := "<title>" + escTitle + "</title>"
	if updated, ok := replaceTitleTag(head, titleTag); ok {
		head = updated
	} else {
		extras.WriteString("  " + titleTag + "\n")
	}

	// 2. Meta & canonical link tags (replace in-place if present, append otherwise).
	type tagReplacement struct {
		match       func(tagLower string) bool
		replacement string
	}
	replacements := []tagReplacement{
		{
			match:       func(tl string) bool { return isMetaAttr(tl, "name", "description") },
			replacement: `<meta name="description" content="` + escDesc + `" />`,
		},
		{
			match:       func(tl string) bool { return isLinkRel(tl, "canonical") },
			replacement: `<link rel="canonical" href="` + escCanon + `" />`,
		},
		{
			match:       func(tl string) bool { return isMetaAttr(tl, "property", "og:title") },
			replacement: `<meta property="og:title" content="` + escTitle + `" />`,
		},
		{
			match:       func(tl string) bool { return isMetaAttr(tl, "property", "og:description") },
			replacement: `<meta property="og:description" content="` + escDesc + `" />`,
		},
		{
			match:       func(tl string) bool { return isMetaAttr(tl, "property", "og:url") },
			replacement: `<meta property="og:url" content="` + escCanon + `" />`,
		},
		{
			match:       func(tl string) bool { return isMetaAttr(tl, "name", "twitter:url") },
			replacement: `<meta name="twitter:url" content="` + escCanon + `" />`,
		},
		{
			match:       func(tl string) bool { return isMetaAttr(tl, "name", "twitter:title") },
			replacement: `<meta name="twitter:title" content="` + escTitle + `" />`,
		},
		{
			match:       func(tl string) bool { return isMetaAttr(tl, "name", "twitter:description") },
			replacement: `<meta name="twitter:description" content="` + escDesc + `" />`,
		},
	}
	for _, rep := range replacements {
		if updated, ok := replaceSingleHeadTag(head, rep.match, rep.replacement); ok {
			head = updated
		} else {
			extras.WriteString("  " + rep.replacement + "\n")
		}
	}

	if meta.NoIndex {
		extras.WriteString(`  <meta name="robots" content="noindex" />` + "\n")
	}
	if meta.JSONLD != "" {
		safeLD := safeJSONLDReplacer.Replace(meta.JSONLD)
		extras.WriteString(`  <script type="application/ld+json">` + safeLD + "</script>\n")
	}

	return tpl[:headStart] + head + extras.String() + tpl[headEnd:]
}

func replaceTitleTag(head, replacement string) (string, bool) {
	searchFrom := 0
	start := -1
	for searchFrom < len(head) {
		idx := indexFoldASCII(head[searchFrom:], "<title")
		if idx < 0 {
			return head, false
		}
		cand := searchFrom + idx
		after := cand + len("<title")
		if after < len(head) {
			next := head[after]
			if next == '>' || next == ' ' || next == '\t' || next == '\n' || next == '\r' || next == '/' {
				start = cand
				break
			}
		}
		searchFrom = after
	}
	if start < 0 {
		return head, false
	}
	closeIdx := indexFoldASCII(head[start:], "</title>")
	if closeIdx < 0 {
		return head, false
	}
	end := start + closeIdx + len("</title>")
	return head[:start] + replacement + head[end:], true
}

func replaceSingleHeadTag(head string, match func(tagLower string) bool, replacement string) (string, bool) {
	n := len(head)
	i := 0
	for i < n {
		lt := strings.IndexByte(head[i:], '<')
		if lt < 0 {
			break
		}
		start := i + lt
		// Advance to matching '>' outside quoted attributes.
		j := start + 1
		var quote byte
		for j < n {
			c := head[j]
			if quote != 0 {
				if c == quote {
					quote = 0
				}
			} else {
				if c == '"' || c == '\'' {
					quote = c
				} else if c == '>' {
					break
				}
			}
			j++
		}
		if j >= n {
			break
		}
		end := j + 1
		tagLower := strings.ToLower(head[start:end])
		if match(tagLower) {
			return head[:start] + replacement + head[end:], true
		}
		i = end
	}
	return head, false
}

func isMetaAttr(tagLower, attrName, attrVal string) bool {
	if !strings.HasPrefix(tagLower, "<meta ") && !strings.HasPrefix(tagLower, "<meta\t") {
		return false
	}
	return strings.Contains(tagLower, attrName+`="`+attrVal+`"`) ||
		strings.Contains(tagLower, attrName+`='`+attrVal+`'`)
}

func isLinkRel(tagLower, relVal string) bool {
	if !strings.HasPrefix(tagLower, "<link ") && !strings.HasPrefix(tagLower, "<link\t") {
		return false
	}
	return strings.Contains(tagLower, `rel="`+relVal+`"`) ||
		strings.Contains(tagLower, `rel='`+relVal+`'`)
}

func formatBytesCompact(b int64) string {
	const (
		kb = 1000
		mb = 1000 * kb
		gb = 1000 * mb
		tb = 1000 * gb
	)
	switch {
	case b >= tb:
		return fmt.Sprintf("%.2f TB", float64(b)/float64(tb))
	case b >= gb:
		return fmt.Sprintf("%.2f GB", float64(b)/float64(gb))
	case b >= mb:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(mb))
	case b >= kb:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(kb))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func (s *seoService) handleSitemap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.mapLimiter != nil && !s.mapLimiter.allow(clientIP(r, s.cfg)) {
		writeError(w, http.StatusTooManyRequests, "sitemap rate limit exceeded; retry shortly")
		return
	}

	baseScheme, baseHost, baseURL, hostPinned := resolveFeedAndSEOOrigin(r, s.cfg)
	key := sitemapCacheKey{
		catalogVer: s.store.CatalogVersion(),
		scheme:     baseScheme,
		host:       baseHost,
	}

	entry, err := s.getOrBuildSitemap(key, baseURL)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to generate sitemap")
		return
	}

	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	if hostPinned {
		w.Header().Set("Vary", "Accept-Encoding")
	} else {
		w.Header().Set("Vary", "Host, Accept-Encoding")
	}
	w.Header().Set("ETag", entry.etag)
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

func (s *seoService) getOrBuildSitemap(key sitemapCacheKey, baseURL string) (*sitemapCacheEntry, error) {
	s.mapMu.Lock()
	if cached, ok := s.mapCache[key]; ok {
		s.mapMu.Unlock()
		return cached, nil
	}
	if call, ok := s.mapFlight[key]; ok {
		s.mapMu.Unlock()
		<-call.done
		return call.val, call.err
	}
	call := &sitemapInflight{done: make(chan struct{})}
	s.mapFlight[key] = call
	s.mapMu.Unlock()

	var (
		val       *sitemapCacheEntry
		err       error
		completed bool
	)
	defer func() {
		s.mapMu.Lock()
		if s.mapFlight[key] == call {
			delete(s.mapFlight, key)
		}
		if !completed && err == nil {
			err = fmt.Errorf("sitemap build aborted")
		}
		if completed && err == nil && val != nil && key.catalogVer >= s.mapMaxVer {
			if key.catalogVer > s.mapMaxVer {
				s.mapMaxVer = key.catalogVer
			}
			// Evict stale catalog versions and bound total cached hosts.
			for k := range s.mapCache {
				if k.catalogVer < s.mapMaxVer {
					delete(s.mapCache, k)
				}
			}
			if len(s.mapCache) >= sitemapCacheMaxHosts {
				var oldestKey sitemapCacheKey
				var oldestTime time.Time
				first := true
				for k, v := range s.mapCache {
					if first || v.builtAt.Before(oldestTime) {
						oldestKey = k
						oldestTime = v.builtAt
						first = false
					}
				}
				if !first {
					delete(s.mapCache, oldestKey)
				}
			}
			s.mapCache[key] = val
		}
		call.val = val
		call.err = err
		close(call.done)
		s.mapMu.Unlock()
	}()

	if baseURL == "" {
		baseURL = key.scheme + "://" + key.host
	}
	val, err = s.buildSitemap(baseURL)
	if s.mapBuildHook != nil {
		s.mapBuildHook(key.catalogVer)
	}
	completed = true
	return val, err
}

func (s *seoService) buildSitemap(baseURL string) (*sitemapCacheEntry, error) {
	repos := s.store.ListVerifiedSitemapRepos()
	urls := make([]sitemapURL, 0, len(repos)+2)
	urls = append(urls,
		sitemapURL{
			Loc:        baseURL + "/",
			ChangeFreq: "daily",
			Priority:   "1.0",
		},
		sitemapURL{
			Loc:        baseURL + "/#guides",
			ChangeFreq: "weekly",
			Priority:   "0.7",
		},
	)
	for _, repo := range repos {
		plural := "models"
		if repo.RepoType == "dataset" {
			plural = "datasets"
		}
		u := sitemapURL{
			Loc:        fmt.Sprintf("%s/%s/%s", baseURL, plural, escapeRepoPath(repo.RepoID)),
			ChangeFreq: "weekly",
			Priority:   "0.8",
		}
		if !repo.UpdatedAt.IsZero() {
			u.LastMod = repo.UpdatedAt.UTC().Format(time.RFC3339)
		}
		urls = append(urls, u)
	}

	raw, err := marshalXMLDoc(sitemapURLSet{
		Xmlns: "http://www.sitemaps.org/schemas/sitemap/0.9",
		URLs:  urls,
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
	return &sitemapCacheEntry{
		raw:     raw,
		gz:      gzBuf.Bytes(),
		etag:    `"` + hex.EncodeToString(sum[:16]) + `"`,
		builtAt: time.Now(),
	}, nil
}
