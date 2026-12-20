---
title: "Retry clears an operator hold on a conflict's design run, and where a conflict-design answer starts"
status: draft
stage: DESIGN
updated: 2026-12-20
tags:
  - tillr
  - drain
  - conflict-answer
  - retry
  - design
summary: "A design answer run that ends OBSTACLE: tooling leaves its item behind an operator obstacle hold that names `tillr drain retry --run <design run>` as its mover, while the retry face refuses it as the ordinary design wait: the settlement leaves the conflict awaiting, waiting on design and naming that run, with no owner or whale wait, no clearable fault and no node hold. D-CDHR1 lets that retry clear the hold, on a conflict that is raised or awaiting on the named run, and raise the conflict for the next design dispatch. Whether a conflict-design answer node always starts on the current trunk instead of the objector's head is the owner's call, OQ-CDHR1."
next: "Build D-CDHR1 (the retry part). Answer OQ-CDHR1 before the staging part is built."
depends-on:
  - landing-principles.md
  - tillr-graph-is-the-path.md
  - conflict-answer-write-scope-base.md
  - invalidate-stale-donor-on-trunk-update.md
  - ../reference/tillr-judge-and-lifecycle.md
vantage:
  status-chip: true
---

# Retry clears an operator hold on a conflict's design run, and where a conflict-design answer starts

