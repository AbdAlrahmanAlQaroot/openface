package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

// networkFlags captures shared restricted-network CLI flags (HF mirrors, custom/extra
// trackers, and global/per-component HTTP/SOCKS5 proxies).
//
// Flag defaults are intentionally empty strings so:
//   - Precedence follows component flag > global flag > OPENFACE_{CATALOG,WEBSEED,P2P,TRACKER}_PROXY > OPENFACE_PROXY.
//   - Environment proxy credentials are never printed in `-h` help defaults.
type networkFlags struct {
	fs             *flag.FlagSet
	boundHFMirrors bool
	boundTrackers  bool
	boundCatalog   bool
	boundWebSeed   bool
	boundP2P       bool

	hfMirrors            string
	extraTrackers        string
	trackers             string
	trackersFile         string
	proxy                string
	catalogProxy         string
	webSeedProxy         string
	p2pProxy             string
	trackerProxy         string
	proxyPeerConnections bool
}

// resolvedNetworkConfig holds validated restricted-network overrides ready to wire into
// catalog HTTP clients, fastfetch, hfproxy, and p2p.Engine.
type resolvedNetworkConfig struct {
	HFMirrors       []string
	ExtraTrackers   []string
	Trackers        []string
	Proxies         fastfetch.ProxyConfig
	DirectPeerConns bool

	// ExplicitFlags and ExplicitProxies record only values passed explicitly via CLI flags
	// (never ambient OPENFACE_* environment variables), so `pull --seed` / `run --seed`
	// never silently persist ambient proxy credentials into ~/.openface/seed/config.json.
	ExplicitFlags   map[string]bool
	ExplicitProxies fastfetch.ProxyConfig
}

// bindNetworkFlags registers the complete v0.5.0 restricted-network flag set on fs.
func bindNetworkFlags(fs *flag.FlagSet) *networkFlags {
	nf := &networkFlags{
		fs:                   fs,
		boundHFMirrors:       true,
		boundTrackers:        true,
		boundCatalog:         true,
		boundWebSeed:         true,
		boundP2P:             true,
		proxyPeerConnections: true,
	}
	fs.StringVar(&nf.hfMirrors, "hf-mirrors", "", "Comma-separated HTTPS Hugging Face mirror base URLs (e.g. https://hf-mirror.com; env OPENFACE_HF_MIRRORS)")
	fs.StringVar(&nf.extraTrackers, "extra-trackers", "", "Comma-separated extra udp:// or https:// BitTorrent tracker URLs appended at runtime (env OPENFACE_EXTRA_TRACKERS)")
	fs.StringVar(&nf.trackers, "trackers", "", "Comma-separated udp:// or https:// BitTorrent tracker URLs replacing default trackers (env OPENFACE_TRACKERS)")
	fs.StringVar(&nf.trackersFile, "trackers-file", "", "Path to newline-delimited tracker list file (trackerslist.com format; env OPENFACE_TRACKERS_FILE)")
	fs.StringVar(&nf.proxy, "proxy", "", "Global proxy URL for catalog, WebSeed, and P2P traffic (http/https/socks5/socks5h; env OPENFACE_PROXY)")
	fs.StringVar(&nf.catalogProxy, "catalog-proxy", "", "Dedicated proxy URL for OpenFace catalog API and mirror lookups (env OPENFACE_CATALOG_PROXY)")
	fs.StringVar(&nf.webSeedProxy, "webseed-proxy", "", "Dedicated proxy URL for Hugging Face and BEP-19 WebSeed downloads (env OPENFACE_WEBSEED_PROXY)")
	fs.StringVar(&nf.p2pProxy, "p2p-proxy", "", "Dedicated proxy URL for P2P TCP peers and BitTorrent trackers (env OPENFACE_P2P_PROXY)")
	fs.StringVar(&nf.trackerProxy, "tracker-proxy", "", "Dedicated proxy URL for BitTorrent tracker announces only, keeping peer connections direct (env OPENFACE_TRACKER_PROXY)")
	fs.BoolVar(&nf.proxyPeerConnections, "proxy-peer-connections", true, "Route outgoing BitTorrent TCP peer connections through --p2p-proxy/--proxy; set false to proxy trackers only (env OPENFACE_PROXY_PEER_CONNECTIONS)")
	return nf
}

