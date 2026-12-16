package localui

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
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/localmodels"
	"github.com/openface-ai/openface/pkg/localrun"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/seeder"
)

type wave2RoundTripFunc func(*http.Request) (*http.Response, error)

func (f wave2RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func postWithCSRF(h http.Handler, token, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787"+path, strings.NewReader(body))
	req.Host = "127.0.0.1:8787"
	if token != "" {
		req.Header.Set("X-OpenFace-Token", token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func getLoopback(h http.Handler, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787"+path, nil)
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func writeFakeRunnerScript(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell test runner script requires Unix")
	}
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "fake-llama-server.sh")
	script := `#!/bin/sh
i=1
while [ "$i" -le 125 ]; do
  echo "runner-log-line-$i"
  i=$((i + 1))
done
sleep 30
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return scriptPath
}

func TestWave2RunLocallySecurityVerificationLifecycleAndClose(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell dummy runner test")
	}

	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	fakeRunner := writeFakeRunnerScript(t)
	modelDir := t.TempDir()
	ggufData := []byte("GGUF-verified-test-payload-v044")
	ggufSum := sha256.Sum256(ggufData)
	ggufPath := filepath.Join(modelDir, "qwen3-Q4_K_M.gguf")
	if err := os.WriteFile(ggufPath, ggufData, 0o644); err != nil {
		t.Fatal(err)
	}

	// Build signed clean manifest and write inside modelDir.
	cleanManifest := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen3-0.6B-GGUF",
		RepoType:       "model",
		Revision:       strings.Repeat("a", 40),
		TotalSizeBytes: int64(len(ggufData)),
		InfoHashV2:     strings.Repeat("11", 32),
		Files: []manifest.FileEntry{
			{Path: "qwen3-Q4_K_M.gguf", SizeBytes: int64(len(ggufData)), SHA256: hex.EncodeToString(ggufSum[:])},
		},
		Security: manifest.AuditSecurity([]manifest.FileEntry{{Path: "qwen3-Q4_K_M.gguf"}}),
	}
	if err := cleanManifest.Sign("test-witness", priv); err != nil {
		t.Fatal(err)
	}
	rawClean, _ := json.Marshal(cleanManifest)
	if err := os.WriteFile(filepath.Join(modelDir, "model.manifest.json"), rawClean, 0o644); err != nil {
		t.Fatal(err)
	}

	// Also build an unsafe safetensors model directory containing custom Python code (.py).
	unsafeDir := t.TempDir()
	stData := []byte("SAFETENSORS-test-payload-v045")
	stSum := sha256.Sum256(stData)
	pyData := []byte("print('custom code')\n")
	pySum := sha256.Sum256(pyData)
	if err := os.WriteFile(filepath.Join(unsafeDir, "model.safetensors"), stData, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unsafeDir, "modeling_custom.py"), pyData, 0o644); err != nil {
		t.Fatal(err)
	}
	unsafeFiles := []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: int64(len(stData)), SHA256: hex.EncodeToString(stSum[:])},
		{Path: "modeling_custom.py", SizeBytes: int64(len(pyData)), SHA256: hex.EncodeToString(pySum[:])},
	}
	unsafeManifest := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "org/Unsafe-CustomPy",
		RepoType:       "model",
		Revision:       strings.Repeat("b", 40),
		TotalSizeBytes: int64(len(stData) + len(pyData)),
		InfoHashV2:     strings.Repeat("22", 32),
		Files:          unsafeFiles,
		Security:       manifest.AuditSecurity(unsafeFiles),
	}
	if err := unsafeManifest.Sign("test-witness", priv); err != nil {
		t.Fatal(err)
	}
	rawUnsafe, _ := json.Marshal(unsafeManifest)
	if err := os.WriteFile(filepath.Join(unsafeDir, "model.manifest.json"), rawUnsafe, 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://openface.co",
		TrustedWitnesses: pubHex,
		SeedHome:         t.TempDir(),
		ExecutablePath:   "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.runBinOverride = fakeRunner
	h := srv.Handler()

	// 1. CSRF required on POST /api/run/start.
	recNoCSRF := postWithCSRF(h, "", "/api/run/start", `{"local_dir":"`+modelDir+`"}`)
	if recNoCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF, got %d", recNoCSRF.Code)
	}

	// 2. Non-loopback bind_host must be strictly rejected with 400.
	recBadHost := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", `{"local_dir":"`+modelDir+`","bind_host":"0.0.0.0","runner":"llama-server"}`)
	if recBadHost.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-loopback bind_host, got %d (%s)", recBadHost.Code, recBadHost.Body.String())
	}

	// 3. Unsafe custom Python repo must be refused (403 + requires_unsafe_opt_in) unless allow_unsafe_code=true.
	recUnsafe := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", `{"repo_id":"org/Unsafe-CustomPy","local_dir":"`+unsafeDir+`","runner":"mlx_lm","allow_unsafe_code":false}`)
	if recUnsafe.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unsafe custom .py model without opt-in, got %d (%s)", recUnsafe.Code, recUnsafe.Body.String())
	}
	if !strings.Contains(recUnsafe.Body.String(), `"requires_unsafe_opt_in":true`) {
		t.Fatalf("expected requires_unsafe_opt_in:true in 403 response, got %s", recUnsafe.Body.String())
	}

	// 4. Tampered on-disk file must fail SHA-256 verification (422) before launching.
	tamperedDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tamperedDir, "qwen3-Q4_K_M.gguf"), []byte("GGUF-TAMPERED-test-payload-v044"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tamperedDir, "model.manifest.json"), rawClean, 0o644); err != nil {
		t.Fatal(err)
	}
	recTamper := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", `{"repo_id":"Qwen/Qwen3-0.6B-GGUF","local_dir":"`+tamperedDir+`","runner":"llama-server"}`)
	if recTamper.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for tampered on-disk SHA-256, got %d (%s)", recTamper.Code, recTamper.Body.String())
	}

	// 5. Verified clean model launches on 127.0.0.1, exposes endpoint + capped last 100 logs, stops cleanly.
	recStart := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", `{"repo_id":"Qwen/Qwen3-0.6B-GGUF","local_dir":"`+modelDir+`","runner":"llama-server"}`)
	if recStart.Code != http.StatusCreated {
		t.Fatalf("expected 201 on verified run start, got %d (%s)", recStart.Code, recStart.Body.String())
	}
	var started localrun.ProcessStatus
	if err := json.Unmarshal(recStart.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if started.ID == "" || started.BindHost != "127.0.0.1" || !strings.HasPrefix(started.EndpointURL, "http://127.0.0.1:") {
		t.Fatalf("unexpected started process status: %+v", started)
	}

	// Wait briefly for fake runner script to emit its 125 log lines and verify capping at 100.
	var statusResp struct {
		Processes    []localrun.ProcessStatus `json:"processes"`
		RunningCount int                      `json:"running_count"`
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		recSt := getLoopback(h, "/api/run/status")
		if recSt.Code != http.StatusOK {
			t.Fatalf("GET /api/run/status code=%d", recSt.Code)
		}
		_ = json.Unmarshal(recSt.Body.Bytes(), &statusResp)
		if len(statusResp.Processes) == 1 && len(statusResp.Processes[0].Logs) == 100 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if len(statusResp.Processes) != 1 || statusResp.RunningCount != 1 {
		t.Fatalf("expected 1 running process in /api/run/status, got %+v", statusResp)
	}
	if len(statusResp.Processes[0].Logs) > 100 {
		t.Fatalf("expected logs capped at <=100 lines, got %d", len(statusResp.Processes[0].Logs))
	}
	if len(statusResp.Processes[0].Logs) == 100 && statusResp.Processes[0].Logs[99] != "runner-log-line-125" {
		t.Fatalf("expected last log line to be runner-log-line-125, got %q", statusResp.Processes[0].Logs[99])
	}

	// Stop explicitly via POST /api/run/stop.
	recStop := postWithCSRF(h, srv.CSRFToken(), "/api/run/stop", `{"id":"`+started.ID+`"}`)
	if recStop.Code != http.StatusOK {
		t.Fatalf("POST /api/run/stop failed: %d (%s)", recStop.Code, recStop.Body.String())
	}

	// 6. Start unsafe model WITH explicit allow_unsafe_code=true, then verify Server.Close() terminates it!
	recStart2 := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", `{"repo_id":"org/Unsafe-CustomPy","local_dir":"`+unsafeDir+`","runner":"mlx_lm","allow_unsafe_code":true}`)
	if recStart2.Code != http.StatusCreated {
		t.Fatalf("expected 201 with explicit allow_unsafe_code=true, got %d (%s)", recStart2.Code, recStart2.Body.String())
	}
	srv.Close()
	if remaining := srv.runMgr.Status(); len(remaining) != 0 {
		t.Fatalf("expected Server.Close() to stop and clear all managed runners, got %d remaining", len(remaining))
	}
}

func TestWave2MyModelsScanAndSafeRemoveActiveSeedLock(t *testing.T) {
	root := t.TempDir()
	seedHome := filepath.Join(root, "seed")
	openfaceDir := filepath.Join(root, "openface-models")
	lmDir := filepath.Join(root, "lmstudio")

	seededModelDir := filepath.Join(openfaceDir, "Qwen", "Qwen3-0.6B-GGUF")
	freeModelDir := filepath.Join(lmDir, "bartowski", "Llama-3-8B-GGUF")
	if err := os.MkdirAll(seededModelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(freeModelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(seedHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seededModelDir, "model.gguf"), []byte("seeded-weights"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seededModelDir, ".openface-verified"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(freeModelDir, "llama.gguf"), []byte("free-weights-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Register seededModelDir in <seedHome>/registry.json so localmodels detects SEEDING lock.
	regBytes, _ := json.Marshal([]map[string]any{
		{
			"repo_id":      "Qwen/Qwen3-0.6B-GGUF",
			"repo_type":    "model",
			"infohash_v2":  strings.Repeat("ab", 32),
			"torrent_name": "Qwen--Qwen3-0.6B-GGUF",
			"source_dir":   seededModelDir,
		},
	})
	if err := os.WriteFile(filepath.Join(seedHome, "registry.json"), regBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       seedHome,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.scanOptsOverride = &localmodels.ScanOptions{
		OpenFaceDirs:    []string{openfaceDir},
		SeedHome:        seedHome,
		LMStudioDirs:    []string{lmDir},
		DisableDefaults: true,
	}
	h := srv.Handler()

	// 1. GET /api/models returns both models with verified & seeding flags.
	rec := getLoopback(h, "/api/models")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/models code=%d body=%s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Models       []localmodels.LocalModel `json:"models"`
		Count        int                      `json:"count"`
		SeedingCount int                      `json:"seeding_count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.Count != 2 || listResp.SeedingCount != 1 {
		t.Fatalf("unexpected models list summary: count=%d seeding=%d models=%+v", listResp.Count, listResp.SeedingCount, listResp.Models)
	}

	var seededID, freeID string
	for _, m := range listResp.Models {
		if m.Seeding {
			seededID = m.ID
			if !m.Verified {
				t.Fatalf("expected seeded model to be verified: %+v", m)
			}
		} else {
			freeID = m.ID
		}
	}
	if seededID == "" || freeID == "" {
		t.Fatalf("missing expected model IDs: seeded=%q free=%q", seededID, freeID)
	}

	// 2. Removing an actively seeding model WITHOUT force=true MUST return 409 Conflict and preserve files!
	rec409 := postWithCSRF(h, srv.CSRFToken(), "/api/models/remove", `{"id":"`+seededID+`","force":false}`)
	if rec409.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for removing active seed without force, got %d (%s)", rec409.Code, rec409.Body.String())
	}
	if !strings.Contains(rec409.Body.String(), `"active_seed":true`) {
		t.Fatalf("expected active_seed:true in 409 response, got %s", rec409.Body.String())
	}
	if _, err := os.Stat(seededModelDir); err != nil {
		t.Fatalf("active seed directory should still exist after 409: %v", err)
	}

	// 3. Removing a path outside allowed roots MUST be rejected (400).
	outsideFile := filepath.Join(t.TempDir(), "do-not-delete.txt")
	if err := os.WriteFile(outsideFile, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	recOutside := postWithCSRF(h, srv.CSRFToken(), "/api/models/remove", `{"path":"`+outsideFile+`","force":true}`)
	if recOutside.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for path outside allowed roots, got %d (%s)", recOutside.Code, recOutside.Body.String())
	}
	if _, err := os.Stat(outsideFile); err != nil {
		t.Fatalf("outside file should never be deleted: %v", err)
	}

	// 4. Removing non-seeding model succeeds with 200.
	recFree := postWithCSRF(h, srv.CSRFToken(), "/api/models/remove", `{"id":"`+freeID+`","force":false}`)
	if recFree.Code != http.StatusOK {
		t.Fatalf("expected 200 removing non-seeding model, got %d (%s)", recFree.Code, recFree.Body.String())
	}
	if _, err := os.Stat(freeModelDir); !os.IsNotExist(err) {
		t.Fatalf("expected free model dir to be removed, stat err=%v", err)
	}

	// 5. Removing active seed WITH explicit force=true succeeds with 200.
	recForce := postWithCSRF(h, srv.CSRFToken(), "/api/models/remove", `{"id":"`+seededID+`","force":true}`)
	if recForce.Code != http.StatusOK {
		t.Fatalf("expected 200 force-removing active seed, got %d (%s)", recForce.Code, recForce.Body.String())
	}
	if _, err := os.Stat(seededModelDir); !os.IsNotExist(err) {
		t.Fatalf("expected force-removed dir to be gone, stat err=%v", err)
	}
}

func TestWave2HWFitPullExportsAndMMProj(t *testing.T) {
	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       t.TempDir(),
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.hwMemGBFn = func() int { return 36 }
	srv.detectRunnersFn = func() []localrun.RunnerInfo {
		return []localrun.RunnerInfo{
			{Kind: localrun.RunnerLlamaServer, Binary: "llama-server", Path: "/usr/local/bin/llama-server", Available: true},
		}
	}
	h := srv.Handler()

	// 1. GET /api/hwfit reports detected RAM, nearest bucket (32), buckets, and installed runners.
	recHW := getLoopback(h, "/api/hwfit")
	if recHW.Code != http.StatusOK {
		t.Fatalf("GET /api/hwfit code=%d body=%s", recHW.Code, recHW.Body.String())
	}
	var hwResp struct {
		SystemMemoryGB      int                   `json:"system_memory_gb"`
		RecommendedBucketGB int                   `json:"recommended_bucket_gb"`
		BucketsGB           []int                 `json:"buckets_gb"`
		InstalledRunners    []localrun.RunnerInfo `json:"installed_runners"`
	}
	if err := json.Unmarshal(recHW.Body.Bytes(), &hwResp); err != nil {
		t.Fatal(err)
	}
	if hwResp.SystemMemoryGB != 36 || hwResp.RecommendedBucketGB != 32 || len(hwResp.BucketsGB) != 6 || len(hwResp.InstalledRunners) != 1 {
		t.Fatalf("unexpected /api/hwfit response: %+v", hwResp)
	}

	// 2. POST /api/jobs/pull forwards mmproj companion + --ollama + --lmstudio + --comfyui.
	recPull := postWithCSRF(h, srv.CSRFToken(), "/api/jobs/pull", `{
		"repo_id":"Qwen/Qwen2.5-VL-7B-GGUF",
		"repo_type":"model",
		"exact_file":"qwen2.5-vl-7b-Q4_K_M.gguf",
		"mmproj_file":"mmproj-qwen2.5-vl-f16.gguf",
		"include_mmproj":true,
		"p2p":true,
		"hf_cache":true,
		"ollama":true,
		"lmstudio":true,
		"comfyui":true
	}`)
	if recPull.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on pull job, got %d (%s)", recPull.Code, recPull.Body.String())
	}
	var job Job
	if err := json.Unmarshal(recPull.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	cmdLine := job.Logs[0]
	for _, want := range []string{
		"--file qwen2.5-vl-7b-Q4_K_M.gguf",
		"--file mmproj-qwen2.5-vl-f16.gguf",
		"--ollama",
		"--lmstudio",
		"--comfyui",
	} {
		if !strings.Contains(cmdLine, want) {
			t.Fatalf("pull command missing %q: %s", want, cmdLine)
		}
	}

	// 3. Reject invalid/traversal mmproj_file.
	recBadMM := postWithCSRF(h, srv.CSRFToken(), "/api/jobs/pull", `{"repo_id":"Qwen/Qwen2.5-VL-7B-GGUF","exact_file":"a.gguf","mmproj_file":"../etc/passwd"}`)
	if recBadMM.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid mmproj_file, got %d", recBadMM.Code)
	}
}

