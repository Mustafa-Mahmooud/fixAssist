# Fix Assistant

Error tracking that fixes things, for apps built with AI tools (Lovable, Bolt, Cursor, Claude Code). A Sentry-compatible SDK catches browser errors, server errors and slow pages in the founder's live app. Fix Assistant groups them into issues, explains each in plain language, and gets it fixed: as a prompt the founder pastes, through the founder's own coding agent, or with an AI agent that runs on the founder's computer and fixes, reviews, ships and, if needed, undoes fixes on its own.

One Go binary + Postgres, deployed on Northflank ([docs/deploy-free.md](docs/deploy-free.md)), plus `fixassist`, a small daemon the founder installs next to their code.

## How the AI fixes issues

Each app chooses how much the AI does on its own. From least to most autonomous:

| Level | What happens | Who merges |
| --- | --- | --- |
| **Fix prompt** (always on) | Every issue gets an explanation and a fix prompt for the founder's AI tool, emailed and on the issue page. | The founder, by hand |
| **Agent loop** ([docs/agent-loop.md](docs/agent-loop.md)) | The founder connects Claude Code, Cursor or another agent to Fix Assistant's MCP server. It works through the issues: reads the evidence, fixes, reports, and checks that the error stopped, retrying with new evidence. | The founder |
| **Auto-fix: "Ask me"** ([docs/autofix.md](docs/autofix.md)) | For a high-impact issue, the founder gets an email. One click and the `fixassist` daemon runs Claude Code in a separate branch on their computer, opens a pull request, and merges it on green checks. | The founder approves first |
| **Auto-fix: "high" / "auto"** | Fixes start without asking: every high-severity issue (`high`), or once enough people are affected (`auto`, a threshold per app). | The founder approves each merge |
| **Agent** ([docs/autonomous-autofix-fdr.md](docs/autonomous-autofix-fdr.md)) | A supervisor agent decides what to fix and when, investigates, sends fixes, asks the founder when only they can decide, and rolls back fixes that break something. | The founder approves each merge |
| **Agent + "let the agent merge"** | A second opt-in: the agent may also merge a fix whose safety review passed. | The agent, within the limits below |

Every fix, at every level, is checked after it ships: Fix Assistant watches the next version for the error and reopens the issue if it comes back. After three fixes that didn't hold, only a person can go on.

## What the agent does (rule "agent")

When something changes in the app, such as an issue being explained, a fix finishing or the founder answering a question, the daemon starts a short **supervisor** session in Claude Code. It runs at most every 10 minutes and 24 times a day, using the founder's own Claude.

The supervisor can only use Fix Assistant's tools:

- **Look:** `list_issues`, `get_issue`, `issue_history` (events by version), `recent_releases`, `proven_fixes` (how the fix pattern did across apps).
- **Act:**
  - `start_fix`: sends the **fixer**, today's auto-fix agent, with a plan.
  - `defer_issue`: sets an issue aside for up to 7 days.
  - `ask_founder`: puts a question on the dashboard.
  - `merge`: merges a fix whose safety review passed, if the founder allowed it.
  - `rollback`: undoes a merged fix that shows a sign it broke something.

Every pull request gets a **safety verdict**: `passed`, or "read this one yourself" with the reasons. Within a day of a merge, a fix that no person started is watched. If its error comes back, or a new error appears on the version that shipped it, the agent decides whether to roll it back. If it doesn't within 30 minutes, Fix Assistant does, as a plain `git revert` that merges on green checks.

The founder sees every decision, with the agent's reason, under "Your agent" on the Setup page, and the agent's summary of each session.

## What keeps it safe

Error messages come from the app's visitors, so anything an AI reads may carry planted instructions. The design rule is: **the agent chooses, the tools enforce.** Every limit is code inside a tool, not an instruction to the AI.

- **Opt-in, twice.** Nothing autonomous happens unless the founder picks the `auto` or `agent` rule. Agent merges need a second checkbox.
- **Least privilege.**
  - The **supervisor** has no access to the code, the shell or the web, and its session key works for nothing else.
  - The **fixer** can only edit files in a throwaway git worktree. It can't run commands, push or merge.
  - The **reviewer** has no tools at all.
- **Production text is fenced.** It is marked as data in every prompt, and the supervisor's plan reaches the fixer inside that fence, never as the founder's own note.
- **The daemon refuses to push secrets, CI/deploy config, `.env`, git hooks, or coding-agent config** (`.claude/`, `CLAUDE.md`, `.mcp.json`, …), and it never runs git hooks.
- **The safety verdict.** It passes only if the change:
  - stays within hard limits (≤ 10 files and ≤ 200 lines; no dependency or build files; no new network calls, URLs, environment reads, command execution or hard-coded credentials);
  - is approved by an **independent reviewer** that sees only the diff;
  - is on none of the founder's **risky paths** (auth, payments, admin and migrations by default; editable);
  - passed the tests, on a branch that requires status checks.
- **Budgets.**
  - **Fixes:** 3 started and 3 merged per app per hour, 2 attempts per explanation of an issue, and 3 failed fixes per issue before a person must step in.
  - **Agent sessions:** 40 tool calls each.
  - **Questions:** 3 a day.
