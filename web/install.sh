#!/usr/bin/env sh
# OpenFace one-line CLI installer (Multi-Forge Failover + Mandatory Ed25519 & SHA-256 Verified):
#   curl -fsSL https://openface.co/install.sh | sh
# Optional env vars:
#   OPENFACE_INSTALL_ALL=1          Install openface, openface-seeder, and openface-api
#   OPENFACE_BINS="openface ..."    Explicit space-separated binary list to install
#   OPENFACE_VERSION=v0.5.0         Pin a specific release tag (default: latest)
#   OPENFACE_RELEASE_URL=https://... Explicit release mirror URL (tried first; air-gapped/custom mirror)
#   OPENFACE_GITHUB_REPO=org/repo   Override GitHub repo slug (default: openface-ai/openface)
#   OPENFACE_CODEBERG_REPO=org/repo Override Codeberg repo slug (default: OPENFACE_GITHUB_REPO)
#   OPENFACE_INSTALL_DIR=~/.local/bin
set -eu

REPO="${OPENFACE_GITHUB_REPO:-openface-ai/openface}"
CODEBERG_REPO="${OPENFACE_CODEBERG_REPO:-$REPO}"
CUSTOM_RELEASE_URL="${OPENFACE_RELEASE_URL:-}"
MIRROR_RELEASES_URL="${OPENFACE_MIRROR_URL:-https://openface.co/releases}"
VERSION="${OPENFACE_VERSION:-}"
USER_INSTALL_DIR="${OPENFACE_INSTALL_DIR:-}"
INSTALL_DIR="${USER_INSTALL_DIR:-/usr/local/bin}"
ALLOW_INSECURE_HTTP="${OPENFACE_ALLOW_INSECURE_HTTP:-0}"
# Pinned official OpenFace Ed25519 release signing public key (matches pkg/updater/updater.go).
PINNED_PUBKEY="${OPENFACE_RELEASE_SIGNING_KEY:-73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a}"

NL='
'
CR="$(printf '\r')"

has_newline_or_cr() {
  case "$1" in
    *"$NL"*|*"$CR"*) return 0 ;;
  esac
  if [ "$(printf '%s\n' "$1" | wc -l | tr -d ' ')" -ne 1 ]; then
    return 0
  fi
  return 1
}

