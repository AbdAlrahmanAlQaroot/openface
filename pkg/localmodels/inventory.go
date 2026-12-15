// Package localmodels scans local AI model stores across OpenFace, Hugging Face Hub cache,
// Ollama, and LM Studio, cross-references active OpenFace seeds (including hardlinks and
// cross-seed file maps), and enforces fail-closed safe deletion.
package localmodels

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	SourceOpenFace        = "openface"
	SourceHFCache         = "hf-cache"
	SourceOllama          = "ollama"
	SourceLMStudio        = "lmstudio"
	maxLocalManifestBytes = 4 << 20 // 4 MiB safety bound for local manifest reads
)

var (
	// ErrActiveSeed is returned by SafeRemove when targetPath backs an active OpenFace seed
	// or cross-seed and force is false.
	ErrActiveSeed = errors.New("localmodels: path backs an active OpenFace seed")
	// ErrUnsafePath is returned by SafeRemove when targetPath is outside allowedRoots,
	// escapes via symlink, or targets a protected root directory (/, $HOME, or an allowed root itself).
	ErrUnsafePath = errors.New("localmodels: target path is outside allowed roots or protected")
)

// LocalModel represents one discovered local AI model archive across supported ecosystems.
type LocalModel struct {
	ID                string    `json:"id"`
	Source            string    `json:"source"`
	RepoID            string    `json:"repo_id"`
	Path              string    `json:"path"`
	SizeBytes         int64     `json:"size_bytes"`
	FileCount         int       `json:"file_count"`
	Verified          bool      `json:"verified"`
	Seeding           bool      `json:"seeding"`
	SeedRegistryPaths []string  `json:"seed_registry_paths,omitempty"`
	ModifiedAt        time.Time `json:"modified_at"`
}

// ScanOptions configures directory locations for Scan.
// When DisableDefaults is false, omitted paths fall back to standard OS/env locations.
// Set DisableDefaults to true in isolated tests to scan strictly the explicitly provided paths.
type ScanOptions struct {
	OpenFaceDirs    []string
	SeedHome        string
	SeederDataDir   string
	HFCacheDir      string
	LMStudioDirs    []string
	OllamaDir       string
	DisableDefaults bool
}

// DefaultScanOptions returns standard local model store paths for the current OS and environment.
func DefaultScanOptions() ScanOptions {
	home, _ := os.UserHomeDir()
	seedHome := defaultSeedHome(home)

	var openFaceDirs []string
	if seedHome != "" {
		openFaceDirs = append(openFaceDirs,
			filepath.Join(seedHome, "data"),
			filepath.Join(seedHome, "swarm"),
		)
	}
	if env := strings.TrimSpace(os.Getenv("OPENFACE_HOME")); env != "" {
		openFaceDirs = append(openFaceDirs,
			filepath.Join(env, "models"),
			filepath.Join(env, "pulls"),
		)
	} else if home != "" {
		openFaceDirs = append(openFaceDirs,
			filepath.Join(home, ".openface", "models"),
			filepath.Join(home, ".openface", "pulls"),
		)
	}

	hfCache := ""
	if env := strings.TrimSpace(os.Getenv("HF_HUB_CACHE")); env != "" {
		hfCache = env
	} else if env := strings.TrimSpace(os.Getenv("HF_HOME")); env != "" {
		hfCache = filepath.Join(env, "hub")
	} else if home != "" {
		hfCache = filepath.Join(home, ".cache", "huggingface", "hub")
	}

	var lmDirs []string
	if home != "" {
		lmDirs = append(lmDirs,
			filepath.Join(home, ".lmstudio", "models"),
			filepath.Join(home, ".cache", "lm-studio", "models"),
		)
	}
	if runtime.GOOS == "windows" {
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			lmDirs = append(lmDirs, filepath.Join(localAppData, "LM Studio", "models"))
		}
	}

	ollamaDir := ""
	if env := strings.TrimSpace(os.Getenv("OLLAMA_MODELS")); env != "" {
		ollamaDir = env
	} else if home != "" {
		ollamaDir = filepath.Join(home, ".ollama", "models")
	} else if runtime.GOOS == "windows" {
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			ollamaDir = filepath.Join(localAppData, "Ollama", "models")
		}
	}

	return ScanOptions{
		OpenFaceDirs: dedupePaths(openFaceDirs),
		SeedHome:     seedHome,
		HFCacheDir:   hfCache,
		LMStudioDirs: dedupePaths(lmDirs),
		OllamaDir:    ollamaDir,
	}
}