- **Pinned merges.** The agent's merges are pinned to the commit the review saw, and the founder is told if a merge included anything the review didn't see.
- **Rollback.** At most once per fix. The server only rolls back on its own with at least two distinct users behind the signal. While a fix is being rolled back, nothing else starts on its issue.
- **Off switches.**
  - **The founder's:** turning auto-fix or the agent rule off stops it at once.
  - **Staff's global stop on `/admin`:** halts everything autonomous on every app, including merges already queued on GitHub.
- **Everything is logged.** Every tool call, refused ones included, is in `agent_actions`. `/metrics` has sessions, tool calls and refusals, merges, safety verdicts, rollbacks and the stop switch.

Known gaps, recorded in the FDR:
- the founder's local test command runs the agent's code, except when the change adds the risky kinds above;
- rollback signals can be forged from the public SDK key, which the two-user rule only makes harder;
- an agent whose Claude is signed out still counts as online.

## Status

The error tracking, analytics, knowledge base and GitHub code context are built (FDR phases 1–7, see the notes below) and deployed on Northflank. The autonomous auto-fix is built (all five slices of [the autonomous FDR](docs/autonomous-autofix-fdr.md), merged 2026-12-07, daemon 0.8.0). It has been smoke-tested against real Claude Code: the reviewer rejected a planted auth backdoor, and a supervisor session sent a fix with a sound plan. It has not yet been used by founders on real repositories.

Design: the founding FDR "AI Fix Assistant — Go Monolith" (2026-11-22). Build notes: [Phase 7](docs/phase7-notes.md), [Phase 6](docs/phase6-notes.md), [Phase 5](docs/phase5-notes.md), [Phase 4](docs/phase4-notes.md), [Phase 3](docs/phase3-notes.md), [Phase 2](docs/phase2-notes.md), [Phase 1](docs/spike-findings.md).

## Docs

| Doc | About |
| --- | --- |
| [docs/autonomous-autofix-fdr.md](docs/autonomous-autofix-fdr.md) | The agent: design, safety model, every decision |
| [docs/autofix.md](docs/autofix.md) | The `fixassist` daemon, the rules, the flow, auto-update, safety |
| [docs/agent-loop.md](docs/agent-loop.md) | The MCP server for the founder's own coding agent |
| [docs/speed.md](docs/speed.md) | Core Web Vitals and slow-page issues |
| [docs/server-errors.md](docs/server-errors.md) | Server-side errors |
| [docs/catalog.md](docs/catalog.md) | The known-error catalog behind the explanations |
| [docs/triage.md](docs/triage.md) | Expected errors vs. real ones, and spotting attacks and overload |
| [docs/model.md](docs/model.md) | The optional self-hosted model for unknown errors |
| [docs/deploy-free.md](docs/deploy-free.md), [docs/deploy.md](docs/deploy.md) | Deploying |

## Layout

```
cmd/app/                       binary: serve, migrate, retention, admin, eval, export-training, spike-capture
cmd/fixassist/                 the daemon on the founder's computer: fixer, supervisor, reviewer, rollback, auto-update
cmd/signbin/                   signs and verifies daemon builds for auto-update
internal/ingest/               envelope parser, key auth, quotas, server scrub, Prepare, PGSink, FileSink
internal/normalize/            message/URL/filename normalization, fingerprints, signatures
internal/normalize/bodyparse/  PostgREST, Supabase Auth, Firebase, generic JSON, raw
internal/projects/             orgs, projects, DSN keys, key cache, rate + monthly limits
internal/grouping/             issue upsert, users, hourly counts, samples, releases, regressions, impact
internal/triage/               expected vs. real errors, attack and overload promotion, their wording
internal/perf/                 Core Web Vitals rollups and slow-page issues
internal/verify/               fix feedback (explicit + implicit), the quick check, verification rules
internal/ai/                   issue context, error catalog, fix prompts, knowledge base, optional model
internal/autofix/              auto-fix runs and rules; the agent's guarded tools (agent.go, review.go, rollback.go, merge.go)
internal/agentapi/             MCP server (/mcp), daemon API (/agent/v1), supervisor tools (/agent/v1/supervisor/mcp)
internal/daemonver/            the daemon version this build ships, update signatures
internal/analytics/            visitor identity, GeoIP, rollups, funnels, weekly growth insights
internal/github/               GitHub App: manifest, install verification, repo scan for file-level prompts
internal/alerts/               email Sender (dev .eml / Resend), instant alerts, digest, auto-fix and agent notices
internal/obs/                  Prometheus metrics (/metrics), including the agent's
internal/jobs/                 River client and workers
internal/auth/                 magic links, sessions, CSRF
internal/sitecheck/            checks that the snippet is installed on the founder's site
internal/store/                pgx pool, goose migrations, sqlc queries (store/db), partitions
internal/web/                  dashboard (templates + htmx, embedded), /admin, GET /sdk/{key}.js, daemon downloads
pkg/sdk-addon/                 add-on source + built dist/ + pinned Sentry 8.55.0, embedded in the binary
spike/                         stand-in Lovable app, Supabase migration, Playwright harness
```

