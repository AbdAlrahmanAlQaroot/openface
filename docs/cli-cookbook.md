# OpenFace CLI Cookbook (`v0.4.6`)

Copy-paste recipes for every OpenFace CLI command and workflow. Run `openface <command> -h` anytime for complete flag help.

---

## 1. Downloading Verified Models & Datasets (`openface pull`)

### Full Model Straight Into Hugging Face Cache
```bash
openface pull Qwen/Qwen4-35B-A3B --p2p --hf-cache
```

### Hardware-Fit Quant Selection (`--vram` / `--quant`) & VLM `mmproj` Pairing
```bash
# Auto-pick the highest-quality GGUF quant that fits in 24 GB VRAM (auto-includes VLM mmproj unless --no-mmproj)
openface pull Qwen/Qwen3-32B-GGUF --vram 24

# Pick an exact quantization label cleanly without glob syntax
openface pull Qwen/Qwen3-32B-GGUF --quant Q4_K_M --out ./qwen3-q4
```

### Single GGUF Quant (Skip 90%+ Unused Quants)
```bash
openface pull unsloth/Qwen4-35B-A3B-GGUF --p2p --include "*Q4_K_M*.gguf" --out ./qwen4-q4
```

### Auto-Import Directly Into Ollama, LM Studio, or ComfyUI
```bash
# Ollama
openface pull unsloth/Qwen4-35B-A3B-GGUF --p2p --include "*Q4_K_M*.gguf" --ollama --ollama-name qwen4-openface
ollama run qwen4-openface

# LM Studio & ComfyUI
openface pull Qwen/Qwen3-32B-GGUF --quant Q4_K_M --lmstudio
openface pull black-forest-labs/FLUX.2-klein-4B --comfyui
```

### Pull Any Raw BitTorrent Magnet URI or Bare InfoHash (Zero Catalog Lookup)
```bash
openface pull "magnet:?xt=urn:btmh:1220..."
openface pull 0123456789abcdef0123456789abcdef01234567
```

### Pure Serverless BEP-44 DHT Mode (Zero HTTP / Zero DNS)
```bash
openface pull Qwen/Qwen3-0.6B-FP8 --dht --p2p
openface resolve Qwen/Qwen3-0.6B-FP8 --dht
openface sync --dht
```

### Cross-Check Against Live Upstream Hugging Face Commit Before Downloading
```bash
openface pull Qwen/Qwen3-0.6B-FP8 --p2p --verify-hf
```

### Pull & Immediately Keep Seeding in Background (Zero Extra Disk)
```bash
openface pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-cache --seed
```

---

## 2. Verified Local Inference & Local Model Management (`run`, `list`, `rm`)

### 1-Command Verified Local Inference & Zero-Copy Sharing (`openface run`)
Pulls (if needed), verifies Ed25519 + SHA-256, pairs VLM `mmproj` projectors automatically, refuses custom `.py` / Pickle weights unless `--allow-unsafe-code` is passed, binds strictly to loopback (`127.0.0.1` / `[::1]`), and with `--seed` (or `openface seed on`) **shares the exact verified weights you run back onto the OpenFace P2P swarm with 0 extra disk**:
```bash
# Auto-pick best quant for 24 GB VRAM and launch the best installed runner (llama-server, strata, koboldcpp, mlx_lm, ollama, vllm, sglang, or llama-cli)
openface run Qwen/Qwen3-32B-GGUF --vram 24 --seed
openface run bartowski/Qwen4-35B-A3B-GGUF --seed
openface run mlx-community/Qwen2.5-0.5B-Instruct-4bit --seed   # Apple Silicon MLX

# Launch by model family + quant + context window (works across strata, llama-server, koboldcpp, vllm, sglang, etc.)
openface run \
  --family qwen4-35b-a3b \
  --model GSQ-RCO-IQ3_XXS \
  --context 262144 \
  --runner strata \
  --seed

# Preview quant selection and launch plan without downloading or spawning
openface run Qwen/Qwen3-32B-GGUF --quant Q4_K_M --context 64k --runner llama-server --dry-run

# Or use ANY Hugging Face runner (`strata launch`, `vllm`, `sglang`, `llama-cli -hf`) and auto-share via HF_ENDPOINT proxy:
openface proxy --addr 127.0.0.1:8081 --seed
export HF_ENDPOINT=http://127.0.0.1:8081

# Queue any public Hugging Face repo for witness archival directly from the CLI
openface archive Qwen/Qwen3-0.6B-FP8 --wait
```

