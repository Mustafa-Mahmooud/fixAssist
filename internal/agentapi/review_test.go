package agentapi_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yourname/fixassist/internal/autofix"
)

// Every pull request gets a safety verdict: what will let a merge happen
// without a person (slice 5). Until then the run still waits for one.
func TestSafetyVerdict(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.setAutofix(true, autofix.RuleAgent)
	issue, _ := f.highIssue(f.pid, "dotnet_ef_out_of_range")

	// The agent's fix: the daemon is told to have it reviewed, and a clean
	// review passes, but the merge still waits for the founder.
	_, key := f.session()
	if text, isErr := f.stool(key, "start_fix", map[string]any{"issue_id": issue, "reason": "Orders fail."}); isErr {
		t.Fatal(text)
	}
	fix := f.claimSupervising(f.token)
	if fix == nil || fix["kind"] != "fix" || fix["review"] != true {
		t.Fatalf("fix task = %v", fix)
	}
	run := num(fix["run_id"])
	if st, out := f.event(f.token, run, map[string]any{"event": "pr_opened", "pr_url": "https://github.com/acme/shop/pull/20",
		"files": []string{"Models/Product.cs"}, "required_checks": true, "auto_merge": true,
		"review": map[string]any{"reviewed": true, "approved": true, "tested": true, "added": 1, "removed": 1}}); st != 200 {
		t.Fatalf("pr_opened: %d %v", st, out)
	}
	r := f.run(run)
	if r.ReviewStatus != autofix.ReviewPassed || len(r.ReviewNotes) != 0 || r.State != autofix.AwaitingMergeApproval || r.AutoMerge {
		t.Fatalf("clean agent fix: status %q notes %v state %s auto-merge %v", r.ReviewStatus, r.ReviewNotes, r.State, r.AutoMerge)
	}
	// The agent sees the verdict.
	text, _ := f.stool(key, "get_issue", map[string]any{"issue_id": issue})
	mustContain(t, "get_issue", text, "safety review: passed")

	// A person's fix on a risky path: no reviewer ran (the task said so),
	// and the project's risky paths leave it to a person anyway.
	issue2, _ := f.highIssue(f.pid, "node_unique_chain")
	run2, err := autofix.Start(ctx, f.pool, f.pid, issue2, 0, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if task := f.claimSupervising(f.token); task == nil || num(task["run_id"]) != run2.ID || task["review"] == true {
		t.Fatalf("person's task = %v", task)
	}
	f.event(f.token, run2.ID, map[string]any{"event": "pr_opened", "pr_url": "https://github.com/acme/shop/pull/21",
		"files": []string{"src/auth/session.ts"}, "required_checks": true,
		"review": map[string]any{"reviewed": false, "reason": "a person approved this fix, so they review it", "tested": true}})
	r = f.run(run2.ID)
	has := func(want string) bool {
		return slices.ContainsFunc(r.ReviewNotes, func(n string) bool { return strings.Contains(n, want) })
	}
	if r.ReviewStatus != autofix.ReviewNeedsPerson || !has("risky paths: src/auth/session.ts") || !has("No independent review") {
		t.Errorf("risky person's fix: %q %v", r.ReviewStatus, r.ReviewNotes)
	}

	// A daemon before 0.6.0 sends no review: not reviewed, never passed.
	issue3, _ := f.highIssue(f.pid, "python_bad_format")
	run3, _ := autofix.Start(ctx, f.pool, f.pid, issue3, 0, "", time.Now())
	if task := f.claim(f.token); task == nil || num(task["run_id"]) != run3.ID {
		t.Fatalf("old daemon's task = %v", task)
	}
	f.event(f.token, run3.ID, map[string]any{"event": "pr_opened", "pr_url": "https://github.com/acme/shop/pull/22", "files": []string{"a.py"}, "required_checks": true})
	if r = f.run(run3.ID); r.ReviewStatus != "" || r.ReviewNotes == nil || len(r.ReviewNotes) != 0 {
		t.Errorf("old daemon: %q %v", r.ReviewStatus, r.ReviewNotes)
	}
}