validate_repo_slug() {
  if has_newline_or_cr "$1"; then
    return 1
  fi
  case "$1" in
    *..*|*" "*|*"	"*|*\\*|"")
      return 1
      ;;
    */*)
      if printf '%s\n' "$1" | grep -Eq '^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$'; then
        return 0
      fi
      return 1
      ;;
    *)
      return 1
      ;;
  esac
}

if ! validate_repo_slug "$REPO"; then
  echo "error: invalid OPENFACE_GITHUB_REPO: $REPO" >&2
  exit 1
fi
if ! validate_repo_slug "$CODEBERG_REPO"; then
  echo "error: invalid OPENFACE_CODEBERG_REPO: $CODEBERG_REPO" >&2
  exit 1
fi

if has_newline_or_cr "$PINNED_PUBKEY" || ! printf '%s\n' "$PINNED_PUBKEY" | grep -Eq '^[0-9a-fA-F]{64}$'; then
  echo "error: invalid OPENFACE_RELEASE_SIGNING_KEY (expected 64-char hex Ed25519 public key)" >&2
  exit 1
fi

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
    echo "error: unsupported OS: $OS (download Windows binaries from https://github.com/${REPO}/releases or https://codeberg.org/${CODEBERG_REPO}/releases)" >&2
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

# Reject non-HTTPS URLs unless explicitly loopback (127.0.0.1 / localhost / [::1]) or
# OPENFACE_ALLOW_INSECURE_HTTP=1 is set for an operator's explicit OPENFACE_RELEASE_URL.
is_local_http_url() {
  if has_newline_or_cr "$1"; then
    return 1
  fi
  case "$1" in
    *@*)
      return 1
      ;;
  esac
  if printf '%s\n' "$1" | grep -Eq '^http://(127\.0\.0\.1|localhost|\[::1\])(:[0-9]{1,5})?(/|$)'; then
    return 0
  fi
  return 1
}

validate_url() {
  _u="$1"
  _allow_local="${2:-0}"
  if has_newline_or_cr "$_u"; then
    echo "error: invalid release URL (newline or CR not allowed)" >&2
    return 1
  fi
  case "$_u" in
    *" "*|*"	"*|*..*|"")
      echo "error: invalid release URL: $_u" >&2
      return 1
      ;;
    https://*)
      return 0
      ;;
    http://*)
      if [ "$_allow_local" = "1" ] && { is_local_http_url "$_u" || [ "$ALLOW_INSECURE_HTTP" = "1" ]; }; then
        return 0
      fi
      echo "error: refusing non-HTTPS release URL: $_u (use https:// or local loopback / OPENFACE_ALLOW_INSECURE_HTTP=1)" >&2
      return 1
      ;;
    *)
      echo "error: unsupported URL scheme (https:// required): $_u" >&2
      return 1
      ;;
  esac
}

# Fetch wrapper preserving strict `--proto '=https' --tlsv1.2` for all HTTPS URLs.
fetch_url() {
  _url="$1"
  _out="$2"
  case "$_url" in
    https://*)
      curl -fsSL --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 15 --max-time 300 "$_url" -o "$_out"
      ;;
    http://*)
      curl -fsSL --proto '=http' --proto-redir '=http,https' --connect-timeout 15 --max-time 300 "$_url" -o "$_out"
      ;;
    *)
      return 1
      ;;
  esac
}

fetch_text() {
  _url="$1"
  case "$_url" in
    https://*)
      curl -fsSL --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 10 --max-time 30 "$_url" 2>/dev/null
      ;;
    http://*)
      curl -fsSL --proto '=http' --proto-redir '=http,https' --connect-timeout 10 --max-time 30 "$_url" 2>/dev/null
      ;;
    *)
      return 1
      ;;
  esac
}

extract_json_tag() {
  sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1
}

extract_json_version() {
  sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1
}

if [ -n "$CUSTOM_RELEASE_URL" ]; then
  CUSTOM_RELEASE_URL="${CUSTOM_RELEASE_URL%/}"
  validate_url "$CUSTOM_RELEASE_URL" 1 || exit 1
fi
MIRROR_RELEASES_URL="${MIRROR_RELEASES_URL%/}"
validate_url "$MIRROR_RELEASES_URL" 0 || exit 1

# Resolve exact release tag up front across all configured release forges/mirrors so
# SHA256SUMS.txt, SHA256SUMS.txt.sig, and binaries all bind to one immutable tag.
if [ -z "$VERSION" ] && [ -n "$CUSTOM_RELEASE_URL" ]; then
  _tail="${CUSTOM_RELEASE_URL##*/}"
  if printf '%s\n' "$_tail" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.-]+)?$'; then
    VERSION="$_tail"
  else
    _custom_json="$(fetch_text "${CUSTOM_RELEASE_URL}/latest.json" || true)"
    if [ -n "$_custom_json" ]; then
      VERSION="$(printf '%s\n' "$_custom_json" | extract_json_tag || true)"
      if [ -z "$VERSION" ]; then
        VERSION="$(printf '%s\n' "$_custom_json" | extract_json_version || true)"
      fi
    fi
  fi
fi

if [ -z "$VERSION" ]; then
  LATEST_URL="$(curl -fsSLI --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 10 --max-time 20 -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest" 2>/dev/null || true)"
  case "$LATEST_URL" in
    https://github.com/*/releases/tag/*)
      VERSION="${LATEST_URL##*/releases/tag/}"
      VERSION="${VERSION%%\?*}"
      VERSION="${VERSION%%#*}"
      ;;
  esac
fi

if [ -z "$VERSION" ]; then
  VERSION="$(fetch_text "https://api.github.com/repos/${REPO}/releases/latest" | extract_json_tag || true)"
fi

if [ -z "$VERSION" ]; then
  echo "[openface] GitHub release lookup unavailable; failing over to Codeberg..." >&2
  VERSION="$(fetch_text "https://codeberg.org/api/v1/repos/${CODEBERG_REPO}/releases/latest" | extract_json_tag || true)"
fi

if [ -z "$VERSION" ]; then
  CB_LATEST_URL="$(curl -fsSLI --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 10 --max-time 20 -o /dev/null -w '%{url_effective}' "https://codeberg.org/${CODEBERG_REPO}/releases/latest" 2>/dev/null || true)"
  case "$CB_LATEST_URL" in
    https://codeberg.org/*/releases/tag/*)
      VERSION="${CB_LATEST_URL##*/releases/tag/}"
      VERSION="${VERSION%%\?*}"
      VERSION="${VERSION%%#*}"
      ;;
  esac
