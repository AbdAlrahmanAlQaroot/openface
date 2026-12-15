package torrentpack

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"runtime"
	"sync"

	sha256simd "github.com/minio/sha256-simd"
)

// BEP-52 defines a fixed 16 KiB Merkle leaf block size.
const BlockSize = 16384

// MaxPieceLength caps StreamHashFile piece lengths at 256 MiB (Packing Standard v1.1 Section 4)
// to prevent OOM and 32-bit int overflow on hostile inputs.
const MaxPieceLength int64 = 256 << 20

// maxStreamSubChunk caps per-buffer RAM in StreamHashFile to 16 MiB so large piece lengths
// (32/64/128/256 MiB under Packing Standard v1.1) stay bounded at <= 32 MiB per worker
// (at most 2 sub-chunk buffers in flight) while producing bit-identical digests.
const maxStreamSubChunk = 16 << 20

// zeroHash is 32 zero bytes (level-0 BEP-52 padding hash).
var zeroHash [32]byte

// zeroPadBlock is a shared read-only zero buffer for BEP-3 hybrid v1 final-piece padding.
var zeroPadBlock [32 * 1024]byte

// CanonicalPieceLength computes the deterministic piece length per OpenFace Spec v1 Section 3.
func CanonicalPieceLength(totalBytes int64) int64 {
	const (
		MiB = 1024 * 1024
		GiB = 1024 * MiB
	)
	switch {
	case totalBytes <= 64*MiB:
		return 256 * 1024 // 256 KiB
	case totalBytes <= 512*MiB:
		return 1 * MiB
	case totalBytes <= 4*GiB:
		return 4 * MiB
	case totalBytes <= 32*GiB:
		return 8 * MiB
	default:
		return 16 * MiB
	}
}

// FileHashResult holds all cryptographic digests computed in a single streaming pass over a file.
type FileHashResult struct {
	SizeBytes   int64
	SHA256Hex   string
	PiecesRoot  []byte // 32 bytes (nil for empty files)
	PieceLayer  []byte // Concatenated 32-byte piece hashes (only populated when SizeBytes > pieceLength)
	V1PieceSHA1 []byte // Concatenated 20-byte SHA-1 hashes for hybrid v1 alignment
}

// MerkleBuilder computes BEP-52 SHA-256 Merkle root + piece layers using O(numPieces) memory
// by reducing each completed piece down to a single 32-byte hash as bytes stream in.
type MerkleBuilder struct {
	pieceLength    int64
	blocksPerPiece int
	blockBuf       []byte
	blockBufLen    int
	curPieceLeaves [][32]byte
	pieceHashes    [][32]byte
	totalBytes     int64
	h              hash.Hash
}

// NewMerkleBuilder initializes a streaming BEP-52 Merkle tree builder for the given power-of-2 pieceLength.
func NewMerkleBuilder(pieceLength int64) *MerkleBuilder {
	return &MerkleBuilder{
		pieceLength:    pieceLength,
		blocksPerPiece: int(pieceLength / BlockSize),
		blockBuf:       make([]byte, BlockSize),
		h:              sha256simd.New(),
	}
}

func (m *MerkleBuilder) hasher() hash.Hash {
	if m.h == nil {
		m.h = sha256simd.New()
	}
	return m.h
}

// Write feeds bytes into the streaming Merkle builder.
func (m *MerkleBuilder) Write(p []byte) (int, error) {
	h := m.hasher()
	written := len(p)
	m.totalBytes += int64(written)
	for len(p) > 0 {
		space := BlockSize - m.blockBufLen
		n := len(p)
		if n > space {
			n = space
		}
		copy(m.blockBuf[m.blockBufLen:], p[:n])
		m.blockBufLen += n
		p = p[n:]

		if m.blockBufLen == BlockSize {
			leaf := sum256With(h, m.blockBuf)
			m.curPieceLeaves = append(m.curPieceLeaves, leaf)
			m.blockBufLen = 0
			if len(m.curPieceLeaves) == m.blocksPerPiece {
				m.pieceHashes = append(m.pieceHashes, foldBalancedWith(h, m.curPieceLeaves, zeroHash))
				m.curPieceLeaves = m.curPieceLeaves[:0]
			}
		}
	}
	return written, nil
}

