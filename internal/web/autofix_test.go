package web_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/yourname/fixassist/internal/auth"
	"github.com/yourname/fixassist/internal/autofix"
	"github.com/yourname/fixassist/internal/projects"
	"github.com/yourname/fixassist/internal/web"
)

// Auto-fix on the dashboard: the Setup switch, the issue page, the signed
// email link (GET never approves), and staff can't start code on a
// founder's computer.
func TestAutofixDashboard(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	secret := []byte("test-secret-test-secret-test-secret")
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	as := &auth.Service{Pool: f.pool, Sender: f.mail, BaseURL: srv.URL}
	(&web.App{Pool: f.pool, Auth: as, Projects: &projects.Service{Pool: f.pool}, IngestBase: srv.URL, BaseURL: srv.URL,
		Secret: secret, Staff: []string{"ops@example.com"}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Register(mux)
	signIn := func(email string) (*http.Client, string) {
		link, err := as.AdminLink(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		c := client(t)
		resp, _ := c.PostForm(srv.URL+"/auth/magic", url.Values{"token": {reToken.FindStringSubmatch(link)[1]}})
		m := reCSRF.FindStringSubmatch(body(t, resp))
		if m == nil {
			t.Fatal("no csrf")
		}
		return c, m[1]
	}
	founder, csrf := signIn("founder@example.com")
	var orgID int64
	_ = f.pool.QueryRow(ctx, "select m.org_id from memberships m join users u on u.id = m.user_id where u.email = 'founder@example.com'").Scan(&orgID)
	p, err := (&projects.Service{Pool: f.pool}).Create(ctx, projects.CreateParams{OrgID: orgID, Name: "shop", Agent: "cursor", Backend: "unknown"})
	if err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("%s/projects/%d", srv.URL, p.ID)

	// No daemon yet: the switch can't be turned on.
	resp, _ := founder.Get(base + "/setup")
	b := body(t, resp)
	for _, want := range []string{`id="autofix"`, "No computer connected yet", "Get my install command", "fixassist add --server " + srv.URL, "irm " + srv.URL + "/install/fixassist.ps1 | iex", "curl -fsSL " + srv.URL + "/install/fixassist.sh | sh", `href="/download/fixassist/fixassist-windows-amd64.exe"`, `name="enabled"  disabled`} {
		if !strings.Contains(b, want) {
			t.Errorf("setup missing %q", want)
		}
	}

	var issueID, sid, tokenID int64
	_ = f.pool.QueryRow(ctx, `insert into issues (project_id, fingerprint, kind, signature, title, route, status, first_seen_at, last_seen_at, event_count)
		values ($1, 'fp', 'net', 'sig', 'Checkout fails', '/checkout', 'explained', now(), now(), 3) returning id`, p.ID).Scan(&issueID)
	_ = f.pool.QueryRow(ctx, `insert into fix_suggestions (issue_id, origin, prompt_version, target_agent, severity, title, what_broke, who_is_affected, fix_prompt, how_to_check)
		values ($1, 'catalog', 'v1', 'cursor', 'high', 'Checkout fails', 'w', 'w', 'p', 'c') returning id`, issueID).Scan(&sid)
	_ = f.pool.QueryRow(ctx, `insert into agent_tokens (project_id, name, token_hash, prefix) values ($1, 'laptop', 'h', 'fa_x') returning id`, p.ID).Scan(&tokenID)
	if _, err := f.pool.Exec(ctx, `insert into agent_daemons (token_id, project_id, hostname) values ($1, $2, 'my-laptop')`, tokenID, p.ID); err != nil {
		t.Fatal(err)
	}

	issueURL := fmt.Sprintf("%s/issues/%d", base, issueID)
	resp, _ = founder.Get(issueURL)
	if b := body(t, resp); !strings.Contains(b, "Set up auto-fix") {
		t.Error("issue page doesn't offer setting up auto-fix")
	}
	// Starting it while off is refused.
	resp, _ = founder.PostForm(issueURL+"/autofix", url.Values{"csrf": {csrf}})
	if body(t, resp); resp.StatusCode != http.StatusConflict {
		t.Errorf("start while off: %d", resp.StatusCode)
	}

	resp, _ = founder.PostForm(base+"/autofix", url.Values{"csrf": {csrf}, "enabled": {"on"}, "rule": {"off"}})
	if b := body(t, resp); !strings.Contains(b, "my-laptop") || !strings.Contains(b, `name="enabled" checked`) {
		t.Errorf("setup after enabling: %d", resp.StatusCode)
	}

	// The "auto" rule and its threshold. Saving the form again without the
	// threshold (or toggling something else) keeps both: an "auto" page
	// that rendered "Ask me" selected would turn the rule off on the next Save.
	resp, _ = founder.PostForm(base+"/autofix", url.Values{"csrf": {csrf}, "enabled": {"on"}, "rule": {"auto"}, "impact_min": {"12"}})
	if b := body(t, resp); !strings.Contains(b, `value="auto" selected`) || strings.Contains(b, `value="off" selected`) || !strings.Contains(b, `name="impact_min" value="12"`) {
		t.Errorf("setup after choosing auto: %d", resp.StatusCode)
	}
	resp, _ = founder.PostForm(base+"/autofix", url.Values{"csrf": {csrf}, "enabled": {"on"}, "rule": {"auto"}, "autoupdate": {"on"}})
	if b := body(t, resp); !strings.Contains(b, `value="auto" selected`) || !strings.Contains(b, `name="impact_min" value="12"`) {
		t.Errorf("auto or its threshold lost on the next save: %d", resp.StatusCode)
	}
	for _, bad := range []string{"0", "abc", "100001"} {
		resp, _ = founder.PostForm(base+"/autofix", url.Values{"csrf": {csrf}, "enabled": {"on"}, "rule": {"off"}, "impact_min": {bad}})
		if body(t, resp); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("impact_min %q: %d", bad, resp.StatusCode)
		}
	}
	var rule string
	_ = f.pool.QueryRow(ctx, "select autofix_rule from projects where id = $1", p.ID).Scan(&rule)
	if rule != "auto" {
		t.Errorf("a refused threshold changed the rule to %q", rule)
	}

	// The agent: its question (its own words, escaped) with an answer form,
	// its decisions (not its lookups), and the founder's answer as news.
	resp, _ = founder.PostForm(base+"/autofix", url.Values{"csrf": {csrf}, "enabled": {"on"}, "rule": {"agent"}})
	if b := body(t, resp); !strings.Contains(b, `value="agent" selected`) || !strings.Contains(b, "No computer running fixassist") {
		t.Errorf("setup after choosing the agent: %d", resp.StatusCode)
	}
	var sessionID, questionID int64
	_ = f.pool.QueryRow(ctx, `insert into agent_sessions (project_id, key_hash, expires_at, outcome) values ($1, 'k', now(), 'Sent a fixer for checkout.') returning id`, p.ID).Scan(&sessionID)
	_ = f.pool.QueryRow(ctx, `insert into agent_questions (project_id, issue_id, session_id, question) values ($1, $2, $3, 'Should <b>checkout</b> accept 0?') returning id`, p.ID, issueID, sessionID).Scan(&questionID)
	for _, a := range []struct {
		tool   string
		reason string
	}{{"get_issue", "looking"}, {"start_fix", "Checkout fails for 6 people."}} {
		if _, err := f.pool.Exec(ctx, `insert into agent_actions (project_id, session_id, tool, issue_id, reason, result) values ($1, $2, $3, $4, $5, 'ok')`, p.ID, sessionID, a.tool, issueID, a.reason); err != nil {
			t.Fatal(err)
		}
	}
	resp, _ = founder.Get(base + "/setup")
	agentPage := body(t, resp)
	for _, want := range []string{"Should &lt;b&gt;checkout&lt;/b&gt; accept 0?", fmt.Sprintf("/agent/questions/%d/answer", questionID), "Checkout fails for 6 people.", "Sent a fixer for checkout."} {
		if !strings.Contains(agentPage, want) {
			t.Errorf("setup page missing %q", want)
		}
	}
	if strings.Contains(agentPage, ">looking<") {
		t.Error("the agent's lookups are listed as decisions")
	}
	answer := fmt.Sprintf("%s/agent/questions/%d/answer", base, questionID)
	resp, _ = founder.PostForm(answer, url.Values{"csrf": {csrf}, "answer": {"Yes, free orders are fine."}})
	if b := body(t, resp); !strings.Contains(b, "Your answer:") || !strings.Contains(b, "Yes, free orders are fine.") {
		t.Errorf("after answering: %d", resp.StatusCode)
	}
	var news bool
	_ = f.pool.QueryRow(ctx, "select agent_news_at is not null from projects where id = $1", p.ID).Scan(&news)
	if !news {
		t.Error("the answer isn't news for the agent")
	}
	resp, _ = founder.PostForm(answer, url.Values{"csrf": {csrf}, "answer": {"Changed my mind."}})
	if body(t, resp); resp.StatusCode != http.StatusConflict {
		t.Errorf("answered twice: %d", resp.StatusCode)
	}

	// The second opt-in: kept only with the agent rule.
	resp, _ = founder.PostForm(base+"/autofix", url.Values{"csrf": {csrf}, "enabled": {"on"}, "rule": {"agent"}, "agent_merge": {"on"}})
	if b := body(t, resp); !strings.Contains(b, `name="agent_merge" checked`) {
		t.Errorf("agent merge opt-in not kept: %d", resp.StatusCode)
	}
	resp, _ = founder.PostForm(base+"/autofix", url.Values{"csrf": {csrf}, "enabled": {"on"}, "rule": {"auto"}, "agent_merge": {"on"}})
	if b := body(t, resp); strings.Contains(b, `name="agent_merge" checked`) {
		t.Error("agent merge kept without the agent rule")
	}
	// The operators' global stop shows, with its reason.
	if err := autofix.SetStopped(ctx, f.pool, true, "Checking a bad merge", "ops@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	resp, _ = founder.Get(base + "/setup")
	if b := body(t, resp); !strings.Contains(b, "data-autonomy-stopped") || !strings.Contains(b, "Checking a bad merge") {
		t.Error("the global stop isn't shown on Setup")
	}
	if err := autofix.SetStopped(ctx, f.pool, false, "", "ops@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}

	// Risky paths: one per line, refused when malformed.
	resp, _ = founder.PostForm(base+"/autofix/risky", url.Values{"csrf": {csrf}, "paths": {"*auth*\r\n\nsrc/payments/**\n"}})
	if b := body(t, resp); !strings.Contains(b, "*auth*\nsrc/payments/**</textarea>") {
		t.Errorf("risky paths after saving: %d", resp.StatusCode)
	}
	resp, _ = founder.PostForm(base+"/autofix/risky", url.Values{"csrf": {csrf}, "paths": {"["}})
	if body(t, resp); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a malformed pattern: %d", resp.StatusCode)
	}

	// The issue page shows why a pull request needs the founder, escaped:
	// the reasons quote code from the diff.
	var reviewed int64
	_ = f.pool.QueryRow(ctx, `insert into issues (project_id, fingerprint, kind, signature, title, route, status, first_seen_at, last_seen_at, event_count)
		values ($1, 'fp-review', 'net', 'sig', 'Signup fails', '/signup', 'explained', now(), now(), 3) returning id`, p.ID).Scan(&reviewed)
	if _, err := f.pool.Exec(ctx, `insert into fix_suggestions (issue_id, origin, prompt_version, target_agent, severity, title, what_broke, who_is_affected, fix_prompt, how_to_check)
		values ($1, 'catalog', 'v1', 'cursor', 'high', 'Signup fails', 'w', 'w', 'p', 'c')`, reviewed); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into autofix_runs (project_id, issue_id, state, approved_by, pr_url, review_status, review_notes)
		values ($1, $2, 'awaiting_merge_approval', 'agent', 'https://github.com/acme/shop/pull/1', 'needs_person', $3)`,
		p.ID, reviewed, []string{`Adds a URL (src/a.ts: "<img src=x>").`}); err != nil {
		t.Fatal(err)
	}
	resp, _ = founder.Get(fmt.Sprintf("%s/issues/%d", base, reviewed))
	if b := body(t, resp); !strings.Contains(b, "Read this one yourself") || !strings.Contains(b, "&lt;img src=x&gt;") || strings.Contains(b, "<img src=x>") {
		t.Errorf("issue page safety verdict: %d", resp.StatusCode)
	}

	// A merged fix being rolled back: the issue page says so and links the revert.
	var undone int64
	_ = f.pool.QueryRow(ctx, `insert into issues (project_id, fingerprint, kind, signature, title, route, status, first_seen_at, last_seen_at, event_count)
		values ($1, 'fp-undo', 'net', 'sig', 'Login fails', '/login', 'verifying', now(), now(), 3) returning id`, p.ID).Scan(&undone)
	if _, err := f.pool.Exec(ctx, `insert into fix_suggestions (issue_id, origin, prompt_version, target_agent, severity, title, what_broke, who_is_affected, fix_prompt, how_to_check)
		values ($1, 'catalog', 'v1', 'cursor', 'high', 'Login fails', 'w', 'w', 'p', 'c')`, undone); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into autofix_runs (project_id, issue_id, state, approved_by, pr_url, merged_at, rollback_signal, rollback_signal_note,
		rollback_state, rollback_by, rollback_reason, rollback_pr_url, rollback_auto_merge)
		values ($1, $2, 'merged', 'agent', 'https://github.com/acme/shop/pull/2', now(), 'came_back', 'The error came back after the fix was merged.',
		'pr_opened', 'agent', 'The fix did not stop the error.', 'https://github.com/acme/shop/pull/3', false)`, p.ID, undone); err != nil {
		t.Fatal(err)
	}
	// Without required checks it doesn't promise an automatic merge.
	resp, _ = founder.Get(fmt.Sprintf("%s/issues/%d", base, undone))
	if b := body(t, resp); !strings.Contains(b, "The revert is open</b>: your branch doesn't require checks, so merge it on GitHub") ||
		strings.Contains(b, "merges once your checks pass") || !strings.Contains(b, "https://github.com/acme/shop/pull/3") {
		i := strings.Index(b, "data-rollback")
		t.Errorf("issue page rollback: %d %q", resp.StatusCode, b[max(i, 0):min(max(i, 0)+400, len(b))])
	}

	resp, _ = founder.PostForm(base+"/autofix", url.Values{"csrf": {csrf}, "enabled": {"on"}, "rule": {"off"}})
	body(t, resp)

	// A waiting run, approved from the email link.
	var runID int64
	_ = f.pool.QueryRow(ctx, `insert into autofix_runs (project_id, issue_id, suggestion_id, state) values ($1, $2, $3, 'pending_approval') returning id`, p.ID, issueID, sid).Scan(&runID)
	link := web.AutofixLink(srv.URL, secret, runID, time.Now())
	anon := client(t)
	resp, _ = anon.Get(link)
	if b := body(t, resp); resp.StatusCode != 200 || !strings.Contains(b, "Yes, auto-fix it") {
		t.Fatalf("confirm page: %d %s", resp.StatusCode, b)
	}
	state := func() string {
		var s string
		_ = f.pool.QueryRow(ctx, "select state from autofix_runs where id = $1", runID).Scan(&s)
		return s
	}
	if state() != "pending_approval" {
		t.Fatal("GET approved the run")
	}
	for _, bad := range []string{strings.Replace(link, fmt.Sprintf("/a/%d?", runID), fmt.Sprintf("/a/%d?", runID+1), 1),
		web.AutofixLink(srv.URL, secret, runID, time.Now().Add(-8*24*time.Hour))} {
		resp, _ := anon.PostForm(strings.Split(bad, "?")[0], parseQuery(t, bad))
		if body(t, resp); resp.StatusCode != 400 {
			t.Errorf("bad link accepted: %d", resp.StatusCode)
		}
	}
	resp, _ = anon.PostForm(strings.Split(link, "?")[0], parseQuery(t, link))
	if b := body(t, resp); !strings.Contains(b, "Approved.") || state() != "approved" {
		t.Fatalf("submit: %s state=%s", b, state())
	}
	resp, _ = anon.PostForm(strings.Split(link, "?")[0], parseQuery(t, link))
	if b := body(t, resp); !strings.Contains(b, "already approved") {
		t.Errorf("second submit: %s", b)
	}

	// The issue page follows it, and can cancel it.
	resp, _ = founder.Get(issueURL)
	if b := body(t, resp); !strings.Contains(b, "Approved, waiting for the daemon") || !strings.Contains(b, fmt.Sprintf("/autofix/%d/reject", runID)) {
		t.Error("issue page doesn't show the approved run")
	}

	// Staff can't touch auto-fix on another account's app, even where they
	// otherwise have access (403 from autofixProject, or 404 when staff
	// access is read-only).
	staff, staffCSRF := signIn("ops@example.com")
	blocked := func(code int) bool { return code == http.StatusForbidden || code == http.StatusNotFound }
	resp, _ = staff.PostForm(fmt.Sprintf("%s/autofix/%d/reject", base, runID), url.Values{"csrf": {staffCSRF}})
	if body(t, resp); !blocked(resp.StatusCode) || state() != "approved" {
		t.Errorf("staff reject: %d state=%s", resp.StatusCode, state())
	}
	resp, _ = staff.PostForm(base+"/autofix", url.Values{"csrf": {staffCSRF}})
	if body(t, resp); !blocked(resp.StatusCode) {
		t.Errorf("staff switch: %d", resp.StatusCode)
	}

	resp, _ = founder.PostForm(fmt.Sprintf("%s/autofix/%d/reject", base, runID), url.Values{"csrf": {csrf}})
	if body(t, resp); state() != "rejected" {
		t.Errorf("reject: state=%s", state())
	}
	// Started again from the issue page.
	resp, _ = founder.PostForm(issueURL+"/autofix", url.Values{"csrf": {csrf}})
	if b := body(t, resp); !strings.Contains(b, "Approved, waiting for the daemon") {
		t.Errorf("start: %d", resp.StatusCode)
	}
	if b := body(t, resp); strings.Contains(b, "Your daemon is connected, but") {
		t.Error("nothing holds the run, but the page says something does")
	}

	// The daemon is polling but the server won't hand the run out: the page
	// says why instead of "waiting for the daemon".
	held := func(why, setup string) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, setup, p.ID); err != nil {
			t.Fatal(err)
		}
		resp, _ := founder.Get(issueURL)
		if b := body(t, resp); !strings.Contains(b, why) {
			t.Errorf("held run: page doesn't say %q", why)
		}
	}
	held("auto-fix is turned off", `update projects set autofix_enabled = false where id = $1`)
	if _, err := f.pool.Exec(ctx, `update projects set autofix_enabled = true where id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	// A run on another issue is in progress.
	held("working on another fix first", `with other as (
		insert into issues (project_id, fingerprint, kind, signature, title, route, status, first_seen_at, last_seen_at, event_count)
		values ($1, 'fp2', 'net', 'sig2', 'Login fails', '/login', 'explained', now(), now(), 1) returning id, project_id)
		insert into autofix_runs (project_id, issue_id, state, claimed_at) select project_id, id, 'claimed', now() from other`)
	if _, err := f.pool.Exec(ctx, `update autofix_runs set state = 'failed' where project_id = $1 and state = 'claimed'`, p.ID); err != nil {
		t.Fatal(err)
	}
	// No daily limit: many fixes today don't hold the next one.
	if _, err := f.pool.Exec(ctx, `insert into autofix_runs (project_id, issue_id, state, claimed_at)
		select project_id, issue_id, 'failed', now() from autofix_runs, generate_series(1, 9)
		where project_id = $1 and state = 'failed'`, p.ID); err != nil {
		t.Fatal(err)
	}
	resp, _ = founder.Get(issueURL)
	if b := body(t, resp); strings.Contains(b, "Your daemon is connected, but") {
		t.Error("ten fixes today hold the next one")
	}

	// Setup lists the runs 10 at a time, newest first.
	var total int
	_ = f.pool.QueryRow(ctx, `select count(*) from autofix_runs where project_id = $1`, p.ID).Scan(&total)
	if total <= web.RunsPerPage {
		t.Fatalf("only %d runs: the pager isn't exercised", total)
	}
	resp, _ = founder.Get(base + "/setup")
	if b := body(t, resp); !strings.Contains(b, fmt.Sprintf("1–%d of %d", web.RunsPerPage, total)) || !strings.Contains(b, `href="?runs=2#autofix"`) {
		t.Errorf("setup page 1 has no pager")
	}
	resp, _ = founder.Get(base + "/setup?runs=2")
	if b := body(t, resp); !strings.Contains(b, fmt.Sprintf("%d–%d of %d", web.RunsPerPage+1, min(total, 2*web.RunsPerPage), total)) || !strings.Contains(b, `href="?#autofix"`) {
		t.Errorf("setup page 2 is wrong")
	}
}
