package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openface-ai/openface/pkg/catalog"
)

// H-1: Public reads remain cross-origin readable, but CORS does not grant POST and any
// cross-site browser write (Sec-Fetch-Site: cross-site, foreign Origin, or opaque Origin: null)
// is rejected with 403 Forbidden (defeating browser-driven text/plain heartbeat spoofing).
func TestCORSDisallowsCrossSiteWritesAndHeartbeats(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})

	// 1. OPTIONS preflight must only advertise GET, HEAD, OPTIONS (never POST).
	recOpt := httptest.NewRecorder()
	h.ServeHTTP(recOpt, httptest.NewRequest(http.MethodOptions, "/api/v1/swarm/heartbeat", nil))
	if recOpt.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for OPTIONS, got %d", recOpt.Code)
	}
	allowMethods := recOpt.Header().Get("Access-Control-Allow-Methods")
	if strings.Contains(allowMethods, "POST") {
		t.Fatalf("SECURITY: CORS Allow-Methods must not grant POST: %q", allowMethods)
	}

	// 2. Cross-site text/plain heartbeat POSTs must be rejected with 403.
	hbBody := `{"peer_id":"evil-browser","region":"us","infohashes":[]}`
	cases := []struct {
		name, site, origin string
		want               int
	}{
		{"Sec-Fetch-Site cross-site", "cross-site", "", http.StatusForbidden},
		{"foreign Origin header", "", "https://evil-page.example", http.StatusForbidden},
		{"opaque null Origin", "", "null", http.StatusForbidden},
		{"same-origin browser POST", "same-origin", "http://openface.co", http.StatusOK},
		{"CLI / seeder without browser headers", "", "", http.StatusOK},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, "http://openface.co/api/v1/swarm/heartbeat", bytes.NewBufferString(hbBody))
		req.Header.Set("Content-Type", "text/plain")
		if tc.site != "" {
			req.Header.Set("Sec-Fetch-Site", tc.site)
		}
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got HTTP %d, want %d (body=%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}

	// 3. Cross-site GET read remains allowed.
	reqGet := httptest.NewRequest(http.MethodGet, "http://openface.co/api/v1/stats", nil)
	reqGet.Header.Set("Origin", "https://third-party-dashboard.example")
	reqGet.Header.Set("Sec-Fetch-Site", "cross-site")
	recGet := httptest.NewRecorder()
	h.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK || recGet.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("expected public GET cross-origin read to stay 200 with ACAO=*, got code=%d acao=%q",
			recGet.Code, recGet.Header().Get("Access-Control-Allow-Origin"))
	}
}

