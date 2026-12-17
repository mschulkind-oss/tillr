---
title: "Preserve committed conflict-answer candidate when check exits without a verdict"
status: accepted
stage: DECIDED
stage-since: 2026-12-17
updated: 2026-12-17
tags:
  - tillr
  - drain
  - conflict-answer
  - review
  - design
summary: "Intercepts conflict-answer@v1 check-node non-verdict exits (RESULT: blocked such as OBSTACLE: tooling, RESULT: trunk-broken, RESULT: failed, or missing report) before reportedBlock and refuseReportMissing so drain preserves answer's committed candidate SHA, restarts check once in a fresh session via recordWorkflowRestart, and holds on ReasonJudgeUnreadable with item.conflict still awaiting/design on repeat."
depends-on:
  - ../reference/tillr-conflict-answer-check.md
  - ../reference/operating-rulings.md
  - ./landing-principles.md
vantage:
  status-chip: true
---

# Preserve committed `conflict-answer@v1` candidate when `check` exits without a verdict

**Status:** 2026-12-17. Decided; implementation has not started. Verified against `b5ed09e50d49`. [`D-CACB1`](#D-CACB1) through [`D-CACB4`](#D-CACB4) in the [Decision Ledger](#5-decision-ledger) are designer's decisions (synthesized from the filed operator request, standing owner rulings, and the existing [`conflict-answer@v1`](../reference/tillr-conflict-answer-check.md) contract), not owner rulings; the owner may overturn any of them.

> **In short.** When `conflict-answer@v1`'s read-only `check` stage exits `RESULT: blocked` (for example `OBSTACLE: tooling`), `RESULT: trunk-broken`, `RESULT: failed`, or without a report/verdict, `(*Loop).settleNodeFormat` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) must never route `check` into `(*Loop).reportedBlock` or `(*Loop).refuseReportMissing`. Instead, a new helper `(*Loop).settleConflictCheckNoVerdict` keeps `item.conflict` in `Status: "awaiting", WaitingOn: "design"`, preserves `answer`'s committed candidate SHA (`NodeBaseSHA` and pinned refs), restarts `check` once in a fresh session via `(*Loop).recordWorkflowRestart`, and on a repeat holds via `(*Loop).holdJudge` and `(*Loop).holdItemFault` (`ReasonJudgeUnreadable`) without restarting `answer` from clean trunk.

**Why it matters.** Today, a `check` run that exits `RESULT: blocked` (`OBSTACLE: tooling`) falls into `(*Loop).reportedBlock`, which reads `d.BlockConflict != nil` as an empty `design` (`answer`) run (`designMissingActor`: `"committed nothing and named no next actor"`), resets `item.conflict` to `Status: "raised", WaitingOn: "design", DesignRunID: ""`, abandons the lane back to trunk `base`, and immediately re-dispatches an expensive `answer` run from clean trunk even though `answer` already committed cleanly.

**The shape.** Add a new helper `(*Loop).settleConflictCheckNoVerdict` inside [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), add a defense-in-depth guard in `(*Loop).reportedBlock` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go), and cover first-exit retry and repeat-exit hold in [`tools/tillr-drain/drain/conflict_answer_settle_test.go`](../../tools/tillr-drain/drain/conflict_answer_settle_test.go).

**Cost.** Zero new `item.Conflict` fields, zero new `Status` or `WaitingOn` enum values, zero new hold reasons in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), zero workflow JSON changes in [`config/tillr/workflows/conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json), and zero new domain `.go` files in `tools/tillr-drain/drain/` (preserving `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).

