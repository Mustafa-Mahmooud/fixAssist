-- +goose Up

-- Triage: telling errors a founder should act on from the ones every app
-- produces. Most 400s are not defects -- a visitor typing a wrong password,
-- a request cancelled because they left the page -- and until now they ranked
-- at the top of "Needs attention", because a wrong password on /login scores
-- impact 3 (one person x the key-page weight) and that is also the instant
-- alert threshold.
--
-- Expected errors are still recorded and counted. They stay out of "Needs
-- attention", the open-issue counts, the emails and the auto-fix queue until
-- they spike: a burst of failed sign-ins is credential stuffing, and a burst
-- of 429s or 502s means the app is overloaded. See internal/triage.

alter table issues add column triage text not null default 'real'
  check (triage in ('real', 'expected', 'load'));
-- The catalog key the class came from ('' when nothing matched).
alter table issues add column triage_key text not null default '';
-- Null means triage has never seen this issue: the backfill job's work list.
alter table issues add column triage_at timestamptz;
-- A person decided. Automatic re-triage leaves this issue alone, which is the
-- only way out of a misclassification -- expected issues never email, so one
-- would otherwise be silent forever.
alter table issues add column triage_pinned boolean not null default false;

-- Why a spike or a sustained failure rate put this issue back in the main
-- list and the emails. '' means it is where its class says it should be.
alter table issues add column promoted_reason text not null default ''
  check (promoted_reason in ('', 'credential_stuffing', 'rate_limited', 'overload', 'spike'));
alter table issues add column promoted_at timestamptz;
-- The numbers behind the promotion, so the email can quote both what happened
-- and what is normal instead of asking the founder to take it on trust.
alter table issues add column promoted_events integer not null default 0;
alter table issues add column promoted_baseline numeric not null default 0;

-- The Expected tab: an equality on triage, then the list's usual order.
create index issues_project_triage on issues (project_id, triage, impact_score desc, last_seen_at desc);
-- The triage sweep's candidate list: non-real issues, plus anything still
-- carrying a promotion (a promoted issue has to stay reachable after it goes
-- quiet, or it could never be demoted).
create index issues_triage_sweep on issues (project_id, last_seen_at desc)
  where triage <> 'real' or promoted_reason <> '';

-- Slowdowns have no events to classify and are never expected, so mark them
-- done and leave the backfill only errors to work through.
update issues set triage_at = now() where kind = 'perf';

-- +goose Down
drop index issues_triage_sweep;
drop index issues_project_triage;
alter table issues drop column promoted_baseline;
alter table issues drop column promoted_events;
alter table issues drop column promoted_at;
alter table issues drop column promoted_reason;
alter table issues drop column triage_pinned;
alter table issues drop column triage_at;
alter table issues drop column triage_key;
alter table issues drop column triage;
