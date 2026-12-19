# OpenFace Disaster Recovery & Zero-Lockout Runbook

OpenFace is engineered so no single domain seizure, hosting account suspension, or forge takedown can destroy the catalog or stop users from pulling and seeding verified open-weight models.

## 1. Recovery Time Objectives

| Failure Scenario | Automatic Client Mitigation (0 Operator Action) | Full Operator Restoration |
| :--- | :--- | :--- |
| Primary domain (`openface.co`) suspended | 7-tier client cascade fails over automatically to pinned independent-TLD fallback domains (`openface.fi`, `openface.cx` on deSEC), DNSSEC `_openface.openface.{co,fi,cx}` TXT, static Git/Codeberg mirrors, BEP-44 DHT `catalog.torrent`, Nostr NIP-35, and Tor `.onion` | Point replacement domain + publish `_openface.<domain>` TXT + update `OPENFACE_PUBLIC_URL` (~5 min) |
| Primary VPS (Helsinki) locked out / destroyed | Read-only mirrors (`us`, `se`, `nl`, `.onion`), static mirrors, and 80+ volunteer `catalog.torrent` seeders keep serving reads & P2P swarms | Restore encrypted off-provider backup OR bootstrap directly from public signed `catalog.torrent` (~5 min) |
| GitHub org / releases suspended | `openface update`, `install.sh`, `install.ps1` fail over to [Codeberg Releases](https://codeberg.org/openface-ai/openface), Mirror `/releases/` (`openface.co`/`openface.fi`/`openface.cx`), or BitTorrent release torrent (all Ed25519-verified); source lives on **Radicle P2P** (`rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n`, seed `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`) | Push source & releases to Codeberg + Radicle (`mirror-source.yml`) (~2 min) |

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

## 3. Zero-Backup Recovery from Public Signed `catalog.torrent` / Git Mirror

Even if **every** private backup were lost simultaneously, the complete Ed25519-attested catalog is publicly replicated across BitTorrent seeders, Mainline DHT (`BEP-44`), GitHub, and Codeberg:

1. Fetch the latest verified snapshot from any surviving source:
   ```bash
   # Option A: From any surviving mirror or static Git/Codeberg mirror
   openface search --api https://openface.co "" # populates ~/.openface/cache/catalog-snapshot.jsonl

   # Option B: Pure P2P via Mainline DHT (zero DNS / zero servers)
   openface resolve --dht Qwen/Qwen3-0.6B-FP8
   ```
2. Export a zero-backend searchable website immediately to IPFS, Codeberg Pages, Cloudflare Pages, or Tor `.onion`:
   ```bash
   openface build-static \
     --snapshot ~/.openface/cache/catalog-snapshot.jsonl \
     --web-dir ./web \
     --out ./static-site
   ```
3. Re-import verified manifests into a fresh `openface-api` master and resume indexing with your Ed25519 witness key.

---

## 4. Generating & Updating DNSSEC `_openface` Bootstrap TXT Records

Whenever mirror domains rotate, regenerate the `<= 255`-byte TXT records and publish them under `_openface.<domain>` on all active domains (with DNSSEC + CAA enabled):

```bash
openface syndicate dns-txt --api https://openface.co --domain openface.co
```

Clients automatically query `_openface.<domain>` (including DoH fallback) if primary HTTPS endpoints fail.

---

## 5. Offline Key Backup Hygiene

Maintain offline encrypted copies (password manager + air-gapped USB) of:
1. `release-signing.key` — signs `SHA256SUMS.txt.sig` for every binary release (`73f6fd27...`).
2. `worker-witness.key` — signs canonical manifests and BEP-44 `openface:catalog:latest` DHT records (`1040fc46...` / `61c4c7ba...`).
3. `helsinki-backup.key` — AES-256-CBC PBKDF2 key decrypting hourly off-provider `/data` backups.
4. Optional Nostr signing key (`OPENFACE_NOSTR_SIGN_KEY`) and Radicle key.
