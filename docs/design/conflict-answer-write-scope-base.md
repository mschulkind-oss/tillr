---
title: "Prevent conflict-answer write_scope from diffing a sibling objector head"
status: accepted
stage: BUILT
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - drain
  - conflict-answer
  - write-scope
  - design
summary: "The landed conflict-answer@v1 implementation binds worker_session.node_base_sha to the checked-out node commit and guards post-node write_scope diffing and settlement so a non-ancestor nodeBase cannot trigger false boundary-scope-escape refusals. All planned caw1 work landed in 022152fbed7131633e22c1e553ae1bb26ce340c4."
depends-on:
  - ../reference/tillr-conflict-answer-check.md
  - ../reference/gate-non-ancestor-precondition.md
vantage:
  status-chip: true
---

# Prevent `conflict-answer` `write_scope` from diffing a sibling objector head

**Status:** Built on `main` at `022152fbed7131633e22c1e553ae1bb26ce340c4` (2026-12-15). The `caw1` implementation landed with its regression coverage and synced pack mirror; zero build tasks remain. The original diagnosis was verified against `083b3e65ef80` on 2026-12-08, and this document was re-verified against base `3537bed9b836829a43a22f16795490721fc858ee` on 2026-12-22. [`D-CAW1`](#D-CAW1) through [`D-CAW4`](#D-CAW4) in the [Decision Ledger](#5-decision-ledger) are designer's decisions (synthesized from Flapboard `` and the existing [`tools/tillr-drain`](../../tools/tillr-drain/) conflict-answer and boundary-fence contracts), not owner rulings; the owner may overturn any of them. The completed implementation slice is recorded in [`conflict-answer-write-scope-base-plan.md`](./conflict-answer-write-scope-base-plan.md).

> **In short.** When `tillr-drain` runs a `conflict-answer@v1` `answer` node on a worktree checked out at `base_sha`, an earlier sibling `objector_head_sha` can still be recorded as `Decision.NodeBaseSHA` / `worker_session.node_base_sha` or substituted directly during settlement. Post-node `write_scope` diffing then compares `objector_head_sha..head_sha` across sibling commits, observes the inverse of the objector's out-of-scope edits, falsely refuses the run as `node answer: boundary-scope-escape`, and propagates the bad `nodeBase` into the returned `WorkerSession` for the next attempt. Binding `node_base_sha` to the actual checked-out commit at planning/staging and guarding every post-node diff and settlement site against non-ancestor bases closes the defect permanently.

**Why it matters.** A false `boundary-scope-escape` refusal aborts a valid design answer, poisons `WorkerSession.HeadSHA` / `WorkerSession.NodeBaseSHA` with the sibling `objector_head_sha`, and traps subsequent attempts in a self-reinforcing refusal loop even though the designer touched only in-scope files.

**The shape.** Align `planner.planItems` and `stageDispatches` so `conflict-answer@v1` records `NodeBaseSHA` from the commit actually checked out in the node worktree (`base_sha` when starting on `base_sha`; `objector_head_sha` only when starting on `objector_head_sha`), and guard `fenceDiffBase`, `settleNodeFormat`, `settleConflictAnswerMechanical`, `settle` (owner-question path), and `validateConflictCheckVerdict` so a non-ancestor `nodeBase` never diffs across sibling commits or persists into a returned `WorkerSession`.

**Cost.** Zero new binaries, zero store schema changes, zero new files in `tools/tillr-drain/drain/` (preserving `TestArchitecture`), and zero relaxation of `write_scope` enforcement - every actual commit made by the node is still checked against its declared scope.

**Start at [Section 2](#2-node-base-truth-at-planning-and-staging-d-caw1)** - the exact checked-out base invariant and where the planner and stager diverge today.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), Flapboard `` and the existing `conflict-answer@v1` and ancestry contracts settle every behavioral boundary; designer's decisions [`D-CAW1`](#D-CAW1)–[`D-CAW4`](#D-CAW4) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./conflict-answer-write-scope-base-plan.md) (`caw1` implementation slice), [A check on a designer's answer to a conflict](../reference/tillr-conflict-answer-check.md), and [Restage or hold instead of looping on gate exit 4](../reference/gate-non-ancestor-precondition.md).

---

## 1. Diagnosis

Verified on `083b3e65ef80` on 2026-12-08 across [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), and [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go):

1. **Planner ignores `TriageVersion` when assigning `NodeBaseSHA`.** In `planner.planItems` (`tools/tillr-drain/internal/planner/plan.go`), the `conflictWorkflow && decision.BlockConflict != nil && decision.BlockConflict.ObjectorHeadSHA != ""` branch sets `decision.NodeBaseSHA = decision.BlockConflict.ObjectorHeadSHA` without checking `decision.BlockConflict.TriageVersion == ""`. By contrast, `stageDispatches` (`tools/tillr-drain/drain/loop.go`) only sets `spec.KeptHeadSHA = decision.BlockConflict.ObjectorHeadSHA` when `decision.BlockConflict.TriageVersion == "" && decision.BlockConflict.ObjectorHeadSHA != "" && !conflictAnswerSkipsObjectorHead(decision)`. When `TriageVersion != ""`, the worktree starts at `base_sha` while the decision carries `NodeBaseSHA = objector_head_sha`.
2. **Stale `WorkerSession` propagation on `pieceScopeReturn`.** In `planner.planItems`, a returned `pieceScopeReturn` unconditionally overwrites `decision.NodeBaseSHA = decision.Returned.WorkerSession.HeadSHA`, and `stageDispatches` copies `s.HeadSHA` into `spec.KeptHeadSHA` for fresh candidate returns. Once a refusal writes a bad sibling `nodeBase` into `WorkerSession{HeadSHA: nodeBase, NodeBaseSHA: nodeBase}`, the next attempt inherits the same bad base.
3. **`fenceDiffBase` leaves non-ancestor sibling bases intact.** In `tools/tillr-drain/drain/loop.go`, `fenceDiffBase` computes `shared = merge-base(head, trunk)` and `prior = merge-base(c.BaseSHA, shared)` and advances `c.BaseSHA` to `shared` only when `prior == c.BaseSHA`. When `c.BaseSHA` is a sibling `objector_head_sha` (a child of `base_sha` on another branch), `prior == base_sha != objector_head_sha`, so `fenceDiffBase` returns `objector_head_sha`. `changeFenceEscapeAt` then diffs `objector_head_sha..head_sha`, sees the inverse of the objector's out-of-scope files, and refuses the run with `boundary-scope-escape`.
4. **Post-node settlement trusts `nodeBase` and substitutes `ObjectorHeadSHA` without ancestry checks.**
   - `settleNodeFormat` (`tools/tillr-drain/drain/workflow.go`) passes `BaseSHA: nodeBase` (`d.NodeBaseSHA`) to `changeFenceEscapeAt` without verifying that `nodeBase` is an ancestor of `head`, and persists `WorkerSession{HeadSHA: nodeBase, NodeBaseSHA: nodeBase}` on refusal.
   - `settleConflictAnswerMechanical` and the `isConflictAnswerNode(d, "check")` path (`tools/tillr-drain/drain/workflow.go`), plus the `DesignNextOwner` branch in `settle` (`tools/tillr-drain/drain/loop.go`), assign `ObjectorHeadSHA` directly whenever `ObjectorHeadSHA != "" && !conflictAnswerSkipsObjectorHead(d)` - ignoring both `TriageVersion != ""` and whether `ObjectorHeadSHA` is an ancestor of `head`.

---

## 2. Node-base truth at planning and staging (`D-CAW1`)

The single invariant for `conflict-answer@v1` staging is: **`worker_session.node_base_sha` (`Decision.NodeBaseSHA`) must equal the commit actually checked out in the node worktree when the node starts.**

### 2.1 Pure planning rule (`planner.planItems`)

- Assign `decision.NodeBaseSHA` for a `conflict-answer` workflow using the same staging predicate as `stageDispatches`:
  - `decision.DesignContinuationHead` when continuing a designer branch (`DesignContinuationHead != ""`);
  - `""` (defer to the staged `base_sha`) when `conflictAnswerSkipsObjectorHead(decision)` **or** `decision.BlockConflict.TriageVersion != ""`;
  - `decision.BlockConflict.ObjectorHeadSHA` only when `decision.BlockConflict.TriageVersion == ""`, `!conflictAnswerSkipsObjectorHead(decision)`, and `ObjectorHeadSHA != ""`.
- When a `conflict-answer` decision resumes from `pieceScopeReturn`, do not overwrite `decision.NodeBaseSHA` with `Returned.WorkerSession.HeadSHA` if that SHA equals `BlockConflict.ObjectorHeadSHA` while the node is staged on `base_sha` (`TriageVersion != ""` or `conflictAnswerSkipsObjectorHead(decision)`).

### 2.2 Staging confirmation (`stageDispatches`)

- After the worktree is staged (and before `recordStagedNode` writes `worker_session`), resolve `decision.NodeBaseSHA` against the actual checked-out `HEAD` of the node worktree:
  - When the worktree is checked out at `base_sha` (no `KeptHeadSHA` and no `DesignContinuationHead`), `decision.NodeBaseSHA` is `base_sha`.
  - When `decision.NodeBaseSHA` is not an ancestor of the staged `HEAD` (verified via `lanepool.NodeBaseOnCandidate` / `lanepool.ContainsCommit`), clamp it to the staged `HEAD` so a non-ancestor SHA can never be persisted in `worker_session.node_base_sha`.
- **Rejected alternative:** Leaving `planner.planItems` inconsistent with `stageDispatches` and relying solely on post-staging clamping was rejected because planner unit tests, `drain.started` records, and `pieceScopeReturn` decisions read `Decision.NodeBaseSHA` before staging finishes.

---

## 3. Guarding post-node `write_scope` diffing and settlement (`D-CAW2`, `D-CAW3`)

Even with staging fixed, two cases still require defense-in-depth at settlement time: in-flight runs or persisted `WorkerSession` rows created before this change ships, and settlement helpers that recompute a base from `BlockConflict.ObjectorHeadSHA`.

### 3.1 Ancestor-safe `fenceDiffBase` (`D-CAW2`)

In `fenceDiffBase` (`tools/tillr-drain/drain/loop.go`), when `c.BaseSHA != ""` and `c.HeadSHA != ""` and `c.Worktree` shares the main repository:

1. Check whether `c.BaseSHA` is an ancestor of `c.HeadSHA` (`lanepool.ContainsCommit` / `git merge-base --is-ancestor`).
2. **When `c.BaseSHA` is an ancestor of `c.HeadSHA`:** preserve existing behavior - advance to `shared = merge-base(head, trunk)` when `shared` is a single commit and `c.BaseSHA` is an ancestor of `shared`, so intervening trunk landings are excluded while earlier unlanded workflow-node commits stay excluded.
3. **When `c.BaseSHA` is not an ancestor of `c.HeadSHA` (sibling branch commit such as `objector_head_sha`):** never return the non-ancestor `c.BaseSHA`. Instead:
   - If `shared = merge-base(head, trunk)` is a single commit and `shared != ""`, return `shared` (for a node starting at `base_sha` with commits atop `base_sha`, `shared` is `base_sha`).
   - Otherwise, compute `mb = merge-base(c.BaseSHA, c.HeadSHA)` and return `mb` when non-empty.
   - If Git cannot resolve ancestry or merge-base, return the error loudly rather than waiving `write_scope`.

**Degenerate inputs:**
- `c.BaseSHA == c.HeadSHA`: returns `c.BaseSHA` immediately (empty diff, no Git calls).
- Separate fork repository (`!sharesRepository`): keeps `c.BaseSHA` unchanged, matching the existing contract.
- Criss-cross / multiple merge bases from `merge-base --all`: when `c.BaseSHA` is an ancestor of `c.HeadSHA`, keeps `c.BaseSHA`; when non-ancestor, falls back to `merge-base(c.BaseSHA, c.HeadSHA)` so the diff base is still an ancestor of `c.HeadSHA`.

### 3.2 Ancestor-safe `settleNodeFormat` and `conflict-answer` settlement (`D-CAW3`)

- **Shared resolution helper for `conflict-answer` base:** A single helper decides the effective base for `conflict-answer` settlement (`settleConflictAnswerMechanical`, `isConflictAnswerNode(d, "check")`, and `settle` owner-question path):
  - Start from `base` (the lane's `settleBase` / `base_sha`).
  - Use `d.DesignContinuationHead` if non-empty and an ancestor of `head`.
  - Otherwise, use `d.BlockConflict.ObjectorHeadSHA` **only** when `d.BlockConflict.TriageVersion == ""`, `!conflictAnswerSkipsObjectorHead(d)`, and `ObjectorHeadSHA` is an ancestor of `head`.
  - Otherwise, keep `base`.
- **`settleNodeFormat` pre-fence and refusal guard:**
  - Before invoking `changeFenceEscapeAt` and before constructing `WorkerSession{HeadSHA: nodeBase, NodeBaseSHA: nodeBase}` on a fence refusal, verify that `nodeBase` is an ancestor of `head`.
  - If `nodeBase` is not an ancestor of `head`, resolve it to the lane's `base` (when `base` is an ancestor of `head`) or `l.nodeBaseOnCandidate(ctx, target, base, head, nodeBase)`. This guarantees that:
    1. `changeFenceEscapeAt` and `nodeChangedPaths` diff only the node's own commits against its true lineage base; and
    2. A genuine `write_scope` refusal persists the true lineage `nodeBase` in `WorkerSession` rather than a sibling `objector_head_sha`.
- **Rejected alternative:** Skipping `write_scope` checks for `conflict-answer@v1` nodes was rejected because `answer` nodes must still be fenced to their declared document/write scope; fixing the base preserves full scope enforcement without false positives.

---

## 4. Verification, invariants, and rollout (`D-CAW4`)

- **Single cohesive slice (`caw1`), landed:** `022152fbed7131633e22c1e553ae1bb26ce340c4` changed `tools/tillr-drain` (`internal/planner/plan.go`, `drain/loop.go`, `drain/workflow.go`, `drain/owner_question.go`, and existing `*_test.go` files) plus the `just pack-sync` mirror in `yolo-packs/tillr/`.
- **Invariants:**
  - Starting `conflict-answer@v1` on `base_sha` records `worker_session.node_base_sha == base_sha`; starting on `objector_head_sha` records `worker_session.node_base_sha == objector_head_sha`.
  - A sibling `BlockConflict.ObjectorHeadSHA` that modified an out-of-scope file never causes `changeFenceEscapeAt`, `settleNodeFormat`, `settleConflictAnswerMechanical`, or `settle` to diff `objector_head_sha..head_sha` or refuse with `boundary-scope-escape`.
  - A real out-of-scope edit committed by the `answer` node itself is still refused with `boundary-scope-escape`, and the persisted `WorkerSession` records the true ancestor `nodeBase`.
  - `TestArchitecture` in `tools/tillr-drain` remains green (no new domain `.go` file in `tools/tillr-drain/drain/`).
- **Regression tests, landed:** `tools/tillr-drain/drain/conflict_answer_stale_objector_test.go` now covers `conflict-answer@v1` `answer` starting on `base_sha` while `BlockConflict.ObjectorHeadSHA` is a sibling child commit touching an out-of-scope file. The tests assert `NodeBaseSHA == base_sha`, no `boundary-scope-escape` refusal for an in-scope answer, clean settlement, and continued refusal for a genuine answer-owned out-of-scope edit.

---

## 5. Decision Ledger

All entries below are **designer's decisions** (synthesized from Flapboard `` and existing `tools/tillr-drain` contracts on 2026-12-08), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-CAW1"></a>`D-CAW1` | **Align `planner.planItems` and `stageDispatches` so `conflict-answer@v1` sets `NodeBaseSHA` / `worker_session.node_base_sha` to the commit actually checked out in the node worktree (`base_sha` when starting from `base_sha` or `TriageVersion != ""`; `objector_head_sha` only when starting from `objector_head_sha`).** | Relying solely on post-staging clamping while leaving `planner.planItems` setting `ObjectorHeadSHA` unconditionally. | Designer (from Flapboard ``), 2026-12-08 | Keeps planner decisions, `drain.started` events, `pieceScopeReturn` handoffs, and staged worktrees consistent on one source of truth. |
| <a id="D-CAW2"></a>`D-CAW2` | **Guard `fenceDiffBase` with an ancestry check (`is-ancestor(c.BaseSHA, c.HeadSHA)`) and fall back to `merge-base(head, trunk)` (or `merge-base(c.BaseSHA, c.HeadSHA)`) when `c.BaseSHA` is a non-ancestor sibling commit.** | Returning `c.BaseSHA` unchanged whenever `c.BaseSHA` is not an ancestor of `merge-base(head, trunk)`. | Designer (from Flapboard ``), 2026-12-08 | Prevents sibling-branch diffs (`objector_head_sha..head_sha`) from attributing the inverse of objector edits to the current node while preserving trunk-advance exclusion for valid ancestors. |
| <a id="D-CAW3"></a>`D-CAW3` | **Guard `settleNodeFormat`, `settleConflictAnswerMechanical`, `validateConflictCheckVerdict`, and the `settle` owner-question path so `nodeBase` / `candBase` / `checkBase` must be an ancestor of `head` and only use `ObjectorHeadSHA` when `TriageVersion == ""`, `!conflictAnswerSkipsObjectorHead(d)`, and it is an ancestor of `head`.** | Disabling `write_scope` enforcement for `conflict-answer@v1` nodes, or blindly persisting `d.NodeBaseSHA` into `WorkerSession` on refusal. | Designer (from Flapboard ``), 2026-12-08 | Preserves full `write_scope` enforcement on the node's own commits, protects in-flight pre-fix sessions, and stops bad `nodeBase` values from propagating across retries. |
| <a id="D-CAW4"></a>`D-CAW4` | **Deliver as one trunk-green slice (`caw1`) inside `tools/tillr-drain` with regression tests and synced `yolo-packs/tillr/` mirror, adding no new domain `.go` file in `tools/tillr-drain/drain/`.** | Splitting planning and settlement guards across two separate commits. | Designer (from Flapboard ``), 2026-12-08 | All touched sites live in one Go module and are verified together by one end-to-end regression test while preserving `TestArchitecture`. |
