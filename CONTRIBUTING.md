# Contributing to OpenFace

Thank you for helping preserve open-source AI weights and datasets! OpenFace is 100% MIT-licensed and welcomes contributions across Go, Python, Web UI, translations, NAS/homelab templates, and documentation.

## Development Prerequisites

- **Go:** `1.24+` (CGO disabled for release binaries; `-race` requires a C compiler on Linux/macOS)
- **Python:** `3.10+` (for `python/openface_ai` hook/wheel tests and `spec/verify_packing.py`)
- **Node.js:** `20+` (zero-dependency runtime for `scripts/check-i18n.js`)

## Running the Full Test Suite

Run these locally before opening a PR:

```bash
# 1. Go static analysis + race-checked unit tests across all packages
go vet ./...
go test -race -count=1 ./...

# 2. Canonical packing spec test vector verifier
python3 spec/verify_packing.py

# 3. Python package & huggingface_hub import hook tests
python3 -m unittest discover -s python/tests -v

# 4. Web UI & Guides i18n parity check (keys, placeholders, technical tokens, RTL)
node scripts/check-i18n.js
```

## Adding or Updating a Language

OpenFace ships a zero-dependency, CSP-safe i18n engine covering the full Web UI and all Visual Guides (`web/i18n/`), plus multilingual READMEs:

1. Copy [`web/i18n/en.json`](web/i18n/en.json) to `web/i18n/<code>.json` and translate every value.
   - Keep all `{placeholder}` names identical to `en.json`.
   - Preserve technical tokens verbatim (`BEP-*`, `Ed25519`, `SHA-256`, CLI flags like `--p2p`, env vars like `HF_ENDPOINT`, `BitTorrent`, `WebSeed`, `MIT`, and backticked code spans).
   - For RTL scripts (such as Arabic `ar` or Persian `fa`), isolate leading-punctuation LTR tokens (`--flags`, `~/.paths`, `.torrent`) with Unicode LRI/PDI (`\u2066...\u2069`) and set `dir: "rtl"` in `web/i18n.js`.
2. Register the locale in [`web/i18n.js`](web/i18n.js) (`locales` array) and bump `I18N_VERSION` + the `?v=` query parameter in [`web/index.html`](web/index.html).
3. Add a matching `docs/i18n/README.<code>.md` and update the language switcher bar at the top of `README.md` and all `docs/i18n/README.*.md` files.
4. Run `node scripts/check-i18n.js` — CI requires 100% key, placeholder, technical token, and relative documentation link parity across every locale.

## Packing Spec & Compatibility Rules

- Never break deterministic Hybrid BEP-52 v1+v2 infohash generation documented in [`spec/CANONICAL_PACKING.md`](spec/CANONICAL_PACKING.md).
- Any change to `pkg/torrentpack`, `pkg/bencode`, or `pkg/manifest` must include regression tests and pass `python3 spec/verify_packing.py`.
- Keep all security boundaries fail-closed by default (witness verification, loopback binding in `localui`, SSRF/DNS-rebinding guards in `fastfetch`/`p2p`, and `O_NOFOLLOW`/TOCTOU checks in `dedupe`).

## Pull Request Checklist

- [ ] Focused, atomic commits with clear descriptions
- [ ] All Go, Python, spec, and i18n checks pass locally
- [ ] New CLI flags or features documented in `README.md` and `docs/`
- [ ] No private keys, tokens, or personal credentials committed

For security issues, please use private reporting as described in [`SECURITY.md`](SECURITY.md).