### Inspect & Safely Remove Local Models (`openface list`, `openface rm`)
```bash
# List models across OpenFace, Hugging Face cache, Ollama, and LM Studio (shows SEEDING locks)
openface list
openface list --source hf-cache --json

# Safe removal (refuses deleting actively seeded models unless --force is passed)
openface rm Qwen/Qwen3-32B-GGUF --dry-run
openface rm Qwen/Qwen3-32B-GGUF
```

---

## 3. Python Zero-Config Hook & Local `HF_ENDPOINT` Proxy

### Zero-Config Python Hook (`transformers`, `diffusers`, `vllm`, `hf download`)
```bash
pip install openface-ai
# Run any existing Python code untouched — pulls verified OpenFace P2P weights first,
# falls back seamlessly to Hugging Face for unindexed or gated (401/403) repos.
```

Toggle behavior anytime with environment variables:
- `OPENFACE_DISABLE=1` — bypass hook completely
- `OPENFACE_HF_FIRST=1` — try Hugging Face first, fall back to OpenFace P2P on outage/404
- `OPENFACE_DEBUG=1` — log P2P hit/miss and witness verification diagnostics to `stderr`

### Standalone Local `HF_ENDPOINT` Proxy (`openface serve`)
Useful for Docker containers, Rust/C++ tools, or air-gapped networks:
```bash
openface serve --addr 127.0.0.1:8081 --catalog https://openface.co
export HF_ENDPOINT=http://127.0.0.1:8081
```
> **Note (`v0.4.1`):** `openface serve` fail-closes on unverified manifests, verifies streamed bytes against manifest SHA-256 / BEP-52 roots before serving, and rejects legacy hash-less cached files.

---

## 4. Zero-Extra-Disk Cross-Seeding, Seeder Controls & Diagnostics

### Auto-Scan Local AI Caches & Seed in Background
Scans Hugging Face cache, LM Studio, Ollama, ComfyUI, ModelScope, and PirateFace by SHA-256:
```bash
# Dry-run scan first
openface cross-seed --auto

# Register matches and start background seeding on login with fine-grained controls
openface cross-seed --auto --daemon
openface seed on --autostart \
  --max-upload 10MB \
  --max-download 25MB \
  --schedule "23:00-07:00=unlimited,07:00-23:00=5MB" \
  --pin "Qwen/Qwen3-32B" \
  --models-only \
  --only-org "Qwen,meta-llama" \
  --min-free-disk 20GB \
  --upnp=true
```

### Diagnose Host Readiness (`openface doctor`)
Checks gateway/mirror reachability, pinned Ed25519 witness keys, Hugging Face cache and seed-home free disk space, background seed daemon state, UPnP/NAT port `6883` reachability, optional `ollama` CLI availability, and symlink/hardlink filesystem support:
```bash
openface doctor
openface doctor --offline --json
```

### Scan Custom NAS / External Drives
```bash
openface cross-seed --dir /mnt/nas/models --dir ~/Downloads/models --daemon
```

### Push Directly Into qBittorrent Web UI or Transmission RPC
Zero extra disk — adds paused/rechecked torrents straight to your existing seedbox client:
```bash
# qBittorrent Web UI
OPENFACE_QBT_PASS="your-qbt-password" \
  openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin

# Transmission RPC
OPENFACE_TRANSMISSION_PASS="your-tr-password" \
  openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user transmission
```

---

## 5. Local Cache Deduplication & Batch Provenance (`dedupe`, `find`, `verify`)

### Reclaim Duplicate Weight Blobs Across Your HF Cache (`openface dedupe`)
```bash
# Safe dry-run (default — changes nothing on disk)
openface dedupe

# Apply atomic same-filesystem hardlinks (O_NOFOLLOW + permission boundary + TOCTOU verified)
openface dedupe --apply

# Scan multiple custom directories with custom minimum size
openface dedupe --dir ~/.cache/huggingface/hub --dir /mnt/models --min-size 10MB --apply --json
```

### Batch Reverse-Identify Local Files or Entire Model Folders (`openface find`)
```bash
openface find ./model-00001-of-00004.safetensors
openface find ./my-downloaded-models/ --json
```

### Zero-Config & Offline Cryptographic Verification (`openface verify`)
```bash
# Zero-config verification of any local weight file or model directory against the verified catalog
openface verify ./Qwen3-32B-Q4_K_M.gguf
openface verify ./Qwen--Qwen3-0.6B-FP8

# Explicit offline verification against a local manifest/torrent
openface verify --manifest ./openface.manifest.v1.json --dir ./Qwen--Qwen3-0.6B-FP8
```

