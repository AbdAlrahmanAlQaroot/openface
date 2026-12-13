#!/usr/bin/env python3
"""Zero-dependency reference verifier for OpenFace Canonical Packing Spec v1.

Implements OpenFace Spec v1 (Hybrid BEP-52 v1+v2 packing, per-component UTF-8
sorting, BEP-47 .pad alignment, 16 KiB SHA-256 Merkle trees, and strict canonical
bencoding) using only the Python 3 standard library.

Usage:
    python3 spec/verify_packing.py
    python3 spec/verify_packing.py --vectors spec/test_vectors.json
    python3 spec/verify_packing.py --torrent path/to/archive.openface.torrent
"""

from __future__ import annotations

import argparse
import base64
import hashlib
import json
import pathlib
import re
import sys
from typing import Any

BLOCK_SIZE = 16384  # 16 KiB BEP-52 leaf block size
ZERO_HASH = b"\x00" * 32
MAX_BENCODE_DEPTH = 64

_INT_RE = re.compile(rb"^(?:0|-?[1-9][0-9]*)$")
_LEN_RE = re.compile(rb"^(?:0|[1-9][0-9]*)$")


def is_valid_piece_length(n: int) -> bool:
    return isinstance(n, int) and not isinstance(n, bool) and n >= BLOCK_SIZE and (n & (n - 1)) == 0


def canonical_piece_length(total_bytes: int) -> int:
    if total_bytes <= 64 * 1024 * 1024:
        return 256 * 1024
    if total_bytes <= 512 * 1024 * 1024:
        return 1024 * 1024
    if total_bytes <= 4 * 1024 * 1024 * 1024:
        return 4 * 1024 * 1024
    if total_bytes <= 32 * 1024 * 1024 * 1024:
        return 8 * 1024 * 1024
    return 16 * 1024 * 1024


def bencode(obj: Any) -> bytes:
    if isinstance(obj, bool):
        raise TypeError("booleans are not valid bencode values")
    if isinstance(obj, int):
        return f"i{obj}e".encode("ascii")
    if isinstance(obj, bytes):
        return f"{len(obj)}:".encode("ascii") + obj
    if isinstance(obj, str):
        raw = obj.encode("utf-8")
        return f"{len(raw)}:".encode("ascii") + raw
    if isinstance(obj, (list, tuple)):
        return b"l" + b"".join(bencode(x) for x in obj) + b"e"
    if isinstance(obj, dict):
        items = []
        for k, v in obj.items():
            kb = k if isinstance(k, bytes) else k.encode("utf-8")
            items.append((kb, v))
        items.sort(key=lambda kv: kv[0])
        return b"d" + b"".join(bencode(k) + bencode(v) for k, v in items) + b"e"
    raise TypeError(f"unsupported bencode type: {type(obj)!r}")


def _bdecode_at(data: bytes, idx: int, depth: int, capture_root_info: bool = False) -> tuple[Any, int, bytes | None]:
    if depth > MAX_BENCODE_DEPTH:
        raise ValueError(f"bencode nesting exceeds maximum depth {MAX_BENCODE_DEPTH}")
    if idx >= len(data):
        raise ValueError(f"unexpected end of bencode input at offset {idx}")

    ch = data[idx : idx + 1]
    if ch == b"i":
        end = data.find(b"e", idx + 1)
        if end < 0:
            raise ValueError(f"unterminated bencode integer at offset {idx}")
        raw_num = data[idx + 1 : end]
        if not _INT_RE.match(raw_num):
            raise ValueError(f"non-canonical bencode integer at offset {idx}: {raw_num!r}")
        return int(raw_num.decode("ascii")), end + 1, None

    if ch == b"l":
        idx += 1
        out = []
        while True:
            if idx >= len(data):
                raise ValueError("unterminated bencode list")
            if data[idx : idx + 1] == b"e":
                return out, idx + 1, None
            val, idx, _ = _bdecode_at(data, idx, depth + 1, False)
            out.append(val)

    if ch == b"d":
        idx += 1
        out_dict: dict[bytes, Any] = {}
        prev_key: bytes | None = None
        info_raw: bytes | None = None
        while True:
            if idx >= len(data):
                raise ValueError("unterminated bencode dictionary")
            if data[idx : idx + 1] == b"e":
                return out_dict, idx + 1, info_raw
            key, idx, _ = _bdecode_at(data, idx, depth + 1, False)
            if not isinstance(key, bytes):
                raise ValueError("dictionary key must be a byte string")
            if prev_key is not None and key <= prev_key:
                raise ValueError(f"non-canonical or duplicate dictionary key {key!r} after {prev_key!r}")
            prev_key = key
            val_start = idx
            val, idx, _ = _bdecode_at(data, idx, depth + 1, False)
            out_dict[key] = val
            if capture_root_info and depth == 0 and key == b"info":
                info_raw = data[val_start:idx]

    if b"0" <= ch <= b"9":
        colon = data.find(b":", idx)
        if colon < 0:
            raise ValueError(f"unterminated byte string length at offset {idx}")
        raw_len = data[idx:colon]
        if not _LEN_RE.match(raw_len):
            raise ValueError(f"non-canonical byte string length at offset {idx}: {raw_len!r}")
        length = int(raw_len.decode("ascii"))
        start = colon + 1
        end = start + length
        if end > len(data):
            raise ValueError(f"truncated byte string at offset {idx} (need {end}, have {len(data)})")
        return data[start:end], end, None

    raise ValueError(f"invalid bencode token at offset {idx}: {ch!r}")


