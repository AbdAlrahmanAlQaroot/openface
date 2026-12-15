package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

func TestLMStudioExportGGUFMMProjMLXAndSecurity(t *testing.T) {
	// 1. GGUF + mmproj zero-copy hardlink staging into <lmstudio>/<org>/<repo>/.
	srcDir := t.TempDir()
	lmRoot := t.TempDir()
	ggufData := []byte("verified-gguf-weights-q4")
	mmData := []byte("verified-mmproj-f16")
	if err := os.WriteFile(filepath.Join(srcDir, "qwen-Q4_K_M.gguf"), ggufData, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "mmproj-F16.gguf"), mmData, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "README.md"), []byte("ignore-readme"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := exportPulledToLMStudio(srcDir, "Qwen/Qwen3-VL-GGUF", lmRoot, nil)
	if err != nil {
		t.Fatalf("exportPulledToLMStudio failed: %v", err)
	}
	if len(res.Files) != 2 {
		t.Fatalf("expected 2 exported GGUF files (model + mmproj), got %d: %+v", len(res.Files), res.Files)
	}
	dstGGUF := filepath.Join(lmRoot, "Qwen", "Qwen3-VL-GGUF", "qwen-Q4_K_M.gguf")
	dstMM := filepath.Join(lmRoot, "Qwen", "Qwen3-VL-GGUF", "mmproj-F16.gguf")
	fiSrc, _ := os.Stat(filepath.Join(srcDir, "qwen-Q4_K_M.gguf"))
	fiDst, err := os.Stat(dstGGUF)
	if err != nil {
		t.Fatalf("missing exported GGUF at %s: %v", dstGGUF, err)
	}
	if !os.SameFile(fiSrc, fiDst) {
		t.Fatalf("expected zero-copy hardlink sharing inode for %s", dstGGUF)
	}
	if _, err := os.Stat(dstMM); err != nil {
		t.Fatalf("missing exported mmproj at %s: %v", dstMM, err)
	}

	// 2. MLX repo exports .safetensors + config/tokenizer JSONs.
	mlxSrc := t.TempDir()
	_ = os.WriteFile(filepath.Join(mlxSrc, "model.safetensors"), []byte("mlx-weights"), 0o644)
	_ = os.WriteFile(filepath.Join(mlxSrc, "config.json"), []byte(`{"model_type":"qwen3"}`), 0o644)
	mlxRes, err := exportPulledToLMStudio(mlxSrc, "mlx-community/Qwen3-4B-4bit", lmRoot, nil)
	if err != nil {
		t.Fatalf("MLX LM Studio export failed: %v", err)
	}
	if len(mlxRes.Files) != 2 {
		t.Fatalf("expected 2 MLX files exported, got %d", len(mlxRes.Files))
	}

	// 3. SECURITY: path traversal in repoID or selectedRelPaths MUST fail closed.
	if _, err := exportPulledToLMStudio(srcDir, "../evil/repo", lmRoot, nil); err == nil {
		t.Fatal("SECURITY: expected traversal repoID to be rejected")
	}
	if _, err := exportPulledToLMStudio(srcDir, "Qwen/Qwen3-VL-GGUF", lmRoot, []string{"../escape.gguf"}); err == nil {
		t.Fatal("SECURITY: expected traversal relPath to be rejected")
	}

	// 4. SECURITY: symlink escape inside target root MUST fail closed.
	if runtime.GOOS != "windows" {
		outsideDir := t.TempDir()
		escapeLMRoot := t.TempDir()
		if err := os.Symlink(outsideDir, filepath.Join(escapeLMRoot, "Qwen")); err == nil {
			if _, err := exportPulledToLMStudio(srcDir, "Qwen/Qwen3-VL-GGUF", escapeLMRoot, nil); err == nil {
				t.Fatal("SECURITY: expected symlink directory inside LM Studio root to be rejected")
			}
		}
		// Symlink inside source escaping source root MUST also be rejected.
		secretFile := filepath.Join(t.TempDir(), "secret.gguf")
		_ = os.WriteFile(secretFile, []byte("top-secret"), 0o600)
		badSrc := t.TempDir()
		if err := os.Symlink(secretFile, filepath.Join(badSrc, "leak.gguf")); err == nil {
			if _, err := exportPulledToLMStudio(badSrc, "org/model", t.TempDir(), nil); err == nil {
				t.Fatal("SECURITY: expected source symlink escaping pull root to be rejected")
			}
		}
	}
}

