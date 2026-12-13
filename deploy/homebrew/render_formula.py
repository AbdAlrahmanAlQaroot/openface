#!/usr/bin/env python3
"""Render an official Homebrew Formula/openface.rb directly from release SHA256SUMS.txt.

Usage:
    python3 deploy/homebrew/render_formula.py --version v0.4.0 --sums dist/SHA256SUMS.txt --out Formula/openface.rb
"""

from __future__ import annotations

import argparse
import pathlib
import sys

REQUIRED_ASSETS = [
    "openface-darwin-arm64",
    "openface-darwin-amd64",
    "openface-linux-arm64",
    "openface-linux-amd64",
    "openface-seeder-darwin-arm64",
    "openface-seeder-darwin-amd64",
    "openface-seeder-linux-arm64",
    "openface-seeder-linux-amd64",
]


def parse_sums(path: pathlib.Path) -> dict[str, str]:
    out: dict[str, str] = {}
    for line in path.read_text(encoding="utf-8").splitlines():
        parts = line.strip().split()
        if len(parts) >= 2 and len(parts[0]) == 64:
            out[parts[1].lstrip("*")] = parts[0].lower()
    return out


def render_formula(version: str, sums: dict[str, str], repo: str = "openface-ai/openface") -> str:
    tag = version if version.startswith("v") else f"v{version}"
    clean_ver = tag.lstrip("v")
    missing = [a for a in REQUIRED_ASSETS if a not in sums]
    if missing:
        raise ValueError(f"SHA256SUMS.txt missing required Homebrew assets: {', '.join(missing)}")

    base = f"https://github.com/{repo}/releases/download/{tag}"
    return f'''class Openface < Formula
  desc "Decentralized permanent archive, verified P2P puller & seeder for open-source AI"
  homepage "https://openface.co"
  version "{clean_ver}"
  license "MIT"

  on_macos do
    on_arm do
      url "{base}/openface-darwin-arm64", using: :nounzip
      sha256 "{sums["openface-darwin-arm64"]}"

      resource "openface-seeder" do
        url "{base}/openface-seeder-darwin-arm64", using: :nounzip
        sha256 "{sums["openface-seeder-darwin-arm64"]}"
      end
    end

    on_intel do
      url "{base}/openface-darwin-amd64", using: :nounzip
      sha256 "{sums["openface-darwin-amd64"]}"

      resource "openface-seeder" do
        url "{base}/openface-seeder-darwin-amd64", using: :nounzip
        sha256 "{sums["openface-seeder-darwin-amd64"]}"
      end
    end
  end

  on_linux do
    on_arm do
      url "{base}/openface-linux-arm64", using: :nounzip
      sha256 "{sums["openface-linux-arm64"]}"

      resource "openface-seeder" do
        url "{base}/openface-seeder-linux-arm64", using: :nounzip
        sha256 "{sums["openface-seeder-linux-arm64"]}"
      end
    end

    on_intel do
      url "{base}/openface-linux-amd64", using: :nounzip
      sha256 "{sums["openface-linux-amd64"]}"

      resource "openface-seeder" do
        url "{base}/openface-seeder-linux-amd64", using: :nounzip
        sha256 "{sums["openface-seeder-linux-amd64"]}"
      end
    end
  end

  def install
    os = OS.mac? ? "darwin" : "linux"
    arch = Hardware::CPU.arm? ? "arm64" : "amd64"
    bin.install "openface-#{{os}}-#{{arch}}" => "openface"
    resource("openface-seeder").stage do
      bin.install "openface-seeder-#{{os}}-#{{arch}}" => "openface-seeder"
    end
  end

  test do
    assert_match "{clean_ver}", shell_output("#{{bin}}/openface version")
  end
end
'''


def main() -> int:
    parser = argparse.ArgumentParser(description="Render Homebrew Formula/openface.rb from SHA256SUMS.txt.")
    parser.add_argument("--version", required=True, help="Release tag (e.g. v0.4.0)")
    parser.add_argument("--sums", type=pathlib.Path, required=True, help="Path to SHA256SUMS.txt")
    parser.add_argument("--out", type=pathlib.Path, required=True, help="Output path for openface.rb")
    parser.add_argument("--repo", default="openface-ai/openface", help="GitHub owner/repo")
    args = parser.parse_args()

    sums = parse_sums(args.sums)
    formula = render_formula(args.version, sums, args.repo)
    args.out.parent.mkdir(parents=True, exist_ok=True)
    args.out.write_text(formula, encoding="utf-8")
    print(f"Rendered Homebrew formula -> {args.out}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
