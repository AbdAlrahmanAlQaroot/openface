package hfclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHFClientValidatesRepoIDAndRelPathAcrossAllEntrypoints(t *testing.T) {
	var hits atomic.Int32
	c := &Client{
		BaseURL: "https://hf.mock",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				hits.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{}`)),
					Request:    req,
				}, nil
			}),
		},
	}

	badRepos := []string{
		"",
		".",
		"..",
		"../x",
		"../etc/passwd",
		"org/..",
		"org/a..b",
		"/org/repo",
		"org/repo/",
		"a/b/c",
		"org/repo/extra",
		"org/repo:bad",
		"org/repo;x",
		"org/repo[0]",
		"org/repo?foo=bar",
		"org/repo#frag",
		"org/repo@rev",
		`org\repo`,
		"org/repo%2f..",
		"org/repo name",
		"org/r\u00e9po",
		"org/repo\nX-Inject: 1",
	}
	for _, bad := range badRepos {
		if _, err := c.FetchRepoMeta(context.Background(), "model", bad); err == nil {
			t.Errorf("SECURITY: FetchRepoMeta accepted invalid repoID %q", bad)
		}
		if _, err := c.FetchRepoTreePrefix(context.Background(), "model", bad, "main", ""); err == nil {
			t.Errorf("SECURITY: FetchRepoTreePrefix accepted invalid repoID %q", bad)
		}
		if _, err := c.StreamIndexPartitions(context.Background(), IndexOptions{RepoType: "model", RepoID: bad}); err == nil {
			t.Errorf("SECURITY: StreamIndexPartitions accepted invalid repoID %q", bad)
		}
		if _, err := c.OpenFileStream(context.Background(), "model", bad, "main", "config.json", 10, nil); err == nil {
			t.Errorf("SECURITY: OpenFileStream accepted invalid repoID %q", bad)
		}
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("SECURITY: invalid repoIDs triggered %d upstream HTTP request(s)", got)
	}

	// Official single-segment Hugging Face repos MUST succeed across entrypoints!
	for _, good := range []string{"gpt2", "bert-base-uncased", "t5-small", "squad", "wikitext"} {
		if _, err := c.FetchRepoMeta(context.Background(), "model", good); err != nil {
			t.Errorf("expected valid single-segment repo %q to succeed in FetchRepoMeta, got %v", good, err)
		}
	}

	// Hostile TreeEntry.Path returned from upstream MUST be rejected by FetchRepoTreePrefix!
	for _, badPath := range []string{"../escape.bin", "/etc/passwd", `a\b`, "a//b", "a/./b", "a?x=1", "a#frag", "a\x00b"} {
		treeClient := &Client{
			BaseURL: "https://hf.mock",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					body, _ := json.Marshal([]TreeEntry{{Type: "file", Path: badPath, Size: 4}})
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(bytes.NewReader(body)),
						Request:    req,
					}, nil
				}),
			},
		}
		if _, err := treeClient.FetchRepoTreePrefix(context.Background(), "model", "org/repo", "main", ""); err == nil {
			t.Errorf("SECURITY: FetchRepoTreePrefix accepted hostile TreeEntry.Path %q", badPath)
		}
	}
}

type repeatingReader struct {
	chunk []byte
	rem   int64
}

func (r *repeatingReader) Read(p []byte) (int, error) {
	if r.rem <= 0 {
		return 0, io.EOF
	}
	n := len(p)
	if int64(n) > r.rem {
		n = int(r.rem)
	}
	copied := 0
	for copied < n {
		k := copy(p[copied:n], r.chunk)
		copied += k
	}
	r.rem -= int64(copied)
	return copied, nil
}

func TestHFClientBoundedJSONDecodeCapsMetaAndTree(t *testing.T) {
	// 1. FetchRepoMeta > 8 MiB fails closed with cap error.
	metaClient := &Client{
		BaseURL: "https://hf.mock",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(&repeatingReader{chunk: bytes.Repeat([]byte(" "), 64*1024), rem: maxRepoMetaBytes + 1024}),
					Request:    req,
				}, nil
			}),
		},
	}
	if _, err := metaClient.FetchRepoMeta(context.Background(), "model", "org/huge-meta"); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("SECURITY: FetchRepoMeta must reject >8 MiB response, got %v", err)
	}

	// 2. FetchRepoTreePrefix page > 64 MiB fails closed with cap error.
	treeClient := &Client{
		BaseURL: "https://hf.mock",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(&repeatingReader{chunk: bytes.Repeat([]byte(" "), 64*1024), rem: maxTreePageBytes + 1024}),
					Request:    req,
				}, nil
			}),
		},
	}
	if _, err := treeClient.FetchRepoTreePrefix(context.Background(), "model", "org/huge-tree", "main", ""); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("SECURITY: FetchRepoTreePrefix must reject >64 MiB tree page, got %v", err)
	}
}

func TestHFClientZeroByteFileSizeMismatchRejected(t *testing.T) {
	rev := "abcdef0123456789abcdef0123456789abcdef01"
	c := &Client{
		BaseURL: "https://hf.mock",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch {
				case req.URL.Path == "/api/models/org/zero-drift":
					body, _ := json.Marshal(RepoMeta{ID: "org/zero-drift", SHA: rev})
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
				case strings.HasPrefix(req.URL.Path, "/api/models/org/zero-drift/tree/"):
					body, _ := json.Marshal([]TreeEntry{{Type: "file", Path: "empty.txt", Size: 0}})
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
				default:
					// Serve non-empty bytes for a file declared as Size: 0!
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("unexpected-data")), Request: req}, nil
				}
			}),
		},
	}
	if _, err := c.StreamIndexRepo(context.Background(), IndexOptions{RepoType: "model", RepoID: "org/zero-drift"}); err == nil || !strings.Contains(err.Error(), "size mismatch") {
		t.Fatalf("SECURITY: expected size mismatch error for 0-byte file returning non-empty body, got %v", err)
	}
}

func TestParallelRangeReaderValidatesContentRangeAndRetries(t *testing.T) {
	origBackoff := rangeRetryBackoff
	rangeRetryBackoff = func(int, string) time.Duration { return time.Millisecond }
	defer func() { rangeRetryBackoff = origBackoff }()

	payload := bytes.Repeat([]byte("R"), 64*1024) // 2 chunks of 32 KiB

	// 1. Persistent mismatched Content-Range fails with Content-Range error.
	badClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hdr := make(http.Header)
			hdr.Set("Content-Range", "bytes 0-10/65536") // wrong range
			return &http.Response{
				StatusCode: http.StatusPartialContent,
				Header:     hdr,
				Body:       io.NopCloser(bytes.NewReader(payload[:32*1024])),
				Request:    req,
			}, nil
		}),
	}
	rrBad := newParallelRangeReader(context.Background(), badClient, "https://huggingface.co/org/repo/resolve/main/a.bin", "", int64(len(payload)), 2, 32*1024, nil)
	_, err := io.ReadAll(rrBad)
	_ = rrBad.Close()
	if err == nil || !strings.Contains(err.Error(), "Content-Range") {
		t.Fatalf("SECURITY: expected Content-Range mismatch error, got %v", err)
	}

	// 2. Transient bad Content-Range on attempt 1 retries and succeeds on attempt 2!
	var hits atomic.Int32
	flakyClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rng := strings.TrimPrefix(req.Header.Get("Range"), "bytes=")
			if rng == "0-0" {
				hdr := make(http.Header)
				hdr.Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(payload)))
				return &http.Response{StatusCode: http.StatusPartialContent, Header: hdr, Body: io.NopCloser(bytes.NewReader(payload[:1])), Request: req}, nil
			}
			parts := strings.SplitN(rng, "-", 2)
			start, _ := strconv.Atoi(parts[0])
			end, _ := strconv.Atoi(parts[1])
			hdr := make(http.Header)
			if hits.Add(1) == 1 {
				hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)+999))
			} else {
				hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			}
			return &http.Response{
				StatusCode: http.StatusPartialContent,
				Header:     hdr,
				Body:       io.NopCloser(bytes.NewReader(payload[start : end+1])),
				Request:    req,
			}, nil
		}),
	}
	rrOK := newParallelRangeReader(context.Background(), flakyClient, "https://huggingface.co/org/repo/resolve/main/a.bin", "", int64(len(payload)), 2, 32*1024, nil)
	defer rrOK.Close()
	got, err := io.ReadAll(rrOK)
	if err != nil {
		t.Fatalf("expected retry after transient invalid Content-Range to succeed, got %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch after Content-Range retry")
	}
	if hits.Load() < 3 {
		t.Fatalf("expected retry on bad Content-Range (>=3 chunk hits), got %d", hits.Load())
	}
}
