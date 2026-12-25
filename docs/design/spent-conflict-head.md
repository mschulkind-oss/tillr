---
title: "Stop an answered conflict from restoring a head that already failed to rebase"
status: accepted
stage: DECIDED
stage-since: 2026-12-24
updated: 2026-12-25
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

**Status:** 2026-12-25. Decided, not built. [`D-SCH1`](#D-SCH1) through [`D-SCH4`](#D-SCH4) are the designer's decisions, written from an operator request; the owner may overturn any of them. Claims about the tree were checked on 2026-12-25, by reading the named functions, on a tree that contains `8647140a`. That commit is a narrower fix for the same loop. This design replaces two parts of it, listed in [Section 1](#1-what-happens-today).

> **In short.** An answered conflict stores the commit the worker had when it objected. Staging tries to rebase that commit onto the trunk that holds the answer. If the rebase conflicts, that commit must not be tried again, but the answer has still not reached a worker. This design marks the commit as spent. The answer goes back to the queue without it, and the next run starts from the current trunk with the answer still in its brief. Today the conflict stays `closed` with the commit still in it, which stops the common loop but leaves the gaps in [Section 1](#1-what-happens-today).

**Needs your ruling:** None. [Landing principles Section 4](./landing-principles.md#4-every-outcome-is-state-changing) already forbids returning an item to the queue in the same state, and [`D-JL10`](../reference/tillr-judge-and-lifecycle.md#D-JL10) already rules out fixing this with an attempt count.

**Terms:**

- **Stored head** *(coined here)*: the commit an answered conflict would put back on the lane. It is `ObjectorHeadSHA` or `DesignBranchHeadSHA` on the `item.conflict` record.
- **Spent head** *(coined here)*: a stored head whose rebase conflicted in staging after this answer was first recorded. [Section 2](#2-when-a-head-is-spent-d-sch1) gives the exact test.
- **Claim:** the store write that starts a dispatch, before staging prepares the lane.
- **Convergence epoch:** the span over which the mechanic counts refusals, defined in [the mechanic design](./tillr-mechanic-escalation.md).

---

## 1. What happens today

1. **The claim closes the conflict.** For a build dispatched against an answer, the claim in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) requires the conflict to still be `answered`, then writes `closed`. A `closed` conflict followed by a `conflict-answered` dispatch is therefore the normal order for every answer. It does not mean that something else closed the conflict while the dispatch waited.
2. **Staging restores the stored head.** `stageDispatches` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) reads the stored conflict and copies its head into `spec.KeptHeadSHA`, unless the plan set `ConflictAnswerOnTrunk`. `restageAnsweredConflict` in [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) then rebases it onto the answer.
3. **A conflict there leaves the conflict `closed`.** `routeConflict` preserves the commit, resets the lane and records the refusal. The same transaction calls `retireConflictedSuccessor` in [`tools/tillr-drain/drain/unlaunched_claim.go`](../../tools/tillr-drain/drain/unlaunched_claim.go). Since `8647140a`, that goes through `retractConflictClaimEffects`, which undoes the claim but leaves the conflict `closed`, with the failed commit still in it.
4. **The planner then builds from trunk.** Also since `8647140a`, `readRebaseConflictObjectors` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) finds a refusal that names the conflict's stored head. For such an item the planner clears `NodeBaseSHA` and sets `ConflictAnswerOnTrunk`.
5. **The repeat stop does not catch the loop.** [`D-RCPB2`](./rebase-conflict-pair-backoff.md#D-RCPB2) stops a repeat of the same commit on the same target. A new target makes a new pair.

**What `8647140a` leaves open:**

- **The record says the answer was used when it was not.** `closed` means a build took the answer, but no run launched. The planner sets `ConflictID` only for an `answered` conflict, so the next dispatch is no longer an answered-conflict dispatch. Whether the item is dispatched at all then depends on the retry rules for its latest run.
- **The trunk restart outlives its purpose.** The failed commit stays in the `closed` record, so step 4 matches on every later decision for the item. A verify or gate return sets `NodeBaseSHA` to the worker's latest commit, and step 4 then clears it.
- **A plan made before the refusal is not checked.** Neither the claim nor staging asks whether the stored head already failed. They rely on what the plan says.
- **The refusal count has two rules.** `resetsEpoch` in [`tools/tillr-drain/internal/mechanic/readings.go`](../../tools/tillr-drain/internal/mechanic/readings.go) now ignores an `answered` event that directly follows `closed` for the same conflict. `currentMechanicReadings` in [`tools/tillr-item/item/mechanic_readings.go`](../../tools/tillr-item/item/mechanic_readings.go) still resets on every `answered` event, so `tillr item show` can disagree with the drain. The drain's rule also ignores a new answer that directly follows `closed`, and resets for a repeated answer that follows another `answered` event.

**What this design replaces.** The build changes both of these on purpose, along with the test assertions that hold them in place:

| Part of `8647140a` | Replaced by |
| :--- | :--- |
| A staging conflict leaves the conflict `closed` with its stored head | [`D-SCH2`](#D-SCH2): the conflict returns to `answered` without that head |
| An `answered` event is ignored when that conflict's previous status is `closed` | [`D-MC11`](./tillr-mechanic-escalation.md#D-MC11): it is ignored when the same answer was recorded before |

The aim of `8647140a` is kept: a failed commit is not replayed, and a repeated answer does not reset the count.

---

## 2. When a head is spent (`D-SCH1`)

A stored head is spent when a `drain.refusal` event exists for the item with all of these:

- `step` is `conflict`;
- `rebase_node_base_sha` equals the stored head;
- its sequence number is higher than that of the first `answered` event for the same answer.

"The same answer" uses the answer identity in [`D-MC11`](./tillr-mechanic-escalation.md#D-MC11), so there is one definition of it.

The third condition protects the worker's commits. A commit can conflict, go to design, and come back with an answer that makes it fit. That earlier conflict must not stop the first replay after the answer. A new answer also gets one replay of its own.

The test reads only stored events, so it gives the same result after a restart. It does not look at `head_sha`, because an ordinary landing conflict sets that field too.

The planner, the claim and staging share one function for this test, and it replaces the query in `readRebaseConflictObjectors`. The caller passes in the commit to check. The function must not take it from the latest conflict record, because [Section 3](#3-what-the-drain-does-with-a-spent-head-d-sch2) empties that field.

---

## 3. What the drain does with a spent head (`D-SCH2`)

1. **The answer reopens without the head.** When a claim with a `ConflictID` is retired because its input conflicted, `undoClaimedConflict` writes the conflict back to `answered` on `build`, with `ObjectorHeadSHA` and `LastTakeInSHA` empty. This replaces the branch in `retractConflictClaimEffects` that leaves it `closed`. The rest of the record stays, including the answer. Both the planner and staging require a non-empty `ObjectorHeadSHA` before they restore either stored head. This applies to both callers of `retireConflictedSuccessor` that handle a fresh conflict: `writeConflictRefusal` and `holdRepeatedRebaseConflict`.
2. **The claim ignores a spent base.** If a planned `conflict-answered` dispatch has a spent head as its `NodeBaseSHA`, the claim uses current trunk instead. This covers a plan made before the refusal, and an `answered` record written before this change. The claim does not decline the plan, because the planner would offer the same one again.
3. **Staging ignores a spent head.** `stageDispatches` treats a spent stored head as absent, so `KeptHeadSHA` and `KeptItemBaseSHA` stay empty. `restageAnsweredConflict` then stages from trunk, as it already does when there is no kept head.
4. **The planner's trunk restart covers only the answer's own dispatch.** The planner clears `NodeBaseSHA` for a spent head only when the decision has a `ConflictID`. A later verify or gate return keeps the worker's latest commit as its base, even when an older drain left a `closed` record with the spent head in it.
5. **A failed lookup holds the item.** If staging cannot read the events that decide whether a head is spent, it uses the existing `stage-failed` hold. If the planner or the claim cannot read them, it returns the error and writes no claim. Neither guesses.

The conflict goes back to `answered` and does not stay `closed`, because the answer has not reached a worker yet. With `answered`, the next plan is again a dispatch for that answer, and it does not depend on the retry rules for whichever run is latest. The next claim closes the conflict again and the run launches from trunk. The old loop cannot return this way, because the reopened record no longer holds the commit that caused it.

**Ordinary cancellation does not change.** If staging stops for another reason, such as a lane that refuses the run, nothing was replayed and the head is not spent. The answer returns with its stored head, and the worker's commits are replayed next time.

---

## 4. What must stay as it is (`D-SCH3`)

- **Evidence.** Dropping the head from the conflict record deletes no commit or ref. `refs/tillr/runs/<run>` and `refs/tillr/preserved/<run>` keep pointing where they did, and the refusal event still names the commit.
- **Safe holds.** If preserving the commit fails, `routeConflict` holds the item with `ReasonPreserveFailed`. If resetting the lane fails, it holds with `ReasonSettleFailed`. Both happen before the refusal is recorded, so the head is not spent and the item stays held until the fault clears.
- **The repeat stop.** [`D-RCPB1`](./rebase-conflict-pair-backoff.md#D-RCPB1) through [`D-RCPB5`](./rebase-conflict-pair-backoff.md#D-RCPB5) keep their rules.

---

## 5. Build scope and tests (`D-SCH4`)

Build this together with [`D-MC11`](./tillr-mechanic-escalation.md#D-MC11). Reopening the answer writes one more `answered` event, so the epoch rule has to land with it. The build starts from the tree with `8647140a` in it and changes that commit's code and tests where the table in [Section 1](#1-what-happens-today) says so. That is part of this work, not a conflict with it.

**Code:**

- [`unlaunched_claim.go`](../../tools/tillr-drain/drain/unlaunched_claim.go), [`pass.go`](../../tools/tillr-drain/drain/pass.go) and [`loop.go`](../../tools/tillr-drain/drain/loop.go) in `tools/tillr-drain/drain/`, for the reopening, claim and staging rules in [Section 3](#3-what-the-drain-does-with-a-spent-head-d-sch2). Add no new non-test `.go` file there, because `TestArchitecture` limits that directory.
- [`plan.go`](../../tools/tillr-drain/internal/planner/plan.go) in `tools/tillr-drain/internal/planner/`, for the planner rule. The shared spent-head function goes in this package, which `drain` already imports.
- [`tools/tillr-item/item/mechanic_readings.go`](../../tools/tillr-item/item/mechanic_readings.go) and [`tools/tillr-drain/internal/mechanic/readings.go`](../../tools/tillr-drain/internal/mechanic/readings.go), for the epoch rule. The answer identity lives in `tools/tillr-item/item/`, and the spent-head function uses it too.
- Run `just pack-sync` to update the mirror under `yolo-packs/tillr/`.

**Regression test, written first,** in [`tools/tillr-drain/drain/trunk_green_test.go`](../../tools/tillr-drain/drain/trunk_green_test.go), beside `TestStagePrepareConflictAnsweredPlannerRetriesOnTrunkOnce`:

1. Record an answered conflict whose stored head conflicts with trunk. Give the item a later finished run, so the refusal is not on its latest run.
2. Plan and claim the dispatch, and check that the conflict is `closed`. Reload the loop from the store, then stage. Expect one conflict refusal, a conflict that is `answered` with no `ObjectorHeadSHA`, and both evidence refs at the old head.
3. Advance the trunk, then plan, claim and stage again. Expect the run to be staged at the new trunk, with no second refusal and the conflict `closed`.
4. Repeat step 3 from an `answered` record that still names the spent head, as an older drain would have left it. Expect the same result.
5. Check that `non_converging_refusals` was not reset by the reopened answer, and that `tillr item show` reports the same count.

**Other tests:**

- `TestStagePrepareConflictAnsweredPlannerRetriesOnTrunkOnce` now fails with "stage conflict reopened the answered row" unless the conflict is `closed` with its head. Change it to expect `answered` with an empty `ObjectorHeadSHA`, and plan the next build from that record instead of recording the answer again by hand.
- Add a claim test for a plan made before the refusal: its `NodeBaseSHA` is the spent head, and the claim uses current trunk.
- Add a planner test for a `closed` record that still names a spent head: a later verify or gate return keeps the worker's latest commit as `NodeBaseSHA`.
- Add epoch tests for both readers: the same answer recorded again does not reset, with or without a `closed` event between the copies, and a new answer directly after `closed` does. `TestClosedConflictRollbackDoesNotResetEpoch` in [`readings_test.go`](../../tools/tillr-drain/internal/mechanic/readings_test.go) agrees with this rule and stays.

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
| <a id="D-SCH2"></a>`D-SCH2` | **Return the answer to the queue without its spent head, and have the claim and staging use current trunk in its place.** This replaces the rule in `8647140a` that leaves the conflict `closed` with its head. | Leaving the conflict `closed`, as `8647140a` does: it records an unused answer as used, leaves the next build to the retry rules, and keeps the spent head where it clears the base of later verify and gate returns. Dropping every dispatch whose conflict is `closed`, which would drop every answered build. | 2026-12-24, reconciled with `8647140a` 2026-12-25, designer | No |
| <a id="D-SCH3"></a>`D-SCH3` | **Keep the evidence refs, and keep the existing holds for preservation and reset failures.** | Deleting the refs once the head is spent, or continuing after a failed preservation. | 2026-12-24, designer | No |
| <a id="D-SCH4"></a>`D-SCH4` | **Build this and `D-MC11` as one change, with one regression test over the whole event order.** | Two changes. The dispatch fix writes an `answered` event that resets the count until the epoch rule lands. | 2026-12-24, designer | No |
