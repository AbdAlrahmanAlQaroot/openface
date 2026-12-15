package catalog

import (
	"path"
	"sort"
	"strings"
)

const (
	// MaxRelatedVariants caps the number of sibling variants returned by Store.RelatedVariants.
	MaxRelatedVariants = 24

	FormatBF16        = "BF16"
	FormatFP8         = "FP8"
	FormatGGUF        = "GGUF"
	FormatMLX         = "MLX"
	FormatNVFP4       = "NVFP4"
	FormatAWQ         = "AWQ"
	FormatGPTQ        = "GPTQ"
	FormatEXL2        = "EXL2"
	FormatDataset     = "Dataset"
	FormatSafetensors = "Safetensors"
	FormatPyTorch     = "PyTorch"
)

// VariantSummary describes a sibling verified archive in the same model/dataset family
// for the Format & Quantization Switcher API.
type VariantSummary struct {
	RepoID         string       `json:"repo_id"`
	RepoType       string       `json:"repo_type"`
	Subset         string       `json:"subset,omitempty"`
	Format         string       `json:"format"`
	Family         string       `json:"family,omitempty"`
	TotalSizeBytes int64        `json:"total_size_bytes"`
	SeederCount    int          `json:"seeder_count"`
	Health         HealthStatus `json:"health"`
	VerifiedOrg    bool         `json:"verified_org"`
	SafeWeights    bool         `json:"safe_weights"`
	HasPickleFiles bool         `json:"has_pickle_files,omitempty"`
	HasPythonCode  bool         `json:"has_python_code,omitempty"`
	HasTorrentBlob bool         `json:"has_torrent_blob"`
	InfoHashV2     string       `json:"infohash_v2,omitempty"`
	Tier           int          `json:"tier"`
	UpstreamStatus string       `json:"upstream_status,omitempty"`
	UpstreamAhead  bool         `json:"upstream_ahead,omitempty"`
}

// DetectArchiveFormat inspects RepoID, Tags, and Manifest.Files to classify an entry into a
// canonical format/quantization label (BF16, FP8, GGUF, MLX, NVFP4, AWQ, GPTQ, EXL2, Dataset, Safetensors).
func DetectArchiveFormat(e *Entry) string {
	if e == nil {
		return ""
	}
	if strings.EqualFold(e.Manifest.RepoType, "dataset") {
		return FormatDataset
	}

	orgLower := strings.ToLower(repoOrgPrefix(e.Manifest.RepoID))
	repoName := repoNamePart(e.Manifest.RepoID)
	tokens := tokenizeModelName(repoName)

	tagSet := make(map[string]bool, len(e.Manifest.Tags))
	for _, tg := range e.Manifest.Tags {
		tl := strings.ToLower(strings.TrimSpace(tg))
		if tl != "" {
			tagSet[tl] = true
		}
	}

	hasGGUFFile := false
	hasSafetensorsFile := false
	hasPickleFile := false
	hasMLXFile := false
	for _, f := range e.Manifest.Files {
		p := strings.ToLower(strings.TrimSpace(f.Path))
		base := path.Base(strings.ReplaceAll(p, "\\", "/"))
		switch {
		case strings.HasSuffix(p, ".gguf"):
			hasGGUFFile = true
		case strings.HasSuffix(p, ".safetensors"):
			hasSafetensorsFile = true
		case strings.HasSuffix(p, ".bin"), strings.HasSuffix(p, ".pt"),
			strings.HasSuffix(p, ".pth"), strings.HasSuffix(p, ".pkl"),
			strings.HasSuffix(p, ".pickle"), strings.HasSuffix(p, ".ckpt"):
			hasPickleFile = true
		case base == "weights.npz" || strings.HasSuffix(base, ".mlx"):
			hasMLXFile = true
		}
	}

	if hasGGUFFile || tagSet["gguf"] || hasAnyToken(tokens, "gguf") {
		return FormatGGUF
	}
	if orgLower == "mlx-community" || tagSet["mlx"] || tagSet["apple-mlx"] || hasMLXFile || hasAnyToken(tokens, "mlx") {
		return FormatMLX
	}
	if tagSet["nvfp4"] || tagSet["fp4"] || tagSet["mxfp4"] || hasAnyToken(tokens, "nvfp4", "fp4", "mxfp4") {
		return FormatNVFP4
	}
	if tagSet["exl2"] || tagSet["exllamav2"] || hasAnyToken(tokens, "exl2", "exllamav2") {
		return FormatEXL2
	}
	if tagSet["awq"] || hasAnyToken(tokens, "awq") {
		return FormatAWQ
	}
	if tagSet["gptq"] || hasAnyToken(tokens, "gptq") {
		return FormatGPTQ
	}
	if tagSet["fp8"] || tagSet["f8_e4m3"] || tagSet["fp8_e4m3"] || hasAnyToken(tokens, "fp8") {
		return FormatFP8
	}
	if tagSet["bf16"] || tagSet["bfloat16"] || hasAnyToken(tokens, "bf16", "bfloat16") {
		return FormatBF16
	}
	if hasSafetensorsFile || tagSet["safetensors"] {
		return FormatSafetensors
	}
	if hasPickleFile {
		return FormatPyTorch
	}
	return FormatSafetensors
}

