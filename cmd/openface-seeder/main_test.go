package main

import (
	"reflect"
	"testing"
)

func TestCLIHelpers(t *testing.T) {
	// parseRateFlag
	for in, want := range map[string]int64{
		"":          0,
		"0":         0,
		"unlimited": 0,
		"10MB":      10_000_000,
		"5MB/s":     5_000_000,
		"2MiB/S":    2 << 20,
	} {
		got, err := parseRateFlag(in)
		if err != nil || got != want {
			t.Errorf("parseRateFlag(%q) = (%d, %v), want (%d, nil)", in, got, err, want)
		}
	}
	if _, err := parseRateFlag("-5MB"); err == nil {
		t.Error("expected parseRateFlag(-5MB) to fail")
	}

	// parseMinFreeDiskFlag
	for in, want := range map[string]int64{
		"10GB":     10_000_000_000,
		"5GiB":     5 << 30,
		"0":        0,
		"0B":       0,
		"off":      0,
		"disabled": 0,
	} {
		got, err := parseMinFreeDiskFlag(in)
		if err != nil || got != want {
			t.Errorf("parseMinFreeDiskFlag(%q) = (%d, %v), want (%d, nil)", in, got, err, want)
		}
	}
	if _, err := parseMinFreeDiskFlag("bogus"); err == nil {
		t.Error("expected parseMinFreeDiskFlag(bogus) to fail")
	}

	// splitCSV
	if got := splitCSV(" Qwen/Qwen3-0.6B , , dataset/org/ds "); !reflect.DeepEqual(got, []string{"Qwen/Qwen3-0.6B", "dataset/org/ds"}) {
		t.Errorf("splitCSV unexpected: %v", got)
	}
	if got := splitCSV(" , "); got != nil {
		t.Errorf("splitCSV empty expected nil, got %v", got)
	}

	// envBoolOr (covering OPENFACE_ALLOW_UNVERIFIED / ENABLE_REBALANCE truthy & falsy variants)
	for _, raw := range []string{"1", "true", "TRUE", "yes", "ON"} {
		t.Setenv("OPENFACE_ALLOW_UNVERIFIED", raw)
		if !envBoolOr("OPENFACE_ALLOW_UNVERIFIED", false) {
			t.Errorf("expected true for OPENFACE_ALLOW_UNVERIFIED=%q", raw)
		}
	}
	for _, raw := range []string{"0", "false", "FALSE", "no", "OFF"} {
		t.Setenv("ENABLE_REBALANCE", raw)
		if envBoolOr("ENABLE_REBALANCE", true) {
			t.Errorf("expected false for ENABLE_REBALANCE=%q", raw)
		}
	}
	t.Setenv("TEST_OPENFACE_BOOL_BAD", "maybe")
	if !envBoolOr("TEST_OPENFACE_BOOL_BAD", true) {
		t.Error("expected fallback true for unrecognized bool value")
	}
	if envBoolOr("TEST_OPENFACE_BOOL_UNSET", false) {
		t.Error("expected fallback false for unset env var")
	}

	if version != "0.4.5" {
		t.Errorf("expected default version 0.4.5, got %q", version)
	}
}
