package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/snapshotcache"
)

func makeSignedRevisionManifest(t *testing.T, priv ed25519.PrivateKey, repoType, repoID, subset, rev, ih2 string, files []manifest.FileEntry, webSeeds []string, createdAt time.Time) manifest.Manifest {
	t.Helper()
	var total int64
	for _, f := range files {
		total += f.SizeBytes
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       repoType,
		Subset:         subset,
		Revision:       rev,
		Tier:           0,
		TotalSizeBytes: total,
		PieceLength:    262144,
		InfoHashV2:     ih2,
		WebSeeds:       webSeeds,
		Files:          files,
		Security:       manifest.AuditSecurity(files),
		CreatedAt:      createdAt.UTC().Truncate(time.Second),
	}
	if priv != nil {
		if err := m.Sign("revisions-test-witness", priv); err != nil {
			t.Fatalf("sign manifest %s@%s: %v", repoID, rev, err)
		}
	}
	return m
}

func writeTestSnapshotCache(t *testing.T, openfaceHome, apiURL string, entries []catalog.Entry, fetchedAt time.Time) {
	t.Helper()
	cacheDir := filepath.Join(openfaceHome, "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatalf("mkdir cacheDir: %v", err)
	}
	var buf bytes.Buffer
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatalf("marshal snapshot entry: %v", err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "catalog-snapshot.jsonl"), buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write snapshot: %v", err)
	}
	metaBytes, err := json.Marshal(snapshotcache.Meta{
		FetchedAt: fetchedAt.UTC().Truncate(time.Second),
		SourceURL: strings.TrimRight(apiURL, "/"),
	})
	if err != nil {
		t.Fatalf("marshal meta: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "catalog-snapshot.meta.json"), metaBytes, 0o600); err != nil {
		t.Fatalf("write meta: %v", err)
	}
}

func TestCmdRevisionsOnlineJSONAndDriftDisplay(t *testing.T) {
	curSHA := "2222222222222222222222222222222222222222"
	midSHA := "1111111111111111111111111111111111111111"
	genSHA := "0000000000000000000000000000000000000000"
	upSHA := "deadbeef1234567890abcdef1234567890abcdef"

	var gotPath, gotSubset string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotSubset = r.URL.Query().Get("subset")
		if r.URL.Path != "/api/v1/repos/model/Qwen/Qwen3-0.6B-FP8/revisions" {
			http.NotFound(w, r)
			return
		}
		resp := revisionsResponse{
			RepoType:        "model",
			RepoID:          "Qwen/Qwen3-0.6B-FP8",
			Subset:          gotSubset,
			CurrentRevision: curSHA,
			RevisionCount:   3,
			Revisions: []catalog.RevisionSummary{
				{
					Revision:        curSHA,
					InfoHashV2:      strings.Repeat("2", 64),
					TotalSizeBytes:  1_200_000_000,
					FileCount:       4,
					ArchivedAt:      time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC),
					VerifiedWitness: 3,
					SeederCount:     12,
					DriftClass:      catalog.DriftConfigFix,
					Diff:            &catalog.RevisionDiff{ModifiedFiles: 1, Summary: "Config/tokenizer updated (1 file(s)) (tokenizer_config.json)"},
					Current:         true,
				},
				{
					Revision:        midSHA,
					InfoHashV2:      strings.Repeat("1", 64),
					TotalSizeBytes:  1_150_000_000,
					FileCount:       4,
					ArchivedAt:      time.Date(2026, 7, 15, 0, 0, 0, 0, time.UTC),
					VerifiedWitness: 2,
					SeederCount:     5,
					DriftClass:      catalog.DriftWeightsAdded,
					Diff:            &catalog.RevisionDiff{AddedFiles: 1, Summary: "1 new weight file(s) added (model-Q4_K_M.gguf)"},
					Current:         false,
				},
				{
					Revision:        genSHA,
					InfoHashV2:      strings.Repeat("0", 64),
					TotalSizeBytes:  1_000_000_000,
					FileCount:       3,
					ArchivedAt:      time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
					VerifiedWitness: 1,
					SeederCount:     2,
					Current:         false,
				},
			},
			Drift: &catalog.DriftSummary{
				Class:             catalog.DriftDestructiveOrUnsafe,
				UpstreamCommitSHA: upSHA,
				CommitTitle:       "Remove safetensors and add custom runner",
				Summary:           "1 new unsafe file(s) (runner.py); 1 weight file(s) removed",
				NewUnsafeFiles:    []string{"runner.py"},
				SampleChanged:     []string{"runner.py", "model.safetensors"},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	// 1. Human-readable output with drift banner + revision table + pull hint.
	var outBuf, errBuf bytes.Buffer
	err := cmdRevisionsWithWriters(context.Background(), []string{
		"--api", srv.URL,
		"--subset", "fp8",
		"Qwen/Qwen3-0.6B-FP8",
	}, &outBuf, &errBuf)
	if err != nil {
		t.Fatalf("cmdRevisions online failed: %v", err)
	}
	if gotPath != "/api/v1/repos/model/Qwen/Qwen3-0.6B-FP8/revisions" || gotSubset != "fp8" {
		t.Fatalf("unexpected request path=%q subset=%q", gotPath, gotSubset)
	}
	out := outBuf.String()
	for _, want := range []string{
		"Revisions for Qwen/Qwen3-0.6B-FP8",
		"destructive_or_unsafe",
		upSHA[:12],
		"Remove safetensors and add custom runner",
		"runner.py",
		"model.safetensors",
		"[CURRENT]",
		"[ARCHIVED]",
		"[GENESIS]",
		curSHA[:12],
		midSHA[:12],
		genSHA[:12],
		"tokenizer_config.json",
		"openface pull Qwen/Qwen3-0.6B-FP8 --subset fp8 --rev " + midSHA[:12],
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected output to contain %q; got:\n%s", want, out)
		}
	}

	// 2. --json output preserves exact structured payload.
	outBuf.Reset()
	errBuf.Reset()
	err = cmdRevisionsWithWriters(context.Background(), []string{
		"--catalog", srv.URL,
		"--json",
		"Qwen/Qwen3-0.6B-FP8",
	}, &outBuf, &errBuf)
	if err != nil {
		t.Fatalf("cmdRevisions --json failed: %v", err)
	}
	var parsed revisionsResponse
	if err := json.Unmarshal(outBuf.Bytes(), &parsed); err != nil {
		t.Fatalf("decode --json output: %v\nraw:\n%s", err, outBuf.String())
	}
	if parsed.RevisionCount != 3 || len(parsed.Revisions) != 3 || parsed.CurrentRevision != curSHA {
		t.Fatalf("unexpected parsed JSON revisions: %+v", parsed)
	}
	if parsed.Drift == nil || parsed.Drift.Class != catalog.DriftDestructiveOrUnsafe || parsed.Drift.UpstreamCommitSHA != upSHA {
		t.Fatalf("unexpected parsed drift: %+v", parsed.Drift)
	}
}

