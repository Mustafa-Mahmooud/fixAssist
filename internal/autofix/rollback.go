package autofix

// Rolling back a merged fix (docs/autonomous-autofix-fdr.md, slice 4).
//
// For a day after a merge, the latest fix of an issue, if no person started
// it ("auto" rule or agent), is watched for two signals:
//
//   - came_back: the error the fix was for happened again;
//   - new_issue: a new error first appeared on the version that shipped
//     the fix, at least NewIssueMinEvents times.
//
// A signal is news for the agent, whose rollback tool asks for the revert.
// If it hasn't within RollbackBackstop (or the project uses the "auto"
// rule, where no agent decides), the server asks on its own, but only with
// at least BackstopMinUsers distinct users behind the signal: a signal is
// cheap to fake from the app's public DSN. The daemon (0.7.0 and later)
// reverts the merge commit with git, no AI involved, and the revert merges
// on green checks: it brings back code the founder already had.
//
// While a rollback is under way, nothing else starts on the issue
// (RollbackInFlight): a fix started now would branch from code that is
// about to be reverted. At most one rollback per run. The founder is told
// when the revert opens, and whenever a rollback needs them.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/yourname/fixassist/internal/store/db"
	"github.com/yourname/fixassist/internal/verify"
)

// Rollback limits.
const (
	RollbackWindow       = 24 * time.Hour   // signals are watched for this long after a merge
	RollbackBackstop     = 30 * time.Minute // the agent's time to decide before the server does
	NewIssueMinEvents    = 3                // a new error this often counts as a signal
	BackstopMinUsers     = 2                // distinct users the server needs to roll back on its own
	RollbackClaimTimeout = 30 * time.Minute // a claimed rollback fails if no revert opens by then
	// RollbackUnclaimedAfter: a request no daemon took by then fails. Longer
	// than a fix can run (40 minutes), during which the daemon doesn't poll.
	RollbackUnclaimedAfter = time.Hour
)

// Signals (autofix_runs.rollback_signal).
const (
	SignalCameBack = "came_back"
	SignalNewIssue = "new_issue"
)

// Rollback states (autofix_runs.rollback_state); "" is none.
const (
	RollbackRequested = "requested"
	RollbackClaimed   = "claimed"
	RollbackPROpened  = "pr_opened"
	RollbackDone      = "done"
	RollbackFailed    = "failed"
)

// Who asked for a rollback.
const (
	RollbackByAgent = "agent"
	RollbackByAuto  = "auto" // the server: the backstop, or the "auto" rule
)

// TaskRollback is the daemon reverting a merged fix.
const TaskRollback = "rollback"

// ByHand is the reason for a rollback that only a person can do: the fix
// merged before the daemon recorded merge commits.
const ByHand = "Fix Assistant doesn't know which commit merged this fix (it merged before fixassist 0.7.0), so it can't undo it on its own. Revert the pull request on GitHub."

var reCommit = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// rollbackInFlight says whether an earlier fix of the issue is being rolled
// back: then nothing else starts on it until that's done.
func rollbackInFlight(ctx context.Context, q *db.Queries, issueID int64) (bool, error) {
	return q.RollbackInFlight(ctx, issueID)
}

// watchRollbacks records the first signal for fixes merged within the
// window, and tells the agent.
func watchRollbacks(ctx context.Context, pool *pgxpool.Pool, now time.Time) (int, error) {
	q := db.New(pool)
	rows, err := q.RollbackWatch(ctx, ts(now.Add(-RollbackWindow)))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rows {
		signal, note, users := "", "", int64(0)
		back, err := q.RunCameBack(ctx, db.RunCameBackParams{IssueID: r.IssueID, Since: ts(r.MergedAt.Time.Add(-time.Minute))})
		if err != nil {
			return n, err
		}
		if back {
			signal, note = SignalCameBack, "The error came back after the fix was merged."
			if users, err = q.UsersSince(ctx, db.UsersSinceParams{ProjectID: r.ProjectID, Fingerprint: r.Fingerprint, Since: r.MergedAt}); err != nil {
				return n, err
			}
		} else if r.FixRelease != "" {
			ni, err := q.RunNewIssue(ctx, db.RunNewIssueParams{ProjectID: r.ProjectID, IssueID: r.IssueID,
				ReleaseID: pgtype.Text{String: r.FixRelease, Valid: true}, MergedAt: r.MergedAt, MinEvents: NewIssueMinEvents})
			switch {
			case err == nil:
				signal, users = SignalNewIssue, ni.UserCount
				note = fmt.Sprintf("Issue #%d first appeared on the version that shipped the fix: %s", ni.ID, clip(ni.Title, 150))
			case !errors.Is(err, pgx.ErrNoRows):
				return n, err
			}
		}
		if signal == "" {
			continue
		}
		k, err := q.SetRollbackSignal(ctx, db.SetRollbackSignalParams{ID: r.ID, Signal: signal, Note: note, Users: int32(min(users, 1_000_000)), At: ts(now)})
		if err != nil {
			return n, err
		}
		if k > 0 {
			n++
			if err := MarkNews(ctx, q, r.ProjectID, now); err != nil {
				return n, err
			}
		}
	}
	return n, nil
}

