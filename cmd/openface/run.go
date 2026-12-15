package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/hfclient"
	"github.com/openface-ai/openface/pkg/hwfit"
	"github.com/openface-ai/openface/pkg/localrun"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/snapshotcache"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

type runCommandOptions struct {
	RepoID           string
	RepoType         string
	Subset           string
	APIURL           string
	OutDir           string
	VRAMGB           int
	Files            []string
	Quant            string
	Runner           localrun.RunnerKind
	BinaryPath       string
	Port             int
	Host             string
	AllowUnsafeCode  bool
	NoMMProj         bool
	TrustedWitnesses string
	AllowUnverified  bool
	DryRun           bool
	HFToken          string
	ContextSize      int
	GPULayers        int
	Threads          int
	OllamaModelName  string
	CacheDir         string
	HTTPClient       *http.Client
	Stdin            io.Reader
	Out              io.Writer
	ErrOut           io.Writer
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	repoID := fs.String("repo", "", "Repository ID (e.g. Qwen/Qwen3-0.6B-GGUF)")
	var apiURL string
	fs.StringVar(&apiURL, "api", "https://openface.co", "OpenFace catalog API URL")
	fs.StringVar(&apiURL, "catalog", "https://openface.co", "Alias for --api")
	repoType := fs.String("type", "model", "Repository type (model)")
	subset := fs.String("subset", "", "Optional archive subset label")
	outDir := fs.String("out", "", "Local model directory (default ~/.openface/models/<org>--<repo>)")
	vramGB := fs.Int("vram", 0, "Target GPU/unified VRAM budget in GB (0 = auto-detect system memory)")
	var exactFiles multiStringFlag
	fs.Var(&exactFiles, "file", "Exact repo-relative file path to pull & run (repeatable)")
	quant := fs.String("quant", "", "Quantization selector (e.g. Q4_K_M, Q8_0, BF16)")
	runnerStr := fs.String("runner", string(localrun.RunnerAuto), "Local runner: auto|llama-server|llama-cli|mlx_lm|ollama|vllm")
	port := fs.Int("port", 0, "Loopback listen port (0 = auto-allocate free port)")
	host := fs.String("host", localrun.DefaultBindHost, "Loopback bind host (must be 127.0.0.1 or ::1)")
	allowUnsafeCode := fs.Bool("allow-unsafe-code", false, "Allow launching repositories containing .py code or legacy pickle weights (unsafe)")
	noMMProj := fs.Bool("no-mmproj", false, "Do not auto-include VLM mmproj*.gguf vision projector companion")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex)")
	allowUnverified := fs.Bool("allow-unverified", false, "Allow launching a manifest without a trusted Ed25519 witness signature (unsafe)")
	dryRun := fs.Bool("dry-run", false, "Inspect hardware fit, file selection, and launch plan without downloading or starting the runner")
	hfToken := fs.String("hf-token", os.Getenv("HF_TOKEN"), "Optional Hugging Face token for WebSeed fallback")
	ctxSize := fs.Int("ctx-size", 0, "Optional context window size (--ctx-size / --max-model-len)")
	gpuLayers := fs.Int("gpu-layers", 0, "Optional llama.cpp GPU layers (--n-gpu-layers)")
	threads := fs.Int("threads", 0, "Optional llama.cpp CPU threads (--threads)")
	ollamaName := fs.String("ollama-name", "", "Optional Ollama model name when using --runner ollama")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	targetRepo := strings.TrimSpace(*repoID)
	if targetRepo == "" && fs.NArg() > 0 {
		targetRepo = strings.TrimSpace(fs.Arg(0))
	}
	if targetRepo == "" {
		return fmt.Errorf("usage: openface run <org/model> [--vram <GB>] [--quant Q4_K_M] [--runner auto|llama-server|llama-cli|mlx_lm|ollama|vllm] [--port 0] [--host 127.0.0.1] [--dry-run]")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return runVerifiedLocalModel(ctx, runCommandOptions{
		RepoID:           targetRepo,
		RepoType:         *repoType,
		Subset:           *subset,
		APIURL:           apiURL,
		OutDir:           *outDir,
		VRAMGB:           *vramGB,
		Files:            exactFiles,
		Quant:            *quant,
		Runner:           localrun.RunnerKind(strings.ToLower(strings.TrimSpace(*runnerStr))),
		Port:             *port,
		Host:             *host,
		AllowUnsafeCode:  *allowUnsafeCode,
		NoMMProj:         *noMMProj,
		TrustedWitnesses: *trustedWitnesses,
		AllowUnverified:  *allowUnverified,
		DryRun:           *dryRun,
		HFToken:          *hfToken,
		ContextSize:      *ctxSize,
		GPULayers:        *gpuLayers,
		Threads:          *threads,
		OllamaModelName:  *ollamaName,
		Stdin:            os.Stdin,
		Out:              os.Stdout,
		ErrOut:           os.Stderr,
	})
}

var (
	runCurrentGOOS   = runtime.GOOS
	runCurrentGOARCH = runtime.GOARCH
)

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func sameWriter(a, b io.Writer) bool {
	if a == nil || b == nil {
		return false
	}
	ta := reflect.TypeOf(a)
	tb := reflect.TypeOf(b)
	if ta != tb || !ta.Comparable() {
		return false
	}
	return a == b
}

