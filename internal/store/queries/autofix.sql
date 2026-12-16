-- Auto-fix (internal/autofix) ----------------------------------------------

-- name: ProjectAutofix :one
select autofix_enabled, autofix_rule, autofix_branch, autofix_autoupdate, autofix_impact_min, agent_daemon_at, autofix_risky_paths, agent_can_merge from projects where id = $1;

-- name: SetProjectAutofixRiskyPaths :exec
update projects set autofix_risky_paths = @paths where id = @id;

-- name: SetProjectAutofixBranch :exec
update projects set autofix_branch = @branch where id = @id;

-- name: SetProjectAutofixImpactMin :exec
update projects set autofix_impact_min = @impact_min where id = @id;

-- name: AutofixAutoCandidates :many
-- Issues the 'auto' rule may start a fix for: on a project with auto-fix on
-- and rule 'auto', not a slowdown, seen since @since (the impact score
-- counts the last 24 h but is only recomputed when an event arrives, so a
-- quiet issue keeps its old score), at or above the project's threshold,
-- and with a latest suggestion that isn't low severity. Only one run per
-- suggestion: a run the founder cancelled, or one that failed or expired,
-- isn't started again until the issue is explained again. A run still
-- waiting for approval is returned (pending_run_id) so the rule approves it.
-- @issue_id limits it to one issue (NULL: all).
-- Rule 'agent' leaves the decisions to the supervisor agent, so it is here
-- only while no daemon that can run the supervisor has polled since
-- @supervisor_since: then the threshold decides instead.
select i.id as issue_id, i.project_id, s.id as suggestion_id,
       coalesce((select r.id from autofix_runs r
                 where r.issue_id = i.id and r.state = 'pending_approval'
                 order by r.id limit 1), 0)::bigint as pending_run_id
from issues i
join projects p on p.id = i.project_id
join lateral (select f.id, f.severity from fix_suggestions f where f.issue_id = i.id
              order by f.created_at desc, f.id desc limit 1) s on true
where p.autofix_enabled
  and (p.autofix_rule = 'auto'
       or (p.autofix_rule = 'agent' and (p.agent_daemon_at is null or p.agent_daemon_at <= @supervisor_since)))
  and (sqlc.narg(issue_id)::bigint is null or i.id = sqlc.narg(issue_id)::bigint)
  and i.kind <> 'perf'
  and (i.triage = 'real' or i.promoted_reason <> '')
  and i.status in ('explained', 'open')
  and i.last_seen_at > @since
  and i.impact_score >= p.autofix_impact_min
  and s.severity <> 'low'
  and not exists (
    select 1 from autofix_runs r where r.issue_id = i.id
      and (r.state in ('approved', 'claimed', 'pr_opened', 'awaiting_merge_approval', 'merge_approved')
           or r.rollback_state in ('requested', 'claimed', 'pr_opened')
           or (r.suggestion_id = s.id and r.state <> 'pending_approval')))
order by i.impact_score desc, i.id
limit 50;

-- name: CountAutoRunsSince :one
-- Runs started without a person since @since, by the 'auto' rule or the
-- agent: one hourly budget for both.
select count(*)::bigint from autofix_runs
where project_id = @project_id and approved_by in ('auto', 'agent') and approved_at > @since;

-- name: AutoApprovePending :one
-- The 'auto' rule approves a run that was waiting for the founder.
update autofix_runs
set state = 'approved', approved_by = 'auto', approved_at = @approved_at, updated_at = now()
where id = @id and state = 'pending_approval'
returning *;

-- name: SetProjectAutofix :exec
update projects set autofix_enabled = @enabled, autofix_rule = @rule, autofix_autoupdate = @autoupdate where id = @id;

-- name: TouchDaemon :exec
insert into agent_daemons (token_id, project_id, hostname, version, last_seen_at)
values (@token_id, @project_id, @hostname, @version, now())
on conflict (token_id) do update
  set hostname = excluded.hostname, version = excluded.version, last_seen_at = now();

-- name: ProjectDaemons :many
select d.token_id, d.hostname, d.version, d.last_seen_at, t.name as token_name
from agent_daemons d join agent_tokens t on t.id = d.token_id
where d.project_id = $1 and t.revoked_at is null
order by d.last_seen_at desc;

-- name: DaemonOnline :one
-- Online: a live token's daemon polled within the window.
select exists (
  select 1 from agent_daemons d join agent_tokens t on t.id = d.token_id
  where d.project_id = @project_id and t.revoked_at is null and d.last_seen_at > @since
)::boolean;

-- name: InsertAutofixRun :one
-- Nothing is inserted while another run for the issue is in progress.
insert into autofix_runs (project_id, issue_id, suggestion_id, state, approved_by, approved_user_id, approved_at, hint, plan)
values (@project_id, @issue_id, @suggestion_id, @state, sqlc.narg(approved_by), sqlc.narg(approved_user_id), sqlc.narg(approved_at), @hint, @plan)
on conflict do nothing
returning *;

-- name: GetAutofixRun :one
select * from autofix_runs where id = @id and project_id = @project_id;

-- name: GetAutofixRunByID :one
select * from autofix_runs where id = $1;

-- name: LatestAutofixRun :one
select * from autofix_runs where issue_id = $1 order by created_at desc, id desc limit 1;

-- name: ListAutofixRuns :many
select r.*, i.title as issue_title from autofix_runs r join issues i on i.id = r.issue_id
where r.project_id = @project_id order by r.created_at desc, r.id desc
limit @lim offset @off;