// Finalize computes the BEP-52 pieces root and optional piece layer bytes.
// For zero-length files, both return values are nil.
// For files <= pieceLength, pieceLayer is nil (per BEP-52).
func (m *MerkleBuilder) Finalize() (piecesRoot []byte, pieceLayer []byte) {
	if m.totalBytes == 0 {
		return nil, nil
	}
	h := m.hasher()
	if m.blockBufLen > 0 {
		leaf := sum256With(h, m.blockBuf[:m.blockBufLen])
		m.curPieceLeaves = append(m.curPieceLeaves, leaf)
		m.blockBufLen = 0
	}

	// Single-piece file (<= pieceLength): pad leaf layer only to next power of 2 of actual blocks.
	if m.totalBytes <= m.pieceLength {
		if len(m.pieceHashes) == 1 {
			root := m.pieceHashes[0]
			return root[:], nil
		}
		root := foldBalancedWith(h, m.curPieceLeaves, zeroHash)
		return root[:], nil
	}

	// Multi-piece file (> pieceLength): pad the trailing partial piece to blocksPerPiece leaves.
	if len(m.curPieceLeaves) > 0 {
		padded := make([][32]byte, m.blocksPerPiece)
		copy(padded, m.curPieceLeaves)
		// Remaining entries are zeroHash by Go zero-initialization.
		m.pieceHashes = append(m.pieceHashes, foldBalancedWith(h, padded, zeroHash))
		m.curPieceLeaves = nil
	}

	// Emit piece layer (exact concatenation of real piece hashes, excluding virtual padding subtrees).
	pieceLayer = make([]byte, len(m.pieceHashes)*32)
	for i, ph := range m.pieceHashes {
		copy(pieceLayer[i*32:(i+1)*32], ph[:])
	}

	// Compute pad hash at the piece layer level: H_d where 2^d == blocksPerPiece.
	piecePadHash := zeroHash
	for stride := 1; stride < m.blocksPerPiece; stride <<= 1 {
		piecePadHash = hashPairWith(h, piecePadHash, piecePadHash)
	}

	root := foldBalancedWith(h, m.pieceHashes, piecePadHash)
	return root[:], pieceLayer
}

// foldBalanced folds hashes up a binary SHA-256 Merkle tree, padding to the next power of 2
// using padHash at the starting layer (and derived parent pad hashes above).
func foldBalanced(nodes [][32]byte, padHash [32]byte) [32]byte {
	return foldBalancedWith(sha256simd.New(), nodes, padHash)
}

func foldBalancedWith(h hash.Hash, nodes [][32]byte, padHash [32]byte) [32]byte {
	if len(nodes) == 0 {
		return padHash
	}
	if len(nodes) == 1 {
		return nodes[0]
	}
	target := nextPow2(len(nodes))
	layer := make([][32]byte, target)
	copy(layer, nodes)
	for i := len(nodes); i < target; i++ {
		layer[i] = padHash
	}
	for len(layer) > 1 {
		half := len(layer) / 2
		for i := 0; i < half; i++ {
			layer[i] = hashPairWith(h, layer[2*i], layer[2*i+1])
		}
		layer = layer[:half]
	}
	return layer[0]
}

func sum256With(h hash.Hash, data []byte) [32]byte {
	h.Reset()
	_, _ = h.Write(data)
	var out [32]byte
	h.Sum(out[:0])
	return out
}

func hashPair(left, right [32]byte) [32]byte {
	return hashPairWith(sha256simd.New(), left, right)
}

func hashPairWith(h hash.Hash, left, right [32]byte) [32]byte {
	var combined [64]byte
	copy(combined[:32], left[:])
	copy(combined[32:], right[:])
	h.Reset()
	_, _ = h.Write(combined[:])
	var out [32]byte
	h.Sum(out[:0])
	return out
}

func nextPow2(n int) int {
	if n <= 1 {
		return 1
	}
	p := 1
	for p < n {
		p <<= 1
	}
	return p
}

func hashLeafRange(h hash.Hash, data []byte, leaves [][32]byte, lo, hi int) {
	for b := lo; b < hi; b++ {
		start := b * BlockSize
		end := start + BlockSize
		if end > len(data) {
			end = len(data)
		}
		leaves[b] = sum256With(h, data[start:end])
	}
}