// AllowedRootsForOptions returns the deduplicated set of model store root directories
// implied by opts, suitable for passing to SafeRemove.
func AllowedRootsForOptions(opts ScanOptions) []string {
	eff := resolveScanOptions(opts)
	var roots []string
	roots = append(roots, eff.OpenFaceDirs...)
	if strings.TrimSpace(eff.SeedHome) != "" {
		roots = append(roots,
			filepath.Join(eff.SeedHome, "data"),
			filepath.Join(eff.SeedHome, "swarm"),
		)
	}
	if strings.TrimSpace(eff.SeederDataDir) != "" {
		roots = append(roots, filepath.Join(eff.SeederDataDir, "swarm"))
	}
	if eff.HFCacheDir != "" {
		roots = append(roots, eff.HFCacheDir)
	}
	roots = append(roots, eff.LMStudioDirs...)
	if eff.OllamaDir != "" {
		roots = append(roots, filepath.Join(eff.OllamaDir, "manifests"))
	}
	return dedupePaths(roots)
}

func resolveScanOptions(opts ScanOptions) ScanOptions {
	if opts.DisableDefaults {
		return opts
	}
	def := DefaultScanOptions()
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

func defaultSeedHome(home string) string {
	if env := strings.TrimSpace(os.Getenv("OPENFACE_HOME")); env != "" {
		return filepath.Join(env, "seed")
	}
	if home != "" {
		return filepath.Join(home, ".openface", "seed")
	}
	return ""
}

// Scan inventories local AI models across OpenFace directories, Hugging Face cache,
// LM Studio, and Ollama, cross-referencing active seeds via registry.json, seeder_state.json,
// and filesystem hardlinks.
func Scan(ctx context.Context, opts ScanOptions) ([]LocalModel, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	eff := resolveScanOptions(opts)
	seeds := loadSeedIndex(ctx, eff.SeedHome, eff.SeederDataDir)

	var models []LocalModel
	seenRealPaths := make(map[string]bool)

	addModel := func(m LocalModel) {
		key := canonicalPathBestEffort(m.Path)
		if key == "" || seenRealPaths[key] {
			return
		}
		seenRealPaths[key] = true
		models = append(models, m)
	}

	// 1. OpenFace directories (pull dirs, seed data, autonomous seeder swarm dirs).
	openFaceDirs := append([]string(nil), eff.OpenFaceDirs...)
	if eff.SeedHome != "" {
		openFaceDirs = append(openFaceDirs,
			filepath.Join(eff.SeedHome, "data"),
			filepath.Join(eff.SeedHome, "swarm"),
		)
	}
	if eff.SeederDataDir != "" {
		openFaceDirs = append(openFaceDirs, filepath.Join(eff.SeederDataDir, "swarm"))
	}
	for _, root := range dedupePaths(openFaceDirs) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		found, err := scanOpenFaceDir(ctx, root, seeds)
		if err != nil {
			return nil, err
		}
		for _, m := range found {
			addModel(m)
		}
	}

	// 2. Hugging Face Hub cache (models--org--repo / datasets--org--repo).
	if strings.TrimSpace(eff.HFCacheDir) != "" {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		found, err := scanHFCacheDir(ctx, eff.HFCacheDir, seeds)
		if err != nil {
			return nil, err
		}
		for _, m := range found {
			addModel(m)
		}
	}

	// 3. LM Studio (<root>/<org>/<repo>).
	for _, root := range dedupePaths(eff.LMStudioDirs) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		found, err := scanLMStudioDir(ctx, root, seeds)
		if err != nil {
			return nil, err
		}
		for _, m := range found {
			addModel(m)
		}
	}

	// 4. Ollama (<ollamaDir>/manifests/<registry>/<namespace>/<model>/<tag>).
	if strings.TrimSpace(eff.OllamaDir) != "" {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		found, err := scanOllamaDir(ctx, eff.OllamaDir, seeds)
		if err != nil {
			return nil, err
		}
		for _, m := range found {
			addModel(m)
		}
	}

	sort.Slice(models, func(i, j int) bool {
		if models[i].Source != models[j].Source {
			return models[i].Source < models[j].Source
		}
		if models[i].RepoID != models[j].RepoID {
			return models[i].RepoID < models[j].RepoID
		}
		return models[i].Path < models[j].Path
	})

	assignStableIDs(models)
	return models, nil
}

// CheckSafeRemove validates targetPath against allowedRoots, protected system/home paths,
// symlink containment, and active seedingPaths without modifying disk.
func CheckSafeRemove(targetPath string, allowedRoots []string, seedingPaths []string, force bool) error {
	_, err := resolveSafeRemovePath(targetPath, allowedRoots, seedingPaths, force)
	return err
}

// SafeRemove deletes targetPath only if its canonical resolved path lies strictly inside
// one of allowedRoots (never /, $HOME, an allowed root itself, or any symlink escape target)
// and does not back any path in seedingPaths unless force is true.
func SafeRemove(targetPath string, allowedRoots []string, seedingPaths []string, force bool) error {
	removePath, err := resolveSafeRemovePath(targetPath, allowedRoots, seedingPaths, force)
	if err != nil {
		return err
	}
	return os.RemoveAll(removePath)
}