// bindCatalogProxyFlags registers only --proxy and --catalog-proxy (for catalog-only commands
// such as `openface build-static`).
func bindCatalogProxyFlags(fs *flag.FlagSet) *networkFlags {
	nf := &networkFlags{
		fs:           fs,
		boundCatalog: true,
	}
	fs.StringVar(&nf.proxy, "proxy", "", "Global proxy URL for outbound requests (http/https/socks5/socks5h; env OPENFACE_PROXY)")
	fs.StringVar(&nf.catalogProxy, "catalog-proxy", "", "Dedicated proxy URL for OpenFace catalog snapshot fetches (env OPENFACE_CATALOG_PROXY)")
	return nf
}

func (nf *networkFlags) visitedFlags() map[string]bool {
	visited := make(map[string]bool)
	if nf == nil || nf.fs == nil {
		return visited
	}
	nf.fs.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})
	return visited
}

func splitCSVNonEmpty(csv string) []string {
	if strings.TrimSpace(csv) == "" {
		return nil
	}
	parts := strings.Split(csv, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func parseOptionalBoolEnv(key string) (val bool, set bool, err error) {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if raw == "" {
		return false, false, nil
	}
	switch raw {
	case "1", "true", "yes", "on":
		return true, true, nil
	case "0", "false", "no", "off":
		return false, true, nil
	default:
		return false, true, fmt.Errorf("invalid %s=%q (expected true or false)", key, raw)
	}
}

// resolveNetworkConfig resolves CLI flags and OPENFACE_* environment fallbacks, validating
// all proxy URLs, HF mirrors, and BitTorrent trackers with strict SSRF and credential redaction.
func (nf *networkFlags) resolveNetworkConfig() (resolvedNetworkConfig, error) {
	if nf == nil {
		return resolvedNetworkConfig{}, nil
	}
	visited := nf.visitedFlags()

	proxies := fastfetch.ResolveProxyConfigWithTracker(nf.proxy, nf.catalogProxy, nf.webSeedProxy, nf.p2pProxy, nf.trackerProxy)
	if !nf.boundCatalog {
		proxies.Catalog = ""
	}
	if !nf.boundWebSeed {
		proxies.WebSeed = ""
	}
	if !nf.boundP2P {
		proxies.P2P = ""
		proxies.Tracker = ""
	}
	if err := proxies.Validate(); err != nil {
		return resolvedNetworkConfig{}, err
	}

	directPeers := false
	if nf.boundP2P {
		if visited["proxy-peer-connections"] {
			directPeers = !nf.proxyPeerConnections
		} else {
			envProxyPeers, envSet, bErr := parseOptionalBoolEnv("OPENFACE_PROXY_PEER_CONNECTIONS")
			if bErr != nil {
				return resolvedNetworkConfig{}, bErr
			}
			if envSet {
				directPeers = !envProxyPeers
			}
		}
	}

	out := resolvedNetworkConfig{
		Proxies:         proxies,
		DirectPeerConns: directPeers,
		ExplicitFlags:   visited,
	}
	if visited["proxy"] {
		out.ExplicitProxies.Global = strings.TrimSpace(nf.proxy)
	}
	if nf.boundCatalog && visited["catalog-proxy"] {
		out.ExplicitProxies.Catalog = strings.TrimSpace(nf.catalogProxy)
	}
	if nf.boundWebSeed && visited["webseed-proxy"] {
		out.ExplicitProxies.WebSeed = strings.TrimSpace(nf.webSeedProxy)
	}
	if nf.boundP2P && visited["p2p-proxy"] {
		out.ExplicitProxies.P2P = strings.TrimSpace(nf.p2pProxy)
	}
	if nf.boundP2P && visited["tracker-proxy"] {
		out.ExplicitProxies.Tracker = strings.TrimSpace(nf.trackerProxy)
	}
	if err := out.ExplicitProxies.Validate(); err != nil {
		return resolvedNetworkConfig{}, err
	}

	if nf.boundHFMirrors {
		var mirrors []string
		var err error
		if visited["hf-mirrors"] {
			if strings.TrimSpace(nf.hfMirrors) != "" {
				mirrors, err = fastfetch.ParseHFMirrors(nf.hfMirrors)
			}
		} else {
			mirrors, err = fastfetch.ResolveHFMirrors(nf.hfMirrors)
		}
		if err != nil {
			return resolvedNetworkConfig{}, fmt.Errorf("invalid --hf-mirrors: %w", err)
		}
		out.HFMirrors = mirrors
	}

	if nf.boundTrackers {
		trackersCSV := strings.TrimSpace(nf.trackers)
		if !visited["trackers"] && trackersCSV == "" {
			trackersCSV = strings.TrimSpace(os.Getenv("OPENFACE_TRACKERS"))
		}
		if trackersCSV != "" {
			validated, err := p2p.ValidateTrackers(splitCSVNonEmpty(trackersCSV), false)
			if err != nil {
				return resolvedNetworkConfig{}, fmt.Errorf("invalid --trackers: %w", err)
			}
			out.Trackers = validated
		}

		extraCSV := strings.TrimSpace(nf.extraTrackers)
		if !visited["extra-trackers"] && extraCSV == "" {
			extraCSV = strings.TrimSpace(os.Getenv("OPENFACE_EXTRA_TRACKERS"))
		}
		var combinedExtra []string
		if extraCSV != "" {
			combinedExtra = append(combinedExtra, splitCSVNonEmpty(extraCSV)...)
		}

		trackersFile := strings.TrimSpace(nf.trackersFile)
		if !visited["trackers-file"] && trackersFile == "" {
			trackersFile = strings.TrimSpace(os.Getenv("OPENFACE_TRACKERS_FILE"))
		}
		if trackersFile != "" {
			fileTrackers, err := p2p.LoadTrackersFile(trackersFile)
			if err != nil {
				return resolvedNetworkConfig{}, fmt.Errorf("invalid --trackers-file: %w", err)
			}
			combinedExtra = append(combinedExtra, fileTrackers...)
		}
		if len(combinedExtra) > 0 {
			validated, err := p2p.ValidateTrackers(combinedExtra, false)
			if err != nil {
				return resolvedNetworkConfig{}, fmt.Errorf("invalid extra trackers: %w", err)
			}
			out.ExtraTrackers = validated
		}
	}

	return out, nil
}

// catalogHTTPClient returns an *http.Client for OpenFace catalog API calls.
// When a catalog proxy is configured, it builds an SSRF-safe proxied client via
// fastfetch.NewSafeHTTPClientWithProxy; otherwise it preserves standard &http.Client{Timeout}
// behavior so localhost/httptest and custom http.DefaultTransport setups work unchanged.
func (c resolvedNetworkConfig) catalogHTTPClient(timeout time.Duration, apiURL string) (*http.Client, error) {
	proxyURL := strings.TrimSpace(c.Proxies.Catalog)
	if proxyURL == "" {
		return &http.Client{Timeout: timeout}, nil
	}
	allowLocal, _, _ := catalogAllowsLocalOrigin(apiURL)
	client, err := fastfetch.NewSafeHTTPClientWithProxy(timeout, allowLocal, proxyURL)
	if err != nil {
		return nil, fmt.Errorf("configure catalog proxy (%s): %w", fastfetch.RedactProxyURL(proxyURL), err)
	}
	return client, nil
}

// applyToP2PConfig applies resolved trackers, HF mirrors, and P2P/tracker/WebSeed proxy settings
// to cfg without mutating canonical torrent info dictionaries.
func (c resolvedNetworkConfig) applyToP2PConfig(cfg *p2p.Config) {
	if cfg == nil {
		return
	}
	if len(c.Trackers) > 0 {
		cfg.Trackers = append([]string(nil), c.Trackers...)
	}
	if len(c.ExtraTrackers) > 0 {
		cfg.ExtraTrackers = append([]string(nil), c.ExtraTrackers...)
	}
	if strings.TrimSpace(c.Proxies.P2P) != "" {
		cfg.ProxyURL = strings.TrimSpace(c.Proxies.P2P)
	}
	if strings.TrimSpace(c.Proxies.Tracker) != "" {
		cfg.TrackerProxyURL = strings.TrimSpace(c.Proxies.Tracker)
	}
	if c.DirectPeerConns {
		cfg.DirectPeerConns = true
	}
	if strings.TrimSpace(c.Proxies.WebSeed) != "" {
		cfg.WebSeedProxyURL = strings.TrimSpace(c.Proxies.WebSeed)
	}
	if len(c.HFMirrors) > 0 {
		cfg.HFMirrors = append([]string(nil), c.HFMirrors...)
	}
}

// effectiveTrackerProxy returns the resolved tracker proxy URL (explicit Tracker > P2P).
func (c resolvedNetworkConfig) effectiveTrackerProxy() string {
	if s := strings.TrimSpace(c.Proxies.Tracker); s != "" {
		return s
	}
	return strings.TrimSpace(c.Proxies.P2P)
}

// proxiesPeerConnections reports whether outgoing BitTorrent peer connections are routed
// through an explicit SOCKS5/SOCKS5h P2P proxy (false when only trackers are proxied or
// when --proxy-peer-connections=false / DirectPeerConns is set).
func (c resolvedNetworkConfig) proxiesPeerConnections() bool {
	return !c.DirectPeerConns && isExplicitSOCKS5P2PProxy(c.Proxies.P2P)
}

// effectiveTrackers returns the deduplicated tracker announce list resulting from
// c.Trackers (or OpenFace's default trackers when empty) plus c.ExtraTrackers.
func (c resolvedNetworkConfig) effectiveTrackers() []string {
	var base []string
	if len(c.Trackers) > 0 {
		base = append(base, c.Trackers...)
	} else {
		base = append(base, torrentpack.DefaultTrackers...)
	}
	base = append(base, c.ExtraTrackers...)

	out := make([]string, 0, len(base))
	seen := make(map[string]struct{}, len(base))
	for _, tr := range base {
		s := strings.TrimSpace(tr)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// redactedProxySummary formats configured proxies with all userinfo credentials redacted
// via fastfetch.RedactProxyURL. Returns "" if no explicit proxies are configured.
func (c resolvedNetworkConfig) redactedProxySummary() string {
	s := formatRedactedProxyConfig(c.Proxies)
	if s != "" && c.DirectPeerConns && (strings.TrimSpace(c.Proxies.P2P) != "" || strings.TrimSpace(c.Proxies.Tracker) != "") {
		s += " (peers direct)"
	}
	return s
}

func formatRedactedProxyConfig(p fastfetch.ProxyConfig) string {
	if p.IsEmpty() {
		return ""
	}
	g := fastfetch.RedactProxyURL(p.Global)
	cat := fastfetch.RedactProxyURL(p.Catalog)
	ws := fastfetch.RedactProxyURL(p.WebSeed)
	pp := fastfetch.RedactProxyURL(p.P2P)
	tr := fastfetch.RedactProxyURL(p.Tracker)

	if g != "" && (cat == "" || cat == g) && (ws == "" || ws == g) && (pp == "" || pp == g) && (tr == "" || tr == g) {
		return "all=" + g
	}
	var parts []string
	if cat != "" {
		parts = append(parts, "catalog="+cat)
	}
	if ws != "" {
		parts = append(parts, "webseed="+ws)
	}
	if pp != "" {
		parts = append(parts, "p2p="+pp)
	}
	if tr != "" && tr != pp {
		parts = append(parts, "tracker="+tr)
	}
	if len(parts) == 0 && g != "" {
		parts = append(parts, "global="+g)
	}
	return strings.Join(parts, ", ")
}

func isExplicitSOCKS5HProxy(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	return strings.HasPrefix(strings.ToLower(s), "socks5h://")
}
