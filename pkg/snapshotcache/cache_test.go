package snapshotcache

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
	"github.com/openface-ai/openface/pkg/syndicate"
)

func makeSignedEntry(t *testing.T, priv ed25519.PrivateKey, repoID, filePath, sha string, size int64) catalog.Entry {
	t.Helper()
	ih2 := strings.Repeat("a", 64)
	if repoID != "Qwen/Qwen3-0.6B-FP8" {
		sum := sha256.Sum256([]byte(repoID))
		ih2 = hex.EncodeToString(sum[:])
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       "model",
		Revision:       strings.Repeat("b", 40),
		TotalSizeBytes: size,
		PieceLength:    1 << 20,
		InfoHashV1:     ih2[:40],
		InfoHashV2:     ih2,
		Files: []manifest.FileEntry{
			{Path: filePath, SizeBytes: size, SHA256: sha},
		},
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	if priv != nil {
		if err := m.Sign("test-witness", priv); err != nil {
			t.Fatalf("sign: %v", err)
		}
	}
	return catalog.Entry{
		Manifest:       m,
		HasTorrentBlob: true,
	}
}

func TestLoadGzipETagAndWitnessVerification(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, evilPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	goodSHA := strings.Repeat("1", 64)
	evilSHA := strings.Repeat("9", 64)
	goodEntry := makeSignedEntry(t, priv, "Qwen/Qwen3-0.6B-FP8", "model.safetensors", goodSHA, 2_500_000)
	evilEntry := makeSignedEntry(t, evilPriv, "evil/Backdoor", "model.safetensors", evilSHA, 2_500_000)

	line1, _ := json.Marshal(goodEntry)
	line2, _ := json.Marshal(evilEntry)
	payload := append(append(line1, '\n'), append(line2, '\n')...)

	var hits atomic.Int32
	var serverDown atomic.Bool
	etag := `"test-etag-v1"`
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/snapshot/catalog.jsonl" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_, _ = gz.Write(payload)
		_ = gz.Close()
	})
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if serverDown.Load() {
				return nil, context.DeadlineExceeded
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec.Result(), nil
		}),
	}
	baseURL := "http://snapshot-test.local"

	cacheDir := t.TempDir()
	trustedCSV := hex.EncodeToString(pub)

	// 1. Fresh download (gzipped), rejecting untrusted evilEntry while keeping goodEntry.
	entries, info, err := Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		MaxAge:              time.Hour,
		TrustedWitnessesCSV: trustedCSV,
		Client:              client,
	})
	if err != nil {
		t.Fatalf("Load #1 failed: %v", err)
	}
	if info.FromCache || info.VerifiedEntries != 1 || info.RejectedEntries != 1 || len(entries) != 1 {
		t.Fatalf("unexpected load #1 stats: entries=%d info=%+v", len(entries), info)
	}
	idx := BuildFileIndex(entries)
	if refs := idx.BySHA256[goodSHA]; len(refs) != 1 || refs[0].Entry.Manifest.RepoID != "Qwen/Qwen3-0.6B-FP8" {
		t.Fatalf("expected goodSHA indexed, got %+v", refs)
	}
	if refs := idx.BySHA256[evilSHA]; len(refs) != 0 {
		t.Fatalf("untrusted entry must not be indexed, got %+v", refs)
	}

	// 2. Second load within MaxAge must hit local cache with zero HTTP traffic.
	_, info2, err := Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		MaxAge:              time.Hour,
		TrustedWitnessesCSV: trustedCSV,
		Client:              client,
	})
	if err != nil {
		t.Fatalf("Load #2 failed: %v", err)
	}
	if !info2.FromCache || hits.Load() != 1 {
		t.Fatalf("expected cache hit with 1 total HTTP hit, got info=%+v hits=%d", info2, hits.Load())
	}

	// 3. Expired MaxAge must send If-None-Match and get 304 Not Modified.
	_, info3, err := Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		MaxAge:              time.Nanosecond,
		TrustedWitnessesCSV: trustedCSV,
		Client:              client,
	})
	if err != nil {
		t.Fatalf("Load #3 failed: %v", err)
	}
	if !info3.NotModified || hits.Load() != 2 {
		t.Fatalf("expected 304 Not Modified, got info=%+v hits=%d", info3, hits.Load())
	}

	// 4. Server down -> graceful stale cache fallback.
	serverDown.Store(true)
	entries4, info4, err := Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		ForceRefresh:        true,
		TrustedWitnessesCSV: trustedCSV,
		Client:              client,
	})
	if err != nil {
		t.Fatalf("Load #4 stale fallback failed: %v", err)
	}
	if !info4.StaleFallback || len(entries4) != 1 {
		t.Fatalf("expected stale fallback with 1 entry, got entries=%d info=%+v", len(entries4), info4)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestParseAndVerifyRejectsSmallOrderWitness(t *testing.T) {
	// Replay GHSA-fcjf-85w2-g7qf Issue 1 small-order identity key inside a snapshot.
	canon := make([]byte, 32)
	canon[0] = 1
	sig := make([]byte, 64)
	sig[0] = 1

	e := makeSignedEntry(t, nil, "Qwen/Qwen3-0.6B-FP8", "model.safetensors", strings.Repeat("2", 64), 1024)
	e.Manifest.Attestations = []manifest.Attestation{{
		WitnessID:    "fake-witness",
		PublicKeyHex: hex.EncodeToString(canon),
		SignatureHex: hex.EncodeToString(sig),
		SignedAt:     time.Now().UTC(),
	}}
	line, _ := json.Marshal(e)

	entries, stats, err := ParseAndVerify(line, nil, false)
	if err != nil {
		t.Fatalf("ParseAndVerify error: %v", err)
	}
	if len(entries) != 0 || stats.Rejected != 1 {
		t.Fatalf("small-order witness must be rejected even when enforceWitness=false; got entries=%d stats=%+v", len(entries), stats)
	}
}

func TestParallelParseAndVerifyPreservesExactOrderAndStats(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, roguePriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]bool{hex.EncodeToString(pub): true}

	var buf bytes.Buffer
	var wantOrder []string
	wantTotal := 0
	wantVerified := 0
	wantRejected := 0

	for i := 0; i < 40; i++ {
		switch i % 5 {
		case 0, 1, 2:
			repo := fmt.Sprintf("org/model-%03d", i)
			sha := fmt.Sprintf("%064x", i+1)
			e := makeSignedEntry(t, priv, repo, "weights.safetensors", sha, int64(4096+i))
			b, _ := json.Marshal(e)
			buf.Write(b)
			buf.WriteByte('\n')
			wantOrder = append(wantOrder, repo)
			wantTotal++
			wantVerified++
		case 3:
			// Untrusted witness signature: counted in Total and Rejected.
			repo := fmt.Sprintf("rogue/model-%03d", i)
			e := makeSignedEntry(t, roguePriv, repo, "weights.safetensors", strings.Repeat("8", 64), 4096)
			b, _ := json.Marshal(e)
			buf.Write(b)
			buf.WriteByte('\n')
			wantTotal++
			wantRejected++
		case 4:
			// Invalid JSON line: counted in Rejected only (NOT Total).
			buf.WriteString("{corrupt-json\n")
			wantRejected++
		}
	}

	entries, stats, err := ParseAndVerify(buf.Bytes(), trusted, true)
	if err != nil {
		t.Fatalf("ParseAndVerify failed: %v", err)
	}
	if stats.Total != wantTotal || stats.Verified != wantVerified || stats.Rejected != wantRejected {
		t.Fatalf("ParseStats mismatch: got=%+v want={Total:%d Verified:%d Rejected:%d}", stats, wantTotal, wantVerified, wantRejected)
	}
	if len(entries) != len(wantOrder) {
		t.Fatalf("entry count mismatch: got=%d want=%d", len(entries), len(wantOrder))
	}
	for i, wantRepo := range wantOrder {
		if entries[i].Manifest.RepoID != wantRepo {
			t.Fatalf("order mismatch at index %d: got=%q want=%q", i, entries[i].Manifest.RepoID, wantRepo)
		}
	}
}

