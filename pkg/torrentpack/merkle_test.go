package torrentpack

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"testing"
)

// serialReferenceHashFile is a clean, completely independent stdlib crypto/sha256 + crypto/sha1
// serial reference implementation used for differential testing against StreamHashFile.
func serialReferenceHashFile(data []byte, pieceLength int64, padFinalPiece bool) FileHashResult {
	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])

	var root, layer []byte
	if len(data) > 0 {
		root, layer = naiveBEP52Reference(data, pieceLength)
	}

	var v1Pieces []byte
	if len(data) > 0 {
		pLen := int(pieceLength)
		for off := 0; off < len(data); off += pLen {
			end := off + pLen
			if end > len(data) {
				end = len(data)
			}
			h := sha1.New()
			_, _ = h.Write(data[off:end])
			if padFinalPiece && (end-off) < pLen {
				_, _ = h.Write(make([]byte, pLen-(end-off)))
			}
			v1Pieces = h.Sum(v1Pieces)
		}
	}

	return FileHashResult{
		SizeBytes:   int64(len(data)),
		SHA256Hex:   shaHex,
		PiecesRoot:  root,
		PieceLayer:  layer,
		V1PieceSHA1: v1Pieces,
	}
}

// oddChunkReader exercises irregular Read() chunking including returning (n > 0, io.EOF)
// on the final read to stress-test readPiece boundary handling.
type oddChunkReader struct {
	data      []byte
	pos       int
	chunkSeq  []int
	idx       int
	returnEOF bool
}

func (o *oddChunkReader) Read(p []byte) (int, error) {
	if o.pos >= len(o.data) {
		return 0, io.EOF
	}
	want := o.chunkSeq[o.idx%len(o.chunkSeq)]
	o.idx++
	if want > len(p) {
		want = len(p)
	}
	rem := len(o.data) - o.pos
	if want > rem {
		want = rem
	}
	n := copy(p, o.data[o.pos:o.pos+want])
	o.pos += n
	if o.pos >= len(o.data) && o.returnEOF {
		return n, io.EOF
	}
	return n, nil
}

func TestStreamHashFileDifferentialAgainstSerialReference(t *testing.T) {
	pieceLengths := []int64{
		16 * 1024,  // 1 block/piece
		64 * 1024,  // 4 blocks/piece
		256 * 1024, // 16 blocks/piece (canonical <= 64 MiB)
		1024 * 1024,
	}

	for _, pieceLen := range pieceLengths {
		pLen := int(pieceLen)
		sizes := []int{
			0,
			1,
			16383,
			16384,
			16385,
			pLen - 1,
			pLen,
			pLen + 1,
			2 * pLen,
			3*pLen + 777,
		}
		// Deduplicate sizes (e.g. when pieceLen == 16384, pLen == 16384).
		seen := make(map[int]bool, len(sizes))
		for _, sz := range sizes {
			if sz < 0 || seen[sz] {
				continue
			}
			seen[sz] = true

			data := make([]byte, sz)
			for i := range data {
				data[i] = byte((i*37 + sz*13 + 5) & 0xff)
			}

			for _, padFinal := range []bool{true, false} {
				want := serialReferenceHashFile(data, pieceLen, padFinal)

				name := fmt.Sprintf("piece=%d/size=%d/pad=%t", pieceLen, sz, padFinal)
				t.Run(name, func(t *testing.T) {
					// 1. Standard bytes.Reader
					got, err := StreamHashFile(bytes.NewReader(data), pieceLen, padFinal)
					if err != nil {
						t.Fatalf("StreamHashFile failed: %v", err)
					}
					assertFileHashResultEqual(t, "bytes.Reader", got, want)

					// 2. Irregular chunked reader with immediate (n, io.EOF) on final chunk
					rOdd := &oddChunkReader{
						data:      data,
						chunkSeq:  []int{1, 13, 4099, 16383, 16384, 32771, 7},
						returnEOF: true,
					}
					gotOdd, err := StreamHashFile(rOdd, pieceLen, padFinal)
					if err != nil {
						t.Fatalf("StreamHashFile(oddChunkReader) failed: %v", err)
					}
					assertFileHashResultEqual(t, "oddChunkReader", gotOdd, want)
				})
			}
		}
	}
}

