package localui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/snapshotcache"
)

type offlineRepoResponse struct {
	catalog.Entry
	OfflineCache   bool   `json:"offline_cache"`
	CacheFetchedAt string `json:"cache_fetched_at,omitempty"`
}

func (s *Server) fetchCatalogUpstream(ctx context.Context, target string) (status int, body []byte, shouldFallback bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, nil, false, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "openface-localui/"+s.cfg.Version)
	resp, err := s.httpClient.Do(req)
	if err != nil {
		// Fall back on network/dial/timeout errors unless the caller explicitly cancelled the request.
		return 0, nil, !errors.Is(ctx.Err(), context.Canceled), err
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if readErr != nil {
		return resp.StatusCode, nil, !errors.Is(ctx.Err(), context.Canceled), readErr
	}
	if resp.StatusCode >= 500 ||
		resp.StatusCode == http.StatusForbidden ||
		resp.StatusCode == http.StatusTooManyRequests ||
		resp.StatusCode == http.StatusUnavailableForLegalReasons {
		return resp.StatusCode, raw, true, fmt.Errorf("upstream catalog HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, raw, false, nil
}

func (s *Server) loadOfflineSnapshot(ctx context.Context) ([]catalog.Entry, snapshotcache.LoadInfo, error) {
	entries, info, err := snapshotcache.Load(ctx, snapshotcache.Options{
		APIURL:              s.cfg.CatalogAPI,
		CacheDir:            s.cfg.SnapshotCacheDir,
		OfflineOnly:         true,
		TrustedWitnessesCSV: s.cfg.TrustedWitnesses,
		AllowUnverified:     s.cfg.AllowUnverified,
	})
	if err != nil {
		return nil, info, err
	}
	var trustedKeys map[string]bool
	enforceWitness := false
	if !s.cfg.AllowUnverified {
		trustedKeys, enforceWitness = manifest.ResolveTrustedWitnessKeys(s.cfg.CatalogAPI, s.cfg.TrustedWitnesses)
	}
	// Fail closed when witness verification is active: snapshotcache.Load cryptographically
	// verifies every HasTorrentBlob entry against trusted Ed25519 keys, so drop any unsigned
	// target entries that bypassed witness checks due to HasTorrentBlob=false and strip any
	// unverified, forged, cross-repo, or duplicate historical revisions before search/lookup.
	out := make([]catalog.Entry, 0, len(entries))
	for _, e := range entries {
		if !s.cfg.AllowUnverified && !e.HasTorrentBlob {
			continue
		}
		enrichOfflineEntry(&e)
		e.Revisions = filterVerifiedOfflineRevisions(&e, trustedKeys, enforceWitness)
		if len(e.Revisions) > 0 {
			e.RevisionCount = 1 + len(e.Revisions)
		} else {
			e.RevisionCount = 0
		}
		out = append(out, e)
	}
	if !s.cfg.AllowUnverified && len(entries) > 0 && len(out) == 0 {
		return nil, info, errors.New("offline catalog snapshot contains no Ed25519-verified entries")
	}
	return out, info, nil
}

func enrichOfflineEntry(e *catalog.Entry) {
	if e == nil {
		return
	}
	if strings.EqualFold(strings.TrimSpace(e.Manifest.RepoType), "dataset") {
		e.Manifest.RepoType = "dataset"
	} else {
		e.Manifest.RepoType = "model"
	}
	e.VerifiedOrg = e.VerifiedOrg || catalog.IsOfficialOrg(e.Manifest.RepoID)
	if e.Health == "" {
		e.Health = catalog.ClassifyHealth(e.SeederCount)
	}
	eff := manifest.EffectiveSecurity(e.Manifest)
	e.HasPickleFiles = eff.HasPickleFiles
	e.HasPythonCode = eff.HasPythonCode
	if len(eff.PythonFiles) > 0 {
		e.PythonFiles = append([]string(nil), eff.PythonFiles...)
	}
	if len(e.Manifest.Files) > 0 {
		e.FileCount = len(e.Manifest.Files)
		e.MinQuantBytes = catalog.ComputeMinQuantBytes(e.Manifest.Files)
	} else if e.MinQuantBytes < 0 {
		e.MinQuantBytes = 0
	}
}

func formatCacheFetchedAt(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (s *Server) serveOfflineCatalogSearch(w http.ResponseWriter, r *http.Request, liveErr error) {
	entries, info, err := s.loadOfflineSnapshot(r.Context())
	if err != nil {
		msg := "offline catalog cache unavailable: " + err.Error()
		if liveErr != nil && !s.cfg.Offline {
			msg = fmt.Sprintf("catalog unreachable (%v); %s", liveErr, msg)
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":         msg,
			"offline_cache": false,
		})
		return
	}

	resp := searchOfflineEntries(entries, r.URL.Query())
	resp["offline_cache"] = true
	if ts := formatCacheFetchedAt(info.FetchedAt); ts != "" {
		resp["cache_fetched_at"] = ts
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) serveOfflineCatalogRepo(w http.ResponseWriter, r *http.Request, repoType, repoID, subset, rev string, liveErr error) {
	entries, info, err := s.loadOfflineSnapshot(r.Context())
	if err != nil {
		msg := "offline catalog cache unavailable: " + err.Error()
		if liveErr != nil && !s.cfg.Offline {
			msg = fmt.Sprintf("catalog unreachable (%v); %s", liveErr, msg)
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":         msg,
			"offline_cache": false,
		})
		return
	}

	found, ok := findOfflineRepoEntry(entries, repoType, repoID, subset)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error":            fmt.Sprintf("repository %s/%s not found in offline catalog snapshot", repoType, repoID),
			"offline_cache":    true,
			"cache_fetched_at": formatCacheFetchedAt(info.FetchedAt),
		})
		return
	}

	var trustedKeys map[string]bool
	enforceWitness := false
	if !s.cfg.AllowUnverified {
		trustedKeys, enforceWitness = manifest.ResolveTrustedWitnessKeys(s.cfg.CatalogAPI, s.cfg.TrustedWitnesses)
	}

	// Strictly filter historical revisions BEFORE ?rev= lookup so forged, unsigned, or
	// cross-repo revisions can never be selected, shadow a valid revision, or cause false 409s.
	found.Revisions = filterVerifiedOfflineRevisions(&found, trustedKeys, enforceWitness)
	if len(found.Revisions) > 0 {
		found.RevisionCount = 1 + len(found.Revisions)
	} else {
		found.RevisionCount = 0
	}

	if strings.TrimSpace(rev) != "" {
		resolved, isHistorical, revErr := resolveOfflineRepoRevision(found, rev)
		if errors.Is(revErr, catalog.ErrRevisionAmbiguous) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":            fmt.Sprintf("revision prefix %q is ambiguous for %s/%s", rev, repoType, repoID),
				"offline_cache":    true,
				"cache_fetched_at": formatCacheFetchedAt(info.FetchedAt),
			})
			return
		}
		if revErr != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{
				"error":            fmt.Sprintf("revision %q for %s/%s not found in offline catalog snapshot", rev, repoType, repoID),
				"offline_cache":    true,
				"cache_fetched_at": formatCacheFetchedAt(info.FetchedAt),
			})
			return
		}
		if isHistorical {
			enrichOfflineEntry(&resolved)
		}
		found = resolved
	}

	writeJSON(w, http.StatusOK, offlineRepoResponse{
		Entry:          found,
		OfflineCache:   true,
		CacheFetchedAt: formatCacheFetchedAt(info.FetchedAt),
	})
}