func wrapInteractiveStream(w io.Writer) io.Writer {
	if w == nil {
		return nil
	}
	// Preserve *os.File directly (e.g. os.Stdout / os.Stderr) so os/exec passes the raw TTY FD
	// straight to the child process without an intermediate pipe or copy goroutine.
	if _, ok := w.(*os.File); ok {
		return w
	}
	if _, ok := w.(*syncWriter); ok {
		return w
	}
	return &syncWriter{w: w}
}

func wrapInteractiveStreams(out, errOut io.Writer) (io.Writer, io.Writer) {
	wOut := wrapInteractiveStream(out)
	if sameWriter(out, errOut) {
		return wOut, wOut
	}
	return wOut, wrapInteractiveStream(errOut)
}

func shouldWireRunStdin(runnerKind localrun.RunnerKind, m *manifest.Manifest, selectedFiles []string, installed []localrun.RunnerInfo) bool {
	if runnerKind == localrun.RunnerLlamaCLI {
		return true
	}
	if runnerKind != localrun.RunnerAuto {
		return false
	}
	hasGGUF := false
	for _, f := range selectedFiles {
		if strings.HasSuffix(strings.ToLower(f), ".gguf") && !hwfit.IsMMProjPath(f) {
			hasGGUF = true
			break
		}
	}
	if !hasGGUF {
		return false
	}
	byKind := make(map[localrun.RunnerKind]bool, len(installed))
	for _, info := range installed {
		if info.Available {
			byKind[info.Kind] = true
		}
	}
	if byKind[localrun.RunnerLlamaServer] {
		return false
	}
	if localrun.IsMLXManifest(m) && runCurrentGOOS == "darwin" && runCurrentGOARCH == "arm64" {
		if byKind[localrun.RunnerMLXLM] || byKind[localrun.RunnerVLLM] {
			return false
		}
	}
	return byKind[localrun.RunnerLlamaCLI]
}

func hasMatchingLocalManifest(localDir string, m *manifest.Manifest) bool {
	entries, err := os.ReadDir(localDir)
	if err != nil {
		return false
	}
	wantRepo := strings.Trim(strings.TrimSpace(m.RepoID), "/")
	wantType := strings.ToLower(strings.TrimSpace(m.RepoType))
	if wantType == "" {
		wantType = "model"
	}
	wantSubset := strings.TrimSpace(m.Subset)
	wantRev := strings.TrimSpace(m.Revision)
	wantIH := strings.ToLower(strings.TrimSpace(m.InfoHashV2))

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		lower := strings.ToLower(e.Name())
		if !strings.HasSuffix(lower, ".manifest.v1.json") && !strings.HasSuffix(lower, ".manifest.json") {
			continue
		}
		p := filepath.Join(localDir, e.Name())
		f, err := openRegularFileNoFollow(p)
		if err != nil {
			continue
		}
		raw, rErr := io.ReadAll(io.LimitReader(f, 25<<20))
		_ = f.Close()
		if rErr != nil {
			continue
		}
		var existing manifest.Manifest
		if err := json.Unmarshal(raw, &existing); err != nil || len(existing.Files) == 0 {
			continue
		}
		gotRepo := strings.Trim(strings.TrimSpace(existing.RepoID), "/")
		gotType := strings.ToLower(strings.TrimSpace(existing.RepoType))
		if gotType == "" {
			gotType = "model"
		}
		if !strings.EqualFold(gotRepo, wantRepo) || gotType != wantType {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(existing.Subset), wantSubset) {
			continue
		}
		if wantRev != "" && !strings.EqualFold(strings.TrimSpace(existing.Revision), wantRev) {
			continue
		}
		if wantIH != "" && !strings.EqualFold(strings.TrimSpace(existing.InfoHashV2), wantIH) {
			continue
		}
		if len(m.Attestations) > 0 && len(existing.Attestations) == 0 {
			continue
		}
		return true
	}
	return false
}

