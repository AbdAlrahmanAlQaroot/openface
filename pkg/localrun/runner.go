// Package localrun provides a fail-closed, SHA-256 verified local inference launcher
// supporting llama-server, llama-cli, mlx_lm.server, ollama, and vllm with strict
// loopback binding, supply-chain security checks, and clean child process lifecycle management.
package localrun

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	sha256simd "github.com/minio/sha256-simd"

	"github.com/openface-ai/openface/pkg/hwfit"
	"github.com/openface-ai/openface/pkg/manifest"
)

// RunnerKind identifies a supported local model inference runtime.
type RunnerKind string

const (
	RunnerAuto        RunnerKind = "auto"
	RunnerLlamaServer RunnerKind = "llama-server"
	RunnerLlamaCLI    RunnerKind = "llama-cli"
	RunnerStrata      RunnerKind = "strata"
	RunnerKoboldCPP   RunnerKind = "koboldcpp"
	RunnerMLXLM       RunnerKind = "mlx_lm"
	RunnerOllama      RunnerKind = "ollama"
	RunnerVLLM        RunnerKind = "vllm"
	RunnerSGLang      RunnerKind = "sglang"
)

const (
	DefaultBindHost    = "127.0.0.1"
	DefaultMaxLogLines = 200
	maxLogLineBytes    = 4096
	stopGraceTimeout   = 2 * time.Second
)

var (
	// ErrUnsafeModel is returned when a manifest contains pickle weights or custom Python code
	// and AllowUnsafeCode is false.
	ErrUnsafeModel = errors.New("localrun: unsafe model artifacts detected")
	// ErrVerificationFailed is returned when on-disk files fail size, symlink, or SHA-256 verification.
	ErrVerificationFailed = errors.New("localrun: on-disk SHA-256 verification failed")
	// ErrInvalidBindHost is returned when a non-loopback BindHost is requested.
	ErrInvalidBindHost = errors.New("localrun: bind host must be strict loopback (127.0.0.1 or ::1)")
	// ErrNoRunnerAvailable is returned when no compatible local inference runner is installed.
	ErrNoRunnerAvailable = errors.New("localrun: no compatible local inference runner found in PATH")
)

