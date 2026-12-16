// Package hwfit estimates local GPU/unified-memory requirements for OpenFace model
// manifests, recommends optimal GGUF/MLX/FP8/BF16 quantizations for a target VRAM
// budget, and automatically pairs vision projector (mmproj) companions for VLMs.
package hwfit

import (
	"math"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/openface-ai/openface/pkg/manifest"
)

const (
	// GiB is one gibibyte (1024^3 bytes), matching standard GPU VRAM reporting.
	GiB = int64(1) << 30
	// MiB is one mebibyte (1024^2 bytes).
	MiB = int64(1) << 20

	// minOverheadBytes enforces at least 512 MiB of KV cache + runtime overhead.
	minOverheadBytes = 512 * MiB
	// overheadNumerator / overheadDenominator = 18% runtime + KV-cache headroom.
	overheadNumerator   = 18
	overheadDenominator = 100

	comfortableMaxRatio = 0.82
	tightMaxRatio       = 0.98
)

// SupportedVRAMBuckets lists the standard VRAM/unified-memory tiers (in GB)
// presented in OpenFace CLI and UI hardware selectors.
var SupportedVRAMBuckets = []int{8, 16, 24, 32, 64, 128}

// FitLevel classifies how comfortably a model or quantization fits in target VRAM.
type FitLevel string

const (
	FitComfortable FitLevel = "comfortable"
	FitTight       FitLevel = "tight"
	FitWontFit     FitLevel = "wont_fit"
)

// QuantOption describes one selectable quantization (or full-repo format) inside a manifest.
type QuantOption struct {
	Label          string   `json:"label"`
	Path           string   `json:"path,omitempty"`
	Paths          []string `json:"paths,omitempty"`
	SizeBytes      int64    `json:"size_bytes"`
	EstMemoryBytes int64    `json:"est_memory_bytes"`
	Format         string   `json:"format"`
	FitLevel       FitLevel `json:"fit_level"`
	CompanionFiles []string `json:"companion_files,omitempty"`
	QualityRank    int      `json:"quality_rank,omitempty"`
	IsVLM          bool     `json:"is_vlm,omitempty"`
}

// Recommendation summarizes hardware fit across all available quant choices for a manifest.
type Recommendation struct {
	RepoID          string        `json:"repo_id"`
	VRAMGB          int           `json:"vram_gb"`
	IsVLM           bool          `json:"is_vlm"`
	Best            *QuantOption  `json:"best,omitempty"`
	Options         []QuantOption `json:"options"`
	AvailableMMProj []string      `json:"available_mmproj,omitempty"`
}

// EstimateMemoryBytes returns the estimated runtime VRAM/RAM footprint in bytes for
// weightBytes of model weights, adding 18% KV-cache/runtime headroom (minimum +512 MiB).
func EstimateMemoryBytes(weightBytes int64) int64 {
	if weightBytes <= 0 {
		return 0
	}
	var overhead int64
	if weightBytes > math.MaxInt64/overheadNumerator {
		overhead = (weightBytes / overheadDenominator) * overheadNumerator
	} else {
		overhead = (weightBytes * overheadNumerator) / overheadDenominator
	}
	if overhead < minOverheadBytes {
		overhead = minOverheadBytes
	}
	if weightBytes > math.MaxInt64-overhead {
		return math.MaxInt64
	}
	return weightBytes + overhead
}

// ClassifyFit compares estimated memory bytes against a vramGB budget:
//   - "comfortable": estMemoryBytes <= 82% of VRAM
//   - "tight":       estMemoryBytes <= 98% of VRAM
//   - "wont_fit":    estMemoryBytes >  98% of VRAM (or vramGB <= 0)
func ClassifyFit(estMemoryBytes int64, vramGB int) FitLevel {
	if vramGB <= 0 {
		return FitWontFit
	}
	if estMemoryBytes <= 0 {
		return FitComfortable
	}
	vramBytes := float64(vramGB) * float64(GiB)
	est := float64(estMemoryBytes)
	if est <= vramBytes*comfortableMaxRatio {
		return FitComfortable
	}
	if est <= vramBytes*tightMaxRatio {
		return FitTight
	}
	return FitWontFit
}

