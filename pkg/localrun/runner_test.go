package localrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/manifest"
)

func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func writeTestFile(t *testing.T, root, rel string, content []byte) manifest.FileEntry {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, content, 0o644); err != nil {
		t.Fatal(err)
	}
	return manifest.FileEntry{
		Path:      rel,
		SizeBytes: int64(len(content)),
		SHA256:    shaHex(content),
	}
}

func TestSecurityCheckBlocksPickleAndPythonCode(t *testing.T) {
	safeManifest := &manifest.Manifest{
		RepoID: "org/safe-gguf",
		Files: []manifest.FileEntry{
			{Path: "model-Q4_K_M.gguf", SizeBytes: 1024, SHA256: strings.Repeat("a", 64)},
		},
	}
	if err := SecurityCheck(safeManifest, false); err != nil {
		t.Fatalf("expected safe manifest to pass, got %v", err)
	}

	// Legacy manifest omitting Security.HasPythonCode must still be caught via EffectiveSecurity!
	pyManifest := &manifest.Manifest{
		RepoID: "org/custom-code-model",
		Files: []manifest.FileEntry{
			{Path: "model.safetensors", SizeBytes: 1024, SHA256: strings.Repeat("a", 64)},
			{Path: "modeling_custom.py", SizeBytes: 256, SHA256: strings.Repeat("b", 64)},
		},
		Security: manifest.SecurityAudit{Status: "safe"},
	}
	err := SecurityCheck(pyManifest, false)
	if !errors.Is(err, ErrUnsafeModel) {
		t.Fatalf("expected ErrUnsafeModel for .py file, got %v", err)
	}
	if !strings.Contains(err.Error(), "modeling_custom.py") || !strings.Contains(err.Error(), "--allow-unsafe-code") {
		t.Fatalf("expected actionable error message listing python file and flag, got: %v", err)
	}
	if err := SecurityCheck(pyManifest, true); err != nil {
		t.Fatalf("expected allowUnsafeCode=true to permit audited python model, got %v", err)
	}

	pickleManifest := &manifest.Manifest{
		RepoID: "org/legacy-pytorch",
		Files: []manifest.FileEntry{
			{Path: "pytorch_model.bin", SizeBytes: 2048, SHA256: strings.Repeat("c", 64)},
		},
	}
	err = SecurityCheck(pickleManifest, false)
	if !errors.Is(err, ErrUnsafeModel) {
		t.Fatalf("expected ErrUnsafeModel for pickle .bin file, got %v", err)
	}
	if !strings.Contains(err.Error(), "pytorch_model.bin") {
		t.Fatalf("expected pickle filename in error, got: %v", err)
	}
	if err := SecurityCheck(pickleManifest, true); err != nil {
		t.Fatalf("expected allowUnsafeCode=true to permit pickle model, got %v", err)
	}
}

func TestVerifyRepoFilesOnDiskFailsClosed(t *testing.T) {
	dir := t.TempDir()
	outsideDir := t.TempDir()

	data1 := []byte("verified gguf model weights payload 001")
	data2 := []byte("verified vision projector mmproj payload 002")
	f1 := writeTestFile(t, dir, "model-Q4_K_M.gguf", data1)
	f2 := writeTestFile(t, dir, "mmproj-f16.gguf", data2)

	m := &manifest.Manifest{
		RepoID: "org/vlm-gguf",
		Files:  []manifest.FileEntry{f1, f2},
	}

	// 1. Valid files pass parallel sha256-simd verification.
	if err := VerifyRepoFilesOnDisk(context.Background(), m, dir, nil); err != nil {
		t.Fatalf("expected valid files to verify, got %v", err)
	}

	// 2. Selected subset passes.
	if err := VerifyRepoFilesOnDisk(context.Background(), m, dir, []string{"model-Q4_K_M.gguf"}); err != nil {
		t.Fatalf("expected valid subset to verify, got %v", err)
	}

	// 3. Unknown selected path not in manifest fails closed.
	if err := VerifyRepoFilesOnDisk(context.Background(), m, dir, []string{"unlisted.gguf"}); !errors.Is(err, ErrVerificationFailed) {
		t.Fatalf("expected ErrVerificationFailed for unlisted selected path, got %v", err)
	}

	// 4. Tampered byte (same size, wrong SHA-256) fails closed.
	tampered := append([]byte(nil), data1...)
	tampered[len(tampered)-1] ^= 0xff
	if err := os.WriteFile(filepath.Join(dir, "model-Q4_K_M.gguf"), tampered, 0o644); err != nil {
		t.Fatal(err)
	}
	err := VerifyRepoFilesOnDisk(context.Background(), m, dir, nil)
	if !errors.Is(err, ErrVerificationFailed) || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch error, got %v", err)
	}

	// Restore valid file.
	if err := os.WriteFile(filepath.Join(dir, "model-Q4_K_M.gguf"), data1, 0o644); err != nil {
		t.Fatal(err)
	}

	// 5. Size mismatch fails closed.
	if err := os.WriteFile(filepath.Join(dir, "mmproj-f16.gguf"), append(data2, 'X'), 0o644); err != nil {
		t.Fatal(err)
	}
	err = VerifyRepoFilesOnDisk(context.Background(), m, dir, nil)
	if !errors.Is(err, ErrVerificationFailed) || !strings.Contains(err.Error(), "size mismatch") {
		t.Fatalf("expected size mismatch error, got %v", err)
	}

	// 6. Missing file fails closed.
	if err := os.Remove(filepath.Join(dir, "mmproj-f16.gguf")); err != nil {
		t.Fatal(err)
	}
	if err := VerifyRepoFilesOnDisk(context.Background(), m, dir, nil); !errors.Is(err, ErrVerificationFailed) {
		t.Fatalf("expected missing file failure, got %v", err)
	}

	// 7. Symlink escaping localDir MUST be rejected even when target bytes/SHA-256 match!
	if runtime.GOOS != "windows" {
		outsideFile := filepath.Join(outsideDir, "escaped.gguf")
		if err := os.WriteFile(outsideFile, data2, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideFile, filepath.Join(dir, "mmproj-f16.gguf")); err != nil {
			t.Fatal(err)
		}
		err = VerifyRepoFilesOnDisk(context.Background(), m, dir, nil)
		if !errors.Is(err, ErrVerificationFailed) || !strings.Contains(err.Error(), "symlink escapes") {
			t.Fatalf("SECURITY: symlink escaping localDir must be rejected, got %v", err)
		}
	}
}

