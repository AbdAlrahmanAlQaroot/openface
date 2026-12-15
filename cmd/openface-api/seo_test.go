package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

const testSEOIndexTemplate = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8" />
  <title>OpenFace — The Permanent Archive for Open-Source AI</title>
  <meta name="description" content="Default description" />
  <link rel="canonical" href="https://openface.co/" />
  <meta property="og:title" content="OpenFace — Default" />
  <meta property="og:description" content="Default OG desc" />
  <meta property="og:url" content="https://openface.co/" />
  <meta name="twitter:url" content="https://openface.co/" />
  <meta name="twitter:title" content="OpenFace — Default Twitter" />
  <meta name="twitter:description" content="Default Twitter desc" />
</head>
<body><div id="app"></div></body>
</html>`

func TestSEOCleanURLsOpenGraphJSONLD404AndXSSHardening(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	webDir := t.TempDir()
	indexPath := filepath.Join(webDir, "index.html")
	if err := os.WriteFile(indexPath, []byte(testSEOIndexTemplate), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Add a verified model with XSS payloads in summary, license, and tags!
	xssSummary := `Flagship model "><script>alert("xss1")</script> </script><img src=x onerror=alert(2)>`
	eModel := addFeedTestRepo(t, store, "model", "Qwen/Qwen3-32B-FP8", "", 0, xssSummary, []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 32_000_000_000},
	}, true)
	// Inject hostile license & tags directly via UpsertManifest on a second repo for full XSS testing.
	hostileManifest := eModel.Manifest
	hostileManifest.RepoID = "deepseek-ai/DeepSeek-XSS"
	hostileManifest.License = `Apache-2.0" onload="alert(3)</script>`
	hostileManifest.Tags = []string{`</script><script>alert(4)</script>`, `fp8`, `safe"quote`}
	hostileManifest.Summary = xssSummary
	hostileManifest.UpstreamURL = "https://huggingface.co/deepseek-ai/DeepSeek-XSS"
	if _, err := store.UpsertManifest(hostileManifest, nil); err != nil {
		t.Fatal(err)
	}

	// 2. Add a verified multi-subset dataset to verify /datasets/{org}/{repo} resolves subsets cleanly.
	_ = addFeedTestRepo(t, store, "dataset", "HuggingFaceFW/fineweb-2", "eng_Latn", 0, "Multilingual web corpus", []manifest.FileEntry{
		{Path: "data/000.parquet", SizeBytes: 120_000_000_000},
	}, true)

	h := buildRouter(store, webDir, apiConfig{upstreamHF: "https://huggingface.co"})

	// Test A: /models/Qwen/Qwen3-32B-FP8 returns 200 with injected OG/Twitter/canonical/JSON-LD (SoftwareSourceCode)
	// and ZERO unescaped XSS!
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/models/Qwen/Qwen3-32B-FP8", nil)
	req.Host = "openface.co"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /models/Qwen/Qwen3-32B-FP8, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "<title>Qwen/Qwen3-32B-FP8 (FP8) — OpenFace</title>") {
		t.Fatalf("missing injected title in body:\n%s", body)
	}
	if !strings.Contains(body, `<link rel="canonical" href="https://openface.co/models/Qwen/Qwen3-32B-FP8" />`) {
		t.Fatalf("missing injected canonical URL in body:\n%s", body)
	}
	if !strings.Contains(body, `<meta property="og:url" content="https://openface.co/models/Qwen/Qwen3-32B-FP8" />`) {
		t.Fatalf("missing injected og:url")
	}
	if !strings.Contains(body, `<meta name="twitter:title" content="Qwen/Qwen3-32B-FP8 (FP8) — OpenFace" />`) {
		t.Fatalf("missing injected twitter:title")
	}
	if strings.Contains(body, `<script>alert`) || strings.Contains(body, `<img src=x`) {
		t.Fatalf("SECURITY: raw unescaped XSS leaked into HTML:\n%s", body)
	}

	// Parse the injected JSON-LD block and verify valid SoftwareSourceCode schema.
	ld := extractJSONLDBlock(t, body)
	if ld["@type"] != "SoftwareSourceCode" || ld["name"] != "Qwen/Qwen3-32B-FP8" || ld["url"] != "https://openface.co/models/Qwen/Qwen3-32B-FP8" {
		t.Fatalf("unexpected model JSON-LD: %+v", ld)
	}

	// Test B: Crafted license/tags/summary on /models/deepseek-ai/DeepSeek-XSS cannot break out of JSON-LD or meta attributes!
	recXSS := httptest.NewRecorder()
	reqXSS := httptest.NewRequest(http.MethodGet, "/models/deepseek-ai/DeepSeek-XSS", nil)
	reqXSS.Host = `evil.com"><script>alert(9)</script>`
	h.ServeHTTP(recXSS, reqXSS)
	if recXSS.Code != http.StatusOK {
		t.Fatalf("expected 200 for DeepSeek-XSS, got %d", recXSS.Code)
	}
	xssBody := recXSS.Body.String()
	// Spoofed Host header MUST fall back to canonical openface.co.
	if strings.Contains(xssBody, "evil.com") {
		t.Fatalf("SECURITY: spoofed Host header leaked into SEO HTML:\n%s", xssBody)
	}
	if strings.Contains(xssBody, `<script>alert`) || strings.Contains(xssBody, `onload="alert`) {
		t.Fatalf("SECURITY: XSS payload escaped into HTML:\n%s", xssBody)
	}
	// Verify JSON-LD script block contains ONLY escaped \u003c/ and parses cleanly back to original data!
	const ldStartMarker = `<script type="application/ld+json">`
	idxStart := strings.Index(xssBody, ldStartMarker)
	if idxStart < 0 {
		t.Fatal("missing JSON-LD script block")
	}
	rest := xssBody[idxStart+len(ldStartMarker):]
	idxEnd := strings.Index(rest, "</script>")
	if idxEnd < 0 {
		t.Fatal("unterminated JSON-LD script block")
	}
	rawJSONLD := rest[:idxEnd]
	if strings.Contains(rawJSONLD, "</") || strings.Contains(rawJSONLD, "<") {
		t.Fatalf("SECURITY: raw '<' or '</' leaked inside JSON-LD <script>: %s", rawJSONLD)
	}
	var parsedXSSLD map[string]any
	if err := json.Unmarshal([]byte(rawJSONLD), &parsedXSSLD); err != nil {
		t.Fatalf("JSON-LD unmarshal failed: %v\nraw=%s", err, rawJSONLD)
	}
	if parsedXSSLD["license"] != hostileManifest.License {
		t.Fatalf("JSON-LD license round-trip mismatch: got %v", parsedXSSLD["license"])
	}

	// Test C: /datasets/HuggingFaceFW/fineweb-2 returns Dataset JSON-LD!
	recDS := httptest.NewRecorder()
	reqDS := httptest.NewRequest(http.MethodGet, "/datasets/HuggingFaceFW/fineweb-2", nil)
	reqDS.Host = "openface.co"
	h.ServeHTTP(recDS, reqDS)
	if recDS.Code != http.StatusOK {
		t.Fatalf("expected 200 for dataset page, got %d", recDS.Code)
	}
	ldDS := extractJSONLDBlock(t, recDS.Body.String())
	if ldDS["@type"] != "Dataset" || ldDS["name"] != "HuggingFaceFW/fineweb-2" {
		t.Fatalf("unexpected dataset JSON-LD: %+v", ldDS)
	}

	// Test D: HEAD /models/Qwen/Qwen3-32B-FP8 returns 200 with Content-Length and empty body.
	recHead := httptest.NewRecorder()
	reqHead := httptest.NewRequest(http.MethodHead, "/models/Qwen/Qwen3-32B-FP8", nil)
	reqHead.Host = "openface.co"
	h.ServeHTTP(recHead, reqHead)
	if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 || recHead.Header().Get("Content-Length") == "" {
		t.Fatalf("HEAD model page failed: code=%d bodyLen=%d cl=%q", recHead.Code, recHead.Body.Len(), recHead.Header().Get("Content-Length"))
	}

	// Test E: Non-existent repo serves index.html with HTTP 404 + noindex + fallback title!
	rec404 := httptest.NewRecorder()
	req404 := httptest.NewRequest(http.MethodGet, "/models/unknown-org/missing-model", nil)
	req404.Host = "openface.co"
	h.ServeHTTP(rec404, req404)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unindexed repo page, got %d", rec404.Code)
	}
	if !strings.Contains(rec404.Body.String(), `<div id="app"></div>`) ||
		!strings.Contains(rec404.Body.String(), `Not Found`) ||
		!strings.Contains(rec404.Body.String(), `content="noindex"`) {
		t.Fatalf("expected 404 SPA fallback HTML with noindex, got:\n%s", rec404.Body.String())
	}

	// Test F: Path traversal, dotfiles, extra segments, and invalid characters are rejected cleanly (404).
	for _, badPath := range []string{
		"/models/",
		"/models/gpt2/extra/too/many",
		"/models/org/repo/extra",
		"/models/.env",
		"/models/.env/repo",
		"/models/org/.git",
		"/models/org/a..b",
		"/models/org/..%2fetc",
		"/datasets/org/repo/extra",
		"/models/org/repo<script>",
	} {
		recBad := httptest.NewRecorder()
		reqBad := httptest.NewRequest(http.MethodGet, "https://openface.co"+badPath, nil)
		h.ServeHTTP(recBad, reqBad)
		if recBad.Code != http.StatusNotFound {
			t.Errorf("SECURITY: bad SEO path %q expected 404, got %d", badPath, recBad.Code)
		}
		if strings.Contains(recBad.Body.String(), `<div id="app"></div>`) {
			t.Errorf("SECURITY: bad SEO path %q should not serve index.html template", badPath)
		}
	}
	// Direct handler call with literal /../ traversal or double trailing slash // MUST return 404 even bypassing ServeMux clean-path 307.
	directSEO := newSEOService(store, webDir, apiConfig{upstreamHF: "https://huggingface.co"})
	recTrav := httptest.NewRecorder()
	directSEO.handleModelPage(recTrav, httptest.NewRequest(http.MethodGet, "https://openface.co/models/../etc/passwd", nil))
	if recTrav.Code != http.StatusNotFound {
		t.Fatalf("SECURITY: direct traversal expected 404, got %d", recTrav.Code)
	}
	recDoubleSlash := httptest.NewRecorder()
	directSEO.handleDatasetPage(recDoubleSlash, httptest.NewRequest(http.MethodGet, "https://openface.co/datasets/org/repo//", nil))
	if recDoubleSlash.Code != http.StatusNotFound {
		t.Fatalf("SECURITY: direct double trailing slash expected 404, got %d", recDoubleSlash.Code)
	}

	// Test G: Template cache reloads automatically when index.html modtime/content updates.
	updatedHTML := strings.ReplaceAll(testSEOIndexTemplate, `<div id="app"></div>`, `<div id="app-v2"></div>`)
	if err := os.WriteFile(indexPath, []byte(updatedHTML), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(5 * time.Second)
	_ = os.Chtimes(indexPath, future, future)

	recReload := httptest.NewRecorder()
	reqReload := httptest.NewRequest(http.MethodGet, "/models/Qwen/Qwen3-32B-FP8", nil)
	reqReload.Host = "openface.co"
	h.ServeHTTP(recReload, reqReload)
	if recReload.Code != http.StatusOK || !strings.Contains(recReload.Body.String(), `<div id="app-v2"></div>`) {
		t.Fatalf("expected SEO template cache to reload updated index.html")
	}
}

