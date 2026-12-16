package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/yourname/fixassist/internal/agentapi"
	"github.com/yourname/fixassist/internal/autofix"
	"github.com/yourname/fixassist/internal/daemonver"
	"github.com/yourname/fixassist/internal/store/db"
)

// Auto-fix on the dashboard: the project's switch and rule (Setup page), the
// run on an issue page, and the signed "Auto-fix this" link in emails.

// AutofixLinkTTL matches how long an approval request stays open.
const AutofixLinkTTL = autofix.ApprovalTTL

func autofixSig(secret []byte, runID, exp int64) string {
	m := hmac.New(sha256.New, secret)
	fmt.Fprintf(m, "autofix|%d|%d", runID, exp)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// AutofixLink builds the signed approval link for an auto-fix email.
func AutofixLink(baseURL string, secret []byte, runID int64, now time.Time) string {
	exp := now.Add(AutofixLinkTTL).Unix()
	return fmt.Sprintf("%s/a/%d?e=%d&s=%s", baseURL, runID, exp, autofixSig(secret, runID, exp))
}

func (a *App) checkAutofixLink(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("run"), 10, 64)
	if err != nil {
		return 0, false
	}
	exp, err := strconv.ParseInt(r.FormValue("e"), 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return 0, false
	}
	if !hmac.Equal([]byte(autofixSig(a.Secret, id, exp)), []byte(r.FormValue("s"))) {
		return 0, false
	}
	return id, true
}

type autofixLinkPage struct {
	E, S, Title, State string
	Done, Invalid      bool
	IssueURL           string
}