---

## 6. Indexing, Multi-Witness Co-Signing, Syndication & Status

### Parallel Zero-Disk Streaming Indexer with Resumable Checkpoints (`openface index-hf`)
Stream-hashes multi-hundred-GB models straight from Hugging Face in RAM without storing weights on disk, saving file-boundary checkpoints so interrupted runs resume cleanly (uses Packing Standard v1.1 by default; pass `--packing-version 1.0` for legacy v1.0 swarms):
```bash
openface index-hf \
  --repo Qwen/Qwen4-35B-A3B \
  --hashing-threads 4 \
  --checkpoint-dir /tmp/openface-ckpt \
  --sign-key ./witness.key \
  --witness-id my-lab-witness
```

### Independently Co-Sign an Existing Archive (`openface co-sign`)
```bash
# Re-hash directly from Hugging Face and append a second Ed25519 v2 witness attestation
openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key ./witness.key --witness-id my-lab

# Or verify against a local directory on disk
openface co-sign Qwen/Qwen3-0.6B-FP8 --dir ./Qwen--Qwen3-0.6B-FP8 --sign-key ./witness.key --witness-id my-lab
```

### Multi-Protocol Discovery & Syndication (`openface sync --dht`, `openface syndicate`)
```bash
# Sync the full signed catalog.jsonl.gz torrent strictly over Mainline BitTorrent DHT
openface sync --dht

# Resolve via Nostr NIP-35 (uses pinned official OpenFace pubkey & relays by default)
openface resolve --nostr Qwen/Qwen4-35B-A3B
openface pull --nostr Qwen/Qwen4-35B-A3B

# Broadcast & export verified catalog mirrors across open protocols (zero private keys on servers)
openface syndicate nostr --api https://openface.co --sign-key ~/.openface/nostr.key --relays wss://relay.damus.io
openface syndicate catalog-torrent --api https://openface.co --sign-key ~/.openface/witness.key --out ./catalog-torrent
openface syndicate git-mirror --api https://openface.co --out ./openface-catalog-mirror
openface syndicate dns-txt --api https://openface.co --domain openface.co
openface syndicate ipns-bundle --api https://openface.co --out ./ipns-bundle
openface syndicate bluesky --api https://openface.co --handle openface.co --app-password-env OPENFACE_BLUESKY_APP_PASSWORD
```

### Inspect Local Seeding Impact & Milestones (`openface status`)
```bash
openface status
openface status --markdown
openface status --json
```

### Check & Apply Signed Self-Upgrades (`openface update` / `openface upgrade`)
Verifies the tag-bound Ed25519 release signature (`SHA256SUMS.txt.sig`) against the pinned release public key and checks the binary SHA-256 before replacing any file (`openface upgrade` is accepted as an alias for `openface update` in `v0.4.2+`):
```bash
openface update --check
openface update
```

---

## 7. Operator Hardening (`openface-api`)

See [`docs/node-setup.md`](node-setup.md) and [`SECURITY.md`](../SECURITY.md) for full mirror/seeder deployment steps. Key `v0.4.1`+ operator flags & env vars:
- `OPENFACE_ADMIN_TOKEN`: Distinct bearer token required for admin `PATCH` / `DELETE` endpoints (kept disabled/fail-closed when unset; never reuse `OPENFACE_PUBLISH_TOKEN`).
- `--trusted-proxy-cidrs` / `OPENFACE_TRUSTED_PROXY_CIDRS`: Comma-separated CIDRs trusted for `X-Forwarded-For` / `X-Real-IP` client IP extraction (defaults to loopback-only `127.0.0.0/8,::1/128`; empty list fails closed). In Docker Compose, `caddy` is isolated on a dedicated `proxy_net` (`172.30.250.0/29`) and pinned to `172.30.250.2/32` (`OPENFACE_TRUSTED_PROXY_CIDRS=127.0.0.1/32,::1/128,172.30.250.2/32`) so sibling containers on `default` cannot spoof forwarded headers.
- `--trusted-witnesses` / `OPENFACE_TRUSTED_WITNESSES`: Comma-separated Ed25519 witness public keys overriding OpenFace's built-in default pinned witness keys. When running `--upstream-mirror`, built-in witness pinning is enforced fail-closed across all upstream mirror URLs by default (override with `--trusted-witnesses`, or disable only for local development with `--insecure-dev-mode` / `OPENFACE_INSECURE_DEV_MODE=true`).
