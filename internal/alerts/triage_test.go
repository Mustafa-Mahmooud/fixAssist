package alerts_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/yourname/fixassist/internal/ai"
	"github.com/yourname/fixassist/internal/alerts"
	"github.com/yourname/fixassist/internal/jobs"
	"github.com/yourname/fixassist/internal/projects"
	"github.com/yourname/fixassist/internal/store"
	"github.com/yourname/fixassist/internal/triage"
)

type triageFix struct {
	pool     *pgxpool.Pool
	mail     *memSender
	notifier *alerts.Notifier
	log      *slog.Logger
	project  int64
	// hour is the complete hour the sweep will look at, given now.
	now, hour time.Time
}

func setupTriage(t *testing.T) *triageFix {
	t.Helper()
	url := os.Getenv("FIX_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("FIX_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "drop schema public cascade; create schema public"); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx, pool, log); err != nil {
		t.Fatal(err)
	}
	if err := jobs.RunPartitions(ctx, pool, log, time.Now()); err != nil {
		t.Fatal(err)
	}
	p, err := (&projects.Service{Pool: pool}).Create(ctx, projects.CreateParams{
		Org: "acme", Name: "Booking app", Agent: "lovable", Backend: "supabase"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = pool.Exec(ctx, `with u as (insert into users (email) values ('founder@example.com') returning id)
		insert into memberships (user_id, org_id) select u.id, o.id from u, orgs o where o.name = 'acme'`)

	mail := &memSender{}
	now := time.Now().UTC()
	return &triageFix{
		pool: pool, mail: mail, log: log, project: p.ID, now: now,
		hour: now.Truncate(time.Hour).Add(-time.Hour),
		notifier: &alerts.Notifier{Pool: pool, Sender: mail, BaseURL: "https://fix.example",
			Prompt: ai.PromptForRow, Log: log},
	}
}

// issue inserts one issue and returns its id.
func (f *triageFix) issue(t *testing.T, fp, class, key, title, route string) int64 {
	t.Helper()
	var id int64
	err := f.pool.QueryRow(context.Background(), `insert into issues
		(project_id, fingerprint, kind, signature, title, route, first_seen_at, last_seen_at,
		 event_count, user_count, impact_score, status, triage, triage_key)
		values ($1, $2, 'net', 's', $3, $4, now() - interval '2 days', now(), 1, 1, 3, 'explained', $5, $6)
		returning id`, f.project, fp, title, route, class, key).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// hourly writes one issue_hourly bucket, `back` complete hours before the hour
// the sweep reads (0 = that hour itself).
func (f *triageFix) hourly(t *testing.T, issueID int64, back int, events int) {
	t.Helper()
	_, err := f.pool.Exec(context.Background(),
		`insert into issue_hourly (issue_id, hour, events, users) values ($1, $2, $3, 1)
		 on conflict (issue_id, hour) do update set events = excluded.events`,
		issueID, f.hour.Add(-time.Duration(back)*time.Hour), events)
	if err != nil {
		t.Fatal(err)
	}
}

// views writes n page views of a route inside the hour the sweep reads.
func (f *triageFix) views(t *testing.T, route string, back, n int) {
	t.Helper()
	ts := f.hour.Add(-time.Duration(back)*time.Hour + 30*time.Minute)
	if _, err := f.pool.Exec(context.Background(),
		`insert into pageviews (project_id, ts, route, session_id)
		 select $1, $2, $3, 's' || $4::int || '-' || g from generate_series(1, $5::int) g`,
		f.project, ts, route, back, n); err != nil {
		t.Fatal(err)
	}
}

func (f *triageFix) sweep(t *testing.T) {
	t.Helper()
	if err := jobs.RunTriageSweep(context.Background(), f.pool, f.notifier, f.log, f.now); err != nil {
		t.Fatal(err)
	}
}

func (f *triageFix) reason(t *testing.T, id int64) string {
	t.Helper()
	var r string
	if err := f.pool.QueryRow(context.Background(),
		"select promoted_reason from issues where id = $1", id).Scan(&r); err != nil {
		t.Fatal(err)
	}
	return r
}

// A burst of failed sign-ins denser than the page's own traffic is an attack,
// and the founder hears about it with both numbers.
func TestSweepPromotesCredentialStuffing(t *testing.T) {
	f := setupTriage(t)
	id := f.issue(t, "wrong-pass", triage.Expected, "auth.invalid_credentials",
		"POST /auth/v1/token returned 400: Invalid login credentials", "/login")
	f.hourly(t, id, 0, 312)
	for back := 1; back <= 24; back++ {
		f.hourly(t, id, back, 4) // the usual trickle: baseline 4/hour
	}
	// A bot loads the page too, so views rise with the failures. Gating on
	// traffic would hide exactly this.
	f.views(t, "/login", 0, 340)
	for back := 1; back <= 24; back++ {
		f.views(t, "/login", back, 300)
	}

	f.sweep(t)

	if got := f.reason(t, id); got != triage.ReasonCredentialStuffing {
		t.Fatalf("promoted_reason = %q, want %q", got, triage.ReasonCredentialStuffing)
	}
	if n := scalar(t, f.pool, "select count(*) from alert_log where kind = 'instant'"); n != 1 {
		t.Fatalf("instant alerts = %d, want 1", n)
	}
	m := f.mail.last()
	if !strings.Contains(m.Subject, "trying passwords") {
		t.Errorf("subject = %q, want it to say what is happening", m.Subject)
	}
	if !strings.Contains(m.HTML, "Possible attack") {
		t.Error("the email carries no attack label")
	}
	for _, want := range []string{"312", "about 4 an hour"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("email doesn't quote %q: %s", want, m.Text)
		}
	}
	// The everyday fix prompt ("show a Forgot password? link") is the wrong
	// advice against a script and must not be in this email.
	if strings.Contains(m.Text, "Forgot password") {
		t.Error("the attack email repeats the wrong-password fix prompt")
	}

	// Running again changes nothing and sends nothing: the sweep runs six
	// times an hour.
	f.sweep(t)
	if n := scalar(t, f.pool, "select count(*) from alert_log where kind = 'instant'"); n != 1 {
		t.Errorf("instant alerts = %d after a second sweep, want 1", n)
	}
}

// The same number of failures spread over real traffic is a busy day.
func TestSweepIgnoresBusyLoginPage(t *testing.T) {
	f := setupTriage(t)
	id := f.issue(t, "wrong-pass", triage.Expected, "auth.invalid_credentials",
		"POST /auth/v1/token returned 400: Invalid login credentials", "/login")
	f.hourly(t, id, 0, 60)
	for back := 1; back <= 24; back++ {
		f.hourly(t, id, back, 50)
	}
	f.views(t, "/login", 0, 3000)
	for back := 1; back <= 24; back++ {
		f.views(t, "/login", back, 2800)
	}

	f.sweep(t)

	if got := f.reason(t, id); got != "" {
		t.Errorf("promoted_reason = %q, want it left in Expected", got)
	}
	if n := scalar(t, f.pool, "select count(*) from alert_log"); n != 0 {
		t.Errorf("alerts = %d, want none", n)
	}
}

// A service that has been failing all day never "spikes", so load promotion
// keys on an absolute rate instead.
func TestSweepPromotesFlatOutage(t *testing.T) {
	f := setupTriage(t)
	id := f.issue(t, "gateway", triage.Load, "net.gateway",
		"GET api.example.com/items returned 503", "/orders")
	for back := 0; back <= 24; back++ {
		f.hourly(t, id, back, 200)
	}

	f.sweep(t)

	if got := f.reason(t, id); got != triage.ReasonOverload {
		t.Fatalf("promoted_reason = %q, want %q", got, triage.ReasonOverload)
	}
	if m := f.mail.last(); !strings.Contains(m.Subject, "overloaded") {
		t.Errorf("subject = %q", m.Subject)
	}
}

// An outage split across endpoints: no single issue crosses the floor, but
// the app is plainly struggling.
func TestSweepPromotesProjectWideOverload(t *testing.T) {
	f := setupTriage(t)
	var ids []int64
	for i := 0; i < 4; i++ {
		id := f.issue(t, fmt.Sprintf("gw-%d", i), triage.Load, "net.gateway",
			fmt.Sprintf("GET /api/thing%d returned 503", i), fmt.Sprintf("/api/thing%d", i))
		f.hourly(t, id, 0, 25) // under LoadFloor on its own
		ids = append(ids, id)
	}

	f.sweep(t)

	var promoted int
	for _, id := range ids {
		if f.reason(t, id) == triage.ReasonOverload {
			promoted++
		}
	}
	// Only the worst one, so the founder gets one email with one link.
	if promoted != 1 {
		t.Errorf("%d issues promoted, want exactly 1", promoted)
	}
	if n := scalar(t, f.pool, "select count(*) from alert_log where kind = 'instant'"); n != 1 {
		t.Errorf("instant alerts = %d, want 1", n)
	}
	if m := f.mail.last(); !strings.Contains(m.Text, "100") {
		t.Errorf("the email doesn't quote the app-wide total: %s", m.Text)
	}
}

// Once it goes quiet it goes back, but not before: an outage that stops
// getting worse is still an outage.
func TestSweepDemotesOnlyAfterCoolOff(t *testing.T) {
	f := setupTriage(t)
	id := f.issue(t, "gateway", triage.Load, "net.gateway",
		"GET api.example.com/items returned 503", "/orders")
	for back := 0; back <= 24; back++ {
		f.hourly(t, id, back, 200)
	}
	f.sweep(t)
	if got := f.reason(t, id); got != triage.ReasonOverload {
		t.Fatalf("promoted_reason = %q, want %q", got, triage.ReasonOverload)
	}

	// The attack stops, so last_seen_at stops advancing with it. This is the
	// case the sweep has to keep reaching: an issue outside the active-hour
	// window would never be re-evaluated and would wear its badge for ever.
	if _, err := f.pool.Exec(context.Background(),
		"update issues set last_seen_at = $1 where id = $2", f.hour.Add(-3*time.Hour), id); err != nil {
		t.Fatal(err)
	}

	// Quiet for two of the three cool-off hours: still promoted.
	f.hourly(t, id, 0, 1)
	f.hourly(t, id, 1, 1)
	f.sweep(t)
	if got := f.reason(t, id); got != triage.ReasonOverload {
		t.Errorf("promoted_reason = %q after 2 quiet hours, want it held at %q", got, triage.ReasonOverload)
	}

	// The third quiet hour releases it.
	f.hourly(t, id, 2, 1)
	f.sweep(t)
	if got := f.reason(t, id); got != "" {
		t.Errorf("promoted_reason = %q after the cool-off, want it back in Expected", got)
	}
}

// Expected errors must never email through the ordinary instant path, however
// high their impact.
func TestInstantAlertSkipsExpected(t *testing.T) {
	f := setupTriage(t)
	id := f.issue(t, "wrong-pass", triage.Expected, "auth.invalid_credentials",
		"POST /auth/v1/token returned 400: Invalid login credentials", "/login")
	// Impact 6, well past InstantMinImpact, and a suggestion to paste.
	_, err := f.pool.Exec(context.Background(), `insert into fix_suggestions
		(issue_id, origin, catalog_key, prompt_version, target_agent, severity, title,
		 what_broke, who_is_affected, why, fix_prompt, how_to_check, confidence, attempt)
		values ($1, 'catalog', 'auth.invalid_credentials', 'v1', 'lovable', 'low',
		        'People typed a wrong email or password', 'w', 'a', 'y', 'Forgot password link', 'c', 0.7, 1)`, id)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.pool.Exec(context.Background(), "update issues set impact_score = 6 where id = $1", id)

	res, err := f.notifier.CheckInstant(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if res != alerts.SkipExpected {
		t.Errorf("CheckInstant = %q, want %q", res, alerts.SkipExpected)
	}
	if n := scalar(t, f.pool, "select count(*) from alert_log"); n != 0 {
		t.Errorf("alerts = %d, want none", n)
	}

	// Promoted, the same issue does email.
	_, _ = f.pool.Exec(context.Background(), `update issues set promoted_reason = 'credential_stuffing',
		promoted_events = 312, promoted_baseline = 4 where id = $1`, id)
	if res, err := f.notifier.CheckPromoted(context.Background(), id); err != nil {
		t.Fatal(err)
	} else if res != alerts.SentInstant {
		t.Errorf("CheckPromoted = %q, want %q", res, alerts.SentInstant)
	}
}

// last is the most recent email, for the tests above. (The pipeline test only
// needs count().)
func (m *memSender) last() alerts.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sent) == 0 {
		return alerts.Message{}
	}
	return m.sent[len(m.sent)-1]
}

