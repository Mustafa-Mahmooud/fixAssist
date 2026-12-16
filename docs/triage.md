# Expected errors, attacks and overload

Most of what a browser reports as an error is not a defect. Supabase answers
`400 invalid_credentials` every time someone mistypes a password, and until
triage those arrived in "Needs attention" like anything else — at the *top* of
it, because `/login` is a key page, so `grouping.Impact` scores one mistyped
password as 3 (one person × the key-page weight of 3), and 3 is also
`alerts.InstantMinImpact`. One typo could email the founder.

**Triage** splits errors into three classes, stored on `issues.triage`:

| Class | Meaning | Where it shows |
| --- | --- | --- |
| `real` | A defect in the app. | Needs attention, the counts, the emails, the auto-fix queue. |
| `expected` | A visitor did something, and the app behaved. | The **Expected** tab only. |
| `load` | The app, or something it calls, refused or timed out. | Expected, until it is sustained or spiking. |

Nothing is discarded. Expected errors are still grouped, counted and
explained, so the Expected tab says *"People typed a wrong email or password ·
310 times · 42 people"* rather than hiding the fact. "Needs attention" says how
many it is leaving out, with a link.

## The status code is not the signal

Hiding 400s would hide real bugs. From the project's own fixtures:

| Real bug | Status | | Expected | Status |
| --- | --- | --- | --- | --- |
| `22001` value too long | **400** | | auth `invalid_credentials` | **400** |
| `PGRST204` missing column | **400** | | | |
| `42501` row-level security | **401/403** | | | |
| `PGRST116` `.single()` no rows | **406** | | | |
| PostgREST missing table | **404** | | | |

429 is just as unreliable: OpenAI's `insufficient_quota` is a billing bug,
Supabase's `over_email_send_rate_limit` an SMTP-config bug that breaks sign-up.

So triage does not classify on the status code. It runs
[the catalog](catalog.md)'s own ordered match functions and maps the matching
**key** to a class (`ai.ClassForKey`, `internal/ai/triage.go`). That is what
makes the ordering traps come out right for free:

- `auth.refresh_token` is checked before `auth.invalid_credentials`, so a stale
  session and a wrong password — which share `invalid_grant` — don't collapse
  into one verdict;
- `api.quota` before `auth.rate_limit` before `net.rate_limited`.

This is only sound because no `match` function reads the volume numbers
(`c.Users`, `c.Events`, `c.KeyPage`, `c.Route`); those are all read when a
suggestion is *built*. `TestTriageMatchesExplain` pins that, and
`TestExpectedCoversLowSeverity` fails if a new catalog entry the catalog itself
rates "low" isn't classified here or named as a deliberate exception.

Anything unlisted is `real`. That is the fail-safe direction: an unclassified
error shows up rather than disappearing.

## When it is decided

| Where | What it sees | Authority |
| --- | --- | --- |
| `grouping.GroupEvent` (via `ai.Triage`, injected by `jobs`) | one event's payload | provisional |
| `ai.Analyzer.Analyze` → `RetriageIssue` | every sample, the whole catalog | **authoritative** |
| `jobs.RunTriageBackfill` | issues from before triage existed | one-off |

`grouping` cannot import `ai` (`ai` imports `grouping`), so `jobs` — which
imports both — passes `ai.Triage` down, exactly as it passes `ai.ForAgent` to
`alerts.PromptFor`.

**The ratchet.** `UpsertIssue` only ever tightens a class towards `real`,
never loosens it, and an event the catalog didn't recognise changes nothing, so
a vague event can neither undo a verdict nor hide a bug behind one.

It is a safeguard rather than a cure for thin events. An `XMLHttpRequest` with
`responseType = "json"` sends no response body, so a wrong password reaches us
as a bare `400` — but `NetFingerprint` hashes the parsed code and message, so
that is a *different* issue, not the same row arriving twice, and it stays
`real`. Apps that use `fetch` (which the SDK reads the body of) are unaffected,
which is the common case.

## Promotion: attacks and overload

A burst of expected errors is the most important thing on the dashboard. The
**triage sweep** (`jobs.RunTriageSweep`, every 10 minutes) reads the last
*complete* hour from `issue_hourly` — never the hour in progress, which would
make every rate look like a fraction of itself — and sets
`issues.promoted_reason`:

| Reason | Fires when |
| --- | --- |
| `credential_stuffing` | ≥ 50 failed sign-ins in the hour, **and** at least one per two page views *of that route* |
| `rate_limited` | a `load` issue over 30/hour from a 429 |
| `overload` | a `load` issue over 30/hour from 502/503/504, or ≥ 60 across ≥ 3 of a project's endpoints |
| `spike` | ≥ 5× the issue's own trailing 24 h average, when traffic did not rise as much |

A promoted issue moves into "Needs attention" and emails through
`alerts.CheckPromoted`, which words it from `internal/triage` rather than from
the issue's fix prompt — for an attack, `auth.invalid_credentials`'s advice
("show a Forgot password? link") is the right fix for one person's typo and
useless against a script. The email always quotes both numbers: *"312 sign-ins
failed in the last hour, against about 4 normally."*

Four things the thresholds are shaped around:

- **An outage that plateaus is still an outage.** Load promotion keys on an
  absolute rate, not a ratio, because a service down all day never spikes. For
  the same reason demotion needs 3 quiet complete hours, not a falling trend.
- **Views are counted per route.** 1,000 failures on `/login` against 10,000
  site-wide views reads as harmless; against 1,100 views of `/login` it does
  not.
- **Traffic rising does not suppress `credential_stuffing`.** A bot driving the
  login page in a headless browser loads the page too, so views climb with the
  failures. The failures-per-view ratio is what separates it from a busy hour:
  ~0.02 on a real Tuesday, near 1 under attack.
- **A busy hour says so.** When traffic rose as much as a `spike` did, the
  copy says it may just be a busy hour rather than claiming something changed.

## What it cannot see

Detection only sees what the SDK reports, and the SDK runs in the founder's
page. Credential stuffing that calls `/auth/v1/token` directly never loads it,
so neither the browser nor the server SDK sees those attempts. This catches
attacks driven through the real login form, and a quiet Expected tab is not
evidence that nobody is trying. The attack email says so too.

## When it gets it wrong

Expected issues never email, so a misclassification would otherwise be silent
for ever. Every issue page therefore carries an override — **"This is a real
problem"** or **"This is normal"** — which sets `triage_pinned`, and no
automatic re-classification touches a pinned issue again.

A pin settles the *class*, not whether the founder hears about a burst: calling
wrong passwords normal does not stop us saying so when someone starts trying
thousands. "Ignore this issue" is what silences one for good. The founder's own
"Auto-fix this" button is deliberately not gated on triage either: if they
disagree, it is their call.

## Checking what it decided

```
app admin triage              # every project
app admin triage --project 7  # one
```

Read-only, so it is safe against production from the service's shell (the same
place [deploy-free.md](deploy-free.md) has you run `app admin login-link`). It
prints the split, anything promoted right now, and which catalog entry put each
not-real issue where it is:

```
CLASS     ISSUES  EVENTS  PEOPLE  PINNED
real      184     9021    612     1
expected  37      4410    388     0
load      3       210     44      0

What is being kept out of "Needs attention", and why:
CLASS     CATALOG ENTRY             ISSUES  EVENTS
expected  auth.invalid_credentials  21      3980
expected  noise.aborted             14      390
load      net.gateway               3       210
```

The second table is the one to read by eye. Expected issues never email, so a
wrong verdict there is the only mistake that stays quiet; anything that isn't
plainly a visitor's own doing should be opened and marked "This is a real
problem". An entry reading `(nothing matched)` under a non-real class is a bug
rather than a judgement call — unmatched events are meant to come out `real` —
and the command says so.

While `triage_at` is still null for some issues the backfill hasn't reached
them, so the split understates the expected ones; the command prints how many
are left.

## Code

- `internal/triage/` — classes, promotion arithmetic, all founder-facing wording.
  A leaf package, so `ai`, `grouping`, `alerts` and `web` can all use it.
- `internal/ai/triage.go` — `Triage`, `ClassForKey`, `classByKey`.
- `internal/jobs/triage.go` — the backfill and the sweep.
- `internal/alerts/promoted.go` — `CheckPromoted`.
- `internal/store/queries/triage.sql`, migration `00029_issue_triage.sql`.
- `cmd/app/main.go` — `app admin triage`, the read-only report above.