def bdecode(data: bytes, idx: int = 0) -> tuple[Any, int]:
    """Strictly decode canonical bencode (rejecting leading zeros, -0, unsorted/duplicate keys, truncation)."""
    val, end, _ = _bdecode_at(data, idx, 0, False)
    return val, end


def bdecode_torrent(torrent_bytes: bytes) -> tuple[dict[bytes, Any], bytes]:
    """Decode a .torrent blob in a single strict canonical pass and return (root_dict, raw_info_bytes)."""
    root, end, info_raw = _bdecode_at(torrent_bytes, 0, 0, capture_root_info=True)
    if end != len(torrent_bytes):
        raise ValueError(f"trailing garbage after bencoded root ({len(torrent_bytes) - end} bytes)")
    if not isinstance(root, dict):
        raise ValueError("torrent root must be a bencode dictionary")
    if info_raw is None or not isinstance(root.get(b"info"), dict):
        raise ValueError("torrent missing valid info dictionary")
    return root, info_raw


def extract_info_raw(torrent_bytes: bytes) -> bytes:
    """Strictly validate torrent bencoding and return the exact raw bencoded `info` dictionary."""
    _, info_raw = bdecode_torrent(torrent_bytes)
    return info_raw


def next_pow2(n: int) -> int:
    if n <= 1:
        return 1
    p = 1
    while p < n:
        p <<= 1
    return p


def merkle_file(data: bytes, piece_length: int) -> tuple[bytes, bytes]:
    """Compute BEP-52 (pieces_root, piece_layer) for a single file."""
    if len(data) == 0:
        return b"", b""
    blocks_per_piece = piece_length // BLOCK_SIZE
    leaves = [
        hashlib.sha256(data[i : i + BLOCK_SIZE]).digest()
        for i in range(0, len(data), BLOCK_SIZE)
    ]
    num_pieces = (len(data) + piece_length - 1) // piece_length

    if len(data) <= piece_length:
        target = next_pow2(len(leaves))
        layer = leaves + [ZERO_HASH] * (target - len(leaves))
        while len(layer) > 1:
            layer = [
                hashlib.sha256(layer[i] + layer[i + 1]).digest()
                for i in range(0, len(layer), 2)
            ]
        return layer[0], b""

    piece_hashes: list[bytes] = []
    for p in range(num_pieces):
        start = p * blocks_per_piece
        chunk = leaves[start : start + blocks_per_piece]
        if len(chunk) < blocks_per_piece:
            chunk = chunk + [ZERO_HASH] * (blocks_per_piece - len(chunk))
        layer = chunk
        while len(layer) > 1:
            layer = [
                hashlib.sha256(layer[i] + layer[i + 1]).digest()
                for i in range(0, len(layer), 2)
            ]
        piece_hashes.append(layer[0])

    piece_layer = b"".join(piece_hashes)

    pad_piece = ZERO_HASH
    steps = blocks_per_piece
    while steps > 1:
        pad_piece = hashlib.sha256(pad_piece + pad_piece).digest()
        steps >>= 1

    target = next_pow2(len(piece_hashes))
    top = piece_hashes + [pad_piece] * (target - len(piece_hashes))
    while len(top) > 1:
        top = [
            hashlib.sha256(top[i] + top[i + 1]).digest()
            for i in range(0, len(top), 2)
        ]
    return top[0], piece_layer


