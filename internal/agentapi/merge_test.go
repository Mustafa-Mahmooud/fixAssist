package agentapi_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/yourname/fixassist/internal/autofix"
)

const reviewedHead = "0123456789abcdef0123456789abcdef01234567"

// agentFixWithPR has the agent start a fix for a fresh issue and the
// daemon open its pull request with the given safety review and head.
func (f *fx) agentFixWithPR(key, fixture string, review map[string]any, head string) int64 {
	f.t.Helper()
	issue, _ := f.highIssue(f.pid, fixture)
	if text, isErr := f.stool(key, "start_fix", map[string]any{"issue_id": issue, "reason": "Users hit it."}); isErr {
		f.t.Fatalf("start_fix: %s", text)
	}
	task := f.claimSupervising(f.token)
	if task == nil || task["kind"] != "fix" {
		f.t.Fatalf("fix task = %v", task)
	}
	run := num(task["run_id"])
	if st, out := f.event(f.token, run, map[string]any{"event": "pr_opened", "pr_url": "https://github.com/acme/shop/pull/50",
		"files": []string{"src/cart.ts"}, "required_checks": true, "review": review, "head_commit": head}); st != 200 {
		f.t.Fatalf("pr_opened: %d %v", st, out)
	}
	return run
}

// claimPinning polls once as a 0.8.0 daemon: it supervises, rolls back and
// pins merges to the reviewed commit.
func (f *fx) claimPinning() map[string]any {
	f.t.Helper()
	st, out := f.call(f.token, "POST", "/agent/v1/autofix/claim", map[string]any{"hostname": "laptop", "version": "0.8.0", "wait": 0,
		"supervise": true, "rollback": true, "pin": true})
	if st != 200 {
		f.t.Fatalf("claim: %d %v", st, out)
	}
	t, _ := out["task"].(map[string]any)
	return t
}

// news gives the agent something to look at, so the next poll starts a session.
func (f *fx) news() {
	f.t.Helper()
	if _, err := f.pool.Exec(context.Background(), "update projects set agent_news_at = now() where id = $1", f.pid); err != nil {
		f.t.Fatal(err)
	}
}

var passed = map[string]any{"reviewed": true, "approved": true, "tested": true, "added": 2, "removed": 1}

