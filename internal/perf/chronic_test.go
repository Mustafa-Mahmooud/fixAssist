package perf_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/yourname/fixassist/internal/ai"
	"github.com/yourname/fixassist/internal/store/db"
)

// vital stores one raw measurement, as the SDK sends it.
func (f *fx) vital(pid int64, route, name, device, session string, v float64, at time.Time) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.ctx, `insert into analytics_events (project_id, ts, type, route, name, device, session_id, props)
		values ($1, $2, 'vital', $3, $4, $5, $6, jsonb_build_object('v', $7::float8))`, pid, at, route, name, device, session, v); err != nil {
		f.t.Fatal(err)
	}
}

// One person opening a page whose server waits 10 seconds, three times:
// that's the server, not their connection, so it's an issue within the hour.
func TestServerSlowFromOneVisitor(t *testing.T) {
	f := setup(t)
	pid := f.project("server")
	for i := 0; i < 3; i++ {
		f.vital(pid, "/Client/MyPrograms", "TTFB", "desktop", "s1", 10200, f.now.Add(-time.Duration(i+1)*time.Hour))
	}
	if st, _ := f.run(0); st.Pending != 1 {
		t.Fatalf("first run: %+v", st)
	}
	st, q := f.run(time.Hour)
	list := f.issues(pid)
	if st.Opened != 1 || len(q) != 1 || len(list) != 1 || list[0].Title != "The server is slow on /Client/MyPrograms" || list[0].Fingerprint != "perf:TTFB:/Client/MyPrograms" {
		t.Fatalf("second run: %+v %v %+v", st, q, list)
	}
	reg, err := db.New(f.pool).GetPerfRegression(f.ctx, list[0].ID)
	if err != nil || reg.Mode != "server" || reg.Device != "all" || reg.CurrentP75 != 10200 || reg.CurrentN != 3 || reg.BaselineP75 != 1800 {
		t.Fatalf("regression row = %+v %v", reg, err)
	}
	_, s, err := (&ai.Analyzer{}).Analyze(f.ctx, f.pool, list[0].ID, ai.AttemptAuto)
	if err != nil {
		t.Fatal(err)
	}
	if s.Severity != "high" || s.CatalogKey != "perf.server" || !strings.Contains(s.WhatBroke, "10.2 s") ||
		!strings.Contains(s.FixPrompt, "Deliberate waits") || strings.Contains(s.FixPrompt, "before") {
		t.Errorf("suggestion = %+v", s)
	}

	// The fix ships: three quick answers after the prompt → fixed, even
	// though the slow ones are still within the last day.
	real := time.Now()
	for i := 0; i < 3; i++ {
		f.vital(pid, "/Client/MyPrograms", "TTFB", "desktop", "s2", 250, real.Add(time.Duration(i+1)*time.Minute))
	}
	if st, _ := f.run(2 * time.Hour); st.Fixed != 1 {
		t.Fatalf("verification: %+v", st)
	}
	// The old slow visits still in the window don't reopen it.
	if st, q := f.run(3 * time.Hour); st.Reopened != 0 || len(q) != 0 {
		t.Errorf("reopened on old data: %+v %v", st, q)
	}
}

// What doesn't make a server issue: one slow visit, two slow visits, or a
// slow visit among quick ones.
func TestServerSlowNeedsRepeats(t *testing.T) {
	f := setup(t)
	one := f.project("one")
	f.vital(one, "/a", "TTFB", "desktop", "s1", 10000, f.now.Add(-time.Hour))
	two := f.project("two")
	f.vital(two, "/a", "TTFB", "desktop", "s1", 10000, f.now.Add(-time.Hour))
	f.vital(two, "/a", "TTFB", "desktop", "s1", 10000, f.now.Add(-2*time.Hour))
	mixed := f.project("mixed")
	f.vital(mixed, "/a", "TTFB", "mobile", "s1", 12000, f.now.Add(-time.Hour)) // one slow (their phone on a train)
	for i := 0; i < 4; i++ {
		f.vital(mixed, "/a", "TTFB", "desktop", fmt.Sprint("s", i+2), 300, f.now.Add(-time.Duration(i+2)*time.Hour))
	}
	old := f.project("old")
	for i := 0; i < 3; i++ {
		f.vital(old, "/a", "TTFB", "desktop", "s1", 10000, f.now.Add(-30*time.Hour)) // more than a day ago
	}
	for _, off := range []time.Duration{0, time.Hour, 2 * time.Hour} {
		if st, q := f.run(off); st.Opened != 0 || len(q) != 0 {
			t.Fatalf("run +%s: %+v %v", off, st, q)
		}
	}
}

// A page rated poor for days in the browser, with no "before": an issue
// once it's a pattern (enough visits, sessions and days), not one bad phone.
func TestChronicallySlowPage(t *testing.T) {
	f := setup(t)
	slowPage := func(name string, sessions, days int) int64 {
		pid := f.project(name)
		for i := 0; i < 24; i++ {
			at := f.now.Add(-time.Duration(1+i%3) * time.Hour)
			if days > 1 && i%2 == 1 {
				at = f.now.Add(-20 * time.Hour) // yesterday
			}
			f.vital(pid, "/menu", "LCP", "mobile", fmt.Sprint("s", i%sessions), 6200, at)
		}
		return pid
	}
	pattern := slowPage("pattern", 5, 2)
	oneSession := slowPage("one-session", 1, 2)
	oneDay := slowPage("one-day", 5, 1)

	f.run(0)
	f.run(time.Hour)
	if list := f.issues(pattern); len(list) != 1 || list[0].Title != "Loading is slow on /menu" {
		t.Fatalf("pattern: %+v", list)
	}
	for name, pid := range map[string]int64{"one session": oneSession, "one day": oneDay} {
		if n := len(f.issues(pid)); n != 0 {
			t.Errorf("%s: %d issues", name, n)
		}
	}
	is := f.issues(pattern)[0]
	_, s, err := (&ai.Analyzer{}).Analyze(f.ctx, f.pool, is.ID, ai.AttemptAuto)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.WhatBroke, "for at least the last 2 days") || strings.Contains(s.WhatBroke, "before") ||
		!strings.Contains(s.HowToCheck, "is under 4.0 s") {
		t.Errorf("suggestion = %+v", s)
	}
}
