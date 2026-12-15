package main

import (
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var (
	ansiCSISeqRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	ansiOSCSeqRe = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
)

// sanitizeProgressLabel strips ANSI escape sequences and C0/C1 control characters
// so untrusted remote repo names or filenames can never inject terminal escape sequences.
func sanitizeProgressLabel(s string) string {
	cleaned := ansiOSCSeqRe.ReplaceAllString(s, "")
	cleaned = ansiCSISeqRe.ReplaceAllString(cleaned, "")
	var b strings.Builder
	b.Grow(len(cleaned))
	for _, r := range cleaned {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == '\u2028' || r == '\u2029' {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// progressRenderer renders a live TTY-aware transfer bar (visual bar, human bytes,
// EWMA instantaneous speed, ETA, and transfer mode) with a clean line-by-line fallback
// whenever stdout is not a TTY or NO_COLOR is set. All methods are safe for concurrent
// calls from parallel fastfetch worker goroutines.
type progressRenderer struct {
	mu           sync.Mutex
	out          io.Writer
	interactive  bool
	label        string
	barWidth     int
	startedAt    time.Time
	lastSampleAt time.Time
	lastSampleB  int64
	ewmaBPS      float64
	lastRenderAt time.Time
	lastLogPct   int
	lastLogAt    time.Time
	hasRendered  bool
	finished     bool
	lastDone     int64
	lastTotal    int64
	lastMode     string
	lastLineLen  int
	nowFn        func() time.Time
}

func isWriterTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok || f == nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func isNoColorEnv() bool {
	if os.Getenv("NO_COLOR") != "" {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb")
}

func newProgressRenderer(out io.Writer, label string) *progressRenderer {
	if out == nil {
		out = os.Stdout
	}
	return newProgressRendererWithMode(out, label, isWriterTTY(out) && !isNoColorEnv())
}

func newProgressRendererWithMode(out io.Writer, label string, interactive bool) *progressRenderer {
	now := time.Now()
	return &progressRenderer{
		out:          out,
		interactive:  interactive,
		label:        sanitizeProgressLabel(label),
		barWidth:     20,
		startedAt:    now,
		lastSampleAt: now,
		lastLogPct:   -1,
		nowFn:        time.Now,
	}
}

// Update records transfer progress and renders a throttled progress bar or fallback log line.
func (p *progressRenderer) Update(done, total int64, modeLabel string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return
	}
	if done < 0 {
		done = 0
	}
	if total > 0 && done > total {
		done = total
	}
	now := p.nowFn()
	p.updateEWMALocked(done, now)
	p.lastDone = done
	p.lastTotal = total
	p.lastMode = modeLabel

	isComplete := total > 0 && done >= total
	if p.interactive {
		if !isComplete && p.hasRendered && now.Sub(p.lastRenderAt) < 100*time.Millisecond {
			return
		}
		line := p.formatLineLocked(done, total, modeLabel, now)
		// Carriage return + pad trailing spaces so shrinking lines never leave artifacts
		// while staying free of ANSI color escapes.
		lineWidth := utf8.RuneCountInString(line)
		pad := 3
		if p.lastLineLen > lineWidth {
			pad = p.lastLineLen - lineWidth
		}
		fmt.Fprintf(p.out, "\r%s%s", line, strings.Repeat(" ", pad))
		if lineWidth+pad > p.lastLineLen {
			p.lastLineLen = lineWidth + pad
		}
		p.lastRenderAt = now
		p.hasRendered = true
		return
	}

	// Non-TTY / NO_COLOR fallback: clean newline-delimited progress lines at >=10% steps or >=5s intervals.
	pctBucket := -1
	if total > 0 {
		pctBucket = int(float64(done) * 100 / float64(total))
	}
	shouldEmit := false
	if isComplete {
		shouldEmit = p.lastLogPct < 100
	} else if !p.hasRendered {
		// Wait briefly before first non-TTY line so tiny sub-second files don't spam intermediate lines.
		if now.Sub(p.startedAt) >= 1500*time.Millisecond || (total >= 8<<20 && pctBucket >= 10) {
			shouldEmit = true
		}
	} else if (pctBucket >= 0 && pctBucket-p.lastLogPct >= 10) || now.Sub(p.lastLogAt) >= 5*time.Second {
		shouldEmit = true
	}
	if !shouldEmit {
		return
	}
	line := p.formatLineLocked(done, total, modeLabel, now)
	fmt.Fprintf(p.out, "%s\n", line)
	p.lastLogAt = now
	if pctBucket >= 0 {
		p.lastLogPct = pctBucket
	}
	p.hasRendered = true
}

// Finish completes the progress display. When clearOnTTY is true, an interactive TTY line
// is cleared so the caller can print a clean per-file completion summary on the same line;
// otherwise a final newline is written.
func (p *progressRenderer) Finish(clearOnTTY bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return
	}
	p.finished = true
	if !p.hasRendered {
		return
	}
	if p.interactive {
		if clearOnTTY {
			clearLen := p.lastLineLen
			if clearLen < 1 {
				clearLen = 1
			}
			fmt.Fprintf(p.out, "\r%s\r", strings.Repeat(" ", clearLen))
		} else {
			fmt.Fprintln(p.out)
		}
	}
}

func (p *progressRenderer) updateEWMALocked(done int64, now time.Time) {
	const alpha = 0.30
	dt := now.Sub(p.lastSampleAt).Seconds()
	if dt < 0.15 {
		return
	}
	delta := done - p.lastSampleB
	if delta >= 0 {
		inst := float64(delta) / dt
		if p.ewmaBPS <= 0 {
			p.ewmaBPS = inst
		} else {
			p.ewmaBPS = alpha*inst + (1-alpha)*p.ewmaBPS
		}
	}
	p.lastSampleAt = now
	p.lastSampleB = done
}

func (p *progressRenderer) currentSpeedLocked(done int64, now time.Time) float64 {
	if p.ewmaBPS > 0 {
		return p.ewmaBPS
	}
	elapsed := now.Sub(p.startedAt).Seconds()
	if elapsed <= 0.01 {
		return 0
	}
	return float64(done) / elapsed
}

func (p *progressRenderer) formatLineLocked(done, total int64, modeLabel string, now time.Time) string {
	width := p.barWidth
	if width <= 0 {
		width = 20
	}
	pct := 0.0
	if total > 0 {
		pct = float64(done) * 100 / float64(total)
		if pct > 100 {
			pct = 100
		}
	}
	filled := int(math.Round(pct / 100 * float64(width)))
	if filled < 0 {
		filled = 0
	}
	if filled > width {
		filled = width
	}
	bar := "[" + strings.Repeat("█", filled) + strings.Repeat("░", width-filled) + "]"

	speedBPS := p.currentSpeedLocked(done, now)
	speedStr := formatSeedBytes(int64(speedBPS)) + "/s"
	etaStr := "--"
	if total > 0 && done >= total {
		etaStr = "0s"
	} else if total > 0 && speedBPS > 1 {
		remSec := float64(total-done) / speedBPS
		if math.IsNaN(remSec) || math.IsInf(remSec, 0) || remSec > 99*3600 {
			etaStr = ">99h"
		} else {
			etaStr = formatProgressETA(time.Duration(remSec * float64(time.Second)))
		}
	}

	bytesPart := formatSeedBytes(done)
	if total > 0 {
		bytesPart = fmt.Sprintf("%s / %s", formatSeedBytes(done), formatSeedBytes(total))
	}

	prefix := "  "
	if p.label != "" {
		lbl := p.label
		if runes := []rune(lbl); len(runes) > 30 {
			lbl = "..." + string(runes[len(runes)-27:])
		}
		prefix = fmt.Sprintf("  %-30s ", lbl)
	}
	modePart := ""
	if cleanMode := sanitizeProgressLabel(modeLabel); cleanMode != "" {
		modePart = " | " + cleanMode
	}
	return fmt.Sprintf("%s%s %5.1f%% (%s) | %s | ETA %s%s",
		prefix, bar, pct, bytesPart, speedStr, etaStr, modePart)
}

func formatProgressETA(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	totalSec := int64(d.Round(time.Second).Seconds())
	if totalSec < 60 {
		return fmt.Sprintf("%ds", totalSec)
	}
	hours := totalSec / 3600
	mins := (totalSec % 3600) / 60
	secs := totalSec % 60
	if hours > 0 {
		return fmt.Sprintf("%dh%02dm", hours, mins)
	}
	return fmt.Sprintf("%dm%02ds", mins, secs)
}

func formatP2PModeLabel(peers int, withWebSeed bool) string {
	peerWord := "peers"
	if peers == 1 {
		peerWord = "peer"
	}
	if withWebSeed {
		return fmt.Sprintf("P2P (%d %s) + WebSeed", peers, peerWord)
	}
	return fmt.Sprintf("P2P (%d %s)", peers, peerWord)
}

func formatP2PWebSeedSplitLabel(p2pBPS, webSeedBPS float64, peers int) string {
	peerWord := "peers"
	if peers == 1 {
		peerWord = "peer"
	}
	if p2pBPS < 0 {
		p2pBPS = 0
	}
	if webSeedBPS < 0 {
		webSeedBPS = 0
	}
	return fmt.Sprintf("P2P: %.1f MB/s (%d %s) · WebSeed: %.1f MB/s",
		p2pBPS/1e6, peers, peerWord, webSeedBPS/1e6)
}

// p2pSplitTracker computes smoothed EWMA P2P vs WebSeed throughput from cumulative
// TorrentProgress byte counters so live P2P pulls show exact P2P vs WebSeed speed splits.
type p2pSplitTracker struct {
	mu           sync.Mutex
	initialized  bool
	lastAt       time.Time
	lastP2P      int64
	lastWebSeed  int64
	ewmaP2PBPS   float64
	ewmaWSBPS    float64
}

func (t *p2pSplitTracker) Update(p2pBytes, webSeedBytes int64, peers int, now time.Time) string {
	if t == nil {
		return formatP2PWebSeedSplitLabel(0, 0, peers)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if now.IsZero() {
		now = time.Now()
	}
	if !t.initialized {
		t.initialized = true
		t.lastAt = now
		t.lastP2P = p2pBytes
		t.lastWebSeed = webSeedBytes
		return formatP2PWebSeedSplitLabel(0, 0, peers)
	}
	dt := now.Sub(t.lastAt).Seconds()
	if dt >= 0.15 {
		const alpha = 0.35
		dp2p := p2pBytes - t.lastP2P
		dws := webSeedBytes - t.lastWebSeed
		if dp2p < 0 {
			dp2p = 0
		}
		if dws < 0 {
			dws = 0
		}
		instP2P := float64(dp2p) / dt
		instWS := float64(dws) / dt
		if t.ewmaP2PBPS <= 0 {
			t.ewmaP2PBPS = instP2P
		} else {
			t.ewmaP2PBPS = alpha*instP2P + (1-alpha)*t.ewmaP2PBPS
		}
		if t.ewmaWSBPS <= 0 {
			t.ewmaWSBPS = instWS
		} else {
			t.ewmaWSBPS = alpha*instWS + (1-alpha)*t.ewmaWSBPS
		}
		t.lastAt = now
		t.lastP2P = p2pBytes
		t.lastWebSeed = webSeedBytes
	}
	return formatP2PWebSeedSplitLabel(t.ewmaP2PBPS, t.ewmaWSBPS, peers)
}

func formatHTTPModeLabel(concurrency int) string {
	if concurrency <= 1 {
		return "HTTP 1x"
	}
	return fmt.Sprintf("HTTP %dx", concurrency)
}
