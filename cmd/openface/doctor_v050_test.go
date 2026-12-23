package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/fastfetch"
	"github.com/openface-ai/openface/pkg/hfclient"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
)

func findDoctorCheck(t *testing.T, rep doctorReport, name string) doctorCheck {
	t.Helper()
	for _, c := range rep.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("doctor check %q not found in report: %+v", name, rep.Checks)
	return doctorCheck{}
}

func TestDoctorV050ProxyRedactionAndTorDetection(t *testing.T) {
	mockOKClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		}),
	}

	// 1. Valid authenticated proxy: TCP dial succeeds and credentials are strictly redacted.
	var dialed []string
	repOK := runDoctorChecks(context.Background(), doctorOptions{
		APIURL:           "https://openface.co",
		SeedHome:         t.TempDir(),
		HFCacheDir:       t.TempDir(),
		HTTPClient:       mockOKClient,
		LinkProbeBaseDir: t.TempDir(),
		Network: resolvedNetworkConfig{
			Proxies: fastfetch.ProxyConfig{
				Global:  "http://alice:hunter2secret@127.0.0.1:7890",
				Catalog: "http://alice:hunter2secret@127.0.0.1:7890",
				WebSeed: "http://alice:hunter2secret@127.0.0.1:7890",
				P2P:     "socks5h://bob:p2psecret@127.0.0.1:9050",
			},
		},
		ProxyDialFn: func(_ context.Context, addr string) error {
			dialed = append(dialed, addr)
			return nil
		},
		TorDetectFn: func(context.Context) string { return "socks5h://127.0.0.1:9050" },
		NATProbeFn: func(_ context.Context, port int, upnp bool) p2p.NATStatus {
			return p2p.NATStatus{ListenPort: port, UPnPEnabled: upnp, ExternalReachable: p2p.NATReachableOpen}
		},
		TrackerProbeFn: func(_ context.Context, rawURL string, _ time.Duration, _ string) p2p.TrackerProbeResult {
			return p2p.TrackerProbeResult{URL: rawURL, Reachable: true, Latency: 12 * time.Millisecond}
		},
		DHTProbeFn: func(_ context.Context, _ time.Duration) (int, int, string, error) {
			return 2, 3, "router1 ok", nil
		},
	})
	if !repOK.Passed {
		t.Fatalf("expected doctor with reachable proxies to pass, got:\n%s", renderDoctorReport(repOK))
	}
	renderedOK := renderDoctorReport(repOK)
	if strings.Contains(renderedOK, "alice") || strings.Contains(renderedOK, "hunter2secret") ||
		strings.Contains(renderedOK, "bob") || strings.Contains(renderedOK, "p2psecret") {
		t.Fatalf("SECURITY: raw proxy credentials leaked into doctor report:\n%s", renderedOK)
	}
	proxyChk := findDoctorCheck(t, repOK, "proxy")
	if proxyChk.Status != "ok" || !strings.Contains(proxyChk.Summary, "***@127.0.0.1:7890") {
		t.Fatalf("unexpected proxy check: %+v", proxyChk)
	}
	if len(dialed) != 2 {
		t.Fatalf("expected 2 unique proxy endpoints dialed, got %v", dialed)
	}

	// 2. Unreachable authenticated proxy fails cleanly without leaking credentials.
	repFail := runDoctorChecks(context.Background(), doctorOptions{
		APIURL:           "https://openface.co",
		SeedHome:         t.TempDir(),
		HFCacheDir:       t.TempDir(),
		HTTPClient:       mockOKClient,
		LinkProbeBaseDir: t.TempDir(),
		Network: resolvedNetworkConfig{
			Proxies: fastfetch.ProxyConfig{
				Global:  "http://carol:mytopsecret@127.0.0.1:17890",
				Catalog: "http://carol:mytopsecret@127.0.0.1:17890",
			},
		},
		ProxyDialFn: func(_ context.Context, addr string) error {
			return errors.New("connection refused")
		},
		TorDetectFn: func(context.Context) string { return "" },
		NATProbeFn: func(_ context.Context, port int, upnp bool) p2p.NATStatus {
			return p2p.NATStatus{ListenPort: port, UPnPEnabled: upnp, ExternalReachable: p2p.NATReachableOpen}
		},
	})
	if repFail.Passed {
		t.Fatal("expected doctor to fail when configured proxy is unreachable")
	}
	renderedFail := renderDoctorReport(repFail)
	if strings.Contains(renderedFail, "carol") || strings.Contains(renderedFail, "mytopsecret") {
		t.Fatalf("SECURITY: credentials leaked on proxy dial failure:\n%s", renderedFail)
	}
	if findDoctorCheck(t, repFail, "proxy").Status != "fail" {
		t.Fatalf("expected proxy check status=fail, got %+v", findDoctorCheck(t, repFail, "proxy"))
	}

	// 3. Direct mode with local Tor SOCKS5 detected reports informational hint.
	torCheck := doctorCheckProxy(context.Background(), doctorOptions{
		TorDetectFn: func(context.Context) string { return "socks5h://127.0.0.1:9050" },
	})
	if torCheck.Status != "ok" || !strings.Contains(torCheck.Summary, "socks5h://127.0.0.1:9050") {
		t.Fatalf("expected informational Tor SOCKS5 detection, got %+v", torCheck)
	}

	// 4. Invalid proxy URL fails even in --offline mode and redacts credentials.
	badProxyCheck := doctorCheckProxy(context.Background(), doctorOptions{
		Offline: true,
		Network: resolvedNetworkConfig{
			Proxies: fastfetch.ProxyConfig{
				Global: "ftp://dave:secret99@proxy.example:8080",
			},
		},
	})
	if badProxyCheck.Status != "fail" {
		t.Fatalf("expected invalid proxy to fail, got %+v", badProxyCheck)
	}
	if strings.Contains(badProxyCheck.Detail, "dave") || strings.Contains(badProxyCheck.Detail, "secret99") {
		t.Fatalf("SECURITY: credentials leaked in invalid proxy detail: %+v", badProxyCheck)
	}
}

