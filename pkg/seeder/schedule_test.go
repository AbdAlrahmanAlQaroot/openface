package seeder

import (
	"testing"
	"time"
)

func clockTime(hour, min int) time.Time {
	return time.Date(2026, 12, 14, hour, min, 0, 0, time.Local)
}

func TestBandwidthScheduleOvernightWrapAround(t *testing.T) {
	sched, err := ParseBandwidthSchedule("23:00-07:00=unlimited,07:00-23:00=5MB")
	if err != nil {
		t.Fatalf("ParseBandwidthSchedule: %v", err)
	}
	if sched == nil || len(sched.Rules) != 2 {
		t.Fatalf("expected 2 rules, got %+v", sched)
	}

	cases := []struct {
		hour, min int
		wantUp    int64
		wantDown  int64
		wantRule  string
		wantMatch bool
	}{
		{23, 0, 0, 0, "23:00-07:00=unlimited", true},
		{23, 59, 0, 0, "23:00-07:00=unlimited", true},
		{0, 0, 0, 0, "23:00-07:00=unlimited", true},
		{3, 30, 0, 0, "23:00-07:00=unlimited", true},
		{6, 59, 0, 0, "23:00-07:00=unlimited", true},
		{7, 0, 5_000_000, 5_000_000, "07:00-23:00=5MB", true},
		{14, 15, 5_000_000, 5_000_000, "07:00-23:00=5MB", true},
		{22, 59, 5_000_000, 5_000_000, "07:00-23:00=5MB", true},
	}
	for _, tc := range cases {
		up, down, rule, matched := sched.Evaluate(clockTime(tc.hour, tc.min))
		if matched != tc.wantMatch || up != tc.wantUp || down != tc.wantDown || rule != tc.wantRule {
			t.Errorf("%02d:%02d -> (%d, %d, %q, %v), want (%d, %d, %q, %v)",
				tc.hour, tc.min, up, down, rule, matched, tc.wantUp, tc.wantDown, tc.wantRule, tc.wantMatch)
		}
	}
}

func TestBandwidthScheduleDirectionalAndZeroRates(t *testing.T) {
	sched, err := ParseBandwidthSchedule("09:00-18:00=up:2MB/down:10MB,18:00-09:00=unlimited")
	if err != nil {
		t.Fatalf("ParseBandwidthSchedule directional: %v", err)
	}
	up, down, rule, matched := sched.Evaluate(clockTime(12, 0))
	if !matched || up != 2_000_000 || down != 10_000_000 || rule != "09:00-18:00=up:2MB/down:10MB" {
		t.Fatalf("12:00 -> (%d, %d, %q, %v)", up, down, rule, matched)
	}
	up, down, rule, matched = sched.Evaluate(clockTime(21, 0))
	if !matched || up != 0 || down != 0 || rule != "18:00-09:00=unlimited" {
		t.Fatalf("21:00 -> (%d, %d, %q, %v)", up, down, rule, matched)
	}

	// Numeric "0" for unlimited + per-second "/s" tolerance.
	schedZero, err := ParseBandwidthSchedule("22:00-06:00=0, 06:00-22:00=10MB/s")
	if err != nil {
		t.Fatalf("ParseBandwidthSchedule zero: %v", err)
	}
	up, down, _, matched = schedZero.Evaluate(clockTime(2, 0))
	if !matched || up != 0 || down != 0 {
		t.Fatalf("02:00 zero -> (%d, %d, %v)", up, down, matched)
	}
	up, down, _, matched = schedZero.Evaluate(clockTime(10, 0))
	if !matched || up != 10_000_000 || down != 10_000_000 {
		t.Fatalf("10:00 10MB/s -> (%d, %d, %v)", up, down, matched)
	}

	// Partial day schedule leaves unmatched hours returning matched=false.
	partial, err := ParseBandwidthSchedule("09:00-17:00=up:1MiB/down:0")
	if err != nil {
		t.Fatalf("ParseBandwidthSchedule partial: %v", err)
	}
	up, down, _, matched = partial.Evaluate(clockTime(10, 0))
	if !matched || up != (1<<20) || down != 0 {
		t.Fatalf("partial 10:00 -> (%d, %d, %v)", up, down, matched)
	}
	if _, _, _, matched = partial.Evaluate(clockTime(20, 0)); matched {
		t.Fatal("expected partial schedule 20:00 to return matched=false")
	}

	// Empty spec returns (nil, nil) and evaluates safely.
	empty, err := ParseBandwidthSchedule("   ")
	if err != nil || empty != nil {
		t.Fatalf("empty spec -> (%v, %v)", empty, err)
	}
	if _, _, _, matched := empty.Evaluate(clockTime(12, 0)); matched {
		t.Fatal("expected nil schedule to return matched=false")
	}
}

