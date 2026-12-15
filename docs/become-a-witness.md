# Become an OpenFace Witness

OpenFace relies on **multi-witness cryptographic consensus** rather than trusting a single organization or web gateway. Independent AI research labs, universities, archives, and homelab operators can verify archived Hugging Face commits from scratch and attach their own **Ed25519 v2 co-signatures** to the public catalog.

When multiple independent witnesses co-sign the exact same commit (`InfoHashV2`, file SHA-256s, and BEP-52 Merkle roots), no single compromised server or operator can silently swap model weights.

---

## What a Witness Does (and Does Not Need)

- **Zero model storage required:** `openface co-sign --from-hf` streams every file directly from Hugging Face at the exact pinned Git commit SHA, computes BitTorrent v1/v2 infohashes and SHA-256 digests in bounded RAM (<= 32 MiB/worker even at 256 MiB piece lengths), and automatically matches each manifest's `packing_version` (supporting both legacy OpenFace v1.0 and Packing Standard v1.1 archives) before signing.
- **Or verify local disks:** If you already host verified weights on a lab cluster or NAS, run `openface co-sign --dir <path>` to co-sign directly from local storage without re-downloading.
- **Strictly append-only:** Co-signing (`POST /api/v1/witnesses/cosign`) **only** appends your domain-separated Ed25519 v2 attestation (`openface-witness-v2\n<witness_id>\n<signed_at>\n<canonical_digest>`). It can never alter files, summaries, tiers, or other witnesses' signatures.
- **No private keys on public servers:** Your witness private key stays offline or on a locked-down verification workstation (`0600` permissions).

---

## Step 1: Generate an Ed25519 Witness Keypair

Install `openface` from a tagged signed release (or build from source — see [`docs/node-setup.md`](node-setup.md)) and generate a dedicated witness keypair:

```bash
mkdir -p ~/.openface
openface keygen --out ~/.openface/witness.key
chmod 600 ~/.openface/witness.key
```

Output:
```text
Private key saved to /home/you/.openface/witness.key (keep secret!)
Public witness key : <64-char-lowercase-hex-ed25519-pubkey>
```

> **Key Hygiene:** Back up `~/.openface/witness.key` to an encrypted offline backup (e.g. hardware security module or offline password manager). Never commit it to Git, embed it in Docker images, or place it on a public web server.

---

## Step 2: Register Your Public Witness Key

To prevent Sybil flooding, OpenFace gateways only accept co-signatures from allowlisted canonical Ed25519 public keys (`--cosign-witnesses` / `OPENFACE_COSIGN_WITNESSES`).

1. Choose a stable, human-readable `--witness-id` identifying your organization (for example `stanford-crfm-witness`, `eleuther-archive`, or `homelab-eu-01`). In v2 attestations, `witness_id` and `signed_at` are cryptographically bound inside the Ed25519 signature so they cannot be spoofed.
2. Publish your **64-character hex public key** (never the private key!) on a verifiable channel owned by your organization (e.g. your GitHub org, lab website, or DNS TXT record) and open an onboarding issue/PR on `github.com/openface-ai/openface` with:
   - Your `--witness-id`
   - Your 64-char hex Ed25519 public key
   - A verifiable link proving organizational control of the key
3. Once added to the gateway's co-sign allowlist, your co-signatures immediately appear in `/api/v1/witnesses` and increment `verified_witnesses` across every catalog entry you verify. Established multi-month witnesses can subsequently be proposed for inclusion in clients' pinned `DefaultTrustedWitnessKeys`.

---

## Step 3: Stream-Verify & Co-Sign Archives (`openface co-sign`)

### Option A: Zero-Disk Streaming Verification from Hugging Face

Re-hashes every file at the archived commit SHA in memory and submits your v2 Ed25519 co-signature only if every file size, SHA-256, BEP-52 Merkle root, and infohash matches 100%:

```bash
openface co-sign Qwen/Qwen3-0.6B-FP8 \
  --from-hf \
  --sign-key ~/.openface/witness.key \
  --witness-id my-lab-witness
```

### Option B: Verify Against a Local Directory on Disk

```bash
openface co-sign Qwen/Qwen3-0.6B-FP8 \
  --dir ./Qwen--Qwen3-0.6B-FP8 \
  --sign-key ~/.openface/witness.key \
  --witness-id my-lab-witness
```

### Datasets, Subsets & Dry-Run Inspection

```bash
# Inspect the signed payload without submitting (--dry-run)
openface co-sign HuggingFaceFW/fineweb-2 \
  --type dataset \
  --subset eng_Latn \
  --from-hf \
  --sign-key ~/.openface/witness.key \
  --witness-id my-lab-witness \
  --dry-run
```

If **any** byte, file length, SHA-256, or BEP-52 pieces root disagrees with the catalog manifest, `openface co-sign` aborts immediately and refuses to sign.

---

## Step 4: Verify Your Attestations & Automate Co-Signing

Check your witness status and co-signed archive count on the live gateway:

```bash
curl -fsSL https://openface.co/api/v1/witnesses
curl -fsSL https://openface.co/api/v1/repos/model/Qwen/Qwen3-0.6B-FP8 | jq '.verified_witnesses, .manifest.attestations'
```

### Recommended Ongoing Cadence

- Prioritize **Tier-0 Noah's Ark** models (`GET /api/v1/repos?tier=0&status=verified`) and newly indexed official releases.
- Run a periodic scheduled job (e.g. daily systemd timer or cron) on an internal verification runner with `OPENFACE_SIGN_KEY` and `OPENFACE_WITNESS_ID` set via restricted environment files.
- Submitting a co-signature for an archive you already signed is safely idempotent (`already_signed: true`).
- If a private key is ever suspected compromised, notify OpenFace maintainers immediately so the public key can be removed from `--cosign-witnesses` and rotated cleanly.
