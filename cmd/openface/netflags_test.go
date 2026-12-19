package main

import (
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/p2p"
)

func TestNetworkFlagsPrecedenceAndValidation(t *testing.T) {
	t.Setenv("OPENFACE_PROXY", "http://env-global:7890")
	t.Setenv("OPENFACE_CATALOG_PROXY", "http://env-catalog:7891")
	t.Setenv("OPENFACE_WEBSEED_PROXY", "socks5h://127.0.0.1:9050")
	t.Setenv("OPENFACE_P2P_PROXY", "")
	t.Setenv("OPENFACE_HF_MIRRORS", "https://hf-mirror.com")
	t.Setenv("OPENFACE_EXTRA_TRACKERS", "https://tracker.tamersunion.org:443/announce")
	t.Setenv("OPENFACE_TRACKERS", "")
	t.Setenv("OPENFACE_TRACKERS_FILE", "")

	// 1. Env defaults apply cleanly when no flags passed.
	fs1 := flag.NewFlagSet("test1", flag.ContinueOnError)
	nf1 := bindNetworkFlags(fs1)
	if err := fs1.Parse(nil); err != nil {
		t.Fatal(err)
	}
	cfg1, err := nf1.resolveNetworkConfig()
	if err != nil {
		t.Fatalf("resolveNetworkConfig(env): %v", err)
	}
	if cfg1.Proxies.Catalog != "http://env-catalog:7891" {
		t.Fatalf("Catalog proxy = %q, want http://env-catalog:7891", cfg1.Proxies.Catalog)
	}
	if cfg1.Proxies.WebSeed != "socks5h://127.0.0.1:9050" {
		t.Fatalf("WebSeed proxy = %q, want socks5h://127.0.0.1:9050", cfg1.Proxies.WebSeed)
	}
	if cfg1.Proxies.P2P != "http://env-global:7890" {
		t.Fatalf("P2P proxy = %q, want http://env-global:7890", cfg1.Proxies.P2P)
	}
	if !slices.Equal(cfg1.HFMirrors, []string{"https://hf-mirror.com"}) {
		t.Fatalf("HFMirrors = %v", cfg1.HFMirrors)
	}
	if !slices.Equal(cfg1.ExtraTrackers, []string{"https://tracker.tamersunion.org:443/announce"}) {
		t.Fatalf("ExtraTrackers = %v", cfg1.ExtraTrackers)
	}

	// 2. Global --proxy flag overrides OPENFACE_CATALOG_PROXY env, while explicit --webseed-proxy overrides --proxy.
	fs2 := flag.NewFlagSet("test2", flag.ContinueOnError)
	nf2 := bindNetworkFlags(fs2)
	if err := fs2.Parse([]string{
		"--proxy", "http://127.0.0.1:8080",
		"--webseed-proxy", "socks5h://127.0.0.1:9150",
	}); err != nil {
		t.Fatal(err)
	}
	cfg2, err := nf2.resolveNetworkConfig()
	if err != nil {
		t.Fatalf("resolveNetworkConfig(flags): %v", err)
	}
	if cfg2.Proxies.Catalog != "http://127.0.0.1:8080" {
		t.Fatalf("expected --proxy flag to beat OPENFACE_CATALOG_PROXY env, got %q", cfg2.Proxies.Catalog)
	}
	if cfg2.Proxies.WebSeed != "socks5h://127.0.0.1:9150" {
		t.Fatalf("expected --webseed-proxy flag to beat --proxy flag, got %q", cfg2.Proxies.WebSeed)
	}
	if cfg2.Proxies.P2P != "http://127.0.0.1:8080" {
		t.Fatalf("expected P2P proxy to inherit --proxy flag, got %q", cfg2.Proxies.P2P)
	}
}

