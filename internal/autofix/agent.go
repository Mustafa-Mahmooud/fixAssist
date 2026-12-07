package autofix

// The supervisor agent (docs/autonomous-autofix-fdr.md, rule "agent"). The
// agent decides; these functions are the tools' guards and enforce the
// limits whatever it decides. Each refusal is a sentence for the agent:
// why nothing happened, so it can decide something else.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/yourname/fixassist/internal/store/db"
	"github.com/yourname/fixassist/internal/verify"
)

// Supervisor limits.
const (
	SessionTTL      = 15 * time.Minute // a session's key stops working after this
	SessionDebounce = 10 * time.Minute // at most one session per project this often
	SessionsPerDay  = 24               // ... and this many a day: it uses the founder's Claude
	SessionIdle     = 6 * time.Hour    // with open work and no news, look again after this
	MaxCalls        = 40               // tool calls per session

	// AgentRunsPerSuggestion: how many fixes the agent may start for one
	// explanation of an issue (a different plan after the first failed).
	// A new explanation (the error came back) starts the count again.
	AgentRunsPerSuggestion = 2
	MaxQuestionsPerDay     = 3
	MaxDeferDays           = 7

	MaxPlan     = 1000
	MaxQuestion = 500
	MaxAnswer   = 1000
	MaxReason   = 300
	MaxOutcome  = 1000
)

// SupervisorOnline says whether a daemon that can run the supervisor polled
// recently: then the agent decides, else the "auto" threshold does.
func SupervisorOnline(set db.ProjectAutofixRow, now time.Time) bool {
	return set.AgentDaemonAt.Valid && set.AgentDaemonAt.Time.After(now.Add(-OfflineAfter))
}

// MarkNews tells the agent something happened worth a look: the next poll
// starts a session (within the session limits). Projects not in agent mode
// are left alone.
func MarkNews(ctx context.Context, q *db.Queries, projectID int64, now time.Time) error {
	return q.MarkAgentNews(ctx, db.MarkAgentNewsParams{ID: projectID, At: ts(now)})
}

// SeeSupervisor records that a daemon able to run the supervisor polled.
func SeeSupervisor(ctx context.Context, pool *pgxpool.Pool, projectID int64, now time.Time) error {
	return db.New(pool).SeeSupervisorDaemon(ctx, db.SeeSupervisorDaemonParams{ID: projectID, At: ts(now)})
}

// KeepSupervisor keeps a supervising daemon online while it works for the
// agent instead of polling: a fix runs up to 40 minutes and a session up
// to 10, longer than OfflineAfter. Without it, the "auto" threshold and the
// approval emails would start acting next to the agent mid-fix. It only
// extends a recent value, so it never marks a daemon online that wasn't.
func KeepSupervisor(ctx context.Context, q *db.Queries, projectID int64, now time.Time) error {
	return q.KeepSupervisorDaemon(ctx, db.KeepSupervisorDaemonParams{ID: projectID, At: ts(now), Since: ts(now.Add(-OfflineAfter))})
}

// agentLock namespaces the per-project advisory lock for starting sessions.
const agentLock int32 = 726_2025

// StartSession starts a supervisor session when one is due (AgentSessionDue:
// agent mode on, none running, news or a long quiet, within the limits).
// keyHash is the hash of the session's key, which only the daemon gets.
func StartSession(ctx context.Context, pool *pgxpool.Pool, projectID, tokenID int64, keyHash string, now time.Time) (db.AgentSession, bool, error) {
	var s db.AgentSession
	started := false
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1, $2)", agentLock, int32(projectID)); err != nil {
			return err
		}
		if stopped, err := Stopped(ctx, q); err != nil || stopped {
			return err
		}
		due, err := q.AgentSessionDue(ctx, db.AgentSessionDueParams{ProjectID: projectID, Now: ts(now),
			DebounceBefore: ts(now.Add(-SessionDebounce)), DayAgo: ts(now.Add(-24 * time.Hour)), DailyMax: SessionsPerDay,
			IdleBefore: ts(now.Add(-SessionIdle))})
		if err != nil || !due {
			return err
		}
		s, err = q.InsertAgentSession(ctx, db.InsertAgentSessionParams{ProjectID: projectID, TokenID: pgtype.Int8{Int64: tokenID, Valid: tokenID != 0},
			KeyHash: keyHash, StartedAt: ts(now), ExpiresAt: ts(now.Add(SessionTTL))})
		started = err == nil
		return err
	})
	return s, started, err
}

// EndSession records the agent's own summary when its session ends.
func EndSession(ctx context.Context, pool *pgxpool.Pool, projectID, sessionID int64, outcome string, now time.Time) error {
	n, err := db.New(pool).EndAgentSession(ctx, db.EndAgentSessionParams{ID: sessionID, ProjectID: projectID,
		Outcome: clip(outcome, MaxOutcome), At: ts(now)})
	if err == nil && n == 0 {
		return ErrNotAllowed
	}
	return err
}

