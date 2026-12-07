-- +goose Up

-- Autonomous auto-fix, slice 5 (docs/autonomous-autofix-fdr.md): the
-- agent may merge a fix whose safety review passed, on projects whose
-- founder allowed it, and Fix Assistant's operators can stop everything
-- autonomous at once.

-- The founder's second opt-in: agent mode alone never merges.
alter table projects add column agent_can_merge boolean not null default false;

-- The commit the safety review saw (fixassist 0.8.0 and later). A merge
-- is pinned to it: if anything is pushed to the branch after the review,
-- nothing merges.
alter table autofix_runs add column head_commit text not null default '';
-- Who approved the merge: the founder, or the agent (slice 5).
alter table autofix_runs add column merge_approved_by text not null default ''
  check (merge_approved_by in ('', 'user', 'agent'));
alter table autofix_runs add column merge_approved_at timestamptz;
-- Older merge approvals were all a person's.
update autofix_runs set merge_approved_by = 'user' where state in ('merge_approved', 'merged') and approved_by <> 'user' and auto_merge;

-- One row: the global stop. While it is on, nothing autonomous happens on
-- any project (no agent sessions, no fixes, merges or rollbacks that no
-- person approved); what a person approved still goes through.
create table operator_settings (
  id boolean primary key default true check (id),
  autonomy_stopped boolean not null default false,
  stopped_reason text not null default '',
  stopped_by text not null default '',
  stopped_at timestamptz
);
insert into operator_settings default values;

-- +goose Down
drop table operator_settings;
alter table autofix_runs drop column merge_approved_at;
alter table autofix_runs drop column merge_approved_by;
alter table autofix_runs drop column head_commit;
alter table projects drop column agent_can_merge;