func TestBandwidthSchedulePreservesOmittedDirectionDefaults(t *testing.T) {
	sched, err := ParseBandwidthSchedule("09:00-18:00=up:2MB,18:00-22:00=down:8MB,22:00-06:00=up:0,06:00-07:00=unlimited")
	if err != nil {
		t.Fatalf("ParseBandwidthSchedule: %v", err)
	}
	if len(sched.Rules) != 4 {
		t.Fatalf("expected 4 rules, got %d", len(sched.Rules))
	}
	if !sched.Rules[0].HasUpload || sched.Rules[0].HasDownload {
		t.Fatalf("rule 0 expected HasUpload=true HasDownload=false, got %+v", sched.Rules[0])
	}
	if sched.Rules[1].HasUpload || !sched.Rules[1].HasDownload {
		t.Fatalf("rule 1 expected HasUpload=false HasDownload=true, got %+v", sched.Rules[1])
	}
	if !sched.Rules[2].HasUpload || sched.Rules[2].HasDownload {
		t.Fatalf("rule 2 expected HasUpload=true HasDownload=false, got %+v", sched.Rules[2])
	}
	if !sched.Rules[3].HasUpload || !sched.Rules[3].HasDownload {
		t.Fatalf("rule 3 expected HasUpload=true HasDownload=true, got %+v", sched.Rules[3])
	}

	const defUp = int64(5_000_000)
	const defDown = int64(25_000_000)

	// 10:00 -> up:2MB preserves default download cap (25MB).
	up, down, rule, matched := sched.EvaluateWithDefaults(clockTime(10, 0), defUp, defDown)
	if !matched || up != 2_000_000 || down != defDown || rule != "09:00-18:00=up:2MB" {
		t.Fatalf("10:00 -> (%d, %d, %q, %v), want (2000000, %d, ..., true)", up, down, rule, matched, defDown)
	}
	// 19:00 -> down:8MB preserves default upload cap (5MB).
	up, down, rule, matched = sched.EvaluateWithDefaults(clockTime(19, 0), defUp, defDown)
	if !matched || up != defUp || down != 8_000_000 || rule != "18:00-22:00=down:8MB" {
		t.Fatalf("19:00 -> (%d, %d, %q, %v), want (%d, 8000000, ..., true)", up, down, rule, matched, defUp)
	}
	// 23:00 -> up:0 explicitly sets upload unlimited while preserving default download cap.
	up, down, _, matched = sched.EvaluateWithDefaults(clockTime(23, 0), defUp, defDown)
	if !matched || up != 0 || down != defDown {
		t.Fatalf("23:00 -> (%d, %d, %v), want (0, %d, true)", up, down, matched, defDown)
	}
	// 06:30 -> symmetric unlimited overrides both to 0.
	up, down, _, matched = sched.EvaluateWithDefaults(clockTime(6, 30), defUp, defDown)
	if !matched || up != 0 || down != 0 {
		t.Fatalf("06:30 -> (%d, %d, %v), want (0, 0, true)", up, down, matched)
	}
	// 08:00 -> unmatched falls back to both defaults.
	up, down, _, matched = sched.EvaluateWithDefaults(clockTime(8, 0), defUp, defDown)
	if matched || up != defUp || down != defDown {
		t.Fatalf("08:00 -> (%d, %d, %v), want (%d, %d, false)", up, down, matched, defUp, defDown)
	}
}

func TestBandwidthScheduleRejectsInvalidSyntax(t *testing.T) {
	badSpecs := []string{
		"09:00-18:00",                    // missing =rate
		"=5MB",                           // missing window
		"09:00-18:00=",                   // empty rate
		"09:00-18:00=5MB,",               // trailing comma
		",09:00-18:00=5MB",               // leading comma
		"09:00=5MB",                      // missing end time
		"25:00-07:00=5MB",                // hour out of range
		"09:60-18:00=5MB",                // minute out of range
		"24:00-07:00=5MB",                // 24:00 disallowed as start
		"09:00-24:01=5MB",                // > 24:00 end
		"09:5-18:00=5MB",                 // 1-digit minute
		"09:00-09:00=5MB",                // zero-duration window
		"09:00-18:00=-5MB",               // negative rate
		"09:00-18:00=5ZZ",                // unknown unit
		"09:00-18:00=side:5MB",           // unknown direction
		"09:00-18:00=up:2MB/up:4MB",      // duplicate up
		"09:00-18:00=up:/down:5MB",       // empty up value
		"09:00-18:00=2MB/5MB",            // missing up:/down: prefixes
		"09:00-18:00=up:2MB/down:5MB=10", // extra =
	}
	for _, spec := range badSpecs {
		if _, err := ParseBandwidthSchedule(spec); err == nil {
			t.Errorf("expected ParseBandwidthSchedule(%q) to fail, got nil error", spec)
		}
	}
}

func TestBandwidthScheduleUTF8LowercaseExpansionNoPanic(t *testing.T) {
	// U+0130 ('İ') expands from 2 UTF-8 bytes to 3 bytes under strings.ToLower;
	// stripPerSecondSuffixes MUST use pure ASCII byte scanning and never panic.
	utf8BadSpecs := []string{
		"09:00-18:00=İİİ/s/",
		"09:00-18:00=İİİ/S/",
		"09:00-18:00=İİİ/s/down:5MB/s",
		"09:00-18:00=up:İİİ/S/down:10MB/S",
	}
	for _, spec := range utf8BadSpecs {
		if _, err := ParseBandwidthSchedule(spec); err == nil {
			t.Errorf("expected invalid UTF-8 rate %q to return an error without panicking", spec)
		}
	}

	// Valid uppercase "/S/" and trailing "/S" continue to normalize cleanly.
	sched, err := ParseBandwidthSchedule("09:00-18:00=up:2MB/S/down:10MB/S")
	if err != nil {
		t.Fatalf("ParseBandwidthSchedule uppercase /S: %v", err)
	}
	up, down, _, matched := sched.Evaluate(clockTime(12, 0))
	if !matched || up != 2_000_000 || down != 10_000_000 {
		t.Fatalf("expected (2000000, 10000000, true), got (%d, %d, %v)", up, down, matched)
	}
}