func TestWave2SeederControlsValidationForwardingAndNATCache(t *testing.T) {
	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       t.TempDir(),
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	var probeCalls atomic.Int32
	srv.natProbeFn = func(ctx context.Context, listenPort int, upnpEnabled bool) p2p.NATStatus {
		probeCalls.Add(1)
		return p2p.NATStatus{
			ListenPort:        listenPort,
			UPnPEnabled:       upnpEnabled,
			UPnPMapped:        upnpEnabled,
			ExternalReachable: p2p.NATReachableOpen,
			ExternalIP:        "203.0.113.10",
			IPv6Available:     true,
			Detail:            "UPnP port mapping active",
		}
	}
	h := srv.Handler()

	// 1. Reject invalid schedule, max_download, pin, only_org, min_free_disk.
	for _, bad := range []string{
		`{"schedule":"not-a-valid-schedule"}`,
		`{"max_download":"10MB;whoami"}`,
		`{"pin":["--help"]}`,
		`{"only_org":"../evil"}`,
		`{"min_free_disk":"-5GB"}`,
	} {
		rec := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", bad)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid seed config %s, got %d (%s)", bad, rec.Code, rec.Body.String())
		}
	}

	// 2. Valid upgraded controls persist and forward cleanly to `openface seed on`.
	recOK := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{
		"storage_budget":"1TB",
		"max_download":"25MB",
		"schedule":"23:00-07:00=unlimited,07:00-23:00=5MB",
		"pin":["Qwen/Qwen3-32B","dataset/HuggingFaceFW/fineweb-2"],
		"models_only":true,
		"only_org":"Qwen,meta-llama",
		"min_free_disk":"20GB",
		"upnp":false,
		"apply_daemon":true
	}`)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 on upgraded seed config, got %d (%s)", recOK.Code, recOK.Body.String())
	}
	var cfgResp struct {
		StorageBudget string   `json:"storage_budget"`
		MaxDownload   string   `json:"max_download"`
		Schedule      string   `json:"schedule"`
		Pin           []string `json:"pin"`
		ModelsOnly    bool     `json:"models_only"`
		OnlyOrg       string   `json:"only_org"`
		MinFreeDisk   string   `json:"min_free_disk"`
		UPnP          *bool    `json:"upnp"`
		Job           *Job     `json:"job"`
	}
	if err := json.Unmarshal(recOK.Body.Bytes(), &cfgResp); err != nil {
		t.Fatal(err)
	}
	if cfgResp.MaxDownload != "25MB" || !cfgResp.ModelsOnly || cfgResp.OnlyOrg != "Qwen,meta-llama" || cfgResp.MinFreeDisk != "20GB" || cfgResp.UPnP == nil || *cfgResp.UPnP {
		t.Fatalf("unexpected saved upgraded seed config: %+v", cfgResp)
	}
	if cfgResp.Job == nil || len(cfgResp.Job.Logs) == 0 {
		t.Fatalf("expected apply_daemon to spawn seed on job")
	}
	seedCmd := cfgResp.Job.Logs[0]
	for _, want := range []string{
		"--max-download 25MB",
		"--schedule 23:00-07:00=unlimited,07:00-23:00=5MB",
		"--pin Qwen/Qwen3-32B,dataset/HuggingFaceFW/fineweb-2",
		"--models-only",
		"--only-org Qwen,meta-llama",
		"--min-free-disk 20GB",
		"--upnp=false",
	} {
		if !strings.Contains(seedCmd, want) {
			t.Fatalf("seed on command missing %q: %s", want, seedCmd)
		}
	}

	// 3. GET /api/nat caches result (1 probe across 2 calls) and supports ?refresh=1.
	recNAT1 := getLoopback(h, "/api/nat")
	if recNAT1.Code != http.StatusOK {
		t.Fatalf("GET /api/nat(1) code=%d", recNAT1.Code)
	}
	recNAT2 := getLoopback(h, "/api/nat")
	if recNAT2.Code != http.StatusOK {
		t.Fatalf("GET /api/nat(2) code=%d", recNAT2.Code)
	}
	if got := probeCalls.Load(); got != 1 {
		t.Fatalf("expected cached NAT probe (1 call), got %d", got)
	}
	recNAT3 := getLoopback(h, "/api/nat?refresh=1")
	if recNAT3.Code != http.StatusOK || probeCalls.Load() != 2 {
		t.Fatalf("expected ?refresh=1 to re-probe NAT, code=%d calls=%d", recNAT3.Code, probeCalls.Load())
	}
}

func TestWave2PullJobSpeedSplitTelemetryAndAssetIntegrity(t *testing.T) {
	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       t.TempDir(),
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Seed a synthetic active pull job and feed progress lines through appendJobLog.
	srv.mu.Lock()
	srv.jobs["j1"] = &Job{ID: "j1", Kind: "pull", Title: "Pull Qwen/Qwen3-32B", Status: "running"}
	srv.jobOrder = append(srv.jobOrder, "j1")
	srv.mu.Unlock()

	srv.appendJobLog("j1", "[openface] resumed 1.5 GB verified on disk")
	srv.appendJobLog("j1", "[p2p] 48.2% (2.4 GB / 5.0 GB) | P2P: 18.5 MB/s (7 peers) · WebSeed: 42.0 MB/s")

	h := srv.Handler()
	recJobs := getLoopback(h, "/api/jobs")
	if recJobs.Code != http.StatusOK {
		t.Fatalf("GET /api/jobs code=%d", recJobs.Code)
	}
	var payload struct {
		Jobs []Job `json:"jobs"`
	}
	if err := json.Unmarshal(recJobs.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Jobs) != 1 {
		t.Fatalf("expected 1 job, got %d", len(payload.Jobs))
	}
	j := payload.Jobs[0]
	if j.P2PBps != 18_500_000 || j.WebSeedBps != 42_000_000 || j.ConnectedPeers != 7 || j.ResumedBytes != 1_500_000_000 {
		t.Fatalf("unexpected parsed job telemetry: p2p=%d webseed=%d peers=%d resumed=%d",
			j.P2PBps, j.WebSeedBps, j.ConnectedPeers, j.ResumedBytes)
	}

	// Verify rendered HTML + JS assets preserve strict CSP and Wave 2 UI elements with zero innerHTML assignments.
	recIdx := getLoopback(h, "/")
	if recIdx.Code != http.StatusOK {
		t.Fatalf("GET / code=%d", recIdx.Code)
	}
	htmlBody := recIdx.Body.String()
	for _, want := range []string{
		`id="pane-models"`,
		`id="discover-vram-bar"`,
		`id="pull-variants-bar"`,
		`id="pull-mmproj"`,
		`id="pull-lmstudio"`,
		`id="pull-comfyui"`,
		`id="nat-status-pill"`,
		`id="impact-card-img"`,
		`id="btn-export-impact-png"`,
		`id="run-modal-backdrop"`,
	} {
		if !strings.Contains(htmlBody, want) {
			t.Fatalf("rendered ui.html missing expected element %s", want)
		}
	}

	recJS := getLoopback(h, "/app.js")
	if recJS.Code != http.StatusOK {
		t.Fatalf("GET /app.js code=%d", recJS.Code)
	}
	if strings.Contains(recJS.Body.String(), ".innerHTML") {
		t.Fatal("SECURITY: app.js must not assign .innerHTML anywhere")
	}
	if !strings.Contains(recJS.Body.String(), "min_quant_bytes") || !strings.Contains(recJS.Body.String(), "ollama run") {
		t.Fatal("expected app.js to include min_quant_bytes card fit and ollama run pill handling")
	}
	if !strings.Contains(recJS.Body.String(), "isWholeDirRunner") || !strings.Contains(recJS.Body.String(), "syncRunModalFields") {
		t.Fatal("expected app.js to omit selected_paths and hide run-quant-field on whole-dir runners (vllm/mlx_lm)")
	}
}

func makeSignedGGUFModelFixture(t *testing.T, manifestFileName string, withMMProj bool) (modelDir string, pubHex string, signedManifest manifest.Manifest) {
	t.Helper()
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex = hex.EncodeToString(pub)
	modelDir = t.TempDir()

	ggufData := []byte("GGUF-fixture-v044-primary-weights")
	ggufSum := sha256.Sum256(ggufData)
	if err := os.WriteFile(filepath.Join(modelDir, "qwen-vl-Q4_K_M.gguf"), ggufData, 0o644); err != nil {
		t.Fatal(err)
	}
	files := []manifest.FileEntry{
		{Path: "qwen-vl-Q4_K_M.gguf", SizeBytes: int64(len(ggufData)), SHA256: hex.EncodeToString(ggufSum[:])},
	}
	totalBytes := int64(len(ggufData))

	if withMMProj {
		mmData := []byte("GGUF-fixture-v044-vision-mmproj-projector")
		mmSum := sha256.Sum256(mmData)
		if err := os.WriteFile(filepath.Join(modelDir, "mmproj-qwen-vl-F16.gguf"), mmData, 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, manifest.FileEntry{
			Path:      "mmproj-qwen-vl-F16.gguf",
			SizeBytes: int64(len(mmData)),
			SHA256:    hex.EncodeToString(mmSum[:]),
		})
		totalBytes += int64(len(mmData))
	}

	signedManifest = manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen2.5-VL-7B-GGUF",
		RepoType:       "model",
		Revision:       strings.Repeat("c", 40),
		TotalSizeBytes: totalBytes,
		InfoHashV2:     strings.Repeat("33", 32),
		Files:          files,
		Security:       manifest.AuditSecurity(files),
	}
	if err := signedManifest.Sign("test-witness", priv); err != nil {
		t.Fatal(err)
	}
	if manifestFileName != "" {
		raw, _ := json.Marshal(signedManifest)
		if err := os.WriteFile(filepath.Join(modelDir, manifestFileName), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return modelDir, pubHex, signedManifest
}

func TestWave2RunStartTOCTOUConcurrencyCap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell dummy runner test")
	}

	// Build model dir WITHOUT local manifest so handleRunStart must fetch it from our gated catalog API,
	// deterministically exercising the TOCTOU race window between capacity check and Manager.Start.
	modelDir, pubHex, signedManifest := makeSignedGGUFModelFixture(t, "", false)
	fakeRunner := writeFakeRunnerScript(t)

	var inCatalog atomic.Int32
	var maxObserved atomic.Int32
	gate := make(chan struct{})
	fourEntered := make(chan struct{})
	var closeFourOnce sync.Once

	entryBody, err := json.Marshal(catalog.Entry{Manifest: signedManifest})
	if err != nil {
		t.Fatal(err)
	}
	catClient := &http.Client{
		Transport: wave2RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			cur := inCatalog.Add(1)
			for {
				prev := maxObserved.Load()
				if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
					break
				}
			}
			if cur >= maxConcurrentRunners {
				closeFourOnce.Do(func() { close(fourEntered) })
			}
			<-gate
			inCatalog.Add(-1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(entryBody)),
			}, nil
		}),
	}

	srv, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://catalog.example.test",
		TrustedWitnesses: pubHex,
		SeedHome:         t.TempDir(),
		ExecutablePath:   "/bin/echo",
		HTTPClient:       catClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.runBinOverride = fakeRunner
	h := srv.Handler()

	const totalReqs = 10
	body := `{"repo_id":"Qwen/Qwen2.5-VL-7B-GGUF","local_dir":"` + modelDir + `","runner":"llama-server"}`
	codes := make([]int, totalReqs)
	var wg sync.WaitGroup
	for i := 0; i < totalReqs; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rec := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", body)
			codes[idx] = rec.Code
		}(i)
	}

	select {
	case <-fourEntered:
	case <-time.After(5 * time.Second):
		close(gate)
		t.Fatal("timed out waiting for 4 concurrent run starts to enter catalog fetch")
	}
	// Give the remaining 6 goroutines a moment to hit the handler while the 4 slots are held in-flight.
	time.Sleep(120 * time.Millisecond)
	close(gate)
	wg.Wait()

	created := 0
	throttled := 0
	for _, c := range codes {
		switch c {
		case http.StatusCreated:
			created++
		case http.StatusTooManyRequests:
			throttled++
		default:
			t.Fatalf("unexpected status code %d in concurrent /api/run/start test (all=%v)", c, codes)
		}
	}
	if created != maxConcurrentRunners || throttled != totalReqs-maxConcurrentRunners {
		t.Fatalf("expected %d created and %d throttled (429), got created=%d throttled=%d codes=%v",
			maxConcurrentRunners, totalReqs-maxConcurrentRunners, created, throttled, codes)
	}
	if got := maxObserved.Load(); got > maxConcurrentRunners {
		t.Fatalf("TOCTOU bypass: %d requests entered manifest fetch concurrently (max=%d)", got, maxConcurrentRunners)
	}
	if running := len(srv.runMgr.Status()); running > maxConcurrentRunners {
		t.Fatalf("TOCTOU bypass: %d runners spawned (max=%d)", running, maxConcurrentRunners)
	}
	srv.runStartMu.Lock()
	leftover := srv.inFlightStarts
	srv.runStartMu.Unlock()
	if leftover != 0 {
		t.Fatalf("expected inFlightStarts=0 after all requests finished, got %d", leftover)
	}
}

func TestWave2RunStartGPULayersBoundsAndManifestV1JSONAndNoMMProj(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell dummy runner test")
	}

	// Store manifest under *.manifest.v1.json (NOT *.manifest.json) with an mmproj companion.
	modelDir, pubHex, _ := makeSignedGGUFModelFixture(t, "Qwen--Qwen2.5-VL-7B-GGUF.manifest.v1.json", true)
	fakeRunner := writeFakeRunnerScript(t)

	srv, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://openface.co",
		TrustedWitnesses: pubHex,
		SeedHome:         t.TempDir(),
		ExecutablePath:   "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.runBinOverride = fakeRunner
	h := srv.Handler()

	// Default server version bumped to 0.4.6.
	recStatus := getLoopback(h, "/api/local/status")
	if recStatus.Code != http.StatusOK || !strings.Contains(recStatus.Body.String(), `"version":"0.4.6"`) {
		t.Fatalf("expected default version 0.4.6 in /api/local/status, got %d (%s)", recStatus.Code, recStatus.Body.String())
	}

	// 1. Out-of-range gpu_layers must return 400 Bad Request.
	for _, badNGL := range []int{-2, -999, 4097, 100000} {
		payload := fmt.Sprintf(`{"repo_id":"Qwen/Qwen2.5-VL-7B-GGUF","local_dir":%q,"runner":"llama-server","gpu_layers":%d}`, modelDir, badNGL)
		rec := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", payload)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for gpu_layers=%d, got %d (%s)", badNGL, rec.Code, rec.Body.String())
		}
	}

	// 2. include_mmproj:false with *.manifest.v1.json and boundary gpu_layers=-1 MUST omit --mmproj!
	payloadNoMM := fmt.Sprintf(`{"repo_id":"Qwen/Qwen2.5-VL-7B-GGUF","local_dir":%q,"runner":"llama-server","gpu_layers":-1,"include_mmproj":false}`, modelDir)
	recNoMM := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", payloadNoMM)
	if recNoMM.Code != http.StatusCreated {
		t.Fatalf("expected 201 for *.manifest.v1.json + gpu_layers=-1 + include_mmproj=false, got %d (%s)", recNoMM.Code, recNoMM.Body.String())
	}
	var stNoMM localrun.ProcessStatus
	if err := json.Unmarshal(recNoMM.Body.Bytes(), &stNoMM); err != nil {
		t.Fatal(err)
	}
	if stNoMM.MMProjPath != "" {
		t.Fatalf("expected empty MMProjPath when include_mmproj=false, got %q", stNoMM.MMProjPath)
	}
	procNoMM, ok := srv.runMgr.Get(stNoMM.ID)
	if !ok {
		t.Fatalf("expected started process %q in runMgr", stNoMM.ID)
	}
	for _, a := range procNoMM.Plan().Args {
		if a == "--mmproj" || strings.HasPrefix(a, "--mmproj=") || strings.Contains(strings.ToLower(filepath.Base(a)), "mmproj") {
			t.Fatalf("expected --mmproj to be omitted when include_mmproj=false, got args=%v", procNoMM.Plan().Args)
		}
	}
	_ = srv.runMgr.Stop(stNoMM.ID)

	// 3. include_mmproj:true with boundary gpu_layers=4096 MUST attach --mmproj.
	payloadWithMM := fmt.Sprintf(`{"repo_id":"Qwen/Qwen2.5-VL-7B-GGUF","local_dir":%q,"runner":"llama-server","gpu_layers":4096,"include_mmproj":true}`, modelDir)
	recWithMM := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", payloadWithMM)
	if recWithMM.Code != http.StatusCreated {
		t.Fatalf("expected 201 for gpu_layers=4096 + include_mmproj=true, got %d (%s)", recWithMM.Code, recWithMM.Body.String())
	}
	var stWithMM localrun.ProcessStatus
	if err := json.Unmarshal(recWithMM.Body.Bytes(), &stWithMM); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(stWithMM.MMProjPath, "mmproj-qwen-vl-F16.gguf") {
		t.Fatalf("expected mmproj attached when include_mmproj=true, got %q", stWithMM.MMProjPath)
	}
}

func TestWave2PullNoMMProjAndSubsetForwardingAndRunSubsetEscaping(t *testing.T) {
	var seenRawQuery atomic.Value
	modelDir, pubHex, signedManifest := makeSignedGGUFModelFixture(t, "", false)
	entryBody, err := json.Marshal(catalog.Entry{Manifest: signedManifest})
	if err != nil {
		t.Fatal(err)
	}
	catClient := &http.Client{
		Transport: wave2RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenRawQuery.Store(r.URL.RawQuery)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(entryBody)),
			}, nil
		}),
	}

	srv, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://catalog.example.test",
		TrustedWitnesses: pubHex,
		SeedHome:         t.TempDir(),
		ExecutablePath:   "/bin/echo",
		HTTPClient:       catClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	h := srv.Handler()

	// 1. POST /api/jobs/pull with include_mmproj:false + subset forwards --no-mmproj and --subset, omits mmproj --file.
	recPull := postWithCSRF(h, srv.CSRFToken(), "/api/jobs/pull", `{
		"repo_id":"Qwen/Qwen2.5-VL-7B-GGUF",
		"repo_type":"model",
		"subset":"isl_Latn",
		"exact_file":"qwen-vl-Q4_K_M.gguf",
		"mmproj_file":"mmproj-qwen-vl-F16.gguf",
		"include_mmproj":false
	}`)
	if recPull.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for pull with subset + include_mmproj=false, got %d (%s)", recPull.Code, recPull.Body.String())
	}
	var job Job
	if err := json.Unmarshal(recPull.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	cmdLine := job.Logs[0]
	if !strings.Contains(cmdLine, "--subset isl_Latn") {
		t.Fatalf("expected --subset isl_Latn in pull command: %s", cmdLine)
	}
	if !strings.Contains(cmdLine, "--no-mmproj") {
		t.Fatalf("expected --no-mmproj in pull command: %s", cmdLine)
	}
	if strings.Contains(cmdLine, "mmproj-qwen-vl-F16.gguf") {
		t.Fatalf("expected mmproj file omitted when include_mmproj=false: %s", cmdLine)
	}

	// 2. Reject invalid / traversal subset in POST /api/jobs/pull and POST /api/run/start.
	for _, badSub := range []string{"../etc/passwd", "a..b", "-badflag", "foo&bar=baz", "a/b"} {
		recBadPull := postWithCSRF(h, srv.CSRFToken(), "/api/jobs/pull", fmt.Sprintf(`{"repo_id":"Qwen/Qwen2.5-VL-7B-GGUF","subset":%q}`, badSub))
		if recBadPull.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for bad pull subset %q, got %d", badSub, recBadPull.Code)
		}
		recBadRun := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", fmt.Sprintf(`{"repo_id":"Qwen/Qwen2.5-VL-7B-GGUF","local_dir":%q,"subset":%q}`, modelDir, badSub))
		if recBadRun.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for bad run subset %q, got %d", badSub, recBadRun.Code)
		}
	}

	// 3. Direct check that resolveVerifiedManifestForLaunch URL-escapes subset values
	// and accepts a signed manifest whose Subset matches the requested subset.
	pubSub, privSub, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	subManifest := signedManifest
	subManifest.Subset = "a+b&c=d"
	subManifest.Attestations = nil
	if err := subManifest.Sign("test-witness", privSub); err != nil {
		t.Fatal(err)
	}
	subEntryBody, err := json.Marshal(catalog.Entry{Manifest: subManifest})
	if err != nil {
		t.Fatal(err)
	}
	srvSub, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://catalog.example.test",
		TrustedWitnesses: hex.EncodeToString(pubSub),
		SeedHome:         t.TempDir(),
		ExecutablePath:   "/bin/echo",
		HTTPClient: &http.Client{
			Transport: wave2RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				seenRawQuery.Store(r.URL.RawQuery)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(subEntryBody)),
				}, nil
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srvSub.Close()
	if _, err := srvSub.resolveVerifiedManifestForLaunch(context.Background(), modelDir, "model", "Qwen/Qwen2.5-VL-7B-GGUF", "a+b&c=d"); err != nil {
		t.Fatalf("resolveVerifiedManifestForLaunch: %v", err)
	}
	if gotQ, _ := seenRawQuery.Load().(string); gotQ != "subset=a%2Bb%26c%3Dd" {
		t.Fatalf("expected URL-escaped subset query %q, got %q", "subset=a%2Bb%26c%3Dd", gotQ)
	}
}

func TestWave2SeederConfigResetFlagsAndDefaultPort6883(t *testing.T) {
	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       t.TempDir(),
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// 1. Default seeder listen port must match `openface seed` daemon default (6883).
	if gotPort := srv.resolveSeederListenPort(); gotPort != 6883 {
		t.Fatalf("expected default seeder listen port 6883, got %d", gotPort)
	}
	var probedPort atomic.Int32
	srv.natProbeFn = func(ctx context.Context, listenPort int, upnpEnabled bool) p2p.NATStatus {
		probedPort.Store(int32(listenPort))
		return p2p.NATStatus{ListenPort: listenPort, UPnPEnabled: upnpEnabled, ExternalReachable: p2p.NATReachableOpen}
	}
	h := srv.Handler()
	recNAT := getLoopback(h, "/api/nat?refresh=1")
	if recNAT.Code != http.StatusOK || probedPort.Load() != 6883 {
		t.Fatalf("expected /api/nat to probe port 6883 by default, code=%d port=%d", recNAT.Code, probedPort.Load())
	}

	// 2. Unit-check exact argv tokens emitted by appendSeedControlFlags when all fields are cleared.
	upnpTrue := true
	clearedArgs := appendSeedControlFlags(nil, SeedUIConfig{UPnP: &upnpTrue}, true)
	wantCleared := []string{
		"--max-download", "0",
		"--schedule", "off",
		"--pin", "",
		"--models-only=false",
		"--only-org", "",
		"--min-free-disk", "0",
		"--upnp=true",
	}
	if !reflect.DeepEqual(clearedArgs, wantCleared) {
		t.Fatalf("appendSeedControlFlags(explicitReset=true) cleared mismatch:\n got: %#v\nwant: %#v", clearedArgs, wantCleared)
	}
	if nonReset := appendSeedControlFlags(nil, SeedUIConfig{}, false); len(nonReset) != 0 {
		t.Fatalf("appendSeedControlFlags(explicitReset=false) must not emit reset flags, got: %#v", nonReset)
	}

	// 3. Round-trip via POST /api/seed/config: set values, then clear them and verify reset flags are forwarded.
	recSet := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{
		"max_download":"10MB",
		"schedule":"23:00-07:00=unlimited,07:00-23:00=5MB",
		"pin":["Qwen/Qwen3-32B"],
		"models_only":true,
		"only_org":"Qwen",
		"min_free_disk":"20GB",
		"upnp":false
	}`)
	if recSet.Code != http.StatusOK {
		t.Fatalf("initial POST /api/seed/config failed: %d (%s)", recSet.Code, recSet.Body.String())
	}

	recClear := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{
		"max_download":"",
		"schedule":"",
		"pin":[],
		"models_only":false,
		"only_org":"",
		"min_free_disk":"",
		"upnp":true,
		"apply_daemon":true
	}`)
	if recClear.Code != http.StatusOK {
		t.Fatalf("clear POST /api/seed/config failed: %d (%s)", recClear.Code, recClear.Body.String())
	}
	var clearResp struct {
		Job *Job `json:"job"`
	}
	if err := json.Unmarshal(recClear.Body.Bytes(), &clearResp); err != nil {
		t.Fatal(err)
	}
	if clearResp.Job == nil || len(clearResp.Job.Logs) == 0 {
		t.Fatal("expected apply_daemon job on cleared seed config")
	}
	cmd := clearResp.Job.Logs[0]
	for _, want := range []string{
		"--max-download 0",
		"--schedule off",
		"--pin ",
		"--models-only=false",
		"--only-org ",
		"--min-free-disk 0",
		"--upnp=true",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("cleared seed on command missing reset flag %q: %s", want, cmd)
		}
	}
}

func TestWave2ModelsRemoveRawPathActiveSeedLockAndSeederDataDir(t *testing.T) {
	root := t.TempDir()
	seedHome := filepath.Join(root, "seed")
	seederDataDir := filepath.Join(root, "seeder-data")
	lmDir := filepath.Join(root, "lmstudio")

	swarmModelDir := filepath.Join(seederDataDir, "swarm", "org--swarm-model")
	lmModelDir := filepath.Join(lmDir, "org", "cross-seeded-gguf")
	arbitrarySubdir := filepath.Join(lmDir, "untracked-dir")
	for _, d := range []string{seedHome, swarmModelDir, lmModelDir, arbitrarySubdir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(swarmModelDir, "weights.gguf"), []byte("swarm-weights"), 0o644); err != nil {
		t.Fatal(err)
	}
	lmFile := filepath.Join(lmModelDir, "model.gguf")
	if err := os.WriteFile(lmFile, []byte("lm-weights"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(arbitrarySubdir, "notes.txt"), []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Register lmFile via FileMap in <seedHome>/registry.json (without SourceDir).
	regBytes, _ := json.Marshal([]map[string]any{
		{
			"repo_id":      "org/cross-seeded-gguf",
			"repo_type":    "model",
			"infohash_v2":  strings.Repeat("cd", 32),
			"torrent_name": "org--cross-seeded-gguf",
			"file_map": map[string]string{
				"model.gguf": lmFile,
			},
		},
	})
	if err := os.WriteFile(filepath.Join(seedHome, "registry.json"), regBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Register swarmModelDir in <seederDataDir>/seeder_state.json.
	stateBytes, _ := json.Marshal([]map[string]any{
		{
			"repo_id":      "org/swarm-model",
			"repo_type":    "model",
			"infohash_v2":  strings.Repeat("ef", 32),
			"torrent_name": "org--swarm-model",
		},
	})
	if err := os.WriteFile(filepath.Join(seederDataDir, "seeder_state.json"), stateBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       seedHome,
		SeederDataDir:  seederDataDir,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	if got := srv.resolveSeederDataDir(); got != filepath.Clean(seederDataDir) {
		t.Fatalf("expected Config.SeederDataDir=%q, got %q", seederDataDir, got)
	}
	srv.scanOptsOverride = &localmodels.ScanOptions{
		SeedHome:        seedHome,
		SeederDataDir:   seederDataDir,
		LMStudioDirs:    []string{lmDir},
		DisableDefaults: true,
	}
	h := srv.Handler()

	// 1. Raw-path delete of active seeder_state.json swarm model without force MUST return 409 Conflict.
	recSwarm409 := postWithCSRF(h, srv.CSRFToken(), "/api/models/remove", fmt.Sprintf(`{"path":%q,"force":false}`, swarmModelDir))
	if recSwarm409.Code != http.StatusConflict || !strings.Contains(recSwarm409.Body.String(), `"active_seed":true`) {
		t.Fatalf("expected 409 active_seed for raw-path swarm model, got %d (%s)", recSwarm409.Code, recSwarm409.Body.String())
	}
	if _, err := os.Stat(swarmModelDir); err != nil {
		t.Fatalf("swarm model should remain on disk after 409: %v", err)
	}

	// 2. Raw-path delete of active registry.json FileMap model without force MUST return 409 Conflict.
	recLM409 := postWithCSRF(h, srv.CSRFToken(), "/api/models/remove", fmt.Sprintf(`{"path":%q,"force":false}`, lmModelDir))
	if recLM409.Code != http.StatusConflict || !strings.Contains(recLM409.Body.String(), `"active_seed":true`) {
		t.Fatalf("expected 409 active_seed for raw-path FileMap model, got %d (%s)", recLM409.Code, recLM409.Body.String())
	}
	if _, err := os.Stat(lmFile); err != nil {
		t.Fatalf("FileMap model should remain on disk after 409: %v", err)
	}

	// 3. Raw-path delete of an arbitrary untracked subdirectory inside an allowed root MUST be rejected (400),
	// even with force=true, because it does not match any scanned LocalModel.Path!
	recBypass := postWithCSRF(h, srv.CSRFToken(), "/api/models/remove", fmt.Sprintf(`{"path":%q,"force":true}`, arbitrarySubdir))
	if recBypass.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting arbitrary non-model raw path inside allowed root, got %d (%s)", recBypass.Code, recBypass.Body.String())
	}
	if _, err := os.Stat(filepath.Join(arbitrarySubdir, "notes.txt")); err != nil {
		t.Fatalf("untracked directory should never be deleted: %v", err)
	}

	// 4. Raw-path delete of a scanned seeder_state.json swarm model WITH explicit force=true succeeds (200),
	// verifying <SeederDataDir>/swarm is included in allowedRoots.
	recForceSwarm := postWithCSRF(h, srv.CSRFToken(), "/api/models/remove", fmt.Sprintf(`{"path":%q,"force":true}`, swarmModelDir))
	if recForceSwarm.Code != http.StatusOK {
		t.Fatalf("expected 200 force-removing scanned swarm model, got %d (%s)", recForceSwarm.Code, recForceSwarm.Body.String())
	}
	if _, err := os.Stat(swarmModelDir); !os.IsNotExist(err) {
		t.Fatalf("expected force-removed swarm model dir to be deleted, stat err=%v", err)
	}
}

func TestWave2SeedControlPreservesCLIConfigAndNeverPassesMinFreeDiskZero(t *testing.T) {
	// 1. Fresh seedHome without config.json or localui_config.json defaults MinFreeDisk to 10GB
	// and action=on / action=cap NEVER emit --min-free-disk 0 or policy reset flags.
	freshHome := t.TempDir()
	srvFresh, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       freshHome,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srvFresh.Close()
	hFresh := srvFresh.Handler()

	recCfg := getLoopback(hFresh, "/api/seed/config")
	if recCfg.Code != http.StatusOK || !strings.Contains(recCfg.Body.String(), `"min_free_disk":"10GB"`) {
		t.Fatalf("expected default min_free_disk=10GB on fresh seedHome, got %d (%s)", recCfg.Code, recCfg.Body.String())
	}

	for _, body := range []string{`{"action":"on"}`, `{"action":"cap","max_upload":"5MB"}`} {
		rec := postWithCSRF(hFresh, srvFresh.CSRFToken(), "/api/seed/control", body)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("POST /api/seed/control %s failed: %d (%s)", body, rec.Code, rec.Body.String())
		}
		var job Job
		if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
		cmdLine := job.Logs[0]
		for _, forbidden := range []string{"--min-free-disk 0", "--max-download 0", "--schedule off", "--models-only=false", "--only-org ", "--pin "} {
			if strings.Contains(cmdLine, forbidden) {
				t.Fatalf("seed control %s emitted forbidden reset flag %q: %s", body, forbidden, cmdLine)
			}
		}
		if !strings.Contains(cmdLine, "--min-free-disk 10GB") {
			t.Fatalf("expected default --min-free-disk 10GB in %s: %s", body, cmdLine)
		}
	}

	// 2. CLI-configured <seedHome>/config.json policies are hydrated into loadSeedUIConfig()
	// and preserved across action=on and action=cap (even if localui_config.json only stores storage_budget).
	cliHome := t.TempDir()
	cliJSON := `{
  "enabled": true,
  "max_download_bps": 15000000,
  "bandwidth_schedule": "23:00-07:00=unlimited,07:00-23:00=5MB",
  "pinned_repos": ["Qwen/Qwen3-32B"],
  "models_only": true,
  "only_orgs": ["Qwen", "meta-llama"],
  "min_free_disk_bytes": 25000000000,
  "disable_upnp": true
}`
	if err := os.WriteFile(filepath.Join(cliHome, "config.json"), []byte(cliJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cliHome, "localui_config.json"), []byte(`{"storage_budget":"1TB"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	srvCLI, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       cliHome,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srvCLI.Close()
	hCLI := srvCLI.Handler()

	loaded := srvCLI.loadSeedUIConfig()
	if loaded.MaxDownload != "15MB" || !loaded.ModelsOnly || loaded.OnlyOrg != "Qwen,meta-llama" || loaded.MinFreeDisk != "25GB" || loaded.UPnP == nil || *loaded.UPnP {
		t.Fatalf("failed to hydrate CLI config.json into SeedUIConfig: %+v", loaded)
	}

	for _, body := range []string{`{"action":"on"}`, `{"action":"cap","max_upload":"10MB"}`} {
		rec := postWithCSRF(hCLI, srvCLI.CSRFToken(), "/api/seed/control", body)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("POST /api/seed/control %s failed: %d (%s)", body, rec.Code, rec.Body.String())
		}
		var job Job
		if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
		cmdLine := job.Logs[0]
		for _, want := range []string{
			"--max-download 15MB",
			"--schedule 23:00-07:00=unlimited,07:00-23:00=5MB",
			"--pin Qwen/Qwen3-32B",
			"--models-only",
			"--only-org Qwen,meta-llama",
			"--min-free-disk 25GB",
			"--upnp=false",
		} {
			if !strings.Contains(cmdLine, want) {
				t.Fatalf("seed control %s dropped CLI policy flag %q: %s", body, want, cmdLine)
			}
		}
		if strings.Contains(cmdLine, "--min-free-disk 0") {
			t.Fatalf("seed control %s must never emit --min-free-disk 0: %s", body, cmdLine)
		}
	}
}