func persistVerifiedRunManifest(localDir string, m *manifest.Manifest) error {
	if m == nil || strings.TrimSpace(localDir) == "" {
		return nil
	}
	if hasMatchingLocalManifest(localDir, m) {
		return nil
	}
	canonName := torrentpack.CanonicalSubsetName(m.RepoID, m.Subset, m.Revision)
	manifestPath, err := safeJoinUnder(localDir, canonName+".manifest.v1.json")
	if err != nil {
		return err
	}
	if lfi, statErr := os.Lstat(manifestPath); statErr == nil && !lfi.Mode().IsRegular() {
		return fmt.Errorf("SECURITY: refusing non-regular manifest path %s", manifestPath)
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeFileAtomic(manifestPath, raw, 0o644)
}

func validateRunnerKind(kind localrun.RunnerKind) (localrun.RunnerKind, error) {
	if kind == "" {
		return localrun.RunnerAuto, nil
	}
	switch kind {
	case localrun.RunnerAuto,
		localrun.RunnerLlamaServer,
		localrun.RunnerLlamaCLI,
		localrun.RunnerMLXLM,
		localrun.RunnerOllama,
		localrun.RunnerVLLM:
		return kind, nil
	default:
		return "", fmt.Errorf("invalid --runner %q (expected auto, llama-server, llama-cli, mlx_lm, ollama, or vllm)", kind)
	}
}

func runVerifiedLocalModel(ctx context.Context, opts runCommandOptions) error {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	errOut := opts.ErrOut
	if errOut == nil {
		errOut = os.Stderr
	}

	if err := validateRepoID(opts.RepoID); err != nil {
		return err
	}
	repoType := strings.ToLower(strings.TrimSpace(opts.RepoType))
	if repoType == "" {
		repoType = "model"
	}
	if repoType != "model" && repoType != "dataset" {
		return fmt.Errorf("invalid --type %q (expected model)", opts.RepoType)
	}
	bindHost, err := localrun.ValidateBindHost(opts.Host)
	if err != nil {
		return err
	}
	if opts.Port < 0 || opts.Port > 65535 {
		return fmt.Errorf("invalid --port %d (expected 0..65535)", opts.Port)
	}
	runnerKind, err := validateRunnerKind(opts.Runner)
	if err != nil {
		return err
	}
	if opts.VRAMGB < 0 {
		return fmt.Errorf("invalid --vram %d (must be >= 0)", opts.VRAMGB)
	}
	if len(opts.Files) > 0 && strings.TrimSpace(opts.Quant) != "" {
		return fmt.Errorf("--file and --quant are mutually exclusive")
	}
	if strings.TrimSpace(opts.TrustedWitnesses) != "" {
		if _, err := manifest.ParseTrustedWitnessKeysStrict(opts.TrustedWitnesses); err != nil {
			return fmt.Errorf("invalid --trusted-witnesses: %w", err)
		}
	}

	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIURL), "/")
	if apiBase == "" {
		apiBase = "https://openface.co"
	}

	// 1. Fetch & cryptographically witness-verify manifest (API/mirrors, falling back to local verified snapshot cache).
	entry, winnerAPI, err := fetchVerifiedEntryForRun(ctx, apiBase, repoType, opts.RepoID, opts.Subset, opts.TrustedWitnesses, opts.AllowUnverified, opts.CacheDir, opts.HTTPClient, errOut)
	if err != nil {
		return err
	}
	if winnerAPI != "" {
		apiBase = winnerAPI
	}
	m := &entry.Manifest

	if !catalog.IsOfficialOrg(m.RepoID) {
		fmt.Fprintf(errOut, "[PROVENANCE NOTICE] %s is from a community (non-allowlisted) organization. Verify publisher identity before loading weights.\n", m.RepoID)
	}

	// 2. Hardware memory detection & optimal file/quantization selection.
	detectedMemGB := hwfit.DetectSystemMemoryGB()
	effectiveVRAM := opts.VRAMGB
	vramSource := "flag"
	if effectiveVRAM <= 0 {
		if detectedMemGB > 0 {
			effectiveVRAM = detectedMemGB
			vramSource = "auto-detected"
		} else {
			effectiveVRAM = 16
			vramSource = "default fallback"
		}
	}
	bucketGB := hwfit.NearestVRAMBucket(effectiveVRAM)
	rec := hwfit.RecommendForManifestOptions(m, effectiveVRAM, hwfit.RecommendOptions{NoMMProj: opts.NoMMProj})

	selectedFiles, chosenOpt, err := selectRunFiles(m, rec, opts.Files, opts.Quant, effectiveVRAM, opts.NoMMProj)
	if err != nil {
		return err
	}

	// 3. Fail-closed supply-chain security check BEFORE pulling or executing.
	// Native GGUF-only launches (llama.cpp / Ollama) never download or execute unpulled
	// helper .py / pickle files elsewhere in the repository; Python whole-dir runners
	// (mlx_lm / vllm) and non-GGUF selections enforce full-manifest SecurityCheck.
	if err := localrun.SecurityCheckForSelection(m, selectedFiles, runnerKind, opts.AllowUnsafeCode); err != nil {
		return err
	}
	if !opts.AllowUnsafeCode {
		sec := manifest.EffectiveSecurity(*m)
		if sec.HasPythonCode || sec.HasPickleFiles {
			fmt.Fprintf(errOut, "[SECURITY NOTICE] %s contains unpulled non-GGUF scripts/pickle files; skipped because only verified .gguf files will be downloaded and loaded.\n", m.RepoID)
		}
	}

	// Compute selected size & memory fit summary.
	selectedBytes, mmprojFiles := summarizeSelectedRunFiles(m, selectedFiles)
	estMemBytes := hwfit.EstimateMemoryBytes(selectedBytes)
	fitLevel := hwfit.ClassifyFit(estMemBytes, effectiveVRAM)
	chosenLabel := "full-repo"
	if chosenOpt != nil && chosenOpt.Label != "" {
		chosenLabel = chosenOpt.Label
	} else if len(opts.Files) > 0 {
		chosenLabel = "explicit --file"
	}

	localDir := strings.TrimSpace(opts.OutDir)
	if localDir == "" {
		base := strings.ReplaceAll(m.RepoID, "/", "--")
		if strings.TrimSpace(m.Subset) != "" {
			base += "--" + torrentpack.SanitizeSubsetLabel(m.Subset)
		}
		localDir = filepath.Join(defaultOpenFaceHome(), "models", base)
	}

	// Print RAM/VRAM hardware fit summary.
	fmt.Fprintf(out, "OpenFace Verified Local Runner — %s @ %s\n", m.RepoID, m.Revision[:min(12, len(m.Revision))])
	fmt.Fprintf(out, "  Memory budget : %d GB (%s; tier %d GB)\n", effectiveVRAM, vramSource, bucketGB)
	fmt.Fprintf(out, "  Selection     : %s (%d file(s), %s weights, est. %s RAM/VRAM -> %s)\n",
		chosenLabel, len(selectedFiles), formatSeedBytes(selectedBytes), formatSeedBytes(estMemBytes), strings.ToUpper(string(fitLevel)))
	if len(mmprojFiles) > 0 {
		fmt.Fprintf(out, "  VLM projector : %s (auto-included; pass --no-mmproj to skip)\n", strings.Join(mmprojFiles, ", "))
	} else if rec.IsVLM && opts.NoMMProj && len(rec.AvailableMMProj) > 0 {
		fmt.Fprintf(out, "  VLM projector : skipped (--no-mmproj)\n")
	}
	if fitLevel == hwfit.FitWontFit {
		fmt.Fprintf(errOut, "[openface] WARNING: estimated memory (%s) exceeds %d GB budget — consider a smaller --quant or more --vram.\n",
			formatSeedBytes(estMemBytes), effectiveVRAM)
	}

	if opts.DryRun {
		installed := localrun.DetectInstalledRunners()
		var runnerNames []string
		for _, r := range installed {
			lbl := string(r.Kind)
			if r.Preferred {
				lbl += " (preferred)"
			}
			runnerNames = append(runnerNames, lbl)
		}
		if len(runnerNames) == 0 {
			runnerNames = []string{"none detected in PATH"}
		}
		portDesc := "auto-loopback"
		if opts.Port > 0 {
			portDesc = strconv.Itoa(opts.Port)
		}
		fmt.Fprintf(out, "  Local dir     : %s\n", localDir)
		fmt.Fprintf(out, "  Bind address  : %s:%s (loopback only)\n", bindHost, portDesc)
		fmt.Fprintf(out, "  Runner        : %s (installed: %s)\n", runnerKind, strings.Join(runnerNames, ", "))
		fmt.Fprintf(out, "  Files (%d):\n", len(selectedFiles))
		for _, rel := range selectedFiles {
			status := "pull"
			if fp, jErr := safeJoinUnder(localDir, rel); jErr == nil {
				if fi, sErr := os.Stat(fp); sErr == nil && fi.Mode().IsRegular() {
					status = "present"
				}
			}
			fmt.Fprintf(out, "    - %-52s [%s]\n", rel, status)
		}
		fmt.Fprintf(out, "[DRY-RUN] Verified manifest & security checks passed; no files downloaded and no runner started.\n")
		return nil
	}

	// 4. Pull any missing files via OpenFace's verified pull path (skipping already-present verified files).
	missingFiles := filterMissingRunFiles(m, localDir, selectedFiles)
	if len(missingFiles) > 0 {
		if err := os.MkdirAll(localDir, 0o755); err != nil {
			return fmt.Errorf("create model directory %s: %w", localDir, err)
		}
		if err := pullSelectedFilesForRun(ctx, entry, apiBase, localDir, missingFiles, opts.HFToken, opts.HTTPClient, out); err != nil {
			return err
		}
	}

	// 5. Launch cleanly via localrun.Manager, which performs the single authoritative
	// pre-launch SecurityCheck + parallel sha256-simd on-disk verification (zero double-hashing,
	// zero sh -c, strict loopback binding, and process-group / Job Object isolation).
	fmt.Fprintf(out, "[openface] verifying %d file(s) on disk via parallel SHA-256 SIMD...\n", len(selectedFiles))
	mgr := localrun.NewManager()
	defer mgr.StopAll()

	interactive := shouldWireRunStdin(runnerKind, m, selectedFiles, localrun.DetectInstalledRunners())
	var launchStdin io.Reader
	var launchStdout, launchStderr io.Writer
	if interactive {
		launchStdin = opts.Stdin
		out, errOut = wrapInteractiveStreams(out, errOut)
		launchStdout = out
		launchStderr = errOut
	}

	launchOpts := localrun.LaunchOptions{
		Manifest:        m,
		LocalDir:        localDir,
		SelectedPaths:   selectedFiles,
		Runner:          runnerKind,
		BinaryPath:      opts.BinaryPath,
		BindHost:        bindHost,
		Port:            opts.Port,
		AllowUnsafeCode: opts.AllowUnsafeCode,
		NoMMProj:        opts.NoMMProj,
		ContextSize:     opts.ContextSize,
		GPULayers:       opts.GPULayers,
		Threads:         opts.Threads,
		OllamaModelName: opts.OllamaModelName,
		Stdin:           launchStdin,
		Interactive:     interactive,
		Stdout:          launchStdout,
		Stderr:          launchStderr,
	}

	proc, err := mgr.Start(ctx, launchOpts)
	if err != nil {
		if !opts.AllowUnverified && errors.Is(err, localrun.ErrNoRunnerAvailable) && len(missingFiles) > 0 {
			if localrun.VerifyRepoFilesOnDisk(ctx, m, localDir, selectedFiles) == nil {
				_ = persistVerifiedRunManifest(localDir, m)
			}
		}
		return err
	}
	if !opts.AllowUnverified {
		if pErr := persistVerifiedRunManifest(localDir, m); pErr != nil {
			fmt.Fprintf(errOut, "[openface] warning: could not save local manifest in %s: %v\n", localDir, pErr)
		}
	}
	plan := proc.Plan()
	switch {
	case plan.Runner == localrun.RunnerOllama:
		fmt.Fprintf(out, "[OK] launched %s (pid=%d, ollama_host=%s)\n", plan.Runner, proc.Status().PID, net.JoinHostPort(plan.BindHost, strconv.Itoa(plan.Port)))
	case plan.Port > 0:
		fmt.Fprintf(out, "[OK] launched %s (pid=%d, bind=%s)\n", plan.Runner, proc.Status().PID, net.JoinHostPort(plan.BindHost, strconv.Itoa(plan.Port)))
	default:
		fmt.Fprintf(out, "[OK] launched %s (pid=%d)\n", plan.Runner, proc.Status().PID)
	}
	if plan.EndpointURL != "" {
		fmt.Fprintf(out, "     Endpoint : %s\n", plan.EndpointURL)
	}
	if plan.MMProjPath != "" {
		fmt.Fprintf(out, "     MMProj   : %s\n", plan.MMProjPath)
	}
	fmt.Fprintf(out, "     Press Ctrl+C to stop cleanly.\n")

	// Stream child logs cleanly using monotonic sequence numbers (never freezes after 200 lines)
	// while waiting for child exit or SIGINT/SIGTERM cancellation. Interactive runners stream
	// directly to stdout/stderr without line buffering and skip log-ring re-printing.
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- proc.Wait()
	}()

	var logSeq uint64
	flushLogs := func() {
		if interactive {
			return
		}
		lines, nextSeq := proc.LogsSince(logSeq)
		for _, line := range lines {
			fmt.Fprintln(out, line)
		}
		logSeq = nextSeq
	}

	var tickerC <-chan time.Time
	if !interactive {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		tickerC = ticker.C
	}

	for {
		select {
		case <-ctx.Done():
			flushLogs()
			if interactive {
				fmt.Fprintf(out, "\n[openface] signal received — stopping %s cleanly...\n", plan.Runner)
			} else {
				fmt.Fprintf(out, "\n[openface] signal received — stopping %s process group cleanly...\n", plan.Runner)
			}
			mgr.StopAll()
			flushLogs()
			return nil
		case waitErr := <-waitCh:
			flushLogs()
			if waitErr != nil {
				if ctx.Err() != nil || (interactive && isSIGINTExit(waitErr)) {
					return nil
				}
				return fmt.Errorf("%s exited with error: %w", plan.Runner, waitErr)
			}
			if plan.Runner == localrun.RunnerOllama && plan.OllamaModel != "" {
				fmt.Fprintf(out, "[OK] Ollama model imported — run: ollama run %s\n", plan.OllamaModel)
			}
			return nil
		case <-tickerC:
			flushLogs()
		}
	}
}

