package torrentpack

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestShouldExcludePathNormalizesBackslashesAndLeadingSlashes(t *testing.T) {
	excluded := []string{
		`.pad\123`,
		`/.pad/123`,
		`\.pad\1-123`,
		`/.pad`,
		`.git\config`,
		`/.git/HEAD`,
		`.huggingface\meta`,
		`/.no_exist/x`,
		`sub\.DS_Store`,
		`sub\Thumbs.db`,
		`sub\weights.bin.part`,
		`sub\file.tmp`,
	}
	for _, p := range excluded {
		if !ShouldExcludePath(p) {
			t.Errorf("SECURITY: ShouldExcludePath(%q) = false, want true", p)
		}
		if !ShouldExcludePathForProfile(PackProfileV1, p) {
			t.Errorf("SECURITY: ShouldExcludePathForProfile(v1.0, %q) = false, want true", p)
		}
		if !ShouldExcludePathForProfile(PackProfileV1_1, p) {
			t.Errorf("SECURITY: ShouldExcludePathForProfile(v1.1, %q) = false, want true", p)
		}
	}

	for _, allowed := range []string{"model.safetensors", "sub/weights.safetensors", `sub\weights.safetensors`} {
		if ShouldExcludePath(allowed) {
			t.Errorf("ShouldExcludePath(%q) = true, want false", allowed)
		}
	}
}

func TestVerifyPackingPyRejectsBackslashPathsAndUnsafeInfoName(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available in PATH")
	}
	specDir := filepath.Join("..", "..", "spec")
	script := `
import sys
sys.path.insert(0, sys.argv[1])
import verify_packing as vp

# 1. pack_vector must reject backslashes and NULs in file paths.
for bad_path in [r".pad\123", r"sub\weights.bin", "a\x00b"]:
    try:
        vp.pack_vector({"name": "ok-name", "profile": "1.1", "files": [{"path": bad_path, "content_utf8": "hi"}]})
    except ValueError:
        pass
    else:
        raise AssertionError(f"pack_vector accepted unsafe path {bad_path!r}")

# 2. verify_torrent_bytes must reject unsafe info.name (/, \, \x00, ., .., whitespace-only).
good = vp.pack_vector({"name": "safe-name", "profile": "1.1", "files": [{"path": "a.txt", "content_utf8": "hello"}]})
root, _ = vp.bdecode_torrent(good["torrent_bytes"])
for bad_name in [b"a/b", b"a\\b", b"a\x00b", b".", b"..", b"   "]:
    bad_info = dict(root[b"info"])
    bad_info[b"name"] = bad_name
    bad_root = dict(root)
    bad_root[b"info"] = bad_info
    bad_bytes = vp.bencode(bad_root)
    try:
        vp.verify_torrent_bytes(bad_bytes, "bad-name-test", profile="1.1")
    except ValueError:
        pass
    else:
        raise AssertionError(f"verify_torrent_bytes accepted unsafe info.name {bad_name!r}")

print("OK")
`
	cmd := exec.Command(py, "-c", script, specDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("verify_packing.py regression check failed: %v\noutput:\n%s", err, string(out))
	}
}
