---
title: "Started-item step dispatch order and pass-over recording"
status: in-review
stage: DESIGN
updated: 2026-12-02
tags:
  - tillr
  - drain
  - dispatch
  - scheduling
  - observability
  - design
summary: "Explains from the planner code and the 2026-11-29 to 2026-11-30 store why ready build steps waited 188 to 342 minutes while other items started their first steps, decides that dispatchable ready later steps of already-started items outrank unstarted items' first steps within the same priority class (D-SSD1) under the owner's total-landed-work preference, specifies transition-based store recording whenever a ready step is passed over (D-SSD2, D-SSD3), leaves two owner-only policy boundaries open (OQ-SSD1, OQ-SSD2), and names the follow-up build items."
next: "Build Tasks s1 and s2 in started-item-step-dispatch-order-plan.md (no open-question wait); rule OQ-SSD1 (Task s3, started-item dispatch ordering) and OQ-SSD2 (optional Task s4, build-outage first-step throttling)."
depends-on:
  - ./landing-principles.md
  - ./momentum-principle.md
  - ./tillr-shared-path-serialization.md
  - ../tillr/decision-provenance-review.md
related:
  - ./tillr-utility-contracts.md
  - ./tillr-plan-step-and-seat-selection.md
vantage:
  status-chip: true
---

# Started-item step dispatch order and pass-over recording