func isQuantizedFormat(format string) bool {
	switch format {
	case FormatGGUF, FormatMLX, FormatAWQ, FormatGPTQ, FormatEXL2, FormatFP8, FormatNVFP4:
		return true
	default:
		return false
	}
}

// NormalizeModelFamily computes a canonical model/dataset family key for grouping related
// format and quantization variants. Datasets preserve their org prefix so distinct
// organizations' identically named datasets never collide. For models, it honors Entry.BaseModel,
// explicit `base_model:quantized:` tags (and bare `base_model:` tags ONLY when the entry itself
// is classified as a quantized format), falling back to stripping quantizer org prefixes and
// trailing format/precision suffixes (while preserving distinct model variants such as "instruct").
func NormalizeModelFamily(e *Entry) string {
	if e == nil {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(e.Manifest.RepoType), "dataset") {
		return normalizeDatasetFamilyName(e.Manifest.RepoID)
	}
	if bm := strings.TrimSpace(e.BaseModel); bm != "" {
		if norm := NormalizeFamilyName(bm); norm != "" {
			return norm
		}
	}
	if tagBase := extractBaseModelFromTags(e.Manifest.Tags, isQuantizedFormat(DetectArchiveFormat(e))); tagBase != "" {
		if norm := NormalizeFamilyName(tagBase); norm != "" {
			return norm
		}
	}
	return NormalizeFamilyName(e.Manifest.RepoID)
}

func normalizeDatasetFamilyName(raw string) string {
	trimmed := strings.ToLower(strings.Trim(strings.TrimSpace(raw), "/"))
	if trimmed == "" {
		return ""
	}
	org, repo, hasSlash := strings.Cut(trimmed, "/")
	if !hasSlash {
		return NormalizeFamilyName(trimmed)
	}
	normRepo := NormalizeFamilyName(repo)
	if org == "" {
		return normRepo
	}
	if normRepo == "" {
		return org
	}
	return org + "/" + normRepo
}

func extractBaseModelFromTags(tags []string, isQuantized bool) string {
	var plainBase string
	hasDerivedSubtype := false
	for _, raw := range tags {
		t := strings.TrimSpace(raw)
		tl := strings.ToLower(t)
		if !strings.HasPrefix(tl, "base_model:") {
			continue
		}
		rest := strings.TrimSpace(t[len("base_model:"):])
		restLower := strings.ToLower(rest)
		switch {
		case strings.HasPrefix(restLower, "quantized:"):
			if v := strings.TrimSpace(rest[len("quantized:"):]); v != "" {
				return v
			}
		case strings.HasPrefix(restLower, "finetune:"),
			strings.HasPrefix(restLower, "adapter:"),
			strings.HasPrefix(restLower, "merge:"):
			hasDerivedSubtype = true
		default:
			if rest != "" && !strings.Contains(rest, ":") && plainBase == "" {
				plainBase = rest
			}
		}
	}
	if plainBase != "" && isQuantized && !hasDerivedSubtype {
		return plainBase
	}
	return ""
}

