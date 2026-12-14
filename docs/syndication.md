# OpenFace Syndication & Open Discovery Protocols

OpenFace distributes verified AI archive metadata across **6 independent, protocol-agnostic discovery channels**. Even if a domain is blocked, a gateway goes offline, or an upstream repository is deleted, clients and community mirrors can still discover, cryptographically verify, and download BitTorrent v2 model and dataset swarms.

---

## Protocol Matrix

| # | Protocol | Endpoint / Transport | DNS Required? | Cryptographic Trust | Best For |
| :- | :--- | :--- | :--- | :--- | :--- |
| **1** | **HTTPS Catalog Snapshot** | `GET /api/v1/snapshot/catalog.jsonl` | Yes | Ed25519 manifest attestations (fail-closed) | Read-only mirrors, full offline catalog backups, CI |
| **2** | **Tor v3 `.onion` Mirror** | `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion` | **No** | Pinned Ed25519 witness keys | Censorship-resistant browsing & API access without DNS |
| **3** | **Mainline DHT (BEP-44)** | UDP Mainline BitTorrent DHT (`of1:` deterministic salt) | **No** | Ed25519 mutable DHT envelopes | Pure serverless `openface pull --dht` with zero HTTP gateways |
| **4** | **RSS 2.0 Feed** | `GET /feed.xml`, `/api/v1/feed.xml`, `/api/v1/rss` | Optional (works over `.onion`) | Verified-only `.torrent` enclosures (BEP-52 hashes) | qBittorrent RSS Auto-Downloader, feed readers, archival bots |
| **5** | **Torznab API** | `GET /api/v1/torznab` (`caps`, `search`, `tvsearch`) | Optional (works over `.onion`) | Verified-only `.torrent` + `infohash_v2` attributes | Prowlarr, Jackett, automated homelab / NAS indexers |
| **6** | **Nostr NIP-35 (`kind:2003`)** | Public `wss://` relays + `/.well-known/nostr.json` + `/api/v1/nostr/events` | Optional | **Dual-Crypto Trust Bridge**: BIP-340 Schnorr **+** Ed25519 BEP-44 witness | Decentralized gossip, zero-key mirror rebroadcast, censorship survival |

---

## 1. HTTPS Catalog Snapshot & Independent Mirrors

Every OpenFace gateway exports the complete verified catalog as newline-delimited JSON with `ETag` (`304 Not Modified`) and `gzip` compression:

```bash
curl -fsSL --compressed https://openface.co/api/v1/snapshot/catalog.jsonl -o openface-catalog-snapshot.jsonl
```

Run an independent read-only mirror that continuously syncs the catalog, `.torrent` blobs, and verified Nostr NIP-35 events while enforcing OpenFace's pinned Ed25519 witness keys:

```bash
docker run -d --name openface-mirror --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 8080:8080 -v openface-mirror:/data \
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
  -e OPENFACE_DHT_REPUBLISH=true \
  ghcr.io/openface-ai/openface-api:v0.4.3
```

Built-in multi-region gateways (automatic CLI failover via `openface pull`):
- Primary (Helsinki): `https://openface.co`
- US Chicago: `https://us.mirror.openface.co`
- NL Amsterdam: `https://nl.mirror.openface.co`
- SE Stockholm: `https://se.mirror.openface.co`

---

## 2. Tor v3 `.onion` Mirror (Zero-DNS)

OpenFace operates a built-in Tor v3 hidden service mirror pinned alongside `openface.co` in client witness verification:

```text
http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion
```

Use it with Tor Browser or route CLI/curl commands through a local Tor SOCKS5 proxy:

```bash
curl --socks5-hostname 127.0.0.1:9050 \
  http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion/api/v1/stats
```

**Operator Privacy Guarantees for `.onion` Mirrors:**
- `--nostr-republish` defaults to `false` so Tor mirrors **never** initiate clearnet WebSocket connections to Nostr relays.
- `/api/v1/preview` automatically forces offline-cache-only mode on `.onion` hosts (or globally via `--preview-offline-only=true`) to eliminate clearnet correlation leaks.

---

## 3. Mainline BitTorrent DHT (BEP-44)

OpenFace witnesses pre-sign compact (~140-byte) BEP-44 mutable DHT records keyed by deterministic `of1:` salts and OpenFace's pinned Ed25519 witness public keys. Any user can resolve and download an archive with **zero HTTP gateways and zero DNS**:

