---
title: "Why a scoped drain burned two five-hour quotas, and the four controls that stop it"
status: accepted
stage: BUILT
updated: 2026-12-25
tags: [design, drain, quota, concurrency, intake, designer, agy]
summary: "Built post-incident controls for the 124.1M-token drain burn: scope and intake accounting, live-lease concurrency caps, bounded design admission and run ceilings, retry/liveness guards, and agy quota-window detection."
next: "Maintain the shipped controls and reconcile any later owner ruling before changing their ceilings or admission boundaries."
vantage:
  status-chip: true
---

# Why a scoped drain burned two five-hour quotas, and the four controls that stop it

**Status:** 2026-12-22. Controls 1 through 4 and the formerly deferred `agy` quota-window control are built on `HEAD`. Incident counts were verified against the 2026-12-07 drain store (115 runs, 124.1M recorded tokens, 3 landings); the original diagnosis was checked at commit `4b411e36`, and the shipped controls were reconciled against current `HEAD` below.

> **In short.** The incident happened because four generic boundaries leaked: continuations and system-filed work bypassed scope filters, active conflict runs vanished from lane counts, routine wording fixes escalated to unbounded design sessions, and failed retries looped without a circuit breaker. The shipped controls close those boundaries for every metered backend; `agy` reset-window parsing is now shipped too.

**Why it matters.** Only 3.7% of recorded tokens (4.65M) went to owner-filed requests, while 59.3% (73.6M) went to auto-generated self-work and 84% produced zero landings.

**The shape.** Four independent controls: one scope gate across every dispatch path, truthful concurrency accounting by live run lease, strict design-seat admission with per-run ceilings, and a per-item retry and liveness guard.

**Cost.** Adds explicit admission and budget refusals where the drain currently retries or escalates silently, introduces a separate intake source for alert and triage filings, and stops unrecognized request titles from defaulting to feature design.

