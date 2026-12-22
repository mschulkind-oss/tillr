---
title: "Recover stranded awaiting conflicts on finished design runs without restarting the drain"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - drain
  - conflict-answer
  - recovery
  - design
summary: "Reconciles awaiting design conflicts whose named DesignRunID is already terminal on every pre-admission pass in reconcileBeforeAdmission without restarting the drain or disturbing live workers: replays a landed receipt, recovers a lost answer-to-check handoff while preserving the pinned answer commit, re-raises an unanswered run with no answer commit, or exposes a truthful ReasonSettleFailed recovery state (with preserved HeadSHA and an accepted tillr drain retry command, or owner routing for triage conflicts) when replay is impossible or repeats."
depends-on:
  - ./conflict-check-pass-lost-candidate.md
  - ./conflict-design-retry-and-answer-staging.md
  - ./conflict-answer-orphan-restart-bound.md
  - ./conflict-answer-check-no-verdict.md
  - ./dead-pid-finished-workflow-settlement.md
  - ./landing-principles.md
  - ../reference/operating-rulings.md
  - ../reference/tillr-conflict-answer-check.md
  - ../reference/tillr-judge-and-lifecycle.md
vantage:
  status-chip: true
---

# Recover stranded awaiting conflicts on finished design runs without restarting the drain

**Status:** 2026-12-22. Decided; implementation has not started. Tree claims were verified on `80f721ea` by reading the named files and functions. Decisions [`D-ACF1`](#D-ACF1) through [`D-ACF5`](#D-ACF5) in the [Decision Ledger](#6-decision-ledger) are designer's decisions, synthesized from an operator-filed request and standing owner rulings, and are not owner rulings; the owner may overturn any of them.

> **In short.** A conflict can remain `status: "awaiting"` on `design` with `DesignRunID` naming a design run (such as a `conflict-answer@v1` `answer` node or a branch-answer early-cut hold) that has already reached a terminal state in `runs`, while the item's live pending work is already done, superseded, or missing. On `80f721ea`, every existing recovery path skips that shape: `reconcileOrphanedConflictChecks` matches only passed `check` nodes with a strict pass verdict, `settleUnansweredDesignRuns` runs only outside `reconcileBeforeAdmission` and skips whenever `works[id]` differs from `DesignRunID` or `DesignBranchHeadSHA` or `TriageVersion` is set, `awaitingFinishedDesignRun` returns false whenever the run's retained `DesignHistory` entry is still `!Done` or `DesignBranchHeadSHA` is set, and `AuthorizeDesignRetry` refuses the ordinary awaiting wait with `No retry command is accepted: the loop moves.` This design adds `(*Loop).reconcileStrandedAwaitingDesignRuns` to `(*Loop).reconcileBeforeAdmission` right after `reconcileOrphanedConflictChecks`. Under strict live-worker, active-lease, active-work, landing-claim, active-early-cut, and concurrent-disposition guards, it resolves each stranded awaiting conflict into one of four outcomes: settle from a replayable landed receipt, recover a lost `answer` to `check` handoff over the preserved pinned commit, re-raise an unanswered run that committed nothing, or record a truthful `ReasonSettleFailed` hold (preserving `HeadSHA` and naming the accepted `tillr drain retry` command, or routing triage conflicts via `RouteEscalation` with `OwnerOnly: true`) when replay is impossible or repeats.

**Why it matters.** A conflict waiting indefinitely on a finished design run whose retry face says `the loop moves` violates [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) and [Landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out). Consumer repositories running live experiments beside the drain cannot restart or destructively reset the drain to clear a stranded conflict.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), standing owner rulings and existing settled contracts already decide every branch without contradiction:

