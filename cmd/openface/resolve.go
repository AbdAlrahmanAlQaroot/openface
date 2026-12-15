package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
	"github.com/openface-ai/openface/pkg/snapshotcache"
	"github.com/openface-ai/openface/pkg/syndicate"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func normalizeResolveOptionalDNSFlag(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			out = append(out, args[i:]...)
			break
		}
		if a == "--dns" || a == "-dns" {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") || strings.Contains(args[i+1], "/") {
				out = append(out, "--dns=openface.co")
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

func cmdResolve(args []string) error {
	args = normalizeResolveOptionalDNSFlag(args)
	fs := flag.NewFlagSet("resolve", flag.ExitOnError)
	repoType := fs.String("type", "model", "model or dataset")
	subset := fs.String("subset", "", "Optional v0.2 archive subset label (e.g. eng_Latn)")
	var apiURL string
	fs.StringVar(&apiURL, "api", "https://openface.co", "OpenFace catalog API URL (skipped when --dht, --nostr, --dns, or --ipns is set)")
	fs.StringVar(&apiURL, "catalog", "https://openface.co", "Alias for --api")
	dhtOnly := fs.Bool("dht", false, "Resolve strictly via serverless Mainline BitTorrent DHT (BEP-44 Ed25519 mutable items, zero HTTP/DNS)")
	nostrOnly := fs.Bool("nostr", false, "Resolve via Nostr NIP-35 (kind:2003) relays with dual BIP-340 + Ed25519 witness verification (zero HTTP gateways)")
	dnsDomain := fs.String("dns", "", "Resolve _openface.<domain> DNSSEC TXT bootstrap record and verify pinned witness fingerprints (default domain: openface.co)")
	dohURL := fs.String("doh", "", "Optional HTTPS DoH JSON URL for --dns (e.g. https://cloudflare-dns.com/dns-query)")
	requireDNSSEC := fs.Bool("require-dnssec", false, "Require DNSSEC AD=true when using --dns with --doh")
	ipnsName := fs.String("ipns", "", "Fetch & Ed25519-verify catalog snapshot from an IPFS/IPNS name, CID, or DNSLink domain")
	ipfsGateway := fs.String("ipfs-gateway", "https://ipfs.io", "HTTPS IPFS/IPNS gateway base URL for --ipns")
	nostrRelays := fs.String("nostr-relays", os.Getenv("OPENFACE_NOSTR_RELAYS"), "Comma-separated wss:// Nostr relay URLs (defaults to OpenFace official relays when --nostr is set)")
	nostrPubKey := fs.String("nostr-pubkey", os.Getenv("OPENFACE_NOSTR_PUBKEY"), "Trusted 64-char hex or npub1... Nostr public key (defaults to pinned OpenFace official pubkey when --nostr is set)")
	allowNostrWebSeeds := fs.Bool("allow-nostr-webseeds", false, "Allow un-witnessed third-party WebSeed URLs advertised in Nostr tags (disabled by default)")
	allowInsecureRelay := fs.Bool("allow-insecure-relay", false, "Allow ws:// or loopback relays/gateways (local dev/testing only)")
	timeout := fs.Duration("timeout", 20*time.Second, "Timeout for DHT/Nostr/DNS/IPNS/HTTP resolution")
	asJSON := fs.Bool("json", false, "Output resolved pointer as JSON")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex)")
	allowUnverified := fs.Bool("allow-unverified", false, "Allow resolving catalog manifests without a trusted Ed25519 witness signature (unsafe)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	nostrPubKeySet := false
	nostrRelaysSet := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "nostr-pubkey":
			nostrPubKeySet = true
		case "nostr-relays":
			nostrRelaysSet = true
		}
	})
	if *nostrOnly {
		if !nostrPubKeySet && strings.TrimSpace(*nostrPubKey) == "" {
			*nostrPubKey = syndicate.DefaultOfficialNostrPubKeyHex
		}
		if !nostrRelaysSet && strings.TrimSpace(*nostrRelays) == "" {
			*nostrRelays = syndicate.DefaultOfficialNostrRelaysCSV
		}
	}
	validType, typeErr := validateRepoType(*repoType)
	if typeErr != nil {
		return typeErr
	}
	*repoType = validType
	if strings.TrimSpace(*trustedWitnesses) != "" {
		if _, err := manifest.ParseTrustedWitnessKeysStrict(*trustedWitnesses); err != nil {
			return fmt.Errorf("invalid --trusted-witnesses: %w", err)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	trustedKeys, _ := manifest.ResolveTrustedWitnessKeys(apiURL, *trustedWitnesses)
	if len(trustedKeys) == 0 {
		trustedKeys = manifest.DefaultTrustedWitnessSet()
	}

	// DNS TXT bootstrap resolution (`openface resolve --dns [domain]`)
	if strings.TrimSpace(*dnsDomain) != "" {
		_, err := resolveDNSBootstrap(rctx, strings.TrimSpace(*dnsDomain), trustedKeys, syndicate.DNSLookupOptions{
			DoHURL:             strings.TrimSpace(*dohURL),
			RequireDNSSEC:      *requireDNSSEC,
			AllowInsecureLocal: *allowInsecureRelay,
			Timeout:            *timeout,
		}, *asJSON, os.Stdout)
		return err
	}

	// IPFS / IPNS verified catalog resolution (`openface resolve --ipns <name-or-cid> [--ipfs-gateway <url>] [org/repo]`)
	if strings.TrimSpace(*ipnsName) != "" {
		repoID := ""
		if fs.NArg() > 0 {
			repoID = strings.TrimSpace(fs.Arg(0))
			if err := validateRepoID(repoID); err != nil {
				return err
			}
		}
		_, err := resolveIPNSCatalog(rctx, strings.TrimSpace(*ipfsGateway), strings.TrimSpace(*ipnsName), *repoType, repoID, *subset, trustedKeys, syndicate.IPNSOptions{
			AllowInsecureLocal: *allowInsecureRelay,
			Timeout:            *timeout,
		}, *asJSON, os.Stdout)
		return err
	}

	if fs.NArg() == 0 {
		return fmt.Errorf("usage: openface resolve <org/repo> [--type model|dataset] [--subset ...] [--dht] [--nostr] [--json]  OR  openface resolve --dns [domain]  OR  openface resolve --ipns <name-or-cid> [--ipfs-gateway <url>] [org/repo]")
	}
	repoID := strings.TrimSpace(fs.Arg(0))
	if err := validateRepoID(repoID); err != nil {
		return err
	}

	// Try HTTP catalog + mirror failover first unless --dht or --nostr is explicitly requested.
	if !*dhtOnly && !*nostrOnly {
		apiBase := strings.TrimRight(apiURL, "/")
		candidates := mirror.BuildCandidateList(apiBase, nil)
		entryPath := fmt.Sprintf("/api/v1/repos/%s/%s", *repoType, repoID)
		if strings.TrimSpace(*subset) != "" {
			entryPath += "?subset=" + url.QueryEscape(strings.TrimSpace(*subset))
		}
		client := &http.Client{Timeout: *timeout}
		if resp, winner, err := mirror.GetWithFailover(rctx, client, candidates, entryPath); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var entry catalog.Entry
				if json.NewDecoder(io.LimitReader(resp.Body, 25<<20)).Decode(&entry) == nil && entry.HasTorrentBlob {
					if err := verifyEntryWitness(&entry, *repoType, repoID, *subset, apiBase, *trustedWitnesses, *allowUnverified, nil); err != nil {
						return err
					}
					if *asJSON {
						enc := json.NewEncoder(os.Stdout)
						enc.SetIndent("", "  ")
						return enc.Encode(map[string]any{
							"source":     "http",
							"gateway":    winner,
							"repo_type":  entry.Manifest.RepoType,
							"repo_id":    entry.Manifest.RepoID,
							"subset":     entry.Manifest.Subset,
							"revision":   entry.Manifest.Revision,
							"infohash_v2": entry.Manifest.InfoHashV2,
							"infohash_v1": entry.Manifest.InfoHashV1,
							"size_bytes": entry.Manifest.TotalSizeBytes,
							"magnet_uri": entry.Manifest.MagnetURI,
							"has_dht":    entry.DHTRecord != nil,
						})
					}
					fmt.Printf("[HTTP] %s/%s @ %s (via %s)\n", entry.Manifest.RepoType, entry.Manifest.RepoID, entry.Manifest.Revision, winner)
					fmt.Printf("  InfoHash v2: %s\n", entry.Manifest.InfoHashV2)
					if entry.Manifest.InfoHashV1 != "" {
						fmt.Printf("  InfoHash v1: %s\n", entry.Manifest.InfoHashV1)
					}
					fmt.Printf("  Size:        %s\n", formatSeedBytes(entry.Manifest.TotalSizeBytes))
					fmt.Printf("  DHT Pointer: %v\n", entry.DHTRecord != nil)
					fmt.Printf("  Magnet:      %s\n", entry.Manifest.MagnetURI)
					return nil
				}
			}
		}
		if !*asJSON {
			fmt.Fprintf(os.Stderr, "[openface] HTTP gateways unreachable or repo not found; falling back to serverless BEP-44 Mainline DHT...\n")
		}
	}

	// Explicit --nostr (without --dht) queries Nostr NIP-35 relays directly (fail-closed on pubkey + Ed25519 witness).
	if *nostrOnly && !*dhtOnly {
		nres, nerr := resolveViaNostrWithOptions(rctx, *nostrRelays, *nostrPubKey, *repoType, repoID, *subset, trustedKeys, nostrResolveOptions{
			RelayOpts: syndicate.RelayClientOptions{
				AllowInsecureRelay: *allowInsecureRelay,
				Timeout:            *timeout,
				Subset:             *subset,
			},
			AllowNostrWebSeeds: *allowNostrWebSeeds,
		})
		if nerr != nil {
			return nerr
		}
		return printNostrResolvedRepo(nres, *asJSON)
	}

	resolved, err := resolveViaDHT(rctx, *repoType, repoID, *subset, trustedKeys)
	if err != nil {
		// Fallback to Nostr NIP-35 when explicitly enabled or when both --nostr-pubkey and --nostr-relays are configured.
		if *nostrOnly || (strings.TrimSpace(*nostrPubKey) != "" && strings.TrimSpace(*nostrRelays) != "") {
			if !*asJSON {
				fmt.Fprintf(os.Stderr, "[openface] BEP-44 DHT did not resolve (%v); falling back to Nostr NIP-35 relays...\n", err)
			}
			nres, nerr := resolveViaNostrWithOptions(rctx, *nostrRelays, *nostrPubKey, *repoType, repoID, *subset, trustedKeys, nostrResolveOptions{
				RelayOpts: syndicate.RelayClientOptions{
					AllowInsecureRelay: *allowInsecureRelay,
					Timeout:            *timeout,
					Subset:             *subset,
				},
				AllowNostrWebSeeds: *allowNostrWebSeeds,
			})
			if nerr == nil {
				return printNostrResolvedRepo(nres, *asJSON)
			}
			return fmt.Errorf("DHT failed (%v) and Nostr fallback failed: %w", err, nerr)
		}
		return err
	}
	canonName := torrentpack.CanonicalSubsetName(repoID, *subset, resolved.Payload.Revision)
	magnet := resolved.Payload.MagnetURI(canonName)
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"source":           "bep44-dht",
			"witness":          resolved.WitnessLabel,
			"public_key_hex":   resolved.PublicKeyHex,
			"seq":              resolved.Seq,
			"repo_type":        *repoType,
			"repo_id":          repoID,
			"subset":           *subset,
			"revision":         resolved.Payload.Revision,
			"infohash_v2":      resolved.Payload.InfoHashV2,
			"infohash_v1":      resolved.Payload.InfoHashV1,
			"size_bytes":       resolved.Payload.SizeBytes,
			"has_pickle_files": resolved.Payload.HasPickleFiles(),
			"has_python_code":  resolved.Payload.HasPythonCode(),
			"timestamp":        time.Unix(resolved.Payload.Timestamp, 0).UTC().Format(time.RFC3339),
			"magnet_uri":       magnet,
		})
	}
	fmt.Printf("[BEP-44 DHT] %s/%s @ %s (Ed25519 verified: %s, seq=%d)\n",
		*repoType, repoID, resolved.Payload.Revision, resolved.WitnessLabel, resolved.Seq)
	fmt.Printf("  InfoHash v2: %s\n", resolved.Payload.InfoHashV2)
	if resolved.Payload.InfoHashV1 != "" {
		fmt.Printf("  InfoHash v1: %s\n", resolved.Payload.InfoHashV1)
	}
	fmt.Printf("  Size:        %s\n", formatSeedBytes(resolved.Payload.SizeBytes))
	fmt.Printf("  Signed:      %s\n", time.Unix(resolved.Payload.Timestamp, 0).UTC().Format(time.RFC3339))
	if resolved.Payload.HasPickleFiles() || resolved.Payload.HasPythonCode() {
		printSecurityWarnings(repoID, manifest.SecurityAudit{
			HasPickleFiles: resolved.Payload.HasPickleFiles(),
			HasPythonCode:  resolved.Payload.HasPythonCode(),
		}, os.Stderr)
	}
	fmt.Printf("  Magnet:      %s\n", magnet)
	return nil
}