func (a *App) autofixLinkRun(w http.ResponseWriter, r *http.Request) (db.AutofixRun, db.Issue, bool) {
	id, ok := a.checkAutofixLink(r)
	if !ok {
		a.render(w, http.StatusBadRequest, "autofix", page{Title: "Auto-fix", Data: autofixLinkPage{Invalid: true}})
		return db.AutofixRun{}, db.Issue{}, false
	}
	q := db.New(a.Pool)
	run, err := q.GetAutofixRunByID(r.Context(), id)
	if err == nil {
		var is db.Issue
		is, err = q.GetIssue(r.Context(), db.GetIssueParams{ID: run.IssueID, ProjectID: run.ProjectID})
		if err == nil {
			return run, is, true
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		a.render(w, http.StatusNotFound, "autofix", page{Title: "Auto-fix", Data: autofixLinkPage{Invalid: true}})
	} else {
		a.fail(w, err)
	}
	return db.AutofixRun{}, db.Issue{}, false
}

// autofixLinkConfirm shows a confirm button: email scanners open links
// automatically, so a GET never approves anything.
func (a *App) autofixLinkConfirm(w http.ResponseWriter, r *http.Request) {
	securityHeaders(w)
	w.Header().Set("Referrer-Policy", "no-referrer")
	run, is, ok := a.autofixLinkRun(w, r)
	if !ok {
		return
	}
	a.render(w, 200, "autofix", page{Title: "Auto-fix", Data: autofixLinkPage{
		E: r.FormValue("e"), S: r.FormValue("s"), Title: is.Title, State: run.State,
		IssueURL: fmt.Sprintf("/projects/%d/issues/%d", run.ProjectID, run.IssueID),
	}})
}

func (a *App) autofixLinkSubmit(w http.ResponseWriter, r *http.Request) {
	securityHeaders(w)
	w.Header().Set("Referrer-Policy", "no-referrer")
	run, is, ok := a.autofixLinkRun(w, r)
	if !ok {
		return
	}
	d := autofixLinkPage{Title: is.Title, State: run.State, IssueURL: fmt.Sprintf("/projects/%d/issues/%d", run.ProjectID, run.IssueID)}
	approved, err := autofix.Approve(r.Context(), a.Pool, run.ProjectID, run.ID, 0)
	switch {
	case errors.Is(err, autofix.ErrNotAllowed):
		// Already approved, rejected or expired (the page says which), or
		// auto-fix was turned off since.
		if cur, err := db.New(a.Pool).GetAutofixRunByID(r.Context(), run.ID); err == nil {
			d.State = cur.State
		}
		if d.State == autofix.PendingApproval {
			d.State = "off"
		}
	case err != nil:
		a.fail(w, err)
		return
	default:
		d.Done, d.State = true, approved.State
		a.Log.Info("auto-fix approved by email", "project_id", run.ProjectID, "run_id", run.ID)
	}
	a.render(w, 200, "autofix", page{Title: "Auto-fix", Data: d})
}

// autofixProject loads the project for an auto-fix change. Auto-fix runs
// code on the founder's computer, so only the project's own account may
// start, approve or switch it: staff looking at another account can't.
func (a *App) autofixProject(w http.ResponseWriter, r *http.Request) (db.GetOrgProjectRow, bool) {
	p, ok := a.project(w, r)
	if !ok {
		return p, false
	}
	if sessionFrom(r).StaffView != "" {
		http.Error(w, "Only the app's own account can change auto-fix.", http.StatusForbidden)
		return p, false
	}
	return p, true
}

func (a *App) setAutofix(w http.ResponseWriter, r *http.Request) {
	p, ok := a.autofixProject(w, r)
	if !ok {
		return
	}
	rule := autofix.RuleOff
	switch v := r.PostFormValue("rule"); v {
	case autofix.RuleHigh, autofix.RuleAuto, autofix.RuleAgent:
		rule = v
	}
	// The threshold is checked first, so a bad one changes nothing. A form
	// without the field (older pages) leaves it as it is.
	if v := r.PostFormValue("impact_min"); v != "" {
		if err := autofix.SetImpactMin(r.Context(), a.Pool, p.ID, v); errors.Is(err, autofix.ErrBadImpactMin) {
			http.Error(w, "The impact level must be a whole number from 1 to 100000.", http.StatusBadRequest)
			return
		} else if err != nil {
			a.fail(w, err)
			return
		}
	}
	if err := db.New(a.Pool).SetProjectAutofix(r.Context(), db.SetProjectAutofixParams{ID: p.ID, Enabled: r.PostFormValue("enabled") == "on", Rule: rule, Autoupdate: r.PostFormValue("autoupdate") == "on"}); err != nil {
		a.fail(w, err)
		return
	}
	// The second opt-in: the agent merges fixes whose safety review passed.
	// Only kept with the agent rule; any other rule turns it off.
	if err := autofix.SetAgentCanMerge(r.Context(), a.Pool, p.ID, rule == autofix.RuleAgent && r.PostFormValue("agent_merge") == "on"); err != nil {
		a.fail(w, err)
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(p.ID, 10)+"/setup#autofix", http.StatusSeeOther)
}

// setAutofixBranch is Setup's "Branch to fix from" (empty: the daemon's own).
func (a *App) setAutofixBranch(w http.ResponseWriter, r *http.Request) {
	p, ok := a.autofixProject(w, r)
	if !ok {
		return
	}
	err := autofix.SetBranch(r.Context(), a.Pool, p.ID, r.PostFormValue("branch"))
	if errors.Is(err, autofix.ErrBadBranch) {
		http.Error(w, "That isn't a branch name auto-fix can use: letters, digits and . _ / - + only.", http.StatusBadRequest)
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(p.ID, 10)+"/setup#autofix", http.StatusSeeOther)
}

func (a *App) backToIssue(w http.ResponseWriter, r *http.Request, projectID, issueID int64) {
	http.Redirect(w, r, fmt.Sprintf("/projects/%d/issues/%d#autofix", projectID, issueID), http.StatusSeeOther)
}

// startAutofix is "Auto-fix this" on an issue page: approve the waiting
// run, or start one.
func (a *App) startAutofix(w http.ResponseWriter, r *http.Request) {
	p, ok := a.autofixProject(w, r)
	if !ok {
		return
	}
	is, ok := a.issue(w, r, p.ID)
	if !ok {
		return
	}
	set, err := db.New(a.Pool).ProjectAutofix(r.Context(), p.ID)
	if err != nil {
		a.fail(w, err)
		return
	}
	if !set.AutofixEnabled {
		http.Error(w, "Turn auto-fix on in Setup first.", http.StatusConflict)
		return
	}
	// after is the run the page showed. A newer one means this press is a
	// second click or comes from a page that hadn't caught up: show the
	// newer run instead of starting yet another.
	if after, err := strconv.ParseInt(r.PostFormValue("after"), 10, 64); err == nil {
		latest, err := db.New(a.Pool).LatestAutofixRun(r.Context(), is.ID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			a.fail(w, err)
			return
		}
		if err == nil && latest.ID != after {
			a.backToIssue(w, r, p.ID, is.ID)
			return
		}
	}
	if _, err := autofix.Start(r.Context(), a.Pool, p.ID, is.ID, sessionFrom(r).UserID, r.PostFormValue("hint"), time.Now()); err != nil && !errors.Is(err, autofix.ErrNotAllowed) {
		a.fail(w, err)
		return
	}
	a.backToIssue(w, r, p.ID, is.ID)
}

func (a *App) autofixRunAction(w http.ResponseWriter, r *http.Request, act func(ctx context.Context, projectID, runID, userID int64) error) {
	p, ok := a.autofixProject(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("run"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	run, err := db.New(a.Pool).GetAutofixRun(r.Context(), db.GetAutofixRunParams{ID: id, ProjectID: p.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	if err := act(r.Context(), p.ID, run.ID, sessionFrom(r).UserID); err != nil && !errors.Is(err, autofix.ErrNotAllowed) {
		a.fail(w, err)
		return
	}
	a.backToIssue(w, r, p.ID, run.IssueID)
}

func (a *App) rejectAutofix(w http.ResponseWriter, r *http.Request) {
	a.autofixRunAction(w, r, func(ctx context.Context, projectID, runID, _ int64) error {
		return autofix.Reject(ctx, a.Pool, projectID, runID)
	})
}

func (a *App) approveAutofixMerge(w http.ResponseWriter, r *http.Request) {
	a.autofixRunAction(w, r, func(ctx context.Context, projectID, runID, userID int64) error {
		return autofix.ApproveMerge(ctx, a.Pool, projectID, runID, userID)
	})
}

// DaemonView is one daemon on the Setup page.
type DaemonView struct {
	db.ProjectDaemonsRow
	Online bool
	// Update: "" (current), "manual" (too old to update itself: run the
	// install command again) or "auto" (it updates itself soon).
	Update string
}

// autofixSetup is the Setup page's auto-fix section.
func (a *App) autofixSetup(r *http.Request, projectID int64) (map[string]any, error) {
	ctx := r.Context()
	q := db.New(a.Pool)
	set, err := q.ProjectAutofix(ctx, projectID)
	if err != nil {
		return nil, err
	}
	rows, err := q.ProjectDaemons(ctx, projectID)
	if err != nil {
		return nil, err
	}
	daemons := make([]DaemonView, 0, len(rows))
	online := false
	for _, d := range rows {
		on := time.Since(d.LastSeenAt.Time) < autofix.OfflineAfter
		online = online || on
		v := DaemonView{ProjectDaemonsRow: d, Online: on}
		switch {
		case !daemonver.Older(d.Version, daemonver.Version):
		case daemonver.Older(d.Version, SelfUpdatingDaemon):
			v.Update = "manual"
		case a.Updates != nil && a.Updates() && set.AutofixAutoupdate:
			v.Update = "auto"
		}
		daemons = append(daemons, v)
	}
	total, err := q.CountAutofixRuns(ctx, projectID)
	if err != nil {
		return nil, err
	}
	pg := pageOf(r, "runs", int(total), RunsPerPage, "autofix", true)
	runs, err := q.ListAutofixRuns(ctx, db.ListAutofixRunsParams{ProjectID: projectID, Lim: pg.Limit(), Off: pg.Off()})
	if err != nil {
		return nil, err
	}
	// The agent's activity grows every day it runs: each list pages in the
	// database, with its own pager (all anchored at "Your agent").
	nActions, err := q.CountRecentAgentActions(ctx, projectID)
	if err != nil {
		return nil, err
	}
	actionsPg := pageOf(r, "actions", int(nActions), AgentPerPage, "agent", true)
	actions, err := q.RecentAgentActions(ctx, db.RecentAgentActionsParams{ProjectID: projectID, Lim: actionsPg.Limit(), Off: actionsPg.Off()})
	if err != nil {
		return nil, err
	}
	nQuestions, err := q.CountAgentQuestions(ctx, projectID)
	if err != nil {
		return nil, err
	}
	questionsPg := pageOf(r, "questions", int(nQuestions), AgentPerPage, "agent", true)
	questions, err := q.AgentQuestions(ctx, db.AgentQuestionsParams{ProjectID: projectID, Lim: questionsPg.Limit(), Off: questionsPg.Off()})
	if err != nil {
		return nil, err
	}
	nSessions, err := q.CountAgentSessions(ctx, projectID)
	if err != nil {
		return nil, err
	}
	sessionsPg := pageOf(r, "looks", int(nSessions), SessionsPerPage, "agent", true)
	sessions, err := q.RecentAgentSessions(ctx, db.RecentAgentSessionsParams{ProjectID: projectID, Lim: sessionsPg.Limit(), Off: sessionsPg.Off()})
	if err != nil {
		return nil, err
	}
	autonomy, err := q.OperatorSettings(ctx)
	if err != nil {
		return nil, err
	}
	daemons, daemonsPg := pageSlice(r, "computers", daemons, SummaryPerPage, "autofix", false)
	return map[string]any{"Enabled": set.AutofixEnabled, "Rule": set.AutofixRule, "ImpactMin": set.AutofixImpactMin, "Branch": set.AutofixBranch, "AutoUpdate": set.AutofixAutoupdate, "Latest": daemonver.Version, "OldDaemon": oldDaemon(rows), "Daemons": daemons, "DaemonsPager": daemonsPg, "Online": online,
		"Runs": runs, "RunsPager": pg, "Downloads": DownloadFiles,
		"SupervisorOnline": autofix.SupervisorOnline(set, time.Now()), "SupervisorDaemon": SupervisorDaemon,
		"AgentActions": actions, "Questions": questions, "AgentSessions": sessions,
		"ActionsPager": actionsPg, "QuestionsPager": questionsPg, "SessionsPager": sessionsPg,
		"RiskyPaths": strings.Join(set.AutofixRiskyPaths, "\n"), "AgentCanMerge": set.AgentCanMerge, "Autonomy": autonomy}, nil
}

// SupervisorDaemon is the first fixassist that runs the supervisor agent.
const SupervisorDaemon = "0.5.0"

// setAutofixRisky is Setup's "Changes that always need you": the paths
// whose changes a person merges, whatever the safety review says.
func (a *App) setAutofixRisky(w http.ResponseWriter, r *http.Request) {
	p, ok := a.autofixProject(w, r)
	if !ok {
		return
	}
	switch err := autofix.SetRiskyPaths(r.Context(), a.Pool, p.ID, r.PostFormValue("paths")); {
	case errors.Is(err, autofix.ErrBadRiskyPaths):
		http.Error(w, "One pattern per line, at most 50, each at most 100 characters (like *auth* or src/payments/**).", http.StatusBadRequest)
		return
	case err != nil:
		a.fail(w, err)
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(p.ID, 10)+"/setup#autofix-risky", http.StatusSeeOther)
}

// answerAgentQuestion is the founder answering the agent on the Setup page.
// It's the founder's own text, so the agent gets it as theirs.
func (a *App) answerAgentQuestion(w http.ResponseWriter, r *http.Request) {
	p, ok := a.autofixProject(w, r)
	if !ok {
		return
	}
	qid, err := strconv.ParseInt(r.PathValue("q"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	switch err := autofix.Answer(r.Context(), a.Pool, p.ID, qid, r.PostFormValue("answer"), time.Now()); {
	case errors.Is(err, autofix.ErrBadAnswer):
		http.Error(w, "Write an answer of at most 1000 characters.", http.StatusBadRequest)
		return
	case errors.Is(err, autofix.ErrNotAllowed):
		http.Error(w, "That question was already answered.", http.StatusConflict)
		return
	case err != nil:
		a.fail(w, err)
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(p.ID, 10)+"/setup#agent", http.StatusSeeOther)
}

// BranchDaemon is the first fixassist that fixes from the branch set on the
// Setup page; older ones keep the branch they were set up with.
const BranchDaemon = "0.3.0"

// SelfUpdatingDaemon is the first fixassist that updates itself.
const SelfUpdatingDaemon = "0.4.0"

// oldDaemon is the version of a recently seen daemon that is older than
// BranchDaemon, or "". Versions it can't read (a dev build) count as new.
func oldDaemon(rows []db.ProjectDaemonsRow) string {
	for _, d := range rows {
		if time.Since(d.LastSeenAt.Time) < 24*time.Hour && daemonver.Older(d.Version, BranchDaemon) {
			return d.Version
		}
	}
	return ""
}

// autofixIssue is the issue page's auto-fix block.
func (a *App) autofixIssue(ctx context.Context, projectID, issueID int64) (map[string]any, error) {
	q := db.New(a.Pool)
	set, err := q.ProjectAutofix(ctx, projectID)
	if err != nil {
		return nil, err
	}
	online, err := q.DaemonOnline(ctx, db.DaemonOnlineParams{ProjectID: projectID, Since: pgtype.Timestamptz{Time: time.Now().Add(-autofix.OfflineAfter), Valid: true}})
	if err != nil {
		return nil, err
	}
	daemons, err := q.ProjectDaemons(ctx, projectID)
	if err != nil {
		return nil, err
	}
	d := map[string]any{"Enabled": set.AutofixEnabled, "Online": online, "Branch": set.AutofixBranch, "MaxHint": autofix.MaxHint, "OldDaemon": oldDaemon(daemons),
		"Rule": set.AutofixRule}
	run, err := q.LatestAutofixRun(ctx, issueID)
	switch {
	case err == nil:
		d["Run"] = run
		d["Open"] = autofix.Open(run.State)
		if run.State == autofix.Approved {
			held, err := autofix.Held(ctx, q, projectID)
			if err != nil {
				return nil, err
			}
			d["Held"] = held
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, err
	}
	return d, nil
}

// rollbackStateName says where undoing a merged fix stands.
func rollbackStateName(s string) string {
	switch s {
	case autofix.RollbackRequested:
		return "Rolling back the fix, waiting for the daemon"
	case autofix.RollbackClaimed:
		return "Rolling back the fix"
	case autofix.RollbackPROpened:
		return "The revert is open"
	case autofix.RollbackDone:
		return "Rolled back"
	case autofix.RollbackFailed:
		return "The rollback didn't go through"
	}
	return s
}

func autofixStateName(s string) string {
	switch s {
	case autofix.PendingApproval:
		return "Waiting for your approval"
	case autofix.Approved:
		return "Approved, waiting for the daemon"
	case autofix.Claimed:
		return "Your agent is fixing it"
	case autofix.PROpened:
		return "Pull request open"
	case autofix.AwaitingMergeApproval:
		return "Pull request waiting for your approval"
	case autofix.MergeApproved:
		return "Merge approved"
	case autofix.Merged:
		return "Merged"
	case autofix.Failed:
		return "Failed"
	case autofix.Rejected:
		return "Cancelled"
	case autofix.Expired:
		return "Expired"
	case autofix.Emailed:
		return "Daemon offline: emailed the fix"
	}
	return s
}

// autofixPair makes a one-time code and shows the install command with it:
// one paste installs fixassist, connects the folder it runs in, and starts
// the background watcher.
func (a *App) autofixPair(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	code, err := agentapi.CreatePairCode(r.Context(), a.Pool, p.ID, sessionFrom(r).UserID, time.Now())
	if err != nil {
		a.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	a.renderSetup(w, r, p, setupOnce{PairCode: code})
}
