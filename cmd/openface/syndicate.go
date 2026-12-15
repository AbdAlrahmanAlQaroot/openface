package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
	"github.com/openface-ai/openface/pkg/snapshotcache"
	"github.com/openface-ai/openface/pkg/syndicate"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

func cmdSyndicate(args []string) error {
	if len(args) == 0 {
		printSyndicateUsage()
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "nostr":
		return cmdSyndicateNostr(args[1:])
	case "catalog-torrent":
		return cmdSyndicateCatalogTorrent(args[1:])
	case "git-mirror":
		return cmdSyndicateGitMirror(args[1:])
	case "dns-txt":
		return cmdSyndicateDNSTXT(args[1:])
	case "ipns-bundle":
		return cmdSyndicateIPNSBundle(args[1:])
	case "bluesky":
		return cmdSyndicateBluesky(args[1:])
	case "-h", "--help", "help":
		printSyndicateUsage()
		return nil
	default:
		return fmt.Errorf("unknown syndicate subcommand %q (expected: nostr, catalog-torrent, git-mirror, dns-txt, ipns-bundle, bluesky)", args[0])
	}
}

func printSyndicateUsage() {
	fmt.Print(`openface syndicate — Protocol-agnostic archive syndication (zero private keys on servers)

Usage:
  openface syndicate nostr [flags]            Sign & broadcast NIP-35 (kind:2003) archive events
  openface syndicate catalog-torrent [flags]  Pack catalog.jsonl.gz into Hybrid BEP-52 .torrent + BEP-44 DHT pointer
  openface syndicate git-mirror [flags]       Export deterministic GitHub/Codeberg/Radicle catalog mirror
  openface syndicate dns-txt [flags]          Generate RFC 1035 _openface.<domain> DNSSEC TXT bootstrap records
  openface syndicate ipns-bundle [flags]      Export ipfs add -r / IPNS catalog bundle + SHA256SUMS.txt
  openface syndicate bluesky [flags]          Publish Tier-0 / RESCUED announcements to Bluesky (ATProto)

Examples:
  openface syndicate nostr --api https://openface.co --sign-key ~/.openface/nostr.key --relays wss://relay.damus.io
  openface syndicate catalog-torrent --api https://openface.co --sign-key ~/.openface/witness.key --out ./catalog-torrent
  openface syndicate git-mirror --api https://openface.co --out ./openface-catalog-mirror
  openface syndicate dns-txt --api https://openface.co --domain openface.co
  openface syndicate ipns-bundle --api https://openface.co --out ./ipns-bundle
  openface syndicate bluesky --api https://openface.co --handle openface.co --app-password-env OPENFACE_BLUESKY_APP_PASSWORD

Run "openface syndicate <subcommand> -h" for all flags.
`)
}

type syndicateNostrOptions struct {
	APIURL              string
	SignKeyInput        string
	RelaysCSV           string
	PublishAPI          string
	PublishToken        string
	DedupFile           string
	CacheDir            string
	Tier                int
	OfficialOnly        bool
	DryRun              bool
	Limit               int
	AllowInsecureRelay  bool
	TrustedWitnessesCSV string
	AllowUnverified     bool
	Now                 time.Time
	HTTPClient          *http.Client
}

type syndicateNostrSummary struct {
	PubKeyHex      string
	Npub           string
	Signed         int
	PublishedAPI   int
	PublishedRelay int
	Skipped        int
	Failed         int
	Events         []*syndicate.NostrEvent
}

func cmdSyndicateNostr(args []string) error {
	fs := flag.NewFlagSet("syndicate nostr", flag.ExitOnError)
	apiURL := fs.String("api", "https://openface.co", "OpenFace catalog API URL to read verified entries from")
	signKey := fs.String("sign-key", os.Getenv("OPENFACE_NOSTR_SIGN_KEY"), "Local Nostr private key file path, 64-char hex, or nsec1... (never leaves this machine)")
	relaysCSV := fs.String("relays", os.Getenv("OPENFACE_NOSTR_RELAYS"), "Comma-separated wss:// Nostr relay URLs to publish signed NIP-35 events to")
	publishAPI := fs.String("publish-api", "", "Optional OpenFace gateway base URL to upload pre-signed events via POST /api/v1/nostr/events")
	publishToken := fs.String("publish-token", os.Getenv("OPENFACE_PUBLISH_TOKEN"), "Bearer publish token for --publish-api")
	dedupFile := fs.String("dedup-file", filepath.Join(defaultOpenFaceHome(), "nostr_broadcast_dedup.json"), "JSON deduplication state file preventing duplicate relay/API broadcasts across restarts")
	tier := fs.Int("tier", -1, "Optional tier filter (0, 1, or 2; -1 for all tiers)")
	official := fs.Bool("official", false, "Only syndicate repositories from allowlisted official organizations")
	dryRun := fs.Bool("dry-run", false, "Build, sign, and verify NIP-35 events locally without publishing to relays or --publish-api")
	limit := fs.Int("limit", 0, "Maximum number of verified entries to syndicate (0 = all)")
	allowInsecureRelay := fs.Bool("allow-insecure-relay", false, "Allow ws:// or loopback Nostr relays (for local development/testing only)")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys overriding built-in pins")
	allowUnverified := fs.Bool("allow-unverified", false, "Allow reading catalog snapshots without trusted Ed25519 witness signatures (unsafe)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	res, err := runSyndicateNostr(ctx, syndicateNostrOptions{
		APIURL:              *apiURL,
		SignKeyInput:        *signKey,
		RelaysCSV:           *relaysCSV,
		PublishAPI:          *publishAPI,
		PublishToken:        *publishToken,
		DedupFile:           *dedupFile,
		Tier:                *tier,
		OfficialOnly:        *official,
		DryRun:              *dryRun,
		Limit:               *limit,
		AllowInsecureRelay:  *allowInsecureRelay,
		TrustedWitnessesCSV: *trustedWitnesses,
		AllowUnverified:     *allowUnverified,
	})
	if err != nil {
		return err
	}

	if *dryRun {
		fmt.Printf("[OK] syndicate nostr dry-run (pubkey=%s npub=%s signed=%d)\n", res.PubKeyHex, res.Npub, res.Signed)
		return nil
	}
	fmt.Printf("[OK] syndicate nostr complete (pubkey=%s signed=%d api_published=%d relay_published=%d skipped=%d failed=%d)\n",
		res.PubKeyHex[:12]+"...", res.Signed, res.PublishedAPI, res.PublishedRelay, res.Skipped, res.Failed)
	return nil
}

