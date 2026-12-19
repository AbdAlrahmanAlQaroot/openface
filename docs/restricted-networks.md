# Restricted Networks, Custom Mirrors, Trackers & Proxies

OpenFace v0.5.0 includes first-class support for restricted networks, corporate/campus firewalls, censored ISPs, and private/air-gapped environments — **without ever relaxing Ed25519 witness or SHA-256 / BEP-52 cryptographic verification**.

---

## 1. Configurable Untrusted Hugging Face Mirrors (`--hf-mirrors`)

When `huggingface.co` is slow or blocked, point OpenFace at any Hugging Face-compatible HTTPS mirror (e.g. `https://hf-mirror.com`):

```bash
# CLI pull or run
openface pull Qwen/Qwen3-0.6B-FP8 --hf-mirrors https://hf-mirror.com
openface run unsloth/Qwen3-4B-GGUF --hf-mirrors https://hf-mirror.com

# Persistent environment variable (works across openface, openface-seeder, and openface serve)
export OPENFACE_HF_MIRRORS="https://hf-mirror.com"
```

**Security model:** Mirrors are treated strictly as **untrusted byte caches**. Canonical BitTorrent InfoHashes (`btih`/`btmh`) are never modified; every downloaded file is still verified byte-for-byte against the Ed25519-signed manifest's SHA-256 checksum and BEP-52 Merkle piece hashes.

---

## 2. Custom UDP & HTTPS Trackers

Append additional trackers or replace the built-in tracker list entirely:

```bash
# Append extra UDP and/or HTTPS trackers
openface pull Qwen/Qwen3-0.6B-FP8 --p2p \
  --extra-trackers "https://tracker.example.org/announce,udp://tracker2.example.org:6969/announce"

# Replace default trackers from a line-delimited file (# comments supported)
openface-seeder --trackers-file /etc/openface/trackers.txt

# Environment variables
export OPENFACE_EXTRA_TRACKERS="https://tracker.example.org/announce"
export OPENFACE_TRACKERS="https://only-this-tracker.example.org/announce"
export OPENFACE_TRACKERS_FILE="/etc/openface/trackers.txt"
```

All tracker URLs are validated against SSRF rules (public `udp://` and `https://` trackers only; loopback/private/metadata IPs blocked).

---

## 3. Granular HTTP/HTTPS & SOCKS5 / SOCKS5h Proxy Routing

OpenFace honors standard `HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY`, and `NO_PROXY`, **plus** split per-component proxy overrides so you can route catalog lookups and WebSeeds through a proxy while keeping high-throughput P2P swarms direct:

| Flag | Environment Variable | Traffic Routed |
| :--- | :--- | :--- |
| `--proxy` | `OPENFACE_PROXY` | Default proxy for all components |
| `--catalog-proxy` | `OPENFACE_CATALOG_PROXY` | Catalog API, mirror failover, snapshots, `.torrent` metadata |
| `--webseed-proxy` | `OPENFACE_WEBSEED_PROXY` | BEP-19 WebSeeds & Hugging Face / `--hf-mirrors` byte transfers |
| `--p2p-proxy` | `OPENFACE_P2P_PROXY` | BitTorrent TCP peer dials & HTTPS trackers (`socks5://` / `socks5h://`) |

Example — proxy catalog + WebSeeds through local SOCKS5/HTTP proxy while keeping BitTorrent P2P direct:

```bash
openface pull Qwen/Qwen3-0.6B-FP8 --p2p \
  --catalog-proxy socks5h://127.0.0.1:1080 \
  --webseed-proxy http://127.0.0.1:7890

# Docker seeder example (.env)
OPENFACE_CATALOG_PROXY=socks5h://127.0.0.1:1080
OPENFACE_WEBSEED_PROXY=http://127.0.0.1:7890
OPENFACE_HF_MIRRORS=https://hf-mirror.com
SEED_CATALOG=true
```

> **Note on `socks5h://` vs `socks5://`:** Use `socks5h://` (especially with Tor `socks5h://127.0.0.1:9050`) so DNS resolution happens remotely through the proxy with zero local DNS leaks. Proxy credentials (`user:pass@`) are always redacted as `***@` in logs, `openface status`, and `openface doctor`.

---

## 4. Network Diagnostics (`openface doctor`)

Run `openface doctor` to probe every layer of connectivity at once:

```bash
openface doctor \
  --hf-mirrors https://hf-mirror.com \
  --catalog-proxy socks5h://127.0.0.1:1080 \
  --extra-trackers https://tracker.example.org/announce
```

Checks performed:
- **Gateway & mirror failover** (`/healthz` across primary + failover mirrors)
- **Proxy health & local Tor detection** (redacted validation + TCP reachability + `127.0.0.1:9050`/`9150` detection)
- **Hugging Face & `--hf-mirrors` reachability**
- **UDP (BEP-15 connect) & HTTPS tracker reachability** with latency
- **Mainline DHT bootstrap reachability** (UDP KRPC ping)
- **NAT / incoming port reachability**, witness pinning, disk space, and local runners.

Pass `--offline` to skip all live network probes.