// NormalizeFamilyName normalizes a repo ID or model name (e.g. "bartowski/Qwen_Qwen3-32B-GGUF"
// or "mlx-community/Llama-3.3-70B-Instruct-MLX-4bit") into a canonical family key ("qwen3-32b",
// "llama-3.3-70b").
func NormalizeFamilyName(raw string) string {
	name := repoNamePart(raw)
	if name == "" {
		return ""
	}
	// Quantizer repos often prefix the upstream lab name with an underscore, e.g.
	// "bartowski/Qwen_Qwen3-32B-GGUF" or "bartowski/meta-llama_Llama-3.3-70B-Instruct-GGUF".
	if idx := strings.IndexByte(name, '_'); idx > 0 && idx+1 < len(name) {
		prefix := name[:idx]
		if IsOfficialOrg(prefix + "/placeholder") {
			name = name[idx+1:]
		}
	}

	tokens := tokenizeModelName(name)
	if len(tokens) == 0 {
		return ""
	}

	sawEXL2 := false
	for len(tokens) > 1 {
		last := tokens[len(tokens)-1]

		// Multi-token quant suffixes (e.g. q4-k-m, q5-k-s, q6-k, q8-0, iq4-xs).
		if len(tokens) >= 3 && isGGUFQPrefix(tokens[len(tokens)-3]) && tokens[len(tokens)-2] == "k" && isGGUFKVariant(last) {
			tokens = tokens[:len(tokens)-3]
			continue
		}
		if len(tokens) >= 2 && isGGUFQPrefix(tokens[len(tokens)-2]) && (last == "k" || last == "0" || last == "1") {
			tokens = tokens[:len(tokens)-2]
			continue
		}
		if len(tokens) >= 2 && isGGUFIQPrefix(tokens[len(tokens)-2]) && isGGUFIQVariant(last) {
			tokens = tokens[:len(tokens)-2]
			continue
		}

		// EXL2 head-size markers (e.g. "-4.0bpw-h6-exl2") only strip once exl2 was seen.
		if sawEXL2 && (last == "h4" || last == "h6" || last == "h8") {
			tokens = tokens[:len(tokens)-1]
			continue
		}
		if last == "exl2" || last == "exllamav2" {
			sawEXL2 = true
			tokens = tokens[:len(tokens)-1]
			continue
		}
		if isStripSuffixToken(last) || isBPWToken(last) || isBitWidthToken(last) || isCompactGGUFQuantToken(last) {
			tokens = tokens[:len(tokens)-1]
			continue
		}
		break
	}
	return strings.Join(tokens, "-")
}

func repoNamePart(raw string) string {
	trimmed := strings.Trim(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ""
	}
	if slash := strings.LastIndexByte(trimmed, '/'); slash >= 0 && slash+1 < len(trimmed) {
		return trimmed[slash+1:]
	}
	return trimmed
}

// tokenizeModelName lowercases s and splits into alphanumeric tokens, preserving decimal
// points strictly between digits (e.g. "3.3", "2.5", "0.6").
func tokenizeModelName(s string) []string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return nil
	}
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if isAlphaNum {
			cur.WriteByte(c)
			continue
		}
		if c == '.' && i > 0 && i+1 < len(s) && isASCIIByteDigit(s[i-1]) && isASCIIByteDigit(s[i+1]) {
			cur.WriteByte(c)
			continue
		}
		flush()
	}
	flush()
	return tokens
}

func isASCIIByteDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func hasAnyToken(tokens []string, targets ...string) bool {
	for _, tok := range tokens {
		for _, want := range targets {
			if tok == want {
				return true
			}
		}
	}
	return false
}

var trailingVariantStripTokens = map[string]bool{
	"gguf":        true,
	"mlx":         true,
	"nvfp4":       true,
	"fp4":         true,
	"mxfp4":       true,
	"fp8":         true,
	"fp16":        true,
	"bf16":        true,
	"bfloat16":    true,
	"f16":         true,
	"f32":         true,
	"awq":         true,
	"gptq":        true,
	"exl2":        true,
	"exllamav2":   true,
	"bnb":         true,
	"hqq":         true,
	"aqlm":        true,
	"eetq":        true,
	"marlin":      true,
	"squeezellm":  true,
	"safetensors": true,
	"onnx":        true,
	"openvino":    true,
	"tensorrt":    true,
	"coreml":      true,
	"trt":         true,
	"rkllm":       true,
	"int4":        true,
	"int8":        true,
	"uint4":       true,
	"uint8":       true,
	"w4a16":       true,
	"w8a8":        true,
	"w8a16":       true,
	"w4a8":        true,
	"dynamic":     true,
	"static":      true,
	"block":       true,
	"channel":     true,
	"imatrix":     true,
	"quant":       true,
	"quantized":   true,
	"compressed":  true,
	"hf":          true,
	"unsloth":     true,
}

func isStripSuffixToken(tok string) bool {
	return trailingVariantStripTokens[tok]
}

func isBitWidthToken(tok string) bool {
	if !strings.HasSuffix(tok, "bit") || len(tok) < 4 || len(tok) > 5 {
		return false
	}
	num := tok[:len(tok)-3]
	for i := 0; i < len(num); i++ {
		if !isASCIIByteDigit(num[i]) {
			return false
		}
	}
	return true
}

func isBPWToken(tok string) bool {
	if !strings.HasSuffix(tok, "bpw") || len(tok) < 4 {
		return false
	}
	num := tok[:len(tok)-3]
	dots := 0
	for i := 0; i < len(num); i++ {
		if num[i] == '.' {
			dots++
			if dots > 1 {
				return false
			}
			continue
		}
		if !isASCIIByteDigit(num[i]) {
			return false
		}
	}
	return len(num) > 0 && num[0] != '.' && num[len(num)-1] != '.'
}

func isGGUFQPrefix(tok string) bool {
	return len(tok) == 2 && tok[0] == 'q' && tok[1] >= '2' && tok[1] <= '8'
}

func isGGUFKVariant(tok string) bool {
	return tok == "m" || tok == "s" || tok == "l" || tok == "xs" || tok == "xl"
}

func isGGUFIQPrefix(tok string) bool {
	return len(tok) == 3 && tok[0] == 'i' && tok[1] == 'q' && tok[2] >= '1' && tok[2] <= '4'
}

func isGGUFIQVariant(tok string) bool {
	return tok == "xs" || tok == "xxs" || tok == "m" || tok == "s" || tok == "nl"
}

func isCompactGGUFQuantToken(tok string) bool {
	if isGGUFQPrefix(tok) || isGGUFIQPrefix(tok) {
		return true
	}
	switch tok {
	case "q4km", "q4ks", "q5km", "q5ks", "q6k", "q80", "iq4xs", "iq3xxs", "iq2xxs":
		return true
	}
	return false
}

func variantFormatTier(format string) int {
	switch format {
	case FormatBF16, FormatSafetensors:
		return 0
	case FormatFP8:
		return 1
	case FormatGGUF:
		return 2
	case FormatMLX:
		return 3
	case FormatNVFP4:
		return 4
	case FormatAWQ:
		return 5
	case FormatGPTQ:
		return 6
	case FormatEXL2:
		return 7
	case FormatDataset:
		return 8
	default:
		return 9
	}
}

