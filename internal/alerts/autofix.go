package alerts

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/yourname/fixassist/internal/store/db"
)

// MaxAutofixEmailsPerDay caps auto-fix approval emails per project; the rest
// wait on the issue page.
const MaxAutofixEmailsPerDay = 10

func (n *Notifier) issueLink(projectID, issueID int64) string {
	return fmt.Sprintf("%s/projects/%d/issues/%d", strings.TrimRight(n.BaseURL, "/"), projectID, issueID)
}

func (n *Notifier) autofixRun(ctx context.Context, q *db.Queries, r db.AutofixRun) (db.GetIssueForAnalysisRow, db.FixSuggestion, error) {
	is, err := q.GetIssueForAnalysis(ctx, r.IssueID)
	if err != nil {
		return is, db.FixSuggestion{}, err
	}
	var s db.FixSuggestion
	if r.SuggestionID.Valid {
		s, err = q.SuggestionByID(ctx, r.SuggestionID.Int64)
	} else {
		s, err = q.LatestSuggestion(ctx, r.IssueID)
	}
	return is, s, err
}

// AutofixApproval asks the founder to approve an auto-fix run. The link
// opens a confirm page; nothing is approved by opening it.
func (n *Notifier) AutofixApproval(ctx context.Context, r db.AutofixRun) error {
	q := db.New(n.Pool)
	sent, err := q.CountAutofixAlertsSince(ctx, db.CountAutofixAlertsSinceParams{ProjectID: r.ProjectID, Since: pgtype.Timestamptz{Time: n.now().Add(-24 * time.Hour), Valid: true}})
	if err != nil {
		return err
	}
	if sent >= MaxAutofixEmailsPerDay {
		return nil
	}
	is, s, err := n.autofixRun(ctx, q, r)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	link := n.issueLink(is.ProjectID, is.ID)
	approve := link
	if n.AutofixLink != nil {
		approve = n.AutofixLink(r.ID)
	}
	subject := fmt.Sprintf("[%s] Auto-fix? %s", is.ProjectName, s.Title)
	body := fmt.Sprintf("%s\n\n%s\n\nYour coding agent can fix this on its own: it works in a separate branch, opens a pull request, and merges it once your checks pass.\n\nApprove: %s\nDetails: %s\n", s.WhatBroke, s.WhoIsAffected, approve, link)
	html := RenderHTML(Email{
		Preheader: "Approve and your agent fixes it: " + s.WhatBroke,
		Label:     "Auto-fix",
		Tone:      "bad",
		Heading:   s.Title,
		Paras: []string{s.WhatBroke, s.WhoIsAffected,
			"Your coding agent can fix this on its own: it works in a separate branch, opens a pull request, and merges it once your checks pass."},
		Buttons: []Button{{"Auto-fix this", approve}, {"Open the issue", link}},
		Note:    "Nothing happens until you confirm on the next page.",
	})
	id, created, err := insertAlert(ctx, q, r.ProjectID, pgtype.Int8{Int64: r.IssueID, Valid: true}, "autofix", n.now().UTC(), subject, body)
	if err != nil || !created {
		return err
	}
	return n.deliver(ctx, q, id, r.ProjectID, "autofix", subject, body, html)
}

// AgentQuestion tells the founder the supervisor agent asked something.
// The email is a fixed notice with a link to the project's own Setup page:
// the agent read visitor-controlled evidence, so none of its words, and no
// link it wrote, goes into an email. The question is on the dashboard.
// The agent may ask at most autofix.MaxQuestionsPerDay a day.
func (n *Notifier) AgentQuestion(ctx context.Context, projectID int64) error {
	q := db.New(n.Pool)
	name, err := q.ProjectName(ctx, projectID)
	if err != nil {
		return err
	}
	link := fmt.Sprintf("%s/projects/%d/setup#agent", strings.TrimRight(n.BaseURL, "/"), projectID)
	subject := fmt.Sprintf("[%s] Your agent has a question", name)
	body := fmt.Sprintf("The Fix Assistant agent looking after %s has a question that only you can answer. Read it and answer on your dashboard:\n\n%s\n", name, link)
	html := RenderHTML(Email{
		Preheader: "The agent looking after your app needs you to decide something.",
		Label:     "Agent",
		Tone:      "warn",
		Heading:   "Your agent has a question",
		Paras:     []string{"The Fix Assistant agent looking after " + name + " has a question that only you can answer. It's on your dashboard."},
		Buttons:   []Button{{"Read and answer", link}},
	})
	id, created, err := insertAlert(ctx, q, projectID, pgtype.Int8{}, "agent_question", n.now().UTC(), subject, body)
	if err != nil || !created {
		return err
	}
	return n.deliver(ctx, q, id, projectID, "agent_question", subject, body, html)
}

