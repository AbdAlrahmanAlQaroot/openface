package syndicate

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openface-ai/openface/pkg/manifest"
)

const (
	// DNSBootstrapVersion is the schema version tag in _openface.<domain> TXT records.
	DNSBootstrapVersion = "of1"

	// DNSBootstrapLabel is the DNS underscore label queried for OpenFace bootstrap metadata.
	DNSBootstrapLabel = "_openface"

	// MaxDNSTXTChunkBytes is the RFC 1035 single character-string TXT record limit (255 bytes).
	MaxDNSTXTChunkBytes = 255

	// DefaultDoHURL is a public HTTPS DNS-over-HTTPS JSON endpoint.
	DefaultDoHURL = "https://cloudflare-dns.com/dns-query"

	// DefaultDNSLookupTimeout bounds DNS / DoH bootstrap lookups.
	DefaultDNSLookupTimeout = 8 * time.Second

	// DefaultDoHMaxResponseBytes caps DoH JSON responses (64 KiB).
	DefaultDoHMaxResponseBytes int64 = 64 * 1024
)

// DNSBootstrapRecord holds structured OpenFace DNSSEC TXT bootstrap discovery metadata
// published under `_openface.<domain>`.
type DNSBootstrapRecord struct {
	Version             string   `json:"v"`
	WitnessFingerprints []string `json:"k"`
	Mirrors             []string `json:"m,omitempty"`
	CatalogInfoHashV2   string   `json:"cat,omitempty"`
	CatalogDHTPubKey    string   `json:"dht,omitempty"`
	UpdatedAt           int64    `json:"ts,omitempty"`
}

// DNSLookupOptions configures standard DNS or HTTPS DoH TXT bootstrap lookups.
type DNSLookupOptions struct {
	DoHURL             string        // Optional HTTPS DoH JSON URL (e.g. DefaultDoHURL)
	RequireDNSSEC      bool          // When using DoH, require AD (Authenticated Data) == true
	DisableOutbound    bool          // MUST be true on .onion mirrors to prevent clearnet DNS leaks
	OnionDisabled      bool          // Alias for DisableOutbound
	AllowInsecureLocal bool          // Opt-in ONLY for unit tests
	Timeout            time.Duration // Default 8s
	Resolver           *net.Resolver // Optional custom resolver for standard LookupTXT
	LookupTXTFn        func(ctx context.Context, name string) ([]string, error)
	HTTPClient         *http.Client // Optional test override for DoH (still URL-validated & redirect-guarded)
}

