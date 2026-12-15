package syndicate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/openface-ai/openface/pkg/catalog"
)

const (
	// DefaultBlueskyPDSURL is the default AT Protocol PDS endpoint.
	DefaultBlueskyPDSURL = "https://bsky.social"

	// MaxBlueskyPostGraphemes is AT Protocol's app.bsky.feed.post grapheme limit.
	MaxBlueskyPostGraphemes = 300

	// DefaultBlueskyTimeout bounds XRPC HTTP calls.
	DefaultBlueskyTimeout = 8 * time.Second

	// DefaultBlueskyMaxResponseBytes caps XRPC response reads (64 KiB).
	DefaultBlueskyMaxResponseBytes int64 = 64 * 1024

	// DefaultBlueskyMaxPostsPerRun caps posts created in a single syndication sweep.
	DefaultBlueskyMaxPostsPerRun = 20
)

// BlueskyConfig configures opt-in AT Protocol / Bluesky syndication.
type BlueskyConfig struct {
	PDSURL             string        // Default "https://bsky.social"
	Identifier         string        // Handle or DID (e.g. "openface.co")
	AppPassword        string        // Bluesky App Password (never logged)
	BaseURL            string        // Canonical OpenFace URL (default "https://openface.co")
	DisableOutbound    bool          // MUST be true on .onion mirrors to prevent clearnet leaks
	OnionDisabled      bool          // Alias for DisableOutbound
	AllowInsecureLocal bool          // Opt-in ONLY for unit tests
	Timeout            time.Duration // Default 8s
	MaxPostsPerRun     int           // Default 20
	HTTPClient         *http.Client  // Optional test override (still URL-validated & redirect-guarded)
}

// BlueskyPublishResult records the outcome of publishing one archive announcement to Bluesky.
type BlueskyPublishResult struct {
	RepoID     string `json:"repo_id"`
	Revision   string `json:"revision"`
	InfoHashV2 string `json:"infohash_v2"`
	URI        string `json:"uri,omitempty"`
	CID        string `json:"cid,omitempty"`
	Skipped    bool   `json:"skipped,omitempty"`
}

// BuildDIDDocument renders a valid W3C `did:web:<domain>` JSON document for
// `/.well-known/did.json`, optionally binding an AT Protocol handle, PDS service
// endpoint, and Multikey verification method.
func BuildDIDDocument(domain, handle, pdsURL, verificationMultibase string) ([]byte, error) {
	dom := strings.ToLower(strings.TrimRight(strings.TrimSpace(domain), "."))
	if !isSafeDomainName(dom) {
		return nil, fmt.Errorf("syndicate: invalid did:web domain %q", domain)
	}
	h := strings.ToLower(strings.TrimRight(strings.TrimSpace(handle), "."))
	if h == "" {
		h = dom
	}
	if !isSafeDomainName(h) {
		return nil, fmt.Errorf("syndicate: invalid ATProto handle %q", handle)
	}

	didID := "did:web:" + dom
	contexts := []string{"https://www.w3.org/ns/did/v1"}

	doc := map[string]any{
		"id":          didID,
		"alsoKnownAs": []string{"at://" + h},
	}

	vm := strings.TrimSpace(verificationMultibase)
	if vm != "" {
		if !isValidBase58Multibase(vm) {
			return nil, fmt.Errorf("syndicate: invalid verificationMultibase %q (expected base58btc 'z...' multikey)", verificationMultibase)
		}
		contexts = append(contexts, "https://w3id.org/security/multikey/v1")
		doc["verificationMethod"] = []map[string]string{
			{
				"id":                 didID + "#atproto",
				"type":               "Multikey",
				"controller":         didID,
				"publicKeyMultibase": vm,
			},
		}
	}

	pds := strings.TrimRight(strings.TrimSpace(pdsURL), "/")
	if pds != "" {
		parsedPDS, err := validateOutboundHTTPSURL(pds, false)
		if err != nil {
			return nil, fmt.Errorf("syndicate: invalid ATProto pdsURL: %w", err)
		}
		if parsedPDS.RawQuery != "" || parsedPDS.Fragment != "" {
			return nil, fmt.Errorf("%w: ATProto pdsURL must not contain query or fragment", ErrOutboundURLBlocked)
		}
		doc["service"] = []map[string]string{
			{
				"id":              "#atproto_pds",
				"type":            "AtprotoPersonalDataServer",
				"serviceEndpoint": strings.TrimRight(parsedPDS.String(), "/"),
			},
		}
	}

	doc["@context"] = contexts
	raw, err := marshalJSONNoEscape(doc)
	if err != nil {
		return nil, fmt.Errorf("syndicate: marshal did:web document: %w", err)
	}
	return raw, nil
}