func runSyndicateNostr(ctx context.Context, opts syndicateNostrOptions) (*syndicateNostrSummary, error) {
	privKeyInput, pubHex, err := loadNostrPrivateKeyInput(opts.SignKeyInput)
	if err != nil {
		return nil, err
	}
	npub, err := syndicate.EncodeNpub(pubHex)
	if err != nil {
		return nil, err
	}

	relays, err := parseNostrRelayList(opts.RelaysCSV, opts.AllowInsecureRelay)
	if err != nil {
		return nil, err
	}
	publishAPI := strings.TrimRight(strings.TrimSpace(opts.PublishAPI), "/")
	publishToken := strings.TrimSpace(opts.PublishToken)
	if publishAPI != "" {
		if err := validatePublishAPIURL(publishAPI, opts.AllowInsecureRelay); err != nil {
			return nil, err
		}
		if !opts.DryRun && publishToken == "" {
			return nil, errors.New("--publish-token (or OPENFACE_PUBLISH_TOKEN) is required when using --publish-api")
		}
	}
	if !opts.DryRun && len(relays) == 0 && publishAPI == "" {
		return nil, errors.New("specify --relays, --publish-api, or --dry-run")
	}

	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIURL), "/")
	if apiBase == "" {
		apiBase = "https://openface.co"
	}

	httpClient := opts.HTTPClient
	if httpClient == nil {
		tr := fastfetch.NewSafeTransport(opts.AllowInsecureRelay, 4)
		defer tr.CloseIdleConnections()
		httpClient = &http.Client{
			Transport:     tr,
			Timeout:       30 * time.Second,
			CheckRedirect: fastfetch.SafeCheckRedirect,
		}
	}

	entries, _, err := snapshotcache.Load(ctx, snapshotcache.Options{
		APIURL:              apiBase,
		CacheDir:            opts.CacheDir,
		ForceRefresh:        true,
		TrustedWitnessesCSV: opts.TrustedWitnessesCSV,
		AllowUnverified:     opts.AllowUnverified,
		Client:              httpClient,
	})
	if err != nil {
		return nil, fmt.Errorf("load catalog snapshot from %s: %w", apiBase, err)
	}

	selected := make([]catalog.Entry, 0, len(entries))
	skippedMissingDHT := 0
	for _, e := range entries {
		if !e.HasTorrentBlob || !isValidHex64(e.Manifest.InfoHashV2) {
			continue
		}
		// Gateways with --trusted-witnesses validate every event in a batch atomically via
		// VerifyNIP35Witness, which requires an Ed25519-signed DHTRecord. Skip entries lacking
		// DHTRecord upfront unless --allow-unverified is set so one unwitnessed entry never
		// aborts a 100-event batch with HTTP 403.
		if publishAPI != "" && !opts.AllowUnverified && e.DHTRecord == nil {
			skippedMissingDHT++
			continue
		}
		if opts.Tier >= 0 && e.Manifest.Tier != opts.Tier {
			continue
		}
		if opts.OfficialOnly && !(e.VerifiedOrg || catalog.IsOfficialOrg(e.Manifest.RepoID)) {
			continue
		}
		selected = append(selected, e)
	}
	if skippedMissingDHT > 0 {
		fmt.Fprintf(os.Stderr, "[openface] skipped %d catalog entry(ies) without Ed25519 DHTRecord (run dht-backfill first or pass --allow-unverified)\n", skippedMissingDHT)
	}
	sort.Slice(selected, func(i, j int) bool {
		if selected[i].Manifest.Tier != selected[j].Manifest.Tier {
			return selected[i].Manifest.Tier < selected[j].Manifest.Tier
		}
		if !selected[i].UpdatedAt.Equal(selected[j].UpdatedAt) {
			return selected[i].UpdatedAt.After(selected[j].UpdatedAt)
		}
		if selected[i].Manifest.RepoID != selected[j].Manifest.RepoID {
			return selected[i].Manifest.RepoID < selected[j].Manifest.RepoID
		}
		return selected[i].Manifest.Subset < selected[j].Manifest.Subset
	})
	if opts.Limit > 0 && len(selected) > opts.Limit {
		selected = selected[:opts.Limit]
	}

	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	summary := &syndicateNostrSummary{
		PubKeyHex: pubHex,
		Npub:      npub,
	}
	signedEvents := make([]*syndicate.NostrEvent, 0, len(selected))
	for _, e := range selected {
		ev, berr := syndicate.BuildNIP35Event(e, apiBase, privKeyInput, now)
		if berr != nil {
			summary.Failed++
			fmt.Fprintf(os.Stderr, "  [skip] %s: %v\n", e.Manifest.RepoID, berr)
			continue
		}
		if verr := syndicate.VerifyEvent(ev); verr != nil {
			summary.Failed++
			fmt.Fprintf(os.Stderr, "  [skip] %s: local self-verification failed: %v\n", e.Manifest.RepoID, verr)
			continue
		}
		signedEvents = append(signedEvents, ev)
		summary.Signed++
	}
	summary.Events = signedEvents
	if opts.DryRun || len(signedEvents) == 0 {
		return summary, nil
	}

	deduper, err := syndicate.NewBroadcastDeduper(opts.DedupFile)
	if err != nil {
		return nil, fmt.Errorf("open broadcast deduper %s: %w", opts.DedupFile, err)
	}
	defer func() {
		if ferr := deduper.Flush(); ferr != nil {
			fmt.Fprintf(os.Stderr, "  [warn] deduper flush: %v\n", ferr)
		}
	}()

	// 1. Optional push to OpenFace gateway POST /api/v1/nostr/events in batches of up to 100.
	if publishAPI != "" {
		apiTargetKey := "api:" + publishAPI
		pending := make([]*syndicate.NostrEvent, 0, len(signedEvents))
		for _, ev := range signedEvents {
			repoID, rev, ih2 := syndicate.ExtractEventDedupTuple(ev)
			if deduper.Has(repoID, rev, ih2, apiTargetKey) {
				summary.Skipped++
				continue
			}
			pending = append(pending, ev)
		}
		const batchSize = 100
		for start := 0; start < len(pending); start += batchSize {
			if ctx.Err() != nil {
				return summary, ctx.Err()
			}
			end := start + batchSize
			if end > len(pending) {
				end = len(pending)
			}
			chunk := pending[start:end]
			if perr := postNostrEventsBatch(ctx, httpClient, publishAPI, publishToken, chunk); perr != nil {
				summary.Failed += len(chunk)
				fmt.Fprintf(os.Stderr, "  [api-err] %s batch %d..%d: %v\n", publishAPI, start+1, end, perr)
				continue
			}
			for _, ev := range chunk {
				repoID, rev, ih2 := syndicate.ExtractEventDedupTuple(ev)
				deduper.MarkDeferred(repoID, rev, ih2, apiTargetKey, ev.ID)
				summary.PublishedAPI++
			}
			if ferr := deduper.Flush(); ferr != nil {
				fmt.Fprintf(os.Stderr, "  [warn] deduper flush: %v\n", ferr)
			}
		}
	}

	// 2. Optional direct push to configured wss:// Nostr relays using 1 persistent WebSocket per relay.
	if len(relays) > 0 {
		relayOpts := syndicate.RelayClientOptions{
			AllowInsecureRelay: opts.AllowInsecureRelay,
		}
		publishers := make(map[string]*syndicate.RelayPublisher, len(relays))
		defer func() {
			for _, pub := range publishers {
				_ = pub.Close()
			}
		}()
		for _, relay := range relays {
			pub, perr := syndicate.NewRelayPublisher(relay, relayOpts)
			if perr != nil {
				return summary, fmt.Errorf("init relay publisher %s: %w", relay, perr)
			}
			publishers[relay] = pub
		}

		const maxConsecutiveRelayErrs = 3
		rateLimited := make(map[string]bool, len(relays))
		consecutiveErrs := make(map[string]int, len(relays))
		for _, ev := range signedEvents {
			if ctx.Err() != nil {
				return summary, ctx.Err()
			}
			repoID, rev, ih2 := syndicate.ExtractEventDedupTuple(ev)
			for _, relay := range relays {
				if ctx.Err() != nil {
					return summary, ctx.Err()
				}
				if rateLimited[relay] || consecutiveErrs[relay] >= maxConsecutiveRelayErrs {
					summary.Skipped++
					continue
				}
				if deduper.Has(repoID, rev, ih2, relay) {
					summary.Skipped++
					continue
				}
				res, perr := publishers[relay].Publish(ctx, ev)
				if perr == nil && res != nil && res.Accepted {
					consecutiveErrs[relay] = 0
					summary.PublishedRelay++
					deduper.MarkDeferred(repoID, rev, ih2, relay, ev.ID)
				} else if res != nil && res.Duplicate {
					consecutiveErrs[relay] = 0
					summary.Skipped++
					deduper.MarkDeferred(repoID, rev, ih2, relay, ev.ID)
				} else {
					summary.Failed++
					if errors.Is(perr, syndicate.ErrRelayRateLimited) {
						rateLimited[relay] = true
						_ = publishers[relay].Close()
						fmt.Fprintf(os.Stderr, "  [rate-limit] %s: backing off for remainder of run\n", relay)
					} else {
						consecutiveErrs[relay]++
						fmt.Fprintf(os.Stderr, "  [relay-err] %s (%s): %v\n", relay, repoID, perr)
						if consecutiveErrs[relay] >= maxConsecutiveRelayErrs {
							_ = publishers[relay].Close()
							fmt.Fprintf(os.Stderr, "  [relay-skip] %s: skipping for remainder of run after %d consecutive errors\n", relay, consecutiveErrs[relay])
						}
					}
				}
			}
		}
	}

	return summary, nil
}