func fetchVerifiedEntryForRun(
	ctx context.Context,
	apiBase, repoType, repoID, subset, trustedWitnesses string,
	allowUnverified bool,
	cacheDir string,
	httpClient *http.Client,
	warnOut io.Writer,
) (*catalog.Entry, string, error) {
	client := httpClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	candidates := mirror.BuildCandidateList(apiBase, nil)
	entryPath := fmt.Sprintf("/api/v1/repos/%s/%s", repoType, repoID)
	if strings.TrimSpace(subset) != "" {
		entryPath += "?subset=" + url.QueryEscape(strings.TrimSpace(subset))
	}

	var entry *catalog.Entry
	winner := apiBase
	var lastHTTPStatus int
	if resp, win, err := mirror.GetWithFailover(ctx, client, candidates, entryPath); err == nil {
		lastHTTPStatus = resp.StatusCode
		if resp.StatusCode == http.StatusOK {
			var e catalog.Entry
			if json.NewDecoder(io.LimitReader(resp.Body, 25<<20)).Decode(&e) == nil {
				entry = &e
				if win != "" {
					winner = win
				}
			}
		}
		resp.Body.Close()
	}

	// Fallback to local verified snapshotcache when gateway is offline/unreachable.
	if entry == nil {
		entries, _, snapErr := snapshotcache.Load(ctx, snapshotcache.Options{
			APIURL:              apiBase,
			CacheDir:            cacheDir,
			OfflineOnly:         true,
			TrustedWitnessesCSV: trustedWitnesses,
			AllowUnverified:     allowUnverified,
			Client:              client,
		})
		if snapErr == nil {
			for i := range entries {
				e := entries[i]
				if strings.EqualFold(e.Manifest.RepoID, repoID) &&
					(e.Manifest.RepoType == "" || strings.EqualFold(e.Manifest.RepoType, repoType)) &&
					strings.EqualFold(strings.TrimSpace(e.Manifest.Subset), strings.TrimSpace(subset)) {
					cp := e
					entry = &cp
					break
				}
			}
		}
	}

	if entry == nil || len(entry.Manifest.Files) == 0 {
		if lastHTTPStatus == http.StatusNotFound {
			return nil, winner, &exitCodeError{
				code: exitCodeCatalogNotFound,
				err:  fmt.Errorf("%w for %s (tip: run `openface archive %s` to index it)", errCatalogNotFound, repoID, repoID),
			}
		}
		return nil, winner, fmt.Errorf("could not fetch verified manifest for %s from %s or local snapshot cache", repoID, apiBase)
	}

	if err := verifyEntryWitness(entry, repoType, repoID, subset, apiBase, trustedWitnesses, allowUnverified, warnOut); err != nil {
		return nil, winner, err
	}
	return entry, winner, nil
}

