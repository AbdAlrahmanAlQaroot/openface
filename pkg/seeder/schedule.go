package seeder

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// BandwidthRule represents a single time-of-day window and its upload/download bandwidth limits.
// A limit of 0 means unlimited (when HasUpload / HasDownload is true).
type BandwidthRule struct {
	Raw         string // Trimmed original rule definition (e.g. "23:00-07:00=unlimited")
	StartMinute int    // Minutes since 00:00 in [0, 1439]
	EndMinute   int    // Minutes since 00:00 in [0, 1440] (1440 allowed for "24:00")
	UploadBps   int64  // 0 = unlimited
	DownloadBps int64  // 0 = unlimited
	HasUpload   bool   // True when this rule explicitly configures an upload cap (or symmetric cap)
	HasDownload bool   // True when this rule explicitly configures a download cap (or symmetric cap)
}

// BandwidthSchedule parses and evaluates Quiet Hours / time-of-day bandwidth rate rules.
type BandwidthSchedule struct {
	Raw   string
	Rules []BandwidthRule
}

// ParseBandwidthSchedule parses a comma-separated Quiet Hours / bandwidth schedule specification.
//
// Supported syntax examples:
//   - "23:00-07:00=unlimited,07:00-23:00=5MB"
//   - "09:00-18:00=up:2MB/down:10MB,18:00-09:00=unlimited"
//   - "22:00-06:00=0,06:00-22:00=10MB"
//
// An empty/whitespace-only spec returns (nil, nil).
func ParseBandwidthSchedule(spec string) (*BandwidthSchedule, error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return nil, nil
	}

	rawParts := strings.Split(trimmed, ",")
	rules := make([]BandwidthRule, 0, len(rawParts))
	for i, rawPart := range rawParts {
		part := strings.TrimSpace(rawPart)
		if part == "" {
			return nil, fmt.Errorf("bandwidth schedule rule #%d is empty (check for stray commas in %q)", i+1, spec)
		}
		rule, err := parseBandwidthRule(part)
		if err != nil {
			return nil, fmt.Errorf("invalid bandwidth schedule rule %q: %w", part, err)
		}
		rules = append(rules, rule)
	}
	return &BandwidthSchedule{
		Raw:   trimmed,
		Rules: rules,
	}, nil
}

func parseBandwidthRule(raw string) (BandwidthRule, error) {
	eqIdx := strings.IndexByte(raw, '=')
	if eqIdx <= 0 || eqIdx == len(raw)-1 || strings.IndexByte(raw[eqIdx+1:], '=') >= 0 {
		return BandwidthRule{}, fmt.Errorf("expected <HH:MM>-<HH:MM>=<rate>")
	}
	windowStr := strings.TrimSpace(raw[:eqIdx])
	rateStr := strings.TrimSpace(raw[eqIdx+1:])
	if windowStr == "" || rateStr == "" {
		return BandwidthRule{}, fmt.Errorf("expected <HH:MM>-<HH:MM>=<rate>")
	}

	dashIdx := strings.IndexByte(windowStr, '-')
	if dashIdx <= 0 || dashIdx == len(windowStr)-1 || strings.IndexByte(windowStr[dashIdx+1:], '-') >= 0 {
		return BandwidthRule{}, fmt.Errorf("invalid time window %q (expected HH:MM-HH:MM)", windowStr)
	}
	startMin, err := parseClockMinute(strings.TrimSpace(windowStr[:dashIdx]), false)
	if err != nil {
		return BandwidthRule{}, fmt.Errorf("invalid start time: %w", err)
	}
	endMin, err := parseClockMinute(strings.TrimSpace(windowStr[dashIdx+1:]), true)
	if err != nil {
		return BandwidthRule{}, fmt.Errorf("invalid end time: %w", err)
	}
	if startMin == endMin {
		return BandwidthRule{}, fmt.Errorf("time window %q has zero duration (use 00:00-24:00 for all day)", windowStr)
	}

	upBps, downBps, hasUp, hasDown, err := parseScheduleRateSpec(rateStr)
	if err != nil {
		return BandwidthRule{}, err
	}

	return BandwidthRule{
		Raw:         raw,
		StartMinute: startMin,
		EndMinute:   endMin,
		UploadBps:   upBps,
		DownloadBps: downBps,
		HasUpload:   hasUp,
		HasDownload: hasDown,
	}, nil
}

