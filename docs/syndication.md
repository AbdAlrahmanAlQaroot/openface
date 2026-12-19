# OpenFace Syndication & Open Discovery Protocols

OpenFace distributes verified AI archive metadata across **13 independent, protocol-agnostic discovery channels**. Even if a domain is blocked, a gateway goes offline, or an upstream repository is deleted, clients and community mirrors can still discover, cryptographically verify, and download BitTorrent v2 model and dataset swarms.

---

## Protocol Matrix

| # | Protocol | Endpoint / Transport | DNS Required? | Cryptographic Trust | Best For |
| :- | :--- | :--- | :--- | :--- | :--- |
| **1** | **HTTPS Catalog Snapshot** | `GET /api/v1/snapshot/catalog.jsonl` (`?slim=1`) | Yes | Ed25519 manifest attestations (fail-closed) | Fast sync, read-only mirrors, offline backups, CI |
| **2** | **Tor v3 `.onion` Mirror** | `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion` | **No** | Pinned Ed25519 witness keys | Censorship-resistant browsing & API access without DNS |
| **3** | **Mainline DHT (BEP-44) + Catalog Torrent** | UDP Mainline DHT (`of1:` per-repo + live `openface:catalog:latest` via `/api/v1/dht/catalog` & `/api/v1/snapshot/catalog.torrent`) | **No** | Ed25519 mutable DHT envelopes + BEP-52 Merkle tree | Pure serverless `openface sync --dht` & `openface pull --dht` |
| **4** | **RSS 2.0 Feed** | `GET /feed.xml`, `/api/v1/feed.xml`, `/api/v1/rss` (`?org=`) | Optional (works over `.onion`) | Verified-only `.torrent` enclosures (BEP-52 hashes) | qBittorrent RSS Auto-Downloader, feed readers, archival bots |
| **5** | **JSON Feed 1.1** | `GET /feed.json`, `/api/v1/feed.json` (`?org=`) | Optional (works over `.onion`) | Verified-only `.torrent` attachments & commit metadata | Modern feed readers, bots, Discord/Matrix/Slack relays |
| **6** | **Torznab API** | `GET /api/v1/torznab` (`caps`, `search`, `tvsearch`) | Optional (works over `.onion`) | Verified-only `.torrent` + `infohash_v2` attributes | Prowlarr, Jackett, automated homelab / NAS indexers |
| **7** | **Nostr NIP-35 (`kind:2003`)** | Public `wss://` relays + `/.well-known/nostr.json` + `/api/v1/nostr/events` | Optional | **Dual-Crypto Trust Bridge**: BIP-340 Schnorr **+** Ed25519 BEP-44 witness | Decentralized gossip, zero-key mirror rebroadcast |
| **8** | **ActivityPub / Fediverse** | `@archive@openface.co` (`/.well-known/webfinger`, `/ap/actor`, `/ap/outbox`) | Yes | Read-only signed actor & canonical archive links | Mastodon, Misskey, Pleroma, and Fediverse followers |
| **9** | **ATProto / Bluesky (`did:web`)** | `/.well-known/did.json` (`did:web:openface.co`) + XRPC posts | Yes | W3C `did:web` + Multikey verification method | Bluesky archival feed & open AT Protocol indexers |
| **10** | **Git / Codeberg / Radicle Mirror** | [Codeberg Catalog Mirror](https://codeberg.org/openface-ai/openface-catalog-mirror), [Codeberg Source](https://codeberg.org/openface-ai/openface), Radicle `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n` | Optional (`rad` P2P) | Ed25519 attestations + sorted `SHA256SUMS.txt` | Permanent Git-native & P2P mirrors on GitHub, Codeberg, Radicle |
| **11** | **DNSSEC `TXT` Bootstrap** | `_openface.openface.{co,fi,cx}` (all live `AD=true`: `v=of1;k=...;m=...;cat=...;dht=...`) | DNSSEC / DoH | DNSSEC `AD=true` + canonical Ed25519 key fingerprints | Zero-config witness key, multi-TLD mirror & DHT root discovery |
| **12** | **IPFS / IPNS Snapshot** | `/ipns/openface.co/catalog.jsonl.gz` (`openface resolve --ipns`) | Optional (CID) | Content-addressed CID + pinned Ed25519 witness checks | Censorship-resistant IPFS gateway & pinning networks |
| **13** | **HMAC-SHA256 Webhooks** | Push HTTP `POST` (`X-OpenFace-Signature-256: sha256=<hmac>`) | Yes | Constant-time HMAC-SHA256 + idempotent delivery IDs | Lab automation, mirror triggers, alerting & chat bots |

---

## 1. HTTPS Catalog Snapshot (`?slim=1`) & Independent Mirrors

Every OpenFace gateway exports the complete verified catalog as pre-gzipped newline-delimited JSON with `ETag` (`304 Not Modified`), singleflight coalescing, and an optional `?slim=1` compact mode (stripping per-file lists and slice arrays while preserving manifest metadata, swarm health, and upstream drift flags):

```bash
# Compact slim snapshot (fast CLI search & lightweight sync)
curl -fsSL --compressed "https://openface.co/api/v1/snapshot/catalog.jsonl?slim=1" -o openface-catalog-slim.jsonl

# Full snapshot including complete per-file SHA-256 trees
curl -fsSL --compressed "https://openface.co/api/v1/snapshot/catalog.jsonl" -o openface-catalog-snapshot.jsonl
```

Run an independent read-only mirror that continuously syncs the catalog, `.torrent` blobs, and verified Nostr NIP-35 events while enforcing OpenFace's pinned Ed25519 witness keys:

```bash
docker run -d --name openface-mirror --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 8080:8080 -v openface-mirror:/data \
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
  -e OPENFACE_DHT_REPUBLISH=true \
  ghcr.io/openface-ai/openface-api:v0.5.0
```

Built-in multi-TLD, multi-region gateways (automatic CLI failover via `openface pull`):
- Primary (Helsinki, FI): `https://openface.co`
- Independent Fallback Domains (Njalla + deSEC DNSSEC `AD=true`): `https://openface.fi` (Stockholm, SE), `https://openface.cx` (Chicago, US)
- Regional Mirrors: `https://us.mirror.openface.{co,fi,cx}` (US Chicago), `https://nl.mirror.openface.{co,fi,cx}` (NL Amsterdam), `https://se.mirror.openface.{co,fi,cx}` (SE Stockholm)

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
- All outbound clearnet syndicators (`--nostr-republish`, Bluesky XRPC, webhooks, IPNS gateway fetches, and DoH lookups) fail closed / default to disabled so Tor mirrors **never** leak clearnet connections.
- `/api/v1/preview` automatically forces offline-cache-only mode on `.onion` hosts (or globally via `--preview-offline-only=true`) to eliminate clearnet correlation leaks.

---

## 3. Mainline BitTorrent DHT (BEP-44) & Catalog Torrent (`openface sync --dht`)

OpenFace publishes **two** complementary BEP-44 mutable DHT layers signed by OpenFace's pinned Ed25519 witnesses:

1. **Per-Repo Pointers (`of1:` deterministic salt):** Compact (~140-byte) BEP-44 mutable records enabling direct serverless resolution of any single archive:
   ```bash
   openface resolve Qwen/Qwen3-0.6B-FP8 --dht
   openface pull Qwen/Qwen3-0.6B-FP8 --dht --p2p
   ```
2. **Live Signed Whole-Catalog Snapshot Torrent (`openface:catalog:latest` salt):** Packs the deterministic verified `catalog.jsonl.gz` into a Hybrid BEP-52 `.torrent` (`openface-catalog-snapshot`) and signs a BEP-44 pointer advertising its `infohash_v2`, `infohash_v1`, entry count, and timestamp. Both live endpoints are served on every gateway (`GET /api/v1/dht/catalog` for the signed BEP-44 envelope and `GET /api/v1/snapshot/catalog.torrent` for the `.torrent` blob) and auto-seeded by `openface-seeder` (`SEED_CATALOG=true`). Clients enforce strict anti-zip-bomb limits (**32 MiB** compressed wire cap, **64 MiB** uncompressed cap) and verify every entry's Ed25519 v2 witness signature before caching:
   ```bash
   # Inspect the live signed BEP-44 catalog pointer and fetch its .torrent
   curl -fsSL https://openface.co/api/v1/dht/catalog | jq .
   curl -fsSL https://openface.co/api/v1/snapshot/catalog.torrent -o catalog.torrent

   # Sync the entire verified catalog strictly over BitTorrent Mainline DHT (zero DNS / zero HTTP gateways)
   openface sync --dht
   ```

Because BEP-44 records expire after ~2 hours on Mainline DHT, any unprivileged mirror can refresh both per-repo and catalog pointers **keylessly** (zero private keys on the server) via `--dht-republish` / `OPENFACE_DHT_REPUBLISH=true`.

---

## 4. RSS 2.0, JSON Feed 1.1 & `?org=` Subscriptions

OpenFace serves verified-only feeds with `ETag` caching, `HEAD` support, and identical query filter semantics across both **RSS 2.0** and **JSON Feed 1.1**:

- **RSS 2.0:** `https://openface.co/feed.xml`, `/api/v1/feed.xml`, `/api/v1/rss`
- **JSON Feed 1.1 (`https://jsonfeed.org/version/1.1`):** `https://openface.co/feed.json`, `/api/v1/feed.json`

Unverified placeholder entries without a verified `.torrent` blob are **never** emitted.

### Supported Query Filters

| Parameter | Values | Example |
| :--- | :--- | :--- |
| `org` | Comma-separated org names (up to 25, case-insensitive) | `/feed.json?org=Qwen,deepseek-ai` |
| `tier` | `0`, `1`, `2` | `/feed.xml?tier=0` (Tier-0 Noah's Ark essentials) |
| `type` | `model`, `dataset` | `/feed.xml?type=model` |
| `official` | `1`, `true` | `/feed.xml?official=1` (allowlisted labs & orgs only) |
| `rescued` / `status=rescued` | `1`, `true` / `rescued` | `/feed.xml?status=rescued` (confirmed deleted/gated upstream) |
| `safe` | `1`, `true` | `/feed.xml?safe=1` (excludes pickle `.bin/.pt/.pkl` and `.py` code) |
| `format` | `gguf`, `safetensors`, `parquet`, `multimodal` | `/feed.json?format=gguf&safe=1` |
| `q` | Free-text search | `/feed.xml?q=Qwen3` |
| `limit` / `offset` | `1..200` (default `50`) / `>= 0` | `/feed.json?tier=0&limit=100` |

### qBittorrent RSS Auto-Downloader Setup

1. Open qBittorrent -> **Tools -> Options -> RSS** and enable **RSS Reader** and **Auto Downloading of RSS Torrents** (recommended refresh interval: `30` minutes).
2. Switch to the **RSS** tab, click **New subscription**, and paste a filtered OpenFace feed URL — for example:
   - Rescue every upstream-deleted safe archive: `https://openface.co/feed.xml?status=rescued&safe=1`
   - Mirror Tier-0 safe models: `https://openface.co/feed.xml?tier=0&type=model&safe=1`
   - Follow specific labs: `https://openface.co/feed.xml?org=Qwen,deepseek-ai,allenai&safe=1`
   - Auto-grab new GGUF releases from official orgs: `https://openface.co/feed.xml?format=gguf&official=1`
3. Click **RSS Downloader... -> Add Rule**, set **Must Contain** (`*`), destination folder, category `openface`, and bind your OpenFace subscription.
4. Click **Close**. qBittorrent automatically fetches each verified `.torrent` enclosure from `/api/v1/repos/{type}/{org}/{repo}/torrent` and joins both P2P swarms and BEP-19 WebSeeds.

---

## 5. Torznab API & Prowlarr Integration

OpenFace implements the Torznab 1.x XML specification at `/api/v1/torznab` with freeleech metadata (`downloadvolumefactor=0`, `uploadvolumefactor=1`), `infohash` (v1 / truncated v2 fallback), `infohash_v2` (full 64-char SHA-256 BEP-52 hash), and `magneturl`.

- **Capabilities:** `GET https://openface.co/api/v1/torznab?t=caps`
- **Search:** `GET https://openface.co/api/v1/torznab?t=search&q=Qwen&cat=8010`
- **Prowlarr Alias:** `GET https://openface.co/api/v1/torznab?t=tvsearch&q=Qwen`
- **Categories:** `8000` (AI / All), `8010` (Models), `8020` (Datasets)
- Supports all feed filters (`org`, `tier`, `official`, `rescued` / `status=rescued`, `safe`, `format`, `limit` up to `200`, `offset`).

### Prowlarr Setup (Generic Torznab)

1. In Prowlarr, go to **Indexers -> Add Indexer** and select **Generic Torznab**.
2. Set **Name:** `OpenFace`, **URL:** `https://openface.co/api/v1/torznab`, leaving **API Path** and **API Key** blank.
3. Click **Test** and **Save**.

---

## 6. Nostr NIP-35 (`kind:2003`) & Keyless Mirror Rebroadcast

OpenFace publishes cryptographically signed **NIP-35 (`kind:2003`)** BitTorrent events over standard Nostr relays so anyone can discover OpenFace torrents even if every OpenFace web domain is seized or unreachable.

### Event Structure & Dual-Crypto Trust Bridge

Every OpenFace NIP-35 event includes standard NIP-35 tags (`x`, `btmh`, `title`, `size`, top 64 `file` tags, safe `tracker`, `webseed`, topic tags `t`, `d`, `openface_repo`) plus the **Dual-Crypto Trust Bridge**:

```json
["openface_witness", "<ed25519-witness-pubkey-hex>", "<base64-json-signed-bep44-dht-record>"]
```

Clients verify **both** the BIP-340 Schnorr event signature **and** the embedded Ed25519 BEP-44 witness signature against pinned OpenFace witness keys (strictly fail-closed).

### Gateway Endpoints & Keyless Mirror Config

| Endpoint | Purpose |
| :--- | :--- |
| `GET /.well-known/nostr.json` | NIP-05 identity mapping `{"names":{"_":"<hex>","archive":"<hex>"}}` (plus `relays` when configured; returns `404` when `--nostr-pubkey` is unset). |
| `GET /api/v1/nostr/events` | Rate-limited, `gzip` + `ETag` (`304 Not Modified`) JSON array of verified pre-signed `kind:2003` events stored on disk at `<DataDir>/nostr_events.json`. |
| `POST /api/v1/nostr/events` | Authenticated event ingestion gated strictly behind `OPENFACE_PUBLISH_TOKEN` (fail-closed if read-only or token unset). |

```bash
openface-api \
  --data-dir /data \
  --upstream-mirror https://openface.co \
  --nostr-pubkey <64-char-hex-or-npub1...> \
  --nostr-relays wss://relay.damus.io,wss://nos.lol,wss://relay.nostr.band \
  --nostr-republish=true
```

---

## 7. ActivityPub / Fediverse (`@archive@openface.co`)

OpenFace implements a lightweight, **read-only** ActivityPub `Service` actor so Mastodon and Fediverse users can discover and follow Tier-0 and `RESCUED` archival announcements natively:

| Endpoint | Content-Type | Purpose |
| :--- | :--- | :--- |
| `GET /.well-known/webfinger?resource=acct:archive@openface.co` | `application/jrd+json` | RFC 7033 WebFinger discovery resolving `@archive@openface.co` to `/ap/actor`. |
| `GET /ap/actor` | `application/activity+json` | ActivityStreams `Service` actor document (optional RSA/Ed25519 public key PEM only; private keys are rejected). |
| `GET /ap/outbox` / `/ap/outbox?page=1` | `application/activity+json` | Paginated `OrderedCollection` / `OrderedCollectionPage` of strictly HTML-escaped `Create -> Note` activities for Tier-0 & `RESCUED` verified archives (bounded to max 200 items/page). |
| `/ap/inbox` | `application/activity+json` | Read-only inbox returning `405 Method Not Allowed` (`204` on `OPTIONS`) without buffering untrusted request bodies. |

---

## 8. ATProto / Bluesky (`did:web`)

OpenFace supports W3C `did:web` identity discovery and opt-in AT Protocol (`app.bsky.feed.post`) archival announcements:

- **`GET /.well-known/did.json`:** Serves a valid W3C `did:web:<domain>` document binding `alsoKnownAs: ["at://<handle>"]`, optional `#atproto` Multikey verification method (`publicKeyMultibase`), and optional `#atproto_pds` endpoint.
- **Opt-in Bluesky Publishing:** Posts are strictly capped to AT Protocol's 300-grapheme limit, deduplicated via `BroadcastDeduper`, rate-bounded per sweep (default 20 posts/run), and authenticate via a dedicated Bluesky App Password (never logged). Outbound XRPC traffic is strictly blocked when `.onion` / `DisableOutbound` is active.

---

## 9. Git / Codeberg / Radicle Catalog Mirror (`openface syndicate git-mirror`)

Export the entire verified catalog into a deterministic, completely offline Git repository layout with atomic temp+rename writes and path-traversal hardening:

```bash
openface syndicate git-mirror \
  --api https://openface.co \
  --out ./openface-catalog-mirror
```

Generated layout:
- `catalog.jsonl` — lexicographically sorted verified catalog entries (with Ed25519 attestations intact)
- `manifests/<type>/<org>/<repo>.json` — individual pretty-printed canonical manifests
- `README.md` — live archival counts, Tier-0/RESCUED totals, and offline verification instructions
- `SHA256SUMS.txt` — sorted SHA-256 checksums covering every exported file (verify offline with `sha256sum -c SHA256SUMS.txt`)

### Live Official Multi-Forge & P2P Mirrors (`v0.5.0`)
- **Codeberg Static Catalog Mirror:** `https://codeberg.org/openface-ai/openface-catalog-mirror` (direct gzipped snapshot: `https://codeberg.org/openface-ai/openface-catalog-mirror/raw/branch/main/catalog.jsonl.gz`)
- **Codeberg Source & Signed Releases (35 assets):** `https://codeberg.org/openface-ai/openface` ([`v0.5.0`](https://codeberg.org/openface-ai/openface/releases/tag/v0.5.0))
- **Radicle P2P Source Repository:** RID `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n` via seed `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`:
  ```bash
  rad clone rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n --seed z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776
  ```

Automated daily syncing to GitHub and Codeberg is provided in [`.github/workflows/catalog-mirror.yml`](../.github/workflows/catalog-mirror.yml). For peer-to-peer Git replication of your own exported catalog mirror with zero central forge, initialize the exported folder with [Radicle](https://radicle.xyz/) (`rad init && rad sync`).

---

## 10. DNSSEC `TXT` Bootstrap (`_openface.openface.{co,fi,cx}`)

OpenFace publishes live DNSSEC-signed (`AD=true`) bootstrap pointers across three independent TLDs and authoritative DNS setups (`_openface.openface.co`, `_openface.openface.fi`, and `_openface.openface.cx` on Njalla + deSEC) using deterministic, order-independent, RFC 1035 `<= 255`-byte chunks:

```text
_openface.openface.co.  300  IN  TXT  "v=of1;k=<ed25519-witness-hex>;m=https://openface.co,https://openface.fi,https://openface.cx,...;cat=<catalog-infohash-v2>;dht=<dht-pubkey-hex>"
```

Fields:
- `v=of1` — schema version tag
- `k=` — canonical 64-char hex Ed25519 witness public key fingerprints
- `m=` — comma-separated HTTPS mirror URLs
- `cat=` — latest 64-char hex `infohash_v2` of the catalog snapshot torrent
- `dht=` — canonical 64-char hex Ed25519 key publishing `openface:catalog:latest` on BEP-44 DHT
- `ts=` — optional Unix timestamp

Verify over DNSSEC or DNS-over-HTTPS (`AD=true` Authenticated Data) on all three TLDs:

```bash
# Generate RFC 1035 _openface.<domain> TXT records from your live catalog
openface syndicate dns-txt --api https://openface.co --domain openface.co

# Verify live DNSSEC AD=true bootstrap across all three independent TLDs
dig +dnssec TXT _openface.openface.co _openface.openface.fi _openface.openface.cx
openface resolve --dns openface.fi --doh https://cloudflare-dns.com/dns-query --require-dnssec
```

---

## 11. IPFS / IPNS Snapshot Pinning (`openface resolve --ipns`)

OpenFace exports content-addressed IPFS/IPNS catalog bundles (`catalog.jsonl.gz`, `catalog.torrent`, `catalog.dht.json`, `SHA256SUMS.txt`) ready for `ipfs add -r` and IPNS publishing.

Clients resolve `/ipns/<name>/catalog.jsonl.gz` or `/ipfs/<cid>/catalog.jsonl.gz` over SSRF-hardened HTTPS gateways (`fastfetch.SafeDialContext`), enforce the same **32 MiB** wire / **64 MiB** decompressed anti-zip-bomb caps, and fail closed unless every entry passes pinned Ed25519 witness verification:

```bash
# Resolve and verify the latest signed catalog snapshot via IPNS / DNSLink
openface resolve --ipns openface.co

# Or pin/fetch a specific immutable CIDv1
openface resolve --ipns bafybeigdyrzt5sfp7udm7hu76uh7y26nf3efuylqabf3oclgtqy55fbzdi
```

---

## 12. Signed HMAC-SHA256 Webhooks

Receive real-time push notifications whenever OpenFace indexes a new verified archive (`archive.verified`) or confirms an upstream deletion/gating (`archive.rescued`):

- **Headers:**
  - `X-OpenFace-Event`: `archive.verified` or `archive.rescued`
  - `X-OpenFace-Delivery`: deterministic idempotent event ID
  - `X-OpenFace-Signature-256`: `sha256=<64-hex-hmac-sha256>` computed over the exact raw JSON body using your shared secret
- **Security guarantees:** Strict HTTPS-only target validation (`OPENFACE_WEBHOOK_URLS` + `OPENFACE_WEBHOOK_SECRET`, optional `OPENFACE_WEBHOOK_DEDUP_FILE`), pre-dial + post-DNS SSRF blocking of loopback/RFC1918/CGNAT/link-local/cloud metadata IPs, redirect blocking, 64 KiB response cap, idempotent deduplication, and automatic outbound block when `OPENFACE_ONION_MODE=true` on `.onion` mirrors.

Verify webhook signatures in your receiver using constant-time comparison (`hmac.compare_digest` / `crypto.timingSafeEqual`) against `HMAC-SHA256(secret, raw_body)`.

---

## See Also

- [Track F Ecosystem Activation Playbook](ecosystem-activation.md) — step-by-step production rollout for Nostr, DNSSEC, Homebrew/Scoop/WinGet, ActivityPub, ATProto, Git mirror, and external witness onboarding.
- [Become an OpenFace Witness](become-a-witness.md) — independent Ed25519 v2 co-signing.
- [Contributor Node Setup Reference](node-setup.md) — mirrors, seeders, and local runners.
