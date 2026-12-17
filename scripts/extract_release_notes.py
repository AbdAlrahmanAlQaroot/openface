#!/usr/bin/env python3
"""Extract tag-specific GitHub Release notes from CHANGELOG.md.

Zero external dependencies; supports exact headings (`## [v0.4.6] — ...`)
as well as grouped range headings (`## [v0.2.6 – v0.2.9] — ...`).
"""
from __future__ import annotations

import argparse
import re
import sys
from pathlib import Path

TAG_RE = re.compile(r"^v(\d+)\.(\d+)\.(\d+)(?:-[0-9A-Za-z.-]+)?$")
HEADING_RE = re.compile(r"^##\s+\[([^\]]+)\](?:\s*[—–-]\s*(.+))?\s*$")
RANGE_RE = re.compile(r"^v?(\d+\.\d+\.\d+)\s*[–—-]\s*v?(\d+\.\d+\.\d+)$")
SINGLE_RE = re.compile(r"^v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)$")
REL_LINK_RE = re.compile(r"\]\(((?!https?://|mailto:|#)[^)\s]+)\)")


def parse_semver_core(ver: str) -> tuple[int, int, int] | None:
    s = ver.strip()
    if s.startswith(("v", "V")):
        s = s[1:]
    s = s.split("-", 1)[0].split("+", 1)[0]
    parts = s.split(".")
    if len(parts) != 3 or not all(p.isdigit() for p in parts):
        return None
    return (int(parts[0]), int(parts[1]), int(parts[2]))


def heading_matches_tag(spec: str, tag: str) -> bool:
    norm_tag = tag.strip().lstrip("vV")
    norm_spec = spec.strip()

    m_single = SINGLE_RE.match(norm_spec)
    if m_single:
        return m_single.group(1) == norm_tag

    m_range = RANGE_RE.match(norm_spec)
    if m_range:
        lo = parse_semver_core(m_range.group(1))
        hi = parse_semver_core(m_range.group(2))
        cur = parse_semver_core(norm_tag)
        if lo is not None and hi is not None and cur is not None:
            return lo <= cur <= hi
    return False


def extract_section(changelog_text: str, tag: str) -> tuple[str, str] | None:
    """Return (subtitle, body_markdown) for tag, or None if not found."""
    lines = changelog_text.splitlines()
    found_idx = -1
    subtitle = ""
    for i, line in enumerate(lines):
        m = HEADING_RE.match(line.strip())
        if not m:
            continue
        if heading_matches_tag(m.group(1), tag):
            found_idx = i
            subtitle = (m.group(2) or "").strip()
            break
    if found_idx < 0:
        return None

    body_lines: list[str] = []
    for line in lines[found_idx + 1 :]:
        if line.startswith("## "):
            break
        body_lines.append(line)

    # Strip leading/trailing blank lines and trailing horizontal rules (`---`)
    while body_lines and not body_lines[0].strip():
        body_lines.pop(0)
    while body_lines and (not body_lines[-1].strip() or body_lines[-1].strip() == "---"):
        body_lines.pop()

    body = "\n".join(body_lines).strip()
    if not body:
        return None
    return (subtitle, body)


def rewrite_relative_links(markdown: str, repo: str, tag: str) -> str:
    def _repl(match: re.Match[str]) -> str:
        rel = match.group(1).lstrip("./")
        return f"](https://github.com/{repo}/blob/{tag}/{rel})"

    return REL_LINK_RE.sub(_repl, markdown)


def format_release_title(tag: str, subtitle: str) -> str:
    if not subtitle:
        return f"OpenFace {tag}"
    # Keep title concise: trim parenthetical sub-lists if very long
    short = subtitle
    if len(short) > 88 and "(" in short:
        prefix = short.split("(", 1)[0].strip()
        if prefix:
            short = prefix
    if len(short) > 96:
        short = short[:93].rstrip() + "..."
    return f"OpenFace {tag} — {short}"


def render_release_notes(
    changelog_text: str,
    tag: str,
    repo: str = "openface-ai/openface",
    prev_tag: str = "",
) -> tuple[str, str]:
    if not TAG_RE.match(tag):
        raise ValueError(f"Invalid release tag {tag!r}; expected vX.Y.Z")
    sec = extract_section(changelog_text, tag)
    if sec is None:
        raise LookupError(f"No CHANGELOG.md entry found for tag {tag}")

    subtitle, body = sec
    body = rewrite_relative_links(body, repo, tag)
    title = format_release_title(tag, subtitle)

    header = f"## {tag}" + (f" — {subtitle}" if subtitle else "")
    sections = [
        header,
        body,
        "---",
        "### Install or Upgrade\n\n"
        "```bash\n"
        "# Upgrade existing CLI (Ed25519-verified against SHA256SUMS.txt.sig)\n"
        "openface update\n\n"
        "# Fresh install (macOS / Linux)\n"
        "curl -fsSL https://openface.co/install.sh | sh\n\n"
        "# Fresh install (Windows PowerShell)\n"
        "irm https://openface.co/install.ps1 | iex\n\n"
        "# Python wheels & huggingface_hub auto-hook\n"
        "pip install -U openface-ai\n"
        "```",
        "### Verification & Integrity\n"
        "Every binary and package manifest is listed in `SHA256SUMS.txt`, tag-bound Ed25519-signed in "
        "`SHA256SUMS.txt.sig` (pinned key `73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a`), "
        "and attested with GitHub SLSA Build Provenance.",
    ]
    if prev_tag and TAG_RE.match(prev_tag) and prev_tag != tag:
        sections.append(
            f"**Full Changelog:** https://github.com/{repo}/compare/{prev_tag}...{tag}"
        )
    else:
        sections.append(
            f"**Full Changelog:** https://github.com/{repo}/blob/{tag}/CHANGELOG.md"
        )

    return title, "\n\n".join(sections) + "\n"


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description="Extract GitHub Release notes from CHANGELOG.md")
    ap.add_argument("--tag", required=True, help="Release tag (e.g. v0.4.6)")
    ap.add_argument("--changelog", default="CHANGELOG.md", help="Path to CHANGELOG.md")
    ap.add_argument("--repo", default="openface-ai/openface", help="GitHub owner/repo")
    ap.add_argument("--prev-tag", default="", help="Previous release tag for compare URL")
    ap.add_argument("--out", default="", help="Output file path for release notes markdown")
    ap.add_argument("--title-out", default="", help="Optional output file path for release title")
    args = ap.parse_args(argv)

    changelog_text = Path(args.changelog).read_text(encoding="utf-8")
    try:
        title, notes = render_release_notes(
            changelog_text, args.tag, repo=args.repo, prev_tag=args.prev_tag
        )
    except (ValueError, LookupError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1

    if args.title_out:
        out_t = Path(args.title_out)
        out_t.parent.mkdir(parents=True, exist_ok=True)
        out_t.write_text(title + "\n", encoding="utf-8")

    if args.out:
        out_p = Path(args.out)
        out_p.parent.mkdir(parents=True, exist_ok=True)
        out_p.write_text(notes, encoding="utf-8")
    else:
        sys.stdout.write(notes)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