// FormatDNSTXTRecords validates rec and encodes it into one or more deterministic,
// self-contained, order-independent `<= 255`-byte DNS TXT records in the canonical
// `v=of1;k=...;m=...;cat=...;dht=...` format.
func FormatDNSTXTRecords(rec DNSBootstrapRecord) ([]string, error) {
	ver := strings.TrimSpace(rec.Version)
	if ver == "" {
		ver = DNSBootstrapVersion
	}
	if ver != DNSBootstrapVersion {
		return nil, fmt.Errorf("syndicate: unsupported DNS bootstrap version %q (expected %q)", rec.Version, DNSBootstrapVersion)
	}

	keys, err := normalizeCanonicalWitnessHexList(rec.WitnessFingerprints)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, errors.New("syndicate: DNS bootstrap record requires at least one canonical Ed25519 witness fingerprint")
	}

	mirrors, err := normalizeHTTPSMirrors(rec.Mirrors)
	if err != nil {
		return nil, err
	}

	catHash := strings.ToLower(strings.TrimSpace(rec.CatalogInfoHashV2))
	if catHash != "" && !isLowerHex(catHash, 64) {
		return nil, fmt.Errorf("syndicate: invalid DNS bootstrap catalog infohash_v2 %q", rec.CatalogInfoHashV2)
	}

	dhtKey := strings.ToLower(strings.TrimSpace(rec.CatalogDHTPubKey))
	if dhtKey != "" {
		pk, ok := manifest.ParseCanonicalEd25519PublicKey(dhtKey)
		if !ok {
			return nil, fmt.Errorf("syndicate: invalid or non-canonical DNS bootstrap dht pubkey %q", rec.CatalogDHTPubKey)
		}
		dhtKey = hex.EncodeToString(pk[:])
	}

	if rec.UpdatedAt < 0 {
		return nil, fmt.Errorf("syndicate: negative DNS bootstrap updated_at %d", rec.UpdatedAt)
	}

	// Pack self-contained v=of1 records such that EVERY TXT chunk is strictly <= 255 bytes
	// and can be reassembled in any order regardless of DNS RRset shuffling.
	prefix := "v=" + DNSBootstrapVersion
	var chunks []string
	cur := prefix

	flush := func() {
		if cur != prefix {
			chunks = append(chunks, cur)
			cur = prefix
		}
	}

	appendListTag := func(tag string, items []string) error {
		if len(items) == 0 {
			return nil
		}
		inTag := false
		for _, item := range items {
			single := prefix + ";" + tag + "=" + item
			if len(single) > MaxDNSTXTChunkBytes {
				return fmt.Errorf("syndicate: DNS TXT field %s=%s exceeds %d byte TXT limit", tag, item, MaxDNSTXTChunkBytes)
			}
			if !inTag {
				cand := cur + ";" + tag + "=" + item
				if len(cand) <= MaxDNSTXTChunkBytes {
					cur = cand
					inTag = true
					continue
				}
				flush()
				cur = prefix + ";" + tag + "=" + item
				inTag = true
				continue
			}
			cand := cur + "," + item
			if len(cand) <= MaxDNSTXTChunkBytes {
				cur = cand
				continue
			}
			flush()
			cur = prefix + ";" + tag + "=" + item
			inTag = true
		}
		return nil
	}

	appendScalarTag := func(tag, val string) error {
		if val == "" {
			return nil
		}
		part := ";" + tag + "=" + val
		if len(prefix+part) > MaxDNSTXTChunkBytes {
			return fmt.Errorf("syndicate: DNS TXT field %s exceeds %d byte TXT limit", tag, MaxDNSTXTChunkBytes)
		}
		if len(cur)+len(part) > MaxDNSTXTChunkBytes {
			flush()
		}
		cur += part
		return nil
	}

	if err := appendListTag("k", keys); err != nil {
		return nil, err
	}
	if err := appendListTag("m", mirrors); err != nil {
		return nil, err
	}
	if err := appendScalarTag("cat", catHash); err != nil {
		return nil, err
	}
	if err := appendScalarTag("dht", dhtKey); err != nil {
		return nil, err
	}
	if rec.UpdatedAt > 0 {
		if err := appendScalarTag("ts", strconv.FormatInt(rec.UpdatedAt, 10)); err != nil {
			return nil, err
		}
	}
	flush()

	return chunks, nil
}

