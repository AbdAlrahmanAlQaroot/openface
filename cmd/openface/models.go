package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/openface-ai/openface/pkg/localmodels"
)

var (
	modelsOllamaLookPathFn = exec.LookPath
	modelsOllamaRemoveFn   = func(ctx context.Context, bin, repoID, ollamaDir string, out, errOut io.Writer) error {
		cmd := exec.CommandContext(ctx, bin, "rm", repoID)
		if strings.TrimSpace(ollamaDir) != "" {
			cmd.Env = append(os.Environ(), "OLLAMA_MODELS="+strings.TrimSpace(ollamaDir))
		}
		cmd.Stdout = out
		cmd.Stderr = errOut
		return cmd.Run()
	}
)

type listModelsOptions struct {
	ScanOpts localmodels.ScanOptions
	Source   string
	AsJSON   bool
	Out      io.Writer
}

type removeModelOptions struct {
	Target   string
	ScanOpts localmodels.ScanOptions
	Source   string
	Force    bool
	DryRun   bool
	Out      io.Writer
	ErrOut   io.Writer
}

func cmdList(args []string) error {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "Output discovered local models as JSON")
	source := fs.String("source", "all", "Filter by source: all|openface|hf-cache|ollama|lmstudio")
	seedHome := fs.String("home", defaultSeedHome(), "State directory for `openface seed` background daemon")
	seederDir := fs.String("data-dir", "", "Optional `openface-seeder` data directory (auto-detected if omitted)")
	hfCacheDir := fs.String("hf-cache-dir", "", "Optional Hugging Face Hub cache directory override")
	lmstudioDir := fs.String("lmstudio-dir", "", "Optional LM Studio models directory override")
	ollamaDir := fs.String("ollama-dir", "", "Optional Ollama models directory override")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	scanOpts := buildLocalModelScanOptions(*seedHome, *seederDir, *hfCacheDir, *lmstudioDir, *ollamaDir)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	_, err := runListModels(ctx, listModelsOptions{
		ScanOpts: scanOpts,
		Source:   *source,
		AsJSON:   *asJSON,
		Out:      os.Stdout,
	})
	return err
}

func cmdRemove(args []string) error {
	fs := flag.NewFlagSet("rm", flag.ExitOnError)
	force := fs.Bool("force", false, "Allow removing files even if they back an active OpenFace seed or cross-seed")
	dryRun := fs.Bool("dry-run", false, "Verify target containment and active-seed safety without deleting anything")
	source := fs.String("source", "all", "Optional source filter when removing by repo_id: all|openface|hf-cache|ollama|lmstudio")
	seedHome := fs.String("home", defaultSeedHome(), "State directory for `openface seed` background daemon")
	seederDir := fs.String("data-dir", "", "Optional `openface-seeder` data directory (auto-detected if omitted)")
	hfCacheDir := fs.String("hf-cache-dir", "", "Optional Hugging Face Hub cache directory override")
	lmstudioDir := fs.String("lmstudio-dir", "", "Optional LM Studio models directory override")
	ollamaDir := fs.String("ollama-dir", "", "Optional Ollama models directory override")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return fmt.Errorf("usage: openface rm <path-or-repo> [--force] [--dry-run] [--source all|openface|hf-cache|ollama|lmstudio]")
	}

	scanOpts := buildLocalModelScanOptions(*seedHome, *seederDir, *hfCacheDir, *lmstudioDir, *ollamaDir)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return runRemoveModel(ctx, removeModelOptions{
		Target:   strings.TrimSpace(fs.Arg(0)),
		ScanOpts: scanOpts,
		Source:   *source,
		Force:    *force,
		DryRun:   *dryRun,
		Out:      os.Stdout,
		ErrOut:   os.Stderr,
	})
}

