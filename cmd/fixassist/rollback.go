package main

// Rolling back a merged fix (docs/autonomous-autofix-fdr.md, slice 4). The
// agent, or Fix Assistant's backstop, asked for it because the fix showed
// a sign it broke something. This is plain git: revert the merge commit
// on a new branch off the base, push, and open a pull request that merges
// on green checks. No AI writes anything here, so there is nothing to
// review: the revert brings back code the founder already had. Hooks are
// off for every git command (gitArgs), as for fixes.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var reCommitID = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// revertCommit reverts commit in the worktree: a squash or rebase merge
// is one commit, a merge commit is reverted against its first parent. On
// a conflict (the code changed since the fix) nothing is left half-done.
func revertCommit(ctx context.Context, wt, commit string) error {
	if !reCommitID.MatchString(commit) {
		return fmt.Errorf("%q isn't a commit id", commit)
	}
	out, err := git(ctx, wt, "rev-list", "--parents", "-n", "1", commit)
	if err != nil {
		return fmt.Errorf("the fix's merge commit %s isn't on the branch: %v", clip(commit, 12), err)
	}
	args := []string{"revert", "--no-edit"}
	if len(strings.Fields(string(out))) > 2 {
		args = append(args, "-m", "1")
	}
	if _, err := git(ctx, wt, append(args, commit)...); err != nil {
		_, _ = git(ctx, wt, "revert", "--abort")
		return fmt.Errorf("the revert conflicts with changes made since the fix, so a person has to undo it: %v", err)
	}
	return nil
}

// rollback reverts a merged fix and opens the revert's pull request.
func (w *worker) rollback(ctx context.Context, t *Task) {
	w.logf("run %d: rolling back the fix for issue #%d", t.RunID, t.IssueID)
	fail := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		w.logf("run %d: rollback failed: %s", t.RunID, msg)
		w.report(t, Event{Event: "rollback_failed", Message: msg})
	}
	if !reCommitID.MatchString(t.MergeCommit) {
		fail("Fix Assistant doesn't know which commit merged the fix (it merged before fixassist 0.7.0). Revert the pull request on GitHub: %s", t.PRURL)
		return
	}
	repo, remote := w.p.Repo, w.p.Remote
	base, err := w.baseFor(ctx, t)
	if err != nil {
		fail("%v", err)
		return
	}
	if _, err := git(ctx, repo, "fetch", remote, base); err != nil {
		fail("git fetch %s %s: %v", remote, base, err)
		return
	}
	wt := filepath.Join(os.TempDir(), "fixassist", fmt.Sprintf("revert-%d", t.RunID))
	_ = os.RemoveAll(wt)
	if _, err := git(ctx, repo, "worktree", "add", "-B", t.Branch, wt, remote+"/"+base); err != nil {
		fail("git worktree add: %v", err)
		return
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_, _ = git(c, repo, "worktree", "remove", "--force", wt)
		_, _ = git(c, repo, "branch", "-D", t.Branch)
	}()
	if err := revertCommit(ctx, wt, t.MergeCommit); err != nil {
		fail("%v. Revert it on GitHub: %s", err, t.PRURL)
		return
	}
	if _, err := git(ctx, wt, "push", "--force-with-lease", "-u", remote, t.Branch); err != nil {
		fail("git push: %v", err)
		return
	}
	body := fmt.Sprintf("Fix Assistant is undoing its automatic fix for issue #%d (run %d), because it showed a sign it broke something after the merge.\n\n"+
		"This is a plain `git revert` of %s, the commit that merged %s. No AI wrote it: it brings back the code you had before the fix. Fix Assistant reopens the issue once this merges.",
		t.IssueID, t.RunID, t.MergeCommit, t.PRURL)
	prOut, err := run(ctx, wt, nil, "gh", "pr", "create", "--base", base, "--head", t.Branch, "--title", "Revert: "+clip(t.Title, 60), "--body", body)
	if err != nil {
		fail("gh pr create: %v", err)
		return
	}
	prURL := lastURL(prOut)
	if prURL == "" {
		fail("gh pr create didn't print the pull request's URL")
		return
	}
	required, autoMerge := requiredChecks(ctx, repo, base), false
	if t.AutoMergeAllowed && required {
		if err := enableAutoMerge(ctx, repo, prURL, headCommit(ctx, wt)); err != nil {
			w.logf("run %d: auto-merge not turned on for the revert: %v", t.RunID, err)
		} else {
			autoMerge = true
		}
	}
	w.report(t, Event{Event: "rollback_opened", PRURL: prURL, RequiredChecks: required, AutoMerge: autoMerge})
	w.logf("run %d: revert %s (auto-merge %v)", t.RunID, prURL, autoMerge)
}

// checkRollbacks reports revert pull requests that were merged or closed.
func (w *worker) checkRollbacks(ctx context.Context) {
	prs, err := w.c.rollbacks(ctx)
	if err != nil {
		return
	}
	for _, pr := range prs {
		out, err := run(ctx, w.p.Repo, nil, "gh", "pr", "view", pr.PRURL, "--json", "state")
		if err != nil {
			continue
		}
		var v struct {
			State string `json:"state"`
		}
		if json.Unmarshal(out, &v) != nil {
			continue
		}
		t := &Task{RunID: pr.RunID, IssueID: pr.IssueID}
		switch v.State {
		case "MERGED":
			w.logf("run %d: the revert merged; the issue is open again", pr.RunID)
			w.report(t, Event{Event: "rollback_merged"})
		case "CLOSED":
			w.report(t, Event{Event: "rollback_failed", Message: "The revert pull request was closed without merging."})
		}
	}
}