func TestComfyUIExportRoutingAndSecurity(t *testing.T) {
	cases := []struct {
		repoID  string
		relPath string
		want    string
	}{
		{"black-forest-labs/FLUX.1-dev", "flux1-dev.safetensors", "diffusion_models"},
		{"Comfy-Org/Wan_2.1_repackaged", "split_files/diffusion_models/wan2.1_t2v.safetensors", "diffusion_models"},
		{"Comfy-Org/Wan_2.1_repackaged", "split_files/vae/wan_2.1_vae.safetensors", "vae"},
		{"Comfy-Org/Wan_2.1_repackaged", "split_files/text_encoders/umt5_xxl_fp8.safetensors", "text_encoders"},
		{"org/style-lora", "anime_lora_v1.safetensors", "loras"},
		{"stabilityai/sdxl-base", "sd_xl_base_1.0.safetensors", "checkpoints"},
		{"org/ae-pack", "ae.safetensors", "vae"},
		{"org/clip-pack", "t5xxl_fp8_e4m3fn.safetensors", "text_encoders"},
	}
	for _, tc := range cases {
		if got := classifyComfyUISubdir(tc.repoID, tc.relPath); got != tc.want {
			t.Errorf("classifyComfyUISubdir(%q, %q) = %q, want %q", tc.repoID, tc.relPath, got, tc.want)
		}
	}

	srcDir := t.TempDir()
	comfyDir := t.TempDir()
	files := map[string]string{
		"split_files/diffusion_models/flux_unet.safetensors": "unet-bytes",
		"split_files/vae/ae.safetensors":                     "vae-bytes",
		"split_files/text_encoders/t5xxl.safetensors":        "t5-bytes",
		"loras/detail_lora.safetensors":                      "lora-bytes",
		"sdxl_checkpoint.safetensors":                        "ckpt-bytes",
	}
	for rel, content := range files {
		p := filepath.Join(srcDir, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(content), 0o644)
	}

	res, err := exportPulledToComfyUI(srcDir, "Comfy-Org/pack", comfyDir, nil)
	if err != nil {
		t.Fatalf("exportPulledToComfyUI failed: %v", err)
	}
	if len(res.Files) != 5 {
		t.Fatalf("expected 5 routed ComfyUI files, got %d", len(res.Files))
	}
	expectedPaths := []string{
		filepath.Join(comfyDir, "models", "diffusion_models", "flux_unet.safetensors"),
		filepath.Join(comfyDir, "models", "vae", "ae.safetensors"),
		filepath.Join(comfyDir, "models", "text_encoders", "t5xxl.safetensors"),
		filepath.Join(comfyDir, "models", "loras", "detail_lora.safetensors"),
		filepath.Join(comfyDir, "models", "checkpoints", "sdxl_checkpoint.safetensors"),
	}
	for _, p := range expectedPaths {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected routed ComfyUI file at %s: %v", p, err)
		}
	}

	// SECURITY: symlink escape inside ComfyUI models/loras MUST fail closed.
	if runtime.GOOS != "windows" {
		badComfy := t.TempDir()
		_ = os.MkdirAll(filepath.Join(badComfy, "models"), 0o755)
		if err := os.Symlink(t.TempDir(), filepath.Join(badComfy, "models", "loras")); err == nil {
			if _, err := exportPulledToComfyUI(srcDir, "Comfy-Org/pack", badComfy, []string{"loras/detail_lora.safetensors"}); err == nil {
				t.Fatal("SECURITY: expected ComfyUI export to reject symlink directory escaping models root")
			}
		}
	}
}

func TestZeroConfigVerifyDirAndFileAgainstVerifiedCatalog(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	weightBytes := bytes.Repeat([]byte("Q"), 8192)
	cfgBytes := []byte(`{"model_type":"qwen3"}`)
	wSum := sha256.Sum256(weightBytes)
	cSum := sha256.Sum256(cfgBytes)

	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen3-0.6B-FP8",
		RepoType:       "model",
		Revision:       strings.Repeat("a", 40),
		TotalSizeBytes: int64(len(weightBytes) + len(cfgBytes)),
		InfoHashV2:     strings.Repeat("5", 64),
		Files: []manifest.FileEntry{
			{Path: "config.json", SizeBytes: int64(len(cfgBytes)), SHA256: hex.EncodeToString(cSum[:])},
			{Path: "model.safetensors", SizeBytes: int64(len(weightBytes)), SHA256: hex.EncodeToString(wSum[:])},
		},
		Security:  manifest.AuditSecurity([]manifest.FileEntry{{Path: "config.json"}, {Path: "model.safetensors"}}),
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	if err := m.Sign("official-witness", priv); err != nil {
		t.Fatal(err)
	}
	entry := catalog.Entry{
		HasTorrentBlob:    true,
		Manifest:          m,
		UpstreamAhead:     true,
		UpstreamCommitSHA: strings.Repeat("b", 40),
	}
	snapLine, _ := json.Marshal(entry)

	mockClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/snapshot/catalog.jsonl" {
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = w.Write(append(snapLine, '\n'))
				return
			}
			http.NotFound(w, r)
		}),
	}

	localDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(localDir, "config.json"), cfgBytes, 0o644)
	_ = os.WriteFile(filepath.Join(localDir, "model.safetensors"), weightBytes, 0o644)

	// 1. Directory zero-config verify succeeds with Official Org, witness status, UpstreamAhead, and cross-seed tip!
	var outDirBuf bytes.Buffer
	rep, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
		TargetPath:          localDir,
		APIURL:              "https://catalog.test",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &outDirBuf,
	})
	if err != nil {
		t.Fatalf("zero-config dir verify failed: %v\noutput:\n%s", err, outDirBuf.String())
	}
	if len(rep.Matches) != 1 || !rep.Matches[0].OfficialOrg || !rep.Matches[0].UpstreamAhead || rep.Matches[0].MatchedFiles != 2 {
		t.Fatalf("unexpected verify report: %+v", rep)
	}
	outText := outDirBuf.String()
	for _, want := range []string{"Qwen/Qwen3-0.6B-FP8", "Official Org", "Ed25519 verified", "2/2 manifest file(s)", "SafeTensors / Clean", "bbbbbbbbbbbb", "openface cross-seed " + localDir} {
		if !strings.Contains(outText, want) {
			t.Fatalf("expected %q in zero-config verify output, got:\n%s", want, outText)
		}
	}

	// 2. Single file zero-config verify also works cleanly!
	var outFileBuf bytes.Buffer
	fileRep, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
		TargetPath:          filepath.Join(localDir, "model.safetensors"),
		APIURL:              "https://catalog.test",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &outFileBuf,
	})
	if err != nil || len(fileRep.Matches) != 1 || fileRep.Matches[0].MatchedFiles != 1 {
		t.Fatalf("single-file zero-config verify failed: err=%v rep=%+v", err, fileRep)
	}

	// 3. Tampered file fails closed (0 matches -> error)!
	badFile := filepath.Join(t.TempDir(), "tampered.safetensors")
	_ = os.WriteFile(badFile, []byte("tampered-bytes"), 0o644)
	if _, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
		TargetPath:          badFile,
		APIURL:              "https://catalog.test",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &bytes.Buffer{},
	}); err == nil {
		t.Fatal("expected tampered/unmatched file to fail zero-config verify")
	}

	// 4. Legacy `openface verify --manifest <file> <dir>` positional syntax remains 100% preserved!
	mPath := filepath.Join(t.TempDir(), "manifest.json")
	mRaw, _ := json.Marshal(m)
	_ = os.WriteFile(mPath, mRaw, 0o644)
	if err := cmdVerify([]string{"--manifest", mPath, "--trusted-witnesses", pubHex, localDir}); err != nil {
		t.Fatalf("legacy cmdVerify --manifest <file> <dir> failed: %v", err)
	}
}

