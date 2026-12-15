#!/usr/bin/env sh
# OpenFace one-line CLI installer (Ed25519 + SHA-256 verified):
#   curl -fsSL https://openface.co/install.sh | sh
# Optional env vars:
#   OPENFACE_INSTALL_ALL=1          Install openface, openface-seeder, and openface-api
#   OPENFACE_BINS="openface ..."    Explicit space-separated binary list to install
#   OPENFACE_VERSION=v0.4.4         Pin a specific release tag (default: latest)
#   OPENFACE_INSTALL_DIR=~/.local/bin
set -eu

REPO="${OPENFACE_GITHUB_REPO:-openface-ai/openface}"
VERSION="${OPENFACE_VERSION:-}"
USER_INSTALL_DIR="${OPENFACE_INSTALL_DIR:-}"
INSTALL_DIR="${USER_INSTALL_DIR:-/usr/local/bin}"
# Pinned official OpenFace Ed25519 release signing public key (matches pkg/updater/updater.go).
PINNED_PUBKEY="${OPENFACE_RELEASE_SIGNING_KEY:-73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a}"

case "$REPO" in
  */*) ;;
  *)
    echo "error: invalid OPENFACE_GITHUB_REPO: $REPO" >&2
    exit 1
    ;;
esac

if ! command -v curl >/dev/null 2>&1; then
  echo "error: curl is required to install OpenFace" >&2
  exit 1
fi

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"

case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *)
    echo "error: unsupported architecture: $ARCH" >&2
    exit 1
    ;;
esac

case "$OS" in
  linux|darwin) ;;
  *)
    echo "error: unsupported OS: $OS (download Windows binaries from https://github.com/${REPO}/releases)" >&2
    exit 1
    ;;
esac

if [ -n "${OPENFACE_BINS:-}" ]; then
  BINS="$OPENFACE_BINS"
elif [ "${OPENFACE_INSTALL_ALL:-0}" = "1" ] || [ "${OPENFACE_INSTALL_ALL:-false}" = "true" ]; then
  BINS="openface openface-seeder openface-api"
else
  BINS="openface"
fi

if command -v sha256sum >/dev/null 2>&1; then
  HASH_TOOL="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
  HASH_TOOL="shasum"
else
  echo "error: neither sha256sum nor shasum found; refusing to install unverified binary" >&2
  exit 1
fi

# Resolve exact release tag up front so SHA256SUMS.txt, SHA256SUMS.txt.sig, and binaries
# all come from one immutable tag and tag-bound Ed25519 verification can bind the version.
if [ -z "$VERSION" ]; then
  LATEST_URL="$(curl -fsSLI --proto '=https' --tlsv1.2 -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest" 2>/dev/null || true)"
  case "$LATEST_URL" in
    https://github.com/*/releases/tag/*)
      VERSION="${LATEST_URL##*/releases/tag/}"
      VERSION="${VERSION%%\?*}"
      VERSION="${VERSION%%#*}"
      ;;
  esac
fi
if [ -z "$VERSION" ]; then
  VERSION="$(curl -fsSL --proto '=https' --tlsv1.2 "https://api.github.com/repos/${REPO}/releases/latest" 2>/dev/null | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1 || true)"
fi
if [ -z "$VERSION" ]; then
  echo "error: could not resolve latest release tag for ${REPO}; re-run with OPENFACE_VERSION=v0.4.4" >&2
  exit 1
fi

case "$VERSION" in
  v*) ;;
  [0-9]*) VERSION="v${VERSION}" ;;
