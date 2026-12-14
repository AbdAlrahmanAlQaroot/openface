package hfclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestStreamIndexParallelAndCheckpointResume(t *testing.T) {
	files := map[string][]byte{
		"config.json":                      []byte(`{"model_type":"demo"}`),
		"model-00001-of-00003.safetensors": bytes.Repeat([]byte("1"), 400*1024),
		"model-00002-of-00003.safetensors": bytes.Repeat([]byte("2"), 400*1024),
		"model-00003-of-00003.safetensors": bytes.Repeat([]byte("3"), 400*1024),
	}
	var failShard3 atomic.Bool
	failShard3.Store(true)

	var hitsMu sync.Mutex
	hits := map[string]int{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/models/org/demo-ckpt":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       "org/demo-ckpt",
				"sha":      "0123456789abcdef0123456789abcdef01234567",
				"tags":     []string{"safetensors"},
				"cardData": map[string]any{"license": "mit"},
			})
		case strings.HasPrefix(r.URL.Path, "/api/models/org/demo-ckpt/tree/"):
			var tree []map[string]any
			for p, b := range files {
				sum := sha256.Sum256(b)
				tree = append(tree, map[string]any{
					"type": "file",
					"path": p,
					"size": len(b),
					"oid":  hex.EncodeToString(sum[:]),
					"lfs": map[string]any{
						"oid":  hex.EncodeToString(sum[:]),
						"size": len(b),
					},
				})
			}
			_ = json.NewEncoder(w).Encode(tree)
		case strings.HasPrefix(r.URL.Path, "/org/demo-ckpt/resolve/0123456789abcdef0123456789abcdef01234567/"):
			rel := strings.TrimPrefix(r.URL.Path, "/org/demo-ckpt/resolve/0123456789abcdef0123456789abcdef01234567/")
			hitsMu.Lock()
			hits[rel]++
			hitsMu.Unlock()
			if rel == "model-00003-of-00003.safetensors" && failShard3.Load() {
				http.Error(w, "simulated transient disconnect", http.StatusBadRequest)
				return
			}
			b, ok := files[rel]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(b)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient("")
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()

	ckptDir := t.TempDir()

	// Run 1 (sequential with checkpoint): shards 1..2 + config succeed and checkpoint; shard 3 fails.
	_, err := c.StreamIndexRepo(context.Background(), IndexOptions{
		RepoType:       "model",
		RepoID:         "org/demo-ckpt",
		HashingThreads: 1,
		CheckpointDir:  ckptDir,
	})
	if err == nil {
		t.Fatal("expected run 1 to fail on shard 3")
	}

	hitsMu.Lock()
	hitsBeforeResume := map[string]int{}
	for k, v := range hits {
		hitsBeforeResume[k] = v
	}
	hitsMu.Unlock()

	// Run 2 (parallel with same checkpoint): shard 3 succeeds; previously checkpointed files MUST NOT be re-fetched!
	failShard3.Store(false)
	resumed, err := c.StreamIndexRepo(context.Background(), IndexOptions{
		RepoType:       "model",
		RepoID:         "org/demo-ckpt",
		HashingThreads: 4,
		CheckpointDir:  ckptDir,
	})
	if err != nil {
		t.Fatalf("resumed StreamIndexRepo failed: %v", err)
	}
	if resumed.Pack.ReusedFiles < 3 {
		t.Fatalf("expected at least 3 files reused from checkpoint, got %d", resumed.Pack.ReusedFiles)
	}

	hitsMu.Lock()
	for _, cached := range []string{"config.json", "model-00001-of-00003.safetensors", "model-00002-of-00003.safetensors"} {
		if hits[cached] != hitsBeforeResume[cached] {
			t.Fatalf("file %s was re-fetched during checkpoint resume (before=%d after=%d)", cached, hitsBeforeResume[cached], hits[cached])
		}
	}
	hitsMu.Unlock()

	// Run 3 (clean sequential without checkpoint): must match resumed InfoHashV2 and InfoHashV1 identically.
	clean, err := c.StreamIndexRepo(context.Background(), IndexOptions{
		RepoType:       "model",
		RepoID:         "org/demo-ckpt",
		HashingThreads: 1,
	})
	if err != nil {
		t.Fatalf("clean sequential StreamIndexRepo failed: %v", err)
	}
	if resumed.Pack.InfoHashV2 != clean.Pack.InfoHashV2 || resumed.Pack.InfoHashV1 != clean.Pack.InfoHashV1 {
		t.Fatalf("checkpoint/parallel infohash mismatch: got v1=%s v2=%s want v1=%s v2=%s",
			resumed.Pack.InfoHashV1, resumed.Pack.InfoHashV2, clean.Pack.InfoHashV1, clean.Pack.InfoHashV2)
	}
}