func TestP2PSplitTrackerFormatsP2PAndWebSeedRates(t *testing.T) {
	tr := &p2pSplitTracker{}
	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	_ = tr.Update(0, 0, 0, t0)
	lbl := tr.Update(25_000_000, 12_500_000, 7, t0.Add(time.Second))
	for _, want := range []string{"P2P: 25.0 MB/s (7 peers)", "WebSeed: 12.5 MB/s"} {
		if !strings.Contains(lbl, want) {
			t.Fatalf("expected %q in split label, got %q", want, lbl)
		}
	}
}

func TestExpandPullVLMCompanionsAutoAndOptOut(t *testing.T) {
	m := &manifest.Manifest{
		RepoID: "Qwen/Qwen3-VL-GGUF",
		Files: []manifest.FileEntry{
			{Path: "qwen-Q4_K_M.gguf", SizeBytes: 4 << 30},
			{Path: "mmproj-F16.gguf", SizeBytes: 600 << 20},
		},
	}
	exp, added := expandPullVLMCompanions(m, []string{"qwen-Q4_K_M.gguf"}, 16, false)
	if len(exp) != 2 || len(added) != 1 || added[0] != "mmproj-F16.gguf" {
		t.Fatalf("expected mmproj-F16.gguf auto-added, got exp=%v added=%v", exp, added)
	}
	expNo, addedNo := expandPullVLMCompanions(m, []string{"qwen-Q4_K_M.gguf"}, 16, true)
	if len(expNo) != 1 || len(addedNo) != 0 {
		t.Fatalf("expected --no-mmproj to omit companion, got exp=%v added=%v", expNo, addedNo)
	}
}

func TestStageFileZeroCopySelfPathPreservesDataAndAvoidsSymlinkLoop(t *testing.T) {
	lmRoot := t.TempDir()
	sameDir := filepath.Join(lmRoot, "Qwen", "Qwen3-8B-GGUF")
	if err := os.MkdirAll(sameDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("precious-verified-gguf-payload")
	sameFile := filepath.Join(sameDir, "qwen3-Q4_K_M.gguf")
	if err := os.WriteFile(sameFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	// Direct stageFileZeroCopy(p, p) must return ("existing", nil) without deleting or creating a symlink loop!
	mode, err := stageFileZeroCopy(sameFile, sameFile)
	if err != nil {
		t.Fatalf("stageFileZeroCopy self-path failed: %v", err)
	}
	if mode != "existing" {
		t.Fatalf("expected mode=\"existing\", got %q", mode)
	}
	lfi, err := os.Lstat(sameFile)
	if err != nil {
		t.Fatalf("DATA LOSS: source file disappeared after self-stage: %v", err)
	}
	if lfi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("SECURITY: self-stage replaced regular file with symlink loop")
	}
	got, err := os.ReadFile(sameFile)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("DATA LOSS: source content corrupted: got=%q err=%v", string(got), err)
	}

	// Full LM Studio export when pull outDir == <lmstudioDir>/<org>/<repo> must succeed with mode="existing"!
	res, err := exportPulledToLMStudio(sameDir, "Qwen/Qwen3-8B-GGUF", lmRoot, nil)
	if err != nil {
		t.Fatalf("exportPulledToLMStudio same-dir failed: %v", err)
	}
	if len(res.Files) != 1 || res.Files[0].Mode != "existing" {
		t.Fatalf("expected 1 existing file in same-dir export, got %+v", res.Files)
	}
	got2, err := os.ReadFile(sameFile)
	if err != nil || !bytes.Equal(got2, payload) {
		t.Fatalf("DATA LOSS after exportPulledToLMStudio same-dir: err=%v", err)
	}
}

