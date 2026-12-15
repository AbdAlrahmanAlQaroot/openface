package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openface-ai/openface/pkg/catalog"
)

const (
	badgeColorEmerald = "#10b981" // Verified with active seeders
	badgeColorTeal    = "#14b8a6" // Verified with 0 peers (HTTP WebSeed active)
	badgeColorAmber   = "#f59e0b" // RESCUED (upstream deleted/gated)
	badgeColorSlate   = "#64748b" // Unindexed / Not Archived
	badgeColorLabelBG = "#18181b" // Dark theme left panel
	badgeCSP          = "default-src 'none'; style-src 'unsafe-inline'"
)

type badgeService struct {
	store   *catalog.Store
	cfg     apiConfig
	limiter *rateLimiter
}

func newBadgeService(store *catalog.Store, cfg apiConfig) *badgeService {
	return &badgeService{
		store:   store,
		cfg:     cfg,
		limiter: newRateLimiter(240, time.Minute),
	}
}

// handleBadge serves GET/HEAD /api/v1/badge/{type}/{repo}.svg and /api/v1/badge/{type}/{org}/{repo}.svg
// where {type} is model, models, dataset, or datasets.
func (b *badgeService) handleBadge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if b.limiter != nil && !b.limiter.allow(clientIP(r, b.cfg)) {
		writeError(w, http.StatusTooManyRequests, "badge rate limit exceeded; retry shortly")
		return
	}

	repoType, repoID, ok := parseBadgePath(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "expected /api/v1/badge/{model|dataset}/{repo_id}.svg")
		return
	}

	subset := strings.TrimSpace(r.URL.Query().Get("subset"))
	entry, _, found := b.store.GetSubsetWithSubsets(repoType, repoID, subset, subset == "")

	statusText, colorHex := badgeStatusForEntry(entry, found)
	svg := renderBadgeSVG("OpenFace", statusText, colorHex)

	sum := sha256.Sum256(svg)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`

	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	if !found || entry == nil || !entry.HasTorrentBlob {
		w.Header().Set("Cache-Control", "public, max-age=30")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=300")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", badgeCSP)
	w.Header().Set("ETag", etag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(svg)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(svg)
	}
}

func parseBadgePath(r *http.Request) (repoType, repoID string, ok bool) {
	const prefix = "/api/v1/badge/"
	if rawPath := r.URL.RawPath; rawPath != "" {
		rawLower := strings.ToLower(rawPath)
		if strings.Contains(rawLower, "..") ||
			strings.Contains(rawLower, "%2e") ||
			strings.Contains(rawLower, "%2f") ||
			strings.Contains(rawLower, "%5c") ||
			strings.Contains(rawLower, "%00") ||
			strings.ContainsAny(rawPath, "\\\x00") {
			return "", "", false
		}
	}
	p := r.URL.Path
	if strings.Contains(p, "..") || strings.ContainsAny(p, "\\\x00") || !strings.HasPrefix(p, prefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(p, prefix)
	if !strings.HasSuffix(rest, ".svg") {
		return "", "", false
	}
	rest = strings.TrimSuffix(rest, ".svg")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 && len(parts) != 3 {
		return "", "", false
	}
	switch strings.ToLower(parts[0]) {
	case "model", "models":
		repoType = "model"
	case "dataset", "datasets":
		repoType = "dataset"
	default:
		return "", "", false
	}
	for _, seg := range parts[1:] {
		if !isValidCleanRepoSegment(seg) {
			return "", "", false
		}
	}
	return repoType, strings.Join(parts[1:], "/"), true
}

func badgeStatusForEntry(entry *catalog.Entry, found bool) (statusText, colorHex string) {
	if !found || entry == nil || !entry.HasTorrentBlob {
		return "Not Archived", badgeColorSlate
	}
	if catalog.IsRescuedUpstream(entry.UpstreamStatus) {
		return fmt.Sprintf("RESCUED · %s", formatSeederBadgeCount(entry.SeederCount)), badgeColorAmber
	}
	if entry.SeederCount > 0 {
		return fmt.Sprintf("Verified · %s", formatSeederBadgeCount(entry.SeederCount)), badgeColorEmerald
	}
	return "Verified · WebSeed", badgeColorTeal
}

func formatSeederBadgeCount(n int) string {
	if n == 1 {
		return "1 seeder"
	}
	return fmt.Sprintf("%d seeders", n)
}

func isValidHexColor(c string) bool {
	if len(c) != 7 || c[0] != '#' {
		return false
	}
	for i := 1; i < 7; i++ {
		ch := c[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
			return false
		}
	}
	return true
}

func escapeXMLString(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func estimateBadgeTextWidth(s string) int {
	// Approximate 11px Verdana/DejaVu Sans glyph widths in pixels (pure Go, zero font deps).
	px := 0.0
	for _, r := range s {
		switch {
		case r == ' ' || r == '.' || r == '·' || r == 'i' || r == 'l' || r == 'I' || r == '|' || r == '1':
			px += 4.2
		case r == 'm' || r == 'w' || r == 'M' || r == 'W':
			px += 9.2
		case r >= 'A' && r <= 'Z':
			px += 7.4
		case r >= '0' && r <= '9':
			px += 6.6
		case r < 128:
			px += 6.2
		default:
			px += 7.0
		}
	}
	w := int(px+0.5) + 14
	if w < 32 {
		w = 32
	}
	if utf8.RuneCountInString(s) > 0 && w > 420 {
		w = 420
	}
	return w
}

// renderBadgeSVG renders a crisp shields-style dark-theme SVG badge with strict XML escaping.
func renderBadgeSVG(label, message, colorHex string) []byte {
	if !isValidHexColor(colorHex) {
		colorHex = badgeColorSlate
	}
	label = sanitizeSingleLine(label)
	message = sanitizeSingleLine(message)

	leftW := estimateBadgeTextWidth(label)
	rightW := estimateBadgeTextWidth(message)
	totalW := leftW + rightW

	leftX10 := leftW * 5
	rightX10 := (leftW*2 + rightW) * 5
	leftTextLen := (leftW - 10) * 10
	rightTextLen := (rightW - 10) * 10

	ariaLabel := escapeXMLString(label + ": " + message)
	escLabel := escapeXMLString(label)
	escMessage := escapeXMLString(message)

	var buf bytes.Buffer
	fmt.Fprintf(&buf,
		`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="20" role="img" aria-label="%s">`+
			`<title>%s</title>`+
			`<linearGradient id="s" x2="0" y2="100%%">`+
			`<stop offset="0" stop-color="#bbb" stop-opacity=".1"/>`+
			`<stop offset="1" stop-opacity=".1"/>`+
			`</linearGradient>`+
			`<clipPath id="r"><rect width="%d" height="20" rx="3" fill="#fff"/></clipPath>`+
			`<g clip-path="url(#r)">`+
			`<rect width="%d" height="20" fill="%s"/>`+
			`<rect x="%d" width="%d" height="20" fill="%s"/>`+
			`<rect width="%d" height="20" fill="url(#s)"/>`+
			`</g>`+
			`<g fill="#fff" text-anchor="middle" font-family="Verdana,Geneva,DejaVu Sans,sans-serif" text-rendering="geometricPrecision" font-size="110">`+
			`<text aria-hidden="true" x="%d" y="150" fill="#010101" fill-opacity=".35" transform="scale(.1)" textLength="%d">%s</text>`+
			`<text x="%d" y="140" transform="scale(.1)" fill="#f4f4f5" textLength="%d">%s</text>`+
			`<text aria-hidden="true" x="%d" y="150" fill="#010101" fill-opacity=".35" transform="scale(.1)" textLength="%d">%s</text>`+
			`<text x="%d" y="140" transform="scale(.1)" fill="#ffffff" font-weight="600" textLength="%d">%s</text>`+
			`</g>`+
			`</svg>`,
		totalW, ariaLabel,
		ariaLabel,
		totalW,
		leftW, badgeColorLabelBG,
		leftW, rightW, colorHex,
		totalW,
		leftX10, leftTextLen, escLabel,
		leftX10, leftTextLen, escLabel,
		rightX10, rightTextLen, escMessage,
		rightX10, rightTextLen, escMessage,
	)
	return buf.Bytes()
}