func TestDoctorV050HFMirrorFallbackAndTrackersAndDHT(t *testing.T) {
	// Mock HTTP transport where primary huggingface.co is blocked (HTTP 451) while
	// configured --hf-mirrors URL returns 200 OK.
	client := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			switch strings.ToLower(r.URL.Hostname()) {
			case "openface.co":
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, `{"status":"ok"}`)
			case "huggingface.co":
				w.WriteHeader(http.StatusUnavailableForLegalReasons)
			case "hf-mirror.com":
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}),
	}

	rep := runDoctorChecks(context.Background(), doctorOptions{
		APIURL:           "https://openface.co",
		SeedHome:         t.TempDir(),
		HFCacheDir:       t.TempDir(),
		HTTPClient:       client,
		LinkProbeBaseDir: t.TempDir(),
		HFMirrors:        []string{"https://hf-mirror.com"},
		Trackers: []string{
			"udp://tracker.opentrackr.org:1337/announce",
			"https://tracker.tamersunion.org:443/announce",
			"udp://dead.tracker.example:6969/announce",
		},
		TrackerProbeFn: func(_ context.Context, rawURL string, _ time.Duration, _ string) p2p.TrackerProbeResult {
			if strings.Contains(rawURL, "dead.tracker.example") {
				return p2p.TrackerProbeResult{URL: rawURL, Scheme: "udp", Reachable: false, Status: "error", Error: "timeout"}
			}
			return p2p.TrackerProbeResult{URL: rawURL, Scheme: "udp", Reachable: true, Latency: 25 * time.Millisecond, Status: "bep15-connected"}
		},
		DHTProbeFn: func(_ context.Context, _ time.Duration) (int, int, string, error) {
			return 2, 3, "router.bittorrent.com:6881 (ok 18ms)", nil
		},
		NATProbeFn: func(_ context.Context, port int, upnp bool) p2p.NATStatus {
			return p2p.NATStatus{ListenPort: port, UPnPEnabled: upnp, ExternalReachable: p2p.NATReachableOpen}
		},
	})

	if !rep.Passed {
		t.Fatalf("expected doctor to pass when HF mirror fallback and trackers succeed:\n%s", renderDoctorReport(rep))
	}

	hfChk := findDoctorCheck(t, rep, "hf_mirrors")
	if hfChk.Status != "warn" || !strings.Contains(hfChk.Summary, "1/1 HF mirror(s) reachable") {
		t.Fatalf("expected hf_mirrors fallback warn check, got: %+v", hfChk)
	}
	if !strings.Contains(hfChk.Detail, "hf-mirror.com") || !strings.Contains(hfChk.Detail, "HTTP 451") {
		t.Fatalf("expected per-endpoint details in hf_mirrors check, got: %+v", hfChk)
	}

	trChk := findDoctorCheck(t, rep, "trackers")
	if trChk.Status != "ok" || !strings.Contains(trChk.Summary, "2/3 BitTorrent tracker(s) reachable") {
		t.Fatalf("expected trackers check 2/3 reachable, got: %+v", trChk)
	}
	if !strings.Contains(trChk.Detail, "25ms") || !strings.Contains(trChk.Detail, "timeout") {
		t.Fatalf("expected latency and error in trackers detail, got: %+v", trChk)
	}

	dhtChk := findDoctorCheck(t, rep, "dht")
	if dhtChk.Status != "ok" || !strings.Contains(dhtChk.Summary, "2/3 bootstrap router(s)") {
		t.Fatalf("expected dht ok check, got: %+v", dhtChk)
	}

	// All trackers unreachable -> warn with actionable guidance.
	trWarn := doctorCheckTrackers(context.Background(), doctorOptions{
		Trackers: []string{"udp://dead.example:1337/announce"},
		TrackerProbeFn: func(_ context.Context, rawURL string, _ time.Duration, _ string) p2p.TrackerProbeResult {
			return p2p.TrackerProbeResult{URL: rawURL, Reachable: false, Error: "i/o timeout"}
		},
	})
	if trWarn.Status != "warn" || !strings.Contains(trWarn.Summary, "0/1") {
		t.Fatalf("expected warn on 0/1 reachable trackers, got %+v", trWarn)
	}
}

