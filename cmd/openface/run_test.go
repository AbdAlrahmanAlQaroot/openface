package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/hwfit"
	"github.com/openface-ai/openface/pkg/localmodels"
	"github.com/openface-ai/openface/pkg/localrun"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func buildSignedRunCatalogFixture(t *testing.T, repoID string, files map[string][]byte) (catalog.Entry, string) {
	t.Helper()
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	var mFiles []manifest.FileEntry
	var total int64
	for p, data := range files {
		sum := sha256.Sum256(data)
		mFiles = append(mFiles, manifest.FileEntry{
			Path:      p,
			SizeBytes: int64(len(data)),
			SHA256:    hex.EncodeToString(sum[:]),
			Format:    manifest.DetectFormat(p),
		})
		total += int64(len(data))
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         repoID,
		RepoType:       "model",
		Revision:       strings.Repeat("a", 40),
		TotalSizeBytes: total,
		InfoHashV2:     strings.Repeat("4", 64),
		WebSeeds:       []string{"https://catalog.test/files"},
		Files:          mFiles,
		Security:       manifest.AuditSecurity(mFiles),
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	if err := m.Sign("test-witness", priv); err != nil {
		t.Fatal(err)
	}
	return catalog.Entry{
		HasTorrentBlob: true,
		Manifest:       m,
	}, hex.EncodeToString(pub)
}

func mockRunHTTPClient(entry catalog.Entry, files map[string][]byte) *http.Client {
	entryJSON, _ := json.Marshal(entry)
	return &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/repos/"+entry.Manifest.RepoType+"/"+entry.Manifest.RepoID {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(entryJSON)
				return
			}
			if strings.HasPrefix(r.URL.Path, "/files/") {
				rel := strings.TrimPrefix(r.URL.Path, "/files/")
				if data, ok := files[rel]; ok {
					w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
					w.Header().Set("Accept-Ranges", "bytes")
					if r.Method == http.MethodHead {
						w.WriteHeader(http.StatusOK)
						return
					}
					_, _ = w.Write(data)
					return
				}
			}
			http.NotFound(w, r)
		}),
	}
}

func TestRunRejectsNonLoopbackHostAndUnsafeCode(t *testing.T) {
	files := map[string][]byte{
		"model.safetensors": []byte("safetensors-weights"),
		"custom_code.py":    []byte("print('unsafe')"),
	}
	entry, pubHex := buildSignedRunCatalogFixture(t, "org/unsafe-vlm", files)
	client := mockRunHTTPClient(entry, files)

	// 1. Non-loopback bind host MUST fail closed immediately.
	for _, badHost := range []string{"0.0.0.0", "::", "192.168.1.10", "example.com"} {
		err := runVerifiedLocalModel(context.Background(), runCommandOptions{
			RepoID:           "org/unsafe-vlm",
			APIURL:           "https://catalog.test",
			Host:             badHost,
			TrustedWitnesses: pubHex,
			DryRun:           true,
			HTTPClient:       client,
		})
		if !errors.Is(err, localrun.ErrInvalidBindHost) {
			t.Fatalf("host %q: expected ErrInvalidBindHost, got %v", badHost, err)
		}
	}

	// 2. Repo with custom .py MUST be refused without --allow-unsafe-code when running full repo / non-GGUF weights.
	err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "org/unsafe-vlm",
		APIURL:           "https://catalog.test",
		Host:             "127.0.0.1",
		VRAMGB:           16,
		TrustedWitnesses: pubHex,
		DryRun:           true,
		HTTPClient:       client,
	})
	if !errors.Is(err, localrun.ErrUnsafeModel) {
		t.Fatalf("expected ErrUnsafeModel without --allow-unsafe-code, got %v", err)
	}

	// 3. Same repo with --allow-unsafe-code passes security check in --dry-run.
	var outBuf bytes.Buffer
	err = runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "org/unsafe-vlm",
		APIURL:           "https://catalog.test",
		Host:             "127.0.0.1",
		VRAMGB:           16,
		AllowUnsafeCode:  true,
		TrustedWitnesses: pubHex,
		DryRun:           true,
		HTTPClient:       client,
		Out:              &outBuf,
		ErrOut:           &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("expected --allow-unsafe-code dry-run to succeed, got %v", err)
	}
	if !strings.Contains(outBuf.String(), "[DRY-RUN]") || !strings.Contains(outBuf.String(), "Memory budget") {
		t.Fatalf("expected dry-run summary output, got:\n%s", outBuf.String())
	}

	// 4. Native GGUF-only run on a repo with unpulled helper scripts (e.g. Unsloth MTP/graft_mtp.py)
	// AND auxiliary MTP/dflash GGUFs MUST skip auxiliary GGUFs, select the real base quant, and succeed
	// without --allow-unsafe-code while STILL blocking whole-dir Python runners (mlx_lm / vllm).
	ggufWithHelpers := map[string][]byte{
		"MTP/mtp-Model-BF16.gguf":          bytes.Repeat([]byte("m"), 256),
		"MTP/dflash-Model-Q4_K_M.gguf":     bytes.Repeat([]byte("d"), 128),
		"MTP/graft_mtp.py":                 []byte("print('helper script')"),
		"engram/set_split.py":              []byte("print('split script')"),
		"UD-Q4_K_M/Model-UD-Q4_K_M.gguf":   bytes.Repeat([]byte("w"), 4096),
		"mmproj-F16.gguf":                  bytes.Repeat([]byte("v"), 512),
	}
	ggufEntry, ggufPub := buildSignedRunCatalogFixture(t, "unsloth/HelperScripts-GGUF", ggufWithHelpers)
	ggufClient := mockRunHTTPClient(ggufEntry, ggufWithHelpers)

	var ggufOut, ggufErr bytes.Buffer
	err = runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "unsloth/HelperScripts-GGUF",
		APIURL:           "https://catalog.test",
		Host:             "127.0.0.1",
		VRAMGB:           24,
		TrustedWitnesses: ggufPub,
		DryRun:           true,
		HTTPClient:       ggufClient,
		Out:              &ggufOut,
		ErrOut:           &ggufErr,
	})
	if err != nil {
		t.Fatalf("expected GGUF-only native dry-run with unpulled helper .py to succeed, got %v", err)
	}
	if strings.Contains(ggufOut.String(), "MTP/mtp-Model-BF16.gguf") || strings.Contains(ggufOut.String(), "MTP/dflash") {
		t.Fatalf("expected auxiliary MTP/dflash GGUFs to be excluded from selection, got:\n%s", ggufOut.String())
	}
	if !strings.Contains(ggufOut.String(), "UD-Q4_K_M/Model-UD-Q4_K_M.gguf") {
		t.Fatalf("expected real base GGUF quant selected, got:\n%s", ggufOut.String())
	}
	if !strings.Contains(ggufErr.String(), "SECURITY NOTICE") {
		t.Fatalf("expected informational SECURITY NOTICE on stderr for unpulled scripts, got:\n%s", ggufErr.String())
	}

	// Same repo requested with whole-dir Python runner (mlx_lm) MUST still fail closed!
	err = runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "unsloth/HelperScripts-GGUF",
		APIURL:           "https://catalog.test",
		Host:             "127.0.0.1",
		VRAMGB:           24,
		Runner:           localrun.RunnerMLXLM,
		TrustedWitnesses: ggufPub,
		DryRun:           true,
		HTTPClient:       ggufClient,
	})
	if !errors.Is(err, localrun.ErrUnsafeModel) {
		t.Fatalf("SECURITY: whole-dir Python runner mlx_lm must fail closed on repo with .py, got %v", err)
	}
}

