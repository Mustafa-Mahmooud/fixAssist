package autofix_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/yourname/fixassist/internal/autofix"
)

var defaults = []string{"*auth*", "*login*", "*signup*", "*session*", "*password*", "*permission*", "*admin*", "*payment*", "*billing*", "*stripe*", "*invoice*", "migrations", "*.sql", "*schema*"}

func TestRiskyFiles(t *testing.T) {
	for _, c := range []struct {
		file  string
		risky bool
	}{
		{"src/auth/login.ts", true},
		{"lib/Authorize.py", true}, // case doesn't matter
		{"db/migrations/0001_init.rb", true},
		{"prisma/schema.prisma", true},
		{"queries/report.SQL", true},
		{"app/checkout/Cart.tsx", false},
		{"src/components/Button.tsx", false},
		{`Controllers\AdminController.cs`, true}, // Windows separators
	} {
		if got := len(autofix.RiskyFiles(defaults, []string{c.file})) == 1; got != c.risky {
			t.Errorf("%s: risky=%v, want %v", c.file, got, c.risky)
		}
	}
	// Patterns with a "/" match the whole path; ** spans directories.
	for _, c := range []struct {
		pat, file string
		want      bool
	}{
		{"src/payments/**", "src/payments/stripe/charge.ts", true},
		{"src/payments/**", "lib/src/payments/x.ts", false},
		{"**/billing/*.ts", "app/billing/plan.ts", true},
		{"**/billing/*.ts", "billing/plan.ts", true},
		{"**/billing/*.ts", "app/billing/deep/plan.ts", false},
	} {
		if got := len(autofix.RiskyFiles([]string{c.pat}, []string{c.file})) == 1; got != c.want {
			t.Errorf("%s on %s: %v, want %v", c.pat, c.file, got, c.want)
		}
	}
}

func TestVerdict(t *testing.T) {
	clean := func() *autofix.Review {
		return &autofix.Review{Reviewed: true, Approved: true, Tested: true, Added: 3, Removed: 1}
	}
	files := []string{"src/cart/total.ts"}

	// Old daemon: not reviewed, never passed.
	if s, n := autofix.Verdict(nil, files, defaults, true); s != "" || n == nil || len(n) != 0 {
		t.Errorf("nil review: %q %v", s, n)
	}
	// Everything holds: passed, and notes is an empty (not nil) list.
	if s, n := autofix.Verdict(clean(), files, defaults, true); s != autofix.ReviewPassed || n == nil || len(n) != 0 {
		t.Errorf("clean: %q %v", s, n)
	}
	// Each failed check alone leaves it to a person, and says why.
	for _, c := range []struct {
		name     string
		edit     func(r *autofix.Review)
		files    []string
		required bool
		want     string
	}{
		{"finding", func(r *autofix.Review) { r.Findings = []string{"Adds a URL."} }, files, true, "Adds a URL."},
		{"rejected", func(r *autofix.Review) { r.Approved, r.Reason = false, "it disables the CSRF check" }, files, true, "didn't approve it: it disables the CSRF check"},
		{"not reviewed", func(r *autofix.Review) { r.Reviewed, r.Approved, r.Reason = false, false, "a person approved this fix" }, files, true, "No independent review: a person approved this fix"},
		{"untested", func(r *autofix.Review) { r.Tested = false }, files, true, "No test command ran"},
		{"no checks", func(r *autofix.Review) {}, files, false, "doesn't require status checks"},
		{"risky path", func(r *autofix.Review) {}, []string{"src/cart/total.ts", "src/auth/session.ts"}, true, "risky paths: src/auth/session.ts"},
		{"tests skipped", func(r *autofix.Review) {
			r.Tested, r.TestsSkipped = false, "the change adds a network call, so it isn't run on your computer before a person reads it"
		}, files, true, "The tests weren't run: the change adds a network call"},
		// A path too long to store is still checked.
		{"long risky path", func(r *autofix.Review) {}, []string{strings.Repeat("deep/", 70) + "auth/x.ts"}, true, "risky paths"},
	} {
		r := clean()
		c.edit(r)
		s, n := autofix.Verdict(r, c.files, defaults, c.required)
		if s != autofix.ReviewNeedsPerson || !slices.ContainsFunc(n, func(x string) bool { return strings.Contains(x, c.want) }) {
			t.Errorf("%s: %q %v", c.name, s, n)
		}
	}
	// Notes are bounded, whatever the daemon sends.
	r := clean()
	for range 50 {
		r.Findings = append(r.Findings, strings.Repeat("x", 1000))
	}
	if _, n := autofix.Verdict(r, files, defaults, true); len(n) > 20 || len(n[0]) > 300 {
		t.Errorf("notes not bounded: %d notes, first %d chars", len(n), len(n[0]))
	}
}

func TestParseRiskyPaths(t *testing.T) {
	got, err := autofix.ParseRiskyPaths("*auth*\r\n\n# money\nsrc/payments/**\n*auth*\n")
	if err != nil || !slices.Equal(got, []string{"*auth*", "src/payments/**"}) {
		t.Errorf("parse: %v %v", got, err)
	}
	if got, err := autofix.ParseRiskyPaths(""); err != nil || got == nil || len(got) != 0 {
		t.Errorf("empty: %v %v", got, err)
	}
	var many strings.Builder
	for i := range autofix.MaxRiskyPaths + 1 {
		fmt.Fprintf(&many, "*p%d*\n", i)
	}
	for _, bad := range []string{"[", strings.Repeat("a", 101), many.String()} {
		if _, err := autofix.ParseRiskyPaths(bad); err == nil {
			t.Errorf("accepted %q", bad[:min(len(bad), 20)])
		}
	}
}
