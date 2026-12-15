"""Zero-config huggingface_hub import hook backed by the static OpenFace Go binary.

When openface-ai is installed, openface_ai.pth registers a lightweight import hook so
transformers, diffusers, vllm, and huggingface_hub transparently fetch verified public
weights via OpenFace (Ed25519 witness-pinned + SHA-256 verified straight into
~/.cache/huggingface/hub) with instant fallback to Hugging Face.

Controls:
  OPENFACE_DISABLE=1                Completely disable the hook.
  OPENFACE_HOOK_MODE=off            Completely disable the hook.
  OPENFACE_HF_FIRST=1               Try Hugging Face first; fall back to OpenFace only on HF failure.
  OPENFACE_HOOK_P2P=1               Pass --p2p to openface pull (otherwise auto P2P/WebSeed).
  OPENFACE_HOOK_SEED=1              Enable --seed background seeding after pulls (default off).
  OPENFACE_HOOK_ALLOW_ENV_TOKEN=1   Allow hook to intercept public pulls even when HF_TOKEN is set in env
                                    (token is still stripped from the openface subprocess).
  OPENFACE_STALL_TIMEOUT            Inactivity/stall timeout in seconds (default 180; 0 disables).
  OPENFACE_PULL_TIMEOUT             Optional hard wall-clock ceiling in seconds (default 0 / unlimited).
  OPENFACE_QUIET=1                  Suppress compact TTY progress streaming from openface pull.
  OPENFACE_DEBUG=1                  Log hook bypass reasons and pull outcomes to stderr.
  OPENFACE_CATALOG_API              Override catalog URL (default https://openface.co).

Security & compatibility guarantees:
  - Never leaks private repo IDs or HF tokens: explicit token/Authorization args, env
    HF_TOKEN/HUGGING_FACE_HUB_TOKEN, or a stored `hf auth login` token file bypass the hook
    to Hugging Face directly, and tokens are always stripped from the openface subprocess environment.
  - Never swallows 401/403 gated errors, never breaks custom HF_ENDPOINT or local_dir pulls,
    and never falls back to Hugging Face inside the CLI (--catalog-only).
  - Never poisons repo miss cache on missing optional files (only exit code 44 caches a repo miss).
  - Never breaks Python startup: all import-hook errors are caught cleanly.
"""

from __future__ import annotations

import codecs
import functools
import importlib.abc
import importlib.machinery
import importlib.util
import os
import re
import subprocess
import sys
import threading
import time
from typing import Any, Callable, Optional

_MISS_TTL_SECONDS = 300.0
_EXIT_REPO_NOT_IN_CATALOG = 44
_DEFAULT_STALL_TIMEOUT_SECONDS = 180.0
_DEFAULT_PULL_TIMEOUT_SECONDS = 0.0

_ORIG_SUBPROCESS_RUN = subprocess.run

_miss_cache: dict[tuple[str, str, str], float] = {}
_patched_refs: list[tuple[Any, str, Callable[..., Any]]] = []
_installed = False
_finder_installed = False
_finder_instance: Optional["_HFImportFinder"] = None

_DEFAULT_HF_ENDPOINTS = {"", "https://huggingface.co", "http://huggingface.co"}
_HEX_CHARS = frozenset("0123456789abcdefABCDEF")
_HF_CACHE_REV_PREFIX = "[openface] hf-cache-revision:"
_PROPAGATE_MODULES = (
    "huggingface_hub.file_download",
    "huggingface_hub._snapshot_download",
    "transformers.utils.hub",
    "diffusers.utils.hub_utils",
)


def _env_truthy(name: str) -> bool:
    return os.environ.get(name, "").strip().lower() in ("1", "true", "yes", "on")


def _env_float(name: str, default: float) -> float:
    raw = os.environ.get(name, "").strip()
    if not raw:
        return default
    try:
        val = float(raw)
        return val if val >= 0 else default
    except ValueError:
        return default


def is_disabled() -> bool:
    return _env_truthy("OPENFACE_DISABLE") or os.environ.get("OPENFACE_HOOK_MODE", "").strip().lower() == "off"


def is_hf_first() -> bool:
    return _env_truthy("OPENFACE_HF_FIRST")


def is_active() -> bool:
    return (not is_disabled()) and (_installed or _finder_installed)


def _is_hex40(value: Any) -> bool:
    return isinstance(value, str) and len(value) == 40 and all(c in _HEX_CHARS for c in value)


_REPO_SEGMENT_RE = re.compile(r"^[A-Za-z0-9._-]+$")