func postNostrEventsBatch(ctx context.Context, client *http.Client, apiBase, publishToken string, events []*syndicate.NostrEvent) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(events); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiBase+"/api/v1/nostr/events", bytes.NewReader(buf.Bytes()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+publishToken)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func loadNostrPrivateKeyInput(raw string) (string, string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", errors.New("--sign-key (or OPENFACE_NOSTR_SIGN_KEY) is required")
	}
	if fi, err := os.Stat(s); err == nil && !fi.IsDir() {
		data, rerr := os.ReadFile(s)
		if rerr != nil {
			return "", "", fmt.Errorf("read nostr sign key %s: %w", s, rerr)
		}
		s = strings.TrimSpace(string(data))
	}
	_, pubHex, err := syndicate.ParsePrivateKey(s)
	if err != nil {
		return "", "", fmt.Errorf("invalid Nostr private key: %w", err)
	}
	return s, pubHex, nil
}

func parseNostrRelayList(csv string, allowInsecure bool) ([]string, error) {
	var out []string
	seen := make(map[string]bool)
	for _, raw := range strings.Split(csv, ",") {
		r := strings.TrimSpace(raw)
		if r == "" {
			continue
		}
		if _, err := syndicate.ValidateRelayURL(r, allowInsecure); err != nil {
			return nil, err
		}
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out, nil
}

func validatePublishAPIURL(raw string, allowInsecure bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid --publish-api URL %q", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	if allowInsecure {
		if scheme != "http" && scheme != "https" {
			return fmt.Errorf("unsupported --publish-api scheme %q", u.Scheme)
		}
		return nil
	}
	if scheme != "https" {
		return fmt.Errorf("refusing non-HTTPS --publish-api URL %q (pass --allow-insecure-relay for local dev)", raw)
	}
	return nil
}

// nostrResolvedRepo is the dual-verified result of a fail-closed Nostr NIP-35 lookup:
// BOTH the BIP-340 Schnorr signature (from an explicitly configured Nostr pubkey) AND
// the embedded Ed25519 BEP-44 witness record (against pinned OpenFace witness keys) passed.
type nostrResolvedRepo struct {
	Event        *syndicate.NostrEvent
	WitnessRec   *dhtkeep.Record
	Payload      dhtkeep.Payload
	WitnessLabel string
	PublicKeyHex string
	NostrPubKey  string
	RepoType     string
	RepoID       string
	Subset       string
	Trackers     []string
	WebSeeds     []string
	MagnetURI    string
}

type nostrResolveOptions struct {
	RelayOpts          syndicate.RelayClientOptions
	AllowNostrWebSeeds bool
}

