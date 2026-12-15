package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/openface-ai/openface/pkg/hwfit"
	"github.com/openface-ai/openface/pkg/manifest"
)

type exportTargetResult struct {
	TargetName string
	TargetDir  string
	Files      []exportedFile
}

type exportedFile struct {
	RelPath  string
	DestPath string
	Subdir   string
	Mode     string // "hardlink", "symlink", or "copy"
}

func defaultLMStudioModelsDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".lmstudio", "models")
}

func defaultComfyUIDir() string {
	if env := strings.TrimSpace(os.Getenv("COMFYUI_DIR")); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, "ComfyUI")
}

// validateExportPathSegment strictly validates a single path segment for export staging,
// rejecting empty segments, ".", "..", path separators, drive letters/colons, control chars,
// and leading-dot hidden directory traversal tricks.
func validateExportPathSegment(seg string) error {
	if seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "..") {
		return fmt.Errorf("unsafe path segment %q", seg)
	}
	if len(seg) >= 2 && seg[1] == ':' {
		return fmt.Errorf("drive-qualified path segment %q not allowed", seg)
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if c < 0x20 || c == 0x7f || c == '/' || c == '\\' || c == ':' {
			return fmt.Errorf("disallowed character %q in path segment %q", c, seg)
		}
	}
	return nil
}

// safeExportDestPath constructs <rootDir>/<segs...> while guaranteeing that rootDir is created
// cleanly, every segment passes strict validation, and NO intermediate directory or target
// inside rootDir is a symlink escaping realRoot.
func safeExportDestPath(rootDir string, segs ...string) (string, error) {
	if strings.TrimSpace(rootDir) == "" {
		return "", errors.New("export target root directory is empty")
	}
	if len(segs) == 0 {
		return "", errors.New("export destination requires at least one relative segment")
	}
	for _, seg := range segs {
		if err := validateExportPathSegment(seg); err != nil {
			return "", err
		}
	}
	absRoot, err := filepath.Abs(strings.TrimSpace(rootDir))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(absRoot, 0o755); err != nil {
		return "", fmt.Errorf("create export root %s: %w", absRoot, err)
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", fmt.Errorf("resolve export root %s: %w", absRoot, err)
	}
	realRoot = filepath.Clean(realRoot)

	// Walk and verify every intermediate directory strictly inside realRoot.
	cur := realRoot
	for _, seg := range segs[:len(segs)-1] {
		next := filepath.Join(cur, seg)
		if fi, lerr := os.Lstat(next); lerr == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("SECURITY: refusing symlink directory %q inside export target %s", next, realRoot)
			}
			if !fi.IsDir() {
				return "", fmt.Errorf("export path component %q is not a directory", next)
			}
		} else if errors.Is(lerr, os.ErrNotExist) {
			if err := os.Mkdir(next, 0o755); err != nil {
				return "", err
			}
		} else {
			return "", lerr
		}
		cur = next
	}

	dest := filepath.Join(cur, segs[len(segs)-1])
	rel, err := filepath.Rel(realRoot, dest)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("SECURITY: destination %q escapes export root %q", dest, realRoot)
	}
	if fi, lerr := os.Lstat(dest); lerr == nil && fi.IsDir() {
		return "", fmt.Errorf("export destination %q is an existing directory", dest)
	}
	return dest, nil
}

