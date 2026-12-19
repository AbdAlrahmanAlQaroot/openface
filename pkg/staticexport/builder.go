// Package staticexport builds a self-contained, zero-backend static snapshot of
// the OpenFace web UI and verified catalog for hosting on GitHub Pages,
// Cloudflare Pages, Codeberg Pages, IPFS/IPNS, or offline USB archives.
package staticexport

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

// Options configures a static-site export run.
type Options struct {
	WebDir      string
	OutDir      string
	Entries     []catalog.Entry
	GeneratedAt time.Time
	BaseURL     string
	MaxEntries  int
}

// Result summarizes the artifacts written by Build.
type Result struct {
	OutDir           string
	EntryCount       int
	TotalBytes       int64
	FilesWritten     int
	CatalogSlimBytes int64
	CatalogGzipBytes int64
}

// StaticConfig is written to data/static-config.json to signal static snapshot mode.
type StaticConfig struct {
	StaticMode   bool   `json:"static_mode"`
	GeneratedAt  string `json:"generated_at"`
	TotalEntries int    `json:"total_entries"`
	Version      string `json:"version"`
	BaseURL      string `json:"base_url,omitempty"`
}

// Stats is written to data/stats.json and is wire-compatible with /api/v1/stats.
type Stats struct {
	TotalRepos           int    `json:"total_repos"`
	VerifiedRepos        int    `json:"verified_repos"`
	PendingTargets       int    `json:"pending_targets"`
	TotalModels          int    `json:"total_models"`
	TotalDatasets        int    `json:"total_datasets"`
	TotalBytes           int64  `json:"total_bytes"`
	VerifiedBytes        int64  `json:"verified_bytes"`
	TotalFiles           int64  `json:"total_files"`
	EndangeredCount      int    `json:"endangered_count"`
	PartialSliceRepos    int    `json:"partial_slice_repos"`
	VulnerableCount      int    `json:"vulnerable_count"`
	ImmortalCount        int    `json:"immortal_count"`
	RescuedCount         int    `json:"rescued_count"`
	RescuedRepos         int    `json:"rescued_repos"`
	Tier0Repos           int    `json:"tier0_repos"`
	Tier0CoveragePct     int    `json:"tier0_coverage_pct"`
	ActiveSeeders        int    `json:"active_seeders"`
	ActiveSeedNodes      int    `json:"active_seed_nodes"`
	ActiveSyncingNodes   int    `json:"active_syncing_nodes"`
	MaxSwarmSeeders      int    `json:"max_swarm_seeders"`
	ActiveSwarmSeeders   int    `json:"active_swarm_seeders"`
	ActiveSwarmLeechers  int    `json:"active_swarm_leechers"`
	VerifiedWitnessCount int    `json:"verified_witness_count"`
	QueuedJobs           int    `json:"queued_jobs"`
	UniqueOrgs           int    `json:"unique_orgs"`
	GeneratedAt          string `json:"generated_at"`
}

// SlimManifest omits Manifest.Files so data/catalog-slim.json stays compact for browser search.
type SlimManifest struct {
	RepoID         string                 `json:"repo_id"`
	RepoType       string                 `json:"repo_type"`
	Revision       string                 `json:"revision,omitempty"`
	CommitSHA      string                 `json:"commit_sha,omitempty"`
	Subset         string                 `json:"subset,omitempty"`
	PartIndex      int                    `json:"part_index,omitempty"`
	PartTotal      int                    `json:"part_total,omitempty"`
	Tier           int                    `json:"tier"`
	License        string                 `json:"license,omitempty"`
	Tags           []string               `json:"tags,omitempty"`
	Summary        string                 `json:"summary,omitempty"`
	TotalBytes     int64                  `json:"total_bytes"`
	TotalSizeBytes int64                  `json:"total_size_bytes"`
	FileCount      int                    `json:"file_count"`
	PieceLength    int64                  `json:"piece_length,omitempty"`
	InfoHashV1     string                 `json:"infohash_v1,omitempty"`
	InfoHashV2     string                 `json:"infohash_v2,omitempty"`
	MagnetURI      string                 `json:"magnet_uri,omitempty"`
	Security       manifest.SecurityAudit `json:"security"`
	CreatedAt      time.Time              `json:"created_at,omitzero"`
}

// SlimEntry represents one verified catalog entry inside data/catalog-slim.json.
// It carries both canonical catalog.Entry JSON fields rendered by web/app.js and
// static-index metadata (status, formats, repo_key, detail_path).
type SlimEntry struct {
	Status            string               `json:"status"`
	HasTorrentBlob    bool                 `json:"has_torrent_blob"`
	Tier              int                  `json:"tier"`
	OfficialOrg       bool                 `json:"official_org"`
	VerifiedOrg       bool                 `json:"verified_org"`
	Health            catalog.HealthStatus `json:"health"`
	UpstreamStatus    string               `json:"upstream_status,omitempty"`
	UpstreamAhead     bool                 `json:"upstream_ahead,omitempty"`
	UpstreamCommitSHA string               `json:"upstream_commit_sha,omitempty"`
	UpstreamLatestRev string               `json:"upstream_latest_rev,omitempty"`
	ActiveSeeders     int                  `json:"active_seeders"`
	SeederCount       int                  `json:"seeder_count"`
	SyncingCount      int                  `json:"syncing_count,omitempty"`
	TrackerLeechers   int                  `json:"tracker_leechers,omitempty"`
	FileCount         int                  `json:"file_count"`
	MinQuantBytes     int64                `json:"min_quant_bytes,omitempty"`
	MinGGUFBytes      int64                `json:"min_gguf_bytes,omitempty"`
	VerifiedWitnesses int                  `json:"verified_witnesses"`
	HasPickleFiles    bool                 `json:"has_pickle_files,omitempty"`
	HasPythonCode     bool                 `json:"has_python_code,omitempty"`
	SliceHealth       *catalog.SliceHealth  `json:"slice_health,omitempty"`
	RevisionCount     int                   `json:"revision_count,omitempty"`
	Drift             *catalog.DriftSummary `json:"drift,omitempty"`
	Formats           []string              `json:"formats,omitempty"`
	RepoKey           string               `json:"repo_key"`
	DetailPath        string               `json:"detail_path"`
	UpdatedAt         time.Time            `json:"updated_at,omitzero"`
	Manifest          SlimManifest         `json:"manifest"`
}

