# Track F: Ecosystem Activation Playbook (`v0.5.0`)

This operator runbook tracks OpenFace `v0.5.0` ecosystem, distribution, and protocol-agnostic syndication channels in production — with **zero private signing keys on public web gateways** and strict least-privilege credentials.

### Live `v0.5.0` Production Footprint
- **Primary & Independent Fallback Domains (Njalla + deSEC DNSSEC `AD=true`):** `https://openface.co` (Helsinki, FI), `https://openface.fi` (Stockholm, SE), `https://openface.cx` (Chicago, US), regional mirrors `us`/`nl`/`se.mirror.openface.{co,fi,cx}`, and Tor v3 `.onion` (`http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`)
- **Live Multi-TLD DNSSEC Bootstrap (`AD=true`):** `_openface.openface.co`, `_openface.openface.fi`, `_openface.openface.cx`
- **Live Signed Mainline DHT Catalog Pointer (`openface:catalog:latest`):** `GET /api/v1/dht/catalog` + `GET /api/v1/snapshot/catalog.torrent` (auto-seeded by `openface-seeder` with `SEED_CATALOG=true`)
- **Live Codeberg Mirrors:** Source & 35 signed `v0.5.0` release assets at `https://codeberg.org/openface-ai/openface` ([`v0.5.0`](https://codeberg.org/openface-ai/openface/releases/tag/v0.5.0)) · Static Catalog Mirror (`catalog.jsonl.gz`) at `https://codeberg.org/openface-ai/openface-catalog-mirror`
- **Live Radicle P2P Seed Node:** RID `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n` @ `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776` (`rad clone rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n --seed z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`)

---

## 1. Enable Live Nostr NIP-35 (`kind:2003`) on `openface.co` & Keyless Mirrors

OpenFace separates Nostr signing (offline / dedicated witness workstation) from public relay rebroadcasting (keyless API gateways and mirrors).

### 1.1 Generate a Dedicated Nostr Keypair Offline

Generate a secp256k1 Nostr keypair on a locked-down signing machine (never on a public VPS):

```bash
mkdir -p ~/.openface && chmod 700 ~/.openface
# Generate 32-byte hex private key (or use nak / nostr-tool to export hex/nsec1)
openssl rand -hex 32 > ~/.openface/nostr.key
chmod 600 ~/.openface/nostr.key
```

Dry-run `openface syndicate nostr` locally to derive and verify your 64-char hex x-only public key and `npub1...`:

```bash
openface syndicate nostr \
  --api https://openface.co \
  --sign-key ~/.openface/nostr.key \
  --tier 0 --official --dry-run
```

> **Key Hygiene:** Back up `~/.openface/nostr.key` offline. Only the **public key** (`OPENFACE_NOSTR_PUBKEY`) is ever placed on `openface.co` or mirror servers.

### 1.2 Configure Primary (`openface.co`) and Clearnet Mirrors

Add these environment variables to `openface-api` on `openface.co`, `us`, `nl`, and `se` clearnet mirrors:

```bash
OPENFACE_NOSTR_PUBKEY=<64-char-hex-x-only-pubkey>
OPENFACE_NOSTR_RELAYS=wss://relay.damus.io,wss://nos.lol,wss://relay.nostr.band
OPENFACE_NOSTR_REPUBLISH=true
```

> **Tor `.onion` Privacy Rule:** Leave `OPENFACE_NOSTR_REPUBLISH=false` (the default) on the Tor `.onion` hidden service so it **never** initiates clearnet WebSocket connections.

### 1.3 Sign & Push Pre-Signed Events from the Witness Workstation

Run from the signing host (or a locked-down cron/systemd timer):

```bash
OPENFACE_PUBLISH_TOKEN="<publish-token>" \
openface syndicate nostr \
  --api https://openface.co \
  --sign-key ~/.openface/nostr.key \
  --publish-api https://openface.co \
  --relays wss://relay.damus.io,wss://nos.lol,wss://relay.nostr.band
```

### 1.4 Verify Live Endpoints

```bash
curl -fsSL https://openface.co/.well-known/nostr.json | jq .
curl -fsSL --compressed https://openface.co/api/v1/nostr/events | jq 'length'
openface resolve Qwen/Qwen3-0.6B-FP8 --nostr \
  --nostr-pubkey <64-char-hex-pubkey> \
  --nostr-relays wss://relay.damus.io,wss://nos.lol
```

---

## 2. Package Managers: Homebrew Tap, Scoop Bucket & WinGet PR

Every tagged release in [`.github/workflows/release.yml`](../.github/workflows/release.yml) already builds and signs `openface.rb`, `openface.json`, and the WinGet 1.6.0 triplet (`OpenFace.OpenFace*.yaml`), and automatically pushes formula/manifest updates whenever the repository secrets are present.

### 2.1 Create `openface-ai/homebrew-tap` & `openface-ai/scoop-bucket`

1. Create two public repositories under the `openface-ai` GitHub organization (initialized with a `main` branch and `README.md`):
   - `https://github.com/openface-ai/homebrew-tap` (stores `Formula/openface.rb`)
   - `https://github.com/openface-ai/scoop-bucket` (stores `bucket/openface.json`)
2. Create **two separate fine-grained Personal Access Tokens** (under a dedicated `openface-ops` automation account):
   - **`HOMEBREW_TAP_TOKEN`**: Repository access restricted **only** to `openface-ai/homebrew-tap`; Permissions: `Contents: Read and write` (no other scopes).
   - **`SCOOP_BUCKET_TOKEN`**: Repository access restricted **only** to `openface-ai/scoop-bucket`; Permissions: `Contents: Read and write` (no other scopes).
3. Add both secrets under `openface-ai/openface` -> **Settings -> Secrets and variables -> Actions -> Repository secrets**.
4. Verify end-to-end after tagging a release:
   ```bash
   # macOS / Linux
   brew tap openface-ai/tap
   brew install openface-ai/tap/openface
   openface version

   # Windows (PowerShell)
   scoop bucket add openface https://github.com/openface-ai/scoop-bucket
   scoop install openface
   openface.exe version
   ```

### 2.2 Submit the Initial `microsoft/winget-pkgs` PR

1. Download the signed release manifests from the latest GitHub Release (`v0.5.0`):
   - `OpenFace.OpenFace.yaml`
   - `OpenFace.OpenFace.installer.yaml`
   - `OpenFace.OpenFace.locale.en-US.yaml`
   - `SHA256SUMS.txt` + `SHA256SUMS.txt.sig`
2. Verify manifest checksums against `SHA256SUMS.txt`, then validate locally on Windows:
   ```powershell
   winget validate --manifest .\OpenFace.OpenFace.yaml
   ```
3. Fork `https://github.com/microsoft/winget-pkgs`, place the three files under:
   ```text
   manifests/o/OpenFace/OpenFace/0.5.0/
     ├── OpenFace.OpenFace.yaml
     ├── OpenFace.OpenFace.installer.yaml
     └── OpenFace.OpenFace.locale.en-US.yaml
   ```
4. Open the initial PR to `microsoft/winget-pkgs` (or automate subsequent releases via `wingetcreate update OpenFace.OpenFace --version 0.5.0 --urls ... --submit`).

---

## 3. Live Multi-TLD DNSSEC `TXT` Bootstrap (`_openface.openface.{co,fi,cx}`)

### 3.1 Verify Live DNSSEC Across All Three Independent TLDs (`AD=true`)

DNSSEC is **live** (`AD=true`) across `openface.co` and the two independent fallback domains `openface.fi` (Stockholm, SE) and `openface.cx` (Chicago, US) hosted on Njalla + deSEC:

```bash
dig +dnssec SOA openface.co openface.fi openface.cx | grep flags
```

### 3.2 Format & Rotate `_openface.<domain>` `TXT` Record(s)

Whenever mirror hosts or catalog roots rotate, regenerate deterministic `<= 255`-byte chunks directly from the live catalog using `openface syndicate dns-txt` and publish across `_openface.openface.co`, `_openface.openface.fi`, and `_openface.openface.cx`:

```bash
openface syndicate dns-txt --api https://openface.co --domain openface.co
openface syndicate dns-txt --api https://openface.fi --domain openface.fi
openface syndicate dns-txt --api https://openface.cx --domain openface.cx
```

Example output (formatted per [`pkg/syndicate/dnsbootstrap.go`](../pkg/syndicate/dnsbootstrap.go)):

```text
Name:  _openface.openface.co   (and _openface.openface.fi, _openface.openface.cx)
Type:  TXT
TTL:   300
Value: v=of1;k=<primary-ed25519-witness-hex>;m=https://openface.co,https://openface.fi,https://openface.cx,...;cat=<catalog-infohash-v2>;dht=<catalog-dht-pubkey-hex>
```

*(If multiple witness keys or mirrors exceed 255 bytes, split into multiple `TXT` records at `_openface.<domain>` — each prefixed with `v=of1;`; OpenFace reassembles chunks in any DNS RRset order.)*

### 3.3 Verify DNSSEC & DoH Resolution

```bash
dig +dnssec TXT _openface.openface.co _openface.openface.fi _openface.openface.cx
openface resolve --dns openface.fi --doh https://cloudflare-dns.com/dns-query --require-dnssec
curl -fsSL -H 'accept: application/dns-json' \
  'https://cloudflare-dns.com/dns-query?name=_openface.openface.cx&type=TXT&do=1' | jq '{AD, Answer}'
```

Confirm `"AD": true` across all three TLDs and verify every witness key matches `GET https://openface.co/api/v1/witnesses`.

---

## 4. Enable Auto-Refresh Drift, ActivityPub, ATProto, Git Mirror, IPNS & Webhooks

### 4.1 Upstream Drift Auto-Refresh (Primary Gateway Only)

Enable bounded automatic re-indexing when Tier-0 or Official Org repositories advance upstream (strictly rate-limited to max 1 refresh job per repo per 24h; never alters existing pinned commits):

```bash
OPENFACE_UPSTREAM_CANARY=true
OPENFACE_UPSTREAM_CANARY_INTERVAL=25s
OPENFACE_AUTO_REFRESH_DRIFT=true
```

> Keep `OPENFACE_AUTO_REFRESH_DRIFT=false` on read-only mirrors (enforced in code as well).

### 4.2 ActivityPub (`@archive@openface.co`) & ATProto (`did:web`)

Configure clearnet gateway identity environment variables on `openface-api`:

```bash
# Canonical public URL (powers ActivityPub, DID, snapshot torrent WebSeed & webhooks)
OPENFACE_PUBLIC_URL=https://openface.co

# ActivityPub / Fediverse read-only actor (defaults to --public-url host)
OPENFACE_AP_DOMAIN=openface.co
# OPENFACE_AP_PUBLIC_KEY_FILE=/etc/openface/ap-public.pem   # PUBLIC KEY PEM only; private keys rejected

# ATProto / Bluesky did:web identity (/.well-known/did.json)
OPENFACE_ATPROTO_HANDLE=openface.co
OPENFACE_ATPROTO_PDS=https://bsky.social
# OPENFACE_ATPROTO_KEY=z...   # optional base58btc Multikey verification method

# Tor .onion mirrors MUST set:
# OPENFACE_ONION_MODE=true
```

Publish opt-in Bluesky announcements from your clearnet syndication host:

```bash
OPENFACE_BLUESKY_APP_PASSWORD="<app-password>" \
openface syndicate bluesky \
  --api https://openface.co \
  --handle openface.co \
  --app-password-env OPENFACE_BLUESKY_APP_PASSWORD
```

Verify live federation & signed Mainline DHT `openface:catalog:latest` endpoints:

```bash
curl -fsSL "https://openface.co/.well-known/webfinger?resource=acct:archive@openface.co" | jq .
curl -fsSL -H "Accept: application/activity+json" https://openface.co/ap/actor | jq '{id, type, preferredUsername, outbox}'
curl -fsSL -H "Accept: application/activity+json" "https://openface.co/ap/outbox?page=1" | jq '.orderedItems | length'
curl -fsSL https://openface.co/.well-known/did.json | jq .
curl -fsSL https://openface.co/api/v1/dht/catalog | jq '{salt, infohash_v2, entry_count, signed}'
curl -fsSI https://openface.co/api/v1/snapshot/catalog.torrent
```

### 4.3 Live Codeberg Source/Catalog Mirrors & Radicle P2P Seed

All three independent forge/P2P layers are **live** in `v0.5.0`:

- **Codeberg Source & Signed Releases (35 signed assets):** `https://codeberg.org/openface-ai/openface` ([`v0.5.0`](https://codeberg.org/openface-ai/openface/releases/tag/v0.5.0))
- **Codeberg Static Catalog Mirror (`catalog.jsonl.gz`):** `https://codeberg.org/openface-ai/openface-catalog-mirror` (`https://codeberg.org/openface-ai/openface-catalog-mirror/raw/branch/main/catalog.jsonl.gz`)
- **Radicle P2P Source Seed:** RID `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n` served by `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`:
  ```bash
  rad clone rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n --seed z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776
  ```

Automation & maintenance:
1. Automated daily catalog mirroring to both GitHub (`openface-ai/openface-catalog-mirror`) and Codeberg (`https://codeberg.org/openface-ai/openface-catalog-mirror`) runs via [`.github/workflows/catalog-mirror.yml`](../.github/workflows/catalog-mirror.yml) using least-privilege `CATALOG_MIRROR_TOKEN` and `CODEBERG_MIRROR_TOKEN` secrets (`CODEBERG_MIRROR_REPO` variable).
2. Trigger manually anytime via **Actions -> Sync OpenFace Git Catalog Mirror -> Run workflow** (with optional `dry_run: true` to verify offline `SHA256SUMS.txt` validation).

### 4.4 IPFS / IPNS Snapshot Pinning

On a clearnet pinning box running Kubo (`ipfs`):

```bash
# Export verified snapshot bundle (catalog.jsonl.gz, catalog.torrent, catalog.dht.json, SHA256SUMS.txt)
openface syndicate ipns-bundle --api https://openface.co --out ./ipns-bundle
CID="$(ipfs add -Qr ./ipns-bundle)"
ipfs name publish --key=openface-catalog "/ipfs/${CID}"
```

Optionally point DNSLink `_dnslink.openface.co` `TXT` to `dnslink=/ipns/<k51-peer-id>` so users can run `openface resolve --ipns openface.co`.

### 4.5 Signed HMAC-SHA256 Webhooks

Generate a 32-byte random secret (`openssl rand -hex 32`) and configure outbound webhooks on the primary clearnet `openface-api`:

```bash
OPENFACE_WEBHOOK_URLS=https://your-hook.example/openface
OPENFACE_WEBHOOK_SECRET=<64-char-hex-secret>
OPENFACE_WEBHOOK_DEDUP_FILE=/data/webhook_dedup.json
```

Verify every incoming delivery using constant-time HMAC-SHA256 against the `X-OpenFace-Signature-256` (`sha256=<hex>`) header. Keep `OPENFACE_ONION_MODE=true` (and omit `OPENFACE_WEBHOOK_URLS`) on Tor `.onion` mirrors.

---

## 5. Onboard External Independent Witness Co-Signers

Full witness instructions live in [`docs/become-a-witness.md`](become-a-witness.md). Operator onboarding checklist:

1. **Identity & Key Verification:** Require the partner lab, university, or archive to publish their 64-char hex Ed25519 public key (never private key) on an organization-owned domain, GitHub org, or DNS `TXT` record.
2. **Validate Key Hygiene:** Confirm the public key is canonical, non-small-order 64-char lowercase hex (automatically enforced by `manifest.ParseTrustedWitnessKeysStrict`).
3. **Allowlist for Co-Signing:** Append the partner's hex pubkey to `OPENFACE_COSIGN_WITNESSES` on `openface.co` (comma-separated, keeping existing witnesses intact) and reload `openface-api`.
4. **Test First Co-Sign:** Have the partner run:
   ```bash
   openface co-sign Qwen/Qwen3-0.6B-FP8 \
     --from-hf \
     --sign-key ~/.openface/witness.key \
     --witness-id <partner-org-id>
   ```
   Verify via `curl -fsSL https://openface.co/api/v1/witnesses` and check `verified_witnesses >= 2` on `GET /api/v1/repos/model/Qwen/Qwen3-0.6B-FP8`.
5. **Immediate User Trust & Graduation to Client Pins:** Users can trust the partner's key immediately with `openface trust add <pubkey_hex> --label <partner-org-id>` (`0600` `~/.openface/witnesses.json`) without waiting for a binary release. After 30+ days of consistent, clean zero-disk co-signing and verified key-backup procedures, open a PR proposing inclusion of the partner's public key in client `DefaultTrustedWitnessKeys` and `_openface.openface.{co,fi,cx}` DNSSEC `TXT`.
