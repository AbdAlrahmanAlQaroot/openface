"""Thin CLI shim that executes the bundled static OpenFace Go binary."""

from __future__ import annotations

import os
import pathlib
import shutil
import stat
import subprocess
import sys
from typing import Optional


def binary_path() -> Optional[str]:
    """Return the path to the bundled static openface binary (or PATH fallback)."""
    env_bin = os.environ.get("OPENFACE_BIN", "").strip()
    if env_bin and os.path.isfile(env_bin):
        return env_bin

    bin_name = "openface.exe" if os.name == "nt" else "openface"
    bundled = pathlib.Path(__file__).resolve().parent / "bin" / bin_name
    if bundled.is_file():
        if os.name != "nt" and not os.access(bundled, os.X_OK):
            try:
                mode = bundled.stat().st_mode
                bundled.chmod(mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
            except OSError:
                pass
        return str(bundled)

    found = shutil.which("openface")
    if found:
        return found
    return None


def main(argv: Optional[list[str]] = None) -> int:
    exe = binary_path()
    if not exe:
        sys.stderr.write(
            "openface-ai: static 'openface' binary not found in package or PATH.\n"
            "Install from https://github.com/openface-ai/openface/releases or reinstall the platform wheel.\n"
        )
        return 127

    args = sys.argv[1:] if argv is None else argv
    if os.name != "nt" and argv is None:
        try:
            os.execv(exe, [exe, *args])
        except PermissionError as exc:
            sys.stderr.write(
                f"openface-ai: cannot execute bundled binary {exe} ({exc}). "
                "Check filesystem mount options (noexec) or set OPENFACE_BIN.\n"
            )
            return 126
    try:
        proc = subprocess.run([exe, *args], check=False)
        return int(proc.returncode)
    except KeyboardInterrupt:
        return 130


if __name__ == "__main__":
    raise SystemExit(main())
