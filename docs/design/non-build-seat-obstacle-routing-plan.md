---
title: "Route non-build seat worker obstacles through routeObstacle — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-09
planning-actions: none
depends-on:
  - non-build-seat-obstacle-routing.md
summary: "Surveyed at commit df859b45982c: one trunk-green build slice (nbor1) relaxing workerContract in tools/tillr-drain/drain/obstacle_route.go to cover non-build seat workers, adding regression tests in tools/tillr-drain/drain/obstacle_route_test.go, and syncing yolo-packs/tillr/, with zero open-question waits."
---

# Route non-build seat worker obstacles through `routeObstacle` — implementation plan

**Design:** [`non-build-seat-obstacle-routing.md`](./non-build-seat-obstacle-routing.md)
**Tree surveyed at:** `df859b45982c` (2026-12-09)

All decisions ([`D-NBOR1`](./non-build-seat-obstacle-routing.md#D-NBOR1)–[`D-NBOR3`](./non-build-seat-obstacle-routing.md#D-NBOR3)) are designer's decisions (synthesized from the filed operator request and existing `tools/tillr-drain` obstacle-routing contracts), which the owner may overturn. Task `nbor1` waits on zero open questions.

## Ground truth on HEAD (`df859b45982c`)

- **`tools/tillr-drain/drain/obstacle_route.go` (`workerContract`)** currently returns `req.Backend != "command" && d.BlockConflict == nil && !item.IsCommentItem(req.ItemID) && (d.Seat == "" || d.Seat == "build")`.
- **`tools/tillr-drain/drain/loop.go` (`Loop.settle`)** is the sole caller of `workerContract`, computing `contract := !offered && workerContract(decision, request) && !recoveredOwnerQuestion && endingNote == ""` before calling `Loop.routeObstacle` on `blocked` / `trunk-broken` endings.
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

Remove `&& (d.Seat == "" || d.Seat == "build")` from `workerContract` in [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) and update its doc comment ([Section 2](./non-build-seat-obstacle-routing.md#2-relaxing-workercontract-and-boundary-invariants-d-nbor1-d-nbor2), [`D-NBOR1`](./non-build-seat-obstacle-routing.md#D-NBOR1), [`D-NBOR2`](./non-build-seat-obstacle-routing.md#D-NBOR2)). Add regression tests in [`tools/tillr-drain/drain/obstacle_route_test.go`](../../tools/tillr-drain/drain/obstacle_route_test.go) verifying that a `design`-seat `single-worker@v1` run (`BlockConflict == nil`) reporting `OBSTACLE: trunk` is routed through `Loop.routeObstacle` (replaying the check and holding on trunk repair rather than raising a `waiting_on: "design"` conflict or dispatching `conflict-answer@v1`), and covering `workerContract` across non-build seats (`design`, `edit`, `plan`) plus the excluded cases (`BlockConflict != nil`, `Backend == "command"`, and comment items) ([Section 3](./non-build-seat-obstacle-routing.md#3-verification-invariants-and-rollout-d-nbor3), [`D-NBOR3`](./non-build-seat-obstacle-routing.md#D-NBOR3)). Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./drain -run '^Test(WorkerContract|RouteObstacle|NonBuildSeat)' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `workerContract` in `tools/tillr-drain/drain/obstacle_route.go` returns `req.Backend != "command" && d.BlockConflict == nil && !item.IsCommentItem(req.ItemID)` so non-build seat workers (`design`, `edit`, `plan`, etc.) on regular items route complete `OBSTACLE: trunk` (and `delivery` / `tooling`) reports through `Loop.routeObstacle`, while `BlockConflict != nil`, `Backend == "command"`, and comment items remain excluded.
  - **c2:** Regression tests in `tools/tillr-drain/drain/obstacle_route_test.go` verify that a `design`-seat `single-worker@v1` run reporting `OBSTACLE: trunk` routes through `Loop.routeObstacle` (replays the trunk check / holds on trunk repair) without raising a `waiting_on: "design"` conflict or dispatching `conflict-answer@v1`, and verify `workerContract` for non-build seats and excluded cases.
  - **c3:** `go -C tools/tillr-drain test -timeout 60s ./drain -run '^Test(WorkerContract|RouteObstacle|NonBuildSeat)'`, `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`, `just format`, and `go run -C tools/tillr ./cmd/pack-sync-check` pass with the `yolo-packs/tillr/` mirror committed in the same commit.