func TestRunVLMAutoIncludesMMProjAndRespectsNoMMProj(t *testing.T) {
	files := map[string][]byte{
		"qwen-vl-Q4_K_M.gguf": bytes.Repeat([]byte("A"), 4096),
		"qwen-vl-Q8_0.gguf":   bytes.Repeat([]byte("B"), 8192),
		"mmproj-F16.gguf":     bytes.Repeat([]byte("M"), 1024),
	}
	entry, pubHex := buildSignedRunCatalogFixture(t, "Qwen/Qwen3-VL-GGUF", files)
	client := mockRunHTTPClient(entry, files)

	// Default (--no-mmproj=false): auto-includes mmproj-F16.gguf!
	var outWith bytes.Buffer
	err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "Qwen/Qwen3-VL-GGUF",
		APIURL:           "https://catalog.test",
		VRAMGB:           16,
		Quant:            "Q4_K_M",
		Host:             "127.0.0.1",
		TrustedWitnesses: pubHex,
		DryRun:           true,
		HTTPClient:       client,
		Out:              &outWith,
		ErrOut:           &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("VLM dry-run failed: %v", err)
	}
	if !strings.Contains(outWith.String(), "mmproj-F16.gguf") || !strings.Contains(outWith.String(), "qwen-vl-Q4_K_M.gguf") {
		t.Fatalf("expected VLM dry-run to auto-include mmproj-F16.gguf and Q4_K_M, got:\n%s", outWith.String())
	}

	// With --no-mmproj: excludes mmproj-F16.gguf!
	var outNo bytes.Buffer
	err = runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "Qwen/Qwen3-VL-GGUF",
		APIURL:           "https://catalog.test",
		VRAMGB:           16,
		Quant:            "Q4_K_M",
		NoMMProj:         true,
		Host:             "127.0.0.1",
		TrustedWitnesses: pubHex,
		DryRun:           true,
		HTTPClient:       client,
		Out:              &outNo,
		ErrOut:           &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("VLM --no-mmproj dry-run failed: %v", err)
	}
	if strings.Contains(outNo.String(), "- mmproj-F16.gguf") || !strings.Contains(outNo.String(), "skipped (--no-mmproj)") {
		t.Fatalf("expected --no-mmproj to omit mmproj-F16.gguf, got:\n%s", outNo.String())
	}
}

func TestRunRefusesTamperedBytesOnDisk(t *testing.T) {
	payload := bytes.Repeat([]byte("G"), 2048)
	files := map[string][]byte{
		"model-Q4_K_M.gguf": payload,
	}
	entry, pubHex := buildSignedRunCatalogFixture(t, "Qwen/Qwen3-Tamper-GGUF", files)
	client := mockRunHTTPClient(entry, files)

	outDir := t.TempDir()
	tampered := append([]byte(nil), payload...)
	tampered[100] ^= 0xFF // Same length, flipped byte!
	if err := os.WriteFile(filepath.Join(outDir, "model-Q4_K_M.gguf"), tampered, 0o644); err != nil {
		t.Fatal(err)
	}

	err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "Qwen/Qwen3-Tamper-GGUF",
		APIURL:           "https://catalog.test",
		OutDir:           outDir,
		VRAMGB:           16,
		Quant:            "Q4_K_M",
		Runner:           localrun.RunnerLlamaServer,
		BinaryPath:       "/nonexistent-should-never-run",
		Host:             "127.0.0.1",
		TrustedWitnesses: pubHex,
		HTTPClient:       client,
		Out:              &bytes.Buffer{},
		ErrOut:           &bytes.Buffer{},
	})
	if !errors.Is(err, localrun.ErrVerificationFailed) {
		t.Fatalf("expected ErrVerificationFailed on tampered on-disk file, got %v", err)
	}
}

func TestRunPullsVerifiesLaunchesAndCleanlyStopsProcessGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell mock script test runs on unix")
	}

	files := map[string][]byte{
		"demo-Q4_K_M.gguf": bytes.Repeat([]byte("W"), 4096),
		"mmproj-F16.gguf":  bytes.Repeat([]byte("V"), 1024),
	}
	entry, pubHex := buildSignedRunCatalogFixture(t, "Qwen/Qwen3-MockRun-GGUF", files)
	client := mockRunHTTPClient(entry, files)

	// Create a mock llama-server executable that prints its args, touches a ready marker, and waits for SIGTERM.
	readyFile := filepath.Join(t.TempDir(), "ready")
	mockBin := filepath.Join(t.TempDir(), "mock-llama-server")
	script := fmt.Sprintf("#!/bin/sh\necho \"MOCK_ARGS:$*\"\ntouch %q\ntrap 'exit 0' TERM INT\nsleep 30\n", readyFile)
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	outDir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(readyFile); err == nil {
				time.Sleep(150 * time.Millisecond)
				cancel()
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		cancel()
	}()

	var outBuf bytes.Buffer
	err := runVerifiedLocalModel(ctx, runCommandOptions{
		RepoID:           "Qwen/Qwen3-MockRun-GGUF",
		APIURL:           "https://catalog.test",
		OutDir:           outDir,
		VRAMGB:           16,
		Quant:            "Q4_K_M",
		Runner:           localrun.RunnerLlamaServer,
		BinaryPath:       mockBin,
		Host:             "127.0.0.1",
		Port:             0, // auto free loopback port
		TrustedWitnesses: pubHex,
		HTTPClient:       client,
		Out:              &outBuf,
		ErrOut:           &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("runVerifiedLocalModel failed: %v\noutput:\n%s", err, outBuf.String())
	}

	out := outBuf.String()
	for _, want := range []string{"launched llama-server", "MOCK_ARGS:", "--model", "demo-Q4_K_M.gguf", "--mmproj", "mmproj-F16.gguf", "--host 127.0.0.1", "stopping llama-server"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in run output, got:\n%s", want, out)
		}
	}
}

func TestSelectRunFilesExpandsSplitGGUFSiblingsAndFailsClosedIfMissing(t *testing.T) {
	m := &manifest.Manifest{
		RepoID: "org/split-run",
		Files: []manifest.FileEntry{
			{Path: "Q4_K_M/m-Q4_K_M-00001-of-00003.gguf", SizeBytes: 100},
			{Path: "Q4_K_M/m-Q4_K_M-00002-of-00003.gguf", SizeBytes: 100},
			{Path: "Q4_K_M/m-Q4_K_M-00003-of-00003.gguf", SizeBytes: 100},
		},
	}
	sel, _, err := selectRunFiles(m, hwfit.RecommendForManifest(m, 16), []string{"Q4_K_M/m-Q4_K_M-00001-of-00003.gguf"}, "", 16, true)
	if err != nil {
		t.Fatalf("selectRunFiles split expansion failed: %v", err)
	}
	if len(sel) != 3 {
		t.Fatalf("expected all 3 sibling shards expanded, got %v", sel)
	}

	incomplete := &manifest.Manifest{
		RepoID: "org/split-run-missing",
		Files: []manifest.FileEntry{
			{Path: "Q4_K_M/m-Q4_K_M-00001-of-00003.gguf", SizeBytes: 100},
			{Path: "Q4_K_M/m-Q4_K_M-00003-of-00003.gguf", SizeBytes: 100},
		},
	}
	if _, _, err := selectRunFiles(incomplete, hwfit.RecommendForManifest(incomplete, 16), []string{"Q4_K_M/m-Q4_K_M-00001-of-00003.gguf"}, "", 16, true); !errors.Is(err, localrun.ErrVerificationFailed) {
		t.Fatalf("SECURITY: missing sibling shard must fail closed with ErrVerificationFailed, got %v", err)
	}
}

