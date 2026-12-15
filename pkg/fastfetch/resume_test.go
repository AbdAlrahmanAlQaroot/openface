package fastfetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func makeDeterministicPayload(size int, seed byte) ([]byte, string) {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((i*97 + int(seed)*13 + 7) & 0xff)
	}
	sum := sha256.Sum256(buf)
	return buf, hex.EncodeToString(sum[:])
}

func serveRangePayload(payload []byte, r *http.Request) (*http.Response, int) {
	rec := httptest.NewRecorder()
	if r.Method == http.MethodHead {
		rec.Header().Set("Accept-Ranges", "bytes")
		rec.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		rec.WriteHeader(http.StatusOK)
		return rec.Result(), -1
	}
	rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
	parts := strings.Split(rng, "-")
	start, _ := strconv.Atoi(parts[0])
	end, _ := strconv.Atoi(parts[1])
	slice := payload[start : end+1]
	rec.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
	rec.Header().Set("Content-Length", strconv.Itoa(len(slice)))
	rec.WriteHeader(http.StatusPartialContent)
	_, _ = rec.Write(slice)
	return rec.Result(), start
}

func TestResumableParallelDownloadInterruptAndResume(t *testing.T) {
	const chunkSz = 256 * 1024
	const numChunks = 8
	payload, wantSHA := makeDeterministicPayload(chunkSz*numChunks, 1)

	dest := filepath.Join(t.TempDir(), "weights.safetensors")
	partPath := dest + ".part"
	metaPath := dest + ".part.meta"

	// Phase 1: allow chunks 0..3 to succeed, fail chunks >= 4 so download stops mid-way.
	phase1Client := &http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodHead {
				resp, _ := serveRangePayload(payload, r)
				return resp, nil
			}
			rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
			parts := strings.Split(rng, "-")
			start, _ := strconv.Atoi(parts[0])
			chunkIdx := start / chunkSz
			if chunkIdx >= 4 {
				return nil, errors.New("simulated network drop on chunk >= 4")
			}
			resp, _ := serveRangePayload(payload, r)
			return resp, nil
		}),
	}

	_, err := Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/weights.safetensors"},
		DestPath:       dest,
		ExpectedSHA256: wantSHA,
		Concurrency:    2, // serialized enough that chunks 0..3 finish before failing
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		MaxRetries:     1,
		Resume:         true,
		HTTPClient:     phase1Client,
	})
	if err == nil {
		t.Fatal("expected phase 1 download to fail on simulated disconnect")
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatal("incomplete download must not commit DestPath")
	}

	// Verify .part and .part.meta were persisted cleanly.
	rawMeta, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("expected %s to exist after partial disconnect: %v", metaPath, err)
	}
	var meta partMetadata
	if err := json.Unmarshal(rawMeta, &meta); err != nil {
		t.Fatalf("invalid .part.meta JSON: %v", err)
	}
	if meta.Version != partMetaVersion || meta.TotalSize != int64(len(payload)) || meta.ChunkSize != chunkSz || meta.ExpectedSHA256 != wantSHA {
		t.Fatalf("unexpected .part.meta header: %+v", meta)
	}
	if len(meta.CompletedChunks) == 0 {
		t.Fatalf("expected >= 1 completed chunks persisted in .part.meta, got %+v", meta)
	}
	completedSet := make(map[int]bool, len(meta.CompletedChunks))
	for _, idx := range meta.CompletedChunks {
		completedSet[idx] = true
	}

	// Phase 2: resume download; track requested chunks and first progress update.
	var mu sync.Mutex
	var requestedChunks []int
	var firstProgress *ProgressUpdate
	phase2Client := &http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			resp, start := serveRangePayload(payload, r)
			if start >= 0 {
				mu.Lock()
				requestedChunks = append(requestedChunks, start/chunkSz)
				mu.Unlock()
			}
			return resp, nil
		}),
	}

	res, err := Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/weights.safetensors"},
		DestPath:       dest,
		ExpectedSHA256: wantSHA,
		Concurrency:    4,
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		Resume:         true,
		HTTPClient:     phase2Client,
		OnProgress: func(u ProgressUpdate) {
			mu.Lock()
			if firstProgress == nil {
				cp := u
				firstProgress = &cp
			}
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("phase 2 resumed Download failed: %v", err)
	}

	expectedResumedBytes := int64(len(completedSet)) * chunkSz
	if res.ResumedChunks != len(completedSet) || res.ResumedBytes != expectedResumedBytes {
		t.Fatalf("resumed metrics = (%d chunks, %d bytes), want (%d, %d)",
			res.ResumedChunks, res.ResumedBytes, len(completedSet), expectedResumedBytes)
	}
	if firstProgress == nil || firstProgress.BytesDone < expectedResumedBytes {
		t.Fatalf("expected initial progress to report resumed bytes >= %d, got %+v", expectedResumedBytes, firstProgress)
	}
	for _, reqIdx := range requestedChunks {
		if completedSet[reqIdx] {
			t.Fatalf("chunk %d was already completed in .part.meta and must NOT be re-fetched!", reqIdx)
		}
	}
	if len(requestedChunks) != numChunks-len(completedSet) {
		t.Fatalf("expected %d remaining chunk GETs, got %d (%v)", numChunks-len(completedSet), len(requestedChunks), requestedChunks)
	}

	// Verify final file contents and clean removal of .part / .part.meta.
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("resumed file content mismatch (err=%v)", err)
	}
	if res.SHA256Hex != wantSHA {
		t.Fatalf("SHA256 mismatch: got %s want %s", res.SHA256Hex, wantSHA)
	}
	if _, err := os.Stat(partPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be moved/removed after commit", partPath)
	}
	if _, err := os.Stat(metaPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be deleted after commit", metaPath)
	}
}