func TestCmdRevisionsOfflineAndNetworkFallback(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	home := t.TempDir()
	t.Setenv("OPENFACE_HOME", home)
	t.Setenv("OPENFACE_TRUSTED_WITNESSES", "")

	rev0 := "a000000000000000000000000000000000000000"
	rev1 := "b111111111111111111111111111111111111111"
	revTampered := "c222222222222222222222222222222222222222"
	upSHA := "d333333333333333333333333333333333333333"

	m0 := makeSignedRevisionManifest(t, priv, "model", "Qwen/Offline-Rev-Test", "", rev0, strings.Repeat("a", 64),
		[]manifest.FileEntry{{Path: "weights.safetensors", SizeBytes: 1024, SHA256: strings.Repeat("1", 64)}},
		nil, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	m1 := makeSignedRevisionManifest(t, priv, "model", "Qwen/Offline-Rev-Test", "", rev1, strings.Repeat("b", 64),
		[]manifest.FileEntry{{Path: "weights.safetensors", SizeBytes: 2048, SHA256: strings.Repeat("2", 64)}},
		nil, time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	mTampered := makeSignedRevisionManifest(t, priv, "model", "Qwen/Offline-Rev-Test", "", revTampered, strings.Repeat("c", 64),
		[]manifest.FileEntry{{Path: "weights.safetensors", SizeBytes: 4096, SHA256: strings.Repeat("3", 64)}},
		nil, time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC))
	mTampered.Files[0].SHA256 = strings.Repeat("f", 64) // tamper after signing

	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusServiceUnavailable)
	}))
	defer deadSrv.Close()

	entry := catalog.Entry{
		HasTorrentBlob:  true,
		SeederCount:     9,
		Health:          catalog.HealthVulnerable,
		VerifiedWitness: 1,
		Manifest:        m1,
		RevisionCount:   3,
		Revisions: []catalog.ArchivedRevision{
			{
				Manifest:        m0,
				HasTorrentBlob:  true,
				VerifiedWitness: 1,
				SeederCount:     4,
				ArchivedAt:      time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
				DriftClass:      catalog.DriftWeightsModified,
				Diff:            &catalog.RevisionDiff{ModifiedFiles: 1, Summary: "1 weight file(s) modified (weights.safetensors)"},
			},
			{
				Manifest:        mTampered,
				HasTorrentBlob:  true,
				VerifiedWitness: 1,
				SeederCount:     1,
				ArchivedAt:      time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC),
			},
		},
		Drift: &catalog.DriftSummary{
			Class:             catalog.DriftWeightsModified,
			UpstreamCommitSHA: upSHA,
			CommitTitle:       "Re-upload weights",
			Summary:           "1 weight file(s) modified (weights.safetensors)",
			SampleChanged:     []string{"weights.safetensors"},
		},
	}
	writeTestSnapshotCache(t, home, deadSrv.URL, []catalog.Entry{entry}, time.Date(2026, 7, 2, 0, 0, 0, 0, time.UTC))

	// 1. Explicit --offline --json synthesizes verified RevisionSummary + Drift and omits tampered revision.
	var outBuf, errBuf bytes.Buffer
	err = cmdRevisionsWithWriters(context.Background(), []string{
		"--api", deadSrv.URL,
		"--offline",
		"--trusted-witnesses", pubHex,
		"--json",
		"Qwen/Offline-Rev-Test",
	}, &outBuf, &errBuf)
	if err != nil {
		t.Fatalf("cmdRevisions --offline --json failed: %v", err)
	}
	var got revisionsResponse
	if err := json.Unmarshal(outBuf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal offline json: %v", err)
	}
	if !got.OfflineCache || got.CurrentRevision != rev1 || len(got.Revisions) != 2 {
		t.Fatalf("expected offline_cache=true and 2 verified revisions (excluding tampered), got %+v", got)
	}
	if got.Revisions[0].Revision != rev1 || !got.Revisions[0].Current || got.Revisions[1].Revision != rev0 || got.Revisions[1].Current {
		t.Fatalf("unexpected revision ordering: %+v", got.Revisions)
	}
	if got.Drift == nil || got.Drift.Class != catalog.DriftWeightsModified || got.Drift.UpstreamCommitSHA != upSHA {
		t.Fatalf("expected drift summary preserved offline, got %+v", got.Drift)
	}

	// 2. Online HTTP 503 automatically falls back to verified snapshot cache.
	outBuf.Reset()
	errBuf.Reset()
	err = cmdRevisionsWithWriters(context.Background(), []string{
		"--api", deadSrv.URL,
		"--trusted-witnesses", pubHex,
		"Qwen/Offline-Rev-Test",
	}, &outBuf, &errBuf)
	if err != nil {
		t.Fatalf("cmdRevisions fallback failed: %v", err)
	}
	if !strings.Contains(outBuf.String(), "[offline cache]") || !strings.Contains(outBuf.String(), rev0[:12]) || !strings.Contains(outBuf.String(), "weights_modified") {
		t.Fatalf("unexpected fallback output:\n%s", outBuf.String())
	}
	if strings.Contains(outBuf.String(), revTampered[:12]) {
		t.Fatalf("tampered revision leaked in offline output:\n%s", outBuf.String())
	}
	if !strings.Contains(errBuf.String(), "verified local catalog snapshot") {
		t.Fatalf("expected fallback notice on stderr, got %q", errBuf.String())
	}
}