// stageFileZeroCopy stages realSrc into dst using zero-copy hardlink first (works across
// macOS/Linux/Windows without Developer Mode on same volume), falling back to symlink,
// and finally to an independent verified copy across volumes.
// When realSrc and dst already refer to the exact same path or file (e.g. pulling directly
// into an LM Studio or ComfyUI directory), it returns ("existing", nil) immediately without
// removing dst or creating a self-symlink loop.
func stageFileZeroCopy(realSrc, dst string) (string, error) {
	cleanSrc := filepath.Clean(realSrc)
	cleanDst := filepath.Clean(dst)
	if absS, err := filepath.Abs(cleanSrc); err == nil {
		cleanSrc = filepath.Clean(absS)
	}
	if absD, err := filepath.Abs(cleanDst); err == nil {
		cleanDst = filepath.Clean(absD)
	}
	if evalS, err := filepath.EvalSymlinks(cleanSrc); err == nil {
		cleanSrc = filepath.Clean(evalS)
	}
	evalDst := cleanDst
	if ed, err := filepath.EvalSymlinks(cleanDst); err == nil {
		evalDst = filepath.Clean(ed)
	}
	if cleanSrc == cleanDst || cleanSrc == evalDst ||
		(runtime.GOOS == "windows" && (strings.EqualFold(cleanSrc, cleanDst) || strings.EqualFold(cleanSrc, evalDst))) {
		return "existing", nil
	}
	if srcFI, errS := os.Stat(cleanSrc); errS == nil {
		if dstFI, errD := os.Stat(cleanDst); errD == nil && os.SameFile(srcFI, dstFI) {
			return "existing", nil
		}
	}

	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("remove existing destination %s: %w", dst, err)
	}
	if err := os.Link(cleanSrc, dst); err == nil {
		return "hardlink", nil
	}
	if cleanSrc != cleanDst && !(runtime.GOOS == "windows" && strings.EqualFold(cleanSrc, cleanDst)) {
		if err := os.Symlink(cleanSrc, dst); err == nil {
			return "symlink", nil
		}
	}
	if err := copyFileIndependent(cleanSrc, dst); err != nil {
		return "", fmt.Errorf("stage %s -> %s: %w", realSrc, dst, err)
	}
	return "copy", nil
}

// resolveConfinedSourceFile resolves <sourceDir>/<relPath> to its canonical regular file path,
// allowing standard HF cache symlinks from snapshots/<rev>/file -> ../../blobs/<sha> while
// strictly refusing any symlink escaping the pull directory or its verified HF cache blobs directory.
func resolveConfinedSourceFile(sourceDir, relPath string) (string, error) {
	absSrcDir, err := filepath.Abs(sourceDir)
	if err != nil {
		return "", err
	}
	realSrcDir, err := filepath.EvalSymlinks(absSrcDir)
	if err != nil {
		return "", err
	}
	realSrcDir = filepath.Clean(realSrcDir)
	hfBlobsDir, hasHFBlobs := verifyHFCacheSiblingBlobsDir(realSrcDir)

	joined, err := safeJoinUnder(absSrcDir, relPath)
	if err != nil {
		return "", fmt.Errorf("unsafe source path %q: %w", relPath, err)
	}
	realFile, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", err
	}
	realFile = filepath.Clean(realFile)
	inRoot := isPathStrictlyWithinDir(realSrcDir, realFile)
	inBlobs := !inRoot && hasHFBlobs && isPathStrictlyWithinDir(hfBlobsDir, realFile)
	if !inRoot && !inBlobs {
		return "", fmt.Errorf("SECURITY: refusing source symlink %q escaping %q", relPath, realSrcDir)
	}
	fi, err := os.Stat(realFile)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("source %q is not a regular file", relPath)
	}
	return realFile, nil
}

