-- Rollback of merged fixes (internal/autofix/rollback.go) -----------------
-- (No at-signs or apostrophes in these comments: sqlc rewrites parameters
-- in comments too, and stumbles on quotes.)

-- name: RollbackWatch :many
-- Fixes no person started, merged since the given time, with no signal yet,
-- on projects with auto-fix on. Only the latest run of an issue: once a newer
-- attempt exists, undoing an older one would undo the newer too.
select r.id, r.project_id, r.issue_id, r.merged_at, i.fingerprint, coalesce(i.verify_release_id, '')::text as fix_release
from autofix_runs r
join issues i on i.id = r.issue_id
join projects p on p.id = r.project_id
where r.state = 'merged' and r.approved_by in ('auto', 'agent') and r.merged_at > @since
  and r.rollback_signal = '' and r.rollback_state = '' and p.autofix_enabled
  and r.id = (select max(x.id) from autofix_runs x where x.issue_id = r.issue_id)
order by r.id
limit 200;

-- name: RunCameBack :one
-- The fix reported at the merge did not hold: the error came back.
select exists (
  select 1 from fix_attempts a
  where a.issue_id = @issue_id and a.reported_at >= @since and a.outcome = 'failed'
)::boolean;

-- name: UsersSince :one
-- Distinct users who hit the error since the given time (anonymous events count none).
select count(distinct e.user_hash)::bigint from events e
where e.project_id = @project_id and e.fingerprint = @fingerprint and e.received_at > @since;

-- name: RunNewIssue :one
-- An error first seen on the version that shipped the fix, after the merge,
-- happening at least min_events times.
select n.id, n.title, n.user_count from issues n
where n.project_id = @project_id and n.id <> @issue_id and n.kind <> 'perf'
  and n.first_release_id = @release_id and n.first_seen_at > @merged_at and n.event_count >= @min_events
order by n.event_count desc, n.id
limit 1;

-- name: SetRollbackSignal :execrows
update autofix_runs set rollback_signal = @signal, rollback_signal_note = @note, rollback_signal_at = @at,
  rollback_signal_users = @users, updated_at = now()
where id = @id and rollback_signal = '';

-- name: RollbackBackstopDue :many
-- Signalled fixes nobody acted on, still the latest run of their issue, with
-- enough distinct users behind the signal: at once for the auto rule (no
-- agent decides), after agent_before for the agent.
select r.* from autofix_runs r join projects p on p.id = r.project_id
where r.state = 'merged' and r.rollback_signal <> '' and r.rollback_state = '' and p.autofix_enabled
  and r.rollback_signal_users >= @min_users
  and r.id = (select max(x.id) from autofix_runs x where x.issue_id = r.issue_id)
  and (p.autofix_rule <> 'agent' or r.rollback_signal_at < @agent_before)
order by r.id
limit 100;

-- name: RequestRollback :one
update autofix_runs
set rollback_state = 'requested', rollback_by = @by, rollback_reason = @reason, rollback_at = @at, updated_at = now()
where id = @id and project_id = @project_id and state = 'merged' and rollback_state = ''
returning *;

-- name: RollbackByHand :one
-- A rollback that can only be done by hand (no merge commit known): it goes
-- straight to failed, and the founder is told.
update autofix_runs
set rollback_state = 'failed', rollback_by = @by, rollback_reason = @reason, rollback_at = @at, updated_at = now()
where id = @id and project_id = @project_id and state = 'merged' and rollback_state = ''
returning *;

-- name: RollbackInFlight :one
-- A rollback of a fix for the issue is under way: nothing else starts on it.
select exists (
  select 1 from autofix_runs r
  where r.issue_id = @issue_id and r.rollback_state in ('requested', 'claimed', 'pr_opened')
)::boolean;

-- name: ClaimRollback :one
-- The oldest requested rollback of the project, taken once.
update autofix_runs set rollback_state = 'claimed', rollback_claimed_at = @at, updated_at = now()
where id = (
  select r.id from autofix_runs r
  where r.project_id = @project_id and r.rollback_state = 'requested'
  order by r.rollback_at, r.id limit 1
  for update skip locked)
returning *;

-- name: SetRollbackPR :one
update autofix_runs set rollback_state = 'pr_opened', rollback_pr_url = @pr_url, rollback_auto_merge = @auto_merge, updated_at = now()
where id = @id and project_id = @project_id and rollback_state = 'claimed'
returning *;

-- name: SetRollbackFailed :one
update autofix_runs set rollback_state = 'failed', rollback_reason = @reason, updated_at = now()
where id = @id and project_id = @project_id and rollback_state in ('claimed', 'pr_opened')
returning *;

-- name: SetRollbackDone :one
update autofix_runs set rollback_state = 'done', updated_at = now()
where id = @id and project_id = @project_id and rollback_state = 'pr_opened'
returning *;

-- name: OpenRollbackPRs :many
select id, issue_id, rollback_pr_url from autofix_runs
where project_id = $1 and rollback_state = 'pr_opened' and rollback_pr_url <> ''
order by id;

-- name: FailStaleRollbackClaims :many
-- The daemon took a rollback and went quiet.
update autofix_runs set rollback_state = 'failed', rollback_reason = 'The daemon stopped before it opened the revert.', updated_at = now()
where rollback_state = 'claimed' and rollback_claimed_at < @before
returning *;

-- name: FailUnclaimedRollbacks :many
-- No daemon that can roll back took the request in time.
update autofix_runs set rollback_state = 'failed', rollback_reason = 'No computer running fixassist 0.7.0 or later was online to undo it.', updated_at = now()
where rollback_state = 'requested' and rollback_at < @before
returning *;

-- name: ProjectRollbackSignals :many
-- Merged fixes with a signal, for the supervisor.
select r.id, r.issue_id, r.merged_at, r.rollback_signal, r.rollback_signal_note, r.rollback_signal_at, r.rollback_signal_users, r.rollback_state
from autofix_runs r
where r.project_id = $1 and r.state = 'merged' and r.rollback_signal <> '' and r.merged_at > @since
order by r.rollback_signal_at desc
limit 10;