def _is_safe_cli_value(value: Any) -> bool:
    if not isinstance(value, str):
        return False
    s = value.strip()
    if not s or s.startswith("-"):
        return False
    return not any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in value)


def _is_valid_openface_repo_id(repo_id: Any) -> bool:
    """Validate canonical 1-segment (e.g. gpt2, squad) or 2-segment (e.g. Qwen/Qwen3-8B) repo IDs."""
    if not isinstance(repo_id, str):
        return False
    if not repo_id or repo_id != repo_id.strip() or repo_id.startswith("-") or ".." in repo_id:
        return False
    parts = repo_id.split("/")
    if len(parts) not in (1, 2):
        return False
    for seg in parts:
        if not seg or seg in (".", "..") or ".." in seg or not _REPO_SEGMENT_RE.match(seg):
            return False
    return True


def _parse_hf_cache_revision(text: str) -> Optional[str]:
    if not text:
        return None
    found: Optional[str] = None
    for raw_line in text.replace("\r", "\n").splitlines():
        line = raw_line.strip()
        if line.startswith(_HF_CACHE_REV_PREFIX):
            cand = line[len(_HF_CACHE_REV_PREFIX) :].strip()
            if _is_hex40(cand):
                found = cand.lower()
    return found


def _default_hf_hub_cache() -> Optional[str]:
    explicit = os.environ.get("HF_HUB_CACHE", "").strip()
    if explicit:
        return _expand_env_path(explicit)
    hf_home = os.environ.get("HF_HOME", "").strip()
    if hf_home:
        return os.path.join(_expand_env_path(hf_home), "hub")
    cache = os.environ.get("XDG_CACHE_HOME", "").strip() or os.path.join("~", ".cache")
    return os.path.join(_expand_env_path(cache), "huggingface", "hub")


def _repo_cache_dir(hub_cache_dir: Optional[str], repo_type: str, repo_id: str) -> Optional[str]:
    base = hub_cache_dir if hub_cache_dir else _default_hf_hub_cache()
    if not base or not _is_valid_openface_repo_id(repo_id):
        return None
    parts = repo_id.split("/")
    prefix = "datasets--" if repo_type == "dataset" else "models--"
    return os.path.join(base, prefix + "--".join(parts))


def _read_existing_ref_main(hub_cache_dir: Optional[str], repo_type: str, repo_id: str) -> str:
    repo_dir = _repo_cache_dir(hub_cache_dir, repo_type, repo_id)
    if not repo_dir:
        return ""
    ref_main = os.path.join(repo_dir, "refs", "main")
    try:
        if os.path.isfile(ref_main) and not os.path.islink(ref_main):
            with open(ref_main, "r", encoding="utf-8", errors="ignore") as f:
                sha = f.read(128).strip()
            if _is_hex40(sha):
                return sha.lower()
    except OSError:
        return ""
    return ""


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


def _expand_env_path(raw: str) -> str:
    return os.path.expandvars(os.path.expanduser(raw))


def _stored_token_path(hf_mod: Any = None) -> str:
    explicit = os.environ.get("HF_TOKEN_PATH", "").strip()
    if explicit:
        return _expand_env_path(explicit)
    if hf_mod is not None:
        constants = getattr(hf_mod, "constants", None)
        mod_path = getattr(constants, "HF_TOKEN_PATH", None)
        if isinstance(mod_path, (str, os.PathLike)) and str(mod_path).strip():
            return _expand_env_path(str(mod_path).strip())
    hf_home = os.environ.get("HF_HOME", "").strip()
    if not hf_home:
        cache = os.environ.get("XDG_CACHE_HOME", "").strip() or os.path.join("~", ".cache")
        hf_home = os.path.join(cache, "huggingface")
    return os.path.join(_expand_env_path(hf_home), "token")


def _detect_hf_token(hf_mod: Any = None) -> bool:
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


def _has_env_auth(hf_mod: Any = None) -> bool:
    if _env_truthy("OPENFACE_HOOK_ALLOW_ENV_TOKEN"):
        return False
    return _detect_hf_token(hf_mod)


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
        raw = os.fspath(explicit) if isinstance(explicit, (str, bytes, os.PathLike)) else str(explicit)
        if isinstance(raw, bytes):
            raw = raw.decode("utf-8", errors="surrogateescape")
        return os.path.expanduser(raw)
    constants = getattr(hf_mod, "constants", None)
    if constants is not None:
        hub_cache = getattr(constants, "HF_HUB_CACHE", None)
        if hub_cache:
            raw = os.fspath(hub_cache) if isinstance(hub_cache, (str, bytes, os.PathLike)) else str(hub_cache)
            if isinstance(raw, bytes):
                raw = raw.decode("utf-8", errors="surrogateescape")
            return os.path.expanduser(raw)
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


