"""Unit tests for openface_ai huggingface_hub hook, PEP 427 wheel builder, and packing verifier."""

from __future__ import annotations

import base64
import hashlib
import io
import os
import pathlib
import sys
import tempfile
import types
import unittest
import zipfile
from unittest import mock

PYTHON_ROOT = pathlib.Path(__file__).resolve().parents[1]
REPO_ROOT = PYTHON_ROOT.parent
if str(PYTHON_ROOT) not in sys.path:
    sys.path.insert(0, str(PYTHON_ROOT))
SCRIPTS_ROOT = PYTHON_ROOT / "scripts"
if str(SCRIPTS_ROOT) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_ROOT))
SPEC_ROOT = REPO_ROOT / "spec"
if str(SPEC_ROOT) not in sys.path:
    sys.path.insert(0, str(SPEC_ROOT))

import openface_ai
import openface_ai.hf_hook as hf_hook
import build_wheels
import verify_packing


class FakeHFModule(types.SimpleNamespace):
    pass


class TestHFHook(unittest.TestCase):
    def setUp(self) -> None:
        hf_hook.clear_miss_cache()
        self._saved_env = dict(os.environ)
        for k in (
            "OPENFACE_DISABLE",
            "OPENFACE_HF_FIRST",
            "OPENFACE_HOOK_MODE",
            "OPENFACE_HOOK_P2P",
            "OPENFACE_HOOK_SEED",
            "OPENFACE_HOOK_ALLOW_ENV_TOKEN",
            "OPENFACE_HOOK_TIMEOUT",
            "OPENFACE_STALL_TIMEOUT",
            "OPENFACE_PULL_TIMEOUT",
            "OPENFACE_QUIET",
            "OPENFACE_DEBUG",
            "OPENFACE_BIN",
            "HF_TOKEN",
            "HUGGING_FACE_HUB_TOKEN",
            "HF_ENDPOINT",
            "HF_HOME",
        ):
            os.environ.pop(k, None)
        # Isolate from any real `hf auth login` token file on the host machine.
        self._token_dir = tempfile.TemporaryDirectory()
        os.environ["HF_TOKEN_PATH"] = os.path.join(self._token_dir.name, "token")

    def tearDown(self) -> None:
        self._token_dir.cleanup()
        os.environ.clear()
        os.environ.update(self._saved_env)
        hf_hook.clear_miss_cache()

    def test_stored_login_token_counts_as_auth(self) -> None:
        # M-7: `hf auth login` writes a token file; private repo IDs must not reach openface.co.
        self.assertFalse(hf_hook._has_env_auth())
        pathlib.Path(os.environ["HF_TOKEN_PATH"]).write_text("   \n", encoding="utf-8")
        self.assertFalse(hf_hook._has_env_auth())
        pathlib.Path(os.environ["HF_TOKEN_PATH"]).write_text("hf_stored_secret\n", encoding="utf-8")
        self.assertTrue(hf_hook._has_env_auth())
        # Env var expansion inside HF_HOME / HF_TOKEN_PATH (matching huggingface_hub/constants.py).
        os.environ["MY_CUSTOM_HF_DIR"] = self._token_dir.name
        os.environ.pop("HF_TOKEN_PATH", None)
        os.environ["HF_HOME"] = "$MY_CUSTOM_HF_DIR"
        self.assertTrue(hf_hook._has_env_auth())
        os.environ["OPENFACE_HOOK_ALLOW_ENV_TOKEN"] = "1"
        self.assertFalse(hf_hook._has_env_auth())

    def test_cli_which_ignores_cwd_and_relative_path(self) -> None:
        # L-2: Never execute an untrusted openface binary planted in the working directory,
        # drive-relative Windows paths, UNC shares, or our own Python console wrapper.
        from openface_ai import _cli

        self.assertFalse(_cli._is_windows_safe_abs_dir("\\Windows\\System32"))
        self.assertFalse(_cli._is_windows_safe_abs_dir("/foo"))
        self.assertFalse(_cli._is_windows_safe_abs_dir("\\\\evil-server\\share\\bin"))
        self.assertFalse(_cli._is_windows_safe_abs_dir("."))
        self.assertTrue(_cli._is_windows_safe_abs_dir("C:\\Program Files\\OpenFace"))

        with tempfile.TemporaryDirectory() as cwd_dir, tempfile.TemporaryDirectory() as bin_dir:
            bin_name = "openface.exe" if os.name == "nt" else "openface"
            planted = pathlib.Path(cwd_dir) / bin_name
            planted.write_text("#!/bin/sh\necho evil\n", encoding="utf-8")
            planted.chmod(0o755)

            real_bin = pathlib.Path(bin_dir) / bin_name
            real_bin.write_text("#!/bin/sh\necho ok\n", encoding="utf-8")
            real_bin.chmod(0o755)

            old_cwd = os.getcwd()
            try:
                os.chdir(cwd_dir)
                os.environ["PATH"] = "." + os.pathsep + ""
                self.assertIsNone(_cli._which_from_path_no_cwd("openface"))
                os.environ["PATH"] = "." + os.pathsep + f'"{bin_dir}"'
                self.assertEqual(_cli._which_from_path_no_cwd("openface"), str(real_bin))
            finally:
                os.chdir(old_cwd)

    def test_default_mode_uses_catalog_only_exact_file_and_no_clobber_ref(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            fake_bin = pathlib.Path(tmp) / "openface"
            fake_bin.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            fake_cached = pathlib.Path(tmp) / "sub" / "model.safetensors"
            fake_cached.parent.mkdir(parents=True, exist_ok=True)
            os.environ["OPENFACE_BIN"] = str(fake_bin)

            hf_calls = []
            cache_ready = {"ready": False}

            def orig_dl(repo_id: str, filename: str, **kwargs):
                hf_calls.append((repo_id, filename, kwargs))
                return "from-hf"

            def try_cache(repo_id: str, filename: str, **kwargs):
                return str(fake_cached) if cache_ready["ready"] else None

            fake_mod = FakeHFModule(
                hf_hub_download=orig_dl,
                try_to_load_from_cache=try_cache,
                constants=types.SimpleNamespace(HF_HUB_CACHE=tmp),
            )
            self.assertTrue(hf_hook.install(fake_mod))
            try:
                invoked_cmds = []

                def fake_run(cmd, **kwargs):
                    invoked_cmds.append((cmd, kwargs.get("env")))
                    fake_cached.write_bytes(b"verified-bytes")
                    cache_ready["ready"] = True
                    return types.SimpleNamespace(returncode=0)

                with mock.patch("subprocess.run", side_effect=fake_run):
                    result = fake_mod.hf_hub_download("Qwen/Qwen3-0.6B-FP8", "model.safetensors", subfolder="sub")

                self.assertEqual(result, str(fake_cached))
                self.assertEqual(len(hf_calls), 0)
                self.assertEqual(len(invoked_cmds), 1)
                cmd = invoked_cmds[0][0]
                self.assertIn("--catalog-only", cmd)
                self.assertIn("--hf-cache", cmd)
                self.assertIn("--no-clobber-ref", cmd)
                self.assertIn("--file", cmd)
                self.assertIn("sub/model.safetensors", cmd)
                self.assertIn("--out", cmd)
                self.assertIn(tmp, cmd)
                self.assertIn("--repo", cmd)
                self.assertIn("Qwen/Qwen3-0.6B-FP8", cmd)
                self.assertIn("--no-seed", cmd)
                self.assertNotIn("--include", cmd)
            finally:
                hf_hook.uninstall(fake_mod)

    def test_40_hex_revision_passed_through_for_snapshot_download(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            fake_bin = pathlib.Path(tmp) / "openface"
            fake_bin.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            fake_cached = pathlib.Path(tmp) / "config.json"
            os.environ["OPENFACE_BIN"] = str(fake_bin)
            commit_sha = "a" * 40
            cache_ready = {"ready": False}

            fake_mod = FakeHFModule(
                hf_hub_download=lambda *a, **kw: "from-hf",
                try_to_load_from_cache=lambda **kw: str(fake_cached) if cache_ready["ready"] else None,
            )
            self.assertTrue(hf_hook.install(fake_mod))
            try:
                seen_cmds = []

                def fake_run(cmd, **kwargs):
                    seen_cmds.append(cmd)
                    fake_cached.write_bytes(b"{}")
                    cache_ready["ready"] = True
                    return types.SimpleNamespace(returncode=0)

                with mock.patch("subprocess.run", side_effect=fake_run):
                    out = fake_mod.hf_hub_download("Qwen/Qwen3-0.6B-FP8", "config.json", revision=commit_sha)
                self.assertEqual(out, str(fake_cached))
                self.assertIn("--revision", seen_cmds[0])
                self.assertIn(commit_sha, seen_cmds[0])

                # Non-main branch names must still bypass straight to Hugging Face.
                with mock.patch("subprocess.run") as run_mock:
                    self.assertEqual(
                        fake_mod.hf_hub_download("Qwen/Qwen3-0.6B-FP8", "config.json", revision="fp16-branch"),
                        "from-hf",
                    )
                    run_mock.assert_not_called()
            finally:
                hf_hook.uninstall(fake_mod)

    def test_gated_token_env_token_local_dir_and_custom_endpoint_bypass(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            fake_bin = pathlib.Path(tmp) / "openface"
            fake_bin.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            os.environ["OPENFACE_BIN"] = str(fake_bin)

            def orig_dl(repo_id: str, filename: str, *args, **kwargs):
                if kwargs.get("token") == "hf_secret":
                    raise PermissionError("401 Unauthorized: gated repo")
                return "from-hf"

            fake_mod = FakeHFModule(hf_hub_download=orig_dl, try_to_load_from_cache=lambda **kw: None)
            self.assertTrue(hf_hook.install(fake_mod))
            try:
                with mock.patch("subprocess.run") as run_mock:
                    # Explicit token -> bypasses and preserves 401
                    with self.assertRaises(PermissionError):
                        fake_mod.hf_hub_download("meta-llama/Llama-Gated", "config.json", token="hf_secret")
                    # local_dir -> bypasses so custom local layout is untouched
                    self.assertEqual(fake_mod.hf_hub_download("org/m", "config.json", local_dir=tmp), "from-hf")
                    # dry_run=True (huggingface_hub 2.x) -> bypasses so DryRunFileInfo is preserved
                    self.assertEqual(fake_mod.hf_hub_download("org/m", "config.json", dry_run=True), "from-hf")
                    # Extra positional arg -> bypasses safely
                    self.assertEqual(fake_mod.hf_hub_download("org/m", "config.json", "sub"), "from-hf")
                    # Custom endpoint kwarg -> bypasses
                    self.assertEqual(fake_mod.hf_hub_download("org/m", "config.json", endpoint="http://127.0.0.1:8081"), "from-hf")
                    # Custom HF_ENDPOINT env -> bypasses
                    os.environ["HF_ENDPOINT"] = "http://127.0.0.1:8081"
                    self.assertEqual(fake_mod.hf_hub_download("org/m", "config.json"), "from-hf")
                    os.environ.pop("HF_ENDPOINT", None)
                    # Env HF_TOKEN -> bypasses by default so private repo IDs never leak to openface.co
                    os.environ["HF_TOKEN"] = "hf_env_secret"
                    self.assertEqual(fake_mod.hf_hub_download("private-org/secret", "config.json"), "from-hf")
                    run_mock.assert_not_called()

                # With OPENFACE_HOOK_ALLOW_ENV_TOKEN=1, subprocess still strips HF_TOKEN from child env!
                os.environ["OPENFACE_HOOK_ALLOW_ENV_TOKEN"] = "1"
                captured_envs = []

                def fake_run(cmd, **kwargs):
                    captured_envs.append(kwargs.get("env", {}))
                    return types.SimpleNamespace(returncode=1)

                with mock.patch("subprocess.run", side_effect=fake_run):
                    fake_mod.hf_hub_download("public-org/model", "config.json")
                self.assertEqual(len(captured_envs), 1)
                self.assertNotIn("HF_TOKEN", captured_envs[0])
                self.assertNotIn("HUGGING_FACE_HUB_TOKEN", captured_envs[0])
            finally:
                hf_hook.uninstall(fake_mod)

    def test_submodule_propagation_and_clean_uninstall(self) -> None:
        orig_dl = lambda repo_id, filename, **kw: "orig"
        fake_hf = FakeHFModule(hf_hub_download=orig_dl, try_to_load_from_cache=lambda **kw: None)
        fake_snap = FakeHFModule(hf_hub_download=orig_dl)
        fake_tr = FakeHFModule(hf_hub_download=orig_dl)

        with mock.patch.dict(
            sys.modules,
            {
                "huggingface_hub": fake_hf,
                "huggingface_hub._snapshot_download": fake_snap,
                "transformers.utils.hub": fake_tr,
            },
        ):
            self.assertTrue(hf_hook.install(fake_hf))
            self.assertTrue(getattr(fake_hf.hf_hub_download, "_openface_wrapped", False))
            self.assertTrue(getattr(fake_snap.hf_hub_download, "_openface_wrapped", False))
            self.assertTrue(getattr(fake_tr.hf_hub_download, "_openface_wrapped", False))
            hf_hook.uninstall(fake_hf)
            self.assertIs(fake_hf.hf_hub_download, orig_dl)
            self.assertIs(fake_snap.hf_hub_download, orig_dl)
            self.assertIs(fake_tr.hf_hub_download, orig_dl)

    def test_miss_falls_back_to_hf_and_only_exit_44_caches_repo_miss(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            fake_bin = pathlib.Path(tmp) / "openface"
            fake_bin.write_text("#!/bin/sh\nexit 44\n", encoding="utf-8")
            os.environ["OPENFACE_BIN"] = str(fake_bin)

            hf_calls = []

            def orig_dl(repo_id: str, filename: str, **kwargs):
                hf_calls.append(filename)
                return f"/hf/{filename}"

            fake_mod = FakeHFModule(hf_hub_download=orig_dl, try_to_load_from_cache=lambda **kw: None)
            self.assertTrue(hf_hook.install(fake_mod))
            try:
                # Exit code 44 (repo not in catalog) MUST cache the repo miss.
                with mock.patch("subprocess.run", return_value=types.SimpleNamespace(returncode=44)) as run_mock:
                    self.assertEqual(fake_mod.hf_hub_download("unindexed/repo", "a.json"), "/hf/a.json")
                    self.assertEqual(fake_mod.hf_hub_download("unindexed/repo", "b.json"), "/hf/b.json")
                    self.assertEqual(run_mock.call_count, 1)
                    self.assertEqual(hf_calls, ["a.json", "b.json"])

                # Exit code 1 (optional file like chat_template.jinja missing from manifest) MUST NOT
                # poison the repo miss cache; subsequent weight download still calls OpenFace!
                fake_weight = pathlib.Path(tmp) / "model.safetensors"
                cache_ready = {"ready": False}
                fake_mod.try_to_load_from_cache = lambda **kw: str(fake_weight) if cache_ready["ready"] else None
                seen_files = []

                def fake_run_indexed(cmd, **kwargs):
                    req_file = cmd[cmd.index("--file") + 1]
                    seen_files.append(req_file)
                    if req_file in ("chat_template.jinja", "adapter_config.json"):
                        return types.SimpleNamespace(returncode=1)
                    fake_weight.write_bytes(b"weights")
                    cache_ready["ready"] = True
                    return types.SimpleNamespace(returncode=0)

                with mock.patch("subprocess.run", side_effect=fake_run_indexed):
                    self.assertEqual(fake_mod.hf_hub_download("indexed/model", "chat_template.jinja"), "/hf/chat_template.jinja")
                    self.assertEqual(fake_mod.hf_hub_download("indexed/model", "adapter_config.json"), "/hf/adapter_config.json")
                    self.assertFalse(hf_hook._is_miss_cached("model", "indexed/model", ""))
                    self.assertEqual(fake_mod.hf_hub_download("indexed/model", "model.safetensors"), str(fake_weight))
                self.assertEqual(seen_files, ["chat_template.jinja", "adapter_config.json", "model.safetensors"])
            finally:
                hf_hook.uninstall(fake_mod)

    def test_debug_logs_exact_bypass_reasons(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            fake_bin = pathlib.Path(tmp) / "openface"
            fake_bin.write_text("#!/bin/sh\nexit 44\n", encoding="utf-8")
            os.environ["OPENFACE_BIN"] = str(fake_bin)
            os.environ["OPENFACE_DEBUG"] = "1"

            fake_mod = FakeHFModule(
                hf_hub_download=lambda repo_id, filename, **kw: f"/hf/{filename}",
                try_to_load_from_cache=lambda **kw: None,
            )
            self.assertTrue(hf_hook.install(fake_mod))
            try:
                # 1. disabled
                os.environ["OPENFACE_DISABLE"] = "1"
                buf = io.StringIO()
                with mock.patch.object(sys, "stderr", buf):
                    fake_mod.hf_hub_download("org/m", "config.json")
                self.assertIn("reason=disabled", buf.getvalue())
                os.environ.pop("OPENFACE_DISABLE", None)

                # 2. gated (explicit token)
                buf = io.StringIO()
                with mock.patch.object(sys, "stderr", buf):
                    fake_mod.hf_hub_download("meta-llama/Llama", "config.json", token="hf_secret")
                self.assertIn("reason=gated", buf.getvalue())

                # 3. hf_token (env HF_TOKEN)
                os.environ["HF_TOKEN"] = "hf_env_tok"
                buf = io.StringIO()
                with mock.patch.object(sys, "stderr", buf):
                    fake_mod.hf_hub_download("org/private", "config.json")
                self.assertIn("reason=hf_token", buf.getvalue())
                os.environ.pop("HF_TOKEN", None)

                # 4. miss_cache (after exit 44)
                hf_hook._mark_miss("model", "unindexed/repo", "")
                buf = io.StringIO()
                with mock.patch.object(sys, "stderr", buf):
                    fake_mod.hf_hub_download("unindexed/repo", "model.safetensors")
                self.assertIn("reason=miss_cache", buf.getvalue())
            finally:
                hf_hook.uninstall(fake_mod)

    def test_stall_timeout_progress_reset_hard_ceiling_and_tty_streaming(self) -> None:
        real_popen = hf_hook.subprocess.Popen

        def py_popen(cmd, *args, **kwargs):
            if isinstance(cmd, (list, tuple)) and cmd and str(cmd[0]).endswith(".py"):
                cmd = [sys.executable, str(cmd[0]), *cmd[1:]]
            return real_popen(cmd, *args, **kwargs)

        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(hf_hook.subprocess, "Popen", side_effect=py_popen):
            # 1. Active progress ticks reset the stall timer so total runtime (>1.2s) > stall timeout (0.8s) succeeds!
            prog_script = pathlib.Path(tmp) / "fake_progress.py"
            prog_script.write_text(
                "import sys, time\n"
                "for pct in (15, 30, 50, 70, 85, 100):\n"
                "    sys.stderr.write(f'progress {pct}%\\n')\n"
                "    sys.stderr.flush()\n"
                "    time.sleep(0.2)\n"
                "sys.exit(0)\n",
                encoding="utf-8",
            )
            os.environ["OPENFACE_BIN"] = str(prog_script)
            os.environ["OPENFACE_STALL_TIMEOUT"] = "0.8"
            os.environ["OPENFACE_PULL_TIMEOUT"] = "0"

            class TTYStringIO(io.StringIO):
                def isatty(self) -> bool:
                    return True

            tty_buf = TTYStringIO()
            with mock.patch.object(sys, "stderr", tty_buf):
                res = hf_hook._pull_via_openface("org/big-model", "weights.safetensors", "model", tmp)
            self.assertIs(res, True)
            self.assertIn("progress 100%", tty_buf.getvalue())

            # With OPENFACE_QUIET=1, TTY progress output is suppressed.
            os.environ["OPENFACE_QUIET"] = "1"
            quiet_buf = TTYStringIO()
            with mock.patch.object(sys, "stderr", quiet_buf):
                res_q = hf_hook._pull_via_openface("org/big-model", "weights.safetensors", "model", tmp)
            self.assertIs(res_q, True)
            self.assertEqual(quiet_buf.getvalue(), "")
            os.environ.pop("OPENFACE_QUIET", None)

            # 2. Hard wall-clock ceiling (OPENFACE_PULL_TIMEOUT) terminates even active output.
            os.environ["OPENFACE_STALL_TIMEOUT"] = "5"
            os.environ["OPENFACE_PULL_TIMEOUT"] = "0.5"
            with mock.patch.object(sys, "stderr", io.StringIO()):
                res_hard = hf_hook._pull_via_openface("org/big-model", "weights.safetensors", "model", tmp)
            self.assertIsNone(res_hard)

            # 3. Silent hang aborts cleanly on OPENFACE_STALL_TIMEOUT and returns None (no repo blacklist).
            hang_script = pathlib.Path(tmp) / "fake_hang.py"
            hang_script.write_text(
                "import time\n"
                "time.sleep(10)\n",
                encoding="utf-8",
            )
            os.environ["OPENFACE_BIN"] = str(hang_script)
            os.environ["OPENFACE_STALL_TIMEOUT"] = "0.3"
            os.environ["OPENFACE_PULL_TIMEOUT"] = "0"
            res_stall = hf_hook._pull_via_openface("org/hung-model", "weights.safetensors", "model", tmp)
            self.assertIsNone(res_stall)
            self.assertFalse(hf_hook._is_miss_cached("model", "org/hung-model", ""))

    def test_keyboard_interrupt_terminates_child_and_incremental_utf8_decoding(self) -> None:
        # 1. KeyboardInterrupt while waiting must terminate & reap the child process (no orphan)
        #    and join the reader thread before closing pipe.
        spawned: list[hf_hook.subprocess.Popen[bytes]] = []
        real_popen = hf_hook.subprocess.Popen

        def tracking_popen(cmd, *args, **kwargs):
            self.assertEqual(kwargs.get("bufsize"), 0)
            p = real_popen(cmd, *args, **kwargs)
            spawned.append(p)
            return p

        # Raise KeyboardInterrupt specifically on eof_event.wait(timeout=...) inside the poll loop,
        # not on threading.Thread.start()'s internal Event.wait().
        orig_wait = hf_hook.threading.Event.wait

        def interrupt_on_poll_wait(self_ev, timeout=None):
            if timeout is not None:
                raise KeyboardInterrupt
            return orig_wait(self_ev, timeout=timeout)

        with mock.patch.object(hf_hook.subprocess, "Popen", side_effect=tracking_popen):
            with mock.patch.object(hf_hook.threading.Event, "wait", new=interrupt_on_poll_wait):
                with self.assertRaises(KeyboardInterrupt):
                    hf_hook._run_with_stall_timeout(
                        [sys.executable, "-c", "import time; time.sleep(30)"],
                        env=os.environ.copy(),
                        stall_timeout=10.0,
                        hard_timeout=0.0,
                        quiet=True,
                    )
        self.assertEqual(len(spawned), 1)
        self.assertIsNotNone(spawned[0].poll(), "child process was orphaned on KeyboardInterrupt")
        self.assertTrue(spawned[0].stdout is not None and spawned[0].stdout.closed)

        # 2. Multi-byte UTF-8 progress glyphs (█/░) split across chunk boundaries must decode
        #    cleanly via codecs.getincrementaldecoder without U+FFFD replacement characters.
        glyph_bytes = ("[██████████░░░░░░░░░░] 50.0%\n").encode("utf-8")
        # Split right in the middle of 3-byte UTF-8 glyphs!
        chunks = [glyph_bytes[i : i + 2] for i in range(0, len(glyph_bytes), 2)]

        class SplitPipe:
            def __init__(self, parts: list[bytes]) -> None:
                self._parts = list(parts)
                self.closed = False

            def read(self, n: int = 4096) -> bytes:
                if self._parts:
                    return self._parts.pop(0)
                return b""

            def close(self) -> None:
                self.closed = True

        class FakeProc:
            def __init__(self) -> None:
                self.stdout = SplitPipe(chunks)
                self._done = False

            def poll(self) -> int | None:
                return 0 if not self.stdout._parts else None

            def terminate(self) -> None:
                self._done = True

            def wait(self, timeout: float | None = None) -> int:
                return 0

        class TTYStringIO(io.StringIO):
            def isatty(self) -> bool:
                return True

        tty_buf = TTYStringIO()
        fake_proc = FakeProc()
        with mock.patch.object(hf_hook.subprocess, "Popen", return_value=fake_proc):
            with mock.patch.object(sys, "stderr", tty_buf):
                rc = hf_hook._run_with_stall_timeout(
                    ["fake-openface"],
                    env=os.environ.copy(),
                    stall_timeout=5.0,
                    hard_timeout=0.0,
                    quiet=False,
                )
        self.assertEqual(rc, 0)
        self.assertTrue(fake_proc.stdout.closed)
        self.assertEqual(tty_buf.getvalue(), "[██████████░░░░░░░░░░] 50.0%\n")
        self.assertNotIn("\ufffd", tty_buf.getvalue())

    def test_openface_ai_status_dict(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            fake_bin = pathlib.Path(tmp) / "openface"
            fake_bin.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            os.environ["OPENFACE_BIN"] = str(fake_bin)

            fake_mod = FakeHFModule(
                hf_hub_download=lambda *a, **kw: "ok",
                try_to_load_from_cache=lambda **kw: None,
            )
            hf_hook.uninstall(fake_mod)
            st0 = openface_ai.status()
            self.assertEqual(
                set(st0.keys()),
                {"version", "binary_path", "hook_active", "disabled", "hf_first", "hf_token_detected", "debug"},
            )
            self.assertEqual(st0["version"], openface_ai.__version__)
            self.assertEqual(st0["binary_path"], str(fake_bin))
            self.assertFalse(st0["hook_active"])
            self.assertFalse(st0["disabled"])
            self.assertFalse(st0["hf_first"])
            self.assertFalse(st0["hf_token_detected"])
            self.assertFalse(st0["debug"])

            self.assertTrue(hf_hook.install(fake_mod))
            try:
                os.environ["OPENFACE_HF_FIRST"] = "1"
                os.environ["OPENFACE_DEBUG"] = "1"
                os.environ["HF_TOKEN"] = "hf_test_token"
                st1 = openface_ai.status()
                self.assertTrue(st1["hook_active"])
                self.assertTrue(st1["hf_first"])
                self.assertTrue(st1["debug"])
                self.assertTrue(st1["hf_token_detected"])
                self.assertFalse(st1["disabled"])

                os.environ["OPENFACE_DISABLE"] = "1"
                st2 = openface_ai.status()
                self.assertTrue(st2["disabled"])
                self.assertFalse(st2["hook_active"])
            finally:
                hf_hook.uninstall(fake_mod)

    def test_disable_and_hf_first_env_flags(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            fake_bin = pathlib.Path(tmp) / "openface"
            fake_bin.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            fake_cached = pathlib.Path(tmp) / "rescued.safetensors"
            os.environ["OPENFACE_BIN"] = str(fake_bin)

            cache_ready = {"ready": False}

            def failing_hf(repo_id: str, filename: str, **kwargs):
                raise RuntimeError("HF 404 Not Found")

            def try_cache(repo_id: str, filename: str, **kwargs):
                return str(fake_cached) if cache_ready["ready"] else None

            fake_mod = FakeHFModule(hf_hub_download=failing_hf, try_to_load_from_cache=try_cache)
            self.assertTrue(hf_hook.install(fake_mod))
            try:
                os.environ["OPENFACE_DISABLE"] = "1"
                with mock.patch("subprocess.run") as run_mock:
                    with self.assertRaises(RuntimeError):
                        fake_mod.hf_hub_download("org/rescued", "rescued.safetensors")
                    run_mock.assert_not_called()

                os.environ.pop("OPENFACE_DISABLE", None)
                os.environ["OPENFACE_HF_FIRST"] = "1"

                def fake_run(cmd, **kwargs):
                    fake_cached.write_bytes(b"rescued-weights")
                    cache_ready["ready"] = True
                    return types.SimpleNamespace(returncode=0)

                with mock.patch("subprocess.run", side_effect=fake_run):
                    res = fake_mod.hf_hub_download("org/rescued", "rescued.safetensors")
                self.assertEqual(res, str(fake_cached))
            finally:
                hf_hook.uninstall(fake_mod)


class TestWheelBuilder(unittest.TestCase):
    def test_pep440_normalization_and_link_rewriting(self) -> None:
        self.assertEqual(build_wheels.normalize_pep440_version("v0.4.0"), "0.4.0")
        self.assertEqual(build_wheels.normalize_pep440_version("v0.4.0-rc.1"), "0.4.0rc1")
        self.assertEqual(build_wheels.normalize_pep440_version("v0.4.0-beta.2"), "0.4.0b2")
        with self.assertRaises(ValueError):
            build_wheels.normalize_pep440_version("v0.4.0-dirty+bad")

        md = "See [Guide](docs/node-setup.md) and [Site](https://openface.co) and [Anchor](#top)."
        rewritten = build_wheels.rewrite_relative_links(md, "v0.4.0")
        self.assertIn("https://github.com/openface-ai/openface/blob/v0.4.0/docs/node-setup.md", rewritten)
        self.assertIn("https://openface.co", rewritten)
        self.assertIn("(#top)", rewritten)

    def test_build_wheel_expanded_pep427_tags_musllinux_and_create_system(self) -> None:
        plat_tags = [p[1] for p in build_wheels.PLATFORM_MAP]
        self.assertIn("musllinux_1_1_x86_64", plat_tags)
        self.assertIn("musllinux_1_1_aarch64", plat_tags)
        self.assertIn("macosx_12_0_x86_64", plat_tags)
        self.assertIn("macosx_12_0_arm64", plat_tags)

        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = pathlib.Path(tmp)
            dist_dir = tmp_path / "dist"
            out_dir = tmp_path / "wheels"
            dist_dir.mkdir()
            (dist_dir / "openface-linux-amd64").write_bytes(b"\x7fELF-fake-openface-binary")

            whl_linux = build_wheels.build_wheel(
                version="v0.4.0",
                binary_path=dist_dir / "openface-linux-amd64",
                platform_tag="manylinux_2_17_x86_64.manylinux2014_x86_64",
                dest_bin_name="openface",
                executable=True,
                pkg_root=PYTHON_ROOT,
                out_dir=out_dir,
                readme_text="# OpenFace\n[Spec](spec/CANONICAL_PACKING.md)\n",
            )
            self.assertTrue(whl_linux.is_file())
            with zipfile.ZipFile(whl_linux, "r") as zf:
                wheel_txt = zf.read("openface_ai-0.4.0.dist-info/WHEEL").decode("utf-8")
                tag_lines = [ln for ln in wheel_txt.splitlines() if ln.startswith("Tag: ")]
                self.assertEqual(
                    tag_lines,
                    [
                        "Tag: py3-none-manylinux_2_17_x86_64",
                        "Tag: py3-none-manylinux2014_x86_64",
                    ],
                )

                meta_txt = zf.read("openface_ai-0.4.0.dist-info/METADATA").decode("utf-8")
                self.assertIn("Classifier: License :: OSI Approved :: MIT License", meta_txt)
                self.assertIn("Keywords: ", meta_txt)
                self.assertIn("https://github.com/openface-ai/openface/blob/v0.4.0/spec/CANONICAL_PACKING.md", meta_txt)

                bin_info = zf.getinfo("openface_ai/bin/openface")
                self.assertEqual(bin_info.create_system, 3)
                unix_mode = (bin_info.external_attr >> 16) & 0o777
                self.assertEqual(unix_mode, 0o755)

                record_lines = zf.read("openface_ai-0.4.0.dist-info/RECORD").decode("utf-8").strip().splitlines()
                for line in record_lines:
                    arc, digest, sz = line.split(",")
                    if arc.endswith("/RECORD"):
                        self.assertEqual(digest, "")
                        continue
                    raw = zf.read(arc)
                    want = "sha256=" + base64.urlsafe_b64encode(hashlib.sha256(raw).digest()).rstrip(b"=").decode("ascii")
                    self.assertEqual(digest, want, f"RECORD hash mismatch for {arc}")
                    self.assertEqual(int(sz), len(raw), f"RECORD size mismatch for {arc}")


class TestPackingVerifierHardening(unittest.TestCase):
    def test_strict_bdecode_rejects_non_canonical_and_duplicate_keys(self) -> None:
        bad_payloads = [
            b"i-0e",                 # negative zero
            b"i01e",                 # leading zero
            b"i+1e",                 # plus sign
            b"i1_0e",                # python underscore literal
            b"01:a",                 # leading zero length
            b"5:abc",                # truncated byte string
            b"d1:bi1e1:ai2ee",       # unsorted dict keys
            b"d1:ai1e1:ai2ee",       # duplicate dict keys
            b"l" * 70 + b"e" * 70,   # excessive recursion depth
        ]
        for payload in bad_payloads:
            with self.assertRaises(ValueError, msg=f"expected ValueError for {payload!r}"):
                verify_packing.bdecode(payload)

    def test_bdecode_torrent_rejects_duplicate_info_key_differential(self) -> None:
        dup_info = b"d4:infod1:ai1ee4:infod1:ai2eee"
        with self.assertRaises(ValueError):
            verify_packing.bdecode_torrent(dup_info)

    def test_verify_torrent_rejects_spurious_trailing_pad(self) -> None:
        piece_len = 262144
        data = b"hello"
        root_hash, _ = verify_packing.merkle_file(data, piece_len)
        v1_piece = hashlib.sha1(data).digest()
        bad_torrent = verify_packing.bencode(
            {
                b"info": {
                    b"file tree": {b"a.bin": {b"": {b"length": len(data), b"pieces root": root_hash}}},
                    b"files": [
                        {b"length": len(data), b"path": [b"a.bin"]},
                        {b"attr": b"p", b"length": piece_len - len(data), b"path": [b".pad", str(piece_len - len(data)).encode("ascii")]},
                    ],
                    b"meta version": 2,
                    b"name": b"org--badpad@1234",
                    b"piece length": piece_len,
                    b"pieces": v1_piece,
                },
                b"piece layers": {},
            }
        )
        with self.assertRaises(ValueError):
            verify_packing.verify_torrent_bytes(bad_torrent, "spurious-pad")


if __name__ == "__main__":
    unittest.main()
