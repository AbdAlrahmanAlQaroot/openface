package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/anacrolix/torrent/metainfo"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

type rawPullTarget struct {
	MagnetURI  string
	ShortLabel string
	Kind       string // "magnet", "infohash_v1", "infohash_v2"
}

type rawPullOptions struct {
	OutDir               string
	HFCache              bool
	VerifyHF             bool
	TrustedWitnesses     string
	ForceSeed            bool
	CatalogOnly          bool
	Revision             string
	IncludeGlobs         []string
	IncludeCaseSensitive bool
	ExactFiles           map[string]bool
	LatencyPad           string
	OllamaImport         bool
	OllamaName           string
	LMStudioExport       bool
	ComfyUIExport        bool
	VRAMGB               int
	Quant                string
	Network              resolvedNetworkConfig
}

// isPublicUDPTrackerURL permits strictly udp:// trackers pointing to public hosts (blocking
// http/https SSRF, userinfo, loopback, RFC1918/private, CGNAT, link-local/IMDS, zone IDs,
// non-canonical IPv4 literals, and .local/.internal/.home.arpa names).
func isPublicUDPTrackerURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "udp") || u.Host == "" || u.User != nil {
		return false
	}
	return !isLocalOrPrivateURLHost(u.Hostname())
}

func sanitizeMagnetDisplayName(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if unicode.IsControl(r) || r == '/' || r == '\\' {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= 120 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// parseRawPullTarget detects whether target is a raw magnet:? URI, a bare 40-char hex
// BitTorrent v1 infohash, or a bare 64-char hex BitTorrent v2 infohash. Normal org/repo
// identifiers return (nil, false, nil).
//
// Raw magnet URIs are strictly parsed via metainfo.ParseMagnetV2Uri and reconstructed with
// ONLY validated xt topics, a sanitized display name, and public udp:// trackers — stripping
// ws/xs/as/x.pe parameters and fragments to prevent SSRF and untrusted HTTP WebSeed fetches.
func parseRawPullTarget(raw string) (*rawPullTarget, bool, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, false, nil
	}

	if strings.HasPrefix(strings.ToLower(s), "magnet:?") {
		u, err := url.Parse(s)
		if err != nil {
			return nil, true, fmt.Errorf("invalid magnet URI: %w", err)
		}
		q := u.Query()
		xts := q["xt"]
		if len(xts) == 0 {
			return nil, true, fmt.Errorf("magnet URI must include at least one BitTorrent xt=urn:btih: or xt=urn:btmh:1220 topic")
		}
		// Normalize xt prefix case and strip all non-(xt, dn, tr) params before strict metainfo parsing.
		var cleanParts []string
		for _, xt := range xts {
			t := strings.TrimSpace(xt)
			lt := strings.ToLower(t)
			switch {
			case strings.HasPrefix(lt, "urn:btmh:1220"):
				cleanParts = append(cleanParts, "xt=urn:btmh:1220"+strings.ToLower(t[len("urn:btmh:1220"):]))
			case strings.HasPrefix(lt, "urn:btih:"):
				// Preserve payload characters (hex or base32) while normalizing scheme prefix.
				cleanParts = append(cleanParts, "xt=urn:btih:"+t[len("urn:btih:"):])
			}
		}
		if len(cleanParts) == 0 {
			return nil, true, fmt.Errorf("magnet URI must include at least one BitTorrent xt=urn:btih: or xt=urn:btmh:1220 topic")
		}
		parsed, err := metainfo.ParseMagnetV2Uri("magnet:?" + strings.Join(cleanParts, "&"))
		if err != nil {
			return nil, true, fmt.Errorf("invalid BitTorrent magnet infohash: %w", err)
		}

		var ihV1, ihV2, shortID string
		if parsed.InfoHash.Ok && !parsed.InfoHash.Value.IsZero() {
			ihV1 = strings.ToLower(parsed.InfoHash.Value.HexString())
			shortID = ihV1[:12]
		}
		if parsed.V2InfoHash.Ok {
			ihV2 = strings.ToLower(parsed.V2InfoHash.Value.HexString())
			shortID = ihV2[:12]
		}
		if ihV1 == "" && ihV2 == "" {
			return nil, true, fmt.Errorf("magnet URI contains no valid BitTorrent v1 or v2 infohash")
		}

		// Keep only validated public udp:// trackers; fall back to OpenFace default trackers.
		var safeTrackers []string
		seenTr := make(map[string]bool)
		for _, tr := range q["tr"] {
			tr = strings.TrimSpace(tr)
			if tr == "" || !isPublicUDPTrackerURL(tr) {
				continue
			}
			key := strings.ToLower(tr)
			if !seenTr[key] {
				seenTr[key] = true
				safeTrackers = append(safeTrackers, tr)
			}
		}
		if len(safeTrackers) == 0 {
			safeTrackers = append(safeTrackers, torrentpack.DefaultTrackers...)
		}

		dn := sanitizeMagnetDisplayName(q.Get("dn"))
		if dn == "" {
			dn = "openface-" + shortID
		}
		sanitizedMag := torrentpack.BuildMagnetURI(ihV1, ihV2, dn, safeTrackers, nil)
		return &rawPullTarget{
			MagnetURI:  sanitizedMag,
			ShortLabel: shortID,
			Kind:       "magnet",
		}, true, nil
	}

	// Bare 40-char hex v1 or 64-char hex v2 infohash (no slash).
	if !strings.Contains(s, "/") && (len(s) == 40 || len(s) == 64) {
		if _, err := hex.DecodeString(s); err == nil {
			lh := strings.ToLower(s)
			if len(lh) == 64 {
				return &rawPullTarget{
					MagnetURI:  torrentpack.BuildMagnetURI("", lh, "openface-"+lh[:12], torrentpack.DefaultTrackers, nil),
					ShortLabel: lh[:12],
					Kind:       "infohash_v2",
				}, true, nil
			}
			return &rawPullTarget{
				MagnetURI:  torrentpack.BuildMagnetURI(lh, "", "openface-"+lh[:12], torrentpack.DefaultTrackers, nil),
				ShortLabel: lh[:12],
				Kind:       "infohash_v1",
			}, true, nil
		}
	}

	return nil, false, nil
}

// verifyMagnetForManifest checks a magnet URI against a catalog manifest, allowing
// pure-v1 xt=urn:btih:<infohash_v1> magnets ONLY for BitTorrent-native releases while
// keeping fail-closed BEP-52 btmh enforcement for all standard Hybrid/v2 manifests.
func verifyMagnetForManifest(magnetURI string, m manifest.Manifest) error {
	return verifyMagnetForManifestWithMode(magnetURI, m, catalog.IsBitTorrentNativeManifest(m))
}

// verifyMagnetForManifestWithMode checks a magnet URI against a catalog manifest,
// permitting pure-v1 xt=urn:btih:<infohash_v1> magnets only when allowPureV1 is true
// (e.g. a BitTorrent-native release or a verified pure-v1 .torrent blob) and m.InfoHashV1 is set.
func verifyMagnetForManifestWithMode(magnetURI string, m manifest.Manifest, allowPureV1 bool) error {
	pureV1 := allowPureV1 && strings.TrimSpace(m.InfoHashV1) != ""
	return verifyMagnetMatchesManifest(magnetURI, m.InfoHashV1, m.InfoHashV2, pureV1)
}

// verifyMagnetMatchesManifest verifies that a magnet URI's BitTorrent v1/v2 xt infohash(es)
// match the manifest's signed infohash_v1 / infohash_v2 before joining a P2P swarm.
func verifyMagnetMatchesManifest(magnetURI, wantV1, wantV2 string, allowPureV1 ...bool) error {
	raw := strings.TrimSpace(magnetURI)
	if raw == "" {
		return fmt.Errorf("empty magnet URI")
	}
	wantV1 = strings.ToLower(strings.TrimSpace(wantV1))
	wantV2 = strings.ToLower(strings.TrimSpace(wantV2))
	if wantV1 == "" && wantV2 == "" {
		return fmt.Errorf("manifest missing signed infohash_v1/infohash_v2 for magnet verification")
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "magnet") {
		return fmt.Errorf("invalid magnet URI")
	}
	xts := u.Query()["xt"]
	if len(xts) == 0 {
		return fmt.Errorf("magnet URI missing xt infohash parameter")
	}

	var gotV1, gotV2 string
	for _, xt := range xts {
		t := strings.TrimSpace(xt)
		lt := strings.ToLower(t)
		var normXT string
		switch {
		case strings.HasPrefix(lt, "urn:btmh:1220"):
			normXT = "urn:btmh:1220" + strings.ToLower(t[len("urn:btmh:1220"):])
		case strings.HasPrefix(lt, "urn:btih:"):
			normXT = "urn:btih:" + t[len("urn:btih:"):]
		default:
			return fmt.Errorf("magnet URI contains unsupported xt topic %q", t)
		}
		parsed, perr := metainfo.ParseMagnetV2Uri("magnet:?xt=" + normXT)
		if perr != nil {
			return fmt.Errorf("invalid magnet URI infohash topic: %w", perr)
		}
		if parsed.V2InfoHash.Ok {
			h := strings.ToLower(parsed.V2InfoHash.Value.HexString())
			if gotV2 != "" && gotV2 != h {
				return fmt.Errorf("magnet URI contains conflicting v2 infohashes (%s vs %s)", gotV2, h)
			}
			gotV2 = h
		}
		if parsed.InfoHash.Ok && !parsed.InfoHash.Value.IsZero() {
			h := strings.ToLower(parsed.InfoHash.Value.HexString())
			if gotV1 != "" && gotV1 != h {
				return fmt.Errorf("magnet URI contains conflicting v1 infohashes (%s vs %s)", gotV1, h)
			}
			gotV1 = h
		}
	}
	if gotV1 == "" && gotV2 == "" {
		return fmt.Errorf("magnet URI contains no valid BitTorrent v1 or v2 infohash")
	}
	pureV1Allowed := len(allowPureV1) > 0 && allowPureV1[0]
	if pureV1Allowed && gotV2 == "" && wantV1 != "" {
		if gotV1 == "" {
			return fmt.Errorf("magnet URI missing signed v1 infohash %s", wantV1)
		}
		if !strings.EqualFold(gotV1, wantV1) {
			return fmt.Errorf("magnet URI v1 infohash mismatch (got=%s want=%s)", gotV1, wantV1)
		}
		return nil
	}
	if wantV2 != "" {
		if gotV2 == "" {
			return fmt.Errorf("magnet URI missing signed v2 infohash %s", wantV2)
		}
		if !strings.EqualFold(gotV2, wantV2) {
			return fmt.Errorf("magnet URI v2 infohash mismatch (got=%s want=%s)", gotV2, wantV2)
		}
	} else if gotV2 != "" {
		return fmt.Errorf("magnet URI contains unexpected v2 infohash %s (manifest has no infohash_v2)", gotV2)
	}
	if wantV1 != "" {
		if gotV1 != "" && !strings.EqualFold(gotV1, wantV1) {
			return fmt.Errorf("magnet URI v1 infohash mismatch (got=%s want=%s)", gotV1, wantV1)
		}
		if wantV2 == "" && gotV1 == "" {
			return fmt.Errorf("magnet URI missing signed v1 infohash %s", wantV1)
		}
	} else if gotV1 != "" {
		return fmt.Errorf("magnet URI contains unexpected v1 infohash %s (manifest has no infohash_v1)", gotV1)
	}
	return nil
}

func pullRawMagnetTarget(ctx context.Context, target *rawPullTarget, opts rawPullOptions) error {
	if opts.HFCache {
		return fmt.Errorf("--hf-cache requires a catalog repository ID (org/repo), not a raw %s", target.Kind)
	}
	if opts.CatalogOnly {
		return fmt.Errorf("--catalog-only cannot be used with a raw %s", target.Kind)
	}
	if opts.VerifyHF {
		return fmt.Errorf("--verify-hf cannot be used with an unverified raw %s (pass an org/repo ID instead)", target.Kind)
	}
	if strings.TrimSpace(opts.TrustedWitnesses) != "" {
		return fmt.Errorf("--trusted-witnesses cannot be enforced on a raw %s (bypasses catalog witness checks)", target.Kind)
	}
	if opts.ForceSeed {
		return fmt.Errorf("--seed background daemon registration requires a verified catalog repository ID, not a raw %s", target.Kind)
	}
	if strings.TrimSpace(opts.Revision) != "" {
		return fmt.Errorf("--revision cannot be used with a raw %s", target.Kind)
	}
	if opts.LMStudioExport {
		return fmt.Errorf("--lmstudio requires a verified catalog repository ID (org/repo), not a raw %s", target.Kind)
	}
	if opts.ComfyUIExport {
		return fmt.Errorf("--comfyui requires a verified catalog repository ID (org/repo), not a raw %s", target.Kind)
	}
	if opts.VRAMGB > 0 || strings.TrimSpace(opts.Quant) != "" {
		return fmt.Errorf("--vram/--quant hardware-fit selection requires a catalog manifest (org/repo), not a raw %s", target.Kind)
	}
	if opts.OllamaImport && strings.TrimSpace(opts.OllamaName) != "" && !isValidOllamaName(strings.TrimSpace(opts.OllamaName)) {
		return fmt.Errorf("invalid --ollama-name %q (use letters, digits, '.', '_', ':', '/', '-', no '..')", strings.TrimSpace(opts.OllamaName))
	}

	downloadDir := strings.TrimSpace(opts.OutDir)
	if downloadDir == "" {
		downloadDir = filepath.Join(".", "openface-"+target.ShortLabel)
	}
	padMin, padMax, padErr := p2p.ParseLatencyPad(opts.LatencyPad)
	if padErr != nil {
		return padErr
	}

	fmt.Fprintf(os.Stderr, "[UNVERIFIED RAW %s] pulling directly via BitTorrent DHT/trackers (bypasses OpenFace catalog Ed25519 witness checks; WebSeeds disabled; BitTorrent piece/Merkle verification active).\n",
		strings.ToUpper(target.Kind))
	fmt.Printf("[openface] joining raw BitTorrent swarm (%s) -> %s\n", target.ShortLabel, downloadDir)

	p2pCfg := p2p.Config{
		DataDir:         downloadDir,
		Seed:            true,
		DisableWebSeeds: true,
		LatencyPadMin:   padMin,
		LatencyPadMax:   padMax,
	}
	if len(opts.Network.Trackers) > 0 {
		p2pCfg.Trackers = append([]string(nil), opts.Network.Trackers...)
	}
	if len(opts.Network.ExtraTrackers) > 0 {
		p2pCfg.ExtraTrackers = append([]string(nil), opts.Network.ExtraTrackers...)
	}
	if strings.TrimSpace(opts.Network.Proxies.P2P) != "" {
		p2pCfg.ProxyURL = strings.TrimSpace(opts.Network.Proxies.P2P)
	}
	if strings.TrimSpace(opts.Network.Proxies.Tracker) != "" {
		p2pCfg.TrackerProxyURL = strings.TrimSpace(opts.Network.Proxies.Tracker)
	}
	if opts.Network.DirectPeerConns {
		p2pCfg.DirectPeerConns = true
	}
	eng, err := p2p.NewEngine(p2pCfg)
	if err != nil {
		return err
	}
	defer eng.Close()

	var matchFn func(string) bool
	filterDesc := ""
	if len(opts.ExactFiles) > 0 {
		matchFn = func(dp string) bool { return opts.ExactFiles[dp] }
		filterDesc = "--file"
	} else if len(opts.IncludeGlobs) > 0 {
		if opts.IncludeCaseSensitive {
			matchFn = func(dp string) bool { return p2p.MatchFileGlobsCaseSensitive(dp, opts.IncludeGlobs) }
		} else {
			matchFn = func(dp string) bool { return p2p.MatchFileGlobs(dp, opts.IncludeGlobs) }
		}
		filterDesc = fmt.Sprintf("--include %v", opts.IncludeGlobs)
	}

	prog := newProgressRenderer(os.Stdout, target.ShortLabel)
	tor, err := eng.DownloadRepoMatching(ctx, nil, target.MagnetURI, matchFn, filterDesc, func(done, total int64, peers int) {
		prog.Update(done, total, formatP2PModeLabel(peers, false))
	})
	prog.Finish(false)
	if err != nil {
		return err
	}
	downloadBase := downloadDir
	if joined, jErr := safeJoinUnder(downloadDir, tor.Name()); jErr == nil {
		if _, statErr := os.Stat(joined); statErr == nil {
			downloadBase = joined
		}
	}
	var pulledRel []string
	if matchFn != nil {
		rootPrefix := strings.Trim(filepath.ToSlash(tor.Name()), "/")
		for _, f := range tor.Files() {
			dp := strings.TrimPrefix(filepath.ToSlash(f.DisplayPath()), "/")
			if rootPrefix != "" && strings.HasPrefix(dp, rootPrefix+"/") {
				dp = strings.TrimPrefix(dp, rootPrefix+"/")
			}
			if dp == "" || dp == ".pad" || strings.HasPrefix(dp, ".pad/") || strings.Contains(dp, "/.pad/") {
				continue
			}
			if matchFn(dp) {
				pulledRel = append(pulledRel, dp)
			}
		}
	}
	torName := tor.Name()
	eng.Close()
	fmt.Printf("[OK] raw BitTorrent pull complete (%q) -> %s\n", torName, downloadDir)
	if opts.OllamaImport {
		if oerr := importPulledGGUFToOllama(ctx, downloadBase, torName, opts.OllamaName, pulledRel); oerr != nil {
			return oerr
		}
	}
	return nil
}