func selectRunFiles(
	m *manifest.Manifest,
	rec hwfit.Recommendation,
	explicitFiles []string,
	quantSelector string,
	vramGB int,
	noMMProj bool,
) ([]string, *hwfit.QuantOption, error) {
	manifestByPath := make(map[string]manifest.FileEntry, len(m.Files))
	for _, f := range m.Files {
		norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(f.Path)), "/")
		manifestByPath[norm] = f
	}

	// Case 1: explicit --file path(s)
	if len(explicitFiles) > 0 {
		selected := make([]string, 0, len(explicitFiles))
		seen := make(map[string]bool)
		for _, raw := range explicitFiles {
			norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(raw)), "/")
			if norm == "" || strings.Contains(norm, "..") || strings.ContainsAny(norm, "\\\x00:") {
				return nil, nil, fmt.Errorf("invalid --file path %q", raw)
			}
			fe, ok := manifestByPath[norm]
			if !ok {
				return nil, nil, fmt.Errorf("--file %q not found in manifest for %s", raw, m.RepoID)
			}
			expandedShards, shardErr := expandSplitGGUFShardsForRun(m, fe.Path)
			if shardErr != nil {
				return nil, nil, shardErr
			}
			for _, sp := range expandedShards {
				if !seen[sp] {
					seen[sp] = true
					selected = append(selected, sp)
				}
			}
		}
		if !noMMProj {
			selected = hwfit.ExpandVLMCompanionsForVRAM(m, selected, vramGB)
		}
		return dedupePreserveOrder(selected), nil, nil
	}

	// Case 2: explicit --quant selector
	if q := strings.TrimSpace(quantSelector); q != "" {
		opt := matchQuantOption(rec.Options, q)
		if opt == nil {
			var avail []string
			for _, o := range rec.Options {
				avail = append(avail, o.Label)
			}
			return nil, nil, fmt.Errorf("quant %q not found in %s (available: %s)", q, m.RepoID, strings.Join(avail, ", "))
		}
		expanded, err := expandAllSplitGGUFsForRun(m, filesForQuantOption(m, opt, vramGB, noMMProj))
		if err != nil {
			return nil, nil, err
		}
		return expanded, opt, nil
	}

	// Case 3: hardware-fit automatic selection
	chosen := rec.Best
	if chosen == nil && len(rec.Options) > 0 {
		// Nothing fits within budget; pick the smallest option and warn caller.
		smallest := rec.Options[0]
		for _, o := range rec.Options[1:] {
			if o.SizeBytes < smallest.SizeBytes {
				smallest = o
			}
		}
		cp := smallest
		chosen = &cp
	}
	if chosen != nil {
		expanded, err := expandAllSplitGGUFsForRun(m, filesForQuantOption(m, chosen, vramGB, noMMProj))
		if err != nil {
			return nil, nil, err
		}
		return expanded, chosen, nil
	}

	// Fallback: full manifest
	all := make([]string, 0, len(m.Files))
	for _, f := range m.Files {
		all = append(all, f.Path)
	}
	return all, nil, nil
}

