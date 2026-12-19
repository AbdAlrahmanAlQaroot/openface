package localui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/hwfit"
	"github.com/openface-ai/openface/pkg/localmodels"
	"github.com/openface-ai/openface/pkg/localrun"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/seeder"
)

const (
	maxConcurrentRunners  = 4
	runMaxLogLines        = 100
	natCacheTTL           = 2 * time.Minute
	natFastWaitWindow     = 150 * time.Millisecond
	natProbeBudget        = 2200 * time.Millisecond
	maxManifestFileBytes  = 4 << 20
	maxSeedPinEntries     = 50
	maxSeedOrgEntries     = 25
)

var (
	validPinEntryRe    = regexp.MustCompile(`^(?:(?:model|dataset)/)?[A-Za-z0-9][A-Za-z0-9._-]{0,127}(?:/[A-Za-z0-9][A-Za-z0-9._-]{0,127})?$`)
	validOrgTokenRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)
	validRateCapRe     = regexp.MustCompile(`^(?i)(0|unlimited|[1-9][0-9]{0,5}(?:\.[0-9]{1,2})?(B|KB|KIB|MB|MIB|GB|GIB|TB|TIB)?(?:/s)?)$`)
	validMinFreeDiskRe = regexp.MustCompile(`^(?i)(0|[1-9][0-9]{0,5}(?:\.[0-9]{1,2})?(B|KB|KIB|MB|MIB|GB|GIB|TB|TIB)?)$`)

	// Telemetry line parsers for live P2P vs WebSeed speed split & resumed bytes on pull jobs.
	reP2PSpeedSplit     = regexp.MustCompile(`(?i)\bp2p\s*[:=]\s*([0-9]+(?:\.[0-9]+)?)\s*([KMGT]?i?B)/s`)
	reWebSeedSpeedSplit = regexp.MustCompile(`(?i)\bwebseed\s*[:=]\s*([0-9]+(?:\.[0-9]+)?)\s*([KMGT]?i?B)/s`)
	rePeerCountParen    = regexp.MustCompile(`(?i)\b(\d+)\s+peers?\b`)
	rePeerCountKV       = regexp.MustCompile(`(?i)\bpeers\s*[:=]\s*(\d+)\b`)
	reGenericRate       = regexp.MustCompile(`(?i)\|\s*([0-9]+(?:\.[0-9]+)?)\s*([KMGT]?i?B)/s`)
	reResumedHuman      = regexp.MustCompile(`(?i)\b(?:resumed|reused)(?:\s+bytes)?\s*[:=]?\s*([0-9]+(?:\.[0-9]+)?)\s*([KMGT]?i?B)\b`)
	reResumedRawBytes   = regexp.MustCompile(`(?i)\bresumed_bytes\s*[:=]\s*(\d+)\b`)
)

type natProbeFlight struct {
	done chan struct{}
	res  p2p.NATStatus
}

// --- Feature 1: Run Locally (/api/run/start, /api/run/stop, /api/run/status) ---

type runStartRequest struct {
	RepoID          string   `json:"repo_id"`
	RepoType        string   `json:"repo_type,omitempty"`
	Subset          string   `json:"subset,omitempty"`
	LocalDir        string   `json:"local_dir"`
	SelectedPaths   []string `json:"selected_paths,omitempty"`
	Runner          string   `json:"runner,omitempty"`
	BindHost        string   `json:"bind_host,omitempty"`
	Port            int      `json:"port,omitempty"`
	AllowUnsafeCode bool     `json:"allow_unsafe_code"`
	IncludeMMProj   *bool    `json:"include_mmproj,omitempty"`
	ContextSize     int      `json:"context_size,omitempty"`
	GPULayers       int      `json:"gpu_layers,omitempty"`
	Threads         int      `json:"threads,omitempty"`
	OllamaModelName string   `json:"ollama_model_name,omitempty"`
}

func (s *Server) detectInstalledRunners() []localrun.RunnerInfo {
	if s.detectRunnersFn != nil {
		out := s.detectRunnersFn()
		if out == nil {
			return []localrun.RunnerInfo{}
		}
		return out
	}
	out := localrun.DetectInstalledRunners()
	if out == nil {
		return []localrun.RunnerInfo{}
	}
	return out
}

func (s *Server) detectSystemMemoryGB() int {
	if s.hwMemGBFn != nil {
		return s.hwMemGBFn()
	}
	return hwfit.DetectSystemMemoryGB()
}