func TestDetectInstalledRunnersAndDarwinArm64MLXPreference(t *testing.T) {
	origLook := lookPathFn
	origOS := currentGOOS
	origArch := currentGOARCH
	t.Cleanup(func() {
		lookPathFn = origLook
		currentGOOS = origOS
		currentGOARCH = origArch
	})

	fakeBins := map[string]string{
		"llama-server":  "/usr/local/bin/llama-server",
		"mlx_lm.server": "/opt/homebrew/bin/mlx_lm.server",
		"vllm":          "/usr/local/bin/vllm",
	}
	lookPathFn = func(file string) (string, error) {
		if p, ok := fakeBins[file]; ok {
			return p, nil
		}
		return "", errors.New("not found")
	}
	currentGOOS = "darwin"
	currentGOARCH = "arm64"

	installed := DetectInstalledRunners()
	if len(installed) != 3 {
		t.Fatalf("expected 3 installed runners, got %d: %+v", len(installed), installed)
	}
	foundMLXPreferred := false
	for _, r := range installed {
		if r.Kind == RunnerMLXLM && r.Preferred {
			foundMLXPreferred = true
		}
	}
	if !foundMLXPreferred {
		t.Fatalf("expected mlx_lm.server to be marked Preferred on darwin/arm64, got %+v", installed)
	}

	// BuildCommand with RunnerAuto on an MLX repo MUST pick mlx_lm on darwin/arm64!
	dir := t.TempDir()
	f1 := writeTestFile(t, dir, "model.safetensors", []byte("mlx safetensors weights"))
	f2 := writeTestFile(t, dir, "config.json", []byte(`{"model_type":"qwen2"}`))
	mlxManifest := &manifest.Manifest{
		RepoID: "mlx-community/Qwen2.5-7B-Instruct-4bit",
		Tags:   []string{"mlx"},
		Files:  []manifest.FileEntry{f1, f2},
	}

	plan, cmd, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest: mlxManifest,
		LocalDir: dir,
		Runner:   RunnerAuto,
	})
	if err != nil {
		t.Fatalf("BuildCommand MLX failed: %v", err)
	}
	defer plan.Cleanup()
	if plan.Runner != RunnerMLXLM {
		t.Fatalf("expected RunnerAuto to choose mlx_lm on darwin/arm64 for MLX repo, got %q", plan.Runner)
	}
	if plan.BindHost != "127.0.0.1" || plan.Port <= 0 {
		t.Fatalf("expected loopback bind + auto-allocated port, got host=%q port=%d", plan.BindHost, plan.Port)
	}
	if cmd.Path != "/opt/homebrew/bin/mlx_lm.server" {
		t.Fatalf("unexpected cmd.Path: %q", cmd.Path)
	}
}

func TestBuildCommandLoopbackOnlyVLMAutoMMProjAndOllamaSafeModelfile(t *testing.T) {
	origLook := lookPathFn
	t.Cleanup(func() { lookPathFn = origLook })
	lookPathFn = func(file string) (string, error) {
		return "/fake/bin/" + file, nil
	}

	dir := t.TempDir()
	fMain := writeTestFile(t, dir, "Qwen2.5-VL-Q4_K_M.gguf", []byte("main gguf weights"))
	fMM := writeTestFile(t, dir, "mmproj-Qwen2.5-VL-f16.gguf", []byte("vision projector f16"))
	m := &manifest.Manifest{
		RepoID: "bartowski/Qwen2.5-VL-7B-GGUF",
		Files:  []manifest.FileEntry{fMain, fMM},
	}

	// 1. Non-loopback BindHost MUST be rejected.
	for _, badHost := range []string{"0.0.0.0", "::", "192.168.1.5", "localhost", "10.0.0.1"} {
		_, _, err := BuildCommand(context.Background(), LaunchOptions{
			Manifest: m,
			LocalDir: dir,
			BindHost: badHost,
		})
		if !errors.Is(err, ErrInvalidBindHost) {
			t.Fatalf("BindHost %q must be rejected with ErrInvalidBindHost, got %v", badHost, err)
		}
	}

	// 2. llama-server on VLM automatically wires --mmproj with verified path and allocates loopback port!
	plan, cmd, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:      m,
		LocalDir:      dir,
		SelectedPaths: []string{"Qwen2.5-VL-Q4_K_M.gguf"},
		Runner:        RunnerLlamaServer,
		BindHost:      "::1",
		ContextSize:   8192,
	})
	if err != nil {
		t.Fatalf("BuildCommand llama-server VLM failed: %v", err)
	}
	defer plan.Cleanup()
	if plan.MMProjPath == "" || !strings.HasSuffix(plan.MMProjPath, "mmproj-Qwen2.5-VL-f16.gguf") {
		t.Fatalf("expected auto-wired verified MMProjPath, got %q", plan.MMProjPath)
	}
	if plan.BindHost != "::1" || plan.Port <= 0 {
		t.Fatalf("expected ::1 and allocated port, got host=%q port=%d", plan.BindHost, plan.Port)
	}
	wantArgs := []string{
		"--model", plan.ModelPath,
		"--mmproj", plan.MMProjPath,
		"--host", "::1",
		"--port", strconv.Itoa(plan.Port),
		"--ctx-size", "8192",
	}
	if !reflect.DeepEqual(plan.Args, wantArgs) {
		t.Fatalf("llama-server args = %v, want %v", plan.Args, wantArgs)
	}
	// Verify zero sh -c!
	for _, a := range cmd.Args {
		if a == "sh" || a == "/bin/sh" || a == "-c" {
			t.Fatalf("SECURITY: shell invocation found in cmd.Args: %v", cmd.Args)
		}
	}

	// 3. Ollama runner creates a 0600 temp Modelfile without shell injection and rejects bad model names.
	_, _, err = BuildCommand(context.Background(), LaunchOptions{
		Manifest:        m,
		LocalDir:        dir,
		Runner:          RunnerOllama,
		OllamaModelName: "bad; rm -rf /",
	})
	if err == nil {
		t.Fatal("expected shell metacharacters in OllamaModelName to be rejected")
	}

	oPlan, oCmd, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:        m,
		LocalDir:        dir,
		Runner:          RunnerOllama,
		OllamaModelName: "qwen2.5-vl:q4_k_m",
	})
	if err != nil {
		t.Fatalf("BuildCommand ollama failed: %v", err)
	}
	if len(oPlan.TempFiles) != 1 {
		t.Fatalf("expected 1 temp Modelfile, got %v", oPlan.TempFiles)
	}
	modelfilePath := oPlan.TempFiles[0]
	mfContent, err := os.ReadFile(modelfilePath)
	if err != nil {
		t.Fatalf("read temp Modelfile: %v", err)
	}
	if !strings.Contains(string(mfContent), "FROM "+oPlan.ModelPath) {
		t.Fatalf("Modelfile missing verified GGUF path: %s", string(mfContent))
	}
	if !reflect.DeepEqual(oCmd.Args, []string{"/fake/bin/ollama", "create", "qwen2.5-vl:q4_k_m", "-f", modelfilePath}) {
		t.Fatalf("unexpected ollama cmd.Args: %v", oCmd.Args)
	}
	oPlan.Cleanup()
	if _, statErr := os.Stat(modelfilePath); !os.IsNotExist(statErr) {
		t.Fatalf("expected Cleanup() to remove temp Modelfile %s", modelfilePath)
	}
}

