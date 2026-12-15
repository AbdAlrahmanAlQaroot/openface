package syndicate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

const (
	maxSHA256SumsBytes        int64 = 16 * 1024 * 1024
	maxMirrorPathSegmentBytes       = 128
)

// ErrPathTraversal is returned when a catalog entry or checksum list attempts
// directory traversal, hidden dotfile overwrite, or invalid filesystem path segments.
var ErrPathTraversal = errors.New("syndicate: rejected unsafe or path-traversal segment")

// GitMirrorSummary summarizes a deterministic offline Git-native catalog mirror export
// ready for `git commit && git push` to GitHub, Codeberg, or Radicle (`rad`).
type GitMirrorSummary struct {
	OutputDir     string    `json:"output_dir"`
	EntryCount    int       `json:"entry_count"`
	ManifestFiles int       `json:"manifest_files"`
	TotalFiles    int       `json:"total_files"`
	SHA256Sums    string    `json:"sha256sums_path"`
	GeneratedAt   time.Time `json:"generated_at"`
}

// ExportGitMirror exports a deterministic, completely offline Git-native catalog mirror
// into dir using atomic temp+rename writes:
//   - catalog.jsonl (sorted verified entries)
//   - manifests/<type>/<org>/<repo>.json (strictly path-traversal hardened)
//   - README.md (live archival counts + offline verification instructions)
//   - SHA256SUMS.txt (lexicographically sorted SHA-256 checksums of every exported file)
func ExportGitMirror(dir string, entries []catalog.Entry, baseURL string, now time.Time) (*GitMirrorSummary, error) {
	cleanDir := strings.TrimSpace(dir)
	if cleanDir == "" {
		return nil, errors.New("syndicate: git mirror output directory is required")
	}
	absDir, err := filepath.Abs(cleanDir)
	if err != nil {
		return nil, fmt.Errorf("syndicate: resolve git mirror dir: %w", err)
	}
	if err := os.MkdirAll(absDir, 0o755); err != nil {
		return nil, fmt.Errorf("syndicate: create git mirror dir: %w", err)
	}
	realDir, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return nil, fmt.Errorf("syndicate: resolve real git mirror dir: %w", err)
	}

	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	verified := filterAndSortVerifiedEntries(entries)
	if len(verified) == 0 {
		return nil, errors.New("syndicate: no verified catalog entries to export")
	}

	absManifestsRoot := filepath.Join(absDir, "manifests")
	writtenHashes := make(map[string]string, len(verified)+2)
	usedLowerPaths := make(map[string]bool, len(verified))

	type plannedFile struct {
		relPath string
		absPath string
		data    []byte
	}
	planned := make([]plannedFile, 0, len(verified)+2)

	var (
		jsonlBuf     bytes.Buffer
		modelCount   int
		datasetCount int
		tier0Count   int
		rescuedCount int
		totalBytes   int64
	)

	for _, e := range verified {
		relManifestPath, err := safeGitMirrorManifestRelPath(e, usedLowerPaths)
		if err != nil {
			return nil, err
		}
		absManifestPath := filepath.Join(absDir, filepath.FromSlash(relManifestPath))
		relCheck, err := filepath.Rel(absManifestsRoot, absManifestPath)
		if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
			return nil, fmt.Errorf("%w: manifest path %q escapes manifests directory", ErrPathTraversal, relManifestPath)
		}

		manifestBytes, err := marshalJSONIndentNoEscape(e.Manifest)
		if err != nil {
			return nil, fmt.Errorf("syndicate: marshal manifest %s: %w", e.Manifest.RepoID, err)
		}
		planned = append(planned, plannedFile{
			relPath: relManifestPath,
			absPath: absManifestPath,
			data:    manifestBytes,
		})

		line, err := marshalJSONNoEscape(e)
		if err != nil {
			return nil, fmt.Errorf("syndicate: encode catalog.jsonl entry %s: %w", e.Manifest.RepoID, err)
		}
		jsonlBuf.Write(line)
		jsonlBuf.WriteByte('\n')

		if normalizedRepoType(e.Manifest.RepoType) == "dataset" {
			datasetCount++
		} else {
			modelCount++
		}
		if e.Manifest.Tier == 0 {
			tier0Count++
		}
		if catalog.IsRescuedUpstream(e.UpstreamStatus) {
			rescuedCount++
		}
		if e.Manifest.TotalSizeBytes > 0 {
			totalBytes += e.Manifest.TotalSizeBytes
		}
	}

	planned = append(planned, plannedFile{
		relPath: "catalog.jsonl",
		absPath: filepath.Join(absDir, "catalog.jsonl"),
		data:    jsonlBuf.Bytes(),
	})

	readme := buildGitMirrorREADME(normalizeBaseURL(baseURL), now, len(verified), modelCount, datasetCount, tier0Count, rescuedCount, totalBytes)
	planned = append(planned, plannedFile{
		relPath: "README.md",
		absPath: filepath.Join(absDir, "README.md"),
		data:    []byte(readme),
	})

	// Write all planned files atomically after verifying parent dirs stay within realDir (no symlink escape).
	keepManifestExact := make(map[string]bool, len(verified))
	keepManifestByLower := make(map[string]string, len(verified))
	for _, pf := range planned {
		safeDest, err := ensureSafeGitMirrorWritePath(absDir, realDir, pf.relPath)
		if err != nil {
			return nil, err
		}
		if err := atomicWriteFile(safeDest, pf.data, 0o644); err != nil {
			return nil, err
		}
		sum := sha256.Sum256(pf.data)
		writtenHashes[pf.relPath] = hex.EncodeToString(sum[:])
		if strings.HasPrefix(pf.relPath, "manifests/") {
			keepManifestExact[pf.relPath] = true
			keepManifestByLower[strings.ToLower(pf.relPath)] = safeDest
		}
	}

	// Prune stale regular .json manifest files left behind by prior exports (never following symlinks)
	// and remove any emptied subdirectories under <realDir>/manifests before writing SHA256SUMS.txt.
	if err := pruneStaleGitMirrorManifests(realDir, keepManifestExact, keepManifestByLower); err != nil {
		return nil, err
	}

	// Build lexicographically sorted SHA256SUMS.txt covering every exported file.
	relPaths := make([]string, 0, len(writtenHashes))
	for p := range writtenHashes {
		relPaths = append(relPaths, p)
	}
	sort.Strings(relPaths)

	var sumsBuf bytes.Buffer
	for _, p := range relPaths {
		fmt.Fprintf(&sumsBuf, "%s  %s\n", writtenHashes[p], p)
	}
	sumsDest, err := ensureSafeGitMirrorWritePath(absDir, realDir, "SHA256SUMS.txt")
	if err != nil {
		return nil, err
	}
	if err := atomicWriteFile(sumsDest, sumsBuf.Bytes(), 0o644); err != nil {
		return nil, err
	}
	sumsPath := filepath.Join(absDir, "SHA256SUMS.txt")

	return &GitMirrorSummary{
		OutputDir:     absDir,
		EntryCount:    len(verified),
		ManifestFiles: len(verified),
		TotalFiles:    len(relPaths) + 1, // includes SHA256SUMS.txt
		SHA256Sums:    sumsPath,
		GeneratedAt:   now,
	}, nil
}