def v1_file_pieces(data: bytes, piece_length: int, pad_to_boundary: bool) -> bytes:
    if len(data) == 0:
        return b""
    out = bytearray()
    for off in range(0, len(data), piece_length):
        chunk = data[off : off + piece_length]
        h = hashlib.sha1(chunk)
        if pad_to_boundary and len(chunk) < piece_length:
            h.update(b"\x00" * (piece_length - len(chunk)))
        out.extend(h.digest())
    return bytes(out)


def canonical_path_key(rel_path: str) -> tuple[bytes, ...]:
    """Per-component raw UTF-8 byte order matching BEP-52 file tree traversal."""
    return tuple(seg.encode("utf-8") for seg in rel_path.lstrip("/").split("/"))


def expand_file_content(spec: dict[str, Any]) -> bytes:
    if "content_utf8" in spec:
        return spec["content_utf8"].encode("utf-8")
    if "content_base64" in spec:
        return base64.b64decode(spec["content_base64"])
    if "pattern" in spec:
        pat = spec["pattern"]
        length = int(pat["length"])
        seed = int(pat.get("seed", 0))
        return bytes(((i * 31 + seed) & 0xFF) for i in range(length))
    raise ValueError(f"file spec missing content field: {spec!r}")


def pack_vector(vec: dict[str, Any]) -> dict[str, Any]:
    raw_files = vec.get("files") or []
    if not raw_files:
        raise ValueError("vector must contain at least one file")

    files = []
    for f in raw_files:
        rel = f["path"].lstrip("/")
        if not rel or ".." in rel.split("/"):
            raise ValueError(f"invalid file path in vector: {f['path']!r}")
        files.append((rel, expand_file_content(f)))
    files.sort(key=lambda item: canonical_path_key(item[0]))

    total_bytes = sum(len(data) for _, data in files)
    piece_length = int(vec.get("piece_length") or canonical_piece_length(total_bytes))
    if not is_valid_piece_length(piece_length):
        raise ValueError(f"invalid piece_length {piece_length} (must be power of two >= {BLOCK_SIZE})")

    last_non_empty = -1
    for i, (_, data) in enumerate(files):
        if len(data) > 0:
            last_non_empty = i

    file_tree: dict[bytes, Any] = {}
    piece_layers: dict[bytes, bytes] = {}
    v1_files: list[dict[bytes, Any]] = []
    v1_pieces = bytearray()
    packed_files = []

    for i, (rel, data) in enumerate(files):
        has_later = i < last_non_empty
        parts = rel.split("/")
        pieces_root, piece_layer = merkle_file(data, piece_length)

        cur = file_tree
        for seg in parts[:-1]:
            cur = cur.setdefault(seg.encode("utf-8"), {})
        leaf_meta: dict[bytes, Any] = {b"length": len(data)}
        if pieces_root:
            leaf_meta[b"pieces root"] = pieces_root
        cur[parts[-1].encode("utf-8")] = {b"": leaf_meta}

        if piece_layer and len(pieces_root) == 32:
            piece_layers[pieces_root] = piece_layer

        v1_files.append({b"length": len(data), b"path": [p.encode("utf-8") for p in parts]})
        v1_pieces.extend(v1_file_pieces(data, piece_length, has_later))

        if len(data) > 0 and has_later and (len(data) % piece_length != 0):
            pad_len = piece_length - (len(data) % piece_length)
            v1_files.append(
                {
                    b"attr": b"p",
                    b"length": pad_len,
                    b"path": [b".pad", str(pad_len).encode("ascii")],
                }
            )

        packed_files.append(
            {
                "path": rel,
                "size_bytes": len(data),
                "sha256": hashlib.sha256(data).hexdigest(),
                "pieces_root": pieces_root.hex(),
            }
        )

    info_dict = {
        b"file tree": file_tree,
        b"files": v1_files,
        b"meta version": 2,
        b"name": vec["name"].encode("utf-8"),
        b"piece length": piece_length,
        b"pieces": bytes(v1_pieces),
    }
    info_raw = bencode(info_dict)
    piece_layers_raw = bencode(piece_layers)
    return {
        "piece_length": piece_length,
        "infohash_v1": hashlib.sha1(info_raw).hexdigest(),
        "infohash_v2": hashlib.sha256(info_raw).hexdigest(),
        "piece_layers_sha256": hashlib.sha256(piece_layers_raw).hexdigest(),
        "files": packed_files,
        "piece_layers_count": len(piece_layers),
    }


