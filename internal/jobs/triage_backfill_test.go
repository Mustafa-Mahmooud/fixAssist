package jobs_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/yourname/fixassist/internal/jobs"
	"github.com/yourname/fixassist/internal/projects"
	"github.com/yourname/fixassist/internal/store"
	"github.com/yourname/fixassist/internal/triage"
)

// Issues created before triage existed are classified by a job, not by the
// migration: the key-to-class map lives in Go beside the catalog it mirrors,
// and issues below the analysis threshold have no suggestion for SQL to read.
func TestTriageBackfill(t *testing.T) {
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
	defer pool.Close()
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

	// An old issue: triage_at null, as migration 00029 leaves it.
	add := func(fp, title string) int64 {
		t.Helper()
		var id int64
		err := pool.QueryRow(ctx, `insert into issues
			(project_id, fingerprint, kind, signature, title, route, first_seen_at, last_seen_at,
			 event_count, user_count, impact_score, triage, triage_at)
			values ($1, $2, 'net', 's', $3, '/login', now(), now(), 3, 2, 3, 'real', null)
			returning id`, p.ID, fp, title).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	// Carries a suggestion: the analyzer's key wins.
	withKey := add("has-key", "POST /auth/v1/token returned 400: Invalid login credentials")
	_, err = pool.Exec(ctx, `insert into fix_suggestions
		(issue_id, origin, catalog_key, prompt_version, target_agent, severity, title,
		 what_broke, who_is_affected, why, fix_prompt, how_to_check, confidence, attempt)
		values ($1, 'catalog', 'auth.invalid_credentials', 'v1', 'lovable', 'low', 't',
		        'w', 'a', 'y', 'f', 'c', 0.7, 1)`, withKey)
	if err != nil {
		t.Fatal(err)
	}

	// No suggestion (below the threshold), but a stored sample to classify.
	fromSample := add("from-sample", "POST /auth/v1/token returned 400")
	payload, _ := json.Marshal(map[string]any{
		"platform":  "javascript",
		"exception": map[string]any{"values": []any{map[string]any{"type": "HTTPError", "value": "POST /auth/v1/token 400"}}},
		"contexts": map[string]any{"fix_http": map[string]any{
			"method": "POST", "url": "https://abc.supabase.co/auth/v1/token?grant_type=password", "status": 400,
			"body": `{"code":"invalid_credentials","message":"Invalid login credentials"}`,
		}},
	})
	if _, err := pool.Exec(ctx, `insert into issue_samples (issue_id, event_id, received_at, release_id, payload)
		values ($1, 1, now(), 'r1', $2)`, fromSample, payload); err != nil {
		t.Fatal(err)
	}

	// Nothing to go on at all: it must stay visible, and must not be retried
	// for ever.
	blank := add("blank", "something odd")

	n, err := jobs.RunTriageBackfill(ctx, pool, 500)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("backfilled %d issues, want 3", n)
	}

	for _, tc := range []struct {
		id   int64
		name string
		want string
	}{
		{withKey, "from the analyzer's key", triage.Expected},
		{fromSample, "from a stored sample", triage.Expected},
		{blank, "with nothing to go on", triage.Real},
	} {
		var class string
		var stamped bool
		if err := pool.QueryRow(ctx,
			"select triage, triage_at is not null from issues where id = $1", tc.id).Scan(&class, &stamped); err != nil {
			t.Fatal(err)
		}
		if class != tc.want {
			t.Errorf("%s: triage = %q, want %q", tc.name, class, tc.want)
		}
		if !stamped {
			t.Errorf("%s: triage_at still null, so it will be retried for ever", tc.name)
		}
	}

	// Drained: the job becomes a no-op rather than churning.
	if n, err := jobs.RunTriageBackfill(ctx, pool, 500); err != nil || n != 0 {
		t.Errorf("second run: %d issues, %v; want 0 and no error", n, err)
	}

	// Slowdowns are stamped by the migration itself, so they never reach here.
	var perfUnstamped int64
	_ = pool.QueryRow(ctx, "select count(*) from issues where kind = 'perf' and triage_at is null").Scan(&perfUnstamped)
	if perfUnstamped != 0 {
		t.Errorf("%d slowdowns left for the backfill", perfUnstamped)
	}
}