- **Settle-first over discard-and-replay:** Owner ruling [`D-FB1`](./tillr-fallback-inventory.md#D-FB1) (forbidding silent fallbacks) together with settled designer decisions [`D-DPF1`](./dead-pid-finished-workflow-settlement.md#D-DPF1), [`D-CCPL2`](./conflict-check-pass-lost-candidate.md#3-which-branch-settle-when-the-answer-can-be-replayed-in-full-otherwise-raise-again-d-ccpl2), and [`D-CACB1`](./conflict-answer-check-no-verdict.md#D-CACB1) forbid silently resetting an item or discarding a preserved answer commit when the handoff or receipt can be replayed.
- **No silent fallback when replay is impossible:** [`D-FB1`](./tillr-fallback-inventory.md#D-FB1) and [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) require routing unreplayable states to a truthful hold with an accepted mover (`ReasonSettleFailed` and `tillr drain retry`, or `OwnerOnly` triage escalation) instead of silently resetting or leaving an indefinite wait.
- **Structural stop on repeat, zero numeric retry budgets:** Owner rulings [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) and [`D-JL9`](../reference/tillr-judge-and-lifecycle.md#D-JL9) forbid counting design-run endings or adding numeric retry budgets, while [Landing principle 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop) and [`D-CCPL3`](./conflict-check-pass-lost-candidate.md#4-a-repeat-holds-instead-of-looping-d-ccpl3) require halting on an identical repeat instead of looping.
- **Automatic drain recovery without waiting on an operator CLI command:** [Operating rulings Section 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) requires routine lifecycle/machinery recovery to run inside `tillr` (automatic reconciliation in `reconcileBeforeAdmission` and `isRoutineDefectEscalatable` `ReasonSettleFailed` on repeat/unreplayable fault).

**Reads with:** [Recover a conflict whose passed conflict-answer check lost its pending candidate](./conflict-check-pass-lost-candidate.md), [Retry clears an operator hold on a conflict's design run](./conflict-design-retry-and-answer-staging.md), [Bound consecutive orphaned workflow restarts on conflict-answer nodes structurally](./conflict-answer-orphan-restart-bound.md), [Preserve committed conflict-answer candidate when check exits without a verdict](./conflict-answer-check-no-verdict.md), [Settle and reap dead-PID finished workflow nodes](./dead-pid-finished-workflow-settlement.md), [Conflict-answer check (`conflict-answer@v1`)](../reference/tillr-conflict-answer-check.md), and [Landing principles](./landing-principles.md).

---

## 1. Diagnosis on `80f721ea`

Verified on `80f721ea` (2026-12-22) by reading the named files and functions:

1. **How a conflict enters `awaiting` with a finished `DesignRunID`.** When a design dispatch is claimed, `(*Loop).applyPlanRecorded` in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) writes `c.Status, c.DesignRunID = "awaiting", d.RunRequest.RunID`. Inside [`conflict-answer@v1`](../../config/tillr/workflows/conflict-answer@v1.json), when the `answer` node finishes and commits, `(*Loop).advanceNode` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) appends a `nodeAdvancedKind` `pendingWork` for the successor `check` node without mutating `item.conflict`. The run-indexed history entry `byRun[answerRunID]` intentionally keeps `Done == false` (preserved for warm continuation and asserted in `tools/tillr-drain/drain/conflict_answer_settle_test.go`). Similarly, `(*Loop).recordWorkflowRestart` in [`tools/tillr-drain/drain/workflow_failover.go`](../../tools/tillr-drain/drain/workflow_failover.go) appends ready replacement work without updating `item.conflict`, and `(*Loop).verifyStepOnce` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) writes `c.Status, c.WaitingOn, c.DesignRunID, c.DesignBranchHeadSHA = "awaiting", "design", candidate.RunID, candidate.HeadSHA` before calling `queueAsyncEarlyCut` when a branch answer adds tasks or dependencies.
2. **Why `reconcileBeforeAdmission` misses finished non-check design runs.** `(*Loop).reconcileBeforeAdmission` in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) calls only `reconcileLandedItems`, `reconcileOrphanedConflictChecks`, and `statepartition.EvaluateAndRecord`. `readOrphanedConflictChecks` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) requires `c.DesignBranchHeadSHA == ""`, `rec.ExitCode == 0`, a `node_runs` row with `node_id = 'check' AND outcome = 'passed'`, and a strict `verdict == "pass"` file. Any finished `answer` node, single-run design run, non-zero/non-pass `check` node, or branch-answer early-cut hold is skipped.
3. **Why `settleUnansweredDesignRuns` misses stranded runs.** `(*Loop).settleUnansweredDesignRuns` in [`tools/tillr-drain/drain/design_unanswered.go`](../../tools/tillr-drain/drain/design_unanswered.go) is called only from `sync.go` and `worktree_collect.go`, never from `reconcileBeforeAdmission`. Even when invoked, its `awaiting` branch skips whenever:
   - `c.DesignBranchHeadSHA != ""`;
   - `works[id]` (the item's latest `pendingWork`, not `byRun[c.DesignRunID]`) is `nil`, `!w.Done`, has a nil `RunRequest`, has `RunRequest.RunID != c.DesignRunID` (for example, `works[id]` moved to `check` and later finished or was lost while `c.DesignRunID` still names `answer`), or has a mismatched `BlockConflict.ConflictID`;
   - `c.TriageVersion != ""` for non-interrupted, non-infrastructure endings.
4. **Why `awaitingFinishedDesignRun` and `conflictDecision` stay wedged.** `awaitingFinishedDesignRun` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) returns `false` whenever `c.DesignBranchHeadSHA != ""` or `p.DesignHistory[c.DesignRunID]` exists with `!work.Done` — even when `works[itemID]` is already `Done` (or missing) and `terminalRecord(r, c.DesignRunID)` is terminal. `conflictDecision` then leaves its initial `ActionHold` (`ReasonConflictDesign`) in place indefinitely.
5. **Why `AuthorizeDesignRetry` refuses and `why` stays opaque.** `AuthorizeDesignRetry` in [`tools/tillr-drain/internal/desk/design_retry.go`](../../tools/tillr-drain/internal/desk/design_retry.go) accepts an `awaiting` conflict waiting on `design` only for `clearableFault` (which already includes `ReasonSettleFailed`), `isDesignNodeFailedHold`, or `operatorHoldOnDesignRun` ([`D-CDHR1`](./conflict-design-retry-and-answer-staging.md#2-a-retry-clears-an-operator-obstacle-hold-on-a-conflicts-design-run-d-cdhr1)). Without one of those holds, it refuses with `No retry command is accepted: the loop moves.` And when `AuthorizeDesignRetry` later raises an accepted conflict (`c.Status != "answered"`), it clears `c.DesignRunID` to `""` without clearing `c.DesignBranchHeadSHA`, leaving any stale branch-head marker on the raised conflict.
6. **Early-cut liveness has no read accessor yet.** Verified by `rg -n 'EarlyCut' tools/tillr-drain/internal/bgactors/` on `80f721ea`: `EarlyCutCoordinator` in [`tools/tillr-drain/internal/bgactors/early_cut.go`](../../tools/tillr-drain/internal/bgactors/early_cut.go) tracks per-item `running`, `pending`, and `repairs` inside `itemEarlyCutState`, but does not yet expose an `Active(itemID string) bool` query method.

---

## 2. Pre-admission reconciliation and liveness guards (`D-ACF1`)

Add `(*Loop).reconcileStrandedAwaitingDesignRuns(ctx context.Context, at time.Time) error` in existing [`tools/tillr-drain/drain/design_unanswered.go`](../../tools/tillr-drain/drain/design_unanswered.go) (zero new domain `.go` files in `tools/tillr-drain/drain/`, keeping `checkDrainFiles` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) green), and call it from `(*Loop).reconcileBeforeAdmission` in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) immediately **after** `reconcileOrphanedConflictChecks(ctx, at)` and **before** `statepartition.EvaluateAndRecord`.

