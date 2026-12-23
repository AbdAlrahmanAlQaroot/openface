package fastfetch

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// MaxHFMirrors caps the number of configured Hugging Face mirror base URLs.
const MaxHFMirrors = 16

// ParseHFMirrors parses and strictly validates a comma-separated list of Hugging Face mirror
// base URLs (e.g. "https://hf-mirror.com,https://mirror.example/hf").
//
// Validation rules:
//   - https:// scheme required (use ParseHFMirrorsAllowInsecure for http:// in local tests)
//   - No userinfo credentials, no query parameters, no fragments, no ASCII control characters
//   - Valid non-empty host (rejecting non-canonical IPv4 literals and metadata/unspecified IPs)
//   - Trailing slashes trimmed, deduplicated (preserving first-seen order), max 16 mirrors
func ParseHFMirrors(csv string) ([]string, error) {
	return parseHFMirrors(csv, false)
}

// ParseHFMirrorsAllowInsecure parses a comma-separated list of Hugging Face mirror base URLs
// with all strict ParseHFMirrors checks except permitting cleartext http:// (intended for
// local test servers such as http://127.0.0.1:<port> or http://[::1]:<port>).
func ParseHFMirrorsAllowInsecure(csv string) ([]string, error) {
	return parseHFMirrors(csv, true)
}

func parseHFMirrors(csv string, allowInsecureHTTP bool) ([]string, error) {
	if hasASCIIControlChars(csv) {
		return nil, fmt.Errorf("fastfetch: HF mirror list contains control characters")
	}
	trimmedCSV := strings.TrimSpace(csv)
	if trimmedCSV == "" {
		return nil, nil
	}

	rawItems := strings.Split(trimmedCSV, ",")
	out := make([]string, 0, len(rawItems))
	seen := make(map[string]struct{}, len(rawItems))

	for _, item := range rawItems {
		raw := strings.TrimSpace(item)
		if raw == "" {
			continue
		}
		norm, key, err := validateSingleHFMirror(raw, allowInsecureHTTP)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[key]; dup {
			continue
		}
		if len(out) >= MaxHFMirrors {
			return nil, fmt.Errorf("fastfetch: too many HF mirrors (max %d)", MaxHFMirrors)
		}
		seen[key] = struct{}{}
		out = append(out, norm)
	}
	return out, nil
}

func validateSingleHFMirror(raw string, allowInsecureHTTP bool) (normalized string, dedupKey string, err error) {
	if hasASCIIControlChars(raw) {
		return "", "", fmt.Errorf("fastfetch: HF mirror URL %q contains control characters", RedactURLForLog(raw))
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" {
		return "", "", fmt.Errorf("fastfetch: invalid HF mirror URL %q", RedactURLForLog(raw))
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "https" && !(allowInsecureHTTP && scheme == "http") {
		return "", "", fmt.Errorf("fastfetch: HF mirror URL %q must use https:// scheme", RedactURLForLog(raw))
	}
	if u.User != nil {
		return "", "", fmt.Errorf("fastfetch: HF mirror URL %q must not contain userinfo credentials", RedactURLForLog(raw))
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", "", fmt.Errorf("fastfetch: HF mirror URL %q must not contain query or fragment", RedactURLForLog(raw))
	}
	if u.Host == "" || strings.HasSuffix(u.Host, ":") {
		return "", "", fmt.Errorf("fastfetch: HF mirror URL %q has empty host or port", RedactURLForLog(raw))
	}
	host := u.Hostname()
	if host == "" || strings.ContainsAny(host, " \t") || strings.Contains(host, "%") {
		return "", "", fmt.Errorf("fastfetch: HF mirror URL %q has invalid host", RedactURLForLog(raw))
	}
	if portStr := u.Port(); portStr != "" {
		p, perr := strconv.Atoi(portStr)
		if perr != nil || p < 1 || p > 65535 {
			return "", "", fmt.Errorf("fastfetch: HF mirror URL %q has invalid port %q", RedactURLForLog(raw), portStr)
		}
	}
	if IsNonCanonicalIPv4Literal(host) {
		return "", "", fmt.Errorf("fastfetch: HF mirror URL %q uses non-canonical IPv4 literal", RedactURLForLog(raw))
	}
	if isAlwaysBlockedMetadataHost(host) {
		return "", "", fmt.Errorf("fastfetch: HF mirror URL %q targets a blocked cloud metadata host", RedactURLForLog(raw))
	}
	if ip := ParseHostIP(host); ip != nil && IsBlockedIP(ip, true) {
		return "", "", fmt.Errorf("fastfetch: HF mirror URL %q targets a blocked reserved/metadata IP", RedactURLForLog(raw))
	}

	normHost := strings.ToLower(u.Host)
	cleanPath := strings.TrimRight(u.EscapedPath(), "/")
	norm := scheme + "://" + normHost + cleanPath
	return norm, norm, nil
}

// ResolveHFMirrors parses flagCSV if non-empty, otherwise falls back to OPENFACE_HF_MIRRORS.
func ResolveHFMirrors(flagCSV string) ([]string, error) {
	if s := strings.TrimSpace(flagCSV); s != "" {
		return ParseHFMirrors(s)
	}
	if env := strings.TrimSpace(os.Getenv("OPENFACE_HF_MIRRORS")); env != "" {
		return ParseHFMirrors(env)
	}
	return nil, nil
}

// IsHFOriginURL reports whether u points to https://huggingface.co, https://www.huggingface.co,
// or https://hf.co (without embedded userinfo).
func IsHFOriginURL(u *url.URL) bool {
	return isHFOriginURL(u)
}

// isHFOriginURL reports whether u points to https://huggingface.co, https://www.huggingface.co,
// or https://hf.co (without embedded userinfo).
func isHFOriginURL(u *url.URL) bool {
	if u == nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return false
	}
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	return host == "huggingface.co" || host == "www.huggingface.co" || host == "hf.co"
}

