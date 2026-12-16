package web_test

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// The point of the whole feature, end to end through the dashboard: a wrong
// password is counted but kept out of "Needs attention", a real 400 is not,
// and nothing is hidden without saying so.
func TestExpectedTab(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	c, csrf := f.signIn(t, "founder@example.com")

	resp, _ := c.PostForm(f.srv.URL+"/projects", url.Values{
		"csrf": {csrf}, "name": {"Booking app"}, "agent": {"lovable"},
		"backend": {"supabase"}, "domains": {"book.lovable.app"},
	})
	body(t, resp)
	projectPath := strings.TrimSuffix(resp.Request.URL.Path, "/setup")
	var pid int64
	if err := f.pool.QueryRow(ctx, "select id from projects where name = 'Booking app'").Scan(&pid); err != nil {
		t.Fatal(err)
	}

	// A wrong password on the login page outranks a real crash on impact,
	// because /login is a key page: this is exactly why severity alone never
	// cleaned the list up.
	if _, err := f.pool.Exec(ctx, `insert into issues
		(project_id, fingerprint, kind, signature, title, route, first_seen_at, last_seen_at,
		 event_count, user_count, impact_score, triage, triage_key)
		values ($1, 'wrong-pass', 'net', 's', 'POST /auth/v1/token returned 400: Invalid login credentials', '/login',
		        now(), now(), 310, 42, 9, 'expected', 'auth.invalid_credentials'),
		       ($1, 'too-long', 'net', 's', 'POST /rest/v1/profiles returned 400: value too long', '/signup',
		        now(), now(), 4, 2, 6, 'real', 'pg.value_too_long'),
		       ($1, 'gateway', 'net', 's', 'GET api.example.com/items returned 503', '/',
		        now(), now(), 200, 9, 3, 'load', 'net.gateway')`, pid); err != nil {
		t.Fatal(err)
	}

	issues := f.srv.URL + projectPath + "/issues"

	t.Run("needs attention shows only real problems", func(t *testing.T) {
		resp, _ := c.Get(issues)
		b := body(t, resp)
		if !strings.Contains(b, "value too long") {
			t.Error("the real 400 is missing from Needs attention")
		}
		if strings.Contains(b, "Invalid login credentials") {
			t.Error("a wrong password is still in Needs attention")
		}
		if strings.Contains(b, "returned 503") {
			t.Error("an unpromoted load issue is still in Needs attention")
		}
		// Hiding things silently would be worse than the clutter.
		if !strings.Contains(b, "expected behaviour") || !strings.Contains(b, "status=expected") {
			t.Error("Needs attention doesn't say that anything is being kept out")
		}
	})

	t.Run("the expected tab shows them with their counts", func(t *testing.T) {
		resp, _ := c.Get(issues + "?status=expected")
		b := body(t, resp)
		if !strings.Contains(b, "Invalid login credentials") || !strings.Contains(b, "310") {
			t.Error("the wrong-password issue or its count is missing from Expected")
		}
		if !strings.Contains(b, "returned 503") {
			t.Error("the load issue is missing from Expected")
		}
		if strings.Contains(b, "value too long") {
			t.Error("a real issue leaked into Expected")
		}
		if !strings.Contains(b, "Expected") || !strings.Contains(b, "Load or limits") {
			t.Error("class badges are missing")
		}
	})

	t.Run("the open-issue count ignores expected errors", func(t *testing.T) {
		resp, _ := c.Get(f.srv.URL + "/projects")
		b := body(t, resp)
		// One real issue, not three.
		if !strings.Contains(b, ">1<") {
			t.Errorf("the dashboard doesn't show 1 open issue: %s", firstLineWith(b, "open"))
		}
	})

	t.Run("a promoted issue moves into needs attention", func(t *testing.T) {
		if _, err := f.pool.Exec(ctx, `update issues
			set promoted_reason = 'credential_stuffing', promoted_at = now(),
			    promoted_events = 312, promoted_baseline = 4
			where fingerprint = 'wrong-pass'`); err != nil {
			t.Fatal(err)
		}
		resp, _ := c.Get(issues)
		b := body(t, resp)
		if !strings.Contains(b, "Invalid login credentials") || !strings.Contains(b, "Possible attack") {
			t.Error("a promoted issue is not in Needs attention, or has no badge")
		}
		// It must appear in exactly one place.
		resp, _ = c.Get(issues + "?status=expected")
		if b := body(t, resp); strings.Contains(b, "Invalid login credentials") {
			t.Error("a promoted issue is in both Needs attention and Expected")
		}
		// And the issue page should quote the numbers rather than assert.
		var id int64
		_ = f.pool.QueryRow(ctx, "select id from issues where fingerprint = 'wrong-pass'").Scan(&id)
		resp, _ = c.Get(issues + "/" + strconv.FormatInt(id, 10))
		if b := body(t, resp); !strings.Contains(b, "312") || !strings.Contains(b, "about 4 an hour") {
			t.Error("the issue page doesn't quote both numbers behind the promotion")
		}
	})

	t.Run("the founder can overrule the verdict", func(t *testing.T) {
		var id int64
		_ = f.pool.QueryRow(ctx, "select id from issues where fingerprint = 'gateway'").Scan(&id)
		path := issues + "/" + strconv.FormatInt(id, 10)
		resp, _ := c.Get(path)
		b := body(t, resp)
		if !strings.Contains(b, "This is a real problem") {
			t.Fatal("no way to overrule the verdict on an expected issue")
		}
		resp, _ = c.PostForm(path+"/triage", url.Values{"csrf": {reCSRF.FindStringSubmatch(b)[1]}, "triage": {"real"}})
		body(t, resp)

		var class string
		var pinned bool
		var reason string
		_ = f.pool.QueryRow(ctx, "select triage, triage_pinned, promoted_reason from issues where id = $1", id).
			Scan(&class, &pinned, &reason)
		if class != "real" || !pinned {
			t.Errorf("triage = %q pinned = %v, want real and pinned", class, pinned)
		}
		// A pin settles the class; it was never promoted, so there is nothing
		// to carry over. (A pin deliberately does not suppress a future spike --
		// see TestSweepStillPromotesAPinnedIssue.)
		if reason != "" {
			t.Errorf("promoted_reason = %q, want none", reason)
		}
		if b := body(t, mustGet(t, c, issues)); !strings.Contains(b, "returned 503") {
			t.Error("the overruled issue is not in Needs attention")
		}
	})
}

func firstLineWith(b, want string) string {
	for _, l := range strings.Split(b, "\n") {
		if strings.Contains(l, want) {
			return strings.TrimSpace(l)
		}
	}
	return ""
}

func mustGet(t *testing.T, c interface {
	Get(string) (*http.Response, error)
}, u string) *http.Response {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}
