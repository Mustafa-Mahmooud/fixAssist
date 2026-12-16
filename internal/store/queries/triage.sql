-- Triage: the backfill, the spike sweep and the founder's override.
-- See internal/triage and migration 00029.

-- name: IssuesNeedingTriage :many
-- The backfill's work list: issues triage has never seen, newest first so a
-- busy account's recent issues move first. The catalog key comes from the
-- latest suggestion when there is one; issues below the analysis threshold
-- have none, so their newest sample is classified directly.
select i.id, i.kind,
       coalesce((select s.catalog_key from fix_suggestions s where s.issue_id = i.id
                 order by s.created_at desc, s.id desc limit 1), '')::text as catalog_key,
       (select p.payload from issue_samples p where p.issue_id = i.id
        order by p.received_at desc, p.id desc limit 1) as payload
from issues i
where i.triage_at is null
order by i.last_seen_at desc
limit @lim;

-- name: SetIssueTriage :exec
update issues set triage = @triage, triage_key = @triage_key, triage_at = now()
where id = @id and not triage_pinned;

-- name: PinIssueTriage :execrows
-- The founder disagreeing. Pinning is the only way out of a misclassification,
-- because an expected issue never emails: without it a wrong verdict would
-- stay silent forever.
--
-- It settles the class only. Whether the issue is spiking right now stays the
-- sweep's business, so calling a wrong password normal does not stop us
-- telling them when someone starts trying thousands of them. "Ignore this
-- issue" is what silences one for good.
update issues set triage = @triage, triage_pinned = true, triage_at = now()
where id = @id and project_id = @project_id;

-- name: TriageSpikeCandidates :many
-- Expected and load issues active in the last complete hour, each with its
-- rate that hour against its own trailing 24 h, and the page views of its own
-- route over the same two windows.
--
-- Views are per route, not per project: 1,000 failed sign-ins on /login
-- against 10,000 views of the whole site looks harmless, and that ratio is
-- the only thing separating an attack from a busy hour.
--
-- The baseline divides by 24 rather than averaging the rows present, because
-- an hour with no events is zero events; averaging only the hours that appear
-- would flatter a bursty issue's baseline and hide its spikes.
--
-- The window edges are passed in rather than derived here, so the same hour
-- is used everywhere and the sweep can be tested at a fixed point in time.
with cand as (
  select i.id, i.project_id, i.triage, i.triage_key, coalesce(i.route, '') as route,
         i.promoted_reason
  from issues i
  where i.status not in ('fixed', 'ignored')
    -- Active non-real issues, plus anything still carrying a promotion:
    -- once an attack stops, last_seen_at stops advancing, and without the
    -- second branch the issue would never be re-evaluated and would keep
    -- its badge for ever. The branch also clears a stale promotion on an
    -- issue the analyzer has since re-triaged to real (Promote returns
    -- "" for real, so it demotes on the next sweep).
    and ((i.triage <> 'real' and i.last_seen_at > @hour) or i.promoted_reason <> '')
),
views as (
  select v.project_id, v.route, count(*)::bigint as n
  from pageviews v
  where v.project_id in (select distinct project_id from cand)
    and v.ts >= @hour and v.ts < @hour_end
  group by v.project_id, v.route
),
views24 as (
  select v.project_id, v.route, count(*)::bigint as n
  from pageviews v
  where v.project_id in (select distinct project_id from cand)
    and v.ts >= @since and v.ts < @hour
  group by v.project_id, v.route
)
select c.id, c.project_id, c.triage, c.triage_key, c.route, c.promoted_reason,
       coalesce((select h.events from issue_hourly h
                 where h.issue_id = c.id and h.hour = @hour), 0)::int as last_hour,
       (coalesce((select sum(h.events) from issue_hourly h
                  where h.issue_id = c.id and h.hour >= @since and h.hour < @hour),
                 0) / 24.0)::float8 as baseline,
       -- Complete hours from @quiet_from to @hour with fewer than
       -- @quiet_under events, so a promotion is held through a lull instead
       -- of flapping in and out of the list.
       (select count(*) from generate_series(@quiet_from::timestamptz, @hour, interval '1 hour') g(h)
        where coalesce((select x.events from issue_hourly x
                        where x.issue_id = c.id and x.hour = g.h), 0) < @quiet_under::int
       )::int as quiet_hours,
       coalesce((select n from views w
                 where w.project_id = c.project_id and w.route = c.route), 0)::bigint as views,
       coalesce((select n from views24 w
                 where w.project_id = c.project_id and w.route = c.route), 0)::bigint as views_24h
