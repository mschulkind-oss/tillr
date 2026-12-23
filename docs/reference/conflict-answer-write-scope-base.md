---
title: "Conflict-answer write_scope node-base binding and ancestor-safe settlement"
status: accepted
stage: CURRENT
verified: 2026-12-23
verified_commit: 152d620e1df5ee9aae5e753da640a868a9948ae5
covers:
  - tools/tillr-drain/internal/planner/plan.go
  - tools/tillr-drain/drain/loop.go
  - tools/tillr-drain/drain/workflow.go
  - tools/tillr-drain/drain/owner_question.go
  - tools/tillr-drain/drain/blocked.go
  - tools/tillr-drain/drain/preserved.go
  - tools/tillr-drain/internal/lanepool/lane_base.go
  - tools/tillr-drain/internal/lanepool/preserved.go
  - tools/tillr-drain/drain/conflict_answer_stale_objector_test.go
tags:
  - tillr
  - drain
  - conflict-answer
  - write-scope
  - reference
summary: "How tillr-drain binds conflict-answer@v1 worker_session.node_base_sha to the actual checked-out commit during planning and staging, and guards fenceDiffBase, conflictAnswerDiffBase, conflictAnswerSettlementBase, settleNodeFormat, settleConflictAnswerMechanical, check verdict validation, and owner-question settlement against non-ancestor sibling objector heads and stale resume-merge bases."
vantage:
  status-chip: true
---

# Conflict-answer `write_scope` node-base binding and ancestor-safe settlement

