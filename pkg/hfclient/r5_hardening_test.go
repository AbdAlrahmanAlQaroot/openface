package hfclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSingleSegmentHFReposValidationCacheAndStreamIndex(t *testing.T) {
	// 1. validateRepoID accepts canonical 1-segment and 2-segment HF repos and rejects hostile inputs.
	for _, good := range []string{"gpt2", "bert-base-uncased", "t5-small", "squad", "wikitext", "Qwen/Qwen3-0.6B-FP8", "org_1/model.v2-beta"} {
		got, err := validateRepoID(good)
		if err != nil || got != good {
			t.Errorf("validateRepoID(%q) = (%q, %v), want (%q, nil)", good, got, err, good)
		}
	}
	for _, bad := range []string{
		"", "   ", ".", "..", "../x", "a/b/c", "org/..", "org/.", "org/a..b", "a..b",
		"/gpt2", "gpt2/", "org/repo:bad", "org/repo;x", "org/repo[0]", "org/repo?k=v",
		"org/repo#frag", "org/repo@rev", "org/repo%20x", "org/repo name", "org/r\u00e9po",
		"org/repo\r", "org/repo\n", "org/repo\x00",
	} {
		if _, err := validateRepoID(bad); err == nil {
			t.Errorf("SECURITY: validateRepoID accepted invalid repoID %q", bad)
		}
		if _, err := RepoCacheFolder("model", bad); err == nil {
			t.Errorf("SECURITY: RepoCacheFolder accepted invalid repoID %q", bad)
		}
	}

	// 2. RepoCacheFolder matches huggingface_hub naming for 1-segment and 2-segment repos.
	folderCases := []struct {
		repoType string
		repoID   string
		want     string
	}{
		{"model", "gpt2", "models--gpt2"},
		{"", "bert-base-uncased", "models--bert-base-uncased"},
		{"dataset", "squad", "datasets--squad"},
		{"dataset", "wikitext", "datasets--wikitext"},
		{"model", "Qwen/Qwen3-32B", "models--Qwen--Qwen3-32B"},
		{"dataset", "HuggingFaceFW/fineweb-2", "datasets--HuggingFaceFW--fineweb-2"},
	}
	for _, tc := range folderCases {
		got, err := RepoCacheFolder(tc.repoType, tc.repoID)
		if err != nil || got != tc.want {
			t.Errorf("RepoCacheFolder(%q, %q) = (%q, %v), want (%q, nil)", tc.repoType, tc.repoID, got, err, tc.want)
		}
	}

	// 3. WriteToHFCache + ScanLocalCache round-trip for 1-segment model ("gpt2") and dataset ("squad").
	hubDir := t.TempDir()
	rev := strings.Repeat("b", 40)
	for _, tc := range []struct {
		repoType string
		repoID   string
		folder   string
	}{
		{"model", "gpt2", "models--gpt2"},
		{"dataset", "squad", "datasets--squad"},
	} {
		stageDir, err := StageDirForHFCache(hubDir, tc.repoType, tc.repoID)
		if err != nil {
			t.Fatalf("StageDirForHFCache(%s, %s): %v", tc.repoType, tc.repoID, err)
		}
		data := []byte("payload-" + tc.repoID)
		sum := sha256.Sum256(data)
		localPath := filepath.Join(stageDir, "config.json")
		if err := os.WriteFile(localPath, data, 0o644); err != nil {
			t.Fatal(err)
		}
		written, err := WriteToHFCache(WriteCacheOptions{
			HubDir:     hubDir,
			RepoType:   tc.repoType,
			RepoID:     tc.repoID,
			Revision:   rev,
			MoveSource: true,
			UpdateRef:  true,
			Files: []CacheFileSpec{
				{RelPath: "config.json", LocalPath: localPath, ExpectedSHA256: hex.EncodeToString(sum[:])},
			},
		})
		if err != nil {
			t.Fatalf("WriteToHFCache(%s, %s): %v", tc.repoType, tc.repoID, err)
		}
		if filepath.Base(written.RepoCacheDir) != tc.folder {
			t.Fatalf("expected cache folder %q, got %q", tc.folder, filepath.Base(written.RepoCacheDir))
		}
		_ = os.RemoveAll(stageDir)
	}
	snaps, err := ScanLocalCache(hubDir)
	if err != nil || len(snaps) != 2 {
		t.Fatalf("ScanLocalCache expected 2 single-segment snapshots, got %d err=%v (%+v)", len(snaps), err, snaps)
	}
	if snaps[0].RepoID != "gpt2" || snaps[0].RepoType != "model" || snaps[1].RepoID != "squad" || snaps[1].RepoType != "dataset" {
		t.Fatalf("unexpected single-segment snapshots: %+v", snaps)
	}

	// 4. End-to-end StreamIndexRepo for single-segment "gpt2".
	cfgBytes := []byte(`{"model_type":"gpt2"}`)
	c := &Client{
		BaseURL: "https://hf.mock",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/api/models/gpt2":
					b, _ := json.Marshal(RepoMeta{ID: "gpt2", SHA: rev})
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(b)), Request: req}, nil
				case "/api/models/gpt2/tree/" + rev:
					b, _ := json.Marshal([]TreeEntry{{Type: "file", Path: "config.json", Size: int64(len(cfgBytes))}})
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(b)), Request: req}, nil
				case "/gpt2/resolve/" + rev + "/config.json":
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(cfgBytes)), Request: req}, nil
				default:
					return &http.Response{StatusCode: 404, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("not found")), Request: req}, nil
				}
			}),
		},
	}
	res, err := c.StreamIndexRepo(context.Background(), IndexOptions{RepoType: "model", RepoID: "gpt2"})
	if err != nil {
		t.Fatalf("StreamIndexRepo(gpt2) failed: %v", err)
	}
	if res.Manifest.RepoID != "gpt2" || res.Pack.Name != "gpt2@"+rev[:12] {
		t.Fatalf("unexpected gpt2 index result: repo=%q packName=%q", res.Manifest.RepoID, res.Pack.Name)
	}
}

