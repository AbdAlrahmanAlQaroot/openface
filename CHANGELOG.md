# Changelog

All notable releases and features shipped in **OpenFace** (`https://openface.co`).

---

## [v0.4.6] — Run & Share Everywhere (`openface run --seed`, Strata/KoboldCpp/SGLang Runners, `--family`/`--context 256k`, `openface proxy --seed` & Suffix `-imatrix.gguf` Filtering)

- **Zero-Copy Swarm Sharing on Every `openface run` & Single-Quant Pull (`cmd/openface/run.go`, `cmd/openface/seed_daemon.go`, `cmd/openface/main.go`):**
  - Added `--seed` and `--no-seed` to `openface run` (and automatic opt-in sharing when `openface seed on` is active), sharing the exact SHA-256-verified weights you run back onto the OpenFace P2P swarm with **0 extra disk** — including single GGUF quants inside multi-hundred-GB repos via BEP-47 piece-aligned `.pad` staging.
  - Upgraded partial-seeding registration (`registerPartialPulledFileMapForSeeding`) to **atomically merge** multiple pulled/run quants for the same `InfoHashV2`, automatically promote to a full archive seeder once all non-empty manifest files are present on disk, preserve zero-byte files and custom `StageMode` safely across daemon reloads, and stage symlinks/hardlinks idempotently without disrupting live seeder reads.
  - Upgraded `openface pull --quant/--vram/--include --seed` (and `openface seed on`) so single-quant filtered pulls immediately share piece-aligned files on P2P instead of skipping when a slice spans multiple quants.
- **8 Local Inference Runners + `--family` Shorthand + `--context 256k` (`pkg/localrun`, `cmd/openface/run.go`, `pkg/localui`):**
  - Added first-class support for **`strata`** (`strata launch --model-path ... --access local --port ... --yes --no-tui`, supporting both verified GGUF and native `.strata` packs), **`koboldcpp`** (`--model`, `--mmproj`, `--host`, `--port`, `--contextsize`, `--gpulayers`, `--threads`), and **`sglang`** (`sglang serve --model-path ... --host ... --port ... --context-length ...`) alongside `llama-server`, `llama-cli`, `mlx_lm.server`, `ollama`, and `vllm` — in both `openface run` and `openface ui`!
  - Added `--family <name>` shorthand resolution (matching strictly against Ed25519-signed manifest fields, never unsigned metadata), `--model` alias for `--quant` with compound selector matching (e.g. `openface run --family qwen4-35b-a3b --model GSQ-RCO-IQ3_XXS --context 262144 --runner strata --seed`), and `--context` alias supporting both raw counts (`262144`) and shorthand (`256k`, `128k`, `64k`, `1m`).
- **Universal `HF_ENDPOINT` Proxy Auto-Seeding (`openface serve --seed` / `openface proxy --seed`, `pkg/hfproxy`):**
  - Added `openface proxy` alias for `openface serve`, `--seed` / `--no-seed` flags, and immutable commit-SHA cache keying in `pkg/hfproxy` so **any** Hugging Face-compatible runner (`strata`, `vllm`, `sglang`, `llama-cli -hf`, `mlx_lm`, `transformers`, `ComfyUI`, etc.) pointed at `HF_ENDPOINT=http://127.0.0.1:8081` automatically downloads SHA-256-verified bytes and shares them back on the OpenFace P2P swarm with 0 extra disk.
  - Added Strata (`STRATA_HOME` / `~/.strata`, Linux `$XDG_DATA_HOME/strata`, Windows `%LOCALAPPDATA%\Strata` & `Documents\Strata\Models`) and PirateFace (`PIRATEFACE_SEEDS` / `~/pirateface-seeds`) model cache auto-discovery to `openface cross-seed --auto` (macOS TCC-safe), skipped BEP-47 `.pad` directories during scans, surfaced `[Packing v1.1]` badges in scan output, switched `.torrent` caching to atomic writes, and upgraded `openface cross-seed --daemon` to atomically merge `FileMap` entries across multiple scans/folders without overwriting previously seeded quants.