// ManifestFile records the size and SHA-256 digest of a generated data file.
type ManifestFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// DataManifest is written to data/manifest.json for offline integrity auditing.
type DataManifest struct {
	Version     string         `json:"version"`
	GeneratedAt string         `json:"generated_at"`
	EntryCount  int            `json:"entry_count"`
	Files       []ManifestFile `json:"files"`
}

const (
	staticMetaTag = `<meta name="openface-static" content="1">`
)

var (
	headOpenTagRe   = regexp.MustCompile(`(?i)<head(?:\s[^>]*)?>`)
	staticMetaExist = regexp.MustCompile(`(?i)<meta\s+[^>]*name\s*=\s*["']openface-static["']`)

	requiredWebAssets = []string{
		"index.html",
		"app.js",
	}
	optionalWebAssets = []string{
		"styles.css",
		"guides.js",
		"i18n.js",
		"theme-init.js",
		"logo.png",
		"og-card.png",
		"privacy.html",
		"terms.html",
		"takedown.html",
		"robots.txt",
		"site-config.json",
		"install.sh",
		"install.ps1",
		"agent-setup.txt",
	}
)

// RepoKey computes the canonical lowercase key identifying a repository (and optional subset).
func RepoKey(repoType, repoID, subset string) string {
	rt := normalizeRepoType(repoType)
	id := strings.ToLower(strings.TrimSpace(repoID))
	sub := strings.ToLower(strings.TrimSpace(subset))
	if sub != "" {
		return rt + "/" + id + "::" + sub
	}
	return rt + "/" + id
}

// DetailPath returns the deterministic sharded relative path under data/repos/ for repoKey.
func DetailPath(repoKey string) string {
	sum := sha256.Sum256([]byte(repoKey))
	hexSum := hex.EncodeToString(sum[:])
	return path.Join("data", "repos", hexSum[:2], hexSum[:16]+".json")
}