func familyIndexKey(repoType, family string) string {
	rt := strings.ToLower(strings.TrimSpace(repoType))
	if rt == "" {
		rt = "model"
	}
	return rt + "\x00" + strings.ToLower(strings.TrimSpace(family))
}

func (e *Entry) archiveFormat() string {
	if e.cachedReady && e.cachedFormat != "" {
		return e.cachedFormat
	}
	return DetectArchiveFormat(e)
}

func (e *Entry) modelFamily() string {
	if e.cachedReady && e.cachedFamily != "" {
		return e.cachedFamily
	}
	return NormalizeModelFamily(e)
}

func (s *Store) rebuildFamilyIndexLocked() {
	idx := make(map[string][]*Entry, len(s.entries))
	for _, e := range s.entries {
		if e == nil {
			continue
		}
		fam := e.modelFamily()
		if fam == "" {
			continue
		}
		fk := familyIndexKey(e.Manifest.RepoType, fam)
		idx[fk] = append(idx[fk], e)
	}
	s.byFamilyKey = idx
}

func (s *Store) indexDeleteFamilyLocked(e *Entry) {
	if e == nil || s.byFamilyKey == nil {
		return
	}
	fam := e.modelFamily()
	if fam == "" {
		return
	}
	fk := familyIndexKey(e.Manifest.RepoType, fam)
	list := s.byFamilyKey[fk]
	for i, cur := range list {
		if cur == e {
			list[i] = list[len(list)-1]
			list[len(list)-1] = nil
			list = list[:len(list)-1]
			if len(list) == 0 {
				delete(s.byFamilyKey, fk)
			} else {
				s.byFamilyKey[fk] = list
			}
			return
		}
	}
}

func (s *Store) indexPutFamilyLocked(oldEntry, newEntry *Entry) {
	if s.byFamilyKey == nil {
		s.rebuildFamilyIndexLocked()
		return
	}
	if oldEntry != nil && oldEntry != newEntry {
		oldFam := oldEntry.modelFamily()
		newFam := ""
		if newEntry != nil {
			newFam = newEntry.modelFamily()
		}
		oldFK := familyIndexKey(oldEntry.Manifest.RepoType, oldFam)
		if newEntry != nil && oldFam != "" && newFam == oldFam &&
			familyIndexKey(newEntry.Manifest.RepoType, newFam) == oldFK {
			list := s.byFamilyKey[oldFK]
			for i, cur := range list {
				if cur == oldEntry {
					list[i] = newEntry
					return
				}
			}
			s.byFamilyKey[oldFK] = append(list, newEntry)
			return
		}
		s.indexDeleteFamilyLocked(oldEntry)
	}
	if newEntry != nil {
		fam := newEntry.modelFamily()
		if fam == "" {
			return
		}
		fk := familyIndexKey(newEntry.Manifest.RepoType, fam)
		for _, cur := range s.byFamilyKey[fk] {
			if cur == newEntry {
				return
			}
		}
		s.byFamilyKey[fk] = append(s.byFamilyKey[fk], newEntry)
	}
}