func TestRunStreamsLogsPast200LinesWithoutFreezing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX stub script test runs on unix")
	}
	files := map[string][]byte{
		"demo-Q4_K_M.gguf": bytes.Repeat([]byte("W"), 1024),
	}
	entry, pubHex := buildSignedRunCatalogFixture(t, "Qwen/Qwen3-LogStream-GGUF", files)
	client := mockRunHTTPClient(entry, files)

	// Emit 260 lines in two bursts (210 lines, brief pause so ring fills past 200, then 50 more lines).
	mockBin := filepath.Join(t.TempDir(), "mock-noisy-runner")
	script := `#!/bin/sh
i=1
while [ "$i" -le 210 ]; do
  echo "STREAM_LINE_$i"
  i=$((i + 1))
done
sleep 0.25
while [ "$i" -le 260 ]; do
  echo "STREAM_LINE_$i"
  i=$((i + 1))
done
exit 0
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	var outBuf bytes.Buffer
	err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "Qwen/Qwen3-LogStream-GGUF",
		APIURL:           "https://catalog.test",
		OutDir:           t.TempDir(),
		VRAMGB:           16,
		Quant:            "Q4_K_M",
		Runner:           localrun.RunnerLlamaServer,
		BinaryPath:       mockBin,
		Host:             "127.0.0.1",
		TrustedWitnesses: pubHex,
		HTTPClient:       client,
		Out:              &outBuf,
		ErrOut:           &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("runVerifiedLocalModel failed: %v", err)
	}
	out := outBuf.String()
	for _, want := range []string{"STREAM_LINE_205", "STREAM_LINE_230", "STREAM_LINE_260"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log streaming froze after 200 lines — missing %q in output", want)
		}
	}
}

func TestPullSelectedFilesForRunP2PStagesCleanlyWithoutPollutingLocalDir(t *testing.T) {
	origMetaClient := runP2PMetaHTTPClient
	origDownloadFn := runP2PSelectiveDownloadFn
	t.Cleanup(func() {
		runP2PMetaHTTPClient = origMetaClient
		runP2PSelectiveDownloadFn = origDownloadFn
	})

	runP2PMetaHTTPClient = &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}),
	}

	parentDir := t.TempDir()
	localDir := filepath.Join(parentDir, "Qwen--Qwen3-Rescued-GGUF")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realLocal, _ := filepath.EvalSymlinks(localDir)

	var observedStageDir string
	runP2PSelectiveDownloadFn = func(
		_ context.Context,
		stageDir string,
		_ []byte,
		_ *catalog.Entry,
		wantSet map[string]bool,
		_ io.Writer,
	) (string, error) {
		observedStageDir = stageDir
		if stageDir == localDir || stageDir == realLocal {
			t.Fatalf("P2P staging must not use localDir directly: stageDir=%s", stageDir)
		}
		if filepath.Dir(stageDir) != realLocal && filepath.Dir(stageDir) != localDir {
			t.Fatalf("P2P staging dir must be inside localDir on the same volume: stageDir=%s localDir=%s", stageDir, localDir)
		}
		if !strings.HasPrefix(filepath.Base(stageDir), ".openface-run-p2p-") {
			t.Fatalf("unexpected P2P staging dir name: %s", filepath.Base(stageDir))
		}
		// Spin up and close a real p2p.Engine inside stageDir to create actual .torrent.db artifacts.
		eng, err := p2p.NewEngine(p2p.Config{
			DataDir:         stageDir,
			ListenPort:      0,
			Seed:            false,
			DisableDHT:      true,
			DisableWebSeeds: true,
		})
		if err != nil {
			return "", err
		}
		eng.Close()

		// Also plant typical P2P state and .pad artifacts alongside nested selected files.
		_ = os.WriteFile(filepath.Join(stageDir, ".torrent.db"), []byte("sqlite-db"), 0o644)
		_ = os.MkdirAll(filepath.Join(stageDir, ".pad"), 0o755)
		_ = os.WriteFile(filepath.Join(stageDir, ".pad", "1-245759"), []byte("pad"), 0o644)

		torName := "Qwen--Qwen3-Rescued-GGUF@abcdef123456"
		if err := os.MkdirAll(filepath.Join(stageDir, torName, "vision"), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(stageDir, torName, "model-Q4_K_M.gguf"), []byte("verified-gguf"), 0o644); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(stageDir, torName, "vision", "mmproj-F16.gguf"), []byte("verified-mmproj"), 0o644); err != nil {
			return "", err
		}
		_ = os.WriteFile(filepath.Join(stageDir, torName, "unselected-Q8_0.gguf"), []byte("unselected"), 0o644)
		if !wantSet["model-Q4_K_M.gguf"] || !wantSet["vision/mmproj-F16.gguf"] {
			t.Fatalf("unexpected wantSet: %+v", wantSet)
		}
		return torName, nil
	}

	entry := &catalog.Entry{
		HasTorrentBlob: true,
		UpstreamStatus: catalog.UpstreamDeleted,
		Manifest: manifest.Manifest{
			RepoID:     "Qwen/Qwen3-Rescued-GGUF",
			RepoType:   "model",
			InfoHashV2: strings.Repeat("5", 64),
			MagnetURI:  "magnet:?xt=urn:btmh:1220" + strings.Repeat("5", 64),
		},
	}

	err := pullSelectedFilesForRun(
		context.Background(),
		entry,
		"https://catalog.test",
		localDir,
		[]string{"model-Q4_K_M.gguf", "vision/mmproj-F16.gguf"},
		"",
		nil,
		&bytes.Buffer{},
	)
	if err != nil {
		t.Fatalf("pullSelectedFilesForRun P2P failed: %v", err)
	}

	// Stage dir MUST be cleaned up completely.
	if _, statErr := os.Stat(observedStageDir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected temporary stageDir %s to be removed, statErr=%v", observedStageDir, statErr)
	}

	// Selected files MUST exist in localDir with intact bytes.
	gotModel, err := os.ReadFile(filepath.Join(localDir, "model-Q4_K_M.gguf"))
	if err != nil || string(gotModel) != "verified-gguf" {
		t.Fatalf("expected moved model-Q4_K_M.gguf, got %q err=%v", string(gotModel), err)
	}
	gotMM, err := os.ReadFile(filepath.Join(localDir, "vision", "mmproj-F16.gguf"))
	if err != nil || string(gotMM) != "verified-mmproj" {
		t.Fatalf("expected moved vision/mmproj-F16.gguf, got %q err=%v", string(gotMM), err)
	}

	// localDir MUST contain ZERO .torrent.db, .pad, or unselected artifacts!
	var found []string
	_ = filepath.WalkDir(localDir, func(p string, d os.DirEntry, wErr error) error {
		if wErr != nil || p == localDir {
			return wErr
		}
		rel, _ := filepath.Rel(localDir, p)
		norm := filepath.ToSlash(rel)
		if strings.Contains(norm, ".torrent") || norm == ".pad" || strings.HasPrefix(norm, ".pad/") || strings.Contains(norm, "unselected") {
			t.Fatalf("P2P staging polluted localDir with artifact %q", norm)
		}
		if !d.IsDir() {
			found = append(found, norm)
		}
		return nil
	})
	if len(found) != 2 {
		t.Fatalf("expected exactly 2 clean files in localDir, got %v", found)
	}

	// Also verify flat fallback (stageDir/<rel>) works cleanly when torName dir is absent.
	flatLocal := filepath.Join(t.TempDir(), "flat-model")
	runP2PSelectiveDownloadFn = func(_ context.Context, stageDir string, _ []byte, _ *catalog.Entry, _ map[string]bool, _ io.Writer) (string, error) {
		_ = os.WriteFile(filepath.Join(stageDir, ".torrent.db"), []byte("db"), 0o644)
		if err := os.WriteFile(filepath.Join(stageDir, "single.gguf"), []byte("flat-gguf"), 0o644); err != nil {
			return "", err
		}
		return "single.gguf", nil
	}
	if err := pullSelectedFilesForRun(context.Background(), entry, "https://catalog.test", flatLocal, []string{"single.gguf"}, "", nil, &bytes.Buffer{}); err != nil {
		t.Fatalf("flat fallback P2P pull failed: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(flatLocal, "single.gguf")); err != nil || string(b) != "flat-gguf" {
		t.Fatalf("expected flat-gguf in flatLocal, got %q err=%v", string(b), err)
	}
	if _, err := os.Stat(filepath.Join(flatLocal, ".torrent.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("flat fallback polluted flatLocal with .torrent.db")
	}
}

func TestPullSelectedFilesForRunP2PReadOnlyParentDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX read-only parent directory mode test requires Unix")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses 0555 directory permissions")
	}

	origMetaClient := runP2PMetaHTTPClient
	origDownloadFn := runP2PSelectiveDownloadFn
	t.Cleanup(func() {
		runP2PMetaHTTPClient = origMetaClient
		runP2PSelectiveDownloadFn = origDownloadFn
	})

	runP2PMetaHTTPClient = &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}),
	}

	roParent := filepath.Join(t.TempDir(), "ro-mount")
	localDir := filepath.Join(roParent, "models")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roParent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(roParent, 0o755)
	})

	realLocal, err := filepath.EvalSymlinks(localDir)
	if err != nil {
		t.Fatal(err)
	}

	var observedStageDir string
	runP2PSelectiveDownloadFn = func(
		_ context.Context,
		stageDir string,
		_ []byte,
		_ *catalog.Entry,
		_ map[string]bool,
		_ io.Writer,
	) (string, error) {
		observedStageDir = stageDir
		if filepath.Dir(stageDir) != realLocal {
			t.Fatalf("expected stageDir inside %s, got %s", realLocal, stageDir)
		}
		if err := os.WriteFile(filepath.Join(stageDir, ".torrent.db"), []byte("db"), 0o644); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(stageDir, "model-Q4_K_M.gguf"), []byte("ro-parent-gguf"), 0o644); err != nil {
			return "", err
		}
		return "", nil
	}

	entry := &catalog.Entry{
		HasTorrentBlob: true,
		UpstreamStatus: catalog.UpstreamDeleted,
		Manifest: manifest.Manifest{
			RepoID:     "Qwen/Qwen3-Rescued-GGUF",
			RepoType:   "model",
			InfoHashV2: strings.Repeat("6", 64),
			MagnetURI:  "magnet:?xt=urn:btmh:1220" + strings.Repeat("6", 64),
		},
	}

	if err := pullSelectedFilesForRun(
		context.Background(),
		entry,
		"https://catalog.test",
		localDir,
		[]string{"model-Q4_K_M.gguf"},
		"",
		nil,
		&bytes.Buffer{},
	); err != nil {
		t.Fatalf("pullSelectedFilesForRun failed with read-only parent dir: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(localDir, "model-Q4_K_M.gguf"))
	if err != nil || string(got) != "ro-parent-gguf" {
		t.Fatalf("expected moved model-Q4_K_M.gguf, got %q err=%v", string(got), err)
	}
	if _, statErr := os.Stat(observedStageDir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected stageDir %s to be cleaned up, statErr=%v", observedStageDir, statErr)
	}
	entries, err := os.ReadDir(localDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".openface-run-p2p-") {
			t.Fatalf("leftover staging directory found in localDir: %s", e.Name())
		}
	}
}

func TestShouldWireRunStdinInteractiveLlamaCLIOnly(t *testing.T) {
	m := &manifest.Manifest{RepoID: "Qwen/Qwen3-0.6B-GGUF"}
	sel := []string{"model-Q4_K_M.gguf"}

	if !shouldWireRunStdin(localrun.RunnerLlamaCLI, m, sel, nil) {
		t.Fatal("expected explicit RunnerLlamaCLI to wire stdin")
	}
	for _, nonCLI := range []localrun.RunnerKind{localrun.RunnerLlamaServer, localrun.RunnerMLXLM, localrun.RunnerOllama, localrun.RunnerVLLM} {
		if shouldWireRunStdin(nonCLI, m, sel, nil) {
			t.Fatalf("runner %q must NOT wire interactive stdin", nonCLI)
		}
	}
	// RunnerAuto with only llama-cli installed wires stdin; when llama-server is also installed it does not.
	if !shouldWireRunStdin(localrun.RunnerAuto, m, sel, []localrun.RunnerInfo{
		{Kind: localrun.RunnerLlamaCLI, Available: true},
	}) {
		t.Fatal("expected RunnerAuto selecting llama-cli to wire stdin")
	}
	if shouldWireRunStdin(localrun.RunnerAuto, m, sel, []localrun.RunnerInfo{
		{Kind: localrun.RunnerLlamaServer, Available: true},
		{Kind: localrun.RunnerLlamaCLI, Available: true},
	}) {
		t.Fatal("expected RunnerAuto selecting llama-server NOT to wire stdin")
	}
}

func TestRunInteractiveLlamaCLIStreamsDirectlyWithoutDuplicateFlush(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub test runs on unix")
	}

	files := map[string][]byte{
		"chat-Q4_K_M.gguf": bytes.Repeat([]byte("G"), 2048),
	}
	entry, pubHex := buildSignedRunCatalogFixture(t, "Qwen/Qwen3-InteractiveCLI-GGUF", files)
	client := mockRunHTTPClient(entry, files)

	mockBin := filepath.Join(t.TempDir(), "mock-llama-cli")
	script := "#!/bin/sh\nprintf 'PROMPT> '\nIFS= read -r user_msg\nprintf 'REPLY:%s' \"$user_msg\"\n"
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	var outBuf, errBuf bytes.Buffer
	err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "Qwen/Qwen3-InteractiveCLI-GGUF",
		APIURL:           "https://catalog.test",
		OutDir:           t.TempDir(),
		VRAMGB:           16,
		Quant:            "Q4_K_M",
		Runner:           localrun.RunnerLlamaCLI,
		BinaryPath:       mockBin,
		Host:             "127.0.0.1",
		TrustedWitnesses: pubHex,
		HTTPClient:       client,
		Stdin:            strings.NewReader("hello-openface\n"),
		Out:              &outBuf,
		ErrOut:           &errBuf,
	})
	if err != nil {
		t.Fatalf("runVerifiedLocalModel(llama-cli) failed: %v\nout=%s\nerr=%s", err, outBuf.String(), errBuf.String())
	}
	got := outBuf.String()
	if !strings.Contains(got, "PROMPT> ") || !strings.Contains(got, "REPLY:hello-openface") {
		t.Fatalf("expected direct unbuffered interactive prompt & reply in output, got:\n%s", got)
	}
	if strings.Count(got, "REPLY:hello-openface") != 1 {
		t.Fatalf("interactive output must NOT be duplicated by log-ring flushLogs, got:\n%s", got)
	}
}

func TestRunPersistsVerifiedManifestAtomicallyAndLocalModelsDiscoversIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub test runs on unix")
	}

	files := map[string][]byte{
		"demo-Q4_K_M.gguf": bytes.Repeat([]byte("Q"), 2048),
	}
	entry, pubHex := buildSignedRunCatalogFixture(t, "Qwen/Qwen3-0.6B-GGUF", files)
	client := mockRunHTTPClient(entry, files)

	mockBin := filepath.Join(t.TempDir(), "mock-llama-server")
	if err := os.WriteFile(mockBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	modelsRoot := filepath.Join(t.TempDir(), "models")
	outDir := filepath.Join(modelsRoot, "Qwen--Qwen3-0.6B-GGUF")

	// 1. Dry-run MUST NOT create localDir or persist a manifest.
	if err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "Qwen/Qwen3-0.6B-GGUF",
		APIURL:           "https://catalog.test",
		OutDir:           outDir,
		VRAMGB:           16,
		Quant:            "Q4_K_M",
		Runner:           localrun.RunnerLlamaServer,
		BinaryPath:       mockBin,
		Host:             "127.0.0.1",
		TrustedWitnesses: pubHex,
		DryRun:           true,
		HTTPClient:       client,
		Out:              &bytes.Buffer{},
		ErrOut:           &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if _, err := os.Stat(outDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run must not create outDir/manifest, stat err=%v", err)
	}

	// 2. Real run pulls, verifies, launches, and atomically persists <canonicalName>.manifest.v1.json (0644).
	if err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "Qwen/Qwen3-0.6B-GGUF",
		APIURL:           "https://catalog.test",
		OutDir:           outDir,
		VRAMGB:           16,
		Quant:            "Q4_K_M",
		Runner:           localrun.RunnerLlamaServer,
		BinaryPath:       mockBin,
		Host:             "127.0.0.1",
		TrustedWitnesses: pubHex,
		HTTPClient:       client,
		Out:              &bytes.Buffer{},
		ErrOut:           &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("runVerifiedLocalModel failed: %v", err)
	}

	canonName := torrentpack.CanonicalSubsetName(entry.Manifest.RepoID, entry.Manifest.Subset, entry.Manifest.Revision)
	manifestPath := filepath.Join(outDir, canonName+".manifest.v1.json")
	fi, err := os.Lstat(manifestPath)
	if err != nil {
		t.Fatalf("expected persisted manifest at %s, err=%v", manifestPath, err)
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o644 {
		t.Fatalf("expected regular 0644 manifest file, got mode=%v", fi.Mode())
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var persisted manifest.Manifest
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatalf("persisted manifest invalid JSON: %v", err)
	}
	if persisted.RepoID != entry.Manifest.RepoID || persisted.InfoHashV2 != entry.Manifest.InfoHashV2 || len(persisted.Attestations) == 0 {
		t.Fatalf("persisted manifest mismatch: got %+v", persisted)
	}

	// 3. localmodels.Scan discovers exact RepoID and Verified=true from the persisted manifest!
	scanned, err := localmodels.Scan(context.Background(), localmodels.ScanOptions{
		OpenFaceDirs:    []string{modelsRoot},
		DisableDefaults: true,
	})
	if err != nil {
		t.Fatalf("localmodels.Scan failed: %v", err)
	}
	if len(scanned) != 1 || scanned[0].RepoID != "Qwen/Qwen3-0.6B-GGUF" || !scanned[0].Verified {
		t.Fatalf("expected localmodels.Scan to find verified Qwen/Qwen3-0.6B-GGUF, got %+v", scanned)
	}

	// 4. Re-running when a matching manifest is already present skips rewriting (preserves mtime & count).
	oldTime := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(manifestPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "Qwen/Qwen3-0.6B-GGUF",
		APIURL:           "https://catalog.test",
		OutDir:           outDir,
		VRAMGB:           16,
		Quant:            "Q4_K_M",
		Runner:           localrun.RunnerLlamaServer,
		BinaryPath:       mockBin,
		Host:             "127.0.0.1",
		TrustedWitnesses: pubHex,
		HTTPClient:       client,
		Out:              &bytes.Buffer{},
		ErrOut:           &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("second runVerifiedLocalModel failed: %v", err)
	}
	fiAfter, err := os.Lstat(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !fiAfter.ModTime().Equal(oldTime) {
		t.Fatalf("expected existing matching manifest not to be rewritten; before=%v after=%v", oldTime, fiAfter.ModTime())
	}

	// 5. Tampered files MUST NOT persist a manifest.
	tamperDir := filepath.Join(t.TempDir(), "tampered")
	if err := os.MkdirAll(tamperDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Repeat([]byte("X"), 2048)
	if err := os.WriteFile(filepath.Join(tamperDir, "demo-Q4_K_M.gguf"), tampered, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "Qwen/Qwen3-0.6B-GGUF",
		APIURL:           "https://catalog.test",
		OutDir:           tamperDir,
		VRAMGB:           16,
		Quant:            "Q4_K_M",
		Runner:           localrun.RunnerLlamaServer,
		BinaryPath:       mockBin,
		Host:             "127.0.0.1",
		TrustedWitnesses: pubHex,
		HTTPClient:       client,
		Out:              &bytes.Buffer{},
		ErrOut:           &bytes.Buffer{},
	}); !errors.Is(err, localrun.ErrVerificationFailed) {
		t.Fatalf("expected ErrVerificationFailed on tampered file, got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(tamperDir, canonName+".manifest.v1.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("SECURITY: tampered directory must NOT get a persisted manifest, err=%v", err)
	}

	// 6. persistVerifiedRunManifest refuses a pre-existing symlink at target manifest path.
	symDir := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim.json")
	_ = os.WriteFile(victim, []byte("precious"), 0o600)
	if err := os.Symlink(victim, filepath.Join(symDir, canonName+".manifest.v1.json")); err != nil {
		t.Fatal(err)
	}
	if err := persistVerifiedRunManifest(symDir, &entry.Manifest); err == nil {
		t.Fatal("SECURITY: expected persistVerifiedRunManifest to refuse symlink target")
	}
	if got, _ := os.ReadFile(victim); string(got) != "precious" {
		t.Fatalf("SECURITY: symlink victim was modified: %q", string(got))
	}
}

type uncomparableTestWriter struct {
	fn func([]byte) (int, error)
}

func (u uncomparableTestWriter) Write(p []byte) (int, error) { return u.fn(p) }

func TestWrapInteractiveStreamsAndSharedBufferRaceFree(t *testing.T) {
	// 1. Direct unit tests on wrapInteractiveStreams.
	var shared bytes.Buffer
	wOut, wErr := wrapInteractiveStreams(&shared, &shared)
	swOut, ok1 := wOut.(*syncWriter)
	swErr, ok2 := wErr.(*syncWriter)
	if !ok1 || !ok2 || swOut != swErr {
		t.Fatalf("expected shared non-file buffer to wrap with the EXACT same *syncWriter, got %p vs %p", wOut, wErr)
	}

	var sepA, sepB bytes.Buffer
	sOut, sErr := wrapInteractiveStreams(&sepA, &sepB)
	if sOut.(*syncWriter) == sErr.(*syncWriter) {
		t.Fatal("expected distinct buffers to get distinct *syncWriter wrappers")
	}

	// Raw *os.File pass-through preserved unchanged.
	fOut, fErr := wrapInteractiveStreams(os.Stdout, os.Stderr)
	if fOut != os.Stdout || fErr != os.Stderr {
		t.Fatal("expected raw *os.File streams to pass through unwrapped")
	}
	fSame1, fSame2 := wrapInteractiveStreams(os.Stdout, os.Stdout)
	if fSame1 != os.Stdout || fSame2 != os.Stdout {
		t.Fatal("expected identical *os.File streams to pass through unwrapped")
	}

	// Uncomparable writer values must NEVER panic during equality check.
	u1 := uncomparableTestWriter{fn: func(p []byte) (int, error) { return len(p), nil }}
	u2 := uncomparableTestWriter{fn: func(p []byte) (int, error) { return len(p), nil }}
	uOut, uErr := wrapInteractiveStreams(u1, u2)
	if uOut == nil || uErr == nil {
		t.Fatal("expected uncomparable writers to wrap cleanly without panic")
	}

	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub test runs on unix")
	}

	// 2. End-to-end interactive run sharing a single &bytes.Buffer{} for Out & ErrOut under -race
	//    while child blasts concurrent stdout + stderr writes.
	files := map[string][]byte{
		"chat-Q4_K_M.gguf": bytes.Repeat([]byte("R"), 2048),
	}
	entry, pubHex := buildSignedRunCatalogFixture(t, "Qwen/Qwen3-SharedBuf-GGUF", files)
	client := mockRunHTTPClient(entry, files)

	mockBin := filepath.Join(t.TempDir(), "mock-llama-cli-noisy")
	script := `#!/bin/sh