// NearestVRAMBucket maps a detected system memory size (in GB) to the largest
// SupportedVRAMBuckets entry that does not exceed memGB (or the smallest bucket if <= 8).
func NearestVRAMBucket(memGB int) int {
	if len(SupportedVRAMBuckets) == 0 {
		return 0
	}
	if memGB <= SupportedVRAMBuckets[0] {
		return SupportedVRAMBuckets[0]
	}
	best := SupportedVRAMBuckets[0]
	for _, b := range SupportedVRAMBuckets {
		if b <= memGB {
			best = b
		}
	}
	return best
}

// IsMMProjPath reports whether a manifest file path is a GGUF multimodal vision projector.
func IsMMProjPath(p string) bool {
	norm := normalizeSlashPath(p)
	lower := strings.ToLower(norm)
	if !strings.HasSuffix(lower, ".gguf") {
		return false
	}
	base := strings.ToLower(path.Base(norm))
	return strings.Contains(base, "mmproj")
}

// IsAuxiliaryGGUFPath reports whether a GGUF file path is a non-standalone sidecar
// (such as an MTP/dflash speculative-decoding head, draft adapter, imatrix table,
// control vector, or vocab-only helper) that must not be recommended or selected as
// the primary base LLM weight file.
func IsAuxiliaryGGUFPath(p string) bool {
	norm := normalizeSlashPath(p)
	lower := strings.ToLower(norm)
	if !strings.HasSuffix(lower, ".gguf") {
		return false
	}
	parts := strings.Split(lower, "/")
	for _, seg := range parts[:len(parts)-1] {
		switch seg {
		case "mtp", "draft", "imatrix", "control_vector", "control-vector", "control_vectors", "control-vectors":
			return true
		}
	}
	base := parts[len(parts)-1]
	for _, pref := range []string{
		"imatrix",
		"mtp-", "mtp_",
		"dflash-", "dflash_",
		"draft-", "draft_",
		"control-vector", "control_vector",
		"vocab-", "vocab_",
	} {
		if strings.HasPrefix(base, pref) {
			return true
		}
	}
	stem := strings.TrimSuffix(base, ".gguf")
	if strings.Contains(stem, "-control-vector") || strings.Contains(stem, "_control_vector") ||
		strings.Contains(stem, "-control_vector") || strings.Contains(stem, "_control-vector") ||
		strings.Contains(stem, "vocab-only") || strings.Contains(stem, "vocab_only") ||
		strings.HasSuffix(stem, "-vocab") || strings.HasSuffix(stem, "_vocab") {
		return true
	}
	// Calibration importance-matrix files such as "Qwen4-35B-A3B-imatrix.gguf",
	// "Qwen4-35B-A3B-BF16-imatrix.gguf", or "Model.imatrix.gguf" are NOT standalone quantized
	// models. Only exempt files carrying an actual low-bit quant token (IQ*, Q*, TQ*, UD-*,
	// MXFP4, NVFP4) — never full-precision F32/F16/FP16/BF16/FP8 (which llama-imatrix runs on).
	if (strings.HasSuffix(stem, "-imatrix") || strings.HasSuffix(stem, "_imatrix") || strings.HasSuffix(stem, ".imatrix")) && !hasImatrixModelQuantToken(stem) {
		return true
	}
	return false
}

var imatrixModelQuantRe = regexp.MustCompile(`(?:^|[-_./ ()])(IQ[1-4]_[A-Z0-9]+|Q[2-8]_[A-Z0-9_]+|TQ[1-2]_[A-Z0-9]+|UD-[A-Z0-9_]+|MXFP4(?:_MOE)?|NVFP4)(?:$|[-_./ ()])`)