- **Suffix `-imatrix.gguf` / `-BF16-imatrix.gguf` Auxiliary Sidecar Fix (`pkg/hwfit`, `web/app.js`, `pkg/localui/app.js`):**
  - Hardened `IsAuxiliaryGGUFPath` across Go and JS to also exclude suffix calibration tables (`*-imatrix.gguf`, `*_imatrix.gguf`, `*.imatrix.gguf`, `*-BF16-imatrix.gguf`, `*-F16-imatrix.gguf`, `*-control-vector*`, `*-vocab.gguf`) while keeping actual quantized imatrix models (`*-Q4_K_M-imatrix.gguf`, `*-IQ4_KS-imatrix.gguf`, `*-TQ2_0-imatrix.gguf`) — fixing `min_quant_bytes` and hardware-fit recommendations across `bartowski/*-GGUF` and community quant repos.

---

## [v0.4.5] — Real-Runner & Live-Catalog Fixes (`openface run`, `hwfit`, `openface verify`, 1-Command Nostr & Updated Docs/Guides)

- **Auxiliary GGUF Sidecar Exclusion Across CLI, Catalog API, Web UI & `openface ui` (`pkg/hwfit`, `pkg/catalog`, `pkg/localrun`, `web/app.js`, `pkg/localui`):**
  - Added canonical `hwfit.IsAuxiliaryGGUFPath` (and matching JS filter in `web/app.js` & `pkg/localui/app.js`) so non-standalone sidecar GGUFs (`MTP/mtp-*.gguf`, `MTP/dflash-*.gguf`, `mtp-*`, `dflash-*`, `draft-*`, `imatrix*`, `control_vector*`, `vocab-*`) never hijack base-model quant recommendations or `min_quant_bytes` VRAM filtering on flagship quant repos like `unsloth/Qwen4-35B-A3B-GGUF` and `ggml-org/Qwen4-35B-A3B-GGUF`.
- **Safe GGUF-Only Scoping for `openface run` Security Gate (`pkg/localrun`, `cmd/openface/run.go`, `pkg/localui`):**
  - Added `localrun.SecurityCheckForSelection`: native GGUF-only launches (`llama-server`, `llama-cli`, `ollama`) that only download and load verified `.gguf` weights/mmproj files are no longer falsely blocked by unpulled helper scripts elsewhere in the repo (such as `MTP/graft_mtp.py` / `engram/set_split.py` in `unsloth/Qwen4-35B-A3B-GGUF`), while printing an informational `[SECURITY NOTICE]`. Whole-directory Python runners (`mlx_lm`, `vllm`), full-repo runs, and any selection containing `.py` or Pickle files continue to fail closed unless `--allow-unsafe-code` is explicitly passed.
- **Noise-Free Zero-Config Directory Verification (`openface verify <dir>`):**
  - Fixed `verifyLocalTargetAgainstCatalog` so shared boilerplate files (`.gitattributes`, `LICENSE`, `vocab.json`, `tokenizer*`) no longer flood terminal output with hundreds of partial matches when a complete directory or primary weight match is already verified (capping terminal partial listings cleanly while preserving complete data in `--json`).
- **1-Command Pinned Official Nostr Resolution & Doctor Polish (`pkg/syndicate`, `cmd/openface`):**
  - Exported `syndicate.DefaultOfficialNostrPubKeyHex` and `syndicate.DefaultOfficialNostrRelaysCSV` so `openface resolve --nostr <repo>` and `openface pull --nostr <repo>` work out of the box against OpenFace's pinned official Nostr key (still fail-closed when `--nostr-pubkey ""` is passed explicitly, and zero unsolicited Nostr traffic unless `--nostr` is passed).
  - Deduplicated repeated `"IPv6 global unicast available"` detail strings in `openface doctor`.
- **Verified Docs, Visual Guides & 18-Language README Parity:**
  - Verified every example repository ID across `README.md`, `web/guides.js`, `docs/cli-cookbook.md`, and all 17 translated READMEs (`docs/i18n/README.*.md`) against the live catalog (`Qwen/Qwen3-32B-GGUF`, `bartowski/Qwen4-35B-A3B-GGUF`, `unsloth/Qwen4-35B-A3B-GGUF`, `black-forest-labs/FLUX.2-klein-4B`, `mlx-community/Qwen2.5-0.5B-Instruct-4bit`), added `openface archive` and `openface resolve --nostr` walkthroughs, and synced all 17 translated READMEs to full `v0.4.5` feature parity.

---

## [v0.4.4] — 1-Command Verified Local Runner, Hardware-Fit Quant & Auto-`mmproj` Picker, Polite Seeder Controls, Clean URLs/Badges, Multi-Protocol Federation & Packing Standard v1.1