func collectPulledRelPaths(sourceDir string, selectedRelPaths []string) ([]string, error) {
	if len(selectedRelPaths) > 0 {
		out := make([]string, 0, len(selectedRelPaths))
		seen := make(map[string]bool, len(selectedRelPaths))
		for _, p := range selectedRelPaths {
			norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(p)), "/")
			if norm == "" || seen[norm] {
				continue
			}
			if _, err := safeJoinUnder(sourceDir, norm); err != nil {
				return nil, err
			}
			seen[norm] = true
			out = append(out, norm)
		}
		sort.Strings(out)
		return out, nil
	}
	var out []string
	err := filepath.WalkDir(sourceDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".pad" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(sourceDir, p)
		if err != nil {
			return err
		}
		norm := filepath.ToSlash(rel)
		if norm == ".pad" || strings.HasPrefix(norm, ".pad/") || strings.Contains(norm, "/.pad/") {
			return nil
		}
		out = append(out, norm)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

func isMLXRepoOrFiles(repoID string, relPaths []string) bool {
	lowerRepo := strings.ToLower(repoID)
	if strings.HasPrefix(lowerRepo, "mlx-community/") || strings.Contains(lowerRepo, "-mlx") || strings.HasSuffix(lowerRepo, "mlx") {
		return true
	}
	for _, p := range relPaths {
		if strings.HasSuffix(strings.ToLower(p), ".npz") {
			return true
		}
	}
	return false
}

func isLMStudioMLXArtifact(relPath string) bool {
	lower := strings.ToLower(path.Base(relPath))
	switch {
	case strings.HasSuffix(lower, ".safetensors"),
		strings.HasSuffix(lower, ".npz"),
		strings.HasSuffix(lower, ".json"),
		strings.HasSuffix(lower, ".model"),
		strings.HasSuffix(lower, ".tiktoken"),
		strings.HasSuffix(lower, ".jinja"),
		strings.HasSuffix(lower, ".txt"):
		return true
	default:
		return false
	}
}

// exportPulledToLMStudio stages verified .gguf (including mmproj*.gguf) or MLX files into
// <lmstudioDir>/<org>/<repo>/ using zero-copy hardlinks/symlinks (with copy fallback).
func exportPulledToLMStudio(sourceDir, repoID, lmstudioDirOverride string, selectedRelPaths []string) (*exportTargetResult, error) {
	if err := validateRepoID(repoID); err != nil {
		return nil, fmt.Errorf("lmstudio export: %w", err)
	}
	parts := strings.Split(repoID, "/")
	var org, repo string
	switch len(parts) {
	case 1:
		org, repo = "huggingface", parts[0]
	case 2:
		org, repo = parts[0], parts[1]
	default:
		return nil, fmt.Errorf("lmstudio export: invalid repo_id %q", repoID)
	}
	if err := validateExportPathSegment(org); err != nil {
		return nil, fmt.Errorf("lmstudio export: invalid org %q: %w", org, err)
	}
	if err := validateExportPathSegment(repo); err != nil {
		return nil, fmt.Errorf("lmstudio export: invalid repo %q: %w", repo, err)
	}

	rootDir := strings.TrimSpace(lmstudioDirOverride)
	if rootDir == "" {
		rootDir = defaultLMStudioModelsDir()
	}
	if rootDir == "" {
		return nil, errors.New("lmstudio export: cannot determine LM Studio models directory (pass --lmstudio-dir)")
	}

	relPaths, err := collectPulledRelPaths(sourceDir, selectedRelPaths)
	if err != nil {
		return nil, fmt.Errorf("lmstudio export: scan pulled files: %w", err)
	}

	var ggufPaths []string
	for _, rel := range relPaths {
		if strings.HasSuffix(strings.ToLower(rel), ".gguf") {
			ggufPaths = append(ggufPaths, rel)
		}
	}

	var chosen []string
	if len(ggufPaths) > 0 {
		chosen = ggufPaths
	} else if isMLXRepoOrFiles(repoID, relPaths) {
		for _, rel := range relPaths {
			if isLMStudioMLXArtifact(rel) {
				chosen = append(chosen, rel)
			}
		}
	}
	if len(chosen) == 0 {
		return nil, fmt.Errorf("lmstudio export: no .gguf or MLX files found in pulled repository %s", repoID)
	}

	res := &exportTargetResult{
		TargetName: "LM Studio",
		TargetDir:  filepath.Join(rootDir, org, repo),
	}
	for _, rel := range chosen {
		realSrc, err := resolveConfinedSourceFile(sourceDir, rel)
		if err != nil {
			return nil, fmt.Errorf("lmstudio export: %w", err)
		}
		segs := append([]string{org, repo}, strings.Split(rel, "/")...)
		dst, err := safeExportDestPath(rootDir, segs...)
		if err != nil {
			return nil, fmt.Errorf("lmstudio export: %w", err)
		}
		mode, err := stageFileZeroCopy(realSrc, dst)
		if err != nil {
			return nil, fmt.Errorf("lmstudio export: %w", err)
		}
		res.Files = append(res.Files, exportedFile{
			RelPath:  rel,
			DestPath: dst,
			Subdir:   org + "/" + repo,
			Mode:     mode,
		})
	}
	return res, nil
}

// classifyComfyUISubdir determines the ComfyUI `models/<subdir>/` target for a `.safetensors`
// or `.gguf` artifact using directory path hints, filename tokens, and repository ID hints,
// defaulting safely to "checkpoints".
func classifyComfyUISubdir(repoID, relPath string) string {
	norm := strings.ToLower(strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(relPath)), "/"))
	dir := path.Dir(norm)
	base := path.Base(norm)
	repo := strings.ToLower(strings.TrimSpace(repoID))

	// 1. Explicit directory hints in path (e.g. split_files/diffusion_models/..., vae/..., loras/...)
	for _, seg := range strings.Split(dir, "/") {
		switch seg {
		case "loras", "lora", "lycoris":
			return "loras"
		case "vae", "taesd":
			return "vae"
		case "text_encoders", "text_encoder", "clip", "clip_vision":
			return "text_encoders"
		case "diffusion_models", "unet", "transformer":
			return "diffusion_models"
		case "checkpoints", "checkpoint":
			return "checkpoints"
		}
	}

	// 2. Filename hints
	if hasComfyToken(base, "lora") || hasComfyToken(base, "lycoris") || hasComfyToken(base, "dora") || hasComfyToken(base, "locon") {
		return "loras"
	}
	if base == "ae.safetensors" || base == "vae.safetensors" ||
		hasComfyToken(base, "vae") || hasComfyToken(base, "taesd") || hasComfyToken(base, "taef1") {
		return "vae"
	}
	if hasComfyToken(base, "clip") || hasComfyToken(base, "t5xxl") || hasComfyToken(base, "umt5") ||
		hasComfyToken(base, "text_encoder") || strings.Contains(base, "text-encoder") ||
		hasComfyToken(base, "mmproj") {
		return "text_encoders"
	}
	if hasComfyToken(base, "unet") || hasComfyToken(base, "dit") || hasComfyToken(base, "diffusion") ||
		strings.Contains(base, "diffusion_model") || strings.Contains(base, "diffusion-model") {
		return "diffusion_models"
	}

	// 3. Repository ID hints
	if hasComfyToken(repo, "lora") || hasComfyToken(repo, "lycoris") {
		return "loras"
	}
	if hasComfyToken(repo, "vae") {
		return "vae"
	}
	if strings.Contains(repo, "text_encoder") || strings.Contains(repo, "text-encoder") ||
		hasComfyToken(repo, "t5xxl") || hasComfyToken(repo, "umt5") || hasComfyToken(repo, "clip") {
		return "text_encoders"
	}
	if strings.Contains(repo, "diffusion_model") || strings.Contains(repo, "diffusion-model") ||
		hasComfyToken(repo, "unet") ||
		hasComfyToken(repo, "flux") || hasComfyToken(repo, "wan2") || hasComfyToken(repo, "wan2.1") || hasComfyToken(repo, "wan2.2") ||
		hasComfyToken(repo, "hunyuanvideo") || hasComfyToken(repo, "ltx") || hasComfyToken(repo, "chroma") ||
		hasComfyToken(repo, "cosmos") || hasComfyToken(repo, "mochi") || hasComfyToken(repo, "cogvideo") {
		return "diffusion_models"
	}

	return "checkpoints"
}

