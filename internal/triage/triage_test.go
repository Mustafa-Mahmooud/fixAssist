package triage_test

import (
	"strings"
	"testing"

	"github.com/yourname/fixassist/internal/triage"
)

func TestPromote(t *testing.T) {
	const wrongPass = "auth.invalid_credentials"
	cases := []struct {
		name string
		s    triage.Signal
		want string
	}{
		// --- nothing to do ---
		{"a real issue is already in the list",
			triage.Signal{Class: triage.Real, LastHour: 500}, ""},
		{"a handful never promotes, whatever the ratio",
			triage.Signal{Class: triage.Expected, Key: wrongPass, LastHour: 19, Baseline: 0.1}, ""},
		{"an ordinary trickle of wrong passwords stays put",
			triage.Signal{Class: triage.Expected, Key: wrongPass, LastHour: 4, Baseline: 4, Views: 300, Views24h: 7200}, ""},

		// --- credential stuffing ---
		{"dense failures against the route's own traffic are an attack",
			triage.Signal{Class: triage.Expected, Key: wrongPass, LastHour: 60, Baseline: 4, Views: 80, Views24h: 1920},
			triage.ReasonCredentialStuffing},
		{"the same count spread over real traffic is a busy day, not an attack",
			triage.Signal{Class: triage.Expected, Key: wrongPass, LastHour: 60, Baseline: 50, Views: 3000, Views24h: 72000}, ""},
		// The regression test for the bug this feature was nearly shipped
		// with: a bot in a headless browser loads the page, so views spike
		// with the failures. Gating on traffic would hide the attack.
		{"a headless bot raises page views too and is still an attack",
			triage.Signal{Class: triage.Expected, Key: wrongPass, LastHour: 60, Baseline: 4, Views: 80, Views24h: 320},
			triage.ReasonCredentialStuffing},
		{"below the abuse floor it needs a plain spike instead",
			triage.Signal{Class: triage.Expected, Key: wrongPass, LastHour: 40, Baseline: 30, Views: 50, Views24h: 1200}, ""},

		// --- load ---
		{"a service down all day never spikes but still promotes",
			triage.Signal{Class: triage.Load, Key: "net.gateway", LastHour: 200, Baseline: 200},
			triage.ReasonOverload},
		{"a rate limit is named as one",
			triage.Signal{Class: triage.Load, Key: "net.rate_limited", LastHour: 1204, Baseline: 30},
			triage.ReasonRateLimited},
		{"supabase's own rate limit too",
			triage.Signal{Class: triage.Load, Key: "auth.rate_limit", LastHour: 90, Baseline: 2},
			triage.ReasonRateLimited},
		{"under the load floor, a flat failure rate is left alone",
			triage.Signal{Class: triage.Load, Key: "net.gateway", LastHour: 25, Baseline: 25}, ""},

		// --- plain spike ---
		{"an expected error 5x its own average is a spike",
			triage.Signal{Class: triage.Expected, Key: "noise.aborted", LastHour: 240, Baseline: 30, Views: 500, Views24h: 12000},
			triage.ReasonSpike},
		{"but not when the traffic rose just as much",
			triage.Signal{Class: triage.Expected, Key: "noise.aborted", LastHour: 240, Baseline: 30, Views: 2500, Views24h: 12000}, ""},
		{"no baseline and no abuse key is not a spike",
			triage.Signal{Class: triage.Expected, Key: "noise.aborted", LastHour: 240, Baseline: 0}, ""},

		// --- cool-off ---
		{"a promoted issue is held through a lull",
			triage.Signal{Class: triage.Load, Key: "net.gateway", LastHour: 3, Promoted: triage.ReasonOverload, QuietHours: 2},
			triage.ReasonOverload},
		{"and released once the lull lasts",
			triage.Signal{Class: triage.Load, Key: "net.gateway", LastHour: 3, Promoted: triage.ReasonOverload, QuietHours: 3}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := triage.Promote(tc.s); got != tc.want {
				t.Errorf("Promote() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDemote(t *testing.T) {
	promoted := triage.Signal{Class: triage.Load, Promoted: triage.ReasonOverload}
	cases := []struct {
		name string
		s    triage.Signal
		want bool
	}{
		{"still failing", triage.Signal{Class: triage.Load, Promoted: triage.ReasonOverload, LastHour: 200, QuietHours: 0}, false},
		{"quiet but not long enough", withHours(promoted, 3, 2), false},
		{"quiet long enough", withHours(promoted, 3, 3), true},
		{"never promoted", withHours(triage.Signal{Class: triage.Load}, 0, 9), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := triage.Demote(tc.s); got != tc.want {
				t.Errorf("Demote() = %v, want %v", got, tc.want)
			}
		})
	}
}

func withHours(s triage.Signal, lastHour, quiet int) triage.Signal {
	s.LastHour, s.QuietHours = lastHour, quiet
	return s
}

// An outage that merely plateaus must stay promoted: the founder's app is
// still broken even though the number stopped climbing.
func TestPlateauStaysPromoted(t *testing.T) {
	s := triage.Signal{Class: triage.Load, Key: "net.gateway", LastHour: 200, Baseline: 200,
		Promoted: triage.ReasonOverload}
	if triage.Demote(s) {
		t.Error("demoted an outage that is still failing 200 times an hour")
	}
	if got := triage.Promote(s); got != triage.ReasonOverload {
		t.Errorf("Promote() = %q, want it to stay %q", got, triage.ReasonOverload)
	}
}

// Every promotion must quote both numbers, so the founder can check the claim
// instead of trusting it.
func TestWordingQuotesBothNumbers(t *testing.T) {
	s := triage.Signal{Class: triage.Expected, Key: "auth.invalid_credentials",
		LastHour: 312, Baseline: 4, Views: 340, Views24h: 8160}
	for _, reason := range []string{triage.ReasonCredentialStuffing, triage.ReasonRateLimited,
		triage.ReasonOverload, triage.ReasonSpike} {
		c := triage.Wording(reason, s, "/login", "api.openai.com")
		if c.Label == "" || c.Heading == "" || c.Para == "" || c.Advice == "" {
			t.Errorf("%s: incomplete copy: %+v", reason, c)
		}
		if !strings.Contains(c.Para, "312") {
			t.Errorf("%s: para doesn't say what happened: %q", reason, c.Para)
		}
		if !strings.Contains(c.Para, "about 4 an hour") {
			t.Errorf("%s: para doesn't say what's normal: %q", reason, c.Para)
		}
	}
}

// A spike that is really just a busy hour must say so rather than alarm.
func TestWordingBusyHourIsHonest(t *testing.T) {
	s := triage.Signal{Class: triage.Expected, Key: "noise.aborted",
		LastHour: 240, Baseline: 30, Views: 2500, Views24h: 12000}
	c := triage.Wording(triage.ReasonSpike, s, "/search", "")
	if !strings.Contains(c.Para, "busy hour") {
		t.Errorf("busy hour not mentioned: %q", c.Para)
	}
}

// Nobody should read a quiet dashboard as proof there is no attack.
func TestWordingStatesItsLimit(t *testing.T) {
	s := triage.Signal{Class: triage.Expected, Key: "auth.invalid_credentials", LastHour: 312, Baseline: 4}
	c := triage.Wording(triage.ReasonCredentialStuffing, s, "/login", "")
	if !strings.Contains(c.Advice, "directly") {
		t.Errorf("attack copy doesn't say what it can't see: %q", c.Advice)
	}
}

func TestNoBaselineReadsNaturally(t *testing.T) {
	s := triage.Signal{Class: triage.Load, Key: "net.gateway", LastHour: 200}
	c := triage.Wording(triage.ReasonOverload, s, "/api/orders", "")
	if !strings.Contains(c.Para, "none at all before today") {
		t.Errorf("zero baseline reads badly: %q", c.Para)
	}
}