func isValidBase58Multibase(s string) bool {
	if len(s) < 16 || len(s) > 128 || s[0] != 'z' {
		return false
	}
	return isBase58BTC(s[1:])
}

func isBase58BTC(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		valid := (c >= '1' && c <= '9') ||
			(c >= 'A' && c <= 'H') || (c >= 'J' && c <= 'N') || (c >= 'P' && c <= 'Z') ||
			(c >= 'a' && c <= 'k') || (c >= 'm' && c <= 'z')
		if !valid {
			return false
		}
	}
	return true
}

// FormatBlueskyPost formats a clean <= 300 grapheme Bluesky post for a Tier-0 or
// RESCUED verified archive, preserving the canonical /models/... or /datasets/... URL.
func FormatBlueskyPost(entry catalog.Entry, baseURL string) string {
	m := entry.Manifest
	repoID := strings.Trim(strings.TrimSpace(m.RepoID), "/")
	subset := strings.TrimSpace(m.Subset)
	isRescued := catalog.IsRescuedUpstream(entry.UpstreamStatus)

	title := repoID
	if subset != "" {
		title = fmt.Sprintf("%s [%s]", repoID, subset)
	}

	prefix := "Verified AI archive:"
	tags := "#OpenFace #OpenSourceAI"
	if isRescued {
		prefix = "RESCUED AI archive:"
		tags = "#OpenFace #OpenSourceAI #RescuedAI"
	}

	sizeStr := formatHumanBytes(m.TotalSizeBytes)
	ih2 := strings.ToLower(strings.TrimSpace(m.InfoHashV2))
	shortHash := ih2
	if len(shortHash) > 12 {
		shortHash = shortHash[:12]
	}

	link := canonicalEntryURL(baseURL, entry)
	meta := sizeStr
	if shortHash != "" {
		meta += " | btmh:" + shortHash
	}

	// Construct full post; if > 300 graphemes, progressively shorten summary / title while preserving canonical URL.
	full := fmt.Sprintf("%s %s (%s)\n%s\n%s", prefix, title, meta, link, tags)
	if countGraphemes(full) <= MaxBlueskyPostGraphemes {
		return full
	}

	// Try dropping extra hashtag first.
	shortTags := "#OpenFace #OpenSourceAI"
	full = fmt.Sprintf("%s %s (%s)\n%s\n%s", prefix, title, meta, link, shortTags)
	if countGraphemes(full) <= MaxBlueskyPostGraphemes {
		return full
	}

	// Truncate title to fit cleanly with URL + tags.
	fixed := fmt.Sprintf("%s  (%s)\n%s\n%s", prefix, sizeStr, link, shortTags)
	budget := MaxBlueskyPostGraphemes - countGraphemes(fixed)
	if budget >= 8 {
		truncTitle := truncateGraphemes(title, budget)
		cand := fmt.Sprintf("%s %s (%s)\n%s\n%s", prefix, truncTitle, sizeStr, link, shortTags)
		if countGraphemes(cand) <= MaxBlueskyPostGraphemes {
			return cand
		}
	}

	// Final fallback: prefix + link (always <= 300 graphemes).
	minimal := prefix + " " + link
	if countGraphemes(minimal) <= MaxBlueskyPostGraphemes {
		return minimal
	}
	return truncateGraphemes(link, MaxBlueskyPostGraphemes)
}

// countGraphemes counts user-perceived Unicode grapheme clusters (combining marks and ZWJ
// sequences attach to their base rune) so posts always satisfy ATProto's <= 300 grapheme limit.
func countGraphemes(s string) int {
	count := 0
	prevZWJ := false
	for i, r := range s {
		if i == 0 {
			count = 1
			prevZWJ = (r == '\u200d')
			continue
		}
		if r == '\u200d' {
			prevZWJ = true
			continue
		}
		if prevZWJ {
			prevZWJ = false
			continue
		}
		if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || (r >= 0xfe00 && r <= 0xfe0f) {
			continue
		}
		count++
	}
	return count
}

func truncateGraphemes(s string, maxGraphemes int) string {
	if maxGraphemes <= 0 {
		return ""
	}
	if countGraphemes(s) <= maxGraphemes {
		return s
	}
	limit := maxGraphemes - 1
	if limit <= 0 {
		return "…"
	}
	var out strings.Builder
	count := 0
	prevZWJ := false
	for _, r := range s {
		if !utf8.ValidRune(r) {
			continue
		}
		isExt := false
		if count > 0 {
			if r == '\u200d' {
				isExt = true
				prevZWJ = true
			} else if prevZWJ {
				isExt = true
				prevZWJ = false
			} else if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || (r >= 0xfe00 && r <= 0xfe0f) {
				isExt = true
			}
		}
		if !isExt {
			if count >= limit {
				break
			}
			count++
		}
		out.WriteRune(r)
	}
	out.WriteRune('…')
	return out.String()
}