**Status:** 2026-12-02. Proposed; nothing specified here is built at `2127d3a570d1`
(`rg -n 'ready-step-held|ready_step_holds|ReadyStepHeld' tools/` returns nothing). Decisions
[`D-SSD1`](#D-SSD1) through [`D-SSD3`](#D-SSD3) in the [Decision Ledger](#decision-ledger) are
**the designer's decisions, not owner rulings**, and the owner may overturn any of them
([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)).
Companion build plan: [`started-item-step-dispatch-order-plan.md`](./started-item-step-dispatch-order-plan.md)
(Tasks `s1`–`s2` wait on no open question; Tasks `s3`–`s4` wait on [`OQ-SSD1`](#OQ-SSD1) and
[`OQ-SSD2`](#OQ-SSD2)).

**Needs your ruling:** [`OQ-SSD1`](#OQ-SSD1) and [`OQ-SSD2`](#OQ-SSD2).

**Reads with:** [`started-item-step-dispatch-order-plan.md`](./started-item-step-dispatch-order-plan.md)
(implementation plan: Tasks `s1`–`s2` ready, `s3`–`s4` question-gated),
[`landing-principles.md`](./landing-principles.md),
[`momentum-principle.md`](./momentum-principle.md), and
[`tillr-shared-path-serialization.md`](./tillr-shared-path-serialization.md).

<!-- vantage: block emphasis=strong tone=note -->
> **Executive summary.** Store forensics across the 2026-11-29 and 2026-11-30 waits (188 to 342
> minutes between a finished `plan` or `classify` step and its ready `work` step) show that four
> mechanisms combined to stall ready later steps without leaving a store record: `queueOrderSQL`
> and `promoteBlockers` give zero precedence to an already-started item with a ready next step;
> shared-path serialization (`ReasonPathHeld`) held `item-tillr-state-machines-sm2` and
> `item-trunk-repair-on-moving-trunk-s1` behind higher-ranked and express items overlapping
> `pass.go`, `contract.json`, and `trunk_repair_test.go` while work-conserving scan continued past
> them to lower-ranked disjoint items; multi-hour `claude-build` backend closures
> (`ReasonBackendWindow`) held ready `build` steps while `classify`, `plan`, and `design` runs on
> other backends kept starting new items, followed by ordinary-slot contention (`ReasonAgentLimit`)
> once `claude-build` reopened; and `holdWriter` drops report-only holds (`ReasonPathHeld`,
> `ReasonAgentLimit`, `ReasonNoLane`, `ReasonWorktreeBound`, `ReasonForkHeld`) instead of
> recording them in the store. Tested against the owner's preference for total landed work over
> single-item latency, [`D-SSD1`](#D-SSD1) recommends dispatching dispatchable ready later steps
> ahead of unstarted first steps within the same priority class (remaining-distance order:
> `verify`/evaluator before `work`, then existing blocker/rank order), while keeping dispatch
> work-conserving when a ready step is held. [`D-SSD2`](#D-SSD2) and [`D-SSD3`](#D-SSD3) add
> deduplicated transition recording for ready-step pass-overs and surface them in `tillr-drain why`,
> `tillr-view waiting`, and item history.

---

## 1. Problem and Terms

### The measurement that prompted this design

Measured on 2026-12-01 over 13 document items followed from first dispatch to landing (5,911 wall
minutes total): 661 minutes were spent in agent sessions, 1,754 minutes were waits between steps,
and 3,346 minutes were lost to outages. With the drain loop running:

- Two items waited 342 minutes each between a finished `plan` step and their `work` run on
  2026-11-30 04:04–09:46 UTC, while the loop allocated 198 other runs, including first steps for
  49 other items.
- Two items waited 265 and 253 minutes after `classify` on 2026-11-29, while 27 other items were
  started.
- One item waited 188 minutes the same day, while 29 items were started.
- The three items that landed in 11–20 minutes each had their next step start within seconds.

The store recorded no reason for passing those ready steps over, and whether shared-path claims
were in the way was unchecked.

### Terms

- **Started item**: an `in-queue` item that has already completed at least one workflow node on its
  current attempt (for example, `plan` or `classify` finished and recorded `drain.node-advanced`
  with `ready: true`, `lane_released: true`), so its next runnable step is a **ready later step**
  (`work`, a parallel build piece, or `verify`/evaluator) rather than a **first step** (`plan`,
  `classify`, or an unstarted single-step run).
- **Priority class**: the coarse ordering buckets already enforced by `queueOrderSQL` and the
  express lane pool: trunk fixers (`fixer-main-%`), history rewrites (`rewrite-item-%`), express
  items (`express = 1`), and ordinary items (`express = 0`).
- **Work-conserving dispatch**: when the highest-ordered ready item cannot run right now because of
  a per-item or per-seat constraint (`ReasonPathHeld`, `ReasonForkHeld`, `ReasonBackendWindow`),
  the planner skips it and considers later items so open capacity does not sit idle.
- **Pass-over**: a planning pass in which an item has a ready workflow step (`work.Ready == true`)
  that `pendingDecisionInternal` would otherwise dispatch (`reason = "workflow-next-node"`), yet
  `Plan` resolves it to `ActionHold` or declines it at claim time while other items are dispatched.
- **Report-only hold**: an `ActionHold` decision for which `persistentHold` in
  [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) returns `false`, so
  `holdWriter` returns `nil` and nothing is written to `dispatches` or `events`.

---

## 2. Why the Ready Build Steps Waited (Code and Store Forensics)

### 2.1 What the planner code does today

Four functions in `tools/tillr-drain` govern how a ready later step competes with an unstarted
item's first step:

1. **Queue ordering ignores started state.** `queueOrderSQL` in
   [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) orders `in-queue`
   items by class (`fixer-main-%`, then `rewrite-item-%`, then everything else), then
   `COALESCE(rank, '') = ''`, then lexicographic `rank`, then `item_id`. `promoteBlockers` in
   [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) (wrapping
   `dispatchorder.Promote` in
   [`tools/tillr-drain/internal/dispatchorder/dispatchorder.go`](../../tools/tillr-drain/internal/dispatchorder/dispatchorder.go))
   lifts blocking items ahead of their transitive waiters. Neither checks whether an item already
   has `work.Ready == true` from a finished earlier step.
2. **Completion handoff defers to the next pure pass.** When `plan` or `classify` finishes,
   `finishRunStepHandoff` in
   [`tools/tillr-drain/drain/completion_handoff.go`](../../tools/tillr-drain/drain/completion_handoff.go)
   returns early whenever `l.actorsActive()` is true, leaving the next node (`work`) as a
   `drain.node-advanced` record (`ready: true`, `lane_released: true`) for the next planning pass.
3. **The planning loop checks slots, paths, and backend windows in strict queue order.** Inside
   `Plan` ([`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go)),
   `pendingDecisionInternal`
   ([`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go)) turns a `work.Ready`
   entry into `ActionDispatch` (`reason = "workflow-next-node"`) unless its seat's backend window
   is closed (`ReasonBackendWindow`). `Plan` then applies, in order:
   - `p.livePaths.Contended(item.ItemID, idx, claim)` — where `claim` includes the item's declared
     `write_paths` from `drain.delivery-decision` even before `work` has created any commit; overlap
     yields `ActionHold` with `ReasonPathHeld`, `DeferredBy`, and `ContendedPaths`;
   - `forkHolder` (`ReasonForkHeld`) and exclusive-start guards;
   - `ordinaryAgentSlotOpen` against `runningAgentLimit` (configured to `ordinary_lanes = 10`
     across 2026-11-29 and 2026-11-30), `worktreeBoundReached` (`ReasonWorktreeBound`), and
     `freeLaneForItem` (`ReasonNoLane`).
   When any check holds an item, `Plan` does not stop; it continues scanning lower-ranked items.
4. **Report-only holds leave no store trace.** In `(*Loop).passMode` and
   `(*Loop).applyPlanRecorded`
   ([`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go)), an `ActionHold`
   decision is written only when `holdWriter` returns a non-nil writer, which happens only when
   `persistentHold(d)` is true (`writesOwnerConflict`, `ReasonTrunkPathDirty`,
   `ReasonTrunkRewritten`, `ReasonRedCap`, and repository-enabled `ReasonBackendWindow` /
   `ReasonBackendClosed`). `ReasonPathHeld`, `ReasonAgentLimit`, `ReasonNoLane`,
   `ReasonWorktreeBound`, and `ReasonForkHeld` return `nil` from `holdWriter`. The store records
   `drain.dispatch-declined` only when a pass *planned* a dispatch and then lost a concurrency race
   at claim time (for example, `ReasonAgentLimit` or `errSeatWindowClosed`).

### 2.2 Forensic reconstruction of the named cases

Querying the store snapshot for 2026-11-29 and 2026-11-30 identifies the exact items, their
historical ranks at the time of each wait, their declared `write_paths`, and the backend and slot
state during every wait window.

| Incident | Item(s) | Ready → Start (UTC) | Wait | Historical rank | Root causes observed in store |
| :--- | :--- | :--- | :--- | :--- | :--- |
| 2026-11-30 342m after `plan` | `item-tillr-state-machines-sm2` | `01:29:38` → `09:46:58` (loop up `04:04` → `09:46`) | 342m (loop up) | `ndcrvcqvmm` (re-ranked to `hvnfpd6c` at `09:04:40`) | `ReasonPathHeld` on `tools/tillr-drain/drain/pass.go` and `tools/tillr/eventcontract/contract.json` behind express/higher-ranked items (`item-request-5868523887`, `item-request-10730f58df`, `item-tillr-fallback-inventory-orphan-run-lost`, `item-request-d762be4511`, `item-request-f0a4532fe8`, `item-tillr-storage-t2`, `item-request-7af34ccda8`, `item-request-5dffc5b482`), plus 114m `claude-build` outage (`07:05:45`–`09:00:05`), plus ordinary-slot saturation (`09:04`–`09:46`) |
| 2026-11-30 342m after `plan` | `item-trunk-repair-on-moving-trunk-s1` | `01:29:25` → `09:46:59` (loop up `04:04` → `09:46`) | 342m (loop up) | `o8pjqpipm` (re-ranked to `j352noa6` at `09:04:40`) | `ReasonPathHeld` on `tools/tillr-drain/drain/trunk_repair_test.go` and `heavyrun/heavy.go` behind higher-ranked/express items (`item-request-369b5decb7`, `item-request-07cf5af20b`, `item-tillr-shared-path-serialization-s8`, `item-request-f0a4532fe8`, `item-request-ed9333aa02`, `item-request-359ba6770b`), plus 114m `claude-build` outage (`07:05:45`–`09:00:05`), plus ordinary-slot saturation (`09:04`–`09:46`) |
| 2026-11-29 ~261m after `classify` | `item-tillr-storage-t3` | `06:04:37` → `10:25:44` | 261m | `c96w64kg` | **Zero** `write_paths` overlaps with any item in the store. Held 116m by `claude-build` outage (`05:30:10`–`08:00:15`) while `pi-scout`/`pi-designer` started 34 new items; then held 145m by higher-ranked/express items filling `ordinary_lanes = 10` (3 `drain.dispatch-declined` `agent-limit` events at `10:00:58`, `10:14:35`, `10:24:46`) |
| 2026-11-29 ~251m after `classify` | `item-tillr-fallback-inventory-pi-agent-dir-and-roots` | `05:51:08` → `10:01:55` | 251m | `8qck7yr6` | 129m `claude-build` outage (`05:51`–`08:00`), then `ReasonPathHeld` on `tools/tillr-run/run/exec.go` (overlapping active items `05:07`–`09:47`) plus `drain.dispatch-declined` `agent-limit` at `08:31:45` and `09:55:27` |
| 2026-11-29 ~188m after `classify` | `item-tillr-storage-t1` | `05:57:29` → `09:05:52` | 188m | `by5tkdgc` | 123m `claude-build` outage (`05:57`–`08:00`), then `ReasonPathHeld` on `tools/tillr-drain/drain/loop.go` behind higher-ranked `item-request-88e2ce6996` (`rank = 1u6fmioo`, landed `08:56:58`) and `item-request-4fd2fcb96c` (`rank = 17hmyb3u`) |

Two specific findings from the forensics matter for the design decision:

1. **Shared-path serialization explained why lower-ranked items passed `sm2` and `trunk-repair-s1`
   immediately at 04:04 UTC.** At `2026-11-30 04:04:26` (`gen-26628`), `item-gate-test-caching-gc1`
   (`rank = oj5t15rzm`) and `item-tillr-green-trunk-worker-rebase-wr1` (`rank = oodxodwmm`) were
   dispatched despite having *later* ranks than `sm2` (`ndcrvcqvmm`) and `trunk-repair-s1`
   (`o8pjqpipm`), and `gc1` even ran its own `work` step at `04:07:36` (`seat = build`). That
   happened because `sm2` and `trunk-repair-s1` were both path-held at `04:04` by active higher-placed
   candidates (`item-request-5868523887` and `item-request-10730f58df` for `sm2`;
   `item-request-369b5decb7` for `trunk-repair-s1`), whereas `gc1` touched disjoint files under
   `tools/gate/`.
2. **Uncontended ready build steps still waited hours behind new first steps.** `item-tillr-storage-t3`
   had zero path overlaps anywhere in the store. Once `claude-build` reopened at `08:00:15`,
   `storage-t3` was completely unblocked and ready to build, yet waited another 145 minutes because
   ordinary capacity (`ordinary_lanes = 10`) was consumed by higher-ranked items' first steps and
   other queued work, with `storage-t3` receiving no precedence for already having finished
   `classify`. By contrast, the fast document items that landed in 11–16 minutes (such as
   `item-tillr-trunk-history-rewrite-t1` at 11.3m, `item-tillr-seat-profiles-sp2` at 11.7m, and
   `item-tillr-state-machines-sm1` at 15.0m) faced neither a path overlap nor a closed `build`
   window nor a saturated ordinary slot pool when their `plan`/`classify` step finished, so the next
   pass dispatched `work` within seconds.

---

## 3. Testing Dispatch Order Against Total Landed Work

### The owner's standing rulings

Two standing owner rulings constrain this decision:

1. **The momentum principle** ([`momentum-principle.md`](./momentum-principle.md#the-ruling)):
   > "This is a service that spins up, and maintains whatever forward motion it can to preserve a
   > momentum towards the entire pile being empty, regardless of what the next steps are for things,
   > as fast as possible, through all sorts of parallelism and cleverness."
2. **Landing principles** ([`landing-principles.md`](./landing-principles.md)):
   - *"A mechanism whose cost rises with trunk activity is pointed the wrong way."*
   - [§2 Re-application preserves the change, not the patch](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch)
     and [§3 Gate what will be the tip, once](./landing-principles.md#3-gate-what-will-be-the-tip-once):
     throughput is maximized by minimizing wasted re-plans, rebases, and second gates as trunk
     advances.

### Does started-item precedence help total landed work, or only single-item latency?

At first glance, preferring a started item's ready later step over an unstarted item's first step
looks like a latency optimization (Shortest Remaining Processing Time, SRPT). In `tillr-drain`,
however, it is a **total-throughput optimization** for three concrete reasons:

1. **Every hour a ready later step waits increases trunk-drift waste.** A finished `plan` step
   produces a `write_paths` declaration and optional `build-pieces@v1` proposal against the trunk
   it read; a finished `work` step produces a candidate commit against its `base_sha`. While that
   item sits idle behind newly started `plan`/`classify` runs, concurrent landings advance trunk,
   increasing the probability of `plan-wrong:` re-plans, merge conflicts, and re-gate cycles.
   Finishing an already-started item before opening a new one shortens the exposure window between
   `plan`, `work`, `verify`, and `land`, lowering rework per landed item.
2. **Starting a new first step inflates WIP without freeing any resource.** Dispatching `classify`
   or `plan` for an unstarted item consumes an ordinary agent slot and adds another half-finished
   item (with its own worktree and declared `write_paths`) to the backlog of items waiting for
   `build`. Dispatching a ready `verify` or `work` step converts already-paid work into a landed
   commit, releasing its worktree, its path claims, and its queue slot so blocked items behind it
   can move.
3. **Zero idle-capacity penalty when kept work-conserving.** Preferring ready later steps only when
   they are *dispatchable right now* (backend window open, paths uncontended, fork/exclusive guards
   clear) never leaves an open slot idle. If a ready later step is held by `ReasonPathHeld` or
   `ReasonBackendWindow`, the planner still skips it and dispatches the next disjoint item,
   preserving full momentum toward an empty pile.

### Why NOT override path holds, backend windows, or priority classes

- **Never override `ReasonPathHeld`:** dispatching two overlapping `work` runs in parallel causes
  merge conflicts and wasted gates, directly reducing total landed work.
- **Never override trunk fixers (`fixer-main-%`), rewrites (`rewrite-item-%`), or `express`:**
  trunk fixers unblock all landing; express items reflect explicit owner priority. Started-item
  precedence applies **within the same priority class** (ordinary ready later steps ahead of
  ordinary first steps; express ready later steps ahead of express first steps).
- **Never stall on a held ready step:** if a started item's ready `work` step is path-held or
  waiting on a closed backend, skipping it for a disjoint unstarted item preserves parallelism.
  (Whether to cap new `plan`/`classify` first steps when `build` itself is closed is a separate
  WIP-vs-prewarming tradeoff left to [`OQ-SSD2`](#OQ-SSD2).)

### Ordering among multiple ready later steps

When several started items in the same priority class have dispatchable ready steps on the same
pass, order them by:

1. **Proximity to landing (shortest remaining workflow):** evaluator / `verify` steps ahead of
   `work` / build steps (a ready `verify` already holds a candidate commit whose drift risk is
   highest and whose completion lands the item immediately).
2. **Existing dependency and rank order:** `promoteBlockers` (so a started blocker still runs ahead
   of its waiters), then `rank`, then `item_id`.

---

## 4. Recording Ready-Step Pass-Overs in the Store

### Why today's store is silent

As shown in [Section 2.1](#21-what-the-planner-code-does-today), `(*Loop).passMode` and
`(*Loop).applyPlanRecorded` drop every `ActionHold` for which `persistentHold` is false.
Consequently, when `Plan` skips a ready step for `ReasonPathHeld`, `ReasonAgentLimit`,
`ReasonNoLane`, `ReasonWorktreeBound`, or `ReasonForkHeld`, nothing is recorded in `dispatches` or
`events`. A post-mortem can see `drain.node-advanced` at `01:29` and `run.allocate` at `09:46`,
with an eight-hour blank gap in between.

### Transition-based pass-over recording (`D-SSD2`, `D-SSD3`)

Writing a row on every planning pass (tens of passes per minute across dozens of waiting items)
would bloat the event log and slow passes. Instead, record pass-overs **only on state transition**
for items with a ready next step (`work.Ready == true`):

- **Event kind:** `drain.ready-step-held` (appended to `events`, projected into a small current-state
  table `ready_step_holds(item_id, run_id, node, seat, reason, deferred_by, contended_paths_json,
  first_held_at, last_pass_id)`).
- **Emit on transition only:**
  1. When a ready step (`work.Ready == true`) is held on a pass and has no active
     `ready_step_holds` row, insert the row and emit `drain.ready-step-held` with `reason`,
     `deferred_by` (for `ReasonPathHeld` / `ReasonForkHeld` / `ReasonRedCap`), `contended_paths`
     (sorted list for `ReasonPathHeld`), `seat`, `backend`, `pass_id`, and `node`.
  2. When the hold reason or `deferred_by` changes on a later pass (for example, `ReasonBackendWindow`
     clears and becomes `ReasonAgentLimit`, or `ReasonPathHeld` shifts from one holder to another),
     update the row and emit a new `drain.ready-step-held` event.
  3. When the ready step is dispatched, cancelled, or no longer ready, delete the current-state row
     (the `run.allocate` / `dispatches` row already timestamps the end of the hold).
- **Zero extra writes on steady state:** if a ready step stays held for the same `(reason,
  deferred_by)` across 500 consecutive passes, the store writes **one** event, not 500.
- **Observability (`D-SSD3`):** `tillr-drain why`, `tillr-view waiting`, and `tillr-view` item
  history read `ready_step_holds` (and recent `drain.ready-step-held` events in history) so both
  live operators and retrospective queries can answer "why did this ready step wait?" directly from
  the store without re-running `Plan` or reconstructing historical ranks.

---

## Decision Ledger

| ID | Decision | Authority | Status |
| :--- | :--- | :--- | :--- |
| <a id="D-SSD1"></a>`D-SSD1` | **Started-item ready-step precedence within priority class.** Within the same priority class (ordinary with ordinary; express with express; trunk fixers and rewrites unchanged above both), `Plan` dispatches an already-started item's dispatchable ready later step ahead of any unstarted item's first step. Among ready later steps, order by remaining distance to landing (`verify`/evaluator before `work`), then `promoteBlockers`, `rank`, and `item_id`. Keep dispatch work-conserving: a ready later step held by `ReasonPathHeld`, `ReasonForkHeld`, or `ReasonBackendWindow` never stalls a disjoint unstarted item. | Designer's decision (subject to owner override; rank-inversion boundary gated by [`OQ-SSD1`](#OQ-SSD1)) | Proposed |
| <a id="D-SSD2"></a>`D-SSD2` | **Transition-only store recording for ready-step pass-overs.** Persist `drain.ready-step-held` events and a `ready_step_holds` projection whenever a ready next step (`work.Ready == true`) resolves to `ActionHold` (covering `ReasonPathHeld` with `DeferredBy` and `ContendedPaths`, `ReasonAgentLimit`, `ReasonNoLane`, `ReasonWorktreeBound`, `ReasonForkHeld`, and `ReasonBackendWindow`), writing only when the hold begins or its `(reason, deferred_by)` changes and clearing when dispatched or no longer ready. | Designer's decision (observability; no policy tradeoff) | Proposed |
| <a id="D-SSD3"></a>`D-SSD3` | **Surface recorded pass-overs in `tillr-drain why`, `tillr-view waiting`, and item history.** Read `ready_step_holds` and `drain.ready-step-held` in `tools/tillr-drain/drain/why.go`, `tools/tillr-view/waiting.go`, and `tools/tillr-view/item_history.go` so live and post-mortem inspections report the exact sequence of pass-over reasons and path holders without reconstructing historical planner state. | Designer's decision | Proposed |

---

## Open Questions

Two policy boundaries surfaced by the 2026-11-29 and 2026-11-30 forensics require an owner ruling:

1. 💬 **OQ-SSD1: May a lower-ranked started ordinary item's ready later step outrank a higher-ranked unstarted ordinary item's first step?**

   <!-- vantage: question id=OQ-SSD1 leaning="Option A: within the ordinary class, any dispatchable ready later step outranks any unstarted ordinary first step regardless of rank; express remains the preemption mechanism for urgent new work." -->

   Under [`D-SSD1`](#D-SSD1), if ordinary item `B` (lower rank) has finished `plan` and is ready
   for `work`, and ordinary item `A` (higher rank, either newly filed or newly re-ranked by the
   owner) has not started yet, `B`'s `work` step takes the next free ordinary slot before `A`'s
   `plan` step. This drains in-flight WIP, shrinks trunk-drift exposure, and frees `B`'s worktree
   and path claims faster, increasing total landed work. However, it temporarily inverts explicit
   owner queue rank for one step when the owner files or promotes a higher-ranked ordinary item
   without marking it `express`.

   - **Option A (Recommended — matches `D-SSD1`):** Yes, within the ordinary class, any dispatchable
     ready later step outranks any unstarted ordinary first step regardless of rank; the owner uses
     `express` when a new item must preempt already-started ordinary work.
   - **Option B (Strict rank):** Never invert owner `rank`; started-item precedence applies only
     among items with no rank or equal rank, or only when comparing a ready later step against
     lower-ranked unstarted items. (Note: Option B would *not* have accelerated `storage-t3` on
     2026-11-29 once `claude-build` reopened, because higher-ranked unstarted items still preceded
     it.)
   - **Option C (Capped inversion / reserved finishing slots):** Reserve a small share of ordinary
     slots (or cap consecutive started-step promotions) for higher-ranked unstarted items so a
     backlog of started items cannot starve a newly promoted high-rank item indefinitely.

   _Blocks:_ Slice `S3` (dispatch ordering change in `tools/tillr-drain`). Does **not** block
   slices `S1` or `S2` (pass-over recording and observability).

2. 💬 **OQ-SSD2: When the `build` backend window is closed, should `tillr-drain` throttle unstarted `classify`/`plan` first steps?**

   <!-- vantage: question id=OQ-SSD2 leaning="Option A: keep dispatch work-conserving so independent classify and plan work continues, and rely on D-SSD1 to drain ready work steps first once build reopens." -->

   On 2026-11-29 (`05:30`–`08:00` UTC, 150 minutes) and 2026-11-30 (`07:05`–`09:00` UTC, 114
   minutes), `claude-build` was closed while `pi-scout`, `pi-designer`, and `claude` (`plan`)
   remained open. Because dispatch is work-conserving, the loop started dozens of new `classify`
   and `plan` runs, accumulating ready-for-build items whose plans aged against trunk before
   `build` reopened. On the other hand, [the momentum principle](./momentum-principle.md#what-this-forbids)
   forbids artificial pauses and values keeping forward motion when independent work can run.

   - **Option A (Keep work-conserving — recommended default):** Do not throttle `classify`/`plan`
     during a `build` outage; rely on `D-SSD1` to drain ready `work` steps first once `build`
     reopens, and rely on `D-SSD2` to make the `ReasonBackendWindow` wait explicit in the store.
   - **Option B (Cap ready-for-build WIP):** Stop dispatching new unstarted `classify`/`plan` first
     steps once the count of items waiting with `ReasonBackendWindow` on `seat=build` reaches a
     configured multiple of `ordinary_lanes` (for example, `2 × ordinary_lanes`), preventing plans
     from going stale during multi-hour build outages.

   _Blocks:_ Optional Slice `S4` (only needed if Option B is chosen). Does **not** block `S1`,
   `S2`, or `S3`.

---

## 5. Follow-Up Build Items

| Slice | Title | Scope | Waits on |
| :--- | :--- | :--- | :--- |
| `S1` | Record transition-only ready-step pass-over holds in the store | Add `drain.ready-step-held` event registration in [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go) and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json), register the `ready_step_holds` projection table via `store.RegisterDDL` in [`tools/tillr-drain/internal/storelog/schema.go`](../../tools/tillr-drain/internal/storelog/schema.go), and wire transition-based emission/clearing in `tools/tillr-drain/internal/readystephold/` called from [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) (`(*Loop).passMode` / `(*Loop).applyPlanRecorded`) for every `work.Ready == true` `ActionHold` (`ReasonPathHeld` with `DeferredBy` and `ContendedPaths`, `ReasonAgentLimit`, `ReasonNoLane`, `ReasonWorktreeBound`, `ReasonForkHeld`, `ReasonBackendWindow`), with tests verifying zero duplicate writes on unchanged consecutive passes and immediate clear on dispatch. | Nothing (Task `s1` in [`started-item-step-dispatch-order-plan.md`](./started-item-step-dispatch-order-plan.md)) |
| `S2` | Surface ready-step pass-over holds in `tillr-drain why`, `tillr-view waiting`, and item history | Read `ready_step_holds` and `drain.ready-step-held` in [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go), and [`tools/tillr-view/item_history.go`](../../tools/tillr-view/item_history.go), showing current hold reason, path holder, contended files, and hold duration alongside historical pass-over transitions for an item. | `S1` (Task `s2` in [`started-item-step-dispatch-order-plan.md`](./started-item-step-dispatch-order-plan.md)) |
| `S3` | Dispatch dispatchable ready later steps ahead of unstarted first steps within priority class | Implement [`D-SSD1`](#D-SSD1) in [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) and [`tools/tillr-drain/internal/dispatchorder/dispatchorder.go`](../../tools/tillr-drain/internal/dispatchorder/dispatchorder.go) so within the same priority class (`ordinary`, `express`), dispatchable ready later steps (`verify`/evaluator before `work`, then `promoteBlockers`, `rank`, `item_id`) are selected ahead of unstarted items' first steps while preserving work-conserving skip when a ready later step is held by `ReasonPathHeld`, `ReasonForkHeld`, or `ReasonBackendWindow`. Add planner unit and multi-pass loop tests covering contention, rank order, blocker promotion, and express isolation. | [`OQ-SSD1`](#OQ-SSD1) (Task `s3` in [`started-item-step-dispatch-order-plan.md`](./started-item-step-dispatch-order-plan.md)) |
| `S4` *(conditional)* | Cap unstarted `classify`/`plan` first steps during `build` backend window closures | Only if the owner chooses Option B in [`OQ-SSD2`](#OQ-SSD2): bound newly started `classify`/`plan` dispatches when ready-for-build items held on `ReasonBackendWindow` exceed the configured WIP multiple of `ordinary_lanes`. | [`OQ-SSD2`](#OQ-SSD2) (Option B only; Task `s4` in [`started-item-step-dispatch-order-plan.md`](./started-item-step-dispatch-order-plan.md)) |
