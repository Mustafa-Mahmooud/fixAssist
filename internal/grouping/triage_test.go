package grouping_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/yourname/fixassist/internal/store/db"
	"github.com/yourname/fixassist/internal/triage"
)

// The ratchet in UpsertIssue. An issue's class has to be stable: events for
// one issue arrive in any order, and some carry too little to classify (an
// XHR with responseType "json" sends no response body, so a wrong password
// reaches us as a bare 400). The rules are that a later event only ever
// tightens the class towards "real", that an unrecognised event changes
// nothing, and that a class a person pinned is never touched.
func TestUpsertIssueTriageRatchet(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	q := db.New(f.pool)

	upsert := func(t *testing.T, fp, class, key string) string {
		t.Helper()
		row, err := q.UpsertIssue(ctx, db.UpsertIssueParams{
			ProjectID: f.project.ID, Fingerprint: fp, Kind: "net",
			Signature: "sig", Title: "POST /auth/v1/token returned 400", Route: pgtype.Text{String: "/login", Valid: true},
			SeenAt:    pgtype.Timestamptz{Time: time.Now(), Valid: true},
			ReleaseID: pgtype.Text{String: "r1", Valid: true},
			Triage:    class, TriageKey: key,
		})
		if err != nil {
			t.Fatalf("upsert %s/%s: %v", class, key, err)
		}
		return row.Triage
	}

	t.Run("an unrecognised event leaves an expected issue alone", func(t *testing.T) {
		// This is the one that matters most: without it, every bodyless XHR
		// 400 would drag a wrong-password issue into "Needs attention" and
		// the whole feature would do nothing for apps that use XHR.
		upsert(t, "fp-xhr", triage.Expected, "auth.invalid_credentials")
		if got := upsert(t, "fp-xhr", triage.Unknown, ""); got != triage.Expected {
			t.Errorf("triage = %q after an unclassifiable event, want %q", got, triage.Expected)
		}
	})

	t.Run("a real event promotes an expected issue", func(t *testing.T) {
		upsert(t, "fp-real", triage.Expected, "auth.invalid_credentials")
		if got := upsert(t, "fp-real", triage.Real, "auth.refresh_token"); got != triage.Real {
			t.Errorf("triage = %q, want %q", got, triage.Real)
		}
	})

	t.Run("an expected event never demotes a real issue", func(t *testing.T) {
		upsert(t, "fp-stay", triage.Real, "pg.value_too_long")
		if got := upsert(t, "fp-stay", triage.Expected, "auth.invalid_credentials"); got != triage.Real {
			t.Errorf("triage = %q, want it to stay %q", got, triage.Real)
		}
	})

	t.Run("load outranks expected but yields to real", func(t *testing.T) {
		upsert(t, "fp-load", triage.Expected, "noise.aborted")
		if got := upsert(t, "fp-load", triage.Load, "net.gateway"); got != triage.Load {
			t.Errorf("triage = %q, want %q", got, triage.Load)
		}
		if got := upsert(t, "fp-load", triage.Real, "pg.rls_denied"); got != triage.Real {
			t.Errorf("triage = %q, want %q", got, triage.Real)
		}
	})

	t.Run("a new issue with an unrecognised event is real, not unknown", func(t *testing.T) {
		// 'unknown' must never reach the column: its check constraint forbids
		// it, and showing an unclassified error is the safe direction.
		if got := upsert(t, "fp-new", triage.Unknown, ""); got != triage.Real {
			t.Errorf("triage = %q for a brand-new unclassified issue, want %q", got, triage.Real)
		}
	})

	t.Run("a pinned class is never overridden", func(t *testing.T) {
		upsert(t, "fp-pin", triage.Expected, "auth.invalid_credentials")
		id := scalar[int64](t, f.pool, "select id from issues where fingerprint = $1", "fp-pin")
		if _, err := q.PinIssueTriage(ctx, db.PinIssueTriageParams{
			ID: id, ProjectID: f.project.ID, Triage: triage.Expected,
		}); err != nil {
			t.Fatal(err)
		}
		if got := upsert(t, "fp-pin", triage.Real, "pg.value_too_long"); got != triage.Expected {
			t.Errorf("triage = %q after a real event on a pinned issue, want %q", got, triage.Expected)
		}
		// RetriageIssue must respect the pin too, or the analyzer would undo
		// the founder's decision on the next explanation.
		if err := q.RetriageIssue(ctx, db.RetriageIssueParams{
			ID: id, Triage: triage.Real, TriageKey: "pg.value_too_long",
		}); err != nil {
			t.Fatal(err)
		}
		if got := scalar[string](t, f.pool, "select triage from issues where id = $1", id); got != triage.Expected {
			t.Errorf("triage = %q after retriage of a pinned issue, want %q", got, triage.Expected)
		}
	})

	t.Run("retriage with no key changes nothing", func(t *testing.T) {
		upsert(t, "fp-nokey", triage.Expected, "auth.invalid_credentials")
		id := scalar[int64](t, f.pool, "select id from issues where fingerprint = $1", "fp-nokey")
		if err := q.RetriageIssue(ctx, db.RetriageIssueParams{ID: id, Triage: triage.Real, TriageKey: ""}); err != nil {
			t.Fatal(err)
		}
		if got := scalar[string](t, f.pool, "select triage from issues where id = $1", id); got != triage.Expected {
			t.Errorf("triage = %q, want %q", got, triage.Expected)
		}
	})
}