**Start at [Section 1](#1-diagnosis-and-root-cause)** — the exact settlement path on `b5ed09e50d49` that misclassifies `check` as an empty design run.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), standing owner rulings ([`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) forbidding numeric retry counts/budgets, [Landing principles Section 1](./landing-principles.md#1-a-refusal-must-be-a-verdict), [Section 5](./landing-principles.md#5-only-verdicts-charge), and [Section 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), and [`D-JL32`](../reference/tillr-judge-and-lifecycle.md#419-a-worker-returned-by-a-design-answer-starts-from-a-trunk-that-holds-the-answer-d-jl32)) plus parity with `conflict-answer@v1`'s existing `readonly-reset` and `D-CA4` malformed-verdict handlers prune every incompatible option; designer's decisions [`D-CACB1`](#D-CACB1)–[`D-CACB4`](#D-CACB4) remain open to owner review and overturn.

**Reads with:** [Conflict-answer check (`conflict-answer@v1`)](../reference/tillr-conflict-answer-check.md), [Landing principles](./landing-principles.md), [Judge and lifecycle](../reference/tillr-judge-and-lifecycle.md), and [Operating rulings](../reference/operating-rulings.md).

---

## 1. Diagnosis and root cause

Verified against [`config/tillr/workflows/conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json), [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go), and [`tools/tillr-drain/drain/refusal.go`](../../tools/tillr-drain/drain/refusal.go) at `b5ed09e50d49`:

1. When `answer` (`isConflictAnswerNode(d, "answer")`) commits `head` and passes mechanical checks, `(*Loop).settleNodeFormat` pins `refs/tillr/runs/<answer-run-id>` at `head` via `(*Loop).pinLane` and calls `(*Loop).advanceNode`. `advanceNode` keeps `d.BlockConflict` and `d.ConflictID` on the `check` `Decision`, sets `NodeIndex` to `1` (`check`), sets `NodeBaseSHA` to `head` (`answer`'s committed candidate SHA), and leaves `item.conflict` in `Status: "awaiting", WaitingOn: "design"`.
2. When `check` (`isConflictAnswerNode(d, "check")`) later exits `RESULT: blocked` (such as `OBSTACLE: tooling`) without writing `artifacts/verdict`:
   - `head == nodeBase` and `dirty == ""`, so the read-only boundary guard passes.
   - `settleNodeFormat` reaches the `footer != "done" && footer != "failed" && !noChangeAllowed` branch, sees `footer == "blocked"`, and calls `(*Loop).reportedBlock`.
   - Inside `(*Loop).reportedBlock`, the `if d.BlockConflict != nil` branch assumes the run is a `design` (`answer`) run. `designNextActor(text)` returns `""` on `OBSTACLE: tooling`, `designReadingOf(false, true, true, "")` returns `designMissingActor`, and `(*Loop).settleDesignStatement` resets `c.Status = "raised"`, `c.WaitingOn = "design"`, `c.DesignRunID = ""` with `"committed nothing and named no next actor"`.
   - `settleNodeFormat` then calls `(*Loop).nodeOutcome` (`"blocked"`), `(*Loop).abandonFromBase` (abandoning the lane from trunk `base`), and `(*Loop).markExamined`. On the next pass, `conflictDecision` dispatches a fresh `conflict-answer@v1` at `NodeIndex == 0` (`answer`) from clean trunk, discarding `answer`'s commit.
3. Two sibling `check` non-verdict paths share the same gap:
   - **Missing agent report (`agentReportMissing(rec)`):** `settleNodeFormat` calls `(*Loop).refuseReportMissing` (`tools/tillr-drain/drain/refusal.go`), which records `RefusalReportMissing`, calls `abandon` with `pin = ""` (because `head == nodeBase`), and calls `markExamined`. Because `commandNodeHold` ignores `RefusalReportMissing` and `awaitingFinishedDesignRun` sees the finished run, `conflictDecision` restarts `answer` from clean trunk.
   - **`RESULT: failed` without a verdict:** `settleNodeFormat` immediately records `nodeOutcome(..., "failed")`, calls `abandonFromBase`, and calls `markExamined`, bypassing `check`'s structural single retry on the preserved candidate.

---

## 2. Conflict state and candidate preservation (`D-CACB1`)

This settles questions (a) and (c) raised in the conflict brief without adding new store states or fields:

1. **`item.conflict` stays `Status: "awaiting", WaitingOn: "design"`:**
   - Never mutate `item.conflict` to `Status: "raised", WaitingOn: "design", DesignRunID: ""` when `check` fails to produce a verdict; doing so blames `answer` and restarts `NodeIndex == 0` from clean trunk, violating [Landing principles Section 1](./landing-principles.md#1-a-refusal-must-be-a-verdict) and [Section 5](./landing-principles.md#5-only-verdicts-charge).
   - Never reuse `Status: "answered", WaitingOn: "build"`; `answer` has not passed `check` or landed on trunk, so waking the blocked build item would violate [`D-CA1`](../reference/tillr-conflict-answer-check.md#D-CA1) and [`D-JL32`](../reference/tillr-judge-and-lifecycle.md#419-a-worker-returned-by-a-design-answer-starts-from-a-trunk-that-holds-the-answer-d-jl32).
   - No new `Status` or `WaitingOn` value and no new `conflictDecision` branch are needed. While `check` is queued for restart, `pendingWork` stays `!work.Done` (`Ready: true`, `WorkflowRestart: true`, `NodeIndex: 1`), so `Plan` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) keeps `conflictLive` true and dispatches `check` directly. When `check` holds on a repeat, `ItemFault` (`faultHeld`) stops `Plan` before `conflictDecision` runs.
   - When `(*Loop).pass` ([`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go)) dispatches the restarted `check` run, `prepareDesignContinuation` ([`tools/tillr-drain/drain/design_continuation.go`](../../tools/tillr-drain/drain/design_continuation.go)) is a no-op because `designContinuationWork` requires `c.Status == "raised"`, and `pass` updates `c.Status, c.DesignRunID = "awaiting", d.RunRequest.RunID` while preserving `WaitingOn: "design"`. If the restarted `check` later returns `verdict == "contradiction"`, `(*Loop).settleConflictAnswerContradiction` still resolves `answer`'s run ID via `workflowNodeRunID(d, 0)`.

