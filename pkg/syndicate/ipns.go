package syndicate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

const (
	// MaxIPNSWireBytes caps raw compressed catalog.jsonl.gz fetches from IPFS/IPNS gateways (32 MiB).
	MaxIPNSWireBytes int64 = 128 * 1024 * 1024

	// DefaultIPNSTimeout bounds IPFS/IPNS HTTP gateway snapshot fetches.
	DefaultIPNSTimeout = 15 * time.Second
)

// IPNSOptions configures IPFS/IPNS catalog snapshot retrieval.
type IPNSOptions struct {
	Namespace          string        // "", "ipns", or "ipfs" (auto-detected when empty)
	DisableOutbound    bool          // MUST be true on .onion mirrors to prevent clearnet leaks
	OnionDisabled      bool          // Alias for DisableOutbound
	AllowInsecureLocal bool          // Opt-in ONLY for unit tests
	Timeout            time.Duration // Default 15s
	MaxWireBytes       int64         // Default 32 MiB (capped at MaxIPNSWireBytes)
	HTTPClient         *http.Client  // Optional test override (still URL-validated & redirect-guarded)
}

// ValidateIPFSGatewayURL enforces HTTPS-only by default (blocking http://, embedded
// credentials, query/fragment injection, and private/loopback/CGNAT/NAT64/link-local/metadata IPs).
func ValidateIPFSGatewayURL(raw string, allowInsecure bool) (*url.URL, error) {
	u, err := validateOutboundHTTPSURL(raw, allowInsecure)
	if err != nil {
		return nil, err
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: IPFS gateway base URL must not contain query or fragment", ErrOutboundURLBlocked)
	}
	return u, nil
}

// ValidateIPNSName strictly validates an IPFS CIDv0 (`Qm...`), CIDv1 (`bafy...`/`bafk...`/`bafz...`),
// IPNS libp2p-key (`k51...`/`k2k4...`/`z...`), or DNSLink domain name, rejecting path traversal,
// URL injection, query/fragment metacharacters, and raw IP addresses.
func ValidateIPNSName(name string) error {
	if name == "" || strings.TrimSpace(name) != name {
		return fmt.Errorf("%w: empty or whitespace-padded IPNS/CID name", ErrPathTraversal)
	}
	if len(name) > 253 {
		return fmt.Errorf("%w: IPNS/CID name exceeds 253 bytes", ErrPathTraversal)
	}
	if strings.Contains(name, "..") || strings.ContainsAny(name, "/\\?#@:% \t\r\n\x00") {
		return fmt.Errorf("%w: IPNS/CID name contains forbidden path/URL characters: %q", ErrPathTraversal, name)
	}
	lowerTrimmed := strings.TrimRight(strings.ToLower(name), ".")
	if strings.HasSuffix(lowerTrimmed, ".onion") || lowerTrimmed == "onion" {
		return fmt.Errorf("%w: refusing .onion hostname %q in IPNS name", ErrOutboundDisabled, name)
	}

	if isCIDv0(name) || isCIDv1Base32(name) || isIPNSBase36Key(name) || isValidBase58Multibase(name) {
		return nil
	}
	if isSafeDomainName(strings.ToLower(name)) {
		return nil
	}
	return fmt.Errorf("%w: invalid IPNS name, CID, or DNSLink domain %q", ErrPathTraversal, name)
}

func isCIDv0(s string) bool {
	return len(s) == 46 && strings.HasPrefix(s, "Qm") && isBase58BTC(s)
}

func isCIDv1Base32(s string) bool {
	if len(s) < 48 || len(s) > 128 {
		return false
	}
	if !(strings.HasPrefix(s, "bafy") || strings.HasPrefix(s, "bafk") || strings.HasPrefix(s, "bafz") || strings.HasPrefix(s, "bafb")) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '2' && c <= '7')) {
			return false
		}
	}
	return true
}