func extractJSONLDBlock(t *testing.T, htmlBody string) map[string]any {
	t.Helper()
	const startMarker = `<script type="application/ld+json">`
	s := strings.Index(htmlBody, startMarker)
	if s < 0 {
		t.Fatalf("missing JSON-LD block in HTML:\n%s", htmlBody)
	}
	rest := htmlBody[s+len(startMarker):]
	e := strings.Index(rest, "</script>")
	if e < 0 {
		t.Fatalf("missing closing </script> for JSON-LD")
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(rest[:e]), &out); err != nil {
		t.Fatalf("json.Unmarshal JSON-LD failed: %v\nraw=%s", err, rest[:e])
	}
	return out
}

func TestSitemapXMLCachingPreGzipETagAndInvalidation(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	eModel := addFeedTestRepo(t, store, "model", "Qwen/Qwen3-32B", "", 0, "Verified model", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 1024},
	}, true)
	// Multi-subset verified dataset -> deduplicated to a single /datasets/HuggingFaceFW/fineweb-2 URL.
	_ = addFeedTestRepo(t, store, "dataset", "HuggingFaceFW/fineweb-2", "eng_Latn", 0, "Sub 1", []manifest.FileEntry{
		{Path: "0.parquet", SizeBytes: 1024},
	}, true)
	_ = addFeedTestRepo(t, store, "dataset", "HuggingFaceFW/fineweb-2", "fra_Latn", 0, "Sub 2", []manifest.FileEntry{
		{Path: "1.parquet", SizeBytes: 1024},
	}, true)
	// Unverified placeholder -> MUST NOT appear in sitemap.xml!
	_ = addFeedTestRepo(t, store, "model", "Qwen/Unverified-Draft", "", 0, "Not verified", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 1024},
	}, false)

	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})

	// 1. Plain GET /sitemap.xml
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	req.Host = "openface.co"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sitemap status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/xml; charset=utf-8" {
		t.Fatalf("unexpected sitemap Content-Type=%q", ct)
	}
	etag1 := rec.Header().Get("ETag")
	if etag1 == "" {
		t.Fatal("expected non-empty ETag on /sitemap.xml")
	}

	var doc sitemapURLSet
	if err := xml.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("xml.Unmarshal sitemap failed: %v\nbody=%s", err, rec.Body.String())
	}
	if doc.Xmlns != "http://www.sitemaps.org/schemas/sitemap/0.9" {
		t.Fatalf("unexpected sitemap xmlns=%q", doc.Xmlns)
	}
	locs := make(map[string]sitemapURL, len(doc.URLs))
	for _, u := range doc.URLs {
		locs[u.Loc] = u
	}
	if len(doc.URLs) != 4 {
		t.Fatalf("expected 4 sitemap URLs (/, /#guides, 1 model, 1 deduped dataset), got %d: %+v", len(doc.URLs), doc.URLs)
	}
	for _, wantLoc := range []string{
		"https://openface.co/",
		"https://openface.co/#guides",
		"https://openface.co/models/Qwen/Qwen3-32B",
		"https://openface.co/datasets/HuggingFaceFW/fineweb-2",
	} {
		u, ok := locs[wantLoc]
		if !ok {
			t.Errorf("missing expected sitemap URL %q", wantLoc)
			continue
		}
		if strings.Contains(wantLoc, "/models/") || strings.Contains(wantLoc, "/datasets/") {
			if u.LastMod == "" {
				t.Errorf("expected non-empty <lastmod> for %q", wantLoc)
			}
		}
	}
	if _, leaked := locs["https://openface.co/models/Qwen/Unverified-Draft"]; leaked {
		t.Fatal("unverified placeholder leaked into sitemap.xml")
	}

	// 2. Pre-gzipped Accept-Encoding: gzip returns identical XML.
	recGz := httptest.NewRecorder()
	reqGz := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	reqGz.Host = "openface.co"
	reqGz.Header.Set("Accept-Encoding", "gzip")
	h.ServeHTTP(recGz, reqGz)
	if recGz.Code != http.StatusOK || recGz.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected pre-gzipped sitemap 200, got code=%d ce=%q", recGz.Code, recGz.Header().Get("Content-Encoding"))
	}
	gzr, err := gzip.NewReader(bytes.NewReader(recGz.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	unzipped, err := io.ReadAll(gzr)
	_ = gzr.Close()
	if err != nil || !bytes.Equal(unzipped, rec.Body.Bytes()) {
		t.Fatalf("gzipped sitemap mismatch: err=%v", err)
	}

	// 3. If-None-Match -> 304 Not Modified.
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	req304.Host = "openface.co"
	req304.Header.Set("If-None-Match", etag1)
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("expected 304 Not Modified on /sitemap.xml, got %d len=%d", rec304.Code, rec304.Body.Len())
	}

	// 4. Heartbeat-only update does NOT invalidate sitemap cache (CatalogVersion unchanged).
	store.RecordHeartbeatFromSource("peer-1", "eu", "198.51.100.1", []string{eModel.Manifest.InfoHashV2}, nil)
	recStill304 := httptest.NewRecorder()
	reqStill304 := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	reqStill304.Host = "openface.co"
	reqStill304.Header.Set("If-None-Match", etag1)
	h.ServeHTTP(recStill304, reqStill304)
	if recStill304.Code != http.StatusNotModified {
		t.Fatalf("heartbeat should not bust sitemap ETag, got %d", recStill304.Code)
	}

	// 5. Catalog mutation invalidates sitemap cache & ETag immediately!
	_ = addFeedTestRepo(t, store, "model", "deepseek-ai/DeepSeek-R1", "", 0, "New verified", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 2048},
	}, true)
	recNew := httptest.NewRecorder()
	reqNew := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	reqNew.Host = "openface.co"
	reqNew.Header.Set("If-None-Match", etag1)
	h.ServeHTTP(recNew, reqNew)
	if recNew.Code != http.StatusOK || recNew.Header().Get("ETag") == etag1 || !strings.Contains(recNew.Body.String(), "/models/deepseek-ai/DeepSeek-R1") {
		t.Fatalf("expected catalog mutation to invalidate sitemap cache: code=%d etag=%q", recNew.Code, recNew.Header().Get("ETag"))
	}
}

