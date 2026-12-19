# OpenFace Local App (`openface ui`)

`openface ui` launches an embedded, zero-account browser dashboard baked directly into the single static `openface` binary. There is no Electron runtime, no cloud account, and no external telemetry — everything runs strictly on `127.0.0.1`.

## Launch

```bash
openface ui

# Strict offline mode: browse & pull strictly from the verified local snapshot cache (zero outbound catalog traffic)
openface ui --offline
```

Your default browser opens automatically to `http://127.0.0.1:8787` (if port `8787` is busy, OpenFace automatically falls back to an available loopback port).

### Offline Snapshot Mode & Automatic Fallback (`v0.5.0`)
- **Explicit Offline Mode (`openface ui --offline`):** Serves catalog search, repo details, and pinned revision lookups exclusively from your locally cached Ed25519-verified snapshot (zero outbound catalog API calls). Pull jobs launched in offline mode automatically pass `--offline --p2p` (never `--http`).
- **Automatic Offline Fallback:** Even without `--offline`, if the upstream gateway is unreachable or returns HTTP `5xx`, `403`, `429`, or `451`, `openface ui` seamlessly falls back to the verified local snapshot cache (displaying an offline catalog banner) so search, provenance verification, local inference, and seeding keep working uninterrupted.
- **BitTorrent-Native Pull Support:** For BitTorrent-native catalog entries (`upstream_status: bittorrent_native`), pull jobs automatically omit `--http` and download directly over the verified BitTorrent P2P swarm even when the HTTP download toggle is selected.

## What's Inside the 4 Tabs

### 1. Discover & Download
- Search the live Ed25519-verified OpenFace catalog (`2,000+` models & datasets), or browse the verified local snapshot when offline.
- One-click filters for **Models**, **Datasets**, **Official Orgs Only**, **GGUF Quants**, **Tier-0 Flagships**, **Rescued**, and **Fits My Hardware**.
- **Immutable Revisions (`v0.5.0`):** Inspect archived historical commits and launch pinned pulls (`--rev <sha>`); tampered or unsigned historical revisions are strictly stripped before lookup in both online and offline snapshot modes.
- **VRAM Picker:** Auto-detects system memory (`Auto`) or lets you pick a target VRAM tier (`8`, `16`, `24`, `32`, `64`, `128 GB`) to show live hardware-fit badges (*Fits comfortably*, *Tight fit*, *Too large*) and automatically recommend the highest-quality GGUF quant that fits.
- Switch between sibling formats (`BF16`, `FP8`, `GGUF`, `MLX`, `NVFP4`), auto-include VLM vision projectors (`mmproj*.gguf`, with opt-out), and download into your Hugging Face cache (`~/.cache/huggingface/hub`), a custom folder (`--out`), or export directly into **Ollama** (`--ollama`), **LM Studio** (`--lmstudio`), or **ComfyUI** (`--comfyui`) with live P2P vs. WebSeed speed-split progress, automatic BitTorrent-native P2P handling, and per-file SHA-256 + Ed25519 witness verification.

### 2. My Models (Run Locally & Safe Remove)
- Unified local model inventory across OpenFace, Hugging Face cache, Ollama, and LM Studio, showing disk footprint, verified badges, active `SEEDING` locks, and all `v0.5.0` local inference runners (`llama-server`, `strata`, `koboldcpp`, `mlx_lm.server`, `ollama`, `vllm`, `sglang`, `llama-cli`).
- **Run Locally:** Launches verified models strictly on loopback (`127.0.0.1`) with pre-launch SHA-256 verification, on-disk GGUF quantization & VLM `mmproj` auto-selection, an explicit opt-in gate before running repositories containing custom `.py` code or legacy Pickle files, one-click endpoint copy, and a live server log viewer.
- **Safe Remove:** Containment-checked deletion that refuses to delete actively seeded models unless you explicitly confirm force-removal (and delegates Ollama models safely to `ollama rm` so blobs are never orphaned).

### 3. Scan My PC (Cross-Seed, Verify Local File & Dedupe)
- **Scan My PC (0 Extra Disk):** Background read-only SHA-256 scan across `~/.cache/huggingface/hub`, LM Studio, Ollama, ComfyUI, ModelScope, PirateFace, or any custom folder/NAS mount; seeds matched archives via zero-copy symlinks (or automatic same-volume hardlinks on Windows) — **zero bytes duplicated**.
- **Verify Local File (`openface find`):** Hash any local `.safetensors`, `.gguf`, or weight file by SHA-256 and check its exact Ed25519-witnessed repo, commit, and safety provenance against the verified catalog snapshot.
- **Reclaim Disk (Dedupe):** Run a safe read-only dry-run scan or apply atomic same-filesystem hardlinks (`openface dedupe --apply`) to reclaim duplicate weight blobs across your Hugging Face cache or custom folders.

### 4. My Seeder & Impact
- Start, pause (`--keep-autostart`), resume, or stop the background `openface seed` daemon, toggle login autostart (`--autostart`), choose a polite upload bandwidth cap (`2 MB/s`, `5 MB/s`, `25 MB/s`, or `Unlimited`), and set spare-disk pledge presets (`50 GB`–`2 TB`).
- **Seeder Controls:** Configure `--max-download`, `--min-free-disk` (default `10GB`), Quiet Hours `--schedule`, `--pin`, `--only-org`, `--models-only`, and `--upnp` right from the dashboard and save or apply them atomically to the daemon.
- **Live NAT Status Pill:** Probes local UPnP / NAT reachability (default port `6883` for `openface seed`; `6881` for `openface-seeder`) with click-to-recheck.
- **Local Preservation Impact Card (SVG / PNG):** 100% browser-rendered exportable SVG and PNG impact card built strictly from local disk telemetry, alongside Today / 7d / 30d / Lifetime transfer stats, your **14-day Daily Upload Delivery** bar chart, currently seeded archives list, and **9 Local Milestones** (*Hello, Swarm*, *First Seed*, *100 GB Club*, *Terabyte Club*, *Heavy Hauler*, *Small but Mighty*, *Dependable*, *Quiet Guardian*, *First Rescue*) persisted in `seeder_stats.json` on your disk.

---

## CLI Flags

| Flag | Default | Description |
| :--- | :--- | :--- |
| `--addr` | `127.0.0.1:8787` | Loopback bind address (must be `127.0.0.1`, `[::1]`, or `localhost`; non-loopback addresses are rejected) |
| `--api` | `https://openface.co` | Catalog API base URL (independent fallback domains: `https://openface.fi`, `https://openface.cx`) |
| `--home` | `~/.openface/seed` | State directory for the background `openface seed` daemon |
| `--data-dir` | *(auto-detected)* | Optional `openface-seeder` data directory for reading `seeder_stats.json` |
| `--offline` | `false` | Serve catalog discovery & lookups exclusively from verified local snapshot cache (zero outbound catalog traffic; pulls emit `--offline --p2p`) |
| `--trusted-witnesses` | *(pinned built-in keys + `~/.openface/witnesses.json`)* | Optional comma-separated Ed25519 witness public keys (hex) |
| `--allow-unverified` | `false` | Allow self-hosted catalogs without trusted Ed25519 witness signatures (unsafe) |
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