func assertFileHashResultEqual(t *testing.T, label string, got, want FileHashResult) {
	t.Helper()
	if got.SizeBytes != want.SizeBytes {
		t.Fatalf("%s: SizeBytes got=%d want=%d", label, got.SizeBytes, want.SizeBytes)
	}
	if got.SHA256Hex != want.SHA256Hex {
		t.Fatalf("%s: SHA256Hex got=%s want=%s", label, got.SHA256Hex, want.SHA256Hex)
	}
	if !bytes.Equal(got.PiecesRoot, want.PiecesRoot) || (got.PiecesRoot == nil) != (want.PiecesRoot == nil) {
		t.Fatalf("%s: PiecesRoot got=%x (nil=%v) want=%x (nil=%v)", label, got.PiecesRoot, got.PiecesRoot == nil, want.PiecesRoot, want.PiecesRoot == nil)
	}
	if !bytes.Equal(got.PieceLayer, want.PieceLayer) || (got.PieceLayer == nil) != (want.PieceLayer == nil) {
		t.Fatalf("%s: PieceLayer got len=%d (nil=%v) want len=%d (nil=%v)", label, len(got.PieceLayer), got.PieceLayer == nil, len(want.PieceLayer), want.PieceLayer == nil)
	}
	if !bytes.Equal(got.V1PieceSHA1, want.V1PieceSHA1) || (got.V1PieceSHA1 == nil) != (want.V1PieceSHA1 == nil) {
		t.Fatalf("%s: V1PieceSHA1 got=%x (nil=%v) want=%x (nil=%v)", label, got.V1PieceSHA1, got.V1PieceSHA1 == nil, want.V1PieceSHA1, want.V1PieceSHA1 == nil)
	}
}

type failingReader struct {
	data    []byte
	pos     int
	failAt  int
	failErr error
}

func (f *failingReader) Read(p []byte) (int, error) {
	if f.pos >= f.failAt {
		return 0, f.failErr
	}
	rem := f.failAt - f.pos
	if rem > len(p) {
		rem = len(p)
	}
	n := copy(p, f.data[f.pos:f.pos+rem])
	f.pos += n
	return n, nil
}

func TestStreamHashFilePropagatesReaderErrorCleanly(t *testing.T) {
	wantErr := errors.New("simulated mid-stream I/O error")
	data := bytes.Repeat([]byte("Q"), 512*1024)
	r := &failingReader{data: data, failAt: 300 * 1024, failErr: wantErr}

	_, err := StreamHashFile(r, 64*1024, true)
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected %v, got %v", wantErr, err)
	}
}

func TestStreamHashFileCapsPieceLength(t *testing.T) {
	for _, badPieceLen := range []int64{512 << 20, 1 << 31, 1 << 40, 1 << 60} {
		if _, err := StreamHashFile(bytes.NewReader([]byte("x")), badPieceLen, false); err == nil {
			t.Fatalf("expected StreamHashFile to reject oversized pieceLength=%d (> 256 MiB)", badPieceLen)
		}
	}
	// 64 MiB, 128 MiB, and 256 MiB (MaxPieceLength) are all accepted cleanly.
	for _, okPieceLen := range []int64{64 << 20, 128 << 20, MaxPieceLength} {
		res, err := StreamHashFile(bytes.NewReader([]byte("ok")), okPieceLen, false)
		if err != nil || res.SizeBytes != 2 {
			t.Fatalf("expected pieceLength=%d to succeed on small reader, got res=%+v err=%v", okPieceLen, res, err)
		}
	}
}

// primeTileReader streams total bytes deterministically at memory-copy speed using a
// prime-length tile (65521 bytes, coprime to 16 KiB and all power-of-2 piece lengths)
// so every 16 KiB leaf block and piece hash is distinct without allocating 256+ MiB RAM.
type primeTileReader struct {
	tile      []byte
	remaining int64
	pos       int64
	eofWithN  bool
}

func newPrimeTileReader(total int64, seed byte, eofWithN bool) *primeTileReader {
	const tileLen = 65521 // largest prime < 64 KiB
	tile := make([]byte, tileLen)
	for i := range tile {
		tile[i] = byte((i*37 + int(seed)*13 + 7) & 0xff)
	}
	return &primeTileReader{
		tile:      tile,
		remaining: total,
		eofWithN:  eofWithN,
	}
}