// VerifyGitMirrorSHA256Sums verifies every file listed in `<dir>/SHA256SUMS.txt` offline
// with zero private keys, strictly rejecting path-traversal entries, symlinks/non-regular
// files, symlinked parent directories escaping the mirror root, and hash mismatches.
func VerifyGitMirrorSHA256Sums(dir string) (int, error) {
	absDir, err := filepath.Abs(strings.TrimSpace(dir))
	if err != nil {
		return 0, err
	}
	realDir, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return 0, fmt.Errorf("syndicate: resolve mirror root: %w", err)
	}
	sumsPath := filepath.Join(absDir, "SHA256SUMS.txt")
	sumsInfo, err := os.Lstat(sumsPath)
	if err != nil {
		return 0, fmt.Errorf("syndicate: stat SHA256SUMS.txt: %w", err)
	}
	if !sumsInfo.Mode().IsRegular() {
		return 0, fmt.Errorf("%w: SHA256SUMS.txt is not a regular file", ErrPathTraversal)
	}
	if sumsInfo.Size() > maxSHA256SumsBytes {
		return 0, fmt.Errorf("%w: SHA256SUMS.txt exceeds %d byte cap", ErrCatalogSizeLimitExceeded, maxSHA256SumsBytes)
	}
	sumsFile, err := os.Open(sumsPath)
	if err != nil {
		return 0, fmt.Errorf("syndicate: open SHA256SUMS.txt: %w", err)
	}
	raw, readErr := io.ReadAll(io.LimitReader(sumsFile, maxSHA256SumsBytes+1))
	_ = sumsFile.Close()
	if readErr != nil {
		return 0, fmt.Errorf("syndicate: read SHA256SUMS.txt: %w", readErr)
	}
	if int64(len(raw)) > maxSHA256SumsBytes {
		return 0, fmt.Errorf("%w: SHA256SUMS.txt exceeds %d byte cap", ErrCatalogSizeLimitExceeded, maxSHA256SumsBytes)
	}
	lines := strings.Split(string(raw), "\n")
	verified := 0
	seenPaths := make(map[string]bool, len(lines))
	for idx, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.SplitN(line, "  ", 2)
		if len(parts) != 2 {
			return verified, fmt.Errorf("syndicate: malformed SHA256SUMS.txt line %d", idx+1)
		}
		wantHex := strings.ToLower(strings.TrimSpace(parts[0]))
		relPath := strings.TrimSpace(parts[1])
		if !isLowerHex(wantHex, 64) {
			return verified, fmt.Errorf("syndicate: invalid sha256 hex on line %d", idx+1)
		}
		if err := validateSafeRelativeMirrorPath(relPath); err != nil {
			return verified, err
		}
		if seenPaths[relPath] {
			return verified, fmt.Errorf("syndicate: duplicate path %q in SHA256SUMS.txt on line %d", relPath, idx+1)
		}
		seenPaths[relPath] = true

		// Lstat every parent directory component so intra-root symlinked parent dirs
		// (e.g. manifests/model/evil -> manifests/model/Qwen) are strictly rejected.
		segs := strings.Split(relPath, "/")
		curParent := absDir
		for i := 0; i < len(segs)-1; i++ {
			curParent = filepath.Join(curParent, segs[i])
			pfi, perr := os.Lstat(curParent)
			if perr != nil {
				return verified, fmt.Errorf("syndicate: stat mirrored parent dir %q: %w", strings.Join(segs[:i+1], "/"), perr)
			}
			if pfi.Mode()&os.ModeSymlink != 0 || !pfi.IsDir() {
				return verified, fmt.Errorf("%w: mirrored parent directory %q is a symlink or non-directory", ErrPathTraversal, strings.Join(segs[:i+1], "/"))
			}
		}

		target := filepath.Join(absDir, filepath.FromSlash(relPath))
		relCheck, err := filepath.Rel(absDir, target)
		if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
			return verified, fmt.Errorf("%w: checksum path %q escapes mirror root", ErrPathTraversal, relPath)
		}
		fi, err := os.Lstat(target)
		if err != nil {
			return verified, fmt.Errorf("syndicate: stat mirrored file %s: %w", relPath, err)
		}
		if !fi.Mode().IsRegular() {
			return verified, fmt.Errorf("%w: mirrored file %q is not a regular file", ErrPathTraversal, relPath)
		}
		realTarget, err := filepath.EvalSymlinks(target)
		if err != nil {
			return verified, fmt.Errorf("%w: resolve mirrored file %q: %v", ErrPathTraversal, relPath, err)
		}
		realRel, err := filepath.Rel(realDir, realTarget)
		if err != nil || realRel == "." || realRel == ".." || strings.HasPrefix(realRel, ".."+string(filepath.Separator)) || filepath.IsAbs(realRel) {
			return verified, fmt.Errorf("%w: mirrored file %q resolves outside mirror root", ErrPathTraversal, relPath)
		}
		mf, err := os.Open(realTarget)
		if err != nil {
			return verified, fmt.Errorf("syndicate: open mirrored file %s: %w", relPath, err)
		}
		h := sha256.New()
		_, copyErr := io.Copy(h, mf)
		closeErr := mf.Close()
		if copyErr != nil {
			return verified, fmt.Errorf("syndicate: read mirrored file %s: %w", relPath, copyErr)
		}
		if closeErr != nil {
			return verified, fmt.Errorf("syndicate: close mirrored file %s: %w", relPath, closeErr)
		}
		if hex.EncodeToString(h.Sum(nil)) != wantHex {
			return verified, fmt.Errorf("syndicate: sha256 mismatch for %s", relPath)
		}
		verified++
	}
	if verified == 0 {
		return 0, errors.New("syndicate: SHA256SUMS.txt contained zero entries")
	}
	return verified, nil
}