// ParseDNSTXTRecords parses and strictly validates one or more `_openface.<domain>`
// TXT records, enforcing canonical 64-char hex Ed25519 witness keys, 64-char hex
// catalog infohash_v2, and HTTPS-only public mirror URLs.
func ParseDNSTXTRecords(txts []string) (*DNSBootstrapRecord, error) {
	keySet := make(map[string]bool)
	mirrorSet := make(map[string]bool)
	var (
		foundOF1  bool
		catHash   string
		dhtPubKey string
		updatedAt int64
	)

	for _, rawTXT := range txts {
		s := strings.TrimSpace(rawTXT)
		if s == "" {
			continue
		}
		parts := strings.Split(s, ";")
		first := strings.TrimSpace(parts[0])
		if first != "v="+DNSBootstrapVersion {
			// Ignore unrelated zone TXT records (SPF, site verification, etc.).
			continue
		}
		foundOF1 = true

		for _, part := range parts[1:] {
			p := strings.TrimSpace(part)
			if p == "" {
				continue
			}
			eq := strings.IndexByte(p, '=')
			if eq <= 0 || eq == len(p)-1 {
				return nil, fmt.Errorf("syndicate: malformed DNS bootstrap token %q", p)
			}
			tag := strings.ToLower(strings.TrimSpace(p[:eq]))
			val := strings.TrimSpace(p[eq+1:])

			switch tag {
			case "k":
				for _, rawKey := range strings.Split(val, ",") {
					k := strings.ToLower(strings.TrimSpace(rawKey))
					pk, ok := manifest.ParseCanonicalEd25519PublicKey(k)
					if !ok {
						return nil, fmt.Errorf("syndicate: invalid or non-canonical Ed25519 witness fingerprint %q in DNS TXT", rawKey)
					}
					keySet[hex.EncodeToString(pk[:])] = true
				}
			case "m":
				for _, rawMirror := range strings.Split(val, ",") {
					norm, err := validateBootstrapMirrorURL(rawMirror)
					if err != nil {
						return nil, err
					}
					mirrorSet[norm] = true
				}
			case "cat":
				h := strings.ToLower(val)
				if !isLowerHex(h, 64) {
					return nil, fmt.Errorf("syndicate: invalid DNS bootstrap cat infohash_v2 %q (expected 64 lowercase hex)", val)
				}
				if catHash != "" && catHash != h {
					return nil, errors.New("syndicate: conflicting catalog infohash_v2 values across DNS TXT records")
				}
				catHash = h
			case "dht":
				pk, ok := manifest.ParseCanonicalEd25519PublicKey(strings.ToLower(val))
				if !ok {
					return nil, fmt.Errorf("syndicate: invalid or non-canonical DNS bootstrap dht pubkey %q", val)
				}
				normPK := hex.EncodeToString(pk[:])
				if dhtPubKey != "" && dhtPubKey != normPK {
					return nil, errors.New("syndicate: conflicting catalog dht pubkey values across DNS TXT records")
				}
				dhtPubKey = normPK
			case "ts":
				ts, err := strconv.ParseInt(val, 10, 64)
				if err != nil || ts <= 0 {
					return nil, fmt.Errorf("syndicate: invalid DNS bootstrap timestamp %q", val)
				}
				if updatedAt != 0 && updatedAt != ts {
					return nil, errors.New("syndicate: conflicting timestamps across DNS TXT records")
				}
				updatedAt = ts
			default:
				return nil, fmt.Errorf("syndicate: unknown DNS bootstrap field %q", tag)
			}
		}
	}

	if !foundOF1 {
		return nil, errors.New("syndicate: no v=of1 OpenFace DNS bootstrap TXT record found")
	}
	if len(keySet) == 0 {
		return nil, errors.New("syndicate: DNS bootstrap TXT record contained zero valid witness fingerprints")
	}

	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	mirrors := make([]string, 0, len(mirrorSet))
	for m := range mirrorSet {
		mirrors = append(mirrors, m)
	}
	sort.Strings(mirrors)

	return &DNSBootstrapRecord{
		Version:             DNSBootstrapVersion,
		WitnessFingerprints: keys,
		Mirrors:             mirrors,
		CatalogInfoHashV2:   catHash,
		CatalogDHTPubKey:    dhtPubKey,
		UpdatedAt:           updatedAt,
	}, nil
}