Because `reconcileBeforeAdmission` executes on every pass of a live loop, stranded finished design runs recover automatically without restarting the drain or interrupting unrelated lanes. Returning early when `l.cfg.Store == "" || l.nonLanding` matches `reconcileOrphanedConflictChecks`.

### 2.1 Candidate predicate and liveness protection

In a short read snapshot (`store.OpenRead` + `ReadTx`, closed before any git ref probe, filesystem read, or `ensureRunReleased` call so SQLite WAL is never fenced), `readStrandedAwaitingDesignRuns` collects every item `itemID` whose conflict `c` from `item.ReadConflicts(r)` satisfies **all** of the following:

1. **Awaiting design with a named run:** `c.Status == "awaiting"`, `c.WaitingOn == "design"`, and `c.DesignRunID != ""`.
2. **Active non-terminal item:** `row, ok := items[itemID]` exists with `row.State == StateBlocked || row.State == StateInQueue`, `!IsTrunkFixer(itemID)`, and `refuseTerminalItem(r, itemID, "stranded-design-recovery")` returns `nil` (terminal errors skip; other errors return).
3. **No existing actionable hold:**
   - `itemID` has no active entry in `ReadItemFaults(r)` (an active fault already names its mover; this also guarantees repeated-pass idempotence after Case 4 writes `ReasonSettleFailed`);
   - `itemID` has no active obstacle hold in `obstacles.ReadForItems(r, candidates, nil)` (operator holds belong to `D-CDHR1`).