func (s *Server) handleRunStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req runStartRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}

	bindHost, err := localrun.ValidateBindHost(req.BindHost)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if req.Port < 0 || req.Port > 65535 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "port must be between 0 and 65535"})
		return
	}

	runnerKind := localrun.RunnerKind(strings.TrimSpace(req.Runner))
	if runnerKind == "" {
		runnerKind = localrun.RunnerAuto
	}
	switch runnerKind {
	case localrun.RunnerAuto, localrun.RunnerLlamaServer, localrun.RunnerLlamaCLI,
		localrun.RunnerStrata, localrun.RunnerKoboldCPP,
		localrun.RunnerMLXLM, localrun.RunnerOllama, localrun.RunnerVLLM, localrun.RunnerSGLang:
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("unsupported runner %q", req.Runner)})
		return
	}

	if req.ContextSize < 0 || req.ContextSize > 2_000_000 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid context_size"})
		return
	}
	if req.GPULayers < -1 || req.GPULayers > 4096 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "gpu_layers must be between -1 and 4096"})
		return
	}
	if req.Threads < 0 || req.Threads > 1024 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid threads"})
		return
	}
	if on := strings.TrimSpace(req.OllamaModelName); on != "" {
		if !validOllamaName.MatchString(on) || strings.Contains(on, "..") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid ollama_model_name"})
			return
		}
	}

	localDir, ok := cleanLocalFilePath(req.LocalDir)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid local_dir path"})
		return
	}
	localDir, err = resolveModelLaunchDir(localDir)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	repoType := strings.TrimSpace(req.RepoType)
	if repoType == "" {
		repoType = "model"
	}
	if repoType != "model" && repoType != "dataset" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "repo_type must be model or dataset"})
		return
	}
	repoID := strings.TrimSpace(req.RepoID)
	if repoID != "" && !isValidRepoID(repoID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid repo_id (expected repo or org/repo)"})
		return
	}
	subset := strings.TrimSpace(req.Subset)
	if subset != "" && (!validSubsetRe.MatchString(subset) || strings.Contains(subset, "..")) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid subset label"})
		return
	}

	selectedPaths := make([]string, 0, len(req.SelectedPaths))
	for _, raw := range req.SelectedPaths {
		p := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(raw)), "/")
		if p == "" || len(p) > 256 || strings.Contains(p, "..") || strings.ContainsAny(p, "\\\x00\r\n:") || strings.HasPrefix(p, "-") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("invalid selected_path %q", raw)})
			return
		}
		selectedPaths = append(selectedPaths, p)
	}

	// Enforce bounded concurrency for managed local inference servers atomically
	// BEFORE manifest fetch/launch so concurrent POSTs cannot bypass maxConcurrentRunners.
	s.runStartMu.Lock()
	activeRunners := 0
	for _, st := range s.runMgr.Status() {
		if st.State == localrun.StateRunning || st.State == localrun.StateStarting {
			activeRunners++
		}
	}
	if activeRunners+s.inFlightStarts >= maxConcurrentRunners {
		total := activeRunners + s.inFlightStarts
		s.runStartMu.Unlock()
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"error": fmt.Sprintf("too many active local inference servers (%d running or starting); stop one first", total),
		})
		return
	}
	s.inFlightStarts++
	s.runStartMu.Unlock()
	releasedStartSlot := false
	releaseStartSlot := func() {
		s.runStartMu.Lock()
		if !releasedStartSlot {
			s.inFlightStarts--
			releasedStartSlot = true
		}
		s.runStartMu.Unlock()
	}
	defer releaseStartSlot()

	// Load and cryptographically verify the model's manifest (local *.manifest.json / *.manifest.v1.json or catalog API).
	m, err := s.resolveVerifiedManifestForLaunch(r.Context(), localDir, repoType, repoID, subset)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	// Auto-select present on-disk GGUF quant set for partial/single-quant GGUF directories
	// when SelectedPaths was omitted for a non-whole-dir launch, and handle VLM mmproj
	// companions without mutating m.Files (so whole-dir runners never reject manifested mmproj files).
	includeMMProj := req.IncludeMMProj == nil || *req.IncludeMMProj
	isWholeDir := runnerKind == localrun.RunnerVLLM || runnerKind == localrun.RunnerMLXLM || runnerKind == localrun.RunnerSGLang
	if len(selectedPaths) == 0 && !isWholeDir {
		selectedPaths = selectPresentGGUFPathsForLaunch(m, localDir, s.detectSystemMemoryGB(), includeMMProj)
	}
	if includeMMProj {
		if len(selectedPaths) > 0 {
			selectedPaths = expandPresentVLMCompanionsForLaunch(m, localDir, selectedPaths, s.detectSystemMemoryGB())
		}
	} else if len(selectedPaths) > 0 {
		filteredSel := make([]string, 0, len(selectedPaths))
		for _, p := range selectedPaths {
			if hwfit.IsMMProjPath(p) {
				continue
			}
			filteredSel = append(filteredSel, p)
		}
		selectedPaths = filteredSel
	}

	// Explicit supply-chain safety gate before hashing/launching: refuse pickle or custom Python code
	// unless user explicitly confirmed allow_unsafe_code=true (or launch is strictly GGUF-only on a
	// native GGUF runner with no unsafe files present in localDir).
	if err := localrun.SecurityCheckForSelection(m, selectedPaths, runnerKind, req.AllowUnsafeCode); err != nil {
		sec := manifest.EffectiveSecurity(*m)
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error":                  err.Error(),
			"requires_unsafe_opt_in": true,
			"has_pickle_files":       sec.HasPickleFiles,
			"has_python_code":        sec.HasPythonCode,
			"pickle_files":           sec.PickleFiles,
			"python_files":           sec.PythonFiles,
		})
		return
	}

	// s.runMgr.Start owns the single authoritative parallel SHA-256 verification + launch pass,
	// including post-runner-resolution ephemeral loopback port allocation (preserving Ollama's 11434).
	proc, err := s.runMgr.Start(s.baseCtx, localrun.LaunchOptions{
		Manifest:        m,
		LocalDir:        localDir,
		SelectedPaths:   selectedPaths,
		Runner:          runnerKind,
		BinaryPath:      s.runBinOverride,
		BindHost:        bindHost,
		Port:            req.Port,
		AllowUnsafeCode: req.AllowUnsafeCode,
		NoMMProj:        !includeMMProj,
		ContextSize:     req.ContextSize,
		GPULayers:       req.GPULayers,
		Threads:         req.Threads,
		OllamaModelName: strings.TrimSpace(req.OllamaModelName),
		MaxLogLines:     runMaxLogLines,
	})
	releaseStartSlot()
	if err != nil {
		switch {
		case errors.Is(err, localrun.ErrUnsafeModel):
			writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error(), "requires_unsafe_opt_in": true})
		case errors.Is(err, localrun.ErrVerificationFailed):
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		case errors.Is(err, localrun.ErrInvalidBindHost), errors.Is(err, localrun.ErrNoRunnerAvailable):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		return
	}

	st := capProcessLogs(proc.Status(), runMaxLogLines)
	writeJSON(w, http.StatusCreated, st)
}

