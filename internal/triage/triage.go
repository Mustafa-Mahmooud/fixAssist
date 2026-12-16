// Package triage separates errors a founder should act on from the ones every
// app produces: a visitor typing a wrong password, a request cancelled because
// they left the page. Expected errors are still recorded and counted, but they
// stay out of "Needs attention", the open-issue counts, the emails and the
// auto-fix queue until they spike — a burst of failed sign-ins is credential
// stuffing, and a burst of 429s or 502s means the app is overloaded.
//
// It is a leaf package on purpose: internal/ai imports internal/grouping, so
// the class constants and the promotion arithmetic have to live somewhere both
// (and internal/alerts, which must not import ai either) can reach.
package triage

// The classes an issue can hold. Stored in issues.triage, except Unknown,
// which is never stored: it means the catalog recognised nothing, so an
// existing class is left alone.
const (
	Real     = "real"
	Expected = "expected"
	Load     = "load"
	Unknown  = "unknown"
)

// Why an expected issue was put back in the main list. Stored in
// issues.promoted_reason; "" means it wasn't.
const (
	ReasonCredentialStuffing = "credential_stuffing"
	ReasonRateLimited        = "rate_limited"
	ReasonOverload           = "overload"
	ReasonSpike              = "spike"
)

// Promotion thresholds. All rates are per hour, measured over the last
// complete hour so a partial bucket never understates one.
const (
	// MinEvents: never promote on a handful, whatever the ratio.
	MinEvents = 20
	// SpikeRatio: this many times the issue's own trailing 24 h average.
	SpikeRatio = 5.0
	// LoadFloor: for load issues, this many an hour is a problem even when
	// perfectly flat — a service that has been down all day never "spikes".
	LoadFloor = 30
	// AbuseFloor: failed sign-ins an hour before it reads as an attack.
	AbuseFloor = 50
	// AbusePerView: ... and at least this many failures per page view of the
	// same route. 50 failures among 10,000 views is a normal Tuesday; 50
	// among 60 is a script.
	AbusePerView = 0.5
	// CoolOffHours: complete hours under MinEvents before a promoted issue
	// goes back to Expected.
	CoolOffHours = 3
	// ProjectLoadFloor: failed requests an hour across all of a project's
	// load issues, for an outage spread too thin to cross LoadFloor anywhere.
	ProjectLoadFloor = 60
	// ProjectLoadIssues: ... spread over at least this many endpoints.
	ProjectLoadIssues = 3
)

// Signal is one issue's last complete hour, as the triage sweep measured it.
type Signal struct {
	Class string // Real, Expected or Load
	Key   string // the catalog key the class came from
	// LastHour is events in the last complete hour; Baseline is the issue's
	// own trailing 24 h average per hour (the 24 h sum / 24, so a quiet hour
	// counts as zero rather than being left out).
	LastHour int
	Baseline float64
	// Views and Views24h are page views of this issue's route over the same
	// two windows. Per route, not per project: 1,000 failures on /login
	// against 10,000 site-wide views would otherwise look harmless.
	Views, Views24h int64
	// Promoted is the issue's current promoted_reason, and QuietHours the
	// complete hours it has been under MinEvents. Together they hold a
	// promotion through a lull instead of flapping.
	Promoted   string
	QuietHours int
}

// abuseKeys are the errors a script trying passwords produces. A burst of
// these is credential stuffing rather than a change in the app.
var abuseKeys = map[string]bool{
	"auth.invalid_credentials": true,
	"auth.user_exists":         true,
}

// rateLimitKeys are refusals by a service the app calls, as opposed to that
// service being down.
var rateLimitKeys = map[string]bool{
	"net.rate_limited":      true,
	"auth.rate_limit":       true,
	"auth.email_rate_limit": true,
}

// Promote returns why an issue belongs in the main list, or "" to leave it in
// Expected.
func Promote(s Signal) string {
	if s.Class == Real || s.Class == "" {
		return "" // real issues are already there
	}
	if s.LastHour < MinEvents {
		// Quiet. Hold an existing promotion through a lull: an outage that
		// comes and goes shouldn't flap in and out of the list, and the
		// founder shouldn't get a second email when it returns.
		if s.Promoted != "" && s.QuietHours < CoolOffHours {
			return s.Promoted
		}
		return ""
	}

	switch {
	// Credential stuffing is NOT gated on traffic. A bot driving the login
	// page in a headless browser loads the page too, so views rise with the
	// failures; gating on that would suppress the very attack this is for.
	// The per-view ratio is what separates an attack from a busy hour.
	case abuseKeys[s.Key] && s.LastHour >= AbuseFloor && abusiveRate(s):
		return ReasonCredentialStuffing
	case s.Class == Load && s.LastHour >= LoadFloor:
		if rateLimitKeys[s.Key] {
			return ReasonRateLimited
		}
		return ReasonOverload
	// A plain spike, but only if the app didn't simply get busier.
	case spiking(s) && !Busier(s):
		return ReasonSpike
	}
	return ""
}

// abusiveRate reports whether the failures are dense against the route's own
// traffic. With no page views at all (a server-side SDK, or an SPA that never
// reported the route) the count alone has to carry it.
func abusiveRate(s Signal) bool {
	if s.Views <= 0 {
		return true
	}
	return float64(s.LastHour)/float64(s.Views) >= AbusePerView
}

func spiking(s Signal) bool {
	return s.Baseline > 0 && float64(s.LastHour) >= SpikeRatio*s.Baseline
}

// Busier reports whether the route's own traffic rose as much as the errors
// did, which makes a spike a busy hour rather than something new. It never
// suppresses credential stuffing (see Promote).
func Busier(s Signal) bool {
	hourly := float64(s.Views24h) / 24
	return hourly > 0 && float64(s.Views) >= SpikeRatio*hourly
}

// Demote reports whether a promoted issue has been quiet long enough to go
// back to Expected. Deliberately rate-based, not trend-based: an outage that
// stops getting worse is still an outage.
func Demote(s Signal) bool {
	return s.Promoted != "" && s.LastHour < MinEvents && s.QuietHours >= CoolOffHours
}