esac
case "$VERSION" in
  *..*|*/*|*\\*|*" "*)
    echo "error: invalid release version tag: $VERSION" >&2
    exit 1
    ;;
esac

BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
SUMS_URL="${BASE_URL}/SHA256SUMS.txt"
SIG_URL="${BASE_URL}/SHA256SUMS.txt.sig"

WORKDIR="$(mktemp -d)"
cleanup() {
  rm -rf "$WORKDIR"
}
trap cleanup EXIT INT TERM

echo "[openface] downloading SHA-256 manifest from ${SUMS_URL}..."
curl -fsSL --proto '=https' --tlsv1.2 "$SUMS_URL" -o "${WORKDIR}/SHA256SUMS.txt"

echo "[openface] downloading Ed25519 signature from ${SIG_URL}..."
curl -fsSL --proto '=https' --tlsv1.2 "$SIG_URL" -o "${WORKDIR}/SHA256SUMS.txt.sig"

verify_ed25519_python() {
  python3 - "$PINNED_PUBKEY" "$VERSION" "${WORKDIR}/SHA256SUMS.txt" "${WORKDIR}/SHA256SUMS.txt.sig" <<'PYEOF'
import base64, hashlib, sys

pub_hex, raw_tag, sums_path, sig_path = sys.argv[1:5]
norm_tag = raw_tag.strip()
if norm_tag.startswith("v"):
    norm_tag = norm_tag[1:]
if not norm_tag or "." not in norm_tag:
    sys.exit("invalid release tag")

with open(sums_path, "rb") as f:
    sums_bytes = f.read()
with open(sig_path, "r", encoding="utf-8", errors="replace") as f:
    sig_text = f.read()

msg = b"openface-release-sums-v1\n" + norm_tag.encode("utf-8") + b"\n" + sums_bytes
pub = bytes.fromhex(pub_hex.strip())
if len(pub) != 32:
    sys.exit("invalid pinned public key length")

sigs = []
for line in sig_text.splitlines():
    s = line.strip()
    if not s or s.startswith("#"):
        continue
    if ":" in s:
        s = s.rsplit(":", 1)[1].strip()
    if len(s) == 128:
        try:
            raw = bytes.fromhex(s)
            if len(raw) == 64:
                sigs.append(raw)
                continue
        except ValueError:
            pass
    for pad in ("", "=", "=="):
        try:
            raw = base64.b64decode(s + pad, validate=True)
            if len(raw) == 64:
                sigs.append(raw)
                break
        except Exception:
            pass

if not sigs:
    sys.exit("SHA256SUMS.txt.sig contains no valid 64-byte Ed25519 signature")

# Pure-Python RFC 8032 Ed25519 verifier (zero external dependencies)
P = (1 << 255) - 19
L = (1 << 252) + 27742317777372353535851937790883648493
D = (-121665 * pow(121666, P - 2, P)) % P
I = pow(2, (P - 1) // 4, P)
ID = (0, 1, 1, 0)

def pt_add(p1, p2):
    x1, y1, z1, t1 = p1
    x2, y2, z2, t2 = p2
    a = ((y1 - x1) * (y2 - x2)) % P
    b = ((y1 + x1) * (y2 + x2)) % P
    c = (2 * D * t1 * t2) % P
    d = (2 * z1 * z2) % P
    e, f, g, h = (b - a) % P, (d - c) % P, (d + c) % P, (b + a) % P
    return ((e * f) % P, (g * h) % P, (f * g) % P, (e * h) % P)

def pt_mul(pt, e):
    acc = ID
    cur = pt
    while e > 0:
        if e & 1:
            acc = pt_add(acc, cur)
        cur = pt_add(cur, cur)
        e >>= 1
    return acc

def pt_eq(p1, p2):
    return (p1[0] * p2[2] - p2[0] * p1[2]) % P == 0 and (p1[1] * p2[2] - p2[1] * p1[2]) % P == 0

def pt_dec(b):
    if len(b) != 32:
        return None
    y = int.from_bytes(b, "little")
    sign = (y >> 255) & 1
    y &= (1 << 255) - 1
    if y >= P:
        return None
    u = (y * y - 1) % P
    v = (D * y * y + 1) % P
    v3 = pow(v, 3, P)
    v7 = (v3 * v3 % P * v) % P
    x = (u * v3 % P * pow((u * v7) % P, (P - 5) // 8, P)) % P
    vx2 = (v * x * x) % P
    if vx2 == (-u) % P:
        x = (x * I) % P
    elif vx2 != u:
        return None
    if x == 0 and sign == 1:
        return None
    if (x & 1) != sign:
        x = P - x
    return (x, y, 1, (x * y) % P)

by = (4 * pow(5, P - 2, P)) % P
B = pt_dec(by.to_bytes(32, "little"))
A = pt_dec(pub)
if A is None or B is None or pt_eq(pt_mul(A, 8), ID):
    sys.exit("invalid or small-order Ed25519 public key")

for sig in sigs:
    r_bytes, s_bytes = sig[:32], sig[32:]
    R = pt_dec(r_bytes)
    if R is None or pt_eq(pt_mul(R, 8), ID):
        continue
    S = int.from_bytes(s_bytes, "little")
    if S >= L:
        continue
    h = int.from_bytes(hashlib.sha512(r_bytes + pub + msg).digest(), "little") % L
    if pt_eq(pt_mul(B, S), pt_add(R, pt_mul(A, h))):
        sys.exit(0)

sys.exit("SHA256SUMS.txt.sig failed Ed25519 signature verification")
PYEOF
}

verify_ed25519_openssl() {
  # Build ASN.1 DER SubjectPublicKeyInfo for raw 32-byte Ed25519 public key and tag-bound message.
  NORM_TAG="${VERSION#v}"
  printf 'openface-release-sums-v1\n%s\n' "$NORM_TAG" > "${WORKDIR}/sums.msg"
  cat "${WORKDIR}/SHA256SUMS.txt" >> "${WORKDIR}/sums.msg"

  if ! openssl pkeyutl -help 2>&1 | grep -q -- '-rawin'; then
    return 2
  fi
  # Convert hex to raw bytes portably via LC_ALL=C POSIX awk (no GNU strtonum or UTF-8 mangling)
  LC_ALL=C awk -v hex="302a300506032b6570032100${PINNED_PUBKEY}" 'BEGIN {
    h = tolower(hex); digits = "0123456789abcdef";
    for (i = 1; i <= length(h); i += 2) {
      hi = index(digits, substr(h, i, 1)) - 1;
      lo = index(digits, substr(h, i + 1, 1)) - 1;
      if (hi < 0 || lo < 0) exit 1;
      printf "%c", hi * 16 + lo;
    }
  }' > "${WORKDIR}/pub.der" 2>/dev/null || return 2

  if [ "$(wc -c < "${WORKDIR}/pub.der" | tr -d ' ')" != "44" ]; then
    return 2
  fi

  # Extract all candidate signature lines (supporting multi-key rotation, optional key_id: prefix,
  # 128-hex, and base64 with or without '=' padding).
  awk '!/^[[:space:]]*#/ && NF {
    s = $0;
    sub(/\r$/, "", s);
    sub(/^.*:/, "", s);
    gsub(/[[:space:]]/, "", s);
    if (length(s) > 0) print s;
  }' "${WORKDIR}/SHA256SUMS.txt.sig" > "${WORKDIR}/sig.cands"

  while IFS= read -r SIG_CAND || [ -n "$SIG_CAND" ]; do
    [ -n "$SIG_CAND" ] || continue
    rm -f "${WORKDIR}/sig.bin"
    if [ "${#SIG_CAND}" -eq 128 ] && printf '%s\n' "$SIG_CAND" | grep -Eq '^[0-9a-fA-F]{128}$'; then
      LC_ALL=C awk -v hex="$SIG_CAND" 'BEGIN {
        h = tolower(hex); digits = "0123456789abcdef";
        for (i = 1; i <= length(h); i += 2) {
          hi = index(digits, substr(h, i, 1)) - 1;
          lo = index(digits, substr(h, i + 1, 1)) - 1;
          if (hi < 0 || lo < 0) exit 1;
          printf "%c", hi * 16 + lo;
        }
      }' > "${WORKDIR}/sig.bin" 2>/dev/null || continue
    else
      B64_PADDED="$SIG_CAND"
      case $(( ${#B64_PADDED} % 4 )) in
        0) ;;
        2) B64_PADDED="${B64_PADDED}==" ;;
        3) B64_PADDED="${B64_PADDED}=" ;;
        *) continue ;;
      esac
      printf '%s\n' "$B64_PADDED" | grep -Eq '^[A-Za-z0-9+/]+={0,2}$' || continue
      printf '%s' "$B64_PADDED" | openssl base64 -d -A > "${WORKDIR}/sig.bin" 2>/dev/null || continue
    fi
    if [ "$(wc -c < "${WORKDIR}/sig.bin" | tr -d ' ')" != "64" ]; then
      continue
    fi
    if openssl pkeyutl -verify -pubin -inkey "${WORKDIR}/pub.der" -keyform DER -rawin -in "${WORKDIR}/sums.msg" -sigfile "${WORKDIR}/sig.bin" >/dev/null 2>&1; then
      return 0
    fi
  done < "${WORKDIR}/sig.cands"

  return 1
}

if command -v python3 >/dev/null 2>&1; then
  if verify_ed25519_python; then
    echo "[openface] Ed25519 release signature verified for ${VERSION} (SHA256SUMS.txt.sig)"
  else
    echo "error: Ed25519 signature verification FAILED for ${VERSION} SHA256SUMS.txt.sig! Aborting installation." >&2
    exit 1
  fi
elif command -v openssl >/dev/null 2>&1; then
  set +e
  verify_ed25519_openssl
  OSSL_RC=$?
  set -e
  if [ "$OSSL_RC" -eq 0 ]; then
    echo "[openface] Ed25519 release signature verified via openssl for ${VERSION} (SHA256SUMS.txt.sig)"
  elif [ "$OSSL_RC" -eq 2 ]; then
    echo "[openface] warning: python3 not found and local openssl lacks Ed25519/rawin support; skipping signature check (SHA-256 checksums will still be verified)" >&2
  else
    echo "error: Ed25519 signature verification FAILED for ${VERSION} SHA256SUMS.txt.sig! Aborting installation." >&2
    exit 1
  fi
else
  echo "[openface] warning: neither python3 nor openssl found; skipping Ed25519 verification of SHA256SUMS.txt.sig (SHA-256 checksums will still be verified)" >&2
fi

# Choose writable install directory (fall back cleanly to ~/.local/bin if sudo is unavailable)
USE_SUDO=0
if [ -d "$INSTALL_DIR" ] && [ -w "$INSTALL_DIR" ]; then
  USE_SUDO=0
elif [ -z "$USER_INSTALL_DIR" ] && ! command -v sudo >/dev/null 2>&1; then
  INSTALL_DIR="${HOME}/.local/bin"
  mkdir -p "$INSTALL_DIR"
  USE_SUDO=0
elif [ ! -d "$INSTALL_DIR" ] && mkdir -p "$INSTALL_DIR" 2>/dev/null; then
  USE_SUDO=0
else
  if command -v sudo >/dev/null 2>&1; then
    USE_SUDO=1
  else
    echo "error: ${INSTALL_DIR} is not writable and sudo is unavailable; re-run with OPENFACE_INSTALL_DIR=\$HOME/.local/bin" >&2
    exit 1
  fi
fi

for BIN in $BINS; do
  case "$BIN" in
    openface|openface-seeder|openface-api) ;;
    *)
      echo "error: unsupported OpenFace binary name: $BIN" >&2
      exit 1
      ;;
  esac

  ASSET="${BIN}-${OS}-${ARCH}"
  BIN_URL="${BASE_URL}/${ASSET}"

  EXPECTED_SHA="$(awk -v bin="$ASSET" '{ sub(/\r$/, "") } $2 == bin || $2 == ("*" bin) { print $1; exit }' "${WORKDIR}/SHA256SUMS.txt")"
  if [ -z "$EXPECTED_SHA" ]; then
    echo "error: checksum entry for ${ASSET} not found in SHA256SUMS.txt" >&2
    exit 1
  fi

  echo "[openface] downloading ${BIN_URL}..."
  curl -fsSL --proto '=https' --tlsv1.2 "$BIN_URL" -o "${WORKDIR}/${ASSET}"

  if [ "$HASH_TOOL" = "sha256sum" ]; then
    ACTUAL_SHA="$(sha256sum "${WORKDIR}/${ASSET}" | awk '{ print $1 }')"
  else
    ACTUAL_SHA="$(shasum -a 256 "${WORKDIR}/${ASSET}" | awk '{ print $1 }')"
  fi

  if [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
    echo "error: SHA-256 mismatch for ${ASSET}!" >&2
    echo "  expected: ${EXPECTED_SHA}" >&2
    echo "  actual  : ${ACTUAL_SHA}" >&2
    exit 1
  fi
  echo "[openface] SHA-256 verified for ${BIN} (${ACTUAL_SHA})"
  chmod 0755 "${WORKDIR}/${ASSET}"

  # Stage inside target directory first for atomic same-filesystem rename (prevents partial writes & ETXTBSY)
  if [ "$USE_SUDO" = "1" ]; then
    echo "[openface] installing ${BIN} to ${INSTALL_DIR} (requires sudo)..."
    sudo mkdir -p "$INSTALL_DIR"
    STAGED="$(sudo mktemp "${INSTALL_DIR}/.${BIN}.openface.XXXXXX")"
    if sudo cp "${WORKDIR}/${ASSET}" "$STAGED" && sudo chmod 0755 "$STAGED" && sudo mv -f "$STAGED" "${INSTALL_DIR}/${BIN}"; then
      :
    else
      sudo rm -f "$STAGED" 2>/dev/null || true
      exit 1
    fi
  else
    mkdir -p "$INSTALL_DIR"
    STAGED="$(mktemp "${INSTALL_DIR}/.${BIN}.openface.XXXXXX")"
    if cp "${WORKDIR}/${ASSET}" "$STAGED" && chmod 0755 "$STAGED" && mv -f "$STAGED" "${INSTALL_DIR}/${BIN}"; then
      :
    else
      rm -f "$STAGED" 2>/dev/null || true
      exit 1
    fi
  fi
done

case ":${PATH}:" in
  *":${INSTALL_DIR}:"*) ;;
  *)
    echo "[openface] note: add ${INSTALL_DIR} to your PATH:"
    echo "  export PATH=\"${INSTALL_DIR}:\$PATH\""
    ;;
esac

echo "[openface] installed (${BINS}) ${VERSION} into ${INSTALL_DIR}!"
echo "  Launch local browser app (127.0.0.1)  : openface ui"
echo "  Cross-seed existing disk (0 extra GB) : openface cross-seed --auto --daemon"
echo "  Pull & auto-seed a model              : openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed"
echo "  Install full suite (+ openface-seeder): curl -fsSL https://openface.co/install.sh | OPENFACE_INSTALL_ALL=1 sh"