func TestVerifiedIndexCacheWarmHitTamperRejectionAndKeysetInvalidation(t *testing.T) {
	pubA, privA, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubB, privB, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	entryA1 := makeSignedEntry(t, privA, "org/alpha-1", "a1.safetensors", strings.Repeat("1", 64), 10000)
	entryA2 := makeSignedEntry(t, privA, "org/alpha-2", "a2.safetensors", strings.Repeat("2", 64), 20000)
	entryB1 := makeSignedEntry(t, privB, "org/beta-1", "b1.safetensors", strings.Repeat("3", 64), 30000)

	l1, _ := json.Marshal(entryA1)
	l2, _ := json.Marshal(entryA2)
	l3, _ := json.Marshal(entryB1)
	payload := append(append(append(l1, '\n'), append(l2, '\n')...), append(l3, '\n')...)

	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("ETag", `"v1"`)
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.Write(payload)
			return rec.Result(), nil
		}),
	}

	cacheDir := t.TempDir()
	baseURL := "http://verified-cache.local"
	keyA := hex.EncodeToString(pubA)
	keyB := hex.EncodeToString(pubB)

	// 1. Cold load populates catalog-snapshot.jsonl and 0600 catalog.verified.gob.
	coldEntries, coldInfo, err := Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		MaxAge:              time.Hour,
		TrustedWitnessesCSV: keyA,
		Client:              client,
	})
	if err != nil {
		t.Fatalf("cold Load failed: %v", err)
	}
	if len(coldEntries) != 2 || coldInfo.VerifiedEntries != 2 || coldInfo.RejectedEntries != 1 {
		t.Fatalf("unexpected cold result: len=%d info=%+v", len(coldEntries), coldInfo)
	}

	verifiedPath := filepath.Join(cacheDir, verifiedCacheFileName)
	fi, err := os.Stat(verifiedPath)
	if err != nil {
		t.Fatalf("expected verified cache file at %s: %v", verifiedPath, err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected verified cache mode 0600, got %o", fi.Mode().Perm())
	}

	// 2. Verify warm cache hit directly returns identical entries and stats.
	snapPath := filepath.Join(cacheDir, "catalog-snapshot.jsonl")
	rawSnap, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	trustedA := map[string]bool{keyA: true}
	cachedEntries, cachedStats, hit := loadVerifiedIndexCache(verifiedPath, rawSnap, trustedA, true)
	if !hit {
		t.Fatal("expected warm loadVerifiedIndexCache hit")
	}
	if cachedStats.Total != 3 || cachedStats.Verified != 2 || cachedStats.Rejected != 1 {
		t.Fatalf("unexpected cached stats: %+v", cachedStats)
	}
	coldJSON, _ := json.Marshal(coldEntries)
	cachedJSON, _ := json.Marshal(cachedEntries)
	if !bytes.Equal(coldJSON, cachedJSON) {
		t.Fatalf("warm cache entries differ from cold ParseAndVerify:\n got=%s\nwant=%s", cachedJSON, coldJSON)
	}

	warmEntries, warmInfo, err := Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		MaxAge:              time.Hour,
		OfflineOnly:         true,
		TrustedWitnessesCSV: keyA,
	})
	if err != nil {
		t.Fatalf("warm offline Load failed: %v", err)
	}
	warmJSON, _ := json.Marshal(warmEntries)
	if !warmInfo.FromCache || !bytes.Equal(coldJSON, warmJSON) {
		t.Fatalf("warm Load mismatch: info=%+v", warmInfo)
	}

	// 3. Keyset change (keyA -> keyB) MUST fail closed on binding hash, re-verify, and return ONLY entryB1!
	if _, _, hit := loadVerifiedIndexCache(verifiedPath, rawSnap, map[string]bool{keyB: true}, true); hit {
		t.Fatal("SECURITY: verified cache hit despite trusted keyset change!")
	}
	entriesB, infoB, err := Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		MaxAge:              time.Hour,
		OfflineOnly:         true,
		TrustedWitnessesCSV: keyB,
	})
	if err != nil {
		t.Fatalf("offline Load with keyB failed: %v", err)
	}
	if len(entriesB) != 1 || entriesB[0].Manifest.RepoID != "org/beta-1" || infoB.RejectedEntries != 2 {
		t.Fatalf("expected only org/beta-1 under keyB, got len=%d info=%+v entries=%+v", len(entriesB), infoB, entriesB)
	}

	// 4. Restore cache for keyA, then flip 1 byte in catalog-snapshot.jsonl inside entryA1's RepoID!
	//    Warm cache MUST miss and full re-verification MUST reject the tampered entryA1!
	_, _, err = Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		MaxAge:              time.Hour,
		OfflineOnly:         true,
		TrustedWitnessesCSV: keyA,
	})
	if err != nil {
		t.Fatalf("re-warm keyA failed: %v", err)
	}
	tampered := bytes.Replace(rawSnap, []byte("org/alpha-1"), []byte("org/alpha-9"), 1)
	if bytes.Equal(tampered, rawSnap) {
		t.Fatal("failed to construct 1-byte tampered snapshot")
	}
	if err := os.WriteFile(snapPath, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, hit := loadVerifiedIndexCache(verifiedPath, tampered, trustedA, true); hit {
		t.Fatal("SECURITY: verified cache hit despite 1-byte tamper in catalog-snapshot.jsonl!")
	}
	afterTamper, tamperInfo, err := Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		MaxAge:              time.Hour,
		OfflineOnly:         true,
		TrustedWitnessesCSV: keyA,
	})
	if err != nil {
		t.Fatalf("Load after 1-byte tamper failed: %v", err)
	}
	if len(afterTamper) != 1 || afterTamper[0].Manifest.RepoID != "org/alpha-2" || tamperInfo.RejectedEntries != 2 {
		t.Fatalf("SECURITY: tampered entry was not rejected! len=%d info=%+v entries=%+v", len(afterTamper), tamperInfo, afterTamper)
	}

	// 5. Corrupt 1 byte inside catalog.verified.gob itself -> must fail closed and fall back cleanly!
	gobRaw, err := os.ReadFile(verifiedPath)
	if err != nil {
		t.Fatal(err)
	}
	gobRaw[len(gobRaw)-1] ^= 0xff
	if err := os.WriteFile(verifiedPath, gobRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, hit := loadVerifiedIndexCache(verifiedPath, tampered, trustedA, true); hit {
		t.Fatal("SECURITY: corrupted catalog.verified.gob must never hit cache")
	}
	recovered, _, err := Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		MaxAge:              time.Hour,
		OfflineOnly:         true,
		TrustedWitnessesCSV: keyA,
	})
	if err != nil || len(recovered) != 1 || recovered[0].Manifest.RepoID != "org/alpha-2" {
		t.Fatalf("expected clean fallback after corrupt verified cache, got err=%v len=%d", err, len(recovered))
	}
}