func resolveSafeRemovePath(targetPath string, allowedRoots []string, seedingPaths []string, force bool) (string, error) {
	if strings.TrimSpace(targetPath) == "" {
		return "", fmt.Errorf("%w: empty target path", ErrUnsafePath)
	}
	if len(allowedRoots) == 0 {
		return "", fmt.Errorf("%w: at least one allowed root is required", ErrUnsafePath)
	}

	absTarget, err := filepath.Abs(strings.TrimSpace(targetPath))
	if err != nil {
		return "", fmt.Errorf("%w: resolve target %q: %v", ErrUnsafePath, targetPath, err)
	}

	lfi, err := os.Lstat(absTarget)
	if err != nil {
		return "", err
	}

	realParent, err := filepath.EvalSymlinks(filepath.Dir(absTarget))
	if err != nil {
		return "", fmt.Errorf("%w: resolve parent of %q: %v", ErrUnsafePath, targetPath, err)
	}
	realTarget, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		// Dangling symlink or unreadable target: fail closed rather than blindly deleting.
		return "", fmt.Errorf("%w: resolve symlink target %q: %v", ErrUnsafePath, targetPath, err)
	}
	realTarget = filepath.Clean(realTarget)
	realParent = filepath.Clean(realParent)

	// Build canonical allowed roots.
	var canonRoots []string
	for _, r := range allowedRoots {
		if strings.TrimSpace(r) == "" {
			continue
		}
		absR, err := filepath.Abs(strings.TrimSpace(r))
		if err != nil {
			continue
		}
		realR, err := filepath.EvalSymlinks(absR)
		if err != nil {
			continue
		}
		canonRoots = append(canonRoots, filepath.Clean(realR))
	}
	if len(canonRoots) == 0 {
		return "", fmt.Errorf("%w: none of the allowed roots exist", ErrUnsafePath)
	}

	// Refuse filesystem root (e.g. "/" or "C:\") and $HOME unconditionally (including case-insensitive APFS/Windows matches).
	if isProtectedSystemPath(realTarget) {
		return "", fmt.Errorf("%w: refusing to remove protected system/home path %q", ErrUnsafePath, realTarget)
	}

	// Refuse deleting any allowed root itself, and require BOTH the symlink location's parent
	// AND the resolved realTarget to be contained inside an allowed root.
	targetAllowed := false
	entryLocationAllowed := false
	for _, root := range canonRoots {
		if sameExistingPath(realTarget, root) {
			return "", fmt.Errorf("%w: refusing to remove allowed root directory itself (%q)", ErrUnsafePath, root)
		}
		if isStrictlyWithinExistingDir(root, realTarget) {
			targetAllowed = true
		}
		if sameExistingPath(realParent, root) || isStrictlyWithinExistingDir(root, realParent) {
			entryLocationAllowed = true
		}
	}
	if !targetAllowed || !entryLocationAllowed {
		return "", fmt.Errorf("%w: %q (resolved: %q) is outside allowed roots", ErrUnsafePath, targetPath, realTarget)
	}

	// If target itself is a symlink, verify we don't follow symlinks outside allowedRoots.
	// Since realTarget was already verified strictly inside allowedRoots, remove the link entry itself
	// if it was a symlink, or realTarget otherwise.
	if !force && len(seedingPaths) > 0 {
		if matched, ok := matchesAnySeedPath(realTarget, seedingPaths); ok {
			return "", fmt.Errorf(
				"%w (%s): stop seeding first (e.g. `openface seed stop` or remove from seed registry) or pass --force",
				ErrActiveSeed,
				matched,
			)
		}
	}

	removePath := realTarget
	if lfi.Mode()&os.ModeSymlink != 0 {
		removePath = filepath.Join(realParent, filepath.Base(absTarget))
	}
	return removePath, nil
}

type seedRegistryFileEntry struct {
	RepoID      string            `json:"repo_id"`
	RepoType    string            `json:"repo_type"`
	InfoHashV2  string            `json:"infohash_v2"`
	TorrentName string            `json:"torrent_name"`
	SourceDir   string            `json:"source_dir,omitempty"`
	Files       []string          `json:"files,omitempty"`
	FileMap     map[string]string `json:"file_map,omitempty"`
}

type seederStateFileEntry struct {
	RepoID      string   `json:"repo_id"`
	RepoType    string   `json:"repo_type"`
	InfoHashV2  string   `json:"infohash_v2"`
	TorrentName string   `json:"torrent_name,omitempty"`
	SliceFiles  []string `json:"slice_files,omitempty"`
}

type seedIndex struct {
	paths      []seedPathRecord
	inodes     map[fileInodeKey][]string // inode -> seed registry/data paths
	repoByPath map[string]string         // canonical seed data dir -> repo_id
}

type seedPathRecord struct {
	canon   string
	display string
	repoID  string
}