func normalizeOfflineRepoTypeStrict(rt string) string {
	t := strings.ToLower(strings.TrimSpace(rt))
	if t == "" {
		return "model"
	}
	return t
}

func filterVerifiedOfflineRevisions(parent *catalog.Entry, trustedKeys map[string]bool, enforceWitness bool) []catalog.ArchivedRevision {
	if parent == nil || len(parent.Revisions) == 0 {
		return nil
	}
	parentType := normalizeOfflineRepoTypeStrict(parent.Manifest.RepoType)
	parentRepoID := strings.Trim(strings.TrimSpace(parent.Manifest.RepoID), "/")
	if parentRepoID == "" {
		return nil
	}
	parentSubset := strings.TrimSpace(parent.Manifest.Subset)
	activeIH2 := strings.ToLower(strings.TrimSpace(parent.Manifest.InfoHashV2))

	var parsedTrusted map[[32]byte]string
	if enforceWitness {
		parsedTrusted = manifest.PreparseTrustedKeys(trustedKeys)
	}

	seenIH2 := make(map[string]bool, len(parent.Revisions))
	out := make([]catalog.ArchivedRevision, 0, len(parent.Revisions))
	for i := range parent.Revisions {
		ar := parent.Revisions[i]
		if !ar.HasTorrentBlob {
			continue
		}
		if normalizeOfflineRepoTypeStrict(ar.Manifest.RepoType) != parentType {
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
		if enforceWitness {
			if _, ok := ar.Manifest.VerifyTrustedWitnessParsed(parsedTrusted); !ok {
				continue
			}
		} else {
			if ar.Manifest.HasInvalidAttestation() {
				continue
			}
		}
		seenIH2[ih2] = true
		cp := ar
		cp.VerifiedWitness = cp.Manifest.VerifiedWitnessCount()
		out = append(out, cp)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isOfflineHexLower(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func resolveOfflineRepoRevision(parent catalog.Entry, revOrHash string) (catalog.Entry, bool, error) {
	want := strings.ToLower(strings.TrimSpace(revOrHash))
	if want == "" {
		return parent, false, nil
	}

	// Pass 1: exact match on infohash_v2 or revision (case-insensitive).
	if strings.EqualFold(strings.TrimSpace(parent.Manifest.InfoHashV2), want) ||
		strings.EqualFold(strings.TrimSpace(parent.Manifest.Revision), want) {
		return parent, false, nil
	}
	for i := len(parent.Revisions) - 1; i >= 0; i-- {
		rm := &parent.Revisions[i].Manifest
		if strings.EqualFold(strings.TrimSpace(rm.InfoHashV2), want) ||
			strings.EqualFold(strings.TrimSpace(rm.Revision), want) {
			return synthesizeOfflineRevisionEntry(parent, parent.Revisions[i]), true, nil
		}
	}

	// Pass 2: unique >=7-char hex prefix match on commit SHA or infohash_v2.
	if len(want) < 7 || !isOfflineHexLower(want) {
		return catalog.Entry{}, false, catalog.ErrRevisionNotFound
	}
	matchesActive := false
	matchedArchIdx := -1
	matchCount := 0
	matchesPrefix := func(m *manifest.Manifest) bool {
		rev := strings.ToLower(strings.TrimSpace(m.Revision))
		ih := strings.ToLower(strings.TrimSpace(m.InfoHashV2))
		return (rev != "" && strings.HasPrefix(rev, want)) || (ih != "" && strings.HasPrefix(ih, want))
	}
	if matchesPrefix(&parent.Manifest) {
		matchesActive = true
		matchCount++
	}
	for i := len(parent.Revisions) - 1; i >= 0; i-- {
		if matchesPrefix(&parent.Revisions[i].Manifest) {
			matchedArchIdx = i
			matchCount++
		}
	}
	if matchCount == 0 {
		return catalog.Entry{}, false, catalog.ErrRevisionNotFound
	}
	if matchCount > 1 {
		return catalog.Entry{}, false, catalog.ErrRevisionAmbiguous
	}
	if matchesActive {
		return parent, false, nil
	}
	return synthesizeOfflineRevisionEntry(parent, parent.Revisions[matchedArchIdx]), true, nil
}

func synthesizeOfflineRevisionEntry(parent catalog.Entry, ar catalog.ArchivedRevision) catalog.Entry {
	m := ar.Manifest
	updatedAt := ar.ArchivedAt
	if updatedAt.IsZero() {
		updatedAt = m.CreatedAt
	}
	if updatedAt.IsZero() {
		updatedAt = parent.UpdatedAt
	}
	vw := m.VerifiedWitnessCount()
	entry := catalog.Entry{
		Manifest:            m,
		SeederCount:         ar.SeederCount,
		Health:              catalog.ClassifyHealth(ar.SeederCount),
		VerifiedWitness:     vw,
		VerifiedOrg:         parent.VerifiedOrg || catalog.IsOfficialOrg(m.RepoID),
		BaseModel:           parent.BaseModel,
		SubsetCount:         parent.SubsetCount,
		Subsets:             append([]catalog.SubsetSummary(nil), parent.Subsets...),
		HasTorrentBlob:      ar.HasTorrentBlob,
		UpstreamStatus:      parent.UpstreamStatus,
		UpstreamCheckedAt:   parent.UpstreamCheckedAt,
		UpstreamLatestRev:   parent.UpstreamLatestRev,
		UpstreamCommitSHA:   parent.UpstreamCommitSHA,
		UpstreamAhead:       parent.UpstreamCommitSHA != "" && m.Revision != "" && !strings.EqualFold(parent.UpstreamCommitSHA, m.Revision),
		UpstreamFailStreak:  parent.UpstreamFailStreak,
		UpstreamFirstFailAt: parent.UpstreamFirstFailAt,
		UpstreamPendingKind: parent.UpstreamPendingKind,
		Revisions:           append([]catalog.ArchivedRevision(nil), parent.Revisions...),
		Drift:               parent.Drift,
		UpdatedAt:           updatedAt,
	}
	if len(parent.Revisions) > 0 {
		entry.RevisionCount = 1 + len(parent.Revisions)
	}
	return entry
}

func findOfflineRepoEntry(entries []catalog.Entry, repoType, repoID, subset string) (catalog.Entry, bool) {
	wantType := "model"
	if strings.EqualFold(strings.TrimSpace(repoType), "dataset") {
		wantType = "dataset"
	}
	wantID := strings.Trim(strings.TrimSpace(repoID), "/")
	wantSub := strings.TrimSpace(subset)

	var matchedEntry *catalog.Entry
	var fallback *catalog.Entry
	var subsets []catalog.SubsetSummary
	for i := range entries {
		e := &entries[i]
		eType := "model"
		if strings.EqualFold(strings.TrimSpace(e.Manifest.RepoType), "dataset") {
			eType = "dataset"
		}
		if eType != wantType || !strings.EqualFold(strings.Trim(strings.TrimSpace(e.Manifest.RepoID), "/"), wantID) {
			continue
		}
		if e.Manifest.Subset != "" {
			subsets = append(subsets, catalog.SubsetSummary{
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
		if matchedEntry == nil && strings.EqualFold(strings.TrimSpace(e.Manifest.Subset), wantSub) {
			cp := *e
			matchedEntry = &cp
		}
		if wantSub == "" && fallback == nil {
			cp := *e
			fallback = &cp
		}
	}
	chosen := matchedEntry
	if chosen == nil {
		chosen = fallback
	}
	if chosen != nil {
		if len(chosen.Subsets) == 0 && len(subsets) > 1 {
			sort.Slice(subsets, func(i, j int) bool {
				return strings.ToLower(subsets[i].Subset) < strings.ToLower(subsets[j].Subset)
			})
			chosen.Subsets = subsets
			if chosen.SubsetCount == 0 {
				chosen.SubsetCount = len(subsets)
			}
		}
		return *chosen, true
	}
	return catalog.Entry{}, false
}

func searchOfflineEntries(entries []catalog.Entry, q url.Values) map[string]any {
	rawQ := strings.TrimSpace(q.Get("q"))
	var tokens []string
	if rawQ != "" {
		tokens = strings.Fields(strings.ToLower(rawQ))
		if len(tokens) > 12 {
			tokens = tokens[:12]
		}
	}
	repoType := strings.ToLower(strings.TrimSpace(q.Get("type")))
	status := strings.ToLower(strings.TrimSpace(q.Get("status")))
	official := q.Get("official") == "1" || strings.EqualFold(q.Get("official"), "true")
	format := strings.ToLower(strings.TrimSpace(q.Get("format")))
	health := strings.ToLower(strings.TrimSpace(q.Get("health")))
	lic := strings.ToLower(strings.TrimSpace(q.Get("license")))
	tag := strings.ToLower(strings.TrimSpace(q.Get("tag")))
	org := strings.ToLower(strings.TrimSpace(q.Get("org")))
	tier := -1
	if rawTier := strings.TrimSpace(q.Get("tier")); rawTier != "" {
		if n, err := strconv.Atoi(rawTier); err == nil && n >= 0 {
			tier = n
		}
	}
	minBytes, maxBytes := parseSizeBucketBounds(strings.TrimSpace(q.Get("size")))

	type scored struct {
		entry catalog.Entry
		score int
	}
	matched := make([]scored, 0, len(entries))
	for _, e := range entries {
		if repoType != "" && !strings.EqualFold(e.Manifest.RepoType, repoType) {
			continue
		}
		if status == "verified" && !e.HasTorrentBlob {
			continue
		}
		if status == "target" && e.HasTorrentBlob {
			continue
		}
		if official && !e.VerifiedOrg {
			continue
		}
		if tier >= 0 && e.Manifest.Tier != tier {
			continue
		}
		if health != "" {
			if health == "rescued" {
				if !e.HasTorrentBlob || !catalog.IsRescuedUpstream(e.UpstreamStatus) {
					continue
				}
			} else if !strings.EqualFold(string(e.Health), health) {
				continue
			}
		}
		if lic != "" && !strings.Contains(strings.ToLower(e.Manifest.License), lic) {
			continue
		}
		if tag != "" && !offlineEntryHasTag(&e, tag) {
			continue
		}
		if org != "" {
			eOrg := ""
			if slash := strings.IndexByte(e.Manifest.RepoID, '/'); slash > 0 {
				eOrg = strings.ToLower(e.Manifest.RepoID[:slash])
			}
			if eOrg != org {
				continue
			}
		}
		if format != "" && !offlineEntryMatchesFormat(&e, format) {
			continue
		}
		if minBytes > 0 && e.Manifest.TotalSizeBytes < minBytes {
			continue
		}
		if maxBytes > 0 && e.Manifest.TotalSizeBytes > maxBytes {
			continue
		}
		sc := 0
		if len(tokens) > 0 {
			var ok bool
			sc, ok = scoreOfflineEntry(&e, tokens)
			if !ok {
				continue
			}
		}
		matched = append(matched, scored{entry: e, score: sc})
	}

	sortMode := strings.ToLower(strings.TrimSpace(q.Get("sort")))
	if sortMode == "" && len(tokens) > 0 {
		sortMode = "relevance"
	}
	tieBreak := func(a, b catalog.Entry) bool {
		if a.HasTorrentBlob != b.HasTorrentBlob {
			return a.HasTorrentBlob
		}
		if a.VerifiedOrg != b.VerifiedOrg {
			return a.VerifiedOrg
		}
		if a.Manifest.Tier != b.Manifest.Tier {
			return a.Manifest.Tier < b.Manifest.Tier
		}
		if a.SeederCount != b.SeederCount {
			return a.SeederCount > b.SeederCount
		}
		al, bl := strings.ToLower(a.Manifest.RepoID), strings.ToLower(b.Manifest.RepoID)
		if al != bl {
			return al < bl
		}
		return strings.ToLower(a.Manifest.Subset) < strings.ToLower(b.Manifest.Subset)
	}

	switch sortMode {
	case "relevance":
		sort.Slice(matched, func(i, j int) bool {
			if matched[i].score != matched[j].score {
				return matched[i].score > matched[j].score
			}
			return tieBreak(matched[i].entry, matched[j].entry)
		})
	case "size_desc", "largest":
		sort.Slice(matched, func(i, j int) bool {
			if matched[i].entry.Manifest.TotalSizeBytes != matched[j].entry.Manifest.TotalSizeBytes {
				return matched[i].entry.Manifest.TotalSizeBytes > matched[j].entry.Manifest.TotalSizeBytes
			}
			return tieBreak(matched[i].entry, matched[j].entry)
		})
	case "size_asc", "smallest":
		sort.Slice(matched, func(i, j int) bool {
			if matched[i].entry.Manifest.TotalSizeBytes != matched[j].entry.Manifest.TotalSizeBytes {
				return matched[i].entry.Manifest.TotalSizeBytes < matched[j].entry.Manifest.TotalSizeBytes
			}
			return tieBreak(matched[i].entry, matched[j].entry)
		})
	case "seeders_desc", "seeders":
		sort.Slice(matched, func(i, j int) bool {
			if matched[i].entry.SeederCount != matched[j].entry.SeederCount {
				return matched[i].entry.SeederCount > matched[j].entry.SeederCount
			}
			return tieBreak(matched[i].entry, matched[j].entry)
		})
	case "recent", "newest":
		sort.Slice(matched, func(i, j int) bool {
			if !matched[i].entry.UpdatedAt.Equal(matched[j].entry.UpdatedAt) {
				return matched[i].entry.UpdatedAt.After(matched[j].entry.UpdatedAt)
			}
			return tieBreak(matched[i].entry, matched[j].entry)
		})
	case "name_asc":
		sort.Slice(matched, func(i, j int) bool {
			al, bl := strings.ToLower(matched[i].entry.Manifest.RepoID), strings.ToLower(matched[j].entry.Manifest.RepoID)
			if al != bl {
				return al < bl
			}
			return strings.ToLower(matched[i].entry.Manifest.Subset) < strings.ToLower(matched[j].entry.Manifest.Subset)
		})
	default:
		sort.Slice(matched, func(i, j int) bool {
			a, b := matched[i].entry, matched[j].entry
			if a.HasTorrentBlob != b.HasTorrentBlob {
				return a.HasTorrentBlob
			}
			aRes := catalog.IsRescuedUpstream(a.UpstreamStatus) && a.SeederCount < 10
			bRes := catalog.IsRescuedUpstream(b.UpstreamStatus) && b.SeederCount < 10
			if aRes != bRes {
				return aRes
			}
			if a.Manifest.Tier != b.Manifest.Tier {
				return a.Manifest.Tier < b.Manifest.Tier
			}
			if a.SeederCount != b.SeederCount {
				return a.SeederCount < b.SeederCount
			}
			return tieBreak(a, b)
		})
	}

	limit := 18
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		if n, err := strconv.Atoi(rawLimit); err == nil && n > 0 {
			if n > 200 {
				n = 200
			}
			limit = n
		}
	}
	total := len(matched)
	offset := 0
	if rawOff := strings.TrimSpace(q.Get("offset")); rawOff != "" {
		if n, err := strconv.Atoi(rawOff); err == nil && n >= 0 {
			offset = n
		}
	} else if rawPage := strings.TrimSpace(q.Get("page")); rawPage != "" {
		if p, err := strconv.Atoi(rawPage); err == nil && p >= 1 {
			if p-1 > math.MaxInt/limit || (p-1)*limit > total {
				offset = total
			} else {
				offset = (p - 1) * limit
			}
		}
	}

	start := offset
	if start < 0 {
		start = 0
	}
	if start > total {
		start = total
	}
	end := total
	if limit < total-start {
		end = start + limit
	}

	items := make([]catalog.Entry, 0, end-start)
	for _, sc := range matched[start:end] {
		cp := sc.entry
		// Slim list response omits Manifest.Files and historical Revisions just like /api/v1/repos?slim=1.
		cp.Manifest.Files = nil
		if len(cp.Revisions) > 0 {
			cp.RevisionCount = 1 + len(cp.Revisions)
		} else {
			cp.RevisionCount = 0
		}
		cp.Revisions = nil
		cp.DHTRecord = nil
		if cp.SliceHealth != nil {
			sh := *cp.SliceHealth
			sh.Slices = nil
			cp.SliceHealth = &sh
		}
		items = append(items, cp)
	}

	totalPages := 1
	if total > 0 && limit > 0 {
		totalPages = ((total - 1) / limit) + 1
	}
	page := (offset / limit) + 1
	return map[string]any{
		"items":       items,
		"count":       len(items),
		"total":       total,
		"page":        page,
		"limit":       limit,
		"total_pages": totalPages,
		"offset":      offset,
	}
}

func offlineEntryHasTag(e *catalog.Entry, wantLower string) bool {
	for _, tg := range e.Manifest.Tags {
		if strings.EqualFold(strings.TrimSpace(tg), wantLower) {
			return true
		}
	}
	return false
}

func offlineEntryMatchesFormat(e *catalog.Entry, format string) bool {
	repoLower := strings.ToLower(e.Manifest.RepoID)
	summaryLower := strings.ToLower(e.Manifest.Summary)
	switch format {
	case "gguf":
		if strings.Contains(repoLower, "gguf") || offlineEntryHasTag(e, "gguf") {
			return true
		}
		for _, f := range e.Manifest.Files {
			if strings.HasSuffix(strings.ToLower(f.Path), ".gguf") {
				return true
			}
		}
		return false
	case "safetensors":
		if offlineEntryHasTag(e, "safetensors") {
			return true
		}
		for _, f := range e.Manifest.Files {
			if strings.HasSuffix(strings.ToLower(f.Path), ".safetensors") {
				return true
			}
		}
		return false
	case "parquet":
		for _, f := range e.Manifest.Files {
			p := strings.ToLower(f.Path)
			if strings.HasSuffix(p, ".parquet") || strings.HasSuffix(p, ".arrow") {
				return true
			}
		}
		return strings.EqualFold(e.Manifest.RepoType, "dataset") && offlineEntryHasTag(e, "parquet")
	case "multimodal":
		for _, kw := range []string{"multimodal", "vision", "image-to-text", "text-to-image", "text-to-video", "audio", "speech", "diffusion", "ocr", "vlm", "video"} {
			if offlineEntryHasTag(e, kw) {
				return true
			}
		}
		for _, kw := range []string{"-vl-", "vl-", "vision", "flux", "wan2", "whisper", "kokoro", "chatterbox", "sam2", "stable-diffusion", "ocr", "qwen-image", "molmo"} {
			if strings.Contains(repoLower, kw) || strings.Contains(summaryLower, kw) {
				return true
			}
		}
		return false
	default:
		return true
	}
}

func parseSizeBucketBounds(bucket string) (int64, int64) {
	switch strings.ToLower(bucket) {
	case "lt10g":
		return 0, 10_000_000_000
	case "10g-50g":
		return 10_000_000_000, 50_000_000_000
	case "50g-250g":
		return 50_000_000_000, 250_000_000_000
	case "gt250g":
		return 250_000_000_000, 0
	default:
		return 0, 0
	}
}

func scoreOfflineEntry(e *catalog.Entry, tokens []string) (int, bool) {
	repoLower := strings.ToLower(e.Manifest.RepoID)
	orgLower := ""
	repoName := repoLower
	if slash := strings.IndexByte(repoLower, '/'); slash >= 0 {
		orgLower = repoLower[:slash]
		if slash+1 < len(repoLower) {
			repoName = repoLower[slash+1:]
		}
	}
	subLower := strings.ToLower(e.Manifest.Subset)
	sumLower := strings.ToLower(e.Manifest.Summary)
	licLower := strings.ToLower(e.Manifest.License)
	typeLower := strings.ToLower(e.Manifest.RepoType)
	ih2Lower := strings.ToLower(e.Manifest.InfoHashV2)
	ih1Lower := strings.ToLower(e.Manifest.InfoHashV1)
	tagsLower := make([]string, len(e.Manifest.Tags))
	for i, tg := range e.Manifest.Tags {
		tagsLower[i] = strings.ToLower(tg)
	}

	total := 0
	for _, tok := range tokens {
		sc := 0
		switch {
		case repoLower == tok || repoName == tok:
			sc += 200
		case strings.HasPrefix(repoName, tok) || strings.HasPrefix(repoLower, tok):
			sc += 100
		case strings.Contains(repoLower, tok):
			sc += 60
		}
		if orgLower != "" && orgLower == tok {
			sc += 60
		}
		if subLower != "" {
			if subLower == tok {
				sc += 70
			} else if strings.Contains(subLower, tok) {
				sc += 45
			}
		}
		for _, tg := range tagsLower {
			if tg == tok {
				sc += 45
				break
			} else if strings.Contains(tg, tok) {
				sc += 25
				break
			}
		}
		if strings.Contains(sumLower, tok) {
			sc += 20
		}
		if strings.Contains(licLower, tok) {
			sc += 15
		}
		if typeLower == tok {
			sc += 10
		}
		if len(tok) >= 8 && ((ih2Lower != "" && strings.HasPrefix(ih2Lower, tok)) || (ih1Lower != "" && strings.HasPrefix(ih1Lower, tok))) {
			sc += 180
		}
		if sc == 0 {
			return 0, false
		}
		total += sc
	}
	return total, true
}
