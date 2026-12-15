package syndicate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

// Finding 5 (syndicate layer): canonicalMagnetURI strips SSRF/private/metadata/.onion tracker
// and WebSeed parameters from Manifest.MagnetURI and Manifest.Trackers while preserving valid ones.
func TestR6_CanonicalMagnetURISSRFSanitization(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	e := makeSignedCatalogEntry(t, "model", "Qwen/MagnetTest", "", "rev1", 0, catalog.UpstreamAlive, priv)
	e.Manifest.Trackers = []string{
		"http://127.0.0.1:6379/",
		"udp://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion:6969/announce",
		"udp://tracker.openface.co:6969/announce",
	}
	e.Manifest.WebSeeds = []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://.onion/ws/",
		"https://openface.co/ws/model/Qwen/MagnetTest/rev1/",
	}
	e.Manifest.MagnetURI = "magnet:?xt=urn:btmh:1220" + strings.Repeat("f", 64) +
		"&ws=http://169.254.169.254/latest/meta-data/" +
		"&as=https://127.0.0.1/secret/" +
		"&tr=http://127.0.0.1:6379/" +
		"&tr=https://tracker.openface.co/announce"

	mag := canonicalMagnetURI(e)
	if !strings.HasPrefix(mag, "magnet:?") {
		t.Fatalf("expected valid magnet URI, got %q", mag)
	}
	if !strings.Contains(mag, "urn:btmh:1220"+strings.ToLower(e.Manifest.InfoHashV2)) {
		t.Fatalf("expected verified infohash_v2 in canonicalMagnetURI: %s", mag)
	}
	for _, forbidden := range []string{"169.254.169.254", "127.0.0.1", "6379", ".onion", strings.Repeat("f", 64)} {
		if strings.Contains(mag, forbidden) {
			t.Fatalf("SECURITY: unsafe token %q leaked into canonicalMagnetURI: %s", forbidden, mag)
		}
	}
	if !strings.Contains(mag, "tracker.openface.co") || !strings.Contains(mag, "openface.co%2Fws%2Fmodel") {
		t.Fatalf("expected safe tracker and webseed preserved in canonicalMagnetURI: %s", mag)
	}
}