func (s *Server) handleRunStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req struct {
		ID  string `json:"id"`
		All bool   `json:"all"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if req.All {
		s.runMgr.StopAll()
		writeJSON(w, http.StatusOK, map[string]any{"status": "stopped", "all": true})
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "process id is required (or pass all: true)"})
		return
	}
	if err := s.runMgr.Stop(id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "stopped", "id": id})
}

func (s *Server) handleRunStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET required"})
		return
	}
	raw := s.runMgr.Status()
	procs := make([]localrun.ProcessStatus, 0, len(raw))
	runningCount := 0
	for _, st := range raw {
		if st.State == localrun.StateRunning || st.State == localrun.StateStarting {
			runningCount++
		}
		procs = append(procs, capProcessLogs(st, runMaxLogLines))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"installed_runners": s.detectInstalledRunners(),
		"processes":         procs,
		"running_count":     runningCount,
	})
}

func capProcessLogs(st localrun.ProcessStatus, maxLines int) localrun.ProcessStatus {
	if maxLines > 0 && len(st.Logs) > maxLines {
		st.Logs = append([]string(nil), st.Logs[len(st.Logs)-maxLines:]...)
	}
	return st
}

func resolveModelLaunchDir(dir string) (string, error) {
	fi, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("local model directory not found: %w", err)
	}
	if !fi.IsDir() {
		return "", errors.New("local_dir must be a directory")
	}
	// If dir is a Hugging Face Hub cache repo dir (models--org--repo) containing snapshots/<rev>,
	// resolve to the most recently modified snapshot directory inside dir.
	snapRoot := filepath.Join(dir, "snapshots")
	if sfi, err := os.Stat(snapRoot); err == nil && sfi.IsDir() {
		if entries, rerr := os.ReadDir(snapRoot); rerr == nil {
			var bestDir string
			var bestMod time.Time
			for _, e := range entries {
				if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				cand := filepath.Join(snapRoot, e.Name())
				if cfi, serr := os.Stat(cand); serr == nil && (bestDir == "" || cfi.ModTime().After(bestMod)) {
					bestDir = cand
					bestMod = cfi.ModTime()
				}
			}
			if bestDir != "" {
				return bestDir, nil
			}
		}
	}
	return dir, nil
}

func (s *Server) resolveVerifiedManifestForLaunch(ctx context.Context, localDir, repoType, repoID, subset string) (*manifest.Manifest, error) {
	var trustedKeys map[string]bool
	var enforceWitness bool
	if !s.cfg.AllowUnverified {
		trustedKeys, enforceWitness = manifest.ResolveTrustedWitnessKeys(s.cfg.CatalogAPI, s.cfg.TrustedWitnesses)
	}

	expType := strings.ToLower(strings.TrimSpace(repoType))
	if expType == "" {
		expType = "model"
	}
	expRepoID := strings.Trim(strings.TrimSpace(repoID), "/")
	expSubset := strings.TrimSpace(subset)

	verifyManifest := func(m *manifest.Manifest, strictEmptySubset bool) error {
		if m == nil || len(m.Files) == 0 {
			return errors.New("manifest has no file entries for SHA-256 verification")
		}
		// Cryptographically bind signed manifest identity to the exact repo/type/subset requested
		// (matching cmd/openface's verifyEntryWitness to defeat repo-swap attacks).
		gotType := strings.ToLower(strings.TrimSpace(m.RepoType))
		if gotType == "" {
			gotType = "model"
		}
		gotRepoID := strings.Trim(strings.TrimSpace(m.RepoID), "/")
		if expRepoID != "" {
			if gotRepoID == "" || !strings.EqualFold(gotRepoID, expRepoID) || gotType != expType {
				return fmt.Errorf("manifest identity mismatch: requested %s:%s but got %s:%s", expType, expRepoID, gotType, m.RepoID)
			}
		} else if gotType != expType {
			return fmt.Errorf("manifest repo_type mismatch: requested %s but got %s", expType, gotType)
		}
		gotSubset := strings.TrimSpace(m.Subset)
		if expSubset != "" {
			if !strings.EqualFold(gotSubset, expSubset) {
				return fmt.Errorf("manifest subset mismatch: requested %q but got %q", expSubset, m.Subset)
			}
		} else if strictEmptySubset && gotSubset != "" {
			return fmt.Errorf("manifest subset mismatch: requested full repo (empty subset) but got subset %q", m.Subset)
		}
		// Match cmd/openface's verifyEntryWitness: when trusted witness pinning is enforced,
		// verify a trusted witness signature FIRST so an extra invalid/junk attestation cannot
		// shadow a valid trusted witness; only fail on HasInvalidAttestation when no valid
		// trusted witness exists and AllowUnverified is false.
		if enforceWitness {
			if _, ok := m.VerifyTrustedWitness(trustedKeys); ok {
				return nil
			}
			if m.HasInvalidAttestation() {
				return errors.New("manifest contains an invalid or tampered Ed25519 attestation")
			}
			return errors.New("manifest failed trusted Ed25519 witness verification")
		}
		if !s.cfg.AllowUnverified && m.HasInvalidAttestation() {
			return errors.New("manifest contains an invalid or tampered Ed25519 attestation")
		}
		return nil
	}

	// 1. Check for a local *.manifest.json or *.manifest.v1.json inside localDir.
	// Allow local subset directories without an explicit subset query parameter
	// (strictEmptySubset=false) while still enforcing exact match when expSubset != "".
	if m, ok := loadLocalManifestInDir(localDir, expType, expRepoID, expSubset); ok {
		if err := verifyManifest(m, false); err != nil {
			return nil, fmt.Errorf("local manifest rejected: %w", err)
		}
		return m, nil
	}

	// 2. Fallback to fetching the verified manifest from the configured catalog API
	//    (or the verified local snapshot cache when Offline or when the API is unreachable).
	if repoID == "" {
		return nil, errors.New("no local *.manifest.json or *.manifest.v1.json found in local_dir and repo_id was not supplied")
	}
	tryOfflineFallback := func(liveErr error) (*manifest.Manifest, error) {
		entries, _, snapErr := s.loadOfflineSnapshot(ctx)
		if snapErr != nil {
			if liveErr != nil {
				return nil, fmt.Errorf("%w (offline cache fallback failed: %v)", liveErr, snapErr)
			}
			return nil, fmt.Errorf("load offline snapshot manifest: %w", snapErr)
		}
		found, ok := findOfflineRepoEntry(entries, repoType, repoID, subset)
		if !ok {
			if liveErr != nil {
				return nil, fmt.Errorf("%w (repository %s/%s not found in offline snapshot)", liveErr, repoType, repoID)
			}
			return nil, fmt.Errorf("repository %s/%s not found in offline snapshot", repoType, repoID)
		}
		m := &found.Manifest
		if err := verifyManifest(m, true); err != nil {
			return nil, fmt.Errorf("offline snapshot manifest rejected: %w", err)
		}
		return m, nil
	}
	if s.cfg.Offline {
		return tryOfflineFallback(nil)
	}
	target := fmt.Sprintf("%s/api/v1/repos/%s/%s", s.cfg.CatalogAPI, repoType, repoID)
	if subset != "" {
		target += "?subset=" + url.QueryEscape(subset)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "openface-localui/"+s.cfg.Version)
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return tryOfflineFallback(fmt.Errorf("fetch verified manifest from catalog: %w", err))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return tryOfflineFallback(fmt.Errorf("catalog returned HTTP %d for %s/%s", resp.StatusCode, repoType, repoID))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("catalog returned HTTP %d for %s/%s", resp.StatusCode, repoType, repoID)
	}
	var entry catalog.Entry
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxManifestFileBytes)).Decode(&entry); err != nil {
		return nil, fmt.Errorf("decode catalog manifest: %w", err)
	}
	m := &entry.Manifest
	if err := verifyManifest(m, true); err != nil {
		return nil, fmt.Errorf("catalog manifest rejected: %w", err)
	}
	return m, nil
}

func loadLocalManifestInDir(dir, expectedRepoType, expectedRepoID, expectedSubset string) (*manifest.Manifest, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false
	}
	expType := strings.ToLower(strings.TrimSpace(expectedRepoType))
	if expType == "" {
		expType = "model"
	}
	expRepoID := strings.Trim(strings.TrimSpace(expectedRepoID), "/")
	expSubset := strings.TrimSpace(expectedSubset)

	for _, e := range entries {
		lowerName := strings.ToLower(e.Name())
		if e.IsDir() || (!strings.HasSuffix(lowerName, ".manifest.json") && !strings.HasSuffix(lowerName, ".manifest.v1.json")) {
			continue
		}
		p := filepath.Join(dir, e.Name())
		fi, err := os.Lstat(p)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxManifestFileBytes {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var m manifest.Manifest
		if err := json.Unmarshal(raw, &m); err != nil || len(m.Files) == 0 {
			continue
		}
		gotType := strings.ToLower(strings.TrimSpace(m.RepoType))
		if gotType == "" {
			gotType = "model"
		}
		gotRepoID := strings.Trim(strings.TrimSpace(m.RepoID), "/")
		if expRepoID != "" && (gotRepoID == "" || !strings.EqualFold(gotRepoID, expRepoID)) {
			continue
		}
		if gotType != expType {
			continue
		}
		if expSubset != "" && !strings.EqualFold(strings.TrimSpace(m.Subset), expSubset) {
			continue
		}
		return &m, true
	}
	return nil, false
}

func isWithinLaunchDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func localHFCacheSiblingBlobsDir(realRoot string) (string, bool) {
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
	if lfi.Mode()&os.ModeSymlink != 0 {
		realBlobs, err := filepath.EvalSymlinks(blobsDir)
		if err != nil || !isWithinLaunchDir(repoRoot, filepath.Clean(realBlobs)) {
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

func cleanManifestRelPath(raw string) (string, bool) {
	p := strings.TrimSpace(raw)
	if p == "" || strings.Contains(p, "\\") || strings.ContainsAny(p, "\x00\r\n:") || strings.HasPrefix(p, "/") {
		return "", false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", false
	}
	return cleaned, true
}

func resolvePresentFileInLaunchDir(localDir, relPath string) (string, int64, bool) {
	norm, ok := cleanManifestRelPath(relPath)
	if !ok {
		return "", 0, false
	}
	realRoot, err := filepath.EvalSymlinks(localDir)
	if err != nil {
		return "", 0, false
	}
	realRoot = filepath.Clean(realRoot)
	joined := filepath.Join(realRoot, filepath.FromSlash(norm))
	if _, err := os.Lstat(joined); err != nil {
		return "", 0, false
	}
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", 0, false
	}
	resolved = filepath.Clean(resolved)
	inRoot := isWithinLaunchDir(realRoot, resolved)
	inBlobs := false
	if !inRoot {
		if blobsDir, hasBlobs := localHFCacheSiblingBlobsDir(realRoot); hasBlobs && isWithinLaunchDir(blobsDir, resolved) {
			inBlobs = true
		}
	}
	if !inRoot && !inBlobs {
		return "", 0, false
	}
	fi, err := os.Stat(resolved)
	if err != nil || !fi.Mode().IsRegular() {
		return "", 0, false
	}
	return resolved, fi.Size(), true
}

// expandPresentVLMCompanionsForLaunch constructs a shallow sub-manifest containing
// selectedPaths plus ONLY the manifest's mmproj*.gguf files that actually exist on disk
// under localDir, then selects the best hardware-fitting on-disk projector via hwfit.
func expandPresentVLMCompanionsForLaunch(m *manifest.Manifest, localDir string, selectedPaths []string, memGB int) []string {
	if m == nil || len(m.Files) == 0 || len(selectedPaths) == 0 {
		return selectedPaths
	}
	selectedSet := make(map[string]bool, len(selectedPaths))
	for _, p := range selectedPaths {
		if norm, ok := cleanManifestRelPath(p); ok {
			selectedSet[strings.ToLower(norm)] = true
		}
	}
	presentFiles := make([]manifest.FileEntry, 0, len(selectedPaths)+4)
	for _, f := range m.Files {
		norm, ok := cleanManifestRelPath(f.Path)
		if !ok {
			continue
		}
		if selectedSet[strings.ToLower(norm)] {
			presentFiles = append(presentFiles, f)
			continue
		}
		if hwfit.IsMMProjPath(norm) {
			if _, _, present := resolvePresentFileInLaunchDir(localDir, norm); present {
				presentFiles = append(presentFiles, f)
			}
		}
	}
	presentSubManifest := &manifest.Manifest{
		RepoID:   m.RepoID,
		RepoType: m.RepoType,
		Tags:     m.Tags,
		Files:    presentFiles,
	}
	return hwfit.ExpandVLMCompanionsForVRAM(presentSubManifest, selectedPaths, memGB)
}

// selectPresentGGUFPathsForLaunch scans localDir for complete manifest GGUF quant sets
// present on disk (single .gguf or complete 1..N split-GGUF shard sets, plus optional mmproj
// when includeMMProj is true). When exactly 1 complete quant set is present it is auto-selected;
// when multiple are present the best hardware-fitting quant (via hwfit) is selected.
func selectPresentGGUFPathsForLaunch(m *manifest.Manifest, localDir string, memGB int, includeMMProj bool) []string {
	if m == nil || len(m.Files) == 0 {
		return nil
	}
	vramGB := memGB
	if vramGB <= 0 {
		vramGB = 16
	}
	fileByNorm := make(map[string]manifest.FileEntry, len(m.Files))
	for _, f := range m.Files {
		if norm, ok := cleanManifestRelPath(f.Path); ok {
			fileByNorm[norm] = f
		}
	}

	fullRec := hwfit.RecommendForManifestOptions(m, vramGB, hwfit.RecommendOptions{NoMMProj: true})
	var presentFiles []manifest.FileEntry
	seen := make(map[string]bool)
	completeGGUFCount := 0
	for _, opt := range fullRec.Options {
		if opt.Format != "gguf" || len(opt.Paths) == 0 {
			continue
		}
		allPresent := true
		for _, p := range opt.Paths {
			if _, _, ok := resolvePresentFileInLaunchDir(localDir, p); !ok {
				allPresent = false
				break
			}
		}
		if !allPresent {
			continue
		}
		completeGGUFCount++
		for _, p := range opt.Paths {
			norm, ok := cleanManifestRelPath(p)
			if !ok || seen[norm] {
				continue
			}
			seen[norm] = true
			if fe, exists := fileByNorm[norm]; exists {
				presentFiles = append(presentFiles, fe)
			}
		}
	}
	if completeGGUFCount == 0 {
		return nil
	}

	if includeMMProj {
		for _, f := range m.Files {
			if !hwfit.IsMMProjPath(f.Path) {
				continue
			}
			norm, ok := cleanManifestRelPath(f.Path)
			if !ok || seen[norm] {
				continue
			}
			if _, _, present := resolvePresentFileInLaunchDir(localDir, norm); present {
				seen[norm] = true
				presentFiles = append(presentFiles, f)
			}
		}
	}

	presentManifest := &manifest.Manifest{
		RepoID:   m.RepoID,
		RepoType: m.RepoType,
		Tags:     m.Tags,
		Files:    presentFiles,
	}
	presentRec := hwfit.RecommendForManifestOptions(presentManifest, vramGB, hwfit.RecommendOptions{NoMMProj: !includeMMProj})
	var ggufOpts []hwfit.QuantOption
	for _, opt := range presentRec.Options {
		if opt.Format == "gguf" && len(opt.Paths) > 0 {
			ggufOpts = append(ggufOpts, opt)
		}
	}
	if len(ggufOpts) == 0 {
		return nil
	}

	var chosen hwfit.QuantOption
	switch {
	case len(ggufOpts) == 1:
		chosen = ggufOpts[0]
	case presentRec.Best != nil && presentRec.Best.Format == "gguf" && len(presentRec.Best.Paths) > 0:
		chosen = *presentRec.Best
	default:
		// All present quants exceed VRAM budget: pick the smallest complete quant on disk.
		chosen = ggufOpts[0]
		for _, opt := range ggufOpts[1:] {
			if opt.SizeBytes < chosen.SizeBytes ||
				(opt.SizeBytes == chosen.SizeBytes && opt.QualityRank > chosen.QualityRank) ||
				(opt.SizeBytes == chosen.SizeBytes && opt.QualityRank == chosen.QualityRank && opt.Path < chosen.Path) {
				chosen = opt
			}
		}
	}

	out := append([]string(nil), chosen.Paths...)
	if includeMMProj && len(chosen.CompanionFiles) > 0 {
		out = append(out, chosen.CompanionFiles...)
	}
	return out
}

type localModelQuantOption struct {
	Label     string   `json:"label"`
	Path      string   `json:"path"`
	Paths     []string `json:"paths"`
	SizeBytes int64    `json:"size_bytes"`
}

type localModelAPIItem struct {
	localmodels.LocalModel
	LocalQuants []localModelQuantOption `json:"local_quants,omitempty"`
}

func scanLocalModelGGUFQuants(modelPath, repoID string, memGB int) []localModelQuantOption {
	launchDir, err := resolveModelLaunchDir(modelPath)
	if err != nil {
		return nil
	}
	realRoot, err := filepath.EvalSymlinks(launchDir)
	if err != nil {
		return nil
	}
	realRoot = filepath.Clean(realRoot)
	hfBlobsDir, hasHFBlobs := localHFCacheSiblingBlobsDir(realRoot)

	var ggufFiles []manifest.FileEntry
	visited := 0
	const maxWalkEntries = 1024
	_ = filepath.WalkDir(realRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if p == realRoot {
			return nil
		}
		visited++
		if visited > maxWalkEntries {
			return fs.SkipAll
		}
		relOS, err := filepath.Rel(realRoot, p)
		if err != nil {
			return nil
		}
		rel := filepath.ToSlash(relOS)
		if d.IsDir() {
			if strings.Count(rel, "/") >= 2 || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(rel), ".gguf") || hwfit.IsMMProjPath(rel) {
			return nil
		}
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil {
			return nil
		}
		resolved = filepath.Clean(resolved)
		if !isWithinLaunchDir(realRoot, resolved) && !(hasHFBlobs && isWithinLaunchDir(hfBlobsDir, resolved)) {
			return nil
		}
		fi, err := os.Stat(resolved)
		if err != nil || !fi.Mode().IsRegular() {
			return nil
		}
		ggufFiles = append(ggufFiles, manifest.FileEntry{
			Path:      rel,
			SizeBytes: fi.Size(),
		})
		return nil
	})
	if len(ggufFiles) == 0 {
		return nil
	}
	sort.Slice(ggufFiles, func(i, j int) bool { return ggufFiles[i].Path < ggufFiles[j].Path })

	vramGB := memGB
	if vramGB <= 0 {
		vramGB = 16
	}
	rec := hwfit.RecommendForManifestOptions(&manifest.Manifest{
		RepoID: repoID,
		Files:  ggufFiles,
	}, vramGB, hwfit.RecommendOptions{NoMMProj: true})
	var out []localModelQuantOption
	for _, opt := range rec.Options {
		if opt.Format != "gguf" || len(opt.Paths) == 0 {
			continue
		}
		out = append(out, localModelQuantOption{
			Label:     opt.Label,
			Path:      opt.Path,
			Paths:     append([]string(nil), opt.Paths...),
			SizeBytes: opt.SizeBytes,
		})
	}
	return out
}

// --- Feature 2: My Models (/api/models, /api/models/remove) ---

func (s *Server) resolveSeederDataDir() string {
	if d := strings.TrimSpace(s.cfg.SeederDataDir); d != "" {
		return filepath.Clean(d)
	}
	return detectDefaultSeederDataDir()
}

func (s *Server) buildLocalModelsScanOpts() localmodels.ScanOptions {
	if s.scanOptsOverride != nil {
		return *s.scanOptsOverride
	}
	return localmodels.ScanOptions{
		SeedHome:      s.resolveSeedHome(),
		SeederDataDir: s.resolveSeederDataDir(),
	}
}

func detectDefaultSeederDataDir() string {
	var candidates []string
	if envDir := strings.TrimSpace(os.Getenv("OPENFACE_DATA_DIR")); envDir != "" {
		candidates = append(candidates, envDir)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".openface-seeder"))
	}
	for _, cand := range candidates {
		if _, err := os.Stat(filepath.Join(cand, "seeder_state.json")); err == nil {
			return cand
		}
		if _, err := os.Stat(filepath.Join(cand, "seeder_stats.json")); err == nil {
			return cand
		}
	}
	return ""
}

func (s *Server) handleModelsList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET required"})
		return
	}
	opts := s.buildLocalModelsScanOpts()
	models, err := localmodels.Scan(r.Context(), opts)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "scan local models: " + err.Error()})
		return
	}
	if models == nil {
		models = []localmodels.LocalModel{}
	}
	memGB := s.detectSystemMemoryGB()
	items := make([]localModelAPIItem, 0, len(models))
	var totalBytes int64
	seedingCount := 0
	for _, m := range models {
		totalBytes += m.SizeBytes
		if m.Seeding {
			seedingCount++
		}
		item := localModelAPIItem{LocalModel: m}
		if m.Source != localmodels.SourceOllama {
			item.LocalQuants = scanLocalModelGGUFQuants(m.Path, m.RepoID, memGB)
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"models":            items,
		"count":             len(items),
		"total_bytes":       totalBytes,
		"seeding_count":     seedingCount,
		"installed_runners": s.detectInstalledRunners(),
	})
}

func sameLocalModelPath(candidate, modelPath string) bool {
	cc, cm := filepath.Clean(candidate), filepath.Clean(modelPath)
	if cc == cm {
		return true
	}
	absC, errC := filepath.Abs(cc)
	absM, errM := filepath.Abs(cm)
	if errC != nil || errM != nil {
		return false
	}
	if filepath.Clean(absC) == filepath.Clean(absM) {
		return true
	}
	// Allow canonical OS parent-dir symlinks (e.g. macOS /var -> /private/var) and
	// case-insensitive filesystem aliases (macOS APFS / Windows NTFS via os.SameFile),
	// without allowing an arbitrary leaf symlink outside allowed roots to alias a model.
	if lfi, err := os.Lstat(absC); err == nil && lfi.Mode()&os.ModeSymlink == 0 {
		realC, rErrC := filepath.EvalSymlinks(absC)
		realM, rErrM := filepath.EvalSymlinks(absM)
		if rErrC == nil && rErrM == nil && filepath.Clean(realC) == filepath.Clean(realM) {
			return true
		}
		if fiM, errM := os.Stat(absM); errM == nil && os.SameFile(lfi, fiM) {
			return true
		}
	}
	return false
}

func collectDirectSeedPaths(seedHome, seederDataDir string, addSeed func(string)) {
	if sh := strings.TrimSpace(seedHome); sh != "" {
		regPath := filepath.Join(sh, "registry.json")
		if raw, err := os.ReadFile(regPath); err == nil {
			var entries []struct {
				TorrentName string            `json:"torrent_name"`
				SourceDir   string            `json:"source_dir"`
				FileMap     map[string]string `json:"file_map"`
			}
			if json.Unmarshal(raw, &entries) == nil {
				for _, e := range entries {
					if e.SourceDir != "" {
						addSeed(e.SourceDir)
					}
					if e.TorrentName != "" {
						addSeed(filepath.Join(sh, "data", filepath.FromSlash(e.TorrentName)))
					}
					for _, localPath := range e.FileMap {
						addSeed(localPath)
					}
				}
			}
		}
	}

	seenDirs := make(map[string]bool)
	for _, rawDir := range []string{seedHome, seederDataDir} {
		baseDir := strings.TrimSpace(rawDir)
		if baseDir == "" {
			continue
		}
		cleanDir := filepath.Clean(baseDir)
		if seenDirs[cleanDir] {
			continue
		}
		seenDirs[cleanDir] = true

		statePath := filepath.Join(cleanDir, "seeder_state.json")
		raw, err := os.ReadFile(statePath)
		if err != nil {
			continue
		}
		var items []struct {
			RepoID      string `json:"repo_id"`
			TorrentName string `json:"torrent_name"`
		}
		if json.Unmarshal(raw, &items) != nil {
			continue
		}
		for _, it := range items {
			if it.TorrentName != "" {
				addSeed(filepath.Join(cleanDir, "swarm", filepath.FromSlash(it.TorrentName)))
				directDir := filepath.Join(cleanDir, filepath.FromSlash(it.TorrentName))
				if _, statErr := os.Stat(directDir); statErr == nil {
					addSeed(directDir)
				}
			}
		}
	}
}

func (s *Server) handleModelsRemove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req struct {
		ID    string `json:"id"`
		Path  string `json:"path"`
		Force bool   `json:"force"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}

	opts := s.buildLocalModelsScanOpts()
	models, err := localmodels.Scan(r.Context(), opts)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "scan local models: " + err.Error()})
		return
	}

	targetID := strings.TrimSpace(req.ID)
	targetPath := strings.TrimSpace(req.Path)
	var cleanedReqPath string
	if targetID == "" {
		if targetPath == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id or path is required"})
			return
		}
		var ok bool
		cleanedReqPath, ok = cleanLocalFilePath(targetPath)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid model path"})
			return
		}
	}

	var matchedModel *localmodels.LocalModel
	var seedingPaths []string
	seenSeed := make(map[string]bool)
	addSeed := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seenSeed[p] {
			return
		}
		seenSeed[p] = true
		seedingPaths = append(seedingPaths, p)
	}

	for i := range models {
		m := &models[i]
		if m.Seeding {
			addSeed(m.Path)
			for _, sp := range m.SeedRegistryPaths {
				addSeed(sp)
			}
		}
		if targetID != "" && m.ID == targetID {
			matchedModel = m
		} else if targetID == "" && sameLocalModelPath(cleanedReqPath, m.Path) {
			matchedModel = m
		}
	}

	seedHome := strings.TrimSpace(opts.SeedHome)
	if seedHome == "" && !opts.DisableDefaults {
		seedHome = s.resolveSeedHome()
	}
	seederDataDir := strings.TrimSpace(opts.SeederDataDir)
	if seederDataDir == "" && !opts.DisableDefaults {
		seederDataDir = s.resolveSeederDataDir()
	}
	// Supplement Scan results by directly reading registry.json and seeder_state.json
	// so active seeds (including SourceDir, FileMap, and autonomous seeder swarm dirs)
	// can never slip past the deletion lock.
	collectDirectSeedPaths(seedHome, seederDataDir, addSeed)

	if targetID != "" {
		if matchedModel == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "local model not found"})
			return
		}
		targetPath = matchedModel.Path
	} else {
		// Require raw req.Path (without id) to match an actual scanned LocalModel.Path
		// to prevent arbitrary file/subdirectory deletion bypasses.
		if matchedModel == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "path does not match any scanned local model"})
			return
		}
		targetPath = matchedModel.Path
	}

	cleanedTarget, ok := cleanLocalFilePath(targetPath)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid model path"})
		return
	}

	allowedRoots := localmodels.AllowedRootsForOptions(opts)
	if seedHome != "" {
		allowedRoots = append(allowedRoots,
			filepath.Join(seedHome, "data"),
			filepath.Join(seedHome, "swarm"),
		)
	}
	if seederDataDir != "" {
		allowedRoots = append(allowedRoots, filepath.Join(seederDataDir, "swarm"))
	}
	writeRemoveErr := func(err error) {
		switch {
		case errors.Is(err, localmodels.ErrActiveSeed):
			var seedRefs []string
			if matchedModel != nil {
				seedRefs = matchedModel.SeedRegistryPaths
			}
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":               err.Error(),
				"active_seed":         true,
				"path":                cleanedTarget,
				"seed_registry_paths": seedRefs,
			})
		case errors.Is(err, localmodels.ErrUnsafePath):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		case errors.Is(err, os.ErrNotExist):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "model path not found"})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "remove model: " + err.Error()})
		}
	}

	if matchedModel != nil && matchedModel.Source == localmodels.SourceOllama {
		// Mirror cmd/openface/models.go: enforce containment & active-seed lock first,
		// then delegate to `ollama rm <repoID>` so blobs are deleted cleanly with the manifest.
		if err := localmodels.CheckSafeRemove(cleanedTarget, allowedRoots, seedingPaths, req.Force); err != nil {
			writeRemoveErr(err)
			return
		}
		ollamaName := strings.TrimSpace(matchedModel.RepoID)
		if !validOllamaName.MatchString(ollamaName) || strings.Contains(ollamaName, "..") {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("refusing to invoke `ollama rm`: unsafe Ollama model name %q", matchedModel.RepoID),
			})
			return
		}
		lookPathFn := s.ollamaLookPathFn
		if lookPathFn == nil {
			lookPathFn = exec.LookPath
		}
		ollamaBin, lookErr := lookPathFn("ollama")
		if lookErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("cannot remove Ollama model %q because `ollama` is not installed in PATH (deleting the manifest alone would leave orphaned blobs behind); install Ollama and run: ollama rm %s", ollamaName, ollamaName),
			})
			return
		}
		rmFn := s.ollamaRemoveFn
		if rmFn == nil {
			rmFn = defaultOllamaRemove
		}
		if err := rmFn(r.Context(), ollamaBin, ollamaName, strings.TrimSpace(opts.OllamaDir)); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{
				"error": fmt.Sprintf("ollama rm %s failed: %v", ollamaName, err),
			})
			return
		}
		removedID := targetID
		if removedID == "" {
			removedID = matchedModel.ID
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "removed",
			"id":     removedID,
			"path":   cleanedTarget,
			"forced": req.Force,
			"method": "ollama rm",
		})
		return
	}

	if err := localmodels.SafeRemove(cleanedTarget, allowedRoots, seedingPaths, req.Force); err != nil {
		writeRemoveErr(err)
		return
	}

	removedID := targetID
	if removedID == "" && matchedModel != nil {
		removedID = matchedModel.ID
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "removed",
		"id":     removedID,
		"path":   cleanedTarget,
		"forced": req.Force,
	})
}