// backstop asks for the rollbacks nobody else did: at once under the
// "auto" rule, after RollbackBackstop when an agent could have decided,
// and only with BackstopMinUsers behind the signal. Without a known merge
// commit, the founder is asked to revert it by hand instead.
func backstop(ctx context.Context, pool *pgxpool.Pool, m Mailer, now time.Time) (int, error) {
	q := db.New(pool)
	if stopped, err := Stopped(ctx, q); err != nil || stopped {
		return 0, err
	}
	rows, err := q.RollbackBackstopDue(ctx, db.RollbackBackstopDueParams{MinUsers: BackstopMinUsers, AgentBefore: ts(now.Add(-RollbackBackstop))})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rows {
		if r.MergeCommit == "" {
			rr, err := q.RollbackByHand(ctx, db.RollbackByHandParams{ID: r.ID, ProjectID: r.ProjectID, By: RollbackByAuto, Reason: ByHand, At: ts(now)})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return n, err
			}
			if err := needsYou(ctx, m, rr); err != nil {
				return n, err
			}
			continue
		}
		reason := "Fix Assistant rolled it back: " + strings.TrimSpace(r.RollbackSignalNote)
		_, err := q.RequestRollback(ctx, db.RequestRollbackParams{ID: r.ID, ProjectID: r.ProjectID, By: RollbackByAuto, Reason: clip(reason, 500), At: ts(now)})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// expireRollbacks fails rollbacks that stalled, and tells the founder.
func expireRollbacks(ctx context.Context, pool *pgxpool.Pool, m Mailer, now time.Time) (int, error) {
	q := db.New(pool)
	stale, err := q.FailStaleRollbackClaims(ctx, ts(now.Add(-RollbackClaimTimeout)))
	if err != nil {
		return 0, err
	}
	// During the global stop no daemon is handed a rollback, so "nobody
	// took it" would be a false reason: requests wait for the resume.
	var unclaimed []db.AutofixRun
	if stopped, err := Stopped(ctx, q); err != nil {
		return len(stale), err
	} else if !stopped {
		if unclaimed, err = q.FailUnclaimedRollbacks(ctx, ts(now.Add(-RollbackUnclaimedAfter))); err != nil {
			return len(stale), err
		}
	}
	for _, r := range append(stale, unclaimed...) {
		if err := needsYou(ctx, m, r); err != nil {
			return len(stale) + len(unclaimed), err
		}
	}
	return len(stale) + len(unclaimed), nil
}

func needsYou(ctx context.Context, m Mailer, r db.AutofixRun) error {
	if m == nil {
		return nil
	}
	if err := m.RollbackNeedsYou(ctx, r); err != nil {
		return fmt.Errorf("rollback notice for run %d: %w", r.ID, err)
	}
	return nil
}

// AgentRollback is the agent's rollback tool. The agent decides whether a
// signal means the fix should go; it can't roll back without one, a fix a
// person started, a fix with a newer attempt on top, one merged more than
// RollbackWindow ago, or one merged before merge commits were recorded.
// refusal is why nothing happened ("" when the rollback was asked for).
func AgentRollback(ctx context.Context, pool *pgxpool.Pool, projectID, runID int64, reason string, now time.Time) (db.AutofixRun, string, error) {
	q := db.New(pool)
	if refusal, err := agentMode(ctx, q, projectID); err != nil || refusal != "" {
		return db.AutofixRun{}, refusal, err
	}
	r, err := q.GetAutofixRun(ctx, db.GetAutofixRunParams{ID: runID, ProjectID: projectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return r, "There is no such run in this app.", nil
	}
	if err != nil {
		return r, "", err
	}
	latest, err := q.LatestAutofixRun(ctx, r.IssueID)
	if err != nil {
		return r, "", err
	}
	switch {
	case r.ApprovedBy.String != ByAuto && r.ApprovedBy.String != ByAgent:
		return r, fmt.Sprintf("A person started run #%d, so rolling it back is theirs to decide: ask_founder.", r.ID), nil
	case r.State != Merged:
		return r, fmt.Sprintf("Run #%d isn't merged: there's nothing to roll back.", r.ID), nil
	case r.RollbackState != "":
		return r, fmt.Sprintf("Run #%d is already being rolled back (%s).", r.ID, r.RollbackState), nil
	case latest.ID != r.ID:
		return r, fmt.Sprintf("A newer fix for this issue (run #%d) came after run #%d: undoing the older one would undo that too. Leave it, or ask_founder.", latest.ID, r.ID), nil
	case !r.MergedAt.Valid || r.MergedAt.Time.Before(now.Add(-RollbackWindow)):
		return r, fmt.Sprintf("Run #%d was merged more than a day ago: too late to roll back on your own. ask_founder.", r.ID), nil
	case r.RollbackSignal == "":
		return r, fmt.Sprintf("Nothing shows run #%d broke anything: its error hasn't come back and no new error appeared on its version. If you think it did, ask_founder.", r.ID), nil
	case r.MergeCommit == "":
		return r, fmt.Sprintf("Run #%d merged before fixassist 0.7.0, so its merge commit isn't known and it can only be undone by hand: ask_founder.", r.ID), nil
	}
	rr, err := q.RequestRollback(ctx, db.RequestRollbackParams{ID: r.ID, ProjectID: projectID, By: RollbackByAgent, Reason: clip(reason, 500), At: ts(now)})
	if errors.Is(err, pgx.ErrNoRows) {
		return r, fmt.Sprintf("Run #%d is already being rolled back.", r.ID), nil
	}
	return rr, "", err
}

// ClaimRollback hands the daemon the project's next rollback, while
// auto-fix is on.
func ClaimRollback(ctx context.Context, pool *pgxpool.Pool, projectID int64, now time.Time) (db.AutofixRun, bool, error) {
	q := db.New(pool)
	if on, err := enabled(ctx, q, projectID); err != nil || !on {
		return db.AutofixRun{}, false, err
	}
	if stopped, err := Stopped(ctx, q); err != nil || stopped {
		return db.AutofixRun{}, false, err // every rollback is autonomous
	}
	r, err := q.ClaimRollback(ctx, db.ClaimRollbackParams{ProjectID: projectID, At: ts(now)})
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

// RollbackOpened records the revert's pull request, and whether it merges
// on its own (the branch requires checks).
func RollbackOpened(ctx context.Context, pool *pgxpool.Pool, projectID, runID int64, prURL string, autoMerge bool) (db.AutofixRun, error) {
	r, err := db.New(pool).SetRollbackPR(ctx, db.SetRollbackPRParams{ID: runID, ProjectID: projectID, PrUrl: clip(prURL, 500), AutoMerge: autoMerge})
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotAllowed
	}
	return r, err
}

// RollbackFailedEvent records why the daemon couldn't roll back (a revert
// that conflicts with later changes, a closed pull request).
func RollbackFailedEvent(ctx context.Context, pool *pgxpool.Pool, projectID, runID int64, reason string) (db.AutofixRun, error) {
	if reason = strings.TrimSpace(reason); reason == "" {
		reason = "The rollback didn't go through."
	}
	r, err := db.New(pool).SetRollbackFailed(ctx, db.SetRollbackFailedParams{ID: runID, ProjectID: projectID, Reason: clip(reason, 1000)})
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotAllowed
	}
	return r, err
}

// RollbackMerged records the revert's merge: the fix is gone, so the issue
// is open again with this attempt failed (unless the error coming back
// already did that), and the agent hears of it.
func RollbackMerged(ctx context.Context, pool *pgxpool.Pool, projectID, runID int64, now time.Time) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		r, err := q.SetRollbackDone(ctx, db.SetRollbackDoneParams{ID: runID, ProjectID: projectID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotAllowed
		}
		if err != nil {
			return err
		}
		is, err := q.GetIssue(ctx, db.GetIssueParams{ID: r.IssueID, ProjectID: projectID})
		if err != nil {
			return err
		}
		if is.Status == "verifying" || is.Status == "fixed" {
			if _, err := q.SetIssueOpen(ctx, is.ID); err != nil {
				return err
			}
			if err := verify.Record(ctx, q, is.ID, verify.Failed, verify.Implicit, "", 0); err != nil {
				return err
			}
		}
		return MarkNews(ctx, q, projectID, now)
	})
}