// resolveViaNostr queries configured Nostr relays for NIP-35 (kind:2003) announcements
// authored strictly by nostrPubKeyRaw, and enforces BOTH BIP-340 Schnorr verification AND
// Ed25519 BEP-44 openface_witness verification against trustedWitnessKeys (fail-closed).
// By default, un-witnessed third-party WebSeeds from Nostr tags are dropped.
func resolveViaNostr(
	ctx context.Context,
	relaysCSV string,
	nostrPubKeyRaw string,
	repoType string,
	repoID string,
	subset string,
	trustedWitnessKeys map[string]bool,
	opts syndicate.RelayClientOptions,
) (*nostrResolvedRepo, error) {
	return resolveViaNostrWithOptions(ctx, relaysCSV, nostrPubKeyRaw, repoType, repoID, subset, trustedWitnessKeys, nostrResolveOptions{
		RelayOpts: opts,
	})
}

func resolveViaNostrWithOptions(
	ctx context.Context,
	relaysCSV string,
	nostrPubKeyRaw string,
	repoType string,
	repoID string,
	subset string,
	trustedWitnessKeys map[string]bool,
	opts nostrResolveOptions,
) (*nostrResolvedRepo, error) {
	if strings.TrimSpace(nostrPubKeyRaw) == "" {
		return nil, errors.New("nostr resolution requires --nostr-pubkey (or OPENFACE_NOSTR_PUBKEY); refusing untrusted arbitrary pubkeys")
	}
	nostrPubHex, err := syndicate.ParsePublicKey(nostrPubKeyRaw)
	if err != nil {
		return nil, fmt.Errorf("invalid --nostr-pubkey: %w", err)
	}
	relays, err := parseNostrRelayList(relaysCSV, opts.RelayOpts.AllowInsecureRelay)
	if err != nil {
		return nil, fmt.Errorf("invalid --nostr-relays: %w", err)
	}
	if len(relays) == 0 {
		return nil, errors.New("nostr resolution requires --nostr-relays (or OPENFACE_NOSTR_RELAYS)")
	}
	if len(manifest.PreparseTrustedKeys(trustedWitnessKeys)) == 0 {
		return nil, errors.New("nostr resolution requires at least one pinned/trusted Ed25519 witness key (fail-closed)")
	}

	relayOpts := opts.RelayOpts
	if strings.TrimSpace(relayOpts.Subset) == "" {
		relayOpts.Subset = strings.TrimSpace(subset)
	}
	events, err := syndicate.QueryNIP35FromRelays(ctx, relays, []string{nostrPubHex}, repoType, repoID, relayOpts)
	if err != nil {
		return nil, fmt.Errorf("nostr relay query failed: %w", err)
	}

	best, rejectedWitness := selectBestNostrCandidate(events, nostrPubHex, repoType, repoID, subset, trustedWitnessKeys, opts.AllowNostrWebSeeds)
	if best == nil {
		if rejectedWitness > 0 {
			return nil, fmt.Errorf("nostr: rejected %d NIP-35 event(s) for %s/%s failing dual BIP-340 + Ed25519 witness verification",
				rejectedWitness, repoType, repoID)
		}
		return nil, fmt.Errorf("nostr: no dual-verified NIP-35 event found on relays for %s/%s", repoType, repoID)
	}
	return best, nil
}

// isBetterNostrCandidate ranks candidates primarily by Ed25519-signed WitnessRec.Seq,
// using Nostr Event.CreatedAt strictly as a tie-breaker when Seq is equal so a
// compromised Nostr key cannot roll back a newer Ed25519 witness record.
func isBetterNostrCandidate(cand, best *nostrResolvedRepo) bool {
	if cand == nil {
		return false
	}
	if best == nil {
		return true
	}
	if cand.WitnessRec.Seq != best.WitnessRec.Seq {
		return cand.WitnessRec.Seq > best.WitnessRec.Seq
	}
	return cand.Event.CreatedAt > best.Event.CreatedAt
}

func selectBestNostrCandidate(
	events []*syndicate.NostrEvent,
	nostrPubHex string,
	repoType string,
	repoID string,
	subset string,
	trustedWitnessKeys map[string]bool,
	allowNostrWebSeeds bool,
) (*nostrResolvedRepo, int) {
	wantSubset := strings.TrimSpace(subset)
	var best *nostrResolvedRepo
	var rejectedWitness int
	for _, ev := range events {
		if ev == nil || !strings.EqualFold(strings.TrimSpace(ev.PubKey), nostrPubHex) {
			rejectedWitness++
			continue
		}
		gotSubset, hasSubset := extractEventSubset(ev)
		if hasSubset && !strings.EqualFold(gotSubset, wantSubset) {
			continue
		}
		if !hasSubset && wantSubset != "" {
			continue
		}

		// Dual-Crypto Trust Bridge: verify BOTH BIP-340 event signature AND Ed25519 BEP-44 witness
		// strictly fail-closed against trustedWitnessKeys, binding InfoHashV2 == btmh and repo salt.
		witRec, werr := syndicate.VerifyNIP35Witness(ev, trustedWitnessKeys)
		if werr != nil {
			rejectedWitness++
			continue
		}
		payload, witLabel, perr := witRec.VerifyForRepo(repoType, repoID, subset, trustedWitnessKeys)
		if perr != nil {
			rejectedWitness++
			continue
		}

		tagTrackers, tagWebSeeds := extractEventTrackersAndWebSeeds(ev)
		trackers := append([]string(nil), torrentpack.DefaultTrackers...)
		seenTr := make(map[string]bool, len(trackers)+len(tagTrackers))
		for _, tr := range trackers {
			seenTr[strings.ToLower(tr)] = true
		}
		for _, tr := range tagTrackers {
			k := strings.ToLower(tr)
			if !seenTr[k] {
				seenTr[k] = true
				trackers = append(trackers, tr)
			}
		}
		// Never trust un-witnessed third-party WebSeeds from Nostr tags unless explicitly opted in.
		var webSeeds []string
		if allowNostrWebSeeds && len(tagWebSeeds) > 0 {
			webSeeds = tagWebSeeds
		}
		canonName := torrentpack.CanonicalSubsetName(repoID, subset, payload.Revision)
		magnet := torrentpack.BuildMagnetURI(payload.InfoHashV1, payload.InfoHashV2, canonName, trackers, webSeeds)

		cand := &nostrResolvedRepo{
			Event:        ev,
			WitnessRec:   witRec,
			Payload:      *payload,
			WitnessLabel: witLabel,
			PublicKeyHex: strings.ToLower(strings.TrimSpace(witRec.PublicKeyHex)),
			NostrPubKey:  nostrPubHex,
			RepoType:     repoType,
			RepoID:       repoID,
			Subset:       subset,
			Trackers:     trackers,
			WebSeeds:     webSeeds,
			MagnetURI:    magnet,
		}
		if isBetterNostrCandidate(cand, best) {
			best = cand
		}
	}
	return best, rejectedWitness
}

