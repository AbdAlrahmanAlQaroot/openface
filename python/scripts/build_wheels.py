#!/usr/bin/env python3
"""Zero-dependency PEP 427 platform wheel builder for openface-ai.

Packages pre-compiled static Go `openface` binaries into self-contained PyPI platform wheels
(manylinux & musllinux x86_64/aarch64, macOS 12+ arm64/x86_64, Windows amd64/arm64) with
console script entrypoints (`openface`, `openface-ai`) and the zero-config `openface_ai.pth` hook.

Usage:
    python3 python/scripts/build_wheels.py --version 0.4.0 --dist-dir dist --out-dir dist/wheels
"""

from __future__ import annotations

import argparse
import base64
import hashlib
import pathlib
import re
import stat
import sys
import zipfile

PLATFORM_MAP = [
    ("openface-linux-amd64", "manylinux_2_17_x86_64.manylinux2014_x86_64", "openface", True),
    ("openface-linux-arm64", "manylinux_2_17_aarch64.manylinux2014_aarch64", "openface", True),
    ("openface-linux-amd64", "musllinux_1_1_x86_64", "openface", True),
    ("openface-linux-arm64", "musllinux_1_1_aarch64", "openface", True),
    ("openface-darwin-amd64", "macosx_12_0_x86_64", "openface", True),
    ("openface-darwin-arm64", "macosx_12_0_arm64", "openface", True),
    ("openface-windows-amd64.exe", "win_amd64", "openface.exe", False),
    ("openface-windows-arm64.exe", "win_arm64", "openface.exe", False),
]

_PEP440_RE = re.compile(r"^\d+(\.\d+)*((a|b|rc)\d+)?(\.post\d+)?(\.dev\d+)?$")
_REL_MD_LINK_RE = re.compile(r"(!?\[[^\]]*\]\()(?!(?:https?://|mailto:|#))(?:\./)?([^)\s]+)(\))")

CLASSIFIERS = [
    "Development Status :: 4 - Beta",
    "Intended Audience :: Developers",
    "Intended Audience :: Science/Research",
    "License :: OSI Approved :: MIT License",
    "Programming Language :: Python :: 3",
    "Topic :: Scientific/Engineering :: Artificial Intelligence",
]
KEYWORDS = "ai,huggingface,bittorrent,safetensors,gguf,archival,openface"


def normalize_pep440_version(raw: str) -> str:
    """Normalize a Git release tag (e.g. v0.4.0, v0.4.0-rc.1) into a valid PEP 440 version."""
    v = raw.strip().lstrip("v")
    v = re.sub(r"[-._]?alpha[-._]?(\d+)", r"a\1", v, flags=re.IGNORECASE)
    v = re.sub(r"[-._]?beta[-._]?(\d+)", r"b\1", v, flags=re.IGNORECASE)
    v = re.sub(r"[-._]?rc[-._]?(\d+)", r"rc\1", v, flags=re.IGNORECASE)
    if not _PEP440_RE.match(v):
        raise ValueError(f"release version {raw!r} (normalized {v!r}) is not a valid PEP 440 version")
    return v


def rewrite_relative_links(markdown: str, tag: str, repo: str = "openface-ai/openface") -> str:
    base = f"https://github.com/{repo}/blob/{tag}/"
    return _REL_MD_LINK_RE.sub(lambda m: f"{m.group(1)}{base}{m.group(2)}{m.group(3)}", markdown)


def _record_hash(data: bytes) -> str:
    digest = hashlib.sha256(data).digest()
    return "sha256=" + base64.urlsafe_b64encode(digest).rstrip(b"=").decode("ascii")


def _add_file(zf: zipfile.ZipFile, arcname: str, data: bytes, records: list[tuple[str, str, str]], executable: bool = False) -> None:
    zi = zipfile.ZipInfo(arcname)
    zi.create_system = 3  # POSIX permissions preserved even if wheels are built on Windows
    zi.compress_type = zipfile.ZIP_DEFLATED
    zi.date_time = (2026, 1, 1, 0, 0, 0)
    mode = (stat.S_IFREG | (0o755 if executable else 0o644)) << 16
    zi.external_attr = mode
    zf.writestr(zi, data)
    records.append((arcname, _record_hash(data), str(len(data))))