func defaultOllamaRemove(ctx context.Context, bin, repoID, ollamaDir string) error {
	cmd := exec.CommandContext(ctx, bin, "rm", repoID)
	if dir := strings.TrimSpace(ollamaDir); dir != "" {
		cmd.Env = replaceEnvVar(os.Environ(), "OLLAMA_MODELS", dir)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

func replaceEnvVar(environ []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(environ)+1)
	for _, kv := range environ {
		if runtime.GOOS == "windows" {
			if len(kv) >= len(prefix) && strings.EqualFold(kv[:len(prefix)], prefix) {
				continue
			}
		} else if strings.HasPrefix(kv, prefix) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, prefix+value)
}

// --- Feature 3: Hardware Fit (/api/hwfit) ---

func (s *Server) handleHWFit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET required"})
		return
	}
	memGB := s.detectSystemMemoryGB()
	recBucket := 16
	if memGB > 0 {
		recBucket = hwfit.NearestVRAMBucket(memGB)
	}
	buckets := append([]int(nil), hwfit.SupportedVRAMBuckets...)
	writeJSON(w, http.StatusOK, map[string]any{
		"system_memory_gb":      memGB,
		"recommended_bucket_gb": recBucket,
		"buckets_gb":            buckets,
		"installed_runners":     s.detectInstalledRunners(),
	})
}