```bash
# Resolve the latest cryptographically signed BEP-44 pointer directly from Mainline DHT
openface resolve Qwen/Qwen3-0.6B-FP8 --dht

# Resolve and download entirely over P2P without contacting openface.co
openface pull Qwen/Qwen3-0.6B-FP8 --dht --p2p
```

Because BEP-44 records expire after ~2 hours on Mainline DHT, any unprivileged mirror can refresh them **keylessly** (zero private keys on the server) by enabling `--dht-republish` / `OPENFACE_DHT_REPUBLISH=true`.

---

## 4. RSS 2.0 Feed & qBittorrent Auto-Downloader

OpenFace serves a verified-only RSS 2.0 feed (with Torznab attributes, `ETag` caching, and `HEAD` support) at three identical paths:

- `https://openface.co/feed.xml`
- `https://openface.co/api/v1/feed.xml`
- `https://openface.co/api/v1/rss`

Unverified placeholder entries without a verified `.torrent` blob are **never** emitted.

### Supported Query Filters

| Parameter | Values | Example |
| :--- | :--- | :--- |
| `tier` | `0`, `1`, `2` | `/feed.xml?tier=0` (Tier-0 Noah's Ark essentials) |
| `type` | `model`, `dataset` | `/feed.xml?type=model` |
| `official` | `1`, `true` | `/feed.xml?official=1` (allowlisted labs & orgs only) |
| `rescued` / `status=rescued` | `1`, `true` / `rescued` | `/feed.xml?status=rescued` (confirmed deleted/gated upstream) |
| `safe` | `1`, `true` | `/feed.xml?safe=1` (excludes pickle `.bin/.pt/.pkl` and `.py` code) |
| `format` | `gguf`, `safetensors`, `parquet`, `multimodal` | `/feed.xml?format=gguf&safe=1` |
| `q` | Free-text search | `/feed.xml?q=Qwen3` |
| `limit` / `offset` | `1..200` (default `50`) / `>= 0` | `/feed.xml?tier=0&limit=100` |

### qBittorrent RSS Auto-Downloader Setup

1. Open qBittorrent -> **Tools -> Options -> RSS** and enable **RSS Reader** and **Auto Downloading of RSS Torrents** (recommended refresh interval: `30` minutes).
2. Switch to the **RSS** tab, click **New subscription**, and paste a filtered OpenFace feed URL — for example:
   - Rescue every upstream-deleted safe archive: `https://openface.co/feed.xml?status=rescued&safe=1`
   - Mirror Tier-0 safe models: `https://openface.co/feed.xml?tier=0&type=model&safe=1`
   - Auto-grab new GGUF releases from official orgs: `https://openface.co/feed.xml?format=gguf&official=1`
3. Click **RSS Downloader... -> Add Rule**:
   - **Must Contain:** `*` (or a specific model family such as `Qwen3*`)
   - **Save to a Different Directory:** e.g. `/mnt/storage/openface-models`
   - **Assign Category:** `openface`
   - **Apply Rule to Feeds:** check your OpenFace subscription
4. Click **Close**. qBittorrent automatically fetches each verified `.torrent` enclosure from `/api/v1/repos/{type}/{org}/{repo}/torrent` and joins both P2P swarms and BEP-19 WebSeeds.

---

## 5. Torznab API & Prowlarr Integration

OpenFace implements the Torznab 1.x XML specification at `/api/v1/torznab` with freeleech metadata (`downloadvolumefactor=0`, `uploadvolumefactor=1`), `infohash` (v1 / truncated v2 fallback), `infohash_v2` (full 64-char SHA-256 BEP-52 hash), and `magneturl`.

- **Capabilities:** `GET https://openface.co/api/v1/torznab?t=caps`
- **Search:** `GET https://openface.co/api/v1/torznab?t=search&q=Qwen&cat=8010`
- **Prowlarr Alias:** `GET https://openface.co/api/v1/torznab?t=tvsearch&q=Qwen`
- **Categories:**
  - `8000` — Other / AI Models (all)
  - `8010` — Models
  - `8020` — Datasets
- Supports all RSS filters (`tier`, `official`, `rescued` / `status=rescued`, `safe`, `format`, `limit` up to `200`, `offset`).

### Prowlarr Setup (Generic Torznab)

1. In Prowlarr, go to **Indexers -> Add Indexer** and select **Generic Torznab**.
2. Configure:
   - **Name:** `OpenFace`
   - **URL:** `https://openface.co/api/v1/torznab`
   - **API Path:** *(leave blank — `/api/v1/torznab` is already the full path)*
   - **API Key:** *(leave blank — public read-only indexer)*
3. Click **Test** (verifies `?t=caps` and `?t=search` / `?t=tvsearch`) and **Save**.

---

## 6. Nostr NIP-35 (`kind:2003`) & Keyless Mirror Rebroadcast

OpenFace publishes cryptographically signed **NIP-35 (`kind:2003`)** BitTorrent events over standard Nostr relays so anyone can discover OpenFace torrents even if every OpenFace web domain is seized or unreachable.

### Event Structure & Dual-Crypto Trust Bridge

Every OpenFace NIP-35 event includes:
- Standard NIP-35 tags: `["x", infohash_v1]`, `["btmh", "1220"+infohash_v2]`, `["title", ...]`, `["size", ...]`, `["file", path, size, pieces_root, sha256]` (capped to top 64 files to stay well under 512 KiB), `["tracker", ...]` (safe public trackers only), `["webseed", ...]` (`<gateway>/ws/...` + pinned Hugging Face commit URL), `["t", "openface"]`, plus topic tags (`tier0`, `gguf`, `safetensors`, `rescued`, `official`), `["d", repoType:repoID:subset:revision]`, and `["openface_repo", repoType, repoID, subset, revision]`.
- **Dual-Crypto Trust Bridge (`openface_witness`):**
  ```json
  ["openface_witness", "<ed25519-witness-pubkey-hex>", "<base64-json-signed-bep44-dht-record>"]
  ```
  Even if a Nostr publishing key (`secp256k1` BIP-340) were ever compromised, clients calling `syndicate.VerifyNIP35Witness` verify **both** the BIP-340 Schnorr event signature **and** the embedded Ed25519 BEP-44 witness signature against pinned OpenFace witness keys — rejecting forged, untrusted, cross-repo, or mismatched `btmh` events (strictly fail-closed).

### Gateway Endpoints

| Endpoint | Purpose |
| :--- | :--- |
| `GET /.well-known/nostr.json` | NIP-05 identity mapping `{"names":{"_":"<hex>","archive":"<hex>"}}` (plus `relays` when configured) with `Access-Control-Allow-Origin: *` and `Cache-Control: public, max-age=300` (returns `404` when `--nostr-pubkey` is unset). |
| `GET /api/v1/nostr/events` | Rate-limited, `gzip` + `ETag` (`304 Not Modified`) JSON array of verified pre-signed `kind:2003` events stored on disk at `<DataDir>/nostr_events.json` (keyed by `infohash_v2`, re-verified on startup). |
| `POST /api/v1/nostr/events` | Authenticated event ingestion gated strictly behind `OPENFACE_PUBLISH_TOKEN` (fail-closed if read-only or token unset). Verifies `kind:2003`, BIP-340 signature, `--nostr-pubkey` (if set), and Ed25519 `openface_witness` (if `--trusted-witnesses` is set) before atomic persistence. |

### Operator Configuration (Zero Private Keys on Servers)

Like BEP-44 DHT republishing, OpenFace gateways **never hold Nostr private signing keys**. Signing happens offline or on dedicated witness workers; public gateways and community mirrors validate and rebroadcast pre-signed events keylessly:

```bash
openface-api \
  --data-dir /data \
  --upstream-mirror https://openface.co \
  --nostr-pubkey <64-char-hex-or-npub1...> \
  --nostr-relays wss://relay.damus.io,wss://nos.lol,wss://relay.nostr.band \
  --nostr-republish=true
```

Or via environment variables:
- `OPENFACE_NOSTR_PUBKEY`: 64-char hex x-only public key (or `npub1...`) for NIP-05 and event allowlisting.
- `OPENFACE_NOSTR_RELAYS`: Comma-separated `wss://` relay URLs (non-`wss://`, loopback, private RFC1918, CGNAT, and cloud metadata IPs are strictly rejected both pre-dial and post-DNS via `fastfetch.NewSafeTransport`).
- `OPENFACE_NOSTR_REPUBLISH`: Set `true` to enable periodic keyless relay rebroadcasting (default `false` so Tor `.onion` mirrors never make clearnet connections). Rebroadcasts are tracked in `<DataDir>/nostr_broadcast_dedup.json` keyed by `repo_id|revision|infohash_v2|relay` so restarts never spam relays.