// ClassifyBootstrapWitnesses partitions rec.WitnessFingerprints into sorted canonical
// lowercase hex keys present in pinnedWitnesses vs unpinned keys. Fails closed on a nil
// record, empty pinnedWitnesses, zero witness fingerprints, or invalid/non-canonical keys.
func ClassifyBootstrapWitnesses(rec *DNSBootstrapRecord, pinnedWitnesses map[string]bool) (pinned []string, unpinned []string, err error) {
	if rec == nil {
		return nil, nil, errors.New("syndicate: nil DNS bootstrap record")
	}
	parsedPinned := manifest.PreparseTrustedKeys(pinnedWitnesses)
	if len(parsedPinned) == 0 {
		return nil, nil, errors.New("syndicate: pinnedWitnesses must contain at least one canonical Ed25519 witness key")
	}
	if len(rec.WitnessFingerprints) == 0 {
		return nil, nil, errors.New("syndicate: DNS bootstrap record contains zero witness fingerprints")
	}
	seenPinned := make(map[string]bool)
	seenUnpinned := make(map[string]bool)
	for _, k := range rec.WitnessFingerprints {
		pk, ok := manifest.ParseCanonicalEd25519PublicKey(k)
		if !ok {
			return nil, nil, fmt.Errorf("syndicate: DNS bootstrap record contains invalid or non-canonical witness key %q", k)
		}
		norm := hex.EncodeToString(pk[:])
		if _, trusted := parsedPinned[pk]; trusted {
			if !seenPinned[norm] {
				seenPinned[norm] = true
				pinned = append(pinned, norm)
			}
		} else {
			if !seenUnpinned[norm] {
				seenUnpinned[norm] = true
				unpinned = append(unpinned, norm)
			}
		}
	}
	sort.Strings(pinned)
	sort.Strings(unpinned)
	return pinned, unpinned, nil
}

// VerifyBootstrapAgainstPinnedWitnesses checks that EVERY witness key advertised in rec
// is present in pinnedWitnesses (rejecting whenever ANY unpinned witness key is present),
// and that if CatalogDHTPubKey is present it is also pinned, ensuring compromised DNS can
// never smuggle an unpinned witness key alongside a real one.
func VerifyBootstrapAgainstPinnedWitnesses(rec *DNSBootstrapRecord, pinnedWitnesses map[string]bool) error {
	pinned, unpinned, err := ClassifyBootstrapWitnesses(rec, pinnedWitnesses)
	if err != nil {
		return err
	}
	if len(unpinned) > 0 {
		return fmt.Errorf("syndicate: DNS bootstrap record contains %d unpinned witness key(s); all witness keys must be pinned", len(unpinned))
	}
	if len(pinned) == 0 {
		return errors.New("syndicate: DNS bootstrap record contains no pinned trusted witness key")
	}
	if rec.CatalogDHTPubKey != "" {
		parsedPinned := manifest.PreparseTrustedKeys(pinnedWitnesses)
		pk, ok := manifest.ParseCanonicalEd25519PublicKey(rec.CatalogDHTPubKey)
		if !ok {
			return errors.New("syndicate: DNS bootstrap catalog dht pubkey is invalid")
		}
		if _, trusted := parsedPinned[pk]; !trusted {
			return errors.New("syndicate: DNS bootstrap catalog dht pubkey is not in pinned witness set")
		}
	}
	return nil
}