from cand c;
-- name: ProjectLoadLastHour :many
-- A whole app struggling. Because a network fingerprint includes the route,
-- one outage becomes a dozen small 503 issues and none of them crosses the
-- per-issue floor; this finds the project behind them and names the worst
-- issue, so the founder gets one email with one link rather than a dozen.
select i.project_id, sum(h.events)::bigint as events, count(*)::bigint as issues,
       (array_agg(i.id order by h.events desc))[1]::bigint as worst_issue_id
from issues i join issue_hourly h on h.issue_id = i.id and h.hour = @hour
where i.triage = 'load' and i.status not in ('fixed', 'ignored')
group by i.project_id
having sum(h.events) >= @floor::bigint and count(*) >= @min_issues::bigint;

-- name: PromoteIssue :execrows
-- Returns no rows when the reason is unchanged, so the sweep only emails on a
-- promotion that is new or has changed, however often it runs.
update issues set promoted_reason = @reason, promoted_at = now(),
                  promoted_events = @events, promoted_baseline = @baseline
where id = @id and promoted_reason <> @reason::text;

-- name: DemoteIssue :execrows
update issues set promoted_reason = '', promoted_at = null,
                  promoted_events = 0, promoted_baseline = 0
where id = @id and promoted_reason <> '';

-- name: GetIssueTriage :one
-- What the promotion email needs: the class, why it was promoted and the two
-- numbers behind it, plus the project's name and the founder's agent.
select i.id, i.project_id, i.kind, i.title, i.route, i.status, i.triage, i.triage_key,
       i.promoted_reason, i.promoted_events, i.promoted_baseline::float8 as promoted_baseline,
       i.event_count, i.user_count, p.name as project_name, p.target_agent
from issues i join projects p on p.id = i.project_id
where i.id = $1;

-- name: TriageSplit :many
-- `app admin triage`: how the errors divide between the ones worth acting on
-- and the ones every app produces. Read-only.
select triage, count(*)::bigint as issues,
       coalesce(sum(event_count), 0)::bigint as events,
       coalesce(sum(user_count), 0)::bigint as people,
       count(*) filter (where triage_pinned)::bigint as pinned
from issues
where sqlc.narg(project_id)::bigint is null or project_id = sqlc.narg(project_id)::bigint
group by triage
order by issues desc;

-- name: TriageByKey :many
-- Which catalog entry put each not-real issue where it is, loudest first. This
-- is the list worth reading by eye: expected issues never email, so a wrong
-- verdict here is the one mistake that stays quiet.
select triage, coalesce(nullif(triage_key, ''), '(nothing matched)')::text as key,
       count(*)::bigint as issues,
       coalesce(sum(event_count), 0)::bigint as events
from issues
where triage <> 'real'
  and (sqlc.narg(project_id)::bigint is null or project_id = sqlc.narg(project_id)::bigint)
group by 1, 2
order by issues desc
limit 50;

-- name: TriagePending :one
-- Issues the backfill has not classified yet. Falls to zero a few hundred at
-- a time; until it does, the split above understates the expected ones.
select count(*)::bigint from issues
where triage_at is null
  and (sqlc.narg(project_id)::bigint is null or project_id = sqlc.narg(project_id)::bigint);

-- name: TriagePromoted :many
-- Issues a spike has pulled back into the main list right now.
select promoted_reason, count(*)::bigint as issues,
       coalesce(sum(promoted_events), 0)::bigint as events
from issues
where promoted_reason <> ''
  and (sqlc.narg(project_id)::bigint is null or project_id = sqlc.narg(project_id)::bigint)
group by 1
order by issues desc;
