package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/snapshotcache"
	"github.com/openface-ai/openface/pkg/staticexport"
)

func cmdBuildStatic(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return cmdBuildStaticWithWriter(ctx, args, os.Stdout)
}

func cmdBuildStaticWithWriter(ctx context.Context, args []string, out io.Writer) error {
	if out == nil {
		out = os.Stdout
	}
	fs := flag.NewFlagSet("build-static", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var apiURL string
	fs.StringVar(&apiURL, "api", "https://openface.co", "OpenFace catalog API URL for verified snapshot sync")
	fs.StringVar(&apiURL, "catalog", "https://openface.co", "Alias for --api")
	outDir := fs.String("out", "./static-site", "Output directory for generated static snapshot site")
	webDir := fs.String("web-dir", "./web", "Source directory containing OpenFace web assets (index.html, app.js, ...)")
	snapshotPath := fs.String("snapshot", "", "Optional local verified catalog.jsonl or catalog.jsonl.gz path (skips API fetch)")
	offline := fs.Bool("offline", false, "Use only the locally cached verified catalog snapshot (zero network)")
	trustedWitnesses := fs.String("trusted-witnesses", os.Getenv("OPENFACE_TRUSTED_WITNESSES"), "Optional comma-separated Ed25519 witness public keys (hex)")
	allowUnverified := fs.Bool("allow-unverified", false, "Allow exporting a catalog snapshot without trusted Ed25519 witness verification (unsafe)")
	maxEntries := fs.Int("max-entries", 0, "Optional cap on exported catalog entries (0 = export all)")
	baseURL := fs.String("base-url", "", "Optional public base URL recorded in data/static-config.json")
	asJSON := fs.Bool("json", false, "Output build summary as JSON")
	nf := bindCatalogProxyFlags(fs)
	if err := parseFlagsFlexible(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(out)
			fs.Usage()
			return nil
		}
		return err
	}
	if *maxEntries < 0 {
		return fmt.Errorf("invalid --max-entries %d (must be >= 0)", *maxEntries)
	}
	if strings.TrimSpace(*trustedWitnesses) != "" {
		if _, err := manifest.ParseTrustedWitnessKeysStrict(*trustedWitnesses); err != nil {
			return fmt.Errorf("invalid --trusted-witnesses: %w", err)
		}
	}
	netCfg, err := nf.resolveNetworkConfig()
	if err != nil {
		return err
	}

	var (
		entries      []catalog.Entry
		sourceLabel  string
		failoverTier string
		rejected     int
	)

	if snap := strings.TrimSpace(*snapshotPath); snap != "" {
		var stats snapshotcache.ParseStats
		entries, stats, err = loadAndVerifyLocalSnapshotFile(snap, apiURL, *trustedWitnesses, *allowUnverified)
		if err != nil {
			return err
		}
		sourceLabel = snap
		rejected = stats.Rejected
	} else {
		var catClient *http.Client
		if strings.TrimSpace(netCfg.Proxies.Catalog) != "" {
			catClient, err = netCfg.catalogHTTPClient(60*time.Second, apiURL)
			if err != nil {
				return err
			}
		}
		var info snapshotcache.LoadInfo
		entries, info, err = snapshotcache.Load(ctx, snapshotcache.Options{
			APIURL:              apiURL,
			OfflineOnly:         *offline,
			TrustedWitnessesCSV: *trustedWitnesses,
			AllowUnverified:     *allowUnverified,
			Client:              catClient,
		})
		if err != nil {
			return err
		}
		sourceLabel = info.SourceURL
		if sourceLabel == "" {
			sourceLabel = info.CachePath
		}
		failoverTier = info.FailoverTier
		rejected = info.RejectedEntries
	}

	trustedKeys, enforceWitness, werr := resolveEntryWitnessPolicy(apiURL, *trustedWitnesses, *allowUnverified)
	if werr != nil {
		return werr
	}
	for i := range entries {
		entries[i].Revisions = filterVerifiedEntryRevisions(&entries[i], trustedKeys, enforceWitness)
		if len(entries[i].Revisions) > 0 {
			entries[i].RevisionCount = 1 + len(entries[i].Revisions)
		} else {
			entries[i].RevisionCount = 0
		}
	}

	res, err := staticexport.Build(staticexport.Options{
		WebDir:     *webDir,
		OutDir:     *outDir,
		Entries:    entries,
		BaseURL:    strings.TrimSpace(*baseURL),
		MaxEntries: *maxEntries,
	})
	if err != nil {
		return err
	}

	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"out_dir":            res.OutDir,
			"entry_count":        res.EntryCount,
			"total_bytes":        res.TotalBytes,
			"files_written":      res.FilesWritten,
			"catalog_slim_bytes": res.CatalogSlimBytes,
			"catalog_gzip_bytes": res.CatalogGzipBytes,
			"source":             sourceLabel,
			"failover_tier":      failoverTier,
			"rejected_entries":   rejected,
			"base_url":           strings.TrimSpace(*baseURL),
		})
	}

	fmt.Fprintf(out, "[OK] Built OpenFace static snapshot site -> %s\n", res.OutDir)
	fmt.Fprintf(out, "  Entries          : %d verified (%s archived weights)\n", res.EntryCount, formatSeedBytes(res.TotalBytes))
	fmt.Fprintf(out, "  Files written    : %d (catalog-slim.json: %s, gzipped: %s)\n",
		res.FilesWritten, formatSeedBytes(res.CatalogSlimBytes), formatSeedBytes(res.CatalogGzipBytes))
	if sourceLabel != "" {
		tierNote := ""
		if failoverTier != "" {
			tierNote = " via " + failoverTier
		}
		fmt.Fprintf(out, "  Catalog source   : %s%s\n", sourceLabel, tierNote)
	}
	if rejected > 0 {
		fmt.Fprintf(out, "  Rejected entries : %d (failed Ed25519 witness or schema validation)\n", rejected)
	}
	fmt.Fprintf(out, "\nDeploy anywhere (zero backend required):\n")
	fmt.Fprintf(out, "  IPFS / IPNS      : ipfs add -r --cid-version=1 %s\n", res.OutDir)
	fmt.Fprintf(out, "  Codeberg Pages   : push %s to your `pages` branch\n", res.OutDir)
	fmt.Fprintf(out, "  Cloudflare Pages : wrangler pages deploy %s\n", res.OutDir)
	fmt.Fprintf(out, "  Tor .onion       : point HiddenServiceDir web root (nginx/caddy) at %s\n", res.OutDir)
	return nil
}

