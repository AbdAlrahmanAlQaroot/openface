package tracker

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBEP15ConnectAndScrapeCodec(t *testing.T) {
	tx := uint32(0x12345678)
	connReq := BuildConnectRequest(tx)
	if len(connReq) != 16 {
		t.Fatalf("expected 16-byte connect request, got %d", len(connReq))
	}

	// Build mock connect response
	connResp := make([]byte, 16)
	binary.BigEndian.PutUint32(connResp[0:4], actionConnect)
	binary.BigEndian.PutUint32(connResp[4:8], tx)
	binary.BigEndian.PutUint64(connResp[8:16], 0xdeadbeefcafebabe)
	connID, err := ParseConnectResponse(connResp, tx)
	if err != nil || connID != 0xdeadbeefcafebabe {
		t.Fatalf("ParseConnectResponse failed: id=%x err=%v", connID, err)
	}

	hashes := []string{
		strings.Repeat("a", 40),
		strings.Repeat("b", 40),
	}
	scrapeReq, err := BuildScrapeRequest(connID, tx+1, hashes)
	if err != nil || len(scrapeReq) != 16+40 {
		t.Fatalf("BuildScrapeRequest failed: len=%d err=%v", len(scrapeReq), err)
	}

	scrapeResp := make([]byte, 8+24)
	binary.BigEndian.PutUint32(scrapeResp[0:4], actionScrape)
	binary.BigEndian.PutUint32(scrapeResp[4:8], tx+1)
	// Hash 0: 42 seeders, 900 completed, 7 leechers
	binary.BigEndian.PutUint32(scrapeResp[8:12], 42)
	binary.BigEndian.PutUint32(scrapeResp[12:16], 900)
	binary.BigEndian.PutUint32(scrapeResp[16:20], 7)
	// Hash 1: 2 seeders, 5 completed, 1 leecher
	binary.BigEndian.PutUint32(scrapeResp[20:24], 2)
	binary.BigEndian.PutUint32(scrapeResp[24:28], 5)
	binary.BigEndian.PutUint32(scrapeResp[28:32], 1)

	results, err := ParseScrapeResponse(scrapeResp, tx+1, hashes, "udp://tracker.opentrackr.org:1337/announce")
	if err != nil {
		t.Fatalf("ParseScrapeResponse failed: %v", err)
	}
	if len(results) != 2 || results[0].Seeders != 42 || results[1].Seeders != 2 {
		t.Fatalf("unexpected scrape results: %+v", results)
	}
}