func TestValidateContentRangeRFC9110StrictDigitsAndBounds(t *testing.T) {
	cases := []struct {
		hdr       string
		wantStart int64
		wantEnd   int64
		totalSize int64
		want      bool
	}{
		{"bytes 0-99/100", 0, 99, 100, true},
		{"bytes 0-99/*", 0, 99, 100, true},
		{"bytes 0-99/*", 0, 99, 0, true},
		{"BYTES 10-19/20", 10, 19, 20, true},
		{"bytes 0-99/100", 0, 99, 0, true},
		// Strict ASCII digits: reject leading '+' or '-' signs.
		{"bytes +0-99/100", 0, 99, 100, false},
		{"bytes 0-+99/100", 0, 99, 100, false},
		{"bytes 0-99/+100", 0, 99, 100, false},
		{"bytes -0-99/100", 0, 99, 100, false},
		{"bytes 0-99/-100", 0, 99, 100, false},
		// Reject gotTotal <= gotEnd even when totalSize == 0!
		{"bytes 0-99/99", 0, 99, 0, false},
		{"bytes 0-99/50", 0, 99, 0, false},
		{"bytes 0-0/0", 0, 0, 0, false},
		// Reject mismatched numeric total when totalSize > 0.
		{"bytes 0-99/101", 0, 99, 100, false},
		{"bytes 0-99/99", 0, 99, 100, false},
		// Malformed headers.
		{"items 0-99/100", 0, 99, 100, false},
		{"bytes 0-99/", 0, 99, 100, false},
		{"bytes */100", 0, 99, 100, false},
		{"bytes 0-99/abc", 0, 99, 100, false},
	}
	for _, tc := range cases {
		if got := validateContentRange(tc.hdr, tc.wantStart, tc.wantEnd, tc.totalSize); got != tc.want {
			t.Errorf("validateContentRange(%q, %d, %d, %d) = %v, want %v",
				tc.hdr, tc.wantStart, tc.wantEnd, tc.totalSize, got, tc.want)
		}
	}

	// End-to-end: parallelRangeReader accepts RFC 9110 `bytes <start>-<end>/*` responses.
	payload := bytes.Repeat([]byte("Z"), 64*1024)
	wildcardClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rng := strings.TrimPrefix(req.Header.Get("Range"), "bytes=")
			parts := strings.SplitN(rng, "-", 2)
			start, _ := strconv.Atoi(parts[0])
			end, _ := strconv.Atoi(parts[1])
			hdr := make(http.Header)
			hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/*", start, end))
			return &http.Response{
				StatusCode: http.StatusPartialContent,
				Header:     hdr,
				Body:       io.NopCloser(bytes.NewReader(payload[start : end+1])),
				Request:    req,
			}, nil
		}),
	}
	rr := newParallelRangeReader(context.Background(), wildcardClient, "https://huggingface.co/org/repo/resolve/main/a.bin", "", int64(len(payload)), 2, 32*1024, nil)
	defer rr.Close()
	got, err := io.ReadAll(rr)
	if err != nil {
		t.Fatalf("parallelRangeReader failed on RFC 9110 Content-Range bytes .../*: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch with Content-Range bytes .../*")
	}
}

func TestStreamIndexPartitionsRejectsNegativeAndOverflowingSizes(t *testing.T) {
	rev := strings.Repeat("c", 40)
	cases := []struct {
		name    string
		entries []TreeEntry
		wantErr string
	}{
		{
			name:    "negative_size",
			entries: []TreeEntry{{Type: "file", Path: "bad.bin", Size: -10}},
			wantErr: "negative size",
		},
		{
			name: "negative_lfs_size",
			entries: []TreeEntry{{
				Type: "file",
				Path: "bad_lfs.bin",
				Size: 128,
				LFS: &struct {
					OID         string `json:"oid"`
					Size        int64  `json:"size"`
					PointerSize int64  `json:"pointerSize"`
				}{OID: strings.Repeat("a", 64), Size: -5},
			}},
			wantErr: "negative size",
		},
		{
			name: "int64_overflow",
			entries: []TreeEntry{
				{Type: "file", Path: "a.bin", Size: math.MaxInt64 - 10},
				{Type: "file", Path: "b.bin", Size: 100},
			},
			wantErr: "overflows int64",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var resolveHits atomic.Int32
			c := &Client{
				BaseURL: "https://hf.mock",
				HTTPClient: &http.Client{
					Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
						switch {
						case req.URL.Path == "/api/models/org/overflow-test":
							b, _ := json.Marshal(RepoMeta{ID: "org/overflow-test", SHA: rev})
							return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(b)), Request: req}, nil
						case strings.HasPrefix(req.URL.Path, "/api/models/org/overflow-test/tree/"):
							b, _ := json.Marshal(tc.entries)
							return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(b)), Request: req}, nil
						default:
							resolveHits.Add(1)
							return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("data")), Request: req}, nil
						}
					}),
				},
			}
			_, err := c.StreamIndexPartitions(context.Background(), IndexOptions{
				RepoType:     "model",
				RepoID:       "org/overflow-test",
				MaxTotalSize: 1024,
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("SECURITY: expected %q error, got %v", tc.wantErr, err)
			}
			if resolveHits.Load() != 0 {
				t.Fatalf("SECURITY: invalid tree sizes triggered %d file download(s)", resolveHits.Load())
			}
		})
	}
}