func safeGitMirrorManifestRelPath(e catalog.Entry, usedLowerPaths map[string]bool) (string, error) {
	rawType := strings.ToLower(strings.TrimSpace(e.Manifest.RepoType))
	if rawType == "" {
		rawType = "model"
	}
	if rawType != "model" && rawType != "dataset" {
		return "", fmt.Errorf("%w: unsupported repo_type %q", ErrPathTraversal, e.Manifest.RepoType)
	}

	rawRepoID := strings.TrimSpace(e.Manifest.RepoID)
	if rawRepoID == "" || strings.HasPrefix(rawRepoID, "/") || strings.HasSuffix(rawRepoID, "/") || strings.Contains(rawRepoID, "\\") {
		return "", fmt.Errorf("%w: invalid repo_id %q", ErrPathTraversal, e.Manifest.RepoID)
	}
	segs := strings.Split(rawRepoID, "/")
	var org, repo string
	switch len(segs) {
	case 1:
		org = "_"
		repo = segs[0]
	case 2:
		org = segs[0]
		repo = segs[1]
	default:
		return "", fmt.Errorf("%w: repo_id %q must have 1 or 2 path segments", ErrPathTraversal, e.Manifest.RepoID)
	}

	if err := validateMirrorPathSegment(org); err != nil {
		return "", fmt.Errorf("%w: org %q in repo_id %q: %v", ErrPathTraversal, org, e.Manifest.RepoID, err)
	}
	if err := validateMirrorPathSegment(repo); err != nil {
		return "", fmt.Errorf("%w: repo %q in repo_id %q: %v", ErrPathTraversal, repo, e.Manifest.RepoID, err)
	}

	baseStem := repo
	if rawSub := strings.TrimSpace(e.Manifest.Subset); rawSub != "" {
		if strings.Contains(rawSub, "..") || strings.ContainsAny(rawSub, "/\\\x00") {
			return "", fmt.Errorf("%w: unsafe subset %q", ErrPathTraversal, e.Manifest.Subset)
		}
		cleanSub := torrentpack.SanitizeSubsetLabel(rawSub)
		if err := validateMirrorPathSegment(cleanSub); err != nil {
			return "", fmt.Errorf("%w: sanitized subset %q: %v", ErrPathTraversal, cleanSub, err)
		}
		baseStem = repo + "--" + cleanSub
	}

	makeRel := func(disambigSuffix string) string {
		return fmt.Sprintf("manifests/%s/%s/%s", rawType, org, formatBoundedMirrorJSONFilename(baseStem, disambigSuffix))
	}

	rel := makeRel("")
	lowerRel := strings.ToLower(rel)
	if usedLowerPaths[lowerRel] {
		ih2 := strings.ToLower(strings.TrimSpace(e.Manifest.InfoHashV2))
		if len(ih2) >= 8 {
			rel = makeRel("--" + ih2[:8])
			lowerRel = strings.ToLower(rel)
		}
		if usedLowerPaths[lowerRel] && len(ih2) >= 16 {
			rel = makeRel("--" + ih2[:16])
			lowerRel = strings.ToLower(rel)
		}
		for seq := 2; usedLowerPaths[lowerRel]; seq++ {
			prefix := ih2
			if len(prefix) > 8 {
				prefix = prefix[:8]
			}
			if prefix != "" {
				rel = makeRel(fmt.Sprintf("--%s-%d", prefix, seq))
			} else {
				rel = makeRel(fmt.Sprintf("--%d", seq))
			}
			lowerRel = strings.ToLower(rel)
		}
	}
	if err := validateSafeRelativeMirrorPath(rel); err != nil {
		return "", err
	}
	usedLowerPaths[lowerRel] = true
	return rel, nil
}