// RewriteHFOriginURLToMirrors rewrites a Hugging Face origin URL (huggingface.co / hf.co)
// into deduplicated mirror URLs using hfMirrors. Returns nil if orig is not an HF origin URL
// or hfMirrors contains no usable entries.
func RewriteHFOriginURLToMirrors(orig *url.URL, hfMirrors []string) []string {
	if !isHFOriginURL(orig) || len(hfMirrors) == 0 {
		return nil
	}
	out := make([]string, 0, len(hfMirrors))
	seen := make(map[string]struct{}, len(hfMirrors))
	for _, m := range hfMirrors {
		rewritten := rewriteToHFMirror(m, orig)
		if rewritten == "" {
			continue
		}
		if _, dup := seen[rewritten]; dup {
			continue
		}
		seen[rewritten] = struct{}{}
		out = append(out, rewritten)
	}
	return out
}

// ReplaceHFOriginURLsWithMirrors replaces any https://huggingface.co/... or https://hf.co/...
// URLs in urls with their configured hfMirrors equivalents while preserving non-HF URLs (such as
// openface.co/ws/ WebSeeds) and deduplicating results. When hfMirrors is empty, urls is returned
// unchanged. Used by P2P WebSeed scheduling so unreachable/DNS-poisoned huggingface.co origins
// do not stall downloads when the operator explicitly configured --hf-mirrors (Issue #49).
func ReplaceHFOriginURLsWithMirrors(urls []string, hfMirrors []string) []string {
	if len(urls) == 0 {
		return nil
	}
	cleanMirrors := make([]string, 0, len(hfMirrors))
	for _, m := range hfMirrors {
		if trimmed := strings.TrimRight(strings.TrimSpace(m), "/"); trimmed != "" {
			cleanMirrors = append(cleanMirrors, trimmed)
		}
	}
	if len(cleanMirrors) == 0 {
		out := make([]string, len(urls))
		copy(out, urls)
		return out
	}

	out := make([]string, 0, len(urls)+len(cleanMirrors))
	seen := make(map[string]struct{}, len(urls)+len(cleanMirrors))
	addUnique := func(s string) {
		if s == "" {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	for _, raw := range urls {
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && isHFOriginURL(u) {
			for _, m := range cleanMirrors {
				addUnique(rewriteToHFMirror(m, u))
			}
			continue
		}
		addUnique(raw)
	}
	return out
}

func rewriteToHFMirror(mirrorBase string, orig *url.URL) string {
	base := strings.TrimRight(strings.TrimSpace(mirrorBase), "/")
	if base == "" || orig == nil {
		return ""
	}
	ep := orig.EscapedPath()
	if ep == "" {
		ep = "/"
	} else if !strings.HasPrefix(ep, "/") {
		ep = "/" + ep
	}
	rewritten := base + ep
	if orig.RawQuery != "" {
		rewritten += "?" + orig.RawQuery
	}
	return rewritten
}

// ExpandURLsWithHFMirrors appends mirror equivalents (<mirror>/<path>) for any URL pointing to
// https://huggingface.co/... or https://hf.co/... while preserving existing URL order and
// deduplicating results. Mirrors are strictly untrusted byte sources; callers must preserve
// mandatory ExpectedSHA256 / ExpectedSize verification and never send HF_TOKEN to mirrors.
func ExpandURLsWithHFMirrors(urls []string, hfMirrors []string) []string {
	return ExpandURLsWithHFMirrorsOrdered(urls, hfMirrors, false)
}

// ExpandURLsWithHFMirrorsOrdered expands any https://huggingface.co/... or https://hf.co/...
// URLs using hfMirrors. When preferMirrors is false, mirror equivalents are appended after
// original URLs; when preferMirrors is true, mirror equivalents are placed immediately before
// the corresponding Hugging Face origin URL so blocked/blackholed networks try mirrors first.
func ExpandURLsWithHFMirrorsOrdered(urls []string, hfMirrors []string, preferMirrors bool) []string {
	if len(urls) == 0 {
		return nil
	}
	if len(hfMirrors) == 0 {
		out := make([]string, len(urls))
		copy(out, urls)
		return out
	}

	cleanMirrors := make([]string, 0, len(hfMirrors))
	for _, m := range hfMirrors {
		if trimmed := strings.TrimRight(strings.TrimSpace(m), "/"); trimmed != "" {
			cleanMirrors = append(cleanMirrors, trimmed)
		}
	}
	if len(cleanMirrors) == 0 {
		out := make([]string, len(urls))
		copy(out, urls)
		return out
	}

	out := make([]string, 0, len(urls)+len(cleanMirrors))
	seen := make(map[string]struct{}, len(urls)+len(cleanMirrors))
	addUnique := func(s string) {
		if s == "" {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}

	if preferMirrors {
		for _, raw := range urls {
			if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && isHFOriginURL(u) {
				for _, m := range cleanMirrors {
					addUnique(rewriteToHFMirror(m, u))
				}
			}
			addUnique(raw)
		}
		return out
	}

	var appended []string
	for _, raw := range urls {
		addUnique(raw)
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && isHFOriginURL(u) {
			for _, m := range cleanMirrors {
				appended = append(appended, rewriteToHFMirror(m, u))
			}
		}
	}
	for _, mURL := range appended {
		addUnique(mURL)
	}
	return out
}

func partitionURLsByHFMirrors(urls []string, hfMirrors []string) (mirrorURLs, otherURLs []string) {
	if len(urls) == 0 || len(hfMirrors) == 0 {
		return nil, urls
	}
	prefixes := make([]string, 0, len(hfMirrors))
	for _, m := range hfMirrors {
		clean := strings.TrimRight(strings.TrimSpace(m), "/")
		if clean == "" {
			continue
		}
		if u, err := url.Parse(clean); err == nil && u.Scheme != "" && u.Host != "" {
			u.Scheme = strings.ToLower(u.Scheme)
			u.Host = strings.ToLower(u.Host)
			clean = strings.TrimRight(u.String(), "/")
		}
		prefixes = append(prefixes, clean+"/")
	}
	if len(prefixes) == 0 {
		return nil, urls
	}
	for _, raw := range urls {
		cand := strings.TrimSpace(raw)
		if u, err := url.Parse(cand); err == nil && u.Scheme != "" && u.Host != "" {
			u.Scheme = strings.ToLower(u.Scheme)
			u.Host = strings.ToLower(u.Host)
			cand = u.String()
		}
		isMirror := false
		for _, p := range prefixes {
			if strings.HasPrefix(cand, p) {
				isMirror = true
				break
			}
		}
		if isMirror {
			mirrorURLs = append(mirrorURLs, raw)
		} else {
			otherURLs = append(otherURLs, raw)
		}
	}
	return mirrorURLs, otherURLs
}

func escapeURLPathSegments(p string) string {
	trimmed := strings.Trim(filepath.ToSlash(strings.TrimSpace(p)), "/")
	if trimmed == "" {
		return ""
	}
	segs := strings.Split(trimmed, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	return strings.Join(segs, "/")
}

// BuildHFMirrorFileURLs builds pinned-commit direct download URLs for each mirror in hfMirrors:
//
//	<mirror>/[datasets/|spaces/]<escapedRepo>/resolve/<commitSHA>/<escapedRelPath>
//
// Returns nil if hfMirrors, repoID, commitSHA, or relPath is empty.
func BuildHFMirrorFileURLs(hfMirrors []string, repoType, repoID, commitSHA, relPath string) []string {
	if len(hfMirrors) == 0 {
		return nil
	}
	escapedRepo := escapeURLPathSegments(repoID)
	escapedRev := url.PathEscape(strings.TrimSpace(commitSHA))
	escapedPath := escapeURLPathSegments(relPath)
	if escapedRepo == "" || escapedRev == "" || escapedPath == "" {
		return nil
	}

	prefix := "/"
	switch strings.ToLower(strings.TrimSpace(repoType)) {
	case "dataset", "datasets":
		prefix = "/datasets/"
	case "space", "spaces":
		prefix = "/spaces/"
	}
	suffix := prefix + escapedRepo + "/resolve/" + escapedRev + "/" + escapedPath

	out := make([]string, 0, len(hfMirrors))
	seen := make(map[string]struct{}, len(hfMirrors))
	for _, m := range hfMirrors {
		base := strings.TrimRight(strings.TrimSpace(m), "/")
		if base == "" {
			continue
		}
		full := base + suffix
		if _, dup := seen[full]; dup {
			continue
		}
		seen[full] = struct{}{}
		out = append(out, full)
	}
	return out
}