func hasImatrixModelQuantToken(stem string) bool {
	return imatrixModelQuantRe.MatchString(strings.ToUpper(stem))
}

var splitGGUFRe = regexp.MustCompile(`(?i)^(.+?)-(\d{4,5})-of-(\d{4,5})\.gguf$`)

type quantSpec struct {
	token string
	label string
	rank  int
}

// Ordered longest/most-specific token first so e.g. Q4_K_M matches before Q4_K,
// and BF16 matches before F16.
var knownGGUFQuants = []quantSpec{
	{"UD-Q8_K_XL", "UD-Q8_K_XL", 92},
	{"UD-Q6_K_XL", "UD-Q6_K_XL", 82},
	{"UD-Q5_K_XL", "UD-Q5_K_XL", 74},
	{"UD-Q4_K_XL", "UD-Q4_K_XL", 56},
	{"UD-Q3_K_XL", "UD-Q3_K_XL", 36},
	{"UD-Q2_K_XL", "UD-Q2_K_XL", 22},
	{"UD-IQ4_XS", "UD-IQ4_XS", 45},
	{"UD-IQ3_XXS", "UD-IQ3_XXS", 24},
	{"UD-IQ2_XXS", "UD-IQ2_XXS", 12},
	{"UD-IQ1_M", "UD-IQ1_M", 10},
	{"UD-IQ1_S", "UD-IQ1_S", 8},
	{"MXFP4_MOE", "MXFP4_MOE", 44},
	{"MXFP4", "MXFP4", 44},
	{"Q8_K_XL", "Q8_K_XL", 92},
	{"Q6_K_XL", "Q6_K_XL", 82},
	{"Q6_K_L", "Q6_K_L", 82},
	{"Q5_K_XL", "Q5_K_XL", 74},
	{"Q5_K_L", "Q5_K_L", 74},
	{"Q5_K_M", "Q5_K_M", 70},
	{"Q5_K_S", "Q5_K_S", 66},
	{"Q4_K_XL", "Q4_K_XL", 56},
	{"Q4_K_L", "Q4_K_L", 56},
	{"Q4_K_M", "Q4_K_M", 52},
	{"Q4_K_S", "Q4_K_S", 49},
	{"Q3_K_XL", "Q3_K_XL", 36},
	{"Q3_K_L", "Q3_K_L", 36},
	{"Q3_K_M", "Q3_K_M", 34},
	{"Q3_K_S", "Q3_K_S", 31},
	{"Q2_K_XL", "Q2_K_XL", 22},
	{"Q2_K_L", "Q2_K_L", 22},
	{"Q2_K_S", "Q2_K_S", 19},
	{"IQ4_NL", "IQ4_NL", 47},
	{"IQ4_XS", "IQ4_XS", 45},
	{"IQ3_XXS", "IQ3_XXS", 24},
	{"IQ3_XS", "IQ3_XS", 26},
	{"IQ3_M", "IQ3_M", 30},
	{"IQ3_S", "IQ3_S", 28},
	{"IQ2_XXS", "IQ2_XXS", 12},
	{"IQ2_XS", "IQ2_XS", 14},
	{"IQ2_M", "IQ2_M", 18},
	{"IQ2_S", "IQ2_S", 16},
	{"IQ1_M", "IQ1_M", 10},
	{"IQ1_S", "IQ1_S", 8},
	{"BF16", "BF16", 105},
	{"FP16", "F16", 100},
	{"F32", "F32", 110},
	{"F16", "F16", 100},
	{"Q8_0", "Q8_0", 90},
	{"Q6_K", "Q6_K", 80},
	{"Q5_K", "Q5_K", 68},
	{"Q5_1", "Q5_1", 64},
	{"Q5_0", "Q5_0", 62},
	{"Q4_K", "Q4_K", 50},
	{"Q4_1", "Q4_1", 42},
	{"Q4_0", "Q4_0", 40},
	{"Q3_K", "Q3_K", 32},
	{"Q2_K", "Q2_K", 20},
}

