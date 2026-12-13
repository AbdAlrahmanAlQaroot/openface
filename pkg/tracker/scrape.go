// Package tracker implements native BEP-15 UDP BitTorrent tracker scraping so
// openface-api can measure real global swarm seeder & leecher counts across public trackers.
package tracker

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	udpProtocolID uint64 = 0x41727101980
	actionConnect uint32 = 0
	actionScrape  uint32 = 2
	actionError   uint32 = 3

	// MaxScrapeBatch is the BEP-15 UDP protocol maximum of 74 20-byte infohashes per scrape packet.
	MaxScrapeBatch = 74
	// mtuSafeScrapeBatch caps outbound batch scrape requests at 60 hashes (1,216 B payload,
	// 1,244 B IPv4 / 1,264 B IPv6) so packets stay strictly below the 1,280-byte IPv6 minimum MTU.
	mtuSafeScrapeBatch = 60
	// connIDTTL reuses a BEP-15 connection_id safely within its 60-second protocol lifetime.
	connIDTTL = 55 * time.Second
	// maxConsecutiveFailures trips the per-tracker circuit breaker to avoid stalling on dead trackers.
	maxConsecutiveFailures = 2
	// maxPlausibleTrackerCount clamps untrusted uint32 tracker counts to defend against 32-bit
	// signed overflow and rogue tracker count inflation (e.g. 0x7fffffff).
	maxPlausibleTrackerCount = 1_000_000
	maxStrayUDPReads         = 16
)

// ScrapeResult holds live swarm counts returned by a BitTorrent tracker for an infohash.
type ScrapeResult struct {
	InfoHashV1 string `json:"infohash_v1"`
	Seeders    int    `json:"seeders"`
	Completed  int    `json:"completed"`
	Leechers   int    `json:"leechers"`
	Tracker    string `json:"tracker"`
}

// BuildConnectRequest builds a 16-byte BEP-15 UDP connect packet.
func BuildConnectRequest(txID uint32) []byte {
	buf := make([]byte, 16)
	binary.BigEndian.PutUint64(buf[0:8], udpProtocolID)
	binary.BigEndian.PutUint32(buf[8:12], actionConnect)
	binary.BigEndian.PutUint32(buf[12:16], txID)
	return buf
}

// ParseConnectResponse validates a 16-byte BEP-15 connect response and returns the connection ID.
func ParseConnectResponse(resp []byte, expectedTxID uint32) (uint64, error) {
	if len(resp) < 16 {
		return 0, fmt.Errorf("tracker: connect response too short (%d bytes)", len(resp))
	}
	act := binary.BigEndian.Uint32(resp[0:4])
	txID := binary.BigEndian.Uint32(resp[4:8])
	if act != actionConnect || txID != expectedTxID {
		return 0, fmt.Errorf("tracker: invalid connect response (action=%d tx=%d)", act, txID)
	}
	return binary.BigEndian.Uint64(resp[8:16]), nil
}

// BuildScrapeRequest builds a BEP-15 UDP scrape request for up to 74 20-byte infohashes.
func BuildScrapeRequest(connID uint64, txID uint32, infoHashesV1 []string) ([]byte, error) {
	if len(infoHashesV1) == 0 || len(infoHashesV1) > MaxScrapeBatch {
		return nil, errors.New("tracker: scrape supports between 1 and 74 infohashes per packet")
	}
	buf := make([]byte, 16+20*len(infoHashesV1))
	binary.BigEndian.PutUint64(buf[0:8], connID)
	binary.BigEndian.PutUint32(buf[8:12], actionScrape)
	binary.BigEndian.PutUint32(buf[12:16], txID)
	for i, ih := range infoHashesV1 {
		b, err := hex.DecodeString(ih)
		if err != nil || len(b) != 20 {
			return nil, fmt.Errorf("tracker: invalid 40-char infohash_v1 %q", ih)
		}
		copy(buf[16+i*20:16+(i+1)*20], b)
	}
	return buf, nil
}

func clampTrackerCount(v uint32) int {
	if v > maxPlausibleTrackerCount {
		return maxPlausibleTrackerCount
	}
	return int(v)
}

// ParseScrapeResponse decodes a BEP-15 UDP scrape response into per-infohash Swarm counts.
func ParseScrapeResponse(resp []byte, expectedTxID uint32, infoHashesV1 []string, trackerURL string) ([]ScrapeResult, error) {
	minLen := 8 + 12*len(infoHashesV1)
	if len(resp) < minLen {
		return nil, fmt.Errorf("tracker: scrape response too short (%d < %d)", len(resp), minLen)
	}
	act := binary.BigEndian.Uint32(resp[0:4])
	txID := binary.BigEndian.Uint32(resp[4:8])
	if act != actionScrape || txID != expectedTxID {
		return nil, fmt.Errorf("tracker: invalid scrape response (action=%d tx=%d)", act, txID)
	}
	out := make([]ScrapeResult, len(infoHashesV1))
	for i, ih := range infoHashesV1 {
		off := 8 + i*12
		out[i] = ScrapeResult{
			InfoHashV1: ih,
			Seeders:    clampTrackerCount(binary.BigEndian.Uint32(resp[off : off+4])),
			Completed:  clampTrackerCount(binary.BigEndian.Uint32(resp[off+4 : off+8])),
			Leechers:   clampTrackerCount(binary.BigEndian.Uint32(resp[off+8 : off+12])),
			Tracker:    trackerURL,
		}
	}
	return out, nil
}