// --- Feature 4: Live NAT Status (/api/nat) & Upgraded Seeder Controls Validation ---

func (s *Server) resolveSeederListenPort() int {
	cfgPath := filepath.Join(s.resolveSeedHome(), "config.json")
	raw, err := os.ReadFile(cfgPath)
	if err == nil {
		var disk struct {
			ListenPort int `json:"listen_port"`
		}
		if json.Unmarshal(raw, &disk) == nil && disk.ListenPort > 0 && disk.ListenPort <= 65535 {
			return disk.ListenPort
		}
	}
	return 6883
}

func (s *Server) handleNATStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET required"})
		return
	}
	refresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")

	s.mu.Lock()
	seedCfg := s.loadSeedUIConfig()
	s.mu.Unlock()

	port := s.resolveSeederListenPort()
	upnpEnabled := true
	if seedCfg.UPnP != nil {
		upnpEnabled = *seedCfg.UPnP
	}

	s.natMu.Lock()
	if !refresh && s.natCache != nil && time.Since(s.natCachedAt) < natCacheTTL && s.natPort == port && s.natUPnP == upnpEnabled {
		cached := *s.natCache
		checkedAt := s.natCachedAt
		s.natMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"nat":        cached,
			"cached":     true,
			"probing":    false,
			"checked_at": checkedAt.UTC(),
		})
		return
	}

	flight := s.natInFlight
	if flight == nil {
		flight = &natProbeFlight{done: make(chan struct{})}
		s.natInFlight = flight
		probeFn := s.natProbeFn
		if probeFn == nil {
			probeFn = p2p.ProbePortNAT
		}
		parentCtx := s.baseCtx
		if parentCtx == nil {
			parentCtx = context.Background()
		}
		s.jobWG.Add(1)
		go func(f *natProbeFlight, p int, upnp bool) {
			defer s.jobWG.Done()
			pctx, cancel := context.WithTimeout(parentCtx, natProbeBudget)
			defer cancel()
			res := probeFn(pctx, p, upnp)

			now := time.Now().UTC()
			s.natMu.Lock()
			f.res = res
			cp := res
			s.natCache = &cp
			s.natCachedAt = now
			s.natPort = p
			s.natUPnP = upnp
			if s.natInFlight == f {
				s.natInFlight = nil
			}
			close(f.done)
			s.natMu.Unlock()
		}(flight, port, upnpEnabled)
	}
	fallback := s.natCache
	fallbackAt := s.natCachedAt
	s.natMu.Unlock()

	waitBudget := natFastWaitWindow
	if refresh {
		waitBudget = natProbeBudget + 200*time.Millisecond
	}
	timer := time.NewTimer(waitBudget)
	defer timer.Stop()

	select {
	case <-flight.done:
		writeJSON(w, http.StatusOK, map[string]any{
			"nat":        flight.res,
			"cached":     false,
			"probing":    false,
			"checked_at": time.Now().UTC(),
		})
	case <-r.Context().Done():
		writeJSON(w, http.StatusOK, map[string]any{
			"nat": p2p.NATStatus{
				ListenPort:        port,
				UPnPEnabled:       upnpEnabled,
				ExternalReachable: p2p.NATReachableUnknown,
				Detail:            "NAT probe canceled",
			},
			"cached":  false,
			"probing": false,
		})
	case <-timer.C:
		if fallback != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"nat":        *fallback,
				"cached":     true,
				"probing":    true,
				"checked_at": fallbackAt.UTC(),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"nat": p2p.NATStatus{
				ListenPort:        port,
				UPnPEnabled:       upnpEnabled,
				ExternalReachable: p2p.NATReachableUnknown,
				Detail:            "probing local UPnP gateway…",
			},
			"cached":  false,
			"probing": true,
		})
	}
}

