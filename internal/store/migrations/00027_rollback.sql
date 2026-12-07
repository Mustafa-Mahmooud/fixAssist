-- +goose Up

-- Autonomous auto-fix, slice 4 (docs/autonomous-autofix-fdr.md): within a
-- day of a merge, a fix that no person started is watched for two
-- signals: its error came back, or a new error appeared on the version
-- that shipped it. The agent decides whether to roll it back; if it
-- doesn't within the backstop delay (or there is no agent), the server
-- does. The daemon reverts the merge commit with git (no AI) and the revert
-- merges on green checks.
alter table autofix_runs add column merged_at timestamptz;
alter table autofix_runs add column merge_commit text not null default '';
alter table autofix_runs add column rollback_signal text not null default ''
  check (rollback_signal in ('', 'came_back', 'new_issue'));
alter table autofix_runs add column rollback_signal_note text not null default '';
alter table autofix_runs add column rollback_signal_at timestamptz;
-- Distinct users behind the signal: the server rolls back on its own only
-- with at least two (a signal is cheap to fake from the public DSN).
alter table autofix_runs add column rollback_signal_users integer not null default 0;
-- The revert's pull request merges on its own (the branch requires checks).
alter table autofix_runs add column rollback_auto_merge boolean not null default false;
alter table autofix_runs add column rollback_state text not null default ''
  check (rollback_state in ('', 'requested', 'claimed', 'pr_opened', 'done', 'failed'));
alter table autofix_runs add column rollback_by text not null default ''
  check (rollback_by in ('', 'agent', 'auto'));
alter table autofix_runs add column rollback_reason text not null default '';
alter table autofix_runs add column rollback_pr_url text not null default '';
alter table autofix_runs add column rollback_at timestamptz;
alter table autofix_runs add column rollback_claimed_at timestamptz;
create index autofix_runs_rollback on autofix_runs (project_id, rollback_state)
  where rollback_state in ('requested', 'claimed', 'pr_opened');
create index autofix_runs_merged on autofix_runs (merged_at) where state = 'merged';

-- The notice that a fix was rolled back.
alter table alert_log drop constraint alert_log_kind_check;
alter table alert_log add constraint alert_log_kind_check
  check (kind in ('instant', 'digest', 'quota80', 'quota100', 'growth', 'autofix', 'setup_install', 'setup_test', 'agent_question', 'rollback'));

-- +goose Down
delete from alert_log where kind = 'rollback';
alter table alert_log drop constraint alert_log_kind_check;
alter table alert_log add constraint alert_log_kind_check
  check (kind in ('instant', 'digest', 'quota80', 'quota100', 'growth', 'autofix', 'setup_install', 'setup_test', 'agent_question'));
drop index autofix_runs_merged;
drop index autofix_runs_rollback;
alter table autofix_runs drop column rollback_claimed_at;
alter table autofix_runs drop column rollback_at;
alter table autofix_runs drop column rollback_pr_url;
alter table autofix_runs drop column rollback_reason;
alter table autofix_runs drop column rollback_by;
alter table autofix_runs drop column rollback_state;
alter table autofix_runs drop column rollback_auto_merge;
alter table autofix_runs drop column rollback_signal_users;
alter table autofix_runs drop column rollback_signal_at;
alter table autofix_runs drop column rollback_signal_note;
alter table autofix_runs drop column rollback_signal;
alter table autofix_runs drop column merge_commit;
alter table autofix_runs drop column merged_at;