def walk_file_tree(tree: Any, prefix: list[str] | None = None) -> list[tuple[str, int, bytes]]:
    if not isinstance(tree, dict):
        raise ValueError("file tree node must be a dictionary")
    prefix = prefix or []
    out: list[tuple[str, int, bytes]] = []
    for k in sorted(tree.keys()):
        val = tree[k]
        if k == b"":
            raise ValueError("unexpected empty file-tree key at non-leaf level")
        seg = k.decode("utf-8")
        if seg in ("", ".", "..") or "/" in seg or "\\" in seg:
            raise ValueError(f"invalid file tree path segment: {seg!r}")
        if not isinstance(val, dict):
            raise ValueError(f"file tree entry {seg!r} must be a dictionary")
        if b"" in val:
            if len(val) != 1 or not isinstance(val[b""], dict):
                raise ValueError(f"malformed file tree leaf for {seg!r}")
            meta = val[b""]
            length = meta.get(b"length")
            if not isinstance(length, int) or isinstance(length, bool) or length < 0:
                raise ValueError(f"invalid file length in file tree for {seg!r}")
            pieces_root = meta.get(b"pieces root")
            if length == 0:
                if pieces_root is not None:
                    raise ValueError(f"zero-byte file {'/'.join(prefix + [seg])} must omit pieces root")
                out.append(("/".join(prefix + [seg]), 0, b""))
            else:
                if not isinstance(pieces_root, bytes) or len(pieces_root) != 32:
                    raise ValueError(f"non-empty file {'/'.join(prefix + [seg])} missing 32-byte pieces root")
                out.append(("/".join(prefix + [seg]), length, pieces_root))
        else:
            out.extend(walk_file_tree(val, prefix + [seg]))
    return out