func TestTamperedVerifiedGobWithValidBindingHashStillRejectedByEd25519(t *testing.T) {
	pubA, privA, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, evilPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyA := hex.EncodeToString(pubA)
	trustedA := map[string]bool{keyA: true}

	validEntry := makeSignedEntry(t, privA, "org/legit-model", "weights.safetensors", strings.Repeat("1", 64), 4096)
	forgedEntry := makeSignedEntry(t, evilPriv, "evil/injected-model", "backdoor.safetensors", strings.Repeat("9", 64), 4096)

	rawSnap, _ := json.Marshal(validEntry)
	rawSnap = append(rawSnap, '\n')

	cacheDir := t.TempDir()
	baseURL := "http://zero-trust-gob.local"
	snapPath := filepath.Join(cacheDir, "catalog-snapshot.jsonl")
	metaPath := filepath.Join(cacheDir, "catalog-snapshot.meta.json")
	verifiedPath := filepath.Join(cacheDir, verifiedCacheFileName)

	if err := os.WriteFile(snapPath, rawSnap, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeMetaAtomic(metaPath, Meta{
		ETag:      `"etag-1"`,
		FetchedAt: time.Now().UTC(),
		SourceURL: baseURL,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Tamper catalog.verified.gob to inject forgedEntry alongside validEntry WITH matching valid
	//    binding hash + payload SHA-256 -> loadVerifiedIndexCache rejects the tampered sidecar (ok=false),
	//    and Load() self-heals by re-parsing intact catalog-snapshot.jsonl (never returning forgedEntry)!
	if err := saveVerifiedIndexCache(verifiedPath, rawSnap, trustedA, true,
		[]catalog.Entry{validEntry, forgedEntry},
		ParseStats{Total: 2, Verified: 2, Rejected: 0},
	); err != nil {
		t.Fatal(err)
	}
	if _, _, hit := loadVerifiedIndexCache(verifiedPath, rawSnap, trustedA, true); hit {
		t.Fatal("SECURITY: tampered catalog.verified.gob containing forged entry must return ok=false so sidecar self-heals")
	}
	entries, info, err := Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		MaxAge:              time.Hour,
		OfflineOnly:         true,
		TrustedWitnessesCSV: keyA,
	})
	if err != nil {
		t.Fatalf("Load with mixed valid+forged gob failed: %v", err)
	}
	if len(entries) != 1 || entries[0].Manifest.RepoID != "org/legit-model" {
		t.Fatalf("SECURITY: tampered catalog.verified.gob injected forged entry! got=%+v", entries)
	}
	if info.VerifiedEntries != 1 || info.RejectedEntries != 0 {
		t.Fatalf("expected clean self-healed VerifiedEntries=1 RejectedEntries=0 from rawSnap, got %+v", info)
	}

	// 2. When catalog-snapshot.jsonl ITSELF contains only forgedEntry (and gob is also tampered with
	//    valid binding hash & fake Stats{Verified:1, Rejected:0}) -> Load() MUST FAIL CLOSED across ALL paths!
	forgedSnap, _ := json.Marshal(forgedEntry)
	forgedSnap = append(forgedSnap, '\n')
	if err := os.WriteFile(snapPath, forgedSnap, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := saveVerifiedIndexCache(verifiedPath, forgedSnap, trustedA, true,
		[]catalog.Entry{forgedEntry},
		ParseStats{Total: 1, Verified: 1, Rejected: 0},
	); err != nil {
		t.Fatal(err)
	}

	// 2a. Offline cached path
	if _, _, err := Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		MaxAge:              time.Hour,
		OfflineOnly:         true,
		TrustedWitnessesCSV: keyA,
	}); err == nil {
		t.Fatal("SECURITY: OfflineOnly Load must fail when all cached entries fail Ed25519")
	}

	// 2b. HTTP 304 Not Modified path
	client304 := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("ETag", `"etag-1"`)
			rec.WriteHeader(http.StatusNotModified)
			return rec.Result(), nil
		}),
	}
	if _, _, err := Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		MaxAge:              time.Nanosecond,
		TrustedWitnessesCSV: keyA,
		Client:              client304,
	}); err == nil {
		t.Fatal("SECURITY: 304 Not Modified Load must fail when verified==0 && rejected>0")
	}

	// 2c. Network-error stale fallback path
	clientNetErr := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}),
	}
	if _, _, err := Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		ForceRefresh:        true,
		TrustedWitnessesCSV: keyA,
		Client:              clientNetErr,
	}); err == nil {
		t.Fatal("SECURITY: stale fallback on network error must fail when verified==0 && rejected>0")
	}

	// 2d. Non-200 HTTP stale fallback path
	client500 := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusInternalServerError)
			return rec.Result(), nil
		}),
	}
	if _, _, err := Load(context.Background(), Options{
		APIURL:              baseURL,
		CacheDir:            cacheDir,
		ForceRefresh:        true,
		TrustedWitnessesCSV: keyA,
		Client:              client500,
	}); err == nil {
		t.Fatal("SECURITY: stale fallback on HTTP 500 must fail when verified==0 && rejected>0")
	}

	// 3. On Unix, permissive mode (0644) or symlink on catalog.verified.gob must miss cache cleanly.
	if runtime.GOOS != "windows" {
		if err := saveVerifiedIndexCache(verifiedPath, rawSnap, trustedA, true,
			[]catalog.Entry{validEntry},
			ParseStats{Total: 1, Verified: 1, Rejected: 0},
		); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(verifiedPath, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, hit := loadVerifiedIndexCache(verifiedPath, rawSnap, trustedA, true); hit {
			t.Fatal("SECURITY: permissive 0644 catalog.verified.gob must be rejected")
		}
		symPath := filepath.Join(cacheDir, "sym.gob")
		if err := os.Symlink(verifiedPath, symPath); err != nil {
			t.Fatal(err)
		}
		if _, _, hit := loadVerifiedIndexCache(symPath, rawSnap, trustedA, true); hit {
			t.Fatal("SECURITY: symlink catalog.verified.gob must be rejected via O_NOFOLLOW")
		}
	}
}

