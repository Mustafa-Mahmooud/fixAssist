package ai

import (
	"testing"

	"github.com/yourname/fixassist/internal/triage"
)

// The traps: a status code never settles whether something is broken, and for
// 400 and 429 alike the answer depends on which catalog entry matches first.
func TestTriage(t *testing.T) {
	const sb = "https://abc.supabase.co"
	cases := []struct {
		name  string
		c     *Context
		key   string
		class string
	}{
		// --- 400 means nothing on its own ---
		{"a wrong password is normal",
			netC("/login", "POST", sb+"/auth/v1/token?grant_type=password", 400,
				`{"code":"invalid_credentials","message":"Invalid login credentials"}`, ""),
			"auth.invalid_credentials", triage.Expected},
		// Same code, same status, opposite verdict: the catalog checks the
		// refresh-token wording first on purpose, and so must triage.
		{"a stale session behind the same invalid_grant is a bug",
			netC("/", "POST", sb+"/auth/v1/token?grant_type=refresh_token", 400,
				`{"error":"invalid_grant","error_description":"Invalid Refresh Token: Already Used"}`, ""),
			"auth.refresh_token", triage.Real},
		{"400 value too long is a bug",
			netC("/profile", "POST", sb+"/rest/v1/profiles", 400,
				`{"code":"22001","message":"value too long for type character varying(50)","details":null,"hint":null}`, ""),
			"pg.value_too_long", triage.Real},
		{"400 missing column is a bug",
			netC("/profile", "PATCH", sb+"/rest/v1/profiles", 400,
				`{"code":"PGRST204","message":"Could not find the 'nickname' column of 'profiles' in the schema cache","details":null,"hint":null}`, ""),
			"pg.column_missing", triage.Real},

		// --- 401/403/404/406 likewise ---
		{"403 row-level security is a bug",
			netC("/notes", "POST", sb+"/rest/v1/notes", 403,
				`{"code":"42501","message":"new row violates row-level security policy for table \"notes\"","details":null,"hint":null}`, ""),
			"pg.rls_denied", triage.Real},
		{"401 row-level security is the same bug",
			netC("/notes", "POST", sb+"/rest/v1/notes", 401,
				`{"code":"42501","message":"new row violates row-level security policy for table \"notes\"","details":null,"hint":null}`, ""),
			"pg.rls_denied", triage.Real},
		{"406 from .single() with no rows is a bug",
			netC("/order", "GET", sb+"/rest/v1/orders?id=eq.7", 406,
				`{"code":"PGRST116","message":"JSON object requested, multiple (or no) rows returned","details":"Results contain 0 rows","hint":null}`, ""),
			"pg.single_row", triage.Real},

		// --- 429 is as unreliable as 400 ---
		{"a third-party 429 is a limit",
			netC("/chat", "POST", "https://api.example.com/v1/items", 429, `{"message":"Too many requests"}`, ""),
			"net.rate_limited", triage.Load},
		{"supabase's request rate limit is a limit",
			netC("/login", "POST", sb+"/auth/v1/token?grant_type=password", 429,
				`{"code":"over_request_rate_limit","message":"Request rate limit reached"}`, ""),
			"auth.rate_limit", triage.Load},
		{"supabase's email rate limit is a limit",
			netC("/signup", "POST", sb+"/auth/v1/signup", 429,
				`{"code":"over_email_send_rate_limit","message":"Email rate limit exceeded"}`, ""),
			"auth.email_rate_limit", triage.Load},

		// --- load ---
		{"503 is load",
			netC("/", "GET", "https://api.example.com/health", 503, "", ""),
			"net.gateway", triage.Load},

		// --- browser noise ---
		{"a cancelled request is noise",
			jsC("/search", "AbortError", "signal is aborted without reason"),
			"noise.aborted", triage.Expected},
		{"a resize observer warning is noise",
			jsC("/", "Error", "ResizeObserver loop completed with undelivered notifications."),
			"noise.resize_observer", triage.Expected},

		// --- too little to tell ---
		// An XHR with responseType "json" sends no body, so the same wrong
		// password arrives as a bare 400. Guessing "real" here would ratchet
		// the whole issue and defeat the feature for every XHR-based app.
		{"a bare 400 with no body classifies nothing",
			netC("/login", "POST", sb+"/auth/v1/token?grant_type=password", 400, "", ""),
			"", triage.Unknown},

		// --- the test error stays visible ---
		{"the setup test error is real so onboarding can link to it",
			jsC("/", "Error", "Fix Assistant test"), "setup.test_error", triage.Real},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			class, key := triageOf(tc.c)
			if key != tc.key {
				t.Errorf("key = %q, want %q", key, tc.key)
			}
			if class != tc.class {
				t.Errorf("class = %q, want %q (key %q)", class, tc.class, key)
			}
		})
	}
}

// Every key classByKey and lowSeverityButReal name must exist in the catalog.
// Without this, renaming a catalog entry silently turns an expected error back
// into a real one and nobody notices until the list fills up again.
func TestTriageKeysExist(t *testing.T) {
	known := map[string]bool{}
	for _, e := range catalog {
		known[e.key] = true
	}
	for key := range classByKey {
		if !known[key] {
			t.Errorf("classByKey has %q, which is not a catalog key", key)
		}
	}
	for key := range lowSeverityButReal {
		if !known[key] {
			t.Errorf("lowSeverityButReal has %q, which is not a catalog key", key)
		}
	}
}

// The catalog has always rated benign errors "low". Any entry it rates low is
// a candidate for Expected, so a new one has to be classified here or named as
// a deliberate exception — otherwise it quietly keeps cluttering the list,
// which is the whole problem this feature exists to fix.
func TestExpectedCoversLowSeverity(t *testing.T) {
	for _, tc := range catalogMoreCases() {
		s := explainCore(tc.c)
		if s.Severity != "low" || s.CatalogKey == "" {
			continue
		}
		if classByKey[s.CatalogKey] == triage.Expected || lowSeverityButReal[s.CatalogKey] {
			continue
		}
		t.Errorf("%s: catalog rates %q low, but it is neither expected nor listed in "+
			"lowSeverityButReal — decide which it is", tc.name, s.CatalogKey)
	}
}

// Triage runs the match functions without the volume numbers the analyzer
// has. That is only sound because no match function reads them, so the two
// paths must agree on every case the catalog is tested with.
func TestTriageMatchesExplain(t *testing.T) {
	for _, tc := range catalogMoreCases() {
		_, key := triageOf(tc.c)
		if want := explainCore(tc.c).CatalogKey; key != want {
			t.Errorf("%s: triage matched %q, explain matched %q", tc.name, key, want)
		}
	}
}

// Unknown must never reach the database: the column's check constraint
// forbids it, and UpsertIssue maps it to real in its VALUES clause.
func TestUnknownIsNotAStoredClass(t *testing.T) {
	for _, c := range classByKey {
		if c != triage.Expected && c != triage.Load {
			t.Errorf("classByKey holds %q; only expected and load belong there", c)
		}
	}
}