// budgetLeft says whether the project may start another fix without a
// person this hour (the "auto" rule and the agent share it).
func budgetLeft(ctx context.Context, q *db.Queries, projectID int64, now time.Time) (bool, error) {
	n, err := q.CountAutoRunsSince(ctx, db.CountAutoRunsSinceParams{ProjectID: projectID, Since: ts(now.Add(-time.Hour))})
	return n < AutoMaxPerHour, err
}

// agentMode says why the agent may not act, or "": agent mode off, or the
// operators' global stop (merge.go).
func agentMode(ctx context.Context, q *db.Queries, projectID int64) (string, error) {
	if stopped, err := Stopped(ctx, q); err != nil || stopped {
		if stopped {
			return stoppedRefusal, nil
		}
		return "", err
	}
	set, err := q.ProjectAutofix(ctx, projectID)
	if err != nil {
		return "", err
	}
	if !set.AutofixEnabled || set.AutofixRule != RuleAgent {
		return "Agent mode is off for this app now. Stop.", nil
	}
	return "", nil
}

// AgentStart is the agent's start_fix: a run for the issue's latest
// explanation, approved by the agent, with its plan for the fixer. Its
// guards are the same as the "auto" rule's (one budget, one run at a time
// per issue, the attempt cap) plus the agent's own: no slowdowns, nothing
// being verified, AgentRunsPerSuggestion, and never restarting a fix the
// founder cancelled. refusal says why nothing started ("" when it did).
//
// The plan is written from production evidence, so it is stored as the
// run's plan, which the fixer's prompt fences; never as the founder's hint.
func AgentStart(ctx context.Context, pool *pgxpool.Pool, projectID, issueID int64, plan string, now time.Time) (run db.AutofixRun, refusal string, err error) {
	plan = clip(strings.TrimSpace(plan), MaxPlan)
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1, $2)", autoLock, int32(projectID)); err != nil {
			return err
		}
		if refusal, err = agentMode(ctx, q, projectID); err != nil || refusal != "" {
			return err
		}
		is, err := q.GetIssue(ctx, db.GetIssueParams{ID: issueID, ProjectID: projectID})
		if errors.Is(err, pgx.ErrNoRows) {
			refusal = "There is no such issue in this app."
			return nil
		}
		if err != nil {
			return err
		}
		// First, as the most useful reason: an earlier fix being undone.
		if busy, err := rollbackInFlight(ctx, q, is.ID); err != nil || busy {
			if busy {
				refusal = fmt.Sprintf("An earlier fix for issue #%d is being rolled back. Wait until the revert merges before starting another fix.", is.ID)
			}
			return err
		}
		switch is.Status {
		case "fixed", "ignored":
			refusal = fmt.Sprintf("Issue #%d is %s: nothing to fix.", is.ID, is.Status)
		case "verifying":
			refusal = fmt.Sprintf("A fix for issue #%d is being verified. Wait for the result before starting another.", is.ID)
		case "new":
			refusal = fmt.Sprintf("Issue #%d isn't explained yet. Look again later.", is.ID)
		}
		if refusal == "" && is.Kind == "perf" {
			refusal = "Slowdowns need the founder: speed can't be checked before a deploy. Leave it, or ask_founder."
		}
		if refusal != "" {
			return nil
		}
		attempts, err := q.FixAttempts(ctx, is.ID)
		if err != nil {
			return err
		}
		if n := failedAttempts(attempts); n >= verify.MaxAttempts {
			refusal = fmt.Sprintf("%d fixes for issue #%d didn't hold. Only the founder can go on: ask_founder.", n, is.ID)
			return nil
		}
		sug, err := q.LatestSuggestion(ctx, is.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			refusal = fmt.Sprintf("Issue #%d isn't explained yet. Look again later.", is.ID)
			return nil
		}
		if err != nil {
			return err
		}
		runs, err := q.IssueRuns(ctx, is.ID)
		if err != nil {
			return err
		}
		var pending int64
		tried := 0
		for _, r := range runs {
			switch {
			case r.RollbackState == RollbackRequested || r.RollbackState == RollbackClaimed || r.RollbackState == RollbackPROpened:
				refusal = fmt.Sprintf("Run #%d for issue #%d is being rolled back. Wait until the revert merges before starting another fix.", r.ID, is.ID)
				return nil
			case r.State == PendingApproval:
				pending = r.ID
			case Open(r.State):
				refusal = fmt.Sprintf("A fix for issue #%d is already in progress (run #%d, %s).", is.ID, r.ID, r.State)
				return nil
			case r.SuggestionID.Int64 == sug.ID && r.State == Rejected:
				refusal = fmt.Sprintf("The founder cancelled a fix for issue #%d. Don't start one again unless they say so: ask_founder.", is.ID)
				return nil
			case r.SuggestionID.Int64 == sug.ID:
				tried++
			}
		}
		if tried >= AgentRunsPerSuggestion {
			refusal = fmt.Sprintf("%d fixes were already tried for issue #%d as it is explained now. Wait until it is explained again (when the error comes back), defer it, or ask_founder.", tried, is.ID)
			return nil
		}
		if left, err := budgetLeft(ctx, q, projectID, now); err != nil || !left {
			if err == nil {
				refusal = fmt.Sprintf("This hour's budget (%d fixes without a person) is spent. Try again later.", AutoMaxPerHour)
			}
			return err
		}
		if pending != 0 {
			run, err = q.AgentApprovePending(ctx, db.AgentApprovePendingParams{ID: pending, Plan: plan, ApprovedAt: ts(now)})
			if errors.Is(err, pgx.ErrNoRows) {
				refusal = "The founder answered that fix meanwhile. Look at the issue again."
				return nil
			}
			return err
		}
		var created bool
		run, created, err = insert(ctx, q, db.InsertAutofixRunParams{ProjectID: projectID, IssueID: is.ID,
			SuggestionID: pgtype.Int8{Int64: sug.ID, Valid: true}, State: Approved,
			ApprovedBy: pgtype.Text{String: ByAgent, Valid: true}, ApprovedAt: ts(now), Plan: plan})
		if err == nil && !created {
			refusal = fmt.Sprintf("A fix for issue #%d is already in progress.", is.ID)
		}
		return err
	})
	return run, refusal, err
}