(
  i=0
  while [ "$i" -lt 40 ]; do
    printf 'STDOUT_%d\n' "$i"
    i=$((i + 1))
  done
) &
(
  j=0
  while [ "$j" -lt 40 ]; do
    printf 'STDERR_%d\n' "$j" >&2
    j=$((j + 1))
  done
) &
wait
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	var combined bytes.Buffer
	err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "Qwen/Qwen3-SharedBuf-GGUF",
		APIURL:           "https://catalog.test",
		OutDir:           t.TempDir(),
		VRAMGB:           16,
		Quant:            "Q4_K_M",
		Runner:           localrun.RunnerLlamaCLI,
		BinaryPath:       mockBin,
		Host:             "127.0.0.1",
		TrustedWitnesses: pubHex,
		HTTPClient:       client,
		Stdin:            strings.NewReader(""),
		Out:              &combined,
		ErrOut:           &combined,
	})
	if err != nil {
		t.Fatalf("interactive run with shared Out/ErrOut buffer failed: %v", err)
	}
	got := combined.String()
	if !strings.Contains(got, "STDOUT_39") || !strings.Contains(got, "STDERR_39") {
		t.Fatalf("expected both stdout and stderr in shared buffer, got:\n%s", got)
	}
}

func TestShouldWireRunStdinMLXTagAndNPZDetection(t *testing.T) {
	origGOOS, origGOARCH := runCurrentGOOS, runCurrentGOARCH
	t.Cleanup(func() {
		runCurrentGOOS = origGOOS
		runCurrentGOARCH = origGOARCH
	})

	mlxInstalled := []localrun.RunnerInfo{
		{Kind: localrun.RunnerMLXLM, Available: true},
		{Kind: localrun.RunnerLlamaCLI, Available: true},
	}
	vllmInstalled := []localrun.RunnerInfo{
		{Kind: localrun.RunnerVLLM, Available: true},
		{Kind: localrun.RunnerLlamaCLI, Available: true},
	}
	sel := []string{"model-Q4_K_M.gguf"}

	mlxManifests := []struct {
		name string
		m    *manifest.Manifest
	}{
		{
			name: "mlx_tag_only",
			m: &manifest.Manifest{
				RepoID: "org/custom-hybrid-model",
				Tags:   []string{"safetensors", "MLX"},
				Files:  []manifest.FileEntry{{Path: "model-Q4_K_M.gguf"}},
			},
		},
		{
			name: "npz_file_only",
			m: &manifest.Manifest{
				RepoID: "org/custom-npz-model",
				Files: []manifest.FileEntry{
					{Path: "weights.npz"},
					{Path: "model-Q4_K_M.gguf"},
				},
			},
		},
		{
			name: "mlx_suffix_repo",
			m: &manifest.Manifest{
				RepoID: "org/qwen3_mlx",
				Files:  []manifest.FileEntry{{Path: "model-Q4_K_M.gguf"}},
			},
		},
	}

	// On Apple Silicon (darwin/arm64), MLX manifests with mlx_lm or vllm installed select
	// a server runner (NOT interactive llama-cli), matching localrun.Manager.Start 100%.
	runCurrentGOOS = "darwin"
	runCurrentGOARCH = "arm64"
	for _, tc := range mlxManifests {
		if !localrun.IsMLXManifest(tc.m) {
			t.Fatalf("%s: expected localrun.IsMLXManifest == true", tc.name)
		}
		if shouldWireRunStdin(localrun.RunnerAuto, tc.m, sel, mlxInstalled) {
			t.Fatalf("%s: expected non-interactive (false) on darwin/arm64 when mlx_lm is installed", tc.name)
		}
		if shouldWireRunStdin(localrun.RunnerAuto, tc.m, sel, vllmInstalled) {
			t.Fatalf("%s: expected non-interactive (false) on darwin/arm64 when vllm is installed", tc.name)
		}
		// Without mlx_lm or vllm (only llama-cli installed), GGUF still falls back to interactive llama-cli.
		if !shouldWireRunStdin(localrun.RunnerAuto, tc.m, sel, []localrun.RunnerInfo{{Kind: localrun.RunnerLlamaCLI, Available: true}}) {
			t.Fatalf("%s: expected interactive (true) when only llama-cli is installed", tc.name)
		}
	}

	// Non-MLX manifest on darwin/arm64 with GGUF + only mlx_lm & llama-cli still selects interactive llama-cli.
	nonMLX := &manifest.Manifest{
		RepoID: "Qwen/Qwen3-0.6B-GGUF",
		Tags:   []string{"gguf"},
		Files:  []manifest.FileEntry{{Path: "model-Q4_K_M.gguf"}},
	}
	if localrun.IsMLXManifest(nonMLX) {
		t.Fatal("expected non-MLX manifest to return IsMLXManifest == false")
	}
	if !shouldWireRunStdin(localrun.RunnerAuto, nonMLX, sel, mlxInstalled) {
		t.Fatal("expected non-MLX GGUF manifest to wire stdin when only mlx_lm + llama-cli are installed")
	}

	// On non-Apple-Silicon (linux/amd64), GGUF takes precedence over MLX so llama-cli is chosen.
	runCurrentGOOS = "linux"
	runCurrentGOARCH = "amd64"
	for _, tc := range mlxManifests {
		if !shouldWireRunStdin(localrun.RunnerAuto, tc.m, sel, mlxInstalled) {
			t.Fatalf("%s: expected interactive llama-cli on linux/amd64 for GGUF selection", tc.name)
		}
	}
}