func formatBoundedMirrorJSONFilename(baseStem, disambigSuffix string) string {
	const ext = ".json"
	candidate := baseStem + disambigSuffix + ext
	if len(candidate) <= maxMirrorPathSegmentBytes {
		return candidate
	}
	sum := sha256.Sum256([]byte(baseStem))
	hashTag := "--" + hex.EncodeToString(sum[:8]) // 18 bytes ("--" + 16 hex)
	maxPrefix := maxMirrorPathSegmentBytes - len(hashTag) - len(disambigSuffix) - len(ext)
	if maxPrefix < 1 {
		h := hex.EncodeToString(sum[:8])
		if len(h)+len(disambigSuffix)+len(ext) <= maxMirrorPathSegmentBytes {
			return h + disambigSuffix + ext
		}
		sum2 := sha256.Sum256([]byte(baseStem + "\x00" + disambigSuffix))
		return "m-" + hex.EncodeToString(sum2[:16]) + ext
	}
	for maxPrefix > 0 && !utf8.RuneStart(baseStem[maxPrefix]) {
		maxPrefix--
	}
	prefix := strings.TrimRight(baseStem[:maxPrefix], " .-")
	if prefix == "" {
		return "m" + hashTag + disambigSuffix + ext
	}
	return prefix + hashTag + disambigSuffix + ext
}