func extractEventSubset(ev *syndicate.NostrEvent) (string, bool) {
	if ev == nil {
		return "", false
	}
	for _, tag := range ev.Tags {
		if len(tag) >= 4 && tag[0] == "openface_repo" {
			return strings.TrimSpace(tag[3]), true
		}
	}
	for _, tag := range ev.Tags {
		if len(tag) >= 2 && tag[0] == "d" {
			parts := strings.SplitN(tag[1], ":", 4)
			if len(parts) == 4 {
				return strings.TrimSpace(parts[2]), true
			}
		}
	}
	return "", false
}

func extractEventTrackersAndWebSeeds(ev *syndicate.NostrEvent) (trackers []string, webSeeds []string) {
	if ev == nil {
		return nil, nil
	}
	seenTr := make(map[string]bool)
	seenWS := make(map[string]bool)
	for _, tag := range ev.Tags {
		if len(tag) < 2 {
			continue
		}
		val := strings.TrimSpace(tag[1])
		if val == "" {
			continue
		}
		switch tag[0] {
		case "tracker":
			if !seenTr[val] && isSafeSyndicateTracker(val) {
				seenTr[val] = true
				trackers = append(trackers, val)
			}
		case "webseed":
			if !seenWS[val] && isSafeSyndicateWebSeed(val) {
				seenWS[val] = true
				webSeeds = append(webSeeds, val)
			}
		}
	}
	return trackers, webSeeds
}

func isSafeSyndicatePublicHost(host string) bool {
	return !isLocalOrPrivateURLHost(host)
}

func isSafeSyndicateTracker(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "udp", "https":
		return isSafeSyndicatePublicHost(u.Hostname())
	default:
		return false
	}
}

func isSafeSyndicateWebSeed(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return isSafeSyndicatePublicHost(u.Hostname())
	case "http":
		h := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
		return strings.HasSuffix(h, ".onion") && !strings.Contains(h, "..") && !strings.Contains(h, "%")
	default:
		return false
	}
}

// --- Wave 2 Protocol-Agnostic Syndication Subcommands ---

type syndicateCatalogTorrentOptions struct {
	APIURL              string
	BaseURL             string
	SignKeyPath         string
	OutDir              string
	CacheDir            string
	Seq                 int64
	TrustedWitnessesCSV string
	AllowUnverified     bool
	AsJSON              bool
	HTTPClient          *http.Client
	Out                 io.Writer
}

func cmdSyndicateCatalogTorrent(args []string) error {
	fs := flag.NewFlagSet("syndicate catalog-torrent", flag.ExitOnError)
	apiURL := fs.String("api", "https://openface.co", "OpenFace catalog API URL")
	baseURL := fs.String("base-url", "", "Optional public base URL for BEP-19 WebSeed (defaults to --api)")
	signKey := fs.String("sign-key", os.Getenv("OPENFACE_SIGN_KEY"), "Optional Ed25519 witness private key file (hex) to sign BEP-44 catalog DHT record")
	outDir := fs.String("out", "./catalog-torrent", "Output directory for catalog.jsonl.gz, catalog.torrent, and catalog.dht.json")
	seq := fs.Int64("seq", 0, "Optional BEP-44 monotonic sequence number (0 = current UTC Unix timestamp)")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex)")
	allowUnverified := fs.Bool("allow-unverified", false, "Allow reading catalog snapshots without trusted Ed25519 witness signatures (unsafe)")
	asJSON := fs.Bool("json", false, "Output bundle metadata as JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	_, err := runSyndicateCatalogTorrent(ctx, syndicateCatalogTorrentOptions{
		APIURL:              *apiURL,
		BaseURL:             *baseURL,
		SignKeyPath:         *signKey,
		OutDir:              *outDir,
		Seq:                 *seq,
		TrustedWitnessesCSV: *trustedWitnesses,
		AllowUnverified:     *allowUnverified,
		AsJSON:              *asJSON,
		Out:                 os.Stdout,
	})
	return err
}

func runSyndicateCatalogTorrent(ctx context.Context, opts syndicateCatalogTorrentOptions) (*syndicate.CatalogSnapshotBundle, error) {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIURL), "/")
	if apiBase == "" {
		apiBase = "https://openface.co"
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = apiBase
	}
	outDir := strings.TrimSpace(opts.OutDir)
	if outDir == "" {
		return nil, errors.New("--out directory is required")
	}

	var priv ed25519.PrivateKey
	if strings.TrimSpace(opts.SignKeyPath) != "" {
		var err error
		priv, err = loadPrivateKeyHex(strings.TrimSpace(opts.SignKeyPath))
		if err != nil {
			return nil, fmt.Errorf("load --sign-key: %w", err)
		}
	}

	entries, _, err := snapshotcache.Load(ctx, snapshotcache.Options{
		APIURL:              apiBase,
		CacheDir:            opts.CacheDir,
		ForceRefresh:        true,
		TrustedWitnessesCSV: opts.TrustedWitnessesCSV,
		AllowUnverified:     opts.AllowUnverified,
		Client:              opts.HTTPClient,
	})
	if err != nil {
		return nil, fmt.Errorf("load catalog snapshot from %s: %w", apiBase, err)
	}

	bundle, err := syndicate.BuildCatalogTorrentBundle(entries, baseURL, priv, opts.Seq, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(filepath.Join(outDir, syndicate.CatalogSnapshotFilename), bundle.CatalogGZ, 0o644); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(filepath.Join(outDir, "catalog.torrent"), bundle.TorrentBytes, 0o644); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(filepath.Join(outDir, "catalog.magnet.txt"), []byte(bundle.MagnetURI+"\n"), 0o644); err != nil {
		return nil, err
	}
	if bundle.DHTRecord != nil {
		dhtRaw, err := json.MarshalIndent(bundle.DHTRecord, "", "  ")
		if err != nil {
			return nil, err
		}
		if err := writeFileAtomic(filepath.Join(outDir, "catalog.dht.json"), append(dhtRaw, '\n'), 0o644); err != nil {
			return nil, err
		}
	}

	if opts.AsJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return bundle, enc.Encode(bundle)
	}
	fmt.Fprintf(out, "[OK] Catalog torrent bundle built (%d verified entries) -> %s\n", bundle.EntryCount, outDir)
	fmt.Fprintf(out, "     InfoHash v2 : %s\n", bundle.InfoHashV2)
	fmt.Fprintf(out, "     InfoHash v1 : %s\n", bundle.InfoHashV1)
	fmt.Fprintf(out, "     DHT Signed  : %v\n", bundle.DHTRecord != nil)
	fmt.Fprintf(out, "     Magnet      : %s\n", bundle.MagnetURI)
	return bundle, nil
}