type ggufShard struct {
	path  string
	index int
	size  int64
}

type ggufGroup struct {
	key           string
	dir           string
	displayName   string
	expectedTotal int
	shards        []ggufShard
	totalBytes    int64
}

type mmprojCandidate struct {
	path      string
	dir       string
	sizeBytes int64
	rank      int
}

// RecommendOptions controls optional hardware-fit recommendation behaviors.
type RecommendOptions struct {
	// NoMMProj disables automatic VLM mmproj*.gguf companion pairing and memory accounting.
	NoMMProj bool
}

// RecommendForManifest inspects all weight files in m, groups multi-shard GGUFs,
// pairs VLM mmproj projectors automatically, computes memory fit against vramGB,
// and recommends the highest-quality option that fits comfortably (or tight if none
// are comfortable).
func RecommendForManifest(m *manifest.Manifest, vramGB int) Recommendation {
	return RecommendForManifestOptions(m, vramGB, RecommendOptions{})
}

// RecommendForManifestOptions behaves like RecommendForManifest with additional options
// such as disabling VLM mmproj companion auto-pairing via opts.NoMMProj.
func RecommendForManifestOptions(m *manifest.Manifest, vramGB int, opts RecommendOptions) Recommendation {
	rec := Recommendation{VRAMGB: vramGB}
	if m == nil {
		return rec
	}
	rec.RepoID = m.RepoID

	mmprojs := collectMMProjCandidates(m.Files)
	for _, mp := range mmprojs {
		rec.AvailableMMProj = append(rec.AvailableMMProj, mp.path)
	}
	rec.IsVLM = len(mmprojs) > 0 || detectNonGGUFVLM(m)

	var options []QuantOption
	ggufGroups := groupGGUFFiles(m.Files)
	for _, grp := range ggufGroups {
		paths := make([]string, len(grp.shards))
		for i, sh := range grp.shards {
			paths[i] = sh.path
		}
		label, rank := extractGGUFQuant(paths[0], grp.displayName)
		opt := QuantOption{
			Label:       label,
			Path:        paths[0],
			Paths:       paths,
			SizeBytes:   grp.totalBytes,
			Format:      "gguf",
			QualityRank: rank,
			IsVLM:       rec.IsVLM,
		}
		if !opts.NoMMProj && len(mmprojs) > 0 {
			mp := selectBestMMProj(mmprojs, grp.dir, grp.totalBytes, vramGB)
			if mp != nil {
				opt.CompanionFiles = []string{mp.path}
				opt.SizeBytes = safeAddInt64(opt.SizeBytes, mp.sizeBytes)
				opt.IsVLM = true
			}
		}
		opt.EstMemoryBytes = EstimateMemoryBytes(opt.SizeBytes)
		opt.FitLevel = ClassifyFit(opt.EstMemoryBytes, vramGB)
		options = append(options, opt)
	}

	// Build a full-repo option for safetensors / MLX / FP8 / BF16 / NVFP4 repositories
	// (or when a manifest has no GGUF weights).
	if nonGGUFOpt, ok := buildFullRepoOption(m, vramGB, rec.IsVLM, len(ggufGroups) > 0); ok {
		options = append(options, nonGGUFOpt)
	}

	sort.Slice(options, func(i, j int) bool {
		if options[i].QualityRank != options[j].QualityRank {
			return options[i].QualityRank > options[j].QualityRank
		}
		if options[i].SizeBytes != options[j].SizeBytes {
			return options[i].SizeBytes > options[j].SizeBytes
		}
		if options[i].Label != options[j].Label {
			return options[i].Label < options[j].Label
		}
		return options[i].Path < options[j].Path
	})

	rec.Options = options
	rec.Best = pickBestOption(options)
	return rec
}

