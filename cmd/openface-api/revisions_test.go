package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func addVerifiedRepoWithPayload(
	t *testing.T,
	store *catalog.Store,
	repoType, repoID, subset, rev string,
	tier int,
	payloadByte byte,
	files []manifest.FileEntry,
) (*catalog.Entry, []byte) {
	t.Helper()
	packName := torrentpack.CanonicalRepoName(repoID, rev)
	if subset != "" {
		packName = torrentpack.CanonicalSubsetName(repoID, subset, rev)
	}
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "payload.safetensors",
			Size:    64,
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte{payloadByte}, 64))), nil
			},
		},
	}, torrentpack.PackOptions{Name: packName})
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, f := range files {
		total += f.SizeBytes
	}
	if total == 0 {
		total = pack.TotalBytes
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       repoType,
		Subset:         subset,
		Revision:       rev,
		License:        "Apache-2.0",
		Tier:           tier,
		TotalSizeBytes: total,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
		Files:          files,
		Security:       manifest.AuditSecurity(files),
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	e, err := store.UpsertManifest(m, pack.TorrentBytes)
	if err != nil {
		t.Fatal(err)
	}
	return e, pack.TorrentBytes
}

func TestProbeUpstreamTreeAndCommitValidationPaginationAndLimits(t *testing.T) {
	sha := strings.Repeat("a", 40)
	lfsSHA := strings.Repeat("f", 64)
	gitOID := strings.Repeat("b", 40)

	// 1. Strict input validation rejects malformed repoType, repoID, commitSHA.
	dummyClient := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("unexpected HTTP call for invalid input: %s", r.URL.String())
	})}}
	for _, tc := range []struct {
		name     string
		repoType string
		repoID   string
		sha      string
	}{
		{"invalid_repo_type", "space", "Qwen/Test", sha},
		{"empty_repo_type", "", "Qwen/Test", sha},
		{"empty_repo_id", "model", "", sha},
		{"three_segment_repo_id", "model", "a/b/c", sha},
		{"traversal_repo_id", "model", "../secret", sha},
		{"branch_instead_of_sha", "model", "Qwen/Test", "main"},
		{"short_sha", "model", "Qwen/Test", "abcdef1"},
		{"non_hex_sha", "model", "Qwen/Test", strings.Repeat("g", 40)},
	} {
		t.Run("validate_"+tc.name, func(t *testing.T) {
			if _, _, _, _, err := probeUpstreamTreeAndCommit(context.Background(), dummyClient, "https://hf.test", tc.repoType, tc.repoID, tc.sha); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}

	// 2. Multi-page Link pagination, LFS oid/size extraction,
	//    directory filtering, and best-effort commit metadata extraction from >64 KiB array.
	var pageCalls atomic.Int32
	pagedHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/models/Qwen/PagedModel/tree/"+sha:
			pageCalls.Add(1)
			cursor := r.URL.Query().Get("cursor")
			switch cursor {
			case "":
				w.Header().Set("Link", `<https://hf.test/api/models/Qwen/PagedModel/tree/`+sha+`?recursive=1&cursor=p2>; rel="next"`)
				_, _ = w.Write([]byte(`[
					{"type":"directory","path":"weights","size":0,"oid":"` + gitOID + `"},
					{"type":"file","path":"weights/model.safetensors","size":135,"oid":"` + gitOID + `","lfs":{"oid":"` + strings.ToUpper(lfsSHA) + `","size":4096}},
					{"type":"file","path":"config.json","size":512,"oid":"` + gitOID + `"}
				]`))
			case "p2":
				w.Header().Set("Link", `</api/models/Qwen/PagedModel/tree/`+sha+`?recursive=1&cursor=p3>; rel="next"`)
				_, _ = w.Write([]byte(`[{"type":"file","path":"tokenizer.json","size":2048,"oid":"` + gitOID + `"}]`))
			case "p3":
				_, _ = w.Write([]byte(`[{"type":"file","path":"README.md","size":1024,"oid":"` + gitOID + `"}]`))
			default:
				t.Errorf("unexpected extra page fetch: cursor=%q", cursor)
				w.WriteHeader(http.StatusInternalServerError)
			}
		case r.URL.Path == "/api/models/Qwen/PagedModel/commits/"+sha:
			// Simulate large >64 KiB commit history array: first element must still decode cleanly!
			_, _ = w.Write([]byte(`[{"id":"` + sha + `","title":"Fix chat_template in tokenizer_config.json","date":"2026-12-17T09:30:00.000Z"},{"id":"older","title":"` + strings.Repeat("x", 80<<10) + `"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	pagedClient := &http.Client{Transport: roundTripHandler{h: pagedHandler}}

	files, title, date, _, err := probeUpstreamTreeAndCommit(context.Background(), pagedClient, "https://hf.test", "model", "Qwen/PagedModel", sha)
	if err != nil {
		t.Fatalf("probeUpstreamTreeAndCommit failed: %v", err)
	}
	if pageCalls.Load() != 3 {
		t.Fatalf("expected exactly 3 tree page requests, got %d", pageCalls.Load())
	}
	if len(files) != 4 {
		t.Fatalf("expected 4 files (directory excluded), got %d: %+v", len(files), files)
	}
	if files[0].Path != "weights/model.safetensors" || files[0].SizeBytes != 4096 || files[0].SHA256 != lfsSHA {
		t.Fatalf("expected LFS size 4096 and lowercased 64-hex sha256, got %+v", files[0])
	}
	if files[1].Path != "config.json" || files[1].SizeBytes != 512 || files[1].SHA256 != "" {
		t.Fatalf("expected non-LFS file with empty SHA256 (not 40-hex git oid), got %+v", files[1])
	}
	if title != "Fix chat_template in tokenizer_config.json" || date != "2026-12-17T09:30:00.000Z" {
		t.Fatalf("expected commit metadata parsed from >64KiB array, got title=%q date=%q", title, date)
	}

	// 3. Cross-origin, cross-SHA, and scheme-downgrade Link pagination headers MUST be rejected!
	otherSHA := strings.Repeat("c", 40)
	for _, badLink := range []string{
		`<https://evil.example/api/models/Qwen/PagedModel/tree/` + sha + `?cursor=p2>; rel="next"`,
		`<http://hf.test/api/models/Qwen/PagedModel/tree/` + sha + `?cursor=p2>; rel="next"`,
		`<https://hf.test/api/models/Other/Repo/tree/` + sha + `?cursor=p2>; rel="next"`,
		`<https://127.0.0.1/api/models/Qwen/PagedModel/tree/` + sha + `?cursor=p2>; rel="next"`,
		`<https://hf.test/api/models/Qwen/PagedModel/tree/` + otherSHA + `?recursive=1&cursor=p2>; rel="next"`,
		`</api/models/Qwen/PagedModel/tree/` + sha + `extra?recursive=1&cursor=p2>; rel="next"`,
	} {
		badClient := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Link", badLink)
			_, _ = w.Write([]byte(`[{"type":"file","path":"config.json","size":10}]`))
		})}}
		if _, _, _, _, err := probeUpstreamTreeAndCommit(context.Background(), badClient, "https://hf.test", "model", "Qwen/PagedModel", sha); err == nil {
			t.Errorf("SECURITY: expected rejection of unsafe Link header %q", badLink)
		}
	}

	// 4. Optional /commits/{sha} 404/500 still succeeds with empty title/date, and 1-segment + dataset paths work.
	dsClient := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/datasets/squad/tree/" + sha:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"type":"file","path":"train.parquet","size":2048}]`))
		case "/api/datasets/squad/commits/" + sha:
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})}}
	dsFiles, dsTitle, dsDate, _, err := probeUpstreamTreeAndCommit(context.Background(), dsClient, "https://hf.test", "dataset", "squad", sha)
	if err != nil {
		t.Fatalf("expected 1-segment dataset tree probe with 404 commits to succeed, got %v", err)
	}
	if len(dsFiles) != 1 || dsFiles[0].Path != "train.parquet" || dsTitle != "" || dsDate != "" {
		t.Fatalf("unexpected dataset probe result: files=%+v title=%q date=%q", dsFiles, dsTitle, dsDate)
	}

	// 5. >4 MiB tree response and JSON null response are rejected safely.
	oversizedClient := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[` + strings.Repeat(" ", (4<<20)+128) + `]`))
	})}}
	if _, _, _, _, err := probeUpstreamTreeAndCommit(context.Background(), oversizedClient, "https://hf.test", "model", "gpt2", sha); err == nil {
		t.Fatal("expected >4 MiB tree payload to be rejected")
	}

	nullClient := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`null`))
	})}}
	if _, _, _, _, err := probeUpstreamTreeAndCommit(context.Background(), nullClient, "https://hf.test", "model", "gpt2", sha); err == nil {
		t.Fatal("expected JSON null tree payload to be rejected")
	}

	// 6. SSRF redirect blocking via newSafeUpstreamHTTPClient.
	ssrfClient := newSafeUpstreamHTTPClient("https://huggingface.co", 5*time.Second)
	ssrfClient.Transport = roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	})}
	if _, _, _, _, err := probeUpstreamTreeAndCommit(context.Background(), ssrfClient, "https://huggingface.co", "model", "Qwen/PagedModel", sha); err == nil {
		t.Fatal("SECURITY: probeUpstreamTreeAndCommit followed SSRF redirect to IMDS")
	}
}

func TestProcessCanaryCheckAllDriftClassesAndFailClosed(t *testing.T) {
	revOld := strings.Repeat("1", 40)
	revNew := strings.Repeat("2", 40)
	weightSHA1 := strings.Repeat("a", 64)
	weightSHA2 := strings.Repeat("b", 64)
	ggufSHA := strings.Repeat("c", 64)

	baseFiles := []manifest.FileEntry{
		{Path: "README.md", SizeBytes: 1000},
		{Path: "config.json", SizeBytes: 500},
		{Path: "model.safetensors", SizeBytes: 10_000_000, SHA256: weightSHA1},
	}

	cases := []struct {
		name             string
		treeStatus       int
		treeJSON         string
		commitsJSON      string
		wantDriftClass   string // empty means expect Drift == nil (tree probe failed)
		wantSafeRefresh  bool
		wantAutoEnqueued bool
		wantSoftDelete   bool
	}{
		{
			name:       "docs_only",
			treeStatus: http.StatusOK,
			treeJSON: `[
				{"type":"file","path":"README.md","size":1450},
				{"type":"file","path":"config.json","size":500},
				{"type":"file","path":"model.safetensors","size":10000000,"lfs":{"oid":"` + weightSHA1 + `","size":10000000}}
			]`,
			commitsJSON:      `[{"title":"Update benchmark table in README","date":"2026-12-17T10:00:00Z"}]`,
			wantDriftClass:   catalog.DriftDocsOnly,
			wantSafeRefresh:  false,
			wantAutoEnqueued: false,
		},
		{
			name:       "config_fix",
			treeStatus: http.StatusOK,
			treeJSON: `[
				{"type":"file","path":"README.md","size":1000},
				{"type":"file","path":"config.json","size":620},
				{"type":"file","path":"model.safetensors","size":10000000,"lfs":{"oid":"` + weightSHA1 + `","size":10000000}}
			]`,
			commitsJSON:      `[{"title":"Fix eos_token_id in config.json","date":"2026-12-17T10:05:00Z"}]`,
			wantDriftClass:   catalog.DriftConfigFix,
			wantSafeRefresh:  true,
			wantAutoEnqueued: true,
		},
		{
			name:       "weights_added",
			treeStatus: http.StatusOK,
			treeJSON: `[
				{"type":"file","path":"README.md","size":1000},
				{"type":"file","path":"config.json","size":500},
				{"type":"file","path":"model.safetensors","size":10000000,"lfs":{"oid":"` + weightSHA1 + `","size":10000000}},
				{"type":"file","path":"model-Q4_K_M.gguf","size":4500000,"lfs":{"oid":"` + ggufSHA + `","size":4500000}}
			]`,
			commitsJSON:      `[{"title":"Add Q4_K_M GGUF quant","date":"2026-12-17T10:10:00Z"}]`,
			wantDriftClass:   catalog.DriftWeightsAdded,
			wantSafeRefresh:  true,
			wantAutoEnqueued: true,
		},
		{
			name:       "weights_modified",
			treeStatus: http.StatusOK,
			treeJSON: `[
				{"type":"file","path":"README.md","size":1000},
				{"type":"file","path":"config.json","size":500},
				{"type":"file","path":"model.safetensors","size":10000000,"lfs":{"oid":"` + weightSHA2 + `","size":10000000}}
			]`,
			commitsJSON:      `[{"title":"Re-upload weights","date":"2026-12-17T10:15:00Z"}]`,
			wantDriftClass:   catalog.DriftWeightsModified,
			wantSafeRefresh:  false,
			wantAutoEnqueued: false,
		},
		{
			name:       "destructive_or_unsafe_new_python",
			treeStatus: http.StatusOK,
			treeJSON: `[
				{"type":"file","path":"README.md","size":1000},
				{"type":"file","path":"config.json","size":500},
				{"type":"file","path":"model.safetensors","size":10000000,"lfs":{"oid":"` + weightSHA1 + `","size":10000000}},
				{"type":"file","path":"evil.py","size":4096}
			]`,
			commitsJSON:      `[{"title":"Add custom loader","date":"2026-12-17T10:20:00Z"}]`,
			wantDriftClass:   catalog.DriftDestructiveOrUnsafe,
			wantSafeRefresh:  false,
			wantAutoEnqueued: false,
		},
		{
			name:       "destructive_or_unsafe_weight_deleted",
			treeStatus: http.StatusOK,
			treeJSON: `[
				{"type":"file","path":"README.md","size":120}
			]`,
			commitsJSON:      `[{"title":"Model deprecated","date":"2026-12-17T10:25:00Z"}]`,
			wantDriftClass:   catalog.DriftDestructiveOrUnsafe,
			wantSafeRefresh:  false,
			wantAutoEnqueued: false,
			wantSoftDelete:   true,
		},
		{
			name:             "destructive_or_unsafe_blanked_repo",
			treeStatus:       http.StatusOK,
			treeJSON:         `[]`,
			commitsJSON:      `[{"title":"Blank repo","date":"2026-12-17T10:30:00Z"}]`,
			wantDriftClass:   catalog.DriftDestructiveOrUnsafe,
			wantSafeRefresh:  false,
			wantAutoEnqueued: false,
			wantSoftDelete:   true,
		},
		{
			name:             "tree_probe_500_fails_closed",
			treeStatus:       http.StatusInternalServerError,
			treeJSON:         `{"error":"internal error"}`,
			commitsJSON:      `[]`,
			wantDriftClass:   "",
			wantSafeRefresh:  false,
			wantAutoEnqueued: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, err := catalog.NewStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			repoID := "Qwen/DriftCase-" + tc.name
			addVerifiedRepoWithPayload(t, store, "model", repoID, "", revOld, 0, 'x', baseFiles)

			var treeProbes atomic.Int32
			client := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/models/" + repoID:
					_, _ = w.Write([]byte(`{"sha":"` + revNew + `","gated":false}`))
				case "/api/models/" + repoID + "/tree/" + revNew:
					treeProbes.Add(1)
					w.WriteHeader(tc.treeStatus)
					_, _ = w.Write([]byte(tc.treeJSON))
				case "/api/models/" + repoID + "/commits/" + revNew:
					_, _ = w.Write([]byte(tc.commitsJSON))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			})}}

			now := time.Now().UTC().Truncate(time.Second)
			autoLast := make(map[string]time.Time)
			_, drifted, enqueued, err := processCanaryCheck(
				context.Background(), client, store, "https://hf.test",
				"model", repoID,
				canaryOptions{autoRefreshDrift: true, readOnly: false, refreshCooldown: 24 * time.Hour},
				autoLast, now,
			)
			if err != nil {
				t.Fatalf("unexpected processCanaryCheck error: %v", err)
			}
			if !drifted {
				t.Fatalf("expected drifted=true")
			}
			if enqueued != tc.wantAutoEnqueued {
				t.Fatalf("autoEnqueued=%v, want %v", enqueued, tc.wantAutoEnqueued)
			}

			jobs := store.ListArchiveJobs(10)
			if tc.wantAutoEnqueued {
				if len(jobs) != 1 || jobs[0].Revision != revNew {
					t.Fatalf("expected 1 queued job for %s, got %+v", revNew, jobs)
				}
			} else if len(jobs) != 0 {
				t.Fatalf("expected 0 queued jobs, got %+v", jobs)
			}

			entry, ok := store.Get("model", repoID)
			if !ok || entry == nil {
				t.Fatal("missing entry after canary check")
			}
			if tc.wantDriftClass == "" {
				if entry.Drift != nil {
					t.Fatalf("expected nil Drift on tree probe failure, got %+v", entry.Drift)
				}
				return
			}
			if entry.Drift == nil {
				t.Fatalf("expected non-nil DriftSummary with class %q", tc.wantDriftClass)
			}
			if entry.Drift.Class != tc.wantDriftClass {
				t.Fatalf("Drift.Class = %q, want %q (summary=%q)", entry.Drift.Class, tc.wantDriftClass, entry.Drift.Summary)
			}
			if entry.Drift.SafeAutoRefresh != tc.wantSafeRefresh {
				t.Fatalf("Drift.SafeAutoRefresh = %v, want %v", entry.Drift.SafeAutoRefresh, tc.wantSafeRefresh)
			}
			if entry.Drift.SoftDeleteSuspected != tc.wantSoftDelete {
				t.Fatalf("Drift.SoftDeleteSuspected = %v, want %v", entry.Drift.SoftDeleteSuspected, tc.wantSoftDelete)
			}
			if entry.Drift.UpstreamCommitSHA != revNew {
				t.Fatalf("Drift.UpstreamCommitSHA = %q, want %q", entry.Drift.UpstreamCommitSHA, revNew)
			}

			// Re-running canary check for the SAME upstream SHA must NOT re-probe /tree/{sha}.
			beforeProbes := treeProbes.Load()
			_, _, enqueued2, err := processCanaryCheck(
				context.Background(), client, store, "https://hf.test",
				"model", repoID,
				canaryOptions{autoRefreshDrift: true, readOnly: false, refreshCooldown: 24 * time.Hour},
				autoLast, now.Add(5*time.Minute),
			)
			if err != nil || enqueued2 {
				t.Fatalf("second check for same SHA: err=%v enqueued2=%v", err, enqueued2)
			}
			if treeProbes.Load() != beforeProbes {
				t.Fatalf("expected cached DriftSummary to skip redundant tree probe for same SHA; probes went %d -> %d", beforeProbes, treeProbes.Load())
			}
		})
	}
}

func TestRevisionsEndpointsHeartbeatsTorrentsAndAdminRollback(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	rev1 := "aaaa111000000000000000000000000000000001"
	rev2 := "bbbb222000000000000000000000000000000002"
	revAmbig1 := "deadbeef10000000000000000000000000000001"
	revAmbig2 := "deadbeef20000000000000000000000000000002"
	wSHA := strings.Repeat("a", 64)

	filesV1 := []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 1000, SHA256: wSHA},
		{Path: "config.json", SizeBytes: 200},
	}
	filesV2 := []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 1000, SHA256: wSHA},
		{Path: "config.json", SizeBytes: 260},
	}

	// Publish V1 then V2 for a 2-segment model (Qwen/RevModel) and a 1-segment model (gpt2).
	eV1, torV1 := addVerifiedRepoWithPayload(t, store, "model", "Qwen/RevModel", "", rev1, 0, '1', filesV1)
	eV2, torV2 := addVerifiedRepoWithPayload(t, store, "model", "Qwen/RevModel", "", rev2, 0, '2', filesV2)
	oldIH2 := eV1.Manifest.InfoHashV2
	newIH2 := eV2.Manifest.InfoHashV2
	if oldIH2 == newIH2 {
		t.Fatal("test setup error: expected distinct infohash_v2 per revision")
	}

	// Record a pending DriftSummary on Qwen/RevModel so /revisions exposes it.
	revUpstream := strings.Repeat("9", 40)
	drift := catalog.ClassifyUpstreamDiff(eV2.Manifest, []catalog.UpstreamTreeFile{
		{Path: "model.safetensors", SizeBytes: 1000, SHA256: wSHA},
		{Path: "config.json", SizeBytes: 260},
		{Path: "README.md", SizeBytes: 400},
	}, revUpstream, "Update README", "2026-12-17T12:00:00Z", time.Now().UTC())
	store.RecordUpstreamDriftSummary("model", "Qwen/RevModel", drift)

	// 1-segment repo (gpt2) with 2 revisions.
	gV1, _ := addVerifiedRepoWithPayload(t, store, "model", "gpt2", "", rev1, 0, 'g', filesV1)
	gV2, _ := addVerifiedRepoWithPayload(t, store, "model", "gpt2", "", rev2, 0, 'h', filesV2)

	// Repo with ambiguous 8-char prefix ("deadbeef") across two revisions.
	addVerifiedRepoWithPayload(t, store, "model", "Qwen/AmbigRev", "", revAmbig1, 0, 'm', filesV1)
	addVerifiedRepoWithPayload(t, store, "model", "Qwen/AmbigRev", "", revAmbig2, 0, 'n', filesV2)

	// Multi-subset dataset revision check (?subset=eng_Latn).
	addVerifiedRepoWithPayload(t, store, "dataset", "HuggingFaceFW/SubRev", "eng_Latn", rev1, 0, 's', filesV1)
	addVerifiedRepoWithPayload(t, store, "dataset", "HuggingFaceFW/SubRev", "eng_Latn", rev2, 0, 't', filesV2)

	h := buildRouter(store, "", apiConfig{
		publishToken: "worker-secret",
		adminToken:   "admin-secret",
		upstreamHF:   "https://huggingface.co",
	})

	// 1. Both old and new .torrent blobs remain downloadable (200 OK) at /api/v1/torrents/{ih2}.torrent!
	for label, pair := range map[string]struct {
		ih   string
		want []byte
	}{
		"old_v1": {oldIH2, torV1},
		"new_v2": {newIH2, torV2},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/torrents/"+pair.ih+".torrent", nil))
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pair.want) {
			t.Fatalf("%s torrent fetch failed: code=%d len=%d wantLen=%d", label, rec.Code, rec.Body.Len(), len(pair.want))
		}
	}

	// 2. POST /api/v1/swarm/heartbeat for old_ih2 updates historical revision seeder count!
	hbBody := fmt.Sprintf(`{"peer_id":"peer-archive-1","region":"eu","infohashes":["%s"]}`, oldIH2)
	recHB := httptest.NewRecorder()
	reqHB := httptest.NewRequest(http.MethodPost, "/api/v1/swarm/heartbeat", strings.NewReader(hbBody))
	reqHB.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(recHB, reqHB)
	if recHB.Code != http.StatusOK {
		t.Fatalf("heartbeat failed: code=%d body=%s", recHB.Code, recHB.Body.String())
	}

	// 3. GET /api/v1/repos/model/Qwen/RevModel/revisions returns 200 with Current first, historical seeder_count=1, and drift!
	recList := httptest.NewRecorder()
	h.ServeHTTP(recList, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/Qwen/RevModel/revisions", nil))
	if recList.Code != http.StatusOK {
		t.Fatalf("list revisions status=%d body=%s", recList.Code, recList.Body.String())
	}
	var listResp struct {
		RepoType        string                    `json:"repo_type"`
		RepoID          string                    `json:"repo_id"`
		Subset          string                    `json:"subset"`
		CurrentRevision string                    `json:"current_revision"`
		RevisionCount   int                       `json:"revision_count"`
		Revisions       []catalog.RevisionSummary `json:"revisions"`
		Drift           *catalog.DriftSummary     `json:"drift"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.RepoType != "model" || listResp.RepoID != "Qwen/RevModel" || listResp.CurrentRevision != rev2 || listResp.RevisionCount != 2 || len(listResp.Revisions) != 2 {
		t.Fatalf("unexpected list revisions payload: %+v", listResp)
	}
	if !listResp.Revisions[0].Current || listResp.Revisions[0].Revision != rev2 {
		t.Fatalf("expected revisions[0] to be current rev2, got %+v", listResp.Revisions[0])
	}
	if listResp.Revisions[1].Current || listResp.Revisions[1].Revision != rev1 || listResp.Revisions[1].SeederCount != 1 {
		t.Fatalf("expected revisions[1] to be historical rev1 with seeder_count=1, got %+v", listResp.Revisions[1])
	}
	if listResp.Drift == nil || listResp.Drift.Class != catalog.DriftDocsOnly || listResp.Drift.UpstreamCommitSHA != revUpstream {
		t.Fatalf("expected drift summary on /revisions, got %+v", listResp.Drift)
	}

	// 4. 1-segment GET /api/v1/repos/model/gpt2/revisions & /revisions/{rev} work cleanly!
	recGptList := httptest.NewRecorder()
	h.ServeHTTP(recGptList, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/gpt2/revisions", nil))
	if recGptList.Code != http.StatusOK {
		t.Fatalf("1-segment gpt2 /revisions failed: code=%d body=%s", recGptList.Code, recGptList.Body.String())
	}
	var gptList struct {
		RepoID          string                    `json:"repo_id"`
		CurrentRevision string                    `json:"current_revision"`
		RevisionCount   int                       `json:"revision_count"`
		Revisions       []catalog.RevisionSummary `json:"revisions"`
	}
	if err := json.Unmarshal(recGptList.Body.Bytes(), &gptList); err != nil {
		t.Fatal(err)
	}
	if gptList.RepoID != "gpt2" || gptList.CurrentRevision != rev2 || gptList.RevisionCount != 2 {
		t.Fatalf("unexpected 1-segment gpt2 /revisions: %+v", gptList)
	}

	recGptRev := httptest.NewRecorder()
	h.ServeHTTP(recGptRev, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/gpt2/revisions/"+gV1.Manifest.Revision[:7], nil))
	if recGptRev.Code != http.StatusOK {
		t.Fatalf("1-segment gpt2 /revisions/{prefix} failed: code=%d body=%s", recGptRev.Code, recGptRev.Body.String())
	}
	var gptEntry catalog.Entry
	if err := json.Unmarshal(recGptRev.Body.Bytes(), &gptEntry); err != nil {
		t.Fatal(err)
	}
	if gptEntry.Manifest.InfoHashV2 != gV1.Manifest.InfoHashV2 || gptEntry.Manifest.InfoHashV2 == gV2.Manifest.InfoHashV2 {
		t.Fatalf("expected historical gpt2 V1 entry, got ih2=%s", gptEntry.Manifest.InfoHashV2)
	}

	// 5. GET /api/v1/repos/model/Qwen/RevModel/revisions/{rev} by full SHA, 7-char prefix, infohash_v2, 404, 400, 409!
	for label, revQuery := range map[string]string{
		"full_sha":    rev1,
		"prefix_7":    rev1[:7],
		"infohash_v2": oldIH2,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/Qwen/RevModel/revisions/"+revQuery, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s lookup failed: code=%d body=%s", label, rec.Code, rec.Body.String())
		}
		var got catalog.Entry
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Manifest.Revision != rev1 || got.Manifest.InfoHashV2 != oldIH2 || got.SeederCount != 1 {
			t.Fatalf("%s lookup mismatch: rev=%s ih2=%s seeders=%d", label, got.Manifest.Revision, got.Manifest.InfoHashV2, got.SeederCount)
		}
	}

	// Missing revision -> 404; missing repo -> 404.
	for _, p := range []string{
		"/api/v1/repos/model/Qwen/RevModel/revisions/9999999",
		"/api/v1/repos/model/unknown/repo/revisions",
		"/api/v1/repos/model/unknown/repo/revisions/" + rev1,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for %s, got %d (%s)", p, rec.Code, rec.Body.String())
		}
	}

	// Invalid revision parameter -> 400.
	for _, badRevPath := range []string{
		"/api/v1/repos/model/Qwen/RevModel/revisions/",
		"/api/v1/repos/model/Qwen/RevModel/revisions/foo..bar",
		"/api/v1/repos/model/Qwen/RevModel/revisions/a/b",
		"/api/v1/repos/model/Qwen/RevModel/revisions/" + strings.Repeat("a", 65),
		"/api/v1/repos/model/gpt2/revisions/a/b",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, badRevPath, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d (%s)", badRevPath, rec.Code, rec.Body.String())
		}
	}

	// Ambiguous 8-char prefix -> 409 Conflict!
	recAmbig := httptest.NewRecorder()
	h.ServeHTTP(recAmbig, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/Qwen/AmbigRev/revisions/deadbeef", nil))
	if recAmbig.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for ambiguous revision prefix, got %d (%s)", recAmbig.Code, recAmbig.Body.String())
	}

	// Method not allowed on /revisions.
	recPostRev := httptest.NewRecorder()
	h.ServeHTTP(recPostRev, httptest.NewRequest(http.MethodPost, "/api/v1/repos/model/Qwen/RevModel/revisions", nil))
	if recPostRev.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /revisions, got %d", recPostRev.Code)
	}

	// Subset query parameter works on /revisions and /revisions/{rev}.
	recSubList := httptest.NewRecorder()
	h.ServeHTTP(recSubList, httptest.NewRequest(http.MethodGet, "/api/v1/repos/dataset/HuggingFaceFW/SubRev/revisions?subset=eng_Latn", nil))
	if recSubList.Code != http.StatusOK || !strings.Contains(recSubList.Body.String(), `"subset":"eng_Latn"`) {
		t.Fatalf("expected 200 subset /revisions, got %d body=%s", recSubList.Code, recSubList.Body.String())
	}

	// 6. POST /api/v1/admin/repos/model/Qwen/RevModel/promote-revision security & lossless rollback!
	promoteURL := "/api/v1/admin/repos/model/Qwen/RevModel/promote-revision"
	promoteBody := `{"revision":"` + rev1 + `"}`

	// 6a. Missing token -> 403.
	recNoAuth := httptest.NewRecorder()
	h.ServeHTTP(recNoAuth, httptest.NewRequest(http.MethodPost, promoteURL, strings.NewReader(promoteBody)))
	if recNoAuth.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: expected 403 without admin token, got %d", recNoAuth.Code)
	}

	// 6b. Worker publishToken MUST NOT authorize admin promote-revision -> 403.
	recWorkerAuth := httptest.NewRecorder()
	reqWorker := httptest.NewRequest(http.MethodPost, promoteURL, strings.NewReader(promoteBody))
	reqWorker.Header.Set("Authorization", "Bearer worker-secret")
	h.ServeHTTP(recWorkerAuth, reqWorker)
	if recWorkerAuth.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: worker publishToken must not grant admin promote-revision, got %d", recWorkerAuth.Code)
	}

	// 6c. Read-only mirror rejects promote-revision even WITH valid admin token -> 403.
	hRO := buildRouter(store, "", apiConfig{readOnly: true, adminToken: "admin-secret", upstreamHF: "https://huggingface.co"})
	recRO := httptest.NewRecorder()
	reqRO := httptest.NewRequest(http.MethodPost, promoteURL, strings.NewReader(promoteBody))
	reqRO.Header.Set("Authorization", "Bearer admin-secret")
	hRO.ServeHTTP(recRO, reqRO)
	if recRO.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: read-only mirror must reject promote-revision with 403, got %d", recRO.Code)
	}

	// 6d. Admin token unset -> fails closed (403).
	hNoAdmin := buildRouter(store, "", apiConfig{publishToken: "worker-secret", upstreamHF: "https://huggingface.co"})
	recNoAdmin := httptest.NewRecorder()
	reqNoAdmin := httptest.NewRequest(http.MethodPost, promoteURL, strings.NewReader(promoteBody))
	reqNoAdmin.Header.Set("Authorization", "Bearer worker-secret")
	hNoAdmin.ServeHTTP(recNoAdmin, reqNoAdmin)
	if recNoAdmin.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: expected 403 when adminToken is unset, got %d", recNoAdmin.Code)
	}

	// 6e. Invalid body / >4 KiB body -> 400; unknown revision -> 404; ambiguous prefix -> 409.
	reqBig := httptest.NewRequest(http.MethodPost, promoteURL, strings.NewReader(`{"revision":"`+strings.Repeat("a", 5000)+`"}`))
	reqBig.Header.Set("Authorization", "Bearer admin-secret")
	recBig := httptest.NewRecorder()
	h.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >4 KiB promote-revision body, got %d", recBig.Code)
	}

	reqMiss := httptest.NewRequest(http.MethodPost, promoteURL, strings.NewReader(`{"revision":"9999999"}`))
	reqMiss.Header.Set("Authorization", "Bearer admin-secret")
	recMiss := httptest.NewRecorder()
	h.ServeHTTP(recMiss, reqMiss)
	if recMiss.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown revision promote, got %d", recMiss.Code)
	}

	reqAmbProm := httptest.NewRequest(http.MethodPost, "/api/v1/admin/repos/model/Qwen/AmbigRev/promote-revision", strings.NewReader(`{"revision":"deadbeef"}`))
	reqAmbProm.Header.Set("Authorization", "Bearer admin-secret")
	recAmbProm := httptest.NewRecorder()
	h.ServeHTTP(recAmbProm, reqAmbProm)
	if recAmbProm.Code != http.StatusConflict {
		t.Fatalf("expected 409 for ambiguous promote-revision, got %d", recAmbProm.Code)
	}

	// 6f. Valid admin token -> 200 lossless rollback to rev1, keeping BOTH revisions and BOTH .torrent blobs!
	reqPromote := httptest.NewRequest(http.MethodPost, promoteURL, strings.NewReader(promoteBody))
	reqPromote.Header.Set("Authorization", "Bearer admin-secret")
	recPromote := httptest.NewRecorder()
	h.ServeHTTP(recPromote, reqPromote)
	if recPromote.Code != http.StatusOK {
		t.Fatalf("promote-revision failed: code=%d body=%s", recPromote.Code, recPromote.Body.String())
	}
	var promoted catalog.Entry
	if err := json.Unmarshal(recPromote.Body.Bytes(), &promoted); err != nil {
		t.Fatal(err)
	}
	if promoted.Manifest.Revision != rev1 || promoted.Manifest.InfoHashV2 != oldIH2 {
		t.Fatalf("expected active revision rolled back to rev1 (%s), got rev=%s ih2=%s", oldIH2, promoted.Manifest.Revision, promoted.Manifest.InfoHashV2)
	}
	if promoted.RevisionCount != 2 || len(promoted.Revisions) != 1 || promoted.Revisions[0].Manifest.Revision != rev2 {
		t.Fatalf("expected lossless rollback retaining rev2 in archived revisions, got count=%d revs=%+v", promoted.RevisionCount, promoted.Revisions)
	}

	// Verify BOTH .torrent blobs are STILL served with 200 OK after rollback!
	for _, ih := range []string{oldIH2, newIH2} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/torrents/"+ih+".torrent", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected torrent %s still available (200) after rollback, got %d", ih, rec.Code)
		}
	}

	// 1-segment admin promote-revision also works!
	reqGptProm := httptest.NewRequest(http.MethodPost, "/api/v1/admin/repos/model/gpt2/promote-revision", strings.NewReader(`{"revision":"`+gV1.Manifest.InfoHashV2+`"}`))
	reqGptProm.Header.Set("Authorization", "Bearer admin-secret")
	recGptProm := httptest.NewRecorder()
	h.ServeHTTP(recGptProm, reqGptProm)
	if recGptProm.Code != http.StatusOK {
		t.Fatalf("1-segment gpt2 promote-revision failed: code=%d body=%s", recGptProm.Code, recGptProm.Body.String())
	}
	var gptPromoted catalog.Entry
	if err := json.Unmarshal(recGptProm.Body.Bytes(), &gptPromoted); err != nil {
		t.Fatal(err)
	}
	if gptPromoted.Manifest.Revision != rev1 {
		t.Fatalf("expected gpt2 promoted to rev1, got %s", gptPromoted.Manifest.Revision)
	}
}