// The agent merges a fix only when everything the founder chose holds, and
// the merge is pinned to the reviewed commit.
func TestAgentMerge(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.setAutofix(true, autofix.RuleAgent)
	// A quiet agent project (no news, no open issue): no session, and the
	// poll answers normally (it used to fail: the due check was NULL).
	if task := f.claimSupervising(f.token); task != nil {
		t.Fatalf("a session with nothing to do: %v", task)
	}
	f.news()
	_, key := f.session()

	run := f.agentFixWithPR(key, "dotnet_ef_out_of_range", passed, reviewedHead)
	if r := f.run(run); r.State != autofix.AwaitingMergeApproval || r.ReviewStatus != autofix.ReviewPassed || r.HeadCommit != reviewedHead {
		t.Fatalf("pull request: %s %s %q", r.State, r.ReviewStatus, r.HeadCommit)
	}
	merge := func(run int64) (string, bool) {
		return f.stool(key, "merge", map[string]any{"run_id": run, "reason": "Review passed; checkout is down."})
	}

	// Agent mode alone doesn't merge: the founder's second opt-in.
	if text, isErr := merge(run); !isErr || !strings.Contains(text, "hasn't let you merge") {
		t.Fatalf("merge without the opt-in: %v %s", isErr, text)
	}
	if err := autofix.SetAgentCanMerge(ctx, f.pool, f.pid, true); err != nil {
		t.Fatal(err)
	}
	if _, isErr := f.stool(key, "merge", map[string]any{"run_id": run}); !isErr {
		t.Error("merge without a reason")
	}
	if text, isErr := merge(run); isErr {
		t.Fatalf("merge: %s", text)
	}
	if r := f.run(run); r.State != autofix.MergeApproved || r.MergeApprovedBy != autofix.MergeByAgent {
		t.Fatalf("after merge: %s by %s", r.State, r.MergeApprovedBy)
	}
	// A daemon that can't pin merges (before 0.8.0) never gets it.
	if task := f.claimSupervising(f.token); task != nil && task["kind"] == "merge" {
		t.Fatalf("an unpinning daemon got the agent's merge: %v", task)
	}
	// One that can turns on auto-merge, pinned to the reviewed commit.
	task := f.claimPinning()
	if task == nil || task["kind"] != "merge" || task["head_commit"] != reviewedHead || task["auto_merge_allowed"] != true {
		t.Fatalf("merge task = %v", task)
	}
	// It merged with a head the review didn't see: the founder is told.
	other := "fedcba9876543210fedcba9876543210fedcba98"
	if st, out := f.event(f.token, run, map[string]any{"event": "merged", "merge_commit": "abc1234def", "merged_head": other}); st != 200 {
		t.Fatalf("merged: %d %v", st, out)
	}
	if r := f.run(run); len(f.unreviewed) != 1 || f.unreviewed[0] != run || !strings.Contains(r.Error, "didn't see") {
		t.Errorf("unreviewed merge: notices %v, note %q", f.unreviewed, r.Error)
	}

	// Refused: a review that leaves it to the founder, a fix from a daemon
	// that didn't record the reviewed commit, a fix a person started.
	needs := f.agentFixWithPR(key, "node_unique_chain", map[string]any{"reviewed": true, "approved": false, "reason": "adds a URL", "tested": true}, reviewedHead)
	if text, isErr := merge(needs); !isErr || !strings.Contains(text, "safety review leaves the merge to the founder") {
		t.Errorf("merge a needs-person fix: %v %s", isErr, text)
	}
	noHead := f.agentFixWithPR(key, "node_null_property", passed, "")
	if text, isErr := merge(noHead); !isErr || !strings.Contains(text, "older than 0.8.0") {
		t.Errorf("merge without a reviewed commit: %v %s", isErr, text)
	}
	issue, _ := f.highIssue(f.pid, "python_bad_format")
	person, err := autofix.Start(ctx, f.pool, f.pid, issue, 0, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.claimSupervising(f.token)
	f.event(f.token, person.ID, map[string]any{"event": "pr_opened", "pr_url": "https://github.com/acme/shop/pull/51",
		"files": []string{"a.py"}, "required_checks": true, "review": passed, "head_commit": reviewedHead})
	if text, isErr := merge(person.ID); !isErr || !strings.Contains(text, "isn't waiting for a merge approval") && !strings.Contains(text, "A person started") {
		t.Errorf("merge a person's fix: %v %s", isErr, text)
	}

	// At most 3 merges an hour (the earlier fixes' starts are aged out of
	// the separate 3-an-hour start budget, so only the merge budget applies).
	if _, err := f.pool.Exec(ctx, "update autofix_runs set merge_approved_by = 'agent', merge_approved_at = now() where id in ($1, $2)", needs, noHead); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, "update autofix_runs set approved_at = now() - interval '2 hours' where project_id = $1", f.pid); err != nil {
		t.Fatal(err)
	}
	ok := f.agentFixWithPR(key, "python_missing_table", passed, reviewedHead)
	if text, isErr := merge(ok); !isErr || !strings.Contains(text, "budget") {
		t.Errorf("a 4th merge this hour: %v %s", isErr, text)
	}
}

