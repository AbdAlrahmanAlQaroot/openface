package syndicate

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

const (
	// ActivityPubContentType is the canonical ActivityPub JSON-LD MIME type.
	ActivityPubContentType = "application/activity+json; charset=utf-8"

	// WebFingerContentType is the RFC 7033 JRD MIME type.
	WebFingerContentType = "application/jrd+json; charset=utf-8"

	// DefaultActivityPubUsername is the default Fediverse actor handle local-part.
	DefaultActivityPubUsername = "archive"

	// DefaultActivityPubOutboxItems is the default page size for /ap/outbox.
	DefaultActivityPubOutboxItems = 50

	// maxActivityPubOutboxItems bounds a single outbox page against response amplification.
	maxActivityPubOutboxItems = 200
)

// ActivityPubConfig configures OpenFace's read-only ActivityPub / Fediverse actor.
type ActivityPubConfig struct {
	Domain         string
	BaseURL        string
	Username       string // default "archive"
	DisplayName    string // default "OpenFace AI Archive"
	Summary        string // default archival description
	PublicKeyPEM   string // optional RSA/Ed25519 PUBLIC KEY PEM for HTTP Signatures (private keys strictly rejected)
	IconURL        string // optional override; defaults to <BaseURL>/icon.png
	MaxOutboxItems int    // default 50
}

type normalizedAPConfig struct {
	domain         string
	baseURL        string
	username       string
	displayName    string
	summary        string
	publicKeyPEM   string
	iconURL        string
	maxOutboxItems int
}

func hasURLWhitespaceOrControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func normalizeActivityPubConfig(cfg ActivityPubConfig) (normalizedAPConfig, error) {
	domain := strings.ToLower(strings.TrimRight(strings.TrimSpace(cfg.Domain), "."))
	baseRaw := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseRaw != "" && hasURLWhitespaceOrControl(baseRaw) {
		return normalizedAPConfig{}, fmt.Errorf("syndicate: ActivityPub BaseURL contains disallowed whitespace or control characters")
	}

	if domain == "" && baseRaw != "" {
		u, err := url.Parse(baseRaw)
		if err != nil || u.Hostname() == "" {
			return normalizedAPConfig{}, fmt.Errorf("syndicate: invalid ActivityPub BaseURL %q", cfg.BaseURL)
		}
		domain = strings.ToLower(strings.TrimRight(u.Hostname(), "."))
	}
	if domain == "" {
		domain = "openface.co"
	}
	if !isSafeDomainName(domain) {
		return normalizedAPConfig{}, fmt.Errorf("syndicate: invalid ActivityPub Domain %q", cfg.Domain)
	}

	if baseRaw == "" {
		baseRaw = "https://" + domain
	}
	u, err := url.Parse(baseRaw)
	if err != nil || u.Host == "" || u.User != nil {
		return normalizedAPConfig{}, fmt.Errorf("syndicate: invalid ActivityPub BaseURL %q", baseRaw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return normalizedAPConfig{}, fmt.Errorf("syndicate: ActivityPub BaseURL must not contain query or fragment")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(scheme == "http" && strings.HasSuffix(strings.ToLower(u.Hostname()), ".onion")) {
		return normalizedAPConfig{}, fmt.Errorf("syndicate: ActivityPub BaseURL must use https (or http for .onion), got %q", u.Scheme)
	}
	baseURL := strings.TrimRight(u.String(), "/")

	username := strings.ToLower(strings.TrimSpace(cfg.Username))
	if username == "" {
		username = DefaultActivityPubUsername
	}
	if !isSafeAPUsername(username) {
		return normalizedAPConfig{}, fmt.Errorf("syndicate: invalid ActivityPub username %q", cfg.Username)
	}

	displayName := strings.TrimSpace(cfg.DisplayName)
	if displayName == "" {
		displayName = "OpenFace AI Archive"
	}
	summary := strings.TrimSpace(cfg.Summary)
	if summary == "" {
		summary = "Cryptographically verified open-source AI models and datasets preserved on BitTorrent v2."
	}

	pubPEM := strings.TrimSpace(cfg.PublicKeyPEM)
	if pubPEM != "" {
		canonPEM, err := validatePublicKeyPEM(pubPEM)
		if err != nil {
			return normalizedAPConfig{}, err
		}
		pubPEM = canonPEM
	}

	iconURL := strings.TrimSpace(cfg.IconURL)
	if iconURL == "" {
		iconURL = baseURL + "/icon.png"
	} else {
		if hasURLWhitespaceOrControl(iconURL) {
			return normalizedAPConfig{}, fmt.Errorf("syndicate: ActivityPub IconURL contains disallowed whitespace or control characters")
		}
		iu, err := url.Parse(iconURL)
		if err != nil || iu.Host == "" || iu.User != nil || (strings.ToLower(iu.Scheme) != "https" && !(strings.ToLower(iu.Scheme) == "http" && strings.HasSuffix(strings.ToLower(iu.Hostname()), ".onion"))) {
			return normalizedAPConfig{}, fmt.Errorf("syndicate: invalid ActivityPub IconURL %q", cfg.IconURL)
		}
	}

	maxItems := cfg.MaxOutboxItems
	if maxItems <= 0 {
		maxItems = DefaultActivityPubOutboxItems
	}
	if maxItems > maxActivityPubOutboxItems {
		maxItems = maxActivityPubOutboxItems
	}

	return normalizedAPConfig{
		domain:         domain,
		baseURL:        baseURL,
		username:       username,
		displayName:    displayName,
		summary:        summary,
		publicKeyPEM:   pubPEM,
		iconURL:        iconURL,
		maxOutboxItems: maxItems,
	}, nil
}

func isSafeAPUsername(u string) bool {
	if len(u) == 0 || len(u) > 64 {
		return false
	}
	for i := 0; i < len(u); i++ {
		c := u[i]
		ok := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.'
		if !ok {
			return false
		}
	}
	if u[0] == '.' || u[len(u)-1] == '.' || strings.Contains(u, "..") {
		return false
	}
	return true
}

func isSafeDomainName(d string) bool {
	if len(d) == 0 || len(d) > 253 {
		return false
	}
	if strings.ContainsAny(d, "/\\?#@:% \t\r\n") {
		return false
	}
	labels := strings.Split(d, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	// Reject pure-numeric TLD so raw IPv4 addresses are not accepted as domain names.
	tld := labels[len(labels)-1]
	hasLetter := false
	for i := 0; i < len(tld); i++ {
		if tld[i] >= 'a' && tld[i] <= 'z' {
			hasLetter = true
			break
		}
	}
	return hasLetter
}

// ValidatePublicKeyPEM strictly validates that pemStr contains a single canonical
// RSA/ECDSA/Ed25519 PUBLIC KEY PEM block with no trailing blocks/data and zero PRIVATE
// key markers, parses the underlying DER key via crypto/x509, and returns ONLY the
// canonically re-encoded single public key PEM block.
func ValidatePublicKeyPEM(pemStr string) (string, error) {
	return validatePublicKeyPEM(pemStr)
}

func validatePublicKeyPEM(pemStr string) (string, error) {
	if strings.Contains(strings.ToUpper(pemStr), "PRIVATE") {
		return "", errors.New("syndicate: refusing private key PEM in ActivityPub PublicKeyPEM")
	}
	trimmed := strings.TrimSpace(pemStr)
	firstLine := trimmed
	if nl := strings.IndexByte(firstLine, '\n'); nl >= 0 {
		firstLine = strings.TrimSuffix(firstLine[:nl], "\r")
	}
	switch firstLine {
	case "-----BEGIN PUBLIC KEY-----", "-----BEGIN RSA PUBLIC KEY-----", "-----BEGIN ED25519 PUBLIC KEY-----":
	default:
		return "", errors.New("syndicate: invalid ActivityPub PublicKeyPEM (line 1 must be an exact allowed PEM PUBLIC KEY header)")
	}
	if strings.Count(trimmed, "-----BEGIN ") != 1 || strings.Count(trimmed, "-----END ") != 1 {
		return "", errors.New("syndicate: ActivityPub PublicKeyPEM must contain strictly one PEM block")
	}
	block, rest := pem.Decode([]byte(trimmed))
	if block == nil {
		return "", errors.New("syndicate: invalid ActivityPub PublicKeyPEM (failed to decode PEM block)")
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		return "", errors.New("syndicate: ActivityPub PublicKeyPEM must contain strictly one PEM block")
	}
	if len(block.Headers) != 0 {
		return "", errors.New("syndicate: ActivityPub PublicKeyPEM must not contain PEM headers")
	}
	if "-----BEGIN "+block.Type+"-----" != firstLine {
		return "", errors.New("syndicate: ActivityPub PublicKeyPEM header mismatch")
	}
	t := strings.ToUpper(strings.TrimSpace(block.Type))
	if strings.Contains(t, "PRIVATE") {
		return "", errors.New("syndicate: refusing private key PEM in ActivityPub PublicKeyPEM")
	}
	switch t {
	case "PUBLIC KEY", "ED25519 PUBLIC KEY":
		pub, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return "", fmt.Errorf("syndicate: invalid PKIX public key in ActivityPub PublicKeyPEM: %w", err)
		}
		switch k := pub.(type) {
		case *rsa.PublicKey:
			if t == "ED25519 PUBLIC KEY" {
				return "", errors.New("syndicate: ED25519 PUBLIC KEY block must contain an Ed25519 key")
			}
			if k == nil || k.N == nil || k.N.BitLen() < 2048 || k.E < 3 {
				return "", errors.New("syndicate: RSA public key in ActivityPub PublicKeyPEM must be at least 2048 bits")
			}
		case *ecdsa.PublicKey:
			if t == "ED25519 PUBLIC KEY" {
				return "", errors.New("syndicate: ED25519 PUBLIC KEY block must contain an Ed25519 key")
			}
			if k == nil || k.Curve == nil || k.X == nil || k.Y == nil {
				return "", errors.New("syndicate: invalid ECDSA public key in ActivityPub PublicKeyPEM")
			}
		case ed25519.PublicKey:
			if !manifest.ValidateEd25519PublicKey(k) {
				return "", errors.New("syndicate: rejected non-canonical or small-order Ed25519 public key in ActivityPub PublicKeyPEM")
			}
		default:
			return "", fmt.Errorf("syndicate: unsupported public key type %T in ActivityPub PublicKeyPEM (only RSA>=2048, ECDSA, and Ed25519 are allowed)", pub)
		}
		canonDER, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			return "", fmt.Errorf("syndicate: re-encode PKIX public key: %w", err)
		}
		return strings.TrimSpace(string(pem.EncodeToMemory(&pem.Block{
			Type:  "PUBLIC KEY",
			Bytes: canonDER,
		}))), nil
	case "RSA PUBLIC KEY":
		rsaPub, err := x509.ParsePKCS1PublicKey(block.Bytes)
		if err != nil {
			return "", fmt.Errorf("syndicate: invalid PKCS#1 RSA public key in ActivityPub PublicKeyPEM: %w", err)
		}
		if rsaPub == nil || rsaPub.N == nil || rsaPub.N.BitLen() < 2048 || rsaPub.E < 3 {
			return "", errors.New("syndicate: RSA public key in ActivityPub PublicKeyPEM must be at least 2048 bits")
		}
		canonDER := x509.MarshalPKCS1PublicKey(rsaPub)
		return strings.TrimSpace(string(pem.EncodeToMemory(&pem.Block{
			Type:  "RSA PUBLIC KEY",
			Bytes: canonDER,
		}))), nil
	default:
		return "", fmt.Errorf("syndicate: unsupported PEM block type %q for ActivityPub PublicKeyPEM", block.Type)
	}
}

// BuildWebFinger renders a standard RFC 7033 WebFinger JRD document for
// `acct:<username>@<domain>` (case-insensitive) pointing to `/ap/actor`.
// Returns (nil, false, nil) when resource does not match this actor so callers
// can respond cleanly with HTTP 404 Not Found.
func BuildWebFinger(cfg ActivityPubConfig, resource string) ([]byte, bool, error) {
	nc, err := normalizeActivityPubConfig(cfg)
	if err != nil {
		return nil, false, err
	}
	res := strings.TrimSpace(resource)
	if res == "" {
		return nil, false, nil
	}

	canonicalSubject := fmt.Sprintf("acct:%s@%s", nc.username, nc.domain)
	actorURL := nc.baseURL + "/ap/actor"

	matched := strings.EqualFold(res, canonicalSubject) || strings.EqualFold(res, actorURL)
	if !matched {
		return nil, false, nil
	}

	doc := map[string]any{
		"subject": canonicalSubject,
		"aliases": []string{
			actorURL,
			nc.baseURL,
		},
		"links": []map[string]string{
			{
				"rel":  "self",
				"type": "application/activity+json",
				"href": actorURL,
			},
			{
				"rel":  "http://webfinger.net/rel/profile-page",
				"type": "text/html",
				"href": nc.baseURL,
			},
		},
	}
	raw, err := marshalJSONNoEscape(doc)
	if err != nil {
		return nil, false, fmt.Errorf("syndicate: marshal webfinger: %w", err)
	}
	return raw, true, nil
}

// BuildActorDocument renders a valid `application/activity+json` ActivityPub `Service`
// actor document with read-only inbox, outbox, canonical icon, and optional publicKey.
func BuildActorDocument(cfg ActivityPubConfig) ([]byte, error) {
	nc, err := normalizeActivityPubConfig(cfg)
	if err != nil {
		return nil, err
	}
	actorID := nc.baseURL + "/ap/actor"
	doc := map[string]any{
		"@context": []string{
			"https://www.w3.org/ns/activitystreams",
			"https://w3id.org/security/v1",
		},
		"id":                        actorID,
		"type":                      "Service",
		"preferredUsername":         nc.username,
		"name":                      nc.displayName,
		"summary":                   "<p>" + html.EscapeString(nc.summary) + "</p>",
		"url":                       nc.baseURL,
		"outbox":                    nc.baseURL + "/ap/outbox",
		"inbox":                     nc.baseURL + "/ap/inbox",
		"manuallyApprovesFollowers": false,
		"discoverable":              true,
		"icon": map[string]string{
			"type":      "Image",
			"mediaType": "image/png",
			"url":       nc.iconURL,
		},
	}
	if nc.publicKeyPEM != "" {
		doc["publicKey"] = map[string]string{
			"id":           actorID + "#main-key",
			"owner":        actorID,
			"publicKeyPem": nc.publicKeyPEM,
		}
	}
	raw, err := marshalJSONNoEscape(doc)
	if err != nil {
		return nil, fmt.Errorf("syndicate: marshal activitypub actor: %w", err)
	}
	return raw, nil
}

// HandleActivityPubReadOnlyInbox cleanly rejects unsolicited ActivityPub inbox traffic
// without buffering untrusted request bodies (read-only archival actor).
func HandleActivityPubReadOnlyInbox(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", ActivityPubContentType)
	w.Header().Set("Allow", "OPTIONS")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusMethodNotAllowed)
	_, _ = w.Write([]byte(`{"error":"read-only archival actor; unsolicited inbox deliveries are rejected"}`))
}