func TestNetworkFlagsCredentialRedactionAndErrors(t *testing.T) {
	t.Setenv("OPENFACE_PROXY", "")
	t.Setenv("OPENFACE_CATALOG_PROXY", "")
	t.Setenv("OPENFACE_WEBSEED_PROXY", "")
	t.Setenv("OPENFACE_P2P_PROXY", "")
	t.Setenv("OPENFACE_HF_MIRRORS", "")
	t.Setenv("OPENFACE_EXTRA_TRACKERS", "")
	t.Setenv("OPENFACE_TRACKERS", "")
	t.Setenv("OPENFACE_TRACKERS_FILE", "")

	// Invalid scheme with embedded credentials must redact username & password in errors.
	fsBad := flag.NewFlagSet("bad", flag.ContinueOnError)
	nfBad := bindNetworkFlags(fsBad)
	if err := fsBad.Parse([]string{"--proxy", "ftp://alice:s3cr3tpass@proxy.example:8080"}); err != nil {
		t.Fatal(err)
	}
	_, err := nfBad.resolveNetworkConfig()
	if err == nil {
		t.Fatal("expected unsupported proxy scheme error")
	}
	if strings.Contains(err.Error(), "alice") || strings.Contains(err.Error(), "s3cr3tpass") {
		t.Fatalf("SECURITY: proxy credentials leaked in error: %v", err)
	}
	if !strings.Contains(err.Error(), "***@") {
		t.Fatalf("expected redacted ***@ marker in error, got: %v", err)
	}

	// Valid proxy with credentials must be redacted in redactedProxySummary().
	fsCred := flag.NewFlagSet("cred", flag.ContinueOnError)
	nfCred := bindNetworkFlags(fsCred)
	if err := fsCred.Parse([]string{"--proxy", "http://bob:topsecret@127.0.0.1:7890"}); err != nil {
		t.Fatal(err)
	}
	cfgCred, err := nfCred.resolveNetworkConfig()
	if err != nil {
		t.Fatalf("unexpected error for valid auth proxy: %v", err)
	}
	summary := cfgCred.redactedProxySummary()
	if strings.Contains(summary, "bob") || strings.Contains(summary, "topsecret") {
		t.Fatalf("SECURITY: credentials leaked in redactedProxySummary: %q", summary)
	}
	if !strings.Contains(summary, "http://***@127.0.0.1:7890") {
		t.Fatalf("unexpected redacted summary: %q", summary)
	}

	// Reject cleartext http:// HF mirrors.
	fsMirror := flag.NewFlagSet("mirror", flag.ContinueOnError)
	nfMirror := bindNetworkFlags(fsMirror)
	if err := fsMirror.Parse([]string{"--hf-mirrors", "http://insecure.example"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nfMirror.resolveNetworkConfig(); err == nil {
		t.Fatal("expected error for cleartext http:// HF mirror")
	}
}

func TestNetworkFlagsTrackersFileAndP2PApply(t *testing.T) {
	t.Setenv("OPENFACE_PROXY", "")
	t.Setenv("OPENFACE_CATALOG_PROXY", "")
	t.Setenv("OPENFACE_WEBSEED_PROXY", "")
	t.Setenv("OPENFACE_P2P_PROXY", "")
	t.Setenv("OPENFACE_HF_MIRRORS", "")
	t.Setenv("OPENFACE_EXTRA_TRACKERS", "")
	t.Setenv("OPENFACE_TRACKERS", "")
	t.Setenv("OPENFACE_TRACKERS_FILE", "")

	trFile := filepath.Join(t.TempDir(), "trackers.txt")
	content := "# comment line\n\nhttps://tracker.tamersunion.org:443/announce\nudp://tracker.opentrackr.org:1337/announce\n"
	if err := os.WriteFile(trFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	fs := flag.NewFlagSet("tr", flag.ContinueOnError)
	nf := bindNetworkFlags(fs)
	if err := fs.Parse([]string{
		"--hf-mirrors", "https://hf-mirror.com,https://mirror.example/hf/",
		"--trackers", "https://tracker.gbitt.info:443/announce",
		"--extra-trackers", "https://tracker.tamersunion.org:443/announce",
		"--trackers-file", trFile,
		"--catalog-proxy", "http://127.0.0.1:7890",
		"--webseed-proxy", "http://127.0.0.1:7891",
		"--p2p-proxy", "socks5h://127.0.0.1:9050",
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := nf.resolveNetworkConfig()
	if err != nil {
		t.Fatalf("resolveNetworkConfig: %v", err)
	}
	if len(cfg.ExtraTrackers) != 2 {
		t.Fatalf("expected 2 deduplicated extra trackers, got %v", cfg.ExtraTrackers)
	}

	var p2pCfg p2p.Config
	cfg.applyToP2PConfig(&p2pCfg)
	if !slices.Equal(p2pCfg.Trackers, []string{"https://tracker.gbitt.info:443/announce"}) {
		t.Fatalf("p2pCfg.Trackers = %v", p2pCfg.Trackers)
	}
	if len(p2pCfg.ExtraTrackers) != 2 {
		t.Fatalf("p2pCfg.ExtraTrackers = %v", p2pCfg.ExtraTrackers)
	}
	if p2pCfg.ProxyURL != "socks5h://127.0.0.1:9050" || p2pCfg.WebSeedProxyURL != "http://127.0.0.1:7891" {
		t.Fatalf("unexpected p2p proxies: p2p=%q webseed=%q", p2pCfg.ProxyURL, p2pCfg.WebSeedProxyURL)
	}
	if !slices.Equal(p2pCfg.HFMirrors, []string{"https://hf-mirror.com", "https://mirror.example/hf"}) {
		t.Fatalf("p2pCfg.HFMirrors = %v", p2pCfg.HFMirrors)
	}

	// catalogHTTPClient builds a proxied client when Catalog proxy is configured.
	catClient, err := cfg.catalogHTTPClient(5*time.Second, "https://openface.co")
	if err != nil || catClient == nil || catClient.Transport == nil {
		t.Fatalf("expected proxied catalog client with Transport, got client=%v err=%v", catClient, err)
	}
	// Empty config preserves nil Transport (uses http.DefaultTransport for httptest/unit tests).
	var emptyCfg resolvedNetworkConfig
	plainClient, err := emptyCfg.catalogHTTPClient(5*time.Second, "http://127.0.0.1:8080")
	if err != nil || plainClient == nil || plainClient.Transport != nil {
		t.Fatalf("expected plain default client when no catalog proxy configured, got client=%v err=%v", plainClient, err)
	}

	// Reject private/insecure tracker in --extra-trackers.
	fsBadTr := flag.NewFlagSet("badtr", flag.ContinueOnError)
	nfBadTr := bindNetworkFlags(fsBadTr)
	if err := fsBadTr.Parse([]string{"--extra-trackers", "http://127.0.0.1:8080/announce"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nfBadTr.resolveNetworkConfig(); err == nil {
		t.Fatal("expected error for insecure local tracker")
	}
}
