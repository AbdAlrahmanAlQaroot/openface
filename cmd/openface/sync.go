package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/anacrolix/dht/v2/bep44"
	"github.com/anacrolix/dht/v2/exts/getput"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/dhtkeep"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/mirror"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/snapshotcache"
	"github.com/openface-ai/openface/pkg/syndicate"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

type syncDHTOptions struct {
	UseDHT              bool
	APIURL              string
	OutDir              string
	CacheDir            string
	TrustedWitnessesCSV string
	Timeout             time.Duration
	AsJSON              bool
	HTTPClient          *http.Client
	Out                 io.Writer
	// Optional testable hooks (default to live Mainline DHT + BitTorrent engine when nil).
	FetchRecordFromDHTFn func(ctx context.Context, trustedKeys map[string]bool) (*dhtkeep.Record, error)
	DownloadCatalogGZFn  func(ctx context.Context, payload *syndicate.CatalogDHTPayload, torrentBytes []byte, magnetURI string) ([]byte, error)
}

type syncDHTSummary struct {
	Source          string    `json:"source"`
	WitnessLabel    string    `json:"witness"`
	Seq             int64     `json:"seq"`
	InfoHashV2      string    `json:"infohash_v2"`
	InfoHashV1      string    `json:"infohash_v1,omitempty"`
	VerifiedEntries int       `json:"verified_entries"`
	RejectedEntries int       `json:"rejected_entries"`
	CachePath       string    `json:"cache_path"`
	OutDir          string    `json:"out_dir,omitempty"`
	SyncedAt        time.Time `json:"synced_at"`
}

func cmdSync(args []string) error {
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	useDHT := fs.Bool("dht", false, "Sync catalog snapshot via signed BEP-44 DHT pointer + BitTorrent catalog.jsonl.gz")
	var apiURL string
	fs.StringVar(&apiURL, "api", "https://openface.co", "OpenFace catalog API URL (used for /api/v1/dht/catalog pointer + .torrent acceleration; empty = pure DHT)")
	fs.StringVar(&apiURL, "catalog", "https://openface.co", "Alias for --api")
	outDir := fs.String("out", "", "Optional output directory to also write verified catalog.jsonl.gz")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex)")
	timeout := fs.Duration("timeout", 60*time.Second, "Timeout for DHT lookup and BitTorrent catalog download")
	asJSON := fs.Bool("json", false, "Output sync summary as JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	if !*useDHT {
		return fmt.Errorf("usage: openface sync --dht [--api <url>] [--out <dir>] [--trusted-witnesses <hex>] [--json]")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	_, err := runSyncDHT(ctx, syncDHTOptions{
		UseDHT:              *useDHT,
		APIURL:              apiURL,
		OutDir:              *outDir,
		TrustedWitnessesCSV: *trustedWitnesses,
		Timeout:             *timeout,
		AsJSON:              *asJSON,
		Out:                 os.Stdout,
	})
	return err
}