func TestParallelRangeReaderBoundedWorkersNoDeadlock(t *testing.T) {
	// Regression test for C1: with workers=2 (as used by --hashing-threads >= 3) and
	// 16 chunks (> cap(dispatchQ)=4), reading the entire stream must complete cleanly
	// without deadlocking and yield bit-identical bytes.
	payload := make([]byte, 16*64*1024)
	for i := range payload {
		payload[i] = byte((i*31 + 7) & 0xff)
	}
	wantSum := sha256.Sum256(payload)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			return
		}
		rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		parts := strings.Split(rng, "-")
		if len(parts) != 2 {
			http.Error(w, "bad range", http.StatusBadRequest)
			return
		}
		start, _ := strconv.Atoi(parts[0])
		end, _ := strconv.Atoi(parts[1])
		if end >= len(payload) {
			end = len(payload) - 1
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	rr := newParallelRangeReader(ctx, srv.Client(), srv.URL+"/shard.safetensors", "", int64(len(payload)), 2, 64*1024, nil)
	defer rr.Close()

	got, err := io.ReadAll(rr)
	if err != nil {
		t.Fatalf("ReadAll failed: %v", err)
	}
	gotSum := sha256.Sum256(got)
	if gotSum != wantSum {
		t.Fatalf("streamed bytes mismatch: got %x want %x", gotSum, wantSum)
	}
}

func TestCheckpointNeverPoisonsOnCorruptedLFSBytes(t *testing.T) {
	// Regression test for H1: a corrupted response with the expected byte length MUST NOT
	// be written into CheckpointDir, so the subsequent retry succeeds cleanly.
	good := bytes.Repeat([]byte("A"), 256*1024)
	corrupt := bytes.Repeat([]byte("X"), 256*1024)
	goodSum := sha256.Sum256(good)
	goodHex := hex.EncodeToString(goodSum[:])

	var serveCorrupt atomic.Bool
	serveCorrupt.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/models/org/poison-test":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":   "org/poison-test",
				"sha":  "1111111111111111111111111111111111111111",
				"tags": []string{"safetensors"},
			})
		case strings.HasPrefix(r.URL.Path, "/api/models/org/poison-test/tree/"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"type": "file",
					"path": "model.safetensors",
					"size": len(good),
					"oid":  goodHex,
					"lfs":  map[string]any{"oid": goodHex, "size": len(good)},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/org/poison-test/resolve/"):
			if serveCorrupt.Load() {
				_, _ = w.Write(corrupt)
				return
			}
			_, _ = w.Write(good)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient("")
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	ckptDir := t.TempDir()

	if _, err := c.StreamIndexRepo(context.Background(), IndexOptions{
		RepoType:       "model",
		RepoID:         "org/poison-test",
		HashingThreads: 2,
		CheckpointDir:  ckptDir,
	}); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch on corrupt run, got: %v", err)
	}

	serveCorrupt.Store(false)
	res, err := c.StreamIndexRepo(context.Background(), IndexOptions{
		RepoType:       "model",
		RepoID:         "org/poison-test",
		HashingThreads: 2,
		CheckpointDir:  ckptDir,
	})
	if err != nil {
		t.Fatalf("expected clean retry to succeed without poisoned checkpoint, got: %v", err)
	}
	if len(res.Manifest.Files) != 1 || res.Manifest.Files[0].SHA256 != goodHex {
		t.Fatalf("unexpected verified file after retry: %+v", res.Manifest.Files)
	}
}

func TestNewClientWithBaseURLLoopbackConnectsSafely(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/models/org/loopback-ok" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":  "org/loopback-ok",
				"sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	// Do NOT replace HTTPClient with srv.Client() — verify NewClientWithBaseURL's wired
	// fastfetch.NewSafeTransport allows explicit loopback baseURL while blocking private/metadata IPs.
	c := NewClientWithBaseURL(srv.URL, "")
	meta, err := c.FetchRepoMeta(context.Background(), "model", "org/loopback-ok")
	if err != nil {
		t.Fatalf("NewClientWithBaseURL loopback FetchRepoMeta failed: %v", err)
	}
	if meta.ID != "org/loopback-ok" || meta.SHA != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("unexpected loopback meta: %+v", meta)
	}
}