func buildLocalModelScanOptions(seedHome, seederDir, hfCacheDir, lmstudioDir, ollamaDir string) localmodels.ScanOptions {
	opts := localmodels.DefaultScanOptions()
	if strings.TrimSpace(seedHome) != "" {
		opts.SeedHome = strings.TrimSpace(seedHome)
	}
	if resolved := resolveSeederDataDir(seederDir); resolved != "" {
		opts.SeederDataDir = resolved
	}
	if strings.TrimSpace(hfCacheDir) != "" {
		opts.HFCacheDir = strings.TrimSpace(hfCacheDir)
	}
	if strings.TrimSpace(lmstudioDir) != "" {
		opts.LMStudioDirs = []string{strings.TrimSpace(lmstudioDir)}
	}
	if strings.TrimSpace(ollamaDir) != "" {
		opts.OllamaDir = strings.TrimSpace(ollamaDir)
	}
	return opts
}

func validateModelSourceFilter(src string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(src))
	if s == "" || s == "all" {
		return "all", nil
	}
	switch s {
	case localmodels.SourceOpenFace, localmodels.SourceHFCache, localmodels.SourceOllama, localmodels.SourceLMStudio:
		return s, nil
	default:
		return "", fmt.Errorf("invalid --source %q (expected all, openface, hf-cache, ollama, or lmstudio)", src)
	}
}

func runListModels(ctx context.Context, opts listModelsOptions) ([]localmodels.LocalModel, error) {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	srcFilter, err := validateModelSourceFilter(opts.Source)
	if err != nil {
		return nil, err
	}

	all, err := localmodels.Scan(ctx, opts.ScanOpts)
	if err != nil {
		return nil, err
	}
	filtered := make([]localmodels.LocalModel, 0, len(all))
	var totalBytes int64
	seedingCount := 0
	for _, m := range all {
		if srcFilter != "all" && m.Source != srcFilter {
			continue
		}
		filtered = append(filtered, m)
		totalBytes += m.SizeBytes
		if m.Seeding {
			seedingCount++
		}
	}

	if opts.AsJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return filtered, enc.Encode(map[string]any{
			"source":        srcFilter,
			"total":         len(filtered),
			"total_bytes":   totalBytes,
			"seeding_count": seedingCount,
			"models":        filtered,
		})
	}

	fmt.Fprintf(out, "OpenFace Local Models (%d found, %s total, %d actively seeding)\n",
		len(filtered), formatSeedBytes(totalBytes), seedingCount)
	if len(filtered) == 0 {
		fmt.Fprintf(out, "  No local models found (source=%s).\n", srcFilter)
		return filtered, nil
	}
	for _, m := range filtered {
		var badges []string
		if m.Verified {
			badges = append(badges, "VERIFIED")
		} else {
			badges = append(badges, "unverified")
		}
		if m.Seeding {
			badges = append(badges, "SEEDING")
		}
		fmt.Fprintf(out, "  %-9s  %-38s  %9s  [%-18s]  %s\n",
			m.Source, m.RepoID, formatSeedBytes(m.SizeBytes), strings.Join(badges, ", "), m.Path)
	}
	return filtered, nil
}