def _stderr_is_tty() -> bool:
    try:
        return bool(sys.stderr is not None and sys.stderr.isatty())
    except Exception:
        return False


def _resolve_timeouts() -> tuple[float, float]:
    stall_timeout = _env_float("OPENFACE_STALL_TIMEOUT", _DEFAULT_STALL_TIMEOUT_SECONDS)
    if "OPENFACE_PULL_TIMEOUT" in os.environ:
        hard_timeout = _env_float("OPENFACE_PULL_TIMEOUT", _DEFAULT_PULL_TIMEOUT_SECONDS)
    elif "OPENFACE_HOOK_TIMEOUT" in os.environ:
        hard_timeout = _env_float("OPENFACE_HOOK_TIMEOUT", _DEFAULT_PULL_TIMEOUT_SECONDS)
    else:
        hard_timeout = _DEFAULT_PULL_TIMEOUT_SECONDS
    return stall_timeout, hard_timeout


def _terminate_proc(proc: Any) -> None:
    try:
        proc.terminate()
    except OSError:
        return
    try:
        proc.wait(timeout=2.0)
    except Exception:
        try:
            proc.kill()
        except OSError:
            pass
        try:
            proc.wait(timeout=2.0)
        except Exception:
            pass


def _run_with_stall_timeout(
    cmd: list[str],
    *,
    env: dict[str, str],
    stall_timeout: float,
    hard_timeout: float,
    quiet: bool,
    captured_rev: Optional[list[Optional[str]]] = None,
) -> Optional[int]:
    """Run cmd via Popen while incrementally reading stdout/stderr to detect stalls.

    Resets the inactivity timer whenever output bytes arrive (so multi-hour downloads of
    large models succeed while genuinely hung connections abort after stall_timeout).
    Streams compact progress to stderr when attached to a TTY unless quiet=True.
    Captures any `[openface] hf-cache-revision: <40-hex>` marker into captured_rev[0].
    Returns process returncode, or None on timeout/spawn error.
    """
    proc = subprocess.Popen(
        cmd,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        bufsize=0,
        env=env,
    )
    assert proc.stdout is not None
    pipe = proc.stdout
    reader: Optional[threading.Thread] = None
    rev_holder: list[Optional[str]] = [None]

    try:
        show_progress = (not quiet) and _stderr_is_tty()
        activity_lock = threading.Lock()
        last_activity = [time.monotonic()]
        eof_event = threading.Event()

        def _inspect_line(line: str) -> None:
            stripped = line.strip()
            if stripped.startswith(_HF_CACHE_REV_PREFIX):
                cand = stripped[len(_HF_CACHE_REV_PREFIX) :].strip()
                if _is_hex40(cand):
                    rev_holder[0] = cand.lower()

        def _reader() -> None:
            decoder = codecs.getincrementaldecoder("utf-8")("replace")
            line_buf = ""
            try:
                while True:
                    chunk = pipe.read(4096)
                    if not chunk:
                        break
                    with activity_lock:
                        last_activity[0] = time.monotonic()
                    if isinstance(chunk, (bytes, bytearray)):
                        text = decoder.decode(chunk, final=False)
                    else:
                        text = str(chunk)
                    if text:
                        if show_progress:
                            try:
                                sys.stderr.write(text)
                                sys.stderr.flush()
                            except OSError:
                                pass
                        normalized = (line_buf + text).replace("\r", "\n")
                        parts = normalized.split("\n")
                        for ln in parts[:-1]:
                            _inspect_line(ln)
                        line_buf = parts[-1]
                        if len(line_buf) > 4096:
                            line_buf = line_buf[-4096:]
                tail = decoder.decode(b"", final=True)
                if tail:
                    if show_progress:
                        try:
                            sys.stderr.write(tail)
                            sys.stderr.flush()
                        except OSError:
                            pass
                    line_buf += tail
                if line_buf:
                    for ln in line_buf.replace("\r", "\n").split("\n"):
                        _inspect_line(ln)
            except (OSError, ValueError):
                pass
            finally:
                eof_event.set()

        reader = threading.Thread(target=_reader, name="openface-pull-reader", daemon=True)
        reader.start()

        start = time.monotonic()
        final_rc: Optional[int] = None
        while True:
            rc = proc.poll()
            if rc is not None:
                final_rc = int(rc)
                break
            now = time.monotonic()
            with activity_lock:
                idle = now - last_activity[0]
            if stall_timeout > 0 and idle > stall_timeout:
                _debug_log(f"pull stalled after {idle:.1f}s without progress (limit {stall_timeout:.1f}s)")
                _terminate_proc(proc)
                return None
            if hard_timeout > 0 and (now - start) > hard_timeout:
                _debug_log(f"pull exceeded hard ceiling {hard_timeout:.1f}s")
                _terminate_proc(proc)
                return None
            wait_step = 0.05
            if stall_timeout > 0:
                wait_step = min(wait_step, max(0.01, stall_timeout - idle))
            if hard_timeout > 0:
                wait_step = min(wait_step, max(0.01, hard_timeout - (now - start)))
            eof_event.wait(timeout=wait_step)
        if reader.is_alive():
            reader.join(timeout=1.0)
        if captured_rev is not None:
            captured_rev[0] = rev_holder[0]
        return final_rc
    finally:
        if proc.poll() is None:
            _terminate_proc(proc)
        if reader is not None and reader.is_alive():
            reader.join(timeout=1.0)
        try:
            pipe.close()
        except OSError:
            pass