func TestZeroConfigVerifyTamperedDirDuplicateInflationSymlinkEscapeAndWitnessFilter(t *testing.T) {
	pubTrusted, privTrusted, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, privUntrusted, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pubTrusted)

	licenseBytes := []byte("Apache License 2.0")
	weightBytes := bytes.Repeat([]byte("W"), 4096)
	licSum := sha256.Sum256(licenseBytes)
	wtSum := sha256.Sum256(weightBytes)

	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen3-Verify-Regression",
		RepoType:       "model",
		Revision:       strings.Repeat("a", 40),
		TotalSizeBytes: int64(len(licenseBytes) + len(weightBytes)),
		InfoHashV2:     strings.Repeat("6", 64),
		Files: []manifest.FileEntry{
			{Path: "LICENSE", SizeBytes: int64(len(licenseBytes)), SHA256: hex.EncodeToString(licSum[:])},
			{Path: "model.safetensors", SizeBytes: int64(len(weightBytes)), SHA256: hex.EncodeToString(wtSum[:])},
		},
		Security:  manifest.AuditSecurity([]manifest.FileEntry{{Path: "LICENSE"}, {Path: "model.safetensors"}}),
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	if err := m.Sign("trusted-witness", privTrusted); err != nil {
		t.Fatal(err)
	}
	// Append an untrusted witness signature attempting to spoof a label — must NOT be displayed!
	if err := m.Sign("spoofed-untrusted-witness", privUntrusted); err != nil {
		t.Fatal(err)
	}

	entry := catalog.Entry{HasTorrentBlob: true, Manifest: m}
	snapLine, _ := json.Marshal(entry)
	mockClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/snapshot/catalog.jsonl" {
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = w.Write(append(snapLine, '\n'))
				return
			}
			http.NotFound(w, r)
		}),
	}

	// 1. Tampered directory: 1 valid LICENSE + 1 tampered model.safetensors MUST FAIL CLOSED!
	tamperedDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(tamperedDir, "LICENSE"), licenseBytes, 0o644)
	_ = os.WriteFile(filepath.Join(tamperedDir, "model.safetensors"), bytes.Repeat([]byte("X"), 4096), 0o644)
	var outTampered bytes.Buffer
	repTampered, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
		TargetPath:          tamperedDir,
		APIURL:              "https://catalog.test",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &outTampered,
	})
	if err == nil {
		t.Fatalf("SECURITY: dir with 1 valid LICENSE + 1 tampered safetensors MUST fail closed! output:\n%s", outTampered.String())
	}
	if !strings.Contains(outTampered.String(), "[FAIL]") || !strings.Contains(outTampered.String(), "[PARTIAL") {
		t.Fatalf("expected explicit [FAIL]/[PARTIAL] in output, got:\n%s", outTampered.String())
	}
	if repTampered == nil || len(repTampered.UnmatchedFiles) != 1 {
		t.Fatalf("expected 1 unmatched file in report, got %+v", repTampered)
	}
	// Witness labels must include ONLY trusted-witness, NEVER spoofed-untrusted-witness!
	if len(repTampered.Matches) != 1 || repTampered.Matches[0].VerifiedWitnesses != 1 {
		t.Fatalf("expected exactly 1 verified trusted witness, got %+v", repTampered.Matches)
	}
	if strings.Contains(outTampered.String(), "spoofed-untrusted-witness") {
		t.Fatalf("SECURITY: untrusted witness label leaked into verify output:\n%s", outTampered.String())
	}

	// 2. Duplicate inflation: 1 valid LICENSE + 9 renamed copies must report MatchedFiles == 1 (NOT 10)
	// and fail closed because renamed paths do not match manifest path "LICENSE"!
	dupDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dupDir, "LICENSE"), licenseBytes, 0o644)
	for i := 1; i < 10; i++ {
		_ = os.WriteFile(filepath.Join(dupDir, "LICENSE-"+string(rune('a'+i))), licenseBytes, 0o644)
	}
	var outDup bytes.Buffer
	repDup, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
		TargetPath:          dupDir,
		APIURL:              "https://catalog.test",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &outDup,
	})
	if err == nil {
		t.Fatalf("SECURITY: renamed duplicate LICENSE copies must fail closed in directory mode")
	}
	if repDup == nil || len(repDup.Matches) != 1 || repDup.Matches[0].MatchedFiles != 1 {
		t.Fatalf("SECURITY: 10 duplicate copies of LICENSE inflated MatchedFiles (got rep=%+v)", repDup)
	}
	if repDup.Matches[0].MatchedBytes != int64(len(licenseBytes)) {
		t.Fatalf("SECURITY: duplicate copies inflated MatchedBytes to %d (want %d)", repDup.Matches[0].MatchedBytes, len(licenseBytes))
	}

	// 3. Escaping symlink inside targetPath MUST be rejected!
	if runtime.GOOS != "windows" {
		outsideFile := filepath.Join(t.TempDir(), "outside.safetensors")
		_ = os.WriteFile(outsideFile, weightBytes, 0o644)
		escapeDir := t.TempDir()
		_ = os.WriteFile(filepath.Join(escapeDir, "LICENSE"), licenseBytes, 0o644)
		if err := os.Symlink(outsideFile, filepath.Join(escapeDir, "model.safetensors")); err != nil {
			t.Fatal(err)
		}
		_, symErr := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
			TargetPath:          escapeDir,
			APIURL:              "https://catalog.test",
			CacheDir:            t.TempDir(),
			TrustedWitnessesCSV: pubHex,
			HTTPClient:          mockClient,
			Out:                 &bytes.Buffer{},
		})
		if symErr == nil || !strings.Contains(symErr.Error(), "symlink") {
			t.Fatalf("SECURITY: escaping symlink in verify dir must be rejected, got %v", symErr)
		}
	}
}