- **Track A — 1-Command Verified Local Runner, Hardware-Fit Picker, Auto-`mmproj` & `My Models`:**
  - **Verified Local Runner (`openface run`, `pkg/localrun`):** Pulls, verifies Ed25519 witnesses + per-file SHA-256 digests, and launches local inference servers strictly on loopback (`127.0.0.1`) auto-detecting `llama-server`, `mlx_lm.server`, `ollama`, and `vllm` — gating custom `.py` / legacy Pickle repos behind explicit `--allow-unsafe-code` opt-in.
  - **Hardware VRAM Fit, Auto-`mmproj` & Cross-Format Variants (`pkg/hwfit`, `pkg/catalog/variants.go`, `web/app.js`, `pkg/localui`):** Detects system memory/VRAM buckets (`8`–`128 GB`), classifies quant fit (`Fits comfortably` / `Tight fit` / `Too large`) with ~18% KV-cache overhead, auto-selects the best GGUF quant and matching VRAM-aware/same-directory VLM vision projector (`mmproj-*.gguf`, opt-out via `--no-mmproj`), and links sibling formats (`GGUF`, `MLX`, `FP8`, `NVFP4`, `BF16`, `Safetensors`).
  - **Desktop App Exports & Local Inventory (`openface list`, `openface rm`, `pkg/localmodels`, `openface ui`):** Added zero-copy verified exports (`--lmstudio`, `--comfyui`, `--ollama`), unified local model inventory across OpenFace, Hugging Face, Ollama, and LM Studio caches with active-seed deletion locks and `ollama rm` delegation, plus the new **`My Models`** tab in `openface ui` with Run Locally modal and live runner logs.
- **Track B — Resumable Pulls, Live Speed Split & CLI Sync/Archive Workflows:**
  - Added crash-safe byte-exact `.part` resume verification in `pkg/fastfetch`, live P2P vs. WebSeed speed-split and resumed-bytes telemetry across CLI and `openface ui`, and first-class `openface sync` and `openface archive` subcommands.
- **Track C — Polite Home & Homelab Seeder Controls, NAT Probe & Shareable Impact Card:**
  - Added Quiet Hours bandwidth scheduling (`--schedule` / `BANDWIDTH_SCHEDULE`), `--max-download` / `MAX_DOWNLOAD_RATE`, `--pin` / `PIN_REPOS`, `--models-only` / `MODELS_ONLY`, `--only-org` / `ONLY_ORGS`, `--exclude` / `EXCLUDE_REPOS`, `--min-free-disk` / `MIN_FREE_DISK` safety floor, `--upnp` / `ENABLE_UPNP`, `--latency-pad` / `LATENCY_PAD_MS`, live NAT/UPnP/IPv6 reachability diagnostics (`pkg/p2p/nat.go`, `/api/nat`), shareable SVG/PNG Impact Card export in `openface ui`, and full `docker-compose.yml` + NAS template environment passthroughs.
- **Track D — Clean Shareable URLs, Embeddable SVG Badges & SEO Metadata:**
  - Added clean repository URLs (`/models/{org}/{repo}`, `/datasets/{org}/{repo}`, plus canonical 1-segment `/models/{repo}` and `/datasets/{repo}` support across CLI, API, Web UI, and Python `hf_hook`), server-rendered OpenGraph/Twitter Card/JSON-LD tags and dynamic `/sitemap.xml` (`cmd/openface-api/seo.go`), and live swarm-status SVG badges (`/api/v1/badge/{type}/{org}/{repo}.svg`).
- **Track E — Decentralized Discovery & Censorship-Resistant Federation (`pkg/syndicate`):**
  - Added read-only ActivityPub (`/.well-known/webfinger`, `/ap/actor`, `/ap/outbox`), AT Protocol / Bluesky DID (`/.well-known/did.json`), signed catalog-as-a-torrent distribution (`catalog_torrent.go`), DNS TXT bootstrap (`dnsbootstrap.go`), static Git catalog mirror workflow (`.github/workflows/catalog-mirror.yml`), IPNS publishing (`ipns.go`), HMAC-SHA256 signed outbound webhooks (`webhooks.go`), and strict Tor `.onion` clearnet-isolation enforcement (`OPENFACE_ONION_MODE`).
