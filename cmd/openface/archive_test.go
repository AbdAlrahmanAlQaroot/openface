package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

func TestArchiveSubmissionAndWaitPolling(t *testing.T) {
	var polls atomic.Int32
	client := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/archive/jobs" {
				http.NotFound(w, r)
				return
			}
			switch r.Method {
			case http.MethodPost:
				var req struct {
					RepoType string `json:"repo_type"`
					RepoID   string `json:"repo_id"`
					Revision string `json:"revision"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(catalog.ArchiveJob{
					ID:       "job-001",
					RepoType: req.RepoType,
					RepoID:   req.RepoID,
					Revision: req.Revision,
					Status:   "queued",
				})
			case http.MethodGet:
				n := polls.Add(1)
				status := "indexing"
				if n >= 2 {
					status = "completed"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"count": 1,
					"items": []catalog.ArchiveJob{
						{
							ID:        "job-001",
							RepoType:  "model",
							RepoID:    "Qwen/Qwen3-0.6B-FP8",
							ClaimedBy: "witness-1",
							Status:    status,
						},
					},
				})
			}
		}),
	}

	// 1. Immediate submit (--json, no --wait).
	var jsonOut bytes.Buffer
	job, err := runArchiveSubmission(context.Background(), archiveSubmitOptions{
		APIURL:     "https://catalog.test",
		RepoID:     "Qwen/Qwen3-0.6B-FP8",
		RepoType:   "model",
		Revision:   "main",
		AsJSON:     true,
		HTTPClient: client,
		Out:        &jsonOut,
	})
	if err != nil || job == nil || job.ID != "job-001" || job.Status != "queued" {
		t.Fatalf("submit failed: job=%+v err=%v", job, err)
	}
	if !strings.Contains(jsonOut.String(), `"id": "job-001"`) {
		t.Fatalf("expected JSON job output, got:\n%s", jsonOut.String())
	}

	// 2. Submit with --wait polls cleanly until completed.
	var waitOut bytes.Buffer
	doneJob, err := runArchiveSubmission(context.Background(), archiveSubmitOptions{
		APIURL:          "https://catalog.test",
		RepoID:          "Qwen/Qwen3-0.6B-FP8",
		RepoType:        "model",
		Wait:            true,
		InitialInterval: 5 * time.Millisecond,
		MaxInterval:     15 * time.Millisecond,
		HTTPClient:      client,
		Out:             &waitOut,
	})
	if err != nil || doneJob == nil || doneJob.Status != "completed" {
		t.Fatalf("submit --wait failed: job=%+v err=%v", doneJob, err)
	}
	if polls.Load() < 2 || !strings.Contains(waitOut.String(), "completed") {
		t.Fatalf("expected >=2 polls and completed output, polls=%d out:\n%s", polls.Load(), waitOut.String())
	}

	// 3. Invalid repo ID and failed job error handling.
	if _, err := runArchiveSubmission(context.Background(), archiveSubmitOptions{
		APIURL:     "https://catalog.test",
		RepoID:     "../etc/passwd",
		HTTPClient: client,
	}); err == nil {
		t.Fatal("expected traversal repo ID to be rejected")
	}

	failClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(catalog.ArchiveJob{ID: "job-fail", RepoType: "model", RepoID: "org/bad", Status: "queued"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []catalog.ArchiveJob{{ID: "job-fail", RepoType: "model", RepoID: "org/bad", Status: "failed", Error: "repo exceeds limit"}},
			})
		}),
	}
	if _, err := runArchiveSubmission(context.Background(), archiveSubmitOptions{
		APIURL:          "https://catalog.test",
		RepoID:          "org/bad",
		Wait:            true,
		InitialInterval: 5 * time.Millisecond,
		MaxInterval:     10 * time.Millisecond,
		HTTPClient:      failClient,
		Out:             &bytes.Buffer{},
	}); err == nil || !strings.Contains(err.Error(), "repo exceeds limit") {
		t.Fatalf("expected failed job error with details, got %v", err)
	}

	// 4. Server returning empty job.ID must fail closed.
	emptyIDClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(catalog.ArchiveJob{ID: "", Status: "queued"})
		}),
	}
	if _, err := runArchiveSubmission(context.Background(), archiveSubmitOptions{
		APIURL:     "https://catalog.test",
		RepoID:     "org/empty-id",
		HTTPClient: emptyIDClient,
		Out:        &bytes.Buffer{},
	}); err == nil || !strings.Contains(err.Error(), "empty job ID") {
		t.Fatalf("expected empty job ID to fail closed, got %v", err)
	}

	// 5. Dataset tracking command includes `--type dataset`.
	var dsOut bytes.Buffer
	if _, err := runArchiveSubmission(context.Background(), archiveSubmitOptions{
		APIURL:     "https://catalog.test",
		RepoID:     "org/my-dataset",
		RepoType:   "dataset",
		HTTPClient: client,
		Out:        &dsOut,
	}); err != nil {
		t.Fatalf("dataset archive submit failed: %v", err)
	}
	if !strings.Contains(dsOut.String(), "openface archive --type dataset --wait org/my-dataset") {
		t.Fatalf("expected `--type dataset` in printed track command, got:\n%s", dsOut.String())
	}

	// 6. Job ages off top-50 queue -> fallback GET /api/v1/repos/<type>/<repo> detects completion!
	agedOffClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/api/v1/archive/jobs" && r.Method == http.MethodPost:
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(catalog.ArchiveJob{ID: "job-aged", RepoType: "dataset", RepoID: "org/aged-ds", Status: "queued"})
			case r.URL.Path == "/api/v1/archive/jobs" && r.Method == http.MethodGet:
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []catalog.ArchiveJob{}})
			case r.URL.Path == "/api/v1/repos/dataset/org/aged-ds":
				_ = json.NewEncoder(w).Encode(catalog.Entry{
					HasTorrentBlob: true,
					Manifest:       manifest.Manifest{RepoType: "dataset", RepoID: "org/aged-ds", InfoHashV2: strings.Repeat("a", 64), Revision: "rev123"},
				})
			default:
				http.NotFound(w, r)
			}
		}),
	}
	agedJob, err := runArchiveSubmission(context.Background(), archiveSubmitOptions{
		APIURL:          "https://catalog.test",
		RepoID:          "org/aged-ds",
		RepoType:        "dataset",
		Wait:            true,
		InitialInterval: 5 * time.Millisecond,
		MaxInterval:     10 * time.Millisecond,
		HTTPClient:      agedOffClient,
		Out:             &bytes.Buffer{},
	})
	if err != nil || agedJob == nil || agedJob.Status != "completed" {
		t.Fatalf("expected aged-off job to complete via repo fallback, got job=%+v err=%v", agedJob, err)
	}

	// 7. Job disappears and repo is not indexed -> fail cleanly after consecutive misses!
	missingClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/archive/jobs" && r.Method == http.MethodPost {
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(catalog.ArchiveJob{ID: "job-lost", RepoType: "model", RepoID: "org/lost", Status: "queued"})
				return
			}
			if r.URL.Path == "/api/v1/archive/jobs" && r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []catalog.ArchiveJob{}})
				return
			}
			http.NotFound(w, r)
		}),
	}
	if _, err := runArchiveSubmission(context.Background(), archiveSubmitOptions{
		APIURL:          "https://catalog.test",
		RepoID:          "org/lost",
		Wait:            true,
		InitialInterval: 2 * time.Millisecond,
		MaxInterval:     5 * time.Millisecond,
		HTTPClient:      missingClient,
		Out:             &bytes.Buffer{},
	}); err == nil || !strings.Contains(err.Error(), "consecutive polls") {
		t.Fatalf("expected failure after consecutive misses, got %v", err)
	}
}

func TestArchiveWaitRevisionMismatchDoesNotFalseComplete(t *testing.T) {
	oldSHA := strings.Repeat("1", 40)
	newSHA := strings.Repeat("2", 40)

	// 1. Catalog still serves oldSHA while user requested --revision newSHA --wait and job aged off queue:
	//    MUST NOT false-complete on stale catalog revision!
	staleClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/api/v1/archive/jobs" && r.Method == http.MethodPost:
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(catalog.ArchiveJob{
					ID: "job-rev-stale", RepoType: "model", RepoID: "org/rev-model", Revision: newSHA, Status: "queued",
				})
			case r.URL.Path == "/api/v1/archive/jobs" && r.Method == http.MethodGet:
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []catalog.ArchiveJob{}})
			case r.URL.Path == "/api/v1/repos/model/org/rev-model":
				_ = json.NewEncoder(w).Encode(catalog.Entry{
					HasTorrentBlob: true,
					Manifest: manifest.Manifest{
						RepoType:   "model",
						RepoID:     "org/rev-model",
						InfoHashV2: strings.Repeat("a", 64),
						Revision:   oldSHA, // stale revision!
					},
				})
			default:
				http.NotFound(w, r)
			}
		}),
	}
	if _, err := runArchiveSubmission(context.Background(), archiveSubmitOptions{
		APIURL:          "https://catalog.test",
		RepoID:          "org/rev-model",
		RepoType:        "model",
		Revision:        newSHA,
		Wait:            true,
		InitialInterval: 2 * time.Millisecond,
		MaxInterval:     5 * time.Millisecond,
		HTTPClient:      staleClient,
		Out:             &bytes.Buffer{},
	}); err == nil || !strings.Contains(err.Error(), "consecutive polls") {
		t.Fatalf("stale catalog revision %s must NOT false-complete --revision %s --wait; got err=%v", oldSHA, newSHA, err)
	}

	// 2. Once catalog transitions from oldSHA -> newSHA, --revision newSHA --wait completes cleanly!
	var repoChecks atomic.Int32
	transitionClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/api/v1/archive/jobs" && r.Method == http.MethodPost:
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(catalog.ArchiveJob{
					ID: "job-rev-ok", RepoType: "model", RepoID: "org/rev-model", Revision: newSHA, Status: "queued",
				})
			case r.URL.Path == "/api/v1/archive/jobs" && r.Method == http.MethodGet:
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []catalog.ArchiveJob{}})
			case r.URL.Path == "/api/v1/repos/model/org/rev-model":
				rev := oldSHA
				if repoChecks.Add(1) >= 3 {
					rev = newSHA
				}
				_ = json.NewEncoder(w).Encode(catalog.Entry{
					HasTorrentBlob: true,
					Manifest: manifest.Manifest{
						RepoType:   "model",
						RepoID:     "org/rev-model",
						InfoHashV2: strings.Repeat("b", 64),
						Revision:   rev,
					},
				})
			default:
				http.NotFound(w, r)
			}
		}),
	}
	doneJob, err := runArchiveSubmission(context.Background(), archiveSubmitOptions{
		APIURL:          "https://catalog.test",
		RepoID:          "org/rev-model",
		RepoType:        "model",
		Revision:        newSHA,
		Wait:            true,
		InitialInterval: 2 * time.Millisecond,
		MaxInterval:     5 * time.Millisecond,
		HTTPClient:      transitionClient,
		Out:             &bytes.Buffer{},
	})
	if err != nil || doneJob == nil || doneJob.Status != "completed" {
		t.Fatalf("expected completion once catalog serves %s, got job=%+v err=%v", newSHA, doneJob, err)
	}
	if repoChecks.Load() < 3 {
		t.Fatalf("expected at least 3 catalog checks (skipping stale oldSHA), got %d", repoChecks.Load())
	}

	// 3. Mutable branch names ("main", "master") still accept resolved commit SHAs in catalog fallback.
	for _, branch := range []string{"main", "master"} {
		job, err := runArchiveSubmission(context.Background(), archiveSubmitOptions{
			APIURL:          "https://catalog.test",
			RepoID:          "org/rev-model",
			RepoType:        "model",
			Revision:        branch,
			Wait:            true,
			InitialInterval: 2 * time.Millisecond,
			MaxInterval:     5 * time.Millisecond,
			HTTPClient:      staleClient,
			Out:             &bytes.Buffer{},
		})
		if err != nil || job == nil || job.Status != "completed" {
			t.Fatalf("expected mutable branch %q to accept resolved catalog SHA, got job=%+v err=%v", branch, job, err)
		}
	}
}
