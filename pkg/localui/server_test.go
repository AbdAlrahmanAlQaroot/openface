package localui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewServerRejectsNonLoopbackAndBadAPI(t *testing.T) {
	badAddrs := []string{"0.0.0.0:8787", "192.168.1.10:8787", "[::]:8787", "example.com:8787", "not-a-host"}
	for _, addr := range badAddrs {
		if _, err := NewServer(Config{ListenAddr: addr}); err == nil {
			t.Fatalf("expected error for non-loopback addr %q", addr)
		}
	}
	if _, err := NewServer(Config{ListenAddr: "127.0.0.1:8787", CatalogAPI: "file:///etc/passwd"}); err == nil {
		t.Fatalf("expected error for file:// catalog API")
	}
	if _, err := NewServer(Config{ListenAddr: "127.0.0.1:8787", CatalogAPI: "https://user:pass@openface.co"}); err == nil {
		t.Fatalf("expected error for catalog API with embedded credentials")
	}
	if _, err := NewServer(Config{ListenAddr: "127.0.0.1:8787", CatalogAPI: "https://openface.co?foo=bar"}); err == nil {
		t.Fatalf("expected error for catalog API with query string")
	}
	goodAddrs := []string{"127.0.0.1:8787", "[::1]:8787", "localhost:8787", "127.0.0.1:0"}
	for _, addr := range goodAddrs {
		if _, err := NewServer(Config{ListenAddr: addr}); err != nil {
			t.Fatalf("unexpected error for loopback addr %q: %v", addr, err)
		}
	}
}

func TestSecurityMiddlewareHostOriginCSRFAndCSP(t *testing.T) {
	srv, err := NewServer(Config{
		ListenAddr: "127.0.0.1:8787",
		CatalogAPI: "https://openface.co",
		Version:    "0.4.2",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// 1. DNS rebinding protection: non-loopback Host header must be rejected with 403.
	req := httptest.NewRequest(http.MethodGet, "http://evil.example.com/", nil)
	req.Host = "evil.example.com:8787"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback Host, got %d", rec.Code)
	}

	// 2. Valid loopback GET / returns HTML with strict CSP (no unsafe-inline in script-src) & CSRF meta.
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/", nil)
	req.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for GET /, got %d", rec.Code)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
		t.Fatalf("unexpected CSP header: %q", csp)
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("expected X-Frame-Options: DENY, got %q", rec.Header().Get("X-Frame-Options"))
	}
	if !strings.Contains(rec.Body.String(), srv.CSRFToken()) {
		t.Fatalf("expected CSRF token embedded in index HTML")
	}

	// 3. Embedded assets serve cleanly.
	for _, tc := range []struct {
		path string
		ct   string
	}{
		{"/app.js", "application/javascript"},
		{"/logo.png", "image/png"},
	} {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787"+tc.path, nil)
		r.Host = "127.0.0.1:8787"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), tc.ct) || w.Body.Len() == 0 {
			t.Fatalf("asset %s failed: code=%d ct=%q len=%d", tc.path, w.Code, w.Header().Get("Content-Type"), w.Body.Len())
		}
	}

	// 4. POST without CSRF token must be rejected.
	post := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/jobs/pull", strings.NewReader(`{"repo_id":"Qwen/Qwen3-0.6B"}`))
	post.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, post)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF token, got %d", rec.Code)
	}

	// 5. POST with valid CSRF token but cross-site Origin must be rejected.
	post = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/jobs/pull", strings.NewReader(`{"repo_id":"Qwen/Qwen3-0.6B"}`))
	post.Host = "127.0.0.1:8787"
	post.Header.Set("Origin", "https://attacker.example")
	post.Header.Set("X-OpenFace-Token", srv.CSRFToken())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, post)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site Origin, got %d", rec.Code)
	}
}