- **Track F — Packing Standard v1.1 Alignment & Ecosystem Activation:**
  - Adopted **Packing Standard v1.1** (`spec/CANONICAL_PACKING.md`, `spec/manifest.v1.schema.json`, `spec/test_vectors.json`, `spec/verify_packing.py`) as the default `packing_version: "1.1"` for newly packed/indexed repos (piece-length curve up to `256 MiB`, indexed `.pad/<n>-<pad_length>` multi-file padding, unified dotfile/secret exclusions) while preserving legacy `v1.0` swarms and attestations bit-for-bit (`--packing-version 1.0`, automatic profile selection in `openface co-sign`).
  - Added [docs/ecosystem-activation.md](docs/ecosystem-activation.md), updated all 18 localized Visual Guides with the 4-tab `openface ui` walkthrough (`My Models`), and updated `web/install.sh` / `web/install.ps1` release version hints to `v0.4.4`.
- **Security & Reliability Hardening:**
  - Hardened `openface ui` runner startup against TOCTOU concurrency races and manifest repo/type/subset substitution; added strict `DaemonPolicyHash` / `ExplicitControls` reconciliation so unrelated UI budget/pause saves and non-policy daemon rewrites never mask or wipe CLI-configured seeder policies; enforced strict 1-or-2-segment repo ID validation in `python/openface_ai/hf_hook.py` and `pkg/localui`; hardened `openface-api` security boolean env parsing (`OPENFACE_READ_ONLY`, `OPENFACE_PREVIEW_OFFLINE_ONLY`, `OPENFACE_ONION_MODE`), `O_NOFOLLOW` cache/file opens, and strict canonical bdecode validation in `spec/verify_packing.py`.

---

## [v0.4.3] — 10×–100× Performance Overhaul, Protocol-Agnostic Syndication (RSS/Torznab/Nostr NIP-35), Verified In-Browser File Previewer, Security Follow-Ups & DeepSeek-V4.1-Flash-1214

- **10×–100× Core Performance Overhaul (Downloader, Catalog API, Hashing, Seeder & Python Hook):**
  - **Multi-Socket HTTP/1.1 Downloader (`fastfetch` & `openface pull`):** Disabled HTTP/2 single-socket multiplexing on range fetches, cached resolved CDN redirect URLs with expiry & `HF_TOKEN` isolation guards, ranked range-capable probes with `Content-Length` first, reused a single shared `http.Client` across multi-file pulls with a 4-worker pool for small files, and overlapped `sha256-simd` verification while streaming.
  - **Catalog API (`openface-api`):** Precomputed `EffectiveSecurity` & `VerifiedOrg` at upsert/load, switched `SearchPaginated` to pointer sorting cloning only the requested page, added an O(1) `byRepoKey` lookup index, moved full-catalog JSON marshaling & `fsync` off the global store lock, decoupled steady-state heartbeats onto a dedicated `hbMu` lock with batched snapshots, and added a 30-second heartbeat cooldown on snapshot & feed rebuilds.
  - **Parallel Double-Buffered Hashing & Packing (`torrentpack`, `crossseed`, `dedupe`, `snapshotcache`):** Double-buffered per-piece parallel 16 KiB BEP-52 Merkle + v1 SHA-1 + `sha256-simd` hashing (bit-identical output), auto-scaled default `--hashing-threads` / `Concurrency`, added a 4 KiB head+tail pre-hash in `openface dedupe`, added a single-batch BoltDB `checkpointCompletion` writer in `p2p.Engine`, and added a `0600` `O_NOFOLLOW` self-healing `catalog.verified.gob` warm cache with parallel zero-trust Ed25519 re-verification.
  - **Batched Python `huggingface_hub` Hook (`openface-ai`):** Batched `snapshot_download()` into a single `openface pull` invocation with `refs/main` & `written_rev` pinning, `--include-case-sensitive` parity with `fnmatchcase`, `expanduser`-only `cache_dir` handling, and `proxies`/`etag_timeout` bypass guards.