func ensureSafeGitMirrorWritePath(absDir, realDir, relPath string) (string, error) {
	if err := validateSafeRelativeMirrorPath(relPath); err != nil {
		return "", err
	}
	parts := strings.Split(relPath, "/")
	cur := absDir
	for i := 0; i < len(parts)-1; i++ {
		cur = filepath.Join(cur, parts[i])
		lfi, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				if mkErr := os.Mkdir(cur, 0o755); mkErr != nil && !os.IsExist(mkErr) {
					return "", fmt.Errorf("syndicate: create mirror parent dir %s: %w", cur, mkErr)
				}
				lfi, err = os.Lstat(cur)
				if err != nil {
					return "", fmt.Errorf("syndicate: stat mirror parent dir %s: %w", cur, err)
				}
			} else {
				return "", fmt.Errorf("syndicate: stat mirror parent dir %s: %w", cur, err)
			}
		}
		if lfi.Mode()&os.ModeSymlink != 0 || !lfi.IsDir() {
			return "", fmt.Errorf("%w: mirror parent directory %q is a symlink or non-directory", ErrPathTraversal, strings.Join(parts[:i+1], "/"))
		}
	}
	realParent, err := filepath.EvalSymlinks(cur)
	if err != nil {
		return "", fmt.Errorf("%w: resolve mirror parent dir for %q: %v", ErrPathTraversal, relPath, err)
	}
	if realParent != realDir {
		relCheck, rerr := filepath.Rel(realDir, realParent)
		if rerr != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
			return "", fmt.Errorf("%w: mirror parent dir for %q escapes mirror root", ErrPathTraversal, relPath)
		}
	}
	destPath := filepath.Join(realParent, parts[len(parts)-1])
	if lfi, err := os.Lstat(destPath); err == nil {
		if lfi.Mode()&os.ModeSymlink != 0 || lfi.IsDir() {
			return "", fmt.Errorf("%w: mirror target %q is a symlink or directory", ErrPathTraversal, relPath)
		}
	}
	return destPath, nil
}

func pruneStaleGitMirrorManifests(realDir string, keepExact map[string]bool, keepByLower map[string]string) error {
	manifestsRoot := filepath.Join(realDir, "manifests")
	lfi, err := os.Lstat(manifestsRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("syndicate: stat manifests dir for pruning: %w", err)
	}
	if lfi.Mode()&os.ModeSymlink != 0 || !lfi.IsDir() {
		return fmt.Errorf("%w: manifests directory is a symlink or non-directory", ErrPathTraversal)
	}
	_, err = pruneStaleManifestDir(realDir, manifestsRoot, keepExact, keepByLower)
	return err
}

func pruneStaleManifestDir(realDir, curDir string, keepExact map[string]bool, keepByLower map[string]string) (bool, error) {
	entries, err := os.ReadDir(curDir)
	if err != nil {
		return true, fmt.Errorf("syndicate: read dir %s during prune: %w", curDir, err)
	}
	hasRemaining := false
	for _, de := range entries {
		full := filepath.Join(curDir, de.Name())
		lfi, err := os.Lstat(full)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return true, fmt.Errorf("syndicate: lstat %s during prune: %w", full, err)
		}
		if lfi.Mode()&os.ModeSymlink != 0 {
			// Never follow symlinks during pruning.
			hasRemaining = true
			continue
		}
		if lfi.IsDir() {
			childRemaining, err := pruneStaleManifestDir(realDir, full, keepExact, keepByLower)
			if err != nil {
				return true, err
			}
			if !childRemaining {
				if rmErr := os.Remove(full); rmErr != nil && !os.IsNotExist(rmErr) {
					hasRemaining = true
				}
			} else {
				hasRemaining = true
			}
			continue
		}
		if lfi.Mode().IsRegular() && strings.HasSuffix(strings.ToLower(de.Name()), ".json") {
			rel, rerr := filepath.Rel(realDir, full)
			if rerr != nil {
				hasRemaining = true
				continue
			}
			relSlash := filepath.ToSlash(rel)
			keep := keepExact[relSlash]
			if !keep {
				if expPath, ok := keepByLower[strings.ToLower(relSlash)]; ok {
					if expInfo, serr := os.Lstat(expPath); serr == nil && os.SameFile(lfi, expInfo) {
						keep = true
					}
				}
			}
			if !keep {
				if rmErr := os.Remove(full); rmErr != nil && !os.IsNotExist(rmErr) {
					return true, fmt.Errorf("syndicate: remove stale manifest %s: %w", relSlash, rmErr)
				}
				continue
			}
		}
		hasRemaining = true
	}
	return hasRemaining, nil
}

