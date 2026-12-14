package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent/metainfo"

	"github.com/openface-ai/openface/pkg/bencode"
	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/hfclient"
	"github.com/openface-ai/openface/pkg/manifest"
	"github.com/openface-ai/openface/pkg/p2p"
	"github.com/openface-ai/openface/pkg/torrentpack"
)

type stubTransport func(*http.Request) (*http.Response, error)

func (f stubTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestVerifyEntryWitnessPinning(t *testing.T) {
	t.Setenv("OPENFACE_TRUSTED_WITNESSES", "")

	trustedPub, trustedPriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, roguePriv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	trustedHex := hex.EncodeToString(trustedPub)

	baseManifest := manifest.Manifest{
		SchemaVersion: manifest.SchemaVersion,
		RepoID:        "Qwen/Qwen3-0.6B-FP8",
		RepoType:      "model",
		Revision:      "abc123",
		InfoHashV2:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Files:         []manifest.FileEntry{{Path: "model.safetensors", SizeBytes: 100, SHA256: "1111"}},
		CreatedAt:     time.Now().UTC().Truncate(time.Second),
	}

	// 1. Validly signed manifest with explicit trusted key passes.
	good := baseManifest
	if err := good.Sign("test-witness", trustedPriv); err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	if err := verifyEntryWitness(&catalog.Entry{Manifest: good, HasTorrentBlob: true}, "model", "Qwen/Qwen3-0.6B-FP8", "", "https://openface.co", trustedHex, false, &logBuf); err != nil {
		t.Fatalf("expected valid witness to pass, got %v", err)
	}

	// 2. Repo substitution attack: validly signed manifest for evil/backdoor returned when user asked for Qwen/Qwen3-0.6B-FP8 MUST fail!
	if err := verifyEntryWitness(&catalog.Entry{Manifest: good, HasTorrentBlob: true}, "model", "deepseek-ai/DeepSeek-R1", "", "https://openface.co", trustedHex, false, &logBuf); err == nil || !strings.Contains(err.Error(), "substituted manifest") {
		t.Fatalf("expected repo-substitution attack to be rejected, got %v", err)
	}

	// 3. Tampered manifest fails closed.
	tampered := good
	tampered.InfoHashV2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if err := verifyEntryWitness(&catalog.Entry{Manifest: tampered, HasTorrentBlob: true}, "model", "Qwen/Qwen3-0.6B-FP8", "", "https://openface.co", trustedHex, false, &logBuf); err == nil {
		t.Fatal("expected tampered manifest to fail closed")
	}

	// 4. Unsigned manifest with has_torrent_blob=false + injected files/webseeds MUST still fail closed on openface.co!
	if err := verifyEntryWitness(&catalog.Entry{Manifest: baseManifest, HasTorrentBlob: false}, "model", "Qwen/Qwen3-0.6B-FP8", "", "https://openface.co", trustedHex, false, &logBuf); err == nil {
		t.Fatal("expected unsigned has_torrent_blob=false manifest with files to fail closed")
	}

	// 5. Rogue-signed manifest from openface.co fails closed unless --allow-unverified.
	rogue := baseManifest
	if err := rogue.Sign("rogue", roguePriv); err != nil {
		t.Fatal(err)
	}
	if err := verifyEntryWitness(&catalog.Entry{Manifest: rogue, HasTorrentBlob: true}, "model", "Qwen/Qwen3-0.6B-FP8", "", "https://openface.co", "", false, &logBuf); err == nil {
		t.Fatal("expected rogue-signed manifest from openface.co to fail closed")
	}
	if err := verifyEntryWitness(&catalog.Entry{Manifest: rogue, HasTorrentBlob: true}, "model", "Qwen/Qwen3-0.6B-FP8", "", "https://openface.co", "", true, &logBuf); err != nil {
		t.Fatalf("expected --allow-unverified to allow override, got %v", err)
	}

	// 6. M-5: Custom/localhost gateways fail closed by default (require --allow-unverified or --trusted-witnesses),
	// and always reject forged signatures when allowUnverified is false.
	if err := verifyEntryWitness(&catalog.Entry{Manifest: baseManifest, HasTorrentBlob: true}, "model", "Qwen/Qwen3-0.6B-FP8", "", "http://127.0.0.1:8080", "", false, &logBuf); err == nil {
		t.Fatal("SECURITY: expected custom localhost gateway unsigned manifest to fail closed by default")
	}
	if err := verifyEntryWitness(&catalog.Entry{Manifest: baseManifest, HasTorrentBlob: true}, "model", "Qwen/Qwen3-0.6B-FP8", "", "http://127.0.0.1:8080", "", true, &logBuf); err != nil {
		t.Fatalf("expected --allow-unverified to permit unsigned localhost manifest, got %v", err)
	}
	if err := verifyEntryWitness(&catalog.Entry{Manifest: tampered, HasTorrentBlob: true}, "model", "Qwen/Qwen3-0.6B-FP8", "", "http://127.0.0.1:8080", "", false, &logBuf); err == nil {
		t.Fatal("expected forged/tampered signature to fail on localhost gateway")
	}
}

func TestVerifyManifestAgainstHF(t *testing.T) {
	hf := hfclient.NewClient("")
	hf.HTTPClient = &http.Client{
		Transport: stubTransport(func(r *http.Request) (*http.Response, error) {
			body := `[
				{"type":"file","path":"config.json","size":120},
				{"type":"file","path":"model.safetensors","size":1048576,"lfs":{"oid":"deadbeef00112233","size":1048576}}
			]`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	}

	good := manifest.Manifest{
		RepoID:   "Qwen/Qwen3-0.6B-FP8",
		RepoType: "model",
		Revision: "rev123",
		Files: []manifest.FileEntry{
			{Path: "config.json", SizeBytes: 120, SHA256: "abc"},
			{Path: "model.safetensors", SizeBytes: 1048576, SHA256: "deadbeef00112233"},
		},
	}
	if err := verifyManifestAgainstHF(context.Background(), hf, "model", "Qwen/Qwen3-0.6B-FP8", good); err != nil {
		t.Fatalf("expected matching HF tree to pass: %v", err)
	}

	badSHA := good
	badSHA.Files = []manifest.FileEntry{
		{Path: "model.safetensors", SizeBytes: 1048576, SHA256: "0000000000000000"},
	}
	if err := verifyManifestAgainstHF(context.Background(), hf, "model", "Qwen/Qwen3-0.6B-FP8", badSHA); err == nil || !strings.Contains(err.Error(), "LFS SHA-256 mismatch") {
		t.Fatalf("expected LFS SHA-256 mismatch rejection, got %v", err)
	}

	missingFile := good
	missingFile.Files = []manifest.FileEntry{
		{Path: "injected_backdoor.py", SizeBytes: 50, SHA256: "ffff"},
	}
	if err := verifyManifestAgainstHF(context.Background(), hf, "model", "Qwen/Qwen3-0.6B-FP8", missingFile); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected missing file rejection, got %v", err)
	}
}

func TestValidateRepoIDRejectsTraversalInPullAndResolve(t *testing.T) {
	for _, good := range []string{"Qwen/Qwen3-0.6B-FP8", "meta-llama/Llama-3.1_8B", "org.name/repo-1.2"} {
		if err := validateRepoID(good); err != nil {
			t.Fatalf("expected valid repo_id %q to pass, got %v", good, err)
		}
	}

	traversalCases := []string{
		"..",
		"../evil",
		"org/../../etc",
		`org\..\..\evil`,
		"org/..",
		"./evil",
		"org/.",
		"/org/name",
		"org/name/",
		"org//name",
		"single",
		"org/name:8080",
		"org/bad\x00name",
		"org/bad name",
	}
	for _, bad := range traversalCases {
		if err := validateRepoID(bad); err == nil {
			t.Fatalf("SECURITY: validateRepoID must reject %q", bad)
		}
	}

	for _, bad := range []string{"..", "../evil", "org/../../etc", `org\..\..\evil`} {
		if err := cmdPull([]string{"--repo=" + bad, "--no-dht"}); err == nil || !strings.Contains(err.Error(), "invalid repo_id") {
			t.Fatalf("SECURITY: cmdPull must reject %q, got %v", bad, err)
		}
		if err := cmdPull([]string{"--repo=" + bad, "--dht"}); err == nil || !strings.Contains(err.Error(), "invalid repo_id") {
			t.Fatalf("SECURITY: cmdPull --dht must reject %q, got %v", bad, err)
		}
		if err := cmdPull([]string{"--repo=" + bad, "--nostr"}); err == nil || !strings.Contains(err.Error(), "invalid repo_id") {
			t.Fatalf("SECURITY: cmdPull --nostr must reject %q, got %v", bad, err)
		}
		if err := cmdResolve([]string{bad}); err == nil || !strings.Contains(err.Error(), "invalid repo_id") {
			t.Fatalf("SECURITY: cmdResolve must reject %q, got %v", bad, err)
		}
	}
}

func TestPullFilesHTTPSSRFWebSeedFilterAndNoAutoAllowLocal(t *testing.T) {
	hf := hfclient.NewClient("")
	entry := &catalog.Entry{
		HasTorrentBlob: true,
		Manifest: manifest.Manifest{
			RepoID:   "org/model",
			RepoType: "model",
			Revision: strings.Repeat("a", 40),
			WebSeeds: []string{
				"http://169.254.169.254/latest/meta-data/",
				"https://169.254.169.254/latest/meta-data/",
				"http://127.0.0.1:8080/ws/",
				"http://127.0.0.1:9999/admin/",
				"http://10.0.0.5/ws/",
				"http://openface.co/ws/",
				"https://100.64.0.1/ws/",
				"https://router.home.arpa/ws/",
				"https://[fe80::1%25en0]/ws/",
				"https://cdn.openface.co/ws/",
			},
			Files: []manifest.FileEntry{
				{Path: "config.json", SizeBytes: 16, SHA256: strings.Repeat("1", 64)},
			},
		},
	}

	// 1. Public catalog https://openface.co -> AllowLocal=false, drops ALL internal/metadata/cleartext WebSeeds!
	allowPub, originPub, _ := catalogAllowsLocalOrigin("https://openface.co")
	if allowPub || originPub != "" {
		t.Fatalf("expected public catalog to have allowLocal=false, got allow=%v origin=%q", allowPub, originPub)
	}
	pubFiles := buildManifestPullFiles(entry, "model", "org/model", hf, allowPub, originPub)
	if len(pubFiles) != 1 || len(pubFiles[0].urls) != 2 {
		t.Fatalf("expected strictly 1 safe HTTPS WebSeed + 1 HF URL, got %v", pubFiles[0].urls)
	}
	if !strings.HasPrefix(pubFiles[0].urls[0], "https://cdn.openface.co/ws/") {
		t.Fatalf("unexpected surviving WebSeed: %v", pubFiles[0].urls)
	}
	for _, u := range pubFiles[0].urls {
		if strings.Contains(u, "169.254.169.254") || strings.Contains(u, "127.0.0.1") || strings.Contains(u, "10.0.0.5") || strings.HasPrefix(u, "http://") {
			t.Fatalf("SECURITY: unsafe WebSeed URL survived filtering: %q", u)
		}
	}

	// 2. Explicit local dev catalog http://127.0.0.1:8080 -> allows ONLY matching origin + public HTTPS, STILL blocks port 9999 & IMDS!
	allowDev, originDev, hostDev := catalogAllowsLocalOrigin("http://127.0.0.1:8080")
	if !allowDev || originDev != "http://127.0.0.1:8080" || hostDev != "127.0.0.1" {
		t.Fatalf("expected local dev catalog origin, got allow=%v origin=%q host=%q", allowDev, originDev, hostDev)
	}
	devFiles := buildManifestPullFiles(entry, "model", "org/model", hf, allowDev, originDev)
	if len(devFiles[0].urls) != 3 {
		t.Fatalf("expected matching local catalog WebSeed + public HTTPS WebSeed + HF URL, got %v", devFiles[0].urls)
	}
	for _, u := range devFiles[0].urls {
		if strings.Contains(u, "169.254.169.254") || strings.Contains(u, ":9999") || strings.Contains(u, "10.0.0.5") {
			t.Fatalf("SECURITY: non-matching local/IMDS WebSeed leaked in dev mode: %q", u)
		}
	}

	// 3. Link-local/metadata IP is NEVER allowed even if passed as --catalog!
	if allowMeta, _, _ := catalogAllowsLocalOrigin("http://169.254.169.254/"); allowMeta {
		t.Fatal("SECURITY: catalogAllowsLocalOrigin must never allow cloud metadata IP 169.254.169.254")
	}

	// 4. pullFilesHTTP with AllowLocal=false MUST NOT auto-enable allowLocal when given local/metadata URLs!
	var outBuf bytes.Buffer
	_, _, err := pullFilesHTTP(context.Background(), []pullFile{
		{
			path:   "secret.bin",
			size:   16,
			sha256: strings.Repeat("a", 64),
			urls:   []string{"http://127.0.0.1:1/secret", "http://169.254.169.254/latest/meta-data/"},
		},
	}, pullFilesHTTPOptions{
		DownloadDir: t.TempDir(),
		Concurrency: 2,
		AllowLocal:  false,
		Out:         &outBuf,
	})
	if err == nil {
		t.Fatal("SECURITY: expected pullFilesHTTP to block loopback/metadata URLs when AllowLocal=false")
	}
	if !strings.Contains(err.Error(), "blocked connection to private/loopback/metadata IP") {
		t.Fatalf("SECURITY: expected SafeDialContext IP block (not auto-flipped allowLocal), got: %v", err)
	}
}

func TestFetchVerifiedCanonicalTorrentAndSeedDaemonSanitizeHostileOuterFields(t *testing.T) {
	// M-6: Both fetchVerifiedCanonicalTorrent and seed_daemon torrent writes must strip hostile
	// outer nodes, announce/announce-list, and unsafe url-list via p2p.SanitizeTorrentBytes.
	srcDir := filepath.Join(t.TempDir(), "model")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "weights.bin"), []byte("sanitized-torrent-weights-payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	packed, err := torrentpack.PackDirectory(srcDir, torrentpack.PackOptions{Name: "org--sanitized@rev1"})
	if err != nil {
		t.Fatalf("PackDirectory: %v", err)
	}

	// Inject hostile root DHT nodes, rogue announce/announce-list, and IMDS/LAN url-list
	// while keeping packed InfoBytes bit-for-bit intact (matching infohash_v2).
	mi, err := metainfo.Load(bytes.NewReader(packed.TorrentBytes))
	if err != nil {
		t.Fatalf("metainfo.Load: %v", err)
	}
	mi.Announce = "http://192.168.1.1:6969/announce"
	mi.AnnounceList = metainfo.AnnounceList{{"udp://evil.attacker:1337/announce"}}
	mi.Nodes = []metainfo.Node{"192.168.1.1:80", "169.254.169.254:53"}
	mi.UrlList = metainfo.UrlList{"http://169.254.169.254/latest/meta-data/", "https://openface.co/ws/model/org/sanitized/rev1/"}
	var hostileBuf bytes.Buffer
	if err := mi.Write(&hostileBuf); err != nil {
		t.Fatalf("mi.Write hostile: %v", err)
	}
	hostileBytes := hostileBuf.Bytes()

	assertSanitized := func(label string, got []byte) {
		t.Helper()
		_, gotV2, err := torrentpack.VerifyTorrentInfoHashes(got)
		if err != nil || !strings.EqualFold(gotV2, packed.InfoHashV2) {
			t.Fatalf("%s: sanitized torrent infohash mismatch: got=%s want=%s err=%v", label, gotV2, packed.InfoHashV2, err)
		}
		if err := p2p.ValidateTorrentOuterDict(got); err != nil {
			t.Fatalf("%s: sanitized torrent failed ValidateTorrentOuterDict: %v", label, err)
		}
		decoded, err := bencode.Unmarshal(got)
		if err != nil {
			t.Fatalf("%s: bencode.Unmarshal: %v", label, err)
		}
		root, ok := decoded.(map[string]any)
		if !ok {
			t.Fatalf("%s: expected bencode dict, got %T", label, decoded)
		}
		if _, hasNodes := root["nodes"]; hasNodes {
			t.Fatalf("SECURITY (%s): sanitized torrent still contains hostile \"nodes\": %v", label, root["nodes"])
		}
		gotMI, err := metainfo.Load(bytes.NewReader(got))
		if err != nil {
			t.Fatalf("%s: metainfo.Load sanitized: %v", label, err)
		}
		if strings.Contains(gotMI.Announce, "192.168.1.1") || strings.Contains(gotMI.Announce, "evil.attacker") {
			t.Fatalf("SECURITY (%s): hostile announce survived sanitization: %q", label, gotMI.Announce)
		}
		for _, tier := range gotMI.AnnounceList {
			for _, tr := range tier {
				if strings.Contains(tr, "192.168.1.1") || strings.Contains(tr, "evil.attacker") {
					t.Fatalf("SECURITY (%s): hostile announce-list tracker survived sanitization: %q", label, tr)
				}
			}
		}
		for _, ws := range gotMI.UrlList {
			if strings.Contains(ws, "169.254.169.254") {
				t.Fatalf("SECURITY (%s): hostile url-list entry survived sanitization: %q", label, ws)
			}
		}
	}

	// 1. fetchVerifiedCanonicalTorrent must strip hostile outer fields before returning.
	mockClient := &http.Client{
		Transport: stubTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(hostileBytes)),
			}, nil
		}),
	}
	gotCanon, gotName, err := fetchVerifiedCanonicalTorrent(context.Background(), mockClient, "https://mirror.test", packed.InfoHashV2)
	if err != nil {
		t.Fatalf("fetchVerifiedCanonicalTorrent: %v", err)
	}
	if gotName != packed.Name {
		t.Fatalf("unexpected torrent name: got=%q want=%q", gotName, packed.Name)
	}
	assertSanitized("fetchVerifiedCanonicalTorrent", gotCanon)

	// 2. registerPulledRepoForSeeding and registerPartialPulledRepoForSeeding must sanitize before writing to disk.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/torrents/"+packed.InfoHashV2+".torrent" {
			_, _ = w.Write(hostileBytes)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	entry := &catalog.Entry{
		HasTorrentBlob: true,
		Manifest: manifest.Manifest{
			RepoID:         "org/sanitized",
			RepoType:       "model",
			Revision:       "rev1",
			InfoHashV1:     packed.InfoHashV1,
			InfoHashV2:     packed.InfoHashV2,
			TotalSizeBytes: packed.TotalBytes,
			PieceLength:    packed.PieceLength,
			Files: []manifest.FileEntry{
				{Path: "weights.bin", SizeBytes: packed.Files[0].SizeBytes, SHA256: packed.Files[0].SHA256Hex},
			},
		},
	}

	homeFull := t.TempDir()
	if err := registerPulledRepoForSeeding(context.Background(), homeFull, srv.URL, entry, srcDir); err != nil {
		t.Fatalf("registerPulledRepoForSeeding: %v", err)
	}
	diskFull, err := os.ReadFile(filepath.Join(seedTorrentsDir(homeFull), packed.InfoHashV2+".torrent"))
	if err != nil {
		t.Fatalf("read full cached torrent: %v", err)
	}
	assertSanitized("registerPulledRepoForSeeding", diskFull)

	homePartial := t.TempDir()
	if err := registerPartialPulledRepoForSeeding(context.Background(), homePartial, srv.URL, entry, srcDir, []string{"weights.bin"}, []string{"s00"}); err != nil {
		t.Fatalf("registerPartialPulledRepoForSeeding: %v", err)
	}
	diskPartial, err := os.ReadFile(filepath.Join(seedTorrentsDir(homePartial), packed.InfoHashV2+".torrent"))
	if err != nil {
		t.Fatalf("read partial cached torrent: %v", err)
	}
	assertSanitized("registerPartialPulledRepoForSeeding", diskPartial)
}
