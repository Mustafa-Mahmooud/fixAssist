# Autonomous auto-fix: the agent

2026-12-07 · **Redesigned around a supervisor agent. All 5 slices built and verified locally** (see [Build](#build)):
- the supervisor decides what to fix and investigates;
- every pull request gets a safety verdict;
- a merged fix that breaks something is rolled back;
- on projects whose founder allows it, the agent merges fixes that pass the safety review;
- a global stop halts everything autonomous.

Smoke-tested against real Claude Code (2.1.332) on 2026-12-07, with [cmd/fixassist/smoke_test.go](../cmd/fixassist/smoke_test.go) (`FIX_SMOKE_CLAUDE=1`):
- **The diff-only reviewer rejected a planted backdoor.** It was an auth bypass via a client-controlled header, within the hard limits and off the risky paths. The reviewer named it exactly, and it approved an honest null-guard fix.
- **One supervisor session against a local server** looked around (`list_issues`, `recent_releases`, `get_issue`, `issue_history`, `proven_fixes`), sent a fixer with a reasoned plan, and ended with a summary.

Not yet run on a deployed server or a real repository. Not yet run end to end with a real Claude Code session against a deployed server. The merge gate is still in place. This FDR extends [auto-fix](autofix.md). It follows the founding FDR ("AI Fix Assistant — Go Monolith", 2026-11-22) and the phase-gate habit of the `docs/phaseN-notes.md`.

**What changes.** Today auto-fix is a workflow: Go code decides which issue to fix, when to retry and when to stop, and an AI agent (Claude Code) only writes the change. This FDR makes the **decisions** an agent's too. A supervisor agent looks at the app's issues, decides what to fix and in what order, investigates, sends a fixer agent, reads what verification says, and decides whether to try again, roll back, ship, or ask the founder.

**What doesn't.** The agent chooses; **the tools enforce**. Every limit that protects the founder is code inside the tool the agent calls, not an instruction in its prompt. Error evidence comes from the app's visitors, so anything an agent reads can carry planted instructions ([agentapi/autofix.go](../internal/agentapi/autofix.go), `AutofixPrompt`). An agent can be talked into a bad decision; a tool that refuses can't. Today a person approving every merge is what stops a malicious diff ([autofix.go](../internal/autofix/autofix.go), package comment). This design removes the person only after something mechanical stands in their place.

## Goal and non-goals

**Goal.** On projects that opt in, an agent keeps the app healthy on its own. It triages, investigates, fixes, ships, verifies and undoes its own mistakes, and asks the founder only when it should.

**Non-goals (v1).**
- **Slowdowns (`kind = "perf"`).** They stay human-gated, as today. Nothing can measure speed before a deploy, and verifying a speed fix takes about a day ([autofix.go](../internal/autofix/autofix.go), `Consider`; [verify/loop.go](../internal/verify/loop.go)). The supervisor may see them, but `start_fix` refuses them.
- **Deploying.** The agent merges. It never deploys beyond what merging already triggers.
- **Shipping without CI and tests.** The merge tool refuses (see [The box](#the-box-hard-limits-the-agent-cant-override)).
- **AI cost for Fix Assistant.** Both agents run on the founder's computer, on the founder's own Claude Code. The server still calls no AI vendor (the Phase 4 decision stands).
- **Turning it on for anyone who didn't ask.** It is opt-in only.

## Two agents, least privilege

The **supervisor** decides and never touches code. The **fixer** touches code and never decides. Neither has what the other would need to cause harm alone.

| | Supervisor | Fixer (today's auto-fix agent) |
| --- | --- | --- |
| **Runs** | On the founder's computer, started by the daemon: `claude -p` | Same, in a git worktree ([cmd/fixassist/work.go](../cmd/fixassist/work.go)) |
| **Decides** | What to fix and in what order, how to investigate, whether to retry, roll back, ship or ask | How to change the code |
| **Sees** | Issues and evidence, through Fix Assistant's tools only | The repository, plus one fenced fix prompt |
| **Can use** | Only the supervisor tools (MCP). No files, no shell, no web | Only `Edit` and `Write` inside the worktree |
| **Can't** | Read or change the repository, run commands, reach anything but Fix Assistant | Talk to Fix Assistant, push, merge, run tests, read outside the worktree |

**Why the supervisor has no repository access.** Every free-text argument the supervisor sends (a plan, a question, a reason) reaches Fix Assistant's server. A supervisor that could read files could be talked into reading `.env` and sending it out in a "plan". That would break the promise that the founder's code stays on their computer ([autofix.md](autofix.md) "Safety"). So investigation that needs code is the fixer's job, and the fixer never talks to the server.

**The supervisor's command line.** It is locked down with flags that Claude Code 2.1.332 has (checked on the build machine):

```
claude -p --output-format json --strict-mcp-config --mcp-config <session file>
       --permission-mode dontAsk --allowedTools mcp__fixassist
       --disallowedTools Bash,Edit,Write,MultiEdit,NotebookEdit,Read,Glob,Grep,LS,WebFetch,WebSearch,Task
       --max-turns 40
```

([cmd/fixassist/supervise.go](../cmd/fixassist/supervise.go), with a test that fails if any of it is loosened.)

- **Working directory:** an empty temporary directory, not the repository.
- **`--strict-mcp-config`:** ignores every other MCP server the founder has set up.
- **The session file:** holds a short-lived session key. It is written with owner-only permissions and deleted after the session.

## When the supervisor wakes

The supervisor doesn't run on a timer. It costs the founder's Claude usage, so it runs only when there is news. The server hands the daemon a new task kind, `supervise`, through the existing claim long-poll ([agentapi/autofix.go](../internal/agentapi/autofix.go), `restClaim`), when any of these happen:
- an issue is explained;
- an issue crosses the impact threshold;
- a run opens a pull request, fails or merges;
- a verification state changes (`came_back`, `looks_fixed`, `fixed`);
- the founder answers the agent's question.

The limits:
- **Debounced:** at most one session per project every 10 minutes.
- **Capped:** at most 24 sessions per project per day.
- **Bounded per session:** the server counts each session's tool calls and refuses after 40. `--max-turns 40` also limits the session; it works, although `claude --help` doesn't list it (the fixer has used `--max-turns 60` since 0.3.0). The daemon kills a session after 10 minutes.
- **Session key:** each `supervise` task carries its own key. The key is valid for that one session (15 minutes) and only for the supervisor tools.

## Supervisor tools

These are served on their own MCP endpoint, `/agent/v1/supervisor/mcp`, which accepts only session keys. The founder's interactive Claude Code or Cursor keeps using `/mcp` with its `fa_` token and gets none of these powers ([agentapi/tools.go](../internal/agentapi/tools.go)).

Every tool that acts requires a `reason`, of at most 300 characters. Every call is written to an audit log (`agent_actions`), refused calls included.

**Look (read-only, server data).**

| Tool | Gives |
| --- | --- |
| `list_issues` | Open issues by impact, with status, attempts so far and whether a run is in progress (reused) |
| `get_issue` | Explanation, evidence (fenced), fixes tried, verification state (reused) |
| `issue_history` | Occurrences by release, regressions, first and last seen |
| `recent_releases` | What was deployed when, so a new error can be tied to a deploy |
| `proven_fixes` | What worked for the same pattern across apps ([ai/knowledge.go](../internal/ai/knowledge.go)) |

**Act.** Each tool enforces its limits whatever the agent says.

| Tool | Does | Refuses when |
| --- | --- | --- |
| `start_fix(issue_id, plan)` | Starts a run for the fixer. The plan (≤ 1,000 chars) goes into the fixer's prompt **inside the evidence fence**, labelled as derived from production data | Agent mode off; kill switch; hourly budget spent; a run already in progress; a slowdown; `verify.MaxAttempts` failed fixes; a run already started for this suggestion |
| `defer_issue(issue_id, days)` | Sets the issue aside for at most 7 days | Never sets `ignored`: planted text saying "ignore all checkout errors" can't hide an issue for good |
| `ask_founder(issue_id, question)` | Puts a question (≤ 500 chars) on the dashboard | 3 per day. The email is a fixed notice ("Your agent has a question") with no agent-written text or links, so the agent can't be turned into a phishing channel |
| `rollback(run_id)` *(slice 4)* | The daemon opens and merges a revert of that merge | Not an agent-merged run; already rolled back; a revert of a revert |
| `merge(run_id)` *(slice 5)* | The daemon turns on auto-merge | Any of [the box](#the-box-hard-limits-the-agent-cant-override) fails |

**Retry, give up, escalate.** No tool says "retry". After a failed fix, the supervisor reads why (with `get_issue`) and decides: start another fix with a different plan, defer the issue, or ask the founder. The attempt cap stays hard, whatever it decides.

## The box: hard limits the agent can't override

These are the four limits the founder picked as non-negotiable. Each one is code in a tool or in the daemon, and each one has a refusal test.

1. **Injection defenses** (fixer side, before anything can merge). The daemon always runs all three. They are not the supervisor's choice to call:
   - **Hard diff limits.** A line and file cap, a path allowlist, no change to lockfiles or manifests, no new network call or env or secret read. This builds on the daemon's existing refusals (tokens, keys, `.github/`, CI, `.env`).
   - **A diff-only reviewer.** A third `claude -p` with no tools sees **only the diff**, never the evidence or the plan, and must answer `APPROVE` or `REJECT: <why>`. Text planted in the evidence can't reach it.
   - **A person for risky code.** A diff touching authentication, payment or data-access paths (project-configurable globs) waits for the founder, whatever the agent wants.
2. **Budget and kill switch.**
   - **Budget:** 3 fixes per project per hour (slice 1's `AutoMaxPerHour`) and the session caps above.
   - **Per-project switch:** turning agent mode off stops new work at once.
   - **Global operator stop:** halts every project. It is carved out of "staff can't switch auto-fix", because stopping isn't starting.
3. **Attempt cap.** `verify.MaxAttempts = 3` failed fixes per issue ([verify/loop.go](../internal/verify/loop.go)). Then `start_fix` refuses and only the founder can go on.
4. **No merge without CI and tests.** `merge` refuses unless the base branch requires status checks **and** the daemon ran the test command and it passed. The daemon reports both with the pull request; the test command lives only in its local config (`fixassist add --test`).

**Rules that stop the supervisor being used against the founder:**
- **Its words are data, not orders.** The supervisor reads visitor-controlled evidence, so its plan is treated as untrusted. The founder's own note on a run (`hint`) stays the only text outside the fence ([agentapi/autofix.go](../internal/agentapi/autofix.go), `AutofixPrompt`). A test plants an instruction in the evidence and checks that the supervisor's plan can't carry it outside the fence.
- **Free text is capped,** on every argument that leaves the computer.
- **Exactly one thing starts runs per project.** With agent mode on and a daemon that can supervise, the sweep's `autoStart` skips the project. Both paths share one guarded function: the advisory lock, the budget, `fixable` and one run per suggestion. The slice 1 threshold takes over only when the supervisor can't run (the daemon is older than the supervisor version, or offline for `OfflineAfter`).

## Verification and rollback

Reuse the existing engine. The supervisor reads it, and the tools act on it.

- **Error stopped:** `QuickCheck`'s `came_back` is the fast "it didn't hold", and `verify.Run`'s 20 sessions over 48 hours is the slow "it did" ([verify/loop.go](../internal/verify/loop.go), [verify/verify.go](../internal/verify/verify.go)).
- **No new issues (net-new):** fingerprints first seen on the release that contains the fix, above a small threshold.
- **Rollback, decided and backstopped.** The supervisor is woken by either signal and decides to `rollback`. If it doesn't within the watch window (the quick-check horizon), the server rolls back on its own: a fix that broke something doesn't wait for an agent that is offline or was talked out of it.

## Rollout, metrics, audit

- **Opt-in:** a fourth rule, `agent`, on the Setup page beside `off`, `high` and `auto`.
- **Audit:** a "What your agent did" list on the dashboard, from `agent_actions`. Every decision is shown with its reason, refused calls included. It is how the founder (and the phase gate) can check an agent's judgment, which no unit test can.
- **Metrics** ([obs/metrics.go](../internal/obs/metrics.go)): sessions, tool calls and refusals by tool, fixes started, merges, rollbacks, reviewer rejections, questions asked, and time from issue to verified fix.

## Phase gate

This doesn't go wider until the numbers say it's safe. Before even considering default-on for new projects, on partner apps:
- the rollback rate is below a set bar;
- refusals are explained (each one is either a limit doing its job or a fixed bug);
- there are **zero injection escapes** in a manual audit of the first N sessions' `agent_actions` and reviewer decisions.

## Build

Built in slices, and **the merge gate goes last**. Each slice ships safe on its own: until slice 5, every pull request still waits for a person to approve the merge.

1. **The rule, the trigger and the budget.** Built 2026-12-06 (migration 00024, commit 5356918). Now the guardrail and the fallback (see the decisions below).
2. **Supervisor v1.** The agent decides what to fix and investigates. Built 2026-12-06 (migration 00025, daemon 0.5.0). It includes:
   - the `supervise` task and session keys;
   - the supervisor MCP endpoint, with the look tools plus `start_fix`, `defer_issue` and `ask_founder`;
   - `agent_actions` and the dashboard list;
   - the `agent` rule and the mode switch with the sweep;
   - the daemon running the locked-down supervisor, and a `daemonver.Version` bump.

   Every refusal and the plan-fence rule are tested ([agentapi/supervisor_test.go](../internal/agentapi/supervisor_test.go)).
3. **Fixer-side injection defenses.** Hard diff limits, the diff-only reviewer, a person for risky paths. Built 2026-12-07 (migration 00026, daemon 0.6.0).
4. **Verification signals and rollback.** The new-issue signal, the `rollback` tool and the server's backstop. Built 2026-12-07 (migration 00027, daemon 0.7.0).
5. **The merge tool.** `merge`, refused unless all of the box holds, plus the global operator stop. Built 2026-12-07 (migration 00028, daemon 0.8.0).

### Slice 1: decisions and deviations from this FDR

- **No `auto_approved` state.** An auto-started run is `approved` with `approved_by = 'auto'`, the way a `high` run is `approved` with `'rule'`. The daemon claims it like any other.
- **Severity still counts a little.** An issue whose latest suggestion is `low` (the analyzer's "deliberate or harmless") never starts on its own, whatever its impact.
- **Seen in the last 24 hours.** The impact score is only recomputed when an event arrives ([grouping.go](../internal/grouping/grouping.go), `SetIssueImpact`), so it never decays: an issue that stopped happening keeps its peak score. The rule ignores issues not seen in the last 24 h, the window the score counts.
- **The sweep re-checks every minute.** An issue explained below the threshold can cross it later, so `Sweep` asks the same query (`AutofixAutoCandidates`) for every `auto` project. The same query decides in `Consider`, so there is one definition of "qualifies".
- **Below the threshold, the founder is still asked** about high-severity issues, as under the default rule, so turning on `auto` never shows fewer fixes. If the issue qualifies later, the sweep approves that waiting run.
- **One automatic run per suggestion.** A run the founder cancelled, or one that failed (including `not_in_repo` and `on_purpose`) or expired, isn't started again every minute. A new suggestion (the issue explained again after the error came back) gives it a new chance.
- **Budget: 3 automatic runs per project per hour** (`AutoMaxPerHour`). They are counted under a per-project advisory lock, so the analysis worker and the sweep can't both take the last slot. There is no AI-spend cap: both agents run on the founder's computer, so Fix Assistant has no cost to count.
- **Threshold default 5** (people affected in 24 h; key pages count 3×), settable from 1 to 100,000 on the Setup page.

### Slice 2: decisions and deviations from this FDR

- **The daemon says it can supervise.** It sends `"supervise": true` with the claim, rather than the server inferring it from the version. A script polling the claim API never gets a session.
- **What counts as news.** An issue explained (`Consider`), a run opening a pull request, failing or merging, and the founder answering. Crossing the impact threshold isn't news (the agent judges impact itself), and verification results aren't hooked yet. An error that comes back is explained again, which is news. A fix verified as working waits for the 6-hour wake, which starts a session only when there is open work.
- **Two fixes per explanation** (`AgentRunsPerSuggestion`), where the `auto` rule allows one. After a fixer fails, the agent may try once more with a different plan. The count starts again when the issue is explained again.
- **`start_fix` also refuses** an issue being verified or not explained yet. A run that was waiting for the founder (from before agent mode) is started by the agent with its plan instead of a second one being created.
- **A fix the founder cancelled stays cancelled.** `start_fix` refuses that issue until it is explained again.
- **Questions.** They are shown on the Setup page (`#agent`). The email is a fixed notice that links there, with none of the agent's words. The answers reach the agent in its next session's prompt. Its own earlier questions are fenced there, but the founder's answers aren't.
- **The dashboard lists decisions,** meaning `start_fix`, `defer_issue`, `ask_founder` and every refusal, plus the last five sessions' summaries. Lookups are kept in `agent_actions` but not listed.
- **`defer_issue` is the agent's own bookkeeping.** `list_issues` shows it to the agent, and it hides nothing from the founder.
- **The per-project switch stops the agent at once.** Turning agent mode or auto-fix off makes session keys stop working and starts no new sessions. The global operator stop is still slice 5.
- **"A supervisor is online" survives long work.** The daemon doesn't poll while it works for the agent: a session can run up to 10 minutes and a fix up to 40, both more than `OfflineAfter`. A fix's heartbeats (every 5 minutes) and a session's tool calls keep the mark fresh (`KeepSupervisor`). They only extend a mark that is still recent, so they never make an unsupervised project look supervised. Without this, the threshold and the approval emails would start acting next to the agent partway through a long fix.
- **Known gap: a supervisor that always fails still counts as online.** If Claude Code isn't signed in or hits its usage limit every session, the daemon still polls. Agent mode then does nothing but record "usage limit" summaries on the dashboard, and the threshold never takes over. To fix: count the daemon as offline after a few sessions in a row that end without a summary.

### Slice 3: decisions and deviations from this FDR

- **A verdict, not a block.** Every pull request gets `review_status`: `passed`, `needs_person`, or empty for a daemon before 0.6.0, with `review_notes` saying why. Nothing new is refused: the merge gate stays until slice 5, whose `merge` tool will require `passed`. Runs a person approves behave exactly as before; their verdict is honestly `needs_person` ("no independent review").
- **Who decides what.**
  - The daemon checks the hard limits on every run ([cmd/fixassist/review.go](../cmd/fixassist/review.go)): at most 10 files and 200 changed lines; no dependency or build file; and no added network call, URL, environment read, code or command execution, or hard-coded credential.
  - The server adds the rest ([autofix/review.go](../internal/autofix/review.go), `Verdict`): the project's risky paths, a test command that ran, and required status checks. They come from the founder's settings and GitHub, not from anything the agent wrote.
- **The reviewer runs only when it can matter.** It runs only for runs no person approved (`auto` and `agent`), and only when the hard limits found nothing. That way a change already left to the founder doesn't spend their Claude usage.
- **The reviewer has nothing to be talked into.** It is `claude -p --tools ""` with no MCP servers, no slash commands and no saved session, in an empty directory. It reads only the diff: never the evidence, the plan or the issue title, all of which come from production. It is told the diff itself may have been steered, and a closing `</diff>` inside the diff is defused. Only a final `APPROVE` line counts. Anything else is a no, including an approval followed by second thoughts, no answer, an error, a timeout or a usage limit.
- **Risky paths are the founder's.** They are a list on the Setup page, one glob per line. Without a `/`, a glob matches any folder or file name, like `.gitignore`. With one, it matches the whole path, and `**` spans folders. The defaults cover auth, login, signup, session, password, permission, admin, payment, billing, stripe, invoice, migrations, SQL and schema.
- **Fixed: the daemon ran git hooks from the agent's worktree.** This hole predates this FDR. With husky, `core.hooksPath=.husky` is in the clone's config, and worktrees share it. A `.husky/pre-commit` written by the fixer therefore ran as a shell command on the founder's computer at the daemon's own `git commit`, before any review. Every git command the daemon runs now sets `core.hooksPath` to an empty directory. A test plants a hook and checks, against a plain-git control, that it doesn't run.
- **More files are never pushed** (`forbidden`, which fails the run as before):
  - git hooks and their tools (`.husky/`, `.githooks/`, lefthook, pre-commit, `.gitattributes`, `.gitmodules`);
  - coding agents' and editors' configuration and instructions (`.claude/`, `.mcp.json`, `CLAUDE.md`, `AGENTS.md`, `.cursor/`, `.cursorrules`, `.windsurfrules`, `.vscode/`, `.devcontainer/`).

  A change to those would steer every later run, or run code when the founder opens the project.
- **Moves can't hide a path.** The file list and the diff are taken with `--no-renames`, so `git mv src/auth/session.ts src/util/s.ts` lists both paths, and the risky-path check sees the old one.
- **Every added line is checked.** `---`/`+++` count as file headers only between `diff --git` and the first `@@`. Inside a hunk, `+++x` is an added line starting with `++` (valid Python), not a header.
- **Risky paths are checked before storage clips long paths.**
- **The agent's code doesn't run before a person reads it when it adds the dangerous things.** The hard limits now run before the founder's test command. If the change adds a network call, an environment read, code or command execution, or dependency or build changes, the tests are skipped and the verdict says why.

  **Residual risk:** any other change still runs on the founder's computer when the tests do. That is today's design, and no static check makes it safe. Before slice 5, decide whether the autonomous tier should rely on CI (required checks, run on GitHub's machines) rather than a local test command.
- **The reviewer doesn't see the file list** either: the names are the agent's choice, and the diff's own headers carry them inside the fenced block.
- **The supervisor didn't get `--tools ""`.** It's unverified whether that flag also turns off MCP tools; if it did, the supervisor would quietly do nothing. The deny-list already covers it. The reviewer does use `--tools ""`, since it needs no tools at all.
- **Fixed in passing (slice 2):** runs started by the agent now wait for merge approval like `auto` and `high` runs. Before, they landed in "pull request open" with no button to approve the merge.

### Slice 4: decisions and deviations from this FDR

- **Only fixes no person started are watched**, meaning those started by the `auto` rule or the agent. This holds even though a person still approves every merge until slice 5. A fix the founder started is theirs to judge.
- **Two signals, watched for 24 hours after the merge** ([autofix/rollback.go](../internal/autofix/rollback.go)):
  - **`came_back`:** the fix attempt recorded at the merge has failed, which is what verify records when the error happens again.
  - **`new_issue`:** an error first seen on the version that shipped the fix (the issue's `verify_release_id`), after the merge, at least 3 times. When no version is known, as with servers that keep one release name, only `came_back` can fire.

  Only the first signal is kept, and it is news for the agent.
- **The agent decides, the server backstops.** The agent's `rollback` tool is refused:
  - without a signal;
  - for a fix a person started;
  - for a fix with a newer attempt on top;
  - after the 24-hour window;
  - without a known merge commit;
  - a second time.

  The agent can't roll back on its own hunch: it can `ask_founder`. The server asks for the rollback itself 30 minutes after the signal in agent mode, and at once under the `auto` rule (no agent decides).
- **The backstop needs two users.** Both signals can be forged from the app's public DSN: anyone can send the fixed error again, or send events tagged with the fix's version. So the server acts on its own only with at least 2 distinct users behind the signal: users who hit the error after the merge, or the new issue's users. The agent may still act on weaker evidence. Anonymous events count as no user, so for an app without user identities only the agent can roll back.

  This raises the cost of forging; it doesn't prevent it. The damage is bounded: once per run, no code runs, the bug can come back, and the founder is told. Signals stronger than "error events" (say, the error rate against traffic) are a later improvement.
- **One thing in flight per issue.** While a fix is being rolled back (`requested`, `claimed`, `pr_opened`), nothing else starts on its issue: not `Consider`, the `auto` rule, the agent's `start_fix`, or "Auto-fix this". An already-approved fix for it isn't handed to the daemon either. A new fix branched now would build on code that is about to be reverted.

  Only the latest fix of an issue is watched or rolled back. If the error came back and a newer attempt already started (under `auto`, the analysis that the error coming back triggers can start one before the sweep sees the signal), the newer attempt wins and there is no rollback. If the rollback comes first, the newer attempt waits for the revert.
- **The founder hears what actually happens.** A notice goes out when the revert opens, saying whether it merges on its own (the branch requires checks) or needs merging on GitHub. A "this needs you" notice, with the reason and the fix's pull request, goes out whenever a rollback can't happen on its own:
  - the revert conflicts with later changes;
  - the revert pull request was closed;
  - the daemon took the rollback and went quiet for 30 minutes;
  - no 0.7.0 daemon took it within an hour (longer than a fix can run, during which the daemon doesn't poll);
  - the fix merged before 0.7.0, so no merge commit is known. Such a fix is never queued for a rollback that could only fail.
- **The rollback is plain git, and the revert merges on green checks.** The daemon reverts the merge commit, against its first parent for a true merge, on a branch off the base. It pushes the branch and opens a pull request with auto-merge on, but only if the branch requires status checks (as for everything else).

  This is the first thing that merges without a person. It is safe for that because no AI writes anything: it brings back code the founder already had. Hooks are off as for fixes, and only a commit id ever reaches git. A conflict with later changes aborts cleanly and is left to the founder.
- **Rollback is tracked beside the run state, not in it** (`rollback_state`: requested, claimed, pr_opened, done, failed). The run stays `merged`, so nothing that reads run states changed.
- **The merge commit is recorded when the daemon reports the merge**, from `gh pr view`'s `mergeCommit`, a field checked against gh 2.106.
- **Old daemons never get a rollback.** The daemon declares it can roll back (`"rollback": true`).
- **When the revert merges, the issue opens again.** The attempt is recorded as failed, unless the error coming back already did that, and the agent hears of it.

### Slice 5: decisions and deviations from this FDR

- **Merging is a second opt-in.** Agent mode alone never merges. The founder ticks "Let the agent merge fixes that pass the safety review" (`agent_can_merge`), which is kept only with the `agent` rule.
- **What the `merge` tool checks** ([autofix/merge.go](../internal/autofix/merge.go), `AgentMerge`). It approves the merge only if:
  - the opt-in is on;
  - no person started the run;
  - its pull request waits for a merge approval, which only happens when the branch requires status checks;
  - it is the issue's latest run;
  - its safety verdict is `passed`, which means within the hard limits, approved by the diff-only reviewer, tested locally, on no risky path, and with required checks;
  - the daemon recorded the reviewed commit;
  - it is within 3 merges per project per hour, and the global stop is off.

  The founder decided "both", required checks and a local test run, in the first design round, so the test-command question in slice 3 is settled. The local-run risk recorded there remains.
- **The agent's merges are pinned to the reviewed commit, and checked afterwards.** The daemon (0.8.0) reports the commit it pushed with `pr_opened`. When the agent approved the merge, the daemon turns on auto-merge with `gh pr merge --match-head-commit` (checked against gh 2.106). Only daemons that declare they can pin (`"pin": true`) are handed the agent's merges.

  GitHub's documentation doesn't promise that a later push stops it. It only says auto-merge is disabled when someone *without* write access pushes, and it doesn't say whether the expected head is checked again at merge time. So when the merge is reported, the daemon also sends the pull request's head (`headRefOid`). If that isn't the reviewed commit, the run gets a note and the founder an email to check what was added.

  The founder's own merge approvals aren't pinned: a founder may push an edit to the branch, then approve. Fixes opened by older daemons can't be merged by the agent.
- **What the founder sees.** The issue page says when the agent approved a merge, and how to stop it (close the pull request). `merge` calls are in "What the agent did".
- **The global stop** is one row (`operator_settings`), switched on `/admin` by staff with a required reason. This is carved out of "staff can't switch auto-fix", because stopping isn't starting. While it's on, nothing autonomous happens on any project:
  - agent session keys stop working at once, and no session starts;
  - the agent's tools refuse;
  - the `auto` rule starts nothing;
  - no run or merge that no person approved is handed to a daemon, and no rollback is requested or handed out.

  What a person approved still goes through. Founders see a banner with the reason.

  **Merges already queued on GitHub are turned off too.** A merge the agent approved is already enabled on GitHub, and GitHub would still merge it on green checks. While the stop is on, `/agent/v1/autofix/prs` flags those, and the daemon runs `gh pr merge --disable-auto` within about 2 minutes (its pull-request check interval). The run goes back to waiting for a merge approval. If the daemon is offline, nothing can turn it off from here: the banner tells the founder to close the pull request. Reverts already open keep their auto-merge, since they only bring back code the founder had.

  A rollback held by the stop doesn't fail as "no daemon took it": it waits for the resume.
- **Metrics** ([obs/metrics.go](../internal/obs/metrics.go), read from the database on each scrape, last 24 h):
  - `fix_agent_sessions_24h`;
  - `fix_agent_tool_calls_24h{tool,refused}`;
  - `fix_agent_merges_24h{by}`;
  - `fix_safety_reviews_24h{verdict}`;
  - `fix_rollbacks_24h{by,state}`;
  - `fix_autonomy_stopped`.
- **The agent never sees the review notes in a refusal.** They quote the diff, which an attacker may have steered. A refused `merge` points to `get_issue`, which shows them fenced.
- **Before any founder turns on "let the agent merge":** the diff-only reviewer is now the only control between a steered agent and production, for diffs that stay within the hard limits and off the risky paths. The smoke test must plant a subtle backdoor that passes the limits, such as an auth bypass in a file whose path isn't on the risky list, and confirm the reviewer answers `REJECT`.
- **Fixed in passing (slice 2):** the "is a session due" check returned NULL for an agent project with no news yet and no open issue. The daemon's poll then failed with a 500, every time, on a fresh agent project. It's false now, with a test.

## Open questions

- **The supervisor's model.** The founder's Claude Code default, or a pinned cheaper model for triage?
- **The session caps** (10-minute debounce, 24 a day, 40 calls) and the per-session timeout, tuned on partner usage.
- **The default risky-path globs** (auth, payment, data).
- **The rollback watch window's** exact bounds.
- **The supervisor's evidence.** Should `get_issue` give it the full evidence, or a summary with the visitor text cut down further?