func TestLoadPreservesDHTSeqAcrossHTTP304And200(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	entry := makeSignedEntry(t, priv, "Qwen/Qwen3-0.6B-FP8", "model.safetensors", strings.Repeat("4", 64), 1024)
	line, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	rawSnap := append(line, '\n')

	cacheDir := t.TempDir()
	snapPath := filepath.Join(cacheDir, "catalog-snapshot.jsonl")
	metaPath := filepath.Join(cacheDir, "catalog-snapshot.meta.json")
	if err := os.WriteFile(snapPath, rawSnap, 0o600); err != nil {
		t.Fatal(err)
	}
	// Seed meta as if `openface sync --dht` recorded monotonic dht_seq=42 alongside an ETag.
	initMeta := Meta{
		ETag:      `"etag-v1"`,
		FetchedAt: time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Second),
		SourceURL: "https://catalog.test",
		DHTSeq:    42,
	}
	if err := writeMetaAtomic(metaPath, initMeta); err != nil {
		t.Fatal(err)
	}

	readMeta := func() Meta {
		t.Helper()
		b, err := os.ReadFile(metaPath)
		if err != nil {
			t.Fatalf("read meta: %v", err)
		}
		var m Meta
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("unmarshal meta: %v", err)
		}
		return m
	}

	// 1. HTTP 304 Not Modified refresh MUST preserve dht_seq=42.
	client304 := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("If-None-Match") != `"etag-v1"` {
				t.Errorf("expected If-None-Match header on 304 request, got %q", req.Header.Get("If-None-Match"))
			}
			rec := httptest.NewRecorder()
			rec.Header().Set("ETag", `"etag-v1"`)
			rec.WriteHeader(http.StatusNotModified)
			return rec.Result(), nil
		}),
	}
	_, info304, err := Load(context.Background(), Options{
		APIURL:              "https://catalog.test",
		CacheDir:            cacheDir,
		MaxAge:              time.Minute,
		TrustedWitnessesCSV: pubHex,
		Client:              client304,
	})
	if err != nil || !info304.NotModified {
		t.Fatalf("expected 304 NotModified load, got info=%+v err=%v", info304, err)
	}
	if got := readMeta(); got.DHTSeq != 42 {
		t.Fatalf("HTTP 304 wiped dht_seq: got %d, want 42", got.DHTSeq)
	}

	// 2. HTTP 200 OK force refresh MUST ALSO preserve dht_seq=42 (and even a concurrent bump to 77 on disk!).
	client200 := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			// Simulate concurrent `openface sync --dht` raising dht_seq on disk while HTTP 200 is in flight.
			bumped := initMeta
			bumped.DHTSeq = 77
			rawBumped, _ := json.MarshalIndent(bumped, "", "  ")
			_ = os.WriteFile(metaPath, rawBumped, 0o600)

			rec := httptest.NewRecorder()
			rec.Header().Set("ETag", `"etag-v2"`)
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.Write(rawSnap)
			return rec.Result(), nil
		}),
	}
	_, info200, err := Load(context.Background(), Options{
		APIURL:              "https://catalog.test",
		CacheDir:            cacheDir,
		ForceRefresh:        true,
		TrustedWitnessesCSV: pubHex,
		Client:              client200,
	})
	if err != nil || info200.FromCache {
		t.Fatalf("expected live 200 load, got info=%+v err=%v", info200, err)
	}
	got200 := readMeta()
	if got200.DHTSeq != 77 {
		t.Fatalf("HTTP 200 failed to preserve max(existing, new) dht_seq: got %d, want 77", got200.DHTSeq)
	}
	if got200.ETag != `"etag-v2"` {
		t.Fatalf("expected updated ETag %q, got %q", `"etag-v2"`, got200.ETag)
	}
}

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestLoadFailoverTier2DNSTXT(t *testing.T) {
	mirror.ClearDNSMirrorCache()
	t.Cleanup(mirror.ClearDNSMirrorCache)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	entry := makeSignedEntry(t, priv, "org/dns-rescued-model", "weights.safetensors", strings.Repeat("5", 64), 4096)
	line, _ := json.Marshal(entry)
	payload := append(line, '\n')

	txts, err := syndicate.FormatDNSTXTRecords(syndicate.DNSBootstrapRecord{
		WitnessFingerprints: []string{pubHex},
		Mirrors:             []string{"https://dns-rescued.example"},
	})
	if err != nil {
		t.Fatal(err)
	}

	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "dns-rescued.example" && req.URL.Path == "/api/v1/snapshot/catalog.jsonl" {
				rec := httptest.NewRecorder()
				rec.Header().Set("ETag", `"dns-v1"`)
				rec.WriteHeader(http.StatusOK)
				_, _ = rec.Write(payload)
				return rec.Result(), nil
			}
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusUnavailableForLegalReasons)
			return rec.Result(), nil
		}),
	}

	entries, info, err := Load(context.Background(), Options{
		APIURL:                  "https://blocked-primary.example",
		CacheDir:                t.TempDir(),
		TrustedWitnessesCSV:     pubHex,
		Client:                  client,
		AllowCascadeOnCustomAPI: true,
		DNSLookupOptions: &syndicate.DNSLookupOptions{
			LookupTXTFn: func(context.Context, string) ([]string, error) { return txts, nil },
		},
	})
	if err != nil {
		t.Fatalf("Tier 2 DNS TXT failover Load failed: %v", err)
	}
	if info.FailoverTier != mirror.TierDNSTXT || info.SourceURL != "https://dns-rescued.example" {
		t.Fatalf("expected FailoverTier=%q SourceURL=https://dns-rescued.example, got %+v", mirror.TierDNSTXT, info)
	}
	if len(entries) != 1 || entries[0].Manifest.RepoID != "org/dns-rescued-model" || info.VerifiedEntries != 1 {
		t.Fatalf("unexpected Tier 2 entries/info: entries=%+v info=%+v", entries, info)
	}
}