def _run_openface_pull_cmd_with_rev(
    cmd: list[str],
    log_label: str,
    runner: Optional[Callable[..., Any]] = None,
) -> tuple[Optional[bool], Optional[str]]:
    """Execute an `openface pull` command with HF credentials stripped and stall/hard timeouts.

    Returns (status, written_rev):
      status:
        True  - pull succeeded (returncode == 0)
        False - repo itself is not in the OpenFace catalog (returncode == 44; safe to miss-cache repo)
        None  - missing optional file in an indexed repo (returncode == 1) or transient/timeout error;
                caller falls back to Hugging Face WITHOUT poisoning the repo miss cache.
      written_rev:
        Exact 40-char lowercase hex commit SHA emitted via `[openface] hf-cache-revision: <sha>`, if any.
    """
    stall_timeout, hard_timeout = _resolve_timeouts()
    quiet = _env_truthy("OPENFACE_QUIET")

    # Never forward Hugging Face credentials into the OpenFace subprocess.
    sub_env = os.environ.copy()
    sub_env.pop("HF_TOKEN", None)
    sub_env.pop("HUGGING_FACE_HUB_TOKEN", None)

    written_rev: Optional[str] = None
    try:
        if runner is not None or subprocess.run is not _ORIG_SUBPROCESS_RUN:
            run_fn = runner or subprocess.run
            run_timeout = hard_timeout if hard_timeout > 0 else (stall_timeout if stall_timeout > 0 else None)
            proc = run_fn(
                cmd,
                stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL,
                timeout=run_timeout,
                check=False,
                env=sub_env,
            )
            rc: Optional[int] = int(getattr(proc, "returncode", 1))
            raw_out = getattr(proc, "stdout", None)
            if isinstance(raw_out, (bytes, bytearray)):
                out_text = raw_out.decode("utf-8", errors="replace")
            elif isinstance(raw_out, str):
                out_text = raw_out
            else:
                out_text = ""
            written_rev = _parse_hf_cache_revision(out_text)
        else:
            rev_box: list[Optional[str]] = [None]
            rc = _run_with_stall_timeout(
                cmd,
                env=sub_env,
                stall_timeout=stall_timeout,
                hard_timeout=hard_timeout,
                quiet=quiet,
                captured_rev=rev_box,
            )
            written_rev = rev_box[0]
    except Exception as exc:
        _debug_log(f"pull {log_label} error: {exc}")
        return None, None

    if rc == 0:
        _debug_log(f"pull {log_label} -> HIT")
        return True, written_rev
    if rc == _EXIT_REPO_NOT_IN_CATALOG:
        _debug_log(f"pull {log_label} -> REPO_MISS (exit 44)")
        return False, None
    _debug_log(f"pull {log_label} -> FILE_MISS_OR_ERROR (exit {rc})")
    return None, None


def _run_openface_pull_cmd(
    cmd: list[str],
    log_label: str,
    runner: Optional[Callable[..., Any]] = None,
) -> Optional[bool]:
    status, _ = _run_openface_pull_cmd_with_rev(cmd, log_label, runner=runner)
    return status