func TestMirrorSyncDownloadsHistoricalRevisionTorrents(t *testing.T) {
	primaryStore, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rev1 := strings.Repeat("1", 40)
	rev2 := strings.Repeat("2", 40)
	files := []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 1024}}

	e1, tor1 := addVerifiedRepoWithPayload(t, primaryStore, "model", "Qwen/MirrorRev", "", rev1, 0, 'a', files)
	e2, tor2 := addVerifiedRepoWithPayload(t, primaryStore, "model", "Qwen/MirrorRev", "", rev2, 0, 'b', files)

	primaryHandler := buildRouter(primaryStore, "", apiConfig{readOnly: true, upstreamHF: "https://huggingface.co"})
	client := &http.Client{Transport: roundTripHandler{h: primaryHandler}}

	mirrorStore, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	imported, mirroredTorrents, err := syncMirrorOnceVerified(context.Background(), client, mirrorStore, "https://primary.test", nil, false, true)
	if err != nil {
		t.Fatalf("syncMirrorOnceVerified failed: %v", err)
	}
	if imported != 1 || mirroredTorrents != 2 {
		t.Fatalf("expected imported=1 mirroredTorrents=2 (active + historical), got imported=%d mirroredTorrents=%d", imported, mirroredTorrents)
	}

	got1, err := mirrorStore.ReadTorrentBytes(e1.Manifest.InfoHashV2)
	if err != nil || !bytes.Equal(got1, tor1) {
		t.Fatalf("mirror missing or mismatched historical v1 torrent: err=%v", err)
	}
	got2, err := mirrorStore.ReadTorrentBytes(e2.Manifest.InfoHashV2)
	if err != nil || !bytes.Equal(got2, tor2) {
		t.Fatalf("mirror missing or mismatched active v2 torrent: err=%v", err)
	}
}