func loadSeedIndex(ctx context.Context, seedHome, seederDataDir string) *seedIndex {
	idx := &seedIndex{
		inodes:     make(map[fileInodeKey][]string),
		repoByPath: make(map[string]string),
	}

	seenRecord := make(map[string]bool)
	addSeedPath := func(rawPath, displayPath, repoID string) {
		if strings.TrimSpace(rawPath) == "" {
			return
		}
		canon := canonicalPathBestEffort(rawPath)
		if canon == "" {
			return
		}
		if displayPath == "" {
			displayPath = canon
		}
		recKey := canon + "\x00" + displayPath
		if !seenRecord[recKey] {
			seenRecord[recKey] = true
			idx.paths = append(idx.paths, seedPathRecord{
				canon:   canon,
				display: displayPath,
				repoID:  repoID,
			})
		}
		if repoID != "" {
			idx.repoByPath[canon] = repoID
		}
		idx.indexInodesUnder(ctx, canon, displayPath)
	}

	// 1. Parse <seedHome>/registry.json (from `openface seed` and `openface cross-seed`).
	if strings.TrimSpace(seedHome) != "" {
		regPath := filepath.Join(seedHome, "registry.json")
		if raw, err := readRegularFileBounded(regPath, 16<<20); err == nil {
			var entries []seedRegistryFileEntry
			if err := json.Unmarshal(raw, &entries); err == nil {
				for _, e := range entries {
					if e.SourceDir != "" {
						addSeedPath(e.SourceDir, e.SourceDir, e.RepoID)
					}
					if e.TorrentName != "" {
						dataTarget := filepath.Join(seedHome, "data", filepath.FromSlash(e.TorrentName))
						addSeedPath(dataTarget, dataTarget, e.RepoID)
					}
					for _, localPath := range e.FileMap {
						if strings.TrimSpace(localPath) != "" {
							addSeedPath(localPath, localPath, e.RepoID)
						}
					}
				}
			}
		}
	}

	// 2. Parse seeder_state.json in <seedHome> and/or <seederDataDir> (autonomous `openface-seeder`).
	for _, baseDir := range dedupePaths([]string{seedHome, seederDataDir}) {
		if strings.TrimSpace(baseDir) == "" {
			continue
		}
		statePath := filepath.Join(baseDir, "seeder_state.json")
		raw, err := readRegularFileBounded(statePath, 16<<20)
		if err != nil {
			continue
		}
		var items []seederStateFileEntry
		if err := json.Unmarshal(raw, &items); err != nil {
			continue
		}
		for _, it := range items {
			if it.TorrentName != "" {
				swarmDir := filepath.Join(baseDir, "swarm", filepath.FromSlash(it.TorrentName))
				addSeedPath(swarmDir, swarmDir, it.RepoID)
				directDir := filepath.Join(baseDir, filepath.FromSlash(it.TorrentName))
				if _, err := os.Stat(directDir); err == nil {
					addSeedPath(directDir, directDir, it.RepoID)
				}
			}
		}
	}

	return idx
}

func (idx *seedIndex) indexInodesUnder(ctx context.Context, rootPath, displayPath string) {
	fi, err := os.Stat(rootPath)
	if err != nil {
		return
	}
	recordInode := func(filePath string, info os.FileInfo) {
		key, _, ok := fileInodeInfo(filePath, info)
		if !ok {
			return
		}
		idx.inodes[key] = appendUnique(idx.inodes[key], displayPath)
	}
	if !fi.IsDir() {
		recordInode(rootPath, fi)
		return
	}
	_ = filepath.WalkDir(rootPath, func(p string, d fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if info, err := os.Stat(p); err == nil {
			recordInode(p, info)
		}
		return nil
	})
}

func (idx *seedIndex) matchModel(modelPath string, extraPaths []string, inodes []fileInodeKey) (bool, []string) {
	if idx == nil {
		return false, nil
	}
	var matched []string
	checkPath := func(p string) {
		canon := canonicalPathBestEffort(p)
		if canon == "" {
			return
		}
		for _, rec := range idx.paths {
			if sameExistingPath(canon, rec.canon) ||
				isStrictlyWithinExistingDir(canon, rec.canon) ||
				isStrictlyWithinExistingDir(rec.canon, canon) {
				matched = appendUnique(matched, rec.display)
			}
		}
	}

	checkPath(modelPath)
	for _, ep := range extraPaths {
		checkPath(ep)
	}
	for _, ino := range inodes {
		if regPaths, ok := idx.inodes[ino]; ok {
			for _, rp := range regPaths {
				matched = appendUnique(matched, rp)
			}
		}
	}
	sort.Strings(matched)
	return len(matched) > 0, matched
}

func (idx *seedIndex) repoIDForPath(p string) string {
	if idx == nil {
		return ""
	}
	canon := canonicalPathBestEffort(p)
	if r, ok := idx.repoByPath[canon]; ok {
		return r
	}
	return ""
}