type syndicateGitMirrorOptions struct {
	APIURL              string
	BaseURL             string
	OutDir              string
	CacheDir            string
	TrustedWitnessesCSV string
	AllowUnverified     bool
	AsJSON              bool
	HTTPClient          *http.Client
	Out                 io.Writer
}

func cmdSyndicateGitMirror(args []string) error {
	fs := flag.NewFlagSet("syndicate git-mirror", flag.ExitOnError)
	apiURL := fs.String("api", "https://openface.co", "OpenFace catalog API URL")
	baseURL := fs.String("base-url", "", "Optional canonical gateway URL written to README.md (defaults to --api)")
	outDir := fs.String("out", "", "Output directory for deterministic Git mirror (required)")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex)")
	allowUnverified := fs.Bool("allow-unverified", false, "Allow reading catalog snapshots without trusted Ed25519 witness signatures (unsafe)")
	asJSON := fs.Bool("json", false, "Output Git mirror summary as JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	targetOut := strings.TrimSpace(*outDir)
	if targetOut == "" && fs.NArg() > 0 {
		targetOut = strings.TrimSpace(fs.Arg(0))
	}
	if targetOut == "" {
		return fmt.Errorf("usage: openface syndicate git-mirror --api <url> --out <dir>")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	_, err := runSyndicateGitMirror(ctx, syndicateGitMirrorOptions{
		APIURL:              *apiURL,
		BaseURL:             *baseURL,
		OutDir:              targetOut,
		TrustedWitnessesCSV: *trustedWitnesses,
		AllowUnverified:     *allowUnverified,
		AsJSON:              *asJSON,
		Out:                 os.Stdout,
	})
	return err
}

func runSyndicateGitMirror(ctx context.Context, opts syndicateGitMirrorOptions) (*syndicate.GitMirrorSummary, error) {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIURL), "/")
	if apiBase == "" {
		apiBase = "https://openface.co"
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = apiBase
	}
	entries, _, err := snapshotcache.Load(ctx, snapshotcache.Options{
		APIURL:              apiBase,
		CacheDir:            opts.CacheDir,
		ForceRefresh:        true,
		TrustedWitnessesCSV: opts.TrustedWitnessesCSV,
		AllowUnverified:     opts.AllowUnverified,
		Client:              opts.HTTPClient,
	})
	if err != nil {
		return nil, fmt.Errorf("load catalog snapshot from %s: %w", apiBase, err)
	}
	summary, err := syndicate.ExportGitMirror(opts.OutDir, entries, baseURL, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if opts.AsJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return summary, enc.Encode(summary)
	}
	fmt.Fprintf(out, "[OK] Git mirror exported (%d entries, %d files) -> %s\n", summary.EntryCount, summary.TotalFiles, summary.OutputDir)
	fmt.Fprintf(out, "     Checksums : %s\n", summary.SHA256Sums)
	return summary, nil
}

type syndicateDNSTXTOptions struct {
	APIURL              string
	Domain              string
	CatalogInfoHash     string
	DHTPubKey           string
	MirrorsCSV          string
	TrustedWitnessesCSV string
	AsJSON              bool
	HTTPClient          *http.Client
	Out                 io.Writer
}

func cmdSyndicateDNSTXT(args []string) error {
	fs := flag.NewFlagSet("syndicate dns-txt", flag.ExitOnError)
	apiURL := fs.String("api", "https://openface.co", "OpenFace catalog API URL (used to query /api/v1/dht/catalog when --catalog-infohash is omitted)")
	domain := fs.String("domain", "openface.co", "Domain for _openface.<domain> TXT zone records")
	catHash := fs.String("catalog-infohash", "", "Optional 64-char hex catalog torrent infohash_v2")
	dhtPubKey := fs.String("dht-pubkey", "", "Optional 64-char hex Ed25519 witness pubkey for catalog BEP-44 DHT slot")
	mirrorsCSV := fs.String("mirrors", "", "Optional comma-separated HTTPS mirror base URLs (defaults to official mirrors)")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex; defaults to built-in OpenFace pins)")
	asJSON := fs.Bool("json", false, "Output DNS TXT records as JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	_, err := runSyndicateDNSTXT(ctx, syndicateDNSTXTOptions{
		APIURL:              *apiURL,
		Domain:              *domain,
		CatalogInfoHash:     *catHash,
		DHTPubKey:           *dhtPubKey,
		MirrorsCSV:          *mirrorsCSV,
		TrustedWitnessesCSV: *trustedWitnesses,
		AsJSON:              *asJSON,
		Out:                 os.Stdout,
	})
	return err
}