**Status:** 2026-12-20. Draft. Nothing here is built. Tree claims were checked on `a351ca1d`; the conflict state a tooling settlement leaves was checked again on `e6017e67`. [`D-CDHR1`](#D-CDHR1) is the designer's decision, from an operator-filed request, and the owner may overturn it. On 2026-12-20 the designer widened it from `raised` conflicts only to `raised` or `awaiting` ones, after a build run's reproduction showed the settlement leaves the conflict `awaiting`. [`OQ-CDHR1`](#OQ-CDHR1) waits for the owner.

> **In short.** An operator request names two faults on a conflict-design run. The first is a deadlock. A design answer run that ends `OBSTACLE: tooling` puts its item behind an obstacle hold. That hold tells the operator to retry the design run, but the retry face refuses it. The settlement leaves that conflict `awaiting`, waiting on `design` and naming the design run, with none of the conditions under which the face already accepts a retry, so the face reads it as the ordinary design wait. The fix fits the rules already in force, so it is decided here as [`D-CDHR1`](#D-CDHR1). The second fault asks that every answer node start cleanly on the current trunk. That would overturn the recorded direction that a design answer commits on the item's branch, so it is left to the owner as [`OQ-CDHR1`](#OQ-CDHR1).

**Why it matters.** A hold whose named mover is refused has no exit. [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) forbids that.

**Needs your ruling:** [`OQ-CDHR1`](#OQ-CDHR1), where a conflict-design answer node starts.

**Reads with:** [Landing principles](./landing-principles.md), [the item graph](./tillr-graph-is-the-path.md) (rules R8 and R11), [conflict-answer `write_scope` base](./conflict-answer-write-scope-base.md) ([`D-CAW1`](./conflict-answer-write-scope-base.md#D-CAW1)), [invalidating stale donors](./invalidate-stale-donor-on-trunk-update.md) ([`R-ISD1`](./invalidate-stale-donor-on-trunk-update.md#R-ISD1)), and [how a design run's ending moves its conflict](../reference/tillr-judge-and-lifecycle.md#43-how-a-design-runs-ending-moves-its-conflict-d-jl9).

---

## 1. Diagnosis

Checked on `a351ca1d`, 2026-12-18, by reading the named functions.

1. **The hold names a retry.** When a design answer run reports a complete `OBSTACLE: tooling`, the loop holds the item behind an obstacle hold. It does not dispatch the design seat again. The test `TestADesignAnswerNamingToolingObstacleIsHeldNotRedispatched` in [`tools/tillr-drain/drain/conflict_answer_tooling_test.go`](../../tools/tillr-drain/drain/conflict_answer_tooling_test.go) asserts this. For the `tooling` kind, `NewHold` in [`tools/tillr-drain/obstacles/read.go`](../../tools/tillr-drain/obstacles/read.go) sets `Mover` to `operator` and ends `Action` with `repair tooling and retry run <run>`. The `seat` and `definition` kinds are also `operator` holds, and each of their actions names `retry run <run>`.
2. **The retry face refuses it.** `AuthorizeDesignRetry` in [`tools/tillr-drain/internal/desk/design_retry.go`](../../tools/tillr-drain/internal/desk/design_retry.go) answers a retry that names one of the conflict's design runs (`DesignRunsOf`) by walking one `switch`. In order:
   - A triage conflict (`TriageVersion` set) is refused; the owner moves it. This branch calls `obstacles.HasLanded` only to word the remedy.
   - A conflict with status `owner` or `whale`, or a `raised` or `awaiting` one waiting on `owner` or `whale`, is accepted when `DesignRunID` is the named run. When the conflict names a different design run, the refusal names the command for that run.
   - A `raised` or `awaiting` conflict is accepted when the item has an active `resume-failed`, `settle-failed`, `judge-unreadable` or `node-answer-unread` fault (`clearableFault`). It is also accepted when `isDesignNodeFailedHold` finds a node hold on the named run: a `node-failed` hold, or a `run-unjudged` hold that the retry acknowledges as unjudged.
   - Any other `raised` or `awaiting` conflict is the ordinary design wait. It is refused with `No retry command is accepted: the loop moves.` (or with the landed-blocker refusal, when an independent wait's blocker has landed).
   - Any other status is refused as no longer held by the run.

   No branch reads the item's active obstacle holds (`obstacles.Read`). So a `raised` or `awaiting` conflict waiting on `design` whose item sits behind an operator obstacle hold falls into the ordinary design wait and is refused.

   **The state a tooling settlement leaves.** Checked on `e6017e67`, 2026-12-20. When the planner dispatches the design seat, it records the conflict as `awaiting` with `DesignRunID` naming the dispatched run (the dispatch branch in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) that sets `c.Status, c.DesignRunID = "awaiting", d.RunRequest.RunID`). When that run reports a complete `OBSTACLE: tooling`, `recordObstacleHold` in [`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go) appends one `drain.obstacle-hold` event (`obstacles.HeldKind`) and does not write the conflict. So after settlement the conflict is still `awaiting`, waiting on `design`, with `DesignRunID` naming the design run, and the retry is refused with the words "is awaiting, waiting on the settlement of design run". A build run on the filed request reproduced this with a test that settles the tooling report and then retries; its earlier test had set the conflict to `raised` by hand, so it passed while the real retry was refused. The request's words describe the conflict as `raised` and quote the `raised` refusal. Both states are handled the same way below.
3. **The rule it breaks.** [Section 4.3 of the lifecycle reference](../reference/tillr-judge-and-lifecycle.md#43-how-a-design-runs-ending-moves-its-conflict-d-jl9) names `tillr drain retry --item <id> --run <design run>` as one of the events that move a conflict. Landing principle 13 requires a hold's named mover to be one that can still act. Here the item waits on a design dispatch the hold prevents, and on a retry the face refuses.
4. **Where the answer node starts.** `stageDispatches` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) stages every dispatch from `baseSHA`, which is the trunk commit `mainSHA` except for trunk fixers and disabled repairs. A conflict-design answer then takes one of four paths, checked in this order:
   - **A continuation** (`DesignContinuationFrom` set) resumes the designer's session (`spec.SessionID`) on the designer's own branch head (`spec.DesignContinuationHead`). It is not checked against the objector head.
   - **A fresh answer on an eligible conflict.** Eligible means `BlockConflict` is set, `TriageVersion` is empty, `ObjectorHeadSHA` is set, and `conflictAnswerSkipsObjectorHead` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) answers false. The branch first runs an ancestry probe, but only when the repository root and `mainSHA` are known and `ObjectorHeadSHA` differs from `mainSHA`. When `containsCommit` then finds the objector head inside `mainSHA`, the branch sets `ConflictAnswerOnTrunk`, clears `NodeBaseSHA` if it names the objector head, and keeps nothing, so the node starts on `baseSHA`. Otherwise the skip helper is asked again and still answers false. The node then starts on the objector's head (`spec.KeptHeadSHA = decision.BlockConflict.ObjectorHeadSHA`, with `spec.KeptItemBaseSHA` from `LastTakeInSHA`, or `mainSHA` when that is empty). That includes an objector head exactly equal to `mainSHA`, which the probe skips. A real objector head carries the worker's build commits, so files outside the design seat's write fence are in the worktree. [`D-CAW1`](./conflict-answer-write-scope-base.md#D-CAW1) keeps the fence diff limited to the designer's own commits.
   - **A fresh answer the skip rule sends to `baseSHA`.** Before staging, `conflictAnswerSkipsObjectorHead` answers true when the objector head carries no build commit (`objectorHeadStale`: it equals `LastTakeInSHA`), when the previous design candidate was refused with a landing conflict, or when the decision already has `ConflictAnswerOnTrunk` set. The eligible branch is then not taken, and nothing is kept.
   - **A triage conflict** (`TriageVersion` set), or a conflict with no `ObjectorHeadSHA`, also keeps nothing and starts on `baseSHA`.
   - **The `NodeBaseSHA` clear.** When the eligible branch is not taken, a separate branch clears `NodeBaseSHA` for a `conflict-answer` workflow. It needs all of: `BlockConflict` set, `DesignContinuationHead` empty, `NodeBaseSHA` equal to `ObjectorHeadSHA`, and either `TriageVersion` set or `conflictAnswerSkipsObjectorHead` true. So it covers triage conflicts and the skip rule's cases. A missing `ObjectorHeadSHA` is not itself a reason to clear.
5. **The recorded direction.** [The item graph](./tillr-graph-is-the-path.md#1-the-direction-and-the-rules) restates the owner's direction as "A design answer commits on the item's branch, so the worker that asked resumes from it and the answer cannot be out of date for that worker". Its rule R11 says the same. [`R-ISD1`](./invalidate-stale-donor-on-trunk-update.md#R-ISD1) is the owner's ruling, quoted verbatim, that "stale donor branches are discarded when a conflict-answer or plan update lands on trunk". Its design is accepted but not built. It drops only automatic carry-over onto the next build attempt, and only a donor that `DonorPredatesTrunkUpdate` proves stale. A donor that is still current is kept, and an explicit operator retry still restores kept work as [`D-JL38`](../reference/tillr-judge-and-lifecycle.md#D-JL38) says. That design leaves the answer node's own staging untouched.

---

## 2. A retry clears an operator obstacle hold on a conflict's design run (`D-CDHR1`)

`AuthorizeDesignRetry` gains one accepting case. All of the following must hold:

- the conflict is `raised` or `awaiting`, waiting on `design`;
- when it is `awaiting`, its `DesignRunID` is the design run the retry names (the state a tooling settlement leaves, [Section 1](#1-diagnosis) item 2). This run match limits only the new case. It does not limit the existing branches: `clearableFault` still accepts an `awaiting` conflict for any of its design runs, whatever its `DesignRunID`;
- the item has an active obstacle hold (`obstacles.Read`) whose `Mover` is `operator`;
- that hold's `RunID` is the design run the retry names, and that run is one of the conflict's design runs (`DesignRunsOf`).

Then, in the same transaction, the face appends one `drain.obstacle-hold-cleared` event (`obstacles.ClearedKind`, with an `obstacles.ClearPayload` naming the item, the run and the reason `design-retry`). It then raises the conflict again exactly as the `clearableFault` case does: status `raised`, waiting on `design`, `DesignRunID` empty, with one `drain.retry.design` event and no `retries` row. The planner's next pass dispatches the design seat.

The new case sits beside the existing accepting branches in [Section 1](#1-diagnosis) item 2. It does not replace them. Three things stay as built:

- Every existing accepting branch stays: owner and whale conflicts naming the run, `clearableFault`, and node holds found by `isDesignNodeFailedHold`.
- The ordinary design wait is still refused with `No retry command is accepted: the loop moves.` That is a `raised` or `awaiting` conflict waiting on `design` with none of those branches and no operator obstacle hold on the named run. When no existing branch accepts, an `awaiting` conflict whose `DesignRunID` names a different run than the retry is not accepted by the new case either, even with an operator obstacle hold, and is refused as today: that run's settlement moves it. The existing refusal tests in [`tools/tillr-drain/drain/design_retry_test.go`](../../tools/tillr-drain/drain/design_retry_test.go) and [`tools/tillr-drain/internal/desk/design_retry_test.go`](../../tools/tillr-drain/internal/desk/design_retry_test.go) stay green.
- Holds whose mover is `owner` or `drain` are not this case's to clear. The request names operator holds only.

The new case is checked only where the ordinary design wait is refused today, after every existing accepting branch. So an existing branch still accepts exactly as it does now. For example, the `clearableFault` branch accepts any of the conflict's design runs without matching an obstacle hold's run, and that stays. Only when no existing branch accepts, and an operator obstacle hold names a newer design run than the one the retry names, is the retry refused. That refusal names the command for the hold's run, as the existing stale-run refusal does.

The regression test is written first and seen failing. It settles a design answer run that reports `OBSTACLE: tooling` (the fixture and report used by `TestADesignAnswerNamingToolingObstacleIsHeldNotRedispatched`), then retries that run. It never sets the conflict's status by hand: it takes the state the settlement leaves, and first asserts that state is `awaiting`, waiting on `design`, with `DesignRunID` naming the run. It then asserts that the retry is accepted, that `obstacles.Read` no longer returns a hold for the item, and that the planner's decision for the item dispatches the design seat with `BlockConflict` set. A second test covers a `raised` conflict with the same operator hold on the named run, the state the request's words describe, and asserts the same acceptance.

**Rejected by the designer:** making the tooling settlement move the conflict to `raised`. The retry face already accepts `awaiting` conflicts in its fault and node-hold branch, so accepting the operator obstacle hold beside them follows the face's own pattern. Changing what a settlement writes would touch every obstacle kind's settlement and the endings in [Section 4.3 of the lifecycle reference](../reference/tillr-judge-and-lifecycle.md#43-how-a-design-runs-ending-moves-its-conflict-d-jl9), which the request does not ask for.

---

## 3. Where a conflict-design answer node starts

The request asks that a conflict-design answer node "always" start "cleanly on current `main` (without carrying stale prior out-of-fence build commits)". Today only one of the four paths in [Section 1](#1-diagnosis) item 4 carries build commits: a fresh answer on an eligible conflict, when the ancestry probe does not send it to `baseSHA` and it starts on the objector's head. A continuation starts on the designer's own branch head, which may itself sit on an objector head. Starting every answer node on the trunk would change the eligible path, and the continuation path whenever it sits on one. Every design answer would then land in trunk mode. The item graph's direction that a design answer commits on the item's branch would then no longer hold. An operator request cannot overturn a recorded owner direction, and no standing ruling chooses between the two. The choice goes to the owner as [`OQ-CDHR1`](#OQ-CDHR1).

The building of this part also needs a reproduction. On `a351ca1d`, no test or record shows an answer node starting on a base other than the four paths in [Section 1](#1-diagnosis) item 4. Whichever option the owner picks, the part's worker writes a failing test from that option's rule.

---

## 4. Open questions

1. 💬 **OQ-CDHR1: Should every conflict-design answer node start on the current trunk tip instead of the objector's head?**

   - **Option A (always the trunk tip, as the request asks):** Every answer node starts on the trunk tip with no build commits. Every design answer lands in trunk mode. Once the stale-donor design is built, a trunk-mode answer is one of the updates its predicate recognizes. Automatic carry-over of a build donor whose base predates that answer would then be dropped on the next build attempt. An explicit operator retry would still restore kept work under `D-JL38`. This overturns the restated direction that a design answer commits on the item's branch, and rule R11.
   - **Option B (the trunk tip only when the objector head is stale):** A new rule. The node starts on the trunk tip when the objector head is stale. Stale means it carries no build commit, it is contained in the trunk tip (including equal to it, which the probe skips today), or it predates a trunk update. "Predates a trunk update" uses the same test as `DonorPredatesTrunkUpdate` in the stale-donor design, which is designed but not built. Otherwise the node starts on the objector head with the latest trunk taken in, as R8 requires. Out-of-fence build commits that are still current stay in the worktree.
   - **Option C (keep what is built):** Keep the paths in [Section 1](#1-diagnosis) item 4 and change nothing else. The staging part of the request is closed as not wanted.

   <!-- vantage: question id=OQ-CDHR1 leaning="Option B: it drops only build commits that are already stale, which is what the request's words describe, and keeps the recorded direction that a design answer commits on the item's branch." -->

   _Leaning:_ Option B. It drops only build commits that are already stale, which is what the request's words describe. It also keeps the recorded direction that a design answer commits on the item's branch.

---

## 5. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-CDHR1"></a>`D-CDHR1` | **Designer's decision, from an operator-filed request; the owner may overturn it.** `tillr drain retry --item <id> --run <design run>` on a `raised` conflict, or an `awaiting` one whose `DesignRunID` is that run, waiting on `design`, clears an active obstacle hold whose mover is `operator` and whose run is that design run. Widened from `raised` only on 2026-12-20, because a tooling settlement leaves the conflict `awaiting`. It then raises the conflict for the next design dispatch. The existing accepting branches of `AuthorizeDesignRetry` are unchanged: an owner or whale wait naming the run, a clearable fault, and a node hold found by `isDesignNodeFailedHold`. The match between an `awaiting` conflict's `DesignRunID` and the named run limits only the new case, never those branches. Only the ordinary design wait with none of those and no such operator hold is still refused. **Rejected:** making the tooling settlement move the conflict to `raised`; a second command for the same act ([lifecycle reference, Section 4.2](../reference/tillr-judge-and-lifecycle.md#42-sending-a-failed-item-again-under-its-own-id-d-jl6-d-jl8)); widening `tillr-drain clear-fault` to obstacle holds; clearing owner or drain holds through this case. | 2026-12-18, designer; widened 2026-12-20, designer | The hold names this retry as its mover. Landing principle 13 requires that mover to be able to act. |