func scanOpenFaceDir(ctx context.Context, root string, seeds *seedIndex) ([]LocalModel, error) {
	fi, err := os.Stat(root)
	if err != nil || !fi.IsDir() {
		return nil, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, nil
	}
	var out []LocalModel
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		child := filepath.Join(root, e.Name())
		// Check whether child itself is a model directory or an <org>/<repo> namespace folder.
		if isOpenFaceModelLeaf(child) {
			if m, ok := buildOpenFaceModel(ctx, child, e.Name(), seeds); ok {
				out = append(out, m)
			}
			continue
		}
		subEntries, err := os.ReadDir(child)
		if err != nil {
			continue
		}
		for _, sub := range subEntries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !sub.IsDir() || strings.HasPrefix(sub.Name(), ".") {
				continue
			}
			leaf := filepath.Join(child, sub.Name())
			if isOpenFaceModelLeaf(leaf) {
				if m, ok := buildOpenFaceModel(ctx, leaf, e.Name()+"/"+sub.Name(), seeds); ok {
					out = append(out, m)
				}
			}
		}
	}
	return out, nil
}

func isOpenFaceManifestFilename(lowerName string) bool {
	return strings.HasSuffix(lowerName, ".manifest.json") || strings.HasSuffix(lowerName, ".manifest.v1.json")
}

func readRegularFileBounded(path string, maxBytes int64) ([]byte, error) {
	f, err := openRegularFileNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() > maxBytes {
		return nil, fmt.Errorf("localmodels: file %s exceeds %d byte cap", path, maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("localmodels: file %s exceeded %d byte cap", path, maxBytes)
	}
	return data, nil
}

func isOpenFaceModelLeaf(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		lower := strings.ToLower(e.Name())
		if hasModelArtifactExt(lower) || lower == "config.json" || lower == ".openface-verified" || isOpenFaceManifestFilename(lower) {
			return true
		}
	}
	return false
}

func buildOpenFaceModel(ctx context.Context, dir, fallbackName string, seeds *seedIndex) (LocalModel, bool) {
	stats, err := walkDirStats(ctx, dir)
	if err != nil || stats.fileCount == 0 {
		return LocalModel{}, false
	}

	repoID := seeds.repoIDForPath(dir)
	verified := stats.hasOpenFaceMarker
	if mRepo, ok := readManifestRepoIDInDir(dir); ok {
		if repoID == "" {
			repoID = mRepo
		}
		verified = true
	}
	if repoID == "" {
		repoID = normalizeOpenFaceDirRepoID(fallbackName)
	}

	seeding, seedPaths := seeds.matchModel(dir, nil, stats.inodes)
	if seeding {
		verified = true
	}

	absDir, err := filepath.Abs(dir)
	if err != nil {
		absDir = dir
	}
	return LocalModel{
		Source:            SourceOpenFace,
		RepoID:            repoID,
		Path:              absDir,
		SizeBytes:         stats.sizeBytes,
		FileCount:         stats.fileCount,
		Verified:          verified,
		Seeding:           seeding,
		SeedRegistryPaths: seedPaths,
		ModifiedAt:        stats.modTime,
	}, true
}

func scanHFCacheDir(ctx context.Context, root string, seeds *seedIndex) ([]LocalModel, error) {
	fi, err := os.Stat(root)
	if err != nil || !fi.IsDir() {
		return nil, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, nil
	}
	var out []LocalModel
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		repoID, ok := parseHFCacheDirName(name)
		if !ok {
			continue
		}
		modelDir := filepath.Join(root, name)
		stats, err := walkHFCacheModelStats(ctx, modelDir)
		if err != nil {
			return nil, err
		}
		if stats.fileCount == 0 {
			continue
		}
		seeding, seedPaths := seeds.matchModel(modelDir, stats.filePaths, stats.inodes)
		verified := stats.hasOpenFaceMarker || seeding

		absDir, err := filepath.Abs(modelDir)
		if err != nil {
			absDir = modelDir
		}
		out = append(out, LocalModel{
			Source:            SourceHFCache,
			RepoID:            repoID,
			Path:              absDir,
			SizeBytes:         stats.sizeBytes,
			FileCount:         stats.fileCount,
			Verified:          verified,
			Seeding:           seeding,
			SeedRegistryPaths: seedPaths,
			ModifiedAt:        stats.modTime,
		})
	}
	return out, nil
}