2. **Candidate SHA storage reuses existing pin refs, `Decision.NodeBaseSHA`, and `ItemFault.HeadSHA`:**
   - Do **not** add a new `item.Conflict` field and do **not** overload `DesignBranchHeadSHA` (which owns early design-branch landing and owner-question continuation in `design_continuation.go`, `owner_question.go`, `settle_judge.go`, and `awaitingFinishedDesignRun` in `blocked.go`).
   - `answer`'s committed candidate SHA (`head == nodeBase`) is already preserved across the entire `check` lifecycle by existing machinery:
     - `refs/tillr/runs/<answer-run-id>` (pinned by `(*Loop).pinLane` when `answer` settled);
     - `Decision.NodeBaseSHA` on the `nodeAdvancedKind` `pendingWork` record (set by `advanceNode` and preserved by `(*Loop).recordWorkflowRestart` alongside `pendingWork.BaseSHA == base`);
     - `refs/tillr/runs/<check-run-id>` (pinned at `head` by `recordWorkflowRestart` on retry and by `(*Loop).abandon` on repeat hold); and
     - `ItemFault.HeadSHA` and the `drain.refusal` payload's `HeadSHA` on repeat hold.

---

## 3. Structural one-retry and repeat-hold contract (`D-CACB2`, `D-CACB3`)

This settles question (b) raised in the conflict brief in exact parity with `conflict-answer@v1`'s existing `readonly-reset` guard (`tools/tillr-drain/drain/workflow.go`), malformed-verdict handler ([`D-CA4`](../reference/tillr-conflict-answer-check.md#D-CA4)), and `(*Loop).unreadReportRepeats` (`tools/tillr-drain/drain/workflow_failover.go`).

### 3.1 Interception points in `(*Loop).settleNodeFormat` (`D-CACB2`)

Add a new helper `(*Loop).settleConflictCheckNoVerdict` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) and route `isConflictAnswerNode(d, "check")` into it at three points in `settleNodeFormat`:

1. **Missing agent report (`agentReportMissing(rec)`):** before calling `(*Loop).refuseReportMissing`, when `isConflictAnswerNode(d, "check")`, call `settleConflictCheckNoVerdict` instead of `refuseReportMissing`.
2. **Non-`done`, non-`failed` footer (`footer != "done" && footer != "failed" && !noChangeAllowed`):** before `missingCandidateFinding` and `(*Loop).reportedBlock`, when `isConflictAnswerNode(d, "check")`, call `settleConflictCheckNoVerdict`. This covers `RESULT: blocked` (`OBSTACLE: tooling` or any other obstacle/blocked exit), `RESULT: trunk-broken`, and any unreadable non-`done` footer.
3. **`RESULT: failed` (`stage.Kind == "agent" && footer == "failed"`):** when `isConflictAnswerNode(d, "check")`, call `settleConflictCheckNoVerdict` rather than immediately abandoning from trunk `base`.

Existing `check` handlers stay unchanged:
- read-only boundary violation (`head != nodeBase || strings.TrimSpace(dirty) != ""` -> `readonly-reset` once, `ReasonSettleFailed` on repeat);
- infrastructure / interrupted / repeating-call / empty quota refusal (`holdFailedWorkflowNode` / `restartInterruptedNode` / `restartRepeatingNode` -> `recordWorkflowRestart`);
- `RESULT: done` with missing or malformed `artifacts/verdict` or unread `read_paths` (`validateConflictCheckVerdict` -> one warm resume via `malformedConflictVerdictPrompt`, `ReasonJudgeUnreadable` on repeat).

### 3.2 First exit vs. repeat exit (`D-CACB2`, `D-CACB3`)

Under [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) and [Landing principles Section 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), drain uses a **structural stop on repeat**, never a numeric retry budget:

1. **First non-verdict exit (`!strings.Contains(rec.RunID, "-check-blocked") && d.Reason != "workflow-node-check-blocked"`):**
   - Copy `d.RunRequest` and set `FreshSession = true` (with `d.UnreadFooter = ""`, `d.UnreadReportRestart = false`) so `(*Loop).recordWorkflowRestart` clears `SessionTurn` and `ResumePrompt` and starts a fresh `check` session rather than reusing a broken or tooling-errored session.
   - Call `l.recordWorkflowRestart(ctx, d, base, rec, "check-blocked", preserveReason, false)` (where `preserveReason` names the non-verdict exit, such as `"conflict-answer check exited blocked without verdict"`).
   - `recordWorkflowRestart` releases the old run, preserves work, pins `refs/tillr/runs/<rec.RunID>` at `head` (`nodeBase` == `answer`'s committed candidate SHA), stamps `d.WorkflowRestart = true` and `d.Reason = "workflow-node-check-blocked"`, sets `node_runs` for `check` to `outcome = 'running'`, and appends `nodeAdvancedKind` (`pendingWork{Decision: d, BaseSHA: base, Ready: true, ParentRunID: rec.RunID, LaneReleased: false}`).
   - Next `Plan` pass dispatches ONLY `check` (`NodeIndex == 1`) against `answer`'s preserved candidate SHA; `answer` (`NodeIndex == 0`) does not re-run.

2. **Repeat non-verdict exit (`strings.Contains(rec.RunID, "-check-blocked") || d.Reason == "workflow-node-check-blocked"`):**
   - Build a diagnostic `detail` string naming `stage.ID`, `footer` (or missing report), and any parsed obstacle kind and fields from `parseObstacle(log)` (for example `OBSTACLE: tooling` command, paths, and evidence).
   - Record the hold using the exact same `check` no-verdict hold sequence already used in `validateConflictCheckVerdict`'s repeat branch ([`D-CA4`](../reference/tillr-conflict-answer-check.md#D-CA4)):
     1. `l.nodeOutcome(ctx, d, "failed")`
     2. `cand := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head}`
     3. `l.holdJudge(ctx, cand, rec.RunID, ReasonJudgeUnreadable, detail, result)`
     4. `l.holdItemFault(ctx, cand, ReasonJudgeUnreadable, detail)`
     5. `l.abandon(ctx, d.LaneID, rec.RunID, head, detail)` (pins `head` at `refs/tillr/runs/<rec.RunID>` while `refs/tillr/runs/<answer-run-id>` remains pinned at `head`)
     6. `l.markExamined(ctx, d)`
   - Reusing `ReasonJudgeUnreadable` keeps full compatibility with [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), automatic deduplicated defect filing via `isRoutineDefectEscalatable` in [`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go), and operator clearance via `AuthorizeDesignRetry` in [`tools/tillr-drain/internal/desk/design_retry.go`](../../tools/tillr-drain/internal/desk/design_retry.go), without mutating `item.conflict` out of `Status: "awaiting", WaitingOn: "design"`.

3. **Defense-in-depth in `(*Loop).reportedBlock` (`tools/tillr-drain/drain/blocked.go`):**
   - At the start of the `if d.BlockConflict != nil` branch in `reportedBlock`, reject `isConflictAnswerNode(d, "check")` with an internal error so no future caller can accidentally route `check` through `designReadingOf` / `settleDesignStatement` and reset `item.conflict` to `raised` / `DesignRunID: ""`.

---

## 4. Scope, reference update, pack sync, and verification (`D-CACB4`)

- **No new domain `.go` file in `tools/tillr-drain/drain/`:** Implement `(*Loop).settleConflictCheckNoVerdict` inside existing [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) and the defense-in-depth guard inside existing [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go), keeping `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) green.
- **No check-node scout prompt edits:** Consistent with prior amendments on this request (`amend-item-request-fcd7065a00-1` through `amend-item-request-fcd7065a00-4`), [`config/tillr/workflows/conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json) defines no check-node scout prompts or hardcoded scout model defaults; mechanical per-seat `subagent-policy.json` staging belongs to `docs/design/tillr-plan-step-and-seat-selection-plan.md`, not this item.
- **Reference doc and pack mirror sync in the build commit:** When the build lands the code, update [Section 4.2 of `docs/reference/tillr-conflict-answer-check.md`](../reference/tillr-conflict-answer-check.md#42-check-outcomes) to add the row for `check` exiting `RESULT: blocked` / `RESULT: failed` / missing report without a verdict, and run `just pack-sync` so mirrored pack files stay synchronized.
- **Required unit tests in [`tools/tillr-drain/drain/conflict_answer_settle_test.go`](../../tools/tillr-drain/drain/conflict_answer_settle_test.go):**
  1. **`answer` commits cleanly, then `check` exits `RESULT: blocked` (`OBSTACLE: tooling`) without a verdict (first exit):**
     - `settleNode` does **not** reset `item.conflict` to `Status: "raised"` / `DesignRunID: ""` and does **not** append `"committed nothing and named no next actor"`.
     - `item.conflict` stays `Status: "awaiting", WaitingOn: "design"`.
     - `worktree` `HEAD` and pinned ref preserve `answer`'s committed candidate SHA.
     - `pendingWork` holds a ready `WorkflowRestart` decision for `check` (`NodeIndex == 1`, `NodeBaseSHA == answerHead`, `-check-blocked` run ID, fresh session), and `Plan` dispatches `check` (`NodeIndex == 1`), **not** `answer` (`NodeIndex == 0`) from clean trunk.
  2. **Restarted `-check-blocked` `check` exits `RESULT: blocked` (`OBSTACLE: tooling`) again (repeat exit):**
     - `settleNode` records `node_runs.outcome = 'failed'`, holds via `ReasonJudgeUnreadable` (`ItemFault.HeadSHA == answerHead` and `RefusedSteps[ReasonJudgeUnreadable] == 1`), pins `answerHead`, leaves `item.conflict` in `Status: "awaiting", WaitingOn: "design"`, and `Plan` returns `ActionHold` (`ReasonJudgeUnreadable`) without restarting `answer` from clean trunk.
  3. **Direct `check` `RESULT: failed` and missing-report cases (table or subtests):**
     - Verify both route through the same single-retry-then-`ReasonJudgeUnreadable`-hold contract without calling `reportedBlock` or discarding `answer`'s committed candidate SHA.

---

## 5. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed operator request, standing owner rulings, and the existing [`conflict-answer@v1`](../reference/tillr-conflict-answer-check.md) contract on 2026-12-17), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-CACB1"></a>`D-CACB1` | **Keep `item.conflict` in `Status: "awaiting", WaitingOn: "design"` while `check` retries or holds, and preserve `answer`'s committed candidate SHA via existing pin refs (`refs/tillr/runs/<answer-run-id>`, `refs/tillr/runs/<check-run-id>`), `Decision.NodeBaseSHA`, and `ItemFault.HeadSHA`.** | Adding a new `Status`/`WaitingOn` value, reusing `answered`/`WaitingOn: "build"`, resetting to `raised`/`DesignRunID: ""`, adding a new `item.Conflict` field, or overloading `DesignBranchHeadSHA`. | Designer (from operator request), 2026-12-17 | Preserves `D-CA1`, `D-JL32`, and early-branch `DesignBranchHeadSHA` invariants while reusing `Plan`'s existing `conflictLive` and `faultHeld` scheduling paths. |
| <a id="D-CACB2"></a>`D-CACB2` | **Intercept `isConflictAnswerNode(d, "check")` non-verdict exits (`RESULT: blocked`, `RESULT: trunk-broken`, `RESULT: failed`, and missing agent report) in `(*Loop).settleNodeFormat` via a new helper `(*Loop).settleConflictCheckNoVerdict`, and restart `check` once in a fresh session via `(*Loop).recordWorkflowRestart` with reason `"check-blocked"` against `answer`'s preserved candidate SHA.** | Letting `check` fall through to `reportedBlock` or `refuseReportMissing`, holding immediately on the first transient tooling obstacle without one fresh retry, or adding a numeric retry counter. | Designer (from operator request), 2026-12-17 | Obeys [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) and [Landing principles Section 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop) (structural stop on repeat, no retry budget) and matches `conflict-answer@v1`'s existing `readonly-reset` restart path. |
| <a id="D-CACB3"></a>`D-CACB3` | **On a repeat `-check-blocked` non-verdict exit, settle `nodeOutcome("failed")`, hold via `(*Loop).holdJudge` and `(*Loop).holdItemFault` (`ReasonJudgeUnreadable`, `HeadSHA: head`, detail carrying parsed obstacle fields), pin `head` via `(*Loop).abandon`, call `(*Loop).markExamined`, and guard `(*Loop).reportedBlock` against `isConflictAnswerNode(d, "check")`.** | Inventing a separate hold reason outside `AuthorizeDesignRetry`'s `clearableFault` list, abandoning back to trunk `base`, or looping indefinitely on persistent tooling failures. | Designer (from operator request), 2026-12-17 | Matches `D-CA4` (`validateConflictCheckVerdict` repeat hold), preserves `holdrules.go` / `isRoutineDefectEscalatable` / `AuthorizeDesignRetry` compatibility, and guarantees `answer` is never discarded. |
| <a id="D-CACB4"></a>`D-CACB4` | **Deliver in existing files (`tools/tillr-drain/drain/workflow.go`, `tools/tillr-drain/drain/blocked.go`, `tools/tillr-drain/drain/conflict_answer_settle_test.go`, `docs/reference/tillr-conflict-answer-check.md` Section 4.2, and `just pack-sync`) with zero new domain `.go` files in `tools/tillr-drain/drain/` and no check-node scout prompt edits.** | Creating a new domain `.go` file in `tools/tillr-drain/drain/` or editing check-node prompts for scout models. | Designer (from operator request), 2026-12-17 | Keeps `TestArchitecture` green, keeps `stage: CURRENT` reference docs and pack mirrors synchronized on landing, and preserves prior F3/F7 amendments (`amend-item-request-fcd7065a00-1`–`4`). |
