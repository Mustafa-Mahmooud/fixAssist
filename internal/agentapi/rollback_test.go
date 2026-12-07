package agentapi_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/yourname/fixassist/internal/autofix"
)

// mergedRun makes a fix run started by `by` for the issue and merges it
// through the daemon API, as of `ago`, with the given merge commit.
func (f *fx) mergedRun(issue int64, by string, ago time.Duration, commit string) int64 {
	f.t.Helper()
	ctx := context.Background()
	var id int64
	// Created an hour before the merge: a merge is never recorded as
	// earlier than its run.
	created := time.Now().Add(-ago - time.Hour)
	if err := f.pool.QueryRow(ctx, `insert into autofix_runs (project_id, issue_id, suggestion_id, state, approved_by, approved_at, pr_url, created_at)
		values ($1, $2, (select max(id) from fix_suggestions where issue_id = $2), 'awaiting_merge_approval', $3, $4,
		        'https://github.com/acme/shop/pull/30', $4) returning id`, f.pid, issue, by, created).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	mergedAt := time.Now().Add(-ago).UTC().Truncate(time.Second)
	if st, out := f.event(f.token, id, map[string]any{"event": "merged", "merged_at": mergedAt, "merge_commit": commit}); st != 200 {
		f.t.Fatalf("merged: %d %v", st, out)
	}
	return id
}

// cameBack records that the fix didn't hold, as verify does when the
// error happens again on the fixed version, hit by `users` distinct users.
func (f *fx) cameBack(issue int64, users int) {
	f.t.Helper()
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, "update fix_attempts set outcome = 'failed', outcome_at = now() where issue_id = $1", issue); err != nil {
		f.t.Fatal(err)
	}
	for u := range users {
		if _, err := f.pool.Exec(ctx, `insert into events (project_id, received_at, kind, fingerprint, user_hash)
			select project_id, now(), kind, fingerprint, $2 from issues where id = $1`, issue, fmt.Sprintf("user-%d", u)); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *fx) claimRollback() map[string]any {
	f.t.Helper()
	st, out := f.call(f.token, "POST", "/agent/v1/autofix/claim", map[string]any{"hostname": "laptop", "version": "0.7.0", "wait": 0, "rollback": true})
	if st != 200 {
		f.t.Fatalf("claim: %d %v", st, out)
	}
	t, _ := out["task"].(map[string]any)
	return t
}

