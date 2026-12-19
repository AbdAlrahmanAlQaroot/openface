package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
	"github.com/openface-ai/openface/pkg/snapshotcache"
)

type revisionsResponse struct {
	RepoType        string                    `json:"repo_type"`
	RepoID          string                    `json:"repo_id"`
	Subset          string                    `json:"subset,omitempty"`
	CurrentRevision string                    `json:"current_revision"`
	RevisionCount   int                       `json:"revision_count"`
	Revisions       []catalog.RevisionSummary `json:"revisions"`
	Drift           *catalog.DriftSummary     `json:"drift,omitempty"`
	OfflineCache    bool                      `json:"offline_cache,omitempty"`
}

func cmdRevisions(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return cmdRevisionsWithWriters(ctx, args, os.Stdout, os.Stderr)
}

func cmdRevisionsWithWriters(ctx context.Context, args []string, out, errOut io.Writer) error {
	if out == nil {
		out = os.Stdout
	}
	if errOut == nil {
		errOut = os.Stderr
	}

	fs := flag.NewFlagSet("revisions", flag.ContinueOnError)
	fs.SetOutput(errOut)
	repoFlag := fs.String("repo", "", "Repository ID (e.g. Qwen/Qwen3-0.6B-FP8)")
	repoType := fs.String("type", "model", "Repository type: model or dataset")
	subset := fs.String("subset", "", "Optional dataset/model archive subset label")
	var apiURL string
	fs.StringVar(&apiURL, "api", "https://openface.co", "OpenFace catalog API URL")
	fs.StringVar(&apiURL, "catalog", "https://openface.co", "Alias for --api")
	offline := fs.Bool("offline", false, "Read strictly from the locally cached verified catalog snapshot (zero network)")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex)")
	allowUnverified := fs.Bool("allow-unverified", false, "Allow unverified offline snapshot entries (unsafe)")
	asJSON := fs.Bool("json", false, "Output revisions and drift classification as JSON")
	nf := bindCatalogProxyFlags(fs)

	if err := parseFlagsFlexible(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	targetRepo := strings.TrimSpace(*repoFlag)
	if targetRepo == "" && fs.NArg() > 0 {
		targetRepo = strings.TrimSpace(fs.Arg(0))
	}
	if targetRepo == "" {
		return fmt.Errorf("usage: openface revisions <org/repo> [--type model|dataset] [--subset <name>] [--api <url>] [--offline] [--json]")
	}
	if err := validateRepoID(targetRepo); err != nil {
		return err
	}
	validType, err := validateRepoType(*repoType)
	if err != nil {
		return err
	}
	wantSub := strings.TrimSpace(*subset)

	apiBase := strings.TrimRight(strings.TrimSpace(apiURL), "/")
	if apiBase == "" {
		apiBase = "https://openface.co"
	}
	if !strings.HasPrefix(apiBase, "http://") && !strings.HasPrefix(apiBase, "https://") {
		return fmt.Errorf("invalid --api URL %q (expected http:// or https://)", apiURL)
	}
	if strings.TrimSpace(*trustedWitnesses) != "" {
		if _, err := manifest.ParseTrustedWitnessKeysStrict(*trustedWitnesses); err != nil {
			return fmt.Errorf("invalid --trusted-witnesses: %w", err)
		}
	}
	netCfg, err := nf.resolveNetworkConfig()
	if err != nil {
		return err
	}

	var (
		res       revisionsResponse
		resolved  bool
		onlineErr error
	)

	if !*offline {
		client, cerr := netCfg.catalogHTTPClient(30*time.Second, apiBase)
		if cerr != nil {
			return cerr
		}
		apiMirrors := mirror.BuildCandidateList(apiBase, nil)
		reqPath := fmt.Sprintf("/api/v1/repos/%s/%s/revisions", validType, escapeRepoIDPath(targetRepo))
		if wantSub != "" {
			reqPath += "?subset=" + url.QueryEscape(wantSub)
		}

		resp, winner, gerr := mirror.GetWithFailover(ctx, client, apiMirrors, reqPath)
		if gerr != nil {
			onlineErr = fastfetch.RedactURLError(gerr)
		} else {
			body, rerr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
			resp.Body.Close()
			if rerr != nil {
				onlineErr = fastfetch.RedactURLError(rerr)
			} else if resp.StatusCode == http.StatusOK {
				if derr := json.Unmarshal(body, &res); derr != nil {
					return fmt.Errorf("decode revisions response from %s: %w", winner, derr)
				}
				if res.RepoType == "" {
					res.RepoType = validType
				}
				if res.RepoID == "" {
					res.RepoID = targetRepo
				}
				if res.Subset == "" {
					res.Subset = wantSub
				}
				if res.RevisionCount == 0 && len(res.Revisions) > 0 {
					res.RevisionCount = len(res.Revisions)
				}
				if res.CurrentRevision == "" {
					for _, rev := range res.Revisions {
						if rev.Current {
							res.CurrentRevision = rev.Revision
							break
						}
					}
				}
				resolved = true
			} else if resp.StatusCode >= 500 ||
				resp.StatusCode == http.StatusTooManyRequests ||
				resp.StatusCode == http.StatusUnavailableForLegalReasons ||
				resp.StatusCode == http.StatusForbidden {
				onlineErr = fmt.Errorf("catalog returned HTTP %d", resp.StatusCode)
			} else {
				msg := extractAPIErrorMessage(body)
				if msg != "" {
					return fmt.Errorf("fetch revisions for %s/%s: HTTP %d (%s)", validType, targetRepo, resp.StatusCode, msg)
				}
				return fmt.Errorf("fetch revisions for %s/%s: HTTP %d", validType, targetRepo, resp.StatusCode)
			}
		}
	}

	if !resolved {
		entries, _, lerr := snapshotcache.Load(ctx, snapshotcache.Options{
			APIURL:              apiBase,
			OfflineOnly:         true,
			TrustedWitnessesCSV: *trustedWitnesses,
			AllowUnverified:     *allowUnverified,
		})
		if lerr != nil {
			if onlineErr != nil {
				return fmt.Errorf("fetch revisions for %s failed (%w) and offline catalog snapshot unavailable (%v)", targetRepo, onlineErr, lerr)
			}
			return lerr
		}
		if onlineErr != nil {
			fmt.Fprintf(errOut, "[openface] catalog unreachable (%v); using verified local catalog snapshot\n", onlineErr)
		}
		found, ok := findCatalogEntryInSlice(entries, validType, targetRepo, wantSub)
		if !ok {
			if wantSub != "" {
				return fmt.Errorf("repository %s/%s (subset=%s) not found in offline catalog snapshot", validType, targetRepo, wantSub)
			}
			return fmt.Errorf("repository %s/%s not found in offline catalog snapshot", validType, targetRepo)
		}
		trustedKeys, enforceWitness, werr := resolveEntryWitnessPolicy(apiBase, *trustedWitnesses, *allowUnverified)
		if werr != nil {
			return werr
		}
		res = buildRevisionsResponseFromEntry(found, trustedKeys, enforceWitness)
		res.OfflineCache = true
	}

	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	renderRevisionsOutput(out, res)
	return nil
}