func isIPNSBase36Key(s string) bool {
	if len(s) < 48 || len(s) > 128 {
		return false
	}
	if !(strings.HasPrefix(s, "k51") || strings.HasPrefix(s, "k2k4")) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func resolveIPFSNamespace(nameOrCID, explicitNS string) (string, error) {
	ns := strings.ToLower(strings.TrimSpace(explicitNS))
	if ns != "" {
		if ns != "ipns" && ns != "ipfs" {
			return "", fmt.Errorf("syndicate: invalid IPFS namespace %q (expected ipns or ipfs)", explicitNS)
		}
		return ns, nil
	}
	if isCIDv0(nameOrCID) || isCIDv1Base32(nameOrCID) {
		return "ipfs", nil
	}
	return "ipns", nil
}

// FetchCatalogFromIPNS fetches `/ipns/<name>/catalog.jsonl.gz` (or `/ipfs/<cid>/catalog.jsonl.gz`)
// over fastfetch.SafeDialContext(false) + SafeCheckRedirect, caps wire bytes at 32 MiB and
// decompressed bytes at 64 MiB, and strictly verifies EVERY entry's Ed25519 v2 witness
// signature via VerifyCatalogSnapshotGZ before returning.
func FetchCatalogFromIPNS(ctx context.Context, gatewayURL, nameOrCID string, trustedWitnesses map[string]bool, opts IPNSOptions) ([]catalog.Entry, int, error) {
	if opts.DisableOutbound || opts.OnionDisabled {
		return nil, 0, ErrOutboundDisabled
	}
	if normName := strings.TrimRight(strings.ToLower(strings.TrimSpace(nameOrCID)), "."); strings.HasSuffix(normName, ".onion") || normName == "onion" {
		return nil, 0, ErrOutboundDisabled
	}
	if len(manifest.PreparseTrustedKeys(trustedWitnesses)) == 0 {
		return nil, 0, errors.New("syndicate: trustedWitnesses must contain at least one canonical Ed25519 witness key")
	}

	gwURL, err := ValidateIPFSGatewayURL(gatewayURL, opts.AllowInsecureLocal)
	if err != nil {
		return nil, 0, err
	}
	if err := ValidateIPNSName(nameOrCID); err != nil {
		return nil, 0, err
	}
	ns, err := resolveIPFSNamespace(nameOrCID, opts.Namespace)
	if err != nil {
		return nil, 0, err
	}

	maxWire := opts.MaxWireBytes
	if maxWire <= 0 || maxWire > MaxIPNSWireBytes {
		maxWire = MaxIPNSWireBytes
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultIPNSTimeout
	}

	base := strings.TrimRight(gwURL.String(), "/")
	targetURL := fmt.Sprintf("%s/%s/%s/%s", base, ns, nameOrCID, CatalogSnapshotFilename)

	client, cleanup := newSafeOutboundHTTPClient(timeout, opts.AllowInsecureLocal, opts.HTTPClient)
	defer cleanup()

	opCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(opCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("syndicate: build IPNS fetch request: %w", err)
	}
	req.Header.Set("Accept", "application/gzip, application/octet-stream")
	// Prevent Go's Transport from transparently auto-decompressing .gz responses so
	// both wire (128 MiB) and decompressed (512 MiB) anti-zip-bomb bounds are enforced strictly.
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "openface-ipns/0.4 (+https://openface.co)")

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("syndicate: fetch IPNS catalog from %s: %w", targetURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, 0, fmt.Errorf("syndicate: IPNS gateway returned HTTP %d for %s", resp.StatusCode, targetURL)
	}

	gzBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxWire+1))
	if err != nil {
		return nil, 0, fmt.Errorf("syndicate: read IPNS catalog body: %w", err)
	}
	if int64(len(gzBytes)) > maxWire {
		return nil, 0, fmt.Errorf("%w: IPNS wire payload exceeds %d byte cap", ErrCatalogSizeLimitExceeded, maxWire)
	}

	return VerifyCatalogSnapshotGZ(gzBytes, trustedWitnesses)
}

// ExportIPNSBundle atomically writes `catalog.jsonl.gz`, `catalog.torrent`,
// `catalog.dht.json` (keyless pre-signed BEP-44 envelope), and `SHA256SUMS.txt`
// into outDir ready for `ipfs add -r` and IPNS pinning.
func ExportIPNSBundle(outDir string, bundle *CatalogSnapshotBundle) error {
	cleanDir := strings.TrimSpace(outDir)
	if cleanDir == "" {
		return errors.New("syndicate: IPNS export output directory is required")
	}
	if bundle == nil {
		return errors.New("syndicate: nil CatalogSnapshotBundle")
	}
	if len(bundle.CatalogGZ) == 0 {
		return errors.New("syndicate: CatalogSnapshotBundle missing CatalogGZ bytes")
	}
	if len(bundle.TorrentBytes) == 0 {
		return errors.New("syndicate: CatalogSnapshotBundle missing TorrentBytes")
	}
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		return fmt.Errorf("syndicate: create IPNS export dir: %w", err)
	}

	var dhtJSON []byte
	var err error
	if bundle.DHTRecord != nil {
		dhtJSON, err = marshalJSONIndentNoEscape(bundle.DHTRecord)
		if err != nil {
			return fmt.Errorf("syndicate: marshal catalog.dht.json: %w", err)
		}
	} else {
		dhtJSON = []byte("null\n")
	}

	files := map[string][]byte{
		CatalogSnapshotFilename: bundle.CatalogGZ,
		"catalog.torrent":       bundle.TorrentBytes,
		"catalog.dht.json":      dhtJSON,
	}

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	var sums strings.Builder
	for _, name := range names {
		data := files[name]
		if err := atomicWriteFile(filepath.Join(cleanDir, name), data, 0o644); err != nil {
			return err
		}
		h := sha256.Sum256(data)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(h[:]), name)
	}
	return atomicWriteFile(filepath.Join(cleanDir, "SHA256SUMS.txt"), []byte(sums.String()), 0o644)
}
