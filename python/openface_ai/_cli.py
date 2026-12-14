"""Thin CLI shim that executes the bundled static OpenFace Go binary."""

from __future__ import annotations

import os
import pathlib
import stat
import subprocess
import sys
from typing import Optional


def _is_windows_safe_abs_dir(cleaned: str) -> bool:
    """Return True only for drive-qualified non-UNC Windows paths (e.g. C:\\Tools\\bin).

    Rejects relative paths, drive-relative paths like \\Windows\\System32 (which ntpath.isabs
    erroneously treats as absolute on Python < 3.13), and UNC network shares (\\\\server\\share).
    """
    if not cleaned or cleaned.startswith(("\\\\", "//")):
        return False
    return pathlib.PureWindowsPath(cleaned).is_absolute()


def _is_self_console_wrapper(cand: str) -> bool:
    """Avoid infinite self-recursion on source/editable installs where PATH holds our own Python shim."""
    try:
        argv0 = sys.argv[0] if sys.argv else ""
        if argv0 and os.path.exists(argv0) and os.path.samefile(cand, argv0):
            return True
    except OSError:
        pass
    try:
        # On POSIX/Windows editable installs, pip writes a small script or launcher inside sys.prefix/{bin,Scripts}
        # invoking openface_ai._cli. Never exec ourselves as the Go static binary.
        cand_real = os.path.realpath(cand)
        prefix_scripts = [
            os.path.realpath(os.path.join(sys.prefix, "bin")),
            os.path.realpath(os.path.join(sys.prefix, "Scripts")),
        ]
        cand_dir = os.path.dirname(cand_real)
        if any(cand_dir == d for d in prefix_scripts):
            with open(cand_real, "rb") as f:
                head = f.read(512)
            if b"openface_ai" in head or head.startswith(b"#!") and b"python" in head.splitlines()[0].lower():
                return True
    except OSError:
        pass
    return False


def _which_from_path_no_cwd(cmd: str, *, _is_windows: Optional[bool] = None) -> Optional[str]:
    """Locate an executable on PATH without searching the current working directory.

    On Windows, shutil.which() implicitly prepends os.curdir even when it is not in PATH,
    which could allow a planted openface.exe in the working directory to execute on source
    installs. Search only explicit drive-qualified non-UNC PATH directories for openface.exe.
    """
    is_win = (os.name == "nt") if _is_windows is None else _is_windows
    raw_path = os.environ.get("PATH", "")
    if not raw_path:
        return None
    dirs: list[str] = []
    for entry in raw_path.split(os.pathsep):
        cleaned = entry.strip().strip('"').strip()
        if not cleaned or cleaned in (".", "./", ".\\"):
            continue
        if is_win:
            if not _is_windows_safe_abs_dir(cleaned):
                continue
        else:
            if not os.path.isabs(cleaned):
                continue
        dirs.append(cleaned)
    if not dirs:
        return None

    if is_win:
        # Restrict Windows lookup strictly to .exe binaries so .bat/.cmd/.com/.py cannot shadow
        # openface.exe or route CLI flags through cmd.exe.
        exe_name = cmd if cmd.lower().endswith(".exe") else f"{cmd}.exe"
        for directory in dirs:
            cand = os.path.join(directory, exe_name)
            if os.path.isfile(cand) and not _is_self_console_wrapper(cand):
                return cand
        return None

    for directory in dirs:
        cand = os.path.join(directory, cmd)
        if os.path.isfile(cand) and os.access(cand, os.X_OK) and not _is_self_console_wrapper(cand):
            return cand
    return None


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

    return _which_from_path_no_cwd("openface")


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