// The agent rolls back a fix whose error came back: never without a sign,
// only once, nothing else starts on the issue meanwhile, the founder hears
// when the revert opens, and the revert reopens the issue.
func TestRollbackByAgent(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	m := &fakeMailer{}
	f.setAutofix(true, autofix.RuleAgent)
	issue, _ := f.highIssue(f.pid, "dotnet_ef_out_of_range")
	run := f.mergedRun(issue, autofix.ByAgent, 10*time.Minute, "abc1234def567")
	if r := f.run(run); r.MergeCommit != "abc1234def567" || !r.MergedAt.Valid {
		t.Fatalf("merge not recorded: %+v", r)
	}
	_, key := f.session()

	// No sign yet: the agent can't roll it back.
	if st, err := autofix.Sweep(ctx, f.pool, m, time.Now()); err != nil || st.RollbackSignals != 0 {
		t.Fatalf("signal without cause: %+v %v", st, err)
	}
	if text, isErr := f.stool(key, "rollback", map[string]any{"run_id": run, "reason": "just in case"}); !isErr || !strings.Contains(text, "Nothing shows") {
		t.Errorf("rollback without a sign: %v %s", isErr, text)
	}

	// The error came back (one user: the agent may act on it, the backstop
	// wouldn't).
	f.cameBack(issue, 1)
	if st, err := autofix.Sweep(ctx, f.pool, m, time.Now()); err != nil || st.RollbackSignals != 1 || st.Rollbacks != 0 {
		t.Fatalf("came back: %+v %v", st, err)
	}
	if r := f.run(run); r.RollbackSignal != autofix.SignalCameBack || r.RollbackSignalUsers != 1 || r.RollbackState != "" {
		t.Fatalf("after the signal: %s users %d / %s", r.RollbackSignal, r.RollbackSignalUsers, r.RollbackState)
	}
	text, _ := f.stool(key, "list_issues", nil)
	mustContain(t, "list_issues", text, "Merged fixes with a sign they broke something", "came_back", "rollback(run_id)")

	// The agent decides: a reason is required, then once only.
	if _, isErr := f.stool(key, "rollback", map[string]any{"run_id": run}); !isErr {
		t.Error("rollback without a reason")
	}
	if text, isErr := f.stool(key, "rollback", map[string]any{"run_id": run, "reason": "The fix didn't stop the error."}); isErr {
		t.Fatal(text)
	}
	if text, isErr := f.stool(key, "rollback", map[string]any{"run_id": run, "reason": "again"}); !isErr || !strings.Contains(text, "already") {
		t.Errorf("rolled back twice: %v %s", isErr, text)
	}
	if r := f.run(run); r.RollbackState != autofix.RollbackRequested || r.RollbackBy != autofix.RollbackByAgent {
		t.Fatalf("requested: %s by %s", r.RollbackState, r.RollbackBy)
	}
	if len(f.undone) != 0 {
		t.Error("the founder was told before the revert existed")
	}

	// Nothing else starts on the issue while it's being rolled back.
	if text, isErr := f.stool(key, "start_fix", map[string]any{"issue_id": issue, "reason": "Try again."}); !isErr || !strings.Contains(text, "being rolled back") {
		t.Errorf("start_fix during the rollback: %v %s", isErr, text)
	}
	if _, err := autofix.Start(ctx, f.pool, f.pid, issue, 0, "", time.Now()); err != autofix.ErrNotAllowed {
		t.Errorf("Auto-fix this during the rollback: %v", err)
	}

	// Only a daemon that can roll back gets the task.
	if task := f.claim(f.token); task != nil {
		t.Fatalf("an older daemon got a task: %v", task)
	}
	task := f.claimRollback()
	if task == nil || task["kind"] != "rollback" || task["merge_commit"] != "abc1234def567" || task["auto_merge_allowed"] != true ||
		!strings.HasPrefix(task["branch"].(string), "fixassist/revert-run-") {
		t.Fatalf("rollback task = %v", task)
	}
	if again := f.claimRollback(); again != nil {
		t.Fatalf("the rollback was handed out twice: %v", again)
	}

	// The revert opens: the founder hears, worded by whether it auto-merges.
	if st, _ := f.event(f.token, run, map[string]any{"event": "rollback_opened", "pr_url": "javascript:x"}); st != 422 {
		t.Errorf("non-https revert URL: %d", st)
	}
	if st, out := f.event(f.token, run, map[string]any{"event": "rollback_opened", "pr_url": "https://github.com/acme/shop/pull/31",
		"required_checks": true, "auto_merge": true}); st != 200 {
		t.Fatalf("rollback_opened: %d %v", st, out)
	}
	if r := f.run(run); !r.RollbackAutoMerge || len(f.undone) != 1 {
		t.Errorf("after the revert opened: auto-merge %v, notices %v", r.RollbackAutoMerge, f.undone)
	}
	if _, out := f.call(f.token, "GET", "/agent/v1/autofix/rollbacks", nil); len(out["rollbacks"].([]any)) != 1 {
		t.Fatalf("open reverts = %v", out)
	}
	if st, out := f.event(f.token, run, map[string]any{"event": "rollback_merged"}); st != 200 {
		t.Fatalf("rollback_merged: %d %v", st, out)
	}
	var status string
	_ = f.pool.QueryRow(ctx, "select status from issues where id = $1", issue).Scan(&status)
	if r := f.run(run); r.RollbackState != autofix.RollbackDone || status != "open" {
		t.Errorf("after the revert merged: rollback %s, issue %s", r.RollbackState, status)
	}
	// Undone: the issue can be fixed again.
	if _, err := autofix.Start(ctx, f.pool, f.pid, issue, 0, "", time.Now()); err != nil {
		t.Errorf("Auto-fix this after the rollback: %v", err)
	}

	// The agent can't undo an older fix with a newer one on top, or one
	// with no known merge commit.
	issue2, _ := f.highIssue(f.pid, "node_unique_chain")
	old := f.mergedRun(issue2, autofix.ByAgent, 3*time.Hour, "aaaaaaa1111")
	f.mergedRun(issue2, autofix.ByAgent, time.Hour, "bbbbbbb2222")
	if _, err := f.pool.Exec(ctx, "update autofix_runs set rollback_signal = 'came_back', rollback_signal_at = now() where id = $1", old); err != nil {
		t.Fatal(err)
	}
	if text, isErr := f.stool(key, "rollback", map[string]any{"run_id": old, "reason": "r"}); !isErr || !strings.Contains(text, "newer fix") {
		t.Errorf("rolled back under a newer fix: %v %s", isErr, text)
	}
	issue3, _ := f.highIssue(f.pid, "python_bad_format")
	noCommit := f.mergedRun(issue3, autofix.ByAgent, time.Hour, "")
	if _, err := f.pool.Exec(ctx, "update autofix_runs set rollback_signal = 'came_back', rollback_signal_at = now() where id = $1", noCommit); err != nil {
		t.Fatal(err)
	}
	if text, isErr := f.stool(key, "rollback", map[string]any{"run_id": noCommit, "reason": "r"}); !isErr || !strings.Contains(text, "by hand") {
		t.Errorf("rolled back with no merge commit: %v %s", isErr, text)
	}
}

