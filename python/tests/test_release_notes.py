import importlib.util
import re
import tempfile
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[2]
SCRIPT_PATH = REPO_ROOT / "scripts" / "extract_release_notes.py"

spec = importlib.util.spec_from_file_location("extract_release_notes", SCRIPT_PATH)
assert spec is not None and spec.loader is not None
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)


class TestExtractReleaseNotes(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        cls.changelog = (REPO_ROOT / "CHANGELOG.md").read_text(encoding="utf-8")

    def test_current_cli_version_has_changelog_entry(self) -> None:
        main_go = (REPO_ROOT / "cmd" / "openface" / "main.go").read_text(encoding="utf-8")
        m = re.search(r'(?:var|const)\s+version\s*=\s*"([^"]+)"', main_go)
        self.assertIsNotNone(m, "could not locate version constant in cmd/openface/main.go")
        tag = f"v{m.group(1)}"
        title, notes = mod.render_release_notes(self.changelog, tag, prev_tag="v0.4.5")
        self.assertIn(tag, title)
        self.assertIn("## " + tag, notes)
        self.assertIn("openface update", notes)
        self.assertIn("SHA256SUMS.txt.sig", notes)
        self.assertIn(f"compare/v0.4.5...{tag}", notes)

    def test_exact_and_grouped_historical_tags_extract_cleanly(self) -> None:
        for tag in [
            "v0.4.6", "v0.4.5", "v0.4.4", "v0.4.3", "v0.4.2", "v0.4.1", "v0.4.0",
            "v0.3.7", "v0.3.6", "v0.3.5", "v0.3.4", "v0.3.3", "v0.3.2", "v0.3.0",
            "v0.2.9", "v0.2.8", "v0.2.7", "v0.2.6",
            "v0.2.5", "v0.2.3", "v0.2.2", "v0.2.1", "v0.2.0",
            "v0.1.0",
        ]:
            title, notes = mod.render_release_notes(self.changelog, tag)
            self.assertTrue(title.startswith(f"OpenFace {tag}"), f"bad title for {tag}: {title}")
            self.assertGreater(len(notes), 200, f"notes unexpectedly short for {tag}")

    def test_rewrites_relative_doc_links_to_tag_blob_urls(self) -> None:
        _, notes = mod.render_release_notes(self.changelog, "v0.4.3")
        self.assertIn(
            "https://github.com/openface-ai/openface/blob/v0.4.3/docs/become-a-witness.md",
            notes,
        )

    def test_missing_or_invalid_tag_fails_closed(self) -> None:
        with self.assertRaises(LookupError):
            mod.render_release_notes(self.changelog, "v9.9.9")
        with self.assertRaises(ValueError):
            mod.render_release_notes(self.changelog, "not-a-tag")

    def test_cli_writes_notes_and_title_files(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            out_md = Path(td) / "RELEASE_NOTES.md"
            out_title = Path(td) / "RELEASE_TITLE.txt"
            rc = mod.main([
                "--tag", "v0.4.6",
                "--changelog", str(REPO_ROOT / "CHANGELOG.md"),
                "--prev-tag", "v0.4.5",
                "--out", str(out_md),
                "--title-out", str(out_title),
            ])
            self.assertEqual(rc, 0)
            self.assertIn("openface run --seed", out_md.read_text(encoding="utf-8"))
            self.assertTrue(out_title.read_text(encoding="utf-8").strip().startswith("OpenFace v0.4.6"))


if __name__ == "__main__":
    unittest.main()