func printNostrResolvedRepo(res *nostrResolvedRepo, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"source":           "nostr-nip35",
			"event_id":         res.Event.ID,
			"nostr_pubkey":     res.NostrPubKey,
			"witness":          res.WitnessLabel,
			"public_key_hex":   res.PublicKeyHex,
			"seq":              res.WitnessRec.Seq,
			"repo_type":        res.RepoType,
			"repo_id":          res.RepoID,
			"subset":           res.Subset,
			"revision":         res.Payload.Revision,
			"infohash_v2":      res.Payload.InfoHashV2,
			"infohash_v1":      res.Payload.InfoHashV1,
			"size_bytes":       res.Payload.SizeBytes,
			"has_pickle_files": res.Payload.HasPickleFiles(),
			"has_python_code":  res.Payload.HasPythonCode(),
			"timestamp":        time.Unix(res.Payload.Timestamp, 0).UTC().Format(time.RFC3339),
			"magnet_uri":       res.MagnetURI,
		})
	}
	fmt.Printf("[NOSTR NIP-35] %s/%s @ %s (BIP-340 %s + Ed25519 verified: %s, seq=%d)\n",
		res.RepoType, res.RepoID, res.Payload.Revision, res.NostrPubKey[:12]+"...", res.WitnessLabel, res.WitnessRec.Seq)
	fmt.Printf("  Event ID:    %s\n", res.Event.ID)
	fmt.Printf("  InfoHash v2: %s\n", res.Payload.InfoHashV2)
	if res.Payload.InfoHashV1 != "" {
		fmt.Printf("  InfoHash v1: %s\n", res.Payload.InfoHashV1)
	}
	fmt.Printf("  Size:        %s\n", formatSeedBytes(res.Payload.SizeBytes))
	fmt.Printf("  Signed:      %s\n", time.Unix(res.Payload.Timestamp, 0).UTC().Format(time.RFC3339))
	if res.Payload.HasPickleFiles() || res.Payload.HasPythonCode() {
		printSecurityWarnings(res.RepoID, manifest.SecurityAudit{
			HasPickleFiles: res.Payload.HasPickleFiles(),
			HasPythonCode:  res.Payload.HasPythonCode(),
		}, os.Stderr)
	}
	fmt.Printf("  Magnet:      %s\n", res.MagnetURI)
	return nil
}

