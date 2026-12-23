package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCLIHelpers(t *testing.T) {
	// parseRateFlag
	for in, want := range map[string]int64{
		"":          0,
		"0":         0,
		"unlimited": 0,
		"10MB":      10_000_000,
		"5MB/s":     5_000_000,
		"2MiB/S":    2 << 20,
	} {
		got, err := parseRateFlag(in)
		if err != nil || got != want {
			t.Errorf("parseRateFlag(%q) = (%d, %v), want (%d, nil)", in, got, err, want)
		}
	}
	if _, err := parseRateFlag("-5MB"); err == nil {
		t.Error("expected parseRateFlag(-5MB) to fail")
	}

	// parseMinFreeDiskFlag
	for in, want := range map[string]int64{
		"10GB":     10_000_000_000,
		"5GiB":     5 << 30,
		"0":        0,
		"0B":       0,
		"off":      0,
		"disabled": 0,
	} {
		got, err := parseMinFreeDiskFlag(in)
		if err != nil || got != want {
			t.Errorf("parseMinFreeDiskFlag(%q) = (%d, %v), want (%d, nil)", in, got, err, want)
		}
	}
	if _, err := parseMinFreeDiskFlag("bogus"); err == nil {
		t.Error("expected parseMinFreeDiskFlag(bogus) to fail")
	}

	// splitCSV
	if got := splitCSV(" Qwen/Qwen3-0.6B , , dataset/org/ds "); !reflect.DeepEqual(got, []string{"Qwen/Qwen3-0.6B", "dataset/org/ds"}) {
		t.Errorf("splitCSV unexpected: %v", got)
	}
	if got := splitCSV(" , "); got != nil {
		t.Errorf("splitCSV empty expected nil, got %v", got)
	}

	// envBoolOr (covering OPENFACE_ALLOW_UNVERIFIED / ENABLE_REBALANCE / SEED_CATALOG truthy & falsy variants)
	for _, raw := range []string{"1", "true", "TRUE", "yes", "ON"} {
		t.Setenv("OPENFACE_ALLOW_UNVERIFIED", raw)
		if !envBoolOr("OPENFACE_ALLOW_UNVERIFIED", false) {
			t.Errorf("expected true for OPENFACE_ALLOW_UNVERIFIED=%q", raw)
		}
	}
	for _, raw := range []string{"0", "false", "FALSE", "no", "OFF"} {
		t.Setenv("ENABLE_REBALANCE", raw)
		if envBoolOr("ENABLE_REBALANCE", true) {
			t.Errorf("expected false for ENABLE_REBALANCE=%q", raw)
		}
		t.Setenv("SEED_CATALOG", raw)
		if envBoolOr("SEED_CATALOG", true) {
			t.Errorf("expected false for SEED_CATALOG=%q", raw)
		}
	}
	t.Setenv("SEED_CATALOG", "")
	if !envBoolOr("SEED_CATALOG", true) {
		t.Error("expected default true when SEED_CATALOG is empty")
	}
	t.Setenv("TEST_OPENFACE_BOOL_BAD", "maybe")
	if !envBoolOr("TEST_OPENFACE_BOOL_BAD", true) {
		t.Error("expected fallback true for unrecognized bool value")
	}
	if envBoolOr("TEST_OPENFACE_BOOL_UNSET", false) {
		t.Error("expected fallback false for unset env var")
	}

	if version != "0.5.0" {
		t.Errorf("expected default version 0.5.0, got %q", version)
	}
}

