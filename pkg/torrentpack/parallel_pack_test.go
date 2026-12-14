package torrentpack

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"time"
)

func TestPackStreamParallelMatchesSequentialByteForByte(t *testing.T) {
	fixedTime := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	makeSpecs := func() []FileSpec {
		files := []struct {
			path string
			data []byte
		}{
			{"README.md", []byte("# OpenFace parallel packing test\n")},
			{"empty.txt", nil},
			{"20231101.be-x-old/part.bin", bytes.Repeat([]byte("A"), 300*1024+17)},
			{"20231101.be/part.bin", bytes.Repeat([]byte("B"), 512*1024+9)},
			{"model-00001-of-00004.safetensors", bytes.Repeat([]byte{0x11, 0x22, 0x33}, 120*1024)},
			{"model-00002-of-00004.safetensors", bytes.Repeat([]byte{0x44, 0x55, 0x66}, 140*1024)},
			{"model-00003-of-00004.safetensors", bytes.Repeat([]byte{0x77, 0x88, 0x99}, 160*1024)},
			{"model-00004-of-00004.safetensors", bytes.Repeat([]byte{0xaa, 0xbb, 0xcc}, 95*1024+3)},
		}
		specs := make([]FileSpec, 0, len(files))
		for _, f := range files {
			payload := f.data
			specs = append(specs, FileSpec{
				RelPath: f.path,
				Size:    int64(len(payload)),
				CacheID: "id:" + f.path,
				Open: func() (io.ReadCloser, error) {
					return io.NopCloser(bytes.NewReader(payload)), nil
				},
			})
		}
		return specs
	}

	seq, err := PackStream(makeSpecs(), PackOptions{
		Name:        "org--parallel-test@rev1",
		CreatedAt:   fixedTime,
		Concurrency: 1,
	})
	if err != nil {
		t.Fatalf("sequential PackStream failed: %v", err)
	}

	cache, err := NewDirHashCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, conc := range []int{2, 4, 8} {
		par, err := PackStream(makeSpecs(), PackOptions{
			Name:        "org--parallel-test@rev1",
			CreatedAt:   fixedTime,
			Concurrency: conc,
			HashCache:   cache,
		})
		if err != nil {
			t.Fatalf("parallel (conc=%d) PackStream failed: %v", conc, err)
		}
		if par.InfoHashV1 != seq.InfoHashV1 || par.InfoHashV2 != seq.InfoHashV2 {
			t.Fatalf("conc=%d infohash mismatch: got v1=%s v2=%s want v1=%s v2=%s",
				conc, par.InfoHashV1, par.InfoHashV2, seq.InfoHashV1, seq.InfoHashV2)
		}
		if !bytes.Equal(par.TorrentBytes, seq.TorrentBytes) {
			t.Fatalf("conc=%d torrent bytes differ from sequential output", conc)
		}
		if conc > 2 && par.ReusedFiles != len(seq.Files) {
			t.Fatalf("conc=%d expected all %d files reused from DirHashCache, got %d", conc, len(seq.Files), par.ReusedFiles)
		}
	}

	// Verify fail-fast error propagation in parallel mode.
	boom := errors.New("simulated shard read error")
	badSpecs := makeSpecs()
	badSpecs[2].Open = func() (io.ReadCloser, error) { return nil, boom }
	if _, err := PackStream(badSpecs, PackOptions{Name: "err-test", Concurrency: 4}); err == nil {
		t.Fatal("expected parallel PackStream to return error when a shard Open fails")
	}
}
