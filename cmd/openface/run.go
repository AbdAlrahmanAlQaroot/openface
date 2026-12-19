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
	RepoID              string
	Family              string
	RepoType            string
	Subset              string
	APIURL              string
	OutDir              string
	VRAMGB              int
	Files               []string
	Quant               string
	StrataModel         string
	Runner              localrun.RunnerKind
	BinaryPath          string
	Port                int
	Host                string
	AllowUnsafeCode     bool
	NoMMProj            bool
	TrustedWitnesses    string
	AllowUnverified     bool
	DryRun              bool
	HFToken             string
	ContextSize         int
	GPULayers           int
	Threads             int
	OllamaModelName     string
	Seed                bool
	NoSeed              bool
	SeedHome            string
	SkipSeedDaemonStart bool // Test hook: register seed files without spawning external daemon
	CacheDir            string
	HTTPClient          *http.Client
	Network             resolvedNetworkConfig
	Stdin               io.Reader
	Out                 io.Writer
	ErrOut              io.Writer
}

// parseContextSize parses an explicit context window token count such as "262144", "256k",
// "128K", "64k", or "1m" into a positive integer token limit (empty / "0" returns 0).
func parseContextSize(raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	lower := strings.ToLower(s)
	mult := 1
	switch {
	case strings.HasSuffix(lower, "k"):
		mult = 1024
		lower = strings.TrimSpace(strings.TrimSuffix(lower, "k"))
	case strings.HasSuffix(lower, "m"):
		mult = 1024 * 1024
		lower = strings.TrimSpace(strings.TrimSuffix(lower, "m"))
	}
	if lower == "" {
		return 0, fmt.Errorf("invalid context size %q (expected integer like 262144 or shorthand like 256k)", raw)
	}
	n, err := strconv.Atoi(lower)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid context size %q (expected non-negative integer like 262144 or 256k)", raw)
	}
	if n == 0 && mult > 1 {
		return 0, fmt.Errorf("invalid context size %q", raw)
	}
	const maxContextTokens = 16 * 1024 * 1024
	if n > maxContextTokens/mult {
		return 0, fmt.Errorf("context size %q exceeds maximum allowed limit (%d)", raw, maxContextTokens)
	}
	return n * mult, nil
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	repoID := fs.String("repo", "", "Repository ID (e.g. Qwen/Qwen3-0.6B-GGUF)")
	family := fs.String("family", "", "Optional model family shorthand (e.g. qwen4-35b-a3b) resolved automatically to a verified catalog repo")
	var apiURL string
	fs.StringVar(&apiURL, "api", "https://openface.co", "OpenFace catalog API URL")
	fs.StringVar(&apiURL, "catalog", "https://openface.co", "Alias for --api")
	repoType := fs.String("type", "model", "Repository type (model)")
	subset := fs.String("subset", "", "Optional archive subset label")
	outDir := fs.String("out", "", "Local model directory (default ~/.openface/models/<org>--<repo>)")
	vramGB := fs.Int("vram", 0, "Target GPU/unified VRAM budget in GB (0 = auto-detect system memory)")
	var exactFiles multiStringFlag
	fs.Var(&exactFiles, "file", "Exact repo-relative file path to pull & run (repeatable)")
	var quant string
	fs.StringVar(&quant, "quant", "", "Quantization selector (e.g. Q4_K_M, IQ3_XXS, GSQ-RCO-IQ3_XXS, BF16)")
	modelAlias := fs.String("model", "", "Alias for --quant (also passed to Strata as --model when --runner strata is used)")
	runnerStr := fs.String("runner", string(localrun.RunnerAuto), "Local runner: auto|llama-server|llama-cli|strata|koboldcpp|mlx_lm|ollama|vllm|sglang")
	port := fs.Int("port", 0, "Loopback listen port (0 = auto-allocate free port)")
	host := fs.String("host", localrun.DefaultBindHost, "Loopback bind host (must be 127.0.0.1 or ::1)")
	allowUnsafeCode := fs.Bool("allow-unsafe-code", false, "Allow launching repositories containing .py code or legacy pickle weights (unsafe)")
	noMMProj := fs.Bool("no-mmproj", false, "Do not auto-include VLM mmproj*.gguf vision projector companion")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex)")
	allowUnverified := fs.Bool("allow-unverified", false, "Allow launching a manifest without a trusted Ed25519 witness signature (unsafe)")
	dryRun := fs.Bool("dry-run", false, "Inspect hardware fit, file selection, and launch plan without downloading or starting the runner")
	hfToken := fs.String("hf-token", os.Getenv("HF_TOKEN"), "Optional Hugging Face token for WebSeed fallback")
	var ctxSizeRaw string
	fs.StringVar(&ctxSizeRaw, "ctx-size", "", "Optional context window size (e.g. 8192, 64k, 262144, 256k)")
	fs.StringVar(&ctxSizeRaw, "context", "", "Alias for --ctx-size")
	gpuLayers := fs.Int("gpu-layers", 0, "Optional llama.cpp / koboldcpp GPU layers (--n-gpu-layers / --gpulayers)")
	threads := fs.Int("threads", 0, "Optional llama.cpp / koboldcpp CPU threads (--threads)")
	ollamaName := fs.String("ollama-name", "", "Optional Ollama model name when using --runner ollama")
	forceSeed := fs.Bool("seed", false, "Share the downloaded verified weights back on the OpenFace P2P swarm with 0 extra disk")
	noSeed := fs.Bool("no-seed", false, "Do not register downloaded weights for background seeding even if `openface seed on` is enabled")
	nf := bindNetworkFlags(fs)
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	if *forceSeed && *noSeed {
		return fmt.Errorf("--seed and --no-seed are mutually exclusive")
	}
	netCfg, netErr := nf.resolveNetworkConfig()
	if netErr != nil {
		return netErr
	}

	ctxSize, err := parseContextSize(ctxSizeRaw)
	if err != nil {
		return err
	}

	effQuant := strings.TrimSpace(quant)
	if mAlias := strings.TrimSpace(*modelAlias); mAlias != "" {
		if effQuant != "" && !strings.EqualFold(effQuant, mAlias) {
			return fmt.Errorf("--quant (%q) and --model (%q) conflict; specify only one", effQuant, mAlias)
		}
		effQuant = mAlias
	}

	targetRepo := strings.TrimSpace(*repoID)
	targetFamily := strings.TrimSpace(*family)
	if targetRepo == "" && fs.NArg() > 0 {
		targetRepo = strings.TrimSpace(fs.Arg(0))
	}
	if targetRepo == "" && targetFamily == "" {
		return fmt.Errorf("usage: openface run <org/model> | --family <name> [--quant/--model <quant>] [--vram <GB>] [--context 256k] [--runner auto|llama-server|strata|koboldcpp|mlx_lm|vllm|sglang|ollama|llama-cli] [--seed] [--dry-run]")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return runVerifiedLocalModel(ctx, runCommandOptions{
		RepoID:           targetRepo,
		Family:           targetFamily,
		RepoType:         *repoType,
		Subset:           *subset,
		APIURL:           apiURL,
		OutDir:           *outDir,
		VRAMGB:           *vramGB,
		Files:            exactFiles,
		Quant:            effQuant,
		StrataModel:      strings.TrimSpace(*modelAlias),
		Runner:           localrun.RunnerKind(strings.ToLower(strings.TrimSpace(*runnerStr))),
		Port:             *port,
		Host:             *host,
		AllowUnsafeCode:  *allowUnsafeCode,
		NoMMProj:         *noMMProj,
		TrustedWitnesses: *trustedWitnesses,
		AllowUnverified:  *allowUnverified,
		DryRun:           *dryRun,
		HFToken:          *hfToken,
		ContextSize:      ctxSize,
		GPULayers:        *gpuLayers,
		Threads:          *threads,
		OllamaModelName:  *ollamaName,
		Seed:             *forceSeed,
		NoSeed:           *noSeed,
		Network:          netCfg,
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
	if byKind[localrun.RunnerLlamaServer] || byKind[localrun.RunnerStrata] || byKind[localrun.RunnerKoboldCPP] {
		return false
	}
	if localrun.IsMLXManifest(m) && runCurrentGOOS == "darwin" && runCurrentGOARCH == "arm64" {
		if byKind[localrun.RunnerMLXLM] || byKind[localrun.RunnerVLLM] || byKind[localrun.RunnerSGLang] {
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
		localrun.RunnerStrata,
		localrun.RunnerKoboldCPP,
		localrun.RunnerMLXLM,
		localrun.RunnerOllama,
		localrun.RunnerVLLM,
		localrun.RunnerSGLang:
		return kind, nil
	default:
		return "", fmt.Errorf("invalid --runner %q (expected auto, llama-server, llama-cli, strata, koboldcpp, mlx_lm, ollama, vllm, or sglang)", kind)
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

	if opts.Seed && opts.NoSeed {
		return fmt.Errorf("--seed and --no-seed are mutually exclusive")
	}
	repoTarget := strings.TrimSpace(opts.RepoID)
	familyTarget := strings.TrimSpace(opts.Family)
	if repoTarget == "" && familyTarget == "" {
		return fmt.Errorf("repository ID or --family is required")
	}
	if repoTarget != "" {
		if err := validateRepoID(repoTarget); err != nil {
			return err
		}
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

	catalogClient := opts.HTTPClient
	if catalogClient == nil && strings.TrimSpace(opts.Network.Proxies.Catalog) != "" {
		var cErr error
		catalogClient, cErr = opts.Network.catalogHTTPClient(30*time.Second, apiBase)
		if cErr != nil {
			return cErr
		}
	}

	// 1. Fetch & cryptographically witness-verify manifest (or resolve --family shorthand
	// to the best verified matching repository in the OpenFace catalog / snapshot cache).
	var entry *catalog.Entry
	var winnerAPI string
	if repoTarget != "" {
		entry, winnerAPI, err = fetchVerifiedEntryForRun(ctx, apiBase, repoType, repoTarget, opts.Subset, opts.TrustedWitnesses, opts.AllowUnverified, opts.CacheDir, catalogClient, errOut)
		// If a 1-segment positional shorthand (e.g. "qwen4-35b-a3b") isn't an exact repo ID,
		// automatically fall back to family resolution so both exact 1-segment HF repos ("gpt2")
		// and friendly model family names work seamlessly.
		if err != nil && !strings.Contains(repoTarget, "/") && errors.Is(err, errCatalogNotFound) && familyTarget == "" {
			if famEntry, famWin, famErr := resolveFamilyEntryForRun(ctx, apiBase, repoType, repoTarget, opts.Quant, runnerKind, opts.VRAMGB, opts.TrustedWitnesses, opts.AllowUnverified, opts.CacheDir, catalogClient, errOut); famErr == nil && famEntry != nil {
				entry = famEntry
				winnerAPI = famWin
				err = nil
				familyTarget = repoTarget
				fmt.Fprintf(out, "[openface] resolved family %q -> %s @ %s\n", repoTarget, entry.Manifest.RepoID, entry.Manifest.Revision[:min(12, len(entry.Manifest.Revision))])
			}
		}
	} else {
		entry, winnerAPI, err = resolveFamilyEntryForRun(ctx, apiBase, repoType, familyTarget, opts.Quant, runnerKind, opts.VRAMGB, opts.TrustedWitnesses, opts.AllowUnverified, opts.CacheDir, catalogClient, errOut)
		if err == nil && entry != nil {
			fmt.Fprintf(out, "[openface] resolved family %q -> %s @ %s\n", familyTarget, entry.Manifest.RepoID, entry.Manifest.Revision[:min(12, len(entry.Manifest.Revision))])
		}
	}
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
		if err := validateRepoID(m.RepoID); err != nil {
			return fmt.Errorf("invalid manifest repo_id %q: %w", m.RepoID, err)
		}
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
		if opts.ContextSize > 0 {
			fmt.Fprintf(out, "  Context size  : %d tokens\n", opts.ContextSize)
		}
		seedHome := strings.TrimSpace(opts.SeedHome)
		if seedHome == "" {
			seedHome = defaultSeedHome()
		}
		seedMode := "off (pass --seed or run `openface seed on` to share on P2P swarm)"
		if opts.NoSeed {
			seedMode = "disabled (--no-seed)"
		} else if opts.Seed || loadSeedConfig(seedHome).Enabled {
			seedMode = "enabled (zero-copy P2P swarm sharing after SHA-256 verification)"
		}
		fmt.Fprintf(out, "  Swarm sharing : %s\n", seedMode)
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
		if err := pullSelectedFilesForRunWithNetwork(ctx, entry, apiBase, localDir, missingFiles, opts.HFToken, opts.HTTPClient, opts.Network, out); err != nil {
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
		StrataFamily:    strings.TrimSpace(familyTarget),
		StrataModel:     strings.TrimSpace(opts.StrataModel),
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
				maybeRegisterRunForSeedingWithNetwork(ctx, opts.SeedHome, apiBase, entry, localDir, selectedFiles, opts.Seed, opts.NoSeed, opts.SkipSeedDaemonStart, opts.Network, out, errOut)
			}
		}
		return err
	}
	if !opts.AllowUnverified {
		if pErr := persistVerifiedRunManifest(localDir, m); pErr != nil {
			fmt.Fprintf(errOut, "[openface] warning: could not save local manifest in %s: %v\n", localDir, pErr)
		}
		maybeRegisterRunForSeedingWithNetwork(ctx, opts.SeedHome, apiBase, entry, localDir, selectedFiles, opts.Seed, opts.NoSeed, opts.SkipSeedDaemonStart, opts.Network, out, errOut)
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

	// Case 2: explicit --quant / --model selector
	if q := strings.TrimSpace(quantSelector); q != "" {
		opt := matchQuantOptionForRepo(rec.Options, m.RepoID, q)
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
	return matchQuantOptionForRepo(options, "", selector)
}

func splitSelectorTokens(s string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(strings.ToUpper(strings.TrimSpace(s)), func(r rune) bool {
		return r == '-' || r == '/' || r == ' ' || r == ','
	}) {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func matchQuantOptionForRepo(options []hwfit.QuantOption, repoID, selector string) *hwfit.QuantOption {
	want := strings.ToUpper(strings.TrimSpace(selector))
	if want == "" {
		return nil
	}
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
	// 3. Compound token match (e.g. "GSQ-RCO-IQ3_XXS" matching repo "...-GSQ-RCO-GGUF" + file "...-IQ3_XXS-GSQ-....gguf").
	// Every selector token must match repoID+label+filename, and at least one token must match the option's label or filename directly.
	tokens := splitSelectorTokens(want)
	if len(tokens) < 2 {
		return nil
	}
	repoUpper := strings.ToUpper(repoID)
	bestIdx := -1
	bestScore := -1
	for i := range options {
		lblUpper := strings.ToUpper(strings.TrimSpace(options[i].Label))
		baseUpper := strings.ToUpper(path.Base(options[i].Path))
		combined := repoUpper + " " + lblUpper + " " + baseUpper

		allFound := true
		directHits := 0
		exactLabelHit := false
		for _, tok := range tokens {
			if !strings.Contains(combined, tok) {
				allFound = false
				break
			}
			if lblUpper == tok {
				exactLabelHit = true
				directHits += 3
			} else if strings.Contains(lblUpper, tok) || strings.Contains(baseUpper, tok) {
				directHits++
			}
		}
		if !allFound || directHits == 0 {
			continue
		}
		score := directHits * 10
		if exactLabelHit {
			score += 50
		}
		if score > bestScore || (score == bestScore && bestIdx >= 0 && options[i].Path < options[bestIdx].Path) {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx >= 0 {
		cp := options[bestIdx]
		return &cp
	}
	return nil
}

func maybeRegisterRunForSeeding(
	ctx context.Context,
	seedHomeOverride, apiBase string,
	entry *catalog.Entry,
	localDir string,
	selectedFiles []string,
	forceSeed, noSeed, skipDaemonStart bool,
	out, warnOut io.Writer,
) {
	maybeRegisterRunForSeedingWithNetwork(ctx, seedHomeOverride, apiBase, entry, localDir, selectedFiles, forceSeed, noSeed, skipDaemonStart, resolvedNetworkConfig{}, out, warnOut)
}

func maybeRegisterRunForSeedingWithNetwork(
	ctx context.Context,
	seedHomeOverride, apiBase string,
	entry *catalog.Entry,
	localDir string,
	selectedFiles []string,
	forceSeed, noSeed, skipDaemonStart bool,
	netCfg resolvedNetworkConfig,
	out, warnOut io.Writer,
) {
	if noSeed || entry == nil || !entry.HasTorrentBlob || len(entry.Manifest.Files) == 0 {
		if forceSeed && !noSeed && (entry == nil || !entry.HasTorrentBlob) && warnOut != nil {
			fmt.Fprintf(warnOut, "[openface] note: --seed skipped because this repository has no verified canonical .torrent archive.\n")
		}
		return
	}
	home := strings.TrimSpace(seedHomeOverride)
	if home == "" {
		home = defaultSeedHome()
	}
	cfg := loadSeedConfig(home)
	shouldSeed := forceSeed || cfg.Enabled
	if !shouldSeed {
		if out != nil {
			fmt.Fprintf(out, "[openface] tip: pass --seed (or run `openface seed on`) to share these verified weights on the P2P swarm with 0 extra disk.\n")
		}
		return
	}
	if allowed, reason := seedPolicyAllowsEntry(cfg, entry.Manifest.RepoType, entry.Manifest.RepoID, home, seedAvailableDiskBytesFn); !allowed {
		if warnOut != nil {
			fmt.Fprintf(warnOut, "[openface] background seed handoff skipped for %s: %s\n", entry.Manifest.RepoID, reason)
		}
		return
	}
	if forceSeed && !cfg.Enabled {
		cfg.Enabled = true
		cfg.Prompted = true
		cfg.CatalogAPI = strings.TrimRight(apiBase, "/")
		if cfg.MaxUploadBytesPerS == 0 {
			cfg.MaxUploadBytesPerS = defaultPullSeedUploadCap
		}
		applyResolvedNetworkToSeedConfigIfUnset(&cfg, netCfg)
		_ = saveSeedConfig(home, cfg)
	}

	nonEmptyMatched, nonEmptyTotal, covered := computeCoveredSlicesForPull(entry.Manifest.Files, selectedFiles)
	isFull := nonEmptyTotal > 0 && nonEmptyMatched >= nonEmptyTotal
	var regErr error
	if isFull {
		regErr = registerPulledRepoForSeeding(ctx, home, apiBase, entry, localDir)
	} else {
		if nonEmptyMatched == 0 {
			return
		}
		regErr = registerPartialPulledRepoForSeeding(ctx, home, apiBase, entry, localDir, selectedFiles, covered)
	}
	if regErr != nil {
		if warnOut != nil {
			fmt.Fprintf(warnOut, "[openface] background seed handoff skipped: %v\n", regErr)
		}
		return
	}
	if skipDaemonStart {
		if out != nil {
			fmt.Fprintf(out, "[openface] registered %s for zero-copy P2P swarm sharing (%d/%d verified files)\n",
				entry.Manifest.RepoID, nonEmptyMatched, nonEmptyTotal)
		}
		return
	}
	pid, err := ensureSeedDaemonRunning(home, "", false)
	if err != nil {
		if warnOut != nil {
			fmt.Fprintf(warnOut, "[openface] registered %s for seeding, but could not start background daemon: %v\n", entry.Manifest.RepoID, err)
		}
		return
	}
	if out != nil {
		if isFull {
			fmt.Fprintf(out, "[openface] background seeding active for %s (0 extra disk, pid=%d; stop anytime: openface seed off)\n",
				entry.Manifest.RepoID, pid)
		} else if len(covered) > 0 {
			fmt.Fprintf(out, "[openface] background slice seeding active for %s (%d/%d verified files, %d slice(s), 0 extra disk, pid=%d; stop anytime: openface seed off)\n",
				entry.Manifest.RepoID, nonEmptyMatched, nonEmptyTotal, len(covered), pid)
		} else {
			fmt.Fprintf(out, "[openface] background partial seeding active for %s (%d/%d verified files, 0 extra disk, pid=%d; stop anytime: openface seed off)\n",
				entry.Manifest.RepoID, nonEmptyMatched, nonEmptyTotal, pid)
		}
	}
}

func resolveFamilyEntryForRun(
	ctx context.Context,
	apiBase, repoType, family, quantSelector string,
	runnerKind localrun.RunnerKind,
	vramGB int,
	trustedWitnesses string,
	allowUnverified bool,
	cacheDir string,
	httpClient *http.Client,
	warnOut io.Writer,
) (*catalog.Entry, string, error) {
	fam := strings.TrimSpace(family)
	if fam == "" {
		return nil, apiBase, fmt.Errorf("empty --family query")
	}
	famTokens := splitSelectorTokens(strings.ReplaceAll(fam, "_", "-"))
	if len(famTokens) == 0 {
		return nil, apiBase, fmt.Errorf("invalid --family %q", family)
	}

	client := httpClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	candidates := mirror.BuildCandidateList(apiBase, nil)
	searchPath := fmt.Sprintf("/api/v1/repos?q=%s&type=%s&limit=50", url.QueryEscape(fam), url.QueryEscape(repoType))

	var items []catalog.Entry
	winner := apiBase
	if resp, win, err := mirror.GetWithFailover(ctx, client, candidates, searchPath); err == nil {
		if resp.StatusCode == http.StatusOK {
			var page struct {
				Items []catalog.Entry `json:"items"`
			}
			if json.NewDecoder(io.LimitReader(resp.Body, 48<<20)).Decode(&page) == nil {
				items = page.Items
				if win != "" {
					winner = win
				}
			}
		}
		resp.Body.Close()
	}

	// Fallback to local verified snapshot cache when offline or search returned nothing.
	if len(items) == 0 {
		if entries, _, snapErr := snapshotcache.Load(ctx, snapshotcache.Options{
			APIURL:              apiBase,
			CacheDir:            cacheDir,
			OfflineOnly:         true,
			TrustedWitnessesCSV: trustedWitnesses,
			AllowUnverified:     allowUnverified,
			Client:              client,
		}); snapErr == nil {
			for _, e := range entries {
				if e.Manifest.RepoType != "" && !strings.EqualFold(e.Manifest.RepoType, repoType) {
					continue
				}
				items = append(items, e)
			}
		}
	}

	effVRAM := vramGB
	if effVRAM <= 0 {
		effVRAM = 16
	}
	installed := localrun.DetectInstalledRunners()
	hasRunner := make(map[localrun.RunnerKind]bool, len(installed))
	for _, r := range installed {
		if r.Available {
			hasRunner[r.Kind] = true
		}
	}
	quantTokens := splitSelectorTokens(quantSelector)
	wantGGUFHint := strings.Contains(strings.ToUpper(quantSelector), "GGUF")
	for _, qt := range quantTokens {
		if strings.HasPrefix(qt, "Q") || strings.HasPrefix(qt, "IQ") || strings.HasPrefix(qt, "UD") || qt == "GSQ" || qt == "RCO" || qt == "MXFP4" {
			wantGGUFHint = true
			break
		}
	}

	var bestEntry *catalog.Entry
	bestScore := -1_000_000
	var matchedFamilyRepos []string
	for i := range items {
		e := items[i]
		if len(e.Manifest.Files) == 0 {
			continue
		}
		if validateRepoID(e.Manifest.RepoID) != nil {
			continue
		}
		// Match family tokens strictly against witness-signed manifest fields (never unsigned Entry.BaseModel).
		signedOnly := catalog.Entry{Manifest: e.Manifest}
		repoUpper := strings.ToUpper(e.Manifest.RepoID)
		famKeyUpper := strings.ToUpper(catalog.NormalizeModelFamily(&signedOnly))
		combined := repoUpper + " " + famKeyUpper
		allFam := true
		for _, tok := range famTokens {
			if !strings.Contains(combined, tok) {
				allFam = false
				break
			}
		}
		if !allFam {
			continue
		}
		if err := verifyEntryWitness(&e, repoType, e.Manifest.RepoID, e.Manifest.Subset, winner, trustedWitnesses, allowUnverified, io.Discard); err != nil {
			continue
		}
		matchedFamilyRepos = append(matchedFamilyRepos, e.Manifest.RepoID)

		rec := hwfit.RecommendForManifest(&e.Manifest, effVRAM)
		hasGGUF := false
		for _, o := range rec.Options {
			if o.Format == "gguf" {
				hasGGUF = true
				break
			}
		}
		isStrata := localrun.IsStrataManifest(&e.Manifest)
		isMLX := localrun.IsMLXManifest(&e.Manifest)

		score := 0
		if strings.TrimSpace(quantSelector) != "" {
			if opt := matchQuantOptionForRepo(rec.Options, e.Manifest.RepoID, quantSelector); opt != nil {
				score += 1000
			} else {
				score -= 500
			}
			for _, qt := range quantTokens {
				if strings.Contains(repoUpper, qt) {
					score += 250
				}
			}
		}

		switch runnerKind {
		case localrun.RunnerStrata:
			if isStrata {
				score += 400
			} else if hasGGUF {
				score += 350
			} else {
				score -= 300
			}
		case localrun.RunnerLlamaServer, localrun.RunnerLlamaCLI, localrun.RunnerKoboldCPP, localrun.RunnerOllama:
			if hasGGUF {
				score += 400
			} else {
				score -= 400
			}
		case localrun.RunnerMLXLM:
			if isMLX {
				score += 400
			} else {
				score -= 300
			}
		case localrun.RunnerVLLM, localrun.RunnerSGLang:
			if !hasGGUF && !isStrata {
				score += 350
			} else {
				score -= 300
			}
		default: // RunnerAuto
			switch {
			case wantGGUFHint && hasGGUF:
				score += 350
			case isMLX && runCurrentGOOS == "darwin" && runCurrentGOARCH == "arm64" && hasRunner[localrun.RunnerMLXLM] && !wantGGUFHint:
				score += 320
			case hasGGUF && (hasRunner[localrun.RunnerLlamaServer] || hasRunner[localrun.RunnerStrata] || hasRunner[localrun.RunnerKoboldCPP] || hasRunner[localrun.RunnerLlamaCLI] || hasRunner[localrun.RunnerOllama]):
				score += 300
			case isStrata && hasRunner[localrun.RunnerStrata]:
				score += 300
			case !hasGGUF && (hasRunner[localrun.RunnerVLLM] || hasRunner[localrun.RunnerSGLang]):
				score += 260
			case hasGGUF:
				score += 200
			}
		}

		if catalog.IsOfficialOrg(e.Manifest.RepoID) {
			score += 150
		}
		sec := manifest.EffectiveSecurity(e.Manifest)
		if !sec.HasPickleFiles && !sec.HasPythonCode {
			score += 80
		}
		if e.SeederCount > 0 {
			score += min(e.SeederCount, 50)
		}
		if e.HasTorrentBlob {
			score += 20
		}

		if bestEntry == nil || score > bestScore || (score == bestScore && e.Manifest.RepoID < bestEntry.Manifest.RepoID) {
			cp := e
			bestEntry = &cp
			bestScore = score
		}
	}

	if bestEntry == nil {
		return nil, winner, &exitCodeError{
			code: exitCodeCatalogNotFound,
			err:  fmt.Errorf("%w for family %q (try `openface search %s` or pass an explicit <org/repo>)", errCatalogNotFound, fam, fam),
		}
	}
	if strings.TrimSpace(quantSelector) != "" {
		rec := hwfit.RecommendForManifest(&bestEntry.Manifest, effVRAM)
		if matchQuantOptionForRepo(rec.Options, bestEntry.Manifest.RepoID, quantSelector) == nil {
			sort.Strings(matchedFamilyRepos)
			if len(matchedFamilyRepos) > 5 {
				matchedFamilyRepos = matchedFamilyRepos[:5]
			}
			return nil, winner, fmt.Errorf("no verified repo in family %q contains quant %q (matched repos: %s)", fam, quantSelector, strings.Join(matchedFamilyRepos, ", "))
		}
	}
	return bestEntry, winner, nil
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

type runNetworkCtxKey struct{}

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
		p2pCfg := p2p.Config{DataDir: stageDir, Seed: false}
		if netCfg, ok := ctx.Value(runNetworkCtxKey{}).(resolvedNetworkConfig); ok {
			netCfg.applyToP2PConfig(&p2pCfg)
		}
		eng, err := p2p.NewEngine(p2pCfg)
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
		magnetURI := strings.TrimSpace(entry.Manifest.MagnetURI)
		if magnetURI == "" && (entry.Manifest.InfoHashV1 != "" || entry.Manifest.InfoHashV2 != "") {
			canonName := torrentpack.CanonicalSubsetName(entry.Manifest.RepoID, entry.Manifest.Subset, entry.Manifest.Revision)
			tr := entry.Manifest.Trackers
			if len(tr) == 0 {
				tr = torrentpack.DefaultTrackers
			}
			ihV2ForMagnet := entry.Manifest.InfoHashV2
			if entry.Manifest.InfoHashV1 != "" && ((len(tBytes) > 0 && torrentpack.IsPureV1Torrent(tBytes)) || catalog.IsBitTorrentNativeEntry(entry)) {
				ihV2ForMagnet = ""
			}
			magnetURI = torrentpack.BuildMagnetURI(entry.Manifest.InfoHashV1, ihV2ForMagnet, canonName, tr, nil)
		}
		tor, err := eng.DownloadRepoMatching(ctx, tBytes, magnetURI, func(rel string) bool {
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
	return pullSelectedFilesForRunWithNetwork(ctx, entry, apiBase, localDir, selectedPaths, hfToken, httpClient, resolvedNetworkConfig{}, out)
}

func pullSelectedFilesForRunWithNetwork(
	ctx context.Context,
	entry *catalog.Entry,
	apiBase, localDir string,
	selectedPaths []string,
	hfToken string,
	httpClient *http.Client,
	netCfg resolvedNetworkConfig,
	out io.Writer,
) error {
	wantSet := make(map[string]bool, len(selectedPaths))
	for _, p := range selectedPaths {
		wantSet[strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(p)), "/")] = true
	}

	// If repo is deleted/rescued upstream, BitTorrent-native, or has no HTTP WebSeeds
	// with an active torrent, use P2P swarm selective pull staged in a hidden temp directory
	// inside absLocalDir (same filesystem/volume, works even on mount roots or read-only
	// parent directories) so .torrent.db / .pad artifacts never pollute localDir and
	// eng.Close() releases all file handles before moving files.
	if entry.HasTorrentBlob && (catalog.IsRescuedUpstream(entry.UpstreamStatus) || catalog.IsBitTorrentNativeEntry(entry) || len(entry.Manifest.WebSeeds) == 0) && httpClient == nil {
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
			var mcErr error
			metaClient, mcErr = netCfg.catalogHTTPClient(30*time.Second, apiBase)
			if mcErr != nil {
				return mcErr
			}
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

		p2pCtx := context.WithValue(ctx, runNetworkCtxKey{}, netCfg)
		torName, err := runP2PSelectiveDownloadFn(p2pCtx, stageDir, tBytes, entry, wantSet, out)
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
	allPull := buildManifestPullFilesWithOptions(entry, entry.Manifest.RepoType, entry.Manifest.RepoID, hf, allowLocal, allowedLocalOrigin, netCfg.HFMirrors, netCfg.Proxies.WebSeed)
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
		ProxyURL:         netCfg.Proxies.WebSeed,
		HFMirrors:        netCfg.HFMirrors,
		HTTPClient:       httpClient,
		Out:              out,
	})
	return err
}