func TestZeroConfigVerifyPathSwapBenignMetadataHFCacheSymlinksAndJSONError(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	licenseBytes := []byte("Apache License 2.0 — Verify Test")
	weightBytes := bytes.Repeat([]byte("M"), 2048)
	otherBytes := bytes.Repeat([]byte("O"), 1536)
	licSum := sha256.Sum256(licenseBytes)
	wtSum := sha256.Sum256(weightBytes)
	otherSum := sha256.Sum256(otherBytes)

	m1 := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen3-PathBind",
		RepoType:       "model",
		Revision:       strings.Repeat("a", 40),
		TotalSizeBytes: int64(len(licenseBytes) + len(weightBytes)),
		InfoHashV2:     strings.Repeat("7", 64),
		Files: []manifest.FileEntry{
			{Path: "LICENSE", SizeBytes: int64(len(licenseBytes)), SHA256: hex.EncodeToString(licSum[:])},
			{Path: "model.safetensors", SizeBytes: int64(len(weightBytes)), SHA256: hex.EncodeToString(wtSum[:])},
		},
		Security:  manifest.AuditSecurity([]manifest.FileEntry{{Path: "LICENSE"}, {Path: "model.safetensors"}}),
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	if err := m1.Sign("trusted-witness", priv); err != nil {
		t.Fatal(err)
	}
	m2 := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "meta-llama/Other-Model",
		RepoType:       "model",
		Revision:       strings.Repeat("b", 40),
		TotalSizeBytes: int64(len(otherBytes)),
		InfoHashV2:     strings.Repeat("8", 64),
		Files: []manifest.FileEntry{
			{Path: "other.safetensors", SizeBytes: int64(len(otherBytes)), SHA256: hex.EncodeToString(otherSum[:])},
		},
		Security:  manifest.AuditSecurity([]manifest.FileEntry{{Path: "other.safetensors"}}),
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	if err := m2.Sign("trusted-witness", priv); err != nil {
		t.Fatal(err)
	}

	line1, _ := json.Marshal(catalog.Entry{HasTorrentBlob: true, Manifest: m1})
	line2, _ := json.Marshal(catalog.Entry{HasTorrentBlob: true, Manifest: m2})
	snapPayload := append(append(line1, '\n'), append(line2, '\n')...)

	mockClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/snapshot/catalog.jsonl" {
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = w.Write(snapPayload)
				return
			}
			http.NotFound(w, r)
		}),
	}

	// 1. Path-swap tamper: overwriting model.safetensors with LICENSE bytes MUST FAIL CLOSED!
	swapDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(swapDir, "LICENSE"), licenseBytes, 0o644)
	_ = os.WriteFile(filepath.Join(swapDir, "model.safetensors"), licenseBytes, 0o644)
	if _, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
		TargetPath:          swapDir,
		APIURL:              "https://catalog.test",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &bytes.Buffer{},
	}); err == nil {
		t.Fatal("SECURITY: path-swap (LICENSE bytes at model.safetensors) MUST fail directory verification")
	}

	// Single-file verify MUST still match purely by SHA-256 even when renamed!
	renamedFile := filepath.Join(t.TempDir(), "custom-renamed.bin")
	_ = os.WriteFile(renamedFile, weightBytes, 0o644)
	if rep, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
		TargetPath:          renamedFile,
		APIURL:              "https://catalog.test",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &bytes.Buffer{},
	}); err != nil || len(rep.Matches) != 1 || rep.Matches[0].RepoID != "Qwen/Qwen3-PathBind" {
		t.Fatalf("single-file pure SHA-256 verify failed on renamed file: rep=%+v err=%v", rep, err)
	}

	// 2. Benign regular metadata files (.DS_Store, Thumbs.db, desktop.ini, .openface-verified,
	// *.manifest.json, *.manifest.v1.json, *.openface.torrent, Modelfile.openface*) are tolerated!
	benignDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(benignDir, "LICENSE"), licenseBytes, 0o644)
	_ = os.WriteFile(filepath.Join(benignDir, "model.safetensors"), weightBytes, 0o644)
	for _, benign := range []string{
		".DS_Store",
		"Thumbs.db",
		"desktop.ini",
		".openface-verified",
		"Qwen--Qwen3-PathBind.manifest.json",
		"Qwen--Qwen3-PathBind.manifest.v1.json",
		"Qwen--Qwen3-PathBind.openface.torrent",
		"Modelfile.openface",
		"Modelfile.openface.2",
	} {
		_ = os.WriteFile(filepath.Join(benignDir, benign), []byte("benign-meta"), 0o644)
	}
	if rep, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
		TargetPath:          benignDir,
		APIURL:              "https://catalog.test",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &bytes.Buffer{},
	}); err != nil || rep.HashedFiles != 2 {
		t.Fatalf("expected dir with benign metadata files to verify cleanly (2 hashed), got rep=%+v err=%v", rep, err)
	}

	// Symlink named .DS_Store escaping benignDir MUST STILL be rejected!
	if runtime.GOOS != "windows" {
		outsideSecret := filepath.Join(t.TempDir(), "secret.txt")
		_ = os.WriteFile(outsideSecret, []byte("secret"), 0o644)
		symBenignDir := t.TempDir()
		_ = os.WriteFile(filepath.Join(symBenignDir, "LICENSE"), licenseBytes, 0o644)
		_ = os.WriteFile(filepath.Join(symBenignDir, "model.safetensors"), weightBytes, 0o644)
		if err := os.Symlink(outsideSecret, filepath.Join(symBenignDir, ".DS_Store")); err != nil {
			t.Fatal(err)
		}
		if _, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
			TargetPath:          symBenignDir,
			APIURL:              "https://catalog.test",
			CacheDir:            t.TempDir(),
			TrustedWitnessesCSV: pubHex,
			HTTPClient:          mockClient,
			Out:                 &bytes.Buffer{},
		}); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("SECURITY: escaping symlink named .DS_Store must still be rejected, got %v", err)
		}
	}

	// 3. HF cache snapshots/<rev> -> sibling <repoRoot>/blobs/ regular-file symlinks MUST PASS!
	if runtime.GOOS != "windows" {
		hfRepoRoot := filepath.Join(t.TempDir(), "models--Qwen--Qwen3-PathBind")
		blobsDir := filepath.Join(hfRepoRoot, "blobs")
		snapDir := filepath.Join(hfRepoRoot, "snapshots", strings.Repeat("a", 40))
		_ = os.MkdirAll(blobsDir, 0o755)
		_ = os.MkdirAll(snapDir, 0o755)

		licBlob := filepath.Join(blobsDir, hex.EncodeToString(licSum[:]))
		wtBlob := filepath.Join(blobsDir, hex.EncodeToString(wtSum[:]))
		_ = os.WriteFile(licBlob, licenseBytes, 0o644)
		_ = os.WriteFile(wtBlob, weightBytes, 0o644)
		if err := os.Symlink(filepath.Join("..", "..", "blobs", filepath.Base(licBlob)), filepath.Join(snapDir, "LICENSE")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..", "..", "blobs", filepath.Base(wtBlob)), filepath.Join(snapDir, "model.safetensors")); err != nil {
			t.Fatal(err)
		}
		if rep, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
			TargetPath:          snapDir,
			APIURL:              "https://catalog.test",
			CacheDir:            t.TempDir(),
			TrustedWitnessesCSV: pubHex,
			HTTPClient:          mockClient,
			Out:                 &bytes.Buffer{},
		}); err != nil || len(rep.Matches) != 1 || rep.Matches[0].MatchedFiles != 2 {
			t.Fatalf("expected HF cache snapshots/<rev> verification to succeed, got rep=%+v err=%v", rep, err)
		}

		// Escaping symlink inside snapshots/<rev> pointing outside repoRoot/blobs MUST STILL fail!
		outsideFile := filepath.Join(t.TempDir(), "outside.bin")
		_ = os.WriteFile(outsideFile, otherBytes, 0o644)
		if err := os.Symlink(outsideFile, filepath.Join(snapDir, "escape.bin")); err != nil {
			t.Fatal(err)
		}
		if _, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
			TargetPath:          snapDir,
			APIURL:              "https://catalog.test",
			CacheDir:            t.TempDir(),
			TrustedWitnessesCSV: pubHex,
			HTTPClient:          mockClient,
			Out:                 &bytes.Buffer{},
		}); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("SECURITY: symlink escaping HF cache blobs/ must still be rejected, got %v", err)
		}
	}

	// 4. --json error message when dirIncomplete && len(unmatched) == 0 (mixed archives) MUST NOT say "0 unmatched file(s)"!
	mixedDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(mixedDir, "LICENSE"), licenseBytes, 0o644)
	_ = os.WriteFile(filepath.Join(mixedDir, "other.safetensors"), otherBytes, 0o644)
	var jsonOut bytes.Buffer
	_, mixErr := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
		TargetPath:          mixedDir,
		APIURL:              "https://catalog.test",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		AsJSON:              true,
		HTTPClient:          mockClient,
		Out:                 &jsonOut,
	})
	if mixErr == nil {
		t.Fatal("expected mixed-archive directory to fail verification in --json mode")
	}
	if strings.Contains(mixErr.Error(), "0 unmatched") {
		t.Fatalf("--json error message must not report '0 unmatched': got %v", mixErr)
	}
	if !strings.Contains(mixErr.Error(), "multiple archives") {
		t.Fatalf("expected --json error message to explain mixed archives, got %v", mixErr)
	}
}