func TestResumedCorruptedPartAutoRetriesFreshOnce(t *testing.T) {
	const chunkSz = 256 * 1024
	const numChunks = 4
	payload, wantSHA := makeDeterministicPayload(chunkSz*numChunks, 2)

	dest := filepath.Join(t.TempDir(), "corrupt-resume.gguf")
	partPath := dest + ".part"
	metaPath := dest + ".part.meta"

	// Pre-populate .part with corrupted chunk 0 + valid .part.meta claiming chunks 0 and 1 are done.
	corruptPart := make([]byte, len(payload))
	copy(corruptPart, payload)
	corruptPart[42] ^= 0xff // poison chunk 0!
	if err := os.WriteFile(partPath, corruptPart, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writePartMetadataAtomic(metaPath, partMetadata{
		Version:         partMetaVersion,
		TotalSize:       int64(len(payload)),
		ChunkSize:       chunkSz,
		ExpectedSHA256:  wantSHA,
		CompletedChunks: []int{0, 1},
	}); err != nil {
		t.Fatal(err)
	}

	var rangeGets atomic.Int32
	client := &http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			resp, start := serveRangePayload(payload, r)
			if start >= 0 {
				rangeGets.Add(1)
			}
			return resp, nil
		}),
	}

	res, err := Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/corrupt-resume.gguf"},
		DestPath:       dest,
		ExpectedSHA256: wantSHA,
		Concurrency:    2,
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		Resume:         true,
		HTTPClient:     client,
	})
	if err != nil {
		t.Fatalf("expected auto-retry after corrupted resumed .part to succeed, got %v", err)
	}
	// Pass 1 fetched chunks 2 & 3 (2 GETs), failed SHA-256, purged .part/.part.meta,
	// Pass 2 fetched all 4 chunks fresh (4 GETs) => 6 GETs total!
	if gotGets := rangeGets.Load(); gotGets != 6 {
		t.Fatalf("expected 6 total range GETs (2 resumed-pass + 4 fresh-retry), got %d", gotGets)
	}
	if res.ResumedChunks != 0 || res.ResumedBytes != 0 {
		t.Fatalf("fresh retry result should report 0 resumed chunks/bytes, got %+v", res)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("recovered file bytes mismatch (err=%v)", err)
	}
	if _, err := os.Stat(metaPath); !os.IsNotExist(err) {
		t.Fatal("expected .part.meta removed after fresh retry commit")
	}

	// If fresh retry ALSO returns corrupted bytes, must fail cleanly without infinite loop and delete .part/.part.meta.
	dest2 := filepath.Join(t.TempDir(), "always-corrupt.gguf")
	if err := os.WriteFile(dest2+".part", corruptPart, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writePartMetadataAtomic(dest2+".part.meta", partMetadata{
		Version:         partMetaVersion,
		TotalSize:       int64(len(payload)),
		ChunkSize:       chunkSz,
		ExpectedSHA256:  wantSHA,
		CompletedChunks: []int{0},
	}); err != nil {
		t.Fatal(err)
	}
	badServer := &http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			resp, _ := serveRangePayload(corruptPart, r)
			return resp, nil
		}),
	}
	_, err = Download(context.Background(), Options{
		URLs:           []string{"https://evil.example/always-corrupt.gguf"},
		DestPath:       dest2,
		ExpectedSHA256: wantSHA,
		Concurrency:    2,
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		HTTPClient:     badServer,
	})
	if err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch when retry also fails, got %v", err)
	}
	if _, statErr := os.Stat(dest2 + ".part"); !os.IsNotExist(statErr) {
		t.Fatal("corrupted .part must be deleted on final SHA-256 failure")
	}
	if _, statErr := os.Stat(dest2 + ".part.meta"); !os.IsNotExist(statErr) {
		t.Fatal("corrupted .part.meta must be deleted on final SHA-256 failure")
	}
}