- **Protocol-Agnostic Syndication Layer (`pkg/syndicate/`, `docs/syndication.md`):**
  - **RSS 2.0 & Torznab Feeds:** Added read-only `/feed.xml` (`/api/v1/feed.xml`, `/api/v1/rss`) and `/api/v1/torznab` (`?t=caps`, `?t=search`, `?t=tvsearch`) with `ETag`/`304`, tier/official/rescued/type/format filters, and instant qBittorrent RSS & Prowlarr compatibility.
  - **Nostr NIP-35 (`kind:2003`) with Dual-Crypto Trust Bridge:** Added BIP-340 Schnorr signing & verification (`btcd/btcec/v2/schnorr`) over SSRF-safe WebSockets embedding our Ed25519-signed BEP-44 `openface_witness` tag, repo-indexed `#t` tags with subset-aware legacy fallback, `/.well-known/nostr.json` (NIP-05), `/api/v1/nostr/events` (gzip + `ETag`), keyless mirror rebroadcast (`--nostr-republish`), `openface syndicate nostr`, and fail-closed `openface resolve/pull --nostr`.
  - Added the **"Open Discovery Protocols"** card (HTTPS Snapshot · Tor `.onion` · BEP-44 DHT · RSS · Torznab · Nostr NIP-35) and Verified Witnesses display across all **18 languages** (`658` keys).
- **Verified In-Browser Model Card (`README.md`) & `.py` Auditor (`openface.co`):**
  - Added `GET /api/v1/preview/{type}/{repo}?path=...` (512 KiB cap, 64 MiB LRU + singleflight, 24-slot concurrency cap, `.onion` pre-cache isolation, `text/plain` + `nosniff` + `sandbox` CSP) paired with a zero-`innerHTML` $O(N)$ anti-ReDoS browser previewer that verifies bytes with WebCrypto `SHA-256` against the signed manifest hash before rendering.
- **CLI, `openface ui`, Supply Chain & Tier-0 Upgrades:**
  - Added filtered `--seed` slices, magnet `--ollama` + strict split-GGUF shard completeness checks, `--stage-mode` persistence, `openface seed pause` / `seed off --keep-autostart` (with macOS legacy `<KeepAlive><true/>` launchd auto-upgrade & Linux `systemctl --user stop`), `openface ui` Share Spare Disk presets, Verify Local File (`POST /api/find`), and singleflight SemVer 2.0.0 In-App Update Banner.
  - Pinned `Dockerfile.api`, `Dockerfile.seeder`, and `docker-compose.yml` base images to immutable multi-arch OCI `@sha256:` digests with `.github/dependabot.yml`, added `docker/setup-qemu-action` + `$BUILDPLATFORM` cross-compilation + `ARG VERSION` injection for `linux/amd64,linux/arm64` GHCR releases, added `publish-package-managers` CI automation (`homebrew-tap` & `scoop-bucket`), added [docs/become-a-witness.md](docs/become-a-witness.md), and added **`deepseek-ai/DeepSeek-V4.1-Flash-1214`** (510.3 GB, MIT) into Tier 0 alongside `DeepSeek-V4.1-Flash-1017` and `Qwen/Qwen4-35B-A3B`.
- **Complete Security Follow-Up Hardening (Closing All Remaining `GHSA-cwwp-h393-7c44` Low/Info Items Reported by `@RunTimeAdmin`):**
  - Stripped root `.torrent` `nodes` (`mi.Nodes = nil`) across every `.torrent` parse, sanitization, and disk-write path (`p2p`, `seeder`, `catalog`, `hfproxy`, `crossseed`, `seed_daemon`, `pull`).
  - Centralized fail-closed `fastfetch.IsBlockedIP` across HTTP, WebSeeds, trackers, and Nostr relays — blocking CGNAT `100.64.0.0/10`, `0.0.0.0/8`, NAT64 `64:ff9b::/96` & `64:ff9b:1::/48`, 6to4 `2002::/16`, Teredo `2001::/32`, IPv4-compatible `::/96`, deprecated site-local `fec0::/10`, AWS IPv6 IMDS `fd00:ec2::254`, and non-global IPv6 outside `2000::/3`.
  - Decoupled unauthenticated heartbeats from catalog snapshot cache invalidation (30-second cooldown) and moved steady-state heartbeat updates off the global write lock (`hbMu`).
  - Narrowed default `--trusted-proxy-cidrs` to loopback-only (`127.0.0.0/8,::1/128`) and isolated `caddy` + `openface-api` onto a dedicated Compose `proxy_net` (`172.30.250.0/29`) so `openface-seeder`/`openface-worker` cannot spoof `X-Real-IP`.
  - Enforced strict job-claim worker ownership in `CompleteArchiveJobForWorker` even when `worker_id` is omitted.

---