func TestDoctorV050OfflineSkipsAllLiveNetworkProbes(t *testing.T) {
	probedProxy := false
	probedTracker := false
	probedDHT := false

	rep := runDoctorChecks(context.Background(), doctorOptions{
		APIURL:           "https://openface.co",
		SeedHome:         t.TempDir(),
		HFCacheDir:       t.TempDir(),
		Offline:          true,
		LinkProbeBaseDir: t.TempDir(),
		HFMirrors:        []string{"https://hf-mirror.com"},
		Trackers:         []string{"udp://tracker.opentrackr.org:1337/announce"},
		Network: resolvedNetworkConfig{
			Proxies: fastfetch.ProxyConfig{
				Global: "http://user:pw@127.0.0.1:7890",
			},
		},
		ProxyDialFn: func(context.Context, string) error {
			probedProxy = true
			return nil
		},
		TrackerProbeFn: func(context.Context, string, time.Duration, string) p2p.TrackerProbeResult {
			probedTracker = true
			return p2p.TrackerProbeResult{}
		},
		DHTProbeFn: func(context.Context, time.Duration) (int, int, string, error) {
			probedDHT = true
			return 0, 0, "", nil
		},
	})

	if !rep.Passed {
		t.Fatalf("expected offline doctor check to pass, got:\n%s", renderDoctorReport(rep))
	}
	if probedProxy || probedTracker || probedDHT {
		t.Fatalf("offline mode must skip live probes (proxy=%v tracker=%v dht=%v)", probedProxy, probedTracker, probedDHT)
	}
	for _, name := range []string{"gateway", "proxy", "hf_mirrors", "trackers", "dht", "nat_reachability"} {
		chk := findDoctorCheck(t, rep, name)
		if chk.Status != "skip" {
			t.Fatalf("expected check %q status=skip under --offline, got %+v", name, chk)
		}
	}
	if strings.Contains(renderDoctorReport(rep), "user:pw") {
		t.Fatalf("SECURITY: proxy credentials leaked in offline doctor output:\n%s", renderDoctorReport(rep))
	}
}