func TestResumableDownloadRejectsSymlinkPartAndMeta(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test runs on unix")
	}

	const chunkSz = 256 * 1024
	payload, wantSHA := makeDeterministicPayload(chunkSz*2, 3)
	client := &http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			resp, _ := serveRangePayload(payload, r)
			return resp, nil
		}),
	}

	// 1. Symlink at <DestPath>.part must be rejected and target must remain untouched.
	dir := t.TempDir()
	outsideTarget := filepath.Join(t.TempDir(), "victim.txt")
	if err := os.WriteFile(outsideTarget, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "model.gguf")
	if err := os.Symlink(outsideTarget, dest+".part"); err != nil {
		t.Fatal(err)
	}
	_, err := Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/model.gguf"},
		DestPath:       dest,
		ExpectedSHA256: wantSHA,
		Concurrency:    2,
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		HTTPClient:     client,
	})
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("SECURITY: symlink .part must be rejected, got %v", err)
	}
	gotVictim, _ := os.ReadFile(outsideTarget)
	if string(gotVictim) != "precious" {
		t.Fatalf("SECURITY: symlink victim file was modified: %q", string(gotVictim))
	}

	// 2. Symlink at <DestPath>.part.meta must be rejected.
	dest2 := filepath.Join(dir, "model2.gguf")
	if err := os.Symlink(outsideTarget, dest2+".part.meta"); err != nil {
		t.Fatal(err)
	}
	_, err = Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/model2.gguf"},
		DestPath:       dest2,
		ExpectedSHA256: wantSHA,
		Concurrency:    2,
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		HTTPClient:     client,
	})
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("SECURITY: symlink .part.meta must be rejected, got %v", err)
	}
}

func TestResumableDownloadAllChunksCompleteZeroNetworkFetch(t *testing.T) {
	const chunkSz = 256 * 1024
	payload, wantSHA := makeDeterministicPayload(chunkSz*3, 4)

	dest := filepath.Join(t.TempDir(), "already-complete.gguf")
	if err := os.WriteFile(dest+".part", payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writePartMetadataAtomic(dest+".part.meta", partMetadata{
		Version:         partMetaVersion,
		TotalSize:       int64(len(payload)),
		ChunkSize:       chunkSz,
		ExpectedSHA256:  wantSHA,
		CompletedChunks: []int{0, 1, 2},
	}); err != nil {
		t.Fatal(err)
	}

	var rangeGets atomic.Int32
	client := &http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			resp, start := serveRangePayload(payload, r)
			if start >= 0 {
				rangeGets.Add(1)
			}
			return resp, nil
		}),
	}

	res, err := Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/already-complete.gguf"},
		DestPath:       dest,
		ExpectedSHA256: wantSHA,
		Concurrency:    2,
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		HTTPClient:     client,
	})
	if err != nil {
		t.Fatalf("expected 100%%-resumed verify+commit to succeed, got %v", err)
	}
	if rangeGets.Load() != 0 {
		t.Fatalf("expected 0 range GETs when all chunks already complete, got %d", rangeGets.Load())
	}
	if res.ResumedChunks != 3 || res.ResumedBytes != int64(len(payload)) || res.SHA256Hex != wantSHA {
		t.Fatalf("unexpected result for 100%%-resumed commit: %+v", res)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("committed file mismatch (err=%v)", err)
	}
}

func TestResumableDownloadIgnoresMismatchedMetadata(t *testing.T) {
	const chunkSz = 256 * 1024
	payload, wantSHA := makeDeterministicPayload(chunkSz*2, 5)

	dest := filepath.Join(t.TempDir(), "stale-meta.gguf")
	if err := os.WriteFile(dest+".part", make([]byte, len(payload)), 0o644); err != nil {
		t.Fatal(err)
	}
	// Stale meta has different expected_sha256 -> must ignore and fetch fresh.
	if err := writePartMetadataAtomic(dest+".part.meta", partMetadata{
		Version:         partMetaVersion,
		TotalSize:       int64(len(payload)),
		ChunkSize:       chunkSz,
		ExpectedSHA256:  strings.Repeat("f", 64),
		CompletedChunks: []int{0},
	}); err != nil {
		t.Fatal(err)
	}

	var rangeGets atomic.Int32
	client := &http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			resp, start := serveRangePayload(payload, r)
			if start >= 0 {
				rangeGets.Add(1)
			}
			return resp, nil
		}),
	}

	res, err := Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/stale-meta.gguf"},
		DestPath:       dest,
		ExpectedSHA256: wantSHA,
		Concurrency:    2,
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		HTTPClient:     client,
	})
	if err != nil {
		t.Fatalf("expected fresh download after stale meta mismatch to succeed, got %v", err)
	}
	if res.ResumedChunks != 0 || rangeGets.Load() != 2 {
		t.Fatalf("expected 0 resumed chunks and 2 fresh range GETs, got resumed=%d gets=%d", res.ResumedChunks, rangeGets.Load())
	}
}

