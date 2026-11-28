package main

import (
	"testing"
	"time"
)

func TestUsageLimit(t *testing.T) {
	cairo, err := time.LoadLocation("Africa/Cairo")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 28, 18, 1, 0, 0, cairo)
	// What Claude Code printed on 2026-11-28 (run 29), trimmed.
	out := []byte(`{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"api_error_type":"rate_limit_error","api_error":"usage_limit_reached","result":"You've hit your 5-hour limit · resets 6:20pm (Africa/Cairo)"}`)
	lim, ok := usageLimit(out, now)
	if !ok || lim.msg != "You've hit your 5-hour limit · resets 6:20pm (Africa/Cairo)" {
		t.Fatalf("usageLimit = %+v %v", lim, ok)
	}
	if want := time.Date(2026, 11, 28, 18, 20, 0, 0, cairo); !lim.until.Equal(want) {
		t.Errorf("until = %s, want %s", lim.until, want)
	}
	for _, s := range []string{
		`{"is_error":true,"result":"max turns","subtype":"error_max_turns"}`,
		`{"is_error":false,"api_error_status":429,"result":"done"}`,
		`not json`,
	} {
		if lim, ok := usageLimit([]byte(s), now); ok {
			t.Errorf("%s: limit %+v", s, lim)
		}
	}
}

func TestResetTime(t *testing.T) {
	utc := time.Date(2026, 11, 28, 16, 0, 0, 0, time.UTC) // 18:00 in Cairo
	cairo, _ := time.LoadLocation("Africa/Cairo")
	for msg, want := range map[string]time.Time{
		"resets 6:20pm (Africa/Cairo)":    time.Date(2026, 11, 28, 18, 20, 0, 0, cairo),
		"resets 5pm (Africa/Cairo)":       time.Date(2026, 11, 29, 17, 0, 0, 0, cairo), // already past today
		"resets 12am (UTC)":               time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC),
		"resets 9am":                      time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC),
		"limit · resets Dec 3, 6pm (UTC)": time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC),
		"resets Nov 1 at 6pm (UTC)":       time.Date(2027, 11, 1, 18, 0, 0, 0, time.UTC),
		"resets 7:30pm (Not/AZone)":       time.Date(2026, 11, 28, 19, 30, 0, 0, time.UTC),
		"You've hit your limit":           {},
		"resets 13pm (UTC)":               {},
	} {
		if got := resetTime(msg, utc); !got.Equal(want) {
			t.Errorf("%q: %s, want %s", msg, got, want)
		}
	}
}
