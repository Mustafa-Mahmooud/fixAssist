-- +goose Up

-- Autonomous auto-fix, slice 1 (docs/autonomous-autofix-fdr.md): the rule
-- 'auto' starts a fix on its own when an issue's impact reaches the
-- project's threshold. The pull request still waits for a person to approve
-- the merge until the prompt-injection defenses are built (a later slice).
alter table projects drop constraint projects_autofix_rule_check;
alter table projects add constraint projects_autofix_rule_check
  check (autofix_rule in ('off', 'high', 'auto'));

-- The impact score (affected people in the last 24 h, key pages 3x) at
-- which 'auto' starts a fix.
alter table projects add column autofix_impact_min integer not null default 5
  check (autofix_impact_min between 1 and 100000);

-- Runs the 'auto' rule started (or approved after asking first).
alter table autofix_runs drop constraint autofix_runs_approved_by_check;
alter table autofix_runs add constraint autofix_runs_approved_by_check
  check (approved_by in ('user', 'rule', 'auto'));

-- +goose Down
update autofix_runs set approved_by = 'rule' where approved_by = 'auto';
alter table autofix_runs drop constraint autofix_runs_approved_by_check;
alter table autofix_runs add constraint autofix_runs_approved_by_check
  check (approved_by in ('user', 'rule'));
alter table projects drop column autofix_impact_min;
update projects set autofix_rule = 'off' where autofix_rule = 'auto';
alter table projects drop constraint projects_autofix_rule_check;
alter table projects add constraint projects_autofix_rule_check
  check (autofix_rule in ('off', 'high'));