func TestResumableDownloadDisabledWithoutExpectedSHA256(t *testing.T) {
	const chunkSz = 256 * 1024
	payload, wantSHA := makeDeterministicPayload(chunkSz*2, 6)

	dest := filepath.Join(t.TempDir(), "unchecked-resume.gguf")
	partPath := dest + ".part"
	metaPath := dest + ".part.meta"

	// Pre-populate a poisoned .part and SHA-tagged .part.meta claiming chunk 0 is complete.
	poisoned := make([]byte, len(payload))
	copy(poisoned, payload)
	poisoned[10] ^= 0xff
	if err := os.WriteFile(partPath, poisoned, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writePartMetadataAtomic(metaPath, partMetadata{
		Version:         partMetaVersion,
		TotalSize:       int64(len(payload)),
		ChunkSize:       chunkSz,
		ExpectedSHA256:  wantSHA,
		CompletedChunks: []int{0},
	}); err != nil {
		t.Fatal(err)
	}

	// Direct check: loadValidPartMetadata MUST refuse empty ExpectedSHA256.
	if _, ok := loadValidPartMetadata(metaPath, int64(len(payload)), chunkSz, ""); ok {
		t.Fatal("SECURITY: loadValidPartMetadata must reject resuming when ExpectedSHA256 is empty")
	}

	var rangeGets atomic.Int32
	client := &http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			resp, start := serveRangePayload(payload, r)
			if start >= 0 {
				rangeGets.Add(1)
			}
			return resp, nil
		}),
	}

	// Calling Download with ExpectedSHA256 == "" MUST NOT blindly resume poisoned .part chunks!
	res, err := Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/unchecked-resume.gguf"},
		DestPath:       dest,
		ExpectedSHA256: "",
		Concurrency:    2,
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		Resume:         true,
		HTTPClient:     client,
	})
	if err != nil {
		t.Fatalf("unchecked parallel Download failed: %v", err)
	}
	if res.ResumedChunks != 0 || res.ResumedBytes != 0 {
		t.Fatalf("SECURITY: unchecked Download resumed %d chunks (%d bytes) without ExpectedSHA256", res.ResumedChunks, res.ResumedBytes)
	}
	if rangeGets.Load() != 2 {
		t.Fatalf("expected all 2 chunks fetched fresh without resume, got %d GETs", rangeGets.Load())
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("downloaded file must match fresh server payload, not poisoned .part (err=%v)", err)
	}
}

func TestResumableDownloadConcurrentLockProtectsActivePull(t *testing.T) {
	const chunkSz = 256 * 1024
	payload, wantSHA := makeDeterministicPayload(chunkSz*2, 7)

	dest := filepath.Join(t.TempDir(), "concurrent.gguf")
	started := make(chan struct{})
	release := make(chan struct{})
	var firstOnce sync.Once

	client := &http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodGet {
				firstOnce.Do(func() {
					close(started)
				})
				<-release
			}
			resp, _ := serveRangePayload(payload, r)
			return resp, nil
		}),
	}

	var wg sync.WaitGroup
	var firstRes *Result
	var firstErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		firstRes, firstErr = Download(context.Background(), Options{
			URLs:           []string{"https://mirror.example/concurrent.gguf"},
			DestPath:       dest,
			ExpectedSHA256: wantSHA,
			Concurrency:    2,
			ChunkSize:      chunkSz,
			RangeThreshold: chunkSz,
			Resume:         true,
			HTTPClient:     client,
		})
	}()

	<-started

	// Second concurrent Download targeting the exact same DestPath must fail cleanly with
	// a busy/locked error without truncating or corrupting the first download.
	secondClient := &http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			resp, _ := serveRangePayload(payload, r)
			return resp, nil
		}),
	}
	_, secondErr := Download(context.Background(), Options{
		URLs:           []string{"https://mirror.example/concurrent.gguf"},
		DestPath:       dest,
		ExpectedSHA256: wantSHA,
		Concurrency:    2,
		ChunkSize:      chunkSz,
		RangeThreshold: chunkSz,
		Resume:         true,
		HTTPClient:     secondClient,
	})
	if secondErr == nil || !strings.Contains(secondErr.Error(), "already in progress") {
		close(release)
		wg.Wait()
		t.Fatalf("expected concurrent Download to fail with locked/in-progress error, got %v", secondErr)
	}

	close(release)
	wg.Wait()

	if firstErr != nil || firstRes == nil || firstRes.SHA256Hex != wantSHA {
		t.Fatalf("first Download should succeed intact after concurrent rejection, got res=%+v err=%v", firstRes, firstErr)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("committed file content corrupted after concurrent attempt (err=%v)", err)
	}
}
