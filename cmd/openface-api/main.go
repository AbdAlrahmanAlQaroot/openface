// Command openface-api runs the lightweight openface.co Catalog, Swarm Health,
// BEP-19 302 WebSeed Redirector, Distributed Worker Queue, Live BEP-15 Tracker Scraper,
// Trusted Witness Enforcement, Mirror Sync, and Web Gateway server.
// Zero model weights ever transit or reside on this server.
package main

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
	"github.com/openface-ai/openface/pkg/syndicate"
	"github.com/openface-ai/openface/pkg/torrentpack"
	"github.com/openface-ai/openface/pkg/tracker"
)

var version = "0.4.3"

const defaultTrustedProxyCIDRs = "127.0.0.0/8,::1/128"

type apiConfig struct {
	dataDir            string
	trustedWitnesses   map[string]bool
	cosignWitnesses    map[string]bool
	publishToken       string
	adminToken         string
	readOnly           bool
	trustProxy         bool
	trustedProxyCIDRs  []*net.IPNet
	trustCloudflare    bool
	upstreamHF         string
	previewOfflineOnly bool
	previewHTTPClient  *http.Client // optional override for unit tests; nil uses fastfetch.NewSafeTransport + SafeCheckRedirect
	nostrPubKey        string
	nostrRelays        []string
	nostrStore         *nostrEventStore
}

func main() {
	addr := flag.String("addr", envOr("OPENFACE_ADDR", ":8080"), "HTTP listen address")
	dataDir := flag.String("data-dir", envOr("OPENFACE_DATA_DIR", "./data"), "Catalog persistence directory")
	seedFile := flag.String("seed-file", envOr("OPENFACE_SEED_FILE", "./spec/seed_tier0_noahs_ark.json"), "Initial Tier-0 Noah's Ark seed JSON")
	webDir := flag.String("web-dir", envOr("OPENFACE_WEB_DIR", "./web"), "Static frontend directory for openface.co")
	upstreamMirror := flag.String("upstream-mirror", envOr("OPENFACE_UPSTREAM_MIRROR", ""), "Optional upstream OpenFace URL to continuously mirror")
	scrapeTrackers := flag.Bool("scrape-trackers", envOr("OPENFACE_SCRAPE_TRACKERS", "false") == "true", "Periodically scrape public BEP-15 UDP trackers for live global seeder counts")
	dhtRepublish := flag.Bool("dht-republish", envOr("OPENFACE_DHT_REPUBLISH", "false") == "true", "Periodically republish pre-signed BEP-44 DHT pointers to Mainline DHT (keyless, zero private keys needed)")
	upstreamCanary := flag.Bool("upstream-canary", envOr("OPENFACE_UPSTREAM_CANARY", "false") == "true", "Periodically probe upstream Hugging Face liveness to flag deleted/gated RESCUED archives")
	canaryIntervalStr := flag.String("upstream-canary-interval", envOr("OPENFACE_UPSTREAM_CANARY_INTERVAL", "25s"), "Interval between upstream canary repo checks (e.g. 25s)")
	trustedCSV := flag.String("trusted-witnesses", envOr("OPENFACE_TRUSTED_WITNESSES", ""), "Comma-separated Ed25519 public keys (hex) authorized to publish verified manifests")
	cosignCSV := flag.String("cosign-witnesses", envOr("OPENFACE_COSIGN_WITNESSES", ""), "Optional comma-separated Ed25519 public keys (hex) authorized to append v2 co-signatures (defaults to --trusted-witnesses)")
	publishToken := flag.String("publish-token", envOr("OPENFACE_PUBLISH_TOKEN", ""), "Optional Bearer token authorizing trusted workers to claim jobs and publish manifests")
	adminToken := flag.String("admin-token", envOr("OPENFACE_ADMIN_TOKEN", ""), "Bearer token for admin PATCH/DELETE (admin writes are disabled when unset)")
	readOnly := flag.Bool("read-only", envOr("OPENFACE_READ_ONLY", "false") == "true", "Disable write endpoints (auto-enabled when --upstream-mirror is set)")
	insecureDev := flag.Bool("insecure-dev-mode", envOr("OPENFACE_INSECURE_DEV_MODE", "false") == "true", "Allow unauthenticated publish/worker endpoints for local development only")
	trustProxy := flag.Bool("trust-proxy", envOr("OPENFACE_TRUST_PROXY", "false") == "true", "Trust reverse-proxy forwarded IP headers from Caddy/nginx (enable behind reverse proxy)")
	trustedProxyCSV := flag.String("trusted-proxy-cidrs", envOr("OPENFACE_TRUSTED_PROXY_CIDRS", defaultTrustedProxyCIDRs), "Comma-separated CIDRs permitted to supply X-Real-IP/X-Forwarded-For when --trust-proxy is enabled (defaults to loopback only)")
	trustCloudflare := flag.Bool("trust-cloudflare", envOr("OPENFACE_TRUST_CLOUDFLARE", "false") == "true", "Trust CF-Connecting-IP header (enable ONLY when behind Cloudflare orange-cloud proxy)")
	previewOfflineOnly := flag.Bool("preview-offline-only", envOr("OPENFACE_PREVIEW_OFFLINE_ONLY", "false") == "true", "Disable outbound upstream fetches for /api/v1/preview (serve local cache only; auto-enabled on .onion requests)")
	nostrPubKeyRaw := flag.String("nostr-pubkey", envOr("OPENFACE_NOSTR_PUBKEY", ""), "Hex 64-char x-only Nostr public key (or npub1...) for NIP-05 /.well-known/nostr.json and event allowlisting")
	nostrRepublish := flag.Bool("nostr-republish", envOr("OPENFACE_NOSTR_REPUBLISH", "false") == "true", "Periodically republish verified pre-signed NIP-35 events to --nostr-relays (keyless; opt-in so Tor .onion mirrors never touch clearnet)")
	nostrRelaysCSV := flag.String("nostr-relays", envOr("OPENFACE_NOSTR_RELAYS", ""), "Comma-separated wss:// Nostr relay URLs for NIP-05 advertisement and optional keyless republishing")
	flag.Parse()

	store, err := catalog.NewStore(*dataDir)
	if err != nil {
		log.Fatalf("failed to open catalog store: %v", err)
	}
	defer func() {
		if err := store.Flush(); err != nil {
			log.Printf("[openface-api] flush warning on shutdown: %v", err)
		}
	}()
	if *seedFile != "" {
		if n, err := store.SeedFromFile(*seedFile); err != nil {
			log.Printf("[openface-api] seed notice (%s): %v", *seedFile, err)
		} else if n > 0 {
			log.Printf("[openface-api] seeded %d Tier-0 Noah's Ark entries from %s", n, *seedFile)
		}
	}

	parsedWitnesses, keyErr := manifest.ParseTrustedWitnessKeysStrict(*trustedCSV)
	if keyErr != nil {
		log.Fatalf("invalid --trusted-witnesses configuration: %v", keyErr)
	}
	parsedCosignWitnesses, cosignErr := manifest.ParseTrustedWitnessKeysStrict(*cosignCSV)
	if cosignErr != nil {
		log.Fatalf("invalid --cosign-witnesses configuration: %v", cosignErr)
	}
	if len(parsedCosignWitnesses) == 0 {
		parsedCosignWitnesses = parsedWitnesses
	}
	isMirror := strings.TrimSpace(*upstreamMirror) != ""
	effectiveReadOnly := *readOnly || isMirror
	if !effectiveReadOnly && strings.TrimSpace(*publishToken) == "" && !*insecureDev {
		// Fail closed by default: never treat a replayable public manifest attestation as sole publish
		// authorization. Require --publish-token (optionally paired with --trusted-witnesses) or --insecure-dev-mode.
		effectiveReadOnly = true
		log.Printf("[openface-api] no --publish-token configured: failing closed in READ-ONLY mode (set OPENFACE_PUBLISH_TOKEN or pass --insecure-dev-mode for local dev)")
	}
	var proxyCIDRs []*net.IPNet
	if *trustProxy {
		proxyCIDRs = parseCIDRs(strings.Split(*trustedProxyCSV, ","))
	}

	var parsedNostrPubKey string
	if strings.TrimSpace(*nostrPubKeyRaw) != "" {
		pk, err := syndicate.ParsePublicKey(*nostrPubKeyRaw)
		if err != nil {
			log.Fatalf("invalid --nostr-pubkey configuration: %v", err)
		}
		parsedNostrPubKey = pk
	}
	parsedNostrRelays, relayErr := parseNostrRelaysCSV(*nostrRelaysCSV, false)
	if relayErr != nil {
		log.Fatalf("invalid --nostr-relays configuration: %v", relayErr)
	}

	nostrWitnesses := parsedWitnesses
	if isMirror && len(nostrWitnesses) == 0 && !*insecureDev {
		nostrWitnesses, _ = manifest.ResolveTrustedWitnessKeys(*upstreamMirror, "")
	}
	nostrStore, nostrErr := newNostrEventStore(*dataDir, parsedNostrPubKey, nostrWitnesses)
	if nostrErr != nil {
		log.Fatalf("failed to open Nostr event store: %v", nostrErr)
	}

	cfg := apiConfig{
		dataDir:            *dataDir,
		trustedWitnesses:   parsedWitnesses,
		cosignWitnesses:    parsedCosignWitnesses,
		publishToken:       strings.TrimSpace(*publishToken),
		adminToken:         strings.TrimSpace(*adminToken),
		readOnly:           effectiveReadOnly,
		trustProxy:         *trustProxy,
		trustedProxyCIDRs:  proxyCIDRs,
		trustCloudflare:    *trustCloudflare,
		upstreamHF:         "https://huggingface.co",
		previewOfflineOnly: *previewOfflineOnly,
		nostrPubKey:        parsedNostrPubKey,
		nostrRelays:        parsedNostrRelays,
		nostrStore:         nostrStore,
	}
	if len(cfg.trustedWitnesses) > 0 || cfg.publishToken != "" || cfg.readOnly {
		log.Printf("[openface-api] publish protection ACTIVE (trusted_witnesses=%d token_set=%v admin_split=%v read_only=%v)",
			len(cfg.trustedWitnesses), cfg.publishToken != "", cfg.adminToken != "", cfg.readOnly)
	} else {
		log.Printf("[openface-api] WARNING: running in --insecure-dev-mode (unauthenticated publish/worker endpoints enabled)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var bgWG sync.WaitGroup
	if isMirror {
		var mirrorWitnesses map[string]bool
		var enforceMirrorWitness bool
		if len(cfg.trustedWitnesses) > 0 {
			mirrorWitnesses = cfg.trustedWitnesses
			enforceMirrorWitness = true
		} else if !*insecureDev {
			// M-5 fail-closed parity: enforce pinned OpenFace witness keys across ALL upstream mirror
			// URLs unless explicitly overridden via --trusted-witnesses or --insecure-dev-mode.
			mirrorWitnesses, enforceMirrorWitness = manifest.ResolveTrustedWitnessKeys(*upstreamMirror, "")
		}
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			runMirrorSyncLoop(ctx, store, nostrStore, strings.TrimRight(*upstreamMirror, "/"), mirrorWitnesses, enforceMirrorWitness)
		}()
	}
	if *scrapeTrackers {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			runTrackerScrapeLoop(ctx, store)
		}()
	}
	if *dhtRepublish {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			runDHTRepublishLoop(ctx, store)
		}()
	}
	if *nostrRepublish && len(parsedNostrRelays) > 0 {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			runNostrRepublishLoop(ctx, nostrStore, *dataDir, strings.TrimRight(*upstreamMirror, "/"), parsedNostrRelays, syndicate.RelayClientOptions{})
		}()
	}
	if *upstreamCanary {
		cInterval, perr := time.ParseDuration(strings.TrimSpace(*canaryIntervalStr))
		if perr != nil || cInterval < 2*time.Second {
			cInterval = 25 * time.Second
		}
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			runUpstreamCanaryLoop(ctx, store, cfg.upstreamHF, cInterval)
		}()
	}

	handler := buildRouter(store, *webDir, cfg)
	srv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1 MiB
	}

	go func() {
		<-ctx.Done()
		log.Printf("[openface-api] shutting down gracefully...")
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	displayAddr := *addr
	if strings.HasPrefix(displayAddr, ":") {
		displayAddr = "127.0.0.1" + displayAddr
	}
	log.Printf("[openface-api] openface.co gateway + catalog API listening on http://%s (data=%s web=%s)",
		displayAddr, *dataDir, *webDir)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
	stop()
	bgWG.Wait()
}