func TestInputValidationBlocksInjection(t *testing.T) {
	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		ExecutablePath: "/nonexistent/openface-test",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	badPullBodies := []string{
		`{"repo_id":"../etc/passwd"}`,
		`{"repo_id":"--help"}`,
		`{"repo_id":"Qwen/Qwen3;rm -rf /"}`,
		`{"repo_id":"Qwen/Qwen3","repo_type":"shell"}`,
		`{"repo_id":"Qwen/Qwen3","exact_file":"../../etc/passwd"}`,
		`{"repo_id":"Qwen/Qwen3","exact_file":"-flag.gguf"}`,
		`{"repo_id":"Qwen/Qwen3","include":"*.gguf","exact_file":"model.gguf"}`,
		`{"repo_id":"Qwen/Qwen3","include":"$(whoami)"}`,
		`{"repo_id":"Qwen/Qwen3","include":"-flag"}`,
		`{"repo_id":"Qwen/Qwen3","ollama":true,"ollama_name":"bad;name"}`,
		`{"repo_id":"Qwen/Qwen3","ollama":true,"ollama_name":"bad..name"}`,
	}
	for _, body := range badPullBodies {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/jobs/pull", strings.NewReader(body))
		req.Host = "127.0.0.1:8787"
		req.Header.Set("X-OpenFace-Token", srv.CSRFToken())
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for body %s, got %d (%s)", body, rec.Code, rec.Body.String())
		}
	}

	badSeedBodies := []string{
		`{"action":"rm -rf"}`,
		`{"action":"cap","max_upload":"5MB;id"}`,
		`{"action":"on","max_upload":"-10MB"}`,
	}
	for _, body := range badSeedBodies {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/seed/control", strings.NewReader(body))
		req.Host = "127.0.0.1:8787"
		req.Header.Set("X-OpenFace-Token", srv.CSRFToken())
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for seed body %s, got %d", body, rec.Code)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCatalogProxyAndStatusEndpoints(t *testing.T) {
	mockClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if strings.HasPrefix(r.URL.Path, "/api/v1/repos/model/Qwen/Qwen3-0.6B-GGUF") {
				rec.Header().Set("Content-Type", "application/json")
				_, _ = rec.WriteString(`{"manifest":{"repo_id":"Qwen/Qwen3-0.6B-GGUF","files":[{"path":"qwen3-Q4_K_M.gguf","size_bytes":420000000}]}}`)
			} else if r.URL.Path == "/api/v1/repos" {
				rec.Header().Set("Content-Type", "application/json")
				_, _ = rec.WriteString(`{"total":1,"items":[{"verified_org":true,"seeder_count":4,"manifest":{"repo_id":"Qwen/Qwen3-0.6B-GGUF","repo_type":"model","total_size_bytes":420000000}}]}`)
			} else {
				rec.WriteHeader(http.StatusNotFound)
			}
			return rec.Result(), nil
		}),
	}

	srv, err := NewServer(Config{
		ListenAddr: "127.0.0.1:8787",
		CatalogAPI: "https://openface.co",
		Version:    "0.4.2",
		HTTPClient: mockClient,
		StatusProvider: func() any {
			return map[string]any{
				"daemon_running":       true,
				"seeded_archive_count": 3,
				"upload_cap_bytes":     5_000_000,
			}
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Search proxy
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/catalog/search?q=Qwen&official=1", nil)
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("Qwen/Qwen3-0.6B-GGUF")) {
		t.Fatalf("unexpected search response: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Repo detail proxy
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/catalog/repo?type=model&repo=Qwen/Qwen3-0.6B-GGUF", nil)
	req.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("qwen3-Q4_K_M.gguf")) {
		t.Fatalf("unexpected repo detail response: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Bad repo ID blocked before proxying
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/catalog/repo?type=model&repo=../../secret", nil)
	req.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad repo query, got %d", rec.Code)
	}

	// Local status
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/local/status", nil)
	req.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for local status, got %d", rec.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal local status: %v", err)
	}
	if payload["version"] != "0.4.2" {
		t.Fatalf("expected version 0.4.2, got %v", payload["version"])
	}
	if rec.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Fatalf("expected CORP same-origin header, got %q", rec.Header().Get("Cross-Origin-Resource-Policy"))
	}

	// Cross-site Sec-Fetch-Site and foreign Origin on GET must both return 403.
	reqSite := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/logo.png", nil)
	reqSite.Host = "127.0.0.1:8787"
	reqSite.Header.Set("Sec-Fetch-Site", "cross-site")
	recSite := httptest.NewRecorder()
	h.ServeHTTP(recSite, reqSite)
	if recSite.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site GET /logo.png, got %d", recSite.Code)
	}

	reqOrig := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/catalog/search?q=qwen", nil)
	reqOrig.Host = "127.0.0.1:8787"
	reqOrig.Header.Set("Origin", "https://evil.example")
	recOrig := httptest.NewRecorder()
	h.ServeHTTP(recOrig, reqOrig)
	if recOrig.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign Origin GET, got %d", recOrig.Code)
	}
}