func normalizeRateCap(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if strings.ContainsAny(s, "\r\n\x00;|&$`<>\"'") || strings.HasPrefix(s, "-") {
		return "", fmt.Errorf("invalid rate limit %q", raw)
	}
	if !validRateCapRe.MatchString(s) {
		return "", fmt.Errorf("invalid rate limit %q (expected e.g. 10MB, 50MB, 0, unlimited)", raw)
	}
	if s == "0" || strings.EqualFold(s, "unlimited") {
		return "0", nil
	}
	clean := strings.TrimSuffix(strings.TrimSuffix(s, "/s"), "/S")
	if _, err := seeder.ParseByteSize(clean); err != nil {
		return "", fmt.Errorf("invalid rate limit %q: %w", raw, err)
	}
	return clean, nil
}

func normalizeMinFreeDisk(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if s == "0" {
		return "0", nil
	}
	if strings.ContainsAny(s, "\r\n\x00;|&$`<>\"'") || strings.HasPrefix(s, "-") || !validMinFreeDiskRe.MatchString(s) {
		return "", fmt.Errorf("invalid min_free_disk %q (expected e.g. 10GB, 50GiB, 0)", raw)
	}
	if _, err := seeder.ParseByteSize(s); err != nil {
		return "", fmt.Errorf("invalid min_free_disk %q: %w", raw, err)
	}
	return s, nil
}