func validateMirrorPathSegment(seg string) error {
	if seg == "" || len(seg) > maxMirrorPathSegmentBytes {
		return fmt.Errorf("segment must be 1..%d bytes", maxMirrorPathSegmentBytes)
	}
	if seg == "." || seg == ".." || strings.HasPrefix(seg, ".") || strings.Contains(seg, "..") {
		return errors.New("dot/traversal segment rejected")
	}
	if strings.HasPrefix(seg, " ") || strings.HasSuffix(seg, " ") || strings.HasSuffix(seg, ".") {
		return errors.New("leading/trailing space or trailing dot segment rejected")
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if c < 0x20 || c == 0x7f || c == '/' || c == '\\' || c == ':' || c == '*' || c == '?' || c == '"' || c == '<' || c == '>' || c == '|' {
			return fmt.Errorf("disallowed character 0x%02x", c)
		}
	}
	base := seg
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	switch strings.ToUpper(strings.TrimRight(base, " ")) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return fmt.Errorf("reserved Windows device name %q rejected", seg)
	}
	return nil
}

func validateSafeRelativeMirrorPath(rel string) error {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") || strings.Contains(rel, "\x00") {
		return fmt.Errorf("%w: invalid relative path %q", ErrPathTraversal, rel)
	}
	for _, seg := range strings.Split(rel, "/") {
		if err := validateMirrorPathSegment(seg); err != nil {
			return fmt.Errorf("%w: segment %q in %q: %v", ErrPathTraversal, seg, rel, err)
		}
	}
	return nil
}

func buildGitMirrorREADME(baseURL string, now time.Time, total, models, datasets, tier0, rescued int, totalBytes int64) string {
	var b strings.Builder
	b.WriteString("# OpenFace Catalog Git Mirror\n\n")
	b.WriteString("Cryptographically signed, offline-verifiable mirror of the OpenFace open-source AI archive catalog.\n")
	b.WriteString("This repository contains **zero private keys** — every manifest carries pinned Ed25519 witness attestations.\n\n")
	b.WriteString("## Snapshot Summary\n\n")
	fmt.Fprintf(&b, "- **Generated (UTC):** `%s`\n", now.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "- **Canonical Gateway:** %s\n", baseURL)
	fmt.Fprintf(&b, "- **Verified Archives:** %d (%d models, %d datasets)\n", total, models, datasets)
	fmt.Fprintf(&b, "- **Tier-0 Core Archives:** %d\n", tier0)
	fmt.Fprintf(&b, "- **Rescued Archives (Deleted/Gated Upstream):** %d\n", rescued)
	fmt.Fprintf(&b, "- **Total Preserved Size:** %s (%d bytes)\n\n", formatHumanBytes(totalBytes), totalBytes)
	b.WriteString("## Files\n\n")
	b.WriteString("- `catalog.jsonl` — Deterministic sorted newline-delimited JSON catalog entries\n")
	b.WriteString("- `manifests/<type>/<org>/<repo>.json` — Individual signed OpenFace v1 manifests\n")
	b.WriteString("- `SHA256SUMS.txt` — Lexicographically sorted SHA-256 digests of every mirrored file\n\n")
	b.WriteString("## Offline Verification\n\n")
	b.WriteString("```bash\n")
	b.WriteString("# 1. Verify file integrity of this Git mirror\n")
	b.WriteString("sha256sum -c SHA256SUMS.txt\n\n")
	b.WriteString("# 2. Verify Ed25519 witness signatures before trusting any manifest or torrent\n")
	b.WriteString("openface verify --manifest manifests/model/<org>/<repo>.json\n")
	b.WriteString("```\n\n")
	b.WriteString("## Mirroring (GitHub / Codeberg / Radicle)\n\n")
	b.WriteString("```bash\n")
	b.WriteString("git add -A && git commit -m \"catalog: snapshot " + now.UTC().Format("2006-01-02T15:04:05Z") + "\"\n")
	b.WriteString("git push origin main\n")
	b.WriteString("# Optional peer-to-peer mirror via Radicle:\n")
	b.WriteString("git push rad main\n")
	b.WriteString("```\n")
	return b.String()
}