**Status:** Verified 2026-12-23 against `152d620e1df5ee9aae5e753da640a868a9948ae5`. Built on `main` in `022152fbed7131633e22c1e553ae1bb26ce340c4`, with subsequent staging staleness and resume-merge refinements verified on `152d620e1df5ee9aae5e753da640a868a9948ae5`. Designer's decisions [`D-CAW1`](#D-CAW1) through [`D-CAW4`](#D-CAW4) (synthesized from the filed conflict-answer sibling-base defect report and existing `tools/tillr-drain` conflict-answer and boundary-fence contracts; open to owner overturn) are preserved in [Why it's this way](#why-its-this-way).

When `tillr-drain` runs a `conflict-answer@v1` `answer` node in a worktree checked out at `base_sha` while the conflict record still carries a sibling `objector_head_sha`, diffing `objector_head_sha..head_sha` compares across sibling commits and attributes the inverse of the objector's out-of-scope edits to the designer's commit. `tillr-drain` prevents false `boundary-scope-escape` refusals and stale `WorkerSession` propagation through two layers: (1) keeping `Decision.NodeBaseSHA` (`worker_session.node_base_sha`) aligned with the commit actually checked out in the node worktree at planning and staging, and (2) guarding post-node `write_scope` diffing and every `conflict-answer@v1` settlement path so a non-ancestor or stale pre-merge base never widens the node's diff while genuine out-of-scope edits by the `answer` node remain refused.

| Component | Lives in |
| :--- | :--- |
| Pure node-base planning and returned-session guard | [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) (`(*planner).planItems`) |
| Skip-objector predicate and trunk fork-point helper | [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) (`conflictAnswerSkipsObjectorHead`, `objectorHeadStale`, `workerForkPoint`) |
| Fresh-objector staleness proof, staging confirmation, ancestor-safe fence diff base, and general owner-question settlement | [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) (`(*Loop).stageDispatches`, `(*Loop).freshAnswerObjectorStale`, `(*Loop).fenceDiffBase`, `(*Loop).settle`) |
| Shared `conflict-answer` diff/settlement base helpers, format-settlement guard, mechanical checks, and `check` verdict base selection | [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) (`isConflictAnswerNode`, `(*Loop).conflictAnswerDiffBase`, `(*Loop).conflictAnswerSettlementBase`, `(*Loop).settleNodeFormat`, `(*Loop).settleConflictAnswerMechanical`, `(*Loop).validateConflictCheckVerdict`) |
| Workflow `answer` owner-question settlement | [`tools/tillr-drain/drain/owner_question.go`](../../tools/tillr-drain/drain/owner_question.go) (`(*Loop).settleWorkflowOwnerQuestion`) |
| Git ancestry and candidate-lineage clamping | [`tools/tillr-drain/internal/lanepool/lane_base.go`](../../tools/tillr-drain/internal/lanepool/lane_base.go) (`ContainsCommit`, `DonorPredatesTrunkUpdate`), [`tools/tillr-drain/internal/lanepool/preserved.go`](../../tools/tillr-drain/internal/lanepool/preserved.go) (`NodeBaseOnCandidate`), bridged via [`tools/tillr-drain/drain/preserved.go`](../../tools/tillr-drain/drain/preserved.go) (`(*Loop).nodeBaseOnCandidate`) |
| Regression coverage | [`tools/tillr-drain/drain/conflict_answer_stale_objector_test.go`](../../tools/tillr-drain/drain/conflict_answer_stale_objector_test.go) |

**Reads with:** [Conflict-answer check (`conflict-answer@v1`)](./tillr-conflict-answer-check.md) (two-stage `answer -> check` workflow, mechanical checks, and contradiction return), [Gate non-ancestor precondition](./gate-non-ancestor-precondition.md) (why `tillr-gate` and `tillr-land` require `base_sha` ancestry on landing candidates), [Item graphs](./tillr-item-graphs.md) (workflow nodes and `write_scope`), and [Judge and lifecycle](./tillr-judge-and-lifecycle.md) (`D-JL9` conflict lifecycle).

**Terms:**

- **`conflict-answer@v1`:** The tracked two-stage workflow (`answer` on `design` followed by `check` on `review`) for committing `conflict-design` dispatches (see [Conflict-answer check](./tillr-conflict-answer-check.md#2-the-conflict-answerv1-workflow-and-attachment)).
- **`objector_head_sha` (`BlockConflict.ObjectorHeadSHA`):** The commit SHA recorded on an `item.conflict` naming the blocked item's worktree head when the worker raised the conflict.
- **Sibling commit:** A commit (such as an earlier `objector_head_sha`) that descends from an ancestor of `head_sha` on another branch rather than lying on `head_sha`'s own ancestry line (`ContainsCommit(target, base, head)` is false).
- **`WorkerSession`:** The persisted workflow-node session handoff record in `tools/tillr-drain` carrying `BaseSHA`, `HeadSHA`, `NodeBaseSHA`, `Workflow`, `NodeIndex`, and `Attempt` across fence-refusal returns.
- **`NodeBaseSHA` (`worker_session.node_base_sha`):** The starting commit SHA recorded on `Decision` and `WorkerSession` for a workflow node's diff and `write_scope` check, persisted across node staging and refusal returns.
- **`write_scope` / `boundary-scope-escape`:** The per-node path fence enforced by `(*Loop).changeFenceEscapeAt` (`RefusalFence`) against the node's committed diff (`nodeBase..head`).
- **`TriageVersion` (`BlockConflict.TriageVersion`):** Non-empty marker identifying a document-triage conflict (which stages on `base_sha` rather than a worker's `objector_head_sha`).
- **`pieceScopeReturn`:** The return predicate in [`tools/tillr-drain/drain/verify_return.go`](../../tools/tillr-drain/drain/verify_return.go) matching a fence refusal with non-empty `ScopeEscapes` and a `WorkerSession` carrying a workflow and valid node index.
- **`ContainsCommit`:** The ancestry predicate in [`tools/tillr-drain/internal/lanepool/lane_base.go`](../../tools/tillr-drain/internal/lanepool/lane_base.go) wrapping `git merge-base --is-ancestor` with recorded `trunk_rewrites` translation (`fixer.RewriteTranslate`).

---

## 1. Invariants and boundaries

- **Checked-out node-base truth ([`D-CAW1`](#D-CAW1)).** `Decision.NodeBaseSHA` (and the persisted `worker_session.node_base_sha`) matches the commit actually checked out in the node worktree when the node starts: `base_sha` when starting on `base_sha` (including triage conflicts, skipped objector heads, and stale objector heads proved on trunk), `DesignContinuationHead` when resuming a designer branch, and `objector_head_sha` only when the worktree genuinely starts on `objector_head_sha`.
- **No sibling-branch `write_scope` diffs ([`D-CAW2`](#D-CAW2), [`D-CAW3`](#D-CAW3)).** A sibling `objector_head_sha` that modified out-of-scope files never causes `fenceDiffBase`, `settleNodeFormat`, `settleConflictAnswerMechanical`, `check` verdict validation, or owner-question settlement to diff `objector_head_sha..head_sha` or raise a false `boundary-scope-escape` refusal.
- **No stale resume-merge sweep.** When a resumed `conflict-answer` node merges newer trunk (`base_sha`) into its branch, `conflictAnswerDiffBase` resolves the diff base to `base` whenever the proposed `objectorOrNodeBase` is behind `base` or `base` is not an ancestor of `objectorOrNodeBase`, excluding unrelated trunk files introduced by the merge.
- **Full `write_scope` enforcement preserved ([`D-CAW3`](#D-CAW3)).** `write_scope` checks are never waived for `conflict-answer@v1` nodes. Any out-of-scope edit committed by the `answer` node itself is refused with `RefusalFence` (`boundary-scope-escape`), and the persisted `WorkerSession` records the resolved ancestor `nodeBase` rather than a sibling `objector_head_sha`.
- **Distinct from gate landing-candidate ancestry.** `fenceDiffBase` resolves a node-local `write_scope` diff base during post-node enforcement. It never substitutes `merge-base` as `--base` for `tillr-gate` or `tillr-land` verdict binding on an un-rebased candidate (see [Gate non-ancestor precondition Section 1](./gate-non-ancestor-precondition.md#1-precondition-boundary-and-why-merge-base-substitution-is-forbidden), [`D-GNA1`](./gate-non-ancestor-precondition.md#D-GNA1)).

### What this mechanism does not cover

- **Waiving read-only node checks.** The non-ancestor repair in `settleNodeFormat` applies only to writing stages (`!l.nonLanding && effectiveAccess == "write"`); read-only `check` boundary enforcement is unaffected.
- **Separate fork repositories in `fenceDiffBase`.** When `sharesRepository(ctx, c.Worktree)` returns false or unknown, `fenceDiffBase` preserves `c.BaseSHA` unchanged.
- **Replaying kept objector commits onto trunk.** Keeping a current `objector_head_sha` checks out that commit directly; advancing the item branch onto newer trunk remains the item's take-in step.

---

## 2. Node-base truth at planning and staging (`D-CAW1`)

### 2.1 Pure planning rule (`(*planner).planItems`)

In [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), `(*planner).planItems` assigns `decision.NodeBaseSHA` for a `conflict-answer` workflow (`conflictWorkflow`) using the same predicate as staging:

1. **Trunk-mode propagation:** Sets `decision.ConflictAnswerOnTrunk = true` when `objectorHeadStale(decision.BlockConflict)` holds (`ObjectorHeadSHA != "" && ObjectorHeadSHA == LastTakeInSHA`) or when the item's previous refusal was `runhistory.RefusalConflict`.
2. **Conflict node-base selection:** When `decision.BlockConflict.ObjectorHeadSHA != ""`:
   - Uses `decision.DesignContinuationHead` when non-empty.
   - Clears `decision.NodeBaseSHA = ""` (deferring to staged `base_sha`) when `conflictAnswerSkipsObjectorHead(decision)` is true or `decision.BlockConflict.TriageVersion != ""`.
   - Assigns `decision.NodeBaseSHA = decision.BlockConflict.ObjectorHeadSHA` only when `TriageVersion == ""`, `!conflictAnswerSkipsObjectorHead(decision)`, and `DesignContinuationHead == ""`.
3. **Returned-session guard:** When resuming from `verifyBuildReturn`, `verifyNoVerdictReturn`, `pieceScopeReturn`, `readOnlyBoundaryReturn`, or a non-session `gateBuildReturn`, `planItems` suppresses overwriting `decision.NodeBaseSHA = decision.Returned.WorkerSession.HeadSHA` whenever `staleConflictObjector` holds (`Returned.WorkerSession.HeadSHA == BlockConflict.ObjectorHeadSHA` while `TriageVersion != "" || conflictAnswerSkipsObjectorHead(decision)`).

`conflictAnswerSkipsObjectorHead` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) returns `true` for a conflict decision when `objectorHeadStale(d.BlockConflict)` holds, when `d.Returned` is `RefusalConflict` or a `RefusalNoOp` whose detail contains `"OBSTACLE: trunk"`, or when `d.ConflictAnswerOnTrunk` is set.

### 2.2 Staging staleness proof and checkout confirmation (`(*Loop).stageDispatches`)

In [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), `(*Loop).stageDispatches` confirms `NodeBaseSHA` against both objector freshness and the staged worktree before `recordStagedNode` writes `worker_session`:

1. **Fresh objector freshness proof (`freshAnswerObjectorStale`):** For a non-continuation, non-triage conflict with `ObjectorHeadSHA != ""` and `!conflictAnswerSkipsObjectorHead(decision)`, `stageDispatches` calls `(*Loop).freshAnswerObjectorStale(ctx, decision, mainSHA)`. That helper marks the objector stale when `ObjectorHeadSHA == mainSHA`, when `containsCommit(ctx, l.cfg.Root, ObjectorHeadSHA, mainSHA)` is true, or when `lanepool.DonorPredatesTrunkUpdate` proves the donor predates a landed trunk definition update (using `LastTakeInSHA` or `git merge-base`).
   - If stale, `stageDispatches` sets `ConflictAnswerOnTrunk = true` on both `decision` and `spec`, clears `decision.NodeBaseSHA` if it equals `ObjectorHeadSHA`, and stages on `baseSHA` with empty `KeptHeadSHA`.
   - If a lookup returns an error, `stageDispatches` records a durable hold through `failStage` instead of silently falling back to `ObjectorHeadSHA`.
   - If current, `stageDispatches` sets `spec.KeptHeadSHA = decision.BlockConflict.ObjectorHeadSHA` and `spec.KeptItemBaseSHA` to `LastTakeInSHA` (or `mainSHA` when empty).
2. **Explicit skip/triage clear:** On the `else if` branch for `conflict-answer` decisions where `DesignContinuationHead == ""` and `decision.NodeBaseSHA == ObjectorHeadSHA` while `TriageVersion != "" || conflictAnswerSkipsObjectorHead(decision)`, `stageDispatches` clears `decision.NodeBaseSHA = ""`.
3. **Post-checkout resolution before `recordStagedNode`:**
   - For read-only non-evaluator nodes (`spec.Node.Access == "read_only" && !l.nonLanding`), `decision.NodeBaseSHA` is set to the lane's checked-out `HEAD`.
   - For writing nodes, `decision.NodeBaseSHA` falls back to `l.laneBase(decision.LaneID)` whenever it is empty, on a fresh node-0 dispatch with no `KeptHeadSHA`, or when a `conflict-answer` node has no `KeptHeadSHA` and no `DesignContinuationHead` yet still carries `NodeBaseSHA == ObjectorHeadSHA`.
   - `stageDispatches` then normalizes `decision.NodeBaseSHA` via `l.baseInCheckout` (holding on `ReasonPreserveFailed` if unreadable) and, when `!l.nonLanding`, clamps it via `l.nodeBaseOnCandidate(ctx, target, laneBase, head, decision.NodeBaseSHA)`. `lanepool.NodeBaseOnCandidate` in [`tools/tillr-drain/internal/lanepool/preserved.go`](../../tools/tillr-drain/internal/lanepool/preserved.go) returns `head` if the proposed `nodeBase` is not contained in `head`, is not at or after `itemBase`, or fails a containment probe.

---

## 3. Guarding post-node `write_scope` diffing and settlement (`D-CAW2`, `D-CAW3`)

### 3.1 Ancestor-safe `fenceDiffBase` (`D-CAW2`)

In [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), `(*Loop).fenceDiffBase(ctx, c)` resolves the base commit for `changeFenceEscapeAt`:

1. **Fast exits:** Returns `c.BaseSHA` immediately when `c.BaseSHA == ""`, `c.HeadSHA == ""`, `c.BaseSHA == c.HeadSHA`, or `sharesRepository(ctx, c.Worktree)` is false or unknown.
2. **Ancestry and trunk merge-base lookup:** Calls `containsCommit(ctx, c.Worktree, c.BaseSHA, c.HeadSHA)` and `git merge-base --all <head> <trunkRef>`, propagating any Git error loudly instead of waiving `write_scope`.
3. **When `c.BaseSHA` is not an ancestor of `c.HeadSHA` (`!baseOnHead`):** Never returns the non-ancestor `c.BaseSHA`.
   - If `merge-base --all` returned a single commit (`singleShared`), returns `shared`.
   - Otherwise computes `git merge-base <c.BaseSHA> <c.HeadSHA>` and returns it when non-empty (or returns an error if Git fails or returns empty).
4. **When `c.BaseSHA` is an ancestor of `c.HeadSHA` (`baseOnHead`):**
   - If `!singleShared || shared == c.BaseSHA`, returns `c.BaseSHA`.
   - If `c.HeadSHA` is itself contained in `trunkRef` (`headOnTrunk`), or if `c.BaseSHA` is contained in `shared` (`baseOnShared`), returns `shared` so intervening trunk landings are excluded from the node's diff while earlier unlanded workflow-node commits stay excluded.
   - Otherwise (including optional containment-probe errors on these two checks) keeps `c.BaseSHA`.

### 3.2 Shared helpers `conflictAnswerDiffBase` and `conflictAnswerSettlementBase` (`D-CAW3`)

Two helpers in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) supply ancestor-safe, merge-safe diff bases across `conflict-answer@v1` settlement:

- **`(*Loop).conflictAnswerDiffBase(ctx, target, base, objectorOrNodeBase, head)`:**
  - When any required input is empty or `objectorOrNodeBase == base`, returns `objectorOrNodeBase` if non-empty else `base`.
  - Checks `containsCommit(ctx, target, base, head)`; if `base` is not on `head` (or the probe fails), returns `objectorOrNodeBase`.
  - Checks `containsCommit(ctx, target, objectorOrNodeBase, head)`; if `objectorOrNodeBase` is not an ancestor of `head` (or the probe fails), returns `base`.
  - Checks whether `objectorOrNodeBase` is behind `base` (`nodeBehindBase`) or whether `base` is not behind `objectorOrNodeBase` (`!baseBehindNode`, as when a resumed branch merged newer trunk `base`); in either case returns `base` so unrelated trunk commits are excluded from the node's `write_scope`.
  - Otherwise returns `objectorOrNodeBase`.
- **`(*Loop).conflictAnswerSettlementBase(ctx, d, target, base, head)`:**
  - If `d.DesignContinuationHead != ""` and `target != "" && head != ""` and `containsCommit(ctx, target, d.DesignContinuationHead, head)` succeeds and returns `true`, returns `l.conflictAnswerDiffBase(ctx, target, base, d.DesignContinuationHead, head)`.
  - Else if `d.BlockConflict != nil && d.BlockConflict.TriageVersion == "" && d.BlockConflict.ObjectorHeadSHA != "" && !conflictAnswerSkipsObjectorHead(d)`: when `target != "" && head != ""`, requires `containsCommit(ctx, target, ObjectorHeadSHA, head)` to succeed and return `true` (returning `base` otherwise), then returns `l.conflictAnswerDiffBase(ctx, target, base, ObjectorHeadSHA, head)`.
  - Otherwise returns `base`.

### 3.3 Settlement call sites (`D-CAW3`)

Every post-node fence and settlement site applies these guards:

1. **`(*Loop).settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)):**
   - Reads `nodeBase` from `d.NodeBaseSHA` (updating to `BaseSHAFile` when `trunkgreen.ReadRebasedBase` recorded a lane rebase, and defaulting to `l.laneBase(d.LaneID)` or `base`).
   - For `isConflictAnswerNode(d, "answer")`, immediately resolves `nodeBase = l.conflictAnswerDiffBase(ctx, target, base, nodeBase, head)`.
   - On writing stages (`!l.nonLanding && effectiveAccess == "write"`), before calling `changeFenceEscapeAt` and before constructing `WorkerSession{HeadSHA: nodeBase, NodeBaseSHA: nodeBase}` on a fence refusal, checks `containsCommit(ctx, target, nodeBase, head)`. If `ancErr == nil && !onHead`, repairs `nodeBase` to `base` (when `base` is an ancestor of `head`) or to `l.fenceDiffBase(ctx, Candidate{Worktree: target, BaseSHA: nodeBase, HeadSHA: head})`. Both `changeFenceEscapeAt` and `nodeChangedPaths`, and any persisted `WorkerSession` on refusal, use this repaired ancestor `nodeBase`.
2. **`(*Loop).settleConflictAnswerMechanical` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)):**
   - Computes `candBase := l.conflictAnswerSettlementBase(ctx, d, target, base, head)` and sets `ConflictAnswerOnTrunk: conflictAnswerSkipsObjectorHead(d)` on the candidate passed to item-block verification and fast document gating.
3. **`check` verdict validation in `(*Loop).settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)):**
   - For `isConflictAnswerNode(d, "check")`, computes `checkBase := l.conflictAnswerSettlementBase(ctx, d, target, base, head)`, advances it via `l.workerForkPoint`, and passes `checkBase` to `validateConflictCheckVerdict` (which reads the verdict at the absolute path under `nodeOutputsDir` and diffs `checkBase..head`) and `tryApplyConflictCorrections`.
4. **Owner-question settlement (`(*Loop).settle` and `(*Loop).settleWorkflowOwnerQuestion`):**
   - In [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), the `decision.BlockConflict != nil && (designNextActor(log) == DesignNextOwner || isOwnerObstacleReport(log))` branch computes `nodeBase := l.conflictAnswerSettlementBase(ctx, decision, target, l.settleBase(lane, mainSHA), headSHA)` before calling `findCommittedOwnerQuestion`.
   - In [`tools/tillr-drain/drain/owner_question.go`](../../tools/tillr-drain/drain/owner_question.go), `(*Loop).settleWorkflowOwnerQuestion` (invoked from `settleNodeFormat` for `answer` + `DesignNextOwner` after `nodeBase` has already passed `conflictAnswerDiffBase` and the writing-stage ancestry guard) starts from `commitBase := nodeBase` and calls `l.conflictAnswerSettlementBase(ctx, d, target, base, head)` when `commitBase == "" || commitBase == base`.

---

## 4. Verification coverage

Regression coverage in [`tools/tillr-drain/drain/conflict_answer_stale_objector_test.go`](../../tools/tillr-drain/drain/conflict_answer_stale_objector_test.go) locks planning, staging, diffing, settlement, and stale-objector handling:

- **Planning and staging (`TestConflictAnswerStageNodeBaseSHAWithTriageVersion`, `TestStageDispatchesSkipsObjectorHeadAlreadyOnTrunk`, `TestStageDispatchesConflictAnswerAtOrContainedInTrunk`, `TestStageDispatchesConflictAnswerDonorPredatesLandedTrunkUpdate`, `TestStageDispatchesConflictAnswerKeepsCurrentObjectorHead`, `TestStageDispatchesConflictAnswerNoBuildCommitUsesSkipPath`, `TestStageDispatchesConflictAnswerLookupErrorHoldsUntilExplicitRecovery`, `TestConflictAnswerTypedFaultKeepsExistingClearCommand`):** verifies `NodeBaseSHA == base_sha` for triage/trunk-staged answers, staleness proofs via `freshAnswerObjectorStale`, durable `stage-failed` holds on lookup errors, and retention of current objector heads.
- **Sibling-objector `write_scope` and settlement (`TestConflictAnswerWriteScopeDiffsBaseSHANotStaleObjectorHead`, `TestConflictAnswerSiblingObjectorWriteScopeAndSettlement`, `TestSettleNodeFormatNonAncestorNodeBase`, `TestSettleWorkflowOwnerQuestionSiblingObjector`, `TestConflictFixIgnoresStaleObjectorHeadWhenAnswerRanOnMain`):** verifies that a sibling objector commit touching an out-of-scope file produces no false `boundary-scope-escape` refusal on an in-scope answer or owner question, while a genuine answer-owned out-of-scope edit is still refused naming only the answer's offending path and persisting the true ancestor `base_sha` in `WorkerSession`.
- **Resumed-merge base fencing (`TestStagedBaseFencesConflictAnswerSettlementAfterResumeMerge`):** verifies that `conflictAnswerDiffBase` and `conflictAnswerSettlementBase` resolve a stale merged continuation head to the staged `base`, excluding unrelated trunk files while still refusing genuine answer-owned escapes.

---

## Why it's this way

Before `022152fbed7131633e22c1e553ae1bb26ce340c4`, four mismatches combined into a self-reinforcing refusal loop: `planner.planItems` assigned `ObjectorHeadSHA` without checking `TriageVersion == ""`, `pieceScopeReturn` copied stale `WorkerSession.HeadSHA` into `NodeBaseSHA`, `fenceDiffBase` returned a non-ancestor `c.BaseSHA` unchanged when `prior != c.BaseSHA`, and post-node settlement helpers substituted `ObjectorHeadSHA` or persisted `d.NodeBaseSHA` without checking ancestry against `head`.

All entries below are **designer's decisions** (synthesized from the filed conflict-answer sibling-base defect report and existing `tools/tillr-drain` conflict-answer and boundary-fence contracts on 2026-12-08), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-CAW1"></a>`D-CAW1` | **Align `planner.planItems` and `stageDispatches` so `conflict-answer@v1` sets `NodeBaseSHA` / `worker_session.node_base_sha` to the commit actually checked out in the node worktree (`base_sha` when starting from `base_sha` or `TriageVersion != ""`; `objector_head_sha` only when starting from `objector_head_sha`).** | Relying solely on post-staging clamping while leaving `planner.planItems` setting `ObjectorHeadSHA` unconditionally. | Designer (from filed defect report; owner may overturn), 2026-12-08 | Keeps planner decisions, `drain.started` events, `pieceScopeReturn` handoffs, and staged worktrees consistent on one source of truth. |
| <a id="D-CAW2"></a>`D-CAW2` | **Guard `fenceDiffBase` with an ancestry check (`ContainsCommit(c.Worktree, c.BaseSHA, c.HeadSHA)`) and fall back to `merge-base(head, trunk)` (or `merge-base(c.BaseSHA, c.HeadSHA)`) when `c.BaseSHA` is a non-ancestor sibling commit.** | Returning `c.BaseSHA` unchanged whenever `c.BaseSHA` is not an ancestor of `merge-base(head, trunk)`. | Designer (from filed defect report; owner may overturn), 2026-12-08 | Prevents sibling-branch diffs (`objector_head_sha..head_sha`) from attributing the inverse of objector edits to the current node while preserving trunk-advance exclusion for valid ancestors. |
| <a id="D-CAW3"></a>`D-CAW3` | **Guard `settleNodeFormat`, `settleConflictAnswerMechanical`, `check` verdict base selection, and owner-question settlement so diff and settlement bases must be an ancestor of `head` and only use `ObjectorHeadSHA` when `TriageVersion == ""`, `!conflictAnswerSkipsObjectorHead(d)`, and it is an ancestor of `head`.** | Disabling `write_scope` enforcement for `conflict-answer@v1` nodes, or blindly persisting `d.NodeBaseSHA` into `WorkerSession` on refusal. | Designer (from filed defect report; owner may overturn), 2026-12-08 | Preserves full `write_scope` enforcement on the node's own commits, protects in-flight pre-fix sessions, and stops bad `nodeBase` values from propagating across retries. |
| <a id="D-CAW4"></a>`D-CAW4` | **Deliver as one trunk-green slice (`caw1`) inside `tools/tillr-drain` with regression tests and synced `yolo-packs/tillr/` mirror, adding no new domain `.go` file in `tools/tillr-drain/drain/`.** | Splitting planning and settlement guards across two separate commits. | Designer (from filed defect report; owner may overturn), 2026-12-08 | All touched sites live in one Go module and are verified together by end-to-end regression tests while preserving `TestArchitecture`. |