func runSyndicateDNSTXT(ctx context.Context, opts syndicateDNSTXTOptions) ([]string, error) {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	dom := strings.ToLower(strings.TrimRight(strings.TrimSpace(opts.Domain), "."))
	dom = strings.TrimPrefix(dom, syndicate.DNSBootstrapLabel+".")
	if dom == "" {
		dom = "openface.co"
	}

	var witnessKeys []string
	if strings.TrimSpace(opts.TrustedWitnessesCSV) != "" {
		parsed, err := manifest.ParseTrustedWitnessKeysStrict(opts.TrustedWitnessesCSV)
		if err != nil {
			return nil, fmt.Errorf("invalid --trusted-witnesses: %w", err)
		}
		for k, ok := range parsed {
			if ok {
				witnessKeys = append(witnessKeys, k)
			}
		}
	} else {
		witnessKeys = append(witnessKeys, manifest.DefaultTrustedWitnessKeys...)
	}
	sort.Strings(witnessKeys)

	var mirrors []string
	if strings.TrimSpace(opts.MirrorsCSV) != "" {
		for _, raw := range strings.Split(opts.MirrorsCSV, ",") {
			if s := strings.TrimSpace(raw); s != "" {
				mirrors = append(mirrors, s)
			}
		}
	} else {
		apiBase := strings.TrimRight(strings.TrimSpace(opts.APIURL), "/")
		for _, cand := range mirror.BuildCandidateList(apiBase, nil) {
			if isAllowedManifestWebSeed(cand, false, "") {
				mirrors = append(mirrors, cand)
			}
		}
	}

	catHash := strings.ToLower(strings.TrimSpace(opts.CatalogInfoHash))
	dhtKey := strings.ToLower(strings.TrimSpace(opts.DHTPubKey))
	if catHash == "" && strings.TrimSpace(opts.APIURL) != "" {
		client := opts.HTTPClient
		if client == nil {
			client = &http.Client{Timeout: 8 * time.Second}
		}
		if rec, _, err := fetchCatalogDHTPointerHTTP(ctx, client, strings.TrimRight(opts.APIURL, "/")); err == nil && rec != nil {
			keyMap := make(map[string]bool, len(witnessKeys))
			for _, k := range witnessKeys {
				keyMap[k] = true
			}
			if payload, _, verr := syndicate.VerifyCatalogDHTRecord(rec, keyMap); verr == nil {
				catHash = payload.InfoHashV2
				if dhtKey == "" {
					dhtKey = strings.ToLower(strings.TrimSpace(rec.PublicKeyHex))
				}
			}
		}
	}

	rec := syndicate.DNSBootstrapRecord{
		Version:             syndicate.DNSBootstrapVersion,
		WitnessFingerprints: witnessKeys,
		Mirrors:             mirrors,
		CatalogInfoHashV2:   catHash,
		CatalogDHTPubKey:    dhtKey,
		UpdatedAt:           time.Now().UTC().Unix(),
	}
	records, err := syndicate.FormatDNSTXTRecords(rec)
	if err != nil {
		return nil, err
	}
	if opts.AsJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return records, enc.Encode(map[string]any{
			"name":    syndicate.DNSBootstrapLabel + "." + dom,
			"records": records,
		})
	}
	fmt.Fprintf(out, "; OpenFace DNSSEC Bootstrap TXT records for %s (%d record(s), <=255B each)\n", dom, len(records))
	for _, r := range records {
		fmt.Fprintf(out, "%s.%s. 300 IN TXT %q\n", syndicate.DNSBootstrapLabel, dom, r)
	}
	return records, nil
}

type syndicateIPNSBundleOptions struct {
	APIURL              string
	BaseURL             string
	SignKeyPath         string
	OutDir              string
	CacheDir            string
	Seq                 int64
	TrustedWitnessesCSV string
	AllowUnverified     bool
	AsJSON              bool
	HTTPClient          *http.Client
	Out                 io.Writer
}

func cmdSyndicateIPNSBundle(args []string) error {
	fs := flag.NewFlagSet("syndicate ipns-bundle", flag.ExitOnError)
	apiURL := fs.String("api", "https://openface.co", "OpenFace catalog API URL")
	baseURL := fs.String("base-url", "", "Optional public base URL for BEP-19 WebSeed (defaults to --api)")
	signKey := fs.String("sign-key", os.Getenv("OPENFACE_SIGN_KEY"), "Optional Ed25519 witness private key file (hex) to embed catalog.dht.json")
	outDir := fs.String("out", "", "Output directory for IPFS/IPNS bundle (required)")
	seq := fs.Int64("seq", 0, "Optional BEP-44 monotonic sequence number")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex)")
	allowUnverified := fs.Bool("allow-unverified", false, "Allow reading catalog snapshots without trusted Ed25519 witness signatures (unsafe)")
	asJSON := fs.Bool("json", false, "Output IPNS bundle summary as JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	targetOut := strings.TrimSpace(*outDir)
	if targetOut == "" && fs.NArg() > 0 {
		targetOut = strings.TrimSpace(fs.Arg(0))
	}
	if targetOut == "" {
		return fmt.Errorf("usage: openface syndicate ipns-bundle --api <url> --out <dir>")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	_, err := runSyndicateIPNSBundle(ctx, syndicateIPNSBundleOptions{
		APIURL:              *apiURL,
		BaseURL:             *baseURL,
		SignKeyPath:         *signKey,
		OutDir:              targetOut,
		Seq:                 *seq,
		TrustedWitnessesCSV: *trustedWitnesses,
		AllowUnverified:     *allowUnverified,
		AsJSON:              *asJSON,
		Out:                 os.Stdout,
	})
	return err
}

func runSyndicateIPNSBundle(ctx context.Context, opts syndicateIPNSBundleOptions) (*syndicate.CatalogSnapshotBundle, error) {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIURL), "/")
	if apiBase == "" {
		apiBase = "https://openface.co"
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = apiBase
	}
	var priv ed25519.PrivateKey
	if strings.TrimSpace(opts.SignKeyPath) != "" {
		var err error
		priv, err = loadPrivateKeyHex(strings.TrimSpace(opts.SignKeyPath))
		if err != nil {
			return nil, fmt.Errorf("load --sign-key: %w", err)
		}
	}
	entries, _, err := snapshotcache.Load(ctx, snapshotcache.Options{
		APIURL:              apiBase,
		CacheDir:            opts.CacheDir,
		ForceRefresh:        true,
		TrustedWitnessesCSV: opts.TrustedWitnessesCSV,
		AllowUnverified:     opts.AllowUnverified,
		Client:              opts.HTTPClient,
	})
	if err != nil {
		return nil, fmt.Errorf("load catalog snapshot from %s: %w", apiBase, err)
	}
	bundle, err := syndicate.BuildCatalogTorrentBundle(entries, baseURL, priv, opts.Seq, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if err := syndicate.ExportIPNSBundle(opts.OutDir, bundle); err != nil {
		return nil, err
	}
	if opts.AsJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return bundle, enc.Encode(map[string]any{
			"output_dir":   opts.OutDir,
			"entry_count":  bundle.EntryCount,
			"infohash_v2":  bundle.InfoHashV2,
			"infohash_v1":  bundle.InfoHashV1,
			"magnet_uri":   bundle.MagnetURI,
			"dht_signed":   bundle.DHTRecord != nil,
			"generated_at": bundle.GeneratedAt,
		})
	}
	fmt.Fprintf(out, "[OK] IPNS bundle exported (%d verified entries) -> %s\n", bundle.EntryCount, opts.OutDir)
	fmt.Fprintf(out, "     Pin & publish: ipfs add -r --cid-version=1 %s\n", opts.OutDir)
	return bundle, nil
}