func TestProbeUpstreamTreeFailClosedTruncationCyclesAndCrossSHA(t *testing.T) {
	revOld := strings.Repeat("1", 40)
	revNew := strings.Repeat("2", 40)
	otherSHA := strings.Repeat("3", 40)
	weightSHA := strings.Repeat("a", 64)

	// 1. Clean 10-page tree succeeds at the exact page limit.
	t.Run("exact_10_pages_succeeds", func(t *testing.T) {
		var calls atomic.Int32
		client := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path != "/api/models/Qwen/TenPages/tree/"+revNew {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			n := int(calls.Add(1))
			if n < maxUpstreamTreePages {
				w.Header().Set("Link", fmt.Sprintf(`<https://hf.test/api/models/Qwen/TenPages/tree/%s?recursive=1&cursor=p%d>; rel="next"`, revNew, n+1))
			}
			_, _ = fmt.Fprintf(w, `[{"type":"file","path":"shard_%02d.safetensors","size":1024}]`, n)
		})}}
		files, _, _, _, err := probeUpstreamTreeAndCommit(context.Background(), client, "https://hf.test", "model", "Qwen/TenPages", revNew)
		if err != nil {
			t.Fatalf("expected 10-page tree without further Link to succeed, got %v", err)
		}
		if calls.Load() != int32(maxUpstreamTreePages) || len(files) != maxUpstreamTreePages {
			t.Fatalf("expected %d calls and files, got calls=%d files=%d", maxUpstreamTreePages, calls.Load(), len(files))
		}
	})

	// 2. Truncated >10-page tree fails closed with error AND processCanaryCheck does NOT set
	//    SoftDeleteSuspected and does NOT enqueue autoRefreshDrift!
	t.Run("truncated_gt_10_pages_fails_closed_in_canary", func(t *testing.T) {
		var pageCalls atomic.Int32
		treeHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/models/Qwen/ElevenPages":
				_, _ = w.Write([]byte(`{"sha":"` + revNew + `","gated":false}`))
			case "/api/models/Qwen/ElevenPages/tree/" + revNew:
				n := int(pageCalls.Add(1))
				if n > maxUpstreamTreePages {
					t.Errorf("SECURITY/LIMIT: fetched page %d beyond maxUpstreamTreePages=%d", n, maxUpstreamTreePages)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				// Even on page 10, advertise page 11 so the tree is provably truncated (weight would be on page 11!).
				w.Header().Set("Link", fmt.Sprintf(`<https://hf.test/api/models/Qwen/ElevenPages/tree/%s?recursive=1&cursor=p%d>; rel="next"`, revNew, n+1))
				_, _ = fmt.Fprintf(w, `[{"type":"file","path":"docs/page_%02d.txt","size":128}]`, n)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})
		client := &http.Client{Transport: roundTripHandler{h: treeHandler}}

		if _, _, _, _, err := probeUpstreamTreeAndCommit(context.Background(), client, "https://hf.test", "model", "Qwen/ElevenPages", revNew); err == nil || !strings.Contains(err.Error(), "truncated") {
			t.Fatalf("expected truncated error for >%d-page tree, got %v", maxUpstreamTreePages, err)
		}
		if pageCalls.Load() != int32(maxUpstreamTreePages) {
			t.Fatalf("expected exactly %d tree page fetches before failing closed, got %d", maxUpstreamTreePages, pageCalls.Load())
		}

		// Now verify end-to-end through processCanaryCheck: must fail closed without SoftDeleteSuspected or auto-refresh!
		pageCalls.Store(0)
		store, err := catalog.NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		addVerifiedRepoWithPayload(t, store, "model", "Qwen/ElevenPages", "", revOld, 0, 'w', []manifest.FileEntry{
			{Path: "model.safetensors", SizeBytes: 10_000_000, SHA256: weightSHA},
			{Path: "config.json", SizeBytes: 512},
		})
		now := time.Now().UTC().Truncate(time.Second)
		_, drifted, enqueued, err := processCanaryCheck(
			context.Background(), client, store, "https://hf.test",
			"model", "Qwen/ElevenPages",
			canaryOptions{autoRefreshDrift: true, readOnly: false, refreshCooldown: 24 * time.Hour},
			make(map[string]time.Time), now,
		)
		if err != nil {
			t.Fatalf("unexpected processCanaryCheck error: %v", err)
		}
		if !drifted {
			t.Fatal("expected drifted=true for new upstream SHA")
		}
		if enqueued {
			t.Fatal("CRITICAL: processCanaryCheck must NOT enqueue autoRefreshDrift on truncated >10-page tree")
		}
		if jobs := store.ListArchiveJobs(10); len(jobs) != 0 {
			t.Fatalf("CRITICAL: expected 0 queued archive jobs on truncated tree, got %+v", jobs)
		}
		entry, ok := store.Get("model", "Qwen/ElevenPages")
		if !ok || entry == nil {
			t.Fatal("missing catalog entry after canary check")
		}
		if entry.Drift != nil {
			t.Fatalf("CRITICAL: truncated tree must fail closed with Drift==nil (never SoftDeleteSuspected=%v), got %+v", entry.Drift.SoftDeleteSuspected, entry.Drift)
		}
	})

	// 3. Cyclic pagination Link headers (self-loop and multi-page cycle) MUST return explicit error!
	t.Run("cyclic_link_self_loop", func(t *testing.T) {
		var calls atomic.Int32
		client := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Link", fmt.Sprintf(`<https://hf.test/api/models/Qwen/Cyclic/tree/%s?recursive=1>; rel="next"`, revNew))
			_, _ = w.Write([]byte(`[{"type":"file","path":"config.json","size":100}]`))
		})}}
		_, _, _, _, err := probeUpstreamTreeAndCommit(context.Background(), client, "https://hf.test", "model", "Qwen/Cyclic", revNew)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "cyclic") {
			t.Fatalf("expected cyclic pagination error on self-loop Link, got %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected immediate cycle detection after 1 request, got %d", calls.Load())
		}
	})

	t.Run("cyclic_link_two_page_loop", func(t *testing.T) {
		var calls atomic.Int32
		client := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("cursor") == "" {
				w.Header().Set("Link", fmt.Sprintf(`</api/models/Qwen/Cyclic2/tree/%s?recursive=1&cursor=p2>; rel="next"`, revNew))
				_, _ = w.Write([]byte(`[{"type":"file","path":"a.json","size":10}]`))
				return
			}
			// Page 2 loops back to page 1.
			w.Header().Set("Link", fmt.Sprintf(`<https://hf.test/api/models/Qwen/Cyclic2/tree/%s?recursive=1>; rel="next"`, revNew))
			_, _ = w.Write([]byte(`[{"type":"file","path":"b.json","size":10}]`))
		})}}
		_, _, _, _, err := probeUpstreamTreeAndCommit(context.Background(), client, "https://hf.test", "model", "Qwen/Cyclic2", revNew)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "cyclic") {
			t.Fatalf("expected cyclic pagination error on 2-page loop, got %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected cycle detection after 2 requests, got %d", calls.Load())
		}
	})

	// 4. >10,000-file tree fails closed (both extra file item and 10,000 files + Link rel="next"),
	//    while exact 10,000 files (+ trailing directory) with no Link succeeds!
	buildTreeJSON := func(nFiles int, includeTrailingDir bool) []byte {
		var b strings.Builder
		b.Grow(nFiles*44 + 64)
		b.WriteByte('[')
		for i := 0; i < nFiles; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"type":"file","path":"f`)
			b.WriteString(strconv.Itoa(i))
			b.WriteString(`","size":1}`)
		}
		if includeTrailingDir {
			if nFiles > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"type":"directory","path":"empty_dir","size":0}`)
		}
		b.WriteByte(']')
		return []byte(b.String())
	}

	t.Run("exact_10000_files_no_next_succeeds", func(t *testing.T) {
		payload := buildTreeJSON(maxUpstreamTreeFiles, true)
		client := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/models/Qwen/Exact10k/tree/"+revNew {
				_, _ = w.Write(payload)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		})}}
		files, _, _, _, err := probeUpstreamTreeAndCommit(context.Background(), client, "https://hf.test", "model", "Qwen/Exact10k", revNew)
		if err != nil {
			t.Fatalf("expected exact %d files with no next page to succeed, got %v", maxUpstreamTreeFiles, err)
		}
		if len(files) != maxUpstreamTreeFiles {
			t.Fatalf("expected %d files, got %d", maxUpstreamTreeFiles, len(files))
		}
	})

	t.Run("over_10000_files_in_items_errors", func(t *testing.T) {
		payload := buildTreeJSON(maxUpstreamTreeFiles+1, false)
		client := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(payload)
		})}}
		_, _, _, _, err := probeUpstreamTreeAndCommit(context.Background(), client, "https://hf.test", "model", "Qwen/Over10k", revNew)
		if err == nil || !strings.Contains(err.Error(), "truncated") || !strings.Contains(err.Error(), "files") {
			t.Fatalf("expected truncated files error for %d files, got %v", maxUpstreamTreeFiles+1, err)
		}
	})

	t.Run("exact_10000_files_with_next_link_errors", func(t *testing.T) {
		payload := buildTreeJSON(maxUpstreamTreeFiles, false)
		var calls atomic.Int32
		client := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Link", fmt.Sprintf(`<https://hf.test/api/models/Qwen/Exact10kNext/tree/%s?recursive=1&cursor=p2>; rel="next"`, revNew))
			_, _ = w.Write(payload)
		})}}
		_, _, _, _, err := probeUpstreamTreeAndCommit(context.Background(), client, "https://hf.test", "model", "Qwen/Exact10kNext", revNew)
		if err == nil || !strings.Contains(err.Error(), "truncated") || !strings.Contains(err.Error(), "files") {
			t.Fatalf("expected truncated files error for 10,000 files + Link rel=next, got %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected fail-closed after 1 page without fetching page 2, got %d calls", calls.Load())
		}
	})

	// 5. Cross-SHA Link header MUST be rejected!
	t.Run("cross_sha_link_rejected", func(t *testing.T) {
		for _, badLink := range []string{
			fmt.Sprintf(`<https://hf.test/api/models/Qwen/CrossSHA/tree/%s?recursive=1&cursor=p2>; rel="next"`, otherSHA),
			fmt.Sprintf(`</api/models/Qwen/CrossSHA/tree/%s?recursive=1&cursor=p2>; rel="next"`, otherSHA),
			fmt.Sprintf(`<https://hf.test/api/models/Qwen/CrossSHA/tree/%s0?recursive=1&cursor=p2>; rel="next"`, revNew),
		} {
			client := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Link", badLink)
				_, _ = w.Write([]byte(`[{"type":"file","path":"config.json","size":10}]`))
			})}}
			if _, _, _, _, err := probeUpstreamTreeAndCommit(context.Background(), client, "https://hf.test", "model", "Qwen/CrossSHA", revNew); err == nil {
				t.Errorf("SECURITY: expected cross-SHA Link %q to be rejected", badLink)
			}
		}
	})
}