var (
	// Testable hooks for runner discovery and platform checks.
	lookPathFn    = exec.LookPath
	currentGOOS   = runtime.GOOS
	currentGOARCH = runtime.GOARCH

	validOllamaModelNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,127}$`)
	splitGGUFRe            = regexp.MustCompile(`(?i)^(.+?)-(\d{4,5})-of-(\d{4,5})\.gguf$`)
)

// RunnerInfo describes an installed local inference binary discovered via exec.LookPath.
type RunnerInfo struct {
	Kind      RunnerKind `json:"kind"`
	Binary    string     `json:"binary"`
	Path      string     `json:"path"`
	Available bool       `json:"available"`
	Preferred bool       `json:"preferred,omitempty"`
}

type runnerSpec struct {
	kind   RunnerKind
	binary string
}

var supportedRunners = []runnerSpec{
	{kind: RunnerLlamaServer, binary: "llama-server"},
	{kind: RunnerLlamaCLI, binary: "llama-cli"},
	{kind: RunnerStrata, binary: "strata"},
	{kind: RunnerKoboldCPP, binary: "koboldcpp"},
	{kind: RunnerMLXLM, binary: "mlx_lm.server"},
	{kind: RunnerOllama, binary: "ollama"},
	{kind: RunnerVLLM, binary: "vllm"},
	{kind: RunnerSGLang, binary: "sglang"},
}

// DetectInstalledRunners probes PATH via exec.LookPath for supported local inference engines.
// On darwin/arm64, mlx_lm.server is flagged Preferred for Apple Silicon MLX repositories.
func DetectInstalledRunners() []RunnerInfo {
	var out []RunnerInfo
	for _, spec := range supportedRunners {
		p, err := lookPathFn(spec.binary)
		if err != nil || strings.TrimSpace(p) == "" {
			continue
		}
		info := RunnerInfo{
			Kind:      spec.kind,
			Binary:    spec.binary,
			Path:      p,
			Available: true,
			Preferred: spec.kind == RunnerMLXLM && currentGOOS == "darwin" && currentGOARCH == "arm64",
		}
		out = append(out, info)
	}
	return out
}

// SecurityCheck inspects m via manifest.EffectiveSecurity and refuses repositories containing
// legacy pickle weight formats or custom Python (.py) code unless allowUnsafeCode is true.
func SecurityCheck(m *manifest.Manifest, allowUnsafeCode bool) error {
	if m == nil {
		return fmt.Errorf("%w: manifest is required for launch security verification", ErrUnsafeModel)
	}
	sec := manifest.EffectiveSecurity(*m)
	if !sec.HasPickleFiles && !sec.HasPythonCode {
		return nil
	}
	if allowUnsafeCode {
		return nil
	}

	var reasons []string
	if sec.HasPickleFiles {
		reasons = append(reasons, fmt.Sprintf("pickle weight files (%s)", summarizeFileList(sec.PickleFiles, 3)))
	}
	if sec.HasPythonCode {
		reasons = append(reasons, fmt.Sprintf("custom Python code files (%s)", summarizeFileList(sec.PythonFiles, 3)))
	}
	return fmt.Errorf(
		"%w for %s: repository contains %s which can execute arbitrary code when loaded; prefer .gguf or .safetensors releases, or inspect every file and re-run with --allow-unsafe-code",
		ErrUnsafeModel,
		m.RepoID,
		strings.Join(reasons, " and "),
	)
}

// isStrictlyGGUFSelection reports whether selectedPaths is non-empty, every path resolves
// cleanly to a manifest entry, and every resolved entry is strictly a .gguf file (no .py
// scripts, pickle weights, or arbitrary sidecar files).
func isStrictlyGGUFSelection(m *manifest.Manifest, selectedPaths []string) bool {
	if m == nil || len(selectedPaths) == 0 {
		return false
	}
	entries, err := resolveRequiredEntries(m, selectedPaths)
	if err != nil || len(entries) == 0 {
		return false
	}
	for _, fe := range entries {
		if !strings.HasSuffix(strings.ToLower(strings.TrimSpace(fe.Path)), ".gguf") {
			return false
		}
	}
	sec := manifest.AuditSecurity(entries)
	return !sec.HasPickleFiles && !sec.HasPythonCode
}

// SecurityCheckForSelection enforces SecurityCheck with safe scoping for native GGUF-only
// launches: when runner is not a whole-directory Python engine (vllm / mlx_lm) and every
// selected file is strictly a verified .gguf weight/mmproj file, unpulled helper .py or
// pickle files elsewhere in the repository cannot be loaded or executed by llama.cpp / Ollama.
// Whole-directory runners, full-repo launches (empty selectedPaths), and any selection
// containing non-GGUF files still fail closed via full-manifest SecurityCheck.
func SecurityCheckForSelection(m *manifest.Manifest, selectedPaths []string, runner RunnerKind, allowUnsafeCode bool) error {
	if m == nil {
		return fmt.Errorf("%w: manifest is required for launch security verification", ErrUnsafeModel)
	}
	if allowUnsafeCode {
		return nil
	}
	if !isWholeDirRunner(runner) && isStrictlyGGUFSelection(m, selectedPaths) {
		return nil
	}
	return SecurityCheck(m, false)
}

func summarizeFileList(files []string, limit int) string {
	if len(files) == 0 {
		return "detected in manifest security audit"
	}
	if len(files) <= limit {
		return strings.Join(files, ", ")
	}
	return fmt.Sprintf("%s (+%d more)", strings.Join(files[:limit], ", "), len(files)-limit)
}

// VerifyRepoFilesOnDisk verifies every required file (all files in m.Files when selectedPaths
// is empty, or the exact selectedPaths subset) against m.Files[].SizeBytes and SHA256 using
// parallel sha256-simd workers across runtime.NumCPU() cores. Fails closed on missing files,
// non-regular files, symlinks escaping localDir, size mismatches, or SHA-256 tampering.
func VerifyRepoFilesOnDisk(ctx context.Context, m *manifest.Manifest, localDir string, selectedPaths []string) error {
	if m == nil {
		return fmt.Errorf("%w: manifest is nil", ErrVerificationFailed)
	}
	if strings.TrimSpace(localDir) == "" {
		return fmt.Errorf("%w: local directory is empty", ErrVerificationFailed)
	}
	if len(m.Files) == 0 {
		return fmt.Errorf("%w: manifest contains no files", ErrVerificationFailed)
	}

	realRoot, err := canonicalizeDir(localDir)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrVerificationFailed, err)
	}

	required, err := resolveRequiredEntries(m, selectedPaths)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrVerificationFailed, err)
	}

	type verifyJob struct {
		entry        manifest.FileEntry
		resolvedPath string
		wantSHA      string
	}

	jobs := make([]verifyJob, 0, len(required))
	for _, entry := range required {
		if err := ctx.Err(); err != nil {
			return err
		}
		normRel, err := cleanSafeRelPath(entry.Path)
		if err != nil {
			return fmt.Errorf("%w: invalid manifest path %q: %v", ErrVerificationFailed, entry.Path, err)
		}
		wantSHA := strings.ToLower(strings.TrimSpace(entry.SHA256))
		if !isHex64(wantSHA) {
			return fmt.Errorf("%w: manifest entry %q lacks a valid 64-hex SHA-256 digest", ErrVerificationFailed, entry.Path)
		}
		if entry.SizeBytes < 0 {
			return fmt.Errorf("%w: manifest entry %q has invalid negative size %d", ErrVerificationFailed, entry.Path, entry.SizeBytes)
		}

		_, resolvedPath, fi, err := resolveVerifiedPathInRoot(realRoot, normRel)
		if err != nil {
			return fmt.Errorf("%w: %q: %v", ErrVerificationFailed, entry.Path, err)
		}
		if fi.Size() != entry.SizeBytes {
			return fmt.Errorf("%w: size mismatch for %q: on-disk=%d manifest=%d", ErrVerificationFailed, entry.Path, fi.Size(), entry.SizeBytes)
		}
		jobs = append(jobs, verifyJob{
			entry:        entry,
			resolvedPath: resolvedPath,
			wantSHA:      wantSHA,
		})
	}

	workers := runtime.NumCPU()
	if workers < 1 {
		workers = 1
	}
	if workers > len(jobs) {
		workers = len(jobs)
	}

	verifyCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobCh := make(chan verifyJob, len(jobs))
	for _, j := range jobs {
		jobCh <- j
	}
	close(jobCh)

	var errMu sync.Mutex
	var firstErr error
	setErr := func(e error) {
		if e == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = e
		}
		errMu.Unlock()
		cancel()
	}

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 1<<20) // 1 MiB sequential hash buffer
			for job := range jobCh {
				if err := verifyCtx.Err(); err != nil {
					setErr(err)
					return
				}
				gotSHA, gotBytes, err := hashRegularFileCtx(verifyCtx, job.resolvedPath, buf)
				if err != nil {
					setErr(fmt.Errorf("%w: hash %q: %v", ErrVerificationFailed, job.entry.Path, err))
					return
				}
				if gotBytes != job.entry.SizeBytes {
					setErr(fmt.Errorf("%w: size changed while reading %q: read=%d manifest=%d", ErrVerificationFailed, job.entry.Path, gotBytes, job.entry.SizeBytes))
					return
				}
				if gotSHA != job.wantSHA {
					setErr(fmt.Errorf("%w: SHA-256 mismatch for %q: got=%s want=%s", ErrVerificationFailed, job.entry.Path, gotSHA, job.wantSHA))
					return
				}
			}
		}()
	}
	wg.Wait()

	return firstErr
}

// ValidateBindHost ensures host is strictly a loopback IP literal (127.0.0.1 or ::1).
// Empty host defaults to 127.0.0.1. Non-loopback or wildcard hosts (0.0.0.0, ::, LAN IPs)
// are unconditionally rejected.
func ValidateBindHost(host string) (string, error) {
	h := strings.TrimSpace(host)
	if h == "" {
		return DefaultBindHost, nil
	}
	h = strings.TrimPrefix(strings.TrimSuffix(h, "]"), "[")
	if h == "127.0.0.1" || h == "::1" {
		return h, nil
	}
	return "", fmt.Errorf("%w: got %q", ErrInvalidBindHost, host)
}

// AllocateLoopbackPort binds an ephemeral port on a validated loopback address (127.0.0.1 or ::1)
// and returns the allocated port number.
func AllocateLoopbackPort(host string) (int, error) {
	bindHost, err := ValidateBindHost(host)
	if err != nil {
		return 0, err
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(bindHost, "0"))
	if err != nil {
		return 0, fmt.Errorf("localrun: allocate loopback port on %s: %w", bindHost, err)
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || addr.Port <= 0 {
		return 0, fmt.Errorf("localrun: failed to determine allocated TCP port")
	}
	return addr.Port, nil
}

// LaunchOptions configures a verified local inference launch.
type LaunchOptions struct {
	Manifest        *manifest.Manifest
	LocalDir        string
	SelectedPaths   []string   // Optional subset (e.g. chosen GGUF quant + optional mmproj)
	Runner          RunnerKind // Default "auto"
	BinaryPath      string     // Optional explicit path override for the runner binary
	BindHost        string     // Default "127.0.0.1"; MUST be 127.0.0.1 or ::1
	Port            int        // 0 = auto-allocate a free loopback port
	AllowUnsafeCode bool       // Must be true to permit pickle or .py code repositories
	NoMMProj        bool       // Disable automatic VLM mmproj*.gguf verification & --mmproj wiring
	ContextSize     int        // Optional context window (--ctx-size / --context / --contextsize / --max-model-len / --context-length)
	GPULayers       int        // Optional llama.cpp / koboldcpp GPU layers (--n-gpu-layers / --gpulayers)
	Threads         int        // Optional llama.cpp / koboldcpp CPU threads (--threads)
	OllamaModelName string     // Optional Ollama model tag when Runner == "ollama"
	StrataFamily    string     // Optional Strata --family identifier when Runner == "strata"
	StrataModel     string     // Optional Strata --model quant identifier when Runner == "strata"
	MaxLogLines     int        // Ring buffer capacity (default 200)
	Stdin           io.Reader  // Optional stdin stream (e.g. os.Stdin for interactive llama-cli; nil for headless/server)
	Interactive     bool       // Keep child in foreground TTY process group (no Setpgid) and stream directly without line buffering
	Stdout          io.Writer  // Optional direct stdout writer used when Interactive is true
	Stderr          io.Writer  // Optional direct stderr writer used when Interactive is true
}

// LaunchPlan captures the verified binary, exact argv slice (zero shell interpolation),
// resolved file paths, endpoint metadata, and any temporary files created for launch.
type LaunchPlan struct {
	RepoID      string     `json:"repo_id"`
	Runner      RunnerKind `json:"runner"`
	BinaryPath  string     `json:"binary_path"`
	Args        []string   `json:"args"`
	WorkDir     string     `json:"work_dir"`
	BindHost    string     `json:"bind_host"`
	Port        int        `json:"port"`
	EndpointURL string     `json:"endpoint_url,omitempty"`
	ModelPath   string     `json:"model_path"`
	MMProjPath  string     `json:"mmproj_path,omitempty"`
	OllamaModel string     `json:"ollama_model,omitempty"`
	TempFiles   []string   `json:"-"`
}

// Cleanup removes any temporary files created while building the LaunchPlan (e.g. Ollama Modelfile).
func (p *LaunchPlan) Cleanup() {
	if p == nil {
		return
	}
	for _, f := range p.TempFiles {
		if f != "" {
			_ = os.Remove(f)
		}
	}
	p.TempFiles = nil
}

// BuildCommand enforces SecurityCheck, verifies every required file on disk via parallel
// sha256-simd, validates loopback binding and port allocation, detects or selects a runner,
// auto-wires --mmproj for VLMs, and constructs a direct exec.Cmd with zero shell interpolation.
func BuildCommand(ctx context.Context, opts LaunchOptions) (*LaunchPlan, *exec.Cmd, error) {
	if err := SecurityCheckForSelection(opts.Manifest, opts.SelectedPaths, opts.Runner, opts.AllowUnsafeCode); err != nil {
		return nil, nil, err
	}
	if len(opts.Manifest.Files) == 0 {
		return nil, nil, fmt.Errorf("%w: manifest contains no files", ErrVerificationFailed)
	}
	bindHost, err := ValidateBindHost(opts.BindHost)
	if err != nil {
		return nil, nil, err
	}
	if opts.Port < 0 || opts.Port > 65535 {
		return nil, nil, fmt.Errorf("localrun: invalid port %d", opts.Port)
	}
	realRoot, err := canonicalizeDir(opts.LocalDir)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrVerificationFailed, err)
	}

	// Validate any explicit SelectedPaths against manifest entries early.
	if len(opts.SelectedPaths) > 0 {
		if _, err := resolveRequiredEntries(opts.Manifest, opts.SelectedPaths); err != nil {
			return nil, nil, fmt.Errorf("%w: %v", ErrVerificationFailed, err)
		}
	}

	// Determine candidate paths and resolve runnerKind BEFORE on-disk verification so
	// whole-directory runners (vllm, mlx_lm) enforce full-repo verification and rogue-file rejection.
	candidateRelPaths := opts.SelectedPaths
	if len(candidateRelPaths) == 0 {
		candidateRelPaths = make([]string, 0, len(opts.Manifest.Files))
		for _, f := range opts.Manifest.Files {
			candidateRelPaths = append(candidateRelPaths, f.Path)
		}
	}
	_, _, candidateHasGGUF := pickLaunchGGUFAndMMProj(opts.Manifest, candidateRelPaths)
	runnerKind, binPath, err := resolveRunnerAndBinary(opts.Manifest, opts.Runner, opts.BinaryPath, candidateHasGGUF)
	if err != nil {
		return nil, nil, err
	}

	var verifyPaths []string
	wholeDirMode := isWholeDirRunner(runnerKind) ||
		(runnerKind == RunnerStrata && (!candidateHasGGUF || !isStrictlyGGUFSelection(opts.Manifest, candidateRelPaths)))
	if wholeDirMode {
		if err := SecurityCheck(opts.Manifest, opts.AllowUnsafeCode); err != nil {
			return nil, nil, err
		}
		if err := requireFullManifestSelection(opts.Manifest, opts.SelectedPaths, runnerKind); err != nil {
			return nil, nil, err
		}
		if err := verifyWholeDirCleanAndSafe(realRoot, opts.Manifest, opts.AllowUnsafeCode); err != nil {
			return nil, nil, err
		}
		verifyPaths = nil // Verify EVERY entry in opts.Manifest.Files.
	} else {
		verifyPaths, err = resolveLaunchVerifyPaths(opts.Manifest, realRoot, opts.SelectedPaths, opts.NoMMProj)
		if err != nil {
			return nil, nil, err
		}
		if err := SecurityCheckForSelection(opts.Manifest, verifyPaths, runnerKind, opts.AllowUnsafeCode); err != nil {
			return nil, nil, err
		}
	}

	if err := VerifyRepoFilesOnDisk(ctx, opts.Manifest, realRoot, verifyPaths); err != nil {
		return nil, nil, err
	}

	// Resolve verified model & optional mmproj paths strictly inside realRoot.
	verifiedRelPaths := verifyPaths
	if len(verifiedRelPaths) == 0 {
		verifiedRelPaths = make([]string, 0, len(opts.Manifest.Files))
		for _, f := range opts.Manifest.Files {
			verifiedRelPaths = append(verifiedRelPaths, f.Path)
		}
	}

	ggufRel, mmprojRel, hasGGUF := pickLaunchGGUFAndMMProj(opts.Manifest, verifiedRelPaths)
	if opts.NoMMProj {
		mmprojRel = ""
	}
	// If launching a split GGUF (even when SelectedPaths was omitted), verify the manifest
	// defines the complete 1..total shard set (and all shards were just verified above).
	if hasGGUF && ggufRel != "" && !isWholeDirRunner(runnerKind) {
		if _, err := expandSplitGGUFShards(opts.Manifest, ggufRel); err != nil {
			return nil, nil, err
		}
	}

	port := opts.Port
	if port == 0 && runnerNeedsPort(runnerKind) {
		port, err = AllocateLoopbackPort(bindHost)
		if err != nil {
			return nil, nil, err
		}
	}

	plan := &LaunchPlan{
		RepoID:     opts.Manifest.RepoID,
		Runner:     runnerKind,
		BinaryPath: binPath,
		WorkDir:    realRoot,
		BindHost:   bindHost,
		Port:       port,
	}

	var args []string
	var extraEnv []string
	switch runnerKind {
	case RunnerLlamaServer, RunnerLlamaCLI:
		if !hasGGUF || ggufRel == "" {
			return nil, nil, fmt.Errorf("localrun: runner %q requires a verified .gguf model file", runnerKind)
		}
		modelAbs, _, _, err := resolveVerifiedPathInRoot(realRoot, ggufRel)
		if err != nil {
			return nil, nil, err
		}
		if err := validateNoControlChars(modelAbs); err != nil {
			return nil, nil, err
		}
		plan.ModelPath = modelAbs
		args = append(args, "--model", modelAbs)

		if mmprojRel != "" {
			mmAbs, _, _, err := resolveVerifiedPathInRoot(realRoot, mmprojRel)
			if err != nil {
				return nil, nil, err
			}
			if err := validateNoControlChars(mmAbs); err != nil {
				return nil, nil, err
			}
			plan.MMProjPath = mmAbs
			args = append(args, "--mmproj", mmAbs)
		}
		if runnerKind == RunnerLlamaServer {
			args = append(args, "--host", bindHost, "--port", strconv.Itoa(port))
			plan.EndpointURL = "http://" + net.JoinHostPort(bindHost, strconv.Itoa(port))
		}
		if opts.ContextSize > 0 {
			args = append(args, "--ctx-size", strconv.Itoa(opts.ContextSize))
		}
		if opts.GPULayers != 0 {
			args = append(args, "--n-gpu-layers", strconv.Itoa(opts.GPULayers))
		}
		if opts.Threads > 0 {
			args = append(args, "--threads", strconv.Itoa(opts.Threads))
		}

	case RunnerStrata:
		if bindHost != "127.0.0.1" {
			return nil, nil, fmt.Errorf("%w: strata runner requires 127.0.0.1 loopback bind host (got %q)", ErrInvalidBindHost, bindHost)
		}
		var targetPath string
		if hasGGUF && ggufRel != "" && !wholeDirMode {
			modelAbs, _, _, err := resolveVerifiedPathInRoot(realRoot, ggufRel)
			if err != nil {
				return nil, nil, err
			}
			targetPath = modelAbs
		} else {
			targetPath = realRoot
		}
		if err := validateNoControlChars(targetPath); err != nil {
			return nil, nil, err
		}
		plan.ModelPath = targetPath
		args = append(args, "launch", "--model-path", targetPath, "--access", "local", "--port", strconv.Itoa(port), "--yes", "--no-tui")
		if fam := strings.TrimSpace(opts.StrataFamily); fam != "" {
			if !isValidOllamaModelName(fam) {
				return nil, nil, fmt.Errorf("localrun: invalid strata --family value %q", fam)
			}
			args = append(args, "--family", fam)
		}
		if mdl := strings.TrimSpace(opts.StrataModel); mdl != "" {
			if !isValidOllamaModelName(mdl) {
				return nil, nil, fmt.Errorf("localrun: invalid strata --model value %q", mdl)
			}
			args = append(args, "--model", mdl)
		}
		if opts.ContextSize > 0 {
			args = append(args, "--context", strconv.Itoa(opts.ContextSize))
		}
		if opts.NoMMProj {
			args = append(args, "--vision", "off")
		}
		plan.EndpointURL = "http://" + net.JoinHostPort(bindHost, strconv.Itoa(port))

	case RunnerKoboldCPP:
		if !hasGGUF || ggufRel == "" {
			return nil, nil, fmt.Errorf("localrun: runner %q requires a verified .gguf model file", runnerKind)
		}
		modelAbs, _, _, err := resolveVerifiedPathInRoot(realRoot, ggufRel)
		if err != nil {
			return nil, nil, err
		}
		if err := validateNoControlChars(modelAbs); err != nil {
			return nil, nil, err
		}
		plan.ModelPath = modelAbs
		args = append(args, "--model", modelAbs)
		if mmprojRel != "" {
			mmAbs, _, _, err := resolveVerifiedPathInRoot(realRoot, mmprojRel)
			if err != nil {
				return nil, nil, err
			}
			if err := validateNoControlChars(mmAbs); err != nil {
				return nil, nil, err
			}
			plan.MMProjPath = mmAbs
			args = append(args, "--mmproj", mmAbs)
		}
		args = append(args, "--host", bindHost, "--port", strconv.Itoa(port))
		if opts.ContextSize > 0 {
			args = append(args, "--contextsize", strconv.Itoa(opts.ContextSize))
		}
		if opts.GPULayers != 0 {
			args = append(args, "--gpulayers", strconv.Itoa(opts.GPULayers))
		}
		if opts.Threads > 0 {
			args = append(args, "--threads", strconv.Itoa(opts.Threads))
		}
		plan.EndpointURL = "http://" + net.JoinHostPort(bindHost, strconv.Itoa(port))

	case RunnerMLXLM:
		if err := validateNoControlChars(realRoot); err != nil {
			return nil, nil, err
		}
		plan.ModelPath = realRoot
		args = append(args, "--model", realRoot, "--host", bindHost, "--port", strconv.Itoa(port))
		plan.EndpointURL = "http://" + net.JoinHostPort(bindHost, strconv.Itoa(port))

	case RunnerVLLM:
		if err := validateNoControlChars(realRoot); err != nil {
			return nil, nil, err
		}
		plan.ModelPath = realRoot
		args = append(args, "serve", realRoot, "--host", bindHost, "--port", strconv.Itoa(port))
		if opts.ContextSize > 0 {
			args = append(args, "--max-model-len", strconv.Itoa(opts.ContextSize))
		}
		plan.EndpointURL = "http://" + net.JoinHostPort(bindHost, strconv.Itoa(port))

	case RunnerSGLang:
		if err := validateNoControlChars(realRoot); err != nil {
			return nil, nil, err
		}
		plan.ModelPath = realRoot
		args = append(args, "serve", "--model-path", realRoot, "--host", bindHost, "--port", strconv.Itoa(port))
		if opts.ContextSize > 0 {
			args = append(args, "--context-length", strconv.Itoa(opts.ContextSize))
		}
		plan.EndpointURL = "http://" + net.JoinHostPort(bindHost, strconv.Itoa(port))

	case RunnerOllama:
		if !hasGGUF || ggufRel == "" {
			return nil, nil, fmt.Errorf("localrun: runner %q requires a verified .gguf model file", runnerKind)
		}
		modelAbs, _, _, err := resolveVerifiedPathInRoot(realRoot, ggufRel)
		if err != nil {
			return nil, nil, err
		}
		if err := validateOllamaGGUFPath(modelAbs); err != nil {
			return nil, nil, err
		}
		modelName := strings.TrimSpace(opts.OllamaModelName)
		if modelName == "" {
			modelName = deriveOllamaModelName(opts.Manifest.RepoID, filepath.Base(modelAbs))
		}
		if !isValidOllamaModelName(modelName) {
			return nil, nil, fmt.Errorf("localrun: invalid ollama model name %q", modelName)
		}
		modelfilePath, err := writeTempVerifiedModelfile(modelAbs)
		if err != nil {
			return nil, nil, err
		}
		ollamaPort := port
		if ollamaPort == 0 {
			ollamaPort = 11434
		}
		ollamaHost := net.JoinHostPort(bindHost, strconv.Itoa(ollamaPort))
		plan.Port = ollamaPort
		plan.ModelPath = modelAbs
		plan.OllamaModel = modelName
		plan.TempFiles = append(plan.TempFiles, modelfilePath)
		args = append(args, "create", modelName, "-f", modelfilePath)
		plan.EndpointURL = "http://" + ollamaHost
		extraEnv = setEnvVar(os.Environ(), "OLLAMA_HOST", ollamaHost)

	default:
		return nil, nil, fmt.Errorf("localrun: unsupported runner %q", runnerKind)
	}

	plan.Args = append([]string(nil), args...)
	cmd := exec.CommandContext(ctx, binPath, args...)
	cmd.Dir = realRoot
	if opts.Stdin != nil {
		cmd.Stdin = opts.Stdin
	}
	if opts.Interactive {
		if opts.Stdout != nil {
			cmd.Stdout = opts.Stdout
		}
		if opts.Stderr != nil {
			cmd.Stderr = opts.Stderr
		}
	}
	if len(extraEnv) > 0 {
		cmd.Env = extraEnv
	}
	return plan, cmd, nil
}

// ProcessState represents the lifecycle state of a managed inference process.
type ProcessState string

const (
	StateStarting ProcessState = "starting"
	StateRunning  ProcessState = "running"
	StateStopped  ProcessState = "stopped"
	StateFailed   ProcessState = "failed"
)

// ProcessStatus is a concurrency-safe snapshot of a managed inference process.
type ProcessStatus struct {
	ID          string       `json:"id"`
	RepoID      string       `json:"repo_id"`
	Runner      RunnerKind   `json:"runner"`
	State       ProcessState `json:"state"`
	PID         int          `json:"pid"`
	BindHost    string       `json:"bind_host"`
	Port        int          `json:"port"`
	EndpointURL string       `json:"endpoint_url,omitempty"`
	ModelPath   string       `json:"model_path,omitempty"`
	MMProjPath  string       `json:"mmproj_path,omitempty"`
	StartedAt   time.Time    `json:"started_at"`
	StoppedAt   *time.Time   `json:"stopped_at,omitempty"`
	ExitCode    int          `json:"exit_code"`
	Error       string       `json:"error,omitempty"`
	Logs        []string     `json:"logs,omitempty"`
}

// RunningProcess manages one launched inference child process with bounded log capture
// and guaranteed child termination on Stop() or parent context cancellation.
type RunningProcess struct {
	id   string
	plan *LaunchPlan
	cmd  *exec.Cmd

	cancel   context.CancelFunc
	waitDone chan struct{}
	stopOnce sync.Once

	mu                sync.RWMutex
	ctrl              *processController
	inOwnProcessGroup bool
	started           bool
	state             ProcessState
	pid               int
	startedAt         time.Time
	stoppedAt         *time.Time
	exitCode          int
	exitErr           error
	stopReq           bool
	exited            bool
	logs              *logRing
}

// Start verifies the repository, builds the command, spawns the inference process in its own
// process group (unless Interactive is true for foreground TTY runners like llama-cli), streams
// stdout/stderr into a 200-line ring buffer (or directly to opts.Stdout/opts.Stderr when
// Interactive), and guarantees cleanup on Stop() or parent context cancellation.
func Start(ctx context.Context, opts LaunchOptions) (*RunningProcess, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, runCancel := context.WithCancel(ctx)
	plan, cmd, err := BuildCommand(runCtx, opts)
	if err != nil {
		runCancel()
		return nil, err
	}
	proc, err := startBuiltProcess(runCtx, runCancel, plan, cmd, opts.MaxLogLines, opts.Interactive, opts.Stdout, opts.Stderr)
	if err != nil {
		plan.Cleanup()
		runCancel()
		return nil, err
	}
	return proc, nil
}

func startBuiltProcess(
	runCtx context.Context,
	runCancel context.CancelFunc,
	plan *LaunchPlan,
	cmd *exec.Cmd,
	maxLogLines int,
	interactive bool,
	stdout io.Writer,
	stderr io.Writer,
) (*RunningProcess, error) {
	if maxLogLines <= 0 {
		maxLogLines = DefaultMaxLogLines
	}

	var outR, outW, errR, errW *os.File
	var err error
	if interactive && stdout != nil {
		cmd.Stdout = stdout
	} else {
		outR, outW, err = os.Pipe()
		if err != nil {
			return nil, fmt.Errorf("localrun: stdout pipe: %w", err)
		}
		cmd.Stdout = outW
	}
	if interactive && stderr != nil {
		cmd.Stderr = stderr
	} else {
		errR, errW, err = os.Pipe()
		if err != nil {
			if outR != nil {
				_ = outR.Close()
			}
			if outW != nil {
				_ = outW.Close()
			}
			return nil, fmt.Errorf("localrun: stderr pipe: %w", err)
		}
		cmd.Stderr = errW
	}

	planSnap := *plan
	planSnap.Args = append([]string(nil), plan.Args...)
	planSnap.TempFiles = nil

	p := &RunningProcess{
		plan:              &planSnap,
		cmd:               cmd,
		cancel:            runCancel,
		waitDone:          make(chan struct{}),
		inOwnProcessGroup: !interactive,
		state:             StateStarting,
		logs:              newLogRing(maxLogLines),
	}

	if !interactive {
		configureProcessGroup(cmd)
	}
	cmd.Cancel = func() error {
		p.mu.Lock()
		if p.started && !p.exited {
			p.stopReq = true
			terminateProcessTree(p.cmd, p.ctrl, p.inOwnProcessGroup, false)
		}
		p.mu.Unlock()
		return nil
	}
	cmd.WaitDelay = stopGraceTimeout

	startedAt := time.Now().UTC()
	p.mu.Lock()
	startErr := cmd.Start()
	if startErr == nil {
		pid := 0
		if cmd.Process != nil {
			pid = cmd.Process.Pid
		}
		p.pid = pid
		p.ctrl = attachProcessController(cmd)
		p.startedAt = startedAt
		p.id = fmt.Sprintf("%s-%d-%d", plan.Runner, pid, startedAt.UnixNano())
		p.state = StateRunning
		p.started = true
	}
	p.mu.Unlock()

	// Parent closes write ends immediately so EOF arrives as soon as child processes close them.
	if outW != nil {
		_ = outW.Close()
	}
	if errW != nil {
		_ = errW.Close()
	}
	if startErr != nil {
		if outR != nil {
			_ = outR.Close()
		}
		if errR != nil {
			_ = errR.Close()
		}
		return nil, fmt.Errorf("localrun: start %s: %w", plan.BinaryPath, startErr)
	}

	var pipeWG sync.WaitGroup
	if outR != nil {
		pipeWG.Add(1)
		go func() {
			defer pipeWG.Done()
			p.readPipe(outR)
		}()
	}
	if errR != nil {
		pipeWG.Add(1)
		go func() {
			defer pipeWG.Done()
			p.readPipe(errR)
		}()
	}
	pipeDone := make(chan struct{})
	go func() {
		pipeWG.Wait()
		close(pipeDone)
	}()

	// Watch runCtx so parent context cancellation marks stopReq and escalates to SIGKILL
	// if the child ignores SIGTERM past stopGraceTimeout.
	ctxWatchDone := make(chan struct{})
	go func() {
		select {
		case <-runCtx.Done():
			p.mu.Lock()
			alreadyExited := p.exited
			if !alreadyExited {
				p.stopReq = true
				terminateProcessTree(p.cmd, p.ctrl, p.inOwnProcessGroup, false)
			}
			p.mu.Unlock()
			if alreadyExited {
				return
			}
			select {
			case <-p.waitDone:
			case <-time.After(stopGraceTimeout):
				p.mu.Lock()
				if !p.exited {
					terminateProcessTree(p.cmd, p.ctrl, p.inOwnProcessGroup, true)
				}
				p.mu.Unlock()
			}
		case <-ctxWatchDone:
		}
	}()

	go func() {
		// LIFO order: close ctxWatchDone -> close controller -> cleanup temp files -> close waitDone -> cancel runCtx.
		defer runCancel()
		defer close(p.waitDone)
		defer plan.Cleanup()
		defer func() {
			p.mu.Lock()
			ctrl := p.ctrl
			p.ctrl = nil
			p.mu.Unlock()
			ctrl.close()
		}()
		defer close(ctxWatchDone)

		// On Linux/Darwin, wait until the direct child exits WITHOUT reaping it first, then
		// unconditionally sweep any lingering grandchildren in the process group (when running
		// in our own Setpgid process group) while the leader PID is still pinned, and set
		// p.exited = true under p.mu before cmd.Wait() releases the PID back to the OS.
		waitedNoReap := waitUntilExitNoReap(p.pid)
		if waitedNoReap {
			p.mu.Lock()
			if p.inOwnProcessGroup {
				terminateProcessTree(p.cmd, p.ctrl, true, true)
			}
			p.exited = true
			p.mu.Unlock()
		}

		waitErr := cmd.Wait()
		now := time.Now().UTC()

		// Immediately mark p.exited = true when !waitedNoReap and unconditionally close/sweep
		// any process controller (e.g. Windows Job Object) BEFORE waiting on pipeDone so
		// crashed/exiting children never leave orphaned grandchildren or race with Stop().
		p.mu.Lock()
		ctrl := p.ctrl
		p.ctrl = nil
		if !waitedNoReap {
			if ctrl != nil {
				terminateProcessTree(p.cmd, ctrl, p.inOwnProcessGroup, true)
			}
			p.exited = true
		}
		p.mu.Unlock()
		ctrl.close()

		// Drain buffered stdout/stderr briefly without letting stuck grandchild pipe writers
		// deadlock Stop() or Wait().
		select {
		case <-pipeDone:
		case <-time.After(250 * time.Millisecond):
			if outR != nil {
				_ = outR.Close()
			}
			if errR != nil {
				_ = errR.Close()
			}
			<-pipeDone
		}
		if outR != nil {
			_ = outR.Close()
		}
		if errR != nil {
			_ = errR.Close()
		}

		p.mu.Lock()
		p.exited = true
		p.stoppedAt = &now
		if waitErr == nil {
			p.exitCode = 0
			p.state = StateStopped
		} else {
			p.exitErr = waitErr
			var ee *exec.ExitError
			if errors.As(waitErr, &ee) {
				p.exitCode = ee.ExitCode()
			} else {
				p.exitCode = -1
			}
			if p.stopReq {
				p.state = StateStopped
			} else {
				p.state = StateFailed
			}
		}
		p.mu.Unlock()
	}()

	return p, nil
}

func (p *RunningProcess) readPipe(r io.Reader) {
	sc := bufio.NewScanner(r)
	buf := make([]byte, 0, 16*1024)
	sc.Buffer(buf, 64*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if len(line) > maxLogLineBytes {
			line = line[:maxLogLineBytes]
		}
		p.logs.Append(line)
	}
}

// ID returns the unique process identifier for this RunningProcess.
func (p *RunningProcess) ID() string { return p.id }

// Plan returns a copy of the LaunchPlan used to start this process.
func (p *RunningProcess) Plan() LaunchPlan {
	cp := *p.plan
	cp.Args = append([]string(nil), p.plan.Args...)
	cp.TempFiles = nil
	return cp
}

// Stop terminates the child process (and its process group), waits for reaping, and cleans up
// any temporary launch files. Safe to call multiple times concurrently.
func (p *RunningProcess) Stop() error {
	p.stopOnce.Do(func() {
		p.mu.Lock()
		if !p.exited {
			p.stopReq = true
			terminateProcessTree(p.cmd, p.ctrl, p.inOwnProcessGroup, false)
		}
		p.mu.Unlock()

		p.cancel()

		select {
		case <-p.waitDone:
		case <-time.After(stopGraceTimeout):
			p.mu.Lock()
			if !p.exited {
				terminateProcessTree(p.cmd, p.ctrl, p.inOwnProcessGroup, true)
			}
			p.mu.Unlock()
			<-p.waitDone
		}
	})
	<-p.waitDone
	return nil
}

// Wait blocks until the child process exits and returns its exit error (nil on exit 0).
func (p *RunningProcess) Wait() error {
	<-p.waitDone
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.exitErr
}

// Logs returns a snapshot copy of the ring-buffered last N log lines (default 200).
func (p *RunningProcess) Logs() []string {
	return p.logs.Lines()
}

// LogsSince returns any ring-buffered log lines appended after sequence number seq,
// together with the latest monotonic sequence number. Pass 0 on the first call and the
// returned nextSeq on subsequent polls so streaming continues smoothly past 200 lines.
func (p *RunningProcess) LogsSince(seq uint64) ([]string, uint64) {
	return p.logs.LinesSince(seq)
}

// Status returns a deep-copied snapshot of process state, PID, endpoint, and recent logs.
func (p *RunningProcess) Status() ProcessStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	st := ProcessStatus{
		ID:          p.id,
		RepoID:      p.plan.RepoID,
		Runner:      p.plan.Runner,
		State:       p.state,
		PID:         p.pid,
		BindHost:    p.plan.BindHost,
		Port:        p.plan.Port,
		EndpointURL: p.plan.EndpointURL,
		ModelPath:   p.plan.ModelPath,
		MMProjPath:  p.plan.MMProjPath,
		StartedAt:   p.startedAt,
		ExitCode:    p.exitCode,
		Logs:        p.logs.Lines(),
	}
	if p.stoppedAt != nil {
		ts := *p.stoppedAt
		st.StoppedAt = &ts
	}
	if p.exitErr != nil && !p.stopReq {
		st.Error = p.exitErr.Error()
	}
	return st
}

// Manager tracks active RunningProcess instances by ID for local UI and CLI orchestration.
type Manager struct {
	mu    sync.RWMutex
	procs map[string]*RunningProcess
}

// NewManager creates an empty local inference process Manager.
func NewManager() *Manager {
	return &Manager{procs: make(map[string]*RunningProcess)}
}

// Start launches and registers a verified local inference process.
func (m *Manager) Start(ctx context.Context, opts LaunchOptions) (*RunningProcess, error) {
	p, err := Start(ctx, opts)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.procs[p.ID()] = p
	m.mu.Unlock()
	return p, nil
}

// Get returns a managed process by ID.
func (m *Manager) Get(id string) (*RunningProcess, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.procs[id]
	return p, ok
}

// Stop terminates and removes a managed process by ID.
func (m *Manager) Stop(id string) error {
	m.mu.Lock()
	p, ok := m.procs[id]
	if ok {
		delete(m.procs, id)
	}
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("localrun: process %q not found", id)
	}
	return p.Stop()
}

// StopAll terminates every managed process cleanly.
func (m *Manager) StopAll() {
	m.mu.Lock()
	list := make([]*RunningProcess, 0, len(m.procs))
	for id, p := range m.procs {
		list = append(list, p)
		delete(m.procs, id)
	}
	m.mu.Unlock()
	for _, p := range list {
		_ = p.Stop()
	}
}

// Status returns a sorted list of ProcessStatus snapshots across all managed processes.
func (m *Manager) Status() []ProcessStatus {
	m.mu.RLock()
	list := make([]*RunningProcess, 0, len(m.procs))
	for _, p := range m.procs {
		list = append(list, p)
	}
	m.mu.RUnlock()

	out := make([]ProcessStatus, 0, len(list))
	for _, p := range list {
		out = append(out, p.Status())
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.Before(out[j].StartedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

type logRing struct {
	mu      sync.Mutex
	buf     []string
	cap     int
	head    int
	count   int
	nextSeq uint64
}

func newLogRing(capacity int) *logRing {
	if capacity <= 0 {
		capacity = DefaultMaxLogLines
	}
	return &logRing{
		buf: make([]string, capacity),
		cap: capacity,
	}
}

func (r *logRing) Append(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	idx := (r.head + r.count) % r.cap
	if r.count < r.cap {
		r.buf[idx] = line
		r.count++
	} else {
		r.buf[r.head] = line
		r.head = (r.head + 1) % r.cap
	}
	r.nextSeq++
}

func (r *logRing) Lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.count == 0 {
		return nil
	}
	out := make([]string, r.count)
	for i := 0; i < r.count; i++ {
		out[i] = r.buf[(r.head+i)%r.cap]
	}
	return out
}

func (r *logRing) LinesSince(seq uint64) ([]string, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.count == 0 || seq >= r.nextSeq {
		return nil, r.nextSeq
	}
	oldestExcluded := r.nextSeq - uint64(r.count)
	startOffset := 0
	if seq > oldestExcluded {
		startOffset = int(seq - oldestExcluded)
	}
	if startOffset >= r.count {
		return nil, r.nextSeq
	}
	out := make([]string, r.count-startOffset)
	for i := startOffset; i < r.count; i++ {
		out[i-startOffset] = r.buf[(r.head+i)%r.cap]
	}
	return out, r.nextSeq
}

func canonicalizeDir(dir string) (string, error) {
	abs, err := filepath.Abs(strings.TrimSpace(dir))
	if err != nil {
		return "", fmt.Errorf("resolve directory %q: %w", dir, err)
	}
	realPath, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("canonicalize directory %q: %w", dir, err)
	}
	fi, err := os.Stat(realPath)
	if err != nil {
		return "", fmt.Errorf("stat directory %q: %w", dir, err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%q is not a directory", dir)
	}
	return realPath, nil
}

func cleanSafeRelPath(p string) (string, error) {
	if p == "" {
		return "", errors.New("empty relative path")
	}
	if strings.TrimSpace(p) != p {
		return "", errors.New("leading or trailing whitespace not allowed in path")
	}
	for _, r := range p {
		if r <= 0x1f || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == '\u2028' || r == '\u2029' {
			return "", errors.New("disallowed control character in path")
		}
	}
	if strings.Contains(p, "\\") {
		return "", errors.New("disallowed character in path")
	}
	if strings.HasPrefix(p, "/") || (len(p) >= 2 && p[1] == ':') || strings.ContainsRune(p, ':') {
		return "", errors.New("absolute or drive-qualified path not allowed")
	}
	segs := strings.Split(p, "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.New("path traversal or empty segment not allowed")
		}
		if strings.TrimSpace(seg) != seg {
			return "", errors.New("leading or trailing whitespace in path segment not allowed")
		}
		if strings.HasSuffix(seg, ".") {
			return "", errors.New("trailing dot in path segment not allowed")
		}
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", errors.New("path traversal not allowed")
	}
	return cleaned, nil
}

func resolveRequiredEntries(m *manifest.Manifest, selectedPaths []string) ([]manifest.FileEntry, error) {
	if len(selectedPaths) == 0 {
		out := make([]manifest.FileEntry, len(m.Files))
		copy(out, m.Files)
		return out, nil
	}
	byNorm := make(map[string]manifest.FileEntry, len(m.Files))
	for _, f := range m.Files {
		norm, err := cleanSafeRelPath(f.Path)
		if err != nil {
			return nil, fmt.Errorf("manifest contains unsafe path %q: %w", f.Path, err)
		}
		byNorm[norm] = f
	}
	var out []manifest.FileEntry
	seen := make(map[string]bool, len(selectedPaths))
	for _, sel := range selectedPaths {
		norm, err := cleanSafeRelPath(sel)
		if err != nil {
			return nil, fmt.Errorf("selected path %q is invalid: %w", sel, err)
		}
		entry, ok := byNorm[norm]
		if !ok {
			return nil, fmt.Errorf("selected path %q is not present in manifest", sel)
		}
		if seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, entry)
	}
	return out, nil
}

// hfCacheSiblingBlobsDir returns the canonical <repoRoot>/blobs directory when realRoot
// is a Hugging Face Hub cache snapshot directory (<repoRoot>/snapshots/<rev>).
func hfCacheSiblingBlobsDir(realRoot string) (string, bool) {
	snapshotsDir := filepath.Dir(realRoot)
	if filepath.Base(snapshotsDir) != "snapshots" {
		return "", false
	}
	repoRoot := filepath.Dir(snapshotsDir)
	if repoRoot == "" || repoRoot == snapshotsDir {
		return "", false
	}
	blobsDir := filepath.Join(repoRoot, "blobs")
	lfi, err := os.Lstat(blobsDir)
	if err != nil {
		return "", false
	}
	// Never permit a symlinked blobs directory escaping repoRoot.
	if lfi.Mode()&os.ModeSymlink != 0 {
		realBlobs, err := filepath.EvalSymlinks(blobsDir)
		if err != nil || !isWithinDir(repoRoot, filepath.Clean(realBlobs)) {
			return "", false
		}
		blobsDir = filepath.Clean(realBlobs)
	}
	fi, err := os.Stat(blobsDir)
	if err != nil || !fi.IsDir() {
		return "", false
	}
	return filepath.Clean(blobsDir), true
}

func resolveVerifiedPathInRoot(realRoot, normRel string) (launchPath string, resolvedPath string, fi os.FileInfo, err error) {
	joined := filepath.Join(realRoot, filepath.FromSlash(normRel))
	if _, err := os.Lstat(joined); err != nil {
		return "", "", nil, err
	}
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", "", nil, err
	}
	resolved = filepath.Clean(resolved)
	inRoot := isWithinDir(realRoot, resolved)
	inBlobs := false
	if !inRoot {
		if blobsDir, ok := hfCacheSiblingBlobsDir(realRoot); ok && isWithinDir(blobsDir, resolved) {
			inBlobs = true
		}
	}
	if !inRoot && !inBlobs {
		return "", "", nil, fmt.Errorf("symlink escapes local model directory %q", realRoot)
	}
	fi, err = os.Stat(resolved)
	if err != nil {
		return "", "", nil, err
	}
	if !fi.Mode().IsRegular() {
		return "", "", nil, fmt.Errorf("expected regular file, got mode %s", fi.Mode())
	}
	// For HF cache snapshot symlinks pointing into ../.. /blobs/<sha>, return joined so
	// runners see the canonical filename (e.g. model-00001-of-00002.gguf) while hashing
	// still opens and verifies resolvedPath via O_NOFOLLOW.
	if inBlobs {
		return joined, resolved, fi, nil
	}
	return resolved, resolved, fi, nil
}

func isWithinDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	prefix := ".." + string(filepath.Separator)
	return !strings.HasPrefix(rel, prefix)
}

func hashRegularFileCtx(ctx context.Context, resolvedPath string, buf []byte) (string, int64, error) {
	f, err := openRegularFileNoFollow(resolvedPath)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	h := sha256simd.New()
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return "", total, err
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
			total += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", total, rerr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), total, nil
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isWholeDirRunner(kind RunnerKind) bool {
	return kind == RunnerVLLM || kind == RunnerMLXLM || kind == RunnerSGLang
}

func requireFullManifestSelection(m *manifest.Manifest, selectedPaths []string, runnerKind RunnerKind) error {
	if len(selectedPaths) == 0 {
		return nil
	}
	manifestSet := make(map[string]bool, len(m.Files))
	for _, f := range m.Files {
		norm, err := cleanSafeRelPath(f.Path)
		if err != nil {
			return fmt.Errorf("%w: invalid manifest path %q: %v", ErrVerificationFailed, f.Path, err)
		}
		manifestSet[norm] = true
	}
	selSet := make(map[string]bool, len(selectedPaths))
	for _, s := range selectedPaths {
		norm, err := cleanSafeRelPath(s)
		if err != nil {
			return fmt.Errorf("%w: invalid selected path %q: %v", ErrVerificationFailed, s, err)
		}
		if !manifestSet[norm] {
			return fmt.Errorf("%w: selected path %q is not present in manifest", ErrVerificationFailed, s)
		}
		selSet[norm] = true
	}
	if len(selSet) != len(manifestSet) {
		return fmt.Errorf("%w: whole-directory runner %q requires verifying all %d manifest files (partial selection of %d file(s) rejected)",
			ErrVerificationFailed, runnerKind, len(manifestSet), len(selSet))
	}
	return nil
}

func isBenignWholeDirMetadata(rel string) bool {
	if strings.Contains(rel, "/") {
		return false
	}
	lower := strings.ToLower(rel)
	return lower == ".openface-verified" ||
		strings.HasSuffix(lower, ".manifest.json") ||
		strings.HasSuffix(lower, ".manifest.v1.json")
}

func isUnsafeArtifactPath(p string) bool {
	sec := manifest.AuditSecurity([]manifest.FileEntry{{Path: p}})
	return sec.HasPickleFiles || sec.HasPythonCode
}

func verifyWholeDirCleanAndSafe(realRoot string, m *manifest.Manifest, allowUnsafeCode bool) error {
	manifestSet := make(map[string]bool, len(m.Files))
	for _, f := range m.Files {
		norm, err := cleanSafeRelPath(f.Path)
		if err != nil {
			return fmt.Errorf("%w: invalid manifest path %q: %v", ErrVerificationFailed, f.Path, err)
		}
		manifestSet[norm] = true
	}

	return filepath.WalkDir(realRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("%w: walk %s: %v", ErrVerificationFailed, realRoot, walkErr)
		}
		if p == realRoot {
			return nil
		}
		relOS, err := filepath.Rel(realRoot, p)
		if err != nil {
			return fmt.Errorf("%w: rel %q: %v", ErrVerificationFailed, p, err)
		}
		rel := filepath.ToSlash(relOS)
		// WalkDir does NOT follow symlinks: a symlink has d.IsDir() == false, so symlinks to
		// directories are caught here as unexpected non-directory entries.
		if d.IsDir() {
			return nil
		}
		if isBenignWholeDirMetadata(rel) && d.Type().IsRegular() {
			return nil
		}

		unsafeOnDisk := isUnsafeArtifactPath(rel)
		if !unsafeOnDisk && d.Type()&os.ModeSymlink != 0 {
			if resolved, rErr := filepath.EvalSymlinks(p); rErr == nil && isUnsafeArtifactPath(resolved) {
				unsafeOnDisk = true
			}
		}

		if !manifestSet[rel] {
			if !allowUnsafeCode && unsafeOnDisk {
				return fmt.Errorf("%w: %w: unexpected unsafe file %q in %s", ErrVerificationFailed, ErrUnsafeModel, rel, realRoot)
			}
			return fmt.Errorf("%w: unexpected unmanifested file or symlink %q in %s", ErrVerificationFailed, rel, realRoot)
		}

		if !allowUnsafeCode && unsafeOnDisk {
			return fmt.Errorf("%w: unsafe on-disk artifact %q in %s (inspect and re-run with --allow-unsafe-code)", ErrUnsafeModel, rel, realRoot)
		}
		return nil
	})
}

// expandSplitGGUFShards checks whether relPath is a split GGUF shard matching splitGGUFRe.
// If so, it returns ALL sibling shards 1..total from m.Files in ascending shard order, failing
// closed with ErrVerificationFailed if any shard 1..total is missing or duplicated in m.Files.
func expandSplitGGUFShards(m *manifest.Manifest, relPath string) ([]string, error) {
	norm, err := cleanSafeRelPath(relPath)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid path %q: %v", ErrVerificationFailed, relPath, err)
	}
	sm := splitGGUFRe.FindStringSubmatch(path.Base(norm))
	if sm == nil {
		return []string{norm}, nil
	}
	prefix := strings.ToLower(sm[1])
	idx, _ := strconv.Atoi(sm[2])
	total, _ := strconv.Atoi(sm[3])
	if idx < 1 || total < 1 || idx > total {
		return nil, fmt.Errorf("%w: invalid split GGUF shard naming %q", ErrVerificationFailed, norm)
	}
	if total == 1 {
		return []string{norm}, nil
	}

	dir := path.Dir(norm)
	shards := make(map[int]string, total)
	for _, f := range m.Files {
		fnorm, ferr := cleanSafeRelPath(f.Path)
		if ferr != nil {
			continue
		}
		if path.Dir(fnorm) != dir {
			continue
		}
		fm := splitGGUFRe.FindStringSubmatch(path.Base(fnorm))
		if fm == nil {
			continue
		}
		if strings.ToLower(fm[1]) != prefix {
			continue
		}
		fidx, _ := strconv.Atoi(fm[2])
		ftotal, _ := strconv.Atoi(fm[3])
		if ftotal != total {
			continue
		}
		if fidx < 1 || fidx > total {
			return nil, fmt.Errorf("%w: invalid split GGUF shard index in manifest %q", ErrVerificationFailed, f.Path)
		}
		if prev, dup := shards[fidx]; dup && prev != f.Path {
			return nil, fmt.Errorf("%w: duplicate split GGUF shard %d/%d in manifest (%q and %q)", ErrVerificationFailed, fidx, total, prev, f.Path)
		}
		shards[fidx] = f.Path
	}

	out := make([]string, 0, total)
	for i := 1; i <= total; i++ {
		p, ok := shards[i]
		if !ok {
			return nil, fmt.Errorf("%w: split GGUF %q is missing shard %d of %d in manifest", ErrVerificationFailed, norm, i, total)
		}
		out = append(out, p)
	}
	return out, nil
}

func resolveLaunchVerifyPaths(m *manifest.Manifest, realRoot string, selectedPaths []string, noMMProj bool) ([]string, error) {
	if len(selectedPaths) == 0 {
		return nil, nil
	}
	var out []string
	seen := make(map[string]bool, len(selectedPaths))
	addUnique := func(p string) {
		norm, err := cleanSafeRelPath(p)
		if err != nil {
			return
		}
		if seen[norm] {
			return
		}
		seen[norm] = true
		out = append(out, p)
	}

	for _, sel := range selectedPaths {
		shards, err := expandSplitGGUFShards(m, sel)
		if err != nil {
			return nil, err
		}
		for _, sh := range shards {
			addUnique(sh)
		}
	}

	if !noMMProj {
		// Filter m.Files to selected paths plus ONLY manifest mmproj*.gguf entries that
		// actually exist on disk inside realRoot (or HF cache sibling blobs/), then let
		// hwfit.ExpandVLMCompanions choose the best on-disk manifested vision projector.
		presentFiles := make([]manifest.FileEntry, 0, len(out)+2)
		for _, f := range m.Files {
			norm, err := cleanSafeRelPath(f.Path)
			if err != nil {
				continue
			}
			if seen[norm] {
				presentFiles = append(presentFiles, f)
				continue
			}
			if hwfit.IsMMProjPath(norm) {
				if _, _, _, err := resolveVerifiedPathInRoot(realRoot, norm); err == nil {
					presentFiles = append(presentFiles, f)
				}
			}
		}
		presentSubManifest := &manifest.Manifest{
			RepoID:   m.RepoID,
			RepoType: m.RepoType,
			Files:    presentFiles,
		}
		expanded := hwfit.ExpandVLMCompanions(presentSubManifest, out)
		if len(expanded) > len(out) {
			for _, extra := range expanded[len(out):] {
				addUnique(extra)
			}
		}
	}
	return out, nil
}

func pickLaunchGGUFAndMMProj(m *manifest.Manifest, relPaths []string) (ggufRel, mmprojRel string, hasGGUF bool) {
	var mainGGUFs []string
	var auxGGUFs []string
	var mmprojFiles []manifest.FileEntry

	fileByNorm := make(map[string]manifest.FileEntry, len(m.Files))
	for _, f := range m.Files {
		if norm, err := cleanSafeRelPath(f.Path); err == nil {
			fileByNorm[norm] = f
		}
	}

	for _, p := range relPaths {
		norm, err := cleanSafeRelPath(p)
		if err != nil {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(norm), ".gguf") {
			continue
		}
		if hwfit.IsMMProjPath(norm) {
			if fe, ok := fileByNorm[norm]; ok {
				mmprojFiles = append(mmprojFiles, fe)
			} else {
				mmprojFiles = append(mmprojFiles, manifest.FileEntry{Path: norm})
			}
			continue
		}
		if hwfit.IsAuxiliaryGGUFPath(norm) {
			auxGGUFs = append(auxGGUFs, norm)
			continue
		}
		mainGGUFs = append(mainGGUFs, norm)
	}
	if len(mainGGUFs) == 0 && len(auxGGUFs) > 0 {
		mainGGUFs = auxGGUFs
	}

	if len(mainGGUFs) > 0 {
		hasGGUF = true
		sort.Strings(mainGGUFs)
		// If split GGUF shards are present, prefer shard 00001.
		ggufRel = mainGGUFs[0]
		for _, cand := range mainGGUFs {
			if sm := splitGGUFRe.FindStringSubmatch(path.Base(cand)); sm != nil {
				idx, _ := strconv.Atoi(sm[2])
				if idx == 1 {
					ggufRel = cand
					break
				}
			}
		}
	}

	if len(mmprojFiles) > 0 {
		// Use hwfit's companion selection order (prefers f16/bf16/q8_0).
		subManifest := &manifest.Manifest{Files: mmprojFiles}
		if ggufRel != "" {
			subManifest.Files = append(subManifest.Files, manifest.FileEntry{Path: ggufRel})
			exp := hwfit.ExpandVLMCompanions(subManifest, []string{ggufRel})
			if len(exp) > 1 {
				if norm, err := cleanSafeRelPath(exp[1]); err == nil {
					mmprojRel = norm
				}
			}
		}
		if mmprojRel == "" {
			sort.Slice(mmprojFiles, func(i, j int) bool { return mmprojFiles[i].Path < mmprojFiles[j].Path })
			if norm, err := cleanSafeRelPath(mmprojFiles[0].Path); err == nil {
				mmprojRel = norm
			}
		}
	}
	return ggufRel, mmprojRel, hasGGUF
}

func resolveRunnerAndBinary(m *manifest.Manifest, requested RunnerKind, explicitBinary string, hasGGUF bool) (RunnerKind, string, error) {
	if requested == "" {
		requested = RunnerAuto
	}

	if requested != RunnerAuto {
		binName := runnerBinaryName(requested)
		if binName == "" {
			return "", "", fmt.Errorf("localrun: unknown runner kind %q", requested)
		}
		if strings.TrimSpace(explicitBinary) != "" {
			if err := validateNoControlChars(explicitBinary); err != nil {
				return "", "", err
			}
			return requested, explicitBinary, nil
		}
		binPath, err := lookPathFn(binName)
		if err != nil {
			return "", "", fmt.Errorf("%w: requested runner %q (%s) not found in PATH", ErrNoRunnerAvailable, requested, binName)
		}
		return requested, binPath, nil
	}

	installed := DetectInstalledRunners()
	byKind := make(map[RunnerKind]RunnerInfo, len(installed))
	for _, info := range installed {
		byKind[info.Kind] = info
	}

	var order []RunnerKind
	switch {
	case IsStrataManifest(m):
		order = []RunnerKind{RunnerStrata}
		if hasGGUF {
			order = append(order, RunnerLlamaServer, RunnerKoboldCPP, RunnerLlamaCLI, RunnerOllama)
		}
	case isMLXManifest(m) && currentGOOS == "darwin" && currentGOARCH == "arm64":
		order = []RunnerKind{RunnerMLXLM, RunnerVLLM, RunnerSGLang}
		if hasGGUF {
			order = append(order, RunnerLlamaServer, RunnerStrata, RunnerKoboldCPP, RunnerLlamaCLI, RunnerOllama)
		}
	case hasGGUF:
		order = []RunnerKind{RunnerLlamaServer, RunnerStrata, RunnerKoboldCPP, RunnerLlamaCLI, RunnerOllama}
	case isMLXManifest(m):
		order = []RunnerKind{RunnerMLXLM, RunnerVLLM, RunnerSGLang}
	default:
		if currentGOOS == "darwin" && currentGOARCH == "arm64" {
			order = []RunnerKind{RunnerMLXLM, RunnerVLLM, RunnerSGLang}
		} else {
			order = []RunnerKind{RunnerVLLM, RunnerSGLang, RunnerMLXLM}
		}
	}

	for _, kind := range order {
		if info, ok := byKind[kind]; ok && info.Available {
			return info.Kind, info.Path, nil
		}
	}
	return "", "", fmt.Errorf("%w: checked %v", ErrNoRunnerAvailable, order)
}

func runnerBinaryName(kind RunnerKind) string {
	for _, s := range supportedRunners {
		if s.kind == kind {
			return s.binary
		}
	}
	return ""
}

func runnerNeedsPort(kind RunnerKind) bool {
	return kind == RunnerLlamaServer || kind == RunnerStrata || kind == RunnerKoboldCPP ||
		kind == RunnerMLXLM || kind == RunnerVLLM || kind == RunnerSGLang
}

// IsStrataManifest reports whether m contains native .strata weight packs.
func IsStrataManifest(m *manifest.Manifest) bool {
	if m == nil {
		return false
	}
	for _, f := range m.Files {
		if strings.HasSuffix(strings.ToLower(strings.TrimSpace(f.Path)), ".strata") {
			return true
		}
	}
	return false
}

// IsMLXManifest reports whether m represents an Apple Silicon MLX repository
// (by repo ID prefix/suffix, "mlx" tag, or .npz weight files).
func IsMLXManifest(m *manifest.Manifest) bool {
	if m == nil {
		return false
	}
	lowerRepo := strings.ToLower(m.RepoID)
	if strings.HasPrefix(lowerRepo, "mlx-community/") || strings.Contains(lowerRepo, "-mlx") || strings.HasSuffix(lowerRepo, "mlx") {
		return true
	}
	for _, t := range m.Tags {
		if strings.EqualFold(strings.TrimSpace(t), "mlx") {
			return true
		}
	}
	for _, f := range m.Files {
		if strings.HasSuffix(strings.ToLower(f.Path), ".npz") {
			return true
		}
	}
	return false
}

func isMLXManifest(m *manifest.Manifest) bool {
	return IsMLXManifest(m)
}

func setEnvVar(environ []string, key, value string) []string {
	out := make([]string, 0, len(environ)+1)
	prefix := key + "="
	for _, kv := range environ {
		if runtime.GOOS == "windows" {
			if len(kv) >= len(prefix) && strings.EqualFold(kv[:len(prefix)], prefix) {
				continue
			}
		} else {
			if strings.HasPrefix(kv, prefix) {
				continue
			}
		}
		out = append(out, kv)
	}
	return append(out, prefix+value)
}

func validateNoControlChars(s string) error {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == '\u2028' || r == '\u2029' {
			return fmt.Errorf("localrun: unsafe control character %q in path", r)
		}
	}
	return nil
}

func validateOllamaGGUFPath(p string) error {
	for _, r := range p {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == '"' || r == '#' || r == '\u2028' || r == '\u2029' {
			return fmt.Errorf("localrun: unsafe character %q in GGUF path for Ollama Modelfile", r)
		}
	}
	return nil
}

func isValidOllamaModelName(name string) bool {
	return validOllamaModelNameRe.MatchString(name) && !strings.Contains(name, "..")
}

func deriveOllamaModelName(repoID, ggufBase string) string {
	raw := strings.TrimSpace(repoID)
	if raw == "" {
		raw = strings.TrimSuffix(ggufBase, filepath.Ext(ggufBase))
	}
	if idx := strings.LastIndex(raw, "/"); idx >= 0 && idx < len(raw)-1 {
		raw = raw[idx+1:]
	}
	var b strings.Builder
	for _, r := range strings.ToLower(raw) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	name := strings.Trim(b.String(), "-._")
	for strings.Contains(name, "..") {
		name = strings.ReplaceAll(name, "..", ".")
	}
	if name == "" || !isValidOllamaModelName(name) {
		return "openface-model"
	}
	if len(name) > 100 {
		name = name[:100]
	}
	return name
}

func writeTempVerifiedModelfile(absGGUF string) (string, error) {
	fromArg := absGGUF
	needsQuote := false
	for _, r := range absGGUF {
		if unicode.IsSpace(r) {
			needsQuote = true
			break
		}
	}
	if needsQuote {
		fromArg = `"` + absGGUF + `"`
	}
	body := fmt.Sprintf("# Generated by OpenFace (https://openface.co) — SHA-256 verified GGUF\nFROM %s\n", fromArg)

	tmpF, err := os.CreateTemp("", "openface-Modelfile-*")
	if err != nil {
		return "", fmt.Errorf("localrun: create temp Modelfile: %w", err)
	}
	tmpPath := tmpF.Name()
	if err := tmpF.Chmod(0o600); err != nil {
		_ = tmpF.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if _, err := tmpF.WriteString(body); err != nil {
		_ = tmpF.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmpF.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return tmpPath, nil
}