def _build_pull_cmd(
    exe: str,
    repo_id: str,
    repo_type: str,
    cache_dir: Optional[str],
    *,
    revision: Optional[str] = None,
    rel_filename: Optional[str] = None,
    include_patterns: Optional[list[str]] = None,
) -> list[str]:
    if not _is_safe_cli_value(repo_id) or not _is_valid_openface_repo_id(repo_id):
        raise ValueError(f"unsafe or invalid repo_id: {repo_id!r}")
    clean_repo = repo_id.strip()
    if rel_filename is not None and not _is_safe_cli_value(rel_filename):
        raise ValueError(f"unsafe filename: {rel_filename!r}")
    if revision is not None and revision != "":
        if not isinstance(revision, str) or revision.strip().startswith("-") or not _is_hex40(revision.strip()):
            raise ValueError(f"unsafe revision: {revision!r}")
    if include_patterns:
        for pat in include_patterns:
            if not isinstance(pat, str) or not _is_safe_basename_glob(pat):
                raise ValueError(f"unsafe allow_pattern: {pat!r}")

    cmd = [
        exe,
        "pull",
        "--catalog-only",
        "--hf-cache",
        "--no-clobber-ref",
        "--no-mmproj",
    ]
    if rel_filename is not None:
        cmd.append(f"--file={rel_filename.strip()}")
    if include_patterns:
        cmd.append("--include-case-sensitive")
        for pat in include_patterns:
            cmd.append(f"--include={pat}")
    if repo_type == "dataset":
        cmd.append("--type=dataset")
    if revision and _is_hex40(revision.strip()):
        cmd.append(f"--revision={revision.strip().lower()}")
    if cache_dir:
        cache_str = os.fspath(cache_dir) if isinstance(cache_dir, (str, bytes, os.PathLike)) else str(cache_dir)
        if isinstance(cache_str, bytes):
            cache_str = cache_str.decode("utf-8", errors="surrogateescape")
        if not _is_safe_cli_value(cache_str):
            raise ValueError(f"unsafe cache_dir: {cache_dir!r}")
        cmd.append(f"--out={cache_str}")
    catalog = os.environ.get("OPENFACE_CATALOG_API", "").strip()
    if catalog and _is_safe_cli_value(catalog):
        cmd.append(f"--catalog={catalog}")
    if _env_truthy("OPENFACE_HOOK_P2P"):
        cmd.append("--p2p")
    if _env_truthy("OPENFACE_HOOK_SEED"):
        cmd.append("--seed")
    else:
        cmd.append("--no-seed")
    cmd.append(f"--repo={clean_repo}")
    return cmd


def _pull_via_openface(
    repo_id: str,
    rel_filename: str,
    repo_type: str,
    cache_dir: Optional[str],
    revision: Optional[str] = None,
    runner: Optional[Callable[..., Any]] = None,
) -> Optional[bool]:
    """Pull a single file via the static openface binary into HF cache."""
    from ._cli import binary_path

    exe = binary_path()
    if not exe:
        _debug_log(f"pull {repo_type}:{repo_id}/{rel_filename or '*'} skipped: binary not found")
        return None

    try:
        cmd = _build_pull_cmd(
            exe,
            repo_id,
            repo_type,
            cache_dir,
            revision=revision,
            rel_filename=rel_filename,
        )
    except ValueError as exc:
        _debug_log(f"pull {repo_type}:{repo_id}/{rel_filename or '*'} skipped: {exc}")
        return None
    return _run_openface_pull_cmd(cmd, f"{repo_type}:{repo_id}/{rel_filename or '*'}", runner=runner)


def _pull_snapshot_via_openface(
    repo_id: str,
    repo_type: str,
    cache_dir: Optional[str],
    revision: Optional[str] = None,
    allow_patterns: Optional[list[str]] = None,
    runner: Optional[Callable[..., Any]] = None,
) -> tuple[Optional[bool], Optional[str]]:
    """Pull a full or allow_patterns-filtered snapshot in a single batched openface invocation."""
    from ._cli import binary_path

    exe = binary_path()
    if not exe:
        _debug_log(f"snapshot pull {repo_type}:{repo_id} skipped: binary not found")
        return None, None

    try:
        cmd = _build_pull_cmd(
            exe,
            repo_id,
            repo_type,
            cache_dir,
            revision=revision,
            include_patterns=allow_patterns,
        )
    except ValueError as exc:
        _debug_log(f"snapshot pull {repo_type}:{repo_id} skipped: {exc}")
        return None, None
    return _run_openface_pull_cmd_with_rev(cmd, f"snapshot {repo_type}:{repo_id}", runner=runner)