func TestGetRevisionDistinguishesMissingRepoVsMissingRevision(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rev1 := strings.Repeat("1", 40)
	files := []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 1024}}
	addVerifiedRepoWithPayload(t, store, "model", "Qwen/ExistingRepo", "", rev1, 0, 'a', files)
	addVerifiedRepoWithPayload(t, store, "model", "gpt2", "", rev1, 0, 'b', files)
	addVerifiedRepoWithPayload(t, store, "dataset", "HuggingFaceFW/SubOnly", "eng_Latn", rev1, 0, 'c', files)

	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})

	cases := []struct {
		name      string
		path      string
		wantError string
	}{
		{
			name:      "missing_2seg_repo",
			path:      "/api/v1/repos/model/Qwen/DoesNotExist/revisions/" + rev1,
			wantError: "repository not found in OpenFace catalog",
		},
		{
			name:      "existing_2seg_repo_missing_rev",
			path:      "/api/v1/repos/model/Qwen/ExistingRepo/revisions/9999999",
			wantError: "revision not found in OpenFace catalog",
		},
		{
			name:      "missing_1seg_repo",
			path:      "/api/v1/repos/model/nonexistent/revisions/" + rev1,
			wantError: "repository not found in OpenFace catalog",
		},
		{
			name:      "existing_1seg_repo_missing_rev",
			path:      "/api/v1/repos/model/gpt2/revisions/9999999",
			wantError: "revision not found in OpenFace catalog",
		},
		{
			name:      "missing_subset_repo",
			path:      "/api/v1/repos/dataset/HuggingFaceFW/SubOnly/revisions/" + rev1 + "?subset=fra_Latn",
			wantError: "repository not found in OpenFace catalog",
		},
		{
			name:      "existing_subset_missing_rev",
			path:      "/api/v1/repos/dataset/HuggingFaceFW/SubOnly/revisions/9999999?subset=eng_Latn",
			wantError: "revision not found in OpenFace catalog",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("expected 404 for %s, got %d (%s)", tc.path, rec.Code, rec.Body.String())
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode error JSON: %v (body=%s)", err, rec.Body.String())
			}
			if body["error"] != tc.wantError {
				t.Fatalf("error = %q, want %q", body["error"], tc.wantError)
			}
		})
	}
}