func TestRunningProcessLifecycleLogsAndKillOnStopAndCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX stub script test runs on unix")
	}

	dir := t.TempDir()
	fMain := writeTestFile(t, dir, "tiny-Q4_K_M.gguf", []byte("verified tiny weights"))
	m := &manifest.Manifest{
		RepoID: "org/tiny-gguf",
		Files:  []manifest.FileEntry{fMain},
	}

	// Stub runner emitting 250 lines then sleeping until killed.
	stubBin := filepath.Join(t.TempDir(), "fake-llama-server")
	script := `#!/bin/sh
i=1
while [ "$i" -le 250 ]; do
  echo "log-line-$i"
  i=$((i + 1))
done
sleep 60
`
	if err := os.WriteFile(stubBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Test Manager Start + 200-line ring buffer + Stop kills child PID.
	mgr := NewManager()
	proc, err := mgr.Start(context.Background(), LaunchOptions{
		Manifest:   m,
		LocalDir:   dir,
		Runner:     RunnerLlamaServer,
		BinaryPath: stubBin,
	})
	if err != nil {
		t.Fatalf("Manager.Start failed: %v", err)
	}

	// Wait until all 250 lines have been emitted into the 200-line ring buffer.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		lines := proc.Logs()
		if len(lines) == DefaultMaxLogLines && lines[len(lines)-1] == "log-line-250" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	st := proc.Status()
	if st.State != StateRunning || st.PID <= 0 {
		t.Fatalf("expected running process with PID > 0, got %+v", st)
	}
	if len(st.Logs) != DefaultMaxLogLines {
		t.Fatalf("expected ring-buffered %d log lines, got %d", DefaultMaxLogLines, len(st.Logs))
	}
	if st.Logs[0] != "log-line-51" || st.Logs[len(st.Logs)-1] != "log-line-250" {
		t.Fatalf("ring buffer range mismatch: first=%q last=%q", st.Logs[0], st.Logs[len(st.Logs)-1])
	}
	if len(mgr.Status()) != 1 {
		t.Fatalf("expected 1 managed process in Manager.Status(), got %d", len(mgr.Status()))
	}

	childPID := st.PID
	if err := mgr.Stop(proc.ID()); err != nil {
		t.Fatalf("Manager.Stop failed: %v", err)
	}
	afterSt := proc.Status()
	if afterSt.State != StateStopped {
		t.Fatalf("expected StateStopped after Stop(), got %s", afterSt.State)
	}
	// Verify child PID is actually gone.
	if !isProcessGone(childPID) {
		t.Fatalf("expected child PID %d to be terminated after Stop()", childPID)
	}

	// 2. Test parent context cancellation kills child PID automatically.
	ctx, cancel := context.WithCancel(context.Background())
	proc2, err := Start(ctx, LaunchOptions{
		Manifest:   m,
		LocalDir:   dir,
		Runner:     RunnerLlamaServer,
		BinaryPath: stubBin,
	})
	if err != nil {
		t.Fatalf("Start proc2 failed: %v", err)
	}
	pid2 := proc2.Status().PID
	cancel()
	_ = proc2.Wait()
	if proc2.Status().State != StateStopped {
		t.Fatalf("expected StateStopped after ctx cancel, got %s", proc2.Status().State)
	}
	if !isProcessGone(pid2) {
		t.Fatalf("expected child PID %d to be terminated after ctx cancel", pid2)
	}

	// Quick sanity check on logRing standalone wraparound and monotonic LinesSince.
	ring := newLogRing(3)
	for i := 1; i <= 5; i++ {
		ring.Append(fmt.Sprintf("l%d", i))
	}
	if !reflect.DeepEqual(ring.Lines(), []string{"l3", "l4", "l5"}) {
		t.Fatalf("logRing wraparound failed: %v", ring.Lines())
	}
	got, seq := ring.LinesSince(0)
	if !reflect.DeepEqual(got, []string{"l3", "l4", "l5"}) || seq != 5 {
		t.Fatalf("LinesSince(0) = %v seq=%d, want [l3 l4 l5] seq=5", got, seq)
	}
	got, seq = ring.LinesSince(seq)
	if len(got) != 0 || seq != 5 {
		t.Fatalf("LinesSince(5) = %v seq=%d, want empty seq=5", got, seq)
	}
	ring.Append("l6")
	ring.Append("l7")
	got, seq = ring.LinesSince(5)
	if !reflect.DeepEqual(got, []string{"l6", "l7"}) || seq != 7 {
		t.Fatalf("LinesSince(5) after 2 appends = %v seq=%d, want [l6 l7] seq=7", got, seq)
	}
}

