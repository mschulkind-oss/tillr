---
title: "Prevent premature lane release and unpinned sibling drops in parallel writer settlement"
status: accepted
stage: DECIDED
stage-since: 2026-12-08
updated: 2026-12-22
tags:
  - tillr
  - drain
  - workflows
  - concurrency
  - design
summary: "Fixes three compounding concurrency defects in parallel write-piece settlement (settleParallelWriters, settleNodeFormat, and runJoinStage) that caused premature lane release, duplicate node-advanced events, lane-run-children-live races, and silent partial landings under concurrent scenario load."
depends-on:
  - tillr-graph-is-the-path.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Prevent premature lane release and unpinned sibling drops in parallel writer settlement

**Status:** 2026-12-22. Decided and revalidated; implementation has not started. Source inspection at `91e69daa9f8993ab85c4a6c8056c3f832db6d0e8` still exhibits all three defects. The later [operating rulings](../reference/operating-rulings.md) and the [item-graph join contract](./tillr-graph-is-the-path.md#38-concurrent-writers-checkouts-and-the-join) agree with this design: settlement must expose a passed sibling only after its durable pin exists, join must consume every incoming writer, and no silent fallback is permitted. No dependency change requires a new open question or changes the implementation scope. [`D-PWS1`](#D-PWS1) through [`D-PWS4`](#D-PWS4) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from the filed investigation request and code inspection), not owner rulings; the owner may overturn any of them. The single implementation task `pws1` lives in [`parallel-writer-settlement-ordering-plan.md`](./parallel-writer-settlement-ordering-plan.md).

> **In short.** `settleParallelWriters` iterates over `ParallelNodes(d)`, which clears `.Parallel` on every element, turning `settleNodeFormat`'s group guard into dead code. As a result, settling the first parallel writer prematurely releases the lane and wakes the scheduler before the second writer is pinned, while `runJoinStage` silently drops any sibling whose `NodePinRef` is missing - letting an incomplete commit pass verification and land.

**Why it matters.** Under concurrent scenario execution, `TestScenarioPieces/claude` failed with `main:pkg/b/b.go does not contain "new-b"` immediately after logging `lane item-scen-01 is out of rotation (lane-run-children-live)` and `declined dispatch of item-scen-01 on item-scen-01: item or lane state changed since planning`. Because `pkg/b/b.go` and `pkg/b/b_test.go` both remained at `"old-b"`, `go test ./...` and `verify` passed on the incomplete tree and the lander merged a partial change onto `main`. Any real multi-piece `build-pieces@v1` item under load can silently lose a writer piece the same way.

**The shape.** Make `settleParallelWriters` the sole owner of group-level transition (`markExamined` / `advanceNode` / `finishWorkflow`) via an explicit group-settlement parameter rather than `len(d.Parallel) > 0`; write `NodePinRef` before committing `node_runs.outcome = 'passed'` (including for zero-change parallel writers); and make `runJoinStage` fail loudly when a non-skipped incoming write sibling has no resolvable `NodePinRef`.

**Cost.** Zero schema changes, zero new binaries, and zero new config knobs. Any test or caller that invokes `runJoinStage` directly without pinning an incoming write sibling will now receive an explicit error instead of a silent fast-forward.

**Start at [Section 2](#2-settlement-ordering-and-join-invariants)** - the three invariants and the exact state-transition boundary.

**Needs your ruling:** None. All four decisions are pure concurrency-correctness invariants under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and standing no-silent-fallback rules; designer's decisions [`D-PWS1`](#D-PWS1)–[`D-PWS4`](#D-PWS4) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./parallel-writer-settlement-ordering-plan.md) (`pws1` implementation slice) and [The item graph is the whole path](./tillr-graph-is-the-path.md) (workflow graph execution and settlement model).

---

## 1. Diagnosis

Originally diagnosed on 2026-12-08 and revalidated by source inspection at `91e69daa9f8993ab85c4a6c8056c3f832db6d0e8` on 2026-12-22 across [`tools/tillr-drain/internal/planner/types.go`](../../tools/tillr-drain/internal/planner/types.go), [`tools/tillr-drain/drain/parallel.go`](../../tools/tillr-drain/drain/parallel.go), [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), and [`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go):

1. **Dead group-settlement guard causes premature `markExamined` and duplicate `advanceNode`.**
   - `ParallelNodes(d)` in [`tools/tillr-drain/internal/planner/types.go`](../../tools/tillr-drain/internal/planner/types.go) copies `primary := d`, sets `primary.Parallel = nil`, and returns `append([]Decision{primary}, d.Parallel...)`. Every element therefore has `len(node.Parallel) == 0`.
   - `settleParallelWriters` in [`tools/tillr-drain/drain/parallel.go`](../../tools/tillr-drain/drain/parallel.go) loops over `nodes := parallelNodes(d)` and calls `l.settleNode(ctx, node, ...)` for each member.
   - Inside `settleNodeFormat` (and `settleSkippedNode`) in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), the guard `if isParallelWriterDecision(d) && len(d.Parallel) > 0 { return true, nil }` is always false because `ParallelNodes` cleared `.Parallel`.
   - For `nodes[0]` (`work/piece-piece-a`), `nextWorkflowNode` returns `-1` because `nodes[1]` (`work/piece-piece-b`) is still `running` in `node_runs`. Execution falls into `if isParallelWriterDecision(d) { return true, l.markExamined(ctx, d) }`, which immediately calls `ensureRunReleased`, writes `drain.examined` for the primary run ID, releases the lane lease in `lanes`, and calls `signalPassWake()`.
   - Because the lane is now unleased while the parallel group's processes are still winding down, the woken main pass loop's `RecheckLaneChildren` observes a lingering process in the lane and logs `lane item-scen-01 is out of rotation (lane-run-children-live)`.
   - For `nodes[1]` (`work/piece-piece-b`), `nextWorkflowNode` now sees both pieces `passed` and returns `work/join`, so `settleNodeFormat` calls `l.advanceNode(ctx, nodes[1], ...)` once, and `settleParallelWriters` calls `l.advanceNode(ctx, d, ...)` a second time after the loop - mutating pending history mid-claim and triggering `declined dispatch of item-scen-01 on item-scen-01: item or lane state changed since planning`.

2. **Visibility inversion: `node_runs.outcome = 'passed'` is committed before `pinNodeCommit`.**
   - In `settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)), `acceptNodeSettlementWithExtras` updates `node_runs SET outcome='passed'` ([`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go)) *before* `pinNodeCommit` writes `refs/tillr/item-nodes/<item>/<node>`.
   - Once `nodes[0]` prematurely released the lane and woke the pass loop, any pass scheduled between `acceptNodeSettlementWithExtras` and `pinNodeCommit` for `nodes[1]` observes both pieces `passed` in SQLite and can dispatch `work/join` before `nodes[1]`'s `NodePinRef` exists in Git.
   - In addition, `pinNodeCommit` is currently skipped when `head == nodeBase`, so `runJoinStage` cannot distinguish a legitimate zero-change parallel writer from an unpinned writer.

3. **Silent sibling drop in `runJoinStage`.**
   - In `runJoinStage` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)), resolving each incoming write sibling's `NodePinRef` executes `rev-parse --verify <pinRef>^{commit}` and silently `continue`s on `pErr != nil`.
   - When `work/piece-piece-b`'s pin is missing, `len(changed) == 1` (`[work/piece-piece-a]`), so `runJoinStage` fast-forwards the primary worktree to `piece-a` alone, invokes `cleanupParallelNodeCheckouts` (deleting `nodes/piece-b/`), and emits `RESULT: done`.
   - In `planned-build-pieces`, `pkg/b/b.go` and `pkg/b/b_test.go` both stay at `"old-b"`, so `go test ./b` and `verify` pass, the gate passes, and the incomplete commit lands on `main`.

---

## 2. Settlement ordering and join invariants

### 2.1 Single owner for parallel-writer group transitions (`D-PWS1`)

- Separate per-node settlement from group-level transition by passing an explicit `inParallelGroup bool` flag (or calling a dedicated member-settlement helper) from `settleParallelWriters` into `settleNodeFormat` and `settleSkippedNode`.
- When `inParallelGroup` is `true`, `settleNodeFormat` and `settleSkippedNode` MUST NOT call `markExamined`, `advanceNode`, or `finishWorkflow`. They settle the individual node (validation, refusal handling, pinning, and `node_runs` outcome) and return control to `settleParallelWriters`.
- `settleParallelWriters` is the **sole writer** of group-level transition after the `for i, node := range nodes` loop finishes:
  - If any member returned an error, return that error without releasing the group prematurely.
  - If any member's `node_runs.outcome` is not `"passed"`, call `markExamined(ctx, d)` once.
  - If all members are `"passed"` and `nextWorkflowNode(ctx, d) >= 0`, call `advanceNode(ctx, d, work.BaseSHA, ...)` once.
  - Otherwise, call `finishWorkflow(ctx, d, recs[0], work.BaseSHA, head, result)` once.
- When a concurrent-writer stage runs standalone (not inside `settleParallelWriters`, for example when lane capacity limits dispatch to one writer at a time), `inParallelGroup` is `false` and the existing single-node `markExamined` / `advanceNode` path remains active.
- **Rejected alternative:** Leaving `.Parallel` populated on elements returned by `ParallelNodes(d)` so `len(d.Parallel) > 0` would stay true. Rejected because `ParallelNodes(d)` is shared across staging, claiming, and reconciliation callers that treat each returned `Decision` as a single node without recursive `.Parallel` slices; repopulating `.Parallel` would re-couple `Decision` shape to settlement ownership and risk recursive fanout bugs in other callers.

### 2.2 Durable Git pin before `node_runs.outcome = 'passed'` (`D-PWS2`)

- In `settleNodeFormat`, for non-landing write stages that pass boundary, fence, format, and output validation:
  - Pin the commit in Git **before** `acceptNodeSettlementWithExtras` commits `node_runs.outcome = 'passed'` to SQLite.
  - For parallel writers (`isParallelWriterDecision(d)`), always call `pinNodeCommit(ctx, d.LaneID, d.ItemID, stage.ID, rec.RunID, head)` whenever `head != ""` - including when `head == nodeBase` - so that every `passed` parallel writer has a resolvable `NodePinRef` in Git.
  - For non-parallel writers, preserve the existing `head != nodeBase` guard on `pinLane`.
- Concurrency and crash invariant: no reader (whether the main pass loop, `runJoinStage`, or a restarted supervisor) can ever observe `node_runs.outcome = 'passed'` for a parallel write piece without its `NodePinRef` already existing in Git.
- **Rejected alternative:** Holding the SQLite write transaction open while shelling out to `git update-ref`, or leaving zero-change parallel writers unpinned (`head == nodeBase`) and inferring no-op status from `node_runs`. Rejected because holding SQLite's single writer lock across a Git subprocess stalls concurrent store writers across all lanes, and leaving zero-change writers unpinned makes a legitimate no-op indistinguishable from a missing pin during `runJoinStage`.

### 2.3 Fail loudly on missing sibling pins in `runJoinStage` (`D-PWS3`)

- In `runJoinStage`, read the `node_runs` outcomes for `(d.ItemID, d.Attempt)` before resolving sibling pins.
- For each incoming write sibling `s`:
  - If `s`'s recorded outcome is `"skipped"` or `"handled-fail"`, skip `s` cleanly without requiring a pin.
  - Otherwise, resolve `nodePinRef(d.ItemID, s.ID) + "^{commit}"`.
  - If `rev-parse --verify` fails (`pErr != nil`), return a descriptive error naming `d.ItemID`, `joinStage.ID`, `s.ID`, and `pinRef` **before** modifying `primaryWT`, updating the item pin, or calling `cleanupParallelNodeCheckouts`.
  - If `headSHA == base`, treat `s` as a legitimate zero-change writer and exclude it from `changed`.
- Forbidden behavior: `runJoinStage` must never silently skip an incoming non-skipped write sibling whose `NodePinRef` is missing, and must never delete sibling worktrees after a pin-resolution error.
- **Rejected alternative:** Falling back to reading the sibling's worktree `HEAD` directly when `NodePinRef` is missing, or continuing to ignore `pErr != nil`. Rejected because falling back to an unpinned worktree violates the standing no-silent-fallback rule and can merge an unvalidated or partially written checkout, while skipping missing pins silently drops a writer piece and lands partial work.

### 2.4 Regression coverage and architecture compliance (`D-PWS4`)

- Add deterministic tests in [`tools/tillr-drain/drain/parallel_writers_test.go`](../../tools/tillr-drain/drain/parallel_writers_test.go) exercising:
  1. `settleParallelWriters` settling a two-writer parallel group: asserts zero `drain.examined` and zero `drain.lane-released` events during settlement, exactly one `drain.node-advanced` event targeting `work/join`, both `node_runs` rows `'passed'`, and both `NodePinRef`s resolving to their respective commits.
  2. Pin-before-`passed` and zero-change parallel writer pinning: asserts a parallel writer with `head == nodeBase` still writes `NodePinRef` pointing to `nodeBase`, and `runJoinStage` skips it cleanly while merging the changed sibling.
  3. `runJoinStage` fail-loudly on missing `NodePinRef`: asserts `runJoinStage` returns an error, leaves `primaryWT` at `base`, and does not delete sibling worktrees when an incoming write sibling's pin is absent.
- Existing `tools/tillr-drain` architecture rules (`TestArchitecture`), formatting (`just format`), and pack-mirror synchronization (`just pack-sync`) apply unchanged; no new domain `.go` file is added to `tools/tillr-drain/drain/`.
- **Rejected alternative:** Relying only on repeated `TestScenarioPieces/claude` scenario runs without deterministic unit tests, or adding a new `parallel_settlement.go` file under `tools/tillr-drain/drain/`. Rejected because scenario runs are non-deterministic and too slow to lock exact event counts (`drain.examined`, `drain.lane-released`, `drain.node-advanced`), and adding a new domain `.go` file in `drain/` violates `TestArchitecture`.

---

## 3. State ownership, invariants, and verification

- **One writer for group transitions:** `settleParallelWriters` is the sole writer of `drain.examined`, `drain.lane-released`, and `drain.node-advanced` for a parallel writer group.
- **Ordering invariant:** `pinNodeCommit` (Git ref update) happens-before `acceptNodeSettlementWithExtras` (`UPDATE node_runs SET outcome='passed'`), which happens-before `advanceNode` (`drain.node-advanced` for `work/join`), which happens-before `runJoinStage` reads `NodePinRef`.
- **Observable outcome:** Under concurrent scenario load, `TestScenarioPieces/claude` completes with zero premature `lane-run-children-live` / `item or lane state changed since planning` races from parallel-writer settlement and lands both `pkg/a/a.go` (`"new-a"`) and `pkg/b/b.go` (`"new-b"`) on `main`.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed investigation request and 2026-12-08 code inspection, then revalidated at `91e69daa9f8993ab85c4a6c8056c3f832db6d0e8` on 2026-12-22), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-PWS1"></a>`D-PWS1` | **Pass an explicit `inParallelGroup` flag from `settleParallelWriters` so member settlement never calls `markExamined`, `advanceNode`, or `finishWorkflow`.** Replace the dead `len(d.Parallel) > 0` check in `settleNodeFormat` and `settleSkippedNode`. | Leaving `.Parallel` populated on elements returned by `ParallelNodes(d)` so `len(d.Parallel) > 0` stays true (breaks callers expecting single-node elements without recursive `.Parallel` slices). | Designer (from filed request), 2026-12-08 | `ParallelNodes(d)` strips `.Parallel` from every element, causing `nodes[0]` to prematurely release the lane mid-settlement and `nodes[1]` + `settleParallelWriters` to emit duplicate `drain.node-advanced` events. |
| <a id="D-PWS2"></a>`D-PWS2` | **Write `NodePinRef` before committing `node_runs.outcome = 'passed'`, and pin unchanged parallel writers at `nodeBase`.** Ensure Git pin durability precedes SQLite `passed` visibility for every parallel writer. | Holding the SQLite write lock across `git update-ref` (stalls concurrent lanes), or leaving `head == nodeBase` unpinned (makes a zero-change writer indistinguishable from a missing pin). | Designer (from filed request), 2026-12-08 | Eliminates the SQLite-vs-Git visibility race and lets `runJoinStage` distinguish a zero-change writer (`headSHA == base`) from a missing pin (`pErr != nil`). |
| <a id="D-PWS3"></a>`D-PWS3` | **Fail loudly in `runJoinStage` when a non-skipped incoming write sibling has no resolvable `NodePinRef`.** Return an error without mutating `primaryWT` or deleting sibling checkouts. | Falling back to the sibling worktree's unpinned `HEAD` (violates no-silent-fallback and risks merging unvalidated state), or continuing to skip missing pins (silently drops a piece). | Designer (from filed request), 2026-12-08 | Prevents silent partial landings where a missing sibling pin is mistaken for a zero-change writer and its worktree is deleted. |
| <a id="D-PWS4"></a>`D-PWS4` | **Lock all three invariants with deterministic tests in `tools/tillr-drain/drain/parallel_writers_test.go` and verify `TestScenarioPieces/claude`.** Keep changes within existing files to satisfy `TestArchitecture`, and run `just format` and `just pack-sync`. | Relying only on `TestScenarioPieces/claude` (non-deterministic, cannot lock exact event counts), or adding a new domain `.go` file in `tools/tillr-drain/drain/` (violates `TestArchitecture`). | Designer (from filed request), 2026-12-08 | Repository rule: every changed behavior carries a regression test in the same commit, and `tools/tillr-drain` changes must preserve `TestArchitecture` and pack-mirror parity. |
