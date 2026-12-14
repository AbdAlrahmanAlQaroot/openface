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
	for _, badPieceLen := range []int64{128 << 20, 1 << 31, 1 << 40, 1 << 60} {
		if _, err := StreamHashFile(bytes.NewReader([]byte("x")), badPieceLen, false); err == nil {
			t.Fatalf("expected StreamHashFile to reject oversized pieceLength=%d (> 64 MiB)", badPieceLen)
		}
	}
	// 64 MiB (MaxPieceLength) is still accepted cleanly.
	res, err := StreamHashFile(bytes.NewReader([]byte("ok")), MaxPieceLength, false)
	if err != nil || res.SizeBytes != 2 {
		t.Fatalf("expected MaxPieceLength (%d) to succeed on small reader, got res=%+v err=%v", MaxPieceLength, res, err)
	}
}