func TestIsSIGINTExitAndInteractiveSIGINTCleanReturn(t *testing.T) {
	if isSIGINTExit(nil) {
		t.Fatal("isSIGINTExit(nil) must be false")
	}
	if isSIGINTExit(errors.New("plain error")) {
		t.Fatal("isSIGINTExit(plain error) must be false")
	}
	if runtime.GOOS == "windows" {
		t.Skip("POSIX SIGINT wait-status test runs on unix")
	}

	if err := exec.Command("/bin/sh", "-c", "exit 1").Run(); err == nil || isSIGINTExit(err) {
		t.Fatalf("exit 1 must not be treated as SIGINT exit (err=%v)", err)
	}
	if err := exec.Command("/bin/sh", "-c", "kill -TERM $$").Run(); err == nil || isSIGINTExit(err) {
		t.Fatalf("SIGTERM must not be treated as SIGINT exit (err=%v)", err)
	}
	sigintErr := exec.Command("/bin/sh", "-c", "kill -INT $$").Run()
	if sigintErr == nil {
		t.Fatal("expected child killed by SIGINT to return non-nil error")
	}
	if !isSIGINTExit(sigintErr) {
		t.Fatalf("expected isSIGINTExit == true for SIGINT child exit, got err=%v", sigintErr)
	}
	if !isSIGINTExit(fmt.Errorf("wrapped: %w", sigintErr)) {
		t.Fatalf("expected isSIGINTExit == true for wrapped SIGINT exit error")
	}

	// End-to-end interactive llama-cli exiting via SIGINT while parent ctx is still uncanceled
	// MUST return nil (exit 0) instead of racing ctx.Err() and returning exit 1.
	files := map[string][]byte{
		"chat-Q4_K_M.gguf": bytes.Repeat([]byte("I"), 2048),
	}
	entry, pubHex := buildSignedRunCatalogFixture(t, "Qwen/Qwen3-SIGINT-GGUF", files)
	client := mockRunHTTPClient(entry, files)

	mockSIGINT := filepath.Join(t.TempDir(), "mock-llama-cli-sigint")
	if err := os.WriteFile(mockSIGINT, []byte("#!/bin/sh\nkill -INT $$\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	outDir := t.TempDir()
	if err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "Qwen/Qwen3-SIGINT-GGUF",
		APIURL:           "https://catalog.test",
		OutDir:           outDir,
		VRAMGB:           16,
		Quant:            "Q4_K_M",
		Runner:           localrun.RunnerLlamaCLI,
		BinaryPath:       mockSIGINT,
		Host:             "127.0.0.1",
		TrustedWitnesses: pubHex,
		HTTPClient:       client,
		Stdin:            strings.NewReader(""),
		Out:              &bytes.Buffer{},
		ErrOut:           &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("expected interactive SIGINT exit to return nil, got %v", err)
	}

	// Non-SIGINT exit (exit 1) MUST still return an error.
	mockFail := filepath.Join(t.TempDir(), "mock-llama-cli-fail")
	if err := os.WriteFile(mockFail, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		RepoID:           "Qwen/Qwen3-SIGINT-GGUF",
		APIURL:           "https://catalog.test",
		OutDir:           outDir,
		VRAMGB:           16,
		Quant:            "Q4_K_M",
		Runner:           localrun.RunnerLlamaCLI,
		BinaryPath:       mockFail,
		Host:             "127.0.0.1",
		TrustedWitnesses: pubHex,
		HTTPClient:       client,
		Stdin:            strings.NewReader(""),
		Out:              &bytes.Buffer{},
		ErrOut:           &bytes.Buffer{},
	}); err == nil {
		t.Fatal("expected non-SIGINT exit 1 from interactive llama-cli to return an error")
	}
}