func normalizeBandwidthSchedule(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if len(s) > 256 || strings.ContainsAny(s, "\r\n\x00;|&$`<>\"'") || strings.HasPrefix(s, "-") {
		return "", errors.New("invalid schedule characters or length")
	}
	sched, err := seeder.ParseBandwidthSchedule(s)
	if err != nil {
		return "", err
	}
	if sched == nil {
		return "", nil
	}
	return sched.Raw, nil
}

func normalizePinList(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > maxSeedPinEntries {
		return nil, fmt.Errorf("too many pinned repos (max %d)", maxSeedPinEntries)
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			p := strings.TrimSpace(part)
			if p == "" || strings.EqualFold(p, "none") {
				continue
			}
			if !validPinEntryRe.MatchString(p) || strings.Contains(p, "..") || strings.HasPrefix(p, "-") {
				return nil, fmt.Errorf("invalid pin repo %q (expected repo or org/repo)", p)
			}
			key := strings.ToLower(p)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, p)
			if len(out) > maxSeedPinEntries {
				return nil, fmt.Errorf("too many pinned repos (max %d)", maxSeedPinEntries)
			}
		}
	}
	return out, nil
}

func normalizeOnlyOrgCSV(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, part := range strings.Split(s, ",") {
		org := strings.TrimSpace(part)
		if org == "" || strings.EqualFold(org, "none") {
			continue
		}
		if !validOrgTokenRe.MatchString(org) || strings.Contains(org, "..") || strings.HasPrefix(org, "-") {
			return "", fmt.Errorf("invalid organization name %q", org)
		}
		key := strings.ToLower(org)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, org)
		if len(out) > maxSeedOrgEntries {
			return "", fmt.Errorf("too many organizations in only_org (max %d)", maxSeedOrgEntries)
		}
	}
	return strings.Join(out, ","), nil
}

