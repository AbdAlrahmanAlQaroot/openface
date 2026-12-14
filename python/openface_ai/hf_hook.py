"""Zero-config huggingface_hub import hook backed by the static OpenFace Go binary.

When openface-ai is installed, openface_ai.pth registers a lightweight import hook so
transformers, diffusers, vllm, and huggingface_hub transparently fetch verified public
weights via OpenFace (Ed25519 witness-pinned + SHA-256 verified straight into
~/.cache/huggingface/hub) with instant fallback to Hugging Face.

Controls:
  OPENFACE_DISABLE=1                Completely disable the hook.
  OPENFACE_HOOK_MODE=off            Completely disable the hook.
  OPENFACE_HF_FIRST=1               Try Hugging Face first; fall back to OpenFace only on HF failure.
  OPENFACE_HOOK_P2P=1               Pass --p2p to openface pull (otherwise multi-source fast pull + auto-P2P on RESCUED).
  OPENFACE_HOOK_SEED=1              Enable --seed background seeding after pulls (default off).
  OPENFACE_HOOK_ALLOW_ENV_TOKEN=1   Allow hook to intercept public pulls even when HF_TOKEN is set in env
                                    (token is still stripped from the openface subprocess).
  OPENFACE_HOOK_TIMEOUT             Subprocess timeout in seconds (default 600).
  OPENFACE_CATALOG_API              Override catalog URL (default https://openface.co).

Security & compatibility guarantees:
  - Never leaks private repo IDs or HF tokens: explicit token/Authorization args, env
    HF_TOKEN/HUGGING_FACE_HUB_TOKEN, or a stored `hf auth login` token file bypass the hook
    to Hugging Face directly, and tokens are
    always stripped from the openface subprocess environment.
  - Never swallows 401/403 gated errors, never breaks custom HF_ENDPOINT or local_dir pulls,
    and never falls back to Hugging Face inside the CLI (--catalog-only).
  - Never breaks Python startup: all import-hook errors are caught cleanly.
"""

from __future__ import annotations

import functools
import importlib.abc
import importlib.machinery
import importlib.util
import os
import sys
import time
from typing import Any, Callable, Optional

_MISS_TTL_SECONDS = 300.0
_miss_cache: dict[tuple[str, str, str], float] = {}
_patched_refs: list[tuple[Any, str, Callable[..., Any]]] = []
_installed = False
_finder_installed = False

_DEFAULT_HF_ENDPOINTS = {"", "https://huggingface.co", "http://huggingface.co"}
_HEX_CHARS = frozenset("0123456789abcdefABCDEF")
_PROPAGATE_MODULES = (
    "huggingface_hub.file_download",
    "huggingface_hub._snapshot_download",
    "transformers.utils.hub",
    "diffusers.utils.hub_utils",
)


def _env_truthy(name: str) -> bool:
    return os.environ.get(name, "").strip().lower() in ("1", "true", "yes", "on")


def is_disabled() -> bool:
    return _env_truthy("OPENFACE_DISABLE") or os.environ.get("OPENFACE_HOOK_MODE", "").strip().lower() == "off"


def is_hf_first() -> bool:
    return _env_truthy("OPENFACE_HF_FIRST")


def _is_hex40(value: Any) -> bool:
    return isinstance(value, str) and len(value) == 40 and all(c in _HEX_CHARS for c in value)


def _has_custom_endpoint(kwargs: dict[str, Any]) -> bool:
    ep = kwargs.get("endpoint")
    if ep is not None and str(ep).strip().rstrip("/").lower() not in _DEFAULT_HF_ENDPOINTS:
        return True
    env_ep = os.environ.get("HF_ENDPOINT", "").strip().rstrip("/").lower()
    return env_ep not in _DEFAULT_HF_ENDPOINTS


def _has_explicit_auth(kwargs: dict[str, Any]) -> bool:
    token = kwargs.get("token")
    if token not in (None, False, ""):
        return True
    use_auth = kwargs.get("use_auth_token")
    if use_auth not in (None, False, ""):
        return True
    headers = kwargs.get("headers")
    if isinstance(headers, dict):
        for k in headers:
            if str(k).lower() == "authorization":
                return True
    return False


