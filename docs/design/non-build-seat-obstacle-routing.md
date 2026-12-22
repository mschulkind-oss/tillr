---
title: "Route non-build seat worker obstacles through routeObstacle"
status: accepted
stage: DECIDED
stage-since: 2026-12-09
updated: 2026-12-22
tags:
  - tillr
  - drain
  - obstacles
  - seats
  - design
summary: "Removes the build-only seat restriction from workerContract in tools/tillr-drain/drain/obstacle_route.go so non-build seat workers (such as seat=design, edit, or plan) on regular items (BlockConflict == nil, Backend != \"command\", non-comment item) route complete OBSTACLE: trunk, delivery, and tooling reports through Loop.routeObstacle instead of falling through to Loop.reportedBlock and misrouting into a waiting_on=\"design\" conflict."
depends-on:
  - ../reference/tillr-judge-and-lifecycle.md
vantage:
  status-chip: true
---

# Route non-build seat worker obstacles through `routeObstacle`

**Status:** 2026-12-22. Settled and ready for implementation. Rechecked against `3537bed9b836829a43a22f16795490721fc858ee`: the build-only predicate remains, the routing boundary is otherwise unchanged, and no open question remains. [`D-NBOR1`](#D-NBOR1) through [`D-NBOR3`](#D-NBOR3) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from the filed operator request and existing [`tools/tillr-drain`](../../tools/tillr-drain/) obstacle-routing contracts), not owner rulings; the owner may overturn any of them. The single implementation slice (`nbor1`) lives in [`non-build-seat-obstacle-routing-plan.md`](./non-build-seat-obstacle-routing-plan.md).

> **In short.** `workerContract` in `tools/tillr-drain/drain/obstacle_route.go` currently requires `d.Seat == "" || d.Seat == "build"`, which excludes every non-build seat worker (such as `seat: design`, `edit`, or `plan`) running a regular item (`BlockConflict == nil`) from `Loop.routeObstacle`. When such a worker hits a red trunk and emits `OBSTACLE: trunk`, the settlement paths skip `Loop.routeObstacle`; `Loop.settle` can fall through to `Loop.reportedBlock`, which has no `ObstacleTrunk` handler and raises a `waiting_on: "design"` conflict that dispatches `conflict-answer@v1`. Removing the build-only seat restriction from `workerContract` routes complete footer obstacles and complete stated objections from non-build seats through `Loop.routeObstacle` at both existing consumers (`Loop.settle` and writing-node `Loop.settleNode`), including `trunk`, `delivery`, and `tooling`, while keeping `conflict-answer@v1` (`BlockConflict != nil`), comment items, command nodes, and the consumers' other guards unchanged.

**Why it matters.** Regular items assigned to non-build seats (for example doc-graduation or design items running `single-worker@v1` on `seat: design`) share the same trunk and gate checks as `build`-seat workers. Misrouting their `OBSTACLE: trunk` reports into `waiting_on: "design"` conflicts wastes `conflict-answer@v1` runs that can only bounce back with `NEXT-ACTOR: build`, burns attempts, and trips `drain-item-fifth-attempt` instead of replaying the trunk check and holding the item behind the trunk repair.

**The shape.** Relax `workerContract` in [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) from `req.Backend != "command" && d.BlockConflict == nil && !item.IsCommentItem(req.ItemID) && (d.Seat == "" || d.Seat == "build")` to `req.Backend != "command" && d.BlockConflict == nil && !item.IsCommentItem(req.ItemID)`, update its doc comment, add regression tests in [`tools/tillr-drain/drain/obstacle_route_test.go`](../../tools/tillr-drain/drain/obstacle_route_test.go), and sync the [`yolo-packs/tillr/`](../../yolo-packs/tillr/) mirror via `just pack-sync`.

**Cost.** One predicate simplification and doc comment update in one existing Go file under `tools/tillr-drain/drain/`, targeted regression tests in one existing test file, and a `just pack-sync` mirror update. Zero new Go files in `drain/`, zero changes to `struct Loop`, and zero changes to `tools/tillr-drain/internal/triage/` or `tools/tillr-drain/drain/blocked.go`.

**Start at [Section 2](#2-relaxing-workercontract-and-boundary-invariants-d-nbor1-d-nbor2)** - the exact `workerContract` predicate, why `BlockConflict == nil`, `Backend != "command"`, and `!item.IsCommentItem(req.ItemID)` are the complete boundary, and how non-trunk obstacles and special runs continue to behave.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), the filed request and existing `tools/tillr-drain` obstacle-routing contract settle every behavioral boundary; designer's decisions [`D-NBOR1`](#D-NBOR1)–[`D-NBOR3`](#D-NBOR3) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./non-build-seat-obstacle-routing-plan.md) (`nbor1` implementation slice) and [The judge and the item lifecycle](../reference/tillr-judge-and-lifecycle.md).

**Dependency reconciliation (2026-12-22).** [`D-JL2`](../reference/tillr-judge-and-lifecycle.md#22-when-generic-judging-survives---and-closing-the-mechanical-stamp-hole-d-jl2) changes which actor may retire verification-only criteria; it does not change settlement of an agent run's obstacle. This design therefore does not alter judge selection, claim authority, or verdict recording. “Worker” here means an obstacle-bearing agent run on a regular item (`BlockConflict == nil`, non-command backend, and not a comment item), not an assertion that the stored seat is `build`.

---

## 1. Diagnosis

Rechecked against `3537bed9b836829a43a22f16795490721fc858ee` on 2026-12-22 across [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go), [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), and [`tools/tillr-drain/internal/triage/obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go):

1. **Single-worker blocked endings delegate to `Loop.settle`.** When an item runs `single-worker@v1` (implicit or explicit `d.Workflow.Name == "single-worker"`), `Loop.settleNode` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) returns `(false, nil)` on `blocked` / `trunk-broken` endings so `Loop.settle` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) settles the obstacle.
2. **`workerContract` gates every obstacle settlement consumer to `build` (or empty) seats only.** `Loop.settle` uses the predicate both for a structured `ObjectionFromRecord` before footer settlement and for the footer contract `!offered && workerContract(...) && !recoveredOwnerQuestion && endingNote == ""`. `Loop.settleNode` independently uses it for a structured `ObjectionFromRecord` from an agent node whose effective access is `write`. In all three branches, `workerContract` in [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) currently checks `req.Backend != "command" && d.BlockConflict == nil && !item.IsCommentItem(req.ItemID) && (d.Seat == "" || d.Seat == "build")`. For a regular item on any other seat, the predicate returns `false`, so `Loop.routeObstacle` is skipped in each affected branch. The `settleNode` change is intentionally limited by its existing `effectiveAccess == "write"` guard; no read-only-node route changes.
3. **`Loop.reportedBlock` misroutes `OBSTACLE: trunk` into a design conflict.** With `workerContract == false`, a `Loop.settle` footer or stated objection can reach `Loop.reportedBlock` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go); an affected `Loop.settleNode` stated objection does the same after recording the node outcome. When `d.BlockConflict == nil`, `Loop.reportedBlock` initializes `item.Conflict{ConflictID: "conflict-" + d.RunRequest.RunID, ..., Status: "raised", WaitingOn: "design"}` and handles `ObstacleAccess`, `ObstacleTooling`, `ObstacleOwner`, and `ObstacleDefinition`, but has no `ObstacleTrunk` (or `ObstacleDelivery`) branch. It therefore persists a `waiting_on: "design"` conflict carrying `obstacle_kind: "trunk"` and dispatches `conflict-answer@v1`, which cannot repair trunk checks and bounces back with `NEXT-ACTOR: build`.
4. **`triage.RouteObstacle` is already seat-agnostic.** `triage.RouteObstacle` in [`tools/tillr-drain/internal/triage/obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go) handles `ObstacleDelivery`, `ObstacleTrunk` (base replay, trunk-repair hold, tip-repaired return, decoupled heavy-check handling, and plain-command operator hold), and `ObstacleTooling` without branching on `in.Seat`, and returns `Handled: false` for `ObstacleDefinition`, `ObstacleOwner`, `ObstacleAccess`, and `ObstacleSeat` so those continue to `Loop.reportedBlock`.

---

## 2. Relaxing `workerContract` and boundary invariants (`D-NBOR1`, `D-NBOR2`)

### 2.1 Remove the build-only seat check from `workerContract` (`D-NBOR1`)

Update `workerContract` in [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) to:

```go
// workerContract answers whether a run is a worker's under the obstacle contract
// (obstacle.go): an agent run of an item across any worker seat, not a conflict
// answer, a comment desk, or a command node.
func workerContract(d Decision, req run.Request) bool {
	return req.Backend != "command" && d.BlockConflict == nil && !item.IsCommentItem(req.ItemID)
}
```

**Why these three guards are complete:**
- `req.Backend != "command"` keeps command nodes out of the worker obstacle contract.
- `d.BlockConflict == nil` keeps `conflict-answer@v1` design runs out of `workerContract`, so they continue using their own `NEXT-ACTOR: build` / `NEXT-ACTOR: owner` / `NO-AMENDMENT:` settlement contract.
- `!item.IsCommentItem(req.ItemID)` keeps comment-desk items out of `workerContract`.
- Specialized design/filing runs (`decision.FilingRead`, `decision.SplitCall != nil`, `decision.RewriteCall != nil`, and `decision.RepeatedUnfixed != nil` on the `design` seat) already return early in `Loop.settle` before `workerContract` is evaluated.
- Remove the seat check at the predicate, not at individual callers. This deliberately broadens all three existing uses: the `Loop.settle` footer contract, the `Loop.settle` structured-objection branch, and the `Loop.settleNode` structured-objection branch for writing agent nodes. Each retains its own guards (`!offered`, stale-report checks, access, and report completeness).
- **Rejected alternative:** Adding an `ObstacleTrunk` fallback inside `Loop.reportedBlock` while leaving `workerContract` build-only was rejected because it would duplicate obstacle-routing logic across two settlement paths, skip `workerEndingProblem` validation and `staleBlockedReport` checks for non-build workers, and leave `OBSTACLE: delivery` and `OBSTACLE: tooling` (including working-method lookup) misrouted on non-build seats.

### 2.2 Preserve existing routing for non-loop-handled obstacles (`D-NBOR2`)

Leave `Loop.routeObstacle`, `triage.RouteObstacle`, and `Loop.reportedBlock` unchanged:
- Complete `OBSTACLE: trunk`, `OBSTACLE: delivery`, and `OBSTACLE: tooling` reports from non-build seat workers are handled by `Loop.routeObstacle` (trunk replay / `obstacle-trunk` hold, delivery restage, or tooling working-method/defect hold).
- Complete `OBSTACLE: definition`, `OBSTACLE: owner`, `OBSTACLE: access`, and attempted `OBSTACLE: seat` reports return `Handled: false` from `Loop.routeObstacle` and continue through `Loop.reportedBlock` exactly as they do for `build`-seat workers.
- Incomplete or malformed `RESULT: blocked` reports from non-build seat workers are caught by `workerEndingProblem` in `Loop.settle` and returned to the worker with `ObstacleContract` guidance instead of raising a `waiting_on: "design"` conflict.

---

## 3. Verification, invariants, and rollout (`D-NBOR3`)

- **Single cohesive slice (`nbor1`):** Edit [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go), add regression tests in [`tools/tillr-drain/drain/obstacle_route_test.go`](../../tools/tillr-drain/drain/obstacle_route_test.go), run `just format` and `just pack-sync`, and commit the synced [`yolo-packs/tillr/`](../../yolo-packs/tillr/) mirror in the same commit.
- **Architecture guard:** `tools/tillr-drain` enforces `TestArchitecture` (no new domain `.go` file in `drain/`, `*_bridge.go` / `*_aliases.go` restrictions, and `struct Loop` ceilings). Because `nbor1` edits only existing `obstacle_route.go` and `obstacle_route_test.go` without adding fields or files, `go -C tools/tillr-drain test . -run '^TestArchitecture$'` passes unchanged.
- **Regression coverage in `tools/tillr-drain/drain/obstacle_route_test.go`:**
  1. A non-build-seat `single-worker@v1` footer report (`RESULT: blocked` / `OBSTACLE: trunk`) with a confirmed red check on base replays the check via the `Loop.settle` footer branch, holds the item behind the trunk repair (`ActionHold` / `ReasonObstacleTrunk` or `ReasonTrunkBroken`), raises **zero** `waiting_on: "design"` conflicts in the store, and does **not** plan/dispatch `conflict-answer@v1`.
  2. A non-build-seat regular-item `Loop.settle` record carrying a complete structured `ObjectionFromRecord` for `trunk` follows the same `routeObstacle` hold/replay outcome rather than `reportedBlock`; this specifically covers the separate objection branch before footer settlement.
  3. A non-build-seat regular-item `Loop.settleNode` record for a writing agent node carrying a complete structured `ObjectionFromRecord` for `trunk` is handled as a blocked node through `routeObstacle`, including the node outcome and hold/replay effects, rather than being sent to `reportedBlock`. Read-only nodes remain outside this branch.
  4. Additional non-build seats (e.g. `edit`, `plan`) with `BlockConflict == nil` satisfy `workerContract` (and route `OBSTACLE: trunk` through `routeObstacle`), while `BlockConflict != nil`, `Backend == "command"`, and comment items (`item.IsCommentItem`) still return `false` from `workerContract`.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed operator request and existing `tools/tillr-drain` obstacle-routing contracts on 2026-12-09), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-NBOR1"></a>`D-NBOR1` | **Remove `&& (d.Seat == "" || d.Seat == "build")` from `workerContract` in [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go), keeping `req.Backend != "command" && d.BlockConflict == nil && !item.IsCommentItem(req.ItemID)`. The resulting seat-agnostic predicate applies at every existing consumer: `Loop.settle` footer settlement, its separate structured-objection branch, and `Loop.settleNode`'s structured-objection branch for writing agent nodes.** | Adding an `ObstacleTrunk` branch inside `Loop.reportedBlock` while keeping `workerContract` build-only. | Designer (from filed operator request), 2026-12-09; objection-path scope settled 2026-12-22 | Unifies all regular-item worker seats onto the single obstacle contract (`workerEndingProblem`, `staleBlockedReport`, and `Loop.routeObstacle`) for `trunk`, `delivery`, and `tooling` obstacles across both settlement functions, without duplicating routing logic. |
| <a id="D-NBOR2"></a>`D-NBOR2` | **Keep `Loop.routeObstacle`, `triage.RouteObstacle`, and `Loop.reportedBlock` unchanged; rely on `routeObstacle` returning `Handled: false` for `definition`, `owner`, `access`, and `seat` obstacles.** | Adding seat-specific branches inside `triage.RouteObstacle` or `Loop.reportedBlock`. | Designer (from filed operator request), 2026-12-09 | `triage.RouteObstacle` is already seat-agnostic, and `BlockConflict != nil`, `FilingRead`, `SplitCall`, `RewriteCall`, and `RepeatedUnfixed` already bypass `workerContract`. |
| <a id="D-NBOR3"></a>`D-NBOR3` | **Deliver as one trunk-green slice (`nbor1`) updating `tools/tillr-drain/drain/obstacle_route.go`, adding regression tests in `tools/tillr-drain/drain/obstacle_route_test.go`, and syncing `yolo-packs/tillr/` with `just pack-sync`.** | Splitting the predicate change and tests across commits or adding a new file under `drain/` (which would violate `TestArchitecture`). | Designer (from filed operator request), 2026-12-09 | Keeps the fix, regression test, and pack mirror atomic while respecting `TestArchitecture`. |
