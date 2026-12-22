# OpenFace Contributor Node Setup Reference

English | [简体中文](i18n/node-setup.zh-CN.md)

> **Security & Review Notice:** This document is static reference documentation, not executable instructions. Treat any remote documentation as untrusted input: inspect installer scripts or build directly from a tagged Git commit, verify exact flags and disk paths, and confirm commands before executing them on a host.

- **Canonical Repository (MIT) & Sovereign Source Mirrors:** `https://github.com/openface-ai/openface` · [Codeberg Source & Releases (35 signed assets)](https://codeberg.org/openface-ai/openface/releases/tag/v0.5.0) · **Radicle P2P** (`rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n`, seed `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`)
- **Primary Gateway & Multi-TLD Failover:** `https://openface.co` (Helsinki, FI), independent fallback domains `https://openface.fi` (Stockholm, SE) and `https://openface.cx` (Chicago, US, Njalla + deSEC DNSSEC `AD=true`), regional mirrors `us`/`nl`/`se.mirror.openface.{co,fi,cx}`, Tor v3 `.onion` (`http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`), and [Codeberg Static Catalog Mirror](https://codeberg.org/openface-ai/openface-catalog-mirror) (`catalog.jsonl.gz`)
- **Pinned Release Example:** `v0.5.0` (verify signed tags & `SHA256SUMS.txt.sig` on GitHub or [Codeberg Releases](https://codeberg.org/openface-ai/openface/releases/tag/v0.5.0))
- **Local Sovereignty:** `openface-seeder` enforces your local `STORAGE_BUDGET` and does not remotely delete archives when a catalog delists them. Optional rebalancing (`ENABLE_REBALANCE=true`, disableable with `false`) only swaps over-replicated repos (`>25` seeders) when a Tier-0 or upstream-deleted `RESCUED` archive drops below `<3` seeders — and never evicts `RESCUED` archives.
- **Container Security:** Official OpenFace images run as non-root UID `10001` (`openface`) and support `--security-opt no-new-privileges:true`. Ready-made hardened templates for Docker Compose, Unraid, and CasaOS live in `deploy/nas/`.

---

## Choosing a Setup Path

Before selecting a path, operators typically check local OS/architecture (`uname -s -m`), free disk space (`df -h` — leaving at least 20% or 25 GB free), Docker/Podman availability, existing Hugging Face caches (`~/.cache/huggingface/hub`), and any running BitTorrent daemon (`qbittorrent-nox`, `transmission-daemon`, `aria2c`).

| Path | Best For | Summary |
| :--- | :--- | :--- |
| **Path A: Docker Auto-Seeder** | Linux VPS, homelab, NAS, Docker hosts | Runs `openface-seeder` in a non-root container with strict `STORAGE_BUDGET` enforcement, built-in P2P + DHT + BEP-19 WebSeeds, and automatic BEP-47/BEP-52 slice seeding for multi-TB archives. |
| **Path B: Native Static Binary** | Hosts without Docker, ARM64/Raspberry Pi, macOS | Single pure-Go static binary (from tagged GitHub Releases with SHA-256 verification, or compiled from source with Go 1.27+). |
| **Path C: Cross-Seed, HF Cache & CLI Pulls** | GPU servers, ML workstations & NAS with existing weights | Zero-copy SHA-256 cross-seeding of **PirateFace, ModelScope, LM Studio, Ollama, ComfyUI, HF Cache, or NAS** (`openface cross-seed --auto --daemon`), dedicated HF cache seeding (`openface seed-hf-cache --seed`), and native `--hf-cache` / `--include` / `--dht` pulls with polite `5 MB/s` default upload cap. |
| **Path D: External BitTorrent Client** | Existing qBittorrent, Transmission, or `aria2c` seedboxes | Watch-directory handoff (`ENABLE_P2P=false` + `/data/watch`). Drops only whole-archive `.torrent` files fitting within `STORAGE_BUDGET`. |
| **Path E: Zero-Disk Indexer / Mirror** | High-bandwidth hosts with limited disk, or independent mirrors | Stream-hashes Hugging Face repos in ~64 MB RAM with 0 bytes written to disk, or runs an independent mirror of the catalog JSONL + `.torrent` index. |

---

## Path A: Docker Auto-Healing Seeder

1. **Storage volume:** Use a named volume (`openface_seeder_data`) or a host bind mount owned by UID `10001`:

   ```bash
   mkdir -p /path/to/openface-seeder
   chown -R 10001:10001 /path/to/openface-seeder   # Linux host bind mount
   ```

2. **Start the container** (pin a release tag such as `v0.5.0` or build locally from a tagged Git checkout):

   ```bash
   docker run -d \
     --name openface-seeder \
     --restart unless-stopped \
     --security-opt no-new-privileges:true \
     -p 6881:6881/tcp \
     -p 6881:6881/udp \
     -p 127.0.0.1:9090:9090/tcp \
     -v openface_seeder_data:/data \
     -e OPENFACE_API=https://openface.co \
     -e STORAGE_BUDGET=250GB \
     -e STRATEGY=endangered-first \
     -e OPENFACE_REGION=global \
     -e ENABLE_P2P=true \
     -e ENABLE_REBALANCE=true \
     -e SEED_CATALOG=true \
     -e MIN_FREE_DISK=10GB \
     -e OPENFACE_METRICS_ADDR=:9090 \
     ghcr.io/openface-ai/openface-seeder:v0.5.0
   ```

   **Optional environment variables & seeder controls (`v0.5.0`):**
   - `STORAGE_BUDGET`: `50GB`, `100GB`, `250GB`, `500GB`, `2TB`, `20TB`, etc.
   - `STRATEGY`: `endangered-first` (default) or `tier0-only`
   - `OPENFACE_REGION`: e.g. `us-east`, `us-west`, `eu-central`, `eu-north`, `ap-southeast`, `global`
   - `OPENFACE_PEER_ID`: optional stable node name
   - `SEED_CATALOG` (`--seed-catalog`): `true` (default) to automatically fetch and seed OpenFace's signed P2P `catalog.torrent` snapshot (opt out anytime with `SEED_CATALOG=false` or `--seed-catalog=false`)
   - `MAX_UPLOAD_RATE` (`--max-upload`): optional upload cap (e.g. `10MB` for 10 MB/s; `0` = unlimited)
   - `MAX_DOWNLOAD_RATE` (`--max-download`): optional download cap when adopting new archives (e.g. `25MB`; `0` = unlimited)
   - `BANDWIDTH_SCHEDULE` (`--schedule`): optional Quiet Hours time-of-day caps (e.g. `23:00-07:00=unlimited,07:00-23:00=5MB` or `09:00-18:00=up:2MB/down:10MB,18:00-09:00=unlimited`)
   - `PIN_REPOS` (`--pin`): comma-separated repos prioritized first and protected from eviction (e.g. `Qwen/Qwen3-0.6B-FP8,dataset/HuggingFaceFW/fineweb-2`)
   - `MODELS_ONLY` (`--models-only`): set `true` to adopt only model archives (skips datasets unless explicitly pinned)
   - `ONLY_ORGS` (`--only-org`): comma-separated org allowlist (e.g. `Qwen,deepseek-ai,allenai`)
   - `EXCLUDE_REPOS` (`--exclude`): comma-separated glob/prefix patterns to skip (e.g. `org/*,org/legacy-*`)
   - `MIN_FREE_DISK` (`--min-free-disk`): minimum free disk safety floor before adopting new archives/slices (default `10GB`; `0` disables)
   - `ENABLE_UPNP` (`--upnp`): `true` (default) to automatically map `TORRENT_PORT` on UPnP-capable home routers
   - `LATENCY_PAD_MS`: optional P2P/DHT RTT padding range (e.g. `50-200`) behind a VPN
   - `ENABLE_REBALANCE`: `true` (default) or `false`
   - [Interactive seeder dashboard and screenshot guide](seeder-dashboard.md) · Open `/dashboard` on the configured metrics listener. The root page retains its five-second automatic refresh.
   - `OPENFACE_METRICS_ADDR`: optional local `v0.5.0` status dashboard (`http://127.0.0.1:9090/` — featuring a zero-JS strict-CSP rolling 15-minute SVG upload/download bandwidth chart, active Quiet Hours schedule chip, real data-volume disk usage bar with guard floor, Catalog Snapshot seeding chip, and NAT status), `/api/stats`, and Prometheus `/metrics` (set `127.0.0.1:9090` natively or `:9090` mapped to `127.0.0.1:9090` in Docker; disabled when empty)
   - `TORRENT_PORT`: default `6881` (TCP + UDP) for `openface-seeder` Docker/NAS daemons (the CLI `openface seed` background daemon defaults to port `6883`)
   - **Restricted-network & proxy env vars (`v0.5.0`; see [`docs/restricted-networks.md`](restricted-networks.md)):**
     - `OPENFACE_HF_MIRRORS` (`--hf-mirrors`): comma-separated untrusted HTTPS Hugging Face mirrors (e.g. `https://hf-mirror.com`; every byte still SHA-256 / BEP-52 verified)
     - `OPENFACE_EXTRA_TRACKERS` (`--extra-trackers`), `OPENFACE_TRACKERS` (`--trackers`), `OPENFACE_TRACKERS_FILE` (`--trackers-file`): append or replace public `udp://` / `https://` BitTorrent trackers
     - `OPENFACE_PROXY` (`--proxy`), `OPENFACE_CATALOG_PROXY` (`--catalog-proxy`), `OPENFACE_WEBSEED_PROXY` (`--webseed-proxy`), `OPENFACE_P2P_PROXY` (`--p2p-proxy`): global or split per-component HTTP/HTTPS/`socks5://`/`socks5h://` proxy routing (credentials redacted in logs & status)

   **NAT & Port-Forwarding Guidance:**
   - OpenFace enables automatic **UPnP** (`ENABLE_UPNP=true`) on `TORRENT_PORT` (`6881` TCP + UDP for `openface-seeder` Docker/NAS; `6883` for the `openface seed` background daemon) and supports **IPv6** out of the box.
   - Check inbound reachability anytime with `openface doctor` or on the local status dashboard (`http://127.0.0.1:9090` / `/api/stats` `nat_status`):
     - **`open`**: inbound TCP/UDP connections are reachable (public IP, manual port forward, or UPnP mapped) — peers can connect directly to your seeder for maximum upload contribution.
     - **`firewalled`**: your node can still seed to peers with open ports via outbound connections + DHT + WebSeeds, but forwarding **TCP & UDP port `6881`** (`openface-seeder`) or **`6883`** (`openface seed`) on your router/firewall (or enabling UPnP / IPv6) dramatically improves upload efficiency.
     - **`unknown`**: probe timed out or UPnP unavailable; verify host firewall (`ufw allow 6881/tcp && ufw allow 6881/udp` for `openface-seeder`, or `6883/tcp` & `6883/udp` for `openface seed`) and Docker `-p 6881:6881/tcp -p 6881:6881/udp`.

   **Build from tagged source instead of pulling a prebuilt image** (or clone from [Codeberg](https://codeberg.org/openface-ai/openface) or Radicle P2P):

   ```bash
   git clone --branch v0.5.0 --depth 1 https://github.com/openface-ai/openface.git
   # Sovereign mirrors if GitHub is unreachable:
   # git clone --branch v0.5.0 --depth 1 https://codeberg.org/openface-ai/openface.git
   # rad clone rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n --seed z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776
   cd openface
   docker build -f deploy/Dockerfile.seeder -t openface-seeder:v0.5.0 .
   ```

---

## Path B: Native Static Binary (No Docker)

1. **Option 1 — Build from tagged source (Go 1.27+, pure Go, zero CGO):**

   ```bash
   git clone --branch v0.5.0 --depth 1 https://github.com/openface-ai/openface.git
   cd openface
   CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ~/.local/bin/openface ./cmd/openface
   CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ~/.local/bin/openface-seeder ./cmd/openface-seeder
   ```

2. **Option 2 — Inspect and run pinned SHA-256 verified installers:**

   ```bash
   # macOS / Linux
   curl -fsSL https://raw.githubusercontent.com/openface-ai/openface/v0.5.0/web/install.sh -o install.sh
   less install.sh   # inspect before running
   OPENFACE_VERSION=v0.5.0 OPENFACE_BINS="openface openface-seeder" sh install.sh
   openface version
   ```

   ```powershell
   # Windows PowerShell (SHA-256 verified, installs to %LOCALAPPDATA%\OpenFace\bin & updates user PATH)
   irm https://openface.co/install.ps1 | iex
   ```

3. **Option 3 — Python / PyPI (bundled static binary + zero-config `huggingface_hub` P2P hook):**

   ```bash
   pip install openface-ai
   # Or run ephemerally without installing:
   uvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8
   ```

   *(Disable or reorder the optional Python hook anytime via `OPENFACE_DISABLE=1` or `OPENFACE_HF_FIRST=1`; authenticated/gated requests pass straight through to Hugging Face untouched.)*

4. **Run natively:**

   ```bash
   # Dry-run preview (writes nothing)
   openface-seeder --api https://openface.co --data-dir ~/.openface-seeder --budget 100GB --dry-run --once

   # Run continuously with Quiet Hours schedule, pinning, free-disk floor & loopback dashboard
   openface-seeder \
     --api https://openface.co \
     --data-dir ~/.openface-seeder \
     --budget 100GB \
     --max-upload 10MB --max-download 25MB \
     --schedule "23:00-07:00=unlimited,07:00-23:00=5MB" \
     --pin Qwen/Qwen3-0.6B-FP8 \
     --min-free-disk 20GB \
     --strategy endangered-first --region global \
     --metrics-addr 127.0.0.1:9090
   ```

5. **Optional background service & login autostart:**
   - **Linux (`systemd --user`):** create `~/.config/systemd/user/openface-seeder.service` with `ExecStart=%h/.local/bin/openface-seeder --api https://openface.co --data-dir %h/.openface-seeder --budget 100GB`, then enable with `systemctl --user enable --now openface-seeder`.
   - **macOS (`launchd`):** create `~/Library/LaunchAgents/co.openface.seeder.plist` with `RunAtLoad` and `KeepAlive`, then load with `launchctl load -w`.
   - **Windows (CLI background pull/cross-seed daemon):** `openface seed on --autostart` registers a headless Startup-folder launcher automatically, and `seed-hf-cache` / `cross-seed` fall back to same-volume hardlinks (`os.Link`) when Windows symlink privileges are unavailable.

6. **External drives & filesystems (macOS HFS+ / exFAT):**
   - For best performance and minimal disk overhead during partial-slice downloads, use a sparse-capable filesystem (**APFS** on macOS; **ext4**, **XFS**, **Btrfs**, or **ZFS** on Linux; **NTFS** on Windows).
   - OpenFace automatically detects filesystems without `SEEK_DATA` support (such as macOS **Journaled HFS+**, **exFAT**, or some SMB/FUSE mounts) and falls back to `ReadAt`-based piece verification and non-`mmap` file I/O so piece hashing succeeds cleanly.
   - However, because HFS+ and exFAT do not natively support sparse files, out-of-order BitTorrent writes to an in-progress shard will still zero-fill up to the highest written offset on disk. On macOS external HFS+/exFAT drives, you can avoid this without reformatting by creating a dynamic APFS `.sparsebundle` and pointing `--data-dir` to the mounted APFS volume:

     ```bash
     hdiutil create -size 500g -type SPARSEBUNDLE -fs APFS -volname OpenFaceData /Volumes/<YourDrive>/openface.sparsebundle
     hdiutil attach /Volumes/<YourDrive>/openface.sparsebundle
     openface-seeder --api https://openface.co --data-dir /Volumes/OpenFaceData --budget 450GB
     ```

---

## Path C: Zero-Copy Cross-Seeding, HF Cache & Pull Seeding (0 Extra Disk)

1. **Universal cross-seeding (PirateFace, ModelScope, LM Studio, Ollama, ComfyUI, HF Cache, or NAS):**

   ```bash
   # Read-only preview across standard local AI model caches
   openface cross-seed --auto

   # Register verified matches into the background seeder daemon (0 extra disk)
   openface cross-seed --auto --daemon

   # Or push matched zero-copy torrents straight into qBittorrent / Transmission (paused + recheck)
   OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
   OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr

   # Or launch the interactive local desktop web app (discover, Scan My PC, seeder controls)
   openface ui

   # Reclaim duplicate identical weight blobs in ~/.cache/huggingface/hub (dry-run by default)
   openface dedupe && openface dedupe --apply
   ```

2. **Dedicated Hugging Face cache seeder (add `--auto-submit` to enqueue unindexed public HF repos):**

   ```bash
   openface seed-hf-cache --dry-run
   openface seed-hf-cache --api https://openface.co --out ~/openface-cache-torrents --seed
   ```

   Keep `--out` the same between runs: it holds a hash cache (`<out>/hash-cache`) and a record
   of verified pieces (`<out>/seed-links/.openface-local-completion`), so a restart re-reads only
   files that changed (by path, inode, size, mtime and ctime) instead of the whole cache.
   `--no-hash-cache` hashes and verifies everything from scratch, ignoring both.

3. **Pull directly to `~/.cache/huggingface/hub`, Ollama, LM Studio, ComfyUI, run locally, or manage local models:**

   ```bash
   openface seed on --max-upload 5MB
   openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed
   openface pull --p2p --include "*Q4_K_M*.gguf" --ollama Qwen/Qwen3-32B-GGUF
   openface pull --include "*Q4_K_M*.gguf" --lmstudio Qwen/Qwen3-32B-GGUF
   openface pull black-forest-labs/FLUX.2-klein-4B --comfyui
   openface run Qwen/Qwen3-32B-GGUF --vram 24          # auto-picks quant + VLM mmproj, SHA-256 checks, launches 127.0.0.1 server
   openface verify ./Qwen3-32B-Q4_K_M.gguf             # zero-config SHA-256 verification against signed catalog
   openface list                                       # inspect locally downloaded & cached models
   openface rm Qwen/Qwen3-32B-GGUF                     # reclaim disk cleanly
   openface pull --verify-hf Qwen/Qwen3-0.6B-FP8       # cross-check SHA-256s live against huggingface.co
   openface pull --dht Qwen/Qwen3-0.6B-FP8             # serverless BEP-44 Mainline DHT fallback (zero DNS/HTTP)
   # Stop background seeding anytime:
   openface seed off
   ```

---

## Path D: External BitTorrent Client Watch-Dir Handoff

For hosts already running qBittorrent, Transmission, Deluge, or `aria2c`:

```bash
docker run -d \
  --name openface-seeder \
  --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -v openface_seeder_data:/data \
  -v /path/to/torrent-client/watch:/data/watch \
  -e OPENFACE_API=https://openface.co \
  -e STORAGE_BUDGET=500GB \
  -e ENABLE_P2P=false \
  ghcr.io/openface-ai/openface-seeder:v0.5.0
```

In watch-dir mode (`ENABLE_P2P=false`), `openface-seeder` drops only whole-archive `.torrent` files that fit within `STORAGE_BUDGET` and reports them as `syncing` until the external client finishes downloading and announces `left=0` to the tracker.

---

## Path E: Zero-Disk Indexing, Local `HF_ENDPOINT`, and Independent Mirroring

- **Stream-index a public Hugging Face repo (~64 MB RAM, 0 disk writes; supports parallel hashing & resumable checkpoints):**

  ```bash
  openface index-hf --repo Qwen/Qwen3-0.6B-FP8 --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt
  ```

- **Index a prefix subset of a multi-TB dataset into `<=250GB` partitions:**

  ```bash
  openface index-hf \
    --type dataset \
    --repo HuggingFaceFW/fineweb-2 \
    --include-prefix data/eng_Latn/ \
    --subset eng_Latn \
    --max-archive-size 250GB
  ```

- **Run a local drop-in `HF_ENDPOINT` proxy:**

  ```bash
  openface serve --addr 127.0.0.1:8081 --catalog https://openface.co
  export HF_ENDPOINT=http://127.0.0.1:8081
  ```

- **Independently stream-verify & co-sign an archived commit (allowlisted Ed25519 witness keys):**

  ```bash
  openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-lab
  # Or verify against a local weights directory:
  openface co-sign Qwen/Qwen3-0.6B-FP8 --dir ./Qwen--Qwen3-0.6B-FP8 --sign-key witness.key --witness-id my-lab
  ```

- **Run an independent catalog + `.torrent` mirror (with keyless BEP-44 DHT refresh):**

  ```bash
  docker run -d --name openface-mirror --restart unless-stopped \
    --security-opt no-new-privileges:true \
    -p 8080:8080 -v openface-mirror:/data \
    -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
    -e OPENFACE_DHT_REPUBLISH=true \
    ghcr.io/openface-ai/openface-api:v0.5.0
  ```

- **Protocol-Agnostic Discovery & Wave-2 Syndication:** see [`docs/syndication.md`](syndication.md) and [`docs/ecosystem-activation.md`](ecosystem-activation.md) for live Mainline DHT `openface:catalog:latest` sync (`openface sync --dht`, `/api/v1/dht/catalog`, `/api/v1/snapshot/catalog.torrent`), live [Codeberg Static Catalog Mirror](https://codeberg.org/openface-ai/openface-catalog-mirror) (`catalog.jsonl.gz`), [Codeberg Source](https://codeberg.org/openface-ai/openface) & Radicle P2P (`rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n`), ActivityPub (`@archive@openface.co`), ATProto (`did:web`), JSON Feed 1.1 (`/feed.json?org=`), live multi-TLD DNSSEC `TXT` (`_openface.openface.{co,fi,cx}`, all `AD=true`), IPNS (`openface resolve --ipns`), and HMAC-SHA256 webhooks.

---

## Post-Setup Health Checks & Management

- **Diagnostics & NAT check:** `openface doctor` (probes multi-TLD gateway failover across `openface.co`/`openface.fi`/`openface.cx`, proxy/Tor reachability, `--hf-mirrors`, UDP/HTTPS trackers, Mainline DHT bootstrap, UPnP/NAT reachability on your `openface seed` port — default `6883`, vs `6881` for `openface-seeder` Docker/NAS — plus sparse filesystem support and pinned Ed25519 witness keys).
- **Check local transfer impact, `v0.5.0` Seeder Dashboard & milestones (100% local):** `openface status` (or `openface status --markdown` / `openface status --json`), or open `http://127.0.0.1:9090/` when `--metrics-addr` / `OPENFACE_METRICS_ADDR` is enabled — displaying the zero-JS rolling 15-minute SVG upload/download bandwidth chart, active Quiet Hours schedule chip, real data-volume disk usage (`disk_used_bytes`/`disk_total_bytes`/`disk_free_bytes` + guard floor), Catalog Snapshot seeding status, `/api/stats`, and Prometheus `/metrics`.
- **Check node logs:** `docker logs --tail 30 openface-seeder` (look for `starting peer=... budget=...`, `adopted FULL` / `adopted SLICES`, and `heartbeat synced` with no recurring HTTP or permission errors).
- **Check live network stats (including `partial_slice_repos` coverage):** `curl -fsSL https://openface.co/api/v1/stats` (also served on independent failover mirrors `https://openface.fi/api/v1/stats` and `https://openface.cx/api/v1/stats`; reports `partial_slice_repos` for multi-TB archives actively covered by BEP-47/BEP-52 partial slice seeders alongside full-swarm counts).
- **Verify disk usage stays within budget:** `df -h`
- **Check for CLI/binary updates:** `openface update --check` (or `openface update` for Ed25519 + SHA-256 verified upgrades failing over across GitHub Releases, [Codeberg Releases](https://codeberg.org/openface-ai/openface/releases/tag/v0.5.0), and `openface.co`/`openface.fi`/`openface.cx`).
- **Change storage budget:** stop and remove the container, then recreate with the updated `STORAGE_BUDGET` while reusing the same volume to keep existing verified data.
- **Stop and remove:** `docker stop openface-seeder && docker rm openface-seeder` (and optionally `docker volume rm openface_seeder_data` to reclaim disk).