def build_wheel(
    version: str,
    binary_path: pathlib.Path,
    platform_tag: str,
    dest_bin_name: str,
    executable: bool,
    pkg_root: pathlib.Path,
    out_dir: pathlib.Path,
    readme_text: str,
) -> pathlib.Path:
    clean_ver = normalize_pep440_version(version)
    tag_name = version.strip() if version.strip().startswith("v") else f"v{clean_ver}"
    dist_info = f"openface_ai-{clean_ver}.dist-info"
    wheel_name = f"openface_ai-{clean_ver}-py3-none-{platform_tag}.whl"
    out_dir.mkdir(parents=True, exist_ok=True)
    wheel_path = out_dir / wheel_name

    rendered_readme = rewrite_relative_links(readme_text, tag_name)
    classifier_lines = "".join(f"Classifier: {c}\n" for c in CLASSIFIERS)
    metadata = (
        "Metadata-Version: 2.1\n"
        "Name: openface-ai\n"
        f"Version: {clean_ver}\n"
        "Summary: OpenFace CLI & zero-config Hugging Face P2P/verified pull hook (static Go binary, Ed25519 witness-pinned)\n"
        "Home-page: https://openface.co\n"
        "Project-URL: Repository, https://github.com/openface-ai/openface\n"
        "Project-URL: Issues, https://github.com/openface-ai/openface/issues\n"
        "Author: OpenFace Maintainers\n"
        "Author-email: maintainers@openface.co\n"
        "License: MIT\n"
        f"Keywords: {KEYWORDS}\n"
        f"{classifier_lines}"
        "Requires-Python: >=3.9\n"
        "Description-Content-Type: text/markdown\n\n"
        + rendered_readme
    ).encode("utf-8")

    # PEP 427 requires one expanded Tag: line per platform tag (never dot-compressed in WHEEL).
    expanded_tags = "".join(f"Tag: py3-none-{pt}\n" for pt in platform_tag.split("."))
    wheel_meta = (
        "Wheel-Version: 1.0\n"
        "Generator: openface-wheel-builder\n"
        "Root-Is-Purelib: false\n"
        f"{expanded_tags}"
    ).encode("utf-8")

    entry_points = (
        "[console_scripts]\n"
        "openface = openface_ai._cli:main\n"
        "openface-ai = openface_ai._cli:main\n"
    ).encode("utf-8")

    records: list[tuple[str, str, str]] = []
    with zipfile.ZipFile(wheel_path, "w", compression=zipfile.ZIP_DEFLATED) as zf:
        src_pkg = pkg_root / "openface_ai"
        for py_file in sorted(src_pkg.glob("*.py")):
            _add_file(zf, f"openface_ai/{py_file.name}", py_file.read_bytes(), records)

        pth_file = pkg_root / "openface_ai.pth"
        _add_file(zf, "openface_ai.pth", pth_file.read_bytes(), records)

        _add_file(
            zf,
            f"openface_ai/bin/{dest_bin_name}",
            binary_path.read_bytes(),
            records,
            executable=executable,
        )

        _add_file(zf, f"{dist_info}/METADATA", metadata, records)
        _add_file(zf, f"{dist_info}/WHEEL", wheel_meta, records)
        _add_file(zf, f"{dist_info}/entry_points.txt", entry_points, records)

        record_arc = f"{dist_info}/RECORD"
        lines = [f"{path},{h},{sz}" for path, h, sz in records]
        lines.append(f"{record_arc},,")
        rec_bytes = ("\n".join(lines) + "\n").encode("utf-8")
        zi = zipfile.ZipInfo(record_arc)
        zi.create_system = 3
        zi.compress_type = zipfile.ZIP_DEFLATED
        zi.date_time = (2026, 1, 1, 0, 0, 0)
        zi.external_attr = (stat.S_IFREG | 0o644) << 16
        zf.writestr(zi, rec_bytes)

    return wheel_path


def main() -> int:
    parser = argparse.ArgumentParser(description="Build PEP 427 platform wheels for openface-ai.")
    parser.add_argument("--version", required=True, help="Release version (e.g. 0.4.0 or v0.4.0)")
    parser.add_argument("--dist-dir", type=pathlib.Path, required=True, help="Directory with compiled openface-* binaries")
    parser.add_argument("--out-dir", type=pathlib.Path, required=True, help="Output directory for .whl files")
    args = parser.parse_args()

    repo_root = pathlib.Path(__file__).resolve().parents[2]
    pkg_root = repo_root / "python"
    readme_path = repo_root / "README.md"
    readme_text = readme_path.read_text(encoding="utf-8") if readme_path.is_file() else "OpenFace CLI"

    built = []
    for asset_name, plat_tag, dest_name, is_exec in PLATFORM_MAP:
        bin_file = args.dist_dir / asset_name
        if not bin_file.is_file():
            continue
        whl = build_wheel(
            version=args.version,
            binary_path=bin_file,
            platform_tag=plat_tag,
            dest_bin_name=dest_name,
            executable=is_exec,
            pkg_root=pkg_root,
            out_dir=args.out_dir,
            readme_text=readme_text,
        )
        built.append(whl)
        print(f"Built {whl} ({whl.stat().st_size} bytes)")

    if not built:
        sys.stderr.write(f"error: no openface-* binaries found in {args.dist_dir}\n")
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
