---
title: "Retry an operator-held conflict design and stage fresh answers from the settled base - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - conflict-design-retry-and-answer-staging.md
summary: "Implement D-CDHR1 by letting a conflict-design retry clear the matching operator obstacle hold and raise the conflict, then implement D-CDHR2 by routing stale fresh-answer objector heads to trunk while keeping no-build-commit heads on the existing skip path and holding lookup errors through failStage until explicit recovery."
---

# Retry an operator-held conflict design and stage fresh answers from the settled base - implementation plan

**Design:** [`conflict-design-retry-and-answer-staging.md`](./conflict-design-retry-and-answer-staging.md)

**Tree surveyed at:** `b67716a192f60a63db7d9e253ded613b9c654653` (2026-12-22)

The two decisions in the design are independent behaviors with one delivery invariant: a retry or staging failure must leave the item in a state whose named mover can act. [`D-CDHR1`](./conflict-design-retry-and-answer-staging.md#D-CDHR1) makes the operator hold's named retry accepted; [`D-CDHR2`](./conflict-design-retry-and-answer-staging.md#D-CDHR2) drops proven-stale objector heads at staging and converts an unproven lookup into a durable fault rather than either silently pinning stale work or automatically spinning. No questions remain open.

## Ground truth on HEAD (`b67716a1`)

- **`tools/tillr-drain/internal/desk/design_retry.go` (`AuthorizeDesignRetry`):** accepts owner/whale waits, clearable item faults, design node holds, and tripped retry breakers. It does not read `obstacles.Read`, so a `raised` or `awaiting` conflict waiting on `design` and held by an operator obstacle on the named design run reaches the ordinary-wait refusal.
- **`tools/tillr-drain/internal/desk/design_retry_test.go` and `tools/tillr-drain/drain/design_retry_test.go`:** cover the existing accepting and refusal branches. The new regression must settle a real tooling report before retrying; setting the conflict to `raised` by hand proves only the request's wording, not the `awaiting` state the tooling settlement actually leaves.
- **`tools/tillr-drain/drain/loop.go` (`stageDispatches`):** a fresh eligible conflict answer probes objector-head containment only when the head differs from `mainSHA`. A successful containment probe sets `ConflictAnswerOnTrunk`; a probe error is treated like a negative result. Otherwise the node keeps the objector head and its `LastTakeInSHA`.
- **`tools/tillr-drain/drain/blocked.go` (`conflictAnswerSkipsObjectorHead`):** already sends the no-build-commit case (`ObjectorHeadSHA == LastTakeInSHA`), prior landing-conflict refusal, `OBSTACLE: trunk` no-op, and explicit trunk mode to `baseSHA`. That path is unchanged by the plan.
- **`tools/tillr-drain/internal/lanepool/lane_base.go` (`DonorPredatesTrunkUpdate`):** already owns the second staleness proof: landed answer, rewrite-call, `body_ref`, and `design_doc` / companion-plan updates. The staging slice calls it rather than duplicating any of those queries.
- **`tools/tillr-drain/drain/loop.go` (`failStage`):** ordinary stage failures already route to `holdStageFailed`, retract the unlaunched claim, and create a durable `stage-failed` fault. Typed `PreserveHoldError` and store-read failures retain their existing fault reasons. The planner holds an item while that fault is active; it does not automatically re-dispatch it.

## Delivery boundaries

- The retry slice may add obstacle lookup and clearing only around `AuthorizeDesignRetry`; it must not widen `tillr drain clear-fault` to obstacle holds, clear owner/design/drain-moved holds, or change obstacle settlement.
- The staging slice is only for a **fresh eligible** conflict-answer: no continuation, no triage conflict, no conflict without an objector head, and no existing `conflictAnswerSkipsObjectorHead` case enters the new lookup branch.
- Do not silently read a lookup error as `(false, nil)`. `stageDispatches` must call the existing `failStage` path, then stage no decision.
- Do not automatically retry after a lookup failure. The next planner pass must see the active durable fault and dispatch nothing until the operator uses the fault's existing retry or `clear-fault` recovery.
- Keep the no-build-commit path exactly where it is now. `ObjectorHeadSHA == LastTakeInSHA` remains a pre-eligible skip reason and is not moved into the new contained-head branch.
- Source and tests changed under `tools/tillr-drain/` require the matching `yolo-packs/tillr/` mirror and `just pack-sync` in the same task/commit. Do not add a new domain `.go` file under `tools/tillr-drain/drain/`.

## Tasks

### Task cdhr1: Clear a matching operator obstacle and raise the conflict for retry

Add a final accepting case beside the existing branches in `AuthorizeDesignRetry` in [`tools/tillr-drain/internal/desk/design_retry.go`](../../tools/tillr-drain/internal/desk/design_retry.go). The case applies only when the conflict is `raised`, or is `awaiting` and names the requested run in `DesignRunID`; it is waiting on `design`; `obstacles.ReadForItems` (or the equivalent existing obstacle reader) reports an active hold for the item whose `Mover` is `operator`; and the hold's `RunID` is the requested run, which is already required to belong to `DesignRunsOf`. Read the hold only for the new fallback, after the existing owner/whale, clearable-fault, node-hold, and breaker branches, so none of their current behavior changes.

On acceptance, append `drain.obstacle-hold-cleared` with an `obstacles.ClearPayload` for the item and run and reason `design-retry`, in the same transaction that records the existing `drain.retry.design` event and raises the conflict (`status=raised`, `waiting_on=design`, empty `DesignRunID`). Do not create a `retries` row. A stale awaiting `DesignRunID`, an obstacle hold on another run, and holds moved by an owner, design seat, or drain continue to be refused.

Write the regressions first in the existing desk and drain test files. One end-to-end test must use the fixture/report from `TestADesignAnswerNamingToolingObstacleIsHeldNotRedispatched`: settle `OBSTACLE: tooling`, assert the resulting conflict is `awaiting` on `design` and names that design run, call `tillr drain retry` through the normal authorization path, assert the active obstacle hold is gone, and assert the next planner pass returns a `BlockConflict` design dispatch. Add the second state-table case with a `raised` conflict and the same hold. Keep the existing ordinary-wait and stale-run refusal assertions green, and add mismatched hold-run and non-operator mover controls.

Make the precedence explicit in the state table: under the new operator-hold branch, a `raised` conflict accepts only with the matching run's operator hold; an `awaiting` conflict accepts the new case only when `DesignRunID`, the hold run, and the requested run are all equal. An `awaiting` conflict naming a different run remains eligible only for an existing branch (for example, `clearableFault`), never for the new operator-hold branch. The tests must distinguish `accepted by an existing branch` from `accepted by the obstacle-hold branch` so a broad refactor cannot erase that run match later.

This task implements [`D-CDHR1`](./conflict-design-retry-and-answer-staging.md#D-CDHR1), including its deliberate rejection of changing tooling settlement to `raised`.

- **After:** none
- **Seat:** `build`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./internal/desk -run '^TestAuthorizeDesignRetry.*' && go -C tools/tillr-drain test -timeout 60s ./drain -run '^Test(ADesignAnswerNamingToolingObstacleIsHeldNotRedispatched|ADesignAnswerToolingObstacleRetryRaisesNextDesignDispatch)$' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && just pack-sync && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** A matching active obstacle hold with mover `operator` is cleared in the retry transaction when a `raised` conflict or the named-run `awaiting` conflict is waiting on `design`; the conflict is raised for a fresh design dispatch and no `retries` row is written.
  - **c2:** The regression begins from the actual tooling-settlement `awaiting` state, and a planner assertion proves the next pass dispatches design; a separate `raised` case proves the originally described state as well.
  - **c3:** Existing owner/whale, clearable-fault, node-hold, and breaker branches remain accepted exactly as before; ordinary waits, mismatched run IDs, and non-operator holds remain refused.
  - **c4:** Source and pack mirror are synchronized, and the named tests plus architecture check pass.

### Task cdhr2: Prove fresh-answer staleness and hold lookup failures until recovery

In [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), replace the eligible conflict-answer containment probe with the ordered [`D-CDHR2`](./conflict-design-retry-and-answer-staging.md#D-CDHR2) rule. Preserve the pre-eligible behavior in `conflictAnswerSkipsObjectorHead`: no-build-commit, landing-conflict, `OBSTACLE: trunk`, and already-trunk-mode decisions never enter this branch.

For a fresh eligible decision, Check 1 first proves the head equal to or contained in `mainSHA`; equal is true without a probe, while an unequal head uses the existing `containsCommit` helper. Only after `(false, nil)` and only with a configured store, Check 2 reads the store and calls `lanepool.DonorPredatesTrunkUpdate`. Supply `LastTakeInSHA` as `donorBase`, or when it is empty compute `git merge-base ObjectorHeadSHA mainSHA`; a missing/empty merge base is an error. If either check returns `(true, nil)`, take the existing contained-head path: set trunk mode on decision and spec, clear a matching `NodeBaseSHA`, keep no head, reset a warm node-0 worktree as already implemented, and stage on `baseSHA`. If both checks return `(false, nil)`, retain the existing item-branch path on `ObjectorHeadSHA` and `LastTakeInSHA` (or the existing `mainSHA` fallback).

Every Check 1 or Check 2 lookup failure must be wrapped with the item, objector head, and underlying error and sent through `failStage` with `continue`: no staged decision is returned for that item. Keep `failStage`'s current classification: ordinary errors become `stage-failed`; store-read and typed `PreserveHoldError` reasons remain distinct; operator stop, cancellation, `SQLITE_BUSY`, and configured storeless behavior continue to propagate exactly as today. Do not add an automatic next-pass retry or a second implementation of `DonorPredatesTrunkUpdate`.

Extend [`tools/tillr-drain/drain/conflict_answer_stale_objector_test.go`](../../tools/tillr-drain/drain/conflict_answer_stale_objector_test.go) and the existing stage-fault fixtures. Add focused tests for: equal-to-trunk; contained-in-trunk; stale by a landed update for a donor whose base is `LastTakeInSHA`; the same proof with an empty `LastTakeInSHA` and merge-base fallback; current item-branch donors retained; and the pre-eligible no-build-commit case staying on the skip path without running either eligible lookup. The current objector and stale trunk-update cases must assert both the staged head and `ConflictAnswerOnTrunk` / `KeptHeadSHA` / `NodeBaseSHA` state.

Add the error regression as a three-pass assertion, not a first-pass-only assertion. On Pass 1 inject a Check 1 or Check 2 error and assert zero staging, a durable fault containing the item/run/objector/error, and a retracted claim leaving the conflict `raised`, waiting on `design`, with `DesignRunID` empty. On Pass 2, before recovery, assert the planner dispatches nothing because the fault is active. Repair the cause and, on one path, retry the unstarted run; on a sibling assertion, clear the fault with `clear-fault`. Pass 3 must then dispatch and stage design successfully. Exercise both the ordinary `stage-failed` mover and at least one typed/store fault control so the recovery wording is not inferred from unrelated tests.

- **After:** cdhr1
- **Seat:** `build`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./drain -run '^Test(StageDispatchesConflictAnswer(AtOrContainedInTrunk|DonorPredatesLandedTrunkUpdate|KeepsCurrentObjectorHead|NoBuildCommitUsesSkipPath|LookupErrorHoldsUntilExplicitRecovery))$' && go -C tools/tillr-drain test -timeout 60s ./internal/lanepool -run '^TestDonorPredatesTrunkUpdate.*' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && just pack-sync && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Equal or trunk-contained fresh-answer objector heads and donors proved stale by `DonorPredatesTrunkUpdate` stage on `baseSHA` in trunk mode with matching `NodeBaseSHA` cleared and no kept head.
  - **c2:** A current donor remains on `ObjectorHeadSHA`, while no-build-commit heads stay on the existing pre-eligible skip path; continuations, triage conflicts, and missing objector heads retain their current behavior.
  - **c3:** Check 1 and Check 2 errors stage nothing, record the existing classified durable fault, retract the claim, and restore a raised conflict; the next pass does not dispatch while the fault remains active.
  - **c4:** Explicit retry of the unstarted `stage-failed` run and `clear-fault` recovery both unblock a later pass, and typed/store-fault recovery keeps its existing mover command.
  - **c5:** Source and pack mirror are synchronized, and the focused behavior, helper, architecture, and parity checks pass.

## Plan verification

The implementation seats should run only the targeted patterns above during iteration. The whole repository/module regression set remains for the landing gate. Before declaring either task complete, inspect `git diff --check` and the staged source/pack parity; do not replace a fault by a silent retry or broad fallback.