func TestWave2RunStartSingleQuantPartialGGUFAndLocalQuants(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell dummy runner test")
	}

	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	root := t.TempDir()
	openfaceDir := filepath.Join(root, "openface-models")
	modelDir := filepath.Join(openfaceDir, "Qwen--Qwen3-8B-GGUF")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}

	q4Data := []byte("GGUF-Q4_K_M-single-quant-pulled-payload")
	q4Sum := sha256.Sum256(q4Data)
	if err := os.WriteFile(filepath.Join(modelDir, "qwen3-8b-Q4_K_M.gguf"), q4Data, 0o644); err != nil {
		t.Fatal(err)
	}
	// Multi-quant manifest lists Q4_K_M, Q8_0, F16, and README.md — ONLY Q4_K_M exists on disk!
	multiManifest := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen3-8B-GGUF",
		RepoType:       "model",
		Revision:       strings.Repeat("d", 40),
		TotalSizeBytes: int64(len(q4Data)) + 8_000_000_000 + 16_000_000_000 + 100,
		InfoHashV2:     strings.Repeat("44", 32),
		Files: []manifest.FileEntry{
			{Path: "qwen3-8b-Q4_K_M.gguf", SizeBytes: int64(len(q4Data)), SHA256: hex.EncodeToString(q4Sum[:])},
			{Path: "qwen3-8b-Q8_0.gguf", SizeBytes: 8_000_000_000, SHA256: strings.Repeat("a", 64)},
			{Path: "qwen3-8b-F16.gguf", SizeBytes: 16_000_000_000, SHA256: strings.Repeat("b", 64)},
			{Path: "README.md", SizeBytes: 100, SHA256: strings.Repeat("c", 64)},
		},
		Security: manifest.AuditSecurity([]manifest.FileEntry{{Path: "qwen3-8b-Q4_K_M.gguf"}}),
	}
	if err := multiManifest.Sign("test-witness", priv); err != nil {
		t.Fatal(err)
	}
	rawM, _ := json.Marshal(multiManifest)
	if err := os.WriteFile(filepath.Join(modelDir, "Qwen--Qwen3-8B-GGUF.manifest.v1.json"), rawM, 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://openface.co",
		TrustedWitnesses: pubHex,
		SeedHome:         t.TempDir(),
		ExecutablePath:   "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.runBinOverride = writeFakeRunnerScript(t)
	srv.scanOptsOverride = &localmodels.ScanOptions{
		OpenFaceDirs:    []string{openfaceDir},
		DisableDefaults: true,
	}
	h := srv.Handler()

	// 1. GET /api/models exposes local_quants for the single-quant GGUF directory.
	recModels := getLoopback(h, "/api/models")
	if recModels.Code != http.StatusOK {
		t.Fatalf("GET /api/models failed: %d (%s)", recModels.Code, recModels.Body.String())
	}
	var modelsResp struct {
		Models []localModelAPIItem `json:"models"`
	}
	if err := json.Unmarshal(recModels.Body.Bytes(), &modelsResp); err != nil {
		t.Fatal(err)
	}
	if len(modelsResp.Models) != 1 || len(modelsResp.Models[0].LocalQuants) != 1 || modelsResp.Models[0].LocalQuants[0].Path != "qwen3-8b-Q4_K_M.gguf" {
		t.Fatalf("expected 1 local_quant (qwen3-8b-Q4_K_M.gguf) from GET /api/models, got %+v", modelsResp.Models)
	}

	// 2. POST /api/run/start WITHOUT selected_paths succeeds (201) on single-quant pulled GGUF dir!
	recRun := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", fmt.Sprintf(`{"repo_id":"Qwen/Qwen3-8B-GGUF","local_dir":%q,"runner":"llama-server"}`, modelDir))
	if recRun.Code != http.StatusCreated {
		t.Fatalf("expected 201 on single-quant pulled GGUF dir (not 422), got %d (%s)", recRun.Code, recRun.Body.String())
	}
	var st localrun.ProcessStatus
	if err := json.Unmarshal(recRun.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(st.ModelPath, "qwen3-8b-Q4_K_M.gguf") {
		t.Fatalf("expected auto-selected model path qwen3-8b-Q4_K_M.gguf, got %q", st.ModelPath)
	}
	_ = srv.runMgr.Stop(st.ID)
}

func TestWave2RunStartAutoOllamaPreservesDefaultPort11434(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell dummy runner test")
	}

	modelDir, pubHex, _ := makeSignedGGUFModelFixture(t, "model.manifest.json", false)
	fakeBinDir := t.TempDir()
	fakeOllama := filepath.Join(fakeBinDir, "ollama")
	if err := os.WriteFile(fakeOllama, []byte("#!/bin/sh\necho \"OLLAMA_HOST=$OLLAMA_HOST\"\nsleep 15\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Restrict PATH so RunnerAuto resolves strictly to RunnerOllama.
	t.Setenv("PATH", fakeBinDir)

	srv, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://openface.co",
		TrustedWitnesses: pubHex,
		SeedHome:         t.TempDir(),
		ExecutablePath:   "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	h := srv.Handler()

	rec := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", fmt.Sprintf(`{"repo_id":"Qwen/Qwen2.5-VL-7B-GGUF","local_dir":%q,"runner":"auto"}`, modelDir))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for RunnerAuto->RunnerOllama, got %d (%s)", rec.Code, rec.Body.String())
	}
	var st localrun.ProcessStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Runner != localrun.RunnerOllama || st.Port != 11434 || st.EndpointURL != "http://127.0.0.1:11434" {
		t.Fatalf("expected RunnerAuto->RunnerOllama to keep port 11434, got runner=%q port=%d url=%q", st.Runner, st.Port, st.EndpointURL)
	}
}