// Build exports a deterministic static snapshot of the OpenFace frontend and verified catalog.
func Build(opts Options) (Result, error) {
	webDir := strings.TrimSpace(opts.WebDir)
	outDir := strings.TrimSpace(opts.OutDir)
	if webDir == "" {
		return Result{}, errors.New("staticexport: WebDir is required")
	}
	if outDir == "" {
		return Result{}, errors.New("staticexport: OutDir is required")
	}

	absWeb, err := filepath.Abs(webDir)
	if err != nil {
		return Result{}, fmt.Errorf("staticexport: resolve WebDir: %w", err)
	}
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		return Result{}, fmt.Errorf("staticexport: resolve OutDir: %w", err)
	}
	absWeb = filepath.Clean(absWeb)
	absOut = filepath.Clean(absOut)

	// Refuse overlapping WebDir and OutDir so source assets are never mutated or recursively copied.
	if absOut == absWeb || isSubpath(absWeb, absOut) || isSubpath(absOut, absWeb) {
		return Result{}, fmt.Errorf("staticexport: OutDir (%s) must not overlap WebDir (%s)", absOut, absWeb)
	}

	webInfo, err := os.Lstat(absWeb)
	if err != nil {
		return Result{}, fmt.Errorf("staticexport: stat WebDir: %w", err)
	}
	if webInfo.Mode()&os.ModeSymlink != 0 {
		return Result{}, fmt.Errorf("staticexport: refusing symlink WebDir %q", absWeb)
	}
	if !webInfo.IsDir() {
		return Result{}, fmt.Errorf("staticexport: WebDir %q is not a directory", absWeb)
	}

	if outInfo, statErr := os.Lstat(absOut); statErr == nil {
		if outInfo.Mode()&os.ModeSymlink != 0 {
			return Result{}, fmt.Errorf("staticexport: refusing symlink OutDir %q", absOut)
		}
		if !outInfo.IsDir() {
			return Result{}, fmt.Errorf("staticexport: OutDir %q exists and is not a directory", absOut)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return Result{}, fmt.Errorf("staticexport: stat OutDir: %w", statErr)
	}

	// Resolve symlinks on WebDir and on the nearest existing ancestor of OutDir so
	// intermediate symlinks cannot bypass overlap detection.
	realWeb, err := filepath.EvalSymlinks(absWeb)
	if err != nil {
		return Result{}, fmt.Errorf("staticexport: resolve real WebDir: %w", err)
	}
	realOut, err := resolveRealPathOrAncestor(absOut)
	if err != nil {
		return Result{}, fmt.Errorf("staticexport: resolve real OutDir: %w", err)
	}
	realWeb = filepath.Clean(realWeb)
	realOut = filepath.Clean(realOut)
	if realOut == realWeb || isSubpath(realWeb, realOut) || isSubpath(realOut, realWeb) {
		return Result{}, fmt.Errorf("staticexport: OutDir (%s -> %s) must not overlap WebDir (%s -> %s)", absOut, realOut, absWeb, realWeb)
	}

	if err := os.MkdirAll(filepath.Join(absOut, "data", "repos"), 0o755); err != nil {
		return Result{}, fmt.Errorf("staticexport: create OutDir: %w", err)
	}

	genAt := opts.GeneratedAt
	if genAt.IsZero() {
		genAt = time.Now().UTC()
	}
	genAt = genAt.UTC().Truncate(time.Second)
	genAtStr := genAt.Format(time.RFC3339)

	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL != "" && !strings.HasPrefix(baseURL, "https://") && !strings.HasPrefix(baseURL, "http://") {
		return Result{}, fmt.Errorf("staticexport: BaseURL must start with https:// or http:// (got %q)", opts.BaseURL)
	}

	res := Result{OutDir: absOut}
	writeOut := func(relPath string, data []byte) error {
		dst := filepath.Join(absOut, filepath.FromSlash(relPath))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := writeFileNoSymlink(dst, data, 0o644); err != nil {
			return err
		}
		res.FilesWritten++
		res.TotalBytes += int64(len(data))
		return nil
	}

	// 1. Copy web assets (refusing symlinks, injecting static meta tag into copied index.html,
	//    and rewriting root-relative static asset/page URLs so subpath deployments work).
	for _, name := range requiredWebAssets {
		raw, err := readRegularFileNoSymlink(filepath.Join(absWeb, name))
		if err != nil {
			return Result{}, fmt.Errorf("staticexport: required web asset %s: %w", name, err)
		}
		if name == "index.html" {
			raw, err = injectStaticMetaTag(raw)
			if err != nil {
				return Result{}, err
			}
			raw = rewriteStaticHTMLPaths(raw)
		}
		if err := writeOut(name, raw); err != nil {
			return Result{}, fmt.Errorf("staticexport: write %s: %w", name, err)
		}
	}
	for _, name := range optionalWebAssets {
		src := filepath.Join(absWeb, name)
		raw, exists, err := readOptionalRegularFileNoSymlink(src)
		if err != nil {
			return Result{}, fmt.Errorf("staticexport: web asset %s: %w", name, err)
		}
		if !exists {
			continue
		}
		switch name {
		case "terms.html", "privacy.html", "takedown.html":
			raw = rewriteStaticHTMLPaths(raw)
		}
		if err := writeOut(name, raw); err != nil {
			return Result{}, fmt.Errorf("staticexport: write %s: %w", name, err)
		}
	}
	if err := copyWebSubdirNoSymlinks(absWeb, "i18n", ".json", writeOut); err != nil {
		return Result{}, err
	}
	if err := copyWebSubdirNoSymlinks(absWeb, "assets", "", writeOut); err != nil {
		return Result{}, err
	}

	// 2. Filter to verified entries, enrich metadata, deduplicate, and sort deterministically.
	verified := prepareVerifiedEntries(opts.Entries, opts.MaxEntries)
	res.EntryCount = len(verified)

	// 3. Generate data/repos/<xx>/<hash16>.json, data/catalog-slim.json(.gz),
	//    data/stats.json, data/static-config.json, and data/manifest.json.
	dataInventory := make([]ManifestFile, 0, len(verified)+4)
	writeData := func(relPath string, data []byte) error {
		if err := writeOut(relPath, data); err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		dataInventory = append(dataInventory, ManifestFile{
			Path:   relPath,
			Size:   int64(len(data)),
			SHA256: hex.EncodeToString(sum[:]),
		})
		return nil
	}

	slimEntries := make([]SlimEntry, 0, len(verified))
	usedDetailPaths := make(map[string]bool, len(verified))
	for i := range verified {
		e := verified[i]
		rk := RepoKey(e.Manifest.RepoType, e.Manifest.RepoID, e.Manifest.Subset)
		detailPath := DetailPath(rk)
		if usedDetailPaths[detailPath] {
			sum := sha256.Sum256([]byte(rk))
			hexSum := hex.EncodeToString(sum[:])
			detailPath = path.Join("data", "repos", hexSum[:2], hexSum[:32]+".json")
		}
		usedDetailPaths[detailPath] = true

		fullBytes, err := json.Marshal(e)
		if err != nil {
			return Result{}, fmt.Errorf("staticexport: marshal repo %s: %w", rk, err)
		}
		if err := writeData(detailPath, fullBytes); err != nil {
			return Result{}, fmt.Errorf("staticexport: write repo %s: %w", detailPath, err)
		}

		slimEntries = append(slimEntries, buildSlimEntry(e, rk, detailPath))
	}

	slimJSON, err := json.Marshal(slimEntries)
	if err != nil {
		return Result{}, fmt.Errorf("staticexport: marshal catalog-slim.json: %w", err)
	}
	res.CatalogSlimBytes = int64(len(slimJSON))
	if err := writeData("data/catalog-slim.json", slimJSON); err != nil {
		return Result{}, fmt.Errorf("staticexport: write data/catalog-slim.json: %w", err)
	}

	slimGZ, err := compressDeterministicGzip(slimJSON)
	if err != nil {
		return Result{}, fmt.Errorf("staticexport: gzip catalog-slim.json: %w", err)
	}
	res.CatalogGzipBytes = int64(len(slimGZ))
	if err := writeData("data/catalog-slim.json.gz", slimGZ); err != nil {
		return Result{}, fmt.Errorf("staticexport: write data/catalog-slim.json.gz: %w", err)
	}

	stats := computeStats(verified, genAtStr)
	statsBytes, err := json.MarshalIndent(stats, "", "  ")
	if err != nil {
		return Result{}, fmt.Errorf("staticexport: marshal stats.json: %w", err)
	}
	statsBytes = append(statsBytes, '\n')
	if err := writeData("data/stats.json", statsBytes); err != nil {
		return Result{}, fmt.Errorf("staticexport: write data/stats.json: %w", err)
	}

	staticCfg := StaticConfig{
		StaticMode:   true,
		GeneratedAt:  genAtStr,
		TotalEntries: len(verified),
		Version:      "1",
		BaseURL:      baseURL,
	}
	cfgBytes, err := json.MarshalIndent(staticCfg, "", "  ")
	if err != nil {
		return Result{}, fmt.Errorf("staticexport: marshal static-config.json: %w", err)
	}
	cfgBytes = append(cfgBytes, '\n')
	if err := writeData("data/static-config.json", cfgBytes); err != nil {
		return Result{}, fmt.Errorf("staticexport: write data/static-config.json: %w", err)
	}

	sort.Slice(dataInventory, func(i, j int) bool {
		return dataInventory[i].Path < dataInventory[j].Path
	})
	dm := DataManifest{
		Version:     "1",
		GeneratedAt: genAtStr,
		EntryCount:  len(verified),
		Files:       dataInventory,
	}
	dmBytes, err := json.MarshalIndent(dm, "", "  ")
	if err != nil {
		return Result{}, fmt.Errorf("staticexport: marshal data/manifest.json: %w", err)
	}
	dmBytes = append(dmBytes, '\n')
	if err := writeOut("data/manifest.json", dmBytes); err != nil {
		return Result{}, fmt.Errorf("staticexport: write data/manifest.json: %w", err)
	}

	return res, nil
}