def _bypass_reason(hf_mod: Any, args: tuple[Any, ...], kwargs: dict[str, Any]) -> Optional[str]:
    if is_disabled():
        return "disabled"
    if _has_explicit_auth(kwargs):
        return "gated"
    if _has_env_auth(hf_mod):
        return "hf_token"
    if args:
        return "positional_args"
    if kwargs.get("local_files_only"):
        return "local_files_only"
    if kwargs.get("force_download"):
        return "force_download"
    if kwargs.get("dry_run"):
        return "dry_run"
    if kwargs.get("local_dir"):
        return "local_dir"
    if _has_custom_endpoint(kwargs):
        return "custom_endpoint"
    if kwargs.get("proxies"):
        return "proxies"
    if kwargs.get("etag_timeout") is not None:
        return "etag_timeout"
    return None


def _make_wrapper(orig_fn: Callable[..., Any], hf_mod: Any) -> Callable[..., Any]:
    @functools.wraps(orig_fn)
    def wrapped(repo_id: str, filename: str, *args: Any, **kwargs: Any) -> Any:
        # Log exact bypass reason before early return on disabled state, auth/gated tokens,
        # positional extra args, custom local_dir, custom HF_ENDPOINT, or offline/force calls.
        reason = _bypass_reason(hf_mod, args, kwargs)
        if reason is not None:
            _debug_log(f"bypass {repo_id}/{filename}: reason={reason}")
            return orig_fn(repo_id, filename, *args, **kwargs)

        if not _is_safe_cli_value(repo_id):
            _debug_log(f"bypass {repo_id}/{filename}: reason=unsafe_repo_id")
            return orig_fn(repo_id, filename, *args, **kwargs)

        if not _is_valid_openface_repo_id(repo_id):
            _debug_log(f"bypass {repo_id}/{filename}: reason=invalid_repo_id")
            return orig_fn(repo_id, filename, *args, **kwargs)

        if not _is_safe_cli_value(filename):
            _debug_log(f"bypass {repo_id}/{filename}: reason=unsafe_filename")
            return orig_fn(repo_id, filename, *args, **kwargs)

        repo_type = (kwargs.get("repo_type") or "model").lower()
        if repo_type not in ("model", "dataset"):
            _debug_log(f"bypass {repo_id}/{filename}: reason=unsupported_repo_type({repo_type})")
            return orig_fn(repo_id, filename, *args, **kwargs)

        rev = kwargs.get("revision")
        pinned_sha = ""
        if rev not in (None, "", "main"):
            if _is_hex40(rev):
                pinned_sha = str(rev).lower()
            else:
                _debug_log(f"bypass {repo_id}/{filename}: reason=non_main_revision({rev})")
                return orig_fn(repo_id, filename, *args, **kwargs)

        subfolder = kwargs.get("subfolder")
        sub = str(subfolder).strip("/") if subfolder else ""
        clean_file = filename.lstrip("/")
        rel_filename = f"{sub}/{clean_file}" if sub else clean_file
        if not _is_safe_cli_value(rel_filename):
            _debug_log(f"bypass {repo_id}/{filename}: reason=unsafe_filename")
            return orig_fn(repo_id, filename, *args, **kwargs)

        eff_cache_dir = _resolve_cache_dir(hf_mod, kwargs)

        # Fast-path: if already cached locally, hand straight back to huggingface_hub (<1ms).
        if _try_local_cache(hf_mod, repo_id, rel_filename, kwargs):
            _debug_log(f"bypass {repo_id}/{rel_filename}: reason=local_cache_hit")
            return orig_fn(repo_id, filename, *args, **kwargs)

        if not pinned_sha:
            existing_main = _read_existing_ref_main(eff_cache_dir, repo_type, repo_id)
            if existing_main:
                pinned_sha = existing_main

        if is_hf_first():
            try:
                return orig_fn(repo_id, filename, *args, **kwargs)
            except Exception as hf_err:
                if _is_miss_cached(repo_type, repo_id, pinned_sha):
                    _debug_log(f"bypass {repo_id}/{rel_filename}: reason=miss_cache")
                else:
                    pull_res = _pull_via_openface(repo_id, rel_filename, repo_type, eff_cache_dir, revision=pinned_sha)
                    if pull_res is True:
                        cached_path = _try_local_cache(hf_mod, repo_id, rel_filename, kwargs)
                        if cached_path:
                            return cached_path
                    elif pull_res is False:
                        _mark_miss(repo_type, repo_id, pinned_sha)
                raise hf_err

        if _is_miss_cached(repo_type, repo_id, pinned_sha):
            _debug_log(f"bypass {repo_id}/{rel_filename}: reason=miss_cache")
        else:
            pull_res = _pull_via_openface(repo_id, rel_filename, repo_type, eff_cache_dir, revision=pinned_sha)
            if pull_res is True:
                cached_path = _try_local_cache(hf_mod, repo_id, rel_filename, kwargs)
                if cached_path:
                    return cached_path
            elif pull_res is False:
                _mark_miss(repo_type, repo_id, pinned_sha)

        return orig_fn(repo_id, filename, *args, **kwargs)

    return wrapped