fi

if [ -z "$VERSION" ]; then
  echo "[openface] Codeberg release lookup unavailable; failing over to OpenFace mirrors..." >&2
  for _murl in "$MIRROR_RELEASES_URL" "https://openface.fi/releases" "https://openface.cx/releases"; do
    _mirror_json="$(fetch_text "${_murl}/latest.json" || true)"
    if [ -n "$_mirror_json" ]; then
      VERSION="$(printf '%s\n' "$_mirror_json" | extract_json_tag || true)"
      if [ -z "$VERSION" ]; then
        VERSION="$(printf '%s\n' "$_mirror_json" | extract_json_version || true)"
      fi
      if [ -n "$VERSION" ]; then
        break
      fi
    fi
  done
fi

if [ -z "$VERSION" ]; then
  echo "error: could not resolve latest release tag from GitHub, Codeberg, or OpenFace mirror; re-run with OPENFACE_VERSION=v0.5.0" >&2
  exit 1
fi

if has_newline_or_cr "$VERSION"; then
  echo "error: invalid release version tag" >&2
  exit 1
fi
case "$VERSION" in
  v*) ;;
  [0-9]*) VERSION="v${VERSION}" ;;
esac
if has_newline_or_cr "$VERSION" || ! printf '%s\n' "$VERSION" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.-]+)?$'; then
  echo "error: invalid release version tag: $VERSION" >&2
  exit 1
fi
case "$VERSION" in
  *..*)
    echo "error: invalid release version tag: $VERSION" >&2
    exit 1
    ;;
esac

WORKDIR="$(mktemp -d)"
cleanup() {
  rm -rf "$WORKDIR"
}
trap cleanup EXIT INT TERM

# Build ordered multi-forge candidate base URL list (one URL per line).
CANDIDATES_FILE="${WORKDIR}/candidates.txt"
: > "$CANDIDATES_FILE"
if [ -n "$CUSTOM_RELEASE_URL" ]; then
  case "$CUSTOM_RELEASE_URL" in
    *"/${VERSION}")
      printf '%s\n' "$CUSTOM_RELEASE_URL" >> "$CANDIDATES_FILE"
      ;;
    *)
      printf '%s/%s\n' "$CUSTOM_RELEASE_URL" "$VERSION" >> "$CANDIDATES_FILE"
      printf '%s\n' "$CUSTOM_RELEASE_URL" >> "$CANDIDATES_FILE"
      ;;
  esac
fi
printf 'https://github.com/%s/releases/download/%s\n' "$REPO" "$VERSION" >> "$CANDIDATES_FILE"
printf 'https://codeberg.org/%s/releases/download/%s\n' "$CODEBERG_REPO" "$VERSION" >> "$CANDIDATES_FILE"
printf '%s/%s\n' "$MIRROR_RELEASES_URL" "$VERSION" >> "$CANDIDATES_FILE"
if [ "$MIRROR_RELEASES_URL" != "https://openface.fi/releases" ]; then
  printf 'https://openface.fi/releases/%s\n' "$VERSION" >> "$CANDIDATES_FILE"
fi
if [ "$MIRROR_RELEASES_URL" != "https://openface.cx/releases" ]; then
  printf 'https://openface.cx/releases/%s\n' "$VERSION" >> "$CANDIDATES_FILE"
fi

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

# Verify a local Ed25519 verifier is available BEFORE downloading binaries (100% fail-closed).
ED25519_VERIFIER=""
if command -v python3 >/dev/null 2>&1; then
  ED25519_VERIFIER="python3"
elif command -v openssl >/dev/null 2>&1 && openssl pkeyutl -help 2>&1 | grep -q -- '-rawin'; then
  ED25519_VERIFIER="openssl"
else
  echo "error: mandatory Ed25519 signature verification requires python3 or OpenSSL >= 1.1.1 (-rawin); refusing to install unverified binary" >&2
  exit 1
fi

