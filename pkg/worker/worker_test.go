package worker

import (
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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWorkerPublishArchiveRetries5xAndFailsFastOn4xx(t *testing.T) {
	res := &hfclient.IndexResult{
		Manifest: &manifest.Manifest{
			RepoID:     "org/demo",
			RepoType:   "model",
			Revision:   "rev1",
			InfoHashV2: strings.Repeat("a", 64),
		},
		Pack: &torrentpack.PackResult{
			InfoHashV2:   strings.Repeat("a", 64),
			TorrentBytes: []byte("dummy"),
		},
	}

	// 1. 2 network errors + 3 HTTP 503s -> succeeds on 6th attempt (5th retry)!
	var attempts atomic.Int32
	w := New(Config{
		CatalogAPI:   "https://api.openface.test",
		WorkerID:     "worker-retry",
		PublishToken: "tok",
	})
	w.publishBackoffs = []time.Duration{
		time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond,
	}
	w.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			n := attempts.Add(1)
			if n <= 2 {
				return nil, errors.New("connection refused (API restarting)")
			}
			if n <= 5 {
				rec := httptest.NewRecorder()
				rec.WriteHeader(http.StatusServiceUnavailable)
				_, _ = rec.WriteString("restarting")
				return rec.Result(), nil
			}
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusCreated)
			_, _ = rec.WriteString(`{"status":"ok"}`)
			return rec.Result(), nil
		}),
	}
	if err := w.publishArchive(context.Background(), res); err != nil {
		t.Fatalf("expected publishArchive to succeed after 5 retries, got err=%v", err)
	}
	if got := attempts.Load(); got != 6 {
		t.Fatalf("expected exactly 6 attempts (1 initial + 5 retries), got %d", got)
	}

	// 2. Permanent 403 error fails fast on attempt 1 without retrying.
	attempts.Store(0)
	w.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			attempts.Add(1)
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusForbidden)
			_, _ = rec.WriteString("invalid token")
			return rec.Result(), nil
		}),
	}
	if err := w.publishArchive(context.Background(), res); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected 403 error, got %v", err)
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("expected fail-fast 1 attempt on 403, got %d", got)
	}
}

func TestWorkerRunOnceReportsStatusWithDetachedContextOnShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	var mu sync.Mutex
	var completedStatus string
	var completedErr string
	var completedCtxAlive bool

	w := New(Config{
		CatalogAPI: "https://api.openface.test",
		WorkerID:   "worker-shutdown",
	})
	w.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Path {
			case "/api/v1/archive/jobs/claim":
				_ = json.NewEncoder(rec).Encode(catalog.ArchiveJob{
					ID:       "job-1234",
					RepoID:   "org/shutdown-test",
					RepoType: "model",
					Revision: "main",
					Status:   "indexing",
				})
			case "/api/v1/archive/jobs/job-1234/complete":
				var body struct {
					Status string `json:"status"`
					Error  string `json:"error"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				completedStatus = body.Status
				completedErr = body.Error
				completedCtxAlive = r.Context().Err() == nil
				mu.Unlock()
				rec.WriteHeader(http.StatusOK)
				_, _ = rec.WriteString(`{"status":"failed"}`)
			default:
				rec.WriteHeader(http.StatusNotFound)
			}
			return rec.Result(), nil
		}),
	}
	// Trigger SIGTERM-like context cancellation during HF metadata fetch.
	w.hf = &hfclient.Client{
		BaseURL: "https://hf.test",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				cancel()
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader("")),
				}, context.Canceled
			}),
		},
	}

	processed, err := w.RunOnce(ctx)
	if !processed || err == nil {
		t.Fatalf("expected processed=true and error on canceled indexing, got processed=%v err=%v", processed, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if completedStatus != "failed" || !completedCtxAlive {
		t.Fatalf("expected detached reportJobStatus with status=failed and live ctx, got status=%q err=%q ctxAlive=%v",
			completedStatus, completedErr, completedCtxAlive)
	}
}
