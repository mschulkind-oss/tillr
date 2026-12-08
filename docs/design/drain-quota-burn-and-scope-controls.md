---
title: "Why a scoped drain burned two five-hour quotas — diagnosis and controls"
status: draft
stage: DESIGN
tags: [design, drain, quota, concurrency, intake, designer, agy]
next: "Rule OQ-QB1 through OQ-QB5 so an external planner can split issues 1–4 into build slices; defer issue 5 (agy quota detection) until 1–4 land"
summary: "Post-incident report of a 124.1M-token / 115-run drain burn across two 5-hour quota wipes (3 landings) and preliminary design for fixing four generic tillr defects (scope leaks, lane-accounting explosion, designer/single-run token blowup, and retry/silence churn), with agy quota detection deferred."
vantage:
  status-chip: true
---

# Why a scoped drain burned two five-hour quotas — diagnosis and controls

**Status:** 2026-12-07. Preliminary report and design; nothing built. Code paths verified at `4b411e361` against the 2026-12-07 drain store (115 runs, 124.1M recorded tokens, 3 landings).

> **In short.** Four generic defects in `tillr-drain`, `tillr-item`, and `tillr-run` — scope-filter bypasses, an accounting leak that hides running `blocked` conflicts from lane caps, unnecessary escalations onto the `design` seat paired with unbounded runs, and unthrottled retry/silence churn — let a supposedly limited drain spend 124.1M tokens across two full 5-hour quota wipes to land 3 items.

**Why it matters.** Only 3.7% of recorded tokens (4.65M) went to owner-filed requests, while 59.3% (73.6M) went to auto-generated self-work and 84% produced zero landings. Until these four controls exist, narrowing `dispatch_intake_sources` or lowering `ordinary_lanes` cannot cap spend.

**The shape.** Four independent control boundaries — a single scope gate covering every dispatch and continuation path, truthful global and per-backend concurrency accounting, strict `design`-seat admission plus per-run budgets, and a per-item retry/liveness guard — with `agy` quota-window parsing explicitly deferred until the first four ship.

**Cost.** Adds explicit admission and budget refusals where `tillr-drain` currently retries or escalates silently; requires a new intake source for alert/triage filings and removes the implicit `CategoryFeature` fallback in category classification.