func injectStaticMetaTag(rawHTML []byte) ([]byte, error) {
	if staticMetaExist.Match(rawHTML) {
		return append([]byte(nil), rawHTML...), nil
	}
	loc := headOpenTagRe.FindIndex(rawHTML)
	if loc == nil {
		return nil, errors.New("staticexport: index.html missing <head> element")
	}
	var out bytes.Buffer
	out.Grow(len(rawHTML) + len(staticMetaTag) + 4)
	out.Write(rawHTML[:loc[1]])
	out.WriteString("\n  ")
	out.WriteString(staticMetaTag)
	out.Write(rawHTML[loc[1]:])
	return out.Bytes(), nil
}

var staticHTMLPathReplacer = strings.NewReplacer(
	`href="/styles.css`, `href="./styles.css`,
	`href='/styles.css`, `href='./styles.css`,
	`src="/theme-init.js`, `src="./theme-init.js`,
	`src='/theme-init.js`, `src='./theme-init.js`,
	`src="/i18n.js`, `src="./i18n.js`,
	`src='/i18n.js`, `src='./i18n.js`,
	`src="/guides.js`, `src="./guides.js`,
	`src='/guides.js`, `src='./guides.js`,
	`src="/app.js`, `src="./app.js`,
	`src='/app.js`, `src='./app.js`,
	`src="/logo.png`, `src="./logo.png`,
	`src='/logo.png`, `src='./logo.png`,
	`href="/logo.png`, `href="./logo.png`,
	`href='/logo.png`, `href='./logo.png`,
	`href="/terms.html"`, `href="./terms.html"`,
	`href='/terms.html'`, `href='./terms.html'`,
	`href="/privacy.html"`, `href="./privacy.html"`,
	`href='/privacy.html'`, `href='./privacy.html'`,
	`href="/takedown.html"`, `href="./takedown.html"`,
	`href='/takedown.html'`, `href='./takedown.html'`,
	`href="/#`, `href="#`,
	`href='/#`, `href='#`,
	`href="/api/v1/snapshot/catalog.jsonl"`, `href="./data/catalog-slim.json.gz"`,
	`href='/api/v1/snapshot/catalog.jsonl'`, `href='./data/catalog-slim.json.gz'`,
	`href="/api/v1/stats"`, `href="./data/stats.json"`,
	`href='/api/v1/stats'`, `href='./data/stats.json'`,
	`href="/"`, `href="./"`,
	`href='/'`, `href='./'`,
)

// rewriteStaticHTMLPaths rewrites root-relative asset and page attributes to relative
// paths so exported static bundles work when hosted under a subpath (e.g. GitHub Pages
// /<repo>/ or IPFS /ipfs/<cid>/).
func rewriteStaticHTMLPaths(rawHTML []byte) []byte {
	return []byte(staticHTMLPathReplacer.Replace(string(rawHTML)))
}