type syndicateBlueskyOptions struct {
	APIURL              string
	BaseURL             string
	PDSURL              string
	Handle              string
	AppPasswordEnv      string
	DedupFile           string
	CacheDir            string
	Limit               int
	DryRun              bool
	DisableOutbound     bool
	AllowInsecureLocal  bool
	TrustedWitnessesCSV string
	AllowUnverified     bool
	AsJSON              bool
	HTTPClient          *http.Client
	Out                 io.Writer
}

func cmdSyndicateBluesky(args []string) error {
	fs := flag.NewFlagSet("syndicate bluesky", flag.ExitOnError)
	apiURL := fs.String("api", "https://openface.co", "OpenFace catalog API URL")
	baseURL := fs.String("base-url", "", "Optional canonical OpenFace link URL for posts (defaults to --api)")
	pdsURL := fs.String("pds", syndicate.DefaultBlueskyPDSURL, "AT Protocol PDS base URL")
	handle := fs.String("handle", os.Getenv("OPENFACE_BLUESKY_HANDLE"), "Bluesky handle or DID (e.g. openface.co)")
	appPassEnv := fs.String("app-password-env", "OPENFACE_BLUESKY_APP_PASSWORD", "Environment variable holding the Bluesky App Password (never passed on CLI)")
	dedupFile := fs.String("dedup-file", filepath.Join(defaultOpenFaceHome(), "bluesky_broadcast_dedup.json"), "JSON deduplication state file preventing duplicate posts")
	limit := fs.Int("limit", syndicate.DefaultBlueskyMaxPostsPerRun, "Maximum posts created in a single sweep")
	dryRun := fs.Bool("dry-run", false, "Format and print eligible Tier-0 / RESCUED posts locally without authenticating or posting")
	disableOutbound := fs.Bool("disable-outbound", false, "Disable all outbound clearnet Bluesky requests (for .onion mirrors)")
	allowInsecureLocal := fs.Bool("allow-insecure-local", false, "Allow http:// loopback PDS URL (local testing only)")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex)")
	allowUnverified := fs.Bool("allow-unverified", false, "Allow reading catalog snapshots without trusted Ed25519 witness signatures (unsafe)")
	asJSON := fs.Bool("json", false, "Output publish results as JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	_, err := runSyndicateBluesky(ctx, syndicateBlueskyOptions{
		APIURL:              *apiURL,
		BaseURL:             *baseURL,
		PDSURL:              *pdsURL,
		Handle:              *handle,
		AppPasswordEnv:      *appPassEnv,
		DedupFile:           *dedupFile,
		Limit:               *limit,
		DryRun:              *dryRun,
		DisableOutbound:     *disableOutbound,
		AllowInsecureLocal:  *allowInsecureLocal,
		TrustedWitnessesCSV: *trustedWitnesses,
		AllowUnverified:     *allowUnverified,
		AsJSON:              *asJSON,
		Out:                 os.Stdout,
	})
	return err
}

func runSyndicateBluesky(ctx context.Context, opts syndicateBlueskyOptions) ([]syndicate.BlueskyPublishResult, error) {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIURL), "/")
	if apiBase == "" {
		apiBase = "https://openface.co"
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = apiBase
	}

	entries, _, err := snapshotcache.Load(ctx, snapshotcache.Options{
		APIURL:              apiBase,
		CacheDir:            opts.CacheDir,
		ForceRefresh:        true,
		TrustedWitnessesCSV: opts.TrustedWitnessesCSV,
		AllowUnverified:     opts.AllowUnverified,
		Client:              opts.HTTPClient,
	})
	if err != nil {
		return nil, fmt.Errorf("load catalog snapshot from %s: %w", apiBase, err)
	}

	if opts.DryRun {
		var previews []map[string]string
		for _, e := range entries {
			if !e.HasTorrentBlob {
				continue
			}
			if e.Manifest.Tier != 0 && !catalog.IsRescuedUpstream(e.UpstreamStatus) {
				continue
			}
			post := syndicate.FormatBlueskyPost(e, baseURL)
			previews = append(previews, map[string]string{
				"repo_id": e.Manifest.RepoID,
				"text":    post,
			})
			if opts.Limit > 0 && len(previews) >= opts.Limit {
				break
			}
		}
		if opts.AsJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return nil, enc.Encode(map[string]any{"dry_run": true, "posts": previews})
		}
		fmt.Fprintf(out, "[OK] syndicate bluesky dry-run (%d eligible Tier-0/RESCUED post(s))\n", len(previews))
		for i, p := range previews {
			fmt.Fprintf(out, "\n--- [%d] %s ---\n%s\n", i+1, p["repo_id"], p["text"])
		}
		return nil, nil
	}

	handle := strings.TrimSpace(opts.Handle)
	if handle == "" {
		return nil, errors.New("--handle (or OPENFACE_BLUESKY_HANDLE) is required")
	}
	envName := strings.TrimSpace(opts.AppPasswordEnv)
	if envName == "" {
		envName = "OPENFACE_BLUESKY_APP_PASSWORD"
	}
	appPass := os.Getenv(envName)
	if strings.TrimSpace(appPass) == "" {
		return nil, fmt.Errorf("Bluesky app password environment variable %s is empty", envName)
	}

	var deduper *syndicate.BroadcastDeduper
	if strings.TrimSpace(opts.DedupFile) != "" {
		deduper, err = syndicate.NewBroadcastDeduper(opts.DedupFile)
		if err != nil {
			return nil, fmt.Errorf("open bluesky deduper: %w", err)
		}
		defer func() { _ = deduper.Flush() }()
	}

	results, pubErr := syndicate.PublishBlueskyEntries(ctx, syndicate.BlueskyConfig{
		PDSURL:             opts.PDSURL,
		Identifier:         handle,
		AppPassword:        appPass,
		BaseURL:            baseURL,
		DisableOutbound:    opts.DisableOutbound,
		AllowInsecureLocal: opts.AllowInsecureLocal,
		MaxPostsPerRun:     opts.Limit,
		HTTPClient:         opts.HTTPClient,
	}, entries, deduper)
	if pubErr != nil {
		return results, pubErr
	}

	posted, skipped := 0, 0
	for _, r := range results {
		if r.Skipped {
			skipped++
		} else if r.URI != "" {
			posted++
		}
	}
	if opts.AsJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return results, enc.Encode(map[string]any{
			"handle":  handle,
			"posted":  posted,
			"skipped": skipped,
			"results": results,
		})
	}
	fmt.Fprintf(out, "[OK] syndicate bluesky complete (handle=%s posted=%d skipped=%d)\n", handle, posted, skipped)
	return results, nil
}
