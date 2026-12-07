package autofix

// The agent merging a fix, and the global stop (docs/autonomous-autofix-fdr.md,
// slice 5).
//
// The merge tool lifts the last person from the loop, so every condition
// the founder chose is checked here, whatever the agent says:
//
//   - the project is in agent mode and the founder ticked "let the agent
//     merge" (a second opt-in);
//   - the run was started without a person (auto rule or agent) and its
//     pull request waits for a merge approval (so the branch requires
//     status checks: OpenedPR only parks it there with them);
//   - its safety review passed: within the hard limits, approved by the
//     diff-only reviewer, tested, on no risky path, with required checks;
//   - the daemon recorded the reviewed commit, and the merge is pinned to
//     it (gh pr merge --match-head-commit): nothing pushed after the
//     review can merge;
//   - it is the issue's latest run, at most AgentMergesPerHour an hour;
//   - Fix Assistant's operators haven't stopped autonomy.
//
// The global stop is one row (operator_settings). While it is on, nothing
// autonomous happens anywhere: no agent sessions (their keys stop working),
// no runs or merges no person approved are handed to a daemon, the "auto"
// rule starts nothing, and no rollback is asked for or handed out. What a
// person approved still goes through.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/yourname/fixassist/internal/store/db"
)

// AgentMergesPerHour bounds the merges the agent approves per project.
const AgentMergesPerHour = 3

// Who approved a merge (autofix_runs.merge_approved_by).
const (
	MergeByUser  = "user"
	MergeByAgent = "agent"
)

var reHeadCommit = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// ValidHeadCommit says whether s is a full commit id (SHA-1 or SHA-256).
func ValidHeadCommit(s string) bool { return reHeadCommit.MatchString(s) }

// Stopped says whether Fix Assistant's operators stopped everything
// autonomous.
func Stopped(ctx context.Context, q *db.Queries) (bool, error) {
	return q.AutonomyStopped(ctx)
}

// ErrStopReason is a stop without a reason.
var ErrStopReason = errors.New("say why autonomy is stopped")

// SetStopped is the operators' global stop (the /admin page). Staff may
// use it although they can't change a project's auto-fix: stopping isn't
// starting. A stop needs a reason; it's shown to founders.
func SetStopped(ctx context.Context, pool *pgxpool.Pool, stopped bool, reason, by string, now time.Time) error {
	reason = strings.TrimSpace(reason)
	if stopped && reason == "" {
		return ErrStopReason
	}
	if !stopped {
		reason = ""
	}
	return db.New(pool).SetAutonomyStopped(ctx, db.SetAutonomyStoppedParams{Stopped: stopped, Reason: clip(reason, 300), By: clip(by, 200), At: ts(now)})
}

// SetAgentCanMerge is the founder's second opt-in.
func SetAgentCanMerge(ctx context.Context, pool *pgxpool.Pool, projectID int64, can bool) error {
	return db.New(pool).SetProjectAgentCanMerge(ctx, db.SetProjectAgentCanMergeParams{ID: projectID, CanMerge: can})
}

// AgentAutoMergeDisabled records that the daemon turned off GitHub's
// auto-merge on a merge the agent approved, during the global stop: the
// run waits for an approval again.
func AgentAutoMergeDisabled(ctx context.Context, pool *pgxpool.Pool, projectID, runID int64) error {
	n, err := db.New(pool).AgentAutoMergeDisabled(ctx, db.AgentAutoMergeDisabledParams{ID: runID, ProjectID: projectID})
	if err == nil && n == 0 {
		return ErrNotAllowed
	}
	return err
}

// stoppedRefusal is the agent's answer while autonomy is stopped.
const stoppedRefusal = "Fix Assistant's operators have paused everything autonomous for now. Stop."

// AgentMerge is the agent's merge tool: the run's pull request merges once
// its checks pass, pinned to the reviewed commit. refusal says why nothing
// happened ("" when the merge was approved).
func AgentMerge(ctx context.Context, pool *pgxpool.Pool, projectID, runID int64, now time.Time) (run db.AutofixRun, refusal string, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		// The same lock as autoStart and AgentStart: one budget decision at
		// a time per project.
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1, $2)", autoLock, int32(projectID)); err != nil {
			return err
		}
		if stopped, err := Stopped(ctx, q); err != nil || stopped {
			if stopped {
				refusal = stoppedRefusal
			}
			return err
		}
		if refusal, err = agentMode(ctx, q, projectID); err != nil || refusal != "" {
			return err
		}
		set, err := q.ProjectAutofix(ctx, projectID)
		if err != nil {
			return err
		}
		if !set.AgentCanMerge {
			refusal = "The founder hasn't let you merge fixes: the pull request waits for them. ask_founder if it's urgent."
			return nil
		}
		r, err := q.GetAutofixRun(ctx, db.GetAutofixRunParams{ID: runID, ProjectID: projectID})
		if errors.Is(err, pgx.ErrNoRows) {
			refusal = "There is no such run in this app."
			return nil
		}
		if err != nil {
			return err
		}
		run = r
		latest, err := q.LatestAutofixRun(ctx, r.IssueID)
		if err != nil {
			return err
		}
		switch {
		case r.ApprovedBy.String != ByAuto && r.ApprovedBy.String != ByAgent:
			refusal = fmt.Sprintf("A person started run #%d, so merging it is theirs to decide.", r.ID)
		case r.State != AwaitingMergeApproval:
			refusal = fmt.Sprintf("Run #%d isn't waiting for a merge approval (it is %s). Only a pull request on a branch that requires status checks can be merged this way.", r.ID, r.State)
		case latest.ID != r.ID:
			refusal = fmt.Sprintf("A newer fix for this issue (run #%d) came after run #%d.", latest.ID, r.ID)
		case r.ReviewStatus != ReviewPassed:
			// The reasons quote the diff, which an attacker may have steered:
			// get_issue shows them fenced; they aren't repeated here.
			refusal = fmt.Sprintf("Run #%d's safety review leaves the merge to the founder (get_issue shows why).", r.ID)
		case !ValidHeadCommit(r.HeadCommit):
			refusal = fmt.Sprintf("Run #%d was opened by a fixassist older than 0.8.0, which didn't record the reviewed commit: the founder merges it.", r.ID)
		}
		if refusal != "" {
			return nil
		}
		n, err := q.CountAgentMergesSince(ctx, db.CountAgentMergesSinceParams{ProjectID: projectID, Since: ts(now.Add(-time.Hour))})
		if err != nil {
			return err
		}
		if n >= AgentMergesPerHour {
			refusal = fmt.Sprintf("This hour's budget (%d merges) is spent. Try again later.", AgentMergesPerHour)
			return nil
		}
		run, err = q.AgentApproveMerge(ctx, db.AgentApproveMergeParams{ID: r.ID, ProjectID: projectID, At: ts(now)})
		if errors.Is(err, pgx.ErrNoRows) {
			refusal = fmt.Sprintf("Run #%d isn't waiting for a merge approval any more.", r.ID)
			return nil
		}
		return err
	})
	return run, refusal, err
}