// LookupDNSBootstrap resolves `_openface.<domain>` TXT records via standard
// `net.Resolver.LookupTXT` OR optional HTTPS DoH JSON (`application/dns-json`)
// over `fastfetch.SafeDialContext(false)` and strictly parses/validates the record.
func LookupDNSBootstrap(ctx context.Context, domain string, opts DNSLookupOptions) (*DNSBootstrapRecord, error) {
	if opts.DisableOutbound || opts.OnionDisabled {
		return nil, ErrOutboundDisabled
	}

	dom := strings.ToLower(strings.TrimRight(strings.TrimSpace(domain), "."))
	dom = strings.TrimPrefix(dom, DNSBootstrapLabel+".")
	if !isSafeDomainName(dom) {
		return nil, fmt.Errorf("syndicate: invalid DNS bootstrap domain %q", domain)
	}
	if strings.HasSuffix(dom, ".onion") {
		return nil, ErrOutboundDisabled
	}

	qname := DNSBootstrapLabel + "." + dom
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultDNSLookupTimeout
	}

	var (
		txts []string
		err  error
	)
	if opts.RequireDNSSEC && strings.TrimSpace(opts.DoHURL) == "" {
		return nil, errors.New("syndicate: RequireDNSSEC requires an HTTPS DoHURL to verify DNSSEC AD=true")
	}
	if strings.TrimSpace(opts.DoHURL) != "" {
		txts, err = lookupTXTViaDoH(ctx, qname, opts, timeout)
	} else if opts.LookupTXTFn != nil {
		opCtx, cancel := context.WithTimeout(ctx, timeout)
		txts, err = opts.LookupTXTFn(opCtx, qname)
		cancel()
	} else {
		resolver := opts.Resolver
		if resolver == nil {
			resolver = net.DefaultResolver
		}
		opCtx, cancel := context.WithTimeout(ctx, timeout)
		txts, err = resolver.LookupTXT(opCtx, qname)
		cancel()
	}
	if err != nil {
		return nil, fmt.Errorf("syndicate: lookup DNS TXT %s: %w", qname, err)
	}
	return ParseDNSTXTRecords(txts)
}

func normalizeDNSName(name string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(name), "."))
}