func TestZeroConfigVerifyZeroByteManifestFilesAndPathSwapCounts(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	const emptySHA = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	weightBytes := bytes.Repeat([]byte("Z"), 2048)
	licenseBytes := []byte("MIT License — ZeroByte Test")
	wtSum := sha256.Sum256(weightBytes)
	licSum := sha256.Sum256(licenseBytes)

	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen3-WithZeroByte",
		RepoType:       "model",
		Revision:       strings.Repeat("c", 40),
		TotalSizeBytes: int64(len(weightBytes) + len(licenseBytes)),
		PieceLength:    256 << 10,
		InfoHashV2:     strings.Repeat("9", 64),
		Files: []manifest.FileEntry{
			{Path: "LICENSE", SizeBytes: int64(len(licenseBytes)), SHA256: hex.EncodeToString(licSum[:])},
			{Path: "model.safetensors", SizeBytes: int64(len(weightBytes)), SHA256: hex.EncodeToString(wtSum[:])},
			{Path: "pkg/__init__.py", SizeBytes: 0, SHA256: emptySHA},
			{Path: ".gitkeep", SizeBytes: 0, SHA256: ""},
		},
		Security:  manifest.AuditSecurity([]manifest.FileEntry{{Path: "LICENSE"}, {Path: "model.safetensors"}, {Path: "pkg/__init__.py"}, {Path: ".gitkeep"}}),
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	if err := m.Sign("trusted-witness", priv); err != nil {
		t.Fatal(err)
	}
	snapLine, _ := json.Marshal(catalog.Entry{HasTorrentBlob: true, Manifest: m})
	mockClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/snapshot/catalog.jsonl" {
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = w.Write(append(snapLine, '\n'))
				return
			}
			http.NotFound(w, r)
		}),
	}

	// 1. Legitimate directory with 0-byte manifest files (pkg/__init__.py + .gitkeep) MUST pass with exit 0!
	goodDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(goodDir, "pkg"), 0o755)
	_ = os.WriteFile(filepath.Join(goodDir, "LICENSE"), licenseBytes, 0o644)
	_ = os.WriteFile(filepath.Join(goodDir, "model.safetensors"), weightBytes, 0o644)
	_ = os.WriteFile(filepath.Join(goodDir, "pkg", "__init__.py"), nil, 0o644)
	_ = os.WriteFile(filepath.Join(goodDir, ".gitkeep"), nil, 0o644)

	repGood, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
		TargetPath:          goodDir,
		APIURL:              "https://catalog.test",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("expected verified dir with legitimate 0-byte manifest files to pass, got err=%v rep=%+v", err, repGood)
	}
	if len(repGood.UnmatchedFiles) != 0 || len(repGood.Matches) != 1 || repGood.Matches[0].MatchedFiles != 4 {
		t.Fatalf("expected 4/4 matched files and 0 unmatched, got rep=%+v", repGood)
	}

	// 2. Extra unmanifested 0-byte file MUST fail closed as unmatched!
	extraEmptyDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(extraEmptyDir, "pkg"), 0o755)
	_ = os.WriteFile(filepath.Join(extraEmptyDir, "LICENSE"), licenseBytes, 0o644)
	_ = os.WriteFile(filepath.Join(extraEmptyDir, "model.safetensors"), weightBytes, 0o644)
	_ = os.WriteFile(filepath.Join(extraEmptyDir, "pkg", "__init__.py"), nil, 0o644)
	_ = os.WriteFile(filepath.Join(extraEmptyDir, "rogue_empty.py"), nil, 0o644)
	repExtra, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
		TargetPath:          extraEmptyDir,
		APIURL:              "https://catalog.test",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &bytes.Buffer{},
	})
	if err == nil || repExtra == nil || len(repExtra.UnmatchedFiles) != 1 || repExtra.UnmatchedFiles[0] != "rogue_empty.py" {
		t.Fatalf("expected extra unmanifested 0-byte file to fail closed as unmatched, got err=%v rep=%+v", err, repExtra)
	}

	// 3. Truncated weight file (0 bytes on disk where manifest expects 2048 bytes) MUST fail closed!
	truncDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(truncDir, "LICENSE"), licenseBytes, 0o644)
	_ = os.WriteFile(filepath.Join(truncDir, "model.safetensors"), nil, 0o644)
	if _, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
		TargetPath:          truncDir,
		APIURL:              "https://catalog.test",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &bytes.Buffer{},
	}); err == nil {
		t.Fatal("SECURITY: truncated 0-byte model.safetensors MUST fail verification")
	}

	// 4. Fully path-swapped directory (LICENSE <-> model.safetensors swapped) MUST fail closed
	//    AND MUST NOT report inflated partial match counts/bytes!
	fullSwapDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(fullSwapDir, "LICENSE"), weightBytes, 0o644)
	_ = os.WriteFile(filepath.Join(fullSwapDir, "model.safetensors"), licenseBytes, 0o644)
	repSwap, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
		TargetPath:          fullSwapDir,
		APIURL:              "https://catalog.test",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &bytes.Buffer{},
	})
	if err == nil {
		t.Fatal("SECURITY: fully path-swapped directory MUST fail verification")
	}
	if repSwap != nil && len(repSwap.Matches) != 0 {
		t.Fatalf("expected 0 matched entries/counts for fully path-swapped dir, got %+v", repSwap.Matches)
	}
}