def _debug_log(msg: str) -> None:
    if _env_truthy("OPENFACE_DEBUG"):
        try:
            sys.stderr.write(f"[openface-hook] {msg}\n")
        except OSError:
            pass


def _expand_path(raw: str) -> str:
    return os.path.expandvars(os.path.expanduser(raw))


def _stored_token_path(hf_mod: Any = None) -> str:
    explicit = os.environ.get("HF_TOKEN_PATH", "").strip()
    if explicit:
        return _expand_path(explicit)
    if hf_mod is not None:
        constants = getattr(hf_mod, "constants", None)
        mod_path = getattr(constants, "HF_TOKEN_PATH", None)
        if isinstance(mod_path, (str, os.PathLike)) and str(mod_path).strip():
            return _expand_path(str(mod_path).strip())
    hf_home = os.environ.get("HF_HOME", "").strip()
    if not hf_home:
        cache = os.environ.get("XDG_CACHE_HOME", "").strip() or os.path.join("~", ".cache")
        hf_home = os.path.join(cache, "huggingface")
    return os.path.join(_expand_path(hf_home), "token")


def _has_env_auth(hf_mod: Any = None) -> bool:
    if _env_truthy("OPENFACE_HOOK_ALLOW_ENV_TOKEN"):
        return False
    if (
        os.environ.get("HF_TOKEN", "").strip()
        or os.environ.get("HUGGING_FACE_HUB_TOKEN", "").strip()
    ):
        return True
    # `hf auth login` writes a token file instead of setting an env var. Treat a non-empty
    # stored token file as authenticated so private repo IDs are never sent to openface.co.
    try:
        token_path = _stored_token_path(hf_mod)
        if os.path.isfile(token_path) and os.path.getsize(token_path) > 0:
            with open(token_path, "r", encoding="utf-8", errors="ignore") as f:
                return bool(f.read(4096).strip())
    except OSError:
        return False
    return False


def _is_miss_cached(repo_type: str, repo_id: str, revision: str = "") -> bool:
    key = (repo_type, repo_id.lower(), revision.lower())
    ts = _miss_cache.get(key)
    if ts is None:
        return False
    if time.monotonic() - ts > _MISS_TTL_SECONDS:
        _miss_cache.pop(key, None)
        return False
    return True


def _mark_miss(repo_type: str, repo_id: str, revision: str = "") -> None:
    _miss_cache[(repo_type, repo_id.lower(), revision.lower())] = time.monotonic()


def clear_miss_cache() -> None:
    _miss_cache.clear()


def _resolve_cache_dir(hf_mod: Any, kwargs: dict[str, Any]) -> Optional[str]:
    explicit = kwargs.get("cache_dir")
    if explicit:
        return str(explicit)
    constants = getattr(hf_mod, "constants", None)
    if constants is not None:
        hub_cache = getattr(constants, "HF_HUB_CACHE", None)
        if hub_cache:
            return str(hub_cache)
    return None


def _try_local_cache(hf_mod: Any, repo_id: str, filename: str, kwargs: dict[str, Any]) -> Optional[str]:
    fn = getattr(hf_mod, "try_to_load_from_cache", None)
    if not callable(fn):
        return None
    try:
        cached = fn(
            repo_id=repo_id,
            filename=filename,
            cache_dir=kwargs.get("cache_dir"),
            revision=kwargs.get("revision"),
            repo_type=kwargs.get("repo_type"),
        )
        if isinstance(cached, str) and os.path.isfile(cached):
            return cached
    except Exception:
        return None
    return None


