---
title: "Started-item step dispatch order and pass-over recording"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: 3ae136d208c1c2e23633a2e4d9ee90a10ac60ef0
covers:
  - tools/tillr/eventcontract/contract.json
  - tools/tillr-drain/contract/names/event-kinds.txt
  - tools/tillr-drain/internal/dispatchorder/dispatchorder.go
  - tools/tillr-drain/internal/readystephold/
  - tools/tillr-drain/internal/storelog/events.go
  - tools/tillr-drain/internal/storelog/schema.go
  - tools/tillr-drain/drain/plan.go
  - tools/tillr-drain/drain/pass.go
  - tools/tillr-drain/drain/why.go
  - tools/tillr-view/waiting.go
  - tools/tillr-view/item_history.go
  - tools/tillr-view/serve.go
tags:
  - tillr
  - drain
  - dispatch
  - scheduling
  - observability
  - reference
summary: "How tillr-drain orders started items' dispatchable ready later steps ahead of unstarted first steps within the same priority class while staying work-conserving, records transition-only pass-over holds in ready_step_holds and drain.ready-step-held, and surfaces current holds and transition history in tillr-drain why, tillr-view waiting, and Observatory item history."
vantage:
  status-chip: true
---

# Started-item step dispatch order and pass-over recording

**Status:** Verified 2026-12-03 against `3ae136d208c1c2e23633a2e4d9ee90a10ac60ef0`. Designer's
decisions [`D-SSD1`](#D-SSD1)–[`D-SSD3`](#D-SSD3) and pruned open-question decisions
[`OQ-SSD1`](#OQ-SSD1)–[`OQ-SSD2`](#OQ-SSD2) (Option A) are preserved in
[Why it's this way](#4-why-its-this-way) and remain open to owner overturn.

Within each priority class, `tillr-drain` dispatches an already-started item's dispatchable ready
later step (`verify`/evaluator before `work`) ahead of any unstarted item's first step while
keeping dispatch strictly work-conserving when a ready step is held. Whenever a ready workflow step
is passed over on a planning pass, the drain records the transition once in `ready_step_holds` and
`drain.ready-step-held` without steady-state write amplification, and read faces surface both the
active hold and its transition history.

| Component | Lives in |
| :--- | :--- |
| Priority-class and ready-step ordering | [`tools/tillr-drain/internal/dispatchorder/dispatchorder.go`](../../tools/tillr-drain/internal/dispatchorder/dispatchorder.go) (`Promote`, `Class*`, `Step*`) |
| Planner classification and blocker-promoted ordering | [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) (`dispatchClass`, `readyStepRank`, `dispatchItemForRow`, `promoteBlockersWithWorks`, `planItems`) |
| `ready_step_holds` projection DDL | [`tools/tillr-drain/internal/storelog/schema.go`](../../tools/tillr-drain/internal/storelog/schema.go) (`store.RegisterDDL`) |
| `drain.ready-step-held` event registration and contract | [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go) (`ReadyStepHeldKind`), [`tools/tillr-drain/contract/names/event-kinds.txt`](../../tools/tillr-drain/contract/names/event-kinds.txt), [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) |
| Transition-only reconciliation and store readers | [`tools/tillr-drain/internal/readystephold/readystephold.go`](../../tools/tillr-drain/internal/readystephold/readystephold.go) (`IsTrackedReason`, `PlanPassDelta`, `PlanItemDelta`, `ApplyDelta`, `ReconcilePass`, `ReconcileItem`, `ReadHoldsForItems`, `ReadRecentTransitionsForItems`) |
| Pass and single-item reconciliation hooks | [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) (`readyStepHoldObservation`, `(*Loop).passMode`, `(*Loop).applyPlanRecorded`) |
| CLI `why` surfacing | [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go) (`WhyReadyStepHold`, `WhyRow.ReadyStepHold`, `WhyRow.ReadyStepTransitions`, `decorateReadyStepHolds`) |
| Waiting and Observatory item-history surfacing | [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) (`assembleWaitingRows`), [`tools/tillr-view/item_history.go`](../../tools/tillr-view/item_history.go) (`readReadyStepHold`, `readReadyStepHoldsForItems`, `readReadyStepTransitions`, `readReadyStepTransitionsForItems`), [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) (`itemPayload`) |

**Reads with:** [Drain successor](./tillr-drain-successor.md),
[Shared-path serialization](./tillr-shared-path-serialization.md),
[Observatory pages and read faces](./observatory-redesign.md),
[Operating rulings](./operating-rulings.md#22a-open-question-gate-for-design-documents),
[Landing principles](../design/landing-principles.md), and
[The momentum principle](../design/momentum-principle.md).

**Terms:**

- **Started item:** an `in-queue` item that has already completed at least one workflow node on its
  current attempt (`work.Ready == true` from `drain.node-advanced` with `lane_released: true`), so
  its next runnable step is a **ready later step** (`work`, parallel build piece, or
  `verify`/evaluator) rather than an unstarted first step.
- **Priority class:** the coarse dispatch bucket (`ClassFixer` for `fixer-main-%`, `ClassRewrite`
  for `rewrite-item-%`, `ClassExpress` for `express = 1`, and `ClassOrdinary` for `express = 0`).
- **Work-conserving dispatch:** when a higher-ordered item cannot run on the current pass because of
  a per-item or per-seat hold, the planner skips it and considers later disjoint items so open
  capacity does not sit idle.
- **Pass-over:** a planning pass in which an item has a ready workflow step (`work.Ready == true`)
  that resolves to `ActionHold` instead of dispatching.
- **Report-only hold:** an `ActionHold` for which `persistentHold` in
  [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) returns `false`, so
  `holdWriter` writes nothing to `dispatches` or `events`.

---

## 1. Priority classes and started-item dispatch ordering

### 1.1 Classification and ready-step rank

Before `Plan` assigns lanes and slots, `dispatchItemForRow` in
[`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) maps each queue row to a
`dispatchorder.Item` with two ordering attributes:

- **Priority class (`dispatchClass`):** `ClassFixer` (`3`) for trunk fixers (`IsTrunkFixer`),
  `ClassRewrite` (`2`) for `rewrite-item-*`, `ClassExpress` (`1`) when `row.Express` is true, and
  `ClassOrdinary` (`0`) otherwise.
- **Ready-step rank (`readyStepRank`):**
  - `StepUnstarted` (`0`) when the item is finished, has no `pendingWork`, is done or
    boundary-failed, or has `work.Ready == false`.
  - `StepVerify` (`2`) when `work.Ready == true`, the next decision is non-parallel, and the active
    stage is an evaluator node (`evaluatorNode(d)`) or has stage ID `"verify"`.
  - `StepWork` (`1`) for all other ready later steps (such as `work` or parallel build pieces).

### 1.2 Blocker promotion and sort keys

`dispatchorder.Promote` in
[`tools/tillr-drain/internal/dispatchorder/dispatchorder.go`](../../tools/tillr-drain/internal/dispatchorder/dispatchorder.go)
computes effective ordering for all items without mutating stored `rank` or `express` columns:

1. **Transitive blocker inheritance:** if an unfinished item `b` blocks an unfinished waiter `w`
   (through `blocked_by` edges or `item:<id>` waits, ignoring cycles), `b` inherits the earliest
   queue position (`place`), `express` flag, highest priority class (`effClass`), and highest ready
   step (`effStep`) among itself and its transitive waiters.
2. **Sort order (`sort.SliceStable`):**
   1. Higher `effClass` first (`ClassFixer` > `ClassRewrite` > `ClassExpress` > `ClassOrdinary`;
      `ClassExpress` is separated from `ClassOrdinary` whenever any unfinished item has
      `ConflictReturn` or `ReadyStep > StepUnstarted`).
   2. Higher `effStep` first (`StepVerify` > `StepWork` > `StepUnstarted`) within the same priority
      class.
   3. Lower conflict-return tier (`tier`) when conflict returns are present.
   4. Earlier inherited queue position (`place`), then higher waiter count (`count`), then original
      stored queue position (`pos`, from `queueOrderSQL`: class, non-empty `rank`, lexicographic
      `rank`, `item_id`).

`promoteBlockersWithWorks` and `planItems` in
[`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) both supply `works` to
`dispatchorder.Promote`, so `Plan` and `tillr-drain why` compute the same dispatch order.

### 1.3 Work-conserving behavior

Started-item precedence never stalls open capacity:

- If a started item's ready later step resolves to `ActionHold` (for example, `ReasonPathHeld`,
  `ReasonForkHeld`, or `ReasonBackendWindow`), the planning loop continues scanning lower-ordered
  items and dispatches disjoint work.
- Priority classes are never crossed: an ordinary ready later step never jumps ahead of a trunk
  fixer, rewrite item, or express item.
- `build` backend window closures do not throttle independent `classify` or `plan` first steps
  ([`OQ-SSD2`](#OQ-SSD2) Option A). Once `build` reopens, ready `work` steps drain ahead of
  unstarted ordinary first steps automatically.

---

## 2. Transition-only ready-step pass-over recording

### 2.1 Store schema and event contract

[`tools/tillr-drain/internal/storelog/schema.go`](../../tools/tillr-drain/internal/storelog/schema.go)
registers the `ready_step_holds` projection table via `store.RegisterDDL`:

| Column | Type | Meaning |
| :--- | :--- | :--- |
| `item_id` | `TEXT PRIMARY KEY` | Held item ID |
| `run_id` | `TEXT NOT NULL DEFAULT ''` | Run ID associated with the ready work, if any |
| `node` | `TEXT NOT NULL DEFAULT ''` | Ready workflow node ID (for example `work`, `verify`) |
| `seat` | `TEXT NOT NULL DEFAULT ''` | Target seat for the ready step |
| `reason` | `TEXT NOT NULL` | Tracked hold reason |
| `deferred_by` | `TEXT NOT NULL DEFAULT ''` | Blocking holder (item ID, backend, or fork) |
| `contended_paths_json` | `TEXT NOT NULL DEFAULT '[]'` | JSON array of sorted, deduplicated contended file paths |
| `first_held_at` | `INTEGER NOT NULL` | Unix milliseconds when this continuous hold began |
| `last_pass_id` | `TEXT NOT NULL DEFAULT ''` | Last planning pass ID that wrote the row |

[`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go),
[`tools/tillr-drain/contract/names/event-kinds.txt`](../../tools/tillr-drain/contract/names/event-kinds.txt),
and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json)
register the `drain.ready-step-held` event kind. Its JSON payload (`readystephold.EventPayload`)
carries `item_id`, `run_id`, `node`, `seat`, `backend`, `reason`, `deferred_by`, `contended_paths`,
and `pass_id`.

### 2.2 Tracked reasons and reconciliation rules

`readystephold.IsTrackedReason` tracks six hold reasons when `obs.Ready` is true and
`obs.Action == ActionHold`:

- `shared-path-held` (`ReasonPathHeld`, with `deferred_by` and sorted, deduplicated
  `contended_paths`),
- `agent-limit` (`ReasonAgentLimit`),
- `no-lane` (`ReasonNoLane`),
- `worktree-bound` (`ReasonWorktreeBound`),
- `fork-held` (`ReasonForkHeld`),
- `backend-window` (`ReasonBackendWindow`).

`PlanPassDelta` / `PlanItemDelta` and `ApplyDelta` in
[`tools/tillr-drain/internal/readystephold/readystephold.go`](../../tools/tillr-drain/internal/readystephold/readystephold.go)
enforce transition-only writes:

1. **Enter hold:** a tracked ready-step hold with no active `ready_step_holds` row inserts the row
   (setting `first_held_at` to the pass timestamp) and appends one `drain.ready-step-held` event.
2. **Transition hold:** if `(reason, deferred_by)` changes on a later pass (for example,
   `backend-window` clears and becomes `agent-limit`, or `shared-path-held` shifts to a different
   holder), the row is updated (preserving `first_held_at`) and one new `drain.ready-step-held`
   event is appended.
3. **Steady state (zero writes):** if `(reason, deferred_by)` is unchanged across consecutive
   passes, `Delta.Empty()` is true and neither `ready_step_holds` nor `events` is written.
4. **Clear hold:** when the item is dispatched, cancelled, finished, or no longer ready, its
   `ready_step_holds` row is deleted immediately (the `run.allocate` / `dispatches` record
   timestamps the dispatch).

[`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) calls
`readystephold.ReconcilePass` during `(*Loop).passMode` (timed as `reconcile_ready_step_holds`) and
`readystephold.ReconcileItem` during `(*Loop).applyPlanRecorded`, without altering `persistentHold`
semantics.

---

## 3. Observability across read faces

All read faces query `ready_step_holds` and `drain.ready-step-held` read-only and degrade cleanly
on older stores lacking `ready_step_holds` (returning no active hold while still surfacing any
recorded events):

- **`tillr-drain why` ([`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go)):**
  reads active holds via `readystephold.ReadHoldsForItems` and up to 20 recent transitions per item
  via `readystephold.ReadRecentTransitionsForItems`. `decorateReadyStepHolds` populates
  `WhyRow.ReadyStepHold` (`WhyReadyStepHold`: `run_id`, `node`, `seat`, `reason`, `deferred_by`,
  `contended_paths`, `first_held_at`, `held_since`, `duration`, `duration_ms`, `last_pass_id`) and
  `WhyRow.ReadyStepTransitions` on both JSON and text output.
- **`tillr-view waiting` ([`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go)):**
  `assembleWaitingRows` attaches `ReadyStepHold` and up to 20 `ReadyStepTransitions` to each
  `waitingRow`. When an `in-queue` item has no active run, fault, or stop and its `ready_step_holds`
  row is newer than the last dispatch (or the item was `"not yet planned"`), `waiting` displays the
  hold reason, holder, contended paths, hold start (`Since`), and duration (`Waited`) with
  `ClassSource: "store"`.
- **Observatory item detail ([`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go),
  [`tools/tillr-view/item_history.go`](../../tools/tillr-view/item_history.go)):** `itemPayload`
  includes `ready_step_hold` and `ready_step_transitions` on the item JSON response so both live
  operators and post-mortem inspections see the exact pass-over sequence without re-running `Plan`.

---

## 4. Why it's this way

### 4.1 Measurement that drove the change

Measured on 2026-12-01 over 13 document items followed from first dispatch to landing (5,911 wall
minutes total: 661 minutes in agent sessions, 1,754 minutes waiting between steps, 3,346 minutes in
outages), five ready later steps waited 188 to 342 minutes while the loop started dozens of new
first steps (`item-tillr-state-machines-sm2` and `item-trunk-repair-on-moving-trunk-s1` waited 342m
each on 2026-11-30; `item-tillr-storage-t3`, `item-tillr-fallback-inventory-pi-agent-dir-and-roots`,
and `item-tillr-storage-t1` waited 188–261m on 2026-11-29). Store forensics showed four causes
acting together: `queueOrderSQL` and `promoteBlockers` ignored started state, shared-path holds
deferred overlapping items behind active work, `claude-build` outages held ready builds while other
seats started new first steps, and `holdWriter` dropped report-only holds silently.

Prioritizing dispatchable ready later steps within priority class improves **total landed work**
under [the momentum principle](../design/momentum-principle.md#the-ruling) and
[landing principles](../design/landing-principles.md): it shortens the trunk-drift window between
`plan`, `work`, `verify`, and `land` (reducing `plan-wrong:` re-plans, conflicts, and re-gates),
converts paid work into landed commits that release worktrees and path claims, and imposes zero
idle-capacity penalty because held ready steps are skipped work-conservingly.

### 4.2 Decision provenance (designer's decisions; owner may overturn)

| ID | Decision | Provenance |
| :--- | :--- | :--- |
| <a id="D-SSD1"></a>`D-SSD1` | Within the same priority class (`fixer-main-%` > `rewrite-item-%` > `express` > `ordinary`), dispatch dispatchable ready later steps (`StepVerify` before `StepWork`) ahead of unstarted first steps, then apply blocker promotion, `rank`, and `item_id`; keep dispatch work-conserving when a ready step is held. | Designer's decision (built in `aca24d3d`; owner may overturn) |
| <a id="D-SSD2"></a>`D-SSD2` | Record ready-step pass-over holds on state transition only in `ready_step_holds` and `drain.ready-step-held` for tracked reasons (`shared-path-held`, `agent-limit`, `no-lane`, `worktree-bound`, `fork-held`, `backend-window`), with zero steady-state writes and immediate deletion on dispatch or readiness loss. | Designer's decision (built in `22e115d2`; owner may overturn) |
| <a id="D-SSD3"></a>`D-SSD3` | Surface active `ready_step_holds` and historical `drain.ready-step-held` transitions in `tillr-drain why`, `tillr-view waiting`, and Observatory item history with missing-table degradation on older stores. | Designer's decision (built in `07ef040b`; owner may overturn) |
| <a id="OQ-SSD1"></a>[`OQ-SSD1`](#OQ-SSD1) | Within the ordinary class, any dispatchable ready later step outranks any unstarted ordinary first step regardless of rank; `express` remains the preemption mechanism for urgent new work (Option A). | Designer's decision, pruned 2026-12-02 under [operating ruling Section 2.2a](./operating-rulings.md#22a-open-question-gate-for-design-documents) (built in `aca24d3d`; owner may overturn) |
| <a id="OQ-SSD2"></a>[`OQ-SSD2`](#OQ-SSD2) | Keep dispatch work-conserving during `build` backend window closures rather than throttling independent `classify`/`plan` first steps (Option A; conditional slice `S4` not built). | Designer's decision, pruned 2026-12-02 under [operating ruling Section 2.2a](./operating-rulings.md#22a-open-question-gate-for-design-documents) and [the momentum principle](../design/momentum-principle.md#what-this-forbids) (owner may overturn) |
