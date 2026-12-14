#!/usr/bin/env python3
"""Render Windows Scoop (openface.json) and WinGet multi-file manifests
(OpenFace.OpenFace.yaml, OpenFace.OpenFace.installer.yaml,
OpenFace.OpenFace.locale.en-US.yaml) from SHA256SUMS.txt for GitHub Releases."""
import argparse
import json
import re
from pathlib import Path

VERSION_RE = re.compile(r"^v?([0-9]+\.[0-9]+\.[0-9]+(?:[.-][0-9A-Za-z.-]+)?)$")
SHA256_RE = re.compile(r"^[0-9a-fA-F]{64}$")


def parse_sums(path: Path) -> dict[str, str]:
    sums: dict[str, str] = {}
    for line in path.read_text(encoding="utf-8").splitlines():
        stripped = line.strip()
        if not stripped:
            continue
        parts = stripped.split(None, 1)
        if len(parts) != 2:
            continue
        digest, fname = parts[0].strip(), parts[1].strip().lstrip("*")
        if fname.startswith("./"):
            fname = fname[2:]
        if not SHA256_RE.match(digest):
            raise SystemExit(f"invalid SHA-256 digest {digest!r} for {fname!r} in {path}")
        sums[fname] = digest.lower()
    return sums


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--version", required=True, help="Release tag, e.g. v0.4.1")
    ap.add_argument("--sums", required=True, type=Path, help="Path to SHA256SUMS.txt")
    ap.add_argument("--scoop-out", required=True, type=Path)
    ap.add_argument("--winget-dir", required=True, type=Path, help="Output directory for WinGet 1.6.0 multi-file manifest triplet")
    args = ap.parse_args()

    m = VERSION_RE.match(args.version.strip())
    if not m:
        raise SystemExit(f"invalid --version {args.version!r} (expected semver like v0.4.1)")
    ver = m.group(1)
    tag = f"v{ver}"
    sums = parse_sums(args.sums)

    amd64_cli = "openface-windows-amd64.exe"
    arm64_cli = "openface-windows-arm64.exe"
    amd64_seed = "openface-seeder-windows-amd64.exe"
    arm64_seed = "openface-seeder-windows-arm64.exe"
    for req in (amd64_cli, arm64_cli, amd64_seed, arm64_seed):
        if req not in sums:
            raise SystemExit(f"missing {req} in {args.sums}")

    base = f"https://github.com/openface-ai/openface/releases/download/{tag}"

    scoop_manifest = {
        "version": ver,
        "description": "Permanent, decentralized archival and verified P2P distribution for open-source AI models and datasets",
        "homepage": "https://openface.co",
        "license": "MIT",
        "architecture": {
            "64bit": {
                "url": [
                    f"{base}/{amd64_cli}#/openface.exe",
                    f"{base}/{amd64_seed}#/openface-seeder.exe",
                ],
                "hash": [sums[amd64_cli], sums[amd64_seed]],
            },
            "arm64": {
                "url": [
                    f"{base}/{arm64_cli}#/openface.exe",
                    f"{base}/{arm64_seed}#/openface-seeder.exe",
                ],
                "hash": [sums[arm64_cli], sums[arm64_seed]],
            },
        },
        "bin": ["openface.exe", "openface-seeder.exe"],
        "checkver": {
            "github": "https://github.com/openface-ai/openface",
        },
        "autoupdate": {
            "architecture": {
                "64bit": {
                    "url": [
                        "https://github.com/openface-ai/openface/releases/download/v$version/openface-windows-amd64.exe#/openface.exe",
                        "https://github.com/openface-ai/openface/releases/download/v$version/openface-seeder-windows-amd64.exe#/openface-seeder.exe",
                    ]
                },
                "arm64": {
                    "url": [
                        "https://github.com/openface-ai/openface/releases/download/v$version/openface-windows-arm64.exe#/openface.exe",
                        "https://github.com/openface-ai/openface/releases/download/v$version/openface-seeder-windows-arm64.exe#/openface-seeder.exe",
                    ]
                },
            },
            "hash": {"url": "$baseurl/SHA256SUMS.txt"},
        },
    }
    args.scoop_out.parent.mkdir(parents=True, exist_ok=True)
    args.scoop_out.write_text(json.dumps(scoop_manifest, indent=2) + "\n", encoding="utf-8")

    # Standard WinGet 1.6.0 multi-file manifest triplet (supports both x64 and arm64 validly).
    args.winget_dir.mkdir(parents=True, exist_ok=True)

    version_yaml = f"""# yaml-language-server: $schema=https://aka.ms/winget-manifest.version.1.6.0.schema.json
PackageIdentifier: OpenFace.OpenFace
PackageVersion: "{ver}"
DefaultLocale: en-US
ManifestType: version
ManifestVersion: 1.6.0
"""

    installer_yaml = f"""# yaml-language-server: $schema=https://aka.ms/winget-manifest.installer.1.6.0.schema.json
PackageIdentifier: OpenFace.OpenFace
PackageVersion: "{ver}"
InstallerType: portable
Commands:
  - openface
Installers:
  - Architecture: x64
    InstallerUrl: "{base}/{amd64_cli}"
    InstallerSha256: "{sums[amd64_cli].upper()}"
  - Architecture: arm64
    InstallerUrl: "{base}/{arm64_cli}"
    InstallerSha256: "{sums[arm64_cli].upper()}"
ManifestType: installer
ManifestVersion: 1.6.0
"""

    locale_yaml = f"""# yaml-language-server: $schema=https://aka.ms/winget-manifest.defaultLocale.1.6.0.schema.json
PackageIdentifier: OpenFace.OpenFace
PackageVersion: "{ver}"
PackageLocale: en-US
Publisher: OpenFace Maintainers
PublisherUrl: https://openface.co
PublisherSupportUrl: https://github.com/openface-ai/openface/issues
PackageName: OpenFace
PackageUrl: https://openface.co
License: MIT
LicenseUrl: https://github.com/openface-ai/openface/blob/main/LICENSE
ShortDescription: Decentralized archival and SHA-256 verified BitTorrent v2 distribution for open-source AI models and datasets.
Tags:
  - ai
  - bittorrent
  - huggingface
  - llm
  - open-source
  - p2p
ManifestType: defaultLocale
ManifestVersion: 1.6.0
"""

    (args.winget_dir / "OpenFace.OpenFace.yaml").write_text(version_yaml, encoding="utf-8")
    (args.winget_dir / "OpenFace.OpenFace.installer.yaml").write_text(installer_yaml, encoding="utf-8")
    (args.winget_dir / "OpenFace.OpenFace.locale.en-US.yaml").write_text(locale_yaml, encoding="utf-8")
    print(f"Rendered Scoop ({args.scoop_out}) and WinGet 1.6.0 triplet in {args.winget_dir} for {tag}")


if __name__ == "__main__":
    main()