func TestCmdPullHistoricalRevisionOnlineOfflineAndFailClosed(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	t.Setenv("OPENFACE_TRUSTED_WITNESSES", "")

	oldPayload := []byte(`{"version":"old-v1","safe":true}`)
	oldSum := sha256.Sum256(oldPayload)
	oldSHA256 := hex.EncodeToString(oldSum[:])

	newPayload := []byte(`{"version":"new-v2","safe":true}`)
	newSum := sha256.Sum256(newPayload)
	newSHA256 := hex.EncodeToString(newSum[:])

	oldRev := "1111222233334444555566667777888899990000"
	newRev := "aaaa222233334444555566667777888899990000"
	unsignedRev := "deadbeef00001111222233334444555566667777"
	forgedRev := "feedface00001111222233334444555566667777"
	swappedReq := "cafebabe00001111222233334444555566667777"
	oldIH2 := strings.Repeat("1", 64)
	newIH2 := strings.Repeat("a", 64)

	var srvURL string
	var oldEntry, newEntry, unsignedEntry, forgedEntry catalog.Entry

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/repos/model/org/hist-model":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(newEntry)
		case "/api/v1/repos/model/org/hist-model/revisions/" + oldRev,
			"/api/v1/repos/model/org/hist-model/revisions/" + oldRev[:12],
			"/api/v1/repos/model/org/hist-model/revisions/" + oldIH2:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(oldEntry)
		case "/api/v1/repos/model/org/hist-model/revisions/" + unsignedRev:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(unsignedEntry)
		case "/api/v1/repos/model/org/hist-model/revisions/" + forgedRev:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(forgedEntry)
		case "/api/v1/repos/model/org/hist-model/revisions/" + swappedReq:
			// Rogue mirror returns validly signed newEntry when client asked for swappedReq!
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(newEntry)
		case "/v1/config.json":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(oldPayload)))
			w.Header().Set("Accept-Ranges", "bytes")
			_, _ = w.Write(oldPayload)
		case "/v2/config.json":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(newPayload)))
			w.Header().Set("Accept-Ranges", "bytes")
			_, _ = w.Write(newPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	oldM := makeSignedRevisionManifest(t, priv, "model", "org/hist-model", "", oldRev, oldIH2,
		[]manifest.FileEntry{{Path: "config.json", SizeBytes: int64(len(oldPayload)), SHA256: oldSHA256}},
		[]string{srvURL + "/v1/"}, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	newM := makeSignedRevisionManifest(t, priv, "model", "org/hist-model", "", newRev, newIH2,
		[]manifest.FileEntry{{Path: "config.json", SizeBytes: int64(len(newPayload)), SHA256: newSHA256}},
		[]string{srvURL + "/v2/"}, time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	unsignedM := makeSignedRevisionManifest(t, nil, "model", "org/hist-model", "", unsignedRev, strings.Repeat("d", 64),
		[]manifest.FileEntry{{Path: "config.json", SizeBytes: int64(len(oldPayload)), SHA256: oldSHA256}},
		[]string{srvURL + "/v1/"}, time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC))
	forgedM := makeSignedRevisionManifest(t, priv, "model", "org/hist-model", "", forgedRev, strings.Repeat("f", 64),
		[]manifest.FileEntry{{Path: "config.json", SizeBytes: int64(len(oldPayload)), SHA256: oldSHA256}},
		[]string{srvURL + "/v1/"}, time.Date(2026, 6, 3, 0, 0, 0, 0, time.UTC))
	forgedM.Files[0].SHA256 = newSHA256 // tamper after Ed25519 signing!

	oldEntry = catalog.Entry{HasTorrentBlob: true, VerifiedWitness: 1, Manifest: oldM}
	newEntry = catalog.Entry{HasTorrentBlob: true, VerifiedWitness: 1, Manifest: newM}
	unsignedEntry = catalog.Entry{HasTorrentBlob: true, VerifiedWitness: 0, Manifest: unsignedM}
	forgedEntry = catalog.Entry{HasTorrentBlob: true, VerifiedWitness: 1, Manifest: forgedM}

	// 1. Online pull --rev <12-char prefix> downloads exact old_v1 file and verifies Ed25519 + SHA-256!
	outOnline := filepath.Join(t.TempDir(), "online-v1")
	if err := cmdPull([]string{
		"--api", srvURL,
		"--http", "--no-dht", "--no-seed", "--catalog-only",
		"--trusted-witnesses", pubHex,
		"--rev", oldRev[:12],
		"--out", outOnline,
		"org/hist-model",
	}); err != nil {
		t.Fatalf("online pull --rev prefix failed: %v", err)
	}
	gotOnlineBytes, err := os.ReadFile(filepath.Join(outOnline, "config.json"))
	if err != nil {
		t.Fatalf("read pulled v1 file: %v", err)
	}
	if !bytes.Equal(gotOnlineBytes, oldPayload) {
		t.Fatalf("expected old v1 payload %q, got %q", string(oldPayload), string(gotOnlineBytes))
	}

	// 2. Online pull --rev <infohash_v2> also resolves exact historical revision!
	outIH := filepath.Join(t.TempDir(), "online-ih2")
	if err := cmdPull([]string{
		"--api", srvURL,
		"--http", "--no-dht", "--no-seed", "--catalog-only",
		"--trusted-witnesses", pubHex,
		"--rev", oldIH2,
		"--out", outIH,
		"org/hist-model",
	}); err != nil {
		t.Fatalf("online pull --rev infohash_v2 failed: %v", err)
	}

	// 3. SECURITY: Unsigned historical revision MUST fail closed!
	errUnsigned := cmdPull([]string{
		"--api", srvURL,
		"--http", "--no-dht", "--no-seed", "--catalog-only",
		"--trusted-witnesses", pubHex,
		"--rev", unsignedRev,
		"--out", filepath.Join(t.TempDir(), "unsigned"),
		"org/hist-model",
	})
	if errUnsigned == nil || !strings.Contains(errUnsigned.Error(), "SECURITY") {
		t.Fatalf("SECURITY: expected fail-closed rejection on unsigned historical revision, got: %v", errUnsigned)
	}

	// 4. SECURITY: Forged/tampered historical revision MUST fail closed!
	errForged := cmdPull([]string{
		"--api", srvURL,
		"--http", "--no-dht", "--no-seed", "--catalog-only",
		"--trusted-witnesses", pubHex,
		"--rev", forgedRev,
		"--out", filepath.Join(t.TempDir(), "forged"),
		"org/hist-model",
	})
	if errForged == nil || !strings.Contains(errForged.Error(), "SECURITY") {
		t.Fatalf("SECURITY: expected fail-closed rejection on forged historical revision, got: %v", errForged)
	}

	// 5. SECURITY: Mirror returning a DIFFERENT validly signed revision MUST fail closed!
	errSwapped := cmdPull([]string{
		"--api", srvURL,
		"--http", "--no-dht", "--no-seed", "--catalog-only",
		"--trusted-witnesses", pubHex,
		"--rev", swappedReq,
		"--out", filepath.Join(t.TempDir(), "swapped"),
		"org/hist-model",
	})
	if errSwapped == nil || !strings.Contains(errSwapped.Error(), "does not match requested --revision") {
		t.Fatalf("SECURITY: expected mismatch rejection on substituted revision, got: %v", errSwapped)
	}

	// 6. Strict --rev validation rejects traversal, slashes, whitespace, >64 chars.
	for _, badRev := range []string{"../etc", "a/b", `a\b`, "a b", "abc..def", "-flag", strings.Repeat("a", 65), "rev;id"} {
		if err := cmdPull([]string{"--rev", badRev, "--no-dht", "org/hist-model"}); err == nil {
			t.Fatalf("SECURITY: expected invalid --rev %q to be rejected", badRev)
		}
	}

	// 7. Offline pull --offline --rev <old_prefix> resolves verified historical revision from snapshot cache
	//    and FAILS CLOSED on tampered/unsigned historical revisions inside the snapshot!
	home := t.TempDir()
	t.Setenv("OPENFACE_HOME", home)
	snapEntry := catalog.Entry{
		HasTorrentBlob:  true,
		VerifiedWitness: 1,
		Manifest:        newM,
		RevisionCount:   4,
		Revisions: []catalog.ArchivedRevision{
			{Manifest: oldM, HasTorrentBlob: true, VerifiedWitness: 1, SeederCount: 3},
			{Manifest: unsignedM, HasTorrentBlob: true, VerifiedWitness: 0, SeederCount: 1},
			{Manifest: forgedM, HasTorrentBlob: true, VerifiedWitness: 1, SeederCount: 1},
		},
	}
	writeTestSnapshotCache(t, home, srvURL, []catalog.Entry{snapEntry}, time.Date(2026, 7, 2, 0, 0, 0, 0, time.UTC))

	outOffline := filepath.Join(t.TempDir(), "offline-v1")
	if err := cmdPull([]string{
		"--api", srvURL,
		"--offline", "--http", "--no-seed", "--catalog-only",
		"--trusted-witnesses", pubHex,
		"--rev", oldRev[:12],
		"--out", outOffline,
		"org/hist-model",
	}); err != nil {
		t.Fatalf("offline pull --rev failed: %v", err)
	}
	gotOfflineBytes, err := os.ReadFile(filepath.Join(outOffline, "config.json"))
	if err != nil {
		t.Fatalf("read offline pulled v1 file: %v", err)
	}
	if !bytes.Equal(gotOfflineBytes, oldPayload) {
		t.Fatalf("expected offline pulled v1 payload %q, got %q", string(oldPayload), string(gotOfflineBytes))
	}

	// Offline forged historical revision MUST fail closed (stripped before revision resolution)!
	forgedOut := filepath.Join(t.TempDir(), "offline-forged")
	errOfflineForged := cmdPull([]string{
		"--api", srvURL,
		"--offline", "--http", "--no-seed", "--catalog-only",
		"--trusted-witnesses", pubHex,
		"--rev", forgedRev,
		"--out", forgedOut,
		"org/hist-model",
	})
	if errOfflineForged == nil {
		t.Fatalf("SECURITY: offline pull of forged historical revision must fail closed, got nil")
	}
	if _, statErr := os.Stat(filepath.Join(forgedOut, "config.json")); !os.IsNotExist(statErr) {
		t.Fatalf("SECURITY: forged offline historical revision must not write files")
	}

	// Offline unsigned historical revision MUST fail closed (stripped before revision resolution)!
	unsignedOut := filepath.Join(t.TempDir(), "offline-unsigned")
	errOfflineUnsigned := cmdPull([]string{
		"--api", srvURL,
		"--offline", "--http", "--no-seed", "--catalog-only",
		"--trusted-witnesses", pubHex,
		"--rev", unsignedRev,
		"--out", unsignedOut,
		"org/hist-model",
	})
	if errOfflineUnsigned == nil {
		t.Fatalf("SECURITY: offline pull of unsigned historical revision must fail closed, got nil")
	}
	if _, statErr := os.Stat(filepath.Join(unsignedOut, "config.json")); !os.IsNotExist(statErr) {
		t.Fatalf("SECURITY: unsigned offline historical revision must not write files")
	}

	// Ambiguous prefix test on resolveEntryRevision:
	ambigEntry := snapEntry
	ambigM := makeSignedRevisionManifest(t, priv, "model", "org/hist-model", "", "1111222299990000111122223333444455556666", strings.Repeat("5", 64),
		[]manifest.FileEntry{{Path: "config.json", SizeBytes: int64(len(oldPayload)), SHA256: oldSHA256}},
		nil, time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC))
	ambigEntry.Revisions = append(ambigEntry.Revisions, catalog.ArchivedRevision{Manifest: ambigM, HasTorrentBlob: true, VerifiedWitness: 1})
	if _, err := resolveEntryRevision(&ambigEntry, "11112222"); err != catalog.ErrRevisionAmbiguous {
		t.Fatalf("expected ErrRevisionAmbiguous for shared prefix 11112222, got %v", err)
	}
}