// expandSplitGGUFShardsForRun expands any split GGUF shard matching splitGGUFRe into all
// 1..total sibling shards present in m.Files, failing closed if any shard is absent.
func expandSplitGGUFShardsForRun(m *manifest.Manifest, relPath string) ([]string, error) {
	norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(relPath)), "/")
	sm := splitGGUFRe.FindStringSubmatch(path.Base(norm))
	if sm == nil {
		return []string{relPath}, nil
	}
	prefix := strings.ToLower(sm[1])
	idx, _ := strconv.Atoi(sm[2])
	total, _ := strconv.Atoi(sm[3])
	if idx < 1 || total < 1 || idx > total {
		return nil, fmt.Errorf("%w: invalid split GGUF shard naming %q", localrun.ErrVerificationFailed, relPath)
	}
	if total == 1 {
		return []string{relPath}, nil
	}
	dir := path.Dir(norm)
	shards := make(map[int]string, total)
	for _, f := range m.Files {
		fnorm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(f.Path)), "/")
		if path.Dir(fnorm) != dir {
			continue
		}
		fm := splitGGUFRe.FindStringSubmatch(path.Base(fnorm))
		if fm == nil || strings.ToLower(fm[1]) != prefix {
			continue
		}
		fidx, _ := strconv.Atoi(fm[2])
		ftotal, _ := strconv.Atoi(fm[3])
		if ftotal != total {
			continue
		}
		if fidx < 1 || fidx > total {
			return nil, fmt.Errorf("%w: invalid split GGUF shard %q in manifest", localrun.ErrVerificationFailed, f.Path)
		}
		if prev, dup := shards[fidx]; dup && prev != f.Path {
			return nil, fmt.Errorf("%w: duplicate split GGUF shard %d/%d in manifest (%q and %q)", localrun.ErrVerificationFailed, fidx, total, prev, f.Path)
		}
		shards[fidx] = f.Path
	}
	out := make([]string, 0, total)
	for i := 1; i <= total; i++ {
		p, ok := shards[i]
		if !ok {
			return nil, fmt.Errorf("%w: split GGUF %q is missing shard %d of %d in manifest for %s", localrun.ErrVerificationFailed, relPath, i, total, m.RepoID)
		}
		out = append(out, p)
	}
	return out, nil
}