func resolveViaDHT(ctx context.Context, repoType, repoID, subset string, trustedKeys map[string]bool) (*dhtkeep.ResolvedRepo, error) {
	srv, err := dhtkeep.StartServer(ctx, ":0", nil)
	if err != nil {
		return nil, err
	}
	defer srv.Close()
	return dhtkeep.ResolveRepo(ctx, srv, repoType, repoID, subset, trustedKeys)
}

func resolveDNSBootstrap(
	ctx context.Context,
	domain string,
	trustedKeys map[string]bool,
	opts syndicate.DNSLookupOptions,
	asJSON bool,
	out io.Writer,
) (*syndicate.DNSBootstrapRecord, error) {
	if out == nil {
		out = os.Stdout
	}
	rec, err := syndicate.LookupDNSBootstrap(ctx, domain, opts)
	if err != nil {
		return nil, err
	}
	pinnedKeys, unpinnedKeys, classErr := syndicate.ClassifyBootstrapWitnesses(rec, trustedKeys)
	if classErr != nil {
		return nil, fmt.Errorf("SECURITY: DNS bootstrap witness verification failed for %s: %w", domain, classErr)
	}
	verifyErr := syndicate.VerifyBootstrapAgainstPinnedWitnesses(rec, trustedKeys)
	allPinned := verifyErr == nil && len(pinnedKeys) > 0 && len(unpinnedKeys) == 0

	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		payload := map[string]any{
			"source":                      "dns-txt",
			"domain":                      domain,
			"pinned_verified":             allPinned,
			"has_unpinned_witnesses":      len(unpinnedKeys) > 0,
			"version":                     rec.Version,
			"witness_fingerprints":        rec.WitnessFingerprints,
			"pinned_witness_fingerprints": pinnedKeys,
			"mirrors":                     rec.Mirrors,
			"catalog_infohash_v2":         rec.CatalogInfoHashV2,
			"catalog_dht_pubkey":          rec.CatalogDHTPubKey,
			"updated_at":                  rec.UpdatedAt,
		}
		if len(unpinnedKeys) > 0 {
			payload["unpinned_witness_fingerprints"] = unpinnedKeys
		}
		if verifyErr != nil {
			payload["error"] = verifyErr.Error()
			_ = enc.Encode(payload)
			return nil, fmt.Errorf("SECURITY: DNS bootstrap witness verification failed for %s (pinned=%d unpinned=%d): %w",
				domain, len(pinnedKeys), len(unpinnedKeys), verifyErr)
		}
		return rec, enc.Encode(payload)
	}
	cleanDomain := strings.TrimPrefix(strings.TrimSpace(domain), "_openface.")
	if verifyErr != nil {
		fmt.Fprintf(out, "[FAIL] [DNS TXT] _openface.%s (v=%s, %d pinned, %d unpinned witness key(s))\n",
			cleanDomain, rec.Version, len(pinnedKeys), len(unpinnedKeys))
		if len(pinnedKeys) > 0 {
			fmt.Fprintf(out, "  Pinned     : %s\n", strings.Join(pinnedKeys, ", "))
		}
		if len(unpinnedKeys) > 0 {
			fmt.Fprintf(out, "  Unpinned   : %s (not in local trusted witness set)\n", strings.Join(unpinnedKeys, ", "))
		}
		return nil, fmt.Errorf("SECURITY: DNS bootstrap witness verification failed for %s (pinned=%d unpinned=%d): %w",
			domain, len(pinnedKeys), len(unpinnedKeys), verifyErr)
	}
	fmt.Fprintf(out, "[DNS TXT] _openface.%s (v=%s, pinned Ed25519 witness verified)\n", cleanDomain, rec.Version)
	fmt.Fprintf(out, "  Witnesses  : %s\n", strings.Join(pinnedKeys, ", "))
	if len(rec.Mirrors) > 0 {
		fmt.Fprintf(out, "  Mirrors    : %s\n", strings.Join(rec.Mirrors, ", "))
	}
	if rec.CatalogInfoHashV2 != "" {
		fmt.Fprintf(out, "  Catalog V2 : %s\n", rec.CatalogInfoHashV2)
	}
	if rec.CatalogDHTPubKey != "" {
		fmt.Fprintf(out, "  DHT PubKey : %s\n", rec.CatalogDHTPubKey)
	}
	if rec.UpdatedAt > 0 {
		fmt.Fprintf(out, "  Updated    : %s\n", time.Unix(rec.UpdatedAt, 0).UTC().Format(time.RFC3339))
	}
	return rec, nil
}