func TestPrintPullDriftNoticeAndCompletionRevisions(t *testing.T) {
	archivedSHA := "1234567890abcdef1234567890abcdef12345678"
	upstreamSHA := "fedcba0987654321fedcba0987654321fedcba09"

	// 1. DriftDestructiveOrUnsafe -> [PROTECTED] banner.
	var buf bytes.Buffer
	printPullDriftNotice(&catalog.Entry{
		UpstreamAhead: true,
		Manifest:      manifest.Manifest{RepoID: "Qwen/Safe-Model", Revision: archivedSHA},
		Drift: &catalog.DriftSummary{
			Class:             catalog.DriftDestructiveOrUnsafe,
			UpstreamCommitSHA: upstreamSHA,
		},
	}, &buf)
	wantProtected := "[PROTECTED] upstream removed weights or added executable code — pulling preserved verified revision " + archivedSHA[:12]
	if strings.TrimSpace(buf.String()) != wantProtected {
		t.Fatalf("got %q, want %q", strings.TrimSpace(buf.String()), wantProtected)
	}

	// 2. DriftWeightsModified -> [NOTICE] banner with revisions hint.
	buf.Reset()
	printPullDriftNotice(&catalog.Entry{
		UpstreamAhead: true,
		Manifest:      manifest.Manifest{RepoID: "Qwen/Safe-Model", Revision: archivedSHA},
		Drift: &catalog.DriftSummary{
			Class:             catalog.DriftWeightsModified,
			UpstreamCommitSHA: upstreamSHA,
		},
	}, &buf)
	wantNotice := fmt.Sprintf("[NOTICE] upstream modified weights at %s — pulling verified revision %s (run 'openface revisions Qwen/Safe-Model' for details)",
		upstreamSHA[:12], archivedSHA[:12])
	if strings.TrimSpace(buf.String()) != wantNotice {
		t.Fatalf("got %q, want %q", strings.TrimSpace(buf.String()), wantNotice)
	}

	// 3. DriftDocsOnly -> silent (no scary warning even when UpstreamAhead=true).
	buf.Reset()
	printPullDriftNotice(&catalog.Entry{
		UpstreamAhead: true,
		Manifest:      manifest.Manifest{RepoID: "Qwen/Safe-Model", Revision: archivedSHA},
		Drift: &catalog.DriftSummary{
			Class:             catalog.DriftDocsOnly,
			UpstreamCommitSHA: upstreamSHA,
		},
	}, &buf)
	if buf.Len() != 0 {
		t.Fatalf("expected DriftDocsOnly to be silent, got %q", buf.String())
	}

	// 4. Shell completions include `revisions` across bash, zsh, fish, powershell.
	for _, sh := range []string{"bash", "zsh", "fish", "powershell"} {
		script, err := generateCompletionScript(sh)
		if err != nil {
			t.Fatalf("generateCompletionScript(%s): %v", sh, err)
		}
		if !strings.Contains(script, "revisions") {
			t.Fatalf("%s completion script missing 'revisions' command", sh)
		}
		if !strings.Contains(script, "offline") {
			t.Fatalf("%s completion script missing '--offline' flag", sh)
		}
	}
}

