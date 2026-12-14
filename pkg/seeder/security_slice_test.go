package seeder

import (
	"context"
	"encoding/hex"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
	"github.com/openface-ai/openface/pkg/manifest"
)

// M-1: entrySlices must derive sizes and file ranges strictly from signed Manifest.Files,
// ignoring hostile SliceHealth FileStart/FileEnd/SizeBytes/tiny SliceSizeBytes, and
// tryAdoptEntry must reject unsigned manifests before budget or slice work.
func TestSeederIgnoresHostileGatewaySliceMetadataAndRejectsUnsigned(t *testing.T) {
	pub, priv, err := manifest.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}

	files := []manifest.FileEntry{
		{Path: "shard-0001.safetensors", SizeBytes: 64 << 30},
		{Path: "shard-0002.safetensors", SizeBytes: 64 << 30},
	}
	m := manifest.Manifest{
		SchemaVersion:  manifest.SchemaVersion,
		RepoID:         "Qwen/HostileSlices",
		RepoType:       "model",
		Revision:       "rev1",
		TotalSizeBytes: 128 << 30,
		InfoHashV2:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		Files:          files,
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
	}
	if err := m.Sign("trusted", priv); err != nil {
		t.Fatal(err)
	}

	// Hostile SliceHealth tries both MaxInt64 slice collapse AND tiny SizeBytes=1 budget spoof.
	entry := catalog.Entry{
		Manifest:       m,
		HasTorrentBlob: true,
		SliceHealth: &catalog.SliceHealth{
			SliceSizeBytes: math.MaxInt64,
			Slices: []catalog.SliceSpec{
				{SliceID: "s00", FileStart: -1, FileEnd: 999, SizeBytes: 1, SeederCount: 2},
			},
		},
	}

	got := entrySlices(entry)
	if len(got) != 2 {
		t.Fatalf("expected 2 canonical slices (ignoring hostile MaxInt64 SliceSizeBytes), got %d", len(got))
	}
	var sumBytes int64
	for _, sl := range got {
		if sl.FileStart < 0 || sl.FileEnd > len(files) {
			t.Fatalf("SECURITY: hostile slice bounds leaked: %+v", sl)
		}
		if sl.SizeBytes != (64 << 30) {
			t.Fatalf("SECURITY: hostile SizeBytes leaked into slice budget: %+v", sl)
		}
		sumBytes += sl.SizeBytes
	}
	if sumBytes != 128<<30 {
		t.Fatalf("expected recomputed slice sizes to total 128 GiB, got %d", sumBytes)
	}
	if got[0].SeederCount != 2 {
		t.Fatalf("expected live SeederCount=2 merged by slice ID, got %d", got[0].SeederCount)
	}

	// SliceFilePathSet must never panic on malformed negative/inverted indices.
	badSpecs := []catalog.SliceSpec{
		{SliceID: "s00", FileStart: -1, FileEnd: 2},
		{SliceID: "s01", FileStart: 5, FileEnd: 2},
	}
	paths := catalog.SliceFilePathSet(files, badSpecs, []string{"s00", "s01"})
	if len(paths) != 0 {
		t.Fatalf("expected empty path set for out-of-bounds slices, got %+v", paths)
	}

	// tryAdoptEntry must reject unsigned manifests up front (even in DryRun).
	d, err := NewDaemon(Config{
		CatalogAPI:       "http://127.0.0.1:9999",
		DataDir:          t.TempDir(),
		StorageBudget:    100 << 30,
		TrustedWitnesses: map[string]bool{hex.EncodeToString(pub): true},
		DryRun:           true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	unsigned := entry
	unsigned.Manifest.Attestations = nil
	if d.tryAdoptEntry(context.Background(), unsigned) {
		t.Fatal("SECURITY: tryAdoptEntry accepted unsigned manifest")
	}
	if d.usedBytes != 0 || len(d.adopted) != 0 {
		t.Fatalf("SECURITY: unsigned manifest consumed budget/adopted state: used=%d adopted=%d", d.usedBytes, len(d.adopted))
	}

	// L-1 client parity: bogus earlier attestation under trusted key must NOT shadow valid later signature.
	shadowed := entry
	shadowed.Manifest.Attestations = []manifest.Attestation{
		{WitnessID: "bogus", PublicKeyHex: hex.EncodeToString(pub), SignatureHex: strings.Repeat("00", 64)},
		m.Attestations[0],
	}
	if err := d.verifyEntryWitness(shadowed); err != nil {
		t.Fatalf("L-1 regression: verifyEntryWitness rejected manifest with bogus+valid attestations: %v", err)
	}
}