// ScrapeUDP queries a single batch (1..74 infohashes) on a live BEP-15 UDP tracker.
func ScrapeUDP(ctx context.Context, trackerURL string, infoHashesV1 []string) ([]ScrapeResult, error) {
	if len(infoHashesV1) == 0 || len(infoHashesV1) > MaxScrapeBatch {
		return nil, errors.New("tracker: scrape supports between 1 and 74 infohashes per packet")
	}
	// Preserve strict validation of caller-supplied infohashes (backward-compatible with v0.3.x).
	for _, ih := range infoHashesV1 {
		b, err := hex.DecodeString(ih)
		if err != nil || len(b) != 20 {
			return nil, fmt.Errorf("tracker: invalid 40-char infohash_v1 %q", ih)
		}
	}
	return scrapeTrackerBatchesWith(ctx, trackerURL, infoHashesV1, defaultDialUDP, 6*time.Second, MaxScrapeBatch)
}

// ScrapeTrackerBatches scrapes an arbitrary number of infohashes against a single UDP tracker,
// deduplicating hashes, reusing a single UDP socket and 60s BEP-15 connection_id across
// MTU-safe 60-hash batches, and tripping a circuit breaker after consecutive failures.
func ScrapeTrackerBatches(ctx context.Context, trackerURL string, infoHashesV1 []string) ([]ScrapeResult, error) {
	return scrapeTrackerBatchesWith(ctx, trackerURL, infoHashesV1, defaultDialUDP, 6*time.Second, mtuSafeScrapeBatch)
}

// ScrapeAllUDP scrapes all provided UDP trackers concurrently (one worker goroutine per unique
// tracker, reusing each tracker's BEP-15 connection_id across MTU-safe batches) and returns the
// per-infohash maximum seeder/leecher counts alongside the list of responsive tracker URLs.
func ScrapeAllUDP(ctx context.Context, trackerURLs []string, infoHashesV1 []string) (map[string]ScrapeResult, []string) {
	return scrapeAllUDPWith(ctx, trackerURLs, infoHashesV1, defaultDialUDP, 6*time.Second)
}

type udpDialFunc func(ctx context.Context, host string) (net.Conn, error)

func defaultDialUDP(ctx context.Context, host string) (net.Conn, error) {
	dialer := net.Dialer{Timeout: 5 * time.Second}
	return dialer.DialContext(ctx, "udp", host)
}