func TestFilterVerifiedEntryRevisionsCrossRepoShadowingAndNoDuplicateDiff(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	trusted := map[string]bool{pubHex: true}

	curRev := "aaaa000011112222333344445555666677778888"
	curIH2 := strings.Repeat("a", 64)
	validRev := "1111222233334444555566667777888899990000"
	validIH2 := strings.Repeat("1", 64)
	validRev2 := "2222333344445555666677778888999900001111"
	validIH2_2 := strings.Repeat("2", 64)
	// Same 8-char prefix as validRev to test false ErrRevisionAmbiguous & shadowing prevention.
	shadowPrefixRev := "11112222ffffffffffffffffffffffffffffffff"

	filesCur := []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 2048, SHA256: strings.Repeat("a", 64)}}
	filesOld := []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 1024, SHA256: strings.Repeat("1", 64)}}
	filesOld2 := []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 1536, SHA256: strings.Repeat("2", 64)}}
	filesEvil := []manifest.FileEntry{{Path: "evil.safetensors", SizeBytes: 999, SHA256: strings.Repeat("e", 64)}}

	mCur := makeSignedRevisionManifest(t, priv, "model", "Qwen/Target-Model", "fp8", curRev, curIH2, filesCur, nil, time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC))
	mValid := makeSignedRevisionManifest(t, priv, "model", "Qwen/Target-Model", "fp8", validRev, validIH2, filesOld, nil, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	// Valid revision with an appended bogus attestation MUST still verify under enforceWitness=true (no shadowing).
	mValidWithJunkAtt := makeSignedRevisionManifest(t, priv, "model", "Qwen/Target-Model", "fp8", validRev2, validIH2_2, filesOld2, nil, time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	mValidWithJunkAtt.Attestations = append(mValidWithJunkAtt.Attestations, manifest.Attestation{
		WitnessID:    "bogus-injector",
		PublicKeyHex: pubHex,
		SignatureHex: strings.Repeat("0", 128),
		SignedAt:     time.Date(2026, 7, 2, 0, 0, 0, 0, time.UTC),
	})

	// Cross-repo validly witness-signed manifests (different RepoID, different RepoType, different Subset)
	// sharing validRev / shadowPrefixRev to attempt shadowing and prefix collision!
	mCrossRepoID := makeSignedRevisionManifest(t, priv, "model", "evil/Other-Model", "fp8", validRev, strings.Repeat("c", 64), filesEvil, nil, time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC))
	mCrossRepoType := makeSignedRevisionManifest(t, priv, "dataset", "Qwen/Target-Model", "fp8", shadowPrefixRev, strings.Repeat("d", 64), filesEvil, nil, time.Date(2026, 6, 3, 0, 0, 0, 0, time.UTC))
	mCrossSubset := makeSignedRevisionManifest(t, priv, "model", "Qwen/Target-Model", "bf16", shadowPrefixRev, strings.Repeat("e", 64), filesEvil, nil, time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC))

	// Forged unsigned & tampered manifests placed AFTER validRev (and also one with same validIH2 BEFORE validRev to test dedup poisoning!).
	mUnsignedPrePoison := makeSignedRevisionManifest(t, nil, "model", "Qwen/Target-Model", "fp8", validRev, validIH2, filesEvil, nil, time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC))
	mUnsignedShadow := makeSignedRevisionManifest(t, nil, "model", "Qwen/Target-Model", "fp8", validRev, strings.Repeat("9", 64), filesEvil, nil, time.Date(2026, 6, 5, 0, 0, 0, 0, time.UTC))
	mTamperedShadow := makeSignedRevisionManifest(t, priv, "model", "Qwen/Target-Model", "fp8", shadowPrefixRev, strings.Repeat("8", 64), filesEvil, nil, time.Date(2026, 6, 6, 0, 0, 0, 0, time.UTC))
	mTamperedShadow.Files[0].SHA256 = strings.Repeat("f", 64)
	mNoBlob := makeSignedRevisionManifest(t, priv, "model", "Qwen/Target-Model", "fp8", shadowPrefixRev, strings.Repeat("7", 64), filesEvil, nil, time.Date(2026, 6, 7, 0, 0, 0, 0, time.UTC))
	mActiveDup := makeSignedRevisionManifest(t, priv, "model", "Qwen/Target-Model", "fp8", "bbbb000011112222333344445555666677778888", curIH2, filesEvil, nil, time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC))
	mEmptyIH2 := makeSignedRevisionManifest(t, priv, "model", "Qwen/Target-Model", "fp8", shadowPrefixRev, "", filesEvil, nil, time.Date(2026, 6, 9, 0, 0, 0, 0, time.UTC))

	entry := catalog.Entry{
		HasTorrentBlob:  true,
		VerifiedWitness: 1,
		SeederCount:     5,
		Manifest:        mCur,
		RevisionCount:   99,
		Revisions: []catalog.ArchivedRevision{
			{Manifest: mUnsignedPrePoison, HasTorrentBlob: true, VerifiedWitness: 99},
			{
				Manifest:        mValid,
				HasTorrentBlob:  true,
				VerifiedWitness: 77, // inflated; must be recomputed to 1
				SeederCount:     3,
				ArchivedAt:      time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
				DriftClass:      catalog.DriftWeightsModified,
				Diff:            &catalog.RevisionDiff{ModifiedFiles: 1, Summary: "1 weight file(s) modified (model.safetensors)"},
			},
			{Manifest: mValid, HasTorrentBlob: true, VerifiedWitness: 1}, // duplicate valid InfoHashV2
			{
				Manifest:        mValidWithJunkAtt,
				HasTorrentBlob:  true,
				VerifiedWitness: 55, // inflated; must be recomputed to 1
				SeederCount:     4,
				ArchivedAt:      time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
				DriftClass:      catalog.DriftConfigFix,
				Diff:            &catalog.RevisionDiff{ModifiedFiles: 1, Summary: "Config updated (config.json)"},
			},
			{Manifest: mCrossRepoID, HasTorrentBlob: true, VerifiedWitness: 1},
			{Manifest: mCrossRepoType, HasTorrentBlob: true, VerifiedWitness: 1},
			{Manifest: mCrossSubset, HasTorrentBlob: true, VerifiedWitness: 1},
			{Manifest: mUnsignedShadow, HasTorrentBlob: true, VerifiedWitness: 0},
			{Manifest: mTamperedShadow, HasTorrentBlob: true, VerifiedWitness: 1},
			{Manifest: mNoBlob, HasTorrentBlob: false, VerifiedWitness: 1},
			{Manifest: mActiveDup, HasTorrentBlob: true, VerifiedWitness: 1},
			{Manifest: mEmptyIH2, HasTorrentBlob: true, VerifiedWitness: 1},
		},
	}

	// 1. filterVerifiedEntryRevisions strips every cross-repo, forged, unsigned, no-blob, empty/dup/active-ih2 revision,
	//    preserves valid revisions (including valid + extra bogus attestation), and recomputes VerifiedWitness.
	filtered := filterVerifiedEntryRevisions(&entry, trusted, true)
	if len(filtered) != 2 {
		t.Fatalf("expected exactly 2 verified revisions, got %d: %+v", len(filtered), filtered)
	}
	if filtered[0].Manifest.Revision != validRev || filtered[0].VerifiedWitness != 1 {
		t.Fatalf("expected first verified revision=%s with recomputed witness=1, got rev=%s vw=%d",
			validRev, filtered[0].Manifest.Revision, filtered[0].VerifiedWitness)
	}
	if filtered[1].Manifest.Revision != validRev2 || filtered[1].VerifiedWitness != 1 {
		t.Fatalf("expected second verified revision=%s (despite extra bogus attestation) with witness=1, got rev=%s vw=%d",
			validRev2, filtered[1].Manifest.Revision, filtered[1].VerifiedWitness)
	}

	// 2. resolveVerifiedEntryRevision resolves validRev by exact SHA AND 8-char prefix WITHOUT shadowing or false ErrRevisionAmbiguous!
	for _, want := range []string{validRev, validRev[:8], validIH2} {
		resolved, rerr := resolveVerifiedEntryRevision(&entry, want, trusted, true)
		if rerr != nil {
			t.Fatalf("resolveVerifiedEntryRevision(%q) failed: %v", want, rerr)
		}
		if resolved.Manifest.RepoID != "Qwen/Target-Model" || resolved.Manifest.Subset != "fp8" || resolved.Manifest.Revision != validRev {
			t.Fatalf("resolved unexpected manifest for %q: %+v", want, resolved.Manifest)
		}
		if len(resolved.Manifest.Files) != 1 || resolved.Manifest.Files[0].Path != "model.safetensors" {
			t.Fatalf("SECURITY: forged/cross-repo revision shadowed valid revision for %q: %+v", want, resolved.Manifest.Files)
		}
		if resolved.RevisionCount != 3 || len(resolved.Revisions) != 2 {
			t.Fatalf("expected scrubbed RevisionCount=3 and 2 archived revisions, got count=%d len=%d",
				resolved.RevisionCount, len(resolved.Revisions))
		}
	}
	// Cross-repo/forged-only revision SHA must return ErrRevisionNotFound.
	if _, rerr := resolveVerifiedEntryRevision(&entry, shadowPrefixRev, trusted, true); !errors.Is(rerr, catalog.ErrRevisionNotFound) {
		t.Fatalf("SECURITY: expected ErrRevisionNotFound for cross-repo/forged-only revision, got %v", rerr)
	}

	// 3. [LOW-4] buildRevisionsResponseFromEntry MUST NOT copy last.Diff / last.DriftClass onto cur (out[0]),
	//    so renderRevisionsOutput never prints the identical transition diff twice!
	res := buildRevisionsResponseFromEntry(&entry, trusted, true)
	if len(res.Revisions) != 3 || res.RevisionCount != 3 {
		t.Fatalf("expected 3 revisions (current + 2 verified archived), got count=%d len=%d", res.RevisionCount, len(res.Revisions))
	}
	if !res.Revisions[0].Current || res.Revisions[0].Diff != nil || res.Revisions[0].DriftClass != "" {
		t.Fatalf("LOW-4: current row must not duplicate newest archived diff/drift_class; got diff=%+v drift=%q",
			res.Revisions[0].Diff, res.Revisions[0].DriftClass)
	}
	if res.Revisions[1].Revision != validRev2 || res.Revisions[1].Diff == nil || res.Revisions[1].Diff.Summary != "Config updated (config.json)" {
		t.Fatalf("expected newest archived row to retain its diff, got %+v", res.Revisions[1])
	}
	var rendered bytes.Buffer
	renderRevisionsOutput(&rendered, res)
	if cnt := strings.Count(rendered.String(), "Config updated (config.json)"); cnt != 1 {
		t.Fatalf("LOW-4: expected diff summary to print exactly once, printed %d times:\n%s", cnt, rendered.String())
	}
	if strings.Contains(rendered.String(), "evil/Other-Model") || strings.Contains(rendered.String(), shadowPrefixRev[:12]) {
		t.Fatalf("SECURITY: cross-repo or forged revision leaked into rendered output:\n%s", rendered.String())
	}
}