func readPiece(r io.Reader, buf []byte, pieceLen int) ([]byte, int, bool, error) {
	const initCap = 64 * 1024
	if cap(buf) == 0 {
		sz := initCap
		if pieceLen < sz {
			sz = pieceLen
		}
		buf = make([]byte, sz)
	} else {
		buf = buf[:cap(buf)]
	}
	total := 0
	for total < pieceLen {
		if total == len(buf) {
			nextLen := len(buf) * 2
			if nextLen > pieceLen {
				nextLen = pieceLen
			}
			grown := make([]byte, nextLen)
			copy(grown, buf[:total])
			buf = grown
		}
		end := len(buf)
		if end > pieceLen {
			end = pieceLen
		}
		n, err := r.Read(buf[total:end])
		total += n
		if err == io.EOF {
			return buf, total, true, nil
		}
		if err != nil {
			return buf, total, false, err
		}
	}
	return buf, total, false, nil
}

type subChunkJob struct {
	data []byte
	buf  []byte
}

// StreamHashFile reads r completely once using a strictly bounded double-buffer pool
// (at most 2 sub-chunk buffers of <= 16 MiB in flight per file, i.e. <= 32 MiB RAM even for
// 256 MiB pieces) and computes in parallel:
// - full-file SHA-256 (sha256-simd)
// - BEP-52 SHA-256 Merkle pieces root + piece layer (parallel 16 KiB leaf hashing)
// - BEP-3 hybrid v1 piece SHA-1 hashes (zero-padded to pieceLength if padFinalPiece is true).
func StreamHashFile(r io.Reader, pieceLength int64, padFinalPiece bool) (FileHashResult, error) {
	if pieceLength < BlockSize || pieceLength > MaxPieceLength || (pieceLength&(pieceLength-1)) != 0 {
		return FileHashResult{}, fmt.Errorf("torrentpack: piece length %d must be a power of 2 in [%d, %d]", pieceLength, BlockSize, MaxPieceLength)
	}
	pieceLen := int(pieceLength)
	blocksPerPiece := pieceLen / BlockSize
	subChunkSize := pieceLen
	if subChunkSize > maxStreamSubChunk {
		subChunkSize = maxStreamSubChunk
	}

	fileSHA := sha256simd.New()
	merkleH := sha256simd.New()
	v1H := sha1.New()

	leafWorkers := runtime.GOMAXPROCS(0)
	if leafWorkers > 4 {
		leafWorkers = 4
	}
	if leafWorkers < 1 {
		leafWorkers = 1
	}

	// Strictly bounded pool of at most 2 sub-chunk buffers in flight (<= 32 MiB total):
	// 1 buffer being read from r while 1 previous sub-chunk buffer is being hashed.
	freeBufs := make(chan []byte, 2)
	freeBufs <- nil
	freeBufs <- nil

	chunkCh := make(chan subChunkJob, 1)

	var pieceHashes [][32]byte
	var v1Pieces []byte
	leavesBuf := make([][32]byte, blocksPerPiece)

	var consumerWg sync.WaitGroup
	consumerWg.Add(1)
	go func() {
		defer consumerWg.Done()
		curPieceIdx := 0
		curPieceBytes := 0

		for job := range chunkCh {
			data := job.data
			baseBlock := curPieceBytes / BlockSize
			subBlocks := (len(data) + BlockSize - 1) / BlockSize
			isPieceStart := curPieceBytes == 0

			var pwg sync.WaitGroup
			pwg.Add(2)

			// Concurrent full-file SHA-256 (sub-chunks arrive strictly in order).
			go func() {
				defer pwg.Done()
				_, _ = fileSHA.Write(data)
			}()

			// Concurrent BEP-3 hybrid v1 piece SHA-1 streaming across sub-chunks of the current piece.
			go func() {
				defer pwg.Done()
				if isPieceStart {
					v1H.Reset()
				}
				_, _ = v1H.Write(data)
			}()

			// Parallel per-sub-chunk 16 KiB BEP-52 Merkle leaf hashing.
			leaves := leavesBuf[baseBlock : baseBlock+subBlocks]
			if subBlocks < 4 || leafWorkers == 1 {
				hashLeafRange(merkleH, data, leaves, 0, subBlocks)
			} else {
				workers := leafWorkers
				if workers > subBlocks {
					workers = subBlocks
				}
				blocksPerWorker := (subBlocks + workers - 1) / workers
				var lwg sync.WaitGroup
				for w := 1; w < workers; w++ {
					lo := w * blocksPerWorker
					if lo >= subBlocks {
						break
					}
					hi := lo + blocksPerWorker
					if hi > subBlocks {
						hi = subBlocks
					}
					lwg.Add(1)
					go func(lo, hi int) {
						defer lwg.Done()
						hashLeafRange(sha256simd.New(), data, leaves, lo, hi)
					}(lo, hi)
				}
				hi0 := blocksPerWorker
				if hi0 > subBlocks {
					hi0 = subBlocks
				}
				hashLeafRange(merkleH, data, leaves, 0, hi0)
				lwg.Wait()
			}

			pwg.Wait()
			curPieceBytes += len(data)

			// Return buffer to the bounded 2-slot pool for reuse.
			freeBufs <- job.buf

			if curPieceBytes == pieceLen {
				var v1Sum [sha1.Size]byte
				v1H.Sum(v1Sum[:0])
				v1Pieces = append(v1Pieces, v1Sum[:]...)
				pieceHashes = append(pieceHashes, foldBalancedWith(merkleH, leavesBuf[:blocksPerPiece], zeroHash))
				curPieceBytes = 0
				curPieceIdx++
			}
		}

		// Finalize any trailing partial piece (0 < curPieceBytes < pieceLen).
		if curPieceBytes > 0 {
			if padFinalPiece {
				pad := pieceLen - curPieceBytes
				for pad > 0 {
					n := pad
					if n > len(zeroPadBlock) {
						n = len(zeroPadBlock)
					}
					_, _ = v1H.Write(zeroPadBlock[:n])
					pad -= n
				}
			}
			var v1Sum [sha1.Size]byte
			v1H.Sum(v1Sum[:0])
			v1Pieces = append(v1Pieces, v1Sum[:]...)

			numBlocks := (curPieceBytes + BlockSize - 1) / BlockSize
			var pieceHash [32]byte
			if curPieceIdx > 0 {
				// Multi-piece file (> pieceLength): pad trailing partial piece to blocksPerPiece leaves.
				clear(leavesBuf[numBlocks:blocksPerPiece])
				pieceHash = foldBalancedWith(merkleH, leavesBuf[:blocksPerPiece], zeroHash)
			} else {
				// Single-piece file (<= pieceLength): pad leaf layer only to next power of 2 of actual blocks.
				pieceHash = foldBalancedWith(merkleH, leavesBuf[:numBlocks], zeroHash)
			}
			pieceHashes = append(pieceHashes, pieceHash)
		}
	}()

	var total int64
	var readErr error
	for {
		buf := <-freeBufs
		var n int
		var eof bool
		buf, n, eof, readErr = readPiece(r, buf, subChunkSize)
		if readErr != nil {
			freeBufs <- buf
			break
		}
		if n > 0 {
			total += int64(n)
			chunkCh <- subChunkJob{
				data: buf[:n],
				buf:  buf,
			}
		} else {
			freeBufs <- buf
		}
		if eof {
			break
		}
	}

	close(chunkCh)
	consumerWg.Wait()

	if readErr != nil {
		return FileHashResult{}, readErr
	}

	var root, layer []byte
	if total > 0 {
		if len(pieceHashes) == 1 {
			r := pieceHashes[0]
			root = r[:]
		} else {
			layer = make([]byte, len(pieceHashes)*32)
			for i, ph := range pieceHashes {
				copy(layer[i*32:(i+1)*32], ph[:])
			}
			piecePadHash := zeroHash
			for stride := 1; stride < blocksPerPiece; stride <<= 1 {
				piecePadHash = hashPairWith(merkleH, piecePadHash, piecePadHash)
			}
			r := foldBalancedWith(merkleH, pieceHashes, piecePadHash)
			root = r[:]
		}
	}

	return FileHashResult{
		SizeBytes:   total,
		SHA256Hex:   hex.EncodeToString(fileSHA.Sum(nil)),
		PiecesRoot:  root,
		PieceLayer:  layer,
		V1PieceSHA1: v1Pieces,
	}, nil
}