// BuildOutboxCollection renders an ActivityPub `OrderedCollection` (when page <= 0)
// or `OrderedCollectionPage` (when page >= 1) of `Create` -> `Note` activities for
// Tier-0 and RESCUED verified archives, with strictly HTML-escaped content.
func BuildOutboxCollection(cfg ActivityPubConfig, entries []catalog.Entry, page int) ([]byte, error) {
	nc, err := normalizeActivityPubConfig(cfg)
	if err != nil {
		return nil, err
	}

	eligible := selectTier0OrRescuedVerifiedEntries(entries)
	outboxID := nc.baseURL + "/ap/outbox"
	total := len(eligible)
	totalPages := 0
	if total > 0 {
		totalPages = (total + nc.maxOutboxItems - 1) / nc.maxOutboxItems
	}

	if page <= 0 {
		doc := map[string]any{
			"@context":   "https://www.w3.org/ns/activitystreams",
			"id":         outboxID,
			"type":       "OrderedCollection",
			"totalItems": total,
		}
		if totalPages > 0 {
			doc["first"] = fmt.Sprintf("%s?page=1", outboxID)
			doc["last"] = fmt.Sprintf("%s?page=%d", outboxID, totalPages)
		}
		raw, err := marshalJSONNoEscape(doc)
		if err != nil {
			return nil, fmt.Errorf("syndicate: marshal activitypub outbox: %w", err)
		}
		return raw, nil
	}

	var start int
	if page-1 > total/nc.maxOutboxItems {
		start = total
	} else {
		start = (page - 1) * nc.maxOutboxItems
		if start < 0 || start > total {
			start = total
		}
	}
	end := total
	if total-start > nc.maxOutboxItems {
		end = start + nc.maxOutboxItems
	}

	items := make([]map[string]any, 0, end-start)
	actorID := nc.baseURL + "/ap/actor"
	for _, e := range eligible[start:end] {
		items = append(items, buildActivityPubCreateNote(nc, actorID, e))
	}

	pageDoc := map[string]any{
		"@context":     "https://www.w3.org/ns/activitystreams",
		"id":           fmt.Sprintf("%s?page=%d", outboxID, page),
		"type":         "OrderedCollectionPage",
		"partOf":       outboxID,
		"totalItems":   total,
		"orderedItems": items,
	}
	if page > 1 && totalPages > 0 {
		prevPage := page - 1
		if prevPage > totalPages {
			prevPage = totalPages
		}
		pageDoc["prev"] = fmt.Sprintf("%s?page=%d", outboxID, prevPage)
	}
	if page < totalPages {
		pageDoc["next"] = fmt.Sprintf("%s?page=%d", outboxID, page+1)
	}

	raw, err := marshalJSONNoEscape(pageDoc)
	if err != nil {
		return nil, fmt.Errorf("syndicate: marshal activitypub outbox page: %w", err)
	}
	return raw, nil
}

