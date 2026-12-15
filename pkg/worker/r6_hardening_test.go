package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/hfclient"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func TestWorkerRedactsPresignedURLsAndCredentialsInErrorsAndStatusPayloads(t *testing.T) {
	const (
		secretUser  = "WKR_USER_SECRET"
		secretPass  = "WKR_PASS_SECRET"
		secretSig   = "AMZ_SIG_SECRET_777"
		secretTok   = "AMZ_TOK_SECRET_888"
		presignedQS = "X-Amz-Signature=" + secretSig + "&X-Amz-Security-Token=" + secretTok
	)
	assertNoSecrets := func(t *testing.T, label, s string) {
		t.Helper()
		for _, sec := range []string{secretUser, secretPass, secretSig, secretTok} {
			if strings.Contains(s, sec) {
				t.Fatalf("SECURITY: %s leaked %q in %q", label, sec, s)
			}
		}
	}

	// 1. CheckRedirect redacts userinfo and presigned query parameters in redirect target.
	wRedir := New(Config{
		CatalogAPI:   "https://" + secretUser + ":" + secretPass + "@api.openface.test",
		WorkerID:     "worker-redact",
		PublishToken: "tok",
	})
	wRedir.publishBackoffs = []time.Duration{time.Millisecond}
	wRedir.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		hdr := make(http.Header)
		hdr.Set("Location", "https://"+secretUser+":"+secretPass+"@evil.example/cb?"+presignedQS+"#frag")
		return &http.Response{
			StatusCode: http.StatusTemporaryRedirect,
			Header:     hdr,
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    r,
		}, nil
	})
	_, err := wRedir.claimJob(context.Background())
	if !errors.Is(err, errWorkerRedirectBlocked) {
		t.Fatalf("expected errWorkerRedirectBlocked, got %v", err)
	}
	assertNoSecrets(t, "claimJob redirect error", err.Error())

	res := &hfclient.IndexResult{
		Manifest: &manifest.Manifest{RepoID: "org/demo", RepoType: "model", Revision: "rev1", InfoHashV2: strings.Repeat("a", 64)},
		Pack:     &torrentpack.PackResult{InfoHashV2: strings.Repeat("a", 64), TorrentBytes: []byte("dummy")},
	}
	err = wRedir.publishArchive(context.Background(), res)
	if !errors.Is(err, errWorkerRedirectBlocked) {
		t.Fatalf("expected errWorkerRedirectBlocked from publishArchive, got %v", err)
	}
	assertNoSecrets(t, "publishArchive redirect error", err.Error())

	err = wRedir.reportJobStatus(context.Background(), "job-1", "failed", "boom")
	if !errors.Is(err, errWorkerRedirectBlocked) {
		t.Fatalf("expected errWorkerRedirectBlocked from reportJobStatus, got %v", err)
	}
	assertNoSecrets(t, "reportJobStatus redirect error", err.Error())

	// 2. Transport error on credentialed CatalogAPI redacts userinfo in claimJob, publishArchive, reportJobStatus.
	wNetErr := New(Config{
		CatalogAPI: "https://" + secretUser + ":" + secretPass + "@api.openface.test",
		WorkerID:   "worker-neterr",
	})
	wNetErr.publishBackoffs = []time.Duration{time.Millisecond}
	wNetErr.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp refused")
	})
	_, err = wNetErr.claimJob(context.Background())
	if err == nil {
		t.Fatal("expected claimJob error")
	}
	assertNoSecrets(t, "claimJob Do error", err.Error())

	err = wNetErr.publishArchive(context.Background(), res)
	if err == nil {
		t.Fatal("expected publishArchive error")
	}
	assertNoSecrets(t, "publishArchive Do error", err.Error())

	err = wNetErr.reportJobStatus(context.Background(), "job-1", "failed", "boom")
	if err == nil {
		t.Fatal("expected reportJobStatus error")
	}
	assertNoSecrets(t, "reportJobStatus Do error", err.Error())

	// 3. RunOnce failure during HF indexing with redirected presigned CDN URL MUST NOT leak
	//    presigned query params or userinfo in either returned error or reportJobStatus payload!
	rev := strings.Repeat("a", 40)
	var reportedMu sync.Mutex
	var reportedErr string
	w := New(Config{
		CatalogAPI: "https://api.openface.test",
		WorkerID:   "worker-index-redact",
	})
	w.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		switch r.URL.Path {
		case "/api/v1/archive/jobs/claim":
			_ = json.NewEncoder(rec).Encode(catalog.ArchiveJob{
				ID:       "job-redact-1",
				RepoID:   "org/demo",
				RepoType: "model",
				Revision: rev,
				Status:   "indexing",
			})
		case "/api/v1/archive/jobs/job-redact-1/complete":
			var body struct {
				Status string `json:"status"`
				Error  string `json:"error"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			reportedMu.Lock()
			reportedErr = body.Error
			reportedMu.Unlock()
			rec.WriteHeader(http.StatusOK)
		default:
			rec.WriteHeader(http.StatusNotFound)
		}
		return rec.Result(), nil
	})
	w.hf = &hfclient.Client{
		BaseURL: "https://" + secretUser + ":" + secretPass + "@hf.test",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Path == "/api/models/org/demo":
					b, _ := json.Marshal(hfclient.RepoMeta{ID: "org/demo", SHA: rev})
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(b)), Request: r}, nil
				case strings.HasPrefix(r.URL.Path, "/api/models/org/demo/tree/"):
					b, _ := json.Marshal([]hfclient.TreeEntry{{Type: "file", Path: "weights.bin", Size: 64}})
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(b)), Request: r}, nil
				case r.URL.Host == "hf.test":
					hdr := make(http.Header)
					hdr.Set("Location", "https://"+secretUser+":"+secretPass+"@cdn.hf.co/blob?"+presignedQS)
					return &http.Response{StatusCode: http.StatusFound, Header: hdr, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
				default:
					return &http.Response{StatusCode: http.StatusForbidden, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("denied")), Request: r}, nil
				}
			}),
		},
	}

	processed, runErr := w.RunOnce(context.Background())
	if !processed || runErr == nil {
		t.Fatalf("expected processed=true and error, got processed=%v err=%v", processed, runErr)
	}
	assertNoSecrets(t, "RunOnce returned error", runErr.Error())
	reportedMu.Lock()
	gotReported := reportedErr
	reportedMu.Unlock()
	if gotReported == "" {
		t.Fatal("expected reportJobStatus failure payload to be recorded")
	}
	assertNoSecrets(t, "reportJobStatus failure payload", gotReported)
}

func TestWorkerClaimJobValidatesRepoTypeRepoIDAndRevisionBeforeIndexing(t *testing.T) {
	badJobs := []struct {
		name string
		job  catalog.ArchiveJob
	}{
		{"repo_type_traversal", catalog.ArchiveJob{ID: "job-1", RepoType: "../../evil", RepoID: "org/demo", Revision: "main"}},
		{"repo_type_uppercase", catalog.ArchiveJob{ID: "job-1", RepoType: "DATASET", RepoID: "org/demo", Revision: "main"}},
		{"repo_type_newline", catalog.ArchiveJob{ID: "job-1", RepoType: "model\nFAKE", RepoID: "org/demo", Revision: "main"}},
		{"repo_type_space", catalog.ArchiveJob{ID: "job-1", RepoType: " model", RepoID: "org/demo", Revision: "main"}},
		{"repo_id_empty", catalog.ArchiveJob{ID: "job-1", RepoType: "model", RepoID: "", Revision: "main"}},
		{"repo_id_dotdot", catalog.ArchiveJob{ID: "job-1", RepoType: "model", RepoID: "org/..", Revision: "main"}},
		{"repo_id_sub_dotdot", catalog.ArchiveJob{ID: "job-1", RepoType: "model", RepoID: "org/a..b", Revision: "main"}},
		{"repo_id_three_segs", catalog.ArchiveJob{ID: "job-1", RepoType: "model", RepoID: "a/b/c", Revision: "main"}},
		{"repo_id_newline", catalog.ArchiveJob{ID: "job-1", RepoType: "model", RepoID: "org/demo\nFAKE", Revision: "main"}},
		{"repo_id_query", catalog.ArchiveJob{ID: "job-1", RepoType: "model", RepoID: "org/demo?x=1", Revision: "main"}},
		{"rev_dot", catalog.ArchiveJob{ID: "job-1", RepoType: "model", RepoID: "org/demo", Revision: "."}},
		{"rev_traversal", catalog.ArchiveJob{ID: "job-1", RepoType: "model", RepoID: "org/demo", Revision: "../main"}},
		{"rev_slash", catalog.ArchiveJob{ID: "job-1", RepoType: "model", RepoID: "org/demo", Revision: "refs/main"}},
		{"rev_newline", catalog.ArchiveJob{ID: "job-1", RepoType: "model", RepoID: "org/demo", Revision: "main\nFAKE"}},
		{"rev_space", catalog.ArchiveJob{ID: "job-1", RepoType: "model", RepoID: "org/demo", Revision: "main rev"}},
	}

	for _, tc := range badJobs {
		t.Run(tc.name, func(t *testing.T) {
			var hfHits atomic.Int32
			var completeHits atomic.Int32
			w := New(Config{CatalogAPI: "https://api.openface.test", WorkerID: "worker-val"})
			w.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				if r.URL.Path == "/api/v1/archive/jobs/claim" {
					_ = json.NewEncoder(rec).Encode(tc.job)
				} else {
					completeHits.Add(1)
					rec.WriteHeader(http.StatusOK)
				}
				return rec.Result(), nil
			})
			w.hf = &hfclient.Client{
				BaseURL: "https://hf.test",
				HTTPClient: &http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						hfHits.Add(1)
						return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
					}),
				},
			}
			if _, err := w.claimJob(context.Background()); err == nil {
				t.Fatalf("SECURITY: claimJob accepted invalid job %+v", tc.job)
			}
			processed, err := w.RunOnce(context.Background())
			if processed || err == nil {
				t.Fatalf("SECURITY: RunOnce accepted invalid job %+v (processed=%v err=%v)", tc.job, processed, err)
			}
			if hfHits.Load() != 0 || completeHits.Load() != 0 {
				t.Fatalf("SECURITY: invalid job triggered hfHits=%d completeHits=%d", hfHits.Load(), completeHits.Load())
			}
		})
	}

	// Valid jobs (including empty RepoType normalized to "model", single-segment RepoID, and empty Revision) succeed.
	goodJobs := []struct {
		in       catalog.ArchiveJob
		wantType string
	}{
		{catalog.ArchiveJob{ID: "job-ok-1", RepoType: "", RepoID: "gpt2", Revision: ""}, "model"},
		{catalog.ArchiveJob{ID: "job-ok-2", RepoType: "dataset", RepoID: "HuggingFaceFW/fineweb-2", Revision: "main"}, "dataset"},
	}
	for _, tc := range goodJobs {
		w := New(Config{CatalogAPI: "https://api.openface.test", WorkerID: "worker-ok"})
		w.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			_ = json.NewEncoder(rec).Encode(tc.in)
			return rec.Result(), nil
		})
		got, err := w.claimJob(context.Background())
		if err != nil {
			t.Fatalf("claimJob rejected valid job %+v: %v", tc.in, err)
		}
		if got.RepoType != tc.wantType || got.RepoID != tc.in.RepoID || got.Revision != tc.in.Revision {
			t.Fatalf("unexpected claimed job: got=%+v wantType=%q", got, tc.wantType)
		}
	}
}

func TestWorkerRunDoesNotClaimSecondJobAfterContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var claimCalls atomic.Int32

	w := New(Config{
		CatalogAPI:   "https://api.openface.test",
		WorkerID:     "worker-cancel-loop",
		PollInterval: 5 * time.Second,
	})
	w.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		switch r.URL.Path {
		case "/api/v1/archive/jobs/claim":
			claimCalls.Add(1)
			_ = json.NewEncoder(rec).Encode(catalog.ArchiveJob{
				ID:       "job-cancel-1",
				RepoID:   "org/demo",
				RepoType: "model",
				Revision: "main",
				Status:   "indexing",
			})
		case "/api/v1/archive/jobs/job-cancel-1/complete":
			rec.WriteHeader(http.StatusOK)
		default:
			rec.WriteHeader(http.StatusNotFound)
		}
		return rec.Result(), nil
	})
	// Cancel ctx while RunOnce is processing the first job so RunOnce returns (processed=true, err!=nil).
	w.hf = &hfclient.Client{
		BaseURL: "https://hf.test",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				cancel()
				return nil, context.Canceled
			}),
		},
	}

	if err := w.Run(ctx); err != nil {
		t.Fatalf("Worker.Run returned unexpected error: %v", err)
	}
	if got := claimCalls.Load(); got != 1 {
		t.Fatalf("SECURITY/LIFECYCLE: Worker.Run made %d claim calls after context cancel (expected exactly 1)", got)
	}
}