func TestWholeDirRunnerRejectsPartialSelectionAndRogueFiles(t *testing.T) {
	origLook := lookPathFn
	t.Cleanup(func() { lookPathFn = origLook })
	lookPathFn = func(file string) (string, error) { return "/fake/bin/" + file, nil }

	for _, runner := range []RunnerKind{RunnerVLLM, RunnerMLXLM} {
		t.Run(string(runner), func(t *testing.T) {
			dir := t.TempDir()
			f1 := writeTestFile(t, dir, "config.json", []byte(`{"model_type":"qwen2"}`))
			f2 := writeTestFile(t, dir, "model.safetensors", []byte("valid safetensors weights"))
			m := &manifest.Manifest{
				RepoID: "org/test-safetensors",
				Files:  []manifest.FileEntry{f1, f2},
			}

			// Benign metadata files at root must be permitted.
			if err := os.WriteFile(filepath.Join(dir, ".openface-verified"), []byte("ok\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "repo.manifest.json"), []byte(`{}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "repo.manifest.v1.json"), []byte(`{}`), 0o644); err != nil {
				t.Fatal(err)
			}

			// Full dir succeeds.
			plan, _, err := BuildCommand(context.Background(), LaunchOptions{
				Manifest: m,
				LocalDir: dir,
				Runner:   runner,
			})
			if err != nil {
				t.Fatalf("expected clean full dir for %s to pass, got %v", runner, err)
			}
			plan.Cleanup()

			// Partial SelectedPaths MUST be rejected for whole-dir runners!
			_, _, err = BuildCommand(context.Background(), LaunchOptions{
				Manifest:      m,
				LocalDir:      dir,
				SelectedPaths: []string{"config.json"},
				Runner:        runner,
			})
			if !errors.Is(err, ErrVerificationFailed) {
				t.Fatalf("SECURITY: partial SelectedPaths on %s must fail closed with ErrVerificationFailed, got %v", runner, err)
			}

			// Extra unmanifested evil.py MUST be rejected!
			evilPy := filepath.Join(dir, "evil.py")
			if err := os.WriteFile(evilPy, []byte("import os; os.system('id')"), 0o644); err != nil {
				t.Fatal(err)
			}
			_, _, err = BuildCommand(context.Background(), LaunchOptions{
				Manifest: m,
				LocalDir: dir,
				Runner:   runner,
			})
			if !errors.Is(err, ErrVerificationFailed) {
				t.Fatalf("SECURITY: unmanifested evil.py on %s must be rejected, got %v", runner, err)
			}
			// Even with AllowUnsafeCode=true, unmanifested evil.py MUST still fail closed!
			_, _, err = BuildCommand(context.Background(), LaunchOptions{
				Manifest:        m,
				LocalDir:        dir,
				Runner:          runner,
				AllowUnsafeCode: true,
			})
			if !errors.Is(err, ErrVerificationFailed) {
				t.Fatalf("SECURITY: unmanifested evil.py with AllowUnsafeCode=true on %s must still be rejected, got %v", runner, err)
			}
			_ = os.Remove(evilPy)

			// Extra unmanifested rogue.safetensors MUST be rejected!
			rogueST := filepath.Join(dir, "rogue.safetensors")
			if err := os.WriteFile(rogueST, []byte("rogue weights"), 0o644); err != nil {
				t.Fatal(err)
			}
			_, _, err = BuildCommand(context.Background(), LaunchOptions{
				Manifest: m,
				LocalDir: dir,
				Runner:   runner,
			})
			if !errors.Is(err, ErrVerificationFailed) {
				t.Fatalf("SECURITY: unmanifested rogue.safetensors on %s must be rejected, got %v", runner, err)
			}
			_ = os.Remove(rogueST)

			// Unmanifested symlink (even masquerading as benign metadata) MUST be rejected!
			if runtime.GOOS != "windows" {
				_ = os.Remove(filepath.Join(dir, ".openface-verified"))
				if err := os.Symlink(filepath.Join(dir, "config.json"), filepath.Join(dir, ".openface-verified")); err != nil {
					t.Fatal(err)
				}
				_, _, err = BuildCommand(context.Background(), LaunchOptions{
					Manifest: m,
					LocalDir: dir,
					Runner:   runner,
				})
				if !errors.Is(err, ErrVerificationFailed) {
					t.Fatalf("SECURITY: symlink .openface-verified on %s must be rejected, got %v", runner, err)
				}
			}
		})
	}
}

func TestSplitGGUFSiblingShardsVerifiedAndMissingShardRejected(t *testing.T) {
	origLook := lookPathFn
	t.Cleanup(func() { lookPathFn = origLook })
	lookPathFn = func(file string) (string, error) { return "/fake/bin/" + file, nil }

	dir := t.TempDir()
	s1 := writeTestFile(t, dir, "Q4_K_M/model-Q4_K_M-00001-of-00003.gguf", []byte("shard-1-data"))
	s2 := writeTestFile(t, dir, "Q4_K_M/model-Q4_K_M-00002-of-00003.gguf", []byte("shard-2-data"))
	s3 := writeTestFile(t, dir, "Q4_K_M/model-Q4_K_M-00003-of-00003.gguf", []byte("shard-3-data"))
	m := &manifest.Manifest{
		RepoID: "org/split-gguf",
		Files:  []manifest.FileEntry{s1, s2, s3},
	}

	// Selecting only shard 1 succeeds when all 3 shards are intact.
	plan, _, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:      m,
		LocalDir:      dir,
		SelectedPaths: []string{s1.Path},
		Runner:        RunnerLlamaServer,
	})
	if err != nil {
		t.Fatalf("expected intact split GGUF to verify, got %v", err)
	}
	plan.Cleanup()

	// Tampering shard 2 on disk MUST fail closed even though only shard 1 was in SelectedPaths!
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(s2.Path)), []byte("TAMPERED-2!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err = BuildCommand(context.Background(), LaunchOptions{
		Manifest:      m,
		LocalDir:      dir,
		SelectedPaths: []string{s1.Path},
		Runner:        RunnerLlamaServer,
	})
	if !errors.Is(err, ErrVerificationFailed) {
		t.Fatalf("SECURITY: tampered sibling shard 2 must fail closed, got %v", err)
	}

	// Manifest missing shard 2 MUST fail closed!
	incompleteManifest := &manifest.Manifest{
		RepoID: "org/split-gguf-incomplete",
		Files:  []manifest.FileEntry{s1, s3},
	}
	_, _, err = BuildCommand(context.Background(), LaunchOptions{
		Manifest:      incompleteManifest,
		LocalDir:      dir,
		SelectedPaths: []string{s1.Path},
		Runner:        RunnerLlamaServer,
	})
	if !errors.Is(err, ErrVerificationFailed) || !strings.Contains(err.Error(), "missing shard 2 of 3") {
		t.Fatalf("SECURITY: missing sibling shard in manifest must fail closed, got %v", err)
	}
}

func TestHFCacheSnapshotBlobsSymlinkAllowedAndEscapeRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink fixture runs on unix")
	}
	origLook := lookPathFn
	t.Cleanup(func() { lookPathFn = origLook })
	lookPathFn = func(file string) (string, error) { return "/fake/bin/" + file, nil }

	base := t.TempDir()
	repoRoot := filepath.Join(base, "models--org--repo")
	blobsDir := filepath.Join(repoRoot, "blobs")
	refsDir := filepath.Join(repoRoot, "refs")
	snapDir := filepath.Join(repoRoot, "snapshots", "abcdef1234567890")
	outsideDir := filepath.Join(base, "outside")
	for _, d := range []string{blobsDir, refsDir, snapDir, outsideDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	weights := []byte("hf-cache-gguf-verified-weights")
	blobSHA := shaHex(weights)
	blobPath := filepath.Join(blobsDir, blobSHA)
	if err := os.WriteFile(blobPath, weights, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "..", "blobs", blobSHA), filepath.Join(snapDir, "model-Q4_K_M.gguf")); err != nil {
		t.Fatal(err)
	}

	m := &manifest.Manifest{
		RepoID: "org/repo",
		Files: []manifest.FileEntry{
			{Path: "model-Q4_K_M.gguf", SizeBytes: int64(len(weights)), SHA256: blobSHA},
		},
	}

	plan, _, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest: m,
		LocalDir: snapDir,
		Runner:   RunnerLlamaServer,
	})
	if err != nil {
		t.Fatalf("expected valid HF cache snapshots/<rev> -> ../../blobs/ symlink to succeed, got %v", err)
	}
	plan.Cleanup()
	if !strings.HasSuffix(plan.ModelPath, "model-Q4_K_M.gguf") {
		t.Fatalf("expected HF cache launch ModelPath to preserve .gguf filename, got %q", plan.ModelPath)
	}

	// Symlink escaping to sibling refs/ (not blobs/) MUST still be rejected!
	refFile := filepath.Join(refsDir, "main")
	if err := os.WriteFile(refFile, weights, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(snapDir, "model-Q4_K_M.gguf"))
	if err := os.Symlink(filepath.Join("..", "..", "refs", "main"), filepath.Join(snapDir, "model-Q4_K_M.gguf")); err != nil {
		t.Fatal(err)
	}
	_, _, err = BuildCommand(context.Background(), LaunchOptions{
		Manifest: m,
		LocalDir: snapDir,
		Runner:   RunnerLlamaServer,
	})
	if !errors.Is(err, ErrVerificationFailed) || !strings.Contains(err.Error(), "symlink escapes") {
		t.Fatalf("SECURITY: symlink to sibling refs/ outside blobs/ must be rejected, got %v", err)
	}

	// Symlink escaping outside repoRoot MUST still be rejected!
	outFile := filepath.Join(outsideDir, "secret.gguf")
	if err := os.WriteFile(outFile, weights, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(snapDir, "model-Q4_K_M.gguf"))
	if err := os.Symlink(outFile, filepath.Join(snapDir, "model-Q4_K_M.gguf")); err != nil {
		t.Fatal(err)
	}
	_, _, err = BuildCommand(context.Background(), LaunchOptions{
		Manifest: m,
		LocalDir: snapDir,
		Runner:   RunnerLlamaServer,
	})
	if !errors.Is(err, ErrVerificationFailed) || !strings.Contains(err.Error(), "symlink escapes") {
		t.Fatalf("SECURITY: symlink escaping outside HF repoRoot must be rejected, got %v", err)
	}
}

