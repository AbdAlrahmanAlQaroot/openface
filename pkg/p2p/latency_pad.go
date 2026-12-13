package p2p

import (
	"container/heap"
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxAllowedLatencyPad = 5 * time.Second

// ParseLatencyPad parses a human-friendly latency padding specification into [min, max] durations.
// Supported formats:
//   - "", "0", "0ms", "off" -> (0, 0) disabled
//   - "80ms" or "80"        -> (80ms, 80ms)
//   - "50ms-200ms", "50-200", "50-200ms" -> (50ms, 200ms)
func ParseLatencyPad(raw string) (time.Duration, time.Duration, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" || s == "0" || s == "0ms" || s == "off" || s == "none" {
		return 0, 0, nil
	}
	if strings.Contains(s, "-") {
		parts := strings.SplitN(s, "-", 2)
		minD, err := parsePadDuration(parts[0])
		if err != nil {
			return 0, 0, fmt.Errorf("invalid latency-pad min %q: %w", raw, err)
		}
		maxD, err := parsePadDuration(parts[1])
		if err != nil {
			return 0, 0, fmt.Errorf("invalid latency-pad max %q: %w", raw, err)
		}
		if minD < 0 || maxD < 0 || maxD < minD {
			return 0, 0, fmt.Errorf("invalid latency-pad range %q (require 0 <= min <= max)", raw)
		}
		if maxD > maxAllowedLatencyPad {
			return 0, 0, fmt.Errorf("latency-pad max %s exceeds safety limit %s", maxD, maxAllowedLatencyPad)
		}
		return minD, maxD, nil
	}
	d, err := parsePadDuration(s)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid latency-pad %q: %w", raw, err)
	}
	if d < 0 || d > maxAllowedLatencyPad {
		return 0, 0, fmt.Errorf("latency-pad %s out of range (0..%s)", d, maxAllowedLatencyPad)
	}
	return d, d, nil
}

func parsePadDuration(part string) (time.Duration, error) {
	p := strings.TrimSpace(part)
	if p == "" {
		return 0, fmt.Errorf("empty duration")
	}
	if ms, err := strconv.Atoi(p); err == nil {
		return time.Duration(ms) * time.Millisecond, nil
	}
	return time.ParseDuration(p)
}

// cryptoRandDuration returns a cryptographically uniform duration in [minD, maxD].
func cryptoRandDuration(minD, maxD time.Duration) time.Duration {
	if maxD <= minD {
		return minD
	}
	span := uint64(maxD - minD + 1)
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return minD + (maxD-minD)/2
	}
	return minD + time.Duration(binary.LittleEndian.Uint64(b[:])%span)
}

// delayConn wraps a TCP net.Conn with a monotonic FIFO outbound delay line so protocol
// handshakes, piece replies, and keep-alives exhibit a randomized padded RTT while
// preserving strict TCP byte order and pipelined streaming throughput.
type delayConn struct {
	net.Conn
	baseDelay time.Duration
	jitterMax time.Duration

	writeMu   sync.Mutex // serializes Write callers so queue order stays strictly monotonic
	mu        sync.Mutex
	closed    bool
	doneOnce  bool
	writeErr  error
	lastUntil time.Time
	queue     chan delayedFrame
	done      chan struct{}
}

type delayedFrame struct {
	payload   []byte
	deliverAt time.Time
}

func newDelayConn(conn net.Conn, minD, maxD time.Duration) *delayConn {
	base := cryptoRandDuration(minD, maxD)
	jitter := (maxD - minD) / 4
	if jitter > 15*time.Millisecond {
		jitter = 15 * time.Millisecond
	}
	dc := &delayConn{
		Conn:      conn,
		baseDelay: base,
		jitterMax: jitter,
		queue:     make(chan delayedFrame, 256),
		done:      make(chan struct{}),
	}
	go dc.flushLoop()
	return dc
}

func (dc *delayConn) closeDoneLocked() {
	if !dc.doneOnce {
		dc.doneOnce = true
		close(dc.done)
	}
}

func (dc *delayConn) errOrClosed() error {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	if dc.writeErr != nil {
		return dc.writeErr
	}
	return net.ErrClosed
}

