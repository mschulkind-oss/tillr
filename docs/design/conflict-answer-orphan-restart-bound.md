---
title: "Bound consecutive orphaned workflow restarts on conflict-answer nodes structurally"
status: accepted
stage: DECIDED
stage-since: 2026-12-18
updated: 2026-12-18
tags:
  - tillr
  - drain
  - conflict-answer
  - orphan
  - design
summary: "Stops unbounded consecutive orphaned workflow restarts on conflict-answer@v1 nodes (answer and check) with a structural stop on repeat: the first orphan restarts the node once and stamps Decision.OrphanedRestart; a repeated orphan on that restarted run (or on a pure legacy pre-flag -restart orphan chain, while mixed-provenance legacy chains take at most one post-rollout replay stamping OrphanedRestart before halting) settles via ActionSettle and Decision.OrphanedRepeat into ReasonSettleFailed without discarding answer's committed candidate or inventing a numeric retry budget."
depends-on:
  - ../reference/tillr-conflict-answer-check.md
  - ../reference/drain-transitions.md
  - ../reference/operating-rulings.md
  - ./landing-principles.md
  - ./conflict-answer-check-no-verdict.md
vantage:
  status-chip: true
---

# Bound consecutive orphaned workflow restarts on `conflict-answer` nodes structurally

**Status:** 2026-12-18. Decided; implementation has not started. Verified against `099ce6278fd3`. The filed request stands as written without amendment (its words describe the runaway outcome to prevent rather than asking for a numeric retry counter); this document settles the missing design contract. [`D-CAOR1`](#D-CAOR1) through [`D-CAOR4`](#D-CAOR4) in the [Decision Ledger](#5-decision-ledger) are designer's decisions (synthesized from the filed operator request, standing owner rulings, and the existing [`conflict-answer@v1`](../reference/tillr-conflict-answer-check.md) contract), not owner rulings; the owner may overturn any of them.

> **In short.** `pendingDecisionInternal` in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) currently replays an orphaned single-node workflow run without any repeat bound — calling `markRunID(request.RunID, "restart")` whenever `!evaluatorNode(d) || rec != nil`, which always holds for both ordinary `kind: "agent"` stages (`answer` and `check`) of `conflict-answer@v1`. That allows a `conflict-answer@v1` node to loop through 100+ consecutive `-restart` / `-NNN-restart` runs while bypassing `Plan`'s retry circuit breaker and `designRepeatOf`. Under standing owner rulings forbidding numeric attempt counts and forbidding routing routine machinery holds to the owner, a `conflict-answer` node gets a **structural stop on repeat**: at most one consecutive orphaned restart (`Decision.OrphanedRestart = true`), after which a repeated orphan emits `ActionSettle` with `Decision.OrphanedRepeat = true` and settles cleanly into `ReasonSettleFailed` (preserving `answer`'s committed candidate on `check`, closing any stranded `running` row, settling `node_runs` to `fault`, filing a deduplicated drain defect where drain source is present, abandoning the lane, and calling `markExamined`).

**Why it matters.** When a `conflict-answer@v1` node vanishes or loses its runner repeatedly without writing a clean exit-0 or paused terminal record, `procguard` (`tools/tillr-drain/internal/procguard/orphan.go`) or `selfheal` (`tools/tillr-drain/internal/selfheal/orphan_reap.go`) appends `drain.orphaned` (`runhistory.LoopOrphanedKind`). Because `pendingWork` stays `!work.Done`, every subsequent pass enters `pendingDecisionInternal`, which stamps a new `-NNN-restart` run ID without bound and re-enters the `work.Ready` branch (emitting `ActionDispatch` whenever dispatch-scope, release-cutoff, policy, and backend-window gates admit the run) — never reaching fresh planning (`(*planner).decide` / `conflictDecision`), `retry-circuit-breaker`, `designRepeatOf`, or `recordInfrastructureFailure`.