// L-6: HTTP job completion verifies indexing state and worker_id ownership.
func TestArchiveJobHTTPCompletionOwnershipAndWorkerCap(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := buildRouter(store, "", apiConfig{
		publishToken: "worker-tok",
		upstreamHF:   "https://huggingface.co",
	})

	job, err := store.SubmitArchiveJob("model", "Qwen/JobHTTP", "main", "tester")
	if err != nil {
		t.Fatal(err)
	}

	// Completing an unclaimed queued job returns 409 Conflict.
	reqUnclaimed := httptest.NewRequest(http.MethodPost, "/api/v1/archive/jobs/"+job.ID+"/complete",
		bytes.NewBufferString(`{"worker_id":"worker-1","status":"completed"}`))
	reqUnclaimed.Header.Set("Authorization", "Bearer worker-tok")
	recUnclaimed := httptest.NewRecorder()
	h.ServeHTTP(recUnclaimed, reqUnclaimed)
	if recUnclaimed.Code != http.StatusConflict {
		t.Fatalf("expected 409 completing unclaimed job, got %d (%s)", recUnclaimed.Code, recUnclaimed.Body.String())
	}

	// Claim with an oversized worker_id -> truncated to 64 chars.
	longWorker := strings.Repeat("x", 100)
	reqClaim := httptest.NewRequest(http.MethodPost, "/api/v1/archive/jobs/claim",
		bytes.NewBufferString(`{"worker_id":"`+longWorker+`"}`))
	reqClaim.Header.Set("Authorization", "Bearer worker-tok")
	recClaim := httptest.NewRecorder()
	h.ServeHTTP(recClaim, reqClaim)
	if recClaim.Code != http.StatusOK {
		t.Fatalf("expected 200 claiming job, got %d", recClaim.Code)
	}
	var claimed catalog.ArchiveJob
	if err := json.NewDecoder(recClaim.Body).Decode(&claimed); err != nil {
		t.Fatal(err)
	}
	if len(claimed.ClaimedBy) != 64 {
		t.Fatalf("expected claimed worker_id truncated to 64 chars in ClaimedBy, got %d", len(claimed.ClaimedBy))
	}
	if claimed.SubmittedBy != "tester" {
		t.Fatalf("expected original SubmittedBy=%q preserved after claim, got %q", "tester", claimed.SubmittedBy)
	}

	// Different worker attempting to complete returns 403 Forbidden.
	reqOther := httptest.NewRequest(http.MethodPost, "/api/v1/archive/jobs/"+job.ID+"/complete",
		bytes.NewBufferString(`{"worker_id":"intruder-worker","status":"failed","error":"nope"}`))
	reqOther.Header.Set("Authorization", "Bearer worker-tok")
	recOther := httptest.NewRecorder()
	h.ServeHTTP(recOther, reqOther)
	if recOther.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owning worker completion, got %d", recOther.Code)
	}

	// Owning worker succeeds.
	reqOwner := httptest.NewRequest(http.MethodPost, "/api/v1/archive/jobs/"+job.ID+"/complete",
		bytes.NewBufferString(`{"worker_id":"`+longWorker+`","status":"completed"}`))
	reqOwner.Header.Set("Authorization", "Bearer worker-tok")
	recOwner := httptest.NewRecorder()
	h.ServeHTTP(recOwner, reqOwner)
	if recOwner.Code != http.StatusOK {
		t.Fatalf("expected 200 for owning worker completion, got %d (%s)", recOwner.Code, recOwner.Body.String())
	}
}

// L-6: Omitting worker_id (or sending empty worker_id) on POST /api/v1/archive/jobs/{id}/complete
// must be rejected when the job was claimed by "worker-alpha", even with a valid publish token.
func TestArchiveJobCompleteRejectsOmittedWorkerID(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := buildRouter(store, "", apiConfig{
		publishToken: "worker-tok",
		upstreamHF:   "https://huggingface.co",
	})

	job, err := store.SubmitArchiveJob("model", "Qwen/JobEmptyWorker", "main", "tester")
	if err != nil {
		t.Fatal(err)
	}
	claimed, ok := store.ClaimNextArchiveJob("worker-alpha")
	if !ok || claimed.ID != job.ID || claimed.ClaimedBy != "worker-alpha" {
		t.Fatalf("ClaimNextArchiveJob failed: ok=%v claimed=%+v", ok, claimed)
	}

	// Both completely omitted worker_id and explicit empty worker_id must be rejected (403 Forbidden from ErrArchiveJobOwnership).
	for _, payload := range []string{
		`{"status":"completed"}`,
		`{"worker_id":"","status":"failed","error":"sabotage"}`,
		`{"worker_id":"   ","status":"completed"}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/archive/jobs/"+job.ID+"/complete", bytes.NewBufferString(payload))
		req.Header.Set("Authorization", "Bearer worker-tok")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("SECURITY (L-6): payload %s on worker-alpha job expected HTTP 403 Forbidden, got %d (%s)",
				payload, rec.Code, rec.Body.String())
		}
	}

	// Confirm the job is STILL in "indexing" state and can still be completed by "worker-alpha".
	reqAlpha := httptest.NewRequest(http.MethodPost, "/api/v1/archive/jobs/"+job.ID+"/complete",
		bytes.NewBufferString(`{"worker_id":"worker-alpha","status":"completed"}`))
	reqAlpha.Header.Set("Authorization", "Bearer worker-tok")
	recAlpha := httptest.NewRecorder()
	h.ServeHTTP(recAlpha, reqAlpha)
	if recAlpha.Code != http.StatusOK {
		t.Fatalf("expected owning worker-alpha completion to succeed (200), got %d (%s)", recAlpha.Code, recAlpha.Body.String())
	}
}