// ExpandVLMCompanions appends the best matching mmproj*.gguf companion from m.Files
// when selectedPaths includes one or more GGUF weight files for a VLM repository and
// no mmproj file is already present in selectedPaths.
func ExpandVLMCompanions(m *manifest.Manifest, selectedPaths []string) []string {
	return ExpandVLMCompanionsForVRAM(m, selectedPaths, 0)
}

// ExpandVLMCompanionsForVRAM behaves like ExpandVLMCompanions while preferring the
// highest-quality mmproj (f16/bf16/q8_0) that still fits inside vramGB when vramGB > 0.
func ExpandVLMCompanionsForVRAM(m *manifest.Manifest, selectedPaths []string, vramGB int) []string {
	if len(selectedPaths) == 0 {
		return nil
	}
	out := make([]string, len(selectedPaths))
	copy(out, selectedPaths)
	if m == nil || len(m.Files) == 0 {
		return out
	}

	mmprojs := collectMMProjCandidates(m.Files)
	if len(mmprojs) == 0 {
		return out
	}

	fileSizes := make(map[string]int64, len(m.Files))
	for _, f := range m.Files {
		fileSizes[strings.ToLower(normalizeSlashPath(f.Path))] = positiveInt64(f.SizeBytes)
	}

	hasGGUF := false
	preferredDir := ""
	var selectedBytes int64
	for _, p := range selectedPaths {
		norm := normalizeSlashPath(p)
		if IsMMProjPath(norm) {
			// User already selected an mmproj projector.
			return out
		}
		lower := strings.ToLower(norm)
		if strings.HasSuffix(lower, ".gguf") {
			hasGGUF = true
			if preferredDir == "" {
				preferredDir = path.Dir(norm)
			}
		}
		selectedBytes = safeAddInt64(selectedBytes, fileSizes[lower])
	}
	if !hasGGUF {
		return out
	}

	best := selectBestMMProj(mmprojs, preferredDir, selectedBytes, vramGB)
	if best == nil {
		return out
	}
	return append(out, best.path)
}

func pickBestOption(options []QuantOption) *QuantOption {
	for i := range options {
		if options[i].FitLevel == FitComfortable {
			cp := cloneOption(options[i])
			return &cp
		}
	}
	for i := range options {
		if options[i].FitLevel == FitTight {
			cp := cloneOption(options[i])
			return &cp
		}
	}
	return nil
}

func cloneOption(o QuantOption) QuantOption {
	cp := o
	if len(o.Paths) > 0 {
		cp.Paths = append([]string(nil), o.Paths...)
	}
	if len(o.CompanionFiles) > 0 {
		cp.CompanionFiles = append([]string(nil), o.CompanionFiles...)
	}
	return cp
}

func collectMMProjCandidates(files []manifest.FileEntry) []mmprojCandidate {
	var cands []mmprojCandidate
	seen := make(map[string]bool)
	for _, f := range files {
		if !IsMMProjPath(f.Path) {
			continue
		}
		norm := normalizeSlashPath(f.Path)
		lower := strings.ToLower(norm)
		if seen[lower] {
			continue
		}
		seen[lower] = true
		cands = append(cands, mmprojCandidate{
			path:      f.Path,
			dir:       path.Dir(norm),
			sizeBytes: positiveInt64(f.SizeBytes),
			rank:      mmprojQualityRank(norm),
		})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].rank != cands[j].rank {
			return cands[i].rank > cands[j].rank
		}
		if cands[i].sizeBytes != cands[j].sizeBytes {
			return cands[i].sizeBytes < cands[j].sizeBytes
		}
		return cands[i].path < cands[j].path
	})
	return cands
}