4. **No live worker or active in-memory run:** `!l.isActive(c.DesignRunID)`. If `works[itemID]` names a `RunRequest` with a different run ID, also require `!l.isActive(works[itemID].Decision.RunRequest.RunID)`.
5. **No live unfinished current workflow work:** Read `works, byRun, err := readPendingHistoryForItems(r, candidates, runIDs)`. If `w := works[itemID]; w != nil && !w.Done && w.Decision.RunRequest != nil`, **skip**. An unfinished current `pendingWork` means the workflow still has an active `answer`, a ready `check` successor, or a live restart owned by `pendingDecisionInternal` (and dead-PID stale leases on `!w.Done` belong to [`D-DPF1`–`D-DPF5`](./dead-pid-finished-workflow-settlement.md)). Conversely, when `works[itemID]` is `nil`, `Done`, or has nil `RunRequest`, the item **remains eligible even if `byRun[c.DesignRunID]` still has `!Done`** (closing the retained-history trap from [Section 1](#1-diagnosis-on-80f721ea)).
6. **Terminal `DesignRunID` record:** `rec, err := terminalRecord(r, c.DesignRunID)` must be non-nil with `rec.State != run.StateRunning`. A running or unlaunched run is never touched here.
7. **Live lease protection:**
   - Query `lanes` for any unexpired lease held by `c.DesignRunID` (`state = ? AND run_id = ? AND leased_until IS NOT NULL AND leased_until > ?`, binding `run.LaneStateLeased` and `at.UnixMilli()`) or by any live read-only group member for `c.DesignRunID` (matching `runhistory.ActiveWorkerLease` in [`tools/tillr-drain/internal/runhistory/pending.go`](../../tools/tillr-drain/internal/runhistory/pending.go)); if present, **skip**.
   - Also skip if any `runs` row for `itemID` has `state = 'running'` (`run.StateRunning`) or holds an unexpired lane lease in `lanes` (`state = 'leased' AND leased_until IS NOT NULL AND leased_until > ?`) — guaranteeing a live worker on another run of the same item is never disturbed.
   - An unbounded stale lease (`leased_until IS NULL`) on the already-terminal `c.DesignRunID` is released only after `ensureRunReleased` proves no live runner process holds it.
8. **No active landing claim:** Call `hasClaims, err := tableExists(r, "landing_claims")` (returning `(bool, error)` in [`tools/tillr-drain/drain/runhistory_bridge.go`](../../tools/tillr-drain/drain/runhistory_bridge.go), matching `readOrphanedConflictChecks`), return any non-nil `err`, and when `hasClaims` is true and `landing_claims` contains a row for `itemID`, **skip**.
9. **No active early cut when `c.DesignBranchHeadSHA != ""`:** Add `func (c *EarlyCutCoordinator) Active(itemID string) bool` in [`tools/tillr-drain/internal/bgactors/early_cut.go`](../../tools/tillr-drain/internal/bgactors/early_cut.go) (returning `st.running || st.pending != nil || len(st.repairs) > 0` under `c.mu`) and delegate `HasActiveEarlyCut(itemID string) bool` on `bgactors.State`. When `c.DesignBranchHeadSHA != ""` and `l.actors != nil && l.actors.HasActiveEarlyCut(itemID)`, **skip**: the asynchronous early cut is still live.

### 2.2 Evidence collected per candidate

Inside the same read snapshot, `readStrandedAwaitingDesignRuns` reads:

- **`node_runs` row for `c.DesignRunID`** (if `node_runs` exists): `node_id` and `outcome` (latest row by `rowid DESC LIMIT 1`).
- **Latest landed receipt in `landings`** for `(itemID, c.DesignRunID)`:
  - When `c.DesignBranchHeadSHA == ""`: latest `COALESCE(kind, 'final') = 'final'` row (same query shape as `readOrphanedConflictChecks`, recording `landedReceipt{baseSHA, headSHA}` when `result == "landed"` or `refusalDetail` when `result == LandRefused`).
  - When `c.DesignBranchHeadSHA != ""`: latest `result = 'landed'` row across `kind IN ('early', 'final')` (or `COALESCE(kind, 'final')` matching either), since an early cut lands with `kind = 'early'`.
- **Successor `check` existence** (when `byRun[c.DesignRunID]` is a `conflict-answer` `answer` stage): compute `checkRunID := workflowNodeRunID(nextDecision, 1)` (preserving `drainmodel.ResumedNodeRunID` when `drainmodel.IsResumedRunID(c.DesignRunID)` holds, matching `advanceNode` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) and check `SELECT EXISTS(SELECT 1 FROM runs WHERE run_id = ?)`.
- **Prior recovery event (`repeat`):** `SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'item' AND object_id = ? AND json_extract(payload, '$.conflict_id') = ?)` for a new registered event kind `conflictDesignRecoveredKind = "drain.conflict-design-recovered"` in [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go).

Outside the snapshot, for each candidate:

- Probe `refs/tillr/runs/<DesignRunID>^{commit}` via `git rev-parse --verify --quiet` in `l.cfg.Root` to find any preserved answer commit `pinnedHead` (considered an authored commit when `pinnedHead != ""` and `pinnedHead != answerBase`, where `answerBase` is `byRun[runID].Decision.NodeBaseSHA` if non-empty, else `byRun[runID].BaseSHA`, else `c.ObjectorHeadSHA`). For a stranded `check` run whose `byRun[runID]` names `AnswerRunID`, also check `byRun[runID].Decision.NodeBaseSHA` (when `!= byRun[runID].BaseSHA`) and `refs/tillr/runs/<AnswerRunID>^{commit}` so `answer`'s committed SHA is never forgotten.
- Call `ensureRunReleased` when `rec.LaneID != ""` (passing `NodeID` from `node_runs`, or `"design"` if empty). If `isRunReleaseFailed(err)` holds, return `nil` without modifying state (matching `reconcileOrphanedConflictCheck`).
- Per-item errors are reported with `l.reportf` and do not abort reconciliation of other items.

---

## 3. The four recovery outcomes (`D-ACF2`, `D-ACF3`)

Every transaction re-reads `item.ReadConflicts(tx.Reader())` and verifies **concurrent-disposition safety** before writing:

- `cur.ConflictID == c.ConflictID && cur.Status == "awaiting" && cur.WaitingOn == "design" && cur.DesignRunID == c.DesignRunID && cur.DesignBranchHeadSHA == c.DesignBranchHeadSHA`;
- `refuseTerminalItem(tx.Reader(), itemID, "stranded-design-recovery")` returns `nil`;
- `itemID` still has no active `ItemFault` (`ReadItemFaults(tx.Reader())`).

If any check fails because a newer disposition landed concurrently, the transaction commits nothing and returns `nil`.

Every mutating outcome also closes any stale `!Done` `byRun[runID]` examination and releases any stale unbounded lease on `rec.LaneID` **in the same `WriteTx`** via `closeStaleExaminationTx` (guarding `laneID != ""` before calling `run.ReleaseLaneByRun` so a failed-to-start run with an empty `LaneID` still records `examinationDoneKind` cleanly without a spurious lane error).

### 3.1 Priority-ordered decision table (`D-ACF2`)

| Priority | Condition | Outcome | Event / state written |
| :--- | :--- | :--- | :--- |
| **1. Replayable landed receipt** | `receipt != nil`, not a triage conflict with non-empty `ObjectorHeadSHA`, and (for a filed request where `QuestionRef`, `TriageVersion`, and `BodyRef` are all empty) `readRewriteAnswerFiles(laneID, runID)` + `parseRewriteDesignAnswer` returns `amendmentSettleAmended` whose bytes pass `validateObstacleAmendment`. | **Settle conflict** via `recordBlockAnswerWith(ctx, candidate, amendRaw, nil, then)` with `ConflictAnswerOnTrunk: c.DesignBranchHeadSHA == ""` and `LandingKind` matching the receipt (`"early"` for an early receipt, `""` for final), closing stale examination in `then`. (If `recordBlockAnswerWith` returns `*answerDefinitionError`, record `ReasonDefinitionSyncFailed` + `closeStaleExaminationTx` in one `WriteTx`, matching `settleOrphanedConflictCheck`.) | `answered`/`build` (or `question`/`owner` when `QuestionRef != ""`) + `examinationDoneKind` + `laneReleasedKind` if leased. |
| **2. Recoverable `answer -> check` handoff** | `!repeat`, `c.DesignBranchHeadSHA == ""`, `c.TriageVersion == ""`, `rec.State == run.StateExited && rec.ExitCode != nil && *rec.ExitCode == 0`, `byRun[runID]` exists with `isConflictAnswerNode(w.Decision, "answer")`, `pinnedHead != ""` (`pinnedHead != answerBase`), `node_runs` outcome is `"passed"` or `"running"`, successor `checkRunID` has **no** row in `runs`, and `l.cfg.Policy != nil` resolves a backend for `check`'s seat. | **Recover lost `answer -> check` handoff** without re-running `answer` or discarding `pinnedHead` ([Section 3.2](#32-recovering-the-lost-answer---check-handoff-d-acf2)). | `node_runs` `answer` -> `passed` (if still `running`) + `nodeAdvancedKind` (`Ready: true`, `Examining: false`, `LaneReleased: true`, `NodeBaseSHA: pinnedHead`, `AnswerRunID: runID`) + `conflictDesignRecoveredKind` (`cause: "answer-handoff"`) + `closeStaleExaminationTx`. |
| **3. Unanswered finished run with no preserved answer commit** | `!repeat`, `c.DesignBranchHeadSHA == ""`, `receipt == nil`, no preserved answer commit (`pinnedHead == ""` and no preserved `answer` commit behind a stranded `check`), and either `c.TriageVersion == ""` or (`c.TriageVersion != ""` and interrupted/infrastructure failure). | **Re-raise via unanswered-design rules** (`D-JL9` and `design_unanswered.go`: classify `designInterrupted`, `isBackendFailure`, or `designOutcome` + `designRepeatOf`/`routeDesignRepeat`; re-raise to `raised`/`design`, preserving `DesignRunID` only on `Interrupted`, `Infrastructure`, or `refused at gate` for warm continuation). | Updated `item.Conflict` + `conflictDesignRecoveredKind` (`cause: "reraise-unanswered"`) + `designUnansweredKind` (when `!Interrupted`) + `closeStaleExaminationTx`. |
| **4. Replay impossible or repeat (`D-ACF3`)** | Any remaining stranded conflict: (a) `c.DesignBranchHeadSHA != ""` with no active early cut and no replayable receipt; (b) preserved answer commit whose `answer -> check` handoff cannot be replayed (e.g., `checkRunID` already exists in `runs`, non-zero exit with committed work, missing `byRun[runID]`, missing policy, or stranded `check` over a preserved answer commit); (c) landed receipt whose filed-request amendment is missing/invalid or triage block reading is unknown; or (d) `repeat == true` (automatic recovery already ran once for `(itemID, conflictID)` without settling). | **Truthful actionable recovery hold** ([Section 3.3](#33-truthful-recovery-state-when-replay-is-impossible-or-repeats-d-acf3)). Never silently reset `item.conflict` or discard a preserved commit. | Non-triage: `ReasonSettleFailed` `ItemFault` (`HeadSHA` = preserved commit) + `closeStaleExaminationTx`. Triage: `escalation.RouteEscalation(Input{OwnerOnly: true})` + `TriageConflictRemedy` + `closeStaleExaminationTx`. |

**Why Case 3 handles `hasPiTransportError` safely:** On `80f721ea`, `settleUnansweredDesignRuns` skips `hasPiTransportError(*rec)` assuming `conflictDecision` will redispatch via `awaitingFinishedDesignRun`. When `byRun[runID]` still has `!Done`, `awaitingFinishedDesignRun` returns `false`, stranding it. In Case 3, classifying a transport-error run without a preserved commit as `Infrastructure: true` (keeping `DesignRunID` for continuation and closing `byRun[runID]` via `closeStaleExaminationTx`) unblocks `conflictDecision` cleanly without stranding.

### 3.2 Recovering the lost `answer -> check` handoff (`D-ACF2`)

When Priority 2 matches, the step constructs the `check` successor `Decision` using the exact same field conventions as `(*Loop).advanceNode` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go):

- Copy `w.Decision` from `byRun[runID]`; set `NodeIndex = 1`, `NodeBaseSHA = pinnedHead`, `AnswerRunID = runID`, `DesignContinuationFrom = ""`, `DesignContinuationHead = ""`, clear transient flags (`WorkflowRestart`, `UnreadFooter`, `UnreadReportRestart`, `OrphanedRestart`, `OrphanedRepeat`, `NodeInfraFailures`, `InfrastructureFrom`, `WorkflowRelease`, `FreshNodeStage`, `FilingRead`), set `Seat = stage.Seat`, `Action = ActionDispatch`, `Reason = "workflow-next-node"`, `From = "running"`, `To = "running"`, build `RunRequest` with `checkRunID` and `NodeID = stage.ID`, and stamp/identify the decision.
- In one `WriteTx` (after re-verifying concurrent-disposition safety and confirming `checkRunID` still has no row in `runs`):
  1. If `node_runs` for `runID` is not already `passed`, record `statedending.RecordEndingTx(tx, itemID, w.Decision.Attempt, "answer", runID, kind, graphstore.Ending{Cause: "submitted"}, "drain:recovered-handoff", at)`.
  2. Call `closeStaleExaminationTx(tx, rec.LaneID, runID, at)` so `byRun[runID]` is marked examined and any stale unbounded lease is released.
  3. Append `nodeAdvancedKind` for `checkRunID` with `pendingWork{Decision: next, BaseSHA: w.BaseSHA, Ready: true, LaneReleased: true, ParentRunID: runID, Owner: owner, Examining: false}` (`Examining: false` because reconciliation runs outside `examineClaimed`).
  4. Append `conflictDesignRecoveredKind` on `item` with payload `{"conflict_id": c.ConflictID, "design_run_id": runID, "cause": "answer-handoff", "next_run_id": checkRunID, "head_sha": pinnedHead}`.

On the very next `Plan` pass, `pendingDecisionInternal` sees `works[itemID]` (`!Done`, `Ready: true`, `Examining: false`) and dispatches `check`. `stageDispatches` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) already restores `expectedHead = decision.NodeBaseSHA` (`pinnedHead`, reachable from `refs/tillr/runs/<runID>`) via `KeptHeadSHA` (on a cold/missing lane) or `prepareContinuedLane` (on an existing lane), and passes `spec.AnswerRunID = runID` so `check` reads `answer`'s amendment/split files. Zero answer work is re-run and zero commits are lost.

### 3.3 Truthful recovery state when replay is impossible or repeats (`D-ACF3`)

When Priority 4 holds:

- **Non-triage conflicts (`c.TriageVersion == ""`):**
  - Keep `item.conflict` in `Status: "awaiting", WaitingOn: "design", DesignRunID: runID` (never silently reset `c.Status` to `"raised"` or drop `c.DesignBranchHeadSHA` or `refs/tillr/runs/<runID>`).
  - Build a concrete `detail` string naming:
    1. the conflict ID and finished `DesignRunID`,
    2. the exact cause preventing automatic settlement (e.g., `preserved branch answer <shortSHA> has no active early cut and no landed receipt`, `preserved answer commit <shortSHA> at refs/tillr/runs/<runID> cannot replay into check (<subcause>)`, `landed answer has no replayable amendment statement`, or `automatic recovery already ran for conflict <id> without settling`), and
    3. the exact accepted retry command: `retryCommand(itemID, runID, "")` (`tillr drain retry --item <id> --run <runID> --by <who> --why <reason>`).
  - In one `WriteTx` (after re-verifying concurrent-disposition safety), call `l.holdItemFaultTx(tx, Candidate{ItemID: itemID, RunID: runID, LaneID: rec.LaneID, BaseSHA: answerBase, HeadSHA: preservedHead}, ReasonSettleFailed, detail)` and `closeStaleExaminationTx(tx, rec.LaneID, runID, at)`.
  - Why `ReasonSettleFailed`: it is already mapped in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) (`HandlerDrain`, `drain:recoverOrFileDefect`), already in `isRoutineDefectEscalatable` (`tools/tillr-drain/drain/item_fault.go`), already accepted by `AuthorizeDesignRetry`'s `clearableFault` branch, and already skips the item on every subsequent `reconcileStrandedAwaitingDesignRuns` pass (guaranteeing repeated-pass idempotence).
- **Triage conflicts (`c.TriageVersion != ""`):**
  - Because `AuthorizeDesignRetry` refuses triage retries (`TriageConflictRemedy`), route via `escalation.RouteEscalation(escalation.Input{OwnerOnly: true})` appending the diagnosis and `TriageConflictRemedy(tx.Reader(), itemID)`, and call `closeStaleExaminationTx` in the same `WriteTx` (matching `routeOrphanedTriageConflictCheck` in [`D-CCPL3`](./conflict-check-pass-lost-candidate.md)).

**Rejected by the designer:** silently resetting `c.Status = "raised"` and discarding `c.DesignBranchHeadSHA` or `refs/tillr/runs/<runID>` when replay is impossible. That violates [`D-FB1`](./tillr-fallback-inventory.md#D-FB1) and the request's explicit requirement (*"Preserve answer commits ... If replay is impossible, expose a truthful recovery state with an accepted safe command rather than silently resetting the item"*).

---

## 4. Retry authorization and `why` truthfulness (`D-ACF4`)

1. **Preserve ordinary awaiting-conflict refusal while closing the stale `DesignBranchHeadSHA` trap in `AuthorizeDesignRetry` ([`tools/tillr-drain/internal/desk/design_retry.go`](../../tools/tillr-drain/internal/desk/design_retry.go)):**
   - Every existing accepting branch (`owner`/`whale`, `clearableFault` including `ReasonSettleFailed`, `nodeFailed`, `circuitHeld`, `operatorCleared`) and every existing ordinary awaiting/raised refusal test in `tools/tillr-drain/internal/desk/design_retry_test.go` and `tools/tillr-drain/drain/design_retry_test.go` stay intact: an ordinary unheld awaiting conflict still refuses with `NoRetryCommand("the loop moves")` because `reconcileStrandedAwaitingDesignRuns` now moves it on the next pass (or records `ReasonSettleFailed`, which `AuthorizeDesignRetry` accepts).
   - When `AuthorizeDesignRetry` accepts a retry and raises a non-`answered` conflict (`if c.Status != "answered"`), clear `c.DesignBranchHeadSHA = ""` alongside `c.Status, c.WaitingOn, c.DesignRunID = "raised", "design", ""`. Existing git refs (`refs/tillr/runs/<oldRunID>`) remain untouched so no prior answer commit is lost, while the newly raised conflict is no longer poisoned by the old branch-head marker on its next design run.
2. **Truthful `tillr drain why` diagnosis ([`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go)):**
   - Once Priority 4 records `ReasonSettleFailed`, `why` already surfaces the fault's `Detail` (including the exact diagnosis and accepted `tillr drain retry` command).
   - When `d.Reason == ReasonConflictDesign` and `c.Status == "awaiting"` and `c.DesignRunID != ""` *before* a pass has reconciled it (for example, while inspecting a stopped loop), check `terminalRecord(r, c.DesignRunID)`. If the run is already terminal (`rec != nil && rec.State != run.StateRunning`) and no live worker owns it, append the terminal status (`design run <runID> ended (<state>/<end_cause>)`, noting `DesignBranchHeadSHA` when set) and state that settlement awaits the loop's next pre-admission reconciliation pass, rather than showing an opaque live-design wait.

---

## 5. Build scope, pack sync, and verification (`D-ACF5`)

### 5.1 Bounded file scope

- [`tools/tillr-drain/internal/bgactors/early_cut.go`](../../tools/tillr-drain/internal/bgactors/early_cut.go): add `Active(itemID string) bool` on `EarlyCutCoordinator` and `HasActiveEarlyCut(itemID string) bool` on `State`.
- [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go): declare and register `conflictDesignRecoveredKind = "drain.conflict-design-recovered"`.
- [`tools/tillr-drain/drain/design_unanswered.go`](../../tools/tillr-drain/drain/design_unanswered.go): implement `reconcileStrandedAwaitingDesignRuns`, `readStrandedAwaitingDesignRuns`, and the four priority-ordered outcome handlers (reusing `recordBlockAnswerWith`, `closeStaleExaminationTx`, `validateObstacleAmendment`, `parseRewriteDesignAnswer`, `readRewriteAnswerFiles`, `designOutcome`, `designRepeatOf`, `routeDesignRepeat`, and `holdItemFaultTx`).
- [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go): call `reconcileStrandedAwaitingDesignRuns(ctx, at)` in `reconcileBeforeAdmission` right after `reconcileOrphanedConflictChecks(ctx, at)`.
- [`tools/tillr-drain/internal/desk/design_retry.go`](../../tools/tillr-drain/internal/desk/design_retry.go): clear `c.DesignBranchHeadSHA = ""` when `AuthorizeDesignRetry` raises a non-`answered` conflict with `c.DesignRunID = ""`.
- [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go): surface terminal `DesignRunID` state (and `DesignBranchHeadSHA` when set) on `ReasonConflictDesign` awaiting rows.
- [`docs/reference/tillr-conflict-answer-check.md`](../reference/tillr-conflict-answer-check.md): update [Section 4.1](../reference/tillr-conflict-answer-check.md#41-answer-stage-gates-and-non-committing-bypass) to document pre-admission recovery of stranded finished `answer` / design runs.
- Run `just pack-sync` to update `yolo-packs/tillr/files/local/share/tillr/tillr-drain/` and verify `just pack-sync-test`.

Zero new domain `.go` files are added to `tools/tillr-drain/drain/`, zero new `item.Conflict` fields or enum values are added, and zero new hold reasons are added to `holdrules.go`.

### 5.2 Required unit tests (write failing reproductions first)

Add targeted unit tests in [`tools/tillr-drain/drain/design_unanswered_test.go`](../../tools/tillr-drain/drain/design_unanswered_test.go), [`tools/tillr-drain/internal/desk/design_retry_test.go`](../../tools/tillr-drain/internal/desk/design_retry_test.go), and [`tools/tillr-drain/internal/bgactors/state_test.go`](../../tools/tillr-drain/internal/bgactors/state_test.go) (do not rely on the pre-existing red cross-binary `scenario` suite tracked separately by `fixer-main-91e69daa9f89`):

1. **Finished `answer` node lost-handoff recovery (Priority 2):** `conflict-answer@v1` `answer` run (`-a2-n1`) exited 0 and committed `head` pinned at `refs/tillr/runs/<runID>`, `item.conflict` is `awaiting` on `design` naming `-a2-n1`, `byRun[-a2-n1].Done == false`, and `works[itemID]` is missing or `Done` with no `check` row in `runs`. Assert `reconcileBeforeAdmission` closes `-a2-n1`'s stale examination, preserves `refs/tillr/runs/<runID>`, appends ready `check` work (`NodeIndex == 1`, `NodeBaseSHA == head`, `AnswerRunID == -a2-n1`, `Examining == false`), records `drain.conflict-design-recovered`, and the next `Plan` pass dispatches `check` without re-running `answer` or restarting the drain.
2. **Replayable landed receipt (Priority 1):** finished design run with a final (or early) landed receipt and replayable answer settles to `answered`/`build` (or `question`/`owner` when `QuestionRef` is set) and closes the stale examination in the same transaction.
3. **Unanswered finished design run with no answer commit (Priority 3):** finished `answer` or single-run design run with no preserved commit and mismatched/missing `works[itemID]` (including `byRun[runID].Done == false`) re-raises to `raised`/`design`, closes `byRun[runID]`, and unblocks `conflictDecision`.
4. **Live lease and active-work protection:** verify `reconcileStrandedAwaitingDesignRuns` performs zero writes when any of the following hold:
   - `lanes` holds an unexpired worker lease for `DesignRunID` or another run of `itemID`;
   - `l.isActive(DesignRunID)` is true;
   - `works[itemID]` is `!Done` (active `answer` or ready `check` successor);
   - `landing_claims` has a row for `itemID`;
   - `c.DesignBranchHeadSHA != ""` with `l.actors.HasActiveEarlyCut(itemID)` true.
5. **Newer conflict dispositions:** race/update `item.conflict` to `answered`, `raised`, `closed`, or a newer `DesignRunID` before the write transaction commits; assert reconciliation skips silently and never overwrites the newer disposition.
6. **Preserved answer commits when replay is impossible + accepted retry command (Priority 4 & `D-ACF4`):**
   - Stranded `c.DesignBranchHeadSHA != ""` with no active early cut and no landed receipt: assert `ReasonSettleFailed` fault recorded with `HeadSHA == c.DesignBranchHeadSHA`, `item.conflict` stays `awaiting` (not silently reset), fault detail explains why and names `tillr drain retry --item <id> --run <runID> --by <who> --why <reason>`, and invoking `AuthorizeDesignRetry` with that command succeeds, clears the fault, clears `c.DesignBranchHeadSHA`, raises the conflict, and leaves `refs/tillr/runs/<runID>` intact.
   - Preserved `refs/tillr/runs/<runID>` where successor `check` already has a row in `runs` (or repeat recovery after `drain.conflict-design-recovered`): assert `ReasonSettleFailed` fault recorded with `HeadSHA == pinnedHead`, `item.conflict` not silently reset, and `AuthorizeDesignRetry` accepts the named command.
   - Triage conflict unreplayable case: assert `escalation.RouteEscalation` routes with `OwnerOnly: true` and `TriageConflictRemedy`.
7. **Repeated-pass idempotence:** run `reconcileBeforeAdmission` twice in a row after each outcome (Priority 1, 2, 3, and 4) and assert zero additional events (`drain.conflict-design-recovered`, `drain.item-fault`, `nodeAdvancedKind`, `item.conflict`) on the second pass.
8. **`why` truthfulness:** assert `tillr drain why` on a pre-reconciled stranded `awaiting` conflict reports the terminal `DesignRunID` state rather than an opaque live-design wait, and after Priority 4 reports the `ReasonSettleFailed` diagnosis and accepted retry command.

---

## 6. Decision Ledger

All entries below are **designer's decisions** (synthesized from an operator-filed request and standing owner rulings on 2026-12-22), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-ACF1"></a>`D-ACF1` | **Run `(*Loop).reconcileStrandedAwaitingDesignRuns` in `reconcileBeforeAdmission` immediately after `reconcileOrphanedConflictChecks`, implemented in existing `design_unanswered.go`, guarded by terminal-run, active-worker, unexpired-lease, unfinished-`works[itemID]`, landing-claim, active-early-cut (`EarlyCutCoordinator.Active`), and active-fault/obstacle checks.** | Running recovery only in `sync.go` / `worktree_collect.go`, requiring a drain restart, adding a new domain `.go` file in `drain/`, or touching items with unfinished `works[itemID]` or unexpired lane leases. | Designer (from operator request), 2026-12-22; owner may overturn. | Recovers live drains automatically without restart ([Operating rulings Section 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)), keeps `TestArchitecture` green, and protects live workers and leases. |
| <a id="D-ACF2"></a>`D-ACF2` | **Apply a four-tier priority order with transactional concurrent-disposition checks and `closeStaleExaminationTx`: (1) settle replayable landed receipts via `recordBlockAnswerWith`; (2) recover a lost `answer -> check` handoff over a preserved `refs/tillr/runs/<runID>` commit when `answer` exited 0 and no `check` row exists in `runs`; (3) re-raise unanswered runs with no preserved answer commit; (4) hold unreplayable or repeat cases.** | Blindly re-raising every finished `awaiting` design run (discarding committed answers), synthesizing a duplicate `check` run when `check` already exists in `runs`, or adding a numeric recovery counter. | Designer (from operator request), 2026-12-22; owner may overturn. | Obeys settle-first and no-silent-fallback ([`D-FB1`](./tillr-fallback-inventory.md#D-FB1), [`D-DPF1`](./dead-pid-finished-workflow-settlement.md#D-DPF1), [`D-CCPL2`](./conflict-check-pass-lost-candidate.md#3-which-branch-settle-when-the-answer-can-be-replayed-in-full-otherwise-raise-again-d-ccpl2)), preserves answer commits ([`D-CACB1`](./conflict-answer-check-no-verdict.md#D-CACB1)), obeys [`D-JL9`](../reference/tillr-judge-and-lifecycle.md#D-JL9) and [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) (no numeric attempt counts) plus [Landing principle 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop) (structural stop on repeat), and closes the retained-`byRun` `!Done` trap. |
| <a id="D-ACF3"></a>`D-ACF3` | **Route unreplayable stranded awaiting conflicts (including stranded `DesignBranchHeadSHA` with no active early cut and unreplayable preserved commits) and any repeat recovery (`drain.conflict-design-recovered` already present) to `ReasonSettleFailed` with `HeadSHA` preserved, a diagnostic naming the exact cause and accepted `tillr drain retry` command, and `closeStaleExaminationTx` in one `WriteTx` (or `RouteEscalation` `OwnerOnly: true` for triage conflicts).** | Silently resetting `item.conflict` to `raised`, discarding `DesignBranchHeadSHA` or pinned answer refs, introducing a new hold reason, or looping automatically on every pass. | Designer (from operator request), 2026-12-22; owner may overturn. | Satisfies [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), [Landing principle 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [`D-FB1`](./tillr-fallback-inventory.md#D-FB1), and [`D-CCPL3`](./conflict-check-pass-lost-candidate.md), while guaranteeing repeated-pass idempotence via `ReadItemFaults`. |
| <a id="D-ACF4"></a>`D-ACF4` | **Keep `AuthorizeDesignRetry`'s ordinary unheld awaiting refusal intact, clear `c.DesignBranchHeadSHA = ""` when `AuthorizeDesignRetry` raises a non-`answered` conflict to `raised` (without deleting git pins), and surface terminal `DesignRunID` state in `tillr drain why` on `ReasonConflictDesign` awaiting rows.** | Accepting `AuthorizeDesignRetry` on arbitrary unheld `awaiting` conflicts (breaking `D-CDHR1` and existing refusal tests), or leaving stale `DesignBranchHeadSHA` on a re-raised conflict. | Designer (from operator request), 2026-12-22; owner may overturn. | Keeps [`D-CDHR1`](./conflict-design-retry-and-answer-staging.md#2-a-retry-clears-an-operator-obstacle-hold-on-a-conflicts-design-run-d-cdhr1) and all existing retry refusal tests green while making `ReasonSettleFailed` recovery and `why` completely truthful. |
| <a id="D-ACF5"></a>`D-ACF5` | **Verify via targeted unit tests in `tools/tillr-drain/drain/design_unanswered_test.go`, `tools/tillr-drain/internal/desk/design_retry_test.go`, and `tools/tillr-drain/internal/bgactors/state_test.go`, update `docs/reference/tillr-conflict-answer-check.md` Section 4.1, and sync mirrors with `just pack-sync` / `just pack-sync-test`.** | Blocking verification on the pre-existing red cross-binary `scenario` suite (`fixer-main-91e69daa9f89`) or adding a new domain file in `tools/tillr-drain/drain/`. | Designer (from operator request), 2026-12-22; owner may overturn. | Meets repository verification and pack-mirror parity rules without conflating this fix with unrelated trunk failures. |