func TestParseContextSize(t *testing.T) {
	cases := []struct {
		raw  string
		want int
	}{
		{"", 0},
		{"0", 0},
		{"8192", 8192},
		{"262144", 262144},
		{"256k", 262144},
		{"128K", 131072},
		{"64k", 65536},
		{"1m", 1048576},
	}
	for _, tc := range cases {
		got, err := parseContextSize(tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("parseContextSize(%q) = (%d, %v), want (%d, nil)", tc.raw, got, err, tc.want)
		}
	}
	for _, bad := range []string{"-1", "0k", "abc", "999999999", "64m"} {
		if _, err := parseContextSize(bad); err == nil {
			t.Fatalf("expected parseContextSize(%q) to fail", bad)
		}
	}
}

func TestRunFamilyResolutionCompoundQuantAndZeroCopySeeding(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake runner test skipped on Windows")
	}
	// Create a shared witness key signing 3 family repos (base safetensors, bartowski GGUF, GSQ-RCO GGUF).
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	makePackedEntry := func(repoID string, files map[string][]byte) (catalog.Entry, []byte) {
		stage := t.TempDir()
		var mFiles []manifest.FileEntry
		var total int64
		for rel, body := range files {
			p := filepath.Join(stage, filepath.FromSlash(rel))
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			_ = os.WriteFile(p, body, 0o644)
			sum := sha256.Sum256(body)
			mFiles = append(mFiles, manifest.FileEntry{
				Path:      rel,
				SizeBytes: int64(len(body)),
				SHA256:    hex.EncodeToString(sum[:]),
			})
			total += int64(len(body))
		}
		packed, pErr := torrentpack.PackDirectory(stage, torrentpack.PackOptions{
			Name: strings.ReplaceAll(repoID, "/", "--") + "@rev123456789",
		})
		if pErr != nil {
			t.Fatal(pErr)
		}
		m := manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         repoID,
			RepoType:       "model",
			Revision:       "rev1234567890000000000000000000000000000",
			InfoHashV1:     packed.InfoHashV1,
			InfoHashV2:     packed.InfoHashV2,
			WebSeeds:       []string{"https://catalog.test/files"},
			TotalSizeBytes: total,
			PieceLength:    packed.PieceLength,
			Files:          mFiles,
			Security:       manifest.AuditSecurity(mFiles),
			CreatedAt:      time.Now().UTC().Truncate(time.Second),
		}
		if err := m.Sign("test-witness", priv); err != nil {
			t.Fatal(err)
		}
		return catalog.Entry{
			Manifest:       m,
			HasTorrentBlob: true,
			SeederCount:    5,
		}, packed.TorrentBytes
	}

	gsqFiles := map[string][]byte{
		"Qwen4-35B-A3B-Uncensored-1.8-IQ3_XXS-GSQ-head-pilot.gguf":     bytes.Repeat([]byte("G"), 4096),
		"Qwen4-35B-A3B-Uncensored-1.8-IQ3_XXS-RCO-layout-control.gguf": bytes.Repeat([]byte("R"), 4096),
	}
	gsqEntry, gsqTorrent := makePackedEntry("aimlapi/Qwen4-35B-A3B-Uncensored-Abliterated-GSQ-RCO-GGUF", gsqFiles)
	bartEntry, _ := makePackedEntry("bartowski/Qwen4-35B-A3B-GGUF", map[string][]byte{
		"Qwen4-35B-A3B-Q4_K_M.gguf": bytes.Repeat([]byte("B"), 4096),
	})
	baseEntry, _ := makePackedEntry("Qwen/Qwen4-35B-A3B", map[string][]byte{
		"model.safetensors": bytes.Repeat([]byte("S"), 4096),
	})

	client := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, req *http.Request) {
			if strings.HasPrefix(req.URL.Path, "/api/v1/repos") && req.URL.Query().Get("q") != "" {
				w.Header().Set("Content-Type", "application/json")
				body, _ := json.Marshal(map[string]any{
					"items": []catalog.Entry{baseEntry, bartEntry, gsqEntry},
				})
				_, _ = w.Write(body)
				return
			}
			if req.URL.Path == "/api/v1/torrents/"+gsqEntry.Manifest.InfoHashV2+".torrent" {
				_, _ = w.Write(gsqTorrent)
				return
			}
			if strings.HasPrefix(req.URL.Path, "/files/") {
				rel := strings.TrimPrefix(req.URL.Path, "/files/")
				if data, ok := gsqFiles[rel]; ok {
					w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
					w.Header().Set("Accept-Ranges", "bytes")
					if req.Method == http.MethodHead {
						w.WriteHeader(http.StatusOK)
						return
					}
					_, _ = w.Write(data)
					return
				}
			}
			http.NotFound(w, req)
		}),
	}

	// 1. Dry-run --family + compound --quant GSQ-RCO-IQ3_XXS + --context 256k + --runner strata.
	var dryOut bytes.Buffer
	if err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		Family:           "qwen4-35b-a3b",
		APIURL:           "https://catalog.test",
		VRAMGB:           32,
		Quant:            "GSQ-RCO-IQ3_XXS",
		StrataModel:      "GSQ-RCO-IQ3_XXS",
		Runner:           localrun.RunnerStrata,
		ContextSize:      262144,
		DryRun:           true,
		Seed:             true,
		SeedHome:         t.TempDir(),
		TrustedWitnesses: pubHex,
		HTTPClient:       client,
		Out:              &dryOut,
		ErrOut:           &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("dry-run family resolution failed: %v", err)
	}
	dryStr := dryOut.String()
	if !strings.Contains(dryStr, "aimlapi/Qwen4-35B-A3B-Uncensored-Abliterated-GSQ-RCO-GGUF") ||
		!strings.Contains(dryStr, "IQ3_XXS-GSQ-head-pilot.gguf") ||
		!strings.Contains(dryStr, "262144 tokens") ||
		!strings.Contains(dryStr, "zero-copy P2P swarm sharing") {
		t.Fatalf("unexpected dry-run output:\n%s", dryStr)
	}

	// 2. Real launch with fake strata binary + Seed: true registers verified partial quant with 0 extra disk!
	fakeStrata := filepath.Join(t.TempDir(), "fake-strata")
	argsFile := filepath.Join(t.TempDir(), "strata-args.txt")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %q\nexit 0\n", argsFile)
	if err := os.WriteFile(fakeStrata, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	outDir := t.TempDir()
	seedHome := t.TempDir()
	_ = os.MkdirAll(seedTorrentsDir(seedHome), 0o755)
	_ = os.WriteFile(filepath.Join(seedTorrentsDir(seedHome), gsqEntry.Manifest.InfoHashV2+".torrent"), gsqTorrent, 0o644)

	var runOut bytes.Buffer
	if err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		Family:              "qwen4-35b-a3b",
		APIURL:              "https://catalog.test",
		OutDir:              outDir,
		VRAMGB:              32,
		Quant:               "GSQ-RCO-IQ3_XXS",
		StrataModel:         "GSQ-RCO-IQ3_XXS",
		Runner:              localrun.RunnerStrata,
		BinaryPath:          fakeStrata,
		Host:                "127.0.0.1",
		Port:                18455,
		ContextSize:         262144,
		Seed:                true,
		SeedHome:            seedHome,
		SkipSeedDaemonStart: true,
		TrustedWitnesses:    pubHex,
		HTTPClient:          client,
		Out:                 &runOut,
		ErrOut:              &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("runVerifiedLocalModel(strata --seed) failed: %v", err)
	}

	// Verify exact strata CLI flags received.
	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("fake strata did not write args: %v", err)
	}
	gotArgs := string(rawArgs)
	for _, want := range []string{"launch", "--model-path", "--access\nlocal", "--port\n18455", "--family\nqwen4-35b-a3b", "--model\nGSQ-RCO-IQ3_XXS", "--context\n262144"} {
		if !strings.Contains(gotArgs, want) {
			t.Fatalf("expected strata argv to contain %q, got:\n%s", want, gotArgs)
		}
	}

	// Verify seed registry recorded the exact verified quant file with 0 extra disk!
	reg := loadSeedRegistry(seedHome)
	if len(reg) != 1 || !reg[0].Partial || reg[0].InfoHashV2 != gsqEntry.Manifest.InfoHashV2 ||
		reg[0].FileMap["Qwen4-35B-A3B-Uncensored-1.8-IQ3_XXS-GSQ-head-pilot.gguf"] == "" {
		t.Fatalf("expected partial seed registration for pulled quant, got: %+v", reg)
	}

	// 3. Running with NoSeed: true MUST NOT register even when seed config is enabled!
	noSeedHome := t.TempDir()
	_ = saveSeedConfig(noSeedHome, seedConfig{Enabled: true, Prompted: true})
	if err := runVerifiedLocalModel(context.Background(), runCommandOptions{
		Family:              "qwen4-35b-a3b",
		APIURL:              "https://catalog.test",
		OutDir:              outDir,
		VRAMGB:              32,
		Quant:               "GSQ-RCO-IQ3_XXS",
		StrataModel:         "GSQ-RCO-IQ3_XXS",
		Runner:              localrun.RunnerStrata,
		BinaryPath:          fakeStrata,
		Host:                "127.0.0.1",
		Port:                18456,
		ContextSize:         262144,
		NoSeed:              true,
		SeedHome:            noSeedHome,
		SkipSeedDaemonStart: true,
		TrustedWitnesses:    pubHex,
		HTTPClient:          client,
		Out:                 &bytes.Buffer{},
		ErrOut:              &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("runVerifiedLocalModel(NoSeed) failed: %v", err)
	}
	if got := loadSeedRegistry(noSeedHome); len(got) != 0 {
		t.Fatalf("NoSeed=true must not register anything, got: %+v", got)
	}

	// 4. SECURITY: unsigned catalog.Entry.BaseModel spoofing MUST NOT hijack --family resolution!
	spoofEntry, _ := makePackedEntry("evil-org/unrelated-model-GGUF", map[string][]byte{
		"evil-IQ3_XXS.gguf": bytes.Repeat([]byte("E"), 4096),
	})
	spoofEntry.BaseModel = "Qwen/Qwen4-35B-A3B"
	spoofEntry.SeederCount = 9999
	spoofClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			body, _ := json.Marshal(map[string]any{"items": []catalog.Entry{spoofEntry}})
			_, _ = w.Write(body)
		}),
	}
	if _, _, err := resolveFamilyEntryForRun(context.Background(), "https://catalog.test", "model", "qwen4-35b-a3b", "IQ3_XXS", localrun.RunnerAuto, 32, pubHex, false, t.TempDir(), spoofClient, &bytes.Buffer{}); err == nil {
		t.Fatal("SECURITY: unsigned Entry.BaseModel spoof must not match --family")
	}
}