func selectTier0OrRescuedVerifiedEntries(entries []catalog.Entry) []catalog.Entry {
	out := make([]catalog.Entry, 0, len(entries))
	for _, e := range entries {
		if !isEntryVerifiedBasic(e) {
			continue
		}
		isRescued := catalog.IsRescuedUpstream(e.UpstreamStatus)
		if e.Manifest.Tier != 0 && !isRescued {
			continue
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		tI := entryPublishedTime(out[i])
		tJ := entryPublishedTime(out[j])
		if !tI.Equal(tJ) {
			return tI.After(tJ)
		}
		rI := catalog.IsRescuedUpstream(out[i].UpstreamStatus)
		rJ := catalog.IsRescuedUpstream(out[j].UpstreamStatus)
		if rI != rJ {
			return rI
		}
		if out[i].Manifest.RepoID != out[j].Manifest.RepoID {
			return out[i].Manifest.RepoID < out[j].Manifest.RepoID
		}
		if out[i].Manifest.Subset != out[j].Manifest.Subset {
			return out[i].Manifest.Subset < out[j].Manifest.Subset
		}
		return strings.ToLower(out[i].Manifest.InfoHashV2) < strings.ToLower(out[j].Manifest.InfoHashV2)
	})
	return out
}

func entryPublishedTime(e catalog.Entry) time.Time {
	if !e.UpdatedAt.IsZero() {
		return e.UpdatedAt.UTC()
	}
	if !e.Manifest.CreatedAt.IsZero() {
		return e.Manifest.CreatedAt.UTC()
	}
	return time.Unix(0, 0).UTC()
}