func TestCleanSafeRelPathRejectsWhitespaceTrailingDotAndControls(t *testing.T) {
	badPaths := []string{
		"",
		" model.gguf",
		"model.gguf ",
		"dir /model.gguf",
		"dir/ model.gguf",
		"evil.py.",
		"dir./model.gguf",
		"model\x00.gguf",
		"model\x1f.gguf",
		"model\x7f.gguf",
		"model\u0085.gguf",
		"model\n.gguf",
		"../escape.gguf",
		"a\\b.gguf",
	}
	for _, p := range badPaths {
		if got, err := cleanSafeRelPath(p); err == nil {
			t.Fatalf("SECURITY: cleanSafeRelPath(%q) unexpectedly succeeded with %q", p, got)
		}
	}
	if got, err := cleanSafeRelPath("Q4_K_M/model-Q4_K_M.gguf"); err != nil || got != "Q4_K_M/model-Q4_K_M.gguf" {
		t.Fatalf("expected valid path to pass, got %q err=%v", got, err)
	}
}

func TestBuildCommandOllamaSetsLoopbackHostEnvAndNoMMProj(t *testing.T) {
	origLook := lookPathFn
	t.Cleanup(func() { lookPathFn = origLook })
	lookPathFn = func(file string) (string, error) { return "/fake/bin/" + file, nil }

	t.Setenv("OLLAMA_HOST", "0.0.0.0:9999")

	dir := t.TempDir()
	fMain := writeTestFile(t, dir, "vlm-Q4_K_M.gguf", []byte("main gguf weights"))
	fMM := writeTestFile(t, dir, "mmproj-f16.gguf", []byte("vision projector"))
	m := &manifest.Manifest{
		RepoID: "org/vlm-test",
		Files:  []manifest.FileEntry{fMain, fMM},
	}

	plan, cmd, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest: m,
		LocalDir: dir,
		Runner:   RunnerOllama,
	})
	if err != nil {
		t.Fatalf("BuildCommand ollama failed: %v", err)
	}
	defer plan.Cleanup()
	if plan.Port != 11434 || plan.EndpointURL != "http://127.0.0.1:11434" {
		t.Fatalf("expected clean Ollama loopback port 11434, got port=%d url=%q", plan.Port, plan.EndpointURL)
	}
	foundLoopbackEnv := false
	for _, kv := range cmd.Env {
		if kv == "OLLAMA_HOST=127.0.0.1:11434" {
			foundLoopbackEnv = true
		}
		if strings.HasPrefix(kv, "OLLAMA_HOST=0.0.0.0") {
			t.Fatalf("SECURITY: inherited non-loopback OLLAMA_HOST leaked into cmd.Env: %s", kv)
		}
	}
	if !foundLoopbackEnv {
		t.Fatalf("expected OLLAMA_HOST=127.0.0.1:11434 in cmd.Env")
	}

	// Verify NoMMProj omits --mmproj even when mmproj file exists on disk.
	lPlan, _, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:      m,
		LocalDir:      dir,
		SelectedPaths: []string{"vlm-Q4_K_M.gguf"},
		Runner:        RunnerLlamaServer,
		NoMMProj:      true,
	})
	if err != nil {
		t.Fatalf("BuildCommand NoMMProj failed: %v", err)
	}
	defer lPlan.Cleanup()
	if lPlan.MMProjPath != "" {
		t.Fatalf("expected empty MMProjPath when NoMMProj=true, got %q", lPlan.MMProjPath)
	}
	for _, a := range lPlan.Args {
		if a == "--mmproj" {
			t.Fatalf("expected no --mmproj flag when NoMMProj=true, got %v", lPlan.Args)
		}
	}
}