## [v0.4.2] — 18 Languages, Seeder/Worker Fleet Hardening, CLI & `openface ui` Polish, Ed25519 Installers & Python Hook Fixes

- **18-Language Web UI, Visual Guides & Repository Docs (+8 World Languages):** Expanded full 611-key localization, visual `#guides`, and native `README.<lang>.md` docs from 10 to **18 languages**, adding **Turkish (`tr`)**, **Hindi (`hi`)**, **Indonesian (`id`)**, **Traditional Chinese (`zh-TW`)**, **Vietnamese (`vi`)**, **Persian (`fa`, RTL with LRI/PDI isolation)**, **Italian (`it`)**, and **Polish (`pl`)** alongside `en`, `zh-CN`, `es`, `ar` (RTL), `pt-BR`, `ru`, `ja`, `de`, `fr`, and `ko`.
- **CLI & Python `huggingface_hub` Hook Upgrades:**
  - Added `openface upgrade` alias for `openface update`, grouped `--help` output, flexible flag ordering (`parseFlagsFlexible`), `--mode auto|p2p|http` (with smart gated + `HF_TOKEN` routing), live TTY progress bars with ETA cap across HTTP downloads (`fastfetch.downloadSingleStream` + Chunk-0 HTTP 200 fix + 401/403 fast-fail), `openface doctor` diagnostics, and `openface completion bash|zsh|fish|powershell`.
  - Hardened `openface dedupe` for multi-hardlink groups and Windows drive/volume handling; added mutex safety and qBittorrent recheck polling to `btclient`; added context cancellation to `crossseed.ScanContext`.
  - Hardened Python `openface_ai` (`hf_hook.py`): fast-caches missing catalog repos via CLI exit code `44` (preventing repeated retries on optional files), adds stall timeouts, debug logging, `openface_ai.status()`, `KeyboardInterrupt` child-process cleanup, and raw unbuffered incremental UTF-8 pipe reading.
- **Interactive Local App (`openface ui`) & Web UI Upgrades:**
  - `openface ui` adds live seeded archive list + 1-click remove (`/api/seed/rm`), synced `--autostart` login toggle, interactive `openface dedupe` disk-reclaim tab (`/api/dedupe`), `--out` folder picker, multi-GGUF `--ollama` guard, download progress bars, async cancellable `Scan My PC`, pagination + Datasets/Rescued filters, and explicit `--http` emission when P2P is unchecked.
  - Web UI (`openface.co`) includes Datasets in global search, adds GGUF quant selector + `--p2p`/`--http`/`--ollama` toggles + copyable hashes, fixes the Swarm pledge simulator slice opt-in (`&include_slices=1`) and `32 MiB` dust-slice parity, adds `50 GB` pledge preset, improves WCAG AA contrast & mobile nav, and fixes RTL layout alignment in Arabic and Persian.
- **Seeder, Worker, P2P & API Fleet Reliability:**
  - Fixed `TrustRecordedCompletion` stale BoltDB bypass (`p2p.ClearRecordedCompletion` + strict post-verification fingerprint matching) so modified local files are always re-verified before seeding.
  - Tuned `anacrolix/torrent` memory footprint (reducing primary seeder RAM >10×), fixed `p2p` goroutine/`ownedStorages` leaks, disabled `.part` files on read-only seeded data, added startup `<32 MiB` dust-slice self-healing, and fixed >500-repo rebalancing via heartbeat `held_meta`.
  - Hardened indexing workers (5× publish retry, detached shutdown reporting, 24h failed-job cooldown, random `job.ID`, `ClaimedBy` tracking), added `active_seed_nodes` sync across mirrors, added rate limiting + `?slim=1` + deterministic LRU eviction on `/api/v1/swarm/endangered`, blocked CGNAT `100.64.0.0/10` in SSRF socket guard, and hardened `hfproxy` with singleflight dedup + atomic `.sha256` writes.
- **Ed25519-Verifying Installers (`install.sh` & `install.ps1`):** Both installers pin OpenFace's Ed25519 release signing key (`73f6fd27...6cc53a`) and verify `SHA256SUMS.txt.sig` prior to installing (pure Python 3 RFC 8032 verifier with multi-key OpenSSL fallback on Unix, plus PowerShell cryptographic verification on Windows).

---