func TestPromoteRevisionEnforcesTrustedWitnesses(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	trustedPub, trustedPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, untrustedPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	trustedSet := map[string]bool{hex.EncodeToString(trustedPub): true}

	addSignedRevision := func(repoID, rev string, payloadByte byte, signWith ed25519.PrivateKey, witnessName string) *catalog.Entry {
		t.Helper()
		pack, perr := torrentpack.PackStream([]torrentpack.FileSpec{
			{
				RelPath: "payload.safetensors",
				Size:    64,
				Open: func() (io.ReadCloser, error) {
					return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte{payloadByte}, 64))), nil
				},
			},
		}, torrentpack.PackOptions{Name: torrentpack.CanonicalRepoName(repoID, rev)})
		if perr != nil {
			t.Fatal(perr)
		}
		files := []manifest.FileEntry{{Path: "payload.safetensors", SizeBytes: 64}}
		m := manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         repoID,
			RepoType:       "model",
			Revision:       rev,
			License:        "Apache-2.0",
			Tier:           0,
			TotalSizeBytes: pack.TotalBytes,
			PieceLength:    pack.PieceLength,
			InfoHashV1:     pack.InfoHashV1,
			InfoHashV2:     pack.InfoHashV2,
			MagnetURI:      pack.MagnetURI,
			Files:          files,
			Security:       manifest.AuditSecurity(files),
			CreatedAt:      time.Now().UTC().Truncate(time.Second),
		}
		if signWith != nil {
			if serr := m.Sign(witnessName, signWith); serr != nil {
				t.Fatal(serr)
			}
		}
		e, uerr := store.UpsertManifest(m, pack.TorrentBytes)
		if uerr != nil {
			t.Fatal(uerr)
		}
		return e
	}

	revUnsigned := "1111111000000000000000000000000000000001"
	revUntrusted := "2222222000000000000000000000000000000002"
	revTrustedOld := "3333333000000000000000000000000000000003"
	revTrustedCur := "4444444000000000000000000000000000000004"

	addSignedRevision("Qwen/WitnessPromote", revUnsigned, '1', nil, "")
	addSignedRevision("Qwen/WitnessPromote", revUntrusted, '2', untrustedPriv, "revoked-witness")
	addSignedRevision("Qwen/WitnessPromote", revTrustedOld, '3', trustedPriv, "trusted-witness")
	addSignedRevision("Qwen/WitnessPromote", revTrustedCur, '4', trustedPriv, "trusted-witness")

	// Also add a repo with an ambiguous 8-char prefix to ensure 409 still works with trustedWitnesses set.
	addSignedRevision("Qwen/WitnessAmbig", "deadbeef10000000000000000000000000000001", 'a', trustedPriv, "trusted-witness")
	addSignedRevision("Qwen/WitnessAmbig", "deadbeef20000000000000000000000000000002", 'b', trustedPriv, "trusted-witness")

	h := buildRouter(store, "", apiConfig{
		publishToken:     "worker-secret",
		adminToken:       "admin-secret",
		trustedWitnesses: trustedSet,
		upstreamHF:       "https://huggingface.co",
	})

	promoteURL := "/api/v1/admin/repos/model/Qwen/WitnessPromote/promote-revision"

	// 1. Unsigned historical revision MUST be refused with 403 Forbidden.
	for label, rev := range map[string]string{
		"unsigned":          revUnsigned,
		"untrusted_witness": revUntrusted,
	} {
		req := httptest.NewRequest(http.MethodPost, promoteURL, strings.NewReader(`{"revision":"`+rev+`"}`))
		req.Header.Set("Authorization", "Bearer admin-secret")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("SECURITY (%s): expected 403 Forbidden, got %d (%s)", label, rec.Code, rec.Body.String())
		}
		var errBody map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
			t.Fatalf("decode error JSON: %v", err)
		}
		if errBody["error"] != "target revision lacks a trusted Ed25519 witness signature" {
			t.Fatalf("SECURITY (%s): error = %q, want trusted witness error", label, errBody["error"])
		}
		// Active revision MUST remain revTrustedCur.
		cur, ok := store.Get("model", "Qwen/WitnessPromote")
		if !ok || cur.Manifest.Revision != revTrustedCur {
			t.Fatalf("SECURITY (%s): active revision changed unexpectedly to %v", label, cur)
		}
	}

	// 2. Missing revision still returns 404 and ambiguous prefix still returns 409.
	reqMiss := httptest.NewRequest(http.MethodPost, promoteURL, strings.NewReader(`{"revision":"9999999"}`))
	reqMiss.Header.Set("Authorization", "Bearer admin-secret")
	recMiss := httptest.NewRecorder()
	h.ServeHTTP(recMiss, reqMiss)
	if recMiss.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown revision with trustedWitnesses, got %d (%s)", recMiss.Code, recMiss.Body.String())
	}

	reqAmbig := httptest.NewRequest(http.MethodPost, "/api/v1/admin/repos/model/Qwen/WitnessAmbig/promote-revision", strings.NewReader(`{"revision":"deadbeef"}`))
	reqAmbig.Header.Set("Authorization", "Bearer admin-secret")
	recAmbig := httptest.NewRecorder()
	h.ServeHTTP(recAmbig, reqAmbig)
	if recAmbig.Code != http.StatusConflict {
		t.Fatalf("expected 409 for ambiguous revision with trustedWitnesses, got %d (%s)", recAmbig.Code, recAmbig.Body.String())
	}

	// 3. Trusted-witness historical revision succeeds with 200 OK!
	reqOK := httptest.NewRequest(http.MethodPost, promoteURL, strings.NewReader(`{"revision":"`+revTrustedOld+`"}`))
	reqOK.Header.Set("Authorization", "Bearer admin-secret")
	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for trusted-witness rollback, got %d (%s)", recOK.Code, recOK.Body.String())
	}
	var promoted catalog.Entry
	if err := json.Unmarshal(recOK.Body.Bytes(), &promoted); err != nil {
		t.Fatal(err)
	}
	if promoted.Manifest.Revision != revTrustedOld {
		t.Fatalf("expected promoted revision %s, got %s", revTrustedOld, promoted.Manifest.Revision)
	}
}