-- name: CountAutofixRuns :one
select count(*) from autofix_runs where project_id = $1;

-- name: ApproveAutofixRun :one
update autofix_runs
set state = 'approved', approved_by = 'user', approved_user_id = @user_id, approved_at = now(), hint = @hint, updated_at = now()
where id = @id and project_id = @project_id and state = 'pending_approval'
returning *;

-- name: RejectAutofixRun :one
update autofix_runs set state = 'rejected', updated_at = now()
where id = @id and project_id = @project_id and state in ('pending_approval', 'approved')
returning *;

-- name: ApproveAutofixMerge :one
update autofix_runs
set state = 'merge_approved', approved_user_id = @user_id, merge_approved_by = 'user', merge_approved_at = now(), updated_at = now()
where id = @id and project_id = @project_id and state = 'awaiting_merge_approval'
returning *;

-- name: ClaimedAutofixRuns :one
-- Runs in progress right now (one at a time).
select count(*)::bigint as running
from autofix_runs where project_id = @project_id and state = 'claimed';

-- name: NextApprovedAutofixRun :one
-- Skips issues whose earlier fix is being rolled back: a fix started now
-- would branch from code that is about to be reverted. It waits.
select r.* from autofix_runs r
where r.project_id = @project_id and r.state = 'approved'
  and (not @autonomy_stopped::boolean or r.approved_by = 'user')
  and not exists (select 1 from autofix_runs x where x.issue_id = r.issue_id and x.rollback_state in ('requested', 'claimed', 'pr_opened'))
order by r.approved_at, r.id
limit 1
for update skip locked;

-- name: ClaimAutofixRun :one
update autofix_runs
set state = 'claimed', token_id = @token_id, claimed_at = now(), lease_until = @lease_until, updated_at = now()
where id = @id and state = 'approved'
returning *;

-- name: NextMergeApprovedRun :one
-- A merge approval for the daemon: it turns on auto-merge. Taken once.
update autofix_runs set state = 'pr_opened', auto_merge = true, updated_at = now()
where id = (
  select r.id from autofix_runs r
  where r.project_id = @project_id and r.state = 'merge_approved'
    and (not @autonomy_stopped::boolean or r.merge_approved_by = 'user')
    and (@pins::boolean or r.merge_approved_by <> 'agent')
  order by r.updated_at, r.id limit 1
  for update skip locked)
returning *;

-- name: OpenAutofixPRs :many
-- Pull requests the daemon still has to watch until merged or closed.
select * from autofix_runs
where project_id = $1 and state in ('pr_opened', 'awaiting_merge_approval', 'merge_approved') and pr_url <> ''
order by id;

-- name: SetAutofixPR :one
update autofix_runs
set state = @state, branch = @branch, pr_url = @pr_url, auto_merge = @auto_merge,
    summary = @summary, files = @files, review_status = @review_status, review_notes = @review_notes, head_commit = @head_commit,
    lease_until = null, error = '', updated_at = now()
where id = @id and project_id = @project_id and state = 'claimed'
returning *;

-- name: SetAutofixMerged :one
update autofix_runs set state = 'merged', merged_at = @merged_at, merge_commit = @merge_commit, lease_until = null, updated_at = now()
where id = @id and project_id = @project_id and state in ('pr_opened', 'awaiting_merge_approval', 'merge_approved')
returning *;

-- name: SetAutofixFailed :one
update autofix_runs set state = 'failed', error = @error, fail_reason = @fail_reason, lease_until = null, updated_at = now()
where id = @id and project_id = @project_id
  and state in ('claimed', 'pr_opened', 'awaiting_merge_approval', 'merge_approved')
returning *;

-- name: SetAutofixNote :exec
-- A problem that doesn't end the run (auto-merge couldn't be turned on).
update autofix_runs set error = @error, updated_at = now() where id = @id and project_id = @project_id;

-- name: ExtendAutofixLease :execrows
update autofix_runs set lease_until = @lease_until, updated_at = now()
where id = @id and project_id = @project_id and state = 'claimed';

-- name: FailExpiredAutofixLeases :many
-- The daemon stopped mid-run. Not retried on its own: the founder can
-- approve again.
update autofix_runs
set state = 'failed', error = 'The daemon stopped before it finished.', lease_until = null, updated_at = now()
where state = 'claimed' and lease_until < @now
returning id, project_id, issue_id;

-- name: ExpireStaleAutofixApprovals :execrows
update autofix_runs set state = 'expired', updated_at = now()
where state = 'pending_approval' and created_at < @before;

-- name: ApprovedAutofixRunsWaiting :many
-- Approved runs whose project has had no daemon online since @since.
select r.* from autofix_runs r
where r.state = 'approved'
  and exists (select 1 from projects p where p.id = r.project_id and p.autofix_enabled)
  and not exists (
    select 1 from agent_daemons d join agent_tokens t on t.id = d.token_id
    where d.project_id = r.project_id and t.revoked_at is null and d.last_seen_at > @since)
order by r.id
limit 100;

-- name: MarkAutofixEmailed :execrows
update autofix_runs set state = 'emailed', updated_at = now() where id = $1 and state = 'approved';

-- name: InstantAlertedSince :one
-- Whether the issue's fix prompt was already emailed (instant alert).
select exists (
  select 1 from alert_log where issue_id = @issue_id and kind = 'instant' and sent_at > @since
)::boolean;

-- name: CountAutofixAlertsSince :one
select count(*) from alert_log where project_id = @project_id and kind = 'autofix' and sent_at > @since;

-- name: SuggestionByID :one
select * from fix_suggestions where id = $1;
