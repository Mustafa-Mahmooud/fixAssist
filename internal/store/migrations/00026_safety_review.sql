-- +goose Up

-- Autonomous auto-fix, slice 3 (docs/autonomous-autofix-fdr.md): every
-- pull request gets a safety verdict. The daemon checks hard limits on the
-- diff and, for runs no person approved, has an independent reviewer read
-- only the diff; the server adds the project's risky paths and whether CI
-- and tests guard the merge. 'passed' is what slice 5's merge tool will
-- require; until then a person still approves every merge.
alter table autofix_runs add column review_status text not null default ''
  check (review_status in ('', 'passed', 'needs_person')); -- '': not reviewed (daemon before 0.6.0)
alter table autofix_runs add column review_notes text[] not null default '{}';

-- Paths whose changes always need a person to merge, whatever the review
-- says (one glob per entry: without a '/', it matches any path segment).
alter table projects add column autofix_risky_paths text[] not null default
  '{*auth*,*login*,*signup*,*session*,*password*,*permission*,*admin*,*payment*,*billing*,*stripe*,*invoice*,migrations,*.sql,*schema*}';

-- +goose Down
alter table projects drop column autofix_risky_paths;
alter table autofix_runs drop column review_notes;
alter table autofix_runs drop column review_status;