func TestSeedRemoveAndDedupeEndpoints(t *testing.T) {
	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       "/tmp/openface-seed-test",
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	h := srv.Handler()

	postJSON := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787"+path, strings.NewReader(body))
		req.Host = "127.0.0.1:8787"
		req.Header.Set("X-OpenFace-Token", srv.CSRFToken())
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. /api/seed/rm accepts valid repo_id and 64-char hex infohash, passing --home
	for _, repo := range []string{"Qwen/Qwen3-0.6B-FP8", strings.Repeat("a1", 32)} {
		rec := postJSON("/api/seed/rm", `{"repo":"`+repo+`"}`)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("seed/rm %q: expected 202, got %d (%s)", repo, rec.Code, rec.Body.String())
		}
		var job Job
		if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
			t.Fatalf("unmarshal seed/rm job: %v", err)
		}
		wantSeedRm := "seed rm --home " + filepath.FromSlash("/tmp/openface-seed-test") + " " + repo
		if len(job.Logs) == 0 || !strings.Contains(job.Logs[0], wantSeedRm) {
			t.Fatalf("unexpected seed/rm command line: %v", job.Logs)
		}
	}

	// Reject invalid/injection repo arguments on /api/seed/rm
	for _, bad := range []string{`{"repo":""}`, `{"repo":"--help"}`, `{"repo":"../etc/passwd"}`, `{"repo":"Qwen/foo;id"}`, `{"repo":"not-a-repo"}`} {
		rec := postJSON("/api/seed/rm", bad)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("seed/rm bad %s: expected 400, got %d", bad, rec.Code)
		}
	}

	// 2. /api/dedupe supports dry-run (default & explicit) and --apply
	recDry := postJSON("/api/dedupe", `{"dry_run":true,"apply":true,"dirs":["/tmp/hf-cache"],"min_size":"10MB"}`)
	if recDry.Code != http.StatusAccepted {
		t.Fatalf("dedupe dry_run: expected 202, got %d (%s)", recDry.Code, recDry.Body.String())
	}
	var dryJob Job
	if err := json.Unmarshal(recDry.Body.Bytes(), &dryJob); err != nil {
		t.Fatalf("unmarshal dryJob: %v", err)
	}
	wantDedupeDir := "dedupe --dir " + filepath.FromSlash("/tmp/hf-cache") + " --min-size 10MB"
	if len(dryJob.Logs) == 0 || strings.Contains(dryJob.Logs[0], "--apply") || !strings.Contains(dryJob.Logs[0], wantDedupeDir) {
		t.Fatalf("unexpected dedupe dry-run args: %v", dryJob.Logs)
	}

	recApply := postJSON("/api/dedupe", `{"apply":true,"dry_run":false,"dirs":["/tmp/hf-cache"]}`)
	if recApply.Code != http.StatusAccepted {
		t.Fatalf("dedupe apply: expected 202, got %d (%s)", recApply.Code, recApply.Body.String())
	}
	var applyJob Job
	if err := json.Unmarshal(recApply.Body.Bytes(), &applyJob); err != nil {
		t.Fatalf("unmarshal applyJob: %v", err)
	}
	if len(applyJob.Logs) == 0 || !strings.Contains(applyJob.Logs[0], "--apply") {
		t.Fatalf("expected --apply in dedupe job logs, got %v", applyJob.Logs)
	}

	for _, bad := range []string{
		`{"dirs":["-flag"]}`,
		`{"min_size":"0"}`,
		`{"min_size":"5MB;id"}`,
	} {
		rec := postJSON("/api/dedupe", bad)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("dedupe bad %s: expected 400, got %d", bad, rec.Code)
		}
	}
}