func mmprojQualityRank(p string) int {
	base := strings.ToUpper(strings.TrimSuffix(path.Base(p), path.Ext(p)))
	switch {
	case hasBoundaryToken(base, "F16") || hasBoundaryToken(base, "FP16"):
		return 100
	case hasBoundaryToken(base, "BF16"):
		return 95
	case hasBoundaryToken(base, "Q8_0"):
		return 85
	case hasBoundaryToken(base, "F32") || hasBoundaryToken(base, "FP32"):
		return 70
	case hasBoundaryToken(base, "Q6_K"):
		return 60
	case hasBoundaryToken(base, "Q5_K_M") || hasBoundaryToken(base, "Q5_K"):
		return 50
	case hasBoundaryToken(base, "Q4_K_M") || hasBoundaryToken(base, "Q4_K") || hasBoundaryToken(base, "Q4_0"):
		return 40
	default:
		return 75
	}
}

func selectBestMMProj(all []mmprojCandidate, quantDir string, quantWeightBytes int64, vramGB int) *mmprojCandidate {
	if len(all) == 0 {
		return nil
	}
	pool := all
	if quantDir != "" {
		var sameDir []mmprojCandidate
		for _, c := range all {
			if c.dir == quantDir {
				sameDir = append(sameDir, c)
			}
		}
		if len(sameDir) > 0 {
			pool = sameDir
		}
	}
	if vramGB <= 0 {
		cp := pool[0]
		return &cp
	}
	for i := range pool {
		est := EstimateMemoryBytes(safeAddInt64(quantWeightBytes, pool[i].sizeBytes))
		if ClassifyFit(est, vramGB) == FitComfortable {
			cp := pool[i]
			return &cp
		}
	}
	for i := range pool {
		est := EstimateMemoryBytes(safeAddInt64(quantWeightBytes, pool[i].sizeBytes))
		if ClassifyFit(est, vramGB) == FitTight {
			cp := pool[i]
			return &cp
		}
	}
	// When every mmproj exceeds the VRAM budget (FitWontFit), fall back to the smallest
	// projector to minimize memory pressure rather than picking the largest/highest-rank one.
	smallest := pool[0]
	for _, c := range pool[1:] {
		if c.sizeBytes < smallest.sizeBytes ||
			(c.sizeBytes == smallest.sizeBytes && c.rank > smallest.rank) ||
			(c.sizeBytes == smallest.sizeBytes && c.rank == smallest.rank && c.path < smallest.path) {
			smallest = c
		}
	}
	cp := smallest
	return &cp
}

func groupGGUFFiles(files []manifest.FileEntry) []*ggufGroup {
	byKey := make(map[string]*ggufGroup)
	var groups []*ggufGroup

	for _, f := range files {
		norm := normalizeSlashPath(f.Path)
		lower := strings.ToLower(norm)
		if !strings.HasSuffix(lower, ".gguf") || IsMMProjPath(norm) || IsAuxiliaryGGUFPath(norm) {
			continue
		}
		dir := path.Dir(norm)
		base := path.Base(norm)
		sz := positiveInt64(f.SizeBytes)

		var key, displayName string
		shardIdx := 1
		expectedTotal := 0
		if m := splitGGUFRe.FindStringSubmatch(base); m != nil {
			prefix := m[1]
			idx, _ := strconv.Atoi(m[2])
			total, _ := strconv.Atoi(m[3])
			if idx < 1 || total < 1 || idx > total {
				continue
			}
			if total >= 2 {
				shardIdx = idx
				expectedTotal = total
				key = strings.ToLower(dir + "/" + prefix + "#" + strconv.Itoa(total))
				displayName = prefix
			}
		}
		if key == "" {
			key = lower
			displayName = strings.TrimSuffix(base, path.Ext(base))
		}
		grp, exists := byKey[key]
		if !exists {
			grp = &ggufGroup{
				key:           key,
				dir:           dir,
				displayName:   displayName,
				expectedTotal: expectedTotal,
			}
			byKey[key] = grp
			groups = append(groups, grp)
		}
		grp.shards = append(grp.shards, ggufShard{
			path:  f.Path,
			index: shardIdx,
			size:  sz,
		})
		grp.totalBytes = safeAddInt64(grp.totalBytes, sz)
	}

	completeGroups := make([]*ggufGroup, 0, len(groups))
	for _, grp := range groups {
		sort.Slice(grp.shards, func(i, j int) bool {
			if grp.shards[i].index != grp.shards[j].index {
				return grp.shards[i].index < grp.shards[j].index
			}
			return grp.shards[i].path < grp.shards[j].path
		})
		if grp.expectedTotal >= 2 {
			if len(grp.shards) != grp.expectedTotal {
				continue
			}
			complete := true
			for i, sh := range grp.shards {
				if sh.index != i+1 {
					complete = false
					break
				}
			}
			if !complete {
				continue
			}
		}
		completeGroups = append(completeGroups, grp)
	}
	return completeGroups
}