func collectActiveSeedingPaths(models []localmodels.LocalModel, seedHome, seederDir string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, m := range models {
		if m.Seeding {
			add(m.Path)
			for _, sp := range m.SeedRegistryPaths {
				add(sp)
			}
		}
	}
	if strings.TrimSpace(seedHome) != "" {
		for _, it := range loadSeedRegistry(seedHome) {
			add(it.SourceDir)
			if it.TorrentName != "" {
				add(filepath.Join(seedHome, "data", filepath.FromSlash(it.TorrentName)))
			}
			for _, fp := range it.FileMap {
				add(fp)
			}
		}
	}
	if strings.TrimSpace(seederDir) != "" {
		if f, err := openRegularFileNoFollow(filepath.Join(seederDir, "seeder_state.json")); err == nil {
			raw, rerr := io.ReadAll(io.LimitReader(f, 16<<20))
			_ = f.Close()
			if rerr == nil {
				var adopted []struct {
					TorrentName string `json:"torrent_name"`
				}
				if json.Unmarshal(raw, &adopted) == nil {
					for _, a := range adopted {
						if a.TorrentName != "" {
							add(filepath.Join(seederDir, "swarm", filepath.FromSlash(a.TorrentName)))
						}
					}
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func resolveRemoveTarget(target, srcFilter string, models []localmodels.LocalModel) (targetPath string, matchedModel *localmodels.LocalModel, err error) {
	t := strings.TrimSpace(target)
	if t == "" {
		return "", nil, errors.New("target path or repo ID is required")
	}

	// 1. Exact ID match
	for i := range models {
		if srcFilter != "all" && models[i].Source != srcFilter {
			continue
		}
		if models[i].ID == t {
			cp := models[i]
			return cp.Path, &cp, nil
		}
	}

	// 2. Exact path match — NEVER dereference a symlink target into its target model dir!
	absT, absErr := filepath.Abs(t)
	if absErr == nil {
		if lfi, lerr := os.Lstat(absT); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
			return absT, nil, nil
		}
		realT := absT
		if r, rerr := filepath.EvalSymlinks(absT); rerr == nil {
			realT = filepath.Clean(r)
		}
		statT, statTErr := os.Stat(absT)
		for i := range models {
			if srcFilter != "all" && models[i].Source != srcFilter {
				continue
			}
			cand := models[i].Path
			realC := cand
			if r, rerr := filepath.EvalSymlinks(cand); rerr == nil {
				realC = filepath.Clean(r)
			}
			same := filepath.Clean(cand) == filepath.Clean(absT) || realC == realT
			if !same && statTErr == nil {
				if statC, statCErr := os.Stat(cand); statCErr == nil {
					same = os.SameFile(statT, statC)
				}
			}
			if same {
				cp := models[i]
				return cp.Path, &cp, nil
			}
		}
	}

	// 3. Case-insensitive RepoID match
	var repoMatches []localmodels.LocalModel
	for _, m := range models {
		if srcFilter != "all" && m.Source != srcFilter {
			continue
		}
		if strings.EqualFold(m.RepoID, t) {
			repoMatches = append(repoMatches, m)
		}
	}
	if len(repoMatches) == 1 {
		cp := repoMatches[0]
		return cp.Path, &cp, nil
	}
	if len(repoMatches) > 1 {
		var lines []string
		for _, m := range repoMatches {
			lines = append(lines, fmt.Sprintf("  - [%s] %s (%s, id=%s)", m.Source, m.Path, formatSeedBytes(m.SizeBytes), m.ID))
		}
		return "", nil, fmt.Errorf("multiple local copies matched %q; specify --source or exact path/id:\n%s", t, strings.Join(lines, "\n"))
	}

	// 4. Fallback: treat as explicit filesystem path (still strictly confined to allowedRoots by SafeRemove!)
	return t, nil, nil
}

func runRemoveModel(ctx context.Context, opts removeModelOptions) error {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	errOut := opts.ErrOut
	if errOut == nil {
		errOut = os.Stderr
	}
	srcFilter, err := validateModelSourceFilter(opts.Source)
	if err != nil {
		return err
	}

	models, err := localmodels.Scan(ctx, opts.ScanOpts)
	if err != nil {
		return err
	}
	seedingPaths := collectActiveSeedingPaths(models, opts.ScanOpts.SeedHome, opts.ScanOpts.SeederDataDir)

	targetPath, matched, err := resolveRemoveTarget(opts.Target, srcFilter, models)
	if err != nil {
		return err
	}

	isOllamaTarget := matched != nil && matched.Source == localmodels.SourceOllama
	allowedRoots := allowedRootsForRemoveSource(opts.ScanOpts, srcFilter, isOllamaTarget)
	if matched == nil && isPathUnderOllamaManifests(targetPath, opts.ScanOpts) {
		return fmt.Errorf("%w: refusing direct removal inside Ollama manifests directory %q (remove Ollama models by name with `--source ollama` so `ollama rm` cleans up blobs)",
			localmodels.ErrUnsafePath, targetPath)
	}

	if opts.DryRun {
		// Validate target containment, protected paths, and active seed/inode protection using the
		// exact same checks as SafeRemove without modifying disk!
		if err := dryRunCheckSafeRemove(targetPath, allowedRoots, seedingPaths, matched, opts.Force); err != nil {
			if errors.Is(err, localmodels.ErrActiveSeed) {
				printActiveSeedRemoveWarning(errOut, targetPath, matched)
			}
			return err
		}
		if isOllamaTarget {
			fmt.Fprintf(out, "[DRY-RUN] would remove Ollama model %s via `ollama rm %s` [%s] (no files deleted)\n",
				matched.RepoID, matched.RepoID, formatSeedBytes(matched.SizeBytes))
			return nil
		}
		label := targetPath
		sizeNote := ""
		if matched != nil {
			label = fmt.Sprintf("%s (%s)", matched.RepoID, matched.Path)
			sizeNote = fmt.Sprintf(" [%s]", formatSeedBytes(matched.SizeBytes))
		}
		fmt.Fprintf(out, "[DRY-RUN] would remove %s%s (no files deleted)\n", label, sizeNote)
		return nil
	}

	if isOllamaTarget {
		// Enforce all containment and active-seed safety checks BEFORE invoking `ollama rm`.
		if err := dryRunCheckSafeRemove(targetPath, allowedRoots, seedingPaths, matched, opts.Force); err != nil {
			if errors.Is(err, localmodels.ErrActiveSeed) {
				printActiveSeedRemoveWarning(errOut, targetPath, matched)
			}
			return err
		}
		if !isValidOllamaName(matched.RepoID) {
			return fmt.Errorf("refusing to invoke `ollama rm`: unsafe Ollama model name %q", matched.RepoID)
		}
		ollamaBin, lookErr := modelsOllamaLookPathFn("ollama")
		if lookErr != nil {
			return fmt.Errorf("cannot remove Ollama model %q because `ollama` is not installed in PATH (deleting the manifest alone would leave orphaned blobs behind); install Ollama and run: ollama rm %s",
				matched.RepoID, matched.RepoID)
		}
		if err := modelsOllamaRemoveFn(ctx, ollamaBin, matched.RepoID, opts.ScanOpts.OllamaDir, out, errOut); err != nil {
			return fmt.Errorf("ollama rm %s failed: %w", matched.RepoID, err)
		}
		fmt.Fprintf(out, "[OK] Removed Ollama model %s via `ollama rm %s` (%s freed)\n",
			matched.RepoID, matched.RepoID, formatSeedBytes(matched.SizeBytes))
		return nil
	}

	if err := localmodels.SafeRemove(targetPath, allowedRoots, seedingPaths, opts.Force); err != nil {
		if errors.Is(err, localmodels.ErrActiveSeed) {
			printActiveSeedRemoveWarning(errOut, targetPath, matched)
		}
		return err
	}

	if matched != nil {
		fmt.Fprintf(out, "[OK] Removed %s (%s, %s freed)\n", matched.RepoID, matched.Path, formatSeedBytes(matched.SizeBytes))
	} else {
		fmt.Fprintf(out, "[OK] Removed %s\n", targetPath)
	}
	return nil
}

func printActiveSeedRemoveWarning(errOut io.Writer, targetPath string, matched *localmodels.LocalModel) {
	repoHint := "<repo_id>"
	if matched != nil && matched.RepoID != "" {
		repoHint = matched.RepoID
	}
	fmt.Fprintf(errOut, "[WARNING] Refusing to remove %s because it backs an active OpenFace seed/cross-seed.\n", targetPath)
	fmt.Fprintf(errOut, "          Stop seeding it first with: openface seed rm %s\n", repoHint)
	fmt.Fprintf(errOut, "          Or re-run with --force to delete the files anyway.\n")
}

// dryRunCheckSafeRemove delegates directly to localmodels.CheckSafeRemove so dry-run enforces
// the exact same protected-path, symlink-containment, APFS/Windows case, and inode/seed checks
// as SafeRemove without deleting any files.
func dryRunCheckSafeRemove(targetPath string, allowedRoots []string, seedingPaths []string, matched *localmodels.LocalModel, force bool) error {
	effectiveSeeds := seedingPaths
	if matched != nil && matched.Seeding {
		effectiveSeeds = append(append([]string(nil), seedingPaths...), matched.Path)
		effectiveSeeds = append(effectiveSeeds, matched.SeedRegistryPaths...)
	}
	return localmodels.CheckSafeRemove(targetPath, allowedRoots, effectiveSeeds, force)
}

func effectiveRemoveScanOptions(opts localmodels.ScanOptions) localmodels.ScanOptions {
	if opts.DisableDefaults {
		return opts
	}
	def := localmodels.DefaultScanOptions()
	if opts.SeedHome == "" {
		opts.SeedHome = def.SeedHome
	}
	if len(opts.OpenFaceDirs) == 0 {
		opts.OpenFaceDirs = def.OpenFaceDirs
	}
	if opts.HFCacheDir == "" {
		opts.HFCacheDir = def.HFCacheDir
	}
	if len(opts.LMStudioDirs) == 0 {
		opts.LMStudioDirs = def.LMStudioDirs
	}
	if opts.OllamaDir == "" {
		opts.OllamaDir = def.OllamaDir
	}
	return opts
}

func allowedRootsForRemoveSource(opts localmodels.ScanOptions, srcFilter string, includeOllamaManifests bool) []string {
	eff := effectiveRemoveScanOptions(opts)
	filtered := localmodels.ScanOptions{DisableDefaults: true}
	switch srcFilter {
	case localmodels.SourceOpenFace:
		filtered.OpenFaceDirs = eff.OpenFaceDirs
		filtered.SeedHome = eff.SeedHome
		filtered.SeederDataDir = eff.SeederDataDir
	case localmodels.SourceHFCache:
		filtered.HFCacheDir = eff.HFCacheDir
	case localmodels.SourceLMStudio:
		filtered.LMStudioDirs = eff.LMStudioDirs
	case localmodels.SourceOllama:
		if includeOllamaManifests {
			filtered.OllamaDir = eff.OllamaDir
		}
	default:
		filtered.OpenFaceDirs = eff.OpenFaceDirs
		filtered.SeedHome = eff.SeedHome
		filtered.SeederDataDir = eff.SeederDataDir
		filtered.HFCacheDir = eff.HFCacheDir
		filtered.LMStudioDirs = eff.LMStudioDirs
		if includeOllamaManifests {
			filtered.OllamaDir = eff.OllamaDir
		}
	}
	return localmodels.AllowedRootsForOptions(filtered)
}

func isPathUnderOllamaManifests(targetPath string, opts localmodels.ScanOptions) bool {
	eff := effectiveRemoveScanOptions(opts)
	if strings.TrimSpace(eff.OllamaDir) == "" || strings.TrimSpace(targetPath) == "" {
		return false
	}
	manifestsRoot, err := filepath.Abs(filepath.Join(eff.OllamaDir, "manifests"))
	if err != nil {
		return false
	}
	if realRoot, rErr := filepath.EvalSymlinks(manifestsRoot); rErr == nil {
		manifestsRoot = filepath.Clean(realRoot)
	}
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return false
	}
	checkTarget := filepath.Clean(absTarget)
	if realTarget, rErr := filepath.EvalSymlinks(absTarget); rErr == nil {
		checkTarget = filepath.Clean(realTarget)
	} else if parentReal, pErr := filepath.EvalSymlinks(filepath.Dir(absTarget)); pErr == nil {
		checkTarget = filepath.Join(filepath.Clean(parentReal), filepath.Base(absTarget))
	}
	return checkTarget == manifestsRoot || isPathStrictlyWithinDir(manifestsRoot, checkTarget)
}
