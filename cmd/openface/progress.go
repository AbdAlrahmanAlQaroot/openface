package main

import (
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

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
		label:        strings.TrimSpace(label),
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
		if len(lbl) > 30 {
			lbl = "..." + lbl[len(lbl)-27:]
		}
		prefix = fmt.Sprintf("  %-30s ", lbl)
	}
	modePart := ""
	if strings.TrimSpace(modeLabel) != "" {
		modePart = " | " + strings.TrimSpace(modeLabel)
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

func formatHTTPModeLabel(concurrency int) string {
	if concurrency <= 1 {
		return "HTTP 1x"
	}
	return fmt.Sprintf("HTTP %dx", concurrency)
}