func extractGGUFQuant(filePath, fallbackStem string) (string, int) {
	norm := normalizeSlashPath(filePath)
	base := path.Base(norm)
	stem := strings.TrimSuffix(base, path.Ext(base))
	if m := splitGGUFRe.FindStringSubmatch(base); m != nil {
		stem = m[1]
	}
	dir := path.Dir(norm)

	// Search filename stem first, then parent directory name (e.g. Q4_K_M/model-00001-of-00003.gguf).
	candidates := []string{strings.ToUpper(stem)}
	if dir != "." && dir != "/" && dir != "" {
		candidates = append(candidates, strings.ToUpper(path.Base(dir)))
	}
	for _, cand := range candidates {
		for _, q := range knownGGUFQuants {
			if hasBoundaryToken(cand, q.token) {
				return q.label, q.rank
			}
		}
	}
	if fallbackStem != "" {
		return fallbackStem, 35
	}
	return stem, 35
}

func hasBoundaryToken(upper, token string) bool {
	if upper == "" || token == "" {
		return false
	}
	start := 0
	for {
		idx := strings.Index(upper[start:], token)
		if idx < 0 {
			return false
		}
		abs := start + idx
		end := abs + len(token)
		leftOK := abs == 0 || isTokenDelim(upper[abs-1])
		rightOK := end == len(upper) || isTokenDelim(upper[end])
		if leftOK && rightOK {
			return true
		}
		start = abs + 1
	}
}

func isTokenDelim(b byte) bool {
	switch b {
	case '-', '_', '.', '/', ' ', '(', ')':
		return true
	default:
		return false
	}
}

func buildFullRepoOption(m *manifest.Manifest, vramGB int, isVLM bool, hasGGUF bool) (QuantOption, bool) {
	var weightPaths []string
	var weightBytes int64
	hasSafetensors := false
	hasNPZ := false

	for _, f := range m.Files {
		lower := strings.ToLower(normalizeSlashPath(f.Path))
		switch {
		case strings.HasSuffix(lower, ".safetensors"):
			hasSafetensors = true
			weightPaths = append(weightPaths, f.Path)
			weightBytes = safeAddInt64(weightBytes, positiveInt64(f.SizeBytes))
		case strings.HasSuffix(lower, ".npz"):
			hasNPZ = true
			weightPaths = append(weightPaths, f.Path)
			weightBytes = safeAddInt64(weightBytes, positiveInt64(f.SizeBytes))
		case strings.HasSuffix(lower, ".bin"),
			strings.HasSuffix(lower, ".pt"),
			strings.HasSuffix(lower, ".pth"),
			strings.HasSuffix(lower, ".ckpt"):
			weightPaths = append(weightPaths, f.Path)
			weightBytes = safeAddInt64(weightBytes, positiveInt64(f.SizeBytes))
		}
	}

	if len(weightPaths) == 0 {
		if hasGGUF || m.TotalSizeBytes <= 0 {
			return QuantOption{}, false
		}
		weightBytes = m.TotalSizeBytes
		for _, f := range m.Files {
			weightPaths = append(weightPaths, f.Path)
		}
	}
	sort.Strings(weightPaths)

	format, label, rank := detectFullRepoFormat(m, hasSafetensors, hasNPZ)
	est := EstimateMemoryBytes(weightBytes)
	primary := ""
	if len(weightPaths) > 0 {
		primary = weightPaths[0]
	}
	return QuantOption{
		Label:          label,
		Path:           primary,
		Paths:          weightPaths,
		SizeBytes:      weightBytes,
		EstMemoryBytes: est,
		Format:         format,
		FitLevel:       ClassifyFit(est, vramGB),
		QualityRank:    rank,
		IsVLM:          isVLM,
	}, true
}