func lookupTXTViaDoH(ctx context.Context, qname string, opts DNSLookupOptions, timeout time.Duration) ([]string, error) {
	u, err := validateOutboundHTTPSURL(opts.DoHURL, opts.AllowInsecureLocal)
	if err != nil {
		return nil, err
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: DoH URL must not contain query or fragment", ErrOutboundURLBlocked)
	}
	queryURL := *u
	q := make(url.Values, 4)
	q.Set("name", qname)
	q.Set("type", "TXT")
	q.Set("do", "1")
	q.Set("cd", "0")
	queryURL.RawQuery = q.Encode()

	client, cleanup := newSafeOutboundHTTPClient(timeout, opts.AllowInsecureLocal, opts.HTTPClient)
	defer cleanup()

	opCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(opCtx, http.MethodGet, queryURL.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/dns-json")
	req.Header.Set("User-Agent", "openface-dnsbootstrap/0.4 (+https://openface.co)")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, DefaultDoHMaxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > DefaultDoHMaxResponseBytes {
		return nil, fmt.Errorf("syndicate: DoH JSON response exceeded %d byte cap", DefaultDoHMaxResponseBytes)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("syndicate: DoH endpoint returned HTTP %d", resp.StatusCode)
	}

	var doh struct {
		Status int  `json:"Status"`
		TC     bool `json:"TC"`
		AD     bool `json:"AD"`
		CD     bool `json:"CD"`
		Answer []struct {
			Name string `json:"name"`
			Type int    `json:"type"`
			Data string `json:"data"`
		} `json:"Answer"`
	}
	if err := json.Unmarshal(raw, &doh); err != nil {
		return nil, fmt.Errorf("syndicate: decode DoH JSON: %w", err)
	}
	if doh.Status != 0 {
		return nil, fmt.Errorf("syndicate: DoH DNS query returned RCODE %d", doh.Status)
	}
	if doh.TC {
		return nil, errors.New("syndicate: DoH response was truncated (TC=true)")
	}
	if opts.RequireDNSSEC && (doh.CD || !doh.AD) {
		if doh.CD {
			return nil, errors.New("syndicate: DoH response had DNSSEC checking disabled (CD=true)")
		}
		return nil, errors.New("syndicate: DoH response did not authenticate DNSSEC (AD=false)")
	}

	wantOwner := normalizeDNSName(qname)
	cnames := make(map[string]string)
	for _, ans := range doh.Answer {
		if ans.Type != 5 { // DNS CNAME RR type
			continue
		}
		owner := normalizeDNSName(ans.Name)
		target := normalizeDNSName(ans.Data)
		if owner == "" || target == "" {
			continue
		}
		if prev, exists := cnames[owner]; exists && prev != target {
			return nil, fmt.Errorf("syndicate: DoH response contains conflicting CNAME records for %q", owner)
		}
		cnames[owner] = target
	}

	canonicalOwner := wantOwner
	visited := map[string]bool{canonicalOwner: true}
	const maxCNAMEHops = 8
	for hops := 0; hops < maxCNAMEHops; hops++ {
		next, ok := cnames[canonicalOwner]
		if !ok {
			break
		}
		if visited[next] {
			return nil, errors.New("syndicate: DoH response contains CNAME loop")
		}
		visited[next] = true
		canonicalOwner = next
	}
	if _, more := cnames[canonicalOwner]; more {
		return nil, errors.New("syndicate: DoH response CNAME chain exceeds maximum depth")
	}

	var out []string
	for _, ans := range doh.Answer {
		if ans.Type != 16 { // DNS TXT RR type
			continue
		}
		if normalizeDNSName(ans.Name) != canonicalOwner {
			continue
		}
		if txt := unquoteDNSTXTData(ans.Data); txt != "" {
			out = append(out, txt)
		}
	}
	return out, nil
}

// unquoteDNSTXTData decodes DoH TXT presentation data such as `"v=of1;k=..."` or
// multi-segment `"chunk1" "chunk2"` into a single logical TXT record string.
func unquoteDNSTXTData(data string) string {
	s := strings.TrimSpace(data)
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, `"`) {
		return s
	}
	var out strings.Builder
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		if s[i] != '"' {
			out.WriteString(s[i:])
			break
		}
		i++ // skip opening quote
		for i < len(s) {
			if s[i] == '\\' && i+1 < len(s) {
				if i+3 < len(s) && isASCIIDigit(s[i+1]) && isASCIIDigit(s[i+2]) && isASCIIDigit(s[i+3]) {
					val := int(s[i+1]-'0')*100 + int(s[i+2]-'0')*10 + int(s[i+3]-'0')
					if val <= 255 {
						out.WriteByte(byte(val))
						i += 4
						continue
					}
				}
				out.WriteByte(s[i+1])
				i += 2
				continue
			}
			if s[i] == '"' {
				i++
				break
			}
			out.WriteByte(s[i])
			i++
		}
	}
	return out.String()
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func normalizeCanonicalWitnessHexList(rawKeys []string) ([]string, error) {
	seen := make(map[string]bool, len(rawKeys))
	out := make([]string, 0, len(rawKeys))
	for _, raw := range rawKeys {
		k := strings.ToLower(strings.TrimSpace(raw))
		if k == "" {
			continue
		}
		pk, ok := manifest.ParseCanonicalEd25519PublicKey(k)
		if !ok {
			return nil, fmt.Errorf("syndicate: invalid or non-canonical Ed25519 witness key %q", raw)
		}
		norm := hex.EncodeToString(pk[:])
		if !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	sort.Strings(out)
	return out, nil
}

func validateBootstrapMirrorURL(raw string) (string, error) {
	clean := strings.TrimRight(strings.TrimSpace(raw), "/")
	if clean == "" || strings.ContainsAny(clean, ";, \t\r\n") {
		return "", fmt.Errorf("%w: invalid DNS bootstrap mirror URL %q", ErrOutboundURLBlocked, raw)
	}
	u, err := validateOutboundHTTPSURL(clean, false)
	if err != nil {
		return "", err
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: DNS bootstrap mirror URL must not contain query or fragment (%q)", ErrOutboundURLBlocked, raw)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func normalizeHTTPSMirrors(rawMirrors []string) ([]string, error) {
	seen := make(map[string]bool, len(rawMirrors))
	out := make([]string, 0, len(rawMirrors))
	for _, raw := range rawMirrors {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		norm, err := validateBootstrapMirrorURL(raw)
		if err != nil {
			return nil, err
		}
		if !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	sort.Strings(out)
	return out, nil
}
