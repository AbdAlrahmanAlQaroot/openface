package torrentpack

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/openface-ai/openface/pkg/bencode"
)

type vectorFileSpec struct {
	Path          string  `json:"path"`
	ContentUTF8   *string `json:"content_utf8,omitempty"`
	ContentBase64 *string `json:"content_base64,omitempty"`
	Pattern       *struct {
		Length int `json:"length"`
		Seed   int `json:"seed"`
	} `json:"pattern,omitempty"`
	Repeat *struct {
		UTF8  string `json:"utf8"`
		Count int    `json:"count"`
	} `json:"repeat,omitempty"`
}

type vectorExpectedFile struct {
	Path       string `json:"path"`
	SizeBytes  int64  `json:"size_bytes"`
	SHA256     string `json:"sha256"`
	PiecesRoot string `json:"pieces_root"`
}

type testVectorsDoc struct {
	SpecVersion string `json:"spec_version"`
	Vectors     []struct {
		ID          string           `json:"id"`
		Profile     string           `json:"profile,omitempty"`
		Description string           `json:"description"`
		Name        string           `json:"name"`
		PieceLength int64            `json:"piece_length,omitempty"`
		Files       []vectorFileSpec `json:"files"`
		Expected    struct {
			PieceLength       int64                `json:"piece_length"`
			InfoDictLen       int                  `json:"info_dict_len,omitempty"`
			InfoHashV1        string               `json:"infohash_v1"`
			InfoHashV2        string               `json:"infohash_v2"`
			PieceLayersSHA256 string               `json:"piece_layers_sha256"`
			Files             []vectorExpectedFile `json:"files"`
		} `json:"expected"`
	} `json:"vectors"`
}

func expandVectorBytes(t *testing.T, f vectorFileSpec) []byte {
	t.Helper()
	if f.ContentUTF8 != nil {
		return []byte(*f.ContentUTF8)
	}
	if f.ContentBase64 != nil {
		b, err := base64.StdEncoding.DecodeString(*f.ContentBase64)
		if err != nil {
			t.Fatalf("decode base64 for %s: %v", f.Path, err)
		}
		return b
	}
	if f.Pattern != nil {
		buf := make([]byte, f.Pattern.Length)
		for i := range buf {
			buf[i] = byte((i*31 + f.Pattern.Seed) & 0xff)
		}
		return buf
	}
	if f.Repeat != nil {
		return bytes.Repeat([]byte(f.Repeat.UTF8), f.Repeat.Count)
	}
	t.Fatalf("vector file %s has no content", f.Path)
	return nil
}

func TestSpecNormativeTestVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "spec", "test_vectors.json"))
	if err != nil {
		t.Fatalf("read spec/test_vectors.json: %v", err)
	}
	var doc testVectorsDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal spec/test_vectors.json: %v", err)
	}
	if len(doc.Vectors) == 0 {
		t.Fatal("spec/test_vectors.json contains no vectors")
	}

	for _, vec := range doc.Vectors {
		t.Run(vec.ID, func(t *testing.T) {
			specs := make([]FileSpec, 0, len(vec.Files))
			for _, f := range vec.Files {
				payload := expandVectorBytes(t, f)
				specs = append(specs, FileSpec{
					RelPath: f.Path,
					Size:    int64(len(payload)),
					Open: func() (io.ReadCloser, error) {
						return io.NopCloser(bytes.NewReader(payload)), nil
					},
				})
			}
			res, err := PackStream(specs, PackOptions{
				Name:        vec.Name,
				Profile:     vec.Profile,
				PieceLength: vec.PieceLength,
			})
			if err != nil {
				t.Fatalf("PackStream(%s): %v", vec.ID, err)
			}
			if res.PieceLength != vec.Expected.PieceLength {
				t.Fatalf("piece_length=%d want %d", res.PieceLength, vec.Expected.PieceLength)
			}
			if vec.Expected.InfoDictLen > 0 {
				infoRaw, err := bencode.ExtractInfoRaw(res.TorrentBytes)
				if err != nil {
					t.Fatalf("ExtractInfoRaw(%s): %v", vec.ID, err)
				}
				if len(infoRaw) != vec.Expected.InfoDictLen {
					t.Fatalf("info_dict_len=%d want %d", len(infoRaw), vec.Expected.InfoDictLen)
				}
			}
			if res.InfoHashV1 != vec.Expected.InfoHashV1 {
				t.Fatalf("infohash_v1=%s want %s", res.InfoHashV1, vec.Expected.InfoHashV1)
			}
			if res.InfoHashV2 != vec.Expected.InfoHashV2 {
				t.Fatalf("infohash_v2=%s want %s", res.InfoHashV2, vec.Expected.InfoHashV2)
			}
			if vec.Expected.PieceLayersSHA256 != "" {
				rootAny, err := bencode.Unmarshal(res.TorrentBytes)
				if err != nil {
					t.Fatalf("unmarshal torrent bytes: %v", err)
				}
				rootDict, ok := rootAny.(map[string]any)
				if !ok {
					t.Fatalf("torrent root is not dict")
				}
				pl := rootDict["piece layers"]
				if pl == nil {
					pl = map[string]any{}
				}
				plRaw, err := bencode.Marshal(pl)
				if err != nil {
					t.Fatalf("marshal piece layers: %v", err)
				}
				sum := sha256.Sum256(plRaw)
				gotPL := hex.EncodeToString(sum[:])
				if gotPL != vec.Expected.PieceLayersSHA256 {
					t.Fatalf("piece_layers_sha256=%s want %s", gotPL, vec.Expected.PieceLayersSHA256)
				}
			}
			if len(res.Files) != len(vec.Expected.Files) {
				t.Fatalf("len(files)=%d want %d", len(res.Files), len(vec.Expected.Files))
			}
			for i, got := range res.Files {
				want := vec.Expected.Files[i]
				if got.Path != want.Path || got.SizeBytes != want.SizeBytes || got.SHA256Hex != want.SHA256 || got.PiecesRootHex != want.PiecesRoot {
					t.Fatalf("file[%d] mismatch:\n got=%+v\nwant=%+v", i, got, want)
				}
			}
		})
	}
}