## Requirements

Go 1.26 (auto-downloaded by Go 1.24+), Node 22+, Postgres 16. Tools: `sqlc` 1.29, only to regenerate `internal/store/db`; CI fails if the generated code differs. For the daemon: `git`, the GitHub CLI (`gh`, signed in) and Claude Code (`claude`, signed in).

## Local Postgres without Docker

```sh
# Postgres 16 Windows binaries in %LOCALAPPDATA%\Programs\pg16, data in %LOCALAPPDATA%\fixassist\pgdata
pg_ctl -D "%LOCALAPPDATA%\fixassist\pgdata" -l "%LOCALAPPDATA%\fixassist\postgres.log" start
# databases: fix (dev), fix_test (integration tests; its schema is wiped by the tests)
```

## Run

```sh
export DATABASE_URL=postgres://fix@127.0.0.1:5433/fix
go build -o bin/app.exe ./cmd/app

./bin/app.exe migrate up
./bin/app.exe admin create-project --org "My Org" --name my-app --agent lovable --backend supabase --domains myapp.lovable.app
#  -> prints the project id, DSN and the one script tag to install
./bin/app.exe serve            # roles ingest,web,worker on 127.0.0.1:8787
./bin/app.exe admin list-projects
./bin/app.exe admin rotate-key --project 1
./bin/app.exe admin set-quota --project 1 --quota 100000
./bin/app.exe retention run    # create upcoming partitions, drop those > 30 days
./bin/app.exe eval             # golden-set rubric for the fix prompts (--show all prints them)
```

Open http://127.0.0.1:8787/login. Without `RESEND_API_KEY` the sign-in email is written to `tmp/mail/*.eml` and its link is logged.

The daemon: `go build -o bin/fixassist.exe ./cmd/fixassist`, then follow the Setup page's "Auto-fix" section, or [docs/autofix.md](docs/autofix.md).

Env:
- **Addresses:**
  - `INGEST_PUBLIC_URL`: the host in DSNs and script tags.
  - `APP_PUBLIC_URL`: the dashboard URL in sign-in links; https turns on Secure cookies.
  - `PORT`.
  - `TRUST_PROXY=1`: when running behind Caddy.
- **Secrets and access:**
  - `APP_SECRET`: signs email links.
  - `STAFF_EMAILS`: who can open `/admin`.
  - `METRICS_TOKEN`.
- **Email:** `RESEND_API_KEY` + `EMAIL_FROM`, `EMAIL_MODE=off`, `EMAIL_DEV_DIR`, `CONTACT_EMAIL`.
- **Optional:**
  - `GEOIP_DB`: a DB-IP Lite `.mmdb` for countries.
  - `GITHUB_APP_*` + `GITHUB_CLIENT_*`: code context.
  - `MODEL_URL`, `MODEL_NAME`, `MODEL_TOKEN`, `MODEL_TIMEOUT`: the self-hosted model, see [docs/model.md](docs/model.md).
  - `FIXASSIST_DOWNLOADS`: where the built daemons are served from.
  - `LOG_LEVEL`.

All of them default to local values.

## Tests

```sh
go test ./...                                    # unit tests + Phase 1 gate (golden files)
# Postgres tests too. Each package resets fix_test, so run packages one at a time:
FIX_TEST_DATABASE_URL=postgres://fix@127.0.0.1:5433/fix_test go test -p 1 ./...
# FIX_TEST_LOG=1 shows the agent API's logs (the error behind a 500).
```

Smoke tests against a real Claude Code use your Claude usage, so they're skipped unless asked for. Run them before shipping a daemon change to the supervisor or the reviewer:

```sh
FIX_SMOKE_CLAUDE=1 FIX_TEST_DATABASE_URL=postgres://fix@127.0.0.1:5433/fix_test go test -run Smoke -v ./cmd/fixassist/
```

A few date-based tests (`TestSpeedPage` and the analytics rollups) fail while the local date and the UTC date differ.

**Shipping a daemon change:** bump `daemonver.Version`. Daemons that update themselves pick it up after the deploy ([docs/autofix.md](docs/autofix.md#auto-update)).

## Spike harness

Needs a Supabase backend in `spike/.env` (`SUPABASE_URL`, `SUPABASE_ANON_KEY`) and `npm install` in `pkg/sdk-addon`, `spike/app`, `spike/` (+ `npx playwright install chromium`).

```sh
# Golden files (Phase 1): no database
./bin/app.exe spike-capture &
cd spike && npm run harness

# Live run: real server + database (key from the setup page or create-project)
./bin/app.exe serve &
cd spike && HARNESS_MODE=db FIX_PUBLIC_KEY=<key from create-project> npm run harness
```

After editing `pkg/sdk-addon/addon.js`, run `npm run build` there and rebuild the binary (the add-on is embedded).

## Dashboard tour

`node spike/harness/ui-tour.mjs signup` signs up through the dashboard (dev mailer), creates "Spike app" and prints its key; after sending events, `ui-tour.mjs screens` saves screenshots of every page (desktop, and phone in dark mode) to `tmp/screens`.