// rollbackWhy is the signal behind a rollback, in words.
func rollbackWhy(r db.AutofixRun) string {
	if r.RollbackSignal == "new_issue" {
		return "a new error appeared on the version that shipped it"
	}
	return "the error came back after it was merged"
}

// RollbackOpened tells the founder a merged fix is being undone: the revert
// pull request exists. Whether it merges on its own is what the daemon
// reported (the branch requires checks), not a promise.
func (n *Notifier) RollbackOpened(ctx context.Context, r db.AutofixRun) error {
	q := db.New(n.Pool)
	is, s, err := n.autofixRun(ctx, q, r)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	link := n.issueLink(is.ProjectID, is.ID)
	why := rollbackWhy(r)
	next := "It merges once your checks pass, and your code goes back to what it was before the fix."
	if !r.RollbackAutoMerge {
		next = "Your branch doesn't require status checks, so it won't merge on its own: merge it on GitHub to undo the fix."
	}
	subject := fmt.Sprintf("[%s] Undoing the fix for: %s", is.ProjectName, s.Title)
	body := fmt.Sprintf("Fix Assistant opened a pull request that reverts an automatic fix, because %s. %s\n\nThe revert: %s\nDetails: %s\n", why, next, r.RollbackPrUrl, link)
	html := RenderHTML(Email{
		Preheader: "An automatic fix is being undone: " + why + ".",
		Label:     "Auto-fix",
		Tone:      "warn",
		Heading:   "Undoing a fix",
		Paras:     []string{"Fix Assistant opened a pull request that reverts its fix for “" + s.Title + "”, because " + why + ".", next},
		Buttons:   []Button{{"See the revert", r.RollbackPrUrl}, {"Open the issue", link}},
	})
	id, created, err := insertAlert(ctx, q, r.ProjectID, pgtype.Int8{Int64: r.IssueID, Valid: true}, "rollback", n.now().UTC(), subject, body)
	if err != nil || !created {
		return err
	}
	return n.deliver(ctx, q, id, r.ProjectID, "rollback", subject, body, html)
}

// UnreviewedMerge tells the founder a merge their agent approved ended
// with commits the safety review didn't see (someone pushed to the branch
// after the review): check what was added.
func (n *Notifier) UnreviewedMerge(ctx context.Context, r db.AutofixRun) error {
	q := db.New(n.Pool)
	is, s, err := n.autofixRun(ctx, q, r)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	link := n.issueLink(is.ProjectID, is.ID)
	subject := fmt.Sprintf("[%s] Check a merge: %s", is.ProjectName, s.Title)
	body := fmt.Sprintf("Your agent approved merging an automatic fix after its safety review passed, but the pull request merged with commits the review didn't see: someone pushed to its branch afterwards. Check what was added.\n\nThe pull request: %s\nDetails: %s\n", r.PrUrl, link)
	html := RenderHTML(Email{
		Preheader: "A fix merged with commits the safety review didn't see.",
		Label:     "Auto-fix",
		Tone:      "bad",
		Heading:   "Check a merge",
		Paras: []string{"Your agent approved merging the fix for “" + s.Title + "” after its safety review passed.",
			"But the pull request merged with commits the review didn't see: someone pushed to its branch afterwards. Check what was added."},
		Buttons: []Button{{"The pull request", r.PrUrl}, {"Open the issue", link}},
	})
	id, created, err := insertAlert(ctx, q, r.ProjectID, pgtype.Int8{Int64: r.IssueID, Valid: true}, "rollback", n.now().UTC(), subject, body)
	if err != nil || !created {
		return err
	}
	return n.deliver(ctx, q, id, r.ProjectID, "rollback", subject, body, html)
}

