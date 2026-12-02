---
title: "The Item Judge and Lifecycle in Tillr — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-02
planning-actions: none
depends-on:
  - tillr-judge-and-lifecycle.md
summary: "Companion implementation plan for tillr-judge-and-lifecycle.md against HEAD 67e32e55: all ready tasks are built (including D-JL41 in 6ceb7f3b); one task (seat-obstacle-policy) remains held on OQ-JL5."
---

# The Item Judge and Lifecycle in Tillr — implementation plan

**Design:** [`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md)
**Design stamped at:** `624e77320ee2f79f365aa67a975ec0a2e695262e`
**Tree stamped at:** `67e32e5576faa43eef51c683fa7c4fb29f4743b4`

## Ground truth on the tree

Surveyed against `67e32e5576faa43eef51c683fa7c4fb29f4743b4`:

- **Already built on `HEAD`:**
  - `D-JL15` and `D-JL40` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#48-planning-time-fork-delivery-the-delivery-obstacle-and-patch-branch-refusal-d-jl15)): commits `0b93367d` and `9725b59f` add `ObstacleDelivery` (`FORK`) parsing across `tillr-run` and `tillr-drain`, brief templates, and shared obstacle test vectors, and route valid `delivery` obstacles in both `routeObstacle` and `settleNodeFormat` to restage items onto the named fork.
  - `D-JL32` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#419-a-worker-returned-by-a-design-answer-starts-from-a-trunk-that-holds-the-answer-d-jl32)): commit `5522d9d5` injects the landed design answer into the returned worker's brief (`retry_brief.go`) and holds repeated same-kind obstacles on `repeated-obstacle` without requiring identical `EVIDENCE` (`answered_obstacle.go`).
  - `D-JL33` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#420-leftover-work-in-a-lane-is-an-alert-never-an-automatic-sweeper-d-jl33)): commits `9a154b4d` and `e1b7cf26` check `git status --porcelain --untracked-files=all` in `ensureWorktree` (`stage.go`) on any existing worktree before reuse or clearing, refusing uncovered dirty or untracked files even when `HEAD` is contained in `BaseSHA` or `trunkRef`.
  - `D-JL37` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#425-every-staging-refusal-held-for-the-operator-uses-stage-failed-and-accepts-tillr-drain-retry-d-jl37)): commit `6fe99905` unifies per-item staging refusals onto `stage-failed` and accepts the unstarted held `run_id` in `AuthorizeRetry` (`drain.retry.stage`).
  - `D-JL38` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#426-operator-retry-of-a-refused-piece-from-kept-work-and-exit-zero-runs-with-no-report-d-jl38)): commits `3d56b735` and `6662c2e0` add `operatorRetryCandidate` / `keptPieceCandidate` and `joinmerge.ReplayRange` for kept-piece operator retries, settle exit-zero agent runs lacking a report as `RefusalReportMissing` (`agentReportMissing` / `refuseReportMissing`) without falling back to raw logs, complete single-dispatched and non-passing concurrent-writer examinations, and auto-clear pre-fix `"examination released run "` `settle-failed` holds (`releaseUnsettledExaminationFaults`).
  - `D-JL39` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#427-provider-refused-turns-stopping-unreadable-report-restarts-and-parallel-reader-fault-races-d-jl39)): commits `ab4bfb37` and `3d56b735` classify final Pi `stopReason == "error"` turns as `EndProviderError` / `AttemptInfrastructure`, stop unreadable-report workflow restarts after one restart via `UnreadReportRestart` and `RefusalReportMissing` (`"report-missing"`), and synchronize `activeBrackets`, `claimParallelReplacement`, and stage/launch coordinators with examination and `ReadItemFaults`.
  - `D-JL41` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#428-read-only-step-worktree-boundary-refusals-d-jl41)): commit `6ceb7f3b` returns a read-only agent step's first worktree boundary refusal to the same step cleanly at `nodeBase` (`readOnlyBoundaryReturn`, `readOnlyBoundaryReturnTo`, `ReadOnlyEscape`) while pinning unauthorized commits at `refs/tillr/runs/<run>` and preserving dirty edits at `refs/tillr/preserved/<run>` without advancing `refs/tillr/items/<item>`, holds on `boundary-scope-escape` on repeat, and pins the route with `TestReadOnlyBoundaryReturnAndRepeatHold` and updated `TestWorkflowReadOnlyEscapeStopsNextNode`.
  - `D-JL26` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)): single-profile quota refusal waits as `backend-window`, while multi-profile `--profiles` switching landed in `37dc7d0a` and `52496df7` under [`tillr-quota-profile-switching.md`](../reference/tillr-quota-profile-switching.md#why-its-this-way).
- **Ready to build in this plan (`Waits on questions: none`):**
  - None (every ready task is built).
- **Held on [`OQ-JL5`](./tillr-judge-and-lifecycle.md#OQ-JL5):**
  - Whether a tested `seat` obstacle routes to `design` with `escalate` removed, keeps automatic escalation, or holds for operator confirmation (`seat-obstacle-policy`).

## Map and traps

- **Every edit under `tools/tillr*` requires `just format` and `just pack-sync` in the same commit.** `tools/tillr/cmd/pack-sync-check` fails at the gate whenever `yolo-packs/tillr/files/local/share/tillr/` drifts from `tools/tillr*`.
- **`TestArchitecture` in `tools/tillr-drain/drain/` caps non-orchestration domain files in package `drain` and field/mutex counts on `struct Loop`.** Add no new domain `.go` file in `tools/tillr-drain/drain/` (place policy helpers in `tools/tillr-drain/internal/policy/`), keep `*_bridge.go` / `*_aliases.go` wrappers at most 10 lines, and run `go -C tools/tillr-drain test . -run '^TestArchitecture$'`.

## Sequenced or owned elsewhere

- **Failure fingerprinting, fleet trip, pre-admission probes, and diagnosis tickets ([Section 4.24](./tillr-judge-and-lifecycle.md#424-diagnosing-a-repeated-failure-the-unbuilt-mechanism)):** sequenced by [`docs/tillr/roadmap.md`](../tillr/roadmap.md) after landing velocity, because the fingerprint router reads rolling-tier gate results. Tasks for Section 4.24 will be added once landing velocity defines that result schema.
- **Terminal and ended-item lane reclamation (`discardTerminalLane` in `preserve_hold.go` and `reclaimEndedItemLanes` in `ended_item_lane.go`):** governed by [`OQ-EW2`](./tillr-ended-item-saves.md#OQ-EW2) and [`OQ-EW3`](./tillr-ended-item-saves.md#OQ-EW3) in [`tillr-ended-item-saves.md`](./tillr-ended-item-saves.md).
- **Universal landing and obstacle tool calls across adapters:** tracked in [`tillr-landing-call.md`](./tillr-landing-call.md).
- **Worker objections naming another item by ID:** tracked in [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md#33-endings).

## Tasks

### Task seat-obstacle-policy: Route tested seat obstacles under the owner ruling

When a build worker makes and tests an attempt and ends with `OBSTACLE: seat`, `tools/tillr-drain/drain/obstacle_route.go` and `tools/tillr-drain/internal/policy/seat_escalation.go` currently walk the policy's `escalate` list to a stronger backend before falling back to a design conflict. [`OQ-JL5`](./tillr-judge-and-lifecycle.md#OQ-JL5) asks the owner whether to remove `escalate` and send tested `seat` obstacles straight to `design` (Option A), keep automatic escalation (Option B, cancelling this task), or hold the item for operator confirmation before moving it (Option C).

- **Seat:** `build`
- **After:** none
- **Waits on questions:**
  - [`docs/design/tillr-judge-and-lifecycle.md#OQ-JL5`](./tillr-judge-and-lifecycle.md#OQ-JL5) — chooses whether a tested seat obstacle routes to the design seat with escalate removed, keeps automatic escalation, or holds for operator confirmation
- **Verify:** `go test -C tools/tillr-drain ./internal/policy ./drain -run 'TestSeat|TestObstacle'`
- **Criteria:**
  - **c1:** `obstacle_route.go`, `tools/tillr-drain/internal/policy/seat_escalation.go`, policy validation, and operator-facing views implement the option ruled in [`OQ-JL5`](./tillr-judge-and-lifecycle.md#OQ-JL5) (or this task is marked `Cancelled by ruling` during reconciliation if Option B is chosen), with `just format` and `just pack-sync` leaving zero drift.