func TestSEORealWebIndexHasNoDuplicateMetaTags(t *testing.T) {
	realWebDir := filepath.Join("..", "..", "web")
	if _, err := os.Stat(filepath.Join(realWebDir, "index.html")); err != nil {
		t.Skip("real web/index.html not present")
	}
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = addFeedTestRepo(t, store, "model", "Qwen/Qwen3-RealWeb", "", 0, "Real web index test", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 10_000_000_000},
	}, true)

	h := buildRouter(store, realWebDir, apiConfig{upstreamHF: "https://huggingface.co"})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/models/Qwen/Qwen3-RealWeb", nil)
	req.Host = "openface.co"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("real web index SEO page status=%d", rec.Code)
	}
	body := rec.Body.String()
	for _, needle := range []string{
		`<title>Qwen/Qwen3-RealWeb (Safetensors) — OpenFace</title>`,
		`<link rel="canonical" href="https://openface.co/models/Qwen/Qwen3-RealWeb" />`,
		`<meta property="og:url" content="https://openface.co/models/Qwen/Qwen3-RealWeb" />`,
		`<script type="application/ld+json">`,
	} {
		if !strings.Contains(body, needle) {
			t.Errorf("real web/index.html SEO response missing %q", needle)
		}
	}
	if strings.Count(body, "<title>") != 1 {
		t.Fatalf("expected exactly 1 <title> tag in rendered real web/index.html, got %d", strings.Count(body, "<title>"))
	}
	if strings.Count(body, `rel="canonical"`) != 1 {
		t.Fatalf("expected exactly 1 canonical link tag, got %d", strings.Count(body, `rel="canonical"`))
	}
	if strings.Count(body, `property="og:title"`) != 1 {
		t.Fatalf("expected exactly 1 og:title meta tag, got %d", strings.Count(body, `property="og:title"`))
	}
}

