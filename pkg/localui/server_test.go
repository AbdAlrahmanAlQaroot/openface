package localui

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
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
		Version:    "0.4.3",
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
		Version:    "0.4.3",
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
	if payload["version"] != "0.4.3" {
		t.Fatalf("expected version 0.4.3, got %v", payload["version"])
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

	// 1. /api/seed/rm accepts valid 1- and 2-segment repo_id and 64-char hex infohash, passing --home
	for _, repo := range []string{"gpt2", "Qwen/Qwen3-0.6B-FP8", strings.Repeat("a1", 32)} {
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
	for _, bad := range []string{`{"repo":""}`, `{"repo":"--help"}`, `{"repo":"../etc/passwd"}`, `{"repo":"Qwen/foo;id"}`, `{"repo":"foo..bar"}`, `{"repo":"foo..bar/baz"}`, `{"repo":"a/b/c"}`, `{"repo":".hidden"}`} {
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

func TestFindEndpointCSRFValidationAndProvenance(t *testing.T) {
	tmpDir := t.TempDir()
	matchedPath := filepath.Join(tmpDir, "model-00001-of-00001.safetensors")
	matchedBytes := []byte("openface-verified-tensor-weights-v1")
	if err := os.WriteFile(matchedPath, matchedBytes, 0o600); err != nil {
		t.Fatalf("write matched file: %v", err)
	}
	sum := sha256.Sum256(matchedBytes)
	matchedSHA := hex.EncodeToString(sum[:])

	unmatchedPath := filepath.Join(tmpDir, "random.bin")
	if err := os.WriteFile(unmatchedPath, []byte("unindexed-local-blob"), 0o600); err != nil {
		t.Fatalf("write unmatched file: %v", err)
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate witness key: %v", err)
	}
	pubHex := hex.EncodeToString(pub)

	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen3-0.6B-FP8",
		RepoType:       "model",
		Revision:       "abcdef1234567890",
		TotalSizeBytes: int64(len(matchedBytes)),
		PieceLength:    262144,
		InfoHashV2:     strings.Repeat("ab", 32),
		Files: []manifest.FileEntry{
			{Path: "model-00001-of-00001.safetensors", SizeBytes: int64(len(matchedBytes)), SHA256: matchedSHA},
		},
	}
	if err := m.Sign("localui-test-witness", priv); err != nil {
		t.Fatalf("sign manifest: %v", err)
	}
	entryLine, err := json.Marshal(catalog.Entry{
		Manifest:       m,
		HasTorrentBlob: true,
	})
	if err != nil {
		t.Fatalf("marshal catalog entry: %v", err)
	}

	mockClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if r.URL.Path == "/api/v1/snapshot/catalog.jsonl" {
				rec.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = rec.Write(append(entryLine, '\n'))
				return rec.Result(), nil
			}
			rec.WriteHeader(http.StatusNotFound)
			return rec.Result(), nil
		}),
	}

	srv, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://openface.co",
		SeedHome:         filepath.Join(tmpDir, "seed"),
		SnapshotCacheDir: filepath.Join(tmpDir, "cache"),
		TrustedWitnesses: pubHex,
		HTTPClient:       mockClient,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	h := srv.Handler()

	// 1. Missing CSRF token rejected with 403.
	noCSRF := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/find", strings.NewReader(`{"path":"`+filepath.ToSlash(matchedPath)+`"}`))
	noCSRF.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, noCSRF)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF on /api/find, got %d", rec.Code)
	}

	postFind := func(pathVal string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"path": pathVal})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/find", bytes.NewReader(body))
		req.Host = "127.0.0.1:8787"
		req.Header.Set("X-OpenFace-Token", srv.CSRFToken())
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// 2. Bad paths rejected with 400 (empty, directory, missing file, flag injection, traversal, control chars).
	badPaths := []string{
		"",
		"   ",
		tmpDir,
		filepath.Join(tmpDir, "does-not-exist.safetensors"),
		"-flag.safetensors",
		"../etc/passwd",
		"bad\npath.bin",
	}
	for _, bp := range badPaths {
		w := postFind(bp)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for bad path %q, got %d (%s)", bp, w.Code, w.Body.String())
		}
	}

	// 3. Valid local regular file returns verified provenance match.
	w := postFind(matchedPath)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for matched file, got %d (%s)", w.Code, w.Body.String())
	}
	var res struct {
		SHA256          string `json:"sha256"`
		SizeBytes       int64  `json:"size_bytes"`
		VerifiedCatalog int    `json:"verified_catalog"`
		Matches         []struct {
			RepoID      string   `json:"repo_id"`
			FilePath    string   `json:"file_path"`
			OfficialOrg bool     `json:"official_org"`
			Witnesses   []string `json:"witnesses"`
		} `json:"matches"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal find response: %v", err)
	}
	if res.SHA256 != matchedSHA || res.SizeBytes != int64(len(matchedBytes)) || res.VerifiedCatalog != 1 {
		t.Fatalf("unexpected find metadata: %+v", res)
	}
	if len(res.Matches) != 1 || res.Matches[0].RepoID != "Qwen/Qwen3-0.6B-FP8" || !res.Matches[0].OfficialOrg {
		t.Fatalf("unexpected find matches: %+v", res.Matches)
	}
	if len(res.Matches[0].Witnesses) != 1 || res.Matches[0].Witnesses[0] != "localui-test-witness" {
		t.Fatalf("expected verified witness label, got %+v", res.Matches[0].Witnesses)
	}

	// 4. Valid local file not in catalog returns 200 with empty matches.
	wMiss := postFind(unmatchedPath)
	if wMiss.Code != http.StatusOK {
		t.Fatalf("expected 200 for unmatched file, got %d (%s)", wMiss.Code, wMiss.Body.String())
	}
	var missRes struct {
		SHA256  string `json:"sha256"`
		Matches []any  `json:"matches"`
	}
	if err := json.Unmarshal(wMiss.Body.Bytes(), &missRes); err != nil {
		t.Fatalf("unmarshal unmatched find response: %v", err)
	}
	if len(missRes.SHA256) != 64 || len(missRes.Matches) != 0 {
		t.Fatalf("expected 64-hex sha256 and 0 matches, got %+v", missRes)
	}
}

func TestUpdateCheckEndpointAndCaching(t *testing.T) {
	var hits atomic.Int32
	mockClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			_, _ = rec.WriteString(`{"tag_name":"v9.9.9","html_url":"https://github.com/openface-ai/openface/releases/tag/v9.9.9"}`)
			return rec.Result(), nil
		}),
	}

	srv, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://openface.co",
		Version:          "0.4.3",
		UpdateCheckURL:   "https://api.github.com/repos/openface-ai/openface/releases/latest",
		UpdateHTTPClient: mockClient,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	h := srv.Handler()

	// 1. First request fetches GitHub release and reports update_available=true.
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/update-check", nil)
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/update-check, got %d", rec.Code)
	}
	var r1 updateCheckResult
	if err := json.Unmarshal(rec.Body.Bytes(), &r1); err != nil {
		t.Fatalf("unmarshal update-check: %v", err)
	}
	if !r1.UpdateAvailable || r1.LatestVersion != "9.9.9" || r1.CurrentVersion != "0.4.3" || r1.Cached {
		t.Fatalf("unexpected first update-check result: %+v", r1)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 upstream hit, got %d", hits.Load())
	}

	// 2. Second request is served from 6h in-memory cache (0 additional upstream hits).
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req)
	var r2 updateCheckResult
	if err := json.Unmarshal(rec2.Body.Bytes(), &r2); err != nil {
		t.Fatalf("unmarshal cached update-check: %v", err)
	}
	if !r2.UpdateAvailable || !r2.Cached || hits.Load() != 1 {
		t.Fatalf("expected cached update-check with 1 total hit, got %+v (hits=%d)", r2, hits.Load())
	}

	// 3. Running latest version reports update_available=false.
	srvUpToDate, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://openface.co",
		Version:          "9.9.9",
		UpdateCheckURL:   "https://api.github.com/repos/openface-ai/openface/releases/latest",
		UpdateHTTPClient: mockClient,
	})
	if err != nil {
		t.Fatalf("NewServer up-to-date: %v", err)
	}
	defer srvUpToDate.Close()
	rec3 := httptest.NewRecorder()
	srvUpToDate.Handler().ServeHTTP(rec3, req)
	var r3 updateCheckResult
	if err := json.Unmarshal(rec3.Body.Bytes(), &r3); err != nil {
		t.Fatalf("unmarshal up-to-date update-check: %v", err)
	}
	if r3.UpdateAvailable {
		t.Fatalf("expected update_available=false when running latest, got %+v", r3)
	}
}

func TestSeedConfigPresetsAndPersistence(t *testing.T) {
	seedHome := filepath.Join(t.TempDir(), "seed")
	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       seedHome,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	h := srv.Handler()

	// Missing CSRF rejected
	noCSRF := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/seed/config", strings.NewReader(`{"storage_budget":"1TB"}`))
	noCSRF.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, noCSRF)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF on /api/seed/config, got %d", rec.Code)
	}

	postCfg := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/seed/config", strings.NewReader(body))
		req.Host = "127.0.0.1:8787"
		req.Header.Set("X-OpenFace-Token", srv.CSRFToken())
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// Bad budgets rejected
	for _, bad := range []string{`{"storage_budget":"0"}`, `{"storage_budget":"-50GB"}`, `{"storage_budget":"50GB;id"}`, `{"storage_budget":"invalid"}`} {
		w := postCfg(bad)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for bad seed config %s, got %d", bad, w.Code)
		}
	}

	// Persist preset + pause state with apply_daemon
	w := postCfg(`{"storage_budget":"1tb","paused":true,"apply_daemon":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 saving seed config, got %d (%s)", w.Code, w.Body.String())
	}
	var saved struct {
		StorageBudget string `json:"storage_budget"`
		Paused        bool   `json:"paused"`
		Job           *Job   `json:"job"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil {
		t.Fatalf("unmarshal saved seed config: %v", err)
	}
	if saved.StorageBudget != "1TB" || !saved.Paused || saved.Job == nil {
		t.Fatalf("unexpected saved seed config: %+v", saved)
	}
	if len(saved.Job.Logs) == 0 || !strings.Contains(saved.Job.Logs[0], "seed off --keep-autostart") {
		t.Fatalf("expected pause job to pass --keep-autostart, got %v", saved.Job.Logs)
	}

	// Verify persisted across GET /api/seed/config and /api/local/status
	getReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/seed/config", nil)
	getReq.Host = "127.0.0.1:8787"
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), `"storage_budget":"1TB"`) {
		t.Fatalf("expected persisted 1TB budget in GET /api/seed/config, got %d %s", getRec.Code, getRec.Body.String())
	}
}

func TestFindConcurrencyCapReturns429(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "weights.safetensors")
	if err := os.WriteFile(filePath, []byte("localui-concurrency-cap-test"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	inFlight := make(chan struct{}, 4)
	release := make(chan struct{})
	mockClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			inFlight <- struct{}{}
			<-release
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/x-ndjson")
			return rec.Result(), nil
		}),
	}

	srv, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://openface.co",
		SeedHome:         filepath.Join(tmpDir, "seed"),
		SnapshotCacheDir: filepath.Join(tmpDir, "cache"),
		AllowUnverified:  true,
		HTTPClient:       mockClient,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	h := srv.Handler()

	doFind := func() *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"path": filePath, "refresh": true})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/find", bytes.NewReader(body))
		req.Host = "127.0.0.1:8787"
		req.Header.Set("X-OpenFace-Token", srv.CSRFToken())
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			codes[idx] = doFind().Code
		}(i)
	}

	// Wait until both semaphore slots are held inside the snapshot HTTP call.
	for i := 0; i < 2; i++ {
		select {
		case <-inFlight:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatalf("timed out waiting for find slot %d to enter handler", i)
		}
	}

	// 3rd concurrent /api/find must be rejected immediately with 429 Too Many Requests.
	third := doFind()
	if third.Code != http.StatusTooManyRequests {
		close(release)
		t.Fatalf("expected 429 when 2 /api/find requests are already active, got %d (%s)", third.Code, third.Body.String())
	}

	close(release)
	wg.Wait()
	for i, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("expected active /api/find #%d to succeed with 200, got %d", i, code)
		}
	}

	// Slots must be cleanly released afterward.
	fourth := doFind()
	if fourth.Code != http.StatusOK {
		t.Fatalf("expected subsequent /api/find to succeed with 200 after release, got %d (%s)", fourth.Code, fourth.Body.String())
	}
}

func TestUpdateCheckSingleflightAndNegativeErrorCache(t *testing.T) {
	// 1. 20 concurrent cold GET /api/update-check requests must issue EXACTLY 1 upstream call.
	var hits atomic.Int32
	gate := make(chan struct{})
	firstStarted := make(chan struct{})
	var startOnce sync.Once
	mockClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			startOnce.Do(func() { close(firstStarted) })
			<-gate
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			_, _ = rec.WriteString(`{"tag_name":"v9.9.9","html_url":"https://github.com/openface-ai/openface/releases/tag/v9.9.9"}`)
			return rec.Result(), nil
		}),
	}

	srv, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://openface.co",
		Version:          "0.4.3",
		UpdateCheckURL:   "https://api.github.com/repos/openface-ai/openface/releases/latest",
		UpdateHTTPClient: mockClient,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	h := srv.Handler()

	const n = 20
	var wg sync.WaitGroup
	results := make([]updateCheckResult, n)
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/update-check", nil)
			req.Host = "127.0.0.1:8787"
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			codes[idx] = rec.Code
			_ = json.Unmarshal(rec.Body.Bytes(), &results[idx])
		}(i)
	}

	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		close(gate)
		t.Fatalf("timed out waiting for singleflight leader to hit upstream")
	}
	// Give remaining goroutines a brief moment to join the in-flight channel before releasing.
	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()

	if got := hits.Load(); got != 1 {
		t.Fatalf("expected exactly 1 upstream request for %d concurrent cold calls, got %d", n, got)
	}
	for i := 0; i < n; i++ {
		if codes[i] != http.StatusOK || !results[i].UpdateAvailable || results[i].LatestVersion != "9.9.9" {
			t.Fatalf("caller %d got unexpected response code=%d res=%+v", i, codes[i], results[i])
		}
	}

	// 2. Upstream errors must be negatively cached (5m TTL) so retries never stampede upstream.
	var errHits atomic.Int32
	errClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			errHits.Add(1)
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusServiceUnavailable)
			return rec.Result(), nil
		}),
	}
	srvErr, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://openface.co",
		Version:          "0.4.3",
		UpdateCheckURL:   "https://api.github.com/repos/openface-ai/openface/releases/latest",
		UpdateHTTPClient: errClient,
	})
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	defer srvErr.Close()
	hErr := srvErr.Handler()

	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/update-check", nil)
		req.Host = "127.0.0.1:8787"
		rec := httptest.NewRecorder()
		hErr.ServeHTTP(rec, req)
		var r updateCheckResult
		if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
			t.Fatalf("unmarshal err result %d: %v", i, err)
		}
		if !strings.Contains(r.Error, "HTTP 503") {
			t.Fatalf("expected HTTP 503 error on attempt %d, got %+v", i, r)
		}
		if i > 0 && !r.Cached {
			t.Fatalf("expected negative error cache hit on attempt %d, got %+v", i, r)
		}
	}
	if got := errHits.Load(); got != 1 {
		t.Fatalf("expected negative error cache to coalesce to 1 upstream hit, got %d", got)
	}
}

func TestSeedConfigPauseKeepAutostart429AndConcurrentStatus(t *testing.T) {
	seedHome := filepath.Join(t.TempDir(), "seed")
	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       seedHome,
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
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// 1. Reject paused mutation when apply_daemon is false so disk never diverges from daemon reality.
	recReject := postJSON("/api/seed/config", `{"paused":true,"apply_daemon":false}`)
	if recReject.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when toggling paused with apply_daemon=false, got %d (%s)", recReject.Code, recReject.Body.String())
	}

	// 2. Valid Pause passes --keep-autostart and persists storage_budget + paused=true.
	recPause := postJSON("/api/seed/config", `{"storage_budget":"2TB","paused":true,"apply_daemon":true}`)
	if recPause.Code != http.StatusOK {
		t.Fatalf("expected 200 on pause, got %d (%s)", recPause.Code, recPause.Body.String())
	}
	var pauseResp struct {
		StorageBudget string `json:"storage_budget"`
		Paused        bool   `json:"paused"`
		Job           *Job   `json:"job"`
	}
	if err := json.Unmarshal(recPause.Body.Bytes(), &pauseResp); err != nil {
		t.Fatalf("unmarshal pauseResp: %v", err)
	}
	wantKeep := "seed off --keep-autostart --home " + filepath.Clean(seedHome)
	if pauseResp.Job == nil || len(pauseResp.Job.Logs) == 0 || !strings.Contains(pauseResp.Job.Logs[0], wantKeep) {
		t.Fatalf("expected pause command %q, got %+v", wantKeep, pauseResp.Job)
	}

	// 3. Saturate maxConcurrentJobs so startSubprocessJob fails with 429 and verify localui_config.json is NOT corrupted.
	srv.mu.Lock()
	for i := 0; i < maxConcurrentJobs; i++ {
		id := "busy-" + string(rune('a'+i))
		srv.jobs[id] = &Job{ID: id, Kind: "pull", Title: "busy", Status: "running"}
		srv.jobOrder = append(srv.jobOrder, id)
	}
	srv.mu.Unlock()

	recBusyCfg := postJSON("/api/seed/config", `{"storage_budget":"50GB","paused":false,"apply_daemon":true}`)
	if recBusyCfg.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on /api/seed/config when job queue is full, got %d (%s)", recBusyCfg.Code, recBusyCfg.Body.String())
	}
	recBusyCtrl := postJSON("/api/seed/control", `{"action":"on"}`)
	if recBusyCtrl.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on /api/seed/control when job queue is full, got %d (%s)", recBusyCtrl.Code, recBusyCtrl.Body.String())
	}

	srv.mu.Lock()
	afterBusy := srv.loadSeedUIConfig()
	srv.mu.Unlock()
	if afterBusy.StorageBudget != "2TB" || !afterBusy.Paused {
		t.Fatalf("expected 429 to leave localui_config.json untouched (2TB, paused=true), got %+v", afterBusy)
	}

	// Clear synthetic busy jobs before concurrent status + config race test.
	srv.mu.Lock()
	for i := 0; i < maxConcurrentJobs; i++ {
		id := "busy-" + string(rune('a'+i))
		delete(srv.jobs, id)
	}
	srv.mu.Unlock()

	// 4. Concurrent GET /api/local/status reads and POST /api/seed/config budget writes must be race-free.
	var wg sync.WaitGroup
	budgets := []string{"50GB", "100GB", "500GB", "1TB", "2TB"}
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/local/status", nil)
				req.Host = "127.0.0.1:8787"
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("concurrent status read failed: %d", rec.Code)
				}
			}
		}(i)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				b := budgets[(idx+j)%len(budgets)]
				rec := postJSON("/api/seed/config", `{"storage_budget":"`+b+`"}`)
				if rec.Code != http.StatusOK {
					t.Errorf("concurrent config write failed: %d (%s)", rec.Code, rec.Body.String())
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestLocalUIP2HardeningGrowShrinkHashReleaseURLCleanExtraDirAndCapUnpauses(t *testing.T) {
	// 1. hashOpenedRegularFile must detect BOTH shrinking AND growing files during hashing.
	tmpDir := t.TempDir()
	p := filepath.Join(tmpDir, "sample.bin")
	if err := os.WriteFile(p, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Exact size passes.
	f1, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hashOpenedRegularFile(context.Background(), f1, 10); err != nil {
		f1.Close()
		t.Fatalf("expected exact size 10 to hash cleanly, got %v", err)
	}
	f1.Close()

	// Shrinking file (expected 12, actual 10) fails.
	f2, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hashOpenedRegularFile(context.Background(), f2, 12); err == nil || !strings.Contains(err.Error(), "changed") {
		f2.Close()
		t.Fatalf("expected shrunk file mismatch error, got %v", err)
	}
	f2.Close()

	// Growing file (expected 8, actual 10) fails cleanly via LimitReader(expectedSize+1).
	f3, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hashOpenedRegularFile(context.Background(), f3, 8); err == nil || !strings.Contains(err.Error(), "grew") {
		f3.Close()
		t.Fatalf("expected grown file mismatch error, got %v", err)
	}
	f3.Close()

	// 2. Release URL check must require /releases/ prefix and reject ".." traversal.
	for _, badURL := range []string{
		"https://github.com/openface-ai/openface/issues/123",
		"https://github.com/openface-ai/openface/releases/../evil",
		"https://evil.example/releases/tag/v9.9.9",
	} {
		badClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "application/json")
				_, _ = rec.WriteString(`{"tag_name":"v9.9.9","html_url":"` + badURL + `"}`)
				return rec.Result(), nil
			}),
		}
		srv, err := NewServer(Config{
			ListenAddr:       "127.0.0.1:8787",
			CatalogAPI:       "https://openface.co",
			Version:          "0.4.3",
			UpdateCheckURL:   "https://api.github.com/repos/openface-ai/openface/releases/latest",
			UpdateHTTPClient: badClient,
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		res := srv.fetchUpdateCheck("0.4.3")
		srv.Close()
		wantFallback := "https://github.com/openface-ai/openface/releases/tag/v9.9.9"
		if res.ReleaseURL != wantFallback {
			t.Fatalf("expected bad release URL %q to fall back to %q, got %q", badURL, wantFallback, res.ReleaseURL)
		}
	}

	// 3. cleanExtraDir must expand ~, ~/..., and ~\... cleanly.
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if got, ok := cleanExtraDir("~/models"); !ok || got != filepath.Join(home, "models") {
			t.Fatalf("cleanExtraDir(~/models) = %q, %v; want %q", got, ok, filepath.Join(home, "models"))
		}
		if got, ok := cleanExtraDir(`~\models`); !ok || got != filepath.Join(home, "models") {
			t.Fatalf("cleanExtraDir(~\\models) = %q, %v; want %q", got, ok, filepath.Join(home, "models"))
		}
		if got, ok := cleanExtraDir("~"); !ok || got != filepath.Clean(home) {
			t.Fatalf("cleanExtraDir(~) = %q, %v; want %q", got, ok, filepath.Clean(home))
		}
	}

	// 4. handleSeedControl action="cap" must clear Paused=false in localui_config.json on success.
	seedHome := filepath.Join(tmpDir, "seed-cap")
	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       seedHome,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	srv.updateSeedPausedState(true)

	h := srv.Handler()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/seed/control", strings.NewReader(`{"action":"cap","max_upload":"5MB"}`))
	req.Host = "127.0.0.1:8787"
	req.Header.Set("X-OpenFace-Token", srv.CSRFToken())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for cap control, got %d (%s)", rec.Code, rec.Body.String())
	}
	srv.mu.Lock()
	afterCap := srv.loadSeedUIConfig()
	srv.mu.Unlock()
	if afterCap.Paused {
		t.Fatalf("expected action=cap to clear Paused=false in localui_config.json, got %+v", afterCap)
	}
}