# Download SHA256SUMS.txt + SHA256SUMS.txt.sig with multi-forge failover and mandatory Ed25519 verification.
BASE_URL=""
SIG_FAILURES=0
while IFS= read -r CAND_BASE || [ -n "$CAND_BASE" ]; do
  [ -n "$CAND_BASE" ] || continue
  SUMS_URL="${CAND_BASE}/SHA256SUMS.txt"
  SIG_URL="${CAND_BASE}/SHA256SUMS.txt.sig"
  rm -f "${WORKDIR}/SHA256SUMS.txt" "${WORKDIR}/SHA256SUMS.txt.sig"

  echo "[openface] fetching signed SHA-256 manifest from ${CAND_BASE}..."
  if ! fetch_url "$SUMS_URL" "${WORKDIR}/SHA256SUMS.txt" 2>/dev/null; then
    echo "[openface] warning: could not fetch SHA256SUMS.txt from ${CAND_BASE}; trying next source..." >&2
    continue
  fi
  if ! fetch_url "$SIG_URL" "${WORKDIR}/SHA256SUMS.txt.sig" 2>/dev/null; then
    echo "[openface] warning: could not fetch SHA256SUMS.txt.sig from ${CAND_BASE}; trying next source..." >&2
    continue
  fi

  if [ "$ED25519_VERIFIER" = "python3" ]; then
    if verify_ed25519_python; then
      echo "[openface] Ed25519 release signature verified for ${VERSION} via ${CAND_BASE}"
      BASE_URL="$CAND_BASE"
      break
    else
      SIG_FAILURES=$((SIG_FAILURES + 1))
      rm -f "${WORKDIR}/SHA256SUMS.txt" "${WORKDIR}/SHA256SUMS.txt.sig"
      echo "[openface] warning: Ed25519 signature verification FAILED for ${VERSION} from ${CAND_BASE} (possible captive portal or tampered mirror); trying next source..." >&2
      continue
    fi
  else
    set +e
    verify_ed25519_openssl
    OSSL_RC=$?
    set -e
    if [ "$OSSL_RC" -eq 0 ]; then
      echo "[openface] Ed25519 release signature verified via openssl for ${VERSION} via ${CAND_BASE}"
      BASE_URL="$CAND_BASE"
      break
    elif [ "$OSSL_RC" -eq 2 ]; then
      echo "error: local openssl could not run Ed25519 verification; refusing unverified installation" >&2
      exit 1
    else
      SIG_FAILURES=$((SIG_FAILURES + 1))
      rm -f "${WORKDIR}/SHA256SUMS.txt" "${WORKDIR}/SHA256SUMS.txt.sig"
      echo "[openface] warning: Ed25519 signature verification FAILED via openssl for ${VERSION} from ${CAND_BASE} (possible captive portal or tampered mirror); trying next source..." >&2
      continue
    fi
  fi
done < "$CANDIDATES_FILE"

if [ -z "$BASE_URL" ]; then
  if [ "$SIG_FAILURES" -gt 0 ]; then
    echo "error: Ed25519 signature verification FAILED for ${VERSION} across all reachable release mirrors; refusing unverified installation" >&2
  else
    echo "error: failed to fetch Ed25519-signed release manifest for ${VERSION} from all release mirrors (GitHub, Codeberg, OpenFace mirror)" >&2
  fi
  exit 1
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
  EXPECTED_SHA="$(awk -v bin="$ASSET" '{ sub(/\r$/, "") } $2 == bin || $2 == ("*" bin) { print $1; exit }' "${WORKDIR}/SHA256SUMS.txt")"
  if [ -z "$EXPECTED_SHA" ]; then
    echo "error: checksum entry for ${ASSET} not found in SHA256SUMS.txt" >&2
    exit 1
  fi

  DOWNLOADED_FROM=""
  # Prefer the verified manifest source first, failing over across remaining mirrors if needed.
  if fetch_url "${BASE_URL}/${ASSET}" "${WORKDIR}/${ASSET}" 2>/dev/null; then
    DOWNLOADED_FROM="${BASE_URL}/${ASSET}"
  else
    while IFS= read -r CAND_BASE || [ -n "$CAND_BASE" ]; do
      [ -n "$CAND_BASE" ] || continue
      [ "$CAND_BASE" = "$BASE_URL" ] && continue
      echo "[openface] warning: ${BASE_URL}/${ASSET} unavailable; trying ${CAND_BASE}/${ASSET}..." >&2
      if fetch_url "${CAND_BASE}/${ASSET}" "${WORKDIR}/${ASSET}" 2>/dev/null; then
        DOWNLOADED_FROM="${CAND_BASE}/${ASSET}"
        break
      fi
    done < "$CANDIDATES_FILE"
  fi
  if [ -z "$DOWNLOADED_FROM" ]; then
    echo "error: failed to download ${ASSET} from all release mirrors" >&2
    exit 1
  fi
  echo "[openface] downloaded ${DOWNLOADED_FROM}"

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
