# Security Policy

OpenFace is built as a zero-trust, censorship-resistant distribution layer for open-source AI weights and datasets. Security bugs, cryptographic weaknesses, and supply-chain bypasses are treated as top priority.

## Supported Versions

| Version | Supported | Notes |
| :--- | :--- | :--- |
| **`0.4.1`+** | ✅ Yes | Ed25519-signed releases, fail-closed witness pinning, DNS-rebinding/SSRF transport hardening, `localui` CSRF isolation, hardened `dedupe` |
| `<= 0.4.0` | ❌ No | Please upgrade immediately via `openface update` or [GitHub Releases](https://github.com/openface-ai/openface/releases/latest) |

## Reporting a Vulnerability

**Please do not open public GitHub issues for undisclosed security vulnerabilities.**

Report vulnerabilities privately through GitHub's encrypted Private Vulnerability Reporting workflow:

- **Preferred:** https://github.com/openface-ai/openface/security/advisories/new
- **Email fallback:** `maintainers@openface.co`

When reporting, please include:
- Affected component(s) and version / commit SHA
- Minimal reproduction steps or proof-of-concept
- Expected vs. actual security boundary impact

**Response & Disclosure Process:**
- We aim to acknowledge private reports within **48 hours** and coordinate remediation before public disclosure.
- We credit reporters (and request a GitHub CVE where appropriate) once the patched release is published and deployed.

---

## Verifying Official Releases

Starting in **v0.4.1**, every GitHub Release includes:
1. **`SHA256SUMS.txt`** — SHA-256 checksums of all 18 static binaries and 8 Python wheels
2. **`SHA256SUMS.txt.sig`** — Tag-bound Ed25519 signature (`openface-release-sums-v1`) over `SHA256SUMS.txt`
3. **SLSA Build Provenance Attestation** — Cryptographic GitHub Actions build attestation

### Pinned Release Signing Public Key (Ed25519)

```text
73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a
```

This key is pinned directly inside [`pkg/updater/updater.go`](pkg/updater/updater.go) (`DefaultReleaseSigningKeys`). Running `openface update` (also aliased as `openface upgrade` starting in `v0.4.2`) automatically verifies `SHA256SUMS.txt.sig` against the pinned key and target tag **and** verifies the downloaded binary's SHA-256 before replacing any file on disk.

### Verify SLSA Build Provenance (GitHub CLI)

```bash
gh attestation verify openface-linux-amd64 --repo openface-ai/openface
```

### Verify an Archive Offline

```bash
openface verify --manifest ./openface.manifest.v1.json --dir ./Qwen--Qwen3-0.6B-FP8
```

---

## Threat Model & Security Architecture

OpenFace is designed so that **no single gateway, mirror, tracker, or peer needs to be trusted with file integrity**:

- **Fail-Closed Ed25519 Witness Pinning:** All official catalog clients (`openface pull`, `serve`, `resolve`, `cross-seed`, `openface-seeder`, `snapshotcache`, and `--upstream-mirror`) verify domain-separated Ed25519 v2 witness attestations against pinned public keys and reject canonical/small-order keys or malformed attestations by default. Multi-witness co-signing (`openface co-sign`) lets independent organizations verify and append attestations to the same commit.
- **Per-File SHA-256 & BEP-52 Merkle Roots:** Every downloaded byte is verified against both the signed manifest's per-file SHA-256 and BEP-52 16 KiB Merkle block roots. `openface serve` (`HF_ENDPOINT` proxy) verifies streamed bytes before serving and refuses unverified/hash-less cached blobs.
- **Anti-SSRF & DNS-Rebinding Protections:** Outbound HTTP and BitTorrent WebSeed transports (`pkg/fastfetch` `SafeDialContext`, `pkg/p2p` `tc.WebTransport`) enforce HTTPS and validate resolved destination IPs post-DNS against private, loopback, link-local, and metadata CIDRs. Untrusted `.torrent` files and `magnet:` links have external `url-list`/`announce`/`ws=`/`as=`/`tr=` endpoints sanitized before use or export.
- **Local UI & Filesystem Hardening:**
  - `openface ui` binds strictly to loopback (`127.0.0.1` / `[::1]` / `localhost`), enforces per-session CSRF tokens, `Origin`/`Sec-Fetch-Site` checks, and `Cross-Origin-Resource-Policy: same-origin`, and strips sensitive BT RPC env vars from child processes.
  - `openface dedupe` uses `O_NOFOLLOW`, same-filesystem and permission/ownership boundary partitioning, and post-hash TOCTOU checks before atomic hardlink replacement.
- **Model Safety Auditing:** Every manifest is audited for custom Python code (`trust_remote_code`) and legacy executable Pickle weight formats (`.bin`, `.pkl`, `.pt`, `.pth`, `.ckpt`), with official publisher allowlists and typosquatting guards surfaced in search and CLI output.
- **Operator Controls (`openface-api`):**
  - Admin moderation endpoints (`PATCH` / `DELETE`) require a distinct `OPENFACE_ADMIN_TOKEN` separate from `OPENFACE_PUBLISH_TOKEN` (fail-closed when unset).
  - Reverse-proxy IP extraction restricts trusted proxies via `--trusted-proxy-cidrs` / `OPENFACE_TRUSTED_PROXY_CIDRS` (defaulting to loopback-only `127.0.0.0/8,::1/128`; empty list fails closed).
  - Cross-site `POST` requests to API endpoints are blocked via read-only CORS + `Origin`/`Sec-Fetch-Site` enforcement.
