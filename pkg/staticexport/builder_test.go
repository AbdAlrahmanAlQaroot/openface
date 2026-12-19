package staticexport

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

func makeSyntheticWebDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"index.html":       "<!DOCTYPE html>\n<html>\n<head>\n  <meta charset=\"UTF-8\" />\n  <title>OpenFace</title>\n</head>\n<body>ok</body>\n</html>\n",
		"app.js":           "console.log('openface');\n",
		"styles.css":       "body{margin:0;}\n",
		"guides.js":        "window.OpenFaceGuides={};\n",
		"i18n.js":          "function t(k){return k;}\n",
		"theme-init.js":    "// theme\n",
		"logo.png":         "PNGDATA",
		"og-card.png":      "OGDATA",
		"privacy.html":     "<h1>Privacy</h1>",
		"terms.html":       "<h1>Terms</h1>",
		"takedown.html":    "<h1>Takedown</h1>",
		"robots.txt":       "User-agent: *\nAllow: /\n",
		"site-config.json": `{"github_repo":"openface-ai/openface"}`,
		"install.sh":       "#!/bin/sh\necho ok\n",
		"install.ps1":      "Write-Host 'ok'\n",
		"i18n/en.json":     `{"nav.home":"Home"}`,
		"i18n/fr.json":     `{"nav.home":"Accueil"}`,
		"assets/demo.png":  "ASSETIMG",
	}
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return dir
}

func makeSampleEntries(t *testing.T) []catalog.Entry {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519 keygen: %v", err)
	}
	pubHex := hex.EncodeToString(pub)
	sig := ed25519.Sign(priv, []byte("test-manifest"))
	sigHex := hex.EncodeToString(sig)

	created := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	updated := time.Date(2026, 6, 15, 8, 30, 0, 0, time.UTC)

	return []catalog.Entry{
		{
			HasTorrentBlob:  true,
			SeederCount:     12,
			Health:          catalog.HealthImmortal,
			VerifiedWitness: 2,
			VerifiedOrg:     true,
			UpstreamStatus:  catalog.UpstreamAlive,
			UpdatedAt:       updated,
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         "Qwen/Qwen3-8B-GGUF",
				RepoType:       "model",
				Revision:       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				License:        "Apache-2.0",
				Tier:           0,
				Tags:           []string{"gguf", "llm", "qwen"},
				Summary:        "Qwen3 8B GGUF weights",
				TotalSizeBytes: 12_500_000_000,
				InfoHashV1:     strings.Repeat("1", 40),
				InfoHashV2:     strings.Repeat("a", 64),
				MagnetURI:      "magnet:?xt=urn:btmh:1220" + strings.Repeat("a", 64),
				Files: []manifest.FileEntry{
					{Path: "qwen3-8b-Q4_K_M.gguf", SizeBytes: 4_800_000_000, SHA256: strings.Repeat("b", 64)},
					{Path: "qwen3-8b-Q8_0.gguf", SizeBytes: 7_700_000_000, SHA256: strings.Repeat("c", 64)},
				},
				Security: manifest.SecurityAudit{Status: "safe"},
				Attestations: []manifest.Attestation{
					{WitnessID: "witness-1", PublicKeyHex: pubHex, SignatureHex: sigHex, SignedAt: created},
				},
				CreatedAt: created,
			},
		},
		{
			HasTorrentBlob:  true,
			SeederCount:     2,
			Health:          catalog.HealthEndangered,
			VerifiedWitness: 1,
			UpstreamStatus:  catalog.UpstreamDeleted,
			UpdatedAt:       updated,
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         "HuggingFaceFW/fineweb-2",
				RepoType:       "dataset",
				Subset:         "eng_Latn",
				Revision:       "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				License:        "ODC-BY",
				Tier:           0,
				Tags:           []string{"parquet", "web"},
				Summary:        "FineWeb-2 English subset",
				TotalSizeBytes: 50_000_000_000,
				InfoHashV1:     strings.Repeat("2", 40),
				InfoHashV2:     strings.Repeat("d", 64),
				MagnetURI:      "magnet:?xt=urn:btmh:1220" + strings.Repeat("d", 64),
				Files: []manifest.FileEntry{
					{Path: "data/0000.parquet", SizeBytes: 50_000_000_000, SHA256: strings.Repeat("e", 64)},
				},
				Security:  manifest.SecurityAudit{Status: "safe"},
				CreatedAt: created,
			},
		},
		{
			HasTorrentBlob:  true,
			SeederCount:     5,
			Health:          catalog.HealthVulnerable,
			VerifiedWitness: 1,
			UpdatedAt:       updated,
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         "HuggingFaceFW/fineweb-2",
				RepoType:       "dataset",
				Subset:         "fra_Latn",
				Revision:       "cccccccccccccccccccccccccccccccccccccccc",
				License:        "ODC-BY",
				Tier:           1,
				Tags:           []string{"parquet", "web"},
				Summary:        "FineWeb-2 French subset",
				TotalSizeBytes: 20_000_000_000,
				InfoHashV1:     strings.Repeat("3", 40),
				InfoHashV2:     strings.Repeat("f", 64),
				MagnetURI:      "magnet:?xt=urn:btmh:1220" + strings.Repeat("f", 64),
				Files: []manifest.FileEntry{
					{Path: "data/0000.parquet", SizeBytes: 20_000_000_000, SHA256: strings.Repeat("9", 64)},
				},
				Security:  manifest.SecurityAudit{Status: "safe"},
				CreatedAt: created,
			},
		},
		{
			// Unverified target entry: MUST be filtered out.
			HasTorrentBlob: false,
			SeederCount:    0,
			Health:         catalog.HealthEndangered,
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         "unverified/pending-model",
				RepoType:       "model",
				Tier:           2,
				TotalSizeBytes: 1_000_000,
			},
		},
	}
}