func buildActivityPubCreateNote(nc normalizedAPConfig, actorID string, e catalog.Entry) map[string]any {
	m := e.Manifest
	repoType := normalizedRepoType(m.RepoType)
	repoID := strings.Trim(strings.TrimSpace(m.RepoID), "/")
	subset := strings.TrimSpace(m.Subset)
	ih2 := strings.ToLower(strings.TrimSpace(m.InfoHashV2))
	isRescued := catalog.IsRescuedUpstream(e.UpstreamStatus)

	idSum := sha256.Sum256([]byte(repoType + "|" + repoID + "|" + subset + "|" + m.Revision + "|" + ih2))
	slug := hex.EncodeToString(idSum[:16])

	published := entryPublishedTime(e).Format(time.RFC3339)
	repoURL := canonicalEntryURL(nc.baseURL, e)
	magnet := canonicalMagnetURI(e)

	title := repoID
	if subset != "" {
		title = fmt.Sprintf("%s [%s]", repoID, subset)
	}

	badge := "Verified Tier-0 Archive"
	if isRescued {
		badge = fmt.Sprintf("RESCUED Archive (%s upstream)", strings.ToUpper(strings.TrimSpace(e.UpstreamStatus)))
	}

	var b strings.Builder
	b.WriteString("<p><strong>")
	b.WriteString(html.EscapeString(badge))
	b.WriteString("</strong>: ")
	b.WriteString(`<a href="`)
	b.WriteString(html.EscapeString(repoURL))
	b.WriteString(`">`)
	b.WriteString(html.EscapeString(title))
	b.WriteString("</a>")
	b.WriteString(" (")
	b.WriteString(html.EscapeString(repoType))
	b.WriteString(", ")
	b.WriteString(html.EscapeString(formatHumanBytes(m.TotalSizeBytes)))
	b.WriteString(")</p>")

	if summary := strings.TrimSpace(m.Summary); summary != "" {
		b.WriteString("<p>")
		b.WriteString(html.EscapeString(summary))
		b.WriteString("</p>")
	}

	b.WriteString("<p>InfoHash v2 (SHA-256): <code>")
	b.WriteString(html.EscapeString(ih2))
	b.WriteString("</code>")
	if len(m.Files) == 1 && isLowerHex(strings.ToLower(strings.TrimSpace(m.Files[0].SHA256)), 64) {
		b.WriteString("<br/>SHA-256: <code>")
		b.WriteString(html.EscapeString(strings.ToLower(strings.TrimSpace(m.Files[0].SHA256))))
		b.WriteString("</code>")
	}
	if magnet != "" {
		b.WriteString("<br/>Magnet: <code>")
		b.WriteString(html.EscapeString(magnet))
		b.WriteString("</code>")
	}
	b.WriteString("</p>")

	tags := []map[string]string{
		{
			"type": "Hashtag",
			"href": nc.baseURL + "/tags/openface",
			"name": "#OpenFace",
		},
		{
			"type": "Hashtag",
			"href": nc.baseURL + "/tags/opensourceai",
			"name": "#OpenSourceAI",
		},
	}
	hashtagHTML := `<p><a href="` + html.EscapeString(nc.baseURL+"/tags/openface") + `" class="mention hashtag" rel="tag">#<span>OpenFace</span></a> ` +
		`<a href="` + html.EscapeString(nc.baseURL+"/tags/opensourceai") + `" class="mention hashtag" rel="tag">#<span>OpenSourceAI</span></a>`
	if isRescued {
		tags = append(tags, map[string]string{
			"type": "Hashtag",
			"href": nc.baseURL + "/tags/rescuedai",
			"name": "#RescuedAI",
		})
		hashtagHTML += ` <a href="` + html.EscapeString(nc.baseURL+"/tags/rescuedai") + `" class="mention hashtag" rel="tag">#<span>RescuedAI</span></a>`
	}
	hashtagHTML += "</p>"
	b.WriteString(hashtagHTML)

	noteID := nc.baseURL + "/ap/notes/" + slug
	actID := nc.baseURL + "/ap/activities/" + slug
	publicAddr := []string{"https://www.w3.org/ns/activitystreams#Public"}

	note := map[string]any{
		"id":           noteID,
		"type":         "Note",
		"attributedTo": actorID,
		"published":    published,
		"url":          repoURL,
		"to":           publicAddr,
		"content":      b.String(),
		"tag":          tags,
	}

	return map[string]any{
		"id":        actID,
		"type":      "Create",
		"actor":     actorID,
		"published": published,
		"to":        publicAddr,
		"object":    note,
	}
}