def _has_nonempty_patterns(raw: Any) -> bool:
    if raw is None:
        return False
    if isinstance(raw, str):
        return bool(raw.strip())
    if isinstance(raw, (list, tuple, set, frozenset)):
        for item in raw:
            if not isinstance(item, str) or item.strip():
                return True
        return False
    return True


def _is_safe_basename_glob(pat: str) -> bool:
    """Restrict batched snapshot_download allow_patterns strictly to pure suffix globs
    `*{literal}` (e.g. `*.safetensors`, `*.json`, `*Q4_K_M.gguf`, `*q4_k_m.gguf`) where
    Python `fnmatchcase(relpath, pat)` is provably 100% equivalent to Go
    `--include-case-sensitive` (`MatchFileGlobsCaseSensitive`)."""
    if not isinstance(pat, str) or len(pat) < 2 or not pat.startswith("*"):
        return False
    suffix = pat[1:]
    if not suffix.strip() or suffix != suffix.rstrip() or ".." in suffix:
        return False
    for ch in suffix:
        if ch in ("*", "?", "/", "\\", "[", "]", ","):
            return False
        code = ord(ch)
        if code < 0x20 or code == 0x7F:
            return False
    return True


def _normalize_allow_patterns(raw: Any) -> tuple[bool, list[str]]:
    if raw is None:
        return True, []
    if isinstance(raw, str):
        if not _is_safe_basename_glob(raw):
            return False, []
        return True, [raw]
    if isinstance(raw, (list, tuple, set, frozenset)):
        items = list(raw)
        if not items:
            return False, []
        cleaned: list[str] = []
        for item in items:
            if not isinstance(item, str) or not _is_safe_basename_glob(item):
                return False, []
            cleaned.append(item)
        return True, cleaned
    return False, []


def _snapshot_bypass_reason(hf_mod: Any, kwargs: dict[str, Any]) -> Optional[str]:
    if is_disabled():
        return "disabled"
    if is_hf_first():
        return "hf_first"
    if _has_explicit_auth(kwargs):
        return "gated"
    if _has_env_auth(hf_mod):
        return "hf_token"
    if kwargs.get("local_files_only"):
        return "local_files_only"
    if kwargs.get("force_download"):
        return "force_download"
    if kwargs.get("dry_run"):
        return "dry_run"
    if kwargs.get("local_dir"):
        return "local_dir"
    if _has_custom_endpoint(kwargs):
        return "custom_endpoint"
    if kwargs.get("proxies"):
        return "proxies"
    if kwargs.get("etag_timeout") is not None:
        return "etag_timeout"
    if _has_nonempty_patterns(kwargs.get("ignore_patterns")):
        return "ignore_patterns"
    return None


