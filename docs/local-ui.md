# OpenFace Local App (`openface ui`)

`openface ui` launches an embedded, zero-account browser dashboard baked directly into the single static `openface` binary. There is no Electron runtime, no cloud account, and no external telemetry — everything runs strictly on `127.0.0.1`.

## Launch

```bash
openface ui
```

Your default browser opens automatically to `http://127.0.0.1:8787` (if port `8787` is busy, OpenFace automatically falls back to an available loopback port).

## What's Inside the 3 Tabs

### 1. Discover & Download
- Search the live Ed25519-verified OpenFace catalog (`1,500+` models & datasets).
- One-click filters for **Official Orgs Only**, **GGUF Quants**, and **Tier-0 Flagships**.
- Pick a full repository or a single GGUF quant and download directly into your Hugging Face cache (`~/.cache/huggingface/hub`) or a custom folder with live job progress and per-file SHA-256 + Ed25519 witness verification.

### 2. Scan My PC (0 Extra Disk)
- Scans your existing local AI caches by SHA-256 (`~/.cache/huggingface/hub`, LM Studio, Ollama, ComfyUI, ModelScope, PirateFace, or any custom folder/NAS mount you type in).
- Matches verified OpenFace archives and seeds them via zero-copy symlinks (or automatic same-volume hardlinks on Windows without Developer Mode / Admin rights) — **zero bytes duplicated**.

### 3. My Seeder & Impact
- Start, pause, or stop the background `openface seed` daemon in one click.
- Set a polite upload bandwidth cap (`2 MB/s`, `5 MB/s`, `25 MB/s`, or `Unlimited`).
- View 100% local transfer stats (Today, 7-day, 30-day, Lifetime), your **14-day Daily Upload Delivery** bar chart, and **9 Local Milestones** (*Hello, Swarm*, *First Seed*, *100 GB Club*, *Terabyte Club*, *Heavy Hauler*, *Small but Mighty*, *Dependable*, *Quiet Guardian*, *First Rescue*) persisted in `seeder_stats.json` on your disk.

---

## CLI Flags

| Flag | Default | Description |
| :--- | :--- | :--- |
| `--addr` | `127.0.0.1:8787` | Loopback bind address (must be `127.0.0.1`, `[::1]`, or `localhost`; non-loopback addresses are rejected) |
| `--api` | `https://openface.co` | Catalog API base URL |
| `--home` | `~/.openface-seed` | State directory for the background `openface seed` daemon |
| `--data-dir` | *(auto-detected)* | Optional `openface-seeder` data directory for reading `seeder_stats.json` |
| `--trusted-witnesses` | *(pinned built-in keys)* | Optional comma-separated Ed25519 witness public keys (hex) |
| `--no-open` | `false` | Start the local dashboard without auto-opening a browser tab (useful over SSH port forwarding) |

### Accessing `openface ui` on a Headless Linux / NAS Box

Keep `--addr` strictly on loopback and forward it safely over SSH:

```bash
# On the remote server:
openface ui --addr 127.0.0.1:8787 --no-open

# On your laptop:
ssh -L 8787:127.0.0.1:8787 user@your-server
# Then open http://127.0.0.1:8787 locally
```

---

## Security Design

- **Loopback-Only Binding:** Refuses non-loopback interfaces so your local dashboard is never exposed to a LAN or public internet interface.
- **CSRF, Origin & DNS-Rebinding Protection:** Every mutating API call requires a per-session random CSRF token plus strict `Host`, `Origin`, `Sec-Fetch-Site`, and `Cross-Origin-Resource-Policy: same-origin` validation.
- **Process Isolation:** Child commands spawned by `openface ui` inherit a sanitized environment with sensitive BitTorrent RPC credentials stripped.
- **Zero Central Tracking:** All stats, transfer logs, and milestone progress stay strictly in local files on your machine.