func parseClockMinute(s string, allow24 bool) (int, error) {
	colonIdx := strings.IndexByte(s, ':')
	if colonIdx <= 0 || colonIdx == len(s)-1 || strings.IndexByte(s[colonIdx+1:], ':') >= 0 {
		return 0, fmt.Errorf("%q must use HH:MM format", s)
	}
	hStr := s[:colonIdx]
	mStr := s[colonIdx+1:]
	if len(hStr) < 1 || len(hStr) > 2 || len(mStr) != 2 {
		return 0, fmt.Errorf("%q must use HH:MM format", s)
	}
	if !isAllDigits(hStr) || !isAllDigits(mStr) {
		return 0, fmt.Errorf("%q must contain numeric HH:MM", s)
	}
	h, err := strconv.Atoi(hStr)
	if err != nil {
		return 0, fmt.Errorf("invalid hour in %q", s)
	}
	m, err := strconv.Atoi(mStr)
	if err != nil {
		return 0, fmt.Errorf("invalid minute in %q", s)
	}
	if allow24 && h == 24 && m == 0 {
		return 24 * 60, nil
	}
	if h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, fmt.Errorf("%q out of range (00:00..23:59)", s)
	}
	return h*60 + m, nil
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func parseScheduleRateSpec(raw string) (upBps, downBps int64, hasUp, hasDown bool, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, 0, false, false, fmt.Errorf("empty rate specification")
	}
	// Normalize optional per-second "/s" suffixes before splitting directional tokens
	// (e.g. "5MB/s" -> "5MB", "up:2MB/s/down:10MB/s" -> "up:2MB/down:10MB").
	norm := stripPerSecondSuffixes(s)

	if strings.Contains(norm, ":") || strings.Contains(norm, "/") {
		parts := strings.Split(norm, "/")
		for _, p := range parts {
			tok := strings.TrimSpace(p)
			if tok == "" {
				return 0, 0, false, false, fmt.Errorf("empty directional rate token in %q", raw)
			}
			colon := strings.IndexByte(tok, ':')
			if colon <= 0 || colon == len(tok)-1 || strings.IndexByte(tok[colon+1:], ':') >= 0 {
				return 0, 0, false, false, fmt.Errorf("invalid directional rate token %q (expected up:<rate>/down:<rate>)", tok)
			}
			dir := strings.ToLower(strings.TrimSpace(tok[:colon]))
			valStr := strings.TrimSpace(tok[colon+1:])
			val, err := parseRateLimitValue(valStr)
			if err != nil {
				return 0, 0, false, false, fmt.Errorf("invalid %s rate %q: %w", dir, valStr, err)
			}
			switch dir {
			case "up":
				if hasUp {
					return 0, 0, false, false, fmt.Errorf("duplicate up: rate in %q", raw)
				}
				hasUp = true
				upBps = val
			case "down":
				if hasDown {
					return 0, 0, false, false, fmt.Errorf("duplicate down: rate in %q", raw)
				}
				hasDown = true
				downBps = val
			default:
				return 0, 0, false, false, fmt.Errorf("unknown rate direction %q (expected up: or down:)", dir)
			}
		}
		if !hasUp && !hasDown {
			return 0, 0, false, false, fmt.Errorf("missing up:/down: rate in %q", raw)
		}
		return upBps, downBps, hasUp, hasDown, nil
	}

	val, err := parseRateLimitValue(norm)
	if err != nil {
		return 0, 0, false, false, fmt.Errorf("invalid rate %q: %w", raw, err)
	}
	return val, val, true, true, nil
}

func indexPerSecondBoundary(s string) int {
	for i := 0; i+2 < len(s); i++ {
		if s[i] == '/' && (s[i+1] == 's' || s[i+1] == 'S') && s[i+2] == '/' {
			return i
		}
	}
	return -1
}

func stripPerSecondSuffixes(s string) string {
	// Replace ASCII case-insensitive "/s/" boundary first, then trailing "/s".
	// Pure ASCII byte indexing avoids UTF-8 byte-length expansion panics from strings.ToLower
	// (e.g. U+0130 'İ' expanding from 2 to 3 bytes).
	out := s
	for {
		idx := indexPerSecondBoundary(out)
		if idx < 0 {
			break
		}
		out = out[:idx] + out[idx+2:]
	}
	if len(out) >= 2 && out[len(out)-2] == '/' && (out[len(out)-1] == 's' || out[len(out)-1] == 'S') {
		out = out[:len(out)-2]
	}
	return strings.TrimSpace(out)
}

// parseRateLimitValue parses a bandwidth limit token ("unlimited", "0", "5MB", "2.5MiB", etc.)
// returning bytes/sec (0 = unlimited). Unlike ParseByteSize, empty strings are rejected.
func parseRateLimitValue(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("empty rate")
	}
	if s == "0" || strings.EqualFold(s, "0b") || strings.EqualFold(s, "unlimited") {
		return 0, nil
	}
	return ParseByteSize(s)
}

// Match returns the first BandwidthRule whose window contains time t.
// Adjacent windows are half-open [StartMinute, EndMinute), supporting overnight wrap-around
// ranges such as 23:00-07:00 without gaps or overlaps.
func (s *BandwidthSchedule) Match(t time.Time) (BandwidthRule, bool) {
	if s == nil || len(s.Rules) == 0 {
		return BandwidthRule{}, false
	}
	minute := t.Hour()*60 + t.Minute()
	for _, r := range s.Rules {
		var inWindow bool
		if r.StartMinute < r.EndMinute {
			inWindow = minute >= r.StartMinute && minute < r.EndMinute
		} else {
			// Overnight wrap-around (e.g. 23:00-07:00).
			inWindow = minute >= r.StartMinute || minute < r.EndMinute
		}
		if inWindow {
			return r, true
		}
	}
	return BandwidthRule{}, false
}

// Evaluate checks whether time t falls inside any rule in the schedule.
// Adjacent windows are half-open [StartMinute, EndMinute), supporting overnight wrap-around
// ranges such as 23:00-07:00 without gaps or overlaps.
func (s *BandwidthSchedule) Evaluate(t time.Time) (upBps, downBps int64, activeRule string, matched bool) {
	return s.EvaluateWithDefaults(t, 0, 0)
}

// EvaluateWithDefaults evaluates the schedule at time t, preserving defaultUp or defaultDown
// for any direction omitted by a directional rule (e.g. "09:00-18:00=up:2MB" preserves defaultDown).
func (s *BandwidthSchedule) EvaluateWithDefaults(t time.Time, defaultUp, defaultDown int64) (upBps, downBps int64, activeRule string, matched bool) {
	r, ok := s.Match(t)
	if !ok {
		return defaultUp, defaultDown, "", false
	}
	upBps = defaultUp
	if r.HasUpload {
		upBps = r.UploadBps
	}
	downBps = defaultDown
	if r.HasDownload {
		downBps = r.DownloadBps
	}
	return upBps, downBps, r.Raw, true
}