def _pull_via_openface(
    repo_id: str,
    rel_filename: str,
    repo_type: str,
    cache_dir: Optional[str],
    revision: Optional[str] = None,
    runner: Optional[Callable[..., Any]] = None,
) -> bool:
    import subprocess
    from ._cli import binary_path

    exe = binary_path()
    if not exe:
        return False

    cmd = [
        exe,
        "pull",
        "--catalog-only",
        "--hf-cache",
        "--no-clobber-ref",
        "--file",
        rel_filename,
    ]
    if repo_type == "dataset":
        cmd.extend(["--type", "dataset"])
    if revision and _is_hex40(revision):
        cmd.extend(["--revision", revision.lower()])
    if cache_dir:
        cmd.extend(["--out", str(cache_dir)])
    catalog = os.environ.get("OPENFACE_CATALOG_API", "").strip()
    if catalog:
        cmd.extend(["--catalog", catalog])
    if _env_truthy("OPENFACE_HOOK_P2P"):
        cmd.append("--p2p")
    if _env_truthy("OPENFACE_HOOK_SEED"):
        cmd.append("--seed")
    else:
        cmd.append("--no-seed")
    cmd.extend(["--repo", repo_id])

    try:
        timeout = float(os.environ.get("OPENFACE_HOOK_TIMEOUT", "600"))
    except ValueError:
        timeout = 600.0

    # Never forward Hugging Face credentials into the OpenFace subprocess.
    sub_env = os.environ.copy()
    sub_env.pop("HF_TOKEN", None)
    sub_env.pop("HUGGING_FACE_HUB_TOKEN", None)

    run_fn = runner or subprocess.run
    try:
        proc = run_fn(
            cmd,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            timeout=timeout,
            check=False,
            env=sub_env,
        )
        ok = getattr(proc, "returncode", 1) == 0
        _debug_log(f"pull {repo_type}:{repo_id}/{rel_filename or '*'} -> {'HIT' if ok else 'MISS'}")
        return ok
    except Exception as exc:
        _debug_log(f"pull {repo_type}:{repo_id}/{rel_filename or '*'} error: {exc}")
        return False


def _make_wrapper(orig_fn: Callable[..., Any], hf_mod: Any) -> Callable[..., Any]:
    @functools.wraps(orig_fn)
    def wrapped(repo_id: str, filename: str, *args: Any, **kwargs: Any) -> Any:
        # Pass through untouched on disabled state, positional extra args, custom local_dir,
        # custom HF_ENDPOINT, offline/force calls, or any explicit/env authentication.
        if (
            is_disabled()
            or args
            or kwargs.get("local_files_only")
            or kwargs.get("force_download")
            or kwargs.get("dry_run")
            or kwargs.get("local_dir")
            or _has_custom_endpoint(kwargs)
            or _has_explicit_auth(kwargs)
            or _has_env_auth(hf_mod)
        ):
            return orig_fn(repo_id, filename, *args, **kwargs)

        repo_type = (kwargs.get("repo_type") or "model").lower()
        if repo_type not in ("model", "dataset"):
            return orig_fn(repo_id, filename, *args, **kwargs)

        rev = kwargs.get("revision")
        pinned_sha = ""
        if rev not in (None, "", "main"):
            if _is_hex40(rev):
                pinned_sha = str(rev).lower()
            else:
                return orig_fn(repo_id, filename, *args, **kwargs)

        subfolder = kwargs.get("subfolder")
        rel_filename = f"{str(subfolder).strip('/')}/{filename.lstrip('/')}" if subfolder else filename.lstrip("/")
        eff_cache_dir = _resolve_cache_dir(hf_mod, kwargs)

        # Fast-path: if already cached locally, hand straight back to huggingface_hub (<1ms).
        if _try_local_cache(hf_mod, repo_id, rel_filename, kwargs):
            return orig_fn(repo_id, filename, *args, **kwargs)

        if is_hf_first():
            try:
                return orig_fn(repo_id, filename, *args, **kwargs)
            except Exception as hf_err:
                if not _is_miss_cached(repo_type, repo_id, pinned_sha):
                    ok = _pull_via_openface(repo_id, rel_filename, repo_type, eff_cache_dir, revision=pinned_sha)
                    if ok:
                        cached_path = _try_local_cache(hf_mod, repo_id, rel_filename, kwargs)
                        if cached_path:
                            return cached_path
                    else:
                        _mark_miss(repo_type, repo_id, pinned_sha)
                raise hf_err

        if not _is_miss_cached(repo_type, repo_id, pinned_sha):
            ok = _pull_via_openface(repo_id, rel_filename, repo_type, eff_cache_dir, revision=pinned_sha)
            if ok:
                cached_path = _try_local_cache(hf_mod, repo_id, rel_filename, kwargs)
                if cached_path:
                    return cached_path
            else:
                _mark_miss(repo_type, repo_id, pinned_sha)

        return orig_fn(repo_id, filename, *args, **kwargs)

    return wrapped