// RelatedVariants returns up to 24 sibling verified archives belonging to the same model/dataset
// family as (repoType, repoID). Results are ranked deterministically:
//  1. Official Orgs (VerifiedOrg == true) & safe weights (!HasPythonCode && !HasPickleFiles) FIRST
//  2. Format tier (BF16/Safetensors, FP8, GGUF, MLX, NVFP4, AWQ, GPTQ, EXL2, others)
//  3. Active seeders descending
func (s *Store) RelatedVariants(repoType, repoID string) []VariantSummary {
	wantType := strings.ToLower(strings.TrimSpace(repoType))
	if wantType == "" {
		wantType = "model"
	}
	wantRepoLower := strings.ToLower(strings.Trim(strings.TrimSpace(repoID), "/"))
	if wantRepoLower == "" {
		return nil
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	// Resolve family key from the stored entry when present (honoring BaseModel / base_model: tags),
	// falling back to RepoID normalization.
	var target *Entry
	if list := s.byRepoKey[repoLookupKey(wantType, wantRepoLower)]; len(list) > 0 {
		for _, cand := range list {
			if target == nil || (!target.HasTorrentBlob && cand.HasTorrentBlob) {
				target = cand
			}
		}
	}
	family := ""
	if target != nil {
		family = target.modelFamily()
	} else if wantType == "dataset" {
		family = normalizeDatasetFamilyName(wantRepoLower)
	} else {
		family = NormalizeFamilyName(wantRepoLower)
	}
	if family == "" {
		return nil
	}

	fk := familyIndexKey(wantType, family)
	var candidates []*Entry
	if s.byFamilyKey != nil {
		candidates = s.byFamilyKey[fk]
	} else {
		for _, e := range s.entries {
			if e != nil && strings.EqualFold(e.Manifest.RepoType, wantType) && e.modelFamily() == family {
				candidates = append(candidates, e)
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	// Deduplicate verified sibling entries by repo_id (picking the highest-seeded representative subset).
	bestByRepo := make(map[string]*Entry, len(candidates))
	for _, e := range candidates {
		if e == nil || !e.HasTorrentBlob {
			continue
		}
		if !strings.EqualFold(e.Manifest.RepoType, wantType) {
			continue
		}
		rk := strings.ToLower(strings.Trim(strings.TrimSpace(e.Manifest.RepoID), "/"))
		if rk == "" || rk == wantRepoLower {
			continue
		}
		prev, exists := bestByRepo[rk]
		if !exists || e.SeederCount > prev.SeederCount ||
			(e.SeederCount == prev.SeederCount && strings.ToLower(e.Manifest.Subset) < strings.ToLower(prev.Manifest.Subset)) {
			bestByRepo[rk] = e
		}
	}
	if len(bestByRepo) == 0 {
		return nil
	}

	out := make([]VariantSummary, 0, len(bestByRepo))
	for _, e := range bestByRepo {
		sec := e.effectiveSecurity()
		safe := !sec.HasPythonCode && !sec.HasPickleFiles
		out = append(out, VariantSummary{
			RepoID:         e.Manifest.RepoID,
			RepoType:       e.Manifest.RepoType,
			Subset:         e.Manifest.Subset,
			Format:         e.archiveFormat(),
			Family:         family,
			TotalSizeBytes: e.Manifest.TotalSizeBytes,
			SeederCount:    e.SeederCount,
			Health:         e.Health,
			VerifiedOrg:    e.isOfficial(),
			SafeWeights:    safe,
			HasPickleFiles: sec.HasPickleFiles,
			HasPythonCode:  sec.HasPythonCode,
			HasTorrentBlob: e.HasTorrentBlob,
			InfoHashV2:     e.Manifest.InfoHashV2,
			Tier:           e.Manifest.Tier,
			UpstreamStatus: e.UpstreamStatus,
			UpstreamAhead:  e.UpstreamAhead,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		aTrustedSafe := a.VerifiedOrg && a.SafeWeights
		bTrustedSafe := b.VerifiedOrg && b.SafeWeights
		if aTrustedSafe != bTrustedSafe {
			return aTrustedSafe
		}
		if a.VerifiedOrg != b.VerifiedOrg {
			return a.VerifiedOrg
		}
		if a.SafeWeights != b.SafeWeights {
			return a.SafeWeights
		}
		ta, tb := variantFormatTier(a.Format), variantFormatTier(b.Format)
		if ta != tb {
			return ta < tb
		}
		if a.SeederCount != b.SeederCount {
			return a.SeederCount > b.SeederCount
		}
		if a.Tier != b.Tier {
			return a.Tier < b.Tier
		}
		return strings.ToLower(a.RepoID) < strings.ToLower(b.RepoID)
	})

	if len(out) > MaxRelatedVariants {
		out = out[:MaxRelatedVariants]
	}
	return out
}
