package jobs

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/yourname/fixassist/internal/ai"
	"github.com/yourname/fixassist/internal/alerts"
	"github.com/yourname/fixassist/internal/jobs/jobargs"
	"github.com/yourname/fixassist/internal/store/db"
	"github.com/yourname/fixassist/internal/triage"
)

// TriageBatch is how many issues one backfill run classifies. Small enough to
// stay out of the way on a live database, large enough to drain an account
// inside a few runs.
const TriageBatch = 500

// TriageBackfillWorker classifies issues that predate triage.
//
// It is a job rather than part of migration 00029 on purpose: the key-to-class
// map lives in Go beside the catalog it mirrors, and hard-coding a copy of it
// into SQL would leave the two to drift. It also reaches issues that have no
// suggestion at all -- anything below the two-people analysis threshold --
// which SQL could not classify from the database alone.
type TriageBackfillWorker struct {
	river.WorkerDefaults[jobargs.TriageBackfill]
	Pool *pgxpool.Pool
	Log  *slog.Logger
}

func (w *TriageBackfillWorker) Work(ctx context.Context, _ *river.Job[jobargs.TriageBackfill]) error {
	n, err := RunTriageBackfill(ctx, w.Pool, TriageBatch)
	if err != nil {
		return err
	}
	if n > 0 {
		w.Log.Info("triage backfill", "issues", n)
	}
	return nil
}

// RunTriageBackfill classifies up to lim issues triage has never seen and
// reports how many it stamped. Also used by `app triage backfill`.
func RunTriageBackfill(ctx context.Context, pool *pgxpool.Pool, lim int32) (int, error) {
	q := db.New(pool)
	rows, err := q.IssuesNeedingTriage(ctx, lim)
	if err != nil {
		return 0, err
	}
	for _, r := range rows {
		class, key := triage.Real, r.CatalogKey
		switch {
		case r.CatalogKey != "":
			// The analyzer already chose a key over every sample, so its
			// verdict beats anything a single payload would say.
			class = ai.ClassForKey(r.CatalogKey)
		case r.Payload != nil:
			class, key = ai.Triage(r.Kind, r.Payload)
			if class == triage.Unknown {
				// Nothing matched: leave it visible rather than guess.
				class, key = triage.Real, ""
			}
		}
		// Stamped either way, so an issue nothing could classify is not
		// retried every hour for ever.
		if err := q.SetIssueTriage(ctx, db.SetIssueTriageParams{
			ID: r.ID, Triage: class, TriageKey: key,
		}); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

// TriageSweepWorker promotes expected errors that spiked into the main list
// and the emails, and returns them to Expected once they go quiet.
type TriageSweepWorker struct {
	river.WorkerDefaults[jobargs.TriageSweep]
	Pool     *pgxpool.Pool
	Notifier *alerts.Notifier
	Log      *slog.Logger
}

func (w *TriageSweepWorker) Work(ctx context.Context, _ *river.Job[jobargs.TriageSweep]) error {
	return RunTriageSweep(ctx, w.Pool, w.Notifier, w.Log, time.Now())
}

// RunTriageSweep evaluates the last complete hour and moves issues between
// Expected and the main list.
//
// It reads the hour that has finished, never the one in progress: a bucket
// filled for ten minutes would make every rate look like a tenth of itself.
// That costs up to an hour of delay, which the ten-minute schedule doesn't
// shorten -- it only makes the sweep idempotent and cheap to retry, since
// promotion writes nothing when the reason is unchanged and the email is
// deduplicated by one alert per issue per day.
func RunTriageSweep(ctx context.Context, pool *pgxpool.Pool, notifier *alerts.Notifier, log *slog.Logger, now time.Time) error {
	q := db.New(pool)
	hour := now.UTC().Truncate(time.Hour).Add(-time.Hour)
	rows, err := q.TriageSpikeCandidates(ctx, db.TriageSpikeCandidatesParams{
		Hour:    tstz(hour),
		HourEnd: tstz(hour.Add(time.Hour)),
		Since:   tstz(hour.Add(-24 * time.Hour)),
		// CoolOffHours buckets ending at hour, inclusive of both ends.
		QuietFrom:  tstz(hour.Add(-time.Duration(triage.CoolOffHours-1) * time.Hour)),
		QuietUnder: triage.MinEvents,
	})
	if err != nil {
		return err
	}

	// Decide everything first, then write. The project-level pass below can
	// promote an issue this pass left alone, and settling both before any
	// write stops the two from fighting over the same row.
	type decision struct {
		reason   string
		events   int32
		baseline float64
		was      string
	}
	want := make(map[int64]decision, len(rows))
	for _, r := range rows {
		s := triage.Signal{
			Class: r.Triage, Key: r.TriageKey,
			LastHour: int(r.LastHour), Baseline: r.Baseline,
			Views: r.Views, Views24h: r.Views24h,
			Promoted: r.PromotedReason, QuietHours: int(r.QuietHours),
		}
		want[r.ID] = decision{
			reason: triage.Promote(s), events: r.LastHour, baseline: r.Baseline,
			was: r.PromotedReason,
		}
	}

	// A whole app struggling. A network fingerprint includes the route, so one
	// outage splits into a dozen small 503 issues and none of them crosses the
	// per-issue floor. Promote only the worst, so the founder gets one email
	// with one link and the daily cap still means something.
	loads, err := q.ProjectLoadLastHour(ctx, db.ProjectLoadLastHourParams{
		Hour: tstz(hour), Floor: triage.ProjectLoadFloor, MinIssues: triage.ProjectLoadIssues,
	})
	if err != nil {
		return err
	}
	for _, l := range loads {
		d := want[l.WorstIssueID]
		if d.reason == "" || d.reason == triage.ReasonSpike {
			d.reason = triage.ReasonOverload
		}
		// The email should say what the app is doing, not what one endpoint is.
		d.events = int32(l.Events)
		want[l.WorstIssueID] = d
		log.Info("triage sweep: project overloaded",
			"project_id", l.ProjectID, "events", l.Events, "endpoints", l.Issues)
	}

	for id, d := range want {
		switch {
		case d.reason == "" && d.was != "":
			if _, err := q.DemoteIssue(ctx, id); err != nil {
				return err
			}
		case d.reason != "":
			n, err := q.PromoteIssue(ctx, db.PromoteIssueParams{
				ID: id, Reason: d.reason, Events: d.events, Baseline: numeric(d.baseline),
			})
			if err != nil {
				return err
			}
			// No rows means the reason is unchanged and the founder has
			// already heard about it.
			if n == 0 || notifier == nil {
				continue
			}
			res, err := notifier.CheckPromoted(ctx, id)
			if err != nil {
				// One issue's email must not strand the rest of the sweep.
				log.Warn("triage sweep: promotion email", "issue_id", id, "err", err)
				continue
			}
			log.Info("triage sweep: promoted", "issue_id", id, "reason", d.reason, "alert", res)
		}
	}
	return nil
}

func tstz(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

func numeric(f float64) pgtype.Numeric {
	var n pgtype.Numeric
	_ = n.Scan(strconv.FormatFloat(f, 'f', 4, 64))
	return n
}