func TestV050SeedConfigStatusRedactionPullMirrorsAndCompletions(t *testing.T) {
	t.Setenv("OPENFACE_PROXY", "")
	t.Setenv("OPENFACE_CATALOG_PROXY", "")
	t.Setenv("OPENFACE_WEBSEED_PROXY", "")
	t.Setenv("OPENFACE_P2P_PROXY", "")
	t.Setenv("OPENFACE_TRACKER_PROXY", "")
	t.Setenv("OPENFACE_PROXY_PEER_CONNECTIONS", "")
	t.Setenv("OPENFACE_HF_MIRRORS", "")
	t.Setenv("OPENFACE_EXTRA_TRACKERS", "")
	t.Setenv("OPENFACE_TRACKERS", "")
	t.Setenv("OPENFACE_TRACKERS_FILE", "")

	// 1. Seed daemon config persists network settings with 0600 permissions, and status redacts credentials.
	home := t.TempDir()
	origStart := ensureSeedDaemonRunningFn
	ensureSeedDaemonRunningFn = func(string, string, bool) (int, error) { return 4242, nil }
	t.Cleanup(func() { ensureSeedDaemonRunningFn = origStart })

	if err := cmdSeedOn([]string{
		"--home", home,
		"--hf-mirrors", "https://hf-mirror.com",
		"--extra-trackers", "https://tracker.tamersunion.org:443/announce",
		"--proxy", "http://seederuser:seederpass@127.0.0.1:7890",
	}); err != nil {
		t.Fatalf("cmdSeedOn with network flags: %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(seedConfigPath(home))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("seed config.json perm = %o, want 0600", fi.Mode().Perm())
		}
	}

	rep := buildLocalStatusReport(home, "", "", time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	txt := renderStatusText(rep)
	rawJSON, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(txt, "seederuser") || strings.Contains(txt, "seederpass") {
		t.Fatalf("SECURITY: raw proxy credentials leaked in status text:\n%s", txt)
	}
	if strings.Contains(string(rawJSON), "seederuser") || strings.Contains(string(rawJSON), "seederpass") {
		t.Fatalf("SECURITY: raw proxy credentials leaked in status JSON:\n%s", string(rawJSON))
	}
	if !strings.Contains(txt, "http://***@127.0.0.1:7890") || !strings.Contains(txt, "Trackers") || !strings.Contains(txt, "https://hf-mirror.com") {
		t.Fatalf("expected redacted proxy, trackers, and HF mirrors in status output:\n%s", txt)
	}

	// 2. buildManifestPullFilesWithOptions adds pinned-commit HF mirror URLs and honors explicit socks5h:// for .onion WebSeeds.
	rev := strings.Repeat("a", 40)
	entry := &catalog.Entry{
		Manifest: manifest.Manifest{
			RepoID:   "Qwen/Qwen3-0.6B-FP8",
			RepoType: "model",
			Revision: rev,
			WebSeeds: []string{"http://examplev3onionaddress1234567890abcdefghijklmnopqr.onion/ws"},
			Files: []manifest.FileEntry{
				{Path: "config.json", SizeBytes: 128, SHA256: strings.Repeat("b", 64)},
			},
		},
	}
	hf := hfclient.NewClient("")
	pullFiles := buildManifestPullFilesWithOptions(entry, "model", "Qwen/Qwen3-0.6B-FP8", hf, false, "", []string{"https://hf-mirror.com"}, "socks5h://127.0.0.1:9050")
	if len(pullFiles) != 1 {
		t.Fatalf("expected 1 pullFile, got %d", len(pullFiles))
	}
	wantMirrorURL := "https://hf-mirror.com/Qwen/Qwen3-0.6B-FP8/resolve/" + rev + "/config.json"
	foundMirror := false
	foundOnion := false
	for _, u := range pullFiles[0].urls {
		if u == wantMirrorURL {
			foundMirror = true
		}
		if strings.Contains(u, ".onion") {
			foundOnion = true
		}
	}
	if !foundMirror {
		t.Fatalf("expected pinned-commit HF mirror URL %q in %v", wantMirrorURL, pullFiles[0].urls)
	}
	if !foundOnion {
		t.Fatalf("expected .onion WebSeed permitted under explicit socks5h:// proxy, got %v", pullFiles[0].urls)
	}

	// 3. cmdUpdate rejects invalid --proxy with redacted credentials.
	updErr := cmdUpdate([]string{"--check", "--version", "v0.5.0", "--proxy", "ftp://upd:secretpw@proxy.example:8080"})
	if updErr == nil {
		t.Fatal("expected invalid --proxy in cmdUpdate to fail")
	}
	if strings.Contains(updErr.Error(), "secretpw") {
		t.Fatalf("SECURITY: credentials leaked in update error: %v", updErr)
	}

	// 4. Completion scripts include all v0.5.0 commands and restricted-network flags.
	for _, sh := range []string{"bash", "zsh", "fish", "powershell"} {
		script, err := generateCompletionScript(sh)
		if err != nil {
			t.Fatalf("generateCompletionScript(%s): %v", sh, err)
		}
		for _, tok := range []string{
			"trust", "build-static",
			"hf-mirrors", "extra-trackers", "trackers-file",
			"catalog-proxy", "webseed-proxy", "p2p-proxy",
			"tracker-proxy", "proxy-peer-connections",
			"release-mirrors", "offline",
		} {
			if !strings.Contains(script, tok) {
				t.Fatalf("completion(%s) missing v0.5.0 token %q", sh, tok)
			}
		}
	}
}

func TestPullSeedDoesNotPersistAmbientEnvProxyCredentials(t *testing.T) {
	t.Setenv("OPENFACE_PROXY", "http://u:secret@127.0.0.1:7890")
	t.Setenv("OPENFACE_CATALOG_PROXY", "http://cat:catsecret@127.0.0.1:7891")
	t.Setenv("OPENFACE_WEBSEED_PROXY", "http://ws:wssecret@127.0.0.1:7892")
	t.Setenv("OPENFACE_P2P_PROXY", "socks5h://p2p:p2psecret@127.0.0.1:9050")
	t.Setenv("OPENFACE_TRACKER_PROXY", "socks5h://tr:trsecret@127.0.0.1:9051")
	t.Setenv("OPENFACE_PROXY_PEER_CONNECTIONS", "false")
	t.Setenv("OPENFACE_HF_MIRRORS", "")
	t.Setenv("OPENFACE_EXTRA_TRACKERS", "")
	t.Setenv("OPENFACE_TRACKERS", "")
	t.Setenv("OPENFACE_TRACKERS_FILE", "")

	origStart := ensureSeedDaemonRunningFn
	ensureSeedDaemonRunningFn = func(string, string, bool) (int, error) { return 4242, nil }
	t.Cleanup(func() { ensureSeedDaemonRunningFn = origStart })

	// Resolve network flags WITHOUT passing any explicit --proxy CLI flags.
	fs := flag.NewFlagSet("pull", flag.ContinueOnError)
	nf := bindNetworkFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatalf("parse flags: %v", err)
	}
	netCfg, err := nf.resolveNetworkConfig()
	if err != nil {
		t.Fatalf("resolveNetworkConfig: %v", err)
	}
	if netCfg.Proxies.Global != "http://u:secret@127.0.0.1:7890" {
		t.Fatalf("expected runtime Proxies.Global to inherit OPENFACE_PROXY, got %q", netCfg.Proxies.Global)
	}

	dlDir := t.TempDir()
	weightPath := filepath.Join(dlDir, "model.safetensors")
	if err := os.WriteFile(weightPath, []byte("weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := &catalog.Entry{
		HasTorrentBlob: true,
		Manifest: manifest.Manifest{
			RepoID:     "Qwen/Qwen3-0.6B-FP8",
			RepoType:   "model",
			Revision:   strings.Repeat("a", 40),
			InfoHashV2: strings.Repeat("b", 64),
			Files: []manifest.FileEntry{
				{Path: "model.safetensors", SizeBytes: 7, SHA256: strings.Repeat("c", 64)},
				{Path: "extra.safetensors", SizeBytes: 7, SHA256: strings.Repeat("d", 64)},
			},
		},
	}

	// 1. Full pull --seed path (maybeRegisterPulledArchiveInHomeWithNetwork)
	homeFull := t.TempDir()
	maybeRegisterPulledArchiveInHomeWithNetwork(context.Background(), homeFull, "https://openface.co", entry, dlDir, true, false, netCfg, io.Discard)
	rawFull, err := os.ReadFile(seedConfigPath(homeFull))
	if err != nil {
		t.Fatalf("read full pull seed config: %v", err)
	}
	for _, secret := range []string{"secret", "catsecret", "wssecret", "p2psecret", "trsecret", "127.0.0.1:7890", "127.0.0.1:9050", "127.0.0.1:9051", "direct_peer_conns"} {
		if strings.Contains(string(rawFull), secret) {
			t.Fatalf("SECURITY: ambient env proxy %q leaked into full pull --seed config.json:\n%s", secret, string(rawFull))
		}
	}

	// 2. Filtered pull --seed path (handleFilteredPullSeedWithNetwork)
	homeFiltered := t.TempDir()
	handleFilteredPullSeedWithNetwork(context.Background(), homeFiltered, "https://openface.co", entry, dlDir, []string{"model.safetensors"}, true, false, netCfg, io.Discard)
	rawFiltered, err := os.ReadFile(seedConfigPath(homeFiltered))
	if err != nil {
		t.Fatalf("read filtered pull seed config: %v", err)
	}
	for _, secret := range []string{"secret", "catsecret", "wssecret", "p2psecret", "trsecret", "127.0.0.1:7890", "127.0.0.1:9050", "127.0.0.1:9051", "direct_peer_conns"} {
		if strings.Contains(string(rawFiltered), secret) {
			t.Fatalf("SECURITY: ambient env proxy %q leaked into filtered pull --seed config.json:\n%s", secret, string(rawFiltered))
		}
	}

	// 3. Run --seed path (maybeRegisterRunForSeedingWithNetwork)
	homeRun := t.TempDir()
	maybeRegisterRunForSeedingWithNetwork(context.Background(), homeRun, "https://openface.co", entry, dlDir, []string{"model.safetensors"}, true, false, true, netCfg, io.Discard, io.Discard)
	rawRun, err := os.ReadFile(seedConfigPath(homeRun))
	if err != nil {
		t.Fatalf("read run --seed config: %v", err)
	}
	for _, secret := range []string{"secret", "catsecret", "wssecret", "p2psecret", "trsecret", "127.0.0.1:7890", "127.0.0.1:9050", "127.0.0.1:9051", "direct_peer_conns"} {
		if strings.Contains(string(rawRun), secret) {
			t.Fatalf("SECURITY: ambient env proxy %q leaked into run --seed config.json:\n%s", secret, string(rawRun))
		}
	}

	// 4. Explicitly passed --proxy CLI flag IS persisted, while unvisited ambient OPENFACE_P2P_PROXY is NOT.
	fsExplicit := flag.NewFlagSet("pull", flag.ContinueOnError)
	nfExplicit := bindNetworkFlags(fsExplicit)
	if err := fsExplicit.Parse([]string{"--proxy", "http://explicit:flagpw@127.0.0.1:8888"}); err != nil {
		t.Fatalf("parse explicit flags: %v", err)
	}
	netCfgExplicit, err := nfExplicit.resolveNetworkConfig()
	if err != nil {
		t.Fatalf("resolveNetworkConfig explicit: %v", err)
	}
	homeExplicit := t.TempDir()
	maybeRegisterPulledArchiveInHomeWithNetwork(context.Background(), homeExplicit, "https://openface.co", entry, dlDir, true, false, netCfgExplicit, io.Discard)
	cfgExplicit := loadSeedConfig(homeExplicit)
	if cfgExplicit.ProxyURL != "http://explicit:flagpw@127.0.0.1:8888" {
		t.Fatalf("expected explicit --proxy to persist, got %q", cfgExplicit.ProxyURL)
	}
	if cfgExplicit.P2PProxyURL != "" || cfgExplicit.CatalogProxyURL != "" || cfgExplicit.WebSeedProxyURL != "" || cfgExplicit.TrackerProxyURL != "" || cfgExplicit.DirectPeerConns {
		t.Fatalf("SECURITY: ambient per-component env proxies must not persist when only --proxy was passed: %+v", cfgExplicit)
	}
}

func TestDoctorSOCKS5P2PProxySkipsDirectUDPAndNATProbes(t *testing.T) {
	mockOKClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		}),
	}

	for _, proxyURL := range []string{
		"socks5h://toruser:torsecret@127.0.0.1:9050",
		"socks5://socksuser:sockssecret@127.0.0.1:1080",
	} {
		t.Run(proxyURL, func(t *testing.T) {
			var dhtCalled, natCalled, udpTrackerCalled, httpsTrackerCalled atomic.Int32

			// 1. UDP-only trackers + SOCKS5 P2P proxy -> dht, nat_reachability, trackers ALL skipped (zero UDP leaks).
			repUDPOnly := runDoctorChecks(context.Background(), doctorOptions{
				APIURL:           "https://openface.co",
				SeedHome:         t.TempDir(),
				HFCacheDir:       t.TempDir(),
				HTTPClient:       mockOKClient,
				LinkProbeBaseDir: t.TempDir(),
				Network: resolvedNetworkConfig{
					Proxies: fastfetch.ProxyConfig{
						P2P: proxyURL,
					},
				},
				Trackers: []string{
					"udp://tracker.opentrackr.org:1337/announce",
					"udp://open.stealth.si:80/announce",
				},
				ProxyDialFn: func(context.Context, string) error { return nil },
				DHTProbeFn: func(context.Context, time.Duration) (int, int, string, error) {
					dhtCalled.Add(1)
					return 1, 3, "should not run", nil
				},
				NATProbeFn: func(context.Context, int, bool) p2p.NATStatus {
					natCalled.Add(1)
					return p2p.NATStatus{ExternalReachable: p2p.NATReachableOpen}
				},
				TrackerProbeFn: func(_ context.Context, rawURL string, _ time.Duration, p string) p2p.TrackerProbeResult {
					if p != proxyURL {
						t.Errorf("expected proxy %q forwarded to tracker probe, got %q", proxyURL, p)
					}
					if strings.HasPrefix(strings.ToLower(rawURL), "udp://") {
						udpTrackerCalled.Add(1)
						// Simulate a Tor-style SOCKS5 proxy that rejects UDP ASSOCIATE (REP=0x07).
						return p2p.TrackerProbeResult{URL: rawURL, Scheme: "udp", Reachable: false, Status: "unsupported_by_proxy"}
					}
					httpsTrackerCalled.Add(1)
					return p2p.TrackerProbeResult{URL: rawURL, Scheme: "https", Reachable: true}
				},
			})

			if dhtCalled.Load() != 0 || natCalled.Load() != 0 {
				t.Fatalf("SECURITY: direct DHT/NAT probes ran under %s (dht=%d nat=%d)",
					proxyURL, dhtCalled.Load(), natCalled.Load())
			}
			if udpTrackerCalled.Load() != 2 {
				t.Fatalf("expected both UDP tracker probes to run via SOCKS5 UDP ASSOCIATE hook, got %d calls", udpTrackerCalled.Load())
			}
			for _, name := range []string{"dht", "nat_reachability", "trackers"} {
				chk := findDoctorCheck(t, repUDPOnly, name)
				if chk.Status != "skip" {
					t.Fatalf("expected %q status=skip under SOCKS5 P2P proxy without UDP ASSOCIATE, got %+v", name, chk)
				}
			}
			rendered := renderDoctorReport(repUDPOnly)
			for _, secret := range []string{"toruser", "torsecret", "socksuser", "sockssecret"} {
				if strings.Contains(rendered, secret) {
					t.Fatalf("SECURITY: proxy credential %q leaked in doctor report:\n%s", secret, rendered)
				}
			}

			// 2. Mixed UDP + HTTPS trackers -> both routed via SOCKS5 proxy; when proxy rejects UDP
			//    ASSOCIATE (e.g. Tor) and HTTPS tracker succeeds, check reports ok + unsupported count.
			udpTrackerCalled.Store(0)
			httpsTrackerCalled.Store(0)
			trMixed := doctorCheckTrackers(context.Background(), doctorOptions{
				Network: resolvedNetworkConfig{
					Proxies: fastfetch.ProxyConfig{P2P: proxyURL},
				},
				Trackers: []string{
					"udp://tracker.opentrackr.org:1337/announce",
					"https://tracker.aburaya.live:443/announce",
				},
				TrackerProbeFn: func(_ context.Context, rawURL string, _ time.Duration, p string) p2p.TrackerProbeResult {
					if p != proxyURL {
						t.Errorf("expected proxy %q forwarded to tracker probe, got %q", proxyURL, p)
					}
					if strings.HasPrefix(strings.ToLower(rawURL), "udp://") {
						udpTrackerCalled.Add(1)
						return p2p.TrackerProbeResult{URL: rawURL, Scheme: "udp", Reachable: false, Status: "unsupported_by_proxy"}
					}
					httpsTrackerCalled.Add(1)
					return p2p.TrackerProbeResult{URL: rawURL, Scheme: "https", Reachable: true, Latency: 15 * time.Millisecond}
				},
			})
			if udpTrackerCalled.Load() != 1 || httpsTrackerCalled.Load() != 1 {
				t.Fatalf("expected both UDP (via SOCKS5) and HTTPS trackers probed, got udp=%d https=%d", udpTrackerCalled.Load(), httpsTrackerCalled.Load())
			}
			if trMixed.Status != "ok" || !strings.Contains(trMixed.Summary, "1 unsupported by proxy") {
				t.Fatalf("expected status=ok with 1 unsupported by proxy, got check=%+v", trMixed)
			}
		})
	}

	// Also verify doctorCheckGateway redacts embedded URL credentials and query params ([MEDIUM-1]).
	leakClient := &http.Client{
		Transport: roundTripErrFunc(func(r *http.Request) (*http.Response, error) {
			return nil, &url.Error{
				Op:  "Get",
				URL: "https://gwuser:gwtopsecret@openface.co/healthz?token=secretquery",
				Err: errors.New("connection refused"),
			}
		}),
	}
	gwChk := doctorCheckGateway(context.Background(), doctorOptions{
		APIURL:     "https://openface.co",
		HTTPClient: leakClient,
		Timeout:    2 * time.Second,
	})
	if gwChk.Status != "fail" {
		t.Fatalf("expected gateway check fail, got %+v", gwChk)
	}
	if strings.Contains(gwChk.Detail, "gwuser") || strings.Contains(gwChk.Detail, "gwtopsecret") || strings.Contains(gwChk.Detail, "secretquery") {
		t.Fatalf("SECURITY: gateway error leaked URL credentials/query: %+v", gwChk)
	}
}