**Start at [§2](#2-measured-incident-evidence-2026-12-07)** for the measured token breakdown, then **[§3](#3-layer-1--intake-scope-leaks-and-auto-filed-self-work)** through **[§6](#6-layer-4--retry-churn-and-buffered-stream-silence)** for the four defects to fix first.

**Needs your ruling:** [OQ-QB1](#OQ-QB1), [OQ-QB2](#OQ-QB2), [OQ-QB3](#OQ-QB3), [OQ-QB4](#OQ-QB4), [OQ-QB5](#OQ-QB5).

**Reads with:** [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (top-priority sequencing), [`docs/design/landing-principles.md`](./landing-principles.md) (settled drain and gate invariants).

---

## 1. Verdict and principles

The 2026-12-07 quota wipes were **not** caused by the `agy` quota-detection gap ([§7](#7-deferred-scope--agy-quota-detection-and-window-pausing)). Missing quota detection caused 31 immediate exit-3 failures (negligible direct token burn), whereas **Issues 1–4** are generic `tillr-drain`, `tillr-item`, and `tillr-run` bugs that would burn any metered backend at the same rate.

Four principles govern the fixes:

- **P1. Scope filters bind every dispatch, not only fresh `in-queue` starts.** When an operator restricts `dispatch_intake_sources`, no continuation, conflict answer, triage loop, or auto-filed item may bypass that filter silently.
- **P2. Every running agent occupies a counted slot.** A run's `items.state` (such as `blocked` during conflict resolution) never makes an active process invisible to concurrency accounting.
- **P3. Expensive seats (`design`) require a genuine architectural need, and every run has a ceiling.** Mechanical filing defects, boilerplate bugs, and misclassified small bugfixes never escalate to the `design` seat, and no agent invocation runs without a configurable turn, wall, or token budget.
- **P4. Retry loops and watchdogs must fail closed without discarding finished work.** Identical or unacquirable failures hit a circuit breaker instead of looping, and silence watchdogs match the output mode of the backend they monitor.

---

## 2. Measured incident evidence (2026-12-07)

All numbers below come from `.tillr/state.db` (`runs`, `dispatches`, `request_words`, `backend_outcomes`, `landings`, `drain_runtime_config`) and the per-run JSON logs under `.tillr/items/` on 2026-12-07.

### Wave timeline and quota wipes

| Wave (EST) | Runs | Recorded tokens | Killed / open (`0` tok) | Peak concurrency | Outcome |
|---|---:|---:|---:|---:|---|
| Wave 1 (10:36–12:22) | 75 | 88,463,263 | 5 killed | 7 (12:09) | Hit `"Individual quota reached … Resets in 2h22m"` at 12:09 |
| Wave 2 (16:10–16:34) | 27 | 31,658,396 | 0 | 6 (16:10:52) | Wiped a fresh 5-hour quota in **18 minutes** (`"Resets in 4h40m"` at 16:28) |
| Wave 3 (21:25–21:31) | 13 | 4,005,667 | 9 open | 9 (21:25:34) | Immediately launched 7 `agy-designer` + 2 `agy-build` runs before stopping |
| **Total** | **115** | **124,127,326** | **14 unrecorded** | **9** | **3 items landed** (`~20.0M` tok); **84% of tokens produced zero landings** |

Across all `agy` logs, the 124.1M recorded tokens break down to **7.76M uncached input**, **735K output**, **465K thinking**, and **112.1M cache-read** (95–97% cache-read inside long multi-turn runs).

### Token spend by item origin

| Origin | Items | Runs | Recorded tokens | Share | Landed |
|---|---:|---:|---:|---:|---:|
| `filed_by = owner` | 4 | 23 | 4,649,524 | 3.7% | 0 (1 closed, 3 in-queue) |
| `filed_by = whale` | 6 | 37 | 45,890,433 | 37.0% | 2 (2 blocked, 2 in-queue) |
| Alert triage (`alrt-*`) + `tillr-alert-route` + `tillr-triage` | 14 | 32 | 39,705,128 | 32.0% | 1 (4 in-queue) |
| Generated `slow-check-*` + `heavy-repair-*` | 5 | 23 | 33,882,241 | 27.3% | 0 (4 blocked, 1 in-queue) |

**59.3% of all recorded tokens (73.6M)** went to auto-generated self-work rather than owner or whale requests.

### Token spend by backend and seat

| Backend | Model tier | Seats | Runs (ok / exit-3 / open) | Recorded tokens |
|---|---|---|---:|---:|
| `agy-build` | build | `build`, `scout`, `classify`, `triage` | 73 (57 / 11 / 2) | 93,544,033 |
| `agy-designer` | design | `design` | 28 (5 / 15 / 7) | 25,003,221 |
| `agy` | review | `review`, `compliance` | 14 (9 / 4 / 0) | 5,580,072 |

---

## 3. Layer 1 — Intake scope leaks and auto-filed self-work

### Diagnosis

At 10:33 EST, `dispatch_intake_sources` started with `["request","idea","comment","doc-triage","split","generated"]` and was narrowed at 11:53 EST to `["request","idea","comment","doc-triage"]`. Four distinct leaks kept auto-generated work running anyway:

1. **In-flight and conflict continuations bypass `heldByDispatchScope`.** In [`plan.go`](../../tools/tillr-drain/internal/planner/plan.go), `decide` checks `heldByDispatchScope` only after `conflictDecision`, `splitCallDecision`, `rewriteCallDecision`, `repeatedUnfixedDecision`, and `filingReadDecision` have already returned, and `planItems` never consults `heldByDispatchScope` on `workflow-next-node` (`pendingDecisionInternal` in [`pass.go`](../../tools/tillr-drain/drain/pass.go)). Consequently, `slow-check-go-affected` (`intake_source = "generated"`) kept dispatching `conflict-design` runs at 12:09, 16:25, 16:29, 16:30, and 21:25 — hours after `generated` was removed.
2. **`heavy-repair-*` unconditionally bypasses `dispatch_intake_sources`.** `FileBestEffortRepairs` in [`repairs.go`](../../tools/tillr-drain/internal/heavycadence/repairs.go) omits `intake_source` (leaving it `""`), and `computeDispatchScopeAdmitted` in [`plan.go`](../../tools/tillr-drain/internal/planner/plan.go) unconditionally seeds any item matching `isSafetyRepairItem` (`IsHeavyRepairItem`) before checking `dispatch_intake_sources`. Three `heavy-repair-*` items burned 5.1M tokens and landed nothing.
3. **Auto-filed alert and triage items masquerade as human `request` items.** `RouteWithOptions` ([`route.go`](../../tools/tillr-drain/internal/alertroute/route.go)), `fileTriageDefect` ([`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go)), `SettleOutsideWorkTriageWithPolicy` ([`triage.go`](../../tools/tillr-drain/internal/outsidework/triage.go)), and `fileRoutineHoldDefectTx` ([`item_fault.go`](../../tools/tillr-drain/drain/item_fault.go)) all call `item.FileRequest` with empty `IntakeSource`, which `insertRequest` in [`request.go`](../../tools/tillr-item/item/request.go) defaults to `"request"`. Filtering to `"request"` therefore admitted `item-request-346383b080` (14.1M tok), `item-request-cf954dbc1d` (10.1M tok), `item-request-67213ba7f4` (8.9M tok), and `item-request-a1b7a1a21d` (4.5M tok).
4. **Alert triage runs unconditionally.** `dispatchAlertTriage` ([`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go)) never reads `dispatch_intake_sources`. It runs on its own `triage-1`/`triage-2` pool and calls `routeResolvedAlerts` (filing up to 10 new `"request"` items per pass).

### Proposed shape

- **Single scope gate on all item dispatches.** Evaluate `heldByDispatchScope` before `conflictDecision`, `rewriteCallDecision`, `splitCallDecision`, `repeatedUnfixedDecision`, `filingReadDecision`, and `workflow-next-node` continuations. When an item's intake source is paused, no new run may start for it on any seat; already-running processes finish normally and then park.
- **Separate intake source for system-filed alert and triage items.** Add a dedicated intake source (for example `alert-triage` in [`schema.go`](../../tools/tillr-item/item/schema.go)) and stamp it on filings from `tillr-alert-route`, `tillr-triage`, and `tillr-drain` routine holds so `"request"` means human/whale requests only (see [OQ-QB1](#OQ-QB1)).
- **Explicit scope control for `heavy-repair-*` and `alrt-*` triage.** Stamp `heavy-repair-*` with an explicit intake source (`generated` or `safety-repair`) and gate both `heavy-repair-*` and `dispatchAlertTriage` when `dispatch_intake_sources` is restricted, rather than exempting them unconditionally (see [OQ-QB2](#OQ-QB2)).

---

## 4. Layer 2 — Concurrency explosion and lane-accounting leaks

### Diagnosis

The operator set `ordinary_lanes = 3`, yet concurrency peaked at **7** (Wave 1), **6** (Wave 2, all launched in the same second `16:10:52`), and **9** (Wave 3, including **7 simultaneous `agy-designer` runs** at 21:25:34). Four code defects combined:

1. **Running `conflict-answer@v1` items disappear from lane accounting on the next pass.** Items in `conflict-answer@v1` remain in `items.state = 'blocked'`. On every pass (and inside `applyPlanRecorded` in [`pass.go`](../../tools/tillr-drain/drain/pass.go)), `CollectActiveAgentPools` and `CollectActiveExpressAgents` in [`running_agents.go`](../../tools/tillr-drain/internal/planner/running_agents.go) query `ReadBlockedOrSettledItemIDs` (`state IN ('blocked', 'closed', 'landed', 'resolved-elsewhere')`) and **skip** every matching lane and pending work entry. Because `applyReadyPlan` immediately re-enters the next pass when `timing.Applied > 0`, Pass 2 sees `len(ordinary) == 0` for the just-claimed `conflict-answer@v1` runs and dispatches more runs until every `blocked` conflict plus 3 ordinary/express items are in flight together.
2. **`ordinary_lanes` and `[lanes] express` stack independently (`3 + 3 = 6`).** `CollectActiveAgentPools` excludes express items while `CollectActiveExpressAgents` tracks them separately, and `applyPlanRecorded` ([`pass.go`](../../tools/tillr-drain/drain/pass.go)) has no atomic claim-time re-check for `ExpressLimit`.
3. **No global, per-backend, or per-seat concurrency cap is enforced.** `runtimeconfig.BackendCaps`, `SeatCaps`, and `WorkCaps` exist in [`runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go) and CLI output, but are **never read or enforced anywhere in `tools/tillr-drain`**. Meanwhile, `postgatereview.RunReaders` ([`runner.go`](../../tools/tillr-drain/internal/postgatereview/runner.go)), `dispatchAlertTriage` ([`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go)), comment desks (`desk-*`), and mechanic runs all bypass `ordinary_lanes`.
4. **Thundering herd on backend reopen.** When a closed backend reopens, `runPasses` ([`loop.go`](../../tools/tillr-drain/drain/loop.go)) has no stagger or per-pass dispatch limit (`Pass.MaxDispatches` is test-only), launching every eligible item in milliseconds.

### Proposed shape

- **Count active runs by live lease, never by `items.state != 'blocked'`.** Remove `'blocked'` from the exclusion in `CollectActiveAgentPools` and `CollectActiveExpressAgents` (an active lease or running `node_run` on a `blocked` item is a live agent and must hold a slot). Add an atomic claim-time check for `ExpressLimit` in `applyPlanRecorded`.
- **Wire global and per-backend/per-seat caps.** Enforce `BackendCaps` and `SeatCaps` (already declared in [`runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go)) at both planning time and claim time across *all* dispatch paths — ordinary, express, `conflict-design`, `rewrite-call-design`, `postgatereview`, `triage`, and `desk-*` (see [OQ-QB3](#OQ-QB3)).
- **Reopen ramp-up.** After a backend reopens from closure, cap dispatches to 1 probe/canary run (or a short stagger interval) before admitting the full concurrency limit, so a freshly reopened quota window is not wiped in 18 minutes.

---

## 5. Layer 3 — Expensive `design` escalations and unbounded single runs

### Diagnosis

Two layers drove raw token volume: unnecessary escalations onto the `design` seat (`agy-designer`, 25.0M recorded tokens + 8 killed/open runs) and unbounded single-run agentic loops (5M–15M tokens in one invocation).

#### Unnecessary `design`-seat escalations

| Escalation path | Runs | Recorded tokens | What actually triggered it |
|---|---:|---:|---|
| `rewrite-call-design` | 8 | 19,838,217 | 79% of all `design` spend. Two items (`67213ba7f4`, `a1b7a1a21d` = 8.04M tok) escalated solely for `F7` because tillr's own alert-filing boilerplate emits `tillr watch investigate` without `--store` (violating `deny-list.json`). Another (`4beed83b59` = 4.06M tok) escalated solely for `F6` because a criterion joined a regression test with `just pack-sync` (already enforced mechanically by the gate). |
| `conflict-design` (`conflict-answer@v1`) | 15 | 4,993,035 | 4.78M tok spent proving generated `slow-check-github.com-mschulkind-oss-tillr-drain-drain` was impossible to satisfy or amend (`item.RecordAmendment` and `item.FileSplit` reject generated items without `request_words`). |
| Principle-Zero promotion (`single-worker@v1/work`) | 5 | 171,969 (+2 open) | `ClassifyCategory` ([`category.go`](../../tools/tillr-item/itemmeta/category.go)) recognizes only a narrow prefix list (`fix:`, `bugfix`, `chore:`) and defaults everything else (`"Do not fail..."`, `"Use configured..."`) to `CategoryFeature`; `ShouldPromoteFeatureRequest` ([`principle_zero.go`](../../tools/tillr-item/itemmeta/principle_zero.go)) then promotes small 1–3 file fixes (`58f2d0d249`, `647a3104de`) onto `seat = "design"`. |

#### Unbounded single runs and template traps

1. **No turn, token, or wall-time budget.** [`run-agy`](../../tools/tillr-run/backends/agy/run-agy) passes no `--max-turns` and no token cap, and passes `--print-timeout` only when `TimeoutMS > 0`. Both `single-worker@v1` and `conflict-answer@v1` leave `timeout_ms` unset (`TimeoutMS == 0` = unbounded in [`exec.go`](../../tools/tillr-run/run/exec.go)), and [`main.go`](../../tools/tillr-drain/main.go) explicitly enforces no token cap. With 25–33 KB static briefs (~6.5k–8.5k tokens per turn) and local `go test` loops burning 500–825 CPU-seconds, single runs hit **8M–15.1M tokens**.
2. **`LEFT-UNDONE:` hardcoded into non-request briefs.** [`brief-template.md`](../../tools/tillr-run/backends/brief-template.md) instructs every worker to emit `LEFT-UNDONE:`, even on `intake_source = "generated"` items (`slow-check-*`). `slow-check-github.com-mschulkind-oss-tillr-drain-drain` burned **15.13M tokens** (11 min) to emit `LEFT-UNDONE`, was refused (`left-undone-not-a-request`), had its commit cleared, re-ran `build` (4.75M tok) to emit `OBSTACLE: definition`, and then burned 4.78M tok on `agy-designer`.
3. **Silent `filing-read` skip after backend failure.** `needsFilingRead` ([`split.go`](../../tools/tillr-drain/drain/split.go)) returns `false` whenever `p.Latest[row.ItemID] != ""`. When `cf954dbc1d-a1` (`filing-read`) exited 3 on quota before recording a `request_filing_reads` row, `tillr-drain` skipped `filing-read` and dumped `F7` discovery onto an 8.3M-token `build` run.

### Proposed shape

- **Stop feeding self-inflicted boilerplate and mechanical rewrites to `design`.** Fix the alert-filing template so it never emits `tillr watch investigate` without `--store` (or omits forbidden commands), route pure `F6` criterion-splitting / `F7` boilerplate rewrites to a cheaper seat (or deterministic pre-check) instead of `design`, and never dispatch `conflict-design` on generated items that cannot be amended or split (see [OQ-QB4](#OQ-QB4)).
- **Fix `ClassifyCategory` so unrecognized bugfixes do not default to `CategoryFeature`.** Require positive feature evidence (or explicit `--category feature`) before `ShouldPromoteFeatureRequest` promotes a request to `seat = "design"`; default unknown/imperative titles to `build`-tier work.
- **Condition `LEFT-UNDONE:` on request eligibility and fix `needsFilingRead`.** Render the `LEFT-UNDONE:` instructions in [`brief-template.md`](../../tools/tillr-run/backends/brief-template.md) only when `HasRequestWords` is true, and have `needsFilingRead` check for a recorded `request_filing_reads` row rather than `p.Latest != ""`.
- **Enforce per-run wall/turn/token ceilings.** Set default `timeout_ms` on workflow nodes (and pass turn/token ceilings where the adapter supports them) so a single runaway loop cannot consume 15M tokens unchallenged (see [OQ-QB5](#OQ-QB5)).

---

## 6. Layer 4 — Retry churn and buffered-stream silence

### Diagnosis

1. **Unbounded retry churn (`item-request-13b9bbde38`: 13 runs, 23.93M tokens, still `blocked`).** [`returned.go`](../../tools/tillr-drain/drain/returned.go) and [`repeated_ending.go`](../../tools/tillr-drain/drain/repeated_ending.go) impose no retry or spend cap, relying solely on identical `endingKey` repeats. Three defects broke repeat detection:
   - `trunkAlreadyRed` / `settleTrunkAlreadyRed` ([`trunk.go`](../../tools/tillr-drain/drain/trunk.go)) refused to acquit a red base replay (`go-affected`, `go-test-tillr-run`) because `gate.FailingChecks` also included `gate:tillr-gate` (timed out at 1,810s vs 1,800s budget), forcing `RefusalGate` instead of a trunk-red hold.
   - `triage.RouteObstacle` ([`obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go)) returned `RefusalNoOp` with `key == ""`, causing `Loop.endingEvidence` ([`returned.go`](../../tools/tillr-drain/drain/returned.go)) to hash only the empty uncommitted worktree rather than the refusal detail.
   - Because `RefusalNoOp` is absent from `gateBuildReturn`/`verifyBuildReturn` and `agy` declares `cannot-resume`, `a6-n2` reset the workflow all the way back to node 0 (`classify`, `a7-n1`) and re-ran `build` (`a7-n2`, 3.43M tok), whose gate digest differed slightly from `a5-n2` and defeated `RepeatedEnding`.
2. **Buffered `agy` stdout triggers false `stream-silence` kills.** [`run-agy`](../../tools/tillr-run/backends/agy/run-agy) runs `agy --output-format json`, which buffers the entire JSON envelope until exit (`run.log` stays 0 bytes for the whole run). `tillr-run`'s silence watchdog ([`silence.go`](../../tools/tillr-run/run/silence.go), `DefaultSilenceTimeout = 15 * time.Minute`, driven by `settledMonitor.observe` in [`settled.go`](../../tools/tillr-run/run/settled.go)) watches **only** bytes appended to `run.log`, ignoring commits, `run.progress`, and CPU. As a result, `item-request-4beed83b59` was killed at 910s, resumed, committed work at 11:56:24, emitted 7 `run.progress` events, and was killed **again** at 977s (`16.3 min`) with `0` tokens recorded and its work discarded.
3. **Container relaunch lease-reclaim waste.** The 10:50:32 `lease-reclaimed` event (4 runs killed 3–4.5 min in) was caused by an operator `tillr-drain keep --profile agy` relaunch across PID namespaces (`ReapDeadLoopRuns` in [`orphan.go`](../../tools/tillr-drain/internal/procguard/orphan.go)), not by `seat_profile` reload itself; because `agy` is `cannot-resume`, all 4 restarted from scratch.

### Proposed shape

- **Per-item retry and spend circuit breaker.** Keep identical-repeat detection as the fast path, and add a hard ceiling on total build/design attempts (or cumulative tokens) per item generation before escalating to `whale` / `owner` (see [OQ-QB5](#OQ-QB5)).
- **Fix `trunkAlreadyRed` acquittal and `RefusalNoOp` evidence hashing.** When a base replay confirms red checks, do not let an accompanying `gate:tillr-gate` budget timeout prevent acquittal; hash the refusal detail (not only an empty worktree) on `RefusalNoOp`; and do not reset a `RefusalNoOp` return back to `classify`.
- **Make the silence watchdog dialect-aware.** For single-envelope buffered backends (`agy`), either drive liveness from process activity (`run.progress`, new commits, `/proc` CPU delta) or disable byte-stream silence and rely on the explicit per-run wall timeout from [§5](#5-layer-3--expensive-design-escalations-and-unbounded-single-runs).

---

## 7. Deferred scope — `agy` quota detection and window pausing

*(Issue 5 — explicitly sequenced **after** Issues 1–4 land and are verified.)*

### Diagnosis

In the 2026-12-07 store, `backend_quota`, `quota_pauses`, and `backend_windows` all have **0 rows** despite 31 runs failing with `"Individual quota reached. Please upgrade your subscription to increase your limits. Resets in XhYmZs."`:

1. `AgyDialect` ([`dialects.go`](../../tools/tillr-run/extract/dialects.go)) parses `usage`, `response`, `denied_actions`, and `conversation_id`, but never inspects `envelope["status"]` or `envelope["error"]` and never populates `DialectResult.Window`.
2. `ClassifyAttempt` ([`failover.go`](../../tools/tillr-drain/internal/policy/failover.go)) maps exit code `3` with no footer to `AttemptInfrastructure`; `RefusedWindow` ([`quota_window.go`](../../tools/tillr-drain/internal/policy/quota_window.go)) rejects the `"unknown"` report header; so `ClassifyUnsavedBackendOutcomes` ([`backend_outcomes.go`](../../tools/tillr-drain/internal/planner/backend_outcomes.go)) records `closes = 1` without opening a timed window in `backend_windows` or pausing peer runs in `quota_pauses`.

### Why this is deferred

Unlike Issues 1–4, this gap caused minimal direct token burn (quick exit-3 refusals consumed `<0.4M` tokens total, though two already-running jobs lost uncommitted work when quota ran out mid-run). Once Issues 1–4 are working, we will land `AgyDialect` quota-error / reset-duration parsing locally in the limited work queue so `tillr-drain` records `backend_windows` and pauses peers cleanly instead of firing doomed retries.

---

## 8. Non-goals, risks, and sequencing

### Non-goals

- Implementing any code changes in this document's commit (this doc hands Issues 1–4 to an external planner/implementer via the top of [`docs/tillr/roadmap.md`](../tillr/roadmap.md)).
- Changing `agy` CLI flags or subscription quota tiers outside tillr.
- Redesigning `tillr-watch` alert rules themselves (only how their filings enter `tillr-drain`'s scope and templates).

### Risks

| Risk | Mitigation |
|---|---|
| Tightening `dispatch_intake_sources` stalls genuine trunk-red recovery when a safety repair is needed | Keep an explicit operator flag or scope value (`safety-repair`) so trunk fixers can be admitted deliberately without leaking `heavy-repair-*` or `slow-check-*` silently. |
| Counting `blocked` conflict runs against `ordinary_lanes` slows conflict turnaround when lanes are full | Pair the accounting fix with explicit `BackendCaps` / `SeatCaps` so `design` concurrency is bounded directly rather than leaking unboundedly. |
| Adding per-run timeouts/budgets aborts legitimate large refactors | Make ceilings configurable per workflow node with generous defaults, and preserve uncommitted work on budget exit so retries do not start from zero. |

### Sequencing (what to build, in order)

1. **Issue 1 ([§3](#3-layer-1--intake-scope-leaks-and-auto-filed-self-work))** — close every `dispatch_intake_sources` bypass and separate alert/triage filings from human `request` items so scoped drains actually stay scoped.
2. **Issue 2 ([§4](#4-layer-2--concurrency-explosion-and-lane-accounting-leaks))** — fix `ReadBlockedOrSettledItemIDs` hiding active `conflict-answer@v1` runs, wire `BackendCaps`/`SeatCaps` and atomic express checks, and add backend-reopen ramp-up.
3. **Issue 3 ([§5](#5-layer-3--expensive-design-escalations-and-unbounded-single-runs))** — eliminate unnecessary `design` escalations (`F6`/`F7` boilerplate, `ClassifyCategory` fallback, generated-item conflicts), remove `LEFT-UNDONE:` from non-request briefs, fix `needsFilingRead`, and add per-run ceilings.
4. **Issue 4 ([§6](#6-layer-4--retry-churn-and-buffered-stream-silence))** — add per-item attempt/spend circuit breakers, fix `trunkAlreadyRed` / `RefusalNoOp`, and fix the silence watchdog for buffered-envelope backends.
5. **Issue 5 ([§7](#7-deferred-scope--agy-quota-detection-and-window-pausing))** — held locally until Issues 1–4 are landed and verified.

---

## 9. Open questions

1. 💬 **OQ-QB1: Should auto-filed alert and triage items use a distinct `intake_source` instead of `"request"`?**

   Today `tillr-alert-route` and `tillr-triage` file items as `intake_source = "request"`, so narrowing `dispatch_intake_sources` to `"request"` still spent 38.2M tokens on alert investigations and triage failures. Options: (A) add an `alert-triage` intake source so `"request"` means human/whale requests only; (B) keep `"request"` and add a second `filed_by` filter.

   <!-- vantage: question id=OQ-QB1 leaning="Option A — add a dedicated alert-triage intake source so dispatch_intake_sources stays one clean axis and human requests never mix with auto-filed alert work." -->

   _Leaning:_ Option A — add a dedicated `alert-triage` intake source so `dispatch_intake_sources` stays one clean axis and human requests never mix with auto-filed alert work.

   **Answer:**
   > _(empty — fill in when decided)_

2. 💬 **OQ-QB2: When `dispatch_intake_sources` is restricted, should `heavy-repair-*` and `alrt-*` triage pause by default?**

   Today both bypass `dispatch_intake_sources` unconditionally (`isSafetyRepairItem` admits `heavy-repair-*`; `dispatchAlertTriage` never checks scope). Options: (A) pause both when a scope filter is active unless explicitly included in `dispatch_intake_sources`; (B) keep `trunk-fixer` exempt for red-trunk recovery, but pause `heavy-repair-*` and `alrt-*` triage.

   <!-- vantage: question id=OQ-QB2 leaning="Option B — keep genuine trunk-fixer items exempt only when trunk is red, and gate heavy-repair-* and alrt-* triage behind dispatch_intake_sources." -->

   _Leaning:_ Option B — keep genuine `trunk-fixer` items exempt only when trunk is red, and gate `heavy-repair-*` and `alrt-*` triage behind `dispatch_intake_sources`.

   **Answer:**
   > _(empty — fill in when decided)_

3. 💬 **OQ-QB3: Should `ordinary_lanes` be a hard global ceiling (with `express` borrowing from it) or should `BackendCaps` / `SeatCaps` be the global ceiling?**

   Today `ordinary_lanes = 3` and `[lanes] express = 3` stack to 6, and `postgatereview` / `triage` / `conflict-design` stack higher still (peaking at 9). Options: (A) enforce both: wire `BackendCaps` / `SeatCaps` across every dispatch path AND make `ordinary_lanes + express` bounded by an explicit global cap; (B) make `express` preempt/share `ordinary_lanes` instead of adding extra slots.

   <!-- vantage: question id=OQ-QB3 leaning="Option A — wire BackendCaps/SeatCaps across every dispatch path (including conflict-design, postgatereview, and triage) and add an explicit global active-agent ceiling." -->

   _Leaning:_ Option A — wire `BackendCaps`/`SeatCaps` across every dispatch path (including `conflict-design`, `postgatereview`, and `triage`) and add an explicit global active-agent ceiling.

   **Answer:**
   > _(empty — fill in when decided)_

4. 💬 **OQ-QB4: Which `rewrite-call` findings should still escalate to `design` vs. be handled on a cheaper seat or deterministically?**

   In the incident, 12.1M of 19.8M `rewrite-call-design` tokens were spent on mechanical `F6` (split criterion) and `F7` (boilerplate command violating deny-list) rewrites with no `docs/design/` changes. Options: (A) route `F6`/`F7`/`F3` request-wording rewrites to `plan` or `build` and reserve `design` for architectural conflicts or `docs/design/` edits; (B) keep `design` only when `filing-read` flags an architectural contradiction, and fail-fast on deny-list boilerplate at filing time.

   <!-- vantage: question id=OQ-QB4 leaning="Option A combined with filing-time boilerplate validation — reserve design for genuine architectural conflicts and let plan/build handle mechanical criterion rewrites." -->

   _Leaning:_ Option A combined with filing-time boilerplate validation — reserve `design` for genuine architectural conflicts and let `plan`/`build` handle mechanical criterion rewrites.

   **Answer:**
   > _(empty — fill in when decided)_

5. 💬 **OQ-QB5: What default per-run wall timeout and per-item attempt/token circuit breaker should ship?**

   Today workflow nodes have no `timeout_ms` and items have no attempt or token cap, letting single runs hit 15.1M tokens and single items loop 13 times (23.9M tokens). Options: (A) default 15-minute wall timeout per `build`/`design` node (with buffered-dialect liveness replacing byte-stream silence) and a per-item circuit breaker of 4 failed attempts or 15M cumulative tokens escalating to `whale`; (B) attempt cap only (no token cap) plus a 20-minute wall timeout.

   <!-- vantage: question id=OQ-QB5 leaning="Option A — a 15-minute default node wall timeout (with buffered-dialect liveness) plus a per-item circuit breaker of 4 failed attempts or 15M cumulative tokens escalating to whale." -->

   _Leaning:_ Option A — a 15-minute default node wall timeout (with buffered-dialect liveness) plus a per-item circuit breaker of 4 failed attempts or 15M cumulative tokens escalating to `whale`.

   **Answer:**
   > _(empty — fill in when decided)_