func (dc *delayConn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	dc.writeMu.Lock()
	defer dc.writeMu.Unlock()

	dc.mu.Lock()
	if dc.writeErr != nil {
		err := dc.writeErr
		dc.mu.Unlock()
		return 0, err
	}
	if dc.closed {
		dc.mu.Unlock()
		return 0, net.ErrClosed
	}
	now := time.Now()
	d := dc.baseDelay
	if dc.jitterMax > 0 {
		d += cryptoRandDuration(0, dc.jitterMax)
	}
	deliverAt := now.Add(d)
	if deliverAt.Before(dc.lastUntil) {
		deliverAt = dc.lastUntil
	}
	dc.lastUntil = deliverAt
	dc.mu.Unlock()

	cp := make([]byte, len(p))
	copy(cp, p)
	select {
	case <-dc.done:
		return 0, dc.errOrClosed()
	default:
	}
	select {
	case dc.queue <- delayedFrame{payload: cp, deliverAt: deliverAt}:
		return len(p), nil
	case <-dc.done:
		return 0, dc.errOrClosed()
	}
}

func (dc *delayConn) drainQueue() {
	for {
		select {
		case <-dc.queue:
		default:
			return
		}
	}
}

func (dc *delayConn) flushLoop() {
	defer dc.drainQueue()
	for {
		select {
		case <-dc.done:
			return
		case frame := <-dc.queue:
			if wait := time.Until(frame.deliverAt); wait > 0 {
				t := time.NewTimer(wait)
				select {
				case <-t.C:
				case <-dc.done:
					if !t.Stop() {
						select {
						case <-t.C:
						default:
						}
					}
					return
				}
			}
			select {
			case <-dc.done:
				return
			default:
			}
			if _, err := dc.Conn.Write(frame.payload); err != nil {
				dc.mu.Lock()
				dc.writeErr = err
				dc.closed = true
				dc.closeDoneLocked()
				dc.mu.Unlock()
				return
			}
		}
	}
}

func (dc *delayConn) Close() error {
	dc.mu.Lock()
	dc.closed = true
	dc.closeDoneLocked()
	dc.mu.Unlock()
	return dc.Conn.Close()
}

// delayPacketConn wraps a UDP net.PacketConn (used for uTP peer traffic, Mainline DHT,
// and UDP trackers) with a per-peer randomized outbound delay queue so RTT probes against
// DHT/uTP cannot accurately trilaterate node distance.
type delayPacketConn struct {
	net.PacketConn
	minD time.Duration
	maxD time.Duration

	mu        sync.Mutex
	closed    bool
	peerDelay map[string]time.Duration
	queue     chan delayedPacket
	done      chan struct{}
}

type delayedPacket struct {
	payload   []byte
	addr      net.Addr
	deliverAt time.Time
}

type delayedPacketHeap []delayedPacket

func (h delayedPacketHeap) Len() int           { return len(h) }
func (h delayedPacketHeap) Less(i, j int) bool { return h[i].deliverAt.Before(h[j].deliverAt) }
func (h delayedPacketHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *delayedPacketHeap) Push(x any)        { *h = append(*h, x.(delayedPacket)) }
func (h *delayedPacketHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	old[n-1] = delayedPacket{}
	*h = old[:n-1]
	return item
}

const maxPendingDelayPackets = 2048

func newDelayPacketConn(pc net.PacketConn, minD, maxD time.Duration) *delayPacketConn {
	dp := &delayPacketConn{
		PacketConn: pc,
		minD:       minD,
		maxD:       maxD,
		peerDelay:  make(map[string]time.Duration),
		queue:      make(chan delayedPacket, 1024),
		done:       make(chan struct{}),
	}
	go dp.flushLoop()
	return dp
}