func TestRelaxedGlobAndOutDirValidation(t *testing.T) {
	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	h := srv.Handler()

	postPull := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/jobs/pull", strings.NewReader(body))
		req.Host = "127.0.0.1:8787"
		req.Header.Set("X-OpenFace-Token", srv.CSRFToken())
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Relaxed validGlobRe allows spaces, parentheses, +, @
	rec := postPull(`{"repo_id":"Qwen/Qwen3-GGUF","include":"Model (v2) +Q4@1-*.gguf","hf_cache":false,"out_dir":"./weights/qwen3 (v2)"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for relaxed glob + valid out_dir, got %d (%s)", rec.Code, rec.Body.String())
	}
	var job Job
	if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
		t.Fatalf("unmarshal pull job: %v", err)
	}
	wantOutArg := "--out " + filepath.FromSlash("weights/qwen3 (v2)")
	if len(job.Logs) == 0 || !strings.Contains(job.Logs[0], "--include Model (v2) +Q4@1-*.gguf") || !strings.Contains(job.Logs[0], wantOutArg) {
		t.Fatalf("unexpected pull args: %v", job.Logs)
	}
	if !strings.Contains(job.Logs[0], " --http ") || strings.Contains(job.Logs[0], " --p2p") {
		t.Fatalf("expected unchecked p2p=false to emit --http (not --p2p), got %v", job.Logs)
	}

	// Explicit p2p=true emits --p2p (not --http)
	recP2P := postPull(`{"repo_id":"Qwen/Qwen3-GGUF","p2p":true,"hf_cache":true}`)
	if recP2P.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for p2p=true pull, got %d (%s)", recP2P.Code, recP2P.Body.String())
	}
	var jobP2P Job
	if err := json.Unmarshal(recP2P.Body.Bytes(), &jobP2P); err != nil {
		t.Fatalf("unmarshal p2p pull job: %v", err)
	}
	if len(jobP2P.Logs) == 0 || !strings.Contains(jobP2P.Logs[0], " --p2p ") || strings.Contains(jobP2P.Logs[0], " --http") {
		t.Fatalf("expected p2p=true to emit --p2p (not --http), got %v", jobP2P.Logs)
	}

	// Shell metacharacters in glob or out_dir and traversal in out_dir must still be rejected
	for _, bad := range []string{
		`{"repo_id":"Qwen/Qwen3-GGUF","include":"foo;rm -rf /"}`,
		`{"repo_id":"Qwen/Qwen3-GGUF","include":"$(id)*.gguf"}`,
		`{"repo_id":"Qwen/Qwen3-GGUF","include":"../secret*.gguf"}`,
		`{"repo_id":"Qwen/Qwen3-GGUF","include":"-weird*.gguf"}`,
		`{"repo_id":"Qwen/Qwen3-GGUF","hf_cache":false,"out_dir":"../../etc/cron.d"}`,
		`{"repo_id":"Qwen/Qwen3-GGUF","hf_cache":false,"out_dir":"-bad-flag"}`,
		`{"repo_id":"Qwen/Qwen3-GGUF","hf_cache":false,"out_dir":"/tmp/ok;whoami"}`,
		`{"repo_id":"Qwen/Qwen3-GGUF","hf_cache":false,"out_dir":"/tmp/$(id)"}`,
	} {
		r := postPull(bad)
		if r.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d (%s)", bad, r.Code, r.Body.String())
		}
	}
}

func TestAsyncScanCancelAndSearchOffsetForwarding(t *testing.T) {
	var seenQuery string
	mockClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenQuery = r.URL.RawQuery
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			_, _ = rec.WriteString(`{"total":40,"items":[]}`)
			return rec.Result(), nil
		}),
	}
	srv, err := NewServer(Config{
		ListenAddr: "127.0.0.1:8787",
		CatalogAPI: "https://openface.co",
		HTTPClient: mockClient,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	h := srv.Handler()

	// Verify offset and health params are forwarded to upstream catalog
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/catalog/search?offset=18&health=rescued&type=dataset", nil)
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("search with offset/health failed: %d", rec.Code)
	}
	if !strings.Contains(seenQuery, "offset=18") || !strings.Contains(seenQuery, "health=rescued") || !strings.Contains(seenQuery, "type=dataset") {
		t.Fatalf("expected offset/health/type forwarded, got %q", seenQuery)
	}

	// Verify async scan starts non-blocking (202) and cancel clears scanning cleanly
	scanReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/cross-seed/scan", strings.NewReader(`{"auto":false,"dirs":["/nonexistent-openface-scan-dir"]}`))
	scanReq.Host = "127.0.0.1:8787"
	scanReq.Header.Set("X-OpenFace-Token", srv.CSRFToken())
	scanRec := httptest.NewRecorder()
	h.ServeHTTP(scanRec, scanReq)
	if scanRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for async scan, got %d (%s)", scanRec.Code, scanRec.Body.String())
	}

	cancelReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/cross-seed/scan/cancel", strings.NewReader(`{}`))
	cancelReq.Host = "127.0.0.1:8787"
	cancelReq.Header.Set("X-OpenFace-Token", srv.CSRFToken())
	cancelRec := httptest.NewRecorder()
	h.ServeHTTP(cancelRec, cancelReq)
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for scan cancel, got %d", cancelRec.Code)
	}
}