func extractAPIErrorMessage(body []byte) string {
	var payload struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &payload) == nil && strings.TrimSpace(payload.Error) != "" {
		return strings.TrimSpace(sanitizeTerminalText(payload.Error))
	}
	return ""
}

func normalizeRevisionRepoType(rt string) string {
	t := strings.ToLower(strings.TrimSpace(rt))
	if t == "" {
		return "model"
	}
	return t
}

func resolveEntryWitnessPolicy(catalogAPI, trustedCSV string, allowUnverified bool) (map[string]bool, bool, error) {
	var trustedKeys map[string]bool
	var enforce bool
	if strings.TrimSpace(trustedCSV) != "" {
		var err error
		trustedKeys, err = manifest.ParseTrustedWitnessKeysStrict(trustedCSV)
		if err != nil {
			return nil, false, fmt.Errorf("invalid --trusted-witnesses: %w", err)
		}
		enforce = true
	} else {
		trustedKeys, enforce = manifest.ResolveTrustedWitnessKeys(catalogAPI, "")
	}
	if allowUnverified {
		enforce = false
	}
	return trustedKeys, enforce, nil
}

// filterVerifiedEntryRevisions defensively filters e.Revisions to immutable historical snapshots
// whose signed manifest matches e.Manifest's exact normalized (RepoType, RepoID, Subset), carries
// a non-empty deduplicated InfoHashV2 distinct from e.Manifest.InfoHashV2, and passes witness
// verification (or signature integrity checks when enforceWitness is false).
func filterVerifiedEntryRevisions(e *catalog.Entry, trustedKeys map[string]bool, enforceWitness bool) []catalog.ArchivedRevision {
	if e == nil || len(e.Revisions) == 0 {
		return nil
	}
	parentType := normalizeRevisionRepoType(e.Manifest.RepoType)
	parentRepoID := strings.Trim(strings.TrimSpace(e.Manifest.RepoID), "/")
	if parentRepoID == "" {
		return nil
	}
	parentSubset := strings.TrimSpace(e.Manifest.Subset)
	activeIH2 := strings.ToLower(strings.TrimSpace(e.Manifest.InfoHashV2))

	var parsedTrusted map[[32]byte]string
	if enforceWitness {
		parsedTrusted = manifest.PreparseTrustedKeys(trustedKeys)
	}

	seenIH2 := make(map[string]bool, len(e.Revisions))
	out := make([]catalog.ArchivedRevision, 0, len(e.Revisions))
	for i := range e.Revisions {
		ar := e.Revisions[i]
		if normalizeRevisionRepoType(ar.Manifest.RepoType) != parentType {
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
			if !ar.HasTorrentBlob {
				continue
			}
			// Verify trusted witness directly without rejecting on HasInvalidAttestation so an
			// appended bogus attestation cannot shadow a valid trusted witness signature.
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
		cp.Manifest = cloneManifestLocal(ar.Manifest)
		cp.Diff = cloneRevisionDiffLocal(ar.Diff)
		cp.VerifiedWitness = cp.Manifest.VerifiedWitnessCount()
		out = append(out, cp)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func buildRevisionsResponseFromEntry(e *catalog.Entry, trustedKeys map[string]bool, enforceWitness bool) revisionsResponse {
	if e == nil {
		return revisionsResponse{}
	}
	verifiedRevs := filterVerifiedEntryRevisions(e, trustedKeys, enforceWitness)
	revs := make([]catalog.RevisionSummary, 0, 1+len(verifiedRevs))

	curVW := e.Manifest.VerifiedWitnessCount()
	if curVW == 0 && len(e.Manifest.Attestations) == 0 {
		curVW = e.VerifiedWitness
	}
	curFiles := len(e.Manifest.Files)
	if curFiles == 0 && e.FileCount > 0 {
		curFiles = e.FileCount
	}
	cur := catalog.RevisionSummary{
		Revision:        e.Manifest.Revision,
		InfoHashV1:      e.Manifest.InfoHashV1,
		InfoHashV2:      e.Manifest.InfoHashV2,
		MagnetURI:       e.Manifest.MagnetURI,
		TotalSizeBytes:  e.Manifest.TotalSizeBytes,
		FileCount:       curFiles,
		CreatedAt:       e.Manifest.CreatedAt,
		ArchivedAt:      e.Manifest.CreatedAt,
		VerifiedWitness: curVW,
		SeederCount:     e.SeederCount,
		SecurityStatus:  manifest.EffectiveSecurity(e.Manifest).Status,
		Current:         true,
	}
	revs = append(revs, cur)

	for i := len(verifiedRevs) - 1; i >= 0; i-- {
		ar := verifiedRevs[i]
		archivedAt := ar.ArchivedAt
		if archivedAt.IsZero() {
			archivedAt = ar.Manifest.CreatedAt
		}
		revs = append(revs, catalog.RevisionSummary{
			Revision:        ar.Manifest.Revision,
			InfoHashV1:      ar.Manifest.InfoHashV1,
			InfoHashV2:      ar.Manifest.InfoHashV2,
			MagnetURI:       ar.Manifest.MagnetURI,
			TotalSizeBytes:  ar.Manifest.TotalSizeBytes,
			FileCount:       len(ar.Manifest.Files),
			CreatedAt:       ar.Manifest.CreatedAt,
			ArchivedAt:      archivedAt,
			SupersededAt:    ar.SupersededAt,
			VerifiedWitness: ar.VerifiedWitness,
			SeederCount:     ar.SeederCount,
			SecurityStatus:  manifest.EffectiveSecurity(ar.Manifest).Status,
			DriftClass:      ar.DriftClass,
			Diff:            cloneRevisionDiffLocal(ar.Diff),
			Current:         false,
		})
	}

	return revisionsResponse{
		RepoType:        e.Manifest.RepoType,
		RepoID:          e.Manifest.RepoID,
		Subset:          e.Manifest.Subset,
		CurrentRevision: e.Manifest.Revision,
		RevisionCount:   len(revs),
		Revisions:       revs,
		Drift:           cloneDriftSummaryLocal(e.Drift),
	}
}

// sanitizeTerminalText strips ANSI/VT escape sequences (CSI, OSC, DCS/SOS/PM/APC, C1)
// and all ASCII (< 0x20, 0x7f) and Unicode C1 (0x80..0x9f) control characters so untrusted
// API-derived metadata cannot inject terminal control sequences or forge CLI output lines.
func sanitizeTerminalText(s string) string {
	if s == "" {
		return ""
	}
	runes := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(runes); {
		r := runes[i]
		if r == 0x1b {
			if i+1 < len(runes) {
				next := runes[i+1]
				switch next {
				case '[': // CSI: ESC [ ... final(0x40..0x7e)
					i += 2
					for i < len(runes) {
						c := runes[i]
						i++
						if c >= 0x40 && c <= 0x7e {
							break
						}
					}
					continue
				case ']', 'P', 'X', '^', '_': // OSC / DCS / SOS / PM / APC: terminated by BEL, ESC \, or C1 ST
					i += 2
					for i < len(runes) {
						c := runes[i]
						if c == 0x07 || c == 0x9c {
							i++
							break
						}
						if c == 0x1b && i+1 < len(runes) && runes[i+1] == '\\' {
							i += 2
							break
						}
						i++
					}
					continue
				default:
					if next >= 0x20 && next <= 0x7e {
						i += 2
						continue
					}
				}
			}
			i++
			continue
		}
		if r == 0x9b { // C1 CSI
			i++
			for i < len(runes) {
				c := runes[i]
				i++
				if c >= 0x40 && c <= 0x7e {
					break
				}
			}
			continue
		}
		if r == 0x9d || r == 0x90 || r == 0x98 || r == 0x9e || r == 0x9f { // C1 OSC / DCS / SOS / PM / APC
			i++
			for i < len(runes) {
				c := runes[i]
				if c == 0x07 || c == 0x9c {
					i++
					break
				}
				if c == 0x1b && i+1 < len(runes) && runes[i+1] == '\\' {
					i += 2
					break
				}
				i++
			}
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			i++
			continue
		}
		b.WriteRune(r)
		i++
	}
	return b.String()
}

func sanitizeTerminalSlice(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if clean := strings.TrimSpace(sanitizeTerminalText(item)); clean != "" {
			out = append(out, clean)
		}
	}
	return out
}

func renderRevisionsOutput(out io.Writer, res revisionsResponse) {
	safeRepoID := strings.TrimSpace(sanitizeTerminalText(res.RepoID))
	safeRepoType := strings.TrimSpace(sanitizeTerminalText(res.RepoType))
	safeSubset := strings.TrimSpace(sanitizeTerminalText(res.Subset))

	header := fmt.Sprintf("Revisions for %s (%s", safeRepoID, safeRepoType)
	if safeSubset != "" {
		header += ", subset=" + safeSubset
	}
	header += fmt.Sprintf(") — %d archived revision(s)", len(res.Revisions))
	if res.OfflineCache {
		header += " [offline cache]"
	}
	fmt.Fprintln(out, header)

	if res.Drift != nil {
		d := res.Drift
		safeClass := strings.TrimSpace(sanitizeTerminalText(d.Class))
		bannerPrefix := "Upstream Drift"
		if safeClass == catalog.DriftDestructiveOrUnsafe {
			bannerPrefix = "PROTECTED — Upstream Drift"
		}
		upShort := shortRevSHA(sanitizeTerminalText(d.UpstreamCommitSHA))
		line := fmt.Sprintf("\n%s [%s]", bannerPrefix, safeClass)
		if upShort != "" {
			line += " upstream " + upShort
		}
		if commitDate := strings.TrimSpace(sanitizeTerminalText(d.CommitDate)); commitDate != "" {
			line += " (" + commitDate + ")"
		}
		if commitTitle := strings.TrimSpace(sanitizeTerminalText(d.CommitTitle)); commitTitle != "" {
			line += fmt.Sprintf(" — %q", commitTitle)
		}
		fmt.Fprintln(out, line)
		if summary := strings.TrimSpace(sanitizeTerminalText(d.Summary)); summary != "" {
			fmt.Fprintf(out, "  Summary : %s\n", summary)
		}
		if safeUnsafe := sanitizeTerminalSlice(d.NewUnsafeFiles); len(safeUnsafe) > 0 {
			fmt.Fprintf(out, "  Unsafe  : %s\n", strings.Join(safeUnsafe, ", "))
		}
		if safeChanged := sanitizeTerminalSlice(d.SampleChanged); len(safeChanged) > 0 {
			fmt.Fprintf(out, "  Changed : %s\n", strings.Join(safeChanged, ", "))
		}
	}

	if len(res.Revisions) == 0 {
		fmt.Fprintln(out, "\nNo archived revisions found.")
		return
	}

	fmt.Fprintln(out, "")
	for i, rev := range res.Revisions {
		tag := "[ARCHIVED]"
		if rev.Current {
			tag = "[CURRENT]"
		} else if i == len(res.Revisions)-1 {
			tag = "[GENESIS]"
		}

		sha := shortRevSHA(sanitizeTerminalText(rev.Revision))
		if sha == "" {
			sha = shortRevSHA(sanitizeTerminalText(rev.InfoHashV2))
		}
		if sha == "" {
			sha = "-"
		}

		dateStr := "-"
		ts := rev.ArchivedAt
		if ts.IsZero() {
			ts = rev.CreatedAt
		}
		if !ts.IsZero() {
			dateStr = ts.UTC().Format("2006-01-02")
		}

		witnessWord := "witnesses"
		if rev.VerifiedWitness == 1 {
			witnessWord = "witness"
		}
		seederWord := "seeders"
		if rev.SeederCount == 1 {
			seederWord = "seeder"
		}
		fmt.Fprintf(out, "  %-10s  %-12s  %-10s  %9s  %3d %-7s  %d %s\n",
			tag, sha, dateStr, formatSeedBytes(rev.TotalSizeBytes), rev.SeederCount, seederWord, rev.VerifiedWitness, witnessWord)
		if rev.Diff != nil {
			if diffSum := strings.TrimSpace(sanitizeTerminalText(rev.Diff.Summary)); diffSum != "" {
				fmt.Fprintf(out, "              diff: %s\n", diffSum)
			} else if dc := strings.TrimSpace(sanitizeTerminalText(rev.DriftClass)); dc != "" {
				fmt.Fprintf(out, "              change: %s\n", dc)
			}
		} else if dc := strings.TrimSpace(sanitizeTerminalText(rev.DriftClass)); dc != "" {
			fmt.Fprintf(out, "              change: %s\n", dc)
		}
	}

	hintRev := ""
	for _, rev := range res.Revisions {
		if !rev.Current {
			if cleanRev := shortRevSHA(sanitizeTerminalText(rev.Revision)); cleanRev != "" {
				hintRev = cleanRev
				break
			}
		}
	}
	if hintRev == "" && len(res.Revisions) > 0 {
		hintRev = shortRevSHA(sanitizeTerminalText(res.Revisions[0].Revision))
		if hintRev == "" {
			hintRev = shortRevSHA(sanitizeTerminalText(res.Revisions[0].InfoHashV2))
		}
	}
	if hintRev != "" {
		cmd := "openface pull " + safeRepoID
		if strings.EqualFold(safeRepoType, "dataset") {
			cmd += " --type dataset"
		}
		if safeSubset != "" {
			cmd += " --subset " + safeSubset
		}
		cmd += " --rev " + hintRev
		fmt.Fprintf(out, "\nPull a specific revision:\n  %s\n", cmd)
	}
}

// validateRevisionRef validates an explicit --rev / --revision argument.
// Empty string or "main" returns ("", nil) to indicate the default latest revision.
func validateRevisionRef(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return "", fmt.Errorf("invalid --revision %q (must not contain whitespace)", raw)
	}
	if strings.EqualFold(raw, "main") {
		return "", nil
	}
	if len(raw) > 64 {
		return "", fmt.Errorf("invalid --revision %q (max 64 characters)", raw)
	}
	if raw == "." || strings.Contains(raw, "..") || strings.ContainsAny(raw, `/\`) || strings.HasPrefix(raw, "-") {
		return "", fmt.Errorf("invalid --revision %q (use letters, digits, '.', '_', '-'; no '..', '/', '\\', or leading '-')", raw)
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if !ok {
			return "", fmt.Errorf("invalid --revision %q (contains disallowed character %q)", raw, c)
		}
	}
	return raw, nil
}

func escapeRepoIDPath(repoID string) string {
	trimmed := strings.Trim(strings.TrimSpace(repoID), "/")
	if trimmed == "" {
		return ""
	}
	parts := strings.Split(trimmed, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

func shortRevSHA(sha string) string {
	s := strings.TrimSpace(sha)
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func isHexStringLower(s string) bool {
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

func isHex64(s string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(s))
	return len(trimmed) == 64 && isHexStringLower(trimmed)
}

func manifestMatchesRevision(m *manifest.Manifest, want string) bool {
	if m == nil {
		return false
	}
	w := strings.ToLower(strings.TrimSpace(want))
	if w == "" {
		return true
	}
	rev := strings.ToLower(strings.TrimSpace(m.Revision))
	ih := strings.ToLower(strings.TrimSpace(m.InfoHashV2))
	if (rev != "" && rev == w) || (ih != "" && ih == w) {
		return true
	}
	if len(w) >= 7 && isHexStringLower(w) {
		return (rev != "" && strings.HasPrefix(rev, w)) || (ih != "" && strings.HasPrefix(ih, w))
	}
	return false
}

// resolveVerifiedEntryRevision filters parent.Revisions via filterVerifiedEntryRevisions BEFORE
// resolving want, ensuring forged, unverified, or cross-repo revisions can never be selected,
// shadow a valid historical revision, or cause false ErrRevisionAmbiguous collisions.
func resolveVerifiedEntryRevision(parent *catalog.Entry, want string, trustedKeys map[string]bool, enforceWitness bool) (*catalog.Entry, error) {
	if parent == nil {
		return nil, catalog.ErrRevisionNotFound
	}
	filtered := *parent
	filtered.Revisions = filterVerifiedEntryRevisions(parent, trustedKeys, enforceWitness)
	if len(filtered.Revisions) > 0 {
		filtered.RevisionCount = 1 + len(filtered.Revisions)
	} else {
		filtered.RevisionCount = 0
	}
	return resolveEntryRevision(&filtered, want)
}

// resolveEntryRevision resolves want against parent's active revision and archived Revisions
// using exact match (commit SHA or infohash_v2) or unique >=7-char hex prefix match.
func resolveEntryRevision(parent *catalog.Entry, want string) (*catalog.Entry, error) {
	if parent == nil {
		return nil, catalog.ErrRevisionNotFound
	}
	w := strings.ToLower(strings.TrimSpace(want))
	if w == "" {
		cp := *parent
		return &cp, nil
	}

	// Pass 1: exact match on infohash_v2 or revision.
	if strings.EqualFold(strings.TrimSpace(parent.Manifest.InfoHashV2), w) ||
		strings.EqualFold(strings.TrimSpace(parent.Manifest.Revision), w) {
		cp := *parent
		return &cp, nil
	}
	for i := len(parent.Revisions) - 1; i >= 0; i-- {
		rm := &parent.Revisions[i].Manifest
		if strings.EqualFold(strings.TrimSpace(rm.InfoHashV2), w) ||
			strings.EqualFold(strings.TrimSpace(rm.Revision), w) {
			return synthesizeHistoricalEntry(parent, &parent.Revisions[i]), nil
		}
	}

	// Pass 2: unique >=7-char hex prefix match.
	if len(w) < 7 || !isHexStringLower(w) {
		return nil, catalog.ErrRevisionNotFound
	}
	matchesActive := false
	matchedArchIdx := -1
	matchCount := 0
	matchesPrefix := func(m *manifest.Manifest) bool {
		rev := strings.ToLower(strings.TrimSpace(m.Revision))
		ih := strings.ToLower(strings.TrimSpace(m.InfoHashV2))
		return (rev != "" && strings.HasPrefix(rev, w)) || (ih != "" && strings.HasPrefix(ih, w))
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
		return nil, catalog.ErrRevisionNotFound
	}
	if matchCount > 1 {
		return nil, catalog.ErrRevisionAmbiguous
	}
	if matchesActive {
		cp := *parent
		return &cp, nil
	}
	return synthesizeHistoricalEntry(parent, &parent.Revisions[matchedArchIdx]), nil
}

func synthesizeHistoricalEntry(parent *catalog.Entry, ar *catalog.ArchivedRevision) *catalog.Entry {
	m := cloneManifestLocal(ar.Manifest)
	eff := manifest.EffectiveSecurity(m)
	updatedAt := ar.ArchivedAt
	if updatedAt.IsZero() {
		updatedAt = m.CreatedAt
	}
	if updatedAt.IsZero() {
		updatedAt = parent.UpdatedAt
	}
	vw := m.VerifiedWitnessCount()
	cp := &catalog.Entry{
		Manifest:            m,
		SeederCount:         ar.SeederCount,
		Health:              catalog.ClassifyHealth(ar.SeederCount),
		VerifiedWitness:     vw,
		VerifiedOrg:         parent.VerifiedOrg || catalog.IsOfficialOrg(m.RepoID),
		HasPickleFiles:      eff.HasPickleFiles,
		HasPythonCode:       eff.HasPythonCode,
		FileCount:           len(m.Files),
		MinQuantBytes:       catalog.ComputeMinQuantBytes(m.Files),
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
		Revisions:           cloneArchivedRevisionsLocal(parent.Revisions),
		Drift:               cloneDriftSummaryLocal(parent.Drift),
		UpdatedAt:           updatedAt,
	}
	if len(parent.Revisions) > 0 {
		cp.RevisionCount = 1 + len(parent.Revisions)
	}
	if len(eff.PythonFiles) > 0 {
		cp.PythonFiles = append([]string(nil), eff.PythonFiles...)
	}
	return cp
}

func findCatalogEntryInSlice(entries []catalog.Entry, repoType, repoID, subset string) (*catalog.Entry, bool) {
	wantType := "model"
	if strings.EqualFold(strings.TrimSpace(repoType), "dataset") {
		wantType = "dataset"
	}
	wantID := strings.Trim(strings.TrimSpace(repoID), "/")
	wantSub := strings.TrimSpace(subset)

	var matched *catalog.Entry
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
		if matched == nil && strings.EqualFold(strings.TrimSpace(e.Manifest.Subset), wantSub) {
			cp := *e
			matched = &cp
		}
		if wantSub == "" && fallback == nil {
			cp := *e
			fallback = &cp
		}
	}
	chosen := matched
	if chosen == nil {
		chosen = fallback
	}
	if chosen == nil {
		return nil, false
	}
	if len(chosen.Subsets) == 0 && len(subsets) > 1 {
		sort.Slice(subsets, func(i, j int) bool {
			return strings.ToLower(subsets[i].Subset) < strings.ToLower(subsets[j].Subset)
		})
		chosen.Subsets = subsets
		if chosen.SubsetCount == 0 {
			chosen.SubsetCount = len(subsets)
		}
	}
	return chosen, true
}

func printPullDriftNotice(entry *catalog.Entry, out io.Writer) {
	if entry == nil || out == nil {
		return
	}
	safeRepoID := strings.TrimSpace(sanitizeTerminalText(entry.Manifest.RepoID))
	archivedShort := shortRevSHA(sanitizeTerminalText(entry.Manifest.Revision))
	if entry.Drift != nil {
		upShort := shortRevSHA(sanitizeTerminalText(entry.Drift.UpstreamCommitSHA))
		if upShort == "" {
			upShort = shortRevSHA(sanitizeTerminalText(entry.UpstreamCommitSHA))
		}
		if upShort == "" {
			upShort = shortRevSHA(sanitizeTerminalText(entry.UpstreamLatestRev))
		}
		switch entry.Drift.Class {
		case catalog.DriftDestructiveOrUnsafe:
			fmt.Fprintf(out, "[PROTECTED] upstream removed weights or added executable code — pulling preserved verified revision %s\n", archivedShort)
			return
		case catalog.DriftWeightsModified:
			if upShort != "" {
				fmt.Fprintf(out, "[NOTICE] upstream modified weights at %s — pulling verified revision %s (run 'openface revisions %s' for details)\n",
					upShort, archivedShort, safeRepoID)
			} else {
				fmt.Fprintf(out, "[NOTICE] upstream modified weights — pulling verified revision %s (run 'openface revisions %s' for details)\n",
					archivedShort, safeRepoID)
			}
			return
		case catalog.DriftDocsOnly:
			return
		}
	}
	if entry.UpstreamAhead {
		aheadSHA := shortRevSHA(sanitizeTerminalText(entry.UpstreamCommitSHA))
		if aheadSHA == "" {
			aheadSHA = shortRevSHA(sanitizeTerminalText(entry.UpstreamLatestRev))
		}
		if aheadSHA != "" {
			fmt.Fprintf(out, "[openface] notice: upstream %s has newer commit %s (archived revision: %s)\n",
				safeRepoID, aheadSHA, archivedShort)
		} else {
			fmt.Fprintf(out, "[openface] notice: upstream %s has newer commits beyond archived revision %s\n",
				safeRepoID, archivedShort)
		}
	}
}

func cloneManifestLocal(m manifest.Manifest) manifest.Manifest {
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
	if len(m.Attestations) > 0 {
		cp.Attestations = append([]manifest.Attestation(nil), m.Attestations...)
	}
	if len(m.Security.PickleFiles) > 0 {
		cp.Security.PickleFiles = append([]string(nil), m.Security.PickleFiles...)
	}
	if len(m.Security.PythonFiles) > 0 {
		cp.Security.PythonFiles = append([]string(nil), m.Security.PythonFiles...)
	}
	return cp
}

func cloneRevisionDiffLocal(d *catalog.RevisionDiff) *catalog.RevisionDiff {
	if d == nil {
		return nil
	}
	cp := *d
	if len(d.SampleChanged) > 0 {
		cp.SampleChanged = append([]string(nil), d.SampleChanged...)
	}
	return &cp
}

func cloneDriftSummaryLocal(d *catalog.DriftSummary) *catalog.DriftSummary {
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

func cloneArchivedRevisionsLocal(revs []catalog.ArchivedRevision) []catalog.ArchivedRevision {
	if len(revs) == 0 {
		return nil
	}
	out := make([]catalog.ArchivedRevision, len(revs))
	for i := range revs {
		out[i] = revs[i]
		out[i].Manifest = cloneManifestLocal(revs[i].Manifest)
		out[i].Diff = cloneRevisionDiffLocal(revs[i].Diff)
	}
	return out
}

func isRevisionNotFoundOrAmbiguousErr(err error) bool {
	return errors.Is(err, catalog.ErrRevisionNotFound) || errors.Is(err, catalog.ErrRevisionAmbiguous)
}
