"""OpenFace Python package: static Go CLI wrapper + zero-config huggingface_hub hook."""

from importlib import metadata as _metadata

from . import hf_hook
from ._cli import binary_path

try:
    __version__ = _metadata.version("openface-ai")
except Exception:
    __version__ = "0.4.0"

__all__ = ["__version__", "binary_path", "install_hook", "uninstall_hook"]


def install_hook() -> bool:
    """Explicitly activate the zero-config huggingface_hub OpenFace P2P hook."""
    return hf_hook.install()


def uninstall_hook() -> bool:
    """Restore original huggingface_hub download functions."""
    return hf_hook.uninstall()