## [v0.4.1] — Interactive Local Desktop App (`openface ui`), Parallel Checkpointed Indexing, qBittorrent/Transmission RPC, `dedupe`, `pull --ollama`, Windows Scoop/WinGet & Fleet Priority Hardening

- **Interactive Local Desktop Web App (`openface ui`):** Launches an embedded, zero-dependency, loopback-only (`127.0.0.1:8787`) desktop app directly inside the single static Go CLI binary — protected by DNS-rebinding `Host` guards, per-session 256-bit `X-OpenFace-Token` CSRF tokens, strict `script-src 'self'` CSP, and cross-host redirect blocks. Includes **Discover & Download** (live verified catalog search + 1-click single & split GGUF quant picker with `Q4_K_M` auto-selection + `--ollama` toggle + live streaming job logs), **Scan My PC** (`cross-seed --auto` + 1-click Seed Matched), and **My Seeder & Impact** (Start/Stop daemon, upload bandwidth cap selector, 14-day UTC upload chart, and 9 local milestones).
- **Parallel Multi-File Streaming + Resumable File-Boundary Checkpoints (`--hashing-threads`, `--checkpoint-dir`):** `openface index-hf` and `openface worker` can now stream and hash multiple large sharded files concurrently (up to 16 threads) with bounded per-file RAM prefetch windows, instant sibling abort on error, bit-for-bit identical canonical `.torrent` output, and LFS-verified file-boundary checkpoints so interrupted 700 GB model jobs resume where they left off without re-downloading completed shards.
- **Direct BitTorrent Client RPC (`openface cross-seed --qbt-url` / `--transmission-url`):** Seedbox and homelab operators can push verified 100%-matched zero-copy cross-seed torrents straight into qBittorrent Web UI API v2 or Transmission JSON-RPC in `paused + recheck` mode (`--remote-save-dir`, `--bt-category`, `OPENFACE_QBT_*` / `OPENFACE_TRANSMISSION_*` env vars), with strict response/redirect validation and fail-fast auth error handling.
- **Everyday Local Utilities & Windows Package Managers:**
  - `openface dedupe`: Safe dry-run default (`--apply` to hardlink) that reclaims duplicate GBs in `~/.cache/huggingface/hub` (including symlinked cache roots) via `O_NOFOLLOW` TOCTOU-guarded atomic same-filesystem hardlinks that strictly preserve permission/ownership boundaries and never alter symlinks.
  - `openface pull --ollama` (`--ollama-name`): Auto-generates a verified Modelfile (supporting single and complete multi-part split GGUF sets) and imports directly into local Ollama via `ollama create` with zero shell invocation.
  - Windows **Scoop** (`openface.json`) and **WinGet 1.6.0** multi-file manifest triplet (`OpenFace.OpenFace.yaml`, `OpenFace.OpenFace.installer.yaml`, `OpenFace.OpenFace.locale.en-US.yaml`) automatically rendered with verified SHA-256 checksums and SLSA build provenance on every release.
- **Live-Fleet Priority Fixes:**
  - `openface-seeder` skips standalone `<10 MiB` trailing metadata dust slices on `>=1 GiB` archives (so volunteer seeders never park an active torrent slot on a 370 B README slice), while bundling those dust slices alongside real weight slices once a node already holds weight slices of the archive so archives still promote cleanly to 100% full status.
  - `/api/v1/swarm/endangered` prioritizes models ahead of datasets when `(tier, seeder_count, slice_coverage)` are tied.
