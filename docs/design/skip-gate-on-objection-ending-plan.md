---
title: "Skip gate and judge-fresh when a build run exits with stated_ending=objection — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-11
planning-actions: none
depends-on:
  - skip-gate-on-objection-ending.md
summary: "Surveyed at commit ae50f358d397: one trunk-green build slice (so1) adding pure stated_ending=objection helpers in tools/tillr-drain/internal/statedending/ending.go, wiring unconditional pre-candidate-intake short-circuits in Loop.settle and Loop.settleNodeFormat, adding regression tests, and syncing yolo-packs/tillr/, with zero open-question waits."
---

# Skip gate and `judge-fresh` when a build run exits with `stated_ending=objection` — implementation plan

**Design:** [`skip-gate-on-objection-ending.md`](./skip-gate-on-objection-ending.md)
**Tree surveyed at:** `ae50f358d397` (2026-12-11)

All decisions ([`D-SO1`](./skip-gate-on-objection-ending.md#D-SO1)–[`D-SO4`](./skip-gate-on-objection-ending.md#D-SO4)) are designer's decisions (synthesized from filed request `TILLR-80` and the existing `tools/tillr-drain` settlement contract), which the owner may overturn. Task `so1` waits on zero open questions.

## Ground truth on HEAD (`ae50f358d397`)

- **`tools/tillr-run/run/ending_record.go` (`StatedEnding`, `ResolveStatedEnding`)** records structured adapter endings (`Cause`, `NextActor`, `Evidence`, `Source`, `ReopenAt`) on `run.Record.StatedEnding`.
- **`tools/tillr-drain/internal/statedending/ending.go` (`FromStructuredInput`, `RecordEndingTx`)** translates `run.Record.StatedEnding` into `graphstore.Ending`, but has no helper yet for `Loop.settle` / `Loop.settleNodeFormat` to short-circuit `Cause == "objection"` and synthesize a fallback `Obstacle` when `parseObstacle(log)` is incomplete.
- **`tools/tillr-drain/drain/loop.go` (`Loop.settle`)** checks `contract` (`workerContract`), `workerEndingProblem(log)`, `footer == "blocked"`, and `(!contract || endingNote == "")` before candidate intake. If `workerEndingProblem(log)` sets `endingNote != ""` or `footer` is not `"blocked"`, an objected run with a branch commit falls through to `Loop.verify` and `Loop.postGateReview` (`judge-fresh`).
- **`tools/tillr-drain/drain/workflow.go` (`Loop.settleNodeFormat`)** checks `footer == "blocked"` and `parseObstacle(log)` without checking `rec.StatedEnding`, allowing objected writer runs with incomplete footers or commits to fall through to candidate intake.
- **`tools/tillr-drain/drain/obstacle_route.go` (`Loop.routeObstacle`)** handles `ObstacleTooling` (including `checkToolingObstacleMethod` for working-method matching), `ObstacleTrunk`, and `ObstacleDelivery`, returning `handled == false` for `ObstacleDefinition`, `ObstacleOwner`, `ObstacleAccess`, and `ObstacleSeat` so `Loop.reportedBlock` handles them.

## Map and traps

- **`TestArchitecture` standing rules for `tools/tillr-drain`:** Do not add any new domain `.go` file in `tools/tillr-drain/drain/` (place pure helpers in `tools/tillr-drain/internal/statedending/`), keep `*_bridge.go` and `*_aliases.go` strictly to type aliases, re-exports, and forwarding wrappers of at most 10 lines, and do not raise `struct Loop` field or mutex ceilings. Verify with `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`.
- **Keep `conflict-answer@v1` design runs (`BlockConflict != nil`) on their own settlement contract:** Design conflict-answer runs that commit a design doc or owner-question doc with `NEXT-ACTOR: owner` must continue through their existing design-answer settlement path rather than being short-circuited as worker obstacles.
- **Preserve `Loop.routeObstacle` and pinned commits:** Do not route `tooling`, `trunk`, or `delivery` objections directly to `Loop.reportedBlock` (which skips `checkToolingObstacleMethod` and trunk replay), and use `abandonFromBase` so any branch commit left by an objected worker is preserved rather than discarded.
- **Formatting and pack mirror:** Because this slice modifies files under `tools/tillr-drain/`, run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr/`](../../yolo-packs/tillr/) mirror in the same commit, and verify with `go run -C tools/tillr ./cmd/pack-sync-check`.

## Tasks

### Task so1: Short-circuit `stated_ending=objection` before gate and `judge-fresh` in `Loop.settle` and `Loop.settleNodeFormat`

Add pure objection-inspection and minimal-obstacle synthesis helpers in [`tools/tillr-drain/internal/statedending/ending.go`](../../tools/tillr-drain/internal/statedending/ending.go) with unit tests in [`tools/tillr-drain/internal/statedending/ending_test.go`](../../tools/tillr-drain/internal/statedending/ending_test.go) ([Section 2.1](./skip-gate-on-objection-ending.md#21-short-circuit-stated_endingcause--objection-before-candidate-intake-d-so1), [`D-SO1`](./skip-gate-on-objection-ending.md#D-SO1), [`D-SO3`](./skip-gate-on-objection-ending.md#D-SO3)). Wire an unconditional pre-candidate-intake short-circuit for `record.StatedEnding.Cause == "objection"` in both `Loop.settle` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)) and `Loop.settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) that checks `staleBlockedReport`, synthesizes a minimal `Obstacle` from `stated_ending.evidence` when `parseObstacle(log)` is incomplete, routes `tooling`/`trunk`/`delivery` through `Loop.routeObstacle` (preserving working-method matching and trunk/delivery routing), and routes `design`/`owner`/`seat`/`access`/fallbacks through `Loop.reportedBlock` without ever calling `Loop.verify` or `Loop.postGateReview` ([Section 2.2](./skip-gate-on-objection-ending.md#22-route-objected-runs-via-looprouteobstacle-and-loopreportedblock-d-so2), [`D-SO2`](./skip-gate-on-objection-ending.md#D-SO2)). Add settlement regression tests in `tools/tillr-drain/drain/` covering the `seatbench` `OBSTACLE: tooling` fall-through (including with a branch commit and incomplete footer fields), non-loop-handled obstacle kinds, and normal `submitted` runs ([Section 3](./skip-gate-on-objection-ending.md#3-verification-invariants-and-rollout-d-so4), [`D-SO4`](./skip-gate-on-objection-ending.md#D-SO4)). Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./internal/statedending && go -C tools/tillr-drain test -timeout 60s ./drain -run '^Test(StatedEnding|Objection|RouteObstacle)' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/statedending/ending.go` provides pure helpers to detect `record.StatedEnding.Cause == "objection"` and synthesize a minimal obstacle from `stated_ending` when `parseObstacle(log)` is incomplete, with unit tests in `ending_test.go`.
  - **c2:** `Loop.settle` (`tools/tillr-drain/drain/loop.go`) and `Loop.settleNodeFormat` (`tools/tillr-drain/drain/workflow.go`) unconditionally short-circuit writer runs with `record.StatedEnding.Cause == "objection"` before candidate intake, `Loop.verify` (gate), and `Loop.postGateReview` (`judge-fresh`), routing `tooling`/`trunk`/`delivery` through `Loop.routeObstacle` and `design`/`owner`/`seat`/`access`/fallbacks through `Loop.reportedBlock` while preserving pinned branch commits and `conflict-answer@v1` design runs.
  - **c3:** Regression tests in `tools/tillr-drain/drain/` verify that an objected build run (`stated_ending.cause == "objection"`, `OBSTACLE: tooling`, with or without a branch commit or incomplete footer) triggers zero gate runs and zero `judge-fresh` dispatches while still executing `Loop.routeObstacle` / working-method matching, and that normal `submitted` runs still reach the gate.
  - **c4:** `go -C tools/tillr-drain test -timeout 60s ./internal/statedending`, `go -C tools/tillr-drain test -timeout 60s ./drain -run '^Test(StatedEnding|Objection|RouteObstacle)'`, `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`, `just format`, and `go run -C tools/tillr ./cmd/pack-sync-check` pass with the `yolo-packs/tillr/` mirror committed in the same commit.