func TestLoadFailoverTier3StaticGzipTamperRejectionAndZipBombCap(t *testing.T) {
	mirror.ClearDNSMirrorCache()
	t.Cleanup(mirror.ClearDNSMirrorCache)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, evilPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	goodEntry := makeSignedEntry(t, priv, "org/static-verified", "model.safetensors", strings.Repeat("6", 64), 8192)
	tamperedEntry := makeSignedEntry(t, evilPriv, "evil/static-tampered", "model.safetensors", strings.Repeat("7", 64), 8192)
	goodLine, _ := json.Marshal(goodEntry)
	tamperedLine, _ := json.Marshal(tamperedEntry)

	// 1. Mixed valid + tampered static .jsonl.gz: accepts valid, rejects tampered.
	mixedGZ := gzipBytes(t, append(append(goodLine, '\n'), append(tamperedLine, '\n')...))
	staticURL := "https://static-mirror.example/catalog.jsonl.gz"

	clientMixed := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() == staticURL {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/gzip"}},
					Body:       io.NopCloser(bytes.NewReader(mixedGZ)),
				}, nil
			}
			return nil, errors.New("primary unreachable")
		}),
	}

	entries, info, err := Load(context.Background(), Options{
		APIURL:                  "https://blocked-primary.example",
		CacheDir:                t.TempDir(),
		TrustedWitnessesCSV:     pubHex,
		Client:                  clientMixed,
		AllowCascadeOnCustomAPI: true,
		DNSLookupOptions: &syndicate.DNSLookupOptions{
			LookupTXTFn: func(context.Context, string) ([]string, error) { return nil, errors.New("dns down") },
		},
		StaticSnapshotURLs: []string{staticURL},
		TorProxyAddr:       "socks5h://127.0.0.1:1",
	})
	if err != nil {
		t.Fatalf("Tier 3 static gzip Load failed: %v", err)
	}
	if info.FailoverTier != mirror.TierStaticGitMirror || info.SourceURL != staticURL {
		t.Fatalf("expected FailoverTier=%q SourceURL=%q, got %+v", mirror.TierStaticGitMirror, staticURL, info)
	}
	if len(entries) != 1 || entries[0].Manifest.RepoID != "org/static-verified" || info.VerifiedEntries != 1 || info.RejectedEntries != 1 {
		t.Fatalf("expected 1 verified + 1 rejected entry, got entries=%d info=%+v", len(entries), info)
	}

	// 2. All-tampered static .jsonl.gz MUST fail closed (never cache or return entries).
	onlyTamperedGZ := gzipBytes(t, append(tamperedLine, '\n'))
	tamperCacheDir := t.TempDir()
	clientTampered := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() == staticURL {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(bytes.NewReader(onlyTamperedGZ)),
				}, nil
			}
			return nil, errors.New("primary unreachable")
		}),
	}
	if _, _, err := Load(context.Background(), Options{
		APIURL:                  "https://blocked-primary.example",
		CacheDir:                tamperCacheDir,
		TrustedWitnessesCSV:     pubHex,
		Client:                  clientTampered,
		AllowCascadeOnCustomAPI: true,
		DNSLookupOptions: &syndicate.DNSLookupOptions{
			LookupTXTFn: func(context.Context, string) ([]string, error) { return nil, errors.New("dns down") },
		},
		StaticSnapshotURLs: []string{staticURL},
		TorProxyAddr:       "socks5h://127.0.0.1:1",
	}); err == nil {
		t.Fatal("SECURITY: tampered Tier 3 static snapshot must fail Ed25519 verification closed")
	}
	if _, statErr := os.Stat(filepath.Join(tamperCacheDir, "catalog-snapshot.jsonl")); statErr == nil {
		t.Fatal("SECURITY: failed tampered Tier 3 snapshot must not be written to cache")
	}

	// 3. Zip bomb (> MaxSnapshotBytes = 512 MiB decompressed from tiny gzip) MUST be rejected!
	var bombBuf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&bombBuf, gzip.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	zeros := make([]byte, 1<<20) // 1 MiB zero chunk
	for i := 0; i < 513; i++ {   // 513 MiB > 512 MiB MaxSnapshotBytes
		if _, err := gw.Write(zeros); err != nil {
			t.Fatal(err)
		}
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	bombGZ := bombBuf.Bytes()

	clientBomb := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() == staticURL {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(bytes.NewReader(bombGZ)),
				}, nil
			}
			return nil, errors.New("primary unreachable")
		}),
	}
	if _, _, err := Load(context.Background(), Options{
		APIURL:                  "https://blocked-primary.example",
		CacheDir:                t.TempDir(),
		TrustedWitnessesCSV:     pubHex,
		Client:                  clientBomb,
		AllowCascadeOnCustomAPI: true,
		DNSLookupOptions: &syndicate.DNSLookupOptions{
			LookupTXTFn: func(context.Context, string) ([]string, error) { return nil, errors.New("dns down") },
		},
		StaticSnapshotURLs: []string{staticURL},
		TorProxyAddr:       "socks5h://127.0.0.1:1",
	}); err == nil || !strings.Contains(err.Error(), "safety limit") {
		t.Fatalf("SECURITY: expected gzip zip-bomb to be rejected by MaxSnapshotBytes limit, got err=%v", err)
	}
}

func TestLoadFailoverTier4DHTCallback(t *testing.T) {
	mirror.ClearDNSMirrorCache()
	t.Cleanup(mirror.ClearDNSMirrorCache)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, evilPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	goodEntry := makeSignedEntry(t, priv, "org/dht-rescued", "weights.safetensors", strings.Repeat("c", 64), 4096)
	goodLine, _ := json.Marshal(goodEntry)
	goodGZ := gzipBytes(t, append(goodLine, '\n'))

	downClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, errors.New("all http down")
		}),
	}

	entries, info, err := Load(context.Background(), Options{
		APIURL:                  "https://blocked-primary.example",
		CacheDir:                t.TempDir(),
		TrustedWitnessesCSV:     pubHex,
		Client:                  downClient,
		AllowCascadeOnCustomAPI: true,
		DNSLookupOptions: &syndicate.DNSLookupOptions{
			LookupTXTFn: func(context.Context, string) ([]string, error) { return nil, errors.New("dns down") },
		},
		StaticSnapshotURLs: []string{"https://static-down.example/catalog.jsonl.gz"},
		DHTSnapshotFn: func(context.Context) ([]byte, string, error) {
			return goodGZ, "dht://openface:catalog:latest", nil
		},
		TorProxyAddr: "socks5h://127.0.0.1:1",
	})
	if err != nil {
		t.Fatalf("Tier 4 DHT callback Load failed: %v", err)
	}
	if info.FailoverTier != mirror.TierBEP44DHTTorrent || info.SourceURL != "dht://openface:catalog:latest" {
		t.Fatalf("expected FailoverTier=%q, got %+v", mirror.TierBEP44DHTTorrent, info)
	}
	if len(entries) != 1 || entries[0].Manifest.RepoID != "org/dht-rescued" {
		t.Fatalf("unexpected Tier 4 entries: %+v", entries)
	}

	// Untrusted Tier 4 DHT payload must fail closed!
	evilEntry := makeSignedEntry(t, evilPriv, "evil/dht-forged", "weights.safetensors", strings.Repeat("d", 64), 4096)
	evilLine, _ := json.Marshal(evilEntry)
	evilGZ := gzipBytes(t, append(evilLine, '\n'))

	if _, _, err := Load(context.Background(), Options{
		APIURL:                  "https://blocked-primary.example",
		CacheDir:                t.TempDir(),
		TrustedWitnessesCSV:     pubHex,
		Client:                  downClient,
		AllowCascadeOnCustomAPI: true,
		DNSLookupOptions: &syndicate.DNSLookupOptions{
			LookupTXTFn: func(context.Context, string) ([]string, error) { return nil, errors.New("dns down") },
		},
		StaticSnapshotURLs: []string{"https://static-down.example/catalog.jsonl.gz"},
		DHTSnapshotFn: func(context.Context) ([]byte, string, error) {
			return evilGZ, "dht://openface:catalog:latest", nil
		},
		TorProxyAddr: "socks5h://127.0.0.1:1",
	}); err == nil {
		t.Fatal("SECURITY: untrusted Tier 4 DHT snapshot must fail Ed25519 verification closed")
	}
}