// Calling something normal settles how it is classified. It is not a request
// to stop hearing about a burst of it -- "Ignore this issue" is that -- and
// the override's own wording promises as much.
func TestSweepStillPromotesAPinnedIssue(t *testing.T) {
	f := setupTriage(t)
	id := f.issue(t, "wrong-pass", triage.Expected, "auth.invalid_credentials",
		"POST /auth/v1/token returned 400: Invalid login credentials", "/login")
	if _, err := f.pool.Exec(context.Background(),
		"update issues set triage_pinned = true where id = $1", id); err != nil {
		t.Fatal(err)
	}
	f.hourly(t, id, 0, 312)
	for back := 1; back <= 24; back++ {
		f.hourly(t, id, back, 4)
	}
	f.views(t, "/login", 0, 340)

	f.sweep(t)

	if got := f.reason(t, id); got != triage.ReasonCredentialStuffing {
		t.Errorf("promoted_reason = %q on a pinned issue, want %q", got, triage.ReasonCredentialStuffing)
	}
	// And the pin still holds the class, so it returns to Expected afterwards.
	var class string
	_ = f.pool.QueryRow(context.Background(), "select triage from issues where id = $1", id).Scan(&class)
	if class != triage.Expected {
		t.Errorf("triage = %q, want the pin to hold it at %q", class, triage.Expected)
	}
}

// An issue the analyzer later re-triaged to real must not keep a stale badge.
func TestSweepClearsPromotionOnceRealAgain(t *testing.T) {
	f := setupTriage(t)
	id := f.issue(t, "gateway", triage.Load, "net.gateway",
		"GET /api/items returned 503", "/orders")
	for back := 0; back <= 24; back++ {
		f.hourly(t, id, back, 200)
	}
	f.sweep(t)
	if got := f.reason(t, id); got == "" {
		t.Fatal("not promoted to begin with")
	}
	if _, err := f.pool.Exec(context.Background(),
		"update issues set triage = 'real' where id = $1", id); err != nil {
		t.Fatal(err)
	}

	f.sweep(t)

	if got := f.reason(t, id); got != "" {
		t.Errorf("promoted_reason = %q on an issue that is now real, want it cleared", got)
	}
}