def verify_torrent_bytes(raw: bytes, label: str = "<bytes>") -> tuple[str, str]:
    root, info_raw = bdecode_torrent(raw)
    ih1 = hashlib.sha1(info_raw).hexdigest()
    ih2 = hashlib.sha256(info_raw).hexdigest()
    info = root[b"info"]

    if info.get(b"meta version") != 2:
        raise ValueError("torrent is not BEP-52 meta version 2")
    name = info.get(b"name")
    if not isinstance(name, bytes) or not name:
        raise ValueError("torrent missing valid info.name")
    piece_length = info.get(b"piece length")
    if not is_valid_piece_length(piece_length):
        raise ValueError(f"invalid piece length: {piece_length!r}")

    v2_entries = walk_file_tree(info.get(b"file tree"))
    if not v2_entries:
        raise ValueError("torrent file tree contains no files")

    v1_files = info.get(b"files")
    if not isinstance(v1_files, list) or not v1_files:
        raise ValueError("hybrid torrent missing non-empty info.files list")

    # Validate v1 real files, exact BEP-47 .pad placement/paths (rejecting spurious/trailing pads),
    # and exact SHA-1 piece count.
    real_indices = []
    for idx, entry in enumerate(v1_files):
        if not isinstance(entry, dict):
            raise ValueError(f"info.files[{idx}] is not a dict")
        length = entry.get(b"length")
        if not isinstance(length, int) or isinstance(length, bool) or length < 0:
            raise ValueError(f"info.files[{idx}] has invalid length")
        path_parts = entry.get(b"path")
        if not isinstance(path_parts, list) or not path_parts or not all(isinstance(p, bytes) and p for p in path_parts):
            raise ValueError(f"info.files[{idx}] has invalid path")
        if entry.get(b"attr") != b"p":
            real_indices.append(idx)

    last_non_empty_real = -1
    for idx in real_indices:
        if v1_files[idx][b"length"] > 0:
            last_non_empty_real = idx

    v1_real: list[tuple[str, int]] = []
    total_real_bytes = 0
    total_v1_stream_bytes = 0
    expected_pad_next: int | None = None

    for idx, entry in enumerate(v1_files):
        length = entry[b"length"]
        path_parts = entry[b"path"]
        is_pad = entry.get(b"attr") == b"p"
        if is_pad:
            if expected_pad_next is None:
                raise ValueError(f"spurious BEP-47 pad entry at info.files[{idx}]")
            if length != expected_pad_next:
                raise ValueError(f"BEP-47 pad length mismatch at info.files[{idx}]: got={length} want={expected_pad_next}")
            want_path = [b".pad", str(expected_pad_next).encode("ascii")]
            if path_parts != want_path:
                raise ValueError(f"BEP-47 pad path mismatch at info.files[{idx}]: got={path_parts!r} want={want_path!r}")
            total_v1_stream_bytes += length
            expected_pad_next = None
            continue

        if expected_pad_next is not None:
            raise ValueError(f"missing required BEP-47 pad ({expected_pad_next} bytes) before info.files[{idx}]")

        segs = [p.decode("utf-8") for p in path_parts]
        for seg in segs:
            if seg in ("", ".", "..") or "/" in seg or "\\" in seg:
                raise ValueError(f"invalid v1 path segment: {seg!r}")
        rel = "/".join(segs)
        v1_real.append((rel, length))
        total_real_bytes += length
        total_v1_stream_bytes += length

        has_later_non_empty = idx < last_non_empty_real
        if length > 0 and has_later_non_empty and (length % piece_length != 0):
            expected_pad_next = piece_length - (length % piece_length)

    if expected_pad_next is not None:
        raise ValueError("missing required BEP-47 pad entry at end of info.files")

    v2_order = [(p, sz) for p, sz, _ in v2_entries]
    if v1_real != v2_order:
        raise ValueError("v1 file order does not match v2 file tree order")

    pieces = info.get(b"pieces")
    if not isinstance(pieces, bytes):
        raise ValueError("torrent missing info.pieces bytes")
    expected_v1_pieces = (total_v1_stream_bytes + piece_length - 1) // piece_length if total_v1_stream_bytes > 0 else 0
    if len(pieces) != 20 * expected_v1_pieces:
        raise ValueError(f"info.pieces length mismatch: got={len(pieces)} want={20 * expected_v1_pieces}")

    # Validate BEP-52 piece layers for every file > piece_length.
    piece_layers = root.get(b"piece layers")
    if piece_layers is None:
        piece_layers = {}
    if not isinstance(piece_layers, dict):
        raise ValueError("torrent piece layers must be a dictionary")
    expected_layer_roots: set[bytes] = set()
    for rel, length, root_hash in v2_entries:
        if length > piece_length:
            expected_layer_roots.add(root_hash)
            layer = piece_layers.get(root_hash)
            want_len = 32 * ((length + piece_length - 1) // piece_length)
            if not isinstance(layer, bytes) or len(layer) != want_len:
                raise ValueError(f"invalid or missing piece layer for {rel}: got={len(layer) if isinstance(layer, bytes) else None} want={want_len}")
    for layer_root in piece_layers:
        if layer_root not in expected_layer_roots:
            raise ValueError("unexpected piece layer for file <= piece length or unknown pieces root")

    print(f"OK {label}: files={len(v1_real)} piece_length={piece_length} ih1={ih1} ih2={ih2}")
    return ih1, ih2


def verify_torrent_file(path: pathlib.Path) -> None:
    verify_torrent_bytes(path.read_bytes(), str(path))


def verify_vectors_file(path: pathlib.Path) -> None:
    doc = json.loads(path.read_text(encoding="utf-8"))
    vectors = doc.get("vectors", [])
    if not vectors:
        raise ValueError(f"no vectors found in {path}")
    for vec in vectors:
        got = pack_vector(vec)
        name = vec["id"]
        for field in ("piece_length", "infohash_v1", "infohash_v2"):
            if got[field] != vec["expected"][field]:
                raise AssertionError(
                    f"[{name}] {field} mismatch: got={got[field]!r} want={vec['expected'][field]!r}"
                )
        if "piece_layers_sha256" in vec["expected"]:
            if got["piece_layers_sha256"] != vec["expected"]["piece_layers_sha256"]:
                raise AssertionError(
                    f"[{name}] piece_layers_sha256 mismatch: got={got['piece_layers_sha256']!r} want={vec['expected']['piece_layers_sha256']!r}"
                )
        if got["files"] != vec["expected"]["files"]:
            raise AssertionError(
                f"[{name}] files mismatch:\n  got ={got['files']}\n  want={vec['expected']['files']}"
            )
        print(
            f"PASS {name}: ih1={got['infohash_v1'][:12]}... ih2={got['infohash_v2'][:12]}... files={len(got['files'])}"
        )


def main() -> int:
    parser = argparse.ArgumentParser(description="Verify OpenFace Spec v1 packing vectors or a .torrent file.")
    parser.add_argument(
        "--vectors",
        type=pathlib.Path,
        default=pathlib.Path(__file__).resolve().parent / "test_vectors.json",
        help="Path to spec/test_vectors.json",
    )
    parser.add_argument("--torrent", type=pathlib.Path, help="Optional .torrent file to verify")
    args = parser.parse_args()

    if args.torrent:
        verify_torrent_file(args.torrent)
    else:
        verify_vectors_file(args.vectors)
    return 0


if __name__ == "__main__":
    sys.exit(main())
