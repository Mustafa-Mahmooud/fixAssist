-- Supervisor agent (internal/autofix/agent.go, internal/agentapi/supervisor.go) --

-- name: MarkAgentNews :exec
-- Something happened that the agent should look at.
update projects set agent_news_at = @at where id = @id and autofix_rule = 'agent';

-- name: SeeSupervisorDaemon :exec
-- A daemon that can run the supervisor polled (tracked for agent projects
-- only: no write on every poll for the others).
update projects set agent_daemon_at = @at where id = @id and autofix_rule = 'agent';

-- name: KeepSupervisorDaemon :exec
-- The supervising daemon is busy with the agent's work (a fix's heartbeat,
-- a session's tool call) and doesn't poll meanwhile, but it is still there.
-- Only a value newer than @since is extended: this never marks a daemon
-- online that wasn't.
update projects set agent_daemon_at = @at where id = @id and agent_daemon_at > @since;

-- name: AgentSessionDue :one
-- Whether the project's next poll should start a supervisor session: agent
-- mode on, no session running, the last one started before @debounce_before,
-- fewer than @daily_max since @day_ago, and either news since the last
-- session, or no session since @idle_before while there is open work.
select (p.autofix_enabled and p.autofix_rule = 'agent'
  and not exists (select 1 from agent_sessions s where s.project_id = p.id and s.ended_at is null and s.expires_at > @now)
  and coalesce((select max(s.started_at) from agent_sessions s where s.project_id = p.id), '-infinity'::timestamptz) < @debounce_before
  and (select count(*) from agent_sessions s where s.project_id = p.id and s.started_at > @day_ago) < @daily_max::bigint
  and (coalesce(p.agent_news_at > coalesce((select max(s.started_at) from agent_sessions s where s.project_id = p.id), '-infinity'::timestamptz), false)
       or (coalesce((select max(s.started_at) from agent_sessions s where s.project_id = p.id), '-infinity'::timestamptz) < @idle_before
           and exists (select 1 from issues i where i.project_id = p.id and i.status in ('explained', 'open') and i.kind <> 'perf'
                       and (i.triage = 'real' or i.promoted_reason <> '')))))::boolean as due
from projects p
where p.id = @project_id;

-- name: InsertAgentSession :one
insert into agent_sessions (project_id, token_id, key_hash, started_at, expires_at)
values (@project_id, @token_id, @key_hash, @started_at, @expires_at)
returning *;

-- name: AgentSessionByKey :one
-- A live session, while the project's agent mode is still on.
select s.id, s.project_id, s.calls, p.name as project_name, p.target_agent
from agent_sessions s join projects p on p.id = s.project_id
where s.key_hash = @key_hash and s.ended_at is null and s.expires_at > @now
  and p.autofix_enabled and p.autofix_rule = 'agent';

-- name: CountAgentCall :one
-- One more tool call in the session; the new count.
update agent_sessions set calls = calls + 1 where id = $1 returning calls;

-- name: EndAgentSession :execrows
update agent_sessions set ended_at = @at, outcome = @outcome
where id = @id and project_id = @project_id and ended_at is null;

-- name: InsertAgentAction :exec
insert into agent_actions (project_id, session_id, tool, issue_id, args, reason, result, refused)
values (@project_id, @session_id, @tool, sqlc.narg(issue_id), @args, @reason, @result, @refused);

-- name: RecentAgentActions :many
-- The agent's decisions and refusals for the dashboard; looking (list_issues,
-- get_issue, ...) stays in the table but isn't listed.
select a.id, a.tool, a.issue_id, a.reason, a.result, a.refused, a.at, coalesce(i.title, '')::text as issue_title
from agent_actions a left join issues i on i.id = a.issue_id
where a.project_id = @project_id and (a.tool in ('start_fix', 'defer_issue', 'ask_founder', 'merge', 'rollback') or a.refused)
order by a.at desc, a.id desc
limit @lim offset @off;

-- name: CountRecentAgentActions :one
select count(*)::bigint from agent_actions a
where a.project_id = $1 and (a.tool in ('start_fix', 'defer_issue', 'ask_founder', 'merge', 'rollback') or a.refused);

-- name: RecentAgentSessions :many
select id, started_at, ended_at, calls, outcome from agent_sessions
where project_id = @project_id
order by started_at desc, id desc
limit @lim offset @off;

-- name: CountAgentSessions :one
select count(*)::bigint from agent_sessions where project_id = $1;

-- name: SupervisorIssues :many
-- The open work, most impactful first, with what was tried.
select i.id, i.kind, i.title, i.route, i.status, i.event_count, i.user_count,
       i.impact_score::float8 as impact, i.last_seen_at, i.regression_count, i.agent_deferred_until,
       coalesce((select r.state from autofix_runs r where r.issue_id = i.id order by r.id desc limit 1), '')::text as last_run,
       (select count(*) from fix_attempts a where a.issue_id = i.id and a.outcome = 'failed')::bigint as failed_attempts
from issues i
where i.project_id = @project_id and i.status in ('new', 'explained', 'open', 'verifying')
  -- Expected behaviour is not the agent's to fix.
  and (i.triage = 'real' or i.promoted_reason <> '')
order by i.impact_score desc, i.last_seen_at desc
limit 50;

-- name: IssueRuns :many
select id, suggestion_id, state, approved_by, plan, error, fail_reason, pr_url, summary, review_status, review_notes,
       rollback_signal, rollback_state, created_at
from autofix_runs where issue_id = $1
order by id desc
limit 20;

-- name: AgentApprovePending :one
-- The agent starts a run that was waiting for the founder.
update autofix_runs
set state = 'approved', approved_by = 'agent', approved_at = @approved_at, plan = @plan, updated_at = now()
where id = @id and state = 'pending_approval'
returning *;

-- name: IssueEventsByRelease :many
select coalesce(release_id, '')::text as release_id, count(*)::bigint as events,
       min(received_at)::timestamptz as first_at, max(received_at)::timestamptz as last_at
from events
where project_id = @project_id and fingerprint = @fingerprint
group by release_id
order by max(received_at) desc
limit 10;

-- name: RecentReleases :many
select release_id, first_seen_at, last_seen_at, event_count from releases
where project_id = $1
order by first_seen_at desc
limit 10;

-- name: DeferIssue :execrows
update issues set agent_deferred_until = @until where id = @id and project_id = @project_id;

-- name: InsertAgentQuestion :one
insert into agent_questions (project_id, issue_id, session_id, question, asked_at)
values (@project_id, sqlc.narg(issue_id), @session_id, @question, @asked_at)
returning *;

-- name: CountAgentQuestionsSince :one
select count(*)::bigint from agent_questions where project_id = @project_id and asked_at > @since;

-- name: AgentQuestions :many
select q.id, q.issue_id, q.question, q.asked_at, q.answer, q.answered_at, coalesce(i.title, '')::text as issue_title
from agent_questions q left join issues i on i.id = q.issue_id
where q.project_id = @project_id
order by q.asked_at desc, q.id desc
limit @lim offset @off;

-- name: CountAgentQuestions :one
select count(*)::bigint from agent_questions where project_id = $1;

-- name: AgentQuestionsSince :many
-- The questions asked since @since, answered or not, for the supervisor's prompt.
select id, issue_id, question, answer, answered_at from agent_questions
where project_id = @project_id and asked_at > @since
order by asked_at
limit 10;

-- name: AnswerAgentQuestion :execrows
update agent_questions set answer = @answer, answered_at = @at
where id = @id and project_id = @project_id and answered_at is null;