func TestOneSegmentRevisionsTorrentAndVariantsRoutingCollision(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 1024}}

	// 1-segment repo "gpt2" without revisions named "torrent" or "variants".
	rev1 := strings.Repeat("1", 40)
	addVerifiedRepoWithPayload(t, store, "model", "gpt2", "", rev1, 0, 'g', files)

	// 1-segment repo "bert" that literally has revisions named "torrent" and "variants" (plus a current rev).
	bertTorRev, _ := addVerifiedRepoWithPayload(t, store, "model", "bert", "", "torrent", 0, 't', files)
	bertVarRev, _ := addVerifiedRepoWithPayload(t, store, "model", "bert", "", "variants", 0, 'v', files)
	addVerifiedRepoWithPayload(t, store, "model", "bert", "", strings.Repeat("2", 40), 0, 'c', files)

	// Real 2-segment repo literally named "myorg/revisions" (must still serve /torrent and /variants!).
	_, orgRevTorBytes := addVerifiedRepoWithPayload(t, store, "model", "myorg/revisions", "", strings.Repeat("3", 40), 0, 'r', files)

	h := buildRouter(store, "", apiConfig{upstreamHF: "https://huggingface.co"})

	// 1. GET /api/v1/repos/model/gpt2/revisions/torrent -> routes to revision lookup on gpt2 (404 revision not found, NOT torrent not found!).
	for _, suffix := range []string{"torrent", "variants"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/gpt2/revisions/"+suffix, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for gpt2/revisions/%s, got %d (%s)", suffix, rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["error"] != "revision not found in OpenFace catalog" {
			t.Fatalf("gpt2/revisions/%s routed to wrong handler: error=%q, want %q", suffix, body["error"], "revision not found in OpenFace catalog")
		}
	}

	// 2. GET /api/v1/repos/model/bert/revisions/torrent and /variants -> 200 returning the exact archived revision!
	for revName, wantIH2 := range map[string]string{
		"torrent":  bertTorRev.Manifest.InfoHashV2,
		"variants": bertVarRev.Manifest.InfoHashV2,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/bert/revisions/"+revName, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for bert/revisions/%s, got %d (%s)", revName, rec.Code, rec.Body.String())
		}
		var got catalog.Entry
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Manifest.Revision != revName || got.Manifest.InfoHashV2 != wantIH2 {
			t.Fatalf("bert/revisions/%s returned rev=%q ih2=%q, want rev=%q ih2=%q", revName, got.Manifest.Revision, got.Manifest.InfoHashV2, revName, wantIH2)
		}
	}

	// 3. Real 2-segment repo "myorg/revisions" MUST still serve /torrent and /variants cleanly!
	recTor := httptest.NewRecorder()
	h.ServeHTTP(recTor, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/myorg/revisions/torrent", nil))
	if recTor.Code != http.StatusOK || !bytes.Equal(recTor.Body.Bytes(), orgRevTorBytes) {
		t.Fatalf("expected 200 torrent blob for real 2-seg myorg/revisions, got code=%d len=%d", recTor.Code, recTor.Body.Len())
	}

	recVar := httptest.NewRecorder()
	h.ServeHTTP(recVar, httptest.NewRequest(http.MethodGet, "/api/v1/repos/model/myorg/revisions/variants", nil))
	if recVar.Code != http.StatusOK {
		t.Fatalf("expected 200 variants JSON for real 2-seg myorg/revisions, got code=%d body=%s", recVar.Code, recVar.Body.String())
	}
	var varResp struct {
		RepoID string `json:"repo_id"`
	}
	if err := json.Unmarshal(recVar.Body.Bytes(), &varResp); err != nil {
		t.Fatal(err)
	}
	if varResp.RepoID != "myorg/revisions" {
		t.Fatalf("expected variants repo_id=myorg/revisions, got %q", varResp.RepoID)
	}
}

