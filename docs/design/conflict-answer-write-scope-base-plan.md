---
title: "Prevent conflict-answer write_scope from diffing a sibling objector head - implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-22
planning-actions: none
depends-on:
  - conflict-answer-write-scope-base.md
summary: "Built on main in 022152fbed7131633e22c1e553ae1bb26ce340c4: caw1 aligned conflict-answer@v1 NodeBaseSHA with the checked-out worktree commit, guarded post-node diffing and settlement against non-ancestor bases, and added regression tests in tools/tillr-drain. Zero build tasks remain."
---

# Prevent `conflict-answer` `write_scope` from diffing a sibling objector head - implementation plan

**Design:** [`conflict-answer-write-scope-base.md`](./conflict-answer-write-scope-base.md)
**Tree surveyed at:** `083b3e65ef80` (2026-12-08)

**Built at:** `022152fbed7131633e22c1e553ae1bb26ce340c4` (2026-12-15)

**Tree re-verified at:** `3537bed9b836829a43a22f16795490721fc858ee` (2026-12-22)

All decisions ([`D-CAW1`](./conflict-answer-write-scope-base.md#D-CAW1)–[`D-CAW4`](./conflict-answer-write-scope-base.md#D-CAW4)) are designer's decisions (synthesized from Flapboard `` and existing `tools/tillr-drain` contracts), which the owner may overturn. The single `caw1` slice has landed; this plan is at `stage: BUILT` with zero remaining build work.

## Ground truth from the original survey (`083b3e65ef80`)

- **`tools/tillr-drain/internal/planner/plan.go` (`planner.planItems`):** assigns `decision.NodeBaseSHA = decision.BlockConflict.ObjectorHeadSHA` for `conflictWorkflow` without checking `decision.BlockConflict.TriageVersion == ""`, and unconditionally propagates `decision.Returned.WorkerSession.HeadSHA` into `decision.NodeBaseSHA` on `pieceScopeReturn`.
- **`tools/tillr-drain/drain/loop.go` (`stageDispatches`, `fenceDiffBase`, `settle`):**
  - `stageDispatches` sets `spec.KeptHeadSHA = decision.BlockConflict.ObjectorHeadSHA` only when `decision.BlockConflict.TriageVersion == "" && decision.BlockConflict.ObjectorHeadSHA != "" && !conflictAnswerSkipsObjectorHead(decision)`, then calls `l.nodeBaseOnCandidate(...)`.
  - `fenceDiffBase` advances `c.BaseSHA` to `shared = merge-base(head, trunk)` only when `c.BaseSHA` is an ancestor of `shared`; when `c.BaseSHA` is a non-ancestor sibling commit (such as `objector_head_sha`), it returns `c.BaseSHA` unchanged.
  - `settle` (`DesignNextOwner` branch) sets `nodeBase = decision.BlockConflict.ObjectorHeadSHA` without checking `TriageVersion == ""` or ancestry against `headSHA`.
- **`tools/tillr-drain/drain/workflow.go` (`settleNodeFormat`, `settleConflictAnswerMechanical`):**
  - `settleNodeFormat` passes `BaseSHA: nodeBase` (`d.NodeBaseSHA`) directly to `changeFenceEscapeAt` and persists `WorkerSession{HeadSHA: nodeBase, NodeBaseSHA: nodeBase}` on fence refusal without checking whether `nodeBase` is an ancestor of `head`.
  - `settleConflictAnswerMechanical` and the `isConflictAnswerNode(d, "check")` `validateConflictCheckVerdict` call assign `ObjectorHeadSHA` directly without checking `TriageVersion == ""` or ancestry against `head`.
- **`tools/tillr-drain/internal/lanepool/preserved.go` (`ContainsCommit`, `NodeBaseOnCandidate`):** already provide Git ancestry helpers (`ContainsCommit` wraps `git merge-base --is-ancestor`).

## Map and traps

- **`tools/tillr-drain` architecture rules (`TestArchitecture`):** Do **not** add any new domain `.go` file in `tools/tillr-drain/drain/`. Put helper functions in existing files (`drain/loop.go`, `drain/workflow.go`, or `drain/blocked.go`) or in an `internal/<pkg>` package, keep `*_bridge.go` / `*_aliases.go` within their 10-line wrapper limit, and keep `struct Loop` under its field and mutex ceilings. Run `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`.
- **Do not weaken `write_scope` enforcement:** When `nodeBase` is a non-ancestor sibling commit, resolve the diff base to the true ancestor base (`base_sha` / `merge-base(head, trunk)` / `merge-base(base, head)`) so the node's own commits are still checked against `write_scope`; never skip `changeFenceEscapeAt`.
- **Keep `objector_head_sha` behavior intact when starting on `objector_head_sha`:** When `TriageVersion == ""` and `!conflictAnswerSkipsObjectorHead(d)` and the worktree genuinely starts on `objector_head_sha`, `NodeBaseSHA` must remain `objector_head_sha` so the objector's own prior commits are not re-blamed on the `answer` node.
- **Formatting and pack mirror:** Because this slice modifies `tools/tillr-drain`, run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Landed result

`caw1` landed in `022152fbed7131633e22c1e553ae1bb26ce340c4`. It updated `planner.planItems`, `stageDispatches`, `fenceDiffBase`, the `settle` owner-question path, `settleNodeFormat`, `settleConflictAnswerMechanical`, and conflict-check base selection. Regression coverage in `tools/tillr-drain/drain/conflict_answer_stale_objector_test.go` proves that a sibling objector commit cannot cause an in-scope answer to escape its fence, while a genuine answer-owned out-of-scope edit is still refused. The pack mirror was synced in the same commit.

## Tasks

None - `caw1` has landed and all planned criteria are met. Zero build work remains.