func TestBuildFullAndSlimParityAndGzip(t *testing.T) {
	webDir := makeSyntheticWebDir(t)
	origIndex, err := os.ReadFile(filepath.Join(webDir, "index.html"))
	if err != nil {
		t.Fatalf("read original index.html: %v", err)
	}

	outDir := filepath.Join(t.TempDir(), "site")
	genAt := time.Date(2026, 7, 1, 10, 20, 30, 0, time.UTC)
	entries := makeSampleEntries(t)

	res, err := Build(Options{
		WebDir:      webDir,
		OutDir:      outDir,
		Entries:     entries,
		GeneratedAt: genAt,
		BaseURL:     "https://mirror.example.org/openface",
	})
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}
	if res.EntryCount != 3 {
		t.Fatalf("expected 3 verified entries (excluding unverified), got %d", res.EntryCount)
	}
	if res.CatalogSlimBytes <= 0 || res.CatalogGzipBytes <= 0 {
		t.Fatalf("expected positive slim/gzip sizes, got slim=%d gz=%d", res.CatalogSlimBytes, res.CatalogGzipBytes)
	}
	if res.FilesWritten < 20 || res.TotalBytes <= 0 {
		t.Fatalf("unexpected result counters: %+v", res)
	}

	// Source index.html MUST NOT be mutated.
	afterSrcIndex, err := os.ReadFile(filepath.Join(webDir, "index.html"))
	if err != nil {
		t.Fatalf("re-read src index.html: %v", err)
	}
	if !bytes.Equal(origIndex, afterSrcIndex) {
		t.Fatal("source web/index.html was mutated")
	}

	// Copied OutDir/index.html MUST contain the static meta tag inside <head>.
	outIndex, err := os.ReadFile(filepath.Join(outDir, "index.html"))
	if err != nil {
		t.Fatalf("read out index.html: %v", err)
	}
	outIndexStr := string(outIndex)
	headIdx := strings.Index(outIndexStr, "<head>")
	metaIdx := strings.Index(outIndexStr, `<meta name="openface-static" content="1">`)
	headEnd := strings.Index(outIndexStr, "</head>")
	if headIdx < 0 || metaIdx < 0 || headEnd < 0 || !(headIdx < metaIdx && metaIdx < headEnd) {
		t.Fatalf("static meta tag not properly injected inside <head>: %s", outIndexStr)
	}

	// Verify static-config.json
	var cfg StaticConfig
	rawCfg, err := os.ReadFile(filepath.Join(outDir, "data", "static-config.json"))
	if err != nil {
		t.Fatalf("read static-config.json: %v", err)
	}
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		t.Fatalf("unmarshal static-config.json: %v", err)
	}
	if !cfg.StaticMode || cfg.TotalEntries != 3 || cfg.Version != "1" || cfg.GeneratedAt != "2026-07-01T10:20:30Z" {
		t.Fatalf("unexpected static-config.json: %+v", cfg)
	}

	// Verify stats.json
	var st Stats
	rawStats, err := os.ReadFile(filepath.Join(outDir, "data", "stats.json"))
	if err != nil {
		t.Fatalf("read stats.json: %v", err)
	}
	if err := json.Unmarshal(rawStats, &st); err != nil {
		t.Fatalf("unmarshal stats.json: %v", err)
	}
	if st.TotalRepos != 3 || st.VerifiedRepos != 3 || st.TotalModels != 1 || st.TotalDatasets != 2 {
		t.Fatalf("unexpected repo counts in stats.json: %+v", st)
	}
	if st.RescuedRepos != 1 || st.RescuedCount != 1 || st.Tier0Repos != 2 || st.TotalFiles != 4 || st.UniqueOrgs != 2 || st.ActiveSeeders != 19 {
		t.Fatalf("unexpected stats metrics: %+v", st)
	}
	if st.VerifiedWitnessCount != 1 {
		t.Fatalf("expected 1 unique witness key, got %d", st.VerifiedWitnessCount)
	}

	// Verify catalog-slim.json & deterministic gzip decompression parity.
	rawSlim, err := os.ReadFile(filepath.Join(outDir, "data", "catalog-slim.json"))
	if err != nil {
		t.Fatalf("read catalog-slim.json: %v", err)
	}
	rawGZ, err := os.ReadFile(filepath.Join(outDir, "data", "catalog-slim.json.gz"))
	if err != nil {
		t.Fatalf("read catalog-slim.json.gz: %v", err)
	}
	if int64(len(rawSlim)) != res.CatalogSlimBytes || int64(len(rawGZ)) != res.CatalogGzipBytes {
		t.Fatalf("size mismatch between result and files on disk")
	}
	gzr, err := gzip.NewReader(bytes.NewReader(rawGZ))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gzr.Close()
	if gzr.Header.OS != 255 {
		t.Fatalf("expected deterministic gzip OS=255, got %d", gzr.Header.OS)
	}
	if !gzr.Header.ModTime.IsZero() && gzr.Header.ModTime.Unix() != 0 {
		t.Fatalf("expected zero gzip ModTime, got %v", gzr.Header.ModTime)
	}
	unzipped, err := io.ReadAll(gzr)
	if err != nil {
		t.Fatalf("decompress gzip: %v", err)
	}
	if !bytes.Equal(rawSlim, unzipped) {
		t.Fatal("decompressed catalog-slim.json.gz does not match catalog-slim.json")
	}

	// Verify slim entries omit manifest.files and match full per-repo JSON files.
	var rawSlimObjs []map[string]any
	if err := json.Unmarshal(rawSlim, &rawSlimObjs); err != nil {
		t.Fatalf("unmarshal slim objects: %v", err)
	}
	for _, obj := range rawSlimObjs {
		mObj, ok := obj["manifest"].(map[string]any)
		if !ok {
			t.Fatalf("slim entry missing manifest object: %+v", obj)
		}
		if _, hasFiles := mObj["files"]; hasFiles {
			t.Fatalf("slim entry unexpectedly included manifest.files: %+v", mObj)
		}
	}

	var slimEntries []SlimEntry
	if err := json.Unmarshal(rawSlim, &slimEntries); err != nil {
		t.Fatalf("unmarshal slim entries: %v", err)
	}
	if len(slimEntries) != 3 {
		t.Fatalf("expected 3 slim entries, got %d", len(slimEntries))
	}

	for _, se := range slimEntries {
		if se.Status != "verified" || !se.HasTorrentBlob {
			t.Fatalf("expected verified slim entry, got %+v", se)
		}
		if !strings.HasPrefix(se.DetailPath, "data/repos/") || strings.Contains(se.DetailPath, "..") {
			t.Fatalf("invalid detail_path: %q", se.DetailPath)
		}
		fullRaw, err := os.ReadFile(filepath.Join(outDir, filepath.FromSlash(se.DetailPath)))
		if err != nil {
			t.Fatalf("read full repo detail %s: %v", se.DetailPath, err)
		}
		var full catalog.Entry
		if err := json.Unmarshal(fullRaw, &full); err != nil {
			t.Fatalf("unmarshal full repo detail %s: %v", se.DetailPath, err)
		}
		if full.Manifest.RepoID != se.Manifest.RepoID || full.Manifest.RepoType != se.Manifest.RepoType || full.Manifest.Subset != se.Manifest.Subset {
			t.Fatalf("slim/full identity mismatch: slim=%+v full=%+v", se.Manifest, full.Manifest)
		}
		if full.Manifest.TotalSizeBytes != se.Manifest.TotalBytes || full.Manifest.TotalSizeBytes != se.Manifest.TotalSizeBytes {
			t.Fatalf("slim/full size mismatch for %s", se.RepoKey)
		}
		if len(full.Manifest.Files) != se.FileCount || len(full.Manifest.Files) == 0 {
			t.Fatalf("expected full detail %s to retain manifest.files (len=%d, slim file_count=%d)", se.RepoKey, len(full.Manifest.Files), se.FileCount)
		}
		if se.Manifest.RepoID == "Qwen/Qwen3-8B-GGUF" {
			if se.MinQuantBytes != 4_800_000_000 || se.MinGGUFBytes != 4_800_000_000 {
				t.Fatalf("expected min_quant_bytes=4800000000, got %d/%d", se.MinQuantBytes, se.MinGGUFBytes)
			}
			if len(full.Manifest.Attestations) != 1 {
				t.Fatalf("expected full detail to preserve attestations, got %d", len(full.Manifest.Attestations))
			}
		}
		if se.Manifest.RepoID == "HuggingFaceFW/fineweb-2" {
			if len(full.Subsets) != 2 {
				t.Fatalf("expected sibling subsets populated on full detail, got %d", len(full.Subsets))
			}
		}
	}

	// Verify data/manifest.json SHA-256 inventory matches every generated data file.
	rawManifest, err := os.ReadFile(filepath.Join(outDir, "data", "manifest.json"))
	if err != nil {
		t.Fatalf("read data/manifest.json: %v", err)
	}
	var dm DataManifest
	if err := json.Unmarshal(rawManifest, &dm); err != nil {
		t.Fatalf("unmarshal data/manifest.json: %v", err)
	}
	if dm.EntryCount != 3 || len(dm.Files) != 7 { // 3 repos + slim + slim.gz + stats + static-config
		t.Fatalf("unexpected data/manifest.json: entry_count=%d files=%d", dm.EntryCount, len(dm.Files))
	}
	for _, mf := range dm.Files {
		diskBytes, err := os.ReadFile(filepath.Join(outDir, filepath.FromSlash(mf.Path)))
		if err != nil {
			t.Fatalf("manifest listed missing file %s: %v", mf.Path, err)
		}
		sum := sha256.Sum256(diskBytes)
		if hex.EncodeToString(sum[:]) != mf.SHA256 || int64(len(diskBytes)) != mf.Size {
			t.Fatalf("manifest integrity mismatch for %s", mf.Path)
		}
	}
}