func runSyncDHT(ctx context.Context, opts syncDHTOptions) (*syncDHTSummary, error) {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	if !opts.UseDHT {
		return nil, errors.New("sync requires --dht")
	}

	var trustedKeys map[string]bool
	if strings.TrimSpace(opts.TrustedWitnessesCSV) != "" {
		var err error
		trustedKeys, err = manifest.ParseTrustedWitnessKeysStrict(opts.TrustedWitnessesCSV)
		if err != nil {
			return nil, fmt.Errorf("invalid --trusted-witnesses: %w", err)
		}
	} else {
		trustedKeys, _ = manifest.ResolveTrustedWitnessKeys(opts.APIURL, "")
		if len(trustedKeys) == 0 {
			trustedKeys = manifest.DefaultTrustedWitnessSet()
		}
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	opCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIURL), "/")
	client := opts.HTTPClient
	if client == nil {
		allowLocal, _, allowedLocalHost := catalogAllowsLocalOrigin(apiBase)
		client = fastfetch.NewSafeClient(allowLocal, 4, allowedLocalHost)
		client.Timeout = 20 * time.Second
	}

	type verifiedCatalogCandidate struct {
		rec          *dhtkeep.Record
		payload      *syndicate.CatalogDHTPayload
		witnessLabel string
		source       string
		hintedMagnet string
	}

	// 1. Fetch & cryptographically verify BEP-44 catalog pointer from HTTP mirror and/or Mainline DHT.
	// Never let an unverified or stale HTTP mirror shadow a higher-Seq verified Mainline DHT record.
	var httpCand *verifiedCatalogCandidate
	var httpVerifyErr error
	if apiBase != "" {
		if httpRec, mag, herr := fetchCatalogDHTPointerHTTP(opCtx, client, apiBase); herr == nil && httpRec != nil {
			if p, w, verr := syndicate.VerifyCatalogDHTRecord(httpRec, trustedKeys); verr == nil {
				httpCand = &verifiedCatalogCandidate{
					rec:          httpRec,
					payload:      p,
					witnessLabel: w,
					source:       "http-dht-catalog",
					hintedMagnet: mag,
				}
			} else {
				httpVerifyErr = verr
			}
		}
	}

	var dhtCand *verifiedCatalogCandidate
	var dhtErr error
	var dhtVerifyErr error
	shouldQueryDHT := httpCand == nil || opts.FetchRecordFromDHTFn != nil || opts.HTTPClient == nil
	if shouldQueryDHT {
		dhtFn := opts.FetchRecordFromDHTFn
		if dhtFn == nil {
			dhtFn = lookupCatalogRecordFromMainlineDHT
		}
		dhtCtx := opCtx
		var dhtCancel context.CancelFunc
		if httpCand != nil && opts.FetchRecordFromDHTFn == nil {
			// When HTTP already returned a verified pointer in live mode, bound the extra
			// Mainline DHT freshness cross-check so a firewalled UDP path doesn't stall sync.
			grace := 5 * time.Second
			if timeout/3 < grace && timeout/3 > 0 {
				grace = timeout / 3
			}
			dhtCtx, dhtCancel = context.WithTimeout(opCtx, grace)
		}
		dhtRec, derr := dhtFn(dhtCtx, trustedKeys)
		if dhtCancel != nil {
			dhtCancel()
		}
		if derr != nil {
			dhtErr = derr
		} else if dhtRec != nil {
			if p, w, verr := syndicate.VerifyCatalogDHTRecord(dhtRec, trustedKeys); verr == nil {
				dhtCand = &verifiedCatalogCandidate{
					rec:          dhtRec,
					payload:      p,
					witnessLabel: w,
					source:       "mainline-dht",
				}
			} else {
				dhtVerifyErr = verr
			}
		}
	}

	// 2. Choose the verified candidate with the highest Seq (fail closed if none verified).
	var winner *verifiedCatalogCandidate
	switch {
	case httpCand != nil && dhtCand != nil:
		if dhtCand.rec.Seq > httpCand.rec.Seq {
			winner = dhtCand
		} else {
			winner = httpCand
		}
	case dhtCand != nil:
		winner = dhtCand
	case httpCand != nil:
		winner = httpCand
	default:
		if dhtVerifyErr != nil {
			return nil, fmt.Errorf("SECURITY: rejected catalog DHT record: %w", dhtVerifyErr)
		}
		if httpVerifyErr != nil {
			return nil, fmt.Errorf("SECURITY: rejected catalog DHT record: %w", httpVerifyErr)
		}
		if dhtErr != nil {
			return nil, fmt.Errorf("resolve catalog BEP-44 pointer (%s): %w", syndicate.CatalogDHTSalt, dhtErr)
		}
		return nil, fmt.Errorf("resolve catalog BEP-44 pointer (%s): no verified record found", syndicate.CatalogDHTSalt)
	}

	rec := winner.rec
	payload := winner.payload
	witnessLabel := winner.witnessLabel
	source := winner.source
	hintedMagnet := winner.hintedMagnet

	// Enforce monotonic BEP-44 sequence number against last-verified local DHTSeq (anti-rollback).
	cacheDir := strings.TrimSpace(opts.CacheDir)
	if cacheDir == "" {
		cacheDir = snapshotcache.DefaultCacheDir()
	}
	if prevSeq := loadLastVerifiedCatalogDHTSeq(cacheDir); prevSeq > 0 && rec.Seq < prevSeq {
		return nil, fmt.Errorf("SECURITY: catalog DHT rollback rejected (got seq=%d < last verified seq=%d)", rec.Seq, prevSeq)
	}

	// 3. Optionally fetch canonical .torrent blob matching payload.InfoHashV2 to skip magnet metadata delay.
	var torrentBytes []byte
	if apiBase != "" {
		candidates := mirror.BuildCandidateList(apiBase, nil)
		for _, torrentPath := range []string{
			"/api/v1/snapshot/catalog.torrent",
			"/api/v1/torrents/" + payload.InfoHashV2 + ".torrent",
		} {
			if resp, _, gerr := mirror.GetWithFailover(opCtx, client, candidates, torrentPath); gerr == nil {
				if resp.StatusCode == http.StatusOK {
					raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
					if gotV1, gotV2, verr := torrentpack.VerifyTorrentInfoHashes(raw); verr == nil &&
						strings.EqualFold(gotV2, payload.InfoHashV2) &&
						(payload.InfoHashV1 == "" || strings.EqualFold(gotV1, payload.InfoHashV1)) {
						torrentBytes = raw
					}
				}
				resp.Body.Close()
			}
			if len(torrentBytes) > 0 {
				break
			}
		}
	}

	var webSeeds []string
	if apiBase != "" && isAllowedManifestWebSeed(apiBase+"/api/v1/snapshot/", false, "") {
		webSeeds = append(webSeeds, apiBase+"/api/v1/snapshot/")
	}
	magnetURI := torrentpack.BuildMagnetURI(payload.InfoHashV1, payload.InfoHashV2, syndicate.CatalogTorrentName, torrentpack.DefaultTrackers, webSeeds)
	if hintedMagnet != "" && strings.Contains(strings.ToLower(hintedMagnet), payload.InfoHashV2) {
		// Keep our strictly constructed magnet URI so untrusted webseeds/trackers are never injected.
	}

	// 4. Download catalog.jsonl.gz via BitTorrent (or test hook).
	dlFn := opts.DownloadCatalogGZFn
	if dlFn == nil {
		dlFn = downloadCatalogGZViaBitTorrent
	}
	gzBytes, err := dlFn(opCtx, payload, torrentBytes, magnetURI)
	if err != nil {
		return nil, fmt.Errorf("download catalog torrent %s: %w", payload.InfoHashV2[:12], err)
	}

	// 5. Decompress (anti-zip-bomb bounded) and verify EVERY entry's Ed25519 v2 witness signature!
	verifiedEntries, rejectedCount, err := syndicate.VerifyCatalogSnapshotGZ(gzBytes, trustedKeys)
	if err != nil {
		return nil, fmt.Errorf("SECURITY: catalog snapshot verification failed: %w", err)
	}

	// 6. Save verified JSONL snapshot + monotonic DHTSeq into local snapshotcache so offline search/find/verify work immediately.
	cachePath, err := saveVerifiedEntriesToSnapshotCache(cacheDir, verifiedEntries, rec.Seq)
	if err != nil {
		return nil, fmt.Errorf("save verified snapshot cache: %w", err)
	}

	if outDir := strings.TrimSpace(opts.OutDir); outDir != "" {
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return nil, fmt.Errorf("create --out dir: %w", err)
		}
		// Write strictly verified entries (re-encoded gzipped JSONL) — NEVER raw unverified bytes!
		verifiedGZ, err := encodeCatalogEntriesGZ(verifiedEntries)
		if err != nil {
			return nil, fmt.Errorf("encode verified catalog.jsonl.gz: %w", err)
		}
		if err := writeFileAtomic(filepath.Join(outDir, syndicate.CatalogSnapshotFilename), verifiedGZ, 0o644); err != nil {
			return nil, err
		}
		if len(torrentBytes) > 0 && rejectedCount == 0 {
			_ = writeFileAtomic(filepath.Join(outDir, "catalog.torrent"), torrentBytes, 0o644)
		}
	}

	summary := &syncDHTSummary{
		Source:          source,
		WitnessLabel:    witnessLabel,
		Seq:             rec.Seq,
		InfoHashV2:      payload.InfoHashV2,
		InfoHashV1:      payload.InfoHashV1,
		VerifiedEntries: len(verifiedEntries),
		RejectedEntries: rejectedCount,
		CachePath:       cachePath,
		OutDir:          strings.TrimSpace(opts.OutDir),
		SyncedAt:        time.Now().UTC().Truncate(time.Second),
	}

	if opts.AsJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return summary, enc.Encode(summary)
	}

	fmt.Fprintf(out, "[OK] Catalog synced via %s (Ed25519 witness: %s, seq=%d)\n", summary.Source, summary.WitnessLabel, summary.Seq)
	fmt.Fprintf(out, "     InfoHash v2 : %s\n", summary.InfoHashV2)
	fmt.Fprintf(out, "     Entries     : %d verified (%d rejected)\n", summary.VerifiedEntries, summary.RejectedEntries)
	fmt.Fprintf(out, "     Cache       : %s\n", summary.CachePath)
	if summary.OutDir != "" {
		fmt.Fprintf(out, "     Exported    : %s\n", filepath.Join(summary.OutDir, syndicate.CatalogSnapshotFilename))
	}
	return summary, nil
}