func TestCmdPullRevision404FailsClosedNeverContactsHF(t *testing.T) {
	t.Setenv("OPENFACE_TRUSTED_WITNESSES", "")
	t.Setenv("OPENFACE_PROXY", "")
	t.Setenv("OPENFACE_CATALOG_PROXY", "")
	t.Setenv("OPENFACE_WEBSEED_PROXY", "")

	var hfProxyHits atomic.Int32
	hfProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hfProxyHits.Add(1)
		http.Error(w, "Hugging Face must not be contacted", http.StatusForbidden)
	}))
	defer hfProxy.Close()

	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	activeRev := "aaaa111122223333444455556666777788889999"
	missingSHA := "deadbeef00001111222233334444555566667777"
	missingIH2 := strings.Repeat("e", 64)

	activeManifest := makeSignedRevisionManifest(t, priv, "model", "org/legacy-gateway-repo", "", activeRev, strings.Repeat("a", 64),
		[]manifest.FileEntry{{Path: "config.json", SizeBytes: 12, SHA256: strings.Repeat("1", 64)}},
		nil, time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	legacyEntry := catalog.Entry{HasTorrentBlob: true, VerifiedWitness: 1, Manifest: activeManifest}

	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/repos/model/org/indexed-repo/revisions/" + missingSHA,
			"/api/v1/repos/model/org/indexed-repo/revisions/" + missingIH2:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"revision not found in OpenFace catalog"}`))
		case "/api/v1/repos/model/org/legacy-gateway-repo/revisions/" + missingSHA:
			// Simulate older gateway without /revisions/{rev} route (generic 404 without "revision").
			http.NotFound(w, r)
		case "/api/v1/repos/model/org/legacy-gateway-repo":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(legacyEntry)
		default:
			// Unindexed repo returns generic 404 without "revision".
			http.NotFound(w, r)
		}
	}))
	defer gw.Close()

	cases := []struct {
		name        string
		repo        string
		rev         string
		catalogOnly bool
	}{
		{
			name:        "indexed_missing_sha_without_catalog_only",
			repo:        "org/indexed-repo",
			rev:         missingSHA,
			catalogOnly: false,
		},
		{
			name:        "indexed_missing_sha_with_catalog_only",
			repo:        "org/indexed-repo",
			rev:         missingSHA,
			catalogOnly: true,
		},
		{
			name:        "indexed_missing_ih2_without_catalog_only",
			repo:        "org/indexed-repo",
			rev:         missingIH2,
			catalogOnly: false,
		},
		{
			name:        "unindexed_ih2_without_catalog_only",
			repo:        "org/unindexed-repo",
			rev:         missingIH2,
			catalogOnly: false,
		},
		{
			name:        "legacy_gateway_indexed_missing_sha_without_catalog_only",
			repo:        "org/legacy-gateway-repo",
			rev:         missingSHA,
			catalogOnly: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			beforeHits := hfProxyHits.Load()
			args := []string{
				"--api", gw.URL,
				"--http", "--no-dht", "--no-seed",
				"--webseed-proxy", hfProxy.URL,
				"--trusted-witnesses", pubHex,
				"--rev", tc.rev,
				"--out", filepath.Join(t.TempDir(), "out"),
			}
			if tc.catalogOnly {
				args = append(args, "--catalog-only")
			}
			args = append(args, tc.repo)

			pullErr := cmdPull(args)
			if pullErr == nil {
				t.Fatalf("HIGH-1: expected fail-closed error for %s@%s, got nil", tc.repo, tc.rev)
			}
			if !strings.Contains(pullErr.Error(), "not found in OpenFace catalog") {
				t.Fatalf("HIGH-1: expected 'not found in OpenFace catalog' error, got: %v", pullErr)
			}
			if tc.catalogOnly {
				var exitErr *exitCodeError
				if !errors.As(pullErr, &exitErr) || exitErr.code != exitCodeCatalogNotFound {
					t.Fatalf("expected exitCodeCatalogNotFound (%d) with --catalog-only, got %v", exitCodeCatalogNotFound, pullErr)
				}
			}
			if gotHits := hfProxyHits.Load() - beforeHits; gotHits != 0 {
				t.Fatalf("HIGH-1: cmdPull contacted Hugging Face proxy %d time(s) on revision 404!", gotHits)
			}
		})
	}
}

func TestRenderRevisionsOutputStripsANSIAndC1Controls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := revisionsResponse{
			RepoType:        "model",
			RepoID:          "Qwen/\x1b[31mEvil-Model\x1b[0m",
			Subset:          "\x1b]0;pwn\x07fp8",
			CurrentRevision: "\x1b[32m222222222222\x1b[0m",
			RevisionCount:   2,
			Revisions: []catalog.RevisionSummary{
				{
					Revision:        "\x1b[32m2222222222222222222222222222222222222222\x1b[0m",
					InfoHashV2:      strings.Repeat("2", 64),
					TotalSizeBytes:  1024,
					ArchivedAt:      time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC),
					VerifiedWitness: 1,
					SeederCount:     2,
					Current:         true,
				},
				{
					Revision:        "\x1b]0;pwn\x071111111111111111111111111111111111111111",
					InfoHashV2:      strings.Repeat("1", 64),
					TotalSizeBytes:  512,
					ArchivedAt:      time.Date(2026, 7, 10, 0, 0, 0, 0, time.UTC),
					VerifiedWitness: 1,
					SeederCount:     1,
					DriftClass:      "\x1b[31mweights_modified\x1b[0m",
					Diff:            &catalog.RevisionDiff{Summary: "Updated\x1b[31m weights\x1b[0m\r\n\x7f\u0085(clean.safetensors)"},
					Current:         false,
				},
			},
			Drift: &catalog.DriftSummary{
				Class:             "\u009b31mdestructive_or_unsafe\u009b0m",
				UpstreamCommitSHA: "\x1b[33mdeadbeef1234\x1b[0m",
				CommitTitle:       "\x1b[31mInjected\x1b[0m \x1b]0;pwn\x07title\x1b]2;evil\x1b\\",
				CommitDate:        "2026-08-11\x1b[31m\x07",
				Summary:           "\u009d0;pwn\u009cUnsafe runner added\x1b[31m!",
				NewUnsafeFiles:    []string{"\x1b[31mrunner.py\x1b[0m"},
				SampleChanged:     []string{"\x1b]0;pwn\x07model.safetensors"},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	var outBuf, errBuf bytes.Buffer
	if err := cmdRevisionsWithWriters(context.Background(), []string{
		"--api", srv.URL,
		"Qwen/Evil-Model",
	}, &outBuf, &errBuf); err != nil {
		t.Fatalf("cmdRevisionsWithWriters failed: %v", err)
	}
	out := outBuf.String()
	for _, forbidden := range []string{"\x1b", "\x07", "\x7f", "[31m", "[32m", "[33m", "pwn", "evil"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("LOW-1: terminal output retained escape/control payload %q:\n%q", forbidden, out)
		}
	}
	for _, r := range out {
		if (r < 0x20 && r != '\n') || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			t.Fatalf("LOW-1: terminal output contains raw control rune %U in:\n%q", r, out)
		}
	}
	for _, want := range []string{
		"Revisions for Qwen/Evil-Model (model, subset=fp8)",
		"PROTECTED — Upstream Drift [destructive_or_unsafe] upstream deadbeef1234 (2026-08-11)",
		"Injected title",
		"Unsafe runner added!",
		"runner.py",
		"model.safetensors",
		"Updated weights(clean.safetensors)",
		"openface pull Qwen/Evil-Model --subset fp8 --rev 111111111111",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected sanitized output to preserve %q; got:\n%s", want, out)
		}
	}
}