// Finding 6: ExportGitMirror stale manifest pruning & VerifyGitMirrorSHA256Sums intra-root
// parent symlink rejection and duplicate SHA256SUMS.txt line rejection.
func TestR6_GitMirrorPruneAndVerifyHardening(t *testing.T) {
	_, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	e1 := makeSignedCatalogEntry(t, "model", "OrgA/KeepModel", "", "rev1", 0, catalog.UpstreamAlive, priv)
	e2 := makeSignedCatalogEntry(t, "model", "OrgB/RemovedModel", "", "rev1", 0, catalog.UpstreamAlive, priv)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	dir := filepath.Join(t.TempDir(), "mirror")

	// 1. Export both entries, then re-export only e1 -> stale OrgB/RemovedModel.json and empty OrgB/ pruned!
	if _, err := ExportGitMirror(dir, []catalog.Entry{e1, e2}, "https://openface.co", now); err != nil {
		t.Fatalf("ExportGitMirror(1): %v", err)
	}
	staleFile := filepath.Join(dir, "manifests", "model", "OrgB", "RemovedModel.json")
	staleDir := filepath.Join(dir, "manifests", "model", "OrgB")
	if _, err := os.Stat(staleFile); err != nil {
		t.Fatalf("expected initial export to write %s: %v", staleFile, err)
	}

	// Place an unrelated symlink pointing outside mirror root to verify pruning never follows symlinks.
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "precious.json")
	if err := os.WriteFile(outsideFile, []byte(`{"keep":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkOutside := filepath.Join(dir, "manifests", "model", "external-link")
	symlinkCreated := os.Symlink(outsideDir, symlinkOutside) == nil

	if _, err := ExportGitMirror(dir, []catalog.Entry{e1}, "https://openface.co", now.Add(time.Minute)); err != nil {
		t.Fatalf("ExportGitMirror(2): %v", err)
	}
	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Fatalf("expected stale manifest %s to be pruned, stat err=%v", staleFile, err)
	}
	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Fatalf("expected emptied subdir %s to be pruned, stat err=%v", staleDir, err)
	}
	if symlinkCreated {
		if _, err := os.Stat(outsideFile); err != nil {
			t.Fatalf("SECURITY: pruning followed symlink and deleted outside file: %v", err)
		}
		_ = os.Remove(symlinkOutside)
	}
	if n, err := VerifyGitMirrorSHA256Sums(dir); err != nil || n != 3 {
		t.Fatalf("VerifyGitMirrorSHA256Sums after prune: n=%d err=%v", n, err)
	}

	// 2. Intra-root parent directory symlink (pointing INSIDE mirror root!) MUST be rejected!
	intraDir := filepath.Join(t.TempDir(), "mirror-intraroot")
	if _, err := ExportGitMirror(intraDir, []catalog.Entry{e1}, "https://openface.co", now); err != nil {
		t.Fatalf("ExportGitMirror(intra): %v", err)
	}
	aliasParent := filepath.Join(intraDir, "manifests", "model", "AliasOrg")
	if err := os.Symlink("OrgA", aliasParent); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	sumsBytes, err := os.ReadFile(filepath.Join(intraDir, "SHA256SUMS.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// Find OrgA/KeepModel.json hash and add a line referencing manifests/model/AliasOrg/KeepModel.json.
	var keepHash string
	for _, line := range strings.Split(string(sumsBytes), "\n") {
		if strings.HasSuffix(line, "  manifests/model/OrgA/KeepModel.json") {
			keepHash = strings.SplitN(line, "  ", 2)[0]
			break
		}
	}
	if keepHash == "" {
		t.Fatal("could not find OrgA/KeepModel.json hash in SHA256SUMS.txt")
	}
	tamperedIntra := string(sumsBytes) + keepHash + "  manifests/model/AliasOrg/KeepModel.json\n"
	if err := os.WriteFile(filepath.Join(intraDir, "SHA256SUMS.txt"), []byte(tamperedIntra), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyGitMirrorSHA256Sums(intraDir); !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("SECURITY: VerifyGitMirrorSHA256Sums accepted intra-root symlinked parent dir, got err=%v", err)
	}

	// 3. Duplicate line in SHA256SUMS.txt MUST be rejected!
	dupDir := filepath.Join(t.TempDir(), "mirror-dup")
	if _, err := ExportGitMirror(dupDir, []catalog.Entry{e1}, "https://openface.co", now); err != nil {
		t.Fatalf("ExportGitMirror(dup): %v", err)
	}
	origSums, err := os.ReadFile(filepath.Join(dupDir, "SHA256SUMS.txt"))
	if err != nil {
		t.Fatal(err)
	}
	firstLine := strings.SplitN(strings.TrimSpace(string(origSums)), "\n", 2)[0]
	if err := os.WriteFile(filepath.Join(dupDir, "SHA256SUMS.txt"), []byte(string(origSums)+firstLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyGitMirrorSHA256Sums(dupDir); err == nil {
		t.Fatal("SECURITY: VerifyGitMirrorSHA256Sums must reject duplicate paths in SHA256SUMS.txt")
	}
}

// Finding 9 (syndicate layer): bare http://.onion / https://.onion rejected in WebSeed filter,
// and .onion trackers rejected in isSafePublicTrackerURL.
func TestR6_OnionURLFilterEdgeCases(t *testing.T) {
	badWebSeeds := []string{
		"http://.onion",
		"http://.onion/",
		"http://.onion/ws/",
		"https://.onion/",
		"http://onion/",
		"http://..onion/",
		"http://-bad.onion/ws/",
		"http://bad_host.onion/ws/",
		"http://example.com/ws/",
		"https://169.254.169.254/latest/meta-data/",
	}
	for _, u := range badWebSeeds {
		if isSafePublicWebSeedURL(u) {
			t.Errorf("SECURITY: isSafePublicWebSeedURL(%q) must return false", u)
		}
	}
	goodWebSeeds := []string{
		"http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/ws/",
		"https://openface.co/ws/model/gpt2/rev1/",
	}
	for _, u := range goodWebSeeds {
		if !isSafePublicWebSeedURL(u) {
			t.Errorf("isSafePublicWebSeedURL(%q) expected true", u)
		}
	}

	badTrackers := []string{
		"udp://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion:6969/announce",
		"https://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/announce",
		"udp://.onion:6969/announce",
		"https://.onion/announce",
		"http://127.0.0.1:6379/",
		"https://127.0.0.1/announce",
	}
	for _, tr := range badTrackers {
		if isSafePublicTrackerURL(tr) {
			t.Errorf("SECURITY: isSafePublicTrackerURL(%q) must return false", tr)
		}
	}
	for _, tr := range []string{
		"udp://tracker.openface.co:6969/announce",
		"https://tracker.openface.co/announce",
	} {
		if !isSafePublicTrackerURL(tr) {
			t.Errorf("isSafePublicTrackerURL(%q) expected true", tr)
		}
	}
}