func parseHFCacheDirName(name string) (string, bool) {
	var raw string
	switch {
	case strings.HasPrefix(name, "models--"):
		raw = strings.TrimPrefix(name, "models--")
	case strings.HasPrefix(name, "datasets--"):
		raw = strings.TrimPrefix(name, "datasets--")
	default:
		return "", false
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	return strings.ReplaceAll(raw, "--", "/"), true
}

func scanLMStudioDir(ctx context.Context, root string, seeds *seedIndex) ([]LocalModel, error) {
	fi, err := os.Stat(root)
	if err != nil || !fi.IsDir() {
		return nil, nil
	}
	orgs, err := os.ReadDir(root)
	if err != nil {
		return nil, nil
	}
	var out []LocalModel
	for _, org := range orgs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !org.IsDir() || strings.HasPrefix(org.Name(), ".") {
			continue
		}
		orgDir := filepath.Join(root, org.Name())
		repos, err := os.ReadDir(orgDir)
		if err != nil {
			continue
		}
		for _, repo := range repos {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !repo.IsDir() || strings.HasPrefix(repo.Name(), ".") {
				continue
			}
			repoDir := filepath.Join(orgDir, repo.Name())
			stats, err := walkDirStats(ctx, repoDir)
			if err != nil {
				return nil, err
			}
			if stats.fileCount == 0 {
				continue
			}
			seeding, seedPaths := seeds.matchModel(repoDir, stats.filePaths, stats.inodes)
			absDir, err := filepath.Abs(repoDir)
			if err != nil {
				absDir = repoDir
			}
			out = append(out, LocalModel{
				Source:            SourceLMStudio,
				RepoID:            org.Name() + "/" + repo.Name(),
				Path:              absDir,
				SizeBytes:         stats.sizeBytes,
				FileCount:         stats.fileCount,
				Verified:          stats.hasOpenFaceMarker || seeding,
				Seeding:           seeding,
				SeedRegistryPaths: seedPaths,
				ModifiedAt:        stats.modTime,
			})
		}
	}
	return out, nil
}

type ollamaManifestJSON struct {
	Config struct {
		Digest string `json:"digest"`
		Size   int64  `json:"size"`
	} `json:"config"`
	Layers []struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
		Size      int64  `json:"size"`
	} `json:"layers"`
}