func TestProcessCanaryCheckSkipsBitTorrentNativeEntry(t *testing.T) {
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	payload := []byte("mistral-nemochonk-nano-95b-mxfp4")
	pack, err := torrentpack.PackStream([]torrentpack.FileSpec{
		{
			RelPath: "model.safetensors",
			Size:    int64(len(payload)),
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(payload)), nil
			},
		},
	}, torrentpack.PackOptions{Name: "mistralai--NemoChonk-2026-Nano-95BA7B-MXFP4@official-torrent"})
	if err != nil {
		t.Fatal(err)
	}
	entry, err := store.UpsertManifest(manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "mistralai/NemoChonk-2026-Nano-95BA7B-MXFP4",
		RepoType:       "model",
		Revision:       "official-torrent",
		License:        "Open-Weights",
		Tier:           0,
		Tags:           []string{"llm", "moe", "mxfp4", "bittorrent-native"},
		TotalSizeBytes: pack.TotalBytes,
		PieceLength:    pack.PieceLength,
		InfoHashV1:     pack.InfoHashV1,
		InfoHashV2:     pack.InfoHashV2,
		MagnetURI:      pack.MagnetURI,
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}, pack.TorrentBytes)
	if err != nil {
		t.Fatalf("UpsertManifest: %v", err)
	}
	if entry.UpstreamStatus != catalog.UpstreamBitTorrentNative {
		t.Fatalf("expected UpstreamStatus=%q, got %q", catalog.UpstreamBitTorrentNative, entry.UpstreamStatus)
	}

	var httpHits atomic.Int32
	client := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits.Add(1)
		t.Errorf("unexpected Hugging Face HTTP request for BitTorrent-native entry: %s", r.URL.String())
		w.WriteHeader(http.StatusNotFound)
	})}}

	retryAfter, drifted, enqueued, err := processCanaryCheck(
		context.Background(),
		client,
		store,
		"https://hf.test",
		"model",
		"mistralai/NemoChonk-2026-Nano-95BA7B-MXFP4",
		canaryOptions{autoRefreshDrift: true, refreshCooldown: 24 * time.Hour},
		map[string]time.Time{},
		time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC),
	)
	if err != nil || retryAfter != 0 || drifted || enqueued {
		t.Fatalf("expected clean no-op skip for BitTorrent-native entry, got retryAfter=%v drifted=%v enqueued=%v err=%v",
			retryAfter, drifted, enqueued, err)
	}
	if httpHits.Load() != 0 {
		t.Fatalf("expected 0 HTTP probes to Hugging Face for BitTorrent-native entry, got %d", httpHits.Load())
	}
	got, ok := store.Get("model", "mistralai/NemoChonk-2026-Nano-95BA7B-MXFP4")
	if !ok || got.UpstreamStatus != catalog.UpstreamBitTorrentNative {
		t.Fatalf("expected UpstreamStatus=%q preserved, got ok=%v status=%q", catalog.UpstreamBitTorrentNative, ok, got.UpstreamStatus)
	}
}