func fetchCatalogDHTPointerHTTP(ctx context.Context, client *http.Client, apiBase string) (*dhtkeep.Record, string, error) {
	candidates := mirror.BuildCandidateList(apiBase, nil)
	resp, _, err := mirror.GetWithFailover(ctx, client, candidates, "/api/v1/dht/catalog")
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, "", err
	}
	// Accept either wrapper `{ "dht_record": {...}, "magnet_uri": "..." }` or bare dhtkeep.Record JSON.
	var wrapped struct {
		DHTRecord *dhtkeep.Record `json:"dht_record"`
		Record    *dhtkeep.Record `json:"record"`
		MagnetURI string          `json:"magnet_uri"`
	}
	if json.Unmarshal(raw, &wrapped) == nil {
		if wrapped.DHTRecord != nil && wrapped.DHTRecord.PublicKeyHex != "" {
			return wrapped.DHTRecord, wrapped.MagnetURI, nil
		}
		if wrapped.Record != nil && wrapped.Record.PublicKeyHex != "" {
			return wrapped.Record, wrapped.MagnetURI, nil
		}
	}
	var direct dhtkeep.Record
	if err := json.Unmarshal(raw, &direct); err == nil && direct.PublicKeyHex != "" && direct.SigHex != "" {
		return &direct, "", nil
	}
	return nil, "", errors.New("response did not contain a valid BEP-44 catalog record")
}

