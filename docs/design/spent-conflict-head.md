---
title: "Stop an answered conflict from restoring a head that already failed to rebase"
status: accepted
stage: DECIDED
stage-since: 2026-12-24
updated: 2026-12-24
tags:
  - tillr
  - drain
  - conflict
  - rebase
  - design
summary: "When staging replays an answered conflict's stored head and the rebase conflicts, that head is spent: the answer goes back to the queue without it, the next claim and staging start from current trunk, and the preserved refs stay. Ordinary cancellation still restores the answer unchanged. The reopened answer is the same answer, so it does not start a new convergence epoch (D-MC11 in the mechanic design)."
depends-on:
  - ./rebase-conflict-pair-backoff.md
  - ./tillr-mechanic-escalation.md
  - ./landing-principles.md
  - ../reference/drain-transitions.md
vantage:
  status-chip: true
---

# Stop an answered conflict from restoring a head that already failed to rebase

**Status:** 2026-12-24. Decided, not built. [`D-SCH1`](#D-SCH1) through [`D-SCH4`](#D-SCH4) are the designer's decisions, written from an operator request; the owner may overturn any of them. Claims about the tree were checked on `96f3559a` by reading the named functions.

> **In short.** An answered conflict stores the commit the worker had when it objected. Staging tries to rebase that commit onto the trunk that holds the answer. If the rebase conflicts, the drain preserves the commit and resets the lane, but then puts the same answer back in the queue with the same commit in it. The next pass tries it again. This design marks that commit as spent. The answer goes back without it, and the next run starts from the current trunk with the answer still in its brief.

**Needs your ruling:** None. [Landing principles Section 4](./landing-principles.md#4-every-outcome-is-state-changing) already forbids returning an item to the queue in the same state, and [`D-JL10`](../reference/tillr-judge-and-lifecycle.md#D-JL10) already rules out fixing this with an attempt count.

**Terms:**

- **Stored head** *(coined here)*: the commit an answered conflict would put back on the lane. It is `ObjectorHeadSHA` or `DesignBranchHeadSHA` on the `item.conflict` record.
- **Spent head** *(coined here)*: a stored head whose rebase conflicted in staging after this answer was first recorded. [Section 2](#2-when-a-head-is-spent-d-sch1) gives the exact test.
- **Claim:** the store write that starts a dispatch, before staging prepares the lane.
- **Convergence epoch:** the span over which the mechanic counts refusals, defined in [the mechanic design](./tillr-mechanic-escalation.md).

---

## 1. What happens today

1. **The claim closes the conflict.** For a build dispatched against an answer, the claim in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) requires the conflict to still be `answered`, then writes `closed`. A `closed` conflict followed by a `conflict-answered` dispatch is therefore the normal order for every answer. It does not mean that something else closed the conflict while the dispatch waited.
2. **Staging restores the stored head.** `stageDispatches` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) reads the stored conflict and copies its head into `spec.KeptHeadSHA`. It does not ask whether that head already failed. `restageAnsweredConflict` in [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) then rebases it onto the answer.
3. **A conflict there reopens the answer.** `routeConflict` preserves the commit, resets the lane and records the refusal. The same transaction calls `retireConflictedSuccessor` in [`tools/tillr-drain/drain/unlaunched_claim.go`](../../tools/tillr-drain/drain/unlaunched_claim.go). Through `retractClaimEffects` and `undoClaimedConflict`, that writes the conflict back to `answered` with the same stored head.
4. **The planner's guard does not cover every case.** `96f3559a` clears the node base when the item's returned ending is a conflict refusal. Staging can record that refusal on the run that raised the conflict, which need not be the item's latest run. The planner reads only the latest run's ending, so it can miss the refusal. Staging's own read of the stored head is not guarded at all.
5. **The repeat stop does not catch it.** [`D-RCPB2`](./rebase-conflict-pair-backoff.md#D-RCPB2) stops a repeat of the same commit on the same target. A new target makes a new pair.

---

## 2. When a head is spent (`D-SCH1`)

A stored head is spent when a `drain.refusal` event exists for the item with all of these:

- `step` is `conflict`;
- `rebase_node_base_sha` equals the stored head;
- its sequence number is higher than that of the first `answered` event for the same answer.

"The same answer" uses the answer identity in [`D-MC11`](./tillr-mechanic-escalation.md#D-MC11), so there is one definition of it.

The third condition protects the worker's commits. A commit can conflict, go to design, and come back with an answer that makes it fit. That earlier conflict must not stop the first replay after the answer. A new answer also gets one replay of its own.

The test reads only stored events, so it gives the same result after a restart. It does not look at `head_sha`, because an ordinary landing conflict sets that field too.

---

## 3. What the drain does with a spent head (`D-SCH2`)

1. **Reopening drops the head.** When a claim with a `ConflictID` is retired because its input conflicted, `undoClaimedConflict` still writes the conflict back to `answered` on `build`, but with `ObjectorHeadSHA` and `LastTakeInSHA` empty. The rest of the record stays, including the answer. Both the planner and staging require a non-empty `ObjectorHeadSHA` before they restore either stored head. This applies to both callers of `retireConflictedSuccessor` that handle a fresh conflict: `writeConflictRefusal` and `holdRepeatedRebaseConflict`.
2. **The claim ignores a spent base.** If a planned `conflict-answered` dispatch has a spent head as its `NodeBaseSHA`, the claim uses current trunk instead. This covers a plan made before the refusal, and an `answered` record written before this change. The claim does not decline the plan, because the planner would offer the same one again.
3. **Staging ignores a spent head.** `stageDispatches` treats a spent stored head as absent, so `KeptHeadSHA` and `KeptItemBaseSHA` stay empty. `restageAnsweredConflict` then stages from trunk, as it already does when there is no kept head.
4. **A failed lookup holds the item.** If the drain cannot read the events that decide whether a head is spent, it uses the existing `stage-failed` hold. It does not guess.

The conflict goes back to `answered` and does not stay `closed`. The answer has not reached a worker yet, and `answered` is what authorizes the next build. The header comment of `unlaunched_claim.go` records what happens otherwise: the item is held as `run-link-missing` or `retry-stale`. The next claim closes the conflict again and the run launches from trunk.

**Ordinary cancellation does not change.** If staging stops for another reason, such as a lane that refuses the run, nothing was replayed and the head is not spent. The answer returns with its stored head, and the worker's commits are replayed next time.

---

## 4. What must stay as it is (`D-SCH3`)

- **Evidence.** Dropping the head from the conflict record deletes no commit or ref. `refs/tillr/runs/<run>` and `refs/tillr/preserved/<run>` keep pointing where they did, and the refusal event still names the commit.
- **Safe holds.** If preserving the commit fails, `routeConflict` holds the item with `ReasonPreserveFailed`. If resetting the lane fails, it holds with `ReasonSettleFailed`. Both happen before the refusal is recorded, so the head is not spent and the item stays held until the fault clears.
- **The repeat stop.** [`D-RCPB1`](./rebase-conflict-pair-backoff.md#D-RCPB1) through [`D-RCPB5`](./rebase-conflict-pair-backoff.md#D-RCPB5) keep their rules.

---

## 5. Build scope and tests (`D-SCH4`)

Build this together with [`D-MC11`](./tillr-mechanic-escalation.md#D-MC11). Reopening the answer writes one more `answered` event, so without that rule this fix would still reset the refusal count.

**Code:**

- [`unlaunched_claim.go`](../../tools/tillr-drain/drain/unlaunched_claim.go), [`pass.go`](../../tools/tillr-drain/drain/pass.go) and [`loop.go`](../../tools/tillr-drain/drain/loop.go) in `tools/tillr-drain/drain/`, for the three rules in [Section 3](#3-what-the-drain-does-with-a-spent-head-d-sch2). Add no new non-test `.go` file there, because `TestArchitecture` limits that directory.
- [`tools/tillr-item/item/mechanic_readings.go`](../../tools/tillr-item/item/mechanic_readings.go) and [`tools/tillr-drain/internal/mechanic/readings.go`](../../tools/tillr-drain/internal/mechanic/readings.go), for the epoch rule.
- Run `just pack-sync` to update the mirror under `yolo-packs/tillr/`.

**Regression test, written first,** in [`tools/tillr-drain/drain/trunk_green_test.go`](../../tools/tillr-drain/drain/trunk_green_test.go), beside `TestStagePrepareConflictAnsweredPlannerRetriesOnTrunkOnce`:

1. Record an answered conflict whose stored head conflicts with trunk. Give the item a later finished run, so the refusal is not on its latest run.
2. Plan and claim the dispatch, and check that the conflict is `closed`. Reload the loop from the store, then stage. Expect one conflict refusal, a conflict that is `answered` with no `ObjectorHeadSHA`, and both evidence refs at the old head.
3. Advance the trunk, then plan, claim and stage again. Expect the run to be staged at the new trunk, with no second refusal and the conflict `closed`.
4. Repeat step 3 from an `answered` record that still names the spent head, as an older drain would have left it. Expect the same result.
5. Check that `non_converging_refusals` was not reset by the reopened answer.

**Behavior that must keep working:**

- The first replay after an answer still keeps the worker's commits (`TestAnsweredConflictRestageKeepsBuildWork`).
- A claim cancelled for another reason restores the answer with its stored head.
- A new answer to the same conflict gets its own replay and starts a new epoch.
- Preservation and reset failures still hold the item.

**Reference:** in the build commit, add a row for this transition to [Section 6 of the drain transition reference](../reference/drain-transitions.md#6-conflict-lifecycle-owner-questions-and-escalation-ladder).

**Not covered:** changes to the same-pair stop, explicit operator retry, and how `stage-failed` holds are reported. Other requests own those.

---

## 6. Decision Ledger

All rows are the designer's decisions from an operator request, not owner rulings.

| ID | Decision | Rejected alternative | Date | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-SCH1"></a>`D-SCH1` | **A stored head is spent once a staging rebase of it conflicts after the answer was first recorded.** The test reads `drain.refusal` events. | Any earlier conflict on the commit, which would discard work the answer was meant to rescue. An in-memory mark, which a restart loses. | 2026-12-24, designer | No |
| <a id="D-SCH2"></a>`D-SCH2` | **Return the answer to the queue without its spent head, and have the claim and staging use current trunk in its place.** | Leaving the conflict `closed`, which can strand the item with no authorization to build. Dropping every dispatch whose conflict is `closed`, which would drop every answered build. | 2026-12-24, designer | No |
| <a id="D-SCH3"></a>`D-SCH3` | **Keep the evidence refs, and keep the existing holds for preservation and reset failures.** | Deleting the refs once the head is spent, or continuing after a failed preservation. | 2026-12-24, designer | No |
| <a id="D-SCH4"></a>`D-SCH4` | **Build this and `D-MC11` as one change, with one regression test over the whole event order.** | Two changes. The dispatch fix writes an `answered` event that resets the count until the epoch rule lands. | 2026-12-24, designer | No |