func buildRouter(store *catalog.Store, webDir string, cfg apiConfig) http.Handler {
	mux := http.NewServeMux()
	jobsLimiter := newRateLimiter(5, time.Minute)
	jobsReadLimiter := newRateLimiter(120, time.Minute)
	hbLimiter := newRateLimiter(60, time.Minute)
	pubLimiter := newRateLimiter(60, time.Minute)
	cosignLimiter := newRateLimiter(30, time.Minute)
	snapshotLimiter := newRateLimiter(30, time.Minute)
	reposReadLimiter := newRateLimiter(120, time.Minute)
	repoDetailLimiter := newRateLimiter(180, time.Minute)
	endangeredLimiter := newRateLimiter(60, time.Minute)
	statsLimiter := newRateLimiter(120, time.Minute)
	metricsLimiter := newRateLimiter(60, time.Minute)
	witnessesLimiter := newRateLimiter(120, time.Minute)
	torrentLimiter := newRateLimiter(180, time.Minute)
	padLimiter := newRateLimiter(240, time.Minute)
	padByteLimiter := newRateLimiter(256*1024, time.Minute) // 256 MiB/min per IP byte budget (KiB units)

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":               "ok",
			"service":              "openface-api",
			"version":              version,
			"publish_auth_enabled": cfg.readOnly || len(cfg.trustedWitnesses) > 0 || cfg.publishToken != "",
			"read_only":            cfg.readOnly,
			"time":                 time.Now().UTC(),
		})
	})

	mux.HandleFunc("/api/v1/mirrors", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		mirrors := mirror.ListMirrors(os.Getenv("OPENFACE_EXTRA_MIRRORS"))
		writeJSON(w, http.StatusOK, map[string]any{
			"count":    len(mirrors),
			"trackers": torrentpack.DefaultTrackers,
			"items":    mirrors,
		})
	})

	// BEP-19 Multi-File WebSeed 302 Redirector (0 bytes proxied through openface.co!).
	// Standard BitTorrent clients (qBittorrent, Transmission, anacrolix/torrent) request:
	//   GET /ws/{model|dataset}/{org}/{repo}/{rev}/{canonical_torrent_root}/{file_path...}
	// Only redirects actively verified catalog entries (returning 404 for unindexed or delisted repos).
	mux.HandleFunc("/ws/", func(w http.ResponseWriter, r *http.Request) {
		handleWebSeedRedirect(w, r, store, cfg, padLimiter, padByteLimiter)
	})

	mux.HandleFunc("/api/v1/stats", func(w http.ResponseWriter, r *http.Request) {
		if !statsLimiter.allow(clientIP(r, cfg)) {
			writeError(w, http.StatusTooManyRequests, "stats rate limit exceeded; retry shortly")
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=10")
		writeJSON(w, http.StatusOK, store.Stats())
	})

	mux.HandleFunc("/api/v1/metrics", func(w http.ResponseWriter, r *http.Request) {
		if !metricsLimiter.allow(clientIP(r, cfg)) {
			writeError(w, http.StatusTooManyRequests, "metrics rate limit exceeded; retry shortly")
			return
		}
		st := store.Stats()
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		fmt.Fprintf(w, "openface_total_repos %d\n", st.TotalRepos)
		fmt.Fprintf(w, "openface_total_models %d\n", st.TotalModels)
		fmt.Fprintf(w, "openface_total_datasets %d\n", st.TotalDatasets)
		fmt.Fprintf(w, "openface_total_bytes %d\n", st.TotalBytes)
		fmt.Fprintf(w, "openface_endangered_repos %d\n", st.EndangeredCount)
		fmt.Fprintf(w, "openface_vulnerable_repos %d\n", st.VulnerableCount)
		fmt.Fprintf(w, "openface_immortal_repos %d\n", st.ImmortalCount)
		fmt.Fprintf(w, "openface_rescued_repos %d\n", st.RescuedCount)
		fmt.Fprintf(w, "openface_active_seed_nodes %d\n", st.ActiveSeedNodes)
		fmt.Fprintf(w, "openface_active_syncing_nodes %d\n", st.ActiveSyncingNodes)
		fmt.Fprintf(w, "openface_max_swarm_seeders %d\n", st.MaxSwarmSeeders)
		fmt.Fprintf(w, "openface_active_swarm_seeders %d\n", st.ActiveSwarmSeeders)
		fmt.Fprintf(w, "openface_active_swarm_leechers %d\n", st.ActiveSwarmLeechers)
		fmt.Fprintf(w, "openface_verified_witnesses %d\n", st.VerifiedWitnessCount)
		fmt.Fprintf(w, "openface_queued_jobs %d\n", st.QueuedJobs)
		fmt.Fprintf(w, "openface_tier0_coverage_pct %d\n", st.Tier0CoveragePct)
	})

	mux.HandleFunc("/api/v1/witnesses", func(w http.ResponseWriter, r *http.Request) {
		if !witnessesLimiter.allow(clientIP(r, cfg)) {
			writeError(w, http.StatusTooManyRequests, "witness list rate limit exceeded; retry shortly")
			return
		}
		list := store.ListWitnesses()
		writeJSON(w, http.StatusOK, map[string]any{
			"count": len(list),
			"items": list,
		})
	})

	// Strict append-only independent witness co-signing endpoint.
	// Requires a canonical, allowlisted Ed25519 key signing a domain-separated v2 attestation
	// over the stored entry's CanonicalDigest; never modifies files, summary, tier, or existing signatures.
	mux.HandleFunc("/api/v1/witnesses/cosign", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if cfg.readOnly {
			writeError(w, http.StatusForbidden, "this OpenFace instance is a read-only mirror; co-sign on the primary gateway")
			return
		}
		if !cosignLimiter.allow(clientIP(r, cfg)) {
			writeError(w, http.StatusTooManyRequests, "rate limit exceeded for witness co-signing")
			return
		}
		allowed := cfg.cosignWitnesses
		if len(allowed) == 0 {
			allowed = cfg.trustedWitnesses
		}
		if len(allowed) == 0 {
			writeError(w, http.StatusForbidden, "no co-sign witness keys configured on this gateway")
			return
		}
		var req struct {
			RepoType    string               `json:"repo_type"`
			RepoID      string               `json:"repo_id"`
			Subset      string               `json:"subset,omitempty"`
			InfoHashV2  string               `json:"infohash_v2"`
			Attestation manifest.Attestation `json:"attestation"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid co-sign JSON payload: "+err.Error())
			return
		}
		if strings.TrimSpace(req.RepoID) == "" || strings.TrimSpace(req.InfoHashV2) == "" {
			writeError(w, http.StatusBadRequest, "repo_id and infohash_v2 are required")
			return
		}
		entry, added, err := store.CoSignEntry(req.RepoType, req.RepoID, req.Subset, req.InfoHashV2, req.Attestation, allowed)
		if err != nil {
			switch {
			case errors.Is(err, catalog.ErrCoSignUnauthorized):
				writeError(w, http.StatusForbidden, err.Error())
			case errors.Is(err, catalog.ErrCoSignNotFound):
				writeError(w, http.StatusNotFound, err.Error())
			case errors.Is(err, catalog.ErrCoSignInvalid):
				writeError(w, http.StatusBadRequest, err.Error())
			default:
				writeError(w, http.StatusInternalServerError, err.Error())
			}
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":             "ok",
			"added":              added,
			"already_signed":     !added,
			"repo_id":            entry.Manifest.RepoID,
			"subset":             entry.Manifest.Subset,
			"infohash_v2":        entry.Manifest.InfoHashV2,
			"verified_witnesses": entry.VerifiedWitness,
		})
	})

	mux.HandleFunc("/api/v1/repos", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if !reposReadLimiter.allow(clientIP(r, cfg)) {
				writeError(w, http.StatusTooManyRequests, "catalog read rate limit exceeded; retry shortly")
				return
			}
			q := r.URL.Query()
			tier := -1
			if ts := q.Get("tier"); ts != "" {
				if v, err := strconv.Atoi(ts); err == nil {
					tier = v
				}
			}
			limit := 100
			if ls := q.Get("limit"); ls != "" {
				if v, err := strconv.Atoi(ls); err == nil && v > 0 && v <= 500 {
					limit = v
				}
			}
			const maxQueryPagination = 1_000_000
			offset := 0
			if osStr := q.Get("offset"); osStr != "" {
				if v, err := strconv.Atoi(osStr); err == nil && v >= 0 {
					if v > maxQueryPagination {
						v = maxQueryPagination
					}
					offset = v
				}
			} else if ps := q.Get("page"); ps != "" {
				if v, err := strconv.Atoi(ps); err == nil && v >= 1 {
					if v > maxQueryPagination {
						v = maxQueryPagination
					}
					offset = (v - 1) * limit
				}
			}
			status := q.Get("status")
			if status == "" && (q.Get("verified") == "true" || q.Get("verified") == "1") {
				status = "verified"
			}
			var minBytes, maxBytes int64
			switch strings.ToLower(strings.TrimSpace(q.Get("size"))) {
			case "lt10g":
				maxBytes = 10_000_000_000
			case "10g-50g":
				minBytes = 10_000_000_000
				maxBytes = 50_000_000_000
			case "50g-250g":
				minBytes = 50_000_000_000
				maxBytes = 250_000_000_000
			case "gt250g":
				minBytes = 250_000_000_000
			}
			if v, err := strconv.ParseInt(q.Get("min_bytes"), 10, 64); err == nil && v > 0 {
				minBytes = v
			}
			if v, err := strconv.ParseInt(q.Get("max_bytes"), 10, 64); err == nil && v > 0 {
				maxBytes = v
			}
			slim := q.Get("slim") == "1" || strings.EqualFold(q.Get("slim"), "true")
			includeSlices := q.Get("include_slices") == "1" || strings.EqualFold(q.Get("include_slices"), "true")
			officialOnly := q.Get("official") == "1" || strings.EqualFold(q.Get("official"), "true")
			dedupe := q.Get("dedupe") == "1" || strings.EqualFold(q.Get("dedupe"), "true")
			pageRes := store.SearchPaginated(catalog.QueryFilters{
				Query:         q.Get("q"),
				RepoType:      q.Get("type"),
				Status:        status,
				Health:        q.Get("health"),
				Tier:          tier,
				License:       q.Get("license"),
				Tag:           q.Get("tag"),
				Org:           q.Get("org"),
				Format:        q.Get("format"),
				MinBytes:      minBytes,
				MaxBytes:      maxBytes,
				OfficialOnly:  officialOnly,
				DedupeRepos:   dedupe,
				Slim:          slim,
				IncludeSlices: includeSlices,
				SortBy:        q.Get("sort"),
				Limit:         limit,
				Offset:        offset,
			})
			w.Header().Set("Cache-Control", "public, max-age=10")
			writeJSON(w, http.StatusOK, pageRes)

		case http.MethodPost:
			if cfg.readOnly {
				writeError(w, http.StatusForbidden, "gateway is running in read-only mirror mode")
				return
			}
			if !pubLimiter.allow(clientIP(r, cfg)) {
				writeError(w, http.StatusTooManyRequests, "rate limit exceeded for publishing")
				return
			}
			// Fast pre-decode auth rejection whenever write auth is configured (prevents 25 MiB pre-auth
			// JSON DoS and blocks unauthenticated replay of public witnessed manifests before parsing).
			if (cfg.publishToken != "" || len(cfg.trustedWitnesses) > 0) && !checkBearerToken(r, cfg.publishToken) {
				writeError(w, http.StatusForbidden, "publish requires valid Bearer publish token")
				return
			}
			var req struct {
				Manifest      manifest.Manifest `json:"manifest"`
				TorrentBase64 string            `json:"torrent_base64"`
				DHTRecord     *dhtkeep.Record   `json:"dht_record,omitempty"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 25<<20)).Decode(&req); err != nil {
				writeError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
				return
			}
			if len(req.Manifest.Attestations) > manifest.MaxAttestations {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("manifest exceeds maximum %d attestations", manifest.MaxAttestations))
				return
			}
			if req.Manifest.HasInvalidAttestation() {
				writeError(w, http.StatusBadRequest, "manifest contains an invalid, tampered, or non-canonical/small-order Ed25519 attestation")
				return
			}
			if !authorizePublish(r, &req.Manifest, cfg) {
				writeError(w, http.StatusForbidden, "publish requires valid Bearer publish token and trusted Ed25519 witness signature")
				return
			}
			if req.DHTRecord != nil {
				payload, _, derr := req.DHTRecord.VerifyForRepo(req.Manifest.RepoType, req.Manifest.RepoID, req.Manifest.Subset, cfg.trustedWitnesses)
				if derr != nil || !strings.EqualFold(payload.InfoHashV2, req.Manifest.InfoHashV2) {
					writeError(w, http.StatusBadRequest, "invalid or mismatched BEP-44 dht_record")
					return
				}
			}
			var tBytes []byte
			if req.TorrentBase64 != "" {
				var err error
				tBytes, err = base64.StdEncoding.DecodeString(req.TorrentBase64)
				if err != nil {
					writeError(w, http.StatusBadRequest, "invalid torrent_base64: "+err.Error())
					return
				}
			}
			entry, err := store.UpsertManifest(req.Manifest, tBytes)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			if req.DHTRecord != nil {
				if derr := store.UpsertDHTRecord(entry.Manifest.RepoType, entry.Manifest.RepoID, entry.Manifest.Subset, req.DHTRecord, cfg.trustedWitnesses); derr != nil {
					writeError(w, http.StatusBadRequest, derr.Error())
					return
				}
				if updated, ok := store.GetSubset(entry.Manifest.RepoType, entry.Manifest.RepoID, entry.Manifest.Subset); ok {
					entry = updated
				}
			}
			writeJSON(w, http.StatusCreated, entry)

		default:
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	})

	// Authenticated endpoint to attach or refresh pre-signed BEP-44 DHT envelopes on existing verified repos.
	// Accepts either a single record ({repo_type, repo_id, subset, dht_record}) or a batch ({records: [...]}) up to 100 items.
	mux.HandleFunc("/api/v1/dht/records", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		if cfg.readOnly {
			writeError(w, http.StatusForbidden, "gateway is running in read-only mirror mode")
			return
		}
		if !pubLimiter.allow(clientIP(r, cfg)) {
			writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
			return
		}
		if (cfg.publishToken != "" || len(cfg.trustedWitnesses) > 0) && !checkBearerToken(r, cfg.publishToken) {
			writeError(w, http.StatusForbidden, "dht record publish requires valid Bearer publish token")
			return
		}
		var req struct {
			RepoType  string                    `json:"repo_type"`
			RepoID    string                    `json:"repo_id"`
			Subset    string                    `json:"subset,omitempty"`
			DHTRecord *dhtkeep.Record           `json:"dht_record"`
			Records   []catalog.DHTRecordUpdate `json:"records,omitempty"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
		if len(req.Records) > 0 {
			if len(req.Records) > 100 {
				writeError(w, http.StatusBadRequest, "batch exceeds maximum 100 dht records per request")
				return
			}
			applied, errs := store.UpsertDHTRecordsBatch(req.Records, cfg.trustedWitnesses)
			if applied == 0 && len(errs) > 0 {
				writeError(w, http.StatusBadRequest, errs[0])
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  "ok",
				"applied": applied,
				"errors":  errs,
			})
			return
		}
		if err := store.UpsertDHTRecord(req.RepoType, req.RepoID, req.Subset, req.DHTRecord, cfg.trustedWitnesses); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "applied": 1})
	})

	mux.HandleFunc("/api/v1/repos/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/")
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) != 2 || parts[1] == "" {
			writeError(w, http.StatusBadRequest, "expected /api/v1/repos/{model|dataset}/{org/repo}")
			return
		}
		repoType, repoID := parts[0], parts[1]
		subset := strings.TrimSpace(r.URL.Query().Get("subset"))

		// Direct per-repo torrent download alias used by RSS/Torznab <enclosure> URLs:
		//   GET /api/v1/repos/{model|dataset}/{org}/{repo}/torrent[?subset=...]
		if strings.HasSuffix(repoID, "/torrent") && strings.Count(strings.TrimSuffix(repoID, "/torrent"), "/") == 1 &&
			(r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if !torrentLimiter.allow(clientIP(r, cfg)) {
				writeError(w, http.StatusTooManyRequests, "torrent download rate limit exceeded")
				return
			}
			actualRepoID := strings.TrimSuffix(repoID, "/torrent")
			entry, ok := store.GetSubset(repoType, actualRepoID, subset)
			if !ok || !entry.HasTorrentBlob {
				writeError(w, http.StatusNotFound, "verified torrent not found for this repository")
				return
			}
			hash := strings.ToLower(strings.TrimSpace(entry.Manifest.InfoHashV2))
			data, err := store.ReadTorrentBytes(hash)
			if err != nil {
				writeError(w, http.StatusNotFound, "torrent blob not yet uploaded for this infohash")
				return
			}
			etag := fmt.Sprintf(`"%s"`, hash)
			w.Header().Set("Content-Type", "application/x-bittorrent")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.torrent"`, hash))
			w.Header().Set("Cache-Control", "public, max-age=86400")
			w.Header().Set("ETag", etag)
			if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, etag) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(data)
			}
			return
		}

		switch r.Method {
		case http.MethodGet:
			if !repoDetailLimiter.allow(clientIP(r, cfg)) {
				writeError(w, http.StatusTooManyRequests, "repo lookup rate limit exceeded; retry shortly")
				return
			}
			fallbackFirst := r.URL.Query().Get("default_subset") == "1" || strings.EqualFold(r.URL.Query().Get("default_subset"), "true")
			entry, _, ok := store.GetSubsetWithSubsets(repoType, repoID, subset, fallbackFirst)
			if !ok {
				writeError(w, http.StatusNotFound, "repository not found in OpenFace catalog")
				return
			}
			writeJSON(w, http.StatusOK, entry)

		case http.MethodPatch:
			if cfg.readOnly {
				writeError(w, http.StatusForbidden, "gateway is running in read-only mirror mode")
				return
			}
			if !pubLimiter.allow(clientIP(r, cfg)) {
				writeError(w, http.StatusTooManyRequests, "admin rate limit exceeded")
				return
			}
			// Fail closed: PATCH requires a configured OPENFACE_ADMIN_TOKEN.
			if !checkAdminToken(r, cfg) {
				writeError(w, http.StatusForbidden, "PATCH requires valid Bearer admin token")
				return
			}
			var req struct {
				Tier    *int    `json:"tier"`
				Summary *string `json:"summary"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
				writeError(w, http.StatusBadRequest, "invalid JSON payload")
				return
			}
			if req.Tier == nil && req.Summary == nil {
				writeError(w, http.StatusBadRequest, "provide at least one of tier or summary")
				return
			}
			entry, err := store.UpdateMetadata(repoType, repoID, subset, req.Tier, req.Summary)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			if entry == nil {
				writeError(w, http.StatusNotFound, "repository not found in OpenFace catalog")
				return
			}
			writeJSON(w, http.StatusOK, entry)

		case http.MethodDelete:
			if cfg.readOnly {
				writeError(w, http.StatusForbidden, "gateway is running in read-only mirror mode")
				return
			}
			if !pubLimiter.allow(clientIP(r, cfg)) {
				writeError(w, http.StatusTooManyRequests, "admin rate limit exceeded")
				return
			}
			// Fail closed: DELETE requires a configured OPENFACE_ADMIN_TOKEN.
			if !checkAdminToken(r, cfg) {
				writeError(w, http.StatusForbidden, "DELETE requires valid Bearer admin token")
				return
			}
			deleted, err := store.Delete(repoType, repoID, subset)
			if err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
			if !deleted {
				writeError(w, http.StatusNotFound, "repository not found in OpenFace catalog")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":    "delisted",
				"repo_type": repoType,
				"repo_id":   repoID,
				"subset":    subset,
				"note":      "Removed from this gateway's editorial index and WebSeed redirector only; independent P2P swarms and volunteer disks are unaffected.",
			})

		default:
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	})

	mux.HandleFunc("/api/v1/torrents/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !torrentLimiter.allow(clientIP(r, cfg)) {
			writeError(w, http.StatusTooManyRequests, "torrent download rate limit exceeded")
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/api/v1/torrents/")
		hash := strings.ToLower(strings.TrimSuffix(name, ".torrent"))
		if !isHex64(hash) {
			writeError(w, http.StatusBadRequest, "invalid infohash_v2 (expected 64 lowercase hex characters)")
			return
		}
		data, err := store.ReadTorrentBytes(hash)
		if err != nil {
			writeError(w, http.StatusNotFound, "torrent blob not yet uploaded for this infohash")
			return
		}
		etag := fmt.Sprintf(`"%s"`, hash)
		w.Header().Set("Content-Type", "application/x-bittorrent")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.torrent"`, hash))
		w.Header().Set("Cache-Control", "public, max-age=86400, immutable")
		w.Header().Set("ETag", etag)
		if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	})

	mux.HandleFunc("/api/v1/swarm/endangered", func(w http.ResponseWriter, r *http.Request) {
		if !endangeredLimiter.allow(clientIP(r, cfg)) {
			writeError(w, http.StatusTooManyRequests, "endangered list rate limit exceeded; retry shortly")
			return
		}
		q := r.URL.Query()
		limit := 50
		if ls := q.Get("limit"); ls != "" {
			if v, err := strconv.Atoi(ls); err == nil && v > 0 && v <= 500 {
				limit = v
			}
		}
		verifiedOnly := q.Get("verified") == "true" || q.Get("verified") == "1"
		slim := q.Get("slim") == "1" || strings.EqualFold(q.Get("slim"), "true")
		includeSlices := q.Get("include_slices") == "1" || strings.EqualFold(q.Get("include_slices"), "true")
		items := store.Search(catalog.QueryFilters{
			Tier:          -1,
			VerifiedOnly:  verifiedOnly,
			Slim:          slim,
			IncludeSlices: includeSlices,
			SortBy:        "endangered",
			Limit:         limit,
		})
		writeJSON(w, http.StatusOK, map[string]any{
			"strategy": "endangered-first",
			"count":    len(items),
			"items":    items,
		})
	})

	mux.HandleFunc("/api/v1/swarm/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		srcIP := clientIP(r, cfg)
		if !hbLimiter.allow(srcIP) {
			writeError(w, http.StatusTooManyRequests, "heartbeat rate limit exceeded")
			return
		}
		var req struct {
			PeerID            string                `json:"peer_id"`
			Region            string                `json:"region"`
			InfoHashes        []string              `json:"infohashes"`
			Slices            []catalog.SliceReport `json:"slices,omitempty"`
			SyncingInfoHashes []string              `json:"syncing_infohashes,omitempty"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid heartbeat payload")
			return
		}
		updated := store.RecordHeartbeatV3(req.PeerID, req.Region, srcIP, req.InfoHashes, req.Slices, req.SyncingInfoHashes)
		allHashes := make([]string, 0, len(req.InfoHashes)+len(req.SyncingInfoHashes)+len(req.Slices))
		allHashes = append(allHashes, req.InfoHashes...)
		allHashes = append(allHashes, req.SyncingInfoHashes...)
		for _, sl := range req.Slices {
			if sl.InfoHash != "" {
				allHashes = append(allHashes, sl.InfoHash)
			}
		}
		heldMeta := store.LookupHeldMeta(allHashes)
		respPayload := map[string]any{
			"status":          "recorded",
			"peer_id":         req.PeerID,
			"matched_entries": updated,
		}
		if len(heldMeta) > 0 {
			respPayload["held_meta"] = heldMeta
		}
		writeJSON(w, http.StatusOK, respPayload)
	})

	mux.HandleFunc("/api/v1/archive/jobs/claim", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		if cfg.readOnly {
			writeError(w, http.StatusForbidden, "gateway is running in read-only mirror mode")
			return
		}
		if !pubLimiter.allow(clientIP(r, cfg)) {
			writeError(w, http.StatusTooManyRequests, "worker rate limit exceeded")
			return
		}
		if !authorizeWorker(r, cfg) {
			writeError(w, http.StatusForbidden, "worker claim requires valid Bearer publish token")
			return
		}
		var req struct {
			WorkerID string `json:"worker_id"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
		req.WorkerID = strings.TrimSpace(req.WorkerID)
		if len(req.WorkerID) > 64 {
			req.WorkerID = req.WorkerID[:64]
		}
		if req.WorkerID == "" {
			req.WorkerID = "anonymous-worker"
		}
		job, ok := store.ClaimNextArchiveJob(req.WorkerID)
		if !ok {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, http.StatusOK, job)
	})

	mux.HandleFunc("/api/v1/archive/jobs/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		if cfg.readOnly {
			writeError(w, http.StatusForbidden, "gateway is running in read-only mirror mode")
			return
		}
		if !pubLimiter.allow(clientIP(r, cfg)) {
			writeError(w, http.StatusTooManyRequests, "worker rate limit exceeded")
			return
		}
		if !authorizeWorker(r, cfg) {
			writeError(w, http.StatusForbidden, "worker completion requires valid Bearer publish token")
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/archive/jobs/")
		if !strings.HasSuffix(rest, "/complete") {
			writeError(w, http.StatusNotFound, "expected /api/v1/archive/jobs/{id}/complete")
			return
		}
		jobID := strings.TrimSuffix(rest, "/complete")
		var req struct {
			WorkerID string `json:"worker_id,omitempty"`
			Status   string `json:"status"`
			Error    string `json:"error"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		job, err := store.CompleteArchiveJobForWorker(jobID, req.WorkerID, req.Status, req.Error)
		if err != nil {
			switch {
			case errors.Is(err, catalog.ErrArchiveJobOwnership):
				writeError(w, http.StatusForbidden, err.Error())
			case errors.Is(err, catalog.ErrArchiveJobNotIndexing):
				writeError(w, http.StatusConflict, err.Error())
			case errors.Is(err, catalog.ErrArchiveJobNotFound):
				writeError(w, http.StatusNotFound, err.Error())
			default:
				writeError(w, http.StatusInternalServerError, err.Error())
			}
			return
		}
		writeJSON(w, http.StatusOK, job)
	})

	mux.HandleFunc("/api/v1/archive/jobs", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if !jobsReadLimiter.allow(clientIP(r, cfg)) {
				writeError(w, http.StatusTooManyRequests, "archive jobs read rate limit exceeded; retry shortly")
				return
			}
			jobs := store.ListArchiveJobs(50)
			writeJSON(w, http.StatusOK, map[string]any{
				"count": len(jobs),
				"items": jobs,
			})
		case http.MethodPost:
			if cfg.readOnly {
				writeError(w, http.StatusForbidden, "archive submissions are disabled on read-only mirrors")
				return
			}
			srcIP := clientIP(r, cfg)
			if !jobsLimiter.allow(srcIP) {
				writeError(w, http.StatusTooManyRequests, "archive submission rate limit exceeded; please retry in a minute")
				return
			}
			var req struct {
				RepoURL     string `json:"repo_url"`
				RepoID      string `json:"repo_id"`
				RepoType    string `json:"repo_type"`
				Revision    string `json:"revision"`
				SubmittedBy string `json:"submitted_by"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
				writeError(w, http.StatusBadRequest, "invalid JSON")
				return
			}
			repoType, repoID := normalizeHFInput(req.RepoType, req.RepoID, req.RepoURL)
			job, err := store.SubmitArchiveJobFromSource(repoType, repoID, req.Revision, req.SubmittedBy, srcIP)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusCreated, job)
		default:
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	})

	mux.HandleFunc("/api/v1/snapshot/catalog.jsonl", func(w http.ResponseWriter, r *http.Request) {
		if !snapshotLimiter.allow(clientIP(r, cfg)) {
			writeError(w, http.StatusTooManyRequests, "snapshot export rate limit exceeded; retry shortly")
			return
		}
		data, etag, err := store.ExportSnapshotJSONLWithETag()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="openface-catalog-snapshot.jsonl"`)
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("ETag", etag)
		w.Header().Set("Vary", "Accept-Encoding")
		if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && etagMatches(inm, etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		if acceptsGzip(r.Header.Get("Accept-Encoding")) {
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusOK)
			gz := gzip.NewWriter(w)
			_, _ = gz.Write(data)
			_ = gz.Close()
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})

	previewSvc := newPreviewService(store, cfg)
	mux.Handle("/api/v1/preview/", previewSvc)

	feedSvc := newFeedService(store, cfg)
	mux.HandleFunc("/api/v1/rss", feedSvc.handleRSS)
	mux.HandleFunc("/api/v1/feed.xml", feedSvc.handleRSS)
	mux.HandleFunc("/feed.xml", feedSvc.handleRSS)
	mux.HandleFunc("/api/v1/torznab", feedSvc.handleTorznab)

	nostrSvc := newNostrService(cfg, pubLimiter)
	mux.HandleFunc("/.well-known/nostr.json", nostrSvc.handleWellKnownNostr)
	mux.HandleFunc("/api/v1/nostr/events", nostrSvc.handleEvents)

	if webDir != "" {
		if fi, err := os.Stat(webDir); err == nil && fi.IsDir() {
			mux.Handle("/", serveStaticBuffered(webDir))
		}
	}

	return withSecurityHeaders(withCORS(withLogging(mux)))
}

// handleWebSeedRedirect translates standard BEP-19 multi-file WebSeed requests:
//   GET /ws/{type}/{org}/{repo}/{rev}/{torrent_root}/{file_path...}
// into a zero-bandwidth HTTP 302 redirect directly to Hugging Face's CDN resolve URL,
// strictly gated on active verified catalog entries (prevents open redirects and honors takedowns).
// For legacy BitTorrent v1 clients (e.g. Ubuntu 24.04 transmission-cli 4.0.5) that request
// BEP-47 alignment padding files (.pad/<len>) over HTTP WebSeed, it synthetically streams
// zero bytes with full RFC 7233 Range / 206 Partial Content support so boundary pieces succeed.
func handleWebSeedRedirect(w http.ResponseWriter, r *http.Request, store *catalog.Store, cfg apiConfig, padLimiter, padByteLimiter *rateLimiter) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/ws/")
	parts := strings.SplitN(trimmed, "/", 6)
	if len(parts) < 6 {
		http.Error(w, "expected /ws/{model|dataset}/{org}/{repo}/{rev}/{torrent_root}/{file_path}", http.StatusBadRequest)
		return
	}
	repoType, org, repo, rev, _, filePath := parts[0], parts[1], parts[2], parts[3], parts[4], parts[5]
	if repoType != "model" && repoType != "dataset" {
		http.Error(w, "invalid repo type", http.StatusBadRequest)
		return
	}
	if !isSafeSegment(org) || !isSafeSegment(repo) || !isSafeSegment(rev) {
		http.Error(w, "invalid repository identifier", http.StatusBadRequest)
		return
	}
	if strings.Contains(filePath, "..") || strings.ContainsAny(filePath, "\\\r\n?#") || filePath == "" {
		http.Error(w, "invalid file path", http.StatusBadRequest)
		return
	}

	// Only serve or redirect repositories currently active and verified in this gateway's catalog.
	maxPadLen := maxBEP47PadBytes
	if store != nil {
		repoMaxPad, ok := store.MaxPadLengthForRepo(repoType, org+"/"+repo, rev)
		if !ok {
			http.NotFound(w, r)
			return
		}
		if repoMaxPad > 0 && repoMaxPad < maxPadLen {
			maxPadLen = repoMaxPad
		}
	}

	// Synthesize BEP-47/BEP-52 zero-byte alignment padding files (.pad/<len>) with RFC 7233 Range
	// support so v1-only WebSeed clients (such as Ubuntu 24.04 transmission-cli 4.0.5) pass piece
	// verification on file boundaries without hitting 404.
	if strings.HasPrefix(filePath, ".pad/") {
		padLen, ok := parsePadLength(strings.TrimPrefix(filePath, ".pad/"))
		if !ok || padLen > maxPadLen {
			http.NotFound(w, r)
			return
		}
		ip := clientIP(r, cfg)
		if padLimiter != nil && !padLimiter.allow(ip) {
			http.Error(w, "pad webseed rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		if r.Method != http.MethodHead && padByteLimiter != nil {
			costKiB := int((padLen + 1023) / 1024)
			if costKiB < 1 {
				costKiB = 1
			}
			if !padByteLimiter.allowN(ip, costKiB) {
				http.Error(w, "pad webseed bandwidth limit exceeded", http.StatusTooManyRequests)
				return
			}
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "public, max-age=86400, immutable")
		w.Header().Set("X-OpenFace-WebSeed", "bep47-pad-zeros")
		http.ServeContent(w, r, "pad", time.Time{}, &zeroReadSeeker{size: padLen})
		return
	}

	base := strings.TrimRight(cfg.upstreamHF, "/")
	var target string
	if repoType == "dataset" {
		target = fmt.Sprintf("%s/datasets/%s/%s/resolve/%s/%s", base, url.PathEscape(org), url.PathEscape(repo), url.PathEscape(rev), escapePathSegments(filePath))
	} else {
		target = fmt.Sprintf("%s/%s/%s/resolve/%s/%s", base, url.PathEscape(org), url.PathEscape(repo), url.PathEscape(rev), escapePathSegments(filePath))
	}

	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("X-OpenFace-WebSeed", "bep19-redirect")
	http.Redirect(w, r, target, http.StatusFound)
}

const maxBEP47PadBytes int64 = 32 << 20 // 32 MiB upper bound (canonical piece length max is 32 MiB)

func parsePadLength(raw string) (int64, bool) {
	if raw == "" || len(raw) > 10 {
		return 0, false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 || n > maxBEP47PadBytes {
		return 0, false
	}
	return n, true
}

// zeroReadSeeker is an allocation-free io.ReadSeeker yielding N zero bytes (0x00)
// for RFC 7233 Range / 206 Partial Content synthesis of BEP-47 .pad/<len> files.
type zeroReadSeeker struct {
	size int64
	off  int64
}

func (z *zeroReadSeeker) Read(p []byte) (int, error) {
	if z.off >= z.size {
		return 0, io.EOF
	}
	rem := z.size - z.off
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	clear(p)
	z.off += int64(len(p))
	return len(p), nil
}

func (z *zeroReadSeeker) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = z.off + offset
	case io.SeekEnd:
		next = z.size + offset
	default:
		return 0, fmt.Errorf("invalid whence %d", whence)
	}
	if next < 0 {
		return 0, fmt.Errorf("negative seek offset %d", next)
	}
	z.off = next
	return next, nil
}

func isSafeSegment(s string) bool {
	if s == "" || len(s) > 200 || strings.Contains(s, "..") {
		return false
	}
	return !strings.ContainsAny(s, "/\\?#@\r\n\t ")
}

func escapePathSegments(p string) string {
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

func authorizePublish(r *http.Request, m *manifest.Manifest, cfg apiConfig) bool {
	if cfg.readOnly {
		return false
	}
	if len(cfg.trustedWitnesses) == 0 && cfg.publishToken == "" {
		return true
	}
	// Never treat a replayable public manifest attestation as sole publish authorization:
	// ALWAYS require a valid Bearer publish token whenever publish auth is configured.
	if !checkBearerToken(r, cfg.publishToken) {
		return false
	}
	// When trustedWitnesses is configured, ALSO require a valid canonical Ed25519 signature
	// from a trusted witness and reject manifests containing any invalid/tampered attestation.
	if len(cfg.trustedWitnesses) > 0 {
		if m == nil || m.HasInvalidAttestation() {
			return false
		}
		_, ok := m.VerifyTrustedWitness(cfg.trustedWitnesses)
		return ok
	}
	return true
}

func checkAdminToken(r *http.Request, cfg apiConfig) bool {
	// Never fall back to cfg.publishToken: worker nodes hold the publish token and must not
	// gain admin PATCH/DELETE control over the catalog. Admin writes stay disabled until set.
	return checkBearerToken(r, cfg.adminToken)
}

func authorizeWorker(r *http.Request, cfg apiConfig) bool {
	if cfg.readOnly {
		return false
	}
	if len(cfg.trustedWitnesses) == 0 && cfg.publishToken == "" {
		return true
	}
	return checkBearerToken(r, cfg.publishToken)
}

func checkBearerToken(r *http.Request, secret string) bool {
	if secret == "" {
		return false
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(auth, "Bearer ") {
		return false
	}
	provided := strings.TrimPrefix(auth, "Bearer ")
	return subtle.ConstantTimeCompare([]byte(provided), []byte(secret)) == 1
}

func isHex64(s string) bool {
	if len(s) != 64 {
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

func parseKeySet(csv string) map[string]bool {
	out := make(map[string]bool)
	for _, raw := range strings.Split(csv, ",") {
		k := strings.ToLower(strings.TrimSpace(raw))
		if len(k) == 64 {
			out[k] = true
		}
	}
	return out
}

// Simple fixed-window per-IP rate limiter (zero external deps).
type rateLimiter struct {
	mu             sync.Mutex
	limit          int
	window         time.Duration
	sweepThreshold int
	maxBuckets     int
	evictTarget    int
	buckets        map[string]*ipBucket
}

type ipBucket struct {
	count int
	reset time.Time
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{
		limit:          limit,
		window:         window,
		sweepThreshold: 10000,
		maxBuckets:     20000,
		evictTarget:    15000,
		buckets:        make(map[string]*ipBucket),
	}
}

func rateLimitKey(ipStr string) string {
	ipStr = strings.TrimSpace(ipStr)
	if host, _, err := net.SplitHostPort(ipStr); err == nil {
		ipStr = host
	}
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return ipStr
	}
	if ip4 := ip.To4(); ip4 != nil {
		return ip4.String()
	}
	// Group IPv6 addresses by /64 prefix so a single IPv6 host cannot rotate addresses to bypass limits.
	ip16 := ip.To16()
	if ip16 != nil {
		masked := make(net.IP, net.IPv6len)
		copy(masked[:8], ip16[:8])
		return masked.String() + "/64"
	}
	return ipStr
}

func (rl *rateLimiter) allow(ip string) bool {
	return rl.allowN(ip, 1)
}

func (rl *rateLimiter) allowN(ip string, n int) bool {
	if n <= 0 {
		return true
	}
	key := rateLimitKey(ip)
	rl.mu.Lock()
	defer rl.mu.Unlock()
	now := time.Now()
	sweepAt := rl.sweepThreshold
	if sweepAt <= 0 {
		sweepAt = 10000
	}
	maxCap := rl.maxBuckets
	if maxCap <= 0 {
		maxCap = 20000
	}
	targetCap := rl.evictTarget
	if targetCap <= 0 || targetCap >= maxCap {
		targetCap = (maxCap * 3) / 4
	}
	// Prevent unbounded map growth without wiping active attacker counters.
	if len(rl.buckets) > sweepAt {
		for k, v := range rl.buckets {
			if now.After(v.reset) {
				delete(rl.buckets, k)
			}
		}
		if len(rl.buckets) > maxCap {
			// Evict oldest-resetting buckets deterministically rather than random map order.
			type bucketAge struct {
				key   string
				reset time.Time
			}
			ages := make([]bucketAge, 0, len(rl.buckets))
			for k, v := range rl.buckets {
				if k == key {
					continue
				}
				ages = append(ages, bucketAge{key: k, reset: v.reset})
			}
			sort.Slice(ages, func(i, j int) bool {
				if !ages[i].reset.Equal(ages[j].reset) {
					return ages[i].reset.Before(ages[j].reset)
				}
				return ages[i].key < ages[j].key
			})
			evict := len(rl.buckets) - targetCap
			if evict > len(ages) {
				evict = len(ages)
			}
			for i := 0; i < evict; i++ {
				delete(rl.buckets, ages[i].key)
			}
		}
	}
	b, ok := rl.buckets[key]
	if !ok || now.After(b.reset) {
		if n > rl.limit {
			return false
		}
		rl.buckets[key] = &ipBucket{count: n, reset: now.Add(rl.window)}
		return true
	}
	if b.count+n > rl.limit {
		return false
	}
	b.count += n
	return true
}

// Official Cloudflare edge IPv4 & IPv6 CIDR ranges (https://www.cloudflare.com/ips/).
// When OPENFACE_TRUST_CLOUDFLARE=true, CF-Connecting-IP is ONLY honored if the direct peer
// connecting to our reverse proxy belongs to Cloudflare's IP space, preventing origin-bypass
// IP spoofing (e.g. direct requests to the VPS IP with forged CF-Connecting-IP headers).
var cloudflareCIDRs = parseCIDRs([]string{
	"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22",
	"141.101.64.0/18", "108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20",
	"197.234.240.0/22", "198.41.128.0/17", "162.158.0.0/15", "104.16.0.0/13",
	"104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
	"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32",
	"2405:8100::/32", "2a06:98c0::/29", "2c0f:f248::/32",
})

func parseCIDRs(cidrs []string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		if _, ipNet, err := net.ParseCIDR(c); err == nil {
			out = append(out, ipNet)
		}
	}
	return out
}

func isCloudflareIP(ipStr string) bool {
	ipStr = strings.TrimSpace(ipStr)
	if host, _, err := net.SplitHostPort(ipStr); err == nil {
		ipStr = host
	}
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}
	for _, n := range cloudflareCIDRs {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func isIPInCIDRs(ipStr string, cidrs []*net.IPNet) bool {
	// Fail closed when no trusted proxy CIDRs are configured.
	if len(cidrs) == 0 {
		return false
	}
	ipStr = strings.TrimSpace(ipStr)
	if host, _, err := net.SplitHostPort(ipStr); err == nil {
		ipStr = host
	}
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}
	for _, n := range cidrs {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func clientIP(r *http.Request, cfg apiConfig) string {
	remoteHost := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(remoteHost); err == nil {
		remoteHost = host
	}
	directPeer := ""
	if cfg.trustProxy && isIPInCIDRs(remoteHost, cfg.trustedProxyCIDRs) {
		// Prefer X-Real-IP set directly by Caddy (`header_up X-Real-IP {remote_host}`),
		// falling back to the RIGHTMOST valid X-Forwarded-For IP appended by the trusted proxy.
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" && net.ParseIP(xri) != nil {
			directPeer = xri
		} else if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				if ip := strings.TrimSpace(parts[i]); ip != "" && net.ParseIP(ip) != nil {
					directPeer = ip
					break
				}
			}
		}
	}
	if directPeer == "" {
		directPeer = remoteHost
	}
	if cfg.trustCloudflare && isCloudflareIP(directPeer) {
		if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" && net.ParseIP(cf) != nil {
			return cf
		}
	}
	return directPeer
}

func serveStaticBuffered(webDir string) http.Handler {
	absRoot, _ := filepath.Abs(webDir)
	rootPrefix := absRoot + string(filepath.Separator)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if strings.ContainsAny(r.URL.Path, "\\\x00") {
			http.NotFound(w, r)
			return
		}
		rel := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if rel == "" {
			rel = "index.html"
		}
		// Never expose hidden dotfiles (.env, .DS_Store, .git) via static handler on any OS.
		for _, seg := range strings.Split(rel, "/") {
			if seg == "" || strings.HasPrefix(seg, ".") {
				http.NotFound(w, r)
				return
			}
		}
		target := filepath.Join(absRoot, filepath.FromSlash(rel))
		if !strings.HasPrefix(target, rootPrefix) {
			http.NotFound(w, r)
			return
		}
		// Reject symlinks so static serving can never escape webDir.
		fi, err := os.Lstat(target)
		if err != nil || !fi.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		data, err := os.ReadFile(target)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		switch strings.ToLower(filepath.Ext(target)) {
		case ".html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		case ".css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		case ".js":
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		case ".json":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
		case ".svg":
			w.Header().Set("Content-Type", "image/svg+xml")
		case ".png":
			w.Header().Set("Content-Type", "image/png")
		case ".sh", ".ps1", ".txt":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		default:
			w.Header().Set("Content-Type", http.DetectContentType(data))
		}
		sum := sha256.Sum256(data)
		etag := `W/"` + hex.EncodeToString(sum[:8]) + `"`
		w.Header().Set("ETag", etag)
		if strings.ToLower(filepath.Ext(target)) == ".html" {
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=300")
		}
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	})
}

func syncMirrorOnce(ctx context.Context, client *http.Client, store *catalog.Store, upstream string) (int, int, error) {
	return syncMirrorOnceVerified(ctx, client, store, upstream, nil, false, false)
}

func syncMirrorOnceVerified(ctx context.Context, client *http.Client, store *catalog.Store, upstream string, trustedWitnesses map[string]bool, enforceWitness bool, reconcileRemovals bool) (int, int, error) {
	base := strings.TrimRight(strings.TrimSpace(upstream), "/")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return 0, 0, fmt.Errorf("invalid upstream mirror URL %q (must use http or https)", upstream)
	}
	hostLower := strings.ToLower(u.Hostname())
	isLocal := hostLower == "localhost" || hostLower == "127.0.0.1" || hostLower == "::1" || strings.HasSuffix(hostLower, ".test")
	if u.Scheme == "http" && !isLocal && !strings.HasSuffix(hostLower, ".onion") {
		return 0, 0, fmt.Errorf("refusing cleartext http:// upstream mirror %q (use https://)", upstream)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/snapshot/catalog.jsonl", nil)
	if err != nil {
		return 0, 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return 0, 0, fmt.Errorf("snapshot HTTP %d", resp.StatusCode)
	}
	const maxSnapBytes = 100 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSnapBytes+1))
	resp.Body.Close()
	if err != nil {
		return 0, 0, err
	}
	if len(raw) > maxSnapBytes {
		return 0, 0, fmt.Errorf("upstream snapshot exceeded %d byte safety limit", maxSnapBytes)
	}
	imported, err := store.ImportSnapshotJSONLVerified(raw, trustedWitnesses, enforceWitness, reconcileRemovals)
	if err != nil {
		return 0, 0, err
	}

	// Best-effort sync of upstream aggregate active node counts so read-only mirrors
	// report accurate global active_seed_nodes / active_syncing_nodes in /api/v1/stats and /metrics.
	if statsReq, sErr := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/stats", nil); sErr == nil {
		if statsResp, dErr := client.Do(statsReq); dErr == nil {
			if statsResp.StatusCode == http.StatusOK {
				var upStats catalog.Stats
				if decErr := json.NewDecoder(io.LimitReader(statsResp.Body, 1<<20)).Decode(&upStats); decErr == nil {
					store.SetUpstreamSwarmStats(upStats.ActiveSeedNodes, upStats.ActiveSyncingNodes, time.Now().UTC())
				}
			}
			statsResp.Body.Close()
		}
	}

	// Fetch and cryptographically verify any missing .torrent blobs so this mirror can
	// serve /api/v1/torrents/{hash}.torrent and seeders independently of upstream.
	missing := store.MissingTorrentInfoHashes()
	mirroredTorrents := 0
	for _, ih := range missing {
		tReq, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/api/v1/torrents/%s.torrent", base, ih), nil)
		if err != nil {
			continue
		}
		tResp, err := client.Do(tReq)
		if err != nil {
			continue
		}
		if tResp.StatusCode != http.StatusOK {
			tResp.Body.Close()
			continue
		}
		const maxTorBytes = 32 << 20
		tb, readErr := io.ReadAll(io.LimitReader(tResp.Body, maxTorBytes+1))
		tResp.Body.Close()
		if readErr != nil || len(tb) == 0 || len(tb) > maxTorBytes {
			continue
		}
		if err := store.SaveTorrentBlob(ih, tb); err != nil {
			log.Printf("[mirror-sync] rejected tampered/invalid torrent %s from %s: %v", ih[:12], base, err)
			continue
		}
		mirroredTorrents++
	}
	return imported, mirroredTorrents, nil
}

func runMirrorSyncLoop(ctx context.Context, store *catalog.Store, nostrStore *nostrEventStore, upstream string, trustedWitnesses map[string]bool, enforceWitness bool) {
	client := &http.Client{
		Timeout: 60 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			if req.URL.Scheme != "https" {
				return fmt.Errorf("refusing non-HTTPS redirect to %s", req.URL.Scheme)
			}
			h := strings.TrimRight(strings.ToLower(req.URL.Hostname()), ".")
			if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
				return fmt.Errorf("refusing redirect to local host %q", h)
			}
			if ip := net.ParseIP(h); ip != nil && fastfetch.IsBlockedIP(ip, false) {
				return fmt.Errorf("refusing redirect to private/reserved IP %q", h)
			}
			return nil
		},
	}
	syncOnce := func() {
		n, tCount, err := syncMirrorOnceVerified(ctx, client, store, upstream, trustedWitnesses, enforceWitness, true)
		if err != nil {
			log.Printf("[mirror-sync] sync from %s failed: %v", upstream, err)
			return
		}
		log.Printf("[mirror-sync] synced %d catalog entries (%d new verified .torrent blobs, witness_enforced=%v) from %s",
			n, tCount, enforceWitness, upstream)
		if nostrStore != nil {
			nSynced, nErr := syncUpstreamNostrEventsOnce(ctx, client, nostrStore, upstream)
			if nErr != nil {
				log.Printf("[mirror-sync] upstream nostr event sync from %s failed: %v", upstream, nErr)
			} else if nSynced > 0 {
				log.Printf("[mirror-sync] synced %d verified NIP-35 Nostr event(s) from %s", nSynced, upstream)
			}
		}
	}

	syncOnce()
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			syncOnce()
		}
	}
}

func runTrackerScrapeLoop(ctx context.Context, store *catalog.Store) {
	var udpTrackers []string
	for _, tr := range torrentpack.DefaultTrackers {
		if strings.HasPrefix(tr, "udp://") {
			udpTrackers = append(udpTrackers, tr)
		}
	}
	if len(udpTrackers) == 0 {
		return
	}

	scrape := func() {
		hashes := store.ListInfoHashesV1()
		if len(hashes) == 0 {
			return
		}

		// Query ALL configured UDP trackers concurrently (one worker per tracker reusing its
		// BEP-15 connection_id across 74-hash batches with per-tracker circuit breaking) and
		// take max(seeders) / max(leechers) per infohash so peers on any public tracker count.
		sctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		rawMerged, responded := tracker.ScrapeAllUDP(sctx, udpTrackers, hashes)

		if len(rawMerged) == 0 {
			log.Printf("[tracker-scrape] warning: 0/%d UDP trackers responded for %d verified swarms", len(udpTrackers), len(hashes))
			return
		}

		merged := make(map[string]catalog.TrackerCounts, len(rawMerged))
		maxSeeders := 0
		totSeeders := 0
		totLeechers := 0
		for h, res := range rawMerged {
			merged[h] = catalog.TrackerCounts{
				Seeders:  res.Seeders,
				Leechers: res.Leechers,
			}
			if res.Seeders > maxSeeders {
				maxSeeders = res.Seeders
			}
			totSeeders += res.Seeders
			totLeechers += res.Leechers
		}
		store.UpdateTrackerScrapeBatch(merged)

		log.Printf("[tracker-scrape] scraped %d verified swarms across %d/%d UDP trackers (max_seeders=%d, total_seeders=%d, active_downloads=%d)",
			len(merged), len(responded), len(udpTrackers), maxSeeders, totSeeders, totLeechers)
	}

	// Scrape immediately shortly after startup so live BitTorrent swarm counts appear within seconds.
	select {
	case <-ctx.Done():
		return
	case <-time.After(3 * time.Second):
		scrape()
	}

	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			scrape()
		}
	}
}

func normalizeHFInput(repoType, repoID, repoURL string) (string, string) {
	raw := strings.TrimSpace(repoID)
	if raw == "" {
		raw = strings.TrimSpace(repoURL)
	}
	raw = strings.TrimPrefix(raw, "https://huggingface.co/")
	raw = strings.TrimPrefix(raw, "http://huggingface.co/")
	raw = strings.TrimPrefix(raw, "huggingface.co/")
	if strings.HasPrefix(raw, "datasets/") {
		repoType = "dataset"
		raw = strings.TrimPrefix(raw, "datasets/")
	}
	parts := strings.Split(strings.Trim(raw, "/"), "/")
	if len(parts) >= 2 {
		raw = parts[0] + "/" + parts[1]
	}
	if repoType != "dataset" {
		repoType = "model"
	}
	return repoType, raw
}

func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; font-src 'self'; img-src 'self' data:; connect-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Public catalog reads stay cross-origin readable. Writes receive no CORS grant so a
		// hostile web page cannot turn visitors' browsers into fake seeders or job spam.
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// Simple POSTs (e.g. text/plain) skip CORS preflight, so also refuse any non-GET/HEAD
		// request that a browser marks as cross-site or sends with a foreign/opaque Origin.
		// CLI, worker, and seeder clients send neither header and are unaffected.
		if r.Method != http.MethodGet && r.Method != http.MethodHead && isCrossSiteBrowserRequest(r) {
			writeError(w, http.StatusForbidden, "cross-origin writes are not accepted")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isCrossSiteBrowserRequest(r *http.Request) bool {
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
		return true
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return true // includes opaque "null" origin from sandboxed iframes
	}
	return !sameHostWithDefaultPort(u.Host, r.Host, u.Scheme)
}

func sameHostWithDefaultPort(originHost, reqHost, scheme string) bool {
	norm := func(h, defPort string) string {
		h = strings.ToLower(strings.TrimSpace(h))
		if host, port, err := net.SplitHostPort(h); err == nil {
			if port == defPort {
				if strings.Contains(host, ":") {
					return "[" + host + "]"
				}
				return host
			}
			return h
		}
		return h
	}
	defPort := "80"
	if strings.EqualFold(scheme, "https") {
		defPort = "443"
	}
	return norm(originHost, defPort) == norm(reqHost, defPort)
}

func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/ws/") {
			log.Printf("[api] %s %q (%s)", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
		}
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func etagMatches(ifNoneMatch, current string) bool {
	if ifNoneMatch == "*" {
		return true
	}
	norm := func(v string) string {
		v = strings.TrimSpace(v)
		v = strings.TrimPrefix(v, "W/")
		return strings.TrimSpace(v)
	}
	want := norm(current)
	for _, part := range strings.Split(ifNoneMatch, ",") {
		if norm(part) == want {
			return true
		}
	}
	return false
}

func acceptsGzip(acceptEncoding string) bool {
	for _, part := range strings.Split(acceptEncoding, ",") {
		tok := strings.TrimSpace(strings.ToLower(part))
		if tok == "" {
			continue
		}
		name, rest, hasParams := strings.Cut(tok, ";")
		if strings.TrimSpace(name) != "gzip" {
			continue
		}
		if hasParams && strings.Contains(strings.ReplaceAll(rest, " ", ""), "q=0") &&
			!strings.Contains(strings.ReplaceAll(rest, " ", ""), "q=0.") {
			return false
		}
		return true
	}
	return false
}

// runDHTRepublishLoop periodically refreshes all verified pre-signed BEP-44 DHT pointers
// stored in the catalog onto Mainline BitTorrent DHT with zero private keys on the server.
func runDHTRepublishLoop(ctx context.Context, store *catalog.Store) {
	srv, err := dhtkeep.StartServer(ctx, ":0", nil)
	if err != nil {
		log.Printf("[openface-dht] failed to start BEP-44 DHT republisher: %v", err)
		return
	}
	defer srv.Close()
	log.Printf("[openface-dht] keyless BEP-44 Mainline DHT republisher active (interval=45m, 0 private keys on host)")

	republishAll := func() {
		recs := store.ListDHTRecords()
		if len(recs) == 0 {
			return
		}
		// Spread puts gently across the 45m window (1.5s–5s per record) so small VPSes keep
		// UDP conntrack tables (<1,000 entries), CPU (<0.5%), and bandwidth (<3 KB/s) tiny.
		pace := (40 * time.Minute) / time.Duration(len(recs))
		if pace < 1500*time.Millisecond {
			pace = 1500 * time.Millisecond
		}
		if pace > 5*time.Second {
			pace = 5 * time.Second
		}
		okCount := 0
		for _, rec := range recs {
			if ctx.Err() != nil {
				return
			}
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			_, perr := dhtkeep.PutRecord(pctx, srv, rec)
			cancel()
			if perr == nil {
				okCount++
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(pace):
			}
		}
		log.Printf("[openface-dht] BEP-44 republish sweep complete: %d/%d verified pointers refreshed on Mainline DHT (pace=%s)",
			okCount, len(recs), pace.Round(100*time.Millisecond))
	}

	if len(store.ListDHTRecords()) == 0 {
		// Give newly booted read-only mirrors a brief window to complete initial snapshot sync.
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
	republishAll()
	ticker := time.NewTicker(45 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			republishAll()
		}
	}
}

func probeUpstreamRepo(ctx context.Context, client *http.Client, upstreamHF, repoType, repoID string) (status, latestRev string, retryAfter time.Duration, err error) {
	base := strings.TrimRight(strings.TrimSpace(upstreamHF), "/")
	if base == "" {
		base = "https://huggingface.co"
	}
	kind := "models"
	if strings.EqualFold(repoType, "dataset") {
		kind = "datasets"
	}
	parts := strings.Split(strings.Trim(strings.TrimSpace(repoID), "/"), "/")
	if len(parts) != 2 {
		return "", "", 0, fmt.Errorf("invalid repo id %q", repoID)
	}
	endpoint := fmt.Sprintf("%s/api/%s/%s/%s?expand[]=sha&expand[]=gated", base, kind, url.PathEscape(parts[0]), url.PathEscape(parts[1]))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", "", 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "openface-canary/0.4 (+https://openface.co)")

	resp, err := client.Do(req)
	if err != nil {
		return "", "", 0, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		var meta struct {
			SHA   string `json:"sha"`
			Gated any    `json:"gated"`
		}
		if derr := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&meta); derr != nil {
			return "", "", 0, derr
		}
		// Hugging Face returns `"gated": "auto"` or `"gated": "manual"` on gated repos even on HTTP 200.
		if isHFGatedField(meta.Gated) {
			return catalog.UpstreamGated, strings.TrimSpace(meta.SHA), 0, nil
		}
		return catalog.UpstreamAlive, strings.TrimSpace(meta.SHA), 0, nil
	case http.StatusNotFound, http.StatusGone, http.StatusUnavailableForLegalReasons:
		return catalog.UpstreamDeleted, "", 0, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return catalog.UpstreamGated, "", 0, nil
	case http.StatusTooManyRequests:
		wait := 120 * time.Second
		if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
			if secs, convErr := strconv.Atoi(ra); convErr == nil {
				if secs < 10 {
					secs = 10
				} else if secs > 900 {
					secs = 900
				}
				wait = time.Duration(secs) * time.Second
			}
		}
		return "", "", wait, fmt.Errorf("upstream rate limited (HTTP 429)")
	default:
		return "", "", 0, fmt.Errorf("upstream transient HTTP %d", resp.StatusCode)
	}
}

func isHFGatedField(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s != "" && s != "false" && s != "0" && s != "none"
	default:
		return false
	}
}

func runUpstreamCanaryLoop(ctx context.Context, store *catalog.Store, upstreamHF string, interval time.Duration) {
	client := &http.Client{Timeout: 12 * time.Second}
	const (
		minRecheckAge = 30 * time.Minute
		errorBackoff  = 20 * time.Minute
	)
	skipUntil := make(map[string]time.Time)
	log.Printf("[upstream-canary] monitoring upstream availability (interval=%s, min_recheck=%s, confirmations=%d/%s)",
		interval, minRecheckAge, catalog.CanaryMinConfirmations, catalog.CanaryMinConfirmSpan)

	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		now := time.Now().UTC()
		for k, until := range skipUntil {
			if !now.Before(until) {
				delete(skipUntil, k)
			}
		}

		nextWait := interval
		repoType, repoID, ok := store.NextCanaryTarget(now, minRecheckAge, skipUntil)
		if ok {
			pctx, cancel := context.WithTimeout(ctx, 12*time.Second)
			obs, latestRev, retryAfter, err := probeUpstreamRepo(pctx, client, upstreamHF, repoType, repoID)
			cancel()
			if err != nil {
				// Back off this single failing repo so it never head-of-line starves the catalog.
				skipKey := strings.ToLower(repoType + ":" + strings.Trim(repoID, "/"))
				skipUntil[skipKey] = time.Now().UTC().Add(errorBackoff)
				if retryAfter > nextWait {
					nextWait = retryAfter
				}
			} else if obs != "" {
				changed, confirmed := store.RecordUpstreamCheck(repoType, repoID, obs, latestRev, time.Now().UTC())
				if changed && catalog.IsRescuedUpstream(confirmed) {
					log.Printf("[upstream-canary] RESCUED CONFIRMED: %s/%s is %s upstream — promoted to rescue priority",
						repoType, repoID, confirmed)
				}
			}
		}
		timer.Reset(nextWait)
	}
}