func TestSEOHostPinningTrailingSlashSubsetAndUTF8Safety(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	webDir := t.TempDir()
	// Include multi-byte UTF-8 'İ' (U+0130, 2 bytes uppercase -> 3 bytes lowercase in strings.ToLower!)
	// BEFORE <head>, INSIDE <head>, and INSIDE <title> to prove zero byte-offset drift/panic!
	utf8Template := "<!DOCTYPE html>\n<!-- " + strings.Repeat("İ", 64) + " -->\n<HTML lang=\"tr\">\n<HEAD>\n" +
		"  <!-- " + strings.Repeat("İ", 32) + " -->\n" +
		"  <TITLE>OpenFace " + strings.Repeat("İ", 16) + "</TITLE>\n" +
		"  <meta name=\"description\" content=\"Default İ\" />\n" +
		"  <link rel=\"canonical\" href=\"https://openface.co/\" />\n" +
		"  <meta property=\"og:url\" content=\"https://openface.co/\" />\n" +
		"</HEAD>\n<body><div id=\"app\">" + strings.Repeat("İ", 16) + "</div></body>\n</HTML>"
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte(utf8Template), 0o644); err != nil {
		t.Fatal(err)
	}

	_ = addFeedTestRepo(t, store, "model", "Qwen/Qwen3-32B-FP8", "", 0, "Flagship FP8 model", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 32_000_000_000},
	}, true)
	eEng := addFeedTestRepo(t, store, "dataset", "HuggingFaceFW/fineweb-2", "eng_Latn", 0, "English web corpus", []manifest.FileEntry{
		{Path: "data/eng.parquet", SizeBytes: 100_000_000_000},
	}, true)
	eFra := addFeedTestRepo(t, store, "dataset", "HuggingFaceFW/fineweb-2", "fra_Latn", 0, "French web corpus", []manifest.FileEntry{
		{Path: "data/fra.parquet", SizeBytes: 80_000_000_000},
	}, true)
	_ = eEng

	// 1. Host header pinning via publicURL: spoofed Host headers NEVER poison canonical URLs or thrash sitemap cache!
	cfgPinned := apiConfig{
		publicURL:  "https://openface.co",
		upstreamHF: "https://huggingface.co",
	}
	seoSvc := newSEOService(store, webDir, cfgPinned)
	hPinned := buildRouter(store, webDir, cfgPinned)

	recModel := httptest.NewRecorder()
	reqModel := httptest.NewRequest(http.MethodGet, "/models/Qwen/Qwen3-32B-FP8/", nil) // single trailing slash!
	reqModel.Host = "evil-attacker.example.com"
	hPinned.ServeHTTP(recModel, reqModel)
	if recModel.Code != http.StatusOK {
		t.Fatalf("expected 200 for trailing slash /models/Qwen/Qwen3-32B-FP8/, got %d", recModel.Code)
	}
	bodyModel := recModel.Body.String()
	if strings.Contains(bodyModel, "evil-attacker.example.com") {
		t.Fatalf("SECURITY: spoofed Host leaked into pinned SEO HTML:\n%s", bodyModel)
	}
	if !strings.Contains(bodyModel, `<title>Qwen/Qwen3-32B-FP8 (FP8) — OpenFace</title>`) {
		t.Fatalf("UTF-8 İ template failed exact <title> replacement:\n%s", bodyModel)
	}
	if !strings.Contains(bodyModel, `<link rel="canonical" href="https://openface.co/models/Qwen/Qwen3-32B-FP8" />`) {
		t.Fatalf("missing pinned canonical URL on trailing-slash route:\n%s", bodyModel)
	}
	if !strings.Contains(bodyModel, `<div id="app">`+strings.Repeat("İ", 16)+`</div>`) {
		t.Fatalf("UTF-8 İ body corrupted by renderSEOHTML:\n%s", bodyModel)
	}

	// 2. Single trailing slash on /datasets/{org}/{repo}/ AND ?subset=fra_Latn accuracy!
	recSub := httptest.NewRecorder()
	reqSub := httptest.NewRequest(http.MethodGet, "/datasets/HuggingFaceFW/fineweb-2/?subset=fra_Latn", nil)
	reqSub.Host = "spoof.attacker.example"
	hPinned.ServeHTTP(recSub, reqSub)
	if recSub.Code != http.StatusOK {
		t.Fatalf("expected 200 for /datasets/HuggingFaceFW/fineweb-2/?subset=fra_Latn, got %d", recSub.Code)
	}
	bodySub := recSub.Body.String()
	if !strings.Contains(bodySub, `<title>HuggingFaceFW/fineweb-2 [fra_Latn] (Dataset) — OpenFace</title>`) {
		t.Fatalf("missing subset title in HTML:\n%s", bodySub)
	}
	if !strings.Contains(bodySub, `<link rel="canonical" href="https://openface.co/datasets/HuggingFaceFW/fineweb-2?subset=fra_Latn" />`) {
		t.Fatalf("missing subset canonical URL in HTML:\n%s", bodySub)
	}
	if !strings.Contains(bodySub, "French web corpus") {
		t.Fatalf("expected fra_Latn subset description in HTML:\n%s", bodySub)
	}
	ldSub := extractJSONLDBlock(t, bodySub)
	if ldSub["identifier"] != eFra.Manifest.InfoHashV2 || ldSub["url"] != "https://openface.co/datasets/HuggingFaceFW/fineweb-2?subset=fra_Latn" {
		t.Fatalf("unexpected subset JSON-LD: %+v", ldSub)
	}

	// Unknown ?subset= returns 404 with noindex!
	recBadSub := httptest.NewRecorder()
	hPinned.ServeHTTP(recBadSub, httptest.NewRequest(http.MethodGet, "/datasets/HuggingFaceFW/fineweb-2?subset=nonexistent", nil))
	if recBadSub.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for nonexistent ?subset=, got %d", recBadSub.Code)
	}

	// 3. Sitemap cache pinning: 20 random spoofed Host headers produce ONLY 1 cache entry (zero cache-thrashing DoS)!
	for i := 0; i < 20; i++ {
		recMap := httptest.NewRecorder()
		reqMap := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
		reqMap.Host = "thrash-" + string(rune('a'+i)) + ".evil.example"
		seoSvc.handleSitemap(recMap, reqMap)
		if recMap.Code != http.StatusOK {
			t.Fatalf("sitemap request %d failed: %d", i, recMap.Code)
		}
		if strings.Contains(recMap.Body.String(), "evil.example") {
			t.Fatalf("SECURITY: spoofed Host leaked into pinned /sitemap.xml")
		}
		if !strings.Contains(recMap.Body.String(), "<loc>https://openface.co/models/Qwen/Qwen3-32B-FP8</loc>") {
			t.Fatalf("expected pinned https://openface.co loc in /sitemap.xml")
		}
	}
	seoSvc.mapMu.Lock()
	cacheLen := len(seoSvc.mapCache)
	seoSvc.mapMu.Unlock()
	if cacheLen != 1 {
		t.Fatalf("SECURITY: pinned sitemap cache thrashed to %d entries across spoofed Host headers (expected 1)", cacheLen)
	}
}

func TestRenderSEOHTMLSkipsHeaderTagBeforeHead(t *testing.T) {
	tpl := `<!doctype html><html><!-- <header><title>HeaderFake</title></header> --><header class="pre"><title>NotHead</title></header><head lang="en"><title>Default Title</title><meta name="description" content="old" /></head><body><main>ok</main></body></html>`
	out := renderSEOHTML(tpl, seoPageMeta{
		Title:       "Qwen/Qwen3-32B (GGUF) — OpenFace",
		Description: "Verified archive",
		Canonical:   "https://openface.co/models/Qwen/Qwen3-32B",
	})
	if !strings.Contains(out, `<header class="pre"><title>NotHead</title></header>`) {
		t.Fatalf("renderSEOHTML erroneously matched and mutated <header> instead of <head>:\n%s", out)
	}
	if !strings.Contains(out, `<head lang="en"><title>Qwen/Qwen3-32B (GGUF) — OpenFace</title>`) {
		t.Fatalf("renderSEOHTML did not update real <head> <title>:\n%s", out)
	}
}
