# OpenFace CLI Cookbook (`v0.4.3`)

Copy-paste recipes for every OpenFace CLI command and workflow. Run `openface <command> -h` anytime for complete flag help.

---

## 1. Downloading Verified Models & Datasets (`openface pull`)

### Full Model Straight Into Hugging Face Cache
```bash
openface pull Qwen/Qwen4-35B-A3B --p2p --hf-cache
```

### Single GGUF Quant (Skip 90%+ Unused Quants)
```bash
openface pull unsloth/Qwen4-35B-A3B-GGUF --p2p --include "*Q4_K_M*.gguf" --out ./qwen4-q4
```

### Auto-Import a GGUF Quant Directly Into Ollama
```bash
openface pull unsloth/Qwen4-35B-A3B-GGUF --p2p --include "*Q4_K_M*.gguf" --ollama --ollama-name qwen4-openface
ollama run qwen4-openface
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

## 2. Python Zero-Config Hook & Local `HF_ENDPOINT` Proxy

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

## 3. Zero-Extra-Disk Cross-Seeding & Direct BT Client RPC (`openface cross-seed`)

### Auto-Scan Local AI Caches & Seed in Background
Scans Hugging Face cache, LM Studio, Ollama, ComfyUI, ModelScope, and PirateFace by SHA-256:
```bash
# Dry-run scan first
openface cross-seed --auto

# Register matches and start background seeding on login with a polite 5 MB/s upload cap
openface cross-seed --auto --daemon
openface seed on --autostart --max-upload 5MB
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

## 4. Local Cache Deduplication & Batch Provenance (`dedupe`, `find`, `verify`)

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

### Offline Cryptographic Verification (`openface verify`)
```bash
openface verify --manifest ./openface.manifest.v1.json --dir ./Qwen--Qwen3-0.6B-FP8
```

---

## 5. Indexing, Multi-Witness Co-Signing & Status

### Parallel Zero-Disk Streaming Indexer with Resumable Checkpoints (`openface index-hf`)
Stream-hashes multi-hundred-GB models straight from Hugging Face in RAM without storing weights on disk, saving file-boundary checkpoints so interrupted runs resume cleanly:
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

## 6. Operator Hardening (`openface-api`)

See [`docs/node-setup.md`](node-setup.md) and [`SECURITY.md`](../SECURITY.md) for full mirror/seeder deployment steps. Key `v0.4.1`+ operator flags & env vars:
- `OPENFACE_ADMIN_TOKEN`: Distinct bearer token required for admin `PATCH` / `DELETE` endpoints (kept disabled/fail-closed when unset; never reuse `OPENFACE_PUBLISH_TOKEN`).
- `--trusted-proxy-cidrs` / `OPENFACE_TRUSTED_PROXY_CIDRS`: Comma-separated CIDRs trusted for `X-Forwarded-For` / `X-Real-IP` client IP extraction (defaults to loopback-only `127.0.0.0/8,::1/128`; empty list fails closed). In Docker Compose, `caddy` is isolated on a dedicated `proxy_net` (`172.30.250.0/29`) and pinned to `172.30.250.2/32` (`OPENFACE_TRUSTED_PROXY_CIDRS=127.0.0.1/32,::1/128,172.30.250.2/32`) so sibling containers on `default` cannot spoof forwarded headers.
- `--trusted-witnesses` / `OPENFACE_TRUSTED_WITNESSES`: Required when running `--upstream-mirror` (fail-closed unless explicitly overridden with `--allow-unverified`).