func TestBuildDeterminismAcrossInputOrder(t *testing.T) {
	webDir := makeSyntheticWebDir(t)
	genAt := time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC)

	e1 := makeSampleEntries(t)
	// Reverse input order for second build.
	e2 := make([]catalog.Entry, len(e1))
	for i := range e1 {
		e2[i] = e1[len(e1)-1-i]
	}

	out1 := filepath.Join(t.TempDir(), "out1")
	out2 := filepath.Join(t.TempDir(), "out2")

	res1, err := Build(Options{WebDir: webDir, OutDir: out1, Entries: e1, GeneratedAt: genAt})
	if err != nil {
		t.Fatalf("build 1 failed: %v", err)
	}
	res2, err := Build(Options{WebDir: webDir, OutDir: out2, Entries: e2, GeneratedAt: genAt})
	if err != nil {
		t.Fatalf("build 2 failed: %v", err)
	}
	if res1.TotalBytes != res2.TotalBytes || res1.CatalogGzipBytes != res2.CatalogGzipBytes || res1.FilesWritten != res2.FilesWritten {
		t.Fatalf("non-deterministic Build results: %+v vs %+v", res1, res2)
	}

	for _, rel := range []string{
		"index.html",
		"data/static-config.json",
		"data/stats.json",
		"data/catalog-slim.json",
		"data/catalog-slim.json.gz",
		"data/manifest.json",
	} {
		b1, err := os.ReadFile(filepath.Join(out1, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read out1/%s: %v", rel, err)
		}
		b2, err := os.ReadFile(filepath.Join(out2, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read out2/%s: %v", rel, err)
		}
		if !bytes.Equal(b1, b2) {
			t.Fatalf("file %s differed between deterministic builds", rel)
		}
	}
}

func TestBuildRefusesSymlinksAndOverlap(t *testing.T) {
	secretFile := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secretFile, []byte("SECRET"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	// 1. Symlinked optional asset in WebDir.
	web1 := makeSyntheticWebDir(t)
	_ = os.Remove(filepath.Join(web1, "styles.css"))
	if err := os.Symlink(secretFile, filepath.Join(web1, "styles.css")); err != nil {
		t.Skipf("symlinks unsupported on this OS: %v", err)
	}
	if _, err := Build(Options{WebDir: web1, OutDir: filepath.Join(t.TempDir(), "out")}); err == nil {
		t.Fatal("expected error for symlinked styles.css")
	}

	// 2. Symlink inside assets/.
	web2 := makeSyntheticWebDir(t)
	if err := os.Symlink(secretFile, filepath.Join(web2, "assets", "leak.txt")); err != nil {
		t.Fatalf("symlink assets: %v", err)
	}
	if _, err := Build(Options{WebDir: web2, OutDir: filepath.Join(t.TempDir(), "out")}); err == nil {
		t.Fatal("expected error for symlink inside assets/")
	}

	// 3. Symlink inside i18n/.
	web3 := makeSyntheticWebDir(t)
	if err := os.Symlink(secretFile, filepath.Join(web3, "i18n", "evil.json")); err != nil {
		t.Fatalf("symlink i18n: %v", err)
	}
	if _, err := Build(Options{WebDir: web3, OutDir: filepath.Join(t.TempDir(), "out")}); err == nil {
		t.Fatal("expected error for symlink inside i18n/")
	}

	// 4. Symlinked WebDir itself.
	realWeb := makeSyntheticWebDir(t)
	linkWeb := filepath.Join(t.TempDir(), "web-link")
	if err := os.Symlink(realWeb, linkWeb); err != nil {
		t.Fatalf("symlink webDir: %v", err)
	}
	if _, err := Build(Options{WebDir: linkWeb, OutDir: filepath.Join(t.TempDir(), "out")}); err == nil {
		t.Fatal("expected error for symlinked WebDir")
	}

	// 5. OutDir overlapping WebDir.
	if _, err := Build(Options{WebDir: realWeb, OutDir: realWeb}); err == nil {
		t.Fatal("expected error when OutDir == WebDir")
	}
	if _, err := Build(Options{WebDir: realWeb, OutDir: filepath.Join(realWeb, "dist")}); err == nil {
		t.Fatal("expected error when OutDir is inside WebDir")
	}
}

func TestBuildMaxEntriesAndRealWebDir(t *testing.T) {
	realWeb := filepath.Join("..", "..", "web")
	if _, err := os.Stat(filepath.Join(realWeb, "index.html")); err != nil {
		t.Skip("real web/ directory not present")
	}
	outDir := filepath.Join(t.TempDir(), "real-site")
	res, err := Build(Options{
		WebDir:      realWeb,
		OutDir:      outDir,
		Entries:     makeSampleEntries(t),
		GeneratedAt: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
		MaxEntries:  2,
	})
	if err != nil {
		t.Fatalf("Build against real web/ failed: %v", err)
	}
	if res.EntryCount != 2 {
		t.Fatalf("expected MaxEntries=2 to cap EntryCount to 2, got %d", res.EntryCount)
	}
	// Verify i18n/en.json and assets were copied.
	if _, err := os.Stat(filepath.Join(outDir, "i18n", "en.json")); err != nil {
		t.Fatalf("expected i18n/en.json in static output: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "install.sh")); err != nil {
		t.Fatalf("expected install.sh in static output: %v", err)
	}
}

func TestBuildRewritesSubpathHTMLAndRefusesIntermediateSymlinkOverlap(t *testing.T) {
	// 1. Subpath HTML rewriting on index.html, terms.html, privacy.html, takedown.html
	//    without mutating source files.
	webDir := makeSyntheticWebDir(t)
	srcIndex := `<!DOCTYPE html>
<html>
<head>
  <link rel="icon" type="image/png" href="/logo.png" />
  <script src="/theme-init.js?v=41"></script>
  <link rel="stylesheet" href="/styles.css?v=55" />
</head>
<body>
  <a href="/#home"><img src="/logo.png" /></a>
  <a href="/api/v1/snapshot/catalog.jsonl">Snapshot</a>
  <a href="/terms.html">Terms</a>
  <a href="/privacy.html">Privacy</a>
  <a href="/takedown.html">Takedown</a>
  <script src="/i18n.js?v=55"></script>
  <script src="/guides.js?v=55"></script>
  <script src="/app.js?v=55"></script>
</body>
</html>
`
	srcLegal := `<!DOCTYPE html>
<html>
<head>
  <link rel="icon" type="image/png" href="/logo.png" />
  <script src="/theme-init.js?v=41"></script>
  <link rel="stylesheet" href="/styles.css?v=55" />
</head>
<body>
  <a href="/"><img src="/logo.png" /></a>
  <a href="/terms.html">Terms</a>
  <a href="/privacy.html">Privacy</a>
  <a href="/takedown.html">Takedown</a>
</body>
</html>
`
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte(srcIndex), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"terms.html", "privacy.html", "takedown.html"} {
		if err := os.WriteFile(filepath.Join(webDir, p), []byte(srcLegal), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	outDir := filepath.Join(t.TempDir(), "subpath-site")
	if _, err := Build(Options{
		WebDir:      webDir,
		OutDir:      outDir,
		Entries:     makeSampleEntries(t),
		GeneratedAt: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	outIndexBytes, err := os.ReadFile(filepath.Join(outDir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	outIndex := string(outIndexBytes)
	for _, want := range []string{
		`href="./logo.png"`,
		`src="./theme-init.js?v=41"`,
		`href="./styles.css?v=55"`,
		`href="#home"`,
		`src="./logo.png"`,
		`href="./data/catalog-slim.json.gz"`,
		`href="./terms.html"`,
		`href="./privacy.html"`,
		`href="./takedown.html"`,
		`src="./i18n.js?v=55"`,
		`src="./guides.js?v=55"`,
		`src="./app.js?v=55"`,
	} {
		if !strings.Contains(outIndex, want) {
			t.Fatalf("exported index.html missing relative path %q:\n%s", want, outIndex)
		}
	}
	for _, forbid := range []string{
		`href="/styles.css`, `src="/theme-init.js`, `src="/i18n.js`,
		`src="/guides.js`, `src="/app.js`, `src="/logo.png"`, `href="/logo.png"`,
		`href="/terms.html"`, `href="/privacy.html"`, `href="/takedown.html"`,
		`href="/#`, `href="/api/v1/snapshot/catalog.jsonl"`,
	} {
		if strings.Contains(outIndex, forbid) {
			t.Fatalf("exported index.html still contains root-relative path %q:\n%s", forbid, outIndex)
		}
	}

	for _, p := range []string{"terms.html", "privacy.html", "takedown.html"} {
		raw, err := os.ReadFile(filepath.Join(outDir, p))
		if err != nil {
			t.Fatal(err)
		}
		txt := string(raw)
		for _, want := range []string{`href="./styles.css?v=55"`, `src="./theme-init.js?v=41"`, `src="./logo.png"`, `href="./logo.png"`, `href="./"`, `href="./terms.html"`, `href="./privacy.html"`, `href="./takedown.html"`} {
			if !strings.Contains(txt, want) {
				t.Fatalf("exported %s missing relative path %q:\n%s", p, want, txt)
			}
		}
		if strings.Contains(txt, `href="/"`) || strings.Contains(txt, `href="/styles.css`) {
			t.Fatalf("exported %s still contains root-relative paths:\n%s", p, txt)
		}
	}

	// Source files in webDir MUST remain untouched.
	afterSrcIndex, err := os.ReadFile(filepath.Join(webDir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if string(afterSrcIndex) != srcIndex {
		t.Fatal("source index.html was mutated")
	}

	// 2. Intermediate symlink overlap refusal: OutDir through a symlink pointing into or
	//    wrapping WebDir MUST be refused even when trailing OutDir segments do not exist yet.
	base := t.TempDir()
	realRoot := filepath.Join(base, "real")
	realWeb := filepath.Join(realRoot, "web")
	if err := os.MkdirAll(realWeb, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realWeb, "index.html"), []byte(srcIndex), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realWeb, "app.js"), []byte("console.log(1);"), 0o644); err != nil {
		t.Fatal(err)
	}

	aliasWeb := filepath.Join(base, "alias-web")
	if err := os.Symlink(realWeb, aliasWeb); err != nil {
		t.Skipf("symlinks unsupported on this OS: %v", err)
	}
	aliasParent := filepath.Join(base, "alias-parent")
	if err := os.Symlink(realRoot, aliasParent); err != nil {
		t.Fatalf("symlink parent: %v", err)
	}

	// 2a. Non-existent nested subdir under symlink to WebDir
	if _, err := Build(Options{WebDir: realWeb, OutDir: filepath.Join(aliasWeb, "nested", "dist")}); err == nil {
		t.Fatal("SECURITY: expected error when OutDir traverses intermediate symlink into WebDir")
	}
	// 2b. Non-existent nested subdir under symlink to parent of WebDir
	if _, err := Build(Options{WebDir: realWeb, OutDir: filepath.Join(aliasParent, "web", "dist")}); err == nil {
		t.Fatal("SECURITY: expected error when OutDir traverses parent symlink into WebDir")
	}
	// 2c. Symlinked parent directory wrapping WebDir (as ancestor)
	if _, err := Build(Options{WebDir: realWeb, OutDir: aliasParent}); err == nil {
		t.Fatal("SECURITY: expected error when OutDir is symlink to parent of WebDir")
	}
	// 2d. Unrelated directory via symlink MUST still succeed!
	unrelatedReal := filepath.Join(base, "unrelated")
	if err := os.MkdirAll(unrelatedReal, 0o755); err != nil {
		t.Fatal(err)
	}
	unrelatedLink := filepath.Join(base, "unrelated-link")
	if err := os.Symlink(unrelatedReal, unrelatedLink); err != nil {
		t.Fatalf("symlink unrelated: %v", err)
	}
	if _, err := Build(Options{WebDir: realWeb, OutDir: filepath.Join(unrelatedLink, "site")}); err != nil {
		t.Fatalf("expected non-overlapping symlinked ancestor OutDir to succeed, got: %v", err)
	}
}

func TestBuildRevisionsAndDriftSlimVsFullDetail(t *testing.T) {
	webDir := makeSyntheticWebDir(t)
	entries := makeSampleEntries(t)

	// Attach historical revisions + semantic drift summary to the first verified model entry.
	oldRev1 := "1111111111111111111111111111111111111111"
	oldRev0 := "0000000000000000000000000000000000000000"
	upSHA := "deadbeef00001111222233334444555566667777"
	entries[0].Revisions = []catalog.ArchivedRevision{
		{
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         entries[0].Manifest.RepoID,
				RepoType:       entries[0].Manifest.RepoType,
				Revision:       oldRev0,
				TotalSizeBytes: 10_000_000_000,
				InfoHashV2:     strings.Repeat("0", 64),
				Files: []manifest.FileEntry{
					{Path: "genesis-v0-heavy.safetensors", SizeBytes: 10_000_000_000, SHA256: strings.Repeat("0", 64)},
				},
				Security:  manifest.SecurityAudit{Status: "safe"},
				CreatedAt: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
			},
			HasTorrentBlob:  true,
			VerifiedWitness: 2,
			SeederCount:     4,
			ArchivedAt:      time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
		},
		{
			Manifest: manifest.Manifest{
				SchemaVersion:  manifest.SchemaVersion,
				RepoID:         entries[0].Manifest.RepoID,
				RepoType:       entries[0].Manifest.RepoType,
				Revision:       oldRev1,
				TotalSizeBytes: 11_000_000_000,
				InfoHashV2:     strings.Repeat("1", 64),
				Files: []manifest.FileEntry{
					{Path: "archived-v1-heavy.safetensors", SizeBytes: 11_000_000_000, SHA256: strings.Repeat("1", 64)},
				},
				Security:  manifest.SecurityAudit{Status: "safe"},
				CreatedAt: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
			},
			HasTorrentBlob:  true,
			VerifiedWitness: 2,
			SeederCount:     7,
			ArchivedAt:      time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
			DriftClass:      catalog.DriftWeightsAdded,
			Diff:            &catalog.RevisionDiff{AddedFiles: 1, Summary: "1 new weight file(s) added"},
		},
	}
	entries[0].Drift = &catalog.DriftSummary{
		Class:             catalog.DriftWeightsModified,
		UpstreamCommitSHA: upSHA,
		CommitTitle:       "Update quant weights",
		CheckedAt:         time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC),
		ModifiedFiles:     1,
		ModifiedWeights:   1,
		SampleChanged:     []string{"qwen3-8b-Q4_K_M.gguf"},
		Summary:           "1 weight file(s) modified (qwen3-8b-Q4_K_M.gguf)",
	}

	outDir := filepath.Join(t.TempDir(), "site-revisions")
	genAt := time.Date(2026, 7, 1, 10, 20, 30, 0, time.UTC)
	if _, err := Build(Options{
		WebDir:      webDir,
		OutDir:      outDir,
		Entries:     entries,
		GeneratedAt: genAt,
	}); err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	// 1. catalog-slim.json MUST carry compact revision_count & drift WITHOUT full revisions or historical files.
	slimRaw, err := os.ReadFile(filepath.Join(outDir, "data", "catalog-slim.json"))
	if err != nil {
		t.Fatalf("read catalog-slim.json: %v", err)
	}
	slimStr := string(slimRaw)
	if strings.Contains(slimStr, `"revisions"`) ||
		strings.Contains(slimStr, "genesis-v0-heavy.safetensors") ||
		strings.Contains(slimStr, "archived-v1-heavy.safetensors") {
		t.Fatalf("catalog-slim.json bloated with full historical revisions or files:\n%s", slimStr)
	}
	var slimEntries []SlimEntry
	if err := json.Unmarshal(slimRaw, &slimEntries); err != nil {
		t.Fatalf("unmarshal catalog-slim.json: %v", err)
	}
	var qwenSlim *SlimEntry
	for i := range slimEntries {
		if slimEntries[i].Manifest.RepoID == "Qwen/Qwen3-8B-GGUF" {
			qwenSlim = &slimEntries[i]
			break
		}
	}
	if qwenSlim == nil {
		t.Fatal("missing Qwen/Qwen3-8B-GGUF in catalog-slim.json")
	}
	if qwenSlim.RevisionCount != 3 {
		t.Fatalf("expected slim revision_count=3 (active + 2 historical), got %d", qwenSlim.RevisionCount)
	}
	if qwenSlim.Drift == nil || qwenSlim.Drift.Class != catalog.DriftWeightsModified || qwenSlim.Drift.UpstreamCommitSHA != upSHA {
		t.Fatalf("expected compact drift in catalog-slim.json, got %+v", qwenSlim.Drift)
	}

	// 2. Per-repo full detail file data/repos/<prefix>/<hash>.json MUST preserve full Revisions & Drift.
	detailRaw, err := os.ReadFile(filepath.Join(outDir, filepath.FromSlash(qwenSlim.DetailPath)))
	if err != nil {
		t.Fatalf("read detail %s: %v", qwenSlim.DetailPath, err)
	}
	var fullEntry catalog.Entry
	if err := json.Unmarshal(detailRaw, &fullEntry); err != nil {
		t.Fatalf("unmarshal full detail: %v", err)
	}
	if fullEntry.RevisionCount != 3 || len(fullEntry.Revisions) != 2 {
		t.Fatalf("expected full detail to preserve 2 archived revisions and revision_count=3, got count=%d len=%d",
			fullEntry.RevisionCount, len(fullEntry.Revisions))
	}
	if fullEntry.Revisions[0].Manifest.Revision != oldRev0 ||
		len(fullEntry.Revisions[0].Manifest.Files) != 1 ||
		fullEntry.Revisions[0].Manifest.Files[0].Path != "genesis-v0-heavy.safetensors" {
		t.Fatalf("full detail lost genesis revision files: %+v", fullEntry.Revisions[0])
	}
	if fullEntry.Revisions[1].Manifest.Revision != oldRev1 ||
		fullEntry.Revisions[1].Diff == nil || fullEntry.Revisions[1].Diff.Summary != "1 new weight file(s) added" {
		t.Fatalf("full detail lost archived revision metadata/diff: %+v", fullEntry.Revisions[1])
	}
	if fullEntry.Drift == nil || fullEntry.Drift.Class != catalog.DriftWeightsModified || fullEntry.Drift.UpstreamCommitSHA != upSHA {
		t.Fatalf("full detail lost drift summary: %+v", fullEntry.Drift)
	}
}

func TestBuildFiltersCrossRepoTamperedAndDuplicateRevisions(t *testing.T) {
	webDir := makeSyntheticWebDir(t)
	entries := makeSampleEntries(t)

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519 keygen: %v", err)
	}
	signManifest := func(repoType, repoID, subset, rev, ih2, filePath string) manifest.Manifest {
		m := manifest.Manifest{
			SchemaVersion:  manifest.SchemaVersion,
			RepoID:         repoID,
			RepoType:       repoType,
			Subset:         subset,
			Revision:       rev,
			TotalSizeBytes: 1024,
			PieceLength:    262144,
			InfoHashV2:     ih2,
			Files:          []manifest.FileEntry{{Path: filePath, SizeBytes: 1024, SHA256: strings.Repeat("1", 64)}},
			Security:       manifest.SecurityAudit{Status: "safe"},
			CreatedAt:      time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
		}
		if err := m.Sign("staticexport-test-witness", priv); err != nil {
			t.Fatalf("sign %s@%s: %v", repoID, rev, err)
		}
		return m
	}

	validRev := "1111222233334444555566667777888899990000"
	validIH2 := strings.Repeat("1", 64)
	mValid := signManifest("model", entries[0].Manifest.RepoID, "", validRev, validIH2, "valid-v1.gguf")
	mTamperedSameIH2 := signManifest("model", entries[0].Manifest.RepoID, "", validRev, validIH2, "poison-v1.gguf")
	mTamperedSameIH2.Files[0].SHA256 = strings.Repeat("f", 64) // tampered before valid entry
	mCrossRepo := signManifest("model", "evil/Other-Model", "", "2222222233334444555566667777888899990000", strings.Repeat("2", 64), "cross-repo.gguf")
	mCrossType := signManifest("dataset", entries[0].Manifest.RepoID, "", "3333222233334444555566667777888899990000", strings.Repeat("3", 64), "cross-type.gguf")
	mCrossSubset := signManifest("model", entries[0].Manifest.RepoID, "fp8", "4444222233334444555566667777888899990000", strings.Repeat("4", 64), "cross-sub.gguf")
	mNoBlob := signManifest("model", entries[0].Manifest.RepoID, "", "5555222233334444555566667777888899990000", strings.Repeat("5", 64), "no-blob.gguf")
	mTampered := signManifest("model", entries[0].Manifest.RepoID, "", "6666222233334444555566667777888899990000", strings.Repeat("6", 64), "tampered.gguf")
	mTampered.Files[0].SHA256 = strings.Repeat("e", 64)
	mActiveDup := signManifest("model", entries[0].Manifest.RepoID, "", "7777222233334444555566667777888899990000", entries[0].Manifest.InfoHashV2, "active-dup.gguf")
	mEmptyIH2 := signManifest("model", entries[0].Manifest.RepoID, "", "8888222233334444555566667777888899990000", "", "empty-ih2.gguf")

	entries[0].RevisionCount = 50 // inflated; must be recomputed strictly to 2 (active + 1 valid)
	entries[0].Revisions = []catalog.ArchivedRevision{
		{Manifest: mTamperedSameIH2, HasTorrentBlob: true, VerifiedWitness: 5},
		{Manifest: mValid, HasTorrentBlob: true, VerifiedWitness: 99},
		{Manifest: mValid, HasTorrentBlob: true, VerifiedWitness: 99}, // duplicate InfoHashV2
		{Manifest: mCrossRepo, HasTorrentBlob: true, VerifiedWitness: 1},
		{Manifest: mCrossType, HasTorrentBlob: true, VerifiedWitness: 1},
		{Manifest: mCrossSubset, HasTorrentBlob: true, VerifiedWitness: 1},
		{Manifest: mNoBlob, HasTorrentBlob: false, VerifiedWitness: 1},
		{Manifest: mTampered, HasTorrentBlob: true, VerifiedWitness: 1},
		{Manifest: mActiveDup, HasTorrentBlob: true, VerifiedWitness: 1},
		{Manifest: mEmptyIH2, HasTorrentBlob: true, VerifiedWitness: 1},
	}

	// Entry 1 (dataset subset eng_Latn) has ONLY invalid revisions -> RevisionCount must become 0.
	mWrongSub := signManifest("dataset", entries[1].Manifest.RepoID, "fra_Latn", "9999222233334444555566667777888899990000", strings.Repeat("9", 64), "wrong-sub.parquet")
	entries[1].RevisionCount = 12
	entries[1].Revisions = []catalog.ArchivedRevision{
		{Manifest: mWrongSub, HasTorrentBlob: true, VerifiedWitness: 1},
	}

	outDir := filepath.Join(t.TempDir(), "site-filtered-revs")
	if _, err := Build(Options{
		WebDir:      webDir,
		OutDir:      outDir,
		Entries:     entries,
		GeneratedAt: time.Date(2026, 7, 1, 10, 20, 30, 0, time.UTC),
	}); err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	slimRaw, err := os.ReadFile(filepath.Join(outDir, "data", "catalog-slim.json"))
	if err != nil {
		t.Fatalf("read catalog-slim.json: %v", err)
	}
	var slimEntries []SlimEntry
	if err := json.Unmarshal(slimRaw, &slimEntries); err != nil {
		t.Fatalf("unmarshal catalog-slim.json: %v", err)
	}

	var checkedQwen, checkedEng bool
	for _, se := range slimEntries {
		detailRaw, err := os.ReadFile(filepath.Join(outDir, filepath.FromSlash(se.DetailPath)))
		if err != nil {
			t.Fatalf("read detail %s: %v", se.DetailPath, err)
		}
		var full catalog.Entry
		if err := json.Unmarshal(detailRaw, &full); err != nil {
			t.Fatalf("unmarshal detail %s: %v", se.DetailPath, err)
		}

		if se.Manifest.RepoID == "Qwen/Qwen3-8B-GGUF" {
			checkedQwen = true
			if se.RevisionCount != 2 || full.RevisionCount != 2 || len(full.Revisions) != 1 {
				t.Fatalf("expected strictly 1 retained valid revision and revision_count=2, got slim=%d full=%d len=%d",
					se.RevisionCount, full.RevisionCount, len(full.Revisions))
			}
			gotRev := full.Revisions[0]
			if gotRev.Manifest.Revision != validRev || gotRev.VerifiedWitness != 1 || len(gotRev.Manifest.Files) != 1 || gotRev.Manifest.Files[0].Path != "valid-v1.gguf" {
				t.Fatalf("unexpected retained revision: %+v", gotRev)
			}
		}
		if se.Manifest.RepoID == "HuggingFaceFW/fineweb-2" && se.Manifest.Subset == "eng_Latn" {
			checkedEng = true
			if se.RevisionCount != 0 || full.RevisionCount != 0 || len(full.Revisions) != 0 {
				t.Fatalf("expected 0 retained revisions and revision_count=0 when all archived revisions invalid, got slim=%d full=%d len=%d",
					se.RevisionCount, full.RevisionCount, len(full.Revisions))
			}
		}
	}
	if !checkedQwen || !checkedEng {
		t.Fatalf("did not find expected entries in slim export (qwen=%v eng=%v)", checkedQwen, checkedEng)
	}
}

func TestComputeStatsClampsNegativeCounts(t *testing.T) {
	entries := []catalog.Entry{
		{
			HasTorrentBlob:  true,
			SeederCount:     -5,
			TrackerSeeders:  -2,
			TrackerLeechers: -7,
			Manifest: manifest.Manifest{
				RepoID:         "org/neg-counts",
				RepoType:       "model",
				TotalSizeBytes: 1024,
			},
		},
		{
			HasTorrentBlob:  true,
			SeederCount:     2,
			TrackerSeeders:  -1,
			TrackerLeechers: 4,
			Manifest: manifest.Manifest{
				RepoID:         "org/pos-counts",
				RepoType:       "model",
				TotalSizeBytes: 2048,
			},
		},
	}
	st := computeStats(entries, "2026-12-19T00:00:00Z")
	if st.ActiveSeeders != 2 || st.ActiveSwarmSeeders != 2 || st.MaxSwarmSeeders != 2 {
		t.Fatalf("expected negative seeder counts clamped to 0 (totals=2), got ActiveSeeders=%d ActiveSwarmSeeders=%d MaxSwarmSeeders=%d",
			st.ActiveSeeders, st.ActiveSwarmSeeders, st.MaxSwarmSeeders)
	}
	if st.ActiveSwarmLeechers != 4 {
		t.Fatalf("expected negative TrackerLeechers clamped to 0 (total=4), got %d", st.ActiveSwarmLeechers)
	}
}