func lookupCatalogRecordFromMainlineDHT(ctx context.Context, trustedKeys map[string]bool) (*dhtkeep.Record, error) {
	parsed := manifest.PreparseTrustedKeys(trustedKeys)
	if len(parsed) == 0 {
		return nil, errors.New("no valid canonical Ed25519 trusted witness keys")
	}
	srv, err := dhtkeep.StartServer(ctx, ":0", nil)
	if err != nil {
		return nil, err
	}
	defer srv.Close()

	salt := []byte(syndicate.CatalogDHTSalt)
	var mu sync.Mutex
	var best *dhtkeep.Record
	var wg sync.WaitGroup
	for pk := range parsed {
		pk := pk
		wg.Add(1)
		go func() {
			defer wg.Done()
			target := bep44.MakeMutableTarget(pk, salt)
			res, _, err := getput.Get(ctx, target, srv, nil, salt)
			if err != nil || !res.Mutable {
				return
			}
			cand := &dhtkeep.Record{
				PublicKeyHex: hex.EncodeToString(pk[:]),
				SaltHex:      hex.EncodeToString(salt),
				Seq:          res.Seq,
				SigHex:       hex.EncodeToString(res.Sig[:]),
				ValueBencHex: hex.EncodeToString([]byte(res.V)),
			}
			if _, _, verr := syndicate.VerifyCatalogDHTRecord(cand, trustedKeys); verr != nil {
				return
			}
			mu.Lock()
			if best == nil || cand.Seq > best.Seq {
				best = cand
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if best == nil {
		return nil, fmt.Errorf("no verified BEP-44 catalog record found on Mainline DHT for salt %q", syndicate.CatalogDHTSalt)
	}
	return best, nil
}

func downloadCatalogGZViaBitTorrent(ctx context.Context, payload *syndicate.CatalogDHTPayload, torrentBytes []byte, magnetURI string) ([]byte, error) {
	tmpDir, err := os.MkdirTemp("", "openface-catalog-sync-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	eng, err := p2p.NewEngine(p2p.Config{
		DataDir: tmpDir,
		Seed:    false,
	})
	if err != nil {
		return nil, err
	}
	defer eng.Close()

	tor, err := eng.DownloadRepo(ctx, torrentBytes, magnetURI, nil)
	if err != nil {
		return nil, err
	}
	torName := tor.Name()
	eng.Close()

	return readDownloadedCatalogGZ(tmpDir, torName)
}

func readDownloadedCatalogGZ(tmpDir, torName string) ([]byte, error) {
	var candidates []string
	if strings.TrimSpace(torName) != "" {
		if nestedDir, err := safeJoinUnder(tmpDir, torName); err == nil {
			if cand, err := safeJoinUnder(nestedDir, syndicate.CatalogSnapshotFilename); err == nil {
				candidates = append(candidates, cand)
			}
		} else {
			return nil, fmt.Errorf("SECURITY: unsafe catalog torrent name %q: %w", torName, err)
		}
	}
	if rootCand, err := safeJoinUnder(tmpDir, syndicate.CatalogSnapshotFilename); err == nil {
		candidates = append(candidates, rootCand)
	}
	for _, p := range candidates {
		f, err := openRegularFileNoFollow(p)
		if err != nil {
			continue
		}
		fi, statErr := f.Stat()
		if statErr != nil || !fi.Mode().IsRegular() {
			_ = f.Close()
			continue
		}
		if fi.Size() > syndicate.MaxCatalogCompressedBytes {
			_ = f.Close()
			return nil, fmt.Errorf("%w: downloaded catalog.jsonl.gz size %d exceeds cap", syndicate.ErrCatalogSizeLimitExceeded, fi.Size())
		}
		raw, rErr := io.ReadAll(io.LimitReader(f, syndicate.MaxCatalogCompressedBytes+1))
		_ = f.Close()
		if rErr != nil {
			return nil, rErr
		}
		if int64(len(raw)) > syndicate.MaxCatalogCompressedBytes {
			return nil, fmt.Errorf("%w: downloaded catalog.jsonl.gz exceeded cap", syndicate.ErrCatalogSizeLimitExceeded)
		}
		return raw, nil
	}
	return nil, fmt.Errorf("%s not found in downloaded catalog torrent %q", syndicate.CatalogSnapshotFilename, torName)
}

func loadLastVerifiedCatalogDHTSeq(cacheDir string) int64 {
	if strings.TrimSpace(cacheDir) == "" {
		return 0
	}
	metaPath := filepath.Join(cacheDir, "catalog-snapshot.meta.json")
	f, err := openRegularFileNoFollow(metaPath)
	if err != nil {
		return 0
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return 0
	}
	var meta snapshotcache.Meta
	if json.Unmarshal(raw, &meta) != nil || meta.DHTSeq <= 0 {
		return 0
	}
	return meta.DHTSeq
}

func encodeCatalogEntriesGZ(entries []catalog.Entry) ([]byte, error) {
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			_ = gw.Close()
			return nil, err
		}
		if _, err := gw.Write(line); err != nil {
			_ = gw.Close()
			return nil, err
		}
		if _, err := gw.Write([]byte{'\n'}); err != nil {
			_ = gw.Close()
			return nil, err
		}
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return gzBuf.Bytes(), nil
}

func saveVerifiedEntriesToSnapshotCache(cacheDir string, entries []catalog.Entry, dhtSeq int64) (string, error) {
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			return "", err
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	snapPath := filepath.Join(cacheDir, "catalog-snapshot.jsonl")
	metaPath := filepath.Join(cacheDir, "catalog-snapshot.meta.json")
	if err := writeFileAtomic(snapPath, buf.Bytes(), 0o600); err != nil {
		return "", err
	}
	if prevSeq := loadLastVerifiedCatalogDHTSeq(cacheDir); prevSeq > dhtSeq {
		dhtSeq = prevSeq
	}
	meta := snapshotcache.Meta{
		FetchedAt: time.Now().UTC().Truncate(time.Second),
		// Leave SourceURL empty so DHT/BitTorrent-synced snapshots are origin-agnostic
		// and immediately readable by offline search/find/verify regardless of --api.
		SourceURL: "",
		DHTSeq:    dhtSeq,
	}
	if metaRaw, err := json.MarshalIndent(meta, "", "  "); err == nil {
		_ = writeFileAtomic(metaPath, metaRaw, 0o600)
	}
	return snapPath, nil
}