func TestProbeUpstreamTreeAndCommitRetryAfter429Propagation(t *testing.T) {
	revOld := strings.Repeat("1", 40)
	revNew := strings.Repeat("2", 40)
	weightSHA := strings.Repeat("a", 64)

	// 1. Direct probeUpstreamTreeAndCommit on /tree/{sha} HTTP 429 with explicit Retry-After.
	tree429Client := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/Qwen/RateLimited":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sha":"` + revNew + `","gated":false}`))
		case "/api/models/Qwen/RateLimited/tree/" + revNew:
			w.Header().Set("Retry-After", "75")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limit exceeded"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})}}

	_, _, _, ra, err := probeUpstreamTreeAndCommit(context.Background(), tree429Client, "https://hf.test", "model", "Qwen/RateLimited", revNew)
	if err == nil {
		t.Fatal("expected error on /tree/{sha} HTTP 429")
	}
	if ra != 75*time.Second {
		t.Fatalf("expected retryAfter=75s from /tree/{sha} 429 Retry-After, got %v", ra)
	}

	// 2. End-to-end processCanaryCheck propagates retryAfter > 0 when /tree/{sha} returns 429!
	store, err := catalog.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	addVerifiedRepoWithPayload(t, store, "model", "Qwen/RateLimited", "", revOld, 0, 'r', []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 4096, SHA256: weightSHA},
	})
	now := time.Date(2026, 12, 18, 16, 0, 0, 0, time.UTC)
	gotRA, drifted, enqueued, err := processCanaryCheck(
		context.Background(), tree429Client, store, "https://hf.test",
		"model", "Qwen/RateLimited",
		canaryOptions{autoRefreshDrift: true, readOnly: false, refreshCooldown: 24 * time.Hour},
		map[string]time.Time{}, now,
	)
	if err != nil {
		t.Fatalf("unexpected error from processCanaryCheck: %v", err)
	}
	if !drifted || enqueued {
		t.Fatalf("expected drifted=true enqueued=false on /tree 429, got drifted=%v enqueued=%v", drifted, enqueued)
	}
	if gotRA != 75*time.Second {
		t.Fatalf("expected processCanaryCheck to propagate retryAfter=75s, got %v", gotRA)
	}

	// 3. HTTP 503 with missing Retry-After defaults cleanly to 60s.
	tree503Client := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("temporarily unavailable"))
	})}}
	_, _, _, ra503, err503 := probeUpstreamTreeAndCommit(context.Background(), tree503Client, "https://hf.test", "model", "Qwen/RateLimited", revNew)
	if err503 == nil || ra503 != 60*time.Second {
		t.Fatalf("expected error + default 60s retryAfter on HTTP 503, got ra=%v err=%v", ra503, err503)
	}

	// 4. HTTP 429 on /commits/{sha} preserves fetched tree files while still propagating retryAfter > 0.
	commits429Client := &http.Client{Transport: roundTripHandler{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/Qwen/Commit429/tree/" + revNew:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"type":"file","path":"config.json","size":128}]`))
		case "/api/models/Qwen/Commit429/commits/" + revNew:
			w.Header().Set("Retry-After", "45")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`slow down`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})}}
	files, _, _, raCommit, errCommit := probeUpstreamTreeAndCommit(context.Background(), commits429Client, "https://hf.test", "model", "Qwen/Commit429", revNew)
	if errCommit != nil || len(files) != 1 || raCommit != 45*time.Second {
		t.Fatalf("expected /commits 429 to return tree files + retryAfter=45s, got files=%d ra=%v err=%v", len(files), raCommit, errCommit)
	}
}