// RollbackNeedsYou tells the founder a fix that showed a sign it broke
// something couldn't be undone on its own (a conflict, a closed revert, no
// daemon, or no known merge commit), with the reason.
func (n *Notifier) RollbackNeedsYou(ctx context.Context, r db.AutofixRun) error {
	q := db.New(n.Pool)
	is, s, err := n.autofixRun(ctx, q, r)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	link := n.issueLink(is.ProjectID, is.ID)
	why := rollbackWhy(r)
	subject := fmt.Sprintf("[%s] A fix may need undoing: %s", is.ProjectName, s.Title)
	body := fmt.Sprintf("An automatic fix showed a sign it broke something (%s), and Fix Assistant couldn't undo it on its own: %s\n\nThe fix's pull request, to revert on GitHub if you agree: %s\nDetails: %s\n", why, r.RollbackReason, r.PrUrl, link)
	html := RenderHTML(Email{
		Preheader: "Fix Assistant couldn't undo a fix on its own.",
		Label:     "Auto-fix",
		Tone:      "bad",
		Heading:   "A fix may need undoing",
		Paras:     []string{"The automatic fix for “" + s.Title + "” showed a sign it broke something: " + why + ".", "Fix Assistant couldn't undo it on its own: " + r.RollbackReason},
		Buttons:   []Button{{"The fix's pull request", r.PrUrl}, {"Open the issue", link}},
	})
	id, created, err := insertAlert(ctx, q, r.ProjectID, pgtype.Int8{Int64: r.IssueID, Valid: true}, "rollback", n.now().UTC(), subject, body)
	if err != nil || !created {
		return err
	}
	return n.deliver(ctx, q, id, r.ProjectID, "rollback", subject, body, html)
}

// AutofixOffline sends an approved run's fix prompt to paste, because no
// daemon was online to take it. Skipped when the instant alert already
// emailed the same prompt in the last day.
func (n *Notifier) AutofixOffline(ctx context.Context, r db.AutofixRun) error {
	q := db.New(n.Pool)
	dup, err := q.InstantAlertedSince(ctx, db.InstantAlertedSinceParams{IssueID: pgtype.Int8{Int64: r.IssueID, Valid: true}, Since: pgtype.Timestamptz{Time: n.now().Add(-24 * time.Hour), Valid: true}})
	if err != nil || dup {
		return err
	}
	is, s, err := n.autofixRun(ctx, q, r)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	link := n.issueLink(is.ProjectID, is.ID)
	prompt := n.Prompt(is.TargetAgent, s)
	subject := fmt.Sprintf("[%s] Fix by hand: %s", is.ProjectName, s.Title)
	body := fmt.Sprintf("You approved an auto-fix, but the Fix Assistant daemon on your computer hasn't been online for 10 minutes, so here is the fix to paste into %s instead:\n\n----------\n%s\n----------\n\nDetails: %s\n", agentName(is.TargetAgent), prompt, link)
	html := RenderHTML(Email{
		Preheader: "Your auto-fix daemon is offline: paste this fix instead.",
		Label:     "Auto-fix",
		Tone:      "warn",
		Heading:   s.Title,
		Paras: []string{"You approved an auto-fix, but the Fix Assistant daemon on your computer hasn't been online for 10 minutes. Check that your computer is on and run `fixassist status` (or `fixassist install` to keep it running), or paste this fix yourself.",
			s.WhatBroke},
		CodeLabel: "Paste this into " + agentName(is.TargetAgent) + ":",
		Code:      prompt,
		Buttons:   []Button{{"Open the issue", link}},
	})
	id, created, err := insertAlert(ctx, q, r.ProjectID, pgtype.Int8{Int64: r.IssueID, Valid: true}, "autofix", n.now().UTC(), subject, body)
	if err != nil || !created {
		return err
	}
	return n.deliver(ctx, q, id, r.ProjectID, "autofix", subject, body, html)
}