func (dp *delayPacketConn) delayForAddr(addr net.Addr) time.Duration {
	key := ""
	if addr != nil {
		key = addr.String()
		if host, _, err := net.SplitHostPort(key); err == nil {
			key = host
		}
	}
	dp.mu.Lock()
	if len(dp.peerDelay) > 8192 {
		// Prevent unbounded map growth under wide DHT scans.
		dp.peerDelay = make(map[string]time.Duration)
	}
	base, ok := dp.peerDelay[key]
	if !ok {
		base = cryptoRandDuration(dp.minD, dp.maxD)
		dp.peerDelay[key] = base
	}
	dp.mu.Unlock()

	jitter := (dp.maxD - dp.minD) / 4
	if jitter > 15*time.Millisecond {
		jitter = 15 * time.Millisecond
	}
	if jitter > 0 {
		return base + cryptoRandDuration(0, jitter)
	}
	return base
}

func (dp *delayPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	dp.mu.Lock()
	if dp.closed {
		dp.mu.Unlock()
		return 0, net.ErrClosed
	}
	dp.mu.Unlock()

	cp := make([]byte, len(p))
	copy(cp, p)
	pkt := delayedPacket{
		payload:   cp,
		addr:      addr,
		deliverAt: time.Now().Add(dp.delayForAddr(addr)),
	}
	select {
	case dp.queue <- pkt:
		return len(p), nil
	case <-dp.done:
		return 0, net.ErrClosed
	default:
		// If the queue is saturated under extreme burst traffic, drop cleanly like UDP rather than deadlocking DHT.
		return len(p), nil
	}
}

func (dp *delayPacketConn) drainQueue() {
	for {
		select {
		case <-dp.queue:
		default:
			return
		}
	}
}

func (dp *delayPacketConn) flushLoop() {
	defer dp.drainQueue()
	var h delayedPacketHeap
	heap.Init(&h)

	for {
		if len(h) == 0 {
			select {
			case <-dp.done:
				return
			case pkt := <-dp.queue:
				heap.Push(&h, pkt)
			}
			continue
		}

		wait := time.Until(h[0].deliverAt)
		if wait <= 0 {
			pkt := heap.Pop(&h).(delayedPacket)
			select {
			case <-dp.done:
				return
			default:
			}
			_, _ = dp.PacketConn.WriteTo(pkt.payload, pkt.addr)
			continue
		}

		t := time.NewTimer(wait)
		select {
		case <-dp.done:
			if !t.Stop() {
				select {
				case <-t.C:
				default:
				}
			}
			return
		case pkt := <-dp.queue:
			if !t.Stop() {
				select {
				case <-t.C:
				default:
				}
			}
			if len(h) < maxPendingDelayPackets {
				heap.Push(&h, pkt)
			}
		case <-t.C:
			pkt := heap.Pop(&h).(delayedPacket)
			select {
			case <-dp.done:
				return
			default:
			}
			_, _ = dp.PacketConn.WriteTo(pkt.payload, pkt.addr)
		}
	}
}

func (dp *delayPacketConn) Close() error {
	dp.mu.Lock()
	if !dp.closed {
		dp.closed = true
		close(dp.done)
	}
	dp.mu.Unlock()
	return dp.PacketConn.Close()
}

// delayTCPDialer implements torrent.Dialer for outgoing TCP peer connections with latency padding.
type delayTCPDialer struct {
	network string
	dialer  net.Dialer
	minD    time.Duration
	maxD    time.Duration
}

func (d *delayTCPDialer) DialerNetwork() string {
	return d.network
}

func (d *delayTCPDialer) Dial(ctx context.Context, addr string) (net.Conn, error) {
	// Pad initial connect initiation slightly so outbound connect timing is also jittered.
	if initDelay := cryptoRandDuration(d.minD/2, d.maxD/2); initDelay > 0 {
		t := time.NewTimer(initDelay)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		}
	}
	conn, err := d.dialer.DialContext(ctx, d.network, addr)
	if err != nil {
		return nil, err
	}
	return newDelayConn(conn, d.minD, d.maxD), nil
}

// delayTCPListener implements torrent.Listener and io.Closer for incoming TCP peer connections.
type delayTCPListener struct {
	net.Listener
	minD time.Duration
	maxD time.Duration
}

func (l *delayTCPListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return newDelayConn(conn, l.minD, l.maxD), nil
}

var _ io.Closer = (*delayTCPListener)(nil)