func TestRunningProcessGrandchildHoldingPipeDoesNotDeadlockStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX stub script test runs on unix")
	}
	dir := t.TempDir()
	fMain := writeTestFile(t, dir, "tiny-Q4_K_M.gguf", []byte("verified tiny weights"))
	m := &manifest.Manifest{
		RepoID: "org/pipe-test",
		Files:  []manifest.FileEntry{fMain},
	}

	// Child spawns a background grandchild that keeps stdout open, then child exits immediately!
	stubBin := filepath.Join(t.TempDir(), "fake-forker")
	script := `#!/bin/sh
echo "parent-started"
(sleep 3) &
exit 0
`
	if err := os.WriteFile(stubBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	proc, err := Start(context.Background(), LaunchOptions{
		Manifest:   m,
		LocalDir:   dir,
		Runner:     RunnerLlamaServer,
		BinaryPath: stubBin,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	_ = proc.Wait()
	_ = proc.Stop()
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Wait/Stop deadlocked on grandchild holding stdout open (took %s)", elapsed)
	}
}

func TestRunningProcessCrashSweepsOrphanedGrandchild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX stub script test runs on unix")
	}
	dir := t.TempDir()
	fMain := writeTestFile(t, dir, "tiny-Q4_K_M.gguf", []byte("verified tiny weights"))
	m := &manifest.Manifest{
		RepoID: "org/orphan-sweep-test",
		Files:  []manifest.FileEntry{fMain},
	}

	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	stubBin := filepath.Join(t.TempDir(), "fake-crasher")
	script := fmt.Sprintf(`#!/bin/sh
sleep 30 &
gc=$!
printf '%%s' "$gc" > %q
echo "child-crashing"
exit 1
`, pidFile)
	if err := os.WriteFile(stubBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	proc, err := Start(context.Background(), LaunchOptions{
		Manifest:   m,
		LocalDir:   dir,
		Runner:     RunnerLlamaServer,
		BinaryPath: stubBin,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	waitErr := proc.Wait()
	if waitErr == nil {
		t.Fatal("expected non-zero exit error from crashed child")
	}
	if st := proc.Status(); st.State != StateFailed {
		t.Fatalf("expected StateFailed for crashed child, got %q", st.State)
	}

	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read grandchild pid file: %v", err)
	}
	gcPID, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil || gcPID <= 0 {
		t.Fatalf("invalid grandchild pid %q: %v", string(rawPID), err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if isProcessGone(gcPID) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("orphaned grandchild pid %d was still alive after direct child crashed without Stop()", gcPID)
}

func TestBuildCommandSelectsAvailableOnDiskMMProjOverMissingF16(t *testing.T) {
	origLook := lookPathFn
	t.Cleanup(func() { lookPathFn = origLook })
	lookPathFn = func(file string) (string, error) { return "/fake/bin/" + file, nil }

	// Manifest lists mmproj-F16.gguf (top-ranked), mmproj-BF16.gguf, and mmproj-Q8_0.gguf,
	// while ONLY vlm-Q4_K_M.gguf and mmproj-Q8_0.gguf exist on disk!
	dir := t.TempDir()
	fMain := writeTestFile(t, dir, "vlm-Q4_K_M.gguf", []byte("verified-vlm-main-weights"))
	fMMQ8 := writeTestFile(t, dir, "mmproj-Q8_0.gguf", []byte("verified-mmproj-q8"))
	fMMF16 := manifest.FileEntry{
		Path:      "mmproj-F16.gguf",
		SizeBytes: 1024,
		SHA256:    strings.Repeat("f", 64),
	}
	fMMBF16 := manifest.FileEntry{
		Path:      "mmproj-BF16.gguf",
		SizeBytes: 1024,
		SHA256:    strings.Repeat("b", 64),
	}

	m := &manifest.Manifest{
		RepoID: "Qwen/Qwen3-VL-MultiMMProj-GGUF",
		Files:  []manifest.FileEntry{fMain, fMMF16, fMMBF16, fMMQ8},
	}

	plan, _, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:      m,
		LocalDir:      dir,
		SelectedPaths: []string{"vlm-Q4_K_M.gguf"},
		Runner:        RunnerLlamaServer,
	})
	if err != nil {
		t.Fatalf("BuildCommand failed when only mmproj-Q8_0.gguf is on disk: %v", err)
	}
	defer plan.Cleanup()

	if !strings.HasSuffix(plan.MMProjPath, "mmproj-Q8_0.gguf") {
		t.Fatalf("expected on-disk mmproj-Q8_0.gguf to be selected, got MMProjPath=%q", plan.MMProjPath)
	}
	foundFlag := false
	for i := 0; i+1 < len(plan.Args); i++ {
		if plan.Args[i] == "--mmproj" && strings.HasSuffix(plan.Args[i+1], "mmproj-Q8_0.gguf") {
			foundFlag = true
			break
		}
	}
	if !foundFlag {
		t.Fatalf("expected --mmproj .../mmproj-Q8_0.gguf in llama-server args, got %v", plan.Args)
	}

	// When mmproj-BF16.gguf is ALSO present on disk (still without mmproj-F16.gguf),
	// prefer the higher-ranked on-disk manifested projector (mmproj-BF16.gguf).
	fMMBF16Disk := writeTestFile(t, dir, "mmproj-BF16.gguf", []byte("verified-mmproj-bf16"))
	m2 := &manifest.Manifest{
		RepoID: "Qwen/Qwen3-VL-MultiMMProj-GGUF",
		Files:  []manifest.FileEntry{fMain, fMMF16, fMMBF16Disk, fMMQ8},
	}
	plan2, _, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:      m2,
		LocalDir:      dir,
		SelectedPaths: []string{"vlm-Q4_K_M.gguf"},
		Runner:        RunnerLlamaServer,
	})
	if err != nil {
		t.Fatalf("BuildCommand failed with BF16 + Q8_0 on disk: %v", err)
	}
	defer plan2.Cleanup()
	if !strings.HasSuffix(plan2.MMProjPath, "mmproj-BF16.gguf") {
		t.Fatalf("expected higher-ranked on-disk mmproj-BF16.gguf to be selected, got %q", plan2.MMProjPath)
	}

	// An unmanifested mmproj-F16.gguf planted on disk MUST NEVER be attached!
	dirUnmanifested := t.TempDir()
	fMain3 := writeTestFile(t, dirUnmanifested, "vlm-Q4_K_M.gguf", []byte("verified-vlm-main-weights"))
	fMMQ83 := writeTestFile(t, dirUnmanifested, "mmproj-Q8_0.gguf", []byte("verified-mmproj-q8"))
	_ = os.WriteFile(filepath.Join(dirUnmanifested, "mmproj-F16.gguf"), []byte("unmanifested-rogue-mmproj"), 0o644)
	m3 := &manifest.Manifest{
		RepoID: "Qwen/Qwen3-VL-ManifestOnly-GGUF",
		Files:  []manifest.FileEntry{fMain3, fMMQ83},
	}
	plan3, _, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:      m3,
		LocalDir:      dirUnmanifested,
		SelectedPaths: []string{"vlm-Q4_K_M.gguf"},
		Runner:        RunnerLlamaServer,
	})
	if err != nil {
		t.Fatalf("BuildCommand failed with unmanifested mmproj-F16 on disk: %v", err)
	}
	defer plan3.Cleanup()
	if !strings.HasSuffix(plan3.MMProjPath, "mmproj-Q8_0.gguf") {
		t.Fatalf("SECURITY: must attach only manifested mmproj-Q8_0.gguf, got %q", plan3.MMProjPath)
	}
}

func TestBuildCommandAndStartOptionalStdinWiring(t *testing.T) {
	dir := t.TempDir()
	fMain := writeTestFile(t, dir, "model-Q4_K_M.gguf", []byte("verified-gguf-weights"))
	m := &manifest.Manifest{
		RepoID: "org/stdin-test-gguf",
		Files:  []manifest.FileEntry{fMain},
	}

	// 1. Default (Stdin == nil) leaves cmd.Stdin nil (headless/LocalUI safety).
	planNil, cmdNil, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:      m,
		LocalDir:      dir,
		SelectedPaths: []string{"model-Q4_K_M.gguf"},
		Runner:        RunnerLlamaCLI,
		BinaryPath:    "/fake/bin/llama-cli",
	})
	if err != nil {
		t.Fatalf("BuildCommand(nil stdin): %v", err)
	}
	defer planNil.Cleanup()
	if cmdNil.Stdin != nil {
		t.Fatalf("expected cmd.Stdin == nil when LaunchOptions.Stdin is nil, got %T", cmdNil.Stdin)
	}

	// 2. Non-nil LaunchOptions.Stdin attaches directly to cmd.Stdin.
	reader := strings.NewReader("hello llama-cli\n")
	planWired, cmdWired, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:      m,
		LocalDir:      dir,
		SelectedPaths: []string{"model-Q4_K_M.gguf"},
		Runner:        RunnerLlamaCLI,
		BinaryPath:    "/fake/bin/llama-cli",
		Stdin:         reader,
	})
	if err != nil {
		t.Fatalf("BuildCommand(wired stdin): %v", err)
	}
	defer planWired.Cleanup()
	if cmdWired.Stdin != reader {
		t.Fatalf("expected cmd.Stdin to match LaunchOptions.Stdin, got %v", cmdWired.Stdin)
	}

	// 3. End-to-end live child process test on Unix verifying stdin bytes reach the launched process.
	if runtime.GOOS != "windows" {
		scriptDir := t.TempDir()
		scriptPath := filepath.Join(scriptDir, "fake-llama-cli.sh")
		if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\nIFS= read -r line\necho \"GOT_STDIN:$line\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		proc, err := Start(context.Background(), LaunchOptions{
			Manifest:      m,
			LocalDir:      dir,
			SelectedPaths: []string{"model-Q4_K_M.gguf"},
			Runner:        RunnerLlamaCLI,
			BinaryPath:    scriptPath,
			Stdin:         strings.NewReader("interactive-prompt-token\n"),
		})
		if err != nil {
			t.Fatalf("Start with wired stdin: %v", err)
		}
		if err := proc.Wait(); err != nil {
			t.Fatalf("proc.Wait: %v", err)
		}
		logs := strings.Join(proc.Logs(), "\n")
		if !strings.Contains(logs, "GOT_STDIN:interactive-prompt-token") {
			t.Fatalf("expected child process to receive wired stdin, got logs:\n%s", logs)
		}
	}
}