**The shape.** Add `OrphanedRestart` and `OrphanedRepeat` booleans to `Decision` in [`tools/tillr-drain/internal/planner/types.go`](../../tools/tillr-drain/internal/planner/types.go); add `isConflictAnswerWorkflow` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go); add an O(1) structural repeat guard `conflictAnswerOrphanedRestartRepeats` in `pendingDecisionInternal` and a `settleConflictAnswerOrphanedRepeat` settlement branch alongside `d.WorkflowRelease` in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go); clear both flags in `(*Loop).advanceNode`, `(*Loop).recordWorkflowRestart`, and `(*Loop).restartRepeatingNode`; and cover the first-orphan restart, repeat-orphan settlement, legacy `-NNN-restart` cutoff, and `check` candidate preservation in [`tools/tillr-drain/drain/conflict_answer_settle_test.go`](../../tools/tillr-drain/drain/conflict_answer_settle_test.go).

**Cost.** Zero new hold reasons in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), zero new `item.Conflict` fields or enum values, zero extra SQL queries on the `pendingDecisionInternal` hot path, zero workflow JSON changes in [`config/tillr/workflows/conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json), and zero new domain `.go` files in `tools/tillr-drain/drain/` (keeping `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) green).

**Start at [Section 1](#1-diagnosis-and-root-cause)** — how `pendingDecisionInternal` produces 100+ consecutive orphaned restarts on `conflict-answer@v1` while bypassing every existing breaker.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), standing owner rulings already prune every incompatible option without contradiction:
- [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) (owner ruling, 2026-11-17: *"No attempt counts, retry budgets or 'exhausted' states."*) and `D-JL10` (owner ruling, 2026-11-17, in [build commit](../reference/tillr-build-commit.md#why-its-this-way) and [Landing principles Section 5](./landing-principles.md#5-only-verdicts-charge) and [Section 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop)) prune any fixed numeric restart counter (`max_orphan_restarts = N`) in favor of a structural stop on identical repeat;
- [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) (owner ruling, 2026-12-07) explicitly preserves identical-repeat detection as the fast path beneath the per-item 4-failure / 15M-token circuit breaker;
- [Operating rulings Section 1.1](../reference/operating-rulings.md#11-the-whale-is-optional--abolish-operator_next) (owner ruling, 2026-12-02, strengthened 2026-12-03) prunes escalating a routine machinery/orphan fault directly to `owner`, requiring it to settle inside `tillr` (routine defect-escalatable hold); and
- [Drain transition-graph Self-Loop Invariant](../reference/drain-transitions.md#1-the-self-loop-invariant) and [Landing principles Section 4](./landing-principles.md#4-every-outcome-is-state-changing) and [Section 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) require a deterministic state-changing exit with a named mover that frees the lane.

Designer's decisions [`D-CAOR1`](#D-CAOR1)–[`D-CAOR4`](#D-CAOR4) remain open to owner review and overturn.

**Reads with:** [Conflict-answer check (`conflict-answer@v1`)](../reference/tillr-conflict-answer-check.md), [Preserve committed `conflict-answer@v1` candidate when `check` exits without a verdict](./conflict-answer-check-no-verdict.md), [Settle and reap dead-PID finished workflow nodes](./dead-pid-finished-workflow-settlement.md), [Drain transition-graph reference](../reference/drain-transitions.md), [Landing principles](./landing-principles.md), and [Operating rulings](../reference/operating-rulings.md).

---

## 1. Diagnosis and root cause

Verified against [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go), [`tools/tillr-drain/internal/planner/pass.go`](../../tools/tillr-drain/internal/planner/pass.go), [`tools/tillr-drain/internal/drainmodel/run_id.go`](../../tools/tillr-drain/internal/drainmodel/run_id.go), [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), [`tools/tillr-drain/drain/workflow_failover.go`](../../tools/tillr-drain/drain/workflow_failover.go), and [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) at `099ce6278fd3`:

1. `conflict-answer@v1` ([`config/tillr/workflows/conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json)) runs two sequential stages (`len(d.Parallel) == 0`) with normalized runtime `d.Workflow.Name == "conflict-answer"` and `d.BlockConflict != nil`: `answer` (`design`, `access: "write"`) followed by `check` (`review`, `access: "read_only"`).
2. When an in-flight `conflict-answer` node loses its runner or vanishes across a loop restart without a confirmed resumable session (`ResumeAfterRestart == false`) and without a `RunLost` failure reason (`RunLost == ""`), `procguard` (`tools/tillr-drain/internal/procguard/orphan.go`) or `selfheal` (`tools/tillr-drain/internal/selfheal/orphan_reap.go`) appends `runhistory.LoopOrphanedKind` (`"drain.orphaned"`). `ReadPendingHistory` (`tools/tillr-drain/internal/planner/pass.go`) folds that event into `work.Orphaned = true`.
3. On the next pass, because `work != nil && !work.Done`, `Plan` delegates to `pendingDecisionInternal` (`tools/tillr-drain/drain/pass.go`) instead of fresh planning (`(*planner).decide` / `conflictDecision`). Inside `pendingDecisionInternal`:
   - `work.RunLost == ""` skips the `ReasonRunLost` hold guard;
   - `d.Workflow != nil && len(d.Parallel) == 0 && work.Orphaned && !work.ResumeAfterRestart && !work.BoundaryFailed` matches;
   - whenever `len(leases) == 0 && !quotaHeld` and `rec == nil` (or `rec` is neither `run.StatePaused` nor `run.StateExited` with exit code `0`), `pendingDecisionInternal` replays the node without any repeat bound — calling `markRunID(request.RunID, "restart")` whenever `!evaluatorNode(d) || rec != nil` (an evaluator with `rec == nil` retains its ID so its live verdict can be adopted, whereas both tracked `conflict-answer@v1` stages `answer` and `check` are ordinary `kind: "agent"` stages and therefore advance the `-restart` ID on every orphan replay), setting `d.WorkflowRestart = true` and `workCopy.Ready = true, workCopy.Orphaned = false`, and recursing into the `work.Ready` branch (which still evaluates `heldByDispatchScope`, `heldBehindReleaseCutoffByID`, policy, and backend-window guards before emitting `ActionDispatch` when the ready-work gates admit dispatch).
4. `MarkRunID` (`tools/tillr-drain/internal/drainmodel/run_id.go`) parses trailing markers with `SplitRunID`, increments `turns` without clamping, and formats `-restart`, `-002-restart`, `-003-restart`, ..., `-100-restart`, `-101-restart`, ... indefinitely.
5. Because each restart stays inside the same open `pendingWork` chain (`!work.Done`), none of the existing stops ever run:
   - `Plan`'s per-item retry circuit breaker (`tools/tillr-drain/internal/runhistory/repeated_ending.go`) never evaluates an open `pendingWork`;
   - `designRepeatOf` / `routeDesignRepeat` (`tools/tillr-drain/drain/design_repeat.go`) only run when `reportedBlock` settles a finished design run;
   - `unreadReportRepeats` (`tools/tillr-drain/drain/workflow_failover.go`) and `recordInfrastructureFailure` (`tools/tillr-drain/drain/infrastructure_hold.go`) only run inside `Loop.settle` / `settleNode`.

---

## 2. Structural stop on repeated orphaned restarts (`D-CAOR1`)

This settles how the bound is measured without introducing a numeric retry counter, in exact parity with `unreadReportRepeats` (`tools/tillr-drain/drain/workflow_failover.go`), `readonly-reset` (`tools/tillr-drain/drain/workflow.go`), [`D-CA4`](../reference/tillr-conflict-answer-check.md#D-CA4), and [`D-CACB2`](./conflict-answer-check-no-verdict.md#D-CACB2):

1. **Workflow predicate `isConflictAnswerWorkflow(d Decision) bool`:**
   - Add `isConflictAnswerWorkflow(d Decision) bool` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go):
     `d.BlockConflict != nil && d.Workflow != nil && d.Workflow.Name == "conflict-answer"` (reused by `isConflictAnswerNode(d, nodeID)`).
   - Both stages of `conflict-answer@v1` (`answer` and `check`) are governed by this bound.
2. **Explicit provenance fields on `Decision` (`tools/tillr-drain/internal/planner/types.go`):**
   - Add two optional booleans beside `UnreadReportRestart` and `WorkflowRelease`:
     - `OrphanedRestart bool` (`json:"orphaned_restart,omitempty"`): marks that this run is the one orphaned workflow restart a `conflict-answer` node gets after an orphan reap.
     - `OrphanedRepeat bool` (`json:"orphaned_repeat,omitempty"`): marks that `pendingDecisionInternal` detected a repeat orphan on an already-orphan-restarted `conflict-answer` node and routed it to fault settlement instead of dispatching another restart.
3. **O(1) repeat predicate `conflictAnswerOrphanedRestartRepeats(d Decision) bool` (`tools/tillr-drain/drain/pass.go`):**
   - Pure function over `Decision` (zero extra SQL queries on the `pendingDecisionInternal` hot path, preserving [constant-time critical paths](./constant-time-critical-paths.md)):
     1. Return `false` if `!isConflictAnswerWorkflow(d)` or `d.RunRequest == nil`.
     2. Return `true` if `d.OrphanedRestart` is `true`.
     3. **Legacy pre-flag fallback:** call `_, turns, kind := splitRunID(d.RunRequest.RunID)`. Return `true` when `turns >= 1 && kind == "restart" && d.WorkflowRestart && d.InfrastructureFrom == "" && !d.UnreadReportRestart && d.RepeatedCall == nil`. (`-check-blocked` and `-readonly-reset` run IDs do not match `RunIDMarker`'s `failover|restart|fresh|interrupted` suffix and already yield `turns == 0, kind == ""`.)
        - Any pure pre-flag orphan chain (`InfrastructureFrom == "" && !UnreadReportRestart && RepeatedCall == nil`, e.g. `-restart` through `-100-restart`) halts **immediately** on the first orphaned pass after rollout without dispatching another restart.
        - A pre-flag orphan chain originally entered after an unread-report, infrastructure, or repeated-call restart (which still carries `UnreadReportRestart == true`, `InfrastructureFrom != ""`, or `RepeatedCall != nil` because `pendingDecisionInternal` preserves those fields across orphan replay) takes **at most one** post-rollout replay that stamps `d.OrphanedRestart = true`, and halts on the very next orphan — bounding every legacy chain without adding a SQL query or risking a false positive on a genuine first orphan of a non-orphan restart.
     4. Otherwise return `false`.
4. **First orphan vs. repeat orphan in `pendingDecisionInternal` (`tools/tillr-drain/drain/pass.go`):**
   - Cleanly finished runs (`rec != nil && rec.State == run.StateExited && rec.ExitCode != nil && *rec.ExitCode == 0`), paused runs (`rec != nil && rec.State == run.StatePaused`), `work.RunLost != ""` holds, `work.ResumeAfterRestart` continuations, and `quotaHeld` runs keep their exact existing behavior (preserving [dead-PID settle-first](./dead-pid-finished-workflow-settlement.md#21-governing-outcome-settle-the-finished-verdict) and `S13` `ReasonRunLost`).
   - Inside the single-node orphan replay branch, when `isConflictAnswerWorkflow(d)`:
     - **First orphan (`!conflictAnswerOrphanedRestartRepeats(d)`):** perform the existing replay (`request.RunID = markRunID(request.RunID, "restart")`, `d.WorkflowRestart = true`, `d.UnreadFooter = ""`), and set `d.OrphanedRestart = true`.
     - **Repeat orphan (`conflictAnswerOrphanedRestartRepeats(d)`):** do **not** call `markRunID` and do **not** recurse into the `work.Ready` replay branch. Instead emit:
       - `d.From, d.To, d.Action, d.Reason = "running", "held", ActionSettle, ReasonSettleFailed`
       - `d.OrphanedRepeat = true`
       - `d.WorkflowRestart = false`
       - `identifyDecision(&d)` and return `d, nil`.
5. **Flag reset boundaries:**
   - **`(*Loop).advanceNode` (`tools/tillr-drain/drain/workflow.go`):** clear `next.OrphanedRestart = false` and `next.OrphanedRepeat = false` beside `next.WorkflowRestart = false`, `next.UnreadReportRestart = false`, and `next.WorkflowRelease = false` so a healthy `answer` that recovered from one orphan never penalizes `check`.
   - **`(*Loop).recordWorkflowRestart` (`tools/tillr-drain/drain/workflow_failover.go`):** clear `d.OrphanedRestart = false` and `d.OrphanedRepeat = false` whenever a node reaches a real settled non-orphan restart path (`infrastructure`, `unread-report`, `check-blocked`, `readonly-reset`, `interrupted`, `fresh`), because each of those paths already carries its own structural repeat stop and the orphan did not repeat consecutively.
   - **`(*Loop).restartRepeatingNode` (`tools/tillr-drain/drain/repeating_call.go`):** clear `d.OrphanedRestart = false` and `d.OrphanedRepeat = false` beside `d.UnreadReportRestart = false` and `d.InfrastructureFrom = ""` before persisting `nodeAdvancedKind`, because `restartRepeatingNode` copies the current decision directly without calling `advanceNode` or `recordWorkflowRestart`; clearing both flags ensures a node that recovered from an orphan, took a repeating-call fresh restart, and later suffered an unrelated orphan is not treated as a consecutive orphan repeat.

---

## 3. Repeat-orphan settlement, candidate preservation, and recovery (`D-CAOR2`, `D-CAOR3`)

This settles the exhaustion outcome and escalation edge required by [Drain transition-graph Section 1](../reference/drain-transitions.md#1-the-self-loop-invariant), [Operating rulings Section 1.1](../reference/operating-rulings.md#11-the-whale-is-optional--abolish-operator_next), and [`D-CACB1`](./conflict-answer-check-no-verdict.md#D-CACB1):

1. **Claim and examination routing (`tools/tillr-drain/drain/pass.go`):**
   - In the `case ActionSettle, ActionJudge:` claim transaction guard, include `&& !d.OrphanedRepeat` beside `&& !d.WorkflowRelease` so examination claims cleanly even if a stale candidate pointer is present; `d.RunRequest.RunID` is unchanged from `work.Decision.RunRequest.RunID`, so the run-ID identity check passes and `tillr-drain examine` (`tools/tillr-drain/drain/recovery.go`) accepts it as an ordinary `ActionSettle`.
   - In the examination worker, add an `else if d.OrphanedRepeat` branch immediately after `else if d.WorkflowRelease` and **before** `else if d.Action == ActionSettle` (which rejects `rec == nil` with `"lost its terminal record"`). An orphaned run whose face vanished across a restart frequently has `rec == nil`, so handling `d.OrphanedRepeat` before the terminal-record requirement is essential.
2. **Settlement sequence in `(*Loop).settleConflictAnswerOrphanedRepeat(ctx, work, d)` (`D-CAOR2`):**
   1. **Resolve stage ID, `preserveBase`, and `pinHead`:**
      - `stageID` is `d.Workflow.Stages[d.NodeIndex].ID` when `d.NodeIndex` is in range, else `"unknown"`.
      - When `isConflictAnswerNode(d, "check")`: `pinHead = d.NodeBaseSHA` (falling back to `work.BaseSHA`), `preserveBase = pinHead`. `answer`'s committed candidate SHA and `refs/tillr/runs/<answer-run-id>` remain intact.
      - When `isConflictAnswerNode(d, "answer")` (or any other `conflict-answer` stage): `preserveBase = work.BaseSHA`; when `!l.nonLanding && !l.laneWorktreeMissing(d.LaneID)`, read `pinHead` via `l.revParse(ctx, l.laneTarget(d.LaneID), "HEAD")`.
      - Build a descriptive diagnostic `detail`: `"conflict-answer node " + stageID + " orphaned repeatedly across restart (" + d.RunRequest.RunID + ")"`.
   2. **Idempotent work preservation and run pinning:**
      - When `!l.nonLanding && !(work.LaneReleased && work.Candidate == nil)` and `!l.laneWorktreeMissing(d.LaneID)`:
        - Check `pinRef(d.RunRequest.RunID)` in `l.lanePinRepository(d.LaneID)` via `for-each-ref`; pin `pinHead` via `l.pinLane(ctx, d.LaneID, d.ItemID, d.RunRequest.RunID, pinHead)` only when not already pinned (so crash-replay after lane reset never overwrites the pin with reset trunk `HEAD`, matching `WorkflowRelease`).
        - Call `l.preserveWorkFromBase(ctx, d.LaneID, d.RunRequest.RunID, preserveBase, detail)` (if preservation fails, route through `l.retainUnpreserved(ctx, d.LaneID, d.RunRequest.RunID, pinHead, err)`).
   3. **Close any stranded `runs` row (`D-CAOR3`):**
      - Open a short write transaction and call `run.TimeOutLeaseReclaimedRun(tx, d.RunRequest.RunID, l.cfg.Now().UTC())` (`tools/tillr-run/run/run_table_writes.go`). This is a no-op if the row is already terminal and prevents a vanished `rec == nil` run from remaining `state = 'running'` after the fault is later cleared (ensuring `awaitingFinishedDesignRun` in `tools/tillr-drain/drain/blocked.go` and `statepartition` stay consistent).
   4. **Settle `node_runs`:**
      - Call `l.nodeOutcome(ctx, d, "fault")` (matching `holdFailedWorkflowNode` in `tools/tillr-drain/drain/workflow_failover.go`).
   5. **Record routine defect-escalatable `ItemFault` (`ReasonSettleFailed`):**
      - Call `l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID, BaseSHA: work.BaseSHA, HeadSHA: pinHead}, ReasonSettleFailed, detail)`.
      - Why `ReasonSettleFailed` rather than `ReasonRunLost`, a new hold reason, or `routeEscalation` to `owner`:
        - `ReasonSettleFailed` is already in `isRoutineDefectEscalatable` (`tools/tillr-drain/drain/item_fault.go`), so in drain-source repositories `appendItemFaultTx` automatically files a deduplicated drain defect item and links the fault's clearing fact to it (satisfying [Operating rulings Section 1.1](../reference/operating-rulings.md#11-the-whale-is-optional--abolish-operator_next)).
        - `ReasonSettleFailed` is already mapped in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) (`HandlerDrain`, `drain:recoverOrFileDefect`), already cleared automatically on binary rollout by `releasePreUpgradeSettleFaults` (`tools/tillr-drain/drain/item_fault.go`), and already accepted by `AuthorizeDesignRetry`'s `clearableFault` list (`tools/tillr-drain/internal/desk/design_retry.go`) for `tillr-drain retry` / `clear-fault`.
        - `ReasonSettleFailed` matches `conflict-answer@v1`'s existing `readonly-reset` repeat hold (`tools/tillr-drain/drain/workflow.go`).
        - Leaving `item.conflict` in `Status: "awaiting", WaitingOn: "design"` stops `Plan` via `faultHeld` before `conflictDecision` runs, avoids routing a routine machinery fault to `owner`, and preserves `answer`'s committed candidate on `check` (never resetting `item.conflict` to `raised` / `DesignRunID: ""`).
   6. **Release lane and finish pending work:**
      - Call `l.abandon(ctx, d.LaneID, d.RunRequest.RunID, pinHead, detail)` (if it returns a stop reason, return `retainedAfter(d.LaneID, stop)`).
      - Call `l.markExamined(ctx, work.Decision)` so `work.Done = true` and the lane berth is released immediately.

---

## 4. Scope, reference update, pack sync, and verification (`D-CAOR4`)

- **Zero new domain `.go` files in `tools/tillr-drain/drain/`:** Place `isConflictAnswerWorkflow` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), `conflictAnswerOrphanedRestartRepeats` and `settleConflictAnswerOrphanedRepeat` in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) (or `workflow.go`), flag resets in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), [`tools/tillr-drain/drain/workflow_failover.go`](../../tools/tillr-drain/drain/workflow_failover.go), and [`tools/tillr-drain/drain/repeating_call.go`](../../tools/tillr-drain/drain/repeating_call.go), and `Decision` fields in [`tools/tillr-drain/internal/planner/types.go`](../../tools/tillr-drain/internal/planner/types.go), keeping `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) green.
- **Reference doc and pack mirror sync in the build commit:** Update [Section 4 of `docs/reference/tillr-conflict-answer-check.md`](../reference/tillr-conflict-answer-check.md#4-settlement-warm-session-return-and-deduplication) to note the structural one-orphan-restart bound and `ReasonSettleFailed` settlement on repeat, and run `just pack-sync` so the mirrored `yolo-packs/tillr/files/local/share/tillr/tillr-drain/` tree stays synchronized.
- **Required regression unit tests in [`tools/tillr-drain/drain/conflict_answer_settle_test.go`](../../tools/tillr-drain/drain/conflict_answer_settle_test.go):**
  1. **First orphan on `conflict-answer` `answer` restarts once and stamps `OrphanedRestart`:**
     - Given an orphaned `conflict-answer` `answer` `pendingWork` (`work.Orphaned == true`, `work.RunLost == ""`, `d.OrphanedRestart == false`, `rec == nil` or interrupted), `pendingDecisionInternal` emits `ActionDispatch` with `WorkflowRestart == true`, `OrphanedRestart == true`, and `-restart` run ID.
  2. **Second consecutive orphan on that restarted `answer` node stops looping and settles to `ReasonSettleFailed`:**
     - When that `-restart` (`OrphanedRestart == true`) run is orphaned again (`work.Orphaned == true`, both with `rec == nil` and with interrupted `rec`), `pendingDecisionInternal` emits `ActionSettle` with `OrphanedRepeat == true`, `Reason == ReasonSettleFailed`, `WorkflowRestart == false`, and unchanged `RunID` (never `-002-restart`).
     - Running the examination settlement closes any still-running `runs` row, marks `node_runs.outcome = 'fault'`, records `ItemFault` with `ReasonSettleFailed`, keeps `item.conflict` out of `owner`, abandons/releases the lane, marks `work.Done == true`, and subsequent `Plan` passes return `ActionHold` (`ReasonSettleFailed`) with zero further restarts.
  3. **Repeated orphan on `check` preserves `answer`'s committed candidate SHA:**
     - When `answer` committed `answerHead` and advanced to `check` (`NodeBaseSHA == answerHead`, `OrphanedRestart` cleared by `advanceNode`), `check`'s first orphan restarts `check` once, and `check`'s second consecutive orphan settles into `ReasonSettleFailed` with `ItemFault.HeadSHA == answerHead`, pinned ref at `answerHead`, and `item.conflict` still `Status: "awaiting", WaitingOn: "design"` (never resetting `item.conflict` to `raised` or discarding `answerHead`).
  4. **Legacy pre-flag mid-loop runs halt cleanly on rollout:**
     - A persisted pre-upgrade pure orphan chain (`-restart` or `-100-restart`, `OrphanedRestart == false`, `WorkflowRestart == true`, `InfrastructureFrom == ""`, `!UnreadReportRestart`, `RepeatedCall == nil`) emits `ActionSettle` (`OrphanedRepeat == true`, `ReasonSettleFailed`) immediately on its next orphaned pass instead of advancing to `-101-restart`.
     - A persisted pre-upgrade mixed-provenance chain (e.g. `-100-restart` with `OrphanedRestart == false` and `UnreadReportRestart == true` or `InfrastructureFrom != ""`) takes at most one replay that stamps `OrphanedRestart == true`, and then emits `ActionSettle` (`OrphanedRepeat == true`, `ReasonSettleFailed`) if orphaned again.
  5. **Negative controls (no false positives):**
     - A cleanly finished `conflict-answer` node (`rec.State == run.StateExited`, `*rec.ExitCode == 0`) with `work.Orphaned == true` still takes normal `ActionSettle` (`OrphanedRepeat == false`), never `ReasonSettleFailed`.
     - A non-orphan restart (`UnreadReportRestart == true`, `InfrastructureFrom != ""`, or a `-check-blocked` run ID) that is orphaned for the first time still gets its one orphaned restart (`OrphanedRestart == true`, `OrphanedRepeat == false`), and settles to `ReasonSettleFailed` if that orphan-restarted run is orphaned again.
     - A node that recovered from an orphan (`OrphanedRestart == true`) and then took a `restartRepeatingNode` fresh restart (`tools/tillr-drain/drain/repeating_call.go`) clears `OrphanedRestart`, so a subsequent first orphan of that fresh run restarts once (`OrphanedRestart == true`, `OrphanedRepeat == false`) instead of settling immediately on non-consecutive orphans.

---

## 5. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed operator request, standing owner rulings, and the existing [`conflict-answer@v1`](../reference/tillr-conflict-answer-check.md) contract on 2026-12-18), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-CAOR1"></a>`D-CAOR1` | **Bound consecutive orphaned workflow restarts on `conflict-answer` nodes (`answer` and `check`) structurally via `Decision.OrphanedRestart` (one orphaned restart per node execution) plus an O(1) legacy pre-flag fallback (`splitRunID` + `WorkflowRestart` provenance check) in `pendingDecisionInternal`, resetting `OrphanedRestart` and `OrphanedRepeat` in `advanceNode`, `recordWorkflowRestart`, and `restartRepeatingNode`.** | Adding a fixed numeric orphan-restart counter (`max_orphan_restarts = N`), adding a per-pass SQL scan over `events`, or disabling orphaned restarts entirely (zero restarts even on a single container relaunch). | Designer (from operator request), 2026-12-18 | Obeys [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) and `D-JL10` (no numeric attempt counts or retry budgets), preserves [constant-time critical paths](./constant-time-critical-paths.md), matches `unreadReportRepeats` / `readonly-reset` / [`D-CACB2`](./conflict-answer-check-no-verdict.md#D-CACB2), immediately stops pure pre-flag `-NNN-restart` loops on rollout, and bounds legacy mixed-provenance chains to at most one post-rollout replay via `OrphanedRestart`. |
| <a id="D-CAOR2"></a>`D-CAOR2` | **Route a repeated orphan on a `conflict-answer` node to `ActionSettle` with `Decision.OrphanedRepeat = true` and `ReasonSettleFailed`, settling in a dedicated examination branch beside `d.WorkflowRelease` (`settleConflictAnswerOrphanedRepeat`) that settles `node_runs` to `fault`, records `ItemFault(ReasonSettleFailed)`, preserves work and pins `HEAD` (`NodeBaseSHA` on `check`), abandons the lane, and calls `markExamined`.** | Returning `ActionHold` (`ReasonRunLost`) from `pendingDecisionInternal` (leaving `work.Done == false` and the lane wedged without filing a defect), escalating a routine machinery orphan fault directly to `owner`, inventing a new hold reason, or resetting `item.conflict` to `raised` on `check`. | Designer (from operator request), 2026-12-18 | Satisfies [Drain transition-graph Section 1](../reference/drain-transitions.md#1-the-self-loop-invariant), [Operating rulings Section 1.1](../reference/operating-rulings.md#11-the-whale-is-optional--abolish-operator_next) (`isRoutineDefectEscalatable` auto-files a deduplicated defect in drain-source repos), `AuthorizeDesignRetry` `clearableFault`, `releasePreUpgradeSettleFaults`, and [`D-CACB1`](./conflict-answer-check-no-verdict.md#D-CACB1). |
| <a id="D-CAOR3"></a>`D-CAOR3` | **Inside `settleConflictAnswerOrphanedRepeat`, handle `rec == nil` before the terminal-record check and close any still-running `runs` row with `run.TimeOutLeaseReclaimedRun`.** | Letting `ActionSettle` fall through to the generic `rec == nil` `"lost its terminal record"` error or leaving a vanished run's `runs.state` as `'running'` after fault settlement. | Designer (from operator request), 2026-12-18 | Vanished orphaned runs frequently have no terminal record; closing any stranded `running` row keeps `awaitingFinishedDesignRun` (`tools/tillr-drain/drain/blocked.go`) and `statepartition` consistent when the fault is cleared. |
| <a id="D-CAOR4"></a>`D-CAOR4` | **Deliver in existing files (`tools/tillr-drain/internal/planner/types.go`, `tools/tillr-drain/drain/pass.go`, `tools/tillr-drain/drain/workflow.go`, `tools/tillr-drain/drain/workflow_failover.go`, `tools/tillr-drain/drain/repeating_call.go`, `tools/tillr-drain/drain/conflict_answer_settle_test.go`, `docs/reference/tillr-conflict-answer-check.md`, and `just pack-sync`) with zero new domain `.go` files in `tools/tillr-drain/drain/`.** | Creating a new domain `.go` file in `tools/tillr-drain/drain/` or omitting the reference doc and pack mirror updates. | Designer (from operator request), 2026-12-18 | Keeps `TestArchitecture` green and keeps `stage: CURRENT` reference docs and `yolo-packs/tillr/` mirrors synchronized on landing. |