func detectFullRepoFormat(m *manifest.Manifest, hasSafetensors, hasNPZ bool) (format, label string, rank int) {
	repoUpper := strings.ToUpper(m.RepoID)
	tagSet := make(map[string]bool, len(m.Tags))
	for _, t := range m.Tags {
		tagSet[strings.ToLower(strings.TrimSpace(t))] = true
	}

	isMLX := tagSet["mlx"] || hasNPZ ||
		strings.HasPrefix(strings.ToLower(m.RepoID), "mlx-community/") ||
		hasBoundaryToken(repoUpper, "MLX")
	if isMLX {
		switch {
		case hasBoundaryToken(repoUpper, "8BIT") || strings.Contains(repoUpper, "8-BIT"):
			return "mlx", "MLX 8-bit", 90
		case hasBoundaryToken(repoUpper, "6BIT") || strings.Contains(repoUpper, "6-BIT"):
			return "mlx", "MLX 6-bit", 80
		case hasBoundaryToken(repoUpper, "4BIT") || strings.Contains(repoUpper, "4-BIT"):
			return "mlx", "MLX 4-bit", 55
		case hasBoundaryToken(repoUpper, "BF16"):
			return "mlx", "MLX BF16", 105
		default:
			return "mlx", "MLX", 75
		}
	}

	if tagSet["nvfp4"] || hasBoundaryToken(repoUpper, "NVFP4") {
		return "nvfp4", "NVFP4", 60
	}
	if tagSet["fp8"] || hasBoundaryToken(repoUpper, "FP8") {
		return "fp8", "FP8", 92
	}
	if tagSet["bf16"] || hasBoundaryToken(repoUpper, "BF16") || hasBoundaryToken(repoUpper, "BFLOAT16") {
		return "bf16", "BF16", 105
	}
	if hasSafetensors {
		return "safetensors", "Safetensors", 100
	}
	return "safetensors", "Full Repo", 95
}

func detectNonGGUFVLM(m *manifest.Manifest) bool {
	for _, t := range m.Tags {
		lt := strings.ToLower(strings.TrimSpace(t))
		if lt == "image-text-to-text" || lt == "vision" || lt == "vlm" || lt == "multimodal" {
			return true
		}
	}
	repoUpper := strings.ToUpper(m.RepoID)
	if hasBoundaryToken(repoUpper, "VL") || hasBoundaryToken(repoUpper, "VISION") || hasBoundaryToken(repoUpper, "VLM") {
		return true
	}
	for _, f := range m.Files {
		base := strings.ToLower(path.Base(normalizeSlashPath(f.Path)))
		if base == "preprocessor_config.json" || base == "video_preprocessor_config.json" {
			return true
		}
	}
	return false
}

func normalizeSlashPath(p string) string {
	s := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	s = strings.TrimPrefix(s, "./")
	s = strings.TrimPrefix(s, "/")
	return path.Clean(s)
}

func positiveInt64(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

func safeAddInt64(a, b int64) int64 {
	if b <= 0 {
		return a
	}
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func bytesToRoundedGB(totalBytes uint64) int {
	if totalBytes == 0 {
		return 0
	}
	const gib = uint64(1) << 30
	gb := totalBytes / gib
	if totalBytes%gib >= gib/2 {
		gb++
	}
	if gb == 0 {
		return 1
	}
	if gb > math.MaxInt {
		return math.MaxInt
	}
	return int(gb)
}