func normalizeUniqueInfoHashes(infoHashesV1 []string) []string {
	seen := make(map[string]bool, len(infoHashesV1))
	out := make([]string, 0, len(infoHashesV1))
	for _, raw := range infoHashesV1 {
		h := strings.ToLower(strings.TrimSpace(raw))
		if len(h) != 40 || seen[h] {
			continue
		}
		if _, err := hex.DecodeString(h); err != nil {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}

func scrapeAllUDPWith(ctx context.Context, trackerURLs []string, infoHashesV1 []string, dial udpDialFunc, perOpTimeout time.Duration) (map[string]ScrapeResult, []string) {
	hashes := normalizeUniqueInfoHashes(infoHashesV1)
	if len(hashes) == 0 || len(trackerURLs) == 0 {
		return map[string]ScrapeResult{}, nil
	}

	merged := make(map[string]ScrapeResult, len(hashes))
	var responded []string
	var mu sync.Mutex
	var wg sync.WaitGroup

	seenTrackers := make(map[string]bool, len(trackerURLs))
	for _, rawTr := range trackerURLs {
		tr := strings.TrimSpace(rawTr)
		if tr == "" || seenTrackers[strings.ToLower(tr)] {
			continue
		}
		seenTrackers[strings.ToLower(tr)] = true
		wg.Add(1)
		go func(trackerURL string) {
			defer wg.Done()
			results, err := scrapeTrackerBatchesWith(ctx, trackerURL, hashes, dial, perOpTimeout, mtuSafeScrapeBatch)
			if err != nil && len(results) == 0 {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if len(results) > 0 {
				responded = append(responded, trackerURL)
			}
			for _, res := range results {
				h := strings.ToLower(strings.TrimSpace(res.InfoHashV1))
				cur, ok := merged[h]
				if !ok {
					merged[h] = res
					continue
				}
				if res.Seeders > cur.Seeders {
					cur.Seeders = res.Seeders
				}
				if res.Leechers > cur.Leechers {
					cur.Leechers = res.Leechers
				}
				if res.Completed > cur.Completed {
					cur.Completed = res.Completed
				}
				merged[h] = cur
			}
		}(tr)
	}
	wg.Wait()
	return merged, responded
}

func scrapeTrackerBatchesWith(ctx context.Context, trackerURL string, infoHashesV1 []string, dial udpDialFunc, perOpTimeout time.Duration, batchSize int) ([]ScrapeResult, error) {
	u, err := url.Parse(trackerURL)
	if err != nil || u.Scheme != "udp" || u.Host == "" {
		return nil, fmt.Errorf("tracker: invalid udp tracker URL %q", trackerURL)
	}
	hashes := normalizeUniqueInfoHashes(infoHashesV1)
	if len(hashes) == 0 {
		return nil, nil
	}
	if perOpTimeout <= 0 {
		perOpTimeout = 6 * time.Second
	}
	if batchSize <= 0 || batchSize > MaxScrapeBatch {
		batchSize = mtuSafeScrapeBatch
	}

	conn, err := dial(ctx, u.Host)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	// Unblock any active conn.Read/Write immediately on context cancellation (e.g. graceful shutdown).
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	setOpDeadline := func() {
		deadline := time.Now().Add(perOpTimeout)
		if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
			deadline = d
		}
		_ = conn.SetDeadline(deadline)
	}

	respBuf := make([]byte, 2048)
	// readMatchingTx discards stray/late/spoofed UDP packets with mismatched transaction IDs
	// so a delayed reply from an earlier batch never poisons a reused UDP socket.
	readMatchingTx := func(expectedTx uint32) ([]byte, uint32, error) {
		for reads := 0; reads < maxStrayUDPReads; reads++ {
			n, err := conn.Read(respBuf)
			if err != nil {
				return nil, 0, err
			}
			if n < 8 {
				continue
			}
			act := binary.BigEndian.Uint32(respBuf[0:4])
			tx := binary.BigEndian.Uint32(respBuf[4:8])
			if tx != expectedTx {
				continue
			}
			return respBuf[:n], act, nil
		}
		return nil, 0, fmt.Errorf("tracker: too many mismatched UDP packets on %s", trackerURL)
	}

	var connID uint64
	var connExpiry time.Time

	connect := func() error {
		setOpDeadline()
		tx1 := randUint32()
		if _, err := conn.Write(BuildConnectRequest(tx1)); err != nil {
			return err
		}
		pkt, _, err := readMatchingTx(tx1)
		if err != nil {
			return err
		}
		id, err := ParseConnectResponse(pkt, tx1)
		if err != nil {
			return err
		}
		connID = id
		connExpiry = time.Now().Add(connIDTTL)
		return nil
	}

	var all []ScrapeResult
	var lastErr error
	consecutiveFails := 0

	for i := 0; i < len(hashes); i += batchSize {
		if ctx.Err() != nil {
			lastErr = ctx.Err()
			break
		}
		end := i + batchSize
		if end > len(hashes) {
			end = len(hashes)
		}
		batch := hashes[i:end]

		var batchRes []ScrapeResult
		var batchErr error
		// Allow one automatic reconnect+retry on BEP-15 action==3 (expired connection_id) or transient packet error.
		for attempt := 0; attempt < 2; attempt++ {
			if ctx.Err() != nil {
				batchErr = ctx.Err()
				break
			}
			if connExpiry.IsZero() || time.Now().After(connExpiry) {
				if err := connect(); err != nil {
					batchErr = err
					break
				}
			}
			setOpDeadline()
			tx2 := randUint32()
			scrapeReq, err := BuildScrapeRequest(connID, tx2, batch)
			if err != nil {
				batchErr = err
				break
			}
			if _, err := conn.Write(scrapeReq); err != nil {
				batchErr = err
				connExpiry = time.Time{}
				continue
			}
			pkt, act, err := readMatchingTx(tx2)
			if err != nil {
				batchErr = err
				connExpiry = time.Time{}
				break
			}
			if act == actionError {
				msg := strings.TrimSpace(string(pkt[8:]))
				batchErr = fmt.Errorf("tracker error response: %s", msg)
				connExpiry = time.Time{}
				continue
			}
			res, err := ParseScrapeResponse(pkt, tx2, batch, trackerURL)
			if err != nil {
				batchErr = err
				connExpiry = time.Time{}
				continue
			}
			batchRes = res
			batchErr = nil
			break
		}

		if batchErr != nil {
			lastErr = batchErr
			consecutiveFails++
			if consecutiveFails >= maxConsecutiveFailures {
				break
			}
			continue
		}
		consecutiveFails = 0
		all = append(all, batchRes...)
	}

	if len(all) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return all, nil
}

func randUint32() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:])
}