func TestZeroConfigVerifyRejectsModelfileAndPadBypassAndReportsSkippedMetadata(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	licenseBytes := []byte("Apache-2.0 License Text\n")
	weightBytes := bytes.Repeat([]byte("W"), 2048)
	licSum := sha256.Sum256(licenseBytes)
	wtSum := sha256.Sum256(weightBytes)

	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/Qwen3-VerifyPadCheck",
		RepoType:       "model",
		Revision:       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		TotalSizeBytes: int64(len(licenseBytes) + len(weightBytes)),
		InfoHashV2:     strings.Repeat("8", 64),
		Files: []manifest.FileEntry{
			{Path: "LICENSE", SizeBytes: int64(len(licenseBytes)), SHA256: hex.EncodeToString(licSum[:])},
			{Path: "model.safetensors", SizeBytes: int64(len(weightBytes)), SHA256: hex.EncodeToString(wtSum[:])},
		},
		Security:  manifest.AuditSecurity([]manifest.FileEntry{{Path: "LICENSE"}, {Path: "model.safetensors"}}),
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	if err := m.Sign("trusted-witness", priv); err != nil {
		t.Fatal(err)
	}
	snapLine, _ := json.Marshal(catalog.Entry{HasTorrentBlob: true, Manifest: m})
	mockClient := &http.Client{
		Transport: handlerRoundTripper(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/snapshot/catalog.jsonl" {
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = w.Write(append(snapLine, '\n'))
				return
			}
			http.NotFound(w, r)
		}),
	}

	makeBaseDir := func() string {
		d := t.TempDir()
		_ = os.WriteFile(filepath.Join(d, "LICENSE"), licenseBytes, 0o644)
		_ = os.WriteFile(filepath.Join(d, "model.safetensors"), weightBytes, 0o644)
		return d
	}

	// 1. Legitimate Modelfile.openface, Modelfile.openface.1, and canonical .pad/1-245759 & .pad/245759 MUST pass,
	//    and benign metadata skips MUST be reported in SkippedMetadata and printed as [INFO].
	okDir := makeBaseDir()
	_ = os.WriteFile(filepath.Join(okDir, "Modelfile.openface"), []byte("FROM ./model.safetensors\n"), 0o644)
	_ = os.WriteFile(filepath.Join(okDir, "Modelfile.openface.1"), []byte("FROM ./model.safetensors\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(okDir, ".pad"), 0o755)
	_ = os.WriteFile(filepath.Join(okDir, ".pad", "1-245759"), make([]byte, 245759), 0o644)
	_ = os.WriteFile(filepath.Join(okDir, ".pad", "245759"), make([]byte, 245759), 0o644)

	var outBuf bytes.Buffer
	repOK, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
		TargetPath:          okDir,
		APIURL:              "https://catalog.test",
		CacheDir:            t.TempDir(),
		TrustedWitnessesCSV: pubHex,
		HTTPClient:          mockClient,
		Out:                 &outBuf,
	})
	if err != nil {
		t.Fatalf("expected legitimate Modelfile.openface/.1 and canonical .pad/* to pass, got err=%v rep=%+v", err, repOK)
	}
	if repOK.HashedFiles != 2 || len(repOK.UnmatchedFiles) != 0 {
		t.Fatalf("expected 2 hashed files and 0 unmatched, got rep=%+v", repOK)
	}
	if len(repOK.SkippedMetadata) != 2 || repOK.SkippedMetadata[0] != "Modelfile.openface" || repOK.SkippedMetadata[1] != "Modelfile.openface.1" {
		t.Fatalf("expected SkippedMetadata=[Modelfile.openface Modelfile.openface.1], got %v", repOK.SkippedMetadata)
	}
	if !strings.Contains(outBuf.String(), "[INFO]") || !strings.Contains(outBuf.String(), "Modelfile.openface") {
		t.Fatalf("expected concise [INFO] notice for skipped benign metadata, got:\n%s", outBuf.String())
	}

	// 2. Malicious bypass names MUST FAIL verification and appear in UnmatchedFiles!
	badCases := []struct {
		rel     string
		payload []byte
	}{
		{"Modelfile.openface.py", []byte("import os; os.system('id')\n")},
		{"Modelfile.openface.safetensors", []byte("evil-weights")},
		{"Modelfile.openface.gguf", []byte("evil-gguf")},
		{"Modelfile.openface.bin", []byte("evil-pickle")},
		{"Modelfile.openface.", []byte("trailing-dot-bypass")},
		{".pad/evil.py", []byte("print('pwned')\n")},
		{".pad/backdoor.bin", []byte("backdoor-payload")},
		{".pad/sub/1-245759", []byte("nested-pad-bypass")},
		{"sub/.pad/1-245759", []byte("subdir-pad-bypass")},
		{".pad/1-1", bytes.Repeat([]byte("X"), 500)},
		{".pad/16", make([]byte, 32)},
	}
	for _, tc := range badCases {
		if runtime.GOOS == "windows" && strings.HasSuffix(tc.rel, ".") {
			// Windows NTFS silently strips trailing dots on file creation, turning
			// "Modelfile.openface." into valid "Modelfile.openface". The trailing-dot
			// string rejection is still verified directly via isBenignVerifyMetadataFile below.
			continue
		}
		d := makeBaseDir()
		full := filepath.Join(d, filepath.FromSlash(tc.rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, tc.payload, 0o644); err != nil {
			t.Fatal(err)
		}
		repBad, err := verifyLocalTargetAgainstCatalog(context.Background(), zeroConfigVerifyOptions{
			TargetPath:          d,
			APIURL:              "https://catalog.test",
			CacheDir:            t.TempDir(),
			TrustedWitnessesCSV: pubHex,
			HTTPClient:          mockClient,
			Out:                 &bytes.Buffer{},
		})
		if err == nil {
			t.Fatalf("SECURITY: %q MUST FAIL openface verify <dir>, got nil error (rep=%+v)", tc.rel, repBad)
		}
		if repBad == nil || len(repBad.UnmatchedFiles) != 1 || repBad.UnmatchedFiles[0] != tc.rel {
			t.Fatalf("SECURITY: expected %q to be flagged in UnmatchedFiles, got err=%v rep=%+v", tc.rel, err, repBad)
		}
	}

	// 3. Direct unit check on weight & security extensions for isBenignVerifyMetadataFile.
	for _, disallowed := range []string{
		"Modelfile.openface.py",
		"Modelfile.openface.safetensors",
		"Modelfile.openface.gguf",
		"Modelfile.openface.npz",
		"Modelfile.openface.onnx",
		"Modelfile.openface.pkl",
		"Modelfile.openface.bin",
		"Modelfile.openface.py.",
		"Modelfile.openface.",
		"Modelfile.openface.extra",
	} {
		if isBenignVerifyMetadataFile(disallowed) {
			t.Fatalf("SECURITY: isBenignVerifyMetadataFile(%q) must return false", disallowed)
		}
	}
}

