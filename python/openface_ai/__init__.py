"""OpenFace Python package: static Go CLI wrapper + zero-config huggingface_hub hook."""

from __future__ import annotations

from importlib import metadata as _metadata
import sys
from typing import Any

from . import hf_hook
from ._cli import binary_path

try:
    __version__ = _metadata.version("openface-ai")
except Exception:
    __version__ = "0.5.0"

__all__ = ["__version__", "binary_path", "install_hook", "uninstall_hook", "status"]


def install_hook() -> bool:
    """Explicitly activate the zero-config huggingface_hub OpenFace P2P hook."""
    return hf_hook.install()


def uninstall_hook() -> bool:
    """Restore original huggingface_hub download functions."""
    return hf_hook.uninstall()


def status() -> dict[str, Any]:
    """Return diagnostic status of the OpenFace Python integration and hook."""
    return {
        "version": __version__,
        "binary_path": binary_path(),
        "hook_active": hf_hook.is_active(),
        "disabled": hf_hook.is_disabled(),
        "hf_first": hf_hook.is_hf_first(),
        "hf_token_detected": hf_hook._detect_hf_token(sys.modules.get("huggingface_hub")),
        "debug": hf_hook._env_truthy("OPENFACE_DEBUG"),
    }
