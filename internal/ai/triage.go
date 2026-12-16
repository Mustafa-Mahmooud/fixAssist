package ai

import "github.com/yourname/fixassist/internal/triage"

// Triage classifies one stored event without explaining it: it runs the
// catalog's match functions only and maps the matching key to a triage class.
// It needs no database and no volume numbers, so grouping can call it on a
// single event as it arrives.
//
// It returns triage.Unknown and "" when nothing matches, which leaves an
// issue's existing class alone rather than guessing. That matters for events
// the browser sent without a response body (an XHR with responseType "json"),
// which carry too little to classify.
func Triage(kind string, payload []byte) (class, catalogKey string) {
	c := &Context{Kind: kind}
	c.AddSample(payload)
	return triageOf(c)
}

// triageOf is Triage over an already-built context, so the catalog tests can
// reuse their own cases. It mirrors explainCore's loop exactly: the catalog is
// ordered and the first match wins.
func triageOf(c *Context) (class, catalogKey string) {
	for _, e := range catalog {
		if e.match(c) {
			return ClassForKey(e.key), e.key
		}
	}
	return triage.Unknown, ""
}

// ClassForKey maps a catalog key to its triage class. Anything not listed is
// real, which is the fail-safe direction: an error nobody has classified shows
// up in "Needs attention" rather than being hidden.
func ClassForKey(key string) string {
	if c, ok := classByKey[key]; ok {
		return c
	}
	return triage.Real
}

// classByKey is every error that is NOT a bug in the founder's app.
//
// The expected ones are mostly the entries the catalog itself already rates
// "low" severity — it has always known a wrong password isn't a defect; that
// rating just never reached the issue list. See TestExpectedCoversLowSeverity,
// which fails if a new low-severity entry is added without a decision here.
var classByKey = map[string]string{
	// --- Expected: the visitor did something, and the app behaved ---
	"auth.invalid_credentials": triage.Expected, // typed a wrong email or password
	"auth.same_password":       triage.Expected, // "new password must be different"
	"auth.user_exists":         triage.Expected, // signing up with an email they already used
	"auth.email_not_confirmed": triage.Expected, // hasn't clicked the confirmation link yet
	"fb.auth_credentials":      triage.Expected, // Firebase: wrong email or password
	"fb.auth_email_in_use":     triage.Expected, // Firebase: email already registered
	"fb.popup":                 triage.Expected, // closed the sign-in popup
	"srv.concurrency":          triage.Expected, // the row changed while they were editing

	// --- Expected: browser noise the app can't do anything about ---
	"noise.aborted":         triage.Expected, // AbortError: navigated away mid-request
	"noise.resize_observer": triage.Expected, // harmless layout warning
	"noise.script_error":    triage.Expected, // cross-origin script, details hidden

	// --- Load and limits: real, but only when sustained or spiking ---
	// One of these on its own is weather. A flat hour of them is an outage,
	// which is why they promote on an absolute floor and not on a ratio.
	"net.gateway":           triage.Load, // 502/503/504: something behind the app is down
	"net.rate_limited":      triage.Load, // 429 from a service the app calls
	"auth.rate_limit":       triage.Load, // Supabase over_request_rate_limit
	"auth.email_rate_limit": triage.Load, // Supabase over_email_send_rate_limit
	"net.payload_too_large": triage.Load, // 413
	"srv.outbound_timeout":  triage.Load, // an upstream call timed out
	"pg.timeout":            triage.Load, // 57014 statement timeout
}

// lowSeverityButReal are the entries the catalog rates "low" that are still
// the founder's to fix. Listing them here is what lets
// TestExpectedCoversLowSeverity be strict about everything else.
var lowSeverityButReal = map[string]bool{
	// Sent on purpose from the Setup page. It must stay real: the onboarding
	// checklist links the founder to this very issue ("See your first issue")
	// and polls until it exists, so hiding it would hang that flow. It is
	// already kept out of email by CheckInstant.
	"setup.test_error": true,
	// A rejected sign-up is a lost customer, not just a visitor's typo: the
	// app should show its password rules before they submit. Low volume, so
	// it never floods the list. Supabase's auth.weak_password is rated
	// medium for the same situation, so real keeps the two backends
	// consistent.
	"fb.auth_weak_password": true,
	// The app asks for page 5 of 3 and gets an error instead of an empty list.
	// The visitor did nothing wrong -- the pagination keeps requesting pages
	// past the end, which is the app's bug and has a concrete fix.
	"pg.range": true,
}

// Deliberately real, though it is tempting to call it expected:
//
//   - auth.link_expired — an old magic link usually is the visitor's own doing,
//     but the same entry matches the PKCE "opened the link in a different
//     browser" bug, which is the app's. Expected issues never email, so a
//     misclassification here would be silent; real is the recoverable mistake.
//   - js.chunk_load — stale code after a deploy looks routine, but it breaks
//     the page for anyone with a tab open and has a concrete fix.
//   - pg.single_row (406), pg.rls_denied (401/403), pg.column_missing (400) —
//     4xx, and all three are bugs. The status code was never the signal.
