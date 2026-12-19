# Running an Independent Community OpenFace Mirror (HTTPS + Tor `.onion`)

Anyone can host a read-only OpenFace catalog mirror on their own domain, VPS, or Tor v3 `.onion` hidden service with **zero private keys** on the server.

## Security Guarantees
- **Keyless & Read-Only:** `OPENFACE_READ_ONLY=true` (and `OPENFACE_UPSTREAM_MIRROR`) disables all write endpoints and holds zero Ed25519 signing keys.
- **Cryptographic Verification on Sync:** Every synced manifest from upstream is verified against OpenFace's pinned Ed25519 witness keys before entering your mirror's local store.
- **Pinned Proxy Trust Boundary:** Caddy is assigned static IP `172.30.251.2` on `mirror_net` and `OPENFACE_TRUSTED_PROXY_CIDRS=127.0.0.1/32,::1/128,172.30.251.2/32`, ensuring traffic forwarded by the optional Tor container cannot spoof `X-Real-IP`.
- **Strict Tor Isolation:** When running a Tor-only `.onion` mirror, set `OPENFACE_ONION_MODE=true`, `ALL_PROXY=socks5h://tor:9050`, `OPENFACE_DHT_REPUBLISH=false`, and `OPENFACE_NOSTR_REPUBLISH=false` so zero direct clearnet outbound traffic leaves the container; the Tor container runs unprivileged as user `tor` with `no-new-privileges:true` and exposes internal `SocksPort 9050` only on `mirror_net`.

## 1-Command Setup (HTTPS)

```bash
cd deploy/community-mirror
cp .env.example .env
# Edit .env to set MIRROR_DOMAIN=mirror.yourdomain.org and OPENFACE_PUBLIC_URL=https://mirror.yourdomain.org
docker compose up -d
```

Caddy automatically provisions TLS via Let's Encrypt, applies hardened security headers (`Strict-Transport-Security`, `X-Content-Type-Options`, `X-Frame-Options`, `Referrer-Policy`, `Permissions-Policy`, `-Server`), and proxies to `openface-mirror:8080`.

## Add a Tor v3 `.onion` Hidden Service

```bash
docker compose --profile tor up -d
docker compose exec tor cat /var/lib/tor/openface/hostname
```

To run in strict Tor-only mode (all upstream sync routed via `socks5h://tor:9050` with zero clearnet egress), set in `.env`:

```bash
OPENFACE_ONION_MODE=true
ALL_PROXY=socks5h://tor:9050
OPENFACE_DHT_REPUBLISH=false
OPENFACE_NOSTR_REPUBLISH=false
```

## Verify Your Mirror

```bash
curl -fsS https://mirror.yourdomain.org/healthz
curl -fsS https://mirror.yourdomain.org/api/v1/stats
```

Users can immediately use your mirror with:

```bash
openface pull Qwen/Qwen3-0.6B-FP8 --api https://mirror.yourdomain.org
# or add it to automatic failover:
export OPENFACE_MIRRORS="https://mirror.yourdomain.org"
```