def _patch_attr(target_mod: Any, attr: str, wrapped: Callable[..., Any], expected_orig: Optional[Callable[..., Any]] = None) -> None:
    cur = getattr(target_mod, attr, None)
    if not callable(cur) or getattr(cur, "_openface_wrapped", False):
        return
    if expected_orig is not None and cur is not expected_orig:
        return
    _patched_refs.append((target_mod, attr, cur))
    setattr(target_mod, attr, wrapped)


def install(hf_mod: Any = None) -> bool:
    """Patch huggingface_hub.hf_hub_download and any loaded submodule bindings."""
    global _installed
    if is_disabled():
        return False
    if _installed and hf_mod is None:
        return True

    mod = hf_mod or sys.modules.get("huggingface_hub")
    if mod is None:
        return False

    orig = getattr(mod, "hf_hub_download", None)
    if not callable(orig):
        return False

    if getattr(orig, "_openface_wrapped", False):
        _installed = True
        return True

    wrapped = _make_wrapper(orig, mod)
    setattr(wrapped, "_openface_wrapped", True)
    _patch_attr(mod, "hf_hub_download", wrapped)

    for mod_name in _PROPAGATE_MODULES:
        sub = sys.modules.get(mod_name)
        if sub is None:
            continue
        cur = getattr(sub, "hf_hub_download", None)
        if not callable(cur) or getattr(cur, "_openface_wrapped", False):
            continue
        if cur is orig:
            _patch_attr(sub, "hf_hub_download", wrapped, expected_orig=orig)
        elif mod_name == "huggingface_hub.file_download":
            sub_wrapped = _make_wrapper(cur, mod)
            setattr(sub_wrapped, "_openface_wrapped", True)
            _patch_attr(sub, "hf_hub_download", sub_wrapped)

    _installed = True
    return True


def uninstall(hf_mod: Any = None) -> bool:
    """Restore original huggingface_hub download functions across all patched modules."""
    global _installed
    while _patched_refs:
        target_mod, attr, orig = _patched_refs.pop()
        try:
            setattr(target_mod, attr, orig)
        except Exception:
            pass
    _installed = False
    return True


class _HFPostImportLoader(importlib.abc.Loader):
    def __init__(self, inner: importlib.abc.Loader) -> None:
        self._inner = inner

    def create_module(self, spec: importlib.machinery.ModuleSpec) -> Any:
        if hasattr(self._inner, "create_module"):
            return self._inner.create_module(spec)
        return None

    def exec_module(self, module: Any) -> None:
        self._inner.exec_module(module)
        try:
            install(module)
        except Exception:
            pass


class _HFImportFinder(importlib.abc.MetaPathFinder):
    def __init__(self) -> None:
        self._active = False

    def find_spec(self, fullname: str, path: Any, target: Any = None) -> Optional[importlib.machinery.ModuleSpec]:
        if fullname != "huggingface_hub" or self._active or is_disabled():
            return None
        self._active = True
        try:
            spec = importlib.util.find_spec(fullname)
            if spec is not None and spec.loader is not None and hasattr(spec.loader, "exec_module"):
                spec.loader = _HFPostImportLoader(spec.loader)
            return spec
        except Exception:
            return None
        finally:
            self._active = False


def auto_install() -> None:
    """Called from openface_ai.pth at interpreter startup; zero-overhead unless huggingface_hub is imported."""
    global _finder_installed
    try:
        if is_disabled():
            return
        if "huggingface_hub" in sys.modules:
            install()
            return
        if not _finder_installed:
            sys.meta_path.insert(0, _HFImportFinder())
            _finder_installed = True
    except Exception:
        pass