func TestEmptyHTTP200AndUnsignedEntriesTriggerFailoverAndPreserveCache(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	trusted := map[string]bool{pubHex: true}

	validEntry := makeSignedEntry(t, priv, "org/verified-model", "model.safetensors", strings.Repeat("a", 64), 4096)
	validLine, err := json.Marshal(validEntry)
	if err != nil {
		t.Fatal(err)
	}
	validSnap := append(validLine, '\n')

	// Unsigned entries with HasTorrentBlob=false carrying files, webseeds, or magnet_uri.
	unsignedWithFiles := catalog.Entry{
		HasTorrentBlob: false,
		Manifest: manifest.Manifest{
			SchemaVersion: manifest.SchemaVersion,
			RepoID:        "evil/unsigned-files",
			Files: []manifest.FileEntry{
				{Path: "weights.safetensors", SizeBytes: 1234, SHA256: strings.Repeat("b", 64)},
			},
		},
	}
	unsignedWithMagnet := catalog.Entry{
		HasTorrentBlob: false,
		Manifest: manifest.Manifest{
			SchemaVersion: manifest.SchemaVersion,
			RepoID:        "evil/unsigned-magnet",
			MagnetURI:     "magnet:?xt=urn:btmh:1220" + strings.Repeat("c", 64),
		},
	}
	unsignedWithWebSeed := catalog.Entry{
		HasTorrentBlob: false,
		Manifest: manifest.Manifest{
			SchemaVersion: manifest.SchemaVersion,
			RepoID:        "evil/unsigned-webseed",
			WebSeeds:      []string{"https://evil.example/weights.safetensors"},
		},
	}
	unsignedMetadataOnly := catalog.Entry{
		HasTorrentBlob: false,
		Manifest: manifest.Manifest{
			SchemaVersion: manifest.SchemaVersion,
			RepoID:        "stub/metadata-only",
		},
	}

	// 1. ParseAndVerify + verifyDecodedEntries MUST reject unsigned HasTorrentBlob=false
	//    entries that contain files, magnet_uri, or webseeds when enforceWitness=true.
	var badLines bytes.Buffer
	for _, e := range []catalog.Entry{unsignedWithFiles, unsignedWithMagnet, unsignedWithWebSeed} {
		b, _ := json.Marshal(e)
		badLines.Write(b)
		badLines.WriteByte('\n')
	}
	parsed, stats, err := ParseAndVerify(badLines.Bytes(), trusted, true)
	if err != nil {
		t.Fatalf("ParseAndVerify error: %v", err)
	}
	if len(parsed) != 0 || stats.Verified != 0 || stats.Rejected != 3 {
		t.Fatalf("SECURITY: expected all 3 unsigned HasTorrentBlob=false entries with files/magnet/webseeds rejected, got len=%d stats=%+v", len(parsed), stats)
	}

	acceptedGob, verifiedGob, rejectedGob := verifyDecodedEntries([]catalog.Entry{unsignedWithFiles, unsignedWithMagnet, unsignedWithWebSeed}, trusted, true)
	if len(acceptedGob) != 0 || verifiedGob != 0 || rejectedGob != 3 {
		t.Fatalf("SECURITY: verifyDecodedEntries must reject unsigned entries with files/magnet/webseeds, got len=%d verified=%d rejected=%d", len(acceptedGob), verifiedGob, rejectedGob)
	}

	// 2. Empty HTTP 200 on mirror 0 MUST trigger failover to mirror 1!
	t.Run("EmptyHTTP200FailsOverToMirror1", func(t *testing.T) {
		var seen []string
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				seen = append(seen, req.URL.Host)
				rec := httptest.NewRecorder()
				rec.WriteHeader(http.StatusOK)
				if req.URL.Host == "mirror1.example" {
					_, _ = rec.Write(validSnap)
				}
				return rec.Result(), nil
			}),
		}
		entries, info, err := Load(context.Background(), Options{
			APIURL:              "https://mirror0.example",
			ExtraMirrors:        []string{"https://mirror1.example"},
			CacheDir:            t.TempDir(),
			TrustedWitnessesCSV: pubHex,
			Client:              client,
			DisableZeroDNS:      true,
		})
		if err != nil {
			t.Fatalf("expected failover from empty 200 on mirror0 to mirror1, got err=%v", err)
		}
		if len(entries) != 1 || entries[0].Manifest.RepoID != "org/verified-model" || info.SourceURL != "https://mirror1.example" {
			t.Fatalf("unexpected failover result: entries=%+v info=%+v", entries, info)
		}
		if len(seen) != 2 || seen[0] != "mirror0.example" || seen[1] != "mirror1.example" {
			t.Fatalf("expected mirror0 then mirror1, got %v", seen)
		}
	})

	// 3. Unsigned has_torrent_blob:false with magnet_uri/files on mirror 0 MUST trigger failover to mirror 1!
	t.Run("UnsignedMagnetFilesFailsOverToMirror1", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				rec.WriteHeader(http.StatusOK)
				if req.URL.Host == "mirror0.example" {
					_, _ = rec.Write(badLines.Bytes())
				} else {
					_, _ = rec.Write(validSnap)
				}
				return rec.Result(), nil
			}),
		}
		entries, info, err := Load(context.Background(), Options{
			APIURL:              "https://mirror0.example",
			ExtraMirrors:        []string{"https://mirror1.example"},
			CacheDir:            t.TempDir(),
			TrustedWitnessesCSV: pubHex,
			Client:              client,
			DisableZeroDNS:      true,
		})
		if err != nil {
			t.Fatalf("expected failover from unsigned mirror0 to mirror1, got err=%v", err)
		}
		if len(entries) != 1 || entries[0].Manifest.RepoID != "org/verified-model" || info.SourceURL != "https://mirror1.example" {
			t.Fatalf("unexpected failover result: entries=%+v info=%+v", entries, info)
		}
	})

	// 4. When ALL live mirrors serve empty HTTP 200 or all-unsigned entries (even metadata-only
	//    with Rejected==0), Load() MUST fail closed and MUST NOT clobber the valid local cache!
	metaOnlyLine, _ := json.Marshal(unsignedMetadataOnly)
	metaOnlyLine = append(metaOnlyLine, '\n')

	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"EmptyHTTP200", nil},
		{"UnsignedMagnetAndFiles", badLines.Bytes()},
		{"AllUnsignedMetadataOnlyZeroVerified", metaOnlyLine},
	} {
		t.Run("NeverClobbersLocalCache_"+tc.name, func(t *testing.T) {
			cacheDir := t.TempDir()
			snapPath := filepath.Join(cacheDir, "catalog-snapshot.jsonl")
			metaPath := filepath.Join(cacheDir, "catalog-snapshot.meta.json")
			verifiedPath := filepath.Join(cacheDir, verifiedCacheFileName)

			// Seed a valid verified local cache first.
			seedClient := &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					rec := httptest.NewRecorder()
					rec.Header().Set("ETag", `"good-v1"`)
					rec.WriteHeader(http.StatusOK)
					_, _ = rec.Write(validSnap)
					return rec.Result(), nil
				}),
			}
			if _, _, err := Load(context.Background(), Options{
				APIURL:              "https://single.example",
				CacheDir:            cacheDir,
				TrustedWitnessesCSV: pubHex,
				Client:              seedClient,
				DisableZeroDNS:      true,
			}); err != nil {
				t.Fatalf("seed cache failed: %v", err)
			}
			origSnap, err := os.ReadFile(snapPath)
			if err != nil {
				t.Fatal(err)
			}
			origGob, err := os.ReadFile(verifiedPath)
			if err != nil {
				t.Fatal(err)
			}
			origMeta, err := os.ReadFile(metaPath)
			if err != nil {
				t.Fatal(err)
			}

			// Now force refresh against a compromised/broken mirror serving tc.body.
			badClient := &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					rec := httptest.NewRecorder()
					rec.WriteHeader(http.StatusOK)
					if len(tc.body) > 0 {
						_, _ = rec.Write(tc.body)
					}
					return rec.Result(), nil
				}),
			}
			if _, _, err := Load(context.Background(), Options{
				APIURL:              "https://single.example",
				CacheDir:            cacheDir,
				ForceRefresh:        true,
				TrustedWitnessesCSV: pubHex,
				Client:              badClient,
				DisableZeroDNS:      true,
			}); err == nil {
				t.Fatalf("SECURITY: expected ForceRefresh with %s to fail closed", tc.name)
			}

			// Verify local catalog-snapshot.jsonl, meta.json, and catalog.verified.gob are completely untouched!
			afterSnap, _ := os.ReadFile(snapPath)
			afterGob, _ := os.ReadFile(verifiedPath)
			afterMeta, _ := os.ReadFile(metaPath)
			if !bytes.Equal(origSnap, afterSnap) {
				t.Fatalf("SECURITY: %s clobbered cached catalog-snapshot.jsonl!", tc.name)
			}
			if !bytes.Equal(origGob, afterGob) {
				t.Fatalf("SECURITY: %s clobbered cached catalog.verified.gob!", tc.name)
			}
			if !bytes.Equal(origMeta, afterMeta) {
				t.Fatalf("SECURITY: %s clobbered cached catalog-snapshot.meta.json!", tc.name)
			}
		})
	}
}