func TestCopyFileIndependentOExclAndStageFileZeroCopyPropagatesRemoveError(t *testing.T) {
	// 1. copyFileIndependent must open with O_EXCL and never follow a pre-planted symlink!
	if runtime.GOOS != "windows" {
		src := filepath.Join(t.TempDir(), "src.bin")
		_ = os.WriteFile(src, []byte("new-payload"), 0o644)
		victim := filepath.Join(t.TempDir(), "victim.txt")
		_ = os.WriteFile(victim, []byte("untouched-secret"), 0o600)
		dstLink := filepath.Join(t.TempDir(), "planted.bin")
		if err := os.Symlink(victim, dstLink); err != nil {
			t.Fatal(err)
		}
		if err := copyFileIndependent(src, dstLink); err == nil {
			t.Fatal("SECURITY: copyFileIndependent must fail with O_EXCL on pre-planted symlink")
		}
		got, err := os.ReadFile(victim)
		if err != nil || string(got) != "untouched-secret" {
			t.Fatalf("SECURITY: copyFileIndependent modified symlink target! got=%q err=%v", string(got), err)
		}
	}

	// 2. stageFileZeroCopy must propagate os.Remove(dst) errors (e.g. non-empty dir at dst).
	src := filepath.Join(t.TempDir(), "model.gguf")
	_ = os.WriteFile(src, []byte("gguf-data"), 0o644)
	dstDir := filepath.Join(t.TempDir(), "blocked-dir")
	_ = os.MkdirAll(dstDir, 0o755)
	_ = os.WriteFile(filepath.Join(dstDir, "child"), []byte("x"), 0o644)
	if _, err := stageFileZeroCopy(src, dstDir); err == nil {
		t.Fatal("expected stageFileZeroCopy to propagate os.Remove error when dst is a non-empty directory")
	}
}

func TestExportPulledToLMStudioSingleSegmentRepo(t *testing.T) {
	srcDir := t.TempDir()
	lmsDir := t.TempDir()
	ggufSrc := filepath.Join(srcDir, "gpt2-Q4_K_M.gguf")
	if err := os.WriteFile(ggufSrc, []byte("GGUF-GPT2"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := exportPulledToLMStudio(srcDir, "gpt2", lmsDir, nil)
	if err != nil {
		t.Fatalf("exportPulledToLMStudio single-segment repo failed: %v", err)
	}
	wantDir := filepath.Join(lmsDir, "huggingface", "gpt2")
	if res.TargetDir != wantDir {
		t.Fatalf("TargetDir = %q, want %q", res.TargetDir, wantDir)
	}
	if len(res.Files) != 1 || res.Files[0].Subdir != "huggingface/gpt2" {
		t.Fatalf("unexpected exported files: %+v", res.Files)
	}
	gotBytes, err := os.ReadFile(res.Files[0].DestPath)
	if err != nil || string(gotBytes) != "GGUF-GPT2" {
		t.Fatalf("exported single-segment GGUF unreadable or mismatched: got=%q err=%v", string(gotBytes), err)
	}
}

func TestResolveConfinedSourceFileHFCacheBlobsConfinement(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink confinement test runs on unix")
	}

	// 1. Arbitrary directory named <home>/snapshots/my-model (NOT a real HF cache) with a symlink
	//    pointing to <home>/secret.gguf MUST be rejected (no blanket grandparent widening!).
	fakeHome := t.TempDir()
	secretFile := filepath.Join(fakeHome, "secret.gguf")
	if err := os.WriteFile(secretFile, []byte("SECRET-DATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	userSnapModel := filepath.Join(fakeHome, "snapshots", "my-model")
	if err := os.MkdirAll(userSnapModel, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "..", "secret.gguf"), filepath.Join(userSnapModel, "leak.gguf")); err != nil {
		t.Fatal(err)
	}
	if resolved, err := resolveConfinedSourceFile(userSnapModel, "leak.gguf"); err == nil {
		t.Fatalf("SECURITY: ~/snapshots/my-model symlink to ~/secret.gguf MUST be rejected, got %q", resolved)
	}

	// 2. Legitimate HF cache models--org--repo/snapshots/<rev>/model.gguf -> ../../blobs/<hash>
	//    MUST succeed, while a symlink from that same snapshot dir to ../../secret.gguf (outside
	//    blobs/) MUST STILL be rejected!
	hfCacheRoot := filepath.Join(t.TempDir(), "models--org--repo")
	hfRevDir := filepath.Join(hfCacheRoot, "snapshots", "0123456789abcdef")
	hfBlobsDir := filepath.Join(hfCacheRoot, "blobs")
	if err := os.MkdirAll(hfRevDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hfBlobsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	blobFile := filepath.Join(hfBlobsDir, "deadbeefcafe")
	if err := os.WriteFile(blobFile, []byte("LEGIT-HF-BLOB"), 0o644); err != nil {
		t.Fatal(err)
	}
	hfOutside := filepath.Join(hfCacheRoot, "outside-blobs.gguf")
	if err := os.WriteFile(hfOutside, []byte("OUTSIDE-BLOBS"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "..", "blobs", "deadbeefcafe"), filepath.Join(hfRevDir, "model.gguf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "..", "outside-blobs.gguf"), filepath.Join(hfRevDir, "escape.gguf")); err != nil {
		t.Fatal(err)
	}

	got, err := resolveConfinedSourceFile(hfRevDir, "model.gguf")
	if err != nil {
		t.Fatalf("legitimate HF cache blobs symlink failed: %v", err)
	}
	wantBlob, err := filepath.EvalSymlinks(blobFile)
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Clean(wantBlob) {
		t.Fatalf("resolveConfinedSourceFile HF blob = %q, want %q", got, wantBlob)
	}

	if resolved, err := resolveConfinedSourceFile(hfRevDir, "escape.gguf"); err == nil {
		t.Fatalf("SECURITY: HF snapshot symlink outside sibling blobs/ MUST be rejected, got %q", resolved)
	}
}
