# Autonomous auto-fix

2026-12-06 · **Slice 1 of 4 built and verified locally** (the rule, the trigger, the budget; see [Build](#build)). The merge gate is still in place. This FDR extends [auto-fix](autofix.md): a new opt-in tier that fixes high-impact errors and **merges them with no person in the loop**. It follows the founding FDR ("AI Fix Assistant — Go Monolith", 2026-11-22) and the phase-gate habit of the `docs/phaseN-notes.md`.

Today a person is always in the merge path. Either the founder approves a run and the daemon turns on auto-merge, or a rule approves the run and the founder still clicks "I've read the diff: merge on green". That gate is deliberate, and it is a **security** gate, not a convenience: the error evidence a fix is built from comes from the app's visitors, so it is a prompt-injection surface ([agentapi/autofix.go](../internal/agentapi/autofix.go), `AutofixPrompt`; [autofix.go:9-10](../internal/autofix/autofix.go)). Removing the person means something else has to stop a malicious diff.

This tier removes the person **and** puts that "something else" in its place.

## Goal and non-goals

**Goal.** For projects that opt in, an error issue that crosses an impact threshold is fixed, reviewed, merged and verified on its own. If the fix doesn't hold, it is rolled back on its own.

**Non-goals (v1).**
- **Slowdowns (`kind = "perf"`).** They stay human-gated, as today: the agent can't measure speed, and verifying a perf fix takes about a day ([autofix.go:115-117](../internal/autofix/autofix.go), [verify/loop.go:158-163](../internal/verify/loop.go)). Autonomous perf is a later phase.
- **Deploying.** The tier merges; it never deploys beyond what merging already triggers.
- **Projects without CI and tests.** No auto-merge without both (see preconditions).
- **Turning it on for anyone who didn't ask.** Opt-in only.

## The new rule and trigger

A project's auto-fix rule is `off` or `high` today ([autofix.go:36-40](../internal/autofix/autofix.go)). Add a third:

- **`RuleAuto = "auto"`.** Chosen per project on the Setup page, next to the existing control ([web/autofix.go](../internal/web/autofix.go)). Existing projects keep their current rule; nothing changes for them.

`Consider` ([autofix.go](../internal/autofix/autofix.go)) gains an auto branch. When the project rule is `auto`, the issue is `kind != "perf"`, **and the issue's impact is at or above the project's threshold**, it creates a run already approved by `"auto"` — no email, no `pending_approval` wait.

- **Impact, not severity.** The current high-severity gate is coarse. Use the impact score already computed for issues (`internal/grouping`, surfaced as the ordering in `list_issues`). The threshold is a per-project setting with an FDR default, tuned on partner data like the verify rules were ([verify/verify.go:32](../internal/verify/verify.go)).
- **Preconditions, checked before auto-merge.** The base branch must require status checks **and** the daemon must have run a `--test` command. Neither is known when the run is created: the test command lives in the daemon's local config (`fixassist add --test`), and required checks only arrive with `pr_opened`. So they are checked in `OpenedPR`, from what the daemon reports with the pull request. If either is missing, the run falls back to a person approving the merge and the founder is told why — an autonomous merge needs a green signal the agent can't fake.

## Prompt-injection defense — what replaces diff review

This is the heart of the design. Keep every guardrail auto-fix already has ([autofix.md](autofix.md) "Safety"): instructions fenced off from `<production-evidence>`, an agent with no shell and only `Edit`/`Write` inside the worktree, and the daemon's refusal to push diffs that add tokens or keys or touch `.github/`, CI, deploy config or `.env`. Then add three controls, enforced **daemon-side before the push and server-side before auto-merge**:

1. **Hard diff limits (mechanical).** Auto-merge only a diff that is small (a line and file cap), touches only allowed paths (reuse and widen the daemon's existing refusal list into a positive allowlist), adds no dependency (no change to lockfiles or manifests), and introduces no network call or env/secret read. Cheap, and it kills the easy attacks.

2. **Second-model diff review.** A separate Claude Code invocation reviews **only the unified diff** — never the visitor evidence — and must return an explicit `APPROVE` before the daemon may turn on auto-merge. Because it never sees the evidence, text planted in the evidence can't steer it. This catches malicious *intent* that the mechanical limits can't reason about. New run state: `diff_review`.

3. **Keep a person for risky paths.** If the diff touches authentication, payment or data-access paths (a project-configurable glob set with FDR defaults), the run drops back to `awaiting_merge_approval` and a person merges, exactly as today. The blast radius of a bad autonomous merge is bounded away from the code that matters most.

A diff clears auto-merge only when it passes **all three**.

## Verification and auto-rollback

Reuse the existing engine rather than build a second one.

- **Error stopped.** After merge, `MarkMerged` already reports the fix into verify, which watches the fixed release ([autofix.go:388](../internal/autofix/autofix.go), [verify/loop.go](../internal/verify/loop.go)). `QuickCheck`'s `came_back` is the fast "it didn't hold" signal ([loop.go:227-234](../internal/verify/loop.go)); `verify.Run`'s 20-session / 48-hour rule is the slow "it did" ([verify/verify.go:179](../internal/verify/verify.go)).
- **No new issues (net-new).** After merge, watch for new fingerprints first seen on the release that contains the fix, above a small threshold. A fix that silences one error and spawns another is not a fix. Build as a new verify query.
- **Tests pass.** Already run by the daemon before the push when `--test` is set; the auto tier requires it.

**Auto-rollback (net-new).** Define a **watch window** after the merge. Within it, either the `came_back` signal or the new-issue signal marks the run for rollback: the server flags it, and the daemon opens and auto-merges a revert of exactly that merge commit. No person needed to undo a bad change — which is what lets the tier merge without one in the first place.

- **Window.** Errors are fast to judge, so the active rollback window is the quick-check horizon (minutes to hours, gated on `QuickMinSessions = 3`). The 48-hour rule still has the final say on "fixed", but rollback doesn't wait for it.

State additions, documented against the run states in [autofix.go](../internal/autofix/autofix.go): `approved (by auto) → claimed → diff_review → (merged | awaiting_merge_approval) → watching → (confirmed_fixed | rolled_back)`.

## Safety floor

| Item | Today | Net-new here |
| --- | --- | --- |
| Per-issue attempt cap | `verify.MaxAttempts = 3` ([loop.go:23](../internal/verify/loop.go)) | — |
| Rate / spend budget | one run per project at a time ([autofix.go:307-313](../internal/autofix/autofix.go)) | a per-hour fix cap and an AI-spend cap per project, so an error storm can't become a merge storm |
| Kill switch | per-project `AutofixEnabled` | a **global operator stop** across all projects, carved out of "staff can't switch auto-fix" ([autofix.md:91](autofix.md)) — stopping is not starting, so staff can be trusted to stop |
| Auto-rollback | — | server decision + daemon revert PR (above) |
| "No new issues" signal | — | new-fingerprint-on-fix-release check (above) |
| Second-model review | — | the diff reviewer (above) |

All four of the floor items the design commits to — kill switch, attempt cap, rollback, budget — are present: two already exist and are reused, two are built here.

## Rollout and metrics

- **Opt-in**, via a Setup-page switch beside the existing rule control ([web/autofix.go](../internal/web/autofix.go)).
- **Metrics** (the FDR's Prometheus habit, [obs/metrics.go](../internal/obs/metrics.go)): auto-merge rate, rollback rate, second-model rejection rate, and mean time from issue to merge.

## Phase gate

In the house style, this doesn't go wider until the numbers say it's safe. Proposed gate before even considering default-on for new projects: on partner apps, **rollback rate below a set bar and zero injection escapes** found in a manual audit of the second-model reviewer's decisions over the first N autonomous merges.

## Build

Built in slices, and **the merge gate goes last**. Each slice ships safe on its own: until the prompt-injection defenses exist, every run the `auto` rule starts still waits for a person to approve the merge, exactly like a `high` run.

1. **The rule, the trigger and the budget.** Built 2026-12-06 (migration 00024).
2. **Prompt-injection defenses.** Hard diff limits, the diff-only reviewer, keep-a-person paths. Daemon side, so `daemonver.Version` is bumped.
3. **No new issues and auto-rollback.**
4. **Lift the merge gate for `auto`,** only when slice 2 passed, the base branch requires checks and the daemon ran the tests; plus the global kill switch and the metrics.

### Slice 1: decisions and deviations from this FDR

- **No `auto_approved` state.** An auto-started run is `approved` with `approved_by = 'auto'`, the way a `high` run is `approved` with `'rule'`. The daemon claims it like any other.
- **Severity still counts a little:** an issue whose latest suggestion is `low` (the analyzer's "deliberate or harmless") never starts on its own, whatever its impact.
- **Seen in the last 24 hours.** The impact score is only recomputed when an event arrives ([grouping.go](../internal/grouping/grouping.go), `SetIssueImpact`), so it never decays: an issue that stopped happening keeps its peak score. The rule ignores issues not seen in the last 24 h, the window the score counts.
- **The sweep re-checks every minute.** An issue explained below the threshold can cross it later, so `Sweep` asks the same query (`AutofixAutoCandidates`) for every `auto` project. The same query decides in `Consider`, so there is one definition of "qualifies".
- **Below the threshold, the founder is still asked** about high-severity issues, as under the default rule: turning on `auto` never shows fewer fixes. If the issue qualifies later, the sweep approves that waiting run.
- **One automatic run per suggestion.** A run the founder cancelled, or one that failed (including `not_in_repo` and `on_purpose`) or expired, isn't started again every minute. A new suggestion — the issue explained again after the error came back — gives it a new chance.
- **Budget:** 3 automatic runs per project per hour (`AutoMaxPerHour`), counted under a per-project advisory lock so the analysis worker and the sweep can't both take the last slot. The AI-spend cap waits for slice 4: the agent runs on the founder's computer, so today Fix Assistant has no cost to count.
- **Threshold default 5** (people affected in 24 h; key pages count 3×), settable from 1 to 100,000 on the Setup page.

## Open questions

- The impact threshold's starting value.
- The default risky-path globs (auth / payment / data).
- The rollback window's exact bounds.
- Whether the second-model review runs on the founder's machine (cost falls on them) or server-side (needs the diff to leave the machine — weigh against "the founder's code stays on their computer", [autofix.md:92](autofix.md)).