// The global stop halts everything autonomous on every project at once;
// what a person approved still goes through.
func TestGlobalStop(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	m := &fakeMailer{}
	now := time.Now()
	f.setAutofix(true, autofix.RuleAgent)
	f.news()
	_, key := f.session()

	// An agent's fix waiting for the daemon, and a person's.
	agentIssue, _ := f.highIssue(f.pid, "dotnet_ef_out_of_range")
	if text, isErr := f.stool(key, "start_fix", map[string]any{"issue_id": agentIssue, "reason": "r"}); isErr {
		t.Fatal(text)
	}
	personIssue, _ := f.highIssue(f.pid, "node_unique_chain")
	person, err := autofix.Start(ctx, f.pool, f.pid, personIssue, 0, "", now)
	if err != nil {
		t.Fatal(err)
	}

	if err := autofix.SetStopped(ctx, f.pool, true, "", "ops@example.com", now); err != autofix.ErrStopReason {
		t.Errorf("a stop without a reason: %v", err)
	}
	if err := autofix.SetStopped(ctx, f.pool, true, "Investigating a bad merge.", "ops@example.com", now); err != nil {
		t.Fatal(err)
	}
	// The agent's key stops working at once, and no new session starts.
	if st, _ := f.srpc(key, "tools/list", nil); st != 401 {
		t.Errorf("session key during the stop: %d", st)
	}
	// The daemon gets the person's fix, never the agent's.
	if task := f.claimSupervising(f.token); task == nil || num(task["run_id"]) != person.ID {
		t.Fatalf("claim during the stop = %v", task)
	}
	f.event(f.token, person.ID, map[string]any{"event": "failed", "message": "x"})
	if task := f.claimSupervising(f.token); task != nil {
		t.Fatalf("an autonomous task during the stop: %v", task)
	}
	// The "auto" rule starts nothing, and the agent's tools refuse.
	f.setAutofix(true, autofix.RuleAuto)
	f.qualify(personIssue, 50)
	if st, err := autofix.Sweep(ctx, f.pool, m, now); err != nil || st.AutoStarted != 0 {
		t.Errorf("the auto rule started a fix during the stop: %+v %v", st, err)
	}
	f.setAutofix(true, autofix.RuleAgent)
	if _, refusal, err := autofix.AgentStart(ctx, f.pool, f.pid, personIssue, "", now); err != nil || !strings.Contains(refusal, "paused everything autonomous") {
		t.Errorf("start_fix during the stop: %q %v", refusal, err)
	}

	// Merges already queued on GitHub: the agent's auto-merge is flagged for
	// the daemon to turn off, the founder's isn't. Turned off, the agent's
	// waits for an approval again.
	var agentPR, userPR int64
	for _, x := range []struct {
		by string
		id *int64
	}{{"agent", &agentPR}, {"user", &userPR}} {
		is, _ := f.highIssue(f.pid, map[string]string{"agent": "python_missing_table", "user": "python_not_null"}[x.by])
		if err := f.pool.QueryRow(ctx, `insert into autofix_runs (project_id, issue_id, state, approved_by, pr_url, auto_merge, merge_approved_by, merge_approved_at)
			values ($1, $2, 'pr_opened', 'agent', 'https://github.com/acme/shop/pull/60', true, $3, now()) returning id`, f.pid, is, x.by).Scan(x.id); err != nil {
			t.Fatal(err)
		}
	}
	_, out := f.call(f.token, "GET", "/agent/v1/autofix/prs", nil)
	flags := map[int64]bool{}
	for _, p := range out["prs"].([]any) {
		pr := p.(map[string]any)
		flags[num(pr["run_id"])] = pr["disable_auto"] == true
	}
	if !flags[agentPR] || flags[userPR] {
		t.Fatalf("disable_auto flags = %v (agent %d, user %d)", flags, agentPR, userPR)
	}
	if st, out := f.event(f.token, agentPR, map[string]any{"event": "auto_merge_disabled"}); st != 200 {
		t.Fatalf("auto_merge_disabled: %d %v", st, out)
	}
	if r := f.run(agentPR); r.State != autofix.AwaitingMergeApproval || r.AutoMerge || r.MergeApprovedBy != "" {
		t.Errorf("after turning auto-merge off: %s auto %v by %q", r.State, r.AutoMerge, r.MergeApprovedBy)
	}
	if st, _ := f.event(f.token, userPR, map[string]any{"event": "auto_merge_disabled"}); st != 422 {
		t.Errorf("the founder's merge was turned off: %d", st)
	}

	// A rollback asked for before the stop doesn't fail as "no daemon took
	// it" while the stop holds it back.
	rbIssue, _ := f.highIssue(f.pid, "python_unique_chain")
	var rb int64
	if err := f.pool.QueryRow(ctx, `insert into autofix_runs (project_id, issue_id, state, approved_by, merged_at, merge_commit, rollback_signal, rollback_state, rollback_by, rollback_at)
		values ($1, $2, 'merged', 'agent', now(), 'abcdef1234', 'came_back', 'requested', 'agent', now() - interval '2 hours') returning id`, f.pid, rbIssue).Scan(&rb); err != nil {
		t.Fatal(err)
	}
	if _, err := autofix.Sweep(ctx, f.pool, m, now); err != nil {
		t.Fatal(err)
	}
	if r := f.run(rb); r.RollbackState != autofix.RollbackRequested {
		t.Errorf("a held rollback failed during the stop: %s %q", r.RollbackState, r.RollbackReason)
	}

	// Resumed: the agent's waiting fix goes to the daemon (after the held
	// rollback, which comes first).
	if err := autofix.SetStopped(ctx, f.pool, false, "", "ops@example.com", now); err != nil {
		t.Fatal(err)
	}
	if task := f.claimPinning(); task == nil || task["kind"] != "rollback" || num(task["run_id"]) != rb {
		t.Fatalf("after resuming, the held rollback: %v", task)
	}
	if task := f.claimSupervising(f.token); task == nil || task["kind"] != "fix" || num(task["issue_id"]) != agentIssue {
		t.Errorf("after resuming: %v", task)
	}

	// A founder's own merge approval is never pinned: they may have pushed
	// an edit to the branch before approving.
	var mine int64
	is, _ := f.highIssue(f.pid, "node_null_property")
	if err := f.pool.QueryRow(ctx, `insert into autofix_runs (project_id, issue_id, state, approved_by, pr_url, head_commit, merge_approved_by, merge_approved_at)
		values ($1, $2, 'merge_approved', 'rule', 'https://github.com/acme/shop/pull/61', $3, 'user', now()) returning id`, f.pid, is, reviewedHead).Scan(&mine); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, "update autofix_runs set state = 'failed' where state = 'claimed'"); err != nil {
		t.Fatal(err)
	}
	if task := f.claimPinning(); task == nil || task["kind"] != "merge" || num(task["run_id"]) != mine || task["head_commit"] != nil {
		t.Errorf("the founder's merge task = %v", task)
	}
}