func scanOllamaDir(ctx context.Context, ollamaRoot string, seeds *seedIndex) ([]LocalModel, error) {
	manifestsDir := filepath.Join(ollamaRoot, "manifests")
	fi, err := os.Stat(manifestsDir)
	if err != nil || !fi.IsDir() {
		return nil, nil
	}
	blobsDir := filepath.Join(ollamaRoot, "blobs")

	var out []LocalModel
	err = filepath.WalkDir(manifestsDir, func(p string, d fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		raw, err := readRegularFileBounded(p, maxLocalManifestBytes)
		if err != nil {
			return nil
		}
		var om ollamaManifestJSON
		if err := json.Unmarshal(raw, &om); err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		modTime := info.ModTime().UTC()

		rel, err := filepath.Rel(manifestsDir, p)
		if err != nil {
			return nil
		}
		repoID := formatOllamaRepoID(filepath.ToSlash(rel))

		var totalSize int64
		var blobPaths []string
		var inodes []fileInodeKey
		seenDigests := make(map[string]bool)

		inspectDigest := func(digest string, fallbackSize int64) {
			dNorm := strings.TrimSpace(digest)
			if dNorm == "" || seenDigests[dNorm] {
				return
			}
			seenDigests[dNorm] = true
			blobName := strings.ReplaceAll(dNorm, ":", "-")
			if blobName != "" && !strings.ContainsAny(blobName, `/\`) && !strings.Contains(blobName, "..") {
				blobPath := filepath.Join(blobsDir, blobName)
				if bfi, err := os.Stat(blobPath); err == nil && bfi.Mode().IsRegular() {
					totalSize += bfi.Size()
					blobPaths = append(blobPaths, blobPath)
					if key, _, ok := fileInodeInfo(blobPath, bfi); ok {
						inodes = append(inodes, key)
					}
					if bfi.ModTime().UTC().After(modTime) {
						modTime = bfi.ModTime().UTC()
					}
					return
				}
			}
			if fallbackSize > 0 {
				totalSize += fallbackSize
			}
		}

		inspectDigest(om.Config.Digest, om.Config.Size)
		for _, layer := range om.Layers {
			inspectDigest(layer.Digest, layer.Size)
		}

		fileCount := len(seenDigests)
		if fileCount == 0 {
			fileCount = 1
			totalSize = info.Size()
		}

		seeding, seedPaths := seeds.matchModel(p, blobPaths, inodes)
		absPath, err := filepath.Abs(p)
		if err != nil {
			absPath = p
		}
		out = append(out, LocalModel{
			Source:            SourceOllama,
			RepoID:            repoID,
			Path:              absPath,
			SizeBytes:         totalSize,
			FileCount:         fileCount,
			Verified:          seeding,
			Seeding:           seeding,
			SeedRegistryPaths: seedPaths,
			ModifiedAt:        modTime,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func formatOllamaRepoID(relSlash string) string {
	parts := strings.Split(strings.Trim(relSlash, "/"), "/")
	if len(parts) == 4 {
		reg, ns, model, tag := parts[0], parts[1], parts[2], parts[3]
		if reg == "registry.ollama.ai" && ns == "library" {
			return model + ":" + tag
		}
		if reg == "registry.ollama.ai" {
			return ns + "/" + model + ":" + tag
		}
		return reg + "/" + ns + "/" + model + ":" + tag
	}
	if len(parts) >= 2 {
		return strings.Join(parts[:len(parts)-1], "/") + ":" + parts[len(parts)-1]
	}
	return relSlash
}

type dirStats struct {
	sizeBytes         int64
	fileCount         int
	modTime           time.Time
	filePaths         []string
	inodes            []fileInodeKey
	hasOpenFaceMarker bool
}

func walkDirStats(ctx context.Context, root string) (dirStats, error) {
	var st dirStats
	seenInodes := make(map[fileInodeKey]bool)

	if fi, err := os.Stat(root); err == nil {
		st.modTime = fi.ModTime().UTC()
	}

	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		lowerName := strings.ToLower(d.Name())
		if lowerName == ".openface-verified" || isOpenFaceManifestFilename(lowerName) {
			st.hasOpenFaceMarker = true
		}
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() {
			return nil
		}
		st.filePaths = append(st.filePaths, p)
		if fi.ModTime().UTC().After(st.modTime) {
			st.modTime = fi.ModTime().UTC()
		}
		if key, _, ok := fileInodeInfo(p, fi); ok {
			if seenInodes[key] {
				return nil
			}
			seenInodes[key] = true
			st.inodes = append(st.inodes, key)
		}
		st.sizeBytes += fi.Size()
		st.fileCount++
		return nil
	})
	return st, err
}

func walkHFCacheModelStats(ctx context.Context, modelDir string) (dirStats, error) {
	var st dirStats
	seenResolved := make(map[string]bool)
	seenInodes := make(map[fileInodeKey]bool)

	if fi, err := os.Stat(modelDir); err == nil {
		st.modTime = fi.ModTime().UTC()
	}

	visitFile := func(p string, d fs.DirEntry) {
		lowerName := strings.ToLower(d.Name())
		if lowerName == ".openface-verified" || isOpenFaceManifestFilename(lowerName) {
			st.hasOpenFaceMarker = true
		}
		if strings.HasSuffix(lowerName, ".lock") || strings.HasSuffix(lowerName, ".incomplete") {
			return
		}
		resolved := canonicalPathBestEffort(p)
		if resolved == "" {
			return
		}
		fi, err := os.Stat(resolved)
		if err != nil || !fi.Mode().IsRegular() {
			return
		}
		st.filePaths = append(st.filePaths, p)
		if resolved != p {
			st.filePaths = append(st.filePaths, resolved)
		}
		if fi.ModTime().UTC().After(st.modTime) {
			st.modTime = fi.ModTime().UTC()
		}
		if seenResolved[resolved] {
			return
		}
		seenResolved[resolved] = true
		if key, _, ok := fileInodeInfo(resolved, fi); ok {
			if seenInodes[key] {
				return
			}
			seenInodes[key] = true
			st.inodes = append(st.inodes, key)
		}
		st.sizeBytes += fi.Size()
		st.fileCount++
	}

	// Scan blobs/ first (canonical HF Hub storage), then snapshots/ (covers copied or non-symlink snapshots).
	for _, sub := range []string{"blobs", "snapshots"} {
		subDir := filepath.Join(modelDir, sub)
		if fi, err := os.Stat(subDir); err != nil || !fi.IsDir() {
			continue
		}
		err := filepath.WalkDir(subDir, func(p string, d fs.DirEntry, walkErr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if walkErr != nil || d.IsDir() {
				return nil
			}
			visitFile(p, d)
			return nil
		})
		if err != nil {
			return st, err
		}
	}
	return st, nil
}

func readManifestRepoIDInDir(dir string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	for _, e := range entries {
		if e.IsDir() || !isOpenFaceManifestFilename(strings.ToLower(e.Name())) {
			continue
		}
		raw, err := readRegularFileBounded(filepath.Join(dir, e.Name()), maxLocalManifestBytes)
		if err != nil {
			continue
		}
		var partial struct {
			RepoID string `json:"repo_id"`
		}
		if err := json.Unmarshal(raw, &partial); err == nil && strings.TrimSpace(partial.RepoID) != "" {
			return strings.TrimSpace(partial.RepoID), true
		}
	}
	return "", false
}

func normalizeOpenFaceDirRepoID(name string) string {
	s := strings.TrimSpace(name)
	if strings.Contains(s, "/") {
		return s
	}
	if at := strings.LastIndex(s, "@"); at > 0 && at+1 < len(s) {
		s = s[:at]
	}
	if idx := strings.Index(s, "__"); idx > 0 && idx+2 < len(s) {
		return s[:idx] + "/" + s[idx+2:]
	}
	if idx := strings.Index(s, "--"); idx > 0 && idx+2 < len(s) {
		return s[:idx] + "/" + s[idx+2:]
	}
	return s
}

func hasModelArtifactExt(lowerName string) bool {
	for _, ext := range []string{".gguf", ".safetensors", ".bin", ".pt", ".pth", ".ckpt", ".npz", ".onnx"} {
		if strings.HasSuffix(lowerName, ext) {
			return true
		}
	}
	return false
}

func assignStableIDs(models []LocalModel) {
	counts := make(map[string]int, len(models))
	for _, m := range models {
		counts[m.Source+":"+m.RepoID]++
	}
	for i := range models {
		base := models[i].Source + ":" + models[i].RepoID
		if counts[base] == 1 {
			models[i].ID = base
			continue
		}
		h := sha256.Sum256([]byte(models[i].Path))
		models[i].ID = base + "#" + hex.EncodeToString(h[:4])
	}
}

func matchesAnySeedPath(realTarget string, seedingPaths []string) (string, bool) {
	var targetInodes map[fileInodeKey]bool
	var targetFileInfos []os.FileInfo
	collectTargetInodes := func() (map[fileInodeKey]bool, []os.FileInfo) {
		if targetInodes != nil {
			return targetInodes, targetFileInfos
		}
		targetInodes = make(map[fileInodeKey]bool)
		fi, err := os.Stat(realTarget)
		if err != nil {
			return targetInodes, targetFileInfos
		}
		if !fi.IsDir() {
			if k, _, ok := fileInodeInfo(realTarget, fi); ok {
				targetInodes[k] = true
			} else if fi.Mode().IsRegular() {
				targetFileInfos = append(targetFileInfos, fi)
			}
			return targetInodes, targetFileInfos
		}
		_ = filepath.WalkDir(realTarget, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
				if k, _, ok := fileInodeInfo(p, info); ok {
					targetInodes[k] = true
				} else {
					targetFileInfos = append(targetFileInfos, info)
				}
			}
			return nil
		})
		return targetInodes, targetFileInfos
	}

	for _, sp := range seedingPaths {
		trimmed := strings.TrimSpace(sp)
		if trimmed == "" {
			continue
		}
		canonSeed := canonicalPathBestEffort(trimmed)
		if canonSeed == "" {
			continue
		}
		if sameExistingPath(realTarget, canonSeed) ||
			isStrictlyWithinExistingDir(realTarget, canonSeed) ||
			isStrictlyWithinExistingDir(canonSeed, realTarget) {
			return trimmed, true
		}
		// Check hardlink / symlink-resolved file overlap if canonSeed exists on disk.
		sfi, err := os.Stat(canonSeed)
		if err != nil {
			continue
		}
		inodes, fallbackFIs := collectTargetInodes()
		if len(inodes) == 0 && len(fallbackFIs) == 0 {
			continue
		}
		matchesFile := func(filePath string, info os.FileInfo) bool {
			if !info.Mode().IsRegular() {
				return false
			}
			if k, _, ok := fileInodeInfo(filePath, info); ok && inodes[k] {
				return true
			}
			for _, tfi := range fallbackFIs {
				if os.SameFile(info, tfi) {
					return true
				}
			}
			return false
		}
		if !sfi.IsDir() {
			if matchesFile(canonSeed, sfi) {
				return trimmed, true
			}
			continue
		}
		matchedFile := false
		_ = filepath.WalkDir(canonSeed, func(p string, d fs.DirEntry, walkErr error) error {
			if matchedFile || walkErr != nil || d.IsDir() {
				return nil
			}
			if info, err := os.Stat(p); err == nil && matchesFile(p, info) {
				matchedFile = true
				return filepath.SkipAll
			}
			return nil
		})
		if matchedFile {
			return trimmed, true
		}
	}
	return "", false
}

func isProtectedSystemPath(realPath string) bool {
	cleaned := filepath.Clean(realPath)
	// Filesystem root: "/" on Unix, "C:\" on Windows.
	if filepath.Dir(cleaned) == cleaned {
		return true
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		canonHome := canonicalPathBestEffort(home)
		if canonHome != "" && sameExistingPath(cleaned, canonHome) {
			return true
		}
	}
	return false
}

func sameExistingPath(a, b string) bool {
	if pathsEqual(a, b) {
		return true
	}
	fa, errA := os.Stat(a)
	if errA != nil {
		return false
	}
	fb, errB := os.Stat(b)
	if errB != nil {
		return false
	}
	return os.SameFile(fa, fb)
}

func isStrictlyWithinExistingDir(root, target string) bool {
	if sameExistingPath(root, target) {
		return false
	}
	if isStrictlyWithinDir(root, target) {
		return true
	}
	// Walk target's parent chain using os.SameFile to support case-insensitive filesystems
	// such as macOS APFS and Windows NTFS when casing differs between root and target.
	cur := filepath.Clean(target)
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		if sameExistingPath(root, parent) {
			return true
		}
		cur = parent
	}
}

func isStrictlyWithinDir(root, target string) bool {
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

func pathsEqual(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func canonicalPathBestEffort(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return ""
	}
	if realP, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(realP)
	}
	return filepath.Clean(abs)
}

func dedupePaths(paths []string) []string {
	seen := make(map[string]bool, len(paths))
	var out []string
	for _, p := range paths {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		key := canonicalPathBestEffort(trimmed)
		if key == "" {
			key = filepath.Clean(trimmed)
		}
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, trimmed)
	}
	return out
}

func appendUnique(list []string, item string) []string {
	for _, existing := range list {
		if existing == item {
			return list
		}
	}
	return append(list, item)
}