type bskyFacet struct {
	Index    bskyByteSlice `json:"index"`
	Features []any         `json:"features"`
}

type bskyByteSlice struct {
	ByteStart int `json:"byteStart"`
	ByteEnd   int `json:"byteEnd"`
}

func buildBlueskyFacets(text string) []bskyFacet {
	var facets []bskyFacet
	for _, prefix := range []string{"https://", "http://"} {
		searchFrom := 0
		for {
			idx := strings.Index(text[searchFrom:], prefix)
			if idx < 0 {
				break
			}
			start := searchFrom + idx
			end := start
			for end < len(text) && text[end] != ' ' && text[end] != '\n' && text[end] != '\r' && text[end] != '\t' {
				end++
			}
			uri := text[start:end]
			facets = append(facets, bskyFacet{
				Index: bskyByteSlice{ByteStart: start, ByteEnd: end},
				Features: []any{
					map[string]string{
						"$type": "app.bsky.richtext.facet#link",
						"uri":   uri,
					},
				},
			})
			searchFrom = end
		}
	}
	for _, tag := range []string{"#OpenFace", "#OpenSourceAI", "#RescuedAI"} {
		if idx := strings.Index(text, tag); idx >= 0 {
			facets = append(facets, bskyFacet{
				Index: bskyByteSlice{ByteStart: idx, ByteEnd: idx + len(tag)},
				Features: []any{
					map[string]string{
						"$type": "app.bsky.richtext.facet#tag",
						"tag":   strings.TrimPrefix(tag, "#"),
					},
				},
			})
		}
	}
	return facets
}

// PublishBlueskyEntries publishes opt-in AT Protocol posts (`com.atproto.server.createSession`
// + `com.atproto.repo.createRecord`) for verified Tier-0 and RESCUED catalog entries over
// fastfetch.SafeDialContext(false) (HTTPS-only unless AllowInsecureLocal is set for tests).
// Strictly disabled when DisableOutbound/OnionDisabled is set or BaseURL is a .onion host,
// and deduplicated via BroadcastDeduper so restarts never double-post.
func PublishBlueskyEntries(ctx context.Context, cfg BlueskyConfig, entries []catalog.Entry, deduper *BroadcastDeduper) ([]BlueskyPublishResult, error) {
	if cfg.DisableOutbound || cfg.OnionDisabled || isOnionBaseURL(cfg.BaseURL) {
		return nil, ErrOutboundDisabled
	}

	pdsURL := strings.TrimRight(strings.TrimSpace(cfg.PDSURL), "/")
	if pdsURL == "" {
		pdsURL = DefaultBlueskyPDSURL
	}
	parsedPDS, err := validateOutboundHTTPSURL(pdsURL, cfg.AllowInsecureLocal)
	if err != nil {
		return nil, err
	}
	if parsedPDS.RawQuery != "" || parsedPDS.Fragment != "" {
		return nil, fmt.Errorf("%w: ATProto PDSURL must not contain query or fragment", ErrOutboundURLBlocked)
	}
	pdsURL = strings.TrimRight(parsedPDS.String(), "/")

	identifier := strings.TrimSpace(cfg.Identifier)
	if identifier == "" || cfg.AppPassword == "" {
		return nil, errors.New("syndicate: Bluesky Identifier and AppPassword are required")
	}

	eligible := selectTier0OrRescuedVerifiedEntries(entries)
	if len(eligible) == 0 {
		return nil, nil
	}

	maxPosts := cfg.MaxPostsPerRun
	if maxPosts <= 0 {
		maxPosts = DefaultBlueskyMaxPostsPerRun
	}

	dedupTarget := "atproto:" + strings.ToLower(parsedPDS.Host) + ":" + strings.ToLower(identifier)
	pending := make([]catalog.Entry, 0, len(eligible))
	results := make([]BlueskyPublishResult, 0, len(eligible))
	for _, e := range eligible {
		ih2 := strings.ToLower(strings.TrimSpace(e.Manifest.InfoHashV2))
		if deduper != nil && deduper.Has(e.Manifest.RepoID, e.Manifest.Revision, ih2, dedupTarget) {
			results = append(results, BlueskyPublishResult{
				RepoID:     e.Manifest.RepoID,
				Revision:   e.Manifest.Revision,
				InfoHashV2: ih2,
				Skipped:    true,
			})
			continue
		}
		if len(pending) < maxPosts {
			pending = append(pending, e)
		}
	}
	if len(pending) == 0 {
		return results, nil
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultBlueskyTimeout
	}
	client, cleanup := newSafeOutboundPOSTClient(timeout, cfg.AllowInsecureLocal, cfg.HTTPClient)
	defer cleanup()

	// Step 1: com.atproto.server.createSession
	did, accessJWT, err := bskyCreateSession(ctx, client, pdsURL, identifier, cfg.AppPassword, timeout)
	if err != nil {
		return results, err
	}

	// Step 2: com.atproto.repo.createRecord for each non-duplicate eligible entry
	base := normalizeBaseURL(cfg.BaseURL)
	var errs []error
	for _, e := range pending {
		ih2 := strings.ToLower(strings.TrimSpace(e.Manifest.InfoHashV2))
		text := FormatBlueskyPost(e, base)
		uri, cid, perr := bskyCreatePostRecord(ctx, client, pdsURL, did, accessJWT, text, timeout)
		if perr != nil {
			errs = append(errs, fmt.Errorf("syndicate: post %s to Bluesky: %w", e.Manifest.RepoID, perr))
			continue
		}
		if deduper != nil {
			if merr := deduper.Mark(e.Manifest.RepoID, e.Manifest.Revision, ih2, dedupTarget, uri); merr != nil {
				errs = append(errs, merr)
			}
		}
		results = append(results, BlueskyPublishResult{
			RepoID:     e.Manifest.RepoID,
			Revision:   e.Manifest.Revision,
			InfoHashV2: ih2,
			URI:        uri,
			CID:        cid,
		})
	}
	return results, errors.Join(errs...)
}