func compressDeterministicGzip(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	gz.Header.Name = ""
	gz.Header.Comment = ""
	gz.Header.Extra = nil
	gz.Header.ModTime = time.Time{} // writes 0 timestamp
	gz.Header.OS = 255              // unknown OS for cross-platform determinism
	if _, err := gz.Write(data); err != nil {
		_ = gz.Close()
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func prepareVerifiedEntries(raw []catalog.Entry, maxEntries int) []catalog.Entry {
	byKey := make(map[string]catalog.Entry, len(raw))
	for _, src := range raw {
		if !src.HasTorrentBlob {
			continue
		}
		repoID := strings.TrimSpace(src.Manifest.RepoID)
		if repoID == "" {
			continue
		}

		e := cloneEntry(src)
		e.Manifest.RepoID = repoID
		e.Manifest.RepoType = normalizeRepoType(e.Manifest.RepoType)
		e.Manifest.Subset = strings.TrimSpace(e.Manifest.Subset)
		e.VerifiedOrg = e.VerifiedOrg || catalog.IsOfficialOrg(e.Manifest.RepoID)
		if e.Health == "" {
			e.Health = catalog.ClassifyHealth(e.SeederCount)
		}
		effSec := manifest.EffectiveSecurity(e.Manifest)
		e.HasPickleFiles = effSec.HasPickleFiles
		e.HasPythonCode = effSec.HasPythonCode
		if len(effSec.PythonFiles) > 0 {
			e.PythonFiles = append([]string(nil), effSec.PythonFiles...)
		} else {
			e.PythonFiles = nil
		}
		if len(e.Manifest.Files) > 0 {
			e.FileCount = len(e.Manifest.Files)
			e.MinQuantBytes = catalog.ComputeMinQuantBytes(e.Manifest.Files)
		} else if e.MinQuantBytes < 0 {
			e.MinQuantBytes = 0
		}
		e.Revisions = filterValidExportRevisions(&e)
		if len(e.Revisions) > 0 {
			e.RevisionCount = 1 + len(e.Revisions)
		} else {
			e.RevisionCount = 0
		}

		rk := RepoKey(e.Manifest.RepoType, e.Manifest.RepoID, e.Manifest.Subset)
		if prev, exists := byKey[rk]; exists {
			if e.UpdatedAt.After(prev.UpdatedAt) || (e.UpdatedAt.Equal(prev.UpdatedAt) && e.Manifest.InfoHashV2 > prev.Manifest.InfoHashV2) {
				byKey[rk] = e
			}
			continue
		}
		byKey[rk] = e
	}

	out := make([]catalog.Entry, 0, len(byKey))
	for _, e := range byKey {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Manifest.Tier != b.Manifest.Tier {
			return a.Manifest.Tier < b.Manifest.Tier
		}
		if a.Manifest.RepoType != b.Manifest.RepoType {
			return a.Manifest.RepoType < b.Manifest.RepoType
		}
		al, bl := strings.ToLower(a.Manifest.RepoID), strings.ToLower(b.Manifest.RepoID)
		if al != bl {
			return al < bl
		}
		if a.Manifest.RepoID != b.Manifest.RepoID {
			return a.Manifest.RepoID < b.Manifest.RepoID
		}
		asl, bsl := strings.ToLower(a.Manifest.Subset), strings.ToLower(b.Manifest.Subset)
		if asl != bsl {
			return asl < bsl
		}
		if a.Manifest.Subset != b.Manifest.Subset {
			return a.Manifest.Subset < b.Manifest.Subset
		}
		return a.Manifest.InfoHashV2 < b.Manifest.InfoHashV2
	})

	if maxEntries > 0 && len(out) > maxEntries {
		out = out[:maxEntries]
	}

	// Populate Subsets summaries across sibling subsets of the same (repo_type, repo_id)
	// so the static Repo Detail page can switch between dataset subsets seamlessly.
	groupSubsets := make(map[string][]catalog.SubsetSummary)
	for i := range out {
		e := out[i]
		if e.Manifest.Subset == "" {
			continue
		}
		gk := e.Manifest.RepoType + "/" + strings.ToLower(e.Manifest.RepoID)
		groupSubsets[gk] = append(groupSubsets[gk], catalog.SubsetSummary{
			Subset:         e.Manifest.Subset,
			SizeBytes:      e.Manifest.TotalSizeBytes,
			SeederCount:    e.SeederCount,
			Health:         e.Health,
			HasTorrentBlob: e.HasTorrentBlob,
			InfoHashV2:     e.Manifest.InfoHashV2,
			PartIndex:      e.Manifest.PartIndex,
			PartTotal:      e.Manifest.PartTotal,
		})
	}
	for gk, subs := range groupSubsets {
		sort.Slice(subs, func(i, j int) bool {
			return strings.ToLower(subs[i].Subset) < strings.ToLower(subs[j].Subset)
		})
		groupSubsets[gk] = subs
	}
	for i := range out {
		if len(out[i].Subsets) > 0 || out[i].Manifest.Subset == "" {
			continue
		}
		gk := out[i].Manifest.RepoType + "/" + strings.ToLower(out[i].Manifest.RepoID)
		if subs := groupSubsets[gk]; len(subs) > 1 {
			out[i].Subsets = append([]catalog.SubsetSummary(nil), subs...)
			if out[i].SubsetCount == 0 {
				out[i].SubsetCount = len(subs)
			}
		}
	}

	return out
}

func normalizeStrictRepoType(rt string) string {
	t := strings.ToLower(strings.TrimSpace(rt))
	if t == "" {
		return "model"
	}
	return t
}

func filterValidExportRevisions(e *catalog.Entry) []catalog.ArchivedRevision {
	if e == nil || len(e.Revisions) == 0 {
		return nil
	}
	parentType := normalizeStrictRepoType(e.Manifest.RepoType)
	parentRepoID := strings.Trim(strings.TrimSpace(e.Manifest.RepoID), "/")
	if parentRepoID == "" {
		return nil
	}
	parentSubset := strings.TrimSpace(e.Manifest.Subset)
	activeIH2 := strings.ToLower(strings.TrimSpace(e.Manifest.InfoHashV2))

	seenIH2 := make(map[string]bool, len(e.Revisions))
	valid := make([]catalog.ArchivedRevision, 0, len(e.Revisions))
	for i := range e.Revisions {
		ar := e.Revisions[i]
		if !ar.HasTorrentBlob {
			continue
		}
		if normalizeStrictRepoType(ar.Manifest.RepoType) != parentType {
			continue
		}
		arRepoID := strings.Trim(strings.TrimSpace(ar.Manifest.RepoID), "/")
		if arRepoID == "" || !strings.EqualFold(arRepoID, parentRepoID) {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(ar.Manifest.Subset), parentSubset) {
			continue
		}
		ih2 := strings.ToLower(strings.TrimSpace(ar.Manifest.InfoHashV2))
		if ih2 == "" || (activeIH2 != "" && ih2 == activeIH2) || seenIH2[ih2] {
			continue
		}
		if ar.Manifest.HasInvalidAttestation() {
			continue
		}
		seenIH2[ih2] = true
		ar.VerifiedWitness = ar.Manifest.VerifiedWitnessCount()
		valid = append(valid, ar)
	}
	if len(valid) == 0 {
		return nil
	}
	return valid
}

func cloneEntry(src catalog.Entry) catalog.Entry {
	cp := src
	if len(src.Manifest.IncludePrefixes) > 0 {
		cp.Manifest.IncludePrefixes = append([]string(nil), src.Manifest.IncludePrefixes...)
	}
	if len(src.Manifest.Tags) > 0 {
		cp.Manifest.Tags = append([]string(nil), src.Manifest.Tags...)
	}
	if len(src.Manifest.WebSeeds) > 0 {
		cp.Manifest.WebSeeds = append([]string(nil), src.Manifest.WebSeeds...)
	}
	if len(src.Manifest.Trackers) > 0 {
		cp.Manifest.Trackers = append([]string(nil), src.Manifest.Trackers...)
	}
	if len(src.Manifest.Files) > 0 {
		cp.Manifest.Files = append([]manifest.FileEntry(nil), src.Manifest.Files...)
	}
	if len(src.Manifest.Security.PickleFiles) > 0 {
		cp.Manifest.Security.PickleFiles = append([]string(nil), src.Manifest.Security.PickleFiles...)
	}
	if len(src.Manifest.Security.PythonFiles) > 0 {
		cp.Manifest.Security.PythonFiles = append([]string(nil), src.Manifest.Security.PythonFiles...)
	}
	if len(src.Manifest.Attestations) > 0 {
		cp.Manifest.Attestations = append([]manifest.Attestation(nil), src.Manifest.Attestations...)
	}
	if len(src.PythonFiles) > 0 {
		cp.PythonFiles = append([]string(nil), src.PythonFiles...)
	}
	if len(src.Subsets) > 0 {
		cp.Subsets = append([]catalog.SubsetSummary(nil), src.Subsets...)
	}
	if len(src.Variants) > 0 {
		cp.Variants = append([]catalog.VariantSummary(nil), src.Variants...)
	}
	if src.SliceHealth != nil {
		sh := *src.SliceHealth
		if len(src.SliceHealth.Slices) > 0 {
			sh.Slices = append([]catalog.SliceSpec(nil), src.SliceHealth.Slices...)
		}
		cp.SliceHealth = &sh
	}
	if src.DHTRecord != nil {
		d := *src.DHTRecord
		cp.DHTRecord = &d
	}
	if len(src.Revisions) > 0 {
		revs := make([]catalog.ArchivedRevision, len(src.Revisions))
		for i := range src.Revisions {
			revs[i] = src.Revisions[i]
			revs[i].Manifest = cloneManifest(src.Revisions[i].Manifest)
			if src.Revisions[i].Diff != nil {
				diffCp := *src.Revisions[i].Diff
				if len(src.Revisions[i].Diff.SampleChanged) > 0 {
					diffCp.SampleChanged = append([]string(nil), src.Revisions[i].Diff.SampleChanged...)
				}
				revs[i].Diff = &diffCp
			}
		}
		cp.Revisions = revs
	}
	cp.Drift = cloneDriftSummary(src.Drift)
	return cp
}

func cloneManifest(m manifest.Manifest) manifest.Manifest {
	cp := m
	if len(m.IncludePrefixes) > 0 {
		cp.IncludePrefixes = append([]string(nil), m.IncludePrefixes...)
	}
	if len(m.Tags) > 0 {
		cp.Tags = append([]string(nil), m.Tags...)
	}
	if len(m.WebSeeds) > 0 {
		cp.WebSeeds = append([]string(nil), m.WebSeeds...)
	}
	if len(m.Trackers) > 0 {
		cp.Trackers = append([]string(nil), m.Trackers...)
	}
	if len(m.Files) > 0 {
		cp.Files = append([]manifest.FileEntry(nil), m.Files...)
	}
	if len(m.Security.PickleFiles) > 0 {
		cp.Security.PickleFiles = append([]string(nil), m.Security.PickleFiles...)
	}
	if len(m.Security.PythonFiles) > 0 {
		cp.Security.PythonFiles = append([]string(nil), m.Security.PythonFiles...)
	}
	if len(m.Attestations) > 0 {
		cp.Attestations = append([]manifest.Attestation(nil), m.Attestations...)
	}
	return cp
}

func cloneDriftSummary(d *catalog.DriftSummary) *catalog.DriftSummary {
	if d == nil {
		return nil
	}
	cp := *d
	if len(d.NewUnsafeFiles) > 0 {
		cp.NewUnsafeFiles = append([]string(nil), d.NewUnsafeFiles...)
	}
	if len(d.SampleChanged) > 0 {
		cp.SampleChanged = append([]string(nil), d.SampleChanged...)
	}
	return &cp
}

func buildSlimEntry(e catalog.Entry, repoKey, detailPath string) SlimEntry {
	effSec := manifest.EffectiveSecurity(e.Manifest)
	fileCount := e.FileCount
	if len(e.Manifest.Files) > fileCount {
		fileCount = len(e.Manifest.Files)
	}
	var slimSlice *catalog.SliceHealth
	if e.SliceHealth != nil {
		sh := *e.SliceHealth
		sh.Slices = nil
		slimSlice = &sh
	}
	var tagsCopy []string
	if len(e.Manifest.Tags) > 0 {
		tagsCopy = append([]string(nil), e.Manifest.Tags...)
	}
	// Strip file path lists from slim security to keep index compact while keeping status & flags.
	slimSec := manifest.SecurityAudit{
		Status:         effSec.Status,
		HasPickleFiles: effSec.HasPickleFiles,
		HasPythonCode:  effSec.HasPythonCode,
	}
	revCount := 0
	if len(e.Revisions) > 0 {
		revCount = 1 + len(e.Revisions)
	}

	return SlimEntry{
		Status:            "verified",
		HasTorrentBlob:    true,
		Tier:              e.Manifest.Tier,
		OfficialOrg:       e.VerifiedOrg,
		VerifiedOrg:       e.VerifiedOrg,
		Health:            e.Health,
		UpstreamStatus:    e.UpstreamStatus,
		UpstreamAhead:     e.UpstreamAhead,
		UpstreamCommitSHA: e.UpstreamCommitSHA,
		UpstreamLatestRev: e.UpstreamLatestRev,
		ActiveSeeders:     e.SeederCount,
		SeederCount:       e.SeederCount,
		SyncingCount:      e.SyncingCount,
		TrackerLeechers:   e.TrackerLeechers,
		FileCount:         fileCount,
		MinQuantBytes:     e.MinQuantBytes,
		MinGGUFBytes:      e.MinQuantBytes,
		VerifiedWitnesses: e.VerifiedWitness,
		HasPickleFiles:    effSec.HasPickleFiles,
		HasPythonCode:     effSec.HasPythonCode,
		SliceHealth:       slimSlice,
		RevisionCount:     revCount,
		Drift:             cloneDriftSummary(e.Drift),
		Formats:           detectFormats(&e),
		RepoKey:           repoKey,
		DetailPath:        detailPath,
		UpdatedAt:         e.UpdatedAt,
		Manifest: SlimManifest{
			RepoID:         e.Manifest.RepoID,
			RepoType:       e.Manifest.RepoType,
			Revision:       e.Manifest.Revision,
			CommitSHA:      e.Manifest.Revision,
			Subset:         e.Manifest.Subset,
			PartIndex:      e.Manifest.PartIndex,
			PartTotal:      e.Manifest.PartTotal,
			Tier:           e.Manifest.Tier,
			License:        e.Manifest.License,
			Tags:           tagsCopy,
			Summary:        e.Manifest.Summary,
			TotalBytes:     e.Manifest.TotalSizeBytes,
			TotalSizeBytes: e.Manifest.TotalSizeBytes,
			FileCount:      fileCount,
			PieceLength:    e.Manifest.PieceLength,
			InfoHashV1:     e.Manifest.InfoHashV1,
			InfoHashV2:     e.Manifest.InfoHashV2,
			MagnetURI:      e.Manifest.MagnetURI,
			Security:       slimSec,
			CreatedAt:      e.Manifest.CreatedAt,
		},
	}
}

func detectFormats(e *catalog.Entry) []string {
	if e == nil {
		return nil
	}
	set := make(map[string]bool)
	if primary := strings.ToLower(strings.TrimSpace(catalog.DetectArchiveFormat(e))); primary != "" {
		set[primary] = true
	}
	repoLower := strings.ToLower(e.Manifest.RepoID)
	summaryLower := strings.ToLower(e.Manifest.Summary)
	tagSet := make(map[string]bool, len(e.Manifest.Tags))
	for _, tg := range e.Manifest.Tags {
		if tl := strings.ToLower(strings.TrimSpace(tg)); tl != "" {
			tagSet[tl] = true
		}
	}

	if strings.Contains(repoLower, "gguf") || tagSet["gguf"] {
		set["gguf"] = true
	}
	if tagSet["safetensors"] {
		set["safetensors"] = true
	}
	if strings.EqualFold(e.Manifest.RepoType, "dataset") && tagSet["parquet"] {
		set["parquet"] = true
	}
	for _, f := range e.Manifest.Files {
		p := strings.ToLower(f.Path)
		switch {
		case strings.HasSuffix(p, ".gguf"):
			set["gguf"] = true
		case strings.HasSuffix(p, ".safetensors"):
			set["safetensors"] = true
		case strings.HasSuffix(p, ".parquet"), strings.HasSuffix(p, ".arrow"):
			set["parquet"] = true
		}
	}
	mmTags := []string{"multimodal", "vision", "image-to-text", "text-to-image", "text-to-video", "image-to-video", "audio", "speech", "automatic-speech-recognition", "text-to-speech", "diffusion", "ocr", "vlm", "video"}
	for _, kw := range mmTags {
		if tagSet[kw] {
			set["multimodal"] = true
			break
		}
	}
	if !set["multimodal"] {
		for _, kw := range []string{"-vl-", "vl-", "vision", "flux", "wan2", "whisper", "kokoro", "chatterbox", "sam2", "stable-diffusion", "ocr", "qwen-image", "molmo"} {
			if strings.Contains(repoLower, kw) || strings.Contains(summaryLower, kw) {
				set["multimodal"] = true
				break
			}
		}
	}

	out := make([]string, 0, len(set))
	for f := range set {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

func computeStats(entries []catalog.Entry, generatedAt string) Stats {
	st := Stats{
		GeneratedAt: generatedAt,
	}
	orgs := make(map[string]bool)
	witnessKeys := make(map[[32]byte]bool)

	for i := range entries {
		e := &entries[i]
		st.TotalRepos++
		st.VerifiedRepos++
		st.TotalBytes += e.Manifest.TotalSizeBytes
		st.VerifiedBytes += e.Manifest.TotalSizeBytes
		fc := e.FileCount
		if len(e.Manifest.Files) > fc {
			fc = len(e.Manifest.Files)
		}
		st.TotalFiles += int64(fc)

		if e.Manifest.RepoType == "dataset" {
			st.TotalDatasets++
		} else {
			st.TotalModels++
		}
		if e.Manifest.Tier == 0 {
			st.Tier0Repos++
		}
		if catalog.IsRescuedUpstream(e.UpstreamStatus) {
			st.RescuedCount++
			st.RescuedRepos++
		}
		switch e.Health {
		case catalog.HealthImmortal:
			st.ImmortalCount++
		case catalog.HealthVulnerable:
			st.VulnerableCount++
		default:
			st.EndangeredCount++
		}

		seeders := e.SeederCount
		if seeders < 0 {
			seeders = 0
		}
		trackerSeeders := e.TrackerSeeders
		if trackerSeeders < 0 {
			trackerSeeders = 0
		}
		if trackerSeeders > seeders {
			seeders = trackerSeeders
		}
		st.ActiveSeeders += seeders
		st.ActiveSwarmSeeders += seeders
		if seeders > st.MaxSwarmSeeders {
			st.MaxSwarmSeeders = seeders
		}
		if seeders == 0 && e.SliceHealth != nil && (e.SliceHealth.CoveredSlices > 0 || e.SliceHealth.PartialSeeders > 0) {
			st.PartialSliceRepos++
		}
		leechers := e.TrackerLeechers
		if leechers < 0 {
			leechers = 0
		}
		st.ActiveSwarmLeechers += leechers

		for _, att := range e.Manifest.Attestations {
			if pk, ok := manifest.ParseCanonicalEd25519PublicKey(att.PublicKeyHex); ok {
				witnessKeys[pk] = true
			}
		}

		if org := repoOrg(e.Manifest.RepoID); org != "" {
			orgs[strings.ToLower(org)] = true
		}
	}
	st.UniqueOrgs = len(orgs)
	st.VerifiedWitnessCount = len(witnessKeys)
	if st.Tier0Repos > 0 {
		st.Tier0CoveragePct = 100
	}
	return st
}

func normalizeRepoType(rt string) string {
	if strings.EqualFold(strings.TrimSpace(rt), "dataset") {
		return "dataset"
	}
	return "model"
}

func repoOrg(repoID string) string {
	if slash := strings.IndexByte(repoID, '/'); slash > 0 {
		return strings.TrimSpace(repoID[:slash])
	}
	return ""
}

func isSubpath(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." {
		return rel == "."
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolveRealPathOrAncestor resolves symlinks on absPath or its nearest existing ancestor
// and re-joins any non-existent trailing path segments.
func resolveRealPathOrAncestor(absPath string) (string, error) {
	cur := filepath.Clean(absPath)
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, filepath.Clean(resolved))
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if lfi, lerr := os.Lstat(cur); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing dangling symlink ancestor %q", cur)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(absPath), nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func readRegularFileNoSymlink(p string) ([]byte, error) {
	lfi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if lfi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("refusing symlink %q", p)
	}
	if !lfi.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing non-regular file %q", p)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	ffi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(lfi, ffi) || !ffi.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing changed or non-regular file %q", p)
	}
	return io.ReadAll(f)
}