// Defer is the agent's defer_issue: the issue is set aside for a few days.
// It never ignores an issue; only the founder does that.
func Defer(ctx context.Context, pool *pgxpool.Pool, projectID, issueID int64, days int, now time.Time) (string, error) {
	q := db.New(pool)
	if refusal, err := agentMode(ctx, q, projectID); err != nil || refusal != "" {
		return refusal, err
	}
	if days < 1 || days > MaxDeferDays {
		return fmt.Sprintf("days must be from 1 to %d.", MaxDeferDays), nil
	}
	n, err := q.DeferIssue(ctx, db.DeferIssueParams{ID: issueID, ProjectID: projectID, Until: ts(now.Add(time.Duration(days) * 24 * time.Hour))})
	if err == nil && n == 0 {
		return "There is no such issue in this app.", nil
	}
	return "", err
}

// Ask is the agent's ask_founder: a question on the dashboard. issueID is
// 0 for none.
func Ask(ctx context.Context, pool *pgxpool.Pool, projectID, sessionID, issueID int64, question string, now time.Time) (db.AgentQuestion, string, error) {
	q := db.New(pool)
	if refusal, err := agentMode(ctx, q, projectID); err != nil || refusal != "" {
		return db.AgentQuestion{}, refusal, err
	}
	question = strings.TrimSpace(question)
	if question == "" || len(question) > MaxQuestion {
		return db.AgentQuestion{}, fmt.Sprintf("The question must be 1 to %d characters.", MaxQuestion), nil
	}
	if issueID != 0 {
		if _, err := q.GetIssue(ctx, db.GetIssueParams{ID: issueID, ProjectID: projectID}); errors.Is(err, pgx.ErrNoRows) {
			return db.AgentQuestion{}, "There is no such issue in this app.", nil
		} else if err != nil {
			return db.AgentQuestion{}, "", err
		}
	}
	n, err := q.CountAgentQuestionsSince(ctx, db.CountAgentQuestionsSinceParams{ProjectID: projectID, Since: ts(now.Add(-24 * time.Hour))})
	if err != nil {
		return db.AgentQuestion{}, "", err
	}
	if n >= MaxQuestionsPerDay {
		return db.AgentQuestion{}, fmt.Sprintf("You already asked %d questions today. Wait for the answers.", n), nil
	}
	aq, err := q.InsertAgentQuestion(ctx, db.InsertAgentQuestionParams{ProjectID: projectID, IssueID: pgtype.Int8{Int64: issueID, Valid: issueID != 0},
		SessionID: pgtype.Int8{Int64: sessionID, Valid: sessionID != 0}, Question: question, AskedAt: ts(now)})
	return aq, "", err
}

// ErrBadAnswer is an empty or too long answer.
var ErrBadAnswer = fmt.Errorf("the answer must be 1 to %d characters", MaxAnswer)

// Answer is the founder answering the agent's question; it is news for the
// agent.
func Answer(ctx context.Context, pool *pgxpool.Pool, projectID, questionID int64, answer string, now time.Time) error {
	answer = strings.TrimSpace(answer)
	if answer == "" || len(answer) > MaxAnswer {
		return ErrBadAnswer
	}
	q := db.New(pool)
	n, err := q.AnswerAgentQuestion(ctx, db.AnswerAgentQuestionParams{ID: questionID, ProjectID: projectID, Answer: answer, At: ts(now)})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotAllowed
	}
	return MarkNews(ctx, q, projectID, now)
}
