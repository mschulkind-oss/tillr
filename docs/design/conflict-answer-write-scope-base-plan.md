---
title: "Prevent conflict-answer write_scope from diffing a sibling objector head — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-08
planning-actions: none
depends-on:
  - conflict-answer-write-scope-base.md
summary: "Surveyed at commit 083b3e65ef80: one trunk-green build slice (caw1) aligning conflict-answer@v1 NodeBaseSHA with the checked-out worktree commit in planner.planItems and stageDispatches, guarding fenceDiffBase, settleNodeFormat, settleConflictAnswerMechanical, and settle against non-ancestor bases, and adding regression tests in tools/tillr-drain, with zero open-question waits."
---

# Prevent `conflict-answer` `write_scope` from diffing a sibling objector head — implementation plan

**Design:** [`conflict-answer-write-scope-base.md`](./conflict-answer-write-scope-base.md)
**Tree surveyed at:** `083b3e65ef80` (2026-12-08)

All decisions ([`D-CAW1`](./conflict-answer-write-scope-base.md#D-CAW1)–[`D-CAW4`](./conflict-answer-write-scope-base.md#D-CAW4)) are designer's decisions (synthesized from Flapboard `TILLR-21` and existing `tools/tillr-drain` contracts), which the owner may overturn. The task waits on zero open questions.

## Ground truth on HEAD (`083b3e65ef80`)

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

## Tasks

### Task caw1: Bind `conflict-answer@v1` `NodeBaseSHA` to checked-out commit and guard post-node `write_scope` diffing and settlement

Update `planner.planItems` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) and `stageDispatches` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) so `conflict-answer@v1` sets `Decision.NodeBaseSHA` / `worker_session.node_base_sha` to the commit actually checked out in the node worktree (`base_sha` when starting from `base_sha` or when `TriageVersion != ""`, `objector_head_sha` only when starting from `objector_head_sha`), and does not propagate a stale sibling `ObjectorHeadSHA` through `pieceScopeReturn` ([Section 2](./conflict-answer-write-scope-base.md#2-node-base-truth-at-planning-and-staging-d-caw1), [`D-CAW1`](./conflict-answer-write-scope-base.md#D-CAW1)). Guard `fenceDiffBase` and the `settle` owner-question path in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) plus `settleNodeFormat`, `settleConflictAnswerMechanical`, and the `check`-node `checkBase` selection in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) so a non-ancestor `nodeBase` (such as a sibling `objector_head_sha`) can never trigger false `boundary-scope-escape` refusals or poison a returned `WorkerSession` ([Section 3](./conflict-answer-write-scope-base.md#3-guarding-post-node-write_scope-diffing-and-settlement-d-caw2-d-caw3), [`D-CAW2`](./conflict-answer-write-scope-base.md#D-CAW2), [`D-CAW3`](./conflict-answer-write-scope-base.md#D-CAW3)). Add regression tests in `tools/tillr-drain/drain/` (and planner unit coverage in `tools/tillr-drain/internal/planner/` if appropriate) covering a `conflict-answer@v1` `answer` node starting on `base_sha` with a sibling `BlockConflict.ObjectorHeadSHA` touching an out-of-scope file ([Section 4](./conflict-answer-write-scope-base.md#4-verification-invariants-and-rollout-d-caw4), [`D-CAW4`](./conflict-answer-write-scope-base.md#D-CAW4)). Preserve `TestArchitecture`, and run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain -run 'TestConflictAnswer.*|TestFenceDiffBase.*' && go -C tools/tillr-drain test -timeout 60s ./internal/planner -run 'Test.*Conflict.*' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `conflict-answer@v1` sets `Decision.NodeBaseSHA` and `worker_session.node_base_sha` to the commit actually checked out in the node worktree (`base_sha` when starting from `base_sha` or `TriageVersion != ""`; `objector_head_sha` only when starting from `objector_head_sha`), and does not carry a sibling `objector_head_sha` across `pieceScopeReturn`.
  - **c2:** `fenceDiffBase`, `settleNodeFormat`, `settleConflictAnswerMechanical`, `validateConflictCheckVerdict` (`checkBase`), and the `settle` owner-question path verify ancestry against `head` so a non-ancestor `nodeBase` (such as a sibling `objector_head_sha`) never causes a sibling diff or false `boundary-scope-escape` refusal and never persists a non-ancestor `nodeBase` into `WorkerSession`, while genuine out-of-scope edits by the node are still refused.
  - **c3:** Regression tests in `tools/tillr-drain/drain/` cover a `conflict-answer@v1` `answer` node starting on `base_sha` while `BlockConflict.ObjectorHeadSHA` is a sibling child commit touching an out-of-scope file, asserting `NodeBaseSHA == base_sha` and no `boundary-scope-escape` refusal; targeted tests, `TestArchitecture`, `just format`, and `just pack-sync` pass.
