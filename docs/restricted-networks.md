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

**Security model & redirect behavior:** Mirrors are treated strictly as **untrusted byte caches**. When `--hf-mirrors` / `OPENFACE_HF_MIRRORS` is configured, OpenFace prioritizes the configured mirrors ahead of `huggingface.co` for SHA-256-pinned HTTP pulls and rewrites `huggingface.co`/`hf.co` BEP-19 WebSeed URLs (including `302 Found` redirects emitted by `openface.co/ws/...` while preserving `.pad/` alignment synthesis) so zero requests stall against a blocked `huggingface.co`. A mirror's own redirects are followed as they are, including one back to `huggingface.co`. Canonical BitTorrent InfoHashes (`btih`/`btmh`) are never modified, `HF_TOKEN` / `Authorization` headers are stripped on mirror requests, and every downloaded file is still verified byte-for-byte against the Ed25519-signed manifest's SHA-256 checksum and BEP-52 Merkle piece hashes.

---

## 2. Custom UDP & HTTPS Trackers (with Built-In HTTPS Fallback)

OpenFace's default tracker roster includes both public BEP-15 UDP trackers and pure-HTTPS tracker fallbacks (`https://tracker.aburaya.live:443/announce` and `https://tracker.pmman.tech:443/announce`, served over TLS without HTTP redirect downgrades), so networks where UDP is blocked or proxied over TCP/HTTPS can still discover peers out of the box.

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
| `--p2p-proxy` | `OPENFACE_P2P_PROXY` | BitTorrent TCP peer dials, HTTPS trackers, and BEP-15 UDP trackers via RFC 1928 SOCKS5 UDP ASSOCIATE (`socks5://` / `socks5h://`) |
| `--tracker-proxy` | `OPENFACE_TRACKER_PROXY` | BitTorrent tracker announces **only** (HTTPS + BEP-15 UDP via SOCKS5 UDP ASSOCIATE), leaving outgoing TCP BitTorrent peer connections direct |
| `--proxy-peer-connections` | `OPENFACE_PROXY_PEER_CONNECTIONS` | `true` (default) routes TCP peers through `--p2p-proxy`/`--proxy`; set `false` to proxy trackers only while keeping bulk P2P peer transfers direct |

Example 1 — proxy catalog + WebSeeds through local SOCKS5/HTTP proxies while keeping BitTorrent P2P direct:

```bash
openface pull Qwen/Qwen3-0.6B-FP8 --p2p \
  --catalog-proxy socks5h://127.0.0.1:1080 \
  --webseed-proxy http://127.0.0.1:7890
```

Example 2 — proxy **trackers only** (when trackers are blocked, but direct P2P peer connections work at full speed without consuming proxy bandwidth):

```bash
# Dedicated --tracker-proxy keeps TCP peers, uTP, and Mainline DHT direct:
openface pull Qwen/Qwen3-0.6B-FP8 --p2p \
  --hf-mirrors https://hf-mirror.com \
  --tracker-proxy socks5h://127.0.0.1:1080

# Equivalent using --p2p-proxy with --proxy-peer-connections=false:
openface-seeder \
  --p2p-proxy socks5h://127.0.0.1:1080 \
  --proxy-peer-connections=false \
  --hf-mirrors https://hf-mirror.com

# Docker seeder example (.env)
OPENFACE_CATALOG_PROXY=socks5h://127.0.0.1:1080
OPENFACE_TRACKER_PROXY=socks5h://127.0.0.1:1080
OPENFACE_HF_MIRRORS=https://hf-mirror.com
SEED_CATALOG=true
```

> **Note on `socks5h://` vs `socks5://` and direct peers/DHT:** Use `socks5h://` (especially with Tor `socks5h://127.0.0.1:9050`) so DNS resolution happens remotely through the proxy with zero local DNS leaks. When using `--tracker-proxy` alone or `--proxy-peer-connections=false`, outgoing BitTorrent TCP/uTP peer connections and Mainline DHT UDP remain **direct** (do not set `--proxy-peer-connections=false` if you need your host IP hidden from swarm peers). Proxy credentials (`user:pass@`) are always redacted as `***@` in logs, `openface status`, and `openface doctor`.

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
- **Gateway & multi-TLD mirror failover** (`/healthz` across `openface.co`, `openface.fi`, `openface.cx`, and regional mirrors)
- **Proxy health & local Tor detection** (redacted validation + TCP reachability + `127.0.0.1:9050`/`9150` detection)
- **Hugging Face & `--hf-mirrors` reachability**
- **UDP (BEP-15 connect) & HTTPS tracker reachability** with latency
- **Mainline DHT bootstrap reachability** (UDP KRPC ping)
- **NAT / incoming port reachability**, witness pinning, disk space, and local runners.

Pass `--offline` to skip all live network probes.

---

## 5. Multi-TLD Failover, Sovereign Forge Mirrors & Offline Local App (`openface ui --offline`)

Even when `openface.co` or `github.com` is blocked or degraded on your network, OpenFace clients fail over automatically across independent TLDs, DNSSEC bootstrap records, sovereign forges, and offline caches:

- **Multi-TLD Gateway Failover (`openface.co` -> `openface.fi` -> `openface.cx`):**
  - Primary: `https://openface.co` (Helsinki, FI)
  - Independent Fallback Domains (Njalla + deSEC DNSSEC `AD=true`): `https://openface.fi` (Stockholm, SE) and `https://openface.cx` (Chicago, US)
  - Regional Mirrors: `us`/`nl`/`se.mirror.openface.{co,fi,cx}`
  - DNSSEC TXT Bootstrap (all live `AD=true`): `_openface.openface.co`, `_openface.openface.fi`, `_openface.openface.cx`
  - Tor v3 `.onion`: `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`
- **Codeberg Releases & Static Catalog Mirror Fallback:**
  - **Signed Binaries (`v0.5.0`, 35 signed assets):** `https://codeberg.org/openface-ai/openface/releases/tag/v0.5.0` (`openface update` and installers fail over to Codeberg and `openface.fi`/`openface.cx` automatically while verifying `SHA256SUMS.txt.sig`)
  - **Static Catalog Mirror (`catalog.jsonl.gz`):** `https://codeberg.org/openface-ai/openface-catalog-mirror` (raw snapshot: `https://codeberg.org/openface-ai/openface-catalog-mirror/raw/branch/main/catalog.jsonl.gz`)
- **Radicle P2P Source Mirror (Zero Central Forge):**
  ```bash
  rad clone rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n --seed z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776
  ```
- **Offline Desktop App (`openface ui --offline`):**
  ```bash
  # Browse, search, verify, run locally, and pull (--offline --p2p) strictly from your verified local snapshot cache
  openface ui --offline
  ```
  Even without `--offline`, `openface ui` automatically falls back to your verified local snapshot cache whenever the upstream gateway is unreachable or returns HTTP `5xx`, `403`, `429`, or `451`.