func resolveIPNSCatalog(
	ctx context.Context,
	gatewayURL, ipnsName, repoType, repoID, subset string,
	trustedKeys map[string]bool,
	opts syndicate.IPNSOptions,
	asJSON bool,
	out io.Writer,
) ([]catalog.Entry, error) {
	if out == nil {
		out = os.Stdout
	}
	entries, rejected, err := syndicate.FetchCatalogFromIPNS(ctx, gatewayURL, ipnsName, trustedKeys, opts)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(repoID) != "" {
		var matched *catalog.Entry
		for i := range entries {
			e := entries[i]
			if strings.EqualFold(e.Manifest.RepoID, repoID) &&
				(e.Manifest.RepoType == "" || strings.EqualFold(e.Manifest.RepoType, repoType)) &&
				strings.EqualFold(strings.TrimSpace(e.Manifest.Subset), strings.TrimSpace(subset)) {
				cp := e
				matched = &cp
				break
			}
		}
		if matched == nil {
			return entries, fmt.Errorf("ipns: %s/%s not found in verified catalog (%d entries verified)", repoType, repoID, len(entries))
		}
		if asJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return entries, enc.Encode(map[string]any{
				"source":           "ipns",
				"gateway":          gatewayURL,
				"ipns_name":        ipnsName,
				"verified_entries": len(entries),
				"rejected_entries": rejected,
				"repo_type":        matched.Manifest.RepoType,
				"repo_id":          matched.Manifest.RepoID,
				"subset":           matched.Manifest.Subset,
				"revision":         matched.Manifest.Revision,
				"infohash_v2":      matched.Manifest.InfoHashV2,
				"infohash_v1":      matched.Manifest.InfoHashV1,
				"size_bytes":       matched.Manifest.TotalSizeBytes,
				"magnet_uri":       matched.Manifest.MagnetURI,
			})
		}
		fmt.Fprintf(out, "[IPNS] %s/%s @ %s (Ed25519 verified via %s)\n", matched.Manifest.RepoType, matched.Manifest.RepoID, matched.Manifest.Revision, ipnsName)
		fmt.Fprintf(out, "  InfoHash v2: %s\n", matched.Manifest.InfoHashV2)
		if matched.Manifest.InfoHashV1 != "" {
			fmt.Fprintf(out, "  InfoHash v1: %s\n", matched.Manifest.InfoHashV1)
		}
		fmt.Fprintf(out, "  Size:        %s\n", formatSeedBytes(matched.Manifest.TotalSizeBytes))
		fmt.Fprintf(out, "  Magnet:      %s\n", matched.Manifest.MagnetURI)
		return entries, nil
	}

	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return entries, enc.Encode(map[string]any{
			"source":           "ipns",
			"gateway":          gatewayURL,
			"ipns_name":        ipnsName,
			"verified_entries": len(entries),
			"rejected_entries": rejected,
		})
	}
	fmt.Fprintf(out, "[IPNS] Verified catalog snapshot from %s (%s)\n", ipnsName, gatewayURL)
	fmt.Fprintf(out, "  Entries    : %d Ed25519-v2 verified (%d rejected)\n", len(entries), rejected)
	return entries, nil
}