func loadAndVerifyLocalSnapshotFile(path, apiURL, trustedWitnessesCSV string, allowUnverified bool) ([]catalog.Entry, snapshotcache.ParseStats, error) {
	f, err := openRegularFileNoFollow(path)
	if err != nil {
		return nil, snapshotcache.ParseStats{}, fmt.Errorf("open snapshot %s: %w", path, err)
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, snapshotcache.MaxSnapshotBytes+1))
	if err != nil {
		return nil, snapshotcache.ParseStats{}, fmt.Errorf("read snapshot %s: %w", path, err)
	}
	if int64(len(raw)) > snapshotcache.MaxSnapshotBytes {
		return nil, snapshotcache.ParseStats{}, fmt.Errorf("snapshot %s exceeds %d byte safety limit", path, snapshotcache.MaxSnapshotBytes)
	}

	// Support gzip-compressed snapshots (.jsonl.gz) with strict decompression bound.
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gz, gerr := gzip.NewReader(bytes.NewReader(raw))
		if gerr != nil {
			return nil, snapshotcache.ParseStats{}, fmt.Errorf("gunzip snapshot %s: %w", path, gerr)
		}
		unpacked, uerr := io.ReadAll(io.LimitReader(gz, snapshotcache.MaxSnapshotBytes+1))
		closeErr := gz.Close()
		if uerr != nil {
			return nil, snapshotcache.ParseStats{}, fmt.Errorf("decompress snapshot %s: %w", path, uerr)
		}
		if closeErr != nil {
			return nil, snapshotcache.ParseStats{}, fmt.Errorf("close gzip snapshot %s: %w", path, closeErr)
		}
		if int64(len(unpacked)) > snapshotcache.MaxSnapshotBytes {
			return nil, snapshotcache.ParseStats{}, fmt.Errorf("decompressed snapshot %s exceeds %d byte safety limit", path, snapshotcache.MaxSnapshotBytes)
		}
		raw = unpacked
	}

	trustedKeys, enforceWitness := manifest.ResolveTrustedWitnessKeys(apiURL, trustedWitnessesCSV)
	if allowUnverified {
		enforceWitness = false
	}

	entries, stats, err := snapshotcache.ParseAndVerify(raw, trustedKeys, enforceWitness)
	if err != nil {
		return nil, stats, fmt.Errorf("verify snapshot %s: %w", path, err)
	}
	if enforceWitness && stats.Verified == 0 && stats.Rejected > 0 {
		return nil, stats, fmt.Errorf("snapshot %s failed Ed25519 witness verification (%d entries rejected); pass --trusted-witnesses or --allow-unverified", path, stats.Rejected)
	}
	if len(entries) == 0 && stats.Rejected > 0 {
		return nil, stats, fmt.Errorf("snapshot %s yielded 0 valid entries (%d rejected)", path, stats.Rejected)
	}
	return entries, stats, nil
}