type seedControlResets struct {
	MaxDownload bool
	Schedule    bool
	Pin         bool
	ModelsOnly  bool
	OnlyOrg     bool
	MinFreeDisk bool
}

func appendSeedControlFlags(args []string, cfg SeedUIConfig, explicitReset bool) []string {
	return appendSeedControlFlagsWithResets(args, cfg, seedControlResets{
		MaxDownload: explicitReset,
		Schedule:    explicitReset,
		Pin:         explicitReset,
		ModelsOnly:  explicitReset,
		OnlyOrg:     explicitReset,
		MinFreeDisk: explicitReset,
	})
}

func appendSeedControlFlagsWithResets(args []string, cfg SeedUIConfig, resets seedControlResets) []string {
	if cfg.MaxDownload != "" && (resets.MaxDownload || cfg.MaxDownload != "0") {
		args = append(args, "--max-download", cfg.MaxDownload)
	} else if resets.MaxDownload {
		args = append(args, "--max-download", "0")
	}
	if cfg.Schedule != "" {
		args = append(args, "--schedule", cfg.Schedule)
	} else if resets.Schedule {
		args = append(args, "--schedule", "off")
	}
	if len(cfg.Pin) > 0 {
		args = append(args, "--pin", strings.Join(cfg.Pin, ","))
	} else if resets.Pin {
		args = append(args, "--pin", "")
	}
	if cfg.ModelsOnly {
		args = append(args, "--models-only")
	} else if resets.ModelsOnly {
		args = append(args, "--models-only=false")
	}
	if cfg.OnlyOrg != "" {
		args = append(args, "--only-org", cfg.OnlyOrg)
	} else if resets.OnlyOrg {
		args = append(args, "--only-org", "")
	}
	if cfg.MinFreeDisk != "" && (resets.MinFreeDisk || cfg.MinFreeDisk != "0") {
		args = append(args, "--min-free-disk", cfg.MinFreeDisk)
	} else if resets.MinFreeDisk {
		args = append(args, "--min-free-disk", "0")
	}
	if cfg.UPnP != nil {
		if *cfg.UPnP {
			args = append(args, "--upnp=true")
		} else {
			args = append(args, "--upnp=false")
		}
	}
	return args
}

// --- Feature 5: Live P2P vs WebSeed Speed Split & Resumed Bytes Parsing ---

func parseByteUnitAmount(numStr, unit string) int64 {
	val, err := strconv.ParseFloat(strings.TrimSpace(numStr), 64)
	if err != nil || val < 0 || math.IsNaN(val) || math.IsInf(val, 0) {
		return 0
	}
	var mult float64
	switch strings.ToUpper(strings.TrimSpace(unit)) {
	case "B":
		mult = 1
	case "KB":
		mult = 1_000
	case "KIB":
		mult = 1024
	case "MB":
		mult = 1_000_000
	case "MIB":
		mult = 1024 * 1024
	case "GB":
		mult = 1_000_000_000
	case "GIB":
		mult = 1024 * 1024 * 1024
	case "TB":
		mult = 1_000_000_000_000
	case "TIB":
		mult = 1024 * 1024 * 1024 * 1024
	default:
		return 0
	}
	prod := val * mult
	if prod > float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(math.Round(prod))
}

func parseJobTelemetryLine(j *Job, line string) {
	if j == nil || line == "" {
		return
	}

	// 1. Resumed bytes detection (e.g. "resumed 1.25 GB", "resumed_bytes=1048576", "reused 512 MB").
	if m := reResumedRawBytes.FindStringSubmatch(line); len(m) == 2 {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && n > j.ResumedBytes {
			j.ResumedBytes = n
		}
	} else if m := reResumedHuman.FindStringSubmatch(line); len(m) == 3 {
		if n := parseByteUnitAmount(m[1], m[2]); n > j.ResumedBytes {
			j.ResumedBytes = n
		}
	}

	// 2. Peer count detection.
	peerParsed := false
	if m := rePeerCountParen.FindStringSubmatch(line); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 0 {
			j.ConnectedPeers = n
			peerParsed = true
		}
	} else if m := rePeerCountKV.FindStringSubmatch(line); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 0 {
			j.ConnectedPeers = n
			peerParsed = true
		}
	}

	// 3. Explicit P2P vs WebSeed speed split (e.g. "P2P: 18.4 MB/s (6 peers) · WebSeed: 42.1 MB/s").
	explicitP2P := reP2PSpeedSplit.FindStringSubmatch(line)
	explicitWS := reWebSeedSpeedSplit.FindStringSubmatch(line)
	if len(explicitP2P) == 3 || len(explicitWS) == 3 {
		if len(explicitP2P) == 3 {
			j.P2PBps = parseByteUnitAmount(explicitP2P[1], explicitP2P[2])
		}
		if len(explicitWS) == 3 {
			j.WebSeedBps = parseByteUnitAmount(explicitWS[1], explicitWS[2])
		}
		return
	}

	// 4. Fallback single-speed progress lines from `openface pull` (`| 18.4 MB/s | ... | P2P (6 peers) + WebSeed` or `| HTTP 16x`).
	if gm := reGenericRate.FindStringSubmatch(line); len(gm) == 3 {
		bps := parseByteUnitAmount(gm[1], gm[2])
		lower := strings.ToLower(line)
		switch {
		case strings.Contains(lower, "http ") && !strings.Contains(lower, "p2p"):
			j.P2PBps = 0
			j.WebSeedBps = bps
			j.ConnectedPeers = 0
		case strings.Contains(lower, "webseed") && peerParsed && j.ConnectedPeers == 0:
			j.P2PBps = 0
			j.WebSeedBps = bps
		case strings.Contains(lower, "p2p") || strings.HasPrefix(lower, "[p2p]"):
			j.P2PBps = bps
			if !strings.Contains(lower, "webseed") {
				j.WebSeedBps = 0
			}
		}
	}
}
