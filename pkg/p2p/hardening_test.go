package p2p

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestP2PSeedArchiveSliceExitsOnDropAndClosesOwnedStorage(t *testing.T) {
	dataDir := t.TempDir()
	eng := newLocalTestEngine(t, dataDir)
	defer eng.Close()

	// 1. SeedArchiveSlice goroutine exits cleanly when a magnet-only torrent is dropped before GotInfo.
	before := runtime.NumGoroutine()
	magnet := "magnet:?xt=urn:btih:" + strings.Repeat("a", 40) + "&dn=leak-test"
	tor, err := eng.SeedArchiveSlice(nil, magnet, map[string]bool{"weights.safetensors": true})
	if err != nil {
		t.Fatalf("SeedArchiveSlice(magnet): %v", err)
	}
	if _, ok := eng.DropArchive("", tor.InfoHash().HexString(), ""); !ok {
		t.Fatal("expected DropArchive to match and drop magnet torrent")
	}
	select {
	case <-tor.Closed():
	case <-time.After(2 * time.Second):
		t.Fatal("expected torrent Closed() channel to fire after DropArchive")
	}
	_ = before

	// 2. SeedExistingLocalWith sets UsePartFiles=false unconditionally (corrupt file is NOT renamed
	//    to .part) and DropArchive closes+deletes its per-torrent entry from ownedStorages!
	res, root := stageLocalTorrent(t, dataDir)
	corruptInPlace(t, root, "a.safetensors")

	localTor, err := eng.SeedExistingLocalWith(res.TorrentBytes, SeedLocalOptions{})
	if err != nil {
		t.Fatalf("SeedExistingLocalWith: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "a.safetensors")); err != nil {
		t.Fatalf("UsePartFiles=false violated: staged file missing after failed piece verify: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "a.safetensors.part")); !os.IsNotExist(err) {
		t.Fatalf("UsePartFiles=false violated: unexpected .part file created")
	}

	eng.storageMu.Lock()
	countBefore := len(eng.ownedStorages)
	eng.storageMu.Unlock()
	if countBefore != 1 {
		t.Fatalf("expected 1 tracked ownedStorage entry, got %d", countBefore)
	}

	if _, ok := eng.DropArchive(res.InfoHashV2, localTor.InfoHash().HexString(), res.Name); !ok {
		t.Fatal("expected DropArchive to drop local torrent")
	}
	eng.storageMu.Lock()
	countAfter := len(eng.ownedStorages)
	eng.storageMu.Unlock()
	if countAfter != 0 {
		t.Fatalf("expected ownedStorages to be empty after DropArchive, got %d", countAfter)
	}
}

func TestP2PBlocksCGNATIPs(t *testing.T) {
	for _, blocked := range []string{"100.64.0.1", "100.100.100.100", "100.127.255.254", "::ffff:100.64.0.1"} {
		if !isPrivateOrReservedIP(net.ParseIP(blocked)) {
			t.Fatalf("expected CGNAT IP %s blocked", blocked)
		}
	}
	for _, allowed := range []string{"100.63.255.254", "100.128.0.1", "1.1.1.1"} {
		if isPrivateOrReservedIP(net.ParseIP(allowed)) {
			t.Fatalf("expected public IP %s allowed", allowed)
		}
	}
	if isSafePublicWebSeed("https://100.64.0.5/ws/") {
		t.Fatal("expected CGNAT WebSeed URL to be rejected")
	}
	if isSafePublicTracker("udp://100.64.0.5:6969/announce") {
		t.Fatal("expected CGNAT tracker URL to be rejected")
	}
}