func TestWave2ModelsRemoveOllamaRmAndSameLocalModelPathFallback(t *testing.T) {
	root := t.TempDir()
	ollamaDir := filepath.Join(root, "ollama")
	seedHome := filepath.Join(root, "seed")
	ollamaManifest := filepath.Join(ollamaDir, "manifests", "registry.ollama.ai", "library", "qwen3", "latest")
	ollamaBlob := filepath.Join(ollamaDir, "blobs", "sha256-deadbeef1234")
	for _, p := range []string{filepath.Dir(ollamaManifest), filepath.Dir(ollamaBlob), seedHome} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(ollamaBlob, bytes.Repeat([]byte("Z"), 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ollamaManifest, []byte(`{"config":{"digest":"sha256:cfg","size":64},"layers":[{"digest":"sha256:deadbeef1234","size":4096}]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       seedHome,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.scanOptsOverride = &localmodels.ScanOptions{
		OllamaDir:       ollamaDir,
		SeedHome:        seedHome,
		DisableDefaults: true,
	}
	h := srv.Handler()

	// 1. Missing ollama binary returns clear error without deleting the manifest (preventing orphaned blobs).
	srv.ollamaLookPathFn = func(string) (string, error) { return "", os.ErrNotExist }
	recMissing := postWithCSRF(h, srv.CSRFToken(), "/api/models/remove", fmt.Sprintf(`{"path":%q}`, ollamaManifest))
	if recMissing.Code != http.StatusBadRequest || !strings.Contains(recMissing.Body.String(), "ollama rm qwen3:latest") {
		t.Fatalf("expected 400 with ollama rm guidance when ollama missing, got %d (%s)", recMissing.Code, recMissing.Body.String())
	}
	if _, err := os.Stat(ollamaManifest); err != nil {
		t.Fatalf("manifest must remain intact when ollama binary is missing: %v", err)
	}

	// 2. When ollama is present, handleModelsRemove delegates to `ollama rm qwen3:latest` with OLLAMA_MODELS=ollamaDir!
	var gotBin, gotRepo, gotOllamaDir string
	srv.ollamaLookPathFn = func(string) (string, error) { return "/fake/bin/ollama", nil }
	srv.ollamaRemoveFn = func(_ context.Context, bin, repoID, dir string) error {
		gotBin, gotRepo, gotOllamaDir = bin, repoID, dir
		return nil
	}
	recOK := postWithCSRF(h, srv.CSRFToken(), "/api/models/remove", fmt.Sprintf(`{"path":%q}`, ollamaManifest))
	if recOK.Code != http.StatusOK || !strings.Contains(recOK.Body.String(), `"method":"ollama rm"`) {
		t.Fatalf("expected 200 delegating to ollama rm, got %d (%s)", recOK.Code, recOK.Body.String())
	}
	if gotBin != "/fake/bin/ollama" || gotRepo != "qwen3:latest" || gotOllamaDir != ollamaDir {
		t.Fatalf("unexpected ollama rm invocation: bin=%q repo=%q dir=%q", gotBin, gotRepo, gotOllamaDir)
	}

	// 3. sameLocalModelPath uses os.SameFile fallback on case-insensitive FS while rejecting leaf symlinks.
	caseDir := filepath.Join(root, "CaseCheckDir")
	if err := os.MkdirAll(caseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lowerVariant := filepath.Join(root, "casecheckdir")
	if fi1, err1 := os.Stat(caseDir); err1 == nil {
		if fi2, err2 := os.Stat(lowerVariant); err2 == nil && os.SameFile(fi1, fi2) {
			if !sameLocalModelPath(lowerVariant, caseDir) {
				t.Fatalf("expected sameLocalModelPath to match case-variant alias via os.SameFile")
			}
		}
	}
	if runtime.GOOS != "windows" {
		symAlias := filepath.Join(root, "sym-alias")
		if err := os.Symlink(caseDir, symAlias); err != nil {
			t.Fatal(err)
		}
		if sameLocalModelPath(symAlias, caseDir) {
			t.Fatalf("SECURITY: sameLocalModelPath must not alias through leaf symlink %q", symAlias)
		}
	}
}

func TestWave2ResolveVerifiedManifestIdentityBindingAndWholeDirNoMMProj(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	makeSigned := func(repoType, repoID, subset string, files []manifest.FileEntry) manifest.Manifest {
		m := manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoType:       repoType,
			RepoID:         repoID,
			Subset:         subset,
			Revision:       strings.Repeat("e", 40),
			TotalSizeBytes: 128,
			InfoHashV2:     strings.Repeat("55", 32),
			Files:          files,
			Security:       manifest.AuditSecurity(files),
		}
		if err := m.Sign("test-witness", priv); err != nil {
			t.Fatal(err)
		}
		return m
	}

	dummyFiles := []manifest.FileEntry{{Path: "model.gguf", SizeBytes: 4, SHA256: strings.Repeat("a", 64)}}

	// 1. Identity binding rejects substituted RepoID, wrong RepoType, wrong Subset, and empty m.RepoID!
	cases := []struct {
		name      string
		returned  manifest.Manifest
		reqType   string
		reqRepoID string
		reqSubset string
	}{
		{"wrong_repo_id", makeSigned("model", "evil/Other-Model", "", dummyFiles), "model", "Qwen/Expected-Model", ""},
		{"empty_repo_id", makeSigned("model", "", "", dummyFiles), "model", "Qwen/Expected-Model", ""},
		{"wrong_repo_type", makeSigned("dataset", "Qwen/Expected-Model", "", dummyFiles), "model", "Qwen/Expected-Model", ""},
		{"wrong_subset", makeSigned("model", "Qwen/Expected-Model", "other_sub", dummyFiles), "model", "Qwen/Expected-Model", "eng_Latn"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(catalog.Entry{Manifest: tc.returned})
			srv, err := NewServer(Config{
				ListenAddr:       "127.0.0.1:8787",
				CatalogAPI:       "https://catalog.example.test",
				TrustedWitnesses: pubHex,
				SeedHome:         t.TempDir(),
				ExecutablePath:   "/bin/echo",
				HTTPClient: &http.Client{
					Transport: wave2RoundTripFunc(func(r *http.Request) (*http.Response, error) {
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"application/json"}},
							Body:       io.NopCloser(bytes.NewReader(body)),
						}, nil
					}),
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()

			// Catalog fallback must reject mismatched identity.
			if _, err := srv.resolveVerifiedManifestForLaunch(context.Background(), t.TempDir(), tc.reqType, tc.reqRepoID, tc.reqSubset); err == nil {
				t.Fatalf("SECURITY: expected identity mismatch error for case %s", tc.name)
			}

			// Local manifest in dir with mismatched/empty identity must NOT be loaded!
			localDir := t.TempDir()
			rawLocal, _ := json.Marshal(tc.returned)
			if err := os.WriteFile(filepath.Join(localDir, "bad.manifest.json"), rawLocal, 0o644); err != nil {
				t.Fatal(err)
			}
			if m, ok := loadLocalManifestInDir(localDir, tc.reqType, tc.reqRepoID, tc.reqSubset); ok {
				t.Fatalf("SECURITY: loadLocalManifestInDir accepted mismatched/empty identity %+v for case %s", m.RepoID, tc.name)
			}
		})
	}

	// 2. Whole-dir runner (vllm) with include_mmproj=false MUST NOT reject legitimately manifested mmproj files on disk!
	if runtime.GOOS != "windows" {
		vllmDir := t.TempDir()
		stBytes := []byte("safetensors-weights")
		cfgBytes := []byte(`{"architectures":["Qwen2VL"]}`)
		mmBytes := []byte("manifested-mmproj-file")
		stSum := sha256.Sum256(stBytes)
		cfgSum := sha256.Sum256(cfgBytes)
		mmSum := sha256.Sum256(mmBytes)
		_ = os.WriteFile(filepath.Join(vllmDir, "model.safetensors"), stBytes, 0o644)
		_ = os.WriteFile(filepath.Join(vllmDir, "config.json"), cfgBytes, 0o644)
		_ = os.WriteFile(filepath.Join(vllmDir, "mmproj-vision-F16.gguf"), mmBytes, 0o644)

		vllmFiles := []manifest.FileEntry{
			{Path: "config.json", SizeBytes: int64(len(cfgBytes)), SHA256: hex.EncodeToString(cfgSum[:])},
			{Path: "model.safetensors", SizeBytes: int64(len(stBytes)), SHA256: hex.EncodeToString(stSum[:])},
			{Path: "mmproj-vision-F16.gguf", SizeBytes: int64(len(mmBytes)), SHA256: hex.EncodeToString(mmSum[:])},
		}
		vllmManifest := makeSigned("model", "Qwen/Qwen2.5-VL-7B-Instruct", "", vllmFiles)
		rawVM, _ := json.Marshal(vllmManifest)
		_ = os.WriteFile(filepath.Join(vllmDir, "model.manifest.json"), rawVM, 0o644)

		srv, err := NewServer(Config{
			ListenAddr:       "127.0.0.1:8787",
			CatalogAPI:       "https://openface.co",
			TrustedWitnesses: pubHex,
			SeedHome:         t.TempDir(),
			ExecutablePath:   "/bin/echo",
		})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		srv.runBinOverride = writeFakeRunnerScript(t)
		h := srv.Handler()

		rec := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", fmt.Sprintf(`{"repo_id":"Qwen/Qwen2.5-VL-7B-Instruct","local_dir":%q,"runner":"vllm","include_mmproj":false}`, vllmDir))
		if rec.Code != http.StatusCreated {
			t.Fatalf("expected whole-dir vllm launch with include_mmproj=false to succeed without rejecting manifested mmproj, got %d (%s)", rec.Code, rec.Body.String())
		}
	}
}

func TestWave2SeedConfigClearWithoutDaemonDoesNotResurrectAndMinFreeDiskZero(t *testing.T) {
	// 1. CLI config.json has all controls set; clearing them in UI with apply_daemon=false
	// must persist explicit empty/false/[]/"0" fields in localui_config.json and NEVER
	// resurrect CLI values or snap min_free_disk back to "10GB".
	cliHome := t.TempDir()
	cliJSON := `{
  "enabled": true,
  "max_download_bps": 15000000,
  "bandwidth_schedule": "23:00-07:00=unlimited,07:00-23:00=5MB",
  "pinned_repos": ["Qwen/Qwen3-32B"],
  "models_only": true,
  "only_orgs": ["Qwen", "meta-llama"],
  "min_free_disk_bytes": 25000000000,
  "disable_upnp": true
}`
	if err := os.WriteFile(filepath.Join(cliHome, "config.json"), []byte(cliJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       cliHome,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	h := srv.Handler()

	recClear := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{
		"max_download":"",
		"schedule":"",
		"pin":[],
		"models_only":false,
		"only_org":"",
		"min_free_disk":"",
		"upnp":true,
		"apply_daemon":false
	}`)
	if recClear.Code != http.StatusOK {
		t.Fatalf("clear POST /api/seed/config (apply_daemon=false) failed: %d (%s)", recClear.Code, recClear.Body.String())
	}

	// Verify localui_config.json on disk persisted every cleared key explicitly (no omitempty drop).
	rawDisk, err := os.ReadFile(filepath.Join(cliHome, "localui_config.json"))
	if err != nil {
		t.Fatalf("read localui_config.json: %v", err)
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(rawDisk, &rawMap); err != nil {
		t.Fatalf("unmarshal localui_config.json: %v", err)
	}
	for _, key := range []string{"max_download", "schedule", "pin", "models_only", "only_org", "min_free_disk", "upnp"} {
		if _, ok := rawMap[key]; !ok {
			t.Fatalf("expected %q to be explicitly persisted in localui_config.json, got %s", key, string(rawDisk))
		}
	}
	if string(rawMap["pin"]) != "[]" {
		t.Fatalf("expected cleared pin to persist as [], got %s", string(rawMap["pin"]))
	}
	if string(rawMap["min_free_disk"]) != `"0"` {
		t.Fatalf("expected cleared min_free_disk to persist as \"0\", got %s", string(rawMap["min_free_disk"]))
	}

	// Reload via GET /api/seed/config and verify zero resurrection and min_free_disk stays "0" (not "10GB").
	recReload := getLoopback(h, "/api/seed/config")
	if recReload.Code != http.StatusOK {
		t.Fatalf("GET /api/seed/config failed: %d (%s)", recReload.Code, recReload.Body.String())
	}
	var reloaded SeedUIConfig
	if err := json.Unmarshal(recReload.Body.Bytes(), &reloaded); err != nil {
		t.Fatal(err)
	}
	if reloaded.MaxDownload != "" || reloaded.Schedule != "" || len(reloaded.Pin) != 0 ||
		reloaded.ModelsOnly || reloaded.OnlyOrg != "" || reloaded.MinFreeDisk != "0" ||
		reloaded.UPnP == nil || !*reloaded.UPnP {
		t.Fatalf("cleared controls resurrected or min_free_disk snapped back: %+v (body=%s)", reloaded, recReload.Body.String())
	}

	// 2. CLI daemon config.json with enabled:true and min_free_disk_bytes:0 (e.g. `openface seed on --min-free-disk 0`)
	// must load as MinFreeDisk="0" rather than snapping back to "10GB".
	cliZeroHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(cliZeroHome, "config.json"), []byte(`{"enabled":true,"min_free_disk_bytes":0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	srvZero, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       cliZeroHome,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srvZero.Close()
	if got := srvZero.loadSeedUIConfig().MinFreeDisk; got != "0" {
		t.Fatalf("expected active CLI config with min_free_disk_bytes:0 to stay \"0\", got %q", got)
	}

	// 3. Inactive CLI config.json (enabled:false, min_free_disk_bytes:0) with no localui_config.json
	// still falls back to safe default "10GB".
	cliInactiveHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(cliInactiveHome, "config.json"), []byte(`{"enabled":false,"prompted":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	srvInactive, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       cliInactiveHome,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srvInactive.Close()
	if got := srvInactive.loadSeedUIConfig().MinFreeDisk; got != "10GB" {
		t.Fatalf("expected inactive CLI config without min_free_disk to default to \"10GB\", got %q", got)
	}
}

func TestWave2RunStartMultiMMProjSelectsOnDiskProjector(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell dummy runner test")
	}

	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	modelDir := t.TempDir()
	q4Data := []byte("GGUF-vlm-primary-q4-weights-v044")
	q8MMData := []byte("GGUF-vlm-mmproj-q8_0-on-disk-v044")
	q4Sum := sha256.Sum256(q4Data)
	q8MMSum := sha256.Sum256(q8MMData)

	if err := os.WriteFile(filepath.Join(modelDir, "qwen-vl-Q4_K_M.gguf"), q4Data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, "mmproj-qwen-vl-Q8_0.gguf"), q8MMData, 0o644); err != nil {
		t.Fatal(err)
	}

	// Manifest lists BOTH mmproj-F16 (higher rank, NOT downloaded) and mmproj-Q8_0 (downloaded on disk).
	files := []manifest.FileEntry{
		{Path: "qwen-vl-Q4_K_M.gguf", SizeBytes: int64(len(q4Data)), SHA256: hex.EncodeToString(q4Sum[:])},
		{Path: "mmproj-qwen-vl-F16.gguf", SizeBytes: 1_800_000_000, SHA256: strings.Repeat("a", 64)},
		{Path: "mmproj-qwen-vl-Q8_0.gguf", SizeBytes: int64(len(q8MMData)), SHA256: hex.EncodeToString(q8MMSum[:])},
	}
	vlmManifest := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen2.5-VL-7B-GGUF",
		RepoType:       "model",
		Revision:       strings.Repeat("f", 40),
		TotalSizeBytes: int64(len(q4Data)) + 1_800_000_000 + int64(len(q8MMData)),
		InfoHashV2:     strings.Repeat("66", 32),
		Files:          files,
		Security:       manifest.AuditSecurity(files),
	}
	if err := vlmManifest.Sign("test-witness", priv); err != nil {
		t.Fatal(err)
	}
	rawM, _ := json.Marshal(vlmManifest)
	if err := os.WriteFile(filepath.Join(modelDir, "model.manifest.json"), rawM, 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://openface.co",
		TrustedWitnesses: pubHex,
		SeedHome:         t.TempDir(),
		ExecutablePath:   "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.runBinOverride = writeFakeRunnerScript(t)
	srv.hwMemGBFn = func() int { return 24 }
	h := srv.Handler()

	// Explicit selected_paths with missing mmproj-F16 must cleanly select on-disk mmproj-Q8_0.
	payload := fmt.Sprintf(`{"repo_id":"Qwen/Qwen2.5-VL-7B-GGUF","local_dir":%q,"runner":"llama-server","selected_paths":["qwen-vl-Q4_K_M.gguf"],"include_mmproj":true}`, modelDir)
	rec := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", payload)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 selecting on-disk mmproj-Q8_0 when mmproj-F16 is absent, got %d (%s)", rec.Code, rec.Body.String())
	}
	var st localrun.ProcessStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(st.MMProjPath, "mmproj-qwen-vl-Q8_0.gguf") {
		t.Fatalf("expected on-disk mmproj-qwen-vl-Q8_0.gguf attached, got %q", st.MMProjPath)
	}
	_ = srv.runMgr.Stop(st.ID)

	// When both mmproj-BF16 and mmproj-Q8_0 are on disk (with F16 absent), VRAM-aware selection
	// picks BF16 on 32GB and falls back to Q8_0 on 8GB when BF16 exceeds the budget.
	bf16Data := []byte("GGUF-vlm-mmproj-bf16-on-disk-v044")
	if err := os.WriteFile(filepath.Join(modelDir, "mmproj-qwen-vl-BF16.gguf"), bf16Data, 0o644); err != nil {
		t.Fatal(err)
	}
	vramManifest := &manifest.Manifest{
		RepoID:   "Qwen/Qwen2.5-VL-7B-GGUF",
		RepoType: "model",
		Files: []manifest.FileEntry{
			{Path: "qwen-vl-Q4_K_M.gguf", SizeBytes: 5_500_000_000},
			{Path: "mmproj-qwen-vl-F16.gguf", SizeBytes: 2_000_000_000},
			{Path: "mmproj-qwen-vl-BF16.gguf", SizeBytes: 2_000_000_000},
			{Path: "mmproj-qwen-vl-Q8_0.gguf", SizeBytes: 900_000_000},
		},
	}
	exp32 := expandPresentVLMCompanionsForLaunch(vramManifest, modelDir, []string{"qwen-vl-Q4_K_M.gguf"}, 32)
	if !reflect.DeepEqual(exp32, []string{"qwen-vl-Q4_K_M.gguf", "mmproj-qwen-vl-BF16.gguf"}) {
		t.Fatalf("expected on-disk BF16 selected at 32GB, got %#v", exp32)
	}
	exp8 := expandPresentVLMCompanionsForLaunch(vramManifest, modelDir, []string{"qwen-vl-Q4_K_M.gguf"}, 8)
	if !reflect.DeepEqual(exp8, []string{"qwen-vl-Q4_K_M.gguf", "mmproj-qwen-vl-Q8_0.gguf"}) {
		t.Fatalf("expected on-disk Q8_0 selected under tight 8GB budget, got %#v", exp8)
	}
}

func TestWave2ResolveVerifiedManifestAttestationShadowingAllowUnverifiedAndSubsetSub(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	junkPub, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	junkAtt := manifest.Attestation{
		WitnessID:    "junk-witness",
		PublicKeyHex: hex.EncodeToString(junkPub),
		SignatureHex: strings.Repeat("00", 64),
		SignedAt:     time.Now().UTC(),
	}

	dummyFiles := []manifest.FileEntry{
		{Path: "model.gguf", SizeBytes: 4, SHA256: strings.Repeat("a", 64)},
	}
	makeSigned := func(repoID, subset string) manifest.Manifest {
		m := manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoType:       "model",
			RepoID:         repoID,
			Subset:         subset,
			Revision:       strings.Repeat("e", 40),
			TotalSizeBytes: 4,
			InfoHashV2:     strings.Repeat("77", 32),
			Files:          dummyFiles,
			Security:       manifest.AuditSecurity(dummyFiles),
		}
		if err := m.Sign("trusted-witness", priv); err != nil {
			t.Fatal(err)
		}
		return m
	}

	newMockServer := func(t *testing.T, returned manifest.Manifest, allowUnverified bool) *Server {
		t.Helper()
		body, err := json.Marshal(catalog.Entry{Manifest: returned})
		if err != nil {
			t.Fatal(err)
		}
		srv, err := NewServer(Config{
			ListenAddr:       "127.0.0.1:8787",
			CatalogAPI:       "https://catalog.example.test",
			TrustedWitnesses: pubHex,
			AllowUnverified:  allowUnverified,
			SeedHome:         t.TempDir(),
			ExecutablePath:   "/bin/echo",
			HTTPClient: &http.Client{
				Transport: wave2RoundTripFunc(func(r *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(bytes.NewReader(body)),
					}, nil
				}),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srv.Close)
		return srv
	}

	// (a) Valid trusted witness + extra invalid/junk attestation MUST succeed (L-1 shadowing fix),
	// for both remote catalog fetch and local manifest file.
	shadowed := makeSigned("Qwen/Qwen3-8B-GGUF", "")
	shadowed.Attestations = append([]manifest.Attestation{junkAtt}, shadowed.Attestations...)
	if !shadowed.HasInvalidAttestation() {
		t.Fatal("test fixture must have HasInvalidAttestation() == true")
	}
	srvShadow := newMockServer(t, shadowed, false)
	if _, err := srvShadow.resolveVerifiedManifestForLaunch(context.Background(), t.TempDir(), "model", "Qwen/Qwen3-8B-GGUF", ""); err != nil {
		t.Fatalf("expected valid trusted witness + junk attestation to succeed via catalog, got: %v", err)
	}
	localShadowDir := t.TempDir()
	rawShadow, _ := json.Marshal(shadowed)
	if err := os.WriteFile(filepath.Join(localShadowDir, "model.manifest.json"), rawShadow, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := srvShadow.resolveVerifiedManifestForLaunch(context.Background(), localShadowDir, "model", "Qwen/Qwen3-8B-GGUF", ""); err != nil {
		t.Fatalf("expected valid trusted witness + junk attestation to succeed locally, got: %v", err)
	}

	// (b) AllowUnverified: true + ONLY invalid attestation MUST succeed; AllowUnverified: false MUST reject.
	onlyInvalid := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoType:       "model",
		RepoID:         "Qwen/Qwen3-8B-GGUF",
		Revision:       strings.Repeat("e", 40),
		TotalSizeBytes: 4,
		InfoHashV2:     strings.Repeat("78", 32),
		Files:          dummyFiles,
		Attestations:   []manifest.Attestation{junkAtt},
	}
	srvAllow := newMockServer(t, onlyInvalid, true)
	if _, err := srvAllow.resolveVerifiedManifestForLaunch(context.Background(), t.TempDir(), "model", "Qwen/Qwen3-8B-GGUF", ""); err != nil {
		t.Fatalf("expected AllowUnverified:true with invalid attestation to succeed, got: %v", err)
	}
	srvStrict := newMockServer(t, onlyInvalid, false)
	if _, err := srvStrict.resolveVerifiedManifestForLaunch(context.Background(), t.TempDir(), "model", "Qwen/Qwen3-8B-GGUF", ""); err == nil {
		t.Fatal("SECURITY: expected AllowUnverified:false with only invalid attestation to be rejected")
	}

	// (c) Remote catalog fetch returning a signed subset manifest when full repo (expSubset == "")
	// was requested MUST be rejected (subset-substitution defense).
	signedSubset := makeSigned("Qwen/Qwen3-8B-GGUF", "eng_Latn")
	srvSubset := newMockServer(t, signedSubset, false)
	if _, err := srvSubset.resolveVerifiedManifestForLaunch(context.Background(), t.TempDir(), "model", "Qwen/Qwen3-8B-GGUF", ""); err == nil {
		t.Fatal("SECURITY: remote catalog fetch returning subset manifest for full-repo request must be rejected")
	}

	// (d) Legitimate local subset directory containing its signed subset manifest still works when
	// launched without an explicit subset query, and explicit matching subset also works remotely.
	localSubsetDir := t.TempDir()
	rawSubset, _ := json.Marshal(signedSubset)
	if err := os.WriteFile(filepath.Join(localSubsetDir, "subset.manifest.json"), rawSubset, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := srvSubset.resolveVerifiedManifestForLaunch(context.Background(), localSubsetDir, "model", "Qwen/Qwen3-8B-GGUF", ""); err != nil {
		t.Fatalf("expected legitimate local subset dir without explicit subset query to succeed, got: %v", err)
	}
	if _, err := srvSubset.resolveVerifiedManifestForLaunch(context.Background(), t.TempDir(), "model", "Qwen/Qwen3-8B-GGUF", "eng_Latn"); err != nil {
		t.Fatalf("expected remote fetch with matching explicit subset to succeed, got: %v", err)
	}
}

func TestWave2SeedControlReconcilesSavedClearsOnResumeStartAndCap(t *testing.T) {
	cliHome := t.TempDir()
	cliJSON := `{
  "enabled": true,
  "max_download_bps": 15000000,
  "bandwidth_schedule": "23:00-07:00=unlimited,07:00-23:00=5MB",
  "pinned_repos": ["Qwen/Qwen3-32B"],
  "models_only": true,
  "only_orgs": ["Qwen", "meta-llama"],
  "min_free_disk_bytes": 25000000000,
  "disable_upnp": true
}`
	if err := os.WriteFile(filepath.Join(cliHome, "config.json"), []byte(cliJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       cliHome,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	h := srv.Handler()

	// 0. Before localui_config.json exists, computePendingDaemonResets must emit zero resets.
	if r := srv.computePendingDaemonResets(srv.loadSeedUIConfig()); r != (seedControlResets{}) {
		t.Fatalf("expected zero resets when localui_config.json is absent, got %+v", r)
	}

	// 1. Save partial clears (only_org="" and models_only=false) with apply_daemon=false.
	recPartialSave := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{
		"only_org":"",
		"models_only":false,
		"apply_daemon":false
	}`)
	if recPartialSave.Code != http.StatusOK {
		t.Fatalf("partial clear save failed: %d (%s)", recPartialSave.Code, recPartialSave.Body.String())
	}

	// Clicking Resume / Start / Cap must reset ONLY only_org & models_only while preserving all other CLI controls!
	extractJobCmd := func(t *testing.T, path, body string, wantCode int) string {
		t.Helper()
		rec := postWithCSRF(h, srv.CSRFToken(), path, body)
		if rec.Code != wantCode {
			t.Fatalf("POST %s %s failed: got %d want %d (%s)", path, body, rec.Code, wantCode, rec.Body.String())
		}
		if path == "/api/seed/config" {
			var resp struct {
				Job *Job `json:"job"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Job == nil || len(resp.Job.Logs) == 0 {
				t.Fatalf("missing job in %s response: %s", path, rec.Body.String())
			}
			return resp.Job.Logs[0]
		}
		var job Job
		if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil || len(job.Logs) == 0 {
			t.Fatalf("missing job in %s response: %s", path, rec.Body.String())
		}
		return job.Logs[0]
	}

	partialChecks := []struct {
		name     string
		path     string
		body     string
		wantCode int
	}{
		{"resume", "/api/seed/config", `{"paused":false,"apply_daemon":true}`, http.StatusOK},
		{"start", "/api/seed/control", `{"action":"on"}`, http.StatusAccepted},
		{"cap", "/api/seed/control", `{"action":"cap","max_upload":"10MB"}`, http.StatusAccepted},
	}
	for _, tc := range partialChecks {
		cmdLine := extractJobCmd(t, tc.path, tc.body, tc.wantCode)
		for _, want := range []string{
			"--only-org  ",
			"--models-only=false",
			"--max-download 15MB",
			"--schedule 23:00-07:00=unlimited,07:00-23:00=5MB",
			"--pin Qwen/Qwen3-32B",
			"--min-free-disk 25GB",
			"--upnp=false",
		} {
			if !strings.Contains(cmdLine, want) {
				t.Fatalf("partial-clear %s missing expected flag %q: %s", tc.name, want, cmdLine)
			}
		}
		for _, forbidden := range []string{"--max-download 0", "--schedule off", "--pin  ", "--min-free-disk 0"} {
			if strings.Contains(cmdLine, forbidden) {
				t.Fatalf("partial-clear %s emitted unexpected reset flag %q: %s", tc.name, forbidden, cmdLine)
			}
		}
	}

	// 2. Save ALL controls cleared with apply_daemon=false, then verify Resume / Start / Cap emit all reset flags!
	recFullSave := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{
		"max_download":"",
		"schedule":"",
		"pin":[],
		"models_only":false,
		"only_org":"",
		"min_free_disk":"",
		"upnp":true,
		"apply_daemon":false
	}`)
	if recFullSave.Code != http.StatusOK {
		t.Fatalf("full clear save failed: %d (%s)", recFullSave.Code, recFullSave.Body.String())
	}

	for _, tc := range partialChecks {
		cmdLine := extractJobCmd(t, tc.path, tc.body, tc.wantCode)
		for _, want := range []string{
			"--max-download 0",
			"--schedule off",
			"--pin  ",
			"--models-only=false",
			"--only-org  ",
			"--min-free-disk 0",
			"--upnp=true",
		} {
			if !strings.Contains(cmdLine, want) {
				t.Fatalf("full-clear %s missing required reset flag %q: %s", tc.name, want, cmdLine)
			}
		}
	}
}

func TestWave2SeedUIBudgetPauseAndNewerCLIConfigTakePrecedence(t *testing.T) {
	extractJobCmd := func(t *testing.T, h http.Handler, csrf, path, body string, wantCode int) string {
		t.Helper()
		rec := postWithCSRF(h, csrf, path, body)
		if rec.Code != wantCode {
			t.Fatalf("POST %s %s failed: got %d want %d (%s)", path, body, rec.Code, wantCode, rec.Body.String())
		}
		if path == "/api/seed/config" {
			var resp struct {
				Job *Job `json:"job"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Job == nil || len(resp.Job.Logs) == 0 {
				t.Fatalf("missing job in %s response: %s", path, rec.Body.String())
			}
			return resp.Job.Logs[0]
		}
		var job Job
		if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil || len(job.Logs) == 0 {
			t.Fatalf("missing job in %s response: %s", path, rec.Body.String())
		}
		return job.Logs[0]
	}

	cliJSON := `{
  "enabled": true,
  "max_download_bps": 15000000,
  "bandwidth_schedule": "23:00-07:00=unlimited,07:00-23:00=5MB",
  "pinned_repos": ["Qwen/Qwen3-32B"],
  "models_only": true,
  "only_orgs": ["Qwen"],
  "min_free_disk_bytes": 25000000000,
  "disable_upnp": true
}`

	// 1. UI saves ONLY storage_budget and paused -> CLI writes <seedHome>/config.json ->
	//    loadSeedUIConfig reflects ALL CLI policies AND Start/Resume/Cap emit ZERO reset flags!
	home1 := t.TempDir()
	srv1, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       home1,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv1.Close()
	h1 := srv1.Handler()

	recBudget := postWithCSRF(h1, srv1.CSRFToken(), "/api/seed/config", `{"storage_budget":"1TB"}`)
	if recBudget.Code != http.StatusOK {
		t.Fatalf("storage_budget save failed: %d (%s)", recBudget.Code, recBudget.Body.String())
	}
	srv1.updateSeedPausedState(true)

	// Simulate user configuring policies via CLI (`openface seed on --only-org Qwen ...`).
	daemonPath1 := filepath.Join(home1, "config.json")
	if err := os.WriteFile(daemonPath1, []byte(cliJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	loaded1 := srv1.loadSeedUIConfig()
	if loaded1.StorageBudget != "1TB" || !loaded1.Paused ||
		loaded1.OnlyOrg != "Qwen" || !reflect.DeepEqual(loaded1.Pin, []string{"Qwen/Qwen3-32B"}) ||
		!loaded1.ModelsOnly || loaded1.MaxDownload != "15MB" ||
		loaded1.Schedule != "23:00-07:00=unlimited,07:00-23:00=5MB" ||
		loaded1.MinFreeDisk != "25GB" || loaded1.UPnP == nil || *loaded1.UPnP {
		t.Fatalf("UI budget/pause write masked CLI policies: %+v", loaded1)
	}
	if r := srv1.computePendingDaemonResets(loaded1); r != (seedControlResets{}) {
		t.Fatalf("expected zero pending resets after budget/pause write + CLI config, got %+v", r)
	}

	actions := []struct {
		name     string
		path     string
		body     string
		wantCode int
	}{
		{"start", "/api/seed/control", `{"action":"on"}`, http.StatusAccepted},
		{"resume", "/api/seed/config", `{"paused":false,"apply_daemon":true}`, http.StatusOK},
		{"cap", "/api/seed/control", `{"action":"cap","max_upload":"10MB"}`, http.StatusAccepted},
	}
	for _, tc := range actions {
		cmdLine := extractJobCmd(t, h1, srv1.CSRFToken(), tc.path, tc.body, tc.wantCode)
		for _, want := range []string{
			"--max-download 15MB",
			"--schedule 23:00-07:00=unlimited,07:00-23:00=5MB",
			"--pin Qwen/Qwen3-32B",
			"--models-only",
			"--only-org Qwen",
			"--min-free-disk 25GB",
			"--upnp=false",
		} {
			if !strings.Contains(cmdLine, want) {
				t.Fatalf("case 1 %s dropped CLI policy flag %q: %s", tc.name, want, cmdLine)
			}
		}
		for _, forbidden := range []string{"--max-download 0", "--schedule off", "--pin  ", "--models-only=false", "--only-org  ", "--min-free-disk 0", "--upnp=true"} {
			if strings.Contains(cmdLine, forbidden) {
				t.Fatalf("case 1 %s emitted forbidden reset flag %q: %s", tc.name, forbidden, cmdLine)
			}
		}
	}

	// 2. UI explicitly saves cleared controls -> user later updates CLI <seedHome>/config.json ->
	//    newer CLI config takes precedence in BOTH loadSeedUIConfig and computePendingDaemonResets!
	home2 := t.TempDir()
	srv2, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       home2,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv2.Close()
	h2 := srv2.Handler()

	recUIClear := postWithCSRF(h2, srv2.CSRFToken(), "/api/seed/config", `{
		"storage_budget":"2TB",
		"max_download":"",
		"schedule":"",
		"pin":[],
		"models_only":false,
		"only_org":"",
		"min_free_disk":"",
		"upnp":true,
		"apply_daemon":false
	}`)
	if recUIClear.Code != http.StatusOK {
		t.Fatalf("explicit UI control clear failed: %d (%s)", recUIClear.Code, recUIClear.Body.String())
	}

	// Write a strictly newer CLI config.json (simulating later `openface seed on ...` via CLI).
	daemonPath2 := filepath.Join(home2, "config.json")
	if err := os.WriteFile(daemonPath2, []byte(cliJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().UTC().Add(5 * time.Second)
	if err := os.Chtimes(daemonPath2, future, future); err != nil {
		t.Fatal(err)
	}

	loaded2 := srv2.loadSeedUIConfig()
	if loaded2.StorageBudget != "2TB" ||
		loaded2.OnlyOrg != "Qwen" || !reflect.DeepEqual(loaded2.Pin, []string{"Qwen/Qwen3-32B"}) ||
		!loaded2.ModelsOnly || loaded2.MaxDownload != "15MB" ||
		loaded2.Schedule != "23:00-07:00=unlimited,07:00-23:00=5MB" ||
		loaded2.MinFreeDisk != "25GB" || loaded2.UPnP == nil || *loaded2.UPnP {
		t.Fatalf("newer CLI config.json did not take precedence over older UI control save: %+v", loaded2)
	}
	if r := srv2.computePendingDaemonResets(loaded2); r != (seedControlResets{}) {
		t.Fatalf("expected zero pending resets when CLI config.json is strictly newer, got %+v", r)
	}

	for _, tc := range actions {
		cmdLine := extractJobCmd(t, h2, srv2.CSRFToken(), tc.path, tc.body, tc.wantCode)
		for _, want := range []string{
			"--max-download 15MB",
			"--schedule 23:00-07:00=unlimited,07:00-23:00=5MB",
			"--pin Qwen/Qwen3-32B",
			"--models-only",
			"--only-org Qwen",
			"--min-free-disk 25GB",
			"--upnp=false",
		} {
			if !strings.Contains(cmdLine, want) {
				t.Fatalf("case 2 %s wiped newer CLI policy flag %q: %s", tc.name, want, cmdLine)
			}
		}
		for _, forbidden := range []string{"--max-download 0", "--schedule off", "--pin  ", "--models-only=false", "--only-org  ", "--min-free-disk 0", "--upnp=true"} {
			if strings.Contains(cmdLine, forbidden) {
				t.Fatalf("case 2 %s emitted forbidden reset flag %q: %s", tc.name, forbidden, cmdLine)
			}
		}
	}
}

func TestWave2SingleSegmentReposAndDotDotRejection(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	mockClient := &http.Client{
		Transport: wave2RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Path {
			case "/api/v1/repos/model/gpt2":
				rec.Header().Set("Content-Type", "application/json")
				_, _ = rec.WriteString(`{"manifest":{"repo_id":"gpt2","repo_type":"model","files":[{"path":"gpt2-Q4_K_M.gguf","size_bytes":100}]}}`)
			case "/api/v1/repos/dataset/squad":
				rec.Header().Set("Content-Type", "application/json")
				_, _ = rec.WriteString(`{"manifest":{"repo_id":"squad","repo_type":"dataset","files":[{"path":"train.parquet","size_bytes":100}]}}`)
			default:
				rec.WriteHeader(http.StatusNotFound)
			}
			return rec.Result(), nil
		}),
	}

	srv, err := NewServer(Config{
		ListenAddr:       "127.0.0.1:8787",
		CatalogAPI:       "https://openface.co",
		TrustedWitnesses: pubHex,
		SeedHome:         t.TempDir(),
		ExecutablePath:   "/bin/echo",
		HTTPClient:       mockClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	h := srv.Handler()

	// 1. handleCatalogRepo accepts 1-segment repos (gpt2, squad) and rejects invalid/dotdot IDs.
	for _, tc := range []struct {
		repoType string
		repoID   string
	}{
		{"model", "gpt2"},
		{"dataset", "squad"},
	} {
		rec := getLoopback(h, fmt.Sprintf("/api/catalog/repo?type=%s&repo=%s", tc.repoType, url.QueryEscape(tc.repoID)))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"`+tc.repoID+`"`) {
			t.Fatalf("handleCatalogRepo(%s/%s): expected 200, got %d (%s)", tc.repoType, tc.repoID, rec.Code, rec.Body.String())
		}
	}

	invalidRepoIDs := []string{"foo..bar/baz", "foo..bar", "a/b/c", ".hidden", "org/.hidden", "../etc/passwd", "-flag"}
	for _, bad := range invalidRepoIDs {
		if isValidRepoID(bad) {
			t.Fatalf("isValidRepoID(%q) must return false", bad)
		}
		recCat := getLoopback(h, "/api/catalog/repo?type=model&repo="+url.QueryEscape(bad))
		if recCat.Code != http.StatusBadRequest {
			t.Fatalf("handleCatalogRepo(%q): expected 400, got %d (%s)", bad, recCat.Code, recCat.Body.String())
		}
		recPull := postWithCSRF(h, srv.CSRFToken(), "/api/jobs/pull", fmt.Sprintf(`{"repo_id":%q}`, bad))
		if recPull.Code != http.StatusBadRequest {
			t.Fatalf("handlePullJob(%q): expected 400, got %d (%s)", bad, recPull.Code, recPull.Body.String())
		}
		recRm := postWithCSRF(h, srv.CSRFToken(), "/api/seed/rm", fmt.Sprintf(`{"repo":%q}`, bad))
		if recRm.Code != http.StatusBadRequest {
			t.Fatalf("handleSeedRemove(%q): expected 400, got %d (%s)", bad, recRm.Code, recRm.Body.String())
		}
	}

	// 2. handlePullJob & handleSeedRemove accept 1-segment repos (gpt2, squad).
	for _, tc := range []struct {
		repoType string
		repoID   string
	}{
		{"model", "gpt2"},
		{"dataset", "squad"},
	} {
		recPull := postWithCSRF(h, srv.CSRFToken(), "/api/jobs/pull", fmt.Sprintf(`{"repo_id":%q,"repo_type":%q}`, tc.repoID, tc.repoType))
		if recPull.Code != http.StatusAccepted {
			t.Fatalf("handlePullJob(%s/%s): expected 202, got %d (%s)", tc.repoType, tc.repoID, recPull.Code, recPull.Body.String())
		}
		var pullJob Job
		if err := json.Unmarshal(recPull.Body.Bytes(), &pullJob); err != nil || len(pullJob.Logs) == 0 || !strings.Contains(pullJob.Logs[0], "--repo "+tc.repoID) {
			t.Fatalf("handlePullJob(%s/%s): unexpected job logs %v", tc.repoType, tc.repoID, pullJob.Logs)
		}

		recRm := postWithCSRF(h, srv.CSRFToken(), "/api/seed/rm", fmt.Sprintf(`{"repo":%q}`, tc.repoID))
		if recRm.Code != http.StatusAccepted {
			t.Fatalf("handleSeedRemove(%s): expected 202, got %d (%s)", tc.repoID, recRm.Code, recRm.Body.String())
		}
		var rmJob Job
		if err := json.Unmarshal(recRm.Body.Bytes(), &rmJob); err != nil || len(rmJob.Logs) == 0 || !strings.Contains(rmJob.Logs[0], "seed rm ") || !strings.Contains(rmJob.Logs[0], tc.repoID) {
			t.Fatalf("handleSeedRemove(%s): unexpected job logs %v", tc.repoID, rmJob.Logs)
		}
	}

	// 3. normalizePinList accepts 1-segment & prefixed pins (gpt2, squad, dataset/squad, model/gpt2) and rejects invalid/dotdot entries.
	gotPins, err := normalizePinList([]string{"gpt2", "squad", "dataset/squad", "model/gpt2", "Qwen/Qwen3-32B", "dataset/HuggingFaceFW/fineweb-2"})
	if err != nil {
		t.Fatalf("normalizePinList valid entries failed: %v", err)
	}
	wantPins := []string{"gpt2", "squad", "dataset/squad", "model/gpt2", "Qwen/Qwen3-32B", "dataset/HuggingFaceFW/fineweb-2"}
	if !reflect.DeepEqual(gotPins, wantPins) {
		t.Fatalf("normalizePinList mismatch:\n got: %#v\nwant: %#v", gotPins, wantPins)
	}
	for _, badPin := range append(append([]string(nil), invalidRepoIDs...), "model/a/b/c", "dataset/foo..bar", "model/.hidden") {
		_, err := normalizePinList([]string{badPin})
		if err == nil {
			t.Fatalf("normalizePinList(%q) must reject invalid pin", badPin)
		}
		if !strings.Contains(err.Error(), "expected repo or org/repo") {
			t.Fatalf("normalizePinList(%q) error should mention 'expected repo or org/repo', got: %v", badPin, err)
		}
	}

	// 4. handleRunStart accepts 1-segment repo_id ("gpt2") and rejects invalid/dotdot repo_id.
	modelDir := t.TempDir()
	ggufBytes := []byte("GGUF-gpt2-single-segment-test")
	ggufSum := sha256.Sum256(ggufBytes)
	if err := os.WriteFile(filepath.Join(modelDir, "gpt2-Q4_K_M.gguf"), ggufBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	files := []manifest.FileEntry{
		{Path: "gpt2-Q4_K_M.gguf", SizeBytes: int64(len(ggufBytes)), SHA256: hex.EncodeToString(ggufSum[:])},
	}
	gpt2Manifest := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoType:       "model",
		RepoID:         "gpt2",
		Revision:       strings.Repeat("a", 40),
		TotalSizeBytes: int64(len(ggufBytes)),
		InfoHashV2:     strings.Repeat("88", 32),
		Files:          files,
		Security:       manifest.AuditSecurity(files),
	}
	if err := gpt2Manifest.Sign("test-witness", priv); err != nil {
		t.Fatal(err)
	}
	rawM, _ := json.Marshal(gpt2Manifest)
	if err := os.WriteFile(filepath.Join(modelDir, "gpt2.manifest.json"), rawM, 0o644); err != nil {
		t.Fatal(err)
	}

	for _, bad := range invalidRepoIDs {
		recBadRun := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", fmt.Sprintf(`{"repo_id":%q,"local_dir":%q,"runner":"llama-server"}`, bad, modelDir))
		if recBadRun.Code != http.StatusBadRequest {
			t.Fatalf("handleRunStart(%q): expected 400, got %d (%s)", bad, recBadRun.Code, recBadRun.Body.String())
		}
	}

	if runtime.GOOS != "windows" {
		srv.runBinOverride = writeFakeRunnerScript(t)
		recRun := postWithCSRF(h, srv.CSRFToken(), "/api/run/start", fmt.Sprintf(`{"repo_id":"gpt2","local_dir":%q,"runner":"llama-server"}`, modelDir))
		if recRun.Code != http.StatusCreated {
			t.Fatalf("handleRunStart(gpt2): expected 201, got %d (%s)", recRun.Code, recRun.Body.String())
		}
		var st localrun.ProcessStatus
		if err := json.Unmarshal(recRun.Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		_ = srv.runMgr.Stop(st.ID)
	}
}

func TestWave2DaemonPolicyHashNonPolicyRewriteStaleMtimeAndPartialApplyMinFreeZero(t *testing.T) {
	// 0. Unit checks for computeDaemonPolicyHash: empty returns "", non-policy fields excluded, policy edits change hash.
	if got := computeDaemonPolicyHash(nil); got != "" {
		t.Fatalf("expected empty hash for nil config, got %q", got)
	}
	basePolicyJSON := []byte(`{
  "enabled": true,
  "prompted": true,
  "autostart": true,
  "max_upload_bps": 5000000,
  "max_download_bps": 15000000,
  "bandwidth_schedule": "23:00-07:00=unlimited,07:00-23:00=5MB",
  "pinned_repos": ["Qwen/Qwen3-32B"],
  "models_only": true,
  "only_orgs": ["Qwen"],
  "min_free_disk_bytes": 25000000000,
  "disable_upnp": true
}`)
	nonPolicyMutatedJSON := []byte(`{
  "enabled": false,
  "prompted": false,
  "autostart": false,
  "max_upload_bps": 2000000,
  "storage_budget_bytes": 500000000000,
  "listen_port": 6999,
  "max_download_bps": 15000000,
  "bandwidth_schedule": "23:00-07:00=unlimited,07:00-23:00=5MB",
  "pinned_repos": ["qwen/qwen3-32b"],
  "models_only": true,
  "only_orgs": ["qwen"],
  "min_free_disk_bytes": 25000000000,
  "disable_upnp": true
}`)
	policyMutatedJSON := []byte(`{
  "enabled": true,
  "max_download_bps": 15000000,
  "bandwidth_schedule": "23:00-07:00=unlimited,07:00-23:00=5MB",
  "pinned_repos": ["Qwen/Qwen3-32B"],
  "models_only": true,
  "only_orgs": ["Qwen", "deepseek-ai"],
  "min_free_disk_bytes": 25000000000,
  "disable_upnp": true
}`)
	hBase := computeDaemonPolicyHash(basePolicyJSON)
	hNonPolicy := computeDaemonPolicyHash(nonPolicyMutatedJSON)
	hPolicyMut := computeDaemonPolicyHash(policyMutatedJSON)
	if hBase == "" || hBase != hNonPolicy {
		t.Fatalf("non-policy config changes must keep identical DaemonPolicyHash: base=%q nonPolicy=%q", hBase, hNonPolicy)
	}
	if hPolicyMut == "" || hPolicyMut == hBase {
		t.Fatalf("policy config change must produce different DaemonPolicyHash: base=%q mutated=%q", hBase, hPolicyMut)
	}

	extractJobCmd := func(t *testing.T, h http.Handler, csrf, path, body string, wantCode int) string {
		t.Helper()
		rec := postWithCSRF(h, csrf, path, body)
		if rec.Code != wantCode {
			t.Fatalf("POST %s %s failed: got %d want %d (%s)", path, body, rec.Code, wantCode, rec.Body.String())
		}
		if path == "/api/seed/config" {
			var resp struct {
				Job *Job `json:"job"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Job == nil || len(resp.Job.Logs) == 0 {
				t.Fatalf("missing job in %s response: %s", path, rec.Body.String())
			}
			return resp.Job.Logs[0]
		}
		var job Job
		if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil || len(job.Logs) == 0 {
			t.Fatalf("missing job in %s response: %s", path, rec.Body.String())
		}
		return job.Logs[0]
	}

	// (1) Save cleared controls (apply_daemon=false) -> `seed off` rewrites config.json with a strictly NEWER mtime
	//     changing only non-policy fields (enabled/autostart/max_upload_bps) -> UI preserves unsynced cleared
	//     controls and reconciles them on Resume!
	home1 := t.TempDir()
	daemonPath1 := filepath.Join(home1, "config.json")
	if err := os.WriteFile(daemonPath1, basePolicyJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	srv1, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       home1,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv1.Close()
	h1 := srv1.Handler()

	recSave1 := postWithCSRF(h1, srv1.CSRFToken(), "/api/seed/config", `{
		"only_org":"",
		"models_only":false,
		"apply_daemon":false
	}`)
	if recSave1.Code != http.StatusOK {
		t.Fatalf("save cleared controls failed: %d (%s)", recSave1.Code, recSave1.Body.String())
	}

	// Simulate `openface seed off` rewriting config.json with a strictly newer mtime (+10s)
	// while keeping all policy fields identical.
	if err := os.WriteFile(daemonPath1, nonPolicyMutatedJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().UTC().Add(10 * time.Second)
	if err := os.Chtimes(daemonPath1, future, future); err != nil {
		t.Fatal(err)
	}

	loaded1 := srv1.loadSeedUIConfig()
	if loaded1.OnlyOrg != "" || loaded1.ModelsOnly {
		t.Fatalf("non-policy `seed off` rewrite wiped unsynced UI clears: %+v", loaded1)
	}
	if loaded1.MaxDownload != "15MB" || loaded1.MinFreeDisk != "25GB" {
		t.Fatalf("unrelated CLI policies should still be preserved: %+v", loaded1)
	}
	resets1 := srv1.computePendingDaemonResets(loaded1)
	if !resets1.OnlyOrg || !resets1.ModelsOnly || resets1.MaxDownload || resets1.Schedule || resets1.Pin || resets1.MinFreeDisk {
		t.Fatalf("expected pending resets only for only_org & models_only after `seed off`, got %+v", resets1)
	}
	resumeCmd1 := extractJobCmd(t, h1, srv1.CSRFToken(), "/api/seed/config", `{"paused":false,"apply_daemon":true}`, http.StatusOK)
	for _, want := range []string{"--only-org  ", "--models-only=false", "--max-download 15MB", "--min-free-disk 25GB"} {
		if !strings.Contains(resumeCmd1, want) {
			t.Fatalf("Resume after `seed off` missing expected flag %q: %s", want, resumeCmd1)
		}
	}

	// (2) Same-millisecond / older-mtime CLI policy edit -> DaemonPolicyHash mismatch ->
	//     CLI wins cleanly in loadSeedUIConfig with ZERO stale resets!
	home2 := t.TempDir()
	daemonPath2 := filepath.Join(home2, "config.json")
	if err := os.WriteFile(daemonPath2, basePolicyJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	srv2, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       home2,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv2.Close()
	h2 := srv2.Handler()

	recSave2 := postWithCSRF(h2, srv2.CSRFToken(), "/api/seed/config", `{
		"max_download":"",
		"schedule":"",
		"pin":[],
		"models_only":false,
		"only_org":"",
		"min_free_disk":"",
		"upnp":true,
		"apply_daemon":false
	}`)
	if recSave2.Code != http.StatusOK {
		t.Fatalf("save clears failed: %d (%s)", recSave2.Code, recSave2.Body.String())
	}

	// Simulate CLI editing a policy field with an OLDER mtime (-10s, defeating wall-clock mtime checks!).
	if err := os.WriteFile(daemonPath2, policyMutatedJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-10 * time.Second)
	if err := os.Chtimes(daemonPath2, past, past); err != nil {
		t.Fatal(err)
	}

	loaded2 := srv2.loadSeedUIConfig()
	if loaded2.OnlyOrg != "Qwen,deepseek-ai" || !loaded2.ModelsOnly || loaded2.MaxDownload != "15MB" ||
		loaded2.MinFreeDisk != "25GB" || loaded2.UPnP == nil || *loaded2.UPnP {
		t.Fatalf("CLI policy edit with older mtime did not win via DaemonPolicyHash: %+v", loaded2)
	}
	if r := srv2.computePendingDaemonResets(loaded2); r != (seedControlResets{}) {
		t.Fatalf("expected ZERO stale resets after CLI policy edit, got %+v", r)
	}
	startCmd2 := extractJobCmd(t, h2, srv2.CSRFToken(), "/api/seed/control", `{"action":"on"}`, http.StatusAccepted)
	for _, want := range []string{"--only-org Qwen,deepseek-ai", "--models-only", "--max-download 15MB", "--min-free-disk 25GB", "--upnp=false"} {
		if !strings.Contains(startCmd2, want) {
			t.Fatalf("Start after older-mtime CLI edit dropped flag %q: %s", want, startCmd2)
		}
	}
	for _, forbidden := range []string{"--max-download 0", "--schedule off", "--pin  ", "--models-only=false", "--only-org  ", "--min-free-disk 0", "--upnp=true"} {
		if strings.Contains(startCmd2, forbidden) {
			t.Fatalf("Start after older-mtime CLI edit emitted stale reset %q: %s", forbidden, startCmd2)
		}
	}

	// (3) Partial POST /api/seed/config {"only_org":"Qwen","apply_daemon":true} while daemon is stopped
	//     with explicit min_free_disk_bytes: 0 does NOT reset unrelated controls or overwrite min_free_disk_bytes: 0 to 10GB!
	for _, tc := range []struct {
		name           string
		daemonJSON     string
		wantFlags      []string
		forbiddenFlags []string
	}{
		{
			name:       "stopped_minimal_min_free_zero",
			daemonJSON: `{"enabled":false,"min_free_disk_bytes":0}`,
			wantFlags:  []string{"--only-org Qwen"},
			forbiddenFlags: []string{
				"--max-download 0",
				"--schedule off",
				"--pin ",
				"--models-only=false",
				"--min-free-disk 10GB",
				"--min-free-disk 0",
			},
		},
		{
			name: "stopped_with_other_policies_and_min_free_zero",
			daemonJSON: `{
  "enabled": false,
  "max_download_bps": 15000000,
  "pinned_repos": ["Qwen/Qwen3-32B"],
  "min_free_disk_bytes": 0,
  "disable_upnp": true
}`,
			wantFlags: []string{"--only-org Qwen", "--max-download 15MB", "--pin Qwen/Qwen3-32B", "--upnp=false"},
			forbiddenFlags: []string{
				"--max-download 0",
				"--schedule off",
				"--pin  ",
				"--models-only=false",
				"--min-free-disk 10GB",
				"--min-free-disk 0",
				"--upnp=true",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home3 := t.TempDir()
			daemonPath3 := filepath.Join(home3, "config.json")
			if err := os.WriteFile(daemonPath3, []byte(tc.daemonJSON), 0o600); err != nil {
				t.Fatal(err)
			}
			srv3, err := NewServer(Config{
				ListenAddr:     "127.0.0.1:8787",
				CatalogAPI:     "https://openface.co",
				SeedHome:       home3,
				ExecutablePath: "/bin/echo",
			})
			if err != nil {
				t.Fatal(err)
			}
			defer srv3.Close()
			h3 := srv3.Handler()

			// loadSeedUIConfig must honor explicit min_free_disk_bytes: 0 even when enabled: false.
			if got := srv3.loadSeedUIConfig().MinFreeDisk; got != "0" {
				t.Fatalf("expected stopped daemon config with explicit min_free_disk_bytes:0 to load as \"0\", got %q", got)
			}

			recPart := postWithCSRF(h3, srv3.CSRFToken(), "/api/seed/config", `{"only_org":"Qwen","apply_daemon":true}`)
			if recPart.Code != http.StatusOK {
				t.Fatalf("partial apply_daemon failed: %d (%s)", recPart.Code, recPart.Body.String())
			}
			var partResp struct {
				OnlyOrg     string `json:"only_org"`
				MinFreeDisk string `json:"min_free_disk"`
				Job         *Job   `json:"job"`
			}
			if err := json.Unmarshal(recPart.Body.Bytes(), &partResp); err != nil || partResp.Job == nil || len(partResp.Job.Logs) == 0 {
				t.Fatalf("unexpected partial apply response: %s", recPart.Body.String())
			}
			if partResp.OnlyOrg != "Qwen" || partResp.MinFreeDisk != "0" {
				t.Fatalf("partial apply corrupted fields: only_org=%q min_free_disk=%q", partResp.OnlyOrg, partResp.MinFreeDisk)
			}
			cmdLine := partResp.Job.Logs[0]
			for _, want := range tc.wantFlags {
				if !strings.Contains(cmdLine, want) {
					t.Fatalf("partial apply missing expected flag %q: %s", want, cmdLine)
				}
			}
			for _, forbidden := range tc.forbiddenFlags {
				if strings.Contains(cmdLine, forbidden) {
					t.Fatalf("partial apply emitted forbidden flag %q: %s", forbidden, cmdLine)
				}
			}

			// Verify localui_config.json NEVER speculatively overwrites DaemonPolicyHash to targetHash
			// before `seed on` actually updates config.json; with /bin/echo (which leaves config.json
			// unchanged), DaemonPolicyHash remains equal to the factual on-disk config.json hash so
			// saved UI controls stay intact.
			rawUI, err := os.ReadFile(filepath.Join(home3, "localui_config.json"))
			if err != nil {
				t.Fatalf("read localui_config.json: %v", err)
			}
			var savedUI SeedUIConfig
			if err := json.Unmarshal(rawUI, &savedUI); err != nil {
				t.Fatalf("unmarshal localui_config.json: %v", err)
			}
			wantPrevHash := computeDaemonPolicyHash([]byte(tc.daemonJSON))
			if savedUI.DaemonPolicyHash != wantPrevHash || savedUI.DaemonPolicyHash == "" {
				t.Fatalf("expected persisted DaemonPolicyHash=%q (factual prev hash), got %q", wantPrevHash, savedUI.DaemonPolicyHash)
			}
			if reloaded := srv3.loadSeedUIConfig(); reloaded.OnlyOrg != "Qwen" || reloaded.MinFreeDisk != "0" {
				t.Fatalf("expected saved UI controls to stay intact after non-mutating job, got %+v", reloaded)
			}
		})
	}
}

func waitForJobTerminalStatus(t *testing.T, srv *Server, jobID string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		j, ok := srv.jobs[jobID]
		status := ""
		if ok {
			status = j.Status
		}
		srv.mu.Unlock()
		if ok && status != "running" {
			return status
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for job %s to finish", jobID)
	return ""
}

func writeFakeSeedExecScript(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell test script requires Unix")
	}
	p := filepath.Join(t.TempDir(), "fake-openface.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("write fake seed script: %v", err)
	}
	return p
}

func readDiskSeedUIConfig(t *testing.T, seedHome string) SeedUIConfig {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(seedHome, "localui_config.json"))
	if err != nil {
		t.Fatalf("read localui_config.json: %v", err)
	}
	var cfg SeedUIConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal localui_config.json: %v", err)
	}
	return cfg
}

func TestWave2PendingPolicyUpdateFailedCanceledResumeControlAndConcurrent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell subprocess tests require Unix")
	}

	initialDaemonJSON := `{
  "enabled": true,
  "only_orgs": ["meta-llama"],
  "models_only": true,
  "min_free_disk_bytes": 20000000000
}`
	initialHash := computeDaemonPolicyHash([]byte(initialDaemonJSON))

	// (a1) POST /api/seed/config with apply_daemon=true where `seed on` FAILS (non-zero exit)
	// before writing config.json MUST NOT wipe previously saved or newly submitted UI controls.
	t.Run("failed_seed_on_does_not_wipe_controls", func(t *testing.T) {
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(initialDaemonJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		srv, err := NewServer(Config{
			ListenAddr:     "127.0.0.1:8787",
			CatalogAPI:     "https://openface.co",
			SeedHome:       home,
			ExecutablePath: writeFakeSeedExecScript(t, `echo "simulated seed on failure" >&2; exit 1`),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		h := srv.Handler()

		// Save a prior control with apply_daemon=false first.
		recPrev := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{"pin":["Qwen/Qwen3-32B"],"apply_daemon":false}`)
		if recPrev.Code != http.StatusOK {
			t.Fatalf("save prior control failed: %d (%s)", recPrev.Code, recPrev.Body.String())
		}

		// Now apply another control with apply_daemon=true while `seed on` fails.
		recApply := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{"only_org":"Qwen","apply_daemon":true}`)
		if recApply.Code != http.StatusOK {
			t.Fatalf("apply_daemon failed: %d (%s)", recApply.Code, recApply.Body.String())
		}
		var resp struct {
			Job *Job `json:"job"`
		}
		if err := json.Unmarshal(recApply.Body.Bytes(), &resp); err != nil || resp.Job == nil {
			t.Fatalf("missing job in response: %s", recApply.Body.String())
		}
		if st := waitForJobTerminalStatus(t, srv, resp.Job.ID); st != "failed" {
			t.Fatalf("expected job status failed, got %q", st)
		}

		diskUI := readDiskSeedUIConfig(t, home)
		if diskUI.DaemonPolicyHash != initialHash {
			t.Fatalf("failed seed on corrupted DaemonPolicyHash: got %q want %q", diskUI.DaemonPolicyHash, initialHash)
		}
		loaded := srv.loadSeedUIConfig()
		if loaded.OnlyOrg != "Qwen" || !reflect.DeepEqual(loaded.Pin, []string{"Qwen/Qwen3-32B"}) {
			t.Fatalf("failed seed on wiped saved UI controls: %+v", loaded)
		}
		if !reflect.DeepEqual(loaded.ExplicitControls, []string{"only_org", "pin"}) {
			t.Fatalf("failed seed on wiped explicit_controls: %+v", loaded.ExplicitControls)
		}
		if pending := srv.snapshotPendingPolicyUpdates(); len(pending) != 0 {
			t.Fatalf("expected pendingPolicyUpdates to be empty after failure, got %+v", pending)
		}
	})

	// (a2) POST /api/seed/config with apply_daemon=true where `seed on` writes config.json
	// and THEN fails during daemon launch updates DaemonPolicyHash so controls stay valid.
	t.Run("failed_seed_on_after_config_write_advances_hash", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, "config.json")
		if err := os.WriteFile(cfgPath, []byte(initialDaemonJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		targetDaemonJSON := `{"enabled":true,"only_orgs":["Qwen"],"models_only":true,"min_free_disk_bytes":20000000000}`
		wantTargetHash := computeDaemonPolicyHash([]byte(targetDaemonJSON))
		script := fmt.Sprintf(`cat > %q <<'EOF'
%s
EOF
echo "daemon start failed after config write" >&2
exit 1`, cfgPath, targetDaemonJSON)
		srv, err := NewServer(Config{
			ListenAddr:     "127.0.0.1:8787",
			CatalogAPI:     "https://openface.co",
			SeedHome:       home,
			ExecutablePath: writeFakeSeedExecScript(t, script),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		h := srv.Handler()

		recApply := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{"only_org":"Qwen","apply_daemon":true}`)
		if recApply.Code != http.StatusOK {
			t.Fatalf("apply_daemon failed: %d (%s)", recApply.Code, recApply.Body.String())
		}
		var resp struct {
			Job *Job `json:"job"`
		}
		if err := json.Unmarshal(recApply.Body.Bytes(), &resp); err != nil || resp.Job == nil {
			t.Fatalf("missing job: %s", recApply.Body.String())
		}
		if st := waitForJobTerminalStatus(t, srv, resp.Job.ID); st != "failed" {
			t.Fatalf("expected job status failed, got %q", st)
		}

		diskUI := readDiskSeedUIConfig(t, home)
		if diskUI.DaemonPolicyHash != wantTargetHash {
			t.Fatalf("expected DaemonPolicyHash=%q after config.json write + launch failure, got %q", wantTargetHash, diskUI.DaemonPolicyHash)
		}
		loaded := srv.loadSeedUIConfig()
		if loaded.OnlyOrg != "Qwen" || !reflect.DeepEqual(loaded.ExplicitControls, []string{"only_org"}) {
			t.Fatalf("controls should remain valid when config.json reached targetHash: %+v", loaded)
		}
	})

	// (a3) Canceled `seed on` job MUST NOT wipe saved UI controls (both before and after config.json write).
	t.Run("canceled_seed_on_does_not_wipe_controls", func(t *testing.T) {
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(initialDaemonJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		srv, err := NewServer(Config{
			ListenAddr:     "127.0.0.1:8787",
			CatalogAPI:     "https://openface.co",
			SeedHome:       home,
			ExecutablePath: writeFakeSeedExecScript(t, `exec sleep 30`),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		h := srv.Handler()

		recApply := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{"only_org":"Qwen","apply_daemon":true}`)
		if recApply.Code != http.StatusOK {
			t.Fatalf("apply_daemon failed: %d (%s)", recApply.Code, recApply.Body.String())
		}
		var resp struct {
			Job *Job `json:"job"`
		}
		if err := json.Unmarshal(recApply.Body.Bytes(), &resp); err != nil || resp.Job == nil {
			t.Fatalf("missing job: %s", recApply.Body.String())
		}

		// While running, localui_config.json MUST keep initialHash (never speculative targetHash).
		if diskBefore := readDiskSeedUIConfig(t, home); diskBefore.DaemonPolicyHash != initialHash {
			t.Fatalf("speculatively overwrote DaemonPolicyHash while job running: got %q want %q", diskBefore.DaemonPolicyHash, initialHash)
		}

		recCancel := postWithCSRF(h, srv.CSRFToken(), "/api/jobs/cancel", fmt.Sprintf(`{"id":%q}`, resp.Job.ID))
		if recCancel.Code != http.StatusOK {
			t.Fatalf("cancel job failed: %d (%s)", recCancel.Code, recCancel.Body.String())
		}
		// Wait for canceled subprocess goroutine to clean up.
		srv.Close()

		diskAfter := readDiskSeedUIConfig(t, home)
		if diskAfter.DaemonPolicyHash != initialHash {
			t.Fatalf("canceled seed on corrupted DaemonPolicyHash: got %q want %q", diskAfter.DaemonPolicyHash, initialHash)
		}
		loaded := srv.loadSeedUIConfig()
		if loaded.OnlyOrg != "Qwen" || !reflect.DeepEqual(loaded.ExplicitControls, []string{"only_org"}) {
			t.Fatalf("canceled seed on wiped saved UI controls: %+v", loaded)
		}
		if pending := srv.snapshotPendingPolicyUpdates(); len(pending) != 0 {
			t.Fatalf("expected pendingPolicyUpdates to be empty after cancel cleanup, got %+v", pending)
		}
	})

	// (a3b) Canceling a `seed on` job AFTER it already wrote config.json advances DaemonPolicyHash
	// to targetHash so saved UI controls remain valid.
	t.Run("canceled_seed_on_after_config_write_advances_hash", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, "config.json")
		if err := os.WriteFile(cfgPath, []byte(initialDaemonJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		readyFile := filepath.Join(t.TempDir(), "ready")
		targetDaemonJSON := `{"enabled":true,"only_orgs":["Qwen"],"models_only":true,"min_free_disk_bytes":20000000000}`
		wantTargetHash := computeDaemonPolicyHash([]byte(targetDaemonJSON))
		script := fmt.Sprintf(`cat > %q <<'EOF'
%s
EOF
touch %q
exec sleep 30`, cfgPath, targetDaemonJSON, readyFile)

		srv, err := NewServer(Config{
			ListenAddr:     "127.0.0.1:8787",
			CatalogAPI:     "https://openface.co",
			SeedHome:       home,
			ExecutablePath: writeFakeSeedExecScript(t, script),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		h := srv.Handler()

		recApply := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{"only_org":"Qwen","apply_daemon":true}`)
		if recApply.Code != http.StatusOK {
			t.Fatalf("apply_daemon failed: %d (%s)", recApply.Code, recApply.Body.String())
		}
		var resp struct {
			Job *Job `json:"job"`
		}
		if err := json.Unmarshal(recApply.Body.Bytes(), &resp); err != nil || resp.Job == nil {
			t.Fatalf("missing job: %s", recApply.Body.String())
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, statErr := os.Stat(readyFile); statErr == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, statErr := os.Stat(readyFile); statErr != nil {
			t.Fatalf("subprocess did not write ready marker in time")
		}

		recCancel := postWithCSRF(h, srv.CSRFToken(), "/api/jobs/cancel", fmt.Sprintf(`{"id":%q}`, resp.Job.ID))
		if recCancel.Code != http.StatusOK {
			t.Fatalf("cancel job failed: %d (%s)", recCancel.Code, recCancel.Body.String())
		}
		srv.Close()

		diskAfter := readDiskSeedUIConfig(t, home)
		if diskAfter.DaemonPolicyHash != wantTargetHash {
			t.Fatalf("canceled seed on after config write did not advance hash: got %q want %q", diskAfter.DaemonPolicyHash, wantTargetHash)
		}
		loaded := srv.loadSeedUIConfig()
		if loaded.OnlyOrg != "Qwen" || !reflect.DeepEqual(loaded.ExplicitControls, []string{"only_org"}) {
			t.Fatalf("controls wiped after post-write cancel: %+v", loaded)
		}
		if pending := srv.snapshotPendingPolicyUpdates(); len(pending) != 0 {
			t.Fatalf("expected empty pendingPolicyUpdates after cancel cleanup, got %+v", pending)
		}
	})

	// (a4) Mid-flight config.json write before finishJob keeps UI controls seamlessly valid,
	// and finishJob persists the updated DaemonPolicyHash on completion.
	t.Run("midflight_config_write_keeps_controls_valid", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, "config.json")
		if err := os.WriteFile(cfgPath, []byte(initialDaemonJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		readyFile := filepath.Join(t.TempDir(), "ready")
		releaseFile := filepath.Join(t.TempDir(), "release")
		targetDaemonJSON := `{"enabled":true,"only_orgs":["Qwen"],"models_only":true,"min_free_disk_bytes":20000000000}`
		wantTargetHash := computeDaemonPolicyHash([]byte(targetDaemonJSON))
		script := fmt.Sprintf(`cat > %q <<'EOF'
%s
EOF
touch %q
while [ ! -f %q ]; do sleep 0.01; done
exit 0`, cfgPath, targetDaemonJSON, readyFile, releaseFile)

		srv, err := NewServer(Config{
			ListenAddr:     "127.0.0.1:8787",
			CatalogAPI:     "https://openface.co",
			SeedHome:       home,
			ExecutablePath: writeFakeSeedExecScript(t, script),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		h := srv.Handler()

		recApply := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{"only_org":"Qwen","apply_daemon":true}`)
		if recApply.Code != http.StatusOK {
			t.Fatalf("apply_daemon failed: %d (%s)", recApply.Code, recApply.Body.String())
		}
		var resp struct {
			Job *Job `json:"job"`
		}
		if err := json.Unmarshal(recApply.Body.Bytes(), &resp); err != nil || resp.Job == nil {
			t.Fatalf("missing job: %s", recApply.Body.String())
		}

		// Wait until subprocess has written config.json (targetHash) while still running.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, statErr := os.Stat(readyFile); statErr == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, statErr := os.Stat(readyFile); statErr != nil {
			t.Fatalf("subprocess did not write ready marker in time")
		}

		// Mid-flight: disk still has initialHash, config.json already has targetHash,
		// yet loadSeedUIConfig MUST keep explicit_controls valid via pendingPolicyUpdates!
		if diskMid := readDiskSeedUIConfig(t, home); diskMid.DaemonPolicyHash != initialHash {
			t.Fatalf("mid-flight disk hash should still be %q, got %q", initialHash, diskMid.DaemonPolicyHash)
		}
		midLoaded := srv.loadSeedUIConfig()
		if midLoaded.OnlyOrg != "Qwen" || !reflect.DeepEqual(midLoaded.ExplicitControls, []string{"only_org"}) {
			t.Fatalf("mid-flight loadSeedUIConfig lost explicit_controls: %+v", midLoaded)
		}

		// Release subprocess to exit 0 and verify finishJob updates localui_config.json.DaemonPolicyHash.
		if err := os.WriteFile(releaseFile, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		if st := waitForJobTerminalStatus(t, srv, resp.Job.ID); st != "completed" {
			t.Fatalf("expected completed job, got %q", st)
		}
		diskDone := readDiskSeedUIConfig(t, home)
		if diskDone.DaemonPolicyHash != wantTargetHash {
			t.Fatalf("expected finishJob to update DaemonPolicyHash=%q, got %q", wantTargetHash, diskDone.DaemonPolicyHash)
		}
		doneLoaded := srv.loadSeedUIConfig()
		if doneLoaded.OnlyOrg != "Qwen" || !reflect.DeepEqual(doneLoaded.ExplicitControls, []string{"only_org"}) {
			t.Fatalf("post-completion controls lost: %+v", doneLoaded)
		}
	})

	// (b) Save controls (apply_daemon=false) -> Resume / handleSeedControl("on") / handleSeedControl("cap")
	// MUST register pending policy updates and update DaemonPolicyHash upon `seed on` success
	// so explicit_controls stay intact!
	for _, tc := range []struct {
		name     string
		path     string
		body     string
		wantCode int
	}{
		{
			name:     "resume_seed_config",
			path:     "/api/seed/config",
			body:     `{"paused":false,"apply_daemon":true}`,
			wantCode: http.StatusOK,
		},
		{
			name:     "seed_control_on",
			path:     "/api/seed/control",
			body:     `{"action":"on"}`,
			wantCode: http.StatusAccepted,
		},
		{
			name:     "seed_control_cap",
			path:     "/api/seed/control",
			body:     `{"action":"cap","max_upload":"10MB"}`,
			wantCode: http.StatusAccepted,
		},
	} {
		t.Run("save_then_"+tc.name, func(t *testing.T) {
			home := t.TempDir()
			cfgPath := filepath.Join(home, "config.json")
			if err := os.WriteFile(cfgPath, []byte(initialDaemonJSON), 0o600); err != nil {
				t.Fatal(err)
			}
			// Simulate `seed on` applying the saved UI clears (`only_org: ""`, `models_only: false`).
			clearedDaemonJSON := `{"enabled":true,"only_orgs":[],"models_only":false,"min_free_disk_bytes":20000000000}`
			wantClearedHash := computeDaemonPolicyHash([]byte(clearedDaemonJSON))
			script := fmt.Sprintf(`cat > %q <<'EOF'
%s
EOF
exit 0`, cfgPath, clearedDaemonJSON)

			srv, err := NewServer(Config{
				ListenAddr:     "127.0.0.1:8787",
				CatalogAPI:     "https://openface.co",
				SeedHome:       home,
				ExecutablePath: writeFakeSeedExecScript(t, script),
			})
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			h := srv.Handler()

			recSave := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{"only_org":"","models_only":false,"apply_daemon":false}`)
			if recSave.Code != http.StatusOK {
				t.Fatalf("save apply_daemon=false failed: %d (%s)", recSave.Code, recSave.Body.String())
			}

			recAct := postWithCSRF(h, srv.CSRFToken(), tc.path, tc.body)
			if recAct.Code != tc.wantCode {
				t.Fatalf("POST %s failed: got %d want %d (%s)", tc.path, recAct.Code, tc.wantCode, recAct.Body.String())
			}
			var jobID string
			if tc.path == "/api/seed/config" {
				var resp struct {
					Job *Job `json:"job"`
				}
				if err := json.Unmarshal(recAct.Body.Bytes(), &resp); err != nil || resp.Job == nil {
					t.Fatalf("missing job in %s response: %s", tc.path, recAct.Body.String())
				}
				jobID = resp.Job.ID
			} else {
				var j Job
				if err := json.Unmarshal(recAct.Body.Bytes(), &j); err != nil || j.ID == "" {
					t.Fatalf("missing job in %s response: %s", tc.path, recAct.Body.String())
				}
				jobID = j.ID
			}
			if st := waitForJobTerminalStatus(t, srv, jobID); st != "completed" {
				t.Fatalf("expected job completed, got %q", st)
			}

			diskUI := readDiskSeedUIConfig(t, home)
			if diskUI.DaemonPolicyHash != wantClearedHash {
				t.Fatalf("%s did not update DaemonPolicyHash on success: got %q want %q", tc.name, diskUI.DaemonPolicyHash, wantClearedHash)
			}
			loaded := srv.loadSeedUIConfig()
			if loaded.OnlyOrg != "" || loaded.ModelsOnly {
				t.Fatalf("%s failed to preserve cleared controls: %+v", tc.name, loaded)
			}
			if !reflect.DeepEqual(loaded.ExplicitControls, []string{"models_only", "only_org"}) {
				t.Fatalf("%s wiped explicit_controls after daemon update: got %+v", tc.name, loaded.ExplicitControls)
			}
		})
	}

	// (c) Concurrent apply_daemon=true requests MUST NOT clobber each other's pending policy
	// tracking under -race (including overlapping completions and mixed fail/succeed outcomes).
	t.Run("concurrent_apply_daemon_requests_under_race", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, "config.json")
		if err := os.WriteFile(cfgPath, []byte(initialDaemonJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		// Script parses --only-org and --max-download flags and atomically writes config.json.
		script := fmt.Sprintf(`
org=""
md=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --only-org) org="$2"; shift 2 ;;
    --max-download) md="$2"; shift 2 ;;
    *) shift ;;
  esac
done
sleep 0.03
md_bps=0
if [ "$md" = "20MB" ]; then md_bps=20000000; fi
org_json='["meta-llama"]'
if [ "$org" = "Qwen" ]; then org_json='["Qwen"]'; fi
tmp="%s.tmp.$$"
printf '{"enabled":true,"only_orgs":%%s,"models_only":true,"max_download_bps":%%s,"min_free_disk_bytes":20000000000}\n' "$org_json" "$md_bps" > "$tmp"
mv "$tmp" %q
exit 0
`, cfgPath, cfgPath)

		srv, err := NewServer(Config{
			ListenAddr:     "127.0.0.1:8787",
			CatalogAPI:     "https://openface.co",
			SeedHome:       home,
			ExecutablePath: writeFakeSeedExecScript(t, script),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		h := srv.Handler()

		bodies := []string{
			`{"only_org":"Qwen","apply_daemon":true}`,
			`{"max_download":"20MB","apply_daemon":true}`,
		}
		jobIDs := make([]string, len(bodies))
		errs := make([]error, len(bodies))
		var wg sync.WaitGroup
		startCh := make(chan struct{})
		for i, body := range bodies {
			wg.Add(1)
			go func(idx int, payload string) {
				defer wg.Done()
				<-startCh
				rec := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", payload)
				if rec.Code != http.StatusOK {
					errs[idx] = fmt.Errorf("request %d returned %d: %s", idx, rec.Code, rec.Body.String())
					return
				}
				var resp struct {
					Job *Job `json:"job"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Job == nil {
					errs[idx] = fmt.Errorf("request %d missing job: %s", idx, rec.Body.String())
					return
				}
				jobIDs[idx] = resp.Job.ID
			}(i, body)
		}
		// Also hammer GET /api/seed/config concurrently while both jobs run.
		readDone := make(chan struct{})
		var readWG sync.WaitGroup
		readWG.Add(1)
		go func() {
			defer readWG.Done()
			for {
				select {
				case <-readDone:
					return
				default:
					_ = getLoopback(h, "/api/seed/config")
				}
			}
		}()

		close(startCh)
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				close(readDone)
				readWG.Wait()
				t.Fatal(err)
			}
		}
		for _, id := range jobIDs {
			if st := waitForJobTerminalStatus(t, srv, id); st != "completed" {
				close(readDone)
				readWG.Wait()
				t.Fatalf("concurrent job %s ended with status %q", id, st)
			}
		}
		close(readDone)
		readWG.Wait()

		if pending := srv.snapshotPendingPolicyUpdates(); len(pending) != 0 {
			t.Fatalf("expected zero leftover pendingPolicyUpdates, got %+v", pending)
		}
		diskUI := readDiskSeedUIConfig(t, home)
		curDaemonHash := srv.currentDaemonPolicyHash()
		if diskUI.DaemonPolicyHash != curDaemonHash || curDaemonHash == "" {
			t.Fatalf("concurrent applies left mismatched DaemonPolicyHash: disk=%q daemon=%q", diskUI.DaemonPolicyHash, curDaemonHash)
		}
		loaded := srv.loadSeedUIConfig()
		if loaded.OnlyOrg != "Qwen" || loaded.MaxDownload != "20MB" {
			t.Fatalf("concurrent applies lost control values: %+v", loaded)
		}
		if !reflect.DeepEqual(loaded.ExplicitControls, []string{"max_download", "only_org"}) {
			t.Fatalf("concurrent applies lost explicit_controls: %+v", loaded.ExplicitControls)
		}
	})

	// (c2) Two concurrent apply_daemon=true requests where the first job fails without writing
	// config.json and the second succeeds writing config.json MUST NOT clobber each other or wipe controls.
	t.Run("concurrent_apply_one_fails_one_succeeds", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, "config.json")
		if err := os.WriteFile(cfgPath, []byte(initialDaemonJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		// Job with --max-download 20MB succeeds after writing config.json; job without it fails.
		script := fmt.Sprintf(`
org=""
md=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --only-org) org="$2"; shift 2 ;;
    --max-download) md="$2"; shift 2 ;;
    *) shift ;;
  esac
done
if [ "$md" != "20MB" ]; then
  sleep 0.04
  exit 1
fi
sleep 0.02
org_json='["meta-llama"]'
if [ "$org" = "Qwen" ]; then org_json='["Qwen"]'; fi
tmp="%s.tmp.$$"
printf '{"enabled":true,"only_orgs":%%s,"models_only":true,"max_download_bps":20000000,"min_free_disk_bytes":20000000000}\n' "$org_json" > "$tmp"
mv "$tmp" %q
exit 0
`, cfgPath, cfgPath)

		srv, err := NewServer(Config{
			ListenAddr:     "127.0.0.1:8787",
			CatalogAPI:     "https://openface.co",
			SeedHome:       home,
			ExecutablePath: writeFakeSeedExecScript(t, script),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		h := srv.Handler()

		rec1 := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{"only_org":"Qwen","apply_daemon":true}`)
		if rec1.Code != http.StatusOK {
			t.Fatalf("req1 failed: %d (%s)", rec1.Code, rec1.Body.String())
		}
		rec2 := postWithCSRF(h, srv.CSRFToken(), "/api/seed/config", `{"max_download":"20MB","apply_daemon":true}`)
		if rec2.Code != http.StatusOK {
			t.Fatalf("req2 failed: %d (%s)", rec2.Code, rec2.Body.String())
		}
		var r1, r2 struct {
			Job *Job `json:"job"`
		}
		if err := json.Unmarshal(rec1.Body.Bytes(), &r1); err != nil || r1.Job == nil {
			t.Fatalf("req1 missing job: %s", rec1.Body.String())
		}
		if err := json.Unmarshal(rec2.Body.Bytes(), &r2); err != nil || r2.Job == nil {
			t.Fatalf("req2 missing job: %s", rec2.Body.String())
		}
		st1 := waitForJobTerminalStatus(t, srv, r1.Job.ID)
		st2 := waitForJobTerminalStatus(t, srv, r2.Job.ID)
		if st1 != "failed" || st2 != "completed" {
			t.Fatalf("unexpected statuses: job1=%q (want failed), job2=%q (want completed)", st1, st2)
		}
		if pending := srv.snapshotPendingPolicyUpdates(); len(pending) != 0 {
			t.Fatalf("expected empty pendingPolicyUpdates, got %+v", pending)
		}
		diskUI := readDiskSeedUIConfig(t, home)
		curDaemonHash := srv.currentDaemonPolicyHash()
		if diskUI.DaemonPolicyHash != curDaemonHash || curDaemonHash == "" {
			t.Fatalf("mixed concurrent apply left mismatched DaemonPolicyHash: disk=%q daemon=%q", diskUI.DaemonPolicyHash, curDaemonHash)
		}
		loaded := srv.loadSeedUIConfig()
		if loaded.OnlyOrg != "Qwen" || loaded.MaxDownload != "20MB" || !reflect.DeepEqual(loaded.ExplicitControls, []string{"max_download", "only_org"}) {
			t.Fatalf("mixed concurrent apply wiped controls: %+v", loaded)
		}
	})
}

func TestWave2MinFreeDiskConfiguredFlagPreservesZeroWhenStopped(t *testing.T) {
	// 1. Stopped daemon config.json with min_free_disk_configured=true (omitting min_free_disk_bytes
	//    due to Go omitempty) MUST load as "0" and MUST NOT snap back to "10GB".
	homeConfigured := t.TempDir()
	if err := os.WriteFile(filepath.Join(homeConfigured, "config.json"), []byte(`{"enabled":false,"min_free_disk_configured":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	srvConfigured, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       homeConfigured,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srvConfigured.Close()

	loadedConfigured := srvConfigured.loadSeedUIConfig()
	if loadedConfigured.MinFreeDisk != "0" {
		t.Fatalf("expected stopped daemon config with min_free_disk_configured=true to load MinFreeDisk=\"0\", got %q", loadedConfigured.MinFreeDisk)
	}

	// Partial apply MUST preserve "0" and MUST NOT emit --min-free-disk 10GB.
	recPart := postWithCSRF(srvConfigured.Handler(), srvConfigured.CSRFToken(), "/api/seed/config", `{"only_org":"Qwen","apply_daemon":true}`)
	if recPart.Code != http.StatusOK {
		t.Fatalf("partial apply failed: %d (%s)", recPart.Code, recPart.Body.String())
	}
	var partResp struct {
		MinFreeDisk string `json:"min_free_disk"`
		Job         *Job   `json:"job"`
	}
	if err := json.Unmarshal(recPart.Body.Bytes(), &partResp); err != nil || partResp.Job == nil || len(partResp.Job.Logs) == 0 {
		t.Fatalf("unexpected partial apply response: %s", recPart.Body.String())
	}
	if partResp.MinFreeDisk != "0" {
		t.Fatalf("partial apply snapped MinFreeDisk back to %q instead of \"0\"", partResp.MinFreeDisk)
	}
	if strings.Contains(partResp.Job.Logs[0], "--min-free-disk 10GB") {
		t.Fatalf("partial apply erroneously emitted --min-free-disk 10GB: %s", partResp.Job.Logs[0])
	}

	// 2. Legacy stopped daemon config.json without min_free_disk_bytes or min_free_disk_configured
	//    MUST still default to "10GB".
	for _, tc := range []struct {
		name string
		json string
	}{
		{"legacy_prompted", `{"enabled":false,"prompted":true}`},
		{"explicit_false_flag", `{"enabled":false,"min_free_disk_configured":false}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			homeLegacy := t.TempDir()
			if err := os.WriteFile(filepath.Join(homeLegacy, "config.json"), []byte(tc.json), 0o600); err != nil {
				t.Fatal(err)
			}
			srvLegacy, err := NewServer(Config{
				ListenAddr:     "127.0.0.1:8787",
				CatalogAPI:     "https://openface.co",
				SeedHome:       homeLegacy,
				ExecutablePath: "/bin/echo",
			})
			if err != nil {
				t.Fatal(err)
			}
			defer srvLegacy.Close()
			if got := srvLegacy.loadSeedUIConfig().MinFreeDisk; got != "10GB" {
				t.Fatalf("case %s: expected legacy stopped config to default MinFreeDisk to \"10GB\", got %q", tc.name, got)
			}
		})
	}
}

func TestWave2NoneTokenParityAndFormatSeedConfigByteSizePrecision(t *testing.T) {
	// 1. "none" token parity in normalizePinList, normalizeOnlyOrgCSV, POST /api/seed/config,
	//    and DaemonPolicyHash (matching cmd/openface/seed_daemon.go's expandCSVFlags).
	pinsNone, err := normalizePinList([]string{"none", "NONE", "None"})
	if err != nil || len(pinsNone) != 0 {
		t.Fatalf("normalizePinList([none...]) expected empty nil err, got %#v err=%v", pinsNone, err)
	}
	pinsMixed, err := normalizePinList([]string{"none, Qwen/Qwen3-32B, NONE", "None"})
	if err != nil || !reflect.DeepEqual(pinsMixed, []string{"Qwen/Qwen3-32B"}) {
		t.Fatalf("normalizePinList mixed none mismatch: got %#v err=%v", pinsMixed, err)
	}

	orgNone, err := normalizeOnlyOrgCSV("none, NONE, None")
	if err != nil || orgNone != "" {
		t.Fatalf("normalizeOnlyOrgCSV(none) expected empty string, got %q err=%v", orgNone, err)
	}
	orgMixed, err := normalizeOnlyOrgCSV("NONE, Qwen, none, meta-llama")
	if err != nil || orgMixed != "Qwen,meta-llama" {
		t.Fatalf("normalizeOnlyOrgCSV mixed none mismatch: got %q err=%v", orgMixed, err)
	}

	hEmptyDaemon := computeDaemonPolicyHash([]byte(`{"pinned_repos":[],"only_orgs":[]}`))
	hNoneDaemon := computeDaemonPolicyHash([]byte(`{"pinned_repos":["none","NONE"],"only_orgs":["None"]}`))
	if hEmptyDaemon == "" || hEmptyDaemon != hNoneDaemon {
		t.Fatalf("DaemonPolicyHash must treat \"none\" identically to empty: empty=%q none=%q", hEmptyDaemon, hNoneDaemon)
	}

	home := t.TempDir()
	srv, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       home,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	recNone := postWithCSRF(srv.Handler(), srv.CSRFToken(), "/api/seed/config", `{"pin":["none"],"only_org":"NONE","min_free_disk":"0","apply_daemon":false}`)
	if recNone.Code != http.StatusOK {
		t.Fatalf("POST /api/seed/config with none failed: %d (%s)", recNone.Code, recNone.Body.String())
	}
	loadedNone := srv.loadSeedUIConfig()
	if len(loadedNone.Pin) != 0 || loadedNone.OnlyOrg != "" {
		t.Fatalf("expected none tokens normalized to empty, got pin=%#v only_org=%q", loadedNone.Pin, loadedNone.OnlyOrg)
	}
	if gotHash := computePolicyHashFromSeedUIConfig(loadedNone); gotHash != hEmptyDaemon {
		t.Fatalf("policy hash mismatch after none normalization: got %q want %q", gotHash, hEmptyDaemon)
	}

	// 2. formatSeedConfigByteSize precision & compatibility with normalizeRateCap,
	//    normalizeMinFreeDisk, and seeder.ParseByteSize.
	exactCases := []struct {
		bytes int64
		want  string
	}{
		{1500, "1500B"},
		{1536, "1536B"},
		{999999, "999999B"},
		{1500000, "1.5MB"},
		{2048000, "2048KB"},
		{1500000000, "1.5GB"},
		{1572864, "1.5MiB"},
		{10000000000, "10GB"},
		{1073741824, "1GiB"},
	}
	for _, tc := range exactCases {
		got := formatSeedConfigByteSize(tc.bytes)
		if got != tc.want {
			t.Fatalf("formatSeedConfigByteSize(%d) = %q, want %q", tc.bytes, got, tc.want)
		}
		if md, err := normalizeRateCap(got); err != nil || md != got {
			t.Fatalf("normalizeRateCap(%q) failed: got=%q err=%v", got, md, err)
		}
		if mfd, err := normalizeMinFreeDisk(got); err != nil || mfd != got {
			t.Fatalf("normalizeMinFreeDisk(%q) failed: got=%q err=%v", got, mfd, err)
		}
		parsed, err := seeder.ParseByteSize(got)
		if err != nil || parsed != tc.bytes {
			t.Fatalf("seeder.ParseByteSize(%q) = (%d, %v), want exact (%d, nil)", got, parsed, err, tc.bytes)
		}
	}

	// Exhaustively verify every 0.01MB increment from 1.01MB..9.99MB round-trips with ZERO byte loss
	// (catching any float64 truncation edge cases in seeder.ParseByteSize).
	for hundredths := int64(101); hundredths <= 999; hundredths++ {
		n := hundredths * 10_000
		got := formatSeedConfigByteSize(n)
		if _, err := normalizeRateCap(got); err != nil {
			t.Fatalf("normalizeRateCap(%q) for %d failed: %v", got, n, err)
		}
		if _, err := normalizeMinFreeDisk(got); err != nil {
			t.Fatalf("normalizeMinFreeDisk(%q) for %d failed: %v", got, n, err)
		}
		parsed, err := seeder.ParseByteSize(got)
		if err != nil || parsed != n {
			t.Fatalf("formatSeedConfigByteSize(%d) = %q round-tripped to (%d, %v), want exact %d", n, got, parsed, err, n)
		}
	}

	// Non-exact >999999 sizes (1234567, 999999999) must remain valid under both validators
	// and preserve high precision (NOT truncate 1234567 -> "1MB" losing 234KB!).
	for _, tc := range []struct {
		bytes      int64
		maxDiffPct float64
	}{
		{1234567, 0.01},
		{999999999, 0.01},
	} {
		got := formatSeedConfigByteSize(tc.bytes)
		if got == "" {
			t.Fatalf("formatSeedConfigByteSize(%d) returned empty string", tc.bytes)
		}
		if _, err := normalizeRateCap(got); err != nil {
			t.Fatalf("normalizeRateCap(%q) for %d failed: %v", got, tc.bytes, err)
		}
		if _, err := normalizeMinFreeDisk(got); err != nil {
			t.Fatalf("normalizeMinFreeDisk(%q) for %d failed: %v", got, tc.bytes, err)
		}
		parsed, err := seeder.ParseByteSize(got)
		if err != nil {
			t.Fatalf("seeder.ParseByteSize(%q) failed: %v", got, err)
		}
		diff := parsed - tc.bytes
		if diff < 0 {
			diff = -diff
		}
		diffPct := (float64(diff) / float64(tc.bytes)) * 100
		if diffPct > tc.maxDiffPct {
			t.Fatalf("formatSeedConfigByteSize(%d) = %q parsed as %d (error %.4f%% > %.4f%%)", tc.bytes, got, parsed, diffPct, tc.maxDiffPct)
		}
	}

	// End-to-end loadSeedUIConfig round-trip with non-round byte caps (1500000 & 1500) preserves exact policy hash.
	homeRT := t.TempDir()
	rawDaemonRT := []byte(`{"enabled":true,"max_download_bps":1500000,"min_free_disk_bytes":1500}`)
	if err := os.WriteFile(filepath.Join(homeRT, "config.json"), rawDaemonRT, 0o600); err != nil {
		t.Fatal(err)
	}
	srvRT, err := NewServer(Config{
		ListenAddr:     "127.0.0.1:8787",
		CatalogAPI:     "https://openface.co",
		SeedHome:       homeRT,
		ExecutablePath: "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srvRT.Close()
	loadedRT := srvRT.loadSeedUIConfig()
	if loadedRT.MaxDownload != "1.5MB" || loadedRT.MinFreeDisk != "1500B" {
		t.Fatalf("loadSeedUIConfig non-round byte caps mismatch: max_download=%q min_free_disk=%q", loadedRT.MaxDownload, loadedRT.MinFreeDisk)
	}
	if computePolicyHashFromSeedUIConfig(loadedRT) != computeDaemonPolicyHash(rawDaemonRT) {
		t.Fatalf("policy hash mismatch on non-round byte caps round-trip")
	}
}
