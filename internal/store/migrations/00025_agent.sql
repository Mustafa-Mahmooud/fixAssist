-- +goose Up

-- Autonomous auto-fix, slice 2 (docs/autonomous-autofix-fdr.md): the rule
-- 'agent' hands the decisions to a supervisor agent that runs on the
-- founder's computer (cmd/fixassist) and acts only through tools that
-- enforce the limits. Pull requests still wait for a person to approve the
-- merge.
alter table projects drop constraint projects_autofix_rule_check;
alter table projects add constraint projects_autofix_rule_check
  check (autofix_rule in ('off', 'high', 'auto', 'agent'));
-- Something happened the agent should look at (an issue explained, a run
-- finished, the founder answered): the next poll starts a session.
alter table projects add column agent_news_at timestamptz;
-- A daemon that can run the supervisor polled. Without one, 'agent' falls
-- back to the 'auto' rule's threshold.
alter table projects add column agent_daemon_at timestamptz;

alter table autofix_runs drop constraint autofix_runs_approved_by_check;
alter table autofix_runs add constraint autofix_runs_approved_by_check
  check (approved_by in ('user', 'rule', 'auto', 'agent'));
-- The supervisor's plan for the fixer. It is written from production
-- evidence, so the fixer's prompt fences it like the evidence itself.
alter table autofix_runs add column plan text not null default '';

-- The agent set the issue aside until then. Never 'ignored': only the
-- founder ignores an issue.
alter table issues add column agent_deferred_until timestamptz;

-- One supervisor session: a short-lived key for the supervisor tools.
create table agent_sessions (
  id bigint generated always as identity primary key,
  project_id bigint not null references projects(id) on delete cascade,
  token_id bigint references agent_tokens(id) on delete set null,
  key_hash text not null unique,
  started_at timestamptz not null default now(),
  expires_at timestamptz not null,
  calls integer not null default 0,
  ended_at timestamptz,
  outcome text not null default ''
);
create index agent_sessions_project on agent_sessions (project_id, started_at desc);

-- Every supervisor tool call, refused ones included: what the agent did and why.
create table agent_actions (
  id bigint generated always as identity primary key,
  project_id bigint not null references projects(id) on delete cascade,
  session_id bigint not null references agent_sessions(id) on delete cascade,
  tool text not null,
  issue_id bigint references issues(id) on delete set null,
  args jsonb not null default '{}',
  reason text not null default '',
  result text not null default '',
  refused boolean not null default false,
  at timestamptz not null default now()
);
create index agent_actions_project on agent_actions (project_id, at desc);

-- The agent's questions for the founder, shown on the dashboard.
create table agent_questions (
  id bigint generated always as identity primary key,
  project_id bigint not null references projects(id) on delete cascade,
  issue_id bigint references issues(id) on delete set null,
  session_id bigint references agent_sessions(id) on delete set null,
  question text not null,
  asked_at timestamptz not null default now(),
  answer text not null default '',
  answered_at timestamptz
);
create index agent_questions_project on agent_questions (project_id, asked_at desc);

-- The email about a question is a fixed notice, logged like other alerts.
alter table alert_log drop constraint alert_log_kind_check;
alter table alert_log add constraint alert_log_kind_check
  check (kind in ('instant', 'digest', 'quota80', 'quota100', 'growth', 'autofix', 'setup_install', 'setup_test', 'agent_question'));

-- +goose Down
delete from alert_log where kind = 'agent_question';
alter table alert_log drop constraint alert_log_kind_check;
alter table alert_log add constraint alert_log_kind_check
  check (kind in ('instant', 'digest', 'quota80', 'quota100', 'growth', 'autofix', 'setup_install', 'setup_test'));
drop table agent_questions;
drop table agent_actions;
drop table agent_sessions;
alter table issues drop column agent_deferred_until;
alter table autofix_runs drop column plan;
update autofix_runs set approved_by = 'auto' where approved_by = 'agent';
alter table autofix_runs drop constraint autofix_runs_approved_by_check;
alter table autofix_runs add constraint autofix_runs_approved_by_check
  check (approved_by in ('user', 'rule', 'auto'));
alter table projects drop column agent_daemon_at;
alter table projects drop column agent_news_at;
update projects set autofix_rule = 'auto' where autofix_rule = 'agent';
alter table projects drop constraint projects_autofix_rule_check;
alter table projects add constraint projects_autofix_rule_check
  check (autofix_rule in ('off', 'high', 'auto'));