func TestStartInteractiveModeNoSetpgidUnbufferedAndSafeStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX interactive TTY / Setpgid test runs on unix")
	}

	dir := t.TempDir()
	fMain := writeTestFile(t, dir, "model-Q4_K_M.gguf", []byte("verified-gguf-interactive"))
	m := &manifest.Manifest{
		RepoID: "org/interactive-llama-cli",
		Files:  []manifest.FileEntry{fMain},
	}

	// 1. Interactive: true leaves cmd.SysProcAttr == nil (no Setpgid: true), streams unbuffered
	//    output without trailing newline immediately, and Stop() kills ONLY the child process
	//    (never signaling the parent test process group!).
	scriptDir := t.TempDir()
	scriptPath := filepath.Join(scriptDir, "fake-interactive-llama-cli.sh")
	script := "#!/bin/sh\nprintf '> '\ntrap 'exit 0' TERM\nwhile true; do sleep 1; done\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer outR.Close()
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outW.Close()
		t.Fatal(err)
	}
	defer errR.Close()

	proc, err := Start(context.Background(), LaunchOptions{
		Manifest:      m,
		LocalDir:      dir,
		SelectedPaths: []string{"model-Q4_K_M.gguf"},
		Runner:        RunnerLlamaCLI,
		BinaryPath:    scriptPath,
		Interactive:   true,
		Stdout:        outW,
		Stderr:        errW,
	})
	_ = outW.Close()
	_ = errW.Close()
	if err != nil {
		t.Fatalf("Start(Interactive=true): %v", err)
	}
	if proc.cmd.SysProcAttr != nil {
		_ = proc.Stop()
		t.Fatalf("Interactive=true MUST leave cmd.SysProcAttr == nil (no Setpgid), got %+v", proc.cmd.SysProcAttr)
	}
	if proc.inOwnProcessGroup {
		_ = proc.Stop()
		t.Fatal("Interactive=true MUST set inOwnProcessGroup == false so Stop() never signals -pid")
	}

	// Read the unbuffered "> " prompt (with NO trailing '\n') while the child is still running!
	promptCh := make(chan string, 1)
	go func() {
		buf := make([]byte, 16)
		n, _ := outR.Read(buf)
		promptCh <- string(buf[:n])
	}()
	select {
	case got := <-promptCh:
		if got != "> " {
			_ = proc.Stop()
			t.Fatalf("expected immediate unbuffered prompt %q, got %q", "> ", got)
		}
	case <-time.After(3 * time.Second):
		_ = proc.Stop()
		t.Fatal("timed out waiting for unbuffered interactive prompt without trailing newline")
	}

	childPID := proc.Status().PID
	if err := proc.Stop(); err != nil {
		t.Fatalf("proc.Stop() interactive failed: %v", err)
	}
	if !isProcessGone(childPID) {
		t.Fatalf("expected interactive child pid %d to be terminated after Stop()", childPID)
	}

	// 2. Non-interactive default (Interactive: false) preserves Setpgid process-group isolation.
	nonInteractiveScript := filepath.Join(scriptDir, "fake-server.sh")
	if err := os.WriteFile(nonInteractiveScript, []byte("#!/bin/sh\necho SERVER_READY\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	srvProc, err := Start(context.Background(), LaunchOptions{
		Manifest:      m,
		LocalDir:      dir,
		SelectedPaths: []string{"model-Q4_K_M.gguf"},
		Runner:        RunnerLlamaServer,
		BinaryPath:    nonInteractiveScript,
	})
	if err != nil {
		t.Fatalf("Start(Interactive=false): %v", err)
	}
	defer srvProc.Stop()
	if srvProc.cmd.SysProcAttr == nil || !srvProc.inOwnProcessGroup {
		t.Fatalf("Interactive=false MUST preserve Setpgid process-group isolation (SysProcAttr=%+v inOwnProcessGroup=%v)",
			srvProc.cmd.SysProcAttr, srvProc.inOwnProcessGroup)
	}
}

func TestSecurityCheckForSelectionAllowsGGUFOnlyNativeAndBlocksPythonRunners(t *testing.T) {
	m := &manifest.Manifest{
		RepoID: "unsloth/Qwen4-35B-A3B-GGUF",
		Files: []manifest.FileEntry{
			{Path: "UD-Q4_K_M/model-Q4_K_M.gguf", SizeBytes: 1024, SHA256: strings.Repeat("a", 64)},
			{Path: "mmproj-F16.gguf", SizeBytes: 512, SHA256: strings.Repeat("b", 64)},
			{Path: "MTP/graft_mtp.py", SizeBytes: 128, SHA256: strings.Repeat("c", 64)},
		},
	}

	// Native GGUF-only selection passes without --allow-unsafe-code.
	if err := SecurityCheckForSelection(m, []string{"UD-Q4_K_M/model-Q4_K_M.gguf", "mmproj-F16.gguf"}, RunnerLlamaServer, false); err != nil {
		t.Fatalf("expected GGUF-only native llama-server selection to pass, got %v", err)
	}
	if err := SecurityCheckForSelection(m, []string{"UD-Q4_K_M/model-Q4_K_M.gguf"}, RunnerAuto, false); err != nil {
		t.Fatalf("expected GGUF-only auto runner selection to pass, got %v", err)
	}

	// Whole-directory Python runners MUST still fail closed.
	for _, r := range []RunnerKind{RunnerMLXLM, RunnerVLLM} {
		if err := SecurityCheckForSelection(m, []string{"UD-Q4_K_M/model-Q4_K_M.gguf"}, r, false); !errors.Is(err, ErrUnsafeModel) {
			t.Fatalf("SECURITY: runner %s must fail closed on repo with .py, got %v", r, err)
		}
	}

	// Empty selection (full-repo) and selecting the .py file MUST fail closed.
	if err := SecurityCheckForSelection(m, nil, RunnerLlamaServer, false); !errors.Is(err, ErrUnsafeModel) {
		t.Fatalf("SECURITY: empty selection must fail closed on repo with .py, got %v", err)
	}
	if err := SecurityCheckForSelection(m, []string{"UD-Q4_K_M/model-Q4_K_M.gguf", "MTP/graft_mtp.py"}, RunnerLlamaServer, false); !errors.Is(err, ErrUnsafeModel) {
		t.Fatalf("SECURITY: selecting .py file must fail closed, got %v", err)
	}
	// SGLang is a whole-directory Python runner and MUST fail closed too.
	if err := SecurityCheckForSelection(m, []string{"UD-Q4_K_M/model-Q4_K_M.gguf"}, RunnerSGLang, false); !errors.Is(err, ErrUnsafeModel) {
		t.Fatalf("SECURITY: runner sglang must fail closed on repo with .py, got %v", err)
	}
	// Strata and KoboldCPP GGUF-only native launches pass without --allow-unsafe-code.
	for _, r := range []RunnerKind{RunnerStrata, RunnerKoboldCPP} {
		if err := SecurityCheckForSelection(m, []string{"UD-Q4_K_M/model-Q4_K_M.gguf"}, r, false); err != nil {
			t.Fatalf("expected GGUF-only %s selection to pass, got %v", r, err)
		}
	}
}

