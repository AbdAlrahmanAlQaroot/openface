# Changelog

All notable releases and features shipped in **OpenFace** (`https://openface.co`).

---

## [v0.4.0] — Upstream Deletion Canary (`RESCUED`), Multi-Witness Co-Signing, First-Class Windows, PyPI `huggingface_hub` Hook, Local Analytics & Audit Closure

- **Upstream Deletion & Change Canary (`RESCUED` Monitor):** Added opt-in `--upstream-canary` / `OPENFACE_UPSTREAM_CANARY` background probing with 3-observation / 6-hour hysteresis so transient upstream blips never trigger false alarms. Confirmed upstream-deleted or gated archives gain `RESCUED` badges + Explore filter, jump to top rescue priority until Immortal (`>=10` seeders), are never evicted by seeder rebalancing, and automatically switch `openface pull` to BitTorrent P2P.
- **Independent Multi-Witness Co-Signing (`openface co-sign` + `POST /api/v1/witnesses/cosign`):** Independent organizations can stream-verify any archived commit zero-disk from Hugging Face (`--from-hf`) or a local directory (`--dir`), refuse to sign on any 1-byte mismatch, and submit a strict append-only domain-separated v2 Ed25519 co-signature without ever touching files, summaries, tiers, or existing attestations.
- **First-Class Windows Support:** Added SHA-256 verified PowerShell installer (`web/install.ps1`, `irm https://openface.co/install.ps1 | iex`), automatic `os.Link` hardlink fallback in `seed-hf-cache` and `cross-seed` staging for non-admin Windows users without Developer Mode, native `LockFileEx` daemon locking, headless Startup-folder login autostart (`openface seed on --autostart`), `%LOCALAPPDATA%` ecosystem auto-discovery in `openface cross-seed --auto`, and `windows/arm64` static release binaries.
- **PyPI `openface-ai` Platform Wheels, Zero-Config `huggingface_hub` Hook & Homebrew Formula:** Added PEP 427 self-contained platform wheel packager (`python/scripts/build_wheels.py` building 8 wheels covering `manylinux`, `musllinux`, macOS `arm64`/`x86_64`, and `win_amd64`), thin static-binary CLI wrapper, and guarded `.pth` import hook (`OPENFACE_DISABLE=1`, `OPENFACE_HF_FIRST=1`, strict pass-through for authenticated/gated 401/403 requests) plus `deploy/homebrew/render_formula.py` generating release-attached `openface.rb` formulas.
- **Direct Raw Magnet & Bare InfoHash Pulls:** `openface pull` now accepts raw `magnet:?` URIs and bare 40-char v1 / 64-char v2 infohashes directly over BitTorrent DHT/trackers with an explicit unverified-magnet notice.
- **Local Seeder Analytics, Starter Milestones, Swarm UI & Homelab NAS Kit ([#5](https://github.com/openface-ai/openface/issues/5) Phase 1):** Persists 100% local rolling daily/7d/30d/lifetime transfer stats and permanently retained starter milestones (`Hello, Swarm` through `First Rescue`) in `seeder_stats.json` across restarts; adds `openface status` (`--markdown`, `--json`), optional loopback `--metrics-addr` (`/`, `/api/stats`, `/metrics` with strict CSP, DNS-rebinding `Host` guard, 14-day daily upload chart, 30-day impact summary & next-milestone progress bar), hardened templates in `deploy/nas/` (Docker Compose, Unraid XML, CasaOS), a 1-click Dataset Subset Switcher on multi-partition dataset pages, and upgraded Web UI live swarm telemetry (Active Seeders, Total Swarm Seeders, Active Leechers, Syncing Nodes, Rescued Archives & Verified Witnesses).
- **Security & Protocol Audit Closure (`H19`, `H12`, `H8`, `C5`, `H26`):** Eliminated `delayConn` write deadlock on peer disconnect; fixed filtered P2P download completion to wait for full piece verification & `.part` file promotion; added per-attempt 8s header sub-timeout + HTTP `451`/`403` failover on public mirror GETs; upgraded BEP-15 UDP tracker scraping to concurrent per-tracker MTU-safe 60-hash batching with 60s `connection_id` reuse, stray transaction-ID filtering, error-response reconnect retry, and circuit breaking; added SHA-pinned CI actions + SLSA build provenance (`actions/attest-build-provenance`) + Ed25519 `SHA256SUMS.txt.sig` verifier in `pkg/updater`; synced `spec/CANONICAL_PACKING.md` + `spec/manifest.v1.schema.json` with normative `spec/test_vectors.json` and zero-dependency `spec/verify_packing.py`.

---

## [v0.3.7] — BEP-52 Hybrid Path Ordering, macOS HFS+/exFAT Storage Fallback, Fast HF-Cache Restarts & Chinese Docs

- **BEP-52 Hybrid v1/v2 File Order Fix ([#4](https://github.com/openface-ai/openface/issues/4), [PR #8](https://github.com/openface-ai/openface/pull/8) by `@HerrStolzier`):** Added zero-allocation `torrentpack.CompareCanonicalPaths` sorting relative paths per path component in raw UTF-8 byte order across `CollectDirectoryFiles`, `PackStream`, `crossseed.StagePadFiles`, and `spec/CANONICAL_PACKING.md`. Fixes libtorrent 2.0 / qBittorrent 5.x metadata rejections on prefix-colliding directory names (e.g., `20231101.be/` vs. `20231101.be-x-old/`) while keeping non-colliding repos bit-identical.
- **Automatic `SEEK_DATA` Fallback & Non-Sparse Drive Guard ([#9](https://github.com/openface-ai/openface/issues/9)):** `p2p.NewEngine` probes `DataDir` once at startup. On APFS/ext4/XFS/Btrfs/ZFS/NTFS it stays on native storage untouched; on filesystems lacking `SEEK_DATA` or sparse-file support (macOS Journaled HFS+, exFAT, FAT32, some SMB/FUSE mounts), it automatically switches to non-`mmap` file I/O + a `ReadAt`-based piece-hashing fallback (resolving `seeking to start of extent: inappropriate ioctl for device`), logs an actionable warning, and documents the macOS APFS `.sparsebundle` setup in `docs/node-setup.md`.
- **Fast `seed-hf-cache` Restart Reuse ([PR #2](https://github.com/openface-ai/openface/pull/2) by `@wundrellama`):** Persists per-file SHA-256 / Merkle hash cache (`<out>/hash-cache`) and BoltDB piece completion (`<out>/seed-links/.openface-local-completion`) so restarts re-read only changed files (`--no-hash-cache` escape hatch available to re-verify from scratch).
- **Simplified Chinese Documentation ([PR #10](https://github.com/openface-ai/openface/pull/10) by `@Tangent-90C`):** Added `README.zh-CN.md` and `docs/node-setup.zh-CN.md` with language switcher links.

---

## [v0.3.6] — Universal Cross-Seeding, Native `--hf-cache`, Selective Quants & Serverless BEP-44 DHT

- **Universal Zero-Copy Cross-Seeding (`openface cross-seed`):** Expands beyond Hugging Face cache to scan **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, HF Cache, and NAS folders** using exact byte-size pre-filtering, persistent `0600` SHA-256 caching, shared-tokenizer false-match guards, and read-only symlink staging (`--auto`, `--seed`, `--daemon`) with **0 extra disk copied**.
- **Native HF Cache Drop-In (`openface pull --hf-cache`):** Writes SHA-256 verified blobs directly into `~/.cache/huggingface/hub` (`blobs/<sha256>`, relative `snapshots/<rev>/...` symlinks, `refs/main`) so `transformers`, `vllm`, and `diffusers` load offline with zero local proxy.
- **Selective File / Quant Downloads (`openface pull --include`):** Repeatable glob filters (e.g. `--include "*Q4_K_M*.gguf"`) download only matching weights over WebSeeds or BitTorrent v2 P2P without pulling 300 GB multi-quant repos.
- **Serverless BEP-44 Signed DHT Fallback (`openface pull --dht`, `openface resolve --dht`, `openface dht-backfill`):** Compact (~140 B) Ed25519-signed BEP-44 mutable DHT pointers (preserving `.py` & Pickle security flags) refreshed across Mainline BitTorrent DHT by keyless mirrors (`OPENFACE_DHT_REPUBLISH=true`) and `openface-seeder` nodes with zero private keys on any server.
- **Gzipped ETag Snapshot + Offline CLI Search & Reverse Provenance (`openface search`, `openface find`):** `/api/v1/snapshot/catalog.jsonl` now serves `Content-Encoding: gzip`, weak `W/` ETag, and `304 Not Modified`; CLI caches the Ed25519-verified snapshot locally for offline search and reverse-identifying any local `.safetensors`/`.gguf` file by SHA-256.

---

## [v0.3.5] — Ed25519 Witness Hardening (`GHSA-fcjf-85w2-g7qf`)

- **Strict Canonical Ed25519 Validation:** Rejects non-canonical public key encodings (`y >= p`), all 8 small-order torsion points, `x = 0` sign-bit variants, and non-canonical signature `R` points; deduplicates verified witnesses by decoded 32-byte key.
- **Domain-Separated v2 Witness Attestations (`signature_v2_hex`):** Cryptographically binds `witness_id`, `signed_at` (RFC 3339 UTC), and `CanonicalDigest()`; legacy v1 attestations display pinned authoritative names or `(unverified v1 label)` instead of trusting unsigned labels.
- **Publish Replay Protection:** Enforces publish bearer token before body decoding, rejects invalid attestations with HTTP 400, and preserves stored attestations & editorial summaries against replay overwrites.

---

## [v0.3.4] — Security, Privacy & Mirror Integrity Hardening

- **Fail-Closed API Publish Mode:** `openface-api` defaults to read-only unless `--publish-token` or `--trusted-witnesses` is explicitly configured.
- **Mirror Sync Integrity:** Read-only mirrors verify Ed25519 witness signatures and exact `infohash_v2` matches before caching `.torrent` blobs.
- **Non-Imperative Agent Reference Docs:** Rewrote `/agent-setup.txt` into plain untrusted reference documentation and moved the Git-auditable canonical operator guide to [docs/node-setup.md](docs/node-setup.md).

---

## [v0.3.3] — Honest Seeder Telemetry & Polite Opt-In Pull Seeding

- **Verified-vs-Syncing Heartbeat Separation:** Seeder heartbeats strictly distinguish `verified` (100% piece-checked) archives from `syncing` downloads so swarm health metrics never overcount partial downloads.
- **Polite Default Upload Cap:** Background pull seeding defaults to a `5 MB/s` upload cap (`openface seed on --max-upload ...`).

---

## [v0.3.2] — v2 Web UI Redesign, HN Polish & EU Tor v3 `.onion` Mirror

- **OpenFace v2 Web UI:** Dedicated Home, Hugging Face–style Models & Datasets hubs with left-sidebar faceted filters, full-width Repo Detail page with file inspector, Swarm Pledge Simulator, and role-based Run a Node guide — plus automatic system light/dark theme detection and 0px mobile overflow.
- **Zero-DNS EU Tor v3 `.onion` Mirror:** Launched and pinned `khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion` alongside clearnet mirrors.
- **Ubuntu 24.04 `transmission-cli` `.pad` WebSeed Compatibility & Search Fix:** Served HTTP 206 zero-byte responses for BEP-47 `.pad/*` WebSeed requests and eliminated search input re-render freezes.

---

## [v0.3.0] — Supply-Chain Hardening & Witness Pinning

- **Client-Side Ed25519 Witness Pinning:** Pinned official OpenFace Ed25519 witness public keys in the CLI and seeder (fail-closed, overridable via `--trusted-witnesses` / `--allow-unverified`).
- **Live Upstream Verification (`openface pull --verify-hf`):** Cross-checks manifest commit SHA and file SHA-256 digests directly against `huggingface.co`.
- **Custom Python (`trust_remote_code`) & Pickle Security Auditing:** Extended `manifest.SecurityAudit` to flag `.py`/`.pyc`/`.pyo` files alongside `.pkl`/`.pt`/`.pth`/`.bin` pickle weights across Web UI and CLI.
- **Official Org Allowlist & Typosquatting Guard:** Added curated Official Org badges, Community/Unverified Org caution badges, and edit-distance typosquatting rejection on `POST /api/v1/archive/jobs`.

---

## [v0.2.6 – v0.2.9] — Multi-Mirror Failover, Sovereign Tracker, Auto-Updater & Privacy

- **Multi-Mirror HTTPS Failover (`v0.2.9`):** Automatic gateway failover across `openface.co`, `us.mirror`, `nl.mirror`, and `se.mirror`, plus `openface daemon` alias.
- **Sovereign BEP-15 UDP Tracker (`v0.2.8`):** Deployed `udp://tracker.openface.co:6969/announce`, multi-tracker swarm aggregation, and compact 10k-repo catalog persistence.
- **Verified Self-Updater & RTT Latency Padding (`v0.2.7`):** Added `openface update` (SHA-256 verified against `SHA256SUMS.txt` + 24h update notices) and optional `--latency-pad` P2P/DHT RTT timing obfuscation for VPN seeders.
- **Opt-In Background Pull Seeding (`v0.2.6`):** Added zero-copy background seeding (`openface seed on|off|status|rm`) with optional upload rate caps and login autostart.

---

## [v0.2.0 – v0.2.5] — Multi-TB Dataset Partitioning & Piece-Aligned Slice Seeding

- **Dataset Partitioning (`--include-prefix`, `--subset`, `--max-archive-size`):** Stream-index multi-TB datasets into canonical `<=250GB` sub-archives in ~64 MB RAM with zero disk writes.
- **Collaborative Piece-Aligned Slice Seeding:** Volunteer seeders with 100–500 GB budgets automatically adopt deterministic BEP-47/BEP-52 slices of multi-TB models and datasets.
- **Swarm Health, Auto-Rebalancing & Watch-Dir Mode:** Endangered-first prioritization, optional rebalancing (`ENABLE_REBALANCE`), external torrent client watch-dir handoff (`ENABLE_P2P=false`), and zero-copy Hugging Face cache seeding (`openface seed-hf-cache`).

---

## [v0.1.0] — Initial Canonical Packing Protocol & Genesis Release

- Deterministic Hybrid BitTorrent v1+v2 (BEP-52) + BEP-47 padding + BEP-19 WebSeed packing (`openface pack`, `openface index-hf`, `openface verify`).
- Multi-connection SHA-256 verified downloader (`openface pull`), drop-in `HF_ENDPOINT` proxy (`openface serve`), catalog API (`openface-api`), and standalone seeder (`openface-seeder`).