func (r *primeTileReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	want := len(p)
	if int64(want) > r.remaining {
		want = int(r.remaining)
	}
	written := 0
	tLen := int64(len(r.tile))
	for written < want {
		off := int(r.pos % tLen)
		n := copy(p[written:want], r.tile[off:])
		written += n
		r.pos += int64(n)
	}
	r.remaining -= int64(written)
	if r.remaining == 0 && r.eofWithN {
		return written, io.EOF
	}
	return written, nil
}

// streamingSingleChunkReference computes FileHashResult using MerkleBuilder + v1PieceHasher +
// stdlib crypto/sha256 in a single streaming pass for differential testing of large piece lengths.
func streamingSingleChunkReference(r io.Reader, pieceLength int64, padFinalPiece bool) (FileHashResult, error) {
	mb := NewMerkleBuilder(pieceLength)
	v1 := newV1PieceHasher(pieceLength)
	sha := sha256.New()
	buf := make([]byte, 1<<20)
	var total int64
	for {
		n, err := r.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			total += int64(n)
			_, _ = sha.Write(chunk)
			_, _ = mb.Write(chunk)
			v1.Write(chunk)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return FileHashResult{}, err
		}
	}
	root, layer := mb.Finalize()
	v1Pieces := v1.Finalize(padFinalPiece)
	return FileHashResult{
		SizeBytes:   total,
		SHA256Hex:   hex.EncodeToString(sha.Sum(nil)),
		PiecesRoot:  root,
		PieceLayer:  layer,
		V1PieceSHA1: v1Pieces,
	}, nil
}

func TestStreamHashFileLargePieceLengthsMatchReference(t *testing.T) {
	cases := []struct {
		name     string
		pieceLen int64
		size     int64
		padFinal bool
		eofWithN bool
	}{
		// 32 MiB piece length: exact 16 MiB sub-chunk boundary (< pieceLen), exact piece, and multi-piece.
		{"32MiB/16MiB_subchunk_pad", 32 << 20, 16 << 20, true, false},
		{"32MiB/16MiB_subchunk_eofWithN_nopad", 32 << 20, 16 << 20, false, true},
		{"32MiB/exact_32MiB", 32 << 20, 32 << 20, true, false},
		{"32MiB/multi_32MiB+17000_pad", 32 << 20, (32 << 20) + 17000, true, false},
		{"32MiB/multi_32MiB+17000_nopad", 32 << 20, (32 << 20) + 17000, false, true},
		// 64 MiB piece length: multi-subchunk partial piece and multi-piece > 64 MiB.
		{"64MiB/48MiB+777_pad", 64 << 20, (48 << 20) + 777, true, false},
		{"64MiB/multi_64MiB+17000_pad", 64 << 20, (64 << 20) + 17000, true, false},
		{"64MiB/multi_64MiB+17000_nopad", 64 << 20, (64 << 20) + 17000, false, true},
		// 256 MiB piece length: partial sub-chunks and multi-piece > 256 MiB.
		{"256MiB/32MiB+123_pad", 256 << 20, (32 << 20) + 123, true, false},
		{"256MiB/multi_256MiB+17000_pad", 256 << 20, (256 << 20) + 17000, true, false},
		{"256MiB/multi_256MiB+17000_nopad", 256 << 20, (256 << 20) + 17000, false, true},
	}

	for idx, tc := range cases {
		seed := byte(idx + 1)
		t.Run(tc.name, func(t *testing.T) {
			want, err := streamingSingleChunkReference(newPrimeTileReader(tc.size, seed, tc.eofWithN), tc.pieceLen, tc.padFinal)
			if err != nil {
				t.Fatalf("reference failed: %v", err)
			}
			got, err := StreamHashFile(newPrimeTileReader(tc.size, seed, tc.eofWithN), tc.pieceLen, tc.padFinal)
			if err != nil {
				t.Fatalf("StreamHashFile failed: %v", err)
			}
			assertFileHashResultEqual(t, tc.name, got, want)
		})
	}
}