**Start at:** [Section 2](#2-measured-incident-evidence-2026-12-07) for the measured burn, then [Sections 3 through 6](#3-control-1-one-scope-gate-and-separate-system-filings) for the four controls.

**Needs your ruling:** None. All five questions ([`OQ-QB1`](#OQ-QB1) through [`OQ-QB5`](#OQ-QB5)) were settled by the owner on 2026-12-07 in the [Decision Ledger](#decision-ledger).

**Reads with:** [Companion implementation plan](./drain-quota-burn-and-scope-controls-plan.md) (retired provenance for Controls 1 through 4, tasks `qb1` through `qb8`), [the roadmap](../roadmap.md) (sequencing and remaining follow-ons), and [landing principles](./landing-principles.md) (settled drain and gate invariants).

---

## 1. Verdict and governing principles

Missing quota detection for the `agy` backend did not cause the two five-hour quota wipes on 2026-12-07. When quota ran out, the backend exited quickly with code 3 and spent less than 0.4M tokens across 31 refusals ([Section 7](#7-built-agy-quota-detection-and-window-pausing)). The actual burn came from four generic defects in how tillr scopes work, counts active agents, escalates to expensive seats, and bounds retries. Any metered backend hits the same burn under the same conditions.

Four rules govern the redesign:

1. **Every dispatch obeys the active scope filter.** When an operator restricts which intake sources (the origin labels recording how an item entered the queue, such as human request or generated slow-check) may run, no continuation, conflict answer, alert triage run, or system-filed item may bypass that filter.
2. **Every running agent holds a counted slot.** A live worker process occupies a concurrency slot regardless of the item's queue state (for example, `blocked` during conflict resolution).
3. **Expensive seats require an architectural reason, and every run has a ceiling.** Mechanical filing defects, boilerplate errors, and small bugfixes never escalate to the design seat (the high-reasoning model tier reserved for architecture and open decisions), and no agent runs without a bounded wall time, turn limit, or token budget.
4. **Retries and watchdogs fail closed without discarding finished work.** Repeated or unacquirable failures trip a circuit breaker instead of looping, and liveness checks match how the backend emits output.

---

## 2. Measured incident evidence (2026-12-07)

All figures come from the 2026-12-07 drain store and per-run logs. Times are in EST.

### Wave timeline

| Wave (EST) | Runs | Recorded tokens | Killed or open (`0` tokens) | Peak live agents | Outcome |
|---|---:|---:|---:|---:|---|
| Wave 1 (10:36 to 12:22) | 75 | 88,463,263 | 5 killed | 7 (at 12:09) | Hit five-hour quota limit at 12:09 (2h 22m reset) |
| Wave 2 (16:10 to 16:34) | 27 | 31,658,396 | 0 | 6 (at 16:10:52) | Wiped a fresh five-hour quota in 18 minutes (4h 40m reset at 16:28) |
| Wave 3 (21:25 to 21:31) | 13 | 4,005,667 | 9 open | 9 (at 21:25:34) | Launched 7 design runs and 2 build runs together before stopping |
| **Total** | **115** | **124,127,326** | **14 unrecorded** | **9** | **3 landings (~20.0M tokens); 84% of tokens landed nothing** |

Across all `agy` logs, the 124.1M recorded tokens break down into 7.76M uncached input tokens, 735K output tokens, 465K thinking tokens, and 112.1M cache-read tokens (95% to 97% cache reads inside long multi-turn loops).

### Spend by item origin

Here **the whale** (a coined term in tillr for the coordinating AI session that operates the drain on the owner's behalf; see [Authority, not approval - Terms](../reference/authority-not-approval.md#terms)) is counted separately from the human owner.

| Origin | Items | Runs | Recorded tokens | Share | Landed |
|---|---:|---:|---:|---:|---|
| Owner-filed requests | 4 | 23 | 4,649,524 | 3.7% | 0 (1 closed, 3 in queue) |
| [Whale](../reference/authority-not-approval.md#terms)-filed requests | 6 | 37 | 45,890,433 | 37.0% | 2 (2 blocked, 2 in queue) |
| Alert triage and alert-filed defects | 14 | 32 | 39,705,128 | 32.0% | 1 (4 in queue) |
| Generated slow-check and heavy-repair items | 5 | 23 | 33,882,241 | 27.3% | 0 (4 blocked, 1 in queue) |

Auto-generated self-work consumed 59.3% of all recorded tokens (73.6M).

### Spend by backend and seat

| Backend | Tier | Seats served | Runs (ok / exit 3 / open) | Recorded tokens |
|---|---|---|---:|---:|
| `agy-build` | build | `build`, `scout`, `classify`, `triage` | 73 (57 / 11 / 2) | 93,544,033 |
| `agy-designer` | design | `design` | 28 (5 / 15 / 7) | 25,003,221 |
| `agy` | review | `review`, `compliance` | 14 (9 / 4 / 0) | 5,580,072 |

---

## 3. Control 1: One scope gate and separate system filings

### What failed

At 10:33 AM EST, the operator started the drain with all six intake sources enabled (`request`, `idea`, `comment`, `doc-triage`, `split`, `generated`). At 11:53 AM EST, the operator narrowed the active scope to exclude `split` and `generated`. Auto-generated work kept running for hours through four leaks:

1. **Continuations and conflict steps skipped the scope check.** The planner checked the scope filter only after conflict resolution, rewrite calls, split calls, repeated-failure checks, filing reads, and next-workflow-node continuations had already claimed work. As a result, a generated slow-check item kept launching design conflict runs at 12:09 PM, 4:25 PM, 4:29 PM, 4:30 PM, and 9:25 PM EST, hours after `generated` was turned off.
2. **Heavy-repair items bypassed the scope filter unconditionally.** Best-effort heavy-proof repairs left their intake source empty, and the planner seeded every safety-repair item into the admitted set before checking the scope filter. Three heavy-repair items spent 5.1M tokens and landed nothing.
3. **System-filed alert and triage items looked like human requests.** Alert routing, alert triage, outside-work triage, and routine hold defects all filed items with no intake source, which defaulted to `request`. Four alert-filed items (`346383b080` at 14.1M tokens, `cf954dbc1d` at 10.1M tokens, `67213ba7f4` at 8.9M tokens, and `a1b7a1a21d` at 4.5M tokens) therefore passed a `request`-only filter.
4. **Alert triage never read the scope filter.** Alert triage dispatched on its own two-slot pool regardless of scope and filed up to 10 new `request` items per pass.

### Target behavior

- **Pure scope decision before every dispatch.** The planner evaluates the scope filter before any item-level decision: fresh starts, next workflow nodes, conflict resolution, rewrite calls, split calls, filing reads, and repeated-failure retries. When the filter is empty or unset, all intake sources are admitted. When the filter is set and an item's intake source is not in the list, the planner records a scope-paused hold reason and starts no new run on any seat.
- **In-flight runs finish and park.** Tightening the scope filter never kills an already-running process. When that run finishes, any follow-on step for the same item checks the scope filter and parks until the scope includes its source again.
- **System-filed items carry their own `alert-triage` intake source ([`OQ-QB1`](#OQ-QB1)).** Alert routing, alert triage, outside-work triage, and routine hold defects stamp `intake_source = "alert-triage"` rather than `"request"`, so `"request"` means human and whale requests only.
- **Pause `heavy-repair-*` and `alrt-*` triage by default when scoped, with manual per-item unpause ([`OQ-QB2`](#OQ-QB2)).** Whenever `dispatch_intake_sources` is restricted, both `heavy-repair-*` items and `alrt-*` triage pause by default unless their source is explicitly included. An operator or agent may manually unpause an individual paused item (or individual triage run) without widening the drain's global `dispatch_intake_sources` filter.
- **Existing store rows on ship day.** Existing items with `intake_source = "request"` keep their stored source; existing `heavy-repair-*` items with an empty intake source are treated as `generated` and pause under a restricted scope unless manually unpaused.
- **Forbidden behavior.** No dispatch path may silently default a system-filed item to `request` or exempt a generated item from an active scope filter.
- **Observable done state.** When an operator restricts the scope to `request`, `tillr-drain why` reports every excluded item as held by scope, zero generated or alert-triage runs start after the change, and newly filed alert defects display their dedicated intake source.

---

## 4. Control 2: Truthful concurrency accounting and reopen ramp-up

### What failed

The operator set the ordinary lane limit to 3. Live agent concurrency still peaked at 7 in Wave 1, 6 in Wave 2 (all launched in the same second, 4:10:52 PM EST), and 9 in Wave 3 (including 7 simultaneous `agy-designer` runs at 9:25:34 PM EST). Four defects stacked together:

1. **Active conflict runs disappeared from lane counts.** Items running conflict resolution stay in `blocked` state. On every pass, the lane counter skipped items whose state was `blocked`, `closed`, `landed`, or `resolved-elsewhere`. Because the loop immediately ran another pass after dispatching a conflict run, the next pass saw zero occupied slots for those live conflict processes and launched more work until every blocked conflict and 3 ordinary or express items ran at once.
2. **Ordinary and express caps stacked without an atomic check.** Ordinary lanes (3) and express lanes (3) counted separately, and the claim step did not re-check the express limit atomically before starting a run.
3. **Global, per-backend, and per-seat caps were declared but never enforced.** Runtime configuration already defines per-backend, per-seat, and per-work-class caps, yet no dispatch path read them. Post-gate review readers, alert triage, comment desks, and mechanic runs all bypassed the ordinary lane count.
4. **Reopened backends triggered a thundering herd.** When a closed backend reopened, the loop had no stagger or probe gate, so it launched every eligible item in milliseconds and wiped a fresh five-hour quota in 18 minutes.

### Target behavior

- **Count active agents by live lease, never by item state.** Any live run lease or active node run occupies a concurrency slot even when its item is `blocked`. Counting separates the pure occupancy snapshot (all active leases grouped by pool, backend, and seat) from the claim shell, which re-checks limits atomically inside the claim transaction.
- **Normal lanes plus configurable bonus express capacity, bounded by per-backend and per-seat caps ([`OQ-QB3`](#OQ-QB3)).** Do not impose an over-constrained global cap that forces `ordinary_lanes` and `express` to compete for one shared pool. Keep normal work governed by `ordinary_lanes` with extra bonus capacity on top for `express` work, where express capacity is configurable as a ratio of `ordinary_lanes`, a fixed count, or a floor (defaulting to a ratio with a floor of 1 so operators do not have to recalculate express slots manually when scaling `ordinary_lanes`). Across every dispatch path, including ordinary work, express work, conflict resolution, rewrite calls, post-gate review readers, alert triage, comment desks, and mechanic runs, enforce `BackendCaps` and `SeatCaps` at both planning time and atomic claim time. When a backend or seat cap is `0` or unset, that cap imposes no ceiling beyond the pool's own limit.
- **Staged ramp-up after backend closure.** When a backend reopens after a quota or infrastructure closure, the loop admits at most 1 probe run for that backend until that probe exits cleanly (or for a default 60-second cool-in window if the probe is still running and healthy), before opening the remaining capacity.
- **Existing leases on ship day.** Active leases already in the store when the loop restarts are counted immediately on the first pass.
- **Forbidden behavior.** The loop must never launch more simultaneous processes on a backend than its configured cap, and must never drop a live process from concurrency counts because its item is `blocked`.
- **Observable done state.** With `ordinary_lanes = 3` and a backend or global cap set, active process counts never exceed the configured cap across all seats, `tillr-drain why` names the specific cap holding waiting items, and reopening a closed backend dispatches 1 probe run before scaling up.

---

## 5. Control 3: Strict design-seat admission and per-run ceilings

### What failed

Unnecessary escalations onto the design seat spent 25.0M recorded tokens (plus 8 killed or open runs), and individual agent runs with no ceiling spent up to 15.1M tokens in one invocation:

| Escalation path | Runs | Recorded tokens | Root cause |
|---|---:|---:|---|
| Rewrite-call design escalations | 8 | 19,838,217 | 79% of all design spend. Two alert-filed items (`67213ba7f4` and `a1b7a1a21d`, 8.04M tokens combined) escalated because tillr's own alert template emitted a forbidden command without `--store`. A third item (`4beed83b59`, 4.06M tokens) escalated only to split a compound criterion that the gate already checks. |
| Conflict resolution on generated items | 15 | 4,993,035 | Spent 4.78M tokens proving that a generated slow-check item could not be amended or split because generated items have no request-word record. |
| Misclassified small bugfixes | 5 | 171,969 (+2 open) | Category classification recognized only a narrow prefix list (`fix:`, `bugfix`, `chore:`) and defaulted every other title (such as *"Do not fail..."* or *"Use configured..."*) to feature work, promoting 1-to-3-file fixes (`58f2d0d249` and `647a3104de`) onto the design seat. |

Three execution traps compounded the spend:

1. **Unbounded single runs.** Neither the standard build workflow nor the conflict-answer workflow set a wall timeout, and the drain imposed no turn or token ceiling. Paired with 25 KB to 33 KB static briefs and local test loops taking 500 to 825 CPU-seconds, single runs reached 8M to 15.1M tokens.
2. **Invalid `LEFT-UNDONE:` prompt on generated items.** The worker brief told every worker to emit `LEFT-UNDONE:` for remaining work, even on generated items where the drain refuses `LEFT-UNDONE:`. One slow-check item spent 15.13M tokens to emit `LEFT-UNDONE:`, had its commit wiped, spent 4.75M more tokens to report a definition obstacle, and then spent 4.78M tokens on the design seat.
3. **Silent filing-read skip after backend failure.** When a filing-read run exited with code 3 on quota before recording a result, the drain saw a prior run ID and skipped filing-read, pushing boilerplate discovery onto an 8.3M-token build run.

### Target behavior

- **Clean filing templates and bounded escalation ([`OQ-QB4`](#OQ-QB4)).** System alert templates never emit commands forbidden by the deny list, and filing-time validation rejects deny-list boilerplate immediately instead of letting it reach an agent. Generated items that cannot be amended or split never dispatch to design conflict resolution; instead, they surface a structured hold for the whale or owner. Mechanical request-wording rewrites from [the request-flaw catalog](../reference/tillr-request-amendment.md#21-the-flaw-catalog-f1f7) (`F3`, a statement the tree contradicts; `F6`, a criterion joining multiple testable clauses; and `F7`, a request against a recorded ruling, design decision, or deny list) route to `plan` or `build`, reserving `design` for genuine architectural conflicts or `docs/design/` edits.
- **Conservative feature promotion.** Request category classification requires positive feature signals (or an explicit feature category flag) before promoting a request onto the design seat. Unrecognized imperative bugfix titles default to build-tier work.
- **Conditional `LEFT-UNDONE:` and truthful filing-read checks.** The worker brief renders `LEFT-UNDONE:` instructions only for items that carry request words and can legally accept partial-completion records. The filing-read gate checks whether a completed filing-read record exists, not merely whether any earlier run attempt exists.
- **Default per-run ceilings ([`OQ-QB5`](#OQ-QB5), amended 2026-12-18).** Every build, design, and evaluation workflow node has a finite configurable wall timeout; the shipped worker default is 45 minutes (2,700,000 ms), not the original 15 minutes, under the later [no-arbitrary-short-timeouts ruling](../reference/operating-rulings.md#04-no-arbitrary-short-timeouts). Classify keeps a 15-minute default, and adapters may receive turn or token ceilings. When a run hits its ceiling, the runner stops the process cleanly, preserves any committed work on the lane branch, records a structured timeout or budget-exhausted outcome, and lets the retry circuit breaker decide the next step.
- **Forbidden behavior.** Never promote an unrecognized short bugfix to `design` by default, never tell a generated-item worker to emit `LEFT-UNDONE:`, and never skip filing-read after a failed attempt that recorded no result.
- **Observable done state.** Small imperative bugfixes classify onto `build`, generated-item briefs omit `LEFT-UNDONE:`, failed filing-read runs retry filing-read rather than leaking into `build`, and any runaway run stops at its configured ceiling with a recorded budget outcome.

---

## 6. Control 4: Per-item retry circuit breaker and dialect-aware liveness

### What failed

1. **Unbounded retry churn.** One item (`13b9bbde38`) ran 13 times, burned 23.93M tokens, and still ended blocked. The drain had no per-item attempt or token ceiling and relied solely on identical-ending detection, which broke in three ways: a gate budget timeout (`gate:tillr-gate` at 1,810 seconds vs. a 1,800-second budget) blocked trunk-already-red acquittal even though base replay confirmed the red checks; a no-op refusal hashed only the empty worktree instead of the refusal detail; and a non-resumable no-op return reset the workflow back to `classify` and produced a slightly different gate digest that bypassed identical-ending detection.
2. **False silence kills on buffered backends.** A buffered-envelope backend (a CLI that writes one JSON object only when the entire run finishes, leaving `run.log` at 0 bytes throughout execution) triggered the 15-minute byte-stream silence watchdog even while the worker was actively making commits and emitting progress events. One item (`4beed83b59`) was killed at 910 seconds, resumed, committed work, emitted 7 progress events, and was killed again at 977 seconds with `0` tokens recorded and its work discarded.
3. **Cross-namespace restart waste.** Relaunching [the keeper](../reference/tillr-restart.md#tillr-drain-keep-just-tillr-keep-and-just-tillr-restart) (`tillr-drain keep`, the supervisor process that keeps `tillr-drain loop` alive) across container PID namespaces triggered dead-loop reaping that killed 4 healthy runs 3 to 4.5 minutes in; because `agy` cannot resume, all 4 restarted from scratch.

### Target behavior

- **Per-item circuit breaker ([`OQ-QB5`](#OQ-QB5)).** Identical-repeat detection stays as the fast path. On top of it, a per-item circuit breaker tracks failed attempts and cumulative tokens per item generation (resetting only when the operator or whale explicitly retries or amends the item) and trips after 4 failed attempts or 15M cumulative tokens. At `retry_breaker_held`, the drain makes at most one automatic, read-only `mechanic` run per item, across all generations. Ordinary dispatch remains stopped while the mechanic triages. Its structured verdict can close the item with a commit on trunk, authorize one fresh retry with a diagnosis, ask design to amend or split the item, report a tillr bug, or escalate to `rung:whale`. A second trip always goes straight to the whale with the saved diagnosis; a missing or unusable verdict also goes to the whale. A designer's decision of 2026-12-25, not built yet, narrows the one-run limit: only a valid verdict spends it, and a run that ended without one may be repeated a limited number of times after the drain binary or the mechanic's backend changes ([`D-MC12`](./tillr-mechanic-escalation.md#D-MC12), rules in [Retry breaker triage](./tillr-mechanic-escalation.md#retry-breaker-triage)).
- **Tillr bugs.** The optional repository setting `breaker_tillr_bug_route` defaults to `"escalate-whale"` for consumer repositories. Self-hosted tillr sets it to `"file-item"` to file or join a deduplicated defect in the same store and wait on that defect.
- **Accurate trunk-red acquittal and no-op hashing.** When a base replay confirms that every failing check was already red on trunk, an accompanying gate-wrapper timeout does not block trunk-red acquittal. A no-op refusal hashes its refusal detail alongside the worktree state so repeated no-op failures trigger identical-repeat detection without resetting the workflow back to `classify`.
- **Dialect-aware liveness watchdog.** Streaming backends keep the byte-stream silence watchdog (default 15 minutes of no log output). Buffered-envelope backends disable byte-stream silence and instead check process liveness (new commits, progress events, or active CPU time) bounded by the finite per-run wall timeout from [Section 5](#5-control-3-strict-design-seat-admission-and-per-run-ceilings).
- **Forbidden behavior.** Never kill a buffered-envelope run solely because `run.log` has 0 bytes while the process is active and within its wall timeout, and never loop past the circuit-breaker ceiling without escalating.
- **Observable done state.** Repeated no-op or gate-timeout failures trip the circuit breaker and surface a clear hold in `tillr-drain why`, and buffered-envelope runs are governed by their configured finite wall timeout rather than false `stream-silence` kills.

---

## 7. Built `agy` quota detection and window pausing

Control 5 was sequenced after Controls 1 through 4. It shipped in `193e2efd` (2026-12-08) and later quota recovery hardening now records timed backend windows and pauses or resumes peers through the drain's quota state.

In the 2026-12-07 store, the quota-tracking tables (`backend_quota`, `quota_pauses`, and `backend_windows`) held zero rows even though 31 runs failed with a quota-reset message (*"Individual quota reached ... Resets in XhYmZs"*). The original `agy` parser did not inspect the error envelope or extract the reset duration, so the drain treated exit code 3 as generic infrastructure failure instead of opening a timed pause window and pausing peer runs.

The shipped parser extracts the reset duration from `agy` quota errors. The drain records the pause window, closes that backend, and resumes it through a bounded probe path instead of repeatedly launching peers into the same exhausted window.

---

## 8. Non-goals, risks, and sequencing

### Non-goals

- Changing `agy` CLI flags or external subscription quota tiers.
- Redesigning `tillr-watch` alert rules themselves (only how their filings enter drain scope and templates).
- Keeping this page as an incident record and control contract. Controls 1 through 5 are built; later implementation detail belongs in the current code, reference docs, and the retired [companion plan](./drain-quota-burn-and-scope-controls-plan.md).

### Risks and mitigations

| Risk | Mitigation |
|---|---|
| Tightening scope filters stalls urgent red-trunk recovery | Keep an explicit scope option (`safety-repair`) or red-trunk exemption ([OQ-QB2](#OQ-QB2)) so operators admit trunk fixers deliberately without leaking `heavy-repair-*` or `slow-check-*`. |
| Counting active `blocked` conflict runs against lane limits slows conflict turnaround | Enforce per-backend and per-seat caps ([OQ-QB3](#OQ-QB3)) so design concurrency is bounded directly without starving conflict resolution. |
| Per-run wall or token ceilings interrupt large legitimate refactors | Make ceilings configurable per workflow node with generous defaults, and preserve committed work on budget exit so retries do not restart from zero. |

### Sequencing

1. **Control 1 ([Section 3](#3-control-1-one-scope-gate-and-separate-system-filings)):** Close every scope-filter bypass and separate system alert/triage filings from human requests.
2. **Control 2 ([Section 4](#4-control-2-truthful-concurrency-accounting-and-reopen-ramp-up)):** Fix live-lease concurrency accounting, enforce global/backend/seat caps across every dispatch path, and add reopen ramp-up.
3. **Control 3 ([Section 5](#5-control-3-strict-design-seat-admission-and-per-run-ceilings)):** Remove self-inflicted design escalations, fix category classification and filing-read checks, gate `LEFT-UNDONE:` on request eligibility, and add per-run ceilings.
4. **Control 4 ([Section 6](#6-control-4-per-item-retry-circuit-breaker-and-dialect-aware-liveness)):** Add the per-item circuit breaker, fix trunk-red acquittal and no-op hashing, and make the liveness watchdog dialect-aware.
5. **Control 5 ([Section 7](#7-built-agy-quota-detection-and-window-pausing)):** Keep the shipped `agy` quota-error, reset-window, pause, and bounded-probe behavior aligned with backend adapters.

---

## 9. Open questions

None. All five questions ([`OQ-QB1`](#OQ-QB1) through [`OQ-QB5`](#OQ-QB5)) were settled by the owner. The 2026-12-18 owner ruling on finite worker timeouts later amended only the original 15-minute default; it did not reopen the circuit-breaker or buffered-liveness decisions.

---

## 10. Built reconciliation (2026-12-22)

The companion tasks are retired because their mechanisms are already on `HEAD`; the detailed evidence remains in [the plan](./drain-quota-burn-and-scope-controls-plan.md).

| Control / task | Shipped result |
|---|---|
| Scope and intake (`qb1`–`qb2`) | `alert-triage` is a closed intake source, system filings are stamped, restricted dispatch scopes hold follow-on work, and per-item unpause is available (`d5b5fe37`, with later scope-rule hardening). |
| Live concurrency (`qb3`, `qb3b`, `qb3c`) | Occupancy is lease-based; express bonus, backend, and seat caps are enforced through planning, atomic claim, and judge dispatch (`0b07838e`, `d0ae1709`, and follow-on continuation fixes). |
| Reopen ramp (`qb4`) | A reopened backend admits a bounded probe before full capacity (`2d552fa3`, later quota-probe recovery fixes). |
| Design admission (`qb5`–`qb6`) | Filing-time deny-list checks, cheaper rewrite routing, conservative feature classification, request-gated `LEFT-UNDONE:`, and truthful filing-read completion are shipped (`378b6576`, `27da0fb4`). |
| Run and retry bounds (`qb7`–`qb8`) | Timeout forwarding and budget outcomes, the 4-failure/15M breaker, no-op/trunk-red fixes, and buffered dialect liveness are shipped (`1324b7e7`, `4dd0bcb8`, `b8432824`). The later 45-minute worker default supersedes qb7's 15-minute worker setting (`1bd6e9d2`). |
| `agy` quota windows (Control 5) | Reset extraction and timed window state are shipped (`193e2efd`), followed by durable close/probe recovery. |

This reconciliation is current through `f2e14a62`; no original incident measurement was re-derived.

---

## Decision Ledger

| ID | Provenance & Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-QB1"></a>[`OQ-QB1`](#OQ-QB1) | **Owner ruling.** Add a dedicated `alert-triage` intake source for system-filed alert and triage items so `"request"` means human and whale requests only: *"Option A: add a dedicated alert-triage intake source so dispatch_intake_sources stays one clean axis and human requests never mix with auto-filed alert work."* | 2026-12-07 | [Section 3](#3-control-1-one-scope-gate-and-separate-system-filings) | Yes (`qb1`) |
| <a id="OQ-QB2"></a>[`OQ-QB2`](#OQ-QB2) | **Owner ruling.** Pause both `heavy-repair-*` and `alrt-*` triage by default when `dispatch_intake_sources` is restricted, while allowing an operator or agent to manually unpause individual items or runs: *"A by default, but allow individually unpausign those manually (by agent)"* | 2026-12-07 | [Section 3](#3-control-1-one-scope-gate-and-separate-system-filings) | Yes (`qb2`) |
| <a id="OQ-QB3"></a>[`OQ-QB3`](#OQ-QB3) | **Owner ruling.** Do not impose an over-constrained global cap merging ordinary and express work; keep normal `ordinary_lanes` work plus extra bonus capacity on top for `express` (configurable as a ratio, fixed count, or floor) while enforcing `BackendCaps` and `SeatCaps` and live-lease accounting everywhere: *"Having an overall limit seems over constrained. I like to think of it as like the normal work and then the extra capacity bonus on top. For Express work, although I guess. it's annoying and we can give either percent or. a fixed number, some sort of function, I guess, leave it to be configurable either way as a default so we don't have to calculate express. And I guess overestimating express isn't terrible because you just really shouldn't be using them. They can almost be uncapped. So I guess it should be a ratio either way. Pick two of the variables that work.Or it should allow a ratio but also a fixed number or a floor number or anything like that."* | 2026-12-07 | [Section 4](#4-control-2-truthful-concurrency-accounting-and-reopen-ramp-up) | Yes (`qb3`, `qb3b`, `qb3c`, `qb4`) |
| <a id="OQ-QB4"></a>[`OQ-QB4`](#OQ-QB4) | **Owner ruling.** Route mechanical request-wording rewrites (`F3`, `F6`, `F7` from [the request-flaw catalog](../reference/tillr-request-amendment.md#21-the-flaw-catalog-f1f7)) to `plan` or `build`, validate boilerplate at filing time, and reserve `design` for genuine architectural conflicts: *"Option A combined with filing-time boilerplate validation: reserve design for genuine architectural conflicts and let plan or build handle mechanical criterion rewrites."* | 2026-12-07 | [Section 5](#5-control-3-strict-design-seat-admission-and-per-run-ceilings) | Yes (`qb5`, `qb6`) |
| <a id="OQ-QB5"></a>[`OQ-QB5`](#OQ-QB5) | **Owner ruling, amended.** Keep buffered-dialect liveness and the per-item circuit breaker at 4 failed attempts or 15M cumulative tokens, as originally ruled on 2026-12-07. The breaker now allows one bounded mechanic diagnosis per item before whale escalation; a second trip routes directly to the whale. See the [breaker outcomes and configuration](#6-control-4-per-item-retry-circuit-breaker-and-dialect-aware-liveness). The later 2026-12-18 [no-arbitrary-short-timeouts ruling](../reference/operating-rulings.md#04-no-arbitrary-short-timeouts) supersedes the original 15-minute worker default: worker wall timeouts are at least 45 minutes; finite 15-minute ceilings remain suitable for classify and hang-only probes where explicitly configured. | 2026-12-07; amended 2026-12-18 | [Section 5](#5-control-3-strict-design-seat-admission-and-per-run-ceilings), [Section 6](#6-control-4-per-item-retry-circuit-breaker-and-dialect-aware-liveness) | Yes (`qb7`, `qb8`); 45m amendment built in `1bd6e9d2` |