func readOptionalRegularFileNoSymlink(p string) ([]byte, bool, error) {
	lfi, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if lfi.Mode()&os.ModeSymlink != 0 {
		return nil, false, fmt.Errorf("refusing symlink %q", p)
	}
	if !lfi.Mode().IsRegular() {
		return nil, false, fmt.Errorf("refusing non-regular file %q", p)
	}
	raw, err := readRegularFileNoSymlink(p)
	if err != nil {
		return nil, false, err
	}
	return raw, true, nil
}

func copyWebSubdirNoSymlinks(webDir, subdir, extFilter string, writeOut func(relPath string, data []byte) error) error {
	root := filepath.Join(webDir, subdir)
	lfi, err := os.Lstat(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("staticexport: stat %s: %w", subdir, err)
	}
	if lfi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("staticexport: refusing symlink directory %q", root)
	}
	if !lfi.IsDir() {
		return fmt.Errorf("staticexport: %s is not a directory", subdir)
	}

	var walk func(absDir, relDir string) error
	walk = func(absDir, relDir string) error {
		entries, err := os.ReadDir(absDir)
		if err != nil {
			return fmt.Errorf("staticexport: read dir %s: %w", relDir, err)
		}
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].Name() < entries[j].Name()
		})
		for _, ent := range entries {
			name := ent.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			absPath := filepath.Join(absDir, name)
			relPath := path.Join(relDir, name)
			fi, err := os.Lstat(absPath)
			if err != nil {
				return fmt.Errorf("staticexport: stat %s: %w", relPath, err)
			}
			if fi.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("staticexport: refusing symlink %q", absPath)
			}
			if fi.IsDir() {
				if err := walk(absPath, relPath); err != nil {
					return err
				}
				continue
			}
			if !fi.Mode().IsRegular() {
				return fmt.Errorf("staticexport: refusing non-regular file %q", absPath)
			}
			if extFilter != "" && !strings.EqualFold(filepath.Ext(name), extFilter) {
				continue
			}
			raw, err := readRegularFileNoSymlink(absPath)
			if err != nil {
				return fmt.Errorf("staticexport: read %s: %w", relPath, err)
			}
			if err := writeOut(relPath, raw); err != nil {
				return fmt.Errorf("staticexport: write %s: %w", relPath, err)
			}
		}
		return nil
	}
	return walk(root, subdir)
}

func writeFileNoSymlink(dst string, data []byte, perm os.FileMode) error {
	if fi, err := os.Lstat(dst); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to overwrite symlink %q", dst)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(dst), ".staticexport-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}