func expandAllSplitGGUFsForRun(m *manifest.Manifest, paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		shards, err := expandSplitGGUFShardsForRun(m, p)
		if err != nil {
			return nil, err
		}
		out = append(out, shards...)
	}
	return dedupePreserveOrder(out), nil
}

func matchQuantOption(options []hwfit.QuantOption, selector string) *hwfit.QuantOption {
	want := strings.ToUpper(strings.TrimSpace(selector))
	// 1. Exact label match
	for i := range options {
		if strings.EqualFold(strings.TrimSpace(options[i].Label), want) {
			cp := options[i]
			return &cp
		}
	}
	// 2. Substring match on label or primary filename
	for i := range options {
		if strings.Contains(strings.ToUpper(options[i].Label), want) ||
			strings.Contains(strings.ToUpper(path.Base(options[i].Path)), want) {
			cp := options[i]
			return &cp
		}
	}
	return nil
}

func filesForQuantOption(m *manifest.Manifest, opt *hwfit.QuantOption, vramGB int, noMMProj bool) []string {
	if opt == nil {
		return nil
	}
	if opt.Format == "gguf" {
		paths := append([]string(nil), opt.Paths...)
		if !noMMProj {
			if len(opt.CompanionFiles) > 0 {
				paths = append(paths, opt.CompanionFiles...)
			} else {
				paths = hwfit.ExpandVLMCompanionsForVRAM(m, paths, vramGB)
			}
		}
		return dedupePreserveOrder(paths)
	}
	// Non-GGUF repositories (MLX / Safetensors / FP8 / BF16): include all repo files so
	// config.json, tokenizer.json, chat templates, and weight shards are all present & verified.
	all := make([]string, 0, len(m.Files))
	for _, f := range m.Files {
		all = append(all, f.Path)
	}
	return dedupePreserveOrder(all)
}

func dedupePreserveOrder(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func summarizeSelectedRunFiles(m *manifest.Manifest, selected []string) (totalBytes int64, mmprojs []string) {
	byPath := make(map[string]manifest.FileEntry, len(m.Files))
	for _, f := range m.Files {
		byPath[strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(f.Path)), "/")] = f
	}
	for _, p := range selected {
		norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(p)), "/")
		if fe, ok := byPath[norm]; ok {
			totalBytes += fe.SizeBytes
		}
		if hwfit.IsMMProjPath(norm) {
			mmprojs = append(mmprojs, norm)
		}
	}
	sort.Strings(mmprojs)
	return totalBytes, mmprojs
}

// filterMissingRunFiles returns the subset of selectedPaths that are missing or have
// mismatched byte size on disk. Files with matching size are still verified via sha256-simd
// right before launch so tampered on-disk files are explicitly caught by VerifyRepoFilesOnDisk.
func filterMissingRunFiles(m *manifest.Manifest, localDir string, selectedPaths []string) []string {
	byPath := make(map[string]manifest.FileEntry, len(m.Files))
	for _, f := range m.Files {
		byPath[strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(f.Path)), "/")] = f
	}
	var missing []string
	for _, p := range selectedPaths {
		norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(p)), "/")
		fe, ok := byPath[norm]
		if !ok {
			missing = append(missing, p)
			continue
		}
		fp, err := safeJoinUnder(localDir, fe.Path)
		if err != nil {
			missing = append(missing, p)
			continue
		}
		fi, err := os.Stat(fp)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() != fe.SizeBytes {
			missing = append(missing, fe.Path)
		}
	}
	return missing
}