func TestScrapeAllUDPReusesConnectionIDAndCircuitBreaksDeadTracker(t *testing.T) {
	// Generate 200 unique valid 40-char infohashes (4 MTU-safe batches: 60 + 60 + 60 + 20) + duplicates.
	hashes := make([]string, 0, 205)
	for i := 0; i < 200; i++ {
		hashes = append(hashes, fmt.Sprintf("%040x", i+1))
	}
	hashes = append(hashes, hashes[0], hashes[1], "not-a-hash")

	var connects atomic.Int32
	var scrapes atomic.Int32
	var deadAttempts atomic.Int32

	mockDial := func(ctx context.Context, host string) (net.Conn, error) {
		c1, c2 := net.Pipe()
		if strings.HasPrefix(host, "dead.") {
			go func() {
				defer c2.Close()
				buf := make([]byte, 2048)
				for {
					if _, err := c2.Read(buf); err != nil {
						return
					}
					deadAttempts.Add(1)
					// Never respond so read deadline trips the circuit breaker.
				}
			}()
			return c1, nil
		}
		// Healthy BEP-15 mock tracker on in-memory pipe.
		go func() {
			defer c2.Close()
			buf := make([]byte, 2048)
			for {
				n, err := c2.Read(buf)
				if err != nil {
					return
				}
				if n < 16 {
					continue
				}
				action := binary.BigEndian.Uint32(buf[8:12])
				txID := binary.BigEndian.Uint32(buf[12:16])
				if action == actionConnect {
					connects.Add(1)
					resp := make([]byte, 16)
					binary.BigEndian.PutUint32(resp[0:4], actionConnect)
					binary.BigEndian.PutUint32(resp[4:8], txID)
					binary.BigEndian.PutUint64(resp[8:16], 0x1122334455667788)
					_, _ = c2.Write(resp)
				} else if action == actionScrape {
					scrapes.Add(1)
					count := (n - 16) / 20
					resp := make([]byte, 8+12*count)
					binary.BigEndian.PutUint32(resp[0:4], actionScrape)
					binary.BigEndian.PutUint32(resp[4:8], txID)
					for j := 0; j < count; j++ {
						off := 8 + j*12
						binary.BigEndian.PutUint32(resp[off:off+4], 7)
						binary.BigEndian.PutUint32(resp[off+4:off+8], 100)
						binary.BigEndian.PutUint32(resp[off+8:off+12], 3)
					}
					_, _ = c2.Write(resp)
				}
			}
		}()
		return c1, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	merged, responded := scrapeAllUDPWith(ctx,
		[]string{"udp://healthy.local:6969/announce", "udp://dead.local:6969/announce"},
		hashes, mockDial, 40*time.Millisecond)

	if len(merged) != 200 {
		t.Fatalf("expected 200 merged results, got %d", len(merged))
	}
	if len(responded) != 1 || responded[0] != "udp://healthy.local:6969/announce" {
		t.Fatalf("expected only healthy tracker in responded, got %v", responded)
	}
	if connects.Load() != 1 {
		t.Fatalf("expected exactly 1 BEP-15 connect handshake reused across batches, got %d", connects.Load())
	}
	if scrapes.Load() != 4 {
		t.Fatalf("expected exactly 4 MTU-safe scrape batches (60+60+60+20), got %d", scrapes.Load())
	}
	if deadAttempts.Load() > maxConsecutiveFailures {
		t.Fatalf("dead tracker circuit breaker did not trip: got %d attempts, want <= %d", deadAttempts.Load(), maxConsecutiveFailures)
	}
	if r := merged[hashes[0]]; r.Seeders != 7 || r.Leechers != 3 {
		t.Fatalf("unexpected counts for hash 0: %+v", r)
	}
}

func TestScrapeHardeningStrayTxActionErrorAndClamping(t *testing.T) {
	ih := strings.Repeat("c", 40)
	var connects atomic.Int32
	var scrapeCalls atomic.Int32

	mockDial := func(ctx context.Context, host string) (net.Conn, error) {
		c1, c2 := net.Pipe()
		go func() {
			defer c2.Close()
			buf := make([]byte, 2048)
			for {
				n, err := c2.Read(buf)
				if err != nil {
					return
				}
				if n < 16 {
					continue
				}
				action := binary.BigEndian.Uint32(buf[8:12])
				txID := binary.BigEndian.Uint32(buf[12:16])
				if action == actionConnect {
					connects.Add(1)
					// Inject a stray packet with wrong txID before the real connect reply.
					stray := make([]byte, 16)
					binary.BigEndian.PutUint32(stray[0:4], actionConnect)
					binary.BigEndian.PutUint32(stray[4:8], txID^0xdeadbeef)
					_, _ = c2.Write(stray)

					resp := make([]byte, 16)
					binary.BigEndian.PutUint32(resp[0:4], actionConnect)
					binary.BigEndian.PutUint32(resp[4:8], txID)
					binary.BigEndian.PutUint64(resp[8:16], 0x5566778899aabbcc)
					_, _ = c2.Write(resp)
				} else if action == actionScrape {
					callNum := scrapeCalls.Add(1)
					if callNum == 1 {
						// First scrape fails with BEP-15 actionError (e.g. expired connection_id) -> must reconnect & retry.
						errPkt := make([]byte, 8+len("connection_id expired"))
						binary.BigEndian.PutUint32(errPkt[0:4], actionError)
						binary.BigEndian.PutUint32(errPkt[4:8], txID)
						copy(errPkt[8:], "connection_id expired")
						_, _ = c2.Write(errPkt)
						continue
					}
					// Second scrape returns absurd 0x7fffffff counts -> must clamp to maxPlausibleTrackerCount.
					resp := make([]byte, 8+12)
					binary.BigEndian.PutUint32(resp[0:4], actionScrape)
					binary.BigEndian.PutUint32(resp[4:8], txID)
					binary.BigEndian.PutUint32(resp[8:12], 0x7fffffff)
					binary.BigEndian.PutUint32(resp[12:16], 0xffffffff)
					binary.BigEndian.PutUint32(resp[16:20], 0x7fffffff)
					_, _ = c2.Write(resp)
				}
			}
		}()
		return c1, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Duplicate tracker URLs must be deduplicated.
	merged, responded := scrapeAllUDPWith(ctx,
		[]string{"udp://retry.local:6969/announce", "UDP://retry.local:6969/announce"},
		[]string{ih}, mockDial, 200*time.Millisecond)

	if len(responded) != 1 {
		t.Fatalf("expected 1 deduplicated responsive tracker, got %v", responded)
	}
	if connects.Load() != 2 {
		t.Fatalf("expected 2 connects (initial + reconnect after actionError), got %d", connects.Load())
	}
	if scrapeCalls.Load() != 2 {
		t.Fatalf("expected 2 scrape attempts (error + retry), got %d", scrapeCalls.Load())
	}
	res, ok := merged[ih]
	if !ok {
		t.Fatalf("expected scrape result for %s", ih)
	}
	if res.Seeders != maxPlausibleTrackerCount || res.Completed != maxPlausibleTrackerCount || res.Leechers != maxPlausibleTrackerCount {
		t.Fatalf("expected clamped counts (%d), got %+v", maxPlausibleTrackerCount, res)
	}
}