func TestResolveNetworkFlagsV050(t *testing.T) {
	clearEnv := func() {
		for _, k := range []string{
			"OPENFACE_HF_MIRRORS",
			"OPENFACE_PROXY",
			"OPENFACE_CATALOG_PROXY",
			"OPENFACE_WEBSEED_PROXY",
			"OPENFACE_P2P_PROXY",
			"OPENFACE_TRACKER_PROXY",
			"OPENFACE_PROXY_PEER_CONNECTIONS",
		} {
			t.Setenv(k, "")
		}
	}

	// 1. Trackers file merges into ExtraTrackers when --trackers is empty.
	clearEnv()
	trackersPath := filepath.Join(t.TempDir(), "trackers.txt")
	content := "# comment line\n\nudp://tracker.file-a.example:1337/announce\nhttps://tracker.file-b.example/announce\n"
	if err := os.WriteFile(trackersPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := resolveNetworkFlags(networkFlags{
		HFMirrors:     "https://hf-mirror.com/,https://mirror2.example/hf",
		ExtraTrackers: "udp://tracker.extra.example:6969/announce",
		TrackersFile:  trackersPath,
		Proxy:         "http://127.0.0.1:7890",
		WebSeedProxy:  "socks5h://127.0.0.1:9050",
	})
	if err != nil {
		t.Fatalf("resolveNetworkFlags failed: %v", err)
	}
	wantMirrors := []string{"https://hf-mirror.com", "https://mirror2.example/hf"}
	if !reflect.DeepEqual(cfg.HFMirrors, wantMirrors) {
		t.Fatalf("HFMirrors = %v, want %v", cfg.HFMirrors, wantMirrors)
	}
	if len(cfg.Trackers) != 0 {
		t.Fatalf("expected empty replacement Trackers, got %v", cfg.Trackers)
	}
	wantExtra := []string{
		"udp://tracker.extra.example:6969/announce",
		"udp://tracker.file-a.example:1337/announce",
		"https://tracker.file-b.example/announce",
	}
	if !reflect.DeepEqual(cfg.ExtraTrackers, wantExtra) {
		t.Fatalf("ExtraTrackers = %v, want %v", cfg.ExtraTrackers, wantExtra)
	}
	if cfg.Proxy.Catalog != "http://127.0.0.1:7890" || cfg.Proxy.P2P != "http://127.0.0.1:7890" || cfg.Proxy.WebSeed != "socks5h://127.0.0.1:9050" {
		t.Fatalf("unexpected resolved proxy config: %+v", cfg.Proxy)
	}

	// 2. Trackers file merges into replacement Trackers when --trackers is set.
	clearEnv()
	cfgRep, err := resolveNetworkFlags(networkFlags{
		Trackers:     "https://tracker.primary.example/announce",
		TrackersFile: trackersPath,
	})
	if err != nil {
		t.Fatalf("resolveNetworkFlags replacement failed: %v", err)
	}
	wantRep := []string{
		"https://tracker.primary.example/announce",
		"udp://tracker.file-a.example:1337/announce",
		"https://tracker.file-b.example/announce",
	}
	if !reflect.DeepEqual(cfgRep.Trackers, wantRep) {
		t.Fatalf("Trackers = %v, want %v", cfgRep.Trackers, wantRep)
	}
	if len(cfgRep.ExtraTrackers) != 0 {
		t.Fatalf("expected empty ExtraTrackers when file merged into Trackers, got %v", cfgRep.ExtraTrackers)
	}

	// 3. Env var fallbacks (OPENFACE_HF_MIRRORS, OPENFACE_PROXY, OPENFACE_CATALOG_PROXY, OPENFACE_P2P_PROXY) + CLI flag precedence.
	clearEnv()
	t.Setenv("OPENFACE_HF_MIRRORS", "https://hf-mirror.com")
	t.Setenv("OPENFACE_PROXY", "http://127.0.0.1:7890")
	t.Setenv("OPENFACE_CATALOG_PROXY", "socks5h://127.0.0.1:9050")
	t.Setenv("OPENFACE_P2P_PROXY", "socks5://127.0.0.1:1080")
	cfgEnv, err := resolveNetworkFlags(networkFlags{})
	if err != nil {
		t.Fatalf("resolveNetworkFlags env fallback failed: %v", err)
	}
	if !reflect.DeepEqual(cfgEnv.HFMirrors, []string{"https://hf-mirror.com"}) {
		t.Fatalf("env HFMirrors = %v", cfgEnv.HFMirrors)
	}
	if cfgEnv.Proxy.Catalog != "socks5h://127.0.0.1:9050" || cfgEnv.Proxy.WebSeed != "http://127.0.0.1:7890" || cfgEnv.Proxy.P2P != "socks5://127.0.0.1:1080" {
		t.Fatalf("unexpected env proxy config: %+v", cfgEnv.Proxy)
	}

	// CLI global --proxy overrides env component proxies per ResolveProxyConfig precedence.
	cfgOverride, err := resolveNetworkFlags(networkFlags{Proxy: "http://127.0.0.1:8118"})
	if err != nil {
		t.Fatalf("resolveNetworkFlags CLI global override failed: %v", err)
	}
	if cfgOverride.Proxy.Catalog != "http://127.0.0.1:8118" || cfgOverride.Proxy.WebSeed != "http://127.0.0.1:8118" || cfgOverride.Proxy.P2P != "http://127.0.0.1:8118" {
		t.Fatalf("expected CLI --proxy to override env proxies, got %+v", cfgOverride.Proxy)
	}

	// 4. Invalid proxy error must redact credentials.
	clearEnv()
	_, err = resolveNetworkFlags(networkFlags{
		CatalogProxy: "ftp://secretuser:secretpass@127.0.0.1:8080",
	})
	if err == nil {
		t.Fatal("expected error for unsupported proxy scheme")
	}
	if strings.Contains(err.Error(), "secretuser") || strings.Contains(err.Error(), "secretpass") {
		t.Fatalf("SECURITY: validation error leaked proxy credentials: %v", err)
	}
	if !strings.Contains(err.Error(), "***@127.0.0.1:8080") {
		t.Fatalf("expected redacted proxy in error, got: %v", err)
	}

	// 5. Unsafe tracker inside trackers file is rejected.
	badTrackersPath := filepath.Join(t.TempDir(), "bad-trackers.txt")
	if err := os.WriteFile(badTrackersPath, []byte("http://insecure.tracker.example/announce\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveNetworkFlags(networkFlags{TrackersFile: badTrackersPath}); err == nil {
		t.Fatal("expected cleartext http:// tracker in --trackers-file to be rejected")
	}

	// 6. Invalid HF mirror is rejected.
	if _, err := resolveNetworkFlags(networkFlags{HFMirrors: "http://not-https.example"}); err == nil {
		t.Fatal("expected cleartext http:// HF mirror to be rejected")
	}

	// 7. Issue #50: Dedicated --tracker-proxy / OPENFACE_TRACKER_PROXY & DirectPeerConns.
	clearEnv()
	t.Setenv("OPENFACE_TRACKER_PROXY", "socks5h://127.0.0.1:1081")
	cfgTrEnv, err := resolveNetworkFlags(networkFlags{DirectPeerConns: true})
	if err != nil {
		t.Fatalf("resolveNetworkFlags tracker-only env failed: %v", err)
	}
	if cfgTrEnv.Proxy.Tracker != "socks5h://127.0.0.1:1081" || cfgTrEnv.Proxy.P2P != "" || !cfgTrEnv.DirectPeerConns {
		t.Fatalf("unexpected tracker-only env config: %+v", cfgTrEnv)
	}
	cfgTrFlag, err := resolveNetworkFlags(networkFlags{
		P2PProxy:        "socks5h://127.0.0.1:1080",
		TrackerProxy:    "socks5h://127.0.0.1:1082",
		DirectPeerConns: false,
	})
	if err != nil {
		t.Fatalf("resolveNetworkFlags split tracker+p2p failed: %v", err)
	}
	if cfgTrFlag.Proxy.P2P != "socks5h://127.0.0.1:1080" || cfgTrFlag.Proxy.Tracker != "socks5h://127.0.0.1:1082" || cfgTrFlag.DirectPeerConns {
		t.Fatalf("unexpected split tracker+p2p config: %+v", cfgTrFlag)
	}
}