- **9-Language Web UI, Guides & Repository Docs (`en`, `zh-CN`, `es`, `ja`, `ko`, `fr`, `de`, `ru`, `pt-BR`):** Built on [PR #11](https://github.com/openface-ai/openface/pull/11) by `@Tangent-90C`, added a zero-dependency, CSP-safe i18n engine (`web/i18n.js`, cache-busted `/i18n/<code>.json`, `Intl.Locale(...).maximize()` auto-detection, subtle footer language selector, and CI-verified `scripts/check-i18n.js` covering 550 keys across all 9 locales), full localization of all 6 visual `#guides` walkthroughs, and native `README.<lang>.md` docs across all 9 languages.
- **Visual How-To Guides Hub (`openface.co/#guides`):** Added 6 visual, copy-ready guides covering Quickstart, Python Auto-Hook, Cross-Seeding, 24/7 NAS Seeding, Ollama/llama.cpp, and Signature Verification.
- **Security Hardening (`GHSA-cwwp-h393-7c44`, reported by `@RunTimeAdmin`):**
  - **Local Proxy (`openface serve`) Integrity, Revision Pinning & Rebinding Guard:** Enforces Ed25519 witness verification whenever WebSeeds are present (even with empty `files`), restricts WebSeed/P2P fetches strictly to manifest-listed files with pinned SHA-256 digests, refuses hash-less cache hits (and never persists unlisted files in cache), honors explicit pinned commit revisions instead of overriding them with catalog `main`, and blocks DNS-rebinding hosts and cross-site/foreign-origin browser requests.
  - **Fail-Closed Witness Pinning & Attestation Shadowing Fix:** `ResolveTrustedWitnessKeys` now enforces pinned OpenFace Ed25519 witness keys by default across all catalog URLs (including Docker Compose `http://openface-api:8080` and custom mirrors; unsigned self-hosted catalogs require explicit `--allow-unverified` or `--trusted-witnesses`), and a bogus earlier attestation under a trusted key can no longer shadow a later valid signature.
  - **Seeder & Mirror Hardening:** `openface-seeder` verifies Ed25519 witnesses before budget/slice decisions and recomputes slice bounds/sizes strictly from signed `Manifest.Files` (bounds-checking `SliceFilePathSet` and clamping gateway slice targets); mirror snapshot reconciliation marks listed keys seen before validation and holds mass removals exceeding `max(10, 5%)` per sync.
  - **API Auth, Anti-Spoofing & DoS Hardening:**
    - *Operator note:* `OPENFACE_ADMIN_TOKEN` no longer falls back to `OPENFACE_PUBLISH_TOKEN` — admin `PATCH`/`DELETE` stays disabled until a dedicated `OPENFACE_ADMIN_TOKEN` is configured.
    - *Operator note:* Default `--trusted-proxy-cidrs` narrowed from all RFC 1918 space to `127.0.0.0/8,::1/128,172.16.0.0/12` (narrowed further to loopback-only `127.0.0.0/8,::1/128` with a dedicated Compose `proxy_net` in `v0.4.3`), and empty CIDR lists fail closed (`false`). Operators running `openface-api --trust-proxy` behind reverse proxies should explicitly pass `--trusted-proxy-cidrs` / `OPENFACE_TRUSTED_PROXY_CIDRS` for their proxy IP/subnet.
    - CORS restricts allowed methods to `GET, HEAD, OPTIONS` and rejects cross-site browser writes (`Sec-Fetch-Site: cross-site`, foreign/opaque `Origin`).
    - Heartbeats bind active `peer_id` records to their originating subnet across full, syncing, and slice tables and use O(1) cached infohash & slice-ID indexes; `/api/v1/snapshot/catalog.jsonl` caches serialized snapshots & ETags; `/api/v1/repos` adds a per-IP read limiter; `/ws` `.pad` enforces a `240/min` request cap plus a `256 MiB/min` per-IP byte budget; `UpsertManifest` writes `.torrent` blobs under the store mutex; `MagnetURI` strictly validates every `xt=` hash; archive job claims cap `worker_id` to 64 chars and verify job state/worker ownership on completion.
  - **Privacy & Download Hardening:**
    - *Default change:* `openface seed-hf-cache --auto-submit` now defaults to `false` (opt-in) so private cached repo IDs are never queued publicly by default.
    - Python `huggingface_hub` hook now detects stored `hf auth login` token files (`HF_TOKEN_PATH`, `$HF_HOME/token`, `~/.cache/huggingface/token`) and bypasses to Hugging Face directly; Windows CLI lookup no longer searches the current working directory.
    - `fastfetch` enforces post-DNS socket IP filtering via `net.Dialer.Control` (blocking DNS-rebinding SSRF to loopback/private/metadata IPs while preserving `HTTP_PROXY`/`HTTPS_PROXY` and HTTP/2) and enforces `ExpectedSize` stream bounds; `p2p.Engine` strips untrusted root trackers and unsafe WebSeeds across `.torrent` blobs, magnets, watch-dirs, and RPC pushes; BEP-44 DHT verification rejects far-future `seq` (> +24h); **signed self-updates** pin OpenFace's Ed25519 release signing public key (`73f6fd27...6cc53a`) in `pkg/updater.DefaultReleaseSigningKeys` and sign `SHA256SUMS.txt.sig` automatically on every GitHub Release.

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