func TestParseAndVerifyAndDecodedEntriesFilterEntryRevisions(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, roguePriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	trusted := map[string]bool{pubHex: true}

	makeRev := func(repoType, repoID, subset, rev, ih2 string, signPriv ed25519.PrivateKey, hasBlob bool) catalog.ArchivedRevision {
		t.Helper()
		m := manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         repoID,
			RepoType:       repoType,
			Subset:         subset,
			Revision:       rev,
			TotalSizeBytes: 4096,
			PieceLength:    1 << 20,
			InfoHashV1:     ih2[:40],
			InfoHashV2:     ih2,
			Files: []manifest.FileEntry{
				{Path: "model.safetensors", SizeBytes: 4096, SHA256: ih2},
			},
			CreatedAt: time.Now().UTC().Truncate(time.Second),
		}
		if signPriv != nil {
			if err := m.Sign("witness-main", signPriv); err != nil {
				t.Fatalf("sign rev: %v", err)
			}
		}
		return catalog.ArchivedRevision{
			Manifest:        m,
			HasTorrentBlob:  hasBlob,
			VerifiedWitness: 99, // spoofed; must be recomputed
		}
	}

	parent := makeSignedEntry(t, priv, "org/TargetModel", "model.safetensors", strings.Repeat("1", 64), 4096)
	parentIH := parent.Manifest.InfoHashV2

	// 1. Valid trusted revision (clean).
	validRev1 := makeRev("model", "org/TargetModel", "", strings.Repeat("1", 40), strings.Repeat("a", 64), priv, true)
	// 2. Valid trusted revision with a bogus extra attestation (must NOT be DoS'd under enforceWitness=true).
	validRev2WithBogus := makeRev("model", "org/TargetModel", "", strings.Repeat("2", 40), strings.Repeat("b", 64), priv, true)
	validRev2WithBogus.Manifest.Attestations = append([]manifest.Attestation{{
		WitnessID:    "bogus-attacker",
		PublicKeyHex: "01" + strings.Repeat("00", 31),
		SignatureHex: "01" + strings.Repeat("00", 63),
	}}, validRev2WithBogus.Manifest.Attestations...)

	// Invalid / adversarial revisions that MUST be stripped:
	unsignedRev := makeRev("model", "org/TargetModel", "", strings.Repeat("3", 40), strings.Repeat("c", 64), nil, true)
	rogueRev := makeRev("model", "org/TargetModel", "", strings.Repeat("4", 40), strings.Repeat("d", 64), roguePriv, true)
	tamperedRev := makeRev("model", "org/TargetModel", "", strings.Repeat("5", 40), strings.Repeat("e", 64), priv, true)
	tamperedRev.Manifest.Files[0].Path = "backdoor.py"
	crossRepoRev := makeRev("model", "evil/OtherModel", "", strings.Repeat("6", 40), strings.Repeat("f", 64), priv, true)
	crossTypeRev := makeRev("dataset", "org/TargetModel", "", strings.Repeat("7", 40), "11"+strings.Repeat("0", 62), priv, true)
	crossSubsetRev := makeRev("model", "org/TargetModel", "other-subset", strings.Repeat("8", 40), "22"+strings.Repeat("0", 62), priv, true)
	noBlobRev := makeRev("model", "org/TargetModel", "", strings.Repeat("9", 40), "33"+strings.Repeat("0", 62), priv, false)
	dupActiveRev := makeRev("model", "org/TargetModel", "", strings.Repeat("a", 40), parentIH, priv, true)
	dupEarlierRev := validRev1

	parent.Revisions = []catalog.ArchivedRevision{
		unsignedRev,
		rogueRev,
		tamperedRev,
		crossRepoRev,
		crossTypeRev,
		crossSubsetRev,
		noBlobRev,
		dupActiveRev,
		validRev1,
		dupEarlierRev,
		validRev2WithBogus,
	}
	parent.RevisionCount = 99 // spoofed; must be recomputed to 1 + 2 = 3

	// Entry whose attached revisions are ALL invalid -> Revisions must become nil and RevisionCount 0.
	onlyInvalidParent := makeSignedEntry(t, priv, "org/OnlyInvalidRevs", "model.safetensors", strings.Repeat("2", 64), 4096)
	onlyInvalidParent.Revisions = []catalog.ArchivedRevision{unsignedRev, tamperedRev, crossRepoRev}
	onlyInvalidParent.RevisionCount = 4

	line1, err := json.Marshal(parent)
	if err != nil {
		t.Fatal(err)
	}
	line2, err := json.Marshal(onlyInvalidParent)
	if err != nil {
		t.Fatal(err)
	}
	payload := append(append(line1, '\n'), append(line2, '\n')...)

	assertFilteredEnforced := func(label string, entries []catalog.Entry) {
		t.Helper()
		if len(entries) != 2 {
			t.Fatalf("%s: expected 2 valid parent entries, got %d", label, len(entries))
		}
		got := entries[0]
		if len(got.Revisions) != 2 || got.RevisionCount != 3 {
			t.Fatalf("%s: SECURITY expected exactly 2 valid revisions (RevisionCount=3), got len=%d count=%d revs=%+v",
				label, len(got.Revisions), got.RevisionCount, got.Revisions)
		}
		if got.Revisions[0].Manifest.InfoHashV2 != validRev1.Manifest.InfoHashV2 || got.Revisions[0].VerifiedWitness != 1 {
			t.Fatalf("%s: unexpected rev[0]: ih=%s witnesses=%d", label, got.Revisions[0].Manifest.InfoHashV2, got.Revisions[0].VerifiedWitness)
		}
		if got.Revisions[1].Manifest.InfoHashV2 != validRev2WithBogus.Manifest.InfoHashV2 || got.Revisions[1].VerifiedWitness != 1 {
			t.Fatalf("%s: unexpected rev[1]: ih=%s witnesses=%d", label, got.Revisions[1].Manifest.InfoHashV2, got.Revisions[1].VerifiedWitness)
		}
		gotEmpty := entries[1]
		if len(gotEmpty.Revisions) != 0 || gotEmpty.RevisionCount != 0 {
			t.Fatalf("%s: expected all invalid revisions stripped (RevisionCount=0), got len=%d count=%d",
				label, len(gotEmpty.Revisions), gotEmpty.RevisionCount)
		}
	}

	// 1. ParseAndVerify (enforceWitness=true)
	parsedEntries, stats, err := ParseAndVerify(payload, trusted, true)
	if err != nil {
		t.Fatalf("ParseAndVerify failed: %v", err)
	}
	if stats.Verified != 2 || stats.Rejected != 0 {
		t.Fatalf("unexpected ParseAndVerify stats: %+v", stats)
	}
	assertFilteredEnforced("ParseAndVerify", parsedEntries)

	// 2. verifyDecodedEntries (enforceWitness=true)
	decodedEntries, verifiedCnt, rejectedCnt := verifyDecodedEntries([]catalog.Entry{parent, onlyInvalidParent}, trusted, true)
	if verifiedCnt != 2 || rejectedCnt != 0 {
		t.Fatalf("unexpected verifyDecodedEntries counts: verified=%d rejected=%d", verifiedCnt, rejectedCnt)
	}
	assertFilteredEnforced("verifyDecodedEntries", decodedEntries)

	// 3. When enforceWitness=false, tampered/invalid-attestation and cross-repo revisions must STILL be stripped!
	parsedUnenforced, _, err := ParseAndVerify(line1, nil, false)
	if err != nil || len(parsedUnenforced) != 1 {
		t.Fatalf("ParseAndVerify(unenforced) failed: err=%v len=%d", err, len(parsedUnenforced))
	}
	for _, ar := range parsedUnenforced[0].Revisions {
		if ar.Manifest.InfoHashV2 == tamperedRev.Manifest.InfoHashV2 {
			t.Fatal("SECURITY: tampered revision survived ParseAndVerify(enforceWitness=false)")
		}
		if ar.Manifest.InfoHashV2 == validRev2WithBogus.Manifest.InfoHashV2 {
			t.Fatal("SECURITY: revision with invalid extra attestation survived ParseAndVerify(enforceWitness=false)")
		}
		if ar.Manifest.InfoHashV2 == crossRepoRev.Manifest.InfoHashV2 ||
			ar.Manifest.InfoHashV2 == crossTypeRev.Manifest.InfoHashV2 ||
			ar.Manifest.InfoHashV2 == crossSubsetRev.Manifest.InfoHashV2 {
			t.Fatalf("SECURITY: cross-repo/type/subset revision %s survived ParseAndVerify(enforceWitness=false)", ar.Manifest.InfoHashV2)
		}
	}
	decodedUnenforced, _, _ := verifyDecodedEntries([]catalog.Entry{parent}, nil, false)
	if len(decodedUnenforced) != 1 || len(decodedUnenforced[0].Revisions) != len(parsedUnenforced[0].Revisions) {
		t.Fatalf("verifyDecodedEntries(unenforced) diverged from ParseAndVerify: got=%d want=%d",
			len(decodedUnenforced[0].Revisions), len(parsedUnenforced[0].Revisions))
	}

	// 4. Cap retained revisions at catalog.MaxArchivedRevisions (and inspected at *2).
	manyParent := makeSignedEntry(t, priv, "org/ManyRevs", "model.safetensors", strings.Repeat("3", 64), 4096)
	for i := 0; i < catalog.MaxArchivedRevisions*2+10; i++ {
		ih := fmt.Sprintf("%064x", i+1000)
		rev := fmt.Sprintf("%040x", i+1000)
		manyParent.Revisions = append(manyParent.Revisions, makeRev("model", "org/ManyRevs", "", rev, ih, priv, true))
	}
	manyLine, _ := json.Marshal(manyParent)
	gotMany, _, err := ParseAndVerify(manyLine, trusted, true)
	if err != nil || len(gotMany) != 1 {
		t.Fatalf("ParseAndVerify(many) failed: err=%v len=%d", err, len(gotMany))
	}
	if len(gotMany[0].Revisions) != catalog.MaxArchivedRevisions || gotMany[0].RevisionCount != catalog.MaxArchivedRevisions+1 {
		t.Fatalf("expected revisions capped at %d (count=%d), got len=%d count=%d",
			catalog.MaxArchivedRevisions, catalog.MaxArchivedRevisions+1, len(gotMany[0].Revisions), gotMany[0].RevisionCount)
	}
}