var (
	runP2PMetaHTTPClient      *http.Client
	runP2PSelectiveDownloadFn = func(
		ctx context.Context,
		stageDir string,
		tBytes []byte,
		entry *catalog.Entry,
		wantSet map[string]bool,
		out io.Writer,
	) (string, error) {
		eng, err := p2p.NewEngine(p2p.Config{DataDir: stageDir, Seed: false})
		if err != nil {
			return "", err
		}
		engClosed := false
		defer func() {
			if !engClosed {
				eng.Close()
			}
		}()
		prog := newProgressRenderer(out, entry.Manifest.RepoID)
		tor, err := eng.DownloadRepoMatching(ctx, tBytes, entry.Manifest.MagnetURI, func(rel string) bool {
			return wantSet[strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/")]
		}, "run selection", func(done, total int64, peers int) {
			prog.Update(done, total, formatP2PModeLabel(peers, true))
		})
		prog.Finish(false)
		if err != nil {
			return "", err
		}
		torName := tor.Name()
		eng.Close()
		engClosed = true
		return torName, nil
	}
)

func pullSelectedFilesForRun(
	ctx context.Context,
	entry *catalog.Entry,
	apiBase, localDir string,
	selectedPaths []string,
	hfToken string,
	httpClient *http.Client,
	out io.Writer,
) error {
	wantSet := make(map[string]bool, len(selectedPaths))
	for _, p := range selectedPaths {
		wantSet[strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(p)), "/")] = true
	}

	// If repo is deleted/rescued upstream with active torrent, use P2P swarm selective pull
	// staged in a hidden temp directory inside absLocalDir (same filesystem/volume, works even
	// on mount roots or read-only parent directories) so .torrent.db / .pad artifacts never
	// pollute localDir and eng.Close() releases all file handles before moving files.
	if entry.HasTorrentBlob && catalog.IsRescuedUpstream(entry.UpstreamStatus) && httpClient == nil {
		absLocalDir, err := filepath.Abs(localDir)
		if err != nil {
			return fmt.Errorf("resolve model directory %s: %w", localDir, err)
		}
		if err := os.MkdirAll(absLocalDir, 0o755); err != nil {
			return fmt.Errorf("create model directory %s: %w", localDir, err)
		}
		if realLocalDir, rErr := filepath.EvalSymlinks(absLocalDir); rErr == nil && realLocalDir != "" {
			absLocalDir = filepath.Clean(realLocalDir)
		}
		stageDir, err := os.MkdirTemp(absLocalDir, ".openface-run-p2p-*")
		if err != nil {
			return fmt.Errorf("create P2P staging directory: %w", err)
		}
		defer os.RemoveAll(stageDir)

		var tBytes []byte
		metaClient := runP2PMetaHTTPClient
		if metaClient == nil {
			metaClient = &http.Client{Timeout: 30 * time.Second}
		}
		if r, _, gerr := mirror.GetWithFailover(ctx, metaClient, mirror.BuildCandidateList(apiBase, nil), fmt.Sprintf("/api/v1/torrents/%s.torrent", entry.Manifest.InfoHashV2)); gerr == nil {
			if r.StatusCode == http.StatusOK {
				raw, _ := io.ReadAll(io.LimitReader(r.Body, 32<<20))
				if _, gotV2, verr := torrentpack.VerifyTorrentInfoHashes(raw); verr == nil && strings.EqualFold(gotV2, entry.Manifest.InfoHashV2) {
					tBytes = raw
				}
			}
			r.Body.Close()
		}

		torName, err := runP2PSelectiveDownloadFn(ctx, stageDir, tBytes, entry, wantSet, out)
		if err != nil {
			return err
		}

		var nested string
		if torName != "" {
			if joined, jErr := safeJoinUnder(stageDir, torName); jErr == nil && joined != stageDir {
				nested = joined
			}
		}

		for _, rel := range selectedPaths {
			var src string
			if nested != "" {
				if cand, sErr := safeJoinUnder(nested, rel); sErr == nil {
					if fi, statErr := os.Lstat(cand); statErr == nil && fi.Mode().IsRegular() {
						src = cand
					}
				}
			}
			if src == "" {
				cand, sErr := safeJoinUnder(stageDir, rel)
				if sErr != nil {
					return fmt.Errorf("unsafe staged P2P path %q: %w", rel, sErr)
				}
				fi, statErr := os.Lstat(cand)
				if statErr != nil {
					return fmt.Errorf("staged P2P file missing for %q: %w", rel, statErr)
				}
				if !fi.Mode().IsRegular() {
					return fmt.Errorf("staged P2P file %q is not a regular file", rel)
				}
				src = cand
			}
			dst, dErr := safeJoinUnder(absLocalDir, rel)
			if dErr != nil {
				return fmt.Errorf("unsafe target path %q: %w", rel, dErr)
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return fmt.Errorf("create target parent for %q: %w", rel, err)
			}
			if err := os.Rename(src, dst); err != nil {
				return fmt.Errorf("move staged P2P file %q into %s: %w", rel, absLocalDir, err)
			}
		}
		return nil
	}

	hf := hfclient.NewClient(hfToken)
	allowLocal, allowedLocalOrigin, allowedLocalHost := catalogAllowsLocalOrigin(apiBase)
	allPull := buildManifestPullFiles(entry, entry.Manifest.RepoType, entry.Manifest.RepoID, hf, allowLocal, allowedLocalOrigin)
	var files []pullFile
	for _, pf := range allPull {
		norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(pf.path)), "/")
		if wantSet[norm] {
			files = append(files, pf)
		}
	}
	if len(files) == 0 {
		return errors.New("no pullable files matched selection")
	}
	fmt.Fprintf(out, "[openface] pulling %d verified file(s) -> %s\n", len(files), localDir)
	_, _, err := pullFilesHTTP(ctx, files, pullFilesHTTPOptions{
		DownloadDir:      localDir,
		Concurrency:      fastfetch.DefaultConcurrency,
		AuthToken:        hfToken,
		AllowLocal:       allowLocal,
		AllowedLocalHost: allowedLocalHost,
		HTTPClient:       httpClient,
		Out:              out,
	})
	return err
}