func bskyCreateSession(ctx context.Context, client *http.Client, pdsURL, identifier, appPassword string, timeout time.Duration) (string, string, error) {
	payload, err := marshalJSONNoEscape(map[string]string{
		"identifier": identifier,
		"password":   appPassword,
	})
	if err != nil {
		return "", "", err
	}
	opCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(opCtx, http.MethodPost, pdsURL+"/xrpc/com.atproto.server.createSession", bytes.NewReader(payload))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "openface-atproto/0.4 (+https://openface.co)")

	resp, err := client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("syndicate: Bluesky createSession request failed: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, DefaultBlueskyMaxResponseBytes))
	if err != nil {
		return "", "", fmt.Errorf("syndicate: read Bluesky createSession response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("syndicate: Bluesky createSession failed with HTTP %d", resp.StatusCode)
	}
	var out struct {
		DID       string `json:"did"`
		AccessJWT string `json:"accessJwt"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", "", fmt.Errorf("syndicate: decode Bluesky createSession JSON: %w", err)
	}
	if strings.TrimSpace(out.DID) == "" || strings.TrimSpace(out.AccessJWT) == "" {
		return "", "", errors.New("syndicate: Bluesky createSession response missing did or accessJwt")
	}
	return out.DID, out.AccessJWT, nil
}

func bskyCreatePostRecord(ctx context.Context, client *http.Client, pdsURL, did, accessJWT, text string, timeout time.Duration) (string, string, error) {
	record := map[string]any{
		"$type":     "app.bsky.feed.post",
		"text":      text,
		"createdAt": nostrNow().UTC().Format(time.RFC3339),
	}
	if facets := buildBlueskyFacets(text); len(facets) > 0 {
		record["facets"] = facets
	}
	payload, err := marshalJSONNoEscape(map[string]any{
		"repo":       did,
		"collection": "app.bsky.feed.post",
		"record":     record,
	})
	if err != nil {
		return "", "", err
	}
	opCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(opCtx, http.MethodPost, pdsURL+"/xrpc/com.atproto.repo.createRecord", bytes.NewReader(payload))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+accessJWT)
	req.Header.Set("User-Agent", "openface-atproto/0.4 (+https://openface.co)")

	resp, err := client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("syndicate: Bluesky createRecord request failed: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, DefaultBlueskyMaxResponseBytes))
	if err != nil {
		return "", "", fmt.Errorf("syndicate: read Bluesky createRecord response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("syndicate: Bluesky createRecord failed with HTTP %d", resp.StatusCode)
	}
	var out struct {
		URI string `json:"uri"`
		CID string `json:"cid"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", "", fmt.Errorf("syndicate: decode Bluesky createRecord JSON: %w", err)
	}
	if strings.TrimSpace(out.URI) == "" {
		return "", "", errors.New("syndicate: Bluesky createRecord response missing uri")
	}
	return out.URI, out.CID, nil
}
