---
title: "Route non-build seat worker obstacles through routeObstacle - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - non-build-seat-obstacle-routing.md
summary: "Rechecked at commit 3537bed9b836829a43a22f16795490721fc858ee: one trunk-green build slice (nbor1) relaxing workerContract in tools/tillr-drain/drain/obstacle_route.go to cover non-build seat workers, adding regression tests in tools/tillr-drain/drain/obstacle_route_test.go, and syncing yolo-packs/tillr/, with zero open-question waits."
---

# Route non-build seat worker obstacles through `routeObstacle` - implementation plan

**Design:** [`non-build-seat-obstacle-routing.md`](./non-build-seat-obstacle-routing.md)
**Tree surveyed at:** `3537bed9b836829a43a22f16795490721fc858ee` (2026-12-22)

All decisions ([`D-NBOR1`](./non-build-seat-obstacle-routing.md#D-NBOR1)–[`D-NBOR3`](./non-build-seat-obstacle-routing.md#D-NBOR3)) are designer's decisions (synthesized from the filed operator request and existing `tools/tillr-drain` obstacle-routing contracts), which the owner may overturn. Task `nbor1` waits on zero open questions.

## Ground truth on HEAD (`3537bed9b836829a43a22f16795490721fc858ee`)

- **`tools/tillr-drain/drain/obstacle_route.go` (`workerContract`)** currently returns `req.Backend != "command" && d.BlockConflict == nil && !item.IsCommentItem(req.ItemID) && (d.Seat == "" || d.Seat == "build")`.
- **`tools/tillr-drain/drain/loop.go` (`Loop.settle`) and `tools/tillr-drain/drain/workflow.go` (`Loop.settleNode`)** are the settlement consumers of `workerContract`. `Loop.settle` uses it in two distinct branches: a structured `ObjectionFromRecord` branch before footer settlement, and `contract := !offered && workerContract(decision, request) && !recoveredOwnerQuestion && endingNote == ""` for single-worker `blocked` / `trunk-broken` footers. `Loop.settleNode` uses it in a third branch for complete structured objections from writing workflow agent nodes. Removing the seat restriction intentionally broadens all three branches; the existing `!offered`, stale-report, access, completeness, and special-run guards remain.
- **`tools/tillr-drain/drain/workflow.go` (`Loop.settleNode`)** returns `(false, nil)` for `single-worker` / implicit workflow `blocked` and `trunk-broken` endings so `Loop.settle` handles obstacle routing.
- **`tools/tillr-drain/drain/blocked.go` (`Loop.reportedBlock`)** handles `ObstacleAccess`, `ObstacleTooling`, `ObstacleOwner`, and `ObstacleDefinition` when `d.BlockConflict == nil`, but has no `ObstacleTrunk` handler and falls through to saving a `waiting_on: "design"` conflict.
- **`tools/tillr-drain/drain/obstacle_route_test.go`** provides `obstacleFixture`, `obstacleSteps`, `settleReport`, `planFor`, and `conflictOf` helpers for testing `Loop.settle` obstacle routing end-to-end.

## Map and traps

- **`TestArchitecture` standing rules for `tools/tillr-drain`:** Do not add any new domain `.go` file in `tools/tillr-drain/drain/` (new code belongs in `internal/<pkg>`), keep `*_bridge.go` and `*_aliases.go` strictly to type aliases, re-exports, and forwarding wrappers of at most 10 lines, and do not raise `struct Loop` field or mutex ceilings. Edit only existing `obstacle_route.go` and `obstacle_route_test.go`, and verify with `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`.
- **Keep `BlockConflict != nil`, `Backend == "command"`, and comment items excluded:** Do not drop `req.Backend != "command"`, `d.BlockConflict == nil`, or `!item.IsCommentItem(req.ItemID)` from `workerContract`, or `conflict-answer@v1` design runs will be misclassified under the worker obstacle contract.
- **Keep `triage.RouteObstacle` and `Loop.reportedBlock` unchanged:** `triage.RouteObstacle` is already seat-agnostic, and `D-NBOR2` keeps `definition`, `owner`, `access`, and `seat` obstacles flowing to `Loop.reportedBlock` via `Handled: false`.
- **Formatting and pack mirror:** Because this slice modifies files under `tools/tillr-drain/`, run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr/`](../../yolo-packs/tillr/) mirror in the same commit, and verify with `go run -C tools/tillr ./cmd/pack-sync-check`.

## Tasks

### Task nbor1: Relax `workerContract` for non-build seat workers and add regression tests

Remove `&& (d.Seat == "" || d.Seat == "build")` from `workerContract` in [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) and update its doc comment ([Section 2](./non-build-seat-obstacle-routing.md#2-relaxing-workercontract-and-boundary-invariants-d-nbor1-d-nbor2), [`D-NBOR1`](./non-build-seat-obstacle-routing.md#D-NBOR1), [`D-NBOR2`](./non-build-seat-obstacle-routing.md#D-NBOR2)). Add regression tests in [`tools/tillr-drain/drain/obstacle_route_test.go`](../../tools/tillr-drain/drain/obstacle_route_test.go) for all three affected paths: a non-build-seat `single-worker@v1` `RESULT: blocked` / `OBSTACLE: trunk` footer, a non-build-seat regular-item `Loop.settle` structured `ObjectionFromRecord`, and a non-build-seat writing agent node's `Loop.settleNode` structured `ObjectionFromRecord`. Each complete `trunk` case must route through `Loop.routeObstacle` (replaying the check / holding on trunk repair) rather than raising a `waiting_on: "design"` conflict or dispatching `conflict-answer@v1`; the `settleNode` case must also prove the node's blocked outcome. Cover `workerContract` across non-build seats (`design`, `edit`, `plan`) plus the excluded cases (`BlockConflict != nil`, `Backend == "command"`, and comment items), and preserve the read-only-node exclusion outside `settleNode`'s writing guard ([Section 3](./non-build-seat-obstacle-routing.md#3-verification-invariants-and-rollout-d-nbor3), [`D-NBOR3`](./non-build-seat-obstacle-routing.md#D-NBOR3)). Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./drain -run '^Test(WorkerContract|RouteObstacle|NonBuildSeat)' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `workerContract` in `tools/tillr-drain/drain/obstacle_route.go` returns `req.Backend != "command" && d.BlockConflict == nil && !item.IsCommentItem(req.ItemID)` so non-build seat workers (`design`, `edit`, `plan`, etc.) on regular items route complete `OBSTACLE: trunk` (and `delivery` / `tooling`) reports and complete structured objections through `Loop.routeObstacle` at the `Loop.settle` footer branch, the separate `Loop.settle` structured-objection branch, and the writing-node `Loop.settleNode` structured-objection branch, while `BlockConflict != nil`, `Backend == "command"`, comment items, read-only workflow nodes, and each caller's existing guards remain excluded or unchanged.
  - **c2:** Regression tests in `tools/tillr-drain/drain/obstacle_route_test.go` prove all three affected paths route non-build-seat complete `trunk` obstacles through `Loop.routeObstacle` (replay / hold on trunk repair) without a `waiting_on: "design"` conflict or `conflict-answer@v1`; the writing `Loop.settleNode` case also records a blocked node outcome. Tests cover `workerContract` for multiple non-build seats and the `BlockConflict != nil`, `Backend == "command"`, and comment-item exclusions, and prove a read-only workflow node does not enter the `settleNode` objection branch.
  - **c3:** `go -C tools/tillr-drain test -timeout 60s ./drain -run '^Test(WorkerContract|RouteObstacle|NonBuildSeat)'`, `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`, `just format`, and `go run -C tools/tillr ./cmd/pack-sync-check` pass with the `yolo-packs/tillr/` mirror committed in the same commit.
