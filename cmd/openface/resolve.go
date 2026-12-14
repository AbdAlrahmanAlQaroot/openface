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

func cmdResolve(args []string) error {
	fs := flag.NewFlagSet("resolve", flag.ExitOnError)
	repoType := fs.String("type", "model", "model or dataset")
	subset := fs.String("subset", "", "Optional v0.2 archive subset label (e.g. eng_Latn)")
	var apiURL string
	fs.StringVar(&apiURL, "api", "https://openface.co", "OpenFace catalog API URL (skipped when --dht or --nostr is set)")
	fs.StringVar(&apiURL, "catalog", "https://openface.co", "Alias for --api")
	dhtOnly := fs.Bool("dht", false, "Resolve strictly via serverless Mainline BitTorrent DHT (BEP-44 Ed25519 mutable items, zero HTTP/DNS)")
	nostrOnly := fs.Bool("nostr", false, "Resolve via Nostr NIP-35 (kind:2003) relays with dual BIP-340 + Ed25519 witness verification (zero HTTP gateways)")
	nostrRelays := fs.String("nostr-relays", os.Getenv("OPENFACE_NOSTR_RELAYS"), "Comma-separated wss:// Nostr relay URLs for --nostr or automatic fallback")
	nostrPubKey := fs.String("nostr-pubkey", os.Getenv("OPENFACE_NOSTR_PUBKEY"), "Trusted 64-char hex or npub1... Nostr public key (required for Nostr resolution; fail-closed)")
	allowNostrWebSeeds := fs.Bool("allow-nostr-webseeds", false, "Allow un-witnessed third-party WebSeed URLs advertised in Nostr tags (disabled by default)")
	allowInsecureRelay := fs.Bool("allow-insecure-relay", false, "Allow ws:// or loopback Nostr relays (local dev/testing only)")
	timeout := fs.Duration("timeout", 20*time.Second, "Timeout for DHT/Nostr/HTTP resolution")
	asJSON := fs.Bool("json", false, "Output resolved pointer as JSON")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex)")
	allowUnverified := fs.Bool("allow-unverified", false, "Allow resolving catalog manifests without a trusted Ed25519 witness signature (unsafe)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return fmt.Errorf("usage: openface resolve <org/repo> [--type model|dataset] [--subset ...] [--dht] [--nostr] [--json]")
	}
	repoID := strings.TrimSpace(fs.Arg(0))
	if err := validateRepoID(repoID); err != nil {
		return err
	}
	if strings.TrimSpace(*trustedWitnesses) != "" {
		if _, err := manifest.ParseTrustedWitnessKeysStrict(*trustedWitnesses); err != nil {
			return fmt.Errorf("invalid --trusted-witnesses: %w", err)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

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

	trustedKeys, _ := manifest.ResolveTrustedWitnessKeys(apiURL, *trustedWitnesses)
	if len(trustedKeys) == 0 {
		trustedKeys = manifest.DefaultTrustedWitnessSet()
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
