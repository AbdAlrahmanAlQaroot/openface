package seeder

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMetricsHandlerBadgeSVGEndpointsAndXMLSafety(t *testing.T) {
	d, err := NewDaemon(Config{
		DataDir:       t.TempDir(),
		PeerID:        `peer-<script>"&test`,
		Region:        "eu-central",
		StorageBudget: 400_000_000_000,
		DryRun:        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	now := time.Now().UTC()
	d.stats.RecordSessionCounters(now, 3_900_000_000, 200_000_000, 4, 20, 399_950_000_000)
	d.mu.Lock()
	d.usedBytesSnap = 399_950_000_000
	d.adoptedSnap = []AdoptedSummary{
		{RepoID: "Qwen/Qwen3-0.6B-FP8", RepoType: "model", SizeBytes: 1_078_000_000, Full: true},
		{RepoID: "HuggingFaceFW/fineweb-2", RepoType: "dataset", SizeBytes: 4_840_000_000, Full: false, Slices: []string{"s00"}},
	}
	d.mu.Unlock()

	h := d.MetricsHandler()

	// 1. Default Shields-style pill badge (/badge.svg)
	recPill := httptest.NewRecorder()
	h.ServeHTTP(recPill, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9090/badge.svg", nil))
	if recPill.Code != http.StatusOK {
		t.Fatalf("/badge.svg status=%d", recPill.Code)
	}
	if ct := recPill.Header().Get("Content-Type"); ct != "image/svg+xml; charset=utf-8" {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if csp := recPill.Header().Get("Content-Security-Policy"); csp != localBadgeCSP {
		t.Fatalf("unexpected CSP: %q", csp)
	}
	if cc := recPill.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("unexpected Cache-Control: %q", cc)
	}
	pillBody := recPill.Body.String()
	for _, want := range []string{"OpenFace Seeder (Local)", "3.90 GB delivered", "2 archives", "milestones"} {
		if !strings.Contains(pillBody, want) {
			t.Fatalf("/badge.svg missing %q", want)
		}
	}
	var parsed any
	if err := xml.Unmarshal(recPill.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("/badge.svg is not valid XML: %v", err)
	}

	// 2. Compact contributor share card (/badge.svg?style=card) with XML escaping check
	recCard := httptest.NewRecorder()
	h.ServeHTTP(recCard, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9090/badge.svg?style=card", nil))
	if recCard.Code != http.StatusOK {
		t.Fatalf("/badge.svg?style=card status=%d", recCard.Code)
	}
	cardBody := recCard.Body.String()
	for _, want := range []string{"OpenFace Local Seeder", "100% Local", "3.90 GB", "399.95 GB", "2 archives", "eu-central"} {
		if !strings.Contains(cardBody, want) {
			t.Fatalf("/badge.svg?style=card missing %q", want)
		}
	}
	if strings.Contains(cardBody, "<script>") {
		t.Fatalf("SECURITY: unescaped <script> tag in SVG card output")
	}
	if err := xml.Unmarshal(recCard.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("/badge.svg?style=card is not valid XML: %v", err)
	}

	// 3. HEAD succeeds with empty body; POST returns 405.
	recHead := httptest.NewRecorder()
	h.ServeHTTP(recHead, httptest.NewRequest(http.MethodHead, "http://127.0.0.1:9090/badge.svg", nil))
	if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 {
		t.Fatalf("HEAD /badge.svg status=%d len=%d", recHead.Code, recHead.Body.Len())
	}
	recPost := httptest.NewRecorder()
	h.ServeHTTP(recPost, httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9090/badge.svg", nil))
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /badge.svg status=%d want 405", recPost.Code)
	}

	// 4. Dashboard HTML links to /badge.svg and Share Card SVG.
	recDash := httptest.NewRecorder()
	h.ServeHTTP(recDash, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9090/", nil))
	dashBody := recDash.Body.String()
	for _, want := range []string{`href="/badge.svg"`, `href="/badge.svg?style=card"`} {
		if !strings.Contains(dashBody, want) {
			t.Fatalf("dashboard HTML missing %q", want)
		}
	}
}