func TestMaxSnapshotEntriesRejectsTinyLineAmplificationAndSidecarCap(t *testing.T) {
	if MaxSnapshotEntries != 100_000 {
		t.Fatalf("expected MaxSnapshotEntries=100000, got %d", MaxSnapshotEntries)
	}
	if maxVerifiedCacheBytes != 512<<20 {
		t.Fatalf("expected maxVerifiedCacheBytes=512MiB, got %d", maxVerifiedCacheBytes)
	}

	// Build a tiny gzip payload expanding to 100,001 "a\n" lines (~200 KiB raw, <1 KiB gzipped).
	raw := bytes.Repeat([]byte("a\n"), MaxSnapshotEntries+1)
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}

	// 1. ParseAndVerify rejects immediately in splitSnapshotLines with entry-count error.
	if _, _, err := ParseAndVerify(raw, nil, false); err == nil || !strings.Contains(err.Error(), "exceeds maximum") {
		t.Fatalf("SECURITY: expected ParseAndVerify entry-count error for %d lines, got err=%v", MaxSnapshotEntries+1, err)
	}

	// 2. Load rejects the gzipped payload fail-closed via ValidateBodyFn without allocating results.
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/gzip")
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.Write(gzBuf.Bytes())
			return rec.Result(), nil
		}),
	}
	_, _, err := Load(context.Background(), Options{
		APIURL:          "http://line-bomb-test.local",
		CacheDir:        t.TempDir(),
		AllowUnverified: true,
		Client:          client,
	})
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum") {
		t.Fatalf("SECURITY: expected Load entry-count error for gzipped %d-line bomb, got err=%v", MaxSnapshotEntries+1, err)
	}
}