func hasComfyToken(s, token string) bool {
	if s == "" || token == "" {
		return false
	}
	start := 0
	for {
		idx := strings.Index(s[start:], token)
		if idx < 0 {
			return false
		}
		abs := start + idx
		end := abs + len(token)
		leftOK := abs == 0 || isComfyDelim(s[abs-1])
		rightOK := end == len(s) || isComfyDelim(s[end])
		if leftOK && rightOK {
			return true
		}
		start = abs + 1
	}
}

func isComfyDelim(b byte) bool {
	switch b {
	case '-', '_', '.', '/', ' ':
		return true
	default:
		return false
	}
}

// exportPulledToComfyUI intelligently routes verified .safetensors/.gguf files into
// <comfyUIDir>/models/<checkpoints|diffusion_models|text_encoders|vae|loras>/<filename>
// with strict path-segment & symlink containment and zero-copy hardlink/symlink staging.
func exportPulledToComfyUI(sourceDir, repoID, comfyUIDirOverride string, selectedRelPaths []string) (*exportTargetResult, error) {
	if err := validateRepoID(repoID); err != nil {
		return nil, fmt.Errorf("comfyui export: %w", err)
	}
	rootDir := strings.TrimSpace(comfyUIDirOverride)
	if rootDir == "" {
		rootDir = defaultComfyUIDir()
	}
	if rootDir == "" {
		return nil, errors.New("comfyui export: cannot determine ComfyUI directory (pass --comfyui-dir or set COMFYUI_DIR)")
	}

	relPaths, err := collectPulledRelPaths(sourceDir, selectedRelPaths)
	if err != nil {
		return nil, fmt.Errorf("comfyui export: scan pulled files: %w", err)
	}

	var weights []string
	for _, rel := range relPaths {
		lower := strings.ToLower(rel)
		if strings.HasSuffix(lower, ".safetensors") || strings.HasSuffix(lower, ".gguf") {
			weights = append(weights, rel)
		}
	}
	if len(weights) == 0 {
		return nil, fmt.Errorf("comfyui export: no .safetensors or .gguf files found in pulled repository %s", repoID)
	}

	modelsRoot := filepath.Join(rootDir, "models")
	res := &exportTargetResult{
		TargetName: "ComfyUI",
		TargetDir:  modelsRoot,
	}
	usedDest := make(map[string]bool)
	for _, rel := range weights {
		realSrc, err := resolveConfinedSourceFile(sourceDir, rel)
		if err != nil {
			return nil, fmt.Errorf("comfyui export: %w", err)
		}
		subdir := classifyComfyUISubdir(repoID, rel)
		baseName := path.Base(rel)
		if err := validateExportPathSegment(baseName); err != nil {
			return nil, fmt.Errorf("comfyui export: invalid filename %q: %w", baseName, err)
		}
		key := strings.ToLower(subdir + "/" + baseName)
		if usedDest[key] {
			// Disambiguate duplicate basenames across nested directories safely without slashes.
			flat := strings.ReplaceAll(strings.TrimPrefix(rel, "/"), "/", "--")
			if err := validateExportPathSegment(flat); err != nil {
				return nil, fmt.Errorf("comfyui export: invalid disambiguated filename %q: %w", flat, err)
			}
			baseName = flat
			key = strings.ToLower(subdir + "/" + baseName)
		}
		usedDest[key] = true

		dst, err := safeExportDestPath(modelsRoot, subdir, baseName)
		if err != nil {
			return nil, fmt.Errorf("comfyui export: %w", err)
		}
		mode, err := stageFileZeroCopy(realSrc, dst)
		if err != nil {
			return nil, fmt.Errorf("comfyui export: %w", err)
		}
		res.Files = append(res.Files, exportedFile{
			RelPath:  rel,
			DestPath: dst,
			Subdir:   "models/" + subdir,
			Mode:     mode,
		})
	}
	return res, nil
}

// expandPullVLMCompanions adds the best matching mmproj*.gguf companion from m when matchedPaths
// selects one or more .gguf weights on a VLM repo and noMMProj is false.
func expandPullVLMCompanions(m *manifest.Manifest, matchedPaths []string, vramGB int, noMMProj bool) (expanded []string, added []string) {
	if noMMProj || m == nil || len(matchedPaths) == 0 {
		return matchedPaths, nil
	}
	out := hwfit.ExpandVLMCompanionsForVRAM(m, matchedPaths, vramGB)
	if len(out) <= len(matchedPaths) {
		return matchedPaths, nil
	}
	return out, out[len(matchedPaths):]
}