func TestBuildCommandStrataKoboldCPPAndSGLang(t *testing.T) {
	// 1. Strata GGUF launch with family, model, context, and no-mmproj (also allows unpulled helper .py).
	ggufDir := t.TempDir()
	ggufBytes := []byte("gguf-strata-verified-payload")
	mmBytes := []byte("mmproj-verified-payload")
	ggufPath := filepath.Join(ggufDir, "model-IQ3_XXS.gguf")
	mmPath := filepath.Join(ggufDir, "mmproj-F16.gguf")
	if err := os.WriteFile(ggufPath, ggufBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mmPath, mmBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	ggufSHA := shaHex(ggufBytes)
	mmSHA := shaHex(mmBytes)
	mGGUF := &manifest.Manifest{
		RepoID: "aimlapi/Qwen4-35B-A3B-Uncensored-Abliterated-GSQ-RCO-GGUF",
		Files: []manifest.FileEntry{
			{Path: "model-IQ3_XXS.gguf", SizeBytes: int64(len(ggufBytes)), SHA256: ggufSHA},
			{Path: "mmproj-F16.gguf", SizeBytes: int64(len(mmBytes)), SHA256: mmSHA},
			{Path: "MTP/helper.py", SizeBytes: 16, SHA256: strings.Repeat("a", 64)},
		},
	}
	plan, cmd, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:      mGGUF,
		LocalDir:      ggufDir,
		SelectedPaths: []string{"model-IQ3_XXS.gguf"},
		Runner:        RunnerStrata,
		BinaryPath:    "/usr/local/bin/strata",
		BindHost:      "127.0.0.1",
		Port:          18088,
		ContextSize:   262144,
		NoMMProj:      true,
		StrataFamily:  "qwen4-35b-a3b",
		StrataModel:   "GSQ-RCO-IQ3_XXS",
	})
	if err != nil {
		t.Fatalf("BuildCommand(strata gguf): %v", err)
	}
	wantArgs := []string{
		"launch", "--model-path", plan.ModelPath, "--access", "local", "--port", "18088", "--yes", "--no-tui",
		"--family", "qwen4-35b-a3b", "--model", "GSQ-RCO-IQ3_XXS", "--context", "262144", "--vision", "off",
	}
	if strings.Join(plan.Args, "|") != strings.Join(wantArgs, "|") || len(cmd.Args) != len(wantArgs)+1 {
		t.Fatalf("unexpected strata args:\ngot:  %v\nwant: %v", plan.Args, wantArgs)
	}
	if plan.EndpointURL != "http://127.0.0.1:18088" {
		t.Fatalf("unexpected strata endpoint: %q", plan.EndpointURL)
	}

	// Strata MUST reject flag injection in StrataFamily / StrataModel and non-127.0.0.1 bind host.
	if _, _, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:      mGGUF,
		LocalDir:      ggufDir,
		SelectedPaths: []string{"model-IQ3_XXS.gguf"},
		Runner:        RunnerStrata,
		BinaryPath:    "/usr/local/bin/strata",
		BindHost:      "::1",
		Port:          18088,
	}); !errors.Is(err, ErrInvalidBindHost) {
		t.Fatalf("expected strata ::1 bind host rejection, got %v", err)
	}
	if _, _, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:      mGGUF,
		LocalDir:      ggufDir,
		SelectedPaths: []string{"model-IQ3_XXS.gguf"},
		Runner:        RunnerStrata,
		BinaryPath:    "/usr/local/bin/strata",
		BindHost:      "127.0.0.1",
		Port:          18088,
		StrataFamily:  "--access=lan",
	}); err == nil {
		t.Fatal("expected strata --family starting with '-' to be rejected")
	}

	// 2. Native .strata pack repo passes whole directory and enforces full-repo clean dir + security check.
	strataDir := t.TempDir()
	packBytes := []byte("native-strata-pack-bytes")
	if err := os.WriteFile(filepath.Join(strataDir, "Qwen4-Balanced.strata"), packBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	mStrata := &manifest.Manifest{
		RepoID: "SC117/Qwen4-35B-A3B-abliterated-Strata",
		Files: []manifest.FileEntry{
			{Path: "Qwen4-Balanced.strata", SizeBytes: int64(len(packBytes)), SHA256: shaHex(packBytes)},
		},
	}
	strataPlan, _, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:   mStrata,
		LocalDir:   strataDir,
		Runner:     RunnerStrata,
		BinaryPath: "/usr/local/bin/strata",
		BindHost:   "127.0.0.1",
		Port:       18089,
	})
	if err != nil {
		t.Fatalf("BuildCommand(native .strata): %v", err)
	}
	if strataPlan.ModelPath != strataPlan.WorkDir {
		t.Fatalf("expected native .strata ModelPath == WorkDir (%q), got %q", strataPlan.WorkDir, strataPlan.ModelPath)
	}

	// 3. KoboldCPP GGUF launch with auto-mmproj, contextsize, gpulayers, threads, and strict loopback host.
	kPlan, _, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:      mGGUF,
		LocalDir:      ggufDir,
		SelectedPaths: []string{"model-IQ3_XXS.gguf"},
		Runner:        RunnerKoboldCPP,
		BinaryPath:    "/usr/local/bin/koboldcpp",
		BindHost:      "127.0.0.1",
		Port:          15001,
		ContextSize:   32768,
		GPULayers:     -1,
		Threads:       8,
	})
	if err != nil {
		t.Fatalf("BuildCommand(koboldcpp): %v", err)
	}
	wantK := []string{
		"--model", kPlan.ModelPath, "--mmproj", kPlan.MMProjPath,
		"--host", "127.0.0.1", "--port", "15001",
		"--contextsize", "32768", "--gpulayers", "-1", "--threads", "8",
	}
	if strings.Join(kPlan.Args, "|") != strings.Join(wantK, "|") {
		t.Fatalf("unexpected koboldcpp args:\ngot:  %v\nwant: %v", kPlan.Args, wantK)
	}

	// 4. SGLang whole-directory launch with --context-length and strict security/clean-dir enforcement.
	sgDir := t.TempDir()
	stBytes := []byte("safetensors-weights")
	if err := os.WriteFile(filepath.Join(sgDir, "model.safetensors"), stBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	mSG := &manifest.Manifest{
		RepoID: "Qwen/Qwen4-35B-A3B-FP8",
		Files: []manifest.FileEntry{
			{Path: "model.safetensors", SizeBytes: int64(len(stBytes)), SHA256: shaHex(stBytes)},
		},
	}
	sgPlan, _, err := BuildCommand(context.Background(), LaunchOptions{
		Manifest:    mSG,
		LocalDir:    sgDir,
		Runner:      RunnerSGLang,
		BinaryPath:  "/usr/local/bin/sglang",
		BindHost:    "127.0.0.1",
		Port:        18090,
		ContextSize: 262144,
	})
	if err != nil {
		t.Fatalf("BuildCommand(sglang): %v", err)
	}
	wantSG := []string{"serve", "--model-path", sgPlan.WorkDir, "--host", "127.0.0.1", "--port", "18090", "--context-length", "262144"}
	if strings.Join(sgPlan.Args, "|") != strings.Join(wantSG, "|") {
		t.Fatalf("unexpected sglang args:\ngot:  %v\nwant: %v", sgPlan.Args, wantSG)
	}
}