def _make_snapshot_wrapper(orig_fn: Callable[..., Any], hf_mod: Any) -> Callable[..., Any]:
    @functools.wraps(orig_fn)
    def wrapped(*args: Any, **kwargs: Any) -> Any:
        if len(args) == 1 and isinstance(args[0], str) and args[0].strip():
            repo_id = args[0]
        elif len(args) == 0 and isinstance(kwargs.get("repo_id"), str) and kwargs["repo_id"].strip():
            repo_id = kwargs["repo_id"]
        else:
            _debug_log("bypass snapshot_download: reason=positional_args")
            return orig_fn(*args, **kwargs)

        if not _is_safe_cli_value(repo_id):
            _debug_log(f"bypass snapshot_download {repo_id}: reason=unsafe_repo_id")
            return orig_fn(*args, **kwargs)

        if not _is_valid_openface_repo_id(repo_id):
            _debug_log(f"bypass snapshot_download {repo_id}: reason=invalid_repo_id")
            return orig_fn(*args, **kwargs)

        reason = _snapshot_bypass_reason(hf_mod, kwargs)
        if reason is not None:
            _debug_log(f"bypass snapshot_download {repo_id}: reason={reason}")
            return orig_fn(*args, **kwargs)

        repo_type = (kwargs.get("repo_type") or "model").lower()
        if repo_type not in ("model", "dataset"):
            _debug_log(f"bypass snapshot_download {repo_id}: reason=unsupported_repo_type({repo_type})")
            return orig_fn(*args, **kwargs)

        eff_cache_dir = _resolve_cache_dir(hf_mod, kwargs)

        rev = kwargs.get("revision")
        pinned_sha = ""
        if rev not in (None, "", "main"):
            if _is_hex40(rev):
                pinned_sha = str(rev).lower()
            else:
                _debug_log(f"bypass snapshot_download {repo_id}: reason=non_main_revision({rev})")
                return orig_fn(*args, **kwargs)
        else:
            # If refs/main already exists on disk with a 40-hex commit SHA, pin OpenFace to
            # that exact commit so --no-clobber-ref never leaves HF serving stale files!
            existing_main = _read_existing_ref_main(eff_cache_dir, repo_type, repo_id)
            if existing_main:
                pinned_sha = existing_main

        allow_ok, include_patterns = _normalize_allow_patterns(kwargs.get("allow_patterns"))
        if not allow_ok:
            _debug_log(f"bypass snapshot_download {repo_id}: reason=unsupported_allow_patterns")
            return orig_fn(*args, **kwargs)

        if _is_miss_cached(repo_type, repo_id, pinned_sha):
            _debug_log(f"bypass snapshot_download {repo_id}: reason=miss_cache")
            return orig_fn(*args, **kwargs)

        pull_res, written_rev = _pull_snapshot_via_openface(
            repo_id,
            repo_type,
            eff_cache_dir,
            revision=pinned_sha,
            allow_patterns=include_patterns,
        )
        if pull_res is True:
            if (
                written_rev
                and _is_hex40(written_rev)
                and (not pinned_sha or written_rev.lower() == pinned_sha.lower())
            ):
                repo_dir = _repo_cache_dir(eff_cache_dir, repo_type, repo_id)
                snap_path = os.path.join(repo_dir, "snapshots", written_rev) if repo_dir else ""
                if snap_path and os.path.isdir(snap_path):
                    local_kwargs = dict(kwargs)
                    local_kwargs["revision"] = written_rev
                    local_kwargs["local_files_only"] = True
                    try:
                        return orig_fn(*args, **local_kwargs)
                    except Exception as exc:
                        _debug_log(f"snapshot_download local_files_only lookup failed for {repo_id}@{written_rev}: {exc}; falling back")
                else:
                    _debug_log(f"snapshot_download {repo_id}: snapshots/{written_rev} missing on disk; falling back")
            else:
                _debug_log(f"snapshot_download {repo_id}: missing or mismatched hf-cache-revision ({written_rev!r}); falling back")
        elif pull_res is False:
            _mark_miss(repo_type, repo_id, pinned_sha)

        return orig_fn(*args, **kwargs)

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
        _debug_log("install skipped: reason=disabled")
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

    orig_snap = getattr(mod, "snapshot_download", None)
    if callable(orig_snap) and not getattr(orig_snap, "_openface_wrapped", False):
        wrapped_snap = _make_snapshot_wrapper(orig_snap, mod)
        setattr(wrapped_snap, "_openface_wrapped", True)
        _patch_attr(mod, "snapshot_download", wrapped_snap)

        for mod_name in _PROPAGATE_MODULES:
            sub = sys.modules.get(mod_name)
            if sub is None:
                continue
            cur_snap = getattr(sub, "snapshot_download", None)
            if not callable(cur_snap) or getattr(cur_snap, "_openface_wrapped", False):
                continue
            if cur_snap is orig_snap:
                _patch_attr(sub, "snapshot_download", wrapped_snap, expected_orig=orig_snap)
            elif mod_name == "huggingface_hub._snapshot_download":
                sub_wrapped_snap = _make_snapshot_wrapper(cur_snap, mod)
                setattr(sub_wrapped_snap, "_openface_wrapped", True)
                _patch_attr(sub, "snapshot_download", sub_wrapped_snap)

    _installed = True
    return True


def uninstall(hf_mod: Any = None) -> bool:
    """Restore original huggingface_hub download functions across all patched modules."""
    global _installed, _finder_installed, _finder_instance
    while _patched_refs:
        target_mod, attr, orig = _patched_refs.pop()
        try:
            setattr(target_mod, attr, orig)
        except Exception:
            pass
    if _finder_instance is not None:
        try:
            sys.meta_path[:] = [f for f in sys.meta_path if f is not _finder_instance]
        except Exception:
            pass
        _finder_instance = None
    _finder_installed = False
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
    global _finder_installed, _finder_instance
    try:
        if is_disabled():
            _debug_log("auto_install skipped: reason=disabled")
            return
        if "huggingface_hub" in sys.modules:
            install()
            return
        if not _finder_installed:
            _finder_instance = _HFImportFinder()
            sys.meta_path.insert(0, _finder_instance)
            _finder_installed = True
    except Exception:
        pass
