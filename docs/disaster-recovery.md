# OpenFace Disaster Recovery & Zero-Lockout Runbook

OpenFace is engineered so no single domain seizure, hosting account suspension, or forge takedown can destroy the catalog or stop users from pulling and seeding verified open-weight models.

## 1. Recovery Time Objectives

| Failure Scenario | Automatic Client Mitigation (0 Operator Action) | Full Operator Restoration |
| :--- | :--- | :--- |
| Primary domain (`openface.co`) suspended | 7-tier client cascade fails over automatically to pinned independent-TLD fallback domains (`https://openface.fi` Stockholm SE, `https://openface.cx` Chicago US on Njalla + deSEC DNSSEC `AD=true`), regional mirrors `us`/`nl`/`se.mirror.openface.{co,fi,cx}`, DNSSEC `_openface.openface.{co,fi,cx}` TXT (`AD=true`), [Codeberg Static Catalog Mirror](https://codeberg.org/openface-ai/openface-catalog-mirror), BEP-44 DHT `openface:catalog:latest` (`catalog.torrent`), Nostr NIP-35, and Tor `.onion` (`http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`) | Point replacement domain + publish `_openface.<domain>` TXT + update `OPENFACE_PUBLIC_URL` (~5 min) |
| Primary VPS (Helsinki) locked out / destroyed | Read-only mirrors (`openface.fi`, `openface.cx`, `us`/`se`/`nl.mirror.openface.{co,fi,cx}`, `.onion`), static Git/Codeberg catalog mirrors, and volunteer `catalog.torrent` seeders (`SEED_CATALOG=true`) keep serving reads & P2P swarms | Restore encrypted off-provider backup OR bootstrap directly from public signed `catalog.torrent` / Codeberg catalog mirror (~5 min) |
| GitHub org / releases suspended | `openface update`, `install.sh`, `install.ps1` fail over to [Codeberg Releases (`v0.5.0`, 35 signed assets)](https://codeberg.org/openface-ai/openface/releases/tag/v0.5.0), mirror `/releases/` (`openface.co`/`openface.fi`/`openface.cx`), or BitTorrent release torrent (all Ed25519-verified); source mirrors live on [Codeberg](https://codeberg.org/openface-ai/openface) and **Radicle P2P** (`rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n`, seed `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`) | Push source & releases to Codeberg + Radicle (`mirror-source.yml`) (~2 min) |

---

## 2. Fast Master Restore from Encrypted Off-Provider Backup (5 Minutes)

Encrypted hourly snapshots of Helsinki `/data` (`catalog.json`, `.torrent` blobs, Nostr event cache, worker state) are replicated to independent off-provider hosts.

1. Provision a fresh Linux host with Docker + Docker Compose and copy your encrypted archive (`openface-data-YYYYMMDD-HHMM.tar.gz.enc`) and offline decryption key (`helsinki-backup.key`).
2. Decrypt and verify integrity:
   ```bash
   openssl enc -d -aes-256-cbc -pbkdf2 -iter 200000 \
     -in openface-data-latest.tar.gz.enc \
     -pass file:/path/to/helsinki-backup.key \
     | tar -xzf - -C /opt/openface/data
   ```
3. Restore `/opt/openface/.env`, mount the Ed25519 witness key (`0600`) for signed BEP-44 `openface:catalog:latest` DHT publishing, and start the stack:
   ```bash
   docker compose up -d openface-api caddy
   curl -fsS http://127.0.0.1:8080/api/v1/dht/catalog | head -c 300
   ```

---

## 3. Zero-Backup Recovery from Public Signed `catalog.torrent`, Codeberg & Radicle

Even if **every** private backup were lost simultaneously, both the source code and the complete Ed25519-attested catalog are publicly replicated across independent domains (`openface.fi`, `openface.cx`), BitTorrent seeders, Mainline DHT (`openface:catalog:latest`), GitHub, Codeberg, and Radicle P2P:

1. Clone source code without GitHub (if needed):
   ```bash
   # Option A: Codeberg Source & Releases Mirror (v0.5.0: 35 signed assets)
   git clone --branch v0.5.0 --depth 1 https://codeberg.org/openface-ai/openface.git

   # Option B: Radicle P2P (zero central forge)
   rad clone rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n --seed z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776
   ```
2. Fetch the latest Ed25519-verified catalog snapshot from any surviving source:
   ```bash
   # Option A: From any surviving failover gateway (openface.co, openface.fi, openface.cx)
   openface search --api https://openface.fi ""   # populates ~/.openface/cache/catalog-snapshot.jsonl

   # Option B: Directly from the live Codeberg Static Catalog Mirror
   curl -fsSL https://codeberg.org/openface-ai/openface-catalog-mirror/raw/branch/main/catalog.jsonl.gz \
     -o catalog.jsonl.gz

   # Option C: Pure P2P via Mainline DHT (zero DNS / zero servers)
   openface sync --dht
   openface resolve --dht Qwen/Qwen3-0.6B-FP8
   ```
3. Export a zero-backend searchable website immediately to IPFS, Codeberg Pages, Cloudflare Pages, or Tor `.onion`:
   ```bash
   openface build-static \
     --snapshot ./catalog.jsonl.gz \
     --web-dir ./web \
     --out ./static-site
   ```
4. Re-import verified manifests into a fresh `openface-api` master and resume indexing with your Ed25519 witness key.

---

## 4. Generating & Updating DNSSEC `_openface` Bootstrap TXT Records

Whenever mirror domains rotate, regenerate the `<= 255`-byte TXT records and publish them under `_openface.openface.co`, `_openface.openface.fi`, and `_openface.openface.cx` (all live with DNSSEC `AD=true` + CAA):

```bash
openface syndicate dns-txt --api https://openface.co --domain openface.co
openface syndicate dns-txt --api https://openface.fi --domain openface.fi
openface syndicate dns-txt --api https://openface.cx --domain openface.cx
```

Clients automatically query `_openface.openface.{co,fi,cx}` (including DoH fallback) if primary HTTPS endpoints fail.

---

## 5. Offline Key Backup Hygiene

Maintain offline encrypted copies (password manager + air-gapped USB) of:
1. `release-signing.key` — signs `SHA256SUMS.txt.sig` for every binary release (`73f6fd27...`).
2. `worker-witness.key` — signs canonical manifests and BEP-44 `openface:catalog:latest` DHT records (`1040fc46...` / `61c4c7ba...`).
3. `helsinki-backup.key` — AES-256-CBC PBKDF2 key decrypting hourly off-provider `/data` backups.
4. Optional Nostr signing key (`OPENFACE_NOSTR_SIGN_KEY`) and Radicle key.