type roundTripErrFunc func(*http.Request) (*http.Response, error)

func (f roundTripErrFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDoctorWitnessPinningIncludesUserTrustStoreAndFailsOnCorrupt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENFACE_HOME", home)

	pub, _, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	if _, err := manifest.AddUserWitness("", pubHex, "lab-witness"); err != nil {
		t.Fatalf("AddUserWitness: %v", err)
	}

	chkOfficial := doctorCheckWitnessPinning(doctorOptions{APIURL: "https://openface.co"})
	if chkOfficial.Status != "ok" || !strings.Contains(chkOfficial.Summary, "1 user-added") {
		t.Fatalf("expected official witness_pinning check to include user-added witness, got %+v", chkOfficial)
	}

	chkCustom := doctorCheckWitnessPinning(doctorOptions{APIURL: "https://mirror.example.org"})
	if chkCustom.Status != "ok" || !strings.Contains(chkCustom.Summary, "1 user-added") {
		t.Fatalf("expected custom gateway with user-added witness to be ok, got %+v", chkCustom)
	}

	// Corrupt trust store must fail closed with Status == "fail".
	if err := os.WriteFile(filepath.Join(home, "witnesses.json"), []byte("{not-valid-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	chkCorrupt := doctorCheckWitnessPinning(doctorOptions{APIURL: "https://openface.co"})
	if chkCorrupt.Status != "fail" {
		t.Fatalf("expected corrupt witnesses.json to return status=fail, got %+v", chkCorrupt)
	}
}

func TestDoctorTrackerOnlyProxyAllowsDirectDHTAndNATProbes(t *testing.T) {
	mockOKClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		}),
	}
	cases := []struct {
		name string
		net  resolvedNetworkConfig
		want string
	}{
		{
			name: "standalone_tracker_proxy",
			net: resolvedNetworkConfig{
				Proxies: fastfetch.ProxyConfig{
					Tracker: "socks5h://truser:trsecret@127.0.0.1:1081",
				},
			},
			want: "socks5h://truser:trsecret@127.0.0.1:1081",
		},
		{
			name: "p2p_proxy_with_direct_peers",
			net: resolvedNetworkConfig{
				Proxies: fastfetch.ProxyConfig{
					P2P:     "socks5h://p2puser:p2psecret@127.0.0.1:1080",
					Tracker: "socks5h://p2puser:p2psecret@127.0.0.1:1080",
				},
				DirectPeerConns: true,
			},
			want: "socks5h://p2puser:p2psecret@127.0.0.1:1080",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dhtCalled, natCalled, trackerCalled, proxyDialCalled atomic.Int32
			rep := runDoctorChecks(context.Background(), doctorOptions{
				APIURL:           "https://openface.co",
				SeedHome:         t.TempDir(),
				HFCacheDir:       t.TempDir(),
				HTTPClient:       mockOKClient,
				LinkProbeBaseDir: t.TempDir(),
				Network:          tc.net,
				Trackers:         []string{"udp://tracker.opentrackr.org:1337/announce"},
				ProxyDialFn: func(_ context.Context, _ string) error {
					proxyDialCalled.Add(1)
					return nil
				},
				DHTProbeFn: func(context.Context, time.Duration) (int, int, string, error) {
					dhtCalled.Add(1)
					return 3, 3, "ok", nil
				},
				NATProbeFn: func(context.Context, int, bool) p2p.NATStatus {
					natCalled.Add(1)
					return p2p.NATStatus{ExternalReachable: p2p.NATReachableOpen}
				},
				TrackerProbeFn: func(_ context.Context, rawURL string, _ time.Duration, proxyURL string) p2p.TrackerProbeResult {
					trackerCalled.Add(1)
					if proxyURL != tc.want {
						t.Errorf("expected tracker probe proxy %q, got %q", tc.want, proxyURL)
					}
					return p2p.TrackerProbeResult{URL: rawURL, Scheme: "udp", Reachable: true, Status: "bep15-connected"}
				},
			})

			if proxyDialCalled.Load() != 1 {
				t.Fatalf("expected proxy endpoint TCP dial check to run once, got %d", proxyDialCalled.Load())
			}
			if dhtCalled.Load() != 1 || natCalled.Load() != 1 {
				t.Fatalf("tracker-only proxy mode must STILL run direct DHT and NAT probes (dht=%d nat=%d)",
					dhtCalled.Load(), natCalled.Load())
			}
			if trackerCalled.Load() != 1 {
				t.Fatalf("expected tracker probe to run via tracker proxy, got %d", trackerCalled.Load())
			}
			for _, name := range []string{"proxy", "dht", "nat_reachability", "trackers"} {
				chk := findDoctorCheck(t, rep, name)
				if chk.Status != "ok" {
					t.Fatalf("expected %q status=ok, got %+v", name, chk)
				}
			}
			rendered := renderDoctorReport(rep)
			for _, secret := range []string{"truser", "trsecret", "p2puser", "p2psecret"} {
				if strings.Contains(rendered, secret) {
					t.Fatalf("SECURITY: credential %q leaked in doctor report:\n%s", secret, rendered)
				}
			}
		})
	}
}
