package main

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

func TestLiveSVGBadgesStatesHeadersETagAndXSSSafety(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Verified model with 39 active seeders (emerald #10b981)
	eSeeded := addFeedTestRepo(t, store, "model", "Qwen/Qwen3-32B", "", 0, "Seeded model", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 1024},
	}, true)
	store.UpdateTrackerScrape(eSeeded.Manifest.InfoHashV1, 39)

	// 2. Verified model with 0 peers -> WebSeed active (teal #14b8a6)
	_ = addFeedTestRepo(t, store, "model", "Qwen/Qwen3-WebSeed", "", 0, "WebSeed only", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 1024},
	}, true)

	// 3. Rescued dataset (upstream deleted) with 7 seeders (amber #f59e0b)
	eRescued := addFeedTestRepo(t, store, "dataset", "HuggingFaceFW/fineweb-2", "eng_Latn", 0, "Rescued", []manifest.FileEntry{
		{Path: "0.parquet", SizeBytes: 2048},
	}, true)
	store.UpdateTrackerScrape(eRescued.Manifest.InfoHashV1, 7)
	t0 := time.Now().UTC().Add(-8 * time.Hour)
	store.RecordUpstreamCheck("dataset", "HuggingFaceFW/fineweb-2", catalog.UpstreamDeleted, "", t0)
	store.RecordUpstreamCheck("dataset", "HuggingFaceFW/fineweb-2", catalog.UpstreamDeleted, "", t0.Add(3*time.Hour))
	store.RecordUpstreamCheck("dataset", "HuggingFaceFW/fineweb-2", catalog.UpstreamDeleted, "", t0.Add(7*time.Hour))

	// 4. Unverified placeholder -> Not Archived (slate #64748b)
	_ = addFeedTestRepo(t, store, "model", "Qwen/NotYetIndexed", "", 0, "Placeholder", []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 1024},
	}, false)

	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})

	cases := []struct {
		name      string
		path      string
		wantText  string
		wantColor string
	}{
		{
			name:      "verified with 39 seeders (singular type)",
			path:      "/api/v1/badge/model/Qwen/Qwen3-32B.svg",
			wantText:  "Verified · 39 seeders",
			wantColor: badgeColorEmerald,
		},
		{
			name:      "verified with 39 seeders (plural models alias)",
			path:      "/api/v1/badge/models/Qwen/Qwen3-32B.svg",
			wantText:  "Verified · 39 seeders",
			wantColor: badgeColorEmerald,
		},
		{
			name:      "verified 0 peers (WebSeed active)",
			path:      "/api/v1/badge/model/Qwen/Qwen3-WebSeed.svg",
			wantText:  "Verified · WebSeed",
			wantColor: badgeColorTeal,
		},
		{
			name:      "rescued dataset (plural datasets alias)",
			path:      "/api/v1/badge/datasets/HuggingFaceFW/fineweb-2.svg",
			wantText:  "RESCUED · 7 seeders",
			wantColor: badgeColorAmber,
		},
		{
			name:      "unindexed placeholder",
			path:      "/api/v1/badge/model/Qwen/NotYetIndexed.svg",
			wantText:  "Not Archived",
			wantColor: badgeColorSlate,
		},
		{
			name:      "missing repo",
			path:      "/api/v1/badge/model/unknown/missing.svg",
			wantText:  "Not Archived",
			wantColor: badgeColorSlate,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("badge %s status=%d body=%s", tc.path, rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); ct != "image/svg+xml; charset=utf-8" {
				t.Errorf("Content-Type=%q, want image/svg+xml; charset=utf-8", ct)
			}
			wantCC := "public, max-age=300"
			if tc.wantText == "Not Archived" {
				wantCC = "public, max-age=30"
			}
			if cc := rec.Header().Get("Cache-Control"); cc != wantCC {
				t.Errorf("Cache-Control=%q, want %s", cc, wantCC)
			}
			if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
				t.Errorf("X-Content-Type-Options=%q, want nosniff", nosniff)
			}
			if csp := rec.Header().Get("Content-Security-Policy"); csp != badgeCSP {
				t.Errorf("Content-Security-Policy=%q, want %q", csp, badgeCSP)
			}
			etag := rec.Header().Get("ETag")
			if etag == "" || strings.HasPrefix(etag, "W/") || !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) {
				t.Errorf("expected strong quoted ETag (no W/), got %q", etag)
			}

			body := rec.Body.String()
			if !strings.Contains(body, "OpenFace") || !strings.Contains(body, tc.wantText) || !strings.Contains(body, tc.wantColor) {
				t.Fatalf("badge %s missing expected text %q or color %q:\n%s", tc.path, tc.wantText, tc.wantColor, body)
			}
			// Verify strictly valid XML.
			var parsed struct {
				XMLName xml.Name `xml:"svg"`
				Title   string   `xml:"title"`
			}
			if err := xml.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
				t.Fatalf("badge SVG failed xml.Unmarshal: %v\nbody=%s", err, body)
			}

			// Verify If-None-Match -> 304 Not Modified.
			req304 := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req304.Header.Set("If-None-Match", etag)
			rec304 := httptest.NewRecorder()
			h.ServeHTTP(rec304, req304)
			if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
				t.Fatalf("expected 304 Not Modified for %s, got code=%d len=%d", tc.path, rec304.Code, rec304.Body.Len())
			}

			// Verify HEAD returns 200 with empty body and matching ETag.
			recHead := httptest.NewRecorder()
			h.ServeHTTP(recHead, httptest.NewRequest(http.MethodHead, tc.path, nil))
			if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 || recHead.Header().Get("ETag") != etag {
				t.Fatalf("HEAD %s failed: code=%d len=%d etag=%q", tc.path, recHead.Code, recHead.Body.Len(), recHead.Header().Get("ETag"))
			}
		})
	}

	// Invalid badge paths rejected with 400 Bad Request.
	for _, bad := range []string{
		"/api/v1/badge/model/Qwen/Qwen3-32B",
		"/api/v1/badge/space/Qwen/Qwen3-32B.svg",
		"/api/v1/badge/model/.env/repo.svg",
		"/api/v1/badge/model/Qwen/a..b.svg",
		"/api/v1/badge/model/Qwen/..%2fsecret.svg",
		"/api/v1/badge/model/Qwen/a/b.svg",
		"/api/v1/badge/model/Qwen/bad<script>.svg",
	} {
		recBad := httptest.NewRecorder()
		h.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "https://openface.co"+bad, nil))
		if recBad.Code != http.StatusBadRequest {
			t.Errorf("invalid badge path %q expected 400, got %d", bad, recBad.Code)
		}
	}
	// Direct handler call with literal /../ traversal MUST return 400 even bypassing ServeMux clean-path 307.
	directBadge := newBadgeService(store, apiConfig{upstreamHF: "https://huggingface.co"})
	recBadgeTrav := httptest.NewRecorder()
	directBadge.handleBadge(recBadgeTrav, httptest.NewRequest(http.MethodGet, "https://openface.co/api/v1/badge/model/Qwen/../secret.svg", nil))
	if recBadgeTrav.Code != http.StatusBadRequest {
		t.Fatalf("SECURITY: direct badge traversal expected 400, got %d", recBadgeTrav.Code)
	}

	// Direct SVG XSS escaping test on renderBadgeSVG: hostile label, message, and color cannot inject XML/script!
	hostileSVG := renderBadgeSVG(
		`OpenFace"><script>alert(1)</script>`,
		`Verified & <script>alert("xss")</script> 'quote'`,
		`#10b981" onload="alert(2)`,
	)
	svgStr := string(hostileSVG)
	if strings.Contains(svgStr, "<script>") || strings.Contains(svgStr, `onload="alert`) {
		t.Fatalf("SECURITY: unescaped XSS payload in rendered SVG:\n%s", svgStr)
	}
	if !strings.Contains(svgStr, badgeColorSlate) {
		t.Fatalf("SECURITY: invalid injected color was not rejected to safe slate fallback:\n%s", svgStr)
	}
	var checkXML any
	if err := xml.Unmarshal(hostileSVG, &checkXML); err != nil {
		t.Fatalf("SECURITY: hostile SVG broke XML well-formedness: %v\nsvg=%s", err, svgStr)
	}
}