// The server rolls back on its own: at once without an agent, after the
// backstop delay with one, and only with two users behind the signal. A
// new error on the fixed version is a sign too; a fix a person started, or
// one merged over a day ago, is never watched. Rollbacks that can't happen
// on their own are the founder's, and they're told.
func TestRollbackBackstop(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	m := &fakeMailer{}
	now := time.Now()

	// The "auto" rule, one user: a signal, but the server doesn't act.
	f.setAutofix(true, autofix.RuleAuto)
	issue, sug := f.highIssue(f.pid, "dotnet_ef_out_of_range")
	run := f.mergedRun(issue, autofix.ByAuto, 10*time.Minute, "1111111aaaa")
	f.cameBack(issue, 1)
	if st, err := autofix.Sweep(ctx, f.pool, m, now); err != nil || st.RollbackSignals != 1 || st.Rollbacks != 0 {
		t.Fatalf("one user: %+v %v", st, err)
	}
	// Two users: the next sweep rolls back.
	if _, err := f.pool.Exec(ctx, "update autofix_runs set rollback_signal_users = 2 where id = $1", run); err != nil {
		t.Fatal(err)
	}
	if st, err := autofix.Sweep(ctx, f.pool, m, now); err != nil || st.Rollbacks != 1 {
		t.Fatalf("two users: %+v %v", st, err)
	}
	if r := f.run(run); r.RollbackState != autofix.RollbackRequested || r.RollbackBy != autofix.RollbackByAuto {
		t.Fatalf("auto rule rollback: %s by %s", r.RollbackState, r.RollbackBy)
	}

	// As it really happens: the error came back, so the issue is explained
	// again. The "auto" rule doesn't start a new fix while the old one is
	// being reverted; it does once the revert merged.
	if _, err := f.pool.Exec(ctx, "update issues set status = 'open', last_seen_at = now(), impact_score = 20 where id = $1", issue); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into fix_suggestions (issue_id, origin, prompt_version, target_agent, severity, title, what_broke, who_is_affected, fix_prompt, how_to_check, attempt)
		values ($1, 'catalog', 'v1', 'cursor', 'high', 't', 'w', 'w', 'p', 'c', 2)`, issue); err != nil {
		t.Fatal(err)
	}
	if _, created, err := autofix.Consider(ctx, f.pool, issue, sug, now); err != nil || created {
		t.Fatalf("Consider started a fix during the rollback: %v %v", created, err)
	}
	if st, err := autofix.Sweep(ctx, f.pool, m, now); err != nil || st.AutoStarted != 0 {
		t.Fatalf("a fix started during the rollback: %+v %v", st, err)
	}
	if task := f.claimRollback(); task == nil || num(task["run_id"]) != run {
		t.Fatalf("rollback claim = %v", task)
	}
	f.event(f.token, run, map[string]any{"event": "rollback_opened", "pr_url": "https://github.com/acme/shop/pull/40"})
	f.event(f.token, run, map[string]any{"event": "rollback_merged"})
	if st, err := autofix.Sweep(ctx, f.pool, m, now); err != nil || st.AutoStarted != 1 {
		t.Fatalf("no new fix after the revert merged: %+v %v", st, err)
	}

	// The agent: a new error on the version that shipped the fix, by two
	// users. The agent gets 30 minutes; then the server rolls back.
	f.setAutofix(true, autofix.RuleAgent)
	issue2, _ := f.highIssue(f.pid, "node_unique_chain")
	run2 := f.mergedRun(issue2, autofix.ByAgent, 10*time.Minute, "2222222bbbb")
	newIssue := f.storeEvent(f.pid, "python_bad_format")
	if _, err := f.pool.Exec(ctx, "update issues set verify_release_id = 'r9' where id = $1", issue2); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, "update issues set first_release_id = 'r9', first_seen_at = now(), event_count = 3, user_count = 2 where id = $1", newIssue); err != nil {
		t.Fatal(err)
	}
	if st, err := autofix.Sweep(ctx, f.pool, m, now); err != nil || st.RollbackSignals != 1 || st.Rollbacks != 0 {
		t.Fatalf("agent, at once: %+v %v", st, err)
	}
	if r := f.run(run2); r.RollbackSignal != autofix.SignalNewIssue || r.RollbackSignalUsers != 2 || !strings.Contains(r.RollbackSignalNote, "first appeared on the version") {
		t.Fatalf("new issue signal: %s users %d %q", r.RollbackSignal, r.RollbackSignalUsers, r.RollbackSignalNote)
	}
	later := now.Add(autofix.RollbackBackstop + time.Minute)
	if st, err := autofix.Sweep(ctx, f.pool, m, later); err != nil || st.Rollbacks != 1 {
		t.Fatalf("agent, after the backstop delay: %+v %v", st, err)
	}
	if r := f.run(run2); r.RollbackState != autofix.RollbackRequested || r.RollbackBy != autofix.RollbackByAuto {
		t.Fatalf("backstop: %s by %s", r.RollbackState, r.RollbackBy)
	}

	// Never watched: a fix a person started, or one merged over a day ago.
	issue3, _ := f.highIssue(f.pid, "python_missing_table")
	run3 := f.mergedRun(issue3, autofix.ByUser, 10*time.Minute, "3333333cccc")
	issue4, _ := f.highIssue(f.pid, "python_not_null")
	run4 := f.mergedRun(issue4, autofix.ByAgent, 25*time.Hour, "4444444dddd")
	f.cameBack(issue3, 2)
	f.cameBack(issue4, 2)
	if st, err := autofix.Sweep(ctx, f.pool, m, later); err != nil || st.RollbackSignals != 0 {
		t.Fatalf("watched a person's or an old fix: %+v %v", st, err)
	}
	if f.run(run3).RollbackSignal != "" || f.run(run4).RollbackSignal != "" {
		t.Error("signal on a person's or an old fix")
	}

	// No merge commit known: the founder is asked to revert it by hand,
	// instead of a rollback that can only fail.
	issue5, _ := f.highIssue(f.pid, "python_unique_chain")
	run5 := f.mergedRun(issue5, autofix.ByAgent, 10*time.Minute, "")
	f.cameBack(issue5, 2)
	byHand := len(m.rollback)
	signalled := later.Add(time.Minute)
	if st, err := autofix.Sweep(ctx, f.pool, m, signalled); err != nil || st.RollbackSignals != 1 {
		t.Fatalf("no merge commit, signal: %+v %v", st, err)
	}
	if _, err := autofix.Sweep(ctx, f.pool, m, signalled.Add(autofix.RollbackBackstop+time.Minute)); err != nil {
		t.Fatal(err)
	}
	if r := f.run(run5); r.RollbackState != autofix.RollbackFailed || !strings.Contains(r.RollbackReason, "Revert the pull request on GitHub") || len(m.rollback) != byHand+1 {
		t.Errorf("no merge commit: %s %q, notices %v", r.RollbackState, r.RollbackReason, m.rollback)
	}

	// No daemon took run2's rollback (asked for at `later`) within the
	// hour: it fails, and the founder is told.
	byHand = len(m.rollback)
	if st, err := autofix.Sweep(ctx, f.pool, m, later.Add(autofix.RollbackUnclaimedAfter+time.Minute)); err != nil || st.RollbacksStale != 1 {
		t.Fatalf("unclaimed: %+v %v", st, err)
	}
	if r := f.run(run2); r.RollbackState != autofix.RollbackFailed || len(m.rollback) != byHand+1 {
		t.Errorf("unclaimed rollback: %s, notices %v", r.RollbackState, m.rollback)
	}
}