// cmdDHTBackfill signs pre-signed BEP-44 DHT envelopes locally using an offline witness key
// and uploads them via POST /api/v1/dht/records so mirrors and seeders can refresh Mainline DHT
// with zero private keys on any server.
func cmdDHTBackfill(args []string) error {
	fs := flag.NewFlagSet("dht-backfill", flag.ExitOnError)
	apiURL := fs.String("api", "https://openface.co", "OpenFace primary catalog API URL")
	publishToken := fs.String("publish-token", os.Getenv("OPENFACE_PUBLISH_TOKEN"), "Bearer publish token")
	signKeyPath := fs.String("sign-key", os.Getenv("OPENFACE_SIGN_KEY"), "Local Ed25519 witness private key file (hex)")
	forceAll := fs.Bool("force", false, "Re-sign entries that already carry a dht_record")
	dryRun := fs.Bool("dry-run", false, "Show how many entries would be signed without posting")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex)")
	allowUnverified := fs.Bool("allow-unverified", false, "Allow reading catalog snapshots without trusted Ed25519 witness signatures (unsafe)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	if strings.TrimSpace(*signKeyPath) == "" {
		return fmt.Errorf("--sign-key is required")
	}
	priv, err := loadPrivateKeyHex(*signKeyPath)
	if err != nil {
		return err
	}
	if !*dryRun && strings.TrimSpace(*publishToken) == "" {
		return fmt.Errorf("--publish-token (or OPENFACE_PUBLISH_TOKEN) is required")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	apiBase := strings.TrimRight(strings.TrimSpace(*apiURL), "/")
	entries, _, err := snapshotcache.Load(ctx, snapshotcache.Options{
		APIURL:              apiBase,
		ForceRefresh:        true,
		TrustedWitnessesCSV: *trustedWitnesses,
		AllowUnverified:     *allowUnverified,
	})
	if err != nil {
		return err
	}

	type batchItem struct {
		RepoType  string          `json:"repo_type"`
		RepoID    string          `json:"repo_id"`
		Subset    string          `json:"subset,omitempty"`
		DHTRecord *dhtkeep.Record `json:"dht_record"`
	}
	var batch []batchItem
	skipped, failed := 0, 0
	for _, e := range entries {
		if !e.HasTorrentBlob || !isValidHex64(e.Manifest.InfoHashV2) {
			continue
		}
		if e.DHTRecord != nil && !*forceAll {
			skipped++
			continue
		}
		seq := time.Now().UTC().Unix()
		if e.DHTRecord != nil && e.DHTRecord.Seq >= seq {
			seq = e.DHTRecord.Seq + 1
		}
		rec, serr := dhtkeep.SignManifest(e.Manifest, priv, seq)
		if serr != nil {
			failed++
			fmt.Fprintf(os.Stderr, "  [skip] %s: %v\n", e.Manifest.RepoID, serr)
			continue
		}
		batch = append(batch, batchItem{
			RepoType:  e.Manifest.RepoType,
			RepoID:    e.Manifest.RepoID,
			Subset:    e.Manifest.Subset,
			DHTRecord: rec,
		})
	}
	if *dryRun {
		fmt.Printf("[OK] dht-backfill dry-run (would_sign=%d skipped=%d failed=%d)\n", len(batch), skipped, failed)
		return nil
	}

	client := &http.Client{Timeout: 30 * time.Second}
	signed := 0
	const chunkSize = 100
	for start := 0; start < len(batch); start += chunkSize {
		end := start + chunkSize
		if end > len(batch) {
			end = len(batch)
		}
		chunk := batch[start:end]
		body, _ := json.Marshal(map[string]any{"records": chunk})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiBase+"/api/v1/dht/records", bytes.NewReader(body))
		if err != nil {
			failed += len(chunk)
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+*publishToken)
		resp, err := client.Do(req)
		if err != nil {
			failed += len(chunk)
			fmt.Fprintf(os.Stderr, "  [err] batch %d..%d: %v\n", start+1, end, err)
			continue
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			failed += len(chunk)
			fmt.Fprintf(os.Stderr, "  [HTTP %d] batch %d..%d: %s\n", resp.StatusCode, start+1, end, strings.TrimSpace(string(respBody)))
			continue
		}
		var out struct {
			Applied int      `json:"applied"`
			Errors  []string `json:"errors"`
		}
		if json.Unmarshal(respBody, &out) == nil && out.Applied > 0 {
			signed += out.Applied
			failed += len(out.Errors)
		} else {
			signed += len(chunk)
		}
	}
	fmt.Printf("[OK] dht-backfill complete (signed=%d skipped=%d failed=%d)\n", signed, skipped, failed)
	return nil
}
